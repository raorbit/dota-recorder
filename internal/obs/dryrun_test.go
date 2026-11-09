package obs

import (
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/clock"
)

func TestADryRunIsAlwaysReadyAndRecordsNothing(t *testing.T) {
	d := NewDryRun(clock.New(func() int64 { return 0 }, func() int64 { return 5_000 }), quietLog())

	if !d.EnsureConnected() || !d.IsReady() || d.IsRenderBroken() || d.IsRecording() {
		t.Fatal("expected a ready, idle recorder")
	}
	if _, confirmed := d.RecordConfirmedWallMillis(); confirmed {
		t.Fatal("nothing has been confirmed yet")
	}

	if err := d.StartRecording(); err != nil {
		t.Fatal(err)
	}
	if at, confirmed := d.RecordConfirmedWallMillis(); !confirmed || at != 5_000 {
		t.Fatalf("confirmed = %d, %v", at, confirmed)
	}
	if !d.IsRecording() {
		t.Fatal("expected recording")
	}
	if d.ProbeRecordStatus() != nil {
		t.Fatal("a dry run has no output to supervise")
	}

	path, err := d.StopRecording()
	if err != nil || path != "" {
		t.Fatalf("path = %q, err = %v", path, err)
	}
	if d.IsRecording() {
		t.Fatal("expected stopped, or finalize would retain an orphaned stop")
	}
	if thumb, err := d.CaptureCurrentScene("x"); thumb != "" || err != nil {
		t.Fatalf("thumb = %q, err = %v", thumb, err)
	}
}
