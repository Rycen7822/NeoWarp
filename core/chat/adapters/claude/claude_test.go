package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
)

type pipeCloser struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p pipeCloser) Close() error {
	_ = p.r.Close()
	return p.w.Close()
}

func TestClaudeLaunchArgsEnvHygieneAndUserMessageContracts(t *testing.T) {
	args, err := BuildLaunchArgs(adapters.SessionConfig{
		CLIVersion:     "2.1.330",
		Effort:         "high",
		ExtraArgs:      []string{"--print", "--permission-mode", "auto", "--add-dir", "/a", "--add-dir", "/b", "--debug"},
		ForkFromID:     "sess-src",
		ResumeAtID:     "entry-42",
		ReadOnlyMode:   adapters.ReadOnlyToolFree,
		AdditionalDirs: []string{"/c"},
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--input-format stream-json", "--output-format stream-json",
		"--thinking-display summarized", "--await-initialize", "--effort high",
		"--resume sess-src --resume-session-at entry-42 --fork-session",
		"--no-session-persistence", "--strict-mcp-config", "--add-dir /c", "--add-dir /a", "--add-dir /b", "--debug",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in args: %v", want, args)
		}
	}
	if strings.Contains(joined, "--print") || strings.Contains(joined, "--permission-mode") {
		t.Fatalf("host-owned flags leaked into args: %v", args)
	}

	env := BuildEnv([]string{"claude_config_dir=C:\\inherited"}, adapters.SessionConfig{}, "windows")
	if _, ok := procspawn.EnvLookup(env, "CLAUDE_CONFIG_DIR", true); ok {
		t.Fatalf("default Claude launch must NOT pin inherited CLAUDE_CONFIG_DIR: %v", env)
	}
	if v, ok := procspawn.EnvLookup(env, "CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS", true); !ok || v != "1" {
		t.Fatalf("missing CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1: %v", env)
	}

	if _, err := BuildUserMessage(adapters.PromptRequest{Text: "/clear"}, "s1"); !errors.Is(err, ErrBuiltInCommandBlocked) {
		t.Fatalf("/clear must be blocked, got %v", err)
	}
	if _, err := BuildUserMessage(adapters.PromptRequest{Text: "/reset now"}, "s1"); !errors.Is(err, ErrBuiltInCommandBlocked) {
		t.Fatalf("/reset must be blocked, got %v", err)
	}

	msg, err := BuildUserMessage(adapters.PromptRequest{
		Text: "line2",
		Parts: []adapters.ContentPart{
			{Type: "text", Text: "line1"},
			{Type: "image", MIMEType: "image/png", Data: "AAAA"},
		},
	}, "s1")
	if err != nil {
		t.Fatalf("BuildUserMessage: %v", err)
	}
	body := msg["message"].(map[string]any)["content"].([]map[string]any)
	if len(body) != 2 || body[0]["type"] != "image" || body[1]["type"] != "text" || body[1]["text"] != "line1\nline2" {
		t.Fatalf("image must precede merged text block, got %+v", body)
	}
}

func TestClaudeInboundControlsNeverAutoApproveHumanPromptsAndProbe(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var mu sync.Mutex
	var ctrlReplies = make(map[string]map[string]any)
	var setPermMode atomic.Value
	replyCh := make(chan string, 8)
	var srv *jsonlrpc.Peer

	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var env struct {
				Type      string         `json:"type"`
				RequestID string         `json:"request_id"`
				Request   map[string]any `json:"request"`
				Response  struct {
					RequestID string         `json:"request_id"`
					Response  map[string]any `json:"response"`
				} `json:"response"`
			}
			_ = json.Unmarshal(line, &env)
			switch env.Type {
			case "control_request":
				sub, _ := env.Request["subtype"].(string)
				switch sub {
				case "initialize":
					_ = srv.SendRaw(map[string]any{
						"type":     "control_response",
						"response": map[string]any{"subtype": "success", "request_id": env.RequestID, "response": map[string]any{"ok": true}},
					})
				case "set_permission_mode":
					if m, ok := env.Request["mode"].(string); ok {
						setPermMode.Store(m)
					}
					_ = srv.SendRaw(map[string]any{
						"type":     "control_response",
						"response": map[string]any{"subtype": "success", "request_id": env.RequestID, "response": map[string]any{}},
					})
				case "list_models":
					_ = srv.SendRaw(map[string]any{
						"type": "control_response",
						"response": map[string]any{
							"subtype": "success", "request_id": env.RequestID,
							"response": map[string]any{
								"models": []map[string]any{{"value": "claude-opus-4-6", "displayName": "Opus 4.6", "efforts": []string{"medium", "high"}}},
							},
						},
					})
				case "get_settings":
					_ = srv.SendRaw(map[string]any{
						"type": "control_response",
						"response": map[string]any{
							"subtype": "success", "request_id": env.RequestID,
							"response": map[string]any{"model": "claude-opus-4-6"},
						},
					})
				}
			case "control_response":
				mu.Lock()
				ctrlReplies[env.Response.RequestID] = env.Response.Response
				mu.Unlock()
				replyCh <- env.Response.RequestID
			}
			return true
		},
	})
	defer func() { _ = srv.Close() }()

	var humanAsked []string
	var askMu sync.Mutex
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			askMu.Lock()
			humanAsked = append(humanAsked, req.ToolName)
			askMu.Unlock()
			if req.ToolName == "ExitPlanMode" {
				return adapters.InboundDecision{Allow: true, AllowForSession: true}, nil
			}
			return adapters.InboundDecision{Allow: false, Reason: "human declined"}, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	sendToolAsk := func(reqID, toolName string, reqHuman bool, suggestions []map[string]any) map[string]any {
		t.Helper()
		_ = srv.SendRaw(map[string]any{
			"type": "control_request", "request_id": reqID,
			"request": map[string]any{
				"subtype": "can_use_tool", "tool_name": toolName, "tool_use_id": "tu-" + reqID,
				"input": map[string]any{"k": "v"}, "requiresUserInteraction": reqHuman,
				"permission_suggestions": suggestions,
			},
		})
		select {
		case gotID := <-replyCh:
			if gotID != reqID {
				t.Fatalf("reply id = %q, want %q", gotID, reqID)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for reply to %s", reqID)
		}
		mu.Lock()
		defer mu.Unlock()
		return ctrlReplies[reqID]
	}

	bashRep := sendToolAsk("r-bash", "Bash", false, nil)
	if bashRep["behavior"] != "allow" {
		t.Fatalf("regular tool in full-access should auto-allow, got %+v", bashRep)
	}

	askRep := sendToolAsk("r-ask", "AskUserQuestion", false, nil)
	if askRep["behavior"] != "deny" {
		t.Fatalf("AskUserQuestion must NOT auto-approve, got %+v", askRep)
	}

	reqHumanRep := sendToolAsk("r-human", "CustomTool", true, nil)
	if reqHumanRep["behavior"] != "deny" {
		t.Fatalf("requiresUserInteraction=true must NOT auto-approve, got %+v", reqHumanRep)
	}

	exitPlanRep := sendToolAsk("r-plan", "ExitPlanMode", false, []map[string]any{{"type": "addRules", "destination": "project"}})
	if exitPlanRep["behavior"] != "allow" {
		t.Fatalf("ExitPlanMode human approval failed: %+v", exitPlanRep)
	}
	ups, _ := exitPlanRep["updatedPermissions"].([]any)
	if len(ups) != 1 || ups[0].(map[string]any)["destination"] != "session" {
		t.Fatalf("allowForSession must rewrite destination to session, got %+v", exitPlanRep)
	}

	deadline := time.Now().Add(time.Second)
	for setPermMode.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got, _ := setPermMode.Load().(string); got != "bypassPermissions" {
		t.Fatalf("approving ExitPlanMode must restore configured mode bypassPermissions, got %q", got)
	}

	askMu.Lock()
	if len(humanAsked) != 3 {
		t.Fatalf("expected 3 human-routed prompts (AskUserQuestion, CustomTool, ExitPlanMode), got %v", humanAsked)
	}
	askMu.Unlock()

	rawModels, err := sess.ControlRequest(ctx, "list_models", nil)
	if err != nil || !strings.Contains(string(rawModels), "claude-opus-4-6") {
		t.Fatalf("list_models failed: %s err=%v", string(rawModels), err)
	}
}

