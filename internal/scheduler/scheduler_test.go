package scheduler

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
)

type fakeDispatcher struct {
	mu      sync.Mutex
	calls   []OutboxEntry
	failErr error
	nextJob int
}

func (d *fakeDispatcher) Dispatch(_ context.Context, _ domain.Task, entry OutboxEntry) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, entry)
	if d.failErr != nil {
		return "", d.failErr
	}
	d.nextJob++
	return "job-" + entry.TaskID + "-" + entry.OperationID, nil
}

func (d *fakeDispatcher) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

type fakeCanceller struct {
	mu    sync.Mutex
	stops []string
	kills []string
}

func (c *fakeCanceller) Stop(_ context.Context, task domain.Task) error {
	c.mu.Lock()
	c.stops = append(c.stops, task.TaskID)
	c.mu.Unlock()
	return nil
}

func (c *fakeCanceller) Kill(_ context.Context, task domain.Task) error {
	c.mu.Lock()
	c.kills = append(c.kills, task.TaskID)
	c.mu.Unlock()
	return nil
}

func (c *fakeCanceller) counts() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.stops), len(c.kills)
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func mustCreateGoal(t *testing.T, eng *Engine, goalID string) {
	t.Helper()
	_, err := eng.CreateGoal(context.Background(), domain.Goal{
		GoalID:      goalID,
		WorkspaceID: "ws-1",
		Title:       "Goal " + goalID,
		State:       domain.GoalActive,
	})
	if err != nil {
		t.Fatalf("CreateGoal %s: %v", goalID, err)
	}
}

func TestDAGCycleRejectionAndResolutionAndCascadeSkip(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	disp := &fakeDispatcher{}
	eng := NewEngine(store, EngineConfig{Dispatcher: disp})
	mustCreateGoal(t, eng, "g1")

	// Reject multi-node cycle before persisting anything.
	_, err := eng.CreateTaskBatch(ctx, "g1", []domain.Task{
		{TaskID: "a", GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"b"}},
		{TaskID: "b", GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"a"}},
	})
	if !errors.Is(err, ErrCycleDetected) {
		t.Fatalf("expected ErrCycleDetected for 2-node cycle, got %v", err)
	}

	// Reject self-dependency.
	_, err = eng.CreateTask(ctx, domain.Task{
		TaskID: "self", GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"self"},
	}, nil)
	if !errors.Is(err, ErrCycleDetected) {
		t.Fatalf("expected ErrCycleDetected for self-dependency, got %v", err)
	}

	// Build diamond + failure chain: t1 -> t2 -> t3, and t1 -> t4 -> t5.
	created, err := eng.CreateTaskBatch(ctx, "g1", []domain.Task{
		{TaskID: "t1", GoalID: "g1", Kind: "cmd", SpecVersion: 1},
		{TaskID: "t2", GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"t1"}},
		{TaskID: "t3", GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"t2"}},
		{TaskID: "t4", GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"t1"}},
		{TaskID: "t5", GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{"t4"}},
	})
	if err != nil {
		t.Fatalf("CreateTaskBatch: %v", err)
	}
	if created[0].State != domain.TaskQueued || created[1].State != domain.TaskBlocked {
		t.Fatalf("unexpected initial states: t1=%s t2=%s", created[0].State, created[1].State)
	}

	// StepOnce claims & dispatches t1.
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce 1: %v", err)
	}
	t1, _ := eng.GetTask(ctx, "t1")
	if t1.State != domain.TaskRunning || t1.FenceToken != 1 {
		t.Fatalf("expected t1 running fence=1, got state=%s fence=%d", t1.State, t1.FenceToken)
	}

	// Complete t1 -> verifying -> succeeded -> unblocks t2 and t4!
	if _, err := eng.ReportTaskVerifying(ctx, "t1", t1.FenceToken, "art-1"); err != nil {
		t.Fatalf("ReportTaskVerifying: %v", err)
	}
	if _, err := eng.ReportTaskSucceeded(ctx, "t1", t1.FenceToken, "art-1"); err != nil {
		t.Fatalf("ReportTaskSucceeded: %v", err)
	}
	t2, _ := eng.GetTask(ctx, "t2")
	t4, _ := eng.GetTask(ctx, "t4")
	t3, _ := eng.GetTask(ctx, "t3")
	if t2.State != domain.TaskQueued || t4.State != domain.TaskQueued || t3.State != domain.TaskBlocked {
		t.Fatalf("unexpected states after t1 success: t2=%s t4=%s t3=%s", t2.State, t4.State, t3.State)
	}

	// Claim t2 and t4; fail t4 -> t5 automatically cascades to skipped!
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce 2: %v", err)
	}
	t4, _ = eng.GetTask(ctx, "t4")
	if _, err := eng.ReportTaskFailed(ctx, "t4", t4.FenceToken); err != nil {
		t.Fatalf("ReportTaskFailed t4: %v", err)
	}
	t5, _ := eng.GetTask(ctx, "t5")
	if t5.State != domain.TaskSkipped {
		t.Fatalf("expected downstream t5 skipped after t4 failed, got %s", t5.State)
	}

	// Cancel t2 while running -> confirm cancelled -> t3 cascades to skipped!
	t2, _ = eng.GetTask(ctx, "t2")
	if _, err := eng.CancelTask(ctx, "t2"); err != nil {
		t.Fatalf("CancelTask t2: %v", err)
	}
	if _, err := eng.ConfirmTaskCancelled(ctx, "t2", t2.FenceToken); err != nil {
		t.Fatalf("ConfirmTaskCancelled t2: %v", err)
	}
	t3, _ = eng.GetTask(ctx, "t3")
	if t3.State != domain.TaskSkipped {
		t.Fatalf("expected downstream t3 skipped after t2 cancelled, got %s", t3.State)
	}
}

