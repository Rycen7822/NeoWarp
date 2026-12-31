package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// WakeupRequest defines an inbound request to wake an agent for an issue or standalone task.
type WakeupRequest struct {
	FactoryID         string
	AgentID           string
	IssueID           string
	ProjectID         string
	Source            string
	TriggerDetail     string
	Reason            string
	ActorType         string
	ActorID           string
	IdempotencyKey    string
	PayloadJSON       string
	WakeCommentID     string
	ForceFreshSession bool
	PersonTask        bool
	PriorityRank      int
	NowMS             int64
}

// WakeupResult reports whether a wakeup was queued, coalesced, deferred, or deduplicated.
type WakeupResult struct {
	WakeupID       string
	TargetWakeupID string
	RunID          string
	Status         model.WakeupStatus
	Coalesced      bool
	Deferred       bool
	Deduplicated   bool
}

// ReleasePromoteRequest releases a finished run's issue lock and promotes the next deferred wakeup.
type ReleasePromoteRequest struct {
	FactoryID      string
	IssueID        string
	FinishingRunID string
	NowMS          int64
}

// ReleasePromoteResult reports issue lock release and optional atomic FIFO wakeup promotion.
type ReleasePromoteResult struct {
	LockReleased bool
	Promoted     bool
	WakeupID     string
	RunID        string
	AgentID      string
}

// EnqueueWakeup atomically deduplicates, coalesces via jsonb_patch, defers, or queues a wakeup.
func EnqueueWakeup(ctx context.Context, st *store.Store, req WakeupRequest) (WakeupResult, error) {
	if st == nil {
		return WakeupResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	req.AgentID = strings.TrimSpace(req.AgentID)
	req.IssueID = strings.TrimSpace(req.IssueID)
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Source = strings.TrimSpace(req.Source)
	req.Reason = strings.TrimSpace(req.Reason)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if req.FactoryID == "" || req.AgentID == "" {
		return WakeupResult{}, fmt.Errorf("%w: factory_id and agent_id are required", store.ErrInvalidArgument)
	}
	if req.Source == "" {
		req.Source = "on_demand"
	}
	payloadJSON, err := normalizeJSONObject(req.PayloadJSON)
	if err != nil {
		return WakeupResult{}, fmt.Errorf("%w: invalid payload json: %v", store.ErrInvalidArgument, err)
	}
	actorType := normalizeWakeupActorType(req.ActorType)
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	priorityRank := clampPriorityRank(req.PriorityRank)

	var out WakeupResult
	err = st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if req.IdempotencyKey != "" {
			existing, ok, err := findIdempotentWakeup(wctx, tx, req.FactoryID, req.IdempotencyKey, req.Reason)
			if err != nil {
				return err
			}
			if ok {
				out = existing
				return nil
			}
		}

		if req.IssueID != "" {
			activeRunID, activeAgentID, activeStatus, issueProjectID, err := lookupIssueExecutionRun(
				wctx, tx, req.FactoryID, req.IssueID,
			)
			if err != nil {
				return err
			}
			if req.ProjectID == "" {
				req.ProjectID = issueProjectID
			}

			if activeRunID != "" && activeStatus.IsLive() {
				canCoalesceQueued := activeStatus == model.StageRunQueued &&
					activeAgentID == req.AgentID &&
					!req.ForceFreshSession &&
					strings.TrimSpace(req.WakeCommentID) == ""

				if canCoalesceQueued {
					res, err := coalesceIntoQueuedRun(wctx, tx, req, activeRunID, actorType, payloadJSON, nowMS)
					if err != nil {
						return err
					}
					out = res
					return nil
				}

				res, err := deferIssueWakeup(wctx, tx, req, actorType, payloadJSON, nowMS)
				if err != nil {
					return err
				}
				out = res
				return nil
			}
		} else if !req.ForceFreshSession && strings.TrimSpace(req.WakeCommentID) == "" {
			var queuedRunID string
			err := tx.QueryRowContext(
				wctx,
				`SELECT id FROM stage_runs
				 WHERE factory_id = ? AND agent_id = ? AND issue_id IS NULL AND status = 'queued'
				 ORDER BY created_at_ms ASC, id ASC
				 LIMIT 1`,
				req.FactoryID, req.AgentID,
			).Scan(&queuedRunID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("lookup queued standalone run: %w", err)
			}
			if err == nil && queuedRunID != "" {
				res, err := coalesceIntoQueuedRun(wctx, tx, req, queuedRunID, actorType, payloadJSON, nowMS)
				if err != nil {
					return err
				}
				out = res
				return nil
			}
		}

		wakeupID := model.NewUUIDv7()
		runID := model.NewUUIDv7()
		_, err = tx.ExecContext(
			wctx,
			`INSERT INTO agent_wakeup_requests (
			     id, factory_id, agent_id, issue_id, source, trigger_detail, reason, status,
			     requested_by_actor_type, requested_by_actor_id, idempotency_key,
			     payload_jsonb, requested_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, jsonb(?), ?, ?, ?)`,
			wakeupID, req.FactoryID, req.AgentID, nullStr(req.IssueID), req.Source,
			nullStr(req.TriggerDetail), nullStr(req.Reason), nullStr(actorType),
			nullStr(req.ActorID), nullStr(req.IdempotencyKey), payloadJSON, nowMS, nowMS, nowMS,
		)
		if err != nil {
			return fmt.Errorf("insert queued wakeup: %w", err)
		}

		requestedByUser := boolToInt(actorType == "user")
		personTask := boolToInt(req.PersonTask || actorType == "user")
		_, err = tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, agent_id, issue_id, project_id, wakeup_request_id,
			     invocation_source, wake_reason, requested_by_user, person_task,
			     priority_rank, status, context_snapshot_jsonb, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', jsonb(?), ?, ?)`,
			runID, req.FactoryID, req.AgentID, nullStr(req.IssueID), nullStr(req.ProjectID),
			wakeupID, req.Source, nullStr(req.Reason), requestedByUser, personTask,
			priorityRank, payloadJSON, nowMS, nowMS,
		)
		if err != nil {
			return fmt.Errorf("insert queued stage_run: %w", err)
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE agent_wakeup_requests SET run_id = ?, updated_at_ms = ? WHERE id = ?`,
			runID, nowMS, wakeupID,
		); err != nil {
			return fmt.Errorf("bind wakeup run_id: %w", err)
		}

		if req.IssueID != "" {
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE issues
				 SET execution_run_id = ?, execution_locked_at_ms = ?, updated_at_ms = ?
				 WHERE factory_id = ? AND id = ?
				   AND (execution_run_id IS NULL OR NOT EXISTS (
				       SELECT 1 FROM stage_runs r
				       WHERE r.id = issues.execution_run_id
				         AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
				   ))`,
				runID, nowMS, nowMS, req.FactoryID, req.IssueID,
			); err != nil {
				return fmt.Errorf("bind issue execution_run_id: %w", err)
			}
		}

		out = WakeupResult{
			WakeupID: wakeupID,
			RunID:    runID,
			Status:   model.WakeupQueued,
		}
		tx.SignalOnCommit("run.queued", req.FactoryID, out)
		return nil
	})
	if err != nil {
		return WakeupResult{}, err
	}
	return out, nil
}

