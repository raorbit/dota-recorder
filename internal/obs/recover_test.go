package obs

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
)

// syncBuffer is a log sink a test can read while goroutines write to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func capturedLog() (*slog.Logger, *syncBuffer) {
	sink := &syncBuffer{}
	return slog.New(slog.NewTextHandler(sink, nil)), sink
}

// returnsWithin fails the test if fn blocks, which is how a lock left held by a panic shows up.
func returnsWithin(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked", what)
	}
}

func TestLogPanicLogsThePanicWithItsStack(t *testing.T) {
	log, sink := capturedLog()

	func() {
		defer logPanic(log, "the test unit")
		panic("boom")
	}()

	out := sink.String()
	if !strings.Contains(out, "the test unit panicked") || !strings.Contains(out, "boom") || !strings.Contains(out, "goroutine") {
		t.Fatalf("log = %q", out)
	}
}

type panickyConnector struct {
	calls atomic.Int64
}

func (p *panickyConnector) EnsureConnected() bool {
	if p.calls.Add(1) == 1 {
		panic("ensure connected")
	}
	return false
}

func (p *panickyConnector) ConfigureScene() error { return nil }

func TestASchedulerTickThatPanicsIsSkippedAndTheNextOneRuns(t *testing.T) {
	obs := &panickyConnector{}
	log, sink := capturedLog()
	s := NewScheduler(obs, &Health{}, &fakeWanted{true}, nil, log)

	s.safeTick()
	s.safeTick()

	if got := obs.calls.Load(); got != 2 {
		t.Fatalf("ticks reaching the controller = %d", got)
	}
	if !strings.Contains(sink.String(), "the connection tick panicked") {
		t.Fatalf("log = %q", sink.String())
	}
}

func TestADemandTickThatPanicsIsSkippedAndTheNextOneRuns(t *testing.T) {
	lines := &lineLog{}
	// No Demand, so reading it panics on every poll.
	m := NewManager(ManagerOptions{Health: &Health{}, Log: lines.add})

	returnsWithin(t, "the first poll", m.tick)
	// The overlap guard was released on the way out, so this poll runs and panics too, rather than
	// being dropped as overlapping.
	returnsWithin(t, "the second poll", m.tick)

	panics := 0
	for _, line := range lines.snapshot() {
		if strings.Contains(line, "the demand check panicked") {
			panics++
		}
	}
	if panics != 2 {
		t.Fatalf("logged panics = %d, lines = %v", panics, lines.snapshot())
	}
}

func TestALaunchThatPanicsLeavesTheNextLaunchFree(t *testing.T) {
	f := newRelauncherFixture()
	var calls atomic.Int64
	f.startFn = func() error {
		if calls.Add(1) == 1 {
			panic("start")
		}
		return nil
	}

	f.r.Launch()
	if f.r.IsLaunching() {
		t.Fatal("a launch that panicked must not leave one in flight")
	}
	f.r.Launch()

	if got := f.starts.Load(); got != 2 {
		t.Fatalf("starts = %d", got)
	}
	found := false
	for _, line := range f.logs.snapshot() {
		found = found || strings.Contains(line, "OBS launch panicked")
	}
	if !found {
		t.Fatalf("lines = %v", f.logs.snapshot())
	}
}

func TestASpawnThatPanicsLeavesTheSupervisorUsable(t *testing.T) {
	f := newSupervisorFixture(t)
	f.opts.spawn = func(string, []string, string, io.Writer, io.Writer) (process, error) {
		panic("spawn")
	}
	s := NewSupervisor(f.opts)

	func() {
		defer func() { recover() }()
		s.Start()
	}()

	returnsWithin(t, "IsRunning", func() {
		if s.IsRunning() {
			t.Error("nothing was spawned")
		}
	})
	returnsWithin(t, "Stop", s.Stop)
}

func TestAnExitHandlerThatPanicsLeavesTheSupervisorReadingStopped(t *testing.T) {
	f := newSupervisorFixture(t)
	f.opts.OnUnexpectedExit = func(ExitInfo) { panic("on exit") }
	s := NewSupervisor(f.opts)
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	f.spawner.child(0).exit(1)

	waitFor(t, "the exit to be noted", func() bool { return !s.IsRunning() })
	waitFor(t, "the panic to be logged", func() bool {
		for _, line := range f.lines.snapshot() {
			if strings.Contains(line, "watching OBS's exit panicked") {
				return true
			}
		}
		return false
	})
}

