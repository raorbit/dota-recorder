// Package core assembles the recorder from its parts and owns their lifetime. It has no desktop
// dependency, so the window has nothing to do with whether a match gets recorded.
package core

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/bridge"
	"github.com/raorbit/dota-recorder-go/internal/clip"
	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/enrich"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/obs"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/retention"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/setup"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	// shutdownGrace bounds the wait for background loops at quit. A first-run OBS copy can outlast it,
	// which is safe: the copy's version stamp is written last, so the next launch redoes a partial one.
	shutdownGrace = 3 * time.Second

	// statusEvery is how often an open window hears the status when nothing else is telling it. The
	// OBS scheduler ticks at the same rate and publishes on each tick, so this only runs without one.
	statusEvery = 5 * time.Second
)

// Options configures the recorder.
type Options struct {
	DataDir         string
	DatabasePath    string
	DefaultVideoDir string
	// OBSRoot is the writable portable OBS, OBSSource the read-only copy it's made from.
	OBSRoot    string
	OBSSource  string
	OBSVersion string
	// FFmpegPath is the ffmpeg that cuts clips. Blank leaves it to the PATH.
	FFmpegPath string
	// OpenDotaURL is where match details come from. Blank means the real OpenDota.
	OpenDotaURL string
	// GSIPort is the port the GSI cfg points Dota at.
	GSIPort int
	// SteamRegistry and ProgramFilesX86 are where the GSI setup looks for Steam. Nil and blank skip
	// them, which leaves Dota unfound.
	SteamRegistry   setup.Registry
	ProgramFilesX86 string
	// DryRun ingests GSI, runs the state machine and writes the journal without ever starting OBS.
	DryRun bool
	// BridgeToken is this launch's secret for the window's API, and BridgeOrigins the origins a window
	// can have. Version is what /health reports.
	BridgeToken   string
	BridgeOrigins []string
	Version       string
	Logger        *slog.Logger
}

