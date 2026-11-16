package fsm

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// tenMinutesAgo is past the quiescence window, so the import would take a file this old.
func tenMinutesAgo() int64 { return time.Now().Add(-10 * time.Minute).UnixMilli() }

// wantRowCount fails unless the library holds exactly want rows, so a file the settle step leaves
// alone was not imported as a second row for the same recording either.
func (f *fixture) wantRowCount(want int) {
	f.t.Helper()
	if rows := f.matches(); len(rows) != want {
		f.t.Fatalf("rows = %+v, want %d", rows, want)
	}
}

// The archiver copied a recording to the archive drive and repointed its row, but deleting the source
// failed (a player held it open). Before the folder's floor the import would never take that source, and
// after it the import would make it a second row for the same recording; no row counts it against the
// cap either way. So the boot removes it, and its thumbnail's left-behind source too.
func TestASourceTheArchiverLeftBehindIsRemovedWhateverItsAge(t *testing.T) {
	for name, modified := range map[string]int64{"before its folder's floor": longAgo(), "after it": tenMinutesAgo()} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			videos := f.chooseVideoDir("Videos")
			f.seedAdoptionFloor(videos, longAgo()+60_000)
			archive := f.configureArchive("hdd")
			recording, thumbnail := nonZeroBytes(256*1024), nonZeroBytes(16*1024)
			id, copyPath := f.rowOnArchivedCopy(archive, "2026-10-01 20-00-00.mp4", recording)
			thumbCopy := writeContent(t, filepath.Join(archive, "thumbs", fmt.Sprintf("%d-surrogate-1.jpg", id)), thumbnail, longAgo())
			f.moveRowTo(id, copyPath, thumbCopy)
			source := writeContent(t, filepath.Join(videos, "2026-10-01 20-00-00.mp4"), recording, modified)
			thumbSource := writeContent(t, filepath.Join(videos, "thumbs", "surrogate-1.jpg"), thumbnail, modified)

			f.newRecovery().Run(ctx)

			if exists(source) || exists(thumbSource) {
				t.Fatalf("source left: %v, thumbnail's source left: %v", exists(source), exists(thumbSource))
			}
			wantUntouched(t, copyPath, thumbCopy)
			f.wantRowCount(1)
			if row := f.keptRow(id); row.VideoPath != copyPath || row.ThumbPath != thumbCopy {
				t.Fatalf("row = %+v, want it left on its copies", row)
			}
		})
	}
}

func TestOnlyAProvableSourceOfAnArchivedCopyIsRemoved(t *testing.T) {
	f := newFixture(t)
	// Floored after the old files, before the recent ones.
	videos := f.chooseVideoDir("Videos")
	f.seedAdoptionFloor(videos, longAgo()+60_000)
	archive := f.configureArchive("hdd")
	recording := nonZeroBytes(64 * 1024)
	// The archived copy's name, but another size: no source of it, so the import takes it.
	f.rowOnArchivedCopy(archive, "2026-10-01 20-00-00.mp4", recording)
	otherSize := writeContent(t, filepath.Join(videos, "2026-10-01 20-00-00.mp4"), recording[:1000], tenMinutesAgo())
	// The archived thumbnail's name and bytes, but another row still shows it.
	thumbnail := nonZeroBytes(4 * 1024)
	withThumb, withThumbCopy := f.rowOnArchivedCopy(archive, "2026-10-02 20-00-00.mp4", recording)
	thumbCopy := writeContent(t, filepath.Join(archive, "thumbs", fmt.Sprintf("%d-surrogate-2.jpg", withThumb)), thumbnail, longAgo())
	f.moveRowTo(withThumb, withThumbCopy, thumbCopy)
	shown := writeContent(t, filepath.Join(videos, "thumbs", "surrogate-2.jpg"), thumbnail, longAgo())
	f.insertMatch(filepath.Join(videos, "elsewhere.mp4"), shown, nil)
	// A "copy" in the same folder is no archived copy.
	f.rowOnArchivedCopy(videos, "2026-10-03 20-00-00.mp4", recording)
	besideIt := writeContent(t, filepath.Join(videos, "2026-10-03 20-00-00.mp4"), recording, longAgo())
	// A name this recorder never writes, beside the archived copy of a row an early 0.1.x adopted under
	// it (no name gate before v0.1.9): the same name less "<id>-" and the same bytes, but the user's own
	// file is never touched.
	foreignRow, foreignCopy := f.rowOnArchivedCopy(archive, "family.mp4", recording)
	foreign := writeContent(t, filepath.Join(videos, "family.mp4"), recording, longAgo())

	f.newRecovery().Run(ctx)

	wantUntouched(t, otherSize, shown, besideIt, foreign)
	if f.rowFor(otherSize) == nil {
		t.Error("a file of another size than the copy was not imported as an orphan")
	}
	if row := f.keptRow(foreignRow); row.VideoPath != foreignCopy {
		t.Errorf("the row on the foreign file's copy = %+v", row)
	}
	f.wantRowCount(6)
}

