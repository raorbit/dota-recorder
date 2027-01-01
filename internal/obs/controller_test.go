package obs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// fakeClient is an in-memory OBS. Each call is logged with its time budget, and a test sets the fields
// or hooks it cares about.
type fakeClient struct {
	mu      sync.Mutex
	calls   []string
	budgets map[string][]time.Duration

	programScene string
	sceneErr     error
	scenes       []string
	inputs       []inputInfo
	inputsErr    error
	createErr    error
	muted        map[string]bool
	itemID       int
	itemErr      error
	version      versionInfo
	versionErr   error
	status       recordStatus
	statusErr    error
	stopPath     string
	stopErr      error
	onStop       func()
	onStart      func() error
	startErr     error
	shotErr      error
	shotBytes    []byte
	shotPath     string
	shotHook     func(path string)
	removeErr    error
	volumeErr    error
	muteErr      error
	hiddenErr    error
	items        []propertyItem
	itemsErr     error
	previewURI   string
	previewErr   error
	closed       atomic.Int64
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		budgets:      map[string][]time.Duration{},
		programScene: SceneName,
		muted:        map[string]bool{},
		itemID:       7,
		version:      versionInfo{RPCVersion: supportedRPCVersion},
	}
}

func (f *fakeClient) record(name string, budget time.Duration, detail ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := name
	if len(detail) > 0 {
		entry += fmt.Sprint(detail...)
	}
	f.calls = append(f.calls, entry)
	f.budgets[name] = append(f.budgets[name], budget)
}

func (f *fakeClient) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if strings.HasPrefix(call, name) {
			n++
		}
	}
	return n
}

func (f *fakeClient) called(entry string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, entry)
}

func (f *fakeClient) order() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeClient) budgetsOf(name string) []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.budgets[name]...)
}

func (f *fakeClient) GetVersion(d time.Duration) (versionInfo, error) {
	f.record("GetVersion", d)
	return f.version, f.versionErr
}

func (f *fakeClient) GetCurrentProgramScene(d time.Duration) (string, error) {
	f.record("GetCurrentProgramScene", d)
	return f.programScene, f.sceneErr
}

func (f *fakeClient) GetSceneList(d time.Duration) ([]string, error) {
	f.record("GetSceneList", d)
	return f.scenes, nil
}

func (f *fakeClient) CreateScene(name string, d time.Duration) error {
	f.record("CreateScene", d, ":", name)
	return nil
}

func (f *fakeClient) SetCurrentProgramScene(name string, d time.Duration) error {
	f.record("SetCurrentProgramScene", d, ":", name)
	return nil
}

func (f *fakeClient) GetInputList(d time.Duration) ([]inputInfo, error) {
	f.record("GetInputList", d)
	return f.inputs, f.inputsErr
}

func (f *fakeClient) CreateInput(scene, name, kind string, settings map[string]any, d time.Duration) error {
	f.record("CreateInput", d, ":", scene, ":", name, ":", kind)
	return f.createErr
}

func (f *fakeClient) CreateHiddenInput(scene, name, kind string, d time.Duration) error {
	f.record("CreateHiddenInput", d, ":", scene, ":", kind)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hiddenErr == nil {
		f.inputs = append(f.inputs, inputInfo{Name: name, Kind: kind})
	}
	return f.hiddenErr
}

func (f *fakeClient) GetInputPropertyItems(input, property string, d time.Duration) ([]propertyItem, error) {
	f.record("GetInputPropertyItems", d, ":", property)
	return f.items, f.itemsErr
}

func (f *fakeClient) GetSourceScreenshot(source, format string, width, height int, d time.Duration) (string, error) {
	f.record("GetSourceScreenshot", d, ":", source, ":", format, ":", width, "x", height)
	return f.previewURI, f.previewErr
}

func (f *fakeClient) RemoveInput(name string, d time.Duration) error {
	f.record("RemoveInput", d, ":", name)
	return f.removeErr
}

func (f *fakeClient) SetInputSettings(name string, settings map[string]any, d time.Duration) error {
	f.record("SetInputSettings", d, ":", name)
	return nil
}

func (f *fakeClient) SetInputVolume(name string, multiplier float64, d time.Duration) error {
	f.record("SetInputVolume", d, ":", name)
	return f.volumeErr
}

func (f *fakeClient) SetInputMute(name string, muted bool, d time.Duration) error {
	f.record("SetInputMute", d, ":", name, ":", muted)
	return f.muteErr
}

func (f *fakeClient) GetInputMute(name string, d time.Duration) (bool, error) {
	f.record("GetInputMute", d, ":", name)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.muted[name], nil
}

func (f *fakeClient) GetSceneItemID(scene, source string, d time.Duration) (int, error) {
	f.record("GetSceneItemID", d)
	return f.itemID, f.itemErr
}

func (f *fakeClient) FitSceneItemToCanvas(scene string, itemID int, fit canvasFit, d time.Duration) error {
	f.record("FitSceneItemToCanvas", d)
	return nil
}

func (f *fakeClient) StartRecord(d time.Duration) error {
	f.record("StartRecord", d)
	if f.onStart != nil {
		return f.onStart()
	}
	return f.startErr
}

func (f *fakeClient) StopRecord(d time.Duration) (string, error) {
	f.record("StopRecord", d)
	if f.onStop != nil {
		f.onStop()
	}
	return f.stopPath, f.stopErr
}

