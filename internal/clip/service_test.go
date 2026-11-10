package clip

import (
	"database/sql"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func wantRefused(t *testing.T, err error, fragment string) {
	t.Helper()
	var refused *ValidationError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a ValidationError", err)
	}
	if !strings.Contains(refused.Message, fragment) {
		t.Fatalf("message = %q, want it to contain %q", refused.Message, fragment)
	}
}

func (f *fixture) wantNoCut() {
	f.t.Helper()
	f.drain()
	if cuts := f.cutter.cutCalls(); len(cuts) != 0 {
		f.t.Fatalf("cuts = %+v, want none", cuts)
	}
}

func TestAClipOfAMissingMatchIsRefused(t *testing.T) {
	f := newFixture(t)

	_, err := f.svc.CreateManual(background, 999, 0, 10, "")

	wantRefused(t, err, "no match 999")
	if !errors.Is(err, ErrNoMatch) {
		t.Fatalf("err = %v, want it to wrap ErrNoMatch", err)
	}
	f.wantNoCut()
}

func TestAClipOfAMatchWithNoVideoIsRefused(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatch("", intPtr(1800))

	_, err := f.svc.CreateManual(background, parent, 0, 10, "")

	wantRefused(t, err, "has no recorded video")
	f.wantNoCut()
}

func TestAnEmptyRangeIsRefused(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))

	_, err := f.svc.CreateManual(background, parent, 30, 30, "")

	wantRefused(t, err, "empty range [30.0, 30.0]")
	f.wantNoCut()
}

func TestANonFiniteOffsetIsRefused(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))

	_, err := f.svc.CreateManual(background, parent, math.NaN(), 10, "")
	wantRefused(t, err, "non-finite range")
	_, err = f.svc.CreateManual(background, parent, 0, math.Inf(1), "")
	wantRefused(t, err, "non-finite range")
	f.wantNoCut()
}

func TestAClipLongerThanTheLimitIsRefused(t *testing.T) {
	f := newFixture(t)
	// No duration, so nothing but the length cap bounds the range.
	parent := f.seedMatchWithVideo(nil)

	_, err := f.svc.CreateManual(background, parent, 0, 5*60*60, "")

	wantRefused(t, err, "exceeds max")
	f.wantNoCut()
}

func TestALabelLongerThanTheLimitIsRefused(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))

	_, err := f.svc.CreateManual(background, parent, 0, 10, strings.Repeat("x", 201))

	wantRefused(t, err, "label exceeds")
	f.wantNoCut()
	if _, err := f.svc.CreateManual(background, parent, 0, 10, strings.Repeat("x", 200)); err != nil {
		t.Fatalf("a 200-char label: %v", err)
	}
}

func TestAManualClipIsInsertedPendingAnnouncedAndGenerated(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))

	clipID, err := f.svc.CreateManual(background, parent, 30, 45, "nice play")
	if err != nil {
		t.Fatal(err)
	}
	created := f.events.ofKind("clip.created")
	if len(created) != 1 {
		t.Fatalf("clip.created events = %v", created)
	}
	if row := created[0].(Row); row.ID != clipID || row.Status != "pending" || *row.Label != "nice play" || row.Kind != "manual" {
		t.Fatalf("clip.created row = %+v", row)
	}
	f.drain()

	cuts := f.cutter.cutCalls()
	if len(cuts) != 1 || cuts[0].startS != 30 || cuts[0].durationS != 15 {
		t.Fatalf("cuts = %+v", cuts)
	}
	wantOut := filepath.Join(f.videoDir, "clips", strconvID(parent)+"-clip-"+strconvID(clipID)+".mp4")
	if cuts[0].output != wantOut {
		t.Fatalf("output = %q, want %q", cuts[0].output, wantOut)
	}
	row := f.clip(clipID)
	if row.Status != "ready" || row.FileSizeBytes == nil || *row.FileSizeBytes != 64 || !exists(row.VideoPath) {
		t.Fatalf("row = %+v", row)
	}
	wantThumb := filepath.Join(f.videoDir, "clips", "thumbs", strconvID(parent)+"-clip-"+strconvID(clipID)+".jpg")
	if row.ThumbPath != wantThumb {
		t.Fatalf("thumb = %q, want %q", row.ThumbPath, wantThumb)
	}
	progress := f.events.ofKind("clip.progress")
	if len(progress) != 1 || progress[0].(map[string]any)["percent"] != 0 {
		t.Fatalf("clip.progress = %v", progress)
	}
	ready := f.events.ofKind("clip.ready")
	if len(ready) != 1 {
		t.Fatalf("clip.ready = %v", ready)
	}
	payload := ready[0].(map[string]any)
	if payload["clipId"] != clipID || payload["parentMatchId"] != parent || payload["status"] != "ready" || payload["videoPath"] != wantOut {
		t.Fatalf("clip.ready payload = %v", payload)
	}
}

