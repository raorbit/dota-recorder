// Package legacy brings a 0.1.x install's library into this app, for running the two side by side
// before cut-over. It copies: the two apps never open the same database, and the import writes,
// renames or deletes nothing in the 0.1.x folder, not even through SQLite.
//
// The recordings stay where they are and stay 0.1.x's. Their folders are added to this app's settings
// as read-only, so it can play them and never deletes, moves or budgets them.
//
// MergeBack, in mergeback.go, is the one way back, run once at cut-over with both apps closed.
package legacy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the database/sql driver, for the integrity check on the copy

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	settingsFileName = "settings.json"

	// copyAttempts bounds the tries at a copy during which the source didn't change.
	copyAttempts = 5
	copyRetryGap = 300 * time.Millisecond
)

var (
	// ErrLibraryNotEmpty means this app's library already has recordings and Replace wasn't set.
	ErrLibraryNotEmpty = errors.New("this app's library already has recordings")

	// ErrNoLegacyLibrary means the 0.1.x folder has no database or no settings to import.
	ErrNoLegacyLibrary = errors.New("no 0.1.x library found")

	// ErrSharedFolder means this app records or archives into a folder 0.1.x also uses, so that folder
	// can't be made read-only.
	ErrSharedFolder = errors.New("this app and 0.1.x use the same folder")

	// ErrSourceBusy means a database kept changing while it was being copied: the app it belongs to
	// was writing it.
	ErrSourceBusy = errors.New("a database kept changing while it was being copied")

	// ErrOwnRecordings means Replace would set aside a library holding recordings this app made, and
	// DiscardOwnRecordings wasn't set.
	ErrOwnRecordings = errors.New("this app's library has recordings it made itself")
)

// Options says what to import and where.
type Options struct {
	// LegacyDataDir is 0.1.x's data folder, %APPDATA%\dota-recorder. It is only read.
	LegacyDataDir string
	// DataDir is this app's data folder. The app must not be running: its database is replaced.
	DataDir string
	// DatabaseName is the database file's name, the same in both folders.
	DatabaseName string
	// DefaultVideoDir is this app's video folder when its settings don't name one yet.
	DefaultVideoDir string
	// Replace allows the import over a library that already has recordings. The old database is
	// kept beside the new one under a timestamped name.
	Replace bool
	// DiscardOwnRecordings lets Replace go ahead over recordings this app made itself, in its own
	// folders. Their files stay, but the recordings, with their stars, markers, enrichment and clips,
	// are then only in the old database.
	DiscardOwnRecordings bool
	// Now defaults to time.Now.
	Now    func() time.Time
	Logger *slog.Logger
}

// Result is what an import did.
type Result struct {
	Matches int
	Clips   int
	// ReadOnlyDirs are the 0.1.x folders this app may now play from and must never write to.
	ReadOnlyDirs []string
	// BackupPath is where the previous database went, blank if there was none.
	BackupPath string
	// DroppedSessions counts recordings 0.1.x was in the middle of. They are 0.1.x's to finish, and
	// left in the journal this app's crash recovery would have tried to finish them itself.
	DroppedSessions int
	// KeptStars counts matches and clips from 0.1.x that were starred in this app, and are starred in
	// the new copy too.
	KeptStars int
	// Release says what the import did with 0.1.x's record of its one-time release, ReleaseMarkerName.
	Release ReleaseImport
	// PreviousReleaseMarker is where this app's own record went, blank if it had none or it was left
	// as it was.
	PreviousReleaseMarker string
	// DroppedRetry counts the rows a kept record of this app's listed to decide again. They were rows
	// of the library the import replaced, so the kept record no longer lists them.
	DroppedRetry int
	// UnreadableOwnRelease is set when this app's record was kept but can't be read as one. It is left
	// as it is, and still counts as there.
	UnreadableOwnRelease bool
}

// ReleaseImport is what an import did with the record of the one-time release of the recordings
// adopted before the adoption floors.
type ReleaseImport int

