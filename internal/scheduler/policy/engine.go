package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultGrantTTL is the default approval grant lifetime when not specified.
const DefaultGrantTTL = 30 * time.Minute

// Stateful policy engine sentinel errors.
var (
	ErrInvalidEngineConfig = errors.New("policy: invalid engine configuration")
	ErrApprovalNotFound    = errors.New("policy: approval request not found")
	ErrApprovalAlreadyDone = errors.New("policy: approval request already resolved")
	ErrGrantNotFound       = errors.New("policy: approval grant not found")
	ErrEmptyActor          = errors.New("policy: actor identity is required")
)

// ProjectL2Mode defines how a project governs L2 actions when no explicit grant
// is held. L3 actions are NEVER auto-allowed regardless of project mode.
type ProjectL2Mode string

const (
	// ProjectL2RequireApproval requires explicit human approval for L2 actions.
	ProjectL2RequireApproval ProjectL2Mode = "require_approval"
	// ProjectL2AllowListed auto-allows only explicitly allowlisted L2 actions
	// when all worktree, Git, and budget guards pass.
	ProjectL2AllowListed ProjectL2Mode = "allow_listed"
	// ProjectL2Deny hard-denies L2 actions at the project level.
	ProjectL2Deny ProjectL2Mode = "deny"
)

// ProjectPolicy configures per-project L2 automation rules and cost ceiling.
type ProjectPolicy struct {
	ProjectID        string        `json:"project_id,omitempty"`
	L2Mode           ProjectL2Mode `json:"l2_mode,omitempty"`
	AllowedL2Actions []ActionKind  `json:"allowed_l2_actions,omitempty"`
	MaxCostUSDBudget float64       `json:"max_cost_usd_budget,omitempty"`
}

// Validate checks ProjectPolicy invariants, ensuring L3 actions can never be
// allowlisted and cost limits fail closed on NaN/Inf/negative values.
func (p ProjectPolicy) Validate() error {
	mode := p.L2Mode
	if mode == "" {
		mode = ProjectL2RequireApproval
	}
	switch mode {
	case ProjectL2RequireApproval, ProjectL2AllowListed, ProjectL2Deny:
	default:
		return fmt.Errorf("%w: unsupported project L2 mode %q", ErrInvalidEngineConfig, mode)
	}
	if isInvalidCost(p.MaxCostUSDBudget) {
		return fmt.Errorf("%w: invalid project budget %v", ErrInvalidEngineConfig, p.MaxCostUSDBudget)
	}
	for _, a := range p.AllowedL2Actions {
		lvl, err := RequiredLevel(a)
		if err != nil || lvl != LevelL2 {
			return fmt.Errorf("%w: action %q is not an L2 action", ErrInvalidEngineConfig, a)
		}
	}
	return nil
}

// EngineConfig configures the stateful L0-L3 policy & approval store Engine.
type EngineConfig struct {
	Policy          PolicyConfig
	Project         ProjectPolicy
	DefaultGrantTTL time.Duration
	Now             func() time.Time
}

// DefaultEngineConfig returns a hardened default stateful EngineConfig.
func DefaultEngineConfig() EngineConfig {
	return EngineConfig{
		Policy:          DefaultPolicyConfig(),
		Project:         ProjectPolicy{L2Mode: ProjectL2RequireApproval},
		DefaultGrantTTL: DefaultGrantTTL,
	}
}

// ApprovalStatus represents the lifecycle state of a queued approval request.
type ApprovalStatus string

const (
	ApprovalPending     ApprovalStatus = "pending"
	ApprovalApproved    ApprovalStatus = "approved"
	ApprovalDenied      ApprovalStatus = "denied"
	ApprovalHandled     ApprovalStatus = "handled"
	ApprovalRevoked     ApprovalStatus = "revoked"
	ApprovalInvalidated ApprovalStatus = "invalidated"
)

// ApprovalPreview carries human-readable command and diff context for review.
type ApprovalPreview struct {
	Summary        string `json:"summary,omitempty"`
	CommandPreview string `json:"command_preview,omitempty"`
	DiffPreview    string `json:"diff_preview,omitempty"`
}

