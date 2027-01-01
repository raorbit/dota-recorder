// Package fsm is the match state machine: it reads GSI frames and decides when to start and stop
// recording, tags the timeline, and keeps the journal that makes a recording survive a crash.
//
// Recording arms early, at hero selection or pre-game, so OBS's start latency can't clip the opening
// of the match. GAME_IN_PROGRESS is also a valid entry, for launching mid-match, gated on the player
// actually playing. POST_GAME, a while in the menu, the user's stop, or a forced finalize from the
// watchdog cuts the recording: thumbnail before stop, then the match row and its markers and pauses in
// one transaction. Unknown game states hold still, so the machine survives Dota client changes.
package fsm

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"sync"
	"sync/atomic"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	stateHeroSelection  = "DOTA_GAMERULES_STATE_HERO_SELECTION"
	stateStrategyTime   = "DOTA_GAMERULES_STATE_STRATEGY_TIME"
	statePreGame        = "DOTA_GAMERULES_STATE_PRE_GAME"
	stateGameInProgress = "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS"
	statePostGame       = "DOTA_GAMERULES_STATE_POST_GAME"

	// liveDurationClamp is the bound for live tagging, which has no final duration yet. Offsets are
	// naturally inside it, and finalize clamps them again to the real one.
	liveDurationClamp = math.MaxFloat64

	// orphanStopMaxAttempts bounds the retries for a stop that failed: one per watchdog tick, then
	// give up loudly.
	orphanStopMaxAttempts = 10

	// orphanStopFloorSlackMS is the allowance on the orphaned-stop duration floor. The abandoned
	// output never stopped, so its reported duration must have grown by about the monotonic time
	// elapsed. A ratchet alone is vacuous off a near-zero baseline: any active output passes it,
	// including one the user started by hand in the managed OBS window. The slack is kept tight,
	// because too small only falsely cancels and the file is adopted at next boot, while too large
	// lets a hand-started recording be cut.
	orphanStopFloorSlackMS = 5_000

	// outputFirstCheckMS is how old a recording must be before its output is judged: encoder warm-up.
	outputFirstCheckMS = 10_000

	// outputStallMS is how long OBS's byte count may stand still before a recording counts as stalled.
	outputStallMS = 15_000

	// outputDeadMS is how long OBS may write nothing before a recording counts as dead even though OBS
	// still renders. OBS counts every encoded packet, sound included, so only a recording that is paused
	// or dead stands still this long. It's longer than outputStallMS because nothing else confirms it.
	outputDeadMS = 30_000

	// renderProbeIntervalMS spaces the probes of whether OBS can render. Starts are retried on every
	// frame while a match waits to record, and a screenshot per frame is pointless.
	renderProbeIntervalMS = 5_000

	// menuLeaveMS is how long Dota may sit in its menu before the match it left counts as over. A
	// match left early sends no POST_GAME, and the menu keeps posting frames, so the silence watchdog
	// never trips. It leaves time to reconnect after a drop without splitting the recording. A later
	// rejoin records the rest as a part of its own.
	menuLeaveMS = 120_000

	// logEvery spaces repeated lines out at the 10 Hz feed: one a minute, after the first.
	logEvery = 600

	// unconfirmedRunsBeforeX264 is how many runs of OBS in a row may accept a start and never start it
	// before an auto-picked hardware encoder is switched to x264. The first one restarts OBS, which
	// clears a dialog left open or a lost renderer; a fresh OBS failing the same way points at the
	// encoder. So a run counts once however often it fails: while the healer refuses, since it spaces
	// restarts out, the same OBS fails again, which says nothing new. A video folder OBS can't record
	// into fails every run too. The fallback itself leaves the encoder alone while the folder is
	// missing or its drive has under 50 MB free, which OBS refuses before any encoder opens; a folder
	// that exists but can't be written to isn't told apart, and still counts toward x264.
	unconfirmedRunsBeforeX264 = 2
)

var background = context.Background()

// State is where the machine is in the recording lifecycle.
type State int32

const (
	StateIdle State = iota
	StateArmed
	StateRecording
	StateStopping
)

func (s State) String() string {
	switch s {
	case StateIdle:
		return "IDLE"
	case StateArmed:
		return "ARMED"
	case StateRecording:
		return "RECORDING"
	case StateStopping:
		return "STOPPING"
	}
	return fmt.Sprintf("State(%d)", int32(s))
}

// ErrStartNotConfirmed means OBS took StartRecord and then did nothing: its outputs are disabled by a
// dialog left open, or its renderer is gone, which a fresh OBS fixes, unlike a rejected request. Or it
// can't open its encoder, which a fresh OBS alone doesn't fix: once a second run of OBS fails this
// way, or the OBS that took the request crashed while it started the output (ErrOBSExitedDuringStart),
// the machine switches an auto-picked hardware encoder to x264 (see EncoderFallback). A video folder
// that is missing or full fails the same way, before OBS opens any encoder; the fallback leaves the
// encoder alone then.
var ErrStartNotConfirmed = errors.New("OBS accepted StartRecord but never confirmed OUTPUT_STARTED")

// ErrOBSExitedDuringStart comes wrapped with ErrStartNotConfirmed when the OBS that accepted the start
// exited before confirming it. It crashed while it started the output, which is where it opens the
// encoder: some drivers crash OBS there instead of failing the start.
var ErrOBSExitedDuringStart = errors.New("the OBS that accepted StartRecord exited before confirming it")

// RecordOutputStatus is a live snapshot of the record output. DurationMs and OutputBytes are nil when
// OBS omitted them.
type RecordOutputStatus struct {
	Active      bool
	Paused      bool
	DurationMs  *int64
	OutputBytes *int64
}

// Recorder is the machine's seam onto OBS. Nothing here may assume OBS is running.
type Recorder interface {
	// EnsureConnected reports whether OBS is connected and speaking obs-websocket v5, connecting if
	// needed. It never fails on a down OBS.
	EnsureConnected() bool
	// IsReady reports whether OBS has an active scene and a live audio source, the arm-time gate that
	// keeps a green GSI card from recording a black or silent file.
	IsReady() bool
	// IsRecording reports whether OBS believes a recording is active.
	IsRecording() bool
	// IsRenderBroken reports whether OBS is connected yet refuses to render its scene: a lost
	// graphics device. False whenever that can't be established.
	IsRenderBroken() bool
	// AttachAudio adds the audio captures ahead of a recording. Idle OBS holds none.
	AttachAudio()
	// DetachIdleAudio removes them once no start has asked for a while.
	DetachIdleAudio()
	// StartRecording blocks until OBS confirms OUTPUT_STARTED.
	StartRecording() error
	// StopRecording returns the saved file's path, blank if OBS reported none.
	StopRecording() (string, error)
	// LastStoppedOutputPath is the file of the current recording if OBS already stopped it on its own.
	LastStoppedOutputPath() string
	// RecordConfirmedWallMillis is when OBS confirmed the current recording, on the wall clock.
	RecordConfirmedWallMillis() (int64, bool)
	// ProbeRecordStatus asks OBS about the record output, or returns nil if it can't be asked.
	ProbeRecordStatus() *RecordOutputStatus
	// ConnectionEpoch counts the connections made to OBS. A recording confirmed under one epoch whose
	// output is inactive under a later one ended while nothing could hear it stop: most often its OBS
	// crashed and the app has since connected to the relaunch.
	ConnectionEpoch() uint64
}

