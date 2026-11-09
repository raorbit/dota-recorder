package store

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var ctx = context.Background()

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// openUnmigrated opens a store on a fresh file and closes it before the temp dir is removed.
func openUnmigrated(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path, quietLog())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func openMigratedForTest(t *testing.T) *Store {
	t.Helper()
	s := openUnmigrated(t, filepath.Join(t.TempDir(), "test.sqlite"))
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return s
}

func exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, query); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func queryInt(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctx, query).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

func rows(t *testing.T, db *sql.DB, query string) [][]any {
	t.Helper()
	result, err := db.QueryContext(ctx, query)
	if err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	defer result.Close()
	columns, err := result.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out [][]any
	for result.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := result.Scan(targets...); err != nil {
			t.Fatal(err)
		}
		out = append(out, values)
	}
	if err := result.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func backups(t *testing.T, dir string, contains string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".bak") && strings.Contains(entry.Name(), contains) {
			out = append(out, filepath.Join(dir, entry.Name()))
		}
	}
	return out
}

// The backup taken before a migration must include what is still only in the WAL, or a rollback to
// it would lose the most recent commits.
func TestPreMigrationBackupIncludesCommittedWalPages(t *testing.T) {
	dir := t.TempDir()
	s := openUnmigrated(t, filepath.Join(dir, "test.sqlite"))
	if err := s.migrateTo(ctx, 2, shippedScripts()); err != nil {
		t.Fatal(err)
	}
	exec(t, s.writer, "CREATE TABLE backup_probe (id INTEGER PRIMARY KEY, name TEXT NOT NULL)")
	exec(t, s.writer, "INSERT INTO backup_probe (name) VALUES ('before')")

	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Only the v2 backup: staging the fresh file may or may not leave a v0 one.
	found := backups(t, dir, ".v2.")
	if len(found) != 1 {
		t.Fatalf("backups = %v, want one", found)
	}
	backup, err := sql.Open(driverName, found[0])
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	var name string
	if err := backup.QueryRowContext(ctx, "SELECT name FROM backup_probe WHERE id = 1").Scan(&name); err != nil {
		t.Fatalf("read the backup: %v", err)
	}
	if name != "before" {
		t.Fatalf("name = %q, want before", name)
	}
}

// Every script runs with foreign_keys off, because a table rebuild's DROP TABLE would otherwise
// cascade-delete every child row. The pragma lives on the connection and the writer handle has only
// one, so it has to be switched back on before the handle goes back to normal use.
func TestForeignKeysAreEnforcedAgainAfterMigrating(t *testing.T) {
	s := openMigratedForTest(t)

	if got := s.writer.Stats().OpenConnections; got != 1 {
		t.Fatalf("writer connections = %d, want the one the migrator used", got)
	}
	if got := queryInt(t, s.writer, "PRAGMA foreign_keys"); got != 1 {
		t.Fatalf("foreign_keys = %d, want 1", got)
	}
	_, err := s.writer.ExecContext(ctx, "INSERT INTO markers (match_id, type, video_offset_s) VALUES (999, 'death', 1.0)")
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("insert with a dangling match: err = %v, want a FOREIGN KEY failure", err)
	}
}

var (
	testParentChild = script{"V1__parent_child.sql", `
-- A parent/child pair with a cascading FK.
CREATE TABLE parent (id INTEGER PRIMARY KEY);
CREATE TABLE child (
  id        INTEGER PRIMARY KEY,
  parent_id INTEGER NOT NULL REFERENCES parent(id) ON DELETE CASCADE
);
INSERT INTO parent (id) VALUES (1);
INSERT INTO child (id, parent_id) VALUES (10, 1);
PRAGMA user_version = 1;
`}

	// A buggy script: with foreign_keys off this delete leaves child 10 dangling, which is exactly
	// what the runner's foreign_key_check has to catch and roll back.
	testOrphanAChild = script{"V2__orphan_a_child.sql", `
DELETE FROM parent WHERE id = 1;
PRAGMA user_version = 2;
`}
)