func TestStrictFenceTokenCASAndRetryWakeup(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC))
	store := NewMemoryStore()
	disp := &fakeDispatcher{}
	eng := NewEngine(store, EngineConfig{
		Clock:      clk.Now,
		Dispatcher: disp,
		RetryDelay: 5 * time.Second,
	})
	mustCreateGoal(t, eng, "g1")

	_, err := eng.CreateTask(ctx, domain.Task{TaskID: "t1", GoalID: "g1", Kind: "cmd", SpecVersion: 1}, nil)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	_, _, err = eng.StepOnce(ctx)
	if err != nil {
		t.Fatalf("StepOnce: %v", err)
	}
	t1, _ := eng.GetTask(ctx, "t1")
	if t1.FenceToken != 1 {
		t.Fatalf("expected fence=1, got %d", t1.FenceToken)
	}

	// Zero or wrong fence rejected on every callback.
	if _, err := eng.ReportTaskWaitingInput(ctx, "t1", 0); !errors.Is(err, domain.ErrStaleFenceToken) {
		t.Fatalf("expected ErrStaleFenceToken for fence=0, got %v", err)
	}
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 99, ""); !errors.Is(err, domain.ErrStaleFenceToken) {
		t.Fatalf("expected ErrStaleFenceToken for fence=99, got %v", err)
	}

	// Transition running -> waiting_input -> running -> verifying -> retry_wait.
	if _, err := eng.ReportTaskWaitingInput(ctx, "t1", 1); err != nil {
		t.Fatalf("waiting_input: %v", err)
	}
	if _, err := eng.ReportTaskResumed(ctx, "t1", 1); err != nil {
		t.Fatalf("resumed: %v", err)
	}
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 1, ""); err != nil {
		t.Fatalf("verifying: %v", err)
	}
	if _, err := eng.ReportTaskRetryWait(ctx, "t1", 1, 5*time.Second); err != nil {
		t.Fatalf("retry_wait: %v", err)
	}

	// Step before deadline: stays retry_wait, returns exact wakeup timestamp.
	nextAt, hasNext, err := eng.StepOnce(ctx)
	if err != nil || !hasNext {
		t.Fatalf("expected next wakeup, got hasNext=%v err=%v", hasNext, err)
	}
	wantWake := clk.Now().Add(5 * time.Second)
	if !nextAt.Equal(wantWake) {
		t.Fatalf("next wakeup = %v, want %v", nextAt, wantWake)
	}

	// Advance clock to deadline -> retry_wait -> queued -> claimed with fence=2!
	clk.Advance(5 * time.Second)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce at retry deadline: %v", err)
	}
	t1, _ = eng.GetTask(ctx, "t1")
	if t1.State != domain.TaskRunning || t1.FenceToken != 2 || t1.Attempt != 2 {
		t.Fatalf("expected running fence=2 attempt=2, got state=%s fence=%d attempt=%d",
			t1.State, t1.FenceToken, t1.Attempt)
	}

	// Stale callback from attempt 1 (fence=1) MUST be rejected!
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 1, "stale"); !errors.Is(err, domain.ErrStaleFenceToken) {
		t.Fatalf("expected stale fence=1 rejection, got %v", err)
	}
	// Current fence=2 succeeds.
	if _, err := eng.ReportTaskVerifying(ctx, "t1", 2, "good"); err != nil {
		t.Fatalf("verifying fence=2: %v", err)
	}
	if _, err := eng.ReportTaskSucceeded(ctx, "t1", 2, "good"); err != nil {
		t.Fatalf("succeeded fence=2: %v", err)
	}
}