// Thumbnailer grabs a match thumbnail. It has to run before the stop: after the scene goes idle the
// screenshot comes back black.
type Thumbnailer interface {
	CaptureCurrentScene(id string) (string, error)
}

// Restarter ends a wedged OBS so it comes back fresh, reporting whether it ended one.
type Restarter interface {
	RestartOBS(reason string) bool
}

// AutoClipper cuts highlight clips out of a recording that has just been saved. It decides for itself
// whether the user wants them, and it must not block: it runs on the frame that ended the match.
type AutoClipper interface {
	AutoClipRampages(ctx context.Context, matchRowID int64, killOffsetsS []float64, durationClampS float64)
}

// Publisher tells the UI about what happened.
type Publisher interface {
	Publish(event string, payload map[string]any)
}

type noPublisher struct{}

func (noPublisher) Publish(string, map[string]any) {}

type noRestarter struct{}

func (noRestarter) RestartOBS(string) bool { return false }

// EncoderFallback switches the recording encoder to x264 when OBS can't start recording with the
// hardware encoder it was given. The OBS config writer implements it.
type EncoderFallback interface {
	// FallBackToX264 switches an auto-picked hardware encoder to x264 in the OBS profile for the rest of
	// this process, and reports whether it did. A running OBS keeps the profile it loaded, so x264
	// records from the next OBS launched.
	FallBackToX264() bool
}

type noEncoderFallback struct{}

func (noEncoderFallback) FallBackToX264() bool { return false }

// EncoderFallbackState is what an EncoderFallback can also tell about its switch, for the Settings
// page, where it is otherwise invisible: the encoder still reads Auto, and the switch holds for the
// rest of the process, which can be days of a tray session.
type EncoderFallbackState interface {
	// AutoEncoderFallbackFrom names the hardware encoder Auto picked and FallBackToX264 replaced with
	// x264, or returns blank while Auto runs the one it picked.
	AutoEncoderFallbackFrom() string
	// DropAutoEncoderFallback undoes the switch, for an encoder the user changed in Settings: their pick
	// applies as picked, and back on Auto the probed encoder is tried again, as a restart of the app
	// would. The caller rewrites the profile.
	DropAutoEncoderFallback()
}

// AutoEncoderFallbackFrom names the hardware encoder Auto swapped for x264 in this process, or returns
// blank when it swapped none or the EncoderFallback can't say.
func (m *Machine) AutoEncoderFallbackFrom() string {
	if state, ok := m.encoder.(EncoderFallbackState); ok {
		return state.AutoEncoderFallbackFrom()
	}
	return ""
}

// DropAutoEncoderFallback undoes Auto's switch to x264, when the EncoderFallback can.
func (m *Machine) DropAutoEncoderFallback() {
	if state, ok := m.encoder.(EncoderFallbackState); ok {
		state.DropAutoEncoderFallback()
	}
}

// Options wires a Machine.
type Options struct {
	Recorder  Recorder
	Thumbs    Thumbnailer
	Store     *store.Store
	Settings  *settings.Store
	Publisher Publisher // optional
	Clock     clock.Source
	Restarter Restarter // optional
	// EncoderFallback is optional. Without one the encoder is never switched.
	EncoderFallback EncoderFallback
	// AutoClipper is optional. Without one no highlight clips are cut.
	AutoClipper AutoClipper
	Logger      *slog.Logger
}

// Machine interprets frames. Every transition holds mu, so the 10 Hz feed, the watchdog and the
// manual stop can't interleave and a recording finalizes exactly once. State and
// HasPendingOrphanedStop stay lock-free, because a status poll mustn't wait behind a start that can
// block for 15 seconds.
type Machine struct {
	recorder  Recorder
	thumbs    Thumbnailer
	store     *store.Store
	settings  *settings.Store
	publisher Publisher
	clock     clock.Source
	restarter Restarter
	encoder   EncoderFallback
	clipper   AutoClipper
	log       *slog.Logger
	diff      func(prev, curr *gsi.Frame, state *taggerState, recordConfirmedNanos int64, durationS float64) []PendingMarker

	mu      sync.Mutex
	state   atomic.Int32
	session *session

	// stopped is what identifies the match whose recording the user stopped, nil when none. Its frames
	// keep coming, and any of them would start the recording again. It's in memory only: after a
	// restart of the app a match still running is recorded.
	stopped *session

	// orphaned retains ownership of an output whose stop failed. It's set when finalize gives up with
	// OBS still writing, and only ever written under mu. It's in memory only: an app quit loses it and
	// the next boot's orphan scan adopts the file instead.
	orphaned atomic.Pointer[orphanedStop]

	// failedStarts is the match whose recording can't be started, nil when there is none. Only ever
	// written under mu. startFailure is why the frame being handled couldn't start one.
	failedStarts atomic.Pointer[failedStarts]
	startFailure StartFailure

	demoSkipLogged       bool
	notConnectedCount    int
	notReadyCount        int
	renderProbed         bool
	lastRenderProbeNanos int64
	lastRenderBroken     bool

	// unconfirmedRuns counts the runs of OBS in a row that accepted a start but never confirmed it: back
	// to zero on a confirmed start, and after each time the encoder fallback is asked.
	unconfirmedRuns int
	// unconfirmedEpoch is the connection of the last run unconfirmedRuns counted, while
	// unconfirmedRunCounted: from the first count until a confirmed start. Asking the fallback keeps
	// them, so the run that asked can't count again as the first of the next streak.
	unconfirmedEpoch      uint64
	unconfirmedRunCounted bool

	// watchedMatchID is the last game found to be only watched, and watchedSkipLogged whether any was.
	// An id of zero is a game that reported none.
	watchedMatchID    int64
	watchedSkipLogged bool
}

