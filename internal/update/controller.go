// Package update is the app's self-updater. It reads GitHub's latest-release JSON, downloads the
// NSIS installer, verifies it against the release's checksums.txt, and hands it to the shell to run,
// never while a match is recording or the recorder isn't answering.
//
// The policy is a port of 0.1.x's UpdateController: a periodic check, background downloads gated on
// the auto-update preference, a manual check that always runs, a re-check after a download so a newer
// release replaces a stale staged one, and an unattended install once the app has sat idle in the tray
// for a while. Nothing here runs the installer itself; the shell's Install does.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The 0.1.x cadence, kept as it was.
const (
	defaultFirstCheckDelay       = 2 * time.Minute
	defaultCheckEvery            = 4 * time.Hour
	defaultBusyRetryEvery        = 5 * time.Minute
	defaultIdleCheckEvery        = time.Minute
	defaultAutoInstallGrace      = 10 * time.Minute
	defaultAutoInstallIdleChecks = 2

	// feedTimeout bounds one check. The download has no overall limit, because a slow line is fine
	// and shutdown cancels it, but one that stops delivering bytes is given up (download.go).
	feedTimeout = 30 * time.Second

	// responseHeaderTimeout bounds the wait for a response's headers, for the feed and the download.
	responseHeaderTimeout = 30 * time.Second
)

// Status is where the update lifecycle is.
type Status string

const (
	StatusIdle         Status = "idle"
	StatusChecking     Status = "checking"
	StatusAvailable    Status = "available"
	StatusDownloading  Status = "downloading"
	StatusDownloaded   Status = "downloaded"
	StatusNotAvailable Status = "not-available"
	StatusError        Status = "error"
)

// State is the update lifecycle as the window renders it. It marshals to UpdateState in
// frontend/src/api/bridge-contract.ts.
type State struct {
	Status Status
	// Version is the available or downloaded version, without a leading "v".
	Version string
	// Percent is 0 to 100 while downloading.
	Percent int
	// NotesURL is the release page for Version.
	NotesURL string
	// Error is a readable message when Status is error, and when a downloaded update's installer
	// wouldn't start.
	Error string
	// Recording means a download or install is held back by a live match.
	Recording bool
	// Unreachable means it is held back because the recorder isn't answering, so the window doesn't
	// blame a match that isn't there.
	Unreachable bool
}

// MarshalJSON omits every optional field that is empty, except percent while downloading: a fresh
// download reports 0%.
func (s State) MarshalJSON() ([]byte, error) {
	type wire struct {
		Status      Status `json:"status"`
		Version     string `json:"version,omitempty"`
		Percent     *int   `json:"percent,omitempty"`
		NotesURL    string `json:"notesUrl,omitempty"`
		Error       string `json:"error,omitempty"`
		Recording   bool   `json:"recording,omitempty"`
		Unreachable bool   `json:"unreachable,omitempty"`
	}
	w := wire{Status: s.Status, Version: s.Version, NotesURL: s.NotesURL, Error: s.Error, Recording: s.Recording, Unreachable: s.Unreachable}
	if s.Status == StatusDownloading || s.Percent != 0 {
		p := s.Percent
		w.Percent = &p
	}
	return json.Marshal(w)
}

// plain is s with the deferral flags and progress dropped. A downloaded update keeps the error that
// says its installer wouldn't start: a deferral doesn't change that.
func (s State) plain() State {
	return State{Status: s.Status, Version: s.Version, NotesURL: s.NotesURL, Error: s.Error}
}

// Busy is the recording gate's answer.
type Busy int

const (
	// NotBusy means nothing is recording and the recorder answered.
	NotBusy Busy = iota
	// BusyRecording means a match is live.
	BusyRecording
	// BusyUnreachable means the recorder didn't answer. It counts as busy.
	BusyUnreachable
)

type installMode int

const (
	installManual installMode = iota
	installAuto
)

