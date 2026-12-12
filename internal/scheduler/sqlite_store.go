package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

// SQLiteStoreOptions configures a SQLiteSchedulerStore adapter over *store.Store.
type SQLiteStoreOptions struct {
	// Redactor scrubs secrets before any event payload is persisted to SQLite.
	// When nil, a default redact.Pipeline with built-in patterns is created.
	Redactor *redact.Pipeline
	// Audit optionally accumulates non-sensitive event redaction telemetry.
	Audit *redact.AuditAggregator
	// OwnsDB controls whether Close() also closes the underlying *store.Store.
	// ReleaseWriterLock() always checkpoints and closes the writer pool for handoff.
	OwnsDB bool
}

// SQLiteSchedulerStore adapts the single-writer WAL SQLite *store.Store to the
// scheduler.SchedulerStore contract with mandatory pre-persistence redaction
// and UpgradeDrain stop-write handoff (ADE §7.1, §9.2, §9.3).
type SQLiteSchedulerStore struct {
	db       *store.Store
	redactor *redact.Pipeline
	audit    *redact.AuditAggregator
	ownsDB   bool

	drained   atomic.Bool
	handoffMu sync.Mutex
}

var _ SchedulerStore = (*SQLiteSchedulerStore)(nil)

var nonTerminalTaskStates = []domain.TaskState{
	domain.TaskQueued,
	domain.TaskBlocked,
	domain.TaskRunning,
	domain.TaskWaitingResource,
	domain.TaskWaitingInput,
	domain.TaskVerifying,
	domain.TaskRetryWait,
	domain.TaskOutcomeUnknown,
	domain.TaskCancelling,
}

// NewSQLiteSchedulerStore wraps db in a durable SchedulerStore with mandatory
// secret redaction on all event writes.
func NewSQLiteSchedulerStore(db *store.Store, opts SQLiteStoreOptions) (*SQLiteSchedulerStore, error) {
	if db == nil {
		return nil, errors.New("scheduler: sqlite store is nil")
	}
	redactor := opts.Redactor
	if redactor == nil {
		var err error
		redactor, err = redact.NewPipeline(redact.Config{})
		if err != nil {
			return nil, fmt.Errorf("scheduler: init default redactor: %w", err)
		}
	}
	audit := opts.Audit
	if audit == nil {
		audit = redact.NewAuditAggregator()
	}
	return &SQLiteSchedulerStore{
		db:       db,
		redactor: redactor,
		audit:    audit,
		ownsDB:   opts.OwnsDB,
	}, nil
}

// DB returns the underlying *store.Store for diagnostics or read-only queries.
func (s *SQLiteSchedulerStore) DB() *store.Store {
	return s.db
}

// Redactor returns the active pre-persistence secret redaction pipeline.
func (s *SQLiteSchedulerStore) Redactor() *redact.Pipeline {
	return s.redactor
}

// Audit returns the non-sensitive redaction telemetry aggregator.
func (s *SQLiteSchedulerStore) Audit() *redact.AuditAggregator {
	return s.audit
}

// IsDrained reports whether ReleaseWriterLock has stopped writes for handoff.
func (s *SQLiteSchedulerStore) IsDrained() bool {
	return s.drained.Load()
}

// ReleaseWriterLock performs the stop-write UpgradeDrain handoff (ADE §11.2):
// rejects all subsequent mutations with ErrDraining, checkpoints and truncates
// the SQLite WAL, and closes the database pools so a replacement neowarpd can
// acquire the single-writer lock immediately with zero leaked file handles.
func (s *SQLiteSchedulerStore) ReleaseWriterLock() error {
	s.handoffMu.Lock()
	defer s.handoffMu.Unlock()

	if s.drained.Swap(true) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var errs []error
	if _, err := s.db.CheckpointTruncate(ctx); err != nil && !errors.Is(err, store.ErrClosed) {
		errs = append(errs, fmt.Errorf("scheduler: wal checkpoint on drain: %w", err))
	}
	if err := s.db.Close(); err != nil && !errors.Is(err, store.ErrClosed) {
		errs = append(errs, fmt.Errorf("scheduler: close sqlite on drain: %w", err))
	}
	return errors.Join(errs...)
}

