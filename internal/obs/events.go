package obs

import (
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
)

const (
	// OutputStarted is the one moment frames are really being written, the recording's anchor.
	OutputStarted = "OBS_WEBSOCKET_OUTPUT_STARTED"
	OutputStopped = "OBS_WEBSOCKET_OUTPUT_STOPPED"
)

// Events turns OBS's RecordStateChanged events into the confirmed facts the state machine anchors on.
// A stopped recording's path comes from the StopRecord response, with the STOPPED event as the
// fallback. The STARTED event names the file too in the obs-websocket OBS ships now, although its
// protocol docs still say STOPPED only and older versions sent null. HandleRecordState runs on the
// socket reader and must not block.
type Events struct {
	health *Health
	clock  clock.Source
	log    *slog.Logger

	// onStarted arms the black-frame check. It has to return at once.
	onStarted func()
	// onStopped hears of each file OBS has finished closing. It has to return at once too.
	onStopped func(path string)

	mu           sync.Mutex
	hasConfirmed bool
	confirmedAt  int64
	lastStopped  string
	confirm      chan struct{}

	// startedPath is the file the latest confirmed output writes. Unlike the rest it outlives Reset: a
	// reconnect to a relaunched OBS resets the events, and an output that died with the old OBS never
	// gets a STOPPED to name its file. Only the next start clears it.
	startedPath string

	// stopped is closed by the OUTPUT_STOPPED answering a StopRecord this app sent, and nil when no such
	// stop is outstanding. OBS answers StopRecord at once and closes the file about half a second later,
	// rejecting a StartRecord until it has, so a back-to-back start waits on this. Once closed it stays
	// in place, spent, so a later wait on it returns at once. It outlives Reset, which a start runs
	// before it gets as far as waiting.
	stopped        chan struct{}
	stopArmedNanos int64
	// lastStoppedNanos is when the latest OUTPUT_STOPPED arrived, valid once hasStoppedNanos is set.
	lastStoppedNanos int64
	hasStoppedNanos  bool
}

// outputIdle is what awaitOutputIdle found.
type outputIdle int

const (
	// outputReady means nothing is stopping and the settle has passed, so a StartRecord can go out.
	outputReady outputIdle = iota
	// outputStillStopping means the stop this app sent hasn't been confirmed yet. The wait stays armed.
	outputStillStopping
	// outputWaitCancelled means the caller gave up on the wait, for a shutdown.
	outputWaitCancelled
)

// NewEvents returns Events with nothing recorded.
func NewEvents(health *Health, clk clock.Source, logger *slog.Logger) *Events {
	return &Events{health: health, clock: clk, log: logger, onStarted: func() {}, onStopped: func(string) {}}
}

// OnStarted sets what runs on every confirmed start.
func (e *Events) OnStarted(hook func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onStarted = hook
}

// OnStopped sets what runs each time OBS reports a recording stopped and names its file. By then the
// file is closed: OBS answers a StopRecord at once and goes on writing for about half a second.
func (e *Events) OnStopped(hook func(path string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onStopped = hook
}

// HandleRecordState takes one RecordStateChanged event.
func (e *Events) HandleRecordState(outputState, outputPath string) {
	switch outputState {
	case OutputStarted:
		hook := e.markStarted(outputPath)
		e.log.Info("obs: recording confirmed started (OUTPUT_STARTED)")
		hook()
	case OutputStopped:
		hook := e.markStopped(outputPath)
		e.log.Info("obs: recording stopped", "path", outputPath)
		if strings.TrimSpace(outputPath) != "" {
			hook(outputPath)
		}
	default:
		e.log.Debug("obs: record state", "state", outputState)
	}
}

// markStarted records a confirmed start and returns the hook to run for it. The lock is deferred, as
// it is in markStopped, because event delivery carries on past a panic, and a lock left held would
// hang every start after it.
func (e *Events) markStarted(outputPath string) func() {
	e.mu.Lock()
	defer e.mu.Unlock()
	// The instant first, then recording, then waking any waiter last, so a reader that sees
	// recording can always read a start instant and a woken waiter sees both.
	e.confirmedAt = e.clock.WallMillis()
	e.hasConfirmed = true
	// A new output owns the STOPPED path from here on. The reset at the start of StartRecording runs
	// before its corrective stop of the previous recording, whose STOPPED would otherwise leave that
	// file's path looking like this one's.
	e.lastStopped = ""
	e.startedPath = strings.TrimSpace(outputPath)
	e.health.SetRecording(true)
	if e.confirm != nil {
		close(e.confirm)
		e.confirm = nil
	}
	return e.onStarted
}

// markStopped records a stop and returns the hook to run for it.
func (e *Events) markStopped(outputPath string) func(string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if strings.TrimSpace(outputPath) != "" {
		e.lastStopped = outputPath
	}
	e.health.SetRecording(false)
	// The instant before waking the waiter, so it can measure its settle from it.
	e.lastStoppedNanos = e.clock.Nanos()
	e.hasStoppedNanos = true
	if e.stopped != nil {
		select {
		case <-e.stopped:
		default:
			close(e.stopped)
		}
	}
	return e.onStopped
}

// RecordConfirmedWallMillis is when the current or latest recording was confirmed.
func (e *Events) RecordConfirmedWallMillis() (int64, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.confirmedAt, e.hasConfirmed
}

// ClearRecordConfirmation arms a fresh wait and drops the previous instant and file. Call it just
// before StartRecord, or a back-to-back recording could anchor every marker on the previous match's
// start.
func (e *Events) ClearRecordConfirmation() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hasConfirmed = false
	e.confirmedAt = 0
	e.startedPath = ""
	e.confirm = make(chan struct{})
}

