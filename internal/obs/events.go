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

	mu           sync.Mutex
	hasConfirmed bool
	confirmedAt  int64
	lastStopped  string
	confirm      chan struct{}

	// startedPath is the file the latest confirmed output writes. Unlike the rest it outlives Reset: a
	// reconnect to a relaunched OBS resets the events, and an output that died with the old OBS never
	// gets a STOPPED to name its file. Only the next start clears it.
	startedPath string
}

// NewEvents returns Events with nothing recorded.
func NewEvents(health *Health, clk clock.Source, logger *slog.Logger) *Events {
	return &Events{health: health, clock: clk, log: logger, onStarted: func() {}}
}

// OnStarted sets what runs on every confirmed start.
func (e *Events) OnStarted(hook func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onStarted = hook
}

// HandleRecordState takes one RecordStateChanged event.
func (e *Events) HandleRecordState(outputState, outputPath string) {
	switch outputState {
	case OutputStarted:
		e.mu.Lock()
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
		hook := e.onStarted
		e.mu.Unlock()
		e.log.Info("obs: recording confirmed started (OUTPUT_STARTED)")
		hook()
	case OutputStopped:
		e.mu.Lock()
		if strings.TrimSpace(outputPath) != "" {
			e.lastStopped = outputPath
		}
		e.mu.Unlock()
		e.health.SetRecording(false)
		e.log.Info("obs: recording stopped", "path", outputPath)
	default:
		e.log.Debug("obs: record state", "state", outputState)
	}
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
// started file is kept, for the reason on startedPath.
func (e *Events) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hasConfirmed = false
	e.confirmedAt = 0
	e.lastStopped = ""
	e.confirm = nil
}
