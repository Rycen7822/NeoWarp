package chaos_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/broker"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type gatedDispatcher struct {
	mu           sync.Mutex
	dispatched   []domain.Task
	dispatchCnt  atomic.Int64
	dispatchedCh chan domain.Task
	jobPrefix    string
}

func newGatedDispatcher(prefix string) *gatedDispatcher {
	return &gatedDispatcher{
		dispatchedCh: make(chan domain.Task, 16),
		jobPrefix:    prefix,
	}
}

func (d *gatedDispatcher) Dispatch(
	_ context.Context, task domain.Task, _ scheduler.OutboxEntry,
) (string, error) {
	n := d.dispatchCnt.Add(1)
	d.mu.Lock()
	d.dispatched = append(d.dispatched, task)
	d.mu.Unlock()
	select {
	case d.dispatchedCh <- task:
	default:
	}
	return d.jobPrefix + "-" + task.TaskID + "-" + string(rune('0'+n)), nil
}

type stubCanceller struct {
	stopCount atomic.Int32
	killCount atomic.Int32
}

func (s *stubCanceller) Stop(_ context.Context, _ domain.Task) error {
	s.stopCount.Add(1)
	return nil
}

func (s *stubCanceller) Kill(_ context.Context, _ domain.Task) error {
	s.killCount.Add(1)
	return nil
}

// TestChaos1_GUIKillTaskSurvival verifies ADE §7.1 & §12.2:
// Real neowarpd IPC server + scheduler + SQLite store.Store; GUI client #1
// submits a task and abruptly drops its IPC connection; the task persists and
// completes in neowarpd; GUI client #2 connects and seamlessly observes state.
func TestChaos1_GUIKillTaskSurvival(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "automation.db")
	sqlStore, err := store.Open(ctx, store.OpenOptions{
		Path:             dbPath,
		DisableDiskGuard: true,
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	disp := newGatedDispatcher("job-c1")
	eng := scheduler.NewEngine(newSQLiteSchedulerStore(sqlStore), scheduler.EngineConfig{
		OwnerID:    "neowarpd-chaos1",
		Dispatcher: disp,
	})

	engCtx, engCancel := context.WithCancel(ctx)
	engDone := make(chan error, 1)
	go func() { engDone <- eng.Run(engCtx) }()
	defer func() {
		engCancel()
		<-engDone
	}()

	ep, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		t.Fatalf("ipc.DefaultEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("ipc.Listen: %v", err)
	}
	srv := newDaemonIPCServer(eng, dataDir)
	srvCtx, srvCancel := context.WithCancel(ctx)
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(srvCtx, ln) }()
	defer func() {
		srvCancel()
		_ = ln.Close()
		<-srvDone
	}()

	// GUI Client #1 connects, shakes hands, creates Goal + Task, and drops abruptly.
	client1, err := ipc.Dial(ctx, ep, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("client1 dial: %v", err)
	}
	if _, err := client1.Hello(ctx, "neowarp-gui-1", "1.0.0-test"); err != nil {
		t.Fatalf("client1 hello: %v", err)
	}

	var createdGoal domain.Goal
	if err := client1.Call(ctx, rpcv1.MethodGoalCreate, domain.Goal{
		GoalID:      "goal-c1",
		WorkspaceID: "ws-chaos",
		Title:       "Survive GUI crash",
		State:       domain.GoalActive,
	}, &createdGoal); err != nil {
		t.Fatalf("goal.create: %v", err)
	}

	var createdTask domain.Task
	if err := client1.Call(ctx, rpcv1.MethodTaskCreate, domain.Task{
		TaskID:      "task-c1",
		GoalID:      "goal-c1",
		Kind:        "shell.run",
		SpecVersion: 1,
	}, &createdTask); err != nil {
		t.Fatalf("task.create: %v", err)
	}

	// Wait until scheduler claims and dispatches the task.
	var claimed domain.Task
	select {
	case claimed = <-disp.dispatchedCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for scheduler dispatch")
	}
	if claimed.TaskID != "task-c1" || claimed.FenceToken != 1 {
		t.Fatalf("unexpected claimed task: %+v", claimed)
	}

	// Simulate abrupt GUI kill by dropping client1 connection.
	if err := client1.Close(); err != nil {
		t.Fatalf("client1 abrupt close: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		return srv.AttachedClients() == 0
	}, "server to observe client1 disconnect")

	// Task must still be running in SQLite despite GUI death.
	mid, err := sqlStore.GetTask(ctx, "task-c1")
	if err != nil {
		t.Fatalf("GetTask after GUI drop: %v", err)
	}
	if mid.State != domain.TaskRunning || mid.FenceToken != 1 {
		t.Fatalf("expected running fence=1 after GUI drop, got state=%s fence=%d",
			mid.State, mid.FenceToken)
	}

	// Runner completes task while no GUI client is attached.
	if _, err := eng.ReportTaskVerifying(
		ctx, "task-c1", claimed.FenceToken, "artifact://c1-out",
	); err != nil {
		t.Fatalf("ReportTaskVerifying: %v", err)
	}
	if _, err := eng.ReportTaskSucceeded(
		ctx, "task-c1", claimed.FenceToken, "artifact://c1-out",
	); err != nil {
		t.Fatalf("ReportTaskSucceeded: %v", err)
	}

	// GUI Client #2 connects fresh and observes completed state seamlessly.
	client2, err := ipc.Dial(ctx, ep, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("client2 dial: %v", err)
	}
	defer func() { _ = client2.Close() }()

	hello2, err := client2.Hello(ctx, "neowarp-gui-2", "1.0.0-test")
	if err != nil {
		t.Fatalf("client2 hello: %v", err)
	}
	if hello2.Server != "neowarpd" {
		t.Fatalf("unexpected server name: %q", hello2.Server)
	}

	var gotTask domain.Task
	if err := client2.Call(ctx, rpcv1.MethodTaskGet, map[string]string{
		"task_id": "task-c1",
	}, &gotTask); err != nil {
		t.Fatalf("client2 task.get: %v", err)
	}
	if gotTask.State != domain.TaskSucceeded {
		t.Fatalf("client2 observed state=%s, want succeeded", gotTask.State)
	}
	if gotTask.ResultRef != "artifact://c1-out" || gotTask.Attempt != 1 {
		t.Fatalf("unexpected task result/attempt: ref=%q attempt=%d",
			gotTask.ResultRef, gotTask.Attempt)
	}

	var status rpcv1.DaemonStatusResult
	if err := client2.Call(ctx, rpcv1.MethodDaemonStatus, nil, &status); err != nil {
		t.Fatalf("client2 daemon.status: %v", err)
	}
	if status.ActiveTasks != 0 || status.ActiveLeases != 0 {
		t.Fatalf("expected 0 active tasks/leases after completion, got tasks=%d leases=%d",
			status.ActiveTasks, status.ActiveLeases)
	}
}

