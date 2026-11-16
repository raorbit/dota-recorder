package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestANewControllerStartsIdle(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.wantState(State{Status: StatusIdle})
}

func TestADevBuildHasNoUpdater(t *testing.T) {
	for _, v := range []string{"dev", "", "1.2"} {
		_, err := NewController(Options{CurrentVersion: v, Owner: "o", Repo: "r", DownloadDir: t.TempDir(), PrefsDir: t.TempDir(),
			Busy: func(context.Context) Busy { return NotBusy }, IdleForInstall: func(context.Context) bool { return false }, Install: func(string) error { return nil }})
		if err == nil {
			t.Errorf("version %q: NewController accepted it", v)
		}
	}
}

func TestStartArmsTheFirstCheckOnce(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.c.start()
	h.c.start()
	if n := len(h.tasks); n != 1 || h.tasks[0].d != testFirstCheck {
		t.Fatalf("armed %d timers (%+v), want one at the first-check delay", n, h.tasks)
	}
}

func TestAScheduledCheckRespectsThePreferenceButAManualOneAlwaysRuns(t *testing.T) {
	h := newHarness(t, harnessOpts{disabled: true})
	h.c.start()
	h.fire(testFirstCheck)
	if fetches, _, _, _, _ := h.counts(); fetches != 0 {
		t.Fatalf("a scheduled check read the feed with auto-update off")
	}
	if h.live(testCheckEvery) != 1 {
		t.Fatal("the periodic check was not re-armed")
	}

	h.c.Check(context.Background())
	if fetches, _, _, _, _ := h.counts(); fetches != 1 {
		t.Fatalf("a manual check read the feed %d times, want 1", fetches)
	}
}

func TestACheckReportsCheckingThenWhatTheFeedSaid(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	got := h.c.Check(context.Background())
	states := h.emitted()
	if len(states) == 0 || states[0] != (State{Status: StatusChecking}) {
		t.Fatalf("emitted %+v, want checking first", states)
	}
	if got.Status != StatusNotAvailable {
		t.Fatalf("Check returned %+v, want not-available", got)
	}
}

func TestACheckLeavesAnInFlightDownloadAlone(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.available("1.2.0")
	h.wantStatus(StatusDownloading)

	got := h.c.Check(context.Background())
	if fetches, _, _, _, _ := h.counts(); fetches != 0 {
		t.Fatal("the check read the feed during a download")
	}
	if got.Status != StatusDownloading {
		t.Fatalf("Check returned %+v", got)
	}
}

func TestAStagedUpdateIsCheckedAgainWithoutLosingTheRestartButton(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("1.2.0")
	h.clearEmitted()
	h.set(func(h *harness) { h.fetchRel = testRelease("1.2.0") })

	if got := h.c.Check(context.Background()); got.Status != StatusDownloaded {
		t.Fatalf("Check returned %+v, want downloaded", got)
	}
	fetches, downloads, _, _, _ := h.counts()
	if fetches != 1 || downloads != 0 {
		t.Fatalf("fetches = %d, downloads = %d; want the feed read once and nothing downloaded", fetches, downloads)
	}
	if states := h.emitted(); len(states) != 0 {
		t.Fatalf("emitted %+v over the staged update", states)
	}
	h.wantState(State{Status: StatusDownloaded, Version: "1.2.0"})

	// Even a release pulled from the feed can't take the staged installer away.
	h.notAvailable()
	h.wantStatus(StatusDownloaded)
}

func TestThePeriodicCheckKeepsRunningAfterADownload(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.c.start()
	h.downloaded("1.2.0")

	if !h.fire(testFirstCheck) {
		t.Fatal("no update check armed")
	}
	if fetches, _, _, _, _ := h.counts(); fetches != 1 {
		t.Fatalf("fetches = %d, want 1", fetches)
	}
	h.wantStatus(StatusDownloaded)
}

