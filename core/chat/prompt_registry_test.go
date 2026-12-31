package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type interactiveTestAdapter struct {
	mu      sync.Mutex
	opens   int
	configs []adapters.SessionConfig
	onSend  func(ctx context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error
}

func (a *interactiveTestAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "interactive-test", Provider: "claude"}
}

func (a *interactiveTestAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{DefaultModel: "test-model"}, nil
}

func (a *interactiveTestAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.opens++
	a.configs = append(a.configs, cfg)
	onSend := a.onSend
	a.mu.Unlock()
	return &interactiveTestLiveSession{
		id:     "prov-live-1",
		cfg:    cfg,
		onSend: onSend,
	}, nil
}

func (a *interactiveTestAdapter) openCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.opens
}

type interactiveTestLiveSession struct {
	id     string
	cfg    adapters.SessionConfig
	onSend func(ctx context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error
}

func (s *interactiveTestLiveSession) SessionID() string { return s.id }

func (s *interactiveTestLiveSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.onSend != nil {
		return s.onSend(ctx, s.cfg, req)
	}
	return nil
}

func (s *interactiveTestLiveSession) Interrupt(context.Context) error                { return nil }
func (s *interactiveTestLiveSession) SetModel(context.Context, string, string) error { return nil }
func (s *interactiveTestLiveSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *interactiveTestLiveSession) Close(context.Context) error { return nil }

func waitForPendingPrompts(t *testing.T, svc *Service, sessionID string, want int) []PendingPrompt {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, err := svc.ListPrompts(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("ListPrompts: %v", err)
		}
		if len(list) >= want {
			return list
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d pending prompts on %q", want, sessionID)
	return nil
}

func TestInboundRequestBlockingResolveAllowAndMultiQuestion(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var wireMu sync.Mutex
	var wireEvents []chatjournal.WireEvent
	var mcpCalled atomic.Bool
	var closedSessions []string
	var closeMu sync.Mutex

	approvalDecCh := make(chan adapters.InboundDecision, 1)
	questionDecCh := make(chan adapters.InboundDecision, 1)
	turnDoneCh := make(chan struct{}, 1)

	adp := &interactiveTestAdapter{
		onSend: func(sendCtx context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
			go func() {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-iq-1"})
				dec1, err := cfg.OnInboundRequest(sendCtx, adapters.InboundRequest{
					RequestID: "req-appr-1",
					Kind:      "can_use_tool",
					Method:    "can_use_tool",
					ToolName:  "Bash",
					ToolUseID: "tu-1",
					Payload:   json.RawMessage(`{"tool_name":"Bash","input":{"command":"go test ./..."}}`),
				})
				if err != nil {
					return
				}
				approvalDecCh <- dec1

				dec2, err := cfg.OnInboundRequest(sendCtx, adapters.InboundRequest{
					RequestID:               "req-q-1",
					Kind:                    "can_use_tool",
					Method:                  "can_use_tool",
					ToolName:                "AskUserQuestion",
					ToolUseID:               "tu-2",
					RequiresUserInteraction: true,
					Payload: json.RawMessage(`{
						"tool_name":"AskUserQuestion",
						"input":{
							"questions":[
								{
									"id":"q_db",
									"header":"Database",
									"question":"Which store?",
									"options":[
										{"id":"sqlite","label":"SQLite","recommended":true},
										{"id":"postgres","label":"PostgreSQL"}
									]
								},
								{
									"id":"q_tags",
									"header":"Features",
									"question":"Enable extras?",
									"multiSelect":true,
									"free_text":true,
									"options":[
										{"id":"wal","label":"WAL"},
										{"id":"fts","label":"FTS5"}
									]
								}
							]
						}
					}`),
				})
				if err != nil {
					return
				}
				questionDecCh <- dec2

				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "All done."})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
				turnDoneCh <- struct{}{}
			}()
			return nil
		},
	}

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		ResolveMCPServers: func(_ context.Context, sess chatjournal.Session, provider string) []adapters.MCPServerSpec {
			mcpCalled.Store(true)
			return []adapters.MCPServerSpec{{
				Name:    "neowarp-ade",
				URL:     "http://127.0.0.1:43210/ade/mcp",
				Headers: map[string]string{"Authorization": "Bearer test-" + sess.ID + "-" + provider},
			}}
		},
		OnSessionClosed: func(sessionID string) {
			closeMu.Lock()
			closedSessions = append(closedSessions, sessionID)
			closeMu.Unlock()
		},
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			wireMu.Lock()
			wireEvents = append(wireEvents, ev)
			wireMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	wsDir := t.TempDir()
	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-iq",
		WorkspaceDir: wsDir,
		ProviderKind: "claude",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-iq", Text: "run tests"}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	pending1 := waitForPendingPrompts(t, svc, "s-iq", 1)
	p1 := pending1[0]
	if p1.Kind != PromptKindApproval || p1.ToolName != "Bash" || p1.CommandPreview != "go test ./..." {
		t.Fatalf("unexpected approval prompt: %+v", p1)
	}
	if !mcpCalled.Load() || len(adp.configs) == 0 || len(adp.configs[0].MCPServers) != 1 ||
		adp.configs[0].MCPServers[0].Name != "neowarp-ade" {
		t.Fatalf("ResolveMCPServers not propagated to SessionConfig: %+v", adp.configs)
	}

	if _, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		SessionID: "s-iq",
		PromptID:  p1.PromptID,
		Decision:  "approve",
		Scope:     PromptScopeOnce,
	}); err != nil {
		t.Fatalf("ResolvePrompt(approval): %v", err)
	}

	select {
	case dec1 := <-approvalDecCh:
		if !dec1.Allow || dec1.Cancel {
			t.Fatalf("approval decision = %+v, want Allow=true Cancel=false", dec1)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for approval decision")
	}

	pending2 := waitForPendingPrompts(t, svc, "s-iq", 1)
	p2 := pending2[0]
	if p2.Kind != PromptKindQuestion || len(p2.Questions) != 2 || !p2.Questions[1].MultiSelect {
		t.Fatalf("unexpected multi-question prompt: %+v", p2)
	}

	if _, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		SessionID: "s-iq",
		PromptID:  p2.PromptID,
		Decision:  "answer",
		Answers: map[string][]string{
			"q_db":   {"sqlite"},
			"q_tags": {"wal", "fts"},
		},
		CustomAnswers: map[string]string{
			"q_tags": "custom-ext",
		},
	}); err != nil {
		t.Fatalf("ResolvePrompt(question): %v", err)
	}

	select {
	case dec2 := <-questionDecCh:
		if !dec2.Allow || dec2.Cancel {
			t.Fatalf("question decision = %+v, want Allow=true", dec2)
		}
		if dec2.FormResponse == nil || dec2.FormResponse["answers"] == nil {
			t.Fatalf("expected FormResponse answers, got %+v", dec2.FormResponse)
		}
		var updated struct {
			Answers map[string]string `json:"answers"`
		}
		if err := json.Unmarshal(dec2.UpdatedInput, &updated); err != nil {
			t.Fatalf("unmarshal UpdatedInput (%s): %v", string(dec2.UpdatedInput), err)
		}
		if updated.Answers["Which store?"] != "sqlite" ||
			updated.Answers["Enable extras?"] != "wal, fts, custom-ext" {
			t.Fatalf("unexpected AskUserQuestion UpdatedInput answers: %+v", updated.Answers)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for question decision")
	}

	select {
	case <-turnDoneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for turn completion")
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-iq"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var sawAppr, sawQ bool
	for _, it := range page.Items {
		if it.ItemID == p1.PromptID && it.Kind == chatjournal.ItemKindApproval && it.LifecycleState == "answered" {
			sawAppr = true
		}
		if it.ItemID == p2.PromptID && it.Kind == chatjournal.ItemKindQuestion && it.LifecycleState == "answered" {
			sawQ = true
		}
	}
	if !sawAppr || !sawQ {
		t.Fatalf("expected settled approval & question items in journal, got %+v", page.Items)
	}

	wireMu.Lock()
	pendingIdx, answeredIdx := -1, -1
	for i, ev := range wireEvents {
		for _, it := range ev.Items {
			if it.ItemID == p1.PromptID && it.LifecycleState == "pending" && pendingIdx == -1 {
				pendingIdx = i
			}
			if it.ItemID == p1.PromptID && it.LifecycleState == "answered" && answeredIdx == -1 {
				answeredIdx = i
			}
		}
	}
	wireMu.Unlock()
	if pendingIdx == -1 || answeredIdx == -1 || pendingIdx >= answeredIdx {
		t.Fatalf("expected pending wire event strictly before answered for %s (pendingIdx=%d answeredIdx=%d)",
			p1.PromptID, pendingIdx, answeredIdx)
	}

	if err := svc.CloseSession(ctx, "s-iq"); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}
	closeMu.Lock()
	gotClosed := slices.Clone(closedSessions)
	closeMu.Unlock()
	if !slices.Contains(gotClosed, "s-iq") {
		t.Fatalf("expected OnSessionClosed('s-iq'), got %v", gotClosed)
	}
}

func TestDefectTunnelEmptyRejectCascadesVsFeedbackRejectContinues(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)
	svc.prompts.nowFn = func() time.Time { return now }

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-dt",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "claude",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	_, e1, err := svc.prompts.Register(PendingPrompt{
		PromptID:   "p-fb-1",
		SessionID:  "s-dt",
		Epoch:      "epoch-1",
		TurnItemID: "turn-fb",
		ToolName:   "Bash",
		Kind:       PromptKindApproval,
	})
	if err != nil {
		t.Fatalf("Register p-fb-1: %v", err)
	}
	_, e2, err := svc.prompts.Register(PendingPrompt{
		PromptID:   "p-fb-2",
		SessionID:  "s-dt",
		Epoch:      "epoch-1",
		TurnItemID: "turn-fb",
		ToolName:   "Edit",
		Kind:       PromptKindApproval,
	})
	if err != nil {
		t.Fatalf("Register p-fb-2: %v", err)
	}

	fbDecCh := make(chan adapters.InboundDecision, 1)
	go func() {
		dec, _, _, _ := svc.prompts.Wait(ctx, e1)
		fbDecCh <- dec
	}()

	resFB, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		SessionID: "s-dt",
		PromptID:  "p-fb-1",
		Decision:  "reject",
		Feedback:  "use rg instead of grep",
	})
	if err != nil {
		t.Fatalf("ResolvePrompt(feedback reject): %v", err)
	}
	if len(resFB.CascadedPromptIDs) != 0 {
		t.Fatalf("feedback reject must NOT cascade siblings, got %v", resFB.CascadedPromptIDs)
	}
	decFB := <-fbDecCh
	if decFB.Allow || decFB.Cancel || decFB.Reason != "use rg instead of grep" {
		t.Fatalf("feedback reject decision = %+v, want Allow=false Cancel=false Reason='use rg instead of grep'", decFB)
	}
	if still := svc.prompts.ListPending("s-dt"); len(still) != 1 || still[0].PromptID != "p-fb-2" {
		t.Fatalf("sibling p-fb-2 must remain pending after feedback reject, got %+v", still)
	}

	_, e3, err := svc.prompts.Register(PendingPrompt{
		PromptID:   "p-fb-3",
		SessionID:  "s-dt",
		Epoch:      "epoch-1",
		TurnItemID: "turn-fb",
		ToolName:   "Write",
		Kind:       PromptKindApproval,
	})
	if err != nil {
		t.Fatalf("Register p-fb-3: %v", err)
	}
	_, otherTurn, err := svc.prompts.Register(PendingPrompt{
		PromptID:   "p-other-turn",
		SessionID:  "s-dt",
		Epoch:      "epoch-1",
		TurnItemID: "turn-other",
		ToolName:   "Bash",
		Kind:       PromptKindApproval,
	})
	if err != nil {
		t.Fatalf("Register p-other-turn: %v", err)
	}
	defer func() { _, _ = svc.prompts.Cancel("s-dt", otherTurn.prompt.PromptID, "cleanup") }()

	d2Ch := make(chan adapters.InboundDecision, 1)
	d3Ch := make(chan adapters.InboundDecision, 1)
	go func() {
		dec, _, _, _ := svc.prompts.Wait(ctx, e2)
		d2Ch <- dec
	}()
	go func() {
		dec, _, _, _ := svc.prompts.Wait(ctx, e3)
		d3Ch <- dec
	}()

	resEmpty, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		SessionID: "s-dt",
		PromptID:  "p-fb-2",
		Decision:  "reject",
		Feedback:  "   ",
	})
	if err != nil {
		t.Fatalf("ResolvePrompt(empty reject): %v", err)
	}
	if !slices.Equal(resEmpty.CascadedPromptIDs, []string{"p-fb-3"}) {
		t.Fatalf("empty reject CascadedPromptIDs = %v, want [p-fb-3]", resEmpty.CascadedPromptIDs)
	}
	dec2 := <-d2Ch
	dec3 := <-d3Ch
	if dec2.Allow || !dec2.Cancel {
		t.Fatalf("empty reject target decision = %+v, want Allow=false Cancel=true", dec2)
	}
	if dec3.Allow || !dec3.Cancel {
		t.Fatalf("cascaded sibling decision = %+v, want Allow=false Cancel=true", dec3)
	}

	gotTerm, err := svc.GetPrompt(ctx, "p-fb-3")
	if err != nil || gotTerm.Status != PromptStatusCancelled || gotTerm.Resolution == nil || !gotTerm.Resolution.Cascaded {
		t.Fatalf("expected retained terminal state for p-fb-3, got (%+v, %v)", gotTerm, err)
	}

	now = now.Add(DefaultPromptRetention + time.Second)
	if _, err := svc.GetPrompt(ctx, "p-fb-3"); !errors.Is(err, ErrPromptNotFound) {
		t.Fatalf("expired terminal prompt should be evicted after 10m, got %v", err)
	}
}