// A script that leaves a new violation behind must roll back whole, and the failure path is exactly
// where a leak of foreign_keys=off would hide.
func TestFailingMigrationRollsBackAndStillReenablesForeignKeys(t *testing.T) {
	s := openUnmigrated(t, filepath.Join(t.TempDir(), "test.sqlite"))
	scripts := []script{testParentChild, testOrphanAChild}
	if err := s.migrateTo(ctx, 1, scripts); err != nil {
		t.Fatal(err)
	}

	err := s.migrateTo(ctx, len(scripts), scripts)
	if err == nil || !strings.Contains(err.Error(), "foreign_key_check") || !strings.Contains(err.Error(), "child rowid 10") {
		t.Fatalf("err = %v, want a foreign_key_check failure naming child rowid 10", err)
	}

	if s.schemaReady(len(scripts)) {
		t.Error("the store reports ready after a failed migration")
	}
	if got := queryInt(t, s.writer, "PRAGMA foreign_keys"); got != 1 {
		t.Errorf("foreign_keys = %d, want 1", got)
	}
	if got := queryInt(t, s.writer, "PRAGMA user_version"); got != 1 {
		t.Errorf("user_version = %d, want the failed script's stamp rolled back", got)
	}
	if got := queryInt(t, s.writer, "SELECT COUNT(*) FROM parent WHERE id = 1"); got != 1 {
		t.Errorf("parent rows = %d, want the orphaning delete rolled back", got)
	}
}

// An orphan that predates the migration (inserted through a sqlite3 session with foreign keys off)
// is not the migration's doing. Failing on it would keep the core from starting at all.
func TestPreexistingOrphanDoesNotBlockTheMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.sqlite")
	s := openUnmigrated(t, path)
	if err := s.migrateTo(ctx, LatestVersion-1, shippedScripts()); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open(driverName, path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	exec(t, raw, "PRAGMA foreign_keys = OFF")
	exec(t, raw, "INSERT INTO markers (match_id, type, video_offset_s) VALUES (999, 'death', 1.0)")

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if !s.Ready() {
		t.Error("the store isn't ready")
	}
	if got := queryInt(t, s.writer, "PRAGMA foreign_keys"); got != 1 {
		t.Errorf("foreign_keys = %d, want 1", got)
	}
	if got := queryInt(t, s.writer, "PRAGMA user_version"); got != LatestVersion {
		t.Errorf("user_version = %d, want %d", got, LatestVersion)
	}
	if got := queryInt(t, s.writer, "SELECT COUNT(*) FROM markers WHERE match_id = 999"); got != 1 {
		t.Errorf("orphan rows = %d, want the old orphan left as found", got)
	}
}

