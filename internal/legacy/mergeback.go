package legacy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// The merge-back is the import run the other way, once, at cut-over. The soak leaves recordings,
// clips and stars that exist only in this app's library, and the cut-over build opens 0.1.x's library
// in place, so without it a week of matches would drop out of the app and their files would sit
// outside every folder it plays, deletes or budgets.
//
// It adds to 0.1.x's library and never takes anything out of it: no row, no file, no folder. This
// app's folder is only read. 0.1.x's database and settings.json are kept beside the new ones first,
// and a failure puts both back as they were.

// mergeBackupSuffix names the copies kept of 0.1.x's database and settings. The name is fixed, so a
// second run finds the first one's backup and refuses rather than overwrite it. undoneSuffix names
// the merged library an undo moves aside.
const (
	mergeBackupSuffix = ".before-merge"
	undoneSuffix      = ".after-merge"
)

// ReleaseMarkerName is the file 0.1.x writes in its data folder, beside its adoption floors, once it
// has released from its library the recordings it adopted before the floors existed (c030050 in its
// repository). This app's crash recovery writes the same file when it runs that release itself.
const ReleaseMarkerName = "orphan-adoption-release.json"

var (
	// ErrAlreadyMerged means a merge-back's backup is already beside 0.1.x's database.
	ErrAlreadyMerged = errors.New("the merge-back already ran")

	// ErrReleasePending means 0.1.x hasn't yet run, on the library the merge would change, its
	// one-time release of the recordings it adopted before its adoption floors existed.
	ErrReleasePending = errors.New("0.1.x hasn't yet released the recordings it adopted before its adoption floors")

	// ErrUnfinishedWork means this app stopped in the middle of a recording or a clip, which only it
	// can finish.
	ErrUnfinishedWork = errors.New("this app has unfinished work in its library")

	// ErrUnknownSchema means one of the two databases isn't at the schema version this build knows.
	ErrUnknownSchema = errors.New("a database is at a schema version this merge doesn't know")

	// ErrUnreadableSettings means 0.1.x's settings.json has a key 0.1.x doesn't declare. A 0.1.x
	// from before its settings loader kept such keys refuses the whole file and runs on its backup
	// or its defaults, so the folders the merge adds there might never be read.
	ErrUnreadableSettings = errors.New("0.1.x may not read its settings.json")

	// ErrLeftAside means a merge that failed couldn't put 0.1.x's database back under its own name.
	// UndoMergeBack does that.
	ErrLeftAside = errors.New("0.1.x's database was left under its backup name")

	// ErrNothingToUndo means there is no merge-back backup beside 0.1.x's database.
	ErrNothingToUndo = errors.New("there is no merge-back to undo")
)

// legacySettingsKeys are the fields of 0.1.x's SettingsStore.Settings. A 0.1.x from before its
// settings loader kept unknown keys fails on any other, and then replaces the whole file with its
// backup or the defaults; a later one keeps them but reads none. So the merge writes none but these,
// and the file it writes is read the same way by every 0.1.x.
var legacySettingsKeys = map[string]bool{
	"resolution": true, "encoder": true, "fps": true, "quality": true, "format": true,
	"retentionCapGb": true, "storageLocations": true, "obsHost": true, "obsPort": true,
	"obsPassword": true, "videoDir": true, "previousVideoDirs": true, "previousArchiveDirs": true,
	"accountId": true, "opendotaApiKey": true, "gsiAuthToken": true, "audioSources": true,
	"autoClipOnRampage": true, "clipPaddingSeconds": true, "recordDemoMatches": true,
}

// The columns copied for a row, every one but the id, which 0.1.x's database hands out afresh.
// mergeInto checks the tables have exactly these, so a later migration can't be half copied.
var (
	matchCopyColumns = []string{"dota_match_id", "record_kind", "enrichment_state", "hero",
		"kills", "deaths", "assists", "gpm", "xpm", "net_worth", "last_hits",
		"result", "lobby_type", "game_mode", "rank_tier", "mmr_delta", "duration_s",
		"record_started_wall_ms", "played_at", "video_path", "thumb_path", "file_size_bytes",
		"starred", "created_at", "enrich_attempts", "enrich_next_after_ms"}
	markerCopyColumns = []string{"type", "video_offset_s", "game_clock", "label", "source"}
	pauseCopyColumns  = []string{"start_wall", "end_wall"}
	clipCopyColumns   = []string{"kind", "trigger_reason", "start_offset_s", "end_offset_s", "label",
		"video_path", "thumb_path", "file_size_bytes", "status", "error", "created_at", "starred",
		"generation_started_at"}
)

// MergeOptions says which library goes back into which. Neither app may be running.
type MergeOptions struct {
	// LegacyDataDir is 0.1.x's data folder. Its database and settings.json are changed.
	LegacyDataDir string
	// DataDir is this app's data folder. It is only read.
	DataDir string
	// DatabaseName is the database file's name, the same in both folders.
	DatabaseName string
	// DefaultVideoDir is this app's video folder when its settings don't name one.
	DefaultVideoDir string
	// DiskSpace reports a folder's free and total bytes, for 0.1.x's budget. Defaults to
	// procs.DiskSpace, which this app's sweeper measures its own drives with.
	DiskSpace func(path string) (free, total uint64, err error)
	Logger    *slog.Logger
}

// MergeResult is what a merge-back did.
type MergeResult struct {
	// Matches counts the recordings this app made that are now in 0.1.x's library, with their
	// markers, pauses and enrichment, under new ids.
	Matches int
	// Clips counts the clips this app cut that are now in 0.1.x's library, on those recordings or on
	// matches 0.1.x already had.
	Clips int
	// Stars and ClipStars count matches and clips 0.1.x already had that were starred in this app and
	// are now starred there too. A star taken off in this app is not carried: that would only expose
	// a recording to deletion.
	Stars, ClipStars int
	// AlreadyThere counts recordings and clips an earlier merge carried.
	AlreadyThere int
	// WithoutVideo counts rows with no recording that 0.1.x doesn't have: dry-run journals, and
	// recordings that failed or that retention deleted, with no clip to keep them for. They are left
	// out.
	WithoutVideo int
	// UnplacedClips are this app's clip files whose match 0.1.x no longer has. They are left out and
	// stay on disk.
	UnplacedClips []string
	// Bytes is the size of the recordings and clips added.
	Bytes int64
	// VideoDirs and ArchiveDirs are this app's folders, now among 0.1.x's previous video and archive
	// folders, so the files in them play, delete and count against its budget there.
	VideoDirs, ArchiveDirs []string
	// StoredBytes is what 0.1.x's sweeper will count against Budget once the merged library is in
	// place: every recording and clip in it, of either app, on a drive that answers.
	StoredBytes int64
	// Budget is what 0.1.x's sweeper holds the library to. Its first sweep, 30 seconds after it
	// starts, deletes the oldest unstarred recordings while StoredBytes is over it.
	Budget Budget
	// BackupPath and SettingsBackupPath are 0.1.x's database and settings from before, blank when
	// there was nothing to bring back and nothing was changed.
	BackupPath, SettingsBackupPath string
	// EarlierUndo is where the merged library an earlier undo kept under undoneSuffix now is, so an
	// undo of this merge can keep its own there.
	EarlierUndo []string
}

