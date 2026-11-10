package bridge

import (
	"net/http"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const bytesPerGB = 1024 * 1024 * 1024

// storageUsage is GET /storage/usage. Starred bytes are the ones retention never deletes.
type storageUsage struct {
	Drives       []driveUsage `json:"drives"`
	TotalBytes   int64        `json:"totalBytes"`
	StarredBytes int64        `json:"starredBytes"`
}

// driveUsage is one drive's row. FreeBytes and TotalBytes are null for a drive that can't be read,
// such as one that's unplugged, so one bad drive doesn't fail the whole report.
type driveUsage struct {
	Role       string `json:"role"`
	Path       string `json:"path"`
	CapBytes   int64  `json:"capBytes"`
	UsedBytes  int64  `json:"usedBytes"`
	FreeBytes  *int64 `json:"freeBytes"`
	TotalBytes *int64 `json:"totalBytes"`
}

// storedFile is a recording or clip on disk, for the byte counts.
type storedFile struct {
	path    string
	size    int64
	starred bool
}

func (s *Server) registerStorageRoutes() {
	s.route("GET /storage/usage", s.getStorageUsage)
}

// getStorageUsage adds up recorded sizes for the settings page. It's an approximation by design: the
// retention sweeper enforces the caps against each file's real size on disk.
func (s *Server) getStorageUsage(w http.ResponseWriter, r *http.Request) error {
	files, err := s.storedFiles(r)
	if err != nil {
		return err
	}
	current := s.settings.Get()

	usage := storageUsage{Drives: []driveUsage{}}
	if strings.TrimSpace(current.VideoDir) != "" {
		usage.Drives = append(usage.Drives, readDriveUsage("active", current.VideoDir, current.RetentionCapGB, files))
	}
	for _, location := range current.StorageLocations {
		if strings.TrimSpace(location.Path) != "" {
			usage.Drives = append(usage.Drives, readDriveUsage("archive", location.Path, location.CapGB, files))
		}
	}
	for _, file := range files {
		usage.TotalBytes += file.size
		if file.starred {
			usage.StarredBytes += file.size
		}
	}
	return writeJSON(w, http.StatusOK, usage)
}

// storedFiles lists every recording and clip with a file and a known size. Clips are stored files
// like any other: leaving them out would understate real usage.
func (s *Server) storedFiles(r *http.Request) ([]storedFile, error) {
	matches, err := s.store.FindMatches(r.Context(), store.MatchFilter{})
	if err != nil {
		return nil, err
	}
	clips, err := s.store.FindAllClips(r.Context())
	if err != nil {
		return nil, err
	}
	// A read-only folder's files aren't this app's storage: they count toward no budget and the
	// sweeper never frees them.
	current := s.settings.Get()
	counted := func(path string) bool {
		return strings.TrimSpace(path) != "" && !current.IsReadOnly(path)
	}
	files := make([]storedFile, 0, len(matches)+len(clips))
	for _, match := range matches {
		if counted(match.VideoPath) && match.FileSizeBytes != nil {
			files = append(files, storedFile{match.VideoPath, *match.FileSizeBytes, match.Starred})
		}
	}
	for _, clip := range clips {
		if counted(clip.VideoPath) && clip.FileSizeBytes != nil {
			files = append(files, storedFile{clip.VideoPath, *clip.FileSizeBytes, clip.Starred})
		}
	}
	return files, nil
}

func readDriveUsage(role, path string, capGB int, files []storedFile) driveUsage {
	drive := driveUsage{Role: role, Path: path, CapBytes: int64(max(capGB, 0)) * bytesPerGB}
	prefix := settings.DirPrefix(settings.NormalizePath(path))
	for _, file := range files {
		if strings.HasPrefix(settings.NormalizePath(file.path), prefix) {
			drive.UsedBytes += file.size
		}
	}
	if free, total, err := procs.DiskSpace(path); err == nil {
		freeBytes, totalBytes := int64(free), int64(total)
		drive.FreeBytes, drive.TotalBytes = &freeBytes, &totalBytes
	}
	return drive
}
