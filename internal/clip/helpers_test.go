package clip

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

var background = context.Background()

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func intPtr(v int) *int { return &v }

type cutCall struct {
	source    string
	startS    float64
	durationS float64
	output    string
}

// fakeCutter stands in for ffmpeg. By default a cut writes a 64-byte clip and a thumbnail an 8-byte
// JPEG, so sizes and cleanup can be checked against real files.
type fakeCutter struct {
	mu     sync.Mutex
	cuts   []cutCall
	thumbs []string
	clip   func(output string) (ClipResult, error)
	thumb  func(output string) (string, error)
}

func (c *fakeCutter) Clip(_ context.Context, source string, startS, durationS float64, output string) (ClipResult, error) {
	c.mu.Lock()
	c.cuts = append(c.cuts, cutCall{source, startS, durationS, output})
	override := c.clip
	c.mu.Unlock()
	if override != nil {
		return override(output)
	}
	if err := os.WriteFile(output, make([]byte, 64), 0o644); err != nil {
		return ClipResult{}, err
	}
	return ClipResult{Output: output, SizeBytes: 64}, nil
}

func (c *fakeCutter) Thumbnail(_ context.Context, _ string, _ float64, output string) (string, error) {
	c.mu.Lock()
	c.thumbs = append(c.thumbs, output)
	override := c.thumb
	c.mu.Unlock()
	if override != nil {
		return override(output)
	}
	return output, os.WriteFile(output, make([]byte, 8), 0o644)
}

func (c *fakeCutter) cutCalls() []cutCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cutCall(nil), c.cuts...)
}

type event struct {
	kind    string
	payload any
}

type recordingPublisher struct {
	mu     sync.Mutex
	events []event
}

func (p *recordingPublisher) Publish(kind string, payload any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event{kind, payload})
}

func (p *recordingPublisher) ofKind(kind string) []any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []any
	for _, e := range p.events {
		if e.kind == kind {
			out = append(out, e.payload)
		}
	}
	return out
}

type fixture struct {
	t        *testing.T
	dbPath   string
	store    *store.Store
	settings *settings.Store
	svc      *Service
	cutter   *fakeCutter
	events   *recordingPublisher
	videoDir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "x.sqlite")
	db, err := store.OpenMigrated(background, dbPath, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	videoDir := filepath.Join(dir, "video")
	if err := os.MkdirAll(videoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config, err := settings.Load(filepath.Join(dir, "data"), videoDir, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	events := &recordingPublisher{}
	svc, err := New(Options{
		Store:       db,
		Settings:    config,
		Publisher:   events,
		Clock:       clock.System(),
		Logger:      quietLog(),
		FFmpeg:      "ffmpeg",
		Maintenance: &sync.Mutex{},
	})
	if err != nil {
		t.Fatal(err)
	}
	cutter := &fakeCutter{}
	svc.clipper = cutter
	return &fixture{t: t, dbPath: dbPath, store: db, settings: config, svc: svc, cutter: cutter, events: events, videoDir: videoDir}
}

func (f *fixture) seedMatch(videoPath string, durationS *int) int64 {
	f.t.Helper()
	id, err := f.store.InsertMatch(background, store.NewMatch{
		RecordKind: "match", EnrichmentState: "enriched", Hero: "puck",
		DurationS: durationS, VideoPath: videoPath, CreatedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// seedMatchWithVideo seeds a match whose video_path points at a real file.
func (f *fixture) seedMatchWithVideo(durationS *int) int64 {
	f.t.Helper()
	video := filepath.Join(f.videoDir, "parent-"+time.Now().Format("150405.000000000")+".mp4")
	if err := os.WriteFile(video, make([]byte, 256), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return f.seedMatch(video, durationS)
}

func (f *fixture) insertClip(match int64, status string, createdAt int64) int64 {
	f.t.Helper()
	id, err := f.store.InsertClip(background, store.NewClip{
		ParentMatchID: match, Kind: "manual", StartOffsetS: 30, EndOffsetS: 45,
		Status: status, CreatedAt: createdAt,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) claim(id, startedAt int64) {
	f.t.Helper()
	won, err := f.store.ClaimClipForGeneration(background, id, startedAt)
	if err != nil || !won {
		f.t.Fatalf("claim clip %d = %v, %v", id, won, err)
	}
}

// drain runs every queued generation, as the worker in Run would.
func (f *fixture) drain() {
	for {
		select {
		case id := <-f.svc.queue:
			f.svc.generate(background, id)
		default:
			return
		}
	}
}

func (f *fixture) clip(id int64) store.Clip {
	f.t.Helper()
	clip, err := f.store.FindClip(background, id)
	if err != nil {
		f.t.Fatalf("find clip %d: %v", id, err)
	}
	return clip
}

func storeClip(match int64, startS, endS float64) store.NewClip {
	return store.NewClip{ParentMatchID: match, Kind: "manual", StartOffsetS: startS, EndOffsetS: endS,
		Status: "pending", CreatedAt: nowMillis()}
}

func strconvID(id int64) string {
	return strconv.FormatInt(id, 10)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func nowMillis() int64 {
	return time.Now().UnixMilli()
}
