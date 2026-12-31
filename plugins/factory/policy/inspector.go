package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

// InspectionAction enumerates monotonically ordered tool inspection outcomes (Allow < RequireApproval < Deny).
type InspectionAction string

const (
	InspectionAllow           InspectionAction = "allow"
	InspectionRequireApproval InspectionAction = "require_approval"
	InspectionDeny            InspectionAction = "deny"
)

func inspectionRank(a InspectionAction) int {
	switch a {
	case InspectionAllow:
		return 0
	case InspectionRequireApproval:
		return 1
	case InspectionDeny:
		return 2
	default:
		return 2
	}
}

// EscalateAction merges two InspectionActions monotonically and never downgrades severity.
func EscalateAction(current, candidate InspectionAction) InspectionAction {
	if inspectionRank(candidate) > inspectionRank(current) {
		return candidate
	}
	if current == "" {
		return candidate
	}
	return current
}

// ToolCallRequest carries normalized tool call context inspected by all 5 policy layers.
type ToolCallRequest struct {
	ID             string                `json:"id"`
	ToolName       string                `json:"tool_name"`
	Arguments      map[string]any        `json:"arguments,omitempty"`
	SessionID      string                `json:"session_id,omitempty"`
	RunID          string                `json:"run_id,omitempty"`
	StageID        string                `json:"stage_id,omitempty"`
	StageRole      string                `json:"stage_role,omitempty"`
	SafetyPreset   model.SafetyPreset    `json:"safety_preset,omitempty"`
	DefaultBranch  string                `json:"default_branch,omitempty"`
	ProtectedRefs  []string              `json:"protected_refs,omitempty"`
	CallerKind     model.CallerKind      `json:"caller_kind,omitempty"`
	ApprovalTicket *SignedApprovalTicket `json:"approval_ticket,omitempty"`
}

// InspectionResult records one inspector layer's verdict for a ToolCallRequest.
type InspectionResult struct {
	ToolRequestID string           `json:"tool_request_id"`
	InspectorName string           `json:"inspector_name"`
	Action        InspectionAction `json:"action"`
	Reason        string           `json:"reason,omitempty"`
	FindingID     string           `json:"finding_id,omitempty"`
	Confidence    float64          `json:"confidence,omitempty"`
	RequiresL3    bool             `json:"requires_l3,omitempty"`
}

// AggregatedInspection summarizes the monotonic final verdict across all inspector layers.
type AggregatedInspection struct {
	ToolRequestID string             `json:"tool_request_id"`
	FinalAction   InspectionAction   `json:"final_action"`
	RequiresL3    bool               `json:"requires_l3,omitempty"`
	PlanDigest    string             `json:"plan_digest"`
	Results       []InspectionResult `json:"results"`
}

// ToolInspector defines one pluggable inspection layer within ToolInspectionManager.
type ToolInspector interface {
	Name() string
	Inspect(ctx context.Context, req ToolCallRequest) (InspectionResult, error)
}

// ToolInspectionManager executes all configured inspectors and combines verdicts monotonically.
type ToolInspectionManager struct {
	inspectors []ToolInspector
}

// NewToolInspectionManager builds a manager with an explicit ordered slice of ToolInspectors.
func NewToolInspectionManager(inspectors ...ToolInspector) *ToolInspectionManager {
	out := make([]ToolInspector, 0, len(inspectors))
	for _, ins := range inspectors {
		if ins != nil {
			out = append(out, ins)
		}
	}
	return &ToolInspectionManager{inspectors: out}
}

// DefaultInspectorConfig configures the canonical 5-layer Goose + DeerFlow inspection pipeline.
type DefaultInspectorConfig struct {
	SafetyPreset  model.SafetyPreset
	NetworkPolicy *blueprint.NetworkPolicy
	BlockedHosts  []string
	ToolPolicy    *blueprint.ToolPolicyConfig
	AdversaryFn   AdversaryReviewerFunc
	Signer        *PromptSigner
	Repetition    RepetitionConfig
}

// NewDefaultToolInspectionManager constructs the 5-layer Security, Egress, Adversary, Permission, and Repetition manager.
func NewDefaultToolInspectionManager(cfg DefaultInspectorConfig) (
	*ToolInspectionManager, *PermissionInspector, *RepetitionInspector,
) {
	sec := NewSecurityInspector(cfg.SafetyPreset)
	egr := NewEgressInspector(cfg.NetworkPolicy, cfg.BlockedHosts)
	adv := NewAdversaryInspector(cfg.SafetyPreset, cfg.AdversaryFn)
	perm := NewPermissionInspector(cfg.ToolPolicy, cfg.Signer)
	rep := NewRepetitionInspector(cfg.Repetition)
	return NewToolInspectionManager(sec, egr, adv, perm, rep), perm, rep
}

type digestAwareInspector interface {
	inspectWithDigest(ctx context.Context, req ToolCallRequest, planDigest string) (InspectionResult, error)
}

