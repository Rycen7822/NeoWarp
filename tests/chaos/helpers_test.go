package chaos_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// manualClock provides a thread-safe deterministic wall + monotonic clock for
// zero-sleep scheduling, lease expiry, and clock-jump fault injection.
type manualClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newManualClock(start time.Time) *manualClock {
	return &manualClock{
		wall: start.UTC(),
		mono: time.Second,
	}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *manualClock) WallNow() time.Time {
	return c.Now()
}

func (c *manualClock) MonotonicNow() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mono += d
	c.mu.Unlock()
}

func (c *manualClock) JumpWall(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mu.Unlock()
}

func (c *manualClock) JumpMonotonic(d time.Duration) {
	c.mu.Lock()
	c.mono += d
	c.mu.Unlock()
}

// waitUntil polls cond on a short bounded ticker until it returns true or
// timeout expires. Used only for cross-goroutine IPC/server state edges.
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("timed out after %v waiting for %s", timeout, desc)
		case <-tick.C:
			if cond() {
				return
			}
		}
	}
}

// sqliteSchedulerStore bridges the production SQLite *store.Store to
// scheduler.SchedulerStore so chaos tests exercise real WAL persistence,
// transactions, partial unique lease indexes, and fence CAS.
type sqliteSchedulerStore struct {
	s *store.Store
}

var _ scheduler.SchedulerStore = (*sqliteSchedulerStore)(nil)

func newSQLiteSchedulerStore(s *store.Store) *sqliteSchedulerStore {
	return &sqliteSchedulerStore{s: s}
}

func (a *sqliteSchedulerStore) CreateGoal(ctx context.Context, goal domain.Goal) error {
	if err := a.s.CreateGoal(ctx, goal); err != nil {
		if isUniqueErr(err) {
			return fmt.Errorf("%w: goal %s", scheduler.ErrAlreadyExists, goal.GoalID)
		}
		return err
	}
	return nil
}

func (a *sqliteSchedulerStore) GetGoal(ctx context.Context, goalID string) (domain.Goal, error) {
	g, err := a.s.GetGoal(ctx, goalID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Goal{}, fmt.Errorf("%w: goal %s", scheduler.ErrNotFound, goalID)
	}
	return g, err
}

func (a *sqliteSchedulerStore) ListGoals(
	ctx context.Context, workspaceID string,
) ([]domain.Goal, error) {
	return a.s.ListGoals(ctx, store.GoalFilter{WorkspaceID: workspaceID})
}

func (a *sqliteSchedulerStore) UpdateGoalState(
	ctx context.Context, goalID string, state domain.GoalState, _ time.Time,
) error {
	err := a.s.UpdateGoalState(ctx, goalID, state)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: goal %s", scheduler.ErrNotFound, goalID)
	}
	return err
}

func (a *sqliteSchedulerStore) CreateTask(
	ctx context.Context, task domain.Task, op *domain.OperationRecord,
) error {
	if op != nil {
		if _, _, err := a.s.RecordOperation(ctx, store.RecordOperationRequest{
			OperationID:      op.OperationID,
			Kind:             op.Kind,
			PayloadHash:      op.PayloadHash,
			State:            op.State,
			ExternalEntityID: op.ExternalEntityID,
			CreatedAt:        op.CreatedAt,
		}); err != nil {
			return err
		}
		task.OperationID = op.OperationID
	}
	if err := a.s.CreateTask(ctx, store.TaskRecord{Task: task}); err != nil {
		if isUniqueErr(err) {
			return fmt.Errorf("%w: task %s", scheduler.ErrAlreadyExists, task.TaskID)
		}
		return err
	}
	return nil
}

func (a *sqliteSchedulerStore) GetTask(ctx context.Context, taskID string) (domain.Task, error) {
	rec, err := a.s.GetTask(ctx, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Task{}, fmt.Errorf("%w: task %s", scheduler.ErrNotFound, taskID)
	}
	return rec.Task, err
}

func (a *sqliteSchedulerStore) ListTasks(
	ctx context.Context, filter scheduler.TaskFilter,
) ([]domain.Task, error) {
	recs, err := a.s.ListTasks(ctx, store.TaskFilter{
		GoalID: filter.GoalID,
		States: filter.States,
	})
	if err != nil {
		return nil, err
	}
	out := make([]domain.Task, len(recs))
	for i, r := range recs {
		out[i] = r.Task
	}
	return out, nil
}