func TestANewerReleaseReplacesTheStagedOne(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("1.2.0")
	h.available("1.3.0")

	if _, downloads, _, _, _ := h.counts(); downloads != 1 {
		t.Fatalf("downloads = %d, want 1", downloads)
	}
	if got := h.c.State(); got.Status != StatusDownloading || got.Version != "1.3.0" {
		t.Fatalf("state = %+v", got)
	}
	// The old installer's idle watch is off while it is being replaced.
	if n := h.live(testIdleEvery); n != 0 {
		t.Fatalf("%d idle checks live during the replacement", n)
	}

	h.downloaded("1.3.0")
	h.wantState(State{Status: StatusDownloaded, Version: "1.3.0", NotesURL: notes("1.3.0")})
	if n := h.live(testIdleEvery); n != 1 {
		t.Fatalf("%d idle checks live after the replacement, want 1", n)
	}
	h.c.InstallNow()
	if len(h.installs) != 1 || !strings.Contains(h.installs[0], "1.3.0") {
		t.Fatalf("installed %v, want the 1.3.0 installer", h.installs)
	}
}

func TestAFailedReplacementFallsBackToTheStagedInstaller(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("1.2.0")
	h.available("1.3.0")
	h.fail("network gone")

	h.wantState(State{Status: StatusDownloaded, Version: "1.2.0"})
	if n := h.live(testIdleEvery); n != 1 {
		t.Fatalf("%d idle checks live, want 1", n)
	}
}

func TestWithAutoUpdateOffANewerReleaseKeepsTheStagedOne(t *testing.T) {
	h := newHarness(t, harnessOpts{disabled: true})
	h.downloaded("1.2.0")
	h.available("1.3.0")

	if _, downloads, _, _, _ := h.counts(); downloads != 0 {
		t.Fatal("downloaded with auto-update off")
	}
	h.wantState(State{Status: StatusDownloaded, Version: "1.2.0"})
}

func TestAnOlderReleaseNeverReplacesTheStagedOne(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("1.3.0")
	h.available("1.2.0")

	if _, downloads, _, _, _ := h.counts(); downloads != 0 {
		t.Fatal("downloaded an older release over the staged one")
	}
	h.wantState(State{Status: StatusDownloaded, Version: "1.3.0"})
}

func TestAnAvailableUpdateDownloadsWhenEnabledAndIdle(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.available("2.0.0")

	sawAvailable := false
	for _, s := range h.emitted() {
		if s.Status == StatusAvailable && s.Version == "2.0.0" {
			sawAvailable = true
		}
	}
	if !sawAvailable {
		t.Fatal("never reported the update as available")
	}
	if _, downloads, _, _, _ := h.counts(); downloads != 1 {
		t.Fatalf("downloads = %d, want 1", downloads)
	}
	h.wantState(State{Status: StatusDownloading, Version: "2.0.0", NotesURL: notes("2.0.0"), Percent: 0})
}

func TestNothingDownloadsWithAutoUpdateOff(t *testing.T) {
	h := newHarness(t, harnessOpts{disabled: true})
	h.available("2.0.0")

	if _, downloads, busyCalls, _, _ := h.counts(); downloads != 0 || busyCalls != 0 {
		t.Fatal("downloaded, or asked the gate, with auto-update off")
	}
	h.wantStatus(StatusAvailable)
}

func TestADownloadWaitsForTheMatchToEnd(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyRecording})
	h.available("3.1.0")

	if _, downloads, _, _, _ := h.counts(); downloads != 0 {
		t.Fatal("downloaded during a match")
	}
	h.wantState(State{Status: StatusAvailable, Version: "3.1.0", NotesURL: notes("3.1.0"), Recording: true})
	if h.live(testBusyRetry) != 1 {
		t.Fatal("no retry armed")
	}

	h.set(func(h *harness) { h.busy = NotBusy })
	h.fire(testBusyRetry)
	if _, downloads, _, _, _ := h.counts(); downloads != 1 {
		t.Fatalf("downloads = %d after the match, want 1", downloads)
	}
	h.wantStatus(StatusDownloading)
}

func TestADownloadDeferredByADownRecorderSaysUnreachable(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyUnreachable})
	h.available("3.1.0")

	h.wantState(State{Status: StatusAvailable, Version: "3.1.0", NotesURL: notes("3.1.0"), Unreachable: true})
}

