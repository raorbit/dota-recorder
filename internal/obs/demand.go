package obs

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/procs"
)

const (
	// GameExe is the game's executable, whose presence keeps OBS up.
	GameExe = "dota2.exe"

	// demandLease is how long one Touch keeps OBS wanted. The preview re-touches every second or so.
	demandLease = 30 * time.Second

	// gsiRecentMS counts an authorized frame this recent as Dota being up.
	gsiRecentMS = 30_000

	// processScanCache spaces out the scans of the process table.
	processScanCache = 2 * time.Second

	// gameSilentAfter is how long Dota may run without sending a frame before its setup counts as
	// unfinished. The cfg asks for a heartbeat every 10 s, menu included (see renderCfg in internal/setup), so a
	// Dota that is set up is heard as soon as it has loaded.
	gameSilentAfter = 2 * time.Minute
)

// fsmView is what Demand reads from the state machine, without taking its lock, so a poll can't stall
// behind a blocking start.
type fsmView interface {
	State() fsm.State
	HasPendingOrphanedStop() bool
}

// Demand decides whether the managed OBS needs to be running. Even idle OBS renders its scene and
// holds its captures open, so it only runs while something needs it: Dota is running or just sent a
// frame, a match is arming or recording, or something outside a match asked for it recently.
type Demand struct {
	heartbeat *gsi.Heartbeat
	health    *Health
	machine   fsmView
	running   func() bool
	clock     clock.Source
	log       *slog.Logger

	leased     atomic.Bool
	leaseUntil atomic.Int64

	scanMu     sync.Mutex
	scanned    bool
	lastScan   int64
	lastResult bool

	// What GameIsSilent knows of this run of Dota: when it was first seen running, and whether it has
	// sent an authorized frame.
	runMu    sync.Mutex
	inRun    bool
	runSince int64
	runHeard bool
}

// NewDemand returns a Demand that scans the real process table.
func NewDemand(heartbeat *gsi.Heartbeat, health *Health, machine fsmView, clk clock.Source, logger *slog.Logger) *Demand {
	return newDemand(heartbeat, health, machine, func() bool {
		running, err := procs.IsExecutableRunning(GameExe)
		if err != nil {
			logger.Debug("obs: could not scan for the game process", "err", err)
		}
		return running
	}, clk, logger)
}

func newDemand(heartbeat *gsi.Heartbeat, health *Health, machine fsmView, running func() bool, clk clock.Source, logger *slog.Logger) *Demand {
	return &Demand{heartbeat: heartbeat, health: health, machine: machine, running: running, clock: clk, log: logger}
}

// Touch keeps OBS wanted for the next lease period.
func (d *Demand) Touch() {
	d.leaseUntil.Store(d.clock.Nanos() + int64(demandLease))
	d.leased.Store(true)
}

// IsWanted reports whether OBS should be running now.
func (d *Demand) IsWanted() bool {
	if d.machine.State() != fsm.StateIdle || d.health.IsRecording() || d.machine.HasPendingOrphanedStop() {
		return true
	}
	if d.leased.Load() && d.clock.Nanos()-d.leaseUntil.Load() < 0 {
		return true
	}
	if d.heartbeat.LastAuthorizedFrameAgoMillis() < gsiRecentMS {
		return true
	}
	return d.isGameRunning()
}

// GameIsSilent reports that Dota has been running for a while and has sent no authorized frame since
// it started, so nothing it plays gets recorded: its cfg or its launch option is missing, or it still
// has an old token. It follows the run from call to call, and the shell's status poll calls it every
// few seconds. While frames arrive it looks no further, so the process table is only scanned when
// IsWanted would scan it or while something else keeps OBS up, from the same cache.
func (d *Demand) GameIsSilent() bool {
	d.runMu.Lock()
	defer d.runMu.Unlock()
	if d.heartbeat.LastAuthorizedFrameAgoMillis() < gsiRecentMS {
		d.runHeard = true
		return false
	}
	if !d.isGameRunning() {
		d.inRun, d.runHeard = false, false
		return false
	}
	if d.runHeard {
		return false
	}
	now := d.clock.Nanos()
	if !d.inRun {
		d.inRun, d.runSince = true, now
	}
	return now-d.runSince >= int64(gameSilentAfter)
}

func (d *Demand) isGameRunning() bool {
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	now := d.clock.Nanos()
	if !d.scanned || now-d.lastScan >= int64(processScanCache) {
		d.lastResult = d.running()
		d.lastScan = now
		d.scanned = true
	}
	return d.lastResult
}
