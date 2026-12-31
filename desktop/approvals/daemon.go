package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type DaemonCaller interface {
	Call(ctx context.Context, method string, params any, result any) error
}

type wirePendingPrompt struct {
	PromptID       string    `json:"prompt_id"`
	SessionID      string    `json:"session_id"`
	ToolName       string    `json:"tool_name"`
	ProjectKey     string    `json:"project_key"`
	Kind           string    `json:"kind"`
	Status         string    `json:"status"`
	RiskLevel      string    `json:"risk_level"`
	Title          string    `json:"title"`
	Summary        string    `json:"summary"`
	CommandPreview string    `json:"command_preview"`
	DiffPreview    string    `json:"diff_preview"`
	AllowSession   bool      `json:"allow_session"`
	AllowProject   bool      `json:"allow_project"`
	CreatedAt      time.Time `json:"created_at"`
}

type wirePermissionRule struct {
	ID            string    `json:"id"`
	ProjectKey    string    `json:"project_key"`
	ToolName      string    `json:"tool_name"`
	ActionPattern string    `json:"action_pattern"`
	Scope         string    `json:"scope"`
	CreatedAt     time.Time `json:"created_at"`
}

func isLiveDaemonCaller(client DaemonCaller) bool {
	if client == nil {
		return false
	}
	if ipcClient, ok := client.(*ipc.Client); ok {
		return ipcClient != nil && !ipcClient.Closed()
	}
	return true
}

func boundedDaemonCtx(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), d)
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func isMethodNotFound(err error) bool {
	var rpcErr *rpcv1.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeMethodNotFound
}

func isFactoryUnavailable(err error) bool {
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) {
		return false
	}
	return rpcErr.Code == rpcv1.CodeMethodNotFound || rpcErr.Code == rpcv1.CodeUnsupportedCapability
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parsePolicyLevel(raw string) policy.Level {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "L0":
		return policy.LevelL0
	case "L1":
		return policy.LevelL1
	case "L3":
		return policy.LevelL3
	default:
		return policy.LevelL2
	}
}

