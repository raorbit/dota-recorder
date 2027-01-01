package obs

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const (
	requestTimeout = 5 * time.Second

	// readinessTimeout bounds the probes made under the state machine's lock, which also gates arm,
	// finalize and the watchdog. A connected but wedged OBS must degrade fast to "not ready" and retry
	// on the next frame rather than stall all of that for a chain of 5-second calls.
	readinessTimeout = time.Second

	// startConfirmTimeout is how long OBS gets to confirm a recording it accepted. A cold NVENC start
	// was measured landing at about 8 s, so this leaves room while still bounding a wedged OBS.
	startConfirmTimeout = 15 * time.Second

	// stopConfirmTimeout is how long one start attempt waits for OBS to report the previous recording's
	// OUTPUT_STOPPED. OBS answers StopRecord at once but closes the file later, about 0.6 s in live runs
	// for files from 0.4 to 2.2 GB, and rejects a StartRecord sent in between. It's kept short because
	// the wait holds the state machine's lock and this one, which the stop button, the silence watchdog
	// and the reconnect tick all need. An attempt that runs out sends nothing and fails, so the state
	// machine stays idle and the next frame waits again.
	stopConfirmTimeout = 2 * time.Second

	// stopGiveUp is how long after a stop the starts keep waiting for its OUTPUT_STOPPED before sending
	// StartRecord without it. A slow close gets this long, and past it the event is taken as lost, since
	// a lost event must not end recording for good. OBS still rejects the StartRecord if it is in fact
	// recording, and the next attempt's corrective stop deals with that.
	stopGiveUp = 15 * time.Second

	// stopSettle is the gap kept between OUTPUT_STOPPED and the next StartRecord, for the failure
	// described on awaitOutputIdle. It's a margin picked from a handful of runs, not a figure OBS
	// documents.
	stopSettle = 200 * time.Millisecond

	// audioIdleReleaseMS is how long after the last attach the captures stay while nothing records. A
	// start that isn't ready re-attaches on every frame, so this only runs out once no match is arming.
	audioIdleReleaseMS = 30_000

	// audioAttachRetry spaces the attaches after one that failed. Starts retry on every frame at 10 Hz,
	// and a reconcile OBS rejects fails within milliseconds, so without it each frame would log the
	// failure again and hold the state machine's lock for another round of requests.
	audioAttachRetry = 5 * time.Second

	// supportedRPCVersion is the obs-websocket protocol this app speaks.
	supportedRPCVersion = 1

	renderProbeWidth      = 64
	renderProbeHeight     = 36
	renderProbeTempPrefix = "dotarec-render-probe-"
)

// errStillStopping fails a start attempt that sent nothing because OBS hasn't finished the stop
// before it. It deliberately doesn't wrap fsm.ErrStartNotConfirmed, which would restart a healthy OBS.
var errStillStopping = errors.New("OBS is still closing the previous recording")

// sceneSetup is what the Controller needs from the scene configurer.
type sceneSetup interface {
	EnsureSceneReady(c client, attachAudio bool) (audioApplied bool, err error)
	ReconcileAudioInputs(c client, attach bool) error
}

type clientRef struct {
	client client
}

