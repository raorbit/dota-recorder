package obs

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/fsm"
)

const (
	// obsStable is how long an OBS must run after a relaunch before its budget starts over. Without
	// this, two restarts in a days-long tray session would leave OBS down for good. The heal spacing
	// has to stay longer, or each heal reads as a crash loop.
	obsStable = 2 * time.Minute

	maxOBSRestarts = 2

	// obsIdleStop is how long OBS must go unwanted before it's stopped: long enough that a quick Dota
	// restart or re-queue doesn't bounce it, since a cold start costs several seconds.
	obsIdleStop = 90 * time.Second

	// obsLaunchRetry spaces out launches that fail outright, which aren't crashes and wouldn't otherwise
	// be budgeted: the 3-second poll would retry them forever.
	obsLaunchRetry = 30 * time.Second

	obsDemandPoll = 3 * time.Second

	// obsUnreachable is how long a running OBS that is wanted may stay disconnected before it's ended and
	// launched again. A launch has its own wait and doesn't count, and the scheduler retries the
	// connection every 5 seconds, so this is many failed tries rather than a blip.
	obsUnreachable = time.Minute
)

// relaunchDeps is what the relauncher needs.
type relaunchDeps struct {
	start          func() error
	log            func(string)
	isShuttingDown func() bool
	now            func() time.Duration
}

// relauncher owns the crash budget. It keeps at most one launch in flight, so two near-simultaneous
// triggers can't each spawn an obs64.exe and orphan the first.
type relauncher struct {
	deps relaunchDeps

	mu            sync.Mutex
	attempts      int
	launching     bool
	relaunchQueue bool
	gaveUp        bool
	lastRelaunch  *time.Duration
}

func newRelauncher(deps relaunchDeps) *relauncher {
	return &relauncher{deps: deps}
}

// Launch runs a launch, and any relaunch queued by a crash of that launch's own child.
func (r *relauncher) Launch() {
	r.mu.Lock()
	if r.launching {
		r.mu.Unlock()
		r.deps.log("OBS launch already in progress, skipping the duplicate request")
		return
	}
	r.launching = true
	r.relaunchQueue = false
	r.mu.Unlock()

	finished := false
	defer func() {
		if finished {
			return
		}
		// A start that panicked mustn't end the app, nor leave every later launch skipped as a
		// duplicate. The demand tick launches again once its retry spacing allows.
		failure := recover()
		r.mu.Lock()
		r.launching = false
		r.relaunchQueue = false
		r.mu.Unlock()
		if failure != nil {
			r.deps.log(fmt.Sprintf("OBS launch panicked, carrying on: %v\n%s", failure, debug.Stack()))
		}
	}()

	for {
		if err := r.deps.start(); err != nil {
			r.deps.log("OBS launch failed: " + err.Error())
		}

		r.mu.Lock()
		if !r.relaunchQueue {
			// Ended in the same hold as the check, so a crash noted from here on sees no launch in
			// flight and relaunches by itself, rather than queueing for a launch that has already left.
			r.launching = false
			r.mu.Unlock()
			finished = true
			return
		}
		r.relaunchQueue = false
		r.mu.Unlock()
	}
}

// IsLaunching reports a launch in flight.
func (r *relauncher) IsLaunching() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.launching
}

// HasGivenUp reports that OBS crash-looped through its budget and was left down.
func (r *relauncher) HasGivenUp() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gaveUp
}

// ResetBudget starts the budget over: a new period of need isn't more of an old crash loop.
func (r *relauncher) ResetBudget() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts = 0
	r.gaveUp = false
	r.lastRelaunch = nil
}

// HandleCrash reacts to OBS exiting without a stop request.
func (r *relauncher) HandleCrash(info ExitInfo) {
	if r.deps.isShuttingDown() {
		return
	}
	r.deps.log(fmt.Sprintf("OBS crash detected (code=%d)", info.Code))

	attempt, queued, ok := r.spendAttempt()
	if !ok {
		r.deps.log("OBS exceeded its restart attempts, leaving it down")
		return
	}
	r.deps.log(fmt.Sprintf("OBS relaunching (attempt %d/%d)", attempt, maxOBSRestarts))
	if !queued {
		go r.Launch()
	}
}