// PendingApproval is an auditable approval request tracked by Engine.
type PendingApproval struct {
	RequestID           string               `json:"request_id"`
	RunID               string               `json:"run_id"`
	StepID              string               `json:"step_id"`
	BotID               string               `json:"bot_id,omitempty"`
	Initiator           InitiatorKind        `json:"initiator,omitempty"`
	Action              ActionKind           `json:"action"`
	RequiredLevel       Level                `json:"required_level"`
	WorktreeRoot        string               `json:"worktree_root"`
	TargetPaths         []string             `json:"target_paths,omitempty"`
	GitOp               *GitOpSpec           `json:"git_op,omitempty"`
	PlanDigest          string               `json:"plan_digest"`
	PlanMaxLevel        Level                `json:"plan_max_level"`
	CumulativeCostUSD   float64              `json:"cumulative_cost_usd,omitempty"`
	EstimatedCostUSD    float64              `json:"estimated_cost_usd,omitempty"`
	ReasonCode          string               `json:"reason_code"`
	Reason              string               `json:"reason"`
	InvalidationReasons []InvalidationReason `json:"invalidation_reasons,omitempty"`
	Preview             ApprovalPreview      `json:"preview,omitempty"`
	Status              ApprovalStatus       `json:"status"`
	CreatedAt           time.Time            `json:"created_at"`
	DecidedAt           time.Time            `json:"decided_at,omitempty"`
	DecidedBy           string               `json:"decided_by,omitempty"`
	DecisionScope       ApprovalScope        `json:"decision_scope,omitempty"`
	DecisionNote        string               `json:"decision_note,omitempty"`
	GrantID             string               `json:"grant_id,omitempty"`
}

// ApproveOptions configures how a human approves a PendingApproval.
type ApproveOptions struct {
	ApprovedBy       string
	Scope            ApprovalScope
	BotID            string
	TTL              time.Duration
	MaxCostUSDBudget float64
	SingleUse        bool
	AllowedActions   []ActionKind
	Note             string
}

// GrantInvalidationRecord captures why a cached grant was strictly invalidated.
type GrantInvalidationRecord struct {
	GrantID       string               `json:"grant_id"`
	RunID         string               `json:"run_id"`
	RequestID     string               `json:"request_id,omitempty"`
	Reasons       []InvalidationReason `json:"reasons"`
	InvalidatedAt time.Time            `json:"invalidated_at"`
}

// AuditRecord records one immutable policy or approval lifecycle event.
type AuditRecord struct {
	Sequence            int64                `json:"sequence"`
	Timestamp           time.Time            `json:"timestamp"`
	Kind                string               `json:"kind"`
	RequestID           string               `json:"request_id,omitempty"`
	RunID               string               `json:"run_id,omitempty"`
	GrantID             string               `json:"grant_id,omitempty"`
	Initiator           InitiatorKind        `json:"initiator,omitempty"`
	Scope               ApprovalScope        `json:"scope,omitempty"`
	Action              ActionKind           `json:"action,omitempty"`
	Level               Level                `json:"level,omitempty"`
	Outcome             DecisionOutcome      `json:"outcome,omitempty"`
	Actor               string               `json:"actor,omitempty"`
	ReasonCode          string               `json:"reason_code,omitempty"`
	Reason              string               `json:"reason,omitempty"`
	InvalidationReasons []InvalidationReason `json:"invalidation_reasons,omitempty"`
}

// Engine is the stateful, concurrency-safe L0-L3 policy evaluator and approval
// grant store implementing Evaluator.
type Engine struct {
	cfg EngineConfig
	now func() time.Time

	mu            sync.RWMutex
	pending       map[string]*PendingApproval
	grants        map[string]*ApprovalGrant
	invalidations []GrantInvalidationRecord
	audit         []AuditRecord
	nextGrantSeq  int64
	nextAuditSeq  int64
}

var _ Evaluator = (*Engine)(nil)

// NewEngine validates cfg and initializes a stateful L0-L3 Engine.
func NewEngine(cfg EngineConfig) (*Engine, error) {
	if cfg.Policy.AutoAllowCeiling == "" && cfg.Policy.GitGuard.DefaultBranch == "" {
		denyUnattendedL3 := cfg.Policy.DenyUnattendedL3
		cfg.Policy = DefaultPolicyConfig()
		cfg.Policy.DenyUnattendedL3 = denyUnattendedL3
	}
	if err := cfg.Policy.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidEngineConfig, err)
	}
	if cfg.Project.L2Mode == "" {
		cfg.Project.L2Mode = ProjectL2RequireApproval
	}
	if err := cfg.Project.Validate(); err != nil {
		return nil, err
	}
	if cfg.DefaultGrantTTL < 0 {
		return nil, fmt.Errorf("%w: negative default grant TTL", ErrInvalidEngineConfig)
	}
	if cfg.DefaultGrantTTL == 0 {
		cfg.DefaultGrantTTL = DefaultGrantTTL
	}
	clock := cfg.Now
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &Engine{
		cfg:     cfg,
		now:     clock,
		pending: make(map[string]*PendingApproval),
		grants:  make(map[string]*ApprovalGrant),
	}, nil
}

