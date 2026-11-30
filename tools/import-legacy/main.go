// Command import-legacy copies an installed 0.1.x library into this app, so the two can be compared
// on the same recordings before cut-over:
//
//	go run ./tools/import-legacy              import from %APPDATA%\dota-recorder
//	go run ./tools/import-legacy -from DIR    import from another 0.1.x data folder
//	go run ./tools/import-legacy -replace     replace a library that already has recordings
//	go run ./tools/import-legacy -replace -discard-go-library
//	                                          the same, over recordings this app made itself
//	go run ./tools/import-legacy -merge-back  at cut-over, bring this app's recordings into 0.1.x's
//	go run ./tools/import-legacy -undo-merge-back
//	                                          put 0.1.x's library back as the merge-back found it
//
// The import only reads the 0.1.x folder, and 0.1.x can keep running. This app must be closed,
// because its database is replaced. The recordings stay where they are: their folders become
// read-only to this app, which can play them and never deletes, moves or budgets them.
//
// The merge-back goes the other way, once, at the end of the soak: what this app recorded, cut and
// starred goes into 0.1.x's library, which the cut-over build opens in place. Both apps must be
// closed, and this app uninstalled or at least no longer started at sign-in: run again after the
// merge, its retention would delete and move files 0.1.x's library then points at. It only reads
// this app's folder, and keeps 0.1.x's database and settings beside the new ones. -undo-merge-back puts them back; renaming them by hand can corrupt the database, because each
// has to move together with its -wal and -shm files. See docs/M5-soak-and-cutover.md.
//
// All of this is for the weeks the two apps ran side by side, each in a folder of its own. Since step 4
// of the cut-over this app keeps its library in 0.1.x's folder, so from this commit on the tool only
// says so and stops: run it from a checkout of the last coexisting commit, fcaf846.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/legacy"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/setup"
)

// legacyDataDirName is 0.1.x's folder under %APPDATA%.
const legacyDataDirName = "dota-recorder"

// legacyExecutable is the installed 0.1.x app. The merge-back and its undo change 0.1.x's library, so
// they refuse while it runs. The app itself no longer looks for it: the name lives here, with the one
// tool that still has to tell the two apps apart.
const legacyExecutable = "Dota 2 Recorder.exe"

// coexistingCommit is the last commit at which this app had a data folder of its own beside 0.1.x's,
// which is what every mode of this tool works between.
const coexistingCommit = "fcaf846"

