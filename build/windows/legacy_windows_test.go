package windows_test

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/binary"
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

// The takeover of an installed 0.1.x is tested against an install that is made up from end to end:
// a folder in the test's temp folder, registry keys of the test's own, a Desktop and a Start menu
// that are two more temp folders, and an uninstaller that is this test binary under another name.
// The real installer's macros do the work (legacy-install.nsh), compiled into a probe.
//
// Nothing here may reach a real install, on a developer's machine least of all, where 0.1.x is
// installed and its uninstaller would run. So every key the probe is given starts with probeKeyRoot,
// which the test checks before it compiles anything, and the scripts won't compile without them.
const probeKeyRoot = `Software\dotarec-legacy-probe-`

const (
	// legacyUninstallerLogEnv turns this test binary into the stand-in for 0.1.x's uninstaller: it
	// names the file each run appends its command line to.
	legacyUninstallerLogEnv = "DOTAREC_LEGACY_UNINSTALLER_LOG"
	// legacyUninstallerRootEnv is the test's temp folder. The stand-in removes nothing outside it.
	legacyUninstallerRootEnv = "DOTAREC_LEGACY_UNINSTALLER_ROOT"
	// legacyUninstallerFailsEnv is how many runs exit with 2, a file in use, before one succeeds.
	legacyUninstallerFailsEnv = "DOTAREC_LEGACY_UNINSTALLER_FAILS"
	// legacyUninstallerKeyEnv is the HKCU key a successful run deletes, as the real one deletes its own.
	legacyUninstallerKeyEnv = "DOTAREC_LEGACY_UNINSTALLER_KEY"
	// legacyUninstallerLinksEnv lists the shortcuts a successful run deletes, with ; between them.
	legacyUninstallerLinksEnv = "DOTAREC_LEGACY_UNINSTALLER_LINKS"
	// legacyUninstallerMachineKeyEnv and legacyUninstallerMachineLinksEnv are the same two for a run
	// with /allusers, the uninstaller of an install made for everyone.
	legacyUninstallerMachineKeyEnv   = "DOTAREC_LEGACY_UNINSTALLER_MACHINE_KEY"
	legacyUninstallerMachineLinksEnv = "DOTAREC_LEGACY_UNINSTALLER_MACHINE_LINKS"
	// legacyAppExitsAfterEnv makes the stand-in for the 0.1.x app quit by itself after that long.
	legacyAppExitsAfterEnv = "DOTAREC_LEGACY_APP_EXITS_AFTER"
	// legacyUninstallerRealKeyEnv lets a successful run delete a key that is not one of the test's
	// own: the one it names, when legacyUninstallerKeyEnv names the same. Only the test that runs the
	// real installer on a build runner sets it.
	legacyUninstallerRealKeyEnv = "DOTAREC_LEGACY_UNINSTALLER_REAL_KEY"
	// appStandInLogEnv turns this test binary, under the app's own file name, into the stand-in for
	// the app the real installer installs and starts: it names the file each start is noted in.
	appStandInLogEnv = "DOTAREC_APP_STAND_IN_LOG"
	// appStandInName is that file name, PRODUCT_EXE in installer.nsi.
	appStandInName = "dotarec.exe"
)

// TestMain lets this binary stand in for 0.1.x's uninstaller. The probe starts it with the arguments
// the installer gives the real one, which the test flags would choke on, so that case never reaches
// the tests.
func TestMain(m *testing.M) {
	// Asked before the uninstaller's: the app the installer starts has the same environment.
	if log := os.Getenv(appStandInLogEnv); log != "" {
		if self, err := os.Executable(); err == nil && strings.EqualFold(filepath.Base(self), appStandInName) {
			os.Exit(standInForTheApp(log))
		}
	}
	if log := os.Getenv(legacyUninstallerLogEnv); log != "" {
		os.Exit(standInForTheLegacyUninstaller(log))
	}
	os.Exit(m.Run())
}

// standInForTheApp notes that the app was started, and with what, and quits.
func standInForTheApp(log string) int {
	line := windows.UTF16PtrToString(windows.GetCommandLine())
	previous, _ := os.ReadFile(log)
	if err := os.WriteFile(log, append(previous, []byte("started: "+line+"\n")...), 0o644); err != nil {
		return 90
	}
	return 0
}

