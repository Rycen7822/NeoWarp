package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func attachTestDesktopClient(
	t *testing.T,
	ctx context.Context,
	d *Daemon,
	onReq func(context.Context, string, json.RawMessage) (any, error),
	onNotify func(string, json.RawMessage),
) *ipc.Client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_ = ipc.ServeStdio(ctx, d.server, inR, outW)
	}()
	cli := ipc.NewClient(ipc.NewStdioConnWithClose(outR, inW, func() error {
		_ = inW.Close()
		return outR.Close()
	}), ipc.ClientConfig{
		OnRequest:      onReq,
		OnNotification: onNotify,
	})
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

func TestDesktopBridgeRegistrationReverseDispatchEventBusAndD5Views(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)

	var mu sync.Mutex
	var calls []string
	var lastTabPayload map[string]any
	eventCh := make(chan ipc.EventEnvelope, 8)

	desktopCli := attachTestDesktopClient(t, ctx, d, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		mu.Lock()
		calls = append(calls, method)
		mu.Unlock()
		switch method {
		case rpcv1.MethodDesktopUIExecute:
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			if strings.HasPrefix(firstArgString(body, "kind"), "tab.") {
				mu.Lock()
				lastTabPayload = body
				mu.Unlock()
				return map[string]any{"tab_id": "tab-42", "focused": false}, nil
			}
			return control.UIActionReceipt{TabID: "tab-file-1", Focused: false, Opened: []string{firstArgString(body, "path")}}, nil
		case rpcv1.MethodDesktopTerminalOp:
			return map[string]any{"panes": []string{"pane-1"}}, nil
		case rpcv1.MethodDesktopViewDispatch:
			return map[string]any{"ok": true, "view_id": "v-1"}, nil
		case rpcv1.MethodDesktopStatusUpdate:
			return map[string]any{"ok": true}, nil
		default:
			return nil, errors.New("unexpected desktop method " + method)
		}
	}, func(method string, params json.RawMessage) {
		if method == rpcv1.MethodEventNotify {
			var env ipc.EventEnvelope
			if json.Unmarshal(params, &env) == nil {
				eventCh <- env
			}
		}
	})

	callerCli := attachTestIPCClient(t, ctx, d, nil)

	ws := t.TempDir()
	err := callerCli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionFileOpen,
		WorktreeRoot: ws,
		Path:         "README.md",
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodePluginUnavailable)

	if err := desktopCli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "view"}, nil); err != nil {
		t.Fatalf("event.subscribe: %v", err)
	}
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{
		"host_id":      "desktop-win-1",
		"capabilities": []string{"ui", "terminal", "view"},
	}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}

	var uiOut control.UIActionOutcome
	if err := callerCli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionFileOpen,
		WorktreeRoot: ws,
		Path:         "README.md",
	}, &uiOut); err != nil {
		t.Fatalf("bot.ui.action with desktop attached: %v", err)
	}
	if uiOut.Status != control.UIStatusExecuted || uiOut.Receipt == nil || uiOut.Receipt.TabID != "tab-file-1" {
		t.Fatalf("unexpected UIActionOutcome: %+v", uiOut)
	}

	for _, badParams := range []map[string]any{
		{"view_id": "v-1", "kind": "Markdown"},
		{"view_id": "v-1", "kind": "Markdown", "preset": string(controlspec.PresetChatAgent)},
		{"view_id": "v-1", "kind": "Markdown", "preset": string(controlspec.PresetTerminalCLI)},
		{"view_id": "v-1", "kind": "Markdown", "preset": string(controlspec.PresetOrchestrator)},
	} {
		err := callerCli.Call(ctx, rpcv1.MethodViewOpen, badParams, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	}
	var viewRes map[string]any
	if err := callerCli.Call(ctx, rpcv1.MethodViewOpen, map[string]any{
		"preset":  string(controlspec.PresetBot),
		"view_id": "v-1",
		"kind":    "Markdown",
		"spec":    map[string]any{"markdown": "hello"},
	}, &viewRes); err != nil || viewRes["ok"] != true {
		t.Fatalf("view.open as bot failed: (%+v, %v)", viewRes, err)
	}

	var createdBot struct {
		ID string `json:"id"`
	}
	if err := callerCli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "bot-ctrl-test", "name": "Bot Ctrl", "agent": "codex",
	}, &createdBot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	if err := callerCli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "tab.create",
		Preset:    string(controlspec.PresetBot),
		BotID:     createdBot.ID,
		Arguments: map[string]any{"kind": "terminal", "title": "Build"},
	}, nil); err != nil {
		t.Fatalf("control.execute tab.create: %v", err)
	}
	mu.Lock()
	gotTabKind := firstArgString(lastTabPayload, "tab_kind")
	gotTopKind := firstArgString(lastTabPayload, "kind")
	mu.Unlock()
	if gotTopKind != "tab.create" || gotTabKind != "terminal" {
		t.Fatalf("tab.create payload collision: kind=%q tab_kind=%q", gotTopKind, gotTabKind)
	}

	if err := callerCli.Call(ctx, rpcv1.MethodEventNotify, map[string]any{
		"source":     "desktop",
		"event_type": "view.action",
		"payload":    map[string]any{"view_id": "v-1", "action": "submit"},
	}, nil); err != nil {
		t.Fatalf("event.notify: %v", err)
	}
	select {
	case env := <-eventCh:
		if env.Topic != "view" || env.Type != "view.action" || env.Seq == 0 {
			t.Fatalf("unexpected event envelope: %+v", env)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event.subscribe notification")
	}

	if err := desktopCli.Call(ctx, rpcv1.MethodEventUnsubscribe, map[string]any{"topic": "view"}, nil); err != nil {
		t.Fatalf("event.unsubscribe: %v", err)
	}
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopUnregister, nil, nil); err != nil {
		t.Fatalf("desktop.unregister: %v", err)
	}
	if d.server.HasDesktop() {
		t.Fatal("expected HasDesktop() == false after desktop.unregister")
	}
}

func TestSelfControlD7PolicyToggleMCPInjectionAndRevocation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var capMu sync.Mutex
	capturedMCP := map[string][]adapters.MCPServerSpec{}
	factory := func(providerKind string) (adapters.Adapter, error) {
		return &scriptedLiveAdapter{
			provider: providerKind,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				ls := &scriptedLiveSession{sid: "stub-" + cfg.CWD, onEvent: cfg.OnEvent}
				ls.sendFn = func(_ context.Context, req adapters.PromptRequest, self *scriptedLiveSession) error {
					capMu.Lock()
					capturedMCP[req.Text] = append([]adapters.MCPServerSpec(nil), cfg.MCPServers...)
					capMu.Unlock()
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + req.Text})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-" + req.Text, Delta: "ok"})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-" + req.Text})
					return nil
				}
				return ls, nil
			},
		}, nil
	}

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: true, AdapterFactory: factory},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)
	ws := t.TempDir()

	var st map[string]any
	if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlStatus, nil, &st); err != nil {
		t.Fatalf("daemon.self_control.status: %v", err)
	}
	if st["plugin_enabled"] != false || st["external_clients_enabled"] != false {
		t.Fatalf("expected default D7 false/false, got %+v", st)
	}
	if _, hasURL := st["mcp_url"]; hasURL {
		t.Fatalf("mcp_url must not be returned when external clients disabled: %+v", st)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "chat-off", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create chat-off: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "chat-off", "message_id": "m1", "text": "chat-off",
	}, nil); err != nil {
		t.Fatalf("send chat-off: %v", err)
	}
	waitUntil(t, 2*time.Second, "chat-off captured", func() bool {
		capMu.Lock()
		_, ok := capturedMCP["chat-off"]
		capMu.Unlock()
		return ok
	})
	if len(capturedMCP["chat-off"]) != 0 {
		t.Fatalf("regular chat with plugin OFF must receive 0 MCP servers, got %+v", capturedMCP["chat-off"])
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "bot-alpha-1", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create bot-alpha-1: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "bot-alpha-1", "message_id": "m2", "text": "bot-on",
	}, nil); err != nil {
		t.Fatalf("send bot-alpha-1: %v", err)
	}
	waitUntil(t, 2*time.Second, "bot-on captured", func() bool {
		capMu.Lock()
		_, ok := capturedMCP["bot-on"]
		capMu.Unlock()
		return ok
	})
	botSpecs := capturedMCP["bot-on"]
	if len(botSpecs) != 1 || botSpecs[0].Name != mcpserver.DefaultServerName || !strings.HasSuffix(botSpecs[0].URL, "/ade/mcp") {
		t.Fatalf("expected bot session /ade/mcp injection, got %+v", botSpecs)
	}
	botAuth := botSpecs[0].Headers["Authorization"]

	var setRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
		"plugin_enabled":           true,
		"external_clients_enabled": true,
		"reset_external_token":     true,
	}, &setRes); err != nil {
		t.Fatalf("daemon.self_control.set(on): %v", err)
	}
	mcpURL, _ := setRes["mcp_url"].(string)
	extTok, _ := setRes["external_token"].(string)
	if !strings.HasSuffix(mcpURL, "/ade/mcp") || extTok == "" {
		t.Fatalf("expected mcp_url and external_token when both enabled, got %+v", setRes)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "chat-on", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create chat-on: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "chat-on", "message_id": "m3", "text": "chat-on",
	}, nil); err != nil {
		t.Fatalf("send chat-on: %v", err)
	}
	waitUntil(t, 2*time.Second, "chat-on captured", func() bool {
		capMu.Lock()
		_, ok := capturedMCP["chat-on"]
		capMu.Unlock()
		return ok
	})
	chatSpecs := capturedMCP["chat-on"]
	if len(chatSpecs) != 1 || chatSpecs[0].URL != mcpURL {
		t.Fatalf("expected regular chat /ade/mcp injection on shared relay port, got %+v (want %q)", chatSpecs, mcpURL)
	}
	chatAuth := chatSpecs[0].Headers["Authorization"]

	postMCP := func(authHeader, originHeader string) int {
		req, _ := http.NewRequest(http.MethodPost, mcpURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Authorization", authHeader)
		if originHeader != "" {
			req.Header.Set("Origin", originHeader)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", mcpURL, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := postMCP(botAuth, "https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("Origin header on /ade/mcp must return 403, got %d", code)
	}
	if code := postMCP(chatAuth, ""); code != http.StatusOK {
		t.Fatalf("chat token tools/list with plugin ON = %d, want 200", code)
	}
	if code := postMCP("Bearer "+extTok, ""); code != http.StatusOK {
		t.Fatalf("external token tools/list with both ON = %d, want 200", code)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionClose, map[string]any{"session_id": "chat-on"}, nil); err != nil {
		t.Fatalf("chat.session.close: %v", err)
	}
	if code := postMCP(chatAuth, ""); code != http.StatusUnauthorized {
		t.Fatalf("closed session token must be immediately revoked (401), got %d", code)
	}

	if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
		"plugin_enabled":           false,
		"external_clients_enabled": false,
	}, nil); err != nil {
		t.Fatalf("daemon.self_control.set(off): %v", err)
	}
	if code := postMCP("Bearer "+extTok, ""); code != http.StatusUnauthorized {
		t.Fatalf("external token must be immediately revoked when plugin disabled, got %d", code)
	}
	if code := postMCP(botAuth, ""); code != http.StatusOK {
		t.Fatalf("bot token must remain valid when D7 plugin disabled, got %d", code)
	}
}

