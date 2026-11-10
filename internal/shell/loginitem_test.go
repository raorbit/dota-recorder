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

func TestTheLoginItemStartsTheAppHiddenFromAQuotedPath(t *testing.T) {
	key := &fakeRunKey{}

	if err := applyLoginItem(key, "Recorder", `C:\Program Files\Dota 2 Recorder\dotarec.exe`, true); err != nil {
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

	if err := applyLoginItem(key, "Recorder", `C:\new\dotarec.exe`, true); err != nil {
		t.Fatal(err)
	}

	if got := key.values["Recorder"]; !strings.Contains(got, `C:\new\dotarec.exe`) {
		t.Fatalf("command = %q", got)
	}
}

func TestDisablingRemovesOnlyTheAppsOwnEntry(t *testing.T) {
	key := &fakeRunKey{values: map[string]string{"Recorder": "x", "Something else": "y"}}

	if err := applyLoginItem(key, "Recorder", `C:\app\dotarec.exe`, false); err != nil {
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

	if err := applyLoginItem(&fakeRunKey{setErr: denied}, "Recorder", `C:\app\dotarec.exe`, true); !errors.Is(err, denied) {
		t.Fatalf("enable: err = %v", err)
	}
	if err := applyLoginItem(&fakeRunKey{deleteErr: denied}, "Recorder", `C:\app\dotarec.exe`, false); !errors.Is(err, denied) {
		t.Fatalf("disable: err = %v", err)
	}
}