// New returns an idle Machine.
func New(opts Options) *Machine {
	m := &Machine{
		recorder:  opts.Recorder,
		thumbs:    opts.Thumbs,
		store:     opts.Store,
		settings:  opts.Settings,
		publisher: opts.Publisher,
		clock:     opts.Clock,
		restarter: opts.Restarter,
		clipper:   opts.AutoClipper,
		log:       opts.Logger,
		diff:      diff,
	}
	if m.publisher == nil {
		m.publisher = noPublisher{}
	}
	if m.restarter == nil {
		m.restarter = noRestarter{}
	}
	m.encoder = opts.EncoderFallback
	if m.encoder == nil {
		m.encoder = noEncoderFallback{}
	}
	return m
}

// State returns the current state without taking the lock.
func (m *Machine) State() State {
	return State(m.state.Load())
}

func (m *Machine) setState(s State) {
	m.state.Store(int32(s))
}

// HasPendingOrphanedStop reports whether a stop-failed output is still being retried, so OBS has to
// stay up for it.
func (m *Machine) HasPendingOrphanedStop() bool {
	return m.orphaned.Load() != nil
}

// ReleaseIdleAudio lets OBS drop the audio captures it only holds for recording. Under the lock so it
// can't detach between a start's attach and its StartRecord.
func (m *Machine) ReleaseIdleAudio() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.State() == StateIdle && m.orphaned.Load() == nil && !m.recorder.IsRecording() {
		m.recorder.DetachIdleAudio()
	}
}

// OnFrame drives the machine from one frame.
func (m *Machine) OnFrame(frame gsi.Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startFailure = ""
	m.onFrame(frame)
	m.trackFailedStarts(&frame, m.startFailure)
}

func (m *Machine) onFrame(frame gsi.Frame) {
	gs := frame.GameState

	switch m.State() {
	case StateIdle:
		// Both checked for every idle frame: the log latch resets on the first non-demo one, and the
		// user's stop ends with the first one of another match.
		stoppedByUser := m.stoppedByUser(&frame)
		if m.demoBlocked(&frame) || stoppedByUser {
			return
		}
		if m.watchedBlocked(&frame) {
			return
		}
		// A watched game that gets this far is wanted, and it has no activity of the user's to go by.
		if isArmState(gs) || (gs == stateGameInProgress && (isPlaying(&frame) || frame.Spectating)) {
			m.startRecording(frame)
		}
	case StateRecording:
		switch {
		case gs == statePostGame:
			m.finalizeRecording()
		case isNewMatch(m.session, &frame):
			m.log.Info("fsm: new match while recording, finalizing the current one first",
				"state", frame.GameState, "match_id", frame.MatchID)
			m.finalizeRecording()
			if m.State() == StateIdle {
				m.onFrame(frame)
			}
		case m.session.menuMillis(&frame) >= menuLeaveMS:
			m.log.Info("fsm: the match was left for the menu, finalizing its recording")
			m.finalizeRecording()
		default:
			if m.endIfOnlyWatched(&frame) {
				return
			}
			m.tagAndObserve(frame)
		}
	}
	// ARMED and STOPPING are transient, and a frame arriving during them is a no-op.
}

// ForceFinalize finalizes the in-flight recording as if POST_GAME had arrived, for when the feed died
// mid-match. A no-op when not recording.
func (m *Machine) ForceFinalize() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.State() == StateRecording {
		m.log.Info("fsm: force-finalizing the recording in flight")
		m.finalizeRecording()
	}
}

// StopByUser finalizes the in-flight recording and leaves the rest of its match unrecorded: without
// that, the match's next frame would start a new recording. A no-op when not recording.
func (m *Machine) StopByUser() {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.session
	if m.State() != StateRecording || s == nil {
		return
	}
	m.log.Info("fsm: the user stopped the recording; the rest of this match won't be recorded", "match_id", s.matchID)
	m.stopped = &session{
		matchID:               s.matchID,
		reachedGameInProgress: s.reachedGameInProgress,
		heroDemo:              s.heroDemo,
		mapIdentitySeen:       s.mapIdentitySeen,
	}
	m.finalizeRecording()
}

// stoppedByUser reports whether an idle frame is still of the match whose recording the user stopped,
// and forgets that match once another one begins. Leaving to the menu ends a game with no match id
// (a Hero Demo, a local lobby), because nothing would tell it from the next one. A match with an id
// can be rejoined, so it stays stopped.
func (m *Machine) stoppedByUser(frame *gsi.Frame) bool {
	s := m.stopped
	if s == nil {
		return false
	}
	sameID := s.matchID != 0 && frame.MatchID == s.matchID
	if !sameID && (isNewMatch(s, frame) || (s.matchID == 0 && isMenu(frame))) {
		m.stopped = nil
		return false
	}
	// Stopped during the draft, the match goes on to get its id and reach GAME_IN_PROGRESS.
	s.observe(frame)
	if frame.GameState == stateGameInProgress {
		s.reachedGameInProgress = true
	}
	return true
}