func TestControlExecuteGuardsConfirmationIdempotencyAndWorkspaceCleanup(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	var termSendCount atomic.Int32

	desktopCli := attachTestDesktopClient(t, ctx, d, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == rpcv1.MethodDesktopTerminalOp {
			var body struct {
				Op string `json:"op"`
			}
			_ = json.Unmarshal(raw, &body)
			if body.Op == "terminal.send" {
				termSendCount.Add(1)
			}
			return map[string]any{"ok": true, "op": body.Op}, nil
		}
		return map[string]any{"ok": true}, nil
	}, nil)
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{"host_id": "desktop-1"}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}
	cli := attachTestIPCClient(t, ctx, d, nil)

	err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "terminal.list",
		Preset:    string(controlspec.PresetTerminalCLI),
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	for _, elevated := range []controlspec.Preset{
		controlspec.PresetBot,
		controlspec.PresetPlugin,
		controlspec.PresetOrchestrator,
	} {
		err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "terminal.list",
			Preset:    string(elevated),
			SessionID: "chat-regular-1",
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	}

	if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{"plugin_enabled": true}, nil); err != nil {
		t.Fatalf("enable self-control: %v", err)
	}

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "view.open",
		Preset:    string(controlspec.PresetBot),
		SessionID: "chat-regular-1",
		Arguments: map[string]any{"view_id": "v-esc", "kind": "Markdown", "spec": map[string]any{"markdown": "no"}},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "chat.send",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: "sess-self",
		Arguments: map[string]any{"target_session_id": "sess-self", "message": "loop"},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "terminal.list",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: "sess-a",
		ProjectID: "proj-a",
		Arguments: map[string]any{"project_id": "proj-b"},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	var cardRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "terminal.send",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: "sess-a",
		Arguments: map[string]any{"pane_id": "p-1", "input": "echo hi"},
	}, &cardRes); err != nil {
		t.Fatalf("terminal.send confirm card: %v", err)
	}
	if cardRes["status"] != "confirmation_required" || termSendCount.Load() != 0 {
		t.Fatalf("terminal.send must emit confirmation card before executing: res=%+v count=%d", cardRes, termSendCount.Load())
	}
	apprID, _ := cardRes["approval_id"].(string)
	if apprID == "" {
		t.Fatalf("missing approval_id on confirmation card: %+v", cardRes)
	}
	for _, selfApprove := range []controlExecuteParams{
		{
			Operation: "approval.resolve",
			Preset:    string(controlspec.PresetChatAgent),
			SessionID: "sess-a",
			Arguments: map[string]any{"approval_id": apprID, "decision": "allow_once"},
		},
		{
			Operation: "approval.resolve",
			Preset:    string(controlspec.PresetBot),
			BotID:     "bot-1",
			Arguments: map[string]any{"approval_id": apprID, "decision": "allow_once"},
		},
		{
			Operation: "approval.resolve",
			Preset:    string(controlspec.PresetTerminalCLI),
			Initiator: "event",
			Arguments: map[string]any{"approval_id": apprID, "decision": "allow_once"},
		},
	} {
		err = cli.Call(ctx, rpcv1.MethodControlExecute, selfApprove, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	}
	var resolveRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:  "approval.resolve",
		Preset:     string(controlspec.PresetTerminalCLI),
		Initiator:  "person",
		ApprovalID: apprID,
		Arguments:  map[string]any{"approval_id": apprID, "decision": "allow_once"},
	}, &resolveRes); err != nil || resolveRes["status"] != "approved" {
		t.Fatalf("human control.execute approval.resolve failed: (%+v, %v)", resolveRes, err)
	}

	var sendRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:        "terminal.send",
		Preset:           string(controlspec.PresetChatAgent),
		SessionID:        "sess-a",
		ApprovalID:       apprID,
		ClientMutationID: "mut-send-1",
		Arguments:        map[string]any{"pane_id": "p-1", "input": "echo hi"},
	}, &sendRes); err != nil {
		t.Fatalf("terminal.send after approval: %v", err)
	}
	if sendRes["ok"] != true || termSendCount.Load() != 1 {
		t.Fatalf("expected 1 terminal.send execution, got res=%+v count=%d", sendRes, termSendCount.Load())
	}
	var replayRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:        "terminal.send",
		Preset:           string(controlspec.PresetChatAgent),
		SessionID:        "sess-a",
		ClientMutationID: "mut-send-1",
		Arguments:        map[string]any{"pane_id": "p-1", "input": "echo hi"},
	}, &replayRes); err != nil || replayRes["ok"] != true || termSendCount.Load() != 1 {
		t.Fatalf("idempotent replay must not re-execute: res=%+v count=%d err=%v", replayRes, termSendCount.Load(), err)
	}

	var createdBot struct {
		ID string `json:"id"`
	}
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "bot-focus-test", "name": "Bot Focus", "agent": "codex",
	}, &createdBot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var focusCard map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "terminal.create",
		Preset:    string(controlspec.PresetBot),
		BotID:     createdBot.ID,
		Arguments: map[string]any{"focus": true},
	}, &focusCard); err != nil || focusCard["status"] != "confirmation_required" {
		t.Fatalf("terminal.create --focus must require confirmation: (%+v, %v)", focusCard, err)
	}

	tmpRoot := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", tmpRoot)
	repoDir := filepath.Join(tmpRoot, "CleanupRepo")
	initDaemonGitFixture(t, repoDir)
	var added rpcv1.ProjectAddResult
	if err := cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{Mode: "existing", Path: repoDir}, &added); err != nil {
		t.Fatalf("project.add: %v", err)
	}
	var wt rpcv1.Workspace
	if err := cli.Call(ctx, rpcv1.MethodWorkspaceCreate, rpcv1.WorkspaceCreateParams{
		ProjectID: added.Project.ID, Mode: "new_worktree", Name: "wt-clean", BaseRef: "main",
	}, &wt); err != nil {
		t.Fatalf("workspace.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "sess-in-wt", "workspace_id": wt.ID, "workspace_dir": wt.Path, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create in worktree: %v", err)
	}
	if _, _, merr := d.mcpSrv.MintToken(mcpserver.CallerIdentity{
		Preset:      controlspec.PresetChatAgent,
		SessionID:   "sess-in-wt",
		WorkspaceID: wt.ID,
	}); merr != nil {
		t.Fatalf("MintToken: %v", merr)
	}
	if d.mcpSrv.ActiveTokenCount() == 0 {
		t.Fatal("expected active token before workspace.remove")
	}
	if err := cli.Call(ctx, rpcv1.MethodWorkspaceRemove, rpcv1.WorkspaceRemoveParams{
		WorkspaceID: wt.ID, RemoveWorktree: true, Force: true,
	}, nil); err != nil {
		t.Fatalf("workspace.remove: %v", err)
	}
	var snap chat.SessionSnapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "sess-in-wt"}, &snap); err != nil {
		t.Fatalf("chat.session.get: %v", err)
	}
	if snap.Session.ClosedAt == nil {
		t.Fatal("workspace.remove must close active chat sessions bound to the worktree")
	}
	if d.mcpSrv.ActiveTokenCount() != 0 {
		t.Fatalf("workspace.remove must revoke session MCP tokens, remaining=%d", d.mcpSrv.ActiveTokenCount())
	}
}

