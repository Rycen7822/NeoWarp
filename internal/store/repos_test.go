package store_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func openRepoStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), store.OpenOptions{
		Path: filepath.Join(t.TempDir(), "repos.db"),
		DiskSpaceChecker: func(string) (uint64, error) {
			return 10 << 30, nil
		},
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	return st
}

func seedGoalAndTasks(t *testing.T, st *store.Store, goalID string, taskIDs ...string) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateGoal(ctx, domain.Goal{
		GoalID:             goalID,
		WorkspaceID:        "ws-main",
		Title:              "Goal " + goalID,
		Description:        "desc",
		State:              domain.GoalActive,
		AcceptanceCriteria: []string{"tests pass", "zero regressions"},
		Budgets: domain.BudgetLimits{
			CostUSDBudget:     25.5,
			TokenBudget:       1_000_000,
			TurnBudget:        100,
			WallClockBudgetMs: 3_600_000,
		},
	}); err != nil {
		t.Fatalf("CreateGoal(%s): %v", goalID, err)
	}
	for _, tid := range taskIDs {
		if err := st.CreateTask(ctx, store.TaskRecord{
			Task: domain.Task{
				TaskID:      tid,
				GoalID:      goalID,
				Kind:        "experiment",
				SpecVersion: 1,
				State:       domain.TaskQueued,
				ResourceClaims: []domain.ResourceClaim{
					{ResourceID: "GPU-0", Kind: "gpu", Exclusive: true, Units: 1},
				},
			},
			SpecJSON: `{"cmd":["go","test"]}`,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", tid, err)
		}
	}
}

func TestClaimTaskTxAtomicityAndConflictRollback(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-1", "t-1", "t-2")

	// 1. Atomic claim of t-1 on GPU-0.
	claim1, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:        "t-1",
		LeaseOwner:    "neowarpd-1",
		ResourceID:    "GPU-0",
		ResourceKind:  "gpu",
		LeaseTTL:      5 * time.Minute,
		OperationID:   "op-claim-1",
		OperationKind: "runner.exec",
		OutboxTarget:  "neowarp-runner",
		OutboxAction:  "job.start",
		Payload:       map[string]any{"task": "t-1", "gpu": 0},
		RunnerJobID:   "job-1",
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx(t-1): %v", err)
	}
	if claim1.Task.State != domain.TaskRunning || claim1.Task.FenceToken != 1 || claim1.Task.Attempt != 1 {
		t.Fatalf("unexpected claimed task: %+v", claim1.Task)
	}
	if claim1.Lease.ResourceID != "GPU-0" || claim1.Lease.FenceToken != 1 || claim1.Lease.State != store.LeaseActive {
		t.Fatalf("unexpected lease: %+v", claim1.Lease)
	}
	if claim1.Attempt.Attempt != 1 || claim1.Attempt.FenceToken != 1 || claim1.Attempt.OperationID != "op-claim-1" {
		t.Fatalf("unexpected attempt: %+v", claim1.Attempt)
	}
	if claim1.Operation.OperationID != "op-claim-1" || claim1.Operation.PayloadHash == "" {
		t.Fatalf("unexpected operation: %+v", claim1.Operation)
	}
	if claim1.Outbox.OutboxID <= 0 || claim1.Outbox.Status != store.OutboxPending || claim1.Outbox.FenceToken != 1 {
		t.Fatalf("unexpected outbox: %+v", claim1.Outbox)
	}

	// 2. Claiming already-running t-1 must fail with ErrTaskNotClaimable.
	if _, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:     "t-1",
		LeaseOwner: "neowarpd-2",
	}); !errors.Is(err, store.ErrTaskNotClaimable) {
		t.Fatalf("re-claim running task err = %v, want ErrTaskNotClaimable", err)
	}

	// 3. Claiming t-2 on conflicting exclusive GPU-0 must fail with ErrLeaseConflict
	// and roll back ALL partial mutations (task, operation, attempt, outbox).
	if _, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-2",
		LeaseOwner:   "neowarpd-1",
		ResourceID:   "GPU-0",
		ResourceKind: "gpu",
		OperationID:  "op-claim-2-rolled-back",
		Payload:      map[string]any{"task": "t-2"},
	}); !errors.Is(err, store.ErrLeaseConflict) {
		t.Fatalf("conflicting GPU claim err = %v, want ErrLeaseConflict", err)
	}

	t2, err := st.GetTask(ctx, "t-2")
	if err != nil {
		t.Fatalf("GetTask(t-2): %v", err)
	}
	if t2.State != domain.TaskQueued || t2.FenceToken != 0 || t2.Attempt != 0 {
		t.Fatalf("t-2 mutated despite rollback: %+v", t2)
	}
	if _, err := st.GetOperation(ctx, "op-claim-2-rolled-back"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected rolled-back operation to not exist, got err=%v", err)
	}
	if atts, err := st.ListTaskAttempts(ctx, "t-2"); err != nil || len(atts) != 0 {
		t.Fatalf("expected 0 attempts for rolled-back t-2, got %d (err=%v)", len(atts), err)
	}
	if obs, err := st.ListOutbox(ctx, store.OutboxFilter{TaskID: "t-2"}); err != nil || len(obs) != 0 {
		t.Fatalf("expected 0 outbox entries for rolled-back t-2, got %d (err=%v)", len(obs), err)
	}

	// 4. Releasing t-1's lease unlocks GPU-0 for t-2.
	if err := st.ReleaseLease(ctx, claim1.Lease.LeaseID, claim1.Lease.FenceToken, time.Now().UTC()); err != nil {
		t.Fatalf("ReleaseLease: %v", err)
	}
	claim2, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-2",
		LeaseOwner:   "neowarpd-1",
		ResourceID:   "GPU-0",
		ResourceKind: "gpu",
		OperationID:  "op-claim-2-ok",
		Payload:      map[string]any{"task": "t-2"},
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx(t-2 after release): %v", err)
	}
	if claim2.Task.State != domain.TaskRunning || claim2.Task.FenceToken != 1 {
		t.Fatalf("unexpected claim2 task: %+v", claim2.Task)
	}

	// 5. Full retry cycle on t-1: running -> verifying -> retry_wait -> queued -> re-claim
	// increments fence_token (1 -> 2) and attempt (1 -> 2), and refreshes lease.
	verifying := domain.TaskVerifying
	retryWait := domain.TaskRetryWait
	queued := domain.TaskQueued
	for _, next := range []domain.TaskState{verifying, retryWait, queued} {
		if _, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
			TaskID:     "t-1",
			FenceToken: 1,
			State:      &next,
		}); err != nil {
			t.Fatalf("transition t-1 -> %s: %v", next, err)
		}
	}

	// Re-claiming t-1 with an existing operation_id and mismatched payload rolls back cleanly.
	if _, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:      "t-1",
		LeaseOwner:  "neowarpd-2",
		OperationID: "op-claim-1",
		Payload:     map[string]any{"task": "t-1", "gpu": 999},
	}); !errors.Is(err, store.ErrOperationPayloadMismatch) {
		t.Fatalf("re-claim with mismatched operation payload err = %v, want ErrOperationPayloadMismatch", err)
	}
	t1Check, err := st.GetTask(ctx, "t-1")
	if err != nil || t1Check.State != domain.TaskQueued || t1Check.FenceToken != 1 {
		t.Fatalf("t-1 mutated after payload mismatch rollback: %+v err=%v", t1Check, err)
	}

	// Valid retry claim succeeds with fence=2 and attempt=2.
	claim1Retry, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-1",
		LeaseOwner:   "neowarpd-2",
		ResourceID:   "GPU-1",
		ResourceKind: "gpu",
		OperationID:  "op-claim-1-retry",
		Payload:      map[string]any{"task": "t-1", "attempt": 2},
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx(t-1 retry): %v", err)
	}
	if claim1Retry.Task.FenceToken != 2 || claim1Retry.Task.Attempt != 2 {
		t.Fatalf("expected fence=2 attempt=2 on retry, got %+v", claim1Retry.Task)
	}
	if atts, err := st.ListTaskAttempts(ctx, "t-1"); err != nil || len(atts) != 2 {
		t.Fatalf("expected 2 attempts for t-1, got %d (err=%v)", len(atts), err)
	}
}

