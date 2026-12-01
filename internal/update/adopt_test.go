package update

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// legacyPrefs is the file 0.1.x's app-prefs.ts writes: two keys, two-space indent, a newline at the end.
func legacyPrefs(launchAtLogin, autoUpdate bool) string {
	return "{\n  \"launchAtLogin\": " + strconv.FormatBool(launchAtLogin) + ",\n  \"autoUpdate\": " + strconv.FormatBool(autoUpdate) + "\n}\n"
}

func writeLegacyPrefs(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, PrefsFileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The installer removes 0.1.x's sign-in entry and this app's default is off, so an install that had
// launch at sign-in on must still have it on after it has updated into this app.
func TestAnUpdatedInstallKeepsItsLaunchAtSignInAndAutoUpdateChoices(t *testing.T) {
	cases := map[string]struct{ launchAtLogin, autoUpdate bool }{
		"launch at sign-in on, auto-update on":   {true, true},
		"launch at sign-in on, auto-update off":  {true, false},
		"launch at sign-in off, auto-update off": {false, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, legacy := filepath.Join(t.TempDir(), "dota-recorder"), filepath.Join(t.TempDir(), "@dota-recorder", "app")
			writeLegacyPrefs(t, legacy, legacyPrefs(c.launchAtLogin, c.autoUpdate))

			copied, err := AdoptLegacyPrefs(dir, legacy)
			if err != nil || !copied {
				t.Fatalf("AdoptLegacyPrefs = %v, %v, want the file copied", copied, err)
			}

			prefs := NewPrefs(dir)
			if prefs.LaunchAtLogin() != c.launchAtLogin || prefs.AutoUpdate() != c.autoUpdate {
				t.Fatalf("this app reads launchAtLogin=%v autoUpdate=%v, 0.1.x had %v and %v",
					prefs.LaunchAtLogin(), prefs.AutoUpdate(), c.launchAtLogin, c.autoUpdate)
			}
			if got, err := os.ReadFile(filepath.Join(legacy, PrefsFileName)); err != nil || string(got) != legacyPrefs(c.launchAtLogin, c.autoUpdate) {
				t.Fatalf("0.1.x's own file changed: %q, %v", got, err)
			}
			if fileExists(prefs.Path() + ".tmp") {
				t.Error("the copy left its temporary file behind")
			}
		})
	}
}

// Once this app has a preferences file, the choices in it are the user's latest. 0.1.x's file is older
// by then and must never come back over them.
func TestPreferencesThisAppAlreadyHasAreNeverReplaced(t *testing.T) {
	dir, legacy := t.TempDir(), t.TempDir()
	writeLegacyPrefs(t, legacy, legacyPrefs(true, true))
	prefs := NewPrefs(dir)
	prefs.SetLaunchAtLogin(false)
	prefs.SetAutoUpdate(false)

	copied, err := AdoptLegacyPrefs(dir, legacy)
	if err != nil || copied {
		t.Fatalf("AdoptLegacyPrefs = %v, %v, want nothing copied", copied, err)
	}
	if prefs.LaunchAtLogin() || prefs.AutoUpdate() {
		t.Fatal("0.1.x's preferences replaced the ones set in this app")
	}

	// And the first copy is the last: a change made in this app survives the next launch.
	fresh, legacyAgain := t.TempDir(), t.TempDir()
	writeLegacyPrefs(t, legacyAgain, legacyPrefs(true, true))
	if copied, err := AdoptLegacyPrefs(fresh, legacyAgain); err != nil || !copied {
		t.Fatalf("first launch: %v, %v", copied, err)
	}
	NewPrefs(fresh).SetLaunchAtLogin(false)
	if copied, err := AdoptLegacyPrefs(fresh, legacyAgain); err != nil || copied {
		t.Fatalf("second launch: %v, %v, want nothing copied", copied, err)
	}
	if NewPrefs(fresh).LaunchAtLogin() {
		t.Fatal("the second launch brought 0.1.x's choice back")
	}
}