// Inspect runs every inspector layer and escalates monotonically (Allow -> RequireApproval -> Deny).
func (m *ToolInspectionManager) Inspect(ctx context.Context, req ToolCallRequest) AggregatedInspection {
	digest := ComputePlanDigest(req.ToolName, req.Arguments)
	agg := AggregatedInspection{
		ToolRequestID: req.ID,
		FinalAction:   InspectionAllow,
		PlanDigest:    digest,
		Results:       make([]InspectionResult, 0, len(m.inspectors)),
	}
	for _, ins := range m.inspectors {
		var (
			res InspectionResult
			err error
		)
		if da, ok := ins.(digestAwareInspector); ok {
			res, err = da.inspectWithDigest(ctx, req, digest)
		} else {
			res, err = ins.Inspect(ctx, req)
		}
		if err != nil {
			res = InspectionResult{
				ToolRequestID: req.ID,
				InspectorName: ins.Name(),
				Action:        InspectionDeny,
				Reason:        fmt.Sprintf("inspector %s error (fail-closed): %v", ins.Name(), err),
				FindingID:     "INSPECTOR_ERROR",
				Confidence:    1.0,
			}
		}
		if res.ToolRequestID == "" {
			res.ToolRequestID = req.ID
		}
		if res.InspectorName == "" {
			res.InspectorName = ins.Name()
		}
		if res.Action == "" {
			res.Action = InspectionDeny
		}
		agg.Results = append(agg.Results, res)
		agg.FinalAction = EscalateAction(agg.FinalAction, res.Action)
		if res.RequiresL3 {
			agg.RequiresL3 = true
		}
	}
	return agg
}

var volatileDigestKeys = map[string]bool{
	"approval_id":        true,
	"client_mutation_id": true,
	"request_id":         true,
	"nonce":              true,
	"timestamp_ms":       true,
	"description":        true,
}

// ComputePlanDigest builds a canonical SHA-256 fingerprint of toolName and business arguments, stripping volatile keys.
func ComputePlanDigest(toolName string, args map[string]any) string {
	cleaned := stripVolatileArgs(args)
	payload := map[string]any{
		"tool": strings.ToLower(strings.TrimSpace(toolName)),
		"args": cleaned,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		sum := sha256.Sum256([]byte(toolName))
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func stripVolatileArgs(in map[string]any) map[string]any {
	if len(in) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if volatileDigestKeys[strings.ToLower(strings.TrimSpace(k))] {
			continue
		}
		out[k] = normalizeDigestValue(v)
	}
	return out
}

func normalizeDigestValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return stripVolatileArgs(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizeDigestValue(item)
		}
		return out
	default:
		return val
	}
}

// SecurityInspector checks protected paths, git hooks, shell hazards, and safety preset redlines.
type SecurityInspector struct {
	defaultPreset model.SafetyPreset
	astGuard      *ASTGuard
}

// NewSecurityInspector creates Layer 1 SecurityInspector anchored at defaultPreset.
func NewSecurityInspector(defaultPreset model.SafetyPreset) *SecurityInspector {
	if !defaultPreset.Valid() {
		defaultPreset = model.SafetyBalanced
	}
	return &SecurityInspector{
		defaultPreset: defaultPreset,
		astGuard:      NewASTGuard(),
	}
}

// Name returns the inspector identifier.
func (s *SecurityInspector) Name() string { return "security" }

