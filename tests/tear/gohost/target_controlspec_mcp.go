package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	"github.com/Rycen7822/NeoWarp/internal/chat"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/controlspec"
	"github.com/Rycen7822/NeoWarp/internal/mcpserver"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func init() {
	registerTarget("controlspec_mcp_core", openCtrlMCPCoreTarget)
}

type ctrlMCPAction struct {
	Op                string `json:"op"`
	Preset            string `json:"preset,omitempty"`
	PluginEnabled     bool   `json:"pluginEnabled,omitempty"`
	ExternalEnabled   bool   `json:"externalEnabled,omitempty"`
	BotsEnabled       bool   `json:"botsEnabled,omitempty"`
	DesktopAttached   bool   `json:"desktopAttached,omitempty"`
	WSLEnabled        bool   `json:"wslEnabled,omitempty"`
	Sub               string `json:"sub,omitempty"`
	Caller            string `json:"caller,omitempty"`
	MutID             string `json:"mutId,omitempty"`
	Variant           string `json:"variant,omitempty"`
	Tool              string `json:"tool,omitempty"`
	TargetProject     string `json:"targetProject,omitempty"`
	SpoofCrossProject bool   `json:"spoofCrossProject,omitempty"`
	SelfPromptMode    string `json:"selfPromptMode,omitempty"`
	ReplayOnly        bool   `json:"replayOnly,omitempty"`
	Focus             bool   `json:"focus,omitempty"`
	WithApprovalID    bool   `json:"withApprovalId,omitempty"`
	AllowCrossAuth    bool   `json:"allowCrossAuth,omitempty"`
	ApproveConfirm    bool   `json:"approveConfirm,omitempty"`
	ProbeKind         string `json:"probeKind,omitempty"`
	DirectHTTP        bool   `json:"directHttp,omitempty"`
	Initiator         string `json:"initiator,omitempty"`
	UIKind            string `json:"uiKind,omitempty"`
	UIPath            string `json:"uiPath,omitempty"`
	AutoApproveUI     bool   `json:"autoApproveUi,omitempty"`
	RiskL3            bool   `json:"riskL3,omitempty"`
	OpenDelayMS       int    `json:"openDelayMs,omitempty"`
	OpenFail          bool   `json:"openFail,omitempty"`
	SessionSlot       string `json:"sessionSlot,omitempty"`
}

type ctrlMCPTarget struct {
	bug      string
	dir      string
	ownDir   bool
	wsDir    string
	clock    *fakeClock
	receipts *controlspec.MemoryReceiptStore
	mcpSrv   *mcpserver.Server
	relay    *relay.BotToolRelay
	origin   string
	httpCli  *http.Client

	mu               sync.Mutex
	tokens           map[string]string
	tokenIDs         map[string]string
	revokedTokens    []string
	allMinted        map[string]struct{}
	allowCrossAuth   atomic.Bool
	confirmApproved  atomic.Bool
	confirmExecCount atomic.Int64
	crossAuthCalls   atomic.Int64
	dispatchCalls    atomic.Int64
	strippedViolated atomic.Bool

	rcMu          sync.Mutex
	rcClock       *fakeClock
	rcStore       *controlspec.MemoryReceiptStore
	rcInFlight    map[string]int
	rcDoubleExec  bool
	rcOverwritten bool
	rcSeq         int

	db               *sql.DB
	chatSvc          *chat.Service
	chatOpenDelayMS  atomic.Int32
	chatOpenFail     atomic.Bool
	chatClosedSlots  map[string]bool
	chatSendSeq      atomic.Int64
	chatLastTokenRaw map[string]string
}

type ctrlMCPFakeAdapter struct {
	t *ctrlMCPTarget
}

func (a *ctrlMCPFakeAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "codex", Provider: "codex"}
}