func (f *fakeClient) GetRecordStatus(d time.Duration) (recordStatus, error) {
	f.record("GetRecordStatus", d)
	return f.status, f.statusErr
}

func (f *fakeClient) SaveSourceScreenshot(source, format, path string, width, height int, d time.Duration) error {
	f.record("SaveSourceScreenshot", d, ":", source, ":", format, ":", width, "x", height)
	f.mu.Lock()
	f.shotPath = path
	hook, bytes, err := f.shotHook, f.shotBytes, f.shotErr
	f.mu.Unlock()
	if hook != nil {
		hook(path)
	} else if len(bytes) > 0 {
		os.WriteFile(path, bytes, 0o644)
	}
	return err
}

func (f *fakeClient) Close() { f.closed.Add(1) }

type fakeScene struct {
	mu       sync.Mutex
	ensure   []bool
	reconc   []bool
	ensErr   error
	audioErr error
}

func (f *fakeScene) EnsureSceneReady(_ client, attach bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensure = append(f.ensure, attach)
	return f.audioErr == nil, f.ensErr
}

func (f *fakeScene) ReconcileAudioInputs(_ client, attach bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reconc = append(f.reconc, attach)
	return f.audioErr
}

func (f *fakeScene) reconciled() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.reconc...)
}

func newTestSettings(t *testing.T, mutate func(*settings.Settings)) *settings.Store {
	t.Helper()
	store, err := settings.Load(t.TempDir(), `C:\videos`, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		if err := store.Update(mutate); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

type controllerFixture struct {
	controller *Controller
	health     *Health
	events     *Events
	scene      *fakeScene
	client     *fakeClient
	nanos      *atomic.Int64
}

func audioSources(sources ...settings.AudioSource) func(*settings.Settings) {
	return func(s *settings.Settings) { s.AudioSources = sources }
}

var dotaAudio = settings.AudioSource{ID: "a", Kind: "application", Target: "::dota2.exe", Label: "Dota", Volume: 100}

// newControllerFixture builds a Controller already connected to a fake.
func newControllerFixture(t *testing.T, mutate func(*settings.Settings)) *controllerFixture {
	t.Helper()
	store := newTestSettings(t, mutate)
	health := &Health{}
	var nanos atomic.Int64
	clk := clock.New(nanos.Load, func() int64 { return time.Now().UnixMilli() })
	events := NewEvents(health, clk, quietLog())
	scene := &fakeScene{}
	fake := newFakeClient()
	controller := newController(store, health, events, scene, func(connectConfig) (client, error) {
		return fake, nil
	}, clk, quietLog())
	controller.setClient(fake)
	health.SetConnected(true)
	return &controllerFixture{controller: controller, health: health, events: events, scene: scene, client: fake, nanos: &nanos}
}

func confirmOnStart(f *controllerFixture) {
	f.client.onStart = func() error {
		f.events.HandleRecordState(OutputStarted, "")
		return nil
	}
}

func TestStartRecordingResetsAStaleAnchorBeforeStarting(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.events.HandleRecordState(OutputStarted, "")
	f.events.HandleRecordState(OutputStopped, `C:\videos\match1.mkv`)
	if _, ok := f.events.RecordConfirmedWallMillis(); !ok {
		t.Fatal("the anchor is sticky across STOPPED, which is why the start must reset it")
	}
	f.health.SetConnected(false)

	if err := f.controller.StartRecording(); err == nil {
		t.Fatal("expected a failure while disconnected")
	}

	if _, ok := f.events.RecordConfirmedWallMillis(); ok {
		t.Fatal("the previous match's anchor must be gone")
	}
}

// A failed corrective stop must keep the flag, or every later match would skip it and silently fail.
func TestWhenTheCorrectiveStopTimesOutTheFlagIsKeptForARetry(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.stopErr = errTimeout
	f.health.SetRecording(true)

	if err := f.controller.StartRecording(); err == nil {
		t.Fatal("expected a failure")
	}

	if !f.health.IsRecording() {
		t.Error("the flag must stay so the next match retries")
	}
	if f.client.count("StartRecord") != 0 {
		t.Error("no StartRecord OBS would reject while still recording")
	}
}

func TestWhenTheCorrectiveStopSucceedsItThenStarts(t *testing.T) {
	f := newControllerFixture(t, nil)
	confirmOnStart(f)
	// OBS reports OUTPUT_STOPPED for a stop it accepted, and the start waits for it.
	f.client.onStop = func() {
		f.events.HandleRecordState(OutputStopped, `C:\videos\dangling.mkv`)
		f.nanos.Add(int64(stopSettle))
	}
	f.health.SetRecording(true)

	if err := f.controller.StartRecording(); err != nil {
		t.Fatalf("StartRecording: %v", err)
	}

	order := f.client.order()
	if len(order) != 2 || order[0] != "StopRecord" || order[1] != "StartRecord" {
		t.Fatalf("order = %v", order)
	}
	if !f.health.IsRecording() {
		t.Error("recording should be set by the confirmation")
	}
}

// OUTPUT_STOPPED landing during the corrective stop is benign, so the new recording proceeds.
func TestWhenTheCorrectiveStopRacesANativeStopTheNewRecordingProceeds(t *testing.T) {
	f := newControllerFixture(t, nil)
	confirmOnStart(f)
	f.client.stopErr = &rejectedError{message: "no active output"}
	f.client.onStop = func() { f.health.SetRecording(false) }
	f.health.SetRecording(true)

	if err := f.controller.StartRecording(); err != nil {
		t.Fatalf("StartRecording: %v", err)
	}

	order := f.client.order()
	if len(order) != 2 || order[0] != "StopRecord" || order[1] != "StartRecord" {
		t.Fatalf("order = %v", order)
	}
}

func TestStartThatIsNeverConfirmedReportsItAndStops(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.startConfirmWait = 20 * time.Millisecond

	err := f.controller.StartRecording()

	if !errors.Is(err, fsm.ErrStartNotConfirmed) {
		t.Fatalf("err = %v", err)
	}
	if f.client.count("StopRecord") != 1 {
		t.Errorf("stop calls = %d", f.client.count("StopRecord"))
	}
}

func TestAReturnedStopPathIsPreferredAndTheEventIsTheFallback(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.stopPath = `C:\videos\response.mkv`
	f.health.SetRecording(true)

	path, err := f.controller.StopRecording()
	if err != nil || path != `C:\videos\response.mkv` {
		t.Fatalf("path = %q, err = %v", path, err)
	}
	if f.health.IsRecording() {
		t.Error("a successful stop clears recording")
	}

	f.client.stopPath = ""
	f.events.HandleRecordState(OutputStopped, `C:\videos\event.mkv`)
	path, err = f.controller.StopRecording()
	if err != nil || path != `C:\videos\event.mkv` {
		t.Fatalf("path = %q, err = %v", path, err)
	}
}

// recordAndReconnect confirms a recording of path, then has the connection replaced by next, the way
// the scheduler reconnects after OBS goes away.
func recordAndReconnect(t *testing.T, f *controllerFixture, path string, next *fakeClient) {
	t.Helper()
	f.client.onStart = func() error {
		f.events.HandleRecordState(OutputStarted, path)
		return nil
	}
	if err := f.controller.StartRecording(); err != nil {
		t.Fatalf("StartRecording: %v", err)
	}
	f.health.SetConnected(false)
	f.controller.dial = func(connectConfig) (client, error) { return next, nil }
	if !f.controller.EnsureConnected() {
		t.Fatal("expected the reconnect")
	}
}

// A crashed OBS sends no STOPPED, and the reconnect to its relaunch resets the events, so the file its
// output was writing is only known from OUTPUT_STARTED.
func TestARecordingWhoseOBSCrashedStillNamesItsFile(t *testing.T) {
	f := newControllerFixture(t, nil)
	relaunched := newFakeClient()
	relaunched.stopErr = &rejectedError{message: "request StopRecord: OutputNotRunning (501)"}
	epoch := f.controller.ConnectionEpoch()

	recordAndReconnect(t, f, `C:/videos/match.mp4`, relaunched)

	if f.controller.ConnectionEpoch() == epoch {
		t.Fatal("a reconnect must move the epoch on")
	}
	if _, err := f.controller.StopRecording(); err == nil {
		t.Fatal("the relaunched OBS has no output to stop")
	}
	if got := f.controller.LastStoppedOutputPath(); got != `C:/videos/match.mp4` {
		t.Fatalf("path = %q", got)
	}
}

// After a blip OBS is still writing the file, so nothing may claim it has stopped.
func TestAReconnectToAnOBSStillRecordingNamesNoStoppedFile(t *testing.T) {
	f := newControllerFixture(t, nil)
	same := newFakeClient()
	same.status = recordStatus{Active: true}

	recordAndReconnect(t, f, `C:/videos/match.mp4`, same)

	if got := f.controller.LastStoppedOutputPath(); got != "" {
		t.Fatalf("path = %q", got)
	}
}

// OBS died and never came back, so a finalize's stop finds nothing to talk to. The Manager has cleared
// the flag on the exit, which lets the finalize keep the file instead of retrying a dead output.
func TestARecordingWhoseOBSDiedForGoodStillNamesItsFile(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.onStart = func() error {
		f.events.HandleRecordState(OutputStarted, `C:/videos/match.mp4`)
		return nil
	}
	if err := f.controller.StartRecording(); err != nil {
		t.Fatalf("StartRecording: %v", err)
	}

	f.controller.onConnectionLost()
	if got := f.controller.LastStoppedOutputPath(); got != "" {
		t.Fatalf("path = %q, want none while OBS may still be recording", got)
	}
	f.health.SetRecording(false) // what the Manager does when the process exits

	if _, err := f.controller.StopRecording(); err == nil {
		t.Fatal("expected the stop to fail while disconnected")
	}
	if got := f.controller.LastStoppedOutputPath(); got != `C:/videos/match.mp4` {
		t.Fatalf("path = %q", got)
	}
}

func TestANewStartForgetsThePreviousRecordingsFile(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.startConfirmWait = 20 * time.Millisecond
	f.events.HandleRecordState(OutputStarted, `C:/videos/previous.mp4`)
	f.health.SetRecording(false)

	if err := f.controller.StartRecording(); !errors.Is(err, fsm.ErrStartNotConfirmed) {
		t.Fatalf("err = %v", err)
	}

	if got := f.controller.LastStoppedOutputPath(); got != "" {
		t.Fatalf("path = %q", got)
	}
}

func TestStopFailureSurfacesAndLeavesTheFlag(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.stopErr = errTimeout
	f.health.SetRecording(true)

	if _, err := f.controller.StopRecording(); err == nil {
		t.Fatal("expected a failure")
	}
	if !f.health.IsRecording() {
		t.Error("an unconfirmed stop must leave the flag")
	}
}

// startInBackground runs StartRecording on another goroutine, the way the state machine's frame does
// while OBS delivers events on its own.
func startInBackground(f *controllerFixture) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.controller.StartRecording() }()
	return done
}