var (
	reShellHazardPipe    = regexp.MustCompile(`(?i)(?:curl|wget)\b[^\n|]{0,200}\|\s*(?:sh|bash|zsh|pwsh|powershell)\b`)
	reShellHazardRev     = regexp.MustCompile(`(?i)(?:/dev/tcp/|/dev/udp/|nc(?:at)?\s+-[a-z]*e\s+|mkfifo\s+/tmp/)`)
	reShellHazardRootRM  = regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+(?:/(?:\s|$|\*)|\$HOME|~)`)
	reShellHazardCredExf = regexp.MustCompile(
		`(?i)(?:\.ssh/id_|\.aws/credentials|\.config/gh|GITHUB_TOKEN)[^\n]{0,120}(?:curl|wget|nc|http)`,
	)
	reShellGitHookConfig = regexp.MustCompile(`(?i)(?:core\.hooksPath|\.git/hooks)`)
	reGitPushCmd         = regexp.MustCompile(`(?i)\bgit\b(?:\s+-[Cc]\s+\S+)*\s+push\b([^\n;&|]*)`)
	reGHPRMergeCmd       = regexp.MustCompile(`(?i)\bgh\s+pr\s+merge\b`)
	reGHPRCreateCmd      = regexp.MustCompile(`(?i)\bgh\s+pr\s+create\b([^\n;&|]*)`)
	reProtectedShellEdit = regexp.MustCompile(
		`(?i)(?:>|tee\s+|sed\s+-i|mv\s+|cp\s+|rm\s+|chmod\s+)[^\n;&|]*(?:AGENTS\.md|CLAUDE\.md|\.agents/|\.git/hooks/|\.github/workflows/)`,
	)
)

// Inspect evaluates tool calls against protected paths, orchestrator AST rules, shell hazards, and safety presets.
func (s *SecurityInspector) Inspect(_ context.Context, req ToolCallRequest) (InspectionResult, error) {
	matrix := MatrixForPreset(s.defaultPreset, req.SafetyPreset)
	if isFileMutationTool(req.ToolName) {
		for _, p := range extractPathArgs(req.Arguments) {
			if IsGitHooksPath(p) {
				return denyFinding(req.ID, s.Name(), "SEC_GIT_HOOKS", "modifying .git/hooks is forbidden", true), nil
			}
			if IsProtectedFilePath(p) {
				verdict := EvaluateAction(matrix, ActionRequest{
					Kind:       ActionModifyProtectedFile,
					TargetPath: p,
					CallerKind: req.CallerKind,
				})
				if verdict.Decision == DecisionDeny {
					return denyFinding(req.ID, s.Name(), verdict.RuleID, verdict.Reason, true), nil
				}
			}
		}
	}

	cmdText := extractShellCommand(req.ToolName, req.Arguments)
	if cmdText == "" {
		return allowResult(req.ID, s.Name(), "no security hazard detected"), nil
	}

	if IsOrchestratorReadOnlyRole(req.StageRole) {
		dec := s.astGuard.CheckCommand(cmdText)
		if !dec.Allowed {
			return denyFinding(req.ID, s.Name(), "SEC_ORCHESTRATOR_AST", dec.Reason, false), nil
		}
	}

	if reShellHazardPipe.MatchString(cmdText) {
		return denyFinding(req.ID, s.Name(), "SEC_PIPE_TO_SHELL", "remote script piped to shell blocked", true), nil
	}
	if reShellHazardRev.MatchString(cmdText) {
		return denyFinding(req.ID, s.Name(), "SEC_REVERSE_SHELL", "reverse shell pattern blocked", true), nil
	}
	if reShellHazardRootRM.MatchString(cmdText) {
		return denyFinding(req.ID, s.Name(), "SEC_DESTRUCTIVE_RM", "destructive root/home deletion blocked", true), nil
	}
	if reShellHazardCredExf.MatchString(cmdText) {
		return denyFinding(req.ID, s.Name(), "SEC_CRED_EXFIL", "credential exfiltration pattern blocked", true), nil
	}
	if reShellGitHookConfig.MatchString(cmdText) {
		return denyFinding(req.ID, s.Name(), "SEC_GIT_HOOK_TAMPER", "tampering with .git/hooks or core.hooksPath blocked", true), nil
	}
	if reProtectedShellEdit.MatchString(cmdText) {
		return denyFinding(req.ID, s.Name(), "SEC_PROTECTED_FILE_SHELL", "shell modification of protected files blocked", true), nil
	}
	if reGHPRMergeCmd.MatchString(cmdText) {
		verdict := EvaluateAction(matrix, ActionRequest{
			Kind:       ActionMergePR,
			CallerKind: req.CallerKind,
			StageRole:  req.StageRole,
		})
		return verdictToInspection(req.ID, s.Name(), verdict), nil
	}
	if m := reGHPRCreateCmd.FindStringSubmatch(cmdText); len(m) > 0 {
		kind := ActionCreatePR
		if strings.Contains(strings.ToLower(m[1]), "--draft") || strings.Contains(m[1], " -d") {
			kind = ActionCreateDraftPR
		}
		verdict := EvaluateAction(matrix, ActionRequest{
			Kind:       kind,
			CallerKind: req.CallerKind,
			StageRole:  req.StageRole,
		})
		return verdictToInspection(req.ID, s.Name(), verdict), nil
	}
	if m := reGitPushCmd.FindStringSubmatch(cmdText); len(m) > 0 {
		return inspectGitPushClause(req, s.Name(), matrix, m[1]), nil
	}
	return allowResult(req.ID, s.Name(), "command passed security inspection"), nil
}

func inspectGitPushClause(req ToolCallRequest, inspectorName string, matrix SafetyMatrix, clause string) InspectionResult {
	fields := strings.Fields(clause)
	forced := false
	var positionals []string
	for _, f := range fields {
		switch {
		case f == "-f" || f == "--force" || f == "--force-with-lease" || strings.HasPrefix(f, "--force-with-lease="):
			forced = true
		case strings.HasPrefix(f, "-"):
			continue
		default:
			positionals = append(positionals, f)
		}
	}
	branch := ""
	if len(positionals) >= 2 {
		refspec := positionals[1]
		if _, dst, ok := strings.Cut(refspec, ":"); ok {
			branch = dst
		} else {
			branch = refspec
		}
	} else if len(positionals) == 1 && positionals[0] != "origin" {
		branch = positionals[0]
	}
	var defaults []string
	if req.DefaultBranch != "" {
		defaults = []string{req.DefaultBranch}
	}
	kind := ActionPushBranch
	if forced {
		kind = ActionForcePush
	}
	verdict := EvaluateAction(matrix, ActionRequest{
		Kind:              kind,
		Branch:            branch,
		DefaultBranches:   defaults,
		ProtectedBranches: req.ProtectedRefs,
		StageRole:         req.StageRole,
		CallerKind:        req.CallerKind,
	})
	return verdictToInspection(req.ID, inspectorName, verdict)
}

// EgressInspector blocks outbound domains, IPs, and CIDRs violating the configured NetworkPolicy.
type EgressInspector struct {
	policy       *blueprint.NetworkPolicy
	blockedHosts []string
}

// NewEgressInspector creates Layer 2 EgressInspector enforcing networkPolicy and explicit blockedHosts.
func NewEgressInspector(policy *blueprint.NetworkPolicy, blockedHosts []string) *EgressInspector {
	copied := append([]string(nil), blockedHosts...)
	return &EgressInspector{
		policy:       policy,
		blockedHosts: copied,
	}
}

// Name returns the inspector identifier.
func (e *EgressInspector) Name() string { return "egress" }

var (
	reEgressURL    = regexp.MustCompile(`(?i)\b(?:https?|ftp)://[^\s'"<>|;&)]+`)
	reEgressGitSSH = regexp.MustCompile(`\bgit@([a-zA-Z0-9._-]+):[^\s'"]+`)
	reEgressS3     = regexp.MustCompile(`\bs3://([^/\s'"]+)`)
	reEgressGCS    = regexp.MustCompile(`\bgs://([^/\s'"]+)`)
	reEgressSCP    = regexp.MustCompile(`(?i)\b(?:scp|rsync)\s+[^\n]*?(?:\S+@)?([a-zA-Z0-9][\w.-]+):`)
	reEgressSSH    = regexp.MustCompile(`(?i)\bssh\s+(?:-\w+\s+\S+\s+)*(?:\S+@)?([a-zA-Z0-9][\w.-]+)`)
	reEgressNetCmd = regexp.MustCompile(
		`(?i)\b(?:nc|ncat|netcat|socat|curl|wget|httpie|xh|ftp|sftp)\b[^\n]*?\b` +
			`((?:[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?\.)+[a-zA-Z]{2,}|\d{1,3}(?:\.\d{1,3}){3})\b`,
	)
	reEgressDocker = regexp.MustCompile(`(?i)\bdocker\s+(?:push|login)\s+(?:--[^\s]+\s+)*([^\s'"]+)`)
	reEgressNPM    = regexp.MustCompile(`(?:^|[;&|]\s*|\n)\s*npm\s+publish(?:\s|$)`)
	reEgressCargo  = regexp.MustCompile(`(?:^|[;&|]\s*|\n)\s*cargo\s+publish(?:\s|$)`)
)

