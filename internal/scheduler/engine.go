package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
)

// TaskDispatcher delivers a claimed task and its transactional outbox entry to
// a runner or plugin worker and returns the assigned runner job ID.
type TaskDispatcher interface {
	Dispatch(ctx context.Context, task domain.Task, entry OutboxEntry) (runnerJobID string, err error)
}

// EngineConfig configures the event-driven durable task scheduler.
type EngineConfig struct {
	OwnerID             string
	LeaseDuration       time.Duration
	CancelGraceTimeout  time.Duration
	CancelKillTimeout   time.Duration
	ResourceWaitBackoff time.Duration
	RetryDelay          time.Duration
	IdleTimeout         time.Duration
	Clock               func() time.Time
	Dispatcher          TaskDispatcher
	Canceller           CancelSignaler
	Journal             JournalLookup
	Inspector           journal.ProcessInspector
	OnIdleExit          func()
	OnReleaseWriterLock func() error
}

func (c EngineConfig) withDefaults() EngineConfig {
	if c.OwnerID == "" {
		c.OwnerID = "neowarpd"
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = 60 * time.Second
	}
	if c.CancelGraceTimeout <= 0 {
		c.CancelGraceTimeout = 5 * time.Second
	}
	if c.CancelKillTimeout <= 0 {
		c.CancelKillTimeout = 5 * time.Second
	}
	if c.ResourceWaitBackoff <= 0 {
		c.ResourceWaitBackoff = 250 * time.Millisecond
	}
	if c.RetryDelay <= 0 {
		c.RetryDelay = 2 * time.Second
	}
	if c.Clock == nil {
		c.Clock = func() time.Time { return time.Now().UTC() }
	}
	return c
}

// DrainReport summarizes a smooth-upgrade drain and DB writer-lock handoff.
type DrainReport struct {
	DrainedCleanly     bool `json:"drained_cleanly"`
	ParkedTasks        int  `json:"parked_tasks"`
	WriterLockReleased bool `json:"writer_lock_released"`
}

// StatusSnapshot reports point-in-time scheduler workload counters.
type StatusSnapshot struct {
	Draining        bool `json:"draining"`
	ActiveTasks     int  `json:"active_tasks"`
	InFlightTasks   int  `json:"in_flight_tasks"`
	ActiveLeases    int  `json:"active_leases"`
	AttachedClients int  `json:"attached_clients"`
}

// Engine executes the 13-state durable task scheduler using an earliest-deadline
// timer with zero polling loops (ADE §7.1).
type Engine struct {
	store     SchedulerStore
	cfg       EngineConfig
	dispatch  TaskDispatcher
	canceller CancelSignaler
	journal   JournalLookup
	inspector journal.ProcessInspector

	wakeupCh chan struct{}
	wakeups  atomic.Uint64

	attachedClients atomic.Int64
	draining        atomic.Bool

	idleMu    sync.Mutex
	idleSince time.Time
	idleFired bool

	cancelMu     sync.Mutex
	cancelStages map[string]cancelStage

	outboxMu      sync.Mutex
	outboxBackoff map[int64]time.Time

	drainMu        sync.Mutex
	drainWaiters   []chan struct{}
	writerReleased bool
}

// NewEngine creates a Scheduler Engine backed by store.
func NewEngine(store SchedulerStore, cfg EngineConfig) *Engine {
	c := cfg.withDefaults()
	return &Engine{
		store:         store,
		cfg:           c,
		dispatch:      c.Dispatcher,
		canceller:     c.Canceller,
		journal:       c.Journal,
		inspector:     c.Inspector,
		wakeupCh:      make(chan struct{}, 1),
		cancelStages:  make(map[string]cancelStage),
		outboxBackoff: make(map[int64]time.Time),
	}
}

func (e *Engine) now() time.Time {
	return e.cfg.Clock().UTC()
}

// WakeupCount returns how many scheduling passes have executed (diagnostic/test).
func (e *Engine) WakeupCount() uint64 {
	return e.wakeups.Load()
}