func TestScopedPermissionRulesPersistAutoResolveSiblingsAndRevoke(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	projectDir := filepath.Join(t.TempDir(), "MyRepo")
	for _, sid := range []string{"s-rule-1", "s-rule-2"} {
		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID:           sid,
			WorkspaceDir: projectDir,
			ProviderKind: "claude",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}

	_, se1, _ := svc.prompts.Register(PendingPrompt{
		PromptID:   "ps-1",
		SessionID:  "s-rule-1",
		Epoch:      "epoch-1",
		TurnItemID: "t1",
		ToolName:   "Read",
		ProjectKey: projectDir,
		Kind:       PromptKindApproval,
	})
	_, se2, _ := svc.prompts.Register(PendingPrompt{
		PromptID:   "ps-2",
		SessionID:  "s-rule-1",
		Epoch:      "epoch-1",
		TurnItemID: "t1",
		ToolName:   "Read",
		ProjectKey: projectDir,
		Kind:       PromptKindApproval,
	})
	_, seExplicit, _ := svc.prompts.Register(PendingPrompt{
		PromptID:                "ps-explicit",
		SessionID:               "s-rule-1",
		Epoch:                   "epoch-1",
		TurnItemID:              "t1",
		ToolName:                "Read",
		ProjectKey:              projectDir,
		Kind:                    PromptKindApproval,
		RequiresUserInteraction: true,
		SecurityWarning:         "sensitive path",
	})

	se1Ch := make(chan adapters.InboundDecision, 1)
	se2Ch := make(chan adapters.InboundDecision, 1)
	go func() { dec, _, _, _ := svc.prompts.Wait(ctx, se1); se1Ch <- dec }()
	go func() { dec, _, _, _ := svc.prompts.Wait(ctx, se2); se2Ch <- dec }()

	resSess, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		SessionID: "s-rule-1",
		PromptID:  "ps-1",
		Decision:  "approve",
		Scope:     PromptScopeSession,
	})
	if err != nil {
		t.Fatalf("ResolvePrompt(session): %v", err)
	}
	if !slices.Equal(resSess.AutoApprovedPromptIDs, []string{"ps-2"}) {
		t.Fatalf("session approve should auto-allow ps-2 only, got %v", resSess.AutoApprovedPromptIDs)
	}
	if d1, d2 := <-se1Ch, <-se2Ch; !d1.Allow || !d2.Allow || !d2.AllowForSession {
		t.Fatalf("expected both ps-1 and ps-2 allowed: d1=%+v d2=%+v", d1, d2)
	}
	if _, ok := svc.prompts.Get(seExplicit.prompt.PromptID); !ok ||
		len(svc.prompts.ListPending("s-rule-1")) != 1 {
		t.Fatalf("explicit security-warning prompt must NOT be auto-approved")
	}
	_, _ = svc.CancelPrompt(ctx, "s-rule-1", "ps-explicit", "done")

	_, pe1, _ := svc.prompts.Register(PendingPrompt{
		PromptID:       "pp-1",
		SessionID:      "s-rule-1",
		Epoch:          "epoch-1",
		TurnItemID:     "t2",
		ToolName:       "Bash",
		ActionPattern:  "git *",
		CommandPreview: "git status",
		ProjectKey:     projectDir,
		Kind:           PromptKindApproval,
	})
	_, pe2, _ := svc.prompts.Register(PendingPrompt{
		PromptID:       "pp-2",
		SessionID:      "s-rule-2",
		Epoch:          "epoch-1",
		TurnItemID:     "t3",
		ToolName:       "Bash",
		CommandPreview: "git diff",
		ProjectKey:     projectDir,
		Kind:           PromptKindApproval,
	})
	_, peNonMatch, _ := svc.prompts.Register(PendingPrompt{
		PromptID:       "pp-3",
		SessionID:      "s-rule-2",
		Epoch:          "epoch-1",
		TurnItemID:     "t3",
		ToolName:       "Bash",
		CommandPreview: "rm -rf tmp",
		ProjectKey:     projectDir,
		Kind:           PromptKindApproval,
	})

	pe1Ch := make(chan adapters.InboundDecision, 1)
	pe2Ch := make(chan adapters.InboundDecision, 1)
	go func() { dec, _, _, _ := svc.prompts.Wait(ctx, pe1); pe1Ch <- dec }()
	go func() { dec, _, _, _ := svc.prompts.Wait(ctx, pe2); pe2Ch <- dec }()

	resProj, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		SessionID: "s-rule-1",
		PromptID:  "pp-1",
		Decision:  "approve",
		Scope:     PromptScopeProject,
	})
	if err != nil {
		t.Fatalf("ResolvePrompt(project): %v", err)
	}
	if resProj.RuleID == "" || !slices.Equal(resProj.AutoApprovedPromptIDs, []string{"pp-2"}) {
		t.Fatalf("project approve should persist rule & auto-allow cross-session pp-2, got %+v", resProj)
	}
	if d1, d2 := <-pe1Ch, <-pe2Ch; !d1.Allow || !d2.Allow {
		t.Fatalf("expected pp-1 and pp-2 allowed: d1=%+v d2=%+v", d1, d2)
	}
	if still := svc.prompts.ListPending("s-rule-2"); len(still) != 1 || still[0].PromptID != peNonMatch.prompt.PromptID {
		t.Fatalf("non-matching command pp-3 must remain pending, got %+v", still)
	}
	_, _ = svc.CancelPrompt(ctx, "s-rule-2", "pp-3", "done")

	rules, err := svc.ListPermissionRules(ctx, projectDir)
	if err != nil || len(rules) != 1 || rules[0].ID != resProj.RuleID || rules[0].ActionPattern != "git *" {
		t.Fatalf("ListPermissionRules = (%+v, %v)", rules, err)
	}

	probePrompt := PendingPrompt{
		SessionID:      "s-rule-2",
		ProjectKey:     NormalizeProjectKey(projectDir),
		ToolName:       "Bash",
		CommandPreview: "git log -1",
		Kind:           PromptKindApproval,
	}
	if _, matched, err := svc.prompts.MatchRule(ctx, "s-rule-2", projectDir, probePrompt); err != nil || !matched {
		t.Fatalf("expected persisted project rule match before revoke, matched=%v err=%v", matched, err)
	}

	if err := svc.RevokePermissionRule(ctx, resProj.RuleID); err != nil {
		t.Fatalf("RevokePermissionRule: %v", err)
	}
	afterRevoke, err := svc.ListPermissionRules(ctx, projectDir)
	if err != nil || len(afterRevoke) != 0 {
		t.Fatalf("expected 0 rules after revoke, got (%+v, %v)", afterRevoke, err)
	}
	if _, matched, err := svc.prompts.MatchRule(ctx, "s-rule-2", projectDir, probePrompt); err != nil || matched {
		t.Fatalf("revoked project rule must no longer match, matched=%v err=%v", matched, err)
	}
}

func TestListPromptsDoesNotColdBootIdleSession(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	adp := &interactiveTestAdapter{}
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-idle",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "claude",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	list, err := svc.ListPrompts(ctx, "s-idle")
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("ListPrompts(idle) = (%#v, %v), want empty non-nil slice", list, err)
	}
	listMissing, err := svc.ListPrompts(ctx, "does-not-exist")
	if err != nil || listMissing == nil || len(listMissing) != 0 {
		t.Fatalf("ListPrompts(missing) = (%#v, %v), want empty non-nil slice", listMissing, err)
	}
	if adp.openCount() != 0 {
		t.Fatalf("ListPrompts must NEVER cold-boot an idle session, got %d opens", adp.openCount())
	}
}

func TestWhenConditionAcyclicForwardOnlyValidation(t *testing.T) {
	valid := []PromptQuestion{
		{ID: "mode", Options: []PromptOption{{ID: "fast", Label: "Fast"}, {ID: "deep", Label: "Deep"}}},
		{ID: "depth", Required: true, FreeText: true, When: []WhenCondition{{Key: "mode", Op: "eq", Value: "deep"}}},
	}
	if err := ValidateQuestions(valid); err != nil {
		t.Fatalf("expected valid forward-only questions, got %v", err)
	}
	if !EvaluateWhen(valid[1], map[string][]string{"mode": {"deep"}}, nil, nil) {
		t.Fatal("expected depth active when mode=deep")
	}
	if EvaluateWhen(valid[1], map[string][]string{"mode": {"fast"}}, nil, nil) {
		t.Fatal("expected depth inactive when mode=fast")
	}
	if EvaluateWhen(valid[1], nil, nil, nil) {
		t.Fatal("expected depth inactive when mode is unanswered")
	}

	for name, qs := range map[string][]PromptQuestion{
		"self-ref": {
			{ID: "q1", When: []WhenCondition{{Key: "q1", Op: "eq", Value: "a"}}},
		},
		"forward-ref": {
			{ID: "q1", When: []WhenCondition{{Key: "q2", Op: "eq", Value: "a"}}},
			{ID: "q2"},
		},
		"cycle": {
			{ID: "a", When: []WhenCondition{{Key: "b", Op: "eq", Value: "1"}}},
			{ID: "b", When: []WhenCondition{{Key: "a", Op: "eq", Value: "1"}}},
		},
		"bad-op": {
			{ID: "q1", FreeText: true},
			{ID: "q2", When: []WhenCondition{{Key: "q1", Op: "contains", Value: "x"}}},
		},
		"unknown-closed-option": {
			{ID: "q1", Options: []PromptOption{{ID: "yes", Label: "Yes"}}},
			{ID: "q2", When: []WhenCondition{{Key: "q1", Op: "eq", Value: "maybe"}}},
		},
	} {
		if err := ValidateQuestions(qs); !errors.Is(err, ErrInvalidPrompt) {
			t.Fatalf("%s: expected ErrInvalidPrompt, got %v", name, err)
		}
	}
}

