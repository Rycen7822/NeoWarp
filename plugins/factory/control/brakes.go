package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// EmergencyStopRequest triggers Commit-Before-Cleanup factory freeze and run teardown.
type EmergencyStopRequest struct {
	FactoryID  string
	Reason     string
	Actor      string
	CallerKind model.CallerKind
	NowMS      int64
}

// ActiveRunTarget identifies an in-flight stage run captured for out-of-tx cleanup.
type ActiveRunTarget struct {
	RunID        string
	Status       model.StageRunStatus
	AgentID      string
	IssueID      string
	ProcessPID   int
	ProcessGroup int
	SandboxID    string
	Conversation string
	ControlEpoch int64
}

// EmergencyStopCleanup provides out-of-transaction external termination callbacks.
type EmergencyStopCleanup struct {
	CancelRun      func(ctx context.Context, target ActiveRunTarget) error
	DestroySandbox func(ctx context.Context, sandboxID string) error
}

// EmergencyStopResult summarizes freeze commit latency, teardown counts, and verification.
type EmergencyStopResult struct {
	FactoryID           string
	FactoryStatus       model.FactoryStatus
	ControlEpoch        int64
	CommitDuration      time.Duration
	CommitMS            int64
	CancelledWakeups    int
	TerminatedRuns      int
	UnconfirmedCleanups int
	ActiveRunsRemaining int
	QueuedRunsRemaining int
	PendingWakeups      int
	VerifiedStopped     bool
}

// EmergencyResumeRequest lifts an active emergency stop under human authorization.
type EmergencyResumeRequest struct {
	FactoryID  string
	Reason     string
	Actor      string
	CallerKind model.CallerKind
	NowMS      int64
}

// BrakeStatus reports the persisted Layer 2 automatic run-brake state for a factory.
type BrakeStatus struct {
	FactoryID      string
	State          model.BrakeState
	ReasonJSON     string
	StateChangedAt int64
	OpenedAtMS     int64
	NextProbeAtMS  int64
	ProbeRunID     string
	ProbeSuccesses int
	UpdatedAtMS    int64
}

// UnattendedWorkDecision reports Layer 1 unattended work limit checks (Phase 3 ready).
type UnattendedWorkDecision struct {
	Exceeded    bool
	LimitKind   string
	WindowHours int
	Runs        int
	Tokens      int64
}

// UnattendedWorkGuard defines the Layer 1 interface implemented in Phase 3.
type UnattendedWorkGuard interface {
	Evaluate(ctx context.Context, factoryID, issueID, runID string, nowMS int64) (UnattendedWorkDecision, error)
}

// AutomaticBrakeDecision reports Layer 2 automatic run-brake admission checks (Phase 3 ready).
type AutomaticBrakeDecision struct {
	Held        bool
	State       model.BrakeState
	NextProbeAt int64
	Release     func(ctx context.Context) error
}

// AutomaticRunBrake defines the Layer 2 persisted circuit-breaker interface for Phase 3.
type AutomaticRunBrake interface {
	ReserveAutomaticStart(ctx context.Context, factoryID, runID string, nowMS int64) (AutomaticBrakeDecision, error)
}

// RewakeThrottleDecision reports Layer 3 no-progress exponential backoff state (Phase 3 ready).
type RewakeThrottleDecision struct {
	Throttled     bool
	NextAllowedMS int64
	BackoffMS     int64
}

// RewakeThrottle defines the Layer 3 no-progress re-wake backoff interface for Phase 3.
type RewakeThrottle interface {
	EvaluateRewake(ctx context.Context, factoryID, agentID, issueID string, nowMS int64) (RewakeThrottleDecision, error)
}

// SilenceFinding describes a silent running stage detected by Layer 4 watchdog (Phase 3 ready).
type SilenceFinding struct {
	RunID     string
	FactoryID string
	AgentID   string
	SilentMS  int64
	Severity  string
}

