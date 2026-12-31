// Package policy enforces NeoWarp Factory safety tiers, tool inspection, hooks,
// AST command guards, Ed25519 prompt signing, fail-closed skill scanning, and MCP/gh isolation.
package policy

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

// PolicyDecision represents the monotonic enforcement result of a safety evaluation.
type PolicyDecision string

const (
	DecisionAllow           PolicyDecision = "allow"
	DecisionRequireApproval PolicyDecision = "require_approval"
	DecisionDeny            PolicyDecision = "deny"
)

// ActionKind enumerates factory actions governed by the 3-tier safety matrix.
type ActionKind string

const (
	ActionPushBranch          ActionKind = "push_branch"
	ActionForcePush           ActionKind = "force_push"
	ActionCreateDraftPR       ActionKind = "create_draft_pr"
	ActionCreatePR            ActionKind = "create_pr"
	ActionMergePR             ActionKind = "merge_pr"
	ActionModifyProtectedFile ActionKind = "modify_protected_file"
	ActionModifyGitHooks      ActionKind = "modify_git_hooks"
	ActionRunAgentTool        ActionKind = "run_agent_tool"
	ActionPublishSafeOutput   ActionKind = "publish_safe_output"
	ActionUnlockQuota         ActionKind = "unlock_quota"
	ActionEvolveSkill         ActionKind = "evolve_skill"
)

// SafetyMatrix captures resolved permissions for an effective monotonic safety preset.
type SafetyMatrix struct {
	EffectivePreset                  model.SafetyPreset `json:"effective_preset"`
	AllowDirectPushFactoryBranch     bool               `json:"allow_direct_push_factory_branch"`
	AllowDirectDraftPR               bool               `json:"allow_direct_draft_pr"`
	RequireSafeOutputsForPublish     bool               `json:"require_safe_outputs_for_publish"`
	ZeroRemoteWriteCredsInWorkStages bool               `json:"zero_remote_write_creds_in_work_stages"`
	AllowProtectedBranchPush         bool               `json:"allow_protected_branch_push"`
	AllowForcePush                   bool               `json:"allow_force_push"`
	AllowPRMergeWithoutL3            bool               `json:"allow_pr_merge_without_l3"`
	AllowProtectedFileTampering      bool               `json:"allow_protected_file_tampering"`
	AllowUnrestrictedAgentTools      bool               `json:"allow_unrestricted_agent_tools"`
	RequireApprovalForDestructive    bool               `json:"require_approval_for_destructive"`
	RequireStrictImportPinning       bool               `json:"require_strict_import_pinning"`
}

// ActionRequest describes a proposed factory action evaluated against a SafetyMatrix.
type ActionRequest struct {
	Kind               ActionKind       `json:"kind"`
	Branch             string           `json:"branch,omitempty"`
	DefaultBranches    []string         `json:"default_branches,omitempty"`
	ProtectedBranches  []string         `json:"protected_branches,omitempty"`
	TargetPath         string           `json:"target_path,omitempty"`
	StageRole          string           `json:"stage_role,omitempty"`
	CallerKind         model.CallerKind `json:"caller_kind,omitempty"`
	HasL3HumanApproval bool             `json:"has_l3_human_approval,omitempty"`
}

// PolicyVerdict reports the enforcement decision, L3 requirement, and rule rationale.
type PolicyVerdict struct {
	Decision   PolicyDecision `json:"decision"`
	RequiresL3 bool           `json:"requires_l3,omitempty"`
	RuleID     string         `json:"rule_id"`
	Reason     string         `json:"reason"`
}

var defaultProtectedBranchNames = []string{"main", "master", "trunk", "develop"}

// ResolveEffectivePreset monotonically selects the strictest preset across global, factory, and repo layers.
func ResolveEffectivePreset(global, factoryOverride, repoDeclared model.SafetyPreset) model.SafetyPreset {
	return model.TightenSafetyPreset(global, factoryOverride, repoDeclared)
}

