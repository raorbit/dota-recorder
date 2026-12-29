package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/clip"
	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/enrich"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/obs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/setup"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// fixture is a Server over a real database and real settings in temp folders, with fakes for the
// recorder and OBS. Every route test goes through ServeHTTP, so the token and origin checks are in the
// path the way they are in the app.
type fixture struct {
	t        *testing.T
	server   *Server
	db       *store.Store
	config   *settings.Store
	hub      *Hub
	recorder *fakeRecorder
	obs      *fakeOBS
	lock     *sync.Mutex
	// videoDir is the settings' video folder, so a file written under it is inside the storage roots.
	videoDir string
	// programFiles stands in for %ProgramFiles(x86)%, the one place the fixture's GSI setup looks for
	// Steam. It starts empty, so Dota isn't found until a test lays a tree out in it.
	programFiles string
	// status is what the Hub reports. A test changes it before asking for /status.
	status atomic.Pointer[StatusSnapshot]
}

// newFixture builds a fixture. Each customize may change the Options before the Server is built, for
// a test that needs its own settings store or no OBS.
func newFixture(t *testing.T, customize ...func(*Options)) *fixture {
	t.Helper()
	f := &fixture{
		t: t, recorder: &fakeRecorder{}, obs: &fakeOBS{}, lock: &sync.Mutex{},
		videoDir: t.TempDir(), programFiles: t.TempDir(),
	}

	config, err := settings.Load(t.TempDir(), f.videoDir, quietLog())
	if err != nil {
		t.Fatalf("load the settings: %v", err)
	}
	f.config = config

	db, err := store.OpenMigrated(context.Background(), filepath.Join(t.TempDir(), "test.sqlite"), quietLog())
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	f.db = db

	f.status.Store(&StatusSnapshot{FSM: FSMStatus{State: fsm.StateIdle.String()}})
	f.hub = NewHub(quietLog())
	f.hub.SetStatus(func() StatusSnapshot { return *f.status.Load() })
	t.Cleanup(f.hub.Close)

	// The real services, never started: a clip is queued and stays pending, and nothing is ever
	// fetched from OpenDota.
	clips, err := clip.New(clip.Options{
		Store: db, Settings: config, Publisher: f.hub, Clock: clock.System(), Logger: quietLog(), Maintenance: f.lock,
	})
	if err != nil {
		t.Fatalf("build the clip service: %v", err)
	}
	enricher := enrich.New(enrich.Options{
		Store: db, Settings: config, Publisher: f.hub, Clock: clock.System(), Logger: quietLog(), BaseURL: "http://127.0.0.1:1",
	})

	opts := Options{
		Token:       testToken,
		Version:     "1.2.3",
		Origins:     []string{testOrigin},
		Logger:      quietLog(),
		Store:       db,
		Settings:    config,
		Maintenance: f.lock,
		Hub:         f.hub,
		Recorder:    f.recorder,
		Clips:       clips,
		Enricher:    enricher,
		// No registry: a test must never read the real one, or find the real Steam.
		Setup: setup.New(setup.Options{Settings: config, GSIPort: 3223, ProgramFilesX86: f.programFiles, Logger: quietLog()}),
		OBS:   f.obs,
	}
	for _, change := range customize {
		change(&opts)
	}
	server, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.server = server
	return f
}

// do sends an authenticated request. A nil body sends none; anything else is sent as JSON, except a
// string, which is sent as it is so a test can post malformed JSON.
func (f *fixture) do(method, target string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var content []byte
	switch value := body.(type) {
	case nil:
	case string:
		content = []byte(value)
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			f.t.Fatalf("encode the request body: %v", err)
		}
		content = encoded
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(content))
	req.Header.Set(TokenHeader, testToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.server.ServeHTTP(rec, req)
	return rec
}

func (f *fixture) get(target string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do(http.MethodGet, target, nil)
}

// decode parses a response body, failing the test when it isn't the JSON the caller expects.
func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatalf("body is not the expected JSON: %v (%q)", err, rec.Body.String())
	}
	return value
}