// Controller drives OBS over obs-websocket. Connect, disconnect, start and stop share mu, so a
// reconnect tick can't replace the client in the middle of a start that is waiting for OUTPUT_STOPPED
// or OUTPUT_STARTED. That's safe to hold across the waits because the socket reader never takes mu: it
// only flips health flags and wakes the waiter.
type Controller struct {
	settings *settings.Store
	health   *Health
	events   *Events
	scene    sceneSetup
	dial     dialFunc
	clock    clock.Source
	log      *slog.Logger

	startConfirmWait time.Duration
	stopConfirmWait  time.Duration
	stopGiveUpAfter  time.Duration
	stopSettleFor    time.Duration

	// closing is closed when shutdown begins, so a start waiting out the previous stop gives up rather
	// than hold Close behind it.
	closing     chan struct{}
	closingOnce sync.Once

	mu           sync.Mutex
	current      atomic.Pointer[clientRef]
	audioApplied *bool // guarded by mu: the audio state on this connection, nil when unknown
	// audioRetryAtNanos is guarded by mu: before it, an attach that failed isn't tried again.
	audioRetryAtNanos int64

	// epoch counts the connections made. It's read without mu, because the state machine compares it
	// under its own lock and must not wait behind a start.
	epoch atomic.Uint64

	// exits counts the OBS processes that ended on their own, as the supervisor saw them, so a start
	// can tell that the OBS it went to died during its wait. Written without mu, which the start holds.
	exits atomic.Uint64

	audioWanted        atomic.Bool
	audioWantedAtNanos atomic.Int64
}

// ControllerOptions wires a Controller.
type ControllerOptions struct {
	Settings *settings.Store
	Health   *Health
	Events   *Events
	Scene    *SceneConfigurer
	Clock    clock.Source
	Logger   *slog.Logger
}

// NewController returns a Controller that connects with goobs. Nothing connects until asked, so OBS
// not running at boot is unremarkable.
func NewController(opts ControllerOptions) *Controller {
	dial := func(cfg connectConfig) (client, error) {
		return dialGoobs(cfg, libraryResponseTimeout, opts.Logger)
	}
	return newController(opts.Settings, opts.Health, opts.Events, opts.Scene, dial, opts.Clock, opts.Logger)
}

func newController(store *settings.Store, health *Health, events *Events, scene sceneSetup, dial dialFunc, clk clock.Source, logger *slog.Logger) *Controller {
	return &Controller{settings: store, health: health, events: events, scene: scene, dial: dial, clock: clk, log: logger,
		startConfirmWait: startConfirmTimeout, stopConfirmWait: stopConfirmTimeout, stopGiveUpAfter: stopGiveUp, stopSettleFor: stopSettle,
		closing: make(chan struct{})}
}

var _ fsm.Recorder = (*Controller)(nil)

func (c *Controller) client() client {
	if ref := c.current.Load(); ref != nil {
		return ref.client
	}
	return nil
}

func (c *Controller) setClient(cl client) {
	if cl == nil {
		c.current.Store(nil)
		return
	}
	c.current.Store(&clientRef{client: cl})
}

// connectedClient returns the live client, or nil when OBS isn't connected.
func (c *Controller) connectedClient() client {
	if !c.health.IsConnected() {
		return nil
	}
	return c.client()
}

// ReconcileAudioOnDemand applies edited audio sources to a live OBS without a reconnect. Between
// matches the captures are detached, so an edit there only needs persisting.
func (c *Controller) ReconcileAudioOnDemand() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.health.IsConnected() {
		c.log.Debug("obs: not connected, skipping the audio reconcile")
		return
	}
	cl := c.client()
	if cl == nil {
		return
	}
	attach := c.audioWanted.Load()
	c.setAudioApplied(attach, c.scene.ReconcileAudioInputs(cl, attach) == nil)
}

// setAudioApplied records what a reconcile left. One that failed leaves the state unknown, so the next
// attach reconciles again instead of taking the captures as there. mu is held.
func (c *Controller) setAudioApplied(attach, ok bool) {
	if !ok {
		c.audioApplied = nil
		return
	}
	c.audioApplied = &attach
}

// ConfigureScene sets up the recorder scene on a fresh connection.
func (c *Controller) ConfigureScene() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cl := c.client()
	if cl == nil {
		return nil
	}
	attach := c.audioWanted.Load()
	audioOK, err := c.scene.EnsureSceneReady(cl, attach)
	if err != nil {
		return err
	}
	c.setAudioApplied(attach, audioOK)
	return nil
}