func TestUpdateTaskWithFenceStrictCAS(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-fence", "t-fence")

	claim, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:     "t-fence",
		LeaseOwner: "neowarpd",
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx: %v", err)
	}

	verifying := domain.TaskVerifying
	succeeded := domain.TaskSucceeded
	resultRef := "artifacts/run-1/summary.json"

	// Stale/zero fence tokens must return ErrStaleFence.
	for _, badFence := range []uint64{0, 2, 99} {
		_, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
			TaskID:     "t-fence",
			FenceToken: badFence,
			State:      &verifying,
		})
		if !errors.Is(err, store.ErrStaleFence) {
			t.Fatalf("fence=%d err = %v, want ErrStaleFence", badFence, err)
		}
		if !errors.Is(err, domain.ErrStaleFenceToken) {
			t.Fatalf("fence=%d err = %v, want domain.ErrStaleFenceToken", badFence, err)
		}
	}

	// Invalid state transition with valid fence returns domain.ErrInvalidTaskTransition.
	if _, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
		TaskID:     "t-fence",
		FenceToken: claim.Task.FenceToken,
		State:      &succeeded, // running -> succeeded is disallowed (must pass verifying)
	}); !errors.Is(err, domain.ErrInvalidTaskTransition) {
		t.Fatalf("invalid transition err = %v, want domain.ErrInvalidTaskTransition", err)
	}

	// Valid transition running -> verifying with IncrementFence succeeds.
	upd1, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
		TaskID:         "t-fence",
		FenceToken:     1,
		State:          &verifying,
		ResultRef:      &resultRef,
		IncrementFence: true,
	})
	if err != nil {
		t.Fatalf("UpdateTaskWithFence(running->verifying): %v", err)
	}
	if upd1.State != domain.TaskVerifying || upd1.FenceToken != 2 || upd1.ResultRef != resultRef {
		t.Fatalf("unexpected upd1: %+v", upd1)
	}

	// Old fence=1 is now rejected!
	if _, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
		TaskID:     "t-fence",
		FenceToken: 1,
		State:      &succeeded,
	}); !errors.Is(err, store.ErrStaleFence) {
		t.Fatalf("stale fence=1 after bump err = %v, want ErrStaleFence", err)
	}

	// Current fence=2 transitions verifying -> succeeded.
	upd2, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
		TaskID:     "t-fence",
		FenceToken: 2,
		State:      &succeeded,
	})
	if err != nil {
		t.Fatalf("UpdateTaskWithFence(verifying->succeeded): %v", err)
	}
	if upd2.State != domain.TaskSucceeded {
		t.Fatalf("state = %q, want succeeded", upd2.State)
	}
}