// ReleaseIssueExecutionAndPromote releases a terminal run lock and atomically promotes one FIFO deferred wakeup.
func ReleaseIssueExecutionAndPromote(
	ctx context.Context,
	st *store.Store,
	req ReleasePromoteRequest,
) (ReleasePromoteResult, error) {
	if st == nil {
		return ReleasePromoteResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	req.IssueID = strings.TrimSpace(req.IssueID)
	req.FinishingRunID = strings.TrimSpace(req.FinishingRunID)
	if req.FactoryID == "" || req.IssueID == "" || req.FinishingRunID == "" {
		return ReleasePromoteResult{}, fmt.Errorf(
			"%w: factory_id, issue_id, and finishing_run_id are required", store.ErrInvalidArgument,
		)
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var out ReleasePromoteResult
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, err := tx.ExecContext(
			wctx,
			`UPDATE issues
			 SET execution_run_id = CASE WHEN execution_run_id = ? THEN NULL ELSE execution_run_id END,
			     checkout_run_id = CASE WHEN checkout_run_id = ? THEN NULL ELSE checkout_run_id END,
			     execution_locked_at_ms = CASE WHEN execution_run_id = ? THEN NULL ELSE execution_locked_at_ms END,
			     updated_at_ms = ?
			 WHERE factory_id = ? AND id = ?
			   AND (execution_run_id = ? OR checkout_run_id = ?)`,
			req.FinishingRunID, req.FinishingRunID, req.FinishingRunID, nowMS,
			req.FactoryID, req.IssueID, req.FinishingRunID, req.FinishingRunID,
		)
		if err != nil {
			return fmt.Errorf("release issue execution lock: %w", err)
		}
		affected, _ := res.RowsAffected()
		out.LockReleased = affected > 0

		prom, err := promoteDeferredForIssueTx(wctx, tx, req.FactoryID, req.IssueID, nowMS)
		if err != nil {
			return err
		}
		out.Promoted = prom.Promoted
		out.WakeupID = prom.WakeupID
		out.RunID = prom.RunID
		out.AgentID = prom.AgentID
		return nil
	})
	if err != nil {
		return ReleasePromoteResult{}, err
	}
	return out, nil
}