// SetAttachedClients updates the count of attached IPC clients for idle exit.
func (e *Engine) SetAttachedClients(n int) {
	if n < 0 {
		n = 0
	}
	e.attachedClients.Store(int64(n))
	e.notifyWakeup()
}

// IsDraining reports whether UpgradeDrain has been initiated.
func (e *Engine) IsDraining() bool {
	return e.draining.Load()
}

// Status returns current active task, lease, drain, and client counts.
func (e *Engine) Status(ctx context.Context) (StatusSnapshot, error) {
	tasks, err := e.store.ListTasks(ctx, TaskFilter{})
	if err != nil {
		return StatusSnapshot{}, err
	}
	leases, err := e.store.ListActiveLeases(ctx)
	if err != nil {
		return StatusSnapshot{}, err
	}
	active := 0
	inFlight := 0
	for _, t := range tasks {
		if !domain.IsTerminal(t.State) {
			active++
		}
		if isInFlightState(t.State) {
			inFlight++
		}
	}
	return StatusSnapshot{
		Draining:        e.draining.Load(),
		ActiveTasks:     active,
		InFlightTasks:   inFlight,
		ActiveLeases:    len(leases),
		AttachedClients: int(e.attachedClients.Load()),
	}, nil
}

// CreateGoal validates and persists a durable Goal.
func (e *Engine) CreateGoal(ctx context.Context, goal domain.Goal) (domain.Goal, error) {
	now := e.now()
	if goal.State == "" {
		goal.State = domain.GoalActive
	}
	if goal.CreatedAt.IsZero() {
		goal.CreatedAt = now
	}
	goal.UpdatedAt = now
	if err := e.store.CreateGoal(ctx, goal); err != nil {
		return domain.Goal{}, err
	}
	return goal, nil
}

// GetGoal returns a goal by ID.
func (e *Engine) GetGoal(ctx context.Context, goalID string) (domain.Goal, error) {
	return e.store.GetGoal(ctx, goalID)
}

// ListGoals returns all goals (optionally filtered by workspaceID).
func (e *Engine) ListGoals(ctx context.Context, workspaceID string) ([]domain.Goal, error) {
	return e.store.ListGoals(ctx, workspaceID)
}

// CancelGoal cancels every non-terminal task belonging to goalID and marks the
// goal cancelled.
func (e *Engine) CancelGoal(ctx context.Context, goalID string) error {
	if _, err := e.store.GetGoal(ctx, goalID); err != nil {
		return err
	}
	tasks, err := e.store.ListTasks(ctx, TaskFilter{GoalID: goalID})
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if domain.IsTerminal(t.State) {
			continue
		}
		if _, err := e.CancelTask(ctx, t.TaskID); err != nil && !errors.Is(err, domain.ErrInvalidTaskTransition) {
			return err
		}
	}
	return e.store.UpdateGoalState(ctx, goalID, domain.GoalCancelled, e.now())
}

// CreateTask validates task invariants and DAG acyclicity, assigns the initial
// state (queued, blocked, or skipped), and persists the task.
func (e *Engine) CreateTask(ctx context.Context, task domain.Task, op *domain.OperationRecord) (domain.Task, error) {
	existing, err := e.store.ListTasks(ctx, TaskFilter{GoalID: task.GoalID})
	if err != nil {
		return domain.Task{}, err
	}
	if err := CheckCandidateDAG(existing, task); err != nil {
		return domain.Task{}, err
	}
	now := e.now()
	if task.SpecVersion < 1 {
		task.SpecVersion = 1
	}
	if task.State == "" {
		task.State = determineInitialState(existing, task.DependsOn)
	}
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	task.UpdatedAt = now
	if err := e.store.CreateTask(ctx, task, op); err != nil {
		return domain.Task{}, err
	}
	e.notifyWakeup()
	return task, nil
}