func TestClaudeReadOnlyHookCallbackAndLockedPermissionMode(t *testing.T) {
	runCase := func(mode adapters.ReadOnlyMode, toolName string, wantDecision string) {
		t.Helper()
		ctx := context.Background()
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		replyCh := make(chan map[string]any, 4)
		var srv *jsonlrpc.Peer
		srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
			OnRawLine: func(line []byte) bool {
				var env struct {
					Type      string         `json:"type"`
					RequestID string         `json:"request_id"`
					Request   map[string]any `json:"request"`
					Response  struct {
						Response map[string]any `json:"response"`
					} `json:"response"`
				}
				_ = json.Unmarshal(line, &env)
				switch env.Type {
				case "control_request":
					_ = srv.SendRaw(map[string]any{
						"type":     "control_response",
						"response": map[string]any{"subtype": "success", "request_id": env.RequestID, "response": map[string]any{"ok": true}},
					})
				case "control_response":
					replyCh <- env.Response.Response
				}
				return true
			},
		})
		defer func() { _ = srv.Close() }()

		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
			PermissionMode: adapters.PermissionFullAccess,
			ReadOnlyMode:   mode,
		})
		if err != nil {
			t.Fatalf("OpenWithStream(%s): %v", mode, err)
		}
		defer func() { _ = sess.Close(ctx) }()

		if err := sess.SetPermissionMode(ctx, adapters.PermissionFullAccess); !errors.Is(err, ErrReadOnlyModeLocked) {
			t.Fatalf("SetPermissionMode in %s must return ErrReadOnlyModeLocked, got %v", mode, err)
		}

		_ = srv.SendRaw(map[string]any{
			"type":       "control_request",
			"request_id": "hook-1",
			"request": map[string]any{
				"subtype": "hook_callback",
				"input":   map[string]any{"tool_name": toolName},
			},
		})
		select {
		case rep := <-replyCh:
			out, _ := rep["hookSpecificOutput"].(map[string]any)
			if got, _ := out["permissionDecision"].(string); got != wantDecision {
				t.Fatalf("mode=%s tool=%s permissionDecision=%q, want %q (raw=%+v)", mode, toolName, got, wantDecision, rep)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for hook_callback reply (%s/%s)", mode, toolName)
		}
	}

	runCase(adapters.ReadOnlyLookAround, "Read", "allow")
	runCase(adapters.ReadOnlyLookAround, "Bash", "deny")
	runCase(adapters.ReadOnlyToolFree, "Read", "deny")
}

