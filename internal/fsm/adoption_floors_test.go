package fsm

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

func (b *syncBuffer) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (f *fixture) floorsPath() string { return filepath.Join(f.dataDir(), adoptionFloorsFile) }

// storedFloor reads root's floor back from the file as plain JSON, the way the other app would. No
// file holds no floor.
func (f *fixture) storedFloor(root string) (int64, bool) {
	f.t.Helper()
	content, err := os.ReadFile(f.floorsPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var doc struct {
		Version int              `json:"version"`
		Floors  map[string]int64 `json:"floors"`
	}
	if err := json.Unmarshal(content, &doc); err != nil {
		f.t.Fatalf("floors file %q: %v", content, err)
	}
	if doc.Version != 1 {
		f.t.Fatalf("version = %d", doc.Version)
	}
	floor, ok := doc.Floors[adoptionFloorKey(root)]
	return floor, ok
}

func (f *fixture) wantNoRows() {
	f.t.Helper()
	if rows := f.matches(); len(rows) != 0 {
		f.t.Fatalf("rows = %+v, want none adopted", rows)
	}
}

func wantUntouched(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if !exists(path) {
			t.Errorf("%s is gone", path)
		}
	}
}

func modifiedAt(t *testing.T, path string, ms int64) string {
	t.Helper()
	setModified(t, path, time.UnixMilli(ms))
	return path
}

func longAgo() int64 { return time.Date(2024, 5, 1, 18, 30, 12, 0, time.UTC).UnixMilli() }

// The reviewed case: recording pointed at the folder the user's own OBS saves into. Its names pass
// the basename gate, and adopting them would hand years of personal recordings to retention.
func TestAnOldOBSNamedFileInANewlyChosenVideoFolderIsNeverAdopted(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2024-05-01 18-30-12.mkv"), "a personal recording"), longAgo())
	recent := writeFile(t, filepath.Join(videos, "2026-11-01 20-00-00 (2).mp4"), "made ten minutes before the folder was chosen")
	makeStale(t, recent)
	before := time.Now().UnixMilli()

	f.newRecovery().Run(ctx)
	f.newRecovery().Run(ctx) // and not on a later boot either

	f.wantNoRows()
	wantUntouched(t, personal, recent)
	if floor, ok := f.storedFloor(videos); !ok || floor < before {
		t.Fatalf("floor = %d, %v, want one set at the first scan (>= %d)", floor, ok, before)
	}
}

func TestAnOldOBSNamedFileInANewlyAddedArchiveFolderIsNeverAdopted(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	archive := f.chooseArchive("Videos")
	personal := modifiedAt(t, writeFile(t, filepath.Join(archive, "2024-05-01 18-30-12.mkv"), "a personal recording"), longAgo())
	// Leading digits read as a match id with no row, so this goes the import path too.
	prefixed := writeFile(t, filepath.Join(archive, "12-2026-11-01 20-00-00.mp4"), "another personal recording")
	makeStale(t, prefixed)

	f.newRecovery().Run(ctx)
	f.newRecovery().Run(ctx)

	f.wantNoRows()
	wantUntouched(t, personal, prefixed)
	if _, ok := f.storedFloor(archive); !ok {
		t.Fatal("the archive folder has no floor")
	}
}

// A crash orphan written after its folder's floor is what the scan exists for, and is still adopted:
// from exactly the floor on, in the video folder and on an archive drive alike.
func TestAnOrphanWrittenSinceTheFloorIsAdopted(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	floor := time.Now().Add(-time.Hour).UnixMilli()
	f.newRecoveryAt(func() int64 { return floor }).Run(ctx) // the boot that first read both folders

	atFloor := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "crash orphan"), floor)
	beforeFloor := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 09-00-00.mp4"), "personal"), floor-1)
	archived := modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-14 10-30-00.mkv"), "loose archive copy"), floor+30*60_000)
	archivedBefore := modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-14 08-00-00.mkv"), "personal"), floor-60_000)

	f.newRecovery().Run(ctx)

	for _, adopted := range []string{atFloor, archived} {
		if row := f.rowFor(adopted); row == nil || row.EnrichmentState != "gsi_only" {
			t.Errorf("%s: row = %+v, want it adopted", adopted, row)
		}
	}
	for _, left := range []string{beforeFloor, archivedBefore} {
		if f.rowFor(left) != nil {
			t.Errorf("%s predates its folder's floor and was adopted", left)
		}
	}
	if rows := f.matches(); len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	wantUntouched(t, beforeFloor, archivedBefore)
}

