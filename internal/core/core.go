// Package core assembles the recorder from its parts and owns their lifetime. It has no desktop
// dependency, so the window has nothing to do with whether a match gets recorded.
package core

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/obs"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// shutdownGrace bounds the wait for background loops at quit. A first-run OBS copy can outlast it,
// which is safe: the copy's version stamp is written last, so the next launch redoes a partial one.
const shutdownGrace = 3 * time.Second

// Options configures the recorder.
type Options struct {
	DataDir         string
	DatabasePath    string
	DefaultVideoDir string
	// OBSRoot is the writable portable OBS, OBSSource the read-only copy it's made from.
	OBSRoot    string
	OBSSource  string
	OBSVersion string
	// DryRun ingests GSI, runs the state machine and writes the journal without ever starting OBS.
	DryRun bool
	Logger *slog.Logger
}

// Core is the running recorder.
type Core struct {
	log      *slog.Logger
	db       *store.Store
	receiver *gsi.Receiver
	machine  *fsm.Machine
	live     *liveOBS // nil in a dry run

	cancel context.CancelFunc
	loops  sync.WaitGroup

	// maintenance serializes everything that moves or adopts recordings.
	maintenance sync.Mutex
}

// Start brings up everything except the listeners, so the caller opens the GSI port only once a frame
// can be handled. Unfinished recordings from a previous run are settled by the time it returns.
func Start(opts Options) (*Core, error) {
	logger := opts.Logger
	clk := clock.System()
	ctx, cancel := context.WithCancel(context.Background())

	config, err := settings.Load(opts.DataDir, opts.DefaultVideoDir, logger)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("load the settings: %w", err)
	}
	// OBS refuses a recording whose folder doesn't exist.
	if err := os.MkdirAll(config.Get().VideoDir, 0o755); err != nil {
		logger.Warn("core: could not create the video folder", "dir", config.Get().VideoDir, "err", err)
	}
	db, err := store.OpenMigrated(ctx, opts.DatabasePath, logger)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open the database: %w", err)
	}

	c := &Core{log: logger, db: db, cancel: cancel}

	recovery := fsm.NewRecovery(fsm.RecoveryOptions{
		Store:    db,
		Settings: config,
		Lock:     &c.maintenance,
		Now:      clk.WallMillis,
		Logger:   logger,
	})
	recovery.RecoverJournal(ctx)
	c.loops.Go(func() { recovery.ReconcileFolders(ctx) })

	heartbeat := gsi.NewHeartbeat(clk)
	machineOptions := fsm.Options{Store: db, Settings: config, Clock: clk, Logger: logger}
	if opts.DryRun {
		logger.Info("core: dry run, observing matches without OBS")
		dryRun := obs.NewDryRun(clk, logger)
		machineOptions.Recorder, machineOptions.Thumbs = dryRun, dryRun
		c.machine = fsm.New(machineOptions)
	} else {
		c.live = newLiveOBS(opts, config, clk, logger)
		machineOptions.Recorder, machineOptions.Thumbs, machineOptions.Restarter = c.live.controller, c.live.thumbnails, c.live.healer
		c.machine = fsm.New(machineOptions)
		c.live.attach(c.machine, heartbeat)
		c.loops.Go(func() { c.live.run(ctx) })
	}

	c.receiver = gsi.New(gsi.Options{
		Settings:  config,
		Heartbeat: heartbeat,
		OnFrame:   c.machine.OnFrame,
		Clock:     clk,
		Logger:    logger,
	})
	watchdog := fsm.NewWatchdog(c.machine, heartbeat, logger)
	c.loops.Go(func() { watchdog.Run(ctx) })
	return c, nil
}

// GSIHandler serves POST /gsi.
func (c *Core) GSIHandler() http.Handler {
	return c.receiver.Handler()
}

// Shutdown stops OBS, then everything else. A recording still running is left to the journal, and the
// next launch finalizes it. Stop the GSI listener first, so no frame arrives at a closing database.
func (c *Core) Shutdown() {
	c.cancel()
	if !waitFor(&c.loops, shutdownGrace) {
		c.log.Warn("core: background work was still running at shutdown")
	}
	if c.live != nil {
		c.live.shutdown()
	}
	if err := c.db.Close(); err != nil {
		c.log.Warn("core: closing the database", "err", err)
	}
}