func TestARangePastTheMatchDurationIsCutAsAsked(t *testing.T) {
	// Enrichment writes the shorter in-game duration over the video's, while offsets stay in the
	// video's timebase, so a clip of the post-game must not be clamped or refused.
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))

	clipID, err := f.svc.CreateManual(background, parent, 2000, 2030, "")
	if err != nil {
		t.Fatal(err)
	}
	f.drain()

	if cuts := f.cutter.cutCalls(); len(cuts) != 1 || cuts[0].startS != 2000 || cuts[0].durationS != 30 {
		t.Fatalf("cuts = %+v", cuts)
	}
	if status := f.clip(clipID).Status; status != "ready" {
		t.Fatalf("status = %s", status)
	}
}

func TestASecondDispatchDoesNotCutAgain(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID, err := f.svc.CreateManual(background, parent, 30, 45, "")
	if err != nil {
		t.Fatal(err)
	}
	f.drain()

	f.svc.generate(background, clipID)

	if cuts := f.cutter.cutCalls(); len(cuts) != 1 {
		t.Fatalf("cuts = %d, want 1", len(cuts))
	}
}

func TestAClipDeletedDuringTheCutLeavesNoFileBehind(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID := f.insertClip(parent, "pending", nowMillis())
	var written string
	f.cutter.clip = func(output string) (ClipResult, error) {
		if err := os.WriteFile(output, make([]byte, 32), 0o644); err != nil {
			return ClipResult{}, err
		}
		written = output
		if err := f.store.DeleteClip(background, clipID); err != nil {
			return ClipResult{}, err
		}
		return ClipResult{Output: output, SizeBytes: 32}, nil
	}

	f.svc.generate(background, clipID)

	if written == "" || exists(written) {
		t.Fatalf("output %q should have been written and then deleted", written)
	}
	if len(f.events.ofKind("clip.ready")) != 0 {
		t.Fatal("clip.ready published for a deleted clip")
	}
}

func TestAFailedCutDeletesThePartialFileAndMarksTheClipFailed(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID := f.insertClip(parent, "pending", nowMillis())
	var partial string
	f.cutter.clip = func(output string) (ClipResult, error) {
		partial = output
		if err := os.WriteFile(output, make([]byte, 16), 0o644); err != nil {
			return ClipResult{}, err
		}
		return ClipResult{}, errors.New("ffmpeg blew up")
	}

	f.svc.generate(background, clipID)

	if partial == "" || exists(partial) {
		t.Fatalf("partial %q should have been deleted", partial)
	}
	row := f.clip(clipID)
	if row.Status != "failed" || row.VideoPath != "" || !strings.Contains(row.Error, "ffmpeg blew up") {
		t.Fatalf("row = %+v", row)
	}
	ready := f.events.ofKind("clip.ready")
	if len(ready) != 1 || ready[0].(map[string]any)["status"] != "failed" || ready[0].(map[string]any)["videoPath"] != nil {
		t.Fatalf("clip.ready = %v", ready)
	}
}

func TestAFailedThumbnailKeepsTheClipReadyAndDeletesThePartialThumbnail(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	var partial string
	f.cutter.thumb = func(output string) (string, error) {
		partial = output
		if err := os.WriteFile(output, make([]byte, 8), 0o644); err != nil {
			return "", err
		}
		return "", errors.New("thumbnail blew up")
	}

	clipID, err := f.svc.CreateManual(background, parent, 30, 45, "")
	if err != nil {
		t.Fatal(err)
	}
	f.drain()

	row := f.clip(clipID)
	if row.Status != "ready" || row.ThumbPath != "" || row.VideoPath == "" {
		t.Fatalf("row = %+v", row)
	}
	if partial == "" || exists(partial) {
		t.Fatalf("partial thumbnail %q should have been deleted", partial)
	}
}

func TestAClipWhoseRecordingIsGoneFailsWithoutCutting(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatch(filepath.Join(f.videoDir, "gone.mp4"), intPtr(1800))
	clipID := f.insertClip(parent, "pending", nowMillis())

	f.svc.generate(background, clipID)

	f.wantNoCut()
	row := f.clip(clipID)
	if row.Status != "failed" || !strings.Contains(row.Error, "missing on disk") {
		t.Fatalf("row = %+v", row)
	}
}

func TestADegenerateRowFailsWithoutCutting(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID, err := f.store.InsertClip(background, storeClip(parent, 45, 30))
	if err != nil {
		t.Fatal(err)
	}

	f.svc.generate(background, clipID)

	f.wantNoCut()
	if row := f.clip(clipID); row.Status != "failed" || row.Error != "degenerate clip range [45.0, 30.0]" {
		t.Fatalf("row = %+v", row)
	}
}