// AttachAudio adds the audio captures ahead of a recording. It's a no-op on the start retries that
// come at 10 Hz, and one that failed is tried again on a later frame.
func (c *Controller) AttachAudio() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Nanos()
	c.audioWantedAtNanos.Store(now)
	c.audioWanted.Store(true)
	if c.audioApplied != nil && *c.audioApplied {
		return
	}
	if now < c.audioRetryAtNanos {
		return
	}
	cl := c.connectedClient()
	if cl == nil {
		return // the next connect's scene setup attaches it
	}
	if err := c.scene.ReconcileAudioInputs(cl, true); err != nil {
		c.audioApplied = nil
		c.audioRetryAtNanos = now + int64(audioAttachRetry)
		c.log.Warn("obs: could not attach the audio captures, trying again shortly", "err", err)
		return
	}
	applied := true
	c.audioApplied = &applied
	c.log.Info("obs: attached the audio captures for recording")
}

// DetachIdleAudio removes the captures once nothing has asked for them for a while.
func (c *Controller) DetachIdleAudio() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.audioWanted.Load() || c.clock.Nanos()-c.audioWantedAtNanos.Load() < audioIdleReleaseMS*1_000_000 {
		return
	}
	c.audioWanted.Store(false)
	cl := c.connectedClient()
	if cl == nil {
		c.audioApplied = nil // the next connect's scene setup leaves it detached
		return
	}
	if err := c.scene.ReconcileAudioInputs(cl, false); err != nil {
		c.audioApplied = nil
		return
	}
	applied := false
	c.audioApplied = &applied
	c.log.Info("obs: released the audio captures, no match is recording")
}

// connect replaces any prior connection with one built from the current settings. mu is held.
func (c *Controller) connect() error {
	c.disconnectQuietly()

	s := c.settings.Get()
	var self atomic.Pointer[client]
	cl, err := c.dial(connectConfig{
		Address:       net.JoinHostPort(s.OBSHost, strconv.Itoa(s.OBSPort)),
		Password:      s.OBSPassword,
		OnRecordState: c.events.HandleRecordState,
		OnLost: func() {
			// A session being replaced reports its loss too, and must not mark the new one down.
			if p := self.Load(); p != nil && *p == c.client() {
				c.onConnectionLost()
			}
		},
	})
	if err != nil {
		return err
	}
	self.Store(&cl)
	c.setClient(cl)
	c.epoch.Add(1)
	c.audioApplied = nil // a new connection, maybe a new OBS, has nothing applied yet
	c.audioRetryAtNanos = 0
	c.events.Reset()
	c.events.cancelExpectedStop() // a stop sent on the old connection reports nothing on this one
	return nil
}

// ConnectionEpoch counts the connections made, so the state machine can tell that the connection a
// recording was confirmed on has since been replaced.
func (c *Controller) ConnectionEpoch() uint64 {
	return c.epoch.Load()
}

// NoteOBSExited is told when the OBS process ends without a stop request: a crash, or the healer
// ending it. It runs before the supervisor relaunches OBS. A start waiting for OBS to confirm stops
// waiting, since an OBS that is gone confirms nothing, and reports that its OBS exited, so the state
// machine neither heals the relaunch nor waits out the rest of the 15 seconds before it switches the
// encoder for it.
func (c *Controller) NoteOBSExited() {
	c.exits.Add(1)
	c.events.abandonConfirmWait()
}

// EnsureConnected makes sure there is a live, protocol-checked connection, and never fails loudly on
// a down OBS.
func (c *Controller) EnsureConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.health.IsConnected() && c.client() != nil {
		return true
	}
	if err := c.connect(); err != nil {
		c.log.Debug("obs: not reachable, staying disconnected", "err", err)
		c.disconnectQuietly()
		c.health.SetConnected(false)
		return false
	}
	if err := c.verifyProtocol(); err != nil {
		c.log.Warn("obs: handshake rejected", "err", err)
		c.disconnectQuietly()
		c.health.SetConnected(false)
		return false
	}
	c.health.SetConnected(true)
	c.refreshSceneActive(requestTimeout)
	c.refreshRecordingActive()
	c.log.Info("obs: connected", "host", c.settings.Get().OBSHost, "port", c.settings.Get().OBSPort)
	return true
}

