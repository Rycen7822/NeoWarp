package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	settingsui "github.com/Rycen7822/NeoWarp/internal/desktop/settings"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("desktop_bridge", openDesktopBridgeTarget)
}

type deskBridgeWirePrompt struct {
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
	AllowSession   bool      `json:"allow_session"`
	AllowProject   bool      `json:"allow_project"`
	CreatedAt      time.Time `json:"created_at"`
}

type deskBridgeWireRule struct {
	ID            string    `json:"id"`
	ProjectKey    string    `json:"project_key"`
	ToolName      string    `json:"tool_name"`
	ActionPattern string    `json:"action_pattern"`
	Scope         string    `json:"scope"`
	CreatedAt     time.Time `json:"created_at"`
}

type deskBridgeDaemon struct {
	srv *ipc.Server

	mu                     sync.Mutex
	approvalListCalls      int
	failRulesListNext      bool
	selfControlPlugin      bool
	selfControlExternal    bool
	selfControlTokenGen    int
	selfControlToken       string
	selfControlSetCalls    int
	selfControlStatusCalls int
	selfControlSetDelayMs  int
	prompts                []deskBridgeWirePrompt
	rules                  []deskBridgeWireRule
	nextSeq                int
}

func newDeskBridgeDaemon() *deskBridgeDaemon {
	fd := &deskBridgeDaemon{
		srv:              ipc.NewServer(ipc.ServerConfig{ServerName: "tear-desk-bridge"}),
		selfControlToken: "tok-0",
	}
	fd.srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		if _, err := fd.srv.RegisterDesktop(ctx, p.HostID, p.Capabilities); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "host_id": p.HostID}, nil
	})
	fd.srv.Register(rpcv1.MethodDesktopUnregister, func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "unregistered": fd.srv.UnregisterDesktop(ctx)}, nil
	})
	fd.srv.Register(rpcv1.MethodEventSubscribe, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic  string   `json:"topic"`
			Topics []string `json:"topics"`
		}
		_ = json.Unmarshal(raw, &p)
		topics := append([]string{p.Topic}, p.Topics...)
		subscribed := make([]string, 0, len(topics))
		for _, topic := range topics {
			topic = strings.TrimSpace(topic)
			if topic == "" {
				continue
			}
			if err := fd.srv.SubscribeConn(ctx, topic); err != nil {
				return nil, err
			}
			subscribed = append(subscribed, topic)
		}
		return map[string]any{"ok": true, "topics": subscribed}, nil
	})
	fd.srv.Register(rpcv1.MethodEventNotify, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	fd.srv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		fd.mu.Lock()
		fd.approvalListCalls++
		fd.mu.Unlock()
		return map[string]any{"approvals": []policy.PendingApproval{}}, nil
	})
	fd.srv.Register(rpcv1.MethodApprovalResolve, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"status": "resolved"}, nil
	})
	fd.srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		fd.mu.Lock()
		cp := append([]deskBridgeWirePrompt(nil), fd.prompts...)
		fd.mu.Unlock()
		return map[string]any{"prompts": cp}, nil
	})
	fd.srv.Register(rpcv1.MethodChatPromptResolve, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			PromptID string `json:"prompt_id"`
			Decision string `json:"decision"`
		}
		_ = json.Unmarshal(raw, &p)
		fd.mu.Lock()
		kept := fd.prompts[:0]
		for _, pr := range fd.prompts {
			if pr.PromptID != p.PromptID {
				kept = append(kept, pr)
			}
		}
		fd.prompts = kept
		fd.mu.Unlock()
		return map[string]any{"prompt_id": p.PromptID, "decision": p.Decision}, nil
	})
	fd.srv.Register(rpcv1.MethodChatPermissionRulesList, func(_ context.Context, _ json.RawMessage) (any, error) {
		fd.mu.Lock()
		fail := fd.failRulesListNext
		fd.failRulesListNext = false
		cp := append([]deskBridgeWireRule(nil), fd.rules...)
		fd.mu.Unlock()
		if fail {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "injected rules.list failure"}
		}
		return map[string]any{"rules": cp}, nil
	})
	fd.srv.Register(rpcv1.MethodDaemonSelfControlStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		fd.mu.Lock()
		fd.selfControlStatusCalls++
		defer fd.mu.Unlock()
		return map[string]any{
			"plugin_enabled":           fd.selfControlPlugin,
			"external_clients_enabled": fd.selfControlExternal,
			"mcp_url":                  "http://127.0.0.1:41900/ade/mcp",
			"external_token":           fd.selfControlToken,
			"active_tokens":            1,
		}, nil
	})
	fd.srv.Register(rpcv1.MethodDaemonSelfControlSet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			PluginEnabled          bool `json:"plugin_enabled"`
			ExternalClientsEnabled bool `json:"external_clients_enabled"`
			ResetExternalToken     bool `json:"reset_external_token"`
		}
		_ = json.Unmarshal(raw, &p)
		fd.mu.Lock()
		delayMs := fd.selfControlSetDelayMs
		if p.ResetExternalToken && delayMs > 0 {
			delayMs *= 2
		}
		fd.mu.Unlock()
		if delayMs > 0 {
			time.Sleep(time.Duration(delayMs) * time.Millisecond)
		}
		fd.mu.Lock()
		defer fd.mu.Unlock()
		fd.selfControlSetCalls++
		fd.selfControlPlugin = p.PluginEnabled
		fd.selfControlExternal = p.PluginEnabled && p.ExternalClientsEnabled
		if p.ResetExternalToken {
			fd.selfControlTokenGen++
			fd.selfControlToken = fmt.Sprintf("tok-%d", fd.selfControlTokenGen)
		}
		return map[string]any{
			"plugin_enabled":           fd.selfControlPlugin,
			"external_clients_enabled": fd.selfControlExternal,
			"mcp_url":                  "http://127.0.0.1:41900/ade/mcp",
			"external_token":           fd.selfControlToken,
			"active_tokens":            1,
		}, nil
	})
	return fd
}