// Close closes the underlying SQLite store when owned by this adapter.
func (s *SQLiteSchedulerStore) Close() error {
	s.handoffMu.Lock()
	defer s.handoffMu.Unlock()

	s.drained.Store(true)
	if !s.ownsDB {
		return nil
	}
	if err := s.db.Close(); err != nil && !errors.Is(err, store.ErrClosed) {
		return err
	}
	return nil
}

func (s *SQLiteSchedulerStore) checkWritable() error {
	if s.drained.Load() {
		return ErrDraining
	}
	return nil
}

func (s *SQLiteSchedulerStore) CreateGoal(ctx context.Context, goal domain.Goal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	if err := s.db.CreateGoal(ctx, goal); err != nil {
		return mapStoreErr(err, "goal", goal.GoalID)
	}
	return nil
}

func (s *SQLiteSchedulerStore) GetGoal(ctx context.Context, goalID string) (domain.Goal, error) {
	if err := ctx.Err(); err != nil {
		return domain.Goal{}, err
	}
	if s.drained.Load() {
		return domain.Goal{}, ErrDraining
	}
	g, err := s.db.GetGoal(ctx, goalID)
	if err != nil {
		return domain.Goal{}, mapStoreErr(err, "goal", goalID)
	}
	return g, nil
}

func (s *SQLiteSchedulerStore) ListGoals(ctx context.Context, workspaceID string) ([]domain.Goal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.drained.Load() {
		return nil, ErrDraining
	}
	goals, err := s.db.ListGoals(ctx, store.GoalFilter{WorkspaceID: workspaceID})
	if err != nil {
		return nil, mapStoreErr(err, "goal", workspaceID)
	}
	return goals, nil
}

func (s *SQLiteSchedulerStore) UpdateGoalState(
	ctx context.Context, goalID string, state domain.GoalState, _ time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	if !state.Valid() {
		return fmt.Errorf("%w: invalid state %q", domain.ErrInvalidGoal, state)
	}
	if err := s.db.UpdateGoalState(ctx, goalID, state); err != nil {
		return mapStoreErr(err, "goal", goalID)
	}
	return nil
}

// RecordOperation inserts or idempotently verifies an operation row in SQLite.
func (s *SQLiteSchedulerStore) RecordOperation(
	ctx context.Context, req store.RecordOperationRequest,
) (store.Operation, bool, error) {
	if err := ctx.Err(); err != nil {
		return store.Operation{}, false, err
	}
	if err := s.checkWritable(); err != nil {
		return store.Operation{}, false, err
	}
	op, created, err := s.db.RecordOperation(ctx, req)
	if err != nil {
		return store.Operation{}, false, mapStoreErr(err, "operation", req.OperationID)
	}
	return op, created, nil
}

// UpdateTaskWithFence executes a fenced CAS update directly on SQLite tasks.
func (s *SQLiteSchedulerStore) UpdateTaskWithFence(
	ctx context.Context, req store.TaskFenceUpdate,
) (store.TaskRecord, error) {
	if err := ctx.Err(); err != nil {
		return store.TaskRecord{}, err
	}
	if err := s.checkWritable(); err != nil {
		return store.TaskRecord{}, err
	}
	rec, err := s.db.UpdateTaskWithFence(ctx, req)
	if err != nil {
		return store.TaskRecord{}, mapStoreErr(err, "task", req.TaskID)
	}
	return rec, nil
}