func TestFullStateCancelEscalationAndFrozenLease(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock(time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC))
	store := NewMemoryStore()
	disp := &fakeDispatcher{}
	canceller := &fakeCanceller{}
	eng := NewEngine(store, EngineConfig{
		Clock:              clk.Now,
		Dispatcher:         disp,
		Canceller:          canceller,
		CancelGraceTimeout: 2 * time.Second,
		CancelKillTimeout:  3 * time.Second,
	})
	mustCreateGoal(t, eng, "g1")

	// Atomic cancel for queued task.
	_, _ = eng.CreateTask(ctx, domain.Task{TaskID: "q1", GoalID: "g1", Kind: "cmd", SpecVersion: 1}, nil)
	cancelled, err := eng.CancelTask(ctx, "q1")
	if err != nil || cancelled.State != domain.TaskCancelled {
		t.Fatalf("expected atomic queued->cancelled, got state=%s err=%v", cancelled.State, err)
	}

	// Running task holding exclusive GPU resource.
	gpuClaim := []domain.ResourceClaim{{ResourceID: "gpu-0", Kind: "gpu", Exclusive: true}}
	_, _ = eng.CreateTask(ctx, domain.Task{
		TaskID: "r1", GoalID: "g1", Kind: "train", SpecVersion: 1, ResourceClaims: gpuClaim,
	}, nil)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce claim r1: %v", err)
	}

	// Cancel running task -> enters cancelling and signals Stop.
	r1, err := eng.CancelTask(ctx, "r1")
	if err != nil || r1.State != domain.TaskCancelling {
		t.Fatalf("expected running->cancelling, got state=%s err=%v", r1.State, err)
	}
	stops, kills := canceller.counts()
	if stops != 1 || kills != 0 {
		t.Fatalf("expected stops=1 kills=0, got %d/%d", stops, kills)
	}

	// Grace timeout expires -> escalates to Kill, remains cancelling.
	clk.Advance(2 * time.Second)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce grace timeout: %v", err)
	}
	r1, _ = eng.GetTask(ctx, "r1")
	stops, kills = canceller.counts()
	if r1.State != domain.TaskCancelling || kills != 1 {
		t.Fatalf("expected cancelling with kills=1, got state=%s kills=%d", r1.State, kills)
	}

	// Kill timeout expires without exit confirmation -> outcome_unknown + FROZEN lease!
	clk.Advance(3 * time.Second)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce kill timeout: %v", err)
	}
	r1, _ = eng.GetTask(ctx, "r1")
	if r1.State != domain.TaskOutcomeUnknown {
		t.Fatalf("expected outcome_unknown after unconfirmed kill timeout, got %s", r1.State)
	}
	leases, err := store.ListTaskLeases(ctx, "r1")
	if err != nil || len(leases) != 1 || leases[0].State != LeaseFrozen {
		t.Fatalf("expected 1 frozen lease for r1, got %+v (err=%v)", leases, err)
	}

	// A second task requesting gpu-0 MUST NOT acquire it while lease is frozen!
	_, _ = eng.CreateTask(ctx, domain.Task{
		TaskID: "r2", GoalID: "g1", Kind: "train", SpecVersion: 1, ResourceClaims: gpuClaim,
	}, nil)
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce r2 blocked by frozen lease: %v", err)
	}
	r2, _ := eng.GetTask(ctx, "r2")
	if r2.State != domain.TaskWaitingResource {
		t.Fatalf("expected r2 in waiting_resource while gpu-0 lease is frozen, got %s", r2.State)
	}

	// Atomic cancel works on waiting_resource task too!
	r2, err = eng.CancelTask(ctx, "r2")
	if err != nil || r2.State != domain.TaskCancelled {
		t.Fatalf("expected waiting_resource->cancelled atomically, got state=%s err=%v", r2.State, err)
	}
}