// standInForTheLegacyUninstaller does what electron-builder's uninstaller does with `--updated /S
// _?=<folder>`, as far as the installer can tell: it removes the folder, its shortcuts and its key
// and exits with 0, or leaves everything and exits with 2 when a file is in use.
//
// Started without _?=, it does what every NSIS uninstaller does: it copies itself out of its folder,
// starts the copy with _?= naming that folder, and returns at once, long before the copy is done.
func standInForTheLegacyUninstaller(log string) int {
	// The real uninstaller is a windowed program. A stand-in that was given a console is a window on
	// the screen of whoever runs the tests, so it says so and the test that started the probe fails.
	if hasConsoleWindow() {
		_ = os.WriteFile(log+consoleSuffix, nil, 0o644)
	}
	line := windows.UTF16PtrToString(windows.GetCommandLine())
	// Past the quoted path of this exe.
	if strings.HasPrefix(line, `"`) {
		if end := strings.Index(line[1:], `"`); end >= 0 {
			line = strings.TrimSpace(line[end+2:])
		}
	}
	previous, _ := os.ReadFile(log)
	if err := os.WriteFile(log, append(previous, []byte(line+"\n")...), 0o644); err != nil {
		return 90
	}
	fails, _ := strconv.Atoi(os.Getenv(legacyUninstallerFailsEnv))
	if strings.Count(string(previous), "\n") < fails {
		return 2
	}
	root := os.Getenv(legacyUninstallerRootEnv)
	_, folder, found := strings.Cut(line, "_?=")
	if !found {
		self, err := os.Executable()
		if err != nil || root == "" {
			return 94
		}
		body, err := os.ReadFile(self)
		if err != nil {
			return 95
		}
		// NSIS names its copy Un_A.exe, in a folder of its own under the temp folder.
		copied := filepath.Join(root, "nsu.tmp", "Un_A.exe")
		if err := os.MkdirAll(filepath.Dir(copied), 0o755); err != nil {
			return 96
		}
		if err := os.WriteFile(copied, body, 0o755); err != nil {
			return 96
		}
		cmd := exec.Command(copied)
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + copied + `" ` + line + " _?=" + filepath.Dir(self)}
		if err := cmd.Start(); err != nil {
			return 97
		}
		return 0
	}
	if folder == "" {
		return 91
	}
	// Only ever a folder of the test's own, whatever the command line says.
	if root == "" || !strings.HasPrefix(strings.ToLower(filepath.Clean(folder)), strings.ToLower(filepath.Clean(root))+`\`) {
		return 93
	}
	// The real one takes a moment over a few hundred MB, and the installer has to wait for it.
	if strings.Contains(line, "/allusers") {
		time.Sleep(700 * time.Millisecond)
	}
	// The copy of one that was started in place has to wait for that one to be gone, as NSIS's
	// copy does: its exe is in the folder and can't be deleted while it runs.
	if err := removeAllOnceFree(folder); err != nil {
		return 92
	}
	keyEnv, linksEnv := legacyUninstallerKeyEnv, legacyUninstallerLinksEnv
	if strings.Contains(line, "/allusers") {
		keyEnv, linksEnv = legacyUninstallerMachineKeyEnv, legacyUninstallerMachineLinksEnv
	}
	for _, link := range strings.Split(os.Getenv(linksEnv), ";") {
		if link != "" {
			_ = os.Remove(link)
		}
	}
	// The key goes last, as in the real one: the installer takes that for "done".
	if key := os.Getenv(keyEnv); strings.HasPrefix(key, probeKeyRoot) || (key != "" && key == os.Getenv(legacyUninstallerRealKeyEnv)) {
		_ = registry.DeleteKey(registry.CURRENT_USER, key)
	}
	return 0
}

// removeAllOnceFree is os.RemoveAll for a folder holding the exe of a stand-in that is on its way
// out. Windows won't delete an exe until its process is gone, and a test binary built with the race
// detector takes a second over exiting, so a stand-in that has done its work is still there for
// that long. Gives up after five seconds.
func removeAllOnceFree(path string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := os.RemoveAll(path)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestLegacyAppStandIn is the stand-in for a running 0.1.x, when standInEnv is set: it quits by
// itself after legacyAppExitsAfterEnv, or waits to be ended.
func TestLegacyAppStandIn(t *testing.T) {
	if os.Getenv(standInEnv) == "" {
		return
	}
	if after, err := time.ParseDuration(os.Getenv(legacyAppExitsAfterEnv)); err == nil {
		time.Sleep(after)
		os.Exit(0)
	}
	time.Sleep(time.Minute)
}

// legacyProbe is a made-up machine for the takeover probe.
type legacyProbe struct {
	t          *testing.T
	dir        string // holds the probe, its result, the default install folder, the Desktop and the Start menu
	probe      string
	installKey string
	machineKey string // stands in for the key under HKLM of an install made for everyone
	// machineUninstallKey stands in for that install's uninstall key under HKLM.
	machineUninstallKey string
	runKey              string
	approved            string
	// notifyKey stands in for the key Windows keeps each app's notification settings under.
	notifyKey string
	appName   string // the image name the probe takes for 0.1.x's
	log       string // the stand-in uninstaller's log
}

// newLegacyProbe compiles the probe. defines are passed to makensis after the probe's own, each as
// NAME=value, for a test that needs the probe to stand somewhere a test can't put it.
func newLegacyProbe(t *testing.T, defines ...string) *legacyProbe {
	t.Helper()
	makensis := findMakensis(t)
	// A folder with a short name, where t.TempDir's carries the test's. The cmd line that removes an
	// install made for everyone names folders in here, and NSIS cuts a string off at 1024 characters.
	dir, err := os.MkdirTemp("", "lp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeAllOnceFree(dir); err != nil {
			t.Errorf("remove %s: %v", dir, err)
		}
	})
	root := probeKeyRoot + strconv.Itoa(os.Getpid())
	p := &legacyProbe{
		t:                   t,
		dir:                 dir,
		probe:               filepath.Join(dir, "probe.exe"),
		installKey:          root + `\install`,
		machineKey:          root + `\machine`,
		machineUninstallKey: root + `\machine-uninstall`,
		runKey:              root + `\run`,
		approved:            root + `\approved`,
		notifyKey:           root + `\notifications`,
		appName:             "dotarec legacy stand in.exe",
		log:                 filepath.Join(dir, "uninstaller.log"),
	}
	for _, key := range []string{p.installKey, p.machineKey, p.machineUninstallKey, p.runKey, p.approved, p.notifyKey} {
		if !strings.HasPrefix(key, probeKeyRoot) {
			t.Fatalf("%s is not one of the test's own keys", key)
		}
	}
	script := filepath.Join("testdata", "legacy-install-probe.nsi")
	args := []string{"-V2", "-DOUT=" + p.probe,
		"-DLEGACY_INSTALL_KEY=" + p.installKey, "-DRUN_KEY=" + p.runKey, "-DRUN_APPROVED_KEY=" + p.approved,
		"-DNOTIFY_SETTINGS_KEY=" + p.notifyKey,
		"-DLEGACY_EXE=" + p.appName,
		"-DLEGACY_MACHINE_INSTALL_KEY=" + p.machineKey, "-DLEGACY_MACHINE_UNINSTALL_KEY=" + p.machineUninstallKey,
		// Six seconds to quit by itself and one more to close when asked, where the installer waits
		// ten and fifteen. Six, because a slow machine can take seconds to start the stand-in that
		// is meant to be seen quitting.
		"-DLEGACY_QUIT_WAIT=12", "-DLEGACY_CLOSE_WAIT=2"}
	for _, define := range defines {
		args = append(args, "-D"+define)
	}
	out, err := exec.Command(makensis, append(args, script)...).CombinedOutput()
	if err != nil {
		t.Fatalf("compile the probe: %v\n%s", err, out)
	}
	t.Cleanup(p.deleteKeys)
	return p
}

func (p *legacyProbe) deleteKeys() {
	for _, key := range []string{p.installKey, p.machineKey, p.machineUninstallKey, p.runKey, p.approved,
		p.notifyKey + `\` + legacyAppID, p.notifyKey + `\` + appID, p.notifyKey, strings.TrimSuffix(p.installKey, `\install`)} {
		if err := registry.DeleteKey(registry.CURRENT_USER, key); err != nil && !errors.Is(err, registry.ErrNotExist) {
			p.t.Errorf(`delete HKCU\%s: %v`, key, err)
		}
	}
}

func (p *legacyProbe) setValue(key, name, value string) {
	p.t.Helper()
	opened, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		p.t.Fatal(err)
	}
	defer opened.Close()
	if err := opened.SetStringValue(name, value); err != nil {
		p.t.Fatal(err)
	}
}

func (p *legacyProbe) valueNames(key string) []string {
	p.t.Helper()
	opened, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		p.t.Fatal(err)
	}
	defer opened.Close()
	names, err := opened.ReadValueNames(-1)
	if err != nil {
		p.t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// setBinary writes a binary value, as Windows keeps Task Manager's switch for a sign-in entry.
func (p *legacyProbe) setBinary(key, name string, value []byte) {
	p.t.Helper()
	opened, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		p.t.Fatal(err)
	}
	defer opened.Close()
	if err := opened.SetBinaryValue(name, value); err != nil {
		p.t.Fatal(err)
	}
}

// setNumber writes a DWORD, or a QWORD when wide is set.
func (p *legacyProbe) setNumber(key, name string, value uint64, wide bool) {
	p.t.Helper()
	opened, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		p.t.Fatal(err)
	}
	defer opened.Close()
	if wide {
		err = opened.SetQWordValue(name, value)
	} else {
		err = opened.SetDWordValue(name, uint32(value))
	}
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *legacyProbe) deleteValue(key, name string) {
	p.t.Helper()
	opened, err := registry.OpenKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		p.t.Fatal(err)
	}
	defer opened.Close()
	if err := opened.DeleteValue(name); err != nil {
		p.t.Fatal(err)
	}
}

// value reads a value as "<type>:<content>": a string as it is, a number in decimal, anything else
// in hex. Blank when the key or the value isn't there.
func (p *legacyProbe) value(key, name string) string {
	p.t.Helper()
	opened, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return ""
	}
	if err != nil {
		p.t.Fatal(err)
	}
	defer opened.Close()
	buffer := make([]byte, 256)
	n, kind, err := opened.GetValue(name, buffer)
	if errors.Is(err, registry.ErrNotExist) {
		return ""
	}
	if err != nil {
		p.t.Fatal(err)
	}
	switch kind {
	case registry.SZ:
		text, _, err := opened.GetStringValue(name)
		if err != nil {
			p.t.Fatal(err)
		}
		return "string:" + text
	case registry.DWORD, registry.QWORD:
		number, _, err := opened.GetIntegerValue(name)
		if err != nil {
			p.t.Fatal(err)
		}
		return map[uint32]string{registry.DWORD: "dword:", registry.QWORD: "qword:"}[kind] + strconv.FormatUint(number, 10)
	}
	return "binary:" + hex.EncodeToString(buffer[:n])
}

func (p *legacyProbe) write(path string) string {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		p.t.Fatal(err)
	}
	return path
}

// reset puts the made-up machine back to one with no 0.1.x: no keys, no log, an empty Desktop and
// Start menu, and the sign-in entries of a machine that has had 0.1.x and other programs.
func (p *legacyProbe) reset() {
	p.t.Helper()
	p.deleteKeys()
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(p.probe) {
			// The copy the last case's uninstaller made of itself may still be exiting.
			if err := removeAllOnceFree(filepath.Join(p.dir, entry.Name())); err != nil {
				p.t.Fatal(err)
			}
		}
	}
	for _, key := range []string{p.runKey, p.approved} {
		p.setValue(key, "dev.dotarec.recorder", `"C:\somewhere\Dota 2 Recorder.exe" --hidden`)
		p.setValue(key, "electron.app.Dota 2 Recorder", `"C:\somewhere\Dota 2 Recorder.exe" --hidden`)
		p.setValue(key, "Dota 2 Recorder", `"C:\somewhere\dotarec.exe" --hidden`)
		p.setValue(key, "Another Program", `"C:\other\program.exe"`)
	}
}

// probeUninstaller is the file name the probe takes for 0.1.x's uninstaller. The real one has
// "install" in it, and Windows would ask for administrator rights before starting the stand-in.
const probeUninstaller = "Remove Dota 2 Recorder.exe"

// consoleSuffix, after the name of the stand-in uninstaller's log, is the file a run of it leaves
// when it was given a console window.
const consoleSuffix = ".console"

var getConsoleWindow = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow")

// hasConsoleWindow reports whether this process has a console with a window, shown or hidden.
func hasConsoleWindow() bool {
	window, _, _ := getConsoleWindow.Call()
	return window != 0
}

// windowed returns a copy of a Windows program that the system starts without a console: the same
// image with its subsystem set to GUI.
//
// The stand-in uninstaller is this test binary, a console program. The installer that starts it has
// no console to share, so Windows would give each run a console window of its own, on the screen of
// whoever runs the tests for as long as the run takes. The uninstaller it stands in for is a
// windowed program, and so is the stand-in.
func windowed(image []byte) ([]byte, error) {
	const (
		headerOffsetAt = 0x3c   // e_lfanew, where the PE header's offset is kept
		optionalHeader = 4 + 20 // from the PE header: past its signature and the COFF header
		subsystemAt    = 68     // in the optional header, of a 32-bit and a 64-bit image alike
		subsystemGUI   = 2      // IMAGE_SUBSYSTEM_WINDOWS_GUI
	)
	if len(image) < headerOffsetAt+4 {
		return nil, errors.New("not a Windows program: too short")
	}
	header := int(binary.LittleEndian.Uint32(image[headerOffsetAt:]))
	at := header + optionalHeader + subsystemAt
	if header <= 0 || at+2 > len(image) || string(image[header:header+4]) != "PE\x00\x00" {
		return nil, errors.New("not a Windows program: no PE header")
	}
	out := slices.Clone(image)
	binary.LittleEndian.PutUint16(out[at:], subsystemGUI)
	return out, nil
}

// files puts what 0.1.x's installer puts in a folder there, with the stand-in as its uninstaller
// unless the install has lost it.
func (p *legacyProbe) files(path string, withUninstaller bool) {
	p.t.Helper()
	// Its exe has the name the probe was told to take for 0.1.x's.
	p.write(filepath.Join(path, p.appName))
	p.write(filepath.Join(path, "resources", "app.asar"))
	p.write(filepath.Join(path, "locales", "en-US.pak"))
	if !withUninstaller {
		return
	}
	self, err := os.Executable()
	if err != nil {
		p.t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		p.t.Fatal(err)
	}
	standIn, err := windowed(body)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, probeUninstaller), standIn, 0o755); err != nil {
		p.t.Fatal(err)
	}
}

// The stand-in uninstaller has to be a windowed program like the one it stands in for, and the same
// program in every other byte.
func TestWindowedMakesAProgramTheSystemStartsWithoutAConsole(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	subsystem := func(image []byte) uint16 {
		t.Helper()
		file, err := pe.NewFile(bytes.NewReader(image))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		switch header := file.OptionalHeader.(type) {
		case *pe.OptionalHeader64:
			return header.Subsystem
		case *pe.OptionalHeader32:
			return header.Subsystem
		}
		t.Fatal("the image has no optional header")
		return 0
	}
	if got := subsystem(body); got != pe.IMAGE_SUBSYSTEM_WINDOWS_CUI {
		t.Fatalf("this test binary's subsystem is %d, want the console's: the test would prove nothing", got)
	}

	got, err := windowed(body)

	if err != nil {
		t.Fatal(err)
	}
	if got := subsystem(got); got != pe.IMAGE_SUBSYSTEM_WINDOWS_GUI {
		t.Errorf("subsystem = %d, want the windowed one, %d", got, pe.IMAGE_SUBSYSTEM_WINDOWS_GUI)
	}
	differing := 0
	for i := range body {
		if body[i] != got[i] {
			differing++
		}
	}
	if len(got) != len(body) || differing != 1 {
		t.Errorf("%d bytes differ and the length went from %d to %d, want one byte changed", differing, len(body), len(got))
	}
	if subsystem(body) != pe.IMAGE_SUBSYSTEM_WINDOWS_CUI {
		t.Error("the image passed in was changed")
	}
	for name, image := range map[string][]byte{"text": []byte("not a program"), "nothing": nil, "no header where one is named": make([]byte, 0x200)} {
		if _, err := windowed(image); err == nil {
			t.Errorf("%s: taken for a Windows program", name)
		}
	}
}

// installForEveryone puts a 0.1.x in folder (under dir) the way its installer leaves one made for
// every account: the files, the two keys that stand in for the ones under HKLM, and a shortcut on the
// Desktop and in the Start menu every account shares.
func (p *legacyProbe) installForEveryone(folder string) string {
	p.t.Helper()
	path := filepath.Join(p.dir, folder)
	p.files(path, true)
	p.setValue(p.machineKey, "InstallLocation", path)
	p.setValue(p.machineKey, "ShortcutName", "Dota 2 Recorder")
	p.setValue(p.machineUninstallKey, "DisplayName", "Dota 2 Recorder 0.1.23")
	p.write(filepath.Join(p.dir, "public desktop", "Dota 2 Recorder.lnk"))
	p.write(filepath.Join(p.dir, "public start menu", "Dota 2 Recorder.lnk"))
	return path
}

// everyonesInstallIsWhole reports what is missing of an install installForEveryone made in path.
func (p *legacyProbe) everyonesInstallIsWhole(path string) (missing []string) {
	p.t.Helper()
	for _, file := range []string{
		filepath.Join(path, p.appName), filepath.Join(path, "resources", "app.asar"), filepath.Join(path, probeUninstaller),
		filepath.Join(p.dir, "public desktop", "Dota 2 Recorder.lnk"), filepath.Join(p.dir, "public start menu", "Dota 2 Recorder.lnk"),
	} {
		if !exists(file) {
			missing = append(missing, file)
		}
	}
	if p.valueNames(p.machineKey) == nil {
		missing = append(missing, "its key")
	}
	if p.valueNames(p.machineUninstallKey) == nil {
		missing = append(missing, "its uninstall key")
	}
	return missing
}

// install puts a 0.1.x in folder (under dir) the way its installer leaves one: the files, the key
// naming the folder, and the two shortcuts. location is what the key says, so a test can write it in
// another letter case. withUninstaller false is an install that has lost its uninstaller.
func (p *legacyProbe) install(folder, location string, withUninstaller, desktopLink bool) string {
	p.t.Helper()
	path := filepath.Join(p.dir, folder)
	p.files(path, withUninstaller)
	p.setValue(p.installKey, "InstallLocation", location)
	p.setValue(p.installKey, "KeepShortcuts", "true")
	p.setValue(p.installKey, "ShortcutName", "Dota 2 Recorder")
	p.write(filepath.Join(p.dir, "start menu", "Dota 2 Recorder.lnk"))
	if desktopLink {
		p.write(filepath.Join(p.dir, "desktop", "Dota 2 Recorder.lnk"))
	}
	return path
}

// run starts the probe the way the installer is started and returns what it decided, as
// "dir=...|legacy=...|code=...|desktop=...". failures is how many times the uninstaller reports a
// file in use first.
func (p *legacyProbe) run(commandLine string, failures int) map[string]string {
	p.t.Helper()
	result := filepath.Join(p.dir, "result.txt")
	if err := os.Remove(result); err != nil && !os.IsNotExist(err) {
		p.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.probe)
	// NSIS takes /D= only last and unquoted, so the command line is written out whole.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + p.probe + `" ` + commandLine}
	cmd.Env = append(os.Environ(),
		legacyUninstallerLogEnv+"="+p.log,
		legacyUninstallerRootEnv+"="+p.dir,
		legacyUninstallerFailsEnv+"="+strconv.Itoa(failures),
		legacyUninstallerKeyEnv+"="+p.installKey,
		legacyUninstallerLinksEnv+"="+filepath.Join(p.dir, "desktop", "Dota 2 Recorder.lnk")+";"+filepath.Join(p.dir, "start menu", "Dota 2 Recorder.lnk"),
		legacyUninstallerMachineKeyEnv+"="+p.machineKey,
		legacyUninstallerMachineLinksEnv+"="+filepath.Join(p.dir, "public desktop", "Dota 2 Recorder.lnk"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		p.t.Fatalf("run the probe with %s: %v\n%s", commandLine, err, out)
	}
	if _, err := os.Stat(p.log + consoleSuffix); err == nil {
		p.t.Error("the stand-in uninstaller was given a console window, which whoever runs the tests sees open and close")
	}
	raw, err := os.ReadFile(result)
	if err != nil {
		p.t.Fatalf("the probe wrote no result: %v", err)
	}
	decided := map[string]string{}
	for _, field := range strings.Split(string(raw), "|") {
		name, value, _ := strings.Cut(field, "=")
		decided[name] = value
	}
	return decided
}

// uninstallerRuns is the command line of each run of the stand-in uninstaller.
func (p *legacyProbe) uninstallerRuns() []string {
	p.t.Helper()
	raw, err := os.ReadFile(p.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		p.t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
}

// The ids Windows knows the two apps' notifications by, as the probe has them.
const (
	legacyAppID = "dev.dotarec.recorder"
	appID       = "Dota 2 Recorder"
)

// What is left of the sign-in entries once 0.1.x's are gone: this app's own and other programs'.
var signInEntriesKept = []string{"Another Program", "Dota 2 Recorder"}

// With 0.1.x's still there.
var signInEntriesUntouched = []string{"Another Program", "Dota 2 Recorder", "dev.dotarec.recorder", "electron.app.Dota 2 Recorder"}

// The hand-over as it will happen: the updater inside 0.1.x starts the installer with its three
// arguments and no /D=. The installer has to find where 0.1.x is, run its uninstaller with --updated
// and /S on that folder, and take away the sign-in entry that uninstaller leaves.
func TestTheInstallerTakesOverAnInstalledLegacyVersion(t *testing.T) {
	p := newLegacyProbe(t)
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")

	t.Run("no 0.1.x on the machine", func(t *testing.T) {
		p.reset()

		decided := p.run("/S", 0)

		if decided["dir"] != defaultFolder || decided["legacy"] != "" || decided["code"] != "0" || decided["desktop"] != "0" {
			t.Errorf("decided %v, want the default folder and nothing to take over", decided)
		}
		if runs := p.uninstallerRuns(); runs != nil {
			t.Errorf("an uninstaller ran: %q", runs)
		}
		// An entry left by a 0.1.x that was removed some other way starts an exe that is gone.
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesKept) {
			t.Errorf("sign-in entries = %q, want %q", got, signInEntriesKept)
		}
	})

	t.Run("0.1.x in its default folder, started by its updater", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, true)

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != folder || decided["legacy"] != folder || decided["code"] != "0" || decided["desktop"] != "1" {
			t.Errorf("decided %v, want 0.1.x found in %s, removed, and its Desktop shortcut noted", decided, folder)
		}
		// Exactly what electron-builder's own installers pass, less --keep-shortcuts, with _?= last.
		if runs, want := p.uninstallerRuns(), []string{"/S /KEEP_APP_DATA /currentuser --updated _?=" + folder}; !slices.Equal(runs, want) {
			t.Errorf("the uninstaller ran as %q, want %q", runs, want)
		}
		if exists(folder) {
			t.Error("0.1.x's folder is still there")
		}
		for _, key := range []string{p.runKey, p.approved} {
			if got := p.valueNames(key); !slices.Equal(got, signInEntriesKept) {
				t.Errorf(`HKCU\%s holds %q, want %q`, key, got, signInEntriesKept)
			}
		}
		if exists(filepath.Join(p.dir, "start menu", "Dota 2 Recorder.lnk")) || exists(filepath.Join(p.dir, "desktop", "Dota 2 Recorder.lnk")) {
			t.Error("a shortcut to 0.1.x's exe is left")
		}
	})

	t.Run("0.1.x in a folder the user chose, started by its updater", func(t *testing.T) {
		p.reset()
		folder := p.install(`Games\My Recorder`, filepath.Join(p.dir, `Games\My Recorder`), true, false)

		decided := p.run("--updated /S --force-run", 0)

		// No /D=, and this app's uninstall key names no folder yet: without the move the update would
		// land in the default folder, away from where the app was.
		if decided["dir"] != folder || decided["code"] != "0" || decided["desktop"] != "0" {
			t.Errorf("decided %v, want the install to go where 0.1.x was, %s, with no Desktop shortcut to bring back", decided, folder)
		}
		if runs, want := p.uninstallerRuns(), []string{"/S /KEEP_APP_DATA /currentuser --updated _?=" + folder}; !slices.Equal(runs, want) {
			t.Errorf("the uninstaller ran as %q, want %q", runs, want)
		}
		if exists(folder) {
			t.Error("0.1.x's folder is still there")
		}
	})

	t.Run("0.1.x's key written in another letter case, with a trailing backslash", func(t *testing.T) {
		p.reset()
		folder := p.install(`Games\My Recorder`, strings.ToUpper(filepath.Join(p.dir, `Games\My Recorder`))+`\`, true, false)

		decided := p.run("--updated /S --force-run", 0)

		if !strings.EqualFold(decided["dir"], folder) || strings.HasSuffix(decided["dir"], `\`) || decided["code"] != "0" {
			t.Errorf("decided %v, want %s without its trailing backslash", decided, folder)
		}
		if exists(folder) {
			t.Error("0.1.x's folder is still there")
		}
	})

	t.Run("a folder chosen on the directory page, away from where 0.1.x is", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, true)
		chosen := filepath.Join(p.dir, "Somewhere Else")

		decided := p.run("/S /D="+chosen, 0)

		if decided["dir"] != chosen || decided["legacy"] != folder || decided["code"] != "0" {
			t.Errorf("decided %v, want the install in %s and 0.1.x removed from %s", decided, chosen, folder)
		}
		if exists(folder) {
			t.Error("0.1.x's folder is still there")
		}
	})

	t.Run("a file in use the first two times", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, false)

		decided := p.run("--updated /S --force-run", 2)

		if decided["code"] != "0" {
			t.Errorf("decided %v, want it to try again until the uninstaller got through", decided)
		}
		if runs := p.uninstallerRuns(); len(runs) != 3 {
			t.Errorf("the uninstaller ran %d times, want 3: %q", len(runs), runs)
		}
		if exists(folder) {
			t.Error("0.1.x's folder is still there")
		}
	})

	// Then 0.1.x is still installed, and has to be left whole: the installer stops, and with
	// --force-run starts 0.1.x again, so its sign-in entry and its shortcuts must still be there.
	t.Run("a file that stays in use", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, true)

		decided := p.run("--updated /S --force-run", 99)

		if decided["code"] != "2" || decided["legacy"] != folder {
			t.Errorf("decided %v, want the uninstaller's exit code 2 reported", decided)
		}
		if runs := p.uninstallerRuns(); len(runs) != 5 {
			t.Errorf("the uninstaller ran %d times, want 5 and no more: %q", len(runs), runs)
		}
		for _, file := range []string{p.appName, probeUninstaller, `resources\app.asar`} {
			if !exists(filepath.Join(folder, file)) {
				t.Errorf("%s is gone from an install that could not be removed", file)
			}
		}
		for _, key := range []string{p.runKey, p.approved} {
			if got := p.valueNames(key); !slices.Equal(got, signInEntriesUntouched) {
				t.Errorf(`HKCU\%s holds %q, want it untouched: %q`, key, got, signInEntriesUntouched)
			}
		}
		if got := p.valueNames(p.installKey); len(got) != 3 {
			t.Errorf("0.1.x's key holds %q, want its three values", got)
		}
		if !exists(filepath.Join(p.dir, "desktop", "Dota 2 Recorder.lnk")) || !exists(filepath.Join(p.dir, "start menu", "Dota 2 Recorder.lnk")) {
			t.Error("a shortcut of an install that could not be removed is gone")
		}
	})

	// Nothing can run then, so only what would start 0.1.x again goes: the exe, the shortcuts, the key.
	t.Run("an install that has lost its uninstaller", func(t *testing.T) {
		p.reset()
		folder := p.install(`Games\My Recorder`, filepath.Join(p.dir, `Games\My Recorder`), false, true)

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != folder || decided["code"] != "0" || decided["desktop"] != "1" {
			t.Errorf("decided %v, want to go on into %s", decided, folder)
		}
		if exists(filepath.Join(folder, p.appName)) {
			t.Error("0.1.x's exe is still there to be started")
		}
		if !exists(filepath.Join(folder, "resources", "app.asar")) {
			t.Error("files other than the exe were removed with no uninstaller to say they are 0.1.x's")
		}
		if exists(filepath.Join(p.dir, "desktop", "Dota 2 Recorder.lnk")) || exists(filepath.Join(p.dir, "start menu", "Dota 2 Recorder.lnk")) {
			t.Error("a shortcut to 0.1.x's exe is left")
		}
		if got := p.valueNames(p.installKey); got != nil {
			t.Errorf("0.1.x's key is still there: %q", got)
		}
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesKept) {
			t.Errorf("sign-in entries = %q, want %q", got, signInEntriesKept)
		}
	})
}

// Task Manager keeps its on/off switch for a sign-in entry under the entry's name, and this app's
// entry has another name than 0.1.x's had. A switch that is off has to come along: the preference
// inside the app still says "start at sign-in", so the app writes its entry, and Windows would start
// it at the next sign-in for someone who had switched that off.
func TestASignInEntrySwitchedOffInTaskManagerStaysOff(t *testing.T) {
	p := newLegacyProbe(t)
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")
	// As Task Manager writes them: 03 and the time it was switched off, or 02 and nothing.
	off := []byte{0x03, 0, 0, 0, 0xc6, 0x6d, 0x16, 0x30, 0xc5, 0x6f, 0xdd, 0x01}
	on := []byte{0x02, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	const wasThere = `string:"C:\somewhere\dotarec.exe" --hidden`

	t.Run("0.1.x's entry switched off", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)
		p.setBinary(p.approved, "dev.dotarec.recorder", off)

		decided := p.run("--updated /S --force-run", 0)

		if decided["code"] != "0" {
			t.Fatalf("decided %v, want 0.1.x removed", decided)
		}
		if got, want := p.value(p.approved, "Dota 2 Recorder"), "binary:"+hex.EncodeToString(off); got != want {
			t.Errorf("the switch for this app's entry is %q, want 0.1.x's, off: %q", got, want)
		}
		if got := p.valueNames(p.approved); !slices.Equal(got, signInEntriesKept) {
			t.Errorf("the switches left are for %q, want %q", got, signInEntriesKept)
		}
	})

	// Nothing is written for a switch that is on: an entry with no switch is on.
	t.Run("0.1.x's entry switched on", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)
		p.setBinary(p.approved, "dev.dotarec.recorder", on)

		p.run("--updated /S --force-run", 0)

		if got := p.value(p.approved, "Dota 2 Recorder"); got != wasThere {
			t.Errorf("the switch for this app's entry is %q, want it as it was: %q", got, wasThere)
		}
	})

	// 0.1.20 and 0.1.21 kept an entry under both names. One of them switched off left the other
	// starting the app, so the app did start at sign-in, and it still has to.
	t.Run("the older name switched off beside an entry under the newer one", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)
		p.setBinary(p.approved, "electron.app.Dota 2 Recorder", off)

		p.run("--updated /S --force-run", 0)

		if got := p.value(p.approved, "Dota 2 Recorder"); got != wasThere {
			t.Errorf("the switch for this app's entry is %q, want it as it was: %q", got, wasThere)
		}
	})

	// A 0.1.x from before 0.1.20 has its entry under the older name only.
	t.Run("the older name switched off with no entry under the newer one", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)
		p.deleteValue(p.runKey, "dev.dotarec.recorder")
		p.setBinary(p.approved, "electron.app.Dota 2 Recorder", off)

		p.run("--updated /S --force-run", 0)

		if got, want := p.value(p.approved, "Dota 2 Recorder"), "binary:"+hex.EncodeToString(off); got != want {
			t.Errorf("the switch for this app's entry is %q, want the older entry's, off: %q", got, want)
		}
	})

	// 0.1.x is still installed then, and starts at sign-in or not as it did.
	t.Run("a 0.1.x that could not be removed keeps its switch", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)
		p.setBinary(p.approved, "dev.dotarec.recorder", off)

		decided := p.run("--updated /S --force-run", 99)

		if decided["code"] != "2" {
			t.Fatalf("decided %v, want the uninstaller's exit code 2", decided)
		}
		if got, want := p.value(p.approved, "dev.dotarec.recorder"), "binary:"+hex.EncodeToString(off); got != want {
			t.Errorf("0.1.x's switch is %q, want it untouched: %q", got, want)
		}
		if got := p.value(p.approved, "Dota 2 Recorder"); got != wasThere {
			t.Errorf("the switch for this app's entry is %q, want it as it was: %q", got, wasThere)
		}
	})
}

// Windows keeps what the user set for an app's notifications under the app's id, and this app's id
// is another than 0.1.x's was. Someone who turned 0.1.x's notifications off keeps them off.
func TestNotificationSettingsMadeForTheLegacyVersionComeAlong(t *testing.T) {
	p := newLegacyProbe(t)
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")
	old, own := p.notifyKey+`\`+legacyAppID, p.notifyKey+`\`+appID

	t.Run("turned off for 0.1.x", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)
		p.setNumber(old, "Enabled", 0, false)
		p.setNumber(old, "ShowInActionCenter", 0, false)
		p.setNumber(old, "LastNotificationAddedTime", 134405469709091767, true)
		p.setValue(old, "SoundFile", "")
		// What this app's key holds already stays, where 0.1.x's key says nothing about it.
		p.setNumber(own, "PeriodicNotificationCount", 2, false)
		p.setNumber(own, "Enabled", 1, false)

		decided := p.run("--updated /S --force-run", 0)

		if decided["code"] != "0" {
			t.Fatalf("decided %v, want 0.1.x removed", decided)
		}
		for name, want := range map[string]string{
			"Enabled":                   "dword:0",
			"ShowInActionCenter":        "dword:0",
			"LastNotificationAddedTime": "qword:134405469709091767",
			"SoundFile":                 "string:",
			"PeriodicNotificationCount": "dword:2",
		} {
			if got := p.value(own, name); got != want {
				t.Errorf("this app's %s is %q, want %q", name, got, want)
			}
		}
		if got := p.valueNames(old); got != nil {
			t.Errorf("0.1.x's settings are still there, to be moved again at the next update: %q", got)
		}
	})

	// The move happened at the hand-over. What the user sets for this app afterwards is theirs.
	t.Run("an update after the hand-over leaves this app's settings alone", func(t *testing.T) {
		p.reset()
		p.setNumber(own, "Enabled", 0, false)

		p.run("/S /UPDATE", 0)

		if got := p.value(own, "Enabled"); got != "dword:0" {
			t.Errorf("this app's Enabled is %q, want it left at dword:0", got)
		}
	})

	t.Run("nothing set for 0.1.x makes nothing for this app", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)

		p.run("--updated /S --force-run", 0)

		if got := p.valueNames(own); got != nil {
			t.Errorf("a key was made for this app: %q", got)
		}
	})

	t.Run("a 0.1.x that could not be removed keeps its settings", func(t *testing.T) {
		p.reset()
		p.install("Dota 2 Recorder", defaultFolder, true, false)
		p.setNumber(old, "Enabled", 0, false)

		decided := p.run("--updated /S --force-run", 99)

		if decided["code"] != "2" {
			t.Fatalf("decided %v, want the uninstaller's exit code 2", decided)
		}
		if got := p.value(old, "Enabled"); got != "dword:0" {
			t.Errorf("0.1.x's Enabled is %q, want it left at dword:0", got)
		}
		if got := p.valueNames(own); got != nil {
			t.Errorf("a key was made for this app: %q", got)
		}
	})
}

// An install made for everyone is removed by one cmd that asks for administrator rights, not by
// 0.1.x's uninstaller, which would run from places anything the user runs can write to. Whatever
// happens to it, this app is installed for the user: one that stays is no reason to stop.
func TestTheInstallerTakesOverALegacyVersionInstalledForEveryone(t *testing.T) {
	p := newLegacyProbe(t)
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")
	const programFiles = `Program Files\Dota 2 Recorder`

	t.Run("in the folder 0.1.x's installer chose, started by its updater", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(programFiles)

		decided := p.run("--updated /S --force-run", 0)

		// This app is always installed for the one user, so it goes to the user's own folder.
		if decided["dir"] != defaultFolder || decided["code"] != "0" || decided["left"] != "0" || decided["desktop"] != "1" {
			t.Errorf("decided %v, want the install in %s, 0.1.x removed and its Desktop shortcut noted", decided, defaultFolder)
		}
		if runs := p.uninstallerRuns(); runs != nil {
			t.Errorf("0.1.x's uninstaller was run, with the rights the removal was given: %q", runs)
		}
		if exists(folder) || exists(folder+".removing") {
			t.Error("the install for everyone is still there")
		}
		if got := p.valueNames(p.machineKey); got != nil {
			t.Errorf("its key is still there: %q", got)
		}
		if got := p.valueNames(p.machineUninstallKey); got != nil {
			t.Errorf("its uninstall key is still there: %q", got)
		}
		for _, link := range []string{"public desktop", "public start menu"} {
			if exists(filepath.Join(p.dir, link, "Dota 2 Recorder.lnk")) {
				t.Errorf("its shortcut is still in the shared %s", link)
			}
		}
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesKept) {
			t.Errorf("sign-in entries = %q, want %q", got, signInEntriesKept)
		}
	})

	t.Run("what an earlier try left half removed is cleared away first", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(programFiles)
		p.write(filepath.Join(folder+".removing", "resources", "app.asar"))

		decided := p.run("--updated /S --force-run", 0)

		if decided["code"] != "0" || decided["left"] != "0" {
			t.Errorf("decided %v, want 0.1.x removed", decided)
		}
		if exists(folder) || exists(folder+".removing") {
			t.Error("the install for everyone, or what was left of an earlier try, is still there")
		}
	})

	t.Run("one for the user and one for everyone", func(t *testing.T) {
		p.reset()
		own := p.install("Dota 2 Recorder", defaultFolder, true, false)
		shared := p.installForEveryone(programFiles)

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != own || decided["code"] != "0" || decided["left"] != "0" {
			t.Errorf("decided %v, want the install in %s and both removed", decided, own)
		}
		if exists(own) || exists(shared) {
			t.Errorf("still there: the user's own %v, the one for everyone %v", exists(own), exists(shared))
		}
		if runs := p.uninstallerRuns(); len(runs) != 1 || !strings.Contains(runs[0], "/currentuser") {
			t.Errorf("the uninstallers ran as %q, want only the user's own", runs)
		}
	})

	// Only an administrator can have put a folder under Program Files. Anywhere else, what would be
	// removed with administrator rights could be something a user-level process set up.
	t.Run("in a folder someone chose is left installed, and the install goes on", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(`Shared Apps\Dota 2 Recorder`)

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != defaultFolder || decided["machine"] != "" || decided["left"] != "1" || decided["code"] != "0" {
			t.Errorf("decided %v, want to go on into %s with the other install left", decided, defaultFolder)
		}
		if missing := p.everyonesInstallIsWhole(folder); missing != nil {
			t.Errorf("the install in the chosen folder lost %q", missing)
		}
		// This app is the one that starts at sign-in from now on.
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesKept) {
			t.Errorf("sign-in entries = %q, want %q", got, signInEntriesKept)
		}
	})

	// Another account still running it. Renaming the folder fails while a file in it is open, and
	// nothing after the rename runs, so it stays whole rather than half removed.
	t.Run("with a file of it in use it stays whole, and the install goes on", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(programFiles)
		held, err := os.Open(filepath.Join(folder, "resources", "app.asar"))
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != defaultFolder || decided["left"] != "1" || decided["code"] != "0" {
			t.Errorf("decided %v, want to go on into %s with the other install left", decided, defaultFolder)
		}
		if missing := p.everyonesInstallIsWhole(folder); missing != nil {
			t.Errorf("an install with a file in use lost %q", missing)
		}
		if exists(folder + ".removing") {
			t.Error("the folder was renamed with a file in it open")
		}
	})

	t.Run("a key whose folder is gone is no install to remove", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(programFiles)
		if err := os.RemoveAll(folder); err != nil {
			t.Fatal(err)
		}

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != defaultFolder || decided["machine"] != "" || decided["code"] != "0" {
			t.Errorf("decided %v, want to go on into %s", decided, defaultFolder)
		}
		if p.valueNames(p.machineKey) == nil || !exists(filepath.Join(p.dir, "public desktop", "Dota 2 Recorder.lnk")) {
			t.Error("the removal ran for an install whose folder is gone")
		}
	})
}

// A request for administrator rights that is turned down, or that the account can't answer, starts
// nothing. Stopping there would start 0.1.x again, whose updater would run the installer again a
// quarter of an hour later, prompt and all, for as long as nobody says yes. The verb here is one
// Windows doesn't know, which fails the same way a refusal does.
func TestARemovalThatIsTurnedDownLeavesTheInstallForEveryoneAndGoesOn(t *testing.T) {
	p := newLegacyProbe(t, "LEGACY_ELEVATE_VERB=dotarec-no-such-verb")
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")
	p.reset()
	folder := p.installForEveryone(`Program Files\Dota 2 Recorder`)

	decided := p.run("--updated /S --force-run", 0)

	if decided["dir"] != defaultFolder || decided["left"] != "1" || decided["code"] != "0" {
		t.Errorf("decided %v, want to go on into %s with the other install left", decided, defaultFolder)
	}
	if missing := p.everyonesInstallIsWhole(folder); missing != nil {
		t.Errorf("an install nobody agreed to remove lost %q", missing)
	}
	if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesKept) {
		t.Errorf("sign-in entries = %q, want %q", got, signInEntriesKept)
	}
}

// An installer started with "Run as administrator" would run the uninstaller a value under HKCU
// names with those rights, and anything the user runs can set that value. A test can't be given such
// rights, so the probe is told it has them.
func TestAnElevatedInstallerDoesNotRunTheUsersUninstaller(t *testing.T) {
	p := newLegacyProbe(t, "LEGACY_ASSUME_ELEVATED=1")
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")

	t.Run("with its pages showing it stops and changes nothing", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, true)

		decided := p.run("", 0)

		if decided["code"] != "-4" {
			t.Errorf("decided %v, want code -4", decided)
		}
		if runs := p.uninstallerRuns(); runs != nil {
			t.Errorf("the uninstaller was run with administrator rights: %q", runs)
		}
		if !exists(filepath.Join(folder, p.appName)) || p.valueNames(p.installKey) == nil {
			t.Error("the install was changed")
		}
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesUntouched) {
			t.Errorf("sign-in entries = %q, want them untouched: %q", got, signInEntriesUntouched)
		}
	})

	// 0.1.x's updater runs the installer with the rights 0.1.x itself had, from that same folder.
	// Someone who runs 0.1.x as administrator must still get the update.
	t.Run("a silent run, which is 0.1.x's updater, takes over as ever", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, false)

		decided := p.run("--updated /S --force-run", 0)

		if decided["code"] != "0" || exists(folder) {
			t.Errorf("decided %v and the folder is there: %v, want 0.1.x removed", decided, exists(folder))
		}
	})

	t.Run("with no 0.1.x of the user's there is nothing to turn away", func(t *testing.T) {
		p.reset()

		decided := p.run("", 0)

		if decided["code"] != "0" || decided["dir"] != defaultFolder {
			t.Errorf("decided %v, want to go on into %s", decided, defaultFolder)
		}
	})
}

// electron-updater starts the installer and only then quits 0.1.x, and 0.1.x's uninstaller ends
// whatever still runs from its folder a second after it starts. So the installer waits for 0.1.x
// first: one that is quitting gets the time to finish, and one that isn't is ended before the
// uninstaller runs. The probe waits six seconds where the installer waits ten.
func TestTheInstallerWaitsForTheLegacyAppBeforeItRemovesIt(t *testing.T) {
	p := newLegacyProbe(t)
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	// Outside the folder the uninstaller removes, which could not go with this still running in it.
	standIn := filepath.Join(t.TempDir(), p.appName)
	if err := os.WriteFile(standIn, body, 0o755); err != nil {
		t.Fatal(err)
	}
	start := func(t *testing.T, exitsAfter string) (*exec.Cmd, chan struct{}) {
		t.Helper()
		cmd := exec.Command(standIn, "-test.run=^TestLegacyAppStandIn$")
		cmd.Env = append(os.Environ(), standInEnv+"=1", legacyAppExitsAfterEnv+"="+exitsAfter)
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
		return cmd, exited
	}

	t.Run("one that is quitting is left to finish", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, false)
		cmd, exited := start(t, "700ms")

		decided := p.run("--updated /S --force-run", 0)

		<-exited
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			t.Errorf("the app that was quitting by itself exited with %d: it was ended", code)
		}
		if decided["code"] != "0" || exists(folder) {
			t.Errorf("decided %v, want 0.1.x removed once it had quit", decided)
		}
	})

	t.Run("one that doesn't quit is ended first", func(t *testing.T) {
		p.reset()
		folder := p.install("Dota 2 Recorder", defaultFolder, true, false)
		cmd, exited := start(t, "")

		decided := p.run("--updated /S --force-run", 0)

		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			t.Fatal("0.1.x still runs after the takeover")
		}
		if code := cmd.ProcessState.ExitCode(); code == 0 {
			t.Error("the app exited by itself, so the test proved nothing")
		}
		if decided["code"] != "0" || exists(folder) {
			t.Errorf("decided %v, want 0.1.x removed once it was ended", decided)
		}
	})
}

// The probes test the macros, so the installer has to take 0.1.x over through them, with the real
// names of what 0.1.x installed, before any file of this app goes in, and before 0.1.x's folder is
// needed for anything else.
func TestTheInstallerTakesOverThroughTheProbedMacros(t *testing.T) {
	body, err := os.ReadFile("installer.nsi")
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(body), "\r\n", "\n")
	for _, want := range []string{
		`!include "legacy-install.nsh"`,
		`!include "coexisting-cfg.nsh"`,
		// What 0.1.x's installer wrote and named, read from electron-builder 26.15.3's templates and
		// 0.1.x's login-item.ts.
		`!define LEGACY_INSTALL_KEY "Software\${PRODUCT_GUID}"`,
		`!define LEGACY_EXE "Dota 2 Recorder.exe"`,
		`!define LEGACY_UNINSTALLER "Uninstall Dota 2 Recorder.exe"`,
		`!define LEGACY_SHORTCUT "Dota 2 Recorder"`,
		`!define LEGACY_DESKTOP_DIR "$DESKTOP"`,
		`!define LEGACY_STARTMENU_DIR "$SMPROGRAMS"`,
		`!define LEGACY_RUN_VALUE "dev.dotarec.recorder"`,
		`!define LEGACY_RUN_VALUE_OLD "electron.app.Dota 2 Recorder"`,
		// This app's own entry, which Task Manager's switch for 0.1.x's goes over to, and the ids
		// Windows keeps the two apps' notification settings under.
		`!define RUN_VALUE "${PRODUCT_NAME}"`,
		`!define APP_ID "${PRODUCT_NAME}"`,
		`!define LEGACY_APP_ID "dev.dotarec.recorder"`,
		`!define NOTIFY_SETTINGS_KEY "Software\Microsoft\Windows\CurrentVersion\Notifications\Settings"`,
		// An install made for everyone: electron-builder's keys under HKLM, its default folder, that
		// folder and the shared shortcuts as the elevated cmd may name them, and the verb that asks
		// for administrator rights.
		`!define LEGACY_MACHINE_ROOT HKLM`,
		`!define LEGACY_MACHINE_INSTALL_KEY "Software\${PRODUCT_GUID}"`,
		`!define LEGACY_MACHINE_UNINSTALL_KEY "${UNINSTALL_KEY}"`,
		`!define LEGACY_MACHINE_LEAF "Dota 2 Recorder"`,
		`!define LEGACY_MACHINE_DIR "$PROGRAMFILES64\${LEGACY_MACHINE_LEAF}"`,
		`!define LEGACY_MACHINE_PARENT_IN_CMD "$WINDIR\..\Program Files"`,
		`!define LEGACY_MACHINE_DIR_IN_CMD "${LEGACY_MACHINE_PARENT_IN_CMD}\${LEGACY_MACHINE_LEAF}"`,
		`!define LEGACY_MACHINE_DESKTOP_DIR "$DESKTOP"`,
		`!define LEGACY_MACHINE_DESKTOP_LINK_IN_CMD "$WINDIR\..\Users\Public\Desktop\${LEGACY_SHORTCUT}.lnk"`,
		`!define LEGACY_MACHINE_STARTMENU_LINK_IN_CMD "$WINDIR\..\ProgramData\Microsoft\Windows\Start Menu\Programs\${LEGACY_SHORTCUT}.lnk"`,
		`!define LEGACY_ELEVATE_VERB "runas"`,
		`!define RUN_KEY "Software\Microsoft\Windows\CurrentVersion\Run"`,
		`!define RUN_APPROVED_KEY "Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run"`,
		`!define STEAM_USER_KEY "Software\Valve\Steam"`,
		`!define STEAM_MACHINE_KEY "SOFTWARE\Valve\Steam"`,
		"Function .onInit\n  !insertmacro InstallWhereLegacyIs\nFunctionEnd",
		`Delete "$DESKTOP\${PRODUCT_NAME}.lnk"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("installer.nsi has no %q", want)
		}
	}
	// The waits the probe shortens are the installer's own unless it says otherwise.
	for _, own := range []string{"LEGACY_QUIT_WAIT", "LEGACY_CLOSE_WAIT", "LEGACY_ASSUME_ELEVATED"} {
		if strings.Contains(script, own) {
			t.Errorf("installer.nsi sets %s, which the probe's timings no longer stand for", own)
		}
	}

	start := strings.Index(script, `Section "Install"`)
	if start < 0 {
		t.Fatal(`installer.nsi has no Section "Install"`)
	}
	install := script[start:]
	install = install[:strings.Index(install, "SectionEnd")]
	order := []string{
		"!insertmacro ReadUpdateArgs",
		"!insertmacro CheckInstallDir",
		"!insertmacro StartWhatIsStillInstalled",
		"SetErrorLevel 2",
		"!insertmacro StopRunningApp",
		"!insertmacro TakeOverLegacyInstall",
		"${If} $LegacyUninstallCode != 0",
		"!insertmacro StartWhatIsStillInstalled",
		"SetErrorLevel 3",
		"Abort ",
		"${If} $LegacyMachineLeft == 1",
		"!insertmacro RemoveCoexistingCfg",
		`File "..\..\bin\${PRODUCT_EXE}"`,
		"WriteUninstaller",
		"${If} $LegacyHadDesktopLink == 1",
		`Exec '"$INSTDIR\${PRODUCT_EXE}"'`,
	}
	at := 0
	for _, step := range order {
		next := strings.Index(install[at:], step)
		if next < 0 {
			t.Fatalf(`Section "Install" has no %q after %q`, step, install[max(0, at-60):at])
		}
		at += next + len(step)
	}
	if strings.Count(install, "!insertmacro ReadUpdateArgs") != 1 {
		t.Error(`Section "Install" reads the command line more than once`)
	}
	// What a stopped install starts again is the app that is installed, in the folder being
	// installed into: 0.1.x when its updater started this, this app when its own did.
	for _, want := range []string{
		"!macro StartWhatIsStillInstalled\n  ${If} $StartAppAfter == 1\n    ${If} ${FileExists} \"$INSTDIR\\${LEGACY_EXE}\"\n      Exec '\"$INSTDIR\\${LEGACY_EXE}\"'\n    ${ElseIf} ${FileExists} \"$INSTDIR\\${PRODUCT_EXE}\"\n      Exec '\"$INSTDIR\\${PRODUCT_EXE}\"'",
		// Going back to 0.1.x runs this app's uninstaller with --updated, and the rule stays.
		"${If} $StartedAsUpdate != 1\n    !insertmacro RemoveFirewallRule\n  ${EndIf}",
		// The app registers its toast activator in the registry's 64-bit view, where a 32-bit
		// uninstaller doesn't look unless told to.
		"SetRegView 64\n    DeleteRegKey HKCU \"Software\\Classes\\CLSID\\$0\"\n    SetRegView 32",
		// Task Manager's switch for the app's sign-in entry goes with the entry.
		"DeleteRegValue HKCU \"${RUN_KEY}\" \"${RUN_VALUE}\"\n  DeleteRegValue HKCU \"${RUN_APPROVED_KEY}\" \"${RUN_VALUE}\"",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("installer.nsi has no %q", want)
		}
	}
}

