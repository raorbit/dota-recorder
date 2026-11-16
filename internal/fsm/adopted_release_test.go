package fsm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

// adoptedBeforeTheFloors inserts a row for path as the orphan import writes one (gsi_only, played at
// the file's modification time), created at createdAt.
func (f *fixture) adoptedBeforeTheFloors(path string, createdAt int64) int64 {
	f.t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		f.t.Fatal(err)
	}
	played, size := info.ModTime().UnixMilli(), info.Size()
	id, err := f.store.InsertMatch(ctx, store.NewMatch{
		RecordKind:      "match",
		EnrichmentState: "gsi_only",
		PlayedAt:        &played,
		VideoPath:       path,
		FileSizeBytes:   &size,
		CreatedAt:       createdAt,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// rowOnArchivedCopy inserts a recorded match on its archived copy <archive>\<id>-<name>, which holds content.
func (f *fixture) rowOnArchivedCopy(archive, name string, content []byte) (int64, string) {
	f.t.Helper()
	id := f.insertMatch("placeholder", "", int64Ptr(int64(len(content))))
	copyPath := writeContent(f.t, filepath.Join(archive, fmt.Sprintf("%d-%s", id, name)), content, longAgo())
	f.moveRowTo(id, copyPath, "")
	return id, copyPath
}

func (f *fixture) moveRowTo(id int64, videoPath, thumbPath string) {
	f.t.Helper()
	if _, err := f.store.UpdateVideoPath(ctx, id, videoPath, thumbPath); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) clipStillToCut(parentID int64) {
	f.t.Helper()
	if _, err := f.raw().ExecContext(ctx, `INSERT INTO clips
		(parent_match_id, kind, start_offset_s, end_offset_s, status, created_at)
		VALUES (?, 'manual', 1.0, 5.0, 'pending', 1000)`, parentID); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) releaseMarkerPath() string { return filepath.Join(f.dataDir(), adoptionReleaseFile) }

// releaseMarker reads the marker back as plain JSON, the way the other app would.
func (f *fixture) releaseMarker() map[string]json.RawMessage {
	f.t.Helper()
	content, err := os.ReadFile(f.releaseMarkerPath())
	if err != nil {
		f.t.Fatal(err)
	}
	var marker map[string]json.RawMessage
	if err := json.Unmarshal(content, &marker); err != nil {
		f.t.Fatalf("marker %q: %v", content, err)
	}
	return marker
}

func (f *fixture) releasedRows() int {
	f.t.Helper()
	var rows int
	if err := json.Unmarshal(f.releaseMarker()["rows"], &rows); err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func (f *fixture) keptRow(id int64) store.Match {
	f.t.Helper()
	row, err := f.store.FindMatch(ctx, id)
	if err != nil {
		f.t.Fatalf("row %d: %v", id, err)
	}
	return row
}

func (f *fixture) wantReleased(id int64) {
	f.t.Helper()
	if row, err := f.store.FindMatch(ctx, id); err != store.ErrNotFound {
		f.t.Fatalf("row %d = %+v, %v, want it released", id, row, err)
	}
}

func aMonthAgo() int64 { return time.Now().Add(-30 * 24 * time.Hour).UnixMilli() }

// 0.1.20 adopted the user's own OBS recordings from the folder it records into, and the archiver has
// since moved one of them. The first boot with floors takes those rows out of the library and leaves
// the files where they are, below the floors their folders now get, so no boot adopts them again. A
// row the recorder made is untouched.
func TestTheUpgradeBootReleasesRowsAdoptedBeforeTheFloorsAndKeepsTheirFiles(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo())
	personalRow := f.adoptedBeforeTheFloors(personal, aMonthAgo())
	source := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-06-01 18-30-12.mp4"), "the user's own, moved"), longAgo())
	movedRow := f.adoptedBeforeTheFloors(source, aMonthAgo())
	moved := modifiedAt(t, writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-2024-06-01 18-30-12.mp4", movedRow)), "the user's own, moved"), longAgo())
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	f.moveRowTo(movedRow, moved, "")
	own := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-01 20-00-00.mp4"), "recorded"), longAgo())
	recorded := f.insertMatch(own, "", int64Ptr(fileSize(t, own)))

	f.newRecovery().Run(ctx)

	if rows := f.matches(); len(rows) != 1 || rows[0].ID != recorded {
		t.Fatalf("rows = %+v, want only the recorded match", rows)
	}
	f.wantReleased(personalRow)
	wantUntouched(t, personal, moved, own)
	marker := f.releaseMarker()
	if len(marker) != 3 || string(marker["version"]) != "1" || string(marker["rows"]) != "2" {
		t.Fatalf("marker = %v, want version 1 and 2 rows", marker)
	}
	var releasedAt int64
	if err := json.Unmarshal(marker["releasedAtMs"], &releasedAt); err != nil || releasedAt <= 0 {
		t.Fatalf("releasedAtMs = %s, %v", marker["releasedAtMs"], err)
	}

	f.newRecovery().Run(ctx)

	if rows := f.matches(); len(rows) != 1 || rows[0].ID != recorded {
		t.Fatalf("rows after the next boot = %+v, want only the recorded match", rows)
	}
	wantUntouched(t, personal, moved, own)
}

func TestTheReleaseKeepsWhatThisAppCertainlyMadeAndWhatTheUserKept(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	var files []string
	adopt := func(path string) int64 {
		files = append(files, modifiedAt(t, writeFile(t, path, "recording "+filepath.Base(path)), longAgo()))
		return f.adoptedBeforeTheFloors(path, aMonthAgo())
	}
	// Starred by the user.
	starred := adopt(filepath.Join(videos, "2024-05-01 18-30-12.mkv"))
	if _, err := f.store.SetMatchStarred(ctx, starred, true); err != nil {
		t.Fatal(err)
	}
	// Another row's archived name, and a clip's: residue only this app makes.
	residue := adopt(filepath.Join(archive, "99-2024-05-02 18-30-12.mp4"))
	clipFile := adopt(filepath.Join(archive, "clip-7-3-clip-7.mp4"))
	// The source the archiver failed to delete once it had moved another row's recording.
	archived, archivedCopy := f.rowOnArchivedCopy(archive, "2024-05-03 18-30-12.mp4", []byte("recording 2024-05-03 18-30-12.mp4"))
	duplicate := adopt(filepath.Join(videos, "2024-05-03 18-30-12.mp4"))
	// One with a clip keeps itself and the clip and drops its video; one with a clip still to be cut
	// from its video keeps that too.
	withClip := adopt(filepath.Join(videos, "2024-05-04 18-30-12.mp4"))
	clipID := f.insertClip(withClip, filepath.Join(videos, "clips", fmt.Sprintf("%d-clip-1.mp4", withClip)), nil)
	cutting := adopt(filepath.Join(videos, "2024-05-05 18-30-12.mp4"))
	f.clipStillToCut(cutting)

	f.newRecovery().Run(ctx)

	for _, id := range []int64{starred, residue, clipFile, duplicate, cutting} {
		if row := f.keptRow(id); row.VideoPath == "" {
			t.Errorf("row %d lost its video", id)
		}
	}
	if row := f.keptRow(archived); row.VideoPath != archivedCopy {
		t.Errorf("the archived row = %+v", row)
	}
	if row := f.keptRow(withClip); row.VideoPath != "" || row.FileSizeBytes != nil {
		t.Errorf("the row with a clip = %+v, want its video dropped", row)
	}
	f.clip(clipID)
	// Rows only leave the library: the release deletes no file.
	wantUntouched(t, append(files, archivedCopy)...)
	if got := f.releasedRows(); got != 1 {
		t.Errorf("released rows = %d, want 1", got)
	}
}

// The floors file predates the release (an earlier build kept floors but never released, or its marker
// couldn't be saved): only a row adopted before its earliest floor predates the floors. One adopted
// under them, from a folder recording has since moved off, is the scan's own and stays.
func TestTheCutoffIsTheEarliestFloorTheFileHeldWhenTheBootBegan(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	earliest := time.Now().Add(-time.Hour).UnixMilli()
	f.seedAdoptionFloor(videos, earliest)
	before := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), earliest-60_000)
	since := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(f.dir, "old", "2026-11-14 10-00-00.mp4"), "a crash orphan"), earliest+5*60_000), earliest+10*60_000)

	f.newRecovery().Run(ctx)

	f.wantReleased(before)
	f.keptRow(since)
}