func TestProgressCountsOnlyWhileDownloading(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.available("1.0.1")
	h.c.onDownloadProgress(42)
	if got := h.c.State(); got.Status != StatusDownloading || got.Percent != 42 {
		t.Fatalf("state = %+v, want downloading at 42%%", got)
	}

	h.downloaded("1.0.1")
	h.c.onDownloadProgress(99)
	h.wantStatus(StatusDownloaded)
}

func TestInstallNowDoesNothingWithoutADownload(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.c.InstallNow()
	if _, _, installs, busyCalls, _ := h.counts(); installs != 0 || busyCalls != 0 {
		t.Fatal("installed, or asked the gate, with nothing downloaded")
	}
}

func TestADownloadedUpdateIsNotInstalledWhileAMatchIsRecording(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyRecording})
	h.downloaded("4.0.0")
	h.c.InstallNow()

	if _, _, installs, _, _ := h.counts(); installs != 0 {
		t.Fatal("installed during a match")
	}
	h.wantState(State{Status: StatusDownloaded, Version: "4.0.0", Recording: true})
}

func TestInstallNowInstallsWhenNothingIsRecording(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("4.0.0")
	h.c.InstallNow()

	if len(h.installs) != 1 || h.installs[0] != h.installerPath("4.0.0") {
		t.Fatalf("installs = %v", h.installs)
	}
	if h.marker.marks != 0 {
		t.Fatal("a manual install marked the relaunch hidden")
	}
}

func TestTheUnattendedWatchWaitsOutTheGracePeriod(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("5.0.0")
	if h.live(testIdleEvery) != 1 {
		t.Fatal("no idle check armed on download")
	}

	h.advance(testGrace - 1)
	h.fireIdleCheck()
	if _, _, installs, _, idleCalls := h.counts(); idleCalls != 0 || installs != 0 {
		t.Fatal("probed or installed inside the grace period")
	}
	if h.live(testIdleEvery) != 1 {
		t.Fatal("the idle check was not re-armed")
	}
}

func TestAnUnattendedInstallNeedsTwoIdleChecksInARow(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("5.0.0")
	h.advance(testGrace)

	h.fireIdleCheck()
	if len(h.installs) != 0 {
		t.Fatal("one idle check is not a quiet spell yet")
	}
	h.fireIdleCheck()
	if len(h.installs) != 1 {
		t.Fatalf("installs = %d, want 1", len(h.installs))
	}
	if h.marker.marks != 1 {
		t.Fatal("the unattended install did not mark the relaunch hidden")
	}
	if !strings.Contains(h.logs.String(), "unattended") {
		t.Fatalf("log does not mention the unattended install:\n%s", h.logs)
	}
	if n := h.live(testIdleEvery); n != 0 {
		t.Fatalf("%d idle checks still live after the install", n)
	}
}

func TestABusyMomentResetsTheIdleStreak(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("5.0.0")
	h.advance(testGrace)

	h.fireIdleCheck()
	h.set(func(h *harness) { h.idle = false })
	h.fireIdleCheck()
	h.set(func(h *harness) { h.idle = true })
	h.fireIdleCheck()
	if len(h.installs) != 0 {
		t.Fatal("installed although Dota launched between two idle checks")
	}
	h.fireIdleCheck()
	if len(h.installs) != 1 {
		t.Fatalf("installs = %d, want 1", len(h.installs))
	}
}

func TestNoUnattendedInstallWhileAutoUpdateIsOff(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true, disabled: true})
	h.downloaded("5.0.0")
	h.advance(testGrace)
	for range 3 {
		h.fireIdleCheck()
	}
	if _, _, installs, _, idleCalls := h.counts(); idleCalls != 0 || installs != 0 {
		t.Fatal("probed or installed with auto-update off")
	}

	h.setEnabled(true)
	h.fireIdleCheck()
	h.fireIdleCheck()
	if len(h.installs) != 1 {
		t.Fatalf("installs = %d after turning auto-update on, want 1", len(h.installs))
	}
}

