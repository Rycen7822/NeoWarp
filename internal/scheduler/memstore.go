package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

// MemoryStore is a thread-safe in-memory SchedulerStore enforcing the same
// state-machine, fencing, outbox, operation-idempotency, and lease uniqueness
// invariants as the 0001_init.sql SQLite schema.
type MemoryStore struct {
	mu           sync.Mutex
	goals        map[string]domain.Goal
	tasks        map[string]domain.Task
	taskWakeups  map[string]time.Time
	operations   map[string]domain.OperationRecord
	outbox       map[int64]OutboxEntry
	nextOutboxID int64
	leases       map[string]Lease
	nextLeaseSeq int64
}

var _ SchedulerStore = (*MemoryStore)(nil)

// NewMemoryStore constructs an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		goals:       make(map[string]domain.Goal),
		tasks:       make(map[string]domain.Task),
		taskWakeups: make(map[string]time.Time),
		operations:  make(map[string]domain.OperationRecord),
		outbox:      make(map[int64]OutboxEntry),
		leases:      make(map[string]Lease),
	}
}

func (m *MemoryStore) CreateGoal(ctx context.Context, goal domain.Goal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := goal.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.goals[goal.GoalID]; exists {
		return fmt.Errorf("%w: goal %s", ErrAlreadyExists, goal.GoalID)
	}
	m.goals[goal.GoalID] = cloneGoal(goal)
	return nil
}

func (m *MemoryStore) GetGoal(ctx context.Context, goalID string) (domain.Goal, error) {
	if err := ctx.Err(); err != nil {
		return domain.Goal{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.goals[goalID]
	if !ok {
		return domain.Goal{}, fmt.Errorf("%w: goal %s", ErrNotFound, goalID)
	}
	return cloneGoal(g), nil
}

func (m *MemoryStore) ListGoals(ctx context.Context, workspaceID string) ([]domain.Goal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Goal, 0, len(m.goals))
	for _, g := range m.goals {
		if workspaceID != "" && g.WorkspaceID != workspaceID {
			continue
		}
		out = append(out, cloneGoal(g))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GoalID < out[j].GoalID })
	return out, nil
}

