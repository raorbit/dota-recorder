package legacy

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

// mergedSoak is a soak merged back into 0.1.x, with what 0.1.x's library and settings were before.
type mergedSoak struct {
	*soaked
	result           MergeResult
	heroesBefore     []string
	settingsBefore   []byte
	library, backup  string
	settingsAfterNow []byte
}

func newMergedSoak(t *testing.T) *mergedSoak {
	t.Helper()
	s := newSoaked(t)
	m := &mergedSoak{soaked: s, heroesBefore: heroes(s.legacyMatches(t)), settingsBefore: s.legacySettings(t)}
	result, err := MergeBack(ctx, s.mergeOptions())
	if err != nil {
		t.Fatal(err)
	}
	m.result = result
	m.library = filepath.Join(s.old.dataDir, databaseName)
	m.backup = result.BackupPath
	m.settingsAfterNow = s.legacySettings(t)
	return m
}

// integrity has SQLite check a database the way 0.1.x would first open it.
func integrity(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var verdict string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&verdict); err != nil {
		t.Fatal(err)
	}
	return verdict
}

// 0.1.x ran on the merged library and was ended by force, so the merged database has a log of its
// own. Renamed back by hand, the old database would open beside that log and have it replayed into
// it. The undo moves each database with its own files.
func TestUndoPutsThe01xLibraryBackAfter01xRanOnTheMergedOne(t *testing.T) {
	m := newMergedSoak(t)
	endedByForce(t, m.library, func(running *store.Store) {
		if _, err := running.InsertMatch(ctx, store.NewMatch{Hero: "npc_dota_hero_rubick",
			VideoPath: filepath.Join(m.old.videoDir, "after.mp4"), CreatedAt: time.Now().Add(time.Minute).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	})

	result, err := UndoMergeBack(ctx, m.mergeOptions())

	if err != nil {
		t.Fatal(err)
	}
	if verdict := integrity(t, m.library); verdict != "ok" {
		t.Fatalf("the restored library failed its integrity check: %s", verdict)
	}
	if got := heroes(m.legacyMatches(t)); !reflect.DeepEqual(got, m.heroesBefore) {
		t.Errorf("0.1.x's matches = %v, want the ones from before the merge, %v", got, m.heroesBefore)
	}
	if got := m.legacySettings(t); !bytes.Equal(got, m.settingsBefore) {
		t.Errorf("0.1.x's settings are not the ones from before the merge:\n%s", got)
	}
	if result.RecordedSince != 1 {
		t.Errorf("recorded since the merge = %d, want the one match 0.1.x recorded after it", result.RecordedSince)
	}
	for _, path := range []string{m.backup, m.backup + "-wal", m.result.SettingsBackupPath} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s is still there", path)
		}
	}
	// The merged library is kept whole, log and all.
	if _, err := os.Stat(result.AfterPath + "-wal"); err != nil {
		t.Fatalf("the merged database lost its log: %v", err)
	}
	if !bytes.Equal(must[[]byte](t)(os.ReadFile(result.SettingsAfterPath)), m.settingsAfterNow) {
		t.Error("the merged settings were not kept")
	}
	kept, err := store.OpenMigrated(ctx, result.AfterPath, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	keptHeroes := map[string]bool{}
	for _, match := range must[[]store.Match](t)(kept.FindAllMatches(ctx)) {
		keptHeroes[match.Hero] = true
	}
	if !keptHeroes["npc_dota_hero_rubick"] || !keptHeroes["npc_dota_hero_zuus"] {
		t.Errorf("the merged database kept %v, want the soak and what 0.1.x recorded after the merge", keptHeroes)
	}
}

// A backup made while 0.1.x had rows only in its log keeps that log beside it. Put back without it,
// those rows would be gone.
func TestUndoPutsABackupBackWithItsLog(t *testing.T) {
	s := newSoaked(t)
	endedByForce(t, filepath.Join(s.old.dataDir, databaseName), func(running *store.Store) {
		s.old.insertMatch(t, running, filepath.Join(s.old.videoDir, "five.mp4"), "npc_dota_hero_rubick")
	})
	if _, err := MergeBack(ctx, s.mergeOptions()); err != nil {
		t.Fatal(err)
	}

	if _, err := UndoMergeBack(ctx, s.mergeOptions()); err != nil {
		t.Fatal(err)
	}

	matches := s.legacyMatches(t)
	if _, ok := matches["npc_dota_hero_rubick"]; !ok {
		t.Error("the row that was only in the backup's log is missing")
	}
	if _, ok := matches["npc_dota_hero_zuus"]; ok {
		t.Error("the merged rows are still in the library")
	}
}

// A merge stopped between its two renames leaves the old library under its backup name and none under
// the real one. The undo puts it back.
func TestUndoFinishesAMergeThatStoppedBetweenItsRenames(t *testing.T) {
	m := newMergedSoak(t)
	elsewhere := filepath.Join(t.TempDir(), databaseName)
	if err := os.Rename(m.library, elsewhere); err != nil {
		t.Fatal(err)
	}

	result, err := UndoMergeBack(ctx, m.mergeOptions())

	if err != nil {
		t.Fatal(err)
	}
	if got := heroes(m.legacyMatches(t)); !reflect.DeepEqual(got, m.heroesBefore) {
		t.Errorf("0.1.x's matches = %v, want %v", got, m.heroesBefore)
	}
	if result.AfterPath != "" {
		t.Errorf("there was no merged database to keep, yet it says it kept one at %s", result.AfterPath)
	}
}

// A merge that died after it kept its copy of 0.1.x's settings and before it set the database aside,
// or that couldn't put the settings back after a failed rename, leaves the copy and no database
// backup. The merge refuses over the copy, so the undo has to clear it: it puts the settings back, or
// removes a copy a crash cut short, and the merge can run again.
func TestUndoClearsAMergeThatStoppedBeforeItSetTheDatabaseAside(t *testing.T) {
	cases := map[string]struct {
		settingsNow, copyKept func(original []byte) []byte
		removed               bool
	}{
		"after it saved the merged settings": {
			settingsNow: func(original []byte) []byte {
				return bytes.Replace(original, []byte(`"previousArchiveDirs": []`), []byte(`"previousArchiveDirs": ["X:\\GoArchive"]`), 1)
			},
			copyKept: func(original []byte) []byte { return original },
		},
		"before it changed the settings": {
			settingsNow: func(original []byte) []byte { return original },
			copyKept:    func(original []byte) []byte { return original },
		},
		"while it copied them": {
			settingsNow: func(original []byte) []byte { return original },
			copyKept:    func(original []byte) []byte { return original[:len(original)/2] },
			removed:     true,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSoaked(t)
			heroesBefore := heroes(s.legacyMatches(t))
			original := s.legacySettings(t)
			settingsPath := filepath.Join(s.old.dataDir, settingsFileName)
			settingsNow := c.settingsNow(original)
			if name == "after it saved the merged settings" && bytes.Equal(settingsNow, original) {
				t.Fatal("the fixture's merged settings are the original ones")
			}
			if err := os.WriteFile(settingsPath+mergeBackupSuffix, c.copyKept(original), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settingsPath, settingsNow, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := MergeBack(ctx, s.mergeOptions()); !errors.Is(err, ErrAlreadyMerged) {
				t.Fatalf("merge err = %v, want ErrAlreadyMerged over the copy", err)
			}

			result, err := UndoMergeBack(ctx, s.mergeOptions())

			if err != nil {
				t.Fatal(err)
			}
			if !result.SettingsOnly || result.RemovedIncompleteCopy != c.removed || result.AfterPath != "" {
				t.Errorf("result = %+v", result)
			}
			if got := s.legacySettings(t); !bytes.Equal(got, original) {
				t.Errorf("0.1.x's settings are not the ones from before the merge:\n%s", got)
			}
			if c.removed {
				if result.SettingsAfterPath != "" {
					t.Errorf("kept %s, though the merge had written no settings", result.SettingsAfterPath)
				}
			} else if !bytes.Equal(must[[]byte](t)(os.ReadFile(result.SettingsAfterPath)), settingsNow) {
				t.Error("the settings the merge had written were not kept")
			}
			if got := heroes(s.legacyMatches(t)); !reflect.DeepEqual(got, heroesBefore) {
				t.Errorf("0.1.x's matches = %v, want %v", got, heroesBefore)
			}
			if _, err := os.Stat(settingsPath + mergeBackupSuffix); err == nil {
				t.Error("the copy of the settings is still there")
			}
			os.Remove(settingsPath + undoneSuffix)
			if merged, err := MergeBack(ctx, s.mergeOptions()); err != nil || merged.Matches != 3 {
				t.Fatalf("the merge run again: result %+v, err %v", merged, err)
			}
		})
	}
}

func TestUndoRefusesWhenThereIsNothingToUndoOrAnEarlierUndoIsInTheWay(t *testing.T) {
	t.Run("no merge", func(t *testing.T) {
		s := newSoaked(t)
		if _, err := UndoMergeBack(ctx, s.mergeOptions()); !errors.Is(err, ErrNothingToUndo) {
			t.Fatalf("err = %v, want ErrNothingToUndo", err)
		}
	})
	t.Run("an earlier undo's files", func(t *testing.T) {
		m := newMergedSoak(t)
		if err := os.WriteFile(m.library+undoneSuffix, []byte("an earlier undo"), 0o644); err != nil {
			t.Fatal(err)
		}
		before := folderState(t, m.old.dataDir)

		_, err := UndoMergeBack(ctx, m.mergeOptions())

		if err == nil || !strings.Contains(err.Error(), "earlier undo") {
			t.Fatalf("err = %v", err)
		}
		if after := folderState(t, m.old.dataDir); !reflect.DeepEqual(after, before) {
			t.Fatal("a refused undo changed the 0.1.x folder")
		}
	})
}

// An undo that can't finish leaves the library as the merge left it, so it can be run again.
func TestAnUndoThatFailsPartWayLeavesTheMergedLibrary(t *testing.T) {
	cases := map[string]string{
		"the old database can't be put back": databaseName + mergeBackupSuffix,
		"the old settings can't be put back": settingsFileName + mergeBackupSuffix,
	}
	for name, failingSuffix := range cases {
		t.Run(name, func(t *testing.T) {
			m := newMergedSoak(t)
			merged := heroes(m.legacyMatches(t))
			failRename(t, failingSuffix)

			_, err := UndoMergeBack(ctx, m.mergeOptions())

			if err == nil {
				t.Fatal("the undo succeeded although a rename failed")
			}
			if got := heroes(m.legacyMatches(t)); !reflect.DeepEqual(got, merged) {
				t.Errorf("0.1.x's matches = %v, want the merged ones, %v", got, merged)
			}
			if got := m.legacySettings(t); !bytes.Equal(got, m.settingsAfterNow) {
				t.Errorf("0.1.x's settings are not the merged ones:\n%s", got)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(m.old.dataDir, "*"+undoneSuffix+"*")); len(leftovers) != 0 {
				t.Errorf("files of the failed undo were left: %v", leftovers)
			}
			for _, path := range []string{m.backup, m.result.SettingsBackupPath} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("the backup the next undo needs is gone: %v", err)
				}
			}
		})
	}
}

