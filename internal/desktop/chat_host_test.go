package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func TestADEWireStructuredToolsActivePromptContextUsageAndResync(t *testing.T) {
	ctx := context.Background()
	ade, err := NewADEHost(ADEHostConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	sess := ade.OpenChatSession("c-struct", "Structured")
	promptPayload := `{"text":"Allow bash","prompt":{"prompt_id":"prm-1","kind":"approval","status":"pending",` +
		`"risk_level":"L2","title":"Run go test","summary":"Verify package","command_preview":"go test ./...",` +
		`"allow_session":true,"allow_project":true}}`

	ade.applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		Epoch:       "ep-1",
		TurnRunning: true,
		Items: []journal.WireItem{
			{
				ItemID:         "tool-1",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "running",
				ToolName:       "bash",
				RawInput:       json.RawMessage(`{"command":"go test ./...","description":"run tests"}`),
				OutputHead:     "ok internal/desktop/chat",
			},
			{
				ItemID:         "prm-1",
				Kind:           journal.ItemKindApproval,
				Role:           "system",
				TurnItemID:     "turn-1",
				LifecycleState: "pending",
				PayloadJSON:    promptPayload,
			},
			{
				ItemID:         "msg-plain",
				Kind:           journal.ItemKindMessage,
				Role:           "assistant",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				Text:           "Plain text row",
			},
		},
		ContextUsageJSON: `{"input_tokens":30000,"output_tokens":12000,"context_window":100000}`,
	})

	row := sess.Row("tool-1")
	if row == nil || row.Role != chatui.RoleTool || row.Text.Peek() != "" {
		t.Fatalf("expected structured RoleTool row with empty body text, got %+v", row)
	}
	tools := row.Tools.Peek()
	if len(tools) != 1 || tools[0].Name != "bash" || tools[0].Command != "go test ./..." ||
		tools[0].Output != "ok internal/desktop/chat" || tools[0].Status != chatui.ToolStatusRunning {
		t.Fatalf("unexpected ToolBlock: %+v", tools)
	}
	if plain := sess.Row("msg-plain"); plain == nil || plain.Text.Peek() != "Plain text row" {
		t.Fatalf("plain-text row regressed: %+v", plain)
	}

	ap := sess.ActivePrompt.Peek()
	if ap == nil || ap.ID != "prm-1" || !ap.AllowSession || !ap.AllowProject || ap.CommandPreview != "go test ./..." {
		t.Fatalf("unexpected ActivePrompt: %+v", ap)
	}

	usage := sess.ContextUsage.Peek()
	if usage == nil || usage.UsedTokens != 42000 || usage.WindowTokens != 100000 || usage.Percentage != 42 {
		t.Fatalf("unexpected ContextUsage: %+v", usage)
	}

	ade.applyWireEventToChatSession(sess, journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "prm-other",
			Kind:           journal.ItemKindApproval,
			LifecycleState: "answered",
		}},
	})
	if sess.ActivePrompt.Peek() == nil || sess.ActivePrompt.Peek().ID != "prm-1" {
		t.Fatal("settling unrelated prompt ID cleared active prompt")
	}

	ade.applyWireEventToChatSession(sess, journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{
			{
				ItemID:         "tool-1",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "failed",
				ToolName:       "bash",
				RawOutput:      json.RawMessage(`{"error":"exit status 1"}`),
				IsError:        true,
			},
			{
				ItemID:         "prm-1",
				Kind:           journal.ItemKindApproval,
				LifecycleState: "answered",
				PayloadJSON:    `{"prompt":{"prompt_id":"prm-1","status":"answered"}}`,
			},
		},
	})
	if sess.ActivePrompt.Peek() != nil {
		t.Fatal("expected matching settled prompt to clear ActivePrompt")
	}
	doneTools := sess.Row("tool-1").Tools.Peek()
	if len(doneTools) != 1 || doneTools[0].Status != chatui.ToolStatusFailed || doneTools[0].Output != "exit status 1" {
		t.Fatalf("expected failed ToolBlock update, got %+v", doneTools)
	}

	qPayload := `{"text":"Pick mode","prompt":{"prompt_id":"q-hist","kind":"question","status":"pending",` +
		`"title":"Choose mode","questions":[{"id":"mode","prompt":"Mode?","options":[{"id":"fast","label":"Fast"}]}]}}`
	toolPayload := `{"tool_name":"read_file","raw_input":{"file_path":"main.go","line":12},"output":"package main","lifecycle_state":"completed"}`

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "resync-struct"})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"items": []map[string]any{
				{
					"item_id":         "tool-hist",
					"turn_item_id":    "t-hist",
					"kind":            string(journal.ItemKindToolCall),
					"role":            "tool",
					"lifecycle_state": "completed",
					"payload_json":    toolPayload,
				},
				{
					"item_id":         "q-hist",
					"turn_item_id":    "t-hist",
					"kind":            string(journal.ItemKindQuestion),
					"role":            "system",
					"lifecycle_state": "pending",
					"payload_json":    qPayload,
				},
			},
		}, nil
	})
	defer srv.CloseConnections()

	c1, c2 := net.Pipe()
	go func() { _ = srv.ServeConn(ctx, c2) }()
	client := ipc.NewClient(c1, ipc.ClientConfig{})
	defer func() { _ = client.Close() }()

	ade.resyncChatSessionFromHistory("c-struct", sess, client)
	histRow := sess.Row("tool-hist")
	if histRow == nil || len(histRow.Tools.Peek()) != 1 || histRow.Tools.Peek()[0].Path != "main.go" || histRow.Tools.Peek()[0].Line != 12 {
		t.Fatalf("resync structured tool row = %+v", histRow)
	}
	qPrompt := sess.ActivePrompt.Peek()
	if qPrompt == nil || qPrompt.ID != "q-hist" || qPrompt.Kind != "question" || len(qPrompt.Questions) != 1 {
		t.Fatalf("resync ActivePrompt = %+v", qPrompt)
	}
}

