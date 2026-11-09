package procs

import "testing"

func TestReleaseMemorySucceeds(t *testing.T) {
	if err := ReleaseMemory(); err != nil {
		t.Fatalf("ReleaseMemory: %v", err)
	}
}
