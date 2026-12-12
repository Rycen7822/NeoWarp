package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

func openTestStore(t *testing.T, opts ...func(*OpenOptions)) *Store {
	t.Helper()
	cfg := OpenOptions{
		Path: filepath.Join(t.TempDir(), "automation.db"),
		DiskSpaceChecker: func(string) (uint64, error) {
			return 10 << 30, nil // 10 GiB available
		},
	}
	for _, fn := range opts {
		fn(&cfg)
	}
	st, err := Open(context.Background(), cfg)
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

func TestOpenConfiguresWALPragmasAndReadOnlyPool(t *testing.T) {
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
	if p.Synchronous != 2 {
		t.Errorf("synchronous = %d, want 2 (FULL)", p.Synchronous)
	}
	if p.AutoVacuum != 2 {
		t.Errorf("auto_vacuum = %d, want 2 (INCREMENTAL)", p.AutoVacuum)
	}
	if p.ReaderROOnly != 1 {
		t.Errorf("reader query_only = %d, want 1", p.ReaderROOnly)
	}

	// Verify read-only pool rejects write statements.
	if _, err := st.reader.ExecContext(
		ctx,
		`INSERT INTO goals (goal_id, workspace_id, title, state, created_at, updated_at)
		 VALUES ('ro-fail', 'ws-1', 'nope', 'active', '2026-12-12T00:00:00Z', '2026-12-12T00:00:00Z')`,
	); err == nil {
		t.Fatal("expected read-only pool to reject INSERT, got nil error")
	}

	// Verify paths with spaces and non-ASCII characters work cleanly with SQLite URIs.
	unicodePath := filepath.Join(t.TempDir(), "sub dir 中文", "automation.db")
	st2, err := Open(ctx, OpenOptions{
		Path:             unicodePath,
		DisableDiskGuard: true,
	})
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

	st, err := Open(ctx, OpenOptions{Path: dbPath, DisableDiskGuard: true})
	if err != nil {
		t.Fatalf("Open initial: %v", err)
	}
	if _, err := st.writer.ExecContext(
		ctx,
		`INSERT INTO schema_migrations (version, name, checksum, applied_at)
		 VALUES (999, '0999_future.sql', 'deadbeef', '2026-12-12T00:00:00Z')`,
	); err != nil {
		t.Fatalf("insert future migration row: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close initial: %v", err)
	}

	// Re-opening must reject the unknown future schema version without modifying it.
	_, err = Open(ctx, OpenOptions{Path: dbPath, DisableDiskGuard: true})
	if !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("Open future schema err = %v, want ErrUnsupportedSchemaVersion", err)
	}
	if !errors.Is(err, migrations.ErrUnknownSchemaVersion) {
		t.Fatalf("Open future schema err = %v, want migrations.ErrUnknownSchemaVersion", err)
	}

	// Confirm the DB still holds version 999 untouched.
	rawDB, err := sql.Open("sqlite", buildSQLiteURI(dbPath, true, 5000))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer rawDB.Close()
	var maxVer int
	if err := rawDB.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&maxVer); err != nil {
		t.Fatalf("query max version: %v", err)
	}
	if maxVer != 999 {
		t.Fatalf("max schema version = %d, want 999", maxVer)
	}
}

