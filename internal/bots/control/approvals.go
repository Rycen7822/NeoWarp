package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
)

var (
	// ErrWorkerApprovalsDisabled indicates bots.allow_worker_approvals is off (default).
	ErrWorkerApprovalsDisabled = errors.New("bots/control: allow_worker_approvals is disabled for this bot")
	// ErrWorkerNotOwnedByBot indicates the calling bot does not own the target dispatch.
	ErrWorkerNotOwnedByBot = errors.New("bots/control: worker dispatch does not belong to bot")
	// ErrHumanApprovalRequired indicates L3 actions and human questions require a person.
	ErrHumanApprovalRequired = errors.New("bots/control: prompt requires explicit human approval")
	// ErrStandingRuleForbidden indicates coordinator approvals may only issue single-use allow_once.
	ErrStandingRuleForbidden = errors.New("bots/control: coordinator worker approval cannot grant standing rules")
)

// WorkerApprovalPrompt describes a pending worker permission or question prompt.
type WorkerApprovalPrompt struct {
	ApprovalID      string
	DispatchID      string
	Action          policy.ActionKind
	IsHumanQuestion bool
}

// WorkerApprovalDecisionRequest carries inputs for ApproveWorkerPrompt / DenyWorkerPrompt.
type WorkerApprovalDecisionRequest struct {
	BotID             string
	SessionID         string
	Initiator         policy.InitiatorKind
	Prompt            WorkerApprovalPrompt
	Scope             policy.ApprovalScope
	Reason            string
	CallerFingerprint string
	RequestID         string
}

// WorkerApprovalResult records the outcome of a coordinator approval or denial.
type WorkerApprovalResult struct {
	ApprovalID string               `json:"approval_id"`
	DispatchID string               `json:"dispatch_id"`
	Decision   string               `json:"decision"`
	Scope      policy.ApprovalScope `json:"scope"`
	GrantID    string               `json:"grant_id,omitempty"`
}

// ApproveWorkerPrompt allows a bot to issue a single-use allow_once decision for
// an L1/L2 permission prompt on its own worker when bots.allow_worker_approvals=1.
// Human questions (AskUserQuestion/ExitPlanMode), LevelL3 actions, and standing
// rules (allow_session/allow_bot) are strictly refused.
func (o *Orchestrator) ApproveWorkerPrompt(
	ctx context.Context,
	req WorkerApprovalDecisionRequest,
) (WorkerApprovalResult, error) {
	if err := validateApprovalDecisionReq(req); err != nil {
		return WorkerApprovalResult{}, err
	}
	if o.policy == nil {
		return WorkerApprovalResult{}, fmt.Errorf("%w: policy engine is required", ErrInvalidArgument)
	}
	scope := req.Scope
	if scope == "" {
		scope = policy.ApprovalScopeAllowOnce
	}
	if scope != policy.ApprovalScopeAllowOnce {
		o.recordAudit(ctx, req.BotID, req.SessionID, req.Initiator, "worker_approve", "", "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "reason": "standing_rule_forbidden", "scope": scope,
		})
		return WorkerApprovalResult{}, ErrStandingRuleForbidden
	}

	disp, pending, pendingLvl, err := o.validateWorkerApprovalTarget(ctx, req, "worker_approve")
	if err != nil {
		return WorkerApprovalResult{}, err
	}

	hash := PayloadDigest(map[string]any{
		"bot": req.BotID, "dispatch": disp.DispatchID, "approval": req.Prompt.ApprovalID,
		"action": pending.Action, "reason": req.Reason,
	})
	res, _, err := RunIdempotent(ctx, o.db, o.nowFn, req.CallerFingerprint, req.RequestID, "worker-approve", hash, func() (WorkerApprovalResult, error) {
		grant, aerr := o.policy.Approve(req.Prompt.ApprovalID, policy.ApproveOptions{
			ApprovedBy:     "bot:" + req.BotID,
			Scope:          policy.ApprovalScopeAllowOnce,
			BotID:          req.BotID,
			SingleUse:      true,
			AllowedActions: []policy.ActionKind{pending.Action},
			Note:           strings.TrimSpace(req.Reason),
		})
		if aerr != nil {
			return WorkerApprovalResult{}, aerr
		}
		o.recordAudit(ctx, req.BotID, req.SessionID, req.Initiator, "worker_approve", string(pendingLvl), "allow_once", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID,
			"action": pending.Action, "grant_id": grant.GrantID, "reason": strings.TrimSpace(req.Reason),
		})
		return WorkerApprovalResult{
			ApprovalID: req.Prompt.ApprovalID,
			DispatchID: disp.DispatchID,
			Decision:   "approved",
			Scope:      policy.ApprovalScopeAllowOnce,
			GrantID:    grant.GrantID,
		}, nil
	})
	return res, err
}

