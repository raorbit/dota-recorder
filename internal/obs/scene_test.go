package obs

import (
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

func source(id, kind, target string) settings.AudioSource {
	return settings.AudioSource{ID: id, Kind: kind, Target: target, Label: "label", Volume: 100}
}

func off(source settings.AudioSource) settings.AudioSource {
	source.Muted = true
	return source
}

func newConfigurer(t *testing.T, sources ...settings.AudioSource) *SceneConfigurer {
	t.Helper()
	return NewSceneConfigurer(newTestSettings(t, audioSources(sources...)), quietLog())
}

func TestInputExistsIsTrueOnlyWhenTheNameIsPresent(t *testing.T) {
	inputs := []inputInfo{{Name: gameCaptureInput}, {Name: "Mic"}}

	if !inputExists(inputs, gameCaptureInput) || inputExists(inputs, "Other") || inputExists(nil, "x") {
		t.Fatal("inputExists is wrong")
	}
}

// A timeout must never drive the destructive remove and recreate, or a transient hiccup would destroy
// a live, correctly placed Game Capture mid-recording.
func TestSceneMembershipDistinguishesATimeoutFromNotInScene(t *testing.T) {
	for _, c := range []struct {
		err  error
		want sceneMembership
	}{
		{nil, membershipInScene},
		{errTimeout, membershipUnknown},
		{errConnectionLost, membershipUnknown},
		{&rejectedError{message: "not found"}, membershipNotInScene},
	} {
		if got := classifySceneMembership(c.err); got != c.want {
			t.Errorf("%v: got %v, want %v", c.err, got, c.want)
		}
	}
}

func TestGameCaptureSettingsLockCaptureToTheDotaWindow(t *testing.T) {
	got := gameCaptureSettings()

	if got["capture_mode"] != "window" || got["window"] != "Dota 2:SDL_app:dota2.exe" || got["priority"] != 2 || got["limit_framerate"] != true {
		t.Fatalf("settings = %v", got)
	}
}

func TestKindMappingCoversTheThreeWasapiKinds(t *testing.T) {
	for kind, want := range map[string]string{
		"application": "wasapi_process_output_capture",
		"output":      "wasapi_output_capture",
		"input":       "wasapi_input_capture",
		"bogus":       "",
		"":            "",
	} {
		if got := kindToOBSKind(kind); got != want {
			t.Errorf("kindToOBSKind(%q) = %q, want %q", kind, got, want)
		}
	}
}

func TestOwnedInputNameIsThePrefixPlusTheID(t *testing.T) {
	if got := ownedInputName(source("abc-123", "output", "default")); got != "dotarec:abc-123" {
		t.Fatalf("got %q", got)
	}
}

func TestBuildSettingsForDevicesCarryTheDeviceID(t *testing.T) {
	out := buildInputSettings(source("1", "output", "{0.0.0}.{guid}"))
	if out["device_id"] != "{0.0.0}.{guid}" || out["window"] != nil {
		t.Fatalf("settings = %v", out)
	}
	in := buildInputSettings(source("2", "input", "mic-id"))
	if in["device_id"] != "mic-id" {
		t.Fatalf("settings = %v", in)
	}
}

func TestBuildSettingsTurnsDeviceTimingOffForDesktopOnly(t *testing.T) {
	if got := buildInputSettings(source("1", "output", "default")); got["use_device_timing"] != false {
		t.Fatalf("settings = %v", got)
	}
	if got := buildInputSettings(source("2", "input", "default")); got["use_device_timing"] != nil {
		t.Fatalf("settings = %v", got)
	}
}

func TestBuildSettingsDefaultsABlankTarget(t *testing.T) {
	for _, target := range []string{"", "  "} {
		if got := buildInputSettings(source("1", "output", target)); got["device_id"] != "default" {
			t.Fatalf("settings = %v", got)
		}
	}
}

func TestBuildSettingsForAnApplicationCarriesTheWindowAndExePriority(t *testing.T) {
	got := buildInputSettings(source("1", "application", "::Discord.exe"))

	if got["window"] != "::Discord.exe" || got["priority"] != 2 || got["device_id"] != nil {
		t.Fatalf("settings = %v", got)
	}
}

func TestInputsToRemoveDropsOwnedInputsNotDesired(t *testing.T) {
	desired := []settings.AudioSource{source("keep", "output", "default"), source("also", "input", "")}
	existing := map[string]string{"dotarec:keep": "", "dotarec:also": "", "dotarec:orphan": ""}

	if got := inputsToRemove(desired, existing); len(got) != 1 || got[0] != "dotarec:orphan" {
		t.Fatalf("got %v", got)
	}
	if got := inputsToRemove(nil, map[string]string{"dotarec:a": "", "dotarec:b": ""}); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestOwnedInputKindsKeepsOnlyPrefixedNames(t *testing.T) {
	got := ownedInputKinds([]inputInfo{{Name: "dotarec:a", Kind: "k"}, {Name: "Game Capture"}, {Name: "dotarec:b"}, {}})

	if len(got) != 2 || got["dotarec:a"] != "k" {
		t.Fatalf("got %v", got)
	}
}

func TestForeignAudioInputsPicksTheBuiltinGlobalsButNotOurOwn(t *testing.T) {
	got := foreignAudioInputs([]inputInfo{
		{"Desktop Audio", kindOutput},
		{"Mic/Aux", kindInput},
		{"dotarec:builtin-desktop", kindOutput},
		{"dotarec:abc", kindApplication},
		{probePrefix + "xyz", kindInput},
		{gameCaptureInput, gameCaptureKind},
		{"no-kind", ""},
		{"", kindOutput},
	})

	if !slices.Equal(got, []string{"Desktop Audio", "Mic/Aux"}) {
		t.Fatalf("got %v", got)
	}
}

func TestProbeInputsToRemovePicksOnlyProbes(t *testing.T) {
	got := probeInputsToRemove([]inputInfo{
		{probePrefix + "1", kindInput},
		{probePrefix + "2", kindOutput},
		{"Desktop Audio", kindOutput},
		{"dotarec:abc", kindApplication},
		{gameCaptureInput, gameCaptureKind},
		{},
	})

	if !slices.Equal(got, []string{probePrefix + "1", probePrefix + "2"}) {
		t.Fatalf("got %v", got)
	}
}

func TestReconcileMutesForeignGlobalsAndSweepsStaleProbes(t *testing.T) {
	configurer := newConfigurer(t)
	stale := probePrefix + "stale"
	c := newFakeClient()
	c.inputs = []inputInfo{{"Desktop Audio", kindOutput}, {stale, kindInput}}

	configurer.ReconcileAudioInputs(c, true)

	if !c.called("SetInputMute:Desktop Audio:true") {
		t.Errorf("calls = %v", c.order())
	}
	if !c.called("RemoveInput:" + stale) {
		t.Errorf("calls = %v", c.order())
	}
	if c.called("SetInputMute:"+stale+":true") || c.called("RemoveInput:Desktop Audio") {
		t.Errorf("calls = %v", c.order())
	}
}

func TestReconcileDetachedRemovesOwnedInputsAndCreatesNone(t *testing.T) {
	configurer := newConfigurer(t, source("game", "output", "default"))
	c := newFakeClient()
	c.inputs = []inputInfo{{"dotarec:game", kindOutput}, {"Desktop Audio", kindOutput}}

	configurer.ReconcileAudioInputs(c, false)

	if !c.called("RemoveInput:dotarec:game") {
		t.Errorf("calls = %v", c.order())
	}
	if c.count("CreateInput") != 0 {
		t.Errorf("calls = %v", c.order())
	}
	if !c.called("SetInputMute:Desktop Audio:true") {
		t.Errorf("calls = %v", c.order())
	}
}

func TestReconcileAttachedCreatesTheConfiguredInputs(t *testing.T) {
	configurer := newConfigurer(t, source("game", "output", "default"))
	c := newFakeClient()

	configurer.ReconcileAudioInputs(c, true)

	if !c.called("CreateInput:" + SceneName + ":dotarec:game:" + kindOutput) {
		t.Errorf("calls = %v", c.order())
	}
	if c.count("RemoveInput") != 0 {
		t.Errorf("calls = %v", c.order())
	}
	if !c.called("SetInputVolume:dotarec:game") || !c.called("SetInputMute:dotarec:game:false") {
		t.Errorf("calls = %v", c.order())
	}
}

func TestReconcileRecreatesAnInputWhoseKindChanged(t *testing.T) {
	configurer := newConfigurer(t, source("game", "output", "default"))
	c := newFakeClient()
	c.inputs = []inputInfo{{"dotarec:game", kindApplication}}

	configurer.ReconcileAudioInputs(c, true)

	if !c.called("RemoveInput:dotarec:game") || c.count("CreateInput") != 1 {
		t.Errorf("calls = %v", c.order())
	}
}

func TestReconcileOverlaysAnExistingInput(t *testing.T) {
	configurer := newConfigurer(t, source("game", "output", "default"))
	c := newFakeClient()
	c.inputs = []inputInfo{{"dotarec:game", kindOutput}}

	configurer.ReconcileAudioInputs(c, true)

	if c.count("CreateInput") != 0 || !c.called("SetInputSettings:dotarec:game") {
		t.Errorf("calls = %v", c.order())
	}
}

func TestReconcileRemovesAnInputWhoseSourceLostItsTarget(t *testing.T) {
	configurer := newConfigurer(t, source("game", "application", ""))
	c := newFakeClient()
	c.inputs = []inputInfo{{"dotarec:game", kindApplication}}

	configurer.ReconcileAudioInputs(c, true)

	if !c.called("RemoveInput:dotarec:game") || c.count("CreateInput") != 0 {
		t.Errorf("calls = %v", c.order())
	}
}

// A muted input still holds its device open, which Windows shows as the microphone being in use.
func TestReconcileCreatesNoInputForASourceThatIsSwitchedOff(t *testing.T) {
	// The settings of a fresh install: Dota on, the microphone and the desktop off.
	configurer := NewSceneConfigurer(newTestSettings(t, nil), quietLog())
	c := newFakeClient()

	if err := configurer.ReconcileAudioInputs(c, true); err != nil {
		t.Fatal(err)
	}

	if c.count("CreateInput") != 1 || c.count("CreateInput:"+SceneName+":"+ownedPrefix+settings.BuiltinMicrophoneID) != 0 ||
		c.count("CreateInput:"+SceneName+":"+ownedPrefix+settings.BuiltinDesktopID) != 0 {
		t.Errorf("calls = %v, want only Dota's capture", c.order())
	}
}

func TestReconcileRemovesTheInputOfASourceSwitchedOff(t *testing.T) {
	mic := off(source("mic", "input", "default"))
	name := ownedInputName(mic)
	for _, tc := range []struct {
		title     string
		removeErr error
		muteErr   error
		wantMute  bool
		wantErr   bool
	}{
		{title: "removed"},
		{title: "muted when OBS won't remove it", removeErr: errTimeout, wantMute: true},
		{title: "reported when it may still be heard", removeErr: errTimeout, muteErr: errTimeout, wantMute: true, wantErr: true},
	} {
		t.Run(tc.title, func(t *testing.T) {
			c := newFakeClient()
			c.inputs = []inputInfo{{name, kindInput}}
			c.removeErr, c.muteErr = tc.removeErr, tc.muteErr

			err := newConfigurer(t, mic).ReconcileAudioInputs(c, true)

			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v", err)
			}
			if c.count("RemoveInput:"+name) != 1 || c.called("SetInputMute:"+name+":true") != tc.wantMute {
				t.Errorf("calls = %v", c.order())
			}
			if c.count("CreateInput") != 0 || c.called("SetInputMute:"+name+":false") {
				t.Errorf("calls = %v, want it never opened", c.order())
			}
		})
	}
}

func TestReconcileKeepsACaptureWhoseVolumeAndMuteFailed(t *testing.T) {
	c := newFakeClient()
	c.volumeErr, c.muteErr = errTimeout, errTimeout

	if err := newConfigurer(t, source("mic", "input", "default")).ReconcileAudioInputs(c, true); err != nil {
		t.Errorf("the capture is there: %v", err)
	}
	if c.count("CreateInput") != 1 || c.count("RemoveInput") != 0 {
		t.Errorf("calls = %v", c.order())
	}
}

func TestReconcileSkipsAnUnknownKind(t *testing.T) {
	configurer := newConfigurer(t, source("x", "bogus", "t"))
	c := newFakeClient()

	configurer.ReconcileAudioInputs(c, true)

	if c.count("CreateInput") != 0 {
		t.Errorf("calls = %v", c.order())
	}
}

// Only what leaves a wanted capture missing is reported: the caller retries on it, and an attach taken
// as done while the capture is missing never records.
func TestReconcileReportsWhatLeavesACaptureMissing(t *testing.T) {
	game := source("game", "output", "default")

	c := newFakeClient()
	c.inputsErr = errTimeout
	if err := newConfigurer(t, game).ReconcileAudioInputs(c, true); err == nil {
		t.Error("an unread input list must be reported")
	}

	c = newFakeClient()
	c.createErr = &rejectedError{message: "request CreateInput: ResourceCreationFailed (700)"}
	if err := newConfigurer(t, game).ReconcileAudioInputs(c, true); err == nil {
		t.Error("a capture that wasn't created must be reported")
	}

	c = newFakeClient()
	c.removeErr = errTimeout
	c.inputs = []inputInfo{{"dotarec:old", kindOutput}}
	if err := newConfigurer(t, game).ReconcileAudioInputs(c, true); err != nil {
		t.Errorf("a stale input left behind doesn't stop the capture: %v", err)
	}
}

func TestEnsureSceneReadyReportsAnAudioFailureWithoutFailingTheScene(t *testing.T) {
	configurer := newConfigurer(t, source("game", "output", "default"))
	c := newFakeClient()
	c.scenes = []string{SceneName}
	c.inputs = []inputInfo{{gameCaptureInput, gameCaptureKind}}
	c.createErr = &rejectedError{message: "request CreateInput: ResourceCreationFailed (700)"}

	audioApplied, err := configurer.EnsureSceneReady(c, true)

	if err != nil {
		t.Fatalf("video without audio is still useful: %v", err)
	}
	if audioApplied {
		t.Fatal("the missing capture must be reported")
	}
	if !c.called("SetCurrentProgramScene:" + SceneName) {
		t.Errorf("calls = %v", c.order())
	}
}

func TestEnsureSceneReadyCreatesWhatIsMissingAndActivates(t *testing.T) {
	configurer := newConfigurer(t)
	c := newFakeClient()

	if _, err := configurer.EnsureSceneReady(c, false); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"CreateScene:" + SceneName,
		"CreateInput:" + SceneName + ":" + gameCaptureInput + ":" + gameCaptureKind,
		"FitSceneItemToCanvas",
		"SetCurrentProgramScene:" + SceneName,
	} {
		if !c.called(want) {
			t.Errorf("missing %q in %v", want, c.order())
		}
	}
}