// AppendEvent redacts all event fields and JSON payloads through redact.Pipeline
// before persisting to the SQLite events table so zero plaintext secrets can
// ever reach disk.
func (s *SQLiteSchedulerStore) AppendEvent(
	ctx context.Context, ev store.Event,
) (store.Event, bool, error) {
	if err := ctx.Err(); err != nil {
		return store.Event{}, false, err
	}
	if err := s.checkWritable(); err != nil {
		return store.Event{}, false, err
	}

	rawPayload := []byte(strings.TrimSpace(ev.PayloadJSON))
	if len(rawPayload) == 0 {
		rawPayload = []byte("{}")
	}
	redRes, err := s.redactor.RedactEventPayload(
		ctx,
		ev.EventType,
		map[string]string{"source": ev.Source},
		rawPayload,
	)
	if err != nil {
		return store.Event{}, false, fmt.Errorf("scheduler: redact event payload: %w", err)
	}
	if s.audit != nil {
		s.audit.Record(redRes.Stats)
	}

	safePayload := strings.TrimSpace(string(redRes.PayloadJSON))
	if safePayload == "" {
		safePayload = "{}"
	} else if !json.Valid([]byte(safePayload)) {
		wrapped, merr := json.Marshal(map[string]string{"raw": safePayload})
		if merr != nil {
			return store.Event{}, false, fmt.Errorf("scheduler: marshal redacted payload: %w", merr)
		}
		safePayload = string(wrapped)
	}

	ev.EventType = redRes.EventType
	if src, ok := redRes.Fields["source"]; ok {
		ev.Source = src
	}
	ev.PayloadJSON = safePayload
	ev.Redacted = true

	stored, inserted, err := s.db.AppendEvent(ctx, ev)
	if err != nil {
		return store.Event{}, false, mapStoreErr(err, "event", ev.EventType)
	}
	return stored, inserted, nil
}

// ReadEventsSince queries persisted redacted events with event_id > afterEventID.
func (s *SQLiteSchedulerStore) ReadEventsSince(
	ctx context.Context, afterEventID int64, filter store.EventFilter,
) ([]store.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.drained.Load() {
		return nil, ErrDraining
	}
	events, err := s.db.ReadEventsSince(ctx, afterEventID, filter)
	if err != nil {
		return nil, mapStoreErr(err, "event", filter.TaskID)
	}
	return events, nil
}

func (s *SQLiteSchedulerStore) CreateTask(
	ctx context.Context, task domain.Task, op *domain.OperationRecord,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	if err := task.Validate(); err != nil {
		return err
	}
	if op != nil {
		if err := op.Validate(); err != nil {
			return err
		}
		if _, _, err := s.db.RecordOperation(ctx, store.RecordOperationRequest{
			OperationID:      op.OperationID,
			Kind:             op.Kind,
			PayloadHash:      op.PayloadHash,
			State:            op.State,
			ExternalEntityID: op.ExternalEntityID,
			CreatedAt:        op.CreatedAt,
		}); err != nil {
			return mapStoreErr(err, "operation", op.OperationID)
		}
		task.OperationID = op.OperationID
	}
	if err := s.db.CreateTask(ctx, store.TaskRecord{Task: task}); err != nil {
		return mapStoreErr(err, "task", task.TaskID)
	}
	return nil
}

func (s *SQLiteSchedulerStore) GetTask(ctx context.Context, taskID string) (domain.Task, error) {
	if err := ctx.Err(); err != nil {
		return domain.Task{}, err
	}
	if s.drained.Load() {
		return domain.Task{}, ErrDraining
	}
	rec, err := s.db.GetTask(ctx, taskID)
	if err != nil {
		return domain.Task{}, mapStoreErr(err, "task", taskID)
	}
	return rec.Task, nil
}

func (s *SQLiteSchedulerStore) ListTasks(ctx context.Context, filter TaskFilter) ([]domain.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.drained.Load() {
		return nil, nil
	}
	recs, err := s.db.ListTasks(ctx, store.TaskFilter{
		GoalID: filter.GoalID,
		States: filter.States,
	})
	if err != nil {
		if errors.Is(err, store.ErrClosed) && s.drained.Load() {
			return nil, nil
		}
		return nil, mapStoreErr(err, "task", filter.GoalID)
	}
	out := make([]domain.Task, len(recs))
	for i, r := range recs {
		out[i] = r.Task
	}
	return out, nil
}