// Options configures a Controller. The functions run on the controller's goroutines.
type Options struct {
	// CurrentVersion is the running version, without a leading "v". It must be a release version
	// (MAJOR.MINOR.PATCH, optionally with a pre-release suffix); a plain "dev" build has none.
	CurrentVersion string
	// Owner and Repo name the GitHub repository releases come from.
	Owner, Repo string
	// FeedBaseURL defaults to DefaultFeedBaseURL. Tests point it at an httptest server.
	FeedBaseURL string
	// HTTPClient defaults to a client that gives up on a server that never answers.
	HTTPClient *http.Client
	// DownloadDir holds downloaded installers.
	DownloadDir string

	// Prefs holds the auto-update preference. When nil, the controller opens the file in PrefsDir.
	Prefs    *Prefs
	PrefsDir string

	// Busy is the recording gate, asked before every download and install. It must fail safe: when
	// the recorder can't be asked, it answers BusyUnreachable, never NotBusy.
	Busy func(ctx context.Context) Busy
	// IdleForInstall reports whether the app is idle enough to install unattended: no match arming,
	// recording or stopping, OBS not wanted, the window closed to the tray, no shutdown underway.
	// Any doubt answers false.
	IdleForInstall func(ctx context.Context) bool
	// Install starts the verified installer and quits the app. It must return promptly and must not
	// wait for Run to end. An error means the installer didn't start: the update stays installable
	// by hand, and the unattended install leaves that installer alone.
	Install func(installerPath string) error
	// Relaunch is told about unattended installs, so the relaunch can start in the tray. Optional.
	Relaunch RelaunchMarker
	// OnState receives every state change. It runs while the controller holds its lock, so it must
	// be quick and must not call back into the controller.
	OnState func(State)
	// Logger defaults to discarding.
	Logger *slog.Logger

	// Now and AfterFunc are the clock and the timer, injectable so tests never sleep. They default to
	// time.Now and time.AfterFunc.
	Now       func() time.Time
	AfterFunc func(d time.Duration, fn func()) (stop func())

	// The cadence. Zero means the 0.1.x default: first check 2 min after Run, then every 4 h; a
	// deferred download or install retries every 5 min; a downloaded update checks for idleness
	// every minute, and installs unattended after a 10 min grace and 2 idle checks in a row.
	FirstCheckDelay       time.Duration
	CheckEvery            time.Duration
	BusyRetryEvery        time.Duration
	IdleCheckEvery        time.Duration
	AutoInstallGrace      time.Duration
	AutoInstallIdleChecks int
}

// staged is the installer on disk, so a check that finds the same version leaves it alone, a newer
// one supersedes it, and a failed replacement falls back to it.
type staged struct {
	version  string
	notesURL string
	path     string
	sha256   string
}

// Controller owns the update state machine:
//
//	idle -> checking -> available -> downloading -> downloaded -> install
//
// with not-available and error as resting states and the recording and unreachable flags set while
// the gate holds a download or install back. A downloaded update installs on the user's "Restart to
// update", or unattended once the app has been idle in the tray; never on a plain quit, so a quit
// never interrupts a match.
type Controller struct {
	owner, repo  string
	current      semver
	downloadDir  string
	prefs        *Prefs
	busyFn       func(context.Context) Busy
	idleFn       func(context.Context) bool
	installFn    func(string) error
	relaunch     RelaunchMarker
	onState      func(State)
	log          *slog.Logger
	now          func() time.Time
	afterFunc    func(time.Duration, func()) func()
	firstCheck   time.Duration
	checkEvery   time.Duration
	busyRetry    time.Duration
	idleEvery    time.Duration
	grace        time.Duration
	idleRequired int

	// Seams over the network and the disk, replaced in tests.
	fetch         func(ctx context.Context) (*release, error)
	download      func(ctx context.Context, rel *release, progress func(int)) (string, error)
	verify        func(path, sha256 string) error
	startDownload func(rel *release)

	// ctx ends every operation the controller started; Run's exit cancels it.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	snapshot State
	started  bool
	stopped  bool
	checking bool
	// downloading guards against a second download of the same update, for example a retry firing
	// after the download already started.
	downloading bool
	// installing is latched once an install is committed, so rapid clicks can't each start an
	// installer. Released when the gate defers it or the install did not go ahead.
	installing      bool
	cancelCheck     func()
	cancelRetry     func()
	cancelIdleCheck func()
	available       *release
	staged          *staged
	downloadedAt    time.Time
	idleStreak      int
	// wontStart is the staged installer that Install couldn't start, and why in the user's words.
	// Application control or antivirus can refuse an unsigned installer under %APPDATA% that
	// verified fine, and would refuse it again: the unattended install leaves it alone rather than
	// hashing it and failing every two minutes. A click still tries it, and a newer download
	// replaces it.
	wontStart *startFailure
}

