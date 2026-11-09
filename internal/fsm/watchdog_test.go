package fsm

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

type fakeWatched struct {
	mu          sync.Mutex
	state       State
	supervise   int
	release     int
	finalize    int
	orphanRetry int
	order       []string
}

func (w *fakeWatched) SuperviseRecording() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.supervise++
	w.order = append(w.order, "supervise")
}

func (w *fakeWatched) ReleaseIdleAudio() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.release++
}

func (w *fakeWatched) State() State {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

func (w *fakeWatched) ForceFinalize() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finalize++
	w.order = append(w.order, "finalize")
}

func (w *fakeWatched) RetryOrphanedStop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.orphanRetry++
}

func newWatchdogFixture() (*fakeWatched, *Watchdog, *gsi.Heartbeat, *atomic.Int64) {
	watched := &fakeWatched{}
	var nanos atomic.Int64
	nanos.Store(100_000_000_000)
	heartbeat := gsi.NewHeartbeat(clock.New(nanos.Load, func() int64 { return 1 }))
	return watched, NewWatchdog(watched, heartbeat, quietLog()), heartbeat, &nanos
}

func TestEveryTickLetsTheMachineReleaseIdleAudio(t *testing.T) {
	watched, watchdog, _, _ := newWatchdogFixture()
	watched.state = StateIdle

	watchdog.Tick()

	if watched.release != 1 {
		t.Fatalf("release calls = %d", watched.release)
	}
}

func TestWatchdogFiresWhenRecordingAndStale(t *testing.T) {
	watched, watchdog, heartbeat, nanos := newWatchdogFixture()
	watched.state = StateRecording
	heartbeat.MarkAuthorized()
	nanos.Add(31_000_000_000)

	watchdog.Tick()

	if watched.finalize != 1 {
		t.Fatalf("finalize calls = %d", watched.finalize)
	}
}

// A flood of spoofed posts keeps the raw heartbeat fresh but never stamps an authorized frame.
func TestWatchdogFiresWhenOnlyTheRawHeartbeatIsFresh(t *testing.T) {
	watched, watchdog, heartbeat, _ := newWatchdogFixture()
	watched.state = StateRecording
	heartbeat.Mark()

	watchdog.Tick()

	if watched.finalize != 1 {
		t.Fatalf("finalize calls = %d", watched.finalize)
	}
}

func TestWatchdogDoesNotFireWhenRecordingButFresh(t *testing.T) {
	watched, watchdog, heartbeat, nanos := newWatchdogFixture()
	watched.state = StateRecording
	heartbeat.MarkAuthorized()
	nanos.Add(5_000_000_000) // a brief drop must not cut the recording

	watchdog.Tick()

	if watched.finalize != 0 {
		t.Fatalf("finalize calls = %d", watched.finalize)
	}
}

func TestWatchdogDoesNotFireWhenAnAuthorizedFrameJustArrived(t *testing.T) {
	watched, watchdog, heartbeat, _ := newWatchdogFixture()
	watched.state = StateRecording
	heartbeat.MarkAuthorized()

	watchdog.Tick()

	if watched.finalize != 0 {
		t.Fatalf("finalize calls = %d", watched.finalize)
	}
}

func TestWatchdogDoesNotFireWhenNotRecording(t *testing.T) {
	watched, watchdog, heartbeat, nanos := newWatchdogFixture()
	watched.state = StateIdle
	heartbeat.MarkAuthorized()
	nanos.Add(60_000_000_000)

	watchdog.Tick()

	if watched.finalize != 0 {
		t.Fatalf("finalize calls = %d", watched.finalize)
	}
}

// The heal goes first, so a recording OBS stopped writing is dealt with before the silence check.
func TestWatchdogSupervisesBeforeItChecksForSilence(t *testing.T) {
	watched, watchdog, heartbeat, nanos := newWatchdogFixture()
	watched.state = StateRecording
	heartbeat.MarkAuthorized()
	nanos.Add(31_000_000_000)

	watchdog.Tick()

	if len(watched.order) != 2 || watched.order[0] != "supervise" || watched.order[1] != "finalize" {
		t.Fatalf("order = %v", watched.order)
	}
}

func TestOrphanRetryTickDelegatesToTheMachine(t *testing.T) {
	watched, watchdog, _, _ := newWatchdogFixture()

	watchdog.OrphanRetryTick()

	if watched.orphanRetry != 1 {
		t.Fatalf("retry calls = %d", watched.orphanRetry)
	}
}

func TestWatchdogRunTicksUntilCancelled(t *testing.T) {
	watched, watchdog, _, _ := newWatchdogFixture()
	watchdog.tickEvery = time.Millisecond
	watchdog.orphanRetryEvery = time.Millisecond
	runCtx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		watchdog.Run(runCtx)
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		watched.mu.Lock()
		ticked := watched.supervise > 0 && watched.orphanRetry > 0
		watched.mu.Unlock()
		if ticked {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop when cancelled")
	}
	watched.mu.Lock()
	defer watched.mu.Unlock()
	if watched.supervise == 0 || watched.orphanRetry == 0 {
		t.Fatalf("ticks: supervise = %d, retry = %d", watched.supervise, watched.orphanRetry)
	}
}

// The real heartbeat and the real machine together: a frame stops arriving and the recording is cut.
func TestWatchdogCutsARealRecordingAfterGSISilence(t *testing.T) {
	f := newFixture(t)
	heartbeat := gsi.NewHeartbeat(clock.New(f.nanos.Load, func() int64 { return 1 }))
	watchdog := NewWatchdog(f.machine, heartbeat, quietLog())
	f.machine.OnFrame(playingFrame())
	heartbeat.MarkAuthorized()
	f.wantState(StateRecording)

	f.advanceSeconds(29)
	watchdog.Tick()
	f.wantState(StateRecording)

	f.advanceSeconds(2)
	watchdog.Tick()
	f.wantState(StateIdle)

	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
}
