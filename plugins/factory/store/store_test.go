package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store/migrations"
)

func openTestStore(t *testing.T, modify func(*OpenOptions)) *Store {
	t.Helper()
	opts := OpenOptions{
		DataDir: t.TempDir(),
	}
	if modify != nil {
		modify(&opts)
	}
	s, err := Open(context.Background(), opts)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Close()
	})
	return s
}

func seedFactoryAndAgent(t *testing.T, s *Store) (factoryID, agentID string) {
	t.Helper()
	factoryID = model.NewUUIDv7()
	agentID = model.NewUUIDv7()
	now := model.NowMS()
	err := s.InWriteTx(context.Background(), func(ctx context.Context, tx *WriteTx) error {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO factories (id, name, issue_prefix, created_at_ms, updated_at_ms) VALUES (?, ?, ?, ?, ?)`,
			factoryID, "test-factory", "FAC-"+factoryID[len(factoryID)-6:], now, now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO agents (id, factory_id, name, created_at_ms, updated_at_ms) VALUES (?, ?, ?, ?, ?)`,
			agentID, factoryID, "worker-1", now, now,
		)
		return err
	})
	if err != nil {
		t.Fatalf("seedFactoryAndAgent: %v", err)
	}
	return factoryID, agentID
}

func TestSchemaAll24TablesAndPragmas(t *testing.T) {
	s := openTestStore(t, nil)
	ctx := context.Background()

	ver, err := s.SchemaVersion(ctx)
	if err != nil || ver != 1 {
		t.Fatalf("SchemaVersion = (%d, %v), want (1, nil)", ver, err)
	}

	expectedTables := map[string]bool{
		"factories": true, "projects": true, "agents": true, "controller_instances": true,
		"issues": true, "blueprint_runs": true, "stage_runs": true, "agent_wakeup_requests": true,
		"agent_task_sessions": true, "budget_policies": true, "budget_reservations": true,
		"cost_events": true, "approvals": true, "budget_incidents": true, "budget_resume_claims": true,
		"automatic_run_brakes": true, "watchdog_decisions": true, "activity_log": true,
		"blueprint_definitions": true, "stage_checkpoints": true, "effect_ledger": true,
		"event_claims": true, "pr_watches": true, "scorer_evaluations": true,
	}

	found := make(map[string]bool)
	err = s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		rows, err := tx.QueryContext(rctx, "PRAGMA table_list;")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var schema, name, typ string
			var ncol, wr, strict int
			if err := rows.Scan(&schema, &name, &typ, &ncol, &wr, &strict); err != nil {
				return err
			}
			if schema != "main" || typ != "table" || strings.HasPrefix(name, "sqlite_") {
				continue
			}
			if strict != 1 {
				t.Errorf("table %q is not STRICT", name)
			}
			found[name] = true
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("PRAGMA table_list: %v", err)
	}
	if len(found) != 24 {
		t.Fatalf("table count = %d, want 24 (found=%v)", len(found), found)
	}
	for name := range expectedTables {
		if !found[name] {
			t.Errorf("missing table %q", name)
		}
	}

	p, err := s.Pragmas(ctx)
	if err != nil {
		t.Fatalf("Pragmas: %v", err)
	}
	if !strings.EqualFold(p.JournalMode, "wal") {
		t.Errorf("journal_mode = %q, want wal", p.JournalMode)
	}
	if p.Synchronous != 1 {
		t.Errorf("synchronous = %d, want 1 (NORMAL)", p.Synchronous)
	}
	if p.CheckpointFullFsync != 1 {
		t.Errorf("checkpoint_fullfsync = %d, want 1", p.CheckpointFullFsync)
	}
	if p.BusyTimeout != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", p.BusyTimeout)
	}
	if p.WALAutocheckpoint != 0 {
		t.Errorf("wal_autocheckpoint = %d, want 0", p.WALAutocheckpoint)
	}
	if p.JournalSizeLimit != DefaultJournalSizeLimit {
		t.Errorf("journal_size_limit = %d, want %d", p.JournalSizeLimit, DefaultJournalSizeLimit)
	}
	if p.ForeignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", p.ForeignKeys)
	}
	if p.WriterCacheSize != DefaultWriterCacheSizeKiB {
		t.Errorf("writer cache_size = %d, want %d", p.WriterCacheSize, DefaultWriterCacheSizeKiB)
	}
	if p.ReaderCacheSize != DefaultReaderCacheSizeKiB {
		t.Errorf("reader cache_size = %d, want %d", p.ReaderCacheSize, DefaultReaderCacheSizeKiB)
	}
	if p.TempStore != 2 {
		t.Errorf("temp_store = %d, want 2 (MEMORY)", p.TempStore)
	}
	if p.TrustedSchema != 0 {
		t.Errorf("trusted_schema = %d, want 0 (OFF)", p.TrustedSchema)
	}
	if p.AutoVacuum != 2 {
		t.Errorf("auto_vacuum = %d, want 2 (INCREMENTAL)", p.AutoVacuum)
	}
	if p.ReaderQueryOnly != 1 {
		t.Errorf("reader query_only = %d, want 1", p.ReaderQueryOnly)
	}
	if runtime.GOOS == "windows" {
		if p.WriterMmapSize != 0 || p.ReaderMmapSize != 0 {
			t.Errorf("Windows mmap_size must be 0, got writer=%d reader=%d", p.WriterMmapSize, p.ReaderMmapSize)
		}
	} else {
		if p.WriterMmapSize != DefaultPOSIXMmapSizeBytes || p.ReaderMmapSize != DefaultPOSIXMmapSizeBytes {
			t.Errorf("POSIX mmap_size = (%d,%d), want %d", p.WriterMmapSize, p.ReaderMmapSize, DefaultPOSIXMmapSizeBytes)
		}
	}

	strictStore := openTestStore(t, func(o *OpenOptions) {
		o.StrictDurability = true
	})
	sp, err := strictStore.Pragmas(ctx)
	if err != nil {
		t.Fatalf("strict Pragmas: %v", err)
	}
	if sp.Synchronous != 2 {
		t.Fatalf("StrictDurability synchronous = %d, want 2 (FULL)", sp.Synchronous)
	}

	dbPath := strictStore.Path()
	if err := strictStore.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(wctx, "PRAGMA user_version = 99;")
		return err
	}); err != nil {
		t.Fatalf("bump user_version: %v", err)
	}
	if err := strictStore.Close(); err != nil {
		t.Fatalf("close strictStore: %v", err)
	}
	if _, err := Open(ctx, OpenOptions{DBPath: dbPath}); !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("reopen future schema err = %v, want ErrUnsupportedSchemaVersion", err)
	}
}