func TestShellOnResolvePromptRollbackBotOnlyOpenUIAndConversationRewind(t *testing.T) {
	loadGhosttyForTest(t)

	var (
		mu             sync.Mutex
		resolveCalls   []map[string]any
		rewindCalls    []map[string]any
		failResolve    atomic.Bool
		connectHooks   atomic.Int32
		disconnectHook atomic.Int32
	)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "chat-host-wire-test"})
	srv.Register(rpcv1.MethodChatPromptResolve, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		resolveCalls = append(resolveCalls, p)
		mu.Unlock()
		if failResolve.Load() {
			return nil, errors.New("prompt expired")
		}
		return map[string]any{"prompt_id": p["prompt_id"], "decision": p["decision"]}, nil
	})
	srv.Register(rpcv1.MethodChatSessionRewind, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		rewindCalls = append(rewindCalls, p)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.ADE().SetDaemonLifecycleHooks(
		func(*ipc.Client) { connectHooks.Add(1) },
		func() { disconnectHook.Add(1) },
	)

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Regular Chat")
	sess := sh.ChatSessionForTab(tabID)
	if sess.EnableOpenUI {
		t.Fatal("regular chat session must have EnableOpenUI == false")
	}
	botSess := sh.openConfiguredChatSession("bot-helper-1", "Helper Bot")
	if !botSess.EnableOpenUI {
		t.Fatal("bot chat session must have EnableOpenUI == true")
	}

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-chat-host-wire"}
	client, err := sh.ADE().ConnectDaemon(context.Background(), &ep)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	if connectHooks.Load() == 0 {
		t.Fatal("expected ConnectDaemon to invoke notifyDaemonConnected")
	}

	actions := sh.chatActionsFor(sess, "")
	req := &chatui.PromptRequest{
		ID:           "prm-ok",
		Kind:         "approval",
		Title:        "Run git status",
		AllowSession: true,
		AllowProject: true,
	}
	sess.ActivePrompt.Set(req)
	actions.ResolvePrompt(chatui.PromptResolution{
		RequestID: "prm-ok",
		Decision:  "allow",
		Scope:     chatui.PromptScopeProject,
		Prompt:    req,
	})
	if sess.ActivePrompt.Peek() != nil {
		t.Fatal("expected optimistic ActivePrompt clear")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(resolveCalls) == 1
	}) {
		t.Fatal("timed out waiting for chat.prompt.resolve")
	}
	mu.Lock()
	if resolveCalls[0]["prompt_id"] != "prm-ok" || resolveCalls[0]["decision"] != "approve" || resolveCalls[0]["scope"] != "project" {
		t.Fatalf("unexpected resolve params: %+v", resolveCalls[0])
	}
	mu.Unlock()

	failResolve.Store(true)
	reqFail := &chatui.PromptRequest{ID: "prm-fail", Kind: "approval", Title: "Retry me"}
	sess.ActivePrompt.Set(reqFail)
	actions.ResolvePrompt(chatui.PromptResolution{
		RequestID:       "prm-fail",
		Decision:        "deny",
		DeclineFeedback: "wrong path",
		Prompt:          reqFail,
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sess.ActivePrompt.Peek() == reqFail && strings.Contains(sess.Notice.Peek(), "prompt expired")
	}) {
		t.Fatalf("expected rollback on error: prompt=%+v notice=%q", sess.ActivePrompt.Peek(), sess.Notice.Peek())
	}

	sess.AppendRow(chatui.NewMessageRow("u1", "t1", chatui.RoleUser, "first", false))
	sess.AppendRow(chatui.NewMessageRow("a1", "t1", chatui.RoleAssistant, "reply", false))
	actions.RewindToMessage("u1")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		n := len(rewindCalls)
		mu.Unlock()
		return n == 1 && len(sess.Rows.Peek()) == 1
	}) {
		t.Fatalf("conversation-only rewind did not settle: rows=%d", len(sess.Rows.Peek()))
	}
	mu.Lock()
	if rewindCalls[0]["files"] != false || rewindCalls[0]["restore_files"] != false {
		t.Fatalf("expected conversation-only rewind files=false, got %+v", rewindCalls[0])
	}
	mu.Unlock()

	_ = client.Close()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return disconnectHook.Load() > 0 }) {
		t.Fatal("expected client close to invoke notifyDaemonDisconnected")
	}
}