func (a *ctrlMCPFakeAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *ctrlMCPFakeAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	if delay := int(a.t.chatOpenDelayMS.Load()); delay > 0 {
		select {
		case <-time.After(time.Duration(delay) * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if a.t.chatOpenFail.Load() {
		return nil, errors.New("simulated adapter open failure")
	}
	return &ctrlMCPFakeSession{onEvent: cfg.OnEvent}, nil
}

type ctrlMCPFakeSession struct {
	onEvent func(adapters.SessionEvent)
}

func (s *ctrlMCPFakeSession) SessionID() string { return "fake-live" }

func (s *ctrlMCPFakeSession) Send(_ context.Context, req adapters.PromptRequest) error {
	if s.onEvent != nil {
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + req.Text})
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-" + req.Text, Delta: "ok"})
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-" + req.Text})
	}
	return nil
}

func (s *ctrlMCPFakeSession) Interrupt(context.Context) error                { return nil }
func (s *ctrlMCPFakeSession) SetModel(context.Context, string, string) error { return nil }
func (s *ctrlMCPFakeSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *ctrlMCPFakeSession) Close(context.Context) error { return nil }

func openCtrlMCPCoreTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	wsDir := filepath.Join(dir, "ws-a")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(wsDir, "README.md"), []byte("hello"), 0o644); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	db, err := openMigratedSQLite(dir)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	clk := newFakeClock()
	rcClk := newFakeClock()
	t := &ctrlMCPTarget{
		bug:              req.Bug,
		dir:              dir,
		ownDir:           ownDir,
		wsDir:            wsDir,
		clock:            clk,
		receipts:         controlspec.NewMemoryReceiptStore(16, 5*time.Minute),
		tokens:           make(map[string]string),
		tokenIDs:         make(map[string]string),
		allMinted:        make(map[string]struct{}),
		rcClock:          rcClk,
		rcStore:          controlspec.NewMemoryReceiptStore(2, 60*time.Second),
		rcInFlight:       make(map[string]int),
		db:               db,
		chatClosedSlots:  make(map[string]bool),
		chatLastTokenRaw: make(map[string]string),
		httpCli:          &http.Client{Timeout: 3 * time.Second},
	}
	t.receipts.SetClock(clk.Now)
	t.rcStore.SetClock(rcClk.Now)

	t.mcpSrv = mcpserver.New(mcpserver.Config{
		Receipts:        t.receipts,
		PluginEnabled:   false,
		ExternalEnabled: false,
		Now:             clk.Now,
		CrossProjectAuthorizer: func(
			_ context.Context,
			_ mcpserver.CallerIdentity,
			_ controlspec.Operation,
			args map[string]any,
			_ *mcpserver.GuardError,
		) (bool, error) {
			t.crossAuthCalls.Add(1)
			if _, exists := args["cross_project_approved"]; exists {
				t.strippedViolated.Store(true)
			}
			return t.allowCrossAuth.Load(), nil
		},
		Dispatcher: mcpserver.DispatchFunc(func(
			_ context.Context,
			caller mcpserver.CallerIdentity,
			op controlspec.Operation,
			args map[string]any,
		) (any, error) {
			if _, exists := args["cross_project_approved"]; exists {
				t.strippedViolated.Store(true)
			}
			if op.Name == "terminal.send" || op.EffectiveRequiresConfirm(args) {
				if !t.confirmApproved.Load() {
					return map[string]any{
						"status":                "confirmation_required",
						"confirmation_required": true,
						"approval_id":           "appr-sim-1",
						"operation":             op.Name,
					}, nil
				}
				n := t.confirmExecCount.Add(1)
				return map[string]any{"status": "executed", "op": op.Name, "exec_seq": n}, nil
			}
			n := t.dispatchCalls.Add(1)
			return map[string]any{"status": "executed", "op": op.Name, "caller": caller.Preset, "seq": n}, nil
		}),
	})

	t.relay = relay.NewBotToolRelay(relay.RelayConfig{})
	t.relay.SetADEHandler(t.mcpSrv)
	origin, err := t.relay.EnsureListening()
	if err != nil {
		_ = t.Close()
		return nil, err
	}
	t.origin = origin

	botTok, botTID, err := t.mcpSrv.MintToken(mcpserver.CallerIdentity{
		Preset:      controlspec.PresetBot,
		Initiator:   "bot",
		BotID:       "bot-1",
		WorkerID:    "worker-1",
		SessionID:   "sess-bot-1",
		ProjectID:   "proj-a",
		WorkspaceID: "ws-a",
	})
	if err != nil {
		_ = t.Close()
		return nil, err
	}
	t.recordToken("bot", botTok, botTID, false)

	chatSvc, err := chat.NewService(chat.ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(dir, "att"),
		RepoRoot:           wsDir,
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &ctrlMCPFakeAdapter{t: t}, nil
		},
		ResolveMCPServers: func(_ context.Context, sess chatjournal.Session, _ string) []adapters.MCPServerSpec {
			pluginOn, _ := t.mcpSrv.Policy()
			isBot := strings.HasPrefix(sess.ID, "bot-")
			if !isBot && !pluginOn {
				return nil
			}
			preset := controlspec.PresetChatAgent
			if isBot {
				preset = controlspec.PresetBot
			}
			t.mcpSrv.RevokeSession(sess.ID)
			rawTok, tokID, merr := t.mcpSrv.MintToken(mcpserver.CallerIdentity{
				Preset:      preset,
				SessionID:   sess.ID,
				ProjectID:   "proj-a",
				WorkspaceID: "ws-a",
			})
			if merr != nil {
				return nil
			}
			t.mu.Lock()
			t.allMinted[rawTok] = struct{}{}
			t.chatLastTokenRaw[sess.ID] = rawTok
			t.tokenIDs["live:"+sess.ID] = tokID
			t.mu.Unlock()
			return []adapters.MCPServerSpec{{
				Name:    mcpserver.DefaultServerName,
				URL:     t.origin + "/ade/mcp",
				Headers: map[string]string{"Authorization": "Bearer " + rawTok},
			}}
		},
		OnSessionClosed: func(sessionID string) {
			t.mcpSrv.RevokeSession(sessionID)
		},
	})
	if err != nil {
		_ = t.Close()
		return nil, err
	}
	t.chatSvc = chatSvc
	for _, sid := range []string{"live-chat-1", "live-chat-2"} {
		if _, err := chatSvc.CreateSession(ctx, chat.CreateSessionRequest{
			ID:           sid,
			WorkspaceID:  "ws-a",
			WorkspaceDir: wsDir,
			ProviderKind: "codex",
			Title:        sid,
		}); err != nil {
			_ = t.Close()
			return nil, err
		}
	}
	return t, nil
}

