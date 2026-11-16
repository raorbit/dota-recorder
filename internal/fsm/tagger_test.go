package fsm

import (
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

const (
	taggerAnchor   = int64(1_000_000_000_000)
	taggerDuration = 600.0
)

func millisAsNanos(ms int64) int64 { return ms * 1_000_000 }

func diffOnce(prev, curr gsi.Frame) []PendingMarker {
	return diff(&prev, &curr, newTaggerState(), taggerAnchor, taggerDuration)
}

// replay runs frames through one shared state, as the state machine does.
func replay(frames ...gsi.Frame) []PendingMarker {
	state := newTaggerState()
	var all []PendingMarker
	for i := 1; i < len(frames); i++ {
		all = append(all, diff(&frames[i-1], &frames[i], state, taggerAnchor, taggerDuration)...)
	}
	return all
}

func countMarkers(markers []PendingMarker, kind string) int {
	n := 0
	for _, marker := range markers {
		if marker.Type == kind {
			n++
		}
	}
	return n
}

func kinds(markers []PendingMarker) []string {
	out := make([]string, len(markers))
	for i, marker := range markers {
		out[i] = marker.Type
	}
	return out
}

func wantCounts(t *testing.T, markers []PendingMarker, kills, deaths, assists int) {
	t.Helper()
	if got := countMarkers(markers, "kill"); got != kills {
		t.Errorf("kills = %d, want %d (%v)", got, kills, kinds(markers))
	}
	if got := countMarkers(markers, "death"); got != deaths {
		t.Errorf("deaths = %d, want %d (%v)", got, deaths, kinds(markers))
	}
	if got := countMarkers(markers, "assist"); got != assists {
		t.Errorf("assists = %d, want %d (%v)", got, assists, kinds(markers))
	}
}

func TestFirstFrameOfARecordingEmitsNothing(t *testing.T) {
	curr := frame().wall(5_000).kills(3).build()
	if got := diff(nil, &curr, newTaggerState(), taggerAnchor, taggerDuration); len(got) != 0 {
		t.Fatalf("markers = %v", got)
	}
}

func TestNoChangeEmitsNothing(t *testing.T) {
	prev := frame().kills(2).deaths(1).assists(4).build()
	curr := frame().kills(2).deaths(1).assists(4).build()
	if got := diffOnce(prev, curr); len(got) != 0 {
		t.Fatalf("markers = %v", got)
	}
}

// One tick can trade a kill, an assist and the player's own death. The death counter and the alive
// edge describe the same death, so it's one marker.
func TestCountersAreIndependentWithinOneTick(t *testing.T) {
	prev := frame().kills(2).assists(3).deaths(1).alive(true).build()
	curr := frame().kills(3).assists(4).deaths(2).alive(false).build()

	wantCounts(t, diffOnce(prev, curr), 1, 1, 1)
}

func TestMultiKillDeltaEmitsOneMarkerPerIncrement(t *testing.T) {
	prev := frame().kills(4).build()
	curr := frame().kills(6).build()

	wantCounts(t, diffOnce(prev, curr), 2, 0, 0)
}

// A counter no match can reach, from a corrupt post: one jump emits a bounded burst, not a marker per
// unit, and the mark still moves to the new total, so the next real increment is one marker.
func TestAnAbsurdCounterJumpEmitsABoundedBurstAndMovesTheMark(t *testing.T) {
	const absurd = 1_000_000_000_000
	markers := replay(
		frame().kills(0).deaths(0).assists(0).build(),
		frame().kills(absurd).deaths(absurd).assists(absurd).alive(false).build(),
		frame().kills(absurd+1).deaths(absurd).assists(absurd).alive(false).build(),
	)

	wantCounts(t, markers, maxMarkersPerJump+1, maxMarkersPerJump, maxMarkersPerJump)
}

func TestTheLargestRealJumpStillEmitsOneMarkerPerIncrement(t *testing.T) {
	prev := frame().kills(0).assists(0).build()
	curr := frame().kills(maxMarkersPerJump).assists(maxMarkersPerJump).build()

	wantCounts(t, diffOnce(prev, curr), maxMarkersPerJump, 0, maxMarkersPerJump)
}

func TestFallingEdgeDeathRequiresTheHeroOnBothFrames(t *testing.T) {
	prev := frame().alive(true).heroPresent(true).build()
	curr := frame().alive(false).heroPresent(true).build()

	wantCounts(t, diffOnce(prev, curr), 0, 1, 0)
}

func TestHeroBlockVanishingIsNotAPhantomDeath(t *testing.T) {
	prev := frame().alive(true).heroPresent(true).build()
	curr := frame().noHero().build()

	if got := diffOnce(prev, curr); len(got) != 0 {
		t.Fatalf("markers = %v", got)
	}
}

func TestHeroBlockAppearingIsNeitherADeathNorARevive(t *testing.T) {
	prev := frame().noHero().build()
	curr := frame().alive(true).heroPresent(true).build()

	if got := diffOnce(prev, curr); len(got) != 0 {
		t.Fatalf("markers = %v", got)
	}
}

// The running totals returning after a dropped player block must not burst out as markers.
func TestPlayerBlockVanishingThenReturningNonZeroIsNotPhantomMarkers(t *testing.T) {
	absent := frame().noPlayer().build()
	back := frame().player(true).kills(8).deaths(5).assists(3).build()

	if got := diffOnce(absent, back); len(got) != 0 {
		t.Fatalf("markers = %v", got)
	}
}

// game_clock is wildly different on purpose, to show it isn't the offset's source.
func TestVideoOffsetIsTheMonotonicDeltaFromTheAnchorNotTheGameClock(t *testing.T) {
	prev := frame().mono(taggerAnchor).kills(0).clock(0).build()
	curr := frame().mono(taggerAnchor + millisAsNanos(42_500)).kills(1).clock(999).build()

	markers := diffOnce(prev, curr)
	if len(markers) != 1 {
		t.Fatalf("markers = %v", markers)
	}
	kill := markers[0]
	if kill.VideoOffsetS != 42.5 {
		t.Errorf("offset = %v", kill.VideoOffsetS)
	}
	if kill.GameClock == nil || *kill.GameClock != 999 {
		t.Errorf("game clock = %v, want the display label kept", kill.GameClock)
	}
	if kill.Source != "gsi" {
		t.Errorf("source = %q", kill.Source)
	}
}

func TestOffsetIgnoresTheWallClockSoABackwardStepDoesNotShiftTheMarker(t *testing.T) {
	prev := frame().wall(taggerAnchor).mono(taggerAnchor).kills(0).build()
	curr := frame().wall(taggerAnchor - 9_000_000).mono(taggerAnchor + millisAsNanos(12_000)).kills(1).build()

	if got := diffOnce(prev, curr)[0].VideoOffsetS; got != 12.0 {
		t.Fatalf("offset = %v", got)
	}
}

func TestOffsetClampsToTheDurationAndFloorsAtZero(t *testing.T) {
	prev := frame().mono(taggerAnchor).kills(0).build()

	over := frame().mono(taggerAnchor + millisAsNanos(10_000_000)).kills(1).build()
	if got := diffOnce(prev, over)[0].VideoOffsetS; got != taggerDuration {
		t.Errorf("offset = %v, want clamped to the duration", got)
	}

	before := frame().mono(taggerAnchor - millisAsNanos(5_000)).kills(1).build()
	if got := diffOnce(prev, before)[0].VideoOffsetS; got != 0 {
		t.Errorf("offset = %v, want floored at zero", got)
	}
}

func TestDeathEdgeLeadingTheCounterOnAnAdjacentTickIsOneDeath(t *testing.T) {
	f0 := frame().deaths(1).alive(true).build()
	f1 := frame().deaths(1).alive(false).build()
	f2 := frame().deaths(2).alive(false).build()

	wantCounts(t, replay(f0, f1, f2), 0, 1, 0)
}

func TestDeathCounterLeadingTheEdgeOnAnAdjacentTickIsOneDeath(t *testing.T) {
	f0 := frame().deaths(1).alive(true).build()
	f1 := frame().deaths(2).alive(true).build()
	f2 := frame().deaths(2).alive(false).build()

	wantCounts(t, replay(f0, f1, f2), 0, 1, 0)
}

func TestTwoDeathsWithARespawnBetweenEmitTwo(t *testing.T) {
	f0 := frame().deaths(1).alive(true).build()
	f1 := frame().deaths(2).alive(false).build()
	f2 := frame().deaths(2).alive(true).build()
	f3 := frame().deaths(3).alive(false).build()

	wantCounts(t, replay(f0, f1, f2, f3), 0, 2, 0)
}

// The whole alive window between two deaths was dropped by GSI, so no respawn edge is ever seen.
// The counter is still monotonic, so the second death has to be tagged anyway.
func TestTwoDeathsWithTheRespawnWindowUnobservedEmitTwo(t *testing.T) {
	f0 := frame().deaths(1).alive(true).build()
	f1 := frame().deaths(2).alive(false).build()
	f2 := frame().deaths(3).alive(false).build()

	wantCounts(t, replay(f0, f1, f2), 0, 2, 0)
}

// The edge tags a death while the counter lags, and the hero respawns before the counter catches up.
// The high-water mark keeps the late increment from re-emitting it.
func TestDeathCounterCatchingUpAfterARespawnIsStillOneDeath(t *testing.T) {
	f0 := frame().deaths(0).alive(true).build()
	f1 := frame().deaths(0).alive(false).build()
	f2 := frame().deaths(0).alive(true).build()
	f3 := frame().deaths(1).alive(true).build()

	wantCounts(t, replay(f0, f1, f2, f3), 0, 1, 0)
}

// An edge before any player-present frame must not emit a phantom, or seed the baseline at zero so
// that the first real frame bursts out its running total.
func TestFallingEdgeBeforeAnyPlayerPresentFrameTagsNothing(t *testing.T) {
	f0 := frame().noPlayer().alive(true).heroPresent(true).build()
	f1 := frame().alive(false).heroPresent(true).player(false).build()
	f2 := frame().deaths(3).alive(true).heroPresent(true).player(true).build()

	wantCounts(t, replay(f0, f1, f2), 0, 0, 0)
}

func TestDeathDuringASingleFrameBlockDropoutIsEmittedWhenTheBlockReturns(t *testing.T) {
	present1 := frame().deaths(1).alive(true).heroPresent(true).player(true).build()
	heartbeat := frame().noHero().noPlayer().build()
	present2 := frame().deaths(2).alive(false).heroPresent(true).player(true).build()

	wantCounts(t, replay(present1, heartbeat, present2), 0, 1, 0)
}

func TestKillDuringASingleFrameBlockDropoutIsEmittedWhenTheBlockReturns(t *testing.T) {
	present1 := frame().kills(2).player(true).build()
	heartbeat := frame().noPlayer().build()
	present2 := frame().kills(3).player(true).build()

	wantCounts(t, replay(present1, heartbeat, present2), 1, 0, 0)
}

func TestAssistDuringASingleFrameBlockDropoutIsEmittedWhenTheBlockReturns(t *testing.T) {
	present1 := frame().assists(4).player(true).build()
	heartbeat := frame().noPlayer().build()
	present2 := frame().assists(5).player(true).build()

	wantCounts(t, replay(present1, heartbeat, present2), 0, 0, 1)
}

func TestPlayerBlockDropoutThenReturningUnchangedIsNotPhantomMarkers(t *testing.T) {
	present1 := frame().kills(6).assists(2).player(true).build()
	heartbeat := frame().noPlayer().build()
	present2 := frame().kills(6).assists(2).player(true).build()

	if got := replay(present1, heartbeat, present2); len(got) != 0 {
		t.Fatalf("markers = %v", kinds(got))
	}
}

func TestTaggerStateStartsUnseeded(t *testing.T) {
	state := newTaggerState()

	if state.deaths.seeded() {
		t.Error("no player-present frame yet, so the baseline isn't seeded")
	}
	if state.deathEmittedThisEpisode {
		t.Error("the latch starts clear")
	}
}

func TestSeedMarksTheCounterAndHoldsTheBaseline(t *testing.T) {
	state := newTaggerState()
	state.deaths.seedIfUnseeded(5)

	if !state.deaths.seeded() || state.deaths.value != 5 {
		t.Fatalf("counter = %+v", state.deaths)
	}
}

func TestSeedNeverReseedsAnAlreadySeededMark(t *testing.T) {
	state := newTaggerState()
	state.deaths.seedIfUnseeded(1)
	state.deaths.seedIfUnseeded(7)

	if state.deaths.value != 1 {
		t.Fatalf("value = %d, want only the first frame to seed", state.deaths.value)
	}
}

func TestEachSessionGetsItsOwnTaggerState(t *testing.T) {
	a, b := newSession(), newSession()

	a.tagger.deathEmittedThisEpisode = true
	a.tagger.deaths.seedIfUnseeded(1)

	if b.tagger.deathEmittedThisEpisode || b.tagger.deaths.seeded() {
		t.Fatal("tagger state must be per session")
	}
}
