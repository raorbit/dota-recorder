package procs

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// StartDetached starts a program that has to outlive this one, such as the installer that replaces
// it. It gets no console and its own process group, and it isn't put in the Job Object, so quitting
// this process doesn't take it along.
func StartDetached(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", filepath.Base(exe), err)
	}
	// Released rather than waited on: nobody is left to wait once this process has quit.
	return cmd.Process.Release()
}
