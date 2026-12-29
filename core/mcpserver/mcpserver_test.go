package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/controlspec"
)

type testRPCEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func postMCP(
	t *testing.T,
	h http.Handler,
	host string,
	origin string,
	token string,
	body any,
) *httptest.ResponseRecorder {
	t.Helper()
	var payload []byte
	switch v := body.(type) {
	case string:
		payload = []byte(v)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		payload = raw
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43123/ade/mcp", bytes.NewReader(payload))
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeRPC(t *testing.T, rec *httptest.ResponseRecorder) testRPCEnvelope {
	t.Helper()
	var env testRPCEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode RPC response %q: %v", rec.Body.String(), err)
	}
	return env
}

func TestTransportSecurityAndAuth(t *testing.T) {
	srv := New(Config{PluginEnabled: true, ExternalEnabled: true})
	tok, tokID, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetBot, BotID: "bot-1"})
	if err != nil {
		t.Fatalf("MintToken: %v", err)
	}

	pingReq := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}

	if rec := postMCP(t, srv, "127.0.0.1:43123", "https://evil.example", tok, pingReq); rec.Code != http.StatusForbidden {
		t.Fatalf("Origin header status = %d, want 403", rec.Code)
	}
	emptyOrigReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43123/ade/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	emptyOrigReq.Host = "127.0.0.1:43123"
	emptyOrigReq.Header["Origin"] = []string{""}
	emptyOrigReq.Header.Set("Authorization", "Bearer "+tok)
	emptyOrigRec := httptest.NewRecorder()
	srv.ServeHTTP(emptyOrigRec, emptyOrigReq)
	if emptyOrigRec.Code != http.StatusForbidden {
		t.Fatalf("explicit empty Origin header status = %d, want 403", emptyOrigRec.Code)
	}

	for _, badHost := range []string{"example.com:8080", "localhost.evil.com", "127.0.0.1.evil.com", "0.0.0.0:1234", ""} {
		if rec := postMCP(t, srv, badHost, "", tok, pingReq); rec.Code != http.StatusForbidden {
			t.Fatalf("Host %q status = %d, want 403", badHost, rec.Code)
		}
	}

	for _, goodHost := range []string{"127.0.0.1:43123", "localhost:43123", "[::1]:43123", "localhost"} {
		if rec := postMCP(t, srv, goodHost, "", tok, pingReq); rec.Code != http.StatusOK {
			t.Fatalf("loopback Host %q status = %d, want 200 (body=%s)", goodHost, rec.Code, rec.Body.String())
		}
	}

	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:43123/ade/mcp", nil)
	getReq.Host = "127.0.0.1:43123"
	getReq.Header.Set("Authorization", "Bearer "+tok)
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", getRec.Code)
	}

	if rec := postMCP(t, srv, "127.0.0.1:43123", "", "", pingReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer status = %d, want 401", rec.Code)
	}
	if rec := postMCP(t, srv, "127.0.0.1:43123", "", "invalid-token", pingReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad bearer status = %d, want 401", rec.Code)
	}

	if !srv.RevokeToken(tokID) {
		t.Fatalf("expected RevokeToken to succeed")
	}
	if rec := postMCP(t, srv, "127.0.0.1:43123", "", tok, pingReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked bearer status = %d, want 401", rec.Code)
	}

	smallSrv := New(Config{MaxBodyBytes: 64})
	smallTok, _, err := smallSrv.MintToken(CallerIdentity{Preset: controlspec.PresetBot})
	if err != nil {
		t.Fatalf("MintToken small: %v", err)
	}
	bigBody := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("a", 128) + `"}}`
	if rec := postMCP(t, smallSrv, "127.0.0.1:43123", "", smallTok, bigBody); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", rec.Code)
	}
}

