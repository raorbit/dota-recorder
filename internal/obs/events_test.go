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