// Evaluate implements Evaluator using stateful cached grant tracking, strict
// 3-condition reuse invalidation, project-level L2 policy, and mandatory L3
// human approval.
func (e *Engine) Evaluate(ctx context.Context, req ActionRequest, grant *ApprovalGrant) (PolicyDecision, error) {
	return e.EvaluateWithPreview(ctx, req, grant, ApprovalPreview{})
}

// EvaluateWithPreview evaluates req and attaches human-readable preview data
// when the action requires approval.
func (e *Engine) EvaluateWithPreview(
	ctx context.Context, req ActionRequest, grant *ApprovalGrant, preview ApprovalPreview,
) (PolicyDecision, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return PolicyDecision{}, err
		}
	}
	if strings.TrimSpace(req.RequestID) == "" || strings.TrimSpace(req.RunID) == "" ||
		strings.TrimSpace(req.WorktreeRoot) == "" {
		return PolicyDecision{}, ErrInvalidRequest
	}

	ts := e.now()
	if ts.IsZero() {
		ts = req.RequestedAt
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	baseDec, err := EvaluateAction(e.cfg.Policy, req, nil, ts)
	if err != nil {
		return PolicyDecision{}, err
	}
	if baseDec.Outcome == DecisionDeny {
		if slices.Contains(baseDec.InvalidationReasons, InvalidatePathEscapesWorktree) {
			e.invalidateRunGrantsLocked(req.RunID, req.BotID, req.RequestID, []InvalidationReason{InvalidatePathEscapesWorktree}, ts)
		}
		e.recordEvalDecisionLocked(req, "", preview, baseDec, ts)
		return baseDec, nil
	}

	reqLevel := baseDec.RequiredLevel
	initiator := req.Initiator.Effective()

	if existing, ok := e.pending[req.RequestID]; ok {
		switch existing.Status {
		case ApprovalDenied:
			dec := PolicyDecision{
				Outcome:       DecisionDeny,
				RequiredLevel: reqLevel,
				ReasonCode:    "approval_denied",
				Reason:        "approval request was previously denied",
				DecidedAt:     ts,
			}
			e.recordEvalDecisionLocked(req, "", preview, dec, ts)
			return dec, nil
		case ApprovalHandled:
			dec := PolicyDecision{
				Outcome:       DecisionDeny,
				RequiredLevel: reqLevel,
				ReasonCode:    "approval_handled",
				Reason:        "approval request was already handled out of band",
				DecidedAt:     ts,
			}
			e.recordEvalDecisionLocked(req, "", preview, dec, ts)
			return dec, nil
		}
	}

	if grant != nil {
		if vErr := grant.Validate(); vErr != nil {
			code := "invalid_grant"
			if initiator.IsUnattended() && reqLevel == LevelL3 {
				code = "unattended_l3_blocked"
			}
			dec := PolicyDecision{
				Outcome:       DecisionRequireApproval,
				RequiredLevel: reqLevel,
				ReasonCode:    code,
				Reason:        vErr.Error(),
				DecidedAt:     ts,
			}
			e.recordEvalDecisionLocked(req, grant.GrantID, preview, dec, ts)
			return dec, nil
		}
		stored, ok := e.grants[grant.GrantID]
		if !ok {
			cp := cloneGrant(*grant)
			e.grants[cp.GrantID] = &cp
			stored = &cp
		}
		effective := *stored
		dec, evalErr := EvaluateAction(e.cfg.Policy, req, &effective, ts)
		if evalErr != nil {
			return PolicyDecision{}, evalErr
		}
		if e.exceedsBudgetForGrant(req, effective) {
			dec = PolicyDecision{
				Outcome:             DecisionRequireApproval,
				RequiredLevel:       reqLevel,
				ReasonCode:          "grant_invalidated",
				Reason:              "budget threshold exceeded; approval grant invalidated",
				InvalidationReasons: mergeReasons(dec.InvalidationReasons, []InvalidationReason{InvalidateBudgetExceeded}),
				DecidedAt:           ts,
			}
		}
		if dec.Outcome == DecisionAllow {
			stored.UsedCount++
			e.recordEvalDecisionLocked(req, dec.MatchedGrantID, preview, dec, ts)
			return dec, nil
		}
		if hasMandatoryInvalidation(dec.InvalidationReasons) {
			e.invalidateSingleGrantLocked(effective.GrantID, req.RunID, req.RequestID, dec.InvalidationReasons, ts)
		}
		e.recordEvalDecisionLocked(req, effective.GrantID, preview, dec, ts)
		return dec, nil
	}

	var triggeredReasons []InvalidationReason
	var matched *ApprovalGrant
	grantIDs := e.sortedGrantIDsLocked()
	for _, gid := range grantIDs {
		g := e.grants[gid]
		if g.Revoked {
			continue
		}
		if g.Scope == ApprovalScopeAllowBot && g.BotID != "" {
			if g.BotID != req.BotID {
				continue
			}
		} else if g.RunID != req.RunID {
			continue
		}
		valid, reasons := CheckGrantReuse(*g, req, ts)
		if e.exceedsBudgetForGrant(req, *g) {
			valid = false
			reasons = mergeReasons(reasons, []InvalidationReason{InvalidateBudgetExceeded})
		}
		if !valid {
			if hasMandatoryInvalidation(reasons) {
				e.invalidateSingleGrantLocked(g.GrantID, req.RunID, req.RequestID, reasons, ts)
				triggeredReasons = mergeReasons(triggeredReasons, reasons)
			}
			continue
		}
		if matched == nil {
			matched = g
		}
	}

	if len(triggeredReasons) > 0 {
		code := "grant_invalidated"
		reason := "cached approval grant invalidated; human re-approval required"
		if initiator.IsUnattended() && reqLevel == LevelL3 {
			code = "unattended_l3_blocked"
			reason = "unattended L3 action requires explicit single-use human approval for this request"
		}
		dec := PolicyDecision{
			Outcome:             DecisionRequireApproval,
			RequiredLevel:       reqLevel,
			ReasonCode:          code,
			Reason:              reason,
			InvalidationReasons: triggeredReasons,
			DecidedAt:           ts,
		}
		e.recordEvalDecisionLocked(req, "", preview, dec, ts)
		return dec, nil
	}

	if matched != nil {
		matched.UsedCount++
		dec := PolicyDecision{
			Outcome:        DecisionAllow,
			RequiredLevel:  reqLevel,
			ReasonCode:     "grant_approved",
			Reason:         "approved by cached valid grant",
			MatchedGrantID: matched.GrantID,
			DecidedAt:      ts,
		}
		e.recordEvalDecisionLocked(req, matched.GrantID, preview, dec, ts)
		return dec, nil
	}

	if req.CurrentBudgetExceeded || isInvalidCost(req.CumulativeCostUSD) ||
		isInvalidCost(req.EstimatedCostUSD) || e.exceedsProjectBudget(req) {
		dec := PolicyDecision{
			Outcome:             DecisionRequireApproval,
			RequiredLevel:       reqLevel,
			ReasonCode:          "budget_exceeded",
			Reason:              "budget threshold exceeded or non-finite cost; human approval required",
			InvalidationReasons: []InvalidationReason{InvalidateBudgetExceeded},
			DecidedAt:           ts,
		}
		e.recordEvalDecisionLocked(req, "", preview, dec, ts)
		return dec, nil
	}

	if !reqLevel.Exceeds(e.cfg.Policy.AutoAllowCeiling) {
		dec := PolicyDecision{
			Outcome:       DecisionAllow,
			RequiredLevel: reqLevel,
			ReasonCode:    "auto_allow_within_ceiling",
			Reason:        "action within L0-L1 auto-allow ceiling inside worktree",
			DecidedAt:     ts,
		}
		e.recordEvalDecisionLocked(req, "", preview, dec, ts)
		return dec, nil
	}

	if reqLevel == LevelL2 {
		switch e.cfg.Project.L2Mode {
		case ProjectL2AllowListed:
			if containsAction(e.cfg.Project.AllowedL2Actions, req.Action) {
				dec := PolicyDecision{
					Outcome:       DecisionAllow,
					RequiredLevel: reqLevel,
					ReasonCode:    "project_policy_l2_allowed",
					Reason:        "L2 action allowlisted by project policy",
					DecidedAt:     ts,
				}
				e.recordEvalDecisionLocked(req, "", preview, dec, ts)
				return dec, nil
			}
		case ProjectL2Deny:
			dec := PolicyDecision{
				Outcome:       DecisionDeny,
				RequiredLevel: reqLevel,
				ReasonCode:    "project_policy_l2_denied",
				Reason:        "L2 actions are denied by project policy",
				DecidedAt:     ts,
			}
			e.recordEvalDecisionLocked(req, "", preview, dec, ts)
			return dec, nil
		}
	}

	reason := "action requires explicit human approval"
	reasonCode := "approval_required"
	if reqLevel == LevelL3 {
		if initiator.IsUnattended() {
			reason = "unattended L3 action requires explicit single-use human approval for this request"
			reasonCode = "unattended_l3_blocked"
		} else {
			reason = "L3 high-risk action requires mandatory single-use human approval"
			reasonCode = "l3_mandatory_human_approval"
		}
	}
	dec := PolicyDecision{
		Outcome:       DecisionRequireApproval,
		RequiredLevel: reqLevel,
		ReasonCode:    reasonCode,
		Reason:        reason,
		DecidedAt:     ts,
	}
	e.recordEvalDecisionLocked(req, "", preview, dec, ts)
	return dec, nil
}

