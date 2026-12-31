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

// Layer 1-4 anti-runaway threshold constants matching Paperclip & Multica invariants.
const (
	UnattendedShortWindowMS           int64 = 6 * 60 * 60 * 1000
	UnattendedLongWindowMS            int64 = 24 * 60 * 60 * 1000
	UnattendedShortRestartsLimit            = 12
	UnattendedLongRestartsLimit             = 24
	UnattendedShortRunsLimit                = 40
	UnattendedLongRunsLimit                 = 100
	UnattendedRestartTokenMinRestarts       = 4
	UnattendedRestartTokensShortLimit int64 = 10_000_000
	UnattendedHaltAction                    = "issue.unattended_work_limit_reached"

	BrakeWindowMS             int64 = 10 * 60 * 1000
	BrakeMinCountedRuns             = 12
	BrakeFailurePercent             = 80
	BrakeConsecutiveRefusals        = 5
	BrakeMinOpenMS            int64 = 2 * 60 * 1000
	BrakeQuietCloseMS         int64 = 15 * 60 * 1000
	BrakeProbeIntervalMS      int64 = 60 * 1000
	BrakeProbeSuccessesNeeded       = 2
	BrakeReleaseIntervalMS    int64 = 60 * 1000
	BrakeReleaseInitialRate         = 2
	BrakeReleaseSteps               = 6

	RewakeWindowMS            int64 = 6 * 60 * 60 * 1000
	RewakeMinNoProgressStreak       = 2
	RewakeBaseBackoffMS       int64 = 120 * 1000
	RewakeMaxBackoffMS        int64 = 1800 * 1000

	DefaultHandshakeTimeoutMS int64 = 60 * 1000
	DefaultFirstTurnTimeoutMS int64 = 300 * 1000
	DefaultSuspicionSilenceMS int64 = 300 * 1000
	DefaultCriticalSilenceMS  int64 = 900 * 1000
	DefaultIdleTimeoutMS      int64 = 1800 * 1000
	DefaultInterruptTimeoutMS int64 = 120 * 1000
)

// UnattendedWorkDecision reports Layer 1 unattended work limit evaluation results.
type UnattendedWorkDecision struct {
	Exceeded    bool   `json:"exceeded"`
	LimitKind   string `json:"limit_kind,omitempty"`
	WindowHours int    `json:"window_hours,omitempty"`
	Runs        int    `json:"runs,omitempty"`
	Tokens      int64  `json:"tokens,omitempty"`
}

// UnattendedWorkGuard defines the Layer 1 unattended work limit interface.
type UnattendedWorkGuard interface {
	Evaluate(ctx context.Context, factoryID, issueID, runID string, nowMS int64) (UnattendedWorkDecision, error)
}

// AutomaticBrakeDecision reports Layer 2 automatic run-brake admission results.
type AutomaticBrakeDecision struct {
	Held        bool
	Bypassed    bool
	State       model.BrakeState
	NextProbeAt int64
	RampStep    int
	RampRate    int
	Release     func(ctx context.Context) error
}

// AutomaticRunBrake defines the Layer 2 persisted circuit-breaker interface.
type AutomaticRunBrake interface {
	ReserveAutomaticStart(ctx context.Context, factoryID, runID string, nowMS int64) (AutomaticBrakeDecision, error)
}

// RewakeThrottleDecision reports Layer 3 no-progress exponential backoff state.
type RewakeThrottleDecision struct {
	Throttled     bool  `json:"throttled"`
	Streak        int   `json:"streak"`
	NextAllowedMS int64 `json:"next_allowed_ms,omitempty"`
	BackoffMS     int64 `json:"backoff_ms,omitempty"`
}

// RewakeThrottle defines the Layer 3 no-progress re-wake backoff interface.
type RewakeThrottle interface {
	EvaluateRewake(ctx context.Context, factoryID, agentID, issueID string, nowMS int64) (RewakeThrottleDecision, error)
}

// SilenceFinding describes a silent running stage detected by Layer 4 watchdog.
type SilenceFinding struct {
	RunID     string `json:"run_id"`
	FactoryID string `json:"factory_id"`
	AgentID   string `json:"agent_id"`
	SilentMS  int64  `json:"silent_ms"`
	Severity  string `json:"severity"`
	Dimension string `json:"dimension"`
}

// SilenceWatchdog defines the Layer 4 silence scanner interface excluding waiting_human/waiting_gate.
type SilenceWatchdog interface {
	ScanSilentRuns(ctx context.Context, factoryID string, nowMS int64) ([]SilenceFinding, error)
}

// SilenceWatchdogConfig tunes Multica 5-dimensional timeouts for Layer 4 watchdog scans.
type SilenceWatchdogConfig struct {
	HandshakeTimeoutMS int64
	FirstTurnTimeoutMS int64
	SuspicionSilenceMS int64
	CriticalSilenceMS  int64
	IdleTimeoutMS      int64
	InterruptTimeoutMS int64
}

// WatchdogDecisionRequest records an operator or automated silence watchdog disposition.
type WatchdogDecisionRequest struct {
	FactoryID      string
	RunID          string
	Decision       string
	SnoozedUntilMS int64
	Reason         string
	Actor          string
	NowMS          int64
}

