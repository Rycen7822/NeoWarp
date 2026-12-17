// Package policy freezes the NeoWarp scheduler permission, approval-reuse
// invalidation, and Git worktree safety guard contracts.
package policy

import (
	"context"
	"errors"
	"math"
	"path"
	"strings"
	"time"
)

// DefaultAutomationBranchPrefix is the default controlled branch prefix for
// automated agent pushes and branch creation.
const DefaultAutomationBranchPrefix = "neowarp/"

// Policy and Git worktree guard sentinel errors.
var (
	ErrInvalidLevel               = errors.New("policy: invalid permission level")
	ErrUnknownAction              = errors.New("policy: unknown action kind")
	ErrInvalidRequest             = errors.New("policy: invalid policy action request")
	ErrInvalidGrant               = errors.New("policy: invalid approval grant")
	ErrInvalidGuardConfig         = errors.New("policy: invalid git worktree guard config")
	ErrPathEscapesWorktree        = errors.New("policy: target path escapes worktree root")
	ErrForbiddenGitHooksPath      = errors.New("policy: editing .git/hooks is strictly blocked")
	ErrForbiddenGitConfigPath     = errors.New("policy: editing .git/config is strictly blocked")
	ErrForbiddenGitMetadataPath   = errors.New("policy: editing .git internal metadata is strictly blocked")
	ErrForbiddenGitConfigOverride = errors.New("policy: overriding dangerous git config via CLI args is blocked")
	ErrForcePushBlocked           = errors.New("policy: force push is strictly blocked")
	ErrProtectedBranchPushBlocked = errors.New("policy: direct push or delete on default/protected branch is blocked")
	ErrBranchPrefixRequired       = errors.New("policy: automated branch must use controlled automation prefix")
	ErrInvalidBranchName          = errors.New("policy: invalid git branch name")
)

// Level defines the 4-tier NeoWarp execution permission hierarchy (L0-L3).
type Level string

const (
	// LevelL0 permits read-only repository, file, git, and metrics inspection.
	LevelL0 Level = "L0"
	// LevelL1 permits isolated worktree edits and local test/build execution.
	LevelL1 Level = "L1"
	// LevelL2 permits network pull, non-protected automation branch push, and draft PRs.
	LevelL2 Level = "L2"
	// LevelL3 covers merge PR, default/protected branch push, force push, branch/asset
	// deletion, and paid external calls. Always requires explicit human approval.
	LevelL3 Level = "L3"
)

// Valid reports whether l is one of L0, L1, L2, or L3.
func (l Level) Valid() bool {
	switch l {
	case LevelL0, LevelL1, LevelL2, LevelL3:
		return true
	}
	return false
}

// Rank returns the ordinal risk rank (0..3), or -1 for invalid levels.
func (l Level) Rank() int {
	switch l {
	case LevelL0:
		return 0
	case LevelL1:
		return 1
	case LevelL2:
		return 2
	case LevelL3:
		return 3
	default:
		return -1
	}
}

// Exceeds reports whether l is strictly higher risk than other.
func (l Level) Exceeds(other Level) bool {
	return l.Rank() > other.Rank()
}

// RequiresExplicitApproval reports whether l always requires explicit human approval.
func (l Level) RequiresExplicitApproval() bool {
	return l == LevelL3
}

// ActionKind enumerates governed scheduler and agent actions across L0-L3.
type ActionKind string

const (
	// L0 read-only actions.
	ActionReadFile       ActionKind = "read_file"
	ActionGitInspect     ActionKind = "git_inspect"
	ActionSearchRepo     ActionKind = "search_repo"
	ActionInspectMetrics ActionKind = "inspect_metrics"

	// L1 isolated worktree edit & local test actions.
	ActionEditWorktreeFile ActionKind = "edit_worktree_file"
	ActionRunLocalTest     ActionKind = "run_local_test"
	ActionGitLocalCommit   ActionKind = "git_local_commit"
	ActionGitCreateBranch  ActionKind = "git_create_branch"

	// L2 network pull, non-protected branch push, and draft PR actions.
	ActionNetworkPull             ActionKind = "network_pull"
	ActionGitPushAutomationBranch ActionKind = "git_push_automation_branch"
	ActionCreateDraftPR           ActionKind = "create_draft_pr"
	ActionUpdateDraftPR           ActionKind = "update_draft_pr"
	ActionPostComment             ActionKind = "post_comment"

	// L3 high-risk destructive / default-branch / paid external actions.
	ActionMergePR             ActionKind = "merge_pr"
	ActionPushDefaultBranch   ActionKind = "push_default_branch"
	ActionPushProtectedBranch ActionKind = "push_protected_branch"
	ActionForcePush           ActionKind = "force_push"
	ActionDeleteBranch        ActionKind = "delete_branch"
	ActionDeleteExternalAsset ActionKind = "delete_external_asset"
	ActionPaidExternalCall    ActionKind = "paid_external_call"
)

// RequiredLevel maps an ActionKind to its minimum required permission level.
// Unknown actions fail closed to LevelL3 with ErrUnknownAction.
func RequiredLevel(action ActionKind) (Level, error) {
	switch action {
	case ActionReadFile, ActionGitInspect, ActionSearchRepo, ActionInspectMetrics:
		return LevelL0, nil
	case ActionEditWorktreeFile, ActionRunLocalTest, ActionGitLocalCommit, ActionGitCreateBranch:
		return LevelL1, nil
	case ActionNetworkPull, ActionGitPushAutomationBranch, ActionCreateDraftPR,
		ActionUpdateDraftPR, ActionPostComment:
		return LevelL2, nil
	case ActionMergePR, ActionPushDefaultBranch, ActionPushProtectedBranch,
		ActionForcePush, ActionDeleteBranch, ActionDeleteExternalAsset, ActionPaidExternalCall:
		return LevelL3, nil
	default:
		return LevelL3, ErrUnknownAction
	}
}