func (s *SQLiteSchedulerStore) TransitionTask(
	ctx context.Context, req TransitionRequest,
) (domain.Task, error) {
	if err := ctx.Err(); err != nil {
		return domain.Task{}, err
	}
	if err := s.checkWritable(); err != nil {
		return domain.Task{}, err
	}
	now := req.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var updated store.TaskRecord
	if req.RequireFence {
		var err error
		updated, err = s.updateTaskFenced(ctx, req, req.ExpectedFence, now)
		if err != nil {
			return domain.Task{}, err
		}
	} else {
		cur, err := s.db.GetTask(ctx, req.TaskID)
		if err != nil {
			return domain.Task{}, mapStoreErr(err, "task", req.TaskID)
		}
		if cur.FenceToken > 0 {
			updated, err = s.updateTaskFenced(ctx, req, cur.FenceToken, now)
			if err != nil {
				return domain.Task{}, err
			}
		} else {
			toState := req.ToState
			if toState == "" {
				toState = cur.State
			}
			tReq := store.TaskTransitionRequest{
				TaskID:            req.TaskID,
				FromState:         cur.State,
				ToState:           toState,
				FenceToken:        0,
				NextWakeupAt:      req.NextWakeupAt,
				ClearNextWakeupAt: req.ClearWakeup && req.NextWakeupAt == nil,
				ResultRef:         req.ResultRef,
				Now:               now,
			}
			updated, err = s.db.TransitionTask(ctx, tReq)
			if err != nil {
				return domain.Task{}, mapStoreErr(err, "task", req.TaskID)
			}
		}
	}

	if req.FreezeLeases {
		if err := s.FreezeTaskLeases(ctx, updated.TaskID, now); err != nil {
			return domain.Task{}, err
		}
	} else if req.ReleaseLeases {
		if err := s.ReleaseTaskLeases(ctx, updated.TaskID, now); err != nil {
			return domain.Task{}, err
		}
	}
	return updated.Task, nil
}

func (s *SQLiteSchedulerStore) updateTaskFenced(
	ctx context.Context, req TransitionRequest, fenceToken uint64, now time.Time,
) (store.TaskRecord, error) {
	upd := store.TaskFenceUpdate{
		TaskID:            req.TaskID,
		FenceToken:        fenceToken,
		RunnerJobID:       req.RunnerJobID,
		ResultRef:         req.ResultRef,
		NextWakeupAt:      req.NextWakeupAt,
		ClearNextWakeupAt: req.ClearWakeup && req.NextWakeupAt == nil,
		Now:               now,
	}
	if req.ToState != "" {
		st := req.ToState
		upd.State = &st
	}
	if req.ClearLease {
		empty := ""
		upd.LeaseOwner = &empty
		upd.ClearLeaseDeadline = true
	}
	rec, err := s.db.UpdateTaskWithFence(ctx, upd)
	if err != nil {
		return store.TaskRecord{}, mapStoreErr(err, "task", req.TaskID)
	}
	return rec, nil
}

func (s *SQLiteSchedulerStore) ClaimTask(ctx context.Context, req ClaimRequest) (ClaimResult, error) {
	if err := ctx.Err(); err != nil {
		return ClaimResult{}, err
	}
	if err := s.checkWritable(); err != nil {
		return ClaimResult{}, err
	}

	rec, err := s.db.GetTask(ctx, req.TaskID)
	if err != nil {
		return ClaimResult{}, mapStoreErr(err, "task", req.TaskID)
	}

	primaryResID, primaryResKind, extraLeases := buildClaimLeases(rec.ResourceClaims)
	payloadJSON := string(defaultPayload(req.PayloadJSON))

	claimRes, err := s.db.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:        req.TaskID,
		LeaseOwner:    req.LeaseOwner,
		ResourceID:    primaryResID,
		ResourceKind:  primaryResKind,
		ExtraLeases:   extraLeases,
		LeaseDeadline: req.LeaseDeadline,
		OperationID:   req.OperationID,
		OperationKind: rec.Kind,
		OutboxTarget:  req.Target,
		OutboxAction:  req.Action,
		PayloadJSON:   payloadJSON,
		Now:           req.Now,
	})
	if err != nil {
		return ClaimResult{}, mapStoreErr(err, "task", req.TaskID)
	}

	leases := make([]Lease, len(claimRes.Leases))
	for i, l := range claimRes.Leases {
		leases[i] = fromStoreLease(l)
	}
	return ClaimResult{
		Task:   claimRes.Task.Task,
		Outbox: fromStoreOutbox(claimRes.Outbox),
		Leases: leases,
	}, nil
}