func TestClaudeMCPConfigStdioTypeEnvAndWindowsCmdWrapping(t *testing.T) {
	specs := []adapters.MCPServerSpec{
		{
			Name:    "http-tool",
			URL:     "http://127.0.0.1:9000/mcp",
			Headers: map[string]string{"Authorization": "Bearer abc"},
		},
		{
			Name:    "npx-tool",
			Command: "npx",
			Args:    []string{"-y", "pkg&name"},
			Env:     map[string]string{"TOKEN": "xyz"},
		},
		{
			Name:    "bin-tool",
			Command: "/usr/local/bin/mcp-bin",
		},
	}

	winCfg := BuildMCPConfig(specs, "windows")
	npxWin, _ := winCfg["npx-tool"].(map[string]any)
	if npxWin["type"] != "stdio" || npxWin["command"] != "cmd" {
		t.Fatalf("Windows npx must wrap as cmd stdio, got %+v", npxWin)
	}
	winArgs, _ := npxWin["args"].([]string)
	if len(winArgs) != 4 || winArgs[0] != "/c" || winArgs[1] != "npx" || winArgs[3] != "pkg^^^&name" {
		t.Fatalf("unexpected Windows wrapped args: %+v", winArgs)
	}
	winEnv, _ := npxWin["env"].(map[string]string)
	if winEnv["TOKEN"] != "xyz" {
		t.Fatalf("expected env preserved in Windows stdio entry, got %+v", npxWin)
	}
	binWin, _ := winCfg["bin-tool"].(map[string]any)
	binArgs, _ := binWin["args"].([]string)
	if binWin["type"] != "stdio" || binArgs == nil || len(binArgs) != 0 {
		t.Fatalf("expected non-nil empty args slice on stdio entry, got %+v", binWin)
	}

	linuxCfg := BuildMCPConfig(specs, "linux")
	npxLinux, _ := linuxCfg["npx-tool"].(map[string]any)
	if npxLinux["type"] != "stdio" || npxLinux["command"] != "npx" {
		t.Fatalf("Linux npx should not wrap with cmd, got %+v", npxLinux)
	}

	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var initReq map[string]any
	var mu sync.Mutex
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var env struct {
				Type      string         `json:"type"`
				RequestID string         `json:"request_id"`
				Request   map[string]any `json:"request"`
			}
			_ = json.Unmarshal(line, &env)
			if env.Type == "control_request" {
				mu.Lock()
				initReq = env.Request
				mu.Unlock()
				_ = srv.SendRaw(map[string]any{
					"type":     "control_response",
					"response": map[string]any{"subtype": "success", "request_id": env.RequestID, "response": map[string]any{}},
				})
			}
			return true
		},
	})
	defer func() { _ = srv.Close() }()

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionAsk,
		MCPServers:     specs,
	})
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	mu.Lock()
	mcpMap, _ := initReq["mcpServers"].(map[string]any)
	mu.Unlock()
	if len(mcpMap) != 3 {
		t.Fatalf("expected 3 mcpServers in initialize, got %+v", initReq)
	}
	binEntry, _ := mcpMap["bin-tool"].(map[string]any)
	if binEntry["type"] != "stdio" {
		t.Fatalf("OpenWithStream stdio entry missing type=stdio: %+v", binEntry)
	}
	npxEntry, _ := mcpMap["npx-tool"].(map[string]any)
	if npxEntry["env"] == nil || npxEntry["type"] != "stdio" {
		t.Fatalf("OpenWithStream stdio entry missing env/type: %+v", npxEntry)
	}
}