func TestRecordOperationIdempotencyAndPayloadMismatch(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)

	// 1. Insert with nested keys in one order.
	op1, created1, err := st.RecordOperation(ctx, store.RecordOperationRequest{
		OperationID: "op-idemp-1",
		Kind:        "github.pr.create",
		PayloadJSON: `{"b": 2, "a": {"y": true, "x": [1, 2]}}`,
	})
	if err != nil {
		t.Fatalf("RecordOperation(1st): %v", err)
	}
	if !created1 {
		t.Fatal("expected created=true on first insert")
	}

	// 2. Retry with identical operation_id and semantically identical JSON (different key order/whitespace).
	op2, created2, err := st.RecordOperation(ctx, store.RecordOperationRequest{
		OperationID: "op-idemp-1",
		Kind:        "github.pr.create",
		PayloadJSON: `{"a":{"x":[1,2],"y":true},"b":2}`,
	})
	if err != nil {
		t.Fatalf("RecordOperation(2nd idempotent): %v", err)
	}
	if created2 {
		t.Fatal("expected created=false on idempotent no-op")
	}
	if op2.ID != op1.ID || op2.PayloadHash != op1.PayloadHash {
		t.Fatalf("idempotent retry mismatch: got %+v want %+v", op2, op1)
	}

	// 3. Reusing same operation_id with modified payload must return ErrOperationPayloadMismatch.
	_, _, err = st.RecordOperation(ctx, store.RecordOperationRequest{
		OperationID: "op-idemp-1",
		Kind:        "github.pr.create",
		PayloadJSON: `{"a":{"x":[1,3],"y":true},"b":2}`,
	})
	if !errors.Is(err, store.ErrOperationPayloadMismatch) {
		t.Fatalf("mismatched payload err = %v, want ErrOperationPayloadMismatch", err)
	}
	if !errors.Is(err, domain.ErrOperationPayloadMismatch) {
		t.Fatalf("mismatched payload err = %v, want domain.ErrOperationPayloadMismatch", err)
	}

	// 4. Update state and query back.
	if err := st.UpdateOperationState(
		ctx, "op-idemp-1", domain.OperationSucceeded, "pr#42", `{"url":"https://example.invalid/42"}`, "",
	); err != nil {
		t.Fatalf("UpdateOperationState: %v", err)
	}
	got, err := st.GetOperation(ctx, "op-idemp-1")
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	if got.State != domain.OperationSucceeded || got.ExternalEntityID != "pr#42" {
		t.Fatalf("unexpected operation after update: %+v", got)
	}
}

func TestAppendEventDedupAndReadEventsSince(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-ev", "t-ev")

	// 1. Insert first event.
	ev1, ins1, err := st.AppendEvent(ctx, store.Event{
		Source:        "runner-1",
		SourceSeq:     10,
		SchemaVersion: 1,
		EventType:     "job.started",
		GoalID:        "g-ev",
		TaskID:        "t-ev",
		PayloadJSON:   `{"pid":1234}`,
		Redacted:      true,
	})
	if err != nil {
		t.Fatalf("AppendEvent(1): %v", err)
	}
	if !ins1 || ev1.EventID <= 0 {
		t.Fatalf("expected inserted event, got ins=%v ev=%+v", ins1, ev1)
	}

	// 2. Duplicate (source, source_seq, schema_version) is idempotent no-op.
	evDup, insDup, err := st.AppendEvent(ctx, store.Event{
		Source:        "runner-1",
		SourceSeq:     10,
		SchemaVersion: 1,
		EventType:     "job.started",
		GoalID:        "g-ev",
		TaskID:        "t-ev",
		PayloadJSON:   `{"pid":9999}`,
		Redacted:      true,
	})
	if err != nil {
		t.Fatalf("AppendEvent(dup): %v", err)
	}
	if insDup || evDup.EventID != ev1.EventID || evDup.PayloadJSON != `{"pid":1234}` {
		t.Fatalf("expected original event on dedup, got ins=%v ev=%+v", insDup, evDup)
	}

	// 3. Different schema_version with same (source, source_seq) inserts a new row.
	evV2, insV2, err := st.AppendEvent(ctx, store.Event{
		Source:        "runner-1",
		SourceSeq:     10,
		SchemaVersion: 2,
		EventType:     "job.started",
		GoalID:        "g-ev",
		TaskID:        "t-ev",
		PayloadJSON:   `{"pid":1234,"v":2}`,
		Redacted:      true,
	})
	if err != nil || !insV2 || evV2.EventID <= ev1.EventID {
		t.Fatalf("expected new row for schema_version=2, got ins=%v ev=%+v err=%v", insV2, evV2, err)
	}

	// 4. FK violation must NOT be swallowed by ON CONFLICT DO NOTHING.
	if _, _, err := st.AppendEvent(ctx, store.Event{
		Source:        "runner-1",
		SourceSeq:     11,
		SchemaVersion: 1,
		EventType:     "orphan",
		GoalID:        "missing-goal",
		PayloadJSON:   `{}`,
	}); err == nil {
		t.Fatal("expected FK violation for missing goal_id, got nil")
	}

	// 5. ReadEventsSince streams strictly after cursor.
	all, err := st.ReadEventsSince(ctx, 0, store.EventFilter{GoalID: "g-ev"})
	if err != nil || len(all) != 2 {
		t.Fatalf("ReadEventsSince(0) = %d rows (err=%v), want 2", len(all), err)
	}
	afterFirst, err := st.ReadEventsSince(ctx, ev1.EventID, store.EventFilter{Source: "runner-1"})
	if err != nil || len(afterFirst) != 1 || afterFirst[0].EventID != evV2.EventID {
		t.Fatalf("ReadEventsSince(%d) = %+v (err=%v), want [%d]", ev1.EventID, afterFirst, err, evV2.EventID)
	}
}