func (e *Engine) recordEvalDecisionLocked(
	req ActionRequest, grantID string, preview ApprovalPreview, dec PolicyDecision, ts time.Time,
) {
	if dec.Outcome == DecisionRequireApproval {
		e.enqueuePendingLocked(req, preview, dec, ts)
	}
	e.appendAuditLocked(AuditRecord{
		Timestamp:           ts,
		Kind:                "evaluate",
		RequestID:           req.RequestID,
		RunID:               req.RunID,
		GrantID:             grantID,
		Initiator:           req.Initiator.Effective(),
		Action:              req.Action,
		Level:               dec.RequiredLevel,
		Outcome:             dec.Outcome,
		ReasonCode:          dec.ReasonCode,
		Reason:              dec.Reason,
		InvalidationReasons: cloneReasons(dec.InvalidationReasons),
	})
}

// Approve resolves a pending approval request, mints and caches a validated
// ApprovalGrant (forcing SingleUse=true for L3), and returns the issued grant.
func (e *Engine) Approve(requestID string, opts ApproveOptions) (ApprovalGrant, error) {
	actor := strings.TrimSpace(opts.ApprovedBy)
	if actor == "" {
		return ApprovalGrant{}, ErrEmptyActor
	}
	if isInvalidCost(opts.MaxCostUSDBudget) {
		return ApprovalGrant{}, ErrInvalidGrant
	}
	ttl := opts.TTL
	if ttl < 0 {
		return ApprovalGrant{}, ErrInvalidGrant
	}
	if ttl == 0 {
		ttl = e.cfg.DefaultGrantTTL
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	req, ok := e.pending[requestID]
	if !ok {
		return ApprovalGrant{}, fmt.Errorf("%w: %s", ErrApprovalNotFound, requestID)
	}
	if req.Status != ApprovalPending {
		return ApprovalGrant{}, fmt.Errorf("%w: %s (%s)", ErrApprovalAlreadyDone, requestID, req.Status)
	}

	ts := e.now()
	e.nextGrantSeq++
	grantID := fmt.Sprintf("grant-%04d", e.nextGrantSeq)

	planDigest := strings.TrimSpace(req.PlanDigest)
	if planDigest == "" {
		planDigest = "req:" + req.RequestID
	}
	planMax := req.PlanMaxLevel
	if !planMax.Valid() || req.RequiredLevel.Exceeds(planMax) {
		planMax = req.RequiredLevel
	}

	singleUse := opts.SingleUse
	scope := opts.Scope
	if scope != "" && !scope.GrantsAllow() {
		return ApprovalGrant{}, ErrInvalidGrant
	}
	if scope == ApprovalScopeAllowOnce {
		singleUse = true
	}
	allowed := append([]ActionKind(nil), opts.AllowedActions...)
	if req.RequiredLevel == LevelL3 {
		if scope == ApprovalScopeAllowBot || scope == ApprovalScopeAllowSession {
			return ApprovalGrant{}, ErrInvalidGrant
		}
		singleUse = true
		if scope == "" {
			scope = ApprovalScopeAllowOnce
		}
		if len(allowed) == 0 {
			allowed = []ActionKind{req.Action}
		}
	}
	if scope == "" {
		if singleUse {
			scope = ApprovalScopeAllowOnce
		} else {
			scope = ApprovalScopeAllowSession
		}
	}
	boundReqID := ""
	if scope == ApprovalScopeAllowOnce {
		boundReqID = req.RequestID
	}
	botID := strings.TrimSpace(opts.BotID)
	if botID == "" {
		botID = req.BotID
	}

	budget := opts.MaxCostUSDBudget
	if budget == 0 && e.cfg.Project.MaxCostUSDBudget > 0 {
		budget = e.cfg.Project.MaxCostUSDBudget
	}

	grant := ApprovalGrant{
		GrantID:          grantID,
		RunID:            req.RunID,
		RequestID:        boundReqID,
		BotID:            botID,
		Scope:            scope,
		ApprovedBy:       actor,
		GrantedLevel:     req.RequiredLevel,
		WorktreeRoot:     req.WorktreeRoot,
		AllowedActions:   allowed,
		PlanDigest:       planDigest,
		PlanMaxLevel:     planMax,
		MaxCostUSDBudget: budget,
		IssuedAt:         ts,
		ExpiresAt:        ts.Add(ttl),
		SingleUse:        singleUse,
	}
	if err := grant.Validate(); err != nil {
		return ApprovalGrant{}, err
	}

	cp := cloneGrant(grant)
	e.grants[grant.GrantID] = &cp
	req.Status = ApprovalApproved
	req.DecidedAt = ts
	req.DecidedBy = actor
	req.DecisionScope = scope
	req.DecisionNote = strings.TrimSpace(opts.Note)
	req.GrantID = grant.GrantID

	e.appendAuditLocked(AuditRecord{
		Timestamp:  ts,
		Kind:       "approve",
		RequestID:  req.RequestID,
		RunID:      req.RunID,
		GrantID:    grant.GrantID,
		Initiator:  req.Initiator.Effective(),
		Scope:      scope,
		Action:     req.Action,
		Level:      req.RequiredLevel,
		Outcome:    DecisionAllow,
		Actor:      actor,
		ReasonCode: "human_approved",
		Reason:     req.DecisionNote,
	})
	return cloneGrant(grant), nil
}

// Deny rejects a pending approval request and records an audit trail entry.
func (e *Engine) Deny(requestID, deniedBy, reason string) error {
	actor := strings.TrimSpace(deniedBy)
	if actor == "" {
		return ErrEmptyActor
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	req, ok := e.pending[requestID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrApprovalNotFound, requestID)
	}
	if req.Status != ApprovalPending {
		return fmt.Errorf("%w: %s (%s)", ErrApprovalAlreadyDone, requestID, req.Status)
	}

	ts := e.now()
	req.Status = ApprovalDenied
	req.DecidedAt = ts
	req.DecidedBy = actor
	req.DecisionScope = ApprovalScopeDeny
	req.DecisionNote = strings.TrimSpace(reason)

	e.appendAuditLocked(AuditRecord{
		Timestamp:  ts,
		Kind:       "deny",
		RequestID:  req.RequestID,
		RunID:      req.RunID,
		Initiator:  req.Initiator.Effective(),
		Scope:      ApprovalScopeDeny,
		Action:     req.Action,
		Level:      req.RequiredLevel,
		Outcome:    DecisionDeny,
		Actor:      actor,
		ReasonCode: "human_denied",
		Reason:     req.DecisionNote,
	})
	return nil
}

// MarkHandled resolves a pending approval request as handled out of band
// without minting an allow grant.
func (e *Engine) MarkHandled(requestID, handledBy, note string) error {
	actor := strings.TrimSpace(handledBy)
	if actor == "" {
		return ErrEmptyActor
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	req, ok := e.pending[requestID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrApprovalNotFound, requestID)
	}
	if req.Status != ApprovalPending {
		return fmt.Errorf("%w: %s (%s)", ErrApprovalAlreadyDone, requestID, req.Status)
	}

	ts := e.now()
	req.Status = ApprovalHandled
	req.DecidedAt = ts
	req.DecidedBy = actor
	req.DecisionScope = ApprovalScopeHandled
	req.DecisionNote = strings.TrimSpace(note)

	e.appendAuditLocked(AuditRecord{
		Timestamp:  ts,
		Kind:       "handled",
		RequestID:  req.RequestID,
		RunID:      req.RunID,
		Initiator:  req.Initiator.Effective(),
		Scope:      ApprovalScopeHandled,
		Action:     req.Action,
		Level:      req.RequiredLevel,
		Outcome:    DecisionDeny,
		Actor:      actor,
		ReasonCode: "human_handled",
		Reason:     req.DecisionNote,
	})
	return nil
}

// RevokeGrant immediately revokes an active cached grant so it can never be reused.
func (e *Engine) RevokeGrant(grantID, revokedBy, reason string) error {
	actor := strings.TrimSpace(revokedBy)
	if actor == "" {
		return ErrEmptyActor
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	g, ok := e.grants[grantID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrGrantNotFound, grantID)
	}
	ts := e.now()
	g.Revoked = true
	e.invalidations = append(e.invalidations, GrantInvalidationRecord{
		GrantID:       g.GrantID,
		RunID:         g.RunID,
		Reasons:       []InvalidationReason{InvalidateGrantRevoked},
		InvalidatedAt: ts,
	})
	e.appendAuditLocked(AuditRecord{
		Timestamp:           ts,
		Kind:                "revoke",
		RunID:               g.RunID,
		GrantID:             g.GrantID,
		Level:               g.GrantedLevel,
		Outcome:             DecisionDeny,
		Actor:               actor,
		ReasonCode:          string(InvalidateGrantRevoked),
		Reason:              strings.TrimSpace(reason),
		InvalidationReasons: []InvalidationReason{InvalidateGrantRevoked},
	})
	return nil
}

// RegisterGrant validates and inserts an externally created grant into the cache.
func (e *Engine) RegisterGrant(grant ApprovalGrant) error {
	if err := grant.Validate(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := cloneGrant(grant)
	e.grants[cp.GrantID] = &cp
	return nil
}

// PendingApprovals returns all currently pending approval requests ordered by
// creation time (oldest first).
func (e *Engine) PendingApprovals() []PendingApproval {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []PendingApproval
	for _, p := range e.pending {
		if p.Status == ApprovalPending {
			out = append(out, clonePending(*p))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].RequestID < out[j].RequestID
	})
	return out
}

// GetApproval returns a snapshot of an approval record by RequestID.
func (e *Engine) GetApproval(requestID string) (PendingApproval, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	p, ok := e.pending[requestID]
	if !ok {
		return PendingApproval{}, false
	}
	return clonePending(*p), true
}

// ActiveGrants returns non-revoked, non-expired, non-exhausted grants. When
// runID is non-empty, results are filtered to that run.
func (e *Engine) ActiveGrants(runID string) []ApprovalGrant {
	ts := e.now()
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []ApprovalGrant
	for _, id := range e.sortedGrantIDsLocked() {
		g := e.grants[id]
		if runID != "" && g.RunID != runID {
			continue
		}
		if g.Revoked || !ts.Before(g.ExpiresAt) || (g.SingleUse && g.UsedCount > 0) {
			continue
		}
		out = append(out, cloneGrant(*g))
	}
	return out
}

// InvalidatedGrants returns grant invalidation history (optionally filtered by runID).
func (e *Engine) InvalidatedGrants(runID string) []GrantInvalidationRecord {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []GrantInvalidationRecord
	for _, rec := range e.invalidations {
		if runID != "" && rec.RunID != runID {
			continue
		}
		cp := rec
		cp.Reasons = cloneReasons(rec.Reasons)
		out = append(out, cp)
	}
	return out
}

// AuditLog returns a deep copy of all policy and approval audit records.
func (e *Engine) AuditLog() []AuditRecord {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]AuditRecord, len(e.audit))
	for i, r := range e.audit {
		cp := r
		cp.InvalidationReasons = cloneReasons(r.InvalidationReasons)
		out[i] = cp
	}
	return out
}