func (a *sqliteSchedulerStore) TransitionTask(
	ctx context.Context, req scheduler.TransitionRequest,
) (domain.Task, error) {
	cur, err := a.s.GetTask(ctx, req.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Task{}, fmt.Errorf("%w: task %s", scheduler.ErrNotFound, req.TaskID)
	}
	if err != nil {
		return domain.Task{}, err
	}

	toState := req.ToState
	if toState == "" {
		toState = cur.State
	}

	var updated store.TaskRecord
	if req.RequireFence || cur.FenceToken > 0 {
		fence := req.ExpectedFence
		if !req.RequireFence {
			fence = cur.FenceToken
		}
		upd := store.TaskFenceUpdate{
			TaskID:             req.TaskID,
			FenceToken:         fence,
			State:              &toState,
			RunnerJobID:        req.RunnerJobID,
			ResultRef:          req.ResultRef,
			NextWakeupAt:       req.NextWakeupAt,
			ClearNextWakeupAt:  req.ClearWakeup,
			ClearLeaseDeadline: req.ClearLease,
			Now:                req.Now,
		}
		if req.ClearLease {
			empty := ""
			upd.LeaseOwner = &empty
		}
		updated, err = a.s.UpdateTaskWithFence(ctx, upd)
	} else {
		updated, err = a.s.TransitionTask(ctx, store.TaskTransitionRequest{
			TaskID:            req.TaskID,
			FromState:         cur.State,
			ToState:           toState,
			FenceToken:        0,
			NextWakeupAt:      req.NextWakeupAt,
			ClearNextWakeupAt: req.ClearWakeup,
			ResultRef:         req.ResultRef,
			Now:               req.Now,
		})
	}
	if err != nil {
		return domain.Task{}, err
	}

	if req.FreezeLeases {
		if ferr := a.FreezeTaskLeases(ctx, req.TaskID, req.Now); ferr != nil {
			return domain.Task{}, ferr
		}
	} else if req.ReleaseLeases {
		if rerr := a.ReleaseTaskLeases(ctx, req.TaskID, req.Now); rerr != nil {
			return domain.Task{}, rerr
		}
	}
	return updated.Task, nil
}

func (a *sqliteSchedulerStore) ClaimTask(
	ctx context.Context, req scheduler.ClaimRequest,
) (scheduler.ClaimResult, error) {
	cur, err := a.s.GetTask(ctx, req.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return scheduler.ClaimResult{}, fmt.Errorf("%w: task %s", scheduler.ErrNotFound, req.TaskID)
	}
	if err != nil {
		return scheduler.ClaimResult{}, err
	}

	var extra []store.LeaseClaim
	for _, rc := range cur.ResourceClaims {
		if !rc.Exclusive {
			continue
		}
		resID := rc.ResourceID
		if resID == "" {
			resID = rc.Kind
		}
		extra = append(extra, store.LeaseClaim{
			ResourceID:   resID,
			ResourceKind: rc.Kind,
		})
	}

	payloadJSON := string(req.PayloadJSON)
	if strings.TrimSpace(payloadJSON) == "" {
		payloadJSON = "{}"
	}
	res, err := a.s.ClaimTaskTx(ctx, store.ClaimTaskRequest{
		TaskID:        req.TaskID,
		LeaseOwner:    req.LeaseOwner,
		LeaseDeadline: req.LeaseDeadline,
		ExtraLeases:   extra,
		OperationID:   req.OperationID,
		OperationKind: cur.Kind,
		OutboxTarget:  req.Target,
		OutboxAction:  req.Action,
		PayloadJSON:   payloadJSON,
		Now:           req.Now,
	})
	if err != nil {
		if errors.Is(err, store.ErrLeaseConflict) {
			return scheduler.ClaimResult{}, fmt.Errorf("%w: %v", scheduler.ErrResourceUnavailable, err)
		}
		if errors.Is(err, store.ErrTaskNotClaimable) {
			return scheduler.ClaimResult{}, fmt.Errorf("%w: %v", domain.ErrInvalidTaskTransition, err)
		}
		return scheduler.ClaimResult{}, err
	}

	leases := make([]scheduler.Lease, 0, len(res.Leases))
	for _, l := range res.Leases {
		leases = append(leases, toSchedulerLease(l))
	}
	return scheduler.ClaimResult{
		Task:   res.Task.Task,
		Outbox: toSchedulerOutbox(res.Outbox),
		Leases: leases,
	}, nil
}

func (a *sqliteSchedulerStore) MarkOutboxDispatched(
	ctx context.Context, outboxID int64, fenceToken uint64, runnerJobID string, now time.Time,
) error {
	ob, err := a.s.GetOutbox(ctx, outboxID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: outbox %d", scheduler.ErrNotFound, outboxID)
	}
	if err != nil {
		return err
	}
	if ob.FenceToken != fenceToken {
		return fmt.Errorf(
			"%w: outbox fence %d != %d", domain.ErrStaleFenceToken, fenceToken, ob.FenceToken,
		)
	}
	upd := store.TaskFenceUpdate{
		TaskID:     ob.TaskID,
		FenceToken: fenceToken,
		Now:        now,
	}
	if runnerJobID != "" {
		upd.RunnerJobID = &runnerJobID
	}
	if _, err := a.s.UpdateTaskWithFence(ctx, upd); err != nil {
		return err
	}
	ts := now.UTC()
	if err := a.s.UpdateOutboxStatus(ctx, outboxID, store.OutboxDispatched, &ts); err != nil {
		return err
	}
	if ob.OperationID != "" {
		_ = a.s.UpdateOperationState(
			ctx, ob.OperationID, domain.OperationDispatched, runnerJobID, "", "",
		)
	}
	return nil
}