// startFailure is an installer that wouldn't start.
type startFailure struct {
	path    string
	message string
}

// NewController returns a Controller in the idle state. Nothing runs until Run.
func NewController(opts Options) (*Controller, error) {
	current, err := parseSemver(strings.TrimPrefix(opts.CurrentVersion, "v"))
	if err != nil {
		return nil, fmt.Errorf("update: the running version is not a release version: %w", err)
	}
	switch {
	case opts.Owner == "" || opts.Repo == "":
		return nil, errors.New("update: Owner and Repo are required")
	case opts.DownloadDir == "":
		return nil, errors.New("update: DownloadDir is required")
	case opts.Prefs == nil && opts.PrefsDir == "":
		return nil, errors.New("update: Prefs or PrefsDir is required")
	case opts.Busy == nil || opts.IdleForInstall == nil || opts.Install == nil:
		return nil, errors.New("update: Busy, IdleForInstall and Install are required")
	}

	c := &Controller{
		owner:        opts.Owner,
		repo:         opts.Repo,
		current:      current,
		downloadDir:  opts.DownloadDir,
		prefs:        opts.Prefs,
		busyFn:       opts.Busy,
		idleFn:       opts.IdleForInstall,
		installFn:    opts.Install,
		relaunch:     opts.Relaunch,
		onState:      opts.OnState,
		log:          opts.Logger,
		now:          opts.Now,
		afterFunc:    opts.AfterFunc,
		firstCheck:   orDefault(opts.FirstCheckDelay, defaultFirstCheckDelay),
		checkEvery:   orDefault(opts.CheckEvery, defaultCheckEvery),
		busyRetry:    orDefault(opts.BusyRetryEvery, defaultBusyRetryEvery),
		idleEvery:    orDefault(opts.IdleCheckEvery, defaultIdleCheckEvery),
		grace:        orDefault(opts.AutoInstallGrace, defaultAutoInstallGrace),
		idleRequired: opts.AutoInstallIdleChecks,
		snapshot:     State{Status: StatusIdle},
	}
	if c.prefs == nil {
		c.prefs = NewPrefs(opts.PrefsDir)
	}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.afterFunc == nil {
		c.afterFunc = func(d time.Duration, fn func()) func() {
			t := time.AfterFunc(d, fn)
			return func() { t.Stop() }
		}
	}
	if c.idleRequired <= 0 {
		c.idleRequired = defaultAutoInstallIdleChecks
	}
	client := opts.HTTPClient
	if client == nil {
		client = defaultClient(newProxyChooser(c.log))
	}
	base := opts.FeedBaseURL
	if base == "" {
		base = DefaultFeedBaseURL
	}
	f := &feed{client: client, baseURL: base, owner: opts.Owner, repo: opts.Repo, current: current}
	d := &downloader{client: client, dir: opts.DownloadDir}
	c.fetch = f.latest
	c.download = d.fetch
	c.verify = verifyFile
	c.startDownload = c.spawnDownload
	c.ctx, c.cancel = context.WithCancel(context.Background())
	return c, nil
}

// defaultClient is the HTTP client of a controller that was given none. It gives up on a server
// that takes the request and never answers rather than wait for it, and it goes through the proxy
// the chooser names: the one Windows is set to use, as 0.1.x's updater went (proxy.go).
func defaultClient(proxy *proxyChooser) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	transport.Proxy = proxy.choose
	return &http.Client{Transport: transport}
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// State returns the current state.
func (c *Controller) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshot
}

// AutoUpdate reports the stored auto-update preference.
func (c *Controller) AutoUpdate() bool {
	return c.prefs.AutoUpdate()
}