func (s *SQLiteSchedulerStore) MarkOutboxDispatched(
	ctx context.Context, outboxID int64, fenceToken uint64, runnerJobID string, now time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	entry, err := s.db.GetOutbox(ctx, outboxID)
	if err != nil {
		return mapStoreErr(err, "outbox", fmt.Sprintf("%d", outboxID))
	}
	if entry.FenceToken != fenceToken {
		return fmt.Errorf(
			"%w: outbox fence %d != %d", domain.ErrStaleFenceToken, fenceToken, entry.FenceToken,
		)
	}
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	upd := store.TaskFenceUpdate{
		TaskID:     entry.TaskID,
		FenceToken: fenceToken,
		Now:        ts,
	}
	if runnerJobID != "" {
		jobID := runnerJobID
		upd.RunnerJobID = &jobID
	}
	if _, err := s.db.UpdateTaskWithFence(ctx, upd); err != nil {
		return mapStoreErr(err, "task", entry.TaskID)
	}
	if err := s.db.UpdateOutboxStatus(ctx, outboxID, store.OutboxDispatched, &ts); err != nil {
		return mapStoreErr(err, "outbox", fmt.Sprintf("%d", outboxID))
	}
	if entry.OperationID != "" {
		if err := s.db.UpdateOperationState(
			ctx, entry.OperationID, domain.OperationDispatched, runnerJobID, "", "",
		); err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreErr(err, "operation", entry.OperationID)
		}
	}
	return nil
}

func (s *SQLiteSchedulerStore) UpdateOutboxStatus(
	ctx context.Context, outboxID int64, status OutboxStatus, now time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	var dispatchedAt *time.Time
	if status == OutboxDispatched {
		ts := now.UTC()
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		dispatchedAt = &ts
	}
	if err := s.db.UpdateOutboxStatus(ctx, outboxID, store.OutboxStatus(status), dispatchedAt); err != nil {
		return mapStoreErr(err, "outbox", fmt.Sprintf("%d", outboxID))
	}
	return nil
}

func (s *SQLiteSchedulerStore) ListPendingOutbox(ctx context.Context) ([]OutboxEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.drained.Load() {
		return nil, nil
	}
	rows, err := s.db.ListOutbox(ctx, store.OutboxFilter{Status: store.OutboxPending})
	if err != nil {
		if errors.Is(err, store.ErrClosed) && s.drained.Load() {
			return nil, nil
		}
		return nil, mapStoreErr(err, "outbox", "pending")
	}
	out := make([]OutboxEntry, len(rows))
	for i, r := range rows {
		out[i] = fromStoreOutbox(r)
	}
	return out, nil
}

func (s *SQLiteSchedulerStore) CancelTaskPendingOutbox(
	ctx context.Context, taskID string, now time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	rows, err := s.db.ListOutbox(ctx, store.OutboxFilter{
		Status: store.OutboxPending,
		TaskID: taskID,
	})
	if err != nil {
		return mapStoreErr(err, "outbox", taskID)
	}
	for _, r := range rows {
		if err := s.db.UpdateOutboxStatus(ctx, r.OutboxID, store.OutboxCancelled, nil); err != nil &&
			!errors.Is(err, store.ErrNotFound) {
			return mapStoreErr(err, "outbox", fmt.Sprintf("%d", r.OutboxID))
		}
	}
	return nil
}

func (s *SQLiteSchedulerStore) ListTaskLeases(ctx context.Context, taskID string) ([]Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.drained.Load() {
		return nil, ErrDraining
	}
	rows, err := s.db.ListLeases(ctx, store.LeaseFilter{TaskID: taskID})
	if err != nil {
		return nil, mapStoreErr(err, "lease", taskID)
	}
	out := make([]Lease, len(rows))
	for i, r := range rows {
		out[i] = fromStoreLease(r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeaseID < out[j].LeaseID })
	return out, nil
}