func promoteDeferredForIssueTx(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID, issueID string,
	nowMS int64,
) (ReleasePromoteResult, error) {
	var (
		hasLiveExec   int
		issueProject  sql.NullString
		issuePriority int
		factoryStatus string
	)
	err := tx.QueryRowContext(
		ctx,
		`SELECT CASE
		            WHEN i.execution_run_id IS NOT NULL AND EXISTS (
		                SELECT 1 FROM stage_runs r
		                WHERE r.id = i.execution_run_id
		                  AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
		            ) THEN 1 ELSE 0 END,
		        i.project_id, i.priority_rank, f.status
		 FROM issues i
		 INNER JOIN factories f ON f.id = i.factory_id
		 WHERE i.factory_id = ? AND i.id = ?`,
		factoryID, issueID,
	).Scan(&hasLiveExec, &issueProject, &issuePriority, &factoryStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return ReleasePromoteResult{}, ErrNotFound
	}
	if err != nil {
		return ReleasePromoteResult{}, fmt.Errorf("check issue state before promotion: %w", err)
	}
	if hasLiveExec != 0 || factoryStatus != string(model.FactoryActive) {
		return ReleasePromoteResult{}, nil
	}

	var (
		wakeupID  string
		agentID   string
		source    string
		reason    sql.NullString
		actorType sql.NullString
		payload   string
	)
	err = tx.QueryRowContext(
		ctx,
		`UPDATE agent_wakeup_requests
		 SET status = 'queued',
		     reason = CASE
		         WHEN reason = 'issue_timer_due' THEN reason
		         ELSE 'issue_execution_promoted'
		     END,
		     trigger_detail = 'issue_execution_promoted',
		     claimed_at_ms = NULL,
		     finished_at_ms = NULL,
		     error_message = NULL,
		     updated_at_ms = ?
		 WHERE id = (
		     SELECT w.id
		     FROM agent_wakeup_requests w
		     INNER JOIN agents a ON a.id = w.agent_id AND a.factory_id = w.factory_id
		     WHERE w.factory_id = ?
		       AND w.issue_id = ?
		       AND w.status = 'deferred_issue_execution'
		       AND a.lifecycle_state = 'ready'
		       AND a.status NOT IN ('paused', 'terminated', 'pending_approval')
		       AND a.lifecycle_holds_count = 0
		     ORDER BY w.requested_at_ms ASC, w.id ASC
		     LIMIT 1
		 )
		 AND status = 'deferred_issue_execution'
		 RETURNING id, agent_id, source, reason, requested_by_actor_type, json(payload_jsonb)`,
		nowMS, factoryID, issueID,
	).Scan(&wakeupID, &agentID, &source, &reason, &actorType, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return ReleasePromoteResult{}, nil
	}
	if err != nil {
		return ReleasePromoteResult{}, fmt.Errorf("promote deferred wakeup: %w", err)
	}

	newRunID := model.NewUUIDv7()
	requestedByUser := boolToInt(actorType.String == "user")
	_, err = tx.ExecContext(
		ctx,
		`INSERT INTO stage_runs (
		     id, factory_id, agent_id, issue_id, project_id, wakeup_request_id,
		     invocation_source, wake_reason, requested_by_user, person_task,
		     priority_rank, status, context_snapshot_jsonb, created_at_ms, updated_at_ms
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', jsonb(?), ?, ?)`,
		newRunID, factoryID, agentID, issueID, issueProject, wakeupID,
		source, reason, requestedByUser, requestedByUser,
		clampPriorityRank(issuePriority), payload, nowMS, nowMS,
	)
	if err != nil {
		return ReleasePromoteResult{}, fmt.Errorf("insert promoted stage_run: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE agent_wakeup_requests SET run_id = ?, updated_at_ms = ? WHERE id = ?`,
		newRunID, nowMS, wakeupID,
	); err != nil {
		return ReleasePromoteResult{}, fmt.Errorf("bind promoted wakeup run_id: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE issues
		 SET execution_run_id = ?, execution_locked_at_ms = ?, updated_at_ms = ?
		 WHERE factory_id = ? AND id = ?
		   AND (execution_run_id IS NULL OR NOT EXISTS (
		       SELECT 1 FROM stage_runs r
		       WHERE r.id = issues.execution_run_id
		         AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
		   ))`,
		newRunID, nowMS, nowMS, factoryID, issueID,
	); err != nil {
		return ReleasePromoteResult{}, fmt.Errorf("bind promoted execution_run_id: %w", err)
	}

	prom := ReleasePromoteResult{
		Promoted: true,
		WakeupID: wakeupID,
		RunID:    newRunID,
		AgentID:  agentID,
	}
	tx.SignalOnCommit("run.queued", factoryID, prom)
	return prom, nil
}

func promoteEligibleDeferredWakeupsTx(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID string,
	nowMS int64,
) ([]ReleasePromoteResult, error) {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT DISTINCT w.issue_id
		 FROM agent_wakeup_requests w
		 INNER JOIN factories f ON f.id = w.factory_id
		 INNER JOIN issues i ON i.id = w.issue_id AND i.factory_id = w.factory_id
		 INNER JOIN agents a ON a.id = w.agent_id AND a.factory_id = w.factory_id
		 WHERE w.factory_id = ?
		   AND w.issue_id IS NOT NULL
		   AND w.status = 'deferred_issue_execution'
		   AND f.status = 'active'
		   AND (
		       i.execution_run_id IS NULL
		       OR NOT EXISTS (
		           SELECT 1 FROM stage_runs r
		           WHERE r.id = i.execution_run_id
		             AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
		       )
		   )
		   AND a.lifecycle_state = 'ready'
		   AND a.status NOT IN ('paused', 'terminated', 'pending_approval')
		   AND a.lifecycle_holds_count = 0
		 ORDER BY w.issue_id ASC`,
		factoryID,
	)
	if err != nil {
		return nil, fmt.Errorf("query eligible deferred wakeup issues: %w", err)
	}
	var issueIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan eligible deferred issue_id: %w", err)
		}
		issueIDs = append(issueIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate eligible deferred issues: %w", err)
	}
	rows.Close()

	promoted := make([]ReleasePromoteResult, 0, len(issueIDs))
	for _, issueID := range issueIDs {
		res, err := promoteDeferredForIssueTx(ctx, tx, factoryID, issueID, nowMS)
		if err != nil {
			return nil, err
		}
		if res.Promoted {
			promoted = append(promoted, res)
		}
	}
	return promoted, nil
}

func findIdempotentWakeup(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID, key, reason string,
) (WakeupResult, bool, error) {
	var predicate string
	args := []any{factoryID, key}
	switch {
	case strings.HasPrefix(key, "task-retry:"):
		predicate = `1=1`
	case strings.HasPrefix(key, "question-response:") || strings.HasPrefix(key, "interaction:"):
		predicate = `status NOT IN ('skipped', 'failed', 'cancelled')`
	case strings.HasPrefix(key, "issue-timer:") && reason == "issue_timer_due":
		predicate = `reason = 'issue_timer_due' AND status <> 'skipped'`
	case strings.HasPrefix(key, "issue_blocker_stalled:"):
		predicate = `status IN ('queued', 'deferred_issue_execution', 'claimed', 'coalesced', 'completed')`
	case strings.HasPrefix(key, "tree-hold-resume:"):
		predicate = `status <> 'skipped'`
	default:
		return WakeupResult{}, false, nil
	}

	var (
		id       string
		status   string
		runID    sql.NullString
		targetID sql.NullString
	)
	query := fmt.Sprintf(
		`SELECT id, status, run_id, coalesced_into_wakeup_id
		 FROM agent_wakeup_requests
		 WHERE factory_id = ? AND idempotency_key = ? AND %s
		 ORDER BY created_at_ms ASC, id ASC
		 LIMIT 1`,
		predicate,
	)
	err := tx.QueryRowContext(ctx, query, args...).Scan(&id, &status, &runID, &targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return WakeupResult{}, false, nil
	}
	if err != nil {
		return WakeupResult{}, false, fmt.Errorf("lookup idempotent wakeup: %w", err)
	}
	st := model.WakeupStatus(status)
	return WakeupResult{
		WakeupID:       id,
		TargetWakeupID: targetID.String,
		RunID:          runID.String,
		Status:         st,
		Coalesced:      st == model.WakeupCoalesced,
		Deferred:       st == model.WakeupDeferred,
		Deduplicated:   true,
	}, true, nil
}

func lookupIssueExecutionRun(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID, issueID string,
) (string, string, model.StageRunStatus, string, error) {
	var (
		execRunID sql.NullString
		projectID sql.NullString
		agentID   sql.NullString
		statusRaw sql.NullString
	)
	err := tx.QueryRowContext(
		ctx,
		`SELECT i.execution_run_id, i.project_id, r.agent_id, r.status
		 FROM issues i
		 LEFT JOIN stage_runs r ON r.id = i.execution_run_id AND r.factory_id = i.factory_id
		 WHERE i.factory_id = ? AND i.id = ?`,
		factoryID, issueID,
	).Scan(&execRunID, &projectID, &agentID, &statusRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", "", ErrNotFound
	}
	if err != nil {
		return "", "", "", "", fmt.Errorf("lookup issue execution run: %w", err)
	}
	if !execRunID.Valid || !statusRaw.Valid {
		return "", "", "", projectID.String, nil
	}
	return execRunID.String, agentID.String, model.StageRunStatus(statusRaw.String), projectID.String, nil
}

func coalesceIntoQueuedRun(
	ctx context.Context,
	tx *store.WriteTx,
	req WakeupRequest,
	runID, actorType, payloadJSON string,
	nowMS int64,
) (WakeupResult, error) {
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE stage_runs
		 SET context_snapshot_jsonb = jsonb_patch(context_snapshot_jsonb, jsonb(?)),
		     updated_at_ms = ?
		 WHERE id = ? AND factory_id = ?`,
		payloadJSON, nowMS, runID, req.FactoryID,
	); err != nil {
		return WakeupResult{}, fmt.Errorf("patch queued run context_snapshot_jsonb: %w", err)
	}

	var targetWakeupID sql.NullString
	err := tx.QueryRowContext(
		ctx,
		`SELECT wakeup_request_id FROM stage_runs WHERE id = ? AND factory_id = ?`,
		runID, req.FactoryID,
	).Scan(&targetWakeupID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return WakeupResult{}, fmt.Errorf("lookup queued wakeup target: %w", err)
	}
	if targetWakeupID.Valid {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE agent_wakeup_requests
			 SET coalesced_count = coalesced_count + 1,
			     payload_jsonb = jsonb_patch(payload_jsonb, jsonb(?)),
			     updated_at_ms = ?
			 WHERE id = ?`,
			payloadJSON, nowMS, targetWakeupID.String,
		); err != nil {
			return WakeupResult{}, fmt.Errorf("patch queued wakeup payload_jsonb: %w", err)
		}
	}

	receiptID := model.NewUUIDv7()
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO agent_wakeup_requests (
		     id, factory_id, agent_id, issue_id, source, trigger_detail, reason, status,
		     coalesced_into_wakeup_id, requested_by_actor_type, requested_by_actor_id,
		     idempotency_key, run_id, payload_jsonb, requested_at_ms, finished_at_ms,
		     created_at_ms, updated_at_ms
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, 'coalesced', ?, ?, ?, ?, ?, jsonb(?), ?, ?, ?, ?)`,
		receiptID, req.FactoryID, req.AgentID, nullStr(req.IssueID), req.Source,
		nullStr(req.TriggerDetail), nullStr(req.Reason), targetWakeupID,
		nullStr(actorType), nullStr(req.ActorID), nullStr(req.IdempotencyKey),
		runID, payloadJSON, nowMS, nowMS, nowMS, nowMS,
	); err != nil {
		return WakeupResult{}, fmt.Errorf("insert coalesced wakeup receipt: %w", err)
	}

	return WakeupResult{
		WakeupID:       receiptID,
		TargetWakeupID: targetWakeupID.String,
		RunID:          runID,
		Status:         model.WakeupCoalesced,
		Coalesced:      true,
	}, nil
}

func deferIssueWakeup(
	ctx context.Context,
	tx *store.WriteTx,
	req WakeupRequest,
	actorType, payloadJSON string,
	nowMS int64,
) (WakeupResult, error) {
	if !req.ForceFreshSession {
		var existingDeferredID string
		err := tx.QueryRowContext(
			ctx,
			`SELECT id FROM agent_wakeup_requests
			 WHERE factory_id = ? AND issue_id = ? AND agent_id = ? AND status = 'deferred_issue_execution'
			 ORDER BY requested_at_ms ASC, id ASC
			 LIMIT 1`,
			req.FactoryID, req.IssueID, req.AgentID,
		).Scan(&existingDeferredID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return WakeupResult{}, fmt.Errorf("lookup deferred wakeup: %w", err)
		}
		if err == nil && existingDeferredID != "" {
			if _, err := tx.ExecContext(
				ctx,
				`UPDATE agent_wakeup_requests
				 SET coalesced_count = coalesced_count + 1,
				     payload_jsonb = jsonb_patch(payload_jsonb, jsonb(?)),
				     updated_at_ms = ?
				 WHERE id = ?`,
				payloadJSON, nowMS, existingDeferredID,
			); err != nil {
				return WakeupResult{}, fmt.Errorf("coalesce deferred wakeup payload_jsonb: %w", err)
			}
			if req.IdempotencyKey != "" {
				receiptID := model.NewUUIDv7()
				if _, err := tx.ExecContext(
					ctx,
					`INSERT INTO agent_wakeup_requests (
					     id, factory_id, agent_id, issue_id, source, trigger_detail, reason, status,
					     coalesced_into_wakeup_id, requested_by_actor_type, requested_by_actor_id,
					     idempotency_key, payload_jsonb, requested_at_ms, finished_at_ms,
					     created_at_ms, updated_at_ms
					 ) VALUES (?, ?, ?, ?, ?, ?, ?, 'coalesced', ?, ?, ?, ?, jsonb(?), ?, ?, ?, ?)`,
					receiptID, req.FactoryID, req.AgentID, req.IssueID, req.Source,
					nullStr(req.TriggerDetail), nullStr(req.Reason), existingDeferredID,
					nullStr(actorType), nullStr(req.ActorID), req.IdempotencyKey,
					payloadJSON, nowMS, nowMS, nowMS, nowMS,
				); err != nil {
					return WakeupResult{}, fmt.Errorf("insert deferred coalesced receipt: %w", err)
				}
			}
			return WakeupResult{
				WakeupID:       existingDeferredID,
				TargetWakeupID: existingDeferredID,
				Status:         model.WakeupDeferred,
				Coalesced:      true,
				Deferred:       true,
			}, nil
		}
	}

	deferredID := model.NewUUIDv7()
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO agent_wakeup_requests (
		     id, factory_id, agent_id, issue_id, source, trigger_detail, reason, status,
		     requested_by_actor_type, requested_by_actor_id, idempotency_key,
		     payload_jsonb, requested_at_ms, created_at_ms, updated_at_ms
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, 'deferred_issue_execution', ?, ?, ?, jsonb(?), ?, ?, ?)`,
		deferredID, req.FactoryID, req.AgentID, req.IssueID, req.Source,
		nullStr(req.TriggerDetail), nullStr(req.Reason), nullStr(actorType),
		nullStr(req.ActorID), nullStr(req.IdempotencyKey), payloadJSON, nowMS, nowMS, nowMS,
	); err != nil {
		return WakeupResult{}, fmt.Errorf("insert deferred wakeup: %w", err)
	}

	return WakeupResult{
		WakeupID: deferredID,
		Status:   model.WakeupDeferred,
		Deferred: true,
	}, nil
}

func normalizeJSONObject(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return "", err
	}
	if obj == nil {
		return "{}", nil
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func normalizeWakeupActorType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "user", "human_desktop", "human_channel":
		return "user"
	case "agent", "bot":
		return "agent"
	case "system":
		return "system"
	default:
		return ""
	}
}

func clampPriorityRank(rank int) int {
	if rank < 0 {
		return 0
	}
	if rank > 4 {
		return 4
	}
	return rank
}