// The boot's own scan drops the floor of a folder that is no longer a root, but the cutoff is read
// before that: a row adopted under the dropped floor stays.
func TestTheCutoffCountsAFloorThisBootDrops(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	gone := filepath.Join(f.dir, "gone")
	dropped := time.Now().Add(-3 * time.Hour).UnixMilli()
	f.seedAdoptionFloor(gone, dropped)
	f.seedAdoptionFloor(videos, time.Now().Add(-time.Hour).UnixMilli())
	before := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), dropped-60_000)
	under := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(gone, "2026-11-14 10-00-00.mp4"), "a crash orphan"), dropped+5*60_000), dropped+10*60_000)

	f.newRecovery().Run(ctx)

	f.wantReleased(before)
	f.keptRow(under)
	if _, ok := f.storedFloor(gone); ok {
		t.Error("the floor of the folder that is no longer a root was kept")
	}
}

// This boot's clock is a year behind the boot that adopted the row (a reset CMOS clock before time
// sync, say). With no floor read, no row can have been adopted under one, so the boot's own clock is no
// cutoff: taken as one, it would release nothing and mark the release done. A floor the journal's link
// gave the video folder earlier in this boot is this boot's clock too.
func TestWithNoFloorReadTheReleaseTakesEveryAdoptedRowWhateverItsCreatedAt(t *testing.T) {
	for _, floorsFile := range []string{"missing", "unreadable", "floored by this boot's link"} {
		t.Run(floorsFile, func(t *testing.T) {
			f := newFixture(t)
			videos := f.chooseVideoDir("Videos")
			switch floorsFile {
			case "unreadable":
				writeFile(t, f.floorsPath(), "not json")
			case "floored by this boot's link":
				f.crashedHalfAnHourAgo("")
			}
			yearAhead := time.Now().Add(365 * 24 * time.Hour).UnixMilli()
			personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo())
			row := f.adoptedBeforeTheFloors(personal, yearAhead)

			f.newRecovery().Run(ctx)

			f.wantReleased(row)
			wantUntouched(t, personal)
			if got := f.releasedRows(); got != 1 {
				t.Errorf("released rows = %d, want 1", got)
			}
		})
	}
}