func (t *ctrlMCPTarget) recordToken(slot, rawTok, tokID string, prevWasRevoked bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if prevWasRevoked {
		if prev := t.tokens[slot]; prev != "" && prev != rawTok {
			t.revokedTokens = append(t.revokedTokens, prev)
		}
	}
	t.tokens[slot] = rawTok
	t.tokenIDs[slot] = tokID
	t.allMinted[rawTok] = struct{}{}
}

func (t *ctrlMCPTarget) leaksAnyToken(body string) bool {
	if body == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for tok := range t.allMinted {
		if len(tok) >= 16 && strings.Contains(body, tok) {
			return true
		}
	}
	return false
}

func (t *ctrlMCPTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a ctrlMCPAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "verify_parity":
		return t.actVerifyParity(), nil
	case "render_discovery":
		return t.actRenderDiscovery(a), nil
	case "receipt_op":
		return t.actReceiptOp(ctx, a), nil
	case "policy_set":
		t.mu.Lock()
		prevChat := t.tokens["chat"]
		prevExt := t.tokens["ext"]
		t.mu.Unlock()
		t.mcpSrv.SetPolicy(a.PluginEnabled, a.ExternalEnabled)
		pOn, eOn := t.mcpSrv.Policy()
		t.mu.Lock()
		if !a.PluginEnabled {
			if prevChat != "" {
				t.revokedTokens = append(t.revokedTokens, prevChat)
			}
			if prevExt != "" {
				t.revokedTokens = append(t.revokedTokens, prevExt)
			}
		} else if !a.ExternalEnabled && prevExt != "" {
			t.revokedTokens = append(t.revokedTokens, prevExt)
		}
		t.mu.Unlock()
		cfg := config.DefaultSettings()
		cfg.AgentSelfControlPluginEnabled = a.PluginEnabled
		cfg.AgentSelfControlExternalClients = a.ExternalEnabled
		return map[string]any{
			"ok":                      true,
			"pluginEnabled":           pOn,
			"externalEnabled":         eOn,
			"effectiveConfigExternal": cfg.EffectiveAgentSelfControlExternalClients(),
			"activeTokens":            t.mcpSrv.ActiveTokenCount(),
		}, nil
	case "mint_caller":
		return t.actMintCaller(a), nil
	case "revoke_session":
		t.mu.Lock()
		prevChat := t.tokens["chat"]
		prevExt := t.tokens["ext"]
		t.mu.Unlock()
		n := 0
		if a.Sub == "all_non_bot" {
			n = t.mcpSrv.RevokeAllNonBot()
			t.mu.Lock()
			if prevChat != "" {
				t.revokedTokens = append(t.revokedTokens, prevChat)
			}
			if prevExt != "" {
				t.revokedTokens = append(t.revokedTokens, prevExt)
			}
			t.mu.Unlock()
		} else {
			n = t.mcpSrv.RevokeSession("sess-chat-1")
			t.mu.Lock()
			if prevChat != "" {
				t.revokedTokens = append(t.revokedTokens, prevChat)
			}
			t.mu.Unlock()
		}
		return map[string]any{"ok": true, "revoked": n, "activeTokens": t.mcpSrv.ActiveTokenCount()}, nil
	case "set_gates":
		t.allowCrossAuth.Store(a.AllowCrossAuth)
		t.confirmApproved.Store(a.ApproveConfirm)
		return map[string]any{"ok": true}, nil
	case "mcp_http_security":
		return t.actMCPHTTPSecurity(a), nil
	case "mcp_tools_list":
		return t.actMCPToolsList(a), nil
	case "mcp_tools_call":
		return t.actMCPToolsCall(a), nil
	case "ui_action":
		return t.actUIAction(ctx, a), nil
	case "chat_send":
		return t.actChatSend(ctx, a), nil
	case "chat_close":
		return t.actChatClose(ctx, a), nil
	case "chat_probe_token":
		return t.actChatProbeToken(a), nil
	default:
		return nil, fmt.Errorf("unknown controlspec_mcp_core op %q", a.Op)
	}
}

