package scheduler

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

func openTestSQLiteStore(
	t *testing.T, dbPath string, redCfg redact.Config,
) *SQLiteSchedulerStore {
	t.Helper()
	db, err := store.Open(context.Background(), store.OpenOptions{
		Path:             dbPath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("store.Open(%s): %v", dbPath, err)
	}
	redactor, err := redact.NewPipeline(redCfg)
	if err != nil {
		_ = db.Close()
		t.Fatalf("redact.NewPipeline: %v", err)
	}
	s, err := NewSQLiteSchedulerStore(db, SQLiteStoreOptions{
		Redactor: redactor,
		OwnsDB:   true,
	})
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewSQLiteSchedulerStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestSQLiteSchedulerStoreDAGFencingRetryAndCancel(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "automation.db")
	st := openTestSQLiteStore(t, dbPath, redact.Config{})

	clk := newFakeClock(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC))
	disp := &fakeDispatcher{}
	canceller := &fakeCanceller{}
	eng := NewEngine(st, EngineConfig{
		Clock:              clk.Now,
		Dispatcher:         disp,
		Canceller:          canceller,
		RetryDelay:         5 * time.Second,
		CancelGraceTimeout: 2 * time.Second,
		CancelKillTimeout:  3 * time.Second,
	})
	mustCreateGoal(t, eng, "g-sql")

	// Verify duplicate goal returns ErrAlreadyExists.
	if _, err := eng.CreateGoal(ctx, domain.Goal{
		GoalID: "g-sql", WorkspaceID: "ws-1", Title: "Dup", State: domain.GoalActive,
	}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists for dup goal, got %v", err)
	}

	// Build DAG: t1 -> t2 -> t3 (tests pre-claim fence_token==0 transitions!).
	created, err := eng.CreateTaskBatch(ctx, "g-sql", []domain.Task{
		{TaskID: "t1", GoalID: "g-sql", Kind: "cmd", SpecVersion: 1},
		{TaskID: "t2", GoalID: "g-sql", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"t1"}},
		{TaskID: "t3", GoalID: "g-sql", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"t2"}},
	})
	if err != nil {
		t.Fatalf("CreateTaskBatch: %v", err)
	}
	if created[0].State != domain.TaskQueued || created[1].State != domain.TaskBlocked {
		t.Fatalf("unexpected initial DAG states: t1=%s t2=%s", created[0].State, created[1].State)
	}

	// Claim t1 -> fence=1, attempt=1.
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce claim t1: %v", err)
	}
	t1, err := eng.GetTask(ctx, "t1")
	if err != nil || t1.State != domain.TaskRunning || t1.FenceToken != 1 {
		t.Fatalf("expected t1 running fence=1, got %+v err=%v", t1, err)
	}

	// Stale fence=0 and fence=99 rejected via UpdateTaskWithFence.
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 0, ""); !errors.Is(err, domain.ErrStaleFenceToken) {
		t.Fatalf("expected ErrStaleFenceToken for fence=0, got %v", err)
	}
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 99, ""); !errors.Is(err, domain.ErrStaleFenceToken) {
		t.Fatalf("expected ErrStaleFenceToken for fence=99, got %v", err)
	}

	// Retry wait -> NextWakeup -> ListDueTasks -> re-claim with fence=2.
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 1, "r1"); err != nil {
		t.Fatalf("verifying: %v", err)
	}
	if _, err := eng.ReportTaskRetryWait(ctx, "t1", 1, 5*time.Second); err != nil {
		t.Fatalf("retry_wait: %v", err)
	}
	nextAt, hasNext, err := st.NextWakeup(ctx)
	if err != nil || !hasNext || !nextAt.Equal(clk.Now().Add(5*time.Second)) {
		t.Fatalf("NextWakeup = (%v, %v, %v), want %v", nextAt, hasNext, err, clk.Now().Add(5*time.Second))
	}

	clk.Advance(5 * time.Second)
	due, err := st.ListDueTasks(ctx, clk.Now())
	if err != nil || len(due) != 1 || due[0].Task.TaskID != "t1" || due[0].Reason != DueRetry {
		t.Fatalf("ListDueTasks = (%+v, %v)", due, err)
	}

	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce reclaim t1: %v", err)
	}
	t1, _ = eng.GetTask(ctx, "t1")
	if t1.State != domain.TaskRunning || t1.FenceToken != 2 || t1.Attempt != 2 {
		t.Fatalf("expected running fence=2 attempt=2, got %+v", t1)
	}

	// Complete t1 -> unblocks t2 (pre-claim fence_token==0 blocked -> queued!).
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 2, "ok"); err != nil {
		t.Fatalf("verifying 2: %v", err)
	}
	if _, err := eng.ReportTaskSucceeded(ctx, "t1", 2, "ok"); err != nil {
		t.Fatalf("succeeded 2: %v", err)
	}
	t2, _ := eng.GetTask(ctx, "t2")
	if t2.State != domain.TaskQueued || t2.FenceToken != 0 {
		t.Fatalf("expected t2 queued fence=0 after t1 succeeded, got %+v", t2)
	}

	// Pre-claim cancel on t2 (fence_token==0 queued -> cancelled) cascades t3 -> skipped!
	if _, err := eng.CancelTask(ctx, "t2"); err != nil {
		t.Fatalf("CancelTask t2: %v", err)
	}
	t3, _ := eng.GetTask(ctx, "t3")
	if t3.State != domain.TaskSkipped {
		t.Fatalf("expected t3 skipped after t2 cancelled, got %s", t3.State)
	}

	// Exclusive resource lease freeze blocks second task into waiting_resource.
	gpuClaim := []domain.ResourceClaim{{ResourceID: "gpu-0", Kind: "gpu", Exclusive: true}}
	_, err = eng.CreateTask(ctx, domain.Task{
		TaskID: "r1", GoalID: "g-sql", Kind: "train", SpecVersion: 1, ResourceClaims: gpuClaim,
	}, nil)
	if err != nil {
		t.Fatalf("CreateTask r1: %v", err)
	}
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce claim r1: %v", err)
	}
	if _, err := eng.CancelTask(ctx, "r1"); err != nil {
		t.Fatalf("CancelTask r1: %v", err)
	}
	clk.Advance(2 * time.Second)
	_, _, _ = eng.StepOnce(ctx) // grace -> kill
	clk.Advance(3 * time.Second)
	_, _, _ = eng.StepOnce(ctx) // kill -> outcome_unknown + frozen lease

	r1, _ := eng.GetTask(ctx, "r1")
	if r1.State != domain.TaskOutcomeUnknown {
		t.Fatalf("expected r1 outcome_unknown, got %s", r1.State)
	}
	leases, err := st.ListTaskLeases(ctx, "r1")
	if err != nil || len(leases) != 1 || leases[0].State != LeaseFrozen {
		t.Fatalf("expected 1 frozen gpu-0 lease, got %+v err=%v", leases, err)
	}

	_, err = eng.CreateTask(ctx, domain.Task{
		TaskID: "r2", GoalID: "g-sql", Kind: "train", SpecVersion: 1, ResourceClaims: gpuClaim,
	}, nil)
	if err != nil {
		t.Fatalf("CreateTask r2: %v", err)
	}
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce r2 waiting_resource: %v", err)
	}
	r2, _ := eng.GetTask(ctx, "r2")
	if r2.State != domain.TaskWaitingResource {
		t.Fatalf("expected r2 waiting_resource while gpu-0 frozen, got %s", r2.State)
	}
}

