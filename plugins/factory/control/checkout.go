package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Sentinel errors returned by control-plane invariants across the package.
var (
	ErrConflict       = errors.New("control: conflict")
	ErrNotFound       = store.ErrNotFound
	ErrForbiddenBotL3 = errors.New("control: bot callers cannot approve L3 actions")
	ErrBudgetHardStop = errors.New("control: budget hard stop reached")
	ErrAgentSlotsFull = errors.New("control: agent concurrent run slots full")
	ErrLeaseFenced    = errors.New("control: controller lease fenced")
)

// CheckoutConflictError describes a 409 Conflict when another holder owns an issue.
type CheckoutConflictError struct {
	Code           string
	IssueID        string
	Status         string
	HolderAgentID  string
	HolderRunID    string
	ExecutionRunID string
	Message        string
}

// Error formats the conflict reason with current issue holder metadata.
func (e *CheckoutConflictError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf(
		"issue %s checkout conflict (status=%s holder_agent=%s holder_run=%s exec_run=%s)",
		e.IssueID, e.Status, e.HolderAgentID, e.HolderRunID, e.ExecutionRunID,
	)
}

// Unwrap allows callers to match CheckoutConflictError with errors.Is(err, ErrConflict).
func (e *CheckoutConflictError) Unwrap() error {
	return ErrConflict
}

// HTTPStatus returns 409 Conflict for JSON-RPC and HTTP wire error mapping.
func (e *CheckoutConflictError) HTTPStatus() int {
	return 409
}

// ForbiddenError describes a 403 Forbidden rejection such as a bot attempting an L3 decision.
type ForbiddenError struct {
	Code       string
	CallerKind model.CallerKind
	RiskLevel  model.RiskLevel
	Message    string
}

// Error returns the human-readable forbidden message.
func (e *ForbiddenError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("forbidden: caller %q cannot perform %s action", e.CallerKind, e.RiskLevel)
}

// Unwrap allows callers to match ForbiddenError with errors.Is(err, ErrForbiddenBotL3).
func (e *ForbiddenError) Unwrap() error {
	return ErrForbiddenBotL3
}

// HTTPStatus returns 403 Forbidden for JSON-RPC and HTTP wire error mapping.
func (e *ForbiddenError) HTTPStatus() int {
	return 403
}

// CheckoutRequest specifies an atomic issue checkout CAS attempt for an agent run.
type CheckoutRequest struct {
	FactoryID        string
	IssueID          string
	AgentID          string
	RunID            string
	ExpectedStatuses []model.IssueStatus
	NowMS            int64
}

// CheckoutResult reports an acquired or idempotently reentered issue checkout lock.
type CheckoutResult struct {
	CheckedOut          bool
	Reentered           bool
	IssueID             string
	Status              model.IssueStatus
	HolderAgentID       string
	HolderRunID         string
	ExecutionRunID      string
	ClaimEpoch          int64
	StatusVersion       int64
	ExecutionLockedAtMS int64
}