// CreateTaskBatch validates an entire DAG of tasks together (rejecting any
// multi-node cycle before writing anything) and persists them.
func (e *Engine) CreateTaskBatch(ctx context.Context, goalID string, tasks []domain.Task) ([]domain.Task, error) {
	existing, err := e.store.ListTasks(ctx, TaskFilter{GoalID: goalID})
	if err != nil {
		return nil, err
	}
	combined := append([]domain.Task(nil), existing...)
	seen := make(map[string]struct{}, len(existing)+len(tasks))
	for _, t := range existing {
		seen[t.TaskID] = struct{}{}
	}
	for i := range tasks {
		if tasks[i].GoalID == "" {
			tasks[i].GoalID = goalID
		}
		if tasks[i].GoalID != goalID {
			return nil, fmt.Errorf("%w: task %s goal mismatch", domain.ErrInvalidTask, tasks[i].TaskID)
		}
		if _, dup := seen[tasks[i].TaskID]; dup {
			return nil, fmt.Errorf("%w: task %s", ErrAlreadyExists, tasks[i].TaskID)
		}
		seen[tasks[i].TaskID] = struct{}{}
		combined = append(combined, tasks[i])
	}
	if err := ValidateDAG(combined); err != nil {
		return nil, err
	}

	now := e.now()
	created := make([]domain.Task, 0, len(tasks))
	for _, t := range tasks {
		if t.SpecVersion < 1 {
			t.SpecVersion = 1
		}
		if t.State == "" {
			t.State = determineInitialState(combined, t.DependsOn)
		}
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		t.UpdatedAt = now
		if err := e.store.CreateTask(ctx, t, nil); err != nil {
			return nil, err
		}
		created = append(created, t)
	}
	e.notifyWakeup()
	return created, nil
}

// GetTask returns a task by ID.
func (e *Engine) GetTask(ctx context.Context, taskID string) (domain.Task, error) {
	return e.store.GetTask(ctx, taskID)
}

// ListTasks lists tasks matching filter.
func (e *Engine) ListTasks(ctx context.Context, filter TaskFilter) ([]domain.Task, error) {
	return e.store.ListTasks(ctx, filter)
}

// ReportTaskWaitingInput transitions running -> waiting_input with strict fence CAS.
func (e *Engine) ReportTaskWaitingInput(ctx context.Context, taskID string, fenceToken uint64) (domain.Task, error) {
	t, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskWaitingInput,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		Now:           e.now(),
	})
	if err == nil {
		e.notifyWakeup()
	}
	return t, err
}

// ReportTaskResumed transitions waiting_input -> running with strict fence CAS.
func (e *Engine) ReportTaskResumed(ctx context.Context, taskID string, fenceToken uint64) (domain.Task, error) {
	t, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskRunning,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		Now:           e.now(),
	})
	if err == nil {
		e.notifyWakeup()
	}
	return t, err
}

// ReportTaskVerifying transitions running -> verifying with strict fence CAS.
func (e *Engine) ReportTaskVerifying(
	ctx context.Context, taskID string, fenceToken uint64, resultRef string,
) (domain.Task, error) {
	var refPtr *string
	if resultRef != "" {
		refPtr = &resultRef
	}
	t, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskVerifying,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		ResultRef:     refPtr,
		Now:           e.now(),
	})
	if err == nil {
		e.notifyWakeup()
	}
	return t, err
}

// ReportTaskSucceeded transitions verifying -> succeeded with strict fence CAS,
// releases resource leases, and resolves downstream DAG dependencies.
func (e *Engine) ReportTaskSucceeded(
	ctx context.Context, taskID string, fenceToken uint64, resultRef string,
) (domain.Task, error) {
	now := e.now()
	var refPtr *string
	if resultRef != "" {
		refPtr = &resultRef
	}
	t, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskSucceeded,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		ResultRef:     refPtr,
		ClearWakeup:   true,
		ClearLease:    true,
		ReleaseLeases: true,
		Now:           now,
	})
	if err != nil {
		return domain.Task{}, err
	}
	_, _ = ResolveGoalDAG(ctx, e.store, t.GoalID, now)
	e.notifyWakeup()
	e.notifyDrainWaiters()
	return t, nil
}

