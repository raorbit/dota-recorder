package obs

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

type fakeProcess struct {
	pid      int
	stdout   io.Writer
	stderr   io.Writer
	done     chan struct{}
	exitOnce sync.Once
	code     atomic.Int64
	kills    atomic.Int64
	hang     bool
}

func newFakeProcess() *fakeProcess {
	return &fakeProcess{pid: 8765, done: make(chan struct{})}
}

func (p *fakeProcess) PID() int { return p.pid }

func (p *fakeProcess) Kill() error {
	p.kills.Add(1)
	if !p.hang {
		p.exit(0)
	}
	return nil
}

func (p *fakeProcess) Done() <-chan struct{} { return p.done }
func (p *fakeProcess) ExitCode() int         { return int(p.code.Load()) }

func (p *fakeProcess) exit(code int) {
	p.exitOnce.Do(func() {
		p.code.Store(int64(code))
		close(p.done)
	})
}

type fakeSpawner struct {
	mu       sync.Mutex
	children []*fakeProcess
	paths    []string
	args     [][]string
	dirs     []string
	err      error
	onSpawn  func(*fakeProcess)
	hang     bool
}

func (f *fakeSpawner) spawn(path string, args []string, dir string, stdout, stderr io.Writer) (process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	child := newFakeProcess()
	child.stdout, child.stderr = stdout, stderr
	child.hang = f.hang
	f.children = append(f.children, child)
	f.paths = append(f.paths, path)
	f.args = append(f.args, args)
	f.dirs = append(f.dirs, dir)
	if f.onSpawn != nil {
		go f.onSpawn(child)
	}
	return child, nil
}

func (f *fakeSpawner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.children)
}

func (f *fakeSpawner) child(i int) *fakeProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.children[i]
}

type fakeJob struct{ assigned []int }

func (j *fakeJob) Assign(pid int) error {
	j.assigned = append(j.assigned, pid)
	return nil
}

type supervisorFixture struct {
	spawner   *fakeSpawner
	job       *fakeJob
	connected atomic.Bool
	lines     *lineLog
	exits     *atomic.Int64
	hardKills *atomic.Int64
	opts      SupervisorOptions
}

type lineLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *lineLog) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
}

func (l *lineLog) contains(line string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Contains(l.lines, line)
}