// CheckoutIssue executes stale-lock cleanup, self-idempotency, and CAS checkout in one BEGIN IMMEDIATE tx.
func CheckoutIssue(ctx context.Context, st *store.Store, req CheckoutRequest) (CheckoutResult, error) {
	if st == nil {
		return CheckoutResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	req.IssueID = strings.TrimSpace(req.IssueID)
	req.AgentID = strings.TrimSpace(req.AgentID)
	req.RunID = strings.TrimSpace(req.RunID)
	if req.FactoryID == "" || req.IssueID == "" || req.AgentID == "" || req.RunID == "" {
		return CheckoutResult{}, fmt.Errorf("%w: factory_id, issue_id, agent_id, and run_id are required", store.ErrInvalidArgument)
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	allowed := normalizeExpectedStatuses(req.ExpectedStatuses)
	var out CheckoutResult

	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var runStatus string
		err := tx.QueryRowContext(
			wctx,
			`SELECT status FROM stage_runs WHERE id = ? AND factory_id = ?`,
			req.RunID, req.FactoryID,
		).Scan(&runStatus)
		if errors.Is(err, sql.ErrNoRows) {
			return &CheckoutConflictError{
				Code:    "checkout_run_not_found",
				IssueID: req.IssueID,
				Message: fmt.Sprintf("checkout run %s does not exist", req.RunID),
			}
		}
		if err != nil {
			return fmt.Errorf("lookup checkout run: %w", err)
		}
		if !model.StageRunStatus(runStatus).IsLive() {
			return &CheckoutConflictError{
				Code:    "checkout_run_terminal",
				IssueID: req.IssueID,
				Status:  runStatus,
				Message: fmt.Sprintf("checkout run %s is terminal (%s)", req.RunID, runStatus),
			}
		}

		_, err = tx.ExecContext(
			wctx,
			`UPDATE issues
			 SET checkout_run_id = CASE
			         WHEN checkout_run_id IS NOT NULL AND NOT EXISTS (
			             SELECT 1 FROM stage_runs r
			             WHERE r.id = issues.checkout_run_id
			               AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
			         ) THEN NULL ELSE checkout_run_id END,
			     execution_run_id = CASE
			         WHEN execution_run_id IS NOT NULL AND NOT EXISTS (
			             SELECT 1 FROM stage_runs r
			             WHERE r.id = issues.execution_run_id
			               AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
			         ) THEN NULL ELSE execution_run_id END,
			     execution_locked_at_ms = CASE
			         WHEN execution_run_id IS NOT NULL AND NOT EXISTS (
			             SELECT 1 FROM stage_runs r
			             WHERE r.id = issues.execution_run_id
			               AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
			         ) THEN NULL ELSE execution_locked_at_ms END,
			     updated_at_ms = ?
			 WHERE id = ? AND factory_id = ?
			   AND (checkout_run_id IS NOT NULL OR execution_run_id IS NOT NULL)`,
			nowMS, req.IssueID, req.FactoryID,
		)
		if err != nil {
			return fmt.Errorf("clean stale issue checkout locks: %w", err)
		}

		snap, found, err := readIssueLockSnapshot(wctx, tx, req.FactoryID, req.IssueID)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}

		if snap.status == model.IssueInProgress &&
			snap.assigneeAgentID == req.AgentID &&
			snap.checkoutRunID == req.RunID &&
			(snap.executionRunID == "" || snap.executionRunID == req.RunID) {
			if snap.executionRunID == "" {
				_, err = tx.ExecContext(
					wctx,
					`UPDATE issues
					 SET execution_run_id = ?, execution_locked_at_ms = COALESCE(execution_locked_at_ms, ?), updated_at_ms = ?
					 WHERE id = ? AND factory_id = ? AND checkout_run_id = ?`,
					req.RunID, nowMS, nowMS, req.IssueID, req.FactoryID, req.RunID,
				)
				if err != nil {
					return fmt.Errorf("rebind execution run on idempotent checkout: %w", err)
				}
				snap.executionRunID = req.RunID
				if snap.executionLockedAtMS == 0 {
					snap.executionLockedAtMS = nowMS
				}
			}
			out = CheckoutResult{
				CheckedOut:          true,
				Reentered:           true,
				IssueID:             req.IssueID,
				Status:              snap.status,
				HolderAgentID:       snap.assigneeAgentID,
				HolderRunID:         snap.checkoutRunID,
				ExecutionRunID:      snap.executionRunID,
				ClaimEpoch:          snap.claimEpoch,
				StatusVersion:       snap.statusVersion,
				ExecutionLockedAtMS: snap.executionLockedAtMS,
			}
			return nil
		}

		placeholders := make([]string, len(allowed))
		args := make([]any, 0, 12+len(allowed))
		args = append(args, req.AgentID, req.RunID, req.RunID, nowMS, nowMS, nowMS, req.IssueID, req.FactoryID)
		for i, stName := range allowed {
			placeholders[i] = "?"
			args = append(args, string(stName))
		}
		args = append(args, req.AgentID, req.RunID, req.RunID)

		query := fmt.Sprintf(
			`UPDATE issues
			 SET assignee_agent_id = ?,
			     assignee_user_id = NULL,
			     checkout_run_id = ?,
			     execution_run_id = ?,
			     execution_locked_at_ms = ?,
			     claim_epoch = claim_epoch + 1,
			     status = 'in_progress',
			     status_version = status_version + 1,
			     started_at_ms = COALESCE(started_at_ms, ?),
			     updated_at_ms = ?
			 WHERE id = ?
			   AND factory_id = ?
			   AND status IN (%s)
			   AND (assignee_agent_id IS NULL OR (assignee_agent_id = ? AND (checkout_run_id IS NULL OR checkout_run_id = ?)))
			   AND (execution_run_id IS NULL OR execution_run_id = ?)
			 RETURNING status, assignee_agent_id, checkout_run_id, execution_run_id, claim_epoch, status_version, execution_locked_at_ms`,
			strings.Join(placeholders, ","),
		)

		var (
			statusRaw     string
			holderAgent   sql.NullString
			holderRun     sql.NullString
			execRun       sql.NullString
			claimEpoch    int64
			statusVersion int64
			lockedAtMS    sql.NullInt64
		)
		err = tx.QueryRowContext(wctx, query, args...).Scan(
			&statusRaw, &holderAgent, &holderRun, &execRun, &claimEpoch, &statusVersion, &lockedAtMS,
		)
		if err == nil {
			out = CheckoutResult{
				CheckedOut:          true,
				Reentered:           false,
				IssueID:             req.IssueID,
				Status:              model.IssueStatus(statusRaw),
				HolderAgentID:       holderAgent.String,
				HolderRunID:         holderRun.String,
				ExecutionRunID:      execRun.String,
				ClaimEpoch:          claimEpoch,
				StatusVersion:       statusVersion,
				ExecutionLockedAtMS: lockedAtMS.Int64,
			}
			tx.SignalOnCommit("issue.checked_out", req.FactoryID, out)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("checkout issue cas: %w", err)
		}

		latest, ok, err := readIssueLockSnapshot(wctx, tx, req.FactoryID, req.IssueID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		return &CheckoutConflictError{
			Code:           "issue_checkout_conflict",
			IssueID:        req.IssueID,
			Status:         string(latest.status),
			HolderAgentID:  latest.assigneeAgentID,
			HolderRunID:    latest.checkoutRunID,
			ExecutionRunID: latest.executionRunID,
		}
	})
	if err != nil {
		return CheckoutResult{}, err
	}
	return out, nil
}