// WatchdogDecisionRecord represents a persisted row from watchdog_decisions.
type WatchdogDecisionRecord struct {
	ID             string `json:"id"`
	FactoryID      string `json:"factory_id"`
	RunID          string `json:"run_id"`
	Decision       string `json:"decision"`
	SnoozedUntilMS int64  `json:"snoozed_until_ms,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ActorUserID    string `json:"actor_user_id,omitempty"`
	CreatedAtMS    int64  `json:"created_at_ms"`
}

// UnattendedWorkLimiter enforces Layer 1 per-issue restart, run, and token caps.
type UnattendedWorkLimiter struct {
	st  *store.Store
	now func() int64
}

// NewUnattendedWorkLimiter constructs a Layer 1 guard with optional injectable clock.
func NewUnattendedWorkLimiter(st *store.Store, nowFn func() int64) *UnattendedWorkLimiter {
	if nowFn == nil {
		nowFn = model.NowMS
	}
	return &UnattendedWorkLimiter{st: st, now: nowFn}
}

// Evaluate checks Layer 1 limits atomically and blocks the issue with a durable halt marker when exceeded.
func (u *UnattendedWorkLimiter) Evaluate(
	ctx context.Context, factoryID, issueID, runID string, nowMS int64,
) (UnattendedWorkDecision, error) {
	if u.st == nil {
		return UnattendedWorkDecision{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	factoryID = strings.TrimSpace(factoryID)
	issueID = strings.TrimSpace(issueID)
	if factoryID == "" || issueID == "" {
		return UnattendedWorkDecision{}, fmt.Errorf("%w: factory_id and issue_id are required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = u.now()
	}

	var decision UnattendedWorkDecision
	err := u.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		lastHumanMS, err := queryLastHumanIssueActionTx(wctx, tx, factoryID, issueID)
		if err != nil {
			return err
		}

		var stopAtMS sql.NullInt64
		var stopDetails sql.NullString
		err = tx.QueryRowContext(
			wctx,
			`SELECT created_at_ms, json(details_jsonb) FROM activity_log
			 WHERE factory_id = ? AND entity_type = 'issue' AND entity_id = ? AND action = ?
			 ORDER BY created_at_ms DESC, id DESC LIMIT 1`,
			factoryID, issueID, UnattendedHaltAction,
		).Scan(&stopAtMS, &stopDetails)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read unattended halt marker: %w", err)
		}
		if stopAtMS.Valid && stopAtMS.Int64 > lastHumanMS {
			decision = UnattendedWorkDecision{Exceeded: true, LimitKind: "halted"}
			if stopDetails.Valid && stopDetails.String != "" {
				var parsed struct {
					LimitKind   string `json:"limit_kind"`
					WindowHours int    `json:"window_hours"`
					Runs        int    `json:"runs"`
					Tokens      int64  `json:"tokens"`
				}
				if json.Unmarshal([]byte(stopDetails.String), &parsed) == nil && parsed.LimitKind != "" {
					decision.LimitKind = parsed.LimitKind
					decision.WindowHours = parsed.WindowHours
					decision.Runs = parsed.Runs
					decision.Tokens = parsed.Tokens
				}
			}
			return nil
		}

		isRestart := false
		if runID != "" {
			var flag int
			qErr := tx.QueryRowContext(
				wctx,
				`SELECT CASE WHEN retry_of_run_id IS NOT NULL
				              OR scheduled_retry_reason IS NOT NULL
				              OR COALESCE(wake_reason, '') IN (
				                  'task_retry', 'run_liveness_continuation', 'issue_blocker_stalled',
				                  'issue_disposition_repair', 'recovery', 'auto_retry'
				              )
				             THEN 1 ELSE 0 END
				 FROM stage_runs WHERE factory_id = ? AND id = ?`,
				factoryID, runID,
			).Scan(&flag)
			if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				return fmt.Errorf("classify candidate run restart: %w", qErr)
			}
			isRestart = flag == 1
		}

		longSince := max(nowMS-UnattendedLongWindowMS, lastHumanMS)
		shortSince := max(nowMS-UnattendedShortWindowMS, lastHumanMS)

		var (
			restartsShort int
			restartsLong  int
			runsShort     int
			runsLong      int
			restartTokens int64
		)
		if err := tx.QueryRowContext(
			wctx,
			`WITH work AS (
			     SELECT r.id,
			            r.created_at_ms > ? AS recent,
			            CASE WHEN r.retry_of_run_id IS NOT NULL
			                   OR r.scheduled_retry_reason IS NOT NULL
			                   OR COALESCE(r.wake_reason, '') IN (
			                       'task_retry', 'run_liveness_continuation', 'issue_blocker_stalled',
			                       'issue_disposition_repair', 'recovery', 'auto_retry'
			                   )
			                 THEN 1 ELSE 0 END AS is_restart
			     FROM stage_runs r
			     WHERE r.factory_id = ? AND r.issue_id = ?
			       AND r.created_at_ms > ?
			       AND r.id <> ?
			       AND r.started_at_ms IS NOT NULL
			 )
			 SELECT
			     COUNT(*) FILTER (WHERE is_restart = 1 AND recent = 1),
			     COUNT(*) FILTER (WHERE is_restart = 1),
			     COUNT(*) FILTER (WHERE recent = 1),
			     COUNT(*),
			     COALESCE((
			         SELECT SUM(ce.weighted_tokens)
			         FROM cost_events ce
			         WHERE ce.factory_id = ?
			           AND ce.stage_run_id IN (SELECT id FROM work WHERE is_restart = 1 AND recent = 1)
			     ), 0)
			 FROM work`,
			shortSince, factoryID, issueID, longSince, runID, factoryID,
		).Scan(&restartsShort, &restartsLong, &runsShort, &runsLong, &restartTokens); err != nil {
			return fmt.Errorf("aggregate unattended work: %w", err)
		}

		decision = decideUnattendedLimits(isRestart, restartsShort, restartsLong, runsShort, runsLong, restartTokens)
		if !decision.Exceeded {
			return nil
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE issues
			 SET status = 'blocked',
			     blocked_transition_at_ms = COALESCE(blocked_transition_at_ms, ?),
			     status_version = status_version + 1,
			     updated_at_ms = ?
			 WHERE id = ? AND factory_id = ? AND status IN ('backlog', 'todo', 'in_progress')`,
			nowMS, nowMS, issueID, factoryID,
		); err != nil {
			return fmt.Errorf("block issue at unattended work limit: %w", err)
		}

		detailsBytes, _ := json.Marshal(map[string]any{
			"limit_kind":   decision.LimitKind,
			"window_hours": decision.WindowHours,
			"runs":         decision.Runs,
			"tokens":       decision.Tokens,
			"run_id":       runID,
		})
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO activity_log (
			     factory_id, actor_type, actor_id, run_id, action, entity_type, entity_id, details_jsonb, created_at_ms
			 ) VALUES (?, 'system', 'unattended-work-limit', ?, ?, 'issue', ?, jsonb(?), ?)`,
			factoryID, nullStr(runID), UnattendedHaltAction, issueID, string(detailsBytes), nowMS,
		); err != nil {
			return fmt.Errorf("record unattended work halt marker: %w", err)
		}
		tx.SignalOnCommit(UnattendedHaltAction, issueID, decision)
		return nil
	})
	return decision, err
}

// RecordHumanIssueInteraction records a human action on an issue, resetting Layer 1 and Layer 3 windows.
func RecordHumanIssueInteraction(
	ctx context.Context, st *store.Store, factoryID, issueID, actorID, action string, nowMS int64,
) error {
	if st == nil || strings.TrimSpace(factoryID) == "" || strings.TrimSpace(issueID) == "" {
		return fmt.Errorf("%w: store, factory_id, and issue_id are required", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(actorID) == "" {
		actorID = "human"
	}
	if strings.TrimSpace(action) == "" {
		action = "issue.updated"
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	return st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO activity_log (
			     factory_id, actor_type, actor_id, action, entity_type, entity_id, details_jsonb, created_at_ms
			 ) VALUES (?, 'user', ?, ?, 'issue', ?, jsonb('{}'), ?)`,
			factoryID, actorID, action, issueID, nowMS,
		)
		return err
	})
}

