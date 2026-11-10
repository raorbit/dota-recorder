package shell

import (
	"log/slog"

	"github.com/raorbit/dota-recorder-go/internal/procs"
)

// Host is the Go side of window.dotarec (frontend/src/api/wails-bridge.ts); Wails exposes its
// exported methods to the renderer. BridgeToken is real. The rest answer the way the UI expects from
// a machine where nothing is set up yet, until the milestone named on each one implements it.
type Host struct {
	token string
	log   *slog.Logger
}

// UpdateState matches UpdateState in frontend/src/api/bridge-contract.ts.
type UpdateState struct {
	Status      string  `json:"status"`
	Version     string  `json:"version,omitempty"`
	Percent     float64 `json:"percent,omitempty"`
	NotesURL    string  `json:"notesUrl,omitempty"`
	Error       string  `json:"error,omitempty"`
	Recording   bool    `json:"recording,omitempty"`
	Unreachable bool    `json:"unreachable,omitempty"`
}

// BridgeToken returns this launch's bridge secret. The renderer asks once per page load, so the log
// line doubles as proof that a window's JavaScript really ran. scripts/spike-gate.ps1 counts it.
func (h *Host) BridgeToken() string {
	h.log.Info("shell: renderer loaded")
	return h.token
}

// SelectFolder opens the native folder picker and returns the chosen path, or nil if cancelled.
// Not implemented until M4; it reads as a cancel.
func (h *Host) SelectFolder() *string {
	return nil
}

// GetLaunchAtLogin reports whether the app starts at sign-in. Not implemented until M4.
func (h *Host) GetLaunchAtLogin() bool {
	return false
}

// SetLaunchAtLogin returns the value actually in effect, so the UI stays truthful. Not implemented
// until M4.
func (h *Host) SetLaunchAtLogin(bool) bool {
	return false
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

// GetAutoUpdate reports whether updates download in the background. Not implemented until M4.
func (h *Host) GetAutoUpdate() bool {
	return false
}

// SetAutoUpdate returns the value actually in effect. Not implemented until M4.
func (h *Host) SetAutoUpdate(bool) bool {
	return false
}

// GetUpdateState returns the update lifecycle's current state. Not implemented until M4.
func (h *Host) GetUpdateState() UpdateState {
	return UpdateState{Status: "idle"}
}

// CheckForUpdates starts a manual update check. Not implemented until M4.
func (h *Host) CheckForUpdates() UpdateState {
	return UpdateState{Status: "idle"}
}

// InstallUpdateNow installs a downloaded update. Not implemented until M4.
func (h *Host) InstallUpdateNow() {}

// OpenReleaseNotes opens a version's release notes in the browser. Not implemented until M4.
func (h *Host) OpenReleaseNotes(string) {}