// DecisionOutcome is the result of evaluating a policy request.
type DecisionOutcome string

const (
	DecisionAllow           DecisionOutcome = "allow"
	DecisionRequireApproval DecisionOutcome = "require_approval"
	DecisionDeny            DecisionOutcome = "deny"
)

// InitiatorKind identifies what initiated a governed policy action.
// An empty InitiatorKind defaults to InitiatorPerson for backwards compatibility.
type InitiatorKind string

const (
	InitiatorPerson     InitiatorKind = "person"
	InitiatorSchedule   InitiatorKind = "schedule"
	InitiatorEvent      InitiatorKind = "event"
	InitiatorHandoff    InitiatorKind = "handoff"
	InitiatorLookAround InitiatorKind = "look_around"
	InitiatorMemoryTidy InitiatorKind = "memory_tidy"
)

// Effective resolves an empty InitiatorKind to InitiatorPerson.
func (k InitiatorKind) Effective() InitiatorKind {
	if k == "" {
		return InitiatorPerson
	}
	return k
}

// Valid reports whether k is one of the 6 supported concrete initiator kinds.
func (k InitiatorKind) Valid() bool {
	switch k {
	case InitiatorPerson, InitiatorSchedule, InitiatorEvent,
		InitiatorHandoff, InitiatorLookAround, InitiatorMemoryTidy:
		return true
	}
	return false
}

// IsUnattended reports whether k represents a non-person automated initiator.
func (k InitiatorKind) IsUnattended() bool {
	return k.Effective() != InitiatorPerson
}

// ApprovalScope classifies the 5-tier resolution scope for approval decisions.
type ApprovalScope string

const (
	ApprovalScopeAllowOnce    ApprovalScope = "allow_once"
	ApprovalScopeAllowSession ApprovalScope = "allow_session"
	ApprovalScopeAllowBot     ApprovalScope = "allow_bot"
	ApprovalScopeDeny         ApprovalScope = "deny"
	ApprovalScopeHandled      ApprovalScope = "handled"
)

// Valid reports whether s is one of the 5 supported approval scopes.
func (s ApprovalScope) Valid() bool {
	switch s {
	case ApprovalScopeAllowOnce, ApprovalScopeAllowSession,
		ApprovalScopeAllowBot, ApprovalScopeDeny, ApprovalScopeHandled:
		return true
	}
	return false
}

// GrantsAllow reports whether s issues an allow grant rather than denying or
// marking the approval handled out of band.
func (s ApprovalScope) GrantsAllow() bool {
	switch s {
	case ApprovalScopeAllowOnce, ApprovalScopeAllowSession, ApprovalScopeAllowBot:
		return true
	}
	return false
}

// InvalidationReason explains why an existing ApprovalGrant cannot be reused.
type InvalidationReason string

const (
	// Mandatory approval reuse-invalidation condition #1: plan adds a higher-risk step.
	InvalidatePlanEscalation InvalidationReason = "plan_change_higher_risk_step"
	// Mandatory approval reuse-invalidation condition #2: path escapes worktree root.
	InvalidatePathEscapesWorktree InvalidationReason = "path_escapes_worktree_root"
	// Mandatory approval reuse-invalidation condition #3: budget threshold exceeded.
	InvalidateBudgetExceeded InvalidationReason = "budget_threshold_exceeded"

	// Grant lifecycle invalidation reasons.
	InvalidateGrantRevoked            InvalidationReason = "grant_revoked"
	InvalidateGrantExpired            InvalidationReason = "grant_expired"
	InvalidateGrantRunMismatch        InvalidationReason = "grant_run_mismatch"
	InvalidateGrantActionNotAllowed   InvalidationReason = "grant_action_not_allowed"
	InvalidateGrantSingleUseExhausted InvalidationReason = "grant_single_use_exhausted"
)

// ApprovalGrant records an explicit human approval bound to a run, worktree,
// plan risk ceiling, and cost threshold.
type ApprovalGrant struct {
	GrantID          string        `json:"grant_id"`
	RunID            string        `json:"run_id"`
	RequestID        string        `json:"request_id,omitempty"`
	BotID            string        `json:"bot_id,omitempty"`
	Scope            ApprovalScope `json:"scope,omitempty"`
	ApprovedBy       string        `json:"approved_by"`
	GrantedLevel     Level         `json:"granted_level"`
	WorktreeRoot     string        `json:"worktree_root"`
	AllowedActions   []ActionKind  `json:"allowed_actions,omitempty"`
	PlanDigest       string        `json:"plan_digest"`
	PlanMaxLevel     Level         `json:"plan_max_level"`
	MaxCostUSDBudget float64       `json:"max_cost_usd_budget,omitempty"`
	IssuedAt         time.Time     `json:"issued_at"`
	ExpiresAt        time.Time     `json:"expires_at"`
	SingleUse        bool          `json:"single_use"`
	UsedCount        int           `json:"used_count"`
	Revoked          bool          `json:"revoked,omitempty"`
}