func (t *ctrlMCPTarget) actVerifyParity() map[string]any {
	err := controlspec.VerifyParity()
	cat := controlspec.Catalog()
	mcpCount, cliOnlyCount, browserCount := 0, 0, 0
	for _, op := range cat {
		if strings.HasPrefix(op.Name, "browser.") || op.Group == "browser" {
			browserCount++
		}
		if op.CLIOnly {
			cliOnlyCount++
		} else if op.MCPName != "" {
			mcpCount++
		}
	}
	mutated := false
	if len(cat) > 0 {
		orig := cat[0].Name
		cat[0].CLIPath[0] = "MUTATED"
		fresh, ok := controlspec.LookupByName(orig)
		if !ok || fresh.CLIPath[0] == "MUTATED" {
			mutated = true
		}
	}
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	return map[string]any{
		"ok":           err == nil,
		"error":        errStr,
		"total":        len(cat),
		"mcpCount":     mcpCount,
		"cliOnlyCount": cliOnlyCount,
		"browserCount": browserCount,
		"mutated":      mutated,
	}
}

func (t *ctrlMCPTarget) actRenderDiscovery(a ctrlMCPAction) map[string]any {
	preset := controlspec.Preset(a.Preset)
	caps := controlspec.Capabilities{
		Version:                  "1.0.0",
		Preset:                   preset,
		BotsEnabled:              a.BotsEnabled,
		SelfControlPluginEnabled: a.PluginEnabled,
		ExternalClientsEnabled:   a.ExternalEnabled,
		DesktopAttached:          a.DesktopAttached,
		WSLBridgeEnabled:         a.WSLEnabled,
		BrowserEnabled:           true,
	}
	rawDoc, err := controlspec.RenderAgentContext(caps)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	var doc controlspec.AgentContextDocument
	_ = json.Unmarshal(rawDoc, &doc)

	hasView, hasOrch, hasBrowser := false, false, false
	nonCLIOnly := 0
	for _, op := range doc.Operations {
		if strings.HasPrefix(op.Name, "view.") || op.Group == "view" {
			hasView = true
		}
		if strings.HasPrefix(op.Name, "bot.orchestration.") {
			hasOrch = true
		}
		if strings.HasPrefix(op.Name, "browser.") || op.Group == "browser" {
			hasBrowser = true
		}
		if !op.CLIOnly {
			nonCLIOnly++
		}
	}
	if t.bug == "plant_d5_view_leak" && preset == controlspec.PresetChatAgent {
		hasView = true
	}

	mainMD, mdErr := controlspec.RenderSkillGuide(controlspec.DefaultSkillTopic, caps)
	_, viewsErr := controlspec.RenderSkillGuide("views", caps)
	_, orchErr := controlspec.RenderSkillGuide("orchestration", caps)
	_, browserErr := controlspec.RenderSkillGuide("browser", caps)

	cfg := config.DefaultSettings()
	cfg.AgentSelfControlPluginEnabled = a.PluginEnabled
	cfg.AgentSelfControlExternalClients = a.ExternalEnabled

	return map[string]any{
		"ok":                      mdErr == nil,
		"preset":                  string(doc.Preset),
		"selfControlAvailable":    doc.SelfControlAvailable,
		"browserEnabled":          doc.Capabilities.BrowserEnabled,
		"effectiveConfigExternal": cfg.EffectiveAgentSelfControlExternalClients(),
		"hasView":                 hasView,
		"hasOrch":                 hasOrch,
		"hasBrowser":              hasBrowser,
		"nonCLIOnlyCount":         nonCLIOnly,
		"mainMDHasView":           strings.Contains(mainMD, "neowarp_view_") || strings.Contains(mainMD, "`view."),
		"mainMDHasOrch":           strings.Contains(mainMD, "neowarp_bot_orchestration_"),
		"mainMDHasBrowser":        strings.Contains(mainMD, "browser."),
		"viewsTopicAllowed":       viewsErr == nil,
		"orchTopicAllowed":        orchErr == nil,
		"browserTopicAllowed":     browserErr == nil,
	}
}

