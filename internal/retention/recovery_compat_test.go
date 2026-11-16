package retention

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// These run boot recovery over what an interrupted move leaves, so the archiver's names and order
// can't drift from what recovery parses back.

func (f *archiveFixture) recoverFolders() {
	recovery := fsm.NewRecovery(fsm.RecoveryOptions{
		Store:    f.db,
		Settings: f.settings,
		Lock:     &sync.Mutex{},
		Now:      f.now.Load,
		Logger:   quietLog(),
	})
	recovery.ReconcileFolders(ctx)
}

func TestBootRecoveryRemovesTheCopyAnInterruptedCrossVolumeMoveLeft(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	hooked := &hookedStore{Store: f.db, failRepoint: true}
	oldest := f.seedIn(f.videoDir, "2026-01-01 10-00-00.mp4", "2026-01-01 10-00-00.jpg", 4*1024, 1_000, false)
	f.seedIn(f.videoDir, "2026-01-02 10-00-00.mp4", "2026-01-02 10-00-00.jpg", 2*gib, 2_000, false)
	f.archive(f.archiver(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }), crossVolume))
	residue := filepath.Join(archive, prefixed(oldest, "2026-01-01 10-00-00.mp4"))
	if !exists(residue) {
		t.Fatal("the interrupted copy should have left its destination behind")
	}

	f.recoverFolders()

	if exists(residue) {
		t.Fatal("recovery should delete the redundant copy")
	}
	if !exists(f.at("2026-01-01 10-00-00.mp4")) || f.match(oldest).VideoPath != f.at("2026-01-01 10-00-00.mp4") {
		t.Fatal("the source and its row should be untouched")
	}
}

func TestBootRecoveryRelinksARecordingRenamedJustBeforeACrash(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	hooked := &hookedStore{Store: f.db, failRepoint: true}
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", gib, 2_000, false)
	// The video and thumbnail renames land, then the process dies: nothing is put back.
	renames := 0
	crashAfterRenames := func(o *ArchiverOptions) {
		o.Rename = func(oldPath, newPath string) error {
			renames++
			if renames > 2 {
				return errors.New("the process is gone")
			}
			return os.Rename(oldPath, newPath)
		}
	}
	f.archive(f.archiver(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }), crashAfterRenames))
	movedVideo := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	movedThumb := filepath.Join(archive, "thumbs", prefixed(oldest, "old.jpg"))
	if !exists(movedVideo) || !exists(movedThumb) || f.match(oldest).VideoPath != f.at("old.mp4") {
		t.Fatal("the crash should leave the files moved and the row on the old path")
	}

	f.recoverFolders()

	row := f.match(oldest)
	if row.VideoPath != movedVideo || row.ThumbPath != movedThumb {
		t.Fatalf("recovery should re-link the moved files: %+v", row)
	}
}

func TestBootRecoveryNeverRelinksAMatchToAnUnfinishedCopy(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	// The row's video is gone, as when its drive isn't back yet at sign-in, and a copy cut short sits
	// on the archive at the source's size.
	id := f.insertMatch(f.at("2026-01-01 10-00-00.mp4"), "", ptr(4*1024), false, 1_000)
	partial := filepath.Join(archive, prefixed(id, "2026-01-01 10-00-00.mp4")+partialSuffix)
	sparseFile(t, partial, 4*1024)

	f.recoverFolders()

	if got := f.match(id).VideoPath; got != f.at("2026-01-01 10-00-00.mp4") {
		t.Fatalf("row = %q, it must not be re-linked to the unfinished copy", got)
	}
	if !exists(partial) {
		t.Fatal("recovery should leave the unfinished copy to the archiver")
	}
}

// bootRecovery runs both boot phases as the app does, with the adoption floors and the release marker
// in the settings' data folder, and returns the Recovery whose hold retention is wired to.
func (f *fixture) bootRecovery() *fsm.Recovery {
	recovery := fsm.NewRecovery(fsm.RecoveryOptions{
		Store:    f.db,
		Settings: f.settings,
		Lock:     &sync.Mutex{},
		Now:      f.now.Load,
		Logger:   quietLog(),
		DataDir:  f.dataDir(),
	})
	recovery.RecoverJournal(ctx)
	recovery.ReconcileFolders(ctx)
	return recovery
}

func (f *fixture) dataDir() string { return filepath.Join(f.root, "data") }

func (f *fixture) releaseMarker() string {
	return filepath.Join(f.dataDir(), "orphan-adoption-release.json")
}

func heldBy(recovery *fsm.Recovery) func(*SweeperOptions) {
	return func(o *SweeperOptions) { o.AdoptedRowsHeldBefore = recovery.AdoptedRowsHeldBefore }
}