func TestStartupReconcileOutboxAgainstRunnerJournal(t *testing.T) {
	ctx := context.Background()
	jPath := filepath.Join(t.TempDir(), "runner.jsonl")
	fj, err := journal.Open(jPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer fj.Close()

	store := NewMemoryStore()
	livePID := 4242
	liveStart := uint64(900001)
	reusedPID := 4343
	oldStart := uint64(700001)
	newStart := uint64(888888)

	inspector := journal.ProcessInspectorFunc(func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
		switch pid {
		case livePID:
			return runner.ProcessIdentity{PID: livePID, StartTime: liveStart}, true, nil
		case reusedPID:
			return runner.ProcessIdentity{PID: reusedPID, StartTime: newStart}, true, nil
		default:
			return runner.ProcessIdentity{}, false, nil
		}
	})

	disp := &fakeDispatcher{}
	eng := NewEngine(store, EngineConfig{
		Dispatcher: disp,
		Journal:    fj,
		Inspector:  inspector,
	})
	mustCreateGoal(t, eng, "g1")

	now := time.Now().UTC()
	mkClaim := func(id string, res string) ClaimResult {
		var claims []domain.ResourceClaim
		if res != "" {
			claims = []domain.ResourceClaim{{ResourceID: res, Kind: "gpu", Exclusive: true}}
		}
		_, err := eng.CreateTask(ctx, domain.Task{
			TaskID: id, GoalID: "g1", Kind: "cmd", SpecVersion: 1, ResourceClaims: claims,
		}, nil)
		if err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
		cr, err := store.ClaimTask(ctx, ClaimRequest{
			TaskID:        id,
			LeaseOwner:    "neowarpd-old",
			LeaseDeadline: now.Add(time.Minute),
			Now:           now,
		})
		if err != nil {
			t.Fatalf("ClaimTask %s: %v", id, err)
		}
		return cr
	}

	// Simulate crash AFTER ClaimTask (pending outbox) and BEFORE MarkOutboxDispatched:
	// 1. t-alive: already started in runner journal and still alive with exact {PID, StartTime}.
	cAlive := mkClaim("t-alive", "")
	_ = fj.Append(ctx, runner.JournalRecord{
		JobID: "job-alive", OperationID: cAlive.Outbox.OperationID, FenceToken: cAlive.Task.FenceToken,
		PID: livePID, ProcessStartTime: liveStart, StartedAt: now, State: runner.JobRunning,
	})

	// 2. t-reused: in runner journal, but PID was reused by another process -> outcome_unknown + frozen lease!
	cReused := mkClaim("t-reused", "gpu-reused")
	_ = fj.Append(ctx, runner.JournalRecord{
		JobID: "job-reused", OperationID: cReused.Outbox.OperationID, FenceToken: cReused.Task.FenceToken,
		PID: reusedPID, ProcessStartTime: oldStart, StartedAt: now, State: runner.JobRunning,
	})

	// 3. t-exited: already exited 0 in runner journal -> verifying without re-dispatch.
	cExited := mkClaim("t-exited", "")
	zero := 0
	_ = fj.Append(ctx, runner.JournalRecord{
		JobID: "job-exited", OperationID: cExited.Outbox.OperationID, FenceToken: cExited.Task.FenceToken,
		PID: 5000, ProcessStartTime: 123, StartedAt: now, ExitCode: &zero, State: runner.JobExited,
	})

	// 4. t-never: NOT in runner journal -> safe to dispatch on startup!
	cNever := mkClaim("t-never", "")

	rep, err := eng.ReconcileOutbox(ctx)
	if err != nil {
		t.Fatalf("ReconcileOutbox: %v", err)
	}
	if rep.Scanned != 4 {
		t.Fatalf("Scanned = %d, want 4", rep.Scanned)
	}
	if len(rep.AttachedRunning) != 1 || rep.AttachedRunning[0] != "t-alive" {
		t.Fatalf("AttachedRunning = %v, want [t-alive]", rep.AttachedRunning)
	}
	if len(rep.MarkedUnknown) != 1 || rep.MarkedUnknown[0] != "t-reused" {
		t.Fatalf("MarkedUnknown = %v, want [t-reused]", rep.MarkedUnknown)
	}
	if len(rep.Completed) != 1 || rep.Completed[0] != "t-exited" {
		t.Fatalf("Completed = %v, want [t-exited]", rep.Completed)
	}
	if len(rep.NeedsDispatch) != 1 || rep.NeedsDispatch[0] != cNever.Outbox.OutboxID {
		t.Fatalf("NeedsDispatch = %v, want [%d]", rep.NeedsDispatch, cNever.Outbox.OutboxID)
	}

	// Verify frozen lease on t-reused.
	leases, _ := store.ListTaskLeases(ctx, "t-reused")
	if len(leases) != 1 || leases[0].State != LeaseFrozen {
		t.Fatalf("expected frozen lease for t-reused, got %+v", leases)
	}
	// Verify t-exited transitioned to verifying.
	tExited, _ := eng.GetTask(ctx, "t-exited")
	if tExited.State != domain.TaskVerifying || tExited.RunnerJobID != "job-exited" {
		t.Fatalf("expected t-exited verifying job-exited, got %+v", tExited)
	}

	// Running StepOnce dispatches ONLY t-never (never duplicates t-alive/t-reused/t-exited).
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce after reconcile: %v", err)
	}
	if disp.count() != 1 || disp.calls[0].TaskID != "t-never" {
		t.Fatalf("expected exactly 1 dispatch for t-never, got %+v", disp.calls)
	}
}

