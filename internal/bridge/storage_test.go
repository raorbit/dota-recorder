package bridge

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/procs"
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
	if active.Role != "active" || active.UsedBytes != 3_500 || active.StarredBytes != 2_000 {
		t.Fatalf("active drive = %+v, want role active, 1000 + 2000 + 500 used and 2000 of it starred", active)
	}
	// The moved clip counts on the drive it's on now.
	if archive.Role != "archive" || archive.UsedBytes != 4_000 || archive.StarredBytes != 4_000 {
		t.Fatalf("archive drive = %+v, want role archive and 4000 used, all starred", archive)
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

// The sweeper leaves a removed archive drive alone, so the totals do too, and say what it holds apart.
func TestStorageUsageLeavesARemovedArchiveDriveOutOfTheTotals(t *testing.T) {
	f := newFixture(t)
	archive, outside := filepath.Join(t.TempDir(), "archive"), t.TempDir()
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})
	parent := f.insertMatch(store.NewMatch{VideoPath: filepath.Join(f.videoDir, "own.mp4"), FileSizeBytes: ptr(int64(1_000))})
	f.insertMatch(store.NewMatch{VideoPath: filepath.Join(archive, "1-a.mp4"), FileSizeBytes: ptr(int64(9_000)), Starred: true})
	f.insertClip(store.NewClip{ParentMatchID: parent, VideoPath: filepath.Join(archive, "clip-1-a.mp4"), FileSizeBytes: ptr(int64(500))})
	// Nor does it touch a file outside every storage folder.
	f.insertMatch(store.NewMatch{VideoPath: filepath.Join(outside, "b.mp4"), FileSizeBytes: ptr(int64(70_000))})

	f.saveSettings(settingsBody{"storageLocations": []settings.StorageLocation{}})
	usage := decode[storageUsage](t, f.get("/storage/usage"))

	if usage.TotalBytes != 1_000 || usage.StarredBytes != 0 {
		t.Fatalf("usage = %+v, want only the 1000 bytes in the video folder", usage)
	}
	if len(usage.Retired) != 1 || usage.Retired[0] != (retiredUsage{Path: archive, UsedBytes: 9_500, StarredBytes: 9_000}) {
		t.Fatalf("retired = %+v, want the 9500 bytes on the removed drive, 9000 of them starred", usage.Retired)
	}

	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})
	usage = decode[storageUsage](t, f.get("/storage/usage"))
	if usage.TotalBytes != 10_500 || usage.StarredBytes != 9_000 || len(usage.Retired) != 0 {
		t.Fatalf("usage = %+v, want the drive counted again once it is back", usage)
	}
}

// The window asks before it saves a folder, so usually before the folder is there.
func TestStorageUsageSaysHowLargeTheDriveOfANewFolderIs(t *testing.T) {
	f := newFixture(t)
	existing := t.TempDir()
	_, size, err := procs.DiskSpace(existing)
	if err != nil {
		t.Fatal(err)
	}
	asked := []string{existing, filepath.Join(existing, "not", "there yet"), "not absolute", ""}

	rec := f.get("/storage/usage?" + url.Values{"folder": asked}.Encode())
	wantStatus(t, rec, http.StatusOK)
	folders := decode[storageUsage](t, rec).Folders

	if len(folders) != len(asked) {
		t.Fatalf("folders = %+v, want one answer for each of %q", folders, asked)
	}
	for i, folder := range folders {
		known := i < 2
		if folder.Path != asked[i] || (folder.TotalBytes != nil) != known {
			t.Errorf("folder %d = %+v, want %q with a size: %v", i, folder, asked[i], known)
		}
		if known && folder.TotalBytes != nil && *folder.TotalBytes != int64(size) {
			t.Errorf("%q is on a drive of %d bytes, want %d", folder.Path, *folder.TotalBytes, size)
		}
	}
}

// Playing, starring and deleting by hand don't depend on the drive being in use.
func TestARecordingOnARemovedArchiveDriveStillPlaysStarsAndDeletes(t *testing.T) {
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})
	video := filepath.Join(archive, "1-a.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := f.insertMatch(store.NewMatch{VideoPath: video, FileSizeBytes: ptr(int64(5))})
	f.saveSettings(settingsBody{"storageLocations": []settings.StorageLocation{}})

	wantStatus(t, f.get(fmt.Sprintf("/matches/%d/video/stream", id)), http.StatusOK)
	wantStatus(t, f.do(http.MethodPatch, fmt.Sprintf("/matches/%d", id), map[string]any{"starred": true}), http.StatusOK)
	deleteMatchRoute(t, f, id)
	if !matchIsGone(t, f, id) || fileExists(video) {
		t.Fatal("the recording was not deleted")
	}
}