func (l *lineLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func writeExe(t *testing.T, layout Layout) {
	t.Helper()
	if err := os.MkdirAll(layout.BinDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.OBS64(), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newSupervisorFixture(t *testing.T) *supervisorFixture {
	t.Helper()
	layout := NewLayout(filepath.Join(t.TempDir(), "obs"))
	writeExe(t, layout)
	f := &supervisorFixture{
		spawner:   &fakeSpawner{},
		job:       &fakeJob{},
		lines:     &lineLog{},
		exits:     &atomic.Int64{},
		hardKills: &atomic.Int64{},
	}
	f.connected.Store(true)
	f.opts = SupervisorOptions{
		Layout:     layout,
		Port:       4466,
		Password:   "pw",
		Collection: "c",
		Profile:    "p",
		Scene:      "s",
		Connected:  f.connected.Load,
		Job:        f.job,
		Log:        f.lines.add,
		OnUnexpectedExit: func(ExitInfo) {
			f.exits.Add(1)
		},
		spawn: f.spawner.spawn,
		hardKill: func(int) error {
			f.hardKills.Add(1)
			return nil
		},
	}
	return f
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestStartResolvesOnceTheAppReportsOBSConnected(t *testing.T) {
	f := newSupervisorFixture(t)
	s := NewSupervisor(f.opts)

	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if f.spawner.count() != 1 {
		t.Fatalf("spawns = %d", f.spawner.count())
	}
	if !slices.Equal(f.job.assigned, []int{8765}) {
		t.Fatalf("assigned = %v, want OBS tied to this process", f.job.assigned)
	}
	if !s.IsRunning() {
		t.Fatal("expected running")
	}
}

func TestOnUnexpectedExitFiresWhenOBSExitsWithoutAStop(t *testing.T) {
	f := newSupervisorFixture(t)
	s := NewSupervisor(f.opts)
	s.Start()

	f.spawner.child(0).exit(3)

	waitFor(t, "the exit callback", func() bool { return f.exits.Load() == 1 })
	if s.IsRunning() {
		t.Error("expected not running")
	}
}

func TestOnUnexpectedExitDoesNotFireForARequestedStop(t *testing.T) {
	f := newSupervisorFixture(t)
	s := NewSupervisor(f.opts)
	s.Start()

	s.Stop()
	time.Sleep(20 * time.Millisecond)

	if f.exits.Load() != 0 {
		t.Fatalf("exits = %d", f.exits.Load())
	}
	if f.spawner.child(0).kills.Load() != 1 {
		t.Fatalf("kills = %d", f.spawner.child(0).kills.Load())
	}
}

func TestTheReadinessPollAbortsPromptlyWhenOBSCrashesDuringStartup(t *testing.T) {
	f := newSupervisorFixture(t)
	f.connected.Store(false)
	f.opts.HealthTimeout = 5 * time.Second
	s := NewSupervisor(f.opts)

	done := make(chan error, 1)
	go func() { done <- s.Start() }()
	waitFor(t, "the spawn", func() bool { return f.spawner.count() == 1 })
	f.spawner.child(0).exit(1)

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "superseded") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the poll did not abort")
	}
}

func TestStartFailsDescriptivelyAndNeverSpawnsWhenTheExeIsMissing(t *testing.T) {
	f := newSupervisorFixture(t)
	os.Remove(f.opts.Layout.OBS64())
	s := NewSupervisor(f.opts)

	err := s.Start()

	if err == nil || !strings.Contains(err.Error(), "OBS executable not found") || !strings.Contains(err.Error(), filepath.Join("bin", "64bit", "obs64.exe")) {
		t.Fatalf("err = %v", err)
	}
	if f.spawner.count() != 0 {
		t.Fatal("nothing should spawn")
	}
}

func TestAFailedSpawnIsReturnedRatherThanCrashing(t *testing.T) {
	f := newSupervisorFixture(t)
	f.spawner.err = errors.New("access denied")
	s := NewSupervisor(f.opts)

	err := s.Start()

	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("err = %v", err)
	}
	if f.exits.Load() != 0 {
		t.Error("a launch failure is not a crash")
	}
}

func TestStopEscalatesToATreeKillWhenOBSDoesNotExitInTime(t *testing.T) {
	f := newSupervisorFixture(t)
	f.spawner.hang = true
	s := NewSupervisor(f.opts)
	s.Start()

	done := make(chan struct{})
	go func() {
		s.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(stopGracePeriod + 3*time.Second):
		t.Fatal("Stop did not return")
	}

	if f.spawner.child(0).kills.Load() != 1 {
		t.Errorf("kills = %d", f.spawner.child(0).kills.Load())
	}
	if f.hardKills.Load() != 1 {
		t.Errorf("tree kills = %d", f.hardKills.Load())
	}
}

func TestAStopBeforeTheSpawnAbortsWithoutSpawning(t *testing.T) {
	f := newSupervisorFixture(t)
	s := NewSupervisor(f.opts)
	s.Stop()

	err := s.Start()

	if !errors.Is(err, ErrStartAborted) {
		t.Fatalf("err = %v", err)
	}
	if f.spawner.count() != 0 {
		t.Fatal("nothing should spawn")
	}
	if f.exits.Load() != 0 {
		t.Error("an aborted start is not a crash")
	}
}

func TestSpawnsOBSWithTheExactPortableArgsAndWorkingDirectory(t *testing.T) {
	f := newSupervisorFixture(t)
	s := NewSupervisor(f.opts)

	if err := s.Start(); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"--portable", "--multi", "--minimize-to-tray", "--disable-updater", "--disable-missing-files-check",
		"--collection", "c", "--profile", "p", "--scene", "s",
		"--websocket_port", "4466", "--websocket_password", "pw", "--websocket_ipv4_only",
	}
	if !slices.Equal(f.spawner.args[0], want) {
		t.Fatalf("args = %v", f.spawner.args[0])
	}
	if !strings.HasSuffix(f.spawner.paths[0], filepath.Join("bin", "64bit", "obs64.exe")) {
		t.Fatalf("path = %q", f.spawner.paths[0])
	}
	if !strings.HasSuffix(f.spawner.dirs[0], filepath.Join("bin", "64bit")) {
		t.Fatalf("dir = %q", f.spawner.dirs[0])
	}
}

