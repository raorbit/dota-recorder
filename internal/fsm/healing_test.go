package fsm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

const healingMatch = int64(7_712_345_678)

func (f *fixture) playing() gsi.Frame {
	return frame().state(inProgress).activity("playing").matchID(healingMatch).mono(f.nanos.Load()).build()
}

func (f *fixture) postGame() gsi.Frame {
	return frame().state(postGameState).matchID(healingMatch).mono(f.nanos.Load()).build()
}

func status(active bool, durationMs, bytes int64) *RecordOutputStatus {
	return &RecordOutputStatus{Active: active, DurationMs: &durationMs, OutputBytes: &bytes}
}

// obsStoppedTheOutput models OBS ending the record output itself: it reports the output inactive,
// remembers the file it closed, and rejects a StopRecord for an output no longer running.
func (f *fixture) obsStoppedTheOutput(path string) {
	f.obs.recording = false
	f.obs.lastStoppedPath = path
	f.obs.recordStatus = &RecordOutputStatus{Active: false}
	f.obs.stopFailures = 1
}

func (f *fixture) obsRestarted() {
	f.obs.renderBroken = false
	f.obs.startNotConfirmed = false
	f.obs.recordStatus = nil
}

func TestOBSThatCantRenderIsRestartedBeforeRecordingAndTheMatchRecordsOnceItsBack(t *testing.T) {
	f := newFixture(t)
	f.obs.renderBroken = true

	f.machine.OnFrame(f.playing())

	f.wantState(StateIdle)
	f.wantStarts(0)
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d", got)
	}

	f.obsRestarted()
	f.advanceSeconds(renderProbeIntervalMS / 1000)
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
}

func TestRenderProbeIsThrottledAcrossTheFrameFeed(t *testing.T) {
	f := newFixture(t)
	f.restarter.succeeds = false // no restart happened, so the broken verdict stands
	f.obs.renderBroken = true

	f.machine.OnFrame(f.playing())
	f.obs.renderBroken = false // healthy again, but the last probe is still fresh
	f.machine.OnFrame(f.playing())
	f.wantState(StateIdle)

	f.advanceSeconds(renderProbeIntervalMS / 1000)
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
}

// Without the throttle, a GPU that stays dead logged a warning and a restart request on every frame
// and flushed the capped log within hours.
func TestABrokenRendererLogsAndAsksForARestartOncePerProbe(t *testing.T) {
	f := newFixture(t)
	f.restarter.succeeds = false
	f.obs.renderBroken = true

	// Four seconds of the 10 Hz feed: all inside one probe window.
	for range 40 {
		f.machine.OnFrame(f.playing())
		f.nanos.Add(100_000_000)
	}
	if f.obs.renderProbes != 1 {
		t.Fatalf("probes = %d, want 1", f.obs.renderProbes)
	}
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d, want 1", got)
	}

	f.advanceSeconds(1)
	f.machine.OnFrame(f.playing())
	if f.obs.renderProbes != 2 {
		t.Fatalf("probes = %d, want 2", f.obs.renderProbes)
	}
	if got := f.restarter.count(); got != 2 {
		t.Fatalf("restarts = %d, want one per probe", got)
	}
	if got := f.logs.warnings(); got != 1 {
		t.Fatalf("warnings = %d, want one per broken episode", got)
	}
	f.wantState(StateIdle)
	f.wantStarts(0)
}

// The verdict described the OBS that was just ended, so the fresh one is probed right away.
func TestASuccessfulRestartLetsTheFreshOBSBeProbedRightAway(t *testing.T) {
	f := newFixture(t)
	f.obs.renderBroken = true
	f.machine.OnFrame(f.playing())
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d", got)
	}

	f.obsRestarted()
	f.machine.OnFrame(f.playing())

	if f.obs.renderProbes != 2 {
		t.Fatalf("probes = %d, want 2", f.obs.renderProbes)
	}
	f.wantState(StateRecording)
}

func TestAStartOBSNeverConfirmsRestartsOBSAndTheNextFrameRetries(t *testing.T) {
	f := newFixture(t)
	f.obs.startNotConfirmed = true

	f.machine.OnFrame(f.playing())

	f.wantState(StateIdle)
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d", got)
	}

	f.obsRestarted()
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
}