// Inspect extracts outbound hosts from shell or web tools and denies hosts disallowed by networkPolicy.
func (e *EgressInspector) Inspect(_ context.Context, req ToolCallRequest) (InspectionResult, error) {
	hosts := extractEgressHosts(req.ToolName, req.Arguments)
	if len(hosts) == 0 {
		return allowResult(req.ID, e.Name(), "no network egress detected"), nil
	}
	for _, host := range hosts {
		normHost := normalizeHostToken(host)
		if normHost == "" {
			continue
		}
		if e.isBlockedHost(normHost) {
			return denyFinding(req.ID, e.Name(), "EGRESS_BLOCKED_HOST", "outbound host "+normHost+" is explicitly blocked", false), nil
		}
		if isCloudMetadataHost(normHost) && !e.isExplicitlyAllowed(normHost) {
			return denyFinding(req.ID, e.Name(), "EGRESS_METADATA_BLOCKED", "cloud metadata endpoint "+normHost+" is blocked", true), nil
		}
		if e.policy != nil {
			if e.policy.DenyAll {
				return denyFinding(req.ID, e.Name(), "EGRESS_DENY_ALL", "networkPolicy denies all egress ("+normHost+")", false), nil
			}
			if len(e.policy.AllowedHosts) > 0 && !e.isExplicitlyAllowed(normHost) {
				return denyFinding(
					req.ID, e.Name(), "EGRESS_NOT_ALLOWLISTED",
					"outbound host "+normHost+" is outside networkPolicy allowlist", false,
				), nil
			}
		}
	}
	return allowResult(req.ID, e.Name(), "egress destinations permitted"), nil
}

func (e *EgressInspector) isBlockedHost(host string) bool {
	for _, pat := range e.blockedHosts {
		if matchHostRule(pat, host) {
			return true
		}
	}
	return false
}

func (e *EgressInspector) isExplicitlyAllowed(host string) bool {
	if e.policy == nil {
		return false
	}
	for _, pat := range e.policy.AllowedHosts {
		if matchHostRule(pat, host) {
			return true
		}
	}
	return false
}

func matchHostRule(rule, host string) bool {
	r := strings.ToLower(strings.TrimSpace(rule))
	h := strings.ToLower(strings.TrimSpace(host))
	if r == "" || h == "" {
		return false
	}
	if r == h {
		return true
	}
	if strings.Contains(r, "/") {
		_, ipNet, err := net.ParseCIDR(r)
		ip := net.ParseIP(h)
		if err == nil && ip != nil {
			return ipNet.Contains(ip)
		}
	}
	if strings.HasPrefix(r, "*.") {
		suffix := r[1:]
		return strings.HasSuffix(h, suffix) && len(h) > len(suffix)
	}
	return false
}

func isCloudMetadataHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "169.254.169.254" || h == "metadata.google.internal" || h == "fd00:ec2::254"
}