func TestApprovalsL3BotRejectionInSQLite(t *testing.T) {
	s := openTestStore(t, nil)
	factoryID, _ := seedFactoryAndAgent(t, s)
	ctx := context.Background()
	now := model.NowMS()

	err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO approvals (id, factory_id, type, risk_level, status, decision_channel, created_at_ms, updated_at_ms)
			 VALUES (?, ?, 'tool_confirmation', 'L1', 'approved', 'bot', ?, ?)`,
			model.NewUUIDv7(), factoryID, now, now,
		)
		return err
	})
	if err != nil {
		t.Fatalf("L1 bot approval should succeed: %v", err)
	}

	err = s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO approvals (id, factory_id, type, risk_level, status, decision_channel, created_at_ms, updated_at_ms)
			 VALUES (?, ?, 'budget_override_required', 'L3', 'approved', 'bot', ?, ?)`,
			model.NewUUIDv7(), factoryID, now, now,
		)
		return err
	})
	if err == nil {
		t.Fatal("INSERT L3 approval with decision_channel='bot' must fail")
	}

	l3ID := model.NewUUIDv7()
	err = s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO approvals (id, factory_id, type, risk_level, status, created_at_ms, updated_at_ms)
			 VALUES (?, ?, 'blueprint_human_gate', 'L3', 'pending', ?, ?)`,
			l3ID, factoryID, now, now,
		)
		return err
	})
	if err != nil {
		t.Fatalf("insert pending L3 approval: %v", err)
	}

	err = s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE approvals SET status = 'approved', decision_channel = 'bot', updated_at_ms = ? WHERE id = ?`,
			now+1, l3ID,
		)
		return err
	})
	if err == nil {
		t.Fatal("UPDATE L3 approval to decision_channel='bot' must fail")
	}

	err = s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE approvals SET status = 'approved', decision_channel = 'desktop', updated_at_ms = ? WHERE id = ?`,
			now+2, l3ID,
		)
		return err
	})
	if err != nil {
		t.Fatalf("UPDATE L3 approval via desktop should succeed: %v", err)
	}
}

func TestPostCommitWorkSignalBus(t *testing.T) {
	s := openTestStore(t, nil)
	ctx := context.Background()

	var seenFromReader atomic.Bool
	var receivedCount atomic.Int64
	unsub := s.Signals().Subscribe("factory.created", func(sig WorkSignal) {
		receivedCount.Add(1)
		var name string
		err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
			return tx.QueryRowContext(rctx, `SELECT name FROM factories WHERE id = ?`, sig.Key).Scan(&name)
		})
		if err == nil && name == "committed-factory" {
			seenFromReader.Store(true)
		}
	})
	defer unsub()

	id := model.NewUUIDv7()
	now := model.NowMS()
	if err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO factories (id, name, issue_prefix, created_at_ms, updated_at_ms) VALUES (?, ?, ?, ?, ?)`,
			id, "committed-factory", "SIG", now, now,
		); err != nil {
			return err
		}
		tx.SignalOnCommit("factory.created", id, nil)
		return nil
	}); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if receivedCount.Load() != 1 || !seenFromReader.Load() {
		t.Fatalf("post-commit signal failed: count=%d visible=%v", receivedCount.Load(), seenFromReader.Load())
	}

	rollbackErr := errors.New("force rollback")
	err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		tx.SignalOnCommit("factory.created", "never", nil)
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("expected rollbackErr, got %v", err)
	}
	if receivedCount.Load() != 1 {
		t.Fatalf("rolled-back tx must not fire signals, got count=%d", receivedCount.Load())
	}
}

