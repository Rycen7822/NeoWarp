package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

// Sentinel errors returned by SchedulerStore and Engine operations.
var (
	ErrNotFound            = errors.New("scheduler: not found")
	ErrAlreadyExists       = errors.New("scheduler: already exists")
	ErrCycleDetected       = errors.New("scheduler: dependency cycle detected")
	ErrInvalidDependency   = errors.New("scheduler: invalid task dependency")
	ErrResourceUnavailable = errors.New("scheduler: requested exclusive resource is unavailable")
	ErrDraining            = errors.New("scheduler: engine is draining and not accepting new claims")
)

// OutboxStatus matches the outbox.status CHECK constraint in 0001_init.sql.
type OutboxStatus string

const (
	OutboxPending    OutboxStatus = "pending"
	OutboxDispatched OutboxStatus = "dispatched"
	OutboxReconciled OutboxStatus = "reconciled"
	OutboxFailed     OutboxStatus = "failed"
	OutboxCancelled  OutboxStatus = "cancelled"
)

// OutboxEntry is a transactional dispatch intent persisted atomically with
// task claiming and reconciled against the runner journal on startup.
type OutboxEntry struct {
	OutboxID     int64           `json:"outbox_id"`
	TaskID       string          `json:"task_id"`
	OperationID  string          `json:"operation_id"`
	FenceToken   uint64          `json:"fence_token"`
	Target       string          `json:"target"`
	Action       string          `json:"action"`
	PayloadJSON  json.RawMessage `json:"payload_json"`
	Status       OutboxStatus    `json:"status"`
	DispatchedAt *time.Time      `json:"dispatched_at,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

// LeaseState matches the leases.state CHECK constraint in 0001_init.sql.
type LeaseState string

const (
	LeaseActive   LeaseState = "active"
	LeaseReleased LeaseState = "released"
	LeaseExpired  LeaseState = "expired"
	LeaseFrozen   LeaseState = "frozen"
)

// Lease tracks exclusive resource ownership bound to a task's fence_token.
type Lease struct {
	LeaseID      string     `json:"lease_id"`
	ResourceID   string     `json:"resource_id"`
	ResourceKind string     `json:"resource_kind"`
	TaskID       string     `json:"task_id"`
	Owner        string     `json:"owner"`
	FenceToken   uint64     `json:"fence_token"`
	State        LeaseState `json:"state"`
	AcquiredAt   time.Time  `json:"acquired_at"`
	DeadlineAt   time.Time  `json:"deadline_at"`
	ReleasedAt   *time.Time `json:"released_at,omitempty"`
}

// TaskFilter filters tasks returned by SchedulerStore.ListTasks.
type TaskFilter struct {
	GoalID string
	States []domain.TaskState
}

// TransitionRequest describes an atomic task state transition.
type TransitionRequest struct {
	TaskID        string
	ToState       domain.TaskState
	RequireFence  bool
	ExpectedFence uint64
	RunnerJobID   *string
	ResultRef     *string
	NextWakeupAt  *time.Time
	ClearWakeup   bool
	ClearLease    bool
	FreezeLeases  bool
	ReleaseLeases bool
	Now           time.Time
}

// ClaimRequest atomically claims a queued task, increments its fence_token,
// acquires exclusive resource leases, and writes a pending outbox record.
type ClaimRequest struct {
	TaskID        string
	LeaseOwner    string
	LeaseDeadline time.Time
	OperationID   string
	PayloadHash   string
	Target        string
	Action        string
	PayloadJSON   json.RawMessage
	Now           time.Time
}

// ClaimResult returns the state produced by an atomic ClaimTask transaction.
type ClaimResult struct {
	Task   domain.Task
	Outbox OutboxEntry
	Leases []Lease
}

// DueReason classifies why a task's scheduled deadline fired.
type DueReason string

const (
	DueRetry         DueReason = "retry"
	DueResourceWait  DueReason = "resource_wait"
	DueCancelTimeout DueReason = "cancel_timeout"
	DueLeaseExpired  DueReason = "lease_expired"
)

// DueTask identifies a task whose scheduled wakeup or lease deadline is due.
type DueTask struct {
	Task   domain.Task
	Reason DueReason
	DueAt  time.Time
}

// SchedulerStore is the durable persistence contract for scheduler.Engine.
// It is satisfied by MemoryStore for isolated tests and directly by the
// single-writer SQLite store in internal/store (0001_init.sql).
type SchedulerStore interface {
	CreateGoal(ctx context.Context, goal domain.Goal) error
	GetGoal(ctx context.Context, goalID string) (domain.Goal, error)
	ListGoals(ctx context.Context, workspaceID string) ([]domain.Goal, error)
	UpdateGoalState(ctx context.Context, goalID string, state domain.GoalState, now time.Time) error

	CreateTask(ctx context.Context, task domain.Task, op *domain.OperationRecord) error
	GetTask(ctx context.Context, taskID string) (domain.Task, error)
	ListTasks(ctx context.Context, filter TaskFilter) ([]domain.Task, error)
	TransitionTask(ctx context.Context, req TransitionRequest) (domain.Task, error)

	ClaimTask(ctx context.Context, req ClaimRequest) (ClaimResult, error)
	MarkOutboxDispatched(ctx context.Context, outboxID int64, fenceToken uint64, runnerJobID string, now time.Time) error
	UpdateOutboxStatus(ctx context.Context, outboxID int64, status OutboxStatus, now time.Time) error
	ListPendingOutbox(ctx context.Context) ([]OutboxEntry, error)
	CancelTaskPendingOutbox(ctx context.Context, taskID string, now time.Time) error

	ListTaskLeases(ctx context.Context, taskID string) ([]Lease, error)
	ListActiveLeases(ctx context.Context) ([]Lease, error)
	FreezeTaskLeases(ctx context.Context, taskID string, now time.Time) error
	ReleaseTaskLeases(ctx context.Context, taskID string, now time.Time) error

	NextWakeup(ctx context.Context) (time.Time, bool, error)
	ListDueTasks(ctx context.Context, now time.Time) ([]DueTask, error)
}

func considerWakeup(earliest *time.Time, found *bool, ts time.Time) {
	if ts.IsZero() {
		return
	}
	if !*found || ts.Before(*earliest) {
		*earliest = ts
		*found = true
	}
}

func classifyWakeupReason(state domain.TaskState) DueReason {
	switch state {
	case domain.TaskRetryWait:
		return DueRetry
	case domain.TaskWaitingResource:
		return DueResourceWait
	case domain.TaskCancelling:
		return DueCancelTimeout
	default:
		return DueRetry
	}
}

func sortDueTasks(due []DueTask) {
	sort.Slice(due, func(i, j int) bool {
		if !due[i].DueAt.Equal(due[j].DueAt) {
			return due[i].DueAt.Before(due[j].DueAt)
		}
		return due[i].Task.TaskID < due[j].Task.TaskID
	})
}

func utcOrNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}
