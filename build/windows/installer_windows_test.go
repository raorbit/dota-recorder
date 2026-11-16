// Package windows_test checks the parts of the installer that can be run without installing anything.
package windows_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// Windows looks for a program named without a path in the installer's own folder first. A downloaded
// installer sits in Downloads, where any web page can leave a taskkill.exe, so everything the
// installer starts, and everything a cmd line it starts runs, has to be named by its full path.
//
// Every cmd it starts also has to be given /d before its /c. Without it cmd first runs the AutoRun
// commands in the registry, which anything the user runs can set in HKCU, and the firewall step's cmd
// runs elevated.
func TestTheInstallerStartsNoProgramByABareName(t *testing.T) {
	scripts, err := filepath.Glob("*.ns[ih]")
	if err != nil {
		t.Fatal(err)
	}
	started := 0
	for _, name := range scripts {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n") {
			for _, s := range programsStarted(line) {
				started++
				if !hasFullPath(s.program) {
					t.Errorf("%s:%d starts %q without its full path", name, i+1, s.program)
				}
				if s.cmd && !s.hasCommand {
					t.Errorf("%s:%d starts cmd with no /c command the check can read, so it can't vouch for what that cmd runs", name, i+1)
				}
				if s.cmd && !slices.Contains(s.switches, "/d") {
					t.Errorf("%s:%d starts cmd without /d before its /c, so that cmd would first run the AutoRun commands anything the user runs can set", name, i+1)
				}
			}
		}
	}
	// The installer stops the app and edits the firewall, so a check that found nothing is broken.
	if started < 4 {
		t.Fatalf("found only %d programs started across %v; is programsStarted still reading the scripts?", started, scripts)
	}
}

func TestTheBareNameCheckReadsEveryWayOfStartingAProgram(t *testing.T) {
	cases := []struct {
		line string
		want []string
	}{
		{`  nsExec::Exec 'cmd /c tasklist /FI "IMAGENAME eq x.exe" /NH | find /I "x.exe" >nul'`, []string{"cmd", "tasklist", "find"}},
		{`nsExec::Exec '"$SYSDIR\cmd.exe" /d /c ""$SYSDIR\tasklist.exe" /NH | "$SYSDIR\find.exe" /I "x.exe" >nul"'`,
			[]string{`$SYSDIR\cmd.exe`, `$SYSDIR\tasklist.exe`, `$SYSDIR\find.exe`}},
		{`nsExec::ExecToStack /TIMEOUT=5000 'taskkill /F /IM x.exe'`, []string{"taskkill"}},
		{`ExecShellWait "runas" "cmd.exe" '/c netsh a & netsh b' SW_HIDE`, []string{"cmd.exe", "netsh", "netsh"}},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /c ""$SYSDIR\netsh.exe" a name="b c" && netsh d"' SW_HIDE`,
			[]string{`$SYSDIR\cmd.exe`, `$SYSDIR\netsh.exe`, "netsh"}},
		// cmd /k (or /K) runs its command as /c does, whatever switches come before it.
		{`ExecWait '"$SYSDIR\cmd.exe" /S /D /K ""$SYSDIR\netsh.exe" a & netsh b"'`,
			[]string{`$SYSDIR\cmd.exe`, `$SYSDIR\netsh.exe`, "netsh"}},
		{`ExecShell /INVOKEIDLIST open "notepad.exe"`, []string{"notepad.exe"}},
		{`ExecWait '"$PLUGINSDIR\setup.exe" /silent'`, []string{`$PLUGINSDIR\setup.exe`}},
		{`Exec '"$INSTDIR\app.exe"'`, []string{`$INSTDIR\app.exe`}},
		{`Exec powershell.exe`, []string{"powershell.exe"}},
		{`; nsExec::Exec 'taskkill /F'`, nil},
		{`DetailPrint "Exec cmd"`, nil},
	}
	for _, c := range cases {
		var got []string
		for _, s := range programsStarted(c.line) {
			got = append(got, s.program)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s\n got %q\nwant %q", c.line, got, c.want)
		}
	}
	for _, bare := range []string{"cmd", "cmd.exe", `.\cmd.exe`, `$EXEDIR\cmd.exe`, `$CmdPath`} {
		if hasFullPath(bare) {
			t.Errorf("%q passed as a full path", bare)
		}
	}
	// cmd reads a /d after its /c as part of the command, so only one before it counts.
	autoRun := []struct {
		line   string
		givenD bool
	}{
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /c "x"' SW_HIDE`, true},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/S /D /C "x"' SW_HIDE`, true},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/c "x"' SW_HIDE`, false},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/c /d "x"' SW_HIDE`, false},
	}
	for _, c := range autoRun {
		s := programsStarted(c.line)[0]
		if !s.cmd || !s.hasCommand || slices.Contains(s.switches, "/d") != c.givenD {
			t.Errorf("%s\n read as cmd=%v with switches %q and a command=%v, want /d given=%v", c.line, s.cmd, s.switches, s.hasCommand, c.givenD)
		}
	}
	if s := programsStarted(`Exec '"$SYSDIR\cmd.exe" /d'`)[0]; !s.cmd || s.hasCommand {
		t.Errorf("a cmd with no /c read as cmd=%v with a command=%v", s.cmd, s.hasCommand)
	}
}

