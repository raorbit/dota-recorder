package enrich

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

var ctx = context.Background()

const (
	ourAccount = int64(96828122)
	stranger   = int64(55555555)

	// startWall is the test wall clock's starting point, any realistic epoch millisecond.
	startWall = int64(1_800_000_000_000)
)

func ptr[T any](v T) *T { return &v }

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func debugLog(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// syncBuffer collects log output written from the worker goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type event struct {
	kind    string
	payload any
}

type recordingPublisher struct {
	mu     sync.Mutex
	events []event
}

func (p *recordingPublisher) Publish(kind string, payload any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event{kind, payload})
}

func (p *recordingPublisher) kinds() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []string{}
	for _, e := range p.events {
		out = append(out, e.kind)
	}
	return out
}

func (p *recordingPublisher) last() event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.events[len(p.events)-1]
}

func (p *recordingPublisher) clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = nil
}

// fixedSource always answers with one result and counts the fetches.
type fixedSource struct {
	result  fetchResult
	fetches atomic.Int32
}

func (s *fixedSource) fetch(context.Context, int64) fetchResult {
	s.fetches.Add(1)
	return s.result
}

// cancellingSource models the app shutting down while a fetch is in flight.
type cancellingSource struct {
	cancel context.CancelFunc
}

func (s cancellingSource) fetch(context.Context, int64) fetchResult {
	s.cancel()
	return fetchResult{kind: fetchTransient}
}

func contextWithCancel() (context.Context, context.CancelFunc) {
	return context.WithCancel(ctx)
}

// recordedDispatch is one row a poll handed over.
type recordedDispatch struct {
	rowID, dotaMatchID int64
}

// recordDispatches replaces the per-row work with a recorder that writes nothing back, like a fetch
// still in flight.
func (h *harness) recordDispatches() func() []recordedDispatch {
	var (
		mu  sync.Mutex
		got []recordedDispatch
	)
	h.enricher.dispatch = func(_ context.Context, rowID, dotaMatchID int64) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, recordedDispatch{rowID, dotaMatchID})
	}
	return func() []recordedDispatch {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedDispatch(nil), got...)
	}
}

type harness struct {
	t        *testing.T
	store    *store.Store
	settings *settings.Store
	events   *recordingPublisher
	wall     *atomic.Int64
	logs     *syncBuffer
	enricher *Enricher
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db, err := store.OpenMigrated(ctx, filepath.Join(t.TempDir(), "x.sqlite"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	config, err := settings.Load(t.TempDir(), t.TempDir(), logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Update(func(s *settings.Settings) { s.AccountID = ptr(ourAccount) }); err != nil {
		t.Fatal(err)
	}
	wall := &atomic.Int64{}
	wall.Store(startWall)
	events := &recordingPublisher{}
	h := &harness{t: t, store: db, settings: config, events: events, wall: wall, logs: logs}
	h.enricher = New(Options{
		Store:     db,
		Settings:  config,
		Publisher: events,
		Clock:     clock.New(func() int64 { return 0 }, wall.Load),
		Logger:    logger,
		// Nothing in these tests may reach the real OpenDota.
		BaseURL: "http://127.0.0.1:1",
	})
	return h
}

func (h *harness) now() int64 { return h.wall.Load() }

func (h *harness) advance(ms int64) { h.wall.Add(ms) }

// answering points the enricher at a source that always gives result.
func (h *harness) answering(result fetchResult) *fixedSource {
	source := &fixedSource{result: result}
	h.enricher.source = source
	return source
}

func (h *harness) insert(m store.NewMatch) int64 {
	h.t.Helper()
	if m.Hero == "" {
		m.Hero = "rubick"
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = h.now()
	}
	id, err := h.store.InsertMatch(ctx, m)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (h *harness) insertPending(dotaMatchID int64) int64 {
	return h.insert(store.NewMatch{DotaMatchID: ptr(dotaMatchID), RecordKind: "match", EnrichmentState: "pending"})
}

func (h *harness) insertPendingWithAttempts(dotaMatchID int64, attempts int) int64 {
	h.t.Helper()
	id := h.insertPending(dotaMatchID)
	h.bumpAttempts(id, attempts)
	return id
}

func (h *harness) bumpAttempts(id int64, attempts int) {
	h.t.Helper()
	if _, err := h.store.ApplyEnrichmentRetry(ctx, id, "pending", attempts, nil); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) row(id int64) store.Match {
	h.t.Helper()
	m, err := h.store.FindMatch(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

func (h *harness) progress(id int64) store.EnrichmentProgress {
	h.t.Helper()
	p, err := h.store.FindEnrichmentProgress(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *harness) enrich(id, dotaMatchID int64) {
	h.enricher.enrich(ctx, id, dotaMatchID)
}

func (h *harness) expectEvents(want ...string) {
	h.t.Helper()
	got := h.events.kinds()
	if len(want) == 0 {
		want = []string{}
	}
	if len(got) != len(want) {
		h.t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			h.t.Fatalf("events = %v, want %v", got, want)
		}
	}
}

func (h *harness) expectState(id int64, want string) {
	h.t.Helper()
	if got := h.row(id).EnrichmentState; got != want {
		h.t.Fatalf("enrichment_state = %q, want %q", got, want)
	}
}

func (h *harness) expectAttempts(id int64, want int) {
	h.t.Helper()
	if got := h.progress(id).Attempts; got != want {
		h.t.Fatalf("enrich_attempts = %d, want %d", got, want)
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func parseFixture(t *testing.T, name string) *openDotaMatch {
	t.Helper()
	var m *openDotaMatch
	if err := json.Unmarshal(fixture(t, name), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func ready(m *openDotaMatch) fetchResult { return fetchResult{kind: fetchReady, match: m} }

func matchWith(radiantWin *bool, startTime *int64, players ...*openDotaPlayer) *openDotaMatch {
	return &openDotaMatch{
		RadiantWin: radiantWin,
		Duration:   ptr(1800),
		StartTime:  startTime,
		LobbyType:  ptr(7),
		GameMode:   ptr(22),
		Players:    players,
	}
}

// playerOn is a full scoreboard row. A nil account is a private profile.
func playerOn(account *int64, slot *int, heroID, gpm int) *openDotaPlayer {
	return &openDotaPlayer{
		AccountID: account, PlayerSlot: slot, HeroID: ptr(heroID),
		Kills: ptr(5), Deaths: ptr(5), Assists: ptr(5),
		GoldPerMin: ptr(gpm), XpPerMin: ptr(400), NetWorth: ptr(12000), LastHits: ptr(100), RankTier: ptr(60),
	}
}

// player is a public row on antimage.
func player(account int64, slot int) *openDotaPlayer {
	return playerOn(ptr(account), ptr(slot), 1, 300)
}
