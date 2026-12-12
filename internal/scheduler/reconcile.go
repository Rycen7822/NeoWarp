package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
)

// JournalLookup queries runner-local job journal records by job_id or
// operation_id during startup outbox reconciliation. *journal.FileJournal
// satisfies this interface directly.
type JournalLookup interface {
	Get(ctx context.Context, jobID string) (runner.JournalRecord, error)
	GetByOperationID(ctx context.Context, opID string) (runner.JournalRecord, error)
}

// OutboxReconcileReport summarizes startup reconciliation of un-dispatched
// outbox records against the runner journal (ADE §7.1).
type OutboxReconcileReport struct {
	Scanned         int      `json:"scanned"`
	AttachedRunning []string `json:"attached_running,omitempty"`
	Completed       []string `json:"completed,omitempty"`
	MarkedUnknown   []string `json:"marked_unknown,omitempty"`
	NeedsDispatch   []int64  `json:"needs_dispatch,omitempty"`
	CancelledStale  []int64  `json:"cancelled_stale,omitempty"`
}

// ReconcileOutbox scans every pending (un-dispatched) outbox entry against the
// runner journal before any retry or new dispatch occurs. It checks
// (job_id, operation_id, fence_token, pid, process_start_time) so an already
// launched job is never duplicated after a neowarpd crash.
func (e *Engine) ReconcileOutbox(ctx context.Context) (OutboxReconcileReport, error) {
	var rep OutboxReconcileReport
	entries, err := e.store.ListPendingOutbox(ctx)
	if err != nil {
		return rep, fmt.Errorf("reconcile: list pending outbox: %w", err)
	}
	now := e.now()
	inspector := e.inspector
	if inspector == nil {
		inspector = journal.OSProcessInspector()
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		rep.Scanned++
		outcome, taskID, err := e.reconcileOutboxEntry(ctx, entry, now, inspector)
		if err != nil {
			return rep, err
		}
		switch outcome {
		case outboxOutcomeCancelledStale:
			rep.CancelledStale = append(rep.CancelledStale, entry.OutboxID)
		case outboxOutcomeNeedsDispatch:
			rep.NeedsDispatch = append(rep.NeedsDispatch, entry.OutboxID)
		case outboxOutcomeAttachedRunning:
			rep.AttachedRunning = append(rep.AttachedRunning, taskID)
		case outboxOutcomeMarkedUnknown:
			rep.MarkedUnknown = append(rep.MarkedUnknown, taskID)
		case outboxOutcomeCompleted:
			rep.Completed = append(rep.Completed, taskID)
		}
	}

	e.notifyWakeup()
	return rep, nil
}

type outboxReconcileOutcome uint8

const (
	outboxOutcomeNeedsDispatch outboxReconcileOutcome = iota
	outboxOutcomeCancelledStale
	outboxOutcomeAttachedRunning
	outboxOutcomeMarkedUnknown
	outboxOutcomeCompleted
)

