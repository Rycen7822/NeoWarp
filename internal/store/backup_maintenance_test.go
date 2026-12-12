package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/store"
)

func TestStopWriteBackupVerifyAndSafeRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	livePath := filepath.Join(dir, "automation.db")
	backupPath := filepath.Join(dir, "backups", "automation-backup.db")

	st, err := store.Open(ctx, store.OpenOptions{
		Path:             livePath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("Open live: %v", err)
	}
	seedGoalAndTasks(t, st, "g-before", "t-before")
	if _, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:     "t-before",
		LeaseOwner: "neowarpd",
	}); err != nil {
		t.Fatalf("ClaimTaskTx: %v", err)
	}

	// Stop-write consistent backup.
	bk, err := st.Backup(ctx, backupPath)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if bk.SizeBytes <= 0 || bk.SHA256 == "" || bk.SchemaVersion != 1 {
		t.Fatalf("unexpected BackupResult: %+v", bk)
	}

	ver, err := store.VerifyBackup(ctx, backupPath)
	if err != nil {
		t.Fatalf("VerifyBackup: %v", err)
	}
	if !ver.IntegrityOK || !ver.ForeignKeysOK || ver.SHA256 != bk.SHA256 {
		t.Fatalf("unexpected VerifyBackup: %+v", ver)
	}

	// Mutate live DB AFTER backup (will stay in WAL / live DB until closed).
	seedGoalAndTasks(t, st, "g-after", "t-after")
	if err := st.Close(); err != nil {
		t.Fatalf("Close live before restore: %v", err)
	}

	// Restore backup onto livePath safely.
	res, err := store.Restore(ctx, backupPath, livePath)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if res.SHA256 != bk.SHA256 || res.SchemaVersion != 1 {
		t.Fatalf("unexpected RestoreResult: %+v", res)
	}

	// Re-open restored DB and confirm exact pre-backup state.
	restored, err := store.Open(ctx, store.OpenOptions{
		Path:             livePath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("Open restored: %v", err)
	}
	defer restored.Close()

	if _, err := restored.GetGoal(ctx, "g-before"); err != nil {
		t.Fatalf("expected g-before in restored DB: %v", err)
	}
	if _, err := restored.GetGoal(ctx, "g-after"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected g-after absent in restored DB, got err=%v", err)
	}
	gotTask, err := restored.GetTask(ctx, "t-before")
	if err != nil || gotTask.State != domain.TaskRunning || gotTask.FenceToken != 1 {
		t.Fatalf("restored task mismatch: %+v err=%v", gotTask, err)
	}
}