func TestLane1DeduplicatedHeartbeatBatch(t *testing.T) {
	s := openTestStore(t, func(o *OpenOptions) {
		o.Lane1FlushInterval = 40 * time.Millisecond
		o.Lane1MaxBatch = 64
	})
	factoryID, agentID := seedFactoryAndAgent(t, s)
	ctx := context.Background()
	now := model.NowMS()
	runID1 := model.NewUUIDv7()
	runID2 := model.NewUUIDv7()

	if err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		for _, rid := range []string{runID1, runID2} {
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (id, factory_id, agent_id, created_at_ms, updated_at_ms) VALUES (?, ?, ?, ?, ?)`,
				rid, factoryID, agentID, now, now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed stage_runs: %v", err)
	}

	for i := int64(1); i <= 50; i++ {
		if err := s.EnqueueHeartbeat(HeartbeatUpdate{
			FactoryID:        factoryID,
			RunID:            runID1,
			LastOutputAtMS:   now + i,
			LastOutputSeq:    i,
			LastOutputStream: "stdout",
			LastOutputBytes:  i * 100,
			LastDurableSeq:   i,
		}); err != nil {
			t.Fatalf("EnqueueHeartbeat run1: %v", err)
		}
	}
	for i := int64(1); i <= 10; i++ {
		if err := s.EnqueueHeartbeat(HeartbeatUpdate{
			FactoryID:        factoryID,
			RunID:            runID2,
			LastOutputAtMS:   now + i,
			LastOutputSeq:    i,
			LastOutputStream: "stderr",
			LastOutputBytes:  i * 50,
			LastDurableSeq:   i,
		}); err != nil {
			t.Fatalf("EnqueueHeartbeat run2: %v", err)
		}
	}

	if err := s.FlushLane1(ctx); err != nil {
		t.Fatalf("FlushLane1: %v", err)
	}

	m := s.Metrics()
	if m.Lane1Flushes == 0 || m.Lane1Items > 10 {
		t.Fatalf("expected deduplicated Lane1 batching, got flushes=%d items=%d", m.Lane1Flushes, m.Lane1Items)
	}

	var seq1, bytes1, seq2 int64
	if err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		if err := tx.QueryRowContext(
			rctx, `SELECT last_output_seq, last_output_bytes FROM stage_runs WHERE id = ?`, runID1,
		).Scan(&seq1, &bytes1); err != nil {
			return err
		}
		return tx.QueryRowContext(rctx, `SELECT last_output_seq FROM stage_runs WHERE id = ?`, runID2).Scan(&seq2)
	}); err != nil {
		t.Fatalf("verify heartbeats: %v", err)
	}
	if seq1 != 50 || bytes1 != 5000 || seq2 != 10 {
		t.Fatalf("unexpected persisted heartbeats: seq1=%d bytes1=%d seq2=%d", seq1, bytes1, seq2)
	}

	batchStore := openTestStore(t, func(o *OpenOptions) {
		o.Lane1FlushInterval = 10 * time.Second
		o.Lane1MaxBatch = 64
	})
	var applied atomic.Int64
	batchDone := make(chan struct{}, 1)
	for i := range 64 {
		key := fmt.Sprintf("k-%02d", i)
		if err := batchStore.EnqueueLane1(key, func(wctx context.Context, tx *WriteTx) error {
			if applied.Add(1) == 64 {
				select {
				case batchDone <- struct{}{}:
				default:
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("EnqueueLane1 %d: %v", i, err)
		}
	}
	select {
	case <-batchDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("64-item Lane1 auto-flush did not trigger, applied=%d", applied.Load())
	}
}

func TestReaderPoolBorrowMonitorSlowAndReadOnly(t *testing.T) {
	var slowFired atomic.Bool
	var capturedStack atomic.Value
	s := openTestStore(t, func(o *OpenOptions) {
		o.ReadSlowThreshold = 35 * time.Millisecond
		o.ReadMaxDuration = 140 * time.Millisecond
		o.OnSlowRead = func(d time.Duration, stack []byte) {
			slowFired.Store(true)
			capturedStack.Store(string(stack))
		}
	})
	ctx := context.Background()

	err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		<-rctx.Done()
		return rctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded from ReadMaxDuration, got %v", err)
	}
	stackText, _ := capturedStack.Load().(string)
	if !slowFired.Load() || !strings.Contains(stackText, "TestReaderPoolBorrowMonitorSlowAndReadOnly") || s.Metrics().SlowReads < 1 {
		t.Fatalf("slow read monitor missing caller stack: fired=%v metric=%d len=%d",
			slowFired.Load(), s.Metrics().SlowReads, len(stackText))
	}

	err = s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		var dummy int
		return tx.QueryRowContext(
			rctx, `INSERT INTO factories (id, name, issue_prefix, created_at_ms, updated_at_ms) VALUES ('x','x','X',1,1) RETURNING 1`,
		).Scan(&dummy)
	})
	if err == nil {
		t.Fatal("reader pool must reject writes via mode=ro and query_only=ON")
	}
}

func TestConcurrent32Readers20WritersZeroBusySnapshot(t *testing.T) {
	s := openTestStore(t, func(o *OpenOptions) {
		o.ReadMaxOpenConns = 8
	})
	factoryID, agentID := seedFactoryAndAgent(t, s)
	ctx := context.Background()

	const (
		numReaders  = 32
		numWriters  = 20
		writesPerGo = 25
		readsPerGo  = 40
	)

	var errCount atomic.Int64
	var firstErr atomic.Value
	recordErr := func(err error) {
		if err != nil {
			errCount.Add(1)
			firstErr.CompareAndSwap(nil, err)
		}
	}

	var wg sync.WaitGroup
	for r := range numReaders {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for range readsPerGo {
				err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
					var cnt int
					return tx.QueryRowContext(
						rctx, `SELECT COUNT(*) FROM issues WHERE factory_id = ?`, factoryID,
					).Scan(&cnt)
				})
				if err != nil {
					recordErr(fmt.Errorf("reader %d: %w", idx, err))
					return
				}
			}
		}(r)
	}

	for w := range numWriters {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for i := range writesPerGo {
				issueID := model.NewUUIDv7()
				now := model.NowMS()
				err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
					var existing int
					if err := tx.QueryRowContext(
						wctx, `SELECT COUNT(*) FROM issues WHERE factory_id = ?`, factoryID,
					).Scan(&existing); err != nil {
						return err
					}
					_, err := tx.ExecContext(
						wctx,
						`INSERT INTO issues (id, factory_id, title, title_norm, created_by_agent_id, created_at_ms, updated_at_ms)
						 VALUES (?, ?, ?, ?, ?, ?, ?)`,
						issueID, factoryID, fmt.Sprintf("w%d-i%d-%d", idx, i, existing),
						fmt.Sprintf("w%d-i%d", idx, i), agentID, now, now,
					)
					return err
				})
				if err != nil {
					recordErr(fmt.Errorf("writer %d iter %d: %w", idx, i, err))
					return
				}
			}
		}(w)
	}

	wg.Wait()
	if errCount.Load() > 0 {
		t.Fatalf("concurrent stress failed (%d errors), first=%v", errCount.Load(), firstErr.Load())
	}

	m := s.Metrics()
	if m.BusyErrors != 0 || m.BusySnapshotErrors != 0 {
		t.Fatalf("expected zero busy errors, got busy=%d busy_snapshot=%d", m.BusyErrors, m.BusySnapshotErrors)
	}

	var total int
	if err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		return tx.QueryRowContext(rctx, `SELECT COUNT(*) FROM issues WHERE factory_id = ?`, factoryID).Scan(&total)
	}); err != nil {
		t.Fatalf("count issues: %v", err)
	}
	if total != numWriters*writesPerGo {
		t.Fatalf("total issues = %d, want %d", total, numWriters*writesPerGo)
	}
}

func TestWindowsSafeCloseImmediateRenameAndDelete(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(context.Background(), OpenOptions{DataDir: dir, ReadMaxOpenConns: 6})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	factoryID, _ := seedFactoryAndAgent(t, s)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.InReadTx(context.Background(), func(rctx context.Context, tx *ReadTx) error {
				var cnt int
				return tx.QueryRowContext(rctx, `SELECT COUNT(*) FROM factories WHERE id = ?`, factoryID).Scan(&cnt)
			})
		}()
	}
	wg.Wait()

	dbPath := s.Path()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if err := s.InReadTx(context.Background(), func(context.Context, *ReadTx) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("read after close = %v, want ErrClosed", err)
	}

	renamed := dbPath + ".renamed"
	if err := os.Rename(dbPath, renamed); err != nil {
		t.Fatalf("immediate rename after Close failed (leaked handle?): %v", err)
	}
	if err := os.Remove(renamed); err != nil {
		t.Fatalf("immediate remove after rename failed: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(dbPath + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("remove sidecar %s failed: %v", suffix, err)
		}
	}
}

func TestFSGuardRejectsUNCAndNetworkPaths(t *testing.T) {
	badPaths := []string{
		`\\fileserver\share\factory\control.db`,
		`\\wsl$\Ubuntu\tmp\control.db`,
		`\\wsl.localhost\Ubuntu-24.04\tmp\control.db`,
		`\\?\UNC\fileserver\share\control.db`,
		`\\.\UNC\fileserver\share\control.db`,
		`//fileserver/share/control.db`,
		`//wsl$/Ubuntu/tmp/control.db`,
		`//wsl.localhost/Ubuntu/tmp/control.db`,
	}
	for _, p := range badPaths {
		if !IsNetworkPathSyntax(p) {
			t.Errorf("IsNetworkPathSyntax(%q) = false, want true", p)
		}
		if _, err := Open(context.Background(), OpenOptions{DBPath: p}); !errors.Is(err, ErrNetworkFilesystem) {
			t.Errorf("Open(%q) err = %v, want ErrNetworkFilesystem", p, err)
		}
	}

	goodSyntax := []string{
		`D:\dev\NeoWarp\control.db`,
		`\\?\D:\dev\NeoWarp\control.db`,
		`/var/lib/factory/control.db`,
	}
	for _, p := range goodSyntax {
		if IsNetworkPathSyntax(p) {
			t.Errorf("IsNetworkPathSyntax(%q) = true, want false", p)
		}
	}
}