// Run arms the first check and the periodic cadence, and blocks until ctx is cancelled. On return
// every timer is stopped and every check, download and idle probe the controller started has ended.
// Call it once.
func (c *Controller) Run(ctx context.Context) {
	c.removeStaleInstallers()
	c.start()
	select {
	case <-ctx.Done():
	case <-c.ctx.Done():
	}
	c.stop()
}

func (c *Controller) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return
	}
	c.started = true
	c.armCheckLocked(c.firstCheck)
}

func (c *Controller) stop() {
	c.mu.Lock()
	c.stopped = true
	for _, cancel := range []func(){c.cancelCheck, c.cancelRetry, c.cancelIdleCheck} {
		if cancel != nil {
			cancel()
		}
	}
	c.cancelCheck, c.cancelRetry, c.cancelIdleCheck = nil, nil, nil
	c.mu.Unlock()
	c.cancel()
	c.wg.Wait()
}

// Check runs a check now and returns the state it leaves. It runs even with auto-update off, so the
// user can see whether an update exists; only the download waits for the preference.
//
// A downloaded update is checked again on purpose. 0.1.x once stopped checking after staging an
// update, and the staged installer went stale for weeks while newer releases shipped. A newer release
// now replaces the staged one, and the downloaded state stays put during the check so the Restart
// button never blinks away.
func (c *Controller) Check(ctx context.Context) State {
	c.mu.Lock()
	run := c.beginCheckLocked()
	c.mu.Unlock()
	if run {
		c.runCheck(ctx)
	}
	return c.State()
}

func (c *Controller) beginCheckLocked() bool {
	// Leave an in-flight download alone, and let one check finish before another starts.
	if c.snapshot.Status == StatusDownloading || c.checking {
		return false
	}
	if c.snapshot.Status != StatusDownloaded {
		c.set(State{Status: StatusChecking})
	}
	c.checking = true
	return true
}

func (c *Controller) runCheck(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, feedTimeout)
	defer cancel()
	stopLink := context.AfterFunc(c.ctx, cancel)
	defer stopLink()

	rel, err := c.fetch(ctx)

	c.mu.Lock()
	c.checking = false
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	download := false
	switch {
	case err != nil:
		c.onErrorLocked(err.Error())
	case rel == nil:
		c.onNotAvailableLocked()
	default:
		download = c.onAvailableLocked(rel)
	}
	c.mu.Unlock()
	if download {
		c.tryDownload()
	}
}

