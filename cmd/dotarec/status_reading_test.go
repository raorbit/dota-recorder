package main

import (
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/bridge"
)

// The unattended install holds off while the core still has a delete to do, and this count is what it
// reads.
func TestTheStatusReadingCountsThePendingDeletes(t *testing.T) {
	status := bridge.StatusSnapshot{
		FSM:     bridge.FSMStatus{State: "IDLE"},
		Deletes: bridge.PendingDeletes{MatchIDs: []int64{7, 9}, ClipIDs: []int64{3}},
	}

	if got := statusReading(status).PendingDeletes; got != 3 {
		t.Fatalf("pending deletes = %d, want 3", got)
	}
	if got := statusReading(bridge.StatusSnapshot{}).PendingDeletes; got != 0 {
		t.Fatalf("pending deletes = %d with none listed", got)
	}
}
