package integrationsv1

import (
	"context"
	"errors"
	"strings"
	"time"
)

// HardMaxAutoReworkRounds caps auto-rework rounds regardless of user config.
const HardMaxAutoReworkRounds = 10

// GitHub and operation ledger sentinel errors.
var (
	ErrInvalidCommitSHA               = errors.New("integrationsv1: invalid head_commit_sha (must be 40 or 64 lowercase hex)")
	ErrInvalidEntity                  = errors.New("integrationsv1: invalid external entity")
	ErrInvalidGitHubBinding           = errors.New("integrationsv1: invalid github binding")
	ErrCommitSHAMismatch              = errors.New("integrationsv1: head_commit_sha mismatch")
	ErrInvalidOperation               = errors.New("integrationsv1: invalid operation record")
	ErrDuplicateCheckRequired         = errors.New("integrationsv1: duplicate check required before create")
	ErrDuplicateAlreadyExists         = errors.New("integrationsv1: duplicate external entity already exists")
	ErrOperationInFlight              = errors.New("integrationsv1: operation is already in flight")
	ErrOperationAlreadyApplied        = errors.New("integrationsv1: operation already applied")
	ErrOutcomeUnknownRequiresReconcil = errors.New("integrationsv1: outcome_unknown operation requires reconciliation")
	ErrInvalidAutoReworkPolicy        = errors.New("integrationsv1: invalid auto-rework policy")
	ErrInvalidReworkRequest           = errors.New("integrationsv1: invalid auto-rework request")
)

// EntityKind identifies the type of external entity tracked by neowarpd.
type EntityKind string

const (
	EntityGitHubPR       EntityKind = "github_pr"
	EntityGitHubReview   EntityKind = "github_review"
	EntityGitHubCheckRun EntityKind = "github_check_run"
	EntityGitHubIssue    EntityKind = "github_issue"
	EntityGitHubComment  EntityKind = "github_comment"
	EntityMCPTask        EntityKind = "mcp_task"
	EntityBrowserRun     EntityKind = "browser_run"
	EntityOSTrigger      EntityKind = "os_trigger"
)

// Valid reports whether k is a known external entity kind.
func (k EntityKind) Valid() bool {
	switch k {
	case EntityGitHubPR, EntityGitHubReview, EntityGitHubCheckRun, EntityGitHubIssue,
		EntityGitHubComment, EntityMCPTask, EntityBrowserRun, EntityOSTrigger:
		return true
	}
	return false
}