func awaitStart(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the start never returned")
		return nil
	}
}

// A roll ends one recording and starts the next on the same frame. OBS has answered StopRecord but is
// still closing the file, so a StartRecord sent now is rejected, or, sent in the instant the stop
// completes, accepted and never started.
func TestAStartRightAfterAStopHoldsStartRecordUntilOBSReportsStopped(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.stopSettleFor = 30 * time.Millisecond
	f.client.stopPath = `C:\videos\first.mkv`
	var startSent atomic.Int64
	f.client.onStart = func() error {
		startSent.Store(time.Now().UnixNano())
		f.events.HandleRecordState(OutputStarted, "")
		return nil
	}
	if _, err := f.controller.StopRecording(); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}

	done := startInBackground(f)
	time.Sleep(100 * time.Millisecond)
	if f.client.count("StartRecord") != 0 {
		t.Fatal("StartRecord went out before OBS reported the stop")
	}
	stoppedAt := time.Now()
	f.events.HandleRecordState(OutputStopped, `C:\videos\first.mkv`)

	if err := awaitStart(t, done); err != nil {
		t.Fatalf("StartRecording: %v", err)
	}
	if f.client.count("StartRecord") != 1 {
		t.Fatalf("start calls = %d", f.client.count("StartRecord"))
	}
	if gap := time.Duration(startSent.Load() - stoppedAt.UnixNano()); gap < 25*time.Millisecond {
		t.Errorf("StartRecord came %v after STOPPED, want the settle kept", gap)
	}
	if !f.health.IsRecording() {
		t.Error("recording should be set by the confirmation")
	}
}

