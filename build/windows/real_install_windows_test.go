package windows_test

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Two tests that use the machine as it really is, where every other test in this folder runs the
// installer's macros in a probe against folders and registry keys of its own.
//
// The first runs the installer itself. It takes over whatever 0.1.x is installed for the user who
// runs it, ends their running app, removes the cfg of the build that ran beside 0.1.x and writes
// their registry, so it runs only on a build runner, which has none of those, and refuses on a
// machine that has. The second needs administrator rights and uses names of its own.

// installerNames reads the names installer.nsi gives things, each with the defines in it filled in.
func installerNames(t *testing.T) map[string]string {
	t.Helper()
	body, err := os.ReadFile("installer.nsi")
	if err != nil {
		t.Fatal(err)
	}
	defines := definesIn(string(body))
	names := map[string]string{}
	for name, value := range defines {
		names[name] = withDefines(value, defines)
	}
	return names
}

// The test that runs the installer takes its names from the script, so the script has to give them.
func TestTheNamesTheInstallerUsesCanBeReadFromItsScript(t *testing.T) {
	names := installerNames(t)

	for name, want := range map[string]string{
		"PRODUCT_NAME":        "Dota 2 Recorder",
		"PRODUCT_EXE":         appStandInName,
		"UNINSTALL_KEY":       `Software\Microsoft\Windows\CurrentVersion\Uninstall\b759289b-bdaf-56dc-b0f9-867b779d4d9d`,
		"LEGACY_INSTALL_KEY":  `Software\b759289b-bdaf-56dc-b0f9-867b779d4d9d`,
		"LEGACY_EXE":          "Dota 2 Recorder.exe",
		"LEGACY_UNINSTALLER":  "Uninstall Dota 2 Recorder.exe",
		"LEGACY_SHORTCUT":     "Dota 2 Recorder",
		"RUN_KEY":             `Software\Microsoft\Windows\CurrentVersion\Run`,
		"RUN_APPROVED_KEY":    `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`,
		"RUN_VALUE":           "Dota 2 Recorder",
		"LEGACY_RUN_VALUE":    "dev.dotarec.recorder",
		"NOTIFY_SETTINGS_KEY": `Software\Microsoft\Windows\CurrentVersion\Notifications\Settings`,
		"APP_ID":              "Dota 2 Recorder",
		"LEGACY_APP_ID":       "dev.dotarec.recorder",
		"TOAST_KEY":           `Software\Classes\AppUserModelId\Dota 2 Recorder`,
		"DEFAULT_INSTALL_DIR": `$LOCALAPPDATA\Programs\Dota 2 Recorder`,
	} {
		if names[name] != want {
			t.Errorf("installer.nsi's %s reads as %q, want %q", name, names[name], want)
		}
	}
}

// userKey is one key under HKCU, for a test that works on the real ones.
type userKey string

