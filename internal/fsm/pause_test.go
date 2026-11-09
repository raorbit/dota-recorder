package fsm

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const drowRanger = "npc_dota_hero_drow_ranger"

func (f *fixture) start() {
	f.t.Helper()
	f.machine.OnFrame(frame().state(inProgress).hero(drowRanger).wall(0).build())
	f.wantState(StateRecording)
}

func (f *fixture) playingAt(paused bool, wall int64) {
	f.machine.OnFrame(frame().state(inProgress).hero(drowRanger).paused(paused).wall(wall).build())
}

func (f *fixture) finalizeAndGetRow() store.Match {
	f.t.Helper()
	f.machine.OnFrame(postGameFrame())
	f.wantState(StateIdle)
	rows := f.matches()
	if len(rows) != 1 {
		f.t.Fatalf("rows = %d, want 1", len(rows))
	}
	return rows[0]
}

func TestPauseThenResumePersistsOneClosedSpan(t *testing.T) {
	f := newFixture(t)
	f.start()
	f.playingAt(false, 500)
	f.playingAt(true, 1000)
	f.playingAt(true, 1500)
	f.playingAt(false, 2000)

	spans := f.pauses(f.finalizeAndGetRow().ID)

	if len(spans) != 1 || spans[0].StartWall != 1000 || *spans[0].EndWall != 2000 {
		t.Fatalf("spans = %+v", spans)
	}
}

func TestAPauseOpenAtFinalizeIsClosedToTheFinalizeWallClock(t *testing.T) {
	f := newFixture(t)
	f.start()
	f.playingAt(false, 500)
	f.playingAt(true, 1000)

	spans := f.pauses(f.finalizeAndGetRow().ID)

	if len(spans) != 1 || spans[0].StartWall != 1000 || spans[0].EndWall == nil || *spans[0].EndWall < 1000 {
		t.Fatalf("spans = %+v", spans)
	}
}

func TestForceFinalizeClosesAnOpenPauseAndWritesTheRowWhenOBSIsDown(t *testing.T) {
	f := newFixture(t)
	f.start()
	f.playingAt(true, 1000)
	f.obs.stopFailsHard = true

	f.machine.ForceFinalize()

	f.wantState(StateIdle)
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != "" || rows[0].EnrichmentState != "pending" {
		t.Fatalf("rows = %+v", rows)
	}
	spans := f.pauses(rows[0].ID)
	if len(spans) != 1 || spans[0].EndWall == nil {
		t.Fatalf("spans = %+v", spans)
	}
}

func TestForceFinalizeIsIdempotent(t *testing.T) {
	f := newFixture(t)
	f.start()
	f.playingAt(true, 1000)
	f.playingAt(false, 2000)

	f.machine.ForceFinalize()
	f.machine.ForceFinalize()

	rows := f.matches()
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	f.wantStops(1)
	if spans := f.pauses(rows[0].ID); len(spans) != 1 {
		t.Fatalf("spans = %+v", spans)
	}
}

// The first frame is consumed by the start, and edges are only detected from the second, so a match
// that opens paused would otherwise lose its leading span.
func TestARecordingThatStartsPausedOpensALeadingSpan(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(inProgress).hero(drowRanger).paused(true).wall(1000).build())
	f.wantState(StateRecording)
	f.playingAt(false, 2000)

	spans := f.pauses(f.finalizeAndGetRow().ID)

	if len(spans) != 1 || spans[0].StartWall != 1000 || *spans[0].EndWall != 2000 {
		t.Fatalf("spans = %+v", spans)
	}
}

func TestARecordingThatStartsPausedJournalsTheLeadingPause(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(inProgress).hero(drowRanger).paused(true).wall(1000).build())

	events := f.events_(f.machine.session.surrogateID)

	if len(events) != 1 || events[0].Type != "pause_open" || events[0].WallMs != 1000 {
		t.Fatalf("events = %+v", events)
	}
}

func TestAnArmStatePausedFrameDoesNotSeedALeadingSpan(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(heroSelection).noHero().activity("").paused(true).wall(500).build())
	f.wantState(StateRecording)
	f.playingAt(false, 1000)

	if spans := f.pauses(f.finalizeAndGetRow().ID); len(spans) != 0 {
		t.Fatalf("spans = %+v", spans)
	}
}

// A pause insert failing mid-finalize must roll back the whole unit of work.
func TestAChildWriteFailureRollsBackTheMatchRow(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(inProgress).hero(drowRanger).wall(0).build())
	f.machine.OnFrame(frame().state(inProgress).hero(drowRanger).paused(true).wall(1000).build())
	f.failWrites("pauses")

	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d, want no orphan row", len(rows))
	}
}

// A backward clock step between the two edges can't store an end before the start.
func TestAPauseClosedAcrossABackwardClockStepCollapsesToZeroWidth(t *testing.T) {
	s := newSession()
	s.openPause(5_000)
	s.closePause(1_000)

	spans := s.drainPauses(9_000)

	if len(spans) != 1 || *spans[0].end != 5_000 {
		t.Fatalf("spans = %+v", spans)
	}
}

func TestPauseFlagStutterDoesNotNestSpans(t *testing.T) {
	s := newSession()
	s.openPause(1_000)
	s.openPause(2_000)
	s.closePause(3_000)
	s.closePause(4_000)

	spans := s.drainPauses(9_000)

	if len(spans) != 1 || spans[0].start != 1_000 || *spans[0].end != 3_000 {
		t.Fatalf("spans = %+v", spans)
	}
}

func TestAWatchdogFinalizeUnderSystemClockStillWorks(t *testing.T) {
	f := newFixture(t)
	var nanos atomic.Int64
	machine := f.newMachine(clock.New(nanos.Load, func() int64 { return time.Now().UnixMilli() }))
	machine.OnFrame(frame().state(inProgress).hero(drowRanger).build())
	nanos.Store(2_000_000_000)

	machine.ForceFinalize()

	rows := f.matches()
	if len(rows) != 1 || *rows[0].DurationS != 2 {
		t.Fatalf("rows = %+v", rows)
	}
}