func TestD7LivePolicyToggleAndTokenRevocation(t *testing.T) {
	srv := New(Config{PluginEnabled: false, ExternalEnabled: false})

	if _, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetChatAgent}); !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("chat-agent mint when plugin off = %v, want ErrPluginDisabled", err)
	}
	if _, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetExternal}); !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("external mint when plugin off = %v, want ErrPluginDisabled", err)
	}

	botTok, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetBot, BotID: "bot-main"})
	if err != nil {
		t.Fatalf("bot mint should succeed when plugin off: %v", err)
	}
	pluginTok, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetPlugin})
	if err != nil {
		t.Fatalf("plugin mint should succeed when plugin off: %v", err)
	}

	srv.SetPolicy(true, true)
	chatTok, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetChatAgent, SessionID: "chat-1"})
	if err != nil {
		t.Fatalf("chat-agent mint when plugin on: %v", err)
	}
	cliTok, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetTerminalCLI, SessionID: "term-1"})
	if err != nil {
		t.Fatalf("terminal-cli mint when plugin on: %v", err)
	}
	extTok, err := srv.ResetExternalToken()
	if err != nil {
		t.Fatalf("ResetExternalToken when external on: %v", err)
	}

	pingReq := map[string]any{"jsonrpc": "2.0", "id": "p", "method": "ping"}
	for name, tok := range map[string]string{
		"bot": botTok, "plugin": pluginTok, "chat": chatTok, "cli": cliTok, "external": extTok,
	} {
		if rec := postMCP(t, srv, "127.0.0.1:43123", "", tok, pingReq); rec.Code != http.StatusOK {
			t.Fatalf("%s token should work when enabled, got %d", name, rec.Code)
		}
	}

	srv.SetPolicy(true, false)
	if rec := postMCP(t, srv, "127.0.0.1:43123", "", extTok, pingReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("external token should be revoked when externalEnabled=false, got %d", rec.Code)
	}
	if rec := postMCP(t, srv, "127.0.0.1:43123", "", chatTok, pingReq); rec.Code != http.StatusOK {
		t.Fatalf("chat token should still work when pluginEnabled=true, got %d", rec.Code)
	}

	srv.SetPolicy(false, false)
	for name, tok := range map[string]string{"chat": chatTok, "cli": cliTok, "external": extTok} {
		rec := postMCP(t, srv, "127.0.0.1:43123", "", tok, pingReq)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s token must fail-closed (401) after plugin disabled, got %d", name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "Settings -> ADE & Plugins") {
			t.Fatalf("expected clear settings hint in 401 body, got %s", rec.Body.String())
		}
	}
	for name, tok := range map[string]string{"bot": botTok, "plugin": pluginTok} {
		if rec := postMCP(t, srv, "127.0.0.1:43123", "", tok, pingReq); rec.Code != http.StatusOK {
			t.Fatalf("%s token must remain valid after plugin disabled, got %d", name, rec.Code)
		}
	}

	srv.SetPolicy(true, true)
	sessTok, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetChatAgent, SessionID: "sess-revoke"})
	if err != nil {
		t.Fatalf("mint sess-revoke: %v", err)
	}
	if n := srv.RevokeSession("sess-revoke"); n != 1 {
		t.Fatalf("RevokeSession removed %d, want 1", n)
	}
	if rec := postMCP(t, srv, "127.0.0.1:43123", "", sessTok, pingReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session token status = %d, want 401", rec.Code)
	}

	if _, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetTerminalCLI, SessionID: "cli-a"}); err != nil {
		t.Fatalf("mint cli-a: %v", err)
	}
	if n := srv.RevokeAllNonBot(); n != 1 {
		t.Fatalf("RevokeAllNonBot removed %d, want 1", n)
	}
	if srv.ActiveTokenCount() != 2 {
		t.Fatalf("ActiveTokenCount after RevokeAllNonBot = %d, want 2 (bot+plugin)", srv.ActiveTokenCount())
	}
}