// insertAdopted is a row a 0.1.x from before the adoption floors adopted for path by its name alone:
// gsi_only and unstarred, played at playedAt.
func (f *fixture) insertAdopted(path string, size, playedAt int64) int64 {
	f.t.Helper()
	id, err := f.db.InsertMatch(ctx, store.NewMatch{
		RecordKind:      "match",
		EnrichmentState: "gsi_only",
		PlayedAt:        &playedAt,
		VideoPath:       path,
		FileSizeBytes:   &size,
		CreatedAt:       playedAt,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// The video folder is on a drive that mounts after sign-in, so no boot can read it, a recording that
// crashed with no file stays in the journal for one that can, and the one-time release of the rows
// adopted before the floors waits with it, for good. Once the drive is up, retention must not take an
// adopted row, maybe the user's own OBS recording, for one of its own: the sweeper doesn't delete it
// and the archiver doesn't move it. It still counts, as a starred row does.
func TestWhileTheReleaseWaitsRetentionLeavesTheAdoptedRowsAlone(t *testing.T) {
	for _, pass := range []string{"sweeper", "archiver"} {
		t.Run(pass, func(t *testing.T) {
			f := newArchiveFixture(t)
			var archive string
			if pass == "archiver" {
				archive = f.addArchive("hdd", 10)
			}
			f.setCapGB(1)
			late := filepath.Join(f.root, "late")
			f.update(func(s *settings.Settings) { s.VideoDir = late })
			f.videoDir = late
			personal := filepath.Join(late, "2024-05-01 18-30-12.mkv")
			adopted := f.insertAdopted(personal, 2*gib, 1_000)
			if err := f.db.OpenSession(ctx, store.Session{
				SessionID: "crashed", SurrogateID: "surrogate-crashed", State: "recording",
				RecordConfirmedWallMs: 500, RecordStartedWallMs: 500, OpenedAt: 400, UpdatedAt: 900,
			}); err != nil {
				t.Fatal(err)
			}

			recovery := f.bootRecovery()

			if exists(f.releaseMarker()) {
				t.Fatal("the release should wait on the crashed recording")
			}
			// The drive mounts.
			if err := os.MkdirAll(late, 0o755); err != nil {
				t.Fatal(err)
			}
			sparseFile(t, personal, 2*gib)
			recorded := f.seedIn(late, "2026-11-01 20-00-00.mp4", "2026-11-01 20-00-00.jpg", gib, 3_000, false)
			sweeper := f.sweeper(heldBy(recovery))

			if pass == "sweeper" {
				if result := f.sweep(sweeper); !reflect.DeepEqual(result.DeletedIDs, []int64{recorded}) {
					t.Errorf("deleted = %v, want only the recorded match %d", result.DeletedIDs, recorded)
				}
			} else {
				result := f.archive(f.archiver(sweeper))
				if !reflect.DeepEqual(result.MovedIDs, []int64{recorded}) {
					t.Errorf("moved = %v, want only the recorded match %d", result.MovedIDs, recorded)
				}
				if got := f.match(recorded).VideoPath; got != filepath.Join(archive, prefixed(recorded, "2026-11-01 20-00-00.mp4")) {
					t.Errorf("recorded = %q, want it archived", got)
				}
			}
			if !exists(personal) || f.match(adopted).VideoPath != personal {
				t.Fatalf("the adopted row = %+v, want it and its file where they were", f.match(adopted))
			}
		})
	}
}

// Once the release has run, the rows it kept are the library's like any other, and retention treats
// them as it always has: here an archived name, residue only this app makes, the oldest.
func TestOnceTheReleaseHasRunRetentionTreatsTheRowsItKeptAsBefore(t *testing.T) {
	for _, pass := range []string{"sweeper", "archiver"} {
		t.Run(pass, func(t *testing.T) {
			f := newArchiveFixture(t)
			var archive string
			if pass == "archiver" {
				archive = f.addArchive("hdd", 10)
			}
			f.setCapGB(1)
			residue := f.at("9999-2024-05-01 18-30-12.mp4")
			sparseFile(t, residue, 2*gib)
			kept := f.insertAdopted(residue, 2*gib, 1_000)
			f.seedIn(f.videoDir, "2026-11-01 20-00-00.mp4", "2026-11-01 20-00-00.jpg", gib, 3_000, false)

			recovery := f.bootRecovery()

			if !exists(f.releaseMarker()) || f.match(kept).VideoPath != residue {
				t.Fatal("the release should have run and kept the row")
			}
			sweeper := f.sweeper(heldBy(recovery))
			if pass == "sweeper" {
				if result := f.sweep(sweeper); !reflect.DeepEqual(result.DeletedIDs, []int64{kept}) {
					t.Errorf("deleted = %v, want the kept row %d, the oldest", result.DeletedIDs, kept)
				}
				return
			}
			if result := f.archive(f.archiver(sweeper)); !reflect.DeepEqual(result.MovedIDs, []int64{kept}) {
				t.Errorf("moved = %v, want the kept row %d, the oldest", result.MovedIDs, kept)
			}
			if got := f.match(kept).VideoPath; got != filepath.Join(archive, prefixed(kept, "9999-2024-05-01 18-30-12.mp4")) {
				t.Errorf("kept = %q, want it archived", got)
			}
		})
	}
}