func TestAll13TablesFullCRUDLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)

	// 1. goals
	seedGoalAndTasks(t, st, "g-full", "t-full")
	gotGoal, err := st.GetGoal(ctx, "g-full")
	if err != nil || gotGoal.Title != "Goal g-full" || len(gotGoal.AcceptanceCriteria) != 2 {
		t.Fatalf("GetGoal: %+v err=%v", gotGoal, err)
	}
	if err := st.UpdateGoalState(ctx, "g-full", domain.GoalPaused); err != nil {
		t.Fatalf("UpdateGoalState: %v", err)
	}
	goals, err := st.ListGoals(ctx, store.GoalFilter{WorkspaceID: "ws-main", State: domain.GoalPaused})
	if err != nil || len(goals) != 1 {
		t.Fatalf("ListGoals paused = %d (err=%v), want 1", len(goals), err)
	}

	// 2-6. ClaimTaskTx exercises operations, tasks, leases, task_attempts, outbox.
	claim, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-full",
		LeaseOwner:   "neowarpd",
		ResourceID:   "worktree-1",
		ResourceKind: "worktree",
		LeaseTTL:     2 * time.Minute,
		Now:          now,
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx: %v", err)
	}

	// Renew lease with valid fence, reject stale fence, and expire stale lease.
	if err := st.RenewLease(ctx, claim.Lease.LeaseID, 999, now.Add(5*time.Minute)); !errors.Is(err, store.ErrStaleFence) {
		t.Fatalf("RenewLease stale fence err = %v, want ErrStaleFence", err)
	}
	if err := st.RenewLease(ctx, claim.Lease.LeaseID, claim.Lease.FenceToken, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("RenewLease: %v", err)
	}
	expiredN, err := st.ExpireStaleLeases(ctx, now.Add(10*time.Minute))
	if err != nil || expiredN != 1 {
		t.Fatalf("ExpireStaleLeases = %d (err=%v), want 1", expiredN, err)
	}

	// Update task_attempt with PID/exit_code.
	exitZero := 0
	finAt := now.Add(30 * time.Second)
	att := claim.Attempt
	att.RunnerPID = 4242
	att.ProcessStartTime = 1700000001
	att.State = "succeeded"
	att.ExitCode = &exitZero
	att.FinishedAt = &finAt
	if err := st.UpdateTaskAttempt(ctx, att); err != nil {
		t.Fatalf("UpdateTaskAttempt: %v", err)
	}
	gotAtt, err := st.GetTaskAttempt(ctx, att.AttemptID)
	if err != nil || gotAtt.RunnerPID != 4242 || gotAtt.ExitCode == nil || *gotAtt.ExitCode != 0 {
		t.Fatalf("GetTaskAttempt: %+v err=%v", gotAtt, err)
	}

	// Update outbox status.
	dispAt := now.Add(time.Second)
	if err := st.UpdateOutboxStatus(ctx, claim.Outbox.OutboxID, store.OutboxDispatched, &dispAt); err != nil {
		t.Fatalf("UpdateOutboxStatus: %v", err)
	}
	gotOb, err := st.GetOutbox(ctx, claim.Outbox.OutboxID)
	if err != nil || gotOb.Status != store.OutboxDispatched || gotOb.DispatchedAt == nil {
		t.Fatalf("GetOutbox: %+v err=%v", gotOb, err)
	}

	// 7. events
	if _, inserted, err := st.AppendEvent(ctx, store.Event{
		Source:        "neowarpd",
		SourceSeq:     1,
		SchemaVersion: 1,
		EventType:     "task.claimed",
		GoalID:        "g-full",
		TaskID:        "t-full",
		PayloadJSON:   `{"fence":1}`,
		Redacted:      true,
		CreatedAt:     now,
	}); err != nil || !inserted {
		t.Fatalf("AppendEvent: inserted=%v err=%v", inserted, err)
	}

	// 8. sessions
	if err := st.CreateSession(ctx, store.SessionRecord{
		SessionID:         "sess-1",
		WorkspaceID:       "ws-main",
		GoalID:            "g-full",
		TaskID:            "t-full",
		Provider:          "codex",
		ProtocolTier:      rpcv1.ProtocolTierOfficialRPC,
		HostKind:          "wsl",
		HostID:            "Ubuntu-24.04",
		Cwd:               "/home/dev/repo",
		ProviderSessionID: "codex-abc",
		TranscriptPath:    "/home/dev/.codex/sessions/abc.jsonl",
		CapabilitiesJSON:  `{"new_session":true,"resume":true}`,
		State:             store.SessionActive,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess, err := st.GetSession(ctx, "sess-1")
	if err != nil || sess.ProtocolTier != rpcv1.ProtocolTierOfficialRPC || sess.HostID != "Ubuntu-24.04" {
		t.Fatalf("GetSession: %+v err=%v", sess, err)
	}
	sess.State = store.SessionSuspended
	if err := st.UpdateSession(ctx, sess); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	sessList, err := st.ListSessions(ctx, store.SessionFilter{
		WorkspaceID: "ws-main", State: store.SessionSuspended,
	})
	if err != nil || len(sessList) != 1 {
		t.Fatalf("ListSessions = %d (err=%v), want 1", len(sessList), err)
	}

	// 9. approvals
	expAt := now.Add(time.Hour)
	if err := st.CreateApproval(ctx, store.Approval{
		ApprovalID:    "appr-1",
		GoalID:        "g-full",
		TaskID:        "t-full",
		OperationID:   claim.Operation.OperationID,
		RiskLevel:     store.RiskL2,
		ActionSummary: "Push branch to origin",
		ScopeHash:     "sha256:scope1",
		Status:        store.ApprovalPending,
		ExpiresAt:     &expAt,
	}); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if err := st.ResolveApproval(
		ctx, "appr-1", store.ApprovalApproved, "user@local", "looks good", now.Add(2*time.Minute),
	); err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}
	if err := st.ResolveApproval(
		ctx, "appr-1", store.ApprovalRejected, "user@local", "too late", now.Add(3*time.Minute),
	); !errors.Is(err, store.ErrApprovalNotPending) {
		t.Fatalf("double ResolveApproval err = %v, want ErrApprovalNotPending", err)
	}
	appr, err := st.GetApproval(ctx, "appr-1")
	if err != nil || appr.Status != store.ApprovalApproved || appr.DecisionBy != "user@local" {
		t.Fatalf("GetApproval: %+v err=%v", appr, err)
	}

	// 10. research_specs (verify dirty_patch rejection!)
	envFP := domain.EnvFingerprint{
		InterpreterPath:    "/opt/venv/bin/python",
		PackagesFreezeHash: "sha256:pkgfreeze",
		CUDAVersion:        "12.4",
	}
	badSpec := store.ResearchSpecRecord{
		SpecID:                "sp-dirty",
		GoalID:                "g-full",
		QuestionID:            "q-1",
		QuestionText:          "Does lower LR improve val_loss?",
		HypothesisID:          "h-1",
		HypothesisStatement:   "LR 1e-4 reduces val_loss below 0.40",
		ControlledVariable:    "learning_rate",
		FalsificationCriteria: "val_loss >= 0.40",
		StopRule:              "max 3 runs",
		SnapshotMode:          domain.SnapshotDirtyPatch,
		SnapshotRef:           "dirty.diff",
		Env:                   envFP,
	}
	if err := st.CreateResearchSpec(ctx, badSpec); !errors.Is(err, domain.ErrDirtyPatchRejected) {
		t.Fatalf("dirty_patch spec err = %v, want domain.ErrDirtyPatchRejected", err)
	}

	goodSpec := badSpec
	goodSpec.SpecID = "sp-1"
	goodSpec.SnapshotMode = domain.SnapshotExpRef
	goodSpec.SnapshotRef = "refs/neowarp/exp/run-1"
	goodSpec.Datasets = []domain.DatasetRef{{
		DatasetID:        "ds-1",
		Path:             "/data/bench-v1",
		ManifestChecksum: "sha256:ds1",
		ReadOnly:         true,
	}}
	if err := st.CreateResearchSpec(ctx, goodSpec); err != nil {
		t.Fatalf("CreateResearchSpec: %v", err)
	}
	gotSpec, err := st.GetResearchSpec(ctx, "sp-1")
	if err != nil || len(gotSpec.Datasets) != 1 || gotSpec.Env.CUDAVersion != "12.4" {
		t.Fatalf("GetResearchSpec: %+v err=%v", gotSpec, err)
	}

	// 11. research_runs + 12. artifacts + conclusion FK RESTRICT
	if err := st.CreateResearchRun(ctx, store.ResearchRunRecord{
		RunID:            "run-1",
		SpecID:           "sp-1",
		TaskID:           "t-full",
		Status:           domain.RunSucceeded,
		IsBaseline:       true,
		SnapshotRef:      "refs/neowarp/exp/run-1",
		Env:              envFP,
		ExitCode:         &exitZero,
		AnomalyFlags:     []domain.AnomalyFlag{domain.AnomalyNaNMetric},
		ReproduceCommand: "python train.py --lr 1e-4",
		StartedAt:        now,
		FinishedAt:       &finAt,
	}); err != nil {
		t.Fatalf("CreateResearchRun: %v", err)
	}

	if err := st.CreateArtifact(ctx, store.Artifact{
		ArtifactID: "art-summary",
		GoalID:     "g-full",
		TaskID:     "t-full",
		RunID:      "run-1",
		Kind:       "summary_json",
		RelPath:    "runs/run-1/summary.json",
		MimeType:   "application/json",
		SizeBytes:  256,
		SHA256:     "abc123",
	}); err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}

	if err := st.RecordResearchConclusion(
		ctx,
		"run-1",
		"conc-1",
		"art-summary",
		"val_loss dropped from 0.45 to 0.37 across 100 steps",
		"Lower learning rate stabilized late-epoch gradients",
	); err != nil {
		t.Fatalf("RecordResearchConclusion: %v", err)
	}
	gotRun, err := st.GetResearchRun(ctx, "run-1")
	if err != nil || gotRun.ConclusionArtifactID != "art-summary" ||
		gotRun.ExperimentalObservation == "" || gotRun.ModelInterpretation == "" {
		t.Fatalf("GetResearchRun: %+v err=%v", gotRun, err)
	}
	// Deleting conclusion-referenced artifact must fail (FK RESTRICT).
	if err := st.DeleteArtifact(ctx, "art-summary"); err == nil {
		t.Fatal("expected FK RESTRICT when deleting conclusion-referenced artifact")
	}
	// Evicting artifact marks evicted=true and hides it from default ListArtifacts.
	if err := st.MarkArtifactEvicted(ctx, "art-summary"); err != nil {
		t.Fatalf("MarkArtifactEvicted: %v", err)
	}
	activeArts, err := st.ListArtifacts(ctx, store.ArtifactFilter{RunID: "run-1"})
	if err != nil || len(activeArts) != 0 {
		t.Fatalf("ListArtifacts(active only) = %d (err=%v), want 0", len(activeArts), err)
	}
	allArts, err := st.ListArtifacts(ctx, store.ArtifactFilter{RunID: "run-1", IncludeEvicted: true})
	if err != nil || len(allArts) != 1 || !allArts[0].Evicted {
		t.Fatalf("ListArtifacts(include evicted) = %+v (err=%v)", allArts, err)
	}

	// 13. metrics (including explicit NaN and +Inf marking)
	recorded, err := st.RecordMetricsBatch(ctx, []store.MetricRecord{
		{
			MetricSample: domain.MetricSample{
				RunID:      "run-1",
				ArtifactID: "art-summary",
				Name:       "val_loss",
				Step:       10,
				Value:      0.45,
				Source:     domain.MetricSourceJSONL,
				RecordedAt: now,
			},
		},
		{
			MetricSample: domain.MetricSample{
				RunID:      "run-1",
				Name:       "val_loss",
				Step:       20,
				Value:      math.NaN(),
				Source:     domain.MetricSourceSummary,
				RecordedAt: now.Add(time.Second),
			},
		},
		{
			MetricSample: domain.MetricSample{
				RunID:      "run-1",
				Name:       "val_loss",
				Step:       30,
				Value:      math.Inf(1),
				Source:     domain.MetricSourceStdoutRegex,
				RecordedAt: now.Add(2 * time.Second),
			},
		},
	})
	if err != nil || len(recorded) != 3 {
		t.Fatalf("RecordMetricsBatch = %d (err=%v), want 3", len(recorded), err)
	}
	minStep := int64(15)
	metrics, err := st.ListMetrics(ctx, store.MetricFilter{
		RunID:   "run-1",
		Name:    "val_loss",
		MinStep: &minStep,
	})
	if err != nil || len(metrics) != 2 {
		t.Fatalf("ListMetrics(step>=15) = %d (err=%v), want 2", len(metrics), err)
	}
	if !metrics[0].IsNaN || !metrics[1].IsNaN {
		t.Fatalf("expected NaN/Inf metrics to have is_nan=true, got %+v", metrics)
	}
}

