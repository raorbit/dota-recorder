package update

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingPrefsReadAsTheDefaults(t *testing.T) {
	p := NewPrefs(t.TempDir())
	if !p.AutoUpdate() {
		t.Error("auto-update should default on")
	}
	if p.LaunchAtLogin() {
		t.Error("launch at login should default off")
	}
	if fileExists(p.Path()) {
		t.Error("reading created the file")
	}
}

func TestPrefsPersistAcrossInstances(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-yet-created")
	p := NewPrefs(dir)
	if got := p.SetAutoUpdate(false); got {
		t.Fatal("SetAutoUpdate(false) returned true")
	}
	if got := p.SetLaunchAtLogin(true); !got {
		t.Fatal("SetLaunchAtLogin(true) returned false")
	}

	again := NewPrefs(dir)
	if again.AutoUpdate() || !again.LaunchAtLogin() {
		t.Fatalf("read back autoUpdate=%v launchAtLogin=%v", again.AutoUpdate(), again.LaunchAtLogin())
	}
	if p.Path() != filepath.Join(dir, "app-prefs.json") {
		t.Fatalf("path = %q", p.Path())
	}
	data, _ := os.ReadFile(p.Path())
	if !strings.HasSuffix(string(data), "}\n") || !strings.Contains(string(data), "\n  \"autoUpdate\": false") {
		t.Fatalf("file is not indented JSON with a trailing newline:\n%s", data)
	}
}

func TestRewritingPrefsKeepsUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	p := NewPrefs(dir)
	original := `{"launchAtLogin": true, "windowBounds": {"x": 10, "y": 20}, "theme": "dark <b>", "count": 3}`
	if err := os.WriteFile(p.Path(), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	p.SetAutoUpdate(false)

	var got map[string]any
	data, _ := os.ReadFile(p.Path())
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["theme"] != "dark <b>" || got["count"] != float64(3) || got["launchAtLogin"] != true || got["autoUpdate"] != false {
		t.Fatalf("rewritten file = %v", got)
	}
	bounds, _ := got["windowBounds"].(map[string]any)
	if bounds["x"] != float64(10) || bounds["y"] != float64(20) {
		t.Fatalf("nested unknown key lost: %v", got["windowBounds"])
	}
	if !strings.Contains(string(data), "dark <b>") {
		t.Fatal("HTML characters were escaped")
	}
}

func TestPrefsReadNonBooleansAsTheDefault(t *testing.T) {
	p := NewPrefs(t.TempDir())
	if err := os.WriteFile(p.Path(), []byte(`{"autoUpdate": "no", "launchAtLogin": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 0.1.x read autoUpdate as "anything but false" and launchAtLogin as "only true".
	if !p.AutoUpdate() || p.LaunchAtLogin() {
		t.Fatalf("autoUpdate=%v launchAtLogin=%v", p.AutoUpdate(), p.LaunchAtLogin())
	}
	if !p.Bool("missing", true) || p.Bool("missing", false) {
		t.Fatal("a missing key did not read as its default")
	}
}

func TestACorruptPrefsFileReadsAsTheDefaults(t *testing.T) {
	p := NewPrefs(t.TempDir())
	for _, junk := range []string{"{not json", "null", "[1,2]"} {
		if err := os.WriteFile(p.Path(), []byte(junk), 0o644); err != nil {
			t.Fatal(err)
		}
		if !p.AutoUpdate() || p.LaunchAtLogin() {
			t.Errorf("%q: autoUpdate=%v launchAtLogin=%v", junk, p.AutoUpdate(), p.LaunchAtLogin())
		}
	}
	if !p.SetLaunchAtLogin(true) {
		t.Fatal("could not write over a corrupt file")
	}
}

func TestAFailedPrefsWriteReportsTheValueStillInEffect(t *testing.T) {
	// A file where the directory should be makes every write fail.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p := NewPrefs(blocker)
	if got := p.SetAutoUpdate(false); !got {
		t.Fatal("reported auto-update off although nothing was stored")
	}
}

func TestTheControllerStoresTheAutoUpdatePreference(t *testing.T) {
	dir := t.TempDir()
	c, err := NewController(Options{CurrentVersion: "1.0.0", Owner: "o", Repo: "r", DownloadDir: t.TempDir(), PrefsDir: dir,
		Busy: func(context.Context) Busy { return NotBusy }, IdleForInstall: func(context.Context) bool { return false }, Install: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if !c.AutoUpdate() {
		t.Fatal("auto-update should default on")
	}
	if c.SetAutoUpdate(false) || c.AutoUpdate() || NewPrefs(dir).AutoUpdate() {
		t.Fatal("turning auto-update off did not stick")
	}
}
