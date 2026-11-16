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
	t.Run("an earlier undo's files, moved aside", func(t *testing.T) {
		m := newMergedSoak(t)
		earlier := m.library + undoneSuffix
		if err := os.WriteFile(earlier, []byte("an earlier undo"), 0o644); err != nil {
			t.Fatal(err)
		}
		stamp := stampOf(t, earlier)

		result, err := UndoMergeBack(ctx, m.mergeOptions())

		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(result.EarlierUndo, []string{earlier + stamp}) || result.AfterPath != earlier {
			t.Errorf("result = %+v", result)
		}
		if content, _ := os.ReadFile(earlier + stamp); string(content) != "an earlier undo" {
			t.Errorf("the earlier undo's file holds %q", content)
		}
		if got := heroes(m.legacyMatches(t)); !reflect.DeepEqual(got, m.heroesBefore) {
			t.Errorf("0.1.x's matches = %v, want %v", got, m.heroesBefore)
		}
	})
	t.Run("an earlier undo's files where theirs would go", func(t *testing.T) {
		m := newMergedSoak(t)
		earlier := m.library + undoneSuffix
		if err := os.WriteFile(earlier, []byte("an earlier undo"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(earlier+stampOf(t, earlier), []byte("an undo before that"), 0o644); err != nil {
			t.Fatal(err)
		}
		before := folderState(t, m.old.dataDir)

		_, err := UndoMergeBack(ctx, m.mergeOptions())

		if err == nil || !strings.Contains(err.Error(), "is taken") {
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

// stampOf is the name an earlier undo's file is moved aside under: its time, to the second.
func stampOf(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return "." + info.ModTime().Format("20060102-150405")
}

// fileSet reads the files at a database's name, its log's and its shared memory's, and a settings
// file's, by their names less the folder, so a set can be followed to its new names.
func fileSet(t *testing.T, database, settingsFile string) map[string]string {
	t.Helper()
	set := map[string]string{}
	for _, path := range []string{database, database + "-wal", database + "-shm", settingsFile} {
		if content, err := os.ReadFile(path); err == nil {
			set[filepath.Base(path)] = string(content)
		}
	}
	return set
}

// renamed is set with each name's undoneSuffix followed by stamp.
func renamed(set map[string]string, stamp string) map[string]string {
	out := map[string]string{}
	for name, content := range set {
		out[strings.Replace(name, undoneSuffix, undoneSuffix+stamp, 1)] = content
	}
	return out
}

// anEarlierUndo merges, undoes, and leaves the merged library that undo kept with a log of its own
// holding a row its file doesn't. It returns that library's names and what was in them.
func anEarlierUndo(t *testing.T) (m *mergedSoak, after, settingsAfter string, first map[string]string) {
	t.Helper()
	m = newMergedSoak(t)
	if _, err := UndoMergeBack(ctx, m.mergeOptions()); err != nil {
		t.Fatal(err)
	}
	after = m.library + undoneSuffix
	settingsAfter = filepath.Join(m.old.dataDir, settingsFileName) + undoneSuffix
	endedByForce(t, after, func(running *store.Store) {
		if _, err := running.InsertMatch(ctx, store.NewMatch{Hero: "npc_dota_hero_rubick", CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
	})
	return m, after, settingsAfter, fileSet(t, after, settingsAfter)
}

// The runbook's way to choose what 0.1.x's first sweep keeps is undo, star, merge again, and that
// merge may need undoing too. Each undo keeps its merged library and none is replaced: the merge
// moves the earlier one, log and all, to names of its own before it changes anything.
func TestUndoStarAndMergeAgainCanBeUndoneAgain(t *testing.T) {
	m, after, settingsAfter, first := anEarlierUndo(t)
	stamp := stampOf(t, after)
	// Starred in the Go window between the two.
	rawExec(t, filepath.Join(m.opts.DataDir, databaseName), `UPDATE matches SET starred = 1 WHERE hero = 'npc_dota_hero_zuus'`)

	merged, err := MergeBack(ctx, m.mergeOptions())

	if err != nil {
		t.Fatal(err)
	}
	if want := []string{after + stamp, settingsAfter + stamp}; !reflect.DeepEqual(merged.EarlierUndo, want) {
		t.Errorf("the earlier undo's files went to %v, want %v", merged.EarlierUndo, want)
	}
	if got := fileSet(t, after+stamp, settingsAfter+stamp); !reflect.DeepEqual(got, renamed(first, stamp)) {
		t.Errorf("the earlier undo's files did not move whole: %v", got)
	}
	if !m.legacyMatches(t)["npc_dota_hero_zuus"].Starred {
		t.Error("the star set between the two merges was not carried")
	}

	undone, err := UndoMergeBack(ctx, m.mergeOptions())

	if err != nil {
		t.Fatal(err)
	}
	if got := heroes(m.legacyMatches(t)); !reflect.DeepEqual(got, m.heroesBefore) {
		t.Errorf("0.1.x's matches = %v, want %v", got, m.heroesBefore)
	}
	if got := m.legacySettings(t); !bytes.Equal(got, m.settingsBefore) {
		t.Errorf("0.1.x's settings are not the ones from before the merges:\n%s", got)
	}
	if undone.AfterPath != after || undone.SettingsAfterPath != settingsAfter || len(undone.EarlierUndo) != 0 {
		t.Errorf("result = %+v", undone)
	}
	if verdict := integrity(t, after+stamp); verdict != "ok" {
		t.Fatalf("the earlier merged library failed its integrity check: %s", verdict)
	}
	kept, err := store.OpenMigrated(ctx, after+stamp, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	found := false
	for _, match := range must[[]store.Match](t)(kept.FindAllMatches(ctx)) {
		found = found || match.Hero == "npc_dota_hero_rubick"
	}
	if !found {
		t.Error("the row only in the earlier merged library's log is gone")
	}
}

// The move of an earlier undo's files can be cut short at any point. The database goes last and its
// time names the set, so the next run finishes the move under the same name, each file beside its
// own. A rename that fails puts back what that run moved.
func TestAnEarlierUndoSetAsideOnlyPartWayIsFinishedUnderTheSameName(t *testing.T) {
	cases := map[string]struct {
		movedBefore []string // what a run cut short moved: "settings", or a suffix of the database
		failing     string   // the source of a rename that fails on the first run
	}{
		"before anything moved":            {},
		"after the settings moved":         {movedBefore: []string{"settings"}},
		"after the log moved too":          {movedBefore: []string{"settings", "-wal"}},
		"when the log can't be moved":      {failing: databaseName + undoneSuffix + "-wal"},
		"when the database can't be moved": {failing: databaseName + undoneSuffix},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m, after, settingsAfter, first := anEarlierUndo(t)
			stamp := stampOf(t, after)
			for _, moved := range c.movedBefore {
				from := after + moved
				if moved == "settings" {
					from = settingsAfter
				}
				if err := os.Rename(from, strings.Replace(from, undoneSuffix, undoneSuffix+stamp, 1)); err != nil {
					t.Fatal(err)
				}
			}
			if c.failing != "" {
				before := folderState(t, m.old.dataDir)
				stopFailing := failRenameUntil(t, c.failing)
				if _, err := MergeBack(ctx, m.mergeOptions()); err == nil {
					t.Fatal("the merge went ahead although an earlier undo's file could not be moved")
				}
				if got := folderState(t, m.old.dataDir); !reflect.DeepEqual(got, before) {
					t.Fatal("the failed move left the 0.1.x folder changed")
				}
				stopFailing()
			}

			result, err := MergeBack(ctx, m.mergeOptions())

			if err != nil || result.Matches != 3 {
				t.Fatalf("result %+v, err %v", result, err)
			}
			if got := fileSet(t, after+stamp, settingsAfter+stamp); !reflect.DeepEqual(got, renamed(first, stamp)) {
				t.Errorf("the earlier undo's files are not together under one name: %v", got)
			}
			if leftovers := fileSet(t, after, settingsAfter); len(leftovers) != 0 {
				t.Errorf("left under the undo's names: %v", leftovers)
			}
			if _, err := UndoMergeBack(ctx, m.mergeOptions()); err != nil {
				t.Fatalf("the undo after it: %v", err)
			}
		})
	}
}

// An undo cut short between its renames is finished by running it again: what it finds under the
// undo's names while the real ones are empty is its own, not an earlier undo's.
func TestAnUndoCutShortIsFinishedByRunningItAgain(t *testing.T) {
	setDatabaseAside := func(t *testing.T, m *mergedSoak) {
		t.Helper()
		for _, suffix := range sidecarSuffixes {
			if err := os.Rename(m.library+suffix, m.library+undoneSuffix+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	t.Run("after it set the merged database aside", func(t *testing.T) {
		m := newMergedSoak(t)
		setDatabaseAside(t, m)

		result, err := UndoMergeBack(ctx, m.mergeOptions())

		if err != nil {
			t.Fatal(err)
		}
		if result.AfterPath != m.library+undoneSuffix || result.SettingsOnly || len(result.EarlierUndo) != 0 {
			t.Errorf("result = %+v", result)
		}
		if got := heroes(m.legacyMatches(t)); !reflect.DeepEqual(got, m.heroesBefore) {
			t.Errorf("0.1.x's matches = %v, want %v", got, m.heroesBefore)
		}
		if got := m.legacySettings(t); !bytes.Equal(got, m.settingsBefore) {
			t.Errorf("0.1.x's settings are not the ones from before the merge:\n%s", got)
		}
	})
	t.Run("after it set the merged settings aside", func(t *testing.T) {
		m := newMergedSoak(t)
		settingsPath := filepath.Join(m.old.dataDir, settingsFileName)
		setDatabaseAside(t, m)
		if err := restore(m.backup, m.library); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(settingsPath, settingsPath+undoneSuffix); err != nil {
			t.Fatal(err)
		}

		result, err := UndoMergeBack(ctx, m.mergeOptions())

		if err != nil {
			t.Fatal(err)
		}
		if result.SettingsOnly || result.AfterPath != m.library+undoneSuffix ||
			result.SettingsAfterPath != settingsPath+undoneSuffix || len(result.EarlierUndo) != 0 {
			t.Errorf("result = %+v", result)
		}
		if got := m.legacySettings(t); !bytes.Equal(got, m.settingsBefore) {
			t.Errorf("0.1.x's settings are not the ones from before the merge:\n%s", got)
		}
		if !bytes.Equal(must[[]byte](t)(os.ReadFile(settingsPath+undoneSuffix)), m.settingsAfterNow) {
			t.Error("the merged settings were not kept")
		}
		if got := heroes(m.legacyMatches(t)); !reflect.DeepEqual(got, m.heroesBefore) {
			t.Errorf("0.1.x's matches = %v, want %v", got, m.heroesBefore)
		}
	})
}

// failRenameUntil makes every rename of a path with the given suffix fail until the func it returns
// is called.
func failRenameUntil(t *testing.T, suffix string) func() {
	t.Helper()
	original := rename
	rename = func(oldPath, newPath string) error {
		if strings.HasSuffix(oldPath, suffix) {
			return errors.New("the file is in use")
		}
		return original(oldPath, newPath)
	}
	t.Cleanup(func() { rename = original })
	return func() { rename = original }
}
