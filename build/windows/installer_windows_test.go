// Package windows_test checks the parts of the installer that can be run without installing anything.
package windows_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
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

// An install clears the obs folder in the folder it installs into, and an uninstall removes the obs
// and ffmpeg folders there, so the installer goes only into a folder that is empty or missing, an
// earlier install of this app, the folder this app's uninstall key names, the folder 0.1.x's own key
// names as the one 0.1.x is installed in, or the default folder. The probe is built from the
// installer's macro and started the ways the installer is: with /D= naming a folder (a script, or the
// directory page's folder), and with no /D= from the two updaters, which leaves $INSTDIR at the
// folder already installed in (the one the uninstall key names, else the default one).
func TestTheInstallerInstallsOnlyIntoAFolderItMayClear(t *testing.T) {
	makensis := findMakensis(t)
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.exe")
	script := filepath.Join("testdata", "install-dir-probe.nsi")
	// The probe's uninstall key is one of the test's own, never this app's real one, and one per
	// process, so runs of this test at the same time don't see each other's.
	key := fmt.Sprintf(`Software\dotarec-install-dir-probe-%d`, os.Getpid())
	// The key 0.1.x's installer keeps its folder under is one of the test's own too.
	legacyKey := key + "-legacy"
	if out, err := exec.Command(makensis, "-V2", "-DOUT="+probe, "-DUNINSTALL_KEY="+key, "-DLEGACY_INSTALL_KEY="+legacyKey, script).CombinedOutput(); err != nil {
		t.Fatalf("compile the probe: %v\n%s", err, out)
	}
	deleteKey := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{key, legacyKey} {
			if err := registry.DeleteKey(registry.CURRENT_USER, k); err != nil && !errors.Is(err, registry.ErrNotExist) {
				t.Errorf(`delete HKCU\%s: %v`, k, err)
			}
		}
	}
	t.Cleanup(func() { deleteKey(t) })
	setInstallLocation := func(t *testing.T, k, location string) {
		t.Helper()
		opened, _, err := registry.CreateKey(registry.CURRENT_USER, k, registry.SET_VALUE)
		if err != nil {
			t.Fatal(err)
		}
		err = opened.SetStringValue("InstallLocation", location)
		opened.Close()
		if err != nil {
			t.Fatal(err)
		}
	}

	const defaultFolder = "Dota 2 Recorder"
	// An install whose dotarec.exe has gone: antivirus took it, or an uninstall was killed after
	// deleting it.
	lostExe := []string{"uninstall.exe", `obs\bin\64bit\obs64.exe`, `ffmpeg\ffmpeg.exe`}
	// What 0.1.x's installer puts in its folder: the Electron exe, its uninstaller and the rest.
	legacyInstall := []string{"Dota 2 Recorder.exe", "Uninstall Dota 2 Recorder.exe", `resources\app.asar`, `locales\en-US.pak`}
	cases := []struct {
		name       string
		flags      string   // the command line before any /D=
		folder     string   // $INSTDIR, in dir; /D= names it unless it is the default or the registered folder
		registered string   // the InstallLocation the uninstall key holds, in dir; "" leaves the key out
		legacy     string   // the InstallLocation 0.1.x's own key holds, in dir; "" leaves that key out
		files      []string // what the folder holds; nil leaves it missing
		want       string
	}{
		{"a first install into the default folder", "", defaultFolder, "", "", nil, "usable=1"},
		{"this app's updater, with leftovers in the default folder", "/S /UPDATE", defaultFolder, "", "", []string{`obs\bin\64bit\obs64.exe`}, "usable=1"},
		{"0.1.x's updater handing over into the default folder", "--updated /S --force-run", defaultFolder, "", "", []string{`obs\data\obs.ini`}, "usable=1"},
		{"0.1.x's updater, with 0.1.x in the default folder", "--updated /S --force-run", defaultFolder, "", defaultFolder, legacyInstall, "usable=1"},
		{"a folder that doesn't exist yet", "/S", "new folder", "", "", nil, "usable=1"},
		{"an empty folder", "/S", "empty", "", "", []string{}, "usable=1"},
		{"an earlier install somewhere else", "/S /UPDATE", `Apps\recorder`, "", "", []string{"dotarec.exe", "uninstall.exe", `obs\bin\64bit\obs64.exe`, `ffmpeg\ffmpeg.exe`}, "usable=1"},
		{"this app's updater, into the registered folder that lost its exe", "/S /UPDATE", `Apps\DotaRecGo`, `Apps\DotaRecGo`, "", lostExe, "usable=1"},
		{"0.1.x's updater, into the registered folder that lost its exe", "--updated /S --force-run", `Apps\DotaRecGo`, `Apps\DotaRecGo`, "", lostExe, "usable=1"},
		{"the registered folder named in another letter case", "/S", `Apps\DotaRecGo`, `APPS\dotarecgo`, "", lostExe, "usable=1"},
		{"a folder like an install, with the uninstall key naming another", "/S", `Apps\Old`, `Apps\DotaRecGo`, "", lostExe, "usable=0"},
		{"the folder 0.1.x was put in, named by the directory page", "", `Games\Recorder 0.1`, "", `Games\Recorder 0.1`, legacyInstall, "usable=1"},
		{"the folder 0.1.x was put in, named by a script", "/S", `Games\Recorder 0.1`, "", `Games\Recorder 0.1`, legacyInstall, "usable=1"},
		{"0.1.x's folder, with its key written in another letter case and a trailing backslash", "/S", `Games\Recorder 0.1`, "", `GAMES\recorder 0.1` + `\`, legacyInstall, "usable=1"},
		{"0.1.x's folder once its exe has gone", "/S", `Games\Recorder 0.1`, "", `Games\Recorder 0.1`, []string{`resources\app.asar`}, "usable=1"},
		{"a folder holding a 0.1.x that no key names", "/S", `Games\Copied`, "", "", legacyInstall, "usable=0"},
		{"a folder holding a 0.1.x, with 0.1.x's key naming another", "/S", `Games\Copied`, "", `Games\Recorder 0.1`, legacyInstall, "usable=0"},
		{"a folder holding the user's own OBS", "/S", "Tools", "", "", []string{`obs\bin\64bit\obs64.exe`}, "usable=0"},
		{"a typed folder holding the user's own ffmpeg", "", "My Tools", "", "", []string{`ffmpeg\ffprobe.exe`}, "usable=0"},
		{"a folder holding a file", "/S", "Documents", "", "", []string{"notes.txt"}, "usable=0"},
		{"another program's install, uninstaller and all", "/S", "obs-studio", "", "", []string{"uninstall.exe", `bin\64bit\obs64.exe`}, "usable=0"},
	}
	result := filepath.Join(dir, "result.txt")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			deleteKey(t)
			if c.registered != "" {
				setInstallLocation(t, key, filepath.Join(dir, c.registered))
			}
			if c.legacy != "" {
				setInstallLocation(t, legacyKey, filepath.Join(dir, strings.TrimSuffix(c.legacy, `\`))+c.legacy[len(strings.TrimSuffix(c.legacy, `\`)):])
			}
			folder := filepath.Join(dir, c.folder)
			if err := os.RemoveAll(folder); err != nil {
				t.Fatal(err)
			}
			if c.files != nil {
				if err := os.MkdirAll(folder, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range c.files {
				path := filepath.Join(folder, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(result); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}

			// NSIS takes /D= only last and unquoted, even with spaces in it, which exec would quote,
			// so the command line is written out whole.
			// This probe leaves $INSTDIR where NSIS put it, so 0.1.x's folder is always named with /D=.
			// The installer moves there by itself (InstallWhereLegacyIs, in legacy_windows_test.go).
			line := `"` + probe + `" ` + c.flags
			if c.folder != defaultFolder && c.folder != c.registered {
				line += " /D=" + folder
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, probe)
			cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("run %s: %v\n%s", line, err, out)
			}
			got, err := os.ReadFile(result)
			if err != nil {
				t.Fatalf("the probe wrote no result: %v", err)
			}
			if string(got) != c.want {
				t.Fatalf("with %s the installer decided %q, want %q", line, got, c.want)
			}
		})
	}
}

// The probe tests the macro, so the installer has to check the folder with it, on the directory page
// and again before a silent install changes anything. And the folder an update lands in has to come
// from the value the macro accepts as this app's install folder.
func TestTheInstallerChecksTheFolderBeforeItClearsAnything(t *testing.T) {
	body, err := os.ReadFile("installer.nsi")
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(body), "\r\n", "\n")
	for _, want := range []string{
		`!include "install-dir.nsh"`,
		`InstallDir "${DEFAULT_INSTALL_DIR}"`,
		`InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"`,
		"!define MUI_PAGE_CUSTOMFUNCTION_LEAVE LeaveInstallDirPage\n!insertmacro MUI_PAGE_DIRECTORY",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("installer.nsi has no %q", want)
		}
	}
	block := func(from, to string) string {
		start := strings.Index(script, from)
		if start < 0 {
			t.Fatalf("installer.nsi has no %s", from)
		}
		end := strings.Index(script[start:], to)
		if end < 0 {
			t.Fatalf("installer.nsi's %s has no %s", from, to)
		}
		return script[start : start+end]
	}
	if leave := block("Function LeaveInstallDirPage", "FunctionEnd"); !strings.Contains(leave, "!insertmacro CheckInstallDir") {
		t.Error("the directory page's leave function doesn't check the folder")
	}
	install := block(`Section "Install"`, "SectionEnd")
	check := strings.Index(install, "!insertmacro CheckInstallDir")
	if check < 0 {
		t.Fatal(`Section "Install" doesn't check the folder`)
	}
	for _, later := range []string{"!insertmacro StopRunningApp", "!insertmacro TakeOverLegacyInstall", "!insertmacro RemoveCoexistingCfg", "SetOutPath", "RMDir"} {
		if i := strings.Index(install, later); i >= 0 && i < check {
			t.Errorf(`Section "Install" runs %s before it checks the folder`, later)
		}
	}
}