const (
	// ReleaseCopied means 0.1.x had run its release on the library imported, and its record is now
	// this app's too, so this app doesn't run it on that library again.
	ReleaseCopied ReleaseImport = iota
	// ReleaseLeftToThisApp means neither app has run it: this app's first start runs it on the
	// imported library.
	ReleaseLeftToThisApp
	// ReleaseOwnKept means only this app had a record, of a release it ran on the library it had
	// before. It stays, so this app doesn't run the release on the imported library, but without the
	// rows it listed to decide again (DroppedRetry).
	ReleaseOwnKept
)

// Import copies the 0.1.x library into this app. It checks everything it can before it changes
// anything, and the only folder it changes is DataDir.
func Import(ctx context.Context, opts Options) (Result, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if settings.NormalizePath(opts.LegacyDataDir) == settings.NormalizePath(opts.DataDir) {
		return Result{}, errors.New("the 0.1.x folder and this app's folder are the same folder")
	}
	source := filepath.Join(opts.LegacyDataDir, opts.DatabaseName)
	target := filepath.Join(opts.DataDir, opts.DatabaseName)

	old, err := readLegacySettings(opts.LegacyDataDir, opts.Logger)
	if err != nil {
		return Result{}, err
	}
	if _, err := os.Stat(source); err != nil {
		return Result{}, fmt.Errorf("%w: %s", ErrNoLegacyLibrary, source)
	}
	release, err := readReleaseRecords(opts.LegacyDataDir, opts.DataDir)
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(opts.DataDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("create this app's data folder: %w", err)
	}
	config, err := settings.Load(opts.DataDir, opts.DefaultVideoDir, opts.Logger)
	if err != nil {
		return Result{}, fmt.Errorf("load this app's settings: %w", err)
	}
	readOnly, err := readOnlyDirs(old, config.Get())
	if err != nil {
		return Result{}, err
	}
	if !opts.Replace {
		if err := requireEmptyLibrary(ctx, target, opts.Logger); err != nil {
			return Result{}, err
		}
	} else if !opts.DiscardOwnRecordings {
		if err := refuseOwnRecordings(ctx, target, config.Get(), opts.Logger); err != nil {
			return Result{}, err
		}
	}

	staged := target + ".importing"
	removeDatabase(staged)
	defer removeDatabase(staged)
	if err := copyStable(source, staged, "the 0.1.x database"); err != nil {
		return Result{}, err
	}
	result, err := prepare(ctx, staged, opts.Logger)
	if err != nil {
		return Result{}, err
	}
	if result.KeptStars, err = keepStars(ctx, staged, target, config.Get()); err != nil {
		return Result{}, err
	}

	// The settings first: the database without them would be a library of 0.1.x files this app
	// thinks it may count against its budget and delete. They don't only make folders read-only,
	// though. They also bring 0.1.x's retention cap and audio sources, so when the database can't be
	// put in place they go back to what they were, or the next start would sweep this app's own
	// recordings down to 0.1.x's cap, or record a microphone, after an import reported as failed.
	before := config.Get()
	if err := config.Update(func(s *settings.Settings) { mergeSettings(s, old, readOnly) }); err != nil {
		return Result{}, fmt.Errorf("save the imported settings: %w", err)
	}
	// The record of the release goes in before the database, as the settings do: the database without
	// it would have this app's first start release again what 0.1.x's release already decided.
	previousMarker, err := release.put(opts.Now())
	if err != nil {
		return Result{}, errors.Join(err, restoreSettings(config, before))
	}
	backup, err := setAside(target, opts.Now())
	if err != nil {
		return Result{}, errors.Join(err, release.takeBack(previousMarker), restoreSettings(config, before))
	}
	if err := rename(staged, target); err != nil {
		// Put the old database back rather than leave the app with none.
		var restoreErr error
		if backup != "" {
			restoreErr = restore(backup, target)
		}
		return Result{}, errors.Join(fmt.Errorf("put the imported database in place: %w", err), restoreErr,
			release.takeBack(previousMarker), restoreSettings(config, before))
	}

	result.ReadOnlyDirs = readOnly
	result.BackupPath = backup
	result.Release = release.outcome()
	result.PreviousReleaseMarker = previousMarker
	result.DroppedRetry = release.droppedRetry
	result.UnreadableOwnRelease = release.ownUnreadable
	opts.Logger.Info("legacy: imported the 0.1.x library", "matches", result.Matches, "clips", result.Clips,
		"read_only_folders", len(readOnly), "previous_database", backup)
	return result, nil
}