func TestTheSweepRependsAndRegeneratesAWedgedClip(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	// Wedged by a worker that never reached a terminal write, three hours ago.
	clipID := f.insertClip(parent, "generating", nowMillis()-3*60*60_000)

	f.svc.sweep(background)
	f.drain()

	if row := f.clip(clipID); row.Status != "ready" || row.VideoPath == "" {
		t.Fatalf("row = %+v", row)
	}
	if cuts := f.cutter.cutCalls(); len(cuts) != 1 {
		t.Fatalf("cuts = %d, want 1", len(cuts))
	}
}

func TestTheSweepLeavesAFreshlyClaimedClipAlone(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID := f.insertClip(parent, "generating", nowMillis())

	f.svc.sweep(background)

	f.wantNoCut()
	if status := f.clip(clipID).Status; status != "generating" {
		t.Fatalf("status = %s", status)
	}
}

func TestTheSweepJudgesStalenessByTheClaimNotTheInsert(t *testing.T) {
	// A clip can wait in a full queue past the cutoff and only then be claimed. Re-pending it then
	// would let a second worker cut the same file.
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID := f.insertClip(parent, "pending", nowMillis()-3*60*60_000)
	f.claim(clipID, nowMillis())

	f.svc.sweep(background)

	f.wantNoCut()
	if status := f.clip(clipID).Status; status != "generating" {
		t.Fatalf("status = %s", status)
	}
}

// racingLock lets the sweep re-pend the clip and a second worker claim it while the first waits for
// the maintenance lock.
type racingLock struct {
	sync.Mutex
	f      *fixture
	clipID int64
}

func (l *racingLock) Lock() {
	l.Mutex.Lock()
	if _, err := l.f.store.RependOrphanedClip(background, l.clipID, nowMillis()+1); err != nil {
		l.f.t.Error(err)
	}
	// The second claim is an hour newer, as it would be in production, where a re-pend needs a stale
	// first claim.
	if _, err := l.f.store.ClaimClipForGeneration(background, l.clipID, nowMillis()+3_600_000); err != nil {
		l.f.t.Error(err)
	}
}

func TestAWorkerThatLostItsClaimWhileWaitingForTheLockDoesNotCut(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID := f.insertClip(parent, "pending", nowMillis())
	f.svc.lock = &racingLock{f: f, clipID: clipID}

	f.svc.generate(background, clipID)

	f.wantNoCut()
	if status := f.clip(clipID).Status; status != "generating" {
		t.Fatalf("status = %s, want it left as the second worker claimed it", status)
	}
}

func TestBootRependsClipsOrphanedByAPreviousRunButNotLiveClaims(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	// No claim stamp at all.
	unstamped := f.insertClip(parent, "generating", nowMillis())
	// A worker that died minutes ago, just before a quick relaunch. The cutoff is the boot, not the
	// stale window, so it is re-pended at once.
	recent := f.insertClip(parent, "pending", nowMillis())
	f.claim(recent, nowMillis()-2*60_000)
	// A claim from this run, made after the service was built.
	live := f.insertClip(parent, "pending", nowMillis())
	f.claim(live, f.svc.bootMillis+1)

	f.svc.reconcileOrphans(background)

	if s := f.clip(unstamped).Status; s != "pending" {
		t.Fatalf("unstamped orphan = %s", s)
	}
	if s := f.clip(recent).Status; s != "pending" {
		t.Fatalf("recent orphan = %s", s)
	}
	if s := f.clip(live).Status; s != "generating" {
		t.Fatalf("live claim = %s", s)
	}
	if cuts := f.cutter.cutCalls(); len(cuts) != 0 {
		t.Fatalf("cuts = %d", len(cuts))
	}
}

func TestAFailedStatusWriteDoesNotEscapeGeneration(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	clipID := f.insertClip(parent, "pending", nowMillis())
	// The second handle plays a database that refuses the failed write, as SQLITE_BUSY would.
	other, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, err = other.Exec(`CREATE TRIGGER refuse_failed BEFORE UPDATE OF status ON clips
		WHEN NEW.status = 'failed' BEGIN SELECT RAISE(ABORT, 'SQLITE_BUSY'); END`)
	if err != nil {
		t.Fatal(err)
	}
	f.cutter.clip = func(string) (ClipResult, error) { return ClipResult{}, errors.New("ffmpeg blew up") }

	f.svc.generate(background, clipID)

	if status := f.clip(clipID).Status; status != "generating" {
		t.Fatalf("status = %s, want generating for the sweep to heal", status)
	}
	if len(f.events.ofKind("clip.ready")) != 0 {
		t.Fatal("clip.ready published although the failed write didn't land")
	}
}

func TestAnAutoClipCarriesItsTriggerAndNoLabel(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))

	clipID, err := f.svc.CreateAuto(background, parent, -5, 20, "rampage")
	if err != nil {
		t.Fatal(err)
	}

	row := f.clip(clipID)
	if row.Kind != "auto" || row.TriggerReason != "rampage" || row.Label != "" || row.StartOffsetS != 0 || row.EndOffsetS != 20 {
		t.Fatalf("row = %+v", row)
	}
}
