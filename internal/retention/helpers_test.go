package retention

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const gib = int64(1024 * 1024 * 1024)

var ctx = context.Background()

func contextWithCancel() (context.Context, context.CancelFunc) {
	return context.WithCancel(ctx)
}

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type published struct {
	kind    string
	payload map[string]any
}

type recordingPublisher struct {
	mu     sync.Mutex
	events []published
}

func (p *recordingPublisher) Publish(kind string, payload any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, published{kind: kind, payload: payload.(map[string]any)})
}

func (p *recordingPublisher) ofKind(kind string) []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []map[string]any
	for _, e := range p.events {
		if e.kind == kind {
			out = append(out, e.payload)
		}
	}
	return out
}

// fixture is a temp folder standing in for the drives, a real database and real settings.
type fixture struct {
	t        *testing.T
	root     string
	videoDir string
	db       *store.Store
	settings *settings.Store
	events   *recordingPublisher
	now      atomic.Int64
}

func newFixture(t *testing.T, videoFolder string) *fixture {
	t.Helper()
	root := t.TempDir()
	db, err := store.OpenMigrated(ctx, filepath.Join(t.TempDir(), "x.sqlite"), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	videoDir := filepath.Join(root, videoFolder)
	if err := os.MkdirAll(videoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config, err := settings.Load(filepath.Join(root, "data"), videoDir, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, root: root, videoDir: videoDir, db: db, settings: config, events: &recordingPublisher{}}
	f.now.Store(1_000_000)
	return f
}

func (f *fixture) update(mutate func(*settings.Settings)) {
	f.t.Helper()
	if err := f.settings.Update(mutate); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) setCapGB(capGB int) {
	f.update(func(s *settings.Settings) { s.RetentionCapGB = capGB })
}

func (f *fixture) addArchive(name string, capGB int) string {
	f.t.Helper()
	dir := filepath.Join(f.root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.update(func(s *settings.Settings) {
		s.StorageLocations = append(s.StorageLocations, settings.StorageLocation{ID: name, Path: dir, CapGB: capGB})
	})
	return dir
}

func (f *fixture) clock() clock.Source {
	return clock.New(func() int64 { return 0 }, f.now.Load)
}

func (f *fixture) sweeperOptions() SweeperOptions {
	return SweeperOptions{
		Store:     f.db,
		Settings:  f.settings,
		Lock:      &sync.Mutex{},
		Publisher: f.events,
		Clock:     f.clock(),
		Logger:    quietLog(),
	}
}

func (f *fixture) sweeper(adjust ...func(*SweeperOptions)) *Sweeper {
	opts := f.sweeperOptions()
	for _, a := range adjust {
		a(&opts)
	}
	return NewSweeper(opts)
}

func (f *fixture) sweep(s *Sweeper) SweepResult {
	f.t.Helper()
	result, err := s.Sweep(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

// sparseFile makes a file of size bytes that takes almost no disk, so the tests can seed gigabytes.
func sparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var returned uint32
	if err := windows.DeviceIoControl(windows.Handle(file.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &returned, nil); err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

func emptyFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// undeletable makes a non-empty folder named like a recording: present on a reachable drive, sized
// zero, and impossible to remove as a file.
func undeletable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "inner"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) insertMatch(videoPath, thumbPath string, size *int64, starred bool, playedAt int64) int64 {
	f.t.Helper()
	id, err := f.db.InsertMatch(ctx, store.NewMatch{
		RecordKind:      "match",
		EnrichmentState: "enriched",
		Hero:            "puck",
		PlayedAt:        &playedAt,
		VideoPath:       videoPath,
		ThumbPath:       thumbPath,
		FileSizeBytes:   size,
		Starred:         starred,
		CreatedAt:       playedAt,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// parentMatch is a row with no recording, so a budget is held by clips alone.
func (f *fixture) parentMatch() int64 {
	return f.insertMatch("", "", nil, false, 1_000)
}

// seedMatch writes a recording of diskSize bytes and an empty thumbnail under dir (the thumbnail
// under thumbDir when it's set), recording dbSize in the row.
func (f *fixture) seedMatch(dir, thumbDir, video, thumb string, diskSize, dbSize, playedAt int64, starred bool) int64 {
	f.t.Helper()
	if thumbDir == "" {
		thumbDir = dir
	}
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	videoPath := filepath.Join(dir, video)
	thumbPath := filepath.Join(thumbDir, thumb)
	sparseFile(f.t, videoPath, diskSize)
	emptyFile(f.t, thumbPath)
	return f.insertMatch(videoPath, thumbPath, &dbSize, starred, playedAt)
}

func (f *fixture) insertClip(parent int64, videoPath, thumbPath string, size *int64, createdAt int64, starred bool) int64 {
	f.t.Helper()
	id, err := f.db.InsertClip(ctx, store.NewClip{
		ParentMatchID: parent,
		Kind:          "manual",
		EndOffsetS:    10,
		VideoPath:     videoPath,
		ThumbPath:     thumbPath,
		FileSizeBytes: size,
		Status:        "ready",
		CreatedAt:     createdAt,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if starred {
		if _, err := f.db.SetClipStarred(ctx, id, true); err != nil {
			f.t.Fatal(err)
		}
	}
	return id
}

func (f *fixture) seedClip(dir, thumbDir string, parent int64, video, thumb string, diskSize, dbSize, createdAt int64, starred bool) int64 {
	f.t.Helper()
	if thumbDir == "" {
		thumbDir = dir
	}
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	videoPath := filepath.Join(dir, video)
	thumbPath := filepath.Join(thumbDir, thumb)
	sparseFile(f.t, videoPath, diskSize)
	emptyFile(f.t, thumbPath)
	return f.insertClip(parent, videoPath, thumbPath, &dbSize, createdAt, starred)
}

func (f *fixture) match(id int64) store.Match {
	f.t.Helper()
	m, err := f.db.FindMatch(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *fixture) clip(id int64) (store.Clip, bool) {
	f.t.Helper()
	c, err := f.db.FindClip(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Clip{}, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return c, true
}

func (f *fixture) clipExists(id int64) bool {
	_, ok := f.clip(id)
	return ok
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func sizeOn(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func ptr(v int64) *int64 { return &v }

// diskSpaceFrom fakes free and total space per folder; an unlisted folder fails like an unplugged drive.
func diskSpaceFrom(byDir map[string][2]uint64) func(string) (uint64, uint64, error) {
	return func(path string) (uint64, uint64, error) {
		space, ok := byDir[settings.NormalizePath(path)]
		if !ok {
			return 0, 0, errors.New("drive unplugged: " + path)
		}
		return space[0], space[1], nil
	}
}

// hookedStore is the real store with seams for the races and failures the Java tests spied in.
type hookedStore struct {
	*store.Store
	afterMatchCandidates func()
	afterClipCandidates  func()
	afterMatchClaim      func()
	failClipDelete       int64
	failRepoint          bool
	failPrune            bool
}

func (h *hookedStore) ClaimMatchForSweep(ctx context.Context, id int64, videoPath string) (bool, error) {
	claimed, err := h.Store.ClaimMatchForSweep(ctx, id, videoPath)
	if h.afterMatchClaim != nil {
		h.afterMatchClaim()
	}
	return claimed, err
}

func (h *hookedStore) PruneSweptMatch(ctx context.Context, id int64, videoPath string) (bool, error) {
	if h.failPrune {
		return false, errors.New("simulated SQLITE_FULL")
	}
	return h.Store.PruneSweptMatch(ctx, id, videoPath)
}

func (h *hookedStore) FindMatchSweepCandidates(ctx context.Context, recentSinceMs int64) ([]store.Match, error) {
	out, err := h.Store.FindMatchSweepCandidates(ctx, recentSinceMs)
	if h.afterMatchCandidates != nil {
		h.afterMatchCandidates()
	}
	return out, err
}

func (h *hookedStore) FindClipSweepCandidates(ctx context.Context) ([]store.Clip, error) {
	out, err := h.Store.FindClipSweepCandidates(ctx)
	if h.afterClipCandidates != nil {
		h.afterClipCandidates()
	}
	return out, err
}

func (h *hookedStore) DeleteClip(ctx context.Context, id int64) error {
	if h.failClipDelete != 0 && id == h.failClipDelete {
		return errors.New("simulated SQLITE_BUSY")
	}
	return h.Store.DeleteClip(ctx, id)
}

func (h *hookedStore) UpdateVideoPath(ctx context.Context, id int64, videoPath, thumbPath string) (int64, error) {
	if h.failRepoint {
		return 0, errors.New("simulated repoint failure")
	}
	return h.Store.UpdateVideoPath(ctx, id, videoPath, thumbPath)
}