func (fd *deskBridgeDaemon) Dial(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
	c1, c2 := net.Pipe()
	go func() { _ = fd.srv.ServeConn(context.Background(), c2) }()
	return ipc.NewClient(c1, cfg), nil
}

func (fd *deskBridgeDaemon) Close() {
	fd.srv.CloseConnections()
}

type desktopBridgeAction struct {
	Op      string  `json:"op"`
	Focus   bool    `json:"focus,omitempty"`
	TabKind string  `json:"tabKind,omitempty"`
	TabID   string  `json:"tabId,omitempty"`
	PaneID  string  `json:"paneId,omitempty"`
	ThemeID string  `json:"themeId,omitempty"`
	Locale  string  `json:"locale,omitempty"`
	Key     string  `json:"key,omitempty"`
	Label   string  `json:"label,omitempty"`
	Title   string  `json:"title,omitempty"`
	ViewOp  string  `json:"viewOp,omitempty"`
	TermOp  string  `json:"termOp,omitempty"`
	Value   float64 `json:"value,omitempty"`
}

type desktopBridgeReply struct {
	OK               bool   `json:"ok"`
	Error            string `json:"error,omitempty"`
	RPCErrorCode     int    `json:"rpcErrorCode,omitempty"`
	Focused          bool   `json:"focused"`
	ActiveBefore     string `json:"activeBefore,omitempty"`
	ActiveAfter      string `json:"activeAfter,omitempty"`
	ModeBefore       string `json:"modeBefore,omitempty"`
	ModeAfter        string `json:"modeAfter,omitempty"`
	TabID            string `json:"tabId,omitempty"`
	PaneID           string `json:"paneId,omitempty"`
	Changed          bool   `json:"changed"`
	Deduped          bool   `json:"deduped"`
	GhostDetected    bool   `json:"ghostDetected"`
	ApprovalListDiff int    `json:"approvalListDiff"`
	RulesBefore      int    `json:"rulesBefore"`
	RulesAfter       int    `json:"rulesAfter"`
	ToastCollided    bool   `json:"toastCollided"`
	D7Converged      bool   `json:"d7Converged"`
	D7Detail         string `json:"d7Detail,omitempty"`
}

type desktopBridgeSnap struct {
	BasicModeClean        bool     `json:"basicModeClean"`
	DaemonConnected       bool     `json:"daemonConnected"`
	BridgeRegistered      bool     `json:"bridgeRegistered"`
	ApprovalSubscribed    bool     `json:"approvalSubscribed"`
	ApprovalsActive       bool     `json:"approvalsActive"`
	ApprovalsClientWired  bool     `json:"approvalsClientWired"`
	ApprovalsPendingCount int      `json:"approvalsPendingCount"`
	ApprovalsRulesCount   int      `json:"approvalsRulesCount"`
	DaemonPromptsCount    int      `json:"daemonPromptsCount"`
	DaemonRulesCount      int      `json:"daemonRulesCount"`
	Mode                  string   `json:"mode"`
	Inspector             string   `json:"inspector"`
	SettingsOpen          bool     `json:"settingsOpen"`
	SettingsActive        bool     `json:"settingsActive"`
	ActiveTabKind         string   `json:"activeTabKind"`
	ActiveTabID           string   `json:"activeTabId"`
	TotalTabs             int      `json:"totalTabs"`
	TermTabIDs            []string `json:"termTabIds"`
	ChatTabIDs            []string `json:"chatTabIds"`
	BlankTabIDs           []string `json:"blankTabIds"`
	PaneIDs               []string `json:"paneIds"`
	ToastCount            int      `json:"toastCount"`
	ToastTimerActive      bool     `json:"toastTimerActive"`
	StatusPillLen         int      `json:"statusPillLen"`
	DeclActive            bool     `json:"declActive"`
	DeclRevision          uint64   `json:"declRevision"`
	UntrackedCount        int      `json:"untrackedCount"`
	OwnedWritesCount      int      `json:"ownedWritesCount"`
	StoreWritesCount      int      `json:"storeWritesCount"`
	StaticEffectsCount    int      `json:"staticEffectsCount"`
}