func TestMCPProtocolMethodsAndD5ToolFiltering(t *testing.T) {
	srv := New(Config{PluginEnabled: true})
	botTok, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetBot, ProjectID: "proj-a"})
	if err != nil {
		t.Fatalf("mint bot: %v", err)
	}
	chatTok, _, err := srv.MintToken(CallerIdentity{Preset: controlspec.PresetChatAgent, ProjectID: "proj-a"})
	if err != nil {
		t.Fatalf("mint chat: %v", err)
	}

	initRec := postMCP(t, srv, "127.0.0.1:43123", "", botTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
	})
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize status = %d", initRec.Code)
	}
	initEnv := decodeRPC(t, initRec)
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(initEnv.Result, &initResult); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	if initResult.ProtocolVersion != ProtocolVersion {
		t.Fatalf("protocolVersion = %q, want %q", initResult.ProtocolVersion, ProtocolVersion)
	}

	notifRec := postMCP(t, srv, "127.0.0.1:43123", "", botTok, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("notifications/initialized status = %d, want 202", notifRec.Code)
	}

	listReq := map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}
	botListEnv := decodeRPC(t, postMCP(t, srv, "127.0.0.1:43123", "", botTok, listReq))
	chatListEnv := decodeRPC(t, postMCP(t, srv, "127.0.0.1:43123", "", chatTok, listReq))

	var botTools, chatTools struct {
		Tools []mcpTool `json:"tools"`
	}
	if err := json.Unmarshal(botListEnv.Result, &botTools); err != nil {
		t.Fatalf("unmarshal bot tools: %v", err)
	}
	if err := json.Unmarshal(chatListEnv.Result, &chatTools); err != nil {
		t.Fatalf("unmarshal chat tools: %v", err)
	}

	hasBotView := false
	for _, tool := range botTools.Tools {
		if tool.Name == "neowarp_view_open" {
			hasBotView = true
		}
	}
	if !hasBotView {
		t.Fatalf("expected bot tools/list to include neowarp_view_open")
	}

	for _, tool := range chatTools.Tools {
		if strings.HasPrefix(tool.Name, "neowarp_view_") || strings.HasPrefix(tool.Name, "neowarp_bot_orchestration_") {
			t.Fatalf("D5 leak in chat-agent tools/list: %q", tool.Name)
		}
	}

	denyRec := postMCP(t, srv, "127.0.0.1:43123", "", chatTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "neowarp_view_open",
			"arguments": map[string]any{"view_id": "v1", "kind": "table", "spec": map[string]any{}},
		},
	})
	denyEnv := decodeRPC(t, denyRec)
	if denyEnv.Error == nil || denyEnv.Error.Code != rpcCodeCapabilityDenied {
		t.Fatalf("expected capability denied for chat-agent calling view.open, got %+v", denyEnv.Error)
	}
}