// ExternalEntity links a NeoWarp workspace/run to an external resource.
type ExternalEntity struct {
	EntityID      string            `json:"entity_id"`
	Kind          EntityKind        `json:"kind"`
	Provider      string            `json:"provider"`
	ExternalRef   string            `json:"external_ref"`
	URL           string            `json:"url,omitempty"`
	WorkspaceID   string            `json:"workspace_id"`
	RunID         string            `json:"run_id,omitempty"`
	HeadCommitSHA string            `json:"head_commit_sha,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	Metadata      map[string]string `json:"metadata,omitempty"`
}

// Validate checks required entity invariants. GitHub PR/Review/CheckRun entities
// must always carry a valid exact head_commit_sha.
func (e ExternalEntity) Validate() error {
	if strings.TrimSpace(e.EntityID) == "" || !e.Kind.Valid() ||
		strings.TrimSpace(e.Provider) == "" || strings.TrimSpace(e.ExternalRef) == "" ||
		strings.TrimSpace(e.WorkspaceID) == "" {
		return ErrInvalidEntity
	}
	switch e.Kind {
	case EntityGitHubPR, EntityGitHubReview, EntityGitHubCheckRun:
		if !IsValidCommitSHA(e.HeadCommitSHA) {
			return ErrInvalidCommitSHA
		}
	default:
		if e.HeadCommitSHA != "" && !IsValidCommitSHA(e.HeadCommitSHA) {
			return ErrInvalidCommitSHA
		}
	}
	return nil
}

// IsValidCommitSHA reports whether sha is an exact canonical 40-char SHA-1 or
// 64-char SHA-256 lowercase hexadecimal Git commit hash.
func IsValidCommitSHA(sha string) bool {
	if len(sha) != 40 && len(sha) != 64 {
		return false
	}
	for i := 0; i < len(sha); i++ {
		c := sha[i]
		isDigit := c >= '0' && c <= '9'
		isHex := c >= 'a' && c <= 'f'
		if !isDigit && !isHex {
			return false
		}
	}
	return true
}

func isValidRepoSlug(repo string) bool {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return false
	}
	owner, name := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	return owner != "" && name != "" && owner == parts[0] && name == parts[1] &&
		!strings.ContainsAny(repo, " \t\r\n")
}

// GitHubPRState is the lifecycle state of a GitHub pull request.
type GitHubPRState string

const (
	PRStateOpen   GitHubPRState = "open"
	PRStateClosed GitHubPRState = "closed"
	PRStateMerged GitHubPRState = "merged"
)

// Valid reports whether s is a known pull request state.
func (s GitHubPRState) Valid() bool {
	return s == PRStateOpen || s == PRStateClosed || s == PRStateMerged
}

// GitHubPRBinding binds a pull request strictly to an exact head_commit_sha.
type GitHubPRBinding struct {
	Repo          string        `json:"repo"`
	PRNumber      int           `json:"pr_number"`
	Branch        string        `json:"branch"`
	BaseBranch    string        `json:"base_branch"`
	HeadCommitSHA string        `json:"head_commit_sha"`
	BaseCommitSHA string        `json:"base_commit_sha,omitempty"`
	Draft         bool          `json:"draft"`
	State         GitHubPRState `json:"state"`
	URL           string        `json:"url,omitempty"`
	OperationID   string        `json:"operation_id,omitempty"`
	UpdatedAt     time.Time     `json:"updated_at"`
}

// Validate checks PR binding invariants including exact head_commit_sha.
func (b GitHubPRBinding) Validate() error {
	if !isValidRepoSlug(b.Repo) || b.PRNumber <= 0 ||
		strings.TrimSpace(b.Branch) == "" || strings.TrimSpace(b.BaseBranch) == "" ||
		!b.State.Valid() {
		return ErrInvalidGitHubBinding
	}
	if !IsValidCommitSHA(b.HeadCommitSHA) {
		return ErrInvalidCommitSHA
	}
	if b.BaseCommitSHA != "" && !IsValidCommitSHA(b.BaseCommitSHA) {
		return ErrInvalidCommitSHA
	}
	return nil
}

// MatchesCommit reports whether b is bound to the exact given commit SHA.
func (b GitHubPRBinding) MatchesCommit(headSHA string) bool {
	return IsValidCommitSHA(b.HeadCommitSHA) && IsValidCommitSHA(headSHA) && b.HeadCommitSHA == headSHA
}

// GitHubReviewState is the normalized review decision state.
type GitHubReviewState string

const (
	ReviewApproved         GitHubReviewState = "approved"
	ReviewChangesRequested GitHubReviewState = "changes_requested"
	ReviewCommented        GitHubReviewState = "commented"
	ReviewDismissed        GitHubReviewState = "dismissed"
	ReviewPending          GitHubReviewState = "pending"
)

// Valid reports whether s is a known review state.
func (s GitHubReviewState) Valid() bool {
	switch s {
	case ReviewApproved, ReviewChangesRequested, ReviewCommented, ReviewDismissed, ReviewPending:
		return true
	}
	return false
}

// GitHubReviewBinding binds a PR review strictly to the reviewed head_commit_sha.
type GitHubReviewBinding struct {
	Repo          string            `json:"repo"`
	PRNumber      int               `json:"pr_number"`
	ReviewID      string            `json:"review_id"`
	HeadCommitSHA string            `json:"head_commit_sha"`
	Reviewer      string            `json:"reviewer"`
	State         GitHubReviewState `json:"state"`
	Body          string            `json:"body,omitempty"`
	SubmittedAt   time.Time         `json:"submitted_at"`
}

// Validate checks review binding invariants.
func (r GitHubReviewBinding) Validate() error {
	if !isValidRepoSlug(r.Repo) || r.PRNumber <= 0 ||
		strings.TrimSpace(r.ReviewID) == "" || strings.TrimSpace(r.Reviewer) == "" ||
		!r.State.Valid() {
		return ErrInvalidGitHubBinding
	}
	if !IsValidCommitSHA(r.HeadCommitSHA) {
		return ErrInvalidCommitSHA
	}
	return nil
}

// AppliesTo reports whether this review targets the exact headSHA commit.
func (r GitHubReviewBinding) AppliesTo(headSHA string) bool {
	return IsValidCommitSHA(r.HeadCommitSHA) && IsValidCommitSHA(headSHA) && r.HeadCommitSHA == headSHA
}

// CheckStatus is the execution status of a GitHub CI check run.
type CheckStatus string

const (
	CheckStatusQueued     CheckStatus = "queued"
	CheckStatusInProgress CheckStatus = "in_progress"
	CheckStatusCompleted  CheckStatus = "completed"
)

// Valid reports whether s is a known check status.
func (s CheckStatus) Valid() bool {
	return s == CheckStatusQueued || s == CheckStatusInProgress || s == CheckStatusCompleted
}

// CheckConclusion is the terminal conclusion of a completed CI check run.
type CheckConclusion string

const (
	CheckConclusionNone           CheckConclusion = ""
	CheckConclusionSuccess        CheckConclusion = "success"
	CheckConclusionFailure        CheckConclusion = "failure"
	CheckConclusionNeutral        CheckConclusion = "neutral"
	CheckConclusionCancelled      CheckConclusion = "cancelled"
	CheckConclusionSkipped        CheckConclusion = "skipped"
	CheckConclusionTimedOut       CheckConclusion = "timed_out"
	CheckConclusionActionRequired CheckConclusion = "action_required"
	CheckConclusionStale          CheckConclusion = "stale"
)

// Valid reports whether c is a known check conclusion.
func (c CheckConclusion) Valid() bool {
	switch c {
	case CheckConclusionNone, CheckConclusionSuccess, CheckConclusionFailure,
		CheckConclusionNeutral, CheckConclusionCancelled, CheckConclusionSkipped,
		CheckConclusionTimedOut, CheckConclusionActionRequired, CheckConclusionStale:
		return true
	}
	return false
}

// GitHubCICheckBinding binds a CI check run strictly to an exact head_commit_sha.
type GitHubCICheckBinding struct {
	Repo          string          `json:"repo"`
	PRNumber      int             `json:"pr_number,omitempty"`
	CheckRunID    string          `json:"check_run_id"`
	Name          string          `json:"name"`
	HeadCommitSHA string          `json:"head_commit_sha"`
	Status        CheckStatus     `json:"status"`
	Conclusion    CheckConclusion `json:"conclusion,omitempty"`
	DetailsURL    string          `json:"details_url,omitempty"`
	CompletedAt   *time.Time      `json:"completed_at,omitempty"`
}

// Validate checks CI check binding invariants.
func (c GitHubCICheckBinding) Validate() error {
	if !isValidRepoSlug(c.Repo) || strings.TrimSpace(c.CheckRunID) == "" ||
		strings.TrimSpace(c.Name) == "" || !c.Status.Valid() || !c.Conclusion.Valid() {
		return ErrInvalidGitHubBinding
	}
	if !IsValidCommitSHA(c.HeadCommitSHA) {
		return ErrInvalidCommitSHA
	}
	if c.Status == CheckStatusCompleted && c.Conclusion == CheckConclusionNone {
		return ErrInvalidGitHubBinding
	}
	return nil
}

// AppliesTo reports whether this check run targets the exact headSHA commit.
func (c GitHubCICheckBinding) AppliesTo(headSHA string) bool {
	return IsValidCommitSHA(c.HeadCommitSHA) && IsValidCommitSHA(headSHA) && c.HeadCommitSHA == headSHA
}

// IsPassingFor reports whether this check completed with success for exact headSHA.
func (c GitHubCICheckBinding) IsPassingFor(headSHA string) bool {
	return c.AppliesTo(headSHA) && c.Status == CheckStatusCompleted && c.Conclusion == CheckConclusionSuccess
}

// OperationKind enumerates idempotent external write operations.
type OperationKind string

const (
	OpKindCreatePR     OperationKind = "github.pr.create"
	OpKindUpdatePR     OperationKind = "github.pr.update"
	OpKindPostComment  OperationKind = "github.comment.create"
	OpKindSubmitReview OperationKind = "github.review.submit"
	OpKindTriggerCheck OperationKind = "github.check.trigger"
	OpKindMergePR      OperationKind = "github.pr.merge"
)

// Valid reports whether k is a known operation kind.
func (k OperationKind) Valid() bool {
	switch k {
	case OpKindCreatePR, OpKindUpdatePR, OpKindPostComment,
		OpKindSubmitReview, OpKindTriggerCheck, OpKindMergePR:
		return true
	}
	return false
}

// OperationState is the durable ledger state of an external operation.
type OperationState string

const (
	OpStatePending          OperationState = "pending"
	OpStateDuplicateChecked OperationState = "duplicate_checked"
	OpStateInFlight         OperationState = "in_flight"
	OpStateSucceeded        OperationState = "succeeded"
	OpStateFailed           OperationState = "failed"
	OpStateOutcomeUnknown   OperationState = "outcome_unknown"
)

// Valid reports whether s is a known operation ledger state.
func (s OperationState) Valid() bool {
	switch s {
	case OpStatePending, OpStateDuplicateChecked, OpStateInFlight,
		OpStateSucceeded, OpStateFailed, OpStateOutcomeUnknown:
		return true
	}
	return false
}

// DuplicateCheckRecord proves a remote duplicate lookup ran before create.
type DuplicateCheckRecord struct {
	Checked           bool      `json:"checked"`
	CheckedAt         time.Time `json:"checked_at,omitempty"`
	QueryFingerprint  string    `json:"query_fingerprint,omitempty"`
	MatchedExternalID string    `json:"matched_external_id,omitempty"`
	MatchedURL        string    `json:"matched_url,omitempty"`
}

// OperationRecord is one row in the idempotent operations ledger.
type OperationRecord struct {
	OperationID    string               `json:"operation_id"`
	IdempotencyKey string               `json:"idempotency_key"`
	Kind           OperationKind        `json:"kind"`
	Repo           string               `json:"repo"`
	HeadCommitSHA  string               `json:"head_commit_sha"`
	State          OperationState       `json:"state"`
	DuplicateCheck DuplicateCheckRecord `json:"duplicate_check"`
	ExternalID     string               `json:"external_id,omitempty"`
	ExternalURL    string               `json:"external_url,omitempty"`
	Attempts       int                  `json:"attempts"`
	LastError      string               `json:"last_error,omitempty"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
}