func decodeApprovalList(raw json.RawMessage) []policy.PendingApproval {
	var wrapped struct {
		Approvals []policy.PendingApproval `json:"approvals"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Approvals != nil {
		return wrapped.Approvals
	}
	var bare []policy.PendingApproval
	if json.Unmarshal(raw, &bare) == nil {
		return bare
	}
	return nil
}

func decodePromptList(raw json.RawMessage) []wirePendingPrompt {
	var wrapped struct {
		Prompts []wirePendingPrompt `json:"prompts"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Prompts != nil {
		return wrapped.Prompts
	}
	var bare []wirePendingPrompt
	if json.Unmarshal(raw, &bare) == nil {
		return bare
	}
	return nil
}

func decodePermissionRulesList(raw json.RawMessage) []wirePermissionRule {
	var wrapped struct {
		Rules []wirePermissionRule `json:"rules"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Rules != nil {
		return wrapped.Rules
	}
	var bare []wirePermissionRule
	if json.Unmarshal(raw, &bare) == nil {
		return bare
	}
	return nil
}

type wireFactoryGateOption struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Label string `json:"label"`
}

type wireFactoryApprovalPayload struct {
	GateName               string                  `json:"gate_name"`
	StageID                string                  `json:"stage_id"`
	StepID                 string                  `json:"step_id"`
	Prompt                 string                  `json:"prompt"`
	Summary                string                  `json:"summary"`
	Options                []wireFactoryGateOption `json:"options"`
	DefaultChoice          string                  `json:"default_choice"`
	RequiredQuorum         int                     `json:"required_quorum"`
	QuorumRequired         int                     `json:"quorum_required"`
	QuorumApproved         int                     `json:"quorum_approved"`
	ApprovedCount          int                     `json:"approved_count"`
	Records                []json.RawMessage       `json:"records"`
	ScopeType              string                  `json:"scope_type"`
	ScopeID                string                  `json:"scope_id"`
	Metric                 string                  `json:"metric"`
	AmountObserved         int64                   `json:"amount_observed"`
	AmountLimit            int64                   `json:"amount_limit"`
	IncreaseWeightedTokens int64                   `json:"increase_weighted_tokens"`
	IncreaseTurns          int64                   `json:"increase_turns"`
	DisplayUSDUsedMicro    int64                   `json:"display_usd_used_micro_cents"`
	DisplayUSDBudgetMicro  int64                   `json:"display_usd_budget_micro_cents"`
	Branch                 string                  `json:"branch"`
	TargetBranch           string                  `json:"target_branch"`
	PRTitle                string                  `json:"pr_title"`
	PRURL                  string                  `json:"pr_url"`
	PatchDigest            string                  `json:"patch_digest"`
	PTIDigest              string                  `json:"pti_digest"`
	DiffPreview            string                  `json:"diff_preview"`
	ToolName               string                  `json:"tool_name"`
	Action                 string                  `json:"action"`
	CommandPreview         string                  `json:"command_preview"`
	Command                string                  `json:"command"`
	TargetSummary          string                  `json:"target_summary"`
	Target                 string                  `json:"target"`
	WorktreeRoot           string                  `json:"worktree_root"`
	TargetPaths            []string                `json:"target_paths"`
	Extra                  map[string]any          `json:"extra"`
}

func extraString(m map[string]any, keys ...string) string {
	if len(m) == 0 {
		return ""
	}
	for _, k := range keys {
		if raw, ok := m[k]; ok {
			if s, ok := raw.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func extraStringSlice(m map[string]any, key string) []string {
	if len(m) == 0 {
		return nil
	}
	raw, ok := m[key]
	if !ok {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func extraInt64(m map[string]any, keys ...string) int64 {
	if len(m) == 0 {
		return 0
	}
	for _, k := range keys {
		raw, ok := m[k]
		if !ok {
			continue
		}
		switch v := raw.(type) {
		case float64:
			if v != 0 {
				return int64(v)
			}
		case int64:
			if v != 0 {
				return v
			}
		case int:
			if v != 0 {
				return int64(v)
			}
		}
	}
	return 0
}

func decodeFactoryApprovalList(raw json.RawMessage) []factoryv1.ApprovalRecord {
	var wrapped factoryv1.ApprovalListResult
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Approvals != nil {
		return wrapped.Approvals
	}
	var bare []factoryv1.ApprovalRecord
	if json.Unmarshal(raw, &bare) == nil {
		return bare
	}
	return nil
}

func normalizeFactoryGateType(raw string, p wireFactoryApprovalPayload) FactoryGateType {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(FactoryGateHuman):
		return FactoryGateHuman
	case string(FactoryGateBudgetOverride):
		return FactoryGateBudgetOverride
	case string(FactoryGateSafePublish):
		return FactoryGateSafePublish
	case string(FactoryGateToolConfirm):
		return FactoryGateToolConfirm
	default:
		if firstNonEmpty(p.PatchDigest, p.PTIDigest, p.PRTitle, p.PRURL,
			extraString(p.Extra, "patch_digest", "pti_digest", "pr_title", "pr_url")) != "" {
			return FactoryGateSafePublish
		}
		if firstNonEmpty(p.Metric, extraString(p.Extra, "metric")) != "" ||
			p.AmountLimit > 0 || extraInt64(p.Extra, "amount_limit") > 0 {
			return FactoryGateBudgetOverride
		}
		if len(p.Options) > 0 || p.RequiredQuorum > 0 || p.QuorumRequired > 0 ||
			extraInt64(p.Extra, "required_quorum", "quorum_required") > 0 {
			return FactoryGateHuman
		}
		return FactoryGateToolConfirm
	}
}

func factoryRiskToPolicyLevel(risk factoryv1.RiskLevel) policy.Level {
	switch strings.ToUpper(strings.TrimSpace(string(risk))) {
	case string(factoryv1.RiskL1):
		return policy.LevelL1
	case string(factoryv1.RiskL2):
		return policy.LevelL2
	default:
		return policy.LevelL3
	}
}

func policyLevelToFactoryRisk(level policy.Level) factoryv1.RiskLevel {
	switch level {
	case policy.LevelL1:
		return factoryv1.RiskL1
	case policy.LevelL2:
		return factoryv1.RiskL2
	default:
		return factoryv1.RiskL3
	}
}

func decodeFactoryApprovalItem(rec factoryv1.ApprovalRecord) RequestItem {
	var p wireFactoryApprovalPayload
	if len(rec.Payload) > 0 {
		_ = json.Unmarshal(rec.Payload, &p)
	}
	gateType := normalizeFactoryGateType(rec.ApprovalType, p)
	opts := make([]FactoryGateOption, 0, len(p.Options))
	for _, o := range p.Options {
		val := firstNonEmpty(o.Value, o.Key, o.Label)
		lbl := firstNonEmpty(o.Label, o.Value, o.Key)
		if val == "" && lbl == "" {
			continue
		}
		opts = append(opts, FactoryGateOption{
			Key:   strings.TrimSpace(o.Key),
			Value: val,
			Label: lbl,
		})
	}
	quorumReq := p.RequiredQuorum
	if quorumReq <= 0 {
		quorumReq = p.QuorumRequired
	}
	if quorumReq <= 0 {
		quorumReq = int(extraInt64(p.Extra, "required_quorum", "quorum_required"))
	}
	quorumApp := p.QuorumApproved
	if quorumApp <= 0 {
		quorumApp = p.ApprovedCount
	}
	if quorumApp <= 0 {
		quorumApp = int(extraInt64(p.Extra, "quorum_approved", "approved_count"))
	}
	if quorumApp <= 0 && len(p.Records) > 0 {
		quorumApp = countApprovedRecords(p.Records)
	}
	targetPaths := append([]string(nil), p.TargetPaths...)
	if len(targetPaths) == 0 {
		targetPaths = extraStringSlice(p.Extra, "target_paths")
	}
	branch := firstNonEmpty(p.Branch, p.TargetBranch, extraString(p.Extra, "branch", "target_branch"))
	prTitle := firstNonEmpty(p.PRTitle, extraString(p.Extra, "pr_title"))
	prURL := firstNonEmpty(p.PRURL, extraString(p.Extra, "pr_url"))
	digest := firstNonEmpty(p.PatchDigest, p.PTIDigest, extraString(p.Extra, "patch_digest", "pti_digest"))
	cmdPreview := firstNonEmpty(p.CommandPreview, p.Command, extraString(p.Extra, "command_preview", "command"))
	diffPreview := firstNonEmpty(p.DiffPreview, extraString(p.Extra, "diff_preview"))
	targetSummary := firstNonEmpty(
		p.TargetSummary, p.Target,
		extraString(p.Extra, "target_summary", "target"),
		strings.Join(targetPaths, ", "),
	)
	toolName := firstNonEmpty(p.ToolName, extraString(p.Extra, "tool_name"))
	worktreeRoot := firstNonEmpty(p.WorktreeRoot, extraString(p.Extra, "worktree_root"))
	promptText := firstNonEmpty(p.Prompt, extraString(p.Extra, "prompt"))
	gateName := firstNonEmpty(rec.Title, p.GateName, extraString(p.Extra, "gate_name"), rec.ApprovalType)
	summary := firstNonEmpty(rec.Summary, p.Summary, extraString(p.Extra, "summary"), promptText)
	stepID := firstNonEmpty(p.StageID, p.StepID, extraString(p.Extra, "stage_id", "step_id", "gate_name"), p.GateName)
	action := firstNonEmpty(p.Action, toolName, extraString(p.Extra, "action"), gateName, string(gateType))
	scopeType := firstNonEmpty(p.ScopeType, extraString(p.Extra, "scope_type"))
	scopeID := firstNonEmpty(p.ScopeID, extraString(p.Extra, "scope_id"))
	metric := firstNonEmpty(p.Metric, extraString(p.Extra, "metric"))
	amountObserved := p.AmountObserved
	if amountObserved == 0 {
		amountObserved = extraInt64(p.Extra, "amount_observed")
	}
	amountLimit := p.AmountLimit
	if amountLimit == 0 {
		amountLimit = extraInt64(p.Extra, "amount_limit")
	}
	incTokens := p.IncreaseWeightedTokens
	if incTokens == 0 {
		incTokens = extraInt64(p.Extra, "increase_weighted_tokens")
	}
	incTurns := p.IncreaseTurns
	if incTurns == 0 {
		incTurns = extraInt64(p.Extra, "increase_turns")
	}
	usdUsed := p.DisplayUSDUsedMicro
	if usdUsed == 0 {
		usdUsed = extraInt64(p.Extra, "display_usd_used_micro_cents")
	}
	usdBudget := p.DisplayUSDBudgetMicro
	if usdBudget == 0 {
		usdBudget = extraInt64(p.Extra, "display_usd_budget_micro_cents")
	}
	var reqAt time.Time
	if rec.CreatedAtMs > 0 {
		reqAt = time.UnixMilli(rec.CreatedAtMs).UTC()
	}

	return RequestItem{
		RequestID:      strings.TrimSpace(rec.ApprovalID),
		Source:         SourceFactoryGate,
		ToolName:       toolName,
		RunID:          strings.TrimSpace(rec.RunID),
		StepID:         stepID,
		Action:         policy.ActionKind(action),
		Level:          factoryRiskToPolicyLevel(rec.RiskLevel),
		WorktreeRoot:   worktreeRoot,
		TargetPaths:    targetPaths,
		TargetBranch:   branch,
		Summary:        summary,
		CommandPreview: cmdPreview,
		DiffPreview:    diffPreview,
		RequestedAt:    reqAt,
		FactoryGate: &FactoryGateDetails{
			FactoryID:              strings.TrimSpace(rec.FactoryID),
			GateType:               gateType,
			GateName:               gateName,
			Prompt:                 promptText,
			Options:                opts,
			DefaultChoice:          firstNonEmpty(p.DefaultChoice, extraString(p.Extra, "default_choice")),
			QuorumApproved:         quorumApp,
			QuorumRequired:         quorumReq,
			QuotaScopeType:         scopeType,
			QuotaScopeID:           scopeID,
			QuotaMetric:            metric,
			QuotaObserved:          amountObserved,
			QuotaLimit:             amountLimit,
			IncreaseWeightedTokens: incTokens,
			IncreaseTurns:          incTurns,
			DisplayUSDUsedMicro:    usdUsed,
			DisplayUSDBudgetMicro:  usdBudget,
			PublishBranch:          branch,
			PublishPRTitle:         prTitle,
			PublishPRURL:           prURL,
			PatchDigest:            digest,
			TargetSummary:          targetSummary,
			PayloadJSON:            strings.TrimSpace(string(rec.Payload)),
		},
	}
}

func countApprovedRecords(records []json.RawMessage) int {
	n := 0
	for _, raw := range records {
		var rec struct {
			Decision string `json:"decision"`
			Status   string `json:"status"`
		}
		if json.Unmarshal(raw, &rec) == nil {
			dec := strings.ToLower(strings.TrimSpace(rec.Decision))
			st := strings.ToLower(strings.TrimSpace(rec.Status))
			if dec == "approve" || dec == "approved" || st == "approved" {
				n++
			}
		}
	}
	return n
}

func (s *State) collectSyncClients(primary DaemonCaller) []DaemonCaller {
	var out []DaemonCaller
	add := func(c DaemonCaller) {
		if !isLiveDaemonCaller(c) {
			return
		}
		for _, prev := range out {
			if prev == c {
				return
			}
		}
		out = append(out, c)
	}
	add(primary)
	if s != nil {
		add(s.DaemonClient())
		for _, extra := range s.ExtraDaemonClients() {
			add(extra)
		}
	}
	return out
}

// SyncFromDaemon pulls policy approvals, chat prompts, and permission rules from primary and draining daemons.
func (s *State) SyncFromDaemon(ctx context.Context, client DaemonCaller) error {
	if s == nil {
		return ipc.ErrClientClosed
	}
	clients := s.collectSyncClients(client)
	if len(clients) == 0 {
		return ipc.ErrClientClosed
	}
	callCtx, cancel := boundedDaemonCtx(ctx, 5*time.Second)
	defer cancel()

	var (
		policyItems  []RequestItem
		promptItems  []RequestItem
		factoryItems []RequestItem
		rules        []PermissionRuleItem
		errs         []error
		anyGood      bool
		policyOK     bool
		promptsOK    bool
		factoryOK    bool
		rulesOK      bool
	)
	seenPolicy := make(map[string]struct{})
	seenPrompt := make(map[string]struct{})
	seenFactory := make(map[string]struct{})
	seenRule := make(map[string]struct{})
	owners := make(map[string]DaemonCaller)

	ruleParams := map[string]any{}
	if proj := s.DaemonProject(); proj != "" {
		ruleParams["project_key"] = proj
	}

	for _, caller := range clients {
		var rawApprovals json.RawMessage
		if err := caller.Call(callCtx, rpcv1.MethodApprovalList, struct{}{}, &rawApprovals); err != nil {
			if isMethodNotFound(err) {
				policyOK = true
			} else {
				errs = append(errs, err)
			}
		} else {
			anyGood = true
			policyOK = true
			for _, p := range decodeApprovalList(rawApprovals) {
				reqID := strings.TrimSpace(p.RequestID)
				if reqID == "" {
					continue
				}
				if _, dup := seenPolicy[reqID]; dup {
					continue
				}
				seenPolicy[reqID] = struct{}{}
				owners[reqID] = caller
				branch := ""
				if p.GitOp != nil {
					branch = p.GitOp.TargetBranch
				}
				policyItems = append(policyItems, RequestItem{
					RequestID:           p.RequestID,
					Source:              SourcePolicy,
					RunID:               p.RunID,
					StepID:              p.StepID,
					Action:              p.Action,
					Level:               p.RequiredLevel,
					WorktreeRoot:        p.WorktreeRoot,
					TargetPaths:         p.TargetPaths,
					TargetBranch:        branch,
					Summary:             p.Preview.Summary,
					CommandPreview:      p.Preview.CommandPreview,
					DiffPreview:         p.Preview.DiffPreview,
					ReasonCode:          p.ReasonCode,
					Reason:              p.Reason,
					InvalidationReasons: p.InvalidationReasons,
					CumulativeCostUSD:   p.CumulativeCostUSD,
					EstimatedCostUSD:    p.EstimatedCostUSD,
					RequestedAt:         p.CreatedAt,
				})
			}
		}

		var rawPrompts json.RawMessage
		if err := caller.Call(callCtx, rpcv1.MethodChatPromptList, map[string]any{}, &rawPrompts); err != nil {
			if isMethodNotFound(err) {
				promptsOK = true
			} else {
				errs = append(errs, err)
			}
		} else {
			anyGood = true
			promptsOK = true
			for _, p := range decodePromptList(rawPrompts) {
				pid := strings.TrimSpace(p.PromptID)
				if pid == "" {
					continue
				}
				if st := strings.ToLower(strings.TrimSpace(p.Status)); st != "" && st != "pending" {
					continue
				}
				if _, dup := seenPrompt[pid]; dup {
					continue
				}
				seenPrompt[pid] = struct{}{}
				owners[pid] = caller
				promptItems = append(promptItems, RequestItem{
					RequestID:      p.PromptID,
					Source:         SourceChatPrompt,
					SessionID:      p.SessionID,
					PromptKind:     firstNonEmpty(p.Kind, "approval"),
					ToolName:       p.ToolName,
					AllowSession:   p.AllowSession,
					AllowProject:   p.AllowProject,
					RunID:          p.SessionID,
					StepID:         p.ToolName,
					Action:         policy.ActionKind(firstNonEmpty(p.ToolName, p.Kind, "prompt")),
					Level:          parsePolicyLevel(p.RiskLevel),
					WorktreeRoot:   p.ProjectKey,
					Summary:        firstNonEmpty(p.Summary, p.Title),
					CommandPreview: p.CommandPreview,
					DiffPreview:    p.DiffPreview,
					RequestedAt:    p.CreatedAt,
				})
			}
		}

		var rawFactory json.RawMessage
		if err := caller.Call(
			callCtx,
			rpcv1.MethodFactoryApprovalList,
			factoryv1.ApprovalListParams{Status: "pending"},
			&rawFactory,
		); err != nil {
			if isFactoryUnavailable(err) {
				factoryOK = true
			} else {
				errs = append(errs, err)
			}
		} else {
			anyGood = true
			factoryOK = true
			for _, rec := range decodeFactoryApprovalList(rawFactory) {
				aid := strings.TrimSpace(rec.ApprovalID)
				if aid == "" {
					continue
				}
				if st := strings.ToLower(strings.TrimSpace(rec.Status)); st != "" && st != "pending" {
					continue
				}
				if _, dup := seenFactory[aid]; dup {
					continue
				}
				seenFactory[aid] = struct{}{}
				owners[aid] = caller
				factoryItems = append(factoryItems, decodeFactoryApprovalItem(rec))
			}
		}

		var rawRules json.RawMessage
		if err := caller.Call(callCtx, rpcv1.MethodChatPermissionRulesList, ruleParams, &rawRules); err != nil {
			if !isMethodNotFound(err) {
				errs = append(errs, err)
			}
		} else {
			anyGood = true
			rulesOK = true
			for _, r := range decodePermissionRulesList(rawRules) {
				rid := strings.TrimSpace(r.ID)
				if rid == "" {
					continue
				}
				if _, dup := seenRule[rid]; dup {
					continue
				}
				seenRule[rid] = struct{}{}
				rules = append(rules, PermissionRuleItem{
					RuleID:        r.ID,
					ProjectKey:    r.ProjectKey,
					ToolName:      r.ToolName,
					ActionPattern: r.ActionPattern,
					Scope:         firstNonEmpty(r.Scope, "project"),
					CreatedAt:     r.CreatedAt,
				})
			}
		}
	}

	if !anyGood && len(errs) > 0 {
		return errors.Join(errs...)
	}
	if policyOK || promptsOK || factoryOK {
		s.setItemClients(owners)
	}

	apply := func() {
		if policyOK || promptsOK || factoryOK {
			merged := make([]RequestItem, 0, len(policyItems)+len(promptItems)+len(factoryItems))
			if policyOK {
				merged = append(merged, policyItems...)
			} else {
				for _, prev := range s.Pending.Peek() {
					if prev.Source == SourcePolicy {
						merged = append(merged, prev)
					}
				}
			}
			if promptsOK {
				merged = append(merged, promptItems...)
			} else {
				for _, prev := range s.Pending.Peek() {
					if prev.Source == SourceChatPrompt {
						merged = append(merged, prev)
					}
				}
			}
			if factoryOK {
				merged = append(merged, factoryItems...)
			} else {
				for _, prev := range s.Pending.Peek() {
					if prev.Source == SourceFactoryGate {
						merged = append(merged, prev)
					}
				}
			}
			s.applyPending(merged)
		}
		if rulesOK {
			s.applyPermissionRules(rules)
		}
	}
	s.postOrDefer(apply)
	return errors.Join(errs...)
}

// ResolveDaemonRequest resolves a policy approval or chat prompt on its owning daemon and resyncs.
func (s *State) ResolveDaemonRequest(
	ctx context.Context,
	client DaemonCaller,
	item RequestItem,
	decision, scope, operator, feedback string,
) error {
	target := client
	if s != nil {
		if owner := s.ClientForRequest(item); isLiveDaemonCaller(owner) {
			target = owner
		}
	}
	if !isLiveDaemonCaller(target) {
		return ipc.ErrClientClosed
	}
	callCtx, cancel := boundedDaemonCtx(ctx, 5*time.Second)
	defer cancel()

	var err error
	switch item.Source {
	case SourceFactoryGate:
		dec := factoryv1.DecisionReject
		if strings.EqualFold(strings.TrimSpace(decision), "approve") ||
			strings.EqualFold(strings.TrimSpace(decision), "allow") {
			dec = factoryv1.DecisionApprove
		}
		params := factoryv1.ApprovalDecideParams{
			ApprovalID: item.RequestID,
			Decision:   dec,
			RiskLevel:  policyLevelToFactoryRisk(item.Level),
			CallerKind: factoryv1.CallerHumanDesktop,
			Actor:      firstNonEmpty(operator, "operator"),
			Comment:    strings.TrimSpace(feedback),
		}
		if dec == factoryv1.DecisionApprove && item.FactoryGate != nil {
			params.IncreaseWeightedTokens = item.FactoryGate.IncreaseWeightedTokens
			params.IncreaseTurns = item.FactoryGate.IncreaseTurns
		}
		err = target.Call(callCtx, rpcv1.MethodFactoryApprovalDecide, params, nil)
	case SourceChatPrompt:
		dec := "reject"
		if strings.EqualFold(strings.TrimSpace(decision), "approve") ||
			strings.EqualFold(strings.TrimSpace(decision), "allow") {
			dec = "approve"
		}
		params := map[string]any{
			"session_id": item.SessionID,
			"prompt_id":  item.RequestID,
			"decision":   dec,
		}
		if sc := strings.TrimSpace(scope); sc != "" {
			params["scope"] = sc
		}
		if fb := strings.TrimSpace(feedback); fb != "" {
			params["feedback"] = fb
		}
		err = target.Call(callCtx, rpcv1.MethodChatPromptResolve, params, nil)
	default:
		dec := "deny"
		if strings.EqualFold(strings.TrimSpace(decision), "approve") ||
			strings.EqualFold(strings.TrimSpace(decision), "allow") {
			dec = "approve"
		}
		params := map[string]any{
			"request_id": item.RequestID,
			"decision":   dec,
			"actor":      firstNonEmpty(operator, "operator"),
			"single_use": scope == "" || scope == "once",
		}
		if fb := strings.TrimSpace(feedback); fb != "" {
			params["note"] = fb
		}
		err = target.Call(callCtx, rpcv1.MethodApprovalResolve, params, nil)
	}
	if err != nil {
		return err
	}
	_ = s.SyncFromDaemon(callCtx, client)
	return nil
}

func (s *State) RevokeDaemonPermissionRule(ctx context.Context, client DaemonCaller, ruleID string) error {
	if !isLiveDaemonCaller(client) {
		return ipc.ErrClientClosed
	}
	id := strings.TrimSpace(ruleID)
	if id == "" {
		return errors.New("approvals: rule_id is required")
	}
	callCtx, cancel := boundedDaemonCtx(ctx, 5*time.Second)
	defer cancel()
	if err := client.Call(callCtx, rpcv1.MethodChatPermissionRuleRevoke, map[string]any{"rule_id": id}, nil); err != nil {
		return err
	}
	_ = s.SyncFromDaemon(callCtx, client)
	return nil
}