// changesSomething reports whether the merge has anything to write.
func (r MergeResult) changesSomething() bool {
	return r.Matches > 0 || r.Clips > 0 || r.Stars > 0 || r.ClipStars > 0
}

// MergeBack brings what this app recorded during the soak into 0.1.x's library. It works on copies
// of both databases, checks the result, and only then swaps 0.1.x's settings and database, keeping
// the old ones beside them.
func MergeBack(ctx context.Context, opts MergeOptions) (MergeResult, error) {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.DiskSpace == nil {
		opts.DiskSpace = procs.DiskSpace
	}
	if settings.NormalizePath(opts.LegacyDataDir) == settings.NormalizePath(opts.DataDir) {
		return MergeResult{}, errors.New("the 0.1.x folder and this app's folder are the same folder")
	}
	target := filepath.Join(opts.LegacyDataDir, opts.DatabaseName)
	source := filepath.Join(opts.DataDir, opts.DatabaseName)
	settingsPath := filepath.Join(opts.LegacyDataDir, settingsFileName)
	backup := target + mergeBackupSuffix
	settingsBackup := settingsPath + mergeBackupSuffix

	for _, path := range []string{backup, backup + "-wal", backup + "-shm", settingsBackup} {
		if _, err := os.Stat(path); err == nil {
			return MergeResult{}, fmt.Errorf("%w: %s is there from before it", ErrAlreadyMerged, path)
		}
	}
	if _, err := os.Stat(target); err != nil {
		return MergeResult{}, fmt.Errorf("%w: %s", ErrNoLegacyLibrary, target)
	}
	if _, err := os.Stat(source); err != nil {
		return MergeResult{}, fmt.Errorf("this app has no library to bring back: %s", source)
	}
	// 0.1.x's release takes out of its library, once, every unstarred recording it adopted before the
	// floors existed, unless the file's name or a copy proves it the app's own. Run on a merged
	// library, it would take with them the recordings this app adopted after a crash in the soak:
	// their folder is only a previous one to 0.1.x, which it never scans again, so they would leave
	// the library for good. Run first, it has done its work on the library the backup keeps, and an
	// undo brings that back as it is.
	marker := filepath.Join(opts.LegacyDataDir, ReleaseMarkerName)
	if info, err := os.Stat(marker); err != nil || info.IsDir() {
		return MergeResult{}, fmt.Errorf("%w: %s isn't there. Update 0.1.x to the release built with "+
			"raorbit/dota-recorder#111 (the adoption floors and the one-time release of the recordings adopted "+
			"before them), start it once, quit it from its tray icon when its window shows the library, and run "+
			"this again. If the file is still missing, 0.1.x's log says why", ErrReleasePending, marker)
	}
	if err := checkReleaseDone(marker); err != nil {
		return MergeResult{}, err
	}
	original, err := os.ReadFile(settingsPath)
	if err != nil {
		return MergeResult{}, fmt.Errorf("%w: %s has no %s", ErrNoLegacyLibrary, opts.LegacyDataDir, settingsFileName)
	}
	fields, old, err := parseLegacySettingsFile(original, opts.Logger)
	if err != nil {
		return MergeResult{}, err
	}
	own, err := readOwnSettings(opts.DataDir, opts.DefaultVideoDir, opts.Logger)
	if err != nil {
		return MergeResult{}, err
	}

	// This app's database is copied out of its folder, which stays exactly as it was. 0.1.x's is
	// copied beside itself, so the finished copy can be renamed into place.
	work, err := os.MkdirTemp("", "dotarec-merge-")
	if err != nil {
		return MergeResult{}, fmt.Errorf("make a folder for the copy of this app's database: %w", err)
	}
	defer os.RemoveAll(work)
	sourceCopy := filepath.Join(work, opts.DatabaseName)
	if err := copyStable(source, sourceCopy, "this app's database"); err != nil {
		return MergeResult{}, err
	}
	if err := checkIntegrity(ctx, sourceCopy); err != nil {
		return MergeResult{}, fmt.Errorf("this app's database: %w", err)
	}
	staged := target + ".merging"
	removeDatabase(staged)
	defer removeDatabase(staged)
	if err := copyStable(target, staged, "the 0.1.x database"); err != nil {
		return MergeResult{}, err
	}
	if err := checkIntegrity(ctx, staged); err != nil {
		return MergeResult{}, err
	}

	result, err := mergeInto(ctx, staged, sourceCopy, own)
	if err != nil {
		return MergeResult{}, err
	}
	result.Budget = legacyBudget(old, opts.DiskSpace)
	if !result.changesSomething() {
		return result, nil
	}
	updated, err := addOwnFolders(fields, old, own, &result)
	if err != nil {
		return MergeResult{}, err
	}

	// An earlier undo's merged library goes aside first, before anything else changes. An undo of
	// this merge then finds those names free, and whatever it finds there is its own.
	if result.EarlierUndo, err = setEarlierUndoAside(target+undoneSuffix, settingsPath+undoneSuffix, true, true); err != nil {
		return MergeResult{}, err
	}

	// The settings go first. 0.1.x's database without them would hold rows whose files lie outside
	// every folder it knows: it could neither play nor delete them, and its sweeper would count bytes
	// it can't free and delete other recordings to make up for them.
	if err := copyNew(settingsPath, settingsBackup); err != nil {
		return MergeResult{}, fmt.Errorf("keep a copy of 0.1.x's settings: %w", err)
	}
	if err := writeAtomically(settingsPath, updated); err != nil {
		os.Remove(settingsBackup)
		return MergeResult{}, fmt.Errorf("save 0.1.x's settings: %w", err)
	}
	if err := moveAside(target, backup); err != nil {
		return MergeResult{}, errors.Join(
			fmt.Errorf("set 0.1.x's database aside (is 0.1.x still running?): %w", err),
			putSettingsBack(settingsPath, settingsBackup, original))
	}
	if err := rename(staged, target); err != nil {
		failure := fmt.Errorf("put the merged database in place: %w", err)
		if restoreErr := restore(backup, target); restoreErr != nil {
			failure = errors.Join(failure, fmt.Errorf("%w: %w", ErrLeftAside, restoreErr))
		}
		return MergeResult{}, errors.Join(failure, putSettingsBack(settingsPath, settingsBackup, original))
	}

	result.BackupPath = backup
	result.SettingsBackupPath = settingsBackup
	opts.Logger.Info("legacy: merged this app's library into 0.1.x's", "matches", result.Matches,
		"clips", result.Clips, "stars", result.Stars, "backup", backup)
	return result, nil
}