// verifyProtocol confirms the server speaks v5, so an old OBS that merely accepted the socket gives a
// clear message rather than a cryptic failure later.
func (c *Controller) verifyProtocol() error {
	cl := c.client()
	if cl == nil {
		return errors.New("the connection went away during the handshake")
	}
	version, err := cl.GetVersion(requestTimeout)
	if err != nil {
		return fmt.Errorf("OBS did not answer GetVersion; it may be an old obs-websocket: %w", err)
	}
	if version.RPCVersion != supportedRPCVersion {
		return fmt.Errorf("obs-websocket protocol mismatch: OBS reports rpcVersion %d (%s) but this app speaks v%d",
			version.RPCVersion, version.WebSocketVersion, supportedRPCVersion)
	}
	return nil
}

// IsReady proves a scene and an audio source are configured, not that pixels are non-black, which
// still catches the common "green GSI, OBS records nothing" failure before arming.
func (c *Controller) IsReady() bool {
	if !c.health.IsConnected() {
		return false
	}
	cl := c.client()
	if cl == nil {
		return false
	}
	if !c.refreshSceneActive(readinessTimeout) {
		return false
	}
	// Only gate on audio when a source will really yield a live track. An empty, muted-only or
	// unconfigured list is a choice to record video only, and gating there would disable all recording.
	return !c.expectsLiveAudio() || c.hasLiveAudio(cl)
}

func (c *Controller) expectsLiveAudio() bool {
	for _, source := range c.settings.Get().AudioSources {
		if kindToOBSKind(source.Kind) != "" && isEffectiveSource(source) && !source.Muted {
			return true
		}
	}
	return false
}

// hasLiveAudio scans every owned input and passes on any live one. GetInputList's order is unspecified,
// so probing only the first would fail a valid config whenever a muted input, one that was switched off
// and OBS didn't remove, sorted ahead of the unmuted one.
func (c *Controller) hasLiveAudio(cl client) bool {
	inputs, err := cl.GetInputList(readinessTimeout)
	if err != nil {
		return false
	}
	for _, input := range inputs {
		if !strings.HasPrefix(input.Name, ownedPrefix) {
			continue
		}
		if muted, err := cl.GetInputMute(input.Name, readinessTimeout); err == nil && !muted {
			return true
		}
	}
	return false
}

// IsRecording reports OBS's record output as last known.
func (c *Controller) IsRecording() bool {
	return c.health.IsRecording()
}

// IsRenderBroken screenshots the program scene at a token size. A healthy OBS always renders its
// scene, black if the game isn't hooked, so a refused screenshot means its renderer is gone. No
// connection, no scene or any other failure reports not broken, so only a positive refusal can ever
// lead to a restart.
func (c *Controller) IsRenderBroken() bool {
	cl := c.connectedClient()
	if cl == nil {
		return false
	}
	outcome, _, err := screenshotProgramScene(cl, renderProbeTempPrefix, "png", renderProbeWidth, renderProbeHeight, readinessTimeout, nil)
	if err != nil {
		c.log.Debug("obs: render probe failed", "err", err)
		return false
	}
	return outcome == shotRefused
}