// Validate checks operation ledger record invariants.
func (o OperationRecord) Validate() error {
	if strings.TrimSpace(o.OperationID) == "" || strings.TrimSpace(o.IdempotencyKey) == "" ||
		!o.Kind.Valid() || !isValidRepoSlug(o.Repo) || !o.State.Valid() || o.Attempts < 0 {
		return ErrInvalidOperation
	}
	if !IsValidCommitSHA(o.HeadCommitSHA) {
		return ErrInvalidCommitSHA
	}
	return nil
}

// CanCreate enforces idempotency and mandatory duplicate-check-before-create.
// Only an operation in OpStateDuplicateChecked with a clean duplicate check may proceed.
func (o OperationRecord) CanCreate() error {
	if err := o.Validate(); err != nil {
		return err
	}
	if o.State == OpStateOutcomeUnknown {
		return ErrOutcomeUnknownRequiresReconcil
	}
	if o.State == OpStateSucceeded || strings.TrimSpace(o.ExternalID) != "" {
		return ErrOperationAlreadyApplied
	}
	if o.State == OpStateInFlight {
		return ErrOperationInFlight
	}
	if !o.DuplicateCheck.Checked || o.DuplicateCheck.CheckedAt.IsZero() ||
		strings.TrimSpace(o.DuplicateCheck.QueryFingerprint) == "" {
		return ErrDuplicateCheckRequired
	}
	if strings.TrimSpace(o.DuplicateCheck.MatchedExternalID) != "" {
		return ErrDuplicateAlreadyExists
	}
	if o.State != OpStateDuplicateChecked {
		return ErrDuplicateCheckRequired
	}
	return nil
}