type issueLockSnapshot struct {
	status              model.IssueStatus
	assigneeAgentID     string
	checkoutRunID       string
	executionRunID      string
	claimEpoch          int64
	statusVersion       int64
	executionLockedAtMS int64
}

func readIssueLockSnapshot(ctx context.Context, q store.Querier, factoryID, issueID string) (issueLockSnapshot, bool, error) {
	var (
		statusRaw     string
		assignee      sql.NullString
		checkoutRun   sql.NullString
		executionRun  sql.NullString
		claimEpoch    int64
		statusVersion int64
		lockedAt      sql.NullInt64
	)
	err := q.QueryRowContext(
		ctx,
		`SELECT status, assignee_agent_id, checkout_run_id, execution_run_id,
		        claim_epoch, status_version, execution_locked_at_ms
		 FROM issues
		 WHERE id = ? AND factory_id = ?`,
		issueID, factoryID,
	).Scan(&statusRaw, &assignee, &checkoutRun, &executionRun, &claimEpoch, &statusVersion, &lockedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return issueLockSnapshot{}, false, nil
	}
	if err != nil {
		return issueLockSnapshot{}, false, fmt.Errorf("read issue lock snapshot: %w", err)
	}
	return issueLockSnapshot{
		status:              model.IssueStatus(statusRaw),
		assigneeAgentID:     assignee.String,
		checkoutRunID:       checkoutRun.String,
		executionRunID:      executionRun.String,
		claimEpoch:          claimEpoch,
		statusVersion:       statusVersion,
		executionLockedAtMS: lockedAt.Int64,
	}, true, nil
}

func normalizeExpectedStatuses(in []model.IssueStatus) []model.IssueStatus {
	if len(in) == 0 {
		return []model.IssueStatus{model.IssueTodo, model.IssueBacklog, model.IssueInProgress}
	}
	out := make([]model.IssueStatus, 0, len(in))
	seen := make(map[model.IssueStatus]struct{}, len(in))
	for _, st := range in {
		if st == "" {
			continue
		}
		if _, ok := seen[st]; ok {
			continue
		}
		seen[st] = struct{}{}
		out = append(out, st)
	}
	if len(out) == 0 {
		return []model.IssueStatus{model.IssueTodo, model.IssueBacklog, model.IssueInProgress}
	}
	return out
}

func nullStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
