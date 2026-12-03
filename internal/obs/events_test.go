package obs

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
)

func newTestEvents() (*Events, *Health, *atomic.Int64) {
	health := &Health{}
	var wall atomic.Int64
	wall.Store(1_000)
	return NewEvents(health, clock.New(func() int64 { return 0 }, wall.Load), quietLog()), health, &wall
}

func TestStartedMarksRecordingAndCapturesTheConfirmedInstant(t *testing.T) {
	events, health, wall := newTestEvents()
	wall.Store(5_000)

	events.HandleRecordState(OutputStarted, "")

	if !health.IsRecording() {
		t.Error("OUTPUT_STARTED must mark recording")
	}
	if at, ok := events.RecordConfirmedWallMillis(); !ok || at != 5_000 {
		t.Fatalf("confirmed = %d, %v", at, ok)
	}
}

func TestStartedDoesNotDependOnTheEventsPath(t *testing.T) {
	events, health, _ := newTestEvents()

	events.HandleRecordState(OutputStarted, "")

	if !health.IsRecording() || events.LastStoppedOutputPath() != "" {
		t.Fatalf("recording = %v, path = %q", health.IsRecording(), events.LastStoppedOutputPath())
	}
}

func TestStoppedClearsRecordingAndCapturesThePath(t *testing.T) {
	events, health, _ := newTestEvents()
	events.HandleRecordState(OutputStarted, "")

	events.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)

	if health.IsRecording() {
		t.Error("OUTPUT_STOPPED must clear recording")
	}
	if got := events.LastStoppedOutputPath(); got != `C:\videos\match.mkv` {
		t.Fatalf("path = %q", got)
	}
}

func TestStoppedHandsTheClosedFileToTheHook(t *testing.T) {
	events, _, _ := newTestEvents()
	var closed []string
	events.OnStopped(func(path string) { closed = append(closed, path) })
	events.HandleRecordState(OutputStarted, "")

	events.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)

	if len(closed) != 1 || closed[0] != `C:\videos\match.mkv` {
		t.Fatalf("closed = %q", closed)
	}
}

// Older versions of obs-websocket sent no path with the event, and a blank one names no file.
func TestStoppedWithABlankPathRunsNoHook(t *testing.T) {
	events, _, _ := newTestEvents()
	calls := 0
	events.OnStopped(func(string) { calls++ })

	events.HandleRecordState(OutputStopped, "")
	events.HandleRecordState(OutputStopped, "   ")
	events.HandleRecordState(OutputStarted, `C:\videos\match.mkv`)

	if calls != 0 {
		t.Fatalf("calls = %d", calls)
	}
}

// The reset runs before the corrective stop of the previous recording, so that stop's STOPPED lands
// after it. The new STARTED must disown the old file's path.
func TestStartedDropsTheStoppedPathOfTheRecordingBeforeIt(t *testing.T) {
	events, _, _ := newTestEvents()
	events.HandleRecordState(OutputStarted, "")
	events.Reset()
	events.HandleRecordState(OutputStopped, `C:\videos\previous.mkv`)
	events.HandleRecordState(OutputStarted, "")

	if got := events.LastStoppedOutputPath(); got != "" {
		t.Fatalf("path = %q", got)
	}

	events.HandleRecordState(OutputStopped, `C:\videos\current.mkv`)
	if got := events.LastStoppedOutputPath(); got != `C:\videos\current.mkv` {
		t.Fatalf("path = %q", got)
	}
}

func TestStartedArmsTheBlackFrameCheck(t *testing.T) {
	events, _, _ := newTestEvents()
	var armed atomic.Int64
	events.OnStarted(func() { armed.Add(1) })

	events.HandleRecordState(OutputStarted, "")

	if armed.Load() != 1 {
		t.Fatalf("armed = %d", armed.Load())
	}
}

func TestStoppedKeepsTheBlackCaptureWarning(t *testing.T) {
	events, health, _ := newTestEvents()
	health.SetCaptureBlack(true)

	events.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)

	if !health.IsCaptureBlack() {
		t.Fatal("the warning has to outlive the recording")
	}
}

func TestStoppedWithABlankPathDoesNotOverwriteState(t *testing.T) {
	events, health, _ := newTestEvents()

	events.HandleRecordState(OutputStopped, "   ")

	if health.IsRecording() || events.LastStoppedOutputPath() != "" {
		t.Fatalf("recording = %v, path = %q", health.IsRecording(), events.LastStoppedOutputPath())
	}
}

func TestIntermediateAndEmptyStatesAreInert(t *testing.T) {
	events, health, _ := newTestEvents()

	events.HandleRecordState("OBS_WEBSOCKET_OUTPUT_STARTING", "")
	events.HandleRecordState("OBS_WEBSOCKET_OUTPUT_RECONNECTING", "")
	events.HandleRecordState("", "")

	if health.IsRecording() {
		t.Error("recording changed")
	}
	if _, ok := events.RecordConfirmedWallMillis(); ok {
		t.Error("confirmed changed")
	}
	if events.LastStoppedOutputPath() != "" {
		t.Error("path changed")
	}
}