func TestAFailedIdleProbeCountsAsNotIdle(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("5.0.0")
	h.advance(testGrace)

	h.fireIdleCheck()
	h.set(func(h *harness) { h.idlePanic = true })
	h.fireIdleCheck()
	h.fireIdleCheck()
	if len(h.installs) != 0 {
		t.Fatal("a failed probe did not reset the streak")
	}
	h.fireIdleCheck()
	if len(h.installs) != 1 {
		t.Fatalf("installs = %d, want 1", len(h.installs))
	}
}

func TestAnUnattendedInstallHoldsBackQuietlyWhenTheGateTurnsBusy(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("5.0.0")
	h.advance(testGrace)

	h.fireIdleCheck()
	// A match armed between the idle probe and the gate.
	h.set(func(h *harness) { h.busy = BusyRecording })
	h.fireIdleCheck()
	if len(h.installs) != 0 {
		t.Fatal("installed into a match")
	}
	// Nobody asked for this install, so no deferral copy, and the watch keeps going.
	h.wantState(State{Status: StatusDownloaded, Version: "5.0.0"})
	if h.live(testIdleEvery) != 1 {
		t.Fatal("the watch stopped")
	}

	h.set(func(h *harness) { h.busy = NotBusy })
	h.fireIdleCheck()
	h.fireIdleCheck()
	if len(h.installs) != 1 {
		t.Fatalf("installs = %d, want 1", len(h.installs))
	}
}

func TestTheWatchResumesAfterAnInstallThatDidNotGoAhead(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("5.0.0")
	h.advance(testGrace)
	h.fireIdleCheck()
	h.fireIdleCheck()
	if len(h.installs) != 1 {
		t.Fatalf("installs = %d, want 1", len(h.installs))
	}

	h.c.InstallAborted("installer missing")
	if h.marker.clears != 1 {
		t.Fatal("the hidden-relaunch marker was left behind")
	}
	h.fireIdleCheck()
	h.fireIdleCheck()
	if len(h.installs) != 2 {
		t.Fatalf("installs = %d, want 2", len(h.installs))
	}
}

func TestAManualInstallStopsTheWatch(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("5.0.0")
	h.c.InstallNow()

	if len(h.installs) != 1 {
		t.Fatalf("installs = %d, want 1", len(h.installs))
	}
	if n := h.live(testIdleEvery); n != 0 {
		t.Fatalf("%d idle checks live after a manual install", n)
	}
}

func TestAnErrorIsReported(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.fail("boom")
	states := h.emitted()
	if len(states) == 0 || states[len(states)-1] != (State{Status: StatusError, Error: "boom"}) {
		t.Fatalf("emitted %+v", states)
	}
}

func TestACheckThatFindsNothingReportsNotAvailable(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.c.Check(context.Background())
	h.wantStatus(StatusNotAvailable)
}

func TestACheckErrorIsReported(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.set(func(h *harness) { h.fetchErr = errors.New("check failed") })
	h.c.Check(context.Background())
	h.wantState(State{Status: StatusError, Error: "check failed"})
}

func TestADeferredDownloadDoesNotStartAfterAutoUpdateIsTurnedOff(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyRecording})
	h.available("5.0.0")
	if h.live(testBusyRetry) != 1 {
		t.Fatal("no retry armed")
	}

	// Turned off by hand in the file, so the retry's own preference check is what's tested.
	h.prefs.SetAutoUpdate(false)
	h.set(func(h *harness) { h.busy = NotBusy })
	h.fire(testBusyRetry)
	if _, downloads, _, _, _ := h.counts(); downloads != 0 {
		t.Fatal("downloaded after auto-update was turned off")
	}
}

func TestConcurrentDownloadAttemptsStartOneDownload(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.c.mu.Lock()
	h.c.onAvailableLocked(testRelease("9.0.0"))
	h.c.mu.Unlock()
	h.set(func(h *harness) {
		h.gateEntered = make(chan struct{})
		h.gateRelease = make(chan struct{})
	})

	done := make(chan struct{})
	go func() {
		h.c.tryDownload()
		close(done)
	}()
	<-h.gateEntered
	// The first attempt is waiting on the gate; the second must see the claimed slot and leave.
	h.c.tryDownload()
	close(h.gateRelease)
	<-done

	if _, downloads, _, busyCalls, _ := h.counts(); downloads != 1 || busyCalls != 1 {
		t.Fatalf("downloads = %d, gate asked %d times; want one each", downloads, busyCalls)
	}
}