// start is one program a line of script starts. For cmd it also holds the switches cmd is given up to
// its /c (or /k), lower-cased, and whether it was given one.
type start struct {
	program    string
	cmd        bool
	switches   []string
	hasCommand bool
}

// programsStarted returns the programs one line of NSIS script starts: the one an exec instruction
// names and, when that is cmd, each one in the line cmd is given.
func programsStarted(line string) []start {
	args := nsisArgs(line)
	if len(args) == 0 {
		return nil
	}
	instruction := strings.ToLower(args[0])
	args = withoutFlags(args[1:])
	var program, cmdLine string
	switch instruction {
	case "exec", "execwait", "nsexec::exec", "nsexec::exectolog", "nsexec::exectostack":
		if len(args) == 0 {
			return nil
		}
		program, cmdLine = splitCommandLine(args[0])
	case "execshell", "execshellwait":
		// The verb, then the file, then its parameters.
		if len(args) < 2 {
			return nil
		}
		program = args[1]
		if len(args) > 2 {
			cmdLine = args[2]
		}
	default:
		return nil
	}
	return withCmdCommands(program, cmdLine)
}

// withCmdCommands returns the program and, when it is cmd, each program in the command cmd is given
// after the switches that come before its /c (or /k).
func withCmdCommands(program, cmdLine string) []start {
	if base := strings.ToLower(program[strings.LastIndexAny(program, `\/`)+1:]); base != "cmd" && base != "cmd.exe" {
		return []start{{program: program}}
	}
	s := start{program: program, cmd: true}
	rest := strings.TrimSpace(cmdLine)
	for !s.hasCommand && strings.HasPrefix(rest, "/") {
		option, after := splitCommandLine(rest)
		s.switches = append(s.switches, strings.ToLower(option))
		rest = strings.TrimSpace(after)
		s.hasCommand = strings.EqualFold(option, "/c") || strings.EqualFold(option, "/k")
	}
	programs := []start{s}
	if !s.hasCommand {
		return programs
	}
	// cmd strips the first and last quote of a line that starts with one.
	if strings.HasPrefix(rest, `"`) {
		if last := strings.LastIndex(rest, `"`); last > 0 {
			rest = rest[1:last] + rest[last+1:]
		}
	}
	for _, command := range strings.FieldsFunc(rest, func(r rune) bool { return r == '&' || r == '|' }) {
		if command = strings.TrimSpace(command); command != "" {
			name, _ := splitCommandLine(command)
			programs = append(programs, start{program: name})
		}
	}
	return programs
}

// nsisArgs splits a line of script into the instruction and its arguments, unquoting each. NSIS
// quotes with double quotes, single quotes or backticks. A comment line has none.
func nsisArgs(line string) []string {
	var args []string
	for rest := strings.TrimSpace(line); rest != ""; rest = strings.TrimSpace(rest) {
		if len(args) == 0 && (rest[0] == ';' || rest[0] == '#') {
			return nil
		}
		if quote := rest[0]; quote == '"' || quote == '\'' || quote == '`' {
			end := strings.IndexByte(rest[1:], quote)
			if end < 0 {
				return append(args, rest[1:])
			}
			args = append(args, rest[1:end+1])
			rest = rest[end+2:]
			continue
		}
		end := strings.IndexAny(rest, " \t")
		if end < 0 {
			return append(args, rest)
		}
		args = append(args, rest[:end])
		rest = rest[end:]
	}
	return args
}

// withoutFlags drops the leading options an instruction takes, such as /TIMEOUT= or /INVOKEIDLIST.
func withoutFlags(args []string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "/") {
		args = args[1:]
	}
	return args
}

// splitCommandLine returns a Windows command line's program, unquoted, and the rest of the line.
func splitCommandLine(line string) (program, rest string) {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, `"`) {
		if end := strings.IndexByte(line[1:], '"'); end >= 0 {
			return line[1 : end+1], line[end+2:]
		}
		return line[1:], ""
	}
	if end := strings.IndexAny(line, " \t"); end >= 0 {
		return line[:end], line[end:]
	}
	return line, ""
}

// hasFullPath reports whether a program is named from a folder only the user or the system can write
// to. $EXEDIR is the folder the installer was started from, which is the problem.
func hasFullPath(program string) bool {
	for _, root := range []string{`$SYSDIR\`, `$WINDIR\`, `$INSTDIR\`, `$PLUGINSDIR\`} {
		if len(program) > len(root) && strings.EqualFold(program[:len(root)], root) {
			return true
		}
	}
	return false
}