func startScrubbing(t *testing.T, password string) (*supervisorFixture, *Supervisor) {
	t.Helper()
	f := newSupervisorFixture(t)
	f.opts.Password = password
	s := NewSupervisor(f.opts)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	return f, s
}

func TestScrubsTheWebsocketPasswordFromLogLines(t *testing.T) {
	f, _ := startScrubbing(t, "pw")

	io.WriteString(f.spawner.child(0).stdout, "starting websocket with password pw here\n")

	if !f.lines.contains("starting websocket with password *** here") {
		t.Fatalf("lines = %v", f.lines.snapshot())
	}
}

func TestDoesNotCorruptLinesWhenThePasswordIsEmpty(t *testing.T) {
	f, _ := startScrubbing(t, "")

	io.WriteString(f.spawner.child(0).stdout, "hello world\n")

	if !f.lines.contains("hello world") {
		t.Fatalf("lines = %v", f.lines.snapshot())
	}
}

func TestRedactsASecretSplitAcrossTwoChunks(t *testing.T) {
	f, _ := startScrubbing(t, "supersecret")
	stdout := f.spawner.child(0).stdout

	io.WriteString(stdout, "pw super")
	if len(f.lines.snapshot()) != 0 {
		t.Fatalf("a partial line was emitted: %v", f.lines.snapshot())
	}
	io.WriteString(stdout, "secret done\n")

	if !f.lines.contains("pw *** done") {
		t.Fatalf("lines = %v", f.lines.snapshot())
	}
}

func TestFlushesABufferedPartialFinalLineOnExitScrubbed(t *testing.T) {
	f, _ := startScrubbing(t, "supersecret")
	child := f.spawner.child(0)

	io.WriteString(child.stdout, "bye supersecret")
	if f.lines.contains("bye ***") {
		t.Fatal("still buffered")
	}
	child.exit(0)

	waitFor(t, "the flush", func() bool { return f.lines.contains("bye ***") })
}

func TestStdoutAndStderrDoNotSpliceTogether(t *testing.T) {
	f, _ := startScrubbing(t, "x")
	child := f.spawner.child(0)

	io.WriteString(child.stdout, "out-")
	io.WriteString(child.stderr, "err-")
	io.WriteString(child.stdout, "line\n")
	io.WriteString(child.stderr, "line\n")

	if !f.lines.contains("out-line") || !f.lines.contains("err-line") {
		t.Fatalf("lines = %v", f.lines.snapshot())
	}
}

func TestBlankLinesAreDropped(t *testing.T) {
	f, _ := startScrubbing(t, "x")

	io.WriteString(f.spawner.child(0).stdout, "a\r\n\r\nb\n")

	if got := f.lines.snapshot(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("lines = %v", got)
	}
}

type relauncherFixture struct {
	r        *relauncher
	starts   atomic.Int64
	startFn  func() error
	logs     *lineLog
	shutdown atomic.Bool
	clock    atomic.Int64
}

func newRelauncherFixture() *relauncherFixture {
	f := &relauncherFixture{logs: &lineLog{}}
	f.r = newRelauncher(relaunchDeps{
		start: func() error {
			f.starts.Add(1)
			if f.startFn != nil {
				return f.startFn()
			}
			return nil
		},
		log:            f.logs.add,
		isShuttingDown: f.shutdown.Load,
		now:            func() time.Duration { return time.Duration(f.clock.Load()) },
	})
	return f
}

// settle gives a crash that shouldn't relaunch the chance to wrongly do so. It can only make a test
// pass too easily, so anything that does expect a relaunch waits for it with crashAndAwait.
func (f *relauncherFixture) settle() {
	time.Sleep(20 * time.Millisecond)
}

