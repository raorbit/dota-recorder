package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/update"
)

// legacyShellState is the folder Electron gave 0.1.x, holding what its shell kept there.
func legacyShellState(t *testing.T, prefs string, markerAge time.Duration, now time.Time) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "@dota-recorder", "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if prefs != "" {
		if err := os.WriteFile(filepath.Join(dir, update.PrefsFileName), []byte(prefs), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if markerAge >= 0 {
		writtenAt := strconv.FormatInt(now.Add(-markerAge).UnixMilli(), 10)
		if err := os.WriteFile(filepath.Join(dir, update.RelaunchHiddenMarkerName), []byte(writtenAt), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// The hand-over as 0.1.x does it unattended: it wrote its marker, quit, and its updater ran this app's
// installer, which started this app. The window must stay closed, and launch at sign-in must still be
// on, though both facts sit in 0.1.x's folder and not in this app's.
func TestTheFirstLaunchAfterAnUnattendedHandOverStaysInTheTrayAndKeepsLaunchAtSignIn(t *testing.T) {
	now := time.UnixMilli(1_796_000_000_000)
	dataDir := filepath.Join(t.TempDir(), "dota-recorder")
	legacy := legacyShellState(t, "{\n  \"launchAtLogin\": true,\n  \"autoUpdate\": true\n}\n", 30*time.Second, now)

	if !adoptLegacyShellState(discardLogger(), dataDir, legacy, now) {
		t.Error("the launch would open the window over whatever the user is doing")
	}
	if !update.NewPrefs(dataDir).LaunchAtLogin() {
		t.Error("launch at sign-in was lost in the hand-over")
	}
	if exists(filepath.Join(legacy, update.RelaunchHiddenMarkerName)) {
		t.Error("0.1.x's marker is still there, and would hide the next launch too")
	}

	// The launch after that is an ordinary one: the window opens, and the preferences are this app's.
	if adoptLegacyShellState(discardLogger(), dataDir, legacy, now.Add(time.Minute)) {
		t.Error("the second launch stayed in the tray")
	}
}

// "Restart to update" in 0.1.x's window writes no marker: the user asked, and the window comes back.
func TestAHandOverTheUserAskedForOpensTheWindow(t *testing.T) {
	now := time.UnixMilli(1_796_000_000_000)
	dataDir := filepath.Join(t.TempDir(), "dota-recorder")
	legacy := legacyShellState(t, "{\n  \"launchAtLogin\": false,\n  \"autoUpdate\": true\n}\n", -1, now)

	if adoptLegacyShellState(discardLogger(), dataDir, legacy, now) {
		t.Error("the launch stayed in the tray with no marker anywhere")
	}
	if update.NewPrefs(dataDir).LaunchAtLogin() {
		t.Error("launch at sign-in came on by itself")
	}
}

// A marker left by a 0.1.x install that failed days ago must not hide a launch, and must not linger.
func TestAStaleMarkerInTheLegacyFolderIsRemovedAndIgnored(t *testing.T) {
	now := time.UnixMilli(1_796_000_000_000)
	legacy := legacyShellState(t, "", 72*time.Hour, now)

	if adoptLegacyShellState(discardLogger(), t.TempDir(), legacy, now) {
		t.Error("a marker three days old kept the window closed")
	}
	if exists(filepath.Join(legacy, update.RelaunchHiddenMarkerName)) {
		t.Error("the stale marker is still there")
	}
}

// This app's own updater writes its marker in the data folder, as before. That has to keep working
// with a 0.1.x folder present, absent, or not known at all.
func TestThisAppsOwnMarkerStillKeepsTheWindowClosed(t *testing.T) {
	now := time.UnixMilli(1_796_000_000_000)
	for name, legacy := range map[string]string{
		"no 0.1.x folder":               filepath.Join(t.TempDir(), "missing"),
		"0.1.x's folder can't be found": "",
		"a 0.1.x folder with nothing":   legacyShellState(t, "", -1, now),
	} {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			update.WriteRelaunchHiddenMarker(dataDir, now.Add(-20*time.Second))

			if !adoptLegacyShellState(discardLogger(), dataDir, legacy, now) {
				t.Error("this app's own marker was not honoured")
			}
			if exists(filepath.Join(dataDir, update.RelaunchHiddenMarkerName)) {
				t.Error("the marker was not used up")
			}
			if exists(filepath.Join(dataDir, update.PrefsFileName)) {
				t.Error("a preferences file appeared from nowhere")
			}
		})
	}
}

// Everything else in 0.1.x's folder is Chromium's and stays as it is.
func TestNothingElseInTheLegacyFolderIsTouched(t *testing.T) {
	now := time.UnixMilli(1_796_000_000_000)
	prefs := "{\n  \"launchAtLogin\": true,\n  \"autoUpdate\": false\n}\n"
	legacy := legacyShellState(t, prefs, 10*time.Second, now)
	for _, name := range []string{"Preferences", "Local State"} {
		if err := os.WriteFile(filepath.Join(legacy, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	adoptLegacyShellState(discardLogger(), t.TempDir(), legacy, now)

	entries, err := os.ReadDir(legacy)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) != 3 {
		t.Fatalf("0.1.x's folder now holds %q, want its two Chromium files and its preferences", names)
	}
	if got, err := os.ReadFile(filepath.Join(legacy, update.PrefsFileName)); err != nil || string(got) != prefs {
		t.Fatalf("0.1.x's preferences file changed: %q, %v", got, err)
	}
}
