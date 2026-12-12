package store_test

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestSQLiteWALAndForeignKeysSmoke(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "neowarp_smoke.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close sqlite db: %v", closeErr)
		}
	}()

	// Match NeoWarp single-writer connection policy (§9.2).
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
	}
	for _, stmt := range pragmas {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}

	var sqliteVersion string
	if err := db.QueryRow("SELECT sqlite_version();").Scan(&sqliteVersion); err != nil {
		t.Fatalf("query sqlite_version(): %v", err)
	}
	if sqliteVersion == "" {
		t.Fatal("expected non-empty sqlite_version()")
	}
	t.Logf("sqlite_version() = %s", sqliteVersion)

	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if strings.ToLower(journalMode) != "wal" {
		t.Fatalf("journal_mode = %q, want %q", journalMode, "wal")
	}

	var fkEnabled int
	if err := db.QueryRow("PRAGMA foreign_keys;").Scan(&fkEnabled); err != nil {
		t.Fatalf("query foreign_keys: %v", err)
	}
	if fkEnabled != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fkEnabled)
	}

	schema := `
		CREATE TABLE goals (id TEXT PRIMARY KEY);
		CREATE TABLE tasks (
			id TEXT PRIMARY KEY,
			goal_id TEXT NOT NULL REFERENCES goals(id)
		);
	`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("create smoke schema: %v", err)
	}

	if _, err := db.Exec("INSERT INTO tasks(id, goal_id) VALUES ('t1', 'missing-goal');"); err == nil {
		t.Fatal("expected foreign key violation when inserting orphan task, got nil error")
	}

	if _, err := db.Exec("INSERT INTO goals(id) VALUES ('g1');"); err != nil {
		t.Fatalf("insert goal: %v", err)
	}
	if _, err := db.Exec("INSERT INTO tasks(id, goal_id) VALUES ('t1', 'g1');"); err != nil {
		t.Fatalf("insert valid task: %v", err)
	}

	var gotGoal string
	if err := db.QueryRow("SELECT goal_id FROM tasks WHERE id = 't1';").Scan(&gotGoal); err != nil {
		t.Fatalf("select task: %v", err)
	}
	if gotGoal != "g1" {
		t.Fatalf("task goal_id = %q, want %q", gotGoal, "g1")
	}

	var busy, logFrames, checkpointed int
	if err := db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &checkpointed); err != nil {
		t.Fatalf("wal_checkpoint(TRUNCATE): %v", err)
	}
	t.Logf("wal_checkpoint(TRUNCATE): busy=%d log=%d checkpointed=%d", busy, logFrames, checkpointed)
}
