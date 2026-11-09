// Package gsi receives Dota's Game State Integration frames on their own loopback port. M0 only
// counts them, which proves the listener and the port claim; M1 adds the token check and the frame
// parsing the match state machine runs on.
package gsi

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
)

const (
	// maxFrameBytes is far above any real frame. It exists so a bad client can't feed the process
	// an unbounded body.
	maxFrameBytes = 1 << 20

	// logEvery spaces the count lines out: Dota posts at 10 Hz during a match, so this is one line a
	// minute. The first frame is always logged, as proof that the feed is alive.
	logEvery = 600
)

// Receiver counts the frames posted to /gsi.
type Receiver struct {
	log    *slog.Logger
	frames atomic.Uint64
}

// New returns a Receiver with a count of zero.
func New(logger *slog.Logger) *Receiver {
	return &Receiver{log: logger}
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
	// Draining the body lets Dota reuse its keep-alive connection.
	if _, err := io.Copy(io.Discard, http.MaxBytesReader(w, req.Body, maxFrameBytes)); err != nil {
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
	if count := r.frames.Add(1); count == 1 || count%logEvery == 0 {
		r.log.Info("gsi: frames received", "count", count)
	}
	w.WriteHeader(http.StatusOK)
}