// AwaitRecordConfirmed blocks for the OUTPUT_STARTED confirming the recording in flight. With no wait
// armed it reports what is known without blocking.
func (e *Events) AwaitRecordConfirmed(timeout time.Duration) (int64, bool) {
	e.mu.Lock()
	confirm := e.confirm
	if confirm == nil {
		defer e.mu.Unlock()
		return e.confirmedAt, e.hasConfirmed
	}
	e.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-confirm:
		return e.RecordConfirmedWallMillis()
	case <-timer.C:
		return 0, false
	}
}

// abandonConfirmWait wakes a start waiting for OUTPUT_STARTED without confirming it, for an OBS that
// has exited and so will never confirm. With no wait armed it does nothing.
func (e *Events) abandonConfirmWait() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.confirm != nil {
		close(e.confirm)
		e.confirm = nil
	}
}

// expectStopped arms the wait for the OUTPUT_STOPPED of a StopRecord. Call it just before sending the
// request, so an event that beats the response is still counted.
func (e *Events) expectStopped() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopArmedNanos = e.clock.Nanos()
	e.stopped = make(chan struct{})
}

// cancelExpectedStop drops an armed wait whose OUTPUT_STOPPED isn't coming: the StopRecord failed, the
// event landed before the wait was armed, or the connection it belonged to is gone. The settle after a
// STOPPED that did arrive still applies.
func (e *Events) cancelExpectedStop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopped = nil
}

// stopExpectedFor is how long ago the stop wait was armed, or 0 with none armed. It's only meaningful
// right after awaitOutputIdle found the output still stopping, and is how the caller tells a slow stop
// from one whose event is never coming.
func (e *Events) stopExpectedFor() time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped == nil {
		return 0
	}
	return time.Duration(e.clock.Nanos() - e.stopArmedNanos)
}

// awaitOutputIdle blocks until OBS can take a StartRecord: up to timeout for the OUTPUT_STOPPED of an
// outstanding stop, then until settle has passed since the latest OUTPUT_STOPPED. It returns at once
// when no stop is outstanding and none just landed, and gives up when cancel closes.
//
// The event alone isn't enough. A StartRecord that reached OBS in the same instant as the STOPPED event
// was accepted and then never started, which cost the 15-second confirm wait and an OBS restart, while
// starts sent a few tens of milliseconds after it all went through.
func (e *Events) awaitOutputIdle(timeout, settle time.Duration, cancel <-chan struct{}) outputIdle {
	e.mu.Lock()
	stopped := e.stopped
	e.mu.Unlock()

	if stopped != nil {
		timer := time.NewTimer(timeout)
		select {
		case <-stopped:
			timer.Stop()
		case <-timer.C:
			return outputStillStopping
		case <-cancel:
			timer.Stop()
			return outputWaitCancelled
		}
	}

	remaining := e.settleRemaining(settle)
	if remaining <= 0 {
		return outputReady
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-timer.C:
		return outputReady
	case <-cancel:
		return outputWaitCancelled
	}
}

// settleRemaining is how much of settle is still to run since the latest OUTPUT_STOPPED. It reads the
// clock under a deferred lock, so a panic there can't leave the lock held.
func (e *Events) settleRemaining(settle time.Duration) time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.hasStoppedNanos {
		return 0
	}
	return settle - time.Duration(e.clock.Nanos()-e.lastStoppedNanos)
}

// LastStoppedOutputPath is the path seen on a STOPPED event since the latest OUTPUT_STARTED.
func (e *Events) LastStoppedOutputPath() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastStopped
}

// StartedOutputPath is the file the latest confirmed output writes, blank if OBS didn't name it.
func (e *Events) StartedOutputPath() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.startedPath
}

// Reset clears the per-recording state, so a fresh recording can't read a stale start or path. The
// started file is kept, for the reason on startedPath, and so is the stop wait, which a start resets
// before it waits on it.
func (e *Events) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hasConfirmed = false
	e.confirmedAt = 0
	e.lastStopped = ""
	e.confirm = nil
}