// ReportTaskRetryWait transitions verifying -> retry_wait with strict fence CAS,
// releases leases, and schedules an exact wakeup deadline (zero polling).
func (e *Engine) ReportTaskRetryWait(
	ctx context.Context, taskID string, fenceToken uint64, retryAfter time.Duration,
) (domain.Task, error) {
	now := e.now()
	if retryAfter <= 0 {
		retryAfter = e.cfg.RetryDelay
	}
	wakeup := now.Add(retryAfter)
	t, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskRetryWait,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		NextWakeupAt:  &wakeup,
		ClearLease:    true,
		ReleaseLeases: true,
		Now:           now,
	})
	if err == nil {
		e.notifyWakeup()
		e.notifyDrainWaiters()
	}
	return t, err
}

// ReportTaskFailed transitions running -> failed with strict fence CAS,
// releases leases, and cascades downstream blocked -> skipped.
func (e *Engine) ReportTaskFailed(ctx context.Context, taskID string, fenceToken uint64) (domain.Task, error) {
	now := e.now()
	t, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskFailed,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		ClearWakeup:   true,
		ClearLease:    true,
		ReleaseLeases: true,
		Now:           now,
	})
	if err != nil {
		return domain.Task{}, err
	}
	_, _ = ResolveGoalDAG(ctx, e.store, t.GoalID, now)
	e.notifyWakeup()
	e.notifyDrainWaiters()
	return t, nil
}

// ReportTaskOutcomeUnknown transitions running -> outcome_unknown with strict
// fence CAS and freezes all resource leases until reconciled.
func (e *Engine) ReportTaskOutcomeUnknown(ctx context.Context, taskID string, fenceToken uint64) (domain.Task, error) {
	now := e.now()
	t, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskOutcomeUnknown,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		ClearWakeup:   true,
		FreezeLeases:  true,
		Now:           now,
	})
	if err == nil {
		e.notifyWakeup()
		e.notifyDrainWaiters()
	}
	return t, err
}

// ResolveOutcomeUnknown transitions an outcome_unknown task to running,
// verifying, or cancelling with strict fence CAS.
func (e *Engine) ResolveOutcomeUnknown(
	ctx context.Context, taskID string, fenceToken uint64, nextState domain.TaskState,
) (domain.Task, error) {
	now := e.now()
	req := TransitionRequest{
		TaskID:        taskID,
		ToState:       nextState,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		Now:           now,
	}
	if nextState == domain.TaskCancelling {
		dl := now.Add(e.cfg.CancelGraceTimeout)
		req.NextWakeupAt = &dl
		e.setCancelStage(taskID, cancelStageGrace)
	}
	t, err := e.store.TransitionTask(ctx, req)
	if err == nil {
		e.notifyWakeup()
	}
	return t, err
}

// UpgradeDrain performs a smooth-upgrade drain and handoff (ADE §11.2):
//  1. Stops claiming new tasks immediately (queued tasks remain durable in DB).
//  2. Waits up to ctx's deadline for in-flight tasks to finish; any remaining
//     tasks stay safely parked in durable storage for the replacement daemon.
//  3. Calls OnReleaseWriterLock to release the single-writer DB lock cleanly.
func (e *Engine) UpgradeDrain(ctx context.Context) (DrainReport, error) {
	e.draining.Store(true)
	e.notifyWakeup()

	var report DrainReport
	for {
		inFlight, err := e.countInFlight(ctx)
		if err != nil {
			return report, err
		}
		if inFlight == 0 {
			report.DrainedCleanly = true
			report.ParkedTasks = 0
			break
		}
		waitCh := e.registerDrainWaiter()
		// Re-check after registering to avoid missing a concurrent finish.
		inFlight, err = e.countInFlight(ctx)
		if err != nil {
			return report, err
		}
		if inFlight == 0 {
			report.DrainedCleanly = true
			report.ParkedTasks = 0
			break
		}
		select {
		case <-waitCh:
		case <-ctx.Done():
			rem, _ := e.countInFlight(context.Background())
			report.DrainedCleanly = rem == 0
			report.ParkedTasks = rem
			goto releaseLock
		}
	}

releaseLock:
	if err := e.releaseWriterLockOnce(); err != nil {
		return report, err
	}
	report.WriterLockReleased = true
	return report, nil
}