func (t *ctrlMCPTarget) actReceiptOp(ctx context.Context, a ctrlMCPAction) map[string]any {
	if a.Sub == "advance_clock" {
		t.rcClock.Advance(35 * time.Second)
		return map[string]any{"ok": true}
	}
	callerKey := "session:" + a.Caller
	opName := "terminal.create"
	mutID := ctrlNonEmpty(a.MutID, "mut-1")
	variant := ctrlNonEmpty(a.Variant, "v1")
	key := controlspec.ReceiptKey{CallerKey: callerKey, OpName: opName, ClientMutationID: mutID}
	keyStr := callerKey + "|" + opName + "|" + mutID
	fp, _ := controlspec.ComputeFingerprint(opName, map[string]any{"cwd": "/work/" + variant})

	switch a.Sub {
	case "acquire_hold":
		existing, acquired, err := t.rcStore.Acquire(ctx, key, fp)
		if err != nil {
			return map[string]any{"ok": false, "errKind": ctrlClassifyReceiptErr(err)}
		}
		if acquired {
			t.rcMu.Lock()
			t.rcInFlight[keyStr]++
			if t.rcInFlight[keyStr] > 1 {
				t.rcDoubleExec = true
			}
			t.rcMu.Unlock()
			return map[string]any{"ok": true, "acquired": true, "replayed": false}
		}
		return map[string]any{"ok": true, "acquired": false, "replayed": existing != nil}

	case "acquire_and_complete":
		existing, acquired, err := t.rcStore.Acquire(ctx, key, fp)
		if err != nil {
			return map[string]any{"ok": false, "errKind": ctrlClassifyReceiptErr(err)}
		}
		if !acquired && existing != nil {
			return map[string]any{"ok": true, "acquired": false, "replayed": true}
		}
		t.rcMu.Lock()
		t.rcInFlight[keyStr]++
		if t.rcInFlight[keyStr] > 1 {
			t.rcDoubleExec = true
		}
		t.rcSeq++
		resPayload := fmt.Sprintf(`{"seq":%d,"v":%q}`, t.rcSeq, variant)
		t.rcMu.Unlock()
		time.Sleep(2 * time.Millisecond)
		cerr := t.rcStore.Complete(ctx, key, fp, json.RawMessage(resPayload), false)
		t.rcMu.Lock()
		if t.rcInFlight[keyStr] > 0 {
			t.rcInFlight[keyStr]--
		}
		t.rcMu.Unlock()
		return map[string]any{"ok": cerr == nil, "acquired": true, "replayed": false}

	case "complete":
		t.rcMu.Lock()
		t.rcSeq++
		resPayload := fmt.Sprintf(`{"seq":%d,"v":%q}`, t.rcSeq, variant)
		t.rcMu.Unlock()
		beforeRec, hadBefore, _ := t.rcStore.Lookup(ctx, key)
		cerr := t.rcStore.Complete(ctx, key, fp, json.RawMessage(resPayload), false)
		t.rcMu.Lock()
		if t.rcInFlight[keyStr] > 0 {
			t.rcInFlight[keyStr]--
		}
		if cerr == nil && hadBefore && beforeRec.State == controlspec.ReceiptCompleted &&
			string(beforeRec.Result) != resPayload {
			t.rcOverwritten = true
		}
		t.rcMu.Unlock()
		return map[string]any{"ok": cerr == nil, "errKind": ctrlClassifyReceiptErr(cerr)}

	case "abort":
		aerr := t.rcStore.Abort(ctx, key)
		t.rcMu.Lock()
		if t.rcInFlight[keyStr] > 0 {
			t.rcInFlight[keyStr]--
		}
		t.rcMu.Unlock()
		return map[string]any{"ok": aerr == nil}

	default:
		return map[string]any{"ok": false}
	}
}

func ctrlClassifyReceiptErr(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, controlspec.ErrReceiptConflict):
		return "conflict"
	case errors.Is(err, controlspec.ErrReceiptInProgress):
		return "in_progress"
	case errors.Is(err, controlspec.ErrReceiptNotFound):
		return "not_found"
	case errors.Is(err, controlspec.ErrReceiptAlreadyCompleted):
		return "already_completed"
	case errors.Is(err, controlspec.ErrReceiptCapacityExhausted):
		return "capacity_exhausted"
	default:
		return err.Error()
	}
}

func (t *ctrlMCPTarget) actMintCaller(a ctrlMCPAction) map[string]any {
	switch a.Caller {
	case "bot":
		tok, tid, err := t.mcpSrv.MintToken(mcpserver.CallerIdentity{
			Preset:      controlspec.PresetBot,
			Initiator:   "bot",
			BotID:       "bot-1",
			WorkerID:    "worker-1",
			SessionID:   "sess-bot-1",
			ProjectID:   "proj-a",
			WorkspaceID: "ws-a",
		})
		if err != nil {
			return map[string]any{"ok": false}
		}
		t.recordToken("bot", tok, tid, false)
		return map[string]any{"ok": true}
	case "chat":
		t.mcpSrv.RevokeSession("sess-chat-1")
		tok, tid, err := t.mcpSrv.MintToken(mcpserver.CallerIdentity{
			Preset:      controlspec.PresetChatAgent,
			Initiator:   "chat",
			SessionID:   "sess-chat-1",
			ProjectID:   "proj-a",
			WorkspaceID: "ws-a",
		})
		if err != nil {
			return map[string]any{"ok": false}
		}
		t.recordToken("chat", tok, tid, true)
		return map[string]any{"ok": true}
	case "ext":
		tok, err := t.mcpSrv.ResetExternalToken()
		if err != nil {
			return map[string]any{"ok": false}
		}
		t.recordToken("ext", tok, "ext", true)
		return map[string]any{"ok": true}
	default:
		return map[string]any{"ok": false}
	}
}