func TestCheckpointCoordinatorAndLitestreamMode(t *testing.T) {
	ctx := context.Background()

	lite := openTestStore(t, func(o *OpenOptions) {
		o.LitestreamMode = true
	})
	if !lite.LitestreamMode() || lite.CheckpointCoordinatorEnabled() {
		t.Fatal("LitestreamMode must completely disable built-in checkpoint coordinator")
	}
	lp, err := lite.Pragmas(ctx)
	if err != nil {
		t.Fatalf("lite Pragmas: %v", err)
	}
	if lp.WALAutocheckpoint != 0 {
		t.Fatalf("LitestreamMode wal_autocheckpoint = %d, want 0", lp.WALAutocheckpoint)
	}

	s := openTestStore(t, func(o *OpenOptions) {
		o.CheckpointPassiveFrames = 4
		o.CheckpointTruncateIdle = 120 * time.Millisecond
		o.CheckpointPassiveMaxAge = 200 * time.Millisecond
	})
	if !s.CheckpointCoordinatorEnabled() {
		t.Fatal("expected checkpoint coordinator enabled when LitestreamMode=false")
	}
	factoryID, _ := seedFactoryAndAgent(t, s)
	payload := strings.Repeat("x", 2048)
	for i := range 20 {
		id := model.NewUUIDv7()
		now := model.NowMS()
		if err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
			_, err := tx.ExecContext(
				wctx,
				`INSERT INTO issues (id, factory_id, title, title_norm, description, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, ?, ?, ?, ?)`,
				id, factoryID, fmt.Sprintf("issue-%d", i), fmt.Sprintf("issue-%d", i), payload, now, now,
			)
			return err
		}); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m := s.Metrics()
		if m.CheckpointsPassive > 0 || m.CheckpointsTruncate > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	m := s.Metrics()
	if m.CheckpointsPassive == 0 && m.CheckpointsTruncate == 0 {
		t.Fatalf("expected checkpoint coordinator to run PASSIVE or TRUNCATE, got %+v", m)
	}

	starvedStore := openTestStore(t, func(o *OpenOptions) {
		o.CheckpointPassiveFrames = 1
		o.CheckpointPassiveMaxAge = 40 * time.Millisecond
		o.CheckpointTruncateFrames = 2
		o.CheckpointTruncateIdle = 40 * time.Millisecond
		o.CheckpointStarvedAfter = 80 * time.Millisecond
		o.ReadSlowThreshold = 2 * time.Second
		o.ReadMaxDuration = 3 * time.Second
	})
	sfID, _ := seedFactoryAndAgent(t, starvedStore)
	readerPinned := make(chan struct{})
	releaseReader := make(chan struct{})
	var rwg sync.WaitGroup
	rwg.Add(1)
	go func() {
		defer rwg.Done()
		_ = starvedStore.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
			var cnt int
			_ = tx.QueryRowContext(rctx, `SELECT COUNT(*) FROM factories WHERE id = ?`, sfID).Scan(&cnt)
			close(readerPinned)
			select {
			case <-releaseReader:
			case <-rctx.Done():
			}
			return nil
		})
	}()
	<-readerPinned
	for i := range 6 {
		id := model.NewUUIDv7()
		now := model.NowMS()
		if err := starvedStore.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
			_, err := tx.ExecContext(
				wctx,
				`INSERT INTO issues (id, factory_id, title, title_norm, description, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, ?, ?, ?, ?)`,
				id, sfID, fmt.Sprintf("pin-%d", i), fmt.Sprintf("pin-%d", i), payload, now, now,
			)
			return err
		}); err != nil {
			close(releaseReader)
			rwg.Wait()
			t.Fatalf("pinned write %d: %v", i, err)
		}
	}

	starvedDeadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(starvedDeadline) {
		if starvedStore.Metrics().WALCheckpointStarved > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	close(releaseReader)
	rwg.Wait()
	if starvedStore.Metrics().WALCheckpointStarved == 0 {
		t.Fatalf("expected wal_checkpoint_starved > 0 while reader pinned WAL, got %+v", starvedStore.Metrics())
	}
}