// SetAutoUpdate stores the auto-update preference and returns the value in effect. Turning it on
// checks again, so an update already available starts downloading. Turning it off drops a deferred
// download and its stale "will download once you're not recording" flag; a downloaded update stays
// installable either way.
func (c *Controller) SetAutoUpdate(on bool) bool {
	applied := c.prefs.SetAutoUpdate(on)
	if applied {
		c.goWork(func(ctx context.Context) { c.Check(ctx) })
		return applied
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapshot.Status == StatusAvailable {
		c.clearRetryLocked()
		if !c.fallBackToStagedLocked() && (c.snapshot.Recording || c.snapshot.Unreachable) {
			c.set(c.snapshot.plain())
		}
	}
	return applied
}

// fallBackToStagedLocked makes a staged installer the update again when the newer release that was
// about to replace it won't be downloaded after all. Left showing the newer one as available, the
// window would have no install button, and nothing would ever install the installer already on disk.
func (c *Controller) fallBackToStagedLocked() bool {
	if c.staged == nil {
		return false
	}
	c.set(c.stagedState())
	c.armIdleCheckLocked()
	return true
}

// InstallNow installs the downloaded update (the window's "Restart to update"). It asks the gate
// first: while a match is recording, or the recorder isn't answering, it refuses and flags why in the
// state, then keeps polling so the flag clears once the gate does. It never installs on its own after
// a refusal; the user clicks again.
func (c *Controller) InstallNow() {
	c.install(installManual)
}

// InstallAborted tells the controller an install it handed off did not go ahead after all, for
// example the app never quit. The update stays installable and the unattended watch resumes.
// Install returning an error is told apart: that installer wouldn't start (installDidNotStart).
func (c *Controller) InstallAborted(reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.installing = false
	c.log.Warn("update: the install did not go ahead, staying installable", "reason", reason)
	if c.relaunch != nil {
		c.relaunch.Clear()
	}
	if c.snapshot.Status == StatusDownloaded {
		c.set(c.snapshot.plain())
		c.idleStreak = 0
		c.armIdleCheckLocked()
	}
}

func (c *Controller) install(mode installMode) {
	c.mu.Lock()
	if c.installing || c.snapshot.Status != StatusDownloaded || c.staged == nil {
		c.mu.Unlock()
		return
	}
	// Latched before the checks, so two near-simultaneous clicks can't both pass them.
	c.installing = true
	st := *c.staged
	c.mu.Unlock()

	// The file first and the gate second. Hashing the installer takes seconds, and the gate's answer
	// has to be fresh when the app quits: asked first, a match could go live while the file was read.
	if err := c.verify(st.path, st.sha256); err != nil {
		c.mu.Lock()
		c.installing = false
		c.log.Warn("update: the downloaded installer no longer verifies; not installing", "path", st.path, "err", err)
		_ = os.Remove(st.path)
		if c.staged != nil && c.staged.path == st.path {
			c.staged = nil
		}
		if c.snapshot.Status == StatusDownloaded {
			c.set(State{Status: StatusError, Error: "The downloaded update is damaged or missing. Check for updates to download it again."})
		}
		c.mu.Unlock()
		return
	}

	busy, ok := c.gate()

	c.mu.Lock()
	if !ok {
		// An unknown gate is busy. Release the latch so the button stays clickable.
		c.installing = false
		c.log.Warn("update: the recording gate failed; not installing")
		c.mu.Unlock()
		return
	}
	if c.staged == nil || c.staged.path != st.path || c.snapshot.Status != StatusDownloaded {
		// A newer download replaced the installer while this one was being checked.
		c.installing = false
		c.mu.Unlock()
		return
	}
	if busy != NotBusy {
		c.installing = false
		if mode == installAuto {
			// The idle probe said idle moments ago and something started since. Nobody asked for
			// this install, so no deferral copy: just keep watching.
			c.log.Info("update: unattended install held back, the recorder became busy")
			c.idleStreak = 0
			c.mu.Unlock()
			return
		}
		unreachable := busy == BusyUnreachable
		if unreachable {
			c.log.Info("update: install requested but the recorder is not responding; deferring")
		} else {
			c.log.Info("update: install requested while recording; deferring")
		}
		c.setDeferredLocked(unreachable)
		c.clearRetryLocked()
		c.cancelRetry = c.schedule(c.busyRetry, c.clearInstallDeferral)
		c.mu.Unlock()
		return
	}
	c.clearIdleCheckLocked()
	if mode == installAuto {
		c.log.Info("update: idle in the tray; installing the downloaded update unattended", "version", st.version)
	} else {
		c.log.Info("update: installing the downloaded update", "version", st.version)
	}
	c.mu.Unlock()

	if mode == installAuto && c.relaunch != nil {
		c.relaunch.MarkHidden()
	}
	if err := c.installFn(st.path); err != nil {
		c.installDidNotStart(st.path, err)
	}
}

// installDidNotStart takes an installer Install couldn't start. The update stays installable, the
// card says what failed, and the unattended watch stops until a newer download replaces it.
func (c *Controller) installDidNotStart(path string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.installing = false
	c.log.Warn("update: the installer didn't start; it won't be tried again unattended", "path", path, "err", err)
	if c.relaunch != nil {
		c.relaunch.Clear()
	}
	if c.staged == nil || c.staged.path != path {
		// A newer download replaced it meanwhile, and that one hasn't failed.
		return
	}
	c.wontStart = &startFailure{path: path, message: startFailureMessage(err)}
	c.clearIdleCheckLocked()
	if c.snapshot.Status == StatusDownloaded {
		c.set(c.stagedState())
	}
}

// startFailureMessage says in plain words that the installer wouldn't start. Windows' own text for
// the error, where there is one, says why ("Access is denied.", "This program is blocked by group
// policy."); the rest of the error is file paths.
func startFailureMessage(err error) string {
	reason := err.Error()
	var errno syscall.Errno
	if errors.As(err, &errno) {
		reason = errno.Error()
	}
	return "The installer wouldn't start, so the update wasn't installed. Antivirus or a security setting may be blocking it. " +
		"Restart to update tries again; it won't install on its own until a newer version downloads. What went wrong: " + reason
}

// stagedWontStartLocked reports that the staged installer is one Install couldn't start.
func (c *Controller) stagedWontStartLocked() bool {
	return c.staged != nil && c.wontStart != nil && c.wontStart.path == c.staged.path
}

// clearInstallDeferral polls the gate while an install is deferred, and drops the flag once it
// clears. It does not install.
func (c *Controller) clearInstallDeferral() {
	c.mu.Lock()
	if c.snapshot.Status != StatusDownloaded {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	busy, _ := c.gate()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapshot.Status != StatusDownloaded {
		return
	}
	if busy != NotBusy {
		c.cancelRetry = c.schedule(c.busyRetry, c.clearInstallDeferral)
		return
	}
	if c.snapshot.Recording || c.snapshot.Unreachable {
		c.set(c.snapshot.plain())
	}
}

// onAvailableLocked takes a release newer than the running app and reports whether to download it.
func (c *Controller) onAvailableLocked(rel *release) bool {
	enabled := c.prefs.AutoUpdate()
	if c.snapshot.Status == StatusDownloaded && c.staged != nil {
		// A re-check of a staged update.
		if rel.Version == c.staged.version {
			c.log.Info("update: the staged installer is still the latest", "version", rel.Version)
			return false
		}
		if !versionNewer(rel.Version, c.staged.version) {
			c.log.Info("update: the feed's release is not newer than the staged one; keeping it", "feed", rel.Version, "staged", c.staged.version)
			return false
		}
		if !enabled {
			c.log.Info("update: a newer release is out, but auto-update is off; keeping the staged one", "version", rel.Version, "staged", c.staged.version)
			return false
		}
		c.log.Info("update: a newer release supersedes the staged one; downloading it", "version", rel.Version, "staged", c.staged.version)
		c.clearIdleCheckLocked()
	} else {
		c.log.Info("update: available", "version", rel.Version)
	}
	c.available = rel
	c.set(State{Status: StatusAvailable, Version: rel.Version, NotesURL: ReleaseNotesURL(c.owner, c.repo, rel.Version)})
	// With the preference off the update stays available, so the window can offer it without
	// pulling the installer in the background.
	return enabled
}

func (c *Controller) onNotAvailableLocked() {
	// A staged installer stays installable even if the feed stops listing it.
	if c.snapshot.Status == StatusDownloaded {
		return
	}
	c.set(State{Status: StatusNotAvailable})
}

func (c *Controller) onErrorLocked(message string) {
	c.downloading = false
	c.log.Warn("update: error", "err", message)
	// A staged installer survives a later error, so Restart stays on offer.
	if c.snapshot.Status == StatusDownloaded {
		return
	}
	if c.staged != nil {
		// The check or download of a newer release failed; the staged installer is still on disk.
		c.log.Info("update: keeping the staged installer installable", "version", c.staged.version)
		c.set(c.stagedState())
		c.idleStreak = 0
		c.armIdleCheckLocked()
		return
	}
	c.set(State{Status: StatusError, Error: message})
}

func (c *Controller) onDownloadProgress(percent int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Late progress after a terminal state is ignored.
	if c.snapshot.Status != StatusDownloading || c.snapshot.Percent == percent {
		return
	}
	next := c.snapshot
	next.Percent = percent
	c.set(next)
}

func (c *Controller) onDownloadedLocked(version, path, sha256 string) {
	c.downloading = false
	c.clearRetryLocked()
	c.log.Info("update: downloaded", "version", version, "path", path)
	// A fresh installer, even at the same path, gets its own tries.
	c.wontStart = nil
	c.staged = &staged{version: version, notesURL: c.snapshot.NotesURL, path: path, sha256: sha256}
	c.set(c.stagedState())
	// Start watching for a quiet moment to install unattended.
	c.downloadedAt = c.now()
	c.idleStreak = 0
	c.armIdleCheckLocked()
}

func (c *Controller) stagedState() State {
	if c.staged == nil {
		return State{Status: StatusDownloaded}
	}
	state := State{Status: StatusDownloaded, Version: c.staged.version, NotesURL: c.staged.notesURL}
	if c.stagedWontStartLocked() {
		state.Error = c.wontStart.message
	}
	return state
}

// tryDownload downloads the available update, deferring and retrying while the gate is busy.
func (c *Controller) tryDownload() {
	c.mu.Lock()
	if c.downloading || c.snapshot.Status != StatusAvailable {
		c.mu.Unlock()
		return
	}
	// The preference is read here too, not only when the update turned up: a retry armed while
	// recording could otherwise fire after the user turned auto-update off.
	if !c.prefs.AutoUpdate() {
		c.clearRetryLocked()
		c.fallBackToStagedLocked()
		c.mu.Unlock()
		return
	}
	// Claimed before asking the gate, so two callers can't both start a download.
	c.downloading = true
	c.mu.Unlock()

	busy, _ := c.gate()

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.prefs.AutoUpdate() || c.snapshot.Status != StatusAvailable {
		c.downloading = false
		c.clearRetryLocked()
		if c.snapshot.Status == StatusAvailable {
			c.fallBackToStagedLocked()
		}
		return
	}
	if busy != NotBusy {
		c.downloading = false
		unreachable := busy == BusyUnreachable
		if unreachable {
			c.log.Info("update: available but the recorder is not responding; deferring the download")
		} else {
			c.log.Info("update: available but recording; deferring the download")
		}
		c.setDeferredLocked(unreachable)
		c.clearRetryLocked()
		c.cancelRetry = c.schedule(c.busyRetry, c.tryDownload)
		return
	}
	c.clearRetryLocked()
	c.set(State{Status: StatusDownloading, Percent: 0, Version: c.snapshot.Version, NotesURL: c.snapshot.NotesURL})
	c.startDownload(c.available)
}

// spawnDownload runs the download on the controller's context. Called with the lock held.
func (c *Controller) spawnDownload(rel *release) {
	c.goWorkLocked(func(ctx context.Context) {
		path, err := c.download(ctx, rel, c.onDownloadProgress)
		c.mu.Lock()
		defer c.mu.Unlock()
		if ctx.Err() != nil {
			c.downloading = false
			return
		}
		if err != nil {
			c.onErrorLocked(err.Error())
			return
		}
		c.onDownloadedLocked(rel.Version, path, rel.SHA256)
	})
}

// idleCheck is one tick of the unattended-install watch. It installs once the update has waited out
// the grace period and the app has been idle for enough ticks in a row; a Dota launch between ticks
// resets the streak. The preference being off pauses the watch without disarming it.
func (c *Controller) idleCheck() {
	c.mu.Lock()
	c.cancelIdleCheck = nil
	if c.snapshot.Status != StatusDownloaded || c.installing || c.stagedWontStartLocked() {
		c.mu.Unlock()
		return
	}
	if !c.prefs.AutoUpdate() {
		c.idleStreak = 0
		c.armIdleCheckLocked()
		c.mu.Unlock()
		return
	}
	if c.now().Sub(c.downloadedAt) < c.grace {
		c.armIdleCheckLocked()
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	idle := c.probeIdle()

	c.mu.Lock()
	// A manual install or an error may have landed meanwhile.
	if c.snapshot.Status != StatusDownloaded || c.installing {
		c.mu.Unlock()
		return
	}
	if idle {
		c.idleStreak++
	} else {
		c.idleStreak = 0
	}
	if c.idleStreak < c.idleRequired {
		c.armIdleCheckLocked()
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.install(installAuto)

	c.mu.Lock()
	defer c.mu.Unlock()
	// Still here with the latch released: the gate held the install back. Keep watching.
	if !c.installing && c.snapshot.Status == StatusDownloaded {
		c.armIdleCheckLocked()
	}
}

// gate asks the recording gate. ok is false when the gate itself failed, which counts as unreachable.
func (c *Controller) gate() (busy Busy, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Warn("update: the recording gate panicked", "panic", r)
			busy, ok = BusyUnreachable, false
		}
	}()
	switch b := c.busyFn(c.ctx); b {
	case NotBusy, BusyRecording, BusyUnreachable:
		return b, true
	default:
		return BusyUnreachable, true
	}
}

// probeIdle asks whether the app is idle in the tray. A failed probe is not idle.
func (c *Controller) probeIdle() (idle bool) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Warn("update: the idle probe panicked", "panic", r)
			idle = false
		}
	}()
	return c.idleFn(c.ctx)
}