// MatrixForPreset resolves all non-empty presets monotonically and returns the governing SafetyMatrix.
func MatrixForPreset(presets ...model.SafetyPreset) SafetyMatrix {
	effective := model.TightenSafetyPreset(presets...)
	switch effective {
	case model.SafetyStrict:
		return SafetyMatrix{
			EffectivePreset:                  model.SafetyStrict,
			AllowDirectPushFactoryBranch:     false,
			AllowDirectDraftPR:               false,
			RequireSafeOutputsForPublish:     true,
			ZeroRemoteWriteCredsInWorkStages: true,
			AllowProtectedBranchPush:         false,
			AllowForcePush:                   false,
			AllowPRMergeWithoutL3:            false,
			AllowProtectedFileTampering:      false,
			AllowUnrestrictedAgentTools:      false,
			RequireApprovalForDestructive:    true,
			RequireStrictImportPinning:       true,
		}
	case model.SafetyPermissive:
		return SafetyMatrix{
			EffectivePreset:                  model.SafetyPermissive,
			AllowDirectPushFactoryBranch:     true,
			AllowDirectDraftPR:               true,
			RequireSafeOutputsForPublish:     false,
			ZeroRemoteWriteCredsInWorkStages: false,
			AllowProtectedBranchPush:         false,
			AllowForcePush:                   false,
			AllowPRMergeWithoutL3:            false,
			AllowProtectedFileTampering:      false,
			AllowUnrestrictedAgentTools:      true,
			RequireApprovalForDestructive:    false,
			RequireStrictImportPinning:       false,
		}
	default:
		return SafetyMatrix{
			EffectivePreset:                  model.SafetyBalanced,
			AllowDirectPushFactoryBranch:     true,
			AllowDirectDraftPR:               true,
			RequireSafeOutputsForPublish:     false,
			ZeroRemoteWriteCredsInWorkStages: false,
			AllowProtectedBranchPush:         false,
			AllowForcePush:                   false,
			AllowPRMergeWithoutL3:            false,
			AllowProtectedFileTampering:      false,
			AllowUnrestrictedAgentTools:      false,
			RequireApprovalForDestructive:    true,
			RequireStrictImportPinning:       false,
		}
	}
}

// IsFactoryBranch reports whether branch targets the isolated factory/* namespace.
func IsFactoryBranch(branch string) bool {
	b := normalizeBranchName(branch)
	return strings.HasPrefix(b, "factory/") && len(b) > len("factory/") && !strings.Contains(b, "..")
}