func (f *fixture) removeArchive(id string) {
	f.t.Helper()
	err := f.settings.Update(func(s *settings.Settings) {
		var kept []settings.StorageLocation
		for _, location := range s.StorageLocations {
			if location.ID != id {
				kept = append(kept, location)
			}
		}
		s.StorageLocations = kept
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

// Recording moves off the user's Videos folder and later back. Meanwhile their own OBS kept saving
// there, all of it newer than the floor Videos had the first time, so that floor must not come back.
func TestAVideoFolderChosenAgainAdoptsNothingItGainedMeanwhile(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	first := time.Now().Add(-time.Hour).UnixMilli()
	f.newRecoveryAt(func() int64 { return first }).Run(ctx)
	f.chooseVideoDir("Dota2RecGo")
	f.newRecoveryAt(func() int64 { return first + 60_000 }).Run(ctx) // a boot that records elsewhere
	if floor, ok := f.storedFloor(videos); ok {
		t.Fatalf("Videos kept its floor %d after it stopped being the recording folder", floor)
	}
	gained := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 12-00-00.mp4"), "the user's own OBS"), first+30*60_000)
	f.chooseVideoDir("Videos")
	before := time.Now().UnixMilli()

	f.newRecovery().Run(ctx)

	f.wantNoRows()
	wantUntouched(t, gained)
	if floor, ok := f.storedFloor(videos); !ok || floor < before {
		t.Fatalf("floor = %d, %v, want a new one from this scan (>= %d)", floor, ok, before)
	}
}

func TestAnArchiveAddedBackAdoptsNothingItGainedMeanwhile(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.chooseArchive("hdd")
	first := time.Now().Add(-time.Hour).UnixMilli()
	f.newRecoveryAt(func() int64 { return first }).Run(ctx)
	f.removeArchive("hdd")
	f.newRecoveryAt(func() int64 { return first + 60_000 }).Run(ctx)
	if floor, ok := f.storedFloor(archive); ok {
		t.Fatalf("the removed archive kept its floor %d", floor)
	}
	gained := modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-14 12-00-00.mkv"), "the user's own OBS"), first+30*60_000)
	f.chooseArchive("hdd")

	f.newRecovery().Run(ctx)

	f.wantNoRows()
	wantUntouched(t, gained)
	if floor, ok := f.storedFloor(videos); !ok || floor != 0 {
		t.Errorf("video floor = %d, %v, want the folder that stayed a root to keep its floor", floor, ok)
	}
}

// An archive drive that is configured but unplugged is still a root: it keeps its floor, and what the
// recorder left on it is adopted once it's back.
func TestAnUnpluggedArchiveKeepsItsFloor(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	archive := f.chooseArchive("hdd")
	first := time.Now().Add(-time.Hour).UnixMilli()
	f.newRecoveryAt(func() int64 { return first }).Run(ctx)
	if err := os.RemoveAll(archive); err != nil {
		t.Fatal(err)
	}
	f.newRecoveryAt(func() int64 { return first + 60_000 }).Run(ctx)
	if floor, ok := f.storedFloor(archive); !ok || floor != first {
		t.Fatalf("floor = %d, %v, want %d kept while the drive is away", floor, ok, first)
	}
	leftover := modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-14 12-00-00.mkv"), "crash orphan"), first+30*60_000)

	f.newRecovery().Run(ctx)

	if row := f.rowFor(leftover); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("row = %+v, want the leftover adopted", row)
	}
}

// The first boot after the folders are chosen runs on a clock years behind (a reset CMOS battery,
// before time sync). A first floor at that clock would sit before every file the folders hold, and
// from the next boot on, once the clock is right, all of them would pass. Kept after the newest file
// each folder holds, the floor admits none of them, and stays where it is once the clock is right.
func TestAFirstFloorIsKeptAfterTheFilesItsFolderHolds(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	yesterday := time.Now().Add(-24 * time.Hour).UnixMilli()
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-15 18-30-12.mkv"), "the user's own"), yesterday)
	older := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 18-30-12.mp4"), "the user's own"), yesterday-60_000)
	foreign := modifiedAt(t, writeFile(t, filepath.Join(videos, "holiday.mp4"), "not a recorder name"), yesterday+60_000)
	archived := modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-15 19-00-00.mp4"), "the user's own"), yesterday+30_000)

	f.newRecoveryAt(longAgo).Run(ctx)

	if floor, ok := f.storedFloor(videos); !ok || floor != yesterday+1 {
		t.Errorf("video floor = %d, %v, want %d: just after the newest recorder-named file", floor, ok, yesterday+1)
	}
	if floor, ok := f.storedFloor(archive); !ok || floor != yesterday+30_001 {
		t.Errorf("archive floor = %d, %v, want %d", floor, ok, yesterday+30_001)
	}

	f.newRecovery().Run(ctx) // the clock is right again

	f.wantNoRows()
	wantUntouched(t, personal, older, foreign, archived)
	if floor, ok := f.storedFloor(videos); !ok || floor != yesterday+1 {
		t.Errorf("video floor = %d, %v, want %d kept", floor, ok, yesterday+1)
	}
}

// An archive drive that isn't plugged in when it's first a root can't show what it holds, so it gets
// no floor until a boot that can read it, and that floor then starts after what it holds.
func TestARootThatCannotBeReadGetsItsFirstFloorOnABootThatCan(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.chooseArchive("usb")
	if err := os.RemoveAll(archive); err != nil {
		t.Fatal(err)
	}
	first := time.Now().Add(-time.Hour).UnixMilli()

	f.newRecoveryAt(func() int64 { return first }).Run(ctx)

	if floor, ok := f.storedFloor(archive); ok {
		t.Fatalf("the unplugged archive got the floor %d", floor)
	}
	if floor, ok := f.storedFloor(videos); !ok || floor != 0 {
		t.Fatalf("video floor = %d, %v, want 0 kept", floor, ok)
	}
	// Used on another PC meanwhile, whose OBS saved there with its default names.
	elsewhere := modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-16 09-00-00.mp4"), "the user's own"),
		time.Now().Add(-30*time.Minute).UnixMilli())
	before := time.Now().UnixMilli()

	f.newRecovery().Run(ctx)

	f.wantNoRows()
	wantUntouched(t, elsewhere)
	if floor, ok := f.storedFloor(archive); !ok || floor < before {
		t.Fatalf("archive floor = %d, %v, want one from the boot that read it (>= %d)", floor, ok, before)
	}
}

// The link reads only the video folder, so it must not take the other roots' floors with it. Only
// the scan that reads every root drops the floor of a folder that isn't one.
func TestOnlyTheFullScanDropsFloors(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	archive := f.configureArchive("hdd")
	elsewhere := filepath.Join(f.dir, "elsewhere")
	f.seedAdoptionFloor(elsewhere, 123)
	crashed := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-06-28 14-30-15.mp4"), "partial recording"), 5_000)
	f.openSession(sessionRow("session-crash", int64Ptr(1234)))
	recovery := f.newRecovery()

	recovery.RecoverJournal(ctx)

	if rows := f.matches(); len(rows) != 1 || rows[0].VideoPath != crashed {
		t.Fatalf("rows = %+v, want the crashed session linked to its file", rows)
	}
	if _, ok := f.storedFloor(archive); !ok {
		t.Error("the link dropped the archive's floor")
	}
	if floor, ok := f.storedFloor(elsewhere); !ok || floor != 123 {
		t.Errorf("the link dropped a floor: %d, %v", floor, ok)
	}

	recovery.ReconcileFolders(ctx)

	if _, ok := f.storedFloor(elsewhere); ok {
		t.Error("the full scan kept the floor of a folder that isn't a root")
	}
	if _, ok := f.storedFloor(archive); !ok {
		t.Error("the full scan dropped a root's floor")
	}
}

// The file 0.1.x writes, laid out the way its Jackson pretty printer lays it out, and this app's
// additions read back as plain JSON.
func TestTheFloorsFileIsTheFormatBothAppsKeep(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	floor := time.Now().Add(-time.Hour).UnixMilli()
	key, err := json.Marshal(adoptionFloorKey(videos))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.floorsPath(), "{\r\n  \"version\" : 1,\r\n  \"floors\" : {\r\n    "+string(key)+" : "+strconv.FormatInt(floor, 10)+"\r\n  }\r\n}")
	adopted := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "crash orphan"), floor+60_000)
	left := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 09-00-00.mp4"), "personal"), floor-60_000)

	f.newRecovery().Run(ctx)

	if f.rowFor(adopted) == nil {
		t.Error("the orphan written after the stored floor was not adopted")
	}
	if f.rowFor(left) != nil {
		t.Error("the file older than the stored floor was adopted")
	}
	if got, ok := f.storedFloor(videos); !ok || got != floor {
		t.Errorf("video floor = %d, %v, want the stored %d kept", got, ok, floor)
	}
	if _, ok := f.storedFloor(archive); !ok {
		t.Error("the archive's new floor was not added")
	}
}