func TestConcurrentInstallRequestsInstallOnce(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("7.0.0")
	h.set(func(h *harness) {
		h.gateEntered = make(chan struct{})
		h.gateRelease = make(chan struct{})
	})

	done := make(chan struct{})
	go func() {
		h.c.InstallNow()
		close(done)
	}()
	<-h.gateEntered
	h.c.InstallNow()
	close(h.gateRelease)
	<-done

	if _, _, installs, _, _ := h.counts(); installs != 1 {
		t.Fatalf("installs = %d, want 1", installs)
	}
}

func TestAFailedGateNeitherInstallsNorWedgesTheButton(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("7.0.0")
	h.set(func(h *harness) { h.busyPanic = true })

	h.c.InstallNow()
	if len(h.installs) != 0 {
		t.Fatal("installed although the gate failed")
	}
	h.c.InstallNow()
	if len(h.installs) != 1 {
		t.Fatalf("installs = %d on the second click, want 1", len(h.installs))
	}
}

func TestTurningAutoUpdateOffClearsADeferredDownload(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyRecording})
	h.available("8.0.0")
	if !h.c.State().Recording {
		t.Fatal("the download was not deferred")
	}

	if h.c.SetAutoUpdate(false) {
		t.Fatal("SetAutoUpdate(false) reported on")
	}
	h.wantState(State{Status: StatusAvailable, Version: "8.0.0", NotesURL: notes("8.0.0")})
	if h.live(testBusyRetry) != 0 {
		t.Fatal("the deferred retry is still armed")
	}
	if h.c.AutoUpdate() || NewPrefs(filepath.Dir(h.prefs.Path())).AutoUpdate() {
		t.Fatal("the preference was not stored")
	}
}

func TestTurningAutoUpdateOnChecksAgain(t *testing.T) {
	h := newHarness(t, harnessOpts{disabled: true})
	fetched := make(chan struct{})
	h.c.fetch = func(context.Context) (*release, error) {
		close(fetched)
		return nil, nil
	}

	if !h.c.SetAutoUpdate(true) {
		t.Fatal("SetAutoUpdate(true) reported off")
	}
	<-fetched
	h.c.stop()
}

func TestTheInstallDeferralClearsWhenTheMatchEndsWithoutInstalling(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyRecording})
	h.downloaded("6.0.0")
	h.c.InstallNow()
	h.wantState(State{Status: StatusDownloaded, Version: "6.0.0", Recording: true})

	// Still recording at the first poll: keep polling.
	h.fire(testBusyRetry)
	h.wantState(State{Status: StatusDownloaded, Version: "6.0.0", Recording: true})

	h.set(func(h *harness) { h.busy = NotBusy })
	h.fire(testBusyRetry)
	if len(h.installs) != 0 {
		t.Fatal("installed on its own after a refused click")
	}
	h.wantState(State{Status: StatusDownloaded, Version: "6.0.0"})
}

func TestAnInstallIsDeferredAsUnreachableWhenTheRecorderIsDown(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyUnreachable})
	h.downloaded("4.2.0")
	h.c.InstallNow()

	if len(h.installs) != 0 {
		t.Fatal("installed while the recorder was down")
	}
	h.wantState(State{Status: StatusDownloaded, Version: "4.2.0", Unreachable: true})
}

func TestAnErrorAfterADownloadKeepsItInstallable(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("5.1.0")
	h.fail("background failure after download")
	h.wantStatus(StatusDownloaded)
}

func TestAnAbortedInstallCanBeRetried(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("6.3.0")
	h.c.InstallNow()
	h.c.InstallAborted("installer did not run")
	h.wantStatus(StatusDownloaded)

	h.c.InstallNow()
	if len(h.installs) != 2 {
		t.Fatalf("installs = %d, want 2", len(h.installs))
	}
}