// Validate checks ApprovalGrant invariants. L3 grants must always be single-use
// and can never carry allow_bot or allow_session scope.
func (g ApprovalGrant) Validate() error {
	if strings.TrimSpace(g.GrantID) == "" || strings.TrimSpace(g.RunID) == "" ||
		strings.TrimSpace(g.ApprovedBy) == "" || !g.GrantedLevel.Valid() ||
		!g.PlanMaxLevel.Valid() || strings.TrimSpace(g.WorktreeRoot) == "" ||
		strings.TrimSpace(g.PlanDigest) == "" {
		return ErrInvalidGrant
	}
	if _, _, isAbs, err := parseCrossPlatformPath(g.WorktreeRoot); err != nil || !isAbs {
		return ErrInvalidGrant
	}
	if g.IssuedAt.IsZero() || !g.ExpiresAt.After(g.IssuedAt) || g.UsedCount < 0 ||
		isInvalidCost(g.MaxCostUSDBudget) {
		return ErrInvalidGrant
	}
	if g.Scope != "" {
		if !g.Scope.GrantsAllow() {
			return ErrInvalidGrant
		}
		if g.Scope == ApprovalScopeAllowOnce && !g.SingleUse {
			return ErrInvalidGrant
		}
		if g.Scope == ApprovalScopeAllowBot && strings.TrimSpace(g.BotID) == "" {
			return ErrInvalidGrant
		}
		if g.GrantedLevel == LevelL3 &&
			(g.Scope == ApprovalScopeAllowBot || g.Scope == ApprovalScopeAllowSession) {
			return ErrInvalidGrant
		}
	}
	if g.GrantedLevel == LevelL3 && !g.SingleUse {
		return ErrInvalidGrant
	}
	return nil
}

// GitOpKind classifies a Git operation evaluated by the worktree guard.
type GitOpKind string

const (
	GitOpRead         GitOpKind = "read"
	GitOpEditFile     GitOpKind = "edit_file"
	GitOpCommit       GitOpKind = "commit"
	GitOpFetch        GitOpKind = "fetch"
	GitOpPull         GitOpKind = "pull"
	GitOpPush         GitOpKind = "push"
	GitOpCreateBranch GitOpKind = "create_branch"
	GitOpDeleteBranch GitOpKind = "delete_branch"
	GitOpMerge        GitOpKind = "merge"
)

// GitOpSpec describes a Git operation for guard validation.
type GitOpSpec struct {
	Kind            GitOpKind `json:"kind"`
	WorktreeRoot    string    `json:"worktree_root"`
	TargetPaths     []string  `json:"target_paths,omitempty"`
	RealTargetPaths []string  `json:"real_target_paths,omitempty"`
	TargetBranch    string    `json:"target_branch,omitempty"`
	Remote          string    `json:"remote,omitempty"`
	Force           bool      `json:"force,omitempty"`
	ForceWithLease  bool      `json:"force_with_lease,omitempty"`
	Refspecs        []string  `json:"refspecs,omitempty"`
	RawArgs         []string  `json:"raw_args,omitempty"`
}

// GitWorktreeGuardConfig configures mandatory Git worktree protection rules.
type GitWorktreeGuardConfig struct {
	DefaultBranch              string   `json:"default_branch"`
	ProtectedBranches          []string `json:"protected_branches"`
	AutomationBranchPrefix     string   `json:"automation_branch_prefix"`
	BlockForcePush             bool     `json:"block_force_push"`
	BlockDirectPushToProtected bool     `json:"block_direct_push_to_protected"`
	BlockGitHooksEdit          bool     `json:"block_git_hooks_edit"`
	BlockGitConfigEdit         bool     `json:"block_git_config_edit"`
}

// DefaultGitWorktreeGuardConfig returns the hardened default Git guard settings.
func DefaultGitWorktreeGuardConfig() GitWorktreeGuardConfig {
	return GitWorktreeGuardConfig{
		DefaultBranch:              "main",
		ProtectedBranches:          []string{"main", "master", "release/*", "production"},
		AutomationBranchPrefix:     DefaultAutomationBranchPrefix,
		BlockForcePush:             true,
		BlockDirectPushToProtected: true,
		BlockGitHooksEdit:          true,
		BlockGitConfigEdit:         true,
	}
}

// Validate enforces that mandatory Git worktree guard controls cannot be disabled.
func (c GitWorktreeGuardConfig) Validate() error {
	if strings.TrimSpace(c.DefaultBranch) == "" {
		return ErrInvalidGuardConfig
	}
	if !strings.HasSuffix(c.AutomationBranchPrefix, "/") || len(strings.TrimSpace(c.AutomationBranchPrefix)) < 2 {
		return ErrInvalidGuardConfig
	}
	if !c.BlockForcePush || !c.BlockDirectPushToProtected || !c.BlockGitHooksEdit || !c.BlockGitConfigEdit {
		return ErrInvalidGuardConfig
	}
	return nil
}

// ActionRequest represents one governed action submitted to the policy evaluator.
type ActionRequest struct {
	RequestID             string        `json:"request_id"`
	RunID                 string        `json:"run_id"`
	StepID                string        `json:"step_id"`
	BotID                 string        `json:"bot_id,omitempty"`
	Initiator             InitiatorKind `json:"initiator,omitempty"`
	Action                ActionKind    `json:"action"`
	WorktreeRoot          string        `json:"worktree_root"`
	TargetPaths           []string      `json:"target_paths,omitempty"`
	RealTargetPaths       []string      `json:"real_target_paths,omitempty"`
	GitOp                 *GitOpSpec    `json:"git_op,omitempty"`
	PlanDigest            string        `json:"plan_digest"`
	PlanMaxLevel          Level         `json:"plan_max_level"`
	AddedHigherRiskStep   bool          `json:"added_higher_risk_step,omitempty"`
	CurrentBudgetExceeded bool          `json:"current_budget_exceeded,omitempty"`
	CumulativeCostUSD     float64       `json:"cumulative_cost_usd,omitempty"`
	EstimatedCostUSD      float64       `json:"estimated_cost_usd,omitempty"`
	RequestedAt           time.Time     `json:"requested_at"`
}

