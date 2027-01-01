package bridge

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/fsm"
)

type statusHeartbeat struct {
	alive bool
	ago   int64
}

func (h statusHeartbeat) IsAlive() bool             { return h.alive }
func (h statusHeartbeat) LastFrameAgoMillis() int64 { return h.ago }

type statusHealth struct {
	connected, sceneActive, recording, captureBlack bool
}

func (h statusHealth) IsConnected() bool    { return h.connected }
func (h statusHealth) IsSceneActive() bool  { return h.sceneActive }
func (h statusHealth) IsRecording() bool    { return h.recording }
func (h statusHealth) IsCaptureBlack() bool { return h.captureBlack }

type statusMachine fsm.State

func (m statusMachine) State() fsm.State { return fsm.State(m) }

func statusSources() StatusSources {
	return StatusSources{
		Heartbeat: statusHeartbeat{ago: math.MaxInt64},
		Health:    statusHealth{},
		Machine:   statusMachine(fsm.StateIdle),
		Wanted:    func() bool { return false },
	}
}

func TestTheSnapshotReadsEverySource(t *testing.T) {
	sources := StatusSources{
		Heartbeat: statusHeartbeat{alive: true, ago: 120},
		Health:    statusHealth{connected: true, sceneActive: true, recording: true, captureBlack: true},
		Machine:   statusMachine(fsm.StateRecording),
		Wanted:    func() bool { return true },
	}

	got := sources.Snapshot()

	if !got.GSI.Connected || got.GSI.LastFrameAgoMs == nil || *got.GSI.LastFrameAgoMs != 120 {
		t.Fatalf("gsi = %+v", got.GSI)
	}
	want := OBSStatus{Connected: true, SceneActive: true, Recording: true, CaptureBlack: true, Wanted: true}
	if got.OBS != want {
		t.Fatalf("obs = %+v, want %+v", got.OBS, want)
	}
	if got.FSM.State != "RECORDING" || got.FSM.ActiveMatchID != nil {
		t.Fatalf("fsm = %+v", got.FSM)
	}
}

// Before the first frame the heartbeat's age is a sentinel, which means nothing to the UI.
func TestTheFrameAgeIsNullUntilTheFirstFrame(t *testing.T) {
	got := statusSources().Snapshot()

	if got.GSI.Connected || got.GSI.LastFrameAgoMs != nil {
		t.Fatalf("gsi = %+v, want disconnected with no frame age", got.GSI)
	}
}

func TestStorageIsHealthyUntilALowDiskObservation(t *testing.T) {
	var current *LowDisk
	sources := statusSources()
	sources.LowDisk = func() *LowDisk { return current }

	if got := sources.Snapshot().Storage.LowDisk; got != nil {
		t.Fatalf("lowDisk = %+v before any observation", got)
	}
	current = &LowDisk{FreeBytes: 1 << 30, ThresholdBytes: 5 << 30, Message: "Low disk space", ObservedAtMs: 1_000}
	if got := sources.Snapshot().Storage.LowDisk; got == nil || *got != *current {
		t.Fatalf("lowDisk = %+v, want %+v", got, current)
	}
	current = nil
	if got := sources.Snapshot().Storage.LowDisk; got != nil {
		t.Fatalf("lowDisk = %+v after the drive recovered", got)
	}
}

