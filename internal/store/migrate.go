package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// shippedScriptNames lists the migrations in version order: a script's position is its version.
var shippedScriptNames = []string{
	"V1__init.sql",
	"V2__enrich_retry.sql",
	"V3__recording_journal.sql",
	"V4__clips.sql",
	"V5__clip_starred.sql",
	"V6__clip_generation_started.sql",
	"V7__matches_dota_match_id_not_unique.sql",
}

// LatestVersion is the schema version this build migrates to.
var LatestVersion = len(shippedScriptNames)

// script is one migration. Keeping the SQL as a value lets a test run a script built to break the
// runner's guarantees.
type script struct {
	name string
	sql  string
}

func shippedScripts() []script {
	scripts := make([]script, len(shippedScriptNames))
	for i, name := range shippedScriptNames {
		body, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			panic(err) // embedded at build time, so this is a broken build
		}
		scripts[i] = script{name: name, sql: string(body)}
	}
	return scripts
}

// Migrate brings the schema to LatestVersion. Migrations are forward-only and keyed on PRAGMA
// user_version, so a database that is already current is left untouched: that is what lets a 0.1.x
// database open as it is at cut-over.
func (s *Store) Migrate(ctx context.Context) error {
	return s.migrateTo(ctx, LatestVersion, shippedScripts())
}

// Ready reports whether the migrations completed.
func (s *Store) Ready() bool {
	return s.schemaReady(LatestVersion)
}

func (s *Store) schemaReady(target int) bool {
	return s.migrated.Load() && s.schemaVersion.Load() >= int64(target)
}

// SchemaVersion returns the latest applied version.
func (s *Store) SchemaVersion() int {
	return int(s.schemaVersion.Load())
}

// migrateTo applies every pending script up to target, on the writer handle's one connection. A
// lower target exists so a test can stage a database at an older schema through the real scripts.
func (s *Store) migrateTo(ctx context.Context, target int, scripts []script) error {
	conn, err := s.writer.Conn(ctx)
	if err != nil {
		return fmt.Errorf("get the writer connection: %w", err)
	}
	defer conn.Close()

	version, err := readUserVersion(ctx, conn)
	if err != nil {
		return err
	}
	s.schemaVersion.Store(int64(version))
	s.migrated.Store(false)

	if version >= target {
		s.migrated.Store(true)
		s.log.Info("store: schema up to date", "user_version", version)
		return nil
	}

	if err := s.backup(ctx, conn, version); err != nil {
		return err
	}
	for next := version + 1; next <= target; next++ {
		if err := s.applyScript(ctx, conn, scripts[next-1], next); err != nil {
			return err
		}
		s.schemaVersion.Store(int64(next))
	}
	s.migrated.Store(true)
	s.log.Info("store: migration complete", "user_version", target)
	return nil
}

func readUserVersion(ctx context.Context, conn *sql.Conn) (int, error) {
	var version int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	return version, nil
}

// backup copies the database aside before a migration: the safety net for what a rollback can't
// undo, such as a script that commits but is wrong. A checkpoint first folds the WAL into the main
// file, so the copy includes recent commits. A fresh database has nothing worth keeping.
func (s *Store) backup(ctx context.Context, conn *sql.Conn, fromVersion int) error {
	info, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() == 0) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat the database before migrating: %w", err)
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("checkpoint before the pre-migration backup: %w", err)
	}
	stamp := time.Now().Format("20060102-150405")
	bak := fmt.Sprintf("%s.v%d.%s.bak", s.path, fromVersion, stamp)
	if err := copyFile(s.path, bak); err != nil {
		return fmt.Errorf("pre-migration backup of %s: %w", s.path, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := copySidecarIfPresent(s.path+suffix, bak+suffix); err != nil {
			return fmt.Errorf("pre-migration backup of %s%s: %w", s.path, suffix, err)
		}
	}
	s.log.Info("store: backed up the database before migrating", "backup", bak)
	return nil
}

func copySidecarIfPresent(source, target string) error {
	info, err := os.Stat(source)
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	return copyFile(source, target)
}

