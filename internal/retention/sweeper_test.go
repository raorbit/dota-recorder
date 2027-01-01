package retention

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

func newSweepFixture(t *testing.T) *fixture {
	return newFixture(t, "video")
}

// seed is the sweeper tests' recording: video and thumbnail side by side in the video folder.
func (f *fixture) seed(video, thumb string, size, playedAt int64, starred bool) int64 {
	return f.seedMatch(f.videoDir, "", video, thumb, size, size, playedAt, starred)
}

func (f *fixture) seedClipHere(parent int64, video, thumb string, size, createdAt int64, starred bool) int64 {
	return f.seedClip(f.videoDir, "", parent, video, thumb, size, size, createdAt, starred)
}

func (f *fixture) at(name string) string {
	return filepath.Join(f.videoDir, name)
}

func TestTheOldestUnstarredRecordingIsSweptUntilUnderTheCap(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	oldest := f.seed("old.mp4", "old.jpg", gib, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib, 2_000, false)
	if _, err := f.db.InsertMarker(ctx, oldest, "kill", 10, nil, "", "gsi"); err != nil {
		t.Fatal(err)
	}

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{oldest}) || result.FreedBytes != gib {
		t.Fatalf("result = %+v", result)
	}
	if exists(f.at("old.mp4")) || exists(f.at("old.jpg")) || !exists(f.at("new.mp4")) {
		t.Fatal("the oldest files should be gone and the newer kept")
	}
	pruned := f.match(oldest)
	if pruned.VideoPath != "" || pruned.ThumbPath != "" || pruned.FileSizeBytes != nil {
		t.Fatalf("pruned row = %+v", pruned)
	}
	markers, err := f.db.FindMarkers(ctx, oldest)
	if err != nil || len(markers) != 1 {
		t.Fatalf("markers = %v, %v", markers, err)
	}
	if f.match(newer).VideoPath == "" {
		t.Fatal("the newer row should be untouched")
	}
}