// A user who already has the scene is left alone, and a stale capture input is corrected in place on
// every connect.
func TestEnsureSceneReadyLeavesWhatExistsAndReassertsTheWindowLock(t *testing.T) {
	configurer := newConfigurer(t)
	c := newFakeClient()
	c.scenes = []string{SceneName}
	c.inputs = []inputInfo{{gameCaptureInput, gameCaptureKind}}

	if _, err := configurer.EnsureSceneReady(c, false); err != nil {
		t.Fatal(err)
	}

	if c.count("CreateScene") != 0 || c.count("CreateInput") != 0 {
		t.Errorf("calls = %v", c.order())
	}
	if !c.called("SetInputSettings:" + gameCaptureInput) {
		t.Errorf("calls = %v", c.order())
	}
}

func TestAGameCaptureInAnotherSceneIsReattached(t *testing.T) {
	configurer := newConfigurer(t)
	c := newFakeClient()
	c.scenes = []string{SceneName}
	c.inputs = []inputInfo{{gameCaptureInput, gameCaptureKind}}
	c.itemErr = &rejectedError{message: "no such item"}

	configurer.ensureGameCaptureInput(c)

	if !c.called("RemoveInput:"+gameCaptureInput) || c.count("CreateInput") != 1 {
		t.Errorf("calls = %v", c.order())
	}
}