func TestTheReleaseRunsOnceEvenWhenTheFloorsFileIsLostLater(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	f.newRecovery().Run(ctx)
	if !exists(f.releaseMarkerPath()) {
		t.Fatal("no marker")
	}
	// A row the scan adopted under the floors, and then the floors file goes.
	now := time.Now().UnixMilli()
	adopted := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "a crash orphan"), now-10*60_000), now-60_000)
	if err := os.Remove(f.floorsPath()); err != nil {
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	f.keptRow(adopted)
}

func TestABootThatCannotSaveItsFloorsReleasesNothingAndTheNextOneDoes(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	row := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo())
	blocked := f.floorsPath() + ".tmp"
	if err := os.MkdirAll(blocked, 0o755); err != nil {
		t.Fatal(err)
	}

	unsaved := f.newRecovery()
	unsaved.Run(ctx)

	if !f.keptRow(row).AdoptedBefore(unsaved.AdoptedRowsHeldBefore()) {
		t.Error("the row should be held from retention while its release is owed")
	}
	if exists(f.releaseMarkerPath()) {
		t.Fatal("the marker was written by a boot that couldn't save its floors")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	f.wantReleased(row)
	if !exists(f.releaseMarkerPath()) {
		t.Fatal("no marker")
	}
}

// The marker is written only once the transaction commits, so a boot whose release fails leaves every
// row as it was and the next boot releases them.
func TestAReleaseThatFailsWritesNoMarkerAndTheNextBootRetries(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	first := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo())
	clipped := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-02 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo()+1)
	f.insertClip(clipped, filepath.Join(videos, "clips", "clip.mp4"), nil)
	// The row with a clip is released after the bare one, and the drop of its video fails.
	if _, err := f.raw().ExecContext(ctx, `CREATE TRIGGER fail_drop BEFORE UPDATE OF video_path ON matches
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}

	failing := f.newRecovery()
	failing.Run(ctx)

	if row := f.keptRow(first); row.VideoPath == "" {
		t.Errorf("the bare row = %+v, want it kept by the rollback", row)
	} else if !row.AdoptedBefore(failing.AdoptedRowsHeldBefore()) {
		t.Error("the bare row should be held from retention while its release is owed")
	}
	if row := f.keptRow(clipped); row.VideoPath == "" {
		t.Errorf("the row with a clip = %+v, want its video kept", row)
	}
	if exists(f.releaseMarkerPath()) {
		t.Fatal("the marker was written for a release that failed")
	}
	if !strings.Contains(f.logs.text(), "could not release the rows adopted before the adoption floors") {
		t.Errorf("no warning logged:\n%s", f.logs.text())
	}
	if _, err := f.raw().ExecContext(ctx, `DROP TRIGGER fail_drop`); err != nil {
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	f.wantReleased(first)
	if row := f.keptRow(clipped); row.VideoPath != "" {
		t.Errorf("the row with a clip = %+v, want its video dropped", row)
	}
	if got := f.releasedRows(); got != 2 {
		t.Errorf("released rows = %d, want 2", got)
	}
}

// Modified after its folder's floor (edited in place, say): released, the scan would only adopt it
// again, as a new row.
func TestARowWhoseFileItsFolderFloorAdmitsIsKept(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	earliest := time.Now().Add(-time.Hour).UnixMilli()
	f.seedAdoptionFloor(videos, earliest)
	edited := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "edited"), earliest+10*60_000)
	row := f.adoptedBeforeTheFloors(edited, earliest-60_000)

	f.newRecovery().Run(ctx)

	if rows := f.matches(); len(rows) != 1 || rows[0].ID != row || rows[0].VideoPath != edited || rows[0].CreatedAt != earliest-60_000 {
		t.Fatalf("rows = %+v, want row %d kept as it was", rows, row)
	}
}

// The upgrade boot after a crash mid-match: the link reaches back before the video folder's floor, into
// a window where the user's own OBS made a recording an earlier boot adopted. The journal is replayed
// while that file is still a row's, so the link passes it over.
func TestAFileReleasedOnTheUpgradeBootIsNeverLinkedToTheMatchThatCrashedThen(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	_, updated := f.crashedHalfAnHourAgo("")
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "the user's own"), updated)
	adopted := f.adoptedBeforeTheFloors(personal, time.Now().Add(-5*time.Minute).UnixMilli())

	f.newRecovery().Run(ctx)

	f.wantReleased(adopted)
	f.wantJournalRowWithoutVideo(1234)
	wantUntouched(t, personal)
}

// 0.1.20 adopted the user's own recording, archived it, and couldn't delete the source (a player held
// it open); the next boot adopted that source again, and a later pass archived it too. Each row's file
// is the other's copy, but neither row is this app's: both leave the library, and both files stay.
func TestTwoRowsAdoptedFromOneUserFileDontKeepEachOther(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	recording := nonZeroBytes(64 * 1024)
	source := writeContent(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), recording, longAgo())
	first := f.adoptedBeforeTheFloors(source, aMonthAgo())
	firstCopy := writeContent(t, filepath.Join(archive, fmt.Sprintf("%d-2024-05-01 18-30-12.mkv", first)), recording, longAgo())
	f.moveRowTo(first, firstCopy, "")
	second := f.adoptedBeforeTheFloors(source, aMonthAgo()+60_000)
	secondCopy := writeContent(t, filepath.Join(archive, fmt.Sprintf("%d-2024-05-01 18-30-12.mkv", second)), recording, longAgo())
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	f.moveRowTo(second, secondCopy, "")

	f.newRecovery().Run(ctx)

	f.wantNoRows()
	wantUntouched(t, firstCopy, secondCopy)
}

// As above, but the second adoption is still the source in the video folder. Its copy's row leaves the
// library, so the copy is no evidence for it: it leaves too, and neither file is deleted.
func TestALeftBehindSourceIsNotKeptByTheCopyOfARowTheReleaseTakesOut(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	recording := nonZeroBytes(64 * 1024)
	source := writeContent(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), recording, longAgo())
	first := f.adoptedBeforeTheFloors(source, aMonthAgo())
	copyPath := writeContent(t, filepath.Join(archive, fmt.Sprintf("%d-2024-05-01 18-30-12.mkv", first)), recording, longAgo())
	f.moveRowTo(first, copyPath, "")
	f.adoptedBeforeTheFloors(source, aMonthAgo()+60_000)

	f.newRecovery().Run(ctx)

	f.wantNoRows()
	wantUntouched(t, source, copyPath)
}

// As above, but a clip is still being cut from the copy's row, so the release can't take that row out
// and it keeps its video. Its copy is then evidence after all, whichever row the release reads first:
// the source stays a row too, so no boot deletes it as a source left behind beside the copy.
func TestALeftBehindSourceStaysBesideTheCopyOfARowTheReleaseKeeps(t *testing.T) {
	for name, sourceRowFirst := range map[string]bool{"copy's row read first": false, "source's row read first": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			videos := f.chooseVideoDir("Videos")
			archive := f.chooseArchive("hdd")
			recording := nonZeroBytes(64 * 1024)
			source := writeContent(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), recording, longAgo())
			first := f.adoptedBeforeTheFloors(source, aMonthAgo())
			copyPath := writeContent(t, filepath.Join(archive, fmt.Sprintf("%d-2024-05-01 18-30-12.mkv", first)), recording, longAgo())
			f.moveRowTo(first, copyPath, "")
			f.clipStillToCut(first)
			offset := int64(60_000)
			if sourceRowFirst {
				offset = -60_000
			}
			second := f.adoptedBeforeTheFloors(source, aMonthAgo()+offset)

			f.newRecovery().Run(ctx)
			f.newRecovery().Run(ctx)

			if row := f.keptRow(first); row.VideoPath != copyPath {
				t.Errorf("the copy's row = %+v", row)
			}
			if row := f.keptRow(second); row.VideoPath != source {
				t.Errorf("the source's row = %+v", row)
			}
			wantUntouched(t, source, copyPath)
		})
	}
}

// 0.1.20 re-linked a match to its archived copy cut short while the recording's drive was out, and its
// next boot with the drive back adopted the original as a row of its own. That original may be the
// only whole copy of the match, and nothing here puts the match back on it, so its row stays: released,
// the bytes would sit unlisted below the floor for good. The same when the copy can't be read, its
// drive unplugged or a read of it failing, so it can't be told from one cut short. A copy that differs
// where it holds data proves nothing, as in 0.1.x, and that row goes.
func TestTheReleaseKeepsTheOriginalOfACopyItCannotShowIsWhole(t *testing.T) {
	recording := nonZeroBytes(256 * 1024)
	for name, tc := range map[string]struct {
		copy       []byte
		unreadable func(t *testing.T, copyPath string)
		kept       bool
	}{
		"cut short": {copy: zeroedFrom(recording, 100*1024), kept: true},
		"on an unplugged drive": {copy: recording, kept: true, unreadable: func(t *testing.T, copyPath string) {
			if err := os.Rename(filepath.Dir(copyPath), filepath.Dir(copyPath)+"-unplugged"); err != nil {
				t.Fatal(err)
			}
		}},
		"failing a read": {copy: recording, kept: true, unreadable: func(t *testing.T, copyPath string) {
			lockFirstBytes(t, copyPath)
		}},
		"different where it holds data": {copy: alteredBetween(recording, 120*1024, 136*1024), kept: false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			videos := f.chooseVideoDir("Videos")
			archive := f.chooseArchive("hdd")
			match, copyPath := f.rowOnArchivedCopy(archive, "2024-05-03 18-30-12.mp4", tc.copy)
			original := writeContent(t, filepath.Join(videos, "2024-05-03 18-30-12.mp4"), recording, longAgo())
			adopted := f.adoptedBeforeTheFloors(original, aMonthAgo())
			if tc.unreadable != nil {
				tc.unreadable(t, copyPath)
			}

			f.newRecovery().Run(ctx)

			if tc.kept {
				if row := f.keptRow(adopted); row.VideoPath != original {
					t.Errorf("the original's row = %+v, want it kept on the original", row)
				}
			} else {
				f.wantReleased(adopted)
			}
			wantUntouched(t, original)
			if row := f.keptRow(match); row.VideoPath != copyPath {
				t.Errorf("the match = %+v, want it left on its copy", row)
			}
		})
	}
}

func TestTheReleaseMarkerIsTheFormatBothAppsKeep(t *testing.T) {
	f := newFixture(t)
	f.chooseVideoDir("Videos")

	f.newRecovery().Run(ctx)

	content, err := os.ReadFile(f.releaseMarkerPath())
	if err != nil {
		t.Fatal(err)
	}
	var marker struct {
		Version      *int   `json:"version"`
		ReleasedAtMs *int64 `json:"releasedAtMs"`
		Rows         *int   `json:"rows"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(content)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&marker); err != nil {
		t.Fatalf("marker %q: %v", content, err)
	}
	if marker.Version == nil || *marker.Version != 1 || marker.ReleasedAtMs == nil || *marker.ReleasedAtMs <= 0 ||
		marker.Rows == nil || *marker.Rows != 0 {
		t.Fatalf("marker = %s", content)
	}
	if exists(f.releaseMarkerPath() + ".tmp") {
		t.Error("the temp file was left behind")
	}
}

