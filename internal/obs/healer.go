package obs

import (
	"log/slog"
	"sync"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/procs"
)

const (
	// healerMinInterval spaces restarts: long enough for a relaunch to come up and be judged, and
	// longer than obsStable, so each heal counts as a healthy OBS exiting rather than a crash loop and
	// never runs out the relaunch budget. A test enforces the margin.
	healerMinInterval = 180 * time.Second

	// healerMaxPerWindow is how many restarts one healerWindow allows. Past that OBS is left alone.
	healerMaxPerWindow = 3
	healerWindow       = time.Hour

	healerExitWait = 5 * time.Second

	// healerNoProcessRetry spaces the rescans after a call that found no OBS to end. Such a call spends
	// no cooldown or budget, but the state machine asks on every render probe, and each scan walks every
	// process on the machine while it holds the lock.
	healerNoProcessRetry = 30 * time.Second
)

// Healer restarts a wedged OBS by ending its process: the supervisor sees the exit and relaunches it,
// and the scheduler reconnects and reconfigures the new instance. OBS can't recover from a lost
// graphics device, after which every capture fails while StartRecord still "succeeds" and writes an
// empty file.
//
// Only the process running this app's own OBS is touched, never another. Restarts are rate-limited so
// a GPU that is really gone can't become a restart loop.
type Healer struct {
	exe   string
	kill  func(exe string, wait time.Duration) (int, error)
	clock clock.Source
	log   *slog.Logger

	mu               sync.Mutex
	recent           []int64
	capRefusalLogged bool
	noProcessAt      *int64
	noProcessLogged  bool
}

// NewHealer returns a Healer that ends this app's OBS executable.
func NewHealer(layout Layout, clk clock.Source, logger *slog.Logger) *Healer {
	return newHealer(layout.OBS64(), procs.KillByExecutable, clk, logger)
}

func newHealer(exe string, kill func(string, time.Duration) (int, error), clk clock.Source, logger *slog.Logger) *Healer {
	return &Healer{exe: exe, kill: kill, clock: clk, log: logger}
}

// RestartOBS ends the managed OBS if the rate limits allow, reporting whether it did.
func (h *Healer) RestartOBS(reason string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := h.clock.Nanos()
	for len(h.recent) > 0 && now-h.recent[0] >= int64(healerWindow) {
		h.recent = h.recent[1:]
	}
	if len(h.recent) > 0 && now-h.recent[len(h.recent)-1] < int64(healerMinInterval) {
		// Routine while the last restart's OBS comes up and is judged.
		h.log.Debug("obs: not restarting, it was restarted moments ago", "reason", reason)
		return false
	}
	if len(h.recent) >= healerMaxPerWindow {
		if h.capRefusalLogged {
			h.log.Debug("obs: not restarting, still at the hourly cap", "reason", reason)
		} else {
			h.capRefusalLogged = true
			h.log.Warn("obs: not restarting: already restarted the most allowed this hour, leaving it alone until the hour frees up",
				"reason", reason, "restarts", len(h.recent))
		}
		return false
	}
	h.capRefusalLogged = false
	if h.noProcessAt != nil && now-*h.noProcessAt < int64(healerNoProcessRetry) {
		h.log.Debug("obs: not restarting, no process was running moments ago", "reason", reason)
		return false
	}

	killed, err := h.kill(h.exe, healerExitWait)
	if err != nil {
		h.log.Debug("obs: scanning for the process to restart failed", "err", err)
	}
	if killed == 0 {
		// Nothing was ended, so nothing was spent: no cooldown and no budget, only a brief back-off.
		h.noProcessAt = &now
		if h.noProcessLogged {
			h.log.Debug("obs: needs a restart but still no process is running", "reason", reason, "exe", h.exe)
		} else {
			h.noProcessLogged = true
			h.log.Warn("obs: needs a restart but no process is running", "reason", reason, "exe", h.exe)
		}
		return false
	}
	h.noProcessAt = nil
	h.noProcessLogged = false
	h.recent = append(h.recent, now)
	h.log.Warn("obs: restarted", "reason", reason)
	return true
}
