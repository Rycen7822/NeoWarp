package safeoutputs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/policy"
)

// Credential and execution scopes enforced at the privileged host publisher boundary.
const (
	ScopeSafeOutputPublish = "safe_output_publish"
	ScopeCoding            = "coding"
	ScopeReview            = "review"
)

// Sentinel errors returned by privileged publish and OpenSWE workflow push guard checks.
var (
	ErrScopeForbidden    = errors.New("safeoutputs: credential lookup and publish forbidden outside host safe_output_publish scope")
	ErrDetectionBlocked  = errors.New("safeoutputs: threat or secret detector blocked publish")
	ErrPushGuardBlocked  = errors.New("safeoutputs: workflow push guard blocked push")
	ErrSecretUnavailable = errors.New("safeoutputs: required host publish secret unavailable")
	ErrInvalidGitRef     = errors.New("safeoutputs: invalid git branch or ref name")
)

var reSafeBranchName = regexp.MustCompile(`^[A-Za-z0-9._/@+-]+$`)

// SecretLookupFunc bridges host.secret.lookup strictly for short-lived privileged publish credentials.
type SecretLookupFunc func(ctx context.Context, scope, key, purpose string) (value string, found bool, err error)

// PublishExecutorFunc executes the verified push or PR creation using a short-lived host credential.
type PublishExecutorFunc func(ctx context.Context, execReq PublishExecution) (PublishExecutionResult, error)

// PushGuardRequest carries OpenSWE workflow_push_guard validation inputs.
type PushGuardRequest struct {
	Remote                string
	LocalSHA              string
	TargetBranch          string
	ExpectedRemoteSHA     string
	Force                 bool
	MergePR               bool
	SetUpstream           bool
	DefaultBranches       []string
	ProtectedBranches     []string
	ProtectedPathsTouched []string
	SafetyPreset          model.SafetyPreset
	CallerKind            model.CallerKind
	HasL3HumanApproval    bool
	StageScope            string
}

// PushGuardResult reports push guard authorization and hardened --force-with-lease arguments.
type PushGuardResult struct {
	Allowed      bool     `json:"allowed"`
	RequiresL3   bool     `json:"requires_l3,omitempty"`
	RuleID       string   `json:"rule_id"`
	Reason       string   `json:"reason"`
	SafePushArgs []string `json:"safe_push_args,omitempty"`
}