func TestConversationOnlyRewindLeavesWorkspaceFilesUntouched(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}
	ctx := context.Background()
	db := openChatTestDB(t)
	repo := t.TempDir()

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@neowarp.local")
	runGit("config", "user.name", "NeoWarp Test")
	targetFile := filepath.Join(repo, "note.txt")
	if err := os.WriteFile(targetFile, []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "note.txt")
	runGit("commit", "-m", "initial")

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		RepoRoot:       repo,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-rew",
		WorkspaceDir: repo,
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	svc.PersistItem(ctx, "s-rew", "epoch-1", "m-1", "turn-1", chatjournal.ItemKindMessage, "user", "completed", "first")
	if _, err := svc.checkpoints.CaptureTurnBaseline(ctx, checkpoints.CaptureRequest{
		SessionID: "s-rew",
		ItemID:    "m-1",
		CWD:       repo,
	}); err != nil {
		t.Fatalf("CaptureTurnBaseline(m-1): %v", err)
	}
	svc.PersistItem(ctx, "s-rew", "epoch-1", "m-2", "turn-2", chatjournal.ItemKindMessage, "user", "completed", "second")
	if _, err := svc.checkpoints.CaptureTurnBaseline(ctx, checkpoints.CaptureRequest{
		SessionID: "s-rew",
		ItemID:    "m-2",
		CWD:       repo,
	}); err != nil {
		t.Fatalf("CaptureTurnBaseline(m-2): %v", err)
	}

	if err := os.WriteFile(targetFile, []byte("v2-modified\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	filesFalse := false
	res, err := svc.RewindSession(ctx, RewindRequest{
		SessionID:    "s-rew",
		OperationID:  "op-conv-only",
		ItemID:       "m-2",
		RestoreFiles: true,
		Files:        &filesFalse,
	})
	if err != nil {
		t.Fatalf("RewindSession(Files=false): %v", err)
	}
	if res.Phase != checkpoints.PhaseCompleted || res.FilesRestored {
		t.Fatalf("unexpected conversation-only rewind result: %+v", res)
	}
	raw, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "v2-modified\n" {
		t.Fatalf("workspace file must remain untouched on Files=false rewind, got %q", string(raw))
	}
	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-rew"})
	if err != nil || len(page.Items) != 1 || page.Items[0].ItemID != "m-1" {
		t.Fatalf("expected conversation rewound to m-1 only, got (%+v, %v)", page.Items, err)
	}

	filesTrue := true
	resRestore, err := svc.RewindSession(ctx, RewindRequest{
		SessionID:   "s-rew",
		OperationID: "op-with-files",
		ItemID:      "m-1",
		Files:       &filesTrue,
	})
	if err != nil {
		t.Fatalf("RewindSession(Files=true): %v", err)
	}
	if resRestore.Phase != checkpoints.PhaseCompleted || !resRestore.FilesRestored {
		t.Fatalf("expected Files=true rewind to restore workspace files, got %+v", resRestore)
	}
	restoredRaw, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(restoredRaw) != "v1\n" {
		t.Fatalf("workspace file after Files=true rewind = %q, want 'v1\\n'", string(restoredRaw))
	}
}

func TestEventUsageNoticeStructuredToolPayloadAndDeltaCompression(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var wireMu sync.Mutex
	var wireEvents []chatjournal.WireEvent
	doneCh := make(chan struct{}, 1)

	adp := &interactiveTestAdapter{
		onSend: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
			go func() {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-u-1"})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:     adapters.EventToolStart,
					ItemID:   "tool-1",
					ToolName: "bash",
					RawInput: json.RawMessage(`{"command":"go test"}`),
				})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:     adapters.EventToolUpdate,
					ItemID:   "tool-1",
					ToolName: "bash",
					Delta:    "line-1\n",
				})
				time.Sleep(80 * time.Millisecond)
				cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventToolUpdate,
					ItemID:    "tool-1",
					ToolName:  "bash",
					Delta:     "line-2\n",
					RawOutput: json.RawMessage(`{"partial":true}`),
				})
				time.Sleep(80 * time.Millisecond)
				cfg.OnEvent(adapters.SessionEvent{
					Kind:     adapters.EventToolUpdate,
					ItemID:   "tool-1",
					ToolName: "bash",
					Delta:    "line-3\n",
				})
				time.Sleep(80 * time.Millisecond)
				cfg.OnEvent(adapters.SessionEvent{
					Kind:     adapters.EventToolUpdate,
					ItemID:   "tool-1",
					ToolName: "bash",
					Delta:    "line-4\n",
				})
				time.Sleep(80 * time.Millisecond)
				cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventToolEnd,
					ItemID:    "tool-1",
					ToolName:  "bash",
					RawOutput: json.RawMessage(`{"exitCode":1,"stderr":"boom"}`),
					IsError:   true,
				})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:   adapters.EventNotice,
					Detail: "Context compacted to 40%",
				})
				cfg.OnEvent(adapters.SessionEvent{
					Kind: adapters.EventUsage,
					Usage: &adapters.TokenUsage{
						InputTokens:   1200,
						OutputTokens:  340,
						TotalTokens:   1540,
						ContextWindow: 200000,
					},
				})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "Done."})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
				doneCh <- struct{}{}
			}()
			return nil
		},
	}

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			wireMu.Lock()
			wireEvents = append(wireEvents, ev)
			wireMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-meta",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-meta", Text: "check"}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn completion")
	}

	st, err := svc.GetState(ctx, "s-meta")
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	var gotUsage adapters.TokenUsage
	if err := json.Unmarshal([]byte(st.ContextUsageJSON), &gotUsage); err != nil {
		t.Fatalf("unmarshal persisted context_usage_json (%q): %v", st.ContextUsageJSON, err)
	}
	if gotUsage.InputTokens != 1200 || gotUsage.OutputTokens != 340 || gotUsage.ContextWindow != 200000 {
		t.Fatalf("unexpected persisted TokenUsage: %+v", gotUsage)
	}
	if gotUsage.InstructionsTokens <= 0 || gotUsage.InstructionsTokens+gotUsage.ConversationTokens != 1540 {
		t.Fatalf("expected persisted instructions/conversation breakdown summing to 1540, got %+v", gotUsage)
	}
	if gotUsage.SessionInputTokens != 1200 || gotUsage.SessionOutputTokens != 340 || !gotUsage.HasCacheHitPct {
		t.Fatalf("expected persisted session totals and cache hit pct, got %+v", gotUsage)
	}

	var sp adapters.StreamSpeedTracker
	t0 := time.Now()
	sp.ObserveDelta(t0, "text", strings.Repeat("a", 40))
	sp.ObserveDelta(t0.Add(250*time.Millisecond), "text", strings.Repeat("b", 100))
	sp.ObserveDelta(t0.Add(500*time.Millisecond), "text", strings.Repeat("c", 100))
	if tps, kind := sp.Estimate(50, false); kind != "calibrated" || tps < 80 || tps > 90 {
		t.Fatalf("calibrated StreamSpeedTracker = (%.2f, %q)", tps, kind)
	}
	sp.ObserveDelta(t0.Add(2000*time.Millisecond), "thinking", strings.Repeat("t", 40))
	sp.ObserveDelta(t0.Add(2250*time.Millisecond), "thinking", strings.Repeat("t", 100))
	sp.ObserveDelta(t0.Add(2500*time.Millisecond), "thinking", strings.Repeat("t", 100))
	if tps, kind := sp.Estimate(100, false); kind != "calibrated" || tps < 80 || tps > 90 {
		t.Fatalf("thinking->text phase break must exclude 1.5s gap, got (%.2f, %q)", tps, kind)
	}
	sp.MarkStepBoundary()
	if tps, _ := sp.Estimate(100, false); tps < 80 {
		t.Fatalf("MarkStepBoundary must keep step 1 readable until next step delta, got %.2f", tps)
	}
	sp.ObserveDelta(t0.Add(10*time.Second), "text", strings.Repeat("x", 40))
	sp.ObserveDelta(t0.Add(10500*time.Millisecond), "text", strings.Repeat("y", 160))
	sp.ObserveDelta(t0.Add(11*time.Second), "text", strings.Repeat("z", 200))
	if tps, kind := sp.Estimate(100, false); kind != "calibrated" || tps < 85 || tps > 95 {
		t.Fatalf("post-tool step speed must reset prior step duration, got (%.2f, %q)", tps, kind)
	}
	if tps, kind := sp.EstimateTurn(200, false); kind != "calibrated" || tps < 80 || tps > 95 {
		t.Fatalf("turn-wide speed across tool boundary must sum active step durations, got (%.2f, %q)", tps, kind)
	}
	var zhSP adapters.StreamSpeedTracker
	zhSP.ObserveDelta(t0, "text", strings.Repeat("中", 20))
	zhSP.ObserveDelta(t0.Add(500*time.Millisecond), "text", strings.Repeat("文", 40))
	zhSP.ObserveDelta(t0.Add(1000*time.Millisecond), "text", strings.Repeat("字", 40))
	if tps, kind := zhSP.Estimate(0, true); kind != "live" || tps < 55 || tps > 65 {
		t.Fatalf("CJK live speed must use UTF-8 byte estimate (~60 tok/s), got (%.2f, %q)", tps, kind)
	}
	var ledger sessionUsageLedger
	u1 := adapters.TokenUsage{InputTokens: 1000, CacheReadTokens: 9000, OutputTokens: 200}
	ledger.apply("t1", &u1)
	u1Update := adapters.TokenUsage{InputTokens: 1000, CacheReadTokens: 9000, OutputTokens: 350}
	ledger.apply("t1", &u1Update)
	u1Step2 := adapters.TokenUsage{
		InputTokens: 800, CacheReadTokens: 7200, OutputTokens: 180, UsageKey: "step-2",
	}
	ledger.apply("t1", &u1Step2)
	u1Step2Dup := adapters.TokenUsage{
		InputTokens: 800, CacheReadTokens: 7200, OutputTokens: 210, UsageKey: "step-2",
	}
	ledger.apply("t1", &u1Step2Dup)
	u1Cum := adapters.TokenUsage{
		InputTokens: 1800, CacheReadTokens: 16200, OutputTokens: 560, TurnCumulative: true,
	}
	ledger.apply("t1", &u1Cum)
	if u1Cum.SessionInputTokens != 1800 || u1Cum.SessionCacheReadTokens != 16200 || u1Cum.SessionOutputTokens != 560 {
		t.Fatalf("TurnCumulative must replace same-turn step entries without double counting: %+v", u1Cum)
	}
	u2 := adapters.TokenUsage{InputTokens: 2000, CacheReadTokens: 2000, OutputTokens: 150}
	ledger.apply("t2", &u2)
	if u2.SessionInputTokens != 3800 || u2.SessionCacheReadTokens != 18200 || u2.SessionOutputTokens != 710 {
		t.Fatalf("sessionUsageLedger multi-step + cross-turn rollup = %+v", u2)
	}
	if !u2.HasCacheHitPct || u2.CacheHitPct < 49.9 || u2.CacheHitPct > 50.1 {
		t.Fatalf("sessionUsageLedger per-request cacheHitPct = (%.2f, %v), want 50%% (not session avg)", u2.CacheHitPct, u2.HasCacheHitPct)
	}
	var sessionOnlyLedger sessionUsageLedger
	sOnly := adapters.TokenUsage{SessionInputTokens: 1000, SessionCacheReadTokens: 9000, SessionOutputTokens: 200}
	sessionOnlyLedger.apply("t0", &sOnly)
	if sOnly.HasCacheHitPct {
		t.Fatalf("session-only totals must not fabricate per-request cacheHitPct: %+v", sOnly)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-acp-preserve-ctx",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "agy",
	}); err != nil {
		t.Fatalf("CreateSession(s-acp-preserve-ctx): %v", err)
	}
	svc.applyAndPersistLiveUsage(ctx, "s-acp-preserve-ctx", nil, &adapters.TokenUsage{
		TotalTokens: 103549, ContextWindow: 1048576,
	})
	rawPreserved := svc.applyAndPersistLiveUsage(ctx, "s-acp-preserve-ctx", nil, &adapters.TokenUsage{
		InputTokens:     80749,
		CacheReadTokens: 1063022,
		OutputTokens:    10157,
		ContextWindow:   1048576,
		PreserveContext: true,
		TurnCumulative:  true,
	})
	var preservedUsage adapters.TokenUsage
	if err := json.Unmarshal([]byte(rawPreserved), &preservedUsage); err != nil {
		t.Fatalf("unmarshal preserved usage: %v", err)
	}
	if preservedUsage.TotalTokens != 103549 ||
		preservedUsage.SessionInputTokens != 80749 ||
		preservedUsage.SessionCacheReadTokens != 1063022 ||
		preservedUsage.SessionOutputTokens != 10157 ||
		!preservedUsage.HasCacheHitPct || preservedUsage.CacheHitPct < 92.0 || preservedUsage.CacheHitPct > 94.0 {
		t.Fatalf("PreserveContext billing update corrupted context or cache metrics: %+v", preservedUsage)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-multiturn-no-instr",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "pi",
	}); err != nil {
		t.Fatalf("CreateSession(s-multiturn-no-instr): %v", err)
	}
	for i := 1; i <= 2; i++ {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO chat_items (
				session_id, epoch, sequence, ordinal, item_id, turn_item_id, kind, role, lifecycle_state, payload_json, created_at, updated_at
			) VALUES (?, 0, ?, ?, ?, ?, 'message', 'user', 'completed', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			"s-multiturn-no-instr", i*2-1, i*2-1, fmt.Sprintf("u-%d", i), fmt.Sprintf("t-%d", i), `{"text":"hello"}`,
		); err != nil {
			t.Fatalf("seed user item: %v", err)
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO chat_items (
				session_id, epoch, sequence, ordinal, item_id, turn_item_id, kind, role, lifecycle_state, payload_json, created_at, updated_at
			) VALUES (?, 0, ?, ?, ?, ?, 'tool-call', 'tool', 'completed', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			"s-multiturn-no-instr", i*2, i*2, fmt.Sprintf("tc-%d", i), fmt.Sprintf("t-%d", i), `{"output":"`+strings.Repeat("x", 8000)+`"}`,
		); err != nil {
			t.Fatalf("seed tool-call item: %v", err)
		}
	}
	rawNoInstr := svc.applyAndPersistLiveUsage(ctx, "s-multiturn-no-instr", nil, &adapters.TokenUsage{
		InputTokens: 2000, CacheReadTokens: 210000, OutputTokens: 500, TotalTokens: 212500, ContextWindow: 1048576,
	})
	var noInstrUsage adapters.TokenUsage
	if err := json.Unmarshal([]byte(rawNoInstr), &noInstrUsage); err != nil {
		t.Fatalf("unmarshal multi-turn usage: %v", err)
	}
	if noInstrUsage.InstructionsTokens != 0 || noInstrUsage.ConversationTokens != 212500 {
		t.Fatalf("multi-turn session without native instructions must not fabricate 4K/64K guess, got %+v", noInstrUsage)
	}

	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET context_usage_json = ? WHERE session_id = ?`,
		`{"total_tokens":271513,"context_window":1048576,"instructions_tokens":4000,"conversation_tokens":267513}`,
		"s-multiturn-no-instr",
	); err != nil {
		t.Fatalf("seed stale instructions_tokens: %v", err)
	}
	rawHealed := svc.applyAndPersistLiveUsage(ctx, "s-multiturn-no-instr", nil, &adapters.TokenUsage{
		InstructionsTokens: 8650, ContextWindow: 1048576,
	})
	var healedUsage adapters.TokenUsage
	if err := json.Unmarshal([]byte(rawHealed), &healedUsage); err != nil {
		t.Fatalf("unmarshal healed usage: %v", err)
	}
	if healedUsage.TotalTokens != 271513 || healedUsage.InstructionsTokens != 8650 || healedUsage.ConversationTokens != 262863 {
		t.Fatalf("authoritative instructions_tokens must override stale 4000 and preserve total, got %+v", healedUsage)
	}
	rawReset := svc.applyAndPersistLiveUsage(ctx, "s-multiturn-no-instr", nil, &adapters.TokenUsage{
		TotalTokens: 120000, InstructionsTokens: 9100, ContextWindow: 1048576, ResetContext: true,
	})
	var resetUsage adapters.TokenUsage
	if err := json.Unmarshal([]byte(rawReset), &resetUsage); err != nil {
		t.Fatalf("unmarshal reset usage: %v", err)
	}
	if resetUsage.InstructionsTokens != 9100 || resetUsage.ConversationTokens != 110900 {
		t.Fatalf("resetCtx must prefer fresh adapter instructions_tokens over cached value, got %+v", resetUsage)
	}

	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
	wireMu.Lock()
	captured := slices.Clone(wireEvents)
	wireMu.Unlock()

	var sawUsageWire, sawNoticeWire, sawToolEndWire, sawDeltaCompressed, sawPostMixedDelta bool
	var lastDecodedOutput string
	for _, ev := range captured {
		if ev.ContextUsageJSON != "" {
			sawUsageWire = true
			if !ev.TurnRunning {
				t.Fatalf("mid-turn EventUsage must preserve TurnRunning=true")
			}
		}
		for _, it := range ev.Items {
			if it.ItemID == "tool-1" && it.TextAppend != nil {
				sawDeltaCompressed = true
			}
		}
		decoded, derr := dec.Decode(ev)
		if derr != nil {
			t.Fatalf("TextAppendDecoder.Decode failed on structured wire event %+v: %v", ev, derr)
		}
		for _, it := range decoded.Items {
			if it.Kind == chatjournal.ItemKindStatus && it.Text == "Context compacted to 40%" {
				sawNoticeWire = true
			}
			if it.ItemID == "tool-1" && it.OutputHead != "" {
				if !strings.HasPrefix(it.OutputHead, lastDecodedOutput) {
					t.Fatalf("tool OutputHead regressed/dropped text: prev=%q cur=%q", lastDecodedOutput, it.OutputHead)
				}
				lastDecodedOutput = it.OutputHead
				if it.OutputHead == "line-1\nline-2\nline-3\n" {
					sawPostMixedDelta = true
				}
			}
			if it.ItemID == "tool-1" && it.LifecycleState == "failed" {
				sawToolEndWire = true
				if it.ToolName != "bash" || !it.IsError ||
					!strings.Contains(string(it.RawInput), "go test") ||
					!strings.Contains(string(it.RawOutput), "boom") ||
					it.OutputHead != "line-1\nline-2\nline-3\nline-4\n" {
					t.Fatalf("structured tool wire item mismatch: %+v", it)
				}
			}
		}
	}
	if !sawUsageWire || !sawNoticeWire || !sawToolEndWire || !sawDeltaCompressed || !sawPostMixedDelta {
		t.Fatalf("missing wire signals: usage=%v notice=%v toolEnd=%v deltaCompressed=%v postMixed=%v",
			sawUsageWire, sawNoticeWire, sawToolEndWire, sawDeltaCompressed, sawPostMixedDelta)
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-meta"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var sawPersistedTool, sawPersistedNotice bool
	for _, it := range page.Items {
		if it.ItemID == "tool-1" && it.Kind == chatjournal.ItemKindToolCall {
			var pl struct {
				Text      string          `json:"text"`
				ToolName  string          `json:"tool_name"`
				RawInput  json.RawMessage `json:"raw_input"`
				RawOutput json.RawMessage `json:"raw_output"`
				IsError   bool            `json:"is_error"`
				Lifecycle string          `json:"lifecycle_state"`
			}
			if err := json.Unmarshal([]byte(it.PayloadJSON), &pl); err != nil {
				t.Fatalf("unmarshal tool payload (%s): %v", it.PayloadJSON, err)
			}
			if pl.ToolName != "bash" || !pl.IsError || pl.Lifecycle != "failed" ||
				!strings.Contains(string(pl.RawInput), "go test") ||
				!strings.Contains(string(pl.RawOutput), "boom") ||
				!strings.Contains(pl.Text, "line-2") {
				t.Fatalf("unexpected persisted tool payload: %+v", pl)
			}
			sawPersistedTool = true
		}
		if it.Kind == chatjournal.ItemKindStatus && strings.Contains(it.PayloadJSON, "Context compacted to 40%") {
			sawPersistedNotice = true
		}
	}
	if !sawPersistedTool || !sawPersistedNotice {
		t.Fatalf("missing persisted items: tool=%v notice=%v", sawPersistedTool, sawPersistedNotice)
	}
}

func TestACPRegistryQuestionToolEnabled(t *testing.T) {
	for _, agent := range []string{"opencode", "opencode2", "kilo", "mimo-code"} {
		spec, ok := acp.LookupSpec(agent)
		if !ok {
			t.Fatalf("missing ACP spec %q", agent)
		}
		for k, v := range spec.Env {
			if strings.HasSuffix(k, "_ENABLE_QUESTION_TOOL") && strings.EqualFold(v, "false") {
				t.Fatalf("agent %q still disables question tool via %s=%s", agent, k, v)
			}
		}
	}
}

func TestStopSessionCancelsPendingPromptsAndTerminalCap(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-stop",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "claude",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	_, entry, err := svc.prompts.Register(PendingPrompt{
		PromptID:   "p-stop-1",
		SessionID:  "s-stop",
		Epoch:      "epoch-1",
		TurnItemID: "t-stop",
		ToolName:   "Bash",
		Kind:       PromptKindApproval,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	decCh := make(chan adapters.InboundDecision, 1)
	go func() {
		dec, _, _, _ := svc.prompts.Wait(ctx, entry)
		decCh <- dec
	}()

	if err := svc.StopSession(ctx, "s-stop"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	select {
	case dec := <-decCh:
		if dec.Allow || !dec.Cancel {
			t.Fatalf("StopSession prompt decision = %+v, want Allow=false Cancel=true", dec)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StopSession to cancel pending prompt")
	}

	reg := NewPromptRegistry(nil)
	reg.maxTerminal = 4
	for i := 0; i < 6; i++ {
		id := newChatID("cap")
		if _, _, err := reg.Register(PendingPrompt{PromptID: id, SessionID: "s-cap", Kind: PromptKindApproval}); err != nil {
			t.Fatalf("Register(%d): %v", i, err)
		}
		if _, err := reg.Cancel("s-cap", id, "done"); err != nil {
			t.Fatalf("Cancel(%d): %v", i, err)
		}
	}
	reg.mu.Lock()
	gotLen := len(reg.terminal)
	reg.mu.Unlock()
	if gotLen != 4 {
		t.Fatalf("retained terminal prompt count = %d, want bounded cap 4", gotLen)
	}
}

type failingOpenAdapter struct {
	openFn func(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error)
}

func (a *failingOpenAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "fail-open", Provider: "claude"}
}

func (a *failingOpenAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *failingOpenAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(ctx, cfg)
}

func TestOpenLiveSessionFailureRevokesMCPToken(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var revoked []string
	var mu sync.Mutex
	openStarted := make(chan struct{}, 1)
	releaseOpen := make(chan struct{})

	var mode atomic.Int32
	adp := &failingOpenAdapter{
		openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
			if mode.Load() == 0 {
				return nil, errors.New("boom open failed")
			}
			openStarted <- struct{}{}
			<-releaseOpen
			return &interactiveTestLiveSession{id: "prov-late", cfg: cfg}, nil
		},
	}

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		ResolveMCPServers: func(_ context.Context, sess chatjournal.Session, _ string) []adapters.MCPServerSpec {
			return []adapters.MCPServerSpec{{Name: "neowarp-ade", URL: "http://127.0.0.1:43210/ade/mcp"}}
		},
		OnSessionClosed: func(sessionID string) {
			mu.Lock()
			revoked = append(revoked, sessionID)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	for _, sid := range []string{"s-fail-open", "s-close-during-open"} {
		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: sid, WorkspaceDir: t.TempDir(), ProviderKind: "claude",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-fail-open", Text: "hi"}); err != nil {
		t.Fatalf("Send(fail-open): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hit := slices.Contains(revoked, "s-fail-open")
		mu.Unlock()
		if hit {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	failRevoked := slices.Contains(revoked, "s-fail-open")
	mu.Unlock()
	if !failRevoked {
		t.Fatalf("expected OnSessionClosed revocation on adp.Open failure, got %v", revoked)
	}

	mode.Store(1)
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-close-during-open", Text: "hi"}); err != nil {
		t.Fatalf("Send(close-during-open): %v", err)
	}
	select {
	case <-openStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for adp.Open start")
	}
	if err := svc.CloseSession(ctx, "s-close-during-open"); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}
	close(releaseOpen)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := 0
		for _, id := range revoked {
			if id == "s-close-during-open" {
				n++
			}
		}
		mu.Unlock()
		if n >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("expected post-open OnSessionClosed revocation after concurrent close, got %v", revoked)
}

func TestPromptValidationAndDuplicateTerminalHardening(t *testing.T) {
	reg := NewPromptRegistry(nil)
	qs := []PromptQuestion{
		{ID: " mode ", Required: true, Options: []PromptOption{{ID: "fast", Label: "Fast"}, {ID: "deep", Label: "Deep"}}},
		{ID: "depth", Required: true, FreeText: true, When: []WhenCondition{{Key: " mode ", Op: "eq", Value: "deep"}}},
	}
	if err := ValidateQuestions(qs); err != nil {
		t.Fatalf("ValidateQuestions: %v", err)
	}
	if !EvaluateWhen(qs[1], map[string][]string{"mode": {"deep"}}, nil, nil) {
		t.Fatal("EvaluateWhen must match trimmed cond.Key against trimmed answer key")
	}
	prompt := PendingPrompt{PromptID: "p-val", SessionID: "s1", Kind: PromptKindQuestion, Questions: qs}
	if err := ValidatePromptAnswer(prompt, PromptResolveRequest{
		Answers: map[string][]string{"mode": {"Deep"}}, CustomAnswers: map[string]string{"depth": "3"},
	}); err != nil {
		t.Fatalf("Option Label should activate WhenCondition child, got %v", err)
	}
	for name, req := range map[string]PromptResolveRequest{
		"nonstring-closed": {FormResponse: map[string]any{"mode": 12345}},
		"multi-on-single":  {Answers: map[string][]string{"mode": {"fast", "deep"}}, CustomAnswers: map[string]string{"depth": "3"}},
		"empty-slice-req":  {FormResponse: map[string]any{"mode": "deep", "depth": []any{""}}},
	} {
		if err := ValidatePromptAnswer(prompt, req); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("%s: expected ErrInvalidArgument, got %v", name, err)
		}
	}
	if _, _, err := reg.Register(PendingPrompt{PromptID: "p-dup-term", SessionID: "s1", Kind: PromptKindApproval}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := reg.Cancel("s1", "p-dup-term", "done"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if _, _, err := reg.Register(PendingPrompt{PromptID: "p-dup-term", SessionID: "s1", Kind: PromptKindApproval}); !errors.Is(err, ErrInvalidPrompt) {
		t.Fatalf("re-registering retained terminal prompt_id must fail with ErrInvalidPrompt, got %v", err)
	}
}

func TestInboundPromptStopRaceCancelsPersistedPendingPrompt(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	promptPersisted := make(chan struct{})
	releaseWire := make(chan struct{})
	var blockedOnce atomic.Bool

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			for _, it := range ev.Items {
				if it.Kind == chatjournal.ItemKindApproval && it.LifecycleState == "pending" &&
					blockedOnce.CompareAndSwap(false, true) {
					close(promptPersisted)
					<-releaseWire
				}
			}
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &interactiveTestAdapter{
				onSend: func(sctx context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-race"})
					go func() {
						_, _ = cfg.OnInboundRequest(sctx, adapters.InboundRequest{
							RequestID: "req-race",
							Kind:      "permission",
							ToolName:  "bash",
							Payload:   json.RawMessage(`{"toolName":"bash","command":"echo hi"}`),
						})
					}()
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-prm-stop", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-prm-stop", Text: "go"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-promptPersisted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for prompt persistence")
	}
	stopDone := make(chan error, 1)
	go func() { stopDone <- svc.StopSession(ctx, "s-prm-stop") }()
	time.Sleep(40 * time.Millisecond)
	close(releaseWire)
	if err := <-stopDone; err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM chat_items
			WHERE session_id = 's-prm-stop' AND kind IN ('approval', 'question') AND lifecycle_state = 'pending'`,
		).Scan(&n); err == nil && n == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("orphaned pending prompt remained in chat_items after StopSession race")
}