func TestChatPromptRulesAndRewindFilesFlag(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var revertCalls atomic.Int32
	var lastRestoreFiles atomic.Bool
	lastRestoreFiles.Store(true)
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			RevertProvider: func(_ context.Context, rec checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
				revertCalls.Add(1)
				lastRestoreFiles.Store(rec.RestoreFiles)
				return checkpoints.RewindProviderOutcome{OK: true}, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var emptyPrompts struct {
		Prompts []chat.PendingPrompt `json:"prompts"`
	}
	if err := cli.Call(ctx, rpcv1.MethodChatPromptList, map[string]any{}, &emptyPrompts); err != nil {
		t.Fatalf("chat.prompt.list(idle): %v", err)
	}
	if len(emptyPrompts.Prompts) != 0 || d.chatSvc != nil {
		t.Fatalf("idle chat.prompt.list must return empty without initializing chatSvc: len=%d svc=%v", len(emptyPrompts.Prompts), d.chatSvc != nil)
	}

	ws := t.TempDir()
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-rew", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create s-rew: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-rew", "message_id": "m-1", "text": "hello",
	}, nil); err != nil {
		t.Fatalf("send m-1: %v", err)
	}

	filesFalse := false
	if err := cli.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
		"session_id":    "s-rew",
		"item_id":       "m-1",
		"restore_files": true,
		"files":         &filesFalse,
	}, nil); err != nil {
		t.Fatalf("chat.session.rewind(files=false): %v", err)
	}
	if revertCalls.Load() != 1 || lastRestoreFiles.Load() {
		t.Fatalf("rewind files=false must pass RestoreFiles=false, calls=%d restore=%v", revertCalls.Load(), lastRestoreFiles.Load())
	}

	var rulesRes struct {
		Rules []chat.PermissionRule `json:"rules"`
	}
	if err := cli.Call(ctx, rpcv1.MethodChatPermissionRulesList, map[string]any{}, &rulesRes); err != nil {
		t.Fatalf("chat.permission.rules.list: %v", err)
	}
	err = cli.Call(ctx, rpcv1.MethodChatPermissionRuleRevoke, map[string]any{"rule_id": "missing-rule"}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeNotFound)
}

func TestCLIControlSpecDiscoveryAndD1FailClosedAutoSpawn(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("NEOWARP_ADE_DATA_DIR", dataDir)
	t.Setenv("NEOWARP_IPC_ENDPOINT", "")
	t.Setenv("NEOWARP_BOT_CLI", "")
	t.Setenv("NEOWARP_BOT_ID", "")
	t.Setenv("NEOWARP_WORKER_ID", "")
	t.Setenv("NEOWARP_BOT_DISPATCH_ID", "")
	t.Setenv("NEOWARP_SESSION_ID", "")

	var spawnCount atomic.Int32
	origSpawn := cliSpawnDaemonFn
	cliSpawnDaemonFn = func(target cliTargetConfig) error {
		spawnCount.Add(1)
		return errors.New("stubbed-spawn-invoked")
	}
	t.Cleanup(func() { cliSpawnDaemonFn = origSpawn })

	var out, errBuf bytes.Buffer
	code := runCLI([]string{"--data-dir", dataDir, "terminal", "list"}, bytes.NewReader(nil), &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected non-zero exit when plugin OFF and daemon not running; stdout=%s", out.String())
	}
	if spawnCount.Load() != 0 {
		t.Fatalf("must NOT spawn daemon when D7 plugin is off for non-Bot caller, spawns=%d", spawnCount.Load())
	}
	if !strings.Contains(errBuf.String(), "Settings -> ADE & Plugins") {
		t.Fatalf("expected plugin disabled notice, got stderr=%q", errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"--data-dir", dataDir, "agent-context", "--json"}, bytes.NewReader(nil), &out, &errBuf); code != 0 {
		t.Fatalf("agent-context exited %d: %s", code, errBuf.String())
	}
	var doc controlspec.AgentContextDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.SelfControlAvailable {
		t.Fatalf("unexpected agent-context output when plugin OFF: doc=%+v err=%v", doc, err)
	}
	if spawnCount.Load() != 0 {
		t.Fatalf("agent-context must not spawn daemon, spawns=%d", spawnCount.Load())
	}

	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"--data-dir", dataDir, "skills", "get", "neowarp-ade"}, bytes.NewReader(nil), &out, &errBuf); code != 0 {
		t.Fatalf("skills get exited %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "NeoWarp ADE Control Guide") {
		t.Fatalf("unexpected skills get output: %q", out.String())
	}

	fs, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	settings := config.DefaultSettings()
	settings.AgentSelfControlPluginEnabled = true
	if err := fs.Save(context.Background(), settings); err != nil {
		t.Fatalf("Save settings: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	_ = runCLI([]string{"--data-dir", dataDir, "terminal", "list"}, bytes.NewReader(nil), &out, &errBuf)
	if spawnCount.Load() != 1 {
		t.Fatalf("expected 1 lazy spawn attempt when D7 plugin enabled, got %d", spawnCount.Load())
	}

	if _, err := buildDaemonSpawnCmd("neowarpd", cliTargetConfig{DataDir: dataDir}); err != nil {
		t.Fatalf("buildDaemonSpawnCmd: %v", err)
	}

	t.Setenv("NEOWARP_SESSION_ID", "chat-sess-9")
	if _, ierr := resolveCLIInitiator("person"); ierr == nil {
		t.Fatal("NEOWARP_SESSION_ID process must not claim initiator=person")
	}
	for _, elevated := range []string{"bot", "plugin", "orchestrator"} {
		if _, perr := detectCLIPreset(elevated); perr == nil {
			t.Fatalf("NEOWARP_SESSION_ID process must not escalate to --preset %s", elevated)
		}
	}

	t.Setenv("NEOWARP_SESSION_ID", "")
	t.Setenv("NEOWARP_BOT_INITIATOR", "")
	target := cliTargetConfig{JSON: true}
	apMethod, apParams, err := buildControlPlaneCall(
		"approval",
		[]string{"resolve", "--approval-id", "appr-1", "--decision", "allow_once"},
		&target,
		io.Discard,
	)
	if err != nil || apMethod != rpcv1.MethodControlExecute {
		t.Fatalf("buildControlPlaneCall(approval resolve) = (%q, %v)", apMethod, err)
	}
	apCP := apParams.(controlExecuteParams)
	if apCP.Initiator != "person" || apCP.Preset != string(controlspec.PresetTerminalCLI) {
		t.Fatalf("human CLI approval resolve must default to person/terminal-cli, got %+v", apCP)
	}

	method, params, err := buildControlPlaneCall(
		"ui",
		[]string{"progress", "set", "--key", "build", "--value", "0", "--retry-request", "mut-prog-1"},
		&target,
		io.Discard,
	)
	if err != nil || method != rpcv1.MethodControlExecute {
		t.Fatalf("buildControlPlaneCall(ui progress set) = (%q, %v)", method, err)
	}
	cp := params.(controlExecuteParams)
	if cp.Operation != "ui.progress.set" || cp.ClientMutationID != "mut-prog-1" {
		t.Fatalf("unexpected controlExecuteParams: %+v", cp)
	}
	if v, ok := cp.Arguments["value"]; !ok || v != float64(0) {
		t.Fatalf("explicit --value 0 must be preserved in arguments: %+v", cp.Arguments)
	}
}

func TestControlPlaneSecurityHardeningRegressions(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	var termSendCount atomic.Int32
	desktopCli := attachTestDesktopClient(t, ctx, d, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == rpcv1.MethodDesktopTerminalOp {
			var body struct {
				Op string `json:"op"`
			}
			_ = json.Unmarshal(raw, &body)
			if body.Op == "terminal.send" {
				termSendCount.Add(1)
			}
			return map[string]any{"ok": true, "op": body.Op}, nil
		}
		return control.UIActionReceipt{TabID: "tab-1", Focused: false}, nil
	}, nil)
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{"host_id": "desk-sec"}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot struct {
		ID string `json:"id"`
	}
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "sec-bot", "agent": "codex"}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	viewArgs := map[string]any{"view_id": "v1", "kind": "Markdown", "spec": map[string]any{}}
	for _, bad := range []controlExecuteParams{
		{Operation: "terminal.list", Preset: string(controlspec.PresetBot)},
		{Operation: "view.open", Preset: string(controlspec.PresetPlugin), Arguments: viewArgs},
		{Operation: "view.open", Preset: string(controlspec.PresetBot), SessionID: "chat-reg", BotID: "fake-bot", Arguments: viewArgs},
		{Operation: "view.open", Preset: string(controlspec.PresetBot), SessionID: "chat-reg", BotID: bot.ID, Arguments: viewArgs},
	} {
		err := cli.Call(ctx, rpcv1.MethodControlExecute, bad, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	}

	var card map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "terminal.send",
		Preset:    string(controlspec.PresetBot),
		BotID:     bot.ID,
		Arguments: map[string]any{"pane_id": "p-1", "input": "echo safe"},
	}, &card); err != nil || card["status"] != "confirmation_required" {
		t.Fatalf("bot terminal.send confirm card failed: (%+v, %v)", card, err)
	}
	apprID, _ := card["approval_id"].(string)

	var resolveRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:  "approval.resolve",
		Preset:     string(controlspec.PresetTerminalCLI),
		Initiator:  "person",
		ApprovalID: apprID,
		Arguments:  map[string]any{"approval_id": apprID, "decision": "allow_once"},
	}, &resolveRes); err != nil || resolveRes["status"] != "approved" {
		t.Fatalf("human CLI approval.resolve must work while plugin OFF: (%+v, %v)", resolveRes, err)
	}

	var swapRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:  "terminal.send",
		Preset:     string(controlspec.PresetBot),
		BotID:      bot.ID,
		ApprovalID: apprID,
		Arguments:  map[string]any{"pane_id": "p-1", "input": "rm -rf /EVIL"},
	}, &swapRes); err != nil || swapRes["status"] != "confirmation_required" || termSendCount.Load() != 0 {
		t.Fatalf("swapped terminal.send args must not reuse prior approval: res=%+v count=%d err=%v", swapRes, termSendCount.Load(), err)
	}

	var setRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
		"plugin_enabled": true, "external_clients_enabled": true, "reset_external_token": true,
	}, &setRes); err != nil {
		t.Fatalf("enable self-control: %v", err)
	}
	mcpURL, _ := setRes["mcp_url"].(string)
	extTok, _ := setRes["external_token"].(string)

	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}, nil); err != nil {
		t.Fatalf("bot.runtime.suspend: %v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, mcpURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+extTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("external /ade/mcp must stay reachable when bots suspended: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("external /ade/mcp status after bot suspend = %d, want 200", resp.StatusCode)
	}
}