func (s *SQLiteSchedulerStore) ListActiveLeases(ctx context.Context) ([]Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.drained.Load() {
		return nil, nil
	}
	activeRows, err := s.db.ListLeases(ctx, store.LeaseFilter{State: store.LeaseActive})
	if err != nil {
		if errors.Is(err, store.ErrClosed) && s.drained.Load() {
			return nil, nil
		}
		return nil, mapStoreErr(err, "lease", "active")
	}
	frozenRows, err := s.db.ListLeases(ctx, store.LeaseFilter{State: store.LeaseFrozen})
	if err != nil {
		if errors.Is(err, store.ErrClosed) && s.drained.Load() {
			return nil, nil
		}
		return nil, mapStoreErr(err, "lease", "frozen")
	}
	out := make([]Lease, 0, len(activeRows)+len(frozenRows))
	for _, r := range activeRows {
		out = append(out, fromStoreLease(r))
	}
	for _, r := range frozenRows {
		out = append(out, fromStoreLease(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeaseID < out[j].LeaseID })
	return out, nil
}

func (s *SQLiteSchedulerStore) FreezeTaskLeases(
	ctx context.Context, taskID string, _ time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	rows, err := s.db.ListLeases(ctx, store.LeaseFilter{
		TaskID: taskID,
		State:  store.LeaseActive,
	})
	if err != nil {
		return mapStoreErr(err, "lease", taskID)
	}
	for _, l := range rows {
		if err := s.db.UpdateLeaseState(ctx, l.LeaseID, store.LeaseFrozen, nil); err != nil &&
			!errors.Is(err, store.ErrNotFound) {
			return mapStoreErr(err, "lease", l.LeaseID)
		}
	}
	return nil
}

func (s *SQLiteSchedulerStore) ReleaseTaskLeases(
	ctx context.Context, taskID string, now time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	rows, err := s.db.ListLeases(ctx, store.LeaseFilter{TaskID: taskID})
	if err != nil {
		return mapStoreErr(err, "lease", taskID)
	}
	for _, l := range rows {
		if l.State != store.LeaseActive && l.State != store.LeaseFrozen {
			continue
		}
		if err := s.db.UpdateLeaseState(ctx, l.LeaseID, store.LeaseReleased, &ts); err != nil &&
			!errors.Is(err, store.ErrNotFound) {
			return mapStoreErr(err, "lease", l.LeaseID)
		}
	}
	return nil
}

func (s *SQLiteSchedulerStore) NextWakeup(ctx context.Context) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	if s.drained.Load() {
		return time.Time{}, false, nil
	}
	recs, err := s.db.ListTasks(ctx, store.TaskFilter{States: nonTerminalTaskStates})
	if err != nil {
		if errors.Is(err, store.ErrClosed) && s.drained.Load() {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, mapStoreErr(err, "task", "next_wakeup")
	}

	var earliest time.Time
	found := false
	consider := func(ts time.Time) {
		if ts.IsZero() {
			return
		}
		if !found || ts.Before(earliest) {
			earliest = ts
			found = true
		}
	}
	for _, r := range recs {
		if r.NextWakeupAt != nil {
			consider(*r.NextWakeupAt)
		}
		if r.LeaseDeadline != nil &&
			(r.State == domain.TaskRunning || r.State == domain.TaskVerifying) {
			consider(*r.LeaseDeadline)
		}
	}
	return earliest, found, nil
}

func (s *SQLiteSchedulerStore) ListDueTasks(ctx context.Context, now time.Time) ([]DueTask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.drained.Load() {
		return nil, nil
	}
	recs, err := s.db.ListTasks(ctx, store.TaskFilter{States: nonTerminalTaskStates})
	if err != nil {
		if errors.Is(err, store.ErrClosed) && s.drained.Load() {
			return nil, nil
		}
		return nil, mapStoreErr(err, "task", "due")
	}

	ref := now.UTC()
	var due []DueTask
	for _, r := range recs {
		if r.NextWakeupAt != nil && !r.NextWakeupAt.IsZero() && !r.NextWakeupAt.After(ref) {
			reason := DueRetry
			switch r.State {
			case domain.TaskRetryWait:
				reason = DueRetry
			case domain.TaskWaitingResource:
				reason = DueResourceWait
			case domain.TaskCancelling:
				reason = DueCancelTimeout
			}
			due = append(due, DueTask{Task: r.Task, Reason: reason, DueAt: *r.NextWakeupAt})
			continue
		}
		if r.LeaseDeadline != nil && !r.LeaseDeadline.IsZero() && !r.LeaseDeadline.After(ref) &&
			(r.State == domain.TaskRunning || r.State == domain.TaskVerifying) {
			due = append(due, DueTask{
				Task:   r.Task,
				Reason: DueLeaseExpired,
				DueAt:  *r.LeaseDeadline,
			})
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].DueAt.Equal(due[j].DueAt) {
			return due[i].DueAt.Before(due[j].DueAt)
		}
		return due[i].Task.TaskID < due[j].Task.TaskID
	})
	return due, nil
}