func TestATimeoutCheckingTheSceneNeverDestroysTheCapture(t *testing.T) {
	configurer := newConfigurer(t)
	c := newFakeClient()
	c.scenes = []string{SceneName}
	c.inputs = []inputInfo{{gameCaptureInput, gameCaptureKind}}
	c.itemErr = errTimeout

	if err := configurer.ensureGameCaptureInput(c); err != nil {
		t.Fatal(err)
	}

	if c.called("RemoveInput:"+gameCaptureInput) || c.count("CreateInput") != 0 {
		t.Errorf("calls = %v", c.order())
	}
}

func TestFitFailureOnlyWarns(t *testing.T) {
	configurer := newConfigurer(t)
	c := newFakeClient()
	c.scenes = []string{SceneName}
	c.itemErr = errTimeout

	if _, err := configurer.EnsureSceneReady(c, false); err != nil {
		t.Fatalf("a cropped recording beats none: %v", err)
	}
	if c.count("FitSceneItemToCanvas") != 0 {
		t.Errorf("calls = %v", c.order())
	}
}

const shotPrefix = "dotarec-test-shot-"

func answerShot(c *fakeClient, err error, bytes []byte) {
	c.shotErr = err
	c.shotBytes = bytes
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if path == "" {
		t.Fatal("no path was requested")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestNoActiveSceneShootsNothing(t *testing.T) {
	for _, c := range []*fakeClient{newFakeClient(), newFakeClient()} {
		c.programScene = " "
		outcome, _, err := screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, nil)
		if err != nil || outcome != shotNoScene {
			t.Fatalf("outcome = %v, err = %v", outcome, err)
		}
		if c.count("SaveSourceScreenshot") != 0 {
			t.Error("nothing should be shot")
		}
	}
}

// An unanswered lookup is "no scene" too, not a refusal, so it can't read as a dead renderer.
func TestAnUnansweredSceneLookupIsNoScene(t *testing.T) {
	c := newFakeClient()
	c.sceneErr = errTimeout

	outcome, _, err := screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, nil)

	if err != nil || outcome != shotNoScene {
		t.Fatalf("outcome = %v, err = %v", outcome, err)
	}
}