func TestResetClearsThePerRecordingState(t *testing.T) {
	events, _, _ := newTestEvents()
	events.HandleRecordState(OutputStarted, "")
	events.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)

	events.Reset()

	if _, ok := events.RecordConfirmedWallMillis(); ok {
		t.Error("confirmed not cleared")
	}
	if events.LastStoppedOutputPath() != "" {
		t.Error("path not cleared")
	}
}

// A reconnect resets the events, but an output that died with its OBS still needs its file named.
func TestTheStartedFileOutlivesAResetAndTheNextStartDropsIt(t *testing.T) {
	events, _, _ := newTestEvents()
	events.HandleRecordState(OutputStarted, `C:/videos/match.mp4`)

	events.Reset()
	if got := events.StartedOutputPath(); got != `C:/videos/match.mp4` {
		t.Fatalf("path = %q", got)
	}

	events.ClearRecordConfirmation()
	if got := events.StartedOutputPath(); got != "" {
		t.Fatalf("path = %q", got)
	}
}

func TestAwaitReturnsTheInstantWhenStartedArrives(t *testing.T) {
	events, _, wall := newTestEvents()
	events.ClearRecordConfirmation()
	wall.Store(9_000)

	events.HandleRecordState(OutputStarted, "")
	at, ok := events.AwaitRecordConfirmed(time.Second)

	if !ok || at != 9_000 {
		t.Fatalf("at = %d, %v", at, ok)
	}
}

func TestAwaitWakesWhenStartedArrivesFromAnotherGoroutine(t *testing.T) {
	events, _, _ := newTestEvents()
	events.ClearRecordConfirmation()

	go func() {
		time.Sleep(10 * time.Millisecond)
		events.HandleRecordState(OutputStarted, "")
	}()

	if _, ok := events.AwaitRecordConfirmed(5 * time.Second); !ok {
		t.Fatal("the waiter was not woken")
	}
}

func TestAwaitReportsNothingWhenStartedNeverArrives(t *testing.T) {
	events, _, _ := newTestEvents()
	events.ClearRecordConfirmation()

	if _, ok := events.AwaitRecordConfirmed(20 * time.Millisecond); ok {
		t.Fatal("expected no confirmation")
	}
}

func TestClearingReArmsForABackToBackRecording(t *testing.T) {
	events, _, wall := newTestEvents()
	events.ClearRecordConfirmation()
	events.HandleRecordState(OutputStarted, "")
	first, ok := events.AwaitRecordConfirmed(time.Second)
	if !ok {
		t.Fatal("first recording not confirmed")
	}

	events.ClearRecordConfirmation()
	if _, ok := events.RecordConfirmedWallMillis(); ok {
		t.Fatal("clearing must drop the prior instant")
	}

	wall.Add(500)
	events.HandleRecordState(OutputStarted, "")
	second, ok := events.AwaitRecordConfirmed(time.Second)
	if !ok || second < first {
		t.Fatalf("second = %d, first = %d, ok = %v", second, first, ok)
	}
}

func TestAwaitWithNothingArmedReturnsWithoutBlocking(t *testing.T) {
	events, _, _ := newTestEvents()
	events.HandleRecordState(OutputStarted, "")

	done := make(chan struct{})
	go func() {
		events.AwaitRecordConfirmed(time.Minute)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("it blocked")
	}
}

func TestResetDropsTheWaitSoAwaitDoesNotBlock(t *testing.T) {
	events, _, _ := newTestEvents()
	events.ClearRecordConfirmation()
	events.Reset()

	done := make(chan bool, 1)
	go func() {
		_, ok := events.AwaitRecordConfirmed(time.Minute)
		done <- ok
	}()

	select {
	case ok := <-done:
		if ok {
			t.Fatal("expected nothing confirmed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it blocked")
	}
}

// newStopTestEvents runs on a monotonic clock the test moves by hand.
func newStopTestEvents() (*Events, *atomic.Int64) {
	var nanos atomic.Int64
	clk := clock.New(nanos.Load, func() int64 { return 1_000 })
	return NewEvents(&Health{}, clk, quietLog()), &nanos
}

// awaitIdleWithin runs awaitOutputIdle on another goroutine and fails the test if it blocks.
func awaitIdleWithin(t *testing.T, events *Events, timeout, settle time.Duration, cancel <-chan struct{}) outputIdle {
	t.Helper()
	done := make(chan outputIdle, 1)
	go func() { done <- events.awaitOutputIdle(timeout, settle, cancel) }()
	select {
	case got := <-done:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("it blocked")
		return 0
	}
}

// A first recording, or one long after the last stop, must not pay any wait.
func TestOutputIdleWithNoStopOutstandingReturnsWithoutBlocking(t *testing.T) {
	events, _ := newStopTestEvents()

	if got := awaitIdleWithin(t, events, time.Minute, time.Minute, nil); got != outputReady {
		t.Fatalf("got %v", got)
	}
	if got := events.stopExpectedFor(); got != 0 {
		t.Fatalf("stopExpectedFor = %v", got)
	}
}

func TestOutputIdleHoldsUntilStoppedArrivesThenSettles(t *testing.T) {
	// The real clock, since the settle is measured on the clock and waited on a timer.
	events, _, _ := newTestEvents()
	start := time.Now()
	events.clock = clock.New(func() int64 { return int64(time.Since(start)) }, func() int64 { return 1_000 })
	events.expectStopped()
	const stoppedAfter, settle = 60 * time.Millisecond, 40 * time.Millisecond
	go func() {
		time.Sleep(stoppedAfter)
		events.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)
	}()

	begin := time.Now()
	got := events.awaitOutputIdle(5*time.Second, settle, nil)
	elapsed := time.Since(begin)

	if got != outputReady {
		t.Fatalf("got %v", got)
	}
	// A lower bound only: the wait can't end before the event plus the settle.
	if elapsed < stoppedAfter+settle-5*time.Millisecond {
		t.Fatalf("returned after %v", elapsed)
	}
}

