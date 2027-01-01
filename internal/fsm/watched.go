package fsm

import "github.com/raorbit/dota-recorder-go/internal/gsi"

// isOwnGame reports a frame that shows the user playing: their own hero, or their own player block
// saying so. A real match's first frames may show neither, so its absence proves nothing.
func isOwnGame(frame *gsi.Frame) bool {
	return frame.Hero != "" || (isPlaying(frame) && !frame.Spectating)
}

// watchedBlocked reports a game the user only watches, with the recording of those off. Only a
// spectating frame marks a game as watched, never a missing hero. Once marked, the frames of the same
// match that lack the players, such as a replay taken back to its draft, are blocked too, or each
// would start a recording that the next spectating frame ends. The user playing in it lifts that.
func (m *Machine) watchedBlocked(frame *gsi.Frame) bool {
	sameMatch := m.watchedSkipLogged && frame.MatchID == m.watchedMatchID
	if !frame.Spectating && (!sameMatch || frame.MatchID == 0 || isOwnGame(frame)) {
		return false
	}
	if m.settings.Get().RecordWatchedGames {
		m.watchedSkipLogged = false
		return false
	}
	if !sameMatch {
		m.watchedSkipLogged = true
		m.watchedMatchID = frame.MatchID
		m.log.Info("fsm: watching a replay or someone else's match, not recording (recording of watched games is off in settings)",
			"match_id", frame.MatchID)
	}
	return true
}

// endIfOnlyWatched ends the recording of a game whose first frames looked like any match's and that
// turns out to be only watched. What was recorded is kept as a match: nothing here deletes a file with
// something in it, and the sweeper reclaims it like any other. A recording the user has been seen
// playing in goes on, whatever they watch after leaving.
func (m *Machine) endIfOnlyWatched(frame *gsi.Frame) bool {
	s := m.session
	if !frame.Spectating || s == nil || s.watchSettled || m.settings.Get().RecordWatchedGames {
		return false
	}
	m.watchedSkipLogged = true
	m.watchedMatchID = frame.MatchID
	m.log.Info("fsm: the game being recorded is only being watched, finalizing its recording (recording of watched games is off in settings)",
		"match_id", frame.MatchID)
	m.finalizeRecording()
	return true
}