// releaseMarker is the file 0.1.x writes once its release has run. It lists under retry the rows it
// held back only because a clip was still being cut from them, and writes the file again without
// the list once none waits.
type releaseMarker struct {
	Version      *int    `json:"version"`
	ReleasedAtMs *int64  `json:"releasedAtMs"`
	Rows         *int64  `json:"rows"`
	Retry        []int64 `json:"retry"`
}

// parseReleaseMarker reads a release marker, refusing one without the fields both apps write.
func parseReleaseMarker(content []byte) (releaseMarker, error) {
	var marker releaseMarker
	if err := json.Unmarshal(content, &marker); err != nil {
		return releaseMarker{}, err
	}
	if marker.Version == nil || *marker.Version != 1 || marker.ReleasedAtMs == nil || marker.Rows == nil {
		return releaseMarker{}, errors.New(`it doesn't have the "version":1, "releasedAtMs" and "rows" 0.1.x writes`)
	}
	return marker, nil
}

// checkReleaseDone refuses while 0.1.x's release marker lists rows it will decide again. 0.1.x does
// that by id on its next start, and the merge hands out fresh ids: a deleted top id is handed out
// again, so a merged row could take a listed id and be released, from a folder 0.1.x never scans,
// out of the library for good. A file that can't be read as the marker refuses too, since it can't
// say that nothing waits. It is only read.
func checkReleaseDone(path string) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%w: read %s: %w", ErrReleasePending, path, err)
	}
	marker, err := parseReleaseMarker(content)
	if err != nil {
		return fmt.Errorf("%w: %s can't be read as 0.1.x's record of that release (%v), so it can't say whether "+
			"0.1.x still has recordings to decide again, and 0.1.x never rewrites a file it can't read. Move it "+
			"out of the folder, start 0.1.x once, which runs the release again on its own library and writes the "+
			"file anew, quit it from its tray icon when its window shows the library, and run this again",
			ErrReleasePending, path, err)
	}
	if len(marker.Retry) > 0 {
		return fmt.Errorf("%w: %s lists %s 0.1.x held back from that release while a clip was being cut from "+
			"them, and 0.1.x decides them again at its next start, by an id the merge could hand to one of this "+
			"app's recordings. It decides them only as it starts, before it cuts the clips its last run left, so "+
			"it takes two starts: start 0.1.x, wait until its window shows the library and it has finished "+
			"cutting its clips, quit it from its tray icon, then start it once more and quit it again once its "+
			"window shows the library, and run this again. If its clips were already cut before it last quit, "+
			"the first of those starts clears the list. If the file still lists them after both, 0.1.x's log "+
			"says why", ErrReleasePending, path, plural(len(marker.Retry), "recording", "recordings"))
	}
	return nil
}

// mergeRow is what the merge needs to know about a matches row.
type mergeRow struct {
	id        int64
	kind      string
	createdAt int64
	started   sql.NullInt64
	videoPath string
	size      sql.NullInt64
	starred   bool
}

// mergeClip is what the merge needs to know about a clips row.
type mergeClip struct {
	id        int64
	parent    int64
	status    string
	createdAt int64
	videoPath string
	size      sql.NullInt64
	starred   bool
}

// mergeInto writes this app's part of its library into the staged copy of 0.1.x's, in one
// transaction, and checks the copy afterwards.
func mergeInto(ctx context.Context, staged, sourceCopy string, own *settings.Settings) (MergeResult, error) {
	db, err := sql.Open("sqlite", staged+"?_busy_timeout=5000&_foreign_keys=1")
	if err != nil {
		return MergeResult{}, fmt.Errorf("open the copy of 0.1.x's database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return MergeResult{}, fmt.Errorf("open the copy of 0.1.x's database: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS soak`, sourceCopy); err != nil {
		return MergeResult{}, fmt.Errorf("open the copy of this app's database: %w", err)
	}
	if err := checkMergeable(ctx, conn); err != nil {
		return MergeResult{}, err
	}
	orphansBefore, err := countOrphans(ctx, conn)
	if err != nil {
		return MergeResult{}, err
	}

	legacyRows, err := readMergeRows(ctx, conn, "main")
	if err != nil {
		return MergeResult{}, err
	}
	ownRows, err := readMergeRows(ctx, conn, "soak")
	if err != nil {
		return MergeResult{}, err
	}
	legacyClips, err := readMergeClips(ctx, conn, "main")
	if err != nil {
		return MergeResult{}, err
	}
	ownClips, err := readMergeClips(ctx, conn, "soak")
	if err != nil {
		return MergeResult{}, err
	}
	plan := planMerge(legacyRows, ownRows, legacyClips, ownClips, own)
	result := plan.result
	if !plan.changesSomething() {
		return result, nil
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return MergeResult{}, fmt.Errorf("begin the merge: %w", err)
	}
	defer tx.Rollback()
	newIDs := map[int64]int64{}
	for _, row := range plan.carry {
		id, err := copyMatch(ctx, tx, row.id)
		if err != nil {
			return MergeResult{}, err
		}
		newIDs[row.id] = id
		result.Matches++
		result.Bytes += row.size.Int64
	}
	for _, id := range plan.stars {
		if _, err := tx.ExecContext(ctx, `UPDATE main.matches SET starred = 1 WHERE id = ?`, id); err != nil {
			return MergeResult{}, fmt.Errorf("star match %d: %w", id, err)
		}
	}
	for _, id := range plan.clipStars {
		if _, err := tx.ExecContext(ctx, `UPDATE main.clips SET starred = 1 WHERE id = ?`, id); err != nil {
			return MergeResult{}, fmt.Errorf("star clip %d: %w", id, err)
		}
	}
	for _, clip := range plan.clips {
		parent, ok := plan.placed[clip.parent]
		if !ok {
			parent = newIDs[clip.parent]
		}
		columns := strings.Join(clipCopyColumns, ", ")
		inserted, err := tx.ExecContext(ctx, `INSERT INTO main.clips (parent_match_id, `+columns+`)
			SELECT ?, `+columns+` FROM soak.clips WHERE id = ?`, parent, clip.id)
		if err != nil {
			return MergeResult{}, fmt.Errorf("copy clip %d: %w", clip.id, err)
		}
		if count, err := inserted.RowsAffected(); err != nil || count != 1 {
			return MergeResult{}, fmt.Errorf("copy clip %d: %d rows copied (%v)", clip.id, count, err)
		}
		result.Clips++
		result.Bytes += clip.size.Int64
	}
	if err := tx.Commit(); err != nil {
		return MergeResult{}, fmt.Errorf("commit the merge: %w", err)
	}

	if _, err := conn.ExecContext(ctx, `DETACH DATABASE soak`); err != nil {
		return MergeResult{}, fmt.Errorf("close the copy of this app's database: %w", err)
	}
	if err := verifyMerged(ctx, conn, orphansBefore); err != nil {
		return MergeResult{}, err
	}
	if result.StoredBytes, err = storedBytes(ctx, conn); err != nil {
		return MergeResult{}, err
	}
	if err := closeFolded(ctx, conn, db, staged); err != nil {
		return MergeResult{}, fmt.Errorf("the merged database: %w", err)
	}
	return result, nil
}

// closeFolded folds a staged database's log into it, closes it, and makes sure no log is left
// beside it. A log with anything still in it would hold part of what was written, and a log doesn't
// follow its database when that is renamed into place.
func closeFolded(ctx context.Context, conn *sql.Conn, db *sql.DB, staged string) error {
	if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return fmt.Errorf("fold its log into it: %w", err)
	}
	if err := conn.Close(); err != nil {
		return fmt.Errorf("close it: %w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close it: %w", err)
	}
	if info, err := os.Stat(staged + "-wal"); err == nil && info.Size() > 0 {
		return errors.New("it still has an unfolded log")
	}
	removeSidecars(staged)
	return nil
}

