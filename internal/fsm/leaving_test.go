package fsm

import (
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

func menuFrame() *frameBuilder {
	return frame().mapName("").state(gsi.UnknownState).noHero().activity("menu")
}

func heartbeatFrame() *frameBuilder {
	return frame().mapName("").state(gsi.UnknownState).noHero().noPlayer()
}

func liveFrame(matchID int64) *frameBuilder {
	return frame().matchID(matchID).state(inProgress).activity("playing")
}

func TestAMatchTheUserStoppedIsNotRecordedAgain(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(liveFrame(111).build())

	f.machine.StopByUser()
	f.machine.OnFrame(liveFrame(111).build())
	// Leaving and rejoining it changes nothing.
	f.machine.OnFrame(menuFrame().build())
	f.machine.OnFrame(heartbeatFrame().build())
	f.machine.OnFrame(liveFrame(111).build())

	f.wantState(StateIdle)
	f.wantStarts(1)
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d, want the one stopped recording", len(rows))
	}

	f.machine.OnFrame(frame().matchID(222).state(heroSelection).noHero().activity("").build())
	f.wantState(StateRecording)
	f.wantStarts(2)
}

func TestAMatchStoppedInItsDraftStaysStopped(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(heroSelection).noHero().activity("").build())

	f.machine.StopByUser()
	// Its id arrives late, and is its own.
	f.machine.OnFrame(frame().matchID(111).state(strategyState).noHero().activity("").build())
	f.machine.OnFrame(liveFrame(111).build())
	f.wantState(StateIdle)
	f.wantStarts(1)

	f.machine.OnFrame(liveFrame(222).build())
	f.wantState(StateRecording)
}

func TestAStoppedGameWithNoMatchIDEndsWithTheMenu(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(liveFrame(0).build())

	f.machine.StopByUser()
	f.machine.OnFrame(heartbeatFrame().build())
	f.machine.OnFrame(liveFrame(0).build())
	f.wantState(StateIdle)

	f.machine.OnFrame(menuFrame().build())
	f.machine.OnFrame(liveFrame(0).build())
	f.wantState(StateRecording)
}

func TestAStopWithNothingRecordingHoldsNothingBack(t *testing.T) {
	f := newFixture(t)
	f.machine.StopByUser()
	f.machine.OnFrame(liveFrame(111).build())
	f.wantState(StateRecording)
}

// The watchdog's finalize isn't the user's stop: once the feed is back, the match goes on recording.
func TestAFeedThatComesBackAfterAForceFinalizeRecordsAgain(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(liveFrame(111).build())
	f.machine.ForceFinalize()
	f.machine.OnFrame(liveFrame(111).build())
	f.wantState(StateRecording)
	f.wantStarts(2)
}

func TestAMatchLeftForTheMenuIsFinalized(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(liveFrame(111).kills(4).mono(secondsIn(0)).build())
	f.machine.OnFrame(menuFrame().mono(secondsIn(10)).build())
	f.machine.OnFrame(heartbeatFrame().mono(secondsIn(60)).build())
	f.machine.OnFrame(menuFrame().mono(secondsIn(129)).build())
	f.wantState(StateRecording)

	f.machine.OnFrame(menuFrame().mono(secondsIn(130)).build())
	f.wantState(StateIdle)
	f.wantStops(1)
	rows := f.matches()
	if len(rows) != 1 || *rows[0].DotaMatchID != 111 || *rows[0].Kills != 4 {
		t.Fatalf("rows = %+v, want match 111 with its score", rows)
	}

	// A later rejoin records the rest.
	f.machine.OnFrame(liveFrame(111).mono(secondsIn(200)).build())
	f.wantState(StateRecording)
}

func TestAReconnectThroughTheMenuKeepsOneRecording(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(liveFrame(111).mono(secondsIn(0)).build())
	f.machine.OnFrame(menuFrame().mono(secondsIn(10)).build())
	f.machine.OnFrame(liveFrame(111).mono(secondsIn(100)).build())
	// The wait starts over.
	f.machine.OnFrame(menuFrame().mono(secondsIn(200)).build())
	f.machine.OnFrame(menuFrame().mono(secondsIn(300)).build())
	f.wantState(StateRecording)
	f.wantStops(0)
}

// Heartbeats with no map and no player say nothing about where the player is, however long they last.
func TestHeartbeatsAloneDoNotEndARecording(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(liveFrame(111).mono(secondsIn(0)).build())
	for at := int64(10); at <= 600; at += 10 {
		f.machine.OnFrame(heartbeatFrame().mono(secondsIn(at)).build())
	}
	f.wantState(StateRecording)
}

func secondsIn(s int64) int64 { return anchorNanos + s*1_000_000_000 }