// The corrective stop is a stop like any other: OBS answers it and closes the file later.
func TestAStartAfterACorrectiveStopHoldsStartRecordUntilOBSReportsStopped(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.stopSettleFor = 0
	confirmOnStart(f)
	f.health.SetRecording(true)

	done := startInBackground(f)
	time.Sleep(100 * time.Millisecond)
	if f.client.count("StartRecord") != 0 {
		t.Fatal("StartRecord went out before OBS reported the corrective stop")
	}
	f.events.HandleRecordState(OutputStopped, `C:\videos\dangling.mkv`)

	if err := awaitStart(t, done); err != nil {
		t.Fatalf("StartRecording: %v", err)
	}
	order := f.client.order()
	if len(order) != 2 || order[0] != "StopRecord" || order[1] != "StartRecord" {
		t.Fatalf("order = %v", order)
	}
}

// A close slower than one attempt's wait: sending StartRecord now, and again on every frame after, is
// what lands one on the instant the stop completes. The attempt fails instead, in a way the state
// machine reads as staying idle rather than as a start OBS never confirmed, which would restart OBS.
func TestAStartWhileOBSIsStillClosingTheFileSendsNothingAndFails(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.stopConfirmWait = 20 * time.Millisecond
	if _, err := f.controller.StopRecording(); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}

	for attempt := range 2 {
		err := f.controller.StartRecording()
		if !errors.Is(err, errStillStopping) {
			t.Fatalf("attempt %d: err = %v", attempt, err)
		}
		if errors.Is(err, fsm.ErrStartNotConfirmed) {
			t.Fatalf("attempt %d: a start that sent nothing must not read as unconfirmed", attempt)
		}
	}
	if f.client.count("StartRecord") != 0 {
		t.Fatal("no StartRecord while OBS is still stopping")
	}
}

// A lost STOPPED event may delay the next recording, never prevent it.
func TestAStartSendsStartRecordOncePastTheGiveUpWhenTheStoppedEventIsLost(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.stopConfirmWait = 20 * time.Millisecond
	confirmOnStart(f)
	if _, err := f.controller.StopRecording(); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}

	f.nanos.Add(int64(stopGiveUp - time.Second))
	if err := f.controller.StartRecording(); !errors.Is(err, errStillStopping) {
		t.Fatalf("inside the give-up: err = %v", err)
	}
	if f.client.count("StartRecord") != 0 {
		t.Fatal("no StartRecord inside the give-up")
	}

	f.nanos.Add(int64(time.Second))
	if err := f.controller.StartRecording(); err != nil {
		t.Fatalf("past the give-up: %v", err)
	}
	if f.client.count("StartRecord") != 1 {
		t.Fatalf("start calls = %d", f.client.count("StartRecord"))
	}
	if got := f.events.awaitOutputIdle(200*time.Millisecond, 0, nil); got != outputReady {
		t.Fatalf("giving up must drop the wait, got %v", got)
	}
}

