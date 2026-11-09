package gsi

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func newReceiver() *Receiver {
	return New(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func post(handler http.Handler, target string, body io.Reader) int {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, target, body))
	return rec.Code
}

func TestFramesAreCounted(t *testing.T) {
	r := newReceiver()
	handler := r.Handler()
	for range 3 {
		if got := post(handler, "/gsi", strings.NewReader(`{"map":{}}`)); got != http.StatusOK {
			t.Fatalf("status = %d, want %d", got, http.StatusOK)
		}
	}
	if got := r.Frames(); got != 3 {
		t.Fatalf("Frames = %d, want 3", got)
	}
}

func TestFramesPostedConcurrentlyAreAllCounted(t *testing.T) {
	r := newReceiver()
	handler := r.Handler()
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { post(handler, "/gsi", strings.NewReader("{}")) })
	}
	wg.Wait()
	if got := r.Frames(); got != 50 {
		t.Fatalf("Frames = %d, want 50", got)
	}
}

func TestOversizedFrameIsRefusedAndNotCounted(t *testing.T) {
	r := newReceiver()
	body := bytes.NewReader(make([]byte, maxFrameBytes+1))
	if got := post(r.Handler(), "/gsi", body); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", got, http.StatusRequestEntityTooLarge)
	}
	if got := r.Frames(); got != 0 {
		t.Fatalf("Frames = %d, want 0", got)
	}
}

func TestOnlyPostToGsiIsServed(t *testing.T) {
	r := newReceiver()
	handler := r.Handler()

	if got := post(handler, "/health", strings.NewReader("{}")); got != http.StatusNotFound {
		t.Fatalf("POST /health: status = %d, want %d", got, http.StatusNotFound)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/gsi", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /gsi: status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}

	if got := r.Frames(); got != 0 {
		t.Fatalf("Frames = %d, want 0", got)
	}
}
