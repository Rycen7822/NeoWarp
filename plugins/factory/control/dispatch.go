package control

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Fair dispatch aging, backlog, and anti-starvation share constants (1 slot per 4 launches).
const (
	RecoveryBacklogAgeMS  int64 = 30 * 60 * 1000
	QueuedRunAgingMS      int64 = 60 * 60 * 1000
	RecoveryDispatchShare int   = 4
	OldestDispatchShare   int   = 4
	NotReadyRank          int   = 3
	MinConcurrentRuns     int   = 1
	MaxConcurrentRunsCap  int   = 50
)

// DispatchClass identifies one of the four priority tiers for queued stage runs.
type DispatchClass string

const (
	DispatchPerson          DispatchClass = "person"
	DispatchWork            DispatchClass = "work"
	DispatchRecovery        DispatchClass = "recovery"
	DispatchRecoveryBacklog DispatchClass = "recovery_backlog"
)

// QueuedRunFacts carries the immutable fields used to order queued stage runs fairly.
type QueuedRunFacts struct {
	ID                string
	CreatedAtMS       int64
	WakeReason        string
	RequestedByUser   bool
	PersonTask        bool
	CleanContinuation bool
	SourceEndedAtMS   int64
	ReadinessRank     int
	PriorityRank      int
	ShareDeferred     bool
}

// RunStartRecord represents one recently launched stage run used to reconstruct share counters.
type RunStartRecord struct {
	WakeReason    string
	CreatedAtMS   int64
	StartedAtMS   int64
	PersonOrigin  bool
	PersonWaiting bool
}

// DispatchCounters holds stateless anti-starvation counters reconstructed from stage_runs.
type DispatchCounters struct {
	StartsSinceRecovery int
	StartsSinceOldest   int
}

// AdmitRunRequest requests atomic slot admission for an agent's next queued stage run.
type AdmitRunRequest struct {
	FactoryID        string
	AgentID          string
	ControllerBootID string
	NowMS            int64
}

// AdmitRunResult reports the admitted stage run and active concurrency slot occupancy.
type AdmitRunResult struct {
	Admitted    bool
	RunID       string
	WakeupID    string
	ActiveSlots int
	SlotLimit   int
}

// ClassifyQueuedRun assigns a queued run to person, work, recovery, or recovery_backlog.
func ClassifyQueuedRun(run QueuedRunFacts, nowMS int64) DispatchClass {
	if isSystemRecoveryRun(run) {
		endedAt := run.SourceEndedAtMS
		if endedAt <= 0 {
			endedAt = run.CreatedAtMS
		}
		if nowMS-endedAt > RecoveryBacklogAgeMS {
			return DispatchRecoveryBacklog
		}
		return DispatchRecovery
	}
	if isPersonRequested(run.WakeReason, run.RequestedByUser) || run.PersonTask {
		return DispatchPerson
	}
	return DispatchWork
}

// ReconstructDispatchCounters derives recovery and aging share counters from recent starts (newest first).
func ReconstructDispatchCounters(runs []QueuedRunFacts, recentStarts []RunStartRecord, nowMS int64) DispatchCounters {
	var counters DispatchCounters
	recoveryCount := 0
	var earliestRecoveryMS int64
	for _, r := range runs {
		if isSystemRecoveryRun(r) {
			recoveryCount++
			if earliestRecoveryMS == 0 || r.CreatedAtMS < earliestRecoveryMS {
				earliestRecoveryMS = r.CreatedAtMS
			}
		}
	}
	if recoveryCount > 0 && recoveryCount < len(runs) {
		counters.StartsSinceRecovery = countStartsSince(
			recentStarts, earliestRecoveryMS, RecoveryDispatchShare,
			func(s RunStartRecord) bool { return countsAsRecoveryStart(s.WakeReason, s.PersonOrigin) },
		)
	}
	if len(runs) > 1 {
		if cand, ok := oldestShareCandidate(runs, nowMS); ok {
			counters.StartsSinceOldest = countStartsSince(
				recentStarts, cand.CreatedAtMS, OldestDispatchShare,
				func(s RunStartRecord) bool { return servesOldestShare(s.CreatedAtMS, s.PersonWaiting, cand, nowMS) },
			)
		}
	}
	return counters
}

func countStartsSince(
	recentStarts []RunStartRecord,
	floorMS int64,
	limit int,
	matches func(RunStartRecord) bool,
) int {
	seen := 0
	for _, s := range recentStarts {
		if s.StartedAtMS > 0 && s.StartedAtMS < floorMS {
			continue
		}
		if seen >= limit || matches(s) {
			return seen
		}
		seen++
	}
	return seen
}