// StartRecording blocks until OBS confirms OUTPUT_STARTED.
func (c *Controller) StartRecording() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Read first, so an OBS that exits at any point of this start counts as gone by its end. Nothing is
	// relaunched before the exit is noted, so an OBS that accepts this start is never one that exited
	// earlier.
	exitsBefore := c.exits.Load()
	// Without this the second match on a connection would anchor on the first's start.
	c.events.Reset()
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	c.events.ClearRecordConfirmation()

	// A stop that timed out while OBS kept recording leaves recording set, and OBS would reject this
	// start, silently breaking this and every later match.
	if c.health.IsRecording() {
		c.log.Warn("obs: still flagged as recording at StartRecord, issuing a corrective StopRecord")
		c.events.expectStopped()
		_, stopErr := cl.StopRecord(requestTimeout)
		switch {
		case stopErr == nil:
			// Stopped, and the wait below holds the start until OBS has closed the file.
			c.health.SetRecording(false)
		case !c.health.IsRecording():
			// Its STOPPED may have landed before the wait was armed, so there is nothing to wait for.
			c.events.cancelExpectedStop()
			c.log.Info("obs: the corrective stop found no active output, proceeding")
		default:
			c.events.cancelExpectedStop()
			// Keep the flag, so the next match retries this instead of skipping it forever.
			return fmt.Errorf("corrective StopRecord before StartRecord failed: %w", stopErr)
		}
	}

	// A recording that follows another straight away (a roll to the next match, a manual stop
	// mid-match, the corrective stop above) gets here while OBS is still closing the previous file, and
	// a StartRecord sent then is rejected at best.
	if err := c.awaitPreviousStop(); err != nil {
		return err
	}

	if err := cl.StartRecord(requestTimeout); err != nil {
		return fmt.Errorf("OBS StartRecord failed: %w", err)
	}
	// Success so far only means OBS accepted the request. Frames are real at OUTPUT_STARTED.
	if _, confirmed := c.events.AwaitRecordConfirmed(c.startConfirmWait); !confirmed {
		if c.exits.Load() != exitsBefore {
			// Its output died with it, so there is nothing to stop, and a request over the dead socket
			// would only hold the lock longer.
			c.log.Warn("obs: the OBS that accepted StartRecord exited before confirming it")
			return fmt.Errorf("%w: %w", fsm.ErrStartNotConfirmed, fsm.ErrOBSExitedDuringStart)
		}
		c.log.Warn("obs: StartRecord was accepted but never confirmed; stopping", "timeout", c.startConfirmWait)
		c.stopQuietly(cl)
		return fmt.Errorf("%w within %v", fsm.ErrStartNotConfirmed, c.startConfirmWait)
	}
	c.log.Info("obs: recording confirmed started")
	return nil
}

// stopQuietly cleans up a start that was never confirmed. On any failure the flag is left, so the next
// match's corrective stop fires.
func (c *Controller) stopQuietly(cl client) {
	// Armed like any other stop: when the healer declines to restart OBS, the next frame starts again
	// on this same connection and must wait this stop out too.
	c.events.expectStopped()
	if _, err := cl.StopRecord(requestTimeout); err == nil {
		c.health.SetRecording(false)
		return
	}
	c.events.cancelExpectedStop()
}

// awaitPreviousStop holds a start until OBS has finished the stop before it. mu is held, which is safe
// because the socket reader that delivers OUTPUT_STOPPED never takes it. errStillStopping is not a
// start that went unconfirmed: nothing was sent, so the state machine just stays idle and the next
// frame waits on the same stop.
func (c *Controller) awaitPreviousStop() error {
	switch c.events.awaitOutputIdle(c.stopConfirmWait, c.stopSettleFor, c.closing) {
	case outputWaitCancelled:
		return errors.New("shutting down while OBS finished the previous recording")
	case outputStillStopping:
		waited := c.events.stopExpectedFor()
		if waited < c.stopGiveUpAfter {
			// Sending nothing matters: retrying StartRecord frame after frame is what lands one on the
			// instant the stop completes.
			return errStillStopping
		}
		c.log.Warn("obs: OBS has not reported the previous recording stopped, sending StartRecord anyway", "since_stop", waited)
		c.events.cancelExpectedStop()
	}
	return nil
}