func TestVerifyAndRestoreRejectCorruptAndFutureSchemaBackups(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	livePath := filepath.Join(dir, "live.db")

	// Create a healthy live DB to ensure failed restores never clobber it.
	st, err := store.Open(ctx, store.OpenOptions{Path: livePath, DisableDiskGuard: true})
	if err != nil {
		t.Fatalf("Open live: %v", err)
	}
	seedGoalAndTasks(t, st, "g-safe", "t-safe")
	if err := st.Close(); err != nil {
		t.Fatalf("Close live: %v", err)
	}

	// Case 1: Corrupt non-SQLite file.
	corruptPath := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(corruptPath, []byte("not a valid sqlite database file"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if _, err := store.VerifyBackup(ctx, corruptPath); !errors.Is(err, store.ErrRestoreVerificationFailed) {
		t.Fatalf("VerifyBackup(corrupt) err = %v, want ErrRestoreVerificationFailed", err)
	}
	if _, err := store.Restore(ctx, corruptPath, livePath); !errors.Is(err, store.ErrRestoreVerificationFailed) {
		t.Fatalf("Restore(corrupt) err = %v, want ErrRestoreVerificationFailed", err)
	}

	// Case 2: Valid SQLite file missing NeoWarp core tables.
	incompletePath := filepath.Join(dir, "incomplete.db")
	rawDB, err := sql.Open("sqlite", incompletePath)
	if err != nil {
		t.Fatalf("open incomplete db: %v", err)
	}
	if _, err := rawDB.Exec(`CREATE TABLE foo (id INTEGER PRIMARY KEY);`); err != nil {
		t.Fatalf("create foo: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close incomplete db: %v", err)
	}
	if _, err := store.VerifyBackup(ctx, incompletePath); !errors.Is(err, store.ErrRestoreVerificationFailed) {
		t.Fatalf("VerifyBackup(incomplete) err = %v, want ErrRestoreVerificationFailed", err)
	}

	// Case 3: Backup with unknown future schema version (999).
	futurePath := filepath.Join(dir, "future_backup.db")
	stFut, err := store.Open(ctx, store.OpenOptions{Path: futurePath, DisableDiskGuard: true})
	if err != nil {
		t.Fatalf("Open future backup: %v", err)
	}
	if err := stFut.Close(); err != nil {
		t.Fatalf("Close future backup: %v", err)
	}
	futRaw, err := sql.Open("sqlite", futurePath)
	if err != nil {
		t.Fatalf("open future raw: %v", err)
	}
	if _, err := futRaw.Exec(
		`INSERT INTO schema_migrations (version, name, checksum, applied_at)
		 VALUES (999, '0999_future.sql', 'abc', '2026-12-12T00:00:00Z')`,
	); err != nil {
		t.Fatalf("insert future schema row: %v", err)
	}
	if err := futRaw.Close(); err != nil {
		t.Fatalf("close future raw: %v", err)
	}
	_, err = store.Restore(ctx, futurePath, livePath)
	if !errors.Is(err, store.ErrRestoreVerificationFailed) || !errors.Is(err, store.ErrUnsupportedSchemaVersion) {
		t.Fatalf("Restore(future) err = %v, want ErrRestoreVerificationFailed + ErrUnsupportedSchemaVersion", err)
	}

	// Live DB must still be intact with g-safe.
	reopened, err := store.Open(ctx, store.OpenOptions{Path: livePath, DisableDiskGuard: true})
	if err != nil {
		t.Fatalf("Open live after failed restores: %v", err)
	}
	defer reopened.Close()
	if _, err := reopened.GetGoal(ctx, "g-safe"); err != nil {
		t.Fatalf("live DB was clobbered by failed restore: %v", err)
	}
}

func TestMaintenanceCheckpointPruneAndIncrementalVacuum(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-maint", "t-maint")

	envFP := domain.EnvFingerprint{
		InterpreterPath:    "/usr/bin/python3",
		PackagesFreezeHash: "sha256:env",
	}
	if err := st.CreateResearchSpec(ctx, store.ResearchSpecRecord{
		SpecID:                "sp-maint",
		GoalID:                "g-maint",
		QuestionID:            "q-1",
		QuestionText:          "Q",
		HypothesisID:          "h-1",
		HypothesisStatement:   "H",
		ControlledVariable:    "lr",
		FalsificationCriteria: "loss>1",
		StopRule:              "1 run",
		SnapshotMode:          domain.SnapshotCleanWorktree,
		SnapshotRef:           "abc1234",
		Env:                   envFP,
	}); err != nil {
		t.Fatalf("CreateResearchSpec: %v", err)
	}
	if err := st.CreateResearchRun(ctx, store.ResearchRunRecord{
		RunID:       "run-maint",
		SpecID:      "sp-maint",
		TaskID:      "t-maint",
		Status:      domain.RunRunning,
		SnapshotRef: "abc1234",
		Env:         envFP,
	}); err != nil {
		t.Fatalf("CreateResearchRun: %v", err)
	}

	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cutoff := baseTime.Add(10 * 24 * time.Hour)
	largePad := strings.Repeat("x", 2048)

	// Insert 12 expired events and 3 fresh events.
	for i := 0; i < 15; i++ {
		ts := baseTime.Add(time.Duration(i) * 24 * time.Hour)
		if i >= 12 {
			ts = cutoff.Add(time.Duration(i-11) * time.Hour)
		} else {
			ts = baseTime.Add(time.Duration(i) * time.Hour)
		}
		if _, _, err := st.AppendEvent(ctx, store.Event{
			Source:        "maint-src",
			SourceSeq:     int64(i),
			SchemaVersion: 1,
			EventType:     "log.chunk",
			GoalID:        "g-maint",
			TaskID:        "t-maint",
			PayloadJSON:   fmt.Sprintf(`{"pad":%q}`, largePad),
			Redacted:      true,
			CreatedAt:     ts,
		}); err != nil {
			t.Fatalf("AppendEvent(%d): %v", i, err)
		}
	}

	// Insert 11 expired metrics and 4 fresh metrics.
	var metrics []store.MetricRecord
	for i := 0; i < 15; i++ {
		ts := baseTime.Add(time.Duration(i) * time.Hour)
		if i >= 11 {
			ts = cutoff.Add(time.Duration(i-10) * time.Hour)
		}
		metrics = append(metrics, store.MetricRecord{
			MetricSample: domain.MetricSample{
				RunID:      "run-maint",
				Name:       "loss",
				Step:       int64(i),
				Value:      1.0 / float64(i+1),
				Source:     domain.MetricSourceJSONL,
				RecordedAt: ts,
			},
		})
	}
	if _, err := st.RecordMetricsBatch(ctx, metrics); err != nil {
		t.Fatalf("RecordMetricsBatch: %v", err)
	}

	// Run batched retention pruning with BatchSize=5 + incremental vacuum.
	pruneRes, err := st.PruneRetention(ctx, store.PruneOptions{
		EventsBefore:  cutoff,
		MetricsBefore: cutoff,
		BatchSize:     5,
		VacuumPages:   16,
		RunVacuum:     true,
	})
	if err != nil {
		t.Fatalf("PruneRetention: %v", err)
	}
	if pruneRes.EventsDeleted != 12 {
		t.Errorf("EventsDeleted = %d, want 12", pruneRes.EventsDeleted)
	}
	if pruneRes.EventBatches != 3 {
		t.Errorf("EventBatches = %d, want 3 (5+5+2)", pruneRes.EventBatches)
	}
	if pruneRes.MetricsDeleted != 11 {
		t.Errorf("MetricsDeleted = %d, want 11", pruneRes.MetricsDeleted)
	}
	if pruneRes.MetricBatches != 3 {
		t.Errorf("MetricBatches = %d, want 3 (5+5+1)", pruneRes.MetricBatches)
	}
	if pruneRes.VacuumCalls != 1 {
		t.Errorf("VacuumCalls = %d, want 1", pruneRes.VacuumCalls)
	}

	// Verify fresh rows remain intact.
	remEvents, err := st.ReadEventsSince(ctx, 0, store.EventFilter{GoalID: "g-maint"})
	if err != nil || len(remEvents) != 3 {
		t.Fatalf("remaining events = %d (err=%v), want 3", len(remEvents), err)
	}
	remMetrics, err := st.ListMetrics(ctx, store.MetricFilter{RunID: "run-maint"})
	if err != nil || len(remMetrics) != 4 {
		t.Fatalf("remaining metrics = %d (err=%v), want 4", len(remMetrics), err)
	}

	// Controlled WAL checkpoint truncate.
	cp, err := st.CheckpointTruncate(ctx)
	if err != nil {
		t.Fatalf("CheckpointTruncate: %v", err)
	}
	if cp.Busy != 0 {
		t.Errorf("CheckpointTruncate busy = %d, want 0", cp.Busy)
	}
}
