package windows_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Windows looks for a program named without a path in the installer's own folder, or the folder it
// works in, before the system's. A downloaded installer sits in Downloads, where any web page can
// leave a cmd.exe or a taskkill.exe, so everything the installer starts, and everything a cmd line it
// starts runs, has to be named by its full path.
//
// Every cmd it starts also has to be given /d before its /c. Without it cmd first runs the AutoRun
// commands in the registry, which anything the user runs can set in HKCU, and the firewall step's cmd
// runs elevated.
//
// The check reads Exec, ExecWait, ExecShell, ExecShellWait and nsExec::Exec, ExecToLog and
// ExecToStack, each on a line of its own or as the statement of a LogicLib one-liner (${IfThen},
// ${IfNotThen} or ${IfCmd}), with or without labels in front, and every command of a cmd /c (or /k)
// line. For ExecShell it checks the path of the file to open, not the program its type opens with,
// and lets a URL through, since Windows doesn't look a URL up on disk. It doesn't read a program
// started any other way: through a plugin, System::Call or a macro from outside these scripts. Nor
// does it read what a program other than cmd runs (a PowerShell command, say). A command run through
// cmd's call, start, if or for fails the check, since the check doesn't read it. So does a batch file
// (.cmd or .bat), however it is started: the check doesn't read the commands in it, and Windows runs
// one that an exec instruction starts in a cmd of its own, without /d.
//
// Anything the user runs can also set the user's environment variables, which the cmds the installer
// starts get. So a cmd line with a % in it fails, since cmd puts a %variable%'s value into the line
// before it reads it, and a & in that value adds a command, even inside quotes. So does an NSIS
// variable in a cmd line other than $SYSDIR and $WINDIR: NSIS fills it in as the installer runs, from
// places anything the user runs can set ($PLUGINSDIR and $TEMP from TEMP, $APPDATA and the like from
// the user's shell folders, $INSTDIR from the install folder), so it can bring a % into the line, and
// a register ($0, $R0) holds whatever the script put in it. So does a pipe into or out of one of cmd's
// own commands or a group, or into a command with an @ in front: cmd runs each of those in a cmd of
// its own, the program %COMSPEC% names.
//
// A ${NAME} that one of these scripts !defines is read as its value, the way NSIS fills it in before
// it reads the line, so a define can't hide a program or a % from the check. A define from elsewhere
// (LogicLib's, the makensis command line's) and a macro's parameter stay as written.
//
// 0.1.x's scripts/check-packaging-config.mjs holds its installer hooks to the same rules with the same
// reader, so a fix to one belongs in the other.
func TestTheInstallerStartsOnlyProgramsTheCheckCanVouchFor(t *testing.T) {
	scripts, err := filepath.Glob("*.ns[ih]")
	if err != nil {
		t.Fatal(err)
	}
	texts := make([]string, len(scripts))
	for i, name := range scripts {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		texts[i] = string(body)
	}
	// installer.nsi includes the .nsh files, so a define in one is filled in in the others.
	defines := definesIn(texts...)
	programs := 0
	for i, name := range scripts {
		found, problems := installerProblems(texts[i], defines)
		programs += found
		for _, p := range problems {
			t.Errorf("%s:%d %s", name, p.number, p.message())
		}
	}
	// The installer stops the app and edits the firewall, on install and on uninstall, so a check
	// that found fewer programs than that isn't reading the scripts.
	if programs < 4 {
		t.Fatalf("found only %d programs started across %v; is programsStarted still reading the scripts?", programs, scripts)
	}
}