func TestAnUnsuccessfulScreenshotIsRefusedSkipsTheReaderAndDeletesTheTempFile(t *testing.T) {
	c := newFakeClient()
	answerShot(c, &rejectedError{message: "no"}, nil)
	var ran atomic.Bool

	outcome, _, err := screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, func(string) (float64, error) {
		ran.Store(true)
		return 0, nil
	})

	if err != nil || outcome != shotRefused || ran.Load() {
		t.Fatalf("outcome = %v, err = %v, ran = %v", outcome, err, ran.Load())
	}
	assertGone(t, c.shotPath)
}

func TestAScreenshotTimeoutIsRefused(t *testing.T) {
	c := newFakeClient()
	answerShot(c, errTimeout, nil)

	outcome, _, err := screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, nil)

	if err != nil || outcome != shotRefused {
		t.Fatalf("outcome = %v, err = %v", outcome, err)
	}
	assertGone(t, c.shotPath)
}

func TestASuccessfulButEmptyFileIsRefused(t *testing.T) {
	c := newFakeClient()

	outcome, _, err := screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, nil)

	if err != nil || outcome != shotRefused {
		t.Fatalf("outcome = %v, err = %v", outcome, err)
	}
	assertGone(t, c.shotPath)
}

func TestASavedImageRunsTheReaderWhileTheFileExistsThenDeletesIt(t *testing.T) {
	c := newFakeClient()
	answerShot(c, nil, []byte{1, 2, 3})

	outcome, value, err := screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, func(path string) (float64, error) {
		info, statErr := os.Stat(path)
		if statErr != nil {
			return 0, statErr
		}
		return float64(info.Size()), nil
	})

	if err != nil || outcome != shotSaved || value != 3 {
		t.Fatalf("outcome = %v, value = %v, err = %v", outcome, value, err)
	}
	assertGone(t, c.shotPath)
}