func TestAnEmptyRecordingIsDiscardedAndTheRestOfTheMatchRecorded(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)

	f.advanceSeconds(12)
	f.obs.recordStatus = status(true, 12_000, 0)
	f.obs.renderBroken = true
	f.machine.SuperviseRecording()

	f.wantState(StateIdle)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d, want none for an empty recording", len(rows))
	}
	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d", got)
	}

	f.obsRestarted()
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
	f.advanceSeconds(1_800)
	f.machine.OnFrame(f.postGame())

	rows := f.matches()
	if len(rows) != 1 || *rows[0].DotaMatchID != healingMatch {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestAStalledRecordingKeepsWhatWasRecordedAndRecordsTheRest(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(20)
	f.obs.recordStatus = status(true, 20_000, 30_000_000)
	f.machine.SuperviseRecording()

	f.obs.renderBroken = true
	f.advanceSeconds(10)
	f.machine.SuperviseRecording()
	f.wantState(StateRecording) // 10 s flat is not yet a stall

	f.advanceSeconds(10)
	f.machine.SuperviseRecording()
	f.wantState(StateIdle)
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d, want the partial recording kept", len(rows))
	}

	f.obsRestarted()
	f.advanceSeconds(renderProbeIntervalMS / 1000)
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
	f.advanceSeconds(600)
	f.machine.OnFrame(f.postGame())

	rows := f.matches()
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, row := range rows {
		if *row.DotaMatchID != healingMatch {
			t.Fatalf("row = %+v, want both parts linked", row)
		}
	}
}

func TestAnOutputOBSStoppedOnItsOwnWithABrokenRendererKeepsTheFileAndRecordsTheRest(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(300)
	f.obsStoppedTheOutput(`C:\videos\part-1.mkv`)
	f.obs.renderBroken = true

	f.machine.SuperviseRecording()

	f.wantState(StateIdle)
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d", got)
	}
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != `C:\videos\part-1.mkv` {
		t.Fatalf("rows = %+v", rows)
	}

	f.obsRestarted()
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
	f.advanceSeconds(600)
	f.machine.OnFrame(f.postGame())

	rows = f.matches()
	if len(rows) != 2 || *rows[0].DotaMatchID != healingMatch || *rows[1].DotaMatchID != healingMatch {
		t.Fatalf("rows = %+v", rows)
	}
}

// The user stopped it in the OBS window, or the disk filled. A restart can't fix either, and
// re-arming against them would only loop junk rows.
func TestAnOutputStoppedWhileOBSStillRendersIsLeftForPostGame(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(300)
	f.obsStoppedTheOutput(`C:\videos\stopped-by-user.mkv`)

	f.machine.SuperviseRecording()

	f.wantState(StateRecording)
	if got := f.restarter.count(); got != 0 {
		t.Fatalf("restarts = %d", got)
	}

	f.machine.OnFrame(f.postGame())
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != `C:\videos\stopped-by-user.mkv` {
		t.Fatalf("rows = %+v", rows)
	}
}

// obsCrashedAndCameBack models OBS dying mid-recording and the scheduler connecting to its relaunch:
// a new connection, an output that isn't active, a StopRecord OBS rejects, and the file the crashed
// output was writing as the only path anyone can name.
func (f *fixture) obsCrashedAndCameBack(path string) {
	f.obsStoppedTheOutput(path)
	f.obs.epoch++
}

// Nothing reports a crashed OBS's stop and the relaunch renders fine, so before this the machine sat in
// RECORDING against an idle OBS for the rest of the match and the partial file lost its row.
func TestARecordingWhoseOBSCrashedKeepsItsFileAndTheRestOfTheMatchRecords(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(300)
	f.obsCrashedAndCameBack(`C:\videos\part-1.mkv`)

	f.machine.SuperviseRecording()

	f.wantState(StateIdle)
	if got := f.restarter.count(); got != 0 {
		t.Fatalf("restarts = %d, want none for an OBS that is already back", got)
	}
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != `C:\videos\part-1.mkv` {
		t.Fatalf("rows = %+v", rows)
	}

	f.obs.recordStatus = nil
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
	f.advanceSeconds(600)
	f.machine.OnFrame(f.postGame())

	rows = f.matches()
	if len(rows) != 2 || *rows[0].DotaMatchID != healingMatch || *rows[1].DotaMatchID != healingMatch {
		t.Fatalf("rows = %+v", rows)
	}
}

// A socket blip reconnects too, but OBS kept recording through it, so the match stays one recording.
func TestAReconnectToAnOBSThatKeptRecordingDoesNotSplitTheMatch(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(300)
	f.obs.epoch++
	f.obs.recordStatus = status(true, 300_000, 400_000_000)

	f.machine.SuperviseRecording()

	f.wantState(StateRecording)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
}