// copyFile refuses to overwrite: a backup that already exists is someone's only copy of that state.
func copyFile(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// applyScript runs one script under SQLite's documented procedure for altering a table. A table
// rebuild's DROP TABLE performs an implicit DELETE, which with foreign keys on fires every child's
// ON DELETE CASCADE. So foreign keys go off, outside the transaction because the pragma is a silent
// no-op inside one; the script runs in one transaction; foreign_key_check then stands in for the
// enforcement that was off; and whatever happened, foreign keys come back on before the connection
// is used for anything else.
func (s *Store) applyScript(ctx context.Context, conn *sql.Conn, sc script, version int) (err error) {
	if err := setForeignKeys(ctx, conn, false); err != nil {
		return err
	}
	defer func() {
		if restoreErr := setForeignKeys(ctx, conn, true); restoreErr != nil {
			err = errors.Join(err, restoreErr)
		}
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration V%d: %w", version, err)
	}
	defer tx.Rollback()

	preexisting, err := foreignKeyViolations(ctx, tx)
	if err != nil {
		return err
	}
	if len(preexisting) > 0 {
		// Failing on these would roll the migration back on every boot, for damage it didn't cause.
		s.log.Warn("store: foreign-key violations predate this migration, leaving them as they are",
			"version", version, "count", len(preexisting), "first", preexisting[0])
	}

	for _, statement := range splitStatements(sc.sql) {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migration V%d (%s): %w", version, sc.name, err)
		}
	}

	after, err := foreignKeyViolations(ctx, tx)
	if err != nil {
		return err
	}
	if introduced := without(after, preexisting); len(introduced) > 0 {
		return fmt.Errorf("migration V%d rolled back: PRAGMA foreign_key_check found %d new violation(s), first: %s",
			version, len(introduced), introduced[0])
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration V%d: %w", version, err)
	}
	s.log.Info("store: applied migration", "version", version)
	return nil
}

// setForeignKeys sets the pragma and reads it back, because the pragma fails silently inside a
// transaction and being wrong either way is unsafe: still on and a rebuild deletes every child row,
// still off and later deletes stop cascading.
func setForeignKeys(ctx context.Context, conn *sql.Conn, on bool) error {
	statement, want := "PRAGMA foreign_keys = OFF", 0
	if on {
		statement, want = "PRAGMA foreign_keys = ON", 1
	}
	if _, err := conn.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("%s: %w", statement, err)
	}
	var actual int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&actual); err != nil {
		return fmt.Errorf("read foreign_keys: %w", err)
	}
	if actual != want {
		return fmt.Errorf("PRAGMA foreign_keys reads %d after %q; refusing to continue with enforcement in the wrong state", actual, statement)
	}
	return nil
}

// foreignKeyViolations returns every row PRAGMA foreign_key_check reports, as text that identifies
// the violation across a script: the child row and which of its foreign keys dangles.
func foreignKeyViolations(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return nil, fmt.Errorf("foreign_key_check: %w", err)
	}
	defer rows.Close()

	var violations []string
	for rows.Next() {
		var child, parent string
		var rowid sql.NullInt64
		var fk int
		if err := rows.Scan(&child, &rowid, &parent, &fk); err != nil {
			return nil, fmt.Errorf("foreign_key_check: %w", err)
		}
		violations = append(violations, fmt.Sprintf("%s rowid %d -> missing %s (fk %d)", child, rowid.Int64, parent, fk))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("foreign_key_check: %w", err)
	}
	return violations, nil
}

func without(all, known []string) []string {
	seen := make(map[string]struct{}, len(known))
	for _, entry := range known {
		seen[entry] = struct{}{}
	}
	var out []string
	for _, entry := range all {
		if _, ok := seen[entry]; !ok {
			out = append(out, entry)
		}
	}
	return out
}

// splitStatements splits a migration script on the semicolon that ends a line, dropping full-line
// comments. The scripts are hand-authored and keep semicolons out of string literals, so this is safe.
func splitStatements(script string) []string {
	var statements []string
	var current strings.Builder
	for line := range strings.Lines(script) {
		line = strings.TrimRight(line, "\r\n")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		current.WriteString(line)
		current.WriteByte('\n')
		if strings.HasSuffix(trimmed, ";") {
			statement := strings.TrimSpace(current.String())
			statement = strings.TrimSpace(statement[:len(statement)-1])
			if statement != "" {
				statements = append(statements, statement)
			}
			current.Reset()
		}
	}
	if tail := strings.TrimSpace(current.String()); tail != "" {
		statements = append(statements, tail)
	}
	return statements
}