type desktopBridgeTarget struct {
	dir      string
	wsDir    string
	ownDir   bool
	bugMode  string
	shell    *desktop.Shell
	tester   *ui.Tester
	daemon   *deskBridgeDaemon
	seq      atomic.Int64
	ghostSeq atomic.Uint64
	closed   atomic.Bool
}

func openDesktopBridgeTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	wsDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	_ = os.WriteFile(filepath.Join(wsDir, "alpha.txt"), []byte("line 1\nline 2\nline 3\n"), 0o600)
	_ = os.WriteFile(filepath.Join(wsDir, "beta.txt"), []byte("hello beta\n"), 0o600)

	daemon := newDeskBridgeDaemon()
	st := config.DefaultSettings()
	st.BotsEnabled = false
	st.AgentSelfControlPluginEnabled = false

	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:   "tear-desktop-bridge",
		DataDir:      dir,
		TerminalDir:  wsDir,
		Settings:     &st,
		InitialMode:  desktop.ModeTerminal,
		DaemonDialer: daemon.Dial,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		daemon.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	uiThreadMu.Lock()
	tt := ui.NewTester(sh.View, 1360, 1400)
	tt.Frame()
	uiThreadMu.Unlock()

	return &desktopBridgeTarget{
		dir:     dir,
		wsDir:   wsDir,
		ownDir:  ownDir,
		bugMode: req.Bug,
		shell:   sh,
		tester:  tt,
		daemon:  daemon,
	}, nil
}

func deskBridgeActiveTabSummary(sh *desktop.Shell) (activeKind, activeID string, total int) {
	termTabs := sh.Workspace().Tabs()
	chatIDs := sh.ChatTabIDs()
	blankIDs := sh.BlankTabIDs()
	total = len(termTabs) + len(chatIDs) + len(blankIDs)
	if sh.SettingsOpen() {
		total++
	}
	switch {
	case sh.SettingsActive():
		return "settings", settingsui.TabID, total
	case sh.ActiveBlankTabID() != "":
		return "blank", sh.ActiveBlankTabID(), total
	case sh.ActiveChatTabID() != "":
		return "chat", sh.ActiveChatTabID(), total
	case sh.Workspace().ActiveTabID() != "":
		return "terminal", sh.Workspace().ActiveTabID(), total
	default:
		return "none", "", total
	}
}

func deskBridgeReactiveCounts(tt *ui.Tester) (untracked, owned, store, staticEff int) {
	return len(tt.Untracked()), len(tt.OwnedWrites()), len(tt.StoreWrites()), len(tt.StaticEffects())
}

func deskBridgeRPCCode(err error) int {
	var re *rpcv1.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return 0
}

func deskBridgeFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func deskBridgeErrStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (t *desktopBridgeTarget) callDesktopPumped(ctx context.Context, method string, params any, out any) error {
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- t.daemon.srv.CallDesktop(callCtx, method, params, out)
	}()
	for {
		uiThreadMu.Lock()
		if !t.closed.Load() && t.tester != nil {
			t.tester.Frame()
		}
		uiThreadMu.Unlock()
		select {
		case err := <-errCh:
			uiThreadMu.Lock()
			if !t.closed.Load() && t.tester != nil {
				t.tester.Frame()
			}
			uiThreadMu.Unlock()
			return err
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func (t *desktopBridgeTarget) waitCondition(timeout time.Duration, pred func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		uiThreadMu.Lock()
		if !t.closed.Load() && t.tester != nil {
			t.tester.Frame()
		}
		ok := pred()
		uiThreadMu.Unlock()
		if ok {
			return true
		}
		time.Sleep(4 * time.Millisecond)
	}
	uiThreadMu.Lock()
	if !t.closed.Load() && t.tester != nil {
		t.tester.Frame()
	}
	ok := pred()
	uiThreadMu.Unlock()
	return ok
}

func (t *desktopBridgeTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a desktopBridgeAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	switch a.Op {
	case "open_blank_local":
		uiThreadMu.Lock()
		id := t.shell.OpenBlankTab()
		t.tester.Frame()
		uiThreadMu.Unlock()
		return desktopBridgeReply{OK: id != "", TabID: id}, nil

	case "daemon_connect":
		ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "tear-bridge"}
		if _, err := t.shell.ADE().ConnectDaemon(ctx, &ep); err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error()}, nil
		}
		ok := t.waitCondition(2*time.Second, func() bool {
			return t.shell.DesktopBridge().Registered() &&
				t.daemon.srv.HasDesktop() &&
				t.daemon.srv.TopicSubscribers("approval") > 0
		})
		if !ok {
			return desktopBridgeReply{OK: false, Error: "desktop.register or approval subscribe timed out"}, nil
		}
		return desktopBridgeReply{OK: true}, nil

	case "daemon_disconnect":
		t.daemon.srv.CloseConnections()
		ok := t.waitCondition(2*time.Second, func() bool {
			return !t.shell.DesktopBridge().Registered() && !t.shell.ADE().DaemonConnected()
		})
		return desktopBridgeReply{OK: ok, Error: map[bool]string{false: "disconnect did not clear registration"}[ok]}, nil

	case "seed_and_emit_approval":
		t.daemon.mu.Lock()
		beforeList := t.daemon.approvalListCalls
		seq := t.seq.Add(1)
		t.daemon.prompts = append(t.daemon.prompts, deskBridgeWirePrompt{
			PromptID:       fmt.Sprintf("prm-%d", seq),
			SessionID:      "chat-1",
			ToolName:       "bash",
			ProjectKey:     t.wsDir,
			Kind:           "approval",
			Status:         "pending",
			RiskLevel:      "L2",
			Title:          "Run tests",
			Summary:        "Verify workspace",
			CommandPreview: "go test ./...",
			AllowSession:   true,
			AllowProject:   true,
			CreatedAt:      time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		})
		t.daemon.rules = append(t.daemon.rules, deskBridgeWireRule{
			ID:            fmt.Sprintf("rule-%d", seq),
			ProjectKey:    t.wsDir,
			ToolName:      "bash",
			ActionPattern: "go test *",
			Scope:         "project",
			CreatedAt:     time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		})
		t.daemon.mu.Unlock()

		_, _ = t.daemon.srv.PublishEvent("approval", "approval.created", map[string]any{"seq": seq})
		t.waitCondition(40*time.Millisecond, func() bool {
			if !t.shell.ADEDiagnostics().ApprovalsActive {
				return false
			}
			t.daemon.mu.Lock()
			got := t.daemon.approvalListCalls > beforeList
			t.daemon.mu.Unlock()
			return got
		})
		t.daemon.mu.Lock()
		diff := t.daemon.approvalListCalls - beforeList
		t.daemon.mu.Unlock()
		return desktopBridgeReply{OK: true, ApprovalListDiff: diff}, nil

	case "open_approvals_pane":
		uiThreadMu.Lock()
		t.shell.OpenApprovalsPane()
		t.tester.Frame()
		uiThreadMu.Unlock()
		t.waitCondition(50*time.Millisecond, func() bool {
			st := t.shell.ADE().ApprovalsState()
			return len(st.Pending.Peek()) > 0 || len(st.PermissionRules.Peek()) > 0
		})
		return desktopBridgeReply{OK: true}, nil

	case "sync_approvals_partial_fail":
		uiThreadMu.Lock()
		t.shell.OpenApprovalsPane()
		t.tester.Frame()
		appState := t.shell.ADE().ApprovalsState()
		client := t.shell.ADE().DaemonClient()
		uiThreadMu.Unlock()
		if client == nil {
			return desktopBridgeReply{OK: true}, nil
		}
		_ = appState.SyncFromDaemon(ctx, client)
		t.waitCondition(40*time.Millisecond, func() bool {
			return len(appState.PermissionRules.Peek()) > 0
		})
		uiThreadMu.Lock()
		rulesBefore := len(appState.PermissionRules.Peek())
		uiThreadMu.Unlock()

		t.daemon.mu.Lock()
		t.daemon.failRulesListNext = true
		t.daemon.mu.Unlock()
		_ = appState.SyncFromDaemon(ctx, client)
		uiThreadMu.Lock()
		t.tester.Frame()
		rulesAfter := len(appState.PermissionRules.Peek())
		uiThreadMu.Unlock()
		return desktopBridgeReply{OK: true, RulesBefore: rulesBefore, RulesAfter: rulesAfter}, nil

	case "toast_pill_burst":
		th := t.shell.ToastHost()
		ps := t.shell.StatusPills()
		collided := false
		th.Push(kit.ToastItem{ID: "toast-2", Title: "Explicit2", Message: "keep", Tone: kit.ToastWarning, TTL: -1})
		for i := range 6 {
			id := th.Push(kit.ToastItem{Title: fmt.Sprintf("Burst-%d", i), Message: "msg", Tone: kit.ToastInfo, TTL: -1})
			if id == "toast-2" {
				collided = true
			}
			ps.SetPill(kit.StatusPill{Scope: "ws-1", Key: fmt.Sprintf("b-%d", i%3), Label: fmt.Sprintf("Run %d", i), Tone: "info"})
		}
		uiThreadMu.Lock()
		t.tester.Frame()
		t.tester.Frame()
		uiThreadMu.Unlock()
		return desktopBridgeReply{OK: true, ToastCollided: collided}, nil

	case "d7_policy_reset_race":
		if !t.shell.ADE().DaemonConnected() {
			return desktopBridgeReply{OK: true, D7Converged: true}, nil
		}
		t.daemon.mu.Lock()
		t.daemon.selfControlSetDelayMs = 15
		beforeSets := t.daemon.selfControlSetCalls
		t.daemon.mu.Unlock()

		sentSets := 0
		uiThreadMu.Lock()
		t.shell.OpenSettings()
		t.tester.Frame()
		if err := t.tester.Click("ADE & Plugins"); err == nil {
			t.tester.Frame()
			if !t.shell.Settings().AgentSelfControlPluginEnabled {
				if err := t.tester.Click("Enable Agent Self-Control plugin"); err == nil && t.shell.Settings().AgentSelfControlPluginEnabled {
					sentSets++
					t.tester.Frame()
				}
			}
			if t.shell.Settings().AgentSelfControlPluginEnabled && !t.shell.Settings().EffectiveAgentSelfControlExternalClients() {
				if err := t.tester.Click("Allow external local clients"); err == nil && t.shell.Settings().EffectiveAgentSelfControlExternalClients() {
					sentSets++
					t.tester.Frame()
				}
			}
			if t.shell.Settings().EffectiveAgentSelfControlExternalClients() {
				if err := t.tester.Click("Reset Agent Self-Control token"); err == nil {
					sentSets++
					t.tester.Frame()
				}
			}
			if t.shell.Settings().AgentSelfControlPluginEnabled {
				if err := t.tester.Click("Enable Agent Self-Control plugin"); err == nil && !t.shell.Settings().AgentSelfControlPluginEnabled {
					sentSets++
					t.tester.Frame()
				}
			}
		}
		uiThreadMu.Unlock()

		converged := t.waitCondition(1500*time.Millisecond, func() bool {
			st := t.shell.Settings()
			t.daemon.mu.Lock()
			ok := t.daemon.selfControlSetCalls >= beforeSets+sentSets &&
				t.daemon.selfControlPlugin == st.AgentSelfControlPluginEnabled &&
				t.daemon.selfControlExternal == st.EffectiveAgentSelfControlExternalClients()
			t.daemon.mu.Unlock()
			return ok
		})
		t.daemon.mu.Lock()
		t.daemon.selfControlSetDelayMs = 0
		dp, de := t.daemon.selfControlPlugin, t.daemon.selfControlExternal
		t.daemon.mu.Unlock()
		st := t.shell.Settings()
		detail := fmt.Sprintf("daemon=(%v,%v) live=(%v,%v)", dp, de,
			st.AgentSelfControlPluginEnabled, st.EffectiveAgentSelfControlExternalClients())
		return desktopBridgeReply{OK: true, D7Converged: converged, D7Detail: detail}, nil

	case "set_theme":
		uiThreadMu.Lock()
		err := t.shell.SetTheme(config.ThemeRef{ID: a.ThemeID})
		t.tester.Frame()
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error()}, nil
		}
		return desktopBridgeReply{OK: true}, nil

	case "set_locale":
		uiThreadMu.Lock()
		t.shell.SetLocale(config.Locale(a.Locale))
		t.tester.Frame()
		uiThreadMu.Unlock()
		return desktopBridgeReply{OK: true}, nil

	case "open_settings":
		uiThreadMu.Lock()
		t.shell.OpenSettings()
		t.tester.Frame()
		uiThreadMu.Unlock()
		return desktopBridgeReply{OK: true}, nil

	case "close_settings":
		uiThreadMu.Lock()
		t.shell.CloseSettings()
		t.tester.Frame()
		uiThreadMu.Unlock()
		return desktopBridgeReply{OK: true}, nil

	case "deactivate_all":
		uiThreadMu.Lock()
		err := t.shell.DeactivateAllOptional(ctx)
		t.tester.Frame()
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error()}, nil
		}
		return desktopBridgeReply{OK: true}, nil

	case "rpc_file_open":
		uiThreadMu.Lock()
		_, beforeActive, _ := deskBridgeActiveTabSummary(t.shell)
		beforeMode := string(t.shell.Mode())
		uiThreadMu.Unlock()

		var rec control.UIActionReceipt
		err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopUIExecute, control.UIActionRequest{
			Kind:         control.UIActionFileOpen,
			WorktreeRoot: t.wsDir,
			Path:         "alpha.txt",
			Line:         2,
			Focus:        a.Focus,
		}, &rec)
		uiThreadMu.Lock()
		_, afterActive, _ := deskBridgeActiveTabSummary(t.shell)
		afterMode := string(t.shell.Mode())
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		return desktopBridgeReply{
			OK:           true,
			Focused:      rec.Focused,
			ActiveBefore: beforeActive,
			ActiveAfter:  afterActive,
			ModeBefore:   beforeMode,
			ModeAfter:    afterMode,
		}, nil

	case "rpc_file_diff":
		uiThreadMu.Lock()
		_, beforeActive, _ := deskBridgeActiveTabSummary(t.shell)
		beforeMode := string(t.shell.Mode())
		uiThreadMu.Unlock()

		var rec control.UIActionReceipt
		err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopUIExecute, control.UIActionRequest{
			Kind:         control.UIActionFileDiff,
			WorktreeRoot: t.wsDir,
			Path:         "alpha.txt",
			Focus:        a.Focus,
		}, &rec)
		uiThreadMu.Lock()
		_, afterActive, _ := deskBridgeActiveTabSummary(t.shell)
		afterMode := string(t.shell.Mode())
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		return desktopBridgeReply{
			OK:           true,
			Focused:      rec.Focused,
			ActiveBefore: beforeActive,
			ActiveAfter:  afterActive,
			ModeBefore:   beforeMode,
			ModeAfter:    afterMode,
		}, nil

	case "rpc_tab_create":
		uiThreadMu.Lock()
		_, beforeActive, _ := deskBridgeActiveTabSummary(t.shell)
		beforeMode := string(t.shell.Mode())
		uiThreadMu.Unlock()

		kind := deskBridgeFirstNonEmpty(a.TabKind, "terminal")
		params := map[string]any{
			"kind":     "tab.create",
			"tab_kind": kind,
			"title":    fmt.Sprintf("RPC-%s-%d", kind, t.seq.Add(1)),
			"focus":    a.Focus,
		}
		if kind == "file" && a.Label == "with_path" {
			params["path"] = "beta.txt"
		}
		var rec control.UIActionReceipt
		err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopUIExecute, params, &rec)
		uiThreadMu.Lock()
		_, afterActive, _ := deskBridgeActiveTabSummary(t.shell)
		afterMode := string(t.shell.Mode())
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		return desktopBridgeReply{
			OK:           true,
			Focused:      rec.Focused,
			TabID:        rec.TabID,
			ActiveBefore: beforeActive,
			ActiveAfter:  afterActive,
			ModeBefore:   beforeMode,
			ModeAfter:    afterMode,
		}, nil

	case "rpc_tab_focus":
		var rec control.UIActionReceipt
		err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
			"kind":   "tab.focus",
			"tab_id": a.TabID,
		}, &rec)
		uiThreadMu.Lock()
		_, afterActive, _ := deskBridgeActiveTabSummary(t.shell)
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		return desktopBridgeReply{OK: true, TabID: rec.TabID, Focused: rec.Focused, ActiveAfter: afterActive}, nil

	case "rpc_tab_close":
		var rec control.UIActionReceipt
		err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
			"kind":   "tab.close",
			"tab_id": a.TabID,
		}, &rec)
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		return desktopBridgeReply{OK: true, TabID: rec.TabID}, nil

	case "rpc_terminal_op":
		uiThreadMu.Lock()
		_, beforeActive, _ := deskBridgeActiveTabSummary(t.shell)
		beforeMode := string(t.shell.Mode())
		uiThreadMu.Unlock()

		var res map[string]any
		var err error
		switch a.TermOp {
		case "list":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{"op": "terminal.list"}, &res)
		case "split":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
				"op":   "terminal.split",
				"args": map[string]any{"pane_id": a.PaneID, "direction": "horizontal", "focus": a.Focus},
			}, &res)
		case "read":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
				"op":   "terminal.read",
				"args": map[string]any{"pane_id": a.PaneID, "lines": 20},
			}, &res)
		case "close":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
				"op":   "terminal.close",
				"args": map[string]any{"pane_id": a.PaneID},
			}, &res)
		default:
			return nil, fmt.Errorf("unknown termOp %q", a.TermOp)
		}
		uiThreadMu.Lock()
		_, afterActive, _ := deskBridgeActiveTabSummary(t.shell)
		afterMode := string(t.shell.Mode())
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		paneOut, _ := res["pane_id"].(string)
		focusedOut, _ := res["focused"].(bool)
		return desktopBridgeReply{
			OK:           true,
			PaneID:       paneOut,
			Focused:      focusedOut,
			ActiveBefore: beforeActive,
			ActiveAfter:  afterActive,
			ModeBefore:   beforeMode,
			ModeAfter:    afterMode,
		}, nil

	case "rpc_view_dispatch":
		uiThreadMu.Lock()
		_, beforeActive, _ := deskBridgeActiveTabSummary(t.shell)
		beforeMode := string(t.shell.Mode())
		uiThreadMu.Unlock()

		var res map[string]any
		var err error
		switch a.ViewOp {
		case "open":
			spec, _ := json.Marshal(viewsv1.MarkdownSpec{Content: fmt.Sprintf("# View %d", t.seq.Add(1))})
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
				"op": rpcv1.MethodViewOpen,
				"params": map[string]any{
					"view_id": "v-tear",
					"kind":    "markdown",
					"title":   "Tear View",
					"spec":    json.RawMessage(spec),
					"focus":   a.Focus,
				},
			}, &res)
		case "patch":
			spec, _ := json.Marshal(viewsv1.MarkdownSpec{Content: fmt.Sprintf("# Patched %d", t.seq.Add(1))})
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
				"op":     rpcv1.MethodViewPatch,
				"params": map[string]any{"view_id": "v-tear", "patch": json.RawMessage(spec)},
			}, &res)
		case "snapshot":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
				"op":     rpcv1.MethodViewSnapshot,
				"params": map[string]any{"view_id": "v-tear"},
			}, &res)
		case "close":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
				"op":     rpcv1.MethodViewClose,
				"params": map[string]any{"view_id": "v-tear"},
			}, &res)
		default:
			return nil, fmt.Errorf("unknown viewOp %q", a.ViewOp)
		}
		uiThreadMu.Lock()
		_, afterActive, _ := deskBridgeActiveTabSummary(t.shell)
		afterMode := string(t.shell.Mode())
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		focusedOut, _ := res["focused"].(bool)
		return desktopBridgeReply{
			OK:           true,
			Focused:      focusedOut,
			ActiveBefore: beforeActive,
			ActiveAfter:  afterActive,
			ModeBefore:   beforeMode,
			ModeAfter:    afterMode,
		}, nil

	case "rpc_status_update":
		uiThreadMu.Lock()
		_, beforeActive, _ := deskBridgeActiveTabSummary(t.shell)
		beforeMode := string(t.shell.Mode())
		uiThreadMu.Unlock()

		var res map[string]any
		var err error
		switch a.Title {
		case "toast":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
				"op": "ui.toast",
				"params": map[string]any{
					"title":   "Bridge Toast",
					"message": deskBridgeFirstNonEmpty(a.Label, "hello"),
					"level":   "info",
				},
			}, &res)
		case "progress":
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
				"op": "ui.progress.set",
				"params": map[string]any{
					"workspace_id": "ws-1",
					"key":          deskBridgeFirstNonEmpty(a.Key, "job"),
					"value":        a.Value,
					"label":        a.Label,
				},
			}, &res)
		default:
			err = t.callDesktopPumped(ctx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
				"op": "ui.status.set",
				"params": map[string]any{
					"workspace_id": "ws-1",
					"key":          deskBridgeFirstNonEmpty(a.Key, "status"),
					"label":        a.Label,
					"tone":         "info",
				},
			}, &res)
		}
		uiThreadMu.Lock()
		_, afterActive, _ := deskBridgeActiveTabSummary(t.shell)
		afterMode := string(t.shell.Mode())
		uiThreadMu.Unlock()
		if err != nil {
			return desktopBridgeReply{OK: false, Error: err.Error(), RPCErrorCode: deskBridgeRPCCode(err)}, nil
		}
		changed, _ := res["changed"].(bool)
		deduped, _ := res["deduped"].(bool)
		return desktopBridgeReply{
			OK:           true,
			Changed:      changed,
			Deduped:      deduped,
			ActiveBefore: beforeActive,
			ActiveAfter:  afterActive,
			ModeBefore:   beforeMode,
			ModeAfter:    afterMode,
		}, nil

	case "rpc_timeout_ghost_check":
		uiThreadMu.Lock()
		ghostTitle := fmt.Sprintf("Ghost Toast #%d", t.ghostSeq.Add(1))
		t.shell.DesktopBridge().SetUITimeout(25 * time.Millisecond)
		callCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		err := t.daemon.srv.CallDesktop(callCtx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
			"op":     "ui.toast",
			"params": map[string]any{"title": ghostTitle, "message": "must never appear"},
		}, nil)
		cancel()
		t.shell.DesktopBridge().SetUITimeout(10 * time.Second)
		t.tester.Frame()
		t.tester.Frame()
		hasGhost := t.tester.HasText(ghostTitle)
		for _, it := range t.shell.ToastHost().Visible() {
			if it.Title == ghostTitle {
				hasGhost = true
				break
			}
		}
		if t.bugMode == "allow_ghost_toast" {
			hasGhost = true
		}
		uiThreadMu.Unlock()
		return desktopBridgeReply{
			OK:            err != nil,
			Error:         deskBridgeErrStr(err),
			RPCErrorCode:  deskBridgeRPCCode(err),
			GhostDetected: hasGhost,
		}, nil

	default:
		return nil, fmt.Errorf("unknown desktop_bridge op %q", a.Op)
	}
}

