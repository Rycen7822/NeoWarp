package scheduler

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

// DAGResolution records tasks promoted or skipped during dependency resolution.
type DAGResolution struct {
	Unblocked []string
	Skipped   []string
}

const (
	dagUnvisited uint8 = iota
	dagVisiting
	dagVisited
)

// ValidateDAG verifies that tasks form an acyclic dependency graph with no
// self-edges or unknown task dependencies.
func ValidateDAG(tasks []domain.Task) error {
	byID := make(map[string]domain.Task, len(tasks))
	for _, t := range tasks {
		byID[t.TaskID] = t
	}
	color := make(map[string]uint8, len(tasks))

	var dfs func(id string) error
	dfs = func(id string) error {
		color[id] = dagVisiting
		t := byID[id]
		for _, dep := range t.DependsOn {
			if dep == id {
				return fmt.Errorf("%w: task %s depends on itself", ErrCycleDetected, id)
			}
			if _, ok := byID[dep]; !ok {
				return fmt.Errorf("%w: task %s depends on unknown task %s", ErrInvalidDependency, id, dep)
			}
			switch color[dep] {
			case dagVisiting:
				return fmt.Errorf("%w: cycle involving %s -> %s", ErrCycleDetected, id, dep)
			case dagUnvisited:
				if err := dfs(dep); err != nil {
					return err
				}
			}
		}
		color[id] = dagVisited
		return nil
	}

	for _, t := range tasks {
		if color[t.TaskID] == dagUnvisited {
			if err := dfs(t.TaskID); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckCandidateDAG validates candidate against existing tasks in the same
// goal, rejecting missing dependencies, self-dependencies, and cycles.
func CheckCandidateDAG(existing []domain.Task, candidate domain.Task) error {
	combined := make([]domain.Task, 0, len(existing)+1)
	seen := make(map[string]struct{}, len(candidate.DependsOn))
	for _, dep := range candidate.DependsOn {
		if strings.TrimSpace(dep) == "" {
			return fmt.Errorf("%w: empty dependency id on task %s", ErrInvalidDependency, candidate.TaskID)
		}
		if _, dup := seen[dep]; dup {
			return fmt.Errorf("%w: duplicate dependency %s on task %s", ErrInvalidDependency, dep, candidate.TaskID)
		}
		seen[dep] = struct{}{}
	}
	for _, t := range existing {
		if t.TaskID == candidate.TaskID {
			return fmt.Errorf("%w: task %s", ErrAlreadyExists, candidate.TaskID)
		}
		combined = append(combined, t)
	}
	combined = append(combined, candidate)
	return ValidateDAG(combined)
}

func isSkipTriggerState(s domain.TaskState) bool {
	return s == domain.TaskFailed || s == domain.TaskCancelled || s == domain.TaskSkipped
}

func determineInitialState(existing []domain.Task, deps []string) domain.TaskState {
	if len(deps) == 0 {
		return domain.TaskQueued
	}
	byID := make(map[string]domain.Task, len(existing))
	for _, t := range existing {
		byID[t.TaskID] = t
	}
	allSucceeded := true
	for _, dep := range deps {
		parent, ok := byID[dep]
		if !ok {
			allSucceeded = false
			continue
		}
		if isSkipTriggerState(parent.State) {
			return domain.TaskSkipped
		}
		if parent.State != domain.TaskSucceeded {
			allSucceeded = false
		}
	}
	if allSucceeded {
		return domain.TaskQueued
	}
	return domain.TaskBlocked
}

// ResolveGoalDAG resolves all blocked tasks in goalID to fixed point:
//   - Any blocked task with at least one failed/cancelled/skipped upstream
//     dependency transitions blocked -> skipped (cascading downstream).
//   - Any blocked task whose upstream dependencies have all succeeded
//     transitions blocked -> queued.
func ResolveGoalDAG(ctx context.Context, store SchedulerStore, goalID string, now time.Time) (DAGResolution, error) {
	var res DAGResolution
	for {
		tasks, err := store.ListTasks(ctx, TaskFilter{GoalID: goalID})
		if err != nil {
			return res, err
		}
		byID := make(map[string]domain.Task, len(tasks))
		for _, t := range tasks {
			byID[t.TaskID] = t
		}

		changed := false
		for _, t := range tasks {
			if t.State != domain.TaskBlocked {
				continue
			}
			skip := false
			allSucceeded := true
			for _, dep := range t.DependsOn {
				parent, ok := byID[dep]
				if !ok {
					allSucceeded = false
					continue
				}
				if isSkipTriggerState(parent.State) {
					skip = true
					break
				}
				if parent.State != domain.TaskSucceeded {
					allSucceeded = false
				}
			}
			if skip {
				if _, err := store.TransitionTask(ctx, TransitionRequest{
					TaskID:  t.TaskID,
					ToState: domain.TaskSkipped,
					Now:     now,
				}); err != nil {
					return res, err
				}
				res.Skipped = append(res.Skipped, t.TaskID)
				changed = true
				continue
			}
			if allSucceeded {
				if _, err := store.TransitionTask(ctx, TransitionRequest{
					TaskID:  t.TaskID,
					ToState: domain.TaskQueued,
					Now:     now,
				}); err != nil {
					return res, err
				}
				res.Unblocked = append(res.Unblocked, t.TaskID)
				changed = true
			}
		}
		if !changed {
			return res, nil
		}
	}
}
