package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Under WAL a deferred transaction that reads and then writes fails at once with
// SQLITE_BUSY_SNAPSHOT when any commit lands in between, and SQLite skips the busy handler there. So
// every transaction on the writer handle has to take the write lock at BEGIN, where busy_timeout does
// apply. A second connection with no patience shows whether it did.
func TestWriterTransactionsTakeTheWriteLockAtBegin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.sqlite")
	s := openUnmigrated(t, path)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open(driverName, path+"?_busy_timeout=0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	const write = "INSERT INTO matches (created_at) VALUES (1)"
	if _, err := other.ExecContext(ctx, write); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("write during an open transaction: err = %v, want the database locked", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := other.ExecContext(ctx, write); err != nil {
		t.Fatalf("write after the transaction ended: %v", err)
	}
}

func TestPragmasReachEveryHandle(t *testing.T) {
	s := openMigratedForTest(t)

	var mode string
	if err := s.writer.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
	for name, db := range map[string]*sql.DB{"writer": s.writer, "reader": s.reader} {
		if got := queryInt(t, db, "PRAGMA busy_timeout"); got != busyTimeoutMS {
			t.Errorf("%s busy_timeout = %d, want %d", name, got, busyTimeoutMS)
		}
		if got := queryInt(t, db, "PRAGMA foreign_keys"); got != 1 {
			t.Errorf("%s foreign_keys = %d, want 1", name, got)
		}
	}
	if got := queryInt(t, s.writer, "PRAGMA synchronous"); got != 1 {
		t.Errorf("synchronous = %d, want 1 (NORMAL)", got)
	}
	if got := s.writer.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("writer MaxOpenConnections = %d, want 1", got)
	}
}

func TestReaderHandleRefusesWrites(t *testing.T) {
	s := openMigratedForTest(t)

	_, err := s.reader.ExecContext(ctx, "INSERT INTO matches (created_at) VALUES (1)")
	if err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Fatalf("err = %v, want a readonly failure", err)
	}
}

func TestInTxCommitsWhenTheFunctionSucceeds(t *testing.T) {
	s := openMigratedForTest(t)

	var id int64
	err := s.InTx(ctx, func(tx *Tx) error {
		var err error
		id, err = tx.InsertMatch(ctx, NewMatch{Hero: "puck", CreatedAt: 1})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	match, err := s.FindMatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if match.Hero != "puck" {
		t.Fatalf("hero = %q", match.Hero)
	}
}

func TestInTxRollsBackWhenTheFunctionFails(t *testing.T) {
	s := openMigratedForTest(t)
	boom := errors.New("boom")

	err := s.InTx(ctx, func(tx *Tx) error {
		if _, err := tx.InsertMatch(ctx, NewMatch{Hero: "puck", CreatedAt: 1}); err != nil {
			return err
		}
		return boom
	})

	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if got := queryInt(t, s.writer, "SELECT COUNT(*) FROM matches"); got != 0 {
		t.Fatalf("matches = %d, want the insert rolled back", got)
	}
}

// A child write failing inside the transaction must not leave its parent row behind.
func TestInTxRollsBackAParentWhenAChildWriteFails(t *testing.T) {
	s := openMigratedForTest(t)

	err := s.InTx(ctx, func(tx *Tx) error {
		if _, err := tx.InsertMatch(ctx, NewMatch{Hero: "puck", CreatedAt: 1}); err != nil {
			return err
		}
		_, err := tx.InsertMarker(ctx, 999, "kill", 1.0, nil, "", "gsi")
		return err
	})

	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("err = %v, want a FOREIGN KEY failure", err)
	}
	if got := queryInt(t, s.writer, "SELECT COUNT(*) FROM matches"); got != 0 {
		t.Fatalf("matches = %d, want the parent rolled back", got)
	}
}

func TestOpenCreatesTheParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not", "yet", "there.sqlite")
	s, err := Open(path, quietLog())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
}
