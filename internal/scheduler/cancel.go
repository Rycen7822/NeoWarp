package scheduler

import (
	"context"
	"fmt"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

// CancelSignaler delivers stop and force-kill signals to active runner jobs.
type CancelSignaler interface {
	Stop(ctx context.Context, task domain.Task) error
	Kill(ctx context.Context, task domain.Task) error
}

type cancelStage uint8

const (
	cancelStageNone cancelStage = iota
	cancelStageGrace
	cancelStageKill
)

// CancelTask applies full-state cancellation according to ADE §7.1:
//   - queued / waiting_resource / retry_wait: atomic transition -> cancelled.
//   - blocked: blocked -> queued -> cancelled.
//   - running / verifying / waiting_input / outcome_unknown: transition ->
//     cancelling, signal graceful stop, and arm escalation deadline.
//   - cancelling / cancelled: idempotent no-op returning current task.
//   - succeeded / failed / skipped: returns domain.ErrInvalidTaskTransition.
func (e *Engine) CancelTask(ctx context.Context, taskID string) (domain.Task, error) {
	t, err := e.store.GetTask(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	now := e.now()

	switch t.State {
	case domain.TaskCancelled, domain.TaskCancelling:
		return t, nil
	case domain.TaskSucceeded, domain.TaskFailed, domain.TaskSkipped:
		return domain.Task{}, fmt.Errorf(
			"%w: cannot cancel terminal task %s in state %s",
			domain.ErrInvalidTaskTransition, t.TaskID, t.State,
		)
	case domain.TaskBlocked:
		if _, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:      t.TaskID,
			ToState:     domain.TaskQueued,
			ClearWakeup: true,
			Now:         now,
		}); err != nil {
			return domain.Task{}, err
		}
		updated, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:        t.TaskID,
			ToState:       domain.TaskCancelled,
			ClearWakeup:   true,
			ClearLease:    true,
			ReleaseLeases: true,
			Now:           now,
		})
		if err != nil {
			return domain.Task{}, err
		}
		_ = e.store.CancelTaskPendingOutbox(ctx, t.TaskID, now)
		_, _ = ResolveGoalDAG(ctx, e.store, updated.GoalID, now)
		e.notifyWakeup()
		return updated, nil
	case domain.TaskQueued, domain.TaskWaitingResource, domain.TaskRetryWait:
		updated, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:        t.TaskID,
			ToState:       domain.TaskCancelled,
			ClearWakeup:   true,
			ClearLease:    true,
			ReleaseLeases: true,
			Now:           now,
		})
		if err != nil {
			return domain.Task{}, err
		}
		_ = e.store.CancelTaskPendingOutbox(ctx, t.TaskID, now)
		_, _ = ResolveGoalDAG(ctx, e.store, updated.GoalID, now)
		e.notifyWakeup()
		return updated, nil
	case domain.TaskRunning, domain.TaskVerifying, domain.TaskWaitingInput, domain.TaskOutcomeUnknown:
		graceDeadline := now.Add(e.cfg.CancelGraceTimeout)
		updated, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:       t.TaskID,
			ToState:      domain.TaskCancelling,
			NextWakeupAt: &graceDeadline,
			Now:          now,
		})
		if err != nil {
			return domain.Task{}, err
		}
		e.setCancelStage(t.TaskID, cancelStageGrace)
		if e.canceller != nil {
			_ = e.canceller.Stop(ctx, updated)
		}
		e.notifyWakeup()
		return updated, nil
	default:
		return domain.Task{}, fmt.Errorf("%w: unexpected state %s", domain.ErrInvalidTaskTransition, t.State)
	}
}

// ConfirmTaskCancelled records runner confirmation that a cancelling process
// exited, guarded by strict fence_token CAS, releasing leases and propagating
// downstream skipped state.
func (e *Engine) ConfirmTaskCancelled(ctx context.Context, taskID string, fenceToken uint64) (domain.Task, error) {
	now := e.now()
	updated, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        taskID,
		ToState:       domain.TaskCancelled,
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
	e.clearCancelStage(taskID)
	_ = e.store.CancelTaskPendingOutbox(ctx, taskID, now)
	_, _ = ResolveGoalDAG(ctx, e.store, updated.GoalID, now)
	e.notifyWakeup()
	e.notifyDrainWaiters()
	return updated, nil
}

func (e *Engine) handleCancelTimeout(ctx context.Context, task domain.Task, now time.Time) error {
	stage := e.getCancelStage(task.TaskID)
	if stage != cancelStageKill {
		// Escalate from graceful stop to forceful kill and arm final deadline.
		e.setCancelStage(task.TaskID, cancelStageKill)
		killDeadline := now.Add(e.cfg.CancelKillTimeout)
		if _, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:       task.TaskID,
			ToState:      domain.TaskCancelling,
			NextWakeupAt: &killDeadline,
			Now:          now,
		}); err != nil {
			return err
		}
		if e.canceller != nil {
			_ = e.canceller.Kill(ctx, task)
		}
		return nil
	}

	// Kill timeout expired without confirmed exit -> outcome_unknown + frozen leases!
	e.clearCancelStage(task.TaskID)
	_, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:       task.TaskID,
		ToState:      domain.TaskOutcomeUnknown,
		ClearWakeup:  true,
		FreezeLeases: true,
		Now:          now,
	})
	if err == nil {
		e.notifyDrainWaiters()
	}
	return err
}

func (e *Engine) setCancelStage(taskID string, stage cancelStage) {
	e.cancelMu.Lock()
	e.cancelStages[taskID] = stage
	e.cancelMu.Unlock()
}

func (e *Engine) getCancelStage(taskID string) cancelStage {
	e.cancelMu.Lock()
	defer e.cancelMu.Unlock()
	return e.cancelStages[taskID]
}

func (e *Engine) clearCancelStage(taskID string) {
	e.cancelMu.Lock()
	delete(e.cancelStages, taskID)
	e.cancelMu.Unlock()
}
