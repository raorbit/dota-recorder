package shell

import (
	"math"
	"strconv"
	"time"
)

const (
	// statusPollEvery is how often the recorder's status is read for the background toasts.
	statusPollEvery = 3 * time.Second

	// orphanNotifyDelay is how long OBS has to keep writing a file the recorder let go of before the
	// user is told. The recorder retries the stop itself, and a blip it heals shouldn't raise a toast.
	orphanNotifyDelay = time.Minute

	// diskNotifyDebounce spaces the low-disk toasts out. The hourly free-space check repeats its
	// observation for as long as the drive stays low.
	diskNotifyDebounce = 10 * time.Minute

	orphanToastID      = "orphaned-recording"
	lowDiskToastID     = "low-disk"
	unrecordedToastID  = "match-not-recorded"
	noMatchDataToastID = "no-match-data"
	blackToastID       = "black-capture"

	orphanTitle  = "OBS is still recording"
	orphanBody   = "A recording is running that the recorder has lost track of. Open Dota 2 Recorder to stop it."
	lowDiskTitle = "Low disk space"

	unrecordedTitle = "This match isn't being recorded"

	// noMatchDataProblem is the one problem that isn't a live match's (bridge.ProblemNoMatchData).
	noMatchDataProblem = "noMatchData"
	noMatchDataTitle   = "Dota isn't sending match data"
	noMatchDataBody    = "Your matches won't be recorded until setup is finished. Open Dota 2 Recorder to finish it."

	blackTitle = "The recording is black"
	blackBody  = "Dota's picture isn't being captured. If Steam or Dota runs as administrator, turn that off, then restart Steam and Dota. " +
		"If another OBS or clip app is capturing Dota, close it."
)

// unrecordedBody says what to do about a match that isn't being recorded. The match may be over by the
// time the window is open, so the toast carries the advice itself. The window words the same reasons
// in frontend/src/lib/recorder-problem.ts.
func unrecordedBody(reason string) string {
	switch reason {
	case "obsSetupFailed":
		return "The recorder couldn't set up its copy of OBS. Make sure drive C has free space and your antivirus isn't blocking it, then restart Dota 2 Recorder."
	case "obsNotReady":
		return "OBS has no picture or sound to record. Check the audio sources in Settings, then restart Dota 2 Recorder."
	case "obsNotRendering":
		return "OBS can't draw a picture, which usually means the graphics driver has a problem. Restart your PC."
	case "obsStartFailed":
		return "OBS couldn't start recording. Make sure the recordings folder exists and its drive has free space, then restart Dota 2 Recorder."
	}
	return "OBS, which does the recording, isn't running. Your antivirus may be blocking it. Quit Dota 2 Recorder from the tray and start it again."
}

// StatusReading is the part of the recorder's status the background toasts read.
type StatusReading struct {
	// Recording is OBS reporting an active recording output.
	Recording bool
	// FSMState is the state machine's state: IDLE, ARMED, RECORDING or STOPPING.
	FSMState string
	// OBSWanted is whether OBS should be running: Dota is open or a frame arrived lately.
	OBSWanted bool
	// CaptureBlack is whether the current or last recording came out black.
	CaptureBlack bool
	// Problem is why nothing is being recorded (bridge.Problem), blank while nothing is wrong.
	// ProblemMatchID is the match it's about, 0 when it has no id or the problem isn't a match's.
	Problem        string
	ProblemMatchID int64
	// LowDisk is the latest low-disk observation, nil while the video drive is healthy.
	LowDisk *LowDiskReading
	// PendingDeletes is how many recording and clip deletes the core still has to do: queued behind
	// the maintenance lock, or running.
	PendingDeletes int
}

// LowDiskReading is one low-disk observation.
type LowDiskReading struct {
	FreeBytes int64
	// ObservedAtMs is when the check ran. A new value means a new observation.
	ObservedAtMs int64
}

// isOrphanedRecording reports the condition the window's stop button acts on: OBS says it's recording
// while the state machine isn't. A nil reading means the recorder didn't answer, and unknown is not
// orphaned.
func isOrphanedRecording(reading *StatusReading) bool {
	return reading != nil && reading.Recording && reading.FSMState != "RECORDING"
}

// orphanStreak debounces the orphaned-recording toast to one per streak.
type orphanStreak struct {
	active   bool
	since    time.Time
	notified bool
}

