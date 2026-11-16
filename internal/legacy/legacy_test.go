package legacy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const databaseName = "dota-recorder.sqlite"

var ctx = context.Background()

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// oldInstall is a stand-in for a 0.1.x data folder with its recordings on two drives.
type oldInstall struct {
	dataDir, videoDir, archiveDir, previousDir string
	matchID                                    int64
}

func newOldInstall(t *testing.T) *oldInstall {
	t.Helper()
	drives := t.TempDir()
	old := &oldInstall{
		dataDir:     t.TempDir(),
		videoDir:    filepath.Join(drives, "Dota2Rec"),
		archiveDir:  filepath.Join(drives, "archive"),
		previousDir: filepath.Join(drives, "older"),
	}
	db, err := store.OpenMigrated(ctx, filepath.Join(old.dataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	old.matchID = old.insertMatch(t, db, filepath.Join(old.videoDir, "one.mp4"), "npc_dota_hero_axe")
	old.insertMatch(t, db, filepath.Join(old.archiveDir, "two.mp4"), "npc_dota_hero_lina")
	if _, err := db.InsertMarker(ctx, old.matchID, "kill", 12.5, nil, "", "gsi"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertClip(ctx, store.NewClip{
		ParentMatchID: old.matchID, Kind: "manual", EndOffsetS: 10, Status: "ready",
		VideoPath: filepath.Join(old.videoDir, "clips", "clip.mp4"), CreatedAt: 2_000,
	}); err != nil {
		t.Fatal(err)
	}
	// A match 0.1.x is recording right now.
	if err := db.OpenSession(ctx, store.Session{
		SessionID: "live", SurrogateID: "s", State: "recording", Hero: "npc_dota_hero_puck",
		RecordConfirmedWallMs: 1_000, RecordStartedWallMs: 1_000, OpenedAt: 1_000, UpdatedAt: 2_000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	old.writeSettings(t, map[string]any{
		"resolution":          "2560x1440",
		"encoder":             "nvenc",
		"fps":                 60,
		"quality":             "HQ",
		"format":              "mkv",
		"retentionCapGb":      80,
		"storageLocations":    []map[string]any{{"id": "a", "path": old.archiveDir, "capGb": 500}},
		"obsHost":             "127.0.0.1",
		"obsPort":             4466,
		"obsPassword":         "the-old-apps-secret",
		"videoDir":            old.videoDir,
		"previousVideoDirs":   []string{old.previousDir},
		"previousArchiveDirs": []string{},
		"accountId":           96828122,
		"opendotaApiKey":      "key-123",
		"gsiAuthToken":        "the-old-apps-token",
		"audioSources":        []map[string]any{{"id": "x", "kind": "application", "target": "::dota2.exe", "label": "Dota 2", "volume": 80, "muted": false}},
		"autoClipOnRampage":   true,
		"clipPaddingSeconds":  12,
		"recordDemoMatches":   true,
	})
	return old
}

func (o *oldInstall) insertMatch(t *testing.T, db *store.Store, videoPath, hero string) int64 {
	t.Helper()
	id, err := db.InsertMatch(ctx, store.NewMatch{Hero: hero, VideoPath: videoPath, EnrichmentState: "enriched", CreatedAt: 1_000})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (o *oldInstall) writeSettings(t *testing.T, values map[string]any) {
	t.Helper()
	content, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.dataDir, settingsFileName), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (o *oldInstall) options(t *testing.T) Options {
	t.Helper()
	return Options{
		LegacyDataDir:   o.dataDir,
		DataDir:         t.TempDir(),
		DatabaseName:    databaseName,
		DefaultVideoDir: filepath.Join(t.TempDir(), "Dota2RecGo"),
		Now:             func() time.Time { return time.Date(2026, 11, 9, 20, 0, 0, 0, time.UTC) },
		Logger:          quietLog(),
	}
}

// folderState lists every file under dir with its content hash, so any write there shows up.
func folderState(t *testing.T, dir string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		state[path] = hex.EncodeToString(sum[:]) + "@" + info.ModTime().String()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func openImported(t *testing.T, opts Options) *store.Store {
	t.Helper()
	db, err := store.OpenMigrated(ctx, filepath.Join(opts.DataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func loadImportedSettings(t *testing.T, opts Options) *settings.Settings {
	t.Helper()
	config, err := settings.Load(opts.DataDir, opts.DefaultVideoDir, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	return config.Get()
}

func TestImportCopiesTheLibraryAndLeavesThe01xFolderExactlyAsItWas(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	before := folderState(t, old.dataDir)

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	if after := folderState(t, old.dataDir); !reflect.DeepEqual(after, before) {
		t.Fatalf("the 0.1.x folder changed:\nbefore %v\nafter  %v", before, after)
	}
	if result.Matches != 2 || result.Clips != 1 || result.BackupPath != "" {
		t.Fatalf("result = %+v", result)
	}
	db := openImported(t, opts)
	matches, err := db.FindAllMatches(ctx)
	if err != nil || len(matches) != 2 {
		t.Fatalf("matches = %d, err = %v", len(matches), err)
	}
	markers, err := db.FindMarkers(ctx, old.matchID)
	if err != nil || len(markers) != 1 {
		t.Fatalf("markers = %v, err = %v", markers, err)
	}
	clips, err := db.FindClipsByMatch(ctx, old.matchID)
	if err != nil || len(clips) != 1 {
		t.Fatalf("clips = %v, err = %v", clips, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(opts.DataDir, "*.importing*")); len(leftovers) != 0 {
		t.Fatalf("staging files were left behind: %v", leftovers)
	}
}

// A recording 0.1.x is in the middle of is 0.1.x's to finish. Left in the journal, this app's crash
// recovery would turn it into a match of its own at the next start.
func TestARecording01xIsInTheMiddleOfIsNotImported(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	if result.DroppedSessions != 1 {
		t.Fatalf("dropped sessions = %d, want 1", result.DroppedSessions)
	}
	unfinished, err := openImported(t, opts).FindUnfinished(ctx)
	if err != nil || len(unfinished) != 0 {
		t.Fatalf("unfinished = %v, err = %v", unfinished, err)
	}
}

func TestImportCopiesTheUsersChoicesAndNothingThatBelongsToEachApp(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)

	if _, err := Import(ctx, opts); err != nil {
		t.Fatal(err)
	}

	got := loadImportedSettings(t, opts)
	if got.Resolution != "2560x1440" || got.Encoder != "nvenc" || got.FPS != 60 || got.Quality != "HQ" || got.Format != "mkv" {
		t.Errorf("video settings = %+v", got)
	}
	if got.RetentionCapGB != 80 || !got.AutoClipOnRampage || got.ClipPaddingSeconds != 12 || !got.RecordDemoMatches {
		t.Errorf("retention and clip settings = %+v", got)
	}
	if got.AccountID == nil || *got.AccountID != 96828122 || got.OpenDotaAPIKey != "key-123" {
		t.Errorf("account = %v, key = %q", got.AccountID, got.OpenDotaAPIKey)
	}
	if len(got.AudioSources) == 0 || got.AudioSources[0].ID != "x" || got.AudioSources[0].Volume != 80 {
		t.Errorf("audio sources = %+v", got.AudioSources)
	}

	if got.OBSPort != settings.ManagedOBSPort || got.OBSPassword == "the-old-apps-secret" {
		t.Errorf("the OBS connection was copied: port %d", got.OBSPort)
	}
	if got.GSIAuthToken == "the-old-apps-token" {
		t.Error("the GSI token was copied: this app's cfg has its own")
	}
	if got.VideoDir != opts.DefaultVideoDir || len(got.StorageLocations) != 0 || len(got.PreviousVideoDirs) != 0 {
		t.Errorf("this app's own folders changed: video %q, archives %v, previous %v", got.VideoDir, got.StorageLocations, got.PreviousVideoDirs)
	}
}

// legacyFields returns 0.1.x's settings.json as fields, for a test to change.
func (o *oldInstall) legacyFields(t *testing.T) map[string]any {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(o.dataDir, settingsFileName))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(content, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

// 0.1.x reads its keys exactly, in its archive drives too, so the import must: a hand-added
// "retentionCapGB" is a key 0.1.x never read, and taken here it would have this app sweep to a cap
// 0.1.x never had. A number 0.1.x reads in quotes is read here too, so the archive drive it is in still
// becomes read-only.
func TestImportReadsThe01xSettingsAs01xReadsThem(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	fields := old.legacyFields(t)
	fields["retentionCapGB"] = "40"
	fields["storageLocations"] = []map[string]any{{"id": "a", "path": old.archiveDir, "capGb": "500", "PATH": `C:\`}}
	old.writeSettings(t, fields)

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	got := loadImportedSettings(t, opts)
	if got.RetentionCapGB != 80 || got.Resolution != "2560x1440" || got.AccountID == nil {
		t.Errorf("cap %d GB, resolution %q, account %v, want 0.1.x's 80 and the rest of its file", got.RetentionCapGB,
			got.Resolution, got.AccountID)
	}
	if !slices.Contains(result.ReadOnlyDirs, old.archiveDir) || slices.Contains(result.ReadOnlyDirs, `C:\`) {
		t.Errorf("read-only folders = %v, want 0.1.x's archive drive and not the case variant's", result.ReadOnlyDirs)
	}
}

// A value 0.1.x can't read either makes the whole file unreadable, as in 0.1.x. Dropping that
// setting alone could drop an archive drive, which then would be neither read-only to this app nor
// checked against its own folders, so the import refuses and names the key.
func TestImportRefusesA01xSettingsFileWithAValueThatDoesntFit(t *testing.T) {
	cases := map[string]func(fields map[string]any, old *oldInstall){
		"clipPaddingSeconds": func(fields map[string]any, _ *oldInstall) { fields["clipPaddingSeconds"] = "twelve" },
		"storageLocations[0].capGb": func(fields map[string]any, old *oldInstall) {
			fields["storageLocations"] = []map[string]any{{"id": "a", "path": old.archiveDir, "capGb": "twelve"}}
		},
	}
	for key, change := range cases {
		t.Run(key, func(t *testing.T) {
			old := newOldInstall(t)
			opts := old.options(t)
			fields := old.legacyFields(t)
			change(fields, old)
			old.writeSettings(t, fields)

			_, err := Import(ctx, opts)

			if err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "twelve") {
				t.Fatalf("err = %v, want a refusal that names %s and not its value", err, key)
			}
			if _, err := os.Stat(filepath.Join(opts.DataDir, databaseName)); err == nil {
				t.Error("a refused import put a database in place")
			}
		})
	}
}

// The merge-back reads which folders are this app's from its settings, as the app reads them. A key
// that only differs from "videoDir" in case would otherwise send it to a folder the app never used,
// and every recording it made would be left out of 0.1.x's library. A file the app can't read sends
// it to the backup, as it does the app.
func TestTheMergeBackReadsThisAppsSettingsAsTheAppReadsThem(t *testing.T) {
	cases := map[string]struct{ content, backup string }{
		"a case variant": {`{"videoDir": "D:/Dota2RecGo", "VideoDir": "E:/Elsewhere"}`, ""},
		"a value that doesn't fit": {`{"videoDir": "E:/Elsewhere", "storageLocations": "not a list"}`,
			`{"videoDir": "D:/Dota2RecGo"}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(c.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if c.backup != "" {
				if err := os.WriteFile(filepath.Join(dir, settingsFileName+".bak"), []byte(c.backup), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			own, err := readOwnSettings(dir, `C:\default`, quietLog())

			if err != nil {
				t.Fatal(err)
			}
			if own.VideoDir != "D:/Dota2RecGo" {
				t.Errorf("video folder %q, want the one the app records into", own.VideoDir)
			}
		})
	}
}

func TestThe01xFoldersBecomeReadOnly(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	want := []string{old.videoDir, old.archiveDir, old.previousDir}
	if !reflect.DeepEqual(result.ReadOnlyDirs, want) {
		t.Fatalf("read-only folders = %v, want %v", result.ReadOnlyDirs, want)
	}
	got := loadImportedSettings(t, opts)
	for _, recording := range []string{filepath.Join(old.videoDir, "one.mp4"), filepath.Join(old.archiveDir, "two.mp4"), filepath.Join(old.previousDir, "x.mp4")} {
		if !settings.IsUnder(recording, got.Roots()) {
			t.Errorf("%s can't be played", recording)
		}
		if !got.IsReadOnly(recording) {
			t.Errorf("%s could be deleted or moved by this app", recording)
		}
	}
	if got.IsReadOnly(filepath.Join(got.VideoDir, "new.mp4")) {
		t.Error("this app's own recordings became read-only")
	}
}

func TestImportRefusesALibraryThatAlreadyHasRecordings(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	own, err := store.OpenMigrated(ctx, filepath.Join(opts.DataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := own.InsertMatch(ctx, store.NewMatch{Hero: "npc_dota_hero_zuus", CreatedAt: 5_000}); err != nil {
		t.Fatal(err)
	}
	own.Close()

	_, err = Import(ctx, opts)

	if !errors.Is(err, ErrLibraryNotEmpty) {
		t.Fatalf("err = %v, want ErrLibraryNotEmpty", err)
	}
	matches, findErr := openImported(t, opts).FindAllMatches(ctx)
	if findErr != nil || len(matches) != 1 || matches[0].Hero != "npc_dota_hero_zuus" {
		t.Fatalf("this app's library changed: %+v, %v", matches, findErr)
	}
	if got := loadImportedSettings(t, opts).ReadOnlyDirs; len(got) != 0 {
		t.Fatalf("a refused import changed the settings: %v", got)
	}
}

func TestReplaceKeepsThePreviousDatabaseBesideTheNewOne(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	own, err := store.OpenMigrated(ctx, filepath.Join(opts.DataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := own.InsertMatch(ctx, store.NewMatch{Hero: "npc_dota_hero_zuus", CreatedAt: 5_000}); err != nil {
		t.Fatal(err)
	}
	own.Close()
	opts.Replace = true

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	wantBackup := filepath.Join(opts.DataDir, databaseName+".before-import.20261109-200000")
	if result.BackupPath != wantBackup {
		t.Fatalf("backup = %q, want %q", result.BackupPath, wantBackup)
	}
	previous, err := store.OpenMigrated(ctx, result.BackupPath, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	kept, err := previous.FindAllMatches(ctx)
	if err != nil || len(kept) != 1 || kept[0].Hero != "npc_dota_hero_zuus" {
		t.Fatalf("the previous database lost its rows: %+v, %v", kept, err)
	}
	matches, err := openImported(t, opts).FindAllMatches(ctx)
	if err != nil || len(matches) != 2 {
		t.Fatalf("matches = %d, err = %v", len(matches), err)
	}
}

// Replace refreshes an earlier import, and what that brought is still in 0.1.x's library. A recording
// this app made is only in this one, so Replace must not take it out unless told to.
func TestReplaceRefusesALibraryWithRecordingsThisAppMadeUnlessToldToDiscardThem(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	if _, err := Import(ctx, opts); err != nil {
		t.Fatal(err)
	}
	own := openImported(t, opts)
	recorded, err := own.InsertMatch(ctx, store.NewMatch{
		Hero: "npc_dota_hero_zuus", VideoPath: filepath.Join(opts.DefaultVideoDir, "2026-11-10 20-00-00.mp4"),
		Starred: true, CreatedAt: 9_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := own.InsertClip(ctx, store.NewClip{
		ParentMatchID: recorded, Kind: "manual", EndOffsetS: 10, Status: "ready",
		VideoPath: filepath.Join(opts.DefaultVideoDir, "clips", "9-clip-2.mp4"), CreatedAt: 9_500,
	}); err != nil {
		t.Fatal(err)
	}
	// A clip this app cut from an imported 0.1.x match is its own as well.
	if _, err := own.InsertClip(ctx, store.NewClip{
		ParentMatchID: old.matchID, Kind: "manual", EndOffsetS: 10, Status: "ready",
		VideoPath: filepath.Join(opts.DefaultVideoDir, "clips", "1-clip-3.mp4"), CreatedAt: 9_600,
	}); err != nil {
		t.Fatal(err)
	}
	own.Close()
	opts.Replace = true

	_, err = Import(ctx, opts)

	if !errors.Is(err, ErrOwnRecordings) {
		t.Fatalf("err = %v, want ErrOwnRecordings", err)
	}
	if !strings.Contains(err.Error(), "1 match (1 starred) and 2 clips") {
		t.Errorf("the refusal doesn't say what would be lost: %v", err)
	}
	if backups, _ := filepath.Glob(filepath.Join(opts.DataDir, databaseName+".before-import.*")); len(backups) != 0 {
		t.Fatalf("a refused import set the database aside: %v", backups)
	}
	check, err := store.OpenMigrated(ctx, filepath.Join(opts.DataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	_, findErr := check.FindMatch(ctx, recorded)
	check.Close()
	if findErr != nil {
		t.Fatalf("this app's own recording left its library: %v", findErr)
	}

	opts.DiscardOwnRecordings = true
	if _, err := Import(ctx, opts); err != nil {
		t.Fatalf("with DiscardOwnRecordings: %v", err)
	}
}

// A star set in this app on a match from 0.1.x is only in this app's library until the merge-back
// carries it, so refreshing the import must keep it, and only on the match it was set on.
func TestReplaceKeepsTheStarsSetHereOnMatchesAndClipsFrom01x(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	if _, err := Import(ctx, opts); err != nil {
		t.Fatal(err)
	}
	own := openImported(t, opts)
	var linaID int64
	matches, err := own.FindAllMatches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range matches {
		if match.Hero == "npc_dota_hero_lina" {
			linaID = match.ID
		}
	}
	clips, err := own.FindClipsByMatch(ctx, old.matchID)
	if err != nil || len(clips) != 1 {
		t.Fatalf("clips = %v, err = %v", clips, err)
	}
	for _, star := range []func() (int64, error){
		func() (int64, error) { return own.SetMatchStarred(ctx, old.matchID, true) },
		func() (int64, error) { return own.SetClipStarred(ctx, clips[0].ID, true) },
		func() (int64, error) { return own.SetMatchStarred(ctx, linaID, true) },
	} {
		if _, err := star(); err != nil {
			t.Fatal(err)
		}
	}
	own.Close()
	// 0.1.x deleted lina since, and gave its id to its next recording.
	legacy, err := store.OpenMigrated(ctx, filepath.Join(old.dataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.DeleteMatch(ctx, linaID); err != nil {
		t.Fatal(err)
	}
	if reused := old.insertMatch(t, legacy, filepath.Join(old.videoDir, "three.mp4"), "npc_dota_hero_tiny"); reused != linaID {
		t.Fatalf("the fixture's new match got id %d, not lina's %d", reused, linaID)
	}
	legacy.Close()
	opts.Replace = true

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	if result.KeptStars != 2 {
		t.Errorf("kept stars = %d, want the match's and the clip's", result.KeptStars)
	}
	db, err := store.OpenMigrated(ctx, filepath.Join(opts.DataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if axe, err := db.FindMatch(ctx, old.matchID); err != nil || !axe.Starred {
		t.Errorf("the star on the match from 0.1.x was dropped: %+v, %v", axe, err)
	}
	if clip, err := db.FindClip(ctx, clips[0].ID); err != nil || !clip.Starred {
		t.Errorf("the star on the clip from 0.1.x was dropped: %+v, %v", clip, err)
	}
	if tiny, err := db.FindMatch(ctx, linaID); err != nil || tiny.Starred {
		t.Errorf("the star landed on the newer match that took lina's id: %+v, %v", tiny, err)
	}
}

// A folder can't be both this app's to manage and off limits to it.
func TestImportRefusesWhenThisAppRecordsIntoAFolder01xUses(t *testing.T) {
	old := newOldInstall(t)
	cases := map[string]string{
		"the same folder":      old.videoDir,
		"a folder inside it":   filepath.Join(old.videoDir, "go"),
		"a folder around both": filepath.Dir(old.videoDir),
	}
	for name, videoDir := range cases {
		t.Run(name, func(t *testing.T) {
			opts := old.options(t)
			opts.DefaultVideoDir = videoDir

			_, err := Import(ctx, opts)

			if !errors.Is(err, ErrSharedFolder) {
				t.Fatalf("err = %v, want ErrSharedFolder", err)
			}
			if _, statErr := os.Stat(filepath.Join(opts.DataDir, databaseName)); statErr == nil {
				t.Fatal("a refused import left a database behind")
			}
		})
	}
}

func TestImportNeedsBothThe01xDatabaseAndItsSettings(t *testing.T) {
	t.Run("no settings", func(t *testing.T) {
		old := newOldInstall(t)
		os.Remove(filepath.Join(old.dataDir, settingsFileName))
		if _, err := Import(ctx, old.options(t)); !errors.Is(err, ErrNoLegacyLibrary) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no database", func(t *testing.T) {
		old := newOldInstall(t)
		os.Remove(filepath.Join(old.dataDir, databaseName))
		if _, err := Import(ctx, old.options(t)); !errors.Is(err, ErrNoLegacyLibrary) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the same folder twice", func(t *testing.T) {
		old := newOldInstall(t)
		opts := old.options(t)
		opts.DataDir = old.dataDir
		if _, err := Import(ctx, opts); err == nil || !strings.Contains(err.Error(), "same folder") {
			t.Fatalf("err = %v", err)
		}
	})
}

// 0.1.x is usually running during an import. Rows it has committed but not yet folded into the main
// file are in the log, and the copy has to carry them.
func TestRowsStillInThe01xLogAreImported(t *testing.T) {
	old := newOldInstall(t)
	running, err := store.OpenMigrated(ctx, filepath.Join(old.dataDir, databaseName), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	old.insertMatch(t, running, filepath.Join(old.videoDir, "three.mp4"), "npc_dota_hero_rubick")
	if info, err := os.Stat(filepath.Join(old.dataDir, databaseName+"-wal")); err != nil || info.Size() == 0 {
		t.Skipf("the fixture has no write-ahead log to copy (%v), so this test proves nothing here", err)
	}
	opts := old.options(t)

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	if result.Matches != 3 {
		t.Fatalf("matches = %d, want the two on disk and the one in the log", result.Matches)
	}
	matches, err := openImported(t, opts).FindAllMatches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var heroes []string
	for _, match := range matches {
		heroes = append(heroes, match.Hero)
	}
	sort.Strings(heroes)
	if !reflect.DeepEqual(heroes, []string{"npc_dota_hero_axe", "npc_dota_hero_lina", "npc_dota_hero_rubick"}) {
		t.Fatalf("heroes = %v", heroes)
	}
}

// A second import must not stack the folders up twice.
func TestImportingAgainKeepsEachReadOnlyFolderOnce(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	if _, err := Import(ctx, opts); err != nil {
		t.Fatal(err)
	}
	opts.Replace = true

	result, err := Import(ctx, opts)

	if err != nil {
		t.Fatal(err)
	}
	if want := []string{old.videoDir, old.archiveDir, old.previousDir}; !reflect.DeepEqual(result.ReadOnlyDirs, want) {
		t.Fatalf("read-only folders = %v, want %v", result.ReadOnlyDirs, want)
	}
}

func TestTheFingerprintChangesWhenTheDatabaseOrItsLogDoes(t *testing.T) {
	database := filepath.Join(t.TempDir(), databaseName)
	os.WriteFile(database, []byte("one"), 0o644)
	first := fingerprint(database)

	os.WriteFile(database+"-wal", []byte("log"), 0o644)
	second := fingerprint(database)
	os.WriteFile(database, []byte("longer"), 0o644)
	third := fingerprint(database)

	if first == second || second == third {
		t.Fatalf("fingerprints did not change: %q, %q, %q", first, second, third)
	}
}

// failRename makes every rename of a path with the given suffix fail, for one test.
func failRename(t *testing.T, suffix string) {
	t.Helper()
	original := rename
	rename = func(oldPath, newPath string) error {
		if strings.HasSuffix(oldPath, suffix) {
			return errors.New("the file is in use")
		}
		return original(oldPath, newPath)
	}
	t.Cleanup(func() { rename = original })
}

// ownLibrary gives the Go app a database of its own with one match, and returns its path.
func ownLibrary(t *testing.T, opts Options) string {
	t.Helper()
	path := filepath.Join(opts.DataDir, databaseName)
	own, err := store.OpenMigrated(ctx, path, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := own.InsertMatch(ctx, store.NewMatch{Hero: "npc_dota_hero_zuus", CreatedAt: 5_000}); err != nil {
		t.Fatal(err)
	}
	if err := own.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// A database set aside without its log would leave that log beside the next database, for SQLite to
// replay into it. So the move is all or nothing.
func TestADatabaseThatCannotBeSetAsideWholeIsPutBack(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	opts.Replace = true
	// The check for this app's own recordings opens the database, and SQLite would throw the made-up
	// log away before the move this test is about is tried.
	opts.DiscardOwnRecordings = true
	target := ownLibrary(t, opts)
	if err := os.WriteFile(target+"-wal", []byte("the old database's log"), 0o644); err != nil {
		t.Fatal(err)
	}
	failRename(t, databaseName+"-wal")

	_, err := Import(ctx, opts)

	if err == nil {
		t.Fatal("the import succeeded although the log could not be moved")
	}
	if log, readErr := os.ReadFile(target + "-wal"); readErr != nil || string(log) != "the old database's log" {
		t.Fatalf("the old log is not where it was: %q, %v", log, readErr)
	}
	if backups, _ := filepath.Glob(target + ".before-import.*"); len(backups) != 0 {
		t.Fatalf("half a backup was left behind: %v", backups)
	}
	os.Remove(target + "-wal")
	matches, findErr := openImported(t, opts).FindAllMatches(ctx)
	if findErr != nil || len(matches) != 1 || matches[0].Hero != "npc_dota_hero_zuus" {
		t.Fatalf("this app's database is not back in place: %+v, %v", matches, findErr)
	}
}

func TestAnImportThatCannotPutItsDatabaseInPlaceRestoresTheOldOne(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	opts.Replace = true
	ownLibrary(t, opts)
	failRename(t, ".importing")

	_, err := Import(ctx, opts)

	if err == nil {
		t.Fatal("the import succeeded although the new database could not be put in place")
	}
	matches, findErr := openImported(t, opts).FindAllMatches(ctx)
	if findErr != nil || len(matches) != 1 || matches[0].Hero != "npc_dota_hero_zuus" {
		t.Fatalf("this app's database is not back in place: %+v, %v", matches, findErr)
	}
}

// A failed import leaves this app's database as it was, so it must leave the settings that go with it
// as they were too. 0.1.x's retention cap alone would have the next start sweep this app's own
// recordings down to 0.1.x's budget, after an import that said it failed.
func TestAFailedImportPutsThisAppsSettingsBack(t *testing.T) {
	cases := map[string]string{
		"the old database can't be set aside":    databaseName,
		"the new database can't be put in place": ".importing",
	}
	for name, failingSuffix := range cases {
		t.Run(name, func(t *testing.T) {
			old := newOldInstall(t)
			opts := old.options(t)
			opts.Replace = true
			ownLibrary(t, opts)
			config, err := settings.Load(opts.DataDir, opts.DefaultVideoDir, quietLog())
			if err != nil {
				t.Fatal(err)
			}
			err = config.Update(func(s *settings.Settings) {
				s.RetentionCapGB = 100
				s.Resolution = "1280x720"
				s.RecordDemoMatches = false
				s.AudioSources = []settings.AudioSource{{ID: "mine", Kind: "application", Target: "::dota2.exe", Label: "Dota 2", Volume: 40}}
			})
			if err != nil {
				t.Fatal(err)
			}
			failRename(t, failingSuffix)

			_, err = Import(ctx, opts)

			if err == nil {
				t.Fatal("the import succeeded although its database could not be put in place")
			}
			got := loadImportedSettings(t, opts)
			if got.RetentionCapGB != 100 || got.Resolution != "1280x720" || got.RecordDemoMatches {
				t.Errorf("0.1.x's choices stayed: cap %d GB, resolution %s, demo matches %v", got.RetentionCapGB, got.Resolution, got.RecordDemoMatches)
			}
			if len(got.AudioSources) == 0 || got.AudioSources[0].ID != "mine" || got.AudioSources[0].Volume != 40 {
				t.Errorf("0.1.x's audio sources stayed: %+v", got.AudioSources)
			}
			// Only ever a protection, so it is kept.
			if want := []string{old.videoDir, old.archiveDir, old.previousDir}; !reflect.DeepEqual(got.ReadOnlyDirs, want) {
				t.Errorf("read-only folders = %v, want %v", got.ReadOnlyDirs, want)
			}
		})
	}
}

// The folders are made read-only before the database arrives. The other way round, a failed save
// would leave a library of 0.1.x recordings this app believed were its own to budget.
func TestTheFoldersAreReadOnlyBeforeTheDatabaseArrives(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	var readOnlyAtSwap []string
	original := rename
	rename = func(oldPath, newPath string) error {
		if strings.HasSuffix(oldPath, databaseName) {
			readOnlyAtSwap = loadImportedSettings(t, opts).ReadOnlyDirs
		}
		return original(oldPath, newPath)
	}
	t.Cleanup(func() { rename = original })
	ownLibrary(t, opts)
	opts.Replace = true

	if _, err := Import(ctx, opts); err != nil {
		t.Fatal(err)
	}

	if len(readOnlyAtSwap) != 3 {
		t.Fatalf("read-only folders when the database was swapped = %v, want all three already saved", readOnlyAtSwap)
	}
}

// 0.1.x's record of its one-time release comes with the library it was run on. Without it, this
// app's first start would run the release again on the copy with no cutoff, and list fewer of
// 0.1.x's recordings than 0.1.x does. The record is copied byte for byte, "retry" list and all, and
// one this app wrote for the library the import sets aside is kept beside it. The floors are this
// app's own and are left alone.
func TestImportCarriesThe01xRecordOfItsRelease(t *testing.T) {
	const legacyRecord = `{"version":1,"releasedAtMs":1794866826428,"rows":2,"retry":[1]}`
	const ownRecord = "{\n  \"version\": 1,\n  \"releasedAtMs\": 1794000000000,\n  \"rows\": 0\n}"
	const floors = `{"version":1,"floors":{}}`
	// This app's record of a release on the library the import replaces, with rows of that library
	// to decide again, and as it is kept: the same, less the list.
	const ownRetrying = `{"version":1,"releasedAtMs":1794000000000,"rows":4,"retry":[1,2]}`
	const ownKept = "{\n  \"version\": 1,\n  \"releasedAtMs\": 1794000000000,\n  \"rows\": 4\n}"
	const ownUnreadable = `{"version":1,"releasedAt`
	cases := map[string]struct {
		legacy, own  string // "" for none
		floors       bool
		replace      bool
		want         ReleaseImport
		wantRecord   string // this app's record afterwards, "" for none
		previous     bool
		droppedRetry int
		unreadable   bool
	}{
		"when only this app has one, with rows to decide again": {own: ownRetrying, replace: true, want: ReleaseOwnKept,
			wantRecord: ownKept, previous: true, droppedRetry: 2},
		"when only this app has one it can't read": {own: ownUnreadable, replace: true, want: ReleaseOwnKept,
			wantRecord: ownUnreadable, unreadable: true},
		"into a data folder that never booted": {legacy: legacyRecord, want: ReleaseCopied, wantRecord: legacyRecord},
		"beside floors this app saved":         {legacy: legacyRecord, floors: true, want: ReleaseCopied, wantRecord: legacyRecord},
		"over this app's own record":           {legacy: legacyRecord, own: ownRecord, replace: true, want: ReleaseCopied, wantRecord: legacyRecord, previous: true},
		"over the same record":                 {legacy: legacyRecord, own: legacyRecord, replace: true, want: ReleaseCopied, wantRecord: legacyRecord},
		"when neither has one":                 {want: ReleaseLeftToThisApp},
		"when only this app has one":           {own: ownRecord, replace: true, want: ReleaseOwnKept, wantRecord: ownRecord},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			old := newOldInstall(t)
			opts := old.options(t)
			opts.Replace = c.replace
			record := filepath.Join(opts.DataDir, ReleaseMarkerName)
			write := func(path, content string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.legacy != "" {
				write(filepath.Join(old.dataDir, ReleaseMarkerName), c.legacy)
			}
			if c.replace {
				ownLibrary(t, opts)
			}
			if c.own != "" {
				write(record, c.own)
			}
			if c.floors {
				write(filepath.Join(opts.DataDir, "orphan-adoption-floors.json"), floors)
			}
			before := folderState(t, old.dataDir)

			result, err := Import(ctx, opts)

			if err != nil {
				t.Fatal(err)
			}
			if result.Release != c.want || result.DroppedRetry != c.droppedRetry || result.UnreadableOwnRelease != c.unreadable {
				t.Errorf("release = %v, dropped %d, unreadable %v; want %v, %d, %v", result.Release,
					result.DroppedRetry, result.UnreadableOwnRelease, c.want, c.droppedRetry, c.unreadable)
			}
			content, err := os.ReadFile(record)
			switch {
			case c.wantRecord == "" && !errors.Is(err, os.ErrNotExist):
				t.Errorf("this app has a record %q (%v), want none", content, err)
			case c.wantRecord != "" && string(content) != c.wantRecord:
				t.Errorf("this app's record = %q (%v), want %q", content, err, c.wantRecord)
			}
			if c.previous {
				if want := record + ".before-import.20261109-200000"; result.PreviousReleaseMarker != want {
					t.Errorf("this app's own record went to %q, want %q", result.PreviousReleaseMarker, want)
				}
				if kept, _ := os.ReadFile(result.PreviousReleaseMarker); string(kept) != c.own {
					t.Errorf("this app's own record was kept as %q", kept)
				}
			} else if result.PreviousReleaseMarker != "" {
				t.Errorf("kept %s, though there was nothing different to keep", result.PreviousReleaseMarker)
			}
			if c.floors {
				if got, _ := os.ReadFile(filepath.Join(opts.DataDir, "orphan-adoption-floors.json")); string(got) != floors {
					t.Errorf("this app's floors changed to %q", got)
				}
			}
			if after := folderState(t, old.dataDir); !reflect.DeepEqual(after, before) {
				t.Error("the import changed the 0.1.x folder")
			}
		})
	}
}

// A failed import leaves this app's record of the release as it was, with the database it goes with.
func TestAFailedImportPutsThisAppsRecordOfTheReleaseBack(t *testing.T) {
	const legacyRecord = `{"version":1,"releasedAtMs":1794866826428,"rows":0}`
	const ownRecord = `{"version":1,"releasedAtMs":1794000000000,"rows":3}`
	failures := map[string]string{
		"the record can't be written":            ReleaseMarkerName + ".merging",
		"the old database can't be set aside":    databaseName,
		"the new database can't be put in place": ".importing",
	}
	records := []struct{ legacy, own string }{
		{legacyRecord, ""},
		{legacyRecord, ownRecord},
		// Kept without its list, which a failed import must put back.
		{"", `{"version":1,"releasedAtMs":1794000000000,"rows":3,"retry":[1]}`},
	}
	for name, failingSuffix := range failures {
		for _, r := range records {
			own := r.own
			t.Run(fmt.Sprintf("%s, 0.1.x record %v, own record %q", name, r.legacy != "", own), func(t *testing.T) {
				old := newOldInstall(t)
				opts := old.options(t)
				opts.Replace = true
				ownLibrary(t, opts)
				if r.legacy != "" {
					if err := os.WriteFile(filepath.Join(old.dataDir, ReleaseMarkerName), []byte(r.legacy), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				record := filepath.Join(opts.DataDir, ReleaseMarkerName)
				if own != "" {
					if err := os.WriteFile(record, []byte(own), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				failRename(t, failingSuffix)

				_, err := Import(ctx, opts)

				if err == nil {
					t.Fatal("the import succeeded although a rename failed")
				}
				content, readErr := os.ReadFile(record)
				if own == "" && !errors.Is(readErr, os.ErrNotExist) {
					t.Errorf("the copy of 0.1.x's record stayed: %q (%v)", content, readErr)
				}
				if own != "" && string(content) != own {
					t.Errorf("this app's record = %q (%v), want its own back", content, readErr)
				}
				if leftovers, _ := filepath.Glob(record + ".before-import.*"); len(leftovers) != 0 {
					t.Errorf("a copy of the record was left: %v", leftovers)
				}
			})
		}
	}
}

// A record that is there but can't be read stops the import before it changes anything.
func TestImportRefusesARecordOfTheReleaseItCantRead(t *testing.T) {
	old := newOldInstall(t)
	opts := old.options(t)
	// A folder where the file should be can't be read as one.
	if err := os.Mkdir(filepath.Join(old.dataDir, ReleaseMarkerName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(opts.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	before := folderState(t, opts.DataDir)

	_, err := Import(ctx, opts)

	if err == nil || !strings.Contains(err.Error(), ReleaseMarkerName) {
		t.Fatalf("err = %v, want it to name the record", err)
	}
	if after := folderState(t, opts.DataDir); !reflect.DeepEqual(after, before) {
		t.Error("a refused import changed this app's folder")
	}
}