// checkMergeable refuses two databases the merge can't safely combine: one at a schema it doesn't
// know, or this app's with work only it can finish.
func checkMergeable(ctx context.Context, conn *sql.Conn) error {
	for _, schema := range []string{"main", "soak"} {
		var version int
		if err := conn.QueryRowContext(ctx, `PRAGMA `+schema+`.user_version`).Scan(&version); err != nil {
			return fmt.Errorf("read a schema version: %w", err)
		}
		if version != store.LatestVersion {
			which, fix := "0.1.x's database", "Update 0.1.x to the release built with raorbit/dota-recorder#111 "+
				"and start it once, then quit it and run this again"
			if schema == "soak" {
				which, fix = "this app's database", "Start this app once, then quit it and run this again"
			}
			if version > store.LatestVersion {
				fix = "Run this from a newer build of this app"
			}
			return fmt.Errorf("%w: %s is at version %d and this build knows %d. %s",
				ErrUnknownSchema, which, version, store.LatestVersion, fix)
		}
		tables := map[string][]string{
			"matches": matchCopyColumns,
			"markers": append([]string{"match_id"}, markerCopyColumns...),
			"pauses":  append([]string{"match_id"}, pauseCopyColumns...),
			"clips":   append([]string{"parent_match_id"}, clipCopyColumns...),
		}
		for table, columns := range tables {
			if err := checkColumns(ctx, conn, schema, table, columns); err != nil {
				return err
			}
		}
	}
	var sessions, clips int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM soak.recording_session`).Scan(&sessions); err != nil {
		return fmt.Errorf("read this app's journal: %w", err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM soak.clips WHERE status IN ('pending', 'generating')`).Scan(&clips); err != nil {
		return fmt.Errorf("read this app's clips: %w", err)
	}
	// Once the installed build is gone, a build from the source tree finishes them: it keeps its
	// library in the same folder.
	if sessions > 0 {
		return fmt.Errorf("%w: it stopped in the middle of %s. Start it once (bin\\dotarec.exe if it is "+
			"uninstalled) so its crash recovery finishes them, quit it from the tray and run this again",
			ErrUnfinishedWork, plural(sessions, "recording", "recordings"))
	}
	if clips > 0 {
		return fmt.Errorf("%w: %s not cut yet. Start it (bin\\dotarec.exe if it is uninstalled) and let them "+
			"finish, or delete them, then quit it from the tray and run this again",
			ErrUnfinishedWork, plural(clips, "clip is", "clips are"))
	}
	return nil
}