func TestAnUnstarredEventRecordingIsSweptBeforeAnOlderOne(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(2)
	older := f.seed("ranked.mp4", "ranked.jpg", gib, 1_000, false)
	insertEvent := func(name string, starred bool, playedAt int64) int64 {
		t.Helper()
		sparseFile(t, f.at(name), gib)
		size, lobbyType, gameMode := gib, 12, 19
		id, err := f.db.InsertMatch(ctx, store.NewMatch{
			RecordKind: "match", EnrichmentState: "enriched", LobbyType: &lobbyType, GameMode: &gameMode,
			PlayedAt: &playedAt, VideoPath: f.at(name), FileSizeBytes: &size, Starred: starred, CreatedAt: playedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	insertEvent("starred.mp4", true, 2_000)
	event := insertEvent("event.mp4", false, 3_000)
	f.now.Store(3_000 + recentMatchMS + 1) // the event game is just over a week old

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{event}) {
		t.Fatalf("deleted = %v, want only the unstarred event game %d", result.DeletedIDs, event)
	}
	if !exists(f.at("ranked.mp4")) || f.match(older).VideoPath == "" || !exists(f.at("starred.mp4")) {
		t.Fatal("the older recording and the starred event game should be kept")
	}
}

func TestALossFromTheLastWeekOutlivesAnOlderWin(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	win := f.seed("win.mp4", "win.jpg", gib, 1_000, false)
	sparseFile(t, f.at("loss.mp4"), gib)
	size, playedAt := gib, int64(2_000)
	loss, err := f.db.InsertMatch(ctx, store.NewMatch{
		RecordKind: "match", EnrichmentState: "enriched", Result: "loss",
		PlayedAt: &playedAt, VideoPath: f.at("loss.mp4"), FileSizeBytes: &size, CreatedAt: playedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.now.Store(playedAt + recentMatchMS) // exactly a week old, so still recent, and the win isn't

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{win}) || f.match(loss).VideoPath == "" || !exists(f.at("loss.mp4")) {
		t.Fatalf("deleted = %v, want only the older win %d", result.DeletedIDs, win)
	}
}

func TestClipsAreSweptAfterRecordingsAndAStarredClipIsKept(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	unit := 6 * gib / 10
	match := f.seed("m.mp4", "m.jpg", unit, 1_000, false)
	starredClip := f.seedClipHere(match, "c-star.mp4", "c-star.jpg", unit, 200, true)
	plainClip := f.seedClipHere(match, "c-plain.mp4", "c-plain.jpg", unit, 100, false)

	f.sweep(f.sweeper())

	if f.match(match).VideoPath != "" || exists(f.at("m.mp4")) {
		t.Fatal("the recording should be swept first")
	}
	if exists(f.at("c-plain.mp4")) || f.clipExists(plainClip) {
		t.Fatal("the unstarred clip should be swept next, file and row")
	}
	if !exists(f.at("c-star.mp4")) || !f.clipExists(starredClip) {
		t.Fatal("the starred clip should survive")
	}
}

func TestClipsAreSweptOldestFirstAndTheNewestAndStarredSurvive(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	unit := 4 * gib / 10
	match := f.parentMatch()
	oldest := f.seedClipHere(match, "c-oldest.mp4", "c-oldest.jpg", unit, 100, false)
	middle := f.seedClipHere(match, "c-middle.mp4", "c-middle.jpg", unit, 200, false)
	older := f.seedClipHere(match, "c-older.mp4", "c-older.jpg", unit, 300, false)
	newest := f.seedClipHere(match, "c-newest.mp4", "c-newest.jpg", unit, 400, false)
	starred := f.seedClipHere(match, "c-starred.mp4", "c-starred.jpg", unit, 50, true)

	f.sweep(f.sweeper())

	for _, gone := range []int64{oldest, middle, older} {
		if f.clipExists(gone) {
			t.Fatalf("clip %d should be swept", gone)
		}
	}
	if exists(f.at("c-oldest.mp4")) || exists(f.at("c-middle.mp4")) || exists(f.at("c-older.mp4")) {
		t.Fatal("the three oldest clip files should be gone")
	}
	if !exists(f.at("c-newest.mp4")) || !f.clipExists(newest) {
		t.Fatal("the newest clip should survive, the budget went under the cap first")
	}
	if !exists(f.at("c-starred.mp4")) || !f.clipExists(starred) {
		t.Fatal("the starred clip should survive though it is the oldest")
	}
}

func TestClipEvictionMeasuresTheRealFileSizeOverAStaleRowSize(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	unit := 6 * gib / 10
	match := f.parentMatch()
	// On the row's 0.1 GiB the total would read under the cap and nothing would go.
	stale := f.seedClip(f.videoDir, "", match, "c-stale.mp4", "c-stale.jpg", unit, gib/10, 100, false)
	accurate := f.seedClip(f.videoDir, "", match, "c-ok.mp4", "c-ok.jpg", unit, unit, 200, false)

	result := f.sweep(f.sweeper())

	if result.FreedBytes != unit {
		t.Fatalf("freed = %d, want %d", result.FreedBytes, unit)
	}
	if exists(f.at("c-stale.mp4")) || f.clipExists(stale) {
		t.Fatal("the oldest clip should be swept")
	}
	if !exists(f.at("c-ok.mp4")) || !f.clipExists(accurate) {
		t.Fatal("the newer clip should survive")
	}
}

func TestAFailedClipRowDeleteNeitherAbortsNorOverEvictsNorLeaksTheFile(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	unit := 6 * gib / 10
	match := f.parentMatch()
	boom := f.seedClipHere(match, "c-boom.mp4", "c-boom.jpg", unit, 100, false)
	second := f.seedClipHere(match, "c-second.mp4", "c-second.jpg", unit, 200, false)
	third := f.seedClipHere(match, "c-third.mp4", "c-third.jpg", unit, 300, false)
	hooked := &hookedStore{Store: f.db, failClipDelete: boom}

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if exists(f.at("c-boom.mp4")) {
		t.Fatal("the failed clip's file should be gone, it was unlinked before the row delete")
	}
	// The row keeps its dangling path, so a later sweep's miss flow drops it.
	if c, ok := f.clip(boom); !ok || c.VideoPath != f.at("c-boom.mp4") {
		t.Fatalf("failed clip row = %+v, %v", c, ok)
	}
	if f.clipExists(second) || exists(f.at("c-second.mp4")) {
		t.Fatal("the second clip should be swept")
	}
	if !f.clipExists(third) || !exists(f.at("c-third.mp4")) {
		t.Fatal("the pass must not evict an extra clip to offset already-deleted bytes")
	}
	if result.FreedBytes != unit || result.TotalAfterBytes != unit {
		t.Fatalf("result = %+v", result)
	}
}

func TestAnUndeletableClipKeepsItsRowAndOtherClipsAreStillSwept(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	unit := 6 * gib / 10
	match := f.parentMatch()
	undeletablePath := f.at("c-undeletable.mp4")
	undeletable(t, undeletablePath)
	emptyFile(t, undeletablePath+".jpg")
	stuck := f.insertClip(match, undeletablePath, undeletablePath+".jpg", nil, 100, false)
	second := f.seedClipHere(match, "c-second.mp4", "c-second.jpg", unit, 200, false)
	third := f.seedClipHere(match, "c-third.mp4", "c-third.jpg", unit, 300, false)

	result := f.sweep(f.sweeper())

	if c, ok := f.clip(stuck); !ok || c.VideoPath != undeletablePath {
		t.Fatalf("a failed unlink must leave the row referencing its intact file: %+v, %v", c, ok)
	}
	if info, err := os.Stat(undeletablePath); err != nil || !info.IsDir() {
		t.Fatal("the undeletable folder should survive")
	}
	if f.clipExists(second) || exists(f.at("c-second.mp4")) {
		t.Fatal("the next clip should be swept")
	}
	if !f.clipExists(third) || !exists(f.at("c-third.mp4")) {
		t.Fatal("the newest clip should survive")
	}
	if result.FreedBytes != unit {
		t.Fatalf("freed = %d, want %d", result.FreedBytes, unit)
	}
}

// pendingDeletes stands in for exFAT, where a file deleted while another handle has it open stays
// listed until that handle closes, and fails to stat with access denied meanwhile.
func pendingDeletes(o *SweeperOptions) {
	o.FileSize = func(path string) (int64, error) {
		size, err := statSize(path)
		if errors.Is(err, fs.ErrNotExist) {
			return 0, &fs.PathError{Op: "GetFileAttributesEx", Path: path, Err: windows.ERROR_ACCESS_DENIED}
		}
		return size, err
	}
}

func TestARecordingWhoseDeleteIsPendingCountsAsGone(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	oldest := f.seed("old.mp4", "old.jpg", gib, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib, 2_000, false)

	result := f.sweep(f.sweeper(pendingDeletes))

	if !reflect.DeepEqual(result.DeletedIDs, []int64{oldest}) || result.TotalAfterBytes != gib {
		t.Fatalf("result = %+v, only the oldest should go", result)
	}
	if f.match(oldest).VideoPath != "" {
		t.Fatal("the swept row should stay pruned")
	}
	if !exists(f.at("new.mp4")) || f.match(newer).VideoPath == "" {
		t.Fatal("the newer recording should survive, the budget was met")
	}
}

func TestAClipWhoseDeleteIsPendingCountsAsGone(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	unit := 6 * gib / 10
	parent := f.parentMatch()
	oldest := f.seedClipHere(parent, "c-old.mp4", "c-old.jpg", unit, 100, false)
	newer := f.seedClipHere(parent, "c-new.mp4", "c-new.jpg", unit, 200, false)

	f.sweep(f.sweeper(pendingDeletes))

	if f.clipExists(oldest) {
		t.Fatal("the swept clip's row should be deleted")
	}
	if !exists(f.at("c-new.mp4")) || !f.clipExists(newer) {
		t.Fatal("the newer clip should survive, the budget was met")
	}
}

func TestTheSweepMeasuresTheRealFileSizeOverAStaleRowSize(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	stale := f.seedMatch(f.videoDir, "", "stale.mp4", "stale.jpg", 2*gib, 0, 1_000, false)

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{stale}) || result.FreedBytes != 2*gib {
		t.Fatalf("result = %+v", result)
	}
	if exists(f.at("stale.mp4")) || f.match(stale).VideoPath != "" {
		t.Fatal("the recording should be swept")
	}
}

func TestAnUndeletablePathKeepsItsRowForTheNextSweep(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	const badPath = "bad\x00video.mp4"
	id := f.insertMatch(badPath, "", ptr(2*gib), false, 1_000)

	result := f.sweep(f.sweeper())

	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 {
		t.Fatalf("result = %+v", result)
	}
	if got := f.match(id).VideoPath; got != badPath {
		t.Fatalf("video path = %q", got)
	}
}

func TestAFailedVideoDeleteLeavesTheThumbnailAndItsPath(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	videoPath := f.at("u-video.mp4")
	thumbPath := f.at("u-thumb.jpg")
	undeletable(t, videoPath)
	emptyFile(t, thumbPath)
	stuck := f.insertMatch(videoPath, thumbPath, nil, false, 1_000)
	realVod := f.seed("real.mp4", "real.jpg", 2*gib, 2_000, false)

	f.sweep(f.sweeper())

	if !exists(thumbPath) {
		t.Fatal("a failed video delete must leave the thumbnail intact")
	}
	row := f.match(stuck)
	if row.VideoPath != videoPath || row.ThumbPath != thumbPath {
		t.Fatalf("row = %+v", row)
	}
	if f.match(realVod).VideoPath != "" || exists(f.at("real.mp4")) {
		t.Fatal("the pass should go on to sweep the real recording")
	}
}

type processEnded struct{}

// sweepUntilTheProcessEnds runs a sweep that a hook ends part way by panicking with processEnded.
func sweepUntilTheProcessEnds(t *testing.T, s *Sweeper) {
	t.Helper()
	defer func() {
		if _, ended := recover().(processEnded); !ended {
			t.Fatal("the sweep never reached the point where the process ends")
		}
	}()
	s.Sweep(ctx)
}

// The app quits or installs an update mid-eviction and the process ends outright. The row must not be
// pruned by then: a row pruned while its file is still there is counted and swept by nothing again,
// and the next boot doesn't adopt a file from before its folder's floor.
func TestASweepCutOffBeforeTheUnlinkLeavesTheRowPointingAtItsFile(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	oldest := f.seed("old.mp4", "old.jpg", 2*gib, 1_000, false)
	hooked := &hookedStore{Store: f.db, afterMatchClaim: func() { panic(processEnded{}) }}

	sweepUntilTheProcessEnds(t, f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if !exists(f.at("old.mp4")) || !exists(f.at("old.jpg")) {
		t.Fatal("nothing was deleted yet")
	}
	row := f.match(oldest)
	if row.VideoPath != f.at("old.mp4") || row.ThumbPath != f.at("old.jpg") || row.FileSizeBytes == nil || *row.FileSizeBytes != 2*gib {
		t.Fatalf("row = %+v, it must still point at its files", row)
	}
}

func TestARowIsPrunedOnlyOnceItsVideoIsGone(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	oldest := f.seed("old.mp4", "old.jpg", 2*gib, 1_000, false)
	video := f.at("old.mp4")
	// The unlink's own check that the file is gone runs right after the delete.
	var duringUnlink []string
	observe := func(o *SweeperOptions) {
		o.FileSize = func(path string) (int64, error) {
			size, err := statSize(path)
			if path == video && errors.Is(err, fs.ErrNotExist) {
				duringUnlink = append(duringUnlink, f.match(oldest).VideoPath)
			}
			return size, err
		}
	}

	result := f.sweep(f.sweeper(observe))

	if !reflect.DeepEqual(duringUnlink, []string{video}) {
		t.Fatalf("the row read %q while its video was being deleted, want it still pointing there", duringUnlink)
	}
	if !reflect.DeepEqual(result.DeletedIDs, []int64{oldest}) || f.match(oldest).VideoPath != "" || exists(f.at("old.jpg")) {
		t.Fatalf("result = %+v, the recording should be swept and its row pruned", result)
	}
}

// The prune comes after the unlink, so it can fail with the video already gone (a SQLITE_BUSY, an I/O
// error or a full disk under the database). Those bytes are gone all the same, and crediting them ends
// the pass where a clean one would end. The row keeps its path for the missing-file check, which the
// next boot's sweeps run like any other.
func TestAPruneThatFailsOnceTheVideoIsGoneStillCreditsItsBytes(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(2)
	oldest := f.seed("old.mp4", "old.jpg", 2*gib, 1_000, false)
	mid := f.seed("mid.mp4", "mid.jpg", gib, 2_000, false)
	newest := f.seed("new.mp4", "new.jpg", gib, 3_000, false)
	if _, err := f.db.InsertMarker(ctx, oldest, "kill", 10, nil, "", "gsi"); err != nil {
		t.Fatal(err)
	}
	hooked := &hookedStore{Store: f.db, failPrune: true}

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if exists(f.at("old.mp4")) || exists(f.at("old.jpg")) {
		t.Fatal("the video and its thumbnail should be gone")
	}
	if got := f.match(oldest).VideoPath; got != f.at("old.mp4") {
		t.Fatalf("row = %q, it keeps its path until the missing-file check", got)
	}
	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 || result.TotalAfterBytes != 2*gib {
		t.Fatalf("result = %+v, nothing was fully evicted but the bytes are gone", result)
	}
	if !exists(f.at("mid.mp4")) || !exists(f.at("new.mp4")) {
		t.Fatal("a newer recording was evicted to offset bytes already freed")
	}

	nextBoot := f.sweeper() // a fresh sweeper: no misses remembered
	f.sweep(nextBoot)
	if got := f.match(oldest).VideoPath; got != f.at("old.mp4") {
		t.Fatalf("a single miss must not strip the row's path, got %q", got)
	}
	f.now.Add(31 * 60_000)
	f.sweep(nextBoot)

	reconciled := f.match(oldest)
	if reconciled.VideoPath != "" || reconciled.ThumbPath != "" || reconciled.FileSizeBytes != nil {
		t.Fatalf("reconciled = %+v", reconciled)
	}
	if markers, err := f.db.FindMarkers(ctx, oldest); err != nil || len(markers) != 1 {
		t.Fatalf("markers = %v, %v", markers, err)
	}
	if f.match(mid).VideoPath == "" || f.match(newest).VideoPath == "" {
		t.Fatal("the newer recordings should be kept")
	}
}

// The archiver or the recorder can repoint a row after the sweep read its candidates. The claim
// refuses it, so the file it pointed at isn't deleted and the row keeps its new path.
func TestARecordingRepointedAfterTheCandidateReadIsNeverDeleted(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	oldest := f.seed("old.mp4", "old.jpg", 2*gib, 1_000, false)
	moved := f.at("moved.mp4")
	sparseFile(t, moved, 2*gib)
	hooked := &hookedStore{Store: f.db}
	hooked.afterMatchCandidates = func() {
		if _, err := f.db.UpdateVideoPath(ctx, oldest, moved, f.at("old.jpg")); err != nil {
			t.Error(err)
		}
	}

	f.sweep(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if !exists(f.at("old.mp4")) || !exists(moved) || !exists(f.at("old.jpg")) {
		t.Fatal("a file whose row was repointed was deleted")
	}
	if row := f.match(oldest); row.VideoPath != moved || row.ThumbPath != f.at("old.jpg") {
		t.Fatalf("row = %+v, it must keep its new path", row)
	}
}

func TestAStarredRecordingIsNeverSwept(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	starred := f.seed("star.mp4", "star.jpg", 2*gib, 1_000, true)

	result := f.sweep(f.sweeper())

	if len(result.DeletedIDs) != 0 || !exists(f.at("star.mp4")) || f.match(starred).VideoPath == "" {
		t.Fatalf("the starred recording should be untouched: %+v", result)
	}
}

func TestTheProtectedRecordingIsSkippedEvenWhenOldest(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	protected := f.seed("rec.mp4", "rec.jpg", gib, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib, 2_000, false)

	result, err := f.sweeper().SweepProtecting(ctx, protected)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(result.DeletedIDs, []int64{newer}) {
		t.Fatalf("deleted = %v", result.DeletedIDs)
	}
	if !exists(f.at("rec.mp4")) || f.match(protected).VideoPath == "" {
		t.Fatal("the protected recording should be untouched")
	}
}

func TestASweepUnderTheCapDoesNothingAndPublishesNothing(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(50)
	f.seed("small.mp4", "small.jpg", 1024, 1_000, false)

	result := f.sweep(f.sweeper())

	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 || !exists(f.at("small.mp4")) {
		t.Fatalf("result = %+v", result)
	}
	if got := f.events.ofKind("retention.swept"); len(got) != 0 {
		t.Fatalf("published %v", got)
	}
}

func TestASweepPublishesTheSweptEventWithTheFreedBytesAndIDs(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	oldest := f.seed("old.mp4", "old.jpg", 2*gib, 1_000, false)

	f.sweep(f.sweeper())

	events := f.events.ofKind("retention.swept")
	if len(events) != 1 {
		t.Fatalf("events = %v", events)
	}
	want := map[string]any{"freedBytes": 2 * gib, "deletedIds": []int64{oldest}}
	if !reflect.DeepEqual(events[0], want) {
		t.Fatalf("payload = %#v", events[0])
	}
}

func TestAClipOnlySweepPublishesAnEmptyIDListNotNull(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	f.seedClipHere(f.parentMatch(), "c.mp4", "c.jpg", 2*gib, 100, false)

	f.sweep(f.sweeper())

	events := f.events.ofKind("retention.swept")
	if len(events) != 1 {
		t.Fatalf("events = %v", events)
	}
	if ids, ok := events[0]["deletedIds"].([]int64); !ok || ids == nil || len(ids) != 0 {
		t.Fatalf("deletedIds = %#v", events[0]["deletedIds"])
	}
}

func TestTheBudgetIsTheSumOfCapsAndTheGloballyOldestGoesFirst(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	archive := f.addArchive("archive", 1)
	oldestOnArchive := f.seedMatch(archive, "", "old.mp4", "old.jpg", 3*gib/2, 3*gib/2, 1_000, false)
	newerOnActive := f.seed("new.mp4", "new.jpg", gib, 2_000, false)

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{oldestOnArchive}) {
		t.Fatalf("deleted = %v", result.DeletedIDs)
	}
	if exists(filepath.Join(archive, "old.mp4")) || !exists(f.at("new.mp4")) || f.match(newerOnActive).VideoPath == "" {
		t.Fatal("only the globally oldest should go")
	}
	if result.TotalAfterBytes != gib {
		t.Fatalf("total after = %d", result.TotalAfterBytes)
	}
}

func TestACapLargerThanTheDiskIsClampedSoEvictionStillFires(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(500)
	space := diskSpaceFrom(map[string][2]uint64{settings.NormalizePath(f.videoDir): {uint64(100 * gib), uint64(gib)}})
	oldest := f.seed("old.mp4", "old.jpg", 3*gib/2, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib/2, 2_000, false)

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.DiskSpace = space }))

	if result.CapBytes != gib || !reflect.DeepEqual(result.DeletedIDs, []int64{oldest}) {
		t.Fatalf("result = %+v", result)
	}
	if exists(f.at("old.mp4")) || f.match(oldest).VideoPath != "" {
		t.Fatal("the oldest should be swept")
	}
	if !exists(f.at("new.mp4")) || f.match(newer).VideoPath == "" || result.TotalAfterBytes != gib/2 {
		t.Fatalf("the newer should survive: %+v", result)
	}
}