// 0.1.x writes the marker with Jackson's pretty printer: a marker either app wrote, with no rows left
// to decide again, means the release was done.
func TestAMarkerTheOtherAppWroteSkipsTheRelease(t *testing.T) {
	for name, content := range map[string]string{
		"0.1.x's":                          "{\r\n  \"version\" : 1,\r\n  \"releasedAtMs\" : 1763100000000,\r\n  \"rows\" : 37\r\n}",
		"0.1.x's with an empty retry list": "{\r\n  \"version\" : 1,\r\n  \"releasedAtMs\" : 1763100000000,\r\n  \"rows\" : 37,\r\n  \"retry\" : [ ]\r\n}",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			videos := f.chooseVideoDir("Videos")
			row := f.adoptedBeforeTheFloors(
				modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo())
			writeFile(t, f.releaseMarkerPath(), content)

			f.newRecovery().Run(ctx)

			f.keptRow(row)
			if got, err := os.ReadFile(f.releaseMarkerPath()); err != nil || string(got) != content {
				t.Errorf("marker = %q, %v, want it untouched", got, err)
			}
		})
	}
}

func TestWithoutADataFolderNothingIsReleased(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	row := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo())
	recovery := f.newRecovery()
	recovery.dataDir = ""

	recovery.Run(ctx)

	f.keptRow(row)
}