func TestACorruptFloorsFileAdoptsNothingOld(t *testing.T) {
	for name, content := range map[string]string{
		"not json":           `not json`,
		"empty":              ``,
		"null":               `null`,
		"an array":           `[]`,
		"another version":    `{"version":2,"floors":{}}`,
		"a string version":   `{"version":"1","floors":{}}`,
		"no floors":          `{"version":1}`,
		"null floors":        `{"version":1,"floors":null}`,
		"a fractional floor": `{"version":1,"floors":{"c:\\x":1.5}}`,
		"an exponent floor":  `{"version":1,"floors":{"c:\\x":1e3}}`,
		"a null floor":       `{"version":1,"floors":{"c:\\x":null}}`,
		"a string floor":     `{"version":1,"floors":{"c:\\x":"0"}}`,
		"capitalised keys":   `{"Version":1,"Floors":{}}`,
		"trailing garbage":   `{"version":1,"floors":{}} x`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			videos := f.videoDir() // floored since the epoch, until the file breaks
			orphan := writeFile(t, filepath.Join(videos, "2026-06-28 14-30-15.mp4"), "would be adopted")
			makeStale(t, orphan)
			writeFile(t, f.floorsPath(), content)
			if _, err := readAdoptionFloors(f.floorsPath()); err == nil {
				t.Fatal("read as valid")
			}
			before := time.Now().UnixMilli()

			f.newRecovery().Run(ctx)

			f.wantNoRows()
			wantUntouched(t, orphan)
			if floor, ok := f.storedFloor(videos); !ok || floor < before {
				t.Fatalf("floor = %d, %v, want it reset to the scan (>= %d)", floor, ok, before)
			}
		})
	}
}

