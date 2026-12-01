package core

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// libraryAsLeft lays out what 0.1.x leaves in its data folder and returns each file's content by name.
func libraryAsLeft(t *testing.T, dataDir string) map[string]string {
	t.Helper()
	files := map[string]string{
		"dota-recorder.sqlite":         "the database",
		"dota-recorder.sqlite-wal":     "writes 0.1.x never merged into it",
		"dota-recorder.sqlite-shm":     "the index of those",
		"settings.json":                `{"retentionCapGb": 400}`,
		"settings.json.bak":            `{"retentionCapGb": 300}`,
		"orphan-adoption-floors.json":  `{"version" : 1}`,
		"orphan-adoption-release.json": `{"version":1}`,
	}
	for name, content := range files {
		writeAdoptFile(t, filepath.Join(dataDir, name), content)
	}
	return files
}

func keepFound(dataDir string) {
	keepLibraryAsFound(dataDir, filepath.Join(dataDir, "dota-recorder.sqlite"), "0.2.0", time.Date(2026, 12, 6, 20, 15, 0, 0, time.UTC), quietLogger())
}

// The first start on the folder an install brought from 0.1.x changes that library within the hour,
// and nothing else keeps it as 0.1.x left it.
func TestTheLibraryIsKeptAsItWasFoundBeforeAnythingIsWritten(t *testing.T) {
	dataDir := t.TempDir()
	left := libraryAsLeft(t, dataDir)

	keepFound(dataDir)

	kept := filepath.Join(dataDir, keptLibraryDir)
	for name, content := range left {
		if got := readAdoptFile(t, filepath.Join(kept, name)); got != content {
			t.Errorf("the copy of %s holds %q, want %q", name, got, content)
		}
		if got := readAdoptFile(t, filepath.Join(dataDir, name)); got != content {
			t.Errorf("%s itself was changed to %q", name, got)
		}
	}
	note := readAdoptFile(t, filepath.Join(kept, keptLibraryNote))
	if !strings.Contains(note, "0.2.0") || !strings.Contains(note, "2026-12-06") || !strings.Contains(note, "dota-recorder.sqlite-wal") {
		t.Errorf("the note says %q, want the version, the day and the files", note)
	}
}

// Once made, the copy is 0.1.x's library and stays that: a later start finds files this app has
// changed, and must not put those in its place.
func TestTheCopyIsMadeOnce(t *testing.T) {
	dataDir := t.TempDir()
	libraryAsLeft(t, dataDir)
	keepFound(dataDir)
	writeAdoptFile(t, filepath.Join(dataDir, "settings.json"), `{"retentionCapGb": 50}`)
	writeAdoptFile(t, filepath.Join(dataDir, "dota-recorder.sqlite"), "the database after a sweep")

	keepFound(dataDir)

	kept := filepath.Join(dataDir, keptLibraryDir)
	if got := readAdoptFile(t, filepath.Join(kept, "settings.json")); got != `{"retentionCapGb": 400}` {
		t.Errorf("the kept settings were replaced by %q", got)
	}
	if got := readAdoptFile(t, filepath.Join(kept, "dota-recorder.sqlite")); got != "the database" {
		t.Errorf("the kept database was replaced by %q", got)
	}
}

// A copy cut short has no note, and nothing was written to the library before it: the next start
// makes it again, whole.
func TestACopyCutShortIsMadeAgain(t *testing.T) {
	dataDir := t.TempDir()
	left := libraryAsLeft(t, dataDir)
	writeAdoptFile(t, filepath.Join(dataDir, keptLibraryDir, "dota-recorder.sqlite"), "half of th")

	keepFound(dataDir)

	kept := filepath.Join(dataDir, keptLibraryDir)
	for name, content := range left {
		if got := readAdoptFile(t, filepath.Join(kept, name)); got != content {
			t.Errorf("the copy of %s holds %q, want %q", name, got, content)
		}
	}
}

// A new install has no library to keep. The one it makes is its own, and no later start takes it for
// one that was found.
func TestWithNoLibraryThereNothingIsKeptThenOrLater(t *testing.T) {
	dataDir := t.TempDir()

	keepFound(dataDir)
	libraryAsLeft(t, dataDir)
	keepFound(dataDir)

	kept := filepath.Join(dataDir, keptLibraryDir)
	entries, err := os.ReadDir(kept)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != keptLibraryNote {
		t.Fatalf("the folder holds %d entries, want only the note", len(entries))
	}
	if note := readAdoptFile(t, filepath.Join(kept, keptLibraryNote)); !strings.Contains(note, "No library was here") {
		t.Errorf("the note says %q", note)
	}
}

// Only what is there is copied: a library 0.1.x closed cleanly has no write-ahead log, and an old one
// has no floors file.
func TestOnlyTheFilesThatExistAreKept(t *testing.T) {
	dataDir := t.TempDir()
	writeAdoptFile(t, filepath.Join(dataDir, "dota-recorder.sqlite"), "the database")
	writeAdoptFile(t, filepath.Join(dataDir, "settings.json"), `{}`)

	keepFound(dataDir)

	kept := filepath.Join(dataDir, keptLibraryDir)
	entries, err := os.ReadDir(kept)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{keptLibraryNote, "dota-recorder.sqlite", "settings.json"}; strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("kept %q, want %q", names, want)
	}
}