func decideUnattendedLimits(
	isRestart bool, restartsShort, restartsLong, runsShort, runsLong int, restartTokens int64,
) UnattendedWorkDecision {
	if isRestart {
		if restartsShort >= UnattendedShortRestartsLimit {
			return UnattendedWorkDecision{
				Exceeded: true, LimitKind: "restarts", WindowHours: 6, Runs: restartsShort, Tokens: restartTokens,
			}
		}
		if restartsLong >= UnattendedLongRestartsLimit {
			return UnattendedWorkDecision{
				Exceeded: true, LimitKind: "restarts", WindowHours: 24, Runs: restartsLong, Tokens: restartTokens,
			}
		}
		if restartsShort >= UnattendedRestartTokenMinRestarts && restartTokens >= UnattendedRestartTokensShortLimit {
			return UnattendedWorkDecision{
				Exceeded: true, LimitKind: "restart_tokens", WindowHours: 6, Runs: restartsShort, Tokens: restartTokens,
			}
		}
	}
	if runsShort >= UnattendedShortRunsLimit {
		return UnattendedWorkDecision{
			Exceeded: true, LimitKind: "runs", WindowHours: 6, Runs: runsShort, Tokens: restartTokens,
		}
	}
	if runsLong >= UnattendedLongRunsLimit {
		return UnattendedWorkDecision{
			Exceeded: true, LimitKind: "runs", WindowHours: 24, Runs: runsLong, Tokens: restartTokens,
		}
	}
	return UnattendedWorkDecision{Runs: runsShort, Tokens: restartTokens}
}

func queryLastHumanIssueActionTx(ctx context.Context, q store.Querier, factoryID, issueID string) (int64, error) {
	var lastMS int64
	err := q.QueryRowContext(
		ctx,
		`SELECT MAX(ts) FROM (
		     SELECT COALESCE(MAX(created_at_ms), 0) AS ts FROM activity_log
		     WHERE factory_id = ? AND entity_type = 'issue' AND entity_id = ?
		       AND actor_type = 'user' AND run_id IS NULL
		     UNION ALL
		     SELECT COALESCE(MAX(requested_at_ms), 0) AS ts FROM agent_wakeup_requests
		     WHERE factory_id = ? AND issue_id = ?
		       AND requested_by_actor_type = 'user' AND status <> 'cancelled'
		     UNION ALL
		     SELECT COALESCE(MAX(created_at_ms), 0) AS ts FROM stage_runs
		     WHERE factory_id = ? AND issue_id = ? AND requested_by_user = 1
		 )`,
		factoryID, issueID, factoryID, issueID, factoryID, issueID,
	).Scan(&lastMS)
	if err != nil {
		return 0, fmt.Errorf("query last human action: %w", err)
	}
	return lastMS, nil
}

// RampRateForStep returns the 6-step half_open ramp allowance (2*2^step) for steps 0..5.
func RampRateForStep(step int) int {
	if step < 0 {
		step = 0
	}
	if step >= BrakeReleaseSteps {
		step = BrakeReleaseSteps - 1
	}
	return BrakeReleaseInitialRate << step
}

// AutomaticBrakeController implements the Layer 2 persisted circuit-breaker state machine.
type AutomaticBrakeController struct {
	st  *store.Store
	now func() int64
}

// NewAutomaticBrakeController constructs a Layer 2 controller with optional injectable clock.
func NewAutomaticBrakeController(st *store.Store, nowFn func() int64) *AutomaticBrakeController {
	if nowFn == nil {
		nowFn = model.NowMS
	}
	return &AutomaticBrakeController{st: st, now: nowFn}
}

type brakeRowState struct {
	exists                 bool
	state                  model.BrakeState
	reasonJSON             string
	stateChangedAtMS       int64
	openedAtMS             sql.NullInt64
	nextProbeAtMS          sql.NullInt64
	probeRunID             sql.NullString
	probeSuccesses         int
	releaseWindowStartedMS sql.NullInt64
	releaseWindowStarts    int
	updatedAtMS            int64
}

type brakeEvidence struct {
	counted          int
	failedBefore     int
	healthy          int
	refusalStreak    bool
	lastActivityAtMS int64
}

// Refresh evaluates recent automatic runs and advances closed/open/half_open transitions atomically.
func (b *AutomaticBrakeController) Refresh(ctx context.Context, factoryID string, nowMS int64) (BrakeStatus, error) {
	if b.st == nil || strings.TrimSpace(factoryID) == "" {
		return BrakeStatus{}, fmt.Errorf("%w: store and factory_id are required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = b.now()
	}
	var out BrakeStatus
	err := b.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		row, err := b.refreshTx(wctx, tx, factoryID, nowMS)
		if err != nil {
			return err
		}
		out = brakeRowToStatus(factoryID, row)
		return nil
	})
	return out, err
}