// OperationLedger is the durable idempotency store owned by neowarpd.
type OperationLedger interface {
	GetByIdempotencyKey(ctx context.Context, key string) (OperationRecord, bool, error)
	RecordDuplicateCheck(ctx context.Context, opID string, check DuplicateCheckRecord) error
	BeginCreate(ctx context.Context, op OperationRecord) (OperationRecord, error)
	MarkResult(ctx context.Context, opID string, state OperationState, externalID, externalURL, errMsg string) error
}

// ReworkTrigger identifies why an automated rework round was requested.
type ReworkTrigger string

const (
	ReworkTriggerCIFailure     ReworkTrigger = "ci_failure"
	ReworkTriggerReviewChanges ReworkTrigger = "review_changes_requested"
	ReworkTriggerMergeConflict ReworkTrigger = "merge_conflict"
)

// Valid reports whether t is a known rework trigger.
func (t ReworkTrigger) Valid() bool {
	return t == ReworkTriggerCIFailure || t == ReworkTriggerReviewChanges || t == ReworkTriggerMergeConflict
}

// AutoReworkPolicy bounds automated rework rounds against PR feedback and CI.
type AutoReworkPolicy struct {
	Enabled                 bool            `json:"enabled"`
	MaxRounds               int             `json:"max_rounds"`
	MaxConsecutiveSameError int             `json:"max_consecutive_same_error"`
	Cooldown                time.Duration   `json:"cooldown"`
	RequireExactHeadSHA     bool            `json:"require_exact_head_sha"`
	PauseOnBudgetHit        bool            `json:"pause_on_budget_hit"`
	AllowedTriggers         []ReworkTrigger `json:"allowed_triggers"`
}