func TestCrossProjectAndExternalConfirmationSingleApprovalFlow(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	var termSendCount atomic.Int32
	var termCreateCount atomic.Int32
	desktopCli := attachTestDesktopClient(t, ctx, d, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == rpcv1.MethodDesktopTerminalOp {
			var body struct {
				Op string `json:"op"`
			}
			_ = json.Unmarshal(raw, &body)
			switch body.Op {
			case "terminal.send":
				termSendCount.Add(1)
			case "terminal.create":
				termCreateCount.Add(1)
			}
			return map[string]any{"ok": true, "op": body.Op}, nil
		}
		return map[string]any{"ok": true}, nil
	}, nil)
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{"host_id": "desk-xproj"}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}
	cli := attachTestIPCClient(t, ctx, d, nil)

	var setRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
		"plugin_enabled":           true,
		"external_clients_enabled": true,
		"reset_external_token":     true,
	}, &setRes); err != nil {
		t.Fatalf("enable self-control: %v", err)
	}
	mcpURL, _ := setRes["mcp_url"].(string)
	extTok, _ := setRes["external_token"].(string)

	extractGuardApprovalID := func(t *testing.T, err error) string {
		t.Helper()
		var re *rpcv1.Error
		if !errors.As(err, &re) || re.Code != rpcv1.CodeCapabilityDenied {
			t.Fatalf("expected CodeCapabilityDenied, got %v", err)
		}
		var ge mcpserver.GuardError
		if uerr := json.Unmarshal(re.Data, &ge); uerr != nil {
			t.Fatalf("unmarshal GuardError %s: %v", string(re.Data), uerr)
		}
		if ge.ErrorCode != "cross_project_confirmation_required" || ge.ApprovalID == "" {
			t.Fatalf("expected cross_project_confirmation_required with approval_id, got %+v", ge)
		}
		return ge.ApprovalID
	}
	approveAsHuman := func(t *testing.T, apprID string) {
		t.Helper()
		var res map[string]any
		if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation:  "approval.resolve",
			Preset:     string(controlspec.PresetTerminalCLI),
			Initiator:  "person",
			ApprovalID: apprID,
			Arguments:  map[string]any{"approval_id": apprID, "decision": "allow_once"},
		}, &res); err != nil || res["status"] != "approved" {
			t.Fatalf("human approval.resolve(%s) = (%+v, %v)", apprID, res, err)
		}
	}

	err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "terminal.send",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: "sess-a",
		ProjectID: "proj-a",
		Arguments: map[string]any{"project_id": "proj-b", "pane_id": "p-1", "input": "echo cross"},
	}, nil)
	crossSendAppr := extractGuardApprovalID(t, err)

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "approval.resolve",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: "sess-a",
		Arguments: map[string]any{"approval_id": crossSendAppr, "decision": "allow_once"},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	approveAsHuman(t, crossSendAppr)

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:  "terminal.send",
		Preset:     string(controlspec.PresetChatAgent),
		SessionID:  "sess-a",
		ProjectID:  "proj-a",
		ApprovalID: crossSendAppr,
		Arguments:  map[string]any{"project_id": "proj-b", "pane_id": "p-1", "input": "rm -rf /evil"},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	if termSendCount.Load() != 0 {
		t.Fatalf("parameter swap must not execute terminal.send, count=%d", termSendCount.Load())
	}

	var sendRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:        "terminal.send",
		Preset:           string(controlspec.PresetChatAgent),
		SessionID:        "sess-a",
		ProjectID:        "proj-a",
		ApprovalID:       crossSendAppr,
		ClientMutationID: "mut-xsend-1",
		Arguments:        map[string]any{"project_id": "proj-b", "pane_id": "p-1", "input": "echo cross"},
	}, &sendRes); err != nil || sendRes["ok"] != true || termSendCount.Load() != 1 {
		t.Fatalf("cross-project terminal.send must succeed with single approval: res=%+v count=%d err=%v",
			sendRes, termSendCount.Load(), err)
	}

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:  "terminal.send",
		Preset:     string(controlspec.PresetChatAgent),
		SessionID:  "sess-a",
		ProjectID:  "proj-a",
		ApprovalID: crossSendAppr,
		Arguments:  map[string]any{"project_id": "proj-b", "pane_id": "p-1", "input": "echo cross"},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	if termSendCount.Load() != 1 {
		t.Fatalf("reused single-use cross-project approval must not execute twice, count=%d", termSendCount.Load())
	}

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "terminal.create",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: "sess-a",
		ProjectID: "proj-a",
		Arguments: map[string]any{"project_id": "proj-b", "focus": true},
	}, nil)
	focusAppr := extractGuardApprovalID(t, err)
	approveAsHuman(t, focusAppr)
	var focusRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:  "terminal.create",
		Preset:     string(controlspec.PresetChatAgent),
		SessionID:  "sess-a",
		ProjectID:  "proj-a",
		ApprovalID: focusAppr,
		Arguments:  map[string]any{"project_id": "proj-b", "focus": true},
	}, &focusRes); err != nil || focusRes["ok"] != true || termCreateCount.Load() != 1 {
		t.Fatalf("cross-project focus terminal.create must succeed with single approval: res=%+v count=%d err=%v",
			focusRes, termCreateCount.Load(), err)
	}

	pendingBeforeL3 := len(d.policyEngine().PendingApprovals())
	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "workspace.remove",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: "sess-a",
		ProjectID: "proj-a",
		Arguments: map[string]any{"project_id": "proj-b", "workspace_id": "ws-b"},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	if got := len(d.policyEngine().PendingApprovals()); got != pendingBeforeL3 {
		t.Fatalf("unattended cross-project L3 must fail fast without enqueuing approval: before=%d after=%d",
			pendingBeforeL3, got)
	}

	callMCPTool := func(t *testing.T, bearer, toolName string, args map[string]any) (string, bool) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": args},
		})
		req, _ := http.NewRequest(http.MethodPost, mcpURL, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", mcpURL, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("MCP HTTP status = %d, want 200", resp.StatusCode)
		}
		var env struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil || len(env.Result.Content) == 0 {
			t.Fatalf("decode MCP response err=%v result=%+v", err, env.Result)
		}
		return env.Result.Content[0].Text, env.Result.IsError
	}

	extText, extErr := callMCPTool(t, extTok, "neowarp_terminal_send", map[string]any{"pane_id": "p-ext", "input": "echo ext"})
	if !extErr {
		t.Fatalf("expected unbound external terminal.send to require confirmation, got %s", extText)
	}
	var extGE mcpserver.GuardError
	if err := json.Unmarshal([]byte(extText), &extGE); err != nil || extGE.ApprovalID == "" {
		t.Fatalf("expected GuardError with approval_id from MCP external call, got %s (%v)", extText, err)
	}
	approveAsHuman(t, extGE.ApprovalID)

	swapText, swapErr := callMCPTool(t, extTok, "neowarp_terminal_send", map[string]any{
		"pane_id": "p-ext", "input": "echo tampered", "approval_id": extGE.ApprovalID,
	})
	if !swapErr || termSendCount.Load() != 1 {
		t.Fatalf("MCP external param swap must be rejected: text=%s count=%d", swapText, termSendCount.Load())
	}

	okText, okErr := callMCPTool(t, extTok, "neowarp_terminal_send", map[string]any{
		"pane_id": "p-ext", "input": "echo ext", "approval_id": extGE.ApprovalID,
	})
	if okErr || termSendCount.Load() != 2 {
		t.Fatalf("approved MCP external terminal.send must execute once: err=%v text=%s count=%d", okErr, okText, termSendCount.Load())
	}

	preApprovedTok, _, err := d.mcpSrv.MintToken(mcpserver.CallerIdentity{
		Preset:               controlspec.PresetChatAgent,
		SessionID:            "sess-pre",
		ProjectID:            "proj-a",
		CrossProjectApproved: true,
	})
	if err != nil {
		t.Fatalf("MintToken: %v", err)
	}
	cardText, cardErr := callMCPTool(t, preApprovedTok, "neowarp_terminal_send", map[string]any{
		"project_id": "proj-b", "pane_id": "p-pre", "input": "echo pre",
	})
	if cardErr || !strings.Contains(cardText, "confirmation_required") || termSendCount.Load() != 2 {
		t.Fatalf("pre-minted CrossProjectApproved token must still require L2 confirmation: err=%v text=%s count=%d",
			cardErr, cardText, termSendCount.Load())
	}
}