func TestConcurrentReadersAndWriters(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-conc", "t-conc")

	var wg sync.WaitGroup
	errCh := make(chan error, 16)

	// 4 concurrent writer goroutines appending distinct events.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			src := fmt.Sprintf("worker-%d", worker)
			for seq := int64(0); seq < 15; seq++ {
				if _, _, err := st.AppendEvent(ctx, store.Event{
					Source:        src,
					SourceSeq:     seq,
					SchemaVersion: 1,
					EventType:     "tick",
					GoalID:        "g-conc",
					TaskID:        "t-conc",
					PayloadJSON:   `{"ok":true}`,
					Redacted:      true,
				}); err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}

	// 4 concurrent reader goroutines streaming events from the read-only pool.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := st.ReadEventsSince(ctx, 0, store.EventFilter{GoalID: "g-conc"}); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent reader/writer error: %v", err)
	}

	all, err := st.ReadEventsSince(ctx, 0, store.EventFilter{GoalID: "g-conc"})
	if err != nil {
		t.Fatalf("ReadEventsSince final: %v", err)
	}
	if len(all) != 60 {
		t.Fatalf("total events = %d, want 60", len(all))
	}
}

func TestTransitionTaskPreClaimLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	now := time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)

	if err := st.CreateGoal(ctx, domain.Goal{
		GoalID:      "g-pre",
		WorkspaceID: "ws-main",
		Title:       "Pre-claim transitions",
		State:       domain.GoalActive,
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}

	makeTask := func(id string, state domain.TaskState) {
		if err := st.CreateTask(ctx, store.TaskRecord{
			Task: domain.Task{
				TaskID:      id,
				GoalID:      "g-pre",
				Kind:        "code",
				SpecVersion: 1,
				State:       state,
			},
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}
	makeTask("t-blk-q", domain.TaskBlocked)
	makeTask("t-blk-skip", domain.TaskBlocked)
	makeTask("t-cancel", domain.TaskQueued)

	// UpdateTaskWithFence MUST still reject fence_token == 0 for worker write-backs.
	queued := domain.TaskQueued
	if _, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
		TaskID:     "t-blk-q",
		FenceToken: 0,
		State:      &queued,
	}); !errors.Is(err, store.ErrStaleFence) {
		t.Fatalf("UpdateTaskWithFence(fence=0) err = %v, want ErrStaleFence", err)
	}

	// Disallowed transition blocked -> running is rejected by state machine.
	if _, err := st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:     "t-blk-q",
		FromState:  domain.TaskBlocked,
		ToState:    domain.TaskRunning,
		FenceToken: 0,
	}); !errors.Is(err, domain.ErrInvalidTaskTransition) {
		t.Fatalf("blocked -> running err = %v, want domain.ErrInvalidTaskTransition", err)
	}

	// Wrong FromState CAS fails.
	if _, err := st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:     "t-blk-q",
		FromState:  domain.TaskQueued,
		ToState:    domain.TaskCancelled,
		FenceToken: 0,
	}); !errors.Is(err, domain.ErrInvalidTaskTransition) {
		t.Fatalf("wrong FromState err = %v, want domain.ErrInvalidTaskTransition", err)
	}

	// Wrong FenceToken CAS fails with ErrStaleFence.
	if _, err := st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:     "t-blk-q",
		FromState:  domain.TaskBlocked,
		ToState:    domain.TaskQueued,
		FenceToken: 1,
	}); !errors.Is(err, store.ErrStaleFence) {
		t.Fatalf("wrong FenceToken err = %v, want ErrStaleFence", err)
	}

	// 1. blocked -> queued -> waiting_resource (with next_wakeup_at) -> queued (cleared) -> blocked.
	t1, err := st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:     "t-blk-q",
		FromState:  domain.TaskBlocked,
		ToState:    domain.TaskQueued,
		FenceToken: 0,
		Now:        now,
	})
	if err != nil || t1.State != domain.TaskQueued || t1.FenceToken != 0 {
		t.Fatalf("blocked -> queued: %+v err=%v", t1, err)
	}

	wakeup := now.Add(30 * time.Second)
	t1, err = st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:       "t-blk-q",
		FromState:    domain.TaskQueued,
		ToState:      domain.TaskWaitingResource,
		FenceToken:   0,
		NextWakeupAt: &wakeup,
		Now:          now,
	})
	if err != nil || t1.State != domain.TaskWaitingResource || t1.NextWakeupAt == nil {
		t.Fatalf("queued -> waiting_resource: %+v err=%v", t1, err)
	}

	t1, err = st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:            "t-blk-q",
		FromState:         domain.TaskWaitingResource,
		ToState:           domain.TaskQueued,
		FenceToken:        0,
		ClearNextWakeupAt: true,
		Now:               now.Add(time.Minute),
	})
	if err != nil || t1.State != domain.TaskQueued || t1.NextWakeupAt != nil {
		t.Fatalf("waiting_resource -> queued: %+v err=%v", t1, err)
	}

	t1, err = st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:     "t-blk-q",
		FromState:  domain.TaskQueued,
		ToState:    domain.TaskBlocked,
		FenceToken: 0,
	})
	if err != nil || t1.State != domain.TaskBlocked {
		t.Fatalf("queued -> blocked: %+v err=%v", t1, err)
	}

	// 2. blocked -> skipped.
	tSkip, err := st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:     "t-blk-skip",
		FromState:  domain.TaskBlocked,
		ToState:    domain.TaskSkipped,
		FenceToken: 0,
	})
	if err != nil || tSkip.State != domain.TaskSkipped {
		t.Fatalf("blocked -> skipped: %+v err=%v", tSkip, err)
	}

	// 3. queued -> cancelled.
	tCan, err := st.TransitionTask(ctx, store.TaskTransitionRequest{
		TaskID:     "t-cancel",
		FromState:  domain.TaskQueued,
		ToState:    domain.TaskCancelled,
		FenceToken: 0,
	})
	if err != nil || tCan.State != domain.TaskCancelled {
		t.Fatalf("queued -> cancelled: %+v err=%v", tCan, err)
	}
}