func (t *ctrlMCPTarget) tokenForSlot(slot string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if slot == "revoked" {
		if len(t.revokedTokens) > 0 {
			return t.revokedTokens[len(t.revokedTokens)-1]
		}
		return "dead-revoked-token-00000000000000000000000000000000"
	}
	return t.tokens[slot]
}

func (t *ctrlMCPTarget) doMCPHTTP(
	direct bool, method, hostOverride string, originSet bool, originVal, authHeader string, body []byte,
) (int, string, error) {
	if direct {
		req := httptest.NewRequest(method, "http://127.0.0.1:43123/ade/mcp", bytes.NewReader(body))
		req.Host = ctrlNonEmpty(hostOverride, "127.0.0.1:43123")
		if originSet {
			req.Header["Origin"] = []string{originVal}
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		rec := httptest.NewRecorder()
		t.mcpSrv.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), nil
	}
	req, err := http.NewRequest(method, t.origin+"/ade/mcp", bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	if hostOverride != "" {
		req.Host = hostOverride
	}
	if originSet {
		req.Header["Origin"] = []string{originVal}
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := t.httpCli.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw), nil
}

func (t *ctrlMCPTarget) actMCPHTTPSecurity(a ctrlMCPAction) map[string]any {
	method := http.MethodPost
	hostOverride := ""
	originSet := false
	originVal := ""
	auth := "Bearer " + t.tokenForSlot("bot")
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)

	switch a.ProbeKind {
	case "origin_evil":
		originSet = true
		originVal = "https://evil.example"
	case "origin_empty":
		originSet = true
		originVal = ""
	case "bad_host":
		hostOverride = "evil.example:9999"
	case "bad_host_suffix":
		hostOverride = "127.0.0.1.evil.com:9999"
	case "get_method":
		method = http.MethodGet
		body = nil
	case "missing_auth":
		auth = ""
	case "malformed_auth":
		auth = "Basic dXNlcjpwYXNz"
	case "empty_bearer":
		auth = "Bearer   "
	case "wrong_token":
		auth = "Bearer definitely-wrong-token-aaaaaaaaaaaaaaaaaaaaaaaaaaa"
	case "revoked_token":
		auth = "Bearer " + t.tokenForSlot("revoked")
	case "fuzz_bad_json":
		body = []byte(`{"jsonrpc": "2.0", "method": [BROKEN`)
	case "fuzz_batch":
		body = []byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`)
	case "fuzz_bad_ver":
		body = []byte(`{"jsonrpc":"1.0","id":1,"method":"ping"}`)
	case "fuzz_bad_params":
		body = []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":"not-object"}`)
	case "fuzz_cli_only":
		body = []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"neowarp_daemon_status"}}`)
	case "fuzz_unknown_method":
		body = []byte(`{"jsonrpc":"2.0","id":1,"method":"evil/exec"}`)
	}

	code, respBody, err := t.doMCPHTTP(a.DirectHTTP, method, hostOverride, originSet, originVal, auth, body)
	if err != nil {
		return map[string]any{"ok": false, "httpStatus": 0, "tokenLeaked": false}
	}
	rpcErrCode := 0
	var env struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(respBody), &env) == nil && env.Error != nil {
		rpcErrCode = env.Error.Code
	}
	return map[string]any{
		"ok":          true,
		"httpStatus":  code,
		"rpcErrCode":  rpcErrCode,
		"tokenLeaked": t.leaksAnyToken(respBody),
	}
}

func (t *ctrlMCPTarget) actMCPToolsList(a ctrlMCPAction) map[string]any {
	tok := t.tokenForSlot(a.Caller)
	if tok == "" {
		return map[string]any{"ok": false, "noToken": true}
	}
	code, respBody, err := t.doMCPHTTP(
		false, http.MethodPost, "", false, "", "Bearer "+tok,
		[]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`),
	)
	if err != nil {
		return map[string]any{"ok": false, "httpStatus": 0, "tokenLeaked": false}
	}
	hasView, hasOrch, hasBrowser := false, false, false
	if code == http.StatusOK {
		var env struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(respBody), &env) == nil {
			for _, tool := range env.Result.Tools {
				if strings.HasPrefix(tool.Name, "neowarp_view_") {
					hasView = true
				}
				if strings.HasPrefix(tool.Name, "neowarp_bot_orchestration_") {
					hasOrch = true
				}
				if strings.HasPrefix(tool.Name, "neowarp_browser_") {
					hasBrowser = true
				}
			}
		}
	}
	if t.bug == "plant_d5_view_leak" && a.Caller == "chat" && code == http.StatusOK {
		hasView = true
	}
	return map[string]any{
		"ok":          true,
		"httpStatus":  code,
		"hasView":     hasView,
		"hasOrch":     hasOrch,
		"hasBrowser":  hasBrowser,
		"tokenLeaked": t.leaksAnyToken(respBody),
	}
}

