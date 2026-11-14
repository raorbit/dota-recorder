// Command import-legacy copies an installed 0.1.x library into this app, so the two can be compared
// on the same recordings before cut-over:
//
//	go run ./tools/import-legacy              import from %APPDATA%\dota-recorder
//	go run ./tools/import-legacy -from DIR    import from another 0.1.x data folder
//	go run ./tools/import-legacy -replace     replace a library that already has recordings
//	go run ./tools/import-legacy -replace -discard-go-library
//	                                          the same, over recordings this app made itself
//
// It only reads the 0.1.x folder, and 0.1.x can keep running. This app must be closed, because its
// database is replaced. The recordings stay where they are: their folders become read-only to this
// app, which can play them and never deletes, moves or budgets them. See docs/M5-soak-and-cutover.md.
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
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *discard && !*replace {
		return errors.New("-discard-go-library only means something together with -replace")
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
	for _, exe := range appExecutables {
		running, err := procs.IsExecutableRunning(exe)
		if err != nil {
			return fmt.Errorf("check whether %s is running: %w", exe, err)
		}
		if running {
			return fmt.Errorf("%s is running. Quit %s from its tray icon first: the import replaces its database", exe, appinfo.ProductName)
		}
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
