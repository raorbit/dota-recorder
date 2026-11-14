// Command import-legacy copies an installed 0.1.x library into this app, so the two can be compared
// on the same recordings before cut-over:
//
//	go run ./tools/import-legacy              import from %APPDATA%\dota-recorder
//	go run ./tools/import-legacy -from DIR    import from another 0.1.x data folder
//	go run ./tools/import-legacy -replace     replace a library that already has recordings
//	go run ./tools/import-legacy -replace -discard-go-library
//	                                          the same, over recordings this app made itself
//	go run ./tools/import-legacy -merge-back  at cut-over, bring this app's recordings into 0.1.x's
//
// The import only reads the 0.1.x folder, and 0.1.x can keep running. This app must be closed,
// because its database is replaced. The recordings stay where they are: their folders become
// read-only to this app, which can play them and never deletes, moves or budgets them.
//
// The merge-back goes the other way, once, at the end of the soak: what this app recorded, cut and
// starred goes into 0.1.x's library, which the cut-over build opens in place. Both apps must be
// closed. It only reads this app's folder, and keeps 0.1.x's database and settings beside the new
// ones. See docs/M5-soak-and-cutover.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/legacy"
	"github.com/raorbit/dota-recorder-go/internal/procs"
)

// legacyDataDirName is 0.1.x's folder under %APPDATA%.
const legacyDataDirName = "dota-recorder"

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
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *discard && !*replace {
		return errors.New("-discard-go-library only means something together with -replace")
	}
	if *mergeBack && *replace {
		return errors.New("-merge-back goes the other way from -replace: give one or the other")
	}

	source := *from
	if source == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("locate the user config dir: %w", err)
		}
		source = filepath.Join(base, legacyDataDirName)
	}
	dataDir, err := appinfo.DataDir()
	if err != nil {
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
	if result.BackupPath != "" {
		fmt.Printf("The previous database is at %s\n", result.BackupPath)
	}
	fmt.Println("These folders are now read-only to this app (played from, never deleted, moved or budgeted):")
	for _, dir := range result.ReadOnlyDirs {
		fmt.Println("  " + dir)
	}
	return nil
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

// runMergeBack is the cut-over's first step: what this app recorded goes into 0.1.x's library, which
// the cut-over build then opens in place.
func runMergeBack(source, dataDir, databaseName, videoDir string) error {
	if err := refuseWhileRunning(appExecutables, appinfo.ProductName, "the merge reads its library"); err != nil {
		return err
	}
	if err := refuseWhileRunning([]string{appinfo.LegacyExecutable}, "Dota 2 Recorder", "the merge changes its library"); err != nil {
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
		return fmt.Errorf("%w. Its backups are 0.1.x's library from before it. To merge again, first put "+
			"%s.before-merge back as %s, and settings.json.before-merge back as settings.json", err, databaseName, databaseName)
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
	fmt.Printf("0.1.x's database and settings from before are kept beside them. Putting them back undoes this:\n  %s\n  %s\n",
		result.BackupPath, result.SettingsBackupPath)
	if result.LegacyCapGB > 0 {
		fmt.Printf("This adds %.1f GB to the library 0.1.x keeps within %d GB, its recording drive and archive "+
			"drives together. If that takes the library over, 0.1.x's first sweep, a minute after it starts, "+
			"deletes the oldest unstarred recordings until it fits, as it would have had it recorded the soak "+
			"itself. To keep them all, raise retentionCapGb in %s while 0.1.x is still closed.\n",
			float64(result.Bytes)/(1<<30), result.LegacyCapGB, filepath.Join(source, "settings.json"))
	}
	return nil
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