func (e *Engine) reconcileOutboxEntry(
	ctx context.Context,
	entry OutboxEntry,
	now time.Time,
	inspector journal.ProcessInspector,
) (outboxReconcileOutcome, string, error) {
	if inspector == nil {
		inspector = journal.OSProcessInspector()
	}

	task, err := e.store.GetTask(ctx, entry.TaskID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			_ = e.store.UpdateOutboxStatus(ctx, entry.OutboxID, OutboxCancelled, now)
			e.clearOutboxBackoff(entry.OutboxID)
			return outboxOutcomeCancelledStale, "", nil
		}
		return outboxOutcomeNeedsDispatch, "", err
	}

	// Stale outbox entry for a superseded fence or already-terminal task.
	if domain.IsTerminal(task.State) || task.FenceToken != entry.FenceToken {
		if err := e.store.UpdateOutboxStatus(ctx, entry.OutboxID, OutboxCancelled, now); err != nil {
			return outboxOutcomeNeedsDispatch, "", err
		}
		e.clearOutboxBackoff(entry.OutboxID)
		return outboxOutcomeCancelledStale, task.TaskID, nil
	}

	if e.journal == nil {
		return outboxOutcomeNeedsDispatch, task.TaskID, nil
	}

	rec, found, err := lookupJournalForOutbox(ctx, e.journal, task, entry)
	if err != nil {
		return outboxOutcomeNeedsDispatch, "", fmt.Errorf("reconcile: lookup journal for op %s: %w", entry.OperationID, err)
	}
	if !found || rec.FenceToken < entry.FenceToken {
		// Runner has no record for this fence/operation: safe to dispatch.
		return outboxOutcomeNeedsDispatch, task.TaskID, nil
	}

	// Record exists in runner journal for this attempt; never re-dispatch.
	if err := e.store.UpdateOutboxStatus(ctx, entry.OutboxID, OutboxReconciled, now); err != nil {
		return outboxOutcomeNeedsDispatch, "", err
	}
	e.clearOutboxBackoff(entry.OutboxID)

	jobID := rec.JobID
	switch rec.State {
	case runner.JobStarting, runner.JobRunning:
		alive := false
		wantID := rec.Identity()
		if wantID.PID > 0 && wantID.StartTime != 0 {
			liveID, isAlive, ierr := inspector.Lookup(ctx, wantID.PID)
			if ierr != nil {
				return outboxOutcomeNeedsDispatch, "", fmt.Errorf("reconcile: inspect pid %d: %w", wantID.PID, ierr)
			}
			alive = isAlive && wantID.Same(liveID)
		}
		if alive {
			if _, err := e.store.TransitionTask(ctx, TransitionRequest{
				TaskID:        task.TaskID,
				RequireFence:  true,
				ExpectedFence: entry.FenceToken,
				RunnerJobID:   &jobID,
				Now:           now,
			}); err != nil {
				return outboxOutcomeNeedsDispatch, "", err
			}
			return outboxOutcomeAttachedRunning, task.TaskID, nil
		}
		// Process vanished or PID was reused -> outcome_unknown + frozen leases.
		if _, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:        task.TaskID,
			ToState:       domain.TaskOutcomeUnknown,
			RequireFence:  true,
			ExpectedFence: entry.FenceToken,
			RunnerJobID:   &jobID,
			ClearWakeup:   true,
			ClearLease:    true,
			FreezeLeases:  true,
			Now:           now,
		}); err != nil {
			return outboxOutcomeNeedsDispatch, "", err
		}
		e.clearCancelStage(task.TaskID)
		e.notifyDrainWaiters()
		return outboxOutcomeMarkedUnknown, task.TaskID, nil

	case runner.JobExited:
		if task.State == domain.TaskCancelling {
			return e.finalizeCancelledFromJournal(ctx, task, entry.FenceToken, jobID, now)
		}
		if rec.ExitCode != nil && *rec.ExitCode == 0 {
			if _, err := e.store.TransitionTask(ctx, TransitionRequest{
				TaskID:        task.TaskID,
				ToState:       domain.TaskVerifying,
				RequireFence:  true,
				ExpectedFence: entry.FenceToken,
				RunnerJobID:   &jobID,
				Now:           now,
			}); err != nil {
				return outboxOutcomeNeedsDispatch, "", err
			}
		} else {
			if _, err := e.store.TransitionTask(ctx, TransitionRequest{
				TaskID:        task.TaskID,
				ToState:       domain.TaskFailed,
				RequireFence:  true,
				ExpectedFence: entry.FenceToken,
				RunnerJobID:   &jobID,
				ClearWakeup:   true,
				ClearLease:    true,
				ReleaseLeases: true,
				Now:           now,
			}); err != nil {
				return outboxOutcomeNeedsDispatch, "", err
			}
			_, _ = ResolveGoalDAG(ctx, e.store, task.GoalID, now)
			e.notifyDrainWaiters()
		}
		return outboxOutcomeCompleted, task.TaskID, nil

	case runner.JobFailed:
		if task.State == domain.TaskCancelling {
			return e.finalizeCancelledFromJournal(ctx, task, entry.FenceToken, jobID, now)
		}
		if _, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:        task.TaskID,
			ToState:       domain.TaskFailed,
			RequireFence:  true,
			ExpectedFence: entry.FenceToken,
			RunnerJobID:   &jobID,
			ClearWakeup:   true,
			ClearLease:    true,
			ReleaseLeases: true,
			Now:           now,
		}); err != nil {
			return outboxOutcomeNeedsDispatch, "", err
		}
		_, _ = ResolveGoalDAG(ctx, e.store, task.GoalID, now)
		e.notifyDrainWaiters()
		return outboxOutcomeCompleted, task.TaskID, nil

	case runner.JobCancelled:
		if task.State != domain.TaskCancelling {
			if _, err := e.store.TransitionTask(ctx, TransitionRequest{
				TaskID:        task.TaskID,
				ToState:       domain.TaskCancelling,
				RequireFence:  true,
				ExpectedFence: entry.FenceToken,
				RunnerJobID:   &jobID,
				Now:           now,
			}); err != nil {
				return outboxOutcomeNeedsDispatch, "", err
			}
		}
		return e.finalizeCancelledFromJournal(ctx, task, entry.FenceToken, jobID, now)

	case runner.JobLost:
		if _, err := e.store.TransitionTask(ctx, TransitionRequest{
			TaskID:        task.TaskID,
			ToState:       domain.TaskOutcomeUnknown,
			RequireFence:  true,
			ExpectedFence: entry.FenceToken,
			RunnerJobID:   &jobID,
			ClearWakeup:   true,
			ClearLease:    true,
			FreezeLeases:  true,
			Now:           now,
		}); err != nil {
			return outboxOutcomeNeedsDispatch, "", err
		}
		e.clearCancelStage(task.TaskID)
		e.notifyDrainWaiters()
		return outboxOutcomeMarkedUnknown, task.TaskID, nil
	}

	return outboxOutcomeAttachedRunning, task.TaskID, nil
}