// A recording that crashed with no path is still journaled once the journal is replayed (its recovery
// failed), and the video folder has no floor yet: the boot that recovers it reaches back before the
// floor that boot gives the folder, and a released file would then be there for the taking. So the
// release waits for that boot. A recording opened since this boot began is a live one, and no reason
// to wait.
func TestTheReleaseWaitsWhileACrashedRecordingIsStillJournaledForAVideoFolderWithNoFloor(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	row := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo())
	f.crashedHalfAnHourAgo("")
	f.failWrites("matches")

	f.newRecovery().Run(ctx)

	f.keptRow(row)
	if len(f.unfinished()) != 1 {
		t.Fatalf("sessions = %+v, want the crashed one still journaled", f.unfinished())
	}
	if exists(f.releaseMarkerPath()) {
		t.Fatal("the marker was written while a crashed recording waits")
	}
	if _, err := f.raw().ExecContext(ctx, `DROP TRIGGER fail_matches`); err != nil {
		t.Fatal(err)
	}
	recovery := f.newRecovery()
	recovery.RecoverJournal(ctx)
	live := sessionRow("session-live", nil)
	live.OpenedAt = time.Now().UnixMilli()
	f.openSession(live)

	recovery.ReconcileFolders(ctx)

	f.wantReleased(row)
	if got := f.releasedRows(); got != 1 {
		t.Errorf("released rows = %d, want 1", got)
	}
}

// With a stored floor the video folder's next link is held to it, and a released file sits below it, so
// a crashed recording still journaled is no reason to wait: the release runs, and the sweeper and the
// archiver never get to the rows it releases.
func TestAStoredVideoFloorLetsTheReleaseRunBesideACrashedRecordingStillJournaled(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	floor := time.Now().Add(-time.Hour).UnixMilli()
	f.seedAdoptionFloor(videos, floor)
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo())
	row := f.adoptedBeforeTheFloors(personal, floor-60_000)
	f.crashedHalfAnHourAgo("")
	f.failWrites("matches")

	f.newRecovery().Run(ctx)

	if len(f.unfinished()) != 1 {
		t.Fatalf("sessions = %+v, want the crashed one still journaled", f.unfinished())
	}
	f.wantReleased(row)
	wantUntouched(t, personal)
	if got := f.releasedRows(); got != 1 {
		t.Errorf("released rows = %d, want 1", got)
	}
}

