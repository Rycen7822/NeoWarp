package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), OpenOptions{
		Path: filepath.Join(t.TempDir(), "automation.db"),
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("store.Close: %v", closeErr)
		}
	})
	return st
}

func TestOpenConfiguresWALPragmasAndPools(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	ver, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if ver != migrations.LatestVersion {
		t.Fatalf("SchemaVersion = %d, want %d", ver, migrations.LatestVersion)
	}

	p, err := st.Pragmas(ctx)
	if err != nil {
		t.Fatalf("Pragmas: %v", err)
	}
	if !strings.EqualFold(p.JournalMode, "wal") {
		t.Errorf("journal_mode = %q, want wal", p.JournalMode)
	}
	if p.BusyTimeout != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", p.BusyTimeout)
	}
	if p.ForeignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", p.ForeignKeys)
	}
	if p.Synchronous != 1 {
		t.Errorf("synchronous = %d, want 1 (NORMAL)", p.Synchronous)
	}
	if p.AutoVacuum != 2 {
		t.Errorf("auto_vacuum = %d, want 2 (INCREMENTAL)", p.AutoVacuum)
	}
	if p.ReaderROOnly != 1 {
		t.Errorf("reader query_only = %d, want 1", p.ReaderROOnly)
	}

	writer, err := st.WriterDB()
	if err != nil || writer == nil {
		t.Fatalf("WriterDB = (%v, %v)", writer, err)
	}
	reader, err := st.ReaderDB()
	if err != nil || reader == nil {
		t.Fatalf("ReaderDB = (%v, %v)", reader, err)
	}

	if _, err := reader.ExecContext(
		ctx,
		`INSERT INTO projects (id, display_name, kind, created_at, updated_at)
		 VALUES ('ro-fail', 'RO', 'git', '2026-12-21T00:00:00Z', '2026-12-21T00:00:00Z')`,
	); err == nil {
		t.Fatal("expected read-only pool to reject INSERT, got nil error")
	}

	unicodePath := filepath.Join(t.TempDir(), "sub dir 中文", "automation.db")
	st2, err := Open(ctx, OpenOptions{Path: unicodePath})
	if err != nil {
		t.Fatalf("Open unicode/space path: %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatalf("Close unicode/space store: %v", err)
	}
}

func TestOpenRejectsFutureSchemaVersion(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "future.db")

	st, err := Open(ctx, OpenOptions{Path: dbPath})
	if err != nil {
		t.Fatalf("Open initial: %v", err)
	}
	if _, err := st.writer.ExecContext(ctx, `PRAGMA user_version = 999;`); err != nil {
		t.Fatalf("set future user_version: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close initial: %v", err)
	}

	_, err = Open(ctx, OpenOptions{Path: dbPath})
	if !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("Open future schema err = %v, want ErrUnsupportedSchemaVersion", err)
	}
	if !errors.Is(err, migrations.ErrUnknownSchemaVersion) {
		t.Fatalf("Open future schema err = %v, want migrations.ErrUnknownSchemaVersion", err)
	}

	rawDB, err := sql.Open("sqlite", buildSQLiteURI(dbPath, true, 5000))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer rawDB.Close()
	var userVer int
	if err := rawDB.QueryRow(`PRAGMA user_version;`).Scan(&userVer); err != nil {
		t.Fatalf("query user_version: %v", err)
	}
	if userVer != 999 {
		t.Fatalf("user_version = %d, want 999", userVer)
	}
}

func TestOpenExistingLegacyV6DatabaseIdempotently(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy_v6.db")

	st, err := Open(ctx, OpenOptions{Path: dbPath})
	if err != nil {
		t.Fatalf("Open seed: %v", err)
	}
	if _, err := st.writer.ExecContext(ctx, `
		CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			checksum TEXT NOT NULL,
			applied_at TEXT NOT NULL
		);
		INSERT INTO schema_migrations (version, name, checksum, applied_at)
		VALUES (6, '0006_projects_workspaces.sql', 'legacy-checksum', '2026-12-20T00:00:00Z');
		INSERT INTO chat_sessions (id, workspace_dir, provider_kind, created_at, updated_at, workspace_id, env_id)
		VALUES ('legacy-s1', 'D:\dev\NeoWarp', 'codex', '2026-12-20T00:00:00Z', '2026-12-20T00:00:00Z', 'ws-1', 'local');
		PRAGMA user_version = 0;
	`); err != nil {
		t.Fatalf("seed legacy v6 state: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close seed: %v", err)
	}

	reopened, err := Open(ctx, OpenOptions{Path: dbPath})
	if err != nil {
		t.Fatalf("reopen legacy v6 db: %v", err)
	}
	defer reopened.Close()

	ver, err := reopened.SchemaVersion(ctx)
	if err != nil || ver != migrations.LatestVersion {
		t.Fatalf("reopened SchemaVersion = (%d, %v), want %d", ver, err, migrations.LatestVersion)
	}
	reader, err := reopened.ReaderDB()
	if err != nil {
		t.Fatalf("ReaderDB: %v", err)
	}
	var gotWS string
	if err := reader.QueryRowContext(ctx, `SELECT workspace_id FROM chat_sessions WHERE id = 'legacy-s1'`).Scan(&gotWS); err != nil {
		t.Fatalf("query preserved chat_session: %v", err)
	}
	if gotWS != "ws-1" {
		t.Fatalf("preserved workspace_id = %q, want ws-1", gotWS)
	}
}

func TestCheckpointReleaseWriterLockAndClosedStoreErrors(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "release-db")
	st, err := Open(ctx, OpenOptions{Path: filepath.Join(dir, "automation.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	w, err := st.WriterDB()
	if err != nil {
		t.Fatalf("WriterDB: %v", err)
	}
	if _, err := w.ExecContext(
		ctx,
		`INSERT INTO runtime_environments (id, kind, label, created_at, updated_at)
		 VALUES ('local', 'local', 'Local', '2026-12-21T00:00:00Z', '2026-12-21T00:00:00Z')`,
	); err != nil {
		t.Fatalf("insert row: %v", err)
	}

	cp, err := st.CheckpointTruncate(ctx)
	if err != nil || cp.Busy != 0 {
		t.Fatalf("CheckpointTruncate = (%+v, %v), want busy=0", cp, err)
	}
	if err := st.ReleaseWriterLock(); err != nil {
		t.Fatalf("ReleaseWriterLock(1): %v", err)
	}
	if err := st.ReleaseWriterLock(); err != nil {
		t.Fatalf("ReleaseWriterLock(2) should be idempotent: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close after ReleaseWriterLock should be idempotent: %v", err)
	}
	if _, err := st.WriterDB(); !errors.Is(err, ErrClosed) {
		t.Fatalf("WriterDB on closed store = %v, want ErrClosed", err)
	}
	if _, err := st.ReaderDB(); !errors.Is(err, ErrClosed) {
		t.Fatalf("ReaderDB on closed store = %v, want ErrClosed", err)
	}
	if _, err := st.SchemaVersion(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("SchemaVersion on closed store = %v, want ErrClosed", err)
	}
	if _, err := st.CheckpointTruncate(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("CheckpointTruncate on closed store = %v, want ErrClosed", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("os.RemoveAll after ReleaseWriterLock failed (leaked handles?): %v", err)
	}
}