func TestOutputIdleReportsStillStoppingWhenStoppedNeverArrives(t *testing.T) {
	events, nanos := newStopTestEvents()
	events.expectStopped()
	nanos.Add(int64(70 * time.Millisecond))

	if got := events.awaitOutputIdle(20*time.Millisecond, 0, nil); got != outputStillStopping {
		t.Fatalf("got %v", got)
	}
	// The caller reads this to tell a slow stop from a lost event, so it counts from the arming.
	if got := events.stopExpectedFor(); got != 70*time.Millisecond {
		t.Fatalf("stopExpectedFor = %v", got)
	}
	// Still armed: the next attempt waits on the same stop rather than sailing through.
	if got := events.awaitOutputIdle(20*time.Millisecond, 0, nil); got != outputStillStopping {
		t.Fatalf("second attempt got %v", got)
	}
}

func TestOutputIdleIsReadyOnceTheSettleHasPassed(t *testing.T) {
	events, nanos := newStopTestEvents()
	events.expectStopped()
	events.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)
	nanos.Add(int64(time.Hour))

	if got := awaitIdleWithin(t, events, time.Minute, time.Hour, nil); got != outputReady {
		t.Fatalf("got %v", got)
	}
	// A spent wait stays in place and keeps answering at once.
	if got := awaitIdleWithin(t, events, time.Minute, 0, nil); got != outputReady {
		t.Fatalf("again got %v", got)
	}
}

func TestCancellingTheExpectedStopDropsTheWait(t *testing.T) {
	events, _ := newStopTestEvents()
	events.expectStopped()
	events.cancelExpectedStop()

	if got := awaitIdleWithin(t, events, time.Minute, 0, nil); got != outputReady {
		t.Fatalf("got %v", got)
	}
	if got := events.stopExpectedFor(); got != 0 {
		t.Fatalf("stopExpectedFor = %v", got)
	}
}

// A start resets the per-recording state before it waits for the previous stop, so a reset that
// dropped the wait would leave a back-to-back start never holding off.
func TestResetKeepsAnArmedStopWait(t *testing.T) {
	events, _ := newStopTestEvents()
	events.expectStopped()
	events.Reset()

	if got := events.awaitOutputIdle(20*time.Millisecond, 0, nil); got != outputStillStopping {
		t.Fatalf("got %v", got)
	}
}

// OBS ended the output on its own a moment ago: nothing is outstanding, but a start sent right now
// would still land on top of the stop.
func TestOutputIdleSettlesAfterAStopNobodyAskedFor(t *testing.T) {
	events, _, _ := newTestEvents()
	start := time.Now()
	events.clock = clock.New(func() int64 { return int64(time.Since(start)) }, func() int64 { return 1_000 })
	const settle = 50 * time.Millisecond
	begin := time.Now()
	events.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)

	if got := events.awaitOutputIdle(time.Minute, settle, nil); got != outputReady {
		t.Fatalf("got %v", got)
	}
	if elapsed := time.Since(begin); elapsed < settle-5*time.Millisecond {
		t.Fatalf("returned after %v", elapsed)
	}
}

func TestOutputIdleGivesUpWhenCancelled(t *testing.T) {
	cancel := make(chan struct{})
	close(cancel)

	waiting, _ := newStopTestEvents()
	waiting.expectStopped()
	if got := awaitIdleWithin(t, waiting, time.Minute, 0, cancel); got != outputWaitCancelled {
		t.Fatalf("waiting for the stop: got %v", got)
	}

	settling, _ := newStopTestEvents()
	settling.HandleRecordState(OutputStopped, `C:\videos\match.mkv`)
	if got := awaitIdleWithin(t, settling, time.Minute, time.Hour, cancel); got != outputWaitCancelled {
		t.Fatalf("settling: got %v", got)
	}
}