func (a *sqliteSchedulerStore) UpdateOutboxStatus(
	ctx context.Context, outboxID int64, status scheduler.OutboxStatus, _ time.Time,
) error {
	err := a.s.UpdateOutboxStatus(ctx, outboxID, store.OutboxStatus(status), nil)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: outbox %d", scheduler.ErrNotFound, outboxID)
	}
	return err
}

func (a *sqliteSchedulerStore) ListPendingOutbox(
	ctx context.Context,
) ([]scheduler.OutboxEntry, error) {
	items, err := a.s.ListOutbox(ctx, store.OutboxFilter{Status: store.OutboxPending})
	if err != nil {
		return nil, err
	}
	out := make([]scheduler.OutboxEntry, len(items))
	for i, it := range items {
		out[i] = toSchedulerOutbox(it)
	}
	return out, nil
}

func (a *sqliteSchedulerStore) CancelTaskPendingOutbox(
	ctx context.Context, taskID string, _ time.Time,
) error {
	items, err := a.s.ListOutbox(ctx, store.OutboxFilter{
		Status: store.OutboxPending,
		TaskID: taskID,
	})
	if err != nil {
		return err
	}
	for _, it := range items {
		if err := a.s.UpdateOutboxStatus(ctx, it.OutboxID, store.OutboxCancelled, nil); err != nil {
			return err
		}
	}
	return nil
}

func (a *sqliteSchedulerStore) ListTaskLeases(
	ctx context.Context, taskID string,
) ([]scheduler.Lease, error) {
	items, err := a.s.ListLeases(ctx, store.LeaseFilter{TaskID: taskID})
	if err != nil {
		return nil, err
	}
	out := make([]scheduler.Lease, len(items))
	for i, l := range items {
		out[i] = toSchedulerLease(l)
	}
	return out, nil
}

func (a *sqliteSchedulerStore) ListActiveLeases(ctx context.Context) ([]scheduler.Lease, error) {
	active, err := a.s.ListLeases(ctx, store.LeaseFilter{State: store.LeaseActive})
	if err != nil {
		return nil, err
	}
	frozen, err := a.s.ListLeases(ctx, store.LeaseFilter{State: store.LeaseFrozen})
	if err != nil {
		return nil, err
	}
	out := make([]scheduler.Lease, 0, len(active)+len(frozen))
	for _, l := range active {
		out = append(out, toSchedulerLease(l))
	}
	for _, l := range frozen {
		out = append(out, toSchedulerLease(l))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeaseID < out[j].LeaseID })
	return out, nil
}