// SilenceWatchdog defines the Layer 4 silence scanner interface excluding waiting_human/waiting_gate.
type SilenceWatchdog interface {
	ScanSilentRuns(ctx context.Context, factoryID string, nowMS int64) ([]SilenceFinding, error)
}

// EmergencyStop freezes factory state in one <10ms BEGIN IMMEDIATE tx, runs cleanup out-of-tx, and verifies stop.
func EmergencyStop(
	ctx context.Context,
	st *store.Store,
	req EmergencyStopRequest,
	cleanup EmergencyStopCleanup,
) (EmergencyStopResult, error) {
	if st == nil {
		return EmergencyStopResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	if req.FactoryID == "" {
		return EmergencyStopResult{}, fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	reason := strings.TrimSpace(req.Reason)
	stopMsg := "Cancelled by factory Emergency STOP"
	if reason != "" {
		stopMsg = "Cancelled by factory Emergency STOP: " + reason
	}
	actorType, actorID := normalizeActivityActor(req.CallerKind, req.Actor)

	var (
		controlEpoch     int64
		cancelledWakeups int
		directCancelled  int
		inFlightTargets  []ActiveRunTarget
		sandboxIDs       []string
	)

	txStart := time.Now()
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		err := tx.QueryRowContext(
			wctx,
			`UPDATE factories
			 SET status = 'paused',
			     pause_reason = 'emergency_stop',
			     paused_at_ms = ?,
			     stop_reason = ?,
			     stopped_at_ms = ?,
			     control_epoch = control_epoch + 1,
			     updated_at_ms = ?
			 WHERE id = ? AND status <> 'archived'
			 RETURNING control_epoch`,
			nowMS, nullStr(reason), nowMS, nowMS, req.FactoryID,
		).Scan(&controlEpoch)
		if errors.Is(err, sql.ErrNoRows) {
			var curStatus string
			if qErr := tx.QueryRowContext(wctx, `SELECT status FROM factories WHERE id = ?`, req.FactoryID).Scan(&curStatus); errors.Is(qErr, sql.ErrNoRows) {
				return ErrNotFound
			} else if qErr != nil {
				return fmt.Errorf("lookup factory for emergency stop: %w", qErr)
			}
			return fmt.Errorf("%w: archived factory cannot be emergency stopped", ErrConflict)
		}
		if err != nil {
			return fmt.Errorf("freeze factory on emergency stop: %w", err)
		}

		rows, err := tx.QueryContext(
			wctx,
			`SELECT id, status, agent_id, issue_id, process_pid, process_group_id,
			        sandbox_id, openhands_conversation_id, control_epoch
			 FROM stage_runs
			 WHERE factory_id = ?
			   AND status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')`,
			req.FactoryID,
		)
		if err != nil {
			return fmt.Errorf("collect live stage runs on emergency stop: %w", err)
		}
		var allLive []ActiveRunTarget
		for rows.Next() {
			var (
				t      ActiveRunTarget
				stRaw  string
				issue  sql.NullString
				pid    sql.NullInt64
				pgid   sql.NullInt64
				sbx    sql.NullString
				convID sql.NullString
			)
			if err := rows.Scan(
				&t.RunID, &stRaw, &t.AgentID, &issue, &pid, &pgid, &sbx, &convID, &t.ControlEpoch,
			); err != nil {
				rows.Close()
				return fmt.Errorf("scan live stage run: %w", err)
			}
			t.Status = model.StageRunStatus(stRaw)
			t.IssueID = issue.String
			t.ProcessPID = int(pid.Int64)
			t.ProcessGroup = int(pgid.Int64)
			t.SandboxID = sbx.String
			t.Conversation = convID.String
			allLive = append(allLive, t)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		seenSandbox := make(map[string]struct{})
		for _, t := range allLive {
			if t.SandboxID != "" {
				if _, ok := seenSandbox[t.SandboxID]; !ok {
					seenSandbox[t.SandboxID] = struct{}{}
					sandboxIDs = append(sandboxIDs, t.SandboxID)
				}
			}
			isRunning := t.Status == model.StageRunRunning || t.Status == model.StageRunPausing
			if isRunning && cleanup.CancelRun != nil {
				if t.Status == model.StageRunRunning {
					t.Status = model.StageRunPausing
					t.ControlEpoch++
				}
				inFlightTargets = append(inFlightTargets, t)
			}
		}

		if len(allLive) > 0 {
			if cleanup.CancelRun != nil {
				if _, err := tx.ExecContext(
					wctx,
					`UPDATE stage_runs
					 SET status = CASE WHEN status IN ('running', 'pausing') THEN 'pausing' ELSE 'cancelled' END,
					     outcome = CASE WHEN status IN ('running', 'pausing') THEN outcome ELSE 'cancelled' END,
					     stop_reason = CASE WHEN status IN ('running', 'pausing') THEN stop_reason ELSE 'emergency_stop' END,
					     error_code = CASE WHEN status IN ('running', 'pausing') THEN error_code ELSE 'factory_emergency_stop' END,
					     error_message = CASE WHEN status IN ('running', 'pausing') THEN error_message ELSE ? END,
					     control_epoch = CASE WHEN status = 'pausing' THEN control_epoch ELSE control_epoch + 1 END,
					     finished_at_ms = CASE WHEN status IN ('running', 'pausing') THEN finished_at_ms ELSE COALESCE(finished_at_ms, ?) END,
					     updated_at_ms = ?
					 WHERE factory_id = ?
					   AND status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')`,
					stopMsg, nowMS, nowMS, req.FactoryID,
				); err != nil {
					return fmt.Errorf("freeze stage runs on emergency stop: %w", err)
				}
				directCancelled = len(allLive) - len(inFlightTargets)
			} else {
				if _, err := tx.ExecContext(
					wctx,
					`UPDATE stage_runs
					 SET status = 'cancelled',
					     outcome = 'cancelled',
					     stop_reason = 'emergency_stop',
					     error_code = 'factory_emergency_stop',
					     error_message = ?,
					     control_epoch = control_epoch + 1,
					     finished_at_ms = COALESCE(finished_at_ms, ?),
					     updated_at_ms = ?
					 WHERE factory_id = ?
					   AND status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')`,
					stopMsg, nowMS, nowMS, req.FactoryID,
				); err != nil {
					return fmt.Errorf("cancel all live stage runs: %w", err)
				}
				directCancelled = len(allLive)
			}
		}

		wRes, err := tx.ExecContext(
			wctx,
			`UPDATE agent_wakeup_requests
			 SET status = 'cancelled', error_message = ?, finished_at_ms = ?, updated_at_ms = ?
			 WHERE factory_id = ?
			   AND status IN ('queued', 'deferred_issue_execution', 'claimed')
			   AND (
			       run_id IS NULL
			       OR NOT EXISTS (
			           SELECT 1 FROM stage_runs r
			           WHERE r.id = agent_wakeup_requests.run_id
			             AND r.status IN ('running', 'pausing')
			       )
			   )`,
			stopMsg, nowMS, nowMS, req.FactoryID,
		)
		if err != nil {
			return fmt.Errorf("cancel pending wakeups on emergency stop: %w", err)
		}
		wCount, _ := wRes.RowsAffected()
		cancelledWakeups = int(wCount)

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE budget_reservations
			 SET state = 'released', settled_weighted_tokens = 0, settled_turns = 0, settled_at_ms = ?
			 WHERE factory_id = ? AND state = 'held'
			   AND NOT EXISTS (
			       SELECT 1 FROM stage_runs r
			       WHERE r.id = budget_reservations.run_id AND r.status IN ('running', 'pausing')
			   )`,
			nowMS, req.FactoryID,
		); err != nil {
			return fmt.Errorf("release reservations on emergency stop: %w", err)
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE issues
			 SET execution_run_id = CASE
			         WHEN execution_run_id IS NOT NULL AND NOT EXISTS (
			             SELECT 1 FROM stage_runs r
			             WHERE r.id = issues.execution_run_id AND r.status IN ('running', 'pausing')
			         ) THEN NULL ELSE execution_run_id END,
			     checkout_run_id = CASE
			         WHEN checkout_run_id IS NOT NULL AND NOT EXISTS (
			             SELECT 1 FROM stage_runs r
			             WHERE r.id = issues.checkout_run_id AND r.status IN ('running', 'pausing')
			         ) THEN NULL ELSE checkout_run_id END,
			     execution_locked_at_ms = CASE
			         WHEN execution_run_id IS NOT NULL AND NOT EXISTS (
			             SELECT 1 FROM stage_runs r
			             WHERE r.id = issues.execution_run_id AND r.status IN ('running', 'pausing')
			         ) THEN NULL ELSE execution_locked_at_ms END,
			     updated_at_ms = ?
			 WHERE factory_id = ?
			   AND (execution_run_id IS NOT NULL OR checkout_run_id IS NOT NULL)`,
			nowMS, req.FactoryID,
		); err != nil {
			return fmt.Errorf("release issue locks on emergency stop: %w", err)
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs
			 SET status = 'cancelled', control_epoch = control_epoch + 1,
			     finished_at_ms = COALESCE(finished_at_ms, ?), updated_at_ms = ?
			 WHERE factory_id = ?
			   AND status IN ('queued', 'running', 'paused', 'waiting_human', 'waiting_gate')`,
			nowMS, nowMS, req.FactoryID,
		); err != nil {
			return fmt.Errorf("cancel active blueprint_runs on emergency stop: %w", err)
		}

		detailsBytes, _ := json.Marshal(map[string]any{
			"stop_reason":       reason,
			"control_epoch":     controlEpoch,
			"cancelled_wakeups": cancelledWakeups,
			"runs_targeted":     len(allLive),
			"sandboxes":         len(sandboxIDs),
		})
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO activity_log (
			     factory_id, actor_type, actor_id, action, entity_type, entity_id, details_jsonb, created_at_ms
			 ) VALUES (?, ?, ?, 'factory.emergency_stopped', 'factory', ?, jsonb(?), ?)`,
			req.FactoryID, actorType, actorID, req.FactoryID, string(detailsBytes), nowMS,
		); err != nil {
			return fmt.Errorf("log emergency stop activity: %w", err)
		}

		tx.SignalOnCommit("factory.emergency_stopped", req.FactoryID, map[string]any{
			"factory_id":    req.FactoryID,
			"control_epoch": controlEpoch,
		})
		return nil
	})
	commitDur := time.Since(txStart)
	if err != nil {
		return EmergencyStopResult{}, err
	}

	terminatedCount := directCancelled
	unconfirmed := 0
	for _, target := range inFlightTargets {
		if err := cleanup.CancelRun(ctx, target); err != nil {
			unconfirmed++
			continue
		}
		finNow := model.NowMS()
		if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			return finalizeStoppedStageRunTx(wctx, tx, req.FactoryID, target.RunID, stopMsg, finNow)
		}); err != nil {
			unconfirmed++
			continue
		}
		terminatedCount++
	}

	if cleanup.DestroySandbox != nil {
		for _, sbxID := range sandboxIDs {
			if err := cleanup.DestroySandbox(ctx, sbxID); err != nil {
				unconfirmed++
			}
		}
	}

	verified, err := VerifyFactoryStopped(ctx, st, req.FactoryID, unconfirmed)
	if err != nil {
		return EmergencyStopResult{}, err
	}
	verified.ControlEpoch = controlEpoch
	verified.CommitDuration = commitDur
	verified.CommitMS = commitDur.Milliseconds()
	verified.CancelledWakeups = cancelledWakeups
	verified.TerminatedRuns = terminatedCount
	return verified, nil
}