// SuperviseRecording heals a recording OBS has stopped writing. A recording counts as broken when
// OBS's written-bytes count stands still (zero after the warm-up, or flat for the stall window) and
// OBS also refuses to render: the signature of a lost graphics device. A count that stands still for
// longer, outputDeadMS, is enough by itself. When one of OBS's threads crashes, OBS puts up a message
// box and waits for a click, and until then the rest of it runs on: it renders, answers, and accepts a
// recording that it never writes a byte of. A paused recording stands still too and is left alone.
// An empty recording is discarded and a partial one kept, and either way OBS is restarted and the next
// in-match frame records the rest.
//
// An output OBS ended on its own counts as broken when OBS can't render either, because with a hardware
// encoder a mid-match GPU reset makes OBS stop the output with an encode error rather than leave it
// flat. An output that stopped while OBS still renders is left for POST_GAME: the user did that, or
// the disk filled, and a restart can't fix either.
//
// An output found inactive on a later connection than the last one it was seen active on is the
// exception. Nothing heard it stop: most often its OBS crashed and was relaunched, so the OBS answering
// now is fresh and idle, and more rarely OBS ended it while the socket was down. Either way the part
// written is kept and the next in-match frame records the rest, with no restart. A socket blip
// reconnects too, but OBS keeps recording through one, so its output is still active, the match isn't
// split, and a stop OBS makes later on that connection is its own again.
func (m *Machine) SuperviseRecording() {
	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.session
	if m.State() != StateRecording || s == nil {
		return
	}
	now := m.clock.Nanos()
	ageMs := (now - s.recordConfirmedNanos) / 1_000_000
	if ageMs < outputFirstCheckMS {
		return
	}
	// Read before the probe: a reconnect landing between the two then can't credit an answer from the
	// old connection to the new one.
	epoch := m.recorder.ConnectionEpoch()
	status := m.recorder.ProbeRecordStatus()
	if status == nil {
		return
	}
	if !status.Active {
		if epoch != s.obsEpoch {
			// finalize's stop fails against the new OBS, which never had this output, and falls back to
			// the file the old one was writing.
			m.log.Warn("fsm: the OBS that was recording is gone and its relaunch isn't recording; keeping what it recorded")
			m.finalizeRecording()
			return
		}
		if !m.recorder.IsRenderBroken() {
			return
		}
		// Keep what OBS wrote before it gave up: finalize's stop fails against the stopped output and
		// falls back to the path OBS reported when it stopped.
		m.log.Warn("fsm: OBS stopped the recording on its own and can't render; keeping what it recorded and restarting OBS")
		m.finalizeRecording()
		m.restartOBS("it stopped the recording on its own")
		return
	}
	// Still writing on this connection, so from here on a stop seen on it is OBS's own.
	s.obsEpoch = epoch
	if status.OutputBytes == nil {
		return
	}
	bytes := *status.OutputBytes
	if status.Paused {
		// The time spent paused mustn't count as a stall once the recording resumes.
		s.outputGrewAtNanos = now
		return
	}
	stalledMs := s.observeOutputBytes(bytes, now)
	if bytes == 0 {
		stalledMs = ageMs // it has written nothing since it started, not since the first look
	} else if stalledMs < outputStallMS {
		return
	}
	if stalledMs < outputDeadMS && !m.recorder.IsRenderBroken() {
		return
	}
	if bytes == 0 {
		m.log.Warn("fsm: OBS has written nothing; discarding the recording and restarting OBS", "seconds", ageMs/1000)
		m.discardRecording()
	} else {
		m.log.Warn("fsm: OBS stopped writing; keeping what it recorded and restarting OBS", "bytes", bytes, "stalled_ms", stalledMs)
		m.finalizeRecording()
	}
	m.restartOBS("it stopped writing the recording")
}

// discardRecording drops the recording without a match row, because OBS wrote nothing worth keeping.
// The stop is best-effort so OBS releases the file, and only an exactly empty file is ever deleted.
func (m *Machine) discardRecording() {
	s := m.session
	m.setState(StateStopping)
	defer func() {
		m.session = nil
		m.setState(StateIdle)
	}()

	path, err := m.recorder.StopRecording()
	if err != nil {
		path = m.recorder.LastStoppedOutputPath()
		m.log.Warn("fsm: stopping the empty recording failed, cleaning up its file", "err", err, "path", path)
	}
	deleteIfEmpty(path, m.log)
	if _, err := m.store.DeleteSession(background, s.surrogateID); err != nil {
		m.log.Warn("fsm: could not drop the journal of a discarded recording", "session", s.surrogateID, "err", err)
	}
}

func deleteIfEmpty(path string, log *slog.Logger) {
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != 0 {
		return
	}
	if err := os.Remove(path); err != nil {
		log.Debug("fsm: could not delete an empty recording", "path", path, "err", err)
	}
}

// holdStartForBrokenRenderer reports whether a start must wait because OBS can't render. It probes at
// most every renderProbeIntervalMS of frame time, and only a fresh probe that finds it broken logs
// and asks for a restart. Without that, each frame logged a warning and a restart request.
func (m *Machine) holdStartForBrokenRenderer(now int64) bool {
	if m.renderProbed && now-m.lastRenderProbeNanos < renderProbeIntervalMS*1_000_000 {
		return m.lastRenderBroken
	}
	wasBroken := m.lastRenderBroken
	m.renderProbed = true
	m.lastRenderProbeNanos = now
	m.lastRenderBroken = m.recorder.IsRenderBroken()
	if !m.lastRenderBroken {
		return false
	}
	if wasBroken {
		m.log.Debug("fsm: OBS still can't render a frame; asking for another restart")
	} else {
		m.log.Warn("fsm: OBS can't render a frame; restarting it before recording")
	}
	m.restartOBS("it can't render a frame")
	return true
}

// restartOBS asks for a restart. When one happens the cached verdict is forgotten: it described the
// OBS that was just ended, and would hold the fresh one's first starts on a stale "broken".
func (m *Machine) restartOBS(reason string) {
	if m.restarter.RestartOBS(reason) {
		m.renderProbed = false
		m.lastRenderBroken = false
	}
}

// StopOrphanedRecording stops an output the machine no longer tracks, reachable when a finalize's
// stop failed twice and left OBS writing. The status card still shows Recording then, and without
// this its stop button couldn't actually stop OBS. It's user-initiated only and never scheduled: an
// active output while idle is also what a recording started by hand in the OBS window looks like.
//
// The stopped file isn't imported here. The next boot's orphan scan adopts it.
func (m *Machine) StopOrphanedRecording() bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.State() == StateRecording {
		return false
	}
	if !m.recorder.IsRecording() {
		m.orphaned.Store(nil)
		return false
	}
	path, err := m.recorder.StopRecording()
	if err != nil {
		// The output is still plausibly ours, so the bounded retries stay armed.
		m.log.Warn("fsm: could not stop the orphaned recording", "err", err)
		return false
	}
	m.orphaned.Store(nil)
	m.log.Warn("fsm: stopped an orphaned recording; the orphan scan adopts it on next boot", "path", path)
	return true
}

func isArmState(gs string) bool {
	return gs == stateHeroSelection || gs == stateStrategyTime || gs == statePreGame
}

func isPlaying(frame *gsi.Frame) bool {
	return frame.Activity == "playing"
}

// isMenu reports a frame from Dota's menu: no map block, and a player who is in the menu. A heartbeat
// has no map block either, but no player.
func isMenu(frame *gsi.Frame) bool {
	return frame.MapName == "" && frame.GameState == gsi.UnknownState && frame.Activity == "menu"
}

// demoBlocked reports a Hero Demo with demo recording off. The setting is read per frame, so toggling
// it applies at once. A demo already recording is untouched: this only guards the start.
func (m *Machine) demoBlocked(frame *gsi.Frame) bool {
	if !frame.IsHeroDemo() || m.settings.Get().RecordDemoMatches {
		m.demoSkipLogged = false
		return false
	}
	if !m.demoSkipLogged {
		m.demoSkipLogged = true
		m.log.Info("fsm: Hero Demo detected, not recording (demo recording is off in settings)")
	}
	return true
}

