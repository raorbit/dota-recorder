package retention

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/fsm"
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