func (e *Engine) exceedsBudgetForGrant(req ActionRequest, g ApprovalGrant) bool {
	if isInvalidCost(req.CumulativeCostUSD) || isInvalidCost(req.EstimatedCostUSD) ||
		isInvalidCost(req.CumulativeCostUSD+req.EstimatedCostUSD) ||
		isInvalidCost(g.MaxCostUSDBudget) {
		return true
	}
	if g.MaxCostUSDBudget > 0 {
		return req.CumulativeCostUSD+req.EstimatedCostUSD > g.MaxCostUSDBudget
	}
	return e.exceedsProjectBudget(req)
}

func (e *Engine) exceedsProjectBudget(req ActionRequest) bool {
	if isInvalidCost(req.CumulativeCostUSD) || isInvalidCost(req.EstimatedCostUSD) ||
		isInvalidCost(req.CumulativeCostUSD+req.EstimatedCostUSD) {
		return true
	}
	if e.cfg.Project.MaxCostUSDBudget > 0 &&
		req.CumulativeCostUSD+req.EstimatedCostUSD > e.cfg.Project.MaxCostUSDBudget {
		return true
	}
	return false
}

func (e *Engine) invalidateRunGrantsLocked(
	runID, botID, requestID string, reasons []InvalidationReason, ts time.Time,
) {
	for _, gid := range e.sortedGrantIDsLocked() {
		g := e.grants[gid]
		if g.Revoked {
			continue
		}
		matchesBot := botID != "" && g.Scope == ApprovalScopeAllowBot && g.BotID == botID
		if g.RunID != runID && !matchesBot {
			continue
		}
		e.invalidateSingleGrantLocked(gid, runID, requestID, reasons, ts)
	}
}