func TestABlackFrameCheckThatPanicsIsSkipped(t *testing.T) {
	health := &Health{}
	health.SetRecording(true)
	log, sink := capturedLog()
	g := &BlackFrameGuard{health: health, log: log, sampleLuma: func() (float64, bool) { panic("sample") }}

	returnsWithin(t, "the check", g.runCheck)

	if !strings.Contains(sink.String(), "the black-frame check panicked") {
		t.Fatalf("log = %q", sink.String())
	}
}

// Event delivery carries on past a handler that panicked, so the lock that handler held must not be
// left held against every start after it.
func TestARecordStateEventThatPanicsReleasesTheEventsLock(t *testing.T) {
	var boom atomic.Bool
	boom.Store(true)
	clk := clock.New(func() int64 {
		if boom.Load() {
			panic("clock")
		}
		return 0
	}, func() int64 { return 1_000 })
	events := NewEvents(&Health{}, clk, quietLog())
	s := &session{log: quietLog()}

	s.deliverRecordState(events.HandleRecordState, OutputStopped, `C:\videos\a.mkv`)
	s.deliverRecordState(events.HandleRecordState, OutputStarted, "")

	boom.Store(false)
	returnsWithin(t, "reading the events", func() {
		events.LastStoppedOutputPath()
		events.RecordConfirmedWallMillis()
		events.expectStopped()
	})
}

func TestRecordStateEventsStillArriveAfterOneWhoseHandlerPanicked(t *testing.T) {
	f := newFakeServer(t)
	got := make(chan string, 2)
	var calls atomic.Int64
	dialFake(t, f, libraryResponseTimeout, connectConfig{
		OnRecordState: func(output, path string) {
			if calls.Add(1) == 1 {
				panic("handler")
			}
			got <- path
		},
	})
	for _, path := range []string{`C:\v\first.mkv`, `C:\v\second.mkv`} {
		f.send(5, map[string]any{
			"eventType":   "RecordStateChanged",
			"eventIntent": 64,
			"eventData":   map[string]any{"outputActive": false, "outputState": OutputStopped, "outputPath": path},
		})
	}

	select {
	case path := <-got:
		if path != `C:\v\second.mkv` {
			t.Fatalf("path = %q", path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event after the one that panicked never arrived")
	}
}

// A request that panicked may have left the library mid-request, so its caller gets an error, the
// gate is free again and the session is dropped for the next connect to replace.
func TestARequestThatPanicsFailsTheCallAndDropsTheSession(t *testing.T) {
	s := &session{log: quietLog(), gate: make(chan struct{}, 1), lost: make(chan struct{})}

	_, err := call(s, time.Second, func() (json.RawMessage, error) { panic("request") })

	if err == nil {
		t.Fatal("expected the call to fail")
	}
	select {
	case <-s.lost:
	case <-time.After(5 * time.Second):
		t.Fatal("the session should be dropped")
	}
	returnsWithin(t, "taking the gate", func() { s.gate <- struct{}{} })
}

// A request sent straight after another must not find the gate still held: it would read as one that
// had to wait its turn, and a render probe that then timed out would pass for unknown, not broken.
func TestTheGateIsFreeOnceACallReturns(t *testing.T) {
	s := &session{log: quietLog(), gate: make(chan struct{}, 1), lost: make(chan struct{})}

	for round := range 2000 {
		if _, err := call(s, time.Second, func() (json.RawMessage, error) { return nil, nil }); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		select {
		case s.gate <- struct{}{}:
			<-s.gate
		default:
			t.Fatalf("round %d: the gate was still held after the call returned", round)
		}
	}
}

type panickyJob struct{}

func (panickyJob) Assign(int) error { panic("assign") }

// The launch recovers from a panic after OBS has started. That OBS is still running, so its exit has
// to be seen, or it would read as running for good and never be relaunched.
func TestAChildIsWatchedEvenWhenTheStepAfterItsStartPanics(t *testing.T) {
	f := newSupervisorFixture(t)
	f.opts.Job = panickyJob{}
	s := NewSupervisor(f.opts)

	func() {
		defer func() { recover() }()
		s.Start()
	}()

	returnsWithin(t, "IsRunning", func() {
		if !s.IsRunning() {
			t.Error("the OBS that started should read as running")
		}
	})

	f.spawner.child(0).exit(1)

	waitFor(t, "the exit to be noted", func() bool { return !s.IsRunning() })
	waitFor(t, "the exit to be reported", func() bool { return f.exits.Load() == 1 })
}