// OrderQueuedRunsForDispatch returns queued runs in 4-tier fair order with anti-starvation shares.
func OrderQueuedRunsForDispatch(runs []QueuedRunFacts, counters DispatchCounters, nowMS int64) []QueuedRunFacts {
	if len(runs) <= 1 {
		return slices.Clone(runs)
	}
	remaining := sortForDispatch(runs, nowMS)
	sinceRecovery := counters.StartsSinceRecovery
	sinceOldest := counters.StartsSinceOldest
	ordered := make([]QueuedRunFacts, 0, len(remaining))

	for len(remaining) > 0 {
		pickIdx := -1
		if sinceOldest >= OldestDispatchShare-1 {
			if cand, ok := oldestShareCandidate(remaining, nowMS); ok {
				pickIdx = indexOfRunID(remaining, cand.ID)
			}
		}
		if pickIdx < 0 && !anyHoldsRecoveryShare(remaining) && sinceRecovery >= RecoveryDispatchShare-1 {
			if agedRec, ok := oldestReadyRun(remaining, func(r QueuedRunFacts) bool {
				return isSystemRecoveryRun(r) && hasRunAged(r, nowMS)
			}); ok {
				pickIdx = indexOfRunID(remaining, agedRec.ID)
			} else {
				pickIdx = slices.IndexFunc(remaining, func(r QueuedRunFacts) bool {
					return isRunReady(r) && isSystemRecoveryRun(r)
				})
			}
		}
		if pickIdx < 0 {
			pickIdx = 0
		}

		picked := remaining[pickIdx]
		candBefore, hasCand := oldestShareCandidate(remaining, nowMS)
		remaining = slices.Delete(remaining, pickIdx, pickIdx+1)
		ordered = append(ordered, picked)

		if countsAsRecoveryStart(picked.WakeReason, picked.RequestedByUser) {
			sinceRecovery = 0
		} else {
			sinceRecovery++
		}
		if !hasCand || servesOldestShare(picked.CreatedAtMS, isPersonWaitingRun(picked, nowMS), candBefore, nowMS) {
			sinceOldest = 0
		} else {
			sinceOldest++
		}
	}
	return ordered
}