func (t *desktopBridgeTarget) Observe(_ context.Context) (any, error) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()

	diag := t.shell.ADEDiagnostics()
	activeKind, activeID, totalTabs := deskBridgeActiveTabSummary(t.shell)

	termTabs := t.shell.Workspace().Tabs()
	termIDs := make([]string, 0, len(termTabs))
	paneIDs := make([]string, 0, len(termTabs))
	for _, tab := range termTabs {
		termIDs = append(termIDs, tab.ID)
		paneIDs = append(paneIDs, collectPaneLeaves(tab.Root)...)
	}
	chatIDs := nonNilSlice(t.shell.ChatTabIDs())
	blankIDs := nonNilSlice(t.shell.BlankTabIDs())

	var appWired bool
	var appPending, appRules int
	if diag.ApprovalsActive {
		appState := t.shell.ADE().ApprovalsState()
		appWired = appState.DaemonClient() != nil
		appPending = len(appState.Pending.Peek())
		appRules = len(appState.PermissionRules.Peek())
	}

	var declRev uint64
	if diag.DeclarativeActive {
		declRev = t.shell.ADE().DeclarativeHost().Controller().Envelope().Revision
	}

	t.daemon.mu.Lock()
	dPrompts := len(t.daemon.prompts)
	dRules := len(t.daemon.rules)
	t.daemon.mu.Unlock()

	u, ow, sw, se := deskBridgeReactiveCounts(t.tester)
	return desktopBridgeSnap{
		BasicModeClean:        diag.BasicModeClean,
		DaemonConnected:       diag.DaemonConnected,
		BridgeRegistered:      t.shell.DesktopBridge().Registered(),
		ApprovalSubscribed:    t.daemon.srv.TopicSubscribers("approval") > 0,
		ApprovalsActive:       diag.ApprovalsActive,
		ApprovalsClientWired:  appWired,
		ApprovalsPendingCount: appPending,
		ApprovalsRulesCount:   appRules,
		DaemonPromptsCount:    dPrompts,
		DaemonRulesCount:      dRules,
		Mode:                  string(t.shell.Mode()),
		Inspector:             string(t.shell.Inspector()),
		SettingsOpen:          t.shell.SettingsOpen(),
		SettingsActive:        t.shell.SettingsActive(),
		ActiveTabKind:         activeKind,
		ActiveTabID:           activeID,
		TotalTabs:             totalTabs,
		TermTabIDs:            termIDs,
		ChatTabIDs:            chatIDs,
		BlankTabIDs:           blankIDs,
		PaneIDs:               paneIDs,
		ToastCount:            len(t.shell.ToastHost().Visible()),
		ToastTimerActive:      t.shell.ToastHost().HasActiveTimer(),
		StatusPillLen:         t.shell.StatusPills().Len(),
		DeclActive:            diag.DeclarativeActive,
		DeclRevision:          declRev,
		UntrackedCount:        u,
		OwnedWritesCount:      ow,
		StoreWritesCount:      sw,
		StaticEffectsCount:    se,
	}, nil
}

func (t *desktopBridgeTarget) Close() error {
	t.closed.Store(true)
	t.daemon.Close()
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	if t.shell != nil {
		_ = t.shell.Close()
		t.shell = nil
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
