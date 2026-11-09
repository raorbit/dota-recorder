// Package store is the app's SQLite database: two handles on one file, the forward-only schema
// migrations and the repositories the core reads and writes through.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // registers the database/sql driver
)

const (
	driverName = "sqlite"

	busyTimeoutMS = 5000

	// The reader handle is for occasional queries, so it stays small and lets idle connections go.
	maxReaders         = 4
	maxIdleReaders     = 1
	readerConnIdleTime = time.Minute
)

// ErrNotFound is returned by the single-row lookups.
var ErrNotFound = errors.New("not found")

// Store holds the two handles. The writer is one connection, so writes queue in this process rather
// than meeting as SQLITE_BUSY, and its transactions begin immediate: every transaction here reads
// and then writes, and under WAL a deferred one fails at once with SQLITE_BUSY_SNAPSHOT if any commit
// lands in between, because SQLite skips the busy handler there. Taking the lock at BEGIN is where
// busy_timeout does apply.
type Store struct {
	path   string
	log    *slog.Logger
	writer *sql.DB
	reader *sql.DB

	schemaVersion atomic.Int64
	migrated      atomic.Bool
}

// Open opens the database at path, creating it and its directory if needed. The schema isn't touched
// until Migrate.
func Open(path string, logger *slog.Logger) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create the data directory: %w", err)
	}

	busy := "_busy_timeout=" + strconv.Itoa(busyTimeoutMS)
	writer, err := sql.Open(driverName, path+"?"+busy+"&_journal_mode=WAL&_synchronous=NORMAL&_foreign_keys=1&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("open the writer handle: %w", err)
	}
	writer.SetMaxOpenConns(1)
	// Connect now: this is what puts a new file into WAL mode, before any reader looks at it.
	if err := writer.Ping(); err != nil {
		writer.Close()
		return nil, fmt.Errorf("connect the writer handle: %w", err)
	}

	reader, err := sql.Open(driverName, path+"?"+busy+"&_foreign_keys=1&_query_only=1")
	if err != nil {
		writer.Close()
		return nil, fmt.Errorf("open the reader handle: %w", err)
	}
	reader.SetMaxOpenConns(maxReaders)
	reader.SetMaxIdleConns(maxIdleReaders)
	reader.SetConnMaxIdleTime(readerConnIdleTime)

	return &Store{path: path, log: logger, writer: writer, reader: reader}, nil
}

// OpenMigrated opens the database and brings its schema up to date.
func OpenMigrated(ctx context.Context, path string, logger *slog.Logger) (*Store, error) {
	s, err := Open(path, logger)
	if err != nil {
		return nil, err
	}
	if err := s.Migrate(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close closes both handles.
func (s *Store) Close() error {
	return errors.Join(s.reader.Close(), s.writer.Close())
}

// dbtx is what a repository query needs: a handle, a connection or a transaction.
type dbtx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Tx is a transaction on the writer handle, offering the writes that take part in one.
type Tx struct {
	tx *sql.Tx
}

// InTx runs fn in one transaction on the writer handle, committing when it returns nil and rolling
// back otherwise. fn must do all its writes through the Tx: the writer handle has one connection, so
// a write through the Store from inside fn would wait on the transaction forever.
func (s *Store) InTx(ctx context.Context, fn func(*Tx) error) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin a transaction: %w", err)
	}
	// After a commit this reports sql.ErrTxDone and does nothing.
	defer tx.Rollback()

	if err := fn(&Tx{tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

func nullableInt(v *int) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*v), Valid: true}
}

func nullableInt64(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

func intOrNil(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

func int64OrNil(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}