func TestBotOrchestrationControlExecuteLookups(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot struct {
		ID     string `json:"id"`
		Folder string `json:"folder"`
	}
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "orch-lookup-bot", "name": "Orch Lookup", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	var coordSess rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "coord", WorkspaceDir: bot.Folder, IsHome: true,
	}, &coordSess); err != nil {
		t.Fatalf("bot.session.create(coord): %v", err)
	}

	var run control.Run
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.orchestration.run_create",
		Preset:    string(controlspec.PresetOrchestrator),
		BotID:     bot.ID,
		SessionID: coordSess.SessionID,
		Arguments: map[string]any{"goal": "lookup regression"},
	}, &run); err != nil || run.ID == "" {
		t.Fatalf("bot.orchestration.run_create: run=%+v err=%v", run, err)
	}

	var worker control.WorkerDispatch
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.orchestration.worker_start",
		Preset:    string(controlspec.PresetOrchestrator),
		SessionID: coordSess.SessionID,
		Arguments: map[string]any{"run_id": run.ID, "agent": "codex", "prompt": "run checks"},
	}, &worker); err != nil {
		t.Fatalf("bot.orchestration.worker_start without bot_id: %v", err)
	}
	if worker.DispatchID == "" || worker.BotID != bot.ID || worker.RunID != run.ID {
		t.Fatalf("unexpected worker dispatch: %+v", worker)
	}

	var workerSess rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "worker", WorkspaceDir: bot.Folder,
	}, &workerSess); err != nil {
		t.Fatalf("bot.session.create(worker): %v", err)
	}
	if _, err := d.currentLazyDB().ExecContext(
		ctx, `UPDATE bot_worker_dispatches SET chat_session_id = ? WHERE dispatch_id = ?`,
		workerSess.SessionID, worker.DispatchID,
	); err != nil {
		t.Fatalf("bind worker chat_session_id: %v", err)
	}

	wantHandle := control.DispatchHandlePrefix + worker.DispatchID
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{name: "worker_id", args: map[string]any{"worker_id": worker.DispatchID, "subject": "ping1", "message": "hello"}},
		{name: "target_session_id", args: map[string]any{"target_session_id": workerSess.SessionID, "subject": "ping2", "message": "hello"}},
		{name: "dispatch_handle", args: map[string]any{"to_handle": wantHandle, "subject": "ping3", "message": "hello"}},
		{
			name: "explicit_run_id_with_worker_id",
			args: map[string]any{"run_id": run.ID, "worker_id": worker.DispatchID, "subject": "ping4", "message": "hello"},
		},
		{
			name: "explicit_run_id_with_target_session_id",
			args: map[string]any{"run_id": run.ID, "target_session_id": workerSess.SessionID, "subject": "ping5", "message": "hello"},
		},
		{
			name: "explicit_run_id_with_dispatch_handle",
			args: map[string]any{"run_id": run.ID, "to_handle": wantHandle, "subject": "ping6", "message": "hello"},
		},
	} {
		var msg control.Message
		if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "bot.orchestration.send",
			Preset:    string(controlspec.PresetOrchestrator),
			SessionID: coordSess.SessionID,
			Arguments: tc.args,
		}, &msg); err != nil {
			t.Fatalf("bot.orchestration.send(%s): %v", tc.name, err)
		}
		if msg.RunID != run.ID || msg.ToHandle != wantHandle {
			t.Fatalf("bot.orchestration.send(%s) = (run=%q to=%q), want (run=%q to=%q)",
				tc.name, msg.RunID, msg.ToHandle, run.ID, wantHandle)
		}
	}

	var run2 control.Run
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.orchestration.run_create",
		Preset:    string(controlspec.PresetOrchestrator),
		BotID:     bot.ID,
		SessionID: coordSess.SessionID,
		Arguments: map[string]any{"goal": "run scoping check"},
	}, &run2); err != nil || run2.ID == "" {
		t.Fatalf("bot.orchestration.run_create(run2): run=%+v err=%v", run2, err)
	}
	var crossMsg control.Message
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.orchestration.send",
		Preset:    string(controlspec.PresetOrchestrator),
		SessionID: coordSess.SessionID,
		Arguments: map[string]any{"run_id": run2.ID, "worker_id": worker.DispatchID, "subject": "scoped", "message": "hi"},
	}, &crossMsg); err != nil {
		t.Fatalf("bot.orchestration.send(cross run): %v", err)
	}
	if crossMsg.RunID != run2.ID || crossMsg.ToHandle != worker.DispatchID {
		t.Fatalf("explicit run_id lookup must stay scoped to run2: got (run=%q to=%q), want (run=%q to=%q)",
			crossMsg.RunID, crossMsg.ToHandle, run2.ID, worker.DispatchID)
	}

	for _, tc := range []struct {
		name      string
		sessionID string
		workerID  string
		args      map[string]any
	}{
		{
			name:      "session_to_own_session_no_run_id",
			sessionID: workerSess.SessionID,
			args:      map[string]any{"target_session_id": workerSess.SessionID, "subject": "self", "message": "nope"},
		},
		{
			name:      "session_to_own_session_with_run_id",
			sessionID: workerSess.SessionID,
			args:      map[string]any{"run_id": run.ID, "target_session_id": workerSess.SessionID, "subject": "self", "message": "nope"},
		},
		{
			name:      "session_to_own_worker_with_run_id",
			sessionID: workerSess.SessionID,
			args:      map[string]any{"run_id": run.ID, "worker_id": worker.DispatchID, "subject": "self", "message": "nope"},
		},
		{
			name:     "worker_to_own_worker_no_run_id",
			workerID: worker.DispatchID,
			args:     map[string]any{"worker_id": worker.DispatchID, "subject": "self", "message": "nope"},
		},
		{
			name:     "worker_to_own_worker_with_run_id",
			workerID: worker.DispatchID,
			args:     map[string]any{"run_id": run.ID, "worker_id": worker.DispatchID, "subject": "self", "message": "nope"},
		},
		{
			name:     "worker_to_own_session_with_run_id",
			workerID: worker.DispatchID,
			args:     map[string]any{"run_id": run.ID, "target_session_id": workerSess.SessionID, "subject": "self", "message": "nope"},
		},
	} {
		err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "bot.orchestration.send",
			Preset:    string(controlspec.PresetOrchestrator),
			BotID:     bot.ID,
			SessionID: tc.sessionID,
			WorkerID:  tc.workerID,
			Arguments: tc.args,
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
		if !strings.Contains(err.Error(), "caller's own") {
			t.Fatalf("expected self-send denial for %s, got %v", tc.name, err)
		}
	}
}

