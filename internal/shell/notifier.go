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

	orphanToastID  = "orphaned-recording"
	lowDiskToastID = "low-disk"

	orphanTitle  = "OBS is still recording"
	orphanBody   = "A recording is running that the recorder has lost track of. Open Dota 2 Recorder to stop it."
	lowDiskTitle = "Low disk space"
)

// StatusReading is the part of the recorder's status the background toasts read.
type StatusReading struct {
	// Recording is OBS reporting an active recording output.
	Recording bool
	// FSMState is the state machine's state: IDLE, ARMED, RECORDING or STOPPING.
	FSMState string
	// OBSWanted is whether OBS should be running: Dota is open or a frame arrived lately.
	OBSWanted bool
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

// backgroundNotifier decides when the two background toasts are due. They belong to the process
// rather than the window because a closed window is destroyed: nothing in it survives to raise them.
type backgroundNotifier struct {
	notify func(id, title, body string)

	orphan orphanStreak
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

	if reading == nil || reading.LowDisk == nil {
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