// RecordProbeOutcome explicitly settles an open-brake probe run and advances to half_open after 2 healthy probes.
func (b *AutomaticBrakeController) RecordProbeOutcome(
	ctx context.Context, factoryID, runID string, healthy bool, nowMS int64,
) (BrakeStatus, error) {
	if b.st == nil || strings.TrimSpace(factoryID) == "" {
		return BrakeStatus{}, fmt.Errorf("%w: store and factory_id are required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = b.now()
	}
	var out BrakeStatus
	err := b.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		row, err := readBrakeRowTx(wctx, tx, factoryID)
		if err != nil {
			return err
		}
		if row.state != model.BrakeOpen {
			out = brakeRowToStatus(factoryID, row)
			return nil
		}
		if row.probeRunID.Valid && runID != "" && row.probeRunID.String != runID {
			out = brakeRowToStatus(factoryID, row)
			return nil
		}
		nextSuccesses := 0
		if healthy {
			nextSuccesses = row.probeSuccesses + 1
		}
		if nextSuccesses >= BrakeProbeSuccessesNeeded {
			reasonBytes, _ := json.Marshal(map[string]any{
				"trigger":         "healthy_probes",
				"probe_successes": nextSuccesses,
			})
			row, err = upsertBrakeStateTx(wctx, tx, factoryID, model.BrakeHalfOpen, string(reasonBytes), row.openedAtMS.Int64, 0, nowMS)
			if err != nil {
				return err
			}
			out = brakeRowToStatus(factoryID, row)
			return nil
		}
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE automatic_run_brakes
			 SET probe_run_id = NULL, probe_successes = ?, updated_at_ms = ?
			 WHERE factory_id = ? AND state = 'open'`,
			nextSuccesses, nowMS, factoryID,
		); err != nil {
			return fmt.Errorf("update probe outcome: %w", err)
		}
		row.probeRunID = sql.NullString{}
		row.probeSuccesses = nextSuccesses
		row.updatedAtMS = nowMS
		out = brakeRowToStatus(factoryID, row)
		return nil
	})
	return out, err
}

// ReserveAutomaticStart admits or holds an automatic run while always bypassing human-initiated runs.
func (b *AutomaticBrakeController) ReserveAutomaticStart(
	ctx context.Context, factoryID, runID string, nowMS int64,
) (AutomaticBrakeDecision, error) {
	if b.st == nil || strings.TrimSpace(factoryID) == "" {
		return AutomaticBrakeDecision{}, fmt.Errorf("%w: store and factory_id are required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = b.now()
	}

	noop := func(context.Context) error { return nil }
	var dec AutomaticBrakeDecision
	var releaseProbeRun string
	var releaseWindowStart int64

	err := b.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if runID != "" {
			var reqByUser, personTask int
			qErr := tx.QueryRowContext(
				wctx,
				`SELECT requested_by_user, person_task FROM stage_runs WHERE factory_id = ? AND id = ?`,
				factoryID, runID,
			).Scan(&reqByUser, &personTask)
			if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				return fmt.Errorf("inspect run human origin: %w", qErr)
			}
			if reqByUser == 1 || personTask == 1 {
				cur, rErr := readBrakeRowTx(wctx, tx, factoryID)
				if rErr != nil {
					return rErr
				}
				dec = AutomaticBrakeDecision{Held: false, Bypassed: true, State: cur.state, Release: noop}
				return nil
			}
		}

		row, err := b.refreshTx(wctx, tx, factoryID, nowMS)
		if err != nil {
			return err
		}

		switch row.state {
		case model.BrakeClosed:
			dec = AutomaticBrakeDecision{Held: false, State: model.BrakeClosed, Release: noop}
			return nil
		case model.BrakeOpen:
			probeRunning := false
			if row.probeRunID.Valid && row.probeRunID.String != "" {
				var cnt int
				if err := tx.QueryRowContext(
					wctx,
					`SELECT COUNT(*) FROM stage_runs WHERE factory_id = ? AND id = ? AND status IN ('running', 'pausing')`,
					factoryID, row.probeRunID.String,
				).Scan(&cnt); err != nil {
					return err
				}
				probeRunning = cnt > 0
			}
			probeDue := !row.nextProbeAtMS.Valid || row.nextProbeAtMS.Int64 <= nowMS
			if probeRunning || !probeDue {
				nextAt := row.nextProbeAtMS.Int64
				if nextAt <= nowMS {
					nextAt = nowMS + BrakeProbeIntervalMS
				}
				dec = AutomaticBrakeDecision{Held: true, State: model.BrakeOpen, NextProbeAt: nextAt}
				return nil
			}
			nextProbe := nowMS + BrakeProbeIntervalMS
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE automatic_run_brakes
				 SET probe_run_id = ?, next_probe_at_ms = ?, updated_at_ms = ?
				 WHERE factory_id = ? AND state = 'open'`,
				nullStr(runID), nextProbe, nowMS, factoryID,
			); err != nil {
				return fmt.Errorf("grant open brake probe: %w", err)
			}
			releaseProbeRun = runID
			dec = AutomaticBrakeDecision{Held: false, State: model.BrakeOpen, NextProbeAt: nextProbe}
			return nil

		case model.BrakeHalfOpen:
			elapsed := max(nowMS-row.stateChangedAtMS, 0)
			step := int(elapsed / BrakeReleaseIntervalMS)
			if step >= BrakeReleaseSteps {
				reasonBytes, _ := json.Marshal(map[string]any{"trigger": "ramp_completed"})
				if _, err := upsertBrakeStateTx(wctx, tx, factoryID, model.BrakeClosed, string(reasonBytes), 0, 0, nowMS); err != nil {
					return err
				}
				dec = AutomaticBrakeDecision{Held: false, State: model.BrakeClosed, Release: noop}
				return nil
			}
			rate := RampRateForStep(step)
			winStart := row.stateChangedAtMS + int64(step)*BrakeReleaseIntervalMS
			starts := 0
			if row.releaseWindowStartedMS.Valid && row.releaseWindowStartedMS.Int64 == winStart {
				starts = row.releaseWindowStarts
			}
			if starts >= rate {
				dec = AutomaticBrakeDecision{
					Held:        true,
					State:       model.BrakeHalfOpen,
					NextProbeAt: winStart + BrakeReleaseIntervalMS,
					RampStep:    step,
					RampRate:    rate,
				}
				return nil
			}
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE automatic_run_brakes
				 SET release_window_started_at_ms = ?, release_window_starts = ?, updated_at_ms = ?
				 WHERE factory_id = ? AND state = 'half_open'`,
				winStart, starts+1, nowMS, factoryID,
			); err != nil {
				return fmt.Errorf("grant half_open ramp slot: %w", err)
			}
			releaseWindowStart = winStart
			dec = AutomaticBrakeDecision{
				Held:     false,
				State:    model.BrakeHalfOpen,
				RampStep: step,
				RampRate: rate,
			}
			return nil
		default:
			dec = AutomaticBrakeDecision{Held: false, State: model.BrakeClosed, Release: noop}
			return nil
		}
	})
	if err != nil {
		return AutomaticBrakeDecision{}, err
	}
	if !dec.Held && dec.Release == nil {
		switch {
		case releaseProbeRun != "":
			dec.Release = func(rctx context.Context) error {
				return b.st.InWriteTx(rctx, func(wctx context.Context, tx *store.WriteTx) error {
					_, err := tx.ExecContext(
						wctx,
						`UPDATE automatic_run_brakes
						 SET probe_run_id = NULL, next_probe_at_ms = NULL, updated_at_ms = ?
						 WHERE factory_id = ? AND state = 'open' AND probe_run_id = ?`,
						b.now(), factoryID, releaseProbeRun,
					)
					return err
				})
			}
		case releaseWindowStart > 0:
			dec.Release = func(rctx context.Context) error {
				return b.st.InWriteTx(rctx, func(wctx context.Context, tx *store.WriteTx) error {
					_, err := tx.ExecContext(
						wctx,
						`UPDATE automatic_run_brakes
						 SET release_window_starts = MAX(release_window_starts - 1, 0), updated_at_ms = ?
						 WHERE factory_id = ? AND state = 'half_open' AND release_window_started_at_ms = ?`,
						b.now(), factoryID, releaseWindowStart,
					)
					return err
				})
			}
		default:
			dec.Release = noop
		}
	}
	return dec, nil
}

func (b *AutomaticBrakeController) refreshTx(
	ctx context.Context, tx *store.WriteTx, factoryID string, nowMS int64,
) (brakeRowState, error) {
	row, err := readBrakeRowTx(ctx, tx, factoryID)
	if err != nil {
		return brakeRowState{}, err
	}

	if row.state == model.BrakeOpen && row.probeRunID.Valid && row.probeRunID.String != "" {
		row, err = settleProbeFromRunsTx(ctx, tx, factoryID, row, nowMS)
		if err != nil {
			return brakeRowState{}, err
		}
	}

	lower := nowMS - BrakeWindowMS
	if row.exists && row.stateChangedAtMS > lower {
		lower = row.stateChangedAtMS
	}
	if row.state == model.BrakeOpen && row.exists {
		lower = row.stateChangedAtMS
	}

	ev, err := collectBrakeEvidenceTx(ctx, tx, factoryID, lower)
	if err != nil {
		return brakeRowState{}, err
	}

	tripped := ev.refusalStreak || (ev.counted >= BrakeMinCountedRuns && ev.failedBefore*100 >= ev.counted*BrakeFailurePercent)
	elapsed := max(nowMS-row.stateChangedAtMS, 0)

	switch row.state {
	case model.BrakeClosed:
		if tripped {
			trigger := "failed_before_starting"
			if ev.refusalStreak {
				trigger = "consecutive_dispatch_rejects"
			}
			reasonBytes, _ := json.Marshal(map[string]any{
				"trigger": trigger, "counted": ev.counted, "failed": ev.failedBefore,
			})
			return upsertBrakeStateTx(ctx, tx, factoryID, model.BrakeOpen, string(reasonBytes), nowMS, nowMS+BrakeProbeIntervalMS, nowMS)
		}
	case model.BrakeOpen:
		if row.probeSuccesses >= BrakeProbeSuccessesNeeded {
			reasonBytes, _ := json.Marshal(map[string]any{
				"trigger": "healthy_probes", "probe_successes": row.probeSuccesses,
			})
			return upsertBrakeStateTx(ctx, tx, factoryID, model.BrakeHalfOpen, string(reasonBytes), row.openedAtMS.Int64, 0, nowMS)
		}
		if elapsed >= BrakeQuietCloseMS && (ev.lastActivityAtMS == 0 || ev.lastActivityAtMS < nowMS-BrakeQuietCloseMS) {
			reasonBytes, _ := json.Marshal(map[string]any{"trigger": "quiet_close"})
			return upsertBrakeStateTx(ctx, tx, factoryID, model.BrakeClosed, string(reasonBytes), 0, 0, nowMS)
		}
	case model.BrakeHalfOpen:
		if tripped {
			trigger := "reopened_failures"
			if ev.refusalStreak {
				trigger = "consecutive_dispatch_rejects"
			}
			reasonBytes, _ := json.Marshal(map[string]any{
				"trigger": trigger, "counted": ev.counted, "failed": ev.failedBefore,
			})
			openedAt := row.openedAtMS.Int64
			if openedAt == 0 {
				openedAt = nowMS
			}
			return upsertBrakeStateTx(ctx, tx, factoryID, model.BrakeOpen, string(reasonBytes), openedAt, nowMS+BrakeProbeIntervalMS, nowMS)
		}
		if int(elapsed/BrakeReleaseIntervalMS) >= BrakeReleaseSteps {
			reasonBytes, _ := json.Marshal(map[string]any{"trigger": "ramp_completed"})
			return upsertBrakeStateTx(ctx, tx, factoryID, model.BrakeClosed, string(reasonBytes), 0, 0, nowMS)
		}
	}
	return row, nil
}

func readBrakeRowTx(ctx context.Context, q store.Querier, factoryID string) (brakeRowState, error) {
	row := brakeRowState{state: model.BrakeClosed, reasonJSON: "{}"}
	var stRaw string
	err := q.QueryRowContext(
		ctx,
		`SELECT state, json(reason_jsonb), state_changed_at_ms, opened_at_ms,
		        next_probe_at_ms, probe_run_id, probe_successes,
		        release_window_started_at_ms, release_window_starts, updated_at_ms
		 FROM automatic_run_brakes WHERE factory_id = ?`,
		factoryID,
	).Scan(
		&stRaw, &row.reasonJSON, &row.stateChangedAtMS, &row.openedAtMS,
		&row.nextProbeAtMS, &row.probeRunID, &row.probeSuccesses,
		&row.releaseWindowStartedMS, &row.releaseWindowStarts, &row.updatedAtMS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil
	}
	if err != nil {
		return brakeRowState{}, fmt.Errorf("read automatic_run_brakes: %w", err)
	}
	row.exists = true
	row.state = model.BrakeState(stRaw)
	return row, nil
}

func settleProbeFromRunsTx(
	ctx context.Context, tx *store.WriteTx, factoryID string, row brakeRowState, nowMS int64,
) (brakeRowState, error) {
	var stRaw string
	var errCode sql.NullString
	var startedAt sql.NullInt64
	err := tx.QueryRowContext(
		ctx,
		`SELECT status, error_code, started_at_ms FROM stage_runs WHERE factory_id = ? AND id = ?`,
		factoryID, row.probeRunID.String,
	).Scan(&stRaw, &errCode, &startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil
	}
	if err != nil {
		return row, err
	}
	st := model.StageRunStatus(stRaw)
	if !st.IsTerminal() {
		return row, nil
	}
	nextSuccesses := row.probeSuccesses
	if st == model.StageRunSucceeded {
		nextSuccesses++
	} else if isPreStartFailure(st, errCode.String, startedAt.Valid) {
		nextSuccesses = 0
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE automatic_run_brakes SET probe_run_id = NULL, probe_successes = ?, updated_at_ms = ?
		 WHERE factory_id = ? AND state = 'open'`,
		nextSuccesses, nowMS, factoryID,
	); err != nil {
		return row, err
	}
	row.probeRunID = sql.NullString{}
	row.probeSuccesses = nextSuccesses
	row.updatedAtMS = nowMS
	return row, nil
}

