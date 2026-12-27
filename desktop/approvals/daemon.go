package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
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
		policyItems []RequestItem
		promptItems []RequestItem
		rules       []PermissionRuleItem
		errs        []error
		anyGood     bool
		policyOK    bool
		promptsOK   bool
		rulesOK     bool
	)
	seenPolicy := make(map[string]struct{})
	seenPrompt := make(map[string]struct{})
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
	if policyOK || promptsOK {
		s.setItemClients(owners)
	}

	apply := func() {
		if policyOK || promptsOK {
			merged := make([]RequestItem, 0, len(policyItems)+len(promptItems))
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
	if item.Source == SourceChatPrompt {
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
	} else {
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
