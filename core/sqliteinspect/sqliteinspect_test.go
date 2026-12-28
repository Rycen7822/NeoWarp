package sqliteinspect

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func seedTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "sample.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	stmts := []string{
		`CREATE TABLE metrics (id INTEGER PRIMARY KEY, day TEXT NOT NULL, latency REAL);`,
		`INSERT INTO metrics (day, latency) VALUES ('2026-02-01', 14.2), ('2026-02-02', 11.8), ('2026-02-03', 16.5);`,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT);`,
		`INSERT INTO notes (body) VALUES ('hello');`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	_ = db.Close()
	return dbPath
}

func TestInspectReadOnlyAndErrors(t *testing.T) {
	dbPath := seedTestDB(t)
	before, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}

	snap, err := Inspect(context.Background(), dbPath, "metrics", 2)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if len(snap.Tables) != 2 || snap.ActiveTable != "metrics" || len(snap.Schema) != 3 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.Data == nil || len(snap.Data.Rows) != 2 || snap.Data.TotalRows != 3 || !snap.Data.Truncated {
		t.Fatalf("unexpected row cap: %+v", snap.Data)
	}

	after, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db after: %v", err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("read-only Inspect must not modify database file")
	}

	if _, err := Inspect(context.Background(), dbPath, "nonexistent", 10); !errors.Is(err, ErrTableNotFound) {
		t.Fatalf("missing table err = %v, want ErrTableNotFound", err)
	}
	if _, err := Inspect(context.Background(), filepath.Join(t.TempDir(), "missing.db"), "", 10); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("missing path err = %v, want ErrInvalidPath", err)
	}
}

func TestQueryROReadOnlyEnforcement(t *testing.T) {
	dbPath := seedTestDB(t)
	res, err := QueryRO(context.Background(), dbPath, "SELECT id, latency FROM metrics ORDER BY id ASC", 2, 1500)
	if err != nil {
		t.Fatalf("QueryRO: %v", err)
	}
	if res.RowCount != 2 || !res.Truncated || len(res.Columns) != 2 {
		t.Fatalf("unexpected query result: %+v", res)
	}
	if _, err := QueryRO(context.Background(), dbPath, "DELETE FROM metrics", 10, 1500); !errors.Is(err, ErrReadOnlySQLViolation) {
		t.Fatalf("write query err = %v, want ErrReadOnlySQLViolation", err)
	}
}