func (m *MemoryStore) UpdateGoalState(ctx context.Context, goalID string, state domain.GoalState, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !state.Valid() {
		return fmt.Errorf("%w: invalid state %q", domain.ErrInvalidGoal, state)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.goals[goalID]
	if !ok {
		return fmt.Errorf("%w: goal %s", ErrNotFound, goalID)
	}
	g.State = state
	g.UpdatedAt = now.UTC()
	m.goals[goalID] = g
	return nil
}

func (m *MemoryStore) CreateTask(ctx context.Context, task domain.Task, op *domain.OperationRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := task.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.goals[task.GoalID]; !ok {
		return fmt.Errorf("%w: goal %s", ErrNotFound, task.GoalID)
	}
	if _, exists := m.tasks[task.TaskID]; exists {
		return fmt.Errorf("%w: task %s", ErrAlreadyExists, task.TaskID)
	}
	if op != nil {
		if err := m.upsertOperationLocked(*op); err != nil {
			return err
		}
		task.OperationID = op.OperationID
	}
	m.tasks[task.TaskID] = cloneTask(task)
	return nil
}

func (m *MemoryStore) GetTask(ctx context.Context, taskID string) (domain.Task, error) {
	if err := ctx.Err(); err != nil {
		return domain.Task{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[taskID]
	if !ok {
		return domain.Task{}, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	return cloneTask(t), nil
}

func (m *MemoryStore) ListTasks(ctx context.Context, filter TaskFilter) ([]domain.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		if filter.GoalID != "" && t.GoalID != filter.GoalID {
			continue
		}
		if len(filter.States) > 0 && !slices.Contains(filter.States, t.State) {
			continue
		}
		out = append(out, cloneTask(t))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].TaskID < out[j].TaskID
	})
	return out, nil
}

func (m *MemoryStore) TransitionTask(ctx context.Context, req TransitionRequest) (domain.Task, error) {
	if err := ctx.Err(); err != nil {
		return domain.Task{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[req.TaskID]
	if !ok {
		return domain.Task{}, fmt.Errorf("%w: task %s", ErrNotFound, req.TaskID)
	}
	if req.RequireFence {
		if err := t.CheckFence(req.ExpectedFence); err != nil {
			return domain.Task{}, err
		}
	}
	if req.ToState != "" && req.ToState != t.State {
		if err := t.TransitionTo(req.ToState); err != nil {
			return domain.Task{}, err
		}
	}
	if req.RunnerJobID != nil {
		t.RunnerJobID = *req.RunnerJobID
	}
	if req.ResultRef != nil {
		t.ResultRef = *req.ResultRef
	}
	if req.ClearLease {
		t.LeaseOwner = ""
		t.LeaseDeadline = nil
	}
	if req.ClearWakeup {
		delete(m.taskWakeups, t.TaskID)
	}
	if req.NextWakeupAt != nil {
		m.taskWakeups[t.TaskID] = req.NextWakeupAt.UTC()
	}
	now := req.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	t.UpdatedAt = now
	m.tasks[t.TaskID] = cloneTask(t)

	if req.FreezeLeases {
		m.setTaskLeasesStateLocked(t.TaskID, LeaseFrozen, now)
	} else if req.ReleaseLeases {
		m.setTaskLeasesStateLocked(t.TaskID, LeaseReleased, now)
	}
	return cloneTask(t), nil
}

func (m *MemoryStore) ClaimTask(ctx context.Context, req ClaimRequest) (ClaimResult, error) {
	if err := ctx.Err(); err != nil {
		return ClaimResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.tasks[req.TaskID]
	if !ok {
		return ClaimResult{}, fmt.Errorf("%w: task %s", ErrNotFound, req.TaskID)
	}
	if t.State != domain.TaskQueued {
		return ClaimResult{}, fmt.Errorf("%w: cannot claim task in state %s", domain.ErrInvalidTaskTransition, t.State)
	}

	now := req.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// Verify all exclusive resource claims before mutating any state.
	for _, rc := range t.ResourceClaims {
		if !rc.Exclusive {
			continue
		}
		resID := rc.ResourceID
		if resID == "" {
			resID = rc.Kind
		}
		if m.isResourceHeldLocked(resID) {
			return ClaimResult{}, fmt.Errorf("%w: resource %s", ErrResourceUnavailable, resID)
		}
	}

	opID := req.OperationID
	if opID == "" {
		opID = fmt.Sprintf("%s:attempt:%d", t.TaskID, t.Attempt+1)
	}
	payloadHash := req.PayloadHash
	if payloadHash == "" {
		h, err := domain.CanonicalJSONHash(defaultPayload(req.PayloadJSON))
		if err != nil {
			return ClaimResult{}, err
		}
		payloadHash = h
	}
	op := domain.OperationRecord{
		OperationID: opID,
		Kind:        t.Kind,
		PayloadHash: payloadHash,
		State:       domain.OperationPending,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := m.upsertOperationLocked(op); err != nil {
		return ClaimResult{}, err
	}

	if err := t.TransitionTo(domain.TaskRunning); err != nil {
		return ClaimResult{}, err
	}
	t.Attempt++
	t.FenceToken++
	t.LeaseOwner = req.LeaseOwner
	dl := req.LeaseDeadline.UTC()
	t.LeaseDeadline = &dl
	t.OperationID = opID
	t.UpdatedAt = now
	delete(m.taskWakeups, t.TaskID)
	m.tasks[t.TaskID] = cloneTask(t)

	acquired := make([]Lease, 0, len(t.ResourceClaims))
	for _, rc := range t.ResourceClaims {
		if !rc.Exclusive {
			continue
		}
		resID := rc.ResourceID
		if resID == "" {
			resID = rc.Kind
		}
		m.nextLeaseSeq++
		lease := Lease{
			LeaseID:      fmt.Sprintf("lease-%d", m.nextLeaseSeq),
			ResourceID:   resID,
			ResourceKind: rc.Kind,
			TaskID:       t.TaskID,
			Owner:        req.LeaseOwner,
			FenceToken:   t.FenceToken,
			State:        LeaseActive,
			AcquiredAt:   now,
			DeadlineAt:   dl,
		}
		m.leases[lease.LeaseID] = lease
		acquired = append(acquired, lease)
	}

	m.nextOutboxID++
	target := req.Target
	if target == "" {
		target = "runner"
	}
	action := req.Action
	if action == "" {
		action = "dispatch"
	}
	entry := OutboxEntry{
		OutboxID:    m.nextOutboxID,
		TaskID:      t.TaskID,
		OperationID: opID,
		FenceToken:  t.FenceToken,
		Target:      target,
		Action:      action,
		PayloadJSON: append(json.RawMessage(nil), defaultPayload(req.PayloadJSON)...),
		Status:      OutboxPending,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	m.outbox[entry.OutboxID] = cloneOutbox(entry)

	return ClaimResult{
		Task:   cloneTask(t),
		Outbox: cloneOutbox(entry),
		Leases: acquired,
	}, nil
}

func (m *MemoryStore) MarkOutboxDispatched(
	ctx context.Context, outboxID int64, fenceToken uint64, runnerJobID string, now time.Time,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, ok := m.outbox[outboxID]
	if !ok {
		return fmt.Errorf("%w: outbox %d", ErrNotFound, outboxID)
	}
	t, ok := m.tasks[entry.TaskID]
	if !ok {
		return fmt.Errorf("%w: task %s", ErrNotFound, entry.TaskID)
	}
	if err := t.CheckFence(fenceToken); err != nil {
		return err
	}
	if entry.FenceToken != fenceToken {
		return fmt.Errorf("%w: outbox fence %d != %d", domain.ErrStaleFenceToken, fenceToken, entry.FenceToken)
	}
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	entry.Status = OutboxDispatched
	entry.DispatchedAt = &ts
	entry.UpdatedAt = ts
	m.outbox[outboxID] = entry

	if runnerJobID != "" {
		t.RunnerJobID = runnerJobID
	}
	t.UpdatedAt = ts
	m.tasks[t.TaskID] = cloneTask(t)

	if op, exists := m.operations[entry.OperationID]; exists {
		op.State = domain.OperationDispatched
		op.ExternalEntityID = runnerJobID
		op.UpdatedAt = ts
		m.operations[entry.OperationID] = op
	}
	return nil
}

func (m *MemoryStore) UpdateOutboxStatus(ctx context.Context, outboxID int64, status OutboxStatus, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.outbox[outboxID]
	if !ok {
		return fmt.Errorf("%w: outbox %d", ErrNotFound, outboxID)
	}
	entry.Status = status
	entry.UpdatedAt = now.UTC()
	m.outbox[outboxID] = entry
	return nil
}

func (m *MemoryStore) ListPendingOutbox(ctx context.Context) ([]OutboxEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]OutboxEntry, 0)
	for _, entry := range m.outbox {
		if entry.Status == OutboxPending {
			out = append(out, cloneOutbox(entry))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OutboxID < out[j].OutboxID })
	return out, nil
}

func (m *MemoryStore) CancelTaskPendingOutbox(ctx context.Context, taskID string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ts := now.UTC()
	for id, entry := range m.outbox {
		if entry.TaskID == taskID && entry.Status == OutboxPending {
			entry.Status = OutboxCancelled
			entry.UpdatedAt = ts
			m.outbox[id] = entry
		}
	}
	return nil
}

func (m *MemoryStore) ListTaskLeases(ctx context.Context, taskID string) ([]Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Lease, 0)
	for _, l := range m.leases {
		if l.TaskID == taskID {
			out = append(out, cloneLease(l))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeaseID < out[j].LeaseID })
	return out, nil
}

func (m *MemoryStore) ListActiveLeases(ctx context.Context) ([]Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Lease, 0)
	for _, l := range m.leases {
		if l.State == LeaseActive || l.State == LeaseFrozen {
			out = append(out, cloneLease(l))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeaseID < out[j].LeaseID })
	return out, nil
}

func (m *MemoryStore) FreezeTaskLeases(ctx context.Context, taskID string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setTaskLeasesStateLocked(taskID, LeaseFrozen, now.UTC())
	return nil
}

func (m *MemoryStore) ReleaseTaskLeases(ctx context.Context, taskID string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setTaskLeasesStateLocked(taskID, LeaseReleased, now.UTC())
	return nil
}

func (m *MemoryStore) NextWakeup(ctx context.Context) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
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
	for taskID, t := range m.tasks {
		if domain.IsTerminal(t.State) {
			continue
		}
		if wt, ok := m.taskWakeups[taskID]; ok {
			consider(wt)
		}
		if t.LeaseDeadline != nil && (t.State == domain.TaskRunning || t.State == domain.TaskVerifying) {
			consider(*t.LeaseDeadline)
		}
	}
	return earliest, found, nil
}

func (m *MemoryStore) ListDueTasks(ctx context.Context, now time.Time) ([]DueTask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ref := now.UTC()
	var due []DueTask
	for taskID, t := range m.tasks {
		if domain.IsTerminal(t.State) {
			continue
		}
		if wt, ok := m.taskWakeups[taskID]; ok && !wt.After(ref) {
			reason := DueRetry
			switch t.State {
			case domain.TaskRetryWait:
				reason = DueRetry
			case domain.TaskWaitingResource:
				reason = DueResourceWait
			case domain.TaskCancelling:
				reason = DueCancelTimeout
			}
			due = append(due, DueTask{Task: cloneTask(t), Reason: reason, DueAt: wt})
			continue
		}
		if t.LeaseDeadline != nil && !t.LeaseDeadline.After(ref) &&
			(t.State == domain.TaskRunning || t.State == domain.TaskVerifying) {
			due = append(due, DueTask{Task: cloneTask(t), Reason: DueLeaseExpired, DueAt: *t.LeaseDeadline})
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

func (m *MemoryStore) isResourceHeldLocked(resourceID string) bool {
	for _, l := range m.leases {
		if l.ResourceID == resourceID && (l.State == LeaseActive || l.State == LeaseFrozen) {
			return true
		}
	}
	return false
}

func (m *MemoryStore) setTaskLeasesStateLocked(taskID string, state LeaseState, now time.Time) {
	for id, l := range m.leases {
		if l.TaskID != taskID {
			continue
		}
		if state == LeaseFrozen && l.State == LeaseActive {
			l.State = LeaseFrozen
			m.leases[id] = l
		} else if state == LeaseReleased && (l.State == LeaseActive || l.State == LeaseFrozen) {
			l.State = LeaseReleased
			ts := now
			l.ReleasedAt = &ts
			m.leases[id] = l
		}
	}
}

func (m *MemoryStore) upsertOperationLocked(op domain.OperationRecord) error {
	if err := op.Validate(); err != nil {
		return err
	}
	if existing, ok := m.operations[op.OperationID]; ok {
		return existing.VerifyIdempotent(op.OperationID, op.PayloadHash)
	}
	m.operations[op.OperationID] = op
	return nil
}

func defaultPayload(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

func cloneGoal(g domain.Goal) domain.Goal {
	g.AcceptanceCriteria = append([]string(nil), g.AcceptanceCriteria...)
	return g
}

func cloneTask(t domain.Task) domain.Task {
	t.DependsOn = append([]string(nil), t.DependsOn...)
	t.ResourceClaims = append([]domain.ResourceClaim(nil), t.ResourceClaims...)
	if t.LeaseDeadline != nil {
		dl := *t.LeaseDeadline
		t.LeaseDeadline = &dl
	}
	return t
}

func cloneOutbox(e OutboxEntry) OutboxEntry {
	e.PayloadJSON = append(json.RawMessage(nil), e.PayloadJSON...)
	if e.DispatchedAt != nil {
		ts := *e.DispatchedAt
		e.DispatchedAt = &ts
	}
	return e
}

func cloneLease(l Lease) Lease {
	if l.ReleasedAt != nil {
		ts := *l.ReleasedAt
		l.ReleasedAt = &ts
	}
	return l
}