// TestChaos2_DaemonCrashMidClaimOutboxReconcileAndFenceCAS verifies:
// Claiming a task writes a pending outbox row while the runner journal already
// records a running job. After neowarpd crashes and restarts on the same SQLite
// DB and journal, ReconcileOutbox attaches to the existing job with 0 duplicate
// dispatches and 0 double task ownership, and stale fence write-backs fail CAS.
func TestChaos2_DaemonCrashMidClaimOutboxReconcileAndFenceCAS(t *testing.T) {
	ctx := context.Background()
	clk := newManualClock(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "automation.db")
	journalPath := filepath.Join(dir, "runner.jsonl")

	// Phase 1: Initial daemon claims task into pending outbox; runner starts job
	// and journals it, then daemon crashes BEFORE MarkOutboxDispatched.
	store1, err := store.Open(ctx, store.OpenOptions{
		Path:             dbPath,
		DisableDiskGuard: true,
		Now:              clk.Now,
	})
	if err != nil {
		t.Fatalf("open store1: %v", err)
	}
	schedStore1 := newSQLiteSchedulerStore(store1)
	if err := schedStore1.CreateGoal(ctx, domain.Goal{
		GoalID:      "goal-c2",
		WorkspaceID: "ws-c2",
		Title:       "Outbox crash reconcile",
		State:       domain.GoalActive,
		CreatedAt:   clk.Now(),
		UpdatedAt:   clk.Now(),
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	if err := schedStore1.CreateTask(ctx, domain.Task{
		TaskID:      "task-c2",
		GoalID:      "goal-c2",
		Kind:        "train.step",
		SpecVersion: 1,
		State:       domain.TaskQueued,
		CreatedAt:   clk.Now(),
		UpdatedAt:   clk.Now(),
	}, nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	claim, err := schedStore1.ClaimTask(ctx, scheduler.ClaimRequest{
		TaskID:        "task-c2",
		LeaseOwner:    "neowarpd-pid-1",
		LeaseDeadline: clk.Now().Add(5 * time.Minute),
		Target:        "runner",
		Action:        "dispatch",
		PayloadJSON:   []byte(`{"task_id":"task-c2","attempt":1}`),
		Now:           clk.Now(),
	})
	if err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}
	if claim.Outbox.Status != scheduler.OutboxPending || claim.Task.FenceToken != 1 {
		t.Fatalf("expected pending outbox fence=1, got status=%s fence=%d",
			claim.Outbox.Status, claim.Task.FenceToken)
	}

	// Runner already received dispatch and wrote fsynced journal record before crash.
	j1, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("open journal1: %v", err)
	}
	if err := j1.Append(ctx, runner.JournalRecord{
		JobID:            "job-c2-live",
		OperationID:      claim.Outbox.OperationID,
		FenceToken:       claim.Task.FenceToken,
		PID:              4242,
		ProcessStartTime: 999001,
		StartedAt:        clk.Now(),
		State:            runner.JobRunning,
	}); err != nil {
		t.Fatalf("journal1.Append: %v", err)
	}

	// Simulate abrupt daemon crash & restart by closing both handles.
	if err := j1.Close(); err != nil {
		t.Fatalf("close journal1: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	// Phase 2: Reopen exact same SQLite DB and runner journal on restarted daemon.
	store2, err := store.Open(ctx, store.OpenOptions{
		Path:             dbPath,
		DisableDiskGuard: true,
		Now:              clk.Now,
	})
	if err != nil {
		t.Fatalf("reopen store2: %v", err)
	}
	defer func() { _ = store2.Close() }()

	j2, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("reopen journal2: %v", err)
	}
	defer func() { _ = j2.Close() }()

	liveInspector := journal.ProcessInspectorFunc(
		func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
			if pid == 4242 {
				return runner.ProcessIdentity{PID: 4242, StartTime: 999001}, true, nil
			}
			return runner.ProcessIdentity{}, false, nil
		},
	)

	disp2 := newGatedDispatcher("dup-check")
	eng2 := scheduler.NewEngine(newSQLiteSchedulerStore(store2), scheduler.EngineConfig{
		OwnerID:    "neowarpd-pid-2",
		Clock:      clk.Now,
		Dispatcher: disp2,
		Journal:    j2,
		Inspector:  liveInspector,
	})

	rep, err := eng2.ReconcileOutbox(ctx)
	if err != nil {
		t.Fatalf("ReconcileOutbox: %v", err)
	}
	if rep.Scanned != 1 || len(rep.AttachedRunning) != 1 || rep.AttachedRunning[0] != "task-c2" {
		t.Fatalf("unexpected reconcile report: %+v", rep)
	}
	if len(rep.NeedsDispatch) != 0 {
		t.Fatalf("expected 0 needs_dispatch, got %+v", rep.NeedsDispatch)
	}

	// Run a scheduling step to verify ZERO duplicate dispatches occur.
	if _, _, err := eng2.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce after reconcile: %v", err)
	}
	if got := disp2.dispatchCnt.Load(); got != 0 {
		t.Fatalf("duplicate dispatch detected: got %d dispatches, want 0", got)
	}

	// Verify single ownership: 1 attempt, 1 active lease, reconciled outbox, bound job_id.
	taskAfter, err := store2.GetTask(ctx, "task-c2")
	if err != nil {
		t.Fatalf("GetTask after reconcile: %v", err)
	}
	if taskAfter.State != domain.TaskRunning || taskAfter.RunnerJobID != "job-c2-live" {
		t.Fatalf("expected running attached to job-c2-live, got state=%s job=%q",
			taskAfter.State, taskAfter.RunnerJobID)
	}
	attempts, err := store2.ListTaskAttempts(ctx, "task-c2")
	if err != nil || len(attempts) != 1 {
		t.Fatalf("expected exactly 1 attempt (0 double ownership), got %d (err=%v)",
			len(attempts), err)
	}
	pendingOutbox, err := store2.ListOutbox(ctx, store.OutboxFilter{Status: store.OutboxPending})
	if err != nil || len(pendingOutbox) != 0 {
		t.Fatalf("expected 0 pending outbox rows after reconcile, got %d (err=%v)",
			len(pendingOutbox), err)
	}
	obRow, err := store2.GetOutbox(ctx, claim.Outbox.OutboxID)
	if err != nil || obRow.Status != store.OutboxReconciled {
		t.Fatalf("expected outbox status=reconciled, got %s (err=%v)", obRow.Status, err)
	}

	// Verify strict fence_token CAS rejection on stale / invalid write-backs.
	if _, err := eng2.ReportTaskVerifying(ctx, "task-c2", 0, "stale-0"); !errors.Is(
		err, domain.ErrStaleFenceToken,
	) {
		t.Fatalf("expected ErrStaleFenceToken for fence=0, got %v", err)
	}
	if _, err := eng2.ReportTaskVerifying(ctx, "task-c2", 99, "stale-99"); !errors.Is(
		err, domain.ErrStaleFenceToken,
	) {
		t.Fatalf("expected ErrStaleFenceToken for fence=99, got %v", err)
	}

	// Increment fence via CAS (simulating superseding owner) and verify old fence=1 fails.
	verifying := domain.TaskVerifying
	upgraded, err := store2.UpdateTaskWithFence(ctx, store.TaskFenceUpdate{
		TaskID:         "task-c2",
		FenceToken:     1,
		State:          &verifying,
		IncrementFence: true,
		Now:            clk.Now(),
	})
	if err != nil || upgraded.FenceToken != 2 {
		t.Fatalf("expected fence upgrade 1->2, got fence=%d err=%v", upgraded.FenceToken, err)
	}
	if _, err := eng2.ReportTaskSucceeded(ctx, "task-c2", 1, "stale-old-fence"); !errors.Is(
		err, domain.ErrStaleFenceToken,
	) {
		t.Fatalf("stale fence=1 write-back must fail CAS, got %v", err)
	}
	// Current fence=2 succeeds cleanly.
	doneTask, err := eng2.ReportTaskSucceeded(ctx, "task-c2", 2, "valid-fence-2")
	if err != nil || doneTask.State != domain.TaskSucceeded {
		t.Fatalf("valid fence=2 write-back failed: state=%s err=%v", doneTask.State, err)
	}
}