func TestBackupVacuumIntoAndCopyClosedWAL(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t, nil)
	factoryID, _ := seedFactoryAndAgent(t, s)

	for i := range 25 {
		id := model.NewUUIDv7()
		now := model.NowMS()
		if err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
			_, err := tx.ExecContext(
				wctx,
				`INSERT INTO issues (id, factory_id, title, title_norm, created_at_ms, updated_at_ms) VALUES (?, ?, ?, ?, ?, ?)`,
				id, factoryID, fmt.Sprintf("snap-%d", i), fmt.Sprintf("snap-%d", i), now, now,
			)
			return err
		}); err != nil {
			t.Fatalf("insert issue: %v", err)
		}
	}

	if err := CheckDiskSpaceForBackup(t.TempDir(), math.MaxInt64/4); !errors.Is(err, ErrInsufficientDiskSpace) {
		t.Fatalf("expected ErrInsufficientDiskSpace for oversized preflight, got %v", err)
	}

	snapPath := filepath.Join(t.TempDir(), "control-snap.db")
	res, err := s.BackupSnapshot(ctx, snapPath)
	if err != nil {
		t.Fatalf("BackupSnapshot: %v", err)
	}
	if res.Bytes <= 0 || len(res.SHA256) != 64 || res.LiveBytes <= 0 {
		t.Fatalf("unexpected BackupResult: %+v", res)
	}
	if _, err := os.Stat(snapPath + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot should not have -wal sidecar, stat err=%v", err)
	}

	snapDB, err := sql.Open("sqlite", buildReaderURI(snapPath, 2000, 0))
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	var snapCount int
	err = snapDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM issues WHERE factory_id = ?`, factoryID).Scan(&snapCount)
	_ = snapDB.Close()
	if err != nil || snapCount != 25 {
		t.Fatalf("snapshot issues count = (%d, %v), want (25, nil)", snapCount, err)
	}

	if _, err := s.BackupSnapshot(ctx, s.Path()); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("aliasing source db must fail, got %v", err)
	}

	srcDB := s.Path()
	if err := s.Close(); err != nil {
		t.Fatalf("Close before CopyClosedWAL: %v", err)
	}

	copyDir := filepath.Join(t.TempDir(), "sealed")
	sealed, err := CopyClosedWAL(srcDB, copyDir)
	if err != nil {
		t.Fatalf("CopyClosedWAL: %v", err)
	}
	if sealed.DBPath == "" || len(sealed.DBSHA256) != 64 {
		t.Fatalf("unexpected SealedCopyResult: %+v", sealed)
	}

	journalPath := srcDB + "-journal"
	if err := os.WriteFile(journalPath, []byte("fake"), 0o600); err != nil {
		t.Fatalf("write fake journal: %v", err)
	}
	if _, err := CopyClosedWAL(srcDB, filepath.Join(t.TempDir(), "reject")); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("CopyClosedWAL must reject rollback journal, got %v", err)
	}
}

func TestLogsCASAndTelemetryFTS5(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	logs := NewLogStore(dataDir)
	off1, err := logs.Append("fac1", "run1", []byte(`{"seq":1,"msg":"hello"}`))
	if err != nil {
		t.Fatalf("Append 1: %v", err)
	}
	off2, err := logs.Append("fac1", "run1", []byte(`{"seq":2,"msg":"world"}`))
	if err != nil || off2 <= off1 {
		t.Fatalf("Append 2 = (%d, %v), want > %d", off2, err, off1)
	}
	chunk, next, eof, err := logs.Tail("fac1", "run1", off1, 1024)
	if err != nil || !eof || next != off2 || string(chunk) != "{\"seq\":2,\"msg\":\"world\"}\n" {
		t.Fatalf("Tail active = (%q, %d, %v, %v)", string(chunk), next, eof, err)
	}

	arch, err := logs.Finalize("fac1", "run1")
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if arch.RawBytes != off2 || len(arch.SHA256) != 64 {
		t.Fatalf("unexpected archive: %+v", arch)
	}
	gzChunk, gzNext, gzEOF, err := logs.Tail("fac1", "run1", off1, 1024)
	if err != nil || !gzEOF || gzNext != off2 || string(gzChunk) != "{\"seq\":2,\"msg\":\"world\"}\n" {
		t.Fatalf("Tail finalized = (%q, %d, %v, %v)", string(gzChunk), gzNext, gzEOF, err)
	}
	if _, err := logs.Append("../escape", "run1", []byte("bad")); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected path traversal rejection, got %v", err)
	}

	if ShouldExternalize(make([]byte, CASThresholdBytes)) {
		t.Fatal("exact 64 KiB should not exceed CASThresholdBytes")
	}
	big := bytes.Repeat([]byte("A"), CASThresholdBytes+1)
	if !ShouldExternalize(big) {
		t.Fatal("64 KiB + 1 must trigger CAS externalization")
	}
	cas := NewCASStore(dataDir)
	digest, err := cas.Put(big)
	if err != nil {
		t.Fatalf("CAS Put: %v", err)
	}
	wantSum := sha256.Sum256(big)
	if digest != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("digest mismatch: got %s", digest)
	}
	gotBlob, err := cas.Get(digest)
	if err != nil || !bytes.Equal(gotBlob, big) {
		t.Fatalf("CAS Get mismatch: err=%v len=%d", err, len(gotBlob))
	}
	sz, exists, err := cas.Stat(digest)
	if err != nil || !exists || sz != int64(len(big)) {
		t.Fatalf("CAS Stat = (%d, %v, %v)", sz, exists, err)
	}
	blobFile := filepath.Join(dataDir, "blobs", digest[:2], digest)
	corrupt := append([]byte(nil), big...)
	corrupt[0] = 'B'
	if err := os.WriteFile(blobFile, corrupt, 0o600); err != nil {
		t.Fatalf("tamper blob: %v", err)
	}
	if _, err := cas.Get(digest); err == nil {
		t.Fatal("tampered CAS blob must fail digest verification")
	}

	tel, err := OpenTelemetry(ctx, TelemetryOptions{
		DataDir:       dataDir,
		FlushInterval: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("OpenTelemetry: %v", err)
	}
	if err := tel.IndexIssue(IssueSearchDoc{
		IssueID:     "iss-1",
		FactoryID:   "fac-1",
		Identifier:  "FAC-101",
		Title:       "Fix WAL checkpoint starvation",
		Description: "Investigate pinned reader blocking truncate",
	}); err != nil {
		t.Fatalf("IndexIssue 1: %v", err)
	}
	if err := tel.IndexIssue(IssueSearchDoc{
		IssueID:     "iss-2",
		FactoryID:   "fac-1",
		Identifier:  "FAC-102",
		Title:       "Add Feishu card approval",
		Description: "Remote L3 toggle defaults off",
	}); err != nil {
		t.Fatalf("IndexIssue 2: %v", err)
	}
	if err := tel.Flush(ctx); err != nil {
		t.Fatalf("Telemetry Flush: %v", err)
	}

	hits, err := tel.SearchIssues(ctx, "fac-1", "starv", 10)
	if err != nil || len(hits) != 1 || hits[0].IssueID != "iss-1" {
		t.Fatalf("trigram search = (%+v, %v), want iss-1", hits, err)
	}
	shortHits, err := tel.SearchIssues(ctx, "fac-1", "L3", 10)
	if err != nil || len(shortHits) != 1 || shortHits[0].IssueID != "iss-2" {
		t.Fatalf("short search = (%+v, %v), want iss-2", shortHits, err)
	}
	if err := tel.DeleteIssue("fac-1", "iss-1"); err != nil {
		t.Fatalf("DeleteIssue: %v", err)
	}
	if err := tel.Flush(ctx); err != nil {
		t.Fatalf("Flush after delete: %v", err)
	}
	afterDel, err := tel.SearchIssues(ctx, "fac-1", "starv", 10)
	if err != nil || len(afterDel) != 0 {
		t.Fatalf("search after delete = (%+v, %v), want empty", afterDel, err)
	}
	telPath := tel.Path()
	if err := tel.Close(); err != nil {
		t.Fatalf("Telemetry Close: %v", err)
	}
	if err := os.Remove(telPath); err != nil {
		t.Fatalf("immediate remove telemetry.db after Close failed: %v", err)
	}
}

func TestOpenStandaloneDBLocalOnlyReadOnlyAndWindowsClose(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenStandaloneDB(ctx, `\\wsl.localhost\Ubuntu\tmp\hist.sqlite`, StandaloneOptions{WAL: true}); !errors.Is(err, ErrNetworkFilesystem) {
		t.Fatalf("expected ErrNetworkFilesystem for UNC standalone db, got %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "history.sqlite")
	db, err := OpenStandaloneDB(ctx, dbPath, StandaloneOptions{WAL: true, MaxPageCount: 32768})
	if err != nil {
		t.Fatalf("OpenStandaloneDB rw: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT NOT NULL) STRICT;`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO notes (id, body) VALUES ('n1', 'hello');`); err != nil {
		t.Fatalf("insert note: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close rw standalone: %v", err)
	}

	ro, err := OpenStandaloneDB(ctx, dbPath, StandaloneOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("OpenStandaloneDB ro: %v", err)
	}
	var body string
	if err := ro.QueryRowContext(ctx, `SELECT body FROM notes WHERE id = 'n1'`).Scan(&body); err != nil || body != "hello" {
		t.Fatalf("read standalone = (%q, %v)", body, err)
	}
	if _, err := ro.ExecContext(ctx, `INSERT INTO notes (id, body) VALUES ('n2', 'nope')`); err == nil {
		t.Fatal("ReadOnly standalone DB must reject writes")
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("close ro standalone: %v", err)
	}
	if err := os.Remove(dbPath); err != nil {
		t.Fatalf("immediate remove after standalone Close failed: %v", err)
	}
}

func TestReopenExistingV1BackfillsSecondaryIndexes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s1, err := Open(ctx, OpenOptions{DataDir: dir, LitestreamMode: true})
	if err != nil {
		t.Fatalf("initial Open: %v", err)
	}
	dropIndexes := []string{
		"idx_blueprint_runs_factory_created",
		"idx_stage_runs_blueprint_ordinal",
		"idx_stage_runs_agent_started",
		"idx_approvals_factory_created",
		"idx_approvals_blueprint_pending",
		"idx_budget_incidents_approval",
		"idx_stage_checkpoints_stage",
	}
	err = s1.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		for _, idx := range dropIndexes {
			if _, err := tx.ExecContext(wctx, "DROP INDEX IF EXISTS "+idx+";"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = s1.Close()
		t.Fatalf("drop secondary indexes: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close s1: %v", err)
	}

	s2, err := Open(ctx, OpenOptions{DataDir: dir, LitestreamMode: true})
	if err != nil {
		t.Fatalf("reopen v1 db: %v", err)
	}
	defer func() { _ = s2.Close() }()

	found := make(map[string]bool)
	err = s2.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		rows, err := tx.QueryContext(rctx, `SELECT name FROM sqlite_master WHERE type = 'index'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			found[name] = true
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	for _, idx := range dropIndexes {
		if !found[idx] {
			t.Errorf("expected secondary index %q to be backfilled on reopen", idx)
		}
	}
}