// PolicyDecision is the auditable outcome of policy evaluation.
type PolicyDecision struct {
	Outcome             DecisionOutcome      `json:"outcome"`
	RequiredLevel       Level                `json:"required_level"`
	ReasonCode          string               `json:"reason_code"`
	Reason              string               `json:"reason"`
	InvalidationReasons []InvalidationReason `json:"invalidation_reasons,omitempty"`
	MatchedGrantID      string               `json:"matched_grant_id,omitempty"`
	DecidedAt           time.Time            `json:"decided_at"`
}

// PolicyConfig configures the headless scheduler policy evaluator.
type PolicyConfig struct {
	// AutoAllowCeiling is the highest level permitted without an explicit grant
	// when all guards pass and budget is not exceeded. Must be L0 or L1 (never L2/L3).
	AutoAllowCeiling Level                  `json:"auto_allow_ceiling"`
	GitGuard         GitWorktreeGuardConfig `json:"git_guard"`
	// DenyUnattendedL3 hard-denies non-person L3 actions instead of queueing
	// them for explicit single-use human approval.
	DenyUnattendedL3 bool `json:"deny_unattended_l3,omitempty"`
}

// DefaultPolicyConfig returns the safe default policy configuration.
func DefaultPolicyConfig() PolicyConfig {
	return PolicyConfig{
		AutoAllowCeiling: LevelL1,
		GitGuard:         DefaultGitWorktreeGuardConfig(),
	}
}

// Validate checks PolicyConfig safety invariants.
func (c PolicyConfig) Validate() error {
	if !c.AutoAllowCeiling.Valid() || c.AutoAllowCeiling.Exceeds(LevelL1) {
		return ErrInvalidLevel
	}
	return c.GitGuard.Validate()
}

// Evaluator evaluates governed actions against L0-L3 permissions, approval grants,
// reuse-invalidation rules, and Git worktree guards.
type Evaluator interface {
	Evaluate(ctx context.Context, req ActionRequest, grant *ApprovalGrant) (PolicyDecision, error)
}

// CheckGrantReuse checks whether an existing ApprovalGrant remains valid for req
// at timestamp now. It enforces all 3 mandatory reuse-invalidation conditions:
//  1. Plan change adding a higher-risk step (InvalidatePlanEscalation)
//  2. Any path escaping the approved worktree root (InvalidatePathEscapesWorktree)
//  3. Budget threshold exceeded (InvalidateBudgetExceeded)
func CheckGrantReuse(grant ApprovalGrant, req ActionRequest, now time.Time) (bool, []InvalidationReason) {
	var reasons []InvalidationReason
	addReason := func(r InvalidationReason) {
		for _, existing := range reasons {
			if existing == r {
				return
			}
		}
		reasons = append(reasons, r)
	}

	if grant.Revoked {
		addReason(InvalidateGrantRevoked)
	}
	if !now.Before(grant.ExpiresAt) || now.Before(grant.IssuedAt) {
		addReason(InvalidateGrantExpired)
	}
	if grant.Scope == ApprovalScopeAllowBot && grant.BotID != "" {
		if grant.BotID != req.BotID {
			addReason(InvalidateGrantRunMismatch)
		}
	} else if grant.RunID != req.RunID {
		addReason(InvalidateGrantRunMismatch)
	}
	if grant.SingleUse && grant.UsedCount > 0 {
		addReason(InvalidateGrantSingleUseExhausted)
	}
	if grant.RequestID != "" && grant.RequestID != req.RequestID {
		addReason(InvalidateGrantActionNotAllowed)
	}

	reqLevel, err := RequiredLevel(req.Action)
	if err != nil {
		addReason(InvalidatePlanEscalation)
	}
	if req.Initiator.Effective().IsUnattended() && reqLevel == LevelL3 {
		if !grant.SingleUse || grant.RequestID == "" || grant.RequestID != req.RequestID ||
			grant.Scope == ApprovalScopeAllowBot || grant.Scope == ApprovalScopeAllowSession {
			addReason(InvalidateGrantActionNotAllowed)
		}
	}

	if reqLevel.Exceeds(grant.GrantedLevel) ||
		req.AddedHigherRiskStep ||
		(req.PlanMaxLevel != "" && !req.PlanMaxLevel.Valid()) ||
		(req.PlanMaxLevel.Valid() && req.PlanMaxLevel.Exceeds(grant.PlanMaxLevel)) ||
		(req.PlanMaxLevel.Valid() && req.PlanMaxLevel.Exceeds(grant.GrantedLevel)) {
		addReason(InvalidatePlanEscalation)
	}

	if len(grant.AllowedActions) > 0 && !containsAction(grant.AllowedActions, req.Action) {
		addReason(InvalidateGrantActionNotAllowed)
	}

	if anyPathEscapesWorktree(grant.WorktreeRoot, req) {
		addReason(InvalidatePathEscapesWorktree)
	}

	nonFiniteOrNegativeCost := isInvalidCost(req.CumulativeCostUSD) ||
		isInvalidCost(req.EstimatedCostUSD) ||
		isInvalidCost(grant.MaxCostUSDBudget)
	if req.CurrentBudgetExceeded || nonFiniteOrNegativeCost ||
		(grant.MaxCostUSDBudget > 0 && req.CumulativeCostUSD+req.EstimatedCostUSD > grant.MaxCostUSDBudget) {
		addReason(InvalidateBudgetExceeded)
	}

	return len(reasons) == 0, reasons
}