// seedV6MatchesWithChildren populates every matches column on one row (ids deliberately sparse, so
// an id-renumbering copy would show), a pending row mid-backoff, a manual row with no match id, and
// markers, pauses and clips hanging off them.
func seedV6MatchesWithChildren(t *testing.T, db *sql.DB) {
	t.Helper()
	exec(t, db, `
INSERT INTO matches (
  id, dota_match_id, record_kind, enrichment_state, hero,
  kills, deaths, assists, gpm, xpm, net_worth, last_hits,
  result, lobby_type, game_mode, rank_tier, mmr_delta, duration_s,
  record_started_wall_ms, played_at, video_path, thumb_path, file_size_bytes,
  starred, created_at, enrich_attempts, enrich_next_after_ms
) VALUES
  (5, 8100000001, 'match', 'done', 'npc_dota_hero_puck',
   7, 3, 12, 540, 610, 18500, 210,
   'win', 7, 22, 54, 25, 2400,
   1700000000000, 1700000000, 'C:/vods/a.mp4', 'C:/vods/a.jpg', 123456789,
   1, 1700000001000, 1, NULL),
  (9, 8100000002, 'match', 'pending', 'npc_dota_hero_axe',
   NULL, NULL, NULL, NULL, NULL, NULL, NULL,
   NULL, NULL, NULL, NULL, NULL, NULL,
   1700000500000, NULL, 'C:/vods/b.mp4', NULL, NULL,
   0, 1700000501000, 2, 1700000999000),
  (12, NULL, 'manual', 'pending', NULL,
   NULL, NULL, NULL, NULL, NULL, NULL, NULL,
   NULL, NULL, NULL, NULL, NULL, NULL,
   1700001000000, NULL, 'C:/vods/c.mp4', NULL, 42,
   0, 1700001001000, 0, NULL)`)
	exec(t, db, `
INSERT INTO markers (id, match_id, type, video_offset_s, game_clock, label, source) VALUES
  (100, 5, 'death', 61.5, 120, NULL, 'gsi'),
  (101, 5, 'kill', 300.25, 360, 'first blood', 'gsi'),
  (102, 9, 'death', 10.0, NULL, NULL, 'manual')`)
	exec(t, db, `
INSERT INTO pauses (id, match_id, start_wall, end_wall) VALUES
  (200, 5, 1700000100000, 1700000160000),
  (201, 9, 1700000600000, NULL)`)
	exec(t, db, `
INSERT INTO clips (
  id, parent_match_id, kind, trigger_reason, start_offset_s, end_offset_s, label,
  video_path, thumb_path, file_size_bytes, status, error, created_at, starred,
  generation_started_at
) VALUES
  (300, 9, 'auto', 'rampage', 100.0, 130.0, 'Rampage',
   'C:/clips/r.mp4', NULL, 4567, 'ready', NULL, 1700000700000, 1, 1700000699000)`)
}

type schemaSnapshot struct {
	matchColumns, matches, markers, pauses, clips [][]any
}

func snapshotSchema(t *testing.T, db *sql.DB) schemaSnapshot {
	t.Helper()
	return schemaSnapshot{
		matchColumns: rows(t, db, "PRAGMA table_info(matches)"),
		matches:      rows(t, db, "SELECT * FROM matches ORDER BY id"),
		markers:      rows(t, db, "SELECT * FROM markers ORDER BY id"),
		pauses:       rows(t, db, "SELECT * FROM pauses ORDER BY id"),
		clips:        rows(t, db, "SELECT * FROM clips ORDER BY id"),
	}
}

// V7 rebuilds matches to shed the UNIQUE on dota_match_id. Every row must survive with its id and
// values, the column layout must carry over, and no child row may be lost to the DROP TABLE.
func TestV7RebuildKeepsEveryMatchIDAndChildRow(t *testing.T) {
	s := openUnmigrated(t, filepath.Join(t.TempDir(), "test.sqlite"))
	if err := s.migrateTo(ctx, 6, shippedScripts()); err != nil {
		t.Fatal(err)
	}
	seedV6MatchesWithChildren(t, s.writer)

	before := snapshotSchema(t, s.writer)
	if len(before.matches) != 3 || len(before.markers) != 3 || len(before.pauses) != 2 || len(before.clips) != 1 {
		t.Fatalf("seed = %d matches, %d markers, %d pauses, %d clips", len(before.matches), len(before.markers), len(before.pauses), len(before.clips))
	}

	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	after := snapshotSchema(t, s.writer)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("the rebuild changed the data\nbefore: %v\nafter:  %v", before, after)
	}
	if got := queryInt(t, s.writer, "PRAGMA user_version"); got != 7 {
		t.Fatalf("user_version = %d, want 7", got)
	}
}

