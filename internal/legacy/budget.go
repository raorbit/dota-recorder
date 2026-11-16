package legacy

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// legacyDefaultCapGB is the recording drive's cap 0.1.x's sweeper counts when retentionCapGb isn't
// above zero.
const legacyDefaultCapGB = 50

// Budget is the disk budget 0.1.x's sweeper holds its library to, worked out as its RetentionSweeper
// does (capBytes and clampedCapBytes there). Every recording and clip of the library counts against
// it wherever it is, but only the recording drive and the archive drives add to it: a folder 0.1.x
// keeps as a previous one, which is where the merge puts this app's, adds nothing.
type Budget struct {
	// VideoDir is 0.1.x's recording folder.
	VideoDir string
	// ActiveBytes is the recording drive's part: retentionCapGb, or 50 GB when that isn't above zero,
	// but no more than the size of the drive. A drive that can't be measured adds the cap whole.
	ActiveBytes int64
	// ArchiveBytes is the archive drives' part: each one's capGb, no more than the size of its drive,
	// and nothing for one that can't be measured, as an unplugged one can't.
	ArchiveBytes int64
	// VideoDriveBytes is the size of the recording drive: however high retentionCapGb goes, the
	// recording drive adds no more than this. Zero when it couldn't be measured.
	VideoDriveBytes int64
}

// Bytes is the whole budget.
func (b Budget) Bytes() int64 {
	return addSaturating(b.ActiveBytes, b.ArchiveBytes)
}

// legacyBudget works out what 0.1.x's sweeper will hold its library to under old, its settings.
// diskSpace reports a folder's free and total bytes.
func legacyBudget(old *settings.Settings, diskSpace func(string) (free, total uint64, err error)) Budget {
	budget := Budget{VideoDir: old.VideoDir}
	capGB := old.RetentionCapGB
	if capGB <= 0 {
		capGB = legacyDefaultCapGB
	}
	budget.ActiveBytes = settings.CapBytes(capGB)
	if total, ok := driveSize(old.VideoDir, diskSpace); ok {
		budget.VideoDriveBytes = total
		budget.ActiveBytes = min(budget.ActiveBytes, total)
	}
	for _, location := range old.StorageLocations {
		if location.CapGB <= 0 {
			continue
		}
		if total, ok := driveSize(location.Path, diskSpace); ok {
			budget.ArchiveBytes = addSaturating(budget.ArchiveBytes, min(settings.CapBytes(location.CapGB), total))
		}
	}
	return budget
}

// driveSize is the size of the drive holding dir, which has to exist.
func driveSize(dir string, diskSpace func(string) (free, total uint64, err error)) (int64, bool) {
	if strings.TrimSpace(dir) == "" {
		return 0, false
	}
	_, total, err := diskSpace(dir)
	if err != nil {
		return 0, false
	}
	return int64(min(total, math.MaxInt64)), true
}

// storedBytes is what 0.1.x's sweeper counts against its budget: the size on disk of every recording
// and clip in the library. A file that is gone, or on a drive that doesn't answer, counts nothing, as
// it does there.
func storedBytes(ctx context.Context, conn *sql.Conn) (int64, error) {
	rows, err := conn.QueryContext(ctx, `SELECT video_path FROM main.matches WHERE video_path IS NOT NULL
		UNION ALL SELECT video_path FROM main.clips WHERE video_path IS NOT NULL`)
	if err != nil {
		return 0, fmt.Errorf("read the files of the merged library: %w", err)
	}
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the files of the merged library: %w", err)
		}
		if strings.TrimSpace(path) != "" {
			paths = append(paths, path)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, fmt.Errorf("read the files of the merged library: %w", err)
	}
	// One look at each drive first: a network share that is gone would make every stat of a file on
	// it wait for the whole timeout.
	answers := map[string]bool{}
	var total int64
	for _, path := range paths {
		volume := filepath.VolumeName(path)
		up, seen := answers[strings.ToLower(volume)]
		if !seen {
			_, err := os.Stat(volume + `\`)
			up = err == nil
			answers[strings.ToLower(volume)] = up
		}
		if !up {
			continue
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			total = addSaturating(total, info.Size())
		}
	}
	return total, nil
}

// addSaturating adds two sizes that are never negative, stopping at math.MaxInt64.
func addSaturating(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