// compileInstaller compiles installer.nsi in a copy of the build tree in a folder of the test's, with
// app standing in for the app's exe and a few bytes for the licenses, OBS, ffmpeg and the WebView2
// bootstrapper. It returns the installer it made and what makensis said.
func compileInstaller(t *testing.T, app []byte) (installer, output string) {
	t.Helper()
	makensis := findMakensis(t)
	root := t.TempDir()
	scripts := filepath.Join(root, "build", "windows")
	if err := os.MkdirAll(scripts, 0o755); err != nil {
		t.Fatal(err)
	}
	names, err := filepath.Glob("*.ns[ih]")
	if err != nil {
		t.Fatal(err)
	}
	put := func(path string, content []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyFile := func(from, to string) {
		t.Helper()
		content, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		put(to, content)
	}
	for _, name := range names {
		copyFile(name, filepath.Join(scripts, name))
	}
	copyFile(filepath.Join("..", "icon.ico"), filepath.Join(root, "build", "icon.ico"))
	put(filepath.Join(root, `bin\dotarec.exe`), app)
	for _, payload := range []string{
		`LICENSE`,
		`bin\THIRD-PARTY-NOTICES.txt`,
		`build\windows\MicrosoftEdgeWebview2Setup.exe`,
		`build\obs\obs-portable\bin\64bit\obs64.exe`,
		`build\ffmpeg\ffmpeg.exe`,
		`build\ffmpeg\LICENSE`,
	} {
		put(filepath.Join(root, payload), []byte("stand-in"))
	}

	cmd := exec.Command(makensis, "-V2", "-DVERSION=0.0.1", "installer.nsi")
	cmd.Dir = scripts
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("installer.nsi doesn't compile: %v\n%s", err, out)
	}
	installer = filepath.Join(root, "bin", "Dota-2-Recorder-Setup-0.0.1.exe")
	if !exists(installer) {
		t.Fatalf("makensis wrote no installer:\n%s", out)
	}
	return installer, string(out)
}