// The reader and the rules are checked first, on scripts whose programs and problems are known, so a
// change that stops the reader seeing a program, or makes it see one that isn't there, fails here
// before it can pass or fail the real scripts.
func TestTheInstallerCheckReadsScriptsTheWayNSISAndCmdDo(t *testing.T) {
	readerCases := []struct {
		script string
		want   []string
	}{
		{`  nsExec::Exec 'cmd /c tasklist /FI "IMAGENAME eq x.exe" /NH | find /I "x.exe" >nul'`, []string{"cmd", "tasklist", "find"}},
		{`nsExec::Exec '"$SYSDIR\cmd.exe" /d /c ""$SYSDIR\tasklist.exe" /NH | "$SYSDIR\find.exe" /I "x.exe" >nul"'`,
			[]string{`$SYSDIR\cmd.exe`, `$SYSDIR\tasklist.exe`, `$SYSDIR\find.exe`}},
		{`nsExec::ExecToStack /TIMEOUT=5000 'taskkill /F /IM x.exe'`, []string{"taskkill"}},
		{`ExecShellWait "runas" "cmd.exe" '/c netsh a & netsh b' SW_HIDE`, []string{"cmd.exe", "netsh", "netsh"}},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /c ""$SYSDIR\netsh.exe" a name="b c" && netsh d"' SW_HIDE`,
			[]string{`$SYSDIR\cmd.exe`, `$SYSDIR\netsh.exe`, "netsh"}},
		{`ExecWait "$\"$SYSDIR\cmd.exe$\" /d /c $\"$SYSDIR\netsh.exe$\" a & netsh b"`,
			[]string{`$SYSDIR\cmd.exe`, `$SYSDIR\netsh.exe`, "netsh"}},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" \` + "\n" + `      '/d /c netsh a' SW_HIDE`,
			[]string{`$SYSDIR\cmd.exe`, "netsh"}},
		{`ExecShell /INVOKEIDLIST open "notepad.exe"`, []string{"notepad.exe"}},
		{`ExecWait '"$PLUGINSDIR\setup.exe" /silent'`, []string{`$PLUGINSDIR\setup.exe`}},
		{`Exec '"$INSTDIR\app.exe"'`, []string{`$INSTDIR\app.exe`}},
		{`Exec powershell.exe`, []string{"powershell.exe"}},
		{`; nsExec::Exec 'taskkill /F'`, nil},
		{`DetailPrint "Exec cmd"`, nil},
		// A comment can start after an instruction's first word too, with a ; or a #.
		{`ExecShell "open" ;"netsh.exe"`, nil},
		{`ExecShell "open" #"netsh.exe"`, nil},
		// cmd's escapes, redirections, groups and own commands (a quoted "ver" isn't one), where cmd
		// ends a name, and LogicLib's one-liners, whose statement can follow its ${|} with no space.
		{`ExecWait 'cmd /c echo a 2>&1 ^& b & (>nul netsh c) & @netsh d || "ver"'`, []string{"cmd", "netsh", "netsh", "ver"}},
		{`ExecWait 'cmd /c $SYSDIR\cmd.exe/d /c netsh>nul a ^& netsh,b'`, []string{"cmd", `$SYSDIR\cmd.exe`, "netsh", "netsh"}},
		{`${IfThen} ${isUpdated} ${|} ExecShellWait "runas" "cmd.exe" "/c netsh a" SW_HIDE ${|}`, []string{"cmd.exe", "netsh"}},
		{`${IfCmd} MessageBox MB_YESNO "Stop?" IDYES ${||}Exec "taskkill x"${|}`, []string{"taskkill"}},
	}
	for _, c := range readerCases {
		var got []string
		for _, s := range programsIn(c.script) {
			got = append(got, s.program)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("read %q\n as starting %q\n       want %q", c.script, got, c.want)
		}
	}

	// A bare name has to stay bare, and so does a program in a folder the user can write to, or in
	// one the installer neither filled nor is part of Windows: Program Files holds other people's
	// programs, and a register can hold anything.
	for _, bare := range []string{"cmd", "cmd.exe", `.\cmd.exe`, `$EXEDIR\cmd.exe`, `$CmdPath`, `$PROGRAMFILES\App\x.exe`, `$PROGRAMFILES64\App\x.exe`, `$LOCALAPPDATA\Programs\App\x.exe`, `$R0\x.exe`, `$SYSDIR`} {
		if hasFullPath(bare) {
			t.Errorf("%q passed as a full path", bare)
		}
	}
	for _, full := range []string{`$SYSDIR\cmd.exe`, `$PLUGINSDIR\x.exe`, `$sysdir\cmd.exe`, `$INSTDIR\x.exe`} {
		if !hasFullPath(full) {
			t.Errorf("%q did not pass as a full path", full)
		}
	}

	// cmd reads a /d after its /c as part of the command, so only one before it counts.
	autoRunCases := []struct {
		line   string
		givenD bool
	}{
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /c "x"' SW_HIDE`, true},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/S /D /C "x"' SW_HIDE`, true},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/c "x"' SW_HIDE`, false},
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/c /d "x"' SW_HIDE`, false},
	}
	for _, c := range autoRunCases {
		if s := programsIn(c.line)[0]; slices.Contains(s.switches, "/d") != c.givenD {
			t.Errorf("read %q\n as giving cmd the switches %q, want /d given = %v", c.line, s.switches, c.givenD)
		}
	}

	// Scripts the check must pass or fail, each with its problems as "line problem name".
	problemCases := []struct {
		script string
		want   []string
	}{
		// cmd syntax that starts nothing more: a redirection, a & in quotes or after a ^, cmd's own
		// commands, and a group with a redirection in it.
		{`ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /c ""$SYSDIR\netsh.exe" a name="x & y" b=c^&d >>"$WINDIR\Temp\fw.log" 2>&1"' SW_HIDE`, nil},
		{`ExecWait '"$SYSDIR\cmd.exe" /d /c ("$SYSDIR\netsh.exe" a & 2>"$WINDIR\Temp\fw log.txt" "$SYSDIR\netsh.exe" b & ver) 2>nul & exit /b 0 || ver >nul & @echo done'`, nil},
		// An NSIS variable in a cmd line that the installer fills in from a place the user can set,
		// or a register, but not $SYSDIR or $WINDIR, a $$, a compile-time ${...} or a language string.
		{`ExecWait '"$SYSDIR\cmd.exe" /d /c ""$SYSDIR\netsh.exe" a >>"$PLUGINSDIR\fw.log" & "$INSTDIR\x.exe" b $0 $$c ${PRODUCT} $(Note) "$PLUGINSDIR\d""'`,
			[]string{"1 nsis variable $PLUGINSDIR", "1 nsis variable $INSTDIR", "1 nsis variable $0"}},
		// The characters after one of cmd's own names that still leave it cmd's own command.
		{`ExecWait '"$SYSDIR\cmd.exe" /d /c echo( & echo:a & echo+a & echo[a & echo]a & echo/a & echo;a & echo,a & echo=a & ver>nul & ver<nul'`, nil},
		// A URL isn't looked up on disk, though a path on a drive is still a path. A comment isn't run,
		// nor is the line after a comment that ends in a backslash.
		{`ExecShell "open" "https://example.com/welcome"`, nil},
		{`ExecShell "open" "C:\Tools\x.exe"`, []string{`1 bare C:\Tools\x.exe`}},
		{strings.Join([]string{
			`/*`,
			`  ExecWait 'cmd /c netsh a'`,
			`*/`,
			`Exec /* "cmd" */ '"$INSTDIR\app.exe"' ; or cmd /c netsh`,
			`; a note \`,
			`ExecShellWait "runas" "cmd.exe" '/c netsh a' SW_HIDE`,
		}, "\n"), nil},
		// The firewall step's line before full paths and /d, and a bare name where one can hide: after
		// a ^, in quotes, behind a comment, and in a cmd the first one starts, which gets a & the first
		// one was given escaped.
		{`ExecShellWait "runas" "cmd.exe" '/c netsh a' SW_HIDE`, []string{"1 bare cmd.exe", "1 no /d cmd.exe", "1 bare netsh"}},
		{`ExecWait '"$SYSDIR\cmd.exe" /d /c ne^tsh a & "ver" & "$SYSDIR\cmd.exe" /d /c "$SYSDIR\netsh.exe" b ^& netsh c'`,
			[]string{"1 bare netsh", "1 bare ver", "1 bare netsh"}},
		{`/* was: cmd */ ExecWait '"$SYSDIR\cmd.exe" /d /c netsh a'`, []string{"1 bare netsh"}},
		// A /* in a # comment opens no comment of its own.
		{strings.Join([]string{`# was /* here`, `ExecShellWait "runas" "cmd.exe" '/c netsh a' SW_HIDE`}, "\n"),
			[]string{"2 bare cmd.exe", "2 no /d cmd.exe", "2 bare netsh"}},
		// cmd /k (or /K) runs its command as /c does, and a cmd with neither runs nothing this check
		// can read.
		{strings.Join([]string{
			`ExecWait '"$SYSDIR\cmd.exe" /d /k netsh a'`,
			`ExecWait '"$SYSDIR\cmd.exe" /S /D /K ""$SYSDIR\netsh.exe" b"'`,
			`Exec '"$SYSDIR\cmd.exe" /d'`,
		}, "\n"), []string{"1 bare netsh", `3 no /c $SYSDIR\cmd.exe`}},
		// One of cmd's own names with a . or \ after it, which cmd looks up as a file first.
		{`ExecWait '"$SYSDIR\cmd.exe" /d /c ver.exe & echo. done & echo\tools\fw.exe & cd..'`,
			[]string{"1 bare ver.exe", "1 bare echo.", `1 bare echo\tools\fw.exe`, "1 bare cd.."}},
		// A batch file, by any exec instruction or from a cmd line, in any case and with a dot after it.
		{strings.Join([]string{
			`ExecShellWait "runas" "$PLUGINSDIR\fw.cmd" "" SW_HIDE`,
			`ExecWait '"$INSTDIR\fw.BAT" a'`,
			`nsExec::ExecToLog '"$PLUGINSDIR\fw.cmd."'`,
			`ExecWait '"$SYSDIR\cmd.exe" /d /c ""$PLUGINSDIR\fw.cmd" & "$SYSDIR\netsh.exe" a"'`,
		}, "\n"), []string{
			`1 batch $PLUGINSDIR\fw.cmd`,
			`2 batch $INSTDIR\fw.BAT`,
			`3 batch $PLUGINSDIR\fw.cmd.`,
			`4 nsis variable $PLUGINSDIR`,
			`4 batch $PLUGINSDIR\fw.cmd`,
		}},
		// cmd's call, start, if and for run a command this check doesn't read.
		{`ExecWait '"$SYSDIR\cmd.exe" /d /c call x.cmd & start "" y & if exist z "$SYSDIR\netsh.exe" a & for %i in (a) do w'`,
			[]string{`1 variable $SYSDIR\cmd.exe`, "1 unread call", "1 unread start", "1 unread if", "1 unread for"}},
		// A % in a cmd line, where cmd puts in a variable's value first, even in quotes, and a %% is no
		// escape on a /c line. A nested cmd gets the line with the % in it too.
		{strings.Join([]string{
			`ExecWait '"$SYSDIR\cmd.exe" /d /c ""$SYSDIR\netsh.exe" a 2>"%TEMP%\fw log.txt""'`,
			`ExecWait '"$SYSDIR\cmd.exe" /d /c "$SYSDIR\cmd.exe" /d /c echo 100%%'`,
		}, "\n"), []string{`1 variable $SYSDIR\cmd.exe`, `2 variable $SYSDIR\cmd.exe`, `2 variable $SYSDIR\cmd.exe`}},
		// A pipe into or out of one of cmd's own commands or a group, or into a command with an @ in
		// front, but not one between programs (with an @ on the left, or redirections), nor a ||.
		{`ExecWait '"$SYSDIR\cmd.exe" /d /c echo y| "$SYSDIR\netsh.exe" a & "$SYSDIR\netsh.exe" b | ver & ("$SYSDIR\netsh.exe" c) 2>nul | "$SYSDIR\find.exe" d & "$SYSDIR\netsh.exe" e |("$SYSDIR\find.exe" f) & "$SYSDIR\netsh.exe" g | ,@"$SYSDIR\find.exe" h & @"$SYSDIR\netsh.exe" i 2>nul | 2>nul "$SYSDIR\find.exe" j || ver'`,
			[]string{"1 pipe echo y", "1 pipe ver", "1 pipe (...)", "1 pipe (...)", `1 pipe ,@"$SYSDIR\find.exe" h`}},
		// LogicLib's one-liners. A $\" stays escaped until the statement runs.
		{`${IfThen} ${isUpdated} ${|} ExecShellWait "runas" "cmd.exe" "/c netsh a" SW_HIDE ${|}`,
			[]string{"1 bare cmd.exe", "1 no /d cmd.exe", "1 bare netsh"}},
		{`${IfNotThen} ${Silent} ${|}nsExec::Exec "taskkill /F /IM x.exe"${|}`, []string{"1 bare taskkill"}},
		// A one-liner's name in any case.
		{strings.Join([]string{
			`${ifThen} $0 == 1 ${|} Exec "cmd /c netsh a" ${|}`,
			`${ifnotthen} $0 == 1 ${|} Exec "netsh b" ${|}`,
			`${ifCmd} MessageBox MB_YESNO "Stop?" IDYES ${||}Exec "taskkill x"${|}`,
		}, "\n"), []string{"1 bare cmd", "1 no /d cmd", "1 bare netsh", "2 bare netsh", "3 bare taskkill"}},
		// Labels in front of an instruction, of a one-liner and of a one-liner's statement.
		{strings.Join([]string{
			`open_fw: ExecShellWait "runas" "cmd.exe" '/c netsh a' SW_HIDE`,
			"a:\tb: Exec \"netsh b\"",
			`again: ${IfThen} $0 == 1 ${|} Exec "netsh c" ${|}`,
			`${IfThen} $0 == 1 ${|} again: Exec "netsh d" ${|}`,
			`done:`,
		}, "\n"), []string{"1 bare cmd.exe", "1 no /d cmd.exe", "1 bare netsh", "2 bare netsh", "3 bare netsh", "4 bare netsh"}},
		{`${IfThen} $0 == 1 ${|} ExecWait "$\"$SYSDIR\cmd.exe$\" /c $\"$SYSDIR\netsh.exe$\" a" ${|}`, []string{`1 no /d $SYSDIR\cmd.exe`}},
		{"${IfCmd} MessageBox MB_YESNO \"Stop it?\" IDYES ${||} ExecWait `\"$SYSDIR\\cmd.exe\" /d /c netsh a` ${|}", []string{"1 bare netsh"}},
		// A /* in quotes opens no comment. A line carried on past a backslash (with spaces after it,
		// the first time here) loses the next line's indent, even inside a name, and keeps its first
		// line's number. A document is looked up like a program.
		{strings.Join([]string{
			`ExecWait '"$SYSDIR\netsh.exe" /*'`,
			`ExecShellWait "runas" "$SYSDIR\cmd.exe" \  `,
			`    '/c "$SYSDIR\netsh.exe" a & net\`,
			`    sh b' SW_HIDE`,
			`ExecShell "open" "readme.txt"`,
		}, "\n"), []string{`2 no /d $SYSDIR\cmd.exe`, "2 bare netsh", "5 bare readme.txt"}},
		// A define is filled in, and so are the defines in it: a % or a bare name can't hide in one.
		// A ${...} that isn't a define of the script's own stays as written.
		{strings.Join([]string{
			`!define OWN_APP '/FI "USERNAME eq %USERNAME%"'`,
			`!define NETSH netsh`,
			`!define APP "x.exe"`,
			`!define RUN '"$SYSDIR\cmd.exe" /c ${APP}'`,
			`nsExec::Exec '"$SYSDIR\cmd.exe" /d /c ""$SYSDIR\tasklist.exe" ${OWN_APP}"'`,
			`ExecWait '"$SYSDIR\cmd.exe" /d /c ${NETSH} a & "$SYSDIR\netsh.exe" ${FORCE} ${NSISDIR}'`,
			`ExecWait '${RUN}'`,
		}, "\n"), []string{`5 variable $SYSDIR\cmd.exe`, "6 bare netsh", `7 no /d $SYSDIR\cmd.exe`, "7 bare x.exe"}},
	}
	for _, c := range problemCases {
		_, problems := installerProblems(c.script, definesIn(c.script))
		var got []string
		for _, p := range problems {
			got = append(got, fmt.Sprintf("%d %s %s", p.number, p.kind, p.name))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("found %q\n in %q\n want %q", got, c.script, c.want)
		}
	}
}

// programRoots are the folders a program may be named from: the system's and the ones the installer
// fills itself. $EXEDIR, the folder the installer was started from, is the one to keep away from.
// Program Files is not among them. Nothing the installer starts lives there: a 0.1.x installed for
// everyone is removed by a cmd from the system folder, not by its own uninstaller, whose work the
// check could not read (legacy-install.nsh).
var programRoots = []string{`$SYSDIR\`, `$WINDIR\`, `$INSTDIR\`, `$PLUGINSDIR\`}

// The one thing the installer asks administrator rights for is cmd from the system folder. Whatever
// else were started with "runas" would do its work where this check can't follow, with those rights.
func TestOnlyTheSystemsCmdIsStartedWithAdministratorRights(t *testing.T) {
	scripts, err := filepath.Glob("*.ns[ih]")
	if err != nil {
		t.Fatal(err)
	}
	texts := make([]string, len(scripts))
	for i, name := range scripts {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		texts[i] = string(body)
	}
	defines := definesIn(texts...)
	elevated := regexp.MustCompile(`(?i)^\s*ExecShell(Wait)?\s+"runas"\s+"([^"]*)"`)
	found := 0
	for i, name := range scripts {
		for number, line := range strings.Split(texts[i], "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), ";") {
				continue
			}
			started := elevated.FindStringSubmatch(withDefines(line, defines))
			if started == nil {
				if strings.Contains(strings.ToLower(withDefines(line, defines)), `"runas"`) && strings.Contains(strings.ToLower(line), "exec") {
					t.Errorf("%s:%d asks for administrator rights in a way this check can't read: %s", name, number+1, strings.TrimSpace(line))
				}
				continue
			}
			found++
			if !strings.EqualFold(started[2], `$SYSDIR\cmd.exe`) {
				t.Errorf("%s:%d starts %s with administrator rights, want only $SYSDIR\\cmd.exe", name, number+1, started[2])
			}
		}
	}
	// The firewall rule on install and on uninstall, and the removal of a 0.1.x made for everyone.
	if found != 3 {
		t.Errorf("found %d starts with administrator rights across %v, want 3", found, scripts)
	}
}

