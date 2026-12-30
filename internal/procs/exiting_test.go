package procs

import (
	"os"
	"os/exec"
	"testing"
)

func TestAProcessThatHasExitedIsNotRunningEvenWhileItIsStillHeld(t *testing.T) {
	if isExiting(uint32(os.Getpid())) {
		t.Fatal("this very process reads as exited")
	}
	cmd := exec.Command("cmd.exe", "/d", "/c", "exit 3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := uint32(cmd.Process.Pid)
	// A handle of our own keeps the process object, as a hook in a crashed game does.
	held, err := os.FindProcess(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	_ = cmd.Wait()
	if !isExiting(pid) {
		t.Fatal("a process that has exited reads as running")
	}
}