// appExecutables are the names this app runs under: installed, debug and dev builds.
var appExecutables = []string{"dotarec.exe", "dotarec-debug.exe", "dotarec-dev.exe"}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "import-legacy:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("import-legacy", flag.ContinueOnError)
	from := flags.String("from", "", `the 0.1.x data folder (default %APPDATA%\dota-recorder)`)
	replace := flags.Bool("replace", false, "replace this app's library even if it already has recordings")
	discard := flags.Bool("discard-go-library", false,
		"with -replace, go ahead even though the library has recordings this app made, which then leave it")
	mergeBack := flags.Bool("merge-back", false,
		"at cut-over, bring what this app recorded, cut and starred into 0.1.x's library (both apps closed)")
	undo := flags.Bool("undo-merge-back", false,
		"put 0.1.x's library back as the merge-back found it, keeping the merged one (both apps closed)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *discard && !*replace {
		return errors.New("-discard-go-library only means something together with -replace")
	}
	if *mergeBack && *replace {
		return errors.New("-merge-back goes the other way from -replace: give one or the other")
	}
	if *undo && (*mergeBack || *replace) {
		return errors.New("-undo-merge-back goes on its own")
	}

	base, err := os.UserConfigDir()
	if err != nil {
		return fmt.Errorf("locate the user config dir: %w", err)
	}
	legacyDir := filepath.Join(base, legacyDataDirName)
	source := *from
	if source == "" {
		source = legacyDir
	}
	dataDir, err := appinfo.DataDir()
	if err != nil {
		return err
	}
	if err := refuseOnceTheAppHasTheLegacyFolder(dataDir, legacyDir); err != nil {
		return err
	}
	database, err := appinfo.DatabasePath()
	if err != nil {
		return err
	}
	videoDir, err := appinfo.DefaultVideoDir()
	if err != nil {
		return err
	}
	if *mergeBack {
		return runMergeBack(source, dataDir, filepath.Base(database), videoDir)
	}
	if *undo {
		return runUndoMergeBack(source, dataDir, filepath.Base(database), videoDir)
	}
	if err := refuseWhileRunning(appExecutables, appinfo.ProductName, "the import replaces its database"); err != nil {
		return err
	}

	result, err := legacy.Import(context.Background(), legacy.Options{
		LegacyDataDir:        source,
		DataDir:              dataDir,
		DatabaseName:         filepath.Base(database),
		DefaultVideoDir:      videoDir,
		Replace:              *replace,
		DiscardOwnRecordings: *discard,
		Logger:               slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	if errors.Is(err, legacy.ErrLibraryNotEmpty) {
		return fmt.Errorf("%w. If they all came from an earlier import, run again with -replace: the current "+
			"database is kept beside the new one. -replace refuses while the library has recordings this app made itself", err)
	}
	if errors.Is(err, legacy.ErrOwnRecordings) {
		return fmt.Errorf("%w.\n"+
			"-replace swaps this app's database for a new copy of 0.1.x's, and these recordings would leave the library. "+
			"Their files stay on disk, but their stars, markers, pauses, OpenDota results and clips are only in the old "+
			"database, kept beside the new one as %s.before-import.<date>-<time>, and they come back only if that file is "+
			"put back in place.\n"+
			"Run with -replace -discard-go-library to go ahead anyway", err, filepath.Base(database))
	}
	if err != nil {
		return err
	}

	fmt.Printf("Imported %d matches and %d clips from %s\n", result.Matches, result.Clips, source)
	if result.DroppedSessions > 0 {
		fmt.Printf("Left out %d recording(s) 0.1.x is still in the middle of.\n", result.DroppedSessions)
	}
	if result.KeptStars > 0 {
		fmt.Printf("Kept %s set in this app on matches and clips from 0.1.x.\n", count(result.KeptStars, "star", "stars"))
	}
	if result.BackupPath != "" {
		fmt.Printf("The previous database is at %s\n", result.BackupPath)
	}
	switch result.Release {
	case legacy.ReleaseCopied:
		if result.PreviousReleaseMarker != "" {
			fmt.Printf("This app's own %s, from the library set aside, is at %s\n",
				legacy.ReleaseMarkerName, result.PreviousReleaseMarker)
		}
	case legacy.ReleaseLeftToThisApp:
		fmt.Printf("0.1.x hasn't yet run its one-time release of the recordings it adopted before its adoption "+
			"floors (there is no %s in %s), so this app's first start runs it on the imported library: the "+
			"unstarred recordings 0.1.x adopted from its folders leave this app's library, and their files stay "+
			"where they are. Until a 0.1.x built with raorbit/dota-recorder#111 has started once and done the "+
			"same, this app lists fewer of 0.1.x's recordings than 0.1.x does.\n", legacy.ReleaseMarkerName, source)
	case legacy.ReleaseOwnKept:
		fmt.Printf("0.1.x hasn't yet run its one-time release of the recordings it adopted before its adoption "+
			"floors (there is no %s in %s). This app has already run it, on the library it had before this "+
			"import, and doesn't run it again, so once a 0.1.x built with raorbit/dota-recorder#111 has started and done it, this app "+
			"may list recordings that 0.1.x no longer does.\n", legacy.ReleaseMarkerName, source)
		if result.DroppedRetry > 0 {
			fmt.Printf("Its record listed %s of the library this import replaced to decide again. The imported "+
				"library reuses those ids, so the record no longer lists them; it was kept as it was at %s\n",
				count(result.DroppedRetry, "row", "rows"), result.PreviousReleaseMarker)
		}
		if result.UnreadableOwnRelease {
			fmt.Printf("This app's %s can't be read as a record of that release. It is left as it is: it still "+
				"counts as there, so this app doesn't run the release, and nothing in it is decided again.\n",
				legacy.ReleaseMarkerName)
		}
	}
	fmt.Println("These folders are now read-only to this app (played from, never deleted, moved or budgeted):")
	for _, dir := range result.ReadOnlyDirs {
		fmt.Println("  " + dir)
	}
	return nil
}

// refuseOnceTheAppHasTheLegacyFolder stops every mode of the tool in a build whose data folder is
// 0.1.x's own, whatever -from says. There the import would replace the real library with a copy of
// itself or of another folder's, and the merge-back would look for the soak's recordings in the
// library it is meant to merge them into. The soak's folder is only known to a build from before the
// identity switch, so the refusal says where to get one.
func refuseOnceTheAppHasTheLegacyFolder(dataDir, legacyDir string) error {
	if !strings.EqualFold(filepath.Clean(dataDir), filepath.Clean(legacyDir)) {
		return nil
	}
	return fmt.Errorf("this build keeps its library in 0.1.x's own folder, %s (step 4 of the cut-over), so it has "+
		"nothing to import from 0.1.x and no folder of its own to merge back from.\n"+
		"The import, the merge-back and its undo all belong to the build that ran beside 0.1.x. Run them from a "+
		"checkout of %s, the last commit with a folder of its own:\n"+
		"  git worktree add ..\\dotarec-%s %s\n"+
		"  cd ..\\dotarec-%s\n"+
		"  go run ./tools/import-legacy -merge-back\n"+
		"docs/M5-soak-and-cutover.md, step 2, has the order to do it in",
		legacyDir, coexistingCommit, coexistingCommit, coexistingCommit, coexistingCommit)
}

// refuseWhileRunning stops the tool while one of exes runs, naming the app and why it must be closed.
func refuseWhileRunning(exes []string, product, why string) error {
	for _, exe := range exes {
		running, err := procs.IsExecutableRunning(exe)
		if err != nil {
			return fmt.Errorf("check whether %s is running: %w", exe, err)
		}
		if running {
			return fmt.Errorf("%s is running. Quit %s from its tray icon first: %s", exe, product, why)
		}
	}
	return nil
}

// runKeyPath is where Windows keeps the programs a user starts at sign-in.
const runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

// refuseWhileStartedAtSignIn stops the merge-back while this app is still set to start at sign-in.
// The merge makes 0.1.x's library point at files in this app's folders, and this app started again
// would run its own retention over them: its sweeper deletes and its archiver moves files whose rows
// 0.1.x keeps.
func refuseWhileStartedAtSignIn(reg setup.Registry) error {
	_, err := reg.StringValue(registry.CURRENT_USER, runKeyPath, appinfo.ProductName)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil && !errors.Is(err, registry.ErrUnexpectedType) {
		return fmt.Errorf("check whether %s starts at sign-in: %w", appinfo.ProductName, err)
	}
	return fmt.Errorf("%s still starts at sign-in (the %q value under HKCU\\%s). Uninstall it first, or turn "+
		"off launch at sign-in in its settings and quit it: started again after the merge, its retention would "+
		"delete and move files that 0.1.x's library then points at", appinfo.ProductName, appinfo.ProductName, runKeyPath)
}

// runMergeBack is the cut-over's merge step: what this app recorded goes into 0.1.x's library, which
// the cut-over build then opens in place.
func runMergeBack(source, dataDir, databaseName, videoDir string) error {
	if err := refuseWhileRunning(appExecutables, appinfo.ProductName, "the merge reads its library"); err != nil {
		return err
	}
	if err := refuseWhileRunning([]string{legacyExecutable}, "Dota 2 Recorder", "the merge changes its library"); err != nil {
		return err
	}
	if err := refuseWhileStartedAtSignIn(setup.WindowsRegistry{}); err != nil {
		return err
	}

	result, err := legacy.MergeBack(context.Background(), legacy.MergeOptions{
		LegacyDataDir:   source,
		DataDir:         dataDir,
		DatabaseName:    databaseName,
		DefaultVideoDir: videoDir,
		Logger:          slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	if errors.Is(err, legacy.ErrAlreadyMerged) {
		return fmt.Errorf("%w. Its backups are 0.1.x's library from before it. To merge again, first put them "+
			"back with -undo-merge-back. Don't rename them by hand: each database has to move with its -wal "+
			"and -shm files, or SQLite replays the wrong log into it", err)
	}
	if errors.Is(err, legacy.ErrLeftAside) {
		return fmt.Errorf("%w.\nRun again with -undo-merge-back, both apps still closed, to put it back", err)
	}
	if err != nil {
		return err
	}

	if result.Matches == 0 && result.Clips == 0 && result.Stars == 0 && result.ClipStars == 0 {
		fmt.Println("Nothing to bring back: 0.1.x's library already has everything of this app's. Nothing was changed.")
	} else {
		fmt.Printf("Brought into 0.1.x's library at %s:\n", source)
		fmt.Printf("  %s this app recorded, with their markers, pauses and OpenDota results\n", count(result.Matches, "match", "matches"))
		fmt.Printf("  %s this app cut\n", count(result.Clips, "clip", "clips"))
		if result.Stars > 0 || result.ClipStars > 0 {
			fmt.Printf("  the stars set in this app on %s and %s that 0.1.x already had\n",
				count(result.Stars, "match", "matches"), count(result.ClipStars, "clip", "clips"))
		}
	}
	if result.AlreadyThere > 0 {
		fmt.Printf("%s already there from an earlier merge.\n",
			count(result.AlreadyThere, "recording or clip was", "recordings and clips were"))
	}
	if result.WithoutVideo > 0 {
		fmt.Printf("Left out %s with no recording that 0.1.x doesn't have: dry-run journals, and recordings "+
			"that failed or that retention deleted.\n", count(result.WithoutVideo, "match", "matches"))
	}
	if len(result.UnplacedClips) > 0 {
		fmt.Printf("Left out %s whose match 0.1.x no longer has. The files are still here:\n",
			count(len(result.UnplacedClips), "clip", "clips"))
		for _, path := range result.UnplacedClips {
			fmt.Println("  " + path)
		}
	}
	if result.BackupPath == "" {
		return nil
	}
	if folders := append(append([]string(nil), result.VideoDirs...), result.ArchiveDirs...); len(folders) > 0 {
		fmt.Println("0.1.x now also plays, deletes and budgets the recordings in:")
		for _, dir := range folders {
			fmt.Println("  " + dir)
		}
	}
	fmt.Printf("0.1.x's database and settings from before are kept beside them:\n  %s\n  %s\n"+
		"To undo this, run again with -undo-merge-back while both apps are closed. Don't rename them by hand.\n",
		result.BackupPath, result.SettingsBackupPath)
	printEarlierUndo(result.EarlierUndo)
	fmt.Println(budgetAdvice(result, filepath.Join(source, "settings.json")))
	return nil
}

// budgetAdvice says what 0.1.x's first sweep will do to the merged library, and what keeps the
// recordings it would delete. 0.1.x counts each drive's cap up to the drive's size, and the folders
// the merge adds as previous ones add nothing, so raising retentionCapGb helps only as far as the
// recording drive goes.
func budgetAdvice(result legacy.MergeResult, settingsPath string) string {
	gb := func(bytes int64) float64 { return float64(bytes) / (1 << 30) }
	budget := result.Budget.Bytes()
	if result.StoredBytes <= budget {
		return fmt.Sprintf("0.1.x's library now holds %.1f GB of the %.1f GB it keeps, its recording drive's cap and "+
			"its archive drives' together, so its first sweep deletes nothing.", gb(result.StoredBytes), gb(budget))
	}
	over := fmt.Sprintf("0.1.x's library now holds %.1f GB, %.1f GB over the %.1f GB it keeps, its recording "+
		"drive's cap and its archive drives' together. Its first sweep, 30 seconds after it starts, deletes the "+
		"oldest unstarred recordings until the library fits, as it would have had it recorded the soak itself.",
		gb(result.StoredBytes), gb(result.StoredBytes-budget), gb(budget))
	needed := result.StoredBytes - result.Budget.ArchiveBytes
	if result.Budget.VideoDriveBytes == 0 || needed <= result.Budget.VideoDriveBytes {
		const gib = 1 << 30
		return over + fmt.Sprintf(" To keep them all, set retentionCapGb in %s to %d or more while 0.1.x is "+
			"still closed.", settingsPath, (needed+gib-1)/gib)
	}
	return over + fmt.Sprintf(" Raising retentionCapGb can't make room for them: 0.1.x counts no more on its "+
		"recording drive, where %s is, than the drive holds, %.1f GB, and the Go app's folders, which it keeps "+
		"as previous ones, add nothing to the budget though their files count against it. To choose which "+
		"recordings stay, star them before 0.1.x starts: run again with -undo-merge-back, star them in the Go "+
		"app's window (bin\\dotarec.exe) for the soak's recordings and in 0.1.x's for its own, quit both from "+
		"the tray and run -merge-back again. A starred recording still counts, so the sweep then deletes that "+
		"much more of the unstarred ones.", result.Budget.VideoDir, gb(result.Budget.VideoDriveBytes))
}

// runUndoMergeBack puts 0.1.x's library back as the merge-back found it.
func runUndoMergeBack(source, dataDir, databaseName, videoDir string) error {
	if err := refuseWhileRunning(appExecutables, appinfo.ProductName, "it must not record while the library moves"); err != nil {
		return err
	}
	if err := refuseWhileRunning([]string{legacyExecutable}, "Dota 2 Recorder", "the undo changes its library"); err != nil {
		return err
	}
	result, err := legacy.UndoMergeBack(context.Background(), legacy.MergeOptions{
		LegacyDataDir:   source,
		DataDir:         dataDir,
		DatabaseName:    databaseName,
		DefaultVideoDir: videoDir,
	})
	if err != nil {
		return err
	}
	switch {
	case result.RemovedIncompleteCopy:
		fmt.Printf("The merge-back at %s had stopped while it copied 0.1.x's settings, before it changed anything. "+
			"Its incomplete copy is removed; 0.1.x's library and settings are as it found them.\n", source)
	case result.SettingsOnly:
		fmt.Printf("The merge-back at %s had stopped before it set 0.1.x's database aside, so the database is as "+
			"it found it. 0.1.x's settings are back as it found them too.\n", source)
	default:
		fmt.Printf("0.1.x's library at %s is back as the merge-back found it.\n", source)
	}
	if result.SettingsOnly && result.SettingsAfterPath != "" {
		fmt.Println("The settings it had written are kept at:\n  " + result.SettingsAfterPath)
	} else if result.AfterPath != "" || result.SettingsAfterPath != "" {
		fmt.Println("The merged library is kept whole, with its log, at:")
		for _, path := range []string{result.AfterPath, result.SettingsAfterPath} {
			if path != "" {
				fmt.Println("  " + path)
			}
		}
	}
	printEarlierUndo(result.EarlierUndo)
	if result.RecordedSince > 0 {
		fmt.Printf("%s 0.1.x recorded after the merge %s only in the merged database. Their files stay where "+
			"they are, and 0.1.x's next start adopts those in its video folder as bare recordings, without "+
			"markers or stars.\n", count(result.RecordedSince, "match", "matches"), plural(result.RecordedSince, "is", "are"))
	}
	if !result.SettingsOnly {
		fmt.Printf("The undo doesn't run 0.1.x's one-time release of the recordings it adopted before its adoption "+
			"floors again, and %s stays. The library it put back is the one the merge-back found, which that "+
			"release had already run on: the merge-back waits for it.\n", legacy.ReleaseMarkerName)
	}
	return nil
}

// printEarlierUndo says where an earlier undo's merged library went, so it isn't taken for lost.
func printEarlierUndo(paths []string) {
	if len(paths) == 0 {
		return
	}
	fmt.Println("The merged library an earlier undo kept is now, whole and with its log, at:")
	for _, path := range paths {
		fmt.Println("  " + path)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