func (f *relauncherFixture) crashAndAwait(t *testing.T, wantStarts int64) {
	t.Helper()
	f.r.HandleCrash(ExitInfo{})
	waitFor(t, "the relaunch", func() bool { return f.starts.Load() == wantStarts && !f.r.IsLaunching() })
}

func TestCrashesAreBoundedThenOBSIsLeftDown(t *testing.T) {
	f := newRelauncherFixture()

	f.crashAndAwait(t, 1)
	f.crashAndAwait(t, 2)
	f.r.HandleCrash(ExitInfo{})
	f.settle()

	if f.starts.Load() != 2 {
		t.Fatalf("starts = %d", f.starts.Load())
	}
	if !f.r.HasGivenUp() {
		t.Error("expected given up")
	}
}

func TestABudgetResetLetsOBSRelaunchAgain(t *testing.T) {
	f := newRelauncherFixture()
	f.crashAndAwait(t, 1)
	f.crashAndAwait(t, 2)
	f.r.HandleCrash(ExitInfo{})

	f.r.ResetBudget()
	if f.r.HasGivenUp() {
		t.Fatal("expected cleared")
	}
	f.crashAndAwait(t, 3)
}

func TestTheBudgetRefillsOnceOBSHasRunStably(t *testing.T) {
	f := newRelauncherFixture()
	for i := int64(1); i <= 4; i++ {
		f.crashAndAwait(t, i)
		f.clock.Add(int64(obsStable))
	}
	if f.r.HasGivenUp() {
		t.Fatal("spaced-out crashes aren't a crash loop")
	}

	// A fast loop still runs out the budget.
	f.crashAndAwait(t, 5)
	f.crashAndAwait(t, 6)
	f.r.HandleCrash(ExitInfo{})
	f.settle()
	if f.starts.Load() != 6 {
		t.Fatalf("starts = %d", f.starts.Load())
	}
}

func TestLaunchIsSerialized(t *testing.T) {
	f := newRelauncherFixture()
	release := make(chan struct{})
	f.startFn = func() error {
		<-release
		return nil
	}

	first := make(chan struct{})
	go func() {
		f.r.Launch()
		close(first)
	}()
	waitFor(t, "the first launch", f.r.IsLaunching)
	f.r.Launch()
	close(release)
	<-first

	if f.starts.Load() != 1 {
		t.Fatalf("starts = %d", f.starts.Load())
	}
	if f.r.IsLaunching() {
		t.Error("expected not launching")
	}
}

func TestACrashOnceShuttingDownDoesNothing(t *testing.T) {
	f := newRelauncherFixture()
	f.shutdown.Store(true)

	f.r.HandleCrash(ExitInfo{})
	f.settle()

	if f.starts.Load() != 0 {
		t.Fatalf("starts = %d", f.starts.Load())
	}
}

// The child of the launch still in flight crashed. Without queueing, the budget is spent and nothing
// retries, leaving OBS down for the session.
func TestAChildCrashingDuringItsOwnLaunchIsRelaunched(t *testing.T) {
	f := newRelauncherFixture()
	var calls atomic.Int64
	f.startFn = func() error {
		if calls.Add(1) == 1 {
			f.r.HandleCrash(ExitInfo{Code: 1})
			return errors.New("superseded")
		}
		return nil
	}

	f.r.Launch()

	if f.starts.Load() != 2 {
		t.Fatalf("starts = %d", f.starts.Load())
	}
}

func TestAFailedStartDoesNotDropAQueuedRelaunch(t *testing.T) {
	f := newRelauncherFixture()
	var calls atomic.Int64
	f.startFn = func() error {
		calls.Add(1)
		if calls.Load() == 1 {
			f.r.HandleCrash(ExitInfo{})
		}
		return errors.New("failed")
	}

	f.r.Launch()

	if f.starts.Load() != 2 {
		t.Fatalf("starts = %d", f.starts.Load())
	}
}

type onDemandFixture struct {
	d         *demandController
	reading   demandReading
	running   bool
	launching bool
	connected bool
	canLaunch bool
	shutting  bool
	refuse    bool
	restarts  int
	launches  int
	stops     int
	resets    int
	logs      int
	clock     time.Duration
	failSpawn bool
	onReset   func()
	onRead    func()
}