// EvaluateAction runs the canonical headless policy evaluation for req.
func EvaluateAction(cfg PolicyConfig, req ActionRequest, grant *ApprovalGrant, now time.Time) (PolicyDecision, error) {
	if err := cfg.Validate(); err != nil {
		return PolicyDecision{}, err
	}
	if strings.TrimSpace(req.RequestID) == "" || strings.TrimSpace(req.RunID) == "" ||
		strings.TrimSpace(req.WorktreeRoot) == "" {
		return PolicyDecision{}, ErrInvalidRequest
	}
	if now.IsZero() {
		now = req.RequestedAt
	}

	initiator := req.Initiator.Effective()
	if !initiator.Valid() {
		return PolicyDecision{
			Outcome:       DecisionDeny,
			RequiredLevel: LevelL3,
			ReasonCode:    "unknown_initiator",
			Reason:        "unknown policy action initiator",
			DecidedAt:     now,
		}, nil
	}

	reqLevel, err := RequiredLevel(req.Action)
	if err != nil {
		return PolicyDecision{
			Outcome:       DecisionDeny,
			RequiredLevel: LevelL3,
			ReasonCode:    "unknown_action",
			Reason:        err.Error(),
			DecidedAt:     now,
		}, nil
	}

	if initiator == InitiatorMemoryTidy {
		return PolicyDecision{
			Outcome:       DecisionDeny,
			RequiredLevel: reqLevel,
			ReasonCode:    "memory_tidy_tool_free",
			Reason:        "memory tidy-up runs are strictly tool-free",
			DecidedAt:     now,
		}, nil
	}
	if initiator == InitiatorLookAround && reqLevel.Exceeds(LevelL0) {
		return PolicyDecision{
			Outcome:       DecisionDeny,
			RequiredLevel: reqLevel,
			ReasonCode:    "look_around_read_only",
			Reason:        "look-around runs are restricted to L0 read-only actions",
			DecidedAt:     now,
		}, nil
	}
	if initiator.IsUnattended() && reqLevel == LevelL3 && cfg.DenyUnattendedL3 {
		return PolicyDecision{
			Outcome:       DecisionDeny,
			RequiredLevel: reqLevel,
			ReasonCode:    "unattended_l3_blocked",
			Reason:        "unattended L3 actions are denied by policy",
			DecidedAt:     now,
		}, nil
	}

	denyGuard := func(code string, guardErr error) (PolicyDecision, error) {
		var inv []InvalidationReason
		if errors.Is(guardErr, ErrPathEscapesWorktree) {
			inv = []InvalidationReason{InvalidatePathEscapesWorktree}
		}
		return PolicyDecision{
			Outcome:             DecisionDeny,
			RequiredLevel:       reqLevel,
			ReasonCode:          code,
			Reason:              guardErr.Error(),
			InvalidationReasons: inv,
			DecidedAt:           now,
		}, nil
	}

	if err := ValidateWorktreePath(req.WorktreeRoot, "."); err != nil {
		return denyGuard("worktree_path_guard", err)
	}
	if err := validateTargetPaths(req.WorktreeRoot, reqLevel != LevelL0, req.TargetPaths, req.RealTargetPaths); err != nil {
		return denyGuard("worktree_path_guard", err)
	}
	if req.GitOp != nil {
		if err := ValidateWorktreePath(req.WorktreeRoot, req.GitOp.WorktreeRoot); err != nil {
			return denyGuard("git_worktree_guard", err)
		}
		if err := ValidateGitOp(cfg.GitGuard, *req.GitOp); err != nil {
			return denyGuard("git_worktree_guard", err)
		}
	}

	if grant != nil {
		if err := grant.Validate(); err != nil {
			code := "invalid_grant"
			if initiator.IsUnattended() && reqLevel == LevelL3 {
				code = "unattended_l3_blocked"
			}
			return PolicyDecision{
				Outcome:       DecisionRequireApproval,
				RequiredLevel: reqLevel,
				ReasonCode:    code,
				Reason:        err.Error(),
				DecidedAt:     now,
			}, nil
		}
		if valid, reasons := CheckGrantReuse(*grant, req, now); valid {
			return PolicyDecision{
				Outcome:        DecisionAllow,
				RequiredLevel:  reqLevel,
				ReasonCode:     "grant_approved",
				Reason:         "approved by valid grant",
				MatchedGrantID: grant.GrantID,
				DecidedAt:      now,
			}, nil
		} else {
			code := "grant_invalidated"
			reason := "approval grant invalidated; re-approval required"
			if initiator.IsUnattended() && reqLevel == LevelL3 {
				code = "unattended_l3_blocked"
				reason = "unattended L3 action requires explicit single-use human approval for this request"
			}
			return PolicyDecision{
				Outcome:             DecisionRequireApproval,
				RequiredLevel:       reqLevel,
				ReasonCode:          code,
				Reason:              reason,
				InvalidationReasons: reasons,
				DecidedAt:           now,
			}, nil
		}
	}

	if req.CurrentBudgetExceeded || isInvalidCost(req.CumulativeCostUSD) || isInvalidCost(req.EstimatedCostUSD) {
		return PolicyDecision{
			Outcome:             DecisionRequireApproval,
			RequiredLevel:       reqLevel,
			ReasonCode:          "budget_exceeded",
			Reason:              "budget threshold exceeded or non-finite cost; human approval required",
			InvalidationReasons: []InvalidationReason{InvalidateBudgetExceeded},
			DecidedAt:           now,
		}, nil
	}

	if !reqLevel.Exceeds(cfg.AutoAllowCeiling) {
		return PolicyDecision{
			Outcome:       DecisionAllow,
			RequiredLevel: reqLevel,
			ReasonCode:    "auto_allow_within_ceiling",
			Reason:        "action within auto-allow permission ceiling",
			DecidedAt:     now,
		}, nil
	}

	if initiator.IsUnattended() && reqLevel == LevelL3 {
		return PolicyDecision{
			Outcome:       DecisionRequireApproval,
			RequiredLevel: reqLevel,
			ReasonCode:    "unattended_l3_blocked",
			Reason:        "unattended L3 action requires explicit single-use human approval for this request",
			DecidedAt:     now,
		}, nil
	}

	return PolicyDecision{
		Outcome:       DecisionRequireApproval,
		RequiredLevel: reqLevel,
		ReasonCode:    "approval_required",
		Reason:        "action requires explicit approval grant",
		DecidedAt:     now,
	}, nil
}