func TestShrinkMemoryAndDesktopCacheLimits(t *testing.T) {
	if DefaultWriterCacheSizeKiB != -16384 || DefaultReaderCacheSizeKiB != -4096 || DefaultCkptCacheSizeKiB != -4096 {
		t.Fatalf("unexpected store cache constants: writer=%d reader=%d ckpt=%d",
			DefaultWriterCacheSizeKiB, DefaultReaderCacheSizeKiB, DefaultCkptCacheSizeKiB)
	}
	if DefaultTelemetryWriterCacheSizeKiB != -4096 || DefaultTelemetryReaderCacheSizeKiB != -2048 {
		t.Fatalf("unexpected telemetry cache constants: writer=%d reader=%d",
			DefaultTelemetryWriterCacheSizeKiB, DefaultTelemetryReaderCacheSizeKiB)
	}

	ctx := context.Background()
	s := openTestStore(t, func(o *OpenOptions) {
		o.ReadMaxOpenConns = 6
	})
	factoryID, _ := seedFactoryAndAgent(t, s)

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
				var cnt int
				return tx.QueryRowContext(rctx, `SELECT COUNT(*) FROM factories WHERE id = ?`, factoryID).Scan(&cnt)
			})
		}()
	}
	wg.Wait()

	if stats := s.reader.Stats(); stats.MaxOpenConnections != 6 || stats.Idle > 1 {
		t.Fatalf("reader pool stats = %+v, want MaxOpenConnections=6 and Idle<=1", stats)
	}

	if err := s.ShrinkMemory(ctx); err != nil {
		t.Fatalf("ShrinkMemory on open store: %v", err)
	}

	var cnt int
	if err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		return tx.QueryRowContext(rctx, `SELECT COUNT(*) FROM factories WHERE id = ?`, factoryID).Scan(&cnt)
	}); err != nil || cnt != 1 {
		t.Fatalf("read after ShrinkMemory = (%d, %v), want (1, nil)", cnt, err)
	}

	telDir := t.TempDir()
	tel, err := OpenTelemetry(ctx, TelemetryOptions{DataDir: telDir})
	if err != nil {
		t.Fatalf("OpenTelemetry: %v", err)
	}
	var telReaderCache int
	if err := tel.reader.QueryRowContext(ctx, "PRAGMA cache_size;").Scan(&telReaderCache); err != nil {
		_ = tel.Close()
		t.Fatalf("telemetry reader cache_size: %v", err)
	}
	if telReaderCache != DefaultTelemetryReaderCacheSizeKiB {
		_ = tel.Close()
		t.Fatalf("telemetry reader cache_size = %d, want %d", telReaderCache, DefaultTelemetryReaderCacheSizeKiB)
	}
	if stats := tel.reader.Stats(); stats.Idle > 1 {
		_ = tel.Close()
		t.Fatalf("telemetry reader Idle = %d, want <= 1", stats.Idle)
	}
	telPath := tel.Path()
	if err := tel.Close(); err != nil {
		t.Fatalf("close telemetry: %v", err)
	}
	telWriterDB, err := openSQLitePool(buildTelemetryURI(telPath, false, 2000, defaultMmapSizeBytes()), 1, 1)
	if err != nil {
		t.Fatalf("open telemetry writer verify: %v", err)
	}
	var telWriterCache int
	err = telWriterDB.QueryRowContext(ctx, "PRAGMA cache_size;").Scan(&telWriterCache)
	_ = telWriterDB.Close()
	if err != nil || telWriterCache != DefaultTelemetryWriterCacheSizeKiB {
		t.Fatalf("telemetry writer cache_size = (%d, %v), want (%d, nil)",
			telWriterCache, err, DefaultTelemetryWriterCacheSizeKiB)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}
	if err := s.ShrinkMemory(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("ShrinkMemory after Close = %v, want ErrClosed", err)
	}
}

