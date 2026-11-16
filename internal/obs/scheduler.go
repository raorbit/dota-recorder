package obs

import (
	"context"
	"log/slog"
	"time"
)

const schedulerTickEvery = 5 * time.Second

// connector is what the Scheduler drives on the Controller.
type connector interface {
	EnsureConnected() bool
	ConfigureScene() error
}

type wantedChecker interface {
	IsWanted() bool
}

// Scheduler keeps OBS connected and its scene configured, so the supervisor can simply launch OBS and
// walk away: the app connects and configures as soon as the websocket comes up. Scene setup runs on
// each disconnected-to-connected edge, which self-heals a relaunched OBS without reconfiguring a
// steady connection every tick. While OBS is neither wanted nor connected it doesn't try, because
// there's nothing to reach.
type Scheduler struct {
	obs       connector
	health    *Health
	demand    wantedChecker
	publisher statusPublisher
	log       *slog.Logger

	wasConnected      bool
	loggedConfigError bool
}

// NewScheduler returns a Scheduler. A nil publisher is allowed.
func NewScheduler(obs connector, health *Health, demand wantedChecker, publisher statusPublisher, logger *slog.Logger) *Scheduler {
	return &Scheduler{obs: obs, health: health, demand: demand, publisher: publisher, log: logger}
}

// Tick runs one pass.
func (s *Scheduler) Tick() {
	defer func() {
		// Nothing else broadcasts a status frame when the connection changes.
		if s.publisher != nil {
			s.publisher.PublishStatus()
		}
	}()

	if !s.health.IsConnected() && !s.demand.IsWanted() {
		s.wasConnected = false
		return
	}
	connected := s.obs.EnsureConnected()
	if connected && !s.wasConnected {
		if err := s.obs.ConfigureScene(); err != nil {
			// Loud once, so a silently looping scene config is visible, then quiet.
			if !s.loggedConfigError {
				s.log.Warn("obs: scene configuration failed, will keep retrying", "err", err)
				s.loggedConfigError = true
			} else {
				s.log.Debug("obs: scene configuration failed again", "err", err)
			}
			s.wasConnected = false // force a re-configure on the next tick
			return
		}
		s.log.Info("obs: scene configured on connect")
		s.loggedConfigError = false
	}
	s.wasConnected = connected
}

// Run ticks until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(schedulerTickEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.safeTick()
		}
	}
}

// safeTick runs one pass under logPanic. The next pass starts over from the connection's state, and
// the controller's lock is always released on the way out, so skipping one is safe.
func (s *Scheduler) safeTick() {
	defer logPanic(s.log, "the connection tick")
	s.Tick()
}
