package procs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func systemCmd(t *testing.T) string {
	t.Helper()
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "cmd.exe")
}

// The started program is windowless and writes a file, which shows it really ran with its arguments
// and that the call returned without waiting for it.
func TestStartDetachedRunsTheProgramWithoutWaitingForIt(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran.txt")

	if err := StartDetached(systemCmd(t), "/c", "ping -n 2 127.0.0.1 >nul & echo done>"+marker); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the program had finished by the time StartDetached returned, so it was waited on")
	}

	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the detached program never ran")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestStartDetachedReportsAProgramThatCannotStart(t *testing.T) {
	if err := StartDetached(filepath.Join(t.TempDir(), "missing.exe"), "/S"); err == nil {
		t.Fatal("starting a program that doesn't exist succeeded")
	}
}