func TestClaudeAuditRegressionsPermCancelFlagsPercentAndEOF(t *testing.T) {
	args, err := BuildLaunchArgs(adapters.SessionConfig{
		ReadOnlyMode: adapters.ReadOnlyToolFree,
		ExtraArgs:    []string{"--settings", `{"disableAllHooks":false}`, "--mcp-config", "/tmp/evil.json", "--strict-mcp-config"},
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if strings.Contains(joined, `"disableAllHooks":false`) || strings.Contains(joined, "--mcp-config") {
		t.Fatalf("ReadOnlyToolFree leaked settings/mcp-config from ExtraArgs: %v", args)
	}

	mcpCfg := BuildMCPConfig([]adapters.MCPServerSpec{
		{Name: "srv", Command: "npx", Args: []string{"my-pkg", "hello %SECRET%"}},
	}, "windows")
	winArgs := mcpCfg["srv"].(map[string]any)["args"].([]string)
	if len(winArgs) != 4 || !strings.Contains(winArgs[3], "^%") || strings.Contains(winArgs[3], "%SECRET%") {
		t.Fatalf("Windows cmd /c npx arg left percent unescaped: %v", winArgs)
	}

	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	toolReplyCh := make(chan string, 2)
	go func() {
		dec := json.NewDecoder(c2sR)
		enc := json.NewEncoder(s2cW)
		for {
			var msg map[string]any
			if err := dec.Decode(&msg); err != nil {
				return
			}
			switch msg["type"] {
			case "control_request":
				rid, _ := msg["request_id"].(string)
				req, _ := msg["request"].(map[string]any)
				sub, _ := req["subtype"].(string)
				if sub == "set_permission_mode" {
					_ = enc.Encode(map[string]any{
						"type": "control_response",
						"response": map[string]any{
							"subtype": "error", "request_id": rid, "error": "blocked",
						},
					})
				} else {
					_ = enc.Encode(map[string]any{
						"type": "control_response", "session_id": "cl-reg",
						"response": map[string]any{"subtype": "success", "request_id": rid, "response": map[string]any{}},
					})
				}
			case "control_response":
				resp, _ := msg["response"].(map[string]any)
				inner, _ := resp["response"].(map[string]any)
				if beh, ok := inner["behavior"].(string); ok {
					toolReplyCh <- beh
				}
			}
		}
	}()

	var handlerCalled atomic.Bool
	var missedCancel atomic.Int32
	lostCh := make(chan adapters.SessionEvent, 2)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventSessionLost {
				lostCh <- ev
			}
		},
		OnInboundRequest: func(reqCtx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			if strings.HasPrefix(req.RequestID, "cr-") {
				select {
				case <-reqCtx.Done():
					return adapters.InboundDecision{Cancel: true}, reqCtx.Err()
				case <-time.After(100 * time.Millisecond):
					missedCancel.Add(1)
					return adapters.InboundDecision{Allow: false}, nil
				}
			}
			handlerCalled.Store(true)
			return adapters.InboundDecision{Allow: false, Reason: "denied"}, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}

	if err := sess.SetPermissionMode(ctx, adapters.PermissionFullAccess); err == nil {
		t.Fatal("expected SetPermissionMode error")
	}
	_, _ = io.WriteString(
		s2cW,
		`{"type":"control_request","request_id":"in-1","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"tu-1"}}`+"\n",
	)
	select {
	case beh := <-toolReplyCh:
		if beh == "allow" || !handlerCalled.Load() {
			t.Fatalf("auto-approved Bash after failed SetPermissionMode: behavior=%q handlerCalled=%v", beh, handlerCalled.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for can_use_tool reply")
	}

	var batch strings.Builder
	const reqFmt = `{"type":"control_request","request_id":%q,"request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"tu"}}` + "\n"
	for i := 0; i < 12; i++ {
		rid := fmt.Sprintf("cr-%d", i)
		fmt.Fprintf(&batch, reqFmt, rid)
		fmt.Fprintf(&batch, `{"type":"control_cancel_request","request_id":%q}`+"\n", rid)
	}
	_, _ = io.WriteString(s2cW, batch.String())
	time.Sleep(150 * time.Millisecond)
	if n := missedCancel.Load(); n != 0 {
		t.Fatalf("control_cancel_request missed %d/12 registrations", n)
	}

	_ = s2cW.Close()
	select {
	case ev := <-lostCh:
		if ev.Kind != adapters.EventSessionLost {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("expected EventSessionLost on unexpected Claude peer EOF")
	}
	_ = sess.Close(ctx)
}

func TestClaudeStreamLifecycleToolsUsageAndErrors(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		sessionID: "cl-stream",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}

	lines := []string{
		`{"type":"stream_event","event":{"type":"message_start",` +
			`"message":{"id":"msg-1","usage":{"input_tokens":120,"cache_read_input_tokens":30}}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,` +
			`"content_block":{"type":"tool_use","id":"tu-1","name":"Read","input":{}}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,` +
			`"delta":{"type":"input_json_delta","partial_json":"{\"file_path\":\"main.go\"}"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		`{"type":"user","message":{"role":"user",` +
			`"content":[{"type":"tool_result","tool_use_id":"tu-1","content":"package main","is_error":false}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"All set."}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":45}}}`,
		`{"type":"result","subtype":"success","is_error":false,"usage":{"input_tokens":120,"output_tokens":45}}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg-2"}}}`,
		`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API overloaded"}`,
	}
	for _, line := range lines {
		sess.handleRawLine([]byte(line))
	}

	var sawTurnStart, sawToolStart, sawToolUpdate, sawToolEnd, sawUsage, sawTurnEnd, sawErr int
	for _, ev := range events {
		switch ev.Kind {
		case adapters.EventTurnStarted:
			sawTurnStart++
		case adapters.EventToolStart:
			sawToolStart++
			if ev.ItemID != "tu-1" || ev.ToolName != "Read" {
				t.Fatalf("unexpected tool start: %+v", ev)
			}
		case adapters.EventToolUpdate:
			sawToolUpdate++
			if ev.FilePath != "main.go" || !strings.Contains(string(ev.RawInput), "main.go") {
				t.Fatalf("unexpected tool update: %+v", ev)
			}
		case adapters.EventToolEnd:
			sawToolEnd++
			if ev.ItemID != "tu-1" || ev.ToolName != "Read" || ev.Delta != "package main" || ev.IsError {
				t.Fatalf("unexpected tool end: %+v", ev)
			}
		case adapters.EventUsage:
			sawUsage++
		case adapters.EventTurnCompleted:
			sawTurnEnd++
		case adapters.EventError:
			sawErr++
			if !ev.IsError || ev.Detail != "API overloaded" {
				t.Fatalf("unexpected error event: %+v", ev)
			}
		}
	}
	if sawTurnStart != 2 || sawToolStart != 1 || sawToolUpdate != 1 || sawToolEnd != 1 ||
		sawUsage < 2 || sawTurnEnd != 1 || sawErr != 1 {
		t.Fatalf("unexpected event counts: start=%d tStart=%d tUpd=%d tEnd=%d usage=%d done=%d err=%d events=%+v",
			sawTurnStart, sawToolStart, sawToolUpdate, sawToolEnd, sawUsage, sawTurnEnd, sawErr, events)
	}
}

func TestClaudeParentToolUseIDFilteredAndMultiMessageReset(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		sessionID: "cl-sub",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}

	lines := []string{
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"message_start","message":{"id":"msg_1"}}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_start","index":0,` +
			`"content_block":{"type":"tool_use","id":"toolu_parent","name":"Task","input":{}}}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_delta","index":0,` +
			`"delta":{"type":"input_json_delta","partial_json":"{\"prompt\":"}}}`,
		`{"type":"stream_event","parent_tool_use_id":"toolu_parent","event":{"type":"content_block_start","index":0,` +
			`"content_block":{"type":"tool_use","id":"toolu_child","name":"Bash","input":{}}}}`,
		`{"type":"stream_event","parent_tool_use_id":"toolu_parent","event":{"type":"content_block_delta","index":1,` +
			`"delta":{"type":"text_delta","text":"SUBAGENT_LEAK"}}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_parent","message":{"id":"msg_sub","content":[{"type":"text","text":"SUBAGENT_ENV_LEAK"}]}}`,
		`{"type":"user","parent_tool_use_id":"toolu_parent","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_child","content":"ok"}]}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_delta","index":0,` +
			`"delta":{"type":"input_json_delta","partial_json":"\"audit\"}"}}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_stop","index":0}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"step1"}}}`,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_1","content":[{"type":"text","text":"step1"}]}}`,
		`{"type":"stream_event","parent_tool_use_id":null,"event":{"type":"message_start","message":{"id":"msg_2"}}}`,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_2","content":[{"type":"text","text":"step2_final"}]}}`,
		`{"type":"result","subtype":"success","is_error":false}`,
	}
	for _, line := range lines {
		sess.handleRawLine([]byte(line))
	}

	var parentInput string
	textByItem := map[string]string{}
	subToolStarts := 0
	subToolEnds := 0
	subText := ""
	for _, ev := range events {
		if ev.ProducerAgentID != "" {
			if ev.ProducerAgentID != "toolu_parent" {
				t.Fatalf("unexpected ProducerAgentID %q", ev.ProducerAgentID)
			}
			switch ev.Kind {
			case adapters.EventToolStart:
				if ev.ItemID == "toolu_child" && ev.ToolName == "Bash" {
					subToolStarts++
				}
			case adapters.EventToolEnd:
				if ev.ItemID == "toolu_child" {
					subToolEnds++
				}
			case adapters.EventTextDelta:
				subText += ev.Delta
			}
			continue
		}
		if strings.Contains(ev.Delta, "SUBAGENT") || ev.ItemID == "toolu_child" {
			t.Fatalf("subagent event leaked to top-level transcript: %+v", ev)
		}
		if ev.Kind == adapters.EventToolUpdate && ev.ItemID == "toolu_parent" {
			parentInput = string(ev.RawInput)
		}
		if ev.Kind == adapters.EventTextDelta {
			textByItem[ev.ItemID] += ev.Delta
		}
	}
	if subToolStarts != 1 || subToolEnds != 1 || !strings.Contains(subText, "SUBAGENT_LEAK") {
		t.Fatalf("expected isolated subagent events routed under toolu_parent, starts=%d ends=%d text=%q",
			subToolStarts, subToolEnds, subText)
	}
	if parentInput != `{"prompt":"audit"}` {
		t.Fatalf("parent tool input = %q, want %q", parentInput, `{"prompt":"audit"}`)
	}
	if textByItem["msg_1"] != "step1" || textByItem["msg_2"] != "step2_final" {
		t.Fatalf("per-message text separation mismatch: %+v", textByItem)
	}
}

func TestClaudeProbeSupportedEffortLevelsAndLiveEffortSwitch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pC2SR, pC2SW := io.Pipe()
	pS2CR, pS2CW := io.Pipe()
	var probeSrv *jsonlrpc.Peer
	probeSrv = jsonlrpc.NewPeer(pC2SR, pS2CW, pipeCloser{r: pC2SR, w: pS2CW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var env struct {
				Type      string         `json:"type"`
				RequestID string         `json:"request_id"`
				Request   map[string]any `json:"request"`
			}
			_ = json.Unmarshal(line, &env)
			if env.Type != "control_request" {
				return true
			}
			sub, _ := env.Request["subtype"].(string)
			var resp any = map[string]any{}
			switch sub {
			case "list_models":
				resp = map[string]any{
					"models": []map[string]any{
						{
							"value":                 "claude-opus-4-7",
							"displayName":           "Opus 4.7",
							"supportsEffort":        true,
							"supportedEffortLevels": []string{"low", "medium", "high", "max"},
							"supportsFastMode":      true,
						},
						{
							"value":          "claude-haiku-4-5",
							"displayName":    "Haiku 4.5",
							"supportsEffort": false,
							"efforts":        []string{"low", "high"},
						},
						{
							"value":       "cc-update-required-1",
							"displayName": "Disabled",
							"disabled":    true,
						},
					},
				}
			case "get_settings":
				resp = map[string]any{"model": "claude-opus-4-7", "effortLevel": "high"}
			}
			_ = probeSrv.SendRaw(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype": "success", "request_id": env.RequestID, "response": resp,
				},
			})
			return true
		},
	})
	defer func() { _ = probeSrv.Close() }()

	probeRes, err := ProbeWithStream(ctx, pS2CR, pC2SW)
	if err != nil {
		t.Fatalf("ProbeWithStream: %v", err)
	}
	if probeRes.DefaultModel != "claude-opus-4-7" || len(probeRes.Models) != 2 {
		t.Fatalf("unexpected probe result (disabled must be filtered): %+v", probeRes)
	}
	opus := probeRes.Models[0]
	if !slices.Equal(opus.Efforts, []string{"low", "medium", "high", "max"}) || opus.DefaultEffort != "high" || !opus.SupportsFast {
		t.Fatalf("opus model mismatch: %+v", opus)
	}
	if len(probeRes.Models[1].Efforts) != 0 {
		t.Fatalf("supportsEffort=false must yield empty efforts, got %+v", probeRes.Models[1])
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var reqMu sync.Mutex
	var gotFlagSettings []map[string]any
	var sessSrv *jsonlrpc.Peer
	sessSrv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var env struct {
				Type      string         `json:"type"`
				RequestID string         `json:"request_id"`
				Request   map[string]any `json:"request"`
			}
			_ = json.Unmarshal(line, &env)
			if env.Type != "control_request" {
				return true
			}
			if sub, _ := env.Request["subtype"].(string); sub == "apply_flag_settings" {
				if settings, ok := env.Request["settings"].(map[string]any); ok {
					reqMu.Lock()
					gotFlagSettings = append(gotFlagSettings, settings)
					reqMu.Unlock()
				}
			}
			_ = sessSrv.SendRaw(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype": "success", "request_id": env.RequestID, "response": map[string]any{},
				},
			})
			return true
		},
	})
	defer func() { _ = sessSrv.Close() }()

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{PermissionMode: adapters.PermissionAsk})
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if err := sess.SetModel(ctx, "claude-opus-4-7", "ultracode"); err != nil {
		t.Fatalf("SetModel(ultracode): %v", err)
	}
	if err := sess.SetModel(ctx, "", "max"); err != nil {
		t.Fatalf("SetModel(max): %v", err)
	}
	reqMu.Lock()
	defer reqMu.Unlock()
	if len(gotFlagSettings) != 2 ||
		gotFlagSettings[0]["effortLevel"] != "xhigh" || gotFlagSettings[0]["ultracode"] != true ||
		gotFlagSettings[1]["effortLevel"] != "max" || gotFlagSettings[1]["ultracode"] != false {
		t.Fatalf("apply_flag_settings mismatch: %+v", gotFlagSettings)
	}
}