// checkColumns makes sure a table has the id and exactly the columns the merge copies.
func checkColumns(ctx context.Context, conn *sql.Conn, schema, table string, want []string) error {
	rows, err := conn.QueryContext(ctx, `SELECT name FROM pragma_table_info(?, ?)`, table, schema)
	if err != nil {
		return fmt.Errorf("read the columns of %s.%s: %w", schema, table, err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name != "id" {
			got = append(got, name)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sort.Strings(got)
	sorted := slices.Clone(want)
	sort.Strings(sorted)
	if !slices.Equal(got, sorted) {
		return fmt.Errorf("%w: %s.%s has the columns %v", ErrUnknownSchema, schema, table, got)
	}
	return nil
}

func readMergeRows(ctx context.Context, conn *sql.Conn, schema string) ([]mergeRow, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, record_kind, created_at, record_started_wall_ms,
		video_path, file_size_bytes, starred FROM `+schema+`.matches ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("read the matches: %w", err)
	}
	defer rows.Close()
	var out []mergeRow
	for rows.Next() {
		var (
			row       mergeRow
			videoPath sql.NullString
			starred   int
		)
		if err := rows.Scan(&row.id, &row.kind, &row.createdAt, &row.started, &videoPath, &row.size, &starred); err != nil {
			return nil, fmt.Errorf("read a match: %w", err)
		}
		row.videoPath = videoPath.String
		row.starred = starred != 0
		out = append(out, row)
	}
	return out, rows.Err()
}

func readMergeClips(ctx context.Context, conn *sql.Conn, schema string) ([]mergeClip, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id, parent_match_id, status, created_at, video_path,
		file_size_bytes, starred FROM `+schema+`.clips ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("read the clips: %w", err)
	}
	defer rows.Close()
	var out []mergeClip
	for rows.Next() {
		var (
			clip      mergeClip
			videoPath sql.NullString
			starred   int
		)
		if err := rows.Scan(&clip.id, &clip.parent, &clip.status, &clip.createdAt, &videoPath, &clip.size, &starred); err != nil {
			return nil, fmt.Errorf("read a clip: %w", err)
		}
		clip.videoPath = videoPath.String
		clip.starred = starred != 0
		out = append(out, clip)
	}
	return out, rows.Err()
}

// mergePlan is what the merge will write.
type mergePlan struct {
	// carry are this app's recordings to copy under new ids.
	carry []mergeRow
	// placed maps a row of this app's to the 0.1.x row that already holds that recording.
	placed map[int64]int64
	// stars and clipStars are 0.1.x ids to star.
	stars, clipStars []int64
	// clips are this app's clips to copy, onto a placed or a carried match.
	clips  []mergeClip
	result MergeResult
}

func (p mergePlan) changesSomething() bool {
	return len(p.carry) > 0 || len(p.stars) > 0 || len(p.clipStars) > 0 || len(p.clips) > 0
}

// planMerge decides, row by row, what of this app's library 0.1.x is missing.
//
// A row 0.1.x already has keeps its id: the import copied the database file, ids and all. It is the
// same recording when 0.1.x's row with that id was created and started recording at the same moments,
// and its file is the one this app knew of. The two stamps never change once written. The path may:
// 0.1.x's archiver moves the file under a new name and its sweeper clears the path, and a star must
// still reach those rows, so the file is compared by name, archive prefix aside. An id 0.1.x has
// handed to a newer recording since fails the test, so a star or a clip can't land on the wrong match.
//
// Everything else is this app's own when its file is in one of this app's folders, or when it has no
// file left but has clips there. Those are copied under new ids, unless an earlier merge already
// carried them, which shows as a row or clip with the same file.
func planMerge(legacyRows, ownRows []mergeRow, legacyClips, ownClips []mergeClip, own *settings.Settings) mergePlan {
	plan := mergePlan{placed: map[int64]int64{}}
	legacyByID := map[int64]mergeRow{}
	legacyByPath := map[string]int64{}
	for _, row := range legacyRows {
		legacyByID[row.id] = row
		if row.videoPath != "" {
			legacyByPath[settings.NormalizePath(row.videoPath)] = row.id
		}
	}
	legacyClipByID := map[int64]mergeClip{}
	legacyClipParent := map[string]int64{}
	for _, clip := range legacyClips {
		legacyClipByID[clip.id] = clip
		if clip.videoPath != "" {
			legacyClipParent[settings.NormalizePath(clip.videoPath)] = clip.parent
		}
	}
	// This app's clips that it cut itself and that have their file. A failed clip has none, and a
	// clip of 0.1.x's that came with the import lives in 0.1.x's folders.
	cutHere := map[int64][]mergeClip{}
	for _, clip := range ownClips {
		if clip.status == "ready" && isOwnFile(own, clip.videoPath) {
			cutHere[clip.parent] = append(cutHere[clip.parent], clip)
		}
	}

	starring := map[int64]bool{}
	star := func(row mergeRow, legacyID int64) {
		if row.starred && !legacyByID[legacyID].starred && !starring[legacyID] {
			starring[legacyID] = true
			plan.stars = append(plan.stars, legacyID)
		}
	}
	for _, row := range ownRows {
		if legacy, ok := legacyByID[row.id]; ok && sameRecording(legacy, row) &&
			samePlace(legacy.videoPath, row.videoPath, fmt.Sprintf("%d-", row.id)) {
			plan.placed[row.id] = row.id
			star(row, row.id)
			continue
		}
		ownFile := isOwnFile(own, row.videoPath)
		if !ownFile && !(row.videoPath == "" && len(cutHere[row.id]) > 0) {
			if row.videoPath == "" {
				plan.result.WithoutVideo++
			}
			// Otherwise it is a recording that came with the import and that 0.1.x has since deleted.
			continue
		}
		if id, ok := mergedBefore(row, ownFile, cutHere[row.id], legacyByPath, legacyClipParent); ok {
			plan.placed[row.id] = id
			plan.result.AlreadyThere++
			star(row, id)
			continue
		}
		plan.carry = append(plan.carry, row)
	}

	carried := map[int64]bool{}
	for _, row := range plan.carry {
		carried[row.id] = true
	}
	for _, clip := range ownClips {
		if legacy, ok := legacyClipByID[clip.id]; ok && legacy.parent == clip.parent && legacy.createdAt == clip.createdAt &&
			samePlace(legacy.videoPath, clip.videoPath, fmt.Sprintf("clip-%d-", clip.id)) {
			// A clip that came with the import. 0.1.x's row is the one kept, whoever cut it.
			if clip.starred && !legacy.starred {
				plan.clipStars = append(plan.clipStars, clip.id)
			}
			continue
		}
		if clip.status != "ready" || !isOwnFile(own, clip.videoPath) {
			continue
		}
		if _, ok := legacyClipParent[settings.NormalizePath(clip.videoPath)]; ok {
			plan.result.AlreadyThere++
			continue
		}
		if _, ok := plan.placed[clip.parent]; !ok && !carried[clip.parent] {
			plan.result.UnplacedClips = append(plan.result.UnplacedClips, clip.videoPath)
			continue
		}
		plan.clips = append(plan.clips, clip)
	}
	plan.result.Stars = len(plan.stars)
	plan.result.ClipStars = len(plan.clipStars)
	return plan
}

// sameRecording reports whether two rows with the same id are one recording, by the two stamps no
// write ever changes.
func sameRecording(a, b mergeRow) bool {
	return a.kind == b.kind && a.createdAt == b.createdAt && a.started == b.started
}

// samePlace reports whether 0.1.x's path for a row can hold the file this app knew of under its own
// path for it: the same name, or that name behind the prefix 0.1.x's archiver gives a file it moves,
// once per move. A cleared path on either side can't tell, and passes.
func samePlace(legacyPath, ownPath, archivePrefix string) bool {
	if legacyPath == "" || ownPath == "" {
		return true
	}
	name, want := strings.ToLower(filepath.Base(legacyPath)), strings.ToLower(filepath.Base(ownPath))
	for {
		if name == want {
			return true
		}
		if !strings.HasPrefix(name, archivePrefix) {
			return false
		}
		name = name[len(archivePrefix):]
	}
}

// mergedBefore finds the 0.1.x row an earlier merge copied this one to, by its file or by a clip's.
func mergedBefore(row mergeRow, ownFile bool, clips []mergeClip, legacyByPath, legacyClipParent map[string]int64) (int64, bool) {
	if ownFile {
		id, ok := legacyByPath[settings.NormalizePath(row.videoPath)]
		return id, ok
	}
	for _, clip := range clips {
		if parent, ok := legacyClipParent[settings.NormalizePath(clip.videoPath)]; ok {
			return parent, true
		}
	}
	return 0, false
}

// copyMatch copies one of this app's matches, with its markers and pauses, and returns its new id.
func copyMatch(ctx context.Context, tx *sql.Tx, id int64) (int64, error) {
	columns := strings.Join(matchCopyColumns, ", ")
	inserted, err := tx.ExecContext(ctx, `INSERT INTO main.matches (`+columns+`)
		SELECT `+columns+` FROM soak.matches WHERE id = ?`, id)
	if err != nil {
		return 0, fmt.Errorf("copy match %d: %w", id, err)
	}
	if count, err := inserted.RowsAffected(); err != nil || count != 1 {
		return 0, fmt.Errorf("copy match %d: %d rows copied (%v)", id, count, err)
	}
	newID, err := inserted.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("copy match %d: %w", id, err)
	}
	markers := strings.Join(markerCopyColumns, ", ")
	if _, err := tx.ExecContext(ctx, `INSERT INTO main.markers (match_id, `+markers+`)
		SELECT ?, `+markers+` FROM soak.markers WHERE match_id = ? ORDER BY id`, newID, id); err != nil {
		return 0, fmt.Errorf("copy the markers of match %d: %w", id, err)
	}
	pauses := strings.Join(pauseCopyColumns, ", ")
	if _, err := tx.ExecContext(ctx, `INSERT INTO main.pauses (match_id, `+pauses+`)
		SELECT ?, `+pauses+` FROM soak.pauses WHERE match_id = ? ORDER BY id`, newID, id); err != nil {
		return 0, fmt.Errorf("copy the pauses of match %d: %w", id, err)
	}
	return newID, nil
}

