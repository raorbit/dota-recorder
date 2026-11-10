package update

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The cadence every harness uses, short and distinct so a test can tell the timers apart.
const (
	testFirstCheck = 1000 * time.Millisecond
	testCheckEvery = 5000 * time.Millisecond
	testBusyRetry  = 2000 * time.Millisecond
	testIdleEvery  = 100 * time.Millisecond
	testGrace      = 1000 * time.Millisecond

	testOwner = "raorbit"
	testRepo  = "dota-recorder-go"
)

// task is one armed timer. The harness fires it by hand, so nothing ever waits on real time.
type task struct {
	d         time.Duration
	fn        func()
	cancelled bool
	fired     bool
}

type fakeMarker struct {
	marks, clears int
}

func (m *fakeMarker) MarkHidden() { m.marks++ }
func (m *fakeMarker) Clear()      { m.clears++ }

// harness drives a Controller whose network, disk and clock are all fakes. The policy tests talk to
// it the way 0.1.x's electron-updater events did: an update turns up, finishes downloading, fails.
type harness struct {
	t      *testing.T
	c      *Controller
	prefs  *Prefs
	logs   *bytes.Buffer
	marker *fakeMarker

	mu        sync.Mutex
	states    []State
	tasks     []*task
	busy      Busy
	busyPanic bool
	// gateEntered and gateRelease, when set, make the gate block so a test can race two callers.
	gateEntered chan struct{}
	gateRelease chan struct{}
	busyCalls   int
	idle        bool
	idlePanic   bool
	idleCalls   int
	now         time.Time
	fetchRel    *release
	fetchErr    error
	fetches     int
	downloads   []*release
	installs    []string
	installErr  error
}

type harnessOpts struct {
	busy     Busy
	disabled bool
	idle     bool
}

func newHarness(t *testing.T, o harnessOpts) *harness {
	t.Helper()
	h := &harness{t: t, busy: o.busy, idle: o.idle, now: time.UnixMilli(1_000_000), logs: &bytes.Buffer{}, marker: &fakeMarker{}}
	h.prefs = NewPrefs(t.TempDir())
	if o.disabled {
		h.prefs.SetAutoUpdate(false)
	}
	c, err := NewController(Options{
		CurrentVersion: "1.0.0",
		Owner:          testOwner,
		Repo:           testRepo,
		DownloadDir:    t.TempDir(),
		Prefs:          h.prefs,
		Busy:           h.gate,
		IdleForInstall: h.idleProbe,
		Install:        h.install,
		Relaunch:       h.marker,
		OnState: func(s State) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.states = append(h.states, s)
		},
		Logger:                slog.New(slog.NewTextHandler(h.logs, nil)),
		Now:                   func() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now },
		AfterFunc:             h.afterFunc,
		FirstCheckDelay:       testFirstCheck,
		CheckEvery:            testCheckEvery,
		BusyRetryEvery:        testBusyRetry,
		IdleCheckEvery:        testIdleEvery,
		AutoInstallGrace:      testGrace,
		AutoInstallIdleChecks: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.fetch = func(context.Context) (*release, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.fetches++
		return h.fetchRel, h.fetchErr
	}
	c.startDownload = func(rel *release) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.downloads = append(h.downloads, rel)
	}
	c.verify = func(string, string) error { return nil }
	h.c = c
	t.Cleanup(c.cancel)
	return h
}

func (h *harness) gate(context.Context) Busy {
	h.mu.Lock()
	h.busyCalls++
	entered, release, busy, panics := h.gateEntered, h.gateRelease, h.busy, h.busyPanic
	h.busyPanic = false
	h.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
		<-release
	}
	if panics {
		panic("recorder status unreadable")
	}
	return busy
}

func (h *harness) idleProbe(context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.idleCalls++
	if h.idlePanic {
		h.idlePanic = false
		panic("status probe failed")
	}
	return h.idle
}

func (h *harness) install(path string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.installs = append(h.installs, path)
	return h.installErr
}

func (h *harness) afterFunc(d time.Duration, fn func()) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	tk := &task{d: d, fn: fn}
	h.tasks = append(h.tasks, tk)
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		tk.cancelled = true
	}
}

// fire runs the most recently armed live timer of duration d.
func (h *harness) fire(d time.Duration) bool {
	h.mu.Lock()
	var live *task
	for i := len(h.tasks) - 1; i >= 0; i-- {
		if tk := h.tasks[i]; tk.d == d && !tk.cancelled && !tk.fired {
			live = tk
			break
		}
	}
	if live != nil {
		live.fired = true
	}
	h.mu.Unlock()
	if live == nil {
		return false
	}
	live.fn()
	return true
}

func (h *harness) fireIdleCheck() { h.fire(testIdleEvery) }

func (h *harness) live(d time.Duration) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, tk := range h.tasks {
		if tk.d == d && !tk.cancelled && !tk.fired {
			n++
		}
	}
	return n
}

func (h *harness) armed(d time.Duration) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, tk := range h.tasks {
		if tk.d == d {
			return true
		}
	}
	return false
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

func (h *harness) set(fn func(h *harness)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn(h)
}

func (h *harness) setEnabled(on bool) {
	h.prefs.SetAutoUpdate(on)
}

func (h *harness) counts() (fetches, downloads, installs, busyCalls, idleCalls int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fetches, len(h.downloads), len(h.installs), h.busyCalls, h.idleCalls
}

func (h *harness) emitted() []State {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]State(nil), h.states...)
}

func (h *harness) clearEmitted() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.states = nil
}

// available plays the feed reporting a release newer than the running app.
func (h *harness) available(version string) {
	h.c.mu.Lock()
	download := h.c.onAvailableLocked(testRelease(version))
	h.c.mu.Unlock()
	if download {
		h.c.tryDownload()
	}
}

// downloaded plays a download finishing.
func (h *harness) downloaded(version string) {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	h.c.onDownloadedLocked(version, h.installerPath(version), strings.Repeat("ab", 32))
}

// installerPath is where a fake download of version lands. Nothing is ever written there.
func (h *harness) installerPath(version string) string {
	return filepath.Join(h.c.downloadDir, InstallerName(version))
}

func (h *harness) fail(message string) {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	h.c.onErrorLocked(message)
}

func (h *harness) notAvailable() {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	h.c.onNotAvailableLocked()
}

func (h *harness) wantState(want State) {
	h.t.Helper()
	if got := h.c.State(); got != want {
		h.t.Fatalf("state = %+v, want %+v", got, want)
	}
}

func (h *harness) wantStatus(want Status) {
	h.t.Helper()
	if got := h.c.State().Status; got != want {
		h.t.Fatalf("status = %q, want %q", got, want)
	}
}

func testRelease(version string) *release {
	return &release{Version: version, InstallerName: InstallerName(version), SHA256: strings.Repeat("ab", 32)}
}

func notes(version string) string {
	return ReleaseNotesURL(testOwner, testRepo, version)
}