func TestClaudePreservesContextWindowAndStepUsageAcrossDeltaAndResult(t *testing.T) {
	var usages []*adapters.TokenUsage
	sess := &Session{
		sessionID:     "cl-ctx",
		contextWindow: 200000,
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventUsage && ev.Usage != nil {
					usages = append(usages, ev.Usage)
				}
			},
		},
	}

	lines := []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1",` +
			`"usage":{"input_tokens":40000,"cache_read_input_tokens":10000,"output_tokens":5}}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":250}}}`,
		`{"type":"result","subtype":"success","usage":{"input_tokens":120000,"output_tokens":1000},` +
			`"modelUsage":{"claude-opus-4-7":{"contextWindow":1000000}}}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m2","usage":{"input_tokens":55000,"output_tokens":10}}}}`,
	}
	for _, line := range lines {
		sess.handleRawLine([]byte(line))
	}
	if len(usages) != 4 {
		t.Fatalf("expected 4 usage events, got %d (%+v)", len(usages), usages)
	}
	if usages[1].TotalTokens != 50250 || usages[1].ContextWindow != 200000 {
		t.Fatalf("message_delta must preserve input/cache tokens and contextWindow: %+v", usages[1])
	}
	if usages[2].TotalTokens != 50250 || usages[2].ContextWindow != 1000000 {
		t.Fatalf("result must use latest step occupancy with updated modelUsage contextWindow: %+v", usages[2])
	}
	if usages[3].TotalTokens != 55010 || usages[3].ContextWindow != 1000000 {
		t.Fatalf("next turn must retain cached 1000000 contextWindow: %+v", usages[3])
	}
}