func TestInboundPromptClearAndCloseNoGhostWireOrStreamLeak(t *testing.T) {
	ctx := context.Background()

	t.Run("clear_race", func(t *testing.T) {
		db := openChatTestDB(t)
		var wireMu sync.Mutex
		wireBySess := map[string][]chatjournal.WireEvent{}
		var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
		ready := make(chan struct{}, 1)

		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			EmitWireEvent: func(sessionID string, ev chatjournal.WireEvent) {
				wireMu.Lock()
				wireBySess[sessionID] = append(wireBySess[sessionID], ev)
				wireMu.Unlock()
			},
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &interactiveTestAdapter{
					onSend: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
						onInbound = cfg.OnInboundRequest
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-prm-clr"})
						select {
						case ready <- struct{}{}:
						default:
						}
						return nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(svc.Close)

		ws := t.TempDir()
		for i := 0; i < 50; i++ {
			sid := fmt.Sprintf("s-prm-clr-%d", i)
			if _, err := svc.CreateSession(ctx, CreateSessionRequest{
				ID: sid, WorkspaceDir: ws, ProviderKind: "codex",
			}); err != nil {
				t.Fatalf("CreateSession(%s): %v", sid, err)
			}
			if _, err := svc.Send(ctx, SendRequest{SessionID: sid, Text: "go"}); err != nil {
				t.Fatalf("Send(%s): %v", sid, err)
			}
			select {
			case <-ready:
			case <-time.After(2 * time.Second):
				t.Fatalf("iter %d: timed out waiting for send", i)
			}

			fn := onInbound
			start := make(chan struct{})
			var wg sync.WaitGroup
			var clrRes ClearSessionResult
			var clrErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, _ = fn(ctx, adapters.InboundRequest{
					RequestID: fmt.Sprintf("req-clr-%d", i),
					Kind:      "permission",
					ToolName:  "bash",
					Payload:   json.RawMessage(`{"toolName":"bash","command":"echo 1"}`),
				})
			}()
			go func() {
				defer wg.Done()
				<-start
				clrRes, clrErr = svc.ClearSession(ctx, sid)
			}()
			close(start)
			wg.Wait()
			if clrErr != nil {
				t.Fatalf("iter %d: ClearSession: %v", i, clrErr)
			}

			page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: sid})
			if err != nil {
				t.Fatalf("iter %d: HistoryPage: %v", i, err)
			}
			for _, it := range page.Items {
				if it.Sequence > clrRes.ContextBoundary {
					t.Fatalf("iter %d: approval persisted past boundary=%d: %+v", i, clrRes.ContextBoundary, it)
				}
			}

			wireMu.Lock()
			evs := slices.Clone(wireBySess[sid])
			wireMu.Unlock()
			sawClear := false
			for _, ev := range evs {
				for _, it := range ev.Items {
					if strings.HasPrefix(it.ItemID, "context-clear:") {
						sawClear = true
						continue
					}
					if sawClear && (it.Kind == chatjournal.ItemKindApproval || it.Kind == chatjournal.ItemKindQuestion) {
						t.Fatalf("iter %d: ghost prompt wire emitted after context-clear: %+v (turnRunning=%v)",
							i, it, ev.TurnRunning)
					}
				}
			}
			if !sawClear {
				t.Fatalf("iter %d: missing context-clear wire", i)
			}
		}
	})

	t.Run("close_race", func(t *testing.T) {
		db := openChatTestDB(t)
		var closedFlags sync.Map
		var ghostAfterClose atomic.Int32
		var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
		ready := make(chan struct{}, 1)

		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			EmitWireEvent: func(sessionID string, ev chatjournal.WireEvent) {
				if _, ok := closedFlags.Load(sessionID); ok {
					for _, it := range ev.Items {
						if it.Kind == chatjournal.ItemKindApproval || it.Kind == chatjournal.ItemKindQuestion {
							ghostAfterClose.Add(1)
						}
					}
				}
			},
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &interactiveTestAdapter{
					onSend: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
						onInbound = cfg.OnInboundRequest
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-prm-cls"})
						select {
						case ready <- struct{}{}:
						default:
						}
						return nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(svc.Close)

		ws := t.TempDir()
		for i := 0; i < 50; i++ {
			sid := fmt.Sprintf("s-prm-cls-%d", i)
			if _, err := svc.CreateSession(ctx, CreateSessionRequest{
				ID: sid, WorkspaceDir: ws, ProviderKind: "codex",
			}); err != nil {
				t.Fatalf("CreateSession(%s): %v", sid, err)
			}
			if _, err := svc.Send(ctx, SendRequest{SessionID: sid, Text: "go"}); err != nil {
				t.Fatalf("Send(%s): %v", sid, err)
			}
			select {
			case <-ready:
			case <-time.After(2 * time.Second):
				t.Fatalf("iter %d: timed out waiting for send", i)
			}

			fn := onInbound
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, _ = fn(ctx, adapters.InboundRequest{
					RequestID: fmt.Sprintf("req-cls-%d", i),
					Kind:      "permission",
					ToolName:  "bash",
					Payload:   json.RawMessage(`{"toolName":"bash","command":"echo 1"}`),
				})
			}()
			go func() {
				defer wg.Done()
				<-start
				if err := svc.CloseSession(ctx, sid); err != nil {
					t.Errorf("iter %d: CloseSession: %v", i, err)
				}
				closedFlags.Store(sid, true)
			}()
			close(start)
			wg.Wait()

			svc.streamMu.Lock()
			_, leaked := svc.streams[sid]
			svc.streamMu.Unlock()
			if leaked {
				t.Fatalf("iter %d: leaked sessionStream entry remained after CloseSession for %s", i, sid)
			}
		}
		if n := ghostAfterClose.Load(); n != 0 {
			t.Fatalf("emitted %d ghost prompt wires after CloseSession completed", n)
		}
	})
}

func TestResolveProjectRuleVsStopSessionCancelsPrompt(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
	ready := make(chan struct{}, 1)
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &interactiveTestAdapter{
				onSend: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
					onInbound = cfg.OnInboundRequest
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-stop-rule"})
					select {
					case ready <- struct{}{}:
					default:
					}
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-stop-rule", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-stop-rule", Text: "go"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-ready

	decCh := make(chan adapters.InboundDecision, 1)
	go func() {
		dec, _ := onInbound(ctx, adapters.InboundRequest{
			RequestID: "req-stop-rule",
			Kind:      "permission",
			ToolName:  "bash",
			Payload:   json.RawMessage(`{"toolName":"bash","command":"echo hi"}`),
		})
		decCh <- dec
	}()

	var promptID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ps, _ := svc.ListPrompts(ctx, "s-stop-rule")
		if len(ps) == 1 {
			promptID = ps[0].PromptID
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if promptID == "" {
		t.Fatal("timed out waiting for pending prompt")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	resolveDone := make(chan error, 1)
	go func() {
		_, rerr := svc.ResolvePrompt(ctx, PromptResolveRequest{
			SessionID: "s-stop-rule",
			PromptID:  promptID,
			Decision:  "approve",
			Scope:     PromptScopeProject,
		})
		resolveDone <- rerr
	}()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ps, _ := svc.ListPrompts(ctx, "s-stop-rule")
		if len(ps) == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	stopDone := make(chan error, 1)
	go func() {
		stopDone <- svc.StopSession(ctx, "s-stop-rule")
	}()
	time.Sleep(30 * time.Millisecond)
	_ = tx.Rollback()

	if stopErr := <-stopDone; stopErr != nil {
		t.Fatalf("StopSession: %v", stopErr)
	}
	if resErr := <-resolveDone; !errors.Is(resErr, ErrPromptSettled) {
		t.Fatalf("ResolvePrompt err = %v, want ErrPromptSettled", resErr)
	}
	dec := <-decCh
	if dec.Allow || !dec.Cancel {
		t.Fatalf("inboundDecision = %+v, want Cancel=true Allow=false", dec)
	}
}

func TestResolveProjectCascadeRespectsSiblingClearGen(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var mu sync.Mutex
	s2Cleared := false
	s2PromptAfterClear := 0
	s1PromptPersisted := make(chan struct{}, 1)
	s2ClearDone := make(chan struct{})
	var inboundBySess sync.Map
	readyCh := make(chan string, 2)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		EmitWireEvent: func(sid string, ev chatjournal.WireEvent) {
			for _, it := range ev.Items {
				if sid == "s-cg-1" && it.Kind == chatjournal.ItemKindApproval && it.LifecycleState == "answered" {
					select {
					case s1PromptPersisted <- struct{}{}:
					default:
					}
					<-s2ClearDone
				}
				if sid == "s-cg-2" {
					mu.Lock()
					if strings.HasPrefix(it.ItemID, "context-clear:") {
						s2Cleared = true
					} else if s2Cleared && it.Kind == chatjournal.ItemKindApproval {
						s2PromptAfterClear++
					}
					mu.Unlock()
				}
			}
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &interactiveTestAdapter{
				onSend: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
					inboundBySess.Store(req.Text, cfg.OnInboundRequest)
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + req.Text})
					readyCh <- req.Text
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	ws := t.TempDir()
	for _, sid := range []string{"s-cg-1", "s-cg-2"} {
		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: sid, WorkspaceDir: ws, ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: sid, Text: sid}); err != nil {
			t.Fatalf("Send(%s): %v", sid, err)
		}
		<-readyCh
		rawFn, _ := inboundBySess.Load(sid)
		fn := rawFn.(func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error))
		go func(s string) {
			_, _ = fn(ctx, adapters.InboundRequest{
				RequestID: "req-" + s,
				Kind:      "permission",
				ToolName:  "bash",
				Payload:   json.RawMessage(`{"toolName":"bash","command":"go test ./..."}`),
			})
		}(sid)
	}

	var p1ID, p2ID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p1s, _ := svc.ListPrompts(ctx, "s-cg-1")
		p2s, _ := svc.ListPrompts(ctx, "s-cg-2")
		if len(p1s) == 1 && len(p2s) == 1 {
			p1ID, p2ID = p1s[0].PromptID, p2s[0].PromptID
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if p1ID == "" || p2ID == "" {
		t.Fatalf("timed out waiting for prompts: p1=%q p2=%q", p1ID, p2ID)
	}

	go func() {
		<-s1PromptPersisted
		_, _ = svc.ClearSession(ctx, "s-cg-2")
		close(s2ClearDone)
	}()

	if _, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		PromptID: p1ID,
		Decision: "approve",
		Scope:    PromptScopeProject,
	}); err != nil {
		t.Fatalf("ResolvePrompt: %v", err)
	}

	var p2State string
	_ = db.QueryRowContext(ctx, `SELECT lifecycle_state FROM chat_items WHERE session_id = 's-cg-2' AND item_id = ?`, p2ID).Scan(&p2State)
	mu.Lock()
	leaks := s2PromptAfterClear
	mu.Unlock()
	if leaks != 0 || p2State != "cancelled" {
		t.Fatalf("sibling prompt leaked past ClearSession: leaks=%d dbState=%q, want 0 and cancelled", leaks, p2State)
	}
}

