package fsm

import "github.com/raorbit/dota-recorder-go/internal/gsi"

const (
	// unrecordedAfterMS is how long a live match may go without its recording before the user is told.
	// It leaves time for an OBS that is still starting, or that the healer has just restarted.
	unrecordedAfterMS = 30_000

	// unrecordedStaleMS is how long the word of the last frame holds. Dota closed mid-match sends
	// nothing that ends it, and a start can hold the next frame back for 15 seconds.
	unrecordedStaleMS = 30_000
)

// StartFailure is why a recording couldn't start, in a word the window and the toasts pick their
// advice by. The frontend has the same list (RecorderProblemReason in frontend/src/api/client.ts).
type StartFailure string

const (
	// OBSNotConnected means OBS isn't running, or doesn't answer.
	OBSNotConnected StartFailure = "obsNotConnected"
	// OBSNotReady means OBS has no active scene or no live audio source.
	OBSNotReady StartFailure = "obsNotReady"
	// OBSNotRendering means OBS can't draw its scene: its graphics device is gone.
	OBSNotRendering StartFailure = "obsNotRendering"
	// OBSStartFailed means OBS refused the start, or accepted it and never confirmed it.
	OBSStartFailed StartFailure = "obsStartFailed"
)

// Unrecorded is a live match that should be recording and isn't. MatchID is 0 while Dota hasn't
// given one.
type Unrecorded struct {
	Reason  StartFailure
	MatchID int64
}

// failedStarts is a run of starts that failed in one match. It's replaced rather than changed, so a
// status poll reads it without the machine's lock, which a start can hold for 15 seconds.
type failedStarts struct {
	match Unrecorded
	// sinceNanos is when the first frame that should have started the recording arrived, and
	// seenNanos when the machine last heard from the match.
	sinceNanos, seenNanos int64
}

// Unrecorded returns the match that is going on without being recorded, once that has lasted long
// enough to tell the user, or nil. A match that isn't recorded on purpose never counts: no start is
// tried for it.
func (m *Machine) Unrecorded() *Unrecorded {
	failed := m.failedStarts.Load()
	if failed == nil {
		return nil
	}
	// Measured to the last frame rather than to now, so a match Dota dropped early on never counts.
	lasted, silent := failed.seenNanos-failed.sinceNanos, m.clock.Nanos()-failed.seenNanos
	if lasted < unrecordedAfterMS*1_000_000 || silent >= unrecordedStaleMS*1_000_000 {
		return nil
	}
	match := failed.match
	return &match
}

// trackFailedStarts follows one frame the machine has just handled, whose start failed for the given
// reason, blank when none was tried.
func (m *Machine) trackFailedStarts(frame *gsi.Frame, reason StartFailure) {
	failed := m.failedStarts.Load()
	if reason == "" {
		if failed == nil {
			return
		}
		live := isArmState(frame.GameState) || (frame.GameState == stateGameInProgress && isPlaying(frame))
		leftForTheMenu := frame.MapName == "" && frame.Activity == "menu"
		if live || leftForTheMenu || frame.GameState == statePostGame {
			// A live frame that tried no start is recording, or left alone on purpose.
			m.failedStarts.Store(nil)
			return
		}
		// Loading, a phase between the draft and the game, or a heartbeat: the match is still on.
		next := *failed
		next.seenNanos = m.clock.Nanos()
		m.failedStarts.Store(&next)
		return
	}

	next := failedStarts{match: Unrecorded{Reason: reason, MatchID: frame.MatchID}, sinceNanos: frame.MonotonicNanos}
	sameMatch := failed != nil &&
		(failed.match.MatchID == 0 || frame.MatchID == 0 || failed.match.MatchID == frame.MatchID)
	if sameMatch {
		next.sinceNanos = failed.sinceNanos
		if next.match.MatchID == 0 {
			next.match.MatchID = failed.match.MatchID
		}
		// A start that fails gets OBS restarted, so finding it away or half up right after says less
		// than the failure did.
		if reason == OBSNotConnected || reason == OBSNotReady {
			switch failed.match.Reason {
			case OBSNotRendering, OBSStartFailed:
				next.match.Reason = failed.match.Reason
			}
		}
	}
	next.seenNanos = m.clock.Nanos()
	m.failedStarts.Store(&next)
}
