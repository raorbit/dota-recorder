package fsm

import (
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

func (f *fixture) newRecovery() *Recovery {
	return f.newRecoveryAt(func() int64 { return time.Now().UnixMilli() })
}

func (f *fixture) newRecoveryAt(now func() int64) *Recovery {
	return NewRecovery(RecoveryOptions{
		Store:    f.store,
		Settings: f.settings,
		Lock:     &sync.Mutex{},
		Now:      now,
		Logger:   slog.New(slog.NewTextHandler(f.logs, nil)),
		DataDir:  f.dataDir(),
	})
}

// dataDir is the folder settings.json is in, and so the one the adoption floors are kept in.
func (f *fixture) dataDir() string { return filepath.Join(f.dir, "data") }

// videoDir is a recording folder the recorder has had since before any file in it, so its floor
// admits every file and a test sees only the other gates.
func (f *fixture) videoDir() string {
	f.t.Helper()
	dir := f.chooseVideoDir("video")
	f.seedAdoptionFloor(dir, 0)
	return dir
}

// chooseVideoDir points recording at a folder no scan has read, so it has no floor yet.
func (f *fixture) chooseVideoDir(name string) string {
	f.t.Helper()
	dir := filepath.Join(f.dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := f.settings.Update(func(s *settings.Settings) { s.VideoDir = dir }); err != nil {
		f.t.Fatal(err)
	}
	return dir
}

// configureArchive adds an archive drive the recorder has had since before any file on it.
func (f *fixture) configureArchive(name string) string {
	f.t.Helper()
	dir := f.chooseArchive(name)
	f.seedAdoptionFloor(dir, 0)
	return dir
}

// chooseArchive adds an archive drive no scan has read.
func (f *fixture) chooseArchive(name string) string {
	f.t.Helper()
	dir := filepath.Join(f.dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	err := f.settings.Update(func(s *settings.Settings) {
		s.StorageLocations = append(s.StorageLocations, settings.StorageLocation{ID: name, Path: dir, CapGB: 100})
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return dir
}

// seedAdoptionFloor records root's floor as an earlier scan would have.
func (f *fixture) seedAdoptionFloor(root string, fromMs int64) {
	f.t.Helper()
	path := filepath.Join(f.dataDir(), adoptionFloorsFile)
	floors, err := readAdoptionFloors(path)
	if err != nil {
		f.t.Fatal(err)
	}
	floors[adoptionFloorKey(root)] = fromMs
	if err := writeAdoptionFloors(path, floors); err != nil {
		f.t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func setModified(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// makeStale ages a file past the quiescence window, so the scan treats it as a genuine crash orphan
// rather than a possibly live recording.
func makeStale(t *testing.T, path string) {
	t.Helper()
	setModified(t, path, time.Now().Add(-10*time.Minute))
}

func (f *fixture) openSession(row store.Session) {
	f.t.Helper()
	if err := f.store.OpenSession(ctx, row); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) appendEvent(sessionID string, event store.Event) {
	f.t.Helper()
	if _, err := f.store.AppendEvent(ctx, sessionID, event); err != nil {
		f.t.Fatal(err)
	}
}

func sessionRow(id string, dotaMatchID *int64) store.Session {
	return store.Session{
		SessionID:             id,
		SurrogateID:           "surrogate-" + id,
		State:                 "stopping",
		DotaMatchID:           dotaMatchID,
		Hero:                  "npc_dota_hero_puck",
		RecordConfirmedWallMs: 1_000,
		RecordStartedWallMs:   1_000,
		LastFrameWallMs:       int64Ptr(6_000),
		LastGameState:         postGameState,
		Kills:                 intPtr(1),
		Deaths:                intPtr(1),
		Assists:               intPtr(1),
		OpenedAt:              900,
		UpdatedAt:             6_000,
	}
}

func (f *fixture) insertMatch(videoPath, thumbPath string, size *int64) int64 {
	f.t.Helper()
	id, err := f.store.InsertMatch(ctx, store.NewMatch{
		EnrichmentState: "enriched",
		Hero:            "npc_dota_hero_puck",
		PlayedAt:        int64Ptr(1_000),
		VideoPath:       videoPath,
		ThumbPath:       thumbPath,
		FileSizeBytes:   size,
		CreatedAt:       1_000,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) insertClip(parentID int64, videoPath string, size *int64) int64 {
	f.t.Helper()
	var video sql.NullString
	if videoPath != "" {
		video = sql.NullString{String: videoPath, Valid: true}
	}
	var fileSize sql.NullInt64
	if size != nil {
		fileSize = sql.NullInt64{Int64: *size, Valid: true}
	}
	result, err := f.raw().ExecContext(ctx, `INSERT INTO clips
		(parent_match_id, kind, trigger_reason, start_offset_s, end_offset_s, video_path, file_size_bytes, status, created_at)
		VALUES (?, 'auto', 'rampage', 10.0, 30.0, ?, ?, 'ready', 1000)`, parentID, video, fileSize)
	if err != nil {
		f.t.Fatal(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) clip(id int64) store.Clip {
	f.t.Helper()
	clip, err := f.store.FindClip(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return clip
}

func (f *fixture) rowFor(path string) *store.Match {
	f.t.Helper()
	var found *store.Match
	for _, row := range f.matches() {
		if row.VideoPath == path {
			if found != nil {
				f.t.Fatalf("more than one row points at %s", path)
			}
			copied := row
			found = &copied
		}
	}
	return found
}

func TestRecoversAnUnfinishedJournalIntoAMatchAndDeletesTheJournal(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	video := writeFile(t, filepath.Join(f.dir, "recovered.mp4"), "recovered bytes")
	row := sessionRow("session-1", int64Ptr(99))
	row.Kills, row.Deaths, row.Assists = intPtr(4), intPtr(2), intPtr(10)
	row.VideoPath = video
	row.ThumbPath = "D:/thumb.jpg"
	f.openSession(row)
	f.appendEvent("session-1", store.Event{Type: "marker", WallMs: 2_000, GameClock: intPtr(120), CreatedAt: 2_001,
		PayloadJSON: `{"type":"kill","videoOffsetS":2.5,"gameClock":120,"label":"Kill","source":"gsi"}` + "\n"})
	f.appendEvent("session-1", store.Event{Type: "pause_open", WallMs: 3_000, CreatedAt: 3_001})
	f.appendEvent("session-1", store.Event{Type: "pause_close", WallMs: 4_500, CreatedAt: 4_501})

	f.newRecovery().Run(ctx)

	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if events := f.events_("session-1"); len(events) != 0 {
		t.Fatalf("events = %+v", events)
	}
	rows := f.matches()
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	match := rows[0]
	if *match.DotaMatchID != 99 || match.Hero != "npc_dota_hero_puck" || *match.Kills != 4 || *match.Deaths != 2 || *match.Assists != 10 ||
		match.VideoPath != video || *match.FileSizeBytes != fileSize(t, video) || *match.DurationS != 5 || *match.RecordStartedWallMs != 1_000 {
		t.Fatalf("match = %+v", match)
	}
	markers := f.markers(match.ID)
	if len(markers) != 1 || markers[0].Type != "kill" || markers[0].VideoOffsetS != 2.5 || *markers[0].GameClock != 120 || markers[0].Label != "Kill" || markers[0].Source != "gsi" {
		t.Fatalf("markers = %+v", markers)
	}
	pauses := f.pauses(match.ID)
	if len(pauses) != 1 || pauses[0].StartWall != 3_000 || *pauses[0].EndWall != 4_500 {
		t.Fatalf("pauses = %+v", pauses)
	}
}

func TestAnOpenPauseIsClosedToTheSessionUpdatedAtDuringRecovery(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	row := sessionRow("session-2", nil)
	row.State = "recording"
	row.UpdatedAt = 8_000
	f.openSession(row)
	f.appendEvent("session-2", store.Event{Type: "pause_open", WallMs: 5_000, CreatedAt: 5_001})

	f.newRecovery().Run(ctx)

	pauses := f.pauses(f.matches()[0].ID)
	if len(pauses) != 1 || *pauses[0].EndWall != 8_000 {
		t.Fatalf("pauses = %+v", pauses)
	}
}

func TestMarkerGameClockFallsBackToTheJournalEventsOwn(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	f.openSession(sessionRow("s", nil))
	f.appendEvent("s", store.Event{Type: "marker", WallMs: 1, GameClock: intPtr(77), CreatedAt: 1, PayloadJSON: `{"type":"kill","videoOffsetS":1.0}`})

	f.newRecovery().Run(ctx)

	markers := f.markers(f.matches()[0].ID)
	if len(markers) != 1 || *markers[0].GameClock != 77 {
		t.Fatalf("markers = %+v", markers)
	}
}

func TestMarkersPastTheDurationAreClampedAndMalformedOnesAreSkipped(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	f.openSession(sessionRow("s", nil))
	for i, payload := range []string{
		`{"type":"kill","videoOffsetS":999.0}`,
		`{"type":"death","videoOffsetS":-4.0}`,
		`{"videoOffsetS":1.0}`,
		`{"type":"","videoOffsetS":1.0}`,
		`not json`,
		``,
	} {
		f.appendEvent("s", store.Event{Type: "marker", WallMs: int64(i), CreatedAt: int64(i), PayloadJSON: payload})
	}

	f.newRecovery().Run(ctx)

	markers := f.markers(f.matches()[0].ID)
	if len(markers) != 2 {
		t.Fatalf("markers = %+v", markers)
	}
	offsets := map[string]float64{markers[0].Type: markers[0].VideoOffsetS, markers[1].Type: markers[1].VideoOffsetS}
	if offsets["kill"] != 5.0 || offsets["death"] != 0 {
		t.Fatalf("offsets = %v, want clamped to the 5 s duration and floored at zero", offsets)
	}
}

func TestImportsUnreferencedMp4FilesAsGsiOnlyRows(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	referenced := writeFile(t, filepath.Join(videoDir, "known.mp4"), "known")
	orphan := writeFile(t, filepath.Join(videoDir, "2026-06-28 14-30-15.mp4"), "orphan bytes")
	writeFile(t, filepath.Join(videoDir, "thumbs", "orphan.jpg"), "not a recording")
	makeStale(t, orphan)
	f.insertMatch(referenced, "", int64Ptr(fileSize(t, referenced)))

	f.newRecovery().Run(ctx)

	row := f.rowFor(orphan)
	if row == nil || row.EnrichmentState != "gsi_only" || *row.FileSizeBytes != fileSize(t, orphan) || row.PlayedAt == nil {
		t.Fatalf("orphan row = %+v", row)
	}
	if f.rowFor(referenced) == nil {
		t.Fatal("the referenced row disappeared")
	}
}

func TestImportsUnreferencedMkvAndMovFilesAsGsiOnlyRows(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	mkv := writeFile(t, filepath.Join(videoDir, "2026-06-28 14-30-15.mkv"), "mkv bytes")
	mov := writeFile(t, filepath.Join(videoDir, "2026-06-28 15-40-16.mov"), "mov bytes")
	makeStale(t, mkv)
	makeStale(t, mov)

	f.newRecovery().Run(ctx)

	if row := f.rowFor(mkv); row == nil || row.EnrichmentState != "gsi_only" || *row.FileSizeBytes != fileSize(t, mkv) || row.PlayedAt == nil {
		t.Fatalf("mkv row = %+v", row)
	}
	if row := f.rowFor(mov); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("mov row = %+v", row)
	}
}

// Recovery races GSI ingest and the OBS loop at boot, so a recording can arm during the scan. OBS only
// reveals the path on stop, so that live file looks unreferenced. Adopting it would steal it.
func TestAFreshMtimeOrphanIsSkippedButAStaleOneIsImported(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	live := writeFile(t, filepath.Join(videoDir, "2026-06-28 20-00-00.mp4"), "still being written")
	crashed := writeFile(t, filepath.Join(videoDir, "2026-06-28 14-30-15.mp4"), "crash orphan bytes")
	makeStale(t, crashed)

	f.newRecovery().Run(ctx)

	if f.rowFor(live) != nil {
		t.Error("a possibly live file was adopted")
	}
	if !exists(live) {
		t.Error("the live file must be left alone")
	}
	if row := f.rowFor(crashed); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("crashed row = %+v", row)
	}
}

// The scan reads which files rows hold once, then walks the folders, and a match can finalize onto its
// file while earlier entries hold the walk for minutes. By the time the walk gets there the file has
// passed quiescence, but a row holds it now, so it is left to that row rather than imported again.
func TestAnOrphanARowHasClaimedSinceTheScanBeganIsNotImported(t *testing.T) {
	for name, claim := range map[string]func(f *fixture, path string){
		"a finalized match": func(f *fixture, path string) {
			f.insertMatch(strings.ToUpper(path), "", int64Ptr(fileSize(f.t, path)))
		},
		"a journaled recording": func(f *fixture, path string) {
			row := sessionRow("session-claim", nil)
			row.VideoPath = path
			f.openSession(row)
		},
		"a clip": func(f *fixture, path string) {
			f.insertClip(f.insertMatch("", "", nil), path, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			videoDir := f.videoDir()
			file := writeFile(t, filepath.Join(videoDir, "2026-06-28 20-00-00.mp4"), "finalized since the scan began")
			makeStale(t, file)
			recovery := f.newRecovery()
			// What the scan read before the row claimed the file.
			stale := map[string]struct{}{}
			claim(f, file)
			before := len(f.matches())

			recovery.scanOrphans(videoDir, stale, func(path string) {
				recovery.importOrphanVod(ctx, path, adoptionFloor{fromMs: 0, set: true})
			})

			if got := len(f.matches()); got != before {
				t.Fatalf("rows = %d, want %d: the claimed file was imported again", got, before)
			}
			if !exists(file) {
				t.Fatal("the claimed file must be left alone")
			}
		})
	}
}

// The video folder is the user's to choose: pointing it at personal videos must never adopt them, or
// retention would delete them oldest-first.
func TestAForeignNamedFileInTheVideoDirIsLeftUntouched(t *testing.T) {
	f := newFixture(t)
	foreign := writeFile(t, filepath.Join(f.videoDir(), "family-vacation.mp4"), "the user's own video")
	makeStale(t, foreign)

	f.newRecovery().Run(ctx)

	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
	if !exists(foreign) {
		t.Error("the file must not be touched")
	}
}

// Double fault: a crashed row whose link window reaches into this boot while OBS, started by this
// boot, is already writing. The old journal must not capture the live file.
func TestLinkingNeverCapturesAFileWrittenByTheCurrentBoot(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UnixMilli()
	live := writeFile(t, filepath.Join(f.videoDir(), "2026-07-10 12-00-00.mp4"), "the current boot's recording")
	row := sessionRow("session-live", int64Ptr(4321))
	row.State = "recording"
	row.RecordConfirmedWallMs = now - 60_000
	row.RecordStartedWallMs = now - 60_000
	row.OpenedAt = now - 61_000
	row.UpdatedAt = now
	f.openSession(row)
	boot := now - 30_000
	recovery := f.newRecovery()
	recovery.bootWallMs = boot
	setModified(t, live, time.UnixMilli(now-1_000))

	recovery.Run(ctx)

	var recovered *store.Match
	for _, m := range f.matches() {
		if m.DotaMatchID != nil && *m.DotaMatchID == 4321 {
			copied := m
			recovered = &copied
		}
	}
	if recovered == nil || recovered.VideoPath != "" {
		t.Fatalf("recovered = %+v, want no video rather than the live file", recovered)
	}
	if f.rowFor(live) != nil {
		t.Error("the live file was adopted")
	}
	if !exists(live) {
		t.Error("the live file must be left alone")
	}
}

// A stranded journal is never a duplicate: finalize deletes the journal in the same transaction as
// its insert, so this is another part of a split match.
func TestRecoveryKeepsAStrandedPartOfAnAlreadyRecordedMatchAsItsOwnLinkedRow(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	f.openSession(sessionRow("session-a", int64Ptr(99)))
	f.newRecovery().Run(ctx)

	f.openSession(sessionRow("session-b", int64Ptr(99)))
	f.newRecovery().Run(ctx)

	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
	rows := f.matches()
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, row := range rows {
		if *row.DotaMatchID != 99 || row.EnrichmentState != "pending" {
			t.Fatalf("row = %+v", row)
		}
	}
}

func TestAMalformedVideoPathInTheDatabaseDoesNotCrashTheOrphanScan(t *testing.T) {
	f := newFixture(t)
	orphan := writeFile(t, filepath.Join(f.videoDir(), "2026-06-28 14-30-15.mp4"), "orphan bytes")
	makeStale(t, orphan)
	row := sessionRow("session-bad", int64Ptr(7))
	row.Hero = "npc_dota_hero_lina"
	row.VideoPath = `Z:\bad<>name.mp4`
	f.openSession(row)

	f.newRecovery().Run(ctx)

	if got := f.rowFor(orphan); got == nil || got.EnrichmentState != "gsi_only" {
		t.Fatalf("orphan row = %+v", got)
	}
}

// OBS reveals the path only on StopRecord, so a crash leaves the journal without one. The leftover
// file must attach to the recovered row rather than import as a separate, detached one.
func TestRecoveryLinksAnOrphanVideoInsteadOfSplittingIntoTwoRows(t *testing.T) {
	f := newFixture(t)
	video := writeFile(t, filepath.Join(f.videoDir(), "2026-06-28 14-30-15.mp4"), "partial recording bytes")
	setModified(t, video, time.UnixMilli(5_000))
	row := sessionRow("session-crash", int64Ptr(1234))
	row.State = "recording"
	row.Kills, row.Deaths, row.Assists = intPtr(5), intPtr(1), intPtr(7)
	f.openSession(row)
	f.appendEvent("session-crash", store.Event{Type: "marker", WallMs: 2_000, GameClock: intPtr(60), CreatedAt: 2_001,
		PayloadJSON: `{"type":"death","videoOffsetS":1.0,"gameClock":60,"source":"gsi"}`})

	f.newRecovery().Run(ctx)

	rows := f.matches()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the file linked rather than a second row", len(rows))
	}
	match := rows[0]
	if match.VideoPath != video || *match.DotaMatchID != 1234 || *match.FileSizeBytes != fileSize(t, video) {
		t.Fatalf("match = %+v", match)
	}
	if markers := f.markers(match.ID); len(markers) != 1 {
		t.Fatalf("markers = %+v", markers)
	}
	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
}

func TestRelinksAStrandedArchiveFileToItsOriginalRowWhenItsVideoIsMissing(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	const recording = "the real recording bytes"
	id := f.insertMatch(filepath.Join(videoDir, "gone.mp4"), "", int64Ptr(int64(len(recording))))
	stranded := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-gone.mp4", id)), recording)

	f.newRecovery().Run(ctx)

	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if got := f.match(id).VideoPath; got != stranded {
		t.Fatalf("video path = %q", got)
	}
	if !exists(stranded) {
		t.Error("the stranded file disappeared")
	}
}

func TestRelinkAlsoRecoversTheArchivedThumbnail(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	const recording = "bytes"
	id := f.insertMatch(filepath.Join(videoDir, "gone.mp4"), "", int64Ptr(int64(len(recording))))
	stranded := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-gone.mp4", id)), recording)
	thumb := writeFile(t, filepath.Join(archive, "thumbs", fmt.Sprintf("%d-gone.jpg", id)), "thumb")

	f.newRecovery().Run(ctx)

	row := f.match(id)
	if row.VideoPath != stranded || row.ThumbPath != thumb {
		t.Fatalf("row = %+v", row)
	}
}

// A user-placed "12-family.mp4" must not become match 12's video on a bare numeric prefix.
func TestDoesNotRelinkAnIDPrefixedArchiveFileWithAMismatchedBasename(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	gone := filepath.Join(videoDir, "gone.mp4")
	id := f.insertMatch(gone, "", int64Ptr(2_048))
	foreign := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-family.mp4", id)), "the user's own video")
	makeStale(t, foreign)

	f.newRecovery().Run(ctx)

	if got := f.match(id).VideoPath; got != gone {
		t.Fatalf("video path = %q", got)
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if !exists(foreign) {
		t.Error("the file must not be deleted")
	}
}

func TestDoesNotRelinkAnIDPrefixedArchiveFileWhoseSizeMismatchesTheStoredSize(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	gone := filepath.Join(videoDir, "gone.mp4")
	id := f.insertMatch(gone, "", int64Ptr(2_048))
	wrongSize := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-gone.mp4", id)), "not 2048 bytes")
	makeStale(t, wrongSize)

	f.newRecovery().Run(ctx)

	if got := f.match(id).VideoPath; got != gone {
		t.Fatalf("video path = %q", got)
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if !exists(wrongSize) {
		t.Error("the file must not be deleted")
	}
}

func TestDoesNotRelinkWhenTheRowHasNoRecordedBasenameToAttribute(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	archive := f.configureArchive("hdd")
	id := f.insertMatch("", "", nil)
	stray := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-2026-06-28 14-30-15.mp4", id)), "an old recording")
	makeStale(t, stray)

	f.newRecovery().Run(ctx)

	if got := f.match(id).VideoPath; got != "" {
		t.Fatalf("video path = %q", got)
	}
	if row := f.rowFor(stray); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("stray row = %+v", row)
	}
}

// recordingOf is size bytes with no zero among them.
func recordingOf(size int) []byte {
	content := make([]byte, size)
	for i := range content {
		content[i] = byte(i%251 + 1)
	}
	return content
}

// cutShortAt is content with zeros from at on, as a copy CopyFileEx had sized and not finished reads.
func cutShortAt(content []byte, at int) []byte {
	cut := make([]byte, len(content))
	copy(cut, content[:at])
	return cut
}

func writeBytesModifiedAt(t *testing.T, path string, content []byte, ms int64) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return modifiedAt(t, path, ms)
}

// The recording's drive isn't back at this boot, and the archive holds an older archiver's copy of it
// cut short: the row's name and size, but a zeroed tail, so it isn't the recording. The match keeps
// its path for the boot its drive is back on, the clip too, and the copies stay.
func TestACopyCutShortIsNeverRelinkedToTheRowThatLostItsVideo(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	archive := f.chooseArchive("hdd")
	f.seedAdoptionFloor(archive, time.Now().UnixMilli())
	recording := recordingOf(256 * 1024)
	usb := filepath.Join(f.dir, "usb")
	videoPath := filepath.Join(usb, "2026-10-01 20-00-00.mp4")
	id := f.insertMatch(videoPath, "", int64Ptr(int64(len(recording))))
	cut := writeBytesModifiedAt(t, filepath.Join(archive, fmt.Sprintf("%d-2026-10-01 20-00-00.mp4", id)),
		cutShortAt(recording, 100*1024), longAgo())
	clipPath := filepath.Join(usb, "clips", fmt.Sprintf("%d-clip-1.mp4", id))
	clipID := f.insertClip(id, clipPath, int64Ptr(int64(len(recording))))
	clipCut := writeBytesModifiedAt(t, filepath.Join(archive, fmt.Sprintf("clip-%d-%d-clip-1.mp4", clipID, id)),
		make([]byte, len(recording)), longAgo())

	f.newRecovery().Run(ctx)

	if got := f.match(id).VideoPath; got != videoPath {
		t.Fatalf("video path = %q, want %q kept", got, videoPath)
	}
	if got := f.clip(clipID).VideoPath; got != clipPath {
		t.Fatalf("clip path = %q, want %q kept", got, clipPath)
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	wantUntouched(t, cut, clipCut)
}

// A recording an OS crash cut short, so it ends in zeros, renamed onto an archive on the same drive
// just before the app died, so its row was never repointed. Its folder is there without it, so no
// file of its own can come back: the row is re-linked to it rather than losing its video.
func TestARecordingThatEndsInZerosIsRelinkedOnceItsFolderShowsItsFileIsGone(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	crashed := cutShortAt(recordingOf(256*1024), 180*1024)
	id := f.insertMatch(filepath.Join(videoDir, "2026-10-04 20-00-00.mp4"), "", int64Ptr(int64(len(crashed))))
	moved := writeBytesModifiedAt(t, filepath.Join(archive, fmt.Sprintf("%d-2026-10-04 20-00-00.mp4", id)), crashed, longAgo())

	f.newRecovery().Run(ctx)

	if got := f.match(id).VideoPath; got != moved {
		t.Fatalf("video path = %q, want %q", got, moved)
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
}

func TestDropsARedundantArchiveLeftoverWhenTheRowIsAlreadyIntact(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	keep := writeFile(t, filepath.Join(videoDir, "keep.mp4"), "intact recording")
	id := f.insertMatch(keep, "", int64Ptr(fileSize(t, keep)))
	leftover := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-keep.mp4", id)), "intact recording")

	f.newRecovery().Run(ctx)

	if exists(leftover) {
		t.Error("the redundant leftover should be removed")
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if got := f.match(id).VideoPath; got != keep {
		t.Fatalf("video path = %q", got)
	}
}

func TestDoesNotDeleteAnIDPrefixedArchiveFileThatIsNotGenuineResidue(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	keep := writeFile(t, filepath.Join(videoDir, "keep.mp4"), "intact recording")
	id := f.insertMatch(keep, "", int64Ptr(fileSize(t, keep)))
	notResidue := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-grand-final.mp4", id)), "a completely unrelated user recording")
	makeStale(t, notResidue)

	f.newRecovery().Run(ctx)

	if !exists(notResidue) {
		t.Error("the unattributable file must survive")
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if got := f.match(id).VideoPath; got != keep {
		t.Fatalf("video path = %q", got)
	}
}

func TestDoesNotDeleteAnIDPrefixedArchiveFileWithAMatchingNameButDifferentSize(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	keep := writeFile(t, filepath.Join(videoDir, "keep.mp4"), "intact recording")
	id := f.insertMatch(keep, "", int64Ptr(fileSize(t, keep)))
	different := writeFile(t, filepath.Join(archive, fmt.Sprintf("%d-keep.mp4", id)), "a longer, different set of bytes entirely")
	makeStale(t, different)

	f.newRecovery().Run(ctx)

	if !exists(different) {
		t.Error("a size mismatch isn't provably residue")
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if got := f.match(id).VideoPath; got != keep {
		t.Fatalf("video path = %q", got)
	}
}

func TestImportsAnUnprefixedArchiveOrphanAsAGsiOnlyRow(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	archive := f.configureArchive("hdd")
	orphan := writeFile(t, filepath.Join(archive, "2026-06-28 14-30-15.mp4"), "loose recording")
	makeStale(t, orphan)

	f.newRecovery().Run(ctx)

	if row := f.rowFor(orphan); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("row = %+v", row)
	}
}

func TestAnArchivedClipIsNotImportedAsAMatchNorDeleted(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	clipID := f.insertClip(parent, "placeholder", int64Ptr(2_048))
	archived := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-parent-clip-%d.mp4", clipID, clipID)), "rendered clip bytes")
	if err := f.store.UpdateClipVideoPath(ctx, clipID, archived, ""); err != nil {
		t.Fatal(err)
	}

	f.newRecovery().Run(ctx)

	if f.rowFor(archived) != nil {
		t.Error("the clip file was adopted as a match")
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if !exists(archived) {
		t.Error("the clip file must survive")
	}
	if got := f.clip(clipID).VideoPath; got != archived {
		t.Fatalf("clip path = %q", got)
	}
}

func TestDropsARedundantArchivedClipLeftoverWhenTheClipIsAlreadyIntact(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	source := writeFile(t, filepath.Join(videoDir, "clips", "1-clip-1.mp4"), "the live clip")
	clipID := f.insertClip(parent, source, int64Ptr(2_048))
	leftover := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-1-clip-1.mp4", clipID)), "the live clip")

	f.newRecovery().Run(ctx)

	if exists(leftover) {
		t.Error("the redundant leftover should be removed")
	}
	if got := f.clip(clipID).VideoPath; got != source {
		t.Fatalf("clip path = %q", got)
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
}

func TestDoesNotDeleteAClipPrefixedArchiveFileThatIsNotGenuineResidue(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	source := writeFile(t, filepath.Join(videoDir, "clips", "1-clip-1.mp4"), "the live clip")
	clipID := f.insertClip(parent, source, int64Ptr(2_048))
	notResidue := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-something.mp4", clipID)), "an unrelated user-placed recording")
	makeStale(t, notResidue)

	f.newRecovery().Run(ctx)

	if !exists(notResidue) {
		t.Error("the unattributable file must survive")
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if got := f.clip(clipID).VideoPath; got != source {
		t.Fatalf("clip path = %q", got)
	}
}

func TestDoesNotDeleteAClipPrefixedArchiveFileWithAMatchingNameButDifferentSize(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	source := writeFile(t, filepath.Join(videoDir, "clips", "1-clip-1.mp4"), "the live clip")
	clipID := f.insertClip(parent, source, int64Ptr(2_048))
	different := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-1-clip-1.mp4", clipID)), "a longer, different set of bytes entirely")
	makeStale(t, different)

	f.newRecovery().Run(ctx)

	if !exists(different) {
		t.Error("a size mismatch isn't provably residue")
	}
	if row := f.rowFor(different); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("row = %+v, want the recorder-named file imported as a standalone row", row)
	}
	if got := f.clip(clipID).VideoPath; got != source {
		t.Fatalf("clip path = %q", got)
	}
}

func TestRelinksAStrandedArchivedClipWhenItsVideoIsMissing(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	const bytes = "the real clip bytes"
	clipID := f.insertClip(parent, filepath.Join(videoDir, "clips", "1-clip-1.mp4"), int64Ptr(int64(len(bytes))))
	stranded := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-1-clip-1.mp4", clipID)), bytes)

	f.newRecovery().Run(ctx)

	if got := f.clip(clipID).VideoPath; got != stranded {
		t.Fatalf("clip path = %q", got)
	}
	if !exists(stranded) {
		t.Error("the stranded file disappeared")
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
}

func TestRelinkAlsoRecoversTheArchivedClipThumbnail(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	const bytes = "the real clip bytes"
	clipID := f.insertClip(parent, filepath.Join(videoDir, "clips", "1-clip-1.mp4"), int64Ptr(int64(len(bytes))))
	stranded := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-1-clip-1.mp4", clipID)), bytes)
	thumb := writeFile(t, filepath.Join(archive, "thumbs", fmt.Sprintf("clip-%d-1-clip-1.jpg", clipID)), "thumb")

	f.newRecovery().Run(ctx)

	clip := f.clip(clipID)
	if clip.VideoPath != stranded || clip.ThumbPath != thumb {
		t.Fatalf("clip = %+v", clip)
	}
}

func TestDoesNotRelinkAClipPrefixedArchiveFileWithAMismatchedBasename(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	clipPath := filepath.Join(videoDir, "clips", "1-clip-1.mp4")
	clipID := f.insertClip(parent, clipPath, int64Ptr(2_048))
	foreign := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-whatever.mp4", clipID)), "the user's own video")
	makeStale(t, foreign)

	f.newRecovery().Run(ctx)

	if got := f.clip(clipID).VideoPath; got != clipPath {
		t.Fatalf("clip path = %q", got)
	}
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if !exists(foreign) {
		t.Error("the file must not be deleted")
	}
}

func TestDoesNotRelinkAClipPrefixedArchiveFileWhoseSizeMismatchesTheStoredSize(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	clipPath := filepath.Join(videoDir, "clips", "1-clip-1.mp4")
	clipID := f.insertClip(parent, clipPath, int64Ptr(2_048))
	wrongSize := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-1-clip-1.mp4", clipID)), "not 2048 bytes")
	makeStale(t, wrongSize)

	f.newRecovery().Run(ctx)

	if got := f.clip(clipID).VideoPath; got != clipPath {
		t.Fatalf("clip path = %q", got)
	}
	if !exists(wrongSize) {
		t.Error("the file must not be deleted")
	}
	if row := f.rowFor(wrongSize); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("row = %+v", row)
	}
}

func TestDoesNotRelinkWhenTheClipRowHasNoRecordedBasenameToAttribute(t *testing.T) {
	f := newFixture(t)
	videoDir := f.videoDir()
	archive := f.configureArchive("hdd")
	parent := f.insertMatch(filepath.Join(videoDir, "parent.mp4"), "", int64Ptr(4_096))
	clipID := f.insertClip(parent, "", nil)
	stray := writeFile(t, filepath.Join(archive, fmt.Sprintf("clip-%d-1-clip-1.mp4", clipID)), "an old clip render")
	makeStale(t, stray)

	f.newRecovery().Run(ctx)

	if got := f.clip(clipID).VideoPath; got != "" {
		t.Fatalf("clip path = %q", got)
	}
	if !exists(stray) {
		t.Error("the file must not be deleted")
	}
	if row := f.rowFor(stray); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("row = %+v", row)
	}
}

func TestImportsAClipPrefixedArchiveFileAsGsiOnlyWhenNoClipRowExists(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	archive := f.configureArchive("hdd")
	orphan := writeFile(t, filepath.Join(archive, "clip-99-5-clip-99.mp4"), "loose clip residue")
	makeStale(t, orphan)

	f.newRecovery().Run(ctx)

	if _, err := f.store.FindClip(ctx, 99); err != store.ErrNotFound {
		t.Fatalf("err = %v", err)
	}
	if !exists(orphan) {
		t.Error("an unattributable file is never deleted")
	}
	if row := f.rowFor(orphan); row == nil || row.EnrichmentState != "gsi_only" {
		t.Fatalf("row = %+v", row)
	}
}

// Mid-move, the archiver's fresh copy isn't in any row yet, so an unlocked scan would delete it as
// residue just before the repoint lands.
func TestReconciliationWaitsForTheStorageMaintenanceLock(t *testing.T) {
	f := newFixture(t)
	orphan := writeFile(t, filepath.Join(f.videoDir(), "2026-06-28 14-30-15.mp4"), "orphan bytes")
	makeStale(t, orphan)
	lock := &sync.Mutex{}
	recovery := NewRecovery(RecoveryOptions{
		Store:    f.store,
		Settings: f.settings,
		Lock:     lock,
		Now:      func() int64 { return time.Now().UnixMilli() },
		Logger:   quietLog(),
		DataDir:  f.dataDir(),
	})

	lock.Lock()
	done := make(chan struct{})
	go func() {
		recovery.Run(ctx)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("recovery ran past the maintenance lock")
	case <-time.After(300 * time.Millisecond):
	}
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d, want nothing reconciled yet", len(rows))
	}
	lock.Unlock()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("recovery never finished")
	}
	if f.rowFor(orphan) == nil {
		t.Fatal("the orphan was not imported")
	}
}

// A recording whose path the journal has needs nothing from the video folder. (One without a path
// waits for a boot that can read the folder: TestAPathlessRecordingWaitsForABootThatCanReadItsFolder.)
func TestAMissingVideoDirDoesNotBreakRecovery(t *testing.T) {
	f := newFixture(t)
	if err := f.settings.Update(func(s *settings.Settings) { s.VideoDir = filepath.Join(f.dir, "not-there") }); err != nil {
		t.Fatal(err)
	}
	row := sessionRow("s", nil)
	row.VideoPath = filepath.Join(f.dir, "elsewhere", "2026-06-28 14-30-15.mp4")
	f.openSession(row)

	f.newRecovery().Run(ctx)

	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
}

func TestProvenanceAcceptsOnlyNamesThisRecorderWrites(t *testing.T) {
	for name, want := range map[string]bool{
		"2026-06-28 14-30-15.mp4":     true,
		"2026-06-28 14-30-15 (2).mkv": true,
		"12-2026-06-28 14-30-15.mov":  true,
		"12-clip-3.mp4":               true,
		"clip-3-12-clip-3.mp4":        true,
		"family-vacation.mp4":         false,
		"2026-06-28 14-30-15.avi":     false,
		"2026-06-28.mp4":              false,
		"x2026-06-28 14-30-15.mp4":    false,
		"12-clip-3.mkv":               false,
	} {
		if got := hasRecorderProvenance(name); got != want {
			t.Errorf("hasRecorderProvenance(%q) = %v, want %v", name, got, want)
		}
	}
}

// A label with a quote, newline and tab has to survive the journal and crash recovery intact.
func TestAMarkerLabelWithControlCharsRoundTripsThroughTheJournalAndRecovery(t *testing.T) {
	f := newFixture(t)
	f.videoDir()
	const label = "quote\" newline\n tab\t carriage\r done"
	var emitted atomic.Bool
	f.machine.diff = func(prev, curr *gsi.Frame, _ *taggerState, _ int64, _ float64) []PendingMarker {
		if prev == nil || curr == nil || !emitted.CompareAndSwap(false, true) {
			return nil
		}
		return []PendingMarker{{Type: "kill", VideoOffsetS: 2.5, GameClock: intPtr(120), Label: label, Source: "gsi"}}
	}

	f.machine.OnFrame(frame().state(inProgress).hero("npc_dota_hero_puck").build())
	f.machine.OnFrame(frame().state(inProgress).hero("npc_dota_hero_puck").build())
	f.wantState(StateRecording)

	f.newRecovery().Run(ctx)

	row := f.matches()[0]
	markers := f.markers(row.ID)
	if len(markers) != 1 || markers[0].Type != "kill" || markers[0].Label != label || markers[0].Source != "gsi" {
		t.Fatalf("markers = %+v", markers)
	}
}

// An archive move cut short leaves its thumbnail copy as "<id>-x.jpg.partial", which sorts before the
// whole one. Re-linking a row to it would point the library at a truncated image.
func TestRecoverArchivedThumbSkipsAnInterruptedCopy(t *testing.T) {
	archive := t.TempDir()
	thumbs := filepath.Join(archive, "thumbs")
	if err := os.MkdirAll(thumbs, 0o755); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(thumbs, "42-2026-11-14 20-01-02.jpg.partial")
	if err := os.WriteFile(partial, []byte("cut"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := recoverArchivedThumb(archive, "42-", "fallback"); got != "fallback" {
		t.Fatalf("with only a partial copy: got %q, want the fallback", got)
	}
	whole := filepath.Join(thumbs, "42-2026-11-14 20-01-02.jpg")
	if err := os.WriteFile(whole, []byte("whole"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := recoverArchivedThumb(archive, "42-", "fallback"); got != whole {
		t.Fatalf("with both copies: got %q, want %q", got, whole)
	}
}
