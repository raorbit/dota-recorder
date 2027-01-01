package fsm

import "github.com/raorbit/dota-recorder-go/internal/gsi"

// session is the recording in flight, owned by the Machine under its lock.
//
// recordConfirmedNanos is the monotonic anchor every marker offset is measured from.
// recordConfirmedWallMs is the matching wall-clock stamp for storage and display. surrogateID keys
// the recording before the Dota match id is known.
//
// The latest hero, match id and K/D/A are kept here so finalize can still write them when the
// terminal POST_GAME frame leaves those blocks out.
type session struct {
	surrogateID           string
	recordConfirmedWallMs int64
	recordConfirmedNanos  int64
	recordStartedWallMs   int64
	// obsEpoch is the last OBS connection the output was seen active on, from the confirmed start on, so
	// supervision can tell an output that died with its OBS from one that OBS stopped while running.
	obsEpoch uint64

	lastFrame *gsi.Frame
	tagger    *taggerState
	markers   []PendingMarker
	pauses    []pauseSpan

	hero         string
	matchID      int64
	kills        int
	deaths       int
	assists      int
	radiantScore int
	direScore    int

	// reachedGameInProgress tells a new match's opening draft apart from this match's own repeated
	// arm-state frames, so the latter don't thrash stop and start.
	reachedGameInProgress bool

	// watchSettled is set once a spectating frame can no longer end this recording: the user has been
	// seen playing in it, or it is a watched game they asked to record.
	watchSettled bool

	// heroDemo is latched from the first frame carrying a map name. A session is entirely demo or
	// entirely not, so a later flip means a new session, and a frame with no map block can't change it.
	heroDemo        bool
	mapIdentitySeen bool

	// menuSinceNanos is when Dota was first seen in its menu, valid while inMenu.
	inMenu         bool
	menuSinceNanos int64

	outputBytesSeen   bool
	outputBytes       int64
	outputGrewAtNanos int64
}

func newSession() *session {
	return &session{tagger: newTaggerState()}
}

// pauseSpan is a buffered pause in wall-clock milliseconds. end is nil only while the pause is open.
type pauseSpan struct {
	start int64
	end   *int64
}

// observeOutputBytes records OBS's latest written-bytes count and returns how long it has gone
// without growing, or 0 if it just grew or this is the first reading.
func (s *session) observeOutputBytes(bytes, nowNanos int64) int64 {
	if !s.outputBytesSeen || bytes > s.outputBytes {
		s.outputBytesSeen = true
		s.outputBytes = bytes
		s.outputGrewAtNanos = nowNanos
		return 0
	}
	return (nowNanos - s.outputGrewAtNanos) / 1_000_000
}

// menuMillis is how long Dota has been in its menu as of frame, 0 while it isn't. Only a frame that
// names its map ends the stay: a heartbeat, with no map and no player, says nothing either way.
func (s *session) menuMillis(frame *gsi.Frame) int64 {
	if frame.MapName != "" {
		s.inMenu = false
		return 0
	}
	if isMenu(frame) && !s.inMenu {
		s.inMenu = true
		s.menuSinceNanos = frame.MonotonicNanos
	}
	if !s.inMenu {
		return 0
	}
	return (frame.MonotonicNanos - s.menuSinceNanos) / 1_000_000
}

func (s *session) hasOpenPause() bool {
	return len(s.pauses) > 0 && s.pauses[len(s.pauses)-1].end == nil
}

// openPause starts a span on a false-to-true paused edge. A stutter in the flag can't nest spans.
func (s *session) openPause(startWall int64) {
	if s.hasOpenPause() {
		return
	}
	s.pauses = append(s.pauses, pauseSpan{start: startWall})
}

// closePause ends the open span. The clamp means a backward wall-clock step between the two edges
// collapses the span to zero width rather than storing an end before its start.
func (s *session) closePause(endWall int64) {
	if !s.hasOpenPause() {
		return
	}
	open := &s.pauses[len(s.pauses)-1]
	end := max(open.start, endWall)
	open.end = &end
}

// drainPauses returns the spans for persistence, closing a span still open at finalize.
func (s *session) drainPauses(finalizeWall int64) []pauseSpan {
	if s.hasOpenPause() {
		s.closePause(finalizeWall)
	}
	return s.pauses
}

// observe snapshots the match facts from a frame. Frames without the blocks leave the last good
// values alone: a reconnect drops the player block, and copying those zeros would let a dropout
// followed by silence store 0/0/0 over the real score.
//
// The score is only read from a frame that names its map. Between games Dota sits in the menu, whose
// frames have no map block and a player block with no score in it. Those zeros would overwrite the
// score of a game left without a POST_GAME: a demo closed by the next match being accepted keeps no
// other record of it, since nothing enriches a row with no match id.
func (s *session) observe(frame *gsi.Frame) {
	if frame.MatchID != 0 {
		s.matchID = frame.MatchID
	}
	if !s.mapIdentitySeen && frame.MapName != "" {
		s.mapIdentitySeen = true
		s.heroDemo = frame.IsHeroDemo()
	}
	// A spectating frame only gets this far with the recording of watched games on.
	if frame.Spectating || isOwnGame(frame) {
		s.watchSettled = true
	}
	if frame.HeroPresent && frame.Hero != "" {
		s.hero = frame.Hero
	}
	if frame.PlayerPresent && frame.MapName != "" {
		s.kills = frame.Kills
		s.deaths = frame.Deaths
		s.assists = frame.Assists
	}
	s.radiantScore = frame.RadiantScore
	s.direScore = frame.DireScore
}
