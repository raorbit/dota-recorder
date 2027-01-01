package core

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/bridge"
	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/settings"
)

func TestTheProblemNamesWhatKeepsAMatchFromRecording(t *testing.T) {
	cases := []struct {
		name                string
		match               *fsm.Unrecorded
		setupFailed, silent bool
		want                string
		wantMatchID         int64
	}{
		{name: "nothing wrong"},
		{name: "OBS never set up, with no match on", setupFailed: true},
		{name: "a match OBS won't start", match: &fsm.Unrecorded{Reason: fsm.OBSStartFailed, MatchID: 111}, want: "obsStartFailed", wantMatchID: 111},
		{name: "a match with no id yet", match: &fsm.Unrecorded{Reason: fsm.OBSNotReady}, want: "obsNotReady"},
		{name: "a match with OBS never set up", match: &fsm.Unrecorded{Reason: fsm.OBSNotConnected, MatchID: 111}, setupFailed: true, want: "obsSetupFailed", wantMatchID: 111},
		{name: "a Dota that sends nothing", silent: true, want: "noMatchData"},
	}
	for _, tc := range cases {
		got := recordingProblem(tc.match, tc.setupFailed, tc.silent)
		if tc.want == "" {
			if got != nil {
				t.Errorf("%s: problem = %+v, want none", tc.name, got)
			}
			continue
		}
		if got == nil || got.Reason != tc.want {
			t.Errorf("%s: problem = %+v, want %q", tc.name, got, tc.want)
			continue
		}
		var matchID int64
		if got.MatchID != nil {
			matchID = *got.MatchID
		}
		if matchID != tc.wantMatchID {
			t.Errorf("%s: match id = %d, want %d", tc.name, matchID, tc.wantMatchID)
		}
	}
}

func TestAnOBSThatCannotBeSetUpIsRemembered(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	config, err := settings.Load(filepath.Join(dir, "data"), filepath.Join(dir, "video"), logger)
	if err != nil {
		t.Fatal(err)
	}
	// A bundle to copy, and a file where its copy should go.
	bundled := filepath.Join(dir, "bundle", "bin", "64bit")
	if err := os.MkdirAll(bundled, 0o755); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(dir, "obs")
	for _, path := range []string{filepath.Join(bundled, "obs64.exe"), blocked} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	live := newLiveOBS(Options{OBSRoot: blocked, OBSSource: filepath.Join(dir, "bundle"), OBSVersion: "1"},
		config, clock.System(), bridge.NewHub(logger), nil, logger)

	cancelled, cancel := context.WithCancel(background)
	cancel()
	live.run(cancelled)

	if !live.setupFailed.Load() {
		t.Fatal("the failed setup left no mark")
	}
}

func TestALiveMatchWithoutOBSReachesTheStatus(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	config, err := settings.Load(filepath.Join(dir, "data"), filepath.Join(dir, "video"), logger)
	if err != nil {
		t.Fatal(err)
	}
	var now atomic.Int64
	clk := clock.New(now.Load, func() int64 { return now.Load() / 1e6 })
	live := newLiveOBS(Options{OBSRoot: filepath.Join(dir, "obs")}, config, clk, bridge.NewHub(logger), nil, logger)
	machine := fsm.New(fsm.Options{Recorder: live.controller, Settings: config, Clock: clk, Logger: logger})
	heartbeat := gsi.NewHeartbeat(clk)
	live.attach(machine, heartbeat)

	// Nothing connects to OBS here, so every start fails. The heartbeat is fed as well, or the status
	// would look for a real Dota on this PC.
	for second := range int64(40) {
		now.Store(second * 1e9)
		heartbeat.MarkAuthorized()
		machine.OnFrame(gsi.Frame{GameState: "DOTA_GAMERULES_STATE_HERO_SELECTION", MatchID: 111, MonotonicNanos: now.Load()})
		if second == 10 && live.problem() != nil {
			t.Fatal("told the user after ten seconds, which an OBS that is still starting can take")
		}
	}
	problem := live.problem()
	if problem == nil || problem.Reason != "obsNotConnected" || problem.MatchID == nil || *problem.MatchID != 111 {
		t.Fatalf("problem = %+v, want obsNotConnected for match 111", problem)
	}
}

// The account id the first frame saves is what a later run with an empty library knows it by.
func TestTheStatusRemembersThatDotaWasHeardInAnEarlierRun(t *testing.T) {
	dir := t.TempDir()
	c := startDryRun(t, dir)
	if c.Status().GSI.EverReceived {
		t.Fatal("heard from Dota before its first frame")
	}
	newReplay(t, c).post(frameOptions{gameState: "POST_GAME"})
	if !c.Status().GSI.EverReceived {
		t.Fatal("the frame left no mark")
	}
	c.Shutdown()

	if !startDryRun(t, dir).Status().GSI.EverReceived {
		t.Fatal("the next run forgot it")
	}
}