// Core is the running recorder.
type Core struct {
	log      *slog.Logger
	db       *store.Store
	receiver *gsi.Receiver
	machine  *fsm.Machine
	live     *liveOBS // nil in a dry run
	// sweeper keeps recordings inside the disk budgets. Nil in a dry run.
	sweeper *retention.Sweeper
	// job holds OBS and ffmpeg, so they die with this process however it ends. Nil if Windows
	// refused to make one.
	job    *procs.Job
	hub    *bridge.Hub
	api    *bridge.Server
	status bridge.StatusSources
	// deletes runs the window's deletes under the maintenance lock. They're the core's, not the
	// window's, so a quit gives the ones still pending their chance to run.
	deletes *bridge.DeleteQueue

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

	// First, before anything here writes to the data folder. Not in a dry run: the copy is made
	// once, and one made while someone tries a build out would stand in for the library as the real
	// first start found it.
	if !opts.DryRun {
		keepLibraryAsFound(opts.DataDir, opts.DatabasePath, opts.Version, time.Now(), logger)
	}

	config, err := settings.Load(opts.DataDir, opts.DefaultVideoDir, logger)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("load the settings: %w", err)
	}
	adoptReadOnlyDirs(config, logger)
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
		DataDir:  opts.DataDir,
	})
	recovery.RecoverJournal(ctx)
	c.loops.Go(func() { recovery.ReconcileFolders(ctx) })

	heartbeat := gsi.NewHeartbeat(clk)
	c.hub = bridge.NewHub(logger)
	c.deletes = bridge.NewDeleteQueue(&c.maintenance, c.hub, logger)

	c.job, err = procs.NewJob()
	if err != nil {
		// Only the hard-crash reaping is lost: an orderly quit still ends OBS and ffmpeg.
		logger.Warn("core: no job object, OBS or ffmpeg could outlive a crash of this process", "err", err)
		c.job = nil
	}
	// Assigned only when there is a job, so the clipper sees a nil interface without one.
	var clipJob clip.JobAssigner
	if c.job != nil {
		clipJob = c.job
	}
	clips, err := clip.New(clip.Options{
		Store:       db,
		Settings:    config,
		Publisher:   c.hub,
		Clock:       clk,
		Logger:      logger,
		FFmpeg:      opts.FFmpegPath,
		Job:         clipJob,
		Maintenance: &c.maintenance,
	})
	if err != nil {
		c.Shutdown()
		return nil, fmt.Errorf("build the clip service: %w", err)
	}
	c.loops.Go(func() { clips.Run(ctx) })

	enricher := enrich.New(enrich.Options{
		Store:     db,
		Settings:  config,
		Publisher: c.hub,
		Clock:     clk,
		Logger:    logger,
		BaseURL:   opts.OpenDotaURL,
	})
	c.loops.Go(func() { enricher.Run(ctx) })
	c.loops.Go(func() { enricher.SortFailed(ctx) })

	machineOptions := fsm.Options{
		Store:       db,
		Settings:    config,
		Publisher:   hubEvents{hub: c.hub, onRecorded: enricher.Kick},
		Clock:       clk,
		AutoClipper: clips,
		Logger:      logger,
	}
	// Assigned only when there is an OBS, so the bridge sees a nil interface in a dry run.
	var obsSettings bridge.OBS
	if opts.DryRun {
		logger.Info("core: dry run, observing matches without OBS")
		dryRun := obs.NewDryRun(clk, logger)
		machineOptions.Recorder, machineOptions.Thumbs = dryRun, dryRun
		c.machine = fsm.New(machineOptions)
		c.status = bridge.StatusSources{
			Heartbeat: heartbeat,
			Health:    &obs.Health{},
			Machine:   c.machine,
			Wanted:    func() bool { return false },
		}
		c.loops.Go(func() { publishStatusEvery(ctx, c.hub) })
	} else {
		c.live = newLiveOBS(opts, config, clk, c.hub, c.job, logger)
		machineOptions.Recorder, machineOptions.Thumbs, machineOptions.Restarter = c.live.controller, c.live.thumbnails, c.live.healer
		machineOptions.EncoderFallback = c.live.writer
		c.machine = fsm.New(machineOptions)
		c.live.attach(c.machine, heartbeat)
		c.status = bridge.StatusSources{
			Heartbeat: heartbeat,
			Health:    c.live.health,
			Machine:   c.machine,
			Wanted:    c.live.demand.IsWanted,
			Problem:   c.live.problem,
		}
		obsSettings = c.live
		c.loops.Go(func() { c.live.run(ctx) })

		// Not in a dry run: what a dry run can see may be another app's library, and it must never
		// delete or move a recording on its own.
		lowDisk := &retention.LowDiskState{}
		c.sweeper = retention.NewSweeper(retention.SweeperOptions{
			Store:     db,
			Settings:  config,
			Lock:      &c.maintenance,
			Publisher: c.hub,
			LowDisk:   lowDisk,
			Clock:     clk,
			Logger:    logger,
			// Held from NewRecovery on, so even a first pass that beat ReconcileFolders to the lock
			// leaves the rows the release may take out alone.
			AdoptedRowsHeldBefore: recovery.AdoptedRowsHeldBefore,
		})
		archiver := retention.NewArchiver(retention.ArchiverOptions{Sweeper: c.sweeper, Logger: logger})
		c.loops.Go(func() { c.sweeper.Run(ctx) })
		c.loops.Go(func() { archiver.Run(ctx) })
		c.status.LowDisk = func() *bridge.LowDisk { return lowDiskStatus(lowDisk.Current()) }
	}
	c.status.Deletes = c.deletes.Pending
	c.status.EverReceived = func() bool {
		// The first frame of a player saves the account id in the settings, so that answers for the
		// runs before this one. An id typed in Settings counts too, which only ends the setup hint early.
		return heartbeat.LastAuthorizedFrameAgoMillis() != math.MaxInt64 || config.Get().AccountID != nil
	}
	c.hub.SetStatus(c.status.Snapshot)

	c.receiver = gsi.New(gsi.Options{
		Settings:  config,
		Heartbeat: heartbeat,
		OnFrame:   c.machine.OnFrame,
		Clock:     clk,
		Logger:    logger,
	})
	watchdog := fsm.NewWatchdog(c.machine, heartbeat, logger)
	c.loops.Go(func() { watchdog.Run(ctx) })

	c.api, err = bridge.New(bridge.Options{
		Token:       opts.BridgeToken,
		Version:     opts.Version,
		Origins:     opts.BridgeOrigins,
		Logger:      logger,
		Store:       db,
		Settings:    config,
		Maintenance: &c.maintenance,
		Hub:         c.hub,
		Deletes:     c.deletes,
		Recorder:    c.machine,
		Clips:       clips,
		Enricher:    enricher,
		Setup: setup.New(setup.Options{
			Settings:        config,
			GSIPort:         opts.GSIPort,
			Registry:        opts.SteamRegistry,
			ProgramFilesX86: opts.ProgramFilesX86,
			Logger:          logger,
		}),
		OBS: obsSettings,
	})
	if err != nil {
		c.Shutdown()
		return nil, err
	}
	return c, nil
}