// DefaultAutoReworkPolicy returns the safe bounded auto-rework defaults.
func DefaultAutoReworkPolicy() AutoReworkPolicy {
	return AutoReworkPolicy{
		Enabled:                 true,
		MaxRounds:               3,
		MaxConsecutiveSameError: 2,
		Cooldown:                30 * time.Second,
		RequireExactHeadSHA:     true,
		PauseOnBudgetHit:        true,
		AllowedTriggers: []ReworkTrigger{
			ReworkTriggerCIFailure,
			ReworkTriggerReviewChanges,
		},
	}
}

// Validate checks that auto-rework remains bounded and SHA-bound.
func (p AutoReworkPolicy) Validate() error {
	if p.MaxRounds <= 0 || p.MaxRounds > HardMaxAutoReworkRounds {
		return ErrInvalidAutoReworkPolicy
	}
	if p.MaxConsecutiveSameError <= 0 || p.MaxConsecutiveSameError > p.MaxRounds {
		return ErrInvalidAutoReworkPolicy
	}
	if p.Cooldown < 0 {
		return ErrInvalidAutoReworkPolicy
	}
	if !p.RequireExactHeadSHA || !p.PauseOnBudgetHit {
		return ErrInvalidAutoReworkPolicy
	}
	for _, tr := range p.AllowedTriggers {
		if !tr.Valid() {
			return ErrInvalidAutoReworkPolicy
		}
	}
	return nil
}