func hasFullPath(program string) bool {
	for _, root := range programRoots {
		if len(program) > len(root) && strings.EqualFold(program[:len(root)], root) {
			return true
		}
	}
	return false
}

// Windows runs a .cmd or .bat through cmd, even with dots or spaces after the name, which it drops.
var batchFile = regexp.MustCompile(`(?i)\.(bat|cmd)[. ]*$`)

// scriptLine is a line of script as NSIS reads it. NSIS carries a line that ends in a backslash
// (spaces after it don't count) on to the next one, without the next one's indent. number is the line
// it starts on.
type scriptLine struct {
	number int
	text   string
}

func scriptLines(text string) []scriptLine {
	var lines []scriptLine
	start, joined := 0, ""
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		part := strings.TrimRight(line, " \t")
		if start == 0 {
			start = i + 1
		} else {
			part = strings.TrimLeft(part, " \t")
		}
		if strings.HasSuffix(part, `\`) {
			joined += part[:len(part)-1]
			continue
		}
		lines = append(lines, scriptLine{start, joined + part})
		start, joined = 0, ""
	}
	if start != 0 {
		lines = append(lines, scriptLine{start, joined})
	}
	return lines
}

// LogicLib's one-liners: ${IfThen} a == b ${|} statement ${|}, ${IfNotThen} the same, and ${IfCmd}
// statement ${||} statement ${|}. ${|} stands for ' and ${||} for ' ', and ${IfCmd} ends in a ${|}
// of its own, so each statement is a word in quotes, which NSIS later runs as a line. NSIS doesn't
// mind the case of a ${name}.
var (
	oneLiner  = regexp.MustCompile(`(?i)^\$\{(IfThen|IfNotThen|IfCmd)\}$`)
	ifCmdName = regexp.MustCompile(`(?i)\$\{IfCmd\}`)
)

func withOneLinersQuoted(line string) string {
	line = ifCmdName.ReplaceAllStringFunc(line, func(name string) string { return name + " '" })
	line = strings.ReplaceAll(line, "${||}", "' '")
	return strings.ReplaceAll(line, "${|}", "'")
}

// nsisWords returns one line's words, without their quotes or comments. NSIS quotes a word with double
// quotes, single quotes or backticks, and $\" (or $\' or $\`) is a quote that doesn't end it; the word
// keeps it as written, since a one-liner's statement is only unescaped when it runs. A word that
// starts with ; or # comments out the rest of the line, and one that starts with /* everything up to
// the next */, even on a later line: comment carries that on from one line to the next.
func nsisWords(line string, comment *bool) []string {
	var words []string
	for i := 0; i < len(line); {
		switch {
		case *comment:
			end := strings.Index(line[i:], "*/")
			if end < 0 {
				return words
			}
			*comment = false
			i += end + 2
		case line[i] == ' ' || line[i] == '\t':
			i++
		case line[i] == ';' || line[i] == '#':
			return words
		case strings.HasPrefix(line[i:], "/*"):
			*comment = true
			i += 2
		default:
			var quote byte
			if strings.IndexByte("\"'`", line[i]) >= 0 {
				quote = line[i]
				i++
			}
			begin := i
			for i < len(line) && (quote == 0 && line[i] != ' ' && line[i] != '\t' || quote != 0 && line[i] != quote) {
				if strings.HasPrefix(line[i:], `$\`) && i+2 < len(line) && strings.IndexByte("\"'`", line[i+2]) >= 0 {
					i += 3
				} else {
					i++
				}
			}
			words = append(words, line[begin:i])
			if quote != 0 {
				i++ // past the closing quote
			}
		}
	}
	return words
}

