package fsm

import (
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

const recordedNanos = int64(300 * 1_000_000_000)

func activeFor(durationMs int64) *RecordOutputStatus {
	return &RecordOutputStatus{Active: true, DurationMs: &durationMs}
}

// giveUp drives record, double StopRecord failure and give-up, returning the persisted row without a
// video. Afterwards OBS still reports recording and the machine retains ownership.
func (f *fixture) giveUp() store.Match {
	f.t.Helper()
	return f.giveUpAfter(recordedNanos)
}

// giveUpAfter takes a controllable recorded span. A tiny one models a stop that failed seconds after
// OUTPUT_STARTED, where the ratchet alone proves nothing.
func (f *fixture) giveUpAfter(recorded int64) store.Match {
	f.t.Helper()
	f.obs.stopFailures = 2
	f.machine.OnFrame(frame().matchID(111).state(inProgress).hero("npc_dota_hero_lina").build())
	f.wantState(StateRecording)
	f.nanos.Store(anchorNanos + recorded)
	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	f.wantStops(2)
	if !f.obs.recording {
		f.t.Fatal("OBS should have kept writing past the give-up")
	}
	return f.matches()[0]
}

func TestGiveUpRetainsOwnershipOfThePersistedRow(t *testing.T) {
	f := newFixture(t)

	row := f.giveUp()

	if row.VideoPath != "" {
		t.Fatalf("video path = %q", row.VideoPath)
	}
	if !f.machine.HasPendingOrphanedStop() {
		t.Fatal("the machine must keep its knowledge that the stuck output is its own")
	}
}

func TestAConsistentRetryStopsTheOutputAndAttachesTheVideoToThePersistedRow(t *testing.T) {
	f := newFixture(t)
	row := f.giveUp()
	f.obs.recordStatus = activeFor(305_000)

	f.machine.RetryOrphanedStop()

	f.wantStops(3)
	if f.obs.recording {
		t.Error("OBS is still recording")
	}
	if f.machine.HasPendingOrphanedStop() {
		t.Error("the retry state should be cleared")
	}
	recovered := f.match(row.ID)
	if recovered.VideoPath != `C:\videos\match.mkv` {
		t.Errorf("video path = %q", recovered.VideoPath)
	}
	if recovered.ThumbPath != row.ThumbPath {
		t.Errorf("thumb path = %q, want the one captured before the failed stop", recovered.ThumbPath)
	}
}

// 20 s of output against a 300 s baseline is a fresh recording, probably hand-started in the OBS
// window, and an automatic stop must never touch it.
func TestARetryAbortsWhenTheOutputRestarted(t *testing.T) {
	f := newFixture(t)
	row := f.giveUp()
	f.obs.recordStatus = activeFor(20_000)

	f.machine.RetryOrphanedStop()

	f.wantStops(2)
	if !f.obs.recording {
		t.Error("the fresh output must be left running")
	}
	if f.machine.HasPendingOrphanedStop() {
		t.Error("the retry state should be cleared")
	}
	if got := f.match(row.ID).VideoPath; got != "" {
		t.Errorf("video path = %q", got)
	}
}

// The stop failed 3 s in, so any active output clears the ratchet. 30 s later a hand-started
// recording, 8 s old, holds the output: it clears 3 s but not the 28 s floor, and stopping it would
// cut the user's recording and mis-attach their file.
func TestARetryAbortsOnTheElapsedFloorWhenANearZeroBaselineWouldLetAnyOutputPass(t *testing.T) {
	f := newFixture(t)
	row := f.giveUpAfter(3 * 1_000_000_000)
	f.advanceSeconds(30)
	f.obs.recordStatus = activeFor(8_000)

	f.machine.RetryOrphanedStop()

	f.wantStops(2)
	if !f.obs.recording {
		t.Error("the user's fresh recording must keep rolling")
	}
	if f.machine.HasPendingOrphanedStop() {
		t.Error("the retry state should be cleared")
	}
	if got := f.match(row.ID).VideoPath; got != "" {
		t.Errorf("video path = %q", got)
	}
}

func TestAContinuousOutputTrackingElapsedAcrossTicksIsStillStoppedAndAttached(t *testing.T) {
	f := newFixture(t)
	row := f.giveUp()

	// Tick 1: the output grew with elapsed time, but this stop fails too, which must re-anchor the
	// observation instead of cancelling.
	f.obs.stopFailures = 1
	f.advanceSeconds(30)
	f.obs.recordStatus = activeFor(330_000)
	f.machine.RetryOrphanedStop()
	if !f.machine.HasPendingOrphanedStop() {
		t.Fatal("a failed stop burns the attempt, not the state")
	}

	// Tick 2: were the instant not re-anchored, the stale floor of 385 s would wrongly cancel here.
	f.advanceSeconds(30)
	f.obs.recordStatus = activeFor(360_000)
	f.machine.RetryOrphanedStop()

	if f.obs.recording {
		t.Error("OBS is still recording")
	}
	if f.machine.HasPendingOrphanedStop() {
		t.Error("the retry state should be cleared")
	}
	if got := f.match(row.ID).VideoPath; got != `C:\videos\match.mkv` {
		t.Errorf("video path = %q", got)
	}
}

func TestTheFloorSlackToleratesADurationLaggingAFewSecondsUnderExactElapsed(t *testing.T) {
	f := newFixture(t)
	row := f.giveUp()
	f.advanceSeconds(30)
	f.obs.recordStatus = activeFor(327_000)

	f.machine.RetryOrphanedStop()

	if f.obs.recording {
		t.Error("OBS is still recording")
	}
	if got := f.match(row.ID).VideoPath; got != `C:\videos\match.mkv` {
		t.Errorf("video path = %q", got)
	}
}

func TestARetryEndsQuietlyWhenTheOutputWentInactive(t *testing.T) {
	f := newFixture(t)
	row := f.giveUp()
	f.obs.recordStatus = &RecordOutputStatus{Active: false}

	f.machine.RetryOrphanedStop()

	f.wantStops(2)
	if f.machine.HasPendingOrphanedStop() {
		t.Error("output gone means nothing left to stop")
	}
	if got := f.match(row.ID).VideoPath; got != "" {
		t.Errorf("video path = %q", got)
	}
}

func TestARetryDoesNotStopWhenTheDurationIsUnreadableButStaysArmed(t *testing.T) {
	f := newFixture(t)
	f.giveUp()
	f.obs.recordStatus = &RecordOutputStatus{Active: true}

	f.machine.RetryOrphanedStop()

	f.wantStops(2)
	if !f.machine.HasPendingOrphanedStop() {
		t.Error("the attempt is burned, not the state")
	}
}

func TestAnUnanswerableOBSBurnsBoundedAttemptsThenGivesUp(t *testing.T) {
	f := newFixture(t)
	f.giveUp()
	f.obs.recordStatus = nil

	for range orphanStopMaxAttempts - 1 {
		f.machine.RetryOrphanedStop()
	}
	if !f.machine.HasPendingOrphanedStop() {
		t.Fatal("still bounded-retrying")
	}

	f.machine.RetryOrphanedStop()

	if f.machine.HasPendingOrphanedStop() {
		t.Error("attempts exhausted should clear the state")
	}
	f.wantStops(2)
	if !f.obs.recording {
		t.Error("OBS's truthful recording flag has to stay so the manual stop survives")
	}
}

func TestANewMatchArmingCancelsTheRetries(t *testing.T) {
	f := newFixture(t)
	f.giveUp()
	f.obs.recordStatus = activeFor(305_000)

	f.machine.OnFrame(frame().matchID(222).state(inProgress).hero("npc_dota_hero_rubick").build())
	f.wantState(StateRecording)
	if f.machine.HasPendingOrphanedStop() {
		t.Fatal("the retries must stand down when a new match arms")
	}

	f.machine.RetryOrphanedStop()

	f.wantStops(2)
	f.wantState(StateRecording)
}

func TestAUserStopClearsTheRetryState(t *testing.T) {
	f := newFixture(t)
	row := f.giveUp()

	if !f.machine.StopOrphanedRecording() {
		t.Fatal("expected the output to be stopped")
	}

	if f.machine.HasPendingOrphanedStop() {
		t.Error("the user's stop supersedes the bounded retries")
	}
	if f.obs.recording {
		t.Error("OBS is still recording")
	}
	if got := f.match(row.ID).VideoPath; got != "" {
		t.Errorf("video path = %q: the next boot's scan adopts the file", got)
	}
}

func TestASuccessfulStopNeverRetainsOrphanState(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(inProgress).hero("npc_dota_hero_lina").build())
	f.machine.OnFrame(postGameFrame())

	if got := f.matches()[0].VideoPath; got != `C:\videos\match.mkv` {
		t.Fatalf("video path = %q", got)
	}
	if f.machine.HasPendingOrphanedStop() {
		t.Error("nothing to retain")
	}
}

func TestALateStopOnARowThatWasDeletedLeavesTheFileForTheBootScan(t *testing.T) {
	f := newFixture(t)
	row := f.giveUp()
	f.obs.recordStatus = activeFor(305_000)
	f.deleteMatch(row.ID)

	f.machine.RetryOrphanedStop()

	if f.machine.HasPendingOrphanedStop() {
		t.Error("the retry state should be cleared")
	}
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
}