func (a *sqliteSchedulerStore) FreezeTaskLeases(
	ctx context.Context, taskID string, _ time.Time,
) error {
	items, err := a.s.ListLeases(ctx, store.LeaseFilter{TaskID: taskID})
	if err != nil {
		return err
	}
	for _, l := range items {
		if l.State == store.LeaseActive {
			if err := a.s.UpdateLeaseState(ctx, l.LeaseID, store.LeaseFrozen, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *sqliteSchedulerStore) ReleaseTaskLeases(
	ctx context.Context, taskID string, now time.Time,
) error {
	items, err := a.s.ListLeases(ctx, store.LeaseFilter{TaskID: taskID})
	if err != nil {
		return err
	}
	for _, l := range items {
		if l.State == store.LeaseActive || l.State == store.LeaseFrozen {
			if err := a.s.ReleaseLease(ctx, l.LeaseID, l.FenceToken, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *sqliteSchedulerStore) NextWakeup(ctx context.Context) (time.Time, bool, error) {
	recs, err := a.s.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		return time.Time{}, false, err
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
		if domain.IsTerminal(r.State) {
			continue
		}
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

func (a *sqliteSchedulerStore) ListDueTasks(
	ctx context.Context, now time.Time,
) ([]scheduler.DueTask, error) {
	recs, err := a.s.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		return nil, err
	}
	ref := now.UTC()
	var due []scheduler.DueTask
	for _, r := range recs {
		if domain.IsTerminal(r.State) {
			continue
		}
		if r.NextWakeupAt != nil && !r.NextWakeupAt.After(ref) {
			reason := scheduler.DueRetry
			switch r.State {
			case domain.TaskRetryWait:
				reason = scheduler.DueRetry
			case domain.TaskWaitingResource:
				reason = scheduler.DueResourceWait
			case domain.TaskCancelling:
				reason = scheduler.DueCancelTimeout
			}
			due = append(due, scheduler.DueTask{
				Task:   r.Task,
				Reason: reason,
				DueAt:  *r.NextWakeupAt,
			})
			continue
		}
		if r.LeaseDeadline != nil && !r.LeaseDeadline.After(ref) &&
			(r.State == domain.TaskRunning || r.State == domain.TaskVerifying) {
			due = append(due, scheduler.DueTask{
				Task:   r.Task,
				Reason: scheduler.DueLeaseExpired,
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

func toSchedulerLease(l store.Lease) scheduler.Lease {
	return scheduler.Lease{
		LeaseID:      l.LeaseID,
		ResourceID:   l.ResourceID,
		ResourceKind: l.ResourceKind,
		TaskID:       l.TaskID,
		Owner:        l.Owner,
		FenceToken:   l.FenceToken,
		State:        scheduler.LeaseState(l.State),
		AcquiredAt:   l.AcquiredAt,
		DeadlineAt:   l.DeadlineAt,
		ReleasedAt:   l.ReleasedAt,
	}
}

func toSchedulerOutbox(o store.OutboxEntry) scheduler.OutboxEntry {
	return scheduler.OutboxEntry{
		OutboxID:     o.OutboxID,
		TaskID:       o.TaskID,
		OperationID:  o.OperationID,
		FenceToken:   o.FenceToken,
		Target:       o.Target,
		Action:       o.Action,
		PayloadJSON:  json.RawMessage(o.PayloadJSON),
		Status:       scheduler.OutboxStatus(o.Status),
		DispatchedAt: o.DispatchedAt,
		CreatedAt:    o.CreatedAt,
		UpdatedAt:    o.UpdatedAt,
	}
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "unique constraint") ||
		strings.Contains(lower, "primary key")
}

// newDaemonIPCServer wires the exact neowarpd JSON-RPC control-plane methods
// onto ipc.Server backed by eng.
func newDaemonIPCServer(eng *scheduler.Engine, dataDir string) *ipc.Server {
	srv := ipc.NewServer(ipc.ServerConfig{
		ServerName:         "neowarpd",
		MaxMessageBytes:    rpcv1.MaxControlMessageBytes,
		MaxConcurrentCalls: rpcv1.DefaultConcurrentRequests,
		DefaultCallTimeout: 10 * time.Second,
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnClientChange: func(n int) {
			eng.SetAttachedClients(n)
		},
	})
	srv.Register(rpcv1.MethodDaemonStatus, func(ctx context.Context, _ json.RawMessage) (any, error) {
		st, err := eng.Status(ctx)
		if err != nil {
			return nil, err
		}
		return rpcv1.DaemonStatusResult{
			PID:           os.Getpid(),
			SchemaVersion: migrations.LatestVersion,
			Draining:      st.Draining,
			ActiveTasks:   st.ActiveTasks,
			ActiveLeases:  st.ActiveLeases,
			DataDir:       dataDir,
		}, nil
	})
	srv.Register(rpcv1.MethodGoalCreate, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var g domain.Goal
		if err := json.Unmarshal(raw, &g); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		return eng.CreateGoal(ctx, g)
	})
	srv.Register(rpcv1.MethodTaskCreate, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var task domain.Task
		if err := json.Unmarshal(raw, &task); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		return eng.CreateTask(ctx, task, nil)
	})
	srv.Register(rpcv1.MethodTaskGet, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "task_id required"}
		}
		return eng.GetTask(ctx, params.TaskID)
	})
	srv.Register(rpcv1.MethodTaskCancel, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "task_id required"}
		}
		return eng.CancelTask(ctx, params.TaskID)
	})
	return srv
}

// initTempGitRepo initializes a real local git repository with an initial commit
// on branch "main" inside a temporary directory.
func initTempGitRepo(t *testing.T) string {
	t.Helper()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGitCmd(t, repoDir, "init", "-b", "main")
	runGitCmd(t, repoDir, "config", "user.name", "NeoWarp Chaos")
	runGitCmd(t, repoDir, "config", "user.email", "chaos@neowarp.local")
	runGitCmd(t, repoDir, "config", "commit.gpgsign", "false")

	readme := filepath.Join(repoDir, "README.md")
	if err := os.WriteFile(readme, []byte("# NeoWarp Chaos Repo\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitCmd(t, repoDir, "add", "README.md")
	runGitCmd(t, repoDir, "commit", "-m", "initial commit")
	return repoDir
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return strings.TrimSpace(string(out))
}