func newOnDemandFixture() *onDemandFixture {
	f := &onDemandFixture{canLaunch: true, connected: true, clock: time.Second}
	f.d = newDemandController(demandDeps{
		readStatus: func() demandReading {
			if f.onRead != nil {
				f.onRead()
			}
			return f.reading
		},
		isRunning:   func() bool { return f.running },
		isLaunching: func() bool { return f.launching },
		isConnected: func() bool { return f.connected },
		canLaunch:   func() bool { return f.canLaunch },
		launch: func() {
			f.launches++
			if !f.failSpawn {
				f.running = true
			}
		},
		stop: func() {
			f.stops++
			f.running = false
		},
		restart: func(string) bool {
			f.restarts++
			return !f.refuse
		},
		resetBudget: func() {
			f.resets++
			if f.onReset != nil {
				f.onReset()
			}
		},
		isShuttingDown: func() bool { return f.shutting },
		log:            func(string) { f.logs++ },
		now:            func() time.Duration { return f.clock },
	})
	return f
}

var (
	wanted = demandReading{wanted: true}
	idle   = demandReading{}
)

func TestDoesNotLaunchOBSWhileNothingNeedsIt(t *testing.T) {
	f := newOnDemandFixture()
	f.reading = idle

	f.d.Tick()

	if f.launches != 0 {
		t.Fatalf("launches = %d", f.launches)
	}
}

func TestLaunchesOBSOnceWantedAndOnlyOnceWhileItRuns(t *testing.T) {
	f := newOnDemandFixture()
	f.reading = wanted

	f.d.Tick()
	f.d.Tick()

	if f.launches != 1 {
		t.Fatalf("launches = %d", f.launches)
	}
}

func TestDoesNotDoubleLaunchWhileALaunchIsInFlight(t *testing.T) {
	f := newOnDemandFixture()
	f.launching = true
	f.reading = wanted

	f.d.Tick()

	if f.launches != 0 {
		t.Fatalf("launches = %d", f.launches)
	}
}

func TestStopsOBSOnlyAfterItHasGoneUnwantedForTheIdleWindow(t *testing.T) {
	f := newOnDemandFixture()
	f.reading = wanted
	f.d.Tick()

	f.reading = idle
	f.clock += obsIdleStop - time.Millisecond
	f.d.Tick()
	if f.stops != 0 {
		t.Fatalf("stops = %d", f.stops)
	}

	f.clock += time.Millisecond
	f.d.Tick()
	if f.stops != 1 || f.resets == 0 {
		t.Fatalf("stops = %d, resets = %d", f.stops, f.resets)
	}
}

func TestNeverStopsOBSUnderABusyRecorderEvenIfUnwanted(t *testing.T) {
	f := newOnDemandFixture()
	f.running = true
	f.reading = demandReading{busy: true}
	f.clock += obsIdleStop * 3

	f.d.Tick()

	if f.stops != 0 {
		t.Fatalf("stops = %d", f.stops)
	}
}

func TestARenewedNeedInsideTheIdleWindowKeepsOBSUp(t *testing.T) {
	f := newOnDemandFixture()
	f.reading = wanted
	f.d.Tick()

	f.reading = idle
	f.clock += obsIdleStop - 10*time.Millisecond
	f.d.Tick()
	f.reading = wanted
	f.d.Tick()
	f.reading = idle
	f.clock += obsIdleStop - 10*time.Millisecond
	f.d.Tick()

	if f.stops != 0 {
		t.Fatalf("stops = %d", f.stops)
	}
}

// A crashed OBS once left its process behind for eight hours, and since only an exit relaunches OBS,
// every match in them went unrecorded.
func TestReplacesARunningOBSThatCannotBeReached(t *testing.T) {
	f := newOnDemandFixture()
	f.reading = wanted
	f.running = true
	f.connected = false

	f.d.Tick()
	f.clock += obsUnreachable - time.Second
	f.d.Tick()
	if f.restarts != 0 {
		t.Fatal("a blip must not restart OBS")
	}

	f.clock += time.Second
	f.d.Tick()
	if f.restarts != 1 {
		t.Fatalf("restarts = %d, want 1", f.restarts)
	}
	f.clock += obsDemandPoll
	f.d.Tick()
	if f.restarts != 1 {
		t.Fatalf("restarts = %d, want a fresh wait after one", f.restarts)
	}
}