// CountActiveAgentSlots counts active runs consuming concurrency slots (running and pausing only).
func CountActiveAgentSlots(ctx context.Context, q store.Querier, factoryID, agentID string) (int, error) {
	var active int
	err := q.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM stage_runs
		 WHERE factory_id = ? AND agent_id = ? AND status IN ('running', 'pausing')`,
		factoryID, agentID,
	).Scan(&active)
	if err != nil {
		return 0, fmt.Errorf("count active agent slots: %w", err)
	}
	return active, nil
}

// AdmitNextRunForAgent atomically checks maxConcurrentRuns and starts the highest-fairness queued run.
func AdmitNextRunForAgent(ctx context.Context, st *store.Store, req AdmitRunRequest) (AdmitRunResult, error) {
	if err := requireStore(st); err != nil {
		return AdmitRunResult{}, err
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	req.AgentID = strings.TrimSpace(req.AgentID)
	if req.FactoryID == "" || req.AgentID == "" {
		return AdmitRunResult{}, fmt.Errorf("%w: factory_id and agent_id are required", store.ErrInvalidArgument)
	}
	nowMS := defaultNowMS(req.NowMS)

	var out AdmitRunResult
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var (
			factoryStatus  string
			agentStatus    string
			lifecycleState string
			holdsCount     int
			maxConc        int
		)
		err := tx.QueryRowContext(
			wctx,
			`SELECT f.status, a.status, a.lifecycle_state, a.lifecycle_holds_count, a.max_concurrent_runs
			 FROM agents a
			 INNER JOIN factories f ON f.id = a.factory_id
			 WHERE a.factory_id = ? AND a.id = ?`,
			req.FactoryID, req.AgentID,
		).Scan(&factoryStatus, &agentStatus, &lifecycleState, &holdsCount, &maxConc)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load agent admission policy: %w", err)
		}
		limit := clampConcurrentLimit(maxConc)
		out.SlotLimit = limit
		if factoryStatus != string(model.FactoryActive) || !isAgentRunnable(agentStatus, lifecycleState, holdsCount) {
			return nil
		}

		activeSlots, err := CountActiveAgentSlots(wctx, tx, req.FactoryID, req.AgentID)
		if err != nil {
			return err
		}
		out.ActiveSlots = activeSlots
		if activeSlots >= limit {
			return ErrAgentSlotsFull
		}

		queued, wakeupByRun, err := loadQueuedRunsForAgent(wctx, tx, req.FactoryID, req.AgentID)
		if err != nil || len(queued) == 0 {
			return err
		}
		recentStarts, err := loadRecentStartsForAgent(wctx, tx, req.FactoryID, req.AgentID, 64)
		if err != nil {
			return err
		}
		chosen := OrderQueuedRunsForDispatch(queued, ReconstructDispatchCounters(queued, recentStarts, nowMS), nowMS)[0]

		res, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = 'running', started_at_ms = ?,
			     controller_boot_id = COALESCE(?, controller_boot_id), updated_at_ms = ?
			 WHERE id = ? AND factory_id = ? AND status = 'queued'`,
			nowMS, nullStr(req.ControllerBootID), nowMS, chosen.ID, req.FactoryID,
		)
		if err != nil {
			return fmt.Errorf("admit queued stage_run: %w", err)
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return nil
		}

		wakeupID := wakeupByRun[chosen.ID]
		if wakeupID != "" {
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE agent_wakeup_requests
				 SET status = 'claimed', claimed_at_ms = ?, updated_at_ms = ?
				 WHERE id = ? AND status = 'queued'`,
				nowMS, nowMS, wakeupID,
			); err != nil {
				return fmt.Errorf("mark admitted wakeup claimed: %w", err)
			}
		}

		out.Admitted = true
		out.RunID = chosen.ID
		out.WakeupID = wakeupID
		out.ActiveSlots = activeSlots + 1
		tx.SignalOnCommit("run.started", req.FactoryID, out)
		return nil
	})
	return out, err
}

func loadQueuedRunsForAgent(
	ctx context.Context,
	q store.Querier,
	factoryID, agentID string,
) ([]QueuedRunFacts, map[string]string, error) {
	rows, err := q.QueryContext(
		ctx,
		`SELECT id, created_at_ms, wake_reason, requested_by_user, person_task,
		        readiness_rank, priority_rank, wakeup_request_id
		 FROM stage_runs
		 WHERE factory_id = ? AND agent_id = ? AND status = 'queued'
		 ORDER BY priority_rank ASC, created_at_ms ASC, id ASC`,
		factoryID, agentID,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query queued runs: %w", err)
	}
	defer rows.Close()

	var runs []QueuedRunFacts
	wakeups := make(map[string]string)
	for rows.Next() {
		var (
			r        QueuedRunFacts
			reason   sql.NullString
			byUser   int
			pTask    int
			wakeupID sql.NullString
		)
		if err := rows.Scan(
			&r.ID, &r.CreatedAtMS, &reason, &byUser, &pTask,
			&r.ReadinessRank, &r.PriorityRank, &wakeupID,
		); err != nil {
			return nil, nil, fmt.Errorf("scan queued run: %w", err)
		}
		r.WakeReason = reason.String
		r.RequestedByUser = byUser != 0
		r.PersonTask = pTask != 0
		runs = append(runs, r)
		if wakeupID.Valid {
			wakeups[r.ID] = wakeupID.String
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate queued runs: %w", err)
	}
	return runs, wakeups, nil
}

func loadRecentStartsForAgent(
	ctx context.Context,
	q store.Querier,
	factoryID, agentID string,
	limit int,
) ([]RunStartRecord, error) {
	rows, err := q.QueryContext(
		ctx,
		`SELECT wake_reason, created_at_ms, started_at_ms, requested_by_user, person_task
		 FROM stage_runs
		 WHERE factory_id = ? AND agent_id = ? AND started_at_ms IS NOT NULL
		 ORDER BY started_at_ms DESC, id DESC
		 LIMIT ?`,
		factoryID, agentID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query recent starts: %w", err)
	}
	defer rows.Close()

	var out []RunStartRecord
	for rows.Next() {
		var (
			reason      sql.NullString
			createdAtMS int64
			startedAtMS int64
			byUserInt   int
			pTaskInt    int
		)
		if err := rows.Scan(&reason, &createdAtMS, &startedAtMS, &byUserInt, &pTaskInt); err != nil {
			return nil, fmt.Errorf("scan recent start: %w", err)
		}
		byUser := byUserInt != 0
		personOrigin := !countsAsRecoveryStart(reason.String, byUser) && isPersonRequested(reason.String, byUser)
		out = append(out, RunStartRecord{
			WakeReason:    reason.String,
			CreatedAtMS:   createdAtMS,
			StartedAtMS:   startedAtMS,
			PersonOrigin:  personOrigin,
			PersonWaiting: pTaskInt != 0 || personOrigin,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent starts: %w", err)
	}
	return out, nil
}

func isRecoveryWakeReason(reason string) bool {
	return reason == "issue_recovery_action_restored" || reason == "issue_continuation_needed"
}

func countsAsRecoveryStart(reason string, requestedByUser bool) bool {
	return isRecoveryWakeReason(reason) && !requestedByUser
}

func isSystemRecoveryRun(run QueuedRunFacts) bool {
	return countsAsRecoveryStart(run.WakeReason, run.RequestedByUser) && !run.CleanContinuation
}

func isPersonRequested(reason string, requestedByUser bool) bool {
	return requestedByUser || reason == "task_retry" || reason == "external_chat_message"
}

func isBackgroundAutomationRun(run QueuedRunFacts) bool {
	if isPersonRequested(run.WakeReason, run.RequestedByUser) {
		return false
	}
	switch run.WakeReason {
	case "issue_monitor_due", "issue_timer_due", "heartbeat_timer", "routine_triggered", "routine_scheduled":
		return true
	default:
		return false
	}
}

func isRunReady(run QueuedRunFacts) bool {
	return run.ReadinessRank < NotReadyRank
}

func isPersonWaitingRun(run QueuedRunFacts, nowMS int64) bool {
	return run.PersonTask || ClassifyQueuedRun(run, nowMS) == DispatchPerson
}

func anyHoldsRecoveryShare(runs []QueuedRunFacts) bool {
	return slices.ContainsFunc(runs, func(r QueuedRunFacts) bool {
		return isRunReady(r) && !isSystemRecoveryRun(r) && isPersonRequested(r.WakeReason, r.RequestedByUser)
	})
}

func hasRunAged(run QueuedRunFacts, nowMS int64) bool {
	return nowMS-run.CreatedAtMS >= QueuedRunAgingMS
}

func oldestReadyRun(runs []QueuedRunFacts, include func(QueuedRunFacts) bool) (QueuedRunFacts, bool) {
	var oldest QueuedRunFacts
	found := false
	for _, r := range runs {
		if !isRunReady(r) || r.ShareDeferred || !include(r) {
			continue
		}
		if !found || r.CreatedAtMS < oldest.CreatedAtMS {
			oldest = r
			found = true
		}
	}
	return oldest, found
}

func oldestShareCandidate(runs []QueuedRunFacts, nowMS int64) (QueuedRunFacts, bool) {
	if c, ok := oldestReadyRun(runs, func(r QueuedRunFacts) bool {
		return hasRunAged(r, nowMS) && isPersonWaitingRun(r, nowMS)
	}); ok {
		return c, true
	}
	return oldestReadyRun(runs, func(r QueuedRunFacts) bool {
		return hasRunAged(r, nowMS) && !isSystemRecoveryRun(r)
	})
}

func servesOldestShare(startedCreatedAtMS int64, startedPersonWaiting bool, candidate QueuedRunFacts, nowMS int64) bool {
	return startedCreatedAtMS <= candidate.CreatedAtMS &&
		(startedPersonWaiting || !isPersonWaitingRun(candidate, nowMS))
}

func classTier(class DispatchClass) int {
	switch class {
	case DispatchPerson:
		return 0
	case DispatchWork:
		return 1
	case DispatchRecovery:
		return 2
	default:
		return 3
	}
}

func dispatchTier(run QueuedRunFacts, nowMS int64) int {
	if !isRunReady(run) {
		return 4
	}
	class := ClassifyQueuedRun(run, nowMS)
	if class == DispatchRecoveryBacklog && hasRunAged(run, nowMS) {
		return classTier(DispatchRecovery)
	}
	return classTier(class)
}

func sortForDispatch(runs []QueuedRunFacts, nowMS int64) []QueuedRunFacts {
	out := slices.Clone(runs)
	slices.SortStableFunc(out, func(a, b QueuedRunFacts) int {
		return cmp.Or(
			cmp.Compare(dispatchTier(a, nowMS), dispatchTier(b, nowMS)),
			cmp.Compare(boolToInt(isBackgroundAutomationRun(a)), boolToInt(isBackgroundAutomationRun(b))),
			cmp.Compare(a.ReadinessRank, b.ReadinessRank),
			cmp.Compare(a.PriorityRank, b.PriorityRank),
			cmp.Compare(a.CreatedAtMS, b.CreatedAtMS),
			strings.Compare(a.ID, b.ID),
		)
	})
	return out
}

func indexOfRunID(runs []QueuedRunFacts, id string) int {
	return slices.IndexFunc(runs, func(r QueuedRunFacts) bool { return r.ID == id })
}

func clampConcurrentLimit(limit int) int {
	return min(max(limit, MinConcurrentRuns), MaxConcurrentRunsCap)
}