func TestZeroPollingAndIdleAutoExit(t *testing.T) {
	store := NewMemoryStore()
	var idleExited atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eng := NewEngine(store, EngineConfig{
		IdleTimeout: 120 * time.Millisecond,
		OnIdleExit: func() {
			idleExited.Store(true)
			cancel()
		},
	})

	// Attach a client: idle timer MUST NOT fire, and zero polling ticks happen.
	eng.SetAttachedClients(1)

	runDone := make(chan error, 1)
	go func() {
		runDone <- eng.Run(ctx)
	}()

	time.Sleep(180 * time.Millisecond)
	if idleExited.Load() {
		t.Fatal("idle exit fired while client was attached")
	}
	wakeupsWhileAttached := eng.WakeupCount()
	if wakeupsWhileAttached > 3 {
		t.Fatalf("expected zero polling loop (<=3 initial wakeups), got %d", wakeupsWhileAttached)
	}

	// Detach client -> with 0 active tasks and 0 clients, idle auto-exit fires!
	eng.SetAttachedClients(0)
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("engine did not auto-exit after idle timeout")
	}
	if !idleExited.Load() {
		t.Fatal("expected OnIdleExit callback to fire")
	}
}

func TestUpgradeDrainCleanAndParkedHandoff(t *testing.T) {
	t.Run("drains cleanly when in-flight finishes before deadline", func(t *testing.T) {
		ctx := context.Background()
		store := NewMemoryStore()
		disp := &fakeDispatcher{}
		var lockReleased atomic.Bool
		eng := NewEngine(store, EngineConfig{
			Dispatcher: disp,
			OnReleaseWriterLock: func() error {
				lockReleased.Store(true)
				return nil
			},
		})
		mustCreateGoal(t, eng, "g1")
		_, _ = eng.CreateTask(ctx, domain.Task{TaskID: "t1", GoalID: "g1", Kind: "cmd", SpecVersion: 1}, nil)
		_, _, _ = eng.StepOnce(ctx)
		t1, _ := eng.GetTask(ctx, "t1")

		// Queue a second task AFTER starting drain -> must NOT be claimed!
		drainDone := make(chan DrainReport, 1)
		go func() {
			dctx, dcancel := context.WithTimeout(ctx, 2*time.Second)
			defer dcancel()
			rep, _ := eng.UpgradeDrain(dctx)
			drainDone <- rep
		}()

		time.Sleep(20 * time.Millisecond)
		_, _ = eng.CreateTask(ctx, domain.Task{TaskID: "t2", GoalID: "g1", Kind: "cmd", SpecVersion: 1}, nil)
		_, _, _ = eng.StepOnce(ctx)
		t2, _ := eng.GetTask(ctx, "t2")
		if t2.State != domain.TaskQueued {
			t.Fatalf("draining engine claimed new task t2 (state=%s)", t2.State)
		}

		// Finish t1 -> drain completes cleanly and releases DB writer lock.
		_, _ = eng.ReportTaskVerifying(ctx, "t1", t1.FenceToken, "")
		_, _ = eng.ReportTaskSucceeded(ctx, "t1", t1.FenceToken, "")

		select {
		case rep := <-drainDone:
			if !rep.DrainedCleanly || rep.ParkedTasks != 0 || !rep.WriterLockReleased || !lockReleased.Load() {
				t.Fatalf("unexpected clean drain report: %+v (lockReleased=%v)", rep, lockReleased.Load())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("UpgradeDrain did not finish after in-flight task completed")
		}
	})

	t.Run("parks in-flight task on deadline and releases writer lock", func(t *testing.T) {
		ctx := context.Background()
		store := NewMemoryStore()
		disp := &fakeDispatcher{}
		var lockReleased atomic.Bool
		eng := NewEngine(store, EngineConfig{
			Dispatcher: disp,
			OnReleaseWriterLock: func() error {
				lockReleased.Store(true)
				return nil
			},
		})
		mustCreateGoal(t, eng, "g1")
		_, _ = eng.CreateTask(ctx, domain.Task{TaskID: "t1", GoalID: "g1", Kind: "cmd", SpecVersion: 1}, nil)
		_, _, _ = eng.StepOnce(ctx)

		dctx, dcancel := context.WithTimeout(ctx, 40*time.Millisecond)
		defer dcancel()
		rep, err := eng.UpgradeDrain(dctx)
		if err != nil {
			t.Fatalf("UpgradeDrain: %v", err)
		}
		if rep.DrainedCleanly || rep.ParkedTasks != 1 || !rep.WriterLockReleased || !lockReleased.Load() {
			t.Fatalf("unexpected parked drain report: %+v", rep)
		}
	})
}

func TestVerifyingLeaseExpiryNoBusySpin(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := NewMemoryStore()
	disp := &fakeDispatcher{}
	eng := NewEngine(store, EngineConfig{
		Dispatcher:    disp,
		LeaseDuration: 25 * time.Millisecond,
		RetryDelay:    5 * time.Second,
	})
	mustCreateGoal(t, eng, "g1")

	_, err := eng.CreateTask(ctx, domain.Task{
		TaskID:         "v1",
		GoalID:         "g1",
		Kind:           "cmd",
		SpecVersion:    1,
		ResourceClaims: []domain.ResourceClaim{{ResourceID: "slot-v", Kind: "slot", Exclusive: true}},
	}, nil)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, _, err := eng.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce claim: %v", err)
	}
	v1, _ := eng.GetTask(ctx, "v1")
	if _, err := eng.ReportTaskVerifying(ctx, "v1", v1.FenceToken, "ref-1"); err != nil {
		t.Fatalf("ReportTaskVerifying: %v", err)
	}

	runDone := make(chan error, 1)
	go func() {
		runDone <- eng.Run(ctx)
	}()

	time.Sleep(120 * time.Millisecond)
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run error: %v", err)
	}

	v1, err = eng.GetTask(context.Background(), "v1")
	if err != nil {
		t.Fatalf("GetTask v1: %v", err)
	}
	if v1.State != domain.TaskRetryWait {
		t.Fatalf("expected verifying lease expiry -> retry_wait, got %s", v1.State)
	}
	if v1.LeaseDeadline != nil {
		t.Fatalf("expected LeaseDeadline cleared after verifying lease expiry, got %v", *v1.LeaseDeadline)
	}
	leases, _ := store.ListTaskLeases(context.Background(), "v1")
	if len(leases) != 1 || leases[0].State != LeaseReleased {
		t.Fatalf("expected lease released after verifying lease expiry, got %+v", leases)
	}
	if wakeups := eng.WakeupCount(); wakeups > 6 {
		t.Fatalf("expected no busy-spin after verifying lease expiry (<=6 wakeups), got %d", wakeups)
	}
}