// isNewMatch reports whether frame belongs to another match than the one s recorded.
func isNewMatch(s *session, frame *gsi.Frame) bool {
	if s == nil {
		return false
	}
	if s.matchID != 0 && frame.MatchID != 0 && frame.MatchID != s.matchID {
		return true
	}
	// A game that reached GAME_IN_PROGRESS without a match id (a Hero Demo, a local lobby) never
	// gains one, so an id appearing now is the next match's. Its loading frames carry the id before
	// its HERO_SELECTION does. Without this roll, observe stamps that id and that match's 0/0/0 onto
	// this recording, and enrichment files it under the wrong match.
	if s.matchID == 0 && frame.MatchID != 0 && s.reachedGameInProgress {
		return true
	}
	// A demo flip is a session change the other guards can miss: a demo that follows a real match
	// brings no new id, and a session entered at GAME_IN_PROGRESS skips the arm states. It keys on the
	// demo flag rather than any map-name change, because rolling on a name churning between phases
	// would shred a real match. A frame with no map block carries no identity.
	if frame.MapName != "" && s.mapIdentitySeen && frame.IsHeroDemo() != s.heroDemo {
		return true
	}
	// An arm state only means a new match once this one already reached GAME_IN_PROGRESS. Before that
	// it's just this draft's own frames, of which Dota streams many.
	return isArmState(frame.GameState) && s.reachedGameInProgress
}

func (m *Machine) startRecording(frame gsi.Frame) {
	if !m.recorder.EnsureConnected() {
		m.startFailure = OBSNotConnected
		m.logEveryN(&m.notConnectedCount, "fsm: cannot start recording, OBS is not connected; will retry on the next frame")
		return
	}
	// The captures exist only while a match records, so add them before the gate that looks for one.
	m.recorder.AttachAudio()
	if !m.recorder.IsReady() {
		m.startFailure = OBSNotReady
		m.logEveryN(&m.notReadyCount, "fsm: OBS is connected but not ready to record (no active scene or no live audio); will retry on the next frame")
		return
	}
	// A lost graphics device leaves OBS ready by every check above, and StartRecord writes an empty file.
	if m.holdStartForBrokenRenderer(frame.MonotonicNanos) {
		m.startFailure = OBSNotRendering
		return
	}
	if o := m.orphaned.Load(); o != nil {
		// This start's corrective StopRecord supersedes the bounded retries, so they stand down first.
		m.log.Info("fsm: new match arming, cancelling the orphaned-stop retries", "match_row", o.matchRowID)
		m.orphaned.Store(nil)
	}

	// Non-idle before the blocking call, so the updater's recording gate sees busy through the
	// StartRecord to OUTPUT_STARTED window and can't tear OBS down mid-arm.
	m.setState(StateArmed)
	if err := m.callStart(); err != nil {
		// Everything here must un-arm: OnFrame no-ops on armed, so a lingering one would silently end
		// recording for the session.
		m.setState(StateIdle)
		m.startFailure = OBSStartFailed
		if errors.Is(err, ErrStartNotConfirmed) {
			// Which connection took the request, read before anything else: the start held the OBS
			// controller's lock through its wait, and a reconnect needs that lock, so this is the
			// connection StartRecord went over.
			m.startNotConfirmed(err, m.recorder.ConnectionEpoch())
			return
		}
		m.log.Warn("fsm: recording not confirmed by OBS, staying idle", "err", err)
		return
	}
	// Stamped the instant the start is confirmed, on the same clock each frame's arrival is stamped
	// with, so marker offsets are immune to a wall clock step.
	confirmedNanos := m.clock.Nanos()
	m.notConnectedCount = 0
	m.notReadyCount = 0
	m.unconfirmedRuns = 0
	m.unconfirmedRunCounted = false

	s := newSession()
	s.surrogateID = newSurrogateID()
	// The wall-clock fallback is purely defensive: a successful start always has a confirmed instant.
	anchor := frame.WallClockMillis
	if confirmed, ok := m.recorder.RecordConfirmedWallMillis(); ok {
		anchor = confirmed
	}
	s.recordConfirmedWallMs = anchor
	s.recordConfirmedNanos = confirmedNanos
	s.recordStartedWallMs = anchor
	s.obsEpoch = m.recorder.ConnectionEpoch()
	s.observe(&frame)
	s.lastFrame = &frame
	if frame.GameState == stateGameInProgress {
		s.reachedGameInProgress = true
	}
	// Tagging only detects edges from the second frame on, so a match that opens paused would lose its
	// leading span. Gated on real gameplay so a paused flag during the draft can't open one.
	startsPaused := frame.GameState == stateGameInProgress && isPlaying(&frame) && frame.Paused
	if startsPaused {
		s.openPause(frame.WallClockMillis)
	}
	m.openJournal(s, &frame)
	if startsPaused {
		gameClock := frame.GameClock
		m.appendJournalEvent(s, "pause_open", frame.WallClockMillis, &gameClock, "")
	}

	m.session = s
	m.setState(StateRecording)
	m.log.Info("fsm: recording started", "session", s.surrogateID, "anchor", anchor)
}

// startNotConfirmed handles a start OBS accepted and never confirmed, which went over connection epoch.
//
// OBS took the request and did nothing: its outputs are disabled by a dialog left open, its renderer
// is gone, or its encoder can't open. A fresh OBS fixes the first two, so OBS is restarted. The third
// fails the fresh OBS too: OBS can offer a hardware encoder it can't open (it offers QSV on any Intel
// GPU), and that one fails every record start. So once a second run of OBS in a row fails this way,
// counting each run once (see unconfirmedRunsBeforeX264), an auto-picked hardware encoder is switched
// to x264 in the profile first. The switch is written before the restart is asked for, because ending
// OBS relaunches it at once and the relaunch reads the profile as it comes up; if the healer refuses
// this restart for now, a later failure's restart relaunches OBS on x264 instead. The switch is one
// way for the rest of the process, and the restart is the rate-limited one every failure asks for, so
// this can't loop. Asking starts the count from zero, and the run that asked stays counted, so a
// streak that goes on asks again every second new run of OBS, however often each run fails.
//
// Runs are told apart by their connection: a relaunched OBS is reached over a new one. A socket blip
// to the same OBS makes a new connection too, which can only bring the switch early, never skip it.
//
// An OBS that exited before confirming crashed while it started the output, where it opens the
// encoder. That asks for x264 at once: waiting for a second run let such crashes use up the
// relaunches the supervisor allows before x264 was written, which left OBS down for the rest of the
// Dota session. Nor is OBS restarted: the supervisor relaunched it as soon as it exited, so a heal
// would only end that fresh OBS and spend one more of those relaunches. The relaunch may have read the
// profile before the switch, and then crashes the same way once more; the one after it loads x264.
// This can't loop either: a crash never asks for a restart, so only the supervisor relaunches OBS, and
// it stops after a few crashes in a row.
func (m *Machine) startNotConfirmed(err error, epoch uint64) {
	if errors.Is(err, ErrOBSExitedDuringStart) {
		m.log.Warn("fsm: recording not confirmed, and the OBS it went to has exited, so it crashed starting the recording; not restarting OBS, which was relaunched when it exited", "err", err)
		m.unconfirmedRuns = 0
		m.encoder.FallBackToX264()
		return
	}
	m.log.Warn("fsm: recording not confirmed by OBS, restarting it", "err", err)
	if !m.unconfirmedRunCounted || epoch != m.unconfirmedEpoch {
		m.unconfirmedRuns++
		m.unconfirmedEpoch = epoch
		m.unconfirmedRunCounted = true
	}
	if m.unconfirmedRuns >= unconfirmedRunsBeforeX264 {
		m.unconfirmedRuns = 0
		m.encoder.FallBackToX264()
	}
	m.restartOBS("it accepted StartRecord but never started recording")
}