func TestPostChatUIDefersUnmountedUntilMountWithoutOwnedWrites(t *testing.T) {
	loadGhosttyForTest(t)

	var listCalls atomic.Int32
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "chat-postui-defer-test"})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, _ json.RawMessage) (any, error) {
		listCalls.Add(1)
		return map[string]any{
			"scope_key":     "codex",
			"agent_kind":    "codex",
			"status":        "ready",
			"default_model": "gpt-5.4",
			"models": []map[string]any{
				{"id": "gpt-5.4", "display_name": "GPT-5.4"},
			},
		}, nil
	})
	defer srv.CloseConnections()

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-chat-postui-defer"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tabID := sh.OpenChatTab("Pre-Mount Chat")
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil {
		t.Fatal("expected chat session")
	}
	sh.chatActionsFor(sess, "").RefreshModels("codex", true)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && listCalls.Load() == 0 {
		time.Sleep(2 * time.Millisecond)
	}
	if listCalls.Load() == 0 {
		t.Fatal("expected chat.models.list RPC to complete before Shell.View mount")
	}
	time.Sleep(15 * time.Millisecond)

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return len(sess.Models.Peek()) == 1 && !sess.ModelsLoading.Peek()
	}) {
		t.Fatalf("expected deferred model update flushed on mount: models=%+v loading=%v",
			sess.Models.Peek(), sess.ModelsLoading.Peek())
	}
	assertReactiveClean(t, tt)
}