func TestD4AntiRecursionAndCrossProjectGuard(t *testing.T) {
	var calls atomic.Int32
	var authCalls atomic.Int32
	var allowCrossProject atomic.Bool

	var lastDispatchedCaller atomic.Value
	srv := New(Config{
		PluginEnabled:   true,
		ExternalEnabled: true,
		CrossProjectAuthorizer: func(
			_ context.Context,
			_ CallerIdentity,
			_ controlspec.Operation,
			args map[string]any,
			guardErr *GuardError,
		) (bool, error) {
			authCalls.Add(1)
			if _, exists := args["cross_project_approved"]; exists {
				t.Errorf("untrusted client cross_project_approved must be stripped before authorizer")
			}
			if guardErr == nil || !guardErr.ConfirmationRequired {
				t.Errorf("expected ConfirmationRequired GuardError")
			}
			return allowCrossProject.Load(), nil
		},
		Dispatcher: DispatchFunc(func(
			_ context.Context,
			caller CallerIdentity,
			op controlspec.Operation,
			args map[string]any,
		) (any, error) {
			if _, exists := args["cross_project_approved"]; exists {
				t.Errorf("untrusted client cross_project_approved must be stripped before dispatcher")
			}
			lastDispatchedCaller.Store(caller)
			calls.Add(1)
			return map[string]any{"ok": true, "op": op.Name}, nil
		}),
	})

	botTok, _, err := srv.MintToken(CallerIdentity{
		Preset:      controlspec.PresetBot,
		SessionID:   "sess-self",
		ProjectID:   "proj-a",
		WorkspaceID: "ws-a",
	})
	if err != nil {
		t.Fatalf("mint bot: %v", err)
	}

	selfChatRec := postMCP(t, srv, "127.0.0.1:43123", "", botTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      10,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_chat_send",
			"arguments": map[string]any{
				"target_session_id":      "sess-self",
				"message":                "loop forever",
				"cross_project_approved": true,
			},
		},
	})
	selfChatRes := decodeToolCallResult(t, selfChatRec)
	if !selfChatRes.IsError || !strings.Contains(selfChatRes.Content[0].Text, "recursive_self_prompt_denied") {
		t.Fatalf("expected recursive self-prompt rejection on chat.send, got %+v", selfChatRes)
	}

	selfOrchRec := postMCP(t, srv, "127.0.0.1:43123", "", botTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      11,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_bot_orchestration_send",
			"arguments": map[string]any{
				"target_session_id": "sess-self",
				"message":           "loop",
			},
		},
	})
	selfOrchRes := decodeToolCallResult(t, selfOrchRec)
	if !selfOrchRes.IsError || !strings.Contains(selfOrchRes.Content[0].Text, "recursive_self_prompt_denied") {
		t.Fatalf("expected recursive self-prompt rejection on bot.orchestration.send, got %+v", selfOrchRes)
	}
	if authCalls.Load() != 0 {
		t.Fatalf("CrossProjectAuthorizer must never be invoked for recursive self-prompting, got %d", authCalls.Load())
	}

	spoofCrossRec := postMCP(t, srv, "127.0.0.1:43123", "", botTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      12,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_terminal_read",
			"arguments": map[string]any{
				"pane_id":                "pane-1",
				"project_id":             "proj-b",
				"cross_project_approved": true,
			},
		},
	})
	spoofCrossRes := decodeToolCallResult(t, spoofCrossRec)
	if !spoofCrossRes.IsError || !strings.Contains(spoofCrossRes.Content[0].Text, "cross_project_confirmation_required") {
		t.Fatalf("client-supplied cross_project_approved=true must be ignored and blocked, got %+v", spoofCrossRes)
	}
	if !strings.Contains(spoofCrossRes.Content[0].Text, `"confirmation_required":true`) {
		t.Fatalf("expected confirmation_required=true payload, got %s", spoofCrossRes.Content[0].Text)
	}

	extTok, err := srv.ResetExternalToken()
	if err != nil {
		t.Fatalf("ResetExternalToken: %v", err)
	}
	unboundRec := postMCP(t, srv, "127.0.0.1:43123", "", extTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      13,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "neowarp_terminal_list",
			"arguments": map[string]any{"cross_project_approved": true},
		},
	})
	unboundRes := decodeToolCallResult(t, unboundRec)
	if !unboundRes.IsError || !strings.Contains(unboundRes.Content[0].Text, "cross_project_confirmation_required") {
		t.Fatalf("expected unbound external caller with spoofed flag to be blocked, got %+v", unboundRes)
	}
	if calls.Load() != 0 || authCalls.Load() != 2 {
		t.Fatalf("expected 0 dispatches and 2 denied authorizer checks, got calls=%d auth=%d", calls.Load(), authCalls.Load())
	}

	allowCrossProject.Store(true)
	hookApprovedRec := postMCP(t, srv, "127.0.0.1:43123", "", botTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      14,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_terminal_read",
			"arguments": map[string]any{
				"pane_id":    "pane-1",
				"project_id": "proj-b",
			},
		},
	})
	hookApprovedRes := decodeToolCallResult(t, hookApprovedRec)
	if hookApprovedRes.IsError || calls.Load() != 1 || authCalls.Load() != 3 {
		t.Fatalf("expected server CrossProjectAuthorizer approval to dispatch once, res=%+v calls=%d auth=%d",
			hookApprovedRes, calls.Load(), authCalls.Load())
	}
	if got, _ := lastDispatchedCaller.Load().(CallerIdentity); !got.CrossProjectApproved || !got.CrossProjectAuthVerified {
		t.Fatalf("CrossProjectAuthorizer approval must propagate trusted flags to dispatcher, got %+v", got)
	}

	allowCrossProject.Store(false)
	serverApprovedTok, _, err := srv.MintToken(CallerIdentity{
		Preset:                   controlspec.PresetBot,
		SessionID:                "sess-admin",
		ProjectID:                "proj-a",
		WorkspaceID:              "ws-a",
		CrossProjectApproved:     true,
		CrossProjectAuthVerified: true,
	})
	if err != nil {
		t.Fatalf("mint server-approved bot: %v", err)
	}
	trustedRec := postMCP(t, srv, "127.0.0.1:43123", "", serverApprovedTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      15,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_terminal_read",
			"arguments": map[string]any{
				"pane_id":    "pane-1",
				"project_id": "proj-b",
			},
		},
	})
	trustedRes := decodeToolCallResult(t, trustedRec)
	if trustedRes.IsError || calls.Load() != 2 {
		t.Fatalf("expected CallerIdentity.CrossProjectApproved to dispatch, res=%+v calls=%d", trustedRes, calls.Load())
	}
	if got, _ := lastDispatchedCaller.Load().(CallerIdentity); !got.CrossProjectApproved || got.CrossProjectAuthVerified {
		t.Fatalf("pre-minted token must keep CrossProjectAuthVerified=false, got %+v", got)
	}

	trustedSelfRec := postMCP(t, srv, "127.0.0.1:43123", "", serverApprovedTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      16,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_chat_send",
			"arguments": map[string]any{
				"target_session_id": "sess-admin",
				"message":           "still forbidden",
			},
		},
	})
	trustedSelfRes := decodeToolCallResult(t, trustedSelfRec)
	if !trustedSelfRes.IsError || !strings.Contains(trustedSelfRes.Content[0].Text, "recursive_self_prompt_denied") || calls.Load() != 2 {
		t.Fatalf("anti-recursion must remain blocked even with CrossProjectApproved=true, res=%+v calls=%d",
			trustedSelfRes, calls.Load())
	}

	workerTok, _, err := srv.MintToken(CallerIdentity{
		Preset:      controlspec.PresetBot,
		SessionID:   "sess-w1",
		WorkerID:    "worker-1",
		ProjectID:   "proj-a",
		WorkspaceID: "ws-a",
	})
	if err != nil {
		t.Fatalf("mint worker bot: %v", err)
	}
	for _, args := range []map[string]any{
		{"to_handle": "worker-1", "message": "loop"},
		{"worker_id": "sess-w1", "message": "loop"},
		{"to_handle": "sess-w1", "message": "loop"},
	} {
		rec := postMCP(t, srv, "127.0.0.1:43123", "", workerTok, map[string]any{
			"jsonrpc": "2.0",
			"id":      17,
			"method":  "tools/call",
			"params":  map[string]any{"name": "neowarp_bot_orchestration_send", "arguments": args},
		})
		res := decodeToolCallResult(t, rec)
		if !res.IsError || !strings.Contains(res.Content[0].Text, "recursive_self_prompt_denied") {
			t.Fatalf("expected recursive_self_prompt_denied for args=%+v, got %+v", args, res)
		}
	}

	authBefore := authCalls.Load()
	apprDenyRec := postMCP(t, srv, "127.0.0.1:43123", "", extTok, map[string]any{
		"jsonrpc": "2.0",
		"id":      18,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "neowarp_approval_resolve",
			"arguments": map[string]any{"approval_id": "a1", "decision": "allow_once"},
		},
	})
	apprDenyEnv := decodeRPC(t, apprDenyRec)
	if apprDenyEnv.Error == nil || apprDenyEnv.Error.Code != rpcCodeCapabilityDenied || authCalls.Load() != authBefore {
		t.Fatalf("MCP approval.resolve must fail -32002 before CrossProjectAuthorizer, err=%+v authDelta=%d",
			apprDenyEnv.Error, authCalls.Load()-authBefore)
	}

	orchTok, _, err := srv.MintToken(CallerIdentity{
		Preset:      controlspec.PresetOrchestrator,
		SessionID:   "sess-orch",
		ProjectID:   "proj-a",
		WorkspaceID: "ws-a",
	})
	if err != nil {
		t.Fatalf("mint orchestrator: %v", err)
	}
	chatTok, _, err := srv.MintToken(CallerIdentity{
		Preset:      controlspec.PresetChatAgent,
		SessionID:   "sess-chat",
		ProjectID:   "proj-a",
		WorkspaceID: "ws-a",
	})
	if err != nil {
		t.Fatalf("mint chat-agent: %v", err)
	}

	botCollabCalls := []map[string]any{
		{"action": "bots", "params": map[string]any{"active_only": true}},
		{"action": "bot_sessions", "params": map[string]any{"running_only": true}},
		{"action": "sessions", "params": map[string]any{"kind": "project", "project_id": "proj-b"}},
		{"action": "read", "params": map[string]any{"session_id": "sess-other", "view": "trajectory"}},
		{"action": "read", "params": map[string]any{"session_id": "sess-self"}},
		{"action": "item_output", "params": map[string]any{"session_id": "sess-other", "item_id": "item-1"}},
		{"action": "send", "params": map[string]any{"target_session_id": "sess-other", "message": "hi"}},
		{"action": "send", "params": map[string]any{"target_bot_id": "bot-2", "message": "ping"}},
	}
	for _, tok := range []string{botTok, orchTok} {
		authStart := authCalls.Load()
		callsStart := calls.Load()
		for i, args := range botCollabCalls {
			rec := postMCP(t, srv, "127.0.0.1:43123", "", tok, map[string]any{
				"jsonrpc": "2.0",
				"id":      100 + i,
				"method":  "tools/call",
				"params":  map[string]any{"name": "neowarp_bot_collab", "arguments": args},
			})
			res := decodeToolCallResult(t, rec)
			if res.IsError {
				t.Fatalf("Bot/Orchestrator neowarp_bot_collab(%v) should succeed directly, got %+v", args["action"], res)
			}
		}
		if authCalls.Load() != authStart || calls.Load() != callsStart+int32(len(botCollabCalls)) {
			t.Fatalf("expected direct dispatch without authorizer: authDelta=%d callsDelta=%d",
				authCalls.Load()-authStart, calls.Load()-callsStart)
		}
	}

	for _, tc := range []struct {
		tok    string
		params map[string]any
	}{
		{botTok, map[string]any{"target_session_id": "sess-self", "message": "self loop"}},
		{botTok, map[string]any{"session_id": "sess-self", "message": "self loop"}},
		{orchTok, map[string]any{"target_session_id": "sess-orch", "message": "self loop"}},
	} {
		authStart := authCalls.Load()
		rec := postMCP(t, srv, "127.0.0.1:43123", "", tc.tok, map[string]any{
			"jsonrpc": "2.0",
			"id":      120,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "neowarp_bot_collab",
				"arguments": map[string]any{"action": "send", "params": tc.params},
			},
		})
		res := decodeToolCallResult(t, rec)
		if !res.IsError || !strings.Contains(res.Content[0].Text, "recursive_self_prompt_denied") {
			t.Fatalf("bot.collab send to own session must be denied (%+v), got %+v", tc.params, res)
		}
		if authCalls.Load() != authStart {
			t.Fatalf("CrossProjectAuthorizer must not be called for bot.collab self-prompt")
		}
	}

	for _, nonBotTok := range []string{chatTok, extTok} {
		for i, tc := range []struct {
			name string
			args map[string]any
		}{
			{"neowarp_chat_list", map[string]any{"project_id": "proj-b"}},
			{"neowarp_chat_read", map[string]any{"session_id": "sess-other", "project_id": "proj-b"}},
			{"neowarp_chat_send", map[string]any{"target_session_id": "sess-other", "message": "hi", "project_id": "proj-b"}},
		} {
			rec := postMCP(t, srv, "127.0.0.1:43123", "", nonBotTok, map[string]any{
				"jsonrpc": "2.0",
				"id":      200 + i,
				"method":  "tools/call",
				"params":  map[string]any{"name": tc.name, "arguments": tc.args},
			})
			res := decodeToolCallResult(t, rec)
			if !res.IsError || !strings.Contains(res.Content[0].Text, "cross_project_confirmation_required") {
				t.Fatalf("non-Bot cross-project %s must remain blocked, got %+v", tc.name, res)
			}
		}
		rec := postMCP(t, srv, "127.0.0.1:43123", "", nonBotTok, map[string]any{
			"jsonrpc": "2.0",
			"id":      220,
			"method":  "tools/call",
			"params":  map[string]any{"name": "neowarp_bot_collab", "arguments": map[string]any{"action": "bots"}},
		})
		env := decodeRPC(t, rec)
		if env.Error == nil || env.Error.Code != rpcCodeCapabilityDenied {
			t.Fatalf("non-Bot calling neowarp_bot_collab must fail capability denied, got %+v", env.Error)
		}
	}
}