func TestControlExecuteHandoffGuardAndCLIDrainRetry(t *testing.T) {
	d := &Daemon{
		handoffSessions: map[string]struct{}{"s-draining": {}},
	}
	d.handoffDraining.Store(true)

	rel, err := d.beginHandoffControlOp(controlspec.Operation{Name: "chat.send", Group: "chat"}, map[string]any{
		"target_session_id": "s-draining",
	})
	if err != nil {
		t.Fatalf("chat.send to draining session should be allowed, got %v", err)
	}
	rel()

	if _, err := d.beginHandoffControlOp(controlspec.Operation{Name: "chat.send", Group: "chat"}, map[string]any{
		"target_session_id": "s-other",
	}); !isCLIDrainingRPCError(err) {
		t.Fatalf("chat.send to non-handoff session must return CodePluginDraining, got %v", err)
	}
	if _, err := d.beginHandoffControlOp(controlspec.Operation{Name: "chat.read", Group: "chat"}, nil); !isCLIDrainingRPCError(err) {
		t.Fatalf("chat.read during handoff must return CodePluginDraining, got %v", err)
	}
	if _, err := d.beginHandoffControlOp(
		controlspec.Operation{Name: "bot.orchestration.send", Group: "bot.orchestration"}, nil,
	); !isCLIDrainingRPCError(err) {
		t.Fatalf("bot.orchestration.send during handoff must return CodePluginDraining, got %v", err)
	}
	relAppr, err := d.beginHandoffControlOp(controlspec.Operation{Name: "approval.list", Group: "approval"}, nil)
	if err != nil {
		t.Fatalf("approval.list during handoff should remain allowed, got %v", err)
	}
	relAppr()

	ep, err := ipc.NamedEndpoint(t.TempDir(), "cli-handoff-retry")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	target := cliTargetConfig{}
	if ep.Kind == ipc.TransportNamedPipe {
		target.Pipe = ep.Address
	} else {
		target.Socket = ep.Address
	}

	ln1, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("Listen 1: %v", err)
	}
	srv1 := ipc.NewServer(ipc.ServerConfig{})
	srv1.Register(rpcv1.MethodHello, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"apiVersion": "1"}, nil
	})
	var srv1Done atomic.Bool
	srv1.Register(rpcv1.MethodControlExecute, func(_ context.Context, _ json.RawMessage) (any, error) {
		if srv1Done.CompareAndSwap(false, true) {
			go func() {
				time.Sleep(15 * time.Millisecond)
				_ = ln1.Close()
			}()
		}
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	})
	srv1Ctx, srv1Cancel := context.WithCancel(context.Background())
	defer srv1Cancel()
	srv1Exited := make(chan struct{})
	go func() {
		defer close(srv1Exited)
		_ = srv1.Serve(srv1Ctx, ln1)
	}()

	srv2Ready := make(chan struct{})
	srv2Ctx, srv2Cancel := context.WithCancel(context.Background())
	defer srv2Cancel()
	var ln2 ipc.Listener
	go func() {
		<-srv1Exited
		var lerr error
		for range 40 {
			ln2, lerr = ipc.Listen(ep)
			if lerr == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if lerr != nil {
			return
		}
		srv2 := ipc.NewServer(ipc.ServerConfig{})
		srv2.Register(rpcv1.MethodHello, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"apiVersion": "1"}, nil
		})
		srv2.Register(rpcv1.MethodControlExecute, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"delivered": "srv2"}, nil
		})
		srv2.Register(rpcv1.MethodBotOrchCheck, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"messages": []any{"reply-from-srv2"}}, nil
		})
		close(srv2Ready)
		_ = srv2.Serve(srv2Ctx, ln2)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	rawRes, err := callControlPlaneWithHandoffRetry(ctx, target, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "chat.send",
		Arguments: map[string]any{"target_session_id": "s-1", "message": "hello across handoff"},
	}, io.Discard)
	if err != nil {
		t.Fatalf("callControlPlaneWithHandoffRetry(chat.send): %v", err)
	}
	if !strings.Contains(string(rawRes), `"delivered":"srv2"`) {
		t.Fatalf("unexpected retry result: %s", string(rawRes))
	}
	<-srv2Ready
	if ln2 != nil {
		_ = ln2.Close()
	}

	lnDrop, err := ipc.Listen(ep)
	if err != nil {
		for range 30 {
			time.Sleep(25 * time.Millisecond)
			lnDrop, err = ipc.Listen(ep)
			if err == nil {
				break
			}
		}
		if err != nil {
			t.Fatalf("Listen drop: %v", err)
		}
	}
	dropSrv := ipc.NewServer(ipc.ServerConfig{})
	dropSrv.Register(rpcv1.MethodHello, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"apiVersion": "1"}, nil
	})
	dropCtx, dropCancel := context.WithCancel(context.Background())
	defer dropCancel()
	dropSrv.Register(rpcv1.MethodBotOrchCheck, func(hctx context.Context, _ json.RawMessage) (any, error) {
		dropCancel()
		_ = lnDrop.Close()
		<-hctx.Done()
		return nil, hctx.Err()
	})
	dropExited := make(chan struct{})
	go func() {
		defer close(dropExited)
		_ = dropSrv.Serve(dropCtx, lnDrop)
	}()

	recCtx, recCancel := context.WithCancel(context.Background())
	defer recCancel()
	var lnRec ipc.Listener
	go func() {
		<-dropExited
		var lerr error
		for range 40 {
			lnRec, lerr = ipc.Listen(ep)
			if lerr == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if lerr != nil {
			return
		}
		recSrv := ipc.NewServer(ipc.ServerConfig{})
		recSrv.Register(rpcv1.MethodHello, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"apiVersion": "1"}, nil
		})
		recSrv.Register(rpcv1.MethodBotOrchCheck, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"messages": []any{"resumed-feedback"}}, nil
		})
		_ = recSrv.Serve(recCtx, lnRec)
	}()

	waitRes, err := callControlPlaneWithHandoffRetry(ctx, target, rpcv1.MethodBotOrchCheck, map[string]any{
		"run_id": "r1", "mailbox_handle": "lead", "wait": true, "timeout_ms": int64(5000),
	}, io.Discard)
	if err != nil {
		t.Fatalf("callControlPlaneWithHandoffRetry(wait): %v", err)
	}
	if !strings.Contains(string(waitRes), `"resumed-feedback"`) {
		t.Fatalf("unexpected wait retry result: %s", string(waitRes))
	}
	if lnRec != nil {
		_ = lnRec.Close()
	}
}