// StepOnce runs a single scheduling pass (process due deadlines, dispatch
// pending outbox and queued tasks, evaluate idle state) and returns the next
// earliest wakeup deadline, if any.
func (e *Engine) StepOnce(ctx context.Context) (time.Time, bool, error) {
	e.wakeups.Add(1)
	now := e.now()

	if err := e.processDueTasks(ctx, now); err != nil {
		return time.Time{}, false, err
	}
	if !e.draining.Load() {
		if err := e.dispatchPendingOutbox(ctx); err != nil {
			return time.Time{}, false, err
		}
		if err := e.dispatchQueuedTasks(ctx); err != nil {
			return time.Time{}, false, err
		}
	}

	nextStoreWakeup, hasStoreWakeup, err := e.store.NextWakeup(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	nextOutboxWakeup, hasOutboxWakeup := e.earliestOutboxBackoff()
	nextWakeup, hasWakeup, _ := earliestTime(nextStoreWakeup, hasStoreWakeup, nextOutboxWakeup, hasOutboxWakeup)

	idleDeadline, hasIdle, idleTriggered, err := e.evaluateIdle(ctx, now)
	if err != nil {
		return time.Time{}, false, err
	}
	if idleTriggered && e.cfg.OnIdleExit != nil {
		e.cfg.OnIdleExit()
	}

	return earliestTime(nextWakeup, hasWakeup, idleDeadline, hasIdle)
}

// Run executes the event-driven scheduler loop until ctx is cancelled. It uses
// a single earliest-deadline timer with zero polling intervals.
func (e *Engine) Run(ctx context.Context) error {
	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerCh = nil
		}
	}
	defer stopTimer()

	for {
		nextAt, hasNext, err := e.StepOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}

		stopTimer()
		if hasNext {
			wait := nextAt.Sub(e.now())
			if wait < 0 {
				wait = 0
			}
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			timerCh = timer.C
		}

		select {
		case <-ctx.Done():
			return nil
		case <-e.wakeupCh:
		case <-timerCh:
		}
	}
}

func (e *Engine) processDueTasks(ctx context.Context, now time.Time) error {
	due, err := e.store.ListDueTasks(ctx, now)
	if err != nil {
		return err
	}
	for _, item := range due {
		switch item.Reason {
		case DueRetry, DueResourceWait:
			if _, err := e.store.TransitionTask(ctx, TransitionRequest{
				TaskID:      item.Task.TaskID,
				ToState:     domain.TaskQueued,
				ClearWakeup: true,
				Now:         now,
			}); err != nil && !errors.Is(err, domain.ErrInvalidTaskTransition) {
				return err
			}
		case DueCancelTimeout:
			if err := e.handleCancelTimeout(ctx, item.Task, now); err != nil &&
				!errors.Is(err, domain.ErrInvalidTaskTransition) {
				return err
			}
		case DueLeaseExpired:
			if item.Task.State == domain.TaskVerifying {
				retryAt := now.Add(e.cfg.RetryDelay)
				if _, err := e.store.TransitionTask(ctx, TransitionRequest{
					TaskID:        item.Task.TaskID,
					ToState:       domain.TaskRetryWait,
					RequireFence:  true,
					ExpectedFence: item.Task.FenceToken,
					NextWakeupAt:  &retryAt,
					ClearLease:    true,
					ReleaseLeases: true,
					Now:           now,
				}); err != nil && !errors.Is(err, domain.ErrInvalidTaskTransition) &&
					!errors.Is(err, domain.ErrStaleFenceToken) {
					return err
				}
				e.notifyDrainWaiters()
				continue
			}
			if _, err := e.store.TransitionTask(ctx, TransitionRequest{
				TaskID:        item.Task.TaskID,
				ToState:       domain.TaskOutcomeUnknown,
				RequireFence:  true,
				ExpectedFence: item.Task.FenceToken,
				ClearWakeup:   true,
				ClearLease:    true,
				FreezeLeases:  true,
				Now:           now,
			}); err != nil && !errors.Is(err, domain.ErrInvalidTaskTransition) &&
				!errors.Is(err, domain.ErrStaleFenceToken) {
				return err
			}
			e.notifyDrainWaiters()
		}
	}
	return nil
}

