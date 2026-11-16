package retention

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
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

// isVolumeRoot reports whether dir is the root of a drive, such as `E:\`, or of a share.
func isVolumeRoot(dir string) bool {
	clean := filepath.Clean(dir)
	volume := filepath.VolumeName(clean)
	return volume != "" && len(clean) <= len(volume)+1
}

// libraryDrives answers, for one pass, whether a storage folder at a drive's root is the library's
// drive. Such a folder exists whenever any drive holds its letter: unplug the archive drive at E:\,
// plug in a USB stick Windows also mounts as E:, and every file archived there would read as deleted
// by hand from a drive that is present, so its row would be cleared, starred ones too, and boot
// recovery could not re-link it once the real drive came back. So a root counts only on positive
// evidence that it is the library's drive: a file some row points at under it is really there.
// Without that, a missing file there keeps its row, as on an unplugged drive. That includes a root
// holding a single recording the user deleted by hand, which keeps its row: nothing tells that drive
// from a stand-in. A folder that isn't a drive's root is judged by driveReachable alone.
type libraryDrives struct {
	isVolumeRoot func(string) bool
	// referenced is every video and thumbnail a row points at.
	referenced []string
	// roots holds, per root looked at this pass, by its normalized prefix, what was found under it.
	roots map[string]rootEvidence
}

type rootEvidence struct {
	// anyReferenced is whether a row points at anything under the root.
	anyReferenced bool
	// present is up to two of those files that are there, normalized, so one other than the file
	// being judged can always be told apart.
	present []string
}

func newLibraryDrives(isVolumeRoot func(string) bool, matches []store.Match, clips []store.Clip) *libraryDrives {
	d := &libraryDrives{isVolumeRoot: isVolumeRoot, roots: map[string]rootEvidence{}}
	for _, m := range matches {
		d.reference(m.VideoPath, m.ThumbPath)
	}
	for _, c := range clips {
		d.reference(c.VideoPath, c.ThumbPath)
	}
	return d
}

func (d *libraryDrives) reference(paths ...string) {
	for _, path := range paths {
		if parsablePath(path) {
			d.referenced = append(d.referenced, path)
		}
	}
}

// reachable is driveReachable, except that a file whose folder is a drive's root needs the evidence
// above: the file itself, or another file a row points at under that root, really there. A nil
// libraryDrives has no evidence for any root.
func (d *libraryDrives) reachable(path string) bool {
	if !driveReachable(path) {
		return false
	}
	root := filepath.Dir(path)
	if !d.rootFolder(root) {
		return true
	}
	if _, err := os.Stat(path); err == nil {
		return true
	}
	return d.holdsAnother(root, path)
}

// usableDestination reports whether the archiver may move files into dir. A drive's root with files a
// row points at under it, none of them there, may be a stand-in that took the letter, so it is left
// alone. One no row points into yet has nothing to be told apart by, and stays usable as before, or a
// new archive at a drive's root could never take its first file.
func (d *libraryDrives) usableDestination(dir string) bool {
	if !d.rootFolder(dir) {
		return true
	}
	evidence := d.evidence(dir)
	return !evidence.anyReferenced || len(evidence.present) > 0
}

func (d *libraryDrives) rootFolder(dir string) bool {
	if d == nil {
		return isVolumeRoot(dir)
	}
	return d.isVolumeRoot(dir)
}

// holdsAnother reports whether a file a row points at under root, other than except, is there.
func (d *libraryDrives) holdsAnother(root, except string) bool {
	if d == nil {
		return false
	}
	excepted := settings.NormalizePath(except)
	for _, present := range d.evidence(root).present {
		if present != excepted {
			return true
		}
	}
	return false
}

// evidence looks under root once per pass, stopping at the second file found there.
func (d *libraryDrives) evidence(root string) rootEvidence {
	if d == nil {
		return rootEvidence{}
	}
	prefix := settings.DirPrefix(settings.NormalizePath(root))
	if found, ok := d.roots[prefix]; ok {
		return found
	}
	var found rootEvidence
	for _, path := range d.referenced {
		normalized := settings.NormalizePath(path)
		if !strings.HasPrefix(normalized, prefix) || slices.Contains(found.present, normalized) {
			continue
		}
		found.anyReferenced = true
		if _, err := os.Stat(path); err == nil {
			found.present = append(found.present, normalized)
			if len(found.present) == 2 {
				break
			}
		}
	}
	d.roots[prefix] = found
	return found
}