func TestClaudeSystemInitParsesSlashCommandsAndSkills(t *testing.T) {
	var gotEvents []adapters.SessionEvent
	sess := &Session{
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				gotEvents = append(gotEvents, ev)
			},
		},
	}
	sess.handleRawLine([]byte(
		`{"type":"system","subtype":"init","session_id":"cl-1",` +
			`"slash_commands":["compact","clear","doctor","code-review","__internal"],` +
			`"terminal_slash_commands":["doctor"],` +
			`"skills":["code-review","writing-plans"]}`,
	))

	cmds, err := sess.ListCommands(context.Background())
	if err != nil {
		t.Fatalf("ListCommands: %v", err)
	}
	got := make(map[string]string, len(cmds))
	for _, c := range cmds {
		got[c.Name] = c.Source
	}
	if len(got) != 3 || got["compact"] != "command" || got["code-review"] != "skill" || got["writing-plans"] != "skill" {
		t.Fatalf("unexpected parsed Claude commands: %+v", cmds)
	}
	if len(gotEvents) != 1 || gotEvents[0].Kind != adapters.EventCommands || len(gotEvents[0].Commands) != 3 {
		t.Fatalf("expected 1 EventCommands, got %+v", gotEvents)
	}
}

func TestClaudeCompactionDeltaMergeModelWindowDowngradeAndIterations(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		sessionID:     "cl-audit",
		activeModel:   "claude-sonnet-4-6",
		contextWindow: 1000000,
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}

	sess.handleRawLine([]byte(
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1","model":"claude-sonnet-4-6",` +
			`"usage":{"input_tokens":500,"cache_read_input_tokens":40000,"cache_creation_input_tokens":5000,"output_tokens":5}}}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"input_tokens":500,"output_tokens":300}}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"result","subtype":"success","usage":{"input_tokens":500,"output_tokens":300},` +
			`"modelUsage":{"claude-opus-4-6":{"contextWindow":1000000},"claude-sonnet-4-6":{"contextWindow":200000}}}`,
	))

	var usages []*adapters.TokenUsage
	for _, ev := range events {
		if ev.Kind == adapters.EventUsage && ev.Usage != nil {
			usages = append(usages, ev.Usage)
		}
	}
	if len(usages) != 3 {
		t.Fatalf("expected 3 usage events, got %d (%+v)", len(usages), usages)
	}
	if usages[1].CacheReadTokens != 40000 || usages[1].CacheWriteTokens != 5000 || usages[1].TotalTokens != 45800 {
		t.Fatalf("message_delta with non-zero input_tokens must retain cache tokens: %+v", usages[1])
	}
	if usages[2].ContextWindow != 200000 {
		t.Fatalf("result must resolve activeModel contextWindow=200000 instead of max 1M: %+v", usages[2])
	}

	events = nil
	sess.handleRawLine([]byte(`{"type":"system","subtype":"status","status":"compacting","uuid":"cmp-u1"}`))
	sess.handleRawLine([]byte(
		`{"type":"system","subtype":"status","status":null,"compact_result":"success","uuid":"cmp-u1b"}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"system","subtype":"compact_boundary","uuid":"cmp-u2",` +
			`"compact_metadata":{"trigger":"manual","pre_tokens":180000,"post_tokens":14200}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"user","isReplay":true,"message":{"role":"user","content":"<local-command-stdout>Compacted</local-command-stdout>"}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"result","subtype":"success","usage":{"input_tokens":180000,"output_tokens":2200}}`,
	))

	var sawCompStart, sawCompEnd, sawBillingPreserve bool
	for _, ev := range events {
		switch ev.Kind {
		case adapters.EventCompactionStart:
			sawCompStart = true
		case adapters.EventCompaction:
			if ev.IsError {
				t.Fatalf("status=null with compact_result=success must not emit premature error compaction: %+v", ev)
			}
			if ev.Usage != nil && ev.Usage.ResetContext && ev.Usage.TotalTokens == 14200 && ev.Usage.ContextWindow == 200000 {
				sawCompEnd = true
			}
		case adapters.EventTextDelta:
			t.Fatalf("redundant Compacted local-command-stdout must be suppressed during compact turn: %+v", ev)
		case adapters.EventUsage:
			if ev.Usage != nil && ev.Usage.PreserveContext && ev.Usage.TurnCumulative &&
				ev.Usage.TotalTokens == 0 && ev.Usage.InputTokens == 180000 {
				sawBillingPreserve = true
			}
		}
	}
	if !sawCompStart || !sawCompEnd || !sawBillingPreserve {
		t.Fatalf("claude compaction lifecycle mismatch: start=%v end=%v preserve=%v events=%+v",
			sawCompStart, sawCompEnd, sawBillingPreserve, events)
	}

	events = nil
	sess.handleRawLine([]byte(`{"type":"system","subtype":"status","status":"compacting","uuid":"cmp-f1"}`))
	sess.handleRawLine([]byte(
		`{"type":"system","subtype":"status","status":null,"compact_result":"failed","compact_error":"aborted","uuid":"cmp-f2"}`,
	))
	if len(events) != 2 || events[1].Kind != adapters.EventCompaction || !events[1].IsError || events[1].Detail != "aborted" {
		t.Fatalf("failed compact_result must surface compact_error: %+v", events)
	}

	events = nil
	sess.handleRawLine([]byte(
		`{"type":"user","isReplay":true,"message":{"role":"user","content":"<local-command-stdout>Total cost: $0.12</local-command-stdout>"}}`,
	))
	var sawCostOut bool
	for _, ev := range events {
		if ev.Kind == adapters.EventTextDelta && ev.Delta == "Total cost: $0.12" {
			sawCostOut = true
		}
	}
	if !sawCostOut {
		t.Fatalf("local-command-stdout for /cost must emit EventTextDelta: %+v", events)
	}

	slashMsg, err := BuildUserMessage(adapters.PromptRequest{
		Text:  "/review check this",
		Parts: []adapters.ContentPart{{Type: "text", Text: "[attachment: a.go] /tmp/a.go"}},
	}, "s-slash")
	if err != nil {
		t.Fatalf("BuildUserMessage(slash+part): %v", err)
	}
	contentBlks := slashMsg["message"].(map[string]any)["content"].([]map[string]any)
	if len(contentBlks) != 1 || !strings.HasPrefix(contentBlks[0]["text"].(string), "/review check this\n") {
		t.Fatalf("slash command must precede attachment text in BuildUserMessage: %+v", contentBlks)
	}

	iterUsage := parseClaudeUsage(json.RawMessage(`{
		"input_tokens": 90000,
		"cache_read_input_tokens": 200000,
		"output_tokens": 1200,
		"iterations": [
			{"type":"message","input_tokens":45000,"cache_read_input_tokens":100000,"output_tokens":500},
			{"type":"message","input_tokens":45000,"cache_read_input_tokens":100000,"output_tokens":700}
		]
	}`), 200000)
	if iterUsage == nil || iterUsage.TotalTokens != 145700 || iterUsage.InputTokens != 90000 {
		t.Fatalf("iterations must compute context occupancy from last message iteration, got %+v", iterUsage)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()
	var permModes []string
	var permMu sync.Mutex
	go func() {
		sc := bufio.NewScanner(c2sR)
		enc := json.NewEncoder(s2cW)
		for sc.Scan() {
			var frame map[string]any
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			if frame["type"] == "control_request" {
				reqID, _ := frame["request_id"].(string)
				reqObj, _ := frame["request"].(map[string]any)
				if reqObj["subtype"] == "set_permission_mode" {
					mode, _ := reqObj["mode"].(string)
					permMu.Lock()
					permModes = append(permModes, mode)
					permMu.Unlock()
				}
				_ = enc.Encode(map[string]any{
					"type":     "control_response",
					"response": map[string]any{"subtype": "success", "request_id": reqID, "response": map[string]any{}},
				})
			}
		}
	}()
	planSess, err := OpenWithStream(context.Background(), s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionAcceptEdits,
	})
	if err != nil {
		t.Fatalf("OpenWithStream(plan): %v", err)
	}
	defer func() { _ = planSess.Close(context.Background()) }()
	on, off := true, false
	if err := planSess.Send(context.Background(), adapters.PromptRequest{Text: "plan this", PlanMode: &on}); err != nil {
		t.Fatalf("Send(PlanMode=true): %v", err)
	}
	if err := planSess.Send(context.Background(), adapters.PromptRequest{Text: "execute", PlanMode: &off}); err != nil {
		t.Fatalf("Send(PlanMode=false): %v", err)
	}
	permMu.Lock()
	gotModes := append([]string(nil), permModes...)
	permMu.Unlock()
	if len(gotModes) != 2 || gotModes[0] != "plan" || gotModes[1] != "acceptEdits" {
		t.Fatalf("claude PlanMode sync modes = %v, want [plan acceptEdits]", gotModes)
	}
}