func (e *Engine) dispatchPendingOutbox(ctx context.Context) error {
	if e.dispatch == nil {
		return nil
	}
	entries, err := e.store.ListPendingOutbox(ctx)
	if err != nil {
		return err
	}
	now := e.now()
	for _, entry := range entries {
		// Always consult runner journal BEFORE re-dispatching a pending outbox
		// entry so a job that started before a dispatch timeout is reconciled
		// instead of launched a second time (ADE §7.1).
		if e.journal != nil {
			outcome, _, rerr := e.reconcileOutboxEntry(ctx, entry, now, e.inspector)
			if rerr != nil {
				return rerr
			}
			if outcome != outboxOutcomeNeedsDispatch {
				continue
			}
		}

		if retryAt, ok := e.getOutboxBackoff(entry.OutboxID); ok && now.Before(retryAt) {
			continue
		}

		task, err := e.store.GetTask(ctx, entry.TaskID)
		if err != nil {
			e.clearOutboxBackoff(entry.OutboxID)
			continue
		}
		if task.State != domain.TaskRunning || task.FenceToken != entry.FenceToken {
			e.clearOutboxBackoff(entry.OutboxID)
			continue
		}
		jobID, derr := e.dispatch.Dispatch(ctx, task, entry)
		if derr != nil {
			e.setOutboxBackoff(entry.OutboxID, e.now().Add(e.cfg.RetryDelay))
			continue
		}
		e.clearOutboxBackoff(entry.OutboxID)
		if err := e.store.MarkOutboxDispatched(ctx, entry.OutboxID, entry.FenceToken, jobID, e.now()); err != nil {
			if errors.Is(err, domain.ErrStaleFenceToken) {
				continue
			}
			return err
		}
	}
	return nil
}

func (e *Engine) dispatchQueuedTasks(ctx context.Context) error {
	if e.dispatch == nil {
		return nil
	}
	queued, err := e.store.ListTasks(ctx, TaskFilter{States: []domain.TaskState{domain.TaskQueued}})
	if err != nil {
		return err
	}
	for _, t := range queued {
		if e.draining.Load() {
			return nil
		}
		now := e.now()
		payload, _ := json.Marshal(map[string]any{
			"task_id": t.TaskID,
			"goal_id": t.GoalID,
			"kind":    t.Kind,
			"attempt": t.Attempt + 1,
		})
		claim, err := e.store.ClaimTask(ctx, ClaimRequest{
			TaskID:        t.TaskID,
			LeaseOwner:    e.cfg.OwnerID,
			LeaseDeadline: now.Add(e.cfg.LeaseDuration),
			Target:        "runner",
			Action:        "dispatch",
			PayloadJSON:   payload,
			Now:           now,
		})
		if err != nil {
			if errors.Is(err, ErrResourceUnavailable) {
				wakeup := now.Add(e.cfg.ResourceWaitBackoff)
				_, _ = e.store.TransitionTask(ctx, TransitionRequest{
					TaskID:       t.TaskID,
					ToState:      domain.TaskWaitingResource,
					NextWakeupAt: &wakeup,
					Now:          now,
				})
				continue
			}
			if errors.Is(err, domain.ErrInvalidTaskTransition) {
				continue
			}
			return err
		}

		jobID, derr := e.dispatch.Dispatch(ctx, claim.Task, claim.Outbox)
		if derr != nil {
			// Keep pending outbox durable for journal reconciliation and arm
			// bounded backoff so repeated dispatch failures never busy-loop.
			e.setOutboxBackoff(claim.Outbox.OutboxID, e.now().Add(e.cfg.RetryDelay))
			continue
		}
		e.clearOutboxBackoff(claim.Outbox.OutboxID)
		if err := e.store.MarkOutboxDispatched(
			ctx, claim.Outbox.OutboxID, claim.Task.FenceToken, jobID, e.now(),
		); err != nil && !errors.Is(err, domain.ErrStaleFenceToken) {
			return err
		}
	}
	return nil
}