// A floor that can't be saved might not be there next boot, so a scan that couldn't save its floors
// adopts nothing, even from a folder whose floor it read.
func TestAScanThatCannotSaveItsFloorsAdoptsNothing(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	f.chooseArchive("hdd") // new, so the scan has a floor to save
	orphan := writeFile(t, filepath.Join(videos, "2026-06-28 14-30-15.mp4"), "would be adopted")
	makeStale(t, orphan)
	if err := os.MkdirAll(f.floorsPath()+".tmp", 0o755); err != nil { // the temp file can't be written
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	f.wantNoRows()
	wantUntouched(t, orphan)
	if !strings.Contains(f.logs.text(), "could not save the orphan adoption floors") {
		t.Errorf("no warning logged:\n%s", f.logs.text())
	}
}

func TestWithoutADataFolderNothingIsAdoptedOrLinked(t *testing.T) {
	f := newFixture(t)
	videos := f.videoDir()
	orphan := writeFile(t, filepath.Join(videos, "2026-06-28 14-30-15.mp4"), "would be adopted")
	makeStale(t, orphan)
	crashed := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-06-28 15-00-00.mp4"), "would be linked"), 5_000)
	f.openSession(sessionRow("session-crash", int64Ptr(1234)))
	recovery := f.newRecovery()
	recovery.dataDir = ""

	recovery.Run(ctx)

	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != "" {
		t.Fatalf("rows = %+v, want only the journal's row, without a video", rows)
	}
	wantUntouched(t, orphan, crashed)
}

// The link window is minutes wide around a crashed session, and the user's own recording can sit in
// it: a link makes a file a match's video just as an import does.
func TestLinkingRefusesANameThisRecorderDoesNotWrite(t *testing.T) {
	f := newFixture(t)
	foreign := modifiedAt(t, writeFile(t, filepath.Join(f.videoDir(), "crashed.mp4"), "the user's own video"), 5_000)
	f.openSession(sessionRow("session-crash", int64Ptr(1234)))

	f.newRecovery().Run(ctx)

	f.wantJournalRowWithoutVideo(1234)
	wantUntouched(t, foreign)
}

func TestLinkingRefusesAFileOlderThanTheFloor(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	f.seedAdoptionFloor(videos, 5_500)
	old := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-06-28 14-30-15.mp4"), "in the window, before the floor"), 5_000)
	f.openSession(sessionRow("session-crash", int64Ptr(1234)))

	f.newRecovery().Run(ctx)

	f.wantJournalRowWithoutVideo(1234)
	wantUntouched(t, old)
}

// crashedHalfAnHourAgo journals a recording that started 30 minutes ago and was last updated 20
// minutes ago, with no path: OBS reveals it only at the stop that never came.
func (f *fixture) crashedHalfAnHourAgo(videoPath string) (startedMs, updatedMs int64) {
	f.t.Helper()
	now := time.Now().UnixMilli()
	row := sessionRow("session-crash", int64Ptr(1234))
	row.State = "recording"
	row.RecordConfirmedWallMs, row.RecordStartedWallMs = now-30*60_000, now-30*60_000
	row.OpenedAt, row.UpdatedAt = now-31*60_000, now-20*60_000
	row.VideoPath = videoPath
	f.openSession(row)
	return row.RecordStartedWallMs, row.UpdatedAt
}

// The upgrade boot after a crash mid-match (or the first boot in a newly chosen folder) gives the
// video folder its first floor in the same boot that recovers the pathless journal. The journal is
// evidence of recording from its start, so the link reaches back there, less the link grace, and the
// file is linked rather than turned away for good. The stored floor is still the scan's, so the
// import takes nothing else from before it, and archives start at the scan too.
func TestANewVideoFolderLinksItsPathlessJournalsFileFromBeforeItsFloor(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	started, updated := f.crashedHalfAnHourAgo("")
	crashed := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "the crashed recording"), updated)
	older := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 09-00-00.mp4"), "the user's own"), started-linkWindowGraceMS-60_000)
	// The user's own OBS, after the crashed match's window and before this boot: past the link's reach,
	// and before the folder's floor, so nothing may adopt it.
	personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-20-00.mp4"), "the user's own"),
		time.Now().Add(-10*time.Minute).UnixMilli())
	archived := modifiedAt(t, writeFile(t, filepath.Join(archive, "2026-11-14 09-50-00.mkv"), "the user's own"), started)
	scanStart := time.Now().UnixMilli()

	f.newRecovery().Run(ctx)

	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != crashed || rows[0].DotaMatchID == nil || *rows[0].DotaMatchID != 1234 {
		t.Fatalf("rows = %+v, want the journal's row linked to its file", rows)
	}
	wantUntouched(t, older, personal, archived)
	if floor, ok := f.storedFloor(videos); !ok || floor < scanStart {
		t.Errorf("video floor = %d, %v, want the scan's (>= %d)", floor, ok, scanStart)
	}
	if floor, ok := f.storedFloor(archive); !ok || floor < scanStart {
		t.Errorf("archive floor = %d, %v, want the scan's (>= %d)", floor, ok, scanStart)
	}
}