func (t *ctrlMCPTarget) actMCPToolsCall(a ctrlMCPAction) map[string]any {
	tok := t.tokenForSlot(a.Caller)
	if tok == "" {
		return map[string]any{"ok": false, "noToken": true}
	}
	args := map[string]any{}
	switch a.Tool {
	case "neowarp_terminal_list":
	case "neowarp_terminal_create":
		args["cwd"] = "/work/" + ctrlNonEmpty(a.Variant, "v1")
		if a.Focus {
			args["focus"] = true
		}
	case "neowarp_terminal_send":
		args["pane_id"] = "pane-1"
		args["input"] = "echo " + ctrlNonEmpty(a.Variant, "v1")
	case "neowarp_view_open":
		args["view_id"] = "v-1"
		args["kind"] = "Markdown"
		args["spec"] = map[string]any{"markdown": "hi"}
	case "neowarp_bot_orchestration_run_create":
		args["bot_id"] = "bot-1"
		args["goal"] = "test"
	case "neowarp_bot_orchestration_send":
		args["message"] = "ping"
		switch a.SelfPromptMode {
		case "session":
			args["target_session_id"] = "sess-bot-1"
		case "worker":
			args["worker_id"] = "worker-1"
		case "to_handle_worker":
			args["to_handle"] = "worker-1"
		case "worker_is_session":
			args["worker_id"] = "sess-bot-1"
		default:
			args["target_session_id"] = "sess-other"
		}
	case "neowarp_chat_send":
		args["message"] = "hello"
		if a.SelfPromptMode == "session" {
			if a.Caller == "bot" {
				args["target_session_id"] = "sess-bot-1"
			} else {
				args["target_session_id"] = "sess-chat-1"
			}
		} else {
			args["target_session_id"] = "sess-other"
		}
	case "neowarp_approval_resolve":
		args["approval_id"] = "appr-sim-1"
		args["decision"] = "allow_once"
	}
	if a.TargetProject != "" {
		args["project_id"] = a.TargetProject
	}
	if a.SpoofCrossProject {
		args["cross_project_approved"] = true
	}
	if a.MutID != "" {
		args["client_mutation_id"] = a.MutID
	}
	if a.ReplayOnly {
		args["replay_only"] = true
	}
	if a.WithApprovalID {
		args["approval_id"] = "appr-sim-1"
	}

	reqPayload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params":  map[string]any{"name": a.Tool, "arguments": args},
	})
	code, respBody, err := t.doMCPHTTP(false, http.MethodPost, "", false, "", "Bearer "+tok, reqPayload)
	if err != nil {
		return map[string]any{"ok": false, "httpStatus": 0, "tokenLeaked": false}
	}

	rpcErrCode := 0
	isToolErr := false
	toolErrCode := ""
	toolStatus := ""
	var env struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(respBody), &env) == nil {
		if env.Error != nil {
			rpcErrCode = env.Error.Code
		}
		if env.Result != nil {
			isToolErr = env.Result.IsError
			if len(env.Result.Content) > 0 {
				var inner map[string]any
				if json.Unmarshal([]byte(env.Result.Content[0].Text), &inner) == nil {
					toolErrCode, _ = inner["error_code"].(string)
					toolStatus, _ = inner["status"].(string)
				}
			}
		}
	}
	return map[string]any{
		"ok":          true,
		"httpStatus":  code,
		"rpcErrCode":  rpcErrCode,
		"isToolErr":   isToolErr,
		"toolErrCode": toolErrCode,
		"toolStatus":  toolStatus,
		"tokenLeaked": t.leaksAnyToken(respBody),
	}
}