// callStart turns a panic from the OBS client into an error, so even that un-arms the machine.
func (m *Machine) callStart() (err error) {
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("start panicked: %v", failure)
		}
	}()
	return m.recorder.StartRecording()
}

func (m *Machine) tagAndObserve(frame gsi.Frame) {
	s := m.session
	if s == nil {
		return
	}
	last := s.lastFrame
	detected := m.diff(last, &frame, s.tagger, s.recordConfirmedNanos, liveDurationClamp)
	if len(detected) > 0 {
		s.markers = append(s.markers, detected...)
		for _, marker := range detected {
			m.appendJournalEvent(s, "marker", frame.WallClockMillis, marker.GameClock, m.markerPayload(marker))
		}
	}

	// A recording that opens mid-pause has its leading span seeded at the start, so last is set by
	// here. The matches row only exists at finalize, so spans are buffered until then.
	was := last != nil && last.Paused
	gameClock := frame.GameClock
	if !was && frame.Paused {
		s.openPause(frame.WallClockMillis)
		m.appendJournalEvent(s, "pause_open", frame.WallClockMillis, &gameClock, "")
	} else if was && !frame.Paused {
		s.closePause(frame.WallClockMillis)
		m.appendJournalEvent(s, "pause_close", frame.WallClockMillis, &gameClock, "")
	}

	s.observe(&frame)
	s.lastFrame = &frame
	if frame.GameState == stateGameInProgress {
		s.reachedGameInProgress = true
	}
	m.updateJournalSnapshot(s, "recording", "", "")
}

func (m *Machine) finalizeRecording() {
	s := m.session
	if s == nil {
		m.setState(StateIdle)
		return
	}
	m.setState(StateStopping)
	// However finalize fares, the next match has to be able to record: both OnFrame and the watchdog
	// gate on RECORDING, so a stuck STOPPING would silently end recording for the session.
	defer func() {
		m.session = nil
		m.setState(StateIdle)
	}()

	videoPath, thumbPath := m.captureAndStop(s)

	now := m.clock.WallMillis()
	// The duration comes from the monotonic clock, the same anchor the offsets use, or a backward NTP
	// step during the match would shrink it and drag late markers to the wrong place.
	elapsedNanos := max(0, m.clock.Nanos()-s.recordConfirmedNanos)
	durationS := int(elapsedNanos / 1_000_000_000)
	// Only the stored duration is floored. Flooring the clamp would pull a marker in the final partial
	// second back and seek early.
	durationClampS := float64(elapsedNanos) / 1e9
	fileSize := fileSizeOrNil(videoPath, m.log)
	m.updateJournalSnapshot(s, "stopping", videoPath, thumbPath)

	matchRowID, err := m.persistFinalized(s, videoPath, thumbPath, fileSize, durationS, durationClampS, now)
	if err != nil {
		// One transaction, so no partial row. The journal stays and the next boot recovers the match.
		m.log.Error("fsm: finalize failed after stopping the recording", "err", err)
		return
	}

	if videoPath == "" {
		m.retainOrphanedStop(matchRowID, thumbPath, durationS, now)
	}

	m.publisher.Publish("match.recorded", map[string]any{
		"id":          matchRowID,
		"hero":        s.hero,
		"durationS":   durationS,
		"markerCount": len(s.markers),
	})
	m.autoClip(matchRowID, s, durationClampS)
	m.log.Info("fsm: recording finalized", "match_row", matchRowID, "markers", len(s.markers), "seconds", durationS)
}

// autoClip offers the saved recording's kills to the clipper. It runs only once the row is committed:
// a clip needs its parent row, and a clip that fails must not be able to undo a saved match. The
// offsets are the live ones and the clamp is the unfloored duration, so a span in the last partial
// second isn't pulled short.
func (m *Machine) autoClip(matchRowID int64, s *session, durationClampS float64) {
	if m.clipper == nil {
		return
	}
	var kills []float64
	for _, marker := range s.markers {
		if marker.Type == "kill" {
			kills = append(kills, marker.VideoOffsetS)
		}
	}
	m.clipper.AutoClipRampages(background, matchRowID, kills, durationClampS)
}

// captureAndStop takes the thumbnail and then stops, in that order, and never loses the recording to
// a failure in either: a missing thumbnail or video path still leaves a row with its markers.
func (m *Machine) captureAndStop(s *session) (videoPath, thumbPath string) {
	defer func() {
		if failure := recover(); failure != nil {
			m.log.Warn("fsm: thumbnail or stop failed unexpectedly, persisting without them", "panic", failure)
		}
	}()

	thumb, err := m.thumbs.CaptureCurrentScene(s.surrogateID)
	if err != nil {
		m.log.Warn("fsm: thumbnail capture failed", "session", s.surrogateID, "err", err)
	} else {
		thumbPath = thumb
	}
	videoPath = m.stopRecordingWithRetry()
	return videoPath, thumbPath
}

func (m *Machine) persistFinalized(s *session, videoPath, thumbPath string, fileSize *int64, durationS int, durationClampS float64, now int64) (int64, error) {
	var matchRowID int64
	err := m.store.InTx(background, func(tx *store.Tx) error {
		// Every recording keeps its Dota match id, even when the match already has a row: a match
		// split by a heal or an abandon and rejoin yields one row per part, each enriched on its own.
		var err error
		matchRowID, err = tx.InsertMatch(background, m.newMatchRow(s, videoPath, thumbPath, fileSize, durationS, now))
		if err != nil {
			return err
		}
		for _, marker := range s.markers {
			// Live tagging used a generous bound, so clamp again to the now-known real duration.
			offset := min(marker.VideoOffsetS, durationClampS)
			if _, err := tx.InsertMarker(background, matchRowID, marker.Type, offset, marker.GameClock, marker.Label, marker.Source); err != nil {
				return err
			}
		}
		// A still-open span closes at finalize, so no row carries a null end.
		for _, span := range s.drainPauses(now) {
			if _, err := tx.InsertPause(background, matchRowID, span.start, span.end); err != nil {
				return err
			}
		}
		_, err = tx.DeleteSession(background, s.surrogateID)
		return err
	})
	if err != nil {
		return 0, err
	}
	return matchRowID, nil
}