func (k userKey) there() bool {
	opened, err := registry.OpenKey(registry.CURRENT_USER, string(k), registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	opened.Close()
	return true
}

func (k userKey) set(t *testing.T, write func(registry.Key) error) {
	t.Helper()
	opened, _, err := registry.CreateKey(registry.CURRENT_USER, string(k), registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if err := write(opened); err != nil {
		t.Fatal(err)
	}
}

// text reads a string value, blank when the key or the value isn't there.
func (k userKey) text(name string) string {
	opened, err := registry.OpenKey(registry.CURRENT_USER, string(k), registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer opened.Close()
	value, _, _ := opened.GetStringValue(name)
	return value
}

// has reports whether the key holds a value by that name.
func (k userKey) has(name string) bool {
	opened, err := registry.OpenKey(registry.CURRENT_USER, string(k), registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer opened.Close()
	_, _, err = opened.GetValue(name, nil)
	return err == nil
}

func (k userKey) dropValue(name string) {
	if opened, err := registry.OpenKey(registry.CURRENT_USER, string(k), registry.SET_VALUE); err == nil {
		_ = opened.DeleteValue(name)
		opened.Close()
	}
}

func (k userKey) drop() { _ = registry.DeleteKey(registry.CURRENT_USER, string(k)) }

func putFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func eventually(limit time.Duration, done func() bool) bool {
	deadline := time.Now().Add(limit)
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
	return true
}

// The hand-over from end to end, with the installer itself: a 0.1.x installed for the user, its
// updater's command line, and then this app's own uninstaller. Every other test checks the Install
// and Uninstall sections by reading them; this one runs them.
func TestTheInstallerTakesOverInstallsAndIsRemovedAgain(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("runs the real installer, which takes over the 0.1.x of whoever runs it, ends their app and writes their registry: only on a build runner")
	}
	names := installerNames(t)
	installDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Dota 2 Recorder")
	dataDir := filepath.Join(os.Getenv("APPDATA"), "dota-recorder")
	obsDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "dota-recorder")
	uninstallKey, legacyKey := userKey(names["UNINSTALL_KEY"]), userKey(names["LEGACY_INSTALL_KEY"])
	runKey, approvedKey := userKey(names["RUN_KEY"]), userKey(names["RUN_APPROVED_KEY"])
	legacyNotify := userKey(names["NOTIFY_SETTINGS_KEY"] + `\` + names["LEGACY_APP_ID"])
	ownNotify := userKey(names["NOTIFY_SETTINGS_KEY"] + `\` + names["APP_ID"])
	toastKey := userKey(names["TOAST_KEY"])
	const activator = "{5f2c1d0e-9a47-4c56-8a51-0d6a3f1b7e42}"
	activatorKey := userKey(`Software\Classes\CLSID\` + activator)
	// The app's registration names the exe to start in a key of its own under the activator's.
	activatorServer := userKey(string(activatorKey) + `\LocalServer32`)

	// A runner has none of this. A machine that has is somebody's, and is left alone.
	for what, there := range map[string]bool{
		"an installed app":      uninstallKey.there() || legacyKey.there() || exists(installDir),
		"a library":             exists(filepath.Join(dataDir, "dota-recorder.sqlite")) || exists(filepath.Join(dataDir, "settings.json")),
		"a sign-in entry":       runKey.has(names["LEGACY_RUN_VALUE"]) || runKey.has(names["RUN_VALUE"]),
		"notification settings": legacyNotify.there() || ownNotify.there(),
	} {
		if there {
			t.Fatalf("this machine has %s of Dota 2 Recorder's, and this test would take it over: it runs only where there is none", what)
		}
	}
	desktop, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_CREATE)
	if err != nil {
		t.Fatal(err)
	}
	startMenu, err := windows.KnownFolderPath(windows.FOLDERID_Programs, windows.KF_FLAG_CREATE)
	if err != nil {
		t.Fatal(err)
	}
	desktopLink := filepath.Join(desktop, names["LEGACY_SHORTCUT"]+".lnk")
	startLink := filepath.Join(startMenu, names["LEGACY_SHORTCUT"]+".lnk")
	t.Cleanup(func() {
		for _, key := range []userKey{uninstallKey, legacyKey, legacyNotify, ownNotify, toastKey, activatorServer, activatorKey} {
			key.drop()
		}
		for _, name := range []string{names["LEGACY_RUN_VALUE"], names["RUN_VALUE"]} {
			runKey.dropValue(name)
			approvedKey.dropValue(name)
		}
		// Only what this test put there, and the two data folders only once they are empty.
		for _, path := range []string{installDir, desktopLink, startLink,
			filepath.Join(dataDir, "dota-recorder.sqlite"), filepath.Join(dataDir, "settings.json"),
			filepath.Join(dataDir, "webview2"), filepath.Join(dataDir, "updates"), filepath.Join(obsDir, "obs")} {
			_ = removeAllOnceFree(path)
		}
		_ = os.Remove(dataDir)
		_ = os.Remove(obsDir)
	})

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	standIn, err := windowed(body)
	if err != nil {
		t.Fatal(err)
	}
	// The app the installer carries is this test binary, which notes each start and quits.
	installer, _ := compileInstaller(t, standIn)

	// A 0.1.x as its installer leaves one, in its default folder, with a library beside it.
	putFile(t, filepath.Join(installDir, names["LEGACY_EXE"]), []byte("x"))
	putFile(t, filepath.Join(installDir, "resources", "app.asar"), []byte("x"))
	putFile(t, filepath.Join(installDir, names["LEGACY_UNINSTALLER"]), standIn)
	legacyKey.set(t, func(key registry.Key) error {
		return errors.Join(key.SetStringValue("InstallLocation", installDir),
			key.SetStringValue("KeepShortcuts", "true"), key.SetStringValue("ShortcutName", names["LEGACY_SHORTCUT"]))
	})
	putFile(t, desktopLink, []byte("x"))
	putFile(t, startLink, []byte("x"))
	off := []byte{0x03, 0, 0, 0, 0xc6, 0x6d, 0x16, 0x30, 0xc5, 0x6f, 0xdd, 0x01}
	runKey.set(t, func(key registry.Key) error {
		return key.SetStringValue(names["LEGACY_RUN_VALUE"], `"`+filepath.Join(installDir, names["LEGACY_EXE"])+`" --hidden`)
	})
	approvedKey.set(t, func(key registry.Key) error { return key.SetBinaryValue(names["LEGACY_RUN_VALUE"], off) })
	legacyNotify.set(t, func(key registry.Key) error { return key.SetDWordValue("Enabled", 0) })
	library := map[string]string{"dota-recorder.sqlite": "the library", "settings.json": `{"retentionCapGb": 400}`}
	for name, content := range library {
		putFile(t, filepath.Join(dataDir, name), []byte(content))
	}

	work := t.TempDir()
	uninstallerLog, appLog := filepath.Join(work, "uninstaller.log"), filepath.Join(work, "app.log")
	run := func(program, arguments string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, program)
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + program + `" ` + arguments}
		cmd.Env = append(os.Environ(),
			legacyUninstallerLogEnv+"="+uninstallerLog,
			legacyUninstallerRootEnv+"="+filepath.Dir(installDir),
			legacyUninstallerFailsEnv+"=0",
			legacyUninstallerKeyEnv+"="+string(legacyKey),
			legacyUninstallerRealKeyEnv+"="+string(legacyKey),
			legacyUninstallerLinksEnv+"="+desktopLink+";"+startLink,
			appStandInLogEnv+"="+appLog,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return errors.New(err.Error() + ": " + string(out))
		}
		return nil
	}

	// What the updater inside 0.1.x passes.
	if err := run(installer, "--updated /S --force-run"); err != nil {
		t.Fatalf("the installer: %v", err)
	}

	runs, _ := os.ReadFile(uninstallerLog)
	if got, want := strings.TrimSpace(string(runs)), "/S /KEEP_APP_DATA /currentuser --updated _?="+installDir; got != want {
		t.Errorf("0.1.x's uninstaller ran as %q, want %q", got, want)
	}
	if exists(filepath.Join(installDir, names["LEGACY_EXE"])) || exists(filepath.Join(installDir, "resources")) {
		t.Error("files of 0.1.x are still in the folder")
	}
	for _, file := range []string{appStandInName, "uninstall.exe", `obs\bin\64bit\obs64.exe`, `ffmpeg\ffmpeg.exe`, `ffmpeg\LICENSE`, "LICENSE", "THIRD-PARTY-NOTICES.txt"} {
		if !exists(filepath.Join(installDir, file)) {
			t.Errorf("%s is not in %s", file, installDir)
		}
	}
	if got := uninstallKey.text("DisplayName"); got != names["PRODUCT_NAME"] {
		t.Errorf("Installed apps lists it as %q, want %q", got, names["PRODUCT_NAME"])
	}
	if got := uninstallKey.text("DisplayVersion"); got != "0.0.1" {
		t.Errorf("its version there is %q, want 0.0.1", got)
	}
	if got := uninstallKey.text("InstallLocation"); !strings.EqualFold(got, installDir) {
		t.Errorf("its folder there is %q, want %q", got, installDir)
	}
	if legacyKey.there() {
		t.Error("0.1.x's own key is still there")
	}
	// Both shortcuts are back, as real ones this time: 0.1.x had one on the Desktop.
	for _, link := range []string{desktopLink, startLink} {
		if info, err := os.Stat(link); err != nil || info.Size() < 100 {
			t.Errorf("%s is not a shortcut to the app: %v", link, err)
		}
	}
	if runKey.has(names["LEGACY_RUN_VALUE"]) {
		t.Error("0.1.x's sign-in entry is still there")
	}
	approved, err := registry.OpenKey(registry.CURRENT_USER, string(approvedKey), registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	carried, _, err := approved.GetBinaryValue(names["RUN_VALUE"])
	approved.Close()
	if err != nil || !slices.Equal(carried, off) {
		t.Errorf("Task Manager's switch for this app's entry is %s (%v), want 0.1.x's, off: %s", hex.EncodeToString(carried), err, hex.EncodeToString(off))
	}
	ownSettings, err := registry.OpenKey(registry.CURRENT_USER, string(ownNotify), registry.QUERY_VALUE)
	if err != nil {
		t.Errorf("no notification settings were moved to this app: %v", err)
	} else {
		if enabled, _, err := ownSettings.GetIntegerValue("Enabled"); err != nil || enabled != 0 {
			t.Errorf("this app's notifications are Enabled=%d (%v), want 0.1.x's 0", enabled, err)
		}
		ownSettings.Close()
	}
	if legacyNotify.there() {
		t.Error("0.1.x's notification settings are still there")
	}
	// --force-run: the app is started again once the files are in place.
	if !eventually(20*time.Second, func() bool { return exists(appLog) }) {
		t.Error("the app was not started after the install")
	}
	for name, content := range library {
		if got, _ := os.ReadFile(filepath.Join(dataDir, name)); string(got) != content {
			t.Errorf("the install changed %s to %q", name, got)
		}
	}

	// What the app leaves behind once it has run, and then its uninstaller, the way an installer
	// that replaces the app runs it.
	putFile(t, filepath.Join(dataDir, "webview2", "Default", "Cookies"), []byte("x"))
	putFile(t, filepath.Join(dataDir, "updates", "Dota-2-Recorder-Setup-0.0.2.exe"), []byte("x"))
	putFile(t, filepath.Join(obsDir, "obs", "bin", "64bit", "obs64.exe"), []byte("x"))
	runKey.set(t, func(key registry.Key) error {
		return key.SetStringValue(names["RUN_VALUE"], `"`+filepath.Join(installDir, appStandInName)+`" --hidden`)
	})
	toastKey.set(t, func(key registry.Key) error { return key.SetStringValue("CustomActivator", activator) })
	activatorKey.set(t, func(key registry.Key) error { return key.SetStringValue("", "the app's toast activator") })
	activatorServer.set(t, func(key registry.Key) error {
		return key.SetStringValue("", `"`+filepath.Join(installDir, appStandInName)+`"`)
	})

	// An NSIS uninstaller copies itself out of its folder and returns at once, so the end of its
	// work is waited for: the key in Installed apps goes last.
	if err := run(filepath.Join(installDir, "uninstall.exe"), "/S --updated"); err != nil {
		t.Fatalf("the uninstaller: %v", err)
	}
	if !eventually(time.Minute, func() bool { return !uninstallKey.there() && !exists(installDir) }) {
		t.Errorf("after a minute the app is still installed: its key is there: %v, its folder: %v", uninstallKey.there(), exists(installDir))
	}
	for _, link := range []string{desktopLink, startLink} {
		if exists(link) {
			t.Errorf("%s is left, pointing at an exe that is gone", link)
		}
	}
	if runKey.has(names["RUN_VALUE"]) {
		t.Error("the sign-in entry is left, starting an exe that is gone")
	}
	if approvedKey.has(names["RUN_VALUE"]) {
		t.Error("Task Manager's switch for the sign-in entry is left, off, for a later install to find")
	}
	if toastKey.there() || activatorKey.there() {
		t.Errorf("the toast registration is left: its key %v, its activator %v", toastKey.there(), activatorKey.there())
	}
	for _, gone := range []string{filepath.Join(dataDir, "webview2"), filepath.Join(dataDir, "updates"), obsDir} {
		if exists(gone) {
			t.Errorf("%s is left, and the app can make it again", gone)
		}
	}
	// An uninstall never costs anyone their library.
	for name, content := range library {
		if got, _ := os.ReadFile(filepath.Join(dataDir, name)); string(got) != content {
			t.Errorf("after the uninstall %s holds %q, want it untouched", name, got)
		}
	}
}

// machineKey is one key under HKLM in the registry's 64-bit view, where electron-builder writes the
// keys of an install made for everyone.
type machineKey string

const view64 = registry.WOW64_64KEY

func (k machineKey) there() bool {
	opened, err := registry.OpenKey(registry.LOCAL_MACHINE, string(k), registry.QUERY_VALUE|view64)
	if err != nil {
		return false
	}
	opened.Close()
	return true
}

func (k machineKey) set(t *testing.T, name, value string) {
	t.Helper()
	opened, _, err := registry.CreateKey(registry.LOCAL_MACHINE, string(k), registry.SET_VALUE|view64)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if err := opened.SetStringValue(name, value); err != nil {
		t.Fatal(err)
	}
}

func (k machineKey) drop() {
	if parent, err := registry.OpenKey(registry.LOCAL_MACHINE, filepath.Dir(string(k)), registry.ALL_ACCESS|view64); err == nil {
		_ = registry.DeleteKey(parent, filepath.Base(string(k)))
		parent.Close()
	}
}

// The removal of an install made for everyone, where Windows keeps one: under Program Files, with
// its keys under HKLM in the 64-bit view and its shortcuts where every account sees them, removed by
// a cmd started with the verb that asks for administrator rights. The probes stand in for all four
// (a temp folder, HKCU, two more temp folders and "open"), because a test can't write those places
// and the verb is a prompt on the screen of whoever runs it. A process that already has the rights
// can write them and is not asked, so there the real ones are used, under a name of the test's own.
func TestAnInstallForEveryoneIsRemovedFromWhereWindowsKeepsOne(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		// Skipped there too, nothing would ever run this.
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("this build runner's tests run without administrator rights, so the removal of an install made for everyone is tested nowhere")
		}
		t.Skip("needs administrator rights, to make an install under Program Files and HKLM and to have its removal's request for them granted unasked; a build runner has them")
	}
	name := "dotarec-probe-" + strconv.Itoa(os.Getpid())
	p := newLegacyProbe(t, "REAL_MACHINE_NAME="+name)
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")
	folder := filepath.Join(os.Getenv("ProgramW6432"), name)
	desktopLink := filepath.Join(os.Getenv("PUBLIC"), "Desktop", name+".lnk")
	startLink := filepath.Join(os.Getenv("ProgramData"), `Microsoft\Windows\Start Menu\Programs`, name+".lnk")
	installKey, uninstallKey := machineKey(p.machineKey), machineKey(p.machineUninstallKey)
	t.Cleanup(func() {
		for _, path := range []string{folder, folder + ".removing", desktopLink, startLink} {
			_ = removeAllOnceFree(path)
		}
		installKey.drop()
		uninstallKey.drop()
		machineKey(filepath.Dir(p.machineKey)).drop()
	})
	if os.Getenv("ProgramW6432") == "" || exists(folder) {
		t.Fatalf("no Program Files folder to work in, or %s is there already", folder)
	}
	p.reset()
	p.files(folder, true)
	installKey.set(t, "InstallLocation", folder)
	installKey.set(t, "ShortcutName", name)
	uninstallKey.set(t, "DisplayName", name)
	p.write(desktopLink)
	p.write(startLink)

	decided := p.run("--updated /S --force-run", 0)

	if decided["dir"] != defaultFolder || decided["code"] != "0" || decided["left"] != "0" || decided["desktop"] != "1" {
		t.Errorf("decided %v, want the install in %s, the one for everyone removed and its Desktop shortcut noted", decided, defaultFolder)
	}
	if runs := p.uninstallerRuns(); runs != nil {
		t.Errorf("0.1.x's uninstaller was run with administrator rights: %q", runs)
	}
	if exists(folder) || exists(folder+".removing") {
		t.Errorf("%s is still there", folder)
	}
	if installKey.there() || uninstallKey.there() {
		t.Errorf("its keys under HKLM are still there: %v and %v", installKey.there(), uninstallKey.there())
	}
	for _, link := range []string{desktopLink, startLink} {
		if exists(link) {
			t.Errorf("%s is still there", link)
		}
	}
}