// VerifyFactoryStopped performs secondary read-only verification that admission is blocked and zero runs remain.
func VerifyFactoryStopped(
	ctx context.Context,
	st *store.Store,
	factoryID string,
	unconfirmedCleanups int,
) (EmergencyStopResult, error) {
	if st == nil {
		return EmergencyStopResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	var res EmergencyStopResult
	res.FactoryID = factoryID
	res.UnconfirmedCleanups = unconfirmedCleanups

	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var statusRaw string
		var epoch int64
		err := tx.QueryRowContext(
			rctx,
			`SELECT status, control_epoch FROM factories WHERE id = ?`,
			factoryID,
		).Scan(&statusRaw, &epoch)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("verify factory status: %w", err)
		}
		res.FactoryStatus = model.FactoryStatus(statusRaw)
		res.ControlEpoch = epoch

		if err := tx.QueryRowContext(
			rctx,
			`SELECT
			     COALESCE(SUM(CASE WHEN status IN ('running', 'pausing') THEN 1 ELSE 0 END), 0),
			     COALESCE(SUM(CASE WHEN status IN ('queued', 'scheduled_retry', 'waiting_gate', 'waiting_human') THEN 1 ELSE 0 END), 0)
			 FROM stage_runs
			 WHERE factory_id = ?`,
			factoryID,
		).Scan(&res.ActiveRunsRemaining, &res.QueuedRunsRemaining); err != nil {
			return fmt.Errorf("verify remaining stage runs: %w", err)
		}

		if err := tx.QueryRowContext(
			rctx,
			`SELECT COUNT(*) FROM agent_wakeup_requests
			 WHERE factory_id = ? AND status IN ('queued', 'deferred_issue_execution', 'claimed')`,
			factoryID,
		).Scan(&res.PendingWakeups); err != nil {
			return fmt.Errorf("verify remaining wakeups: %w", err)
		}
		return nil
	})
	if err != nil {
		return EmergencyStopResult{}, err
	}

	res.VerifiedStopped = res.FactoryStatus != model.FactoryActive &&
		res.ActiveRunsRemaining == 0 &&
		res.QueuedRunsRemaining == 0 &&
		res.PendingWakeups == 0 &&
		res.UnconfirmedCleanups == 0
	return res, nil
}