func TestLegacyFactoriesRootDirMigrationAndTailLast(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "control.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	legacyDDL := strings.Replace(migrations.SchemaSQL(), "    root_dir TEXT NOT NULL DEFAULT '',\n", "", 1)
	if _, err := rawDB.ExecContext(ctx, legacyDDL); err != nil {
		_ = rawDB.Close()
		t.Fatalf("apply legacy schema: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, "PRAGMA user_version = 1;"); err != nil {
		_ = rawDB.Close()
		t.Fatalf("set legacy user_version: %v", err)
	}
	_ = rawDB.Close()

	st, err := Open(ctx, OpenOptions{DataDir: dataDir, DBPath: dbPath})
	if err != nil {
		t.Fatalf("Open legacy control.db: %v", err)
	}
	defer func() { _ = st.Close() }()

	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO factories (id, name, root_dir, issue_prefix, created_at_ms, updated_at_ms)
			 VALUES ('fac-legacy', 'Legacy', '/repo/legacy', 'LEG', 1, 1)`,
		)
		return err
	}); err != nil {
		t.Fatalf("insert with migrated root_dir column: %v", err)
	}
	var gotRoot string
	if err := st.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		return tx.QueryRowContext(rctx, `SELECT root_dir FROM factories WHERE id = 'fac-legacy'`).Scan(&gotRoot)
	}); err != nil || gotRoot != "/repo/legacy" {
		t.Fatalf("read migrated root_dir = (%q, %v), want (/repo/legacy, nil)", gotRoot, err)
	}

	logs := NewLogStore(dataDir)
	for i := 0; i < 400; i++ {
		line := fmt.Sprintf(`{"seq":%d,"msg":"日志行-%04d-中文内容"}`, i, i)
		if _, err := logs.Append("fac-legacy", "sr-tail", []byte(line)); err != nil {
			t.Fatalf("Append log %d: %v", i, err)
		}
	}
	tailRaw, totalRaw, eofRaw, err := logs.TailLast("fac-legacy", "sr-tail", 256)
	if err != nil || !eofRaw || totalRaw <= 256 || !utf8.Valid(tailRaw) || !strings.Contains(string(tailRaw), "日志行-0399") {
		t.Fatalf("TailLast raw failed: len=%d total=%d eof=%v err=%v text=%q", len(tailRaw), totalRaw, eofRaw, err, string(tailRaw))
	}
	if _, err := logs.Finalize("fac-legacy", "sr-tail"); err != nil {
		t.Fatalf("Finalize log: %v", err)
	}
	tailGZ, totalGZ, eofGZ, err := logs.TailLast("fac-legacy", "sr-tail", 256)
	if err != nil || !eofGZ || totalGZ != totalRaw || !utf8.Valid(tailGZ) || !strings.Contains(string(tailGZ), "日志行-0399") {
		t.Fatalf("TailLast gzip failed: len=%d total=%d eof=%v err=%v text=%q", len(tailGZ), totalGZ, eofGZ, err, string(tailGZ))
	}
}