func collectBrakeEvidenceTx(ctx context.Context, q store.Querier, factoryID string, lowerMS int64) (brakeEvidence, error) {
	rows, err := q.QueryContext(
		ctx,
		`SELECT status, COALESCE(error_code, ''), started_at_ms, finished_at_ms
		 FROM stage_runs
		 WHERE factory_id = ?
		   AND requested_by_user = 0 AND person_task = 0
		   AND finished_at_ms IS NOT NULL AND finished_at_ms >= ?
		 ORDER BY finished_at_ms DESC, id DESC
		 LIMIT 200`,
		factoryID, lowerMS,
	)
	if err != nil {
		return brakeEvidence{}, fmt.Errorf("query brake evidence: %w", err)
	}
	defer rows.Close()

	var ev brakeEvidence
	streakCount := 0
	streakActive := true
	for rows.Next() {
		var (
			stRaw      string
			errCode    string
			startedAt  sql.NullInt64
			finishedAt int64
		)
		if err := rows.Scan(&stRaw, &errCode, &startedAt, &finishedAt); err != nil {
			return brakeEvidence{}, err
		}
		if finishedAt > ev.lastActivityAtMS {
			ev.lastActivityAtMS = finishedAt
		}
		st := model.StageRunStatus(stRaw)
		if st == model.StageRunCancelled {
			continue
		}
		ev.counted++
		if isPreStartFailure(st, errCode, startedAt.Valid) {
			ev.failedBefore++
		} else {
			ev.healthy++
		}
		if streakActive {
			if isDispatchRefusalCode(errCode) {
				streakCount++
			} else {
				streakActive = false
			}
		}
	}
	ev.refusalStreak = streakCount >= BrakeConsecutiveRefusals
	return ev, rows.Err()
}