// spendAttempt takes one relaunch from the budget. queued means the launch still in flight will run
// it, and ok false means the budget is spent. The lock is deferred, so a panic here can't leave it
// held against every later launch.
func (r *relauncher) spendAttempt() (attempt int, queued, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.deps.now()
	if r.lastRelaunch == nil || now-*r.lastRelaunch >= obsStable {
		r.attempts = 0 // it ran fine since the last relaunch: not a crash loop
	}
	if r.attempts >= maxOBSRestarts {
		r.gaveUp = true
		return 0, false, false
	}
	r.attempts++
	r.lastRelaunch = &now
	if r.launching {
		// The child that crashed belongs to the launch still in flight, which is about to fail.
		// Queue this, or the budget is spent and nothing retries.
		r.relaunchQueue = true
		return r.attempts, true, true
	}
	return r.attempts, false, true
}

// demandReading is one poll of whether OBS is needed.
type demandReading struct {
	wanted bool
	// busy means a match is arming, recording or stopping, or OBS has an output: never stop it then.
	busy bool
}

// demandDeps is what the on-demand policy needs.
type demandDeps struct {
	readStatus     func() demandReading
	isRunning      func() bool
	isLaunching    func() bool
	isConnected    func() bool
	canLaunch      func() bool
	launch         func()
	stop           func()
	restart        func(reason string) bool
	resetBudget    func()
	isShuttingDown func() bool
	log            func(string)
	now            func() time.Duration
}

// demandController launches OBS while it's wanted and stops it once it has gone unwanted for a while.
type demandController struct {
	deps         demandDeps
	lastNeededAt time.Duration
	lastLaunchAt *time.Duration
	ticking      atomic.Bool
	loggedGaveUp bool
	// unreachableSince is when a running, wanted OBS was first seen disconnected, nil while it isn't.
	unreachableSince *time.Duration
}

func newDemandController(deps demandDeps) *demandController {
	return &demandController{deps: deps, lastNeededAt: deps.now()}
}

// Tick runs one poll. Overlapping calls are dropped, so a slow stop can't be re-entered.
func (d *demandController) Tick() {
	if !d.ticking.CompareAndSwap(false, true) {
		return
	}
	defer d.ticking.Store(false)
	if d.deps.isShuttingDown() {
		return
	}

	reading := d.deps.readStatus()
	if d.deps.isShuttingDown() {
		return
	}
	now := d.deps.now()
	if reading.wanted || reading.busy {
		d.lastNeededAt = now
		d.ensureRunning(now)
		return
	}
	d.unreachableSince = nil // nobody connects to an OBS that isn't wanted
	if now-d.lastNeededAt < obsIdleStop {
		return
	}
	// The need is over: the next one gets a fresh crash budget and a fresh "gave up" notice.
	d.deps.resetBudget()
	d.loggedGaveUp = false
	if d.deps.isRunning() && !d.deps.isLaunching() {
		d.deps.log(fmt.Sprintf("OBS not needed for %v, stopping it", obsIdleStop))
		d.deps.stop()
	}
}

func (d *demandController) ensureRunning(now time.Duration) {
	if d.deps.isLaunching() {
		d.unreachableSince = nil
		return
	}
	if d.deps.isRunning() {
		d.replaceUnreachable(now)
		return
	}
	d.unreachableSince = nil
	if !d.deps.canLaunch() {
		if !d.loggedGaveUp {
			d.loggedGaveUp = true
			d.deps.log("OBS is needed but its relaunch budget is spent, leaving it down")
		}
		return
	}
	if d.lastLaunchAt != nil && now-*d.lastLaunchAt < obsLaunchRetry {
		return
	}
	d.lastLaunchAt = &now
	d.deps.log("OBS is needed, launching it")
	d.deps.launch()
}

// replaceUnreachable ends a running OBS the app can't connect to. Only an exit relaunches OBS, and one
// that crashed can leave a process behind that answers nothing and never ends, which would keep every
// later match from recording. The exit is then handled like any crash. A refused restart is asked for
// again on the next poll: the healer is what spaces them out.
func (d *demandController) replaceUnreachable(now time.Duration) {
	if d.deps.isConnected() {
		d.unreachableSince = nil
		return
	}
	if d.unreachableSince == nil {
		d.unreachableSince = &now
		return
	}
	if now-*d.unreachableSince >= obsUnreachable && d.deps.restart("it is running but can't be reached") {
		d.unreachableSince = nil
	}
}

// ManagerOptions wires a Manager.
type ManagerOptions struct {
	Layout   Layout
	Password func() string
	Port     func() int
	Job      jobAssigner
	Demand   *Demand
	Health   *Health
	Machine  fsmView
	Log      func(string)
	// OnUnexpectedExit runs when OBS exits without a stop request, before it's relaunched. Optional.
	OnUnexpectedExit func()
	// Restart ends an OBS that runs but can't be reached, and reports whether it did. Optional.
	Restart func(reason string) bool

	spawn spawnFunc
	now   func() time.Duration
}