// The uninstaller removes the install folder only when it is empty, so that a file of the user's in it
// is never lost. A file the installer puts there and the uninstaller doesn't delete keeps the folder.
func TestTheUninstallerDeletesEveryFileTheInstallerPutsBesideTheApp(t *testing.T) {
	body, err := os.ReadFile("installer.nsi")
	if err != nil {
		t.Fatal(err)
	}
	install, uninstall, found := strings.Cut(string(body), `Section "Uninstall"`)
	if !found {
		t.Fatal(`installer.nsi has no Section "Uninstall"`)
	}
	_, install, found = strings.Cut(install, `Section "Install"`)
	if !found {
		t.Fatal(`installer.nsi has no Section "Install"`)
	}

	var beside []string
	folder := ""
	for line := range strings.Lines(install) {
		line = strings.TrimSpace(line)
		if to, ok := strings.CutPrefix(line, "SetOutPath "); ok {
			folder = strings.Trim(to, `"`)
		}
		if source, ok := strings.CutPrefix(line, "File "); ok && folder == "$INSTDIR" {
			source = strings.Trim(source, `"`)
			beside = append(beside, source[strings.LastIndex(source, `\`)+1:])
		}
	}
	for _, want := range []string{"${PRODUCT_EXE}", "LICENSE", "THIRD-PARTY-NOTICES.txt"} {
		if !slices.Contains(beside, want) {
			t.Errorf("the installer doesn't put %s beside the app", want)
		}
	}
	for _, name := range beside {
		if !strings.Contains(uninstall, `Delete "$INSTDIR\`+name+`"`) {
			t.Errorf("the uninstaller leaves %s, and with it the folder", name)
		}
	}
}

// The probe tests the macros, so the installer has to find and end the app through them.
func TestTheInstallerFindsTheAppThroughTheProbedMacros(t *testing.T) {
	body, err := os.ReadFile("installer.nsi")
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	for _, want := range []string{`!include "running-app.nsh"`, "!insertmacro FindRunningApp", "!insertmacro EndRunningApp"} {
		if !strings.Contains(script, want) {
			t.Errorf("installer.nsi has no %s", want)
		}
	}
	for _, own := range []string{`\tasklist.exe`, `\taskkill.exe`} {
		if strings.Contains(strings.ToLower(script), own) {
			t.Errorf("installer.nsi runs %s itself, which the probe doesn't cover; do it in running-app.nsh", own[1:])
		}
	}
}

// standInEnv makes this test binary, copied under the name the running-app probe looks for, wait to be
// found and ended instead of running the tests.
const standInEnv = "DOTAREC_PROBE_STAND_IN"

// The installer finds the app, and ends it, by its image name and this account's name, with tasklist
// and taskkill run straight rather than through a cmd. The probe is built from the installer's macros
// with the app's name pointed at a stand-in, a copy of this test binary, so this runs the real tasklist
// and taskkill against a real process.
func TestTheInstallerFindsAndEndsTheAppThisUserRuns(t *testing.T) {
	makensis := findMakensis(t)
	// 0.1.x's exe has spaces in its name, and the same macros find and end it.
	for _, standInName := range []string{"dotarec-probe-stand-in.exe", "dotarec probe stand in.exe"} {
		t.Run(standInName, func(t *testing.T) { findAndEndStandIn(t, makensis, standInName) })
	}
}

func findAndEndStandIn(t *testing.T, makensis, standInName string) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.exe")
	script := filepath.Join("testdata", "running-app-probe.nsi")
	if out, err := exec.Command(makensis, "-V2", "-DOUT="+probe, "-DPRODUCT_EXE="+standInName, script).CombinedOutput(); err != nil {
		t.Fatalf("compile the probe: %v\n%s", err, out)
	}
	result := filepath.Join(dir, "result.txt")
	runProbe := func() string {
		t.Helper()
		if err := os.Remove(result); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, probe).CombinedOutput(); err != nil {
			t.Fatalf("run the probe: %v\n%s", err, out)
		}
		got, err := os.ReadFile(result)
		if err != nil {
			t.Fatalf("the probe wrote no result: %v", err)
		}
		return string(got)
	}

	if got := runProbe(); got != "not found" {
		t.Fatalf("with no stand-in running the installer decided %q, want %q", got, "not found")
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	standIn := filepath.Join(dir, standInName)
	if err := os.WriteFile(standIn, body, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(standIn, "-test.run=^TestRunningAppStandIn$")
	cmd.Env = append(os.Environ(), standInEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})

	if got, want := runProbe(), "found, taskkill exited 0"; got != want {
		t.Fatalf("with the stand-in running the installer decided %q, want %q", got, want)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the stand-in still runs after taskkill /F")
	}
}

// TestRunningAppStandIn is the stand-in the running-app probe looks for, when standInEnv is set.
func TestRunningAppStandIn(t *testing.T) {
	if os.Getenv(standInEnv) == "" {
		return
	}
	time.Sleep(time.Minute)
}