// A file restore couldn't move back is named, so a database is never left apart from its log silently.
func TestRestoreNamesWhatItCouldNotMoveBack(t *testing.T) {
	dir := t.TempDir()
	target, backup := filepath.Join(dir, databaseName), filepath.Join(dir, databaseName+".aside")
	for _, path := range []string{backup, backup + "-wal"} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A folder in the log's way can't be replaced by a file.
	if err := os.Mkdir(target+"-wal", 0o755); err != nil {
		t.Fatal(err)
	}

	err := restore(backup, target)

	if err == nil || !strings.Contains(err.Error(), databaseName+"-wal is still at "+backup+"-wal") {
		t.Fatalf("err = %v, want it to name the log left behind", err)
	}
}

// moveAside replaces nothing: on Windows a rename would overwrite a backup already at the new name.
func TestMoveAsideRefusesToReplaceWhatIsAtTheNewName(t *testing.T) {
	dir := t.TempDir()
	target, backup := filepath.Join(dir, databaseName), filepath.Join(dir, databaseName+".aside")
	for path, content := range map[string]string{target: "current", backup + "-wal": "an older backup's log"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := moveAside(target, backup); err == nil {
		t.Fatal("moveAside renamed onto an existing backup's log")
	}
	if content, _ := os.ReadFile(target); string(content) != "current" {
		t.Error("the database was moved anyway")
	}
}