// escapedQuote is $\" (or $\' or $\`), which NSIS hands an instruction as a plain quote.
var escapedQuote = regexp.MustCompile("\\$\\\\([\"'`])")

func unescaped(word string) string {
	return escapedQuote.ReplaceAllString(word, "$1")
}

// instruction is one instruction of a script: its words and the number of the line it starts on.
type instruction struct {
	number int
	words  []string
}

func scriptInstructions(text string, defines map[string]string) []instruction {
	comment := false
	var instructions []instruction
	for _, line := range scriptLines(text) {
		if words := nsisWords(withOneLinersQuoted(withDefines(line.text, defines)), &comment); len(words) > 0 {
			instructions = append(instructions, instruction{line.number, words})
		}
	}
	return instructions
}

// definesIn returns the value of each !define in the scripts, as written.
func definesIn(texts ...string) map[string]string {
	defines := map[string]string{}
	for _, text := range texts {
		for _, in := range scriptInstructions(text, nil) {
			if !strings.EqualFold(in.words[0], "!define") {
				continue
			}
			if args := withoutFlags(in.words[1:]); len(args) == 1 {
				defines[args[0]] = ""
			} else if len(args) > 1 {
				defines[args[0]] = args[1]
			}
		}
	}
	return defines
}

var defineReference = regexp.MustCompile(`\$\{([^{}]+)\}`)