func TestARefusedRestartOfAnUnreachableOBSIsAskedForAgain(t *testing.T) {
	f := newOnDemandFixture()
	f.reading = wanted
	f.running = true
	f.connected = false
	f.refuse = true

	f.d.Tick()
	f.clock += obsUnreachable
	f.d.Tick()
	f.clock += obsDemandPoll
	f.d.Tick()

	if f.restarts != 2 {
		t.Fatalf("restarts = %d, want 2", f.restarts)
	}
}

// Connecting, launching and not being wanted each start the wait over.
func TestTheUnreachableWaitStartsOver(t *testing.T) {
	for name, interrupt := range map[string]func(f *onDemandFixture, on bool){
		"connected": func(f *onDemandFixture, on bool) { f.connected = on },
		"launching": func(f *onDemandFixture, on bool) { f.launching = on },
		"unwanted":  func(f *onDemandFixture, on bool) { f.reading = demandReading{wanted: !on} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newOnDemandFixture()
			f.reading = wanted
			f.running = true
			f.connected = false
			f.d.Tick()

			f.clock += obsUnreachable - time.Second
			interrupt(f, true)
			f.d.Tick()
			interrupt(f, false)
			f.clock += time.Second
			f.d.Tick()

			if f.restarts != 0 {
				t.Fatalf("restarts = %d", f.restarts)
			}
		})
	}
}

// The whole chain: the process is ended, its exit is seen as a crash, and OBS comes back.
func TestTheManagerBringsBackAnOBSThatStoppedAnswering(t *testing.T) {
	f := newManagerFixture(t)
	var clock atomic.Int64
	f.manager.demand.deps.now = func() time.Duration { return time.Duration(clock.Load()) }
	f.manager.demand.deps.restart = func(string) bool {
		f.spawner.child(0).exit(1)
		return true
	}
	f.game.Store(true)
	f.manager.demand.Tick()
	waitFor(t, "the launch", func() bool { return f.spawner.count() == 1 })
	waitFor(t, "the launch to finish", func() bool { return !f.manager.relauncher.IsLaunching() })

	f.health.SetConnected(false)
	f.manager.demand.Tick()
	clock.Add(int64(obsUnreachable))
	f.manager.demand.Tick()

	waitFor(t, "the relaunch", func() bool { return f.spawner.count() == 2 })
	f.health.SetConnected(true)
}

func TestDoesNotStopAnOBSThatIsStillLaunching(t *testing.T) {
	f := newOnDemandFixture()
	f.running = true
	f.launching = true
	f.reading = idle
	f.clock += obsIdleStop

	f.d.Tick()

	if f.stops != 0 {
		t.Fatalf("stops = %d", f.stops)
	}
}

func TestRespectsASpentCrashBudgetThenRetriesOnceANewNeedStarts(t *testing.T) {
	f := newOnDemandFixture()
	f.canLaunch = false
	f.reading = wanted
	f.d.Tick()
	f.d.Tick()
	if f.launches != 0 {
		t.Fatalf("launches = %d", f.launches)
	}
	if f.logs != 1 {
		t.Fatalf("logs = %d, want the notice once", f.logs)
	}

	f.reading = idle
	f.clock += obsIdleStop
	f.onReset = func() { f.canLaunch = true }
	f.d.Tick()

	f.reading = wanted
	f.d.Tick()
	if f.launches != 1 {
		t.Fatalf("launches = %d", f.launches)
	}
}

func TestSpacesOutRetriesOfALaunchThatFailedOutright(t *testing.T) {
	f := newOnDemandFixture()
	f.failSpawn = true
	f.reading = wanted

	f.d.Tick()
	f.clock += obsLaunchRetry - time.Millisecond
	f.d.Tick()
	if f.launches != 1 {
		t.Fatalf("launches = %d", f.launches)
	}

	f.clock += time.Millisecond
	f.d.Tick()
	if f.launches != 2 {
		t.Fatalf("launches = %d", f.launches)
	}
}