func TestSQLiteSchedulerStoreRecordOperationAndFencedUpdate(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "automation.db")
	st := openTestSQLiteStore(t, dbPath, redact.Config{})

	op1, created, err := st.RecordOperation(ctx, store.RecordOperationRequest{
		OperationID: "op-idemp-1",
		Kind:        "task.create",
		Payload:     map[string]any{"b": 2, "a": 1},
	})
	if err != nil || !created {
		t.Fatalf("RecordOperation 1: created=%v err=%v", created, err)
	}
	op2, created2, err := st.RecordOperation(ctx, store.RecordOperationRequest{
		OperationID: "op-idemp-1",
		Kind:        "task.create",
		Payload:     map[string]any{"a": 1, "b": 2},
	})
	if err != nil || created2 || op2.PayloadHash != op1.PayloadHash {
		t.Fatalf("idempotent RecordOperation: created=%v hash=%s err=%v", created2, op2.PayloadHash, err)
	}
	if _, _, err := st.RecordOperation(ctx, store.RecordOperationRequest{
		OperationID: "op-idemp-1",
		Kind:        "task.create",
		Payload:     map[string]any{"a": 99},
	}); !errors.Is(err, domain.ErrOperationPayloadMismatch) {
		t.Fatalf("expected ErrOperationPayloadMismatch, got %v", err)
	}

	if err := st.CreateGoal(ctx, domain.Goal{
		GoalID: "g-op", WorkspaceID: "ws-1", Title: "Op Goal", State: domain.GoalActive,
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	hash, _ := domain.CanonicalJSONHash([]byte(`{"cmd":"echo hi"}`))
	if err := st.CreateTask(ctx, domain.Task{
		TaskID: "t-op", GoalID: "g-op", Kind: "cmd", SpecVersion: 1, State: domain.TaskQueued,
	}, &domain.OperationRecord{
		OperationID: "op-task-create-1",
		Kind:        "cmd",
		PayloadHash: hash,
		State:       domain.OperationPending,
	}); err != nil {
		t.Fatalf("CreateTask with op: %v", err)
	}
	cr, err := st.ClaimTask(ctx, ClaimRequest{
		TaskID: "t-op", LeaseOwner: "neowarpd", LeaseDeadline: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}
	ref := "artifact://res-1"
	verState := domain.TaskVerifying
	upd, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
		TaskID:     "t-op",
		FenceToken: cr.Task.FenceToken,
		State:      &verState,
		ResultRef:  &ref,
	})
	if err != nil || upd.State != domain.TaskVerifying || upd.ResultRef != ref {
		t.Fatalf("UpdateTaskWithFence: upd=%+v err=%v", upd, err)
	}
}