func TestAFirstVideoFloorIsTheScanWithoutAPathlessJournal(t *testing.T) {
	for name, journal := range map[string]bool{"no journal": false, "a journal with its path": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			videos := f.chooseVideoDir("Videos")
			started := time.Now().Add(-30 * time.Minute).UnixMilli()
			if journal {
				own := writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "the journal's own recording")
				started, _ = f.crashedHalfAnHourAgo(own)
			}
			personal := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 09-55-00.mp4"), "the user's own"), started)
			scanStart := time.Now().UnixMilli()

			f.newRecovery().Run(ctx)

			if f.rowFor(personal) != nil {
				t.Error("a file from before the scan was adopted")
			}
			wantUntouched(t, personal)
			if floor, ok := f.storedFloor(videos); !ok || floor < scanStart {
				t.Errorf("floor = %d, %v, want the scan's (>= %d)", floor, ok, scanStart)
			}
		})
	}
}

// Only a first floor reaches back: a folder that already has one keeps it, journal or not.
func TestAPathlessJournalNeverLowersAnExistingFloor(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	existing := time.Now().Add(-10 * time.Minute).UnixMilli()
	f.seedAdoptionFloor(videos, existing)
	_, updated := f.crashedHalfAnHourAgo("")
	crashed := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "older than the floor"), updated)

	f.newRecovery().Run(ctx)

	f.wantJournalRowWithoutVideo(1234)
	wantUntouched(t, crashed)
	if floor, ok := f.storedFloor(videos); !ok || floor != existing {
		t.Errorf("floor = %d, %v, want %d kept", floor, ok, existing)
	}
}

