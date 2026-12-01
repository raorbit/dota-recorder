package shell

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

// fakeRunKey stands in for the registry. No test touches the real Run key.
type fakeRunKey struct {
	values    map[string]string
	setErr    error
	deleteErr error
	hasErr    error
	deletes   []string
	// switchedOn lists the entries whose switch in Task Manager's list was taken away.
	switchedOn  []string
	switchOnErr error
}

func (k *fakeRunKey) SwitchOn(name string) error {
	if k.switchOnErr != nil {
		return k.switchOnErr
	}
	k.switchedOn = append(k.switchedOn, name)
	return nil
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

func (k *fakeRunKey) Has(name string) (bool, error) {
	if k.hasErr != nil {
		return false, k.hasErr
	}
	_, ok := k.values[name]
	return ok, nil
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
	const exe = `C:\Users\someone\AppData\Local\Programs\Dota 2 Recorder\dotarec.exe`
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

// The toggle shows what switchLoginItem returns, so it has to be what the Run key holds, not what was
// asked for.
func TestASwitchReportsWhatTheRunKeyHolds(t *testing.T) {
	denied := errors.New("access is denied")
	command := normalShell.loginCommand(`C:\app\dotarec.exe`)
	cases := []struct {
		name    string
		key     *fakeRunKey
		enabled bool
		want    bool
		wantErr bool
	}{
		{"turned on", &fakeRunKey{}, true, true, false},
		{"turned off", &fakeRunKey{values: map[string]string{"Recorder": "x"}}, false, false, false},
		{"an entry the key refused", &fakeRunKey{setErr: denied}, true, false, true},
		{"an entry the key refused to remove", &fakeRunKey{values: map[string]string{"Recorder": "x"}, deleteErr: denied}, false, true, true},
		{"a refused change on a key that can't be read either", &fakeRunKey{setErr: denied, hasErr: denied}, true, false, true},
	}
	for _, tc := range cases {
		got, err := switchLoginItem(tc.key, "Recorder", command, tc.enabled)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("%s: got %v, err %v; want %v, an error = %v", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

// A refused change isn't stored either, or the toggle would read On again after the window reloads.
func TestARefusedChangeLeavesThePreferenceAsTheRunKeyHasIt(t *testing.T) {
	prefs := update.NewPrefs(t.TempDir())
	s := &Shell{prefs: prefs, log: slog.New(slog.DiscardHandler)}

	if s.switchLaunchAtLogin(&fakeRunKey{setErr: errors.New("access is denied")}, `C:\app\dotarec.exe`, true) {
		t.Fatal("the toggle says On with nothing in the Run key")
	}
	if prefs.LaunchAtLogin() {
		t.Fatal("the stored preference says On with nothing in the Run key")
	}

	key := &fakeRunKey{}
	if !s.switchLaunchAtLogin(key, `C:\app\dotarec.exe`, true) || !prefs.LaunchAtLogin() || key.values[appinfo.ProductName] == "" {
		t.Fatalf("a change the key took isn't reported or stored: values %v", key.values)
	}
}

// Task Manager has a switch of its own for each sign-in entry, and Windows skips an entry whose
// switch is off. Someone who turns "start at sign-in" on in the app has to get an app that starts,
// so the app's toggle clears that switch. The launch that puts the entry right every time must not:
// it would undo, at every start, what the user set in Task Manager.
func TestTurningSignInOnInTheAppSwitchesItOnInTaskManagerToo(t *testing.T) {
	command := normalShell.loginCommand(`C:\app\dotarec.exe`)

	asked := &fakeRunKey{}
	if on, err := switchLoginItem(asked, "Recorder", command, true); !on || err != nil {
		t.Fatalf("turning it on: %v, %v", on, err)
	}
	if len(asked.switchedOn) != 1 || asked.switchedOn[0] != "Recorder" {
		t.Errorf("Task Manager's switch was cleared for %q, want the app's entry", asked.switchedOn)
	}

	atLaunch := &fakeRunKey{}
	if err := applyLoginItem(atLaunch, "Recorder", command, true); err != nil {
		t.Fatal(err)
	}
	if len(atLaunch.switchedOn) != 0 {
		t.Errorf("the launch cleared Task Manager's switch for %q, which is the user's to set", atLaunch.switchedOn)
	}

	turnedOff := &fakeRunKey{values: map[string]string{"Recorder": command}}
	if on, err := switchLoginItem(turnedOff, "Recorder", command, false); on || err != nil {
		t.Fatalf("turning it off: %v, %v", on, err)
	}
	if len(turnedOff.switchedOn) != 0 {
		t.Errorf("turning it off cleared Task Manager's switch for %q", turnedOff.switchedOn)
	}

	refused := &fakeRunKey{setErr: errors.New("access is denied")}
	if on, err := switchLoginItem(refused, "Recorder", command, true); on || err == nil {
		t.Fatalf("an entry the key refused: %v, %v", on, err)
	}
	if len(refused.switchedOn) != 0 {
		t.Errorf("the switch was cleared for an entry that was never written: %q", refused.switchedOn)
	}
}

// The entry is in the Run key then, so the toggle says On, and the failure is reported for the log.
func TestASwitchThatCannotBeClearedIsReportedWithTheEntryInPlace(t *testing.T) {
	key := &fakeRunKey{switchOnErr: errors.New("access is denied")}

	on, err := switchLoginItem(key, "Recorder", normalShell.loginCommand(`C:\app\dotarec.exe`), true)

	if !on || err == nil || key.values["Recorder"] == "" {
		t.Errorf("got %v, err %v, entry %q; want On, an error and the entry written", on, err, key.values["Recorder"])
	}
}
