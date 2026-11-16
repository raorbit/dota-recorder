package shell

import (
	"context"
	"log/slog"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

// Host is the Go side of window.dotarec (frontend/src/api/wails-bridge.ts); Wails exposes its
// exported methods to the renderer. They are the things a page can't do for itself: read this
// launch's secret, open a native dialog, touch the registry, start an installer.
type Host struct {
	shell *Shell
	token string
	log   *slog.Logger
}

// BridgeToken returns this launch's bridge secret. The renderer asks once per page load, so the log
// line doubles as proof that a window's JavaScript really ran. scripts/spike-gate.ps1 counts it.
func (h *Host) BridgeToken() string {
	h.log.Info("shell: renderer loaded")
	return h.token
}

// SelectFolder opens the native folder picker and returns the chosen path, or nil if cancelled.
func (h *Host) SelectFolder() *string {
	path, err := h.shell.selectFolder()
	if err != nil {
		h.log.Warn("shell: the folder picker failed", "err", err)
		return nil
	}
	if path == "" {
		return nil
	}
	return &path
}

// GetLaunchAtLogin reports whether the app starts, hidden in the tray, when the user signs in.
func (h *Host) GetLaunchAtLogin() bool {
	return h.shell.prefs != nil && h.shell.prefs.LaunchAtLogin()
}

// SetLaunchAtLogin returns whether the app now starts at sign-in, which is the old value when the
// registry didn't take the change, so the UI stays truthful.
func (h *Host) SetLaunchAtLogin(on bool) bool {
	return h.shell.setLaunchAtLogin(on)
}

// RevealPath shows a recording in Explorer, selected in its folder. The path comes from the renderer,
// so it is checked first, and a file that has gone is left alone: a row swept by retention keeps its
// path on screen until the next reload, and opening an empty folder for it helps nobody.
func (h *Host) RevealPath(path string) {
	target, ok := procs.RevealablePath(path)
	if !ok {
		h.log.Warn("shell: refused to reveal a path", "path", path)
		return
	}
	if !procs.PathIsAccessible(target) {
		return
	}
	if err := procs.RevealInExplorer(target); err != nil {
		h.log.Warn("shell: could not reveal a file", "file", target, "err", err)
	}
}

// GetAutoUpdate reports whether updates download in the background.
func (h *Host) GetAutoUpdate() bool {
	return h.shell.prefs != nil && h.shell.prefs.AutoUpdate()
}

// SetAutoUpdate returns the value actually in effect. Through the updater when there is one, so
// turning it on checks at once and turning it off drops a download that was waiting.
func (h *Host) SetAutoUpdate(on bool) bool {
	if updater := h.shell.currentUpdater(); updater != nil {
		return updater.SetAutoUpdate(on)
	}
	return h.shell.prefs != nil && h.shell.prefs.SetAutoUpdate(on)
}

// GetUpdateState returns the update lifecycle's current state.
func (h *Host) GetUpdateState() UpdateState {
	if updater := h.shell.currentUpdater(); updater != nil {
		return toUpdateState(updater.State())
	}
	if h.shell.dryRun {
		return dryRunUpdateState
	}
	return UpdateState{Status: string(update.StatusIdle)}
}

// CheckForUpdates checks now, whatever the auto-update preference says, and returns the state the
// check left. A download it starts carries on in the background and reports through the event.
func (h *Host) CheckForUpdates() UpdateState {
	updater := h.shell.currentUpdater()
	if updater == nil && h.shell.dryRun {
		return dryRunUpdateState
	}
	if updater == nil {
		return UpdateState{Status: string(update.StatusNotAvailable)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	defer cancel()
	return toUpdateState(updater.Check(ctx))
}

// InstallUpdateNow installs a downloaded update and restarts. With a match recording it does nothing
// but say so in the update state.
func (h *Host) InstallUpdateNow() {
	if updater := h.shell.currentUpdater(); updater != nil {
		updater.InstallNow()
	}
}

// OpenReleaseNotes opens a version's release page in the browser. The URL is built here from the
// version, so the page can never send the shell to an address of its choosing.
func (h *Host) OpenReleaseNotes(version string) {
	url := update.ReleaseNotesURL(appinfo.ReleaseOwner, appinfo.ReleaseRepo, version)
	if err := h.shell.app.Browser.OpenURL(url); err != nil {
		h.log.Warn("shell: could not open the release notes", "url", url, "err", err)
	}
}