// Shutdown must not sit behind a start that is waiting out the previous stop, and that start must not
// send a StartRecord nobody would track.
func TestCloseBailsOutOfAStartWaitingForTheStop(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.stopConfirmWait = time.Minute
	if _, err := f.controller.StopRecording(); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}
	done := startInBackground(f)
	time.Sleep(50 * time.Millisecond)

	closed := make(chan struct{})
	go func() {
		f.controller.Close()
		close(closed)
	}()

	if err := awaitStart(t, done); err == nil || errors.Is(err, fsm.ErrStartNotConfirmed) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close never returned")
	}
	if f.client.count("StartRecord") != 0 {
		t.Fatal("no StartRecord on the way out")
	}
}

// No answer means no STOPPED to wait for, so the next start must not stall on one. Its corrective stop
// arms its own wait if OBS turns out to be recording still.
func TestAStopThatFailsLeavesNoStopWaitBehind(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.stopErr = errTimeout

	if _, err := f.controller.StopRecording(); err == nil {
		t.Fatal("expected a failure")
	}

	if got := f.events.awaitOutputIdle(200*time.Millisecond, 0, nil); got != outputReady {
		t.Fatalf("got %v", got)
	}
}

func TestACorrectiveStopThatFailsLeavesNoStopWaitBehind(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.stopErr = errTimeout
	f.health.SetRecording(true)

	if err := f.controller.StartRecording(); err == nil {
		t.Fatal("expected a failure")
	}

	if f.client.count("StartRecord") != 0 {
		t.Error("no StartRecord OBS would reject while still recording")
	}
	if got := f.events.awaitOutputIdle(200*time.Millisecond, 0, nil); got != outputReady {
		t.Fatalf("got %v", got)
	}
}

// The cleanup after an unconfirmed start is a real StopRecord. When the healer declines to restart
// OBS, the next frame starts on the same connection and must wait this stop out.
func TestTheCleanupStopArmsTheWaitOnlyWhenOBSTookIt(t *testing.T) {
	f := newControllerFixture(t, nil)

	f.controller.stopQuietly(f.client)
	if got := f.events.awaitOutputIdle(20*time.Millisecond, 0, nil); got != outputStillStopping {
		t.Fatalf("OBS took the stop, so its STOPPED is awaited, got %v", got)
	}

	f.client.stopErr = errTimeout
	f.controller.stopQuietly(f.client)
	if got := f.events.awaitOutputIdle(200*time.Millisecond, 0, nil); got != outputReady {
		t.Fatalf("OBS didn't answer, so there is nothing to wait for, got %v", got)
	}
}

// An OBS restarted mid-stop reports nothing about that stop on the new connection.
func TestAReconnectDropsAStopWaitFromThePreviousConnection(t *testing.T) {
	f := newControllerFixture(t, nil)
	if _, err := f.controller.StopRecording(); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}
	f.health.SetConnected(false)

	if !f.controller.EnsureConnected() {
		t.Fatal("expected the reconnect")
	}

	if got := f.events.awaitOutputIdle(200*time.Millisecond, 0, nil); got != outputReady {
		t.Fatalf("got %v", got)
	}
}

func TestIsReadyWithEmptyAudioSourcesDoesNotRequireAnAudioInput(t *testing.T) {
	f := newControllerFixture(t, audioSources())

	if !f.controller.IsReady() {
		t.Fatal("video-only must still be ready")
	}
	if f.client.count("GetInputList") != 0 {
		t.Error("the audio check must be skipped entirely")
	}
}

func TestIsReadyWithConfiguredAudioStillRequiresALiveInput(t *testing.T) {
	f := newControllerFixture(t, audioSources(dotaAudio))

	if f.controller.IsReady() {
		t.Fatal("configured audio with no live input must not be ready")
	}
}

// GetInputList's order is unspecified, so a first-only check would fail a valid config whenever a
// muted input sorted ahead of the live one.
func TestIsReadyWithAMutedOwnedInputBeforeALiveOneIsReadyRegardlessOfOrder(t *testing.T) {
	f := newControllerFixture(t, audioSources(dotaAudio))
	muted := ownedPrefix + "desktop"
	live := ownedPrefix + "dota"
	f.client.inputs = []inputInfo{{Name: muted}, {Name: live}}
	f.client.muted[muted] = true

	if !f.controller.IsReady() {
		t.Fatal("a live input after a muted one must still count")
	}
}

func TestIsReadyWithOnlyAMutedAudioSourceDoesNotRequireAnInput(t *testing.T) {
	source := dotaAudio
	source.Muted = true
	f := newControllerFixture(t, audioSources(source))

	if !f.controller.IsReady() {
		t.Fatal("muted-only must record video only")
	}
	if f.client.count("GetInputList") != 0 {
		t.Error("no audio probe expected")
	}
}

func TestIsReadyWithOnlyAnIneffectiveAudioSourceDoesNotRequireAnInput(t *testing.T) {
	source := dotaAudio
	source.Target = ""
	f := newControllerFixture(t, audioSources(source))

	if !f.controller.IsReady() {
		t.Fatal("an unconfigured-only list must record video only")
	}
	if f.client.count("GetInputList") != 0 {
		t.Error("no audio probe expected")
	}
}