// What Install returns when CreateProcess refuses the installer, as application control or antivirus
// can for an unsigned exe under %APPDATA% that verified fine.
func refusedStart(h *harness, version string) error {
	return fmt.Errorf("start %s: %w", InstallerName(version), &os.PathError{Op: "fork/exec", Path: h.installerPath(version), Err: syscall.ERROR_ACCESS_DENIED})
}

// An installer that wouldn't start would be refused the same way again. The unattended watch used to
// hash it and fail every two minutes in the tray, for good, while the card said nothing.
func TestAnInstallerThatWontStartIsNotRetriedUnattended(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("6.4.0")
	h.set(func(h *harness) { h.installErr = refusedStart(h, "6.4.0") })
	h.advance(testGrace)
	h.fireIdleCheck()
	h.fireIdleCheck()

	if len(h.installs) != 1 || h.marker.marks != 1 || h.marker.clears != 1 {
		t.Fatalf("installs = %d, marks = %d, clears = %d", len(h.installs), h.marker.marks, h.marker.clears)
	}
	state := h.c.State()
	if state.Status != StatusDownloaded || state.Version != "6.4.0" {
		t.Fatalf("state = %+v, want the update still installable", state)
	}
	for _, want := range []string{"installer wouldn't start", "wasn't installed", "Access is denied."} {
		if !strings.Contains(state.Error, want) {
			t.Errorf("the card's error %q doesn't say %q", state.Error, want)
		}
	}
	if strings.Contains(state.Error, "fork/exec") {
		t.Errorf("the card's error is Go's, not plain words: %q", state.Error)
	}
	if h.live(testIdleEvery) != 0 {
		t.Fatal("the unattended watch goes on trying an installer that won't start")
	}

	// The next check finds the same release: still nothing tried.
	h.available("6.4.0")
	h.wantState(state)
	if h.live(testIdleEvery) != 0 {
		t.Fatal("a check of the same release started the watch again")
	}

	// A click held back by a match keeps saying why the last one failed.
	h.set(func(h *harness) { h.busy = BusyRecording })
	h.c.InstallNow()
	if got := h.c.State(); !got.Recording || got.Error != state.Error {
		t.Fatalf("deferred click: state = %+v", got)
	}
	h.set(func(h *harness) { h.busy = NotBusy })
	h.fire(testBusyRetry)
	h.wantState(state)

	// A click still tries it.
	h.set(func(h *harness) { h.installErr = nil })
	h.c.InstallNow()
	if len(h.installs) != 2 {
		t.Fatalf("installs = %d, want 2: a click must still try the installer", len(h.installs))
	}
}

func TestAClickWhoseInstallerWontStartAlsoStopsTheUnattendedInstall(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("6.4.0")
	h.set(func(h *harness) { h.installErr = refusedStart(h, "6.4.0") })
	h.c.InstallNow()

	if got := h.c.State(); got.Status != StatusDownloaded || !strings.Contains(got.Error, "wouldn't start") {
		t.Fatalf("state = %+v", got)
	}
	if h.live(testIdleEvery) != 0 {
		t.Fatal("the unattended watch will try the installer the click just failed to start")
	}
}

func TestANewerDownloadGetsItsOwnUnattendedTries(t *testing.T) {
	h := newHarness(t, harnessOpts{idle: true})
	h.downloaded("6.4.0")
	h.set(func(h *harness) { h.installErr = refusedStart(h, "6.4.0") })
	h.advance(testGrace)
	h.fireIdleCheck()
	h.fireIdleCheck()

	h.set(func(h *harness) { h.installErr = nil })
	h.available("6.5.0")
	h.downloaded("6.5.0")
	h.wantState(State{Status: StatusDownloaded, Version: "6.5.0", NotesURL: notes("6.5.0")})
	h.advance(testGrace)
	h.fireIdleCheck()
	h.fireIdleCheck()
	if len(h.installs) != 2 || h.installs[1] != h.installerPath("6.5.0") {
		t.Fatalf("installs = %v, want the newer installer tried unattended", h.installs)
	}
}