// readLegacySettings parses 0.1.x's settings.json. It is read as a plain file: loading it the way
// the app loads its own would repair and rewrite it. It is decoded the way the app decodes its own,
// keys matched exactly as 0.1.x matches them, so a key that only differs from a setting in case
// can't bring this app a value 0.1.x never used.
func readLegacySettings(dir string, logger *slog.Logger) (*settings.Settings, error) {
	content, err := os.ReadFile(filepath.Join(dir, settingsFileName))
	if err != nil {
		return nil, fmt.Errorf("%w: %s has no %s", ErrNoLegacyLibrary, dir, settingsFileName)
	}
	old, err := settings.Decode(content, logger.With("file", "0.1.x settings.json"))
	if err != nil {
		return nil, fmt.Errorf("read the 0.1.x settings: %w", err)
	}
	return old, nil
}

// readOnlyDirs lists every folder 0.1.x keeps or kept recordings in. It refuses when this app records
// or archives into one of them: a folder can't be both managed by this app and off limits to it.
func readOnlyDirs(old, current *settings.Settings) ([]string, error) {
	var dirs []string
	seen := map[string]struct{}{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		key := settings.NormalizePath(dir)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		dirs = append(dirs, dir)
	}
	add(old.VideoDir)
	for _, location := range old.StorageLocations {
		add(location.Path)
	}
	for _, dir := range old.PreviousVideoDirs {
		add(dir)
	}
	for _, dir := range old.PreviousArchiveDirs {
		add(dir)
	}
	// Folders already read-only from an earlier import stay so.
	for _, dir := range current.ReadOnlyDirs {
		add(dir)
	}

	probe := &settings.Settings{ReadOnlyDirs: dirs}
	own := []string{current.VideoDir}
	for _, location := range current.StorageLocations {
		own = append(own, location.Path)
	}
	for _, dir := range own {
		if probe.OverlapsReadOnly(dir) {
			return nil, fmt.Errorf("%w: %s. Point this app's recordings somewhere else first", ErrSharedFolder, dir)
		}
	}
	return dirs, nil
}

// mergeSettings copies what the user chose in 0.1.x. It leaves out what belongs to each app alone:
// the OBS connection and the GSI token, which each app manages for its own OBS and its own cfg, and
// every folder, because this app keeps recording into its own.
func mergeSettings(s, old *settings.Settings, readOnly []string) {
	s.Resolution = old.Resolution
	s.Encoder = old.Encoder
	if old.FPS > 0 {
		s.FPS = old.FPS
	}
	if strings.TrimSpace(old.Quality) != "" {
		s.Quality = old.Quality
	}
	if strings.TrimSpace(old.Format) != "" {
		s.Format = old.Format
	}
	if old.RetentionCapGB > 0 {
		s.RetentionCapGB = old.RetentionCapGB
	}
	if old.AccountID != nil {
		account := *old.AccountID
		s.AccountID = &account
	}
	s.OpenDotaAPIKey = old.OpenDotaAPIKey
	if old.AudioSources != nil {
		s.AudioSources = append([]settings.AudioSource(nil), old.AudioSources...)
	}
	s.AutoClipOnRampage = old.AutoClipOnRampage
	if old.ClipPaddingSeconds > 0 {
		s.ClipPaddingSeconds = old.ClipPaddingSeconds
	}
	s.RecordDemoMatches = old.RecordDemoMatches
	s.ReadOnlyDirs = readOnly
}