// The package workflow builds the installer only for a tag, so nothing else would show a script that
// no longer compiles until a release was being cut. This compiles it, with a few bytes standing in
// for the app. The installer it makes is not run here: real_install_windows_test.go runs one, on a
// build runner only.
func TestTheInstallerScriptCompiles(t *testing.T) {
	_, out := compileInstaller(t, []byte("stand-in"))

	if strings.Contains(strings.ToLower(out), "warning") {
		t.Errorf("installer.nsi compiles with warnings:\n%s", out)
	}
}

// NSIS holds a string of at most 1024 characters and cuts a longer one off without a word. The cmd
// line that removes an install made for everyone is the longest one the installer builds, and cut
// off it would do nothing, or half of what it should, with administrator rights. With the real names
// filled in, and Windows in a folder with a long name, it has to stay well under.
func TestTheElevatedRemovalFitsInAnNSISString(t *testing.T) {
	var texts []string
	for _, name := range []string{"installer.nsi", "legacy-install.nsh"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, string(body))
	}
	defines := definesIn(texts...)
	line := ""
	for _, candidate := range strings.Split(texts[1], "\n") {
		if strings.Contains(candidate, `ExecShellWait "${LEGACY_ELEVATE_VERB}"`) {
			line = strings.TrimSpace(candidate)
		}
	}
	if line == "" {
		t.Fatal("legacy-install.nsh no longer starts anything with ${LEGACY_ELEVATE_VERB}")
	}
	filled := withDefines(line, defines)
	if strings.Contains(filled, "${") {
		t.Fatalf("a define is left unfilled in the line:\n%s", filled)
	}
	filled = strings.NewReplacer("$SYSDIR", `D:\Windows.Enterprise.LTSC\System32`, "$WINDIR", `D:\Windows.Enterprise.LTSC`).Replace(filled)
	if strings.Contains(filled, "$") {
		t.Fatalf("the line names a variable other than $SYSDIR and $WINDIR:\n%s", filled)
	}
	if len(filled) > 900 {
		t.Errorf("the line is %d characters once filled in, and NSIS cuts a string off at 1024:\n%s", len(filled), filled)
	}
	t.Logf("%d characters", len(filled))
}