func TestDoesNothingOnceShutdownHasBegun(t *testing.T) {
	f := newOnDemandFixture()
	f.shutting = true
	f.reading = wanted

	f.d.Tick()

	if f.launches != 0 {
		t.Fatalf("launches = %d", f.launches)
	}
}

func TestDropsATickThatOverlapsASlowOne(t *testing.T) {
	f := newOnDemandFixture()
	f.reading = wanted
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	f.onRead = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	first := make(chan struct{})
	go func() {
		f.d.Tick()
		close(first)
	}()
	<-entered
	f.d.Tick()
	close(release)
	<-first

	if f.launches != 1 {
		t.Fatalf("launches = %d", f.launches)
	}
}

func TestHealSpacingOutlastsTheStableWindow(t *testing.T) {
	if healerMinInterval < obsStable+30*time.Second {
		t.Fatalf("a heal every %v lands inside the %v stability window and would read as a crash loop", healerMinInterval, obsStable)
	}
}

type managerFixture struct {
	manager *Manager
	spawner *fakeSpawner
	health  *Health
	machine *fakeMachine
	game    atomic.Bool
	nanos   atomic.Int64
}

func newManagerFixture(t *testing.T) *managerFixture {
	t.Helper()
	layout := NewLayout(filepath.Join(t.TempDir(), "obs"))
	writeExe(t, layout)
	f := &managerFixture{spawner: &fakeSpawner{}, health: &Health{}, machine: &fakeMachine{}}
	f.health.SetConnected(true)
	f.nanos.Store(1_000_000_000_000)
	clk := clock.New(f.nanos.Load, func() int64 { return 1 })
	demand := newDemand(gsi.NewHeartbeat(clk), f.health, f.machine, f.game.Load, clk, quietLog())
	f.manager = NewManager(ManagerOptions{
		Layout:   layout,
		Password: func() string { return "secret" },
		Port:     func() int { return 4466 },
		Job:      &fakeJob{},
		Demand:   demand,
		Health:   f.health,
		Machine:  f.machine,
		spawn:    f.spawner.spawn,
	})
	return f
}

func TestTheManagerLaunchesOBSWithItsCredentialsOnceDotaIsUp(t *testing.T) {
	f := newManagerFixture(t)

	f.manager.demand.Tick()
	if f.spawner.count() != 0 {
		t.Fatal("nothing needs OBS yet")
	}

	f.game.Store(true)
	f.nanos.Add(int64(processScanCache))
	f.manager.demand.Tick()
	waitFor(t, "the launch", func() bool { return f.spawner.count() == 1 })

	f.spawner.mu.Lock()
	args := f.spawner.args[0]
	f.spawner.mu.Unlock()
	if !slices.Contains(args, "secret") || !slices.Contains(args, "4466") || !slices.Contains(args, CollectionName) || !slices.Contains(args, SceneName) {
		t.Fatalf("args = %v", args)
	}
	waitFor(t, "the launch to finish", func() bool { return !f.manager.relauncher.IsLaunching() })
	if !f.manager.isRunning() {
		t.Fatal("expected running")
	}
}

func TestTheManagerRelaunchesACrashedOBS(t *testing.T) {
	f := newManagerFixture(t)
	f.game.Store(true)
	f.manager.demand.Tick()
	waitFor(t, "the launch", func() bool { return f.spawner.count() == 1 })
	waitFor(t, "the launch to finish", func() bool { return !f.manager.relauncher.IsLaunching() })

	f.spawner.child(0).exit(1)

	waitFor(t, "the relaunch", func() bool { return f.spawner.count() == 2 })
}

// The output died with the process. A flag left set kept OBS wanted and busy for good, so once the
// relaunches had spent the budget nothing ever refilled it and OBS stayed down until the app restarted.
func TestAnOBSThatExitsMidRecordingNoLongerCountsAsRecording(t *testing.T) {
	f := newManagerFixture(t)
	f.game.Store(true)
	f.manager.demand.Tick()
	waitFor(t, "the launch", func() bool { return f.spawner.count() == 1 })
	waitFor(t, "the launch to finish", func() bool { return !f.manager.relauncher.IsLaunching() })
	f.health.SetRecording(true)

	f.spawner.child(0).exit(1)

	waitFor(t, "the flag to clear", func() bool { return !f.health.IsRecording() })
	f.game.Store(false)
	f.nanos.Add(int64(processScanCache))
	if reading := f.manager.readStatus(); reading.wanted || reading.busy {
		t.Fatalf("reading = %+v, want OBS free to go idle once Dota is gone", reading)
	}
}