func waitFor(group *sync.WaitGroup, limit time.Duration) bool {
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// liveOBS is everything that exists only when the app really records.
type liveOBS struct {
	log        *slog.Logger
	layout     obs.Layout
	config     *settings.Store
	clock      clock.Source
	writer     *obs.ConfigWriter
	job        *procs.Job
	health     *obs.Health
	controller *obs.Controller
	thumbnails *obs.Thumbnails
	healer     *obs.Healer
	guard      *obs.BlackFrameGuard
	scheduler  *obs.Scheduler
	manager    *obs.Manager
}

func newLiveOBS(opts Options, config *settings.Store, clk clock.Source, logger *slog.Logger) *liveOBS {
	layout := obs.NewLayout(opts.OBSRoot)
	health := &obs.Health{}
	events := obs.NewEvents(health, clk, logger)
	controller := obs.NewController(obs.ControllerOptions{
		Settings: config,
		Health:   health,
		Events:   events,
		Scene:    obs.NewSceneConfigurer(config, logger),
		Clock:    clk,
		Logger:   logger,
	})
	guard := obs.NewBlackFrameGuard(controller, health, nil, logger)
	events.OnStarted(guard.ArmCheck)

	job, err := procs.NewJob()
	if err != nil {
		// Only the hard-crash reaping is lost: an orderly quit still ends OBS.
		logger.Warn("core: no job object, OBS could outlive a crash of this process", "err", err)
		job = nil
	}
	return &liveOBS{
		log:    logger,
		layout: layout,
		config: config,
		clock:  clk,
		writer: obs.NewConfigWriter(obs.ConfigWriterOptions{
			Layout:    layout,
			Settings:  config,
			Encoders:  obs.NewEncoderProbe(logger),
			SourceDir: opts.OBSSource,
			Version:   opts.OBSVersion,
			Logger:    logger,
		}),
		job:        job,
		health:     health,
		controller: controller,
		thumbnails: obs.NewThumbnails(controller, config, logger),
		healer:     obs.NewHealer(layout, clk, logger),
		guard:      guard,
	}
}

// attach finishes the parts that read the machine, which itself needs the controller.
func (l *liveOBS) attach(machine *fsm.Machine, heartbeat *gsi.Heartbeat) {
	demand := obs.NewDemand(heartbeat, l.health, machine, l.clock, l.log)
	l.scheduler = obs.NewScheduler(l.controller, l.health, demand, nil, l.log)
	options := obs.ManagerOptions{
		Layout:        l.layout,
		Password:      func() string { return l.config.Get().OBSPassword },
		Port:          func() int { return l.config.Get().OBSPort },
		Demand:        demand,
		Health:        l.health,
		Machine:       machine,
		Log:           func(line string) { l.log.Info("obs-process: " + line) },
		LaunchBlocked: legacyIsCapturingDota,
	}
	if l.job != nil {
		options.Job = l.job
	}
	l.manager = obs.NewManager(options)
}

// run configures OBS and then keeps it up while it's wanted. OBS reads the websocket password once at
// launch, so nothing launches it until the config is complete. A failure isn't fatal: the app still
// runs, and the next launch tries again.
func (l *liveOBS) run(ctx context.Context) {
	if err := l.writer.Configure(); err != nil {
		l.log.Error("core: could not set up OBS, nothing will record until the next launch", "err", err)
		return
	}
	var loops sync.WaitGroup
	loops.Go(func() { l.scheduler.Run(ctx) })
	loops.Go(func() { l.manager.Run(ctx) })
	loops.Wait()
}

func (l *liveOBS) shutdown() {
	l.guard.Stop()
	// Before the socket closes, so the client sees OBS go away rather than the reverse.
	l.manager.Shutdown()
	l.controller.Close()
	if l.job != nil {
		if err := l.job.Close(); err != nil {
			l.log.Warn("core: closing the job object", "err", err)
		}
	}
}

// legacyIsCapturingDota reports that the installed 0.1.x app and Dota are both running. 0.1.x's Game
// Capture is then hooked into Dota, and a second one would conflict with it and could cost that
// recording its picture. Remove at cut-over.
func legacyIsCapturingDota() bool {
	legacy, err := procs.IsExecutableRunning(appinfo.LegacyExecutable)
	if err != nil || !legacy {
		return false
	}
	game, err := procs.IsExecutableRunning(obs.GameExe)
	return err == nil && game
}