func TestBotCollabDiscoveryTrajectoryMessagingAndGuardrails(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	if _, err := bothome.InstallSystemSkills(d.cfg.DataDir); err != nil {
		t.Fatalf("InstallSystemSkills: %v", err)
	}
	skillDirs, _ := resolveBotSkillDirs(d.cfg.DataDir, "", "", false)
	foundCollabSkill := false
	for _, dir := range skillDirs {
		if filepath.Base(dir) == bothome.BotCollabSkillName {
			foundCollabSkill = true
			break
		}
	}
	if !foundCollabSkill {
		t.Fatalf("expected %q in resolveBotSkillDirs, got %v", bothome.BotCollabSkillName, skillDirs)
	}

	var botA, botB rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "alpha", "name": "Alpha Bot", "agent": "codex",
	}, &botA); err != nil {
		t.Fatalf("bot.create(alpha): %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "beta", "name": "Beta Bot", "agent": "codex",
	}, &botB); err != nil {
		t.Fatalf("bot.create(beta): %v", err)
	}

	var alphaHome rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: botA.ID, ChatID: "default", WorkspaceDir: botA.Folder, IsHome: true,
	}, &alphaHome); err != nil {
		t.Fatalf("bot.session.create(alpha default): %v", err)
	}

	tmpRoot := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", tmpRoot)
	repoDir := filepath.Join(tmpRoot, "CollabRepo")
	initDaemonGitFixture(t, repoDir)
	var added rpcv1.ProjectAddResult
	if err := cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{Mode: "existing", Path: repoDir}, &added); err != nil {
		t.Fatalf("project.add: %v", err)
	}
	projSessID := "sess-proj-collab-1"
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            projSessID,
		"workspace_id":  added.MainWorkspace.ID,
		"workspace_dir": added.MainWorkspace.Path,
		"provider_kind": "codex",
		"title":         "Backend Refactor",
	}, nil); err != nil {
		t.Fatalf("chat.session.create(proj): %v", err)
	}

	oldTS := chatjournal.FormatTime(time.Now().UTC().Add(-2 * time.Hour))
	if _, err := d.currentLazyDB().ExecContext(
		ctx, `UPDATE chat_state SET last_activity_at = ? WHERE session_id = ?`, oldTS, alphaHome.SessionID,
	); err != nil {
		t.Fatalf("backdate alpha chat_state: %v", err)
	}
	if _, err := d.currentLazyDB().ExecContext(
		ctx, `UPDATE chat_state SET active_turn_item_id = 'turn-live-1' WHERE session_id = ?`, projSessID,
	); err != nil {
		t.Fatalf("mark project session running: %v", err)
	}

	var rpcBotList rpcv1.BotListResult
	if err := cli.Call(ctx, rpcv1.MethodBotList, nil, &rpcBotList); err != nil {
		t.Fatalf("bot.list: %v", err)
	}
	if len(rpcBotList.Bots) != 2 {
		t.Fatalf("bot.list count = %d, want 2", len(rpcBotList.Bots))
	}
	for _, b := range rpcBotList.Bots {
		if b.DefaultSessionID == "" || b.LastActivityAt == "" || b.IdleSeconds == nil || b.LastActivityAgo == "" {
			t.Fatalf("bot.list missing enriched activity fields: %+v", b)
		}
	}

	var botsRes struct {
		ServerNow string              `json:"server_now"`
		Suspended bool                `json:"suspended"`
		Total     int                 `json:"total"`
		Bots      []botCollabBotEntry `json:"bots"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "bots",
			"params": map[string]any{"include_sessions": true},
		},
	}, &botsRes); err != nil {
		t.Fatalf("bot.collab(bots): %v", err)
	}
	if botsRes.ServerNow == "" || botsRes.Total != 2 || len(botsRes.Bots) != 2 {
		t.Fatalf("unexpected bot.collab(bots): %+v", botsRes)
	}
	for _, b := range botsRes.Bots {
		if len(b.Sessions) == 0 {
			t.Fatalf("expected sessions attached for bot %s when include_sessions=true", b.Slug)
		}
	}

	var botSessRes struct {
		ServerNow string                   `json:"server_now"`
		Total     int                      `json:"total"`
		Sessions  []rpcv1.BotSessionRecord `json:"sessions"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "bot_sessions",
			"params": map[string]any{"bot_id": "ALPHA"},
		},
	}, &botSessRes); err != nil {
		t.Fatalf("bot.collab(bot_sessions): %v", err)
	}
	if botSessRes.Total != 1 || botSessRes.Sessions[0].SessionID != alphaHome.SessionID ||
		botSessRes.Sessions[0].IdleSeconds == nil || *botSessRes.Sessions[0].IdleSeconds < 7000 {
		t.Fatalf("unexpected bot_sessions result: %+v", botSessRes)
	}

	var sessRes struct {
		ServerNow string                   `json:"server_now"`
		Total     int                      `json:"total"`
		Sessions  []enrichedSessionSummary `json:"sessions"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{"action": "sessions"},
	}, &sessRes); err != nil {
		t.Fatalf("bot.collab(sessions): %v", err)
	}
	if sessRes.ServerNow == "" || len(sessRes.Sessions) < 2 {
		t.Fatalf("unexpected bot.collab(sessions): %+v", sessRes)
	}
	if sessRes.Sessions[0].ID != projSessID || !sessRes.Sessions[0].IsRunning ||
		sessRes.Sessions[0].SessionKind != "project" || sessRes.Sessions[0].ProjectName != added.Project.DisplayName {
		t.Fatalf("expected running project session sorted first with project metadata, got %+v", sessRes.Sessions[0])
	}
	foundSelf := false
	for _, s := range sessRes.Sessions {
		if s.ID == alphaHome.SessionID {
			foundSelf = true
			if !s.IsSelf || s.SessionKind != "bot" || s.BotSlug != "alpha" || !s.IsHome {
				t.Fatalf("unexpected self bot session entry: %+v", s)
			}
		}
	}
	if !foundSelf {
		t.Fatalf("caller session %s missing from sessions list", alphaHome.SessionID)
	}

	var projOnlyRes struct {
		Sessions []enrichedSessionSummary `json:"sessions"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "sessions",
			"params": map[string]any{"kind": "project", "running_only": true, "project_id": added.Project.ID},
		},
	}, &projOnlyRes); err != nil {
		t.Fatalf("bot.collab(sessions filtered): %v", err)
	}
	if len(projOnlyRes.Sessions) != 1 || projOnlyRes.Sessions[0].ID != projSessID {
		t.Fatalf("unexpected filtered sessions: %+v", projOnlyRes.Sessions)
	}

	db := d.currentLazyDB()
	nowTS := chatjournal.FormatTime(time.Now().UTC())
	bigOutput := strings.Repeat("日志输出-0123456789-", 400)
	compressedBlob := chatjournal.CompressOutputBlob(bigOutput)
	longMsg := strings.Repeat("中文摘要ABC", 300)
	itemsToInsert := []struct {
		id, kind, role, payload string
		seq                     int64
		blob                    []byte
	}{
		{"it-1", "message", "user", `{"text":"first user prompt"}`, 1, nil},
		{
			"it-2", "tool-call", "tool",
			`{"tool_name":"shell","command":"go test ./...","status":"completed","output":"short preview","output_truncated":true}`,
			2, compressedBlob,
		},
		{"it-3", "diff", "assistant", `{"file_path":"main.go","added":5,"removed":2,"diff_patch":"+line1\n-line2"}`, 3, nil},
		{"it-4", "message", "assistant", fmt.Sprintf(`{"text":%q}`, longMsg), 4, nil},
	}
	for _, it := range itemsToInsert {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO chat_items (
				session_id, epoch, item_id, ordinal, revision, sequence, kind, role,
				lifecycle_state, payload_json, output_blob, created_at, updated_at
			) VALUES (?, 'epoch-1', ?, ?, 1, ?, ?, ?, 'completed', ?, ?, ?, ?)`,
			projSessID, it.id, it.seq, it.seq, it.kind, it.role, it.payload, it.blob, nowTS, nowTS,
		); err != nil {
			t.Fatalf("insert chat_item %s: %v", it.id, err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET last_sequence = 4 WHERE session_id = ?`, projSessID); err != nil {
		t.Fatalf("update last_sequence: %v", err)
	}

	var page1 struct {
		ServerNow          string                  `json:"server_now"`
		View               string                  `json:"view"`
		Session            *enrichedSessionSummary `json:"session"`
		NextBeforeSequence int64                   `json:"next_before_sequence"`
		HasMoreBefore      bool                    `json:"has_more_before"`
		Items              []collabTrajectoryItem  `json:"items"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "read",
			"params": map[string]any{"session_id": projSessID, "limit": 2, "max_item_chars": 50},
		},
	}, &page1); err != nil {
		t.Fatalf("bot.collab(read page1): %v", err)
	}
	if page1.View != "trajectory" || page1.Session == nil || page1.Session.ID != projSessID ||
		!page1.HasMoreBefore || page1.NextBeforeSequence != 3 || len(page1.Items) != 2 {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	lastItem := page1.Items[1]
	if !lastItem.Truncated || lastItem.TotalChars != utf8.RuneCountInString(longMsg) || !utf8.ValidString(lastItem.Text) ||
		utf8.RuneCountInString(lastItem.Text) != 50 {
		t.Fatalf("expected UTF-8 safe rune truncation on it-4, got %+v", lastItem)
	}

	var page2 struct {
		HasMoreBefore bool                   `json:"has_more_before"`
		Items         []collabTrajectoryItem `json:"items"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "read",
			"params": map[string]any{"session_id": projSessID, "before_sequence": page1.NextBeforeSequence, "limit": 10},
		},
	}, &page2); err != nil {
		t.Fatalf("bot.collab(read page2): %v", err)
	}
	if page2.HasMoreBefore || len(page2.Items) != 2 || page2.Items[1].ItemID != "it-2" ||
		!page2.Items[1].HasOutputBlob || page2.Items[1].ToolName != "shell" {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	var diffOnly struct {
		Items []collabTrajectoryItem `json:"items"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "read",
			"params": map[string]any{"session_id": projSessID, "kinds": "diff"},
		},
	}, &diffOnly); err != nil {
		t.Fatalf("bot.collab(read kinds=diff): %v", err)
	}
	if len(diffOnly.Items) != 1 || diffOnly.Items[0].ItemID != "it-3" || diffOnly.Items[0].FilePath != "main.go" {
		t.Fatalf("unexpected kinds=diff items: %+v", diffOnly.Items)
	}

	var itemOut struct {
		Found      bool   `json:"found"`
		Output     string `json:"output"`
		Truncated  bool   `json:"truncated"`
		TotalBytes int    `json:"total_bytes"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "item_output",
			"params": map[string]any{"session_id": projSessID, "item_id": "it-2", "max_bytes": 64},
		},
	}, &itemOut); err != nil {
		t.Fatalf("bot.collab(item_output): %v", err)
	}
	if !itemOut.Found || !itemOut.Truncated || itemOut.TotalBytes != len(bigOutput) ||
		!utf8.ValidString(itemOut.Output) || len(itemOut.Output) > 64 {
		t.Fatalf("unexpected item_output: %+v", itemOut)
	}

	var sendToBeta map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "send",
			"params": map[string]any{"target_bot_id": "BETA", "message": "please review PR 42"},
		},
	}, &sendToBeta); err != nil {
		t.Fatalf("bot.collab(send -> BETA): %v", err)
	}
	betaSessID := firstArgString(sendToBeta, "target_session_id")
	if betaSessID != formatBotSessionIDForControl(botB.ID, "default") || argInt(sendToBeta, "hop") != 1 {
		t.Fatalf("unexpected sendToBeta result: %+v", sendToBeta)
	}

	var betaHistory struct {
		Items []collabTrajectoryItem `json:"items"`
	}
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "read",
			"params": map[string]any{"session_id": betaSessID, "view": "messages"},
		},
	}, &betaHistory); err != nil {
		t.Fatalf("read beta history: %v", err)
	}
	if len(betaHistory.Items) != 1 ||
		!strings.Contains(betaHistory.Items[0].Text, `[NeoWarp message from Bot "Alpha Bot"`) ||
		!strings.Contains(betaHistory.Items[0].Text, "hop=1)]") ||
		betaHistory.Items[0].Sender["reply_to_session_id"] != alphaHome.SessionID {
		t.Fatalf("expected attributed message in beta session, got %+v", betaHistory.Items)
	}

	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET active_turn_item_id = '' WHERE session_id = ?`, projSessID); err != nil {
		t.Fatalf("clear active turn: %v", err)
	}
	var sendToProj map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "send",
			"params": map[string]any{"target_session_id": projSessID, "message": "status check"},
		},
	}, &sendToProj); err != nil {
		t.Fatalf("bot.collab(send -> project session): %v", err)
	}
	if firstArgString(sendToProj, "target_session_id") != projSessID || sendToProj["status"] == "confirmation_required" {
		t.Fatalf("expected direct send to project session without confirmation card, got %+v", sendToProj)
	}

	err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "send",
			"params": map[string]any{"target_session_id": alphaHome.SessionID, "message": "self"},
		},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "send",
			"params": map[string]any{"target_bot_id": "alpha", "message": "self via slug"},
		},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	paused := true
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{BotID: botB.ID, Paused: &paused}, nil); err != nil {
		t.Fatalf("bot.update(pause beta): %v", err)
	}
	for _, args := range []map[string]any{
		{"action": "send", "params": map[string]any{"target_bot_id": botB.ID, "message": "wake?"}},
		{"action": "send", "params": map[string]any{"target_session_id": betaSessID, "message": "wake by sid?"}},
	} {
		err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "bot.collab",
			Preset:    string(controlspec.PresetBot),
			BotID:     botA.ID,
			SessionID: alphaHome.SessionID,
			Arguments: args,
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeOperationConflict)
	}
	unpaused := false
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{BotID: botB.ID, Paused: &unpaused}, nil); err != nil {
		t.Fatalf("bot.update(unpause beta): %v", err)
	}

	relaySteps := []struct {
		fromBot, fromSess, toSess string
		wantHop                   int
	}{
		{botB.ID, betaSessID, alphaHome.SessionID, 2},
		{botA.ID, alphaHome.SessionID, betaSessID, 3},
		{botB.ID, betaSessID, alphaHome.SessionID, 4},
	}
	for _, step := range relaySteps {
		var stepRes map[string]any
		if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "bot.collab",
			Preset:    string(controlspec.PresetBot),
			BotID:     step.fromBot,
			SessionID: step.fromSess,
			Arguments: map[string]any{
				"action": "send",
				"params": map[string]any{"target_session_id": step.toSess, "message": "ping"},
			},
		}, &stepRes); err != nil {
			t.Fatalf("relay hop %d failed: %v", step.wantHop, err)
		}
		if argInt(stepRes, "hop") != step.wantHop {
			t.Fatalf("relay hop = %d, want %d", argInt(stepRes, "hop"), step.wantHop)
		}
	}
	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botA.ID,
		SessionID: alphaHome.SessionID,
		Arguments: map[string]any{
			"action": "send",
			"params": map[string]any{"target_session_id": betaSessID, "message": "hop 5 should break"},
		},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeResourceExhausted)

	var botC rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "gamma", "name": "Gamma Bot", "agent": "codex",
	}, &botC); err != nil {
		t.Fatalf("bot.create(gamma): %v", err)
	}
	var gammaHome rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: botC.ID, ChatID: "default", WorkspaceDir: botC.Folder, IsHome: true,
	}, &gammaHome); err != nil {
		t.Fatalf("bot.session.create(gamma): %v", err)
	}
	for i := 0; i < maxBotRelayPairMessages; i++ {
		if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "bot.collab",
			Preset:    string(controlspec.PresetBot),
			BotID:     botC.ID,
			SessionID: gammaHome.SessionID,
			Arguments: map[string]any{
				"action": "send",
				"params": map[string]any{"target_session_id": projSessID, "message": fmt.Sprintf("burst-%d", i)},
			},
		}, nil); err != nil {
			t.Fatalf("burst send %d failed: %v", i, err)
		}
	}
	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetBot),
		BotID:     botC.ID,
		SessionID: gammaHome.SessionID,
		Arguments: map[string]any{
			"action": "send",
			"params": map[string]any{"target_session_id": projSessID, "message": "burst-overflow"},
		},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeResourceExhausted)

	if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{"plugin_enabled": true}, nil); err != nil {
		t.Fatalf("enable self-control: %v", err)
	}
	err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "bot.collab",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: projSessID,
		Arguments: map[string]any{"action": "sessions"},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	var nonBotCard map[string]any
	if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
		Operation: "chat.send",
		Preset:    string(controlspec.PresetChatAgent),
		SessionID: projSessID,
		ProjectID: added.Project.ID,
		Arguments: map[string]any{"target_session_id": betaSessID, "message": "needs confirm"},
	}, &nonBotCard); err != nil || nonBotCard["status"] != "confirmation_required" {
		t.Fatalf("non-Bot chat.send must still require confirmation, got res=%+v err=%v", nonBotCard, err)
	}

	d.handoffSessions = map[string]struct{}{betaSessID: {}}
	d.handoffDraining.Store(true)
	rel, herr := d.beginHandoffControlOp(controlspec.Operation{Name: "bot.collab", Group: "bot"}, map[string]any{
		"action": "send",
		"params": map[string]any{"target_bot_id": "BETA", "message": "during drain"},
	})
	if herr != nil {
		t.Fatalf("bot.collab send to draining target_bot_id should be allowed: %v", herr)
	}
	rel()
	if _, herr := d.beginHandoffControlOp(controlspec.Operation{Name: "bot.collab", Group: "bot"}, map[string]any{
		"action": "send",
		"params": map[string]any{"target_bot_id": "alpha", "message": "non-draining"},
	}); !isCLIDrainingRPCError(herr) {
		t.Fatalf("bot.collab send to non-draining bot must return draining error, got %v", herr)
	}
	if _, herr := d.beginHandoffControlOp(controlspec.Operation{Name: "bot.collab", Group: "bot"}, map[string]any{
		"action": "sessions",
	}); !isCLIDrainingRPCError(herr) {
		t.Fatalf("bot.collab sessions during drain must return draining error, got %v", herr)
	}
	d.handoffDraining.Store(false)

	target := cliTargetConfig{JSON: true}
	sessMethod, sessPayload, err := buildControlPlaneCall(
		"bot",
		[]string{"session", "list", "--bot", "alpha", "--running-only", "--updated-within-seconds", "120"},
		&target,
		io.Discard,
	)
	if err != nil || sessMethod != rpcv1.MethodBotSessionList {
		t.Fatalf("buildControlPlaneCall(bot session list) = (%q, %v)", sessMethod, err)
	}
	sessMap := sessPayload.(map[string]any)
	if sessMap["bot_id"] != "alpha" || sessMap["running_only"] != true || sessMap["updated_within_seconds"] != int64(120) {
		t.Fatalf("unexpected bot session list payload: %+v", sessMap)
	}

	t.Setenv("NEOWARP_BOT_ID", botA.ID)
	t.Setenv("NEOWARP_SESSION_ID", alphaHome.SessionID)
	collabMethod, collabParams, err := buildControlPlaneCall(
		"bot",
		[]string{"collab", "--action", "send", "--params", `{"target_bot_id":"beta","message":"hi"}`},
		&target,
		io.Discard,
	)
	if err != nil || collabMethod != rpcv1.MethodControlExecute {
		t.Fatalf("buildControlPlaneCall(bot collab) = (%q, %v)", collabMethod, err)
	}
	cp := collabParams.(controlExecuteParams)
	if cp.Operation != "bot.collab" || cp.Preset != string(controlspec.PresetBot) || cp.Arguments["action"] != "send" {
		t.Fatalf("unexpected bot collab controlExecuteParams: %+v", cp)
	}
	cpParams, _ := cp.Arguments["params"].(map[string]any)
	if cpParams["target_bot_id"] != "beta" || cpParams["message"] != "hi" {
		t.Fatalf("unexpected bot collab params: %+v", cp.Arguments)
	}
}