// A copy on a drive that isn't plugged in, or gone, can't be compared, so its source stays as it is and
// gets no row of its own: imported, it would be a second row, which retention could then delete. The
// boot the copy reads again settles it.
func TestASourceWhoseCopyCannotBeReadStaysWithNoRowUntilItCan(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	recording := nonZeroBytes(64 * 1024)
	usb := filepath.Join(f.dir, "usb")
	id, copyPath := f.rowOnArchivedCopy(usb, "2026-10-01 20-00-00.mp4", recording)
	unplugged := usb + "-unplugged"
	if err := os.Rename(usb, unplugged); err != nil {
		t.Fatal(err)
	}
	source := writeContent(t, filepath.Join(videos, "2026-10-01 20-00-00.mp4"), recording, tenMinutesAgo())

	f.newRecovery().Run(ctx)

	wantUntouched(t, source)
	f.wantRowCount(1)
	if err := os.Rename(unplugged, usb); err != nil {
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	if exists(source) {
		t.Error("the source was left once its copy read whole")
	}
	if row := f.keptRow(id); row.VideoPath != copyPath {
		t.Errorf("row = %+v", row)
	}
	f.wantRowCount(1)
}

// A copy can be full size and end in data and still not hold the recording: one cut short in its last
// 64 KiB, or one an older archiver left with a stretch its drive never got (a power cut before the cache
// was written). The source goes only when the copy holds it end to end; otherwise both stay, the row
// stays on its copy, and the source gets no row. A whole copy still takes its source.
func TestASourceGoesOnlyWhenItsCopyHoldsItsBytes(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.configureArchive("hdd")
	recording := nonZeroBytes(256 * 1024)
	cutLate, cutLateCopy := f.rowOnArchivedCopy(archive, "2026-10-01 20-00-00.mp4", zeroedFrom(recording, len(recording)-10*1024))
	holed, holedCopy := f.rowOnArchivedCopy(archive, "2026-10-02 20-00-00.mp4", zeroedBetween(recording, 96*1024, 160*1024))
	whole, wholeCopy := f.rowOnArchivedCopy(archive, "2026-10-03 20-00-00.mp4", recording)
	cutLateSource := writeContent(t, filepath.Join(videos, "2026-10-01 20-00-00.mp4"), recording, tenMinutesAgo())
	holedSource := writeContent(t, filepath.Join(videos, "2026-10-02 20-00-00.mp4"), recording, tenMinutesAgo())
	wholeSource := writeContent(t, filepath.Join(videos, "2026-10-03 20-00-00.mp4"), recording, tenMinutesAgo())

	f.newRecovery().Run(ctx)
	f.newRecovery().Run(ctx)

	wantUntouched(t, cutLateSource, holedSource, cutLateCopy, holedCopy, wholeCopy)
	if exists(wholeSource) {
		t.Error("the source of the whole copy was left")
	}
	for id, copyPath := range map[int64]string{cutLate: cutLateCopy, holed: holedCopy, whole: wholeCopy} {
		if row := f.keptRow(id); row.VideoPath != copyPath {
			t.Errorf("row %d = %+v, want it left on its copy", id, row)
		}
	}
	f.wantRowCount(3)
}

// A copy an older archiver left with a stretch its drive never got (70 to 80 KiB), which none of the
// three samples reads, beside the source it couldn't delete. Its samples and its end agree with the
// source, and only a read end to end shows the source is the one file that holds the whole recording.
func TestACopyWithAHoleTheSamplesMissNeverGetsItsWholeOriginalDeleted(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.configureArchive("hdd")
	recording := nonZeroBytes(256 * 1024)
	id, copyPath := f.rowOnArchivedCopy(archive, "2026-10-06 20-00-00.mp4", zeroedBetween(recording, 70*1024, 80*1024))
	source := writeContent(t, filepath.Join(videos, "2026-10-06 20-00-00.mp4"), recording, longAgo())

	f.newRecovery().Run(ctx)

	wantUntouched(t, source, copyPath)
	if row := f.keptRow(id); row.VideoPath != copyPath {
		t.Errorf("row = %+v", row)
	}
	f.wantRowCount(1)
}

// Recordings an OS crash cut short (a power cut before their end reached the drive), so they end in
// zeros. One was archived whole and its source left behind: the copy is the source end to end, so the
// source goes. The other's copy an older archiver cut short at 170 KiB, past the middle sample and
// inside the zeros of the end one: all three samples agree, and only a read end to end shows the copy
// lacks what the source holds from 170 to 180 KiB, so the source stays.
func TestARecordingThatEndsInZerosIsSettledByReadingItEndToEnd(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.configureArchive("hdd")
	crashed := zeroedFrom(nonZeroBytes(256*1024), 180*1024)
	_, wholeCopy := f.rowOnArchivedCopy(archive, "2026-10-03 20-00-00.mp4", crashed)
	leftBehind := writeContent(t, filepath.Join(videos, "2026-10-03 20-00-00.mp4"), crashed, tenMinutesAgo())
	cut, cutCopy := f.rowOnArchivedCopy(archive, "2026-10-04 20-00-00.mp4", zeroedFrom(crashed, 170*1024))
	original := writeContent(t, filepath.Join(videos, "2026-10-04 20-00-00.mp4"), crashed, tenMinutesAgo())

	f.newRecovery().Run(ctx)

	if exists(leftBehind) {
		t.Error("the source of the whole copy was left")
	}
	wantUntouched(t, wholeCopy, original, cutCopy)
	if row := f.keptRow(cut); row.VideoPath != cutCopy {
		t.Errorf("row = %+v", row)
	}
	f.wantRowCount(2)
}

// Whole copies, beside sources that changed since they were copied, and one cut short since: either may
// be the damaged one, so every file stays and each row stays on its copy.
func TestASourceThatDiffersFromAWholeCopyLeavesBothAlone(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.configureArchive("hdd")
	recording := nonZeroBytes(256 * 1024)
	var copies, sources []string
	for i, source := range [][]byte{
		zeroedBetween(recording, 96*1024, 160*1024), // reads as zeros in its middle (a file system error)
		alteredBetween(recording, 120*1024, 136*1024),
		zeroedFrom(recording, 100*1024), // the user copied the recording back and that copy didn't finish
	} {
		name := fmt.Sprintf("2026-10-0%d 20-00-00.mp4", i+1)
		_, copyPath := f.rowOnArchivedCopy(archive, name, recording)
		copies = append(copies, copyPath)
		sources = append(sources, writeContent(t, filepath.Join(videos, name), source, tenMinutesAgo()))
	}

	f.newRecovery().Run(ctx)
	f.newRecovery().Run(ctx)

	wantUntouched(t, append(copies, sources...)...)
	for _, copyPath := range copies {
		if f.rowFor(copyPath) == nil {
			t.Errorf("no row left on %s", copyPath)
		}
	}
	f.wantRowCount(3)
}

// The source can't be read at its start (another handle locks its first 64 KiB, the way a bad sector
// fails a read), though its size and its end can. That tells nothing about the copy: the row stays on
// it and both files stay, boot after boot, and once the source reads again it goes.
func TestASourceThatCannotBeReadStaysWithItsCopyUntilItCan(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.configureArchive("hdd")
	recording := nonZeroBytes(256 * 1024)
	id, copyPath := f.rowOnArchivedCopy(archive, "2026-10-05 20-00-00.mp4", recording)
	source := writeContent(t, filepath.Join(videos, "2026-10-05 20-00-00.mp4"), recording, tenMinutesAgo())
	unlock := lockFirstBytes(t, source)

	f.newRecovery().Run(ctx)
	f.newRecovery().Run(ctx)

	wantUntouched(t, source, copyPath)
	f.wantRowCount(1)
	unlock()

	f.newRecovery().Run(ctx)

	if exists(source) {
		t.Error("the source was left once it read whole")
	}
	if row := f.keptRow(id); row.VideoPath != copyPath {
		t.Errorf("row = %+v", row)
	}
}

// lockFirstBytes locks path's first 64 KiB against every other handle, the way a bad sector fails a
// read there, until the returned func runs, which the test's cleanup also does. The handle shares
// deleting, so only the lock keeps the file from going.
func lockFirstBytes(t *testing.T, path string) func() {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	held := os.NewFile(uintptr(handle), path)
	locked := new(windows.Overlapped)
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 64*1024, 0, locked); err != nil {
		held.Close()
		t.Fatal(err)
	}
	done := false
	unlock := func() {
		if done {
			return
		}
		done = true
		if err := windows.UnlockFileEx(handle, 0, 64*1024, 0, locked); err != nil {
			t.Error(err)
		}
		held.Close()
	}
	t.Cleanup(unlock)
	return unlock
}

func TestASourceInAReadOnlyFolderIsNeverDeleted(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.configureArchive("hdd")
	recording := nonZeroBytes(64 * 1024)
	f.rowOnArchivedCopy(archive, "2026-10-01 20-00-00.mp4", recording)
	source := writeContent(t, filepath.Join(videos, "2026-10-01 20-00-00.mp4"), recording, tenMinutesAgo())
	if err := f.settings.Update(func(s *settings.Settings) { s.ReadOnlyDirs = []string{videos} }); err != nil {
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	wantUntouched(t, source)
	f.wantRowCount(1)
}