// Once OBS has been seen writing on the new connection, a stop it makes on that connection is its own,
// as without the blip: the user or a full disk, which a re-arm can't fix, so it waits for POST_GAME.
func TestAStopOBSMakesOnTheConnectionAfterABlipIsLeftForPostGame(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(300)
	f.obs.epoch++
	f.obs.recordStatus = status(true, 300_000, 400_000_000)
	f.machine.SuperviseRecording()

	f.advanceSeconds(300)
	f.obsStoppedTheOutput(`C:\videos\stopped-by-user.mkv`)
	f.machine.SuperviseRecording()

	f.wantState(StateRecording)
	if got := f.restarter.count(); got != 0 {
		t.Fatalf("restarts = %d", got)
	}
	f.machine.OnFrame(f.postGame())
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != `C:\videos\stopped-by-user.mkv` {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestAnEmptyRecordingThatOBSStoppedFirstIsStillCleanedUp(t *testing.T) {
	f := newFixture(t)
	empty := filepath.Join(f.dir, "empty.mkv")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(12)
	f.obs.recordStatus = status(true, 12_000, 0)
	f.obs.renderBroken = true
	// OBS ends the output between the status probe and the discard's StopRecord.
	f.obs.stopFailures = 1
	f.obs.lastStoppedPath = empty

	f.machine.SuperviseRecording()

	f.wantState(StateIdle)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d", len(rows))
	}
	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Fatalf("empty file: %v", err)
	}
}

func TestDiscardNeverDeletesAFileWithBytesInIt(t *testing.T) {
	f := newFixture(t)
	written := filepath.Join(f.dir, "written.mkv")
	if err := os.WriteFile(written, []byte("frames"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(12)
	f.obs.recordStatus = status(true, 12_000, 0)
	f.obs.renderBroken = true
	f.obs.stopFailures = 1
	f.obs.lastStoppedPath = written

	f.machine.SuperviseRecording()

	content, err := os.ReadFile(written)
	if err != nil || string(content) != "frames" {
		t.Fatalf("content = %q, err = %v", content, err)
	}
}

// OBS whose audio thread crashed keeps its process, renders and answers, but never writes. A 19 minute
// match was once recorded that way into an empty file.
func TestAnOutputThatNeverWritesIsRestartedEvenThoughOBSStillRenders(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.obs.recordStatus = status(true, 0, 0)
	f.advanceSeconds(outputDeadMS/1000 - 1)
	f.machine.SuperviseRecording()
	f.wantState(StateRecording) // a slow start still gets its chance
	if got := f.restarter.count(); got != 0 {
		t.Fatalf("restarts = %d", got)
	}

	f.advanceSeconds(1)
	f.machine.SuperviseRecording()

	f.wantState(StateIdle)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d, want none for an empty recording", len(rows))
	}
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d", got)
	}

	f.obsRestarted()
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
}

func TestAnOutputThatGoesDeadMidMatchIsKeptAndOBSRestartedEvenThoughItStillRenders(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(20)
	f.obs.recordStatus = status(true, 20_000, 30_000_000)
	f.machine.SuperviseRecording()

	f.advanceSeconds(outputDeadMS/1000 - 1)
	f.machine.SuperviseRecording()
	f.wantState(StateRecording)

	f.advanceSeconds(1)
	f.machine.SuperviseRecording()

	f.wantState(StateIdle)
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d, want the partial recording kept", len(rows))
	}
	if got := f.restarter.count(); got != 1 {
		t.Fatalf("restarts = %d", got)
	}
}

func TestAPausedRecordingIsLeftAloneAndGetsAFreshStallWindowWhenItResumes(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(20)
	f.obs.recordStatus = status(true, 20_000, 30_000_000)
	f.machine.SuperviseRecording()

	f.obs.recordStatus.Paused = true
	f.advanceSeconds(600)
	f.machine.SuperviseRecording()
	f.wantState(StateRecording)

	f.obs.recordStatus.Paused = false
	f.advanceSeconds(5)
	f.machine.SuperviseRecording()

	f.wantState(StateRecording)
	if got := f.restarter.count(); got != 0 {
		t.Fatalf("restarts = %d", got)
	}
}

func TestSupervisionWaitsOutTheEncoderWarmUp(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(f.playing())
	f.advanceSeconds(outputFirstCheckMS/1000 - 1)
	f.obs.recordStatus = status(true, 9_000, 0)
	f.obs.renderBroken = true

	f.machine.SuperviseRecording()

	f.wantState(StateRecording)
}

func TestObserveOutputBytesMeasuresHowLongTheCountHasStoodStill(t *testing.T) {
	s := newSession()

	if got := s.observeOutputBytes(100, 1_000_000_000); got != 0 {
		t.Fatalf("first reading = %d", got)
	}
	if got := s.observeOutputBytes(100, 4_000_000_000); got != 3_000 {
		t.Fatalf("flat reading = %d", got)
	}
	if got := s.observeOutputBytes(200, 5_000_000_000); got != 0 {
		t.Fatalf("growing reading = %d", got)
	}
}