func (e *Engine) invalidateSingleGrantLocked(
	grantID, runID, requestID string, reasons []InvalidationReason, ts time.Time,
) {
	if g, ok := e.grants[grantID]; ok && !g.Revoked {
		g.Revoked = true
	}
	rec := GrantInvalidationRecord{
		GrantID:       grantID,
		RunID:         runID,
		RequestID:     requestID,
		Reasons:       cloneReasons(reasons),
		InvalidatedAt: ts,
	}
	e.invalidations = append(e.invalidations, rec)
	e.appendAuditLocked(AuditRecord{
		Timestamp:           ts,
		Kind:                "grant_invalidated",
		RequestID:           requestID,
		RunID:               runID,
		GrantID:             grantID,
		Outcome:             DecisionRequireApproval,
		ReasonCode:          "grant_invalidated",
		Reason:              "cached grant strictly invalidated",
		InvalidationReasons: cloneReasons(reasons),
	})
}

func (e *Engine) enqueuePendingLocked(
	req ActionRequest, preview ApprovalPreview, dec PolicyDecision, ts time.Time,
) {
	if existing, ok := e.pending[req.RequestID]; ok {
		switch existing.Status {
		case ApprovalDenied, ApprovalHandled:
			return
		case ApprovalPending:
			existing.ReasonCode = dec.ReasonCode
			existing.Reason = dec.Reason
			existing.InvalidationReasons = mergeReasons(existing.InvalidationReasons, dec.InvalidationReasons)
			if preview.Summary != "" {
				existing.Preview.Summary = preview.Summary
			}
			if preview.CommandPreview != "" {
				existing.Preview.CommandPreview = preview.CommandPreview
			}
			if preview.DiffPreview != "" {
				existing.Preview.DiffPreview = preview.DiffPreview
			}
			return
		}
	}
	var gitCopy *GitOpSpec
	if req.GitOp != nil {
		cp := *req.GitOp
		cp.TargetPaths = append([]string(nil), req.GitOp.TargetPaths...)
		cp.RealTargetPaths = append([]string(nil), req.GitOp.RealTargetPaths...)
		cp.Refspecs = append([]string(nil), req.GitOp.Refspecs...)
		cp.RawArgs = append([]string(nil), req.GitOp.RawArgs...)
		gitCopy = &cp
	}
	e.pending[req.RequestID] = &PendingApproval{
		RequestID:           req.RequestID,
		RunID:               req.RunID,
		StepID:              req.StepID,
		BotID:               req.BotID,
		Initiator:           req.Initiator.Effective(),
		Action:              req.Action,
		RequiredLevel:       dec.RequiredLevel,
		WorktreeRoot:        req.WorktreeRoot,
		TargetPaths:         append([]string(nil), req.TargetPaths...),
		GitOp:               gitCopy,
		PlanDigest:          req.PlanDigest,
		PlanMaxLevel:        req.PlanMaxLevel,
		CumulativeCostUSD:   req.CumulativeCostUSD,
		EstimatedCostUSD:    req.EstimatedCostUSD,
		ReasonCode:          dec.ReasonCode,
		Reason:              dec.Reason,
		InvalidationReasons: cloneReasons(dec.InvalidationReasons),
		Preview:             preview,
		Status:              ApprovalPending,
		CreatedAt:           ts,
	}
}