func TestClaimTaskTxRejectsFrozenLeaseUntilReleased(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-frz", "t-frz-1", "t-frz-2")

	// Claim t-frz-1 on GPU-0 with explicit lease_id, then freeze the lease (outcome_unknown).
	claim1, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-frz-1",
		LeaseOwner:   "neowarpd",
		LeaseID:      "lease-gpu-0",
		ResourceID:   "GPU-0",
		ResourceKind: "gpu",
		LeaseTTL:     5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx(t-frz-1): %v", err)
	}
	if err := st.UpdateLeaseState(ctx, claim1.Lease.LeaseID, store.LeaseFrozen, nil); err != nil {
		t.Fatalf("UpdateLeaseState(frozen): %v", err)
	}

	// Move t-frz-1 back to queued while lease-gpu-0 remains frozen.
	for _, next := range []domain.TaskState{
		domain.TaskOutcomeUnknown,
		domain.TaskVerifying,
		domain.TaskRetryWait,
		domain.TaskQueued,
	} {
		if _, err := st.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
			TaskID:     "t-frz-1",
			FenceToken: 1,
			State:      &next,
		}); err != nil {
			t.Fatalf("transition t-frz-1 -> %s: %v", next, err)
		}
	}

	// 1. Re-claiming SAME task_id with SAME frozen lease_id MUST fail with ErrLeaseConflict.
	if _, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-frz-1",
		LeaseOwner:   "neowarpd",
		LeaseID:      "lease-gpu-0",
		ResourceID:   "GPU-0",
		ResourceKind: "gpu",
	}); !errors.Is(err, store.ErrLeaseConflict) {
		t.Fatalf("re-claim same lease_id while frozen err = %v, want ErrLeaseConflict", err)
	}

	// 2. Re-claiming SAME task_id with NEW lease_id on SAME frozen resource_id MUST fail too.
	if _, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-frz-1",
		LeaseOwner:   "neowarpd",
		ResourceID:   "GPU-0",
		ResourceKind: "gpu",
	}); !errors.Is(err, store.ErrLeaseConflict) {
		t.Fatalf("re-claim same resource_id while frozen err = %v, want ErrLeaseConflict", err)
	}

	// 3. Different task claiming frozen GPU-0 MUST fail with ErrLeaseConflict.
	if _, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-frz-2",
		LeaseOwner:   "neowarpd",
		ResourceID:   "GPU-0",
		ResourceKind: "gpu",
	}); !errors.Is(err, store.ErrLeaseConflict) {
		t.Fatalf("other task claiming frozen GPU-0 err = %v, want ErrLeaseConflict", err)
	}

	// Confirm lease is STILL frozen and t-frz-1 is STILL queued.
	gotLease, err := st.GetLease(ctx, "lease-gpu-0")
	if err != nil || gotLease.State != store.LeaseFrozen {
		t.Fatalf("expected lease-gpu-0 to stay frozen, got %+v err=%v", gotLease, err)
	}
	gotTask, err := st.GetTask(ctx, "t-frz-1")
	if err != nil || gotTask.State != domain.TaskQueued || gotTask.FenceToken != 1 {
		t.Fatalf("expected t-frz-1 unchanged after frozen conflict, got %+v err=%v", gotTask, err)
	}

	// 4. Releasing the frozen lease after reconciliation unblocks claiming.
	now := time.Now().UTC()
	if err := st.ReleaseLease(ctx, "lease-gpu-0", claim1.Lease.FenceToken, now); err != nil {
		t.Fatalf("ReleaseLease(frozen): %v", err)
	}
	claim2, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:       "t-frz-2",
		LeaseOwner:   "neowarpd",
		ResourceID:   "GPU-0",
		ResourceKind: "gpu",
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx(t-frz-2 after release): %v", err)
	}
	if claim2.Lease.State != store.LeaseActive {
		t.Fatalf("expected active lease for t-frz-2, got %+v", claim2.Lease)
	}

	// 5. UpdateLeaseState attempting to re-activate released lease-gpu-0 while GPU-0 is active
	// must map the unique constraint error to ErrLeaseConflict.
	if err := st.UpdateLeaseState(ctx, "lease-gpu-0", store.LeaseActive, nil); !errors.Is(err, store.ErrLeaseConflict) {
		t.Fatalf("UpdateLeaseState conflict err = %v, want ErrLeaseConflict", err)
	}
}

