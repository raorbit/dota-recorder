package procs

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// forEachProcess walks the process table.
func forEachProcess(visit func(pid uint32, exeName string)) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return fmt.Errorf("snapshot the process table: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	err = windows.Process32First(snapshot, &entry)
	for err == nil {
		visit(entry.ProcessID, windows.UTF16ToString(entry.ExeFile[:]))
		err = windows.Process32Next(snapshot, &entry)
	}
	if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil
	}
	return fmt.Errorf("walk the process table: %w", err)
}

// IsExecutableRunning reports whether any process has this executable name, ignoring case. One that has
// exited but is still in the process table doesn't count: a game that crashes can stay listed for as
// long as something, a driver or a capture hook, holds on to it, and nothing about it runs any more.
func IsExecutableRunning(exeName string) (bool, error) {
	var candidates []uint32
	err := forEachProcess(func(pid uint32, name string) {
		if strings.EqualFold(name, exeName) {
			candidates = append(candidates, pid)
		}
	})
	for _, pid := range candidates {
		if !isExiting(pid) {
			return true, err
		}
	}
	return false, err
}

// isExiting reports whether a process has ended or begun to. Windows gives a process its exit code as
// it starts to go, before its last thread is done. One that can't be asked counts as running.
func isExiting(pid uint32) bool {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return errors.Is(err, windows.ERROR_INVALID_PARAMETER) // there is no such process any more
	}
	defer windows.CloseHandle(process)
	const stillActive = 259
	var code uint32
	return windows.GetExitCodeProcess(process, &code) == nil && code != stillActive
}

// KillByExecutable ends every process running this exact file and waits for each to exit, returning
// how many it ended. The name is matched first because resolving a real path touches the disk, and
// only a process of that name is worth it. The full path is what makes it safe: another program's
// obs64.exe is never touched.
func KillByExecutable(exe string, wait time.Duration) (int, error) {
	target, ok := Canonical(exe)
	if !ok {
		return 0, fmt.Errorf("not a valid path: %q", exe)
	}
	exeName := filepath.Base(exe)

	var candidates []uint32
	err := forEachProcess(func(pid uint32, name string) {
		if strings.EqualFold(name, exeName) {
			candidates = append(candidates, pid)
		}
	})
	if err != nil {
		return 0, err
	}

	killed := 0
	for _, pid := range candidates {
		if killIfRunning(pid, target, wait) {
			killed++
		}
	}
	return killed, nil
}

func killIfRunning(pid uint32, target string, wait time.Duration) bool {
	process, err := windows.OpenProcess(
		windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false // gone already, or not ours to touch
	}
	defer windows.CloseHandle(process)

	image, err := processImagePath(process)
	if err != nil {
		return false
	}
	if canonical, ok := Canonical(image); !ok || canonical != target {
		return false
	}
	if err := windows.TerminateProcess(process, 1); err != nil {
		return false
	}
	windows.WaitForSingleObject(process, uint32(wait/time.Millisecond))
	return true
}

func processImagePath(process windows.Handle) (string, error) {
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(process, 0, &buffer[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buffer[:size]), nil
}

// Canonical returns the path as the file system resolves it, lowercase because Windows paths are
// case-insensitive. Junctions, symlinks and 8.3 names are expanded, because a lexical comparison would
// miss the app's own OBS whenever %LOCALAPPDATA% sits behind a junction. A file that can't be opened
// falls back to its lexical form, and a string that isn't a valid path is rejected.
func Canonical(path string) (string, bool) {
	if strings.ContainsRune(path, 0) {
		return "", false
	}
	if resolved, err := finalPath(path); err == nil {
		return strings.ToLower(resolved), true
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	return strings.ToLower(absolute), true
}

func finalPath(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	// Backup semantics lets this open a directory too. No access is requested, so a running
	// executable can still be opened.
	handle, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)

	buffer := make([]uint16, windows.MAX_LONG_PATH)
	// Flags of 0 are FILE_NAME_NORMALIZED and VOLUME_NAME_DOS: the resolved name with a drive letter.
	length, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
	if err != nil {
		return "", err
	}
	resolved := windows.UTF16ToString(buffer[:length])
	if rest, ok := strings.CutPrefix(resolved, `\\?\UNC\`); ok {
		return `\\` + rest, nil
	}
	return strings.TrimPrefix(resolved, `\\?\`), nil
}

// TaskkillTree force-ends a process and its descendants, the escalation for an orderly shutdown that
// didn't finish in time.
func TaskkillTree(pid int) error {
	cmd := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd.Run()
}
