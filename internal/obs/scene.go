package obs

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const (
	// SceneName is the OBS scene the recorder owns.
	SceneName = "Dota"

	gameCaptureInput = "Game Capture"
	gameCaptureKind  = "game_capture"

	// captureModeWindow captures one specific window, rather than any_fullscreen, which hooks
	// whichever application happens to be fullscreen and once recorded a media player.
	captureModeWindow = "window"

	// gameCaptureWindowMatch is OBS's title:class:exe window match. The real title and class are
	// required: on an empty class OBS's window lookup returns null before it scores candidates by
	// priority, so an exe-only match selects no window and every recording comes out black. The
	// process-audio capture's exe-only "::dota2.exe" goes through a different path with no such guard.
	gameCaptureWindowMatch = "Dota 2:SDL_app:dota2.exe"

	// windowPriorityExe re-binds capture by executable should the window title drift.
	windowPriorityExe = 2

	boundsScaleInner = "OBS_BOUNDS_SCALE_INNER"
	alignTopLeft     = 5
	alignCenter      = 0

	kindApplication = "wasapi_process_output_capture"
	kindOutput      = "wasapi_output_capture"
	kindInput       = "wasapi_input_capture"

	// ownedPrefix names every input this app creates, so reconciling can diff and clean only its own.
	ownedPrefix = "dotarec:"

	// probePrefix names the transient inputs created to enumerate a device or window. One should never
	// outlive its enumeration, so any left over is an orphan.
	probePrefix = "__dotarec_probe_audio_"
)

// kindToOBSKind maps a settings audio kind to its OBS input kind, or "" for an unknown one.
func kindToOBSKind(kind string) string {
	switch kind {
	case "application":
		return kindApplication
	case "output":
		return kindOutput
	case "input":
		return kindInput
	}
	return ""
}

// IsAudioKind reports whether kind is one of the audio source kinds a settings save may carry.
func IsAudioKind(kind string) bool {
	return kindToOBSKind(kind) != ""
}

// isEffectiveSource reports whether a source would capture anything. An application capture needs a
// chosen window, while a blank device target means the system default.
func isEffectiveSource(source settings.AudioSource) bool {
	if source.Kind == "application" {
		return strings.TrimSpace(source.Target) != ""
	}
	return true
}

func ownedInputName(source settings.AudioSource) string {
	return ownedPrefix + source.ID
}

// gameCaptureSettings pins capture to the Dota window. Create and re-lock share it so they can't
// disagree.
func gameCaptureSettings() map[string]any {
	return map[string]any{
		"capture_mode": captureModeWindow,
		"window":       gameCaptureWindowMatch,
		"priority":     windowPriorityExe,
		// The hook copies inside the game, by default every frame it draws. This keeps it to what the
		// recording needs, so a game at 240 fps isn't made to do eight times the work.
		"limit_framerate": true,
	}
}

// buildInputSettings is the OBS settings for a source. A device source needs its device_id, with the
// literal "default" for a blank target because an empty settings object was once the cause of a failed
// add. Desktop capture also turns device timing off: timestamping by the device clock is what kept it
// drifting and re-opening the device.
func buildInputSettings(source settings.AudioSource) map[string]any {
	if source.Kind == "application" {
		return map[string]any{"window": source.Target, "priority": windowPriorityExe}
	}
	device := source.Target
	if strings.TrimSpace(device) == "" {
		device = "default"
	}
	built := map[string]any{"device_id": device}
	if source.Kind == "output" {
		built["use_device_timing"] = false
	}
	return built
}

func clampVolume(volume int) int {
	return max(0, min(100, volume))
}

// sceneMembership is the answer to whether Game Capture is an item of the Dota scene.
type sceneMembership int

const (
	membershipInScene sceneMembership = iota
	membershipNotInScene
	membershipUnknown
)

// classifySceneMembership separates a real "not a scene item" from anything else. Only that one drives
// the destructive remove and recreate, so a transient timeout can't destroy a live capture.
func classifySceneMembership(err error) sceneMembership {
	switch {
	case err == nil:
		return membershipInScene
	case isRejected(err):
		return membershipNotInScene
	}
	return membershipUnknown
}

