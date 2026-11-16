package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/update"
)

func TestTheUpdateStateHasTheShapeTheWindowReads(t *testing.T) {
	cases := []struct {
		name  string
		state update.State
		want  string
	}{
		{"idle carries nothing else", update.State{Status: update.StatusIdle}, `{"status":"idle"}`},
		{"a download at zero percent still says so", update.State{Status: update.StatusDownloading, Version: "0.3.0", Percent: 0},
			`{"status":"downloading","version":"0.3.0","percent":0}`},
		{"a download part way", update.State{Status: update.StatusDownloading, Version: "0.3.0", Percent: 42},
			`{"status":"downloading","version":"0.3.0","percent":42}`},
		{"a staged update has no percent", update.State{Status: update.StatusDownloaded, Version: "0.3.0", Percent: 100, NotesURL: "https://example.test/notes"},
			`{"status":"downloaded","version":"0.3.0","notesUrl":"https://example.test/notes"}`},
		{"held back by a match", update.State{Status: update.StatusDownloaded, Version: "0.3.0", Recording: true},
			`{"status":"downloaded","version":"0.3.0","recording":true}`},
		{"held back by a recorder that isn't answering", update.State{Status: update.StatusAvailable, Version: "0.3.0", Unreachable: true},
			`{"status":"available","version":"0.3.0","unreachable":true}`},
		{"an error", update.State{Status: update.StatusError, Error: "checksum mismatch"}, `{"status":"error","error":"checksum mismatch"}`},
		{"a staged update whose installer wouldn't start", update.State{Status: update.StatusDownloaded, Version: "0.3.0", Error: "The installer wouldn't start."},
			`{"status":"downloaded","version":"0.3.0","error":"The installer wouldn't start."}`},
	}
	for _, tc := range cases {
		got, err := json.Marshal(toUpdateState(tc.state))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

func TestTheUpdateGateIsBusyUnlessTheRecorderAnswersAndIsDoingNothing(t *testing.T) {
	cases := []struct {
		name    string
		reading StatusReading
		ok      bool
		want    update.Busy
	}{
		{"idle", StatusReading{FSMState: "IDLE"}, true, update.NotBusy},
		{"armed", StatusReading{FSMState: "ARMED"}, true, update.BusyRecording},
		{"recording", StatusReading{FSMState: "RECORDING", Recording: true}, true, update.BusyRecording},
		{"stopping", StatusReading{FSMState: "STOPPING"}, true, update.BusyRecording},
		{"an output the machine lost track of", StatusReading{FSMState: "IDLE", Recording: true}, true, update.BusyRecording},
		{"no reading", StatusReading{}, false, update.BusyUnreachable},
		{"no reading, whatever it holds", StatusReading{FSMState: "IDLE"}, false, update.BusyUnreachable},
	}
	for _, tc := range cases {
		if got := UpdateBusy(tc.reading, tc.ok); got != tc.want {
			t.Errorf("%s: busy = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The unattended install replaces the app with nobody watching, so every doubt has to say no.
func TestAnUnattendedInstallNeedsTheAppIdleInTheTrayWithOBSUnwanted(t *testing.T) {
	inTray := &Shell{}
	idle := StatusReading{FSMState: "IDLE"}

	if !inTray.IdleForInstall(idle, true) {
		t.Fatal("idle in the tray with OBS unwanted was not idle enough")
	}
	if inTray.IdleForInstall(StatusReading{FSMState: "IDLE", OBSWanted: true}, true) {
		t.Fatal("installed with OBS wanted: Dota is open or a match just ended")
	}
	if inTray.IdleForInstall(StatusReading{FSMState: "RECORDING", Recording: true}, true) {
		t.Fatal("installed during a recording")
	}
	if inTray.IdleForInstall(idle, false) {
		t.Fatal("installed without a reading")
	}
	if inTray.IdleForInstall(StatusReading{FSMState: "IDLE", PendingDeletes: 1}, true) {
		t.Fatal("installed while the core still had a delete to do")
	}

	quitting := &Shell{}
	quitting.quitting.Store(true)
	if quitting.IdleForInstall(idle, true) || quitting.IdleInTray() {
		t.Fatal("installed while the app was already quitting")
	}
}

// A dry run that updated itself would come back as a normal run that records, so it never installs,
// and the update controls say why rather than claiming there is nothing new.
func TestADryRunNeverUpdatesAndSaysSo(t *testing.T) {
	dryRun := &Shell{dryRun: true}
	installer := filepath.Join(t.TempDir(), "Dota-2-Recorder-Go-Setup-9.9.9.exe")
	if err := os.WriteFile(installer, []byte("not run"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dryRun.InstallUpdate(installer); err == nil || !strings.Contains(err.Error(), "dry run") {
		t.Fatalf("a dry run went ahead with an install: err = %v", err)
	}

	host := &Host{shell: dryRun}
	for name, state := range map[string]UpdateState{"the state": host.GetUpdateState(), "a check": host.CheckForUpdates()} {
		if state.Status != string(update.StatusError) || !strings.Contains(state.Error, DryRunFlag) {
			t.Errorf("%s in a dry run reads %+v, which doesn't say a dry run never updates", name, state)
		}
	}
	if normal := (&Host{shell: &Shell{}}).GetUpdateState(); normal.Status != string(update.StatusIdle) || normal.DryRun {
		t.Errorf("a build without an updater that isn't a dry run reads %+v", normal)
	}
}

// The window has no other way to know it belongs to a dry run, and it has to say so where the user
// looks, not only in Settings: a dry run never records.
func TestTheWindowIsToldItBelongsToADryRun(t *testing.T) {
	state, err := json.Marshal((&Host{shell: &Shell{dryRun: true}}).GetUpdateState())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(state), `"dryRun":true`) {
		t.Errorf("a dry run's update state %s doesn't say it is one", state)
	}
	for name, normal := range map[string]UpdateState{
		"no updater": (&Host{shell: &Shell{}}).GetUpdateState(),
		"an updater": toUpdateState(update.State{Status: update.StatusError, Error: "boom"}),
	} {
		if got, _ := json.Marshal(normal); strings.Contains(string(got), "dryRun") {
			t.Errorf("%s: a run that records says %s", name, got)
		}
	}
}