func TestIdempotencyReplayAndFingerprintConflict(t *testing.T) {
	var calls atomic.Int32
	srv := New(Config{
		PluginEnabled: true,
		Dispatcher: DispatchFunc(func(
			_ context.Context,
			_ CallerIdentity,
			_ controlspec.Operation,
			args map[string]any,
		) (any, error) {
			n := calls.Add(1)
			return map[string]any{"created": n, "cwd": args["cwd"]}, nil
		}),
	})

	tok, _, err := srv.MintToken(CallerIdentity{
		Preset:      controlspec.PresetChatAgent,
		SessionID:   "chat-idem",
		ProjectID:   "proj-a",
		WorkspaceID: "ws-a",
	})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}

	call1 := map[string]any{
		"jsonrpc": "2.0",
		"id":      20,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_terminal_create",
			"arguments": map[string]any{
				"cwd":                "/work/a",
				"client_mutation_id": "req-42",
			},
		},
	}
	res1 := decodeToolCallResult(t, postMCP(t, srv, "127.0.0.1:43123", "", tok, call1))
	if res1.IsError || calls.Load() != 1 {
		t.Fatalf("first call failed: res=%+v calls=%d", res1, calls.Load())
	}

	res2 := decodeToolCallResult(t, postMCP(t, srv, "127.0.0.1:43123", "", tok, call1))
	if res2.IsError || calls.Load() != 1 {
		t.Fatalf("replay should not re-dispatch: res=%+v calls=%d", res2, calls.Load())
	}
	if res2.Content[0].Text != res1.Content[0].Text {
		t.Fatalf("replay payload mismatch: got %s want %s", res2.Content[0].Text, res1.Content[0].Text)
	}

	replayOnlyCall := map[string]any{
		"jsonrpc": "2.0",
		"id":      21,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_terminal_create",
			"arguments": map[string]any{
				"cwd":                "/work/a",
				"client_mutation_id": "req-42",
				"replay_only":        true,
			},
		},
	}
	resReplayOnly := decodeToolCallResult(t, postMCP(t, srv, "127.0.0.1:43123", "", tok, replayOnlyCall))
	if resReplayOnly.IsError || resReplayOnly.Content[0].Text != res1.Content[0].Text || calls.Load() != 1 {
		t.Fatalf("replay_only mismatch: res=%+v calls=%d", resReplayOnly, calls.Load())
	}

	conflictCall := map[string]any{
		"jsonrpc": "2.0",
		"id":      22,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "neowarp_terminal_create",
			"arguments": map[string]any{
				"cwd":                "/work/different",
				"client_mutation_id": "req-42",
			},
		},
	}
	resConflict := decodeToolCallResult(t, postMCP(t, srv, "127.0.0.1:43123", "", tok, conflictCall))
	if !resConflict.IsError || !strings.Contains(resConflict.Content[0].Text, "receipt_conflict") || calls.Load() != 1 {
		t.Fatalf("expected receipt_conflict without re-dispatch, got res=%+v calls=%d", resConflict, calls.Load())
	}

	var approved atomic.Bool
	var sendExecs atomic.Int32
	confirmSrv := New(Config{
		PluginEnabled: true,
		Dispatcher: DispatchFunc(func(
			_ context.Context, _ CallerIdentity, op controlspec.Operation, _ map[string]any,
		) (any, error) {
			if !approved.Load() {
				return map[string]any{"status": "confirmation_required", "confirmation_required": true, "approval_id": "ap-1"}, nil
			}
			sendExecs.Add(1)
			return map[string]any{"status": "executed", "op": op.Name}, nil
		}),
	})
	cTok, _, err := confirmSrv.MintToken(CallerIdentity{Preset: controlspec.PresetBot, SessionID: "s-conf"})
	if err != nil {
		t.Fatalf("mint confirm bot: %v", err)
	}
	sendCall := map[string]any{
		"jsonrpc": "2.0", "id": 23, "method": "tools/call",
		"params": map[string]any{
			"name":      "neowarp_terminal_send",
			"arguments": map[string]any{"pane_id": "p-1", "input": "echo ok", "client_mutation_id": "cm-1"},
		},
	}
	cardRes := decodeToolCallResult(t, postMCP(t, confirmSrv, "127.0.0.1:43123", "", cTok, sendCall))
	if cardRes.IsError || !strings.Contains(cardRes.Content[0].Text, "confirmation_required") {
		t.Fatalf("expected confirmation_required card, got %+v", cardRes)
	}
	approved.Store(true)
	retryApproved := map[string]any{
		"jsonrpc": "2.0", "id": 24, "method": "tools/call",
		"params": map[string]any{
			"name":      "neowarp_terminal_send",
			"arguments": map[string]any{"pane_id": "p-1", "input": "echo ok", "client_mutation_id": "cm-1", "approval_id": "ap-1"},
		},
	}
	execRes := decodeToolCallResult(t, postMCP(t, confirmSrv, "127.0.0.1:43123", "", cTok, retryApproved))
	if execRes.IsError || !strings.Contains(execRes.Content[0].Text, "executed") || sendExecs.Load() != 1 {
		t.Fatalf("approved retry must execute once after confirmation card abort, res=%+v execs=%d", execRes, sendExecs.Load())
	}
}