func isPreStartFailure(st model.StageRunStatus, errCode string, hadStarted bool) bool {
	if st != model.StageRunFailed && st != model.StageRunTimedOut {
		return false
	}
	return !hadStarted || isDispatchRefusalCode(errCode) || errCode == "workspace_prepare_failed"
}

func isDispatchRefusalCode(errCode string) bool {
	switch errCode {
	case "dispatch_rejected", "sandbox_unavailable", "provider_unavailable", "environment_provider_unavailable":
		return true
	default:
		return false
	}
}

func upsertBrakeStateTx(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID string,
	state model.BrakeState,
	reasonJSON string,
	openedAtMS int64,
	nextProbeAtMS int64,
	nowMS int64,
) (brakeRowState, error) {
	var openedVal, nextProbeVal any
	if openedAtMS > 0 {
		openedVal = openedAtMS
	}
	if nextProbeAtMS > 0 {
		nextProbeVal = nextProbeAtMS
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO automatic_run_brakes (
		     factory_id, state, reason_jsonb, state_changed_at_ms, opened_at_ms,
		     next_probe_at_ms, probe_run_id, probe_successes,
		     release_window_started_at_ms, release_window_starts, updated_at_ms
		 ) VALUES (?, ?, jsonb(?), ?, ?, ?, NULL, 0, NULL, 0, ?)
		 ON CONFLICT(factory_id) DO UPDATE SET
		     state = excluded.state,
		     reason_jsonb = excluded.reason_jsonb,
		     state_changed_at_ms = excluded.state_changed_at_ms,
		     opened_at_ms = excluded.opened_at_ms,
		     next_probe_at_ms = excluded.next_probe_at_ms,
		     probe_run_id = NULL,
		     probe_successes = 0,
		     release_window_started_at_ms = NULL,
		     release_window_starts = 0,
		     updated_at_ms = excluded.updated_at_ms`,
		factoryID, string(state), reasonJSON, nowMS, openedVal, nextProbeVal, nowMS,
	); err != nil {
		return brakeRowState{}, fmt.Errorf("upsert automatic_run_brakes(%s): %w", state, err)
	}
	return readBrakeRowTx(ctx, tx, factoryID)
}

func brakeRowToStatus(factoryID string, row brakeRowState) BrakeStatus {
	return BrakeStatus{
		FactoryID:      factoryID,
		State:          row.state,
		ReasonJSON:     row.reasonJSON,
		StateChangedAt: row.stateChangedAtMS,
		OpenedAtMS:     row.openedAtMS.Int64,
		NextProbeAtMS:  row.nextProbeAtMS.Int64,
		ProbeRunID:     row.probeRunID.String,
		ProbeSuccesses: row.probeSuccesses,
		UpdatedAtMS:    row.updatedAtMS,
	}
}

// IssueRewakeThrottler enforces Layer 3 no-progress exponential re-wake backoff.
type IssueRewakeThrottler struct {
	st  *store.Store
	now func() int64
}

// NewIssueRewakeThrottler constructs a Layer 3 throttler with optional injectable clock.
func NewIssueRewakeThrottler(st *store.Store, nowFn func() int64) *IssueRewakeThrottler {
	if nowFn == nil {
		nowFn = model.NowMS
	}
	return &IssueRewakeThrottler{st: st, now: nowFn}
}

// EvaluateRewake checks consecutive no-progress succeeded runs in the 6h window since last human input.
func (r *IssueRewakeThrottler) EvaluateRewake(
	ctx context.Context, factoryID, agentID, issueID string, nowMS int64,
) (RewakeThrottleDecision, error) {
	if r.st == nil || strings.TrimSpace(factoryID) == "" || strings.TrimSpace(agentID) == "" || strings.TrimSpace(issueID) == "" {
		return RewakeThrottleDecision{}, fmt.Errorf("%w: store, factory_id, agent_id, and issue_id are required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = r.now()
	}

	var out RewakeThrottleDecision
	err := r.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		lastHumanMS, err := queryLastHumanIssueActionTx(rctx, tx, factoryID, issueID)
		if err != nil {
			return err
		}
		windowStart := max(nowMS-RewakeWindowMS, lastHumanMS)

		rows, err := tx.QueryContext(
			rctx,
			`SELECT r.id, r.status, COALESCE(r.git_commit_sha, ''), r.finished_at_ms,
			        EXISTS(
			            SELECT 1 FROM activity_log a
			            WHERE a.factory_id = r.factory_id AND a.run_id = r.id
			              AND a.action IN ('issue.progress', 'checkpoint.created', 'pr.updated', 'stage.artifact')
			        ) AS has_progress
			 FROM stage_runs r
			 WHERE r.factory_id = ? AND r.agent_id = ? AND r.issue_id = ?
			   AND r.finished_at_ms IS NOT NULL AND r.finished_at_ms > ?
			 ORDER BY r.finished_at_ms DESC, r.id DESC
			 LIMIT 32`,
			factoryID, agentID, issueID, windowStart,
		)
		if err != nil {
			return fmt.Errorf("query rewake history: %w", err)
		}
		defer rows.Close()

		streak := 0
		var latestFinishedMS int64
		for rows.Next() {
			var (
				runID       string
				statusRaw   string
				commitSHA   string
				finishedMS  int64
				hasProgress int
			)
			if err := rows.Scan(&runID, &statusRaw, &commitSHA, &finishedMS, &hasProgress); err != nil {
				return err
			}
			if statusRaw != string(model.StageRunSucceeded) || commitSHA != "" || hasProgress == 1 {
				break
			}
			if streak == 0 {
				latestFinishedMS = finishedMS
			}
			streak++
		}
		if err := rows.Err(); err != nil {
			return err
		}

		out.Streak = streak
		if streak < RewakeMinNoProgressStreak {
			return nil
		}
		shift := min(streak-RewakeMinNoProgressStreak, 10)
		backoff := min(RewakeBaseBackoffMS<<shift, RewakeMaxBackoffMS)
		nextAllowed := latestFinishedMS + backoff
		out.BackoffMS = backoff
		out.NextAllowedMS = nextAllowed
		out.Throttled = nowMS < nextAllowed
		return nil
	})
	return out, err
}

// SilenceWatchdogService implements Layer 4 multi-dimensional silence detection excluding waiting gates.
type SilenceWatchdogService struct {
	st  *store.Store
	cfg SilenceWatchdogConfig
	now func() int64
}

// NewSilenceWatchdog constructs a Layer 4 watchdog with default Multica 5-dimensional timeouts.
func NewSilenceWatchdog(st *store.Store, cfg SilenceWatchdogConfig, nowFn func() int64) *SilenceWatchdogService {
	if cfg.HandshakeTimeoutMS <= 0 {
		cfg.HandshakeTimeoutMS = DefaultHandshakeTimeoutMS
	}
	if cfg.FirstTurnTimeoutMS <= 0 {
		cfg.FirstTurnTimeoutMS = DefaultFirstTurnTimeoutMS
	}
	if cfg.SuspicionSilenceMS <= 0 {
		cfg.SuspicionSilenceMS = DefaultSuspicionSilenceMS
	}
	if cfg.CriticalSilenceMS <= 0 {
		cfg.CriticalSilenceMS = DefaultCriticalSilenceMS
	}
	if cfg.IdleTimeoutMS <= 0 {
		cfg.IdleTimeoutMS = DefaultIdleTimeoutMS
	}
	if cfg.InterruptTimeoutMS <= 0 {
		cfg.InterruptTimeoutMS = DefaultInterruptTimeoutMS
	}
	if nowFn == nil {
		nowFn = model.NowMS
	}
	return &SilenceWatchdogService{st: st, cfg: cfg, now: nowFn}
}

// ScanSilentRuns scans ONLY status='running' rows, hard-excluding waiting_human and waiting_gate in SQL.
func (w *SilenceWatchdogService) ScanSilentRuns(
	ctx context.Context, factoryID string, nowMS int64,
) ([]SilenceFinding, error) {
	if w.st == nil || strings.TrimSpace(factoryID) == "" {
		return nil, fmt.Errorf("%w: store and factory_id are required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = w.now()
	}

	var findings []SilenceFinding
	err := w.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		rows, err := tx.QueryContext(
			rctx,
			`SELECT r.id, r.factory_id, r.agent_id,
			        r.last_output_at_ms, r.process_started_at_ms, r.started_at_ms, r.created_at_ms,
			        COALESCE((
			            SELECT wd.decision FROM watchdog_decisions wd
			            WHERE wd.factory_id = r.factory_id AND wd.run_id = r.id
			            ORDER BY wd.created_at_ms DESC, wd.id DESC LIMIT 1
			        ), ''),
			        COALESCE((
			            SELECT wd.snoozed_until_ms FROM watchdog_decisions wd
			            WHERE wd.factory_id = r.factory_id AND wd.run_id = r.id
			            ORDER BY wd.created_at_ms DESC, wd.id DESC LIMIT 1
			        ), 0)
			 FROM stage_runs r
			 WHERE r.factory_id = ? AND r.status = 'running'`,
			factoryID,
		)
		if err != nil {
			return fmt.Errorf("scan silent running stages: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var (
				runID        string
				fID          string
				agentID      string
				lastOut      sql.NullInt64
				procStart    sql.NullInt64
				startedAt    sql.NullInt64
				createdAt    int64
				lastDecision string
				snoozedUntil int64
			)
			if err := rows.Scan(
				&runID, &fID, &agentID, &lastOut, &procStart, &startedAt, &createdAt, &lastDecision, &snoozedUntil,
			); err != nil {
				return err
			}
			if lastDecision == "dismiss_false_positive" {
				continue
			}
			if lastDecision == "continue_snooze" && snoozedUntil > nowMS {
				continue
			}

			finding, ok := w.classifyRunSilence(runID, fID, agentID, lastOut, procStart, startedAt, createdAt, nowMS)
			if ok {
				findings = append(findings, finding)
			}
		}
		return rows.Err()
	})
	return findings, err
}

// RecordDecision persists continue_snooze, dismiss_false_positive, or terminate (never killing waiting gates).
func (w *SilenceWatchdogService) RecordDecision(
	ctx context.Context, req WatchdogDecisionRequest,
) (WatchdogDecisionRecord, error) {
	if w.st == nil || strings.TrimSpace(req.FactoryID) == "" || strings.TrimSpace(req.RunID) == "" {
		return WatchdogDecisionRecord{}, fmt.Errorf("%w: store, factory_id, and run_id are required", store.ErrInvalidArgument)
	}
	switch req.Decision {
	case "continue_snooze", "dismiss_false_positive", "terminate":
	default:
		return WatchdogDecisionRecord{}, fmt.Errorf("%w: invalid watchdog decision %q", store.ErrInvalidArgument, req.Decision)
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = w.now()
	}
	id := model.NewUUIDv7()
	rec := WatchdogDecisionRecord{
		ID:             id,
		FactoryID:      req.FactoryID,
		RunID:          req.RunID,
		Decision:       req.Decision,
		SnoozedUntilMS: req.SnoozedUntilMS,
		Reason:         strings.TrimSpace(req.Reason),
		ActorUserID:    strings.TrimSpace(req.Actor),
		CreatedAtMS:    nowMS,
	}

	err := w.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var snoozeVal any
		if req.SnoozedUntilMS > 0 {
			snoozeVal = req.SnoozedUntilMS
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO watchdog_decisions (
			     id, factory_id, run_id, decision, snoozed_until_ms, reason, actor_user_id, created_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, req.FactoryID, req.RunID, req.Decision, snoozeVal, nullStr(rec.Reason), nullStr(rec.ActorUserID), nowMS,
		); err != nil {
			return fmt.Errorf("insert watchdog_decision: %w", err)
		}
		if req.Decision == "terminate" {
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE stage_runs
				 SET status = 'timed_out', outcome = 'failed', stop_reason = 'timeout',
				     error_code = 'silence_watchdog_terminated',
				     error_message = ?,
				     finished_at_ms = COALESCE(finished_at_ms, ?),
				     updated_at_ms = ?
				 WHERE factory_id = ? AND id = ? AND status = 'running'`,
				nonEmptyOrDefault(rec.Reason, "Terminated by silence watchdog"), nowMS, nowMS, req.FactoryID, req.RunID,
			); err != nil {
				return fmt.Errorf("terminate silent stage_run: %w", err)
			}
		}
		return nil
	})
	return rec, err
}