// SceneConfigurer sets up the recorder's scene over obs-websocket, idempotently: every step reads
// what exists and only creates what's missing, so it can run again after every reconnect.
type SceneConfigurer struct {
	settings *settings.Store
	log      *slog.Logger
	mu       sync.Mutex // a settings save and a reconnect can't interleave their audio steps
}

// NewSceneConfigurer returns a SceneConfigurer.
func NewSceneConfigurer(store *settings.Store, logger *slog.Logger) *SceneConfigurer {
	return &SceneConfigurer{settings: store, log: logger}
}

// EnsureSceneReady makes the Dota scene, its Game Capture and the audio captures ready and activates
// the scene. Scene failures are fatal, while audio only degrades: video without audio is still useful.
// audioApplied reports whether the audio captures were brought in line, so a failure there is retried
// rather than taken as done.
func (s *SceneConfigurer) EnsureSceneReady(c client, attachAudio bool) (audioApplied bool, err error) {
	if c == nil {
		return false, errors.New("no OBS client")
	}
	if err := s.ensureScene(c); err != nil {
		return false, err
	}
	if err := s.ensureGameCaptureInput(c); err != nil {
		return false, err
	}
	s.fitGameCaptureToCanvas(c)
	audioApplied = s.ReconcileAudioInputs(c, attachAudio) == nil
	if err := c.SetCurrentProgramScene(SceneName, requestTimeout); err != nil {
		return false, fmt.Errorf("set the program scene to %s: %w", SceneName, err)
	}
	s.log.Info("obs: scene configured and active", "scene", SceneName)
	return audioApplied, nil
}

func (s *SceneConfigurer) ensureScene(c client) error {
	scenes, err := c.GetSceneList(requestTimeout)
	if err != nil {
		return fmt.Errorf("fetch the scene list: %w", err)
	}
	for _, name := range scenes {
		if name == SceneName {
			return nil
		}
	}
	if err := c.CreateScene(SceneName, requestTimeout); err != nil {
		return fmt.Errorf("create scene %s: %w", SceneName, err)
	}
	s.log.Info("obs: created the scene", "scene", SceneName)
	return nil
}

func (s *SceneConfigurer) ensureGameCaptureInput(c client) error {
	inputs, err := c.GetInputList(requestTimeout)
	if err != nil {
		return fmt.Errorf("fetch the input list: %w", err)
	}
	if inputExists(inputs, gameCaptureInput) {
		// A stale or hand-made input may be on any_fullscreen and hook the wrong window, so the lock
		// is re-asserted on every connect. Not fatal: this overlays settings on what's there.
		if err := c.SetInputSettings(gameCaptureInput, gameCaptureSettings(), requestTimeout); err != nil {
			s.log.Warn("obs: could not re-lock Game Capture to dota2.exe", "err", err)
		}
		// Input names are global, so an existing one may live only in another scene, and then the
		// recorded scene has no capture and comes out black.
		_, err := c.GetSceneItemID(SceneName, gameCaptureInput, requestTimeout)
		switch classifySceneMembership(err) {
		case membershipInScene:
			return nil
		case membershipUnknown:
			s.log.Warn("obs: could not verify Game Capture is in the scene, leaving it in place", "err", err)
			return nil
		}
		s.log.Warn("obs: Game Capture exists but isn't in the scene, re-attaching it")
		if err := c.RemoveInput(gameCaptureInput, requestTimeout); err != nil {
			s.log.Warn("obs: could not remove the orphaned Game Capture; the scene may record black", "err", err)
			return nil
		}
	}
	if err := c.CreateInput(SceneName, gameCaptureInput, gameCaptureKind, gameCaptureSettings(), requestTimeout); err != nil {
		return fmt.Errorf("create %s: %w", gameCaptureInput, err)
	}
	s.log.Info("obs: created Game Capture locked to dota2.exe")
	return nil
}