// newMatchRow leaves the result, MMR and lobby fields null: enrichment fills those in, and live GSI
// can't reliably know them.
func (m *Machine) newMatchRow(s *session, videoPath, thumbPath string, fileSize *int64, durationS int, now int64) store.NewMatch {
	kills, deaths, assists := s.kills, s.deaths, s.assists
	started := s.recordStartedWallMs
	played := now // finalize time, which enrichment may correct to the match start
	return store.NewMatch{
		DotaMatchID:         dotaMatchID(s),
		RecordKind:          "match",
		EnrichmentState:     "pending",
		Hero:                s.hero,
		Kills:               &kills,
		Deaths:              &deaths,
		Assists:             &assists,
		DurationS:           &durationS,
		PlayedAt:            &played,
		VideoPath:           videoPath,
		ThumbPath:           thumbPath,
		FileSizeBytes:       fileSize,
		CreatedAt:           now,
		RecordStartedWallMs: &started,
	}
}

func dotaMatchID(s *session) *int64 {
	if s.matchID == 0 {
		return nil
	}
	id := s.matchID
	return &id
}

// RecordingFileClosed stores the final size of the recording at path, once OBS has closed the file.
// Finalize reads the size as soon as OBS answers the stop, and OBS writes on for about half a second
// after that: what it still had buffered, then the file's index. So the size finalize stored is a
// little short, by megabytes on a long match.
//
// It must not run on the OBS socket's reader: it waits for the lock. Finalize holds that from before
// it asks OBS to stop until the row is in, so by the time this has the lock the row for a file that
// finalize just stopped is there to correct. A file that isn't a row's video changes nothing: OBS
// ended that output on its own, and finalize will read the closed file's size itself.
func (m *Machine) RecordingFileClosed(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info, err := os.Stat(path)
	if err != nil {
		m.log.Debug("fsm: could not stat the recording OBS closed", "path", path, "err", err)
		return
	}
	updated, err := m.store.SetVideoFileSize(background, path, info.Size())
	if err != nil {
		m.log.Warn("fsm: could not store the final size of the recording OBS closed", "path", path, "err", err)
		return
	}
	if updated > 0 {
		m.log.Info("fsm: stored the recording's final size", "path", path, "bytes", info.Size())
	}
}

func fileSizeOrNil(path string, log *slog.Logger) *int64 {
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		log.Warn("fsm: could not stat the finalized recording", "path", path, "err", err)
		return nil
	}
	size := info.Size()
	return &size
}

func (m *Machine) stopRecordingWithRetry() string {
	path, firstErr := m.recorder.StopRecording()
	if firstErr == nil {
		m.warnIfStillRecording()
		return path
	}
	m.log.Warn("fsm: StopRecord failed", "err", firstErr)

	if !m.recorder.IsRecording() {
		// OBS ended the output before our stop reached it. The file it closed is still this
		// recording's, so attach it rather than detach the video from its markers.
		stopped := m.recorder.LastStoppedOutputPath()
		if stopped == "" {
			m.log.Warn("fsm: OBS no longer reports recording after a failed stop and gave no path; persisting without a video")
			return ""
		}
		m.log.Warn("fsm: OBS no longer reports recording after a failed stop; keeping the file it closed", "path", stopped)
		return stopped
	}

	m.log.Warn("fsm: OBS still reports recording after a failed stop; retrying once")
	path, err := m.recorder.StopRecording()
	if err != nil {
		m.log.Warn("fsm: StopRecord retry failed; persisting without a video", "err", err, "first_err", firstErr)
		m.warnIfStillRecording()
		return ""
	}
	m.warnIfStillRecording()
	return path
}

func (m *Machine) warnIfStillRecording() {
	if m.recorder.IsRecording() {
		m.log.Warn("fsm: OBS still reports recording after the finalize stop attempt")
	}
}

// retainOrphanedStop keeps ownership of a stop-failed output after finalize persisted its row without
// a video. The file OBS keeps writing is ours but unattached, and resetting to idle without this would
// be unbounded disk fill with nothing to notice it.
func (m *Machine) retainOrphanedStop(matchRowID int64, thumbPath string, durationS int, now int64) {
	if !m.recorder.IsRecording() {
		return
	}
	m.orphaned.Store(&orphanedStop{
		matchRowID:           matchRowID,
		thumbPath:            thumbPath,
		abandonedAtWallMs:    now,
		lastKnownDurationMs:  int64(durationS) * 1_000,
		lastObservationNanos: m.clock.Nanos(),
	})
	m.log.Warn("fsm: StopRecord gave up but OBS still reports the output active; retaining it for bounded stop retries", "match_row", matchRowID)
}

// orphanedStop is what the machine keeps after a stop gave up: the row to attach a late file to, and
// the baseline that decides whether an active output is still ours.
type orphanedStop struct {
	matchRowID           int64
	thumbPath            string
	abandonedAtWallMs    int64
	lastKnownDurationMs  int64
	lastObservationNanos int64
	attempts             int
}

