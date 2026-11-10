package retention

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// readOnlyLibrary adds a read-only folder beside the video folder, as an import from 0.1.x does.
func (f *fixture) readOnlyLibrary(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(f.videoDir), "old-library")
	f.update(func(s *settings.Settings) { s.ReadOnlyDirs = []string{dir} })
	return dir
}

// The imported library is far over this app's cap. None of it may be deleted, and it must not push
// the app's own recordings out either.
func TestARecordingInAReadOnlyFolderIsNeitherSweptNorCounted(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(2)
	library := f.readOnlyLibrary(t)
	imported := f.seedMatch(library, "", "imported.mp4", "imported.jpg", 5*gib, 5*gib, 500, false)
	own := f.seed("own.mp4", "own.jpg", gib, 2_000, false)

	result := f.sweep(f.sweeper())

	if len(result.DeletedIDs) != 0 || result.FreedBytes != 0 {
		t.Fatalf("result = %+v, want nothing swept", result)
	}
	if result.TotalAfterBytes != gib {
		t.Fatalf("stored = %d, want only the app's own %d", result.TotalAfterBytes, int64(gib))
	}
	if !exists(filepath.Join(library, "imported.mp4")) || !exists(filepath.Join(library, "imported.jpg")) {
		t.Fatal("a file in the read-only folder was deleted")
	}
	if f.match(imported).VideoPath == "" || f.match(own).VideoPath == "" {
		t.Fatal("a row lost its recording")
	}
	if len(f.events.ofKind("retention.swept")) != 0 {
		t.Fatal("a sweep that deleted nothing was announced")
	}
}

// Over its own cap the app sweeps its own recordings, oldest first, and still walks past the older
// imported one.
func TestTheAppsOwnRecordingsAreSweptPastAnOlderReadOnlyOne(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	library := f.readOnlyLibrary(t)
	imported := f.seedMatch(library, "", "imported.mp4", "imported.jpg", gib, gib, 500, false)
	oldest := f.seed("old.mp4", "old.jpg", gib, 1_000, false)
	newer := f.seed("new.mp4", "new.jpg", gib, 2_000, false)

	result := f.sweep(f.sweeper())

	if !reflect.DeepEqual(result.DeletedIDs, []int64{oldest}) {
		t.Fatalf("deleted = %v, want only the app's own oldest", result.DeletedIDs)
	}
	if !exists(filepath.Join(library, "imported.mp4")) || f.match(imported).VideoPath == "" {
		t.Fatal("the read-only recording was touched")
	}
	if f.match(newer).VideoPath == "" {
		t.Fatal("the newer recording was swept too")
	}
}

func TestAClipInAReadOnlyFolderIsNeitherSweptNorCounted(t *testing.T) {
	f := newSweepFixture(t)
	f.setCapGB(1)
	library := f.readOnlyLibrary(t)
	parent := f.parentMatch()
	imported := f.seedClip(library, "", parent, "imported-clip.mp4", "imported-clip.jpg", 5*gib, 5*gib, 500, false)

	result := f.sweep(f.sweeper())

	if result.FreedBytes != 0 || result.TotalAfterBytes != 0 {
		t.Fatalf("result = %+v, want nothing counted or freed", result)
	}
	if !f.clipExists(imported) || !exists(filepath.Join(library, "imported-clip.mp4")) {
		t.Fatal("the read-only clip was touched")
	}
}

// A file that has gone from a read-only folder was deleted by the app that owns it. Its row here is
// left alone rather than reconciled: what 0.1.x does with its library is not this app's to tidy.
func TestAMissingFileInAReadOnlyFolderIsNotReconciled(t *testing.T) {
	f := newSweepFixture(t)
	library := f.readOnlyLibrary(t)
	gone := f.insertMatch(filepath.Join(library, "gone.mp4"), "", ptr(gib), false, 500)
	s := f.sweeper()

	f.sweep(s)
	f.now.Add(2 * 60 * 60 * 1000)
	f.sweep(s)

	if got := f.match(gone).VideoPath; got == "" {
		t.Fatal("the row of a read-only recording was pruned because its file was missing")
	}
}

// The archiver only ever looks at the video folder, so this needs a read-only folder inside it: a
// layout an import refuses to create, and the rule still has to hold if one exists.
func TestTheArchiverNeitherMovesNorCountsAReadOnlyFile(t *testing.T) {
	f := newArchiveFixture(t)
	f.setCapGB(1)
	archive := f.addArchive("archive", 100)
	nested := filepath.Join(f.videoDir, "imported")
	f.update(func(s *settings.Settings) { s.ReadOnlyDirs = []string{nested} })
	imported := f.seedMatch(nested, "", "imported.mp4", "imported.jpg", 5*gib, 5*gib, 500, false)
	own := f.seedMatch(f.videoDir, "", "own.mp4", "own.jpg", gib/2, gib/2, 1_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if len(result.MovedIDs) != 0 {
		t.Fatalf("moved = %v: the read-only file was counted against the video folder's cap", result.MovedIDs)
	}
	if !exists(filepath.Join(nested, "imported.mp4")) || f.match(imported).VideoPath != filepath.Join(nested, "imported.mp4") {
		t.Fatal("the read-only file was moved")
	}
	if f.match(own).VideoPath != filepath.Join(f.videoDir, "own.mp4") {
		t.Fatal("the app's own recording was moved while under its cap")
	}
	if entries, _ := filepath.Glob(filepath.Join(archive, "*")); len(entries) != 0 {
		t.Fatalf("the archive drive received %v", entries)
	}
}
