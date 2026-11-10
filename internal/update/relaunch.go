package update

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// RelaunchHiddenMarkerName is the marker file that tells the next launch to start in the tray.
	RelaunchHiddenMarkerName = "relaunch-hidden"

	// RelaunchMarkerMaxAge is how fresh the marker must be to count. An install and relaunch takes
	// well under a minute.
	RelaunchMarkerMaxAge = 5 * time.Minute
)

// RelaunchMarker is the controller's seam for the relaunch after an unattended install. That install
// happens with the window closed to the tray, so the app the installer starts again should come back
// to the tray too rather than pop a window onto whatever the user is doing.
type RelaunchMarker interface {
	// MarkHidden runs right before an unattended install hands off to the installer.
	MarkHidden()
	// Clear runs when an install did not go ahead, since no relaunch is coming.
	Clear()
}

// FileRelaunchMarker keeps the marker as a file in Dir holding the time it was written.
type FileRelaunchMarker struct {
	Dir string
	// Now defaults to time.Now.
	Now func() time.Time
}

// MarkHidden writes the marker. Best effort: a failed write only means the relaunch shows the window.
func (m FileRelaunchMarker) MarkHidden() {
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	WriteRelaunchHiddenMarker(m.Dir, now())
}

// Clear removes the marker.
func (m FileRelaunchMarker) Clear() {
	ClearRelaunchHiddenMarker(m.Dir)
}

// WriteRelaunchHiddenMarker writes the marker into dir, creating dir. Best effort.
func WriteRelaunchHiddenMarker(dir string, now time.Time) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, RelaunchHiddenMarkerName), []byte(strconv.FormatInt(now.UnixMilli(), 10)), 0o644)
}

// ClearRelaunchHiddenMarker removes the marker from dir. A missing one is fine.
func ClearRelaunchHiddenMarker(dir string) {
	_ = os.Remove(filepath.Join(dir, RelaunchHiddenMarkerName))
}

// ConsumeRelaunchHiddenMarker reads and removes the marker, reporting whether it was there and
// written within RelaunchMarkerMaxAge. A stale one is ignored, so a relaunch that never came (the
// install failed and the app recovered, or someone launched by hand days later) can't make an
// ordinary launch start hidden.
func ConsumeRelaunchHiddenMarker(dir string, now time.Time) bool {
	data, err := os.ReadFile(filepath.Join(dir, RelaunchHiddenMarkerName))
	if err != nil {
		return false
	}
	ClearRelaunchHiddenMarker(dir)
	writtenAt, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return false
	}
	age := now.UnixMilli() - writtenAt
	return age >= 0 && age <= RelaunchMarkerMaxAge.Milliseconds()
}