func TestReconcileOutboxCancellingWithExitedAndFailedJournal(t *testing.T) {
	ctx := context.Background()
	fj, err := journal.Open(filepath.Join(t.TempDir(), "runner.jsonl"))
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer fj.Close()

	store := NewMemoryStore()
	eng := NewEngine(store, EngineConfig{Journal: fj})
	mustCreateGoal(t, eng, "g1")

	now := time.Now().UTC()
	setupCancelling := func(id, childID, res string) ClaimResult {
		_, err := eng.CreateTask(ctx, domain.Task{
			TaskID:         id,
			GoalID:         "g1",
			Kind:           "cmd",
			SpecVersion:    1,
			ResourceClaims: []domain.ResourceClaim{{ResourceID: res, Kind: "gpu", Exclusive: true}},
		}, nil)
		if err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
		if childID != "" {
			_, err = eng.CreateTask(ctx, domain.Task{
				TaskID: childID, GoalID: "g1", Kind: "cmd", SpecVersion: 1, DependsOn: []string{id},
			}, nil)
			if err != nil {
				t.Fatalf("CreateTask %s: %v", childID, err)
			}
		}
		cr, err := store.ClaimTask(ctx, ClaimRequest{
			TaskID: id, LeaseOwner: "neowarpd-old", LeaseDeadline: now.Add(time.Minute), Now: now,
		})
		if err != nil {
			t.Fatalf("ClaimTask %s: %v", id, err)
		}
		if _, err := eng.CancelTask(ctx, id); err != nil {
			t.Fatalf("CancelTask %s: %v", id, err)
		}
		return cr
	}

	cExit0 := setupCancelling("c-exit0", "child-0", "gpu-c0")
	cExit1 := setupCancelling("c-exit1", "child-1", "gpu-c1")
	cFail := setupCancelling("c-fail", "child-2", "gpu-c2")

	zero, one := 0, 1
	_ = fj.Append(ctx, runner.JournalRecord{
		JobID: "j-0", OperationID: cExit0.Outbox.OperationID, FenceToken: cExit0.Task.FenceToken,
		PID: 6001, ProcessStartTime: 101, StartedAt: now, ExitCode: &zero, State: runner.JobExited,
	})
	_ = fj.Append(ctx, runner.JournalRecord{
		JobID: "j-1", OperationID: cExit1.Outbox.OperationID, FenceToken: cExit1.Task.FenceToken,
		PID: 6002, ProcessStartTime: 102, StartedAt: now, ExitCode: &one, State: runner.JobExited,
	})
	_ = fj.Append(ctx, runner.JournalRecord{
		JobID: "j-2", OperationID: cFail.Outbox.OperationID, FenceToken: cFail.Task.FenceToken,
		PID: 6003, ProcessStartTime: 103, StartedAt: now, State: runner.JobFailed,
	})

	rep, err := eng.ReconcileOutbox(ctx)
	if err != nil {
		t.Fatalf("ReconcileOutbox must not abort on cancelling + exited/failed: %v", err)
	}
	if rep.Scanned != 3 || len(rep.Completed) != 3 {
		t.Fatalf("unexpected reconcile report: %+v", rep)
	}

	for _, pair := range [][2]string{{"c-exit0", "child-0"}, {"c-exit1", "child-1"}, {"c-fail", "child-2"}} {
		parent, _ := eng.GetTask(ctx, pair[0])
		if parent.State != domain.TaskCancelled {
			t.Fatalf("expected %s cancelled, got %s", pair[0], parent.State)
		}
		child, _ := eng.GetTask(ctx, pair[1])
		if child.State != domain.TaskSkipped {
			t.Fatalf("expected downstream %s skipped, got %s", pair[1], child.State)
		}
		leases, _ := store.ListTaskLeases(ctx, pair[0])
		if len(leases) != 1 || leases[0].State != LeaseReleased {
			t.Fatalf("expected %s lease released, got %+v", pair[0], leases)
		}
	}
}