func TestAnUnmeasurableArchiveDriveAddsNoBudget(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	unplugged := filepath.Join(f.root, "unplugged-archive")
	f.update(func(s *settings.Settings) {
		s.StorageLocations = []settings.StorageLocation{{ID: "a", Path: unplugged, CapGB: 500}}
	})
	space := diskSpaceFrom(map[string][2]uint64{settings.NormalizePath(f.videoDir): {uint64(100 * gib), uint64(gib)}})
	oldest := f.seed("old.mp4", "old.jpg", 3*gib/2, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib/2, 2_000, false)

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.DiskSpace = space }))

	if result.CapBytes != gib {
		t.Fatalf("cap = %d, an unplugged archive must add no headroom", result.CapBytes)
	}
	if !reflect.DeepEqual(result.DeletedIDs, []int64{oldest}) || exists(f.at("old.mp4")) || f.match(newer).VideoPath == "" {
		t.Fatalf("result = %+v", result)
	}
}

func TestARecordingOnAnUnpluggedDriveIsNeverOrphaned(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	offlineFile := filepath.Join(f.root, "unplugged-archive", "old.mp4")
	offline := f.insertMatch(offlineFile, "", ptr(2*gib), false, 1_000)
	active := f.seed("new.mp4", "new.jpg", 2*gib, 2_000, false)

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{active}) || f.match(active).VideoPath != "" {
		t.Fatalf("result = %+v", result)
	}
	if got := f.match(offline).VideoPath; got != offlineFile {
		t.Fatalf("a recording on an unplugged drive must never be orphaned, path = %q", got)
	}
}