// ValidateWorktreePath ensures targetPath stays strictly inside worktreeRoot
// using cross-platform lexical containment checks (preventing .., UNC, drive,
// and prefix-collision escapes). Runtime callers must also pass symlink-resolved
// paths through this check.
func ValidateWorktreePath(worktreeRoot, targetPath string) error {
	_, err := resolveRelativeWithinWorktree(worktreeRoot, targetPath)
	return err
}

// ValidateProtectedGitPath enforces worktree containment AND blocks mutations to
// .git/hooks, .git/config, and internal .git metadata (including case-variant and
// Windows trailing dot/space obfuscation).
func ValidateProtectedGitPath(worktreeRoot, targetPath string) error {
	relSegs, err := resolveRelativeWithinWorktree(worktreeRoot, targetPath)
	if err != nil {
		return err
	}
	return checkGitMetadataSegments(relSegs)
}

// ValidateGitOp enforces the Git worktree guard contract:
//   - Blocks edits to .git/hooks, .git/config, and .git metadata
//   - Blocks paths escaping the worktree root
//   - Blocks force push (--force, -f, --force-with-lease, +refspec)
//   - Blocks dangerous git -c / --config overrides (core.hooksPath, fsmonitor, sshCommand)
//   - Blocks direct push or delete to default or protected branches
//   - Enforces controlled automation branch prefix on automated push / create_branch
func ValidateGitOp(cfg GitWorktreeGuardConfig, op GitOpSpec) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(op.WorktreeRoot) == "" {
		return ErrInvalidRequest
	}
	if err := checkDangerousGitArgs(op.RawArgs); err != nil {
		return err
	}

	if err := validateTargetPaths(op.WorktreeRoot, op.Kind != GitOpRead, op.TargetPaths, op.RealTargetPaths); err != nil {
		return err
	}

	if op.Force || op.ForceWithLease || hasForceRefspec(op.Refspecs) ||
		(op.Kind == GitOpPush && hasForcePushArg(op.RawArgs)) {
		return ErrForcePushBlocked
	}

	switch op.Kind {
	case GitOpPush:
		branches, err := collectPushTargetBranches(op)
		if err != nil {
			return err
		}
		if len(branches) == 0 {
			return ErrInvalidBranchName
		}
		for _, br := range branches {
			if isProtectedBranch(cfg, br) {
				return ErrProtectedBranchPushBlocked
			}
			if !hasAutomationPrefix(cfg, br) {
				return ErrBranchPrefixRequired
			}
		}
	case GitOpCreateBranch:
		br, err := normalizeBranchName(op.TargetBranch)
		if err != nil {
			return err
		}
		if isProtectedBranch(cfg, br) {
			return ErrProtectedBranchPushBlocked
		}
		if !hasAutomationPrefix(cfg, br) {
			return ErrBranchPrefixRequired
		}
	case GitOpDeleteBranch, GitOpMerge:
		br, err := normalizeBranchName(op.TargetBranch)
		if err != nil {
			return err
		}
		if isProtectedBranch(cfg, br) {
			return ErrProtectedBranchPushBlocked
		}
	}

	return nil
}

func anyPathEscapesWorktree(root string, req ActionRequest) bool {
	if ValidateWorktreePath(root, req.WorktreeRoot) != nil {
		return true
	}
	for _, p := range req.TargetPaths {
		if ValidateWorktreePath(root, p) != nil {
			return true
		}
	}
	for _, p := range req.RealTargetPaths {
		if ValidateWorktreePath(root, p) != nil {
			return true
		}
	}
	if req.GitOp == nil {
		return false
	}
	if req.GitOp.WorktreeRoot != "" && ValidateWorktreePath(root, req.GitOp.WorktreeRoot) != nil {
		return true
	}
	for _, p := range req.GitOp.TargetPaths {
		if ValidateWorktreePath(root, p) != nil {
			return true
		}
	}
	for _, p := range req.GitOp.RealTargetPaths {
		if ValidateWorktreePath(root, p) != nil {
			return true
		}
	}
	return false
}