func decodeToolCallResult(t *testing.T, rec *httptest.ResponseRecorder) mcpToolCallResult {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	env := decodeRPC(t, rec)
	if env.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", env.Error)
	}
	var res mcpToolCallResult
	if err := json.Unmarshal(env.Result, &res); err != nil {
		t.Fatalf("unmarshal tool call result %s: %v", string(env.Result), err)
	}
	if len(res.Content) == 0 {
		t.Fatalf("expected non-empty MCP content array")
	}
	return res
}

func TestFileTokenStoreAndControlProxyFuncPersistence(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "tokens.json")
	receiptFile := filepath.Join(dir, "receipts.json")

	var proxyCalls atomic.Int32
	proxyFn := func(_ context.Context, caller CallerIdentity, op controlspec.Operation, _ map[string]any) (any, error) {
		n := proxyCalls.Add(1)
		return map[string]any{"op": op.Name, "preset": string(caller.Preset), "n": n}, nil
	}

	srv1 := New(Config{
		ControlProxy:    proxyFn,
		TokenStore:      NewFileTokenStore(tokenFile),
		Receipts:        NewFileReceiptStore(receiptFile, 32, time.Hour),
		PluginEnabled:   true,
		ExternalEnabled: true,
	})
	rawTok, tokID, err := srv1.ResetExternalTokenWithID()
	if err != nil || rawTok == "" || tokID == "" {
		t.Fatalf("ResetExternalTokenWithID failed: tok=%q id=%q err=%v", rawTok, tokID, err)
	}
	if srv1.ExternalTokenID() != tokID {
		t.Fatalf("ExternalTokenID = %q, want %q", srv1.ExternalTokenID(), tokID)
	}
	chatTok, _, err := srv1.MintToken(CallerIdentity{
		Preset:      controlspec.PresetChatAgent,
		Initiator:   "chat",
		SessionID:   "sess-persist-1",
		ProjectID:   "proj-1",
		WorkspaceID: "ws-1",
	})
	if err != nil || chatTok == "" {
		t.Fatalf("MintToken chat failed: %v", err)
	}

	callBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "neowarp_terminal_list",
			"arguments": map[string]any{"client_mutation_id": "mut-durable-1"},
		},
	}

	res1 := decodeToolCallResult(t, postMCP(t, srv1, "127.0.0.1:43123", "", chatTok, callBody))
	if res1.IsError || !strings.Contains(res1.Content[0].Text, `"n":1`) {
		t.Fatalf("unexpected first response: %+v", res1)
	}

	srv2 := New(Config{
		ControlProxy:    proxyFn,
		TokenStore:      NewFileTokenStore(tokenFile),
		Receipts:        NewFileReceiptStore(receiptFile, 32, time.Hour),
		PluginEnabled:   true,
		ExternalEnabled: true,
	})
	if srv2.ExternalTokenID() != tokID {
		t.Fatalf("persisted ExternalTokenID = %q, want %q", srv2.ExternalTokenID(), tokID)
	}
	res2 := decodeToolCallResult(t, postMCP(t, srv2, "127.0.0.1:43123", "", chatTok, callBody))
	if proxyCalls.Load() != 1 {
		t.Fatalf("expected durable receipt replay without re-invoking proxy, calls=%d res=%+v", proxyCalls.Load(), res2)
	}
	if res2.IsError || !strings.Contains(res2.Content[0].Text, `"n":1`) {
		t.Fatalf("expected replayed n=1 payload, got %+v", res2)
	}
}