// TestChaos3_RunnerCrashAndPIDReuseGuard verifies ADE §7.1 & §12.2:
// Journal records (job_id, operation_id, fence_token, pid, process_start_time).
// When the runner crashes and the OS reuses the exact same PID for an unrelated
// process with a different start_time, both scheduler and journal reconcilers
// refuse false PID claims and never misidentify the unrelated process.
func TestChaos3_RunnerCrashAndPIDReuseGuard(t *testing.T) {
	ctx := context.Background()
	clk := newManualClock(time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC))

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "automation.db")
	journalPath := filepath.Join(dir, "runner.jsonl")

	sqlStore, err := store.Open(ctx, store.OpenOptions{
		Path:             dbPath,
		DisableDiskGuard: true,
		Now:              clk.Now,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	schedStore := newSQLiteSchedulerStore(sqlStore)
	if err := schedStore.CreateGoal(ctx, domain.Goal{
		GoalID:      "goal-c3",
		WorkspaceID: "ws-c3",
		Title:       "PID reuse guard",
		State:       domain.GoalActive,
		CreatedAt:   clk.Now(),
		UpdatedAt:   clk.Now(),
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	if err := schedStore.CreateTask(ctx, domain.Task{
		TaskID:      "task-c3",
		GoalID:      "goal-c3",
		Kind:        "gpu.train",
		SpecVersion: 1,
		State:       domain.TaskQueued,
		ResourceClaims: []domain.ResourceClaim{
			{ResourceID: "gpu:nvml:gpu-33333333-3333-3333-3333-333333333333", Kind: "gpu", Exclusive: true},
		},
		CreatedAt: clk.Now(),
		UpdatedAt: clk.Now(),
	}, nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	claim, err := schedStore.ClaimTask(ctx, scheduler.ClaimRequest{
		TaskID:        "task-c3",
		LeaseOwner:    "neowarpd-c3",
		LeaseDeadline: clk.Now().Add(5 * time.Minute),
		Target:        "runner",
		Action:        "dispatch",
		Now:           clk.Now(),
	})
	if err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}

	// Write valid running record, then append a torn trailing crash line.
	j1, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("open journal1: %v", err)
	}
	const reusedPID = 7777
	const originalStartTime uint64 = 111111111
	const unrelatedStartTime uint64 = 222222222

	if err := j1.Append(ctx, runner.JournalRecord{
		JobID:            "job-c3-crashed",
		OperationID:      claim.Outbox.OperationID,
		FenceToken:       claim.Task.FenceToken,
		PID:              reusedPID,
		ProcessStartTime: originalStartTime,
		StartedAt:        clk.Now(),
		State:            runner.JobRunning,
	}); err != nil {
		t.Fatalf("journal1.Append: %v", err)
	}
	if err := j1.Close(); err != nil {
		t.Fatalf("journal1.Close: %v", err)
	}

	// Simulate runner mid-write crash by appending a half-written JSON tail.
	f, err := os.OpenFile(journalPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open journal for torn tail: %v", err)
	}
	if _, err := f.WriteString(`{"v":1,"job_id":"job-c3-crashed","state":"exi`); err != nil {
		_ = f.Close()
		t.Fatalf("write torn tail: %v", err)
	}
	_ = f.Close()

	// Reopen journal: torn tail must be cleanly truncated while preserving the valid record.
	j2, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("reopen journal2 after torn tail: %v", err)
	}
	defer func() { _ = j2.Close() }()
	if j2.Stats().TruncatedBytes == 0 {
		t.Fatal("expected torn trailing crash bytes to be truncated on replay")
	}

	// OS reused exact same PID 7777 with a DIFFERENT ProcessStartTime!
	pidReusedInspector := journal.ProcessInspectorFunc(
		func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
			if pid == reusedPID {
				return runner.ProcessIdentity{
					PID:       reusedPID,
					StartTime: unrelatedStartTime,
				}, true, nil
			}
			return runner.ProcessIdentity{}, false, nil
		},
	)

	// Verify direct identity equality rejects PID-only match.
	origID := runner.ProcessIdentity{PID: reusedPID, StartTime: originalStartTime}
	newID := runner.ProcessIdentity{PID: reusedPID, StartTime: unrelatedStartTime}
	if origID.Same(newID) {
		t.Fatal("ProcessIdentity.Same must reject matching PID with differing StartTime")
	}

	// 1. Scheduler outbox reconciliation MUST refuse false PID claim and freeze leases.
	eng := scheduler.NewEngine(schedStore, scheduler.EngineConfig{
		OwnerID:   "neowarpd-c3-restarted",
		Clock:     clk.Now,
		Journal:   j2,
		Inspector: pidReusedInspector,
	})
	obRep, err := eng.ReconcileOutbox(ctx)
	if err != nil {
		t.Fatalf("ReconcileOutbox: %v", err)
	}
	if len(obRep.AttachedRunning) != 0 {
		t.Fatalf("reconciler falsely attached to reused PID: %+v", obRep.AttachedRunning)
	}
	if len(obRep.MarkedUnknown) != 1 || obRep.MarkedUnknown[0] != "task-c3" {
		t.Fatalf("expected task-c3 marked outcome_unknown, got %+v", obRep)
	}

	gotTask, err := sqlStore.GetTask(ctx, "task-c3")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if gotTask.State != domain.TaskOutcomeUnknown {
		t.Fatalf("expected task state=outcome_unknown, got %s", gotTask.State)
	}
	leases, err := sqlStore.ListLeases(ctx, store.LeaseFilter{TaskID: "task-c3"})
	if err != nil || len(leases) == 0 {
		t.Fatalf("ListLeases: %v (len=%d)", err, len(leases))
	}
	for _, l := range leases {
		if l.State != store.LeaseFrozen {
			t.Fatalf("expected lease %s frozen on PID-reuse loss, got %s", l.LeaseID, l.State)
		}
	}

	// 2. Runner journal reconciliation MUST classify the job as JobLost & PIDReused.
	jRep, err := j2.Reconcile(ctx, pidReusedInspector)
	if err != nil {
		t.Fatalf("journal.Reconcile: %v", err)
	}
	if len(jRep.Running) != 0 {
		t.Fatalf("journal reconciler falsely marked reused PID as running: %+v", jRep.Running)
	}
	if len(jRep.Lost) != 1 || jRep.Lost[0].State != runner.JobLost {
		t.Fatalf("expected 1 lost job, got %+v", jRep.Lost)
	}
	if len(jRep.PIDReused) != 1 || jRep.PIDReused[0].JobID != "job-c3-crashed" {
		t.Fatalf("expected PIDReused to flag job-c3-crashed, got %+v", jRep.PIDReused)
	}
}