func TestClaimTaskTxClearsNextWakeupAt(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	now := time.Date(2026, 12, 12, 7, 0, 0, 0, time.UTC)
	pastWakeup := now.Add(-time.Minute)

	if err := st.CreateGoal(ctx, domain.Goal{
		GoalID:      "g-wu",
		WorkspaceID: "ws-main",
		Title:       "Wakeup clear test",
		State:       domain.GoalActive,
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	if err := st.CreateTask(ctx, store.TaskRecord{
		Task: domain.Task{
			TaskID:      "t-wu",
			GoalID:      "g-wu",
			Kind:        "code",
			SpecVersion: 1,
			State:       domain.TaskQueued,
		},
		NextWakeupAt: &pastWakeup,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	due, err := st.ListTasks(ctx, store.TaskFilter{GoalID: "g-wu", WakeupBefore: &now})
	if err != nil || len(due) != 1 {
		t.Fatalf("ListTasks(WakeupBefore) before claim = %d (err=%v), want 1", len(due), err)
	}

	claim, err := st.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:     "t-wu",
		LeaseOwner: "neowarpd",
		Now:        now,
	})
	if err != nil {
		t.Fatalf("ClaimTaskTx: %v", err)
	}
	if claim.Task.NextWakeupAt != nil {
		t.Fatalf("expected claim.Task.NextWakeupAt == nil, got %v", claim.Task.NextWakeupAt)
	}

	persisted, err := st.GetTask(ctx, "t-wu")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if persisted.NextWakeupAt != nil {
		t.Fatalf("expected persisted NextWakeupAt == nil, got %v", persisted.NextWakeupAt)
	}

	dueAfter, err := st.ListTasks(ctx, store.TaskFilter{GoalID: "g-wu", WakeupBefore: &now})
	if err != nil || len(dueAfter) != 0 {
		t.Fatalf("ListTasks(WakeupBefore) after claim = %d (err=%v), want 0", len(dueAfter), err)
	}
}