// fitGameCaptureToCanvas gives the capture a bounds box the size of the canvas. Game Capture comes in
// at the game's native resolution, unscaled at the top left, so a 4K game on a 1080p canvas recorded
// only a quarter of the screen. It's re-applied on every connect, and a failure only warns: a cropped
// recording beats none.
func (s *SceneConfigurer) fitGameCaptureToCanvas(c client) {
	width, height := ParseResolution(s.settings.Get().Resolution)
	id, err := c.GetSceneItemID(SceneName, gameCaptureInput, requestTimeout)
	if err != nil {
		s.log.Warn("obs: could not find Game Capture's scene item, skipping the canvas fit", "err", err)
		return
	}
	fit := canvasFit{BoundsWidth: float64(width), BoundsHeight: float64(height)}
	if err := c.FitSceneItemToCanvas(SceneName, id, fit, requestTimeout); err != nil {
		s.log.Warn("obs: could not fit Game Capture to the canvas; capture may be cropped", "err", err)
		return
	}
	s.log.Info("obs: fit game capture to the canvas", "width", width, "height", height)
}

// ReconcileAudioInputs brings OBS's dotarec: inputs in line with the user's source list, or with attach
// false removes them all. A source that is switched off has no input either. Removing rather than
// muting is what releases the device: a muted WASAPI input still captures, and an idle OBS holding the
// output device was enough to stutter browser video. Failures are per-source and don't stop the rest,
// but some are reported, so the caller tries again rather than wait on audio that never comes: the
// input list failing, a capture failing to be created, or one that is switched off and could be neither
// removed nor muted.
func (s *SceneConfigurer) ReconcileAudioInputs(c client, attach bool) error {
	if c == nil {
		return errors.New("no OBS client")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var desired []settings.AudioSource
	if attach {
		desired = s.settings.Get().AudioSources
	}
	inputs, err := c.GetInputList(requestTimeout)
	if err != nil {
		s.log.Warn("obs: could not fetch the input list, skipping the audio reconcile", "err", err)
		return fmt.Errorf("fetch the input list: %w", err)
	}
	existing := ownedInputKinds(inputs)

	var failed error
	for _, source := range desired {
		if err := s.reconcileSource(c, source, existing); err != nil {
			failed = err
		}
	}
	for _, orphan := range inputsToRemove(desired, existing) {
		if err := c.RemoveInput(orphan, requestTimeout); err != nil {
			s.log.Warn("obs: could not remove an orphaned audio input", "input", orphan, "err", err)
			continue
		}
		s.log.Info("obs: removed an orphaned audio input", "input", orphan)
	}
	// Only probes present in the snapshot above are removed, so one a concurrent enumeration made after
	// it is never touched.
	for _, probe := range probeInputsToRemove(inputs) {
		if err := c.RemoveInput(probe, requestTimeout); err != nil {
			s.log.Debug("obs: could not remove an orphaned enumeration probe", "input", probe, "err", err)
		}
	}
	// OBS's built-in Desktop Audio and Mic/Aux are unmuted out of the box and would leak the whole
	// desktop mix and the microphone into every recording. A fresh install has neither, because OBS
	// only makes them on a first run and FirstRun is set before it. An install that began as 0.1.x can
	// have both. Muting is reversible and survives a restart, but it only keeps them out of the
	// recording: there, OBS holds both default devices for as long as it runs.
	for _, foreign := range foreignAudioInputs(inputs) {
		if err := c.SetInputMute(foreign, true, requestTimeout); err != nil {
			s.log.Warn("obs: could not mute a non-managed audio input", "input", foreign, "err", err)
		}
	}
	return failed
}

// reconcileSource brings one source's input in line, and fails only when the input it should have
// couldn't be created, or the one it shouldn't have may still be heard.
func (s *SceneConfigurer) reconcileSource(c client, source settings.AudioSource, existing map[string]string) error {
	name := ownedInputName(source)
	if source.Muted {
		if _, present := existing[name]; present {
			return s.switchOffInput(c, name)
		}
		return nil
	}
	kind := kindToOBSKind(source.Kind)
	if kind == "" {
		s.log.Warn("obs: audio source has an unknown kind, skipping", "input", name, "kind", source.Kind)
		return nil
	}
	if !isEffectiveSource(source) {
		// Creating it would make an input that captures nothing but still counts toward readiness.
		if _, present := existing[name]; present {
			if err := c.RemoveInput(name, requestTimeout); err == nil {
				s.log.Info("obs: removed an audio input whose source has no target", "input", name)
			}
		}
		return nil
	}

	existingKind, exists := existing[name]
	if exists && existingKind != kind {
		// An OBS input's kind is immutable, so a kind change has to recreate it.
		if err := c.RemoveInput(name, requestTimeout); err != nil {
			s.log.Warn("obs: could not remove an audio input to change its kind", "input", name, "err", err)
		}
		exists = false
	}
	if exists {
		if err := c.SetInputSettings(name, buildInputSettings(source), requestTimeout); err != nil {
			s.log.Warn("obs: could not update an audio input's settings", "input", name, "err", err)
		}
	} else {
		if err := c.CreateInput(SceneName, name, kind, buildInputSettings(source), requestTimeout); err != nil {
			s.log.Warn("obs: could not create an audio input", "input", name, "err", err)
			return fmt.Errorf("create the audio input %s: %w", name, err)
		}
		s.log.Info("obs: created an audio input", "input", name, "kind", kind)
	}

	// 1.0 is 100 percent, 0 dB.
	if err := c.SetInputVolume(name, float64(clampVolume(source.Volume))/100, requestTimeout); err != nil {
		s.log.Warn("obs: could not set an audio input's volume", "input", name, "err", err)
	}
	// An input can be muted from when its source was last switched off and OBS didn't remove it.
	if err := c.SetInputMute(name, false, requestTimeout); err != nil {
		s.log.Warn("obs: could not unmute an audio input", "input", name, "err", err)
	}
	return nil
}

// switchOffInput removes the input of a source that is switched off. One OBS won't remove is muted
// instead: the device stays open, but nothing of it reaches the recording.
func (s *SceneConfigurer) switchOffInput(c client, name string) error {
	err := c.RemoveInput(name, requestTimeout)
	if err == nil {
		s.log.Info("obs: removed an audio input that is switched off", "input", name)
		return nil
	}
	s.log.Warn("obs: could not remove an audio input that is switched off, muting it", "input", name, "err", err)
	if err := c.SetInputMute(name, true, requestTimeout); err != nil {
		return fmt.Errorf("switch off the audio input %s: %w", name, err)
	}
	return nil
}

func inputExists(inputs []inputInfo, name string) bool {
	for _, input := range inputs {
		if input.Name == name {
			return true
		}
	}
	return false
}

func ownedInputKinds(inputs []inputInfo) map[string]string {
	owned := map[string]string{}
	for _, input := range inputs {
		if strings.HasPrefix(input.Name, ownedPrefix) {
			owned[input.Name] = input.Kind
		}
	}
	return owned
}

func inputsToRemove(desired []settings.AudioSource, existing map[string]string) []string {
	wanted := map[string]struct{}{}
	for _, source := range desired {
		wanted[ownedInputName(source)] = struct{}{}
	}
	var remove []string
	for name := range existing {
		if _, keep := wanted[name]; !keep {
			remove = append(remove, name)
		}
	}
	return remove
}

func probeInputsToRemove(inputs []inputInfo) []string {
	var probes []string
	for _, input := range inputs {
		if strings.HasPrefix(input.Name, probePrefix) {
			probes = append(probes, input.Name)
		}
	}
	return probes
}

// foreignAudioInputs are the WASAPI inputs this app doesn't own.
func foreignAudioInputs(inputs []inputInfo) []string {
	var foreign []string
	for _, input := range inputs {
		if input.Name == "" || strings.HasPrefix(input.Name, ownedPrefix) || strings.HasPrefix(input.Name, probePrefix) {
			continue
		}
		if input.Kind == kindApplication || input.Kind == kindOutput || input.Kind == kindInput {
			foreign = append(foreign, input.Name)
		}
	}
	return foreign
}
