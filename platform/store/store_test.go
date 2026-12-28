package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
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

func explainPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan explain row: %v", err)
		}
		lines = append(lines, detail)
	}
	return strings.Join(lines, "\n")
}

func TestCacheSizeShrinkMemoryAndIndexedQueryPlans(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "perf.db")
	st, err := Open(ctx, OpenOptions{Path: dbPath})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	w, err := st.WriterDB()
	if err != nil {
		t.Fatalf("WriterDB: %v", err)
	}
	r, err := st.ReaderDB()
	if err != nil {
		t.Fatalf("ReaderDB: %v", err)
	}

	var writerCache, readerCache int
	if err := w.QueryRowContext(ctx, "PRAGMA cache_size;").Scan(&writerCache); err != nil {
		t.Fatalf("writer cache_size: %v", err)
	}
	if err := r.QueryRowContext(ctx, "PRAGMA cache_size;").Scan(&readerCache); err != nil {
		t.Fatalf("reader cache_size: %v", err)
	}
	if writerCache != -4096 || readerCache != -2048 {
		t.Fatalf("cache_size writer=%d reader=%d, want -4096/-2048", writerCache, readerCache)
	}

	if err := st.ShrinkMemory(ctx); err != nil {
		t.Fatalf("ShrinkMemory: %v", err)
	}

	for _, idx := range []string{
		"idx_chat_items_active_lifecycle",
		"idx_chat_items_producer_agent",
		"idx_chat_items_sequence_item",
		"idx_chat_sessions_open_updated",
	} {
		if _, err := w.ExecContext(ctx, "DROP INDEX IF EXISTS "+idx); err != nil {
			t.Fatalf("drop %s: %v", idx, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := st.ShrinkMemory(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("ShrinkMemory closed = %v, want ErrClosed", err)
	}

	st2, err := Open(ctx, OpenOptions{Path: dbPath})
	if err != nil {
		t.Fatalf("re-Open v1 db: %v", err)
	}
	defer func() { _ = st2.Close() }()
	ver, err := st2.SchemaVersion(ctx)
	if err != nil || ver != 1 {
		t.Fatalf("SchemaVersion = (%d, %v), want (1, nil)", ver, err)
	}
	r2, err := st2.ReaderDB()
	if err != nil {
		t.Fatalf("ReaderDB(2): %v", err)
	}

	p1 := explainPlan(t, r2, `
		SELECT 1 FROM chat_items ci
		WHERE ci.session_id = ? AND ci.epoch = ? AND ci.lifecycle_state IN ('running', 'pending')`,
		"s1", "ep1",
	)
	if !strings.Contains(p1, "idx_chat_items_active_lifecycle") || strings.Contains(p1, "SCAN") {
		t.Fatalf("active_lifecycle plan did not use partial index:\n%s", p1)
	}

	p2 := explainPlan(t, r2, `
		SELECT producer_agent_id, COALESCE(producer_parent_ref, ''), sequence, ordinal, item_id, lifecycle_state
		FROM chat_items
		WHERE session_id = ? AND epoch = ?
		  AND producer_agent_id IS NOT NULL AND producer_agent_id <> ''
		UNION ALL
		SELECT '', producer_parent_ref, sequence, ordinal, item_id, lifecycle_state
		FROM chat_items
		WHERE session_id = ? AND epoch = ?
		  AND producer_parent_ref IS NOT NULL AND producer_parent_ref <> ''
		  AND (producer_agent_id IS NULL OR producer_agent_id = '')`,
		"s1", "ep1", "s1", "ep1",
	)
	if !strings.Contains(p2, "idx_chat_items_producer_agent") ||
		!strings.Contains(p2, "idx_chat_items_producer_parent") ||
		strings.Contains(p2, "SCAN") {
		t.Fatalf("subagent roster plan did not use partial indexes:\n%s", p2)
	}

	p3 := explainPlan(t, r2, `
		SELECT item_id FROM chat_items
		WHERE session_id = ? AND epoch = ?
		ORDER BY sequence DESC, ordinal DESC, item_id DESC`,
		"s1", "ep1",
	)
	if !strings.Contains(p3, "idx_chat_items_sequence_item") || strings.Contains(p3, "TEMP B-TREE") {
		t.Fatalf("paginated window plan used temp b-tree or wrong index:\n%s", p3)
	}

	p4 := explainPlan(t, r2, `
		SELECT id FROM chat_sessions
		WHERE closed_at IS NULL
		ORDER BY updated_at DESC, id ASC LIMIT 100`,
	)
	if !strings.Contains(p4, "idx_chat_sessions_open_updated") ||
		strings.Contains(p4, "SCAN") || strings.Contains(p4, "TEMP B-TREE") {
		t.Fatalf("ListSessions plan scanned or used temp b-tree:\n%s", p4)
	}
}