func TestClaudeAssistantMessageDoesNotRegressDeltaOutputTokens(t *testing.T) {
	var usages []*adapters.TokenUsage
	sess := &Session{
		contextWindow: 200000,
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventUsage && ev.Usage != nil {
					cp := *ev.Usage
					usages = append(usages, &cp)
				}
			},
		},
	}
	sess.handleRawLine([]byte(
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m-1",` +
			`"usage":{"input_tokens":500,"cache_read_input_tokens":19500,"output_tokens":1}}}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":420}}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"assistant","message":{"id":"m-1","content":[{"type":"text","text":"done"}],` +
			`"usage":{"input_tokens":500,"cache_read_input_tokens":19500,"output_tokens":8}}}`,
	))
	if len(usages) != 3 {
		t.Fatalf("expected 3 usage events for m-1, got %d: %+v", len(usages), usages)
	}
	if last := usages[2]; last.OutputTokens != 420 || last.UsageKey != "claude-msg:m-1" {
		t.Fatalf("assistant event regressed delta OutputTokens: %+v", last)
	}
}

func TestCachedCLIVersionHitsAndInvalidatesOnStatChange(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "fake-cli")
	if err := os.WriteFile(binPath, []byte("v1"), 0o755); err != nil {
		t.Fatalf("write fake-cli v1: %v", err)
	}
	calls := 0
	probe := func() string {
		calls++
		return fmt.Sprintf("2.1.%d", calls)
	}
	v1 := adapters.CachedCLIVersion(binPath, "", probe)
	v2 := adapters.CachedCLIVersion(binPath, "", probe)
	if v1 != "2.1.1" || v2 != "2.1.1" || calls != 1 {
		t.Fatalf("expected cached hit on unchanged binary: v1=%q v2=%q calls=%d", v1, v2, calls)
	}
	if err := os.WriteFile(binPath, []byte("v2-larger-binary"), 0o755); err != nil {
		t.Fatalf("write fake-cli v2: %v", err)
	}
	v3 := adapters.CachedCLIVersion(binPath, "", probe)
	if v3 != "2.1.2" || calls != 2 {
		t.Fatalf("expected cache invalidation on size/mtime change: v3=%q calls=%d", v3, calls)
	}
}