// armIdleCheckLocked arms the next tick of the unattended watch, unless the staged installer is one
// that wouldn't start.
func (c *Controller) armIdleCheckLocked() {
	c.clearIdleCheckLocked()
	if c.stagedWontStartLocked() {
		return
	}
	c.cancelIdleCheck = c.schedule(c.idleEvery, c.idleCheck)
}

func (c *Controller) clearIdleCheckLocked() {
	if c.cancelIdleCheck != nil {
		c.cancelIdleCheck()
		c.cancelIdleCheck = nil
	}
}

// armCheckLocked arms a check after d. When it fires it re-arms at the periodic cadence and checks,
// if the preference allows: background checks respect it, the manual Check doesn't.
func (c *Controller) armCheckLocked(d time.Duration) {
	if c.cancelCheck != nil {
		c.cancelCheck()
	}
	c.cancelCheck = c.schedule(d, func() {
		c.mu.Lock()
		c.armCheckLocked(c.checkEvery)
		c.mu.Unlock()
		if c.prefs.AutoUpdate() {
			c.Check(c.ctx)
		}
	})
}

func (c *Controller) clearRetryLocked() {
	if c.cancelRetry != nil {
		c.cancelRetry()
		c.cancelRetry = nil
	}
}

// setDeferredLocked re-emits the state with exactly one deferral flag set.
func (c *Controller) setDeferredLocked(unreachable bool) {
	next := c.snapshot.plain()
	if unreachable {
		next.Unreachable = true
	} else {
		next.Recording = true
	}
	c.set(next)
}

