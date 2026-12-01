package core

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// keptLibraryDir is the folder in the data folder that holds the library as the first start
	// found it.
	keptLibraryDir = "before-hand-over"
	// keptLibraryNote is written there last, so its presence means the copy was made, or was not to
	// be made, and is never made again.
	keptLibraryNote = "about-this-copy.txt"
)

// keepLibraryAsFound copies the library a first start finds in the data folder before anything of
// this app's writes to it: the database with its write-ahead log, the settings, and the two files
// boot recovery keeps beside them.
//
// After an update from 0.1.x that is 0.1.x's library as it left it, and nothing else keeps it. The
// database is at this app's schema already, so no migration backs it up, and crash recovery, the
// release of adopted rows and the first sweep all change it within the hour. With the copy, someone
// who goes back to 0.1.x can put the library back as it was. Recordings are not copied.
//
// It happens once. The note is written last, so a copy cut short is made again, from files that are
// still untouched because nothing is written before this returns. A start that finds no library
// leaves the note too: the library made afterwards is this app's own. A copy that fails is not tried
// again either: by the next start the files have changed, and a copy made then would pass for the
// library as it was found.
func keepLibraryAsFound(dataDir, databasePath, version string, now time.Time, logger *slog.Logger) {
	dir := filepath.Join(dataDir, keptLibraryDir)
	note := filepath.Join(dir, keptLibraryNote)
	if _, err := os.Stat(note); err == nil {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warn("core: could not make the folder for a copy of the library as it was found", "dir", dir, "err", err)
		return
	}
	stamp := now.Format("2006-01-02 15:04")
	var kept []string
	for _, file := range []string{
		databasePath, databasePath + "-wal", databasePath + "-shm",
		filepath.Join(dataDir, "settings.json"), filepath.Join(dataDir, "settings.json.bak"),
		filepath.Join(dataDir, "orphan-adoption-floors.json"), filepath.Join(dataDir, "orphan-adoption-release.json"),
	} {
		err := copyDurably(file, filepath.Join(dir, filepath.Base(file)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			logger.Warn("core: could not copy the library as it was found; it is not tried again", "file", file, "err", err)
			writeNote(note, fmt.Sprintf("The copy of the library made when version %s first started, on %s, FAILED at %s: %v\r\n"+
				"The files here are not a complete copy.\r\n", version, stamp, filepath.Base(file), err), logger)
			return
		}
		kept = append(kept, filepath.Base(file))
	}
	if len(kept) == 0 {
		writeNote(note, fmt.Sprintf("No library was here when version %s first started, on %s.\r\n", version, stamp), logger)
		return
	}
	writeNote(note, fmt.Sprintf("The library as it was when version %s first started, on %s: %s.\r\n\r\n"+
		"To put it back, close the app and copy these files over the ones in the folder above.\r\n"+
		"Recordings are not part of it.\r\n", version, stamp, strings.Join(kept, ", ")), logger)
	logger.Info("core: kept a copy of the library as it was found", "dir", dir, "files", len(kept))
}

func writeNote(path, text string, logger *slog.Logger) {
	if err := writeDurably(path, strings.NewReader(text)); err != nil {
		logger.Warn("core: could not write the note beside the copy of the library", "file", path, "err", err)
	}
}

// copyDurably copies a file and has the copy on disk before it returns.
func copyDurably(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeDurably(to, in)
}

func writeDurably(path string, content io.Reader) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, content); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