func TestSQLiteSchedulerStoreEventRedactionRawSQLiteBytes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "automation.db")

	envSecret := "nv_env_secret_unit_7766554433"
	bearerSecret := "sk_live_bearer_unit_9988776655"
	jsonPassword := "UltraSecretPassword!Unit2026"

	st := openTestSQLiteStore(t, dbPath, redact.Config{
		InjectedEnv: map[string]string{
			"NEOWARP_SECRET_TOKEN": envSecret,
		},
	})
	if err := st.CreateGoal(ctx, domain.Goal{
		GoalID: "g-red", WorkspaceID: "ws-1", Title: "Redact", State: domain.GoalActive,
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	if err := st.CreateTask(ctx, domain.Task{
		TaskID: "t-red", GoalID: "g-red", Kind: "cmd", SpecVersion: 1, State: domain.TaskQueued,
	}, nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	payload := `{"env_leak":"token=` + envSecret + `",` +
		`"header":"Authorization: Bearer ` + bearerSecret + `",` +
		`"password":"` + jsonPassword + `"}`
	ev, inserted, err := st.AppendEvent(ctx, store.Event{
		Source:      "runner",
		SourceSeq:   1,
		EventType:   "task.output",
		GoalID:      "g-red",
		TaskID:      "t-red",
		PayloadJSON: payload,
	})
	if err != nil || !inserted || !ev.Redacted {
		t.Fatalf("AppendEvent: ev=%+v inserted=%v err=%v", ev, inserted, err)
	}

	events, err := st.ReadEventsSince(ctx, 0, store.EventFilter{TaskID: "t-red"})
	if err != nil || len(events) != 1 {
		t.Fatalf("ReadEventsSince: len=%d err=%v", len(events), err)
	}
	for _, secret := range []string{envSecret, bearerSecret, jsonPassword} {
		if strings.Contains(events[0].PayloadJSON, secret) {
			t.Fatalf("plaintext secret %q leaked into stored event payload: %s", secret, events[0].PayloadJSON)
		}
	}
	if st.Audit().Total().TotalMatches < 3 {
		t.Fatalf("expected >=3 redaction matches in audit, got %+v", st.Audit().Total())
	}

	// Close SQLite to flush WAL and scan raw automation.db bytes on disk!
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", dbPath, err)
	}
	for _, secret := range []string{envSecret, bearerSecret, jsonPassword} {
		if bytes.Contains(rawDB, []byte(secret)) {
			t.Fatalf("plaintext secret %q found in raw automation.db bytes!", secret)
		}
	}
}

func TestSQLiteSchedulerStoreReconcileAndUpgradeDrainHandoff(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "automation.db")
	jPath := filepath.Join(dir, "runner.jsonl")

	fj, err := journal.Open(jPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer fj.Close()

	// Daemon 1 writes a claimed task + pending outbox + journal entry, then drains.
	st1 := openTestSQLiteStore(t, dbPath, redact.Config{})
	eng1 := NewEngine(st1, EngineConfig{
		OnReleaseWriterLock: st1.ReleaseWriterLock,
	})
	mustCreateGoal(t, eng1, "g-handoff")
	_, err = eng1.CreateTask(ctx, domain.Task{
		TaskID: "t-rec", GoalID: "g-handoff", Kind: "cmd", SpecVersion: 1,
	}, nil)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	now := time.Now().UTC()
	cr, err := st1.ClaimTask(ctx, ClaimRequest{
		TaskID: "t-rec", LeaseOwner: "neowarpd-1", LeaseDeadline: now.Add(time.Minute), Now: now,
	})
	if err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}
	zero := 0
	if err := fj.Append(ctx, runner.JournalRecord{
		JobID: "job-rec-1", OperationID: cr.Outbox.OperationID, FenceToken: cr.Task.FenceToken,
		PID: 5050, ProcessStartTime: 999, StartedAt: now, ExitCode: &zero, State: runner.JobExited,
	}); err != nil {
		t.Fatalf("journal.Append: %v", err)
	}

	dctx, dcancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer dcancel()
	rep, err := eng1.UpgradeDrain(dctx)
	if err != nil {
		t.Fatalf("UpgradeDrain: %v", err)
	}
	if rep.DrainedCleanly || rep.ParkedTasks != 1 || !rep.WriterLockReleased || !st1.IsDrained() {
		t.Fatalf("unexpected drain report: %+v drained=%v", rep, st1.IsDrained())
	}

	// Post-handoff writes on old store MUST be rejected with ErrDraining.
	if err := st1.CreateGoal(ctx, domain.Goal{
		GoalID: "g-after", WorkspaceID: "ws-1", Title: "After", State: domain.GoalActive,
	}); !errors.Is(err, ErrDraining) {
		t.Fatalf("expected ErrDraining after ReleaseWriterLock, got %v", err)
	}

	// Daemon 2 immediately opens the same automation.db and reconciles without duplicate dispatch!
	st2 := openTestSQLiteStore(t, dbPath, redact.Config{})
	disp2 := &fakeDispatcher{}
	eng2 := NewEngine(st2, EngineConfig{
		Dispatcher: disp2,
		Journal:    fj,
	})
	recRep, err := eng2.ReconcileOutbox(ctx)
	if err != nil {
		t.Fatalf("ReconcileOutbox on daemon 2: %v", err)
	}
	if recRep.Scanned != 1 || len(recRep.Completed) != 1 || recRep.Completed[0] != "t-rec" {
		t.Fatalf("unexpected reconcile report: %+v", recRep)
	}
	if _, _, err := eng2.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce on daemon 2: %v", err)
	}
	if disp2.count() != 0 {
		t.Fatalf("expected 0 duplicate dispatches after reconcile, got %d", disp2.count())
	}
	got, err := eng2.GetTask(ctx, "t-rec")
	if err != nil || got.State != domain.TaskVerifying || got.RunnerJobID != "job-rec-1" {
		t.Fatalf("unexpected reconciled task: %+v err=%v", got, err)
	}
}