// RetryOrphanedStop is one bounded retry. Each tick re-checks the active output is still plausibly
// ours: its reported duration must be at or beyond the last observation and must have grown by about
// the monotonic time elapsed. A shorter one is a fresh output, perhaps hand-started in the OBS
// window, which an automatic stop must never touch.
func (m *Machine) RetryOrphanedStop() {
	m.mu.Lock()
	defer m.mu.Unlock()

	o := m.orphaned.Load()
	if o == nil {
		return
	}
	if m.State() != StateIdle {
		// A new match owns the output now.
		m.orphaned.Store(nil)
		return
	}
	o.attempts++
	status := m.recorder.ProbeRecordStatus()
	if status == nil || (status.Active && status.DurationMs == nil) {
		// Can't attribute the output this tick, so stop nothing and let the next tick look again.
		m.log.Warn("fsm: orphaned-stop retry could not read OBS's record status, skipping",
			"attempt", o.attempts, "of", orphanStopMaxAttempts, "match_row", o.matchRowID)
		m.giveUpIfExhausted(o)
		return
	}
	if !status.Active {
		m.log.Info("fsm: the orphaned output is no longer active, ending the stop retries", "match_row", o.matchRowID)
		m.orphaned.Store(nil)
		return
	}
	duration := *status.DurationMs
	if duration < o.lastKnownDurationMs {
		m.log.Warn("fsm: the active OBS output isn't the one finalize abandoned, ending the stop retries",
			"duration_ms", duration, "baseline_ms", o.lastKnownDurationMs, "match_row", o.matchRowID)
		m.orphaned.Store(nil)
		return
	}
	nowNanos := m.clock.Nanos()
	elapsedMs := (nowNanos - o.lastObservationNanos) / 1_000_000
	floorMs := o.lastKnownDurationMs + elapsedMs - orphanStopFloorSlackMS
	if duration < floorMs {
		m.log.Warn("fsm: the active OBS output is below the elapsed-time floor and isn't the one finalize abandoned, ending the stop retries",
			"duration_ms", duration, "floor_ms", floorMs, "match_row", o.matchRowID)
		m.orphaned.Store(nil)
		return
	}
	o.lastKnownDurationMs = duration
	o.lastObservationNanos = nowNanos

	path, err := m.recorder.StopRecording()
	if err != nil {
		m.log.Warn("fsm: orphaned-stop retry failed", "attempt", o.attempts, "of", orphanStopMaxAttempts, "match_row", o.matchRowID, "err", err)
		m.giveUpIfExhausted(o)
		return
	}
	m.orphaned.Store(nil)
	if path == "" {
		m.log.Warn("fsm: late stop succeeded but reported no path; the boot orphan scan adopts the file", "match_row", o.matchRowID)
		return
	}
	m.attachRecoveredVideo(o, path)
}

func (m *Machine) giveUpIfExhausted(o *orphanedStop) {
	if o.attempts < orphanStopMaxAttempts {
		return
	}
	// The truthful recording flag stays, so the user's stop button remains the way out.
	m.log.Error("fsm: giving up on the orphaned OBS output; OBS is still writing, stop it from the app or the OBS window",
		"match_row", o.matchRowID, "attempts", o.attempts, "abandoned_at_ms", o.abandonedAtWallMs)
	m.orphaned.Store(nil)
}

// attachRecoveredVideo is best-effort: on any failure the file stays on disk and the boot scan is the
// fallback.
func (m *Machine) attachRecoveredVideo(o *orphanedStop, path string) {
	updated, err := m.store.UpdateVideoPath(background, o.matchRowID, path, o.thumbPath)
	if err != nil {
		m.log.Warn("fsm: could not attach the late-stopped video; the boot orphan scan adopts the file", "path", path, "match_row", o.matchRowID, "err", err)
		return
	}
	if updated == 0 {
		m.log.Warn("fsm: the late-stopped video's match row is gone; the boot orphan scan adopts the file", "path", path, "match_row", o.matchRowID)
		return
	}
	m.log.Info("fsm: late stop recovered the video", "path", path, "match_row", o.matchRowID)
}

func (m *Machine) openJournal(s *session, frame *gsi.Frame) {
	now := m.clock.WallMillis()
	wall := frame.WallClockMillis
	kills, deaths, assists := s.kills, s.deaths, s.assists
	err := m.store.OpenSession(background, store.Session{
		SessionID:             s.surrogateID,
		SurrogateID:           s.surrogateID,
		State:                 "recording",
		DotaMatchID:           dotaMatchID(s),
		Hero:                  s.hero,
		RecordConfirmedWallMs: s.recordConfirmedWallMs,
		RecordStartedWallMs:   s.recordStartedWallMs,
		LastFrameWallMs:       &wall,
		LastGameState:         frame.GameState,
		Kills:                 &kills,
		Deaths:                &deaths,
		Assists:               &assists,
		OpenedAt:              now,
		UpdatedAt:             now,
	})
	if err != nil {
		m.log.Warn("fsm: could not open the recording journal", "session", s.surrogateID, "err", err)
	}
}

func (m *Machine) updateJournalSnapshot(s *session, state, videoPath, thumbPath string) {
	var lastWall *int64
	var lastState string
	if last := s.lastFrame; last != nil {
		wall := last.WallClockMillis
		lastWall = &wall
		lastState = last.GameState
	}
	kills, deaths, assists := s.kills, s.deaths, s.assists
	_, err := m.store.UpdateSnapshot(background, s.surrogateID, store.Snapshot{
		State:           state,
		DotaMatchID:     dotaMatchID(s),
		Hero:            s.hero,
		LastFrameWallMs: lastWall,
		LastGameState:   lastState,
		Kills:           &kills,
		Deaths:          &deaths,
		Assists:         &assists,
		VideoPath:       videoPath,
		ThumbPath:       thumbPath,
		UpdatedAt:       m.clock.WallMillis(),
	})
	if err != nil {
		m.log.Warn("fsm: could not update the recording journal", "session", s.surrogateID, "err", err)
	}
}

func (m *Machine) appendJournalEvent(s *session, kind string, wallMs int64, gameClock *int, payloadJSON string) {
	_, err := m.store.AppendEvent(background, s.surrogateID, store.Event{
		Type:        kind,
		WallMs:      wallMs,
		GameClock:   gameClock,
		PayloadJSON: payloadJSON,
		CreatedAt:   m.clock.WallMillis(),
	})
	if err != nil {
		m.log.Warn("fsm: could not append to the recording journal", "kind", kind, "session", s.surrogateID, "err", err)
	}
}

// journaledMarker is the frozen JSON shape of a journaled marker, shared by the writer here and the
// reader in crash recovery. Renaming a key would silently drop every marker recovered from a
// crash-era journal, including one written by 0.1.x.
type journaledMarker struct {
	Type         string  `json:"type"`
	VideoOffsetS float64 `json:"videoOffsetS"`
	GameClock    *int    `json:"gameClock"`
	Label        *string `json:"label"`
	Source       string  `json:"source"`
}

func (m *Machine) markerPayload(marker PendingMarker) string {
	wire := journaledMarker{
		Type:         marker.Type,
		VideoOffsetS: marker.VideoOffsetS,
		GameClock:    marker.GameClock,
		Source:       marker.Source,
	}
	if marker.Label != "" {
		label := marker.Label
		wire.Label = &label
	}
	payload, err := json.Marshal(wire)
	if err != nil {
		m.log.Warn("fsm: could not encode a marker for the journal", "kind", marker.Type, "err", err)
		return ""
	}
	return string(payload)
}

func (m *Machine) logEveryN(counter *int, message string) {
	*counter++
	if *counter%logEvery == 1 {
		m.log.Warn(message, "attempts", *counter)
	}
}

// newSurrogateID returns a random RFC 4122 version 4 UUID.
func newSurrogateID() string {
	var b [16]byte
	rand.Read(b[:]) // never fails: crypto/rand aborts the program rather than return an error
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