// restoreSettings undoes mergeSettings after an import that didn't finish. The read-only folders
// stay as the merge left them: a folder being read-only can only ever stop this app deleting or
// moving something, and the list already held every folder that was read-only before.
func restoreSettings(config *settings.Store, before *settings.Settings) error {
	err := config.Update(func(s *settings.Settings) {
		readOnly := s.ReadOnlyDirs
		*s = *before
		s.ReadOnlyDirs = readOnly
	})
	if err != nil {
		return fmt.Errorf("put this app's settings back as they were before the import: %w", err)
	}
	return nil
}

// releaseRecords are the two apps' records of the one-time release of the recordings adopted before
// the adoption floors, as the import found them.
//
// When 0.1.x has one, the library imported has been through that release, and its record comes with
// it. Without it, this app's first start, finding no record there and, on a new install, no floors,
// would run the release again with no cutoff and take out of its copy every unstarred recording
// 0.1.x adopted: the files stay, but the window would list fewer of 0.1.x's recordings than 0.1.x
// does, which reads as matches lost. The record belongs with the library, ids and all (a "retry"
// list names 0.1.x's rows, which the copy keeps), so it also replaces one this app wrote for the
// library the import sets aside, which is kept beside it. The floors are left alone: they are about
// this app's folders, not the library.
//
// When only this app has one, it is kept, but any "retry" list in it named rows of the library the
// import replaces. The imported library's rows reuse those ids, and this app's next start would
// decide a listed one again and could release one of 0.1.x's recordings from the copy. So the list
// is dropped and the record written again without it, the original kept beside it. A record that
// can't be read is left as it is: it still counts as there, and nothing in it can be decided again.
type releaseRecords struct {
	path                  string // this app's
	legacy, own           []byte
	legacyThere, ownThere bool
	// want is what this app's record should hold after the import, when wantThere.
	want          []byte
	wantThere     bool
	droppedRetry  int
	ownUnreadable bool
}

// readReleaseRecords reads both records before the import changes anything. 0.1.x's is opened for
// reading only.
func readReleaseRecords(legacyDir, dataDir string) (releaseRecords, error) {
	r := releaseRecords{path: filepath.Join(dataDir, ReleaseMarkerName)}
	var err error
	if r.legacy, r.legacyThere, err = readIfThere(filepath.Join(legacyDir, ReleaseMarkerName)); err != nil {
		return releaseRecords{}, fmt.Errorf("read 0.1.x's %s: %w", ReleaseMarkerName, err)
	}
	if r.own, r.ownThere, err = readIfThere(r.path); err != nil {
		return releaseRecords{}, fmt.Errorf("read this app's %s: %w", ReleaseMarkerName, err)
	}
	switch {
	case r.legacyThere:
		r.want, r.wantThere = r.legacy, true
	case r.ownThere:
		marker, err := parseReleaseMarker(r.own)
		if err != nil {
			r.ownUnreadable = true
			break
		}
		if len(marker.Retry) == 0 {
			break
		}
		content, err := json.MarshalIndent(struct {
			Version      int   `json:"version"`
			ReleasedAtMs int64 `json:"releasedAtMs"`
			Rows         int64 `json:"rows"`
		}{*marker.Version, *marker.ReleasedAtMs, *marker.Rows}, "", "  ")
		if err != nil {
			return releaseRecords{}, err
		}
		r.want, r.wantThere, r.droppedRetry = content, true, len(marker.Retry)
	}
	return r, nil
}

func readIfThere(path string) ([]byte, bool, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return content, err == nil, err
}

// changes reports whether put writes anything.
func (r releaseRecords) changes() bool {
	return r.wantThere && !(r.ownThere && bytes.Equal(r.own, r.want))
}

