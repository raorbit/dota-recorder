package procs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// revealProbeTimeout bounds the check that a file still exists. A recording can sit on a network
// share, and a stat of an unreachable one blocks for the whole SMB timeout.
const revealProbeTimeout = 1500 * time.Millisecond

// OpenShared opens a file for reading while still letting it be renamed or deleted. os.Open leaves
// FILE_SHARE_DELETE out, so a recording being played could not be deleted: the row would go, the
// unlink would fail and the next launch's folder scan would adopt the file as a new match.
func OpenShared(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// DiskSpace reports the bytes available to this user and the size of the drive holding path. The path
// has to exist.
func DiskSpace(path string) (free, total uint64, err error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(name, &free, &total, &totalFree); err != nil {
		return 0, 0, fmt.Errorf("read the free space of %s: %w", path, err)
	}
	return free, total, nil
}

// RevealablePath validates a path before it's shown in Explorer, returning it trimmed. Recordings are
// always absolute paths, so anything else, or anything climbing with "..", is refused. A double quote
// is refused too: Windows forbids it in a filename, and it would end the argument it's quoted in.
func RevealablePath(path string) (string, bool) {
	target := strings.TrimSpace(path)
	if target == "" || !filepath.IsAbs(target) || strings.ContainsRune(target, '"') {
		return "", false
	}
	segments := strings.FieldsFunc(target, func(r rune) bool { return r == '\\' || r == '/' })
	for _, segment := range segments {
		if segment == ".." {
			return "", false
		}
	}
	return target, true
}

// PathIsAccessible reports whether the file exists, giving up on a drive that doesn't answer in time.
func PathIsAccessible(path string) bool {
	return existsWithin(os.Stat, path, revealProbeTimeout)
}

func existsWithin(stat func(string) (os.FileInfo, error), path string, limit time.Duration) bool {
	found := make(chan bool, 1)
	go func() {
		_, err := stat(path)
		found <- err == nil
	}()
	select {
	case ok := <-found:
		return ok
	case <-time.After(limit):
		return false
	}
}

// RevealInExplorer opens the folder holding path with the file selected.
func RevealInExplorer(path string) error {
	windowsDir, err := windows.GetWindowsDirectory()
	if err != nil {
		return fmt.Errorf("find the Windows folder: %w", err)
	}
	cmd := exec.Command(filepath.Join(windowsDir, "explorer.exe"))
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: revealCommandLine(path)}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Explorer: %w", err)
	}
	// Explorer hands the request to the shell's process and exits, nonzero even when it worked.
	go cmd.Wait()
	return nil
}

// revealCommandLine spells the command line out by hand. Explorer wants the quotes around the path
// alone, and Go's own escaping would put them around the whole /select argument.
func revealCommandLine(path string) string {
	return `explorer.exe /select,"` + filepath.Clean(path) + `"`
}