// The recording folder is on a drive that isn't mounted yet at this boot. The crashed recording's
// file can't be looked for, so it stays in the journal and the folder gets no floor, while a
// recording whose path the journal has is recovered as usual. The boot that can read the folder gives
// it its first floor and reaches back for the file, which predates that floor.
func TestAPathlessRecordingWaitsForABootThatCanReadItsFolder(t *testing.T) {
	f := newFixture(t)
	usb := f.chooseVideoDir("usb")
	if err := os.RemoveAll(usb); err != nil {
		t.Fatal(err)
	}
	started, updated := f.crashedHalfAnHourAgo("")
	finished := writeFile(t, filepath.Join(f.dir, "old", "2026-11-14 08-00-00.mp4"), "a recording whose path the journal has")
	withPath := sessionRow("with-path", int64Ptr(999))
	withPath.RecordConfirmedWallMs, withPath.RecordStartedWallMs = started-60*60_000, started-60*60_000
	withPath.VideoPath = finished
	f.openSession(withPath)

	f.newRecovery().Run(ctx)

	if sessions := f.unfinished(); len(sessions) != 1 || sessions[0].SessionID != "session-crash" {
		t.Fatalf("sessions = %+v, want the pathless one left in the journal", sessions)
	}
	if rows := f.matches(); len(rows) != 1 || rows[0].VideoPath != finished {
		t.Fatalf("rows = %+v, want only the recording whose path the journal has", rows)
	}
	if floor, ok := f.storedFloor(usb); ok {
		t.Fatalf("the folder that couldn't be read got the floor %d", floor)
	}

	crashed := modifiedAt(t, writeFile(t, filepath.Join(usb, "2026-11-14 10-00-00.mp4"), "the crashed recording"), updated)
	scanStart := time.Now().UnixMilli()
	f.newRecovery().Run(ctx)

	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if row := f.rowFor(crashed); row == nil || row.DotaMatchID == nil || *row.DotaMatchID != 1234 {
		t.Fatalf("row = %+v, want the journal's row linked to its file", row)
	}
	if rows := f.matches(); len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if floor, ok := f.storedFloor(usb); !ok || floor < scanStart {
		t.Errorf("floor = %d, %v, want the scan's (>= %d)", floor, ok, scanStart)
	}
}

// The drive comes back between the journal's recovery, which couldn't read the folder, and the scan
// of the folders. The file the journal waits for must not be imported then as a row of its own: the
// next boot links it to its recording, with its hero, markers and match id. The folder's floor stays.
func TestAWaitingRecordingsFileIsNotImportedAsARowOfItsOwn(t *testing.T) {
	f := newFixture(t)
	usb := f.chooseVideoDir("usb")
	existing := time.Now().Add(-2 * time.Hour).UnixMilli()
	f.seedAdoptionFloor(usb, existing)
	if err := os.RemoveAll(usb); err != nil {
		t.Fatal(err)
	}
	_, updated := f.crashedHalfAnHourAgo("")
	recovery := f.newRecovery()

	recovery.RecoverJournal(ctx)
	crashed := modifiedAt(t, writeFile(t, filepath.Join(usb, "2026-11-14 10-00-00.mp4"), "the crashed recording"), updated)
	recovery.ReconcileFolders(ctx)

	f.wantNoRows()
	if sessions := f.unfinished(); len(sessions) != 1 {
		t.Fatalf("sessions = %+v, want the pathless one left in the journal", sessions)
	}
	if floor, ok := f.storedFloor(usb); !ok || floor != existing {
		t.Fatalf("floor = %d, %v, want %d kept", floor, ok, existing)
	}

	f.newRecovery().Run(ctx)

	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != crashed || rows[0].DotaMatchID == nil || *rows[0].DotaMatchID != 1234 {
		t.Fatalf("rows = %+v, want the journal's row linked to its file", rows)
	}
}

func (f *fixture) allowWrites(table string) {
	f.t.Helper()
	if _, err := f.raw().ExecContext(ctx, `DROP TRIGGER fail_`+table); err != nil {
		f.t.Fatal(err)
	}
}