// wantStatus fails the test when the response has another status, showing the body.
func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, want, rec.Body.String())
	}
}

// failureMessage reads the message of an error response.
func failureMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return decode[errorBody](t, rec).Message
}

func (f *fixture) insertMatch(match store.NewMatch) int64 {
	f.t.Helper()
	if match.CreatedAt == 0 {
		match.CreatedAt = 1_000
	}
	id, err := f.db.InsertMatch(context.Background(), match)
	if err != nil {
		f.t.Fatalf("insert a match: %v", err)
	}
	return id
}

func (f *fixture) insertClip(clip store.NewClip) int64 {
	f.t.Helper()
	if clip.Kind == "" {
		clip.Kind = "manual"
	}
	if clip.Status == "" {
		clip.Status = "ready"
	}
	if clip.CreatedAt == 0 {
		clip.CreatedAt = 1_000
	}
	id, err := f.db.InsertClip(context.Background(), clip)
	if err != nil {
		f.t.Fatalf("insert a clip: %v", err)
	}
	return id
}

// storedFile writes a file of size bytes under the video folder and returns its path.
func (f *fixture) storedFile(name string, size int) string {
	f.t.Helper()
	path := filepath.Join(f.videoDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	return writeFile(f.t, path, testBytes(size))
}

// ptr returns a pointer to v, for the nullable columns and patch fields.
func ptr[T any](v T) *T {
	return &v
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// holdOpen keeps path open as another program would, without letting anyone delete it, until the
// returned release or the end of the test.
func holdOpen(t *testing.T, path string) (release func()) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return func() { file.Close() }
}

// hookedLock is a maintenance lock that runs beforeLock once, just before it's first taken, which
// is the moment the archiver could slip in between a delete's probe and its work.
type hookedLock struct {
	sync.Mutex
	beforeLock func()
}

func (l *hookedLock) Lock() {
	if hook := l.beforeLock; hook != nil {
		l.beforeLock = nil
		hook()
	}
	l.Mutex.Lock()
}

// fakeRecorder stands in for the state machine behind the manual stop.
type fakeRecorder struct {
	mu            sync.Mutex
	state         fsm.State
	orphanRunning bool
	finalizes     int
	orphanStops   int
	// fallbackFrom is the encoder Auto swapped for x264, and drops counts the swaps undone.
	fallbackFrom string
	drops        int
}

func (r *fakeRecorder) State() fsm.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func (r *fakeRecorder) setState(state fsm.State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state = state
}

// StopByUser finalizes the way the machine does: only a recording in flight, which ends idle.
func (r *fakeRecorder) StopByUser() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finalizes++
	if r.state == fsm.StateRecording {
		r.state = fsm.StateIdle
	}
}

func (r *fakeRecorder) AutoEncoderFallbackFrom() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fallbackFrom
}

func (r *fakeRecorder) DropAutoEncoderFallback() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drops++
	r.fallbackFrom = ""
}

func (r *fakeRecorder) fellBackFrom(encoder string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fallbackFrom = encoder
}

func (r *fakeRecorder) dropCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drops
}

func (r *fakeRecorder) StopOrphanedRecording() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.orphanStops++
	stopped := r.orphanRunning
	r.orphanRunning = false
	return stopped
}

// fakeOBS records what a settings save asked OBS to do, and answers the settings pages' reads.
type fakeOBS struct {
	mu         sync.Mutex
	reconciles int
	applies    int
	applyErr   error
	preview    string
	inputs     []obs.AudioInputOption
	kindsAsked []string
}

func (o *fakeOBS) ScenePreview() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.preview
}

func (o *fakeOBS) AudioInputs(kind string) ([]obs.AudioInputOption, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.kindsAsked = append(o.kindsAsked, kind)
	return o.inputs, nil
}

func (o *fakeOBS) ReconcileAudioOnDemand() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reconciles++
}

func (o *fakeOBS) ApplyProfile() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.applies++
	return o.applyErr
}

func (o *fakeOBS) calls() (reconciles, applies int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.reconciles, o.applies
}
