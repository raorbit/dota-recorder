package fsm

import "github.com/raorbit/dota-recorder-go/internal/gsi"

const unseen = -1

// PendingMarker is a timeline marker detected live and not yet persisted. The offset is already
// resolved against the record-confirmed anchor. GameClock is a display label, never offset math.
type PendingMarker struct {
	Type         string
	VideoOffsetS float64
	GameClock    *int
	Label        string
	Source       string
}

func gsiMarker(kind string, offset float64, gameClock *int) PendingMarker {
	return PendingMarker{Type: kind, VideoOffsetS: offset, GameClock: gameClock, Source: "gsi"}
}

// highWaterCounter is the running total of one monotonic GSI counter already tagged as markers. It
// stays unseen until the first player-present frame sets it, so a recording that joins a match in
// progress doesn't burst out the existing counts.
type highWaterCounter struct{ value int }

func newCounter() highWaterCounter { return highWaterCounter{value: unseen} }

func (c *highWaterCounter) seeded() bool { return c.value != unseen }

func (c *highWaterCounter) seedIfUnseeded(total int) {
	if c.value == unseen {
		c.value = total
	}
}

// taggerState is what the tagger carries across ticks of one recording. It makes death detection
// survive the desyncs a plain previous-to-current diff misses: the counter and the alive flag landing
// on adjacent ticks, or a block dropping out on the exact tick of the event.
type taggerState struct {
	deaths, kills, assists highWaterCounter

	// deathEmittedThisEpisode records that the current dead episode already produced a marker. It
	// gates only the falling edge, so a new death the counter reveals is never suppressed.
	deathEmittedThisEpisode bool
}

func newTaggerState() *taggerState {
	return &taggerState{deaths: newCounter(), kills: newCounter(), assists: newCounter()}
}

// offsetSeconds is where a GSI event lands in the recorded file: the monotonic time between OBS
// confirming the start and the frame arriving, clamped to [0, durationS]. It never reads game_clock,
// which is negative before the horn and frozen during pauses.
func offsetSeconds(frameNanos, recordConfirmedNanos int64, durationS float64) float64 {
	raw := float64(frameNanos-recordConfirmedNanos) / 1e9
	if raw < 0 {
		return 0
	}
	if raw > durationS {
		return durationS
	}
	return raw
}

// diff turns one tick into markers for the player. kills, deaths and assists are running totals, each
// compared with its own high-water mark, and a delta of N emits N markers because a dropped frame can
// batch several into one tick.
//
// A death comes from the counter, or from the alive flag falling when the counter lags, but one death
// is always one marker however far apart the two signals land.
//
// prev is nil for the first frame of a recording, where no diff is possible.
func diff(prev, curr *gsi.Frame, state *taggerState, recordConfirmedNanos int64, durationS float64) []PendingMarker {
	if prev == nil || curr == nil {
		return nil
	}
	var markers []PendingMarker

	offset := offsetSeconds(curr.MonotonicNanos, recordConfirmedNanos, durationS)
	gameClock := curr.GameClock
	clockLabel := &gameClock

	// Seeded from prev so the very first delta of a recording is still captured.
	if prev.PlayerPresent {
		state.deaths.seedIfUnseeded(prev.Deaths)
		state.kills.seedIfUnseeded(prev.Kills)
		state.assists.seedIfUnseeded(prev.Assists)
	}

	// Reset on the rising edge only: the counter can move while alive is still true, and clearing the
	// latch between the two signals would count that death twice.
	respawned := curr.HeroPresent && curr.Alive && (!prev.HeroPresent || !prev.Alive)
	if respawned {
		state.deathEmittedThisEpisode = false
	}

	if curr.PlayerPresent {
		markers = emitBeyondMark(markers, "kill", &state.kills, curr.Kills, offset, clockLabel)
		markers = emitBeyondMark(markers, "assist", &state.assists, curr.Assists, offset, clockLabel)
	}

	// The counter is authoritative and deliberately not gated by the latch: a death whose respawn
	// window was dropped, or whose tick lost the block, is revealed once the block returns.
	deathCounterFired := false
	if curr.PlayerPresent && state.deaths.seeded() {
		if fresh := curr.Deaths - state.deaths.value; fresh > 0 {
			markers = emitIncrements(markers, "death", fresh, offset, clockLabel)
			state.deaths.value = curr.Deaths
			state.deathEmittedThisEpisode = true
			deathCounterFired = true
		}
	}

	// The fallback for a lagging counter. It needs the hero on both frames, or a vanished block would
	// read as a death, and it advances the mark so the counter catching up later can't emit it again.
	if !deathCounterFired &&
		!state.deathEmittedThisEpisode &&
		state.deaths.seeded() &&
		prev.HeroPresent && curr.HeroPresent &&
		prev.Alive && !curr.Alive {
		markers = append(markers, gsiMarker("death", offset, clockLabel))
		state.deaths.value++
		state.deathEmittedThisEpisode = true
	}

	return markers
}

func emitBeyondMark(markers []PendingMarker, kind string, mark *highWaterCounter, total int, offset float64, gameClock *int) []PendingMarker {
	if !mark.seeded() {
		return markers
	}
	if fresh := total - mark.value; fresh > 0 {
		markers = emitIncrements(markers, kind, fresh, offset, gameClock)
		mark.value = total
	}
	return markers
}

// maxMarkersPerJump bounds the markers one counter jump emits. A real jump between two frames is a few
// at most, a fight batched into one tick by dropped frames, so only a corrupt counter gets near it.
// Without a bound such a counter would have the machine emit and journal a marker per unit under its
// lock for as long as the number is large. The caller still moves the mark to the new total.
const maxMarkersPerJump = 10

func emitIncrements(markers []PendingMarker, kind string, delta int, offset float64, gameClock *int) []PendingMarker {
	for range min(delta, maxMarkersPerJump) {
		markers = append(markers, gsiMarker(kind, offset, gameClock))
	}
	return markers
}