func TestAReaderFailurePropagatesAndStillDeletesTheTempFile(t *testing.T) {
	c := newFakeClient()
	answerShot(c, nil, []byte{1})
	undecodable := errors.New("undecodable")

	_, _, err := screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, func(string) (float64, error) {
		return 0, undecodable
	})

	if !errors.Is(err, undecodable) {
		t.Fatalf("err = %v", err)
	}
	assertGone(t, c.shotPath)
}

func TestTheCallersSizeFormatAndPrefixReachOBS(t *testing.T) {
	c := newFakeClient()
	answerShot(c, nil, []byte{1})

	screenshotProgramScene(c, shotPrefix, "png", 64, 36, readinessTimeout, nil)

	if !c.called("SaveSourceScreenshot:" + SceneName + ":png:64x36") {
		t.Errorf("calls = %v", c.order())
	}
	name := filepath.Base(c.shotPath)
	if !strings.HasPrefix(name, shotPrefix) || !strings.HasSuffix(name, ".png") {
		t.Errorf("name = %q", name)
	}
}

func solid(c color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, c)
		}
	}
	return img
}

func TestMeanLumaOfBlackIsZero(t *testing.T) {
	if got := meanLuma(solid(color.Black)); got != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestMeanLumaOfWhiteIsMax(t *testing.T) {
	if got := meanLuma(solid(color.White)); got < 254.5 || got > 255.5 {
		t.Fatalf("got %v", got)
	}
}

func TestMeanLumaOfMidGrayIsAboutHalf(t *testing.T) {
	if got := meanLuma(solid(color.RGBA{128, 128, 128, 255})); got < 127.5 || got > 128.5 {
		t.Fatalf("got %v", got)
	}
}

// Why the threshold is so low: even one bright row over a dark frame must clear it.
func TestABrightHudRowLiftsADarkFrameAboveTheThreshold(t *testing.T) {
	img := solid(color.Black)
	for x := range 8 {
		img.Set(x, 0, color.White)
	}
	if got := meanLuma(img); got <= blackLumaThreshold {
		t.Fatalf("got %v", got)
	}
}

type countingPublisher struct{ calls atomic.Int64 }

func (p *countingPublisher) PublishStatus() { p.calls.Add(1) }

func newGuard(health *Health, publisher *countingPublisher, luma float64, ok bool) *BlackFrameGuard {
	return &BlackFrameGuard{health: health, publisher: publisher, log: quietLog(),
		sampleLuma: func() (float64, bool) { return luma, ok }}
}

func TestRunCheckFlagsAndPublishesWhenBlackWhileRecording(t *testing.T) {
	health := &Health{}
	health.SetRecording(true)
	publisher := &countingPublisher{}

	guard := newGuard(health, publisher, 0.4, true)
	defer guard.Stop()

	for range blackSamples - 1 { // a fade to black looks the same, so it takes several
		guard.runCheck()
		if health.IsCaptureBlack() {
			t.Fatal("flagged too soon")
		}
	}
	guard.runCheck()

	if !health.IsCaptureBlack() || publisher.calls.Load() != 1 {
		t.Fatalf("black = %v, published = %d", health.IsCaptureBlack(), publisher.calls.Load())
	}
}

func TestRunCheckClearsTheFlagWhenBright(t *testing.T) {
	health := &Health{}
	health.SetRecording(true)
	health.SetCaptureBlack(true)

	newGuard(health, &countingPublisher{}, 120, true).runCheck()

	if health.IsCaptureBlack() {
		t.Fatal("expected the flag cleared")
	}
}

func TestRunCheckSkipsWhenNotRecording(t *testing.T) {
	health := &Health{}
	publisher := &countingPublisher{}

	newGuard(health, publisher, 0, true).runCheck()

	if health.IsCaptureBlack() || publisher.calls.Load() != 0 {
		t.Fatalf("black = %v, published = %d", health.IsCaptureBlack(), publisher.calls.Load())
	}
}

func TestRunCheckDoesNotFlagWhenTheSampleIsUnavailable(t *testing.T) {
	health := &Health{}
	health.SetRecording(true)
	publisher := &countingPublisher{}

	newGuard(health, publisher, 0, false).runCheck()

	if health.IsCaptureBlack() || publisher.calls.Load() != 0 {
		t.Fatalf("black = %v, published = %d", health.IsCaptureBlack(), publisher.calls.Load())
	}
}

func TestArmCheckClearsAStaleWarningAtOnce(t *testing.T) {
	health := &Health{}
	health.SetCaptureBlack(true)
	guard := newGuard(health, &countingPublisher{}, 120, true)
	defer guard.Stop()

	guard.ArmCheck()

	if health.IsCaptureBlack() {
		t.Fatal("a fresh recording is assumed good until proven black")
	}
}

func writePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, img); err != nil {
		t.Fatal(err)
	}
}