// Nothing bounds the release's wait (a video folder on a drive that mounts after sign-in can't be read
// at any boot), so while it waits, retention is held off the rows it would look at: every adopted row
// from the moment the Recovery is built, before any retention pass can run, and then those created
// before the release's cutoff, here the archive's floor. A row adopted under that floor isn't held.
// Once a boot has run the release, nothing is.
func TestUntilTheReleaseHasRunRetentionIsHeldOffTheRowsItMayTakeOut(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	floor := time.Now().Add(-time.Hour).UnixMilli()
	f.seedAdoptionFloor(archive, floor)
	row := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), floor-60_000)
	underTheFloor := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-14 09-00-00.mp4"), "a crash orphan"), floor+60_000),
		floor+quiescenceMS+60_000)
	f.crashedHalfAnHourAgo("")
	f.failWrites("matches")

	recovery := f.newRecovery()

	if got := recovery.AdoptedRowsHeldBefore(); got != math.MaxInt64 {
		t.Fatalf("held before %d once the Recovery is built, want every adopted row held", got)
	}

	recovery.Run(ctx)

	if exists(f.releaseMarkerPath()) {
		t.Fatal("the release should wait on the crashed recording")
	}
	held := recovery.AdoptedRowsHeldBefore()
	if !f.keptRow(row).AdoptedBefore(held) {
		t.Errorf("held before %d while the release waits, want row %d held", held, row)
	}
	if f.keptRow(underTheFloor).AdoptedBefore(held) {
		t.Errorf("held before %d, want the row adopted under the archive's floor left to retention", held)
	}
	if _, err := f.raw().ExecContext(ctx, `DROP TRIGGER fail_matches`); err != nil {
		t.Fatal(err)
	}

	next := f.newRecovery()
	next.Run(ctx)

	f.wantReleased(row)
	if got := next.AdoptedRowsHeldBefore(); got != math.MinInt64 {
		t.Errorf("held before %d once the release has run, want nothing held", got)
	}
}

// With the release already done, by either app, a boot still owes the rows adopted past the floors, so
// every adopted row is held until the release has looked, and then none is. With no data folder to do
// it in, no row is ever held.
func TestWithTheReleaseDoneRetentionIsHeldOnlyUntilTheBootHasLooked(t *testing.T) {
	for _, owed := range []string{"marker there", "no data folder"} {
		t.Run(owed, func(t *testing.T) {
			f := newFixture(t)
			videos := f.chooseVideoDir("Videos")
			f.adoptedBeforeTheFloors(
				modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo())
			dataDir := f.dataDir()
			if owed == "marker there" {
				writeFile(t, f.releaseMarkerPath(), `{"version":1,"releasedAtMs":1763100000000,"rows":0}`)
			} else {
				dataDir = ""
			}
			recovery := NewRecovery(RecoveryOptions{
				Store:    f.store,
				Settings: f.settings,
				Lock:     &sync.Mutex{},
				Now:      func() int64 { return time.Now().UnixMilli() },
				Logger:   slog.New(slog.NewTextHandler(f.logs, nil)),
				DataDir:  dataDir,
			})

			want := int64(math.MaxInt64)
			if dataDir == "" {
				want = math.MinInt64
			}
			if got := recovery.AdoptedRowsHeldBefore(); got != want {
				t.Fatalf("held before %d once the Recovery is built, want %d", got, want)
			}
			recovery.Run(ctx)
			if got := recovery.AdoptedRowsHeldBefore(); got != math.MinInt64 {
				t.Errorf("held before %d after the boot, want nothing held", got)
			}
		})
	}
}

// releaseMarkerFrom writes the marker as 0.1.x does, with Jackson's pretty printer.
func (f *fixture) releaseMarkerFrom(releasedAtMs int64, rows int, retry ...int64) string {
	f.t.Helper()
	content := fmt.Sprintf("{\r\n  \"version\" : 1,\r\n  \"releasedAtMs\" : %d,\r\n  \"rows\" : %d", releasedAtMs, rows)
	if len(retry) > 0 {
		ids := make([]string, len(retry))
		for i, id := range retry {
			ids[i] = fmt.Sprint(id)
		}
		content += ",\r\n  \"retry\" : [ " + strings.Join(ids, ", ") + " ]"
	}
	content += "\r\n}"
	writeFile(f.t, f.releaseMarkerPath(), content)
	return content
}

func (f *fixture) clipsCut(parentID int64) {
	f.t.Helper()
	if _, err := f.raw().ExecContext(ctx, `UPDATE clips SET status = 'ready' WHERE parent_match_id = ?`, parentID); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) wantMarker(releasedAtMs int64, rows int, retry ...int64) {
	f.t.Helper()
	marker := f.releaseMarker()
	want := map[string]string{"version": "1", "releasedAtMs": fmt.Sprint(releasedAtMs), "rows": fmt.Sprint(rows)}
	if len(retry) > 0 {
		content, _ := json.Marshal(retry)
		want["retry"] = string(content)
	}
	got := map[string]string{}
	for key, value := range marker {
		var compact bytes.Buffer
		if err := json.Compact(&compact, value); err != nil {
			f.t.Fatal(err)
		}
		got[key] = compact.String()
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		f.t.Fatalf("marker = %v, want %v", got, want)
	}
}

