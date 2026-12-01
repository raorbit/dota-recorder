package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

func openLibrary(t *testing.T, databasePath string) *store.Store {
	t.Helper()
	db, err := store.OpenMigrated(context.Background(), databasePath, quietLogger())
	if err != nil {
		t.Fatalf("open %s: %v", databasePath, err)
	}
	return db
}

func record(t *testing.T, db *store.Store, hero string) {
	t.Helper()
	if _, err := db.InsertMatch(context.Background(), store.NewMatch{Hero: hero, CreatedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatalf("record %s: %v", hero, err)
	}
}

// heroes lists the hero of every recording in an open library, sorted.
func heroes(t *testing.T, db *store.Store) []string {
	t.Helper()
	matches, err := db.FindAllMatches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, match := range matches {
		found = append(found, match.Hero)
	}
	slices.Sort(found)
	return found
}

// heroesIn opens the library at databasePath, lists it and closes it again.
func heroesIn(t *testing.T, databasePath string) []string {
	t.Helper()
	db := openLibrary(t, databasePath)
	defer db.Close()
	return heroes(t, db)
}

// copyLibrary copies a database with its write-ahead log and that log's index, whichever are there,
// and returns the names it copied.
func copyLibrary(t *testing.T, from, to string) []string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	var copied []string
	for _, suffix := range []string{"", "-wal", "-shm"} {
		content, err := os.ReadFile(from + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to+suffix, content, 0o644); err != nil {
			t.Fatal(err)
		}
		copied = append(copied, filepath.Base(to+suffix))
	}
	return copied
}

// The first start after 0.1.x was ended rather than closed, which is how its own updater leaves it
// when it doesn't quit in time. The database is at the schema both apps share, and its latest writes
// are still in the write-ahead log beside it. The scripts here build that schema: the result was
// compared with a real 0.1.x library, and the tables and indexes are the same thirteen.
//
// The copy kept of such a library has to be all of it. The database file alone is the library short
// of every recording still in the log, and opening the database merges the log away.
func TestTheLibraryKeptFromAnAppThatWasEndedHoldsWhatWasStillInItsLog(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	databasePath := filepath.Join(dataDir, "dota-recorder.sqlite")

	// What 0.1.x leaves. The first recording is in the database file, since closing merges the log
	// into it. The second is written and the files are taken as they are with the database still
	// open, the way an app that is ended leaves them.
	leaving := filepath.Join(dir, "0.1.x", "dota-recorder.sqlite")
	old := openLibrary(t, leaving)
	record(t, old, "Medusa")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	old = openLibrary(t, leaving)
	record(t, old, "Zeus")
	left := copyLibrary(t, leaving, databasePath)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"dota-recorder.sqlite", "dota-recorder.sqlite-wal", "dota-recorder.sqlite-shm"}; !slices.Equal(left, want) {
		t.Fatalf("0.1.x left %q, want %q", left, want)
	}
	alone := filepath.Join(dir, "the file alone", "dota-recorder.sqlite")
	if err := os.MkdirAll(filepath.Dir(alone), 0o755); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alone, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := heroesIn(t, alone); !slices.Equal(got, []string{"Medusa"}) {
		t.Fatalf("the database file without its log holds %q, want Medusa alone: the second recording is not in the log only, and the test would prove nothing", got)
	}

	// The first start, in the order Start has the two: the copy, then the database.
	keepLibraryAsFound(dataDir, databasePath, "0.2.0", time.Now(), quietLogger())
	db := openLibrary(t, databasePath)
	if got, want := heroes(t, db), []string{"Medusa", "Zeus"}; !slices.Equal(got, want) {
		t.Errorf("the app sees %q in the library it took over, want %q", got, want)
	}
	if got := db.SchemaVersion(); got != store.LatestVersion {
		t.Errorf("the library is at schema %d, want %d", got, store.LatestVersion)
	}
	// And the app goes on to write to it.
	record(t, db, "Lina")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Put back the way the note beside the copy says, here into a folder of its own.
	restored := filepath.Join(dir, "put back", "dota-recorder.sqlite")
	copyLibrary(t, filepath.Join(dataDir, keptLibraryDir, "dota-recorder.sqlite"), restored)
	if got, want := heroesIn(t, restored), []string{"Medusa", "Zeus"}; !slices.Equal(got, want) {
		t.Errorf("the kept copy holds %q, want the library as it was found: %q", got, want)
	}
}