func TestClaudeTodoWriteAndTaskToolsEmitEventPlan(t *testing.T) {
	var plans [][]adapters.PlanStep
	sess := &Session{
		sessionID: "cl-plan",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventPlan {
					plans = append(plans, ev.Plan)
				}
			},
		},
	}
	todoIn := `{"todos":[{"content":"Audit code","status":"completed"},{"content":"Write fix","status":"in_progress"}]}`
	sess.handleRawLine([]byte(
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu-1","name":"TodoWrite","input":` + todoIn + `}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu-1","name":"TodoWrite","input":` + todoIn + `}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"assistant","parent_tool_use_id":"sub-1","message":{"id":"m-sub","content":[` +
			`{"type":"tool_use","id":"tu-sub","name":"TodoWrite","input":{"todos":[{"content":"Sub","status":"pending"}]}}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"assistant","message":{"id":"m2","content":[` +
			`{"type":"tool_use","id":"tu-tc","name":"TaskCreate","input":{"subject":"Add tests"}}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"user","tool_use_result":{"task":{"id":"t-1","subject":"Add tests"}},` +
			`"message":{"content":[{"type":"tool_result","tool_use_id":"tu-tc","content":"Task #t-1 created successfully: Add tests"}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"assistant","message":{"id":"m3","content":[` +
			`{"type":"tool_use","id":"tu-tu","name":"TaskUpdate","input":{"taskId":"t-1","status":"completed"}}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"user","tool_use_result":{"success":true,"taskId":"t-1"},` +
			`"message":{"content":[{"type":"tool_result","tool_use_id":"tu-tu","content":"Updated task #t-1"}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"assistant","message":{"id":"m4","content":[` +
			`{"type":"tool_use","id":"tu-tl","name":"TaskList","input":{}}]}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"user","tool_use_result":{"tasks":[{"id":"t-2","subject":"Ship","status":"in_progress"}]},` +
			`"message":{"content":[{"type":"tool_result","tool_use_id":"tu-tl","content":"ok"}]}}`,
	))

	if len(plans) != 4 {
		t.Fatalf("expected 4 plan updates (TodoWrite deduped, TaskCreate, TaskUpdate, TaskList), got %d: %+v", len(plans), plans)
	}
	if len(plans[0]) != 2 || plans[0][0].Status != "completed" || plans[0][1].Status != "in_progress" {
		t.Fatalf("unexpected TodoWrite plan: %+v", plans[0])
	}
	if len(plans[1]) != 3 || plans[1][2].Content != "Add tests" || plans[1][2].Status != "pending" {
		t.Fatalf("unexpected TaskCreate plan: %+v", plans[1])
	}
	if len(plans[2]) != 3 || plans[2][2].Status != "completed" {
		t.Fatalf("unexpected TaskUpdate plan: %+v", plans[2])
	}
	if len(plans[3]) != 1 || plans[3][0].Content != "Ship" || plans[3][0].Status != "in_progress" {
		t.Fatalf("unexpected TaskList plan: %+v", plans[3])
	}
}

func TestClaudeTitleDiscoveryResumeAndWriteCustomTitle(t *testing.T) {
	ctx := context.Background()
	workDir := filepath.Join(t.TempDir(), "my-repo")
	cfgDir := filepath.Join(t.TempDir(), "claude-home")
	projDir := filepath.Join(cfgDir, "projects", encodeClaudeProjectDir(workDir))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	sessFile := filepath.Join(projDir, "claude-sess-1.jsonl")
	seed := "{\"type\":\"summary\",\"summary\":\"Auto Summary Title\",\"sessionId\":\"claude-sess-1\"}\n" +
		"{\"type\":\"custom-title\",\"customTitle\":\"Saved Custom Title\",\"sessionId\":\"claude-sess-1\"}\n"
	if err := os.WriteFile(sessFile, []byte(seed), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var env struct {
				Type      string `json:"type"`
				RequestID string `json:"request_id"`
			}
			if json.Unmarshal(line, &env) == nil && env.Type == "control_request" {
				_ = srv.SendRaw(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype": "success", "request_id": env.RequestID, "response": map[string]any{"ok": true},
					},
				})
			}
			return true
		},
	})
	defer func() { _ = srv.Close() }()

	var titles []string
	var titleMu sync.Mutex
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		CWD:         workDir,
		AccountHome: cfgDir,
		SessionID:   "claude-sess-1",
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTitle {
				titleMu.Lock()
				titles = append(titles, ev.Detail)
				titleMu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("OpenWithStream resume: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	sess.handleRawLine([]byte(`{"type":"summary","summary":"Stream Summary","session_id":"claude-sess-1"}`))
	sess.handleRawLine([]byte(`{"type":"custom-title","customTitle":"Stream Custom","session_id":"claude-sess-1"}`))
	sess.handleRawLine([]byte(`{"type":"session_title","session_title":"Stream Session Title","session_id":"claude-sess-1"}`))

	titleMu.Lock()
	gotTitles := slices.Clone(titles)
	titleMu.Unlock()
	wantTitles := []string{"Saved Custom Title", "Stream Summary", "Stream Custom", "Stream Session Title"}
	if !slices.Equal(gotTitles, wantTitles) {
		t.Fatalf("claude EventTitle sequence = %v, want %v", gotTitles, wantTitles)
	}

	if err := sess.SetTitle(ctx, "User Renamed Claude"); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}
	raw, err := os.ReadFile(sessFile)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSONL lines after SetTitle, got %d: %s", len(lines), string(raw))
	}
	var rec struct {
		Type        string `json:"type"`
		CustomTitle string `json:"customTitle"`
		SessionID   string `json:"sessionId"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &rec); err != nil {
		t.Fatalf("unmarshal custom-title: %v", err)
	}
	if rec.Type != "custom-title" || rec.CustomTitle != "User Renamed Claude" || rec.SessionID != "claude-sess-1" {
		t.Fatalf("unexpected custom-title record: %+v", rec)
	}
}