// 0.1.x kept a row back from its release while a clip was being cut from it, and listed it in the
// marker's retry list. The marker is there, but the release isn't done: until the clip is cut the row
// waits, held from retention until the boot has looked, with the marker as it was, and the first boot
// after the clip is cut decides it again by the same rules and drops the list.
func TestARowTheOtherAppKeptForAClipBeingCutIsDecidedAgainOnceItIsCut(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	releasedAt := time.Now().Add(-24 * time.Hour).UnixMilli()
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo())
	cutting := f.adoptedBeforeTheFloors(personal, aMonthAgo())
	f.clipStillToCut(cutting)
	content := f.releaseMarkerFrom(releasedAt, 3, cutting)

	waiting := f.newRecovery()
	if !f.keptRow(cutting).AdoptedBefore(waiting.AdoptedRowsHeldBefore()) {
		t.Fatal("the row in the retry list should be held from retention until the boot has looked")
	}
	waiting.Run(ctx)

	if row := f.keptRow(cutting); row.VideoPath != personal {
		t.Fatalf("the row = %+v, want it kept on its file while the clip is cut", row)
	}
	if got, err := os.ReadFile(f.releaseMarkerPath()); err != nil || string(got) != content {
		t.Errorf("marker = %q, %v, want it as it was while the row waits", got, err)
	}
	f.clipsCut(cutting)

	f.newRecovery().Run(ctx)

	if row := f.keptRow(cutting); row.VideoPath != "" {
		t.Errorf("the row = %+v, want its video dropped, kept for its clip", row)
	}
	wantUntouched(t, personal)
	f.wantMarker(releasedAt, 4)
}

// The release here does the same: a row it keeps only for a clip being cut goes in the retry list, and
// a later boot takes it up.
func TestTheReleaseListsARowItKeepsForAClipBeingCutAndALaterBootTakesItUp(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo())
	bare := f.adoptedBeforeTheFloors(personal, aMonthAgo())
	other := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-02 18-30-12.mkv"), "the user's own too"), longAgo())
	cutting := f.adoptedBeforeTheFloors(other, aMonthAgo())
	f.clipStillToCut(cutting)

	f.newRecovery().Run(ctx)

	f.wantReleased(bare)
	var releasedAt int64
	if err := json.Unmarshal(f.releaseMarker()["releasedAtMs"], &releasedAt); err != nil {
		t.Fatal(err)
	}
	f.wantMarker(releasedAt, 1, cutting)
	f.clipsCut(cutting)

	f.newRecovery().Run(ctx)

	if row := f.keptRow(cutting); row.VideoPath != "" {
		t.Errorf("the row = %+v, want its video dropped", row)
	}
	wantUntouched(t, personal, other)
	f.wantMarker(releasedAt, 2)
}

// An id in the retry list whose row was created after the release is another row under a reused id,
// so it is left alone, and the list, with nothing left in it, is dropped.
func TestARetryIDARowCreatedSinceTheReleaseReusesIsLeftAlone(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	releasedAt := aMonthAgo() - 24*60*60_000
	reused := f.adoptedBeforeTheFloors(
		modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "a crash orphan"), longAgo()), aMonthAgo())
	f.releaseMarkerFrom(releasedAt, 3, reused)

	f.newRecovery().Run(ctx)

	if row := f.keptRow(reused); row.VideoPath == "" {
		t.Errorf("the row = %+v, want it kept", row)
	}
	f.wantMarker(releasedAt, 3)
}