// ValidatePush enforces OpenSWE workflow_push_guard rules and generates exact --force-with-lease=<ref>:<sha> args.
func ValidatePush(req PushGuardRequest) PushGuardResult {
	scope := strings.ToLower(strings.TrimSpace(req.StageScope))
	if scope == ScopeCoding || scope == ScopeReview {
		preset := model.TightenSafetyPreset(req.SafetyPreset)
		if preset == model.SafetyStrict {
			return PushGuardResult{
				Allowed: false,
				RuleID:  "PUSH_STRICT_SCOPE_FORBIDDEN",
				Reason:  "coding/review stages cannot push directly under strict safety preset",
			}
		}
	}

	l3Human := req.HasL3HumanApproval && req.CallerKind != model.CallerBot
	if req.MergePR {
		if req.CallerKind == model.CallerBot {
			return PushGuardResult{
				Allowed:    false,
				RequiresL3: true,
				RuleID:     "PUSH_BOT_MERGE_FORBIDDEN",
				Reason:     "bots are permanently forbidden from merging PRs (L3 human redline)",
			}
		}
		if !l3Human {
			return PushGuardResult{
				Allowed:    false,
				RequiresL3: true,
				RuleID:     "PUSH_MERGE_REQUIRES_L3",
				Reason:     "PR merge is hard-blocked without explicit L3 human approval",
			}
		}
	}

	remote := strings.TrimSpace(req.Remote)
	if remote == "" {
		remote = "origin"
	}
	branch := strings.TrimPrefix(strings.TrimSpace(req.TargetBranch), "refs/heads/")
	if !isValidTargetBranch(branch) {
		return PushGuardResult{
			Allowed: false,
			RuleID:  "PUSH_INVALID_BRANCH",
			Reason:  fmt.Sprintf("%v: %q", ErrInvalidGitRef, req.TargetBranch),
		}
	}
	localSHA := strings.ToLower(strings.TrimSpace(req.LocalSHA))
	if localSHA != "" && !reHexSHA40.MatchString(localSHA) {
		return PushGuardResult{
			Allowed: false,
			RuleID:  "PUSH_INVALID_LOCAL_SHA",
			Reason:  "push must pin an immutable 40-char commit SHA",
		}
	}
	expectedRemoteSHA := strings.ToLower(strings.TrimSpace(req.ExpectedRemoteSHA))
	if expectedRemoteSHA != "" && !reHexSHA40.MatchString(expectedRemoteSHA) {
		return PushGuardResult{
			Allowed: false,
			RuleID:  "PUSH_INVALID_LEASE_SHA",
			Reason:  "expected remote lease SHA must be empty or a 40-char commit SHA",
		}
	}

	for _, p := range req.ProtectedPathsTouched {
		if policy.IsGitHooksPath(p) {
			return PushGuardResult{
				Allowed:    false,
				RequiresL3: true,
				RuleID:     "PUSH_GIT_HOOKS_FORBIDDEN",
				Reason:     "pushing .git/hooks modifications is strictly prohibited",
			}
		}
		if !l3Human {
			return PushGuardResult{
				Allowed:    false,
				RequiresL3: true,
				RuleID:     "PUSH_PROTECTED_PATH_REQUIRES_L3",
				Reason:     fmt.Sprintf("pushing protected path %q requires L3 human approval", p),
			}
		}
	}

	if policy.IsDefaultOrProtectedBranch(branch, req.DefaultBranches, req.ProtectedBranches) {
		if req.Force {
			return PushGuardResult{
				Allowed:    false,
				RequiresL3: true,
				RuleID:     "PUSH_FORCE_PROTECTED_FORBIDDEN",
				Reason:     "force-pushing default or protected branch is strictly prohibited",
			}
		}
		if !l3Human {
			return PushGuardResult{
				Allowed:    false,
				RequiresL3: true,
				RuleID:     "PUSH_PROTECTED_BRANCH_REQUIRES_L3",
				Reason:     fmt.Sprintf("pushing to default or protected branch %q requires L3 human approval", branch),
			}
		}
	}

	preset := model.TightenSafetyPreset(req.SafetyPreset)
	if req.Force && preset != model.SafetyPermissive && !l3Human {
		return PushGuardResult{
			Allowed:    false,
			RequiresL3: true,
			RuleID:     "PUSH_FORCE_BLOCKED",
			Reason:     "force push is hard-blocked under " + string(preset) + " safety preset without L3 human approval",
		}
	}

	pushArgs := []string{"push"}
	if req.SetUpstream {
		pushArgs = append(pushArgs, "--set-upstream")
	}
	if req.Force {
		pushArgs = append(pushArgs, fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", branch, expectedRemoteSHA))
		pushArgs = append(pushArgs, "--force-if-includes")
	}
	srcRef := "HEAD"
	if localSHA != "" {
		srcRef = localSHA
	}
	pushArgs = append(pushArgs, remote, fmt.Sprintf("%s:refs/heads/%s", srcRef, branch))
	return PushGuardResult{
		Allowed:      true,
		RuleID:       "PUSH_GUARD_PASSED",
		Reason:       "push arguments verified with immutable SHA and safe lease semantics",
		SafePushArgs: pushArgs,
	}
}

func isValidTargetBranch(branch string) bool {
	if branch == "" || branch == "HEAD" || strings.HasPrefix(branch, "-") || strings.Contains(branch, "..") {
		return false
	}
	if !reSafeBranchName.MatchString(branch) {
		return false
	}
	for _, seg := range strings.Split(branch, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// PublishRequest describes a host-side privileged safe-output publication request.
type PublishRequest struct {
	Scope              string
	SecretKey          string
	Buffer             *PatchBuffer
	Remote             string
	TargetBranch       string
	ExpectedRemoteSHA  string
	Force              bool
	MergePR            bool
	SetUpstream        bool
	DefaultBranches    []string
	ProtectedBranches  []string
	SafetyPreset       model.SafetyPreset
	CallerKind         model.CallerKind
	HasL3HumanApproval bool
}

// PublishExecution carries verified patch bytes, hardened git push args, and a short-lived token.
type PublishExecution struct {
	Buffer       *PatchBuffer
	TargetBranch string
	SafePushArgs []string
	SecretToken  string
}

// PublishExecutionResult captures remote references returned by the underlying publisher transport.
type PublishExecutionResult struct {
	PublishedRef string `json:"published_ref,omitempty"`
	PullRequest  string `json:"pull_request,omitempty"`
}

// PublishResult summarizes the completed safe-output publish verification and remote outcome.
type PublishResult struct {
	Published bool                   `json:"published"`
	PTIDigest string                 `json:"pti_digest"`
	Detection DetectionReport        `json:"detection"`
	PushGuard PushGuardResult        `json:"push_guard"`
	Execution PublishExecutionResult `json:"execution,omitempty"`
}

// PublisherConfig wires the independent Detector, host secret lookup, and transport executor.
type PublisherConfig struct {
	DetectorOpts DetectorOptions
	SecretLookup SecretLookupFunc
	Executor     PublishExecutorFunc
}

// Publisher enforces host-only credential isolation, PTI verification, threat detection, and workflow push guards.
type Publisher struct {
	detectorOpts DetectorOptions
	secretLookup SecretLookupFunc
	executor     PublishExecutorFunc
}

// NewPublisher creates a host-side privileged Safe Outputs Publisher.
func NewPublisher(cfg PublisherConfig) *Publisher {
	return &Publisher{
		detectorOpts: cfg.DetectorOpts,
		secretLookup: cfg.SecretLookup,
		executor:     cfg.Executor,
	}
}

// Publish validates scope, PTI, threat detection, and push guard before requesting a short-lived host secret.
func (p *Publisher) Publish(ctx context.Context, req PublishRequest) (PublishResult, error) {
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope != ScopeSafeOutputPublish {
		return PublishResult{}, fmt.Errorf("%w: got scope %q", ErrScopeForbidden, req.Scope)
	}
	if req.Buffer == nil {
		return PublishResult{}, fmt.Errorf("%w: nil patch buffer", ErrPTIMismatch)
	}

	detOpts := p.detectorOpts
	detOpts.HasL3HumanApproval = req.HasL3HumanApproval && req.CallerKind != model.CallerBot
	detector := NewDetector(detOpts)
	detReport, err := detector.Detect(ctx, req.Buffer)
	if err != nil {
		return PublishResult{PTIDigest: req.Buffer.PTIDigest, Detection: detReport}, err
	}
	if !detReport.Passed {
		return PublishResult{PTIDigest: req.Buffer.PTIDigest, Detection: detReport},
			fmt.Errorf("%w: %d finding(s)", ErrDetectionBlocked, len(detReport.Findings))
	}

	branch := strings.TrimSpace(req.TargetBranch)
	if branch == "" {
		branch = req.Buffer.TargetBranch
	}
	pushRes := ValidatePush(PushGuardRequest{
		Remote:                req.Remote,
		LocalSHA:              req.Buffer.HeadSHA,
		TargetBranch:          branch,
		ExpectedRemoteSHA:     req.ExpectedRemoteSHA,
		Force:                 req.Force,
		MergePR:               req.MergePR,
		SetUpstream:           req.SetUpstream,
		DefaultBranches:       req.DefaultBranches,
		ProtectedBranches:     req.ProtectedBranches,
		ProtectedPathsTouched: detReport.ProtectedPathsTouched,
		SafetyPreset:          req.SafetyPreset,
		CallerKind:            req.CallerKind,
		HasL3HumanApproval:    req.HasL3HumanApproval,
		StageScope:            ScopeSafeOutputPublish,
	})
	if !pushRes.Allowed {
		return PublishResult{
			PTIDigest: req.Buffer.PTIDigest,
			Detection: detReport,
			PushGuard: pushRes,
		}, fmt.Errorf("%w: %s", ErrPushGuardBlocked, pushRes.Reason)
	}

	if err := VerifyPTI(req.Buffer); err != nil {
		return PublishResult{
			PTIDigest: req.Buffer.PTIDigest,
			Detection: detReport,
			PushGuard: pushRes,
		}, err
	}

	if p.secretLookup == nil {
		return PublishResult{}, fmt.Errorf("%w: host.secret.lookup not configured", ErrSecretUnavailable)
	}
	secretKey := strings.TrimSpace(req.SecretKey)
	if secretKey == "" {
		secretKey = "github_token"
	}
	token, found, err := p.secretLookup(ctx, ScopeSafeOutputPublish, secretKey, "safe_output_publish")
	if err != nil {
		return PublishResult{}, fmt.Errorf("%w: %v", ErrSecretUnavailable, err)
	}
	if !found || strings.TrimSpace(token) == "" {
		return PublishResult{}, fmt.Errorf("%w: key %q not found", ErrSecretUnavailable, secretKey)
	}
	if p.executor == nil {
		return PublishResult{}, errors.New("safeoutputs: publish executor not configured")
	}

	execRes, err := p.executor(ctx, PublishExecution{
		Buffer:       req.Buffer,
		TargetBranch: branch,
		SafePushArgs: pushRes.SafePushArgs,
		SecretToken:  token,
	})
	token = ""
	if err != nil {
		return PublishResult{
			PTIDigest: req.Buffer.PTIDigest,
			Detection: detReport,
			PushGuard: pushRes,
		}, err
	}
	return PublishResult{
		Published: true,
		PTIDigest: req.Buffer.PTIDigest,
		Detection: detReport,
		PushGuard: pushRes,
		Execution: execRes,
	}, nil
}
