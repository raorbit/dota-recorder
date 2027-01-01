package fsm

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

var ctx = context.Background()

// sequencer orders side effects across the fakes, the way wall time did in the Java tests.
type sequencer struct{ n atomic.Int64 }

func (s *sequencer) next() int64 { return s.n.Add(1) }

// fakeOBS is the seam the tests drive deterministically. Its fields are guarded because the
// concurrency tests hit it from several goroutines.
type fakeOBS struct {
	mu  sync.Mutex
	seq *sequencer

	connected         bool
	ready             bool
	stopFailsHard     bool
	stopFailures      int
	recording         bool
	confirmedAt       int64
	hasConfirmed      bool
	nextConfirmedAt   int64
	startCalls        int
	stopCalls         int
	stoppedAtSeq      int64
	savedPath         string
	recordStatus      *RecordOutputStatus
	duringStart       func()
	startFails        bool
	startFailsRaw     bool
	startPanics       bool
	renderBroken      bool
	renderProbes      int
	startNotConfirmed bool
	lastStoppedPath   string
	readyNeedsAudio   bool
	audioAttached     bool
	detachCalls       int
	epoch             uint64
}

func newFakeOBS(seq *sequencer) *fakeOBS {
	return &fakeOBS{seq: seq, connected: true, ready: true, savedPath: `C:\videos\match.mkv`}
}

func (o *fakeOBS) set(mutate func(*fakeOBS)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	mutate(o)
}

func (o *fakeOBS) stops() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stopCalls
}

func (o *fakeOBS) starts() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.startCalls
}

func (o *fakeOBS) EnsureConnected() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.connected
}

func (o *fakeOBS) IsReady() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.connected && o.ready && (!o.readyNeedsAudio || o.audioAttached)
}

func (o *fakeOBS) AttachAudio() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.audioAttached = true
}

func (o *fakeOBS) DetachIdleAudio() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.detachCalls++
	o.audioAttached = false
}

func (o *fakeOBS) IsRenderBroken() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.renderProbes++
	return o.connected && o.renderBroken
}

func (o *fakeOBS) StartRecording() error {
	o.mu.Lock()
	during := o.duringStart
	if !o.connected {
		o.mu.Unlock()
		return errors.New("OBS is not connected")
	}
	o.startCalls++
	o.mu.Unlock()

	if during != nil {
		during()
	}

	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case o.startPanics:
		panic("obs-websocket library failure")
	case o.startFails:
		return errors.New("StartRecord rejected by OBS")
	case o.startNotConfirmed:
		return ErrStartNotConfirmed
	case o.startFailsRaw:
		return errors.New("obs-websocket library failure")
	}
	if o.nextConfirmedAt != 0 {
		o.confirmedAt = o.nextConfirmedAt
	} else {
		o.confirmedAt = time.Now().UnixMilli()
	}
	o.hasConfirmed = true
	o.recording = true
	o.lastStoppedPath = ""
	return nil
}

func (o *fakeOBS) StopRecording() (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.connected {
		return "", errors.New("OBS is not connected")
	}
	o.stopCalls++
	if o.stopFailsHard {
		return "", errors.New("obs-websocket library failure")
	}
	if o.stopFailures > 0 {
		o.stopFailures--
		return "", errors.New("transient StopRecord failure")
	}
	o.recording = false
	o.stoppedAtSeq = o.seq.next()
	return o.savedPath, nil
}

func (o *fakeOBS) IsRecording() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.recording
}

func (o *fakeOBS) LastStoppedOutputPath() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lastStoppedPath
}

func (o *fakeOBS) RecordConfirmedWallMillis() (int64, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.confirmedAt, o.hasConfirmed
}

func (o *fakeOBS) ProbeRecordStatus() *RecordOutputStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.recordStatus
}

func (o *fakeOBS) ConnectionEpoch() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.epoch
}

type fakeThumbs struct {
	seq      *sequencer
	calls    atomic.Int64
	atSeq    atomic.Int64
	err      error
	panics   bool
	panicMsg string
}