func TestLowDiskSpaceGuardRejectsClaimsWithoutCorruption(t *testing.T) {
	ctx := context.Background()
	const threshold uint64 = 100 << 20 // 100 MiB

	var mu sync.Mutex
	freeBytes := uint64(50 << 20) // 50 MiB < 100 MiB threshold
	var received []Warning

	st := openTestStore(t, func(o *OpenOptions) {
		o.MinFreeDiskBytes = threshold
		o.DiskSpaceChecker = func(string) (uint64, error) {
			mu.Lock()
			defer mu.Unlock()
			return freeBytes, nil
		}
		o.OnWarning = func(w Warning) {
			mu.Lock()
			received = append(received, w)
			mu.Unlock()
		}
	})

	if err := st.CreateGoal(ctx, domain.Goal{
		GoalID:      "g-disk",
		WorkspaceID: "ws-1",
		Title:       "Disk guard test",
		State:       domain.GoalActive,
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	if err := st.CreateTask(ctx, TaskRecord{
		Task: domain.Task{
			TaskID:      "t-disk",
			GoalID:      "g-disk",
			Kind:        "code",
			SpecVersion: 1,
			State:       domain.TaskQueued,
		},
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Claim must fail with ErrLowDiskSpace and emit structured warning.
	_, err := st.ClaimTaskTx(ctx, ClaimTaskRequest{
		TaskID:     "t-disk",
		LeaseOwner: "neowarpd",
		LeaseTTL:   time.Minute,
	})
	if !errors.Is(err, ErrLowDiskSpace) {
		t.Fatalf("ClaimTaskTx err = %v, want ErrLowDiskSpace", err)
	}

	mu.Lock()
	cbCount := len(received)
	mu.Unlock()
	if cbCount != 1 {
		t.Fatalf("OnWarning callback count = %d, want 1", cbCount)
	}
	warnings := st.Warnings()
	if len(warnings) != 1 || warnings[0].Code != WarningLowDiskSpace {
		t.Fatalf("Store.Warnings() = %+v, want 1 low_disk_space warning", warnings)
	}

	// Existing DB state must remain completely intact and uncorrupted.
	task, err := st.GetTask(ctx, "t-disk")
	if err != nil {
		t.Fatalf("GetTask after rejected claim: %v", err)
	}
	if task.State != domain.TaskQueued || task.FenceToken != 0 || task.Attempt != 0 {
		t.Fatalf("task mutated after ErrLowDiskSpace: %+v", task)
	}
	leases, err := st.ListLeases(ctx, LeaseFilter{TaskID: "t-disk"})
	if err != nil || len(leases) != 0 {
		t.Fatalf("expected 0 leases after ErrLowDiskSpace, got %d (err=%v)", len(leases), err)
	}
	outbox, err := st.ListOutbox(ctx, OutboxFilter{TaskID: "t-disk"})
	if err != nil || len(outbox) != 0 {
		t.Fatalf("expected 0 outbox rows after ErrLowDiskSpace, got %d (err=%v)", len(outbox), err)
	}

	// Once free space recovers above threshold, claiming succeeds cleanly.
	mu.Lock()
	freeBytes = 512 << 20
	mu.Unlock()

	res, err := st.ClaimTaskTx(ctx, ClaimTaskRequest{
		TaskID:     "t-disk",
		LeaseOwner: "neowarpd",
		LeaseTTL:   time.Minute,
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx after space recovery: %v", err)
	}
	if res.Task.State != domain.TaskRunning || res.Task.FenceToken != 1 {
		t.Fatalf("unexpected claimed task: %+v", res.Task)
	}
}

func TestDefaultFreeDiskSpaceOSProbe(t *testing.T) {
	freeBytes, err := defaultFreeDiskSpace(t.TempDir())
	if err != nil {
		t.Fatalf("defaultFreeDiskSpace: %v", err)
	}
	if freeBytes == 0 {
		t.Fatal("expected non-zero free disk bytes on temp dir")
	}
}

func TestClosedStoreReturnsErrClosed(t *testing.T) {
	ctx := context.Background()
	warningCount := 0
	st, err := Open(ctx, OpenOptions{
		Path:             filepath.Join(t.TempDir(), "closed.db"),
		MinFreeDiskBytes: 100 << 20,
		DiskSpaceChecker: func(string) (uint64, error) {
			return 1, nil // deliberately below threshold
		},
		OnWarning: func(Warning) {
			warningCount++
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close(1): %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close(2) should be idempotent: %v", err)
	}
	if _, err := st.GetGoal(ctx, "g-1"); !errors.Is(err, ErrClosed) {
		t.Fatalf("GetGoal on closed store = %v, want ErrClosed", err)
	}
	if _, err := st.CheckpointTruncate(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("CheckpointTruncate on closed store = %v, want ErrClosed", err)
	}
	// ClaimTaskTx on a closed store must return ErrClosed without running CheckDiskSpace
	// or emitting spurious low-disk warnings.
	if _, err := st.ClaimTaskTx(ctx, ClaimTaskRequest{
		TaskID:     "t-1",
		LeaseOwner: "neowarpd",
	}); !errors.Is(err, ErrClosed) {
		t.Fatalf("ClaimTaskTx on closed store = %v, want ErrClosed", err)
	}
	if warningCount != 0 || len(st.Warnings()) != 0 {
		t.Fatalf("expected 0 warnings on closed store, got cb=%d stored=%d",
			warningCount, len(st.Warnings()))
	}
}