// put writes 0.1.x's record as this app's, or this app's own without its "retry" list, keeping a
// different one this app had beside it under the name the database backup gets, and returns where
// that went.
func (r releaseRecords) put(now time.Time) (string, error) {
	if !r.changes() {
		return "", nil
	}
	previous := ""
	if r.ownThere {
		previous = r.path + ".before-import." + now.Format("20060102-150405")
		if err := copyNew(r.path, previous); err != nil {
			return "", fmt.Errorf("keep a copy of this app's %s: %w", ReleaseMarkerName, err)
		}
	}
	if err := writeAtomically(r.path, r.want); err != nil {
		if previous != "" {
			os.Remove(previous)
		}
		return "", fmt.Errorf("write this app's %s: %w", ReleaseMarkerName, err)
	}
	return previous, nil
}

// takeBack undoes put after an import that didn't finish.
func (r releaseRecords) takeBack(previous string) error {
	if !r.changes() {
		return nil
	}
	if !r.ownThere {
		if err := os.Remove(r.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("take the copy of 0.1.x's %s back out: %w", ReleaseMarkerName, err)
		}
		return nil
	}
	if err := writeAtomically(r.path, r.own); err != nil {
		return fmt.Errorf("put this app's %s back (it is at %s): %w", ReleaseMarkerName, previous, err)
	}
	os.Remove(previous)
	return nil
}

func (r releaseRecords) outcome() ReleaseImport {
	switch {
	case r.legacyThere:
		return ReleaseCopied
	case r.ownThere:
		return ReleaseOwnKept
	default:
		return ReleaseLeftToThisApp
	}
}

// requireEmptyLibrary refuses an import that would replace recordings this app already knows about.
func requireEmptyLibrary(ctx context.Context, target string, logger *slog.Logger) error {
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	db, err := store.OpenMigrated(ctx, target, logger)
	if err != nil {
		return fmt.Errorf("open this app's database: %w", err)
	}
	defer db.Close()
	matches, err := db.FindAllMatches(ctx)
	if err != nil {
		return err
	}
	clips, err := db.CountClips(ctx)
	if err != nil {
		return err
	}
	if len(matches) > 0 || clips > 0 {
		return fmt.Errorf("%w (%d matches, %d clips)", ErrLibraryNotEmpty, len(matches), clips)
	}
	return nil
}

// refuseOwnRecordings stops a Replace that would take recordings this app made out of its library.
// Replace exists to refresh an earlier import, and what that import brought is still in 0.1.x's
// library. What this app recorded is only in this database.
func refuseOwnRecordings(ctx context.Context, target string, current *settings.Settings, logger *slog.Logger) error {
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	db, err := store.OpenMigrated(ctx, target, logger)
	if err != nil {
		return fmt.Errorf("open this app's database: %w", err)
	}
	defer db.Close()
	matches, err := db.FindAllMatches(ctx)
	if err != nil {
		return err
	}
	clips, err := db.FindAllClips(ctx)
	if err != nil {
		return err
	}
	var own, starred, ownClips int
	for _, match := range matches {
		if isOwnFile(current, match.VideoPath) {
			own++
			if match.Starred {
				starred++
			}
		}
	}
	for _, clip := range clips {
		if isOwnFile(current, clip.VideoPath) {
			ownClips++
		}
	}
	if own == 0 && ownClips == 0 {
		return nil
	}
	described := plural(own, "match", "matches")
	if starred > 0 {
		described += fmt.Sprintf(" (%d starred)", starred)
	}
	return fmt.Errorf("%w: %s and %s", ErrOwnRecordings, described, plural(ownClips, "clip", "clips"))
}