type journalWritingFailDispatcher struct {
	mu       sync.Mutex
	calls    int
	journal  *journal.FileJournal
	writeRec bool
	failErr  error
	pid      int
	start    uint64
}

func (d *journalWritingFailDispatcher) Dispatch(
	ctx context.Context, _ domain.Task, entry OutboxEntry,
) (string, error) {
	d.mu.Lock()
	d.calls++
	callNum := d.calls
	writeRec := d.writeRec
	failErr := d.failErr
	d.mu.Unlock()

	if writeRec && callNum == 1 {
		_ = d.journal.Append(ctx, runner.JournalRecord{
			JobID:            "job-launched-" + entry.TaskID,
			OperationID:      entry.OperationID,
			FenceToken:       entry.FenceToken,
			PID:              d.pid,
			ProcessStartTime: d.start,
			StartedAt:        time.Now().UTC(),
			State:            runner.JobRunning,
		})
	}
	if failErr != nil {
		return "", failErr
	}
	return "job-ok-" + entry.TaskID, nil
}

func (d *journalWritingFailDispatcher) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func TestPendingOutboxConsultsJournalBeforeRedispatchAndBacksOff(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	fj, err := journal.Open(filepath.Join(t.TempDir(), "runner.jsonl"))
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer fj.Close()

	livePID := 7171
	liveStart := uint64(555111)
	inspector := journal.ProcessInspectorFunc(func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
		if pid == livePID {
			return runner.ProcessIdentity{PID: livePID, StartTime: liveStart}, true, nil
		}
		return runner.ProcessIdentity{}, false, nil
	})

	// Case A: First Dispatch writes to runner journal then returns RPC timeout error.
	// Subsequent StepOnce MUST reconcile from journal and NEVER call Dispatch a second time.
	storeA := NewMemoryStore()
	dispA := &journalWritingFailDispatcher{
		journal:  fj,
		writeRec: true,
		failErr:  errors.New("rpc timeout after runner started"),
		pid:      livePID,
		start:    liveStart,
	}
	engA := NewEngine(storeA, EngineConfig{
		Clock:      clk.Now,
		Dispatcher: dispA,
		Journal:    fj,
		Inspector:  inspector,
		RetryDelay: 5 * time.Second,
	})
	mustCreateGoal(t, engA, "gA")
	_, _ = engA.CreateTask(ctx, domain.Task{TaskID: "tA", GoalID: "gA", Kind: "cmd", SpecVersion: 1}, nil)

	if _, _, err := engA.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce 1: %v", err)
	}
	if dispA.count() != 1 {
		t.Fatalf("expected 1 initial dispatch call, got %d", dispA.count())
	}

	// Next StepOnce must reconcile against journal without calling Dispatch again!
	if _, _, err := engA.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce 2: %v", err)
	}
	if dispA.count() != 1 {
		t.Fatalf("duplicate Dispatch called despite journal record: calls=%d", dispA.count())
	}
	tA, _ := engA.GetTask(ctx, "tA")
	if tA.State != domain.TaskRunning || tA.RunnerJobID != "job-launched-tA" {
		t.Fatalf("expected tA reconciled to running job-launched-tA, got %+v", tA)
	}
	pending, _ := storeA.ListPendingOutbox(ctx)
	if len(pending) != 0 {
		t.Fatalf("expected 0 pending outbox entries after journal reconcile, got %d", len(pending))
	}

	// Case B: Dispatch fails BEFORE reaching runner journal -> backoff prevents retry storm,
	// and retry succeeds after RetryDelay.
	storeB := NewMemoryStore()
	dispB := &journalWritingFailDispatcher{
		journal:  fj,
		writeRec: false,
		failErr:  errors.New("runner unreachable"),
	}
	engB := NewEngine(storeB, EngineConfig{
		Clock:      clk.Now,
		Dispatcher: dispB,
		Journal:    fj,
		Inspector:  inspector,
		RetryDelay: 5 * time.Second,
	})
	mustCreateGoal(t, engB, "gB")
	_, _ = engB.CreateTask(ctx, domain.Task{TaskID: "tB", GoalID: "gB", Kind: "cmd", SpecVersion: 1}, nil)

	if _, _, err := engB.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce B1: %v", err)
	}
	if dispB.count() != 1 {
		t.Fatalf("expected 1 dispatch attempt, got %d", dispB.count())
	}

	// Immediate StepOnce before RetryDelay MUST NOT re-dispatch (no retry storm).
	if _, _, err := engB.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce B2: %v", err)
	}
	if dispB.count() != 1 {
		t.Fatalf("expected backoff to suppress immediate retry, got calls=%d", dispB.count())
	}

	// Advance clock past RetryDelay and allow Dispatch to succeed.
	dispB.mu.Lock()
	dispB.failErr = nil
	dispB.mu.Unlock()
	clk.Advance(5 * time.Second)
	if _, _, err := engB.StepOnce(ctx); err != nil {
		t.Fatalf("StepOnce B3: %v", err)
	}
	if dispB.count() != 2 {
		t.Fatalf("expected exactly 2 dispatch attempts after backoff, got %d", dispB.count())
	}
	tB, _ := engB.GetTask(ctx, "tB")
	if tB.RunnerJobID != "job-ok-tB" {
		t.Fatalf("expected runner_job_id=job-ok-tB, got %q", tB.RunnerJobID)
	}
}
