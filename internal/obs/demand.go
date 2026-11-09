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