// adoptReadOnlyDirs clears the read-only folders a soak import left in the settings, before recovery,
// retention or the window read them (settings.AdoptReadOnlyDirs has the why). A save that fails
// leaves them read-only for this run, which only keeps files from being deleted or moved, and the
// next start tries again.
func adoptReadOnlyDirs(config *settings.Store, logger *slog.Logger) {
	if len(config.Get().ReadOnlyDirs) == 0 {
		return
	}
	var adopted []string
	err := config.Update(func(s *settings.Settings) { adopted = settings.AdoptReadOnlyDirs(s) })
	if err != nil {
		logger.Warn("core: could not clear the read-only folders; they stay read-only for this run", "err", err)
		return
	}
	logger.Info("core: no folder is read-only any more; the ones a soak import had named are the app's own where its settings name them", "folders", len(adopted))
}

// GSIHandler serves POST /gsi.
func (c *Core) GSIHandler() http.Handler {
	return c.receiver.Handler()
}

// BridgeHandler serves the window's REST and WebSocket API.
func (c *Core) BridgeHandler() http.Handler {
	return c.api
}

// Status reads the recorder's live status, the same one the window is sent.
func (c *Core) Status() bridge.StatusSnapshot {
	return c.status.Snapshot()
}

// Shutdown stops the background loops and waits a moment for them, gives the deletes still queued a
// little time to run while the database is open, then ends OBS, and closes the job object and the database last.
// A recording still running is left to the journal, and the next launch finalizes it. Stop the
// listeners first, so no frame arrives at a closing database.
func (c *Core) Shutdown() {
	c.cancel()
	// A WebSocket outlives its listener, and its window would otherwise wait on a dead recorder.
	c.hub.Close()
	if !waitFor(&c.loops, shutdownGrace) {
		c.log.Warn("core: background work was still running at shutdown")
	}
	// Once the storage passes have let go of the lock, and while the database is still open.
	c.deletes.Close()
	if c.live != nil {
		c.live.shutdown()
	}
	if c.job != nil {
		if err := c.job.Close(); err != nil {
			c.log.Warn("core: closing the job object", "err", err)
		}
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

// lowDiskStatus puts a low-disk observation in the status snapshot's shape, nil while the drive is
// healthy.
func lowDiskStatus(observed *retention.LowDisk) *bridge.LowDisk {
	if observed == nil {
		return nil
	}
	return &bridge.LowDisk{
		FreeBytes:      observed.FreeBytes,
		ThresholdBytes: observed.ThresholdBytes,
		Message:        observed.Message,
		ObservedAtMs:   observed.ObservedAtMs,
	}
}

// hubEvents hands the state machine's events to the Hub, and tells the enricher when a match has
// been saved so its first lookup doesn't wait for the next poll.
type hubEvents struct {
	hub        *bridge.Hub
	onRecorded func()
}

func (e hubEvents) Publish(event string, payload map[string]any) {
	e.hub.Publish(event, payload)
	if event == "match.recorded" && e.onRecorded != nil {
		e.onRecorded()
	}
}

// publishStatusEvery keeps an open window's status card current until ctx ends.
func publishStatusEvery(ctx context.Context, hub *bridge.Hub) {
	ticker := time.NewTicker(statusEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			hub.PublishStatus()
		}
	}
}

// liveOBS is everything that exists only when the app really records.
type liveOBS struct {
	log        *slog.Logger
	hub        *bridge.Hub
	layout     obs.Layout
	config     *settings.Store
	clock      clock.Source
	writer     *obs.ConfigWriter
	job        *procs.Job
	health     *obs.Health
	events     *obs.Events
	controller *obs.Controller
	thumbnails *obs.Thumbnails
	healer     *obs.Healer
	guard      *obs.BlackFrameGuard
	demand     *obs.Demand
	scheduler  *obs.Scheduler
	manager    *obs.Manager
	machine    *fsm.Machine

	// setupFailed is set once Configure has failed, which lasts until the next launch.
	setupFailed atomic.Bool
}

func newLiveOBS(opts Options, config *settings.Store, clk clock.Source, hub *bridge.Hub, job *procs.Job, logger *slog.Logger) *liveOBS {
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
	guard := obs.NewBlackFrameGuard(controller, health, hub, logger)
	events.OnStarted(guard.ArmCheck)

	return &liveOBS{
		log:    logger,
		hub:    hub,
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
		events:     events,
		controller: controller,
		thumbnails: obs.NewThumbnails(controller, config, logger),
		healer:     obs.NewHealer(layout, clk, logger),
		guard:      guard,
	}
}

// attach finishes the parts that read the machine, which itself needs the controller.
func (l *liveOBS) attach(machine *fsm.Machine, heartbeat *gsi.Heartbeat) {
	// The size a recording is stored with is read while OBS is still closing its file. The correction
	// waits for the machine's lock, and the event arrives on the socket's reader, which can't wait.
	l.events.OnStopped(func(path string) { go machine.RecordingFileClosed(path) })
	l.machine = machine
	l.demand = obs.NewDemand(heartbeat, l.health, machine, l.clock, l.log)
	l.scheduler = obs.NewScheduler(l.controller, l.health, l.demand, l.hub, l.log)
	options := obs.ManagerOptions{
		Layout:   l.layout,
		Password: func() string { return l.config.Get().OBSPassword },
		Port:     func() int { return l.config.Get().OBSPort },
		Demand:   l.demand,
		Health:   l.health,
		Machine:  machine,
		Log:      func(line string) { l.log.Info("obs-process: " + line) },
		// A start waiting on an OBS that crashed hears of it at once, and doesn't heal the relaunch.
		OnUnexpectedExit: l.controller.NoteOBSExited,
		Restart:          l.healer.RestartOBS,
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
		l.setupFailed.Store(true)
		// The scheduler would have published the status. The card still has to follow the feed.
		publishStatusEvery(ctx, l.hub)
		return
	}
	var loops sync.WaitGroup
	loops.Go(func() { l.scheduler.Run(ctx) })
	loops.Go(func() { l.manager.Run(ctx) })
	loops.Wait()
}

// problem reports why matches aren't being recorded, nil while nothing is wrong. Every status reads
// it, so it never waits for the machine and never scans the process table on its own.
func (l *liveOBS) problem() *bridge.Problem {
	return recordingProblem(l.machine.Unrecorded(), l.setupFailed.Load(), l.demand.GameIsSilent())
}

func recordingProblem(match *fsm.Unrecorded, setupFailed, gameIsSilent bool) *bridge.Problem {
	if match == nil {
		if gameIsSilent {
			return &bridge.Problem{Reason: bridge.ProblemNoMatchData}
		}
		return nil
	}
	problem := &bridge.Problem{Reason: string(match.Reason)}
	if setupFailed {
		// No OBS is launched without its config, so all the machine sees is that none is there.
		problem.Reason = bridge.ProblemOBSSetupFailed
	}
	if match.MatchID != 0 {
		problem.MatchID = &match.MatchID
	}
	return problem
}

// ReconcileAudioOnDemand applies edited audio sources to a running OBS.
func (l *liveOBS) ReconcileAudioOnDemand() {
	l.controller.ReconcileAudioOnDemand()
}

// ApplyProfile rewrites the recording profile for the next OBS launch.
func (l *liveOBS) ApplyProfile() error {
	return l.writer.ApplyProfile()
}

// ScenePreview returns a frame of the scene for the settings page. OBS runs on demand, so asking
// counts as wanting it: opening the preview starts OBS and polling keeps it up.
func (l *liveOBS) ScenePreview() string {
	l.demand.Touch()
	return l.controller.ScenePreview()
}

// AudioInputs lists an audio source kind's targets for the settings page, wanting OBS as above.
func (l *liveOBS) AudioInputs(kind string) ([]obs.AudioInputOption, error) {
	l.demand.Touch()
	return l.controller.AudioInputs(kind)
}

func (l *liveOBS) shutdown() {
	l.guard.Stop()
	// Before the socket closes, so the client sees OBS go away rather than the reverse.
	l.manager.Shutdown()
	l.controller.Close()
}
