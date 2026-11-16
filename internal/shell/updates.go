package shell

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

const (
	// updateStateEvent is the event the window listens on for update progress (UPDATE_STATE_EVENT in
	// frontend/src/api/wails-bridge.ts).
	updateStateEvent = "updates:state"

	// updateCheckTimeout bounds a check the window asked for, a little past the updater's own limit.
	updateCheckTimeout = 35 * time.Second
)

// Updater is the self-updater as the window drives it. *update.Controller satisfies it.
type Updater interface {
	State() update.State
	Check(ctx context.Context) update.State
	InstallNow()
	SetAutoUpdate(on bool) bool
}

// UpdateState matches UpdateState in frontend/src/api/bridge-contract.ts.
type UpdateState struct {
	Status  string `json:"status"`
	Version string `json:"version,omitempty"`
	// Percent is set only while downloading, where 0 is a real value the progress bar shows.
	Percent     *int   `json:"percent,omitempty"`
	NotesURL    string `json:"notesUrl,omitempty"`
	Error       string `json:"error,omitempty"`
	Recording   bool   `json:"recording,omitempty"`
	Unreachable bool   `json:"unreachable,omitempty"`
	// DryRun says the app only watches matches (DryRunFlag). The window marks itself from this,
	// which a dry run hands it in place of an update state.
	DryRun bool `json:"dryRun,omitempty"`
}

func toUpdateState(state update.State) UpdateState {
	out := UpdateState{
		Status:      string(state.Status),
		Version:     state.Version,
		NotesURL:    state.NotesURL,
		Error:       state.Error,
		Recording:   state.Recording,
		Unreachable: state.Unreachable,
	}
	if state.Status == update.StatusDownloading {
		percent := state.Percent
		out.Percent = &percent
	}
	return out
}

// dryRunUpdateState is what the update controls show in a dry run, which has no updater. An update
// would come back as a normal run that records, and without OBS a dry run can't tell an open Dota
// from a closed one, so its unattended install could land in the middle of a session.
var dryRunUpdateState = UpdateState{
	Status: string(update.StatusError),
	Error:  "A dry run doesn't update itself. Quit it from the tray and start the app without " + DryRunFlag + " to update.",
	DryRun: true,
}

// SetUpdater hands the shell the updater. Until it has one, as in a development build that can't
// update itself, the window's update controls answer that nothing is going on.
func (s *Shell) SetUpdater(updater Updater) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updater = updater
}

func (s *Shell) currentUpdater() Updater {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updater
}

// EmitUpdateState pushes an update state to the window. The updater calls it while holding its own
// lock, so it only queues the event and never calls back into the updater.
func (s *Shell) EmitUpdateState(state update.State) {
	s.app.Event.Emit(updateStateEvent, toUpdateState(state))
}

// InstallUpdate starts a downloaded installer and quits the app so the installer can replace it. The
// updater only calls it with nothing recording. The installer runs silently, skips the firewall step
// that would raise a UAC prompt, waits for this process to go, and starts the new version.
func (s *Shell) InstallUpdate(installer string) error {
	// main gives a dry run no updater. This holds the line should one ever be wired in.
	if s.dryRun {
		return fmt.Errorf("a dry run doesn't update itself")
	}
	if s.quitting.Load() {
		return fmt.Errorf("the app is already quitting")
	}
	if _, err := os.Stat(installer); err != nil {
		return fmt.Errorf("the installer is gone: %w", err)
	}
	if err := procs.StartDetached(installer, "/S", "/UPDATE"); err != nil {
		return err
	}
	s.log.Info("shell: installer started, quitting for the update", "installer", installer)
	// Off this goroutine: the updater is waiting for this call to return, and quitting waits for
	// the updater to stop.
	go s.quit()
	return nil
}

// IdleInTray reports that no window is open and the app isn't on its way out.
func (s *Shell) IdleInTray() bool {
	if s.quitting.Load() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.window == nil
}

// UpdateBusy is the gate in front of every download and install. Anything short of a recorder that
// answers and is doing nothing counts as busy: an update must never cost a recording.
func UpdateBusy(reading StatusReading, ok bool) update.Busy {
	if !ok {
		return update.BusyUnreachable
	}
	if reading.Recording || reading.FSMState != "IDLE" {
		return update.BusyRecording
	}
	return update.NotBusy
}

// IdleForInstall is the stricter test for installing with nobody watching: nothing recording, OBS not
// wanted (Dota closed and no frames lately), no delete still to do, and the window closed to the tray.
// The install quits the app, and a delete still waiting on the maintenance lock may not get to run
// first: its row would be back after the relaunch with nothing said.
func (s *Shell) IdleForInstall(reading StatusReading, ok bool) bool {
	return UpdateBusy(reading, ok) == update.NotBusy && !reading.OBSWanted && reading.PendingDeletes == 0 && s.IdleInTray()
}

// setLaunchAtLogin applies the preference to Windows and stores it, returning whether the app now
// starts at sign-in. A change the Run key didn't take is not stored, so the toggle and the stored
// preference both say what Windows will really do. A development build keeps the preference but
// leaves the registry alone.
func (s *Shell) setLaunchAtLogin(on bool) bool {
	if s.prefs == nil {
		return false
	}
	if !appinfo.IsInstalledBuild() {
		return s.prefs.SetLaunchAtLogin(on)
	}
	exe, err := os.Executable()
	if err != nil {
		s.log.Warn("shell: could not find the app's own path for the sign-in entry", "err", err)
		return s.prefs.LaunchAtLogin()
	}
	return s.switchLaunchAtLogin(userRunKey{}, exe, on)
}

// switchLaunchAtLogin is setLaunchAtLogin once the app knows its path, with the Run key as a seam
// for tests.
func (s *Shell) switchLaunchAtLogin(key runKey, exe string, on bool) bool {
	inEffect, err := switchLoginItem(key, appinfo.ProductName, s.loginCommand(exe), on)
	if err != nil {
		s.log.Warn("shell: could not update the sign-in entry", "err", err, "startsAtSignIn", inEffect)
	}
	if stored := s.prefs.SetLaunchAtLogin(inEffect); stored != inEffect {
		// The next start puts the Run key back in line with what is stored.
		s.log.Warn("shell: could not store the launch-at-login preference", "startsAtSignIn", inEffect)
	}
	return inEffect
}

// applyLaunchAtLogin makes Windows match the stored preference. It runs at every start as well, so
// an entry that points at an older install path is put right.
func (s *Shell) applyLaunchAtLogin() {
	if s.prefs == nil || !appinfo.IsInstalledBuild() {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		s.log.Warn("shell: could not find the app's own path for the sign-in entry", "err", err)
		return
	}
	if err := applyLoginItem(userRunKey{}, appinfo.ProductName, s.loginCommand(exe), s.prefs.LaunchAtLogin()); err != nil {
		s.log.Warn("shell: could not update the sign-in entry", "err", err)
	}
}

// selectFolder shows the native folder picker over the window and returns the chosen folder, or blank
// if the user cancelled.
func (s *Shell) selectFolder() (string, error) {
	dialog := s.app.Dialog.OpenFile().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true).
		SetTitle("Choose recording folder")
	s.mu.Lock()
	window := s.window
	s.mu.Unlock()
	if window != nil {
		dialog = dialog.AttachToWindow(window)
	}
	return dialog.PromptForSingleSelection()
}