// DenyWorkerPrompt refuses a pending L1/L2 worker permission prompt with a
// reason when bots.allow_worker_approvals=1 (refusing human questions, L3
// prompts, and approvals not owned by the calling bot/dispatch) and notifies
// the worker mailbox.
func (o *Orchestrator) DenyWorkerPrompt(
	ctx context.Context,
	req WorkerApprovalDecisionRequest,
) (WorkerApprovalResult, error) {
	if err := validateApprovalDecisionReq(req); err != nil {
		return WorkerApprovalResult{}, err
	}
	if o.policy == nil {
		return WorkerApprovalResult{}, fmt.Errorf("%w: policy engine is required", ErrInvalidArgument)
	}
	disp, pending, pendingLvl, err := o.validateWorkerApprovalTarget(ctx, req, "worker_deny")
	if err != nil {
		return WorkerApprovalResult{}, err
	}

	hash := PayloadDigest(map[string]any{
		"bot": req.BotID, "dispatch": disp.DispatchID, "approval": req.Prompt.ApprovalID,
		"action": pending.Action, "reason": req.Reason,
	})
	res, _, err := RunIdempotent(ctx, o.db, o.nowFn, req.CallerFingerprint, req.RequestID, "worker-deny", hash, func() (WorkerApprovalResult, error) {
		if derr := o.policy.Deny(req.Prompt.ApprovalID, "bot:"+req.BotID, strings.TrimSpace(req.Reason)); derr != nil {
			return WorkerApprovalResult{}, derr
		}
		o.recordAudit(ctx, req.BotID, req.SessionID, req.Initiator, "worker_deny", string(pendingLvl), "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID,
			"action": pending.Action, "reason": strings.TrimSpace(req.Reason),
		})
		_, _ = o.Send(ctx, SendRequest{
			RunID:      disp.RunID,
			FromHandle: "run:" + disp.RunID,
			ToHandle:   disp.Handle,
			Subject:    "Permission denied: " + req.Prompt.ApprovalID,
			Body:       strings.TrimSpace(req.Reason),
			Type:       "status",
			Priority:   "high",
		})
		return WorkerApprovalResult{
			ApprovalID: req.Prompt.ApprovalID,
			DispatchID: disp.DispatchID,
			Decision:   "denied",
			Scope:      policy.ApprovalScopeDeny,
		}, nil
	})
	return res, err
}

func (o *Orchestrator) validateWorkerApprovalTarget(
	ctx context.Context,
	req WorkerApprovalDecisionRequest,
	auditAction string,
) (WorkerDispatch, policy.PendingApproval, policy.Level, error) {
	eff := req.Initiator.Effective()
	if !eff.Valid() {
		return WorkerDispatch{}, policy.PendingApproval{}, "", fmt.Errorf("%w: invalid initiator %q", ErrInvalidArgument, req.Initiator)
	}
	if eff == policy.InitiatorMemoryTidy {
		o.recordAudit(ctx, req.BotID, req.SessionID, eff, auditAction, "", "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": req.Prompt.DispatchID, "reason": "memory_tidy_tools_forbidden",
		})
		return WorkerDispatch{}, policy.PendingApproval{}, "", fmt.Errorf(
			"%w: memory_tidy forbids worker approval actions", ErrUIActionDenied,
		)
	}
	disp, err := o.verifyBotOwnsDispatch(ctx, req.BotID, req.Prompt.DispatchID)
	if err != nil {
		return WorkerDispatch{}, policy.PendingApproval{}, "", err
	}
	allowed, err := o.botAllowsWorkerApprovals(ctx, req.BotID)
	if err != nil {
		return WorkerDispatch{}, policy.PendingApproval{}, "", err
	}
	if !allowed {
		o.recordAudit(ctx, req.BotID, req.SessionID, req.Initiator, auditAction, "", "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID, "reason": "setting_disabled",
		})
		return WorkerDispatch{}, policy.PendingApproval{}, "", ErrWorkerApprovalsDisabled
	}
	if req.Prompt.IsHumanQuestion {
		o.recordAudit(ctx, req.BotID, req.SessionID, req.Initiator, auditAction, "", "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID, "reason": "human_question",
		})
		return WorkerDispatch{}, policy.PendingApproval{}, "", ErrHumanApprovalRequired
	}
	pending, ok := o.policy.GetApproval(req.Prompt.ApprovalID)
	if !ok {
		return WorkerDispatch{}, policy.PendingApproval{}, "", fmt.Errorf("%w: %s", policy.ErrApprovalNotFound, req.Prompt.ApprovalID)
	}
	if (pending.BotID != "" && pending.BotID != req.BotID) || (pending.RunID != "" && pending.RunID != disp.RunID) {
		o.recordAudit(ctx, req.BotID, req.SessionID, req.Initiator, auditAction, "", "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID, "reason": "approval_not_owned",
		})
		return WorkerDispatch{}, policy.PendingApproval{}, "", ErrWorkerNotOwnedByBot
	}
	pendingLvl, pLvlErr := policy.RequiredLevel(pending.Action)
	if pending.RequiredLevel == policy.LevelL3 || pLvlErr != nil || pendingLvl == policy.LevelL3 {
		o.recordAudit(ctx, req.BotID, req.SessionID, eff, auditAction, string(policy.LevelL3), "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID,
			"action": pending.Action, "reason": "pending_l3_requires_human",
		})
		return WorkerDispatch{}, policy.PendingApproval{}, "", ErrHumanApprovalRequired
	}
	if eff == policy.InitiatorLookAround && (pendingLvl.Exceeds(policy.LevelL0) || pending.RequiredLevel.Exceeds(policy.LevelL0)) {
		o.recordAudit(ctx, req.BotID, req.SessionID, eff, auditAction, string(pendingLvl), "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID,
			"action": pending.Action, "reason": "look_around_read_only",
		})
		return WorkerDispatch{}, policy.PendingApproval{}, "", fmt.Errorf(
			"%w: look_around forbids approving %s worker action", ErrUIActionDenied, pendingLvl,
		)
	}
	if req.Prompt.Action != "" && req.Prompt.Action != pending.Action {
		o.recordAudit(ctx, req.BotID, req.SessionID, req.Initiator, auditAction, string(pendingLvl), "deny", map[string]any{
			"approval_id": req.Prompt.ApprovalID, "dispatch_id": disp.DispatchID,
			"prompt_action": req.Prompt.Action, "pending_action": pending.Action, "reason": "action_mismatch",
		})
		return WorkerDispatch{}, policy.PendingApproval{}, "", fmt.Errorf(
			"%w: prompt action %q does not match pending approval action %q",
			ErrInvalidArgument, req.Prompt.Action, pending.Action,
		)
	}
	return disp, pending, pendingLvl, nil
}