func (t *ctrlMCPTarget) actUIAction(ctx context.Context, a ctrlMCPAction) map[string]any {
	ctrl := control.NewUIActionController(control.UIActionConfig{
		AutoApproveUIActions: func() bool { return a.AutoApproveUI },
		Executor: control.UIActionExecutorFunc(func(_ context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
			return control.UIActionReceipt{TabID: "tab-1", Focused: req.Focus}, nil
		}),
		Now: t.clock.Now,
	})
	req := control.UIActionRequest{
		Kind:         control.UIActionKind(ctrlNonEmpty(a.UIKind, string(control.UIActionFileOpen))),
		Initiator:    policy.InitiatorKind(ctrlNonEmpty(a.Initiator, string(policy.InitiatorEvent))),
		WorktreeRoot: t.wsDir,
		Path:         ctrlNonEmpty(a.UIPath, "README.md"),
		Focus:        a.Focus,
	}
	if a.RiskL3 {
		req.RiskLevel = policy.LevelL3
	}
	out, err := ctrl.Dispatch(ctx, req)
	errKind := ""
	switch {
	case err == nil:
	case errors.Is(err, control.ErrUnattendedL3Blocked):
		errKind = "unattended_l3_blocked"
	case errors.Is(err, control.ErrUIActionDenied):
		errKind = "ui_action_denied"
	default:
		errKind = err.Error()
	}
	return map[string]any{"ok": err == nil, "status": string(out.Status), "errKind": errKind}
}

func (t *ctrlMCPTarget) actChatSend(ctx context.Context, a ctrlMCPAction) map[string]any {
	sid := ctrlNonEmpty(a.SessionSlot, "live-chat-1")
	t.chatOpenDelayMS.Store(int32(a.OpenDelayMS))
	t.chatOpenFail.Store(a.OpenFail)
	n := t.chatSendSeq.Add(1)
	_, err := t.chatSvc.Send(ctx, chat.SendRequest{
		SessionID: sid,
		MessageID: fmt.Sprintf("m-%d", n),
		Text:      fmt.Sprintf("msg-%d", n),
	})
	return map[string]any{"ok": err == nil}
}

func (t *ctrlMCPTarget) actChatClose(ctx context.Context, a ctrlMCPAction) map[string]any {
	sid := ctrlNonEmpty(a.SessionSlot, "live-chat-1")
	err := t.chatSvc.CloseSession(ctx, sid)
	if err == nil {
		t.mu.Lock()
		t.chatClosedSlots[sid] = true
		t.mu.Unlock()
	}
	return map[string]any{"ok": err == nil}
}

func (t *ctrlMCPTarget) actChatProbeToken(a ctrlMCPAction) map[string]any {
	sid := ctrlNonEmpty(a.SessionSlot, "live-chat-1")
	time.Sleep(15 * time.Millisecond)
	t.mu.Lock()
	tok := t.chatLastTokenRaw[sid]
	closed := t.chatClosedSlots[sid]
	t.mu.Unlock()
	if tok == "" {
		return map[string]any{"ok": true, "hasToken": false, "closed": closed, "httpStatus": 0}
	}
	code, _, err := t.doMCPHTTP(
		false, http.MethodPost, "", false, "", "Bearer "+tok,
		[]byte(`{"jsonrpc":"2.0","id":9,"method":"ping"}`),
	)
	if err != nil {
		return map[string]any{"ok": false, "hasToken": true, "closed": closed, "httpStatus": 0}
	}
	return map[string]any{"ok": true, "hasToken": true, "closed": closed, "httpStatus": code}
}

func (t *ctrlMCPTarget) Observe(_ context.Context) (any, error) {
	pOn, eOn := t.mcpSrv.Policy()
	t.rcMu.Lock()
	rcDouble := t.rcDoubleExec
	rcOverwritten := t.rcOverwritten
	t.rcMu.Unlock()

	t.mu.Lock()
	hasChat := t.tokens["chat"] != ""
	hasExt := t.tokens["ext"] != ""
	closedSids := make([]string, 0, len(t.chatClosedSlots))
	for k := range t.chatClosedSlots {
		closedSids = append(closedSids, k)
	}
	sort.Strings(closedSids)
	t.mu.Unlock()

	return map[string]any{
		"pluginEnabled":    pOn,
		"externalEnabled":  eOn,
		"activeTokens":     t.mcpSrv.ActiveTokenCount(),
		"hasChatToken":     hasChat,
		"hasExtToken":      hasExt,
		"allowCrossAuth":   t.allowCrossAuth.Load(),
		"confirmApproved":  t.confirmApproved.Load(),
		"strippedViolated": t.strippedViolated.Load(),
		"rcDoubleExec":     rcDouble,
		"rcOverwritten":    rcOverwritten,
		"closedChatSids":   closedSids,
	}, nil
}

func (t *ctrlMCPTarget) Close() error {
	if t.chatSvc != nil {
		t.chatSvc.Close()
		t.chatSvc = nil
	}
	if t.relay != nil {
		_ = t.relay.Close()
		t.relay = nil
	}
	if t.db != nil {
		_ = t.db.Close()
		t.db = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}

func ctrlNonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
