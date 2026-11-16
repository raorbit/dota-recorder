package legacy

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// soaked is a 0.1.x install imported into this app, after a week in which both apps went on: this app
// recorded, cut clips and starred, and 0.1.x went on recording, deleting and archiving too.
type soaked struct {
	old                  *oldInstall
	opts                 Options
	videoDir, archiveDir string // this app's own folders

	// The second match that came with the import. 0.1.x deletes it during the soak and hands its id to
	// its next recording.
	linaID int64

	recordedClip, sweptClip, importedClip, orphanedClip string
}

func newSoaked(t *testing.T) *soaked {
	t.Helper()
	old := newOldInstall(t)
	opts := old.options(t)
	if _, err := Import(ctx, opts); err != nil {
		t.Fatal(err)
	}
	s := &soaked{old: old, opts: opts, videoDir: opts.DefaultVideoDir, archiveDir: filepath.Join(t.TempDir(), "GoArchive")}
	config, err := settings.Load(opts.DataDir, opts.DefaultVideoDir, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Update(func(x *settings.Settings) {
		x.StorageLocations = []settings.StorageLocation{{ID: "go", Path: s.archiveDir, CapGB: 200}}
	}); err != nil {
		t.Fatal(err)
	}

	id := func(v int64, err error) int64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	stamp := func(v int64) *int64 { return &v }
	count := func(v int) *int { return &v }
	clip := func(db *store.Store, parent int64, path string, size, createdAt int64) {
		t.Helper()
		id(db.InsertClip(ctx, store.NewClip{ParentMatchID: parent, Kind: "manual", StartOffsetS: 5, EndOffsetS: 25,
			Status: "ready", VideoPath: path, FileSizeBytes: stamp(size), CreatedAt: createdAt}))
	}

	db := openImported(t, opts)
	for _, match := range must[[]store.Match](t)(db.FindAllMatches(ctx)) {
		if match.Hero == "npc_dota_hero_lina" {
			s.linaID = match.ID
		}
	}
	// What this app recorded.
	recorded := id(db.InsertMatch(ctx, store.NewMatch{
		Hero: "npc_dota_hero_zuus", DotaMatchID: stamp(8_000_000_001), EnrichmentState: "enriched", Kills: count(7),
		Result: "win", VideoPath: filepath.Join(s.videoDir, "2026-11-10 20-00-00.mp4"),
		ThumbPath: filepath.Join(s.videoDir, "thumbs", "2026-11-10 20-00-00.jpg"), FileSizeBytes: stamp(2_000_000_000),
		CreatedAt: 10_000, RecordStartedWallMs: stamp(9_000),
	}))
	id(db.InsertMarker(ctx, recorded, "kill", 100.5, count(600), "", "gsi"))
	id(db.InsertMarker(ctx, recorded, "death", 300, count(900), "", "gsi"))
	id(db.InsertPause(ctx, recorded, 9_500, stamp(9_600)))
	s.recordedClip = filepath.Join(s.videoDir, "clips", "3-clip-2.mp4")
	clip(db, recorded, s.recordedClip, 50_000_000, 10_100)
	// Archived by this app, and starred.
	id(db.InsertMatch(ctx, store.NewMatch{
		Hero: "npc_dota_hero_lion", Starred: true, VideoPath: filepath.Join(s.archiveDir, "4-2026-11-09 19-00-00.mp4"),
		FileSizeBytes: stamp(1_000_000_000), CreatedAt: 11_000, RecordStartedWallMs: stamp(10_500),
	}))
	// Swept by this app's retention, with a clip kept from it.
	swept := id(db.InsertMatch(ctx, store.NewMatch{Hero: "npc_dota_hero_pudge", CreatedAt: 12_000, RecordStartedWallMs: stamp(11_000)}))
	id(db.InsertMarker(ctx, swept, "kill", 50, nil, "", "gsi"))
	s.sweptClip = filepath.Join(s.videoDir, "clips", "5-clip-3.mp4")
	clip(db, swept, s.sweptClip, 30_000_000, 12_100)
	// A dry-run journal: 0.1.x recorded that match.
	id(db.InsertMatch(ctx, store.NewMatch{Hero: "npc_dota_hero_puck", CreatedAt: 13_000, RecordStartedWallMs: stamp(12_000)}))
	// In this app's window: a star and a clip on a match from 0.1.x, a star on 0.1.x's clip, and the
	// same on the match 0.1.x is about to delete.
	id(db.SetMatchStarred(ctx, old.matchID, true))
	s.importedClip = filepath.Join(s.videoDir, "clips", "1-clip-4.mp4")
	clip(db, old.matchID, s.importedClip, 40_000_000, 14_000)
	clips := must[[]store.Clip](t)(db.FindClipsByMatch(ctx, old.matchID))
	id(db.SetClipStarred(ctx, clips[0].ID, true))
	id(db.SetMatchStarred(ctx, s.linaID, true))
	s.orphanedClip = filepath.Join(s.videoDir, "clips", "2-clip-5.mp4")
	clip(db, s.linaID, s.orphanedClip, 10_000_000, 15_000)
	// A cut that failed has no file to carry.
	id(db.InsertClip(ctx, store.NewClip{ParentMatchID: recorded, Kind: "manual", EndOffsetS: 9, Status: "failed",
		Error: "ffmpeg exited 1", CreatedAt: 16_000}))
	db.Close()
	rawExec(t, filepath.Join(opts.DataDir, databaseName),
		`UPDATE matches SET enrich_attempts = 3, enrich_next_after_ms = 777 WHERE id = ?`, recorded)

	// 0.1.x went on meanwhile: it deleted lina, which freed that id for its next recording, recorded
	// another that took the id of this app's first, and archived axe.
	legacy := s.openLegacy(t)
	id(legacy.DeleteMatch(ctx, s.linaID))
	old.insertMatch(t, legacy, filepath.Join(old.videoDir, "three.mp4"), "npc_dota_hero_tiny")
	old.insertMatch(t, legacy, filepath.Join(old.videoDir, "four.mp4"), "npc_dota_hero_mirana")
	id(legacy.UpdateVideoPath(ctx, old.matchID, filepath.Join(old.archiveDir, "1-one.mp4"), ""))
	legacy.Close()
	released(t, old.dataDir)
	return s
}

// released leaves the marker a 0.1.x with the adoption floors writes once it has released the
// recordings it adopted before them, in the shape it writes it.
func released(t *testing.T, dataDir string) {
	t.Helper()
	content := []byte(`{"version":1,"releasedAtMs":1763000000000,"rows":0}`)
	if err := os.WriteFile(filepath.Join(dataDir, ReleaseMarkerName), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (s *soaked) mergeOptions() MergeOptions {
	return MergeOptions{
		LegacyDataDir:   s.old.dataDir,
		DataDir:         s.opts.DataDir,
		DatabaseName:    databaseName,
		DefaultVideoDir: s.opts.DefaultVideoDir,
		Logger:          quietLog(),
	}
}

func (s *soaked) openLegacy(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.OpenMigrated(ctx, filepath.Join(s.old.dataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// legacyMatches returns 0.1.x's matches by hero, closing the database before it returns.
func (s *soaked) legacyMatches(t *testing.T) map[string]store.Match {
	t.Helper()
	db := s.openLegacy(t)
	defer db.Close()
	out := map[string]store.Match{}
	for _, match := range must[[]store.Match](t)(db.FindAllMatches(ctx)) {
		out[match.Hero] = match
	}
	return out
}

func (s *soaked) legacySettings(t *testing.T) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(s.old.dataDir, settingsFileName))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func must[T any](t *testing.T) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

// rawExec runs one statement on a closed database, for the columns the store has no setter for.
func rawExec(t *testing.T, path, statement string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, statement, args...); err != nil {
		t.Fatal(err)
	}
}

// endedByForce leaves the database at library as a killed 0.1.x leaves it: write commits to its log,
// and the files are copied while it is still open, so the log holds rows the database file doesn't.
func endedByForce(t *testing.T, library string, write func(*store.Store)) {
	t.Helper()
	image := filepath.Join(t.TempDir(), filepath.Base(library))
	running, err := store.OpenMigrated(ctx, library, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	write(running)
	for _, suffix := range []string{"", "-wal"} {
		if err := copyFile(library+suffix, image+suffix); err != nil {
			t.Fatal(err)
		}
	}
	running.Close()
	if info, err := os.Stat(image + "-wal"); err != nil || info.Size() == 0 {
		t.Skipf("the fixture has no write-ahead log (%v), so this test proves nothing here", err)
	}
	for _, suffix := range sidecarSuffixes {
		os.Remove(library + suffix)
	}
	for _, suffix := range []string{"", "-wal"} {
		if err := os.Rename(image+suffix, library+suffix); err != nil {
			t.Fatal(err)
		}
	}
}

func heroes(matches map[string]store.Match) []string {
	var out []string
	for hero := range matches {
		out = append(out, hero)
	}
	sort.Strings(out)
	return out
}

func TestMergeBackBringsTheSoakIntoThe01xLibrary(t *testing.T) {
	s := newSoaked(t)
	ownFolder := folderState(t, s.opts.DataDir)
	originalSettings := s.legacySettings(t)
	opts := s.mergeOptions()
	// Every drive holds 100 GB, less than 0.1.x's archive drive's cap.
	opts.DiskSpace = func(string) (uint64, uint64, error) { return 1 << 30, 100 << 30, nil }

	result, err := MergeBack(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	if result.Matches != 3 || result.Clips != 3 || result.Stars != 1 || result.ClipStars != 1 ||
		result.WithoutVideo != 1 || result.AlreadyThere != 0 {
		t.Errorf("result = %+v", result)
	}
	if !reflect.DeepEqual(result.UnplacedClips, []string{s.orphanedClip}) {
		t.Errorf("unplaced clips = %v, want the one on the match 0.1.x deleted", result.UnplacedClips)
	}
	if want := int64(2_000_000_000 + 1_000_000_000 + 50_000_000 + 30_000_000 + 40_000_000); result.Bytes != want {
		t.Errorf("bytes = %d, want %d", result.Bytes, want)
	}
	if want := (Budget{VideoDir: s.old.videoDir, ActiveBytes: 80 << 30, ArchiveBytes: 100 << 30, VideoDriveBytes: 100 << 30}); result.Budget != want {
		t.Errorf("0.1.x's budget = %+v, want its 80 GB and its archive drive's 500 GB cut to the drive's 100: %+v", result.Budget, want)
	}
	if after := folderState(t, s.opts.DataDir); !reflect.DeepEqual(after, ownFolder) {
		t.Fatalf("this app's folder changed:\nbefore %v\nafter  %v", ownFolder, after)
	}

	matches := s.legacyMatches(t)
	want := []string{"npc_dota_hero_axe", "npc_dota_hero_lion", "npc_dota_hero_mirana", "npc_dota_hero_pudge",
		"npc_dota_hero_tiny", "npc_dota_hero_zuus"}
	if got := heroes(matches); !reflect.DeepEqual(got, want) {
		t.Fatalf("0.1.x's matches = %v, want its own three and this app's three, without the dry run", got)
	}
	db := s.openLegacy(t)
	defer db.Close()

	zuus := matches["npc_dota_hero_zuus"]
	if zuus.DotaMatchID == nil || *zuus.DotaMatchID != 8_000_000_001 || zuus.EnrichmentState != "enriched" ||
		zuus.Kills == nil || *zuus.Kills != 7 || zuus.Result != "win" || zuus.CreatedAt != 10_000 ||
		zuus.VideoPath != filepath.Join(s.videoDir, "2026-11-10 20-00-00.mp4") || zuus.FileSizeBytes == nil {
		t.Errorf("the recording came across changed: %+v", zuus)
	}
	if zuus.ID == 3 || zuus.ID == matches["npc_dota_hero_mirana"].ID {
		t.Errorf("this app's recording kept id %d, which 0.1.x gave its own", zuus.ID)
	}
	if markers := must[[]store.Marker](t)(db.FindMarkers(ctx, zuus.ID)); len(markers) != 2 || markers[0].VideoOffsetS != 100.5 || *markers[1].GameClock != 900 {
		t.Errorf("markers = %+v", markers)
	}
	if pauses := must[[]store.Pause](t)(db.FindPauses(ctx, zuus.ID)); len(pauses) != 1 || pauses[0].StartWall != 9_500 {
		t.Errorf("pauses = %+v", pauses)
	}
	if progress := must[store.EnrichmentProgress](t)(db.FindEnrichmentProgress(ctx, zuus.ID)); progress.Attempts != 3 || progress.NextAfterMs == nil || *progress.NextAfterMs != 777 {
		t.Errorf("enrichment bookkeeping = %+v", progress)
	}
	if clips := must[[]store.Clip](t)(db.FindClipsByMatch(ctx, zuus.ID)); len(clips) != 1 || clips[0].VideoPath != s.recordedClip {
		t.Errorf("the recording's clips = %+v, want its ready one and not its failed one", clips)
	}
	if !matches["npc_dota_hero_lion"].Starred {
		t.Error("the star on this app's archived recording was lost")
	}
	pudge := matches["npc_dota_hero_pudge"]
	if clips := must[[]store.Clip](t)(db.FindClipsByMatch(ctx, pudge.ID)); len(clips) != 1 || clips[0].VideoPath != s.sweptClip {
		t.Errorf("the swept recording's clip = %+v", clips)
	}
	if markers := must[[]store.Marker](t)(db.FindMarkers(ctx, pudge.ID)); len(markers) != 1 {
		t.Errorf("the swept recording's markers = %+v", markers)
	}

	// The star reached the match 0.1.x had, though 0.1.x has archived it since, and not the newer
	// recording that took the id of the match 0.1.x deleted.
	axe := matches["npc_dota_hero_axe"]
	if axe.ID != s.old.matchID || !axe.Starred || axe.VideoPath != filepath.Join(s.old.archiveDir, "1-one.mp4") {
		t.Errorf("axe = %+v, want 0.1.x's row, starred, where 0.1.x moved it", axe)
	}
	if tiny := matches["npc_dota_hero_tiny"]; tiny.ID != s.linaID || tiny.Starred {
		t.Errorf("tiny = %+v, want the id lina had and no star", tiny)
	}
	clips := must[[]store.Clip](t)(db.FindClipsByMatch(ctx, axe.ID))
	paths := map[string]bool{}
	for _, clip := range clips {
		paths[clip.VideoPath] = clip.Starred
	}
	if len(clips) != 2 || !paths[filepath.Join(s.old.videoDir, "clips", "clip.mp4")] {
		t.Errorf("axe's clips = %+v, want 0.1.x's, starred, and the one cut here", clips)
	}
	if _, ok := paths[s.importedClip]; !ok {
		t.Errorf("the clip cut here from axe is missing: %+v", clips)
	}

	var got map[string]json.RawMessage
	if err := json.Unmarshal(s.legacySettings(t), &got); err != nil {
		t.Fatal(err)
	}
	var before map[string]json.RawMessage
	json.Unmarshal(originalSettings, &before)
	for key, value := range got {
		if !legacySettingsKeys[key] {
			t.Errorf("0.1.x's settings gained %q, which 0.1.x can't read", key)
		}
		if key == "previousVideoDirs" || key == "previousArchiveDirs" {
			continue
		}
		var a, b any
		json.Unmarshal(value, &a)
		json.Unmarshal(before[key], &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("0.1.x's %s changed from %s to %s", key, before[key], value)
		}
	}
	var previousVideo, previousArchive []string
	json.Unmarshal(got["previousVideoDirs"], &previousVideo)
	json.Unmarshal(got["previousArchiveDirs"], &previousArchive)
	if !reflect.DeepEqual(previousVideo, []string{s.old.previousDir, s.videoDir}) || !reflect.DeepEqual(previousArchive, []string{s.archiveDir}) {
		t.Errorf("previous folders = %v and %v, want this app's added to 0.1.x's", previousVideo, previousArchive)
	}
	// Seen the way 0.1.x and the cut-over build see them, the files are playable, deletable and counted.
	var merged settings.Settings
	json.Unmarshal(s.legacySettings(t), &merged)
	for _, path := range []string{zuus.VideoPath, matches["npc_dota_hero_lion"].VideoPath, s.recordedClip, s.importedClip} {
		if !settings.IsUnder(path, merged.Roots()) {
			t.Errorf("%s is outside 0.1.x's folders", path)
		}
	}

	if !bytes.Equal(must[[]byte](t)(os.ReadFile(result.SettingsBackupPath)), originalSettings) {
		t.Error("the settings backup isn't the settings from before")
	}
	backup, err := store.OpenMigrated(ctx, result.BackupPath, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if kept := must[[]store.Match](t)(backup.FindAllMatches(ctx)); len(kept) != 3 {
		t.Errorf("the database backup has %d matches, want 0.1.x's three from before", len(kept))
	}
	if leftovers, _ := filepath.Glob(filepath.Join(s.old.dataDir, "*.merging*")); len(leftovers) != 0 {
		t.Errorf("staging files were left behind: %v", leftovers)
	}
}

// The backup has a fixed name, so a second run finds it and refuses instead of overwriting the only
// copy of the library from before.
func TestASecondMergeBackIsRefused(t *testing.T) {
	s := newSoaked(t)
	if _, err := MergeBack(ctx, s.mergeOptions()); err != nil {
		t.Fatal(err)
	}
	before := folderState(t, s.old.dataDir)

	_, err := MergeBack(ctx, s.mergeOptions())

	if !errors.Is(err, ErrAlreadyMerged) {
		t.Fatalf("err = %v, want ErrAlreadyMerged", err)
	}
	if after := folderState(t, s.old.dataDir); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused merge changed the 0.1.x folder:\nbefore %v\nafter  %v", before, after)
	}
}

// Moving the backups away is a deliberate way past the refusal, and even then nothing is added twice.
func TestAMergeBackRunAgainPastItsBackupsAddsNothingTwice(t *testing.T) {
	s := newSoaked(t)
	first, err := MergeBack(ctx, s.mergeOptions())
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	for _, path := range []string{first.BackupPath, first.SettingsBackupPath} {
		if err := os.Rename(path, filepath.Join(elsewhere, filepath.Base(path))); err != nil {
			t.Fatal(err)
		}
	}
	matches := len(s.legacyMatches(t))

	again, err := MergeBack(ctx, s.mergeOptions())

	if err != nil {
		t.Fatal(err)
	}
	if again.Matches != 0 || again.Clips != 0 || again.Stars != 0 || again.ClipStars != 0 || again.AlreadyThere < 3 {
		t.Errorf("result = %+v, want the three recordings and their clips found already there", again)
	}
	if again.BackupPath != "" {
		t.Errorf("a merge with nothing to do kept a backup at %s", again.BackupPath)
	}
	if got := len(s.legacyMatches(t)); got != matches {
		t.Errorf("0.1.x has %d matches, had %d", got, matches)
	}
	db := s.openLegacy(t)
	defer db.Close()
	if clips := must[int](t)(db.CountClips(ctx)); clips != 1+first.Clips {
		t.Errorf("0.1.x has %d clips, want its own and the %d the first merge brought", clips, first.Clips)
	}
}

// 0.1.x is often ended by force, and then rows it committed are still in its log. The merge has to
// carry them, and the backup has to keep the log with the database it belongs to.
func TestMergeBackKeepsWhatA01xEndedByForceLeftInItsLog(t *testing.T) {
	s := newSoaked(t)
	endedByForce(t, filepath.Join(s.old.dataDir, databaseName), func(running *store.Store) {
		s.old.insertMatch(t, running, filepath.Join(s.old.videoDir, "five.mp4"), "npc_dota_hero_rubick")
	})

	result, err := MergeBack(ctx, s.mergeOptions())

	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.legacyMatches(t)["npc_dota_hero_rubick"]; !ok {
		t.Error("the row that was only in 0.1.x's log is missing from the merged library")
	}
	if _, err := os.Stat(result.BackupPath + "-wal"); err != nil {
		t.Fatalf("the backup lost its log: %v", err)
	}
	backup, err := store.OpenMigrated(ctx, result.BackupPath, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	found := false
	for _, match := range must[[]store.Match](t)(backup.FindAllMatches(ctx)) {
		found = found || match.Hero == "npc_dota_hero_rubick"
	}
	if !found {
		t.Error("the backup doesn't open as the library it was")
	}
}

// A recording or a cut this app stopped in the middle of is only in its journal or its clip queue, and
// only it can finish them.
func TestMergeBackWaitsForWorkOnlyThisAppCanFinish(t *testing.T) {
	cases := map[string]func(*testing.T, *store.Store){
		"a recording": func(t *testing.T, db *store.Store) {
			if err := db.OpenSession(ctx, store.Session{SessionID: "go", SurrogateID: "s", State: "recording",
				RecordConfirmedWallMs: 1, RecordStartedWallMs: 1, OpenedAt: 1, UpdatedAt: 2}); err != nil {
				t.Fatal(err)
			}
		},
		"a clip": func(t *testing.T, db *store.Store) {
			if _, err := db.InsertClip(ctx, store.NewClip{ParentMatchID: 1, Kind: "manual", EndOffsetS: 5,
				Status: "pending", CreatedAt: 1}); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, unfinished := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSoaked(t)
			db := openImported(t, s.opts)
			unfinished(t, db)
			db.Close()
			before := folderState(t, s.old.dataDir)

			_, err := MergeBack(ctx, s.mergeOptions())

			if !errors.Is(err, ErrUnfinishedWork) {
				t.Fatalf("err = %v, want ErrUnfinishedWork", err)
			}
			if after := folderState(t, s.old.dataDir); !reflect.DeepEqual(after, before) {
				t.Fatal("a refused merge changed the 0.1.x folder")
			}
		})
	}
}

func TestAMergeBackThatFailsPartWayLeaves01xAsItWas(t *testing.T) {
	cases := map[string]string{
		"the settings can't be saved":                 "settings.json.merging",
		"0.1.x's database can't be set aside":         databaseName,
		"the merged database can't be put into place": databaseName + ".merging",
	}
	for name, failingSuffix := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSoaked(t)
			originalSettings := s.legacySettings(t)
			matches := heroes(s.legacyMatches(t))
			failRename(t, failingSuffix)

			_, err := MergeBack(ctx, s.mergeOptions())

			if err == nil {
				t.Fatal("the merge succeeded although a rename failed")
			}
			if got := s.legacySettings(t); !bytes.Equal(got, originalSettings) {
				t.Errorf("0.1.x's settings were not put back:\n%s", got)
			}
			if got := heroes(s.legacyMatches(t)); !reflect.DeepEqual(got, matches) {
				t.Errorf("0.1.x's matches = %v, want %v", got, matches)
			}
			// Nothing left that would make the next run refuse, or be mistaken for a library.
			if leftovers, _ := filepath.Glob(filepath.Join(s.old.dataDir, "*.before-merge*")); len(leftovers) != 0 {
				t.Errorf("backups were left behind: %v", leftovers)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(s.old.dataDir, "*.merging*")); len(leftovers) != 0 {
				t.Errorf("staging files were left behind: %v", leftovers)
			}
		})
	}
}

// The budget is worked out from the archive drives as 0.1.x reads them: a key in one that only differs
// from its own in case is one 0.1.x never reads, and a cap in quotes is one it does.
func TestMergeBackReadsThe01xArchiveDrivesAs01xReadsThem(t *testing.T) {
	s := newSoaked(t)
	fields := s.old.legacyFields(t)
	fields["storageLocations"] = []map[string]any{{"id": "a", "path": s.old.archiveDir, "capGb": "500", "capGB": 40}}
	s.old.writeSettings(t, fields)
	opts := s.mergeOptions()
	opts.DiskSpace = func(string) (uint64, uint64, error) { return 1 << 30, 1000 << 30, nil }

	result, err := MergeBack(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	if result.Budget.ArchiveBytes != 500<<30 {
		t.Errorf("the archive drive's budget = %d GB, want 0.1.x's 500", result.Budget.ArchiveBytes>>30)
	}
}

// 0.1.x's JSON reader fails on a key it doesn't declare and then replaces the whole file with its
// backup or its defaults. A file that already has one is not what 0.1.x is running on.
func TestMergeBackRefusesA01xSettingsFileThat01xCantRead(t *testing.T) {
	s := newSoaked(t)
	var fields map[string]any
	json.Unmarshal(s.legacySettings(t), &fields)
	fields["readOnlyDirs"] = []string{}
	s.old.writeSettings(t, fields)
	before := folderState(t, s.old.dataDir)

	_, err := MergeBack(ctx, s.mergeOptions())

	if !errors.Is(err, ErrUnreadableSettings) {
		t.Fatalf("err = %v, want ErrUnreadableSettings", err)
	}
	if after := folderState(t, s.old.dataDir); !reflect.DeepEqual(after, before) {
		t.Fatal("a refused merge changed the 0.1.x folder")
	}
}

// 0.1.x releases, once, the unstarred recordings it adopted before its adoption floors existed. Run
// on the merged library, the release would take this app's own unstarred adoptions with them, from a
// folder 0.1.x never scans again, so the merge waits until it has run on 0.1.x's library alone.
func TestMergeBackWaitsFor01xsOneTimeReleaseOfItsOldAdoptions(t *testing.T) {
	s := newSoaked(t)
	marker := filepath.Join(s.old.dataDir, ReleaseMarkerName)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	before := folderState(t, s.old.dataDir)

	_, err := MergeBack(ctx, s.mergeOptions())

	if !errors.Is(err, ErrReleasePending) {
		t.Fatalf("err = %v, want ErrReleasePending", err)
	}
	if !strings.Contains(err.Error(), "#111") || !strings.Contains(err.Error(), "start it once") {
		t.Errorf("the refusal doesn't say which 0.1.x to start: %v", err)
	}
	if after := folderState(t, s.old.dataDir); !reflect.DeepEqual(after, before) {
		t.Fatal("a refused merge changed the 0.1.x folder")
	}

	released(t, s.old.dataDir)
	if result, err := MergeBack(ctx, s.mergeOptions()); err != nil || result.Matches != 3 {
		t.Fatalf("once 0.1.x has released them: result %+v, err %v", result, err)
	}
}

// 0.1.x lists under "retry" the rows its release held back while a clip was cut from them, and
// decides them again by id at its next start. The merge hands out fresh ids, so it waits until
// nothing is listed, and a file that can't say so counts as not done.
func TestMergeBackWaitsWhile01xStillHasRowsToDecideAgain(t *testing.T) {
	cases := map[string]struct {
		marker string
		wants  []string // in the refusal; none when the merge goes ahead
	}{
		"rows listed":       {`{"version":1,"releasedAtMs":1794866826428,"rows":2,"retry":[4,9]}`, []string{"2 recordings", "two starts", "finished cutting its clips", "start it once more", "tray"}},
		"no retry":          {`{"version":1,"releasedAtMs":1794866826428,"rows":0}`, nil},
		"an empty retry":    {`{"version":1,"releasedAtMs":1794866826428,"rows":0,"retry":[]}`, nil},
		"written by Go":     {"{\n  \"version\": 1,\n  \"releasedAtMs\": 1794866826428,\n  \"rows\": 3\n}", nil},
		"cut short":         {`{"version":1,"releasedAt`, []string{"can't be read", "Move it out of the folder"}},
		"empty":             {``, []string{"can't be read"}},
		"not an object":     {`[1]`, []string{"can't be read"}},
		"no rows":           {`{"version":1,"releasedAtMs":1794866826428}`, []string{"can't be read"}},
		"another version":   {`{"version":2,"releasedAtMs":1794866826428,"rows":0}`, []string{"can't be read"}},
		"retry not numbers": {`{"version":1,"releasedAtMs":1794866826428,"rows":0,"retry":["4"]}`, []string{"can't be read"}},
		"retry not a list":  {`{"version":1,"releasedAtMs":1794866826428,"rows":0,"retry":4}`, []string{"can't be read"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSoaked(t)
			marker := filepath.Join(s.old.dataDir, ReleaseMarkerName)
			if err := os.WriteFile(marker, []byte(c.marker), 0o644); err != nil {
				t.Fatal(err)
			}
			before := folderState(t, s.old.dataDir)

			result, err := MergeBack(ctx, s.mergeOptions())

			if c.wants == nil {
				if err != nil || result.Matches != 3 {
					t.Fatalf("result %+v, err %v, want the merge to go ahead", result, err)
				}
				if content, _ := os.ReadFile(marker); string(content) != c.marker {
					t.Errorf("the marker was changed to %q", content)
				}
				return
			}
			if !errors.Is(err, ErrReleasePending) {
				t.Fatalf("err = %v, want ErrReleasePending", err)
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal doesn't say %q: %v", want, err)
				}
			}
			if after := folderState(t, s.old.dataDir); !reflect.DeepEqual(after, before) {
				t.Fatal("a refused merge changed the 0.1.x folder")
			}
		})
	}

	t.Run("once 0.1.x has decided them", func(t *testing.T) {
		s := newSoaked(t)
		marker := filepath.Join(s.old.dataDir, ReleaseMarkerName)
		if err := os.WriteFile(marker, []byte(`{"version":1,"releasedAtMs":1,"rows":0,"retry":[3]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := MergeBack(ctx, s.mergeOptions()); !errors.Is(err, ErrReleasePending) {
			t.Fatalf("err = %v, want ErrReleasePending", err)
		}
		if err := os.WriteFile(marker, []byte(`{"version":1,"releasedAtMs":1,"rows":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if result, err := MergeBack(ctx, s.mergeOptions()); err != nil || result.Matches != 3 {
			t.Fatalf("result %+v, err %v", result, err)
		}
	})
}

// An older 0.1.x would be handed a database it doesn't know, and a newer schema has columns this
// merge wouldn't copy.
func TestMergeBackRefusesADatabaseAtAnotherSchemaVersion(t *testing.T) {
	s := newSoaked(t)
	rawExec(t, filepath.Join(s.old.dataDir, databaseName), `PRAGMA user_version = 6`)

	_, err := MergeBack(ctx, s.mergeOptions())

	if !errors.Is(err, ErrUnknownSchema) {
		t.Fatalf("err = %v, want ErrUnknownSchema", err)
	}
}

func TestAMergeBackWithNothingToBringBackChangesNothing(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	if _, err := Import(ctx, opts); err != nil {
		t.Fatal(err)
	}
	released(t, old.dataDir)
	before := folderState(t, old.dataDir)

	result, err := MergeBack(ctx, MergeOptions{LegacyDataDir: old.dataDir, DataDir: opts.DataDir,
		DatabaseName: databaseName, DefaultVideoDir: opts.DefaultVideoDir, Logger: quietLog()})

	if err != nil {
		t.Fatal(err)
	}
	if result.changesSomething() || result.BackupPath != "" {
		t.Errorf("result = %+v", result)
	}
	if after := folderState(t, old.dataDir); !reflect.DeepEqual(after, before) {
		t.Fatal("a merge with nothing to bring back changed the 0.1.x folder")
	}
}