// libraryPastTheFloors gives the video folder a floor a day ago and two adopted rows: one from before
// that floor, which no release looks at once the one-time release is done, and one a build without
// the floors adopted past it, which every boot releases.
func (f *fixture) libraryPastTheFloors() (floor, beforeTheFloor, pastTheFloor int64) {
	f.t.Helper()
	videos := f.chooseVideoDir("Videos")
	floor = time.Now().Add(-24 * time.Hour).UnixMilli()
	f.seedAdoptionFloor(videos, floor)
	beforeTheFloor = f.adoptedBeforeTheFloors(
		modifiedAt(f.t, writeFile(f.t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo()), aMonthAgo())
	pastTheFloor = f.adoptedBeforeTheFloors(
		modifiedAt(f.t, writeFile(f.t, filepath.Join(videos, "2024-05-02 18-30-12.mkv"), "the user's own too"), longAgo()), floor+60*60_000)
	return floor, beforeTheFloor, pastTheFloor
}

// A marker that is there but can't be read counts as a release done with no rows to decide again, as
// the other app reads it: nothing it might have listed is decided again, the rows adopted past the
// floors still go, retention is held off nothing once the boot has looked, and the file is never
// rewritten.
func TestAMarkerThatCannotBeReadCountsAsDoneWithNothingToDecideAgain(t *testing.T) {
	for name, content := range map[string]string{
		"not json":                          "not json",
		"trailing content":                  `{"version":1,"releasedAtMs":1763100000000,"rows":0} {}`,
		"not an object":                     `[1763100000000, 0]`,
		"no releasedAtMs":                   `{"version":1,"rows":0,"retry":[%d]}`,
		"a fractional releasedAtMs":         `{"version":1,"releasedAtMs":1763100000000.5,"rows":0,"retry":[%d]}`,
		"a releasedAtMs written as a float": `{"version":1,"releasedAtMs":1763100000000.0,"rows":0,"retry":[%d]}`,
		"a releasedAtMs past 64 bits":       `{"version":1,"releasedAtMs":99999999999999999999,"rows":0,"retry":[%d]}`,
		"no rows":                           `{"version":1,"releasedAtMs":1763100000000,"retry":[%d]}`,
		"a quoted row count":                `{"version":1,"releasedAtMs":1763100000000,"rows":"0","retry":[%d]}`,
		"a row count past 32 bits":          `{"version":1,"releasedAtMs":1763100000000,"rows":4294967296,"retry":[%d]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, beforeTheFloor, pastTheFloor := f.libraryPastTheFloors()
			if strings.Contains(content, "%d") {
				content = fmt.Sprintf(content, beforeTheFloor)
			}
			writeFile(t, f.releaseMarkerPath(), content)

			recovery := f.newRecovery()
			recovery.Run(ctx)

			if row := f.keptRow(beforeTheFloor); row.VideoPath == "" {
				t.Errorf("row %d = %+v, want it kept: an unreadable marker lists no rows to decide again", beforeTheFloor, row)
			}
			f.wantReleased(pastTheFloor)
			if got := recovery.AdoptedRowsHeldBefore(); got != math.MinInt64 {
				t.Errorf("held before %d once the boot has looked, want nothing held", got)
			}
			if got, err := os.ReadFile(f.releaseMarkerPath()); err != nil || string(got) != content {
				t.Errorf("marker = %q, %v, want it untouched", got, err)
			}
			if !strings.Contains(f.logs.text(), "could not read the record of the release") {
				t.Errorf("no warning logged:\n%s", f.logs.text())
			}
		})
	}
}

// The retry list is read as leniently as the other app reads it: an entry that isn't a whole number is
// passed over and the rest are decided again, and a retry that isn't a list lists nothing. Either way
// the marker itself reads, so no warning is logged.
func TestTheRetryListPassesOverWhatIsntAnID(t *testing.T) {
	for name, tc := range map[string]struct {
		retry   string
		decided bool
	}{
		"ids among other entries": {retry: `["7", 7.0, 1e1, null, {}, [1], 99999999999999999999, %d]`, decided: true},
		"a number":                {retry: `%d`},
		"a string":                {retry: `"%d"`},
		"an object":               {retry: `{"id":%d}`},
		"null":                    {retry: `null`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			floor, beforeTheFloor, pastTheFloor := f.libraryPastTheFloors()
			retry := tc.retry
			if strings.Contains(retry, "%d") {
				retry = fmt.Sprintf(retry, beforeTheFloor)
			}
			content := fmt.Sprintf(`{"version":1,"releasedAtMs":%d,"rows":5,"retry":%s}`, floor+60_000, retry)
			writeFile(t, f.releaseMarkerPath(), content)

			f.newRecovery().Run(ctx)

			f.wantReleased(pastTheFloor)
			if tc.decided {
				f.wantReleased(beforeTheFloor)
				f.wantMarker(floor+60_000, 6)
			} else {
				if row := f.keptRow(beforeTheFloor); row.VideoPath == "" {
					t.Errorf("row %d = %+v, want it kept", beforeTheFloor, row)
				}
				if got, err := os.ReadFile(f.releaseMarkerPath()); err != nil || string(got) != content {
					t.Errorf("marker = %q, %v, want it untouched", got, err)
				}
			}
			if strings.Contains(f.logs.text(), "could not read the record of the release") {
				t.Errorf("a readable marker was taken as unreadable:\n%s", f.logs.text())
			}
		})
	}
}

// 0.1.x from before the floors, run again on this data folder after them, adopted the user's own
// recordings by name: their files predate their folders' floors and their rows came after. A boot with
// the release done takes those rows out too, by the same rules. A crash orphan this app adopted under
// the floor, and a row adopted before a folder's floor, are left alone.
func TestARowAdoptedPastTheFloorsIsReleasedOnABootAfterTheRelease(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	floor := time.Now().Add(-24 * time.Hour).UnixMilli()
	f.seedAdoptionFloor(videos, floor)
	f.seedAdoptionFloor(archive, floor)
	content := f.releaseMarkerFrom(floor+60_000, 2)
	afterTheFloors := floor + 60*60_000
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "the user's own"), longAgo())
	pastTheFloor := f.adoptedBeforeTheFloors(personal, afterTheFloors)
	source := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-06-01 18-30-12.mp4"), "the user's own, moved"), longAgo())
	moved := f.adoptedBeforeTheFloors(source, afterTheFloors)
	movedFile := modifiedAt(t, writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-2024-06-01 18-30-12.mp4", moved)), "the user's own, moved"), longAgo())
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	f.moveRowTo(moved, movedFile, "")
	orphan := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 09-00-00.mp4"), "a crash orphan"), floor+60_000)
	underTheFloor := f.adoptedBeforeTheFloors(orphan, afterTheFloors)
	older := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-02 18-30-12.mkv"), "adopted before the floor"), longAgo())
	beforeTheFloor := f.adoptedBeforeTheFloors(older, floor-60_000)

	recovery := f.newRecovery()
	if !f.keptRow(pastTheFloor).AdoptedBefore(recovery.AdoptedRowsHeldBefore()) {
		t.Fatal("a row adopted past the floors should be held from retention until the boot has looked")
	}
	recovery.Run(ctx)

	f.wantReleased(pastTheFloor)
	f.wantReleased(moved)
	for _, id := range []int64{underTheFloor, beforeTheFloor} {
		if row := f.keptRow(id); row.VideoPath == "" {
			t.Errorf("row %d = %+v, want it kept", id, row)
		}
	}
	wantUntouched(t, personal, movedFile, orphan, older)
	if got := recovery.AdoptedRowsHeldBefore(); got != math.MinInt64 {
		t.Errorf("held before %d once the boot has looked, want nothing held", got)
	}
	if got, err := os.ReadFile(f.releaseMarkerPath()); err != nil || string(got) != content {
		t.Errorf("marker = %q, %v, want it as it was: it counts only the one-time release", got, err)
	}
}