func TestCancelledCtxStopClearCloseAndResolveDoNotWedgePrompts(t *testing.T) {
	ctx := context.Background()

	setupSessionWithPrompt := func(t *testing.T, sid string) (
		*Service, func(adapters.SessionEvent), chan adapters.InboundDecision, string,
	) {
		t.Helper()
		db := openChatTestDB(t)
		var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
		var onEvent func(adapters.SessionEvent)
		ready := make(chan struct{}, 1)
		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &interactiveTestAdapter{
					onSend: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
						onInbound = cfg.OnInboundRequest
						onEvent = cfg.OnEvent
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-1"})
						select {
						case ready <- struct{}{}:
						default:
						}
						return nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(svc.Close)

		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: sid, WorkspaceDir: t.TempDir(), ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: sid, Text: "go"}); err != nil {
			t.Fatalf("Send: %v", err)
		}
		<-ready

		decCh := make(chan adapters.InboundDecision, 1)
		go func() {
			dec, _ := onInbound(ctx, adapters.InboundRequest{
				RequestID: "req-1",
				Kind:      "permission",
				ToolName:  "bash",
				Payload:   json.RawMessage(`{"toolName":"bash","command":"echo hi"}`),
			})
			decCh <- dec
		}()

		ps := waitForPendingPrompts(t, svc, sid, 1)
		return svc, onEvent, decCh, ps[0].PromptID
	}

	t.Run("already_cancelled_ctx_preserves_pending_prompt", func(t *testing.T) {
		svc, _, _, promptID := setupSessionWithPrompt(t, "s-precancel-noop")
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()

		if err := svc.StopSession(canceledCtx, "s-precancel-noop"); !errors.Is(err, context.Canceled) {
			t.Fatalf("StopSession(canceledCtx) = %v, want context.Canceled", err)
		}
		if _, err := svc.ClearSession(canceledCtx, "s-precancel-noop"); !errors.Is(err, context.Canceled) {
			t.Fatalf("ClearSession(canceledCtx) = %v, want context.Canceled", err)
		}
		if err := svc.CloseSession(canceledCtx, "s-precancel-noop"); !errors.Is(err, context.Canceled) {
			t.Fatalf("CloseSession(canceledCtx) = %v, want context.Canceled", err)
		}

		ps, err := svc.ListPrompts(ctx, "s-precancel-noop")
		if err != nil || len(ps) != 1 || ps[0].PromptID != promptID {
			t.Fatalf("ListPrompts after cancelled calls = (%+v, %v), want pending %q", ps, err, promptID)
		}
	})

	t.Run("ctx_cancels_after_pre_cancel_persists_cancelled", func(t *testing.T) {
		for _, op := range []string{"stop", "clear", "close"} {
			t.Run(op, func(t *testing.T) {
				sid := "s-postprecancel-" + op
				svc, onEvent, decCh, promptID := setupSessionWithPrompt(t, sid)

				opCtx, cancelOp := context.WithCancel(ctx)
				done := make(chan error, 1)
				svc.sendMu.Lock()
				go func() {
					switch op {
					case "stop":
						done <- svc.StopSession(opCtx, sid)
					case "clear":
						_, cerr := svc.ClearSession(opCtx, sid)
						done <- cerr
					case "close":
						done <- svc.CloseSession(opCtx, sid)
					}
				}()

				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					ps, _ := svc.ListPrompts(ctx, sid)
					if len(ps) == 0 {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				cancelOp()
				svc.sendMu.Unlock()

				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("%s err = %v, want context.Canceled", op, err)
				}
				dec := <-decCh
				if !dec.Cancel {
					t.Fatalf("%s dec.Cancel = false, want true", op)
				}
				var dbState string
				if err := svc.db.QueryRowContext(
					ctx, `SELECT lifecycle_state FROM chat_items WHERE session_id = ? AND item_id = ?`, sid, promptID,
				).Scan(&dbState); err != nil {
					t.Fatalf("query chat_items: %v", err)
				}
				if dbState != "cancelled" {
					t.Fatalf("%s dbState = %q, want cancelled", op, dbState)
				}

				onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-1"})
				sendRes, err := svc.Send(ctx, SendRequest{SessionID: sid, Text: "after"})
				if err != nil {
					t.Fatalf("Send after %s: %v", op, err)
				}
				if sendRes.Admission.Outcome != delivery.AdmissionImmediate {
					t.Fatalf("Send after %s outcome = %s, want immediate", op, sendRes.Admission.Outcome)
				}
			})
		}
	})

	t.Run("resolve_project_cancelled_ctx_vs_stop_persists_cancelled", func(t *testing.T) {
		svc, _, decCh, promptID := setupSessionWithPrompt(t, "s-resolve-cancel-wedge")
		tx, err := svc.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		resolveCtx, cancelResolve := context.WithCancel(ctx)
		resolveDone := make(chan error, 1)
		go func() {
			_, rerr := svc.ResolvePrompt(resolveCtx, PromptResolveRequest{
				SessionID: "s-resolve-cancel-wedge",
				PromptID:  promptID,
				Decision:  "approve",
				Scope:     PromptScopeProject,
			})
			resolveDone <- rerr
		}()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			ps, _ := svc.ListPrompts(ctx, "s-resolve-cancel-wedge")
			if len(ps) == 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		stopDone := make(chan error, 1)
		go func() {
			stopDone <- svc.StopSession(ctx, "s-resolve-cancel-wedge")
		}()
		time.Sleep(30 * time.Millisecond)
		cancelResolve()
		_ = tx.Rollback()

		if err := <-stopDone; err != nil {
			t.Fatalf("StopSession: %v", err)
		}
		<-resolveDone
		if dec := <-decCh; !dec.Cancel {
			t.Fatalf("dec.Cancel = false, want true")
		}
		var dbState string
		if err := svc.db.QueryRowContext(
			ctx, `SELECT lifecycle_state FROM chat_items WHERE session_id = 's-resolve-cancel-wedge' AND item_id = ?`, promptID,
		).Scan(&dbState); err != nil {
			t.Fatalf("query chat_items: %v", err)
		}
		if dbState != "cancelled" {
			t.Fatalf("dbState = %q, want cancelled", dbState)
		}
		_, _ = svc.ResumeQueue(ctx, "s-resolve-cancel-wedge", "")
		sendRes, err := svc.Send(ctx, SendRequest{SessionID: "s-resolve-cancel-wedge", Text: "after"})
		if err != nil {
			t.Fatalf("Send after resolve cancel: %v", err)
		}
		if sendRes.Admission.Outcome != delivery.AdmissionImmediate {
			t.Fatalf("Send outcome = %s, want immediate", sendRes.Admission.Outcome)
		}
	})
}

func TestStopAndClearRespectPromptClearGenFence(t *testing.T) {
	ctx := context.Background()

	for _, op := range []string{"stop", "clear"} {
		t.Run(op, func(t *testing.T) {
			db := openChatTestDB(t)
			var mu sync.Mutex
			afterClear := false
			ghostApprovals := 0
			var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
			ready := make(chan struct{}, 1)

			svc, err := NewService(ServiceOptions{
				DB:                 db,
				AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
				EnableLiveAdapters: true,
				EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
					mu.Lock()
					defer mu.Unlock()
					if !afterClear {
						return
					}
					for _, it := range ev.Items {
						if it.Kind == chatjournal.ItemKindApproval {
							ghostApprovals++
						}
					}
				},
				AdapterFactory: func(string) (adapters.Adapter, error) {
					return &interactiveTestAdapter{
						onSend: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
							onInbound = cfg.OnInboundRequest
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-1"})
							select {
							case ready <- struct{}{}:
							default:
							}
							return nil
						},
					}, nil
				},
			})
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}
			t.Cleanup(svc.Close)

			sid := "s-fence-" + op
			if _, err := svc.CreateSession(ctx, CreateSessionRequest{
				ID: sid, WorkspaceDir: t.TempDir(), ProviderKind: "codex",
			}); err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			if _, err := svc.Send(ctx, SendRequest{SessionID: sid, Text: "go"}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			<-ready

			go func() {
				_, _ = onInbound(ctx, adapters.InboundRequest{
					RequestID: "req-fence",
					Kind:      "permission",
					ToolName:  "bash",
					Payload:   json.RawMessage(`{"toolName":"bash","command":"ls"}`),
				})
			}()
			waitForPendingPrompts(t, svc, sid, 1)

			done := make(chan error, 1)
			svc.sendMu.Lock()
			go func() {
				if op == "stop" {
					done <- svc.StopSession(ctx, sid)
				} else {
					_, cerr := svc.ClearSession(ctx, sid)
					done <- cerr
				}
			}()

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				ps, _ := svc.ListPrompts(ctx, sid)
				if len(ps) == 0 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			svc.bumpClearGen(sid)
			mu.Lock()
			afterClear = true
			mu.Unlock()
			svc.sendMu.Unlock()

			if err := <-done; err != nil {
				t.Fatalf("%s err = %v", op, err)
			}
			mu.Lock()
			leaks := ghostApprovals
			mu.Unlock()
			if leaks != 0 {
				t.Fatalf("%s leaked %d ghost approval wire item(s) past bumped clearGen", op, leaks)
			}
		})
	}
}

func TestResolveProjectDeletesOrphanedRuleOnConcurrentStopAndPreservesExisting(t *testing.T) {
	ctx := context.Background()

	runRace := func(t *testing.T, preExisting bool) {
		db := openChatTestDB(t)
		var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
		ready := make(chan struct{}, 1)
		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &interactiveTestAdapter{
					onSend: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
						onInbound = cfg.OnInboundRequest
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-1"})
						select {
						case ready <- struct{}{}:
						default:
						}
						return nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(svc.Close)

		ws := t.TempDir()
		if preExisting {
			if _, inserted, err := svc.prompts.addProjectRule(ctx, ws, "bash", "*"); err != nil || !inserted {
				t.Fatalf("addProjectRule pre-existing = (%v, %v), want (true, nil)", inserted, err)
			}
		}

		sid := "s-orphan-rule"
		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: sid, WorkspaceDir: ws, ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: sid, Text: "go"}); err != nil {
			t.Fatalf("Send: %v", err)
		}
		<-ready

		var promptID string
		var decCh chan adapters.InboundDecision
		if preExisting {
			p, entry, err := svc.prompts.Register(PendingPrompt{
				PromptID:      "p-existing-rule",
				SessionID:     sid,
				Epoch:         "epoch-1",
				Kind:          PromptKindApproval,
				ProjectKey:    ws,
				ToolName:      "bash",
				ActionPattern: "*",
			})
			if err != nil {
				t.Fatalf("Register: %v", err)
			}
			promptID = p.PromptID
			decCh = make(chan adapters.InboundDecision, 1)
			go func() {
				dec, _, _, _ := svc.prompts.Wait(ctx, entry)
				decCh <- dec
			}()
		} else {
			decCh = make(chan adapters.InboundDecision, 1)
			go func() {
				dec, _ := onInbound(ctx, adapters.InboundRequest{
					RequestID: "req-1",
					Kind:      "permission",
					ToolName:  "bash",
					Payload:   json.RawMessage(`{"toolName":"bash","command":"rm -rf /tmp/x"}`),
				})
				decCh <- dec
			}()
			promptID = waitForPendingPrompts(t, svc, sid, 1)[0].PromptID
		}

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		resolveDone := make(chan error, 1)
		go func() {
			_, rerr := svc.ResolvePrompt(ctx, PromptResolveRequest{
				SessionID: sid,
				PromptID:  promptID,
				Decision:  "approve",
				Scope:     PromptScopeProject,
			})
			resolveDone <- rerr
		}()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			ps, _ := svc.ListPrompts(ctx, sid)
			if len(ps) == 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		stopDone := make(chan error, 1)
		go func() {
			stopDone <- svc.StopSession(ctx, sid)
		}()
		time.Sleep(30 * time.Millisecond)
		_ = tx.Rollback()

		if err := <-stopDone; err != nil {
			t.Fatalf("StopSession: %v", err)
		}
		if resErr := <-resolveDone; !errors.Is(resErr, ErrPromptSettled) {
			t.Fatalf("ResolvePrompt err = %v, want ErrPromptSettled", resErr)
		}
		if dec := <-decCh; dec.Allow || !dec.Cancel {
			t.Fatalf("dec = %+v, want Allow=false Cancel=true", dec)
		}

		rules, err := svc.ListPermissionRules(ctx, ws)
		if err != nil {
			t.Fatalf("ListPermissionRules: %v", err)
		}
		wantRules := 0
		if preExisting {
			wantRules = 1
		}
		if len(rules) != wantRules {
			t.Fatalf("persisted rules = %d (%+v), want %d", len(rules), rules, wantRules)
		}
	}

	t.Run("deletes_newly_inserted_rule", func(t *testing.T) { runRace(t, false) })
	t.Run("preserves_preexisting_rule", func(t *testing.T) { runRace(t, true) })
}