// EmergencyResume lifts an emergency_stop pause only for verified human callers.
func EmergencyResume(ctx context.Context, st *store.Store, req EmergencyResumeRequest) error {
	if st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	req.Actor = strings.TrimSpace(req.Actor)
	if req.FactoryID == "" || req.Actor == "" {
		return fmt.Errorf("%w: factory_id and actor are required", store.ErrInvalidArgument)
	}
	if req.CallerKind != model.CallerHumanDesktop && req.CallerKind != model.CallerHumanChannel {
		return &ForbiddenError{
			Code:       "bot_l3_forbidden",
			CallerKind: req.CallerKind,
			RiskLevel:  model.RiskL3,
			Message:    "only a verified human caller may lift an emergency stop",
		}
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	reason := strings.TrimSpace(req.Reason)

	return st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var statusRaw string
		var pauseReason sql.NullString
		err := tx.QueryRowContext(
			wctx,
			`SELECT status, pause_reason FROM factories WHERE id = ?`,
			req.FactoryID,
		).Scan(&statusRaw, &pauseReason)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lookup factory for emergency resume: %w", err)
		}
		if statusRaw != string(model.FactoryPaused) || pauseReason.String != "emergency_stop" {
			return fmt.Errorf("%w: factory %s is not paused by emergency_stop", ErrConflict, req.FactoryID)
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE factories
			 SET status = 'active', pause_reason = NULL, paused_at_ms = NULL,
			     stop_reason = NULL, stopped_at_ms = NULL, updated_at_ms = ?
			 WHERE id = ?`,
			nowMS, req.FactoryID,
		); err != nil {
			return fmt.Errorf("resume factory from emergency stop: %w", err)
		}

		if _, err := promoteEligibleDeferredWakeupsTx(wctx, tx, req.FactoryID, nowMS); err != nil {
			return fmt.Errorf("promote deferred wakeups on emergency resume: %w", err)
		}

		detailsBytes, _ := json.Marshal(map[string]any{"reason": reason})
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO activity_log (
			     factory_id, actor_type, actor_id, action, entity_type, entity_id, details_jsonb, created_at_ms
			 ) VALUES (?, 'user', ?, 'factory.emergency_resumed', 'factory', ?, jsonb(?), ?)`,
			req.FactoryID, req.Actor, req.FactoryID, string(detailsBytes), nowMS,
		); err != nil {
			return fmt.Errorf("log emergency resume activity: %w", err)
		}
		tx.SignalOnCommit("factory.emergency_resumed", req.FactoryID, req.FactoryID)
		return nil
	})
}