// TestChaos4_CancelTimeoutOutcomeUnknownFreezesGPULease verifies ADE §7.1 & §7.2:
// Task A acquires an exclusive physical GPU lease (gpu:nvml:...); cancel times
// out without confirmed exit -> enters outcome_unknown and freezes the GPU lease
// in both store.Store and broker.Broker. Task B requesting the same GPU UUID is
// strictly blocked/rejected until explicit reconciled release!
func TestChaos4_CancelTimeoutOutcomeUnknownFreezesGPULease(t *testing.T) {
	ctx := context.Background()
	clk := newManualClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))

	const gpuUUID = "GPU-11111111-2222-3333-4444-555555555555"
	gpuMapping := broker.MapGPUResource(broker.GPUProbeObservation{
		HostID:     "workstation-1",
		HostDomain: broker.HostDomainWindows,
		NVMLUUID:   gpuUUID,
	})
	if gpuMapping.DegradedMode || gpuMapping.ResourceID == "" {
		t.Fatalf("unexpected GPU mapping: %+v", gpuMapping)
	}
	gpuResID := gpuMapping.ResourceID

	sqlStore, err := store.Open(ctx, store.OpenOptions{
		Path:             filepath.Join(t.TempDir(), "automation.db"),
		DisableDiskGuard: true,
		Now:              clk.Now,
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	brk, err := broker.NewBroker(broker.WithClock(clk.Now))
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}

	disp := newGatedDispatcher("job-c4")
	canceller := &stubCanceller{}
	schedStore := newSQLiteSchedulerStore(sqlStore)
	eng := scheduler.NewEngine(schedStore, scheduler.EngineConfig{
		OwnerID:             "neowarpd-c4",
		LeaseDuration:       10 * time.Minute,
		CancelGraceTimeout:  5 * time.Second,
		CancelKillTimeout:   5 * time.Second,
		ResourceWaitBackoff: 1 * time.Second,
		Clock:               clk.Now,
		Dispatcher:          disp,
		Canceller:           canceller,
	})

	if _, err := eng.CreateGoal(ctx, domain.Goal{
		GoalID:      "goal-c4",
		WorkspaceID: "ws-c4",
		Title:       "GPU freeze on cancel timeout",
		State:       domain.GoalActive,
	}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}

	taskA, err := eng.CreateTask(ctx, domain.Task{
		TaskID:      "task-a",
		GoalID:      "goal-c4",
		Kind:        "gpu.train",
		SpecVersion: 1,
		ResourceClaims: []domain.ResourceClaim{
			{ResourceID: gpuResID, Kind: "gpu", Exclusive: true},
		},
	}, nil)
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}

	// Step scheduler to claim & dispatch Task A onto gpuResID.
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce claim A: %v", err)
	}
	taskA, err = eng.GetTask(ctx, taskA.TaskID)
	if err != nil || taskA.State != domain.TaskRunning {
		t.Fatalf("expected task A running, got state=%s err=%v", taskA.State, err)
	}

	// Acquire corresponding physical GPU lease in broker.Broker.
	leaseA, err := brk.Acquire(ctx, broker.LeaseAcquireRequest{
		ResourceID:       gpuResID,
		RunID:            "run-a",
		JobID:            taskA.RunnerJobID,
		HolderDomain:     broker.HostDomainWindows,
		HolderPID:        8001,
		ProcessStartTime: 555001,
		TTL:              1 * time.Minute,
	})
	if err != nil {
		t.Fatalf("broker.Acquire A: %v", err)
	}

	// Initiate cancel on Task A; runner ignores both Stop and Kill.
	if _, err := eng.CancelTask(ctx, taskA.TaskID); err != nil {
		t.Fatalf("CancelTask A: %v", err)
	}
	if canceller.stopCount.Load() != 1 {
		t.Fatalf("expected 1 graceful stop signal, got %d", canceller.stopCount.Load())
	}

	// Advance past CancelGraceTimeout -> escalates to forceful Kill.
	clk.Advance(6 * time.Second)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce cancel grace timeout: %v", err)
	}
	if canceller.killCount.Load() != 1 {
		t.Fatalf("expected 1 kill escalation signal, got %d", canceller.killCount.Load())
	}

	// Advance past CancelKillTimeout without confirmed exit -> outcome_unknown + frozen leases!
	clk.Advance(6 * time.Second)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce cancel kill timeout: %v", err)
	}

	taskA, err = eng.GetTask(ctx, taskA.TaskID)
	if err != nil {
		t.Fatalf("GetTask A: %v", err)
	}
	if taskA.State != domain.TaskOutcomeUnknown {
		t.Fatalf("expected task A in outcome_unknown, got %s", taskA.State)
	}

	// Verify SQLite GPU lease is frozen.
	gpuLeases, err := sqlStore.ListLeases(ctx, store.LeaseFilter{ResourceID: gpuResID})
	if err != nil || len(gpuLeases) != 1 || gpuLeases[0].State != store.LeaseFrozen {
		t.Fatalf("expected 1 frozen SQLite GPU lease, got %+v (err=%v)", gpuLeases, err)
	}

	// Freeze broker GPU lease on outcome_unknown.
	frozenBrokerLease, err := brk.FreezeOnOutcomeUnknown(ctx, broker.LeaseFreezeRequest{
		LeaseID:    leaseA.LeaseID,
		FenceToken: leaseA.FenceToken,
		Reason:     "cancel_kill_timeout_unconfirmed_exit",
	})
	if err != nil || frozenBrokerLease.State != broker.LeaseStateFrozen {
		t.Fatalf("FreezeOnOutcomeUnknown failed: lease=%+v err=%v", frozenBrokerLease, err)
	}

	// Advance clock far past TTL (2 hours): frozen lease MUST NEVER auto-expire!
	clk.Advance(2 * time.Hour)
	if reaped := brk.ReapExpired(); reaped != 0 {
		t.Fatalf("frozen broker lease must never expire, reaped=%d", reaped)
	}
	if expired, err := sqlStore.ExpireStaleLeases(ctx, clk.Now()); err != nil || expired != 0 {
		t.Fatalf("frozen SQLite lease must never expire, expired=%d err=%v", expired, err)
	}

	// Create Task B requesting the EXACT same physical GPU UUID.
	taskB, err := eng.CreateTask(ctx, domain.Task{
		TaskID:      "task-b",
		GoalID:      "goal-c4",
		Kind:        "gpu.train",
		SpecVersion: 1,
		ResourceClaims: []domain.ResourceClaim{
			{ResourceID: gpuResID, Kind: "gpu", Exclusive: true},
		},
	}, nil)
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}

	// 1. Direct SQLite ClaimTaskTx for Task B must reject with ErrLeaseConflict.
	if _, err := sqlStore.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:     taskB.TaskID,
		LeaseOwner: "neowarpd-c4",
		ExtraLeases: []store.LeaseClaim{
			{ResourceID: gpuResID, ResourceKind: "gpu"},
		},
		Now: clk.Now(),
	}); !errors.Is(err, store.ErrLeaseConflict) {
		t.Fatalf("expected store.ErrLeaseConflict for Task B on frozen GPU, got %v", err)
	}

	// 2. Scheduler StepOnce parks Task B in waiting_resource (zero dispatch!).
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce with frozen GPU: %v", err)
	}
	taskB, err = eng.GetTask(ctx, taskB.TaskID)
	if err != nil {
		t.Fatalf("GetTask B: %v", err)
	}
	if taskB.State != domain.TaskWaitingResource {
		t.Fatalf("expected Task B parked in waiting_resource, got %s", taskB.State)
	}

	// 3. Broker TryAcquire & blocking Acquire both block Task B on frozen GPU.
	if _, err := brk.TryAcquire(broker.LeaseAcquireRequest{
		ResourceID:       gpuResID,
		RunID:            "run-b",
		JobID:            "job-b",
		HolderDomain:     broker.HostDomainWSL2,
		HolderPID:        8002,
		ProcessStartTime: 555002,
		TTL:              1 * time.Minute,
	}); !errors.Is(err, broker.ErrLeaseFrozen) {
		t.Fatalf("expected broker.ErrLeaseFrozen for Task B, got %v", err)
	}

	shortCtx, shortCancel := context.WithTimeout(ctx, 20*time.Millisecond)
	_, acqErr := brk.Acquire(shortCtx, broker.LeaseAcquireRequest{
		ResourceID:       gpuResID,
		RunID:            "run-b",
		JobID:            "job-b",
		HolderDomain:     broker.HostDomainWSL2,
		HolderPID:        8002,
		ProcessStartTime: 555002,
		TTL:              1 * time.Minute,
	})
	shortCancel()
	if !errors.Is(acqErr, context.DeadlineExceeded) {
		t.Fatalf("expected blocking Acquire on frozen GPU to timeout, got %v", acqErr)
	}

	// 4. Unreconciled release MUST be rejected with ErrReconciliationRequired.
	if err := brk.Release(ctx, broker.LeaseReleaseRequest{
		LeaseID:    leaseA.LeaseID,
		FenceToken: leaseA.FenceToken,
		Reconciled: false,
	}); !errors.Is(err, broker.ErrReconciliationRequired) {
		t.Fatalf("expected ErrReconciliationRequired, got %v", err)
	}

	// 5. Explicit reconciled release unblocks Task B in both store & broker!
	if err := brk.ReconcileAndRelease(
		ctx, leaseA.LeaseID, leaseA.FenceToken, "verified GPU VRAM empty via nvml",
	); err != nil {
		t.Fatalf("broker.ReconcileAndRelease: %v", err)
	}
	if _, err := eng.ResolveOutcomeUnknown(
		ctx, taskA.TaskID, taskA.FenceToken, domain.TaskCancelling,
	); err != nil {
		t.Fatalf("ResolveOutcomeUnknown: %v", err)
	}
	if _, err := eng.ConfirmTaskCancelled(ctx, taskA.TaskID, taskA.FenceToken); err != nil {
		t.Fatalf("ConfirmTaskCancelled: %v", err)
	}

	// Advance past ResourceWaitBackoff so Task B wakes up and claims GPU cleanly.
	clk.Advance(2 * time.Second)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce wakeup Task B: %v", err)
	}
	taskB, err = eng.GetTask(ctx, taskB.TaskID)
	if err != nil || taskB.State != domain.TaskRunning {
		t.Fatalf("expected Task B running after reconciled release, got state=%s err=%v",
			taskB.State, err)
	}

	leaseB, err := brk.TryAcquire(broker.LeaseAcquireRequest{
		ResourceID:       gpuResID,
		RunID:            "run-b",
		JobID:            taskB.RunnerJobID,
		HolderDomain:     broker.HostDomainWSL2,
		HolderPID:        8002,
		ProcessStartTime: 555002,
		TTL:              1 * time.Minute,
	})
	if err != nil {
		t.Fatalf("expected Task B to acquire broker GPU after release, got %v", err)
	}
	if leaseB.FenceToken <= leaseA.FenceToken {
		t.Fatalf("expected strictly monotonic fence token > %d, got %d",
			leaseA.FenceToken, leaseB.FenceToken)
	}
	if err := brk.Release(ctx, broker.LeaseReleaseRequest{
		LeaseID:    leaseB.LeaseID,
		FenceToken: leaseB.FenceToken,
	}); err != nil {
		t.Fatalf("release leaseB: %v", err)
	}
}
