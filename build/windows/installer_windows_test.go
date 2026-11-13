// Package windows_test checks the parts of the installer that can be run without installing anything.
package windows_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// requireNSISEnv turns a missing makensis from a skip into a failure. CI sets it, so the probe can't
// quietly stop running there.
const requireNSISEnv = "DOTAREC_REQUIRE_NSIS"

func findMakensis(t *testing.T) string {
	t.Helper()
	if path, err := exec.LookPath("makensis"); err == nil {
		return path
	}
	// Where NSIS installs itself. Its installer doesn't add that folder to PATH.
	if programs := os.Getenv("ProgramFiles(x86)"); programs != "" {
		path := filepath.Join(programs, "NSIS", "makensis.exe")
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	if os.Getenv(requireNSISEnv) != "" {
		t.Fatalf("makensis not found, and %s is set", requireNSISEnv)
	}
	t.Skip("makensis not found; install NSIS to run the installer's argument probe")
	return ""
}

// The installer is started by two updaters with different arguments: this app's own, and the
// electron-updater inside 0.1.x when such an install updates into this app. The probe is a real NSIS
// executable built from the macro the installer uses, so this runs NSIS's own command-line parsing.
func TestTheInstallerReadsBothUpdatersArguments(t *testing.T) {
	makensis := findMakensis(t)
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.exe")
	script := filepath.Join("testdata", "update-args-probe.nsi")
	if out, err := exec.Command(makensis, "-V2", "-DOUT="+probe, script).CombinedOutput(); err != nil {
		t.Fatalf("compile the probe: %v\n%s", err, out)
	}

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"this app's updater", []string{"/S", "/UPDATE"}, "update=1 start=1"},
		{"0.1.x's updater", []string{"--updated", "/S", "--force-run"}, "update=1 start=1"},
		{"electron-updater told not to start the app", []string{"--updated", "/S"}, "update=1 start=0"},
		{"electron-updater showing the pages", []string{"--updated", "--force-run"}, "update=1 start=0"},
		{"a silent first install", []string{"/S"}, "update=0 start=0"},
		{"a first install by hand", nil, "update=0 start=0"},
		{"a silent install asked to start the app", []string{"/S", "--force-run"}, "update=0 start=1"},
		{"the update flag with the pages showing", []string{"/UPDATE"}, "update=1 start=0"},
		{"an install folder that only looks like a flag", []string{"/S", `/D=C:\apps\updated`}, "update=0 start=0"},
	}
	result := filepath.Join(dir, "result.txt")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := os.Remove(result); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if out, err := exec.CommandContext(ctx, probe, c.args...).CombinedOutput(); err != nil {
				t.Fatalf("run the probe with %q: %v\n%s", c.args, err, out)
			}
			got, err := os.ReadFile(result)
			if err != nil {
				t.Fatalf("the probe wrote no result: %v", err)
			}
			if string(got) != c.want {
				t.Fatalf("with %q the installer decided %q, want %q", c.args, got, c.want)
			}
		})
	}
}

// The probe tests the macro, so the installer has to be the macro's only reader of the command line.
func TestTheInstallerReadsItsArgumentsThroughTheProbedMacro(t *testing.T) {
	body, err := os.ReadFile("installer.nsi")
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	for _, want := range []string{`!include "update-args.nsh"`, "!insertmacro ReadUpdateArgs", "$StartedAsUpdate", "$StartAppAfter"} {
		if !strings.Contains(script, want) {
			t.Errorf("installer.nsi has no %s", want)
		}
	}
	for _, own := range []string{"${GetOptions}", "${GetParameters}"} {
		if strings.Contains(script, own) {
			t.Errorf("installer.nsi calls %s itself, which the probe doesn't cover; read the command line in update-args.nsh", own)
		}
	}
}