func TestSampleMeasuresTheSavedSceneFrameAndCleansUp(t *testing.T) {
	c := newFakeClient()
	c.shotHook = func(path string) { writePNG(t, path, solid(color.Black)) }
	guard := &BlackFrameGuard{log: quietLog()}

	luma, ok := guard.sampleProgramSceneLuma(c)

	if !ok || luma != 0 {
		t.Fatalf("luma = %v, ok = %v", luma, ok)
	}
	if !strings.HasPrefix(filepath.Base(c.shotPath), blackTempPrefix) {
		t.Errorf("temp name = %q", c.shotPath)
	}
	assertGone(t, c.shotPath)
}

// A refusal is the render probe's signal, not black.
func TestSampleIsUnknownWhenTheScreenshotIsRefused(t *testing.T) {
	c := newFakeClient()
	c.shotErr = &rejectedError{message: "no"}
	guard := &BlackFrameGuard{log: quietLog()}

	if _, ok := guard.sampleProgramSceneLuma(c); ok {
		t.Fatal("expected unknown")
	}
	assertGone(t, c.shotPath)
}

func TestSampleIsUnknownWithNoActiveScene(t *testing.T) {
	c := newFakeClient()
	c.programScene = ""
	guard := &BlackFrameGuard{log: quietLog()}

	if _, ok := guard.sampleProgramSceneLuma(c); ok {
		t.Fatal("expected unknown")
	}
	if c.shotPath != "" {
		t.Error("nothing should have been shot")
	}
}

func TestThumbnailIsSavedUnderTheVideoDirectory(t *testing.T) {
	f := newControllerFixture(t, func(s *settings.Settings) { s.VideoDir = t.TempDir() })
	thumbs := NewThumbnails(f.controller, f.controller.settings, quietLog())

	path, err := thumbs.CaptureCurrentScene("abc")

	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(f.controller.settings.Get().VideoDir, "thumbs", "abc.jpg")
	if path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if !f.client.called("SaveSourceScreenshot:" + SceneName + ":jpg:480x270") {
		t.Errorf("calls = %v", f.client.order())
	}
}

func TestThumbnailFailsWithoutAConnectionOrAScene(t *testing.T) {
	f := newControllerFixture(t, func(s *settings.Settings) { s.VideoDir = t.TempDir() })
	thumbs := NewThumbnails(f.controller, f.controller.settings, quietLog())

	f.client.programScene = ""
	if _, err := thumbs.CaptureCurrentScene("abc"); err == nil {
		t.Error("expected a failure with no scene")
	}

	f.controller.setClient(nil)
	if _, err := thumbs.CaptureCurrentScene("abc"); err == nil {
		t.Error("expected a failure with no connection")
	}
}
