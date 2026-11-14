package obs

import (
	"log/slog"
	"sync/atomic"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
)

// DryRun stands in for OBS when the app only observes matches. It reports a recorder that is always
// ready and records nothing, so GSI, the state machine and the journal all run for real while something
// else records the match. Two Game Captures on one Dota conflict, which is why observing can't touch
// OBS at all. Each match ends as a row with no video or thumbnail.
type DryRun struct {
	clock clock.Source
	log   *slog.Logger

	recording   atomic.Bool
	confirmedAt atomic.Int64
}

var (
	_ fsm.Recorder    = (*DryRun)(nil)
	_ fsm.Thumbnailer = (*DryRun)(nil)
)

// NewDryRun returns a stand-in with nothing recording.
func NewDryRun(clk clock.Source, logger *slog.Logger) *DryRun {
	return &DryRun{clock: clk, log: logger}
}

func (d *DryRun) EnsureConnected() bool { return true }
func (d *DryRun) IsReady() bool         { return true }
func (d *DryRun) IsRecording() bool     { return d.recording.Load() }
func (d *DryRun) IsRenderBroken() bool  { return false }
func (d *DryRun) AttachAudio()          {}
func (d *DryRun) DetachIdleAudio()      {}

// StartRecording confirms at once, standing in for OUTPUT_STARTED.
func (d *DryRun) StartRecording() error {
	d.confirmedAt.Store(d.clock.WallMillis())
	d.recording.Store(true)
	d.log.Info("obs: dry run, not recording this match")
	return nil
}

// StopRecording returns a blank path, because there is no file.
func (d *DryRun) StopRecording() (string, error) {
	d.recording.Store(false)
	return "", nil
}

// LastStoppedOutputPath is always blank.
func (d *DryRun) LastStoppedOutputPath() string { return "" }

// RecordConfirmedWallMillis is when the current match was "confirmed".
func (d *DryRun) RecordConfirmedWallMillis() (int64, bool) {
	at := d.confirmedAt.Load()
	return at, at != 0
}

// ProbeRecordStatus returns nil, which is "can't be asked", so nothing heals a recording that isn't
// being written.
func (d *DryRun) ProbeRecordStatus() *fsm.RecordOutputStatus { return nil }

// ConnectionEpoch never moves, because there is no connection to replace.
func (d *DryRun) ConnectionEpoch() uint64 { return 0 }

// CaptureCurrentScene takes no thumbnail.
func (d *DryRun) CaptureCurrentScene(string) (string, error) { return "", nil }