func (f *fakeThumbs) CaptureCurrentScene(id string) (string, error) {
	f.calls.Add(1)
	f.atSeq.Store(f.seq.next())
	if f.panics {
		panic(f.panicMsg)
	}
	if f.err != nil {
		return "", f.err
	}
	return `C:\videos\thumbs\` + id + ".jpg", nil
}

type publishedEvent struct {
	name    string
	payload map[string]any
}

type autoClipCall struct {
	matchRowID     int64
	kills          []float64
	durationClampS float64
}

// fakeAutoClipper records what the machine offered for clipping.
type fakeAutoClipper struct {
	mu    sync.Mutex
	calls []autoClipCall
}

func (c *fakeAutoClipper) AutoClipRampages(_ context.Context, matchRowID int64, kills []float64, durationClampS float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, autoClipCall{matchRowID, kills, durationClampS})
}

func (c *fakeAutoClipper) recorded() []autoClipCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]autoClipCall(nil), c.calls...)
}

type fakePublisher struct {
	mu     sync.Mutex
	events []publishedEvent
}

func (p *fakePublisher) Publish(name string, payload map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, publishedEvent{name, payload})
}

func (p *fakePublisher) count(name string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, event := range p.events {
		if event.name == name {
			n++
		}
	}
	return n
}

// fakeRestarter records restart requests. The restart itself is the test flipping the fake OBS back
// to healthy. succeeds false models the healer refusing: a cooldown or the hourly cap.
type fakeRestarter struct {
	mu       sync.Mutex
	reasons  []string
	succeeds bool
}

func (r *fakeRestarter) RestartOBS(reason string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reasons = append(r.reasons, reason)
	return r.succeeds
}

func (r *fakeRestarter) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reasons)
}

const anchorNanos = int64(5_000_000_000_000)

type fixture struct {
	t         *testing.T
	dir       string
	path      string
	seq       *sequencer
	obs       *fakeOBS
	thumbs    *fakeThumbs
	store     *store.Store
	settings  *settings.Store
	events    *fakePublisher
	restarter *fakeRestarter
	clipper   *fakeAutoClipper
	nanos     atomic.Int64
	logs      *syncBuffer
	machine   *Machine
}

// syncBuffer lets the logger write from any goroutine while a test reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) warnings() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), "level=WARN")
}

// newFixture builds a Machine over a fake OBS and a real temp database, the same migration path
// production uses. The monotonic clock is settable and starts at anchorNanos.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.sqlite")
	s, err := store.OpenMigrated(ctx, path, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	userSettings, err := settings.Load(filepath.Join(dir, "data"), filepath.Join(dir, "video"), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	seq := &sequencer{}
	f := &fixture{
		t:         t,
		dir:       dir,
		path:      path,
		seq:       seq,
		obs:       newFakeOBS(seq),
		thumbs:    &fakeThumbs{seq: seq},
		store:     s,
		settings:  userSettings,
		events:    &fakePublisher{},
		restarter: &fakeRestarter{succeeds: true},
		clipper:   &fakeAutoClipper{},
		logs:      &syncBuffer{},
	}
	f.nanos.Store(anchorNanos)
	f.machine = f.newMachine(clock.New(f.nanos.Load, func() int64 { return time.Now().UnixMilli() }))
	return f
}

func (f *fixture) newMachine(clk clock.Source) *Machine {
	return New(Options{
		Recorder:  f.obs,
		Thumbs:    f.thumbs,
		Store:     f.store,
		Settings:  f.settings,
		Publisher:   f.events,
		Clock:       clk,
		Restarter:   f.restarter,
		AutoClipper: f.clipper,
		Logger:      slog.New(slog.NewTextHandler(f.logs, nil)),
	})
}

func (f *fixture) advanceSeconds(s int64) { f.nanos.Add(s * 1_000_000_000) }

func (f *fixture) enableDemoRecording()  { f.setDemoRecording(true) }
func (f *fixture) disableDemoRecording() { f.setDemoRecording(false) }

func (f *fixture) setDemoRecording(on bool) {
	f.t.Helper()
	if err := f.settings.Update(func(s *settings.Settings) { s.RecordDemoMatches = on }); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) matches() []store.Match {
	f.t.Helper()
	rows, err := f.store.FindAllMatches(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func (f *fixture) match(id int64) store.Match {
	f.t.Helper()
	row, err := f.store.FindMatch(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

func (f *fixture) markers(matchID int64) []store.Marker {
	f.t.Helper()
	rows, err := f.store.FindMarkers(ctx, matchID)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func (f *fixture) pauses(matchID int64) []store.Pause {
	f.t.Helper()
	rows, err := f.store.FindPauses(ctx, matchID)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func (f *fixture) unfinished() []store.Session {
	f.t.Helper()
	rows, err := f.store.FindUnfinished(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func (f *fixture) events_(sessionID string) []store.EventRow {
	f.t.Helper()
	rows, err := f.store.FindEvents(ctx, sessionID)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

// failWrites adds a trigger that aborts every insert into a table, a real failure inside the real
// transaction, standing in for a full disk or a constraint violation.
func (f *fixture) failWrites(table string) {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_`+table+` BEFORE INSERT ON `+table+`
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) wantState(want State) {
	f.t.Helper()
	if got := f.machine.State(); got != want {
		f.t.Fatalf("state = %v, want %v", got, want)
	}
}

func (f *fixture) wantStarts(want int) {
	f.t.Helper()
	if got := f.obs.starts(); got != want {
		f.t.Fatalf("StartRecord calls = %d, want %d", got, want)
	}
}

func (f *fixture) wantStops(want int) {
	f.t.Helper()
	if got := f.obs.stops(); got != want {
		f.t.Fatalf("StopRecord calls = %d, want %d", got, want)
	}
}

func int64Ptr(v int64) *int64 { return &v }
func intPtr(v int) *int       { return &v }

func (f *fixture) raw() *sql.DB {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { db.Close() })
	return db
}

func (f *fixture) deleteMatch(id int64) {
	f.t.Helper()
	if _, err := f.raw().ExecContext(ctx, "DELETE FROM matches WHERE id = ?", id); err != nil {
		f.t.Fatal(err)
	}
}

// Run is both boot phases, in the order the app runs them.
func (r *Recovery) Run(ctx context.Context) {
	r.RecoverJournal(ctx)
	r.ReconcileFolders(ctx)
}