// step advances the streak and reports whether to notify now. The toast fires once the condition has
// held for orphanNotifyDelay, and not again until it has cleared and come back.
func (s orphanStreak) step(active bool, now time.Time) (orphanStreak, bool) {
	if !active {
		return orphanStreak{}, false
	}
	if !s.active {
		s = orphanStreak{active: true, since: now}
	}
	if s.notified || now.Sub(s.since) < orphanNotifyDelay {
		return s, false
	}
	s.notified = true
	return s, true
}

// problemToasts keeps the toast about a problem to one per match, or one per run of Dota.
type problemToasts struct {
	// last is the problem of the last reading, blank for none.
	last string
	// toldMatchID is the last match the user was told about, 0 while it has no id.
	toldMatchID int64
}

// step takes one reading's problem and reports whether to notify now. A match left and rejoined, or
// one whose recording broke off twice, brings its problem back and is not told again. A match gets its
// id late at times, and that doesn't make it another one.
func (p *problemToasts) step(problem string, matchID int64) bool {
	last := p.last
	p.last = problem
	if problem == "" {
		return false
	}
	if problem == noMatchDataProblem {
		return last != problem
	}
	goesOn := last != "" && last != noMatchDataProblem && (p.toldMatchID == 0 || matchID == 0)
	told := goesOn || (matchID != 0 && matchID == p.toldMatchID)
	if matchID != 0 || !told {
		p.toldMatchID = matchID
	}
	return !told
}

// backgroundNotifier decides when the background toasts are due. They belong to the process
// rather than the window because a closed window is destroyed: nothing in it survives to raise them.
type backgroundNotifier struct {
	notify func(id, title, body string)

	orphan  orphanStreak
	problem problemToasts
	// black is whether the last reading had a black capture. The recorder clears it as each recording
	// starts, so a new one is another recording's.
	black bool
	// lastDiskObservedAtMs is the observation the last decision was made on, so a poll that sees the
	// same one again never notifies twice.
	lastDiskObservedAtMs int64
	diskSeen             bool
	lastDiskNotifiedAt   time.Time
}

// onStatus takes one reading, nil when the recorder gave none.
func (n *backgroundNotifier) onStatus(reading *StatusReading, now time.Time) {
	var fire bool
	n.orphan, fire = n.orphan.step(isOrphanedRecording(reading), now)
	if fire {
		n.notify(orphanToastID, orphanTitle, orphanBody)
	}

	if reading == nil {
		return
	}
	if n.problem.step(reading.Problem, reading.ProblemMatchID) {
		if reading.Problem == noMatchDataProblem {
			n.notify(noMatchDataToastID, noMatchDataTitle, noMatchDataBody)
		} else {
			n.notify(unrecordedToastID, unrecordedTitle, unrecordedBody(reading.Problem))
		}
	}
	if reading.CaptureBlack && !n.black {
		n.notify(blackToastID, blackTitle, blackBody)
	}
	n.black = reading.CaptureBlack

	if reading.LowDisk == nil {
		return
	}
	low := reading.LowDisk
	if n.diskSeen && low.ObservedAtMs == n.lastDiskObservedAtMs {
		return
	}
	n.diskSeen, n.lastDiskObservedAtMs = true, low.ObservedAtMs
	if !n.lastDiskNotifiedAt.IsZero() && now.Sub(n.lastDiskNotifiedAt) < diskNotifyDebounce {
		return
	}
	n.lastDiskNotifiedAt = now
	n.notify(lowDiskToastID, lowDiskTitle, lowDiskBody(low.FreeBytes))
}

// isBackgroundToast reports a toast this notifier raises, by its id.
func isBackgroundToast(id string) bool {
	switch id {
	case orphanToastID, lowDiskToastID, unrecordedToastID, noMatchDataToastID, blackToastID:
		return true
	}
	return false
}

// lowDiskBody words the free space for a person: whole gigabytes from 10 up, one decimal below.
func lowDiskBody(freeBytes int64) string {
	gb := float64(freeBytes) / 1e9
	if gb >= 10 {
		gb = math.Round(gb)
	} else {
		gb = math.Round(gb*10) / 10
	}
	return strconv.FormatFloat(gb, 'f', -1, 64) +
		" GB free on the video drive. Recording stops when the drive is full. Lower Max storage or delete recordings."
}