// StopRecording returns the saved file's path, from the response or, failing that, the STOPPED event.
func (c *Controller) StopRecording() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	cl, err := c.requireClient()
	if err != nil {
		return "", err
	}
	// The answer only means OBS took the request, and it is still closing the file. A start that
	// follows at once waits for its OUTPUT_STOPPED.
	c.events.expectStopped()
	path, err := cl.StopRecord(requestTimeout)
	if err != nil {
		c.events.cancelExpectedStop()
		return "", fmt.Errorf("OBS StopRecord failed: %w", err)
	}
	if strings.TrimSpace(path) == "" {
		path = c.events.LastStoppedOutputPath()
	}
	c.health.SetRecording(false)
	c.log.Info("obs: StopRecord saved the file", "path", path)
	return path, nil
}

// LastStoppedOutputPath is the file of a recording OBS already stopped on its own. An output that
// ended unheard, because its OBS crashed or the socket was down, has no STOPPED to name it, and the
// reconnect that found it gone reset the events. Once OBS no longer reports recording, the file the
// output started writing is that recording's, so it's the fallback.
func (c *Controller) LastStoppedOutputPath() string {
	if path := c.events.LastStoppedOutputPath(); path != "" {
		return path
	}
	if c.health.IsRecording() {
		return ""
	}
	return c.events.StartedOutputPath()
}

// RecordConfirmedWallMillis is when OBS confirmed the current or latest recording.
func (c *Controller) RecordConfirmedWallMillis() (int64, bool) {
	return c.events.RecordConfirmedWallMillis()
}

func (c *Controller) refreshSceneActive(timeout time.Duration) bool {
	cl := c.client()
	if cl == nil {
		c.health.SetSceneActive(false)
		return false
	}
	name, err := cl.GetCurrentProgramScene(timeout)
	active := err == nil && strings.TrimSpace(name) != ""
	c.health.SetSceneActive(active)
	return active
}

// refreshRecordingActive re-syncs the recording flag from OBS on a connect, because a connection loss
// deliberately doesn't touch it. A failed answer leaves it as it was.
func (c *Controller) refreshRecordingActive() {
	cl := c.client()
	if cl == nil {
		return
	}
	status, err := cl.GetRecordStatus(requestTimeout)
	if err != nil {
		c.log.Debug("obs: record status refresh failed", "err", err)
		return
	}
	c.health.SetRecording(status.Active)
}

// ProbeRecordStatus is a live snapshot for the state machine. It uses the short budget, because the
// callers hold the state machine's lock, and it deliberately leaves the health flags alone.
func (c *Controller) ProbeRecordStatus() *fsm.RecordOutputStatus {
	if !c.health.IsConnected() {
		return nil
	}
	cl := c.client()
	if cl == nil {
		return nil
	}
	status, err := cl.GetRecordStatus(readinessTimeout)
	if err != nil {
		c.log.Debug("obs: record status probe failed", "err", err)
		return nil
	}
	duration, bytes := status.DurationMs, status.Bytes
	return &fsm.RecordOutputStatus{Active: status.Active, Paused: status.Paused, DurationMs: &duration, OutputBytes: &bytes}
}

func (c *Controller) requireClient() (client, error) {
	cl := c.client()
	if cl == nil || !c.health.IsConnected() {
		return nil, errors.New("OBS is not connected")
	}
	return cl, nil
}

// onConnectionLost leaves recording alone: OBS keeps recording across a socket blip, and clearing it
// here would make a finalize skip its retry and store the match with no video. The Manager clears it
// when the process itself exits.
func (c *Controller) onConnectionLost() {
	c.health.SetConnected(false)
	c.health.SetSceneActive(false)
	c.log.Info("obs: connection lost")
}

func (c *Controller) disconnectQuietly() {
	cl := c.client()
	c.setClient(nil)
	if cl != nil {
		cl.Close()
	}
}

// Close ends the connection, for shutdown.
func (c *Controller) Close() {
	// Before the lock, which a start waiting out the previous stop holds.
	c.closingOnce.Do(func() { close(c.closing) })
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disconnectQuietly()
	c.health.SetConnected(false)
}