// IsDefaultOrProtectedBranch reports whether branch matches default or protected branch rules.
func IsDefaultOrProtectedBranch(branch string, defaultBranches, protectedBranches []string) bool {
	b := normalizeBranchName(branch)
	if b == "" {
		return true
	}
	if len(defaultBranches) == 0 {
		for _, def := range defaultProtectedBranchNames {
			if strings.EqualFold(b, def) {
				return true
			}
		}
	} else {
		for _, def := range defaultBranches {
			if d := normalizeBranchName(def); d != "" && strings.EqualFold(b, d) {
				return true
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(b), "release/") {
		return true
	}
	for _, pat := range protectedBranches {
		p := normalizeBranchName(pat)
		if p == "" {
			continue
		}
		if strings.EqualFold(b, p) {
			return true
		}
		if ok, err := path.Match(strings.ToLower(p), strings.ToLower(b)); err == nil && ok {
			return true
		}
		if strings.HasSuffix(p, "/*") && strings.HasPrefix(strings.ToLower(b), strings.ToLower(strings.TrimSuffix(p, "*"))) {
			return true
		}
	}
	return false
}

// IsGitHooksPath reports whether rawPath targets any .git/hooks location.
func IsGitHooksPath(rawPath string) bool {
	norm := normalizeRepoRelPath(rawPath)
	if norm == ".git/hooks" || strings.HasPrefix(norm, ".git/hooks/") {
		return true
	}
	return strings.Contains("/"+norm+"/", "/.git/hooks/")
}

// IsProtectedFilePath reports whether rawPath targets protected instruction, hook, or workflow files.
func IsProtectedFilePath(rawPath string) bool {
	norm := normalizeRepoRelPath(rawPath)
	if norm == "" {
		return false
	}
	if IsGitHooksPath(norm) {
		return true
	}
	lower := strings.ToLower(norm)
	base := path.Base(lower)
	switch base {
	case "agents.md", "claude.md", "codex.md", ".cursorrules":
		return true
	}
	for _, prefix := range []string{".agents/", ".claude/", ".codex/", ".cursor/", ".github/workflows/"} {
		trimmed := strings.TrimSuffix(prefix, "/")
		if lower == trimmed || strings.HasPrefix(lower, prefix) || strings.Contains("/"+lower, "/"+prefix) {
			return true
		}
	}
	return false
}

// EvaluateAction enforces the 3-tier safety matrix and non-overridable L3 redlines for req.
func EvaluateAction(m SafetyMatrix, req ActionRequest) PolicyVerdict {
	if !m.EffectivePreset.Valid() {
		m = MatrixForPreset(model.SafetyStrict)
	}
	l3Approved := req.HasL3HumanApproval && req.CallerKind != model.CallerBot
	if req.TargetPath != "" && IsGitHooksPath(req.TargetPath) {
		return PolicyVerdict{
			Decision:   DecisionDeny,
			RequiresL3: true,
			RuleID:     "REDLINE_GIT_HOOKS",
			Reason:     "modifying .git/hooks is strictly prohibited across all safety tiers",
		}
	}

	switch req.Kind {
	case ActionModifyGitHooks:
		return PolicyVerdict{
			Decision:   DecisionDeny,
			RequiresL3: true,
			RuleID:     "REDLINE_GIT_HOOKS",
			Reason:     "modifying .git/hooks is strictly prohibited across all safety tiers",
		}
	case ActionMergePR:
		if req.CallerKind == model.CallerBot {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "REDLINE_L3_BOT_MERGE",
				Reason:     "bots are permanently prohibited from merging pull requests (L3 human redline)",
			}
		}
		if !l3Approved {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "REDLINE_PR_MERGE_REQUIRES_L3",
				Reason:     "merging pull requests is hard-blocked without explicit L3 human approval",
			}
		}
		return PolicyVerdict{
			Decision:   DecisionAllow,
			RequiresL3: true,
			RuleID:     "L3_MERGE_APPROVED",
			Reason:     "pull request merge authorized by L3 human approval",
		}
	case ActionUnlockQuota, ActionEvolveSkill:
		if req.CallerKind == model.CallerBot {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "REDLINE_L3_BOT_FORBIDDEN",
				Reason:     "bots cannot authorize L3 quota unlocks or skill evolutions",
			}
		}
		if !l3Approved {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "REDLINE_L3_HUMAN_REQUIRED",
				Reason:     "action requires explicit L3 human approval across all safety tiers",
			}
		}
		return PolicyVerdict{
			Decision:   DecisionAllow,
			RequiresL3: true,
			RuleID:     "L3_HUMAN_APPROVED",
			Reason:     "L3 human approval verified",
		}
	case ActionModifyProtectedFile:
		if req.CallerKind == model.CallerBot {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "REDLINE_PROTECTED_FILE_BOT",
				Reason:     "bots cannot authorize modifications to protected instruction or workflow files",
			}
		}
		if m.EffectivePreset == model.SafetyPermissive && l3Approved {
			return PolicyVerdict{
				Decision:   DecisionAllow,
				RequiresL3: true,
				RuleID:     "PERMISSIVE_PROTECTED_FILE_L3",
				Reason:     "protected file edit authorized by L3 human approval",
			}
		}
		return PolicyVerdict{
			Decision:   DecisionDeny,
			RequiresL3: true,
			RuleID:     "PROTECTED_FILE_TAMPER_BLOCKED",
			Reason:     "modifying protected files (AGENTS.md, CLAUDE.md, .agents/, .github/workflows/) is blocked",
		}
	case ActionForcePush:
		if IsDefaultOrProtectedBranch(req.Branch, req.DefaultBranches, req.ProtectedBranches) {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "REDLINE_FORCE_PUSH_PROTECTED",
				Reason:     "force-pushing default or protected branches is strictly prohibited",
			}
		}
		if m.EffectivePreset != model.SafetyPermissive {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "FORCE_PUSH_BLOCKED",
				Reason:     "force push is hard-blocked under " + string(m.EffectivePreset) + " safety preset",
			}
		}
		if !l3Approved {
			return PolicyVerdict{
				Decision:   DecisionRequireApproval,
				RequiresL3: true,
				RuleID:     "FORCE_PUSH_APPROVAL_REQUIRED",
				Reason:     "force push requires explicit human approval even under permissive preset",
			}
		}
		return PolicyVerdict{
			Decision:   DecisionAllow,
			RequiresL3: true,
			RuleID:     "PERMISSIVE_FORCE_PUSH_APPROVED",
			Reason:     "non-protected force push approved by human",
		}
	case ActionPushBranch:
		if IsDefaultOrProtectedBranch(req.Branch, req.DefaultBranches, req.ProtectedBranches) {
			if l3Approved && m.EffectivePreset == model.SafetyPermissive {
				return PolicyVerdict{
					Decision:   DecisionAllow,
					RequiresL3: true,
					RuleID:     "PROTECTED_BRANCH_PUSH_L3_APPROVED",
					Reason:     "protected branch push authorized by L3 human approval",
				}
			}
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "PROTECTED_BRANCH_PUSH_BLOCKED",
				Reason:     "direct push to default or protected branch is hard-blocked",
			}
		}
		if m.RequireSafeOutputsForPublish || (m.ZeroRemoteWriteCredsInWorkStages && isWorkStageRole(req.StageRole)) {
			return PolicyVerdict{
				Decision: DecisionDeny,
				RuleID:   "STRICT_USE_SAFE_OUTPUTS",
				Reason:   "strict preset forbids direct git push from coding/review stages; route through safeoutputs",
			}
		}
		if IsFactoryBranch(req.Branch) && m.AllowDirectPushFactoryBranch {
			return PolicyVerdict{
				Decision: DecisionAllow,
				RuleID:   "FACTORY_BRANCH_PUSH_ALLOWED",
				Reason:   "push to factory/* branch allowed under " + string(m.EffectivePreset) + " preset",
			}
		}
		if m.EffectivePreset == model.SafetyPermissive {
			return PolicyVerdict{
				Decision: DecisionAllow,
				RuleID:   "PERMISSIVE_NON_PROTECTED_PUSH",
				Reason:   "push to non-protected branch allowed under permissive preset",
			}
		}
		return PolicyVerdict{
			Decision: DecisionRequireApproval,
			RuleID:   "NON_FACTORY_BRANCH_APPROVAL",
			Reason:   "push outside factory/* requires approval under balanced preset",
		}
	case ActionCreateDraftPR:
		if m.RequireSafeOutputsForPublish || (m.ZeroRemoteWriteCredsInWorkStages && isWorkStageRole(req.StageRole)) {
			return PolicyVerdict{
				Decision: DecisionDeny,
				RuleID:   "STRICT_DRAFT_PR_SAFE_OUTPUTS",
				Reason:   "strict preset routes all pull request creation through host safeoutputs",
			}
		}
		if m.AllowDirectDraftPR {
			return PolicyVerdict{
				Decision: DecisionAllow,
				RuleID:   "DRAFT_PR_ALLOWED",
				Reason:   "draft pull request creation allowed under " + string(m.EffectivePreset) + " preset",
			}
		}
		return PolicyVerdict{
			Decision: DecisionRequireApproval,
			RuleID:   "DRAFT_PR_APPROVAL",
			Reason:   "draft pull request requires approval",
		}
	case ActionCreatePR:
		if m.RequireSafeOutputsForPublish {
			return PolicyVerdict{
				Decision: DecisionDeny,
				RuleID:   "STRICT_PR_SAFE_OUTPUTS",
				Reason:   "strict preset routes pull request creation through host safeoutputs",
			}
		}
		if m.EffectivePreset == model.SafetyPermissive {
			return PolicyVerdict{
				Decision: DecisionAllow,
				RuleID:   "PERMISSIVE_PR_ALLOWED",
				Reason:   "pull request creation allowed under permissive preset",
			}
		}
		return PolicyVerdict{
			Decision: DecisionRequireApproval,
			RuleID:   "READY_PR_APPROVAL",
			Reason:   "ready-for-review pull request requires approval under balanced preset",
		}
	case ActionPublishSafeOutput:
		if isWorkStageRole(req.StageRole) {
			return PolicyVerdict{
				Decision: DecisionDeny,
				RuleID:   "SAFE_OUTPUT_HOST_ONLY",
				Reason:   "safe output publishing is restricted to privileged host scope",
			}
		}
		if req.Branch != "" && IsDefaultOrProtectedBranch(req.Branch, req.DefaultBranches, req.ProtectedBranches) && !l3Approved {
			return PolicyVerdict{
				Decision:   DecisionDeny,
				RequiresL3: true,
				RuleID:     "SAFE_OUTPUT_PROTECTED_BRANCH_L3",
				Reason:     "publishing to default or protected branch requires L3 human approval",
			}
		}
		return PolicyVerdict{
			Decision: DecisionAllow,
			RuleID:   "SAFE_OUTPUT_PUBLISH_ALLOWED",
			Reason:   "host safe output publish permitted",
		}
	case ActionRunAgentTool:
		if req.TargetPath != "" && IsProtectedFilePath(req.TargetPath) {
			return EvaluateAction(m, ActionRequest{
				Kind:               ActionModifyProtectedFile,
				TargetPath:         req.TargetPath,
				CallerKind:         req.CallerKind,
				HasL3HumanApproval: req.HasL3HumanApproval,
			})
		}
		if m.EffectivePreset == model.SafetyStrict {
			return PolicyVerdict{
				Decision: DecisionRequireApproval,
				RuleID:   "STRICT_TOOL_REVIEW",
				Reason:   "strict preset requires explicit review for unapproved mutating tool calls",
			}
		}
		return PolicyVerdict{
			Decision: DecisionAllow,
			RuleID:   "AGENT_TOOL_ALLOWED",
			Reason:   "agent tool allowed under " + string(m.EffectivePreset) + " preset",
		}
	default:
		return PolicyVerdict{
			Decision: DecisionDeny,
			RuleID:   "UNKNOWN_ACTION_FAIL_CLOSED",
			Reason:   "unknown action kind denied fail-closed",
		}
	}
}

func isWorkStageRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "coding", "coder", "implement", "worker", "review", "reviewer":
		return true
	default:
		return false
	}
}

func normalizeBranchName(branch string) string {
	b := strings.TrimSpace(branch)
	b = strings.TrimPrefix(b, "refs/heads/")
	b = strings.TrimPrefix(b, "refs/remotes/origin/")
	return b
}

func normalizeRepoRelPath(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	clean = strings.ReplaceAll(clean, "\\", "/")
	clean = filepath.ToSlash(clean)
	for strings.HasPrefix(clean, "./") {
		clean = strings.TrimPrefix(clean, "./")
	}
	clean = path.Clean(clean)
	clean = strings.TrimPrefix(clean, "/")
	if clean == "." {
		return ""
	}
	return clean
}