// A reconnect tick must not tear the client down while a start waits for OUTPUT_STARTED.
func TestStartRecordingHoldsTheLockSoAReconnectCannotTearDownTheClient(t *testing.T) {
	f := newControllerFixture(t, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	f.client.onStart = func() error {
		close(entered)
		<-release
		f.events.HandleRecordState(OutputStarted, "")
		return nil
	}
	var rebuilt atomic.Bool
	f.controller.dial = func(connectConfig) (client, error) {
		rebuilt.Store(true)
		return newFakeClient(), nil
	}

	started := make(chan error, 1)
	go func() { started <- f.controller.StartRecording() }()
	<-entered

	f.health.SetConnected(false) // a reconnect tick now wants to rebuild
	reconnected := make(chan bool, 1)
	go func() { reconnected <- f.controller.EnsureConnected() }()
	time.Sleep(100 * time.Millisecond)
	if rebuilt.Load() {
		t.Fatal("the reconnect must wait for the start to release the lock")
	}

	f.health.SetConnected(true)
	close(release)
	if err := <-started; err != nil {
		t.Fatalf("StartRecording: %v", err)
	}
	<-reconnected
}

func TestReconnectingClosesThePriorClient(t *testing.T) {
	f := newControllerFixture(t, nil)
	prior := f.client
	f.health.SetConnected(false)
	next := newFakeClient()
	f.controller.dial = func(connectConfig) (client, error) { return next, nil }

	if !f.controller.EnsureConnected() {
		t.Fatal("expected a connection")
	}

	if prior.closed.Load() != 1 {
		t.Fatalf("prior closes = %d", prior.closed.Load())
	}
	if f.controller.client() != client(next) {
		t.Fatal("the new client should be current")
	}
}

func TestEnsureConnectedFailsFastAndSkipsTheProtocolCheckWhenTheDialFails(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.setClient(nil)
	f.health.SetConnected(false)
	f.controller.dial = func(connectConfig) (client, error) { return nil, errors.New("connection refused") }

	if f.controller.EnsureConnected() {
		t.Fatal("expected no connection")
	}
	if f.client.count("GetVersion") != 0 {
		t.Error("a failed dial must not reach the protocol check")
	}
}

func TestEnsureConnectedIsANoOpWhileConnected(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.dial = func(connectConfig) (client, error) {
		t.Error("should not dial")
		return nil, errors.New("no")
	}

	if !f.controller.EnsureConnected() {
		t.Fatal("expected connected")
	}
}

func TestEnsureConnectedRejectsTheWrongProtocolAndClosesTheClient(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.setClient(nil)
	f.health.SetConnected(false)
	wrong := newFakeClient()
	wrong.version = versionInfo{RPCVersion: 99}
	f.controller.dial = func(connectConfig) (client, error) { return wrong, nil }

	if f.controller.EnsureConnected() {
		t.Fatal("expected a rejected handshake")
	}
	if wrong.closed.Load() != 1 {
		t.Error("the rejected client must be closed")
	}
	if f.health.IsConnected() {
		t.Error("must stay disconnected")
	}
}

func TestAConnectResyncsTheRecordingFlagFromLiveOBS(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.setClient(nil)
	f.health.SetConnected(false)
	f.health.SetRecording(false)
	next := newFakeClient()
	next.status = recordStatus{Active: true}
	f.controller.dial = func(connectConfig) (client, error) { return next, nil }

	f.controller.EnsureConnected()

	if !f.health.IsRecording() {
		t.Fatal("a connect must re-sync recording from OBS")
	}
}

func TestAFailedStatusAnswerLeavesTheRecordingFlagAlone(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.statusErr = errTimeout
	f.health.SetRecording(true)

	f.controller.refreshRecordingActive()

	if !f.health.IsRecording() {
		t.Fatal("a failed status must leave the flag")
	}
}

func TestReadinessProbesUseTheShortBudget(t *testing.T) {
	f := newControllerFixture(t, audioSources(dotaAudio))
	f.client.inputs = []inputInfo{{Name: ownedPrefix + "a"}}

	f.controller.IsReady()

	if got := f.client.budgetsOf("GetCurrentProgramScene"); len(got) != 1 || got[0] != readinessTimeout {
		t.Errorf("scene budgets = %v", got)
	}
	if got := f.client.budgetsOf("GetInputList"); len(got) != 1 || got[0] != readinessTimeout {
		t.Errorf("input list budgets = %v", got)
	}
	if got := f.client.budgetsOf("GetInputMute"); len(got) != 1 || got[0] != readinessTimeout {
		t.Errorf("mute budgets = %v", got)
	}
	if readinessTimeout >= requestTimeout {
		t.Error("the readiness budget must be much shorter than the request budget")
	}
}

func TestIsReadyShortCircuitsOnNoActiveSceneWithoutProbingAudio(t *testing.T) {
	f := newControllerFixture(t, audioSources(dotaAudio))
	f.client.programScene = ""

	if f.controller.IsReady() {
		t.Fatal("no active scene must not be ready")
	}
	if f.client.count("GetInputList") != 0 {
		t.Error("audio must not be probed once the scene check fails")
	}
}

// A socket blip doesn't stop OBS, and clearing the flag would make a finalize skip its retry.
func TestAConnectionLossLeavesRecordingAloneAndClearsTheOthers(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.health.SetSceneActive(true)
	f.health.SetRecording(true)

	f.controller.onConnectionLost()

	if !f.health.IsRecording() {
		t.Error("recording must stay")
	}
	if f.health.IsConnected() || f.health.IsSceneActive() {
		t.Error("connected and sceneActive must clear")
	}
}

func TestAnOldSessionsLossDoesNotMarkANewConnectionDown(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.setClient(nil)
	f.health.SetConnected(false)
	var oldLost func()
	first := true
	f.controller.dial = func(cfg connectConfig) (client, error) {
		if first {
			first = false
			oldLost = cfg.OnLost
		}
		return newFakeClient(), nil
	}
	f.controller.EnsureConnected()
	f.health.SetConnected(false)
	f.controller.EnsureConnected()

	oldLost()

	if !f.health.IsConnected() {
		t.Fatal("a replaced session's report must not count")
	}
}

func TestAttachAudioReconcilesOnceThenNoOpsOnStartRetries(t *testing.T) {
	f := newControllerFixture(t, nil)

	f.controller.AttachAudio()
	f.controller.AttachAudio()

	if got := f.scene.reconciled(); len(got) != 1 || !got[0] {
		t.Fatalf("reconciles = %v", got)
	}
}

// OBS stalled on the attach's input list while Dota loaded. Taking that as attached left every later
// start waiting on audio that never came, and the match went unrecorded.
func TestAFailedAudioAttachIsRetriedOnALaterFrame(t *testing.T) {
	f := newControllerFixture(t, audioSources(dotaAudio))
	f.controller.scene = NewSceneConfigurer(f.controller.settings, quietLog())
	f.client.inputsErr = errTimeout

	f.controller.AttachAudio()
	f.client.inputsErr = nil
	f.controller.AttachAudio()
	if got := f.client.count("GetInputList"); got != 1 {
		t.Fatalf("input lists = %d, want the retry spaced out", got)
	}

	f.nanos.Add(int64(audioAttachRetry))
	f.controller.AttachAudio()
	if !f.client.called("CreateInput:" + SceneName + ":" + ownedPrefix + dotaAudio.ID + ":" + kindApplication) {
		t.Fatalf("calls = %v, want the capture attached on the retry", f.client.order())
	}

	f.controller.AttachAudio()
	if got := f.client.count("GetInputList"); got != 2 {
		t.Fatalf("input lists = %d, want no reconcile once attached", got)
	}
}

func TestDetachIdleAudioWaitsOutTheReleaseDelayThenRemovesTheCaptures(t *testing.T) {
	f := newControllerFixture(t, nil)

	f.controller.AttachAudio()
	f.nanos.Store((audioIdleReleaseMS - 1) * 1_000_000)
	f.controller.DetachIdleAudio()
	if got := f.scene.reconciled(); len(got) != 1 {
		t.Fatalf("reconciles = %v, want no detach yet", got)
	}

	f.nanos.Store(audioIdleReleaseMS * 1_000_000)
	f.controller.DetachIdleAudio()
	f.controller.DetachIdleAudio()
	if got := f.scene.reconciled(); len(got) != 2 || got[1] {
		t.Fatalf("reconciles = %v", got)
	}

	f.controller.AttachAudio()
	if got := f.scene.reconciled(); len(got) != 3 || !got[2] {
		t.Fatalf("reconciles = %v", got)
	}
}

func TestDetachIdleAudioNeverAttachedIsANoOp(t *testing.T) {
	f := newControllerFixture(t, nil)

	f.controller.DetachIdleAudio()

	if got := f.scene.reconciled(); len(got) != 0 {
		t.Fatalf("reconciles = %v", got)
	}
}

func TestConfigureSceneCarriesTheAudioState(t *testing.T) {
	f := newControllerFixture(t, nil)

	if err := f.controller.ConfigureScene(); err != nil {
		t.Fatal(err)
	}
	f.controller.AttachAudio()
	if err := f.controller.ConfigureScene(); err != nil {
		t.Fatal(err)
	}

	if len(f.scene.ensure) != 2 || f.scene.ensure[0] || !f.scene.ensure[1] {
		t.Fatalf("ensure = %v", f.scene.ensure)
	}
}

// OBS connected while a match was arming and the scene setup couldn't add the captures. Counting that
// as attached would have left the start waiting on audio for the rest of the match.
func TestASceneSetupWhoseAudioFailedLeavesTheAttachToTheNextFrame(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.audioWanted.Store(true)
	f.scene.audioErr = errTimeout
	if err := f.controller.ConfigureScene(); err != nil {
		t.Fatalf("a scene without audio still records video: %v", err)
	}

	f.scene.audioErr = nil
	f.controller.AttachAudio()

	if got := f.scene.reconciled(); len(got) != 1 || !got[0] {
		t.Fatalf("reconciles = %v", got)
	}
}

// A settings save reconciles on demand. Mid-match that has to open the microphone at once when it's
// switched on, and let go of it at once when it's switched off.
func TestSwitchingTheMicrophoneWhileAMatchRecordsOpensAndClosesIt(t *testing.T) {
	mic := settings.AudioSource{ID: settings.BuiltinMicrophoneID, Kind: "input", Target: "default", Volume: 100}
	f := newControllerFixture(t, audioSources(dotaAudio, off(mic)))
	f.controller.scene = NewSceneConfigurer(f.controller.settings, quietLog())
	save := func(sources ...settings.AudioSource) {
		t.Helper()
		if err := f.controller.settings.Update(audioSources(sources...)); err != nil {
			t.Fatal(err)
		}
		f.controller.ReconcileAudioOnDemand()
	}
	create := "CreateInput:" + SceneName + ":" + ownedInputName(mic) + ":" + kindInput

	f.controller.AttachAudio()
	f.client.inputs = []inputInfo{{ownedInputName(dotaAudio), kindApplication}}
	if f.client.called(create) {
		t.Fatalf("calls = %v, want the microphone left alone", f.client.order())
	}
	if !f.controller.IsReady() {
		t.Fatal("a start must not wait for a source that is off")
	}

	save(dotaAudio, mic)
	f.client.inputs = append(f.client.inputs, inputInfo{ownedInputName(mic), kindInput})
	if !f.client.called(create) {
		t.Fatalf("calls = %v, want the microphone opened", f.client.order())
	}

	save(dotaAudio, off(mic))
	if !f.client.called("RemoveInput:"+ownedInputName(mic)) || f.client.called("RemoveInput:"+ownedInputName(dotaAudio)) {
		t.Fatalf("calls = %v, want only the microphone closed", f.client.order())
	}
}

func TestReconcileOnDemandBetweenMatchesKeepsTheCapturesDetached(t *testing.T) {
	f := newControllerFixture(t, nil)

	f.controller.ReconcileAudioOnDemand()

	if got := f.scene.reconciled(); len(got) != 1 || got[0] {
		t.Fatalf("reconciles = %v", got)
	}
}

func TestRenderBrokenWhenOBSRefusesToShootItsScene(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.shotErr = &rejectedError{message: "refused"}

	if !f.controller.IsRenderBroken() {
		t.Fatal("a scene OBS has but won't draw is the lost-device signature")
	}
	if _, err := os.Stat(f.client.shotPath); !os.IsNotExist(err) {
		t.Fatalf("temp file: %v", err)
	}
}

func TestNotRenderBrokenWhenOBSSavesAFrame(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.shotBytes = []byte{1, 2, 3}

	if f.controller.IsRenderBroken() {
		t.Fatal("expected not broken")
	}
	if !strings.HasPrefix(filepath.Base(f.client.shotPath), renderProbeTempPrefix) {
		t.Errorf("temp name = %q", f.client.shotPath)
	}
	if _, err := os.Stat(f.client.shotPath); !os.IsNotExist(err) {
		t.Fatalf("temp file: %v", err)
	}
}

func TestNotRenderBrokenWithNoActiveScene(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.programScene = ""

	if f.controller.IsRenderBroken() {
		t.Fatal("no scene says nothing about the renderer")
	}
	if f.client.count("SaveSourceScreenshot") != 0 {
		t.Error("nothing should be shot")
	}
}

func TestNotRenderBrokenWhenTheProbeFailsOtherwise(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.shotErr = errors.New("socket gone")

	if f.controller.IsRenderBroken() {
		t.Fatal("only a positive refusal counts")
	}
}

func TestRenderBrokenWhenOBSHadTheShotAndNeverDrewIt(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.shotErr = errTimeout

	if !f.controller.IsRenderBroken() {
		t.Fatal("a scene OBS had a whole budget to draw and didn't is the lost-device signature")
	}
}

// The settings page's preview or audio list can hold the connection while a match arms, and a probe
// that spent its budget behind them was never a fair test of the renderer.
func TestNotRenderBrokenWhenTheShotWaitedBehindAnotherRequest(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.shotErr = errQueued

	if f.controller.IsRenderBroken() {
		t.Fatal("a probe that waited out its budget in the queue says nothing about the renderer")
	}
}

func TestRenderProbeUsesTheShortBudget(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.shotBytes = []byte{1}

	f.controller.IsRenderBroken()

	if got := f.client.budgetsOf("GetCurrentProgramScene"); len(got) != 1 || got[0] != readinessTimeout {
		t.Errorf("scene budgets = %v", got)
	}
	if got := f.client.budgetsOf("SaveSourceScreenshot"); len(got) != 1 || got[0] != readinessTimeout {
		t.Errorf("screenshot budgets = %v", got)
	}
}

func TestNotRenderBrokenWhenNotConnected(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.health.SetConnected(false)

	if f.controller.IsRenderBroken() {
		t.Fatal("expected not broken")
	}
	if f.client.count("GetCurrentProgramScene") != 0 {
		t.Error("no probe expected")
	}
}

func TestProbeRecordStatusAnswersNilWhenItCannotAsk(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.statusErr = errTimeout
	if f.controller.ProbeRecordStatus() != nil {
		t.Fatal("expected nil on a failed answer")
	}

	f.health.SetConnected(false)
	if f.controller.ProbeRecordStatus() != nil {
		t.Fatal("expected nil while disconnected")
	}
}

func TestProbeRecordStatusReportsOBSsAnswer(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.status = recordStatus{Active: true, Paused: true, DurationMs: 1234, Bytes: 5678}

	status := f.controller.ProbeRecordStatus()

	if status == nil || !status.Active || !status.Paused || *status.DurationMs != 1234 || *status.OutputBytes != 5678 {
		t.Fatalf("status = %+v", status)
	}
	if got := f.client.budgetsOf("GetRecordStatus"); len(got) != 1 || got[0] != readinessTimeout {
		t.Errorf("budgets = %v", got)
	}
}