func TestAnInstallerThatNoLongerVerifiesIsNeverRun(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("6.5.0")
	h.c.verify = func(string, string) error { return errChecksumMismatch }
	h.c.InstallNow()

	if len(h.installs) != 0 {
		t.Fatal("ran an installer that failed verification")
	}
	h.wantStatus(StatusError)
	// The damaged file is forgotten, so the next check downloads it again.
	h.available("6.5.0")
	if _, downloads, _, _, _ := h.counts(); downloads != 1 {
		t.Fatalf("downloads = %d, want 1", downloads)
	}
}

func TestRunEndsEveryTimerWhenCancelled(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.c.Run(ctx)
		close(done)
	}()
	for !h.armed(testFirstCheck) {
		// Run arms its first check right away; yield until it has.
		runtime.Gosched()
	}
	cancel()
	<-done

	if h.live(testFirstCheck) != 0 {
		t.Fatal("the first check is still armed after Run returned")
	}
	if fired := h.fire(testFirstCheck); fired {
		t.Fatal("a cancelled timer fired")
	}
	if h.c.ctx.Err() == nil {
		t.Fatal("the controller's operations were not cancelled")
	}
}

func TestStateMarshalsLikeTheBridgeContract(t *testing.T) {
	cases := []struct {
		state State
		want  string
	}{
		{State{Status: StatusIdle}, `{"status":"idle"}`},
		{State{Status: StatusDownloading, Version: "1.2.0", NotesURL: "u"}, `{"status":"downloading","version":"1.2.0","percent":0,"notesUrl":"u"}`},
		{State{Status: StatusDownloading, Percent: 42}, `{"status":"downloading","percent":42}`},
		{State{Status: StatusAvailable, Version: "1.2.0", Recording: true}, `{"status":"available","version":"1.2.0","recording":true}`},
		{State{Status: StatusDownloaded, Unreachable: true}, `{"status":"downloaded","unreachable":true}`},
		{State{Status: StatusError, Error: "boom"}, `{"status":"error","error":"boom"}`},
		{State{Status: StatusNotAvailable}, `{"status":"not-available"}`},
	}
	for _, tc := range cases {
		got, err := json.Marshal(tc.state)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%+v marshalled to %s, want %s", tc.state, got, tc.want)
		}
	}
}

// Hashing the installer takes seconds. Asked before that, the gate could say idle and a match could
// go live while the file was read, and the app would quit under it.
func TestTheGateIsAskedAfterTheInstallerIsVerifiedNotBefore(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	h.downloaded("4.0.0")
	h.c.verify = func(string, string) error {
		// A match starts while the installer is being read.
		h.set(func(h *harness) { h.busy = BusyRecording })
		return nil
	}

	h.c.InstallNow()

	if _, _, installs, _, _ := h.counts(); installs != 0 {
		t.Fatal("installed although a match started while the installer was being verified")
	}
	h.wantState(State{Status: StatusDownloaded, Version: "4.0.0", Recording: true})
}

// A newer release was about to replace the staged installer, its download waiting on a match. With
// background downloads then turned off it never arrives, and the staged one has to be the update
// again, or the window has no install button for an installer that is sitting on disk.
func TestTurningAutoUpdateOffBringsBackAStagedUpdateANewerOneWasReplacing(t *testing.T) {
	h := newHarness(t, harnessOpts{busy: BusyRecording})
	h.downloaded("1.2.0")
	h.available("1.3.0")
	h.wantState(State{Status: StatusAvailable, Version: "1.3.0", NotesURL: notes("1.3.0"), Recording: true})

	h.c.SetAutoUpdate(false)

	h.wantStatus(StatusDownloaded)
	if got := h.c.State(); got.Version != "1.2.0" || got.Recording {
		t.Fatalf("state = %+v, want the staged 1.2.0 back with no deferral flag", got)
	}
	if !h.armed(testIdleEvery) {
		t.Fatal("the watch for a quiet moment to install was not armed again")
	}
	h.set(func(h *harness) { h.busy = NotBusy })
	h.c.InstallNow()
	if len(h.installs) != 1 || h.installs[0] != h.installerPath("1.2.0") {
		t.Fatalf("installs = %v, want the staged 1.2.0", h.installs)
	}
}
