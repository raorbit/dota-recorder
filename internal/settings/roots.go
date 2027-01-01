package settings

import (
	"os"
	"slices"
	"strings"
)

// Roots returns every folder a recording may live in: the video folder, the archive drives, the
// folders either used to be, and the read-only folders. The historical ones are for reading and
// deleting only: rows recorded before a move keep absolute paths under the old folder, and without
// them those files would stop playing and could never be deleted. The read-only ones are for reading
// alone, which IsReadOnly enforces wherever a file could be deleted or moved.
func (s *Settings) Roots() []string {
	roots := make([]string, 0, 1+len(s.StorageLocations)+len(s.PreviousVideoDirs)+len(s.PreviousArchiveDirs)+len(s.ReadOnlyDirs))
	roots = append(roots, s.VideoDir)
	for _, location := range s.StorageLocations {
		roots = append(roots, location.Path)
	}
	roots = append(roots, s.PreviousVideoDirs...)
	roots = append(roots, s.PreviousArchiveDirs...)
	roots = append(roots, s.ReadOnlyDirs...)
	return roots
}

// IsReadOnly reports whether path lies in a folder the app may only read from. It wins over every
// other root: a file there is never deleted, moved or counted toward a budget, even if the folder is
// also, by some later edit, inside the video folder or an archive drive.
func (s *Settings) IsReadOnly(path string) bool {
	return IsUnder(path, s.ReadOnlyDirs)
}

// IsManaged reports whether the app looks after a recording at path by itself: counts it toward the
// budget, and sweeps or moves it. It does in the video folder, in an archive drive and in a folder that
// used to be the video folder, whose recordings the main cap still covers.
//
// It doesn't in a folder that used to be an archive drive, unless one of the folders in use covers it.
// The drive's own cap went with it, so counted, what it holds would be swept down to the caps that are
// left, and someone who stops using a drive isn't asking for that. Its recordings still play and can
// still be deleted by hand, which is what Roots is for. A folder that used to be both is left alone
// too: nothing says which came last, and only one of the two mistakes deletes recordings.
func (s *Settings) IsManaged(path string) bool {
	if s.IsReadOnly(path) {
		return false
	}
	inUse := make([]string, 0, 1+len(s.StorageLocations))
	inUse = append(inUse, s.VideoDir)
	for _, location := range s.StorageLocations {
		inUse = append(inUse, location.Path)
	}
	if IsUnder(path, inUse) {
		return true
	}
	return IsUnder(path, s.PreviousVideoDirs) && !IsUnder(path, s.PreviousArchiveDirs)
}

// OverlapsReadOnly reports whether dir is, contains or lies inside a read-only folder. Recording or
// archiving into such a folder would mix files the app manages with files it must not touch.
func (s *Settings) OverlapsReadOnly(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	candidate := canonicalDir(dir)
	for _, readOnly := range s.ReadOnlyDirs {
		if strings.TrimSpace(readOnly) == "" {
			continue
		}
		other := canonicalDir(readOnly)
		if candidate == other || strings.HasPrefix(candidate, DirPrefix(other)) || strings.HasPrefix(other, DirPrefix(candidate)) {
			return true
		}
	}
	return false
}

// AdoptReadOnlyDirs clears the read-only folders and returns the ones there were. Since the cut-over
// the library in the data folder is this app's: nothing else manages its recordings, so a folder the
// app records or archives into must not stay out of reach of delete, retention and the budgets. Only
// the soak's import ever filled the list, in the data folder this app had then, so a settings.json
// that still carries it is one that came from there.
//
// The list ends empty, which leaves the key out of the file at the next save: a 0.1.x from before its
// settings loader kept unknown keys refuses a file with one and falls back to its defaults, a 50 GB
// cap among them, and a rollback has to be able to read what this app wrote.
//
// Nothing is put in the list's place. A folder no other root covers is then outside every root: its
// recordings are neither counted nor swept nor deleted, which is the safe way for the app to forget
// a folder. Kept as a previous video folder it would be a root like any other, and one start would
// hand recordings the app was told never to touch to retention. Call it from inside an update.
func AdoptReadOnlyDirs(s *Settings) []string {
	if len(s.ReadOnlyDirs) == 0 {
		return nil
	}
	adopted := s.ReadOnlyDirs
	s.ReadOnlyDirs = nil
	return adopted
}

// DirPrefix turns a normalized folder into the prefix of the paths inside it. The trailing separator
// keeps C:\vid from matching a sibling like C:\video2.
func DirPrefix(normalizedDir string) string {
	separator := string(os.PathSeparator)
	if strings.HasSuffix(normalizedDir, separator) {
		return normalizedDir
	}
	return normalizedDir + separator
}

// IsUnder reports whether path lies inside one of roots. It's the one definition of the storage
// boundary, so the routes that read and delete files can't disagree about it. Blank roots are skipped.
func IsUnder(path string, roots []string) bool {
	normalized := NormalizePath(path)
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		if strings.HasPrefix(normalized, DirPrefix(NormalizePath(root))) {
			return true
		}
	}
	return false
}

// RecordPreviousVideoDir keeps oldDir reachable after the video folder moves off it. Call it from
// inside an update, after assigning the new VideoDir, because it compares against the current value.
// Moving back to a folder that was retained drops it from the list until the next move.
func RecordPreviousVideoDir(s *Settings, oldDir string) {
	if strings.TrimSpace(oldDir) == "" || oldDir == s.VideoDir {
		return
	}
	s.PreviousVideoDirs = slices.DeleteFunc(s.PreviousVideoDirs, func(dir string) bool { return dir == s.VideoDir })
	if !slices.Contains(s.PreviousVideoDirs, oldDir) {
		s.PreviousVideoDirs = append(s.PreviousVideoDirs, oldDir)
	}
}

// RecordPreviousArchiveDirs retains each folder in outgoing that the active roots no longer cover, so
// recordings already archived there stay reachable. It also drops a retained folder that is now equal
// to or inside an active root. One that merely contains an active root stays: that root doesn't cover
// the files directly under the parent. Call it from inside an update, after assigning the new folders.
// A nil outgoing only prunes.
func RecordPreviousArchiveDirs(s *Settings, outgoing []StorageLocation) {
	var active []string
	if strings.TrimSpace(s.VideoDir) != "" {
		active = append(active, canonicalDir(s.VideoDir))
	}
	for _, location := range s.StorageLocations {
		if strings.TrimSpace(location.Path) != "" {
			active = append(active, canonicalDir(location.Path))
		}
	}

	s.PreviousArchiveDirs = slices.DeleteFunc(s.PreviousArchiveDirs, func(dir string) bool {
		return strings.TrimSpace(dir) == "" || coveredByAny(canonicalDir(dir), active)
	})
	for _, location := range outgoing {
		if strings.TrimSpace(location.Path) == "" {
			continue
		}
		canonical := canonicalDir(location.Path)
		if coveredByAny(canonical, active) {
			continue
		}
		tracked := slices.ContainsFunc(s.PreviousArchiveDirs, func(dir string) bool { return canonicalDir(dir) == canonical })
		if !tracked {
			s.PreviousArchiveDirs = append(s.PreviousArchiveDirs, strings.TrimSpace(location.Path))
		}
	}
}

func canonicalDir(path string) string {
	return NormalizePath(strings.TrimSpace(path))
}

func coveredByAny(dir string, roots []string) bool {
	for _, root := range roots {
		if dir == root || strings.HasPrefix(dir, DirPrefix(root)) {
			return true
		}
	}
	return false
}
