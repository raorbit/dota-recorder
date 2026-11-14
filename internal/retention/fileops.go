package retention

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// copyFileW is CopyFileW, the copy java.nio uses on Windows for a copy with attributes: it keeps the
// timestamps and attributes, and a sparse file's holes.
var copyFileW = windows.NewLazySystemDLL("kernel32.dll").NewProc("CopyFileW")

// copyFile copies src over dst, replacing any file already there.
func copyFile(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return &os.LinkError{Op: "copy", Old: src, New: dst, Err: err}
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return &os.LinkError{Op: "copy", Old: src, New: dst, Err: err}
	}
	const failIfExists = 0
	ok, _, callErr := copyFileW.Call(uintptr(unsafe.Pointer(from)), uintptr(unsafe.Pointer(to)), failIfExists)
	if ok == 0 {
		return &os.LinkError{Op: "copy", Old: src, New: dst, Err: callErr}
	}
	return nil
}

// syncFile flushes a file's data and metadata from the cache to the disk: FlushFileBuffers, which
// needs a handle opened for writing.
func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// isCrossDevice reports whether a rename failed only because the two paths are on different volumes,
// the one failure that falls back to copying.
func isCrossDevice(err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SAME_DEVICE)
}

func statSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// parsablePath rejects what java.nio refuses to parse: a blank path or one with a NUL in it. Every
// file operation here treats such a path as unusable rather than as a missing file.
func parsablePath(path string) bool {
	return strings.TrimSpace(path) != "" && !strings.ContainsRune(path, 0)
}

// driveReachable reports whether the folder holding path exists. That tells a file deleted from a
// present drive, whose row may be pruned, from a file on an unplugged drive, whose row must be kept. A
// path with no folder part is treated as unreachable.
func driveReachable(path string) bool {
	if !parsablePath(path) {
		return false
	}
	parent := filepath.Dir(path)
	if parent == path || (parent == "." && !strings.ContainsAny(path, `\/`)) {
		return false
	}
	info, err := os.Stat(parent)
	return err == nil && info.IsDir()
}