// countOrphans counts the rows of 0.1.x's database that point at a match it doesn't have. It should
// be none, but the merge only has to add none.
func countOrphans(ctx context.Context, conn *sql.Conn) (int, error) {
	rows, err := conn.QueryContext(ctx, `PRAGMA main.foreign_key_check`)
	if err != nil {
		return 0, fmt.Errorf("check 0.1.x's database: %w", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	return count, rows.Err()
}

// verifyMerged has SQLite check the merged copy.
func verifyMerged(ctx context.Context, conn *sql.Conn, orphansBefore int) error {
	orphans, err := countOrphans(ctx, conn)
	if err != nil {
		return err
	}
	if orphans > orphansBefore {
		return errors.New("the merged database has a row whose match is missing")
	}
	var verdict string
	if err := conn.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&verdict); err != nil {
		return fmt.Errorf("check the merged database: %w", err)
	}
	if verdict != "ok" {
		return fmt.Errorf("the merged database failed its integrity check (%s)", verdict)
	}
	return nil
}

// parseLegacySettingsFile reads 0.1.x's settings.json both as its raw fields, which are written back
// untouched but for the two folder lists, and as settings. Those are read as 0.1.x reads them, so the
// folders and caps the merge works with are the ones 0.1.x uses, even beside a key in an archive drive
// that only differs from one of its own in case.
func parseLegacySettingsFile(content []byte, logger *slog.Logger) (map[string]json.RawMessage, *settings.Settings, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(content, &fields); err != nil {
		return nil, nil, fmt.Errorf("read the 0.1.x settings: %w", err)
	}
	for key := range fields {
		if !legacySettingsKeys[key] {
			return nil, nil, fmt.Errorf("%w: it has %q, which 0.1.x doesn't know. A 0.1.x from before it kept "+
				"such keys refuses the whole file and runs on its backup or its defaults, so the folders this "+
				"merge adds might never be read. Take the key out of the file by hand and run this again",
				ErrUnreadableSettings, key)
		}
	}
	old, err := settings.Decode(content, logger.With("file", "0.1.x settings.json"))
	if err != nil {
		return nil, nil, fmt.Errorf("read the 0.1.x settings: %w", err)
	}
	return fields, old, nil
}

// readOwnSettings reads this app's settings as a plain file. Loading them the way the app does could
// rewrite them, and this app's folder is only read. They are decoded as the app decodes them, so the
// folders the merge takes for this app's are the ones it recorded into.
func readOwnSettings(dir, defaultVideoDir string, logger *slog.Logger) (*settings.Settings, error) {
	path := filepath.Join(dir, settingsFileName)
	own := &settings.Settings{}
	content, err := os.ReadFile(path)
	if err == nil {
		own, err = settings.Decode(content, logger.With("file", "this app's settings.json"))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// The app falls back to its backup in the same case.
		content, bakErr := os.ReadFile(path + ".bak")
		if bakErr != nil {
			return nil, fmt.Errorf("read this app's settings: %w", err)
		}
		if own, bakErr = settings.Decode(content, logger.With("file", "this app's settings.json.bak")); bakErr != nil {
			return nil, fmt.Errorf("read this app's settings: %w", err)
		}
	}
	if strings.TrimSpace(own.VideoDir) == "" {
		own.VideoDir = defaultVideoDir
	}
	return own, nil
}

// addOwnFolders returns 0.1.x's settings with this app's folders added to its previous video and
// archive folders, which it reads, deletes from and budgets but never records or archives into, and
// never scans for files to adopt. A folder 0.1.x already covers is left out.
func addOwnFolders(fields map[string]json.RawMessage, old, own *settings.Settings, result *MergeResult) ([]byte, error) {
	known := old.Roots()
	add := func(dir string, into *[]string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || covered(dir, known) {
			return
		}
		*into = append(*into, dir)
		known = append(known, dir)
	}
	add(own.VideoDir, &result.VideoDirs)
	for _, dir := range own.PreviousVideoDirs {
		add(dir, &result.VideoDirs)
	}
	for _, location := range own.StorageLocations {
		add(location.Path, &result.ArchiveDirs)
	}
	for _, dir := range own.PreviousArchiveDirs {
		add(dir, &result.ArchiveDirs)
	}

	set := func(key string, existing, added []string) error {
		if len(added) == 0 {
			return nil
		}
		value, err := json.Marshal(append(slices.Clone(existing), added...))
		if err != nil {
			return err
		}
		fields[key] = value
		return nil
	}
	if err := set("previousVideoDirs", old.PreviousVideoDirs, result.VideoDirs); err != nil {
		return nil, err
	}
	if err := set("previousArchiveDirs", old.PreviousArchiveDirs, result.ArchiveDirs); err != nil {
		return nil, err
	}
	return json.MarshalIndent(fields, "", "  ")
}

// covered reports whether dir is one of roots or inside one.
func covered(dir string, roots []string) bool {
	for _, root := range roots {
		if strings.TrimSpace(root) != "" && settings.NormalizePath(root) == settings.NormalizePath(dir) {
			return true
		}
	}
	return settings.IsUnder(dir, roots)
}

// copyNew copies a file to a path that must not exist yet, so a backup is never overwritten.
func copyNew(source, destination string) error {
	content, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if err := writeDurably(out, content); err != nil {
		os.Remove(destination)
		return err
	}
	return nil
}

// writeAtomically replaces a file through a temporary one beside it, so a crash leaves either the old
// file or the new one whole.
func writeAtomically(path string, content []byte) error {
	tmp := path + ".merging"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := writeDurably(out, content); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// writeDurably writes content and has Windows put it on the disk before the file is closed. Renamed
// into place before its bytes are written, a file can come back empty after a power cut, while the
// merged database beside it, which SQLite flushes, comes back whole. 0.1.x would then fall back to
// settings from before the merge, without the folders the merged rows are in, and its sweeper would
// count bytes it can't free and delete other recordings to make up for them.
func writeDurably(out *os.File, content []byte) error {
	if _, err := out.Write(content); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// putSettingsBack undoes the settings half of a merge that couldn't finish.
func putSettingsBack(path, backup string, original []byte) error {
	if err := writeAtomically(path, original); err != nil {
		return fmt.Errorf("put 0.1.x's settings back (they are at %s): %w", backup, err)
	}
	os.Remove(backup)
	return nil
}

// UndoResult is what an undo of the merge-back did.
type UndoResult struct {
	// AfterPath and SettingsAfterPath are where the merged database and settings now are, kept
	// whole. Either is blank when there was nothing of the merge's to move aside.
	AfterPath, SettingsAfterPath string
	// RecordedSince counts matches 0.1.x recorded after the merge. They are only in the merged
	// database now, and their files stay where they are.
	RecordedSince int
	// SettingsOnly is set when the merge-back had stopped before it set 0.1.x's database aside, so
	// the database was as it found it and only the settings had anything to put back.
	SettingsOnly bool
	// RemovedIncompleteCopy is set when the copy of 0.1.x's settings that merge-back kept had been
	// cut short, and was removed: settings.json was then still the one it found.
	RemovedIncompleteCopy bool
	// EarlierUndo is where the files an earlier undo kept under undoneSuffix now are, so this one
	// could keep its own there.
	EarlierUndo []string
}

// UndoMergeBack puts 0.1.x's library back as the merge-back found it. Neither app may be running.
//
// Each database moves together with its log and shared-memory files. Renamed by hand, the backup
// would open beside the merged database's log, which SQLite would replay into it, corrupting it and
// the only copy from before the merge at once; or it would open without its own log and lose what
// only that held. The merged library is kept whole under undoneSuffix, never deleted.
func UndoMergeBack(ctx context.Context, opts MergeOptions) (UndoResult, error) {
	target := filepath.Join(opts.LegacyDataDir, opts.DatabaseName)
	backup := target + mergeBackupSuffix
	after := target + undoneSuffix
	settingsPath := filepath.Join(opts.LegacyDataDir, settingsFileName)
	settingsBackup := settingsPath + mergeBackupSuffix
	settingsAfter := settingsPath + undoneSuffix

	if _, err := os.Stat(backup); err != nil {
		if _, settingsErr := os.Stat(settingsBackup); settingsErr == nil {
			return undoSettings(settingsPath, settingsBackup, settingsAfter, after)
		}
		return UndoResult{}, fmt.Errorf("%w: %s isn't there", ErrNothingToUndo, backup)
	}
	_, statErr := os.Stat(target)
	merged := statErr == nil
	_, settingsErr := os.Stat(settingsPath)
	var result UndoResult
	if merged {
		// The merge sets an earlier undo's files aside before it changes anything, so these are only
		// there when something else left them. While the merged database is still under the real
		// name, this undo hasn't moved anything yet, and none of them is its own.
		earlier, err := setEarlierUndoAside(after, settingsAfter, true, settingsErr == nil)
		if err != nil {
			return UndoResult{}, err
		}
		result.EarlierUndo = earlier
	} else {
		// A merge stopped between its two renames leaves no database under the real name, and its
		// backup is the library to put back. So does this undo stopped between its own two, and then
		// the database under undoneSuffix is the merged one it set aside. Only a log left on its own
		// would be in the way. Settings there while settings.json is too would be replaced by the
		// merged ones, so they go aside like an earlier undo's.
		for _, suffix := range sidecarSuffixes[1:] {
			if _, err := os.Stat(target + suffix); err == nil {
				return UndoResult{}, fmt.Errorf("%s is there without its database. Move it somewhere else first", target+suffix)
			}
		}
		earlier, err := setEarlierUndoAside(after, settingsAfter, false, settingsErr == nil)
		if err != nil {
			return UndoResult{}, err
		}
		result.EarlierUndo = earlier
		if _, err := os.Stat(after); err == nil {
			result.AfterPath = after
		}
	}

	if !merged && result.AfterPath != "" {
		since, err := countRecordedSince(ctx, after, settingsBackup)
		if err != nil {
			return UndoResult{}, err
		}
		result.RecordedSince = since
	}
	if merged {
		since, err := countRecordedSince(ctx, target, settingsBackup)
		if err != nil {
			return UndoResult{}, err
		}
		result.RecordedSince = since
		if err := moveAside(target, after); err != nil {
			return UndoResult{}, fmt.Errorf("set the merged database aside (is 0.1.x still running?): %w", err)
		}
		result.AfterPath = after
	}
	if err := moveAside(backup, target); err != nil {
		failure := fmt.Errorf("put 0.1.x's database from before the merge back: %w", err)
		if merged {
			failure = errors.Join(failure, restore(after, target))
		}
		return UndoResult{}, failure
	}

	// The settings come second. The other way round, a merged database would meet settings without
	// the folders its new rows are in. Settings with folders that hold no rows do no harm.
	if _, err := os.Stat(settingsBackup); err != nil {
		return result, nil
	}
	if err := rename(settingsPath, settingsAfter); err != nil && !errors.Is(err, os.ErrNotExist) {
		return UndoResult{}, errors.Join(fmt.Errorf("set the merged settings aside: %w", err),
			redoSwap(target, backup, after, merged))
	}
	if err := rename(settingsBackup, settingsPath); err != nil {
		return UndoResult{}, errors.Join(fmt.Errorf("put 0.1.x's settings from before the merge back: %w", err),
			restoreFile(settingsAfter, settingsPath), redoSwap(target, backup, after, merged))
	}
	result.SettingsAfterPath = settingsAfter
	return result, nil
}

// undoSettings undoes a merge-back that stopped after it kept its copy of 0.1.x's settings and
// before it set 0.1.x's database aside: one that died in between, or that couldn't put the settings
// back after a rename failed. The database is the one the merge found, and settings.json may be the
// merged one. Left as it was, the copy made the merge refuse to run again, and with no database
// backup the undo found nothing to do.
func undoSettings(settingsPath, settingsBackup, settingsAfter, after string) (UndoResult, error) {
	result := UndoResult{SettingsOnly: true}
	content, err := os.ReadFile(settingsBackup)
	if err != nil {
		return UndoResult{}, fmt.Errorf("read the copy of 0.1.x's settings: %w", err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(content, &fields) != nil || fields == nil {
		// Cut short by a crash or a power cut while it was written. The merge changes settings.json
		// only once that copy is whole on the disk, so settings.json is still the one it found, and
		// this broken copy of it is all there is to clear.
		if err := os.Remove(settingsBackup); err != nil {
			return UndoResult{}, fmt.Errorf("remove the incomplete copy of 0.1.x's settings: %w", err)
		}
		result.RemovedIncompleteCopy = true
		return result, nil
	}
	// With settings.json gone, settings under undoneSuffix are the merged ones an undo stopped after
	// setting aside, and only the copy is left to put back. With it there, they are an earlier
	// undo's.
	if _, err := os.Stat(settingsPath); err == nil {
		earlier, err := setEarlierUndoAside(after, settingsAfter, false, true)
		if err != nil {
			return UndoResult{}, err
		}
		result.EarlierUndo = earlier
	}
	// The database under undoneSuffix is then the merged one an undo stopped after setting aside,
	// once it had put the one from before the merge back: the merge sets an earlier undo's aside
	// before it changes anything.
	if _, err := os.Stat(after); err == nil {
		result.AfterPath = after
		result.SettingsOnly = false
	}
	if err := rename(settingsPath, settingsAfter); err == nil {
		result.SettingsAfterPath = settingsAfter
	} else if !errors.Is(err, os.ErrNotExist) {
		return UndoResult{}, fmt.Errorf("set the merged settings aside: %w", err)
	} else if _, err := os.Stat(settingsAfter); err == nil {
		result.SettingsAfterPath = settingsAfter
	}
	if err := rename(settingsBackup, settingsPath); err != nil {
		return UndoResult{}, errors.Join(fmt.Errorf("put 0.1.x's settings from before the merge back: %w", err),
			restoreFile(settingsAfter, settingsPath))
	}
	return result, nil
}

// redoSwap reverses the database half of an undo that couldn't finish, so the library is whole as
// the merge left it and the undo can be run again.
func redoSwap(target, backup, after string, merged bool) error {
	if err := moveAside(target, backup); err != nil {
		return fmt.Errorf("move 0.1.x's database from before the merge back to %s: %w", backup, err)
	}
	if !merged {
		return nil
	}
	if err := moveAside(after, target); err != nil {
		return fmt.Errorf("move the merged database back from %s: %w", after, err)
	}
	return nil
}

// setEarlierUndoAside moves what an earlier undo kept under undoneSuffix, the merged database with
// its log and shared-memory files and the merged settings, to the same names followed by the date
// and time that database was last written (or, without one, those settings). The undo of the merge
// after it then has those names to itself, and nothing is replaced or deleted: an undo, a star and a
// merge again need no renaming by hand, however often they are repeated. withDatabase and
// withSettings say which of the two to move: a file there whose own is gone from the real name is
// the current undo's, half done, and stays.
//
// The database moves last, so a move cut short at any point still has it under undoneSuffix, with
// the same time on it, and the next run finishes the move under the same name. A name that is
// already taken by something else refuses the whole move first. A rename that fails puts back what
// this run moved.
func setEarlierUndoAside(after, settingsAfter string, withDatabase, withSettings bool) ([]string, error) {
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	anchor := ""
	if withDatabase {
		if exists(after) {
			anchor = after
		} else {
			for _, suffix := range sidecarSuffixes[1:] {
				if exists(after + suffix) {
					return nil, fmt.Errorf("%s is there without its database. Move it somewhere else first", after+suffix)
				}
			}
		}
	}
	if anchor == "" && withSettings && exists(settingsAfter) {
		anchor = settingsAfter
	}
	if anchor == "" {
		return nil, nil
	}
	info, err := os.Stat(anchor)
	if err != nil {
		return nil, fmt.Errorf("read the date of an earlier undo's %s: %w", filepath.Base(anchor), err)
	}
	stamp := "." + info.ModTime().Format("20060102-150405")

	type move struct{ from, to string }
	var moves []move
	var kept []string
	if withSettings {
		moves = append(moves, move{settingsAfter, settingsAfter + stamp})
	}
	if anchor == after {
		for _, suffix := range sidecarSuffixes[1:] {
			moves = append(moves, move{after + suffix, after + stamp + suffix})
		}
		moves = append(moves, move{after, after + stamp})
		kept = append(kept, after+stamp)
	}
	if withSettings {
		kept = append(kept, settingsAfter+stamp)
	}
	for _, m := range moves {
		if exists(m.from) && exists(m.to) {
			return nil, fmt.Errorf("%s is there from an earlier undo, and %s, where it would go, is taken. "+
				"Move one of them somewhere else first", m.from, m.to)
		}
	}
	var done []move
	for _, m := range moves {
		if !exists(m.from) {
			continue // there is none, or a run cut short moved it already
		}
		if err := rename(m.from, m.to); err != nil {
			failure := fmt.Errorf("move an earlier undo's %s aside to %s: %w", filepath.Base(m.from), m.to, err)
			for i := len(done) - 1; i >= 0; i-- {
				failure = errors.Join(failure, restoreFile(done[i].to, done[i].from))
			}
			return nil, failure
		}
		done = append(done, m)
	}
	var out []string
	for _, path := range kept {
		if exists(path) {
			out = append(out, path)
		}
	}
	return out, nil
}

// restoreFile moves a file back, ignoring one that was never moved.
func restoreFile(from, to string) error {
	if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s is still at %s: %w", filepath.Base(to), from, err)
	}
	return nil
}

// countRecordedSince counts the matches 0.1.x recorded after the merge, which an undo leaves out. A
// row is created when its match ends, and the copy of the settings was written at the moment of the
// merge, so it is any row created after that. The database is read from a copy, so what is moved
// aside is exactly what was there.
func countRecordedSince(ctx context.Context, target, settingsBackup string) (int, error) {
	info, err := os.Stat(settingsBackup)
	if err != nil {
		return 0, nil
	}
	work, err := os.MkdirTemp("", "dotarec-undo-")
	if err != nil {
		return 0, fmt.Errorf("make a folder for a copy of 0.1.x's database: %w", err)
	}
	defer os.RemoveAll(work)
	copied := filepath.Join(work, filepath.Base(target))
	if err := copyStable(target, copied, "the 0.1.x database"); err != nil {
		return 0, err
	}
	if err := checkIntegrity(ctx, copied); err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", copied)
	if err != nil {
		return 0, fmt.Errorf("open a copy of 0.1.x's database: %w", err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matches WHERE created_at > ?`,
		info.ModTime().UnixMilli()).Scan(&count); err != nil {
		return 0, fmt.Errorf("count 0.1.x's matches since the merge: %w", err)
	}
	return count, db.Close()
}