// GetBrakeStatus returns the persisted automatic run-brake state (defaulting to closed when absent).
func GetBrakeStatus(ctx context.Context, st *store.Store, factoryID string) (BrakeStatus, error) {
	if st == nil {
		return BrakeStatus{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	factoryID = strings.TrimSpace(factoryID)
	if factoryID == "" {
		return BrakeStatus{}, fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
	}

	out := BrakeStatus{
		FactoryID:  factoryID,
		State:      model.BrakeClosed,
		ReasonJSON: "{}",
	}
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var (
			stateRaw   string
			reasonJSON string
			changedAt  int64
			openedAt   sql.NullInt64
			nextProbe  sql.NullInt64
			probeRunID sql.NullString
			probeOK    int
			updatedAt  int64
		)
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT state, json(reason_jsonb), state_changed_at_ms, opened_at_ms,
			        next_probe_at_ms, probe_run_id, probe_successes, updated_at_ms
			 FROM automatic_run_brakes WHERE factory_id = ?`,
			factoryID,
		).Scan(&stateRaw, &reasonJSON, &changedAt, &openedAt, &nextProbe, &probeRunID, &probeOK, &updatedAt)
		if errors.Is(qErr, sql.ErrNoRows) {
			return nil
		}
		if qErr != nil {
			return fmt.Errorf("read automatic_run_brakes: %w", qErr)
		}
		out.State = model.BrakeState(stateRaw)
		out.ReasonJSON = reasonJSON
		out.StateChangedAt = changedAt
		out.OpenedAtMS = openedAt.Int64
		out.NextProbeAtMS = nextProbe.Int64
		out.ProbeRunID = probeRunID.String
		out.ProbeSuccesses = probeOK
		out.UpdatedAtMS = updatedAt
		return nil
	})
	return out, err
}

// ResetBrake resets a factory's persisted automatic run brake back to closed.
func ResetBrake(
	ctx context.Context,
	st *store.Store,
	factoryID, actor string,
	callerKind model.CallerKind,
	nowMS int64,
) (BrakeStatus, error) {
	if st == nil {
		return BrakeStatus{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	factoryID = strings.TrimSpace(factoryID)
	if factoryID == "" {
		return BrakeStatus{}, fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	actorType, actorID := normalizeActivityActor(callerKind, actor)
	reasonBytes, _ := json.Marshal(map[string]any{"trigger": "manual_reset", "actor": actorID})

	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var exists int
		if err := tx.QueryRowContext(wctx, `SELECT 1 FROM factories WHERE id = ?`, factoryID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO automatic_run_brakes (
			     factory_id, state, reason_jsonb, state_changed_at_ms, updated_at_ms
			 ) VALUES (?, 'closed', jsonb(?), ?, ?)
			 ON CONFLICT(factory_id) DO UPDATE SET
			     state = 'closed',
			     reason_jsonb = excluded.reason_jsonb,
			     state_changed_at_ms = excluded.state_changed_at_ms,
			     opened_at_ms = NULL,
			     next_probe_at_ms = NULL,
			     probe_run_id = NULL,
			     probe_successes = 0,
			     release_window_started_at_ms = NULL,
			     release_window_starts = 0,
			     next_creation_at_ms = NULL,
			     updated_at_ms = excluded.updated_at_ms`,
			factoryID, string(reasonBytes), nowMS, nowMS,
		); err != nil {
			return fmt.Errorf("reset automatic_run_brakes: %w", err)
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO activity_log (
			     factory_id, actor_type, actor_id, action, entity_type, entity_id, details_jsonb, created_at_ms
			 ) VALUES (?, ?, ?, 'brake.reset', 'factory', ?, jsonb(?), ?)`,
			factoryID, actorType, actorID, factoryID, string(reasonBytes), nowMS,
		); err != nil {
			return fmt.Errorf("log brake reset: %w", err)
		}
		return nil
	})
	if err != nil {
		return BrakeStatus{}, err
	}
	return GetBrakeStatus(ctx, st, factoryID)
}

func finalizeStoppedStageRunTx(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID, runID, stopMsg string,
	nowMS int64,
) error {
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE stage_runs
		 SET status = 'cancelled',
		     outcome = 'cancelled',
		     stop_reason = 'emergency_stop',
		     error_code = 'factory_emergency_stop',
		     error_message = ?,
		     control_epoch = control_epoch + 1,
		     finished_at_ms = COALESCE(finished_at_ms, ?),
		     updated_at_ms = ?
		 WHERE id = ? AND factory_id = ?
		   AND status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')`,
		stopMsg, nowMS, nowMS, runID, factoryID,
	); err != nil {
		return fmt.Errorf("cancel stage_run %s: %w", runID, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE agent_wakeup_requests
		 SET status = 'cancelled', error_message = ?, finished_at_ms = COALESCE(finished_at_ms, ?), updated_at_ms = ?
		 WHERE factory_id = ? AND run_id = ?
		   AND status IN ('queued', 'deferred_issue_execution', 'claimed')`,
		stopMsg, nowMS, nowMS, factoryID, runID,
	); err != nil {
		return fmt.Errorf("cancel wakeup for stage_run %s: %w", runID, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE budget_reservations
		 SET state = 'released', settled_weighted_tokens = 0, settled_turns = 0, settled_at_ms = ?
		 WHERE factory_id = ? AND run_id = ? AND state = 'held'`,
		nowMS, factoryID, runID,
	); err != nil {
		return fmt.Errorf("release reservation for stage_run %s: %w", runID, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE issues
		 SET execution_run_id = CASE WHEN execution_run_id = ? THEN NULL ELSE execution_run_id END,
		     checkout_run_id = CASE WHEN checkout_run_id = ? THEN NULL ELSE checkout_run_id END,
		     execution_locked_at_ms = CASE WHEN execution_run_id = ? THEN NULL ELSE execution_locked_at_ms END,
		     updated_at_ms = ?
		 WHERE factory_id = ? AND (execution_run_id = ? OR checkout_run_id = ?)`,
		runID, runID, runID, nowMS, factoryID, runID, runID,
	); err != nil {
		return fmt.Errorf("release issue lock for stage_run %s: %w", runID, err)
	}
	return nil
}

func normalizeActivityActor(kind model.CallerKind, actor string) (string, string) {
	id := strings.TrimSpace(actor)
	switch kind {
	case model.CallerHumanDesktop, model.CallerHumanChannel:
		if id == "" {
			id = "human"
		}
		return "user", id
	case model.CallerBot:
		if id == "" {
			id = "bot"
		}
		return "agent", id
	default:
		if id == "" {
			id = "system"
		}
		return "system", id
	}
}