func TestPiExtensionPromptRulesInputEditorAndConfirmNonAutoApprove(t *testing.T) {
	inPrompt := buildPromptFromInboundRequest("s1", "e1", "t1", "/ws", adapters.InboundRequest{
		RequestID: "r-in",
		Kind:      "extension_ui_request",
		Method:    "input",
		Payload:   json.RawMessage(`{"type":"extension_ui_request","id":"r-in","method":"input","title":"Query","placeholder":"Type keyword"}`),
	})
	if inPrompt.Kind != PromptKindQuestion || len(inPrompt.Questions) != 1 || !inPrompt.Questions[0].FreeText {
		t.Fatalf("Pi input dialog must produce 1 FreeText question, got %+v", inPrompt)
	}
	if inPrompt.Questions[0].Prompt != "Type keyword" {
		t.Fatalf("Pi input prompt text = %q, want placeholder", inPrompt.Questions[0].Prompt)
	}

	edPrompt := buildPromptFromInboundRequest("s1", "e1", "t1", "/ws", adapters.InboundRequest{
		RequestID: "r-ed",
		Kind:      "extension_ui_request",
		Method:    "editor",
		Payload:   json.RawMessage(`{"type":"extension_ui_request","id":"r-ed","method":"editor","title":"Edit goal","prefill":"Draft"}`),
	})
	if edPrompt.Kind != PromptKindQuestion || len(edPrompt.Questions) != 1 || !edPrompt.Questions[0].FreeText {
		t.Fatalf("Pi editor dialog must produce 1 FreeText question, got %+v", edPrompt)
	}

	cfmPrompt := buildPromptFromInboundRequest("s1", "e1", "t1", "/ws", adapters.InboundRequest{
		RequestID: "r-cfm",
		Kind:      "extension_ui_request",
		Method:    "confirm",
		Payload:   json.RawMessage(`{"type":"extension_ui_request","id":"r-cfm","method":"confirm","title":"Delete?","message":"Confirm"}`),
	})
	if cfmPrompt.Kind != PromptKindApproval || !cfmPrompt.RequiresUserInteraction || cfmPrompt.CanAutoApprove() {
		t.Fatalf("Pi confirm dialog must never auto-approve under full-access, got %+v", cfmPrompt)
	}

	agyPrompt := buildPromptFromInboundRequest("s1", "e1", "t1", "/ws", adapters.InboundRequest{
		RequestID: "r-agy",
		Kind:      "permission",
		Method:    "session/request_permission",
		Payload: json.RawMessage(
			`{"toolCall":{"toolCallId":"tc1","kind":"execute","title":"rg foo","rawInput":{"CommandLine":"rg foo","toolSummary":"Search foo"}}}`,
		),
	})
	if agyPrompt.Summary != "Search foo" || agyPrompt.CommandPreview != "rg foo" {
		t.Fatalf("agy permission prompt summary/command mismatch: %+v", agyPrompt)
	}
}

func TestUsageLedgerNativeRegressionSpeedRatioGuardAndLifecycleResets(t *testing.T) {
	var ledger sessionUsageLedger
	u1 := adapters.TokenUsage{
		SessionInputTokens: 10000, SessionCacheReadTokens: 40000, SessionOutputTokens: 2000,
	}
	ledger.apply("t1", &u1)
	u2 := adapters.TokenUsage{
		SessionInputTokens: 1500, SessionCacheReadTokens: 3000, SessionOutputTokens: 400,
	}
	ledger.apply("t2", &u2)
	if u2.SessionInputTokens != 11500 || u2.SessionCacheReadTokens != 43000 || u2.SessionOutputTokens != 2400 {
		t.Fatalf("regressed native session totals must accumulate monotonically: %+v", u2)
	}
	u3 := adapters.TokenUsage{
		SessionInputTokens: 2500, SessionCacheReadTokens: 7000, SessionOutputTokens: 900,
	}
	ledger.apply("t3", &u3)
	if u3.SessionInputTokens != 12500 || u3.SessionCacheReadTokens != 47000 || u3.SessionOutputTokens != 2900 {
		t.Fatalf("post-regression monotonic growth mismatch: %+v", u3)
	}

	var sp adapters.StreamSpeedTracker
	t0 := time.Now()
	sp.ObserveDelta(t0, "text", strings.Repeat("a", 20))
	sp.ObserveDelta(t0.Add(200*time.Millisecond), "text", strings.Repeat("b", 20))
	if tps, kind := sp.Estimate(4000, false); kind == "calibrated" || tps > 500 {
		t.Fatalf("unstreamed tool/reasoning bulk output must not produce inflated calibrated speed: (%.2f, %q)", tps, kind)
	}

	ctx := context.Background()
	db := openChatTestDB(t)
	var wireMu sync.Mutex
	var wires []chatjournal.WireEvent
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			wireMu.Lock()
			wires = append(wires, ev)
			wireMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-reset",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "claude",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	turn := svc.getLiveTurn("s-reset", "epoch-0")
	svc.applyAndPersistLiveUsage(ctx, "s-reset", turn, &adapters.TokenUsage{
		InputTokens: 1000, CacheReadTokens: 50000, OutputTokens: 500, TotalTokens: 51500, ContextWindow: 1000000,
	})
	svc.handleLiveCompactionStartEvent(ctx, "s-reset", turn)
	svc.handleLiveCompactionEvent(ctx, "s-reset", turn, adapters.SessionEvent{
		Kind:       adapters.EventCompaction,
		IsError:    true,
		StopReason: "failed",
		Detail:     "compaction aborted",
	})
	if svc.isLiveTurnCompacting("s-reset") {
		t.Fatal("failed compaction event must clear compacting state")
	}
	snap, err := svc.GetSession(ctx, "s-reset")
	if err != nil || snap.ContextUsage == nil || snap.ContextUsage.TotalTokens != 51500 {
		t.Fatalf("failed compaction must preserve existing ContextUsage, got %+v err=%v", snap.ContextUsage, err)
	}

	newModel := "claude-sonnet-4-6"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-reset",
		Model:     &newModel,
	}); err != nil {
		t.Fatalf("UpdateSessionOptions: %v", err)
	}
	snapAfterModel, err := svc.GetSession(ctx, "s-reset")
	if err != nil || snapAfterModel.ContextUsage == nil || snapAfterModel.ContextUsage.ContextWindow != 0 {
		t.Fatalf("model switch must clear stale 1M context_window, got %+v err=%v", snapAfterModel.ContextUsage, err)
	}

	if _, err := svc.HandoffSession(ctx, HandoffRequest{
		SessionID:   "s-reset",
		TargetAgent: "codex",
	}); err != nil {
		t.Fatalf("HandoffSession: %v", err)
	}
	snapAfterHandoff, err := svc.GetSession(ctx, "s-reset")
	if err != nil || snapAfterHandoff.ContextUsage != nil {
		t.Fatalf("harness switch must clear stale ContextUsage, got %+v err=%v", snapAfterHandoff.ContextUsage, err)
	}
}

func TestFreshSessionRequest1InstructionsCacheHitProtectionAndUsageDedup(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-fresh-req1",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO chat_items (
			session_id, epoch, sequence, ordinal, item_id, turn_item_id, kind, role, lifecycle_state, payload_json, created_at, updated_at
		) VALUES (
			?, 0, 1, 1, 'hs-1', 't-0', 'status', 'system', 'completed',
			'{"kind":"harness-switched"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
		)`,
		"s-fresh-req1",
	); err != nil {
		t.Fatalf("seed harness-switched status: %v", err)
	}

	entry := &liveSessionEntry{providerKind: "codex", freshSession: true}
	svc.recordFreshSessionFirstPrompt(entry, adapters.PromptRequest{
		Text: strings.Repeat("p", 4000),
	}, false)
	turn := &liveTurnState{entry: entry, epoch: "epoch-0", turnID: "t-1", active: true}
	svc.liveMu.Lock()
	entry.firstReqToolStarts = 3
	svc.liveMu.Unlock()

	t0 := time.Now()
	turn.speed.ObserveDelta(t0, "text", strings.Repeat("a", 80))
	turn.speed.ObserveDelta(t0.Add(250*time.Millisecond), "text", strings.Repeat("b", 120))
	turn.speed.ObserveDelta(t0.Add(500*time.Millisecond), "text", strings.Repeat("c", 120))

	raw1, changed1 := svc.applyAndPersistLiveUsageStatus(ctx, "s-fresh-req1", turn, &adapters.TokenUsage{
		InputTokens:   21000,
		OutputTokens:  200,
		TotalTokens:   21200,
		ContextWindow: 200000,
		UsageKey:      "req-1",
	})
	var u1 adapters.TokenUsage
	if !changed1 || json.Unmarshal([]byte(raw1), &u1) != nil {
		t.Fatalf("req-1 apply failed: changed=%v raw=%q", changed1, raw1)
	}
	if u1.InstructionsTokens != 20000 || u1.ConversationTokens != 1200 || u1.OutputSpeedKind != "calibrated" {
		t.Fatalf("fresh request-1 must capture instructions=20000 despite 3 tools & harness-switched + calibrated speed, got %+v", u1)
	}

	rawBare, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-fresh-req1", turn, &adapters.TokenUsage{
		TotalTokens:   21200,
		ContextWindow: 200000,
	})
	var uBare adapters.TokenUsage
	if json.Unmarshal([]byte(rawBare), &uBare) != nil || uBare.OutputSpeedKind != "calibrated" {
		t.Fatalf("bare usage_update must not downgrade calibrated speed to live: %+v", uBare)
	}

	raw2, changed2 := svc.applyAndPersistLiveUsageStatus(ctx, "s-fresh-req1", turn, &adapters.TokenUsage{
		InputTokens:     1000,
		CacheReadTokens: 19000,
		OutputTokens:    150,
		TotalTokens:     20150,
		ContextWindow:   200000,
		UsageKey:        "req-2",
	})
	var u2 adapters.TokenUsage
	if !changed2 || json.Unmarshal([]byte(raw2), &u2) != nil {
		t.Fatalf("req-2 apply failed: changed=%v raw=%q", changed2, raw2)
	}
	if u2.CacheHitPct < 94.9 || u2.CacheHitPct > 95.1 || u2.InstructionsTokens != 20000 {
		t.Fatalf("req-2 must compute 95%% cache hit and keep instructions=20000: %+v", u2)
	}

	rawDup, changedDup := svc.applyAndPersistLiveUsageStatus(ctx, "s-fresh-req1", turn, &adapters.TokenUsage{
		InputTokens:     1000,
		CacheReadTokens: 19000,
		OutputTokens:    150,
		TotalTokens:     20150,
		ContextWindow:   200000,
		UsageKey:        "req-2",
	})
	if rawDup == "" || changedDup {
		t.Fatalf("identical usage must be deduplicated without DB rewrite: changed=%v raw=%q", changedDup, rawDup)
	}

	rawCum, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-fresh-req1", turn, &adapters.TokenUsage{
		InputTokens:     22000,
		CacheReadTokens: 19000,
		OutputTokens:    350,
		PreserveContext: true,
		TurnCumulative:  true,
	})
	var uCum adapters.TokenUsage
	if json.Unmarshal([]byte(rawCum), &uCum) != nil {
		t.Fatalf("unmarshal cum usage: %v", rawCum)
	}
	if uCum.CacheHitPct < 94.9 || uCum.CacheHitPct > 95.1 {
		t.Fatalf("TurnCumulative turn-end usage must not dilute same-turn per-request CacheHitPct (95%%), got %.2f", uCum.CacheHitPct)
	}
}

func TestInstructionsTokensResumeSeedCompactionDurabilityAndLowTotalClamp(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var wireMu sync.Mutex
	var wireEvents []chatjournal.WireEvent
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			wireMu.Lock()
			wireEvents = append(wireEvents, ev)
			wireMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-resume-seed",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "agy",
	}); err != nil {
		t.Fatalf("CreateSession(s-resume-seed): %v", err)
	}
	initialJSON := `{"total_tokens":215026,"context_window":1048576,"conversation_tokens":215026,` +
		`"session_input_tokens":1287567,"session_cache_read_tokens":74665416,"session_output_tokens":348866,` +
		`"cache_hit_pct":98.45,"has_cache_hit_pct":true,"output_tokens_per_sec":422.5,"output_speed_kind":"calibrated"}`
	if _, err := db.ExecContext(
		ctx, `UPDATE chat_state SET context_usage_json = ? WHERE session_id = ?`, initialJSON, "s-resume-seed",
	); err != nil {
		t.Fatalf("seed persisted usage: %v", err)
	}

	resumeEntry := &liveSessionEntry{providerKind: "antigravity"}
	resumeTurn := &liveTurnState{entry: resumeEntry, epoch: "epoch-0", turnID: "t-resume"}
	svc.handleLiveUsageEvent(ctx, "s-resume-seed", resumeTurn, &adapters.TokenUsage{
		InstructionsTokens: 20245,
		ContextWindow:      1048576,
		PreserveContext:    true,
	})

	var persistedRaw string
	if err := db.QueryRowContext(
		ctx, `SELECT context_usage_json FROM chat_state WHERE session_id = ?`, "s-resume-seed",
	).Scan(&persistedRaw); err != nil {
		t.Fatalf("query persisted usage: %v", err)
	}
	var seeded adapters.TokenUsage
	if err := json.Unmarshal([]byte(persistedRaw), &seeded); err != nil {
		t.Fatalf("unmarshal persisted usage: %v", err)
	}
	if seeded.TotalTokens != 215026 || seeded.InstructionsTokens != 20245 || seeded.ConversationTokens != 194781 {
		t.Fatalf("resume seed breakdown mismatch: %+v", seeded)
	}
	if seeded.SessionInputTokens != 1287567 || seeded.SessionCacheReadTokens != 74665416 || seeded.SessionOutputTokens != 348866 {
		t.Fatalf("resume seed regressed or doubled Session*Tokens: %+v", seeded)
	}
	if !seeded.HasCacheHitPct || seeded.CacheHitPct < 98.4 || seeded.OutputTokensPerSec < 422.0 {
		t.Fatalf("resume seed dropped cache hit or speed: %+v", seeded)
	}
	wireMu.Lock()
	sawSeedWire := false
	for _, ev := range wireEvents {
		if strings.Contains(ev.ContextUsageJSON, `"instructions_tokens":20245`) &&
			strings.Contains(ev.ContextUsageJSON, `"conversation_tokens":194781`) {
			sawSeedWire = true
			break
		}
	}
	wireMu.Unlock()
	if !sawSeedWire {
		t.Fatal("resume seed did not broadcast updated WireEvent ContextUsageJSON")
	}

	rawLow, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-resume-seed", resumeTurn, &adapters.TokenUsage{
		TotalTokens:   5000,
		ContextWindow: 1048576,
	})
	var uLow adapters.TokenUsage
	if json.Unmarshal([]byte(rawLow), &uLow) != nil || uLow.InstructionsTokens != 5000 || uLow.ConversationTokens != 0 {
		t.Fatalf("transient low total must clamp emitted payload only: %+v", uLow)
	}
	if resumeEntry.instructionsTokens != 20245 {
		t.Fatalf("transient low total shrunk cached entry.instructionsTokens to %d, want 20245", resumeEntry.instructionsTokens)
	}
	rawNext, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-resume-seed", resumeTurn, &adapters.TokenUsage{
		TotalTokens:   50000,
		ContextWindow: 1048576,
	})
	var uNext adapters.TokenUsage
	if json.Unmarshal([]byte(rawNext), &uNext) != nil || uNext.InstructionsTokens != 20245 || uNext.ConversationTokens != 29755 {
		t.Fatalf("subsequent normal total must restore full 20245 instructions baseline: %+v", uNext)
	}

	rawComp, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-resume-seed", resumeTurn, &adapters.TokenUsage{
		ResetContext: true,
	})
	var uComp adapters.TokenUsage
	if json.Unmarshal([]byte(rawComp), &uComp) != nil || !uComp.ContextReset || uComp.InstructionsTokens != 20245 || uComp.TotalTokens != 0 {
		t.Fatalf("non-compaction reset with TotalTokens=0 must retain persisted instructions_tokens=20245: %+v", uComp)
	}
	stResume, err := svc.journal.GetState(ctx, "s-resume-seed")
	if err != nil {
		t.Fatalf("GetState(s-resume-seed): %v", err)
	}
	compactTurn := &liveTurnState{entry: resumeEntry, epoch: stResume.Epoch, turnID: "t-compact"}
	svc.handleLiveCompactionEvent(ctx, "s-resume-seed", compactTurn, adapters.SessionEvent{
		Kind:   adapters.EventCompaction,
		Detail: "Context compacted",
		Usage:  &adapters.TokenUsage{ResetContext: true},
	})
	snapAfterCompact, err := svc.GetSession(ctx, "s-resume-seed")
	if err != nil || snapAfterCompact.ContextUsage == nil ||
		!snapAfterCompact.ContextUsage.ContextReset ||
		snapAfterCompact.ContextUsage.TotalTokens != 20245 ||
		snapAfterCompact.ContextUsage.InstructionsTokens != 20245 ||
		snapAfterCompact.ContextUsage.ConversationTokens != 0 {
		t.Fatalf("compaction with unknown post-compact total must keep instructions baseline floor=20245: snap=%+v err=%v",
			snapAfterCompact.ContextUsage, err)
	}
	restartedEntry := &liveSessionEntry{providerKind: "antigravity"}
	restartedTurn := &liveTurnState{entry: restartedEntry, epoch: "epoch-0", turnID: "t-after-restart"}
	rawPostRestart, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-resume-seed", restartedTurn, &adapters.TokenUsage{
		TotalTokens:   49813,
		ContextWindow: 1048576,
	})
	var uPostRestart adapters.TokenUsage
	if json.Unmarshal([]byte(rawPostRestart), &uPostRestart) != nil ||
		uPostRestart.InstructionsTokens != 20245 || uPostRestart.ConversationTokens != 29568 {
		t.Fatalf("post-compaction restart must retain instructions_tokens=20245 from DB: %+v", uPostRestart)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-preserve-zero-total",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "agy",
	}); err != nil {
		t.Fatalf("CreateSession(s-preserve-zero-total): %v", err)
	}
	emptyEntry := &liveSessionEntry{providerKind: "antigravity"}
	emptyTurn := &liveTurnState{entry: emptyEntry, epoch: "epoch-0", turnID: "t-empty"}
	rawEmptySeed, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-preserve-zero-total", emptyTurn, &adapters.TokenUsage{
		InstructionsTokens: 18500,
		ContextWindow:      1048576,
		PreserveContext:    true,
	})
	var uEmptySeed adapters.TokenUsage
	if json.Unmarshal([]byte(rawEmptySeed), &uEmptySeed) != nil ||
		uEmptySeed.InstructionsTokens != 18500 || emptyEntry.instructionsTokens != 18500 {
		t.Fatalf("preserveCtx && TotalTokens==0 must cache & persist InstructionsTokens=18500: %+v entry=%d",
			uEmptySeed, emptyEntry.instructionsTokens)
	}
	rawFirstBare, _ := svc.applyAndPersistLiveUsageStatus(ctx, "s-preserve-zero-total", emptyTurn, &adapters.TokenUsage{
		TotalTokens:   49800,
		ContextWindow: 1048576,
	})
	var uFirstBare adapters.TokenUsage
	if json.Unmarshal([]byte(rawFirstBare), &uFirstBare) != nil ||
		uFirstBare.InstructionsTokens != 18500 || uFirstBare.ConversationTokens != 31300 {
		t.Fatalf("bare usage after zero-total preserveCtx seed mismatch: %+v", uFirstBare)
	}

	turnDone := make(chan struct{}, 1)
	seedOnOpenAdp := &openSeedTestAdapter{
		onOpen: func(cfg adapters.SessionConfig) {
			cfg.OnEvent(adapters.SessionEvent{
				Kind: adapters.EventUsage,
				Usage: &adapters.TokenUsage{
					InstructionsTokens: 20245,
					ContextWindow:      1048576,
					PreserveContext:    true,
				},
			})
		},
		onSend: func(cfg adapters.SessionConfig, _ adapters.PromptRequest) {
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-open-seed"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-open-seed", Delta: "ok"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-open-seed"})
			turnDone <- struct{}{}
		},
	}
	svcOpen, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att-open"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return seedOnOpenAdp, nil },
	})
	if err != nil {
		t.Fatalf("NewService(open): %v", err)
	}
	t.Cleanup(svcOpen.Close)

	if _, err := svcOpen.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-sync-open-seed",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "agy",
	}); err != nil {
		t.Fatalf("CreateSession(s-sync-open-seed): %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_sessions SET provider_session_id = 'agy-prev-1' WHERE id = ?`, "s-sync-open-seed"); err != nil {
		t.Fatalf("set provider_session_id: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET context_usage_json = ? WHERE session_id = ?`, initialJSON, "s-sync-open-seed"); err != nil {
		t.Fatalf("seed s-sync-open-seed usage: %v", err)
	}
	if _, err := svcOpen.Send(ctx, SendRequest{SessionID: "s-sync-open-seed", MessageID: "m-open-1", Text: "hi"}); err != nil {
		t.Fatalf("Send(s-sync-open-seed): %v", err)
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sync-open-seed turn")
	}
	var openSeedRaw string
	if err := db.QueryRowContext(
		ctx, `SELECT context_usage_json FROM chat_state WHERE session_id = ?`, "s-sync-open-seed",
	).Scan(&openSeedRaw); err != nil {
		t.Fatalf("query s-sync-open-seed usage: %v", err)
	}
	var openSeedUsage adapters.TokenUsage
	if err := json.Unmarshal([]byte(openSeedRaw), &openSeedUsage); err != nil {
		t.Fatalf("unmarshal s-sync-open-seed usage: %v", err)
	}
	if openSeedUsage.TotalTokens != 215026 || openSeedUsage.InstructionsTokens != 20245 || openSeedUsage.ConversationTokens != 194781 {
		t.Fatalf("synchronous Open() resume-seed EventUsage was dropped or corrupted: %+v", openSeedUsage)
	}
}

