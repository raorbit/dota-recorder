package bridge

import (
	"context"
	"math"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

func TestStorageUsageCountsClipBytesPerDriveAndInTheTotals(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	archiveDir := t.TempDir()
	err := f.config.Update(func(s *settings.Settings) {
		s.StorageLocations = []settings.StorageLocation{{ID: "hdd", Path: archiveDir, CapGB: 100}}
	})
	if err != nil {
		t.Fatal(err)
	}
	storageMatch := func(name string, size int64, starred bool) int64 {
		return f.insertMatch(store.NewMatch{
			EnrichmentState: "enriched",
			Hero:            "npc_dota_hero_puck",
			PlayedAt:        ptr(int64(1_000)),
			VideoPath:       filepath.Join(f.videoDir, name),
			FileSizeBytes:   ptr(size),
			Starred:         starred,
		})
	}
	storageClip := func(parent int64, path string, size int64) int64 {
		return f.insertClip(store.NewClip{ParentMatchID: parent, Kind: "auto", TriggerReason: "rampage",
			StartOffsetS: 10, EndOffsetS: 30, VideoPath: path, FileSizeBytes: ptr(size)})
	}

	// Two recordings on the active drive, one starred.
	storageMatch("m1.mp4", 1_000, false)
	storageMatch("m2.mp4", 2_000, true)
	// A clip on the active drive, and a starred one moved to the archive drive.
	parent := storageMatch("parent.mp4", 0, false)
	storageClip(parent, filepath.Join(f.videoDir, "clips", "c1.mp4"), 500)
	archived := storageClip(parent, filepath.Join(archiveDir, "clip-9-x.mp4"), 4_000)
	if _, err := f.db.SetClipStarred(ctx, archived, true); err != nil {
		t.Fatal(err)
	}

	rec := f.get("/storage/usage")
	wantStatus(t, rec, http.StatusOK)
	usage := decode[storageUsage](t, rec)

	if len(usage.Drives) != 2 {
		t.Fatalf("drives = %+v, want the active one and the archive", usage.Drives)
	}
	active, archive := usage.Drives[0], usage.Drives[1]
	if active.Role != "active" || active.UsedBytes != 3_500 {
		t.Fatalf("active drive = %+v, want role active and 1000 + 2000 + 500 used", active)
	}
	// The moved clip counts on the drive it's on now.
	if archive.Role != "archive" || archive.UsedBytes != 4_000 {
		t.Fatalf("archive drive = %+v, want role archive and 4000 used", archive)
	}
	if usage.TotalBytes != 7_500 {
		t.Fatalf("totalBytes = %d, want 7500 with the clips", usage.TotalBytes)
	}
	// The starred recording and the starred clip.
	if usage.StarredBytes != 6_000 {
		t.Fatalf("starredBytes = %d, want 2000 + 4000", usage.StarredBytes)
	}
}

func TestAHandEditedHugeCapReportsSaturatedNotNegative(t *testing.T) {
	f := newFixture(t)
	// Past what a save accepts, as only a hand-edited settings.json can hold.
	err := f.config.Update(func(s *settings.Settings) { s.RetentionCapGB = 9_999_999_999 })
	if err != nil {
		t.Fatal(err)
	}

	rec := f.get("/storage/usage")
	wantStatus(t, rec, http.StatusOK)
	usage := decode[storageUsage](t, rec)

	if len(usage.Drives) != 1 || usage.Drives[0].CapBytes != math.MaxInt64 {
		t.Fatalf("drives = %+v, want the active cap saturated at MaxInt64", usage.Drives)
	}
}