func TestShutdownStopsOBSAndKeepsItStopped(t *testing.T) {
	f := newManagerFixture(t)
	f.game.Store(true)
	f.manager.demand.Tick()
	waitFor(t, "the launch", func() bool { return f.spawner.count() == 1 })
	waitFor(t, "the launch to finish", func() bool { return !f.manager.relauncher.IsLaunching() })

	f.manager.Shutdown()

	if f.spawner.child(0).kills.Load() != 1 {
		t.Fatalf("kills = %d", f.spawner.child(0).kills.Load())
	}
	f.manager.demand.Tick()
	time.Sleep(20 * time.Millisecond)
	if f.spawner.count() != 1 {
		t.Fatalf("spawns = %d", f.spawner.count())
	}
}

// Stop can't get between the spawn and recording the child, so a stop that arrives during the spawn
// still finds the process to end.
func TestAStopLandingDuringTheSpawnStillEndsThatOBS(t *testing.T) {
	f := newSupervisorFixture(t)
	f.connected.Store(false)
	var s *Supervisor
	spawn := f.opts.spawn
	f.opts.spawn = func(path string, args []string, dir string, stdout, stderr io.Writer) (process, error) {
		go s.Stop()
		time.Sleep(20 * time.Millisecond)
		return spawn(path, args, dir, stdout, stderr)
	}
	s = NewSupervisor(f.opts)

	if err := s.Start(); err == nil {
		t.Fatal("expected Start to report the stop")
	}

	waitFor(t, "the kill", func() bool { return f.spawner.child(0).kills.Load() == 1 })
	if f.exits.Load() != 0 {
		t.Fatalf("exits = %d, a requested stop is not a crash", f.exits.Load())
	}
}

func TestAFailedLaunchWithNothingQueuedIsLoggedAndEnds(t *testing.T) {
	f := newRelauncherFixture()
	f.startFn = func() error { return errors.New("boom") }

	f.r.Launch()

	if f.starts.Load() != 1 || f.r.IsLaunching() {
		t.Fatalf("starts = %d, launching = %v", f.starts.Load(), f.r.IsLaunching())
	}
	if !f.logs.contains("OBS launch failed: boom") {
		t.Fatalf("logs = %v", f.logs.snapshot())
	}
}

func TestCrashesDuringLaunchStillRunOutTheBudget(t *testing.T) {
	f := newRelauncherFixture()
	f.startFn = func() error {
		f.r.HandleCrash(ExitInfo{Code: 1})
		return errors.New("superseded")
	}

	f.r.Launch()

	if f.starts.Load() != 3 {
		t.Fatalf("starts = %d", f.starts.Load())
	}
	if !f.r.HasGivenUp() {
		t.Fatal("expected given up")
	}
}

// A crash can be noted just as the launch it belongs to is finishing. Whichever side of the finish it
// lands on, it must get its relaunch: queued for the launch still in flight, or a launch of its own.
func TestACrashNotedAsItsLaunchFinishesIsAlwaysRelaunched(t *testing.T) {
	for round := range 500 {
		f := newRelauncherFixture()
		var calls atomic.Int64
		f.startFn = func() error {
			if calls.Add(1) == 1 {
				go f.r.HandleCrash(ExitInfo{Code: 1})
			}
			return nil
		}

		f.r.Launch()

		deadline := time.Now().Add(2 * time.Second)
		for f.starts.Load() < 2 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if got := f.starts.Load(); got != 2 {
			t.Fatalf("round %d: starts = %d, the crash's relaunch was lost", round, got)
		}
		waitFor(t, "the relaunch to finish", func() bool { return !f.r.IsLaunching() })
	}
}