func (c *Controller) set(next State) {
	c.snapshot = next
	if c.onState != nil {
		c.onState(next)
	}
}

// schedule runs fn after d on the controller's timer, unless Run has ended by then. Called with the
// lock held.
func (c *Controller) schedule(d time.Duration, fn func()) func() {
	if c.stopped {
		return func() {}
	}
	return c.afterFunc(d, func() {
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			return
		}
		c.wg.Add(1)
		c.mu.Unlock()
		defer c.wg.Done()
		fn()
	})
}

func (c *Controller) goWork(fn func(ctx context.Context)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.goWorkLocked(fn)
}

func (c *Controller) goWorkLocked(fn func(ctx context.Context)) {
	if c.stopped {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		fn(c.ctx)
	}()
}

// removeStaleInstallers deletes installers for versions no newer than the running one: they were
// installed, or are older than what is.
func (c *Controller) removeStaleInstallers() {
	entries, err := os.ReadDir(c.downloadDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), partialSuffix)
		if e.IsDir() || !strings.HasPrefix(name, installerPrefix) || !strings.HasSuffix(name, installerSuffix) {
			continue
		}
		v, err := parseSemver(strings.TrimSuffix(strings.TrimPrefix(name, installerPrefix), installerSuffix))
		if err != nil || v.compare(c.current) > 0 {
			continue
		}
		if err := os.Remove(filepath.Join(c.downloadDir, e.Name())); err == nil {
			c.log.Info("update: removed an installer that is already installed", "file", e.Name())
		}
	}
}

// versionNewer reports whether a is a higher version than b. Unparseable versions are never newer.
func versionNewer(a, b string) bool {
	va, errA := parseSemver(a)
	vb, errB := parseSemver(b)
	return errA == nil && errB == nil && va.compare(vb) > 0
}