func (e *Engine) finalizeCancelledFromJournal(
	ctx context.Context, task domain.Task, fenceToken uint64, jobID string, now time.Time,
) (outboxReconcileOutcome, string, error) {
	if _, err := e.store.TransitionTask(ctx, TransitionRequest{
		TaskID:        task.TaskID,
		ToState:       domain.TaskCancelled,
		RequireFence:  true,
		ExpectedFence: fenceToken,
		RunnerJobID:   &jobID,
		ClearWakeup:   true,
		ClearLease:    true,
		ReleaseLeases: true,
		Now:           now,
	}); err != nil {
		return outboxOutcomeNeedsDispatch, "", err
	}
	e.clearCancelStage(task.TaskID)
	_, _ = ResolveGoalDAG(ctx, e.store, task.GoalID, now)
	e.notifyDrainWaiters()
	return outboxOutcomeCompleted, task.TaskID, nil
}

func lookupJournalForOutbox(
	ctx context.Context, jl JournalLookup, task domain.Task, entry OutboxEntry,
) (runner.JournalRecord, bool, error) {
	if entry.OperationID != "" {
		rec, err := jl.GetByOperationID(ctx, entry.OperationID)
		if err == nil {
			return rec, true, nil
		}
		if !errors.Is(err, runner.ErrJobNotFound) {
			return runner.JournalRecord{}, false, err
		}
	}
	if task.RunnerJobID != "" {
		rec, err := jl.Get(ctx, task.RunnerJobID)
		if err == nil {
			return rec, true, nil
		}
		if !errors.Is(err, runner.ErrJobNotFound) {
			return runner.JournalRecord{}, false, err
		}
	}
	return runner.JournalRecord{}, false, nil
}