// The renderer's parser and the shell's both rely on the key being there with an explicit null.
func TestStorageSerializesWithAnExplicitNullWhileHealthy(t *testing.T) {
	sources := statusSources()
	healthy, err := json.Marshal(sources.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(healthy), `"storage":{"lowDisk":null}`) {
		t.Fatalf("healthy snapshot = %s", healthy)
	}

	sources.LowDisk = func() *LowDisk {
		return &LowDisk{FreeBytes: 42, ThresholdBytes: 5 << 30, Message: "Low disk space", ObservedAtMs: 7}
	}
	low, err := json.Marshal(sources.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"freeBytes":42`, `"thresholdBytes":5368709120`, `"message":"Low disk space"`, `"observedAtMs":7`} {
		if !strings.Contains(string(low), want) {
			t.Fatalf("low-disk snapshot %s lacks %s", low, want)
		}
	}
}

// Every key is always present, so the renderer's guard never drops a frame over a missing field.
func TestTheSnapshotShapeIsStable(t *testing.T) {
	encoded, err := json.Marshal(statusSources().Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"gsi":{"connected":false,"lastFrameAgoMs":null,"everReceived":false},` +
		`"obs":{"connected":false,"sceneActive":false,"recording":false,"captureBlack":false,"wanted":false},` +
		`"fsm":{"state":"IDLE","activeMatchId":null},` +
		`"storage":{"lowDisk":null},` +
		`"deletes":{"matchIds":[],"clipIds":[]},` +
		`"problem":null}`
	if string(encoded) != want {
		t.Fatalf("snapshot = %s\nwant       %s", encoded, want)
	}
}

func TestTheSnapshotCarriesTheProblemAndWhetherDotaWasEverHeard(t *testing.T) {
	sources := statusSources()
	matchID := int64(111)
	sources.Problem = func() *Problem { return &Problem{Reason: ProblemOBSSetupFailed, MatchID: &matchID} }
	sources.EverReceived = func() bool { return true }

	encoded, err := json.Marshal(sources.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"everReceived":true`, `"problem":{"reason":"obsSetupFailed","matchId":111}`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("snapshot %s lacks %s", encoded, want)
		}
	}
}

// A window opened while a delete waits for the maintenance lock marks that row from this list.
func TestTheSnapshotListsThePendingDeletes(t *testing.T) {
	sources := statusSources()
	sources.Deletes = func() PendingDeletes {
		return PendingDeletes{MatchIDs: []int64{7, 3}, ClipIDs: []int64{12}}
	}

	encoded, err := json.Marshal(sources.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if want := `"deletes":{"matchIds":[7,3],"clipIds":[12]}`; !strings.Contains(string(encoded), want) {
		t.Fatalf("snapshot %s lacks %s", encoded, want)
	}
}

func TestStatusRouteReturnsTheSameSnapshotTheSocketSends(t *testing.T) {
	f := newFixture(t)
	f.status.Store(&StatusSnapshot{
		GSI: GSIStatus{Connected: true, LastFrameAgoMs: ptr(int64(40))},
		OBS: OBSStatus{Connected: true, Wanted: true},
		FSM: FSMStatus{State: "ARMED"},
	})

	rec := f.get("/status")

	wantStatus(t, rec, http.StatusOK)
	got := decode[StatusSnapshot](t, rec)
	if !got.GSI.Connected || got.GSI.LastFrameAgoMs == nil || *got.GSI.LastFrameAgoMs != 40 || !got.OBS.Wanted || got.FSM.State != "ARMED" {
		t.Fatalf("status = %+v", got)
	}
}

type statusStopResult struct {
	WasRecording bool `json:"wasRecording"`
}

// The stop always force-finalizes, which is a no-op off RECORDING, and always pushes a fresh status
// frame. Its flag only tells the UI whether there was anything to stop.
func TestManualStop(t *testing.T) {
	cases := []struct {
		name          string
		state         fsm.State
		orphanRunning bool
		want          bool
	}{
		{"while recording it finalizes and reports a stop", fsm.StateRecording, false, true},
		{"while idle it still finalizes and reports nothing to stop", fsm.StateIdle, false, false},
		// A finalize whose stop failed leaves the machine idle and OBS writing. The status card still
		// says Recording then, so its button has to stop that output and say so.
		{"an output the machine lost track of is stopped and reported", fsm.StateIdle, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.recorder.setState(tc.state)
			f.recorder.orphanRunning = tc.orphanRunning
			client := hubDial(t, hubServer(t, f))
			client.mustRead()
			hubWaitForSessions(t, f.hub, 1)

			rec := f.do(http.MethodPost, "/recording/stop", nil)

			wantStatus(t, rec, http.StatusOK)
			if got := decode[statusStopResult](t, rec).WasRecording; got != tc.want {
				t.Fatalf("wasRecording = %v, want %v", got, tc.want)
			}
			if f.recorder.finalizes != 1 || f.recorder.orphanStops != 1 {
				t.Fatalf("finalizes = %d, orphan stops = %d, want one of each", f.recorder.finalizes, f.recorder.orphanStops)
			}
			if frame := client.mustRead(); frame.Type != "status" {
				t.Fatalf("frame after the stop = %q, want a fresh status", frame.Type)
			}
		})
	}
}
