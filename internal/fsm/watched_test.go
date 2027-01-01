package fsm

import (
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/settings"
)

func watchedFrame(matchID int64, state string) gsi.Frame {
	return frame().matchID(matchID).state(state).spectating().build()
}

// bareFrame has neither a player nor a hero block, as a real match's first frames may.
func bareFrame(matchID int64, state string) gsi.Frame {
	return frame().matchID(matchID).state(state).noHero().noPlayer().activity("").build()
}

func (f *fixture) recordWatchedGames(on bool) {
	f.t.Helper()
	if err := f.settings.Update(func(s *settings.Settings) { s.RecordWatchedGames = on }); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) wantWatchedLines(want int) {
	f.t.Helper()
	f.logs.mu.Lock()
	defer f.logs.mu.Unlock()
	if got := strings.Count(f.logs.buf.String(), "recording of watched games is off"); got != want {
		f.t.Fatalf("lines about a watched game = %d, want %d", got, want)
	}
}

func TestAWatchedGameIsNotRecordedAndSaysSoOncePerGame(t *testing.T) {
	f := newFixture(t)

	for _, state := range []string{heroSelection, strategyState, preGameState, inProgress, inProgress} {
		f.machine.OnFrame(watchedFrame(777, state))
		f.machine.OnFrame(frame().mapName("").state(gsi.UnknownState).noHero().noPlayer().build()) // a heartbeat
	}
	f.wantState(StateIdle)
	f.wantStarts(0)
	f.wantWatchedLines(1)

	f.machine.OnFrame(watchedFrame(888, inProgress))
	f.wantStarts(0)
	f.wantWatchedLines(2)
}

func TestAMatchThatShowsNoHeroOrPlayerYetIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(watchedFrame(777, inProgress))

	f.machine.OnFrame(bareFrame(111, heroSelection))
	f.machine.OnFrame(bareFrame(111, preGameState))
	f.machine.OnFrame(bareFrame(111, inProgress))

	f.wantState(StateRecording)
	f.wantStarts(1)
	f.wantStops(0)
}

// A local lobby has no id, so one that was watched says nothing about the next.
func TestAMatchWithNoIDIsRecordedAfterAWatchedOneWithNone(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(watchedFrame(0, inProgress))

	f.machine.OnFrame(bareFrame(0, heroSelection))

	f.wantState(StateRecording)
}

func TestAWatchedGameThatStartedLikeAMatchIsEndedAndNotStartedAgain(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(bareFrame(777, heroSelection))
	f.wantState(StateRecording)

	f.machine.OnFrame(watchedFrame(777, heroSelection))
	// The replay runs on, and is dragged back to its draft.
	f.machine.OnFrame(watchedFrame(777, inProgress))
	f.machine.OnFrame(bareFrame(777, heroSelection))
	f.machine.OnFrame(watchedFrame(777, heroSelection))

	f.wantState(StateIdle)
	f.wantStarts(1)
	f.wantStops(1)
	f.wantWatchedLines(1)
	if rows := f.matches(); len(rows) != 1 || rows[0].VideoPath == "" {
		t.Fatalf("rows = %+v, want what was recorded kept as a match", rows)
	}
}

func TestPlayingInAGameSeenAsWatchedRecordsIt(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(watchedFrame(111, heroSelection))

	f.machine.OnFrame(frame().matchID(111).state(preGameState).build())

	f.wantState(StateRecording)
}

func TestSpectatingFramesDoNotEndAMatchTheUserPlayedIn(t *testing.T) {
	for name, own := range map[string]gsi.Frame{
		"their hero":         frame().matchID(111).state(inProgress).kills(4).deaths(2).build(),
		"their player block": frame().matchID(111).state(heroSelection).noHero().kills(4).deaths(2).build(),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.machine.OnFrame(bareFrame(111, heroSelection))
			f.machine.OnFrame(own)

			f.machine.OnFrame(watchedFrame(111, inProgress))

			f.wantState(StateRecording)
			f.wantStops(0)
			f.machine.ForceFinalize()
			rows := f.matches()
			if len(rows) != 1 || *rows[0].Kills != 4 || *rows[0].Deaths != 2 {
				t.Fatalf("rows = %+v, want their own 4 kills and 2 deaths", rows)
			}
			if markers := f.markers(rows[0].ID); len(markers) != 0 && name == "their hero" {
				t.Fatalf("markers = %+v, want none from the watched frame", markers)
			}
		})
	}
}

func TestWatchedGamesAreRecordedWhenTheUserWantsThem(t *testing.T) {
	// Spectating a live match usually joins it in progress.
	for _, state := range []string{heroSelection, inProgress} {
		f := newFixture(t)
		f.recordWatchedGames(true)

		f.machine.OnFrame(watchedFrame(777, state))
		f.wantState(StateRecording)
		// Like a demo's, a recording under way isn't cut by turning the setting off.
		f.recordWatchedGames(false)
		f.machine.OnFrame(watchedFrame(777, inProgress))
		f.wantState(StateRecording)
		f.wantStarts(1)

		f.machine.OnFrame(watchedFrame(777, postGameState))
		f.wantState(StateIdle)
		if rows := f.matches(); len(rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(rows))
		}
	}
}

func TestTurningOnWatchedGamesAppliesToTheOneBeingWatched(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(watchedFrame(777, inProgress))
	f.wantState(StateIdle)

	f.recordWatchedGames(true)
	f.machine.OnFrame(watchedFrame(777, inProgress))

	f.wantState(StateRecording)
}