func (e *Engine) evaluateIdle(ctx context.Context, now time.Time) (time.Time, bool, bool, error) {
	if e.cfg.IdleTimeout <= 0 {
		return time.Time{}, false, false, nil
	}
	tasks, err := e.store.ListTasks(ctx, TaskFilter{})
	if err != nil {
		return time.Time{}, false, false, err
	}
	active := 0
	for _, t := range tasks {
		if !domain.IsTerminal(t.State) {
			active++
		}
	}
	clients := e.attachedClients.Load()

	e.idleMu.Lock()
	defer e.idleMu.Unlock()
	if active > 0 || clients > 0 {
		e.idleSince = time.Time{}
		e.idleFired = false
		return time.Time{}, false, false, nil
	}
	if e.idleFired {
		return time.Time{}, false, false, nil
	}
	if e.idleSince.IsZero() {
		e.idleSince = now
	}
	deadline := e.idleSince.Add(e.cfg.IdleTimeout)
	if !deadline.After(now) {
		e.idleFired = true
		return time.Time{}, false, true, nil
	}
	return deadline, true, false, nil
}

func (e *Engine) setOutboxBackoff(outboxID int64, retryAt time.Time) {
	e.outboxMu.Lock()
	e.outboxBackoff[outboxID] = retryAt.UTC()
	e.outboxMu.Unlock()
}

func (e *Engine) getOutboxBackoff(outboxID int64) (time.Time, bool) {
	e.outboxMu.Lock()
	defer e.outboxMu.Unlock()
	t, ok := e.outboxBackoff[outboxID]
	return t, ok
}

func (e *Engine) clearOutboxBackoff(outboxID int64) {
	e.outboxMu.Lock()
	delete(e.outboxBackoff, outboxID)
	e.outboxMu.Unlock()
}

func (e *Engine) earliestOutboxBackoff() (time.Time, bool) {
	e.outboxMu.Lock()
	defer e.outboxMu.Unlock()
	var earliest time.Time
	found := false
	for _, ts := range e.outboxBackoff {
		if !found || ts.Before(earliest) {
			earliest = ts
			found = true
		}
	}
	return earliest, found
}

func (e *Engine) notifyWakeup() {
	select {
	case e.wakeupCh <- struct{}{}:
	default:
	}
}

func (e *Engine) countInFlight(ctx context.Context) (int, error) {
	tasks, err := e.store.ListTasks(ctx, TaskFilter{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range tasks {
		if isInFlightState(t.State) {
			n++
		}
	}
	return n, nil
}

func (e *Engine) registerDrainWaiter() chan struct{} {
	ch := make(chan struct{}, 1)
	e.drainMu.Lock()
	e.drainWaiters = append(e.drainWaiters, ch)
	e.drainMu.Unlock()
	return ch
}

func (e *Engine) notifyDrainWaiters() {
	e.drainMu.Lock()
	waiters := e.drainWaiters
	e.drainWaiters = nil
	e.drainMu.Unlock()
	for _, ch := range waiters {
		close(ch)
	}
}

func (e *Engine) releaseWriterLockOnce() error {
	e.drainMu.Lock()
	if e.writerReleased {
		e.drainMu.Unlock()
		return nil
	}
	e.writerReleased = true
	e.drainMu.Unlock()
	if e.cfg.OnReleaseWriterLock != nil {
		return e.cfg.OnReleaseWriterLock()
	}
	return nil
}

func isInFlightState(s domain.TaskState) bool {
	return s == domain.TaskRunning || s == domain.TaskVerifying || s == domain.TaskCancelling
}

func earliestTime(a time.Time, hasA bool, b time.Time, hasB bool) (time.Time, bool, error) {
	switch {
	case hasA && hasB:
		if a.Before(b) {
			return a, true, nil
		}
		return b, true, nil
	case hasA:
		return a, true, nil
	case hasB:
		return b, true, nil
	default:
		return time.Time{}, false, nil
	}
}