func buildClaimLeases(claims []domain.ResourceClaim) (string, string, []store.LeaseClaim) {
	var primaryID, primaryKind string
	var extra []store.LeaseClaim
	seen := make(map[string]struct{}, len(claims))
	for _, rc := range claims {
		if !rc.Exclusive {
			continue
		}
		resID := strings.TrimSpace(rc.ResourceID)
		if resID == "" {
			resID = strings.TrimSpace(rc.Kind)
		}
		if resID == "" {
			continue
		}
		if _, dup := seen[resID]; dup {
			continue
		}
		seen[resID] = struct{}{}

		resKind := strings.TrimSpace(rc.Kind)
		if resKind == "" {
			resKind = "resource"
		}
		if primaryID == "" {
			primaryID = resID
			primaryKind = resKind
		} else {
			extra = append(extra, store.LeaseClaim{
				ResourceID:   resID,
				ResourceKind: resKind,
			})
		}
	}
	return primaryID, primaryKind, extra
}

func fromStoreOutbox(o store.OutboxEntry) OutboxEntry {
	var disp *time.Time
	if o.DispatchedAt != nil {
		t := *o.DispatchedAt
		disp = &t
	}
	return OutboxEntry{
		OutboxID:     o.OutboxID,
		TaskID:       o.TaskID,
		OperationID:  o.OperationID,
		FenceToken:   o.FenceToken,
		Target:       o.Target,
		Action:       o.Action,
		PayloadJSON:  json.RawMessage(o.PayloadJSON),
		Status:       OutboxStatus(o.Status),
		DispatchedAt: disp,
		CreatedAt:    o.CreatedAt,
		UpdatedAt:    o.UpdatedAt,
	}
}

func fromStoreLease(l store.Lease) Lease {
	var rel *time.Time
	if l.ReleasedAt != nil {
		t := *l.ReleasedAt
		rel = &t
	}
	return Lease{
		LeaseID:      l.LeaseID,
		ResourceID:   l.ResourceID,
		ResourceKind: l.ResourceKind,
		TaskID:       l.TaskID,
		Owner:        l.Owner,
		FenceToken:   l.FenceToken,
		State:        LeaseState(l.State),
		AcquiredAt:   l.AcquiredAt,
		DeadlineAt:   l.DeadlineAt,
		ReleasedAt:   rel,
	}
}

func mapStoreErr(err error, entity, id string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: %s %s", ErrNotFound, entity, id)
	case errors.Is(err, store.ErrLeaseConflict):
		return fmt.Errorf("%w: %v", ErrResourceUnavailable, err)
	case errors.Is(err, store.ErrTaskNotClaimable):
		return fmt.Errorf("%w: %v", domain.ErrInvalidTaskTransition, err)
	case errors.Is(err, store.ErrStaleFence),
		errors.Is(err, store.ErrOperationPayloadMismatch),
		errors.Is(err, domain.ErrInvalidGoal),
		errors.Is(err, domain.ErrInvalidTask),
		errors.Is(err, domain.ErrInvalidTaskTransition):
		return err
	case errors.Is(err, store.ErrClosed):
		return ErrDraining
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "unique constraint failed") ||
		strings.Contains(lower, "constraint_unique") ||
		strings.Contains(lower, "constraint_primarykey") {
		return fmt.Errorf("%w: %s %s", ErrAlreadyExists, entity, id)
	}
	if strings.Contains(lower, "foreign key constraint failed") {
		return fmt.Errorf("%w: %s %s (%v)", ErrNotFound, entity, id, err)
	}
	return err
}