// ReworkDenyReason explains why an auto-rework request was rejected or paused.
type ReworkDenyReason string

const (
	ReworkAllow                 ReworkDenyReason = ""
	ReworkDenyDisabled          ReworkDenyReason = "disabled"
	ReworkDenyTriggerNotAllowed ReworkDenyReason = "trigger_not_allowed"
	ReworkDenyStaleCommit       ReworkDenyReason = "stale_head_commit_sha"
	ReworkDenyMaxRoundsReached  ReworkDenyReason = "max_rounds_reached"
	ReworkDenyRepeatedError     ReworkDenyReason = "max_consecutive_same_error"
	ReworkDenyBudgetExhausted   ReworkDenyReason = "budget_exhausted"
	ReworkDenyCooldownActive    ReworkDenyReason = "cooldown_active"
)

// ReworkRequest carries inputs for evaluating one bounded auto-rework round.
type ReworkRequest struct {
	Trigger              ReworkTrigger `json:"trigger"`
	PRHeadCommitSHA      string        `json:"pr_head_commit_sha"`
	EventHeadCommitSHA   string        `json:"event_head_commit_sha"`
	CompletedRounds      int           `json:"completed_rounds"`
	ConsecutiveSameError int           `json:"consecutive_same_error"`
	BudgetExhausted      bool          `json:"budget_exhausted"`
	SinceLastRound       time.Duration `json:"since_last_round"`
}

// ReworkDecision is the outcome of evaluating AutoReworkPolicy.
type ReworkDecision struct {
	Allowed         bool             `json:"allowed"`
	RequireApproval bool             `json:"require_approval"`
	Reason          ReworkDenyReason `json:"reason,omitempty"`
}

// Evaluate determines whether an auto-rework round may proceed automatically.
func (p AutoReworkPolicy) Evaluate(req ReworkRequest) (ReworkDecision, error) {
	if err := p.Validate(); err != nil {
		return ReworkDecision{}, err
	}
	if req.CompletedRounds < 0 || req.ConsecutiveSameError < 0 || req.SinceLastRound < 0 {
		return ReworkDecision{}, ErrInvalidReworkRequest
	}
	if !p.Enabled {
		return ReworkDecision{Allowed: false, RequireApproval: true, Reason: ReworkDenyDisabled}, nil
	}
	if !req.Trigger.Valid() || !p.allowsTrigger(req.Trigger) {
		return ReworkDecision{Allowed: false, RequireApproval: true, Reason: ReworkDenyTriggerNotAllowed}, nil
	}
	if !IsValidCommitSHA(req.PRHeadCommitSHA) || !IsValidCommitSHA(req.EventHeadCommitSHA) ||
		req.PRHeadCommitSHA != req.EventHeadCommitSHA {
		return ReworkDecision{Allowed: false, RequireApproval: false, Reason: ReworkDenyStaleCommit}, nil
	}
	if req.BudgetExhausted {
		return ReworkDecision{Allowed: false, RequireApproval: true, Reason: ReworkDenyBudgetExhausted}, nil
	}
	if req.CompletedRounds >= p.MaxRounds {
		return ReworkDecision{Allowed: false, RequireApproval: true, Reason: ReworkDenyMaxRoundsReached}, nil
	}
	if req.ConsecutiveSameError >= p.MaxConsecutiveSameError {
		return ReworkDecision{Allowed: false, RequireApproval: true, Reason: ReworkDenyRepeatedError}, nil
	}
	if req.CompletedRounds > 0 && req.SinceLastRound < p.Cooldown {
		return ReworkDecision{Allowed: false, RequireApproval: false, Reason: ReworkDenyCooldownActive}, nil
	}
	return ReworkDecision{Allowed: true, RequireApproval: false, Reason: ReworkAllow}, nil
}

func (p AutoReworkPolicy) allowsTrigger(target ReworkTrigger) bool {
	for _, allowed := range p.AllowedTriggers {
		if allowed == target {
			return true
		}
	}
	return false
}
