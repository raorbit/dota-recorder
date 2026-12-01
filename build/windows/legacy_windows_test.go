package windows_test

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/binary"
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
)

// TestMain lets this binary stand in for 0.1.x's uninstaller. The probe starts it with the arguments
// the installer gives the real one, which the test flags would choke on, so that case never reaches
// the tests.
func TestMain(m *testing.M) {
	if log := os.Getenv(legacyUninstallerLogEnv); log != "" {
		os.Exit(standInForTheLegacyUninstaller(log))
	}
	os.Exit(m.Run())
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
	if key := os.Getenv(keyEnv); strings.HasPrefix(key, probeKeyRoot) {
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
	runKey     string
	approved   string
	appName    string // the image name the probe takes for 0.1.x's
	log        string // the stand-in uninstaller's log
}

func newLegacyProbe(t *testing.T) *legacyProbe {
	t.Helper()
	makensis := findMakensis(t)
	dir := t.TempDir()
	root := probeKeyRoot + strconv.Itoa(os.Getpid())
	p := &legacyProbe{
		t:          t,
		dir:        dir,
		probe:      filepath.Join(dir, "probe.exe"),
		installKey: root + `\install`,
		machineKey: root + `\machine`,
		runKey:     root + `\run`,
		approved:   root + `\approved`,
		appName:    "dotarec legacy stand in.exe",
		log:        filepath.Join(dir, "uninstaller.log"),
	}
	for _, key := range []string{p.installKey, p.machineKey, p.runKey, p.approved} {
		if !strings.HasPrefix(key, probeKeyRoot) {
			t.Fatalf("%s is not one of the test's own keys", key)
		}
	}
	script := filepath.Join("testdata", "legacy-install-probe.nsi")
	out, err := exec.Command(makensis, "-V2", "-DOUT="+p.probe,
		"-DLEGACY_INSTALL_KEY="+p.installKey, "-DRUN_KEY="+p.runKey, "-DRUN_APPROVED_KEY="+p.approved,
		"-DLEGACY_EXE="+p.appName,
		// Five seconds for the uninstaller of an install made for everyone, where the installer
		// waits two minutes.
		"-DLEGACY_MACHINE_INSTALL_KEY="+p.machineKey, "-DLEGACY_MACHINE_WAIT=10",
		// Six seconds to quit by itself and one more to close when asked, where the installer waits
		// ten and fifteen. Six, because a slow machine can take seconds to start the stand-in that
		// is meant to be seen quitting.
		"-DLEGACY_QUIT_WAIT=12", "-DLEGACY_CLOSE_WAIT=2",
		script).CombinedOutput()
	if err != nil {
		t.Fatalf("compile the probe: %v\n%s", err, out)
	}
	t.Cleanup(p.deleteKeys)
	return p
}

func (p *legacyProbe) deleteKeys() {
	for _, key := range []string{p.installKey, p.machineKey, p.runKey, p.approved, strings.TrimSuffix(p.installKey, `\install`)} {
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
// every account: the files, the key that stands in for the one under HKLM, and a shortcut on the
// Desktop every account shares.
func (p *legacyProbe) installForEveryone(folder string, withUninstaller bool) string {
	p.t.Helper()
	path := filepath.Join(p.dir, folder)
	p.files(path, withUninstaller)
	p.setValue(p.machineKey, "InstallLocation", path)
	p.setValue(p.machineKey, "ShortcutName", "Dota 2 Recorder")
	p.write(filepath.Join(p.dir, "public desktop", "Dota 2 Recorder.lnk"))
	return path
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

// 0.1.x's installer also offered an install for everyone who uses the computer: files under Program
// Files, keys under HKLM. This installer has no administrator rights, so it starts that install's
// uninstaller where it is with one request for them, and waits for it. The probe has the same macros
// with a key under HKCU for HKLM, a folder beside it for Program Files, and "open" for "runas", so
// nothing here asks for anything. What it can't show is the request itself.
func TestTheInstallerTakesOverALegacyVersionInstalledForEveryone(t *testing.T) {
	p := newLegacyProbe(t)
	defaultFolder := filepath.Join(p.dir, "Dota 2 Recorder")
	const programFiles = `Program Files\Dota 2 Recorder`

	t.Run("in the folder 0.1.x's installer chose, started by its updater", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(programFiles, true)

		decided := p.run("--updated /S --force-run", 0)

		// This app is always installed for the one user, so it goes to the user's own folder.
		if decided["dir"] != defaultFolder || decided["code"] != "0" || decided["desktop"] != "1" {
			t.Errorf("decided %v, want the install in %s, 0.1.x removed and its Desktop shortcut noted", decided, defaultFolder)
		}
		// Started in place with no _?=, so it copied itself out and the copy did the work.
		want := []string{"/S /KEEP_APP_DATA /allusers --updated", "/S /KEEP_APP_DATA /allusers --updated _?=" + folder}
		if runs := p.uninstallerRuns(); !slices.Equal(runs, want) {
			t.Errorf("the uninstaller ran as %q, want %q", runs, want)
		}
		if exists(folder) {
			t.Error("the install for everyone is still there: the installer went on before its uninstaller was done")
		}
		if got := p.valueNames(p.machineKey); got != nil {
			t.Errorf("its key is still there: %q", got)
		}
		if exists(filepath.Join(p.dir, "public desktop", "Dota 2 Recorder.lnk")) {
			t.Error("its shortcut is still on the shared Desktop")
		}
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesKept) {
			t.Errorf("sign-in entries = %q, want %q", got, signInEntriesKept)
		}
	})

	t.Run("one for the user and one for everyone", func(t *testing.T) {
		p.reset()
		own := p.install("Dota 2 Recorder", defaultFolder, true, false)
		shared := p.installForEveryone(programFiles, true)

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != own || decided["code"] != "0" {
			t.Errorf("decided %v, want the install in %s and both removed", decided, own)
		}
		if exists(own) || exists(shared) {
			t.Errorf("still there: the user's own %v, the one for everyone %v", exists(own), exists(shared))
		}
		if runs := p.uninstallerRuns(); len(runs) != 3 || !strings.Contains(runs[0], "/currentuser") || !strings.Contains(runs[1], "/allusers") {
			t.Errorf("the uninstallers ran as %q, want the user's own first, then the one for everyone and its copy", runs)
		}
	})

	// Only an administrator can have put a program under Program Files. Anywhere else, what would
	// run with administrator rights could be something a user-level process left there.
	t.Run("in a folder someone chose is left installed", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(`Shared Apps\Dota 2 Recorder`, true)

		decided := p.run("--updated /S --force-run", 0)

		if decided["dir"] != defaultFolder || decided["machine"] != "" || decided["code"] != "0" {
			t.Errorf("decided %v, want to go on into %s without touching the other install", decided, defaultFolder)
		}
		if runs := p.uninstallerRuns(); runs != nil {
			t.Errorf("an uninstaller was started from a folder that isn't Program Files: %q", runs)
		}
		if !exists(filepath.Join(folder, p.appName)) || p.valueNames(p.machineKey) == nil {
			t.Error("the install in the chosen folder was changed")
		}
	})

	// A request that is turned down looks the same to the installer: the uninstaller never started.
	t.Run("an uninstaller that can't be started stops the install", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(programFiles, false)

		decided := p.run("--updated /S --force-run", 0)

		if decided["code"] != "-2" {
			t.Errorf("decided %v, want code -2", decided)
		}
		if !exists(filepath.Join(folder, p.appName)) || p.valueNames(p.machineKey) == nil {
			t.Error("an install that could not be removed was changed")
		}
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesUntouched) {
			t.Errorf("sign-in entries = %q, want them untouched: %q", got, signInEntriesUntouched)
		}
	})

	t.Run("an uninstaller that removes nothing stops the install once the wait is over", func(t *testing.T) {
		p.reset()
		folder := p.installForEveryone(programFiles, true)

		started := time.Now()
		decided := p.run("--updated /S --force-run", 99)

		if decided["code"] != "-3" {
			t.Errorf("decided %v, want code -3", decided)
		}
		if waited := time.Since(started); waited < 4*time.Second {
			t.Errorf("gave up after %v, before the five seconds the probe allows", waited)
		}
		if !exists(filepath.Join(folder, p.appName)) || p.valueNames(p.machineKey) == nil {
			t.Error("an install that could not be removed was changed")
		}
		if got := p.valueNames(p.runKey); !slices.Equal(got, signInEntriesUntouched) {
			t.Errorf("sign-in entries = %q, want them untouched: %q", got, signInEntriesUntouched)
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
		// An install made for everyone: electron-builder's key under HKLM, its default folder, and
		// the verb that asks for administrator rights.
		`!define LEGACY_MACHINE_ROOT HKLM`,
		`!define LEGACY_MACHINE_INSTALL_KEY "Software\${PRODUCT_GUID}"`,
		`!define LEGACY_MACHINE_DIR "$PROGRAMFILES64\Dota 2 Recorder"`,
		`!define LEGACY_MACHINE_DESKTOP_DIR "$DESKTOP"`,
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
	for _, own := range []string{"LEGACY_QUIT_WAIT", "LEGACY_CLOSE_WAIT", "LEGACY_MACHINE_WAIT"} {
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
		"!insertmacro CheckInstallDir",
		"!insertmacro ReadUpdateArgs",
		"!insertmacro StopRunningApp",
		"!insertmacro TakeOverLegacyInstall",
		"${If} $LegacyUninstallCode != 0",
		`Exec '"$INSTDIR\${LEGACY_EXE}"'`,
		`Exec '"${LEGACY_MACHINE_DIR}\${LEGACY_EXE}"'`,
		"SetErrorLevel 3",
		"Abort ",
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
}

// The package workflow builds the installer only for a tag, so nothing else would show a script that
// no longer compiles until a release was being cut. This compiles it, in a copy of the build tree
// with a few bytes standing in for the app, OBS and ffmpeg. The installer it makes is never run.
func TestTheInstallerScriptCompiles(t *testing.T) {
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
	copyFile := func(from, to string) {
		t.Helper()
		content, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range names {
		copyFile(name, filepath.Join(scripts, name))
	}
	copyFile(filepath.Join("..", "icon.ico"), filepath.Join(root, "build", "icon.ico"))
	for _, payload := range []string{
		`bin\dotarec.exe`,
		`build\windows\MicrosoftEdgeWebview2Setup.exe`,
		`build\obs\obs-portable\bin\64bit\obs64.exe`,
		`build\ffmpeg\ffmpeg.exe`,
		`build\ffmpeg\LICENSE`,
	} {
		path := filepath.Join(root, payload)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stand-in"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command(makensis, "-V2", "-DVERSION=0.0.1", "installer.nsi")
	cmd.Dir = scripts
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("installer.nsi doesn't compile: %v\n%s", err, out)
	}
	if strings.Contains(strings.ToLower(string(out)), "warning") {
		t.Errorf("installer.nsi compiles with warnings:\n%s", out)
	}
	if !exists(filepath.Join(root, "bin", "Dota-2-Recorder-Setup-0.0.1.exe")) {
		t.Errorf("makensis wrote no installer:\n%s", out)
	}
}
