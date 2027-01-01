package bridge

import (
	"math"
	"net/http"

	"github.com/raorbit/dota-recorder-go/internal/fsm"
)

// StatusSnapshot is the live state of the recorder, as GET /status returns it and every status frame
// carries it. It mirrors StatusSnapshot in frontend/src/api/client.ts.
type StatusSnapshot struct {
	GSI     GSIStatus     `json:"gsi"`
	OBS     OBSStatus     `json:"obs"`
	FSM     FSMStatus     `json:"fsm"`
	Storage StorageStatus `json:"storage"`
	// Deletes lists the deletes the core still has to do, so a window opened while one waits for the
	// maintenance lock marks its row too.
	Deletes PendingDeletes `json:"deletes"`
	// Problem is why Dota's matches aren't being recorded, null while nothing is wrong.
	Problem *Problem `json:"problem"`
}

// GSIStatus is the feed's liveness. LastFrameAgoMs is null until the first frame. EverReceived is
// whether Dota has ever sent this install a frame, in an earlier run too, so an empty library knows
// whether the setup still has to be done.
type GSIStatus struct {
	Connected      bool   `json:"connected"`
	LastFrameAgoMs *int64 `json:"lastFrameAgoMs"`
	EverReceived   bool   `json:"everReceived"`
}

const (
	// ProblemOBSSetupFailed means the app's own copy of OBS couldn't be set up at launch, so a live
	// match isn't being recorded. The other reasons for one are fsm.StartFailure's.
	ProblemOBSSetupFailed = "obsSetupFailed"
	// ProblemNoMatchData means Dota is running and has sent nothing.
	ProblemNoMatchData = "noMatchData"
)

// Problem says why nothing is being recorded while something should be. MatchID is the match going on
// without its recording, null when Dota hasn't given an id or the problem isn't a match's.
type Problem struct {
	Reason  string `json:"reason"`
	MatchID *int64 `json:"matchId"`
}

// OBSStatus is what's known about OBS. CaptureBlack stays set after the recording ends, until the next
// one arms, because the user only sees the app afterwards. Wanted separates OBS on standby from OBS
// that's failed to come up.
type OBSStatus struct {
	Connected    bool `json:"connected"`
	SceneActive  bool `json:"sceneActive"`
	Recording    bool `json:"recording"`
	CaptureBlack bool `json:"captureBlack"`
	Wanted       bool `json:"wanted"`
}

// FSMStatus is the state machine's state. ActiveMatchID is always null, as in 0.1.x: the renderer
// reads the state and never needed the id.
type FSMStatus struct {
	State         string `json:"state"`
	ActiveMatchID *int64 `json:"activeMatchId"`
}

// StorageStatus carries the latest low-disk observation, null while the drive is healthy. It's here as
// well as in a one-off frame so a window opened later still shows the banner.
type StorageStatus struct {
	LowDisk *LowDisk `json:"lowDisk"`
}

// LowDisk is one low-disk observation. ObservedAtMs tells a new observation from the same one reported
// again.
type LowDisk struct {
	FreeBytes      int64  `json:"freeBytes"`
	ThresholdBytes int64  `json:"thresholdBytes"`
	Message        string `json:"message"`
	ObservedAtMs   int64  `json:"observedAtMs"`
}

// GSIHealth is the part of the heartbeat the snapshot reads.
type GSIHealth interface {
	IsAlive() bool
	LastFrameAgoMillis() int64
}

// OBSHealth is the part of the OBS health the snapshot reads.
type OBSHealth interface {
	IsConnected() bool
	IsSceneActive() bool
	IsRecording() bool
	IsCaptureBlack() bool
}

// StateReader reads the state machine without taking its lock.
type StateReader interface {
	State() fsm.State
}

// StatusSources are what a snapshot is assembled from. It's the single source of truth for the status
// card: GET /status, the frame a new connection receives and every broadcast all go through Snapshot,
// so the views can't disagree.
type StatusSources struct {
	Heartbeat GSIHealth
	Health    OBSHealth
	Machine   StateReader
	// Wanted reports whether OBS should be running.
	Wanted func() bool
	// LowDisk returns the latest observation, or nil. Nil means no retention sweeper is running.
	LowDisk func() *LowDisk
	// Deletes lists the pending deletes (DeleteQueue.Pending). Nil reads as none.
	Deletes func() PendingDeletes
	// EverReceived reports whether Dota has ever sent a frame. Nil reads as never.
	EverReceived func() bool
	// Problem returns why matches aren't being recorded, or nil. A nil func reads as no problem.
	Problem func() *Problem
}

// Snapshot reads the current status.
func (s StatusSources) Snapshot() StatusSnapshot {
	var lastFrameAgo *int64
	if ago := s.Heartbeat.LastFrameAgoMillis(); ago != math.MaxInt64 {
		lastFrameAgo = &ago
	}
	var lowDisk *LowDisk
	if s.LowDisk != nil {
		lowDisk = s.LowDisk()
	}
	deletes := PendingDeletes{MatchIDs: []int64{}, ClipIDs: []int64{}}
	if s.Deletes != nil {
		deletes = s.Deletes()
	}
	var problem *Problem
	if s.Problem != nil {
		problem = s.Problem()
	}
	return StatusSnapshot{
		GSI: GSIStatus{
			Connected:      s.Heartbeat.IsAlive(),
			LastFrameAgoMs: lastFrameAgo,
			EverReceived:   s.EverReceived != nil && s.EverReceived(),
		},
		OBS: OBSStatus{
			Connected:    s.Health.IsConnected(),
			SceneActive:  s.Health.IsSceneActive(),
			Recording:    s.Health.IsRecording(),
			CaptureBlack: s.Health.IsCaptureBlack(),
			Wanted:       s.Wanted(),
		},
		FSM:     FSMStatus{State: s.Machine.State().String()},
		Storage: StorageStatus{LowDisk: lowDisk},
		Deletes: deletes,
		Problem: problem,
	}
}

func (s *Server) registerStatusRoutes() {
	s.route("GET /status", s.getStatus)
	s.route("POST /recording/stop", s.stopRecording)
	s.mux.HandleFunc("GET /ws", s.hub.serve)
}

func (s *Server) getStatus(w http.ResponseWriter, _ *http.Request) error {
	return writeJSON(w, http.StatusOK, s.hub.snapshot())
}

// Recorder is the part of the state machine the manual stop drives.
type Recorder interface {
	StateReader
	StopByUser()
	StopOrphanedRecording() bool
	// AutoEncoderFallbackFrom names the hardware encoder Auto swapped for x264 in this process, blank
	// for none, and DropAutoEncoderFallback undoes that swap: the settings page shows the one and an
	// encoder change does the other.
	AutoEncoderFallbackFrom() string
	DropAutoEncoderFallback()
}

// stopRecording cuts a recording short, and the rest of that match isn't recorded. It's also the way
// out of a match that never sends POST_GAME, ahead of the state machine's own menu timeout. It stops
// an output the machine has lost track of too, whose status card still says Recording and whose button
// has to work.
func (s *Server) stopRecording(w http.ResponseWriter, _ *http.Request) error {
	wasRecording := s.recorder.State() == fsm.StateRecording
	if wasRecording {
		s.log.Info("bridge: manual stop requested, finalizing the recording")
	}
	s.recorder.StopByUser()
	stoppedOrphan := s.recorder.StopOrphanedRecording()
	// Without this the card keeps saying Recording until the next five-second tick.
	s.hub.PublishStatus()
	return writeJSON(w, http.StatusOK, struct {
		WasRecording bool `json:"wasRecording"`
	}{wasRecording || stoppedOrphan})
}