func (o *Orchestrator) verifyBotOwnsDispatch(ctx context.Context, botID, dispatchID string) (WorkerDispatch, error) {
	disp, err := o.WorkerShow(ctx, dispatchID)
	if err != nil {
		return WorkerDispatch{}, err
	}
	if disp.BotID != botID {
		return WorkerDispatch{}, fmt.Errorf("%w: dispatch=%s owner=%s caller=%s", ErrWorkerNotOwnedByBot, disp.DispatchID, disp.BotID, botID)
	}
	return disp, nil
}

func (o *Orchestrator) botAllowsWorkerApprovals(ctx context.Context, botID string) (bool, error) {
	var allowInt int
	err := o.db.QueryRowContext(ctx, `SELECT allow_worker_approvals FROM bots WHERE id = ?`, botID).Scan(&allowInt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return allowInt == 1, nil
}

func (o *Orchestrator) recordAudit(
	ctx context.Context,
	botID, sessionID string,
	initiator policy.InitiatorKind,
	action, riskLevel, decision string,
	detail map[string]any,
) {
	insertAuditEvent(ctx, o.db, o.nowFn, botID, sessionID, initiator, action, riskLevel, decision, detail)
}

func insertAuditEvent(
	ctx context.Context,
	db *sql.DB,
	nowFn func() time.Time,
	botID, sessionID string,
	initiator policy.InitiatorKind,
	action, riskLevel, decision string,
	detail map[string]any,
) {
	if db == nil {
		return
	}
	effInit := initiator.Effective()
	if !effInit.Valid() {
		effInit = policy.InitiatorPerson
	}
	raw, _ := json.Marshal(detail)
	var botArg any
	if strings.TrimSpace(botID) != "" {
		botArg = botID
	}
	_, _ = db.ExecContext(ctx, `
		INSERT INTO bot_audit_events (
			bot_id, session_id, initiator_kind, action, risk_level, decision, detail_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		botArg, sessionID, string(effInit), action, riskLevel, decision,
		string(raw), nowFn().UTC().Format(tsFormat),
	)
}

func validateApprovalDecisionReq(req WorkerApprovalDecisionRequest) error {
	if strings.TrimSpace(req.BotID) == "" ||
		strings.TrimSpace(req.Prompt.DispatchID) == "" ||
		strings.TrimSpace(req.Prompt.ApprovalID) == "" ||
		strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("%w: bot_id, dispatch_id, approval_id, and reason are required", ErrInvalidArgument)
	}
	return nil
}
