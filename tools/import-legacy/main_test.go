package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/legacy"
)

// runValue is a Run key holding, or not holding, this app's value.
type runValue struct {
	err error
}

func (r runValue) StringValue(root registry.Key, path, name string) (string, error) {
	if root != registry.CURRENT_USER || path != runKeyPath || name != appinfo.ProductName {
		return "", registry.ErrNotExist
	}
	if r.err != nil {
		return "", r.err
	}
	return `"C:\Users\someone\AppData\Local\Programs\dota-recorder-go\dotarec.exe" --hidden`, nil
}

// 0.1.x counts a drive's cap up to the drive's size and the Go app's folders add nothing, so raising
// retentionCapGb keeps the soak's recordings only while the recording drive can hold what the archive
// drives don't.
func TestTheMergeBackSaysWhetherRaisingTheCapKeepsEveryRecording(t *testing.T) {
	const gib = int64(1 << 30)
	// A 931 GB recording drive with a 900 GB cap and a 100 GB archive drive.
	budget := legacy.Budget{VideoDir: `D:\Dota2Rec`, ActiveBytes: 900 * gib, ArchiveBytes: 100 * gib, VideoDriveBytes: 931 * gib}
	cases := map[string]struct {
		stored int64
		want   []string
		not    []string
	}{
		"within the budget":           {stored: 990 * gib, want: []string{"deletes nothing"}, not: []string{"retentionCapGb"}},
		"over it, within the drive":   {stored: 1020 * gib, want: []string{"to 920 or more"}, not: []string{"-undo-merge-back"}},
		"over what the drive can add": {stored: 1060 * gib, want: []string{"can't make room", "931.0 GB", "-undo-merge-back", "star them"}, not: []string{"or more"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			advice := budgetAdvice(legacy.MergeResult{StoredBytes: c.stored, Budget: budget}, `C:\settings.json`)

			for _, want := range c.want {
				if !strings.Contains(advice, want) {
					t.Errorf("the advice doesn't say %q: %s", want, advice)
				}
			}
			for _, not := range c.not {
				if strings.Contains(advice, not) {
					t.Errorf("the advice says %q: %s", not, advice)
				}
			}
		})
	}
}

// Since the identity switch the app's data folder is 0.1.x's own. Run there, the import would replace
// the real library and the merge-back would look for the soak in the library it merges into, so the
// tool stops before it reads a flag's folder, and says which commit to run it from.
func TestTheToolStopsOnceTheAppKeepsItsLibraryInTheLegacyFolder(t *testing.T) {
	legacy := `C:\Users\someone\AppData\Roaming\dota-recorder`

	err := refuseOnceTheAppHasTheLegacyFolder(`c:\users\someone\appdata\roaming\DOTA-RECORDER\`, legacy)
	if err == nil {
		t.Fatal("the tool would run with the app's library in 0.1.x's folder")
	}
	for _, want := range []string{legacy, "fcaf846", "git worktree add", "-merge-back", "step 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal doesn't say %q: %v", want, err)
		}
	}

	if err := refuseOnceTheAppHasTheLegacyFolder(legacy+"-go", legacy); err != nil {
		t.Fatalf("refused a build with a folder of its own: %v", err)
	}
}

// This build's own folder is 0.1.x's, so every mode stops there, before anything is read or written,
// -from or not.
func TestEveryModeOfTheToolStopsInThisBuild(t *testing.T) {
	for _, args := range [][]string{nil, {"-replace"}, {"-merge-back"}, {"-undo-merge-back"}, {"-from", t.TempDir()}} {
		err := run(args)
		if err == nil || !strings.Contains(err.Error(), "fcaf846") {
			t.Errorf("run(%q) = %v, want the refusal naming fcaf846", args, err)
		}
	}
}

// The merge-back and its undo rewrite 0.1.x's database, so they wait until 0.1.x is closed. The app no
// longer names 0.1.x's executable anywhere, so the tool has to: electron-builder names the exe after
// the product, "Dota 2 Recorder".
func TestTheToolKnowsTheInstalledLegacyAppByItsExecutable(t *testing.T) {
	if legacyExecutable != "Dota 2 Recorder.exe" {
		t.Fatalf("legacyExecutable = %q, and 0.1.x installs as %q", legacyExecutable, "Dota 2 Recorder.exe")
	}
}

// The refusal is by executable name, whatever its letter case, and names what to quit and why. This
// test binary stands in for a running app.
func TestTheToolRefusesWhileAnAppItNamesIsRunning(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	running := strings.ToUpper(filepath.Base(self))

	err = refuseWhileRunning([]string{"dotarec-no-such-app.exe", running}, "Dota 2 Recorder", "the merge changes its library")
	if err == nil {
		t.Fatalf("no refusal while %s runs", running)
	}
	for _, want := range []string{running, "Quit Dota 2 Recorder from its tray icon", "the merge changes its library"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal doesn't say %q: %v", want, err)
		}
	}

	if err := refuseWhileRunning([]string{"dotarec-no-such-app.exe"}, "Dota 2 Recorder", "the merge changes its library"); err != nil {
		t.Fatalf("refused with none of the named apps running: %v", err)
	}
}

// The merge makes 0.1.x's library point at this app's files, so this app must not start again at the
// next sign-in and run its retention over them.
func TestTheMergeBackWaitsUntilThisAppNoLongerStartsAtSignIn(t *testing.T) {
	cases := map[string]struct {
		key     runValue
		refused bool
	}{
		"set to start at sign-in":          {runValue{}, true},
		"set, but not as a plain string":   {runValue{err: registry.ErrUnexpectedType}, true},
		"uninstalled or launch turned off": {runValue{err: registry.ErrNotExist}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := refuseWhileStartedAtSignIn(c.key)

			if c.refused != (err != nil) {
				t.Fatalf("err = %v, want refused %v", err, c.refused)
			}
			if c.refused && !strings.Contains(err.Error(), "Uninstall it first") {
				t.Errorf("the refusal doesn't say what to do: %v", err)
			}
		})
	}
}