// A first install has no 0.1.x folder, and a file 0.1.x itself would have read as its defaults is not
// worth carrying: either way this app starts from its own defaults and writes nothing.
func TestWithNothingToTakeOverThePreferencesStartFromTheDefaults(t *testing.T) {
	cases := map[string]func(t *testing.T, legacy string){
		"no 0.1.x folder": func(*testing.T, string) {},
		"a folder with no preferences in it": func(t *testing.T, legacy string) {
			if err := os.MkdirAll(legacy, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"not JSON":      func(t *testing.T, legacy string) { writeLegacyPrefs(t, legacy, "{\"launchAtLogin\": tr") },
		"an empty file": func(t *testing.T, legacy string) { writeLegacyPrefs(t, legacy, "") },
		"JSON null":     func(t *testing.T, legacy string) { writeLegacyPrefs(t, legacy, "null") },
		"a JSON list":   func(t *testing.T, legacy string) { writeLegacyPrefs(t, legacy, "[true]") },
		"a folder named like the file": func(t *testing.T, legacy string) {
			if err := os.MkdirAll(filepath.Join(legacy, PrefsFileName), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			dir, legacy := filepath.Join(t.TempDir(), "dota-recorder"), filepath.Join(t.TempDir(), "app")
			arrange(t, legacy)

			copied, err := AdoptLegacyPrefs(dir, legacy)
			if err != nil || copied {
				t.Fatalf("AdoptLegacyPrefs = %v, %v, want nothing copied and no error", copied, err)
			}
			prefs := NewPrefs(dir)
			if fileExists(prefs.Path()) {
				t.Fatal("a preferences file was written")
			}
			if prefs.LaunchAtLogin() || !prefs.AutoUpdate() {
				t.Fatal("the preferences aren't the defaults")
			}
		})
	}
}

// A key this app doesn't know, from a newer 0.1.x say, comes across too, and stays through a change.
func TestTheCopyKeepsKeysThisAppDoesNotKnow(t *testing.T) {
	dir, legacy := t.TempDir(), t.TempDir()
	writeLegacyPrefs(t, legacy, "{\n  \"launchAtLogin\": true,\n  \"trayHintShown\": true\n}\n")

	if copied, err := AdoptLegacyPrefs(dir, legacy); err != nil || !copied {
		t.Fatalf("AdoptLegacyPrefs = %v, %v", copied, err)
	}
	prefs := NewPrefs(dir)
	prefs.SetAutoUpdate(false)

	if !prefs.Bool("trayHintShown", false) || !prefs.LaunchAtLogin() || prefs.AutoUpdate() {
		t.Fatalf("after a change the file reads launchAtLogin=%v autoUpdate=%v trayHintShown=%v",
			prefs.LaunchAtLogin(), prefs.AutoUpdate(), prefs.Bool("trayHintShown", false))
	}
}

// 0.1.x's relaunch-marker.ts writes String(Date.now()) with no newline. This app reads that marker on
// the launch that follows a hand-over, under the same five-minute rule.
func TestAMarkerWrittenByTheLegacyAppIsReadTheSameWay(t *testing.T) {
	now := time.UnixMilli(1_796_000_000_000)
	write := func(t *testing.T, age time.Duration) string {
		t.Helper()
		dir := t.TempDir()
		content := strconv.FormatInt(now.Add(-age).UnixMilli(), 10)
		if err := os.WriteFile(filepath.Join(dir, RelaunchHiddenMarkerName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	fresh := write(t, 40*time.Second)
	if !ConsumeRelaunchHiddenMarker(fresh, now) {
		t.Error("a marker 0.1.x wrote 40 seconds ago was not honoured")
	}
	if fileExists(filepath.Join(fresh, RelaunchHiddenMarkerName)) {
		t.Error("the marker was left in 0.1.x's folder")
	}

	stale := write(t, 6*time.Minute)
	if ConsumeRelaunchHiddenMarker(stale, now) {
		t.Error("a marker from an install that never relaunched was honoured")
	}
	if fileExists(filepath.Join(stale, RelaunchHiddenMarkerName)) {
		t.Error("the stale marker was left in 0.1.x's folder")
	}
}

// A power cut right after the copy can leave the file renamed into place and empty. Such a file holds
// no preferences, so it must not stand in the copy's way for good.
func TestAFileThatHoldsNoPreferencesIsNotTakenForTheAppsOwn(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "cut short": `{"launchAtLogin": tr`, "not an object": `[]`, "null": `null`} {
		t.Run(name, func(t *testing.T) {
			dir, legacy := t.TempDir(), t.TempDir()
			writeLegacyPrefs(t, legacy, legacyPrefs(true, false))
			if err := os.WriteFile(filepath.Join(dir, PrefsFileName), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}

			copied, err := AdoptLegacyPrefs(dir, legacy)

			if err != nil || !copied {
				t.Fatalf("AdoptLegacyPrefs = %v, %v, want 0.1.x's preferences copied", copied, err)
			}
			if prefs := NewPrefs(dir); !prefs.LaunchAtLogin() || prefs.AutoUpdate() {
				t.Errorf("launch at sign-in = %v, auto-update = %v, want 0.1.x's on and off", prefs.LaunchAtLogin(), prefs.AutoUpdate())
			}
		})
	}
}
