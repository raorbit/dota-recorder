// Package gsi receives Dota's Game State Integration frames on their own loopback port, checks their
// token and flattens them into the Frame the match state machine runs on.
package gsi

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const (
	// maxFrameBytes is far above any real frame. It exists so a bad client can't feed the process
	// an unbounded body.
	maxFrameBytes = 1 << 20

	// logEvery spaces repeated lines out: Dota posts at 10 Hz during a match, so this is one line a
	// minute. The first of each is always logged.
	logEvery = 600
)

// Options wires a Receiver.
type Options struct {
	Settings  *settings.Store
	Heartbeat *Heartbeat
	OnFrame   func(Frame)
	Clock     clock.Source
	Logger    *slog.Logger
}

// Receiver serves POST /gsi.
type Receiver struct {
	settings  *settings.Store
	heartbeat *Heartbeat
	onFrame   func(Frame)
	clock     clock.Source
	log       *slog.Logger

	frames          atomic.Uint64
	rejected        atomic.Uint64
	malformed       atomic.Uint64
	accountCaptured atomic.Bool
}

// New returns a Receiver with a count of zero.
func New(opts Options) *Receiver {
	return &Receiver{
		settings:  opts.Settings,
		heartbeat: opts.Heartbeat,
		onFrame:   opts.OnFrame,
		clock:     opts.Clock,
		log:       opts.Logger,
	}
}

// Frames returns how many frames have been accepted.
func (r *Receiver) Frames() uint64 {
	return r.frames.Load()
}

// Handler serves POST /gsi and nothing else, so no other endpoint exists on this port.
func (r *Receiver) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /gsi", r.handleFrame)
	return mux
}

func (r *Receiver) handleFrame(w http.ResponseWriter, req *http.Request) {
	// Stamped first, because video offsets are measured from a frame's arrival and parsing latency
	// shouldn't count. The raw heartbeat is marked before anything can fail, so the UI reflects
	// connectivity even for a ping with nothing in it.
	wall, mono := r.clock.WallMillis(), r.clock.Nanos()
	r.heartbeat.Mark()

	// Draining the body lets Dota reuse its keep-alive connection.
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxFrameBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			r.log.Warn("gsi: dropped an oversized frame", "limit", tooLarge.Limit)
			http.Error(w, "frame too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.log.Warn("gsi: could not read a frame", "err", err)
		http.Error(w, "unreadable frame", http.StatusBadRequest)
		return
	}

	r.ingest(body, wall, mono)
	// Always 200 from here: Dota discards the response, so anything else is just noise in its console.
	w.WriteHeader(http.StatusOK)
}

func (r *Receiver) ingest(body []byte, wall, mono int64) {
	defer func() {
		if failure := recover(); failure != nil {
			r.log.Error("gsi: processing a frame failed", "panic", failure)
		}
	}()

	if len(bytes.TrimSpace(body)) == 0 {
		return
	}
	var payload Payload
	if err := json.Unmarshal(body, &payload); err != nil {
		if count := r.malformed.Add(1); count == 1 || count%logEvery == 0 {
			r.log.Warn("gsi: dropped a malformed frame", "err", err, "count", count)
		}
		return
	}
	if !r.authorized(&payload) {
		if count := r.rejected.Add(1); count == 1 || count%logEvery == 0 {
			r.log.Warn("gsi: dropped a frame with a missing or wrong token", "count", count)
		}
		return
	}

	// Only here does the watchdog's clock move, so a flood of bad posts to this unauthenticated port
	// can't hold off a force stop during a real silence.
	r.heartbeat.MarkAuthorized()
	r.captureAccountID(&payload)

	if count := r.frames.Add(1); count == 1 || count%logEvery == 0 {
		r.log.Info("gsi: frames received", "count", count)
	}
	r.onFrame(payload.Frame(wall, mono))
}

// authorized checks the frame's token against the configured one in constant time. A blank configured
// token accepts everything: a half-configured install must never go dark.
func (r *Receiver) authorized(payload *Payload) bool {
	configured := r.settings.Get().GSIAuthToken
	if strings.TrimSpace(configured) == "" {
		return true
	}
	presented, ok := payload.authToken()
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(configured), []byte(presented)) == 1
}

func (r *Receiver) captureAccountID(payload *Payload) {
	if r.accountCaptured.Load() {
		return
	}
	if r.settings.Get().AccountID != nil {
		r.accountCaptured.Store(true)
		return
	}
	id, ok := payload.AccountID()
	if !ok {
		return
	}
	err := r.settings.Update(func(s *settings.Settings) {
		if s.AccountID == nil {
			s.AccountID = &id
		}
	})
	if err != nil {
		r.log.Warn("gsi: could not save the Dota account id", "err", err)
		return
	}
	r.accountCaptured.Store(true)
	r.log.Info("gsi: captured the Dota account id from an authenticated frame")
}