// The children reference matches by name, so after the rename they must bind to the rebuilt table
// with ON DELETE CASCADE intact.
func TestChildForeignKeysStillCascadeIntoTheRebuiltMatchesTable(t *testing.T) {
	s := openUnmigrated(t, filepath.Join(t.TempDir(), "test.sqlite"))
	if err := s.migrateTo(ctx, 6, shippedScripts()); err != nil {
		t.Fatal(err)
	}
	seedV6MatchesWithChildren(t, s.writer)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	exec(t, s.writer, "DELETE FROM matches WHERE id = 9")

	for query, want := range map[string]int{
		"SELECT COUNT(*) FROM markers WHERE match_id = 9":      0,
		"SELECT COUNT(*) FROM pauses WHERE match_id = 9":       0,
		"SELECT COUNT(*) FROM clips WHERE parent_match_id = 9": 0,
		"SELECT COUNT(*) FROM markers WHERE match_id = 5":      2,
		"SELECT COUNT(*) FROM pauses WHERE match_id = 5":       1,
	} {
		if got := queryInt(t, s.writer, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
}

// The point of V7: a split match has several recordings, and every part keeps the match id.
func TestSeveralRecordingsCanShareOneDotaMatchIDAfterV7(t *testing.T) {
	s := openUnmigrated(t, filepath.Join(t.TempDir(), "test.sqlite"))
	if err := s.migrateTo(ctx, 6, shippedScripts()); err != nil {
		t.Fatal(err)
	}
	const insertPart = "INSERT INTO matches (dota_match_id, record_kind, created_at) VALUES (8100000333, 'match', 1)"
	exec(t, s.writer, insertPart)
	if _, err := s.writer.ExecContext(ctx, insertPart); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("precondition: V6 must still enforce the UNIQUE, got %v", err)
	}

	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	exec(t, s.writer, insertPart)
	exec(t, s.writer, insertPart)
	if got := queryInt(t, s.writer, "SELECT COUNT(*) FROM matches WHERE dota_match_id = 8100000333"); got != 3 {
		t.Fatalf("rows = %d, want 3", got)
	}
}

// The UNIQUE's implicit autoindex goes away with the rebuild, so V7 replaces it with a plain index.
func TestV7IndexesDotaMatchIDWithoutUniqueness(t *testing.T) {
	s := openMigratedForTest(t)

	indexes := rows(t, s.writer, `SELECT name, "unique" FROM pragma_index_list('matches')`)
	want := [][]any{{"idx_matches_dota_match_id", int64(0)}}
	if !reflect.DeepEqual(indexes, want) {
		t.Fatalf("indexes = %v, want %v", indexes, want)
	}
	columns := rows(t, s.writer, "SELECT name FROM pragma_index_info('idx_matches_dota_match_id')")
	if !reflect.DeepEqual(columns, [][]any{{"dota_match_id"}}) {
		t.Fatalf("index columns = %v", columns)
	}
}

// Reopening a current database applies nothing and backs nothing up, which is what makes a 0.1.x
// database open untouched at cut-over: its user_version is already the latest.
func TestCurrentDatabaseOpensUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.sqlite")
	s := openUnmigrated(t, path)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	seedV7 := "INSERT INTO matches (id, created_at) VALUES (1, 1)"
	exec(t, s.writer, seedV7)
	before := snapshotSchema(t, s.writer)
	already := len(backups(t, dir, ""))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openUnmigrated(t, path)
	if err := reopened.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	if got := len(backups(t, dir, "")); got != already {
		t.Errorf("backups = %d, want %d: a current database must not be backed up again", got, already)
	}
	if !reflect.DeepEqual(snapshotSchema(t, reopened.writer), before) {
		t.Error("reopening a current database changed it")
	}
	if !reopened.Ready() {
		t.Error("the store isn't ready")
	}
}

func TestSplitStatementsIgnoresCommentsAndKeepsMultiLineStatements(t *testing.T) {
	got := splitStatements("-- a comment\r\nCREATE TABLE a (\n  id INTEGER -- trailing\n);\n\nPRAGMA user_version = 1;\nDROP TABLE b")
	want := []string{"CREATE TABLE a (\n  id INTEGER -- trailing\n)", "PRAGMA user_version = 1", "DROP TABLE b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
