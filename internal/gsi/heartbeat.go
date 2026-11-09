package gsi

import (
	"math"
	"sync/atomic"

	"github.com/raorbit/dota-recorder-go/internal/clock"
)

// aliveWindowMillis is how recent a frame must be for the UI's GSI dot to be green. Frames arrive at
// about 10 Hz, so a few seconds of silence means the feed dropped.
const aliveWindowMillis = 5_000

// Heartbeat tracks when frames last arrived. There are two clocks because they answer different
// questions: any POST at all keeps the UI's dot green, but only an authorized frame counts toward
// the force stop, or anything on the machine could keep a dead recording going by posting to this
// unauthenticated port.
type Heartbeat struct {
	clock clock.Source

	lastFrameMillis atomic.Int64

	authorizedSeen  atomic.Bool
	lastAuthorizedN atomic.Int64
}

// NewHeartbeat returns a Heartbeat that has seen nothing.
func NewHeartbeat(clk clock.Source) *Heartbeat {
	return &Heartbeat{clock: clk}
}

// Mark records raw connectivity: any POST, including an empty ping or a frame that later fails.
func (h *Heartbeat) Mark() {
	h.lastFrameMillis.Store(h.clock.WallMillis())
}

// MarkAuthorized records a frame that passed the token check.
func (h *Heartbeat) MarkAuthorized() {
	h.lastAuthorizedN.Store(h.clock.Nanos())
	h.authorizedSeen.Store(true)
}

// LastFrameAgoMillis returns the milliseconds since any POST, or math.MaxInt64 if there's been none.
func (h *Heartbeat) LastFrameAgoMillis() int64 {
	last := h.lastFrameMillis.Load()
	if last == 0 {
		return math.MaxInt64
	}
	return h.clock.WallMillis() - last
}

// LastAuthorizedFrameAgoMillis returns the milliseconds since the last authorized frame, or
// math.MaxInt64 if there's been none. It's a monotonic delta, so a wall clock step can't fabricate a
// silence.
func (h *Heartbeat) LastAuthorizedFrameAgoMillis() int64 {
	if !h.authorizedSeen.Load() {
		return math.MaxInt64
	}
	return (h.clock.Nanos() - h.lastAuthorizedN.Load()) / 1_000_000
}

// IsAlive reports whether a frame arrived within the UI's liveness window.
func (h *Heartbeat) IsAlive() bool {
	return h.LastFrameAgoMillis() <= aliveWindowMillis
}