// keepStars stars in the staged copy what was starred in this app on matches and clips that came from
// 0.1.x. Replace refreshes an earlier import, and those stars are only in this app's library: the
// merge-back would carry them to 0.1.x at cut-over, so a refresh must not drop them. Rows are matched
// the way the merge-back matches them, so a star can't land on a newer 0.1.x match that was given a
// deleted one's id. This app's database is read from a copy, so it is set aside exactly as it was.
func keepStars(ctx context.Context, staged, target string, current *settings.Settings) (int, error) {
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	work, err := os.MkdirTemp("", "dotarec-import-")
	if err != nil {
		return 0, fmt.Errorf("make a folder for a copy of this app's database: %w", err)
	}
	defer os.RemoveAll(work)
	ownCopy := filepath.Join(work, filepath.Base(target))
	if err := copyStable(target, ownCopy, "this app's database"); err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", staged+"?_busy_timeout=5000&_foreign_keys=1")
	if err != nil {
		return 0, fmt.Errorf("open the copied database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("open the copied database: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS soak`, ownCopy); err != nil {
		return 0, fmt.Errorf("open the copy of this app's database: %w", err)
	}
	legacyRows, err := readMergeRows(ctx, conn, "main")
	if err != nil {
		return 0, err
	}
	ownRows, err := readMergeRows(ctx, conn, "soak")
	if err != nil {
		return 0, err
	}
	legacyClips, err := readMergeClips(ctx, conn, "main")
	if err != nil {
		return 0, err
	}
	ownClips, err := readMergeClips(ctx, conn, "soak")
	if err != nil {
		return 0, err
	}
	plan := planMerge(legacyRows, ownRows, legacyClips, ownClips, current)
	for _, id := range plan.stars {
		if _, err := conn.ExecContext(ctx, `UPDATE main.matches SET starred = 1 WHERE id = ?`, id); err != nil {
			return 0, fmt.Errorf("keep the star on match %d: %w", id, err)
		}
	}
	for _, id := range plan.clipStars {
		if _, err := conn.ExecContext(ctx, `UPDATE main.clips SET starred = 1 WHERE id = ?`, id); err != nil {
			return 0, fmt.Errorf("keep the star on clip %d: %w", id, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `DETACH DATABASE soak`); err != nil {
		return 0, fmt.Errorf("close this app's database: %w", err)
	}
	if err := closeFolded(ctx, conn, db, staged); err != nil {
		return 0, fmt.Errorf("the copied database: %w", err)
	}
	return len(plan.stars) + len(plan.clipStars), nil
}

// ownFolders are the folders this app records and archives into, and the ones it did before a move.
func ownFolders(s *settings.Settings) []string {
	folders := []string{s.VideoDir}
	for _, location := range s.StorageLocations {
		folders = append(folders, location.Path)
	}
	folders = append(folders, s.PreviousVideoDirs...)
	return append(folders, s.PreviousArchiveDirs...)
}

// isOwnFile reports whether path is a file this app made: in one of its own folders, and in no folder
// it was given read-only.
func isOwnFile(s *settings.Settings, path string) bool {
	return strings.TrimSpace(path) != "" && settings.IsUnder(path, ownFolders(s)) && !s.IsReadOnly(path)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// copyStable copies a database and its write-ahead log; what names it in errors. The app it belongs
// to may be running, so the copy only counts when neither file changed while it was being made;
// SQLite then replays the log in the copy exactly as it would after a crash. The shared-memory file
// isn't copied: SQLite rebuilds it.
func copyStable(source, staged, what string) error {
	for attempt := 0; attempt < copyAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(copyRetryGap)
		}
		removeDatabase(staged)
		before := fingerprint(source)
		if err := copyFile(source, staged); err != nil {
			return fmt.Errorf("copy %s: %w", what, err)
		}
		if err := copyFile(source+"-wal", staged+"-wal"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("copy the log of %s: %w", what, err)
		}
		if fingerprint(source) == before {
			return nil
		}
	}
	return fmt.Errorf("%w: %s. Wait until the app that writes it is idle, or close it, and try again", ErrSourceBusy, what)
}

// fingerprint is the size and modification time of the database and its log.
func fingerprint(database string) string {
	var parts []string
	for _, path := range []string{database, database + "-wal"} {
		info, err := os.Stat(path)
		if err != nil {
			parts = append(parts, "absent")
			continue
		}
		parts = append(parts, fmt.Sprintf("%d@%d", info.Size(), info.ModTime().UnixNano()))
	}
	return strings.Join(parts, "|")
}

func copyFile(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(destination)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// prepare turns the staged copy into this app's database: the log folded in, the file checked, the
// schema brought up to date, and 0.1.x's unfinished recordings taken out of the journal.
func prepare(ctx context.Context, staged string, logger *slog.Logger) (Result, error) {
	if err := checkIntegrity(ctx, staged); err != nil {
		return Result{}, err
	}
	db, err := store.OpenMigrated(ctx, staged, logger)
	if err != nil {
		return Result{}, fmt.Errorf("open the copied database: %w", err)
	}
	defer db.Close()

	var result Result
	sessions, err := db.FindUnfinished(ctx)
	if err != nil {
		return Result{}, err
	}
	for _, session := range sessions {
		if _, err := db.DeleteSession(ctx, session.SessionID); err != nil {
			return Result{}, err
		}
		result.DroppedSessions++
	}
	matches, err := db.FindAllMatches(ctx)
	if err != nil {
		return Result{}, err
	}
	result.Matches = len(matches)
	if result.Clips, err = db.CountClips(ctx); err != nil {
		return Result{}, err
	}
	if err := db.Close(); err != nil {
		return Result{}, fmt.Errorf("close the copied database: %w", err)
	}
	return result, nil
}

// checkIntegrity folds the copied log into the copied database and has SQLite check the result, so a
// copy caught mid-write is refused here rather than discovered in the library later.
func checkIntegrity(ctx context.Context, staged string) error {
	db, err := sql.Open("sqlite", staged+"?_busy_timeout=5000")
	if err != nil {
		return fmt.Errorf("open the copied database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return fmt.Errorf("fold the copied log into the database: %w", err)
	}
	var verdict string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&verdict); err != nil {
		return fmt.Errorf("check the copied database: %w", err)
	}
	if verdict != "ok" {
		return fmt.Errorf("the copied database failed its integrity check (%s). Try again while 0.1.x is idle", verdict)
	}
	return db.Close()
}

// setAside moves this app's current database out of the way under a timestamped name and returns
// where it went. Its log and shared-memory files go with it: left behind, SQLite would replay the old
// database's log into the imported one.
func setAside(target string, now time.Time) (string, error) {
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		removeSidecars(target)
		return "", nil
	}
	backup := target + ".before-import." + now.Format("20060102-150405")
	if err := moveAside(target, backup); err != nil {
		return "", fmt.Errorf("set this app's database aside (is the app still running?): %w", err)
	}
	return backup, nil
}

// moveAside renames a database to backup together with its log and shared-memory files, all or
// nothing: a database moved without its log would leave that log to be replayed into whatever
// database comes next. It refuses when anything is already at the new name, because a rename on
// Windows replaces what is there: a backup would be lost, or a stray log would be replayed into the
// database moved beside it.
func moveAside(target, backup string) error {
	for _, suffix := range sidecarSuffixes {
		if _, err := os.Stat(backup + suffix); err == nil {
			return fmt.Errorf("%s is already there", backup+suffix)
		}
	}
	if err := rename(target, backup); err != nil {
		return err
	}
	for _, suffix := range sidecarSuffixes[1:] {
		if err := rename(target+suffix, backup+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.Join(err, restore(backup, target))
		}
	}
	return nil
}

// sidecarSuffixes name a database file and the two files SQLite keeps beside it in WAL mode.
var sidecarSuffixes = []string{"", "-wal", "-shm"}

// rename is os.Rename, as a seam for the test of a move that fails part way.
var rename = os.Rename

// restore undoes moveAside, whole or half done, and names every file it couldn't move back, so a
// database is never left apart from its log without anyone being told.
func restore(backup, target string) error {
	var failed []error
	for _, suffix := range sidecarSuffixes {
		if err := os.Rename(backup+suffix, target+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			failed = append(failed, fmt.Errorf("%s is still at %s: %w", filepath.Base(target+suffix), backup+suffix, err))
		}
	}
	return errors.Join(failed...)
}

func removeDatabase(path string) {
	os.Remove(path)
	removeSidecars(path)
}

func removeSidecars(path string) {
	os.Remove(path + "-wal")
	os.Remove(path + "-shm")
}
