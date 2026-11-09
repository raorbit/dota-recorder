package fsm

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

const (
	// silenceThresholdMS is how long without an authorized frame, while recording, means the feed is
	// gone for good. It's much longer than the UI's 5 s dot because cutting a recording has to
	// tolerate brief drops: reconnects, abandons, a hitch.
	silenceThresholdMS = 30_000

	watchdogTickEvery    = 5 * time.Second
	orphanRetryTickEvery = 30 * time.Second
)

// watched is what the Watchdog drives on the Machine.
type watched interface {
	SuperviseRecording()
	ReleaseIdleAudio()
	State() State
	ForceFinalize()
	RetryOrphanedStop()
}

// Watchdog force-finalizes a recording whose GSI feed went silent. Without it a Dota crash would never
// deliver the POST_GAME that cuts the recording, so OBS would record forever and write no row. It
// reads the authorized-frame clock rather than the UI's, so bad POSTs can't keep a dead recording
// going. Each tick also heals a recording OBS stopped writing and lets idle audio go.
type Watchdog struct {
	machine   watched
	heartbeat *gsi.Heartbeat
	log       *slog.Logger

	tickEvery        time.Duration
	orphanRetryEvery time.Duration
}

// NewWatchdog returns a Watchdog over the machine and the heartbeat.
func NewWatchdog(machine watched, heartbeat *gsi.Heartbeat, logger *slog.Logger) *Watchdog {
	return &Watchdog{
		machine:          machine,
		heartbeat:        heartbeat,
		log:              logger,
		tickEvery:        watchdogTickEvery,
		orphanRetryEvery: orphanRetryTickEvery,
	}
}

// Tick runs one pass.
func (w *Watchdog) Tick() {
	// First, so a recording OBS stopped writing is healed before the silence check looks at it.
	w.machine.SuperviseRecording()
	w.machine.ReleaseIdleAudio()
	if w.machine.State() != StateRecording {
		return
	}
	if ago := w.heartbeat.LastAuthorizedFrameAgoMillis(); ago >= silenceThresholdMS {
		w.log.Warn("fsm: GSI went silent while recording, force-finalizing", "ms", ago)
		w.machine.ForceFinalize()
	}
}

// OrphanRetryTick drives the bounded orphaned-stop retries, a no-op unless finalize retained one.
func (w *Watchdog) OrphanRetryTick() {
	w.machine.RetryOrphanedStop()
}

// Run ticks until ctx is cancelled. The two loops are separate so a slow orphan retry can't delay the
// silence check.
func (w *Watchdog) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { runEvery(ctx, w.tickEvery, w.Tick) })
	wg.Go(func() { runEvery(ctx, w.orphanRetryEvery, w.OrphanRetryTick) })
	wg.Wait()
}

func runEvery(ctx context.Context, every time.Duration, tick func()) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}