func validateTargetPaths(root string, isWrite bool, targetPaths, realTargetPaths []string) error {
	check := ValidateWorktreePath
	if isWrite {
		check = ValidateProtectedGitPath
	}
	for _, list := range [][]string{targetPaths, realTargetPaths} {
		for _, p := range list {
			if err := check(root, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func containsAction(list []ActionKind, target ActionKind) bool {
	for _, a := range list {
		if a == target {
			return true
		}
	}
	return false
}

func resolveRelativeWithinWorktree(worktreeRoot, targetPath string) ([]string, error) {
	rootVol, rootSegs, rootAbs, err := parseCrossPlatformPath(worktreeRoot)
	if err != nil || !rootAbs {
		return nil, ErrPathEscapesWorktree
	}
	cleanedRoot, rootEscaped := cleanSegments(rootSegs)
	if rootEscaped {
		return nil, ErrPathEscapesWorktree
	}
	if strings.TrimSpace(targetPath) == "" {
		return nil, ErrPathEscapesWorktree
	}
	targetVol, targetSegs, targetAbs, err := parseCrossPlatformPath(targetPath)
	if err != nil {
		return nil, ErrPathEscapesWorktree
	}

	caseInsensitive := rootVol != "/"
	if !targetAbs {
		cleanedRel, escaped := cleanSegments(targetSegs)
		if escaped {
			return nil, ErrPathEscapesWorktree
		}
		return cleanedRel, nil
	}

	if rootVol != targetVol {
		return nil, ErrPathEscapesWorktree
	}
	cleanedTarget, escaped := cleanSegments(targetSegs)
	if escaped || len(cleanedTarget) < len(cleanedRoot) {
		return nil, ErrPathEscapesWorktree
	}
	for i := range cleanedRoot {
		if caseInsensitive {
			if !strings.EqualFold(cleanedTarget[i], cleanedRoot[i]) {
				return nil, ErrPathEscapesWorktree
			}
		} else if cleanedTarget[i] != cleanedRoot[i] {
			return nil, ErrPathEscapesWorktree
		}
	}
	return cleanedTarget[len(cleanedRoot):], nil
}

func parseCrossPlatformPath(raw string) (volume string, segs []string, isAbs bool, err error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return "", nil, false, ErrPathEscapesWorktree
	}
	slash := strings.ReplaceAll(raw, `\`, "/")

	switch {
	case strings.HasPrefix(slash, "//"):
		rest := strings.TrimPrefix(slash, "//")
		parts := strings.Split(rest, "/")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return "", nil, false, ErrPathEscapesWorktree
		}
		volume = "//" + strings.ToLower(parts[0]) + "/" + strings.ToLower(parts[1])
		isAbs = true
		segs = parts[2:]
	case len(slash) >= 2 && isASCIIAlpha(slash[0]) && slash[1] == ':':
		// Reject drive-relative paths like "C:foo" which depend on hidden process cwd.
		if len(slash) == 2 || slash[2] != '/' {
			return "", nil, false, ErrPathEscapesWorktree
		}
		volume = strings.ToLower(slash[:2])
		isAbs = true
		segs = strings.Split(slash[3:], "/")
	case strings.HasPrefix(slash, "/"):
		volume = "/"
		isAbs = true
		segs = strings.Split(slash[1:], "/")
	default:
		segs = strings.Split(slash, "/")
	}

	for _, s := range segs {
		// Reject Windows alternate data streams (file:stream) and stray colons in segments.
		if strings.ContainsRune(s, ':') {
			return "", nil, false, ErrPathEscapesWorktree
		}
	}
	return volume, segs, isAbs, nil
}

func cleanSegments(segs []string) ([]string, bool) {
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		switch s {
		case "", ".":
			continue
		case "..":
			if len(out) == 0 {
				return nil, true
			}
			out = out[:len(out)-1]
		default:
			out = append(out, s)
		}
	}
	return out, false
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func normalizeReservedSegment(seg string) string {
	return strings.ToLower(strings.TrimRight(seg, ". "))
}

func checkGitMetadataSegments(relSegs []string) error {
	for i, seg := range relSegs {
		if normalizeReservedSegment(seg) != ".git" {
			continue
		}
		if i+1 < len(relSegs) {
			next := normalizeReservedSegment(relSegs[i+1])
			if next == "hooks" {
				return ErrForbiddenGitHooksPath
			}
			if next == "config" || strings.HasPrefix(next, "config.") {
				return ErrForbiddenGitConfigPath
			}
		}
		return ErrForbiddenGitMetadataPath
	}
	return nil
}

func isInvalidCost(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0) || v < 0
}

func hasForcePushArg(args []string) bool {
	skipNext := false
	afterDoubleDash := false
	for _, raw := range args {
		if skipNext {
			skipNext = false
			continue
		}
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if !afterDoubleDash && a == "--" {
			afterDoubleDash = true
			continue
		}
		if strings.HasPrefix(a, "+") {
			return true
		}
		if afterDoubleDash {
			continue
		}
		if pushFlagTakesValue(a) {
			skipNext = true
			continue
		}
		if a == "-f" || a == "--force" || a == "--force-with-lease" ||
			a == "--force-if-includes" ||
			strings.HasPrefix(a, "--force-with-lease=") {
			return true
		}
		if hasBundledShortFlag(a, 'f') {
			return true
		}
	}
	return false
}

func hasBundledShortFlag(arg string, flag byte) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	hasTarget := false
	for i := 1; i < len(arg); i++ {
		if !isASCIIAlpha(arg[i]) {
			return false
		}
		if arg[i] == flag {
			hasTarget = true
		}
	}
	return hasTarget
}

func pushFlagTakesValue(a string) bool {
	switch a {
	case "-o", "--push-option", "--receive-pack", "--exec", "--repo", "--signed":
		return true
	}
	return false
}

func hasForceRefspec(refspecs []string) bool {
	for _, rs := range refspecs {
		if strings.HasPrefix(strings.TrimSpace(rs), "+") {
			return true
		}
	}
	return false
}

func checkDangerousGitArgs(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "--" {
			break
		}
		lower := strings.ToLower(arg)

		if arg == "-C" || (strings.HasPrefix(arg, "-C") && len(arg) > 2) ||
			lower == "--git-dir" || strings.HasPrefix(lower, "--git-dir=") ||
			lower == "--work-tree" || strings.HasPrefix(lower, "--work-tree=") {
			return ErrPathEscapesWorktree
		}
		if lower == "--exec-path" || strings.HasPrefix(lower, "--exec-path=") ||
			lower == "--config-env" || strings.HasPrefix(lower, "--config-env=") {
			return ErrForbiddenGitConfigOverride
		}

		if lower == "-c" || lower == "--config" {
			if i+1 < len(args) && isDangerousGitConfigKV(args[i+1]) {
				return ErrForbiddenGitConfigOverride
			}
			continue
		}
		if strings.HasPrefix(lower, "-c=") && isDangerousGitConfigKV(arg[3:]) {
			return ErrForbiddenGitConfigOverride
		}
		if strings.HasPrefix(arg, "-c") && len(arg) > 2 && isDangerousGitConfigKV(arg[2:]) {
			return ErrForbiddenGitConfigOverride
		}
		if strings.HasPrefix(lower, "--config=") && isDangerousGitConfigKV(arg[len("--config="):]) {
			return ErrForbiddenGitConfigOverride
		}
	}
	return nil
}

func isDangerousGitConfigKV(kv string) bool {
	k := strings.ToLower(strings.TrimSpace(kv))
	if eq := strings.IndexByte(k, '='); eq >= 0 {
		k = strings.TrimSpace(k[:eq])
	}
	switch k {
	case "core.hookspath", "core.fsmonitor", "core.sshcommand", "core.editor",
		"core.pager", "core.worktree", "core.askpass", "core.gitproxy",
		"core.bare", "credential.helper", "diff.external", "include.path",
		"uploadpack.packobjectshook", "ssh.variant":
		return true
	}
	if strings.HasPrefix(k, "alias.") || strings.HasPrefix(k, "filter.") ||
		strings.HasPrefix(k, "protocol.") || strings.HasPrefix(k, "credential.") ||
		strings.HasPrefix(k, "includeif.") || strings.HasPrefix(k, "url.") ||
		strings.HasPrefix(k, "difftool.") || strings.HasPrefix(k, "mergetool.") {
		return true
	}
	if strings.HasPrefix(k, "merge.") && strings.HasSuffix(k, ".driver") {
		return true
	}
	if strings.HasPrefix(k, "diff.") && (strings.HasSuffix(k, ".textconv") || strings.HasSuffix(k, ".command")) {
		return true
	}
	return false
}

func collectPushTargetBranches(op GitOpSpec) ([]string, error) {
	var branches []string
	if strings.TrimSpace(op.TargetBranch) != "" {
		br, err := normalizeBranchName(op.TargetBranch)
		if err != nil {
			return nil, err
		}
		branches = append(branches, br)
	}
	for _, rs := range op.Refspecs {
		br, err := extractRefspecDest(rs)
		if err != nil {
			return nil, err
		}
		if br != "" {
			branches = append(branches, br)
		}
	}

	var positionals []string
	skipNext := false
	afterDoubleDash := false
	for i := 0; i < len(op.RawArgs); i++ {
		if skipNext {
			skipNext = false
			continue
		}
		a := strings.TrimSpace(op.RawArgs[i])
		if a == "" {
			continue
		}
		if !afterDoubleDash {
			if a == "--" {
				afterDoubleDash = true
				continue
			}
			lower := strings.ToLower(a)
			if lower == "--all" || lower == "--mirror" || lower == "--branches" {
				return nil, ErrProtectedBranchPushBlocked
			}
			if pushFlagTakesValue(a) {
				skipNext = true
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
		}
		if len(positionals) == 0 && strings.EqualFold(a, "push") {
			continue
		}
		positionals = append(positionals, a)
	}

	if len(positionals) > 0 {
		startIdx := 0
		first := positionals[0]
		if !strings.Contains(first, ":") {
			if strings.TrimSpace(op.Remote) != "" && first == strings.TrimSpace(op.Remote) {
				startIdx = 1
			} else if len(positionals) >= 2 {
				startIdx = 1
			}
		}
		for _, tok := range positionals[startIdx:] {
			br, err := extractRefspecDest(tok)
			if err != nil {
				return nil, err
			}
			if br != "" {
				branches = append(branches, br)
			}
		}
	}
	return branches, nil
}

func extractRefspecDest(rs string) (string, error) {
	raw := strings.TrimSpace(rs)
	if raw == "" {
		return "", nil
	}
	raw = strings.TrimPrefix(raw, "+")
	dest := raw
	if colon := strings.IndexByte(raw, ':'); colon >= 0 {
		dest = raw[colon+1:]
	}
	return normalizeBranchName(dest)
}

func normalizeBranchName(raw string) (string, error) {
	br := strings.TrimSpace(raw)
	if len(br) >= len("refs/heads/") && strings.EqualFold(br[:len("refs/heads/")], "refs/heads/") {
		br = br[len("refs/heads/"):]
	}
	if br == "" || strings.HasPrefix(br, "-") || strings.HasPrefix(br, "/") || strings.HasSuffix(br, "/") ||
		strings.Contains(br, "..") || strings.Contains(br, "@{") || strings.ContainsAny(br, " \t\r\n\\~^:?*[\x00") {
		return "", ErrInvalidBranchName
	}
	return br, nil
}

func isProtectedBranch(cfg GitWorktreeGuardConfig, branch string) bool {
	if strings.EqualFold(branch, cfg.DefaultBranch) {
		return true
	}
	lowerBranch := strings.ToLower(branch)
	for _, pat := range cfg.ProtectedBranches {
		lowerPat := strings.ToLower(strings.TrimSpace(pat))
		lowerPat = strings.TrimPrefix(lowerPat, "refs/heads/")
		if lowerPat == "" {
			continue
		}
		if lowerBranch == lowerPat {
			return true
		}
		if strings.HasSuffix(lowerPat, "/*") {
			prefix := strings.TrimSuffix(lowerPat, "*")
			if strings.HasPrefix(lowerBranch, prefix) {
				return true
			}
		} else if matched, err := path.Match(lowerPat, lowerBranch); err == nil && matched {
			return true
		}
	}
	return false
}

func hasAutomationPrefix(cfg GitWorktreeGuardConfig, branch string) bool {
	if !strings.HasPrefix(branch, cfg.AutomationBranchPrefix) {
		return false
	}
	suffix := strings.TrimPrefix(branch, cfg.AutomationBranchPrefix)
	return strings.TrimSpace(suffix) != ""
}