// asDriveRoot has a sweeper, and an archiver built on it, take dir for a drive's root, as `E:\` is.
func asDriveRoot(s *Sweeper, dir string) *Sweeper {
	s.isVolumeRoot = func(d string) bool { return settings.NormalizePath(d) == settings.NormalizePath(dir) }
	return s
}

func TestOnlyADrivesRootIsAVolumeRoot(t *testing.T) {
	for dir, want := range map[string]bool{
		`E:\`: true, `E:`: true, `e:/`: true, `\\nas\share\`: true, `\\nas\share`: true,
		`E:\Videos`: false, `E:\Videos\`: false, `\\nas\share\videos`: false, `videos`: false, ``: false,
	} {
		if got := isVolumeRoot(dir); got != want {
			t.Errorf("isVolumeRoot(%q) = %v, want %v", dir, got, want)
		}
	}
}

// The archive drive at a drive's root is unplugged and a USB stick takes its letter: the folder is
// there, the archived files aren't. Nothing shows the drive is the library's, so every row keeps its
// path, starred or not, for when the real drive is back.
func TestRecordingsAtADriveRootKeepTheirRowsWhenAnotherDriveTakesItsLetter(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(50)
	archive := f.addArchive("e", 10)
	thumbs := filepath.Join(archive, "thumbs")
	starred := f.seedMatch(archive, thumbs, "1-a.mp4", "1-a.jpg", 1024, 1024, 1_000, true)
	unstarred := f.seedMatch(archive, thumbs, "2-b.mp4", "2-b.jpg", 1024, 1024, 2_000, false)
	clip := f.seedClip(archive, thumbs, unstarred, "clip-1-c.mp4", "clip-1-c.jpg", 1024, 1024, 3_000, false)
	before := map[int64]store.Match{starred: f.match(starred), unstarred: f.match(unstarred)}
	if err := os.RemoveAll(archive); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(archive, 0o755); err != nil { // the stick's own root
		t.Fatal(err)
	}
	sweeper := asDriveRoot(f.sweeper(), archive)

	f.sweep(sweeper)
	f.now.Add(31 * 60_000)
	f.sweep(sweeper)

	for id, was := range before {
		if row := f.match(id); row.VideoPath != was.VideoPath || row.ThumbPath != was.ThumbPath {
			t.Errorf("row %d = %+v, its paths must be kept", id, row)
		}
	}
	if !f.clipExists(clip) {
		t.Error("the clip's row must be kept")
	}
}

// One archived file still there shows the drive is the library's, so a file gone from it was deleted
// by hand and its row is caught up as on any other folder.
func TestAFileGoneFromADriveRootHoldingAnotherOfTheLibrarysFilesIsReconciled(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(50)
	archive := f.addArchive("e", 10)
	gone := f.seedMatch(archive, archive, "1-a.mp4", "1-a.jpg", 1024, 1024, 1_000, false)
	kept := f.seedMatch(archive, archive, "2-b.mp4", "2-b.jpg", 1024, 1024, 2_000, false)
	for _, name := range []string{"1-a.mp4", "1-a.jpg"} {
		if err := os.Remove(filepath.Join(archive, name)); err != nil {
			t.Fatal(err)
		}
	}
	sweeper := asDriveRoot(f.sweeper(), archive)

	f.sweep(sweeper)
	f.now.Add(31 * 60_000)
	f.sweep(sweeper)

	if row := f.match(gone); row.VideoPath != "" {
		t.Fatalf("row = %+v, the file deleted by hand should be reconciled", row)
	}
	if f.match(kept).VideoPath != filepath.Join(archive, "2-b.mp4") {
		t.Fatal("the recording still there should be untouched")
	}
}

// With no other file of the library under a drive's root, nothing tells that drive from a stand-in,
// so a lone recording the user deleted by hand keeps its row.
func TestALoneFileGoneFromADriveRootKeepsItsRow(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(50)
	archive := f.addArchive("e", 10)
	file := filepath.Join(archive, "1-a.mp4")
	lone := f.insertMatch(file, "", ptr(1024), false, 1_000)
	sweeper := asDriveRoot(f.sweeper(), archive)

	f.sweep(sweeper)
	f.now.Add(31 * 60_000)
	f.sweep(sweeper)

	if got := f.match(lone).VideoPath; got != file {
		t.Fatalf("path = %q, the row must be kept", got)
	}
}

func TestAnOfflineClipsBytesDoNotEvictReachableRecordings(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	reachable := f.seed("keep.mp4", "keep.jpg", gib/2, 2_000, false)
	offlineFile := filepath.Join(f.root, "unplugged-archive", "offline-clip.mp4")
	offlineClip := f.insertClip(reachable, offlineFile, "", ptr(gib), 100, false)

	result := f.sweep(f.sweeper())

	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 {
		t.Fatalf("result = %+v", result)
	}
	if !exists(f.at("keep.mp4")) || f.match(reachable).VideoPath == "" || !f.clipExists(offlineClip) {
		t.Fatal("nothing should be touched")
	}
}

// removeArchives takes every archive drive out of the settings, as a save without them does.
func (f *fixture) removeArchives() {
	f.update(func(s *settings.Settings) {
		outgoing := s.StorageLocations
		s.StorageLocations = nil
		settings.RecordPreviousArchiveDirs(s, outgoing)
	})
}

// Its cap went with the drive, so anything counted there would be swept down to the main cap.
func TestRecordingsOnARemovedArchiveDriveAreNeitherSweptNorCounted(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(2)
	archive := f.addArchive("archive", 100)
	var archived []int64
	for i, name := range []string{"1-a", "2-b", "3-c"} {
		archived = append(archived, f.seedMatch(archive, "", name+".mp4", name+".jpg", 2*gib, 2*gib, int64(1_000+i), false))
	}
	clip := f.seedClip(archive, "", archived[0], "clip-1-a.mp4", "clip-1-a.jpg", gib, gib, 1_000, false)
	older := f.seed("older.mp4", "older.jpg", gib, 2_000, false)
	newer := f.seed("newer.mp4", "newer.jpg", 2*gib, 3_000, false)
	f.removeArchives()

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{older}) || result.TotalAfterBytes != 2*gib {
		t.Fatalf("result = %+v, want only the oldest recording of the video folder swept", result)
	}
	for _, id := range archived {
		if path := f.match(id).VideoPath; path == "" || !exists(path) {
			t.Fatalf("recording %d on the removed drive was swept", id)
		}
	}
	if !f.clipExists(clip) || !exists(filepath.Join(archive, "clip-1-a.mp4")) {
		t.Fatal("the clip on the removed drive was swept")
	}
	if f.match(newer).VideoPath == "" {
		t.Fatal("the newer recording was swept too")
	}
}

// Added back, the drive has a cap again and the sweep keeps it to that.
func TestAnArchiveDriveAddedBackIsSweptAgain(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	archive := f.addArchive("archive", 100)
	oldest := f.seedMatch(archive, "", "1-a.mp4", "1-a.jpg", 2*gib, 2*gib, 1_000, false)
	f.seedMatch(archive, "", "2-b.mp4", "2-b.jpg", 2*gib, 2*gib, 2_000, false)
	f.removeArchives()
	f.addArchive("archive", 1)
	f.update(func(s *settings.Settings) { settings.RecordPreviousArchiveDirs(s, nil) })

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{oldest}) {
		t.Fatalf("result = %+v, want the oldest swept", result)
	}
}

// The pass has read its budget when the save lands, and reads the library next.
func TestAnArchiveDriveAddedBackDuringAPassIsNotSweptToTheOldBudget(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	archive := f.addArchive("archive", 100)
	f.seedMatch(archive, "", "1-a.mp4", "1-a.jpg", 2*gib, 2*gib, 1_000, false)
	f.removeArchives()
	addedBack := false
	sweeper := f.sweeper(func(o *SweeperOptions) {
		o.DiskSpace = func(string) (uint64, uint64, error) {
			if !addedBack {
				addedBack = true
				f.addArchive("archive", 100)
			}
			return uint64(500 * gib), uint64(500 * gib), nil
		}
	})

	result := f.sweep(sweeper)

	if !addedBack || len(result.DeletedIDs) != 0 {
		t.Fatalf("result = %+v, want nothing swept", result)
	}
}

// The main cap still covers the recordings a moved video folder leaves behind.
func TestRecordingsInAFormerVideoFolderAreStillSwept(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	old := f.seed("old.mp4", "old.jpg", 2*gib, 1_000, false)
	f.update(func(s *settings.Settings) {
		outgoing := s.VideoDir
		s.VideoDir = filepath.Join(f.root, "new-video")
		settings.RecordPreviousVideoDir(s, outgoing)
	})

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{old}) {
		t.Fatalf("result = %+v, want the recording in the former video folder swept", result)
	}
}

// outsideEveryRoot adds a row whose file lies in a folder no setting names, as a tampered row or a
// library imported with a folder missing from its settings would.
func (f *fixture) outsideEveryRoot(size, playedAt int64) (id int64, file string) {
	f.t.Helper()
	dir := filepath.Join(f.root, "outside-all-roots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	file = filepath.Join(dir, "tampered.mp4")
	sparseFile(f.t, file, size)
	return f.insertMatch(file, "", ptr(size), false, playedAt), file
}

// The pass walks past the oldest row, which it may not delete, and sweeps the oldest it may.
func TestAFileOutsideEveryStorageRootIsNeitherDeletedNorPruned(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	outside, outsideFile := f.outsideEveryRoot(3*gib/2, 1_000)
	older := f.seed("older.mp4", "older.jpg", gib, 2_000, false)
	newer := f.seed("newer.mp4", "newer.jpg", gib, 3_000, false)

	result := f.sweep(f.sweeper())

	if !exists(outsideFile) || f.match(outside).VideoPath != outsideFile {
		t.Fatal("a file outside all storage roots must never be deleted or pruned")
	}
	if !reflect.DeepEqual(result.DeletedIDs, []int64{older}) || result.FreedBytes != gib {
		t.Fatalf("the sweep should go on to the oldest in-root recording: %+v", result)
	}
	if f.match(newer).VideoPath == "" {
		t.Fatal("the newer in-root recording was swept too")
	}
}

// 0.1.x counted such a file toward the budget. It can't be deleted, so its bytes never came off, and
// the pass went on to delete recordings that fit the cap on their own, every hour, for nothing.
func TestAFileOutsideEveryStorageRootDoesNotCountAgainstTheBudget(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	_, outsideFile := f.outsideEveryRoot(3*gib/2, 1_000)
	inRoot := f.seed("in-root.mp4", "in-root.jpg", gib, 2_000, false)

	result := f.sweep(f.sweeper())

	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 || result.TotalAfterBytes != gib {
		t.Fatalf("result = %+v, want nothing swept and only the in-root gigabyte counted", result)
	}
	if !exists(outsideFile) || !exists(f.at("in-root.mp4")) || f.match(inRoot).VideoPath == "" {
		t.Fatal("a recording that fits the cap was swept to make room for bytes that can't be freed")
	}
}

func TestAMissingRecordingCountsZeroAndItsRowIsReconciledOnAnAgedLaterSweep(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	sweeper := f.sweeper()
	phantomFile := f.at("phantom.mp4") // never created
	phantom := f.insertMatch(phantomFile, "", ptr(2*gib), false, 1_000)
	if _, err := f.db.InsertMarker(ctx, phantom, "death", 42, nil, "", "gsi"); err != nil {
		t.Fatal(err)
	}
	realID := f.seed("real.mp4", "real.jpg", gib/2, 2_000, false)

	first := f.sweep(sweeper)

	if len(first.DeletedIDs) != 0 || first.FreedBytes != 0 || !exists(f.at("real.mp4")) {
		t.Fatalf("a real recording must never be evicted to offset phantom bytes: %+v", first)
	}
	if got := f.match(phantom).VideoPath; got != phantomFile {
		t.Fatalf("a single miss must not strip the row's path, got %q", got)
	}

	f.now.Add(31 * 60_000)
	second := f.sweep(sweeper)

	if len(second.DeletedIDs) != 0 || second.FreedBytes != 0 || f.match(realID).VideoPath == "" {
		t.Fatalf("second = %+v", second)
	}
	reconciled := f.match(phantom)
	if reconciled.VideoPath != "" || reconciled.ThumbPath != "" || reconciled.FileSizeBytes != nil {
		t.Fatalf("reconciled = %+v", reconciled)
	}
	if markers, err := f.db.FindMarkers(ctx, phantom); err != nil || len(markers) != 1 {
		t.Fatalf("markers = %v, %v", markers, err)
	}
}

func TestAMissingStarredRecordingIsReconciledToo(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	sweeper := f.sweeper()
	phantomFile := f.at("starred-phantom.mp4")
	starred := f.insertMatch(phantomFile, "", ptr(2*gib), true, 1_000)
	realID := f.seed("real.mp4", "real.jpg", gib/2, 2_000, false)

	first := f.sweep(sweeper)
	if len(first.DeletedIDs) != 0 || first.FreedBytes != 0 || f.match(starred).VideoPath != phantomFile {
		t.Fatalf("first = %+v", first)
	}

	f.now.Add(31 * 60_000)
	second := f.sweep(sweeper)

	if len(second.DeletedIDs) != 0 || second.FreedBytes != 0 || !exists(f.at("real.mp4")) || f.match(realID).VideoPath == "" {
		t.Fatalf("second = %+v", second)
	}
	reconciled := f.match(starred)
	if reconciled.VideoPath != "" || reconciled.FileSizeBytes != nil || !reconciled.Starred {
		t.Fatalf("reconciled = %+v", reconciled)
	}
}

func TestAMissingClipCountsZeroAndItsRowIsDroppedOnAnAgedLaterSweep(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	sweeper := f.sweeper()
	realVod := f.seed("keep.mp4", "keep.jpg", gib/2, 2_000, false)
	phantomFile := f.at("phantom-clip.mp4")
	phantom := f.insertClip(realVod, phantomFile, "", ptr(2*gib), 100, false)

	first := f.sweep(sweeper)

	if len(first.DeletedIDs) != 0 || first.FreedBytes != 0 || !exists(f.at("keep.mp4")) {
		t.Fatalf("first = %+v", first)
	}
	if c, ok := f.clip(phantom); !ok || c.VideoPath != phantomFile {
		t.Fatal("a single miss must keep the clip row")
	}

	f.now.Add(31 * 60_000)
	second := f.sweep(sweeper)

	if len(second.DeletedIDs) != 0 || second.FreedBytes != 0 || f.match(realVod).VideoPath == "" {
		t.Fatalf("second = %+v", second)
	}
	if f.clipExists(phantom) {
		t.Fatal("the confirmed miss should drop the clip row")
	}
}

func TestARecordingStarredAfterTheCandidateReadIsNeverDeleted(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	oldest := f.seed("old.mp4", "old.jpg", 2*gib, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib, 2_000, false)
	hooked := &hookedStore{Store: f.db}
	hooked.afterMatchCandidates = func() {
		if _, err := f.db.SetMatchStarred(ctx, oldest, true); err != nil {
			t.Error(err)
		}
	}

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if !exists(f.at("old.mp4")) {
		t.Fatal("a recording starred after the candidate read must never be deleted")
	}
	survivor := f.match(oldest)
	if survivor.VideoPath == "" || !survivor.Starred {
		t.Fatalf("survivor = %+v", survivor)
	}
	if !reflect.DeepEqual(result.DeletedIDs, []int64{newer}) || result.FreedBytes != gib || exists(f.at("new.mp4")) {
		t.Fatalf("the next candidate should go: %+v", result)
	}
}

func TestAClipStarredAfterTheCandidateReadIsNeverDeleted(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	match := f.parentMatch()
	oldest := f.seedClipHere(match, "c-old.mp4", "c-old.jpg", 2*gib, 100, false)
	newer := f.seedClipHere(match, "c-new.mp4", "c-new.jpg", gib, 200, false)
	hooked := &hookedStore{Store: f.db}
	hooked.afterClipCandidates = func() {
		if _, err := f.db.SetClipStarred(ctx, oldest, true); err != nil {
			t.Error(err)
		}
	}

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if !exists(f.at("c-old.mp4")) {
		t.Fatal("a clip starred after the candidate read must never be deleted")
	}
	if c, ok := f.clip(oldest); !ok || c.VideoPath == "" || !c.Starred {
		t.Fatalf("survivor = %+v, %v", c, ok)
	}
	if f.clipExists(newer) || exists(f.at("c-new.mp4")) || result.FreedBytes != gib {
		t.Fatalf("the next clip should go: %+v", result)
	}
}

func TestARecordingVanishingMidPassIsRefundedSoTheNextOneSurvives(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	vanishing := f.seed("vanish.mp4", "vanish.jpg", 2*gib, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib, 2_000, false)
	hooked := &hookedStore{Store: f.db}
	hooked.afterMatchCandidates = func() {
		if err := os.Remove(f.at("vanish.mp4")); err != nil {
			t.Error(err)
		}
	}

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 {
		t.Fatalf("result = %+v", result)
	}
	if !exists(f.at("new.mp4")) || f.match(newer).VideoPath == "" {
		t.Fatal("the next victim must not be evicted to offset already-gone bytes")
	}
	if f.match(vanishing).VideoPath == "" {
		t.Fatal("a first miss keeps the path")
	}
	if result.TotalAfterBytes != gib {
		t.Fatalf("total after = %d", result.TotalAfterBytes)
	}
}

func TestAClipVanishingMidPassIsRefundedSoTheNextOneSurvives(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	match := f.parentMatch()
	vanishing := f.seedClipHere(match, "c-vanish.mp4", "c-vanish.jpg", 2*gib, 100, false)
	survivor := f.seedClipHere(match, "c-keep.mp4", "c-keep.jpg", gib, 200, false)
	hooked := &hookedStore{Store: f.db}
	hooked.afterClipCandidates = func() {
		if err := os.Remove(f.at("c-vanish.mp4")); err != nil {
			t.Error(err)
		}
	}

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }))

	if result.FreedBytes != 0 || !exists(f.at("c-keep.mp4")) || !f.clipExists(survivor) {
		t.Fatalf("the next clip must not be evicted to offset already-gone bytes: %+v", result)
	}
	if c, ok := f.clip(vanishing); !ok || c.VideoPath == "" {
		t.Fatal("a first miss keeps the clip row")
	}
	if result.TotalAfterBytes != gib {
		t.Fatalf("total after = %d", result.TotalAfterBytes)
	}
}

func TestAReappearingFileKeepsItsRowAndRestartsTheMissClock(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(50) // no eviction pressure
	vod := f.at("starred.mp4")
	starred := f.seed("starred.mp4", "starred.jpg", 1024, 1_000, true)
	elsewhere := filepath.Join(f.root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	away := filepath.Join(elsewhere, "starred.mp4")
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	sweeper := f.sweeper()

	move(vod, away)
	f.sweep(sweeper)
	if f.match(starred).VideoPath != vod {
		t.Fatal("a single miss must not strip the row")
	}

	f.now.Add(31 * 60_000)
	move(away, vod)
	f.sweep(sweeper)
	if f.match(starred).VideoPath != vod {
		t.Fatal("a present file keeps its row")
	}

	// The clock moves past the floor before every sweep, so only the reset keeps this row.
	f.now.Add(31 * 60_000)
	move(vod, away)
	f.sweep(sweeper)
	if f.match(starred).VideoPath != vod {
		t.Fatal("a presence in between must reset the miss-confirmation clock")
	}

	f.now.Add(31 * 60_000)
	f.sweep(sweeper)
	reconciled := f.match(starred)
	if reconciled.VideoPath != "" || !reconciled.Starred {
		t.Fatalf("reconciled = %+v", reconciled)
	}
}

func TestALaterPassBeforeThirtyMinutesCannotConfirmAMiss(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(50)
	vod := f.at("starred.mp4")
	starred := f.seed("starred.mp4", "starred.jpg", 1024, 1_000, true)
	sweeper := f.sweeper()

	if err := os.Remove(vod); err != nil {
		t.Fatal(err)
	}
	f.sweep(sweeper)

	f.now.Add(2 * 60_000) // an archiver-paced pass
	f.sweep(sweeper)
	if f.match(starred).VideoPath != vod {
		t.Fatal("a later pass must not confirm a two-minute-old miss")
	}

	f.now.Add(29 * 60_000)
	f.sweep(sweeper)
	reconciled := f.match(starred)
	if reconciled.VideoPath != "" || !reconciled.Starred {
		t.Fatalf("reconciled = %+v", reconciled)
	}
}

func TestAnAmbiguousStatSkipsEvictionForTheCycle(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	flaky := f.seed("flaky.mp4", "flaky.jpg", 2*gib, 1_000, false)
	healthy := f.seed("healthy.mp4", "healthy.jpg", gib, 2_000, false)
	failingStat := func(path string) (int64, error) {
		if filepath.Base(path) == "flaky.mp4" {
			return 0, errors.New("simulated I/O error")
		}
		return statSize(path)
	}

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.FileSize = failingStat }))

	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 {
		t.Fatalf("result = %+v", result)
	}
	if !exists(f.at("flaky.mp4")) || !exists(f.at("healthy.mp4")) || f.match(flaky).VideoPath == "" || f.match(healthy).VideoPath == "" {
		t.Fatal("nothing should be deleted this cycle")
	}
	if got := f.events.ofKind("retention.swept"); len(got) != 0 {
		t.Fatalf("published %v", got)
	}
}

func TestTheScheduledPassRunsTheFreeSpaceCheck(t *testing.T) {
	f := newSweepFixture(t)
	lowDisk := func(string) (uint64, uint64, error) { return uint64(gib), uint64(100 * gib), nil }

	f.sweeper(func(o *SweeperOptions) { o.DiskSpace = lowDisk }).Pass(ctx)

	events := f.events.ofKind("error")
	if len(events) != 1 || events[0]["scope"] != "disk" {
		t.Fatalf("events = %v", events)
	}
}

func TestTheFreeSpaceCheckRecordsAndClearsTheLowDiskState(t *testing.T) {
	f := newSweepFixture(t)
	state := &LowDiskState{}
	free := uint64(gib)
	f.now.Store(12_345)
	checked := f.sweeper(func(o *SweeperOptions) {
		o.LowDisk = state
		o.DiskSpace = func(string) (uint64, uint64, error) { return free, uint64(100 * gib), nil }
	})

	checked.CheckFreeSpace(ctx)
	current := state.Current()
	if current == nil || current.FreeBytes != gib || current.ThresholdBytes != 5*gib ||
		!strings.Contains(current.Message, "Low disk space") || current.ObservedAtMs != 12_345 {
		t.Fatalf("current = %+v", current)
	}
	if len(f.events.ofKind("error")) != 1 {
		t.Fatal("the frame should still go out")
	}

	// Unknown is not healthy, so a failed probe leaves the last observation.
	f.now.Store(99_999)
	failing := f.sweeper(func(o *SweeperOptions) {
		o.LowDisk = state
		o.DiskSpace = func(string) (uint64, uint64, error) { return 0, 0, errors.New("drive asleep") }
	})
	if got := failing.CheckFreeSpace(ctx); got != "" {
		t.Fatalf("warning = %q", got)
	}
	if current := state.Current(); current == nil || current.ObservedAtMs != 12_345 {
		t.Fatalf("current = %+v", current)
	}

	free = uint64(50 * gib)
	if got := checked.CheckFreeSpace(ctx); got != "" || state.Current() != nil {
		t.Fatalf("a healthy check should clear the state: %q, %+v", got, state.Current())
	}
}

func TestTheFreeSpaceCheckAgainstTheRealDriveNeverFails(t *testing.T) {
	f := newSweepFixture(t)

	warning := f.sweeper().CheckFreeSpace(ctx)

	if warning != "" && !strings.Contains(warning, "Low disk space") {
		t.Fatalf("warning = %q", warning)
	}
}

func TestALowDriveWarnsAndPublishesADiskErrorFrame(t *testing.T) {
	f := newSweepFixture(t)
	lowDisk := func(string) (uint64, uint64, error) { return uint64(gib), uint64(100 * gib), nil }

	warning := f.sweeper(func(o *SweeperOptions) { o.DiskSpace = lowDisk }).CheckFreeSpace(ctx)

	if !strings.Contains(warning, "Low disk space") || !strings.Contains(warning, strconv.FormatInt(gib, 10)) {
		t.Fatalf("warning = %q", warning)
	}
	// Nothing is deleted to make room, so the warning mustn't promise it.
	if !strings.Contains(warning, "Recording stops when the drive is full") || strings.Contains(warning, "pruned") {
		t.Fatalf("warning = %q, want it to say that recording stops", warning)
	}
	events := f.events.ofKind("error")
	if len(events) != 1 {
		t.Fatalf("events = %v", events)
	}
	want := map[string]any{"scope": "disk", "freeBytes": gib, "thresholdBytes": 5 * gib, "message": warning}
	if !reflect.DeepEqual(events[0], want) {
		t.Fatalf("payload = %#v", events[0])
	}
}

func TestRunReturnsWhenTheContextIsCancelled(t *testing.T) {
	f := newSweepFixture(t)
	cancelled, cancel := contextWithCancel()
	cancel()
	done := make(chan struct{})
	go func() {
		f.sweeper().Run(cancelled)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
}

func TestAHugeHandEditedCapNeverWrapsTheBudgetNegative(t *testing.T) {
	// Past what a save accepts, as only a hand-edited settings.json can hold. Multiplied out unchecked
	// it wraps to about -7.7e18, which puts a 1 KB library on a 2 TB drive over budget.
	const huge = 9_999_999_999
	cases := map[string]struct{ activeGB, archiveGB int }{
		"on the active drive": {huge, 10},
		"on an archive drive": {10, huge},
		"on both drives":      {huge, huge},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newSweepFixture(t)
			f.setCapGB(c.activeGB)
			archive := f.addArchive("archive", c.archiveGB)
			twoTB := [2]uint64{uint64(2_000 * gib), uint64(2_000 * gib)}
			space := diskSpaceFrom(map[string][2]uint64{settings.NormalizePath(f.videoDir): twoTB, settings.NormalizePath(archive): twoTB})
			id := f.seed("old.mp4", "old.jpg", 1024, 1_000, false)
			clip := f.seedClipHere(id, "clip.mp4", "clip.jpg", 1024, 2_000, false)

			result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.DiskSpace = space }))

			// Each cap is clamped to its 2 TB drive.
			want := min(settings.CapBytes(c.activeGB), 2_000*gib) + min(settings.CapBytes(c.archiveGB), 2_000*gib)
			if result.CapBytes != want || len(result.DeletedIDs) != 0 {
				t.Fatalf("result = %+v, want a %d byte budget and nothing deleted", result, want)
			}
			if !exists(f.at("old.mp4")) || f.match(id).VideoPath == "" || !exists(f.at("clip.mp4")) || !f.clipExists(clip) {
				t.Fatal("the recording and the clip should survive")
			}
		})
	}
}

func TestTheBudgetSumSaturatesInsteadOfWrapping(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(9_999_999_999)
	archive := f.addArchive("archive", 10)
	// The active drive can't be measured, so it adds its raw cap, which saturates. The archive adds
	// its own on top.
	space := diskSpaceFrom(map[string][2]uint64{settings.NormalizePath(archive): {uint64(100 * gib), uint64(100 * gib)}})
	f.seed("old.mp4", "old.jpg", 1024, 1_000, false)

	result := f.sweep(f.sweeper(func(o *SweeperOptions) { o.DiskSpace = space }))

	if result.CapBytes != math.MaxInt64 || len(result.DeletedIDs) != 0 || !exists(f.at("old.mp4")) {
		t.Fatalf("result = %+v, want the budget saturated and nothing deleted", result)
	}
}

// A panic in a scheduled pass would end the whole app, OBS with it. It is logged with its stack, and
// the next tick runs as usual.
func TestAPanickingPassIsLoggedAndTheNextTickRunsAgain(t *testing.T) {
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	running, cancel := contextWithCancel()
	defer cancel()
	passes := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		runEvery(running, log, 0, time.Millisecond, func(context.Context) {
			passes++
			if passes == 1 {
				panic("boom")
			}
			cancel()
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop stopped ticking after a panicking pass")
	}
	if passes != 2 {
		t.Fatalf("passes = %d, want the panicking one and the next", passes)
	}
	if out := logged.String(); !strings.Contains(out, "boom") || !strings.Contains(out, "runGuarded") {
		t.Fatalf("the panic should be logged with its stack, got %q", out)
	}
}

// A pass cut off by a panic between the claim and the unlink releases the maintenance lock, and its
// claim holds nothing over: the row starred since is safe from the next pass.
func TestAPassCutOffBetweenTheClaimAndTheUnlinkLeavesNothingBehind(t *testing.T) {
	f := newArchiveFixture(t)
	f.addArchive("hdd", 1)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "a.mp4", "a.jpg", gib, 1_000, false)
	f.seedIn(f.videoDir, "b.mp4", "b.jpg", gib, 2_000, false)
	f.seedIn(f.videoDir, "c.mp4", "c.jpg", gib, 3_000, false)
	lock := &sync.Mutex{}
	hooked := &hookedStore{Store: f.db, afterMatchClaim: func() { panic("boom") }}
	archiver := f.archiver(f.sweeper(func(o *SweeperOptions) { o.Store = hooked; o.Lock = lock }))

	runGuarded(ctx, quietLog(), func(ctx context.Context) { archiver.Archive(ctx) })

	if !lock.TryLock() {
		t.Fatal("the maintenance lock is still held after the panic")
	}
	lock.Unlock()
	if !exists(f.at("a.mp4")) || f.match(oldest).VideoPath != f.at("a.mp4") {
		t.Fatal("the claimed recording should be untouched")
	}

	if _, err := f.db.SetMatchStarred(ctx, oldest, true); err != nil {
		t.Fatal(err)
	}
	hooked.afterMatchClaim = nil
	f.archive(archiver)

	// Starred, it is the first the archiver moves, so it may have changed drives.
	if kept := f.match(oldest).VideoPath; kept == "" || !exists(kept) {
		t.Fatal("a recording starred since the cut-off pass claimed it was swept")
	}
}