// withDefines fills in each ${NAME} in a line that defines holds, and then the ones in what it filled
// in, as NSIS does before it reads the line.
func withDefines(line string, defines map[string]string) string {
	for range 10 {
		filled := defineReference.ReplaceAllStringFunc(line, func(reference string) string {
			if value, ok := defines[reference[2:len(reference)-1]]; ok {
				return value
			}
			return reference
		})
		if filled == line {
			break
		}
		line = filled
	}
	return line
}

// withoutFlags drops the options an instruction takes before its arguments, such as /TIMEOUT= or
// /INVOKEIDLIST.
func withoutFlags(args []string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "/") {
		args = args[1:]
	}
	return args
}

// withoutLabels drops a line's labels. NSIS takes each word at the start of a line that ends in a
// colon for a label, and reads the instruction after them.
func withoutLabels(words []string) []string {
	for len(words) > 0 && strings.HasSuffix(words[0], ":") {
		words = words[1:]
	}
	return words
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

// A URL (https:, mailto:, ms-settings: ...) opens in whatever handles it, so Windows doesn't look it up
// on disk. Its scheme has two letters or more, which keeps C:\ a path.
var urlScheme = regexp.MustCompile(`(?i)^[a-z][a-z\d+.-]+:`)

// start is one thing an instruction starts. Mostly that is a program, and for cmd it also holds the
// switches cmd is given up to its /c (or /k), lower-cased, and the command after it. A command run
// through cmd's call, start, if or for comes back as runs instead, and a side of a pipe that cmd runs
// in a cmd of its own as piped: the check can vouch for neither.
type start struct {
	program    string
	cmd        bool
	switches   []string
	hasCommand bool
	command    string
	runs       string
	piped      string
}

// programsIn returns everything a script starts.
func programsIn(text string) []start {
	var started []start
	for _, in := range scriptInstructions(text, definesIn(text)) {
		started = append(started, programsStarted(in.words)...)
	}
	return started
}

// programsStarted returns what one instruction starts: the program an exec instruction names and, when
// that is cmd, everything in the command it runs. A LogicLib one-liner starts what its statements
// start.
func programsStarted(words []string) []start {
	words = withoutLabels(words)
	if len(words) == 0 {
		return nil
	}
	if oneLiner.MatchString(words[0]) {
		var started []start
		for _, statement := range words[1:] {
			started = append(started, programsStarted(nsisWords(statement, new(bool)))...)
		}
		return started
	}
	args := make([]string, 0, len(words)-1)
	for _, word := range words[1:] {
		args = append(args, unescaped(word))
	}
	args = withoutFlags(args)
	switch strings.ToLower(words[0]) {
	case "exec", "execwait", "nsexec::exec", "nsexec::exectolog", "nsexec::exectostack":
		if len(args) == 0 {
			return nil
		}
		return withCmdCommands(splitCommandLine(args[0]))
	case "execshell", "execshellwait":
		// The verb, then the file, then its parameters.
		if len(args) < 2 || urlScheme.MatchString(args[1]) {
			return nil
		}
		parameters := ""
		if len(args) > 2 {
			parameters = args[2]
		}
		return withCmdCommands(args[1], parameters)
	}
	return nil
}

var (
	cmdName   = regexp.MustCompile(`(?i)^cmd(\.exe)?$`)
	atInFront = regexp.MustCompile(`^[\s,;=]*@`)
)

// withCmdCommands returns the program and, when it is cmd, everything the command after its /c (or
// /k) starts. cmd's switches come before that. A cmd with no /c or /k has no command.
func withCmdCommands(program, commandLine string) []start {
	if !cmdName.MatchString(program[strings.LastIndexAny(program, `\/`)+1:]) {
		return []start{{program: program}}
	}
	s := start{program: program, cmd: true}
	rest := strings.TrimSpace(commandLine)
	for !s.hasCommand && strings.HasPrefix(rest, "/") {
		option, after := splitCommandLine(rest)
		s.switches = append(s.switches, strings.ToLower(option))
		rest = strings.TrimSpace(after)
		if strings.EqualFold(option, "/c") || strings.EqualFold(option, "/k") {
			s.hasCommand, s.command = true, rest
		}
	}
	started := []start{s}
	if !s.hasCommand {
		return started
	}
	command := s.command
	// cmd drops the first and last quote of a command that starts with one.
	if last := strings.LastIndex(command, `"`); strings.HasPrefix(command, `"`) && last > 0 {
		command = command[1:last] + command[last+1:]
	}
	for _, c := range cmdCommands(command) {
		starts := cmdCommandStarts(c.text)
		// cmd runs a side of a pipe that is a group or one of its own commands, and the right side
		// when it starts with an @, in a cmd of its own.
		if (c.pipedIn || c.pipedOut) && (c.group || len(starts) == 0 || c.pipedIn && atInFront.MatchString(c.text)) {
			piped := strings.TrimSpace(c.text)
			if c.group {
				piped = "(...)"
			}
			started = append(started, start{piped: piped})
		}
		started = append(started, starts...)
	}
	return started
}

// cmdCommand is one command of a cmd line: its text, whether a pipe (a lone |) comes before it or
// after it, and whether a group ended just before it.
type cmdCommand struct {
	text              string
	pipedIn, pipedOut bool
	group             bool
}

var onlySeparators = regexp.MustCompile(`^[\s@,;=]*$`)

// cmdCommands returns the commands in a cmd command line. cmd splits it at each &, &&, | and || and
// around a group in parentheses, but not at one in quotes, after a ^ (an escape, which cmd drops), or
// in a redirection to a handle such as 2>&1. Each command comes back without its escapes, which is how
// a cmd it starts would get it. A group on a side of a pipe comes back as a command of its own as
// well, marked as the group, with nothing in it but the group's redirections.
func cmdCommands(line string) []cmdCommand {
	var (
		commands []cmdCommand
		command  string
		quoted   bool
		groups   int  // parentheses open around the command
		redirect bool // the last character was a > or <, so a & names a handle
		pipedIn  bool // a pipe comes before the command
		group    bool // a group ended just before the command
	)
	end := func(pipedOut bool) {
		commands = append(commands, cmdCommand{command, pipedIn, pipedOut, group})
		command, pipedIn, group = "", pipedOut, false
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		handle := redirect && c == '&'
		redirect = false
		switch {
		case c == '"' || quoted:
			if c == '"' {
				quoted = !quoted
			}
			command += line[i : i+1]
		case c == '^':
			if i++; i < len(line) {
				command += line[i : i+1]
			}
		case c == '&' && !handle || c == '|':
			pipe := c == '|' && (i+1 == len(line) || line[i+1] != '|')
			if i+1 < len(line) && line[i+1] == c {
				i++
			}
			end(pipe)
		case c == '(' && onlySeparators.MatchString(command):
			// Where a command's name would go, a ( opens a group.
			if pipedIn {
				group = true
				end(false)
			}
			groups++
			command = ""
		case c == ')' && groups > 0:
			groups--
			end(false)
			group = true
		default:
			redirect = c == '>' || c == '<'
			command += line[i : i+1]
		}
	}
	end(false)
	return commands
}

// cmd's own commands. cmd runs these itself rather than looking them up, so they need no path, but
// call, start, if and for run another command, which this check doesn't read.
var (
	cmdOwnCommands = strings.Fields(`assoc break cd chdir cls color copy date del dir dpath echo endlocal
		erase exit ftype goto keys md mkdir mklink move path pause popd prompt pushd rd rem ren rename
		rmdir set setlocal shift time title type ver verify vol`)
	cmdCommandRunners = []string{"call", "start", "if", "for"}
)

var (
	redirection = regexp.MustCompile(`^\d?(>>?|<)(\s*&\s*\d|\s*"[^"]*"?|\s*[^\s"<>]*)`)
	ownName     = regexp.MustCompile(`(?i)^([a-z]+)(?:$|[\s(;,=+\[\]:/<>])`)
)

// cmdCommandStarts returns what one command of a cmd line starts. cmd skips an @, and the separators ,
// ; and =, before a command, and a redirection can come first too. It takes a name for one of its own
// commands even with one of ( / : + [ ] < > straight after it (echo( prints a blank line), but not in
// quotes. With a . or \ after the name it first looks for a file of that whole name in the folder it
// works in, and runs that if there is one: ver.exe, echo\x.exe, even echo. when that folder holds
// files named echo and echo..exe. So this check reads such a word as a program.
func cmdCommandStarts(command string) []start {
	rest := command
	for {
		rest = strings.TrimLeft(rest, " \t\r\n\f\v@,;=")
		r := redirection.FindString(rest)
		if r == "" {
			break
		}
		rest = rest[len(r):]
	}
	if rest == "" {
		return nil
	}
	if m := ownName.FindStringSubmatch(rest); m != nil {
		own := strings.ToLower(m[1])
		if slices.Contains(cmdCommandRunners, own) {
			return []start{{runs: own}}
		}
		if slices.Contains(cmdOwnCommands, own) {
			return nil
		}
	}
	return withCmdCommands(splitCmdCommand(rest))
}

// splitCmdCommand returns a cmd command's program, unquoted, and the rest of the command. cmd ends a
// name that isn't in quotes at a space or at one of ; , = ( < > / after its first character.
func splitCmdCommand(command string) (program, rest string) {
	if strings.HasPrefix(command, `"`) {
		return splitCommandLine(command)
	}
	if end := strings.IndexAny(command[1:], " \t\r\n\f\v;,=(<>/"); end >= 0 {
		return command[:end+1], command[end+1:]
	}
	return command, ""
}

var (
	nsisVariable = regexp.MustCompile(`\$(\$|\\.|\{[^}]*\}|\([^)]*\)|[A-Za-z0-9_]+)`)
	variableName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

// nsisVariablesIn returns the NSIS variables a cmd line holds that the installer fills in as it runs,
// each once, less the two the system sets. $$ is a $, $\ starts an escape, ${...} is filled in when
// the script is compiled and $(...) from the script's own language strings.
func nsisVariablesIn(command string) []string {
	var variables []string
	for _, m := range nsisVariable.FindAllStringSubmatch(command, -1) {
		name := m[1]
		if !variableName.MatchString(name) || strings.EqualFold(name, "SYSDIR") || strings.EqualFold(name, "WINDIR") {
			continue
		}
		if !slices.Contains(variables, "$"+name) {
			variables = append(variables, "$"+name)
		}
	}
	return variables
}

// problem is a rule a script breaks: the line it is on, which rule, and the program (or cmd's own
// command, or NSIS variable) it is about.
type problem struct {
	number int
	kind   string
	name   string
}

// installerProblems returns how many programs a script starts and the rules it breaks, with defines
// filled in.
func installerProblems(text string, defines map[string]string) (programs int, problems []problem) {
	for _, in := range scriptInstructions(text, defines) {
		add := func(kind, name string) { problems = append(problems, problem{in.number, kind, name}) }
		for _, s := range programsStarted(in.words) {
			if s.runs != "" {
				add("unread", s.runs)
				continue
			}
			if s.piped != "" {
				add("pipe", s.piped)
				continue
			}
			programs++
			if !hasFullPath(s.program) {
				add("bare", s.program)
			}
			if batchFile.MatchString(s.program) {
				add("batch", s.program)
			}
			if s.cmd && !s.hasCommand {
				add("no /c", s.program)
			}
			if s.cmd && !slices.Contains(s.switches, "/d") {
				add("no /d", s.program)
			}
			if strings.Contains(s.command, "%") {
				add("variable", s.program)
			}
			for _, variable := range nsisVariablesIn(s.command) {
				add("nsis variable", variable)
			}
		}
	}
	return programs, problems
}

func (p problem) message() string {
	switch p.kind {
	case "bare":
		return fmt.Sprintf("starts %q without its full path, so Windows could start a copy left in the installer's folder or the folder it works in instead. Name it from %s.", p.name, strings.Join(programRoots, ", "))
	case "batch":
		return fmt.Sprintf(`starts the batch file %q, whose commands this check doesn't read, and which Windows runs in a cmd without /d when an exec instruction starts it. Run those commands through "$SYSDIR\cmd.exe" /d /c instead.`, p.name)
	case "no /c":
		return "starts cmd with no /c command this check can read, so it can't vouch for the programs that cmd runs."
	case "no /d":
		return "starts cmd without /d before its /c, so that cmd would first run the AutoRun commands in the registry, which anything the user runs can set, with its own rights (an administrator's, when elevated). Add /d."
	case "variable":
		return "starts cmd with a % in its command line. cmd puts a %variable%'s value, which anything the user runs can set, into the line before it reads it, so this check can't vouch for the programs the line runs. Leave % out of cmd lines."
	case "nsis variable":
		return fmt.Sprintf("puts %s into a cmd line. NSIS fills it in as the installer runs, from a place anything the user runs can set, so it can bring a %% into the line, which cmd fills in before it reads it. Use only $SYSDIR and $WINDIR in cmd lines.", p.name)
	case "pipe":
		return fmt.Sprintf("pipes into or out of %q, which cmd runs in a cmd of its own: the program %%COMSPEC%% names, which anything the user runs can set. Pipe only between programs named by their full path, with no @ in front of one on the right of a pipe.", p.name)
	case "unread":
		return fmt.Sprintf("runs a command through cmd's %s, which this check doesn't read, so it can't vouch for the program that command starts. Start that program as a command of its own.", p.name)
	}
	return p.kind + " " + p.name
}