func TestSessionSnapshotModelLabelEffectiveWindowAndLiveCatalogSync(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	var probeCalls atomic.Int32
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		CatalogProbe: catalog.ProbeFunc(func(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
			probeCalls.Add(1)
			return catalog.ProbeResult{}, errors.New("unexpected cold probe")
		}),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.catalog.MergeLiveModels(ctx, catalog.Scope{
		ScopeKey:  "agy",
		AgentKind: "agy",
	}, []catalog.ModelInfo{{
		ID:          "gemini-4-neon",
		DisplayName: "Gemini Neon",
		Family:      "gemini-4-neon",
		Efforts:     []string{"low", "medium", "high", "xhigh"},
		Metadata:    map[string]string{"effort_wire:xhigh": "gemini-4-neon-xhigh"},
	}}); err != nil {
		t.Fatalf("seed agy catalog: %v", err)
	}
	if _, err := svc.catalog.MergeLiveModels(ctx, catalog.Scope{
		ScopeKey:  "pi",
		AgentKind: "pi",
		WSLDistro: "Ubuntu-24.04",
	}, []catalog.ModelInfo{{
		ID:            "kimi-coding/k3.2-flash",
		DisplayName:   "Kimi K3.2 Flash",
		ContextWindow: 1048576,
	}}); err != nil {
		t.Fatalf("seed pi wsl catalog: %v", err)
	}
	if _, err := svc.catalog.MergeLiveModels(ctx, catalog.Scope{
		ScopeKey:  "codex",
		AgentKind: "codex",
	}, []catalog.ModelInfo{{
		ID:          "gpt-6-luna",
		DisplayName: "GPT-6-Luna",
	}}); err != nil {
		t.Fatalf("seed codex catalog: %v", err)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-agy-snap", WorkspaceDir: t.TempDir(), ProviderKind: "agy",
	}); err != nil {
		t.Fatalf("CreateSession(agy): %v", err)
	}
	agyModel := "gemini-4-neon"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-agy-snap", Model: &agyModel,
	}); err != nil {
		t.Fatalf("UpdateSessionOptions(agy): %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET context_usage_json = ? WHERE session_id = ?`,
		`{"total_tokens":450000,"context_window":1048576,"instructions_tokens":20245,"conversation_tokens":429755}`,
		"s-agy-snap",
	); err != nil {
		t.Fatalf("seed persisted agy 1M usage: %v", err)
	}
	snapAgy, err := svc.GetSession(ctx, "s-agy-snap")
	if err != nil {
		t.Fatalf("GetSession(agy): %v", err)
	}
	if snapAgy.ModelLabel != "Gemini Neon" {
		t.Fatalf("agy ModelLabel = %q, want Gemini Neon", snapAgy.ModelLabel)
	}
	if snapAgy.ContextUsage == nil || snapAgy.ContextUsage.ContextWindow != adapters.AntigravityAutoCompactContextWindow {
		t.Fatalf("persisted agy 1M context_window must normalize to 512K, got %+v", snapAgy.ContextUsage)
	}

	wireAgyModel := "gemini-4-neon-xhigh"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-agy-snap", Model: &wireAgyModel,
	}); err != nil {
		t.Fatalf("UpdateSessionOptions(agy wire): %v", err)
	}
	snapAgyWire, err := svc.GetSession(ctx, "s-agy-snap")
	if err != nil || snapAgyWire.ModelLabel != "Gemini Neon" {
		t.Fatalf("unfolded agy wire model must resolve to Gemini Neon, got (%q, %v)", snapAgyWire.ModelLabel, err)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-pi-wsl", EnvID: "wsl:Ubuntu-24.04", WorkspaceDir: "/home/dev/repo", ProviderKind: "pi",
	}); err != nil {
		t.Fatalf("CreateSession(pi): %v", err)
	}
	piModel := "kimi-coding/k3.2-flash"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-pi-wsl", Model: &piModel,
	}); err != nil {
		t.Fatalf("UpdateSessionOptions(pi): %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET context_usage_json = ? WHERE session_id = ?`,
		`{"total_tokens":41436}`, "s-pi-wsl",
	); err != nil {
		t.Fatalf("seed pi usage without context_window: %v", err)
	}
	snapPi, err := svc.GetSession(ctx, "s-pi-wsl")
	if err != nil || snapPi.ModelLabel != "Kimi K3.2 Flash" ||
		snapPi.ContextUsage == nil || snapPi.ContextUsage.ContextWindow != 1048576 {
		t.Fatalf("pi WSL snapshot must resolve ModelLabel and cached ContextWindow=1048576: (%+v, %v)", snapPi, err)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-codex-snap", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession(codex): %v", err)
	}
	codexModel := "gpt-6-luna"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-codex-snap", Model: &codexModel,
	}); err != nil {
		t.Fatalf("UpdateSessionOptions(codex): %v", err)
	}
	snapCodex, err := svc.GetSession(ctx, "s-codex-snap")
	if err != nil || snapCodex.ModelLabel != "GPT-6-Luna" {
		t.Fatalf("codex snapshot ModelLabel = (%q, %v), want GPT-6-Luna", snapCodex.ModelLabel, err)
	}
	if probeCalls.Load() != 0 {
		t.Fatalf("GetSession must resolve cached model labels with zero CLI probes, got %d", probeCalls.Load())
	}

	if _, err := svc.catalog.MergeLiveModels(ctx, catalog.Scope{
		ScopeKey: "agy", AgentKind: "agy",
	}, []catalog.ModelInfo{{
		ID:          "gemini-4-neon",
		DisplayName: "Gemini 4 Neon",
	}}); err != nil {
		t.Fatalf("seed stale Gemini 4 Neon: %v", err)
	}
	turnDone := make(chan struct{}, 1)
	svcLive, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att-live"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &openSeedTestAdapter{
				liveModels: []catalog.ModelInfo{{
					ID:            "gemini-4-neon",
					DisplayName:   "Gemini Neon",
					ContextWindow: 512000,
				}},
				onSend: func(cfg adapters.SessionConfig, _ adapters.PromptRequest) {
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-ml"})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-ml", Delta: "ok"})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-ml"})
					turnDone <- struct{}{}
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService(live): %v", err)
	}
	t.Cleanup(svcLive.Close)
	if _, err := svcLive.Send(ctx, SendRequest{SessionID: "s-agy-snap", MessageID: "m-ml-1", Text: "hi"}); err != nil {
		t.Fatalf("Send(live model sync): %v", err)
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for live model sync turn")
	}
	refreshedSnap, err := svcLive.GetSession(ctx, "s-agy-snap")
	if err != nil || refreshedSnap.ModelLabel != "Gemini Neon" {
		t.Fatalf("live session ModelLister must overwrite stale Gemini 4 Neon in catalog, got (%q, %v)",
			refreshedSnap.ModelLabel, err)
	}
}

type openSeedTestAdapter struct {
	onOpen     func(cfg adapters.SessionConfig)
	onSend     func(cfg adapters.SessionConfig, req adapters.PromptRequest)
	liveModels []catalog.ModelInfo
}

func (a *openSeedTestAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "open-seed", Provider: "antigravity"}
}

func (a *openSeedTestAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *openSeedTestAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	if a.onOpen != nil {
		a.onOpen(cfg)
	}
	return &openSeedTestSession{cfg: cfg, onSend: a.onSend, liveModels: a.liveModels}, nil
}

type openSeedTestSession struct {
	cfg        adapters.SessionConfig
	onSend     func(cfg adapters.SessionConfig, req adapters.PromptRequest)
	liveModels []catalog.ModelInfo
}

func (s *openSeedTestSession) ListModels(context.Context) ([]catalog.ModelInfo, error) {
	return slices.Clone(s.liveModels), nil
}

func (s *openSeedTestSession) SessionID() string { return "agy-prev-1" }