func (w *SilenceWatchdogService) classifyRunSilence(
	runID, factoryID, agentID string,
	lastOut, procStart, startedAt sql.NullInt64,
	createdAt, nowMS int64,
) (SilenceFinding, bool) {
	if !procStart.Valid && !startedAt.Valid {
		silent := nowMS - createdAt
		if silent >= w.cfg.HandshakeTimeoutMS {
			return SilenceFinding{
				RunID: runID, FactoryID: factoryID, AgentID: agentID,
				SilentMS: silent, Severity: "critical", Dimension: "handshake",
			}, true
		}
		return SilenceFinding{}, false
	}
	if !lastOut.Valid {
		anchor := createdAt
		if startedAt.Valid {
			anchor = startedAt.Int64
		}
		if procStart.Valid {
			anchor = procStart.Int64
		}
		silent := nowMS - anchor
		if silent >= w.cfg.FirstTurnTimeoutMS {
			return SilenceFinding{
				RunID: runID, FactoryID: factoryID, AgentID: agentID,
				SilentMS: silent, Severity: "critical", Dimension: "first_turn_no_progress",
			}, true
		}
		return SilenceFinding{}, false
	}
	silent := nowMS - lastOut.Int64
	switch {
	case silent >= w.cfg.IdleTimeoutMS:
		return SilenceFinding{
			RunID: runID, FactoryID: factoryID, AgentID: agentID,
			SilentMS: silent, Severity: "critical", Dimension: "idle",
		}, true
	case silent >= w.cfg.CriticalSilenceMS:
		return SilenceFinding{
			RunID: runID, FactoryID: factoryID, AgentID: agentID,
			SilentMS: silent, Severity: "critical", Dimension: "semantic_silence",
		}, true
	case silent >= w.cfg.SuspicionSilenceMS:
		return SilenceFinding{
			RunID: runID, FactoryID: factoryID, AgentID: agentID,
			SilentMS: silent, Severity: "suspicion", Dimension: "semantic_silence",
		}, true
	default:
		return SilenceFinding{}, false
	}
}

func nonEmptyOrDefault(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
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

		detailsBytes, _ := json.Marshal(struct {
			StopReason       string `json:"stop_reason"`
			ControlEpoch     int64  `json:"control_epoch"`
			CancelledWakeups int    `json:"cancelled_wakeups"`
			RunsTargeted     int    `json:"runs_targeted"`
			Sandboxes        int    `json:"sandboxes"`
		}{
			StopReason:       reason,
			ControlEpoch:     controlEpoch,
			CancelledWakeups: cancelledWakeups,
			RunsTargeted:     len(allLive),
			Sandboxes:        len(sandboxIDs),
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