// The boot that gives the video folder its first floor can't commit the pathless recording's
// recovery (a full disk, say), so the journal keeps it. Saved, that floor would put the file out of
// the next boot's reach; held back, the next boot reaches back for it again. The folder adopts
// nothing on the boot that held its floor, and the other roots' floors are saved.
func TestACrashedRecordingWhoseRecoveryFailsIsLinkedOnTheNextBoot(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	archive := f.chooseArchive("hdd")
	_, updated := f.crashedHalfAnHourAgo("")
	crashed := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "the crashed recording"), updated)
	f.failWrites("matches")

	f.newRecovery().Run(ctx)

	if sessions := f.unfinished(); len(sessions) != 1 {
		t.Fatalf("sessions = %+v, want the journal kept", sessions)
	}
	if floor, ok := f.storedFloor(videos); ok {
		t.Fatalf("the video folder's first floor %d was saved", floor)
	}
	if _, ok := f.storedFloor(archive); !ok {
		t.Fatal("the archive's floor was not saved")
	}
	f.allowWrites("matches")
	f.wantNoRows()

	f.newRecovery().Run(ctx)

	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != crashed || rows[0].DotaMatchID == nil || *rows[0].DotaMatchID != 1234 {
		t.Fatalf("rows = %+v, want the journal's row linked to its file", rows)
	}
	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if _, ok := f.storedFloor(videos); !ok {
		t.Error("the video folder has no floor")
	}
}

// The link needs no saved floor, so a boot whose floors file is blocked still gives a crashed
// recording its file; only the imports, which do need one, adopt nothing this boot.
func TestABootThatCannotSaveItsFloorsStillLinksItsCrashedRecording(t *testing.T) {
	f := newFixture(t)
	videos := f.chooseVideoDir("Videos")
	_, updated := f.crashedHalfAnHourAgo("")
	crashed := modifiedAt(t, writeFile(t, filepath.Join(videos, "2026-11-14 10-00-00.mp4"), "the crashed recording"), updated)
	if err := os.MkdirAll(f.floorsPath()+".tmp", 0o755); err != nil { // the temp file can't be written
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != crashed || rows[0].DotaMatchID == nil || *rows[0].DotaMatchID != 1234 {
		t.Fatalf("rows = %+v, want the journal's row linked to its file", rows)
	}
	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if floor, ok := f.storedFloor(videos); ok {
		t.Errorf("floor = %d stored, want none", floor)
	}
}

// Only a folder that is set but can't be read is worth waiting for.
func TestWithNoVideoFolderSetAPathlessRecordingIsRecoveredAtOnce(t *testing.T) {
	f := newFixture(t)
	if err := f.settings.Update(func(s *settings.Settings) { s.VideoDir = "" }); err != nil {
		t.Fatal(err)
	}
	f.openSession(sessionRow("session-crash", int64Ptr(1234)))

	f.newRecovery().Run(ctx)

	f.wantJournalRowWithoutVideo(1234)
}

func (f *fixture) wantJournalRowWithoutVideo(dotaMatchID int64) {
	f.t.Helper()
	rows := f.matches()
	if len(rows) != 1 || rows[0].DotaMatchID == nil || *rows[0].DotaMatchID != dotaMatchID || rows[0].VideoPath != "" {
		f.t.Fatalf("rows = %+v, want the journal's row and no video", rows)
	}
	if sessions := f.unfinished(); len(sessions) != 0 {
		f.t.Fatalf("sessions = %+v", sessions)
	}
}

// 0.1.x's OrphanAdoptionFloorsTest pins the same rows, so the two apps name a folder the same way.
func TestAdoptionFloorKeysAreTheOnes01xBuilds(t *testing.T) {
	for root, want := range map[string]string{
		`C:\Users\X\Videos`:             `c:\users\x\videos`,
		`C:\Users\X\Videos\`:            `c:\users\x\videos`,
		`C:/Users/X/Videos//`:           `c:\users\x\videos`,
		`C:\Users\X\Videos\..\Videos\.`: `c:\users\x\videos`,
		`D:\`:                           `d:`,
		`\\NAS\Share\`:                  `\\nas\share`,
		`\\NAS\Share\Dota\`:             `\\nas\share\dota`,
		`C:\Users\ÉLODIE\Vidéos`:        `c:\users\élodie\vidéos`,
		`C:\İ\ΣΑΣ`:                      `c:\i\σασ`,
	} {
		if got := adoptionFloorKey(root); got != want {
			t.Errorf("adoptionFloorKey(%q) = %q, want %q", root, got, want)
		}
	}
}