func (s *openSeedTestSession) Send(_ context.Context, req adapters.PromptRequest) error {
	if s.onSend != nil {
		s.onSend(s.cfg, req)
	}
	return nil
}

func (s *openSeedTestSession) Interrupt(context.Context) error                { return nil }
func (s *openSeedTestSession) SetModel(context.Context, string, string) error { return nil }
func (s *openSeedTestSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *openSeedTestSession) Close(context.Context) error { return nil }

func TestMidTurnAutoCompactionWireCompactingDividerAndSilentCancel(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	turnDone := make(chan struct{}, 2)
	var wireMu sync.Mutex
	var wireEvents []chatjournal.WireEvent

	adp := &openSeedTestAdapter{
		onSend: func(cfg adapters.SessionConfig, req adapters.PromptRequest) {
			if req.Text == "run-auto" {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-auto"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventToolStart, TurnID: "turn-auto", ItemID: "tc-1", ToolName: "read_file"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventToolEnd, TurnID: "turn-auto", ItemID: "tc-1", ToolName: "read_file"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventCompactionStart, TurnID: "turn-auto"})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:   adapters.EventCompaction,
					TurnID: "turn-auto",
					Detail: "Context compacted (515.0k → 44.7k tokens)",
					Usage: &adapters.TokenUsage{
						TotalTokens:        44700,
						ContextWindow:      512000,
						InstructionsTokens: 20200,
						ConversationTokens: 24500,
						ResetContext:       true,
					},
				})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-auto", Delta: "all done"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-auto"})
			} else {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-cancel"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventCompactionStart, TurnID: "turn-cancel"})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:       adapters.EventCompaction,
					TurnID:     "turn-cancel",
					IsError:    true,
					StopReason: "cancelled",
				})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-cancel", Delta: "normal reply"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-cancel"})
			}
			turnDone <- struct{}{}
		},
	}

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			wireMu.Lock()
			wireEvents = append(wireEvents, ev)
			wireMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-agy-auto",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "agy",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-agy-auto", MessageID: "u-1", Text: "run-auto"}); err != nil {
		t.Fatalf("Send(run-auto): %v", err)
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auto-compaction turn")
	}

	wireMu.Lock()
	evAuto := append([]chatjournal.WireEvent(nil), wireEvents...)
	wireEvents = nil
	wireMu.Unlock()

	sawStartWire, sawEndDividerWire := false, false
	for _, ev := range evAuto {
		if ev.TurnRunning && ev.Compacting != nil && *ev.Compacting {
			sawStartWire = true
		}
		if ev.TurnRunning && ev.Compacting != nil && !*ev.Compacting &&
			strings.Contains(ev.ContextUsageJSON, `"total_tokens":44700`) {
			for _, it := range ev.Items {
				if it.Kind == chatjournal.ItemKindStatus &&
					strings.Contains(it.PayloadJSON, `"presentation":"compaction"`) &&
					strings.Contains(it.PayloadJSON, "515.0k → 44.7k tokens") {
					sawEndDividerWire = true
				}
			}
		}
	}
	if !sawStartWire || !sawEndDividerWire {
		t.Fatalf("mid-turn auto-compaction wire events missing: start=%v endDivider=%v events=%+v",
			sawStartWire, sawEndDividerWire, evAuto)
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-agy-auto"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	toolIdx, cmpIdx, asstIdx := -1, -1, -1
	for i, it := range page.Items {
		switch {
		case it.Kind == chatjournal.ItemKindToolCall && toolIdx < 0:
			toolIdx = i
		case it.Kind == chatjournal.ItemKindStatus && strings.Contains(it.PayloadJSON, `"presentation":"compaction"`):
			cmpIdx = i
		case it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant":
			asstIdx = i
		}
	}
	if toolIdx < 0 || cmpIdx <= toolIdx || asstIdx <= cmpIdx {
		t.Fatalf("persisted chronology mismatch: tool=%d cmp=%d asst=%d items=%+v", toolIdx, cmpIdx, asstIdx, page.Items)
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-agy-auto", MessageID: "u-2", Text: "run-cancel"}); err != nil {
		t.Fatalf("Send(run-cancel): %v", err)
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for silent-cancel turn")
	}

	wireMu.Lock()
	evCancel := append([]chatjournal.WireEvent(nil), wireEvents...)
	wireMu.Unlock()
	sawCancelClear := false
	for _, ev := range evCancel {
		if ev.NoticeText != "" {
			t.Fatalf("silent auto-compaction cancel must not emit NoticeText: %+v", ev)
		}
		if ev.TurnRunning && ev.Compacting != nil && !*ev.Compacting && len(ev.Items) == 0 {
			sawCancelClear = true
		}
	}
	if !sawCancelClear {
		t.Fatalf("expected silent Compacting=false wire event without divider: %+v", evCancel)
	}
}

func TestElicitationJSONSchemaParsingValidationAndResponseRouting(t *testing.T) {
	t.Run("agy_oneof_other_folding_order_and_routing", func(t *testing.T) {
		payload := json.RawMessage(`{
			"mode":"form",
			"message":"The agent has 3 questions.",
			"requestedSchema":{
				"type":"object",
				"properties":{
					"q1":{
						"type":"string",
						"title":"1. Product shape?",
						"oneOf":[
							{"const":"1","title":"(Recommended) Standalone Factory"},
							{"const":"2","title":"Inside Bots"}
						]
					},
					"q1_other":{"type":"string","title":"Other","description":"Optional free-form answer"},
					"q2":{
						"type":"array",
						"title":"2. Enabled runners?",
						"minItems":1,
						"items":{"anyOf":[{"const":"a","title":"(Recommended) Native"},{"const":"b","title":"Docker"}]}
					},
					"q2_other":{"type":"string","title":"Other"},
					"q10":{
						"type":"string",
						"title":"10. Storage?",
						"oneOf":[{"const":"1","title":"Separate DB"},{"const":"2","title":"Shared DB"}]
					},
					"q10_other":{"type":"string","title":"Other"}
				}
			}
		}`)
		p := buildPromptFromInboundRequest("s1", "e1", "t1", "", adapters.InboundRequest{
			RequestID: "1", Kind: "elicitation", Method: "elicitation/create", Payload: payload,
		})
		if p.Kind != PromptKindForm || len(p.Questions) != 3 {
			t.Fatalf("got kind=%q len=%d questions=%+v, want form with 3 folded questions", p.Kind, len(p.Questions), p.Questions)
		}
		if p.Questions[0].ID != "q1" || p.Questions[1].ID != "q2" || p.Questions[2].ID != "q10" {
			t.Fatalf("question order = [%s %s %s], want [q1 q2 q10]", p.Questions[0].ID, p.Questions[1].ID, p.Questions[2].ID)
		}
		q1 := p.Questions[0]
		if len(q1.Options) != 2 || !q1.Options[0].Recommended || q1.Options[0].Label != "Standalone Factory" ||
			!q1.FreeText || q1.OtherFieldID != "q1_other" {
			t.Fatalf("unexpected q1: %+v", q1)
		}
		q2 := p.Questions[1]
		if !q2.MultiSelect || q2.Type != "array" || len(q2.Options) != 2 || !q2.Options[0].Recommended || q2.OtherFieldID != "q2_other" {
			t.Fatalf("unexpected q2: %+v", q2)
		}

		req := PromptResolveRequest{
			Decision:      "answer",
			Answers:       map[string][]string{"q2": {"a"}, "q10": {"Separate DB"}},
			CustomAnswers: map[string]string{"q1": "Use bots to control factory", "q2": "extra-runner"},
		}
		if err := ValidatePromptAnswer(p, req); err != nil {
			t.Fatalf("ValidatePromptAnswer: %v", err)
		}
		dec := decisionFromResolution(p, "approve", PromptScopeOnce, "", req)
		if _, leaked := dec.FormResponse["q1"]; leaked {
			t.Fatalf("custom-only answer must not write invalid q1 key: %+v", dec.FormResponse)
		}
		if dec.FormResponse["q1_other"] != "Use bots to control factory" {
			t.Fatalf("q1_other = %v, want custom text", dec.FormResponse["q1_other"])
		}
		if gotArr, ok := dec.FormResponse["q2"].([]string); !ok || !slices.Equal(gotArr, []string{"a"}) {
			t.Fatalf("q2 = %#v, want []string{\"a\"}", dec.FormResponse["q2"])
		}
		if dec.FormResponse["q2_other"] != "extra-runner" {
			t.Fatalf("q2_other = %v, want extra-runner", dec.FormResponse["q2_other"])
		}
		if dec.FormResponse["q10"] != "1" {
			t.Fatalf("q10 label must canonicalize to const '1', got %#v", dec.FormResponse["q10"])
		}

		badOptReq := PromptResolveRequest{Decision: "answer", Answers: map[string][]string{"q1": {"99"}}}
		if err := ValidatePromptAnswer(p, badOptReq); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid option ID on folded _other question must fail, got %v", err)
		}
	})

	t.Run("other_sentinel_typed_primitives_ref_nullable_and_empty_accept", func(t *testing.T) {
		payload := json.RawMessage(`{
			"mode":"form",
			"requestedSchema":{
				"type":"object",
				"required":["env","dry_run","replicas"],
				"$defs":{
					"EnvChoice":{
						"type":"string",
						"oneOf":[
							{"const":"staging","title":"Staging"},
							{"const":"other","title":"Other"}
						]
					}
				},
				"properties":{
					"env":{"$ref":"#/$defs/EnvChoice","title":"Env"},
					"env_other":{"type":"string","title":"Custom Env"},
					"dry_run":{"type":"boolean","title":"Dry Run","default":true},
					"replicas":{"anyOf":[{"type":"integer","minimum":1,"maximum":8},{"type":"null"}],"title":"Replicas"},
					"tier":{"type":"integer","oneOf":[{"const":1,"title":"Low"},{"const":2,"title":"High"}]},
					"note":{"type":["string","null"],"minLength":3}
				}
			}
		}`)
		p := buildPromptFromInboundRequest("s1", "e1", "t1", "", adapters.InboundRequest{
			RequestID: "2", Kind: "elicitation", Method: "elicitation/create", Payload: payload,
		})
		if len(p.Questions) != 5 {
			t.Fatalf("expected 5 questions (env_other folded), got %d: %+v", len(p.Questions), p.Questions)
		}
		if p.Questions[1].Type != "boolean" || len(p.Questions[1].Options) != 2 || p.Questions[1].Default != true {
			t.Fatalf("unexpected boolean question: %+v", p.Questions[1])
		}
		if p.Questions[2].Type != "integer" || !p.Questions[2].Required {
			t.Fatalf("nullable integer did not unwrap cleanly: %+v", p.Questions[2])
		}

		req := PromptResolveRequest{
			Decision:      "answer",
			Answers:       map[string][]string{"dry_run": {"true"}, "tier": {"High"}},
			CustomAnswers: map[string]string{"env": "cluster-west", "replicas": "4", "note": "ok!"},
		}
		if err := ValidatePromptAnswer(p, req); err != nil {
			t.Fatalf("ValidatePromptAnswer(typed): %v", err)
		}
		dec := decisionFromResolution(p, "approve", PromptScopeOnce, "", req)
		if dec.FormResponse["env"] != "other" || dec.FormResponse["env_other"] != "cluster-west" {
			t.Fatalf("explicit other sentinel must populate both env & env_other: %+v", dec.FormResponse)
		}
		if v, ok := dec.FormResponse["dry_run"].(bool); !ok || !v {
			t.Fatalf("dry_run = %#v, want bool true", dec.FormResponse["dry_run"])
		}
		if v, ok := dec.FormResponse["replicas"].(int64); !ok || v != 4 {
			t.Fatalf("replicas = %#v, want int64(4)", dec.FormResponse["replicas"])
		}
		if v, ok := dec.FormResponse["tier"].(int64); !ok || v != 2 {
			t.Fatalf("tier = %#v, want int64(2)", dec.FormResponse["tier"])
		}

		for name, bad := range map[string]PromptResolveRequest{
			"replicas-oor": {
				Answers:       map[string][]string{"dry_run": {"true"}},
				CustomAnswers: map[string]string{"env": "x", "replicas": "99"},
			},
			"replicas-nan": {
				Answers:       map[string][]string{"dry_run": {"true"}},
				CustomAnswers: map[string]string{"env": "x", "replicas": "abc"},
			},
			"note-short": {
				Answers:       map[string][]string{"dry_run": {"true"}},
				CustomAnswers: map[string]string{"env": "x", "replicas": "2", "note": "ab"},
			},
		} {
			if err := ValidatePromptAnswer(p, bad); !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("%s: expected ErrInvalidArgument, got %v", name, err)
			}
		}

		optOnly := buildPromptFromInboundRequest("s1", "e1", "t1", "", adapters.InboundRequest{
			RequestID: "3", Kind: "elicitation", Method: "elicitation/create",
			Payload: json.RawMessage(`{"mode":"form","requestedSchema":{"type":"object","properties":{"x":{"type":"string"}}}}`),
		})
		emptyDec := decisionFromResolution(optOnly, "approve", PromptScopeOnce, "", PromptResolveRequest{Decision: "answer"})
		if emptyDec.FormResponse == nil {
			t.Fatal("accepted all-optional form must produce non-nil FormResponse map")
		}
	})

	t.Run("codex_question_list_isother_issecret_null_options_and_url_mode", func(t *testing.T) {
		p := buildPromptFromInboundRequest("s1", "e1", "t1", "", adapters.InboundRequest{
			RequestID: "4", Kind: "codex_server_request", Method: "item/tool/requestUserInput",
			Payload: json.RawMessage(`{
				"questions":[
					{"id":" choice ","header":"Choice","question":"Pick one","isOther":true,"options":[{"label":"(Recommended) A","description":"Opt A"}]},
					{"id":"token","header":"Token","question":"API Key","isSecret":true,"options":null}
				]
			}`),
		})
		if len(p.Questions) != 2 || !p.Questions[0].FreeText || !p.Questions[0].Options[0].Recommended ||
			!p.Questions[1].FreeText || !p.Questions[1].Secret {
			t.Fatalf("unexpected Codex questions: %+v", p.Questions)
		}
		dec := decisionFromResolution(p, "approve", PromptScopeOnce, "", PromptResolveRequest{
			Decision:      "answer",
			Answers:       map[string][]string{"choice": {"A"}},
			CustomAnswers: map[string]string{"token": "sec-123"},
		})
		ansMap, _ := dec.FormResponse["answers"].(map[string]any)
		if got, ok := ansMap[" choice "].([]string); !ok || !slices.Equal(got, []string{"(Recommended) A"}) {
			t.Fatalf("native whitespace question ID not preserved: %#v", dec.FormResponse)
		}

		urlP := buildPromptFromInboundRequest("s1", "e1", "t1", "", adapters.InboundRequest{
			RequestID: "5", Kind: "elicitation", Method: "elicitation/create",
			Payload: json.RawMessage(`{"mode":"url","message":"Authorize GitHub","url":"https://github.com/login/device"}`),
		})
		if urlP.Kind != PromptKindForm || urlP.CommandPreview != "https://github.com/login/device" {
			t.Fatalf("unexpected URL-mode elicitation: %+v", urlP)
		}
	})
}