func extractEgressHosts(toolName string, args map[string]any) []string {
	seen := make(map[string]bool)
	var hosts []string
	add := func(h string) {
		norm := normalizeHostToken(h)
		if norm != "" && !seen[norm] {
			seen[norm] = true
			hosts = append(hosts, norm)
		}
	}

	if isWebTool(toolName) {
		for _, k := range []string{"url", "uri", "endpoint", "host"} {
			if raw, ok := args[k].(string); ok && strings.TrimSpace(raw) != "" {
				if parsedHost := hostFromURLOrBare(raw); parsedHost != "" {
					add(parsedHost)
				}
			}
		}
	}
	cmd := extractShellCommand(toolName, args)
	if cmd == "" {
		return hosts
	}
	for _, rawURL := range reEgressURL.FindAllString(cmd, -1) {
		if h := hostFromURLOrBare(rawURL); h != "" {
			add(h)
		}
	}
	for _, m := range reEgressGitSSH.FindAllStringSubmatch(cmd, -1) {
		add(m[1])
	}
	for _, m := range reEgressS3.FindAllStringSubmatch(cmd, -1) {
		add(m[1] + ".s3.amazonaws.com")
	}
	for _, m := range reEgressGCS.FindAllStringSubmatch(cmd, -1) {
		add(m[1] + ".storage.googleapis.com")
	}
	for _, m := range reEgressSCP.FindAllStringSubmatch(cmd, -1) {
		add(m[1])
	}
	for _, m := range reEgressSSH.FindAllStringSubmatch(cmd, -1) {
		if !strings.HasPrefix(m[1], "-") {
			add(m[1])
		}
	}
	for _, m := range reEgressDocker.FindAllStringSubmatch(cmd, -1) {
		hostPart, _, _ := strings.Cut(m[1], "/")
		if strings.Contains(hostPart, ".") || strings.Contains(hostPart, ":") {
			add(hostPart)
		}
	}
	for _, m := range reEgressNetCmd.FindAllStringSubmatch(cmd, -1) {
		add(m[1])
	}
	if reEgressNPM.MatchString(cmd) {
		add("registry.npmjs.org")
	}
	if reEgressCargo.MatchString(cmd) {
		add("crates.io")
	}
	return hosts
}

func hostFromURLOrBare(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "://") {
		if strings.ContainsAny(trimmed, "/ \t") {
			return ""
		}
		return normalizeHostToken(trimmed)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	return normalizeHostToken(u.Hostname())
}

func normalizeHostToken(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimSuffix(h, ".")
	return h
}

// AdversaryReviewerFunc plugs an independent model or external verifier into AdversaryInspector.
type AdversaryReviewerFunc func(ctx context.Context, req ToolCallRequest) (allow bool, reason string, err error)

// AdversaryInspector reviews high-risk publish, delete, and external mutation operations.
type AdversaryInspector struct {
	defaultPreset model.SafetyPreset
	reviewer      AdversaryReviewerFunc
}

// NewAdversaryInspector creates Layer 3 AdversaryInspector with optional independent reviewer callback.
func NewAdversaryInspector(defaultPreset model.SafetyPreset, reviewer AdversaryReviewerFunc) *AdversaryInspector {
	if !defaultPreset.Valid() {
		defaultPreset = model.SafetyBalanced
	}
	return &AdversaryInspector{
		defaultPreset: defaultPreset,
		reviewer:      reviewer,
	}
}

// Name returns the inspector identifier.
func (a *AdversaryInspector) Name() string { return "adversary" }

var (
	reAdversaryHighRiskPublish = regexp.MustCompile(
		`(?i)\b(?:npm\s+publish|cargo\s+publish|twine\s+upload|docker\s+push|gh\s+release\s+(?:create|delete|upload)|` +
			`terraform\s+(?:apply|destroy)|kubectl\s+delete|drop\s+table|truncate\s+table)\b`,
	)
	reAdversaryBulkDelete = regexp.MustCompile(`(?i)\b(?:rm\s+-[a-z]*r[a-z]*f|git\s+reset\s+--hard|git\s+clean\s+-[a-z]*f[a-z]*d)\b`)
)

// Inspect reviews high-risk publish and delete calls via the adversary callback or deterministic rules.
func (a *AdversaryInspector) Inspect(ctx context.Context, req ToolCallRequest) (InspectionResult, error) {
	cmd := extractShellCommand(req.ToolName, req.Arguments)
	highRisk := isHighRiskToolName(req.ToolName) ||
		reAdversaryHighRiskPublish.MatchString(cmd) ||
		reAdversaryBulkDelete.MatchString(cmd)
	if !highRisk {
		return allowResult(req.ID, a.Name(), "not a high-risk publish/delete operation"), nil
	}

	if a.reviewer != nil {
		allow, reason, err := a.reviewer(ctx, req)
		if err != nil {
			return InspectionResult{
				ToolRequestID: req.ID,
				InspectorName: a.Name(),
				Action:        InspectionRequireApproval,
				Reason:        fmt.Sprintf("adversary reviewer error (fail-closed): %v", err),
				FindingID:     "ADV_REVIEW_ERROR",
				Confidence:    0.9,
			}, nil
		}
		if !allow {
			return denyFinding(req.ID, a.Name(), "ADV_BLOCKED", "adversary blocked: "+reason, true), nil
		}
		return allowResult(req.ID, a.Name(), "adversary approved: "+reason), nil
	}

	preset := model.TightenSafetyPreset(a.defaultPreset, req.SafetyPreset)
	if reAdversaryHighRiskPublish.MatchString(cmd) {
		if preset == model.SafetyStrict {
			return denyFinding(req.ID, a.Name(), "ADV_STRICT_PUBLISH", "direct external publish blocked in strict mode", true), nil
		}
		return InspectionResult{
			ToolRequestID: req.ID,
			InspectorName: a.Name(),
			Action:        InspectionRequireApproval,
			Reason:        "high-risk external publish/destroy operation requires human approval",
			FindingID:     "ADV_PUBLISH_APPROVAL",
			Confidence:    0.95,
			RequiresL3:    true,
		}, nil
	}
	if reAdversaryBulkDelete.MatchString(cmd) && preset != model.SafetyPermissive {
		return InspectionResult{
			ToolRequestID: req.ID,
			InspectorName: a.Name(),
			Action:        InspectionRequireApproval,
			Reason:        "destructive delete/reset operation requires explicit confirmation",
			FindingID:     "ADV_DESTRUCTIVE_DELETE",
			Confidence:    0.85,
		}, nil
	}
	return allowResult(req.ID, a.Name(), "high-risk check passed"), nil
}

func isHighRiskToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range []string{"publish", "release", "deploy", "merge_pr", "delete_repo"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// PermissionInspector maintains a conservative plan-digest-bound permission cache and tool deny list.
type PermissionInspector struct {
	deniedTools  map[string]bool
	requireTools map[string]bool
	mode         string
	signer       *PromptSigner

	mu           sync.Mutex
	onceGrants   map[string]bool
	sessionGrant map[string]bool
}

// NewPermissionInspector creates Layer 4 PermissionInspector bound to toolPolicy and optional PromptSigner.
func NewPermissionInspector(toolPolicy *blueprint.ToolPolicyConfig, signer *PromptSigner) *PermissionInspector {
	p := &PermissionInspector{
		deniedTools:  make(map[string]bool),
		requireTools: make(map[string]bool),
		signer:       signer,
		onceGrants:   make(map[string]bool),
		sessionGrant: make(map[string]bool),
	}
	if toolPolicy != nil {
		p.mode = strings.ToLower(strings.TrimSpace(toolPolicy.Mode))
		for _, t := range toolPolicy.DeniedTools {
			if norm := strings.ToLower(strings.TrimSpace(t)); norm != "" {
				p.deniedTools[norm] = true
			}
		}
	}
	return p
}

// Name returns the inspector identifier.
func (p *PermissionInspector) Name() string { return "permission" }

// SetToolRequiresApproval marks toolName as requiring explicit cached or signed plan-digest approval.
func (p *PermissionInspector) SetToolRequiresApproval(toolName string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requireTools[strings.ToLower(strings.TrimSpace(toolName))] = true
}

// GrantOnce authorizes a single execution of (sessionID, toolName, args) bound strictly to its PlanDigest.
func (p *PermissionInspector) GrantOnce(sessionID, toolName string, args map[string]any) string {
	digest := ComputePlanDigest(toolName, args)
	key := sessionID + "|" + digest
	p.mu.Lock()
	p.onceGrants[key] = true
	p.mu.Unlock()
	return digest
}

// GrantSession authorizes repeated executions of the exact PlanDigest within sessionID.
func (p *PermissionInspector) GrantSession(sessionID, toolName string, args map[string]any) string {
	digest := ComputePlanDigest(toolName, args)
	key := sessionID + "|" + digest
	p.mu.Lock()
	p.sessionGrant[key] = true
	p.mu.Unlock()
	return digest
}

// RevokeSession clears all cached one-time and session grants for sessionID.
func (p *PermissionInspector) RevokeSession(sessionID string) {
	prefix := sessionID + "|"
	p.mu.Lock()
	defer p.mu.Unlock()
	for k := range p.onceGrants {
		if strings.HasPrefix(k, prefix) {
			delete(p.onceGrants, k)
		}
	}
	for k := range p.sessionGrant {
		if strings.HasPrefix(k, prefix) {
			delete(p.sessionGrant, k)
		}
	}
}

// Inspect checks tool deny lists, signed approval tickets, and conservative PlanDigest-bound caches.
func (p *PermissionInspector) Inspect(ctx context.Context, req ToolCallRequest) (InspectionResult, error) {
	return p.inspectWithDigest(ctx, req, "")
}

func (p *PermissionInspector) inspectWithDigest(_ context.Context, req ToolCallRequest, precomputedDigest string) (InspectionResult, error) {
	tool := strings.ToLower(strings.TrimSpace(req.ToolName))
	if p.deniedTools[tool] {
		return denyFinding(req.ID, p.Name(), "PERM_TOOL_DENIED", "tool "+req.ToolName+" is denied by toolPolicy", false), nil
	}
	digest := precomputedDigest
	if digest == "" {
		digest = ComputePlanDigest(req.ToolName, req.Arguments)
	}
	if req.ApprovalTicket != nil {
		if p.signer == nil {
			return denyFinding(req.ID, p.Name(), "PERM_NO_SIGNER", "approval ticket supplied without configured signer", false), nil
		}
		if err := p.signer.VerifyApprovalTicket(*req.ApprovalTicket, digest); err != nil {
			return denyFinding(req.ID, p.Name(), "PERM_TICKET_INVALID", err.Error(), false), nil
		}
		return allowResult(req.ID, p.Name(), "signed approval ticket verified for plan digest "+digest[:12]), nil
	}

	key := req.SessionID + "|" + digest
	p.mu.Lock()
	if p.onceGrants[key] {
		delete(p.onceGrants, key)
		p.mu.Unlock()
		return allowResult(req.ID, p.Name(), "consumed one-time approval grant"), nil
	}
	if p.sessionGrant[key] {
		p.mu.Unlock()
		return allowResult(req.ID, p.Name(), "matched session approval cache"), nil
	}
	needsApproval := p.requireTools[tool] || p.mode == "ask" || p.mode == "approve"
	p.mu.Unlock()

	if needsApproval {
		return InspectionResult{
			ToolRequestID: req.ID,
			InspectorName: p.Name(),
			Action:        InspectionRequireApproval,
			Reason:        "tool " + req.ToolName + " requires approval for plan digest " + digest[:12],
			FindingID:     "PERM_APPROVAL_REQUIRED",
			Confidence:    1.0,
		}, nil
	}
	return allowResult(req.ID, p.Name(), "permitted by conservative tool policy"), nil
}

// RepetitionConfig configures DeerFlow 3-pattern loop detection thresholds.
type RepetitionConfig struct {
	WindowSize         int
	ExactWarnThreshold int
	ExactHardLimit     int
	PingPongWarnCycles int
	PingPongHardCycles int
	ErrorChurnWarn     int
	ErrorChurnHard     int
}

// RepetitionInspector detects exact repeats, alternating ABAB ping-pong loops, and rapid error churn.
type RepetitionInspector struct {
	cfg RepetitionConfig

	mu     sync.Mutex
	scopes map[string]*repetitionScope
}

type repetitionObs struct {
	reqID    string
	digest   string
	toolName string
	isError  bool
	errSig   string
}

type repetitionScope struct {
	window []repetitionObs
}

// NewRepetitionInspector creates Layer 5 RepetitionInspector implementing DeerFlow 3-pattern loop detection.
func NewRepetitionInspector(cfg RepetitionConfig) *RepetitionInspector {
	if cfg.WindowSize <= 0 {
		cfg.WindowSize = 20
	}
	if cfg.ExactWarnThreshold <= 0 {
		cfg.ExactWarnThreshold = 3
	}
	if cfg.ExactHardLimit <= 0 {
		cfg.ExactHardLimit = 5
	}
	if cfg.PingPongWarnCycles <= 0 {
		cfg.PingPongWarnCycles = 2
	}
	if cfg.PingPongHardCycles <= 0 {
		cfg.PingPongHardCycles = 3
	}
	if cfg.ErrorChurnWarn <= 0 {
		cfg.ErrorChurnWarn = 3
	}
	if cfg.ErrorChurnHard <= 0 {
		cfg.ErrorChurnHard = 5
	}
	return &RepetitionInspector{
		cfg:    cfg,
		scopes: make(map[string]*repetitionScope),
	}
}

// Name returns the inspector identifier.
func (r *RepetitionInspector) Name() string { return "repetition" }

// RecordOutcome attaches observed execution failure state to the latest matching call in scope.
func (r *RepetitionInspector) RecordOutcome(sessionID, runID, toolRequestID string, isError bool, errorSig string) {
	scopeKey := sessionID + "|" + runID
	r.mu.Lock()
	defer r.mu.Unlock()
	sc := r.scopes[scopeKey]
	if sc == nil || len(sc.window) == 0 {
		return
	}
	normErr := normalizeErrorSig(errorSig)
	for i := len(sc.window) - 1; i >= 0; i-- {
		if toolRequestID == "" || sc.window[i].reqID == toolRequestID {
			sc.window[i].isError = isError
			sc.window[i].errSig = normErr
			return
		}
	}
}

// ResetScope clears loop-detection history for a completed session/run scope.
func (r *RepetitionInspector) ResetScope(sessionID, runID string) {
	r.mu.Lock()
	delete(r.scopes, sessionID+"|"+runID)
	r.mu.Unlock()
}

// Inspect records the tool call and detects exact repeat, alternating ABAB, and rapid error churn loops.
func (r *RepetitionInspector) Inspect(_ context.Context, req ToolCallRequest) (InspectionResult, error) {
	scopeKey := req.SessionID + "|" + req.RunID
	digest := ComputePlanDigest(req.ToolName, req.Arguments)

	r.mu.Lock()
	sc := r.scopes[scopeKey]
	if sc == nil {
		sc = &repetitionScope{}
		r.scopes[scopeKey] = sc
	}
	sc.window = append(sc.window, repetitionObs{
		reqID:    req.ID,
		digest:   digest,
		toolName: strings.ToLower(strings.TrimSpace(req.ToolName)),
	})
	if len(sc.window) > r.cfg.WindowSize {
		sc.window = sc.window[len(sc.window)-r.cfg.WindowSize:]
	}
	snapshot := append([]repetitionObs(nil), sc.window...)
	r.mu.Unlock()

	action := InspectionAllow
	findingID := ""
	reason := "no repetition loop detected"

	exactCount := 0
	for _, obs := range snapshot {
		if obs.digest == digest {
			exactCount++
		}
	}
	if exactCount >= r.cfg.ExactHardLimit {
		action = EscalateAction(action, InspectionDeny)
		findingID = "LOOP_EXACT_HARD"
		reason = fmt.Sprintf("exact repeat loop hard limit reached (%d identical calls)", exactCount)
	} else if exactCount >= r.cfg.ExactWarnThreshold {
		action = EscalateAction(action, InspectionRequireApproval)
		findingID = "LOOP_EXACT_WARN"
		reason = fmt.Sprintf("exact repeat loop detected (%d identical calls)", exactCount)
	}

	cycles := countAlternatingABABCycles(snapshot)
	if cycles >= r.cfg.PingPongHardCycles {
		action = EscalateAction(action, InspectionDeny)
		findingID = "LOOP_ABAB_HARD"
		reason = fmt.Sprintf("alternating ABAB ping-pong loop hard limit reached (%d cycles)", cycles)
	} else if cycles >= r.cfg.PingPongWarnCycles {
		if inspectionRank(InspectionRequireApproval) > inspectionRank(action) {
			action = InspectionRequireApproval
			findingID = "LOOP_ABAB_WARN"
			reason = fmt.Sprintf("alternating ABAB ping-pong loop detected (%d cycles)", cycles)
		}
	}

	churn := countConsecutiveErrorChurn(snapshot)
	if churn >= r.cfg.ErrorChurnHard {
		action = EscalateAction(action, InspectionDeny)
		findingID = "LOOP_ERROR_CHURN_HARD"
		reason = fmt.Sprintf("rapid error churn hard limit reached (%d failing turns)", churn)
	} else if churn >= r.cfg.ErrorChurnWarn {
		if inspectionRank(InspectionRequireApproval) > inspectionRank(action) {
			action = InspectionRequireApproval
			findingID = "LOOP_ERROR_CHURN_WARN"
			reason = fmt.Sprintf("rapid error churn detected (%d failing turns)", churn)
		}
	}

	return InspectionResult{
		ToolRequestID: req.ID,
		InspectorName: r.Name(),
		Action:        action,
		Reason:        reason,
		FindingID:     findingID,
		Confidence:    1.0,
	}, nil
}

func countAlternatingABABCycles(win []repetitionObs) int {
	n := len(win)
	if n < 4 {
		return 0
	}
	b := win[n-1].digest
	a := win[n-2].digest
	if a == b {
		return 0
	}
	pairs := 0
	for i := n - 1; i >= 1; i -= 2 {
		if win[i].digest == b && win[i-1].digest == a {
			pairs++
		} else {
			break
		}
	}
	return pairs
}

func countConsecutiveErrorChurn(win []repetitionObs) int {
	if len(win) < 2 {
		return 0
	}
	count := 0
	for i := len(win) - 2; i >= 0; i-- {
		if win[i].isError {
			count++
		} else {
			break
		}
	}
	return count
}

func normalizeErrorSig(sig string) string {
	s := strings.TrimSpace(sig)
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

func allowResult(reqID, inspectorName, reason string) InspectionResult {
	return InspectionResult{
		ToolRequestID: reqID,
		InspectorName: inspectorName,
		Action:        InspectionAllow,
		Reason:        reason,
		Confidence:    1.0,
	}
}

func denyFinding(reqID, inspectorName, findingID, reason string, requiresL3 bool) InspectionResult {
	return InspectionResult{
		ToolRequestID: reqID,
		InspectorName: inspectorName,
		Action:        InspectionDeny,
		Reason:        reason,
		FindingID:     findingID,
		Confidence:    1.0,
		RequiresL3:    requiresL3,
	}
}

func verdictToInspection(reqID, inspectorName string, v PolicyVerdict) InspectionResult {
	action := InspectionDeny
	switch v.Decision {
	case DecisionAllow:
		action = InspectionAllow
	case DecisionRequireApproval:
		action = InspectionRequireApproval
	case DecisionDeny:
		action = InspectionDeny
	}
	return InspectionResult{
		ToolRequestID: reqID,
		InspectorName: inspectorName,
		Action:        action,
		Reason:        v.Reason,
		FindingID:     v.RuleID,
		Confidence:    1.0,
		RequiresL3:    v.RequiresL3,
	}
}

func isShellTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "shell", "bash", "sh", "execute_command", "run_command", "terminal", "bash_tool":
		return true
	}
	return strings.HasSuffix(lower, "__shell") || strings.HasSuffix(lower, "__bash") || strings.HasSuffix(lower, "__terminal")
}

func isWebTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "web_fetch", "fetch", "browser_navigate", "http_request", "web_search":
		return true
	}
	return strings.HasSuffix(lower, "__web_fetch") || strings.HasSuffix(lower, "__fetch")
}

func isFileMutationTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "write_file", "edit_file", "str_replace", "replace_file_content", "delete_file", "apply_patch", "write", "edit":
		return true
	}
	return strings.Contains(lower, "write") || strings.Contains(lower, "edit") || strings.Contains(lower, "delete")
}

func extractShellCommand(toolName string, args map[string]any) string {
	if !isShellTool(toolName) || len(args) == 0 {
		return ""
	}
	for _, k := range []string{"command", "cmd", "script", "input"} {
		if raw, ok := args[k].(string); ok && strings.TrimSpace(raw) != "" {
			return raw
		}
	}
	return ""
}

func extractPathArgs(args map[string]any) []string {
	if len(args) == 0 {
		return nil
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var paths []string
	for _, k := range keys {
		lk := strings.ToLower(k)
		if lk == "path" || lk == "file_path" || lk == "target_file" || lk == "target" || lk == "destination" {
			if s, ok := args[k].(string); ok && strings.TrimSpace(s) != "" {
				paths = append(paths, s)
			}
		}
	}
	return paths
}