// Manager keeps one OBS running while it's needed.
type Manager struct {
	opts       ManagerOptions
	relauncher *relauncher
	demand     *demandController
	shutdown   atomic.Bool

	mu      sync.Mutex
	current *Supervisor
}

// NewManager returns a Manager with no OBS running.
func NewManager(opts ManagerOptions) *Manager {
	if opts.Log == nil {
		opts.Log = func(string) {}
	}
	if opts.Restart == nil {
		opts.Restart = func(string) bool { return false }
	}
	if opts.now == nil {
		start := time.Now()
		opts.now = func() time.Duration { return time.Since(start) }
	}
	m := &Manager{opts: opts}
	m.relauncher = newRelauncher(relaunchDeps{
		start:          m.startSupervisor,
		log:            opts.Log,
		isShuttingDown: m.shutdown.Load,
		now:            opts.now,
	})
	m.demand = newDemandController(demandDeps{
		readStatus:     m.readStatus,
		isRunning:      m.isRunning,
		isLaunching:    m.relauncher.IsLaunching,
		isConnected:    opts.Health.IsConnected,
		canLaunch:      func() bool { return !m.relauncher.HasGivenUp() },
		launch:         func() { go m.relauncher.Launch() },
		stop:           m.stopSupervisor,
		restart:        opts.Restart,
		resetBudget:    m.relauncher.ResetBudget,
		isShuttingDown: m.shutdown.Load,
		log:            opts.Log,
		now:            opts.now,
	})
	return m
}

func (m *Manager) readStatus() demandReading {
	return demandReading{
		wanted: m.opts.Demand.IsWanted(),
		busy:   m.opts.Health.IsRecording() || m.opts.Machine.State() != fsm.StateIdle,
	}
}

func (m *Manager) isRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current != nil && m.current.IsRunning()
}

func (m *Manager) startSupervisor() error {
	if m.shutdown.Load() {
		return nil
	}
	supervisor := NewSupervisor(SupervisorOptions{
		Layout:           m.opts.Layout,
		Port:             m.opts.Port(),
		Password:         m.opts.Password(),
		Collection:       CollectionName,
		Profile:          ProfileName,
		Scene:            SceneName,
		Connected:        m.opts.Health.IsConnected,
		Job:              m.opts.Job,
		Log:              m.opts.Log,
		OnUnexpectedExit: m.onUnexpectedExit,
		spawn:            m.opts.spawn,
	})
	m.mu.Lock()
	m.current = supervisor
	m.mu.Unlock()
	if err := supervisor.Start(); err != nil {
		return err
	}
	m.opts.Log("OBS connected")
	return nil
}

// onUnexpectedExit handles OBS exiting on its own: a crash, or the healer ending it. Its record output
// died with the process, so the recording flag is cleared here. A lost socket alone leaves the flag,
// because OBS keeps recording through a blip, but after an exit a stale flag would keep OBS wanted and
// busy for good: a spent relaunch budget would never refill and OBS would stay down. The state machine
// still learns of the crash, from the output it finds inactive on the next connection. The exit is
// passed on before the relaunch, so a start still waiting on this OBS learns at once that it's gone,
// and the state machine can switch the encoder while the relaunch is only beginning to come up.
func (m *Manager) onUnexpectedExit(info ExitInfo) {
	m.opts.Health.SetRecording(false)
	if m.opts.OnUnexpectedExit != nil {
		m.opts.OnUnexpectedExit()
	}
	m.relauncher.HandleCrash(info)
}

func (m *Manager) stopSupervisor() {
	m.mu.Lock()
	supervisor := m.current
	m.current = nil
	m.mu.Unlock()
	if supervisor != nil {
		supervisor.Stop()
	}
}

// Run polls the demand until ctx is cancelled.
func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(obsDemandPoll)
	defer ticker.Stop()
	m.tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tick()
		}
	}
}

// tick runs one demand poll and carries on past a panic in it. Each poll reads the demand afresh and
// every lock it takes is released on the way out, so skipping one is safe.
func (m *Manager) tick() {
	defer func() {
		if failure := recover(); failure != nil {
			m.opts.Log(fmt.Sprintf("the demand check panicked, carrying on: %v\n%s", failure, debug.Stack()))
		}
	}()
	m.demand.Tick()
}

// Shutdown stops OBS and keeps it stopped.
func (m *Manager) Shutdown() {
	m.shutdown.Store(true)
	m.stopSupervisor()
}