func (e *Engine) appendAuditLocked(rec AuditRecord) {
	e.nextAuditSeq++
	rec.Sequence = e.nextAuditSeq
	e.audit = append(e.audit, rec)
}

func (e *Engine) sortedGrantIDsLocked() []string {
	ids := make([]string, 0, len(e.grants))
	for id := range e.grants {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func hasMandatoryInvalidation(reasons []InvalidationReason) bool {
	for _, r := range reasons {
		switch r {
		case InvalidatePlanEscalation, InvalidatePathEscapesWorktree, InvalidateBudgetExceeded:
			return true
		}
	}
	return false
}

func mergeReasons(a, b []InvalidationReason) []InvalidationReason {
	out := cloneReasons(a)
	for _, r := range b {
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

func cloneReasons(in []InvalidationReason) []InvalidationReason {
	if len(in) == 0 {
		return nil
	}
	out := make([]InvalidationReason, len(in))
	copy(out, in)
	return out
}

func cloneGrant(g ApprovalGrant) ApprovalGrant {
	cp := g
	if len(g.AllowedActions) > 0 {
		cp.AllowedActions = append([]ActionKind(nil), g.AllowedActions...)
	}
	return cp
}

func clonePending(p PendingApproval) PendingApproval {
	cp := p
	if len(p.TargetPaths) > 0 {
		cp.TargetPaths = append([]string(nil), p.TargetPaths...)
	}
	if len(p.InvalidationReasons) > 0 {
		cp.InvalidationReasons = cloneReasons(p.InvalidationReasons)
	}
	if p.GitOp != nil {
		g := *p.GitOp
		g.TargetPaths = append([]string(nil), p.GitOp.TargetPaths...)
		g.RealTargetPaths = append([]string(nil), p.GitOp.RealTargetPaths...)
		g.Refspecs = append([]string(nil), p.GitOp.Refspecs...)
		g.RawArgs = append([]string(nil), p.GitOp.RawArgs...)
		cp.GitOp = &g
	}
	return cp
}
