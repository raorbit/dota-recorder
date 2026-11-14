package shell

import (
	"errors"
	"strings"
	"testing"
)

// fakeRunKey stands in for the registry. No test touches the real Run key.
type fakeRunKey struct {
	values    map[string]string
	setErr    error
	deleteErr error
	deletes   []string
}

func (k *fakeRunKey) Set(name, command string) error {
	if k.setErr != nil {
		return k.setErr
	}
	if k.values == nil {
		k.values = map[string]string{}
	}
	k.values[name] = command
	return nil
}

func (k *fakeRunKey) Delete(name string) error {
	k.deletes = append(k.deletes, name)
	if k.deleteErr != nil {
		return k.deleteErr
	}
	delete(k.values, name)
	return nil
}

var (
	normalShell = &Shell{}
	dryRunShell = &Shell{dryRun: true}
)

func TestTheLoginItemStartsTheAppHiddenFromAQuotedPath(t *testing.T) {
	key := &fakeRunKey{}

	if err := applyLoginItem(key, "Recorder", normalShell.loginCommand(`C:\Program Files\Dota 2 Recorder\dotarec.exe`), true); err != nil {
		t.Fatal(err)
	}

	want := `"C:\Program Files\Dota 2 Recorder\dotarec.exe" --hidden`
	if got := key.values["Recorder"]; got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

// Running it again on every launch is what repoints an entry left by an older install path.
func TestEnablingAgainReplacesAStaleEntry(t *testing.T) {
	key := &fakeRunKey{values: map[string]string{"Recorder": `"D:\old\dotarec.exe" --hidden`}}

	if err := applyLoginItem(key, "Recorder", normalShell.loginCommand(`C:\new\dotarec.exe`), true); err != nil {
		t.Fatal(err)
	}

	if got := key.values["Recorder"]; !strings.Contains(got, `C:\new\dotarec.exe`) {
		t.Fatalf("command = %q", got)
	}
}

// The entry is rewritten at every launch, so it starts the app in the mode it last ran in: a dry run
// must not come back at the next sign-in as a run that records.
func TestADryRunSignsInAsADryRunAndANormalRunPutsItBack(t *testing.T) {
	const exe = `C:\Users\someone\AppData\Local\Programs\dota-recorder-go\dotarec.exe`
	key := &fakeRunKey{}

	if err := applyLoginItem(key, "Recorder", dryRunShell.loginCommand(exe), true); err != nil {
		t.Fatal(err)
	}
	if got, want := key.values["Recorder"], `"`+exe+`" --hidden --dry-run`; got != want {
		t.Fatalf("after a dry run, command = %q, want %q", got, want)
	}

	if err := applyLoginItem(key, "Recorder", normalShell.loginCommand(exe), true); err != nil {
		t.Fatal(err)
	}
	if got, want := key.values["Recorder"], `"`+exe+`" --hidden`; got != want {
		t.Fatalf("after a normal run, command = %q, want %q", got, want)
	}
}

func TestDisablingRemovesOnlyTheAppsOwnEntry(t *testing.T) {
	key := &fakeRunKey{values: map[string]string{"Recorder": "x", "Something else": "y"}}

	if err := applyLoginItem(key, "Recorder", normalShell.loginCommand(`C:\app\dotarec.exe`), false); err != nil {
		t.Fatal(err)
	}

	if _, still := key.values["Recorder"]; still {
		t.Fatal("the entry is still there")
	}
	if key.values["Something else"] != "y" || len(key.deletes) != 1 {
		t.Fatalf("values = %v, deletes = %v", key.values, key.deletes)
	}
}

func TestARegistryFailureIsReported(t *testing.T) {
	denied := errors.New("access is denied")

	command := normalShell.loginCommand(`C:\app\dotarec.exe`)
	if err := applyLoginItem(&fakeRunKey{setErr: denied}, "Recorder", command, true); !errors.Is(err, denied) {
		t.Fatalf("enable: err = %v", err)
	}
	if err := applyLoginItem(&fakeRunKey{deleteErr: denied}, "Recorder", command, false); !errors.Is(err, denied) {
		t.Fatalf("disable: err = %v", err)
	}
}
