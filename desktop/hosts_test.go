package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	wscontract "github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/desktop/approvals"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	factoryui "github.com/Rycen7822/NeoWarp/desktop/factory"
	"github.com/Rycen7822/NeoWarp/desktop/files"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/desktop/projects"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo/ui"
)

func TestProjectsHostTabColorClusteringWorkspaceLaunchAndWSLGuard(t *testing.T) {
	ctx := context.Background()
	var launchedSpecs []termcontract.SessionLaunchSpec
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: func(fctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			launchedSpecs = append(launchedSpecs, spec)
			return pipeConnFactory(fctx, spec)
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("cold startup must keep BasicModeClean=true, got %+v", d)
	}
	sh.ToggleSidebar()
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("ToggleSidebar on fresh DataDir must keep BasicModeClean=true, got %+v", d)
	}
	sh.ToggleSidebar()

	projA := rpcv1.Project{
		ID:          "proj-a",
		DisplayName: "NeoWarp",
		Kind:        "git",
		IconKind:    "letters",
		IconValue:   "NW",
		BadgeColor:  "#8b5cf6",
	}
	projB := rpcv1.Project{
		ID:          "proj-b",
		DisplayName: "Docs",
		Kind:        "folder",
		IconKind:    "letters",
		IconValue:   "DO",
		BadgeColor:  "#22c55e",
	}
	wsA := rpcv1.Workspace{
		ID:        "ws-a",
		ProjectID: projA.ID,
		EnvID:     "local",
		Path:      t.TempDir(),
		Branch:    "main",
		IsMain:    true,
	}
	wsB := rpcv1.Workspace{
		ID:        "ws-b",
		ProjectID: projB.ID,
		EnvID:     "wsl:Ubuntu-24.04",
		Path:      "/home/dev/docs",
		IsMain:    true,
	}
	wsSSH := rpcv1.Workspace{
		ID:        "ws-ssh",
		ProjectID: projA.ID,
		EnvID:     "ssh:gpu",
		Path:      "/srv/neowarp",
		Branch:    "main",
		IsMain:    true,
	}
	envLocal := rpcv1.Environment{ID: "local", Kind: "local", Label: "Local Windows"}
	envWSL := rpcv1.Environment{ID: "wsl:Ubuntu-24.04", Kind: "wsl", Label: "Ubuntu-24.04", WSLDistro: "Ubuntu-24.04"}
	envSSH := rpcv1.Environment{
		ID:    "ssh:gpu",
		Kind:  "ssh",
		Label: "gpu",
		SSHConfig: &rpcv1.SSHConfig{
			Host: "10.0.0.8",
			User: "dev",
			Port: 2222,
		},
	}

	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{envLocal, envWSL, envSSH},
		Projects:     []rpcv1.Project{projA, projB},
		Workspaces:   []rpcv1.Workspace{wsA, wsB, wsSSH},
	})

	termTabA, err := sh.OpenTerminalTabForWorkspace(projA, wsA, envLocal, "")
	if err != nil || termTabA == "" {
		t.Fatalf("OpenTerminalTabForWorkspace(local): id=%q err=%v", termTabA, err)
	}
	termTabB, err := sh.OpenTerminalTabForWorkspace(projB, wsB, envWSL, "")
	if err != nil || termTabB == "" {
		t.Fatalf("OpenTerminalTabForWorkspace(wsl): id=%q err=%v", termTabB, err)
	}
	termTabSSH, err := sh.OpenTerminalTabForWorkspace(projA, wsSSH, envSSH, "")
	if err != nil || termTabSSH == "" {
		t.Fatalf("OpenTerminalTabForWorkspace(ssh): id=%q err=%v", termTabSSH, err)
	}
	chatTabA := sh.OpenChatTabForWorkspace(projA, wsA, envLocal, "codex", "gpt-5", "high", "ask")
	if chatTabA == "" {
		t.Fatal("OpenChatTabForWorkspace returned empty tab ID")
	}
	sh.OpenSettings()

	tabs := sh.titleBarTabs()
	if len(tabs) != 6 {
		t.Fatalf("titleBarTabs count = %d, want 6 (%+v)", len(tabs), tabs)
	}
	if tabs[0].GroupID != "" {
		t.Fatalf("expected initial unassigned terminal tab first, got %+v", tabs[0])
	}
	if tabs[1].GroupID != projA.ID || tabs[2].GroupID != projA.ID || tabs[3].GroupID != projA.ID {
		t.Fatalf("expected all 3 proj-a tabs clustered contiguously at [1..3], got %+v", tabs)
	}
	if tabs[1].GroupColor != projA.BadgeColor || tabs[3].GroupLabel != projA.DisplayName {
		t.Fatalf("expected proj-a color/label metadata on clustered tabs, got %+v", tabs[1:4])
	}
	if tabs[4].GroupID != projB.ID || tabs[4].GroupColor != projB.BadgeColor {
		t.Fatalf("expected proj-b tab at index 4, got %+v", tabs[4])
	}
	if tabs[5].GroupID != "" || tabs[5].ID != settingsui.TabID {
		t.Fatalf("expected settings tab last and ungrouped, got %+v", tabs[5])
	}

	if b, ok := sh.chatSessionBinding(chatTabA[len(chatTabPrefix):]); !ok || b.WorkspaceID != wsA.ID || b.EnvID != "local" {
		t.Fatalf("chat session binding = (%+v, %v), want ws-a/local", b, ok)
	}

	if err := sh.SelectTab(termTabB); err != nil {
		t.Fatalf("SelectTab(termTabB): %v", err)
	}
	if got := sh.ProjectsState().ActiveWorkspaceID.Peek(); got != wsB.ID {
		t.Fatalf("ActiveWorkspaceID after SelectTab = %q, want %q", got, wsB.ID)
	}

	if len(launchedSpecs) < 4 {
		t.Fatalf("expected >=4 launched terminal specs, got %d", len(launchedSpecs))
	}
	wslSpec := launchedSpecs[len(launchedSpecs)-2]
	sshSpec := launchedSpecs[len(launchedSpecs)-1]
	if wslSpec.Host != termcontract.HostWSL || wslSpec.WSLDistro != "Ubuntu-24.04" || wslSpec.CWD != "/home/dev/docs" {
		t.Fatalf("unexpected WSL launch spec: %+v", wslSpec)
	}
	if sshSpec.SSH == nil || sshSpec.SSH.Host != "10.0.0.8" || sshSpec.SSH.User != "dev" ||
		sshSpec.SSH.Port != 2222 || sshSpec.SSH.RemoteDir != "/srv/neowarp" {
		t.Fatalf("unexpected SSH launch spec: %+v", sshSpec.SSH)
	}

	refusedPath, err := validatePickedWSLFolder("Ubuntu-24.04", `C:\Users\dev\repo`)
	if !errors.Is(err, projects.ErrWSLWindowsDriveRefused) || refusedPath != `C:\Users\dev\repo` {
		t.Fatalf("validatePickedWSLFolder(C:\\) = (%q, %v), want refused path + ErrWSLWindowsDriveRefused", refusedPath, err)
	}
	gotLinux, err := validatePickedWSLFolder("Ubuntu-24.04", `\\wsl.localhost\Ubuntu-24.04\home\dev\repo`)
	if err != nil || gotLinux != "/home/dev/repo" {
		t.Fatalf("validatePickedWSLFolder(UNC) = (%q, %v), want /home/dev/repo", gotLinux, err)
	}

	clustered := clusterTabsByProject([]kit.TabItem{
		{ID: "u1"},
		{ID: "a1", GroupID: "A"},
		{ID: "b1", GroupID: "B"},
		{ID: "a2", GroupID: "A"},
	})
	if clustered[0].ID != "u1" || clustered[1].ID != "a1" || clustered[2].ID != "a2" || clustered[3].ID != "b1" {
		t.Fatalf("unexpected clusterTabsByProject order: %+v", clustered)
	}

	sh.CloseSettings()
	sh.CloseChatTab(chatTabA)
	tt := ui.NewTester(sh.View, 1360, 820)
	defer tt.Close()
	sh.OpenLeftPane(LeftWorkspace)
	tt.Frame()
	if !tt.HasText("NeoWarp") || !tt.HasText("Docs") {
		t.Fatal("expected unified Workspace sidebar to render loaded projects")
	}
	if err := sh.SetBotsEnabled(true); err != nil {
		t.Fatalf("SetBotsEnabled(true): %v", err)
	}
	tt.Frame()
	botsHeaders := 0
	for _, txt := range tt.Texts() {
		if txt == "Bots" {
			botsHeaders++
		}
	}
	if botsHeaders != 1 {
		t.Fatalf("expected single Bots header in unified sidebar, got %d (texts=%v)", botsHeaders, tt.Texts())
	}
	expandedBotsRect, ok := tt.Find("Bots")
	if !ok {
		t.Fatal("expected expanded Bots label rect")
	}
	sh.tr.SetLocale(i18n.LocaleZhCN)
	if err := tt.Click("Collapse Bots"); err != nil {
		t.Fatalf("Click(Collapse Bots): %v", err)
	}
	tt.Frame()
	if !sh.wb.botsCollapsed.Peek() || !tt.HasText("NeoWarp") {
		t.Fatal("expected Bots collapsed while Projects remain visible")
	}
	if tt.HasText("机器人") || !tt.HasText("Bots") {
		t.Fatalf("collapsed Bots bar should stay Bots (not 机器人), texts=%v", tt.Texts())
	}
	collapsedBotsRect, ok := tt.Find("Bots")
	if !ok {
		t.Fatal("expected collapsed Bots label rect")
	}
	if collapsedBotsRect.X != expandedBotsRect.X {
		t.Fatalf("collapsed Bots label X = %v, want left-aligned %v (same as expanded)", collapsedBotsRect.X, expandedBotsRect.X)
	}
	sh.tr.SetLocale(i18n.LocaleEN)
	if err := tt.Click("Expand Bots"); err != nil {
		t.Fatalf("Click(Expand Bots): %v", err)
	}
	tt.Frame()
	if sh.wb.botsCollapsed.Peek() {
		t.Fatal("expected Bots expanded after clicking Expand Bots")
	}
	if err := tt.Click("Toggle Projects"); err != nil {
		t.Fatalf("Click(Toggle Projects): %v", err)
	}
	tt.Frame()
	if !sh.ProjectsState().SectionCollapsed.Peek() || tt.HasText("Docs") || !tt.HasText("Open Chief of Staff") {
		t.Fatalf("expected collapsed Projects bar with expanded Bots pane, texts=%v", tt.Texts())
	}
	if err := tt.Click("Toggle Projects"); err != nil {
		t.Fatalf("Click(Toggle Projects expand): %v", err)
	}
	tt.Frame()
	if sh.ProjectsState().SectionCollapsed.Peek() || !tt.HasText("Docs") {
		t.Fatalf("expected Projects re-expanded, texts=%v", tt.Texts())
	}
	if err := sh.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional: %v", err)
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true after DeactivateAllOptional, got %+v", d)
	}
}

func waitUntilFrame(tt *ui.Tester, timeout time.Duration, pred func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		tt.Frame()
		if pred() {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	return pred()
}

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

	sess.AppendRow(chatui.NewMessageRow("u0", "t0", chatui.RoleUser, "keep", false))
	sess.AppendRow(chatui.NewMessageRow("u1", "t1", chatui.RoleUser, "first", false))
	sess.AppendRow(chatui.NewMessageRow("a1", "t1", chatui.RoleAssistant, "reply", false))
	sess.Busy.Set(true)
	sess.ActivityLine.Set("Streaming...")
	sess.ActivePrompt.Set(&chatui.PromptRequest{ID: "prm-mid-turn", Kind: "approval", Title: "Mid-turn"})
	sess.QueuePause.Set(chatui.QueuePauseState{Paused: true, Reason: "failed"})
	actions.RewindToMessage("u1")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		n := len(rewindCalls)
		mu.Unlock()
		return n == 1 && len(sess.Rows.Peek()) == 1 && !sess.Busy.Peek()
	}) {
		t.Fatalf("conversation-only rewind did not settle: rows=%d busy=%v",
			len(sess.Rows.Peek()), sess.Busy.Peek())
	}
	if rows := sess.Rows.Peek(); len(rows) != 1 || rows[0].ID != "u0" {
		t.Fatalf("expected rewind to remove target u1 and keep u0, got %+v", rows)
	}
	if sess.Busy.Peek() || sess.ActivityLine.Peek() != "" ||
		sess.ActivePrompt.Peek() != nil || sess.QueuePause.Peek().Paused {
		t.Fatalf("expected mid-turn state cleared on rewind: busy=%v activity=%q prompt=%v pause=%+v",
			sess.Busy.Peek(), sess.ActivityLine.Peek(), sess.ActivePrompt.Peek(), sess.QueuePause.Peek())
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

func TestADEUnifiedMapperTurnSettlementDisconnectAndHydration(t *testing.T) {
	ctx := context.Background()
	ade, err := NewADEHost(ADEHostConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	sess := ade.OpenChatSession("c-map", "Unified")
	createdISO := "2026-12-20T08:15:30Z"
	exitOne := 1
	ade.applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		Epoch:       "ep-1",
		TurnRunning: true,
		PlanJSON:    `[{"title":"Inspect","status":"in_progress"}]`,
		Items: []journal.WireItem{
			{
				ItemID:         "think-1",
				Kind:           journal.ItemKindMessage,
				Role:           "reasoning",
				TurnItemID:     "turn-1",
				LifecycleState: "running",
				Text:           "checking files",
				CreatedAt:      createdISO,
				PayloadJSON:    `{"text":"checking files","durationMs":2400}`,
			},
			{
				ItemID:         "tool-edit",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				ToolName:       "edit_file",
				FilePath:       "internal/desktop/chat_host.go",
				DiffPatch:      "@@ -1 +1 @@\n-a\n+b\n",
				Added:          1,
				Removed:        1,
				CreatedAt:      createdISO,
			},
			{
				ItemID:         "tool-cmd",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "running",
				ToolName:       "run_command",
				RawInput:       json.RawMessage(`{"CommandLine":"go test ./..."}`),
				ExitCode:       &exitOne,
				CreatedAt:      createdISO,
			},
			{
				ItemID:         "asst-1",
				Kind:           journal.ItemKindMessage,
				Role:           "assistant",
				TurnItemID:     "turn-1",
				LifecycleState: "running",
				Text:           "All done",
				CreatedAt:      createdISO,
			},
			{
				ItemID:         "cmp-1",
				Kind:           journal.ItemKindStatus,
				Role:           "system",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"text":"Context compacted","notice":true,"presentation":"compaction"}`,
			},
			{
				ItemID:         "sw-1",
				Kind:           journal.ItemKindStatus,
				Role:           "system",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON: `{"text":"Switched from agy to claude","presentation":"harness-switched",` +
					`"harnessSwitch":{"fromAgent":"agy","toAgent":"claude","toModel":"sonnet"}}`,
			},
		},
	})

	if len(sess.PlanSteps.Peek()) != 1 || sess.PlanSteps.Peek()[0].Title != "Inspect" {
		t.Fatalf("expected PlanSteps populated, got %+v", sess.PlanSteps.Peek())
	}
	if sw := sess.Row("sw-1"); sw == nil || sw.NoticeKind != "switched" || sw.NoticeMeta != "sonnet" {
		t.Fatalf("expected harness-switched notice row, got %+v", sw)
	}
	if cmp := sess.Row("cmp-1"); cmp == nil || cmp.NoticeKind != "compaction" || cmp.Text.Peek() != "" {
		t.Fatalf("expected localized compaction notice row, got %+v", cmp)
	}
	if cmdRow := sess.Row("tool-cmd"); cmdRow == nil || len(cmdRow.Tools.Peek()) != 1 ||
		cmdRow.Tools.Peek()[0].Summary != "go test ./..." {
		t.Fatalf("expected command summary without redundant tool name, got %+v", cmdRow)
	}

	ade.applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		Epoch:       "ep-1",
		TurnRunning: false,
		Items: []journal.WireItem{{
			ItemID:         "turn-1",
			Kind:           journal.ItemKindTurn,
			TurnItemID:     "turn-1",
			LifecycleState: "completed",
			DurationMs:     4500,
			Added:          1,
			Removed:        1,
			PayloadJSON: `{"turnID":"turn-1","durationMs":4500,"outcome":"completed",` +
				`"added":1,"removed":1,"files":["internal/desktop/chat_host.go"]}`,
		}},
	})
	if sess.Busy.Peek() || sess.ActivityLine.Peek() != "" {
		t.Fatalf("turn end must clear Busy and ActivityLine: busy=%v act=%q", sess.Busy.Peek(), sess.ActivityLine.Peek())
	}
	thinkRow := sess.Row("think-1")
	if thinkRow == nil || thinkRow.Streaming.Peek() || thinkRow.DurationMs != 2400 {
		t.Fatalf("expected reasoning row settled with DurationMs=2400, got %+v", thinkRow)
	}
	wantTime, _ := time.Parse(time.RFC3339, createdISO)
	if !thinkRow.CreatedAt.Equal(wantTime.Local()) {
		t.Fatalf("CreatedAt = %v, want %v", thinkRow.CreatedAt, wantTime.Local())
	}
	if !sess.SettledTurns.PeekHas("turn-1") {
		t.Fatal("expected turn-1 in SettledTurns")
	}
	asstRow := sess.Row("asst-1")
	if asstRow == nil || asstRow.TurnSummary == nil || asstRow.TurnSummary.Duration != 4500*time.Millisecond ||
		asstRow.TurnSummary.TotalAdditions != 1 || len(asstRow.TurnSummary.Files) != 1 {
		t.Fatalf("expected TurnSummary attached to assistant anchor, got %+v", asstRow)
	}

	runRow := chatui.NewMessageRow("run-disc", "t2", chatui.RoleTool, "", true)
	runRow.CreatedAt = time.Now().Add(-30 * time.Second)
	runRow.SetTools([]chatui.ToolBlock{{ID: "run-disc", Name: "run_workflow", Status: chatui.ToolStatusRunning}})
	sess.AppendRow(runRow)
	sess.Busy.Set(true)
	ade.settleAllChatSessionsOnDisconnect()
	if sess.Busy.Peek() || runRow.Streaming.Peek() || runRow.Tools.Peek()[0].Status != chatui.ToolStatusInterrupted {
		t.Fatalf("disconnect must settle streaming row & running tool: busy=%v stream=%v tools=%+v",
			sess.Busy.Peek(), runRow.Streaming.Peek(), runRow.Tools.Peek())
	}
	if runRow.CompletedAt.IsZero() || runRow.DurationMs <= 0 {
		t.Fatalf("expected disconnect settle to stamp CompletedAt/DurationMs, got %v / %d", runRow.CompletedAt, runRow.DurationMs)
	}
	ade.applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventSnapshot,
		TurnRunning: true,
		Items: []journal.WireItem{{
			ItemID:         "run-disc",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "t2",
			LifecycleState: "running",
			ToolName:       "run_workflow",
		}},
	})
	if !sess.Busy.Peek() || !runRow.Streaming.Peek() || runRow.Tools.Peek()[0].Status != chatui.ToolStatusRunning {
		t.Fatalf("running snapshot must recover interrupted tool row: busy=%v stream=%v tools=%+v",
			sess.Busy.Peek(), runRow.Streaming.Peek(), runRow.Tools.Peek())
	}
	if !runRow.CompletedAt.IsZero() || runRow.DurationMs != 0 || runRow.Tools.Peek()[0].DurationMs != 0 {
		t.Fatalf("running snapshot must clear stale CompletedAt/DurationMs: completedAt=%v rowDur=%d toolDur=%d",
			runRow.CompletedAt, runRow.DurationMs, runRow.Tools.Peek()[0].DurationMs)
	}
}

func TestChatHostParitySendQueueSteerOptionsAttachmentsPickerAndShortcuts(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	deepDir := filepath.Join(wsDir, "a", "b", "c", "d")
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatalf("mkdir deepDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(deepDir, "deep_target.go"), []byte("package d\n"), 0o600); err != nil {
		t.Fatalf("write deep_target.go: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(wsDir, "node_modules", "pkg"), 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(wsDir, "node_modules", "pkg", "ignored.js"), []byte("x"), 0o600)
	}
	skillDir := filepath.Join(wsDir, ".agents", "skills", "custom-skill")
	if err := os.MkdirAll(skillDir, 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"),
			[]byte("---\nname: custom-skill\ndescription: \"Run custom checks\"\n---\nBody\n"), 0o600)
	}
	botDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(botDir, "bot_only.md"), []byte("# Bot\n"), 0o600); err != nil {
		t.Fatalf("write bot_only.md: %v", err)
	}

	var mu sync.Mutex
	var updateCalls []map[string]any
	var steerCalls []map[string]any
	var sendTexts []string
	var historyLimits []float64
	var failNextSend atomic.Bool
	var queueNextSend atomic.Bool

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "chat-host-parity-test"})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{
			"session":         map[string]any{"id": p.SessionID, "provider_kind": "antigravity"},
			"busy":            false,
			"permission_mode": "auto",
			"model":           "gemini-neon",
			"effort":          "high",
			"plan_mode":       true,
			"plan_steps":      []map[string]any{{"title": "Step 1", "status": "pending"}},
			"queue_pause":     map[string]any{"paused": true, "reason": "stopped"},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionCreate, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		if lim, ok := p["limit"].(float64); ok {
			historyLimits = append(historyLimits, lim)
		}
		mu.Unlock()
		if before, ok := p["before_sequence"].(float64); ok && before > 0 {
			return map[string]any{
				"has_more_before": false,
				"before_sequence": 0,
				"items": []map[string]any{{
					"item_id": "u-old", "kind": "message", "role": "user",
					"lifecycle_state": "completed", "payload_json": `{"text":"older prompt"}`,
					"created_at": "2026-12-19T04:00:00Z",
				}},
			}, nil
		}
		return map[string]any{
			"has_more_before": true,
			"before_sequence": 10,
			"items": []map[string]any{{
				"item_id": "u-new", "kind": "message", "role": "user",
				"lifecycle_state": "completed", "payload_json": `{"text":"latest prompt"}`,
				"created_at": "2026-12-20T04:00:00Z",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"queue_revision": "rev-1", "cards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"prompts": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		updateCalls = append(updateCalls, p)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatQueueSteer, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		steerCalls = append(steerCalls, p)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionSend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sendTexts = append(sendTexts, p.Text)
		mu.Unlock()
		if failNextSend.Swap(false) {
			return nil, errors.New("boom send failed")
		}
		if queueNextSend.Swap(false) {
			return map[string]any{
				"admission":    map[string]any{"outcome": "queued"},
				"turn_running": false,
			}, nil
		}
		return map[string]any{
			"admission":    map[string]any{"outcome": "immediate"},
			"turn_running": true,
		}, nil
	})
	srv.Register(rpcv1.MethodBotGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.BotRecord{
			ID: "bot-1", Slug: "test", Name: "test", Agent: "antigravity",
			Effort: "high", PermissionMode: "auto", Folder: botDir,
		}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	st.BotsEnabled = true
	dataDir := t.TempDir()
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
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

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-chat-host-parity"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Parity Chat")
	sess := sh.ChatSessionForTab(tabID)
	go sh.hydrateChatHistoryAsync(sess)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return !sess.Hydrating.Peek() && sess.Row("u-new") != nil && sess.AgentID.Peek() == "agy"
	}) {
		t.Fatalf("hydration did not complete: hydrating=%v agent=%q rows=%d",
			sess.Hydrating.Peek(), sess.AgentID.Peek(), len(sess.Rows.Peek()))
	}
	if sess.PermissionMode.Peek() != chatui.PermissionAuto || sess.PlanMode.Peek() ||
		len(sess.PlanSteps.Peek()) != 1 || !sess.QueuePause.Peek().Paused {
		t.Fatalf("hydration snapshot state mismatch (agy must not enable PlanMode): perm=%q plan=%v steps=%+v pause=%+v",
			sess.PermissionMode.Peek(), sess.PlanMode.Peek(), sess.PlanSteps.Peek(), sess.QueuePause.Peek())
	}
	mu.Lock()
	if len(historyLimits) == 0 || historyLimits[0] != defaultChatHistoryPageLimit {
		t.Fatalf("initial history limit = %v, want %d", historyLimits, defaultChatHistoryPageLimit)
	}
	mu.Unlock()

	actions := sh.chatActionsFor(sess, "")
	sess.LoadingOlder.Set(true)
	actions.LoadOlderHistory(sess.OlderCursor.Peek(), 50)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return !sess.LoadingOlder.Peek() && sess.Row("u-old") != nil
	}) {
		t.Fatalf("OnLoadOlderHistory did not prepend older row: loading=%v rows=%d",
			sess.LoadingOlder.Peek(), len(sess.Rows.Peek()))
	}

	actions.Send(chatui.SendPayload{
		Text:  "please fix this",
		Mode:  chatui.DeliverySend,
		Reply: &chatui.ReplyTarget{MessageID: "u-new", Author: chatui.RoleAssistant, Excerpt: "prior answer"},
		Quote: &chatui.SelectionQuote{SourcePath: "main.go", LineStart: 10, LineEnd: 12, Text: "x := 1"},
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sendTexts) == 1
	}) {
		t.Fatal("timed out waiting for send with reply+quote")
	}
	mu.Lock()
	if !strings.Contains(sendTexts[0], "prior answer") || !strings.Contains(sendTexts[0], "main.go:L10-L12") {
		t.Fatalf("reply/quote missing from dispatched prompt: %q", sendTexts[0])
	}
	mu.Unlock()

	rowsBeforeQueued := len(sess.Rows.Peek())
	queueNextSend.Store(true)
	actions.Send(chatui.SendPayload{Text: "after stop", Mode: chatui.DeliverySend})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return !sess.Busy.Peek() && sess.ActivityLine.Peek() == "" && len(sess.Rows.Peek()) == rowsBeforeQueued
	}) {
		t.Fatalf("queued send after stop stuck Busy or left ghost row: busy=%v rows=%d want=%d",
			sess.Busy.Peek(), len(sess.Rows.Peek()), rowsBeforeQueued)
	}

	failNextSend.Store(true)
	actions.Send(chatui.SendPayload{
		Text:  "restore me",
		Mode:  chatui.DeliverySend,
		Reply: &chatui.ReplyTarget{MessageID: "u-new", Excerpt: "keep reply"},
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sess.Draft.String() == "restore me" && sess.ReplyTarget.Peek() != nil && len(sess.Rows.Peek()) == rowsBeforeQueued
	}) {
		t.Fatalf("send failure did not restore draft/reply: draft=%q reply=%+v rows=%d",
			sess.Draft.String(), sess.ReplyTarget.Peek(), len(sess.Rows.Peek()))
	}

	actions.SetPermissionMode(chatui.PermissionFullAccess)
	actions.SetPlanMode(false)
	actions.SetModel("agy", "gemini-neon", "low", false)
	actions.SteerQueued("q-1")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(updateCalls) >= 3 && len(steerCalls) == 1
	}) {
		t.Fatalf("expected chat.session.update + chat.queue.steer calls: updates=%d steers=%d",
			len(updateCalls), len(steerCalls))
	}

	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	_ = png.Encode(&pngBuf, img)
	actions.AttachImageBytes("clip.png", "image/png", pngBuf.Bytes())
	atts := sess.Attachments.Peek()
	if len(atts) != 1 || atts[0].Path == "" || atts[0].Thumb == nil || !strings.HasPrefix(atts[0].Path, dataDir) {
		t.Fatalf("OnAttachImageBytes failed to stage under dataDir with thumb: %+v", atts)
	}

	sess.PlanMode.Set(false)
	actions.Send(chatui.SendPayload{Text: "/plan build feature", Mode: chatui.DeliverySend})
	if sess.PlanMode.Peek() {
		t.Fatal("agy must pass /plan through instead of toggling local PlanMode")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sendTexts) >= 2 && sendTexts[len(sendTexts)-1] == "/plan build feature"
	}) {
		t.Fatalf("expected /plan build feature passed verbatim to agy, got sendTexts=%v", sendTexts)
	}

	sess.AgentID.Set("claude")
	actions.Send(chatui.SendPayload{Text: "/plan", Mode: chatui.DeliverySend})
	if !sess.PlanMode.Peek() {
		t.Fatal("expected /plan to toggle PlanMode=true on claude")
	}
	sess.AgentID.Set("agy")
	sess.PlanMode.Set(false)
	var slashItems []chatui.PickerItem
	foundSkillDesc := waitUntilFrame(tt, 2*time.Second, func() bool {
		slashItems = actions.QueryPicker(chatui.PickerSlash, "")
		for _, it := range slashItems {
			if it.Label == "/custom-skill" && it.Detail == "Run custom checks" {
				return true
			}
		}
		return false
	})
	if !foundSkillDesc {
		t.Fatalf("expected /custom-skill with frontmatter description, got %+v", slashItems)
	}

	atItems := scanWorkspaceFilesFullDepth(wsDir)
	foundDeep, foundIgnored := false, false
	for _, it := range atItems {
		if it.Label == "a/b/c/d/deep_target.go" {
			foundDeep = true
		}
		if strings.Contains(it.Label, "node_modules") {
			foundIgnored = true
		}
	}
	if !foundDeep || foundIgnored {
		t.Fatalf("full-depth @ scan: foundDeep=%v foundIgnored=%v", foundDeep, foundIgnored)
	}

	mod := sh.ensureBotsModule()
	mod.State.Bots.Set([]botsui.BotSummary{{ID: "bot-1", Slug: "test", Name: "test", Agent: "antigravity"}})
	botTabID := sh.OpenBotChatTab("bot-1", "s-1", "Bot Chat", true)
	botSess := sh.ChatSessionForTab(botTabID)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.chatSessionWorkspaceDir(botSess) == botDir && botSess.PermissionMode.Peek() == chatui.PermissionAuto
	}) {
		t.Fatalf("bot session did not apply bot folder/config: ws=%q perm=%q",
			sh.chatSessionWorkspaceDir(botSess), botSess.PermissionMode.Peek())
	}

	origTermSize := sh.Settings().TerminalFont.Size
	sh.stepActiveFontSize(1, 5, false)
	if botSess.FontScale.Peek() != 105 || sh.Settings().TerminalFont.Size != origTermSize {
		t.Fatalf("Ctrl+= on active Chat tab must scale chat only: chat=%d term=%v",
			botSess.FontScale.Peek(), sh.Settings().TerminalFont.Size)
	}
	sh.stepActiveFontSize(0, 0, true)
	if botSess.FontScale.Peek() != 100 {
		t.Fatalf("Ctrl+0 must reset active Chat font scale, got %d", botSess.FontScale.Peek())
	}

	assertReactiveClean(t, tt)
}

func TestShellOpenUIBotOnlyIsolationAndPauseReaders(t *testing.T) {
	loadGhosttyForTest(t)

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	regTabID := sh.OpenChatTab("Regular Chat")
	regSess := sh.ChatSessionForTab(regTabID)
	if regSess == nil {
		t.Fatal("regular chat session nil")
	}
	if regSess.EnableOpenUI || regSess.OpenUIToolHandler != nil ||
		regSess.OpenUIHostPaused != nil || regSess.OpenUILivePolicy != nil {
		t.Fatalf("regular chat must remain strictly isolated from live OpenUI: enable=%v handler=%v",
			regSess.EnableOpenUI, regSess.OpenUIToolHandler != nil)
	}
	if regSess.OnCanvasPersistOpen != nil || regSess.OnCanvasPinToBoard != nil || regSess.OnOpenUIPatchFence != nil {
		t.Fatal("regular chat must not wire persisted Canvas callbacks")
	}

	botTabID := sh.OpenBotChatTab("bot-alpha", "main", "Alpha", true)
	botSess := sh.ChatSessionForTab(botTabID)
	if botSess == nil {
		t.Fatal("bot chat session nil")
	}
	if !botSess.EnableOpenUI || botSess.OpenUIToolHandler == nil ||
		botSess.OpenUIHostPaused == nil || botSess.OpenUILivePolicy == nil {
		t.Fatalf("bot session missing live OpenUI wiring: enable=%v handler=%v paused=%v policy=%v",
			botSess.EnableOpenUI, botSess.OpenUIToolHandler != nil,
			botSess.OpenUIHostPaused != nil, botSess.OpenUILivePolicy != nil)
	}
	if botSess.OnCanvasPersistOpen == nil || botSess.OnCanvasUndo == nil ||
		botSess.OnCanvasPinToBoard == nil || botSess.OnCanvasSaveWarehouse == nil ||
		botSess.OnCanvasFromWarehouse == nil || botSess.OnCanvasSelect == nil ||
		botSess.OnOpenUIPatchFence == nil {
		t.Fatal("bot session missing persisted Canvas callbacks")
	}
	if botSess.OpenUIHostPaused.Peek() {
		t.Fatal("active bot chat tab should not be paused")
	}

	sh.OpenSettings()
	if !botSess.OpenUIHostPaused.Peek() {
		t.Fatal("bot session must pause while Settings is visible")
	}
	sh.CloseSettings()
	if botSess.OpenUIHostPaused.Peek() {
		t.Fatal("bot session should resume after closing Settings")
	}

	termTabID := sh.Workspace().ActiveTabID()
	if err := sh.SelectTab(termTabID); err != nil {
		t.Fatalf("SelectTab: %v", err)
	}
	if !botSess.OpenUIHostPaused.Peek() {
		t.Fatal("bot session must pause when Terminal tab is active")
	}

	homePaused := sh.isBotHomePaused()
	if !homePaused.Peek() {
		t.Fatal("bot home must start paused while ModeTerminal")
	}
	sh.OpenBotHomePane("bot-alpha")
	if homePaused.Peek() {
		t.Fatal("bot home must unpause when PaneBotHome is active")
	}
	sh.SetMode(ModeTerminal)
	if !homePaused.Peek() {
		t.Fatal("bot home must pause again after returning to ModeTerminal")
	}
}

func TestShellLiveFileAppendRepaintSettingsPropagationAndCloseCleanup(t *testing.T) {
	loadGhosttyForTest(t)

	logPath := filepath.Join(t.TempDir(), "train.log")
	if err := os.WriteFile(logPath, []byte("step=1 loss=1.5\n"), 0o600); err != nil {
		t.Fatalf("write train.log: %v", err)
	}

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","requests":42}`))
	}))
	defer httpSrv.Close()

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()

	botTabID := sh.OpenBotChatTab("bot-train", "main", "Trainer", true)
	botSess := sh.ChatSessionForTab(botTabID)
	src := "m = Query(\"stream.parse\", {source: \"file\", path: " + strconv.Quote(logPath) +
		", format: \"kv\"}, {latest: {loss: \"init\"}}, 1)\n" +
		"root = Stack([Text(\"Loss: \" + m.latest.loss)])"
	botSess.SyncCanvas(bothome.CanvasRecord{
		ID:           "c-train",
		BotID:        "bot-train",
		SessionID:    botSess.SessionID,
		Title:        "Train Monitor",
		OpenUISource: src,
		Revision:     1,
	}, true)

	if !waitUntilFrame(tt, 3*time.Second, func() bool { return tt.HasText("Loss: 1.5") }) {
		t.Fatalf("Canvas did not render initial file metric, texts=%v", tt.Texts())
	}

	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open train.log append: %v", err)
	}
	_, _ = f.WriteString("step=2 loss=0.425\n")
	_ = f.Close()

	if !waitUntilFrame(tt, 3*time.Second, func() bool { return tt.HasText("Loss: 0.425") }) {
		t.Fatalf("Canvas did not live-repaint appended file metric, texts=%v", tt.Texts())
	}

	settingsHost := shellSettingsHost{Shell: sh}
	settingsHost.SetLiveUIMinRefreshSec(5)
	if got := sh.liveUIPolicySignal().Peek().MinRefreshSeconds; got != 5 {
		t.Fatalf("liveUIPolicy.MinRefreshSeconds = %d, want 5", got)
	}

	toolHandler := sh.openUIToolHandler()
	settingsHost.SetLiveUILoopbackHTTPEnabled(false)
	if _, err := toolHandler(context.Background(), "http.get_local", map[string]any{"url": httpSrv.URL}); err == nil {
		t.Fatal("expected http.get_local to be blocked when LiveUILoopbackHTTPEnabled=false")
	}

	settingsHost.SetLiveUILoopbackHTTPEnabled(true)
	res, err := toolHandler(context.Background(), "http.get_local", map[string]any{"url": httpSrv.URL})
	if err != nil {
		t.Fatalf("expected http.get_local allowed after toggling true, got err=%v", err)
	}
	if m, ok := res.(map[string]any); !ok || m["status"] != "live" {
		t.Fatalf("unexpected http.get_local payload: %#v", res)
	}

	assertReactiveClean(t, tt)

	if err := sh.Close(); err != nil {
		t.Fatalf("Shell.Close: %v", err)
	}
	if _, err := toolHandler(context.Background(), "terminal.list", nil); !errors.Is(err, livestream.ErrRegistryClosed) {
		t.Fatalf("expected ErrRegistryClosed after Shell.Close, got %v", err)
	}
}

func TestDesktopBridgeCanvasSyncPreservesRuntimeAndBoardSyncVisibleOnTerminalTab(t *testing.T) {
	loadGhosttyForTest(t)

	srv, _, _ := setupBridgeTestServer(t)
	var (
		createdCanvasBoardID string
		serverBoards         []bothome.BoardRecord
		serverMu             sync.Mutex
	)
	srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"canvases": []bothome.CanvasSummary{}}, nil
	})
	srv.Register(rpcv1.MethodCanvasCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req CanvasCreateRequest
		_ = json.Unmarshal(raw, &req)
		serverMu.Lock()
		createdCanvasBoardID = req.BoardID
		serverMu.Unlock()
		return map[string]any{
			"id":            "c-from-board",
			"bot_id":        req.BotID,
			"session_id":    req.SessionID,
			"title":         req.Title,
			"board_id":      req.BoardID,
			"openui_source": req.OpenUISource,
			"revision":      1,
		}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		serverMu.Lock()
		list := append([]bothome.BoardRecord(nil), serverBoards...)
		serverMu.Unlock()
		return map[string]any{"boards": list}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []bothome.WarehouseSummary{}}, nil
	})

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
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

	tt := ui.NewTester(sh.View, 1360, 820)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-surface-sync"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return srv.HasDesktop() }) {
		t.Fatal("DesktopBridge did not register")
	}

	mod := sh.ensureBotsModule()
	mod.State.Bots.Set([]botsui.BotSummary{{ID: "bot-1", Slug: "bot-1", Name: "Ops Bot", Agent: "codex"}})
	termTabID := sh.Workspace().ActiveTabID()
	botTabID := sh.OpenBotChatTab("bot-1", "main", "Ops Bot", true)
	botSess := sh.ChatSessionForTab(botTabID)
	tt.Frame()

	rev1Src := `$tag = "initial"
root = Stack([Text("Phase One"), Text("Tag: " + $tag), Button("Mutate State", Action([@Set($tag, "kept-across-patch")]))])`
	var syncRes map[string]any
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       true,
		"bot_id":     "bot-1",
		"session_id": botSess.SessionID,
		"canvas": bothome.CanvasRecord{
			ID:           "c-live",
			BotID:        "bot-1",
			SessionID:    botSess.SessionID,
			Title:        "Live Dashboard",
			OpenUISource: rev1Src,
			Revision:     1,
		},
	}, &syncRes)
	if err != nil || syncRes["synced"] != true {
		t.Fatalf("desktop.canvas.sync rev1 failed: res=%+v err=%v", syncRes, err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("Phase One") && tt.HasText("Tag: initial")
	}) {
		t.Fatalf("Canvas rev1 not rendered, texts=%v", tt.Texts())
	}

	if err := tt.Click("Mutate State"); err != nil {
		t.Fatalf("Click(Mutate State): %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return tt.HasText("Tag: kept-across-patch") }) {
		t.Fatalf("expected mutated $tag in Canvas, texts=%v", tt.Texts())
	}

	rev2Src := `$tag = "initial"
root = Stack([Text("Phase Two"), Text("Tag: " + $tag)])`
	syncRes = nil
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       true,
		"bot_id":     "bot-1",
		"session_id": botSess.SessionID,
		"canvas": bothome.CanvasRecord{
			ID:           "c-live",
			BotID:        "bot-1",
			SessionID:    botSess.SessionID,
			Title:        "Live Dashboard",
			OpenUISource: rev2Src,
			Revision:     2,
		},
	}, &syncRes)
	if err != nil || syncRes["synced"] != true {
		t.Fatalf("desktop.canvas.sync rev2 failed: res=%+v err=%v", syncRes, err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("Phase Two") && tt.HasText("Tag: kept-across-patch")
	}) {
		t.Fatalf("Canvas patch did not preserve $tag runtime state: texts=%v", tt.Texts())
	}

	if err := sh.SelectTab(termTabID); err != nil {
		t.Fatalf("SelectTab(terminal): %v", err)
	}
	tt.Frame()
	if !botSess.OpenUIHostPaused.Peek() {
		t.Fatal("Bot session must pause when Terminal tab is active")
	}

	pushedBoards := []bothome.BoardRecord{{
		ID:           "b-gpu",
		Title:        "GPU Monitor",
		BotID:        "bot-1",
		OpenUISource: `root = Stack([Text("GPU Util 98%")])`,
		Revision:     1,
	}}
	serverMu.Lock()
	serverBoards = pushedBoards
	serverMu.Unlock()

	var boardRes map[string]any
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopBoardSync, map[string]any{
		"boards": pushedBoards,
	}, &boardRes)
	if err != nil || boardRes["count"] != float64(1) {
		t.Fatalf("desktop.board.sync failed: res=%+v err=%v", boardRes, err)
	}
	tt.Frame()
	if !tt.HasText("1") {
		t.Fatalf("expected TitleBar Board badge count 1, texts=%v", tt.Texts())
	}

	if err := tt.Click(sh.T(i18n.KeyBoardToggle)); err != nil {
		t.Fatalf("Click(Board toggle): %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("GPU Monitor")
	}) {
		t.Fatalf("Right Board Gallery not visible while Terminal tab is active, texts=%v", tt.Texts())
	}
	if err := tt.Click("GPU Monitor"); err != nil {
		t.Fatalf("Click(GPU Monitor gallery card): %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("GPU Monitor") && tt.HasText("GPU Util 98%")
	}) {
		t.Fatalf("Right Board Detail not visible after clicking gallery card, texts=%v", tt.Texts())
	}
	if !sh.Settings().Layout.RightBoardOpen {
		t.Fatal("expected RightBoardOpen persisted in Settings.Layout")
	}

	if err := tt.Click(sh.T(i18n.KeyBoardEditInCanvas)); err != nil {
		t.Fatalf("Click(Edit in Canvas): %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.ActiveChatTabID() == botTabID &&
			botSess.CanvasOpen.Peek() &&
			botSess.CanvasBoardID.Peek() == "b-gpu" &&
			botSess.CanvasID.Peek() == "c-from-board"
	}) {
		t.Fatalf("Edit in Canvas did not switch to bot tab & link board: active=%q boardID=%q canvasID=%q",
			sh.ActiveChatTabID(), botSess.CanvasBoardID.Peek(), botSess.CanvasID.Peek())
	}
	serverMu.Lock()
	gotCreatedBoardID := createdCanvasBoardID
	serverMu.Unlock()
	if gotCreatedBoardID != "b-gpu" {
		t.Fatalf("CreateCanvas BoardID = %q, want b-gpu", gotCreatedBoardID)
	}

	assertReactiveClean(t, tt)
}

func TestDesktopCanvasSyncCrossBotIsolationOpenFalseAndDeletedID(t *testing.T) {
	loadGhosttyForTest(t)

	srv, _, _ := setupBridgeTestServer(t)
	srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"canvases": []bothome.CanvasSummary{}}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []bothome.BoardRecord{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []bothome.WarehouseSummary{}}, nil
	})

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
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

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-cross-bot-iso"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return srv.HasDesktop() }) {
		t.Fatal("DesktopBridge did not register")
	}

	regTabID := sh.OpenChatTab("Regular")
	regSess := sh.ChatSessionForTab(regTabID)
	botATabID := sh.OpenBotChatTab("bot-a", "main", "Bot A", true)
	botASess := sh.ChatSessionForTab(botATabID)
	tt.Frame()

	var syncRes map[string]any
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       true,
		"bot_id":     "bot-a",
		"session_id": botASess.SessionID,
		"canvas": bothome.CanvasRecord{
			ID:           "status",
			BotID:        "bot-a",
			SessionID:    botASess.SessionID,
			Title:        "Bot A Status",
			OpenUISource: `root = Stack([Text("BOT-A-LIVE")])`,
			Revision:     1,
		},
	}, &syncRes)
	if err != nil || syncRes["synced"] != true {
		t.Fatalf("seed Bot A canvas failed: res=%+v err=%v", syncRes, err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return tt.HasText("BOT-A-LIVE") }) {
		t.Fatalf("Bot A canvas not rendered, texts=%v", tt.Texts())
	}

	syncRes = nil
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       false,
		"bot_id":     "bot-b",
		"session_id": "bot-bot-b-main",
		"canvas": bothome.CanvasRecord{
			ID:           "status",
			BotID:        "bot-b",
			SessionID:    "bot-bot-b-main",
			Title:        "Bot B Hijack",
			OpenUISource: `root = Stack([Text("BOT-B-HIJACK")])`,
			Revision:     1,
		},
	}, &syncRes)
	if err != nil || syncRes["synced"] != false {
		t.Fatalf("cross-bot sync must not hijack Bot A: res=%+v err=%v", syncRes, err)
	}
	syncRes = nil
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"bot_id":     "bot-b",
		"session_id": "bot-bot-b-main",
		"deleted_id": "status",
	}, &syncRes)
	if err != nil || syncRes["synced"] != false {
		t.Fatalf("cross-bot deleted_id must not hijack Bot A: res=%+v err=%v", syncRes, err)
	}
	if !botASess.CanvasOpen.Peek() || botASess.CanvasID.Peek() != "status" {
		t.Fatalf("Bot A canvas was corrupted by Bot B: open=%v id=%q", botASess.CanvasOpen.Peek(), botASess.CanvasID.Peek())
	}

	syncRes = nil
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       true,
		"session_id": regSess.SessionID,
		"canvas": bothome.CanvasRecord{
			ID:           "reg-blocked",
			SessionID:    regSess.SessionID,
			OpenUISource: `root = Stack([Text("REG-BLOCKED")])`,
			Revision:     1,
		},
	}, &syncRes)
	if err != nil || syncRes["synced"] != false || regSess.CanvasOpen.Peek() {
		t.Fatalf("regular chat must never sync canvas: res=%+v err=%v open=%v", syncRes, err, regSess.CanvasOpen.Peek())
	}

	syncRes = nil
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       false,
		"bot_id":     "bot-a",
		"session_id": botASess.SessionID,
		"canvas": bothome.CanvasRecord{
			ID:           "bg-canvas",
			BotID:        "bot-a",
			SessionID:    botASess.SessionID,
			Title:        "Background",
			OpenUISource: `root = Stack([Text("BG-ONLY")])`,
			Revision:     1,
		},
	}, &syncRes)
	if err != nil || syncRes["synced"] != true {
		t.Fatalf("bg canvas sync failed: res=%+v err=%v", syncRes, err)
	}
	if botASess.CanvasID.Peek() != "status" || !botASess.CanvasOpen.Peek() {
		t.Fatalf("open=false for different canvas must preserve open status canvas, got id=%q open=%v",
			botASess.CanvasID.Peek(), botASess.CanvasOpen.Peek())
	}

	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"bot_id":     "bot-a",
		"session_id": botASess.SessionID,
		"deleted_id": "bg-canvas",
	}, &syncRes)
	if err != nil || !botASess.CanvasOpen.Peek() || botASess.CanvasID.Peek() != "status" {
		t.Fatalf("deleting bg-canvas must preserve status canvas: err=%v open=%v id=%q",
			err, botASess.CanvasOpen.Peek(), botASess.CanvasID.Peek())
	}
	err = callDesktopWithUI(t, tt, srv, context.Background(), rpcv1.MethodDesktopCanvasSync, map[string]any{
		"bot_id":     "bot-a",
		"session_id": botASess.SessionID,
		"deleted_id": "status",
	}, &syncRes)
	if err != nil || botASess.CanvasOpen.Peek() || botASess.CanvasID.Peek() != "" || botASess.CanvasSource.Peek() != "" {
		t.Fatalf("deleting active canvas must close and clear fields: err=%v open=%v id=%q src=%q",
			err, botASess.CanvasOpen.Peek(), botASess.CanvasID.Peek(), botASess.CanvasSource.Peek())
	}

	assertReactiveClean(t, tt)
}

func TestEditBoardInCanvasSyncsPatchedBoardPinUpdatesAndPatchFence(t *testing.T) {
	loadGhosttyForTest(t)

	srv, _, _ := setupBridgeTestServer(t)
	var (
		mu             sync.Mutex
		createdReq     CanvasCreateRequest
		patchedReq     CanvasPatchRequest
		pinnedReq      BoardPinRequest
		canvasListHits atomic.Int32
	)
	srv.Register(rpcv1.MethodCanvasGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"id":            "c-src",
			"bot_id":        "bot-ops",
			"session_id":    "bot-bot-ops-default",
			"title":         "Old Title",
			"board_id":      "b-1",
			"openui_source": `root = Stack([Text("STALE-CANVAS-V1")])`,
			"revision":      1,
		}, nil
	})
	srv.Register(rpcv1.MethodCanvasCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req CanvasCreateRequest
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		createdReq = req
		mu.Unlock()
		return map[string]any{
			"id":            firstNonEmptyString(req.ID, "c-new"),
			"bot_id":        req.BotID,
			"session_id":    req.SessionID,
			"title":         req.Title,
			"board_id":      req.BoardID,
			"openui_source": req.OpenUISource,
			"revision":      2,
			"history":       []bothome.CanvasSnapshot{{Revision: 1, OpenUISource: `root = Stack([Text("STALE-CANVAS-V1")])`}},
		}, nil
	})
	srv.Register(rpcv1.MethodCanvasPatch, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req CanvasPatchRequest
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		patchedReq = req
		mu.Unlock()
		return map[string]any{
			"id":            req.ID,
			"bot_id":        req.BotID,
			"session_id":    req.SessionID,
			"title":         "Patched Board",
			"board_id":      "b-1",
			"openui_source": `root = Stack([Text("FENCE-PATCHED-V3")])`,
			"revision":      3,
		}, nil
	})
	srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, _ json.RawMessage) (any, error) {
		canvasListHits.Add(1)
		return map[string]any{"canvases": []bothome.CanvasSummary{{
			ID:        "c-src",
			BotID:     "bot-ops",
			SessionID: "bot-bot-ops-default",
			Title:     "Patched Board",
			BoardID:   "b-1",
			Revision:  3,
		}}}, nil
	})
	srv.Register(rpcv1.MethodBoardPin, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req BoardPinRequest
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		pinnedReq = req
		mu.Unlock()
		return map[string]any{
			"id":               firstNonEmptyString(req.ID, "b-new"),
			"bot_id":           req.BotID,
			"source_canvas_id": req.CanvasID,
			"title":            req.Title,
			"openui_source":    req.OpenUISource,
			"revision":         4,
		}, nil
	})
	srv.Register(rpcv1.MethodBoardUnpin, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []bothome.BoardRecord{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []bothome.WarehouseSummary{}}, nil
	})

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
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

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-edit-board"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return srv.HasDesktop() }) {
		t.Fatal("DesktopBridge did not register")
	}

	mod := sh.ensureBotsModule()
	mod.State.Bots.Set([]botsui.BotSummary{{ID: "bot-ops", Slug: "bot-ops", Name: "Ops", Agent: "codex"}})

	sh.editBoardInCanvas(bothome.BoardRecord{
		ID:             "b-1",
		Title:          "Patched Board",
		SourceCanvasID: "c-src",
		OpenUISource:   `root = Stack([Text("BOARD-PATCHED-V2")])`,
		Revision:       2,
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		sess := sh.ChatSessionForTab(sh.ActiveChatTabID())
		return sess != nil && sess.CanvasID.Peek() == "c-src" &&
			tt.HasText("BOARD-PATCHED-V2") && !tt.HasText("STALE-CANVAS-V1")
	}) {
		t.Fatalf("editBoardInCanvas clobbered patched board with stale canvas, texts=%v", tt.Texts())
	}

	botSess := sh.ChatSessionForTab(sh.ActiveChatTabID())
	if botSess == nil || botSess.CanvasID.Peek() != "c-src" || botSess.CanvasBoardID.Peek() != "b-1" {
		t.Fatalf("unexpected bot canvas binding after editBoardInCanvas: sess=%v", botSess)
	}
	mu.Lock()
	gotCreated := createdReq
	mu.Unlock()
	if gotCreated.ID != "c-src" || gotCreated.BoardID != "b-1" || !strings.Contains(gotCreated.OpenUISource, "BOARD-PATCHED-V2") {
		t.Fatalf("expected CreateCanvas in-place sync of c-src with patched board source, got %+v", gotCreated)
	}

	botSess.OnOpenUIPatchFence("", `root = Stack([Text("FENCE-PATCHED-V3")])`)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return tt.HasText("FENCE-PATCHED-V3") }) {
		t.Fatalf("OnOpenUIPatchFence did not update active Canvas, texts=%v", tt.Texts())
	}
	mu.Lock()
	gotPatched := patchedReq
	mu.Unlock()
	if gotPatched.ID != "c-src" {
		t.Fatalf("PatchCanvas target ID = %q, want c-src", gotPatched.ID)
	}

	beforeListHits := canvasListHits.Load()
	botSess.OnCanvasPinToBoard("c-src", "b-1", "Patched Board", botSess.CanvasSource.Peek())
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.rightBoardOpen.Peek() && canvasListHits.Load() > beforeListHits
	}) {
		t.Fatal("OnCanvasPinToBoard did not open Board Dock and refresh CanvasList")
	}
	mu.Lock()
	gotPinned := pinnedReq
	mu.Unlock()
	if gotPinned.ID != "b-1" || gotPinned.CanvasID != "c-src" {
		t.Fatalf("PinBoard req = %+v, want ID=b-1 CanvasID=c-src", gotPinned)
	}

	sh.unpinBoardAsync("b-1")
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return botSess.CanvasBoardID.Peek() == "" }) {
		t.Fatalf("unpinBoardAsync did not clear CanvasBoardID, got %q", botSess.CanvasBoardID.Peek())
	}

	assertReactiveClean(t, tt)
}

func TestDeactivateAllOptionalClosesBoardDockAndShellCloseIdempotent(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	st := config.DefaultSettings()
	st.BotsEnabled = true
	st.Layout.RightBoardOpen = true
	st.Layout.RightBoardWidth = 440
	if err := store.Save(context.Background(), st); err != nil {
		t.Fatalf("store.Save: %v", err)
	}
	if _, err := bothome.PinBoard(dataDir, bothome.BoardRecord{
		ID:           "b-live",
		Title:        "Live Board",
		OpenUISource: `root = Stack([Text("LIVE-BOARD-ACTIVE")])`,
		Revision:     1,
	}); err != nil {
		t.Fatalf("PinBoard: %v", err)
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: t.TempDir(),
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()

	if !waitUntilFrame(tt, 2*time.Second, func() bool { return tt.HasText("Live Board") }) {
		t.Fatalf("expected restored Right Board Gallery visible, texts=%v", tt.Texts())
	}
	if err := tt.Click("Live Board"); err != nil {
		t.Fatalf("click Live Board showcase card: %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return tt.HasText("LIVE-BOARD-ACTIVE") }) {
		t.Fatalf("expected opened Right Board Detail visible, texts=%v", tt.Texts())
	}

	toolHandler := sh.openUIToolHandler()
	if _, err := toolHandler(context.Background(), "terminal.list", nil); err != nil {
		t.Fatalf("terminal.list before deactivate failed: %v", err)
	}

	staleGen := sh.surfaceDeactGen.Load()
	staleSeq := sh.boardsSyncSeq.Add(1)
	sh.refreshBoardsAsync()
	if err := sh.DeactivateAllOptional(context.Background()); err != nil {
		t.Fatalf("DeactivateAllOptional: %v", err)
	}
	staleBoards := []bothome.BoardRecord{{
		ID:           "b-stale",
		Title:        "Stale Board",
		OpenUISource: `root = Stack([Text("STALE-BOARD-LEAK")])`,
		Revision:     1,
	}}
	sh.postBoardsSnapshotUI(staleBoards, staleSeq, staleGen)
	sh.postBoardsSnapshotUI(staleBoards, sh.boardsSyncSeq.Load(), staleGen)
	sh.refreshBoardsAsync()
	sh.refreshBoardsForGenAsync(staleGen)
	sh.postSurfaceUIForGen(staleGen, func() {
		sh.upsertBoardRecordUI(staleBoards[0])
	})
	tt.Frame()
	if sh.rightBoardOpen.Peek() || len(sh.boardsSig.Peek()) != 0 {
		t.Fatalf("DeactivateAllOptional must close Right Board Dock and clear boards: open=%v count=%d",
			sh.rightBoardOpen.Peek(), len(sh.boardsSig.Peek()))
	}
	if _, err := toolHandler(context.Background(), "terminal.list", nil); !errors.Is(err, livestream.ErrRegistryClosed) {
		t.Fatalf("expected ErrRegistryClosed after DeactivateAllOptional, got %v", err)
	}
	sh.livestreamMu.Lock()
	regAfterDeact := sh.livestreamReg
	sh.livestreamMu.Unlock()
	if regAfterDeact != nil {
		t.Fatal("livestreamReg must remain nil after DeactivateAllOptional")
	}

	sh.SetRightBoardOpen(true)
	sh.postBoardsSnapshotUI(staleBoards, sh.boardsSyncSeq.Load(), staleGen)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return tt.HasText("LIVE-BOARD-ACTIVE") }) {
		t.Fatalf("expected reopened Right Board Dock to hydrate live board, texts=%v", tt.Texts())
	}
	if tt.HasText("STALE-BOARD-LEAK") {
		t.Fatalf("stale pre-deactivation board leaked after reopen, texts=%v", tt.Texts())
	}
	if _, err := toolHandler(context.Background(), "terminal.list", nil); err != nil {
		t.Fatalf("terminal.list after re-opening board dock failed: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(sec int) {
			defer wg.Done()
			next := sh.Settings()
			next.LiveUIMinRefreshSec = sec + 1
			sh.applyLiveUISettings(next)
			_, _ = toolHandler(context.Background(), "terminal.list", nil)
		}(i)
	}
	wg.Wait()
	tt.Frame()
	assertReactiveClean(t, tt)

	if err := sh.Close(); err != nil {
		t.Fatalf("first Shell.Close: %v", err)
	}
	if err := sh.Close(); err != nil {
		t.Fatalf("second Shell.Close: %v", err)
	}
	loaded, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load after double Close: %v", err)
	}
	if len(loaded.Layout.Tabs) == 0 || !loaded.Layout.RightBoardOpen || loaded.Layout.RightBoardWidth != 440 {
		t.Fatalf("double Shell.Close corrupted persisted layout: tabs=%d boardOpen=%v boardWidth=%d",
			len(loaded.Layout.Tabs), loaded.Layout.RightBoardOpen, loaded.Layout.RightBoardWidth)
	}
}

func TestAuditWireToolOutputMetadataResyncAndLatestTurn(t *testing.T) {
	rawArr := json.RawMessage(`{"content":[{"type":"text","text":"line-1"},{"type":"text","text":"line-2"}]}`)
	if got := formatRawToolOutput(rawArr); got != "line-1\nline-2" {
		t.Fatalf("formatRawToolOutput array content = %q, want line-1\\nline-2", got)
	}

	sess := chatui.NewSessionState("s-wire-audit", "Wire")
	applyWireItemToChatSession(sess, journal.WireItem{
		ItemID:         "tool-1",
		TurnItemID:     "turn-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		LifecycleState: "running",
		ToolName:       "edit_file",
		FilePath:       "main.go",
		DiffPatch:      "@@ -1 +1 @@\n-old\n+new\n",
		Added:          1,
		Removed:        1,
		RawInput:       json.RawMessage(`{"command":"go test ./...","description":"Run tests"}`),
	})
	applyWireItemToChatSession(sess, journal.WireItem{
		ItemID:         "tool-1",
		TurnItemID:     "turn-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		LifecycleState: "running",
		ToolName:       "edit_file",
		OutputHead:     "ok package",
	})
	row := sess.Row("tool-1")
	if row == nil || len(row.Tools.Peek()) != 1 {
		t.Fatalf("expected tool-1 row with 1 block, got %+v", row)
	}
	blk := row.Tools.Peek()[0]
	if blk.Command != "go test ./..." || blk.Path != "main.go" || blk.DiffPatch == "" ||
		blk.Additions != 1 || blk.Deletions != 1 || blk.Summary != "Run tests" || blk.Output != "ok package" {
		t.Fatalf("streaming tool update clobbered metadata: %+v", blk)
	}

	page := chatHistoryPage{
		HasMoreBefore:  true,
		BeforeSequence: 5,
		Items: []chatHistoryItem{
			{
				ItemID: "u-big", TurnItemID: "turn-big", Kind: journal.ItemKindMessage,
				Role: "user", LifecycleState: "completed", PayloadJSON: `{"text":"big turn"}`,
			},
			{
				ItemID: "a-big", TurnItemID: "turn-big", Kind: journal.ItemKindMessage,
				Role: "assistant", LifecycleState: "completed", PayloadJSON: `{"text":"done"}`,
			},
		},
		LatestTurn: &chatHistoryItem{
			ItemID: "turn-big", TurnItemID: "turn-big", Kind: journal.ItemKindTurn,
			LifecycleState: "completed",
			PayloadJSON:    `{"turnID":"turn-big","durationMs":1200,"outcome":"completed","added":3,"removed":1}`,
		},
	}
	batch := mapHistoryPageToBatch(page, false)
	if len(batch.settledTurns) != 1 || batch.settledTurns[0] != "turn-big" {
		t.Fatalf("LatestTurn did not settle turn-big: %+v", batch.settledTurns)
	}
	if len(batch.rows) < 2 || batch.rows[1].TurnSummary == nil || batch.rows[1].TurnSummary.TotalAdditions != 3 {
		t.Fatalf("LatestTurn did not attach TurnSummary: %+v", batch.rows)
	}

	ctx := context.Background()
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "wire-resync-test"})
	var subCount atomic.Int32
	srv.Register(rpcv1.MethodChatSubscribe, func(rctx context.Context, _ json.RawMessage) (any, error) {
		subCount.Add(1)
		_ = srv.SubscribeConn(rctx, "chat:s-early")
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"has_more_before": false, "items": []any{}}, nil
	})
	defer srv.CloseConnections()

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: t.TempDir(),
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-early-resync"}
	cli, err := ade.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	_ = cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-early"}, nil)

	frame0, _ := json.Marshal(map[string]any{
		"session_id": "s-early",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "m-early", Kind: journal.ItemKindMessage, Role: "assistant",
				LifecycleState: "running", Text: "Hello",
			}},
		},
	})
	ade.handleChatEventNotification(frame0)
	earlySess := ade.OpenChatSession("s-early", "Early")
	frame1, _ := json.Marshal(map[string]any{
		"session_id": "s-early",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "m-early", Kind: journal.ItemKindMessage, Role: "assistant",
				LifecycleState: "running",
				TextAppend:     &journal.TextAppend{From: len("Hello"), Text: " world"},
			}},
		},
	})
	ade.handleChatEventNotification(frame1)
	if r := earlySess.Row("m-early"); r == nil || r.Text.Peek() != "Hello world" {
		t.Fatalf("early Frame 0 race dropped base: row=%+v", r)
	}

	beforeSub := subCount.Load()
	badFrame, _ := json.Marshal(map[string]any{
		"session_id": "s-early",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "m-early", Kind: journal.ItemKindMessage, Role: "assistant",
				LifecycleState: "running",
				TextAppend:     &journal.TextAppend{From: 999, Text: "bad"},
			}},
		},
	})
	ade.handleChatEventNotification(badFrame)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && subCount.Load() <= beforeSub {
		time.Sleep(10 * time.Millisecond)
	}
	if subCount.Load() <= beforeSub {
		t.Fatal("expected ErrTextAppendMismatch resync to call chat.subscribe to reset daemon encoder")
	}
}

func TestAuditDaemonWiringQueueClearForkUnsubscribeAndWSL(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsDir, "alpha.go"), []byte("package main\n"), 0o600)

	var mu sync.Mutex
	var (
		sendAllCalls    []map[string]any
		clearCalls      int
		forkCalls       []map[string]any
		unsubCalls      []string
		handoffFail     atomic.Bool
		activeTurnID    atomic.Value
		hydratePause    atomic.Bool
		updateModelVals []string
	)
	activeTurnID.Store("")
	hydratePause.Store(true)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "audit-wiring-test"})
	srv.Register(rpcv1.MethodChatSubscribe, func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatUnsubscribe, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		unsubCalls = append(unsubCalls, p.SessionID)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		turnID, _ := activeTurnID.Load().(string)
		qp := map[string]any{"pauses": []any{}}
		if hydratePause.Load() {
			qp = map[string]any{"pauses": []map[string]any{{"reason": "stopped", "sequence": 1}}}
		}
		return map[string]any{
			"session":             map[string]any{"id": p.SessionID, "provider_kind": "codex"},
			"busy":                turnID != "",
			"active_turn_item_id": turnID,
			"permission_mode":     "ask",
			"plan_mode":           false,
			"queue_pause":         qp,
		}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"has_more_before": false, "items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"prompts": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"queue_revision": "rev-7", "cards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatQueueSendAll, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sendAllCalls = append(sendAllCalls, p)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionClear, func(context.Context, json.RawMessage) (any, error) {
		mu.Lock()
		clearCalls++
		mu.Unlock()
		return map[string]any{"ok": true, "divider_item_id": "clr-1"}, nil
	})
	srv.Register(rpcv1.MethodChatSessionFork, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		forkCalls = append(forkCalls, p)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(context.Context, json.RawMessage) (any, error) {
		if handoffFail.Load() {
			return nil, errors.New("handoff rejected")
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		if m, ok := p["model"].(string); ok {
			mu.Lock()
			updateModelVals = append(updateModelVals, m)
			mu.Unlock()
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatModelsList, func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"scope_key": "claude", "agent_kind": "claude", "models": []any{}}, nil
	})
	defer srv.CloseConnections()

	st := config.DefaultSettings()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		Settings:    &st,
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
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-audit-wiring"}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 1200, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Audit Wiring")
	sess := sh.ChatSessionForTab(tabID)
	sess.Queue.Set([]chatui.QueuedMessage{{ID: "q-idle", Text: "wait"}})
	actions := sh.chatActionsFor(sess, "")

	actions.SteerQueued("q-idle")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sendAllCalls) == 1
	}) {
		t.Fatal("idle Send on queued row did not dispatch via chat.queue.sendAll")
	}

	activeTurnID.Store("turn-live-42")
	sess.Busy.Set(true)
	actions.SendAllQueued()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sendAllCalls) == 2
	}) {
		t.Fatal("busy SendAllQueued did not call chat.queue.sendAll")
	}
	mu.Lock()
	busyReq := sendAllCalls[1]
	mu.Unlock()
	if busyReq["live_turn_item_id"] != "turn-live-42" || busyReq["child_ready"] != true {
		t.Fatalf("busy SendAllQueued missing live_turn_item_id/child_ready: %+v", busyReq)
	}
	activeTurnID.Store("")
	sess.Busy.Set(false)

	actions.Send(chatui.SendPayload{Text: "/clear", Mode: chatui.DeliverySend})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return clearCalls == 1 && sess.Row("clr-1") != nil
	}) {
		t.Fatal("/clear did not invoke chat.session.clear RPC and append divider")
	}

	sess.AgentID.Set("codex")
	sess.ModelID.Set("gpt-5.4")
	sess.Effort.Set("high")
	sess.FastMode.Set(true)
	handoffFail.Store(true)
	actions.SetModel("claude", "", "low", false)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sess.AgentID.Peek() == "codex" && sess.Effort.Peek() == "high" && sess.FastMode.Peek()
	}) {
		t.Fatalf("failed handoff did not rollback Effort/FastMode: agent=%q effort=%q fast=%v",
			sess.AgentID.Peek(), sess.Effort.Peek(), sess.FastMode.Peek())
	}

	handoffFail.Store(false)
	actions.SetModel("claude", "", "medium", false)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(updateModelVals) > 0 && updateModelVals[len(updateModelVals)-1] == ""
	}) {
		t.Fatal("agent switch to Default did not persist empty model option")
	}

	sess.AppendRow(chatui.NewMessageRow("u-fork-src", "t-1", chatui.RoleUser, "fork me", false))
	sh.forkChatFromRow(sess, "u-fork-src")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(forkCalls) == 1
	}) {
		t.Fatal("forkChatFromRow did not invoke chat.session.fork RPC")
	}
	mu.Lock()
	if forkCalls[0]["source_session_id"] != sess.SessionID || forkCalls[0]["through_item_id"] != "u-fork-src" {
		t.Fatalf("unexpected fork RPC params: %+v", forkCalls[0])
	}
	mu.Unlock()

	closedSessID := sess.SessionID
	sh.CloseChatTab(tabID)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, id := range unsubCalls {
			if id == closedSessID {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("CloseChatTab did not send chat.unsubscribe for %q, got %v", closedSessID, unsubCalls)
	}
	sh.postChatUI(sess, func() { t.Error("late postChatUI ran on closed session") })
	if len(pendingChatUI.drain(sess)) != 0 {
		t.Fatal("late postChatUI re-inserted closed session into pendingChatUI")
	}

	scanDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(scanDir, "alpha.go"), []byte("package main\n"), 0o600)
	for i := 0; i < 60; i++ {
		_ = os.WriteFile(filepath.Join(scanDir, "f-"+strconv.Itoa(i)+".txt"), []byte("x"), 0o600)
	}
	sA := chatui.NewSessionState("scan-a", "A")
	sB := chatui.NewSessionState("scan-b", "B")
	if uiCtx := sh.uiCtx.Live(); uiCtx != nil {
		sA.BindContext(uiCtx)
		sB.BindContext(uiCtx)
	}
	sA.Picker.Mode.Set(chatui.PickerAt)
	sA.Picker.Query.Set("does-not-exist")
	sB.Picker.Mode.Set(chatui.PickerAt)
	sB.Picker.Query.Set("alpha")
	_ = sh.queryCachedWorkspaceFiles(sA, scanDir)
	resB := sh.queryCachedWorkspaceFiles(sB, scanDir)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		bOK := (sB.Picker.Open.Peek() && len(sB.Picker.Items.Peek()) == 1) || len(resB) > 0
		return sA.Picker.Open.Peek() && len(sA.Picker.Items.Peek()) == 0 && bOK
	}) {
		t.Fatalf("concurrent @ file scan failed waiters/empty-query open: A=(open=%v,n=%d) B=(open=%v,n=%d,sync=%d)",
			sA.Picker.Open.Peek(), len(sA.Picker.Items.Peek()), sB.Picker.Open.Peek(), len(sB.Picker.Items.Peek()), len(resB))
	}
}

func TestChatWiringC2_ToolFailureQueuePauseClearAndResyncGuards(t *testing.T) {
	ctx := context.Background()
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c2-wire-guards"})
	defer srv.CloseConnections()

	var getCount atomic.Int32
	histStarted := make(chan struct{})
	releaseHist := make(chan struct{})
	srv.Register(rpcv1.MethodChatSubscribe, func(rctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		_ = srv.SubscribeConn(rctx, "chat:"+p.SessionID)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		getCount.Add(1)
		return map[string]any{
			"session": map[string]any{"id": "s-pause", "provider_kind": "codex"},
			"state":   map[string]any{"queue_pause_json": ""},
			"busy":    false,
		}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"queue_revision": "rev-1", "cards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-histStarted:
		default:
			close(histStarted)
		}
		<-releaseHist
		return map[string]any{
			"has_more_before": false,
			"items": []map[string]any{{
				"item_id":         "a-live",
				"turn_item_id":    "t-1",
				"kind":            "message",
				"role":            "assistant",
				"lifecycle_state": "running",
				"payload_json":    `{"text":"STALE_DB_TEXT"}`,
			}},
		}, nil
	})

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: t.TempDir(),
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c2-wire"}
	cli, err := ade.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	_ = cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-early"}, nil)
	_ = srv.NotifyTopic("chat:s-early", rpcv1.MethodChatEvent, map[string]any{
		"session_id": "s-early",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: false,
			Items: []journal.WireItem{{
				ItemID: "m-early", Kind: journal.ItemKindMessage, Role: "assistant",
				LifecycleState: "completed", Text: "early delivered",
			}},
		},
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ade.mu.Lock()
		hasBuf := ade.chatEarly["s-early"] != nil
		ade.mu.Unlock()
		if hasBuf {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	earlySess := ade.OpenChatSession("s-early", "Early")
	if earlySess.Row("m-early") == nil || earlySess.Row("m-early").Text.Peek() != "early delivered" {
		t.Fatalf("OpenChatSession did not immediately drain early event: row=%v", earlySess.Row("m-early"))
	}

	sess := ade.OpenChatSession("s-pause", "Pause")
	_ = cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-pause"}, nil)
	_ = srv.NotifyTopic("chat:s-pause", rpcv1.MethodChatEvent, map[string]any{
		"session_id": "s-pause",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{
				{
					ItemID: "tool-1", TurnItemID: "t-1", Kind: journal.ItemKindToolCall,
					Role: "tool", LifecycleState: "failed", ToolName: "run_command",
					OutputHead: "streamed tool line", IsError: true,
				},
				{
					ItemID: "clr-1", Kind: journal.ItemKindStatus, Role: "system",
					LifecycleState: "completed",
					PayloadJSON:    `{"presentation":"context-cleared","notice":true,"text":"Context cleared"}`,
				},
			},
		},
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.Row("clr-1") == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if sess.QueuePause.Peek().Paused {
		t.Fatalf("failed mid-turn tool call must not pause empty queue: %+v", sess.QueuePause.Peek())
	}
	if clrRow := sess.Row("clr-1"); clrRow == nil || clrRow.NoticeKind != "cleared" || clrRow.Text.Peek() != "" {
		t.Fatalf("context-cleared divider mismatch: row=%+v", clrRow)
	}

	zero := 0
	_ = srv.NotifyTopic("chat:s-pause", rpcv1.MethodChatEvent, map[string]any{
		"session_id": "s-pause",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: false,
			Items: []journal.WireItem{{
				ItemID: "tool-1", TurnItemID: "t-1", Kind: journal.ItemKindToolCall,
				Role: "tool", LifecycleState: "completed", ToolName: "run_command",
				ExitCode: &zero, RawOutput: json.RawMessage(`{"exit_code":0}`),
			}},
		},
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.Row("tool-1").Tools.Peek()[0].Status != chatui.ToolStatusDone {
		time.Sleep(10 * time.Millisecond)
	}
	if got := sess.Row("tool-1").Tools.Peek()[0].Output; got != "streamed tool line" {
		t.Fatalf("completion without output wiped streamed tool output: got %q", got)
	}

	sess.QueuePause.Set(chatui.QueuePauseState{Paused: true, Reason: "failed"})
	ade.syncChatQueueAndPauseAsync(sess)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (getCount.Load() == 0 || sess.QueuePause.Peek().Paused) {
		time.Sleep(10 * time.Millisecond)
	}
	if sess.QueuePause.Peek().Paused {
		t.Fatalf("authoritative unpaused snapshot did not clear stale local QueuePause: %+v", sess.QueuePause.Peek())
	}

	resyncSess := ade.OpenChatSession("s-resync", "Resync")
	_ = cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-resync"}, nil)
	_ = srv.NotifyTopic("chat:s-resync", rpcv1.MethodChatEvent, map[string]any{
		"session_id": "s-resync",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "a-live", TurnItemID: "t-1", Kind: journal.ItemKindMessage,
				Role: "assistant", LifecycleState: "running",
				TextAppend: &journal.TextAppend{From: 50, Text: "gap"},
			}},
		},
	})
	select {
	case <-histStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("resync did not call MethodChatHistoryPage")
	}
	_ = srv.NotifyTopic("chat:s-resync", rpcv1.MethodChatEvent, map[string]any{
		"session_id": "s-resync",
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "a-live", TurnItemID: "t-1", Kind: journal.ItemKindMessage,
				Role: "assistant", LifecycleState: "running", Text: "LIVE_TEXT_WINS",
			}},
		},
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (resyncSess.Row("a-live") == nil || resyncSess.Row("a-live").Text.Peek() != "LIVE_TEXT_WINS") {
		time.Sleep(10 * time.Millisecond)
	}
	close(releaseHist)
	time.Sleep(60 * time.Millisecond)
	if got := resyncSess.Row("a-live").Text.Peek(); got != "LIVE_TEXT_WINS" {
		t.Fatalf("stale resync overwrote newer live text: got %q", got)
	}
}

func TestChatDaemonC2_HydrationGuardNonDestructiveErrorsOptionRollbackAndSendAllRev(t *testing.T) {
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c2-daemon-guards"})
	defer srv.CloseConnections()

	promptStarted := make(chan struct{})
	releasePrompt := make(chan struct{})
	var mu sync.Mutex
	var sendAllRevs []string
	var updateCall int
	updateFirstStarted := make(chan struct{})
	releaseUpdateFirst := make(chan struct{})

	srv.Register(rpcv1.MethodChatSubscribe, func(rctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		_ = srv.SubscribeConn(rctx, "chat:"+p.SessionID)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"session": map[string]any{"id": "s-hyd", "provider_kind": "codex"},
			"state":   map[string]any{"queue_pause_json": `{"pauses":[{"reason":"stopped"}]}`},
			"busy":    false,
		}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"has_more_before": false, "items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		close(promptStarted)
		<-releasePrompt
		return map[string]any{
			"prompts": []map[string]any{{
				"prompt_id": "p-stale", "kind": "approval", "status": "pending", "title": "Stale",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"queue_revision": "rev-fresh-9", "cards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatQueueSendAll, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ExpectedRevision string `json:"expected_revision"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sendAllRevs = append(sendAllRevs, p.ExpectedRevision)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatQueueRemove, func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, errors.New("queue conflict")
	})
	srv.Register(rpcv1.MethodChatSessionClear, func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, errors.New("clear denied")
	})
	srv.Register(rpcv1.MethodChatSessionRewind, func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, errors.New("rewind denied")
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		updateCall++
		n := updateCall
		mu.Unlock()
		if n == 1 {
			close(updateFirstStarted)
			<-releaseUpdateFirst
			return nil, errors.New("stale option update failed")
		}
		return map[string]any{"ok": true}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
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

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c2-daemon"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 960, 720)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Guards")
	sess := sh.ChatSessionForTab(tabID)
	sess.ActivePrompt.Set(&chatui.PromptRequest{ID: "p-stale", Kind: "approval", Title: "Stale"})
	go sh.hydrateChatHistoryAsync(sess)

	select {
	case <-promptStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("hydration did not reach MethodChatPromptList")
	}
	_ = srv.NotifyTopic("chat:"+sess.SessionID, rpcv1.MethodChatEvent, map[string]any{
		"session_id": sess.SessionID,
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: false,
			Items: []journal.WireItem{{
				ItemID: "p-stale", Kind: journal.ItemKindApproval, LifecycleState: "answered",
				PayloadJSON: `{"prompt_id":"p-stale","status":"answered"}`,
			}},
		},
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return sess.ActivePrompt.Peek() == nil }) {
		t.Fatal("live answered event did not clear ActivePrompt")
	}
	close(releasePrompt)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return !sess.Hydrating.Peek() }) {
		t.Fatal("hydration did not finish")
	}
	if sess.ActivePrompt.Peek() != nil || sess.QueuePause.Peek().Paused {
		t.Fatalf("hydration resurrected stale prompt/pause after live event: prompt=%+v pause=%+v",
			sess.ActivePrompt.Peek(), sess.QueuePause.Peek())
	}

	sess.Busy.Set(true)
	sess.ActivityLine.Set("Running tests")
	sess.ContextUsage.Set(&chatui.ContextUsage{UsedTokens: 1200, WindowTokens: 10000})
	sess.PlanSteps.Set([]chatui.PlanStep{{Title: "Keep me", Status: "in_progress"}})
	sh.clearChatSessionAsync(sess)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return strings.Contains(sess.Notice.Peek(), "clear denied") }) {
		t.Fatalf("expected clear error notice, got %q", sess.Notice.Peek())
	}
	if !sess.Busy.Peek() || sess.ActivityLine.Peek() != "Running tests" ||
		sess.ContextUsage.Peek() == nil || len(sess.PlanSteps.Peek()) != 1 {
		t.Fatalf("failed /clear clobbered state: busy=%v act=%q usage=%v plan=%d",
			sess.Busy.Peek(), sess.ActivityLine.Peek(), sess.ContextUsage.Peek(), len(sess.PlanSteps.Peek()))
	}

	sess.Notice.Set("")
	sh.chatQueueActionAsync(sess, rpcv1.MethodChatQueueRemove, map[string]any{"session_id": sess.SessionID, "message_id": "q-1"})
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return strings.Contains(sess.Notice.Peek(), "queue conflict") }) {
		t.Fatalf("expected queue error notice, got %q", sess.Notice.Peek())
	}
	if !sess.Busy.Peek() || sess.ActivityLine.Peek() != "Running tests" {
		t.Fatalf("failed queue RPC killed Busy/ActivityLine: busy=%v act=%q", sess.Busy.Peek(), sess.ActivityLine.Peek())
	}

	sess.Notice.Set("")
	sh.rewindChatSessionWithModeAsync(sess, "m-1", true)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return strings.Contains(sess.Notice.Peek(), "rewind denied") }) {
		t.Fatalf("expected rewind error notice, got %q", sess.Notice.Peek())
	}
	if !sess.Busy.Peek() {
		t.Fatal("failed rewind RPC killed Busy")
	}

	sess.QueueRevision.Set("rev-stale-1")
	sh.sendAllQueuedChatAsync(sess)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sendAllRevs) > 0
	}) {
		t.Fatal("sendAllQueuedChatAsync did not call MethodChatQueueSendAll")
	}
	mu.Lock()
	gotRev := sendAllRevs[0]
	mu.Unlock()
	if gotRev != "rev-fresh-9" {
		t.Fatalf("sendAllQueuedChatAsync used stale revision %q, want rev-fresh-9", gotRev)
	}

	actions := sh.chatActionsFor(sess, "")
	actions.SetPlanMode(true)
	select {
	case <-updateFirstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first plan_mode update did not start")
	}
	actions.SetPlanMode(false)
	close(releaseUpdateFirst)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return strings.Contains(sess.Notice.Peek(), "stale option update failed") }) {
		t.Fatalf("stale option error notice missing: %q", sess.Notice.Peek())
	}
	if sess.PlanMode.Peek() {
		t.Fatal("stale failed option RPC rolled back newer PlanMode=false to true")
	}

	sess.IsBotSession = true
	origSecret := &chatui.SecretRequest{
		Key: "API_KEY", Title: "API Key", Description: "Needed", Placeholder: "sk-...",
		DefaultScope: chatui.SecretScopeSession,
	}
	sess.SetActiveSecret(origSecret)
	sh.handleSessionSubmitSecret(sess, "API_KEY", "sk-123", "session")
	if sess.ActiveSecret.Peek() == nil || sess.ActiveSecret.Peek().Title != "API Key" {
		t.Fatalf("unresolved botID stripped ActiveSecret metadata: %+v", sess.ActiveSecret.Peek())
	}
	if !strings.Contains(sess.Notice.Peek(), "bot session unresolved") {
		t.Fatalf("unresolved botID did not surface error notice: %q", sess.Notice.Peek())
	}

	outlineSess := sh.ADE().OpenChatSession("s-outline-close", "Outline")
	outlineSess.HasOlderHistory.Set(true)
	outlineSess.OlderCursor.Set("50")
	pendingChatUI.close(outlineSess)
	start := time.Now()
	sh.jumpToOutlineAsync(outlineSess, chatui.OutlineEntry{MessageID: "old-1"})
	time.Sleep(40 * time.Millisecond)
	if time.Since(start) > time.Second {
		t.Fatal("jumpToOutlineAsync blocked on closed session")
	}
}

func TestChatWiringC3_DockHandoffRollbacksAndNeedsAttentionWorkers(t *testing.T) {
	loadGhosttyForTest(t)

	var (
		mu             sync.Mutex
		handoffCalls   int
		failUpdate     bool
		stoppedWorkers []string
	)
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c3-dock-workers"})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		handoffCalls++
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		shouldFail := failUpdate
		mu.Unlock()
		if shouldFail {
			return nil, errors.New("rejected option update")
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"default_model": "claude-sonnet-4",
			"models": []map[string]any{
				{"id": "claude-sonnet-4", "display_name": "Claude Sonnet 4", "supports_fast": true},
			},
		}, nil
	})
	srv.Register(rpcv1.MethodBotOrchWorkerStop, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		if id, ok := p["worker_id"].(string); ok {
			mu.Lock()
			stoppedWorkers = append(stoppedWorkers, id)
			mu.Unlock()
		}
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

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c3-dock"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tabID := sh.OpenChatTab("C3 Dock Test")
	sess := sh.ChatSessionForTab(tabID)
	sess.AgentID.Set("codex")
	sess.AgentLabel.Set("Codex")
	sess.ModelID.Set("o3")
	sess.ModelLabel.Set("o3")
	sess.PermissionMode.Set(chatui.PermissionAsk)
	sess.PlanMode.Set(true)
	sess.ThreadGoal.Set("Ship release")
	sess.ModelsAgent.Set("claude")
	sess.ModelsEnvID.Set(sess.EnvID.Peek())
	sess.ModelsLoading.Set(false)
	sess.Models.Set([]chatui.ModelChoice{{
		AgentID:    "claude",
		AgentLabel: "Claude",
		ModelID:    "claude-sonnet-4",
		ModelLabel: "Claude Sonnet 4",
	}})
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Agent claude"); err != nil {
		t.Fatalf("click Agent claude: %v", err)
	}
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		_, ok := tt.Find("Model Claude Sonnet 4")
		return ok
	}) {
		t.Fatalf("Claude model choice did not appear after selecting Agent claude; texts=%v", tt.Texts())
	}
	if err := tt.Click("Model Claude Sonnet 4"); err != nil {
		t.Fatalf("click Model Claude Sonnet 4: %v", err)
	}
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return handoffCalls == 1
	}) {
		t.Fatal("Model Picker codex -> claude did not invoke chat.session.handoff")
	}

	mu.Lock()
	failUpdate = true
	mu.Unlock()

	if err := tt.Click("Permission mode picker"); err != nil {
		t.Fatalf("click Permission mode picker: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Permission auto"); err != nil {
		t.Fatalf("click Permission auto: %v", err)
	}
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return sess.Notice.Peek() != "" }) {
		t.Fatal("expected failure notice for rejected permission update")
	}
	if got := sess.PermissionMode.Peek(); got != chatui.PermissionAsk {
		t.Fatalf("PermissionMode did not roll back to ask: got %q", got)
	}

	sess.Notice.Set("")
	tt.Frame()
	if err := tt.Click("Toggle plan mode"); err != nil {
		t.Fatalf("click Toggle plan mode: %v", err)
	}
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return sess.Notice.Peek() != "" }) {
		t.Fatal("expected failure notice for rejected plan_mode update")
	}
	if !sess.PlanMode.Peek() {
		t.Fatal("PlanMode did not roll back to true")
	}

	sess.Notice.Set("")
	tt.Frame()
	if err := tt.Click("Clear thread goal"); err != nil {
		t.Fatalf("click Clear thread goal: %v", err)
	}
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return sess.Notice.Peek() != "" }) {
		t.Fatal("expected failure notice for rejected thread_goal update")
	}
	if got := sess.ThreadGoal.Peek(); got != "Ship release" {
		t.Fatalf("ThreadGoal did not roll back to Ship release: got %q", got)
	}

	sess.Workers.Set([]chatui.WorkerEntry{
		{ID: "w-need", Name: "Reviewer", Status: "needs-you", NeedsAttention: true, Summary: "waiting approval"},
		{ID: "w-wait", Name: "Helper", Status: "waiting", NeedsAttention: true, Summary: "needs input"},
	})
	tt.Frame()
	if err := tt.Click("Worker dock roster"); err != nil {
		t.Fatalf("click Worker dock roster: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Stop worker w-need"); err != nil {
		t.Fatalf("click Stop worker w-need: %v", err)
	}
	tt.Frame()
	ws := sess.Workers.Peek()
	if ws[0].Status != "stopped" || ws[0].NeedsAttention {
		t.Fatalf("stopped worker retained NeedsAttention: %+v", ws[0])
	}
	if _, ok := tt.Find("Stop worker w-need"); ok {
		t.Fatal("Stop button remained visible for stopped worker")
	}
	if err := tt.Click("Stop all workers"); err != nil {
		t.Fatalf("click Stop all workers: %v", err)
	}
	tt.Frame()
	ws = sess.Workers.Peek()
	if ws[1].Status != "stopped" || ws[1].NeedsAttention {
		t.Fatalf("Stop all workers skipped NeedsAttention waiting worker: %+v", ws[1])
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(stoppedWorkers) >= 2
	}) {
		t.Fatal("expected worker stop RPCs for both w-need and w-wait")
	}
}

func TestChatWiringC3_OpenChatSessionEarlyOrderAndQueueSyncLiveGen(t *testing.T) {
	ctx := context.Background()
	var (
		postMu    sync.Mutex
		uiQueue   []func()
		e1Posted  = make(chan struct{})
		e3Ready   = make(chan struct{})
		postCount int
	)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c3-early-order"})
	srv.Register(rpcv1.MethodChatSubscribe, func(rctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		_ = srv.SubscribeConn(rctx, "chat:"+p.SessionID)
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: t.TempDir(),
		ApprovalsPostUI: func(fn func()) bool {
			postMu.Lock()
			postCount++
			n := postCount
			uiQueue = append(uiQueue, fn)
			postMu.Unlock()
			if n == 1 {
				close(e1Posted)
				<-e3Ready
			}
			return true
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c3-early"}
	cli, err := ade.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	const sessID = "s-early-fifo"
	_ = cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sessID}, nil)

	_ = srv.NotifyTopic("chat:"+sessID, rpcv1.MethodChatEvent, map[string]any{
		"session_id": sessID,
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "m1", TurnItemID: "t1", Kind: journal.ItemKindMessage,
				Role: "assistant", LifecycleState: "running", Text: "Hello",
			}},
		},
	})
	_ = srv.NotifyTopic("chat:"+sessID, rpcv1.MethodChatEvent, map[string]any{
		"session_id": sessID,
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "m1", TurnItemID: "t1", Kind: journal.ItemKindMessage,
				Role: "assistant", LifecycleState: "running",
				TextAppend: &journal.TextAppend{From: len("Hello"), Text: " middle"},
			}},
		},
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ade.mu.Lock()
		n := 0
		if b := ade.chatEarly[sessID]; b != nil {
			n = len(b.events)
		}
		ade.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	go func() {
		<-e1Posted
		_ = srv.NotifyTopic("chat:"+sessID, rpcv1.MethodChatEvent, map[string]any{
			"session_id": sessID,
			"event": journal.WireEvent{
				Type:        journal.WireEventBatch,
				Epoch:       "ep-1",
				TurnRunning: false,
				Items: []journal.WireItem{{
					ItemID: "m1", TurnItemID: "t1", Kind: journal.ItemKindMessage,
					Role: "assistant", LifecycleState: "completed",
					TextAppend: &journal.TextAppend{From: len("Hello middle"), Text: " end"},
				}},
			},
		})
		waitDeadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(waitDeadline) {
			if s := ade.ChatSession(sessID); s != nil {
				ds := chatDrainStateFor(s)
				ds.mu.Lock()
				n := len(ds.prepared)
				ds.mu.Unlock()
				if n >= 3 {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		close(e3Ready)
	}()

	st := ade.OpenChatSession(sessID, "FIFO")
	postMu.Lock()
	fns := append([]func(){}, uiQueue...)
	postMu.Unlock()
	if len(fns) != 1 {
		t.Fatalf("expected coalesced single postUI drain closure, got %d", len(fns))
	}
	for _, fn := range fns {
		fn()
	}
	row := st.Row("m1")
	if row == nil || row.Text.Peek() != "Hello middle end" || st.Busy.Peek() {
		t.Fatalf("early/live event order broken: row=%v busy=%v", row, st.Busy.Peek())
	}

	qListEntered := make(chan struct{})
	releaseQList := make(chan struct{})
	var (
		qMu        sync.Mutex
		qListCalls int
		getCalls   int
	)
	qSrv := ipc.NewServer(ipc.ServerConfig{ServerName: "c3-qsync"})
	qSrv.Register(rpcv1.MethodChatSubscribe, func(rctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		_ = qSrv.SubscribeConn(rctx, "chat:"+p.SessionID)
		return map[string]any{"ok": true}, nil
	})
	qSrv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		qMu.Lock()
		getCalls++
		n := getCalls
		qMu.Unlock()
		if n == 1 {
			return map[string]any{"queue_pause": map[string]any{"paused": true, "reason": "failed"}}, nil
		}
		return map[string]any{"queue_pause": map[string]any{"paused": false}}, nil
	})
	qSrv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		qMu.Lock()
		qListCalls++
		n := qListCalls
		qMu.Unlock()
		if n == 1 {
			close(qListEntered)
			<-releaseQList
			return map[string]any{
				"queue_revision": "rev-1",
				"cards":          []map[string]any{{"message_id": "m1", "payload_json": `{"text":"queued msg"}`}},
			}, nil
		}
		return map[string]any{"queue_revision": "rev-2", "cards": []map[string]any{}}, nil
	})
	defer qSrv.CloseConnections()

	var (
		qPostMu  sync.Mutex
		qUIQueue []func()
	)
	drainQUI := func() {
		qPostMu.Lock()
		fns := qUIQueue
		qUIQueue = nil
		qPostMu.Unlock()
		for _, fn := range fns {
			fn()
		}
	}
	qADE, err := NewADEHost(ADEHostConfig{
		DataDir: t.TempDir(),
		ApprovalsPostUI: func(fn func()) bool {
			qPostMu.Lock()
			qUIQueue = append(qUIQueue, fn)
			qPostMu.Unlock()
			return true
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = qSrv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost qADE: %v", err)
	}
	defer func() { _ = qADE.Close(ctx) }()

	qEp := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c3-qsync"}
	qCli, err := qADE.ConnectDaemon(ctx, &qEp)
	if err != nil {
		t.Fatalf("ConnectDaemon qADE: %v", err)
	}
	_ = qCli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-qsync-c3"}, nil)

	qSess := qADE.OpenChatSession("s-qsync-c3", "Queue Sync")
	qSess.Queue.Set([]chatui.QueuedMessage{{ID: "m1", Text: "queued msg"}})

	_ = qSrv.NotifyTopic("chat:s-qsync-c3", rpcv1.MethodChatEvent, map[string]any{
		"session_id": "s-qsync-c3",
		"event": journal.WireEvent{
			Type: journal.WireEventBatch, Epoch: "ep-1", TurnRunning: false,
			Items: []journal.WireItem{{ItemID: "t1", Kind: journal.ItemKindTurn, LifecycleState: "failed"}},
		},
	})
	waitUntil(t, func() bool {
		drainQUI()
		select {
		case <-qListEntered:
			return true
		default:
			return false
		}
	})

	_ = qSrv.NotifyTopic("chat:s-qsync-c3", rpcv1.MethodChatEvent, map[string]any{
		"session_id": "s-qsync-c3",
		"event": journal.WireEvent{
			Type: journal.WireEventBatch, Epoch: "ep-1", TurnRunning: true,
			Items: []journal.WireItem{{
				ItemID: "m1", TurnItemID: "t2", Kind: journal.ItemKindMessage,
				Role: "user", LifecycleState: "completed", Text: "queued msg",
			}},
		},
	})
	waitUntil(t, func() bool {
		drainQUI()
		return len(qSess.Queue.Peek()) == 0
	})
	close(releaseQList)

	waitUntil(t, func() bool {
		drainQUI()
		qMu.Lock()
		calls := qListCalls
		qMu.Unlock()
		return calls >= 2 && !qSess.QueuePause.Peek().Paused
	})
	drainQUI()
	if len(qSess.Queue.Peek()) != 0 || qSess.QueuePause.Peek().Paused {
		t.Fatalf("stale queue sync resurrected queue/pause: queue=%+v pause=%+v",
			qSess.Queue.Peek(), qSess.QueuePause.Peek())
	}
}

func TestChatWiringC3_OffUIThreadRefreshCanvasAndGitTimerRace(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c3-offui-canvas"})
	srv.Register(rpcv1.MethodCanvasCreate, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"id": "c-1", "bot_id": "bot-1", "session_id": "bot-bot-1-default",
			"title": "Demo", "openui_source": `root = Text("hi")`,
		}, nil
	})
	srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"canvases": []bothome.CanvasSummary{}}, nil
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

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.ADE().EnableBots(nil)
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-c3-offui"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tabID := sh.OpenBotChatTab("bot-1", "default", "Bot 1", true)
	sess := sh.ChatSessionForTab(tabID)
	tt.Frame()

	for i := 0; i < 10; i++ {
		sess.OnCanvasPersistOpen("", "Demo", `root = Text("hi")`)
		sess.BotHomeName.Set("Bot-" + string(rune('A'+i)))
		time.Sleep(2 * time.Millisecond)
	}
	sh.OpenBotDiffReview("", "", true)
	for i := 0; i < 40; i++ {
		if i%2 == 0 {
			sh.SetMode(ModeTerminal)
		} else {
			sh.SetMode(ModeSplit)
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
}

func TestDesktopBridgeC4_FileActionsResolveWorkspaceRootOnUIThread(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c4-bridge-root"})
	defer srv.CloseConnections()
	registered := make(chan struct{})
	srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		_ = json.Unmarshal(raw, &p)
		if _, err := srv.RegisterDesktop(ctx, p.HostID, p.Capabilities); err != nil {
			return nil, err
		}
		select {
		case <-registered:
		default:
			close(registered)
		}
		return map[string]any{"ok": true, "host_id": p.HostID, "capabilities": p.Capabilities}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []any{}}, nil
	})

	dirA := t.TempDir()
	dirB := t.TempDir()
	_ = os.WriteFile(filepath.Join(dirA, "a.txt"), []byte("hello"), 0o600)
	_ = os.WriteFile(filepath.Join(dirB, "a.txt"), []byte("world"), 0o600)

	st := config.DefaultSettings()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: dirA,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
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
	sh.ReviewState().SetRepoRoot("")

	tt := ui.NewTester(sh.View, 900, 640)
	defer tt.Close()
	tt.Frame()

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	select {
	case <-registered:
	case <-time.After(2 * time.Second):
		t.Fatal("desktop bridge did not register")
	}

	tab1 := sh.Workspace().ActiveTabID()
	tab2, err := sh.OpenBotWorkerTerminal("", "", dirB, true)
	if err != nil {
		t.Fatalf("open second tab: %v", err)
	}
	sh.ReviewState().SetRepoRoot("")
	tt.Frame()

	done := make(chan struct{})
	var firstErr atomic.Value
	var wg sync.WaitGroup
	reqs := []control.UIActionRequest{
		{Kind: control.UIActionFileOpen, Path: "a.txt"},
		{Kind: control.UIActionFileDiff, Path: "a.txt"},
		{Kind: control.UIActionFileOpenChanged},
	}
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				var out any
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				err := srv.CallDesktop(ctx, rpcv1.MethodDesktopUIExecute, reqs[(i+worker)%len(reqs)], &out)
				cancel()
				if err != nil {
					firstErr.CompareAndSwap(nil, err.Error())
				}
			}
		}(w)
	}
	go func() {
		wg.Wait()
		close(done)
	}()

	for i := 0; ; i++ {
		select {
		case <-done:
			if errVal := firstErr.Load(); errVal != nil {
				t.Fatalf("DesktopBridge file action failed: %v", errVal)
			}
			return
		default:
			if i%2 == 0 {
				_ = sh.SelectTab(tab1)
			} else {
				_ = sh.SelectTab(tab2)
			}
			if i%3 == 0 {
				sh.ReviewState().SetRepoRoot(dirA)
			} else {
				sh.ReviewState().SetRepoRoot("")
			}
			tt.Frame()
		}
	}
}

func TestChatWiringC4_QueueRollbackClearAllHandoffOptGenAndWarehouseSeq(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c4-chat-wiring"})
	defer srv.CloseConnections()

	var (
		mu             sync.Mutex
		queueItems     = []string{"m1", "m2"}
		m1ListStarted  = make(chan struct{})
		m2ListDone     = make(chan struct{})
		failResume     atomic.Bool
		handoffN       atomic.Int32
		handoff1Start  = make(chan struct{})
		releaseH1      = make(chan struct{})
		handoff4Start  = make(chan struct{})
		releaseH4      = make(chan struct{})
		sessionUpdates []map[string]any
		tplStarted     = make(chan struct{})
		releaseTpl     = make(chan struct{})
	)
	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"queue_pause": map[string]any{"paused": true, "reason": "stopped"},
		}, nil
	})
	srv.Register(rpcv1.MethodChatQueueResume, func(_ context.Context, _ json.RawMessage) (any, error) {
		if failResume.Load() {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "resume rejected"}
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatQueueRemove, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			MessageID string `json:"message_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.MessageID == "m2" {
			<-m1ListStarted
		}
		mu.Lock()
		var next []string
		for _, id := range queueItems {
			if id != p.MessageID {
				next = append(next, id)
			}
		}
		queueItems = next
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		snap := append([]string(nil), queueItems...)
		mu.Unlock()
		if len(snap) == 1 {
			select {
			case <-m1ListStarted:
			default:
				close(m1ListStarted)
			}
			<-m2ListDone
			time.Sleep(35 * time.Millisecond)
		}
		cards := make([]map[string]any, 0, len(snap))
		for _, id := range snap {
			cards = append(cards, map[string]any{
				"message_id":   id,
				"payload_json": `{"text":"msg ` + id + `"}`,
			})
		}
		if len(snap) == 0 {
			select {
			case <-m2ListDone:
			default:
				close(m2ListDone)
			}
		}
		return map[string]any{"queue_revision": "r1", "cards": cards}, nil
	})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			AgentKind string `json:"agent_kind"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{
			"models": []map[string]any{{
				"id":             p.AgentKind + "-m1",
				"display_name":   p.AgentKind + " M1",
				"efforts":        []string{"low", "medium", "high"},
				"default_effort": "medium",
				"supports_fast":  true,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(_ context.Context, _ json.RawMessage) (any, error) {
		switch handoffN.Add(1) {
		case 1:
			close(handoff1Start)
			<-releaseH1
			return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "slow handoff 1 failed"}
		case 4:
			close(handoff4Start)
			<-releaseH4
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sessionUpdates = append(sessionUpdates, p)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodCanvasCreate, func(_ context.Context, _ json.RawMessage) (any, error) {
		close(tplStarted)
		<-releaseTpl
		return map[string]any{
			"id": "c-old", "bot_id": "bot-1", "session_id": "bot-bot-1-default",
			"title": "Old Template", "openui_source": `root = Text("old")`,
		}, nil
	})
	srv.Register(rpcv1.MethodCanvasGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"id": "c-new", "bot_id": "bot-1", "session_id": "bot-bot-1-default",
			"title": "New Canvas", "openui_source": `root = Text("new")`,
		}, nil
	})
	srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"canvases": []bothome.CanvasSummary{}}, nil
	})

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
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
	sh.ADE().EnableBots(nil)
	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tabID := sh.OpenBotChatTab("bot-1", "default", "Bot 1", true)
	sess := sh.ChatSessionForTab(tabID)
	sess.AgentID.Set("codex")
	sess.AgentLabel.Set("Codex")
	sess.ModelID.Set("codex-m1")
	sess.ModelLabel.Set("codex M1")
	sess.Queue.Set([]chatui.QueuedMessage{
		{ID: "m1", Text: "msg m1"},
		{ID: "m2", Text: "msg m2"},
	})
	sess.QueuePause.Set(chatui.QueuePauseState{Paused: true, Reason: "stopped"})

	tt := ui.NewTester(sh.View, 1000, 720)
	defer tt.Close()
	tt.Frame()

	failResume.Store(true)
	if err := tt.Click("Resume queue"); err != nil {
		t.Fatalf("click Resume queue: %v", err)
	}
	waitUntil(t, func() bool {
		tt.Frame()
		return sess.Notice.Peek() != ""
	})
	if !sess.QueuePause.Peek().Paused {
		t.Fatalf("failed chat.queue.resume did not resync QueuePause.Paused=true")
	}

	sess.Notice.Set("")
	if err := tt.Click("Clear all queued"); err != nil {
		t.Fatalf("click Clear all queued: %v", err)
	}
	for i := 0; i < 12; i++ {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	if got := len(sess.Queue.Peek()); got != 0 {
		t.Fatalf("Clear all resurrected %d queued items: %+v", got, sess.Queue.Peek())
	}

	actions := sh.chatActionsFor(sess, "")
	actions.SetModel("claude", "", "medium", false)
	<-handoff1Start
	actions.SetModel("codex", "", "medium", false)
	actions.SetModel("claude", "", "medium", false)
	waitUntil(t, func() bool {
		tt.Frame()
		return handoffN.Load() >= 3
	})
	close(releaseH1)
	for i := 0; i < 8; i++ {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	if sess.AgentID.Peek() != "claude" || sess.Notice.Peek() != "" {
		t.Fatalf("stale handoff #1 rolled back newer agent or set notice: agent=%q notice=%q",
			sess.AgentID.Peek(), sess.Notice.Peek())
	}

	mu.Lock()
	sessionUpdates = nil
	mu.Unlock()
	actions.SetModel("codex", "codex-m1", "low", false)
	<-handoff4Start
	actions.SetModel("codex", "codex-m1", "high", false)
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sessionUpdates) >= 1
	})
	close(releaseH4)
	time.Sleep(40 * time.Millisecond)
	tt.Frame()
	mu.Lock()
	for _, upd := range sessionUpdates {
		if eff, ok := upd["effort"]; ok && eff == "low" {
			t.Fatalf("stale handoff follow-up chat.session.update clobbered newer effort: %+v", sessionUpdates)
		}
	}
	mu.Unlock()

	sh.openWarehouseTemplate("tpl-slow", "bot-1", sess.SessionID, false)
	<-tplStarted
	sh.selectCanvasAsync(sess, "c-new")
	waitUntil(t, func() bool {
		tt.Frame()
		return sess.CanvasID.Peek() == "c-new"
	})
	close(releaseTpl)
	waitUntil(t, func() bool {
		tt.Frame()
		for _, c := range sess.CanvasList.Peek() {
			if c.ID == "c-old" {
				return true
			}
		}
		return false
	})
	if got := sess.CanvasID.Peek(); got != "c-new" {
		t.Fatalf("stale openWarehouseTemplate clobbered active canvas: got %q, want c-new", got)
	}
}

func TestChatWiringC5_QueueSeqGuardsWireSyncAndHydration(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c5-queue-seq"})
	defer srv.CloseConnections()

	var (
		mu             sync.Mutex
		queueItems     = []string{"m1", "m2"}
		paused         = true
		firstListStart = make(chan struct{})
		releaseFirst   = make(chan struct{})
		histStart      = make(chan struct{})
		releaseHist    = make(chan struct{})
		blockHist      atomic.Bool
		listCalls      atomic.Int32
		removeCalls    atomic.Int32
		resumeCalls    atomic.Int32
	)
	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		_ = srv.SubscribeConn(ctx, "chat:"+p.SessionID)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		p := paused
		mu.Unlock()
		reason := ""
		if p {
			reason = "stopped"
		}
		return map[string]any{
			"queue_pause": map[string]any{"paused": p, "reason": reason},
		}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		if blockHist.Load() {
			close(histStart)
			<-releaseHist
		}
		return map[string]any{"has_more_before": false, "items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"prompts": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatQueueResume, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		paused = false
		mu.Unlock()
		resumeCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatQueueRemove, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			MessageID string `json:"message_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		var next []string
		for _, id := range queueItems {
			if id != p.MessageID {
				next = append(next, id)
			}
		}
		queueItems = next
		mu.Unlock()
		removeCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		n := listCalls.Add(1)
		mu.Lock()
		snap := append([]string(nil), queueItems...)
		mu.Unlock()
		if n == 1 {
			close(firstListStart)
			<-releaseFirst
		}
		cards := make([]map[string]any, 0, len(snap))
		for _, id := range snap {
			cards = append(cards, map[string]any{
				"message_id":   id,
				"payload_json": `{"text":"msg ` + id + `"}`,
			})
		}
		return map[string]any{"queue_revision": "r1", "cards": cards}, nil
	})

	st := config.DefaultSettings()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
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

	tabID := sh.OpenChatTab("C5 Queue")
	sess := sh.ChatSessionForTab(tabID)
	sess.Queue.Set([]chatui.QueuedMessage{
		{ID: "m1", Text: "msg m1"},
		{ID: "m2", Text: "msg m2"},
	})
	sess.QueuePause.Set(chatui.QueuePauseState{Paused: true, Reason: "stopped"})

	tt := ui.NewTester(sh.View, 1000, 720)
	defer tt.Close()
	tt.Frame()

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	_ = srv.NotifyTopic("chat:"+sess.SessionID, rpcv1.MethodChatEvent, map[string]any{
		"session_id": sess.SessionID,
		"event": journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       "ep-1",
			TurnRunning: false,
			Items: []journal.WireItem{{
				ItemID:         "turn-1",
				TurnItemID:     "turn-1",
				Kind:           journal.ItemKindTurn,
				LifecycleState: "interrupted",
			}},
		},
	})
	waitUntil(t, func() bool {
		tt.Frame()
		select {
		case <-firstListStart:
			return true
		default:
			return false
		}
	})

	if err := tt.Click("Resume queue"); err != nil {
		t.Fatalf("click Resume queue: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Clear all queued"); err != nil {
		t.Fatalf("click Clear all queued: %v", err)
	}
	waitUntil(t, func() bool {
		tt.Frame()
		return removeCalls.Load() >= 2 && len(sess.Queue.Peek()) == 0 && !sess.QueuePause.Peek().Paused
	})

	close(releaseFirst)
	for i := 0; i < 10; i++ {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	if len(sess.Queue.Peek()) != 0 || sess.QueuePause.Peek().Paused {
		t.Fatalf("stale runChatQueueSyncOnce clobbered queue/pause: queue=%+v pause=%+v",
			sess.Queue.Peek(), sess.QueuePause.Peek())
	}

	mu.Lock()
	paused = true
	mu.Unlock()
	sess.QueuePause.Set(chatui.QueuePauseState{Paused: true, Reason: "stopped"})
	blockHist.Store(true)
	hydDone := make(chan struct{})
	go func() {
		defer close(hydDone)
		sh.hydrateChatHistoryForBotAsync(sess, "")
	}()
	waitUntil(t, func() bool {
		tt.Frame()
		select {
		case <-histStart:
			return true
		default:
			return false
		}
	})

	beforeResume := resumeCalls.Load()
	sh.chatActionsFor(sess, "").ResumeQueue()
	waitUntil(t, func() bool {
		tt.Frame()
		return resumeCalls.Load() > beforeResume && !sess.QueuePause.Peek().Paused
	})
	close(releaseHist)
	<-hydDone
	for i := 0; i < 6; i++ {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	if sess.QueuePause.Peek().Paused {
		t.Fatalf("stale hydrateChatHistoryForBotAsync clobbered resumed QueuePause: %+v", sess.QueuePause.Peek())
	}
}

func TestChatWiringC5_SameAgentOptionTweakPreservesFailedHandoffRollbackAndNotice(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c5-handoff-optgen"})
	defer srv.CloseConnections()

	var (
		handoffStart = make(chan struct{})
		releaseHF    = make(chan struct{})
		updateCalls  atomic.Int32
	)
	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			AgentKind string `json:"agent_kind"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{
			"models": []map[string]any{{
				"id":             p.AgentKind + "-m1",
				"display_name":   p.AgentKind + " M1",
				"efforts":        []string{"low", "medium", "high"},
				"default_effort": "medium",
				"supports_fast":  true,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(_ context.Context, _ json.RawMessage) (any, error) {
		close(handoffStart)
		<-releaseHF
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "pi lacks approval support"}
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, _ json.RawMessage) (any, error) {
		updateCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})

	st := config.DefaultSettings()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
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

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	tabID := sh.OpenChatTab("C5 Handoff")
	sess := sh.ChatSessionForTab(tabID)
	sess.AgentID.Set("codex")
	sess.AgentLabel.Set("Codex")
	sess.ModelID.Set("codex-m1")
	sess.ModelLabel.Set("codex M1")
	sess.Effort.Set("medium")
	sess.FastMode.Set(false)

	tt := ui.NewTester(sh.View, 1000, 720)
	defer tt.Close()
	tt.Frame()

	actions := sh.chatActionsFor(sess, "")
	actions.SetModel("claude", "claude-m1", "medium", false)
	<-handoffStart
	actions.SetModel("claude", "claude-m1", "medium", true)
	waitUntil(t, func() bool {
		tt.Frame()
		return updateCalls.Load() >= 1
	})

	close(releaseHF)
	waitUntil(t, func() bool {
		tt.Frame()
		return sess.AgentID.Peek() == "codex" && sess.Notice.Peek() != ""
	})
	if sess.ModelID.Peek() != "codex-m1" || sess.FastMode.Peek() {
		t.Fatalf("failed handoff rollback did not restore model/fast: model=%q fast=%v",
			sess.ModelID.Peek(), sess.FastMode.Peek())
	}
}

func TestChatWiringC5_CanvasSyncAndDeleteAdvanceActiveSeq(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c5-canvas-seq"})
	defer srv.CloseConnections()

	var (
		registered  = make(chan struct{})
		getStarted  = make(chan struct{})
		releaseGet  = make(chan struct{})
		undoStarted = make(chan struct{})
		releaseUndo = make(chan struct{})
	)
	srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		_ = json.Unmarshal(raw, &p)
		if _, err := srv.RegisterDesktop(ctx, p.HostID, p.Capabilities); err != nil {
			return nil, err
		}
		select {
		case <-registered:
		default:
			close(registered)
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"canvases": []bothome.CanvasSummary{}}, nil
	})
	srv.Register(rpcv1.MethodCanvasGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		close(getStarted)
		<-releaseGet
		return map[string]any{
			"id": "c-stale", "bot_id": "bot-1", "session_id": "bot-bot-1-default",
			"title": "Stale Canvas", "openui_source": `root = Text("stale")`,
		}, nil
	})
	srv.Register(rpcv1.MethodCanvasUndo, func(_ context.Context, _ json.RawMessage) (any, error) {
		close(undoStarted)
		<-releaseUndo
		return map[string]any{
			"id": "c-push", "bot_id": "bot-1", "session_id": "bot-bot-1-default",
			"title": "Undone Deleted", "openui_source": `root = Text("undone")`,
		}, nil
	})

	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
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
	sh.ADE().EnableBots(nil)

	tt := ui.NewTester(sh.View, 1000, 720)
	defer tt.Close()
	tt.Frame()

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	select {
	case <-registered:
	case <-time.After(2 * time.Second):
		t.Fatal("desktop bridge did not register")
	}

	tabID := sh.OpenBotChatTab("bot-1", "default", "Bot 1", true)
	sess := sh.ChatSessionForTab(tabID)
	tt.Frame()

	sess.OnCanvasSelect("c-stale")
	<-getStarted

	pushDone := make(chan error, 1)
	go func() {
		var out any
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		pushDone <- srv.CallDesktop(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
			"open":       true,
			"bot_id":     "bot-1",
			"session_id": sess.SessionID,
			"canvas": bothome.CanvasRecord{
				ID:           "c-push",
				BotID:        "bot-1",
				SessionID:    sess.SessionID,
				Title:        "Pushed Canvas",
				OpenUISource: `root = Text("pushed")`,
			},
		}, &out)
	}()
	waitUntil(t, func() bool {
		tt.Frame()
		select {
		case err := <-pushDone:
			if err != nil {
				t.Fatalf("CallDesktop canvas.sync: %v", err)
			}
			return true
		default:
			return false
		}
	})
	if got := sess.CanvasID.Peek(); got != "c-push" {
		t.Fatalf("expected c-push active, got %q", got)
	}

	close(releaseGet)
	for i := 0; i < 10; i++ {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	if got := sess.CanvasID.Peek(); got != "c-push" {
		t.Fatalf("stale selectCanvasAsync clobbered daemon-pushed c-push: got %q", got)
	}

	sess.OnCanvasUndo("c-push")
	<-undoStarted

	delDone := make(chan error, 1)
	go func() {
		var out any
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		delDone <- srv.CallDesktop(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
			"bot_id":     "bot-1",
			"session_id": sess.SessionID,
			"deleted_id": "c-push",
		}, &out)
	}()
	waitUntil(t, func() bool {
		tt.Frame()
		select {
		case err := <-delDone:
			if err != nil {
				t.Fatalf("CallDesktop canvas.sync delete: %v", err)
			}
			return true
		default:
			return false
		}
	})
	if got := sess.CanvasID.Peek(); got != "" || sess.CanvasOpen.Peek() {
		t.Fatalf("expected deleted canvas cleared, got id=%q open=%v", got, sess.CanvasOpen.Peek())
	}

	close(releaseUndo)
	for i := 0; i < 10; i++ {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	if got := sess.CanvasID.Peek(); got != "" || sess.CanvasOpen.Peek() {
		t.Fatalf("stale undoCanvasAsync resurrected deleted canvas: id=%q open=%v", got, sess.CanvasOpen.Peek())
	}
}

func TestChatWiringC6_StaleModelsAgentRefreshesOnSlashModelAndSwitchAgent(t *testing.T) {
	loadGhosttyForTest(t)

	var (
		mu             sync.Mutex
		requestedAgent []string
	)
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c6-model-picker"})
	defer srv.CloseConnections()

	srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		_ = json.Unmarshal(raw, &p)
		_, _ = srv.RegisterDesktop(ctx, p.HostID, p.Capabilities)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			AgentKind string `json:"agent_kind"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		requestedAgent = append(requestedAgent, p.AgentKind)
		mu.Unlock()
		if p.AgentKind == "codex" {
			return map[string]any{
				"models": []map[string]any{
					{"id": "gpt-5.4", "display_name": "GPT-5.4", "efforts": []string{"low", "medium", "high"}},
				},
			}, nil
		}
		return map[string]any{
			"models": []map[string]any{
				{"id": "claude-sonnet", "display_name": "Claude Sonnet"},
			},
		}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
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

	tt := ui.NewTester(sh.View, 1000, 720)
	defer tt.Close()
	tt.Frame()

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	tabID := sh.OpenChatTab("")
	sess := sh.ChatSessionForTab(tabID)
	tt.Frame()

	sess.AgentID.Set("codex")
	actions := sh.chatActionsFor(sess, "")

	countCodexRequests := func() int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, a := range requestedAgent {
			if a == "codex" {
				n++
			}
		}
		return n
	}

	before := countCodexRequests()
	sess.ModelsAgent.Set("claude")
	sess.ModelsLoading.Set(false)
	sess.Models.Set([]chatui.ModelChoice{{AgentID: "claude", ModelID: "claude-sonnet", ModelLabel: "Claude Sonnet"}})
	sess.ModelPickerOpen.Set(false)

	actions.Send(chatui.SendPayload{Text: "/model"})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return countCodexRequests() > before && sess.ModelsAgent.Peek() == "codex" &&
			!sess.ModelsLoading.Peek() && len(sess.Models.Peek()) == 1 && sess.Models.Peek()[0].ModelID == "gpt-5.4"
	}) {
		t.Fatalf("/model did not refresh stale ModelsAgent: open=%v agent=%q loading=%v models=%+v",
			sess.ModelPickerOpen.Peek(), sess.ModelsAgent.Peek(), sess.ModelsLoading.Peek(), sess.Models.Peek())
	}

	before = countCodexRequests()
	sess.ModelsAgent.Set("claude")
	sess.ModelsLoading.Set(false)
	sess.Models.Set([]chatui.ModelChoice{{AgentID: "claude", ModelID: "claude-sonnet", ModelLabel: "Claude Sonnet"}})
	sess.ModelPickerOpen.Set(false)

	actions.SwitchAgent()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return countCodexRequests() > before && sess.ModelsAgent.Peek() == "codex" &&
			!sess.ModelsLoading.Peek() && len(sess.Models.Peek()) == 1 && sess.Models.Peek()[0].ModelID == "gpt-5.4"
	}) {
		t.Fatalf("SwitchAgent did not refresh stale ModelsAgent: open=%v agent=%q loading=%v models=%+v",
			sess.ModelPickerOpen.Peek(), sess.ModelsAgent.Peek(), sess.ModelsLoading.Peek(), sess.Models.Peek())
	}

	before = countCodexRequests()
	sess.ModelsAgent.Set("claude")
	sess.ModelsLoading.Set(true)
	sess.Models.Set(nil)
	sess.ModelPickerOpen.Set(false)

	actions.SwitchAgent()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return countCodexRequests() > before && sess.ModelsAgent.Peek() == "codex" &&
			!sess.ModelsLoading.Peek() && len(sess.Models.Peek()) == 1 && sess.Models.Peek()[0].ModelID == "gpt-5.4"
	}) {
		t.Fatalf("SwitchAgent during cross-agent load did not refresh codex: open=%v agent=%q loading=%v models=%+v",
			sess.ModelPickerOpen.Peek(), sess.ModelsAgent.Peek(), sess.ModelsLoading.Peek(), sess.Models.Peek())
	}
}

func TestChatWiringC7_DefaultEmptyAgentSetModelUsesUpdateAndRollsBackHandoff(t *testing.T) {
	loadGhosttyForTest(t)

	var (
		mu              sync.Mutex
		lastUpdateModel string
		updateCalls     atomic.Int32
		handoffCalls    atomic.Int32
	)
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "c7-default-agent-setmodel"})
	defer srv.CloseConnections()

	srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		_ = json.Unmarshal(raw, &p)
		_, _ = srv.RegisterDesktop(ctx, p.HostID, p.Capabilities)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			AgentKind string `json:"agent_kind"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{
			"models": []map[string]any{{
				"id":           p.AgentKind + "-m1",
				"display_name": p.AgentKind + " M1",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		lastUpdateModel = p.Model
		mu.Unlock()
		updateCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionHandoff, func(_ context.Context, _ json.RawMessage) (any, error) {
		handoffCalls.Add(1)
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "pi lacks approval support"}
	})

	st := config.DefaultSettings()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		Settings:    &st,
		ConnFactory: pipeConnFactory,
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

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tabSame := sh.OpenChatTab("C7 Same Agent")
	sessSame := sh.ChatSessionForTab(tabSame)
	if sessSame.AgentID.Peek() != "" {
		t.Fatalf("precondition failed: expected empty AgentID on default tab, got %q", sessSame.AgentID.Peek())
	}

	tt := ui.NewTester(sh.View, 1000, 720)
	defer tt.Close()
	tt.Frame()

	sh.chatActionsFor(sessSame, "").SetModel("codex", "gpt-5.4", "high", true)
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return updateCalls.Load() == 1 }) {
		t.Fatalf("same-agent codex SetModel on default tab did not call chat.session.update: updates=%d handoffs=%d",
			updateCalls.Load(), handoffCalls.Load())
	}
	mu.Lock()
	gotModel := lastUpdateModel
	mu.Unlock()
	if handoffCalls.Load() != 0 || gotModel != "gpt-5.4" || sessSame.AgentID.Peek() != "codex" {
		t.Fatalf("expected chat.session.update only for codex model, got handoffs=%d model=%q agent=%q",
			handoffCalls.Load(), gotModel, sessSame.AgentID.Peek())
	}

	tabFail := sh.OpenChatTab("C7 Handoff Fail")
	sessFail := sh.ChatSessionForTab(tabFail)
	tt.Frame()
	if sessFail.AgentID.Peek() != "" {
		t.Fatalf("precondition failed: expected empty AgentID on second default tab, got %q", sessFail.AgentID.Peek())
	}

	sh.chatActionsFor(sessFail, "").SetModel("pi", "pi-m1", "medium", false)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return handoffCalls.Load() == 1 && sessFail.AgentID.Peek() == "codex" && sessFail.Notice.Peek() != ""
	}) {
		t.Fatalf("failed handoff on default tab did not roll back to codex: handoffs=%d agent=%q model=%q notice=%q",
			handoffCalls.Load(), sessFail.AgentID.Peek(), sessFail.ModelID.Peek(), sessFail.Notice.Peek())
	}
	if sessFail.AgentLabel.Peek() != "Codex" || sessFail.ModelID.Peek() != "" ||
		sessFail.ModelLabel.Peek() != "Default" || sessFail.Effort.Peek() != "" || sessFail.FastMode.Peek() {
		t.Fatalf("rollback left inconsistent fields: label=%q model=%q modelLabel=%q effort=%q fast=%v",
			sessFail.AgentLabel.Peek(), sessFail.ModelID.Peek(), sessFail.ModelLabel.Peek(),
			sessFail.Effort.Peek(), sessFail.FastMode.Peek())
	}
}

func TestPiSlashPickerHidesPlanUsesSkillPrefixAndAppliesLiveCommands(t *testing.T) {
	wsDir := t.TempDir()
	skDir := filepath.Join(wsDir, ".agents", "skills", "custom-check")
	if err := os.MkdirAll(skDir, 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\ndescription: Custom check\n---\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	sh, err := NewShell(ShellConfig{DataDir: t.TempDir(), TerminalDir: wsDir})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sess := chatui.NewSessionState("s-pi-slash", "Pi Slash")
	sess.AgentID.Set("pi")
	sh.setChatSessionBinding(sess.SessionID, tabWorkspaceBinding{WorkspaceDir: wsDir})

	items := sh.buildSlashPickerItems(sess, wsDir)
	var sawPlan, sawCompact, sawPiSkill bool
	for _, it := range items {
		switch it.Label {
		case "/plan":
			sawPlan = true
		case "/compact":
			sawCompact = true
		case "/skill:custom-check":
			sawPiSkill = true
		}
	}
	if sawPlan || !sawCompact || !sawPiSkill {
		t.Fatalf("Pi fallback slash items mismatch: sawPlan=%v sawCompact=%v sawPiSkill=%v items=%+v",
			sawPlan, sawCompact, sawPiSkill, items)
	}

	sess.Picker.Mode.Set(chatui.PickerSlash)
	sess.Picker.Query.Set("cont")
	sess.Picker.Open.Set(true)
	sh.applyLiveSlashCommands(sess, `[{"name":"context","description":"Inspect context","source":"extension"}]`)
	got := sess.Picker.Items.Peek()
	foundCtx := false
	for _, it := range got {
		if it.Label == "/context" && it.Kind == "extension" {
			foundCtx = true
		}
	}
	if !foundCtx {
		t.Fatalf("applyLiveSlashCommands did not refresh open slash picker: got %+v", got)
	}

	fakeGemini := t.TempDir()
	t.Setenv("GEMINI_DIR", fakeGemini)
	mustWriteSkill := func(relDir, body string) {
		t.Helper()
		dir := filepath.Join(fakeGemini, relDir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
			t.Fatalf("write SKILL.md: %v", err)
		}
	}
	mustWriteSkill(filepath.Join("antigravity-cli", "builtin", "skills", "native_swarm"),
		"---\nname: swarm\ndescription: >-\n  Run a swarm of agents\n  in parallel.\n---\n")
	mustWriteSkill(filepath.Join("antigravity-cli", "builtin", "skills", "native_swarm_coordination"),
		"---\nname: swarm\ndescription: Duplicate swarm\n---\n")
	mustWriteSkill(filepath.Join("antigravity-cli", "builtin", "skills", "swarm_monitor"),
		"---\nname: swarm_monitor\ndescription: Internal monitor\ndisable-slash-command: true\n---\n")
	mustWriteSkill(filepath.Join("config", "plugins", "enabled-plug", "skills", "code-review"),
		"---\nname: code-review\ndescription: Review code\n---\n")
	mustWriteSkill(filepath.Join("config", "plugins", "disabled-plug", "skills", "hidden-plug"),
		"---\nname: hidden-plug\ndescription: Disabled plugin skill\n---\n")
	cfgPath := filepath.Join(fakeGemini, "config", "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"plugins":{"disabled-plug":{"enabled":false},"enabled-plug":{"enabled":true}}}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	agySess := chatui.NewSessionState("s-agy-slash", "AGY Slash")
	agySess.AgentID.Set("agy")
	sh.setChatSessionBinding(agySess.SessionID, tabWorkspaceBinding{WorkspaceDir: wsDir})
	agyItems := sh.buildSlashPickerItems(agySess, wsDir)
	var swarmItem *chatui.PickerItem
	var sawMonitor, sawDisabled, sawEnabled bool
	for i := range agyItems {
		it := agyItems[i]
		switch it.Label {
		case "/swarm":
			cp := it
			swarmItem = &cp
		case "/swarm_monitor":
			sawMonitor = true
		case "/hidden-plug":
			sawDisabled = true
		case "/code-review":
			sawEnabled = true
		}
	}
	if swarmItem == nil || !strings.Contains(swarmItem.Detail, "Run a swarm of agents in parallel.") {
		t.Fatalf("cold agy slash picker must include /swarm with folded description: got=%+v all=%+v", swarmItem, agyItems)
	}
	if sawMonitor || sawDisabled || !sawEnabled {
		t.Fatalf("agy local skill filter mismatch: monitor=%v disabled=%v enabled=%v", sawMonitor, sawDisabled, sawEnabled)
	}

	sh.applyLiveSlashCommands(agySess, `[{"name":"swarm","description":"Live swarm","source":"skill"},{"name":"goal","description":"Run goal"}]`)
	sibling := chatui.NewSessionState("s-agy-slash-2", "AGY Sibling")
	sibling.AgentID.Set("antigravity")
	sh.setChatSessionBinding(sibling.SessionID, tabWorkspaceBinding{WorkspaceDir: wsDir})
	sibItems := sh.buildSlashPickerItems(sibling, wsDir)
	var sawGoal bool
	for _, it := range sibItems {
		if it.Label == "/goal" {
			sawGoal = true
		}
	}
	if !sawGoal {
		t.Fatalf("live agy commands must share across agy/antigravity alias sibling tabs: %+v", sibItems)
	}

	agySess.Picker.Mode.Set(chatui.PickerSlash)
	agySess.Picker.Query.Set("goal")
	agySess.Picker.SelectedIndex.Set(9)
	agySess.Picker.Open.Set(true)
	sh.applyLiveSlashCommands(agySess, `[{"name":"goal","description":"Run goal"}]`)
	if gotIdx := agySess.Picker.SelectedIndex.Peek(); gotIdx != 0 {
		t.Fatalf("applyLiveSlashCommands must clamp out-of-range SelectedIndex to 0, got %d", gotIdx)
	}

	cursorSess := chatui.NewSessionState("s-cursor-slash", "Cursor Slash")
	cursorSess.AgentID.Set("cursor")
	for _, it := range sh.buildSlashPickerItems(cursorSess, wsDir) {
		if it.Label == "/plan" || it.Label == "/compact" {
			t.Fatalf("cursor slash picker must not advertise unsupported %s command", it.Label)
		}
	}

	claudeSkillDir := filepath.Join(wsDir, ".claude", "skills", "ship-check")
	if err := os.MkdirAll(claudeSkillDir, 0o755); err != nil {
		t.Fatalf("mkdir claude skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(claudeSkillDir, "SKILL.md"),
		[]byte("---\nname: ship-check\ndescription: Verify release readiness\n---\n"), 0o644); err != nil {
		t.Fatalf("write claude skill: %v", err)
	}
	claudeSess := chatui.NewSessionState("s-claude-slash", "Claude Slash")
	claudeSess.AgentID.Set("claude")
	var sawClaudeSkill, sawClaudePlan, sawClaudeCompact bool
	for _, it := range sh.buildSlashPickerItems(claudeSess, wsDir) {
		switch it.Label {
		case "/ship-check":
			sawClaudeSkill = true
		case "/plan":
			sawClaudePlan = true
		case "/compact":
			sawClaudeCompact = true
		}
	}
	if !sawClaudeSkill || !sawClaudePlan || !sawClaudeCompact {
		t.Fatalf("claude slash picker missing expected entries: skill=%v plan=%v compact=%v",
			sawClaudeSkill, sawClaudePlan, sawClaudeCompact)
	}

	wslBotSess := chatui.NewSessionState("bot-bot-wsl123-default", "WSL Bot")
	wslBotSess.IsBotSession = true
	sh.setChatSessionBinding(wslBotSess.SessionID, tabWorkspaceBinding{
		EnvID:        "wsl:Ubuntu-24.04-F",
		WorkspaceDir: "/home/xu/neowarp/bot/bot-wsl123",
	})
	if got := sh.chatSessionWSLDistro(wslBotSess); got != "Ubuntu-24.04-F" {
		t.Fatalf("chatSessionWSLDistro(binding.EnvID) = %q, want Ubuntu-24.04-F", got)
	}
	wslBotSess2 := chatui.NewSessionState("bot-bot-wsl456-default", "WSL Bot 2")
	wslBotSess2.IsBotSession = true
	wslBotSess2.EnvID.Set("wsl:Ubuntu-24.04-F")
	if got := sh.chatSessionWSLDistro(wslBotSess2); got != "Ubuntu-24.04-F" {
		t.Fatalf("chatSessionWSLDistro(sess.EnvID) = %q, want Ubuntu-24.04-F", got)
	}
	sh.cacheBotRecord(rpcv1.BotRecord{
		ID:         "bot-wsl789",
		EnvID:      "wsl:Ubuntu-24.04-F",
		WorkingDir: "/home/xu/neowarp/bot/bot-wsl789",
		Folder:     filepath.Join(wsDir, "bot-wsl789"),
	})
	wslBotSess3 := chatui.NewSessionState("bot-bot-wsl789-default", "WSL Bot 3")
	wslBotSess3.IsBotSession = true
	if got := sh.chatSessionWSLDistro(wslBotSess3); got != "Ubuntu-24.04-F" {
		t.Fatalf("chatSessionWSLDistro(cachedBotRecord) = %q, want Ubuntu-24.04-F", got)
	}
	if got := sh.chatSessionWorkspaceDir(wslBotSess3); got != "/home/xu/neowarp/bot/bot-wsl789" {
		t.Fatalf("chatSessionWorkspaceDir(cachedBotRecord) = %q, want /home/xu/neowarp/bot/bot-wsl789", got)
	}

	kind, body, _, meta := mapWireStatusPresentation(journal.WireItem{
		Kind:        journal.ItemKindStatus,
		Role:        "system",
		PayloadJSON: `{"presentation":"compaction","text":"Context compacted (104.6k → 24.1k tokens)"}`,
	}, "Context compacted (104.6k → 24.1k tokens)")
	if kind != "compaction" || body != "" || meta != "104.6k → 24.1k tokens" {
		t.Fatalf("compaction presentation split = (%q, %q, %q), want (compaction, '', '104.6k → 24.1k tokens')",
			kind, body, meta)
	}
	cmpRow := chatui.NewMessageRow("cmp-anchor", "t-cmp", chatui.RoleSystem, "", false)
	cmpRow.NoticeKind = "compaction"
	if anchor := findTurnAnchorRow([]*chatui.MessageRow{cmpRow}, "t-cmp"); anchor != nil {
		t.Fatalf("findTurnAnchorRow must skip notice divider rows, got %+v", anchor)
	}
}

func TestAntigravityCommandToolSummaryRenderingAndActivityLabel(t *testing.T) {
	item := journal.WireItem{
		ItemID:         "tc-agy-1",
		Kind:           journal.ItemKindToolCall,
		ToolName:       "run_command",
		LifecycleState: "running",
		RawInput: json.RawMessage(
			`{"command":"rg -n SvgText desktop/","toolSummary":"Search declarative SVG implementation"}`,
		),
	}
	blk, ok := buildWireToolBlock(item)
	if !ok {
		t.Fatal("buildWireToolBlock returned false")
	}
	if blk.Summary != "Search declarative SVG implementation" {
		t.Fatalf("blk.Summary = %q, want toolSummary", blk.Summary)
	}
	if blk.Command != "rg -n SvgText desktop/" {
		t.Fatalf("blk.Command = %q, want full command preserved for drawer", blk.Command)
	}

	sh, err := NewShell(ShellConfig{DataDir: t.TempDir(), TerminalDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	lbl := sh.ADE().wireActivityLabel(journal.WireEvent{
		TurnRunning: true,
		Items:       []journal.WireItem{item},
	})
	if lbl != "Search declarative SVG implementation" {
		t.Fatalf("wireActivityLabel = %q, want toolSummary", lbl)
	}

	doneItem := journal.WireItem{
		ItemID:         "tc-agy-1",
		Kind:           journal.ItemKindToolCall,
		ToolName:       "run_command",
		LifecycleState: "completed",
		CreatedAt:      "2026-12-23T07:00:00Z",
		UpdatedAt:      "2026-12-23T07:00:14Z",
		RawInput:       json.RawMessage(`{"command":"rg -n SvgText desktop/"}`),
		OutputHead:     "matched 3 lines",
	}
	doneRow, ok := mapWireItemToChatRow(doneItem, false)
	if !ok || doneRow == nil {
		t.Fatal("mapWireItemToChatRow returned false for completed tool call")
	}
	if doneRow.CompletedAt.IsZero() || doneRow.DurationMs != 14000 {
		t.Fatalf("expected CompletedAt and 14000ms duration, got completed=%v durMs=%d",
			doneRow.CompletedAt, doneRow.DurationMs)
	}
	merged := mergeExistingToolBlocks([]chatui.ToolBlock{blk}, doneRow.Tools.Peek())
	if len(merged) != 1 || merged[0].Summary != "Search declarative SVG implementation" {
		t.Fatalf("mergeExistingToolBlocks overwrote toolSummary with raw command: %+v", merged)
	}
	if merged[0].DurationMs != 14000 || merged[0].Status != chatui.ToolStatusDone {
		t.Fatalf("merged completed tool lost duration/status: %+v", merged[0])
	}
}

func TestSelectingProjectSyncsLeftSidebarFilesRoot(t *testing.T) {
	initialDir := t.TempDir()
	alphaDir := t.TempDir()
	betaDir := t.TempDir()
	gammaDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(alphaDir, "alpha.go"), []byte("package alpha\n"), 0o644); err != nil {
		t.Fatalf("write alpha.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(betaDir, "beta.txt"), []byte("beta\n"), 0o644); err != nil {
		t.Fatalf("write beta.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gammaDir, "gamma.md"), []byte("# gamma\n"), 0o644); err != nil {
		t.Fatalf("write gamma.md: %v", err)
	}

	sh, err := NewShell(ShellConfig{DataDir: t.TempDir(), TerminalDir: initialDir})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.projectsState.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
		},
		Projects: []rpcv1.Project{
			{ID: "p-alpha", DisplayName: "Alpha"},
			{ID: "p-beta", DisplayName: "Beta"},
			{ID: "p-gamma", DisplayName: "Gamma"},
		},
		HostSetups: []rpcv1.ProjectHostSetup{
			{ProjectID: "p-alpha", EnvID: coreprojects.EnvLocalID, RootPath: alphaDir},
			{ProjectID: "p-beta", EnvID: coreprojects.EnvLocalID, RootPath: betaDir},
			{ProjectID: "p-gamma", EnvID: coreprojects.EnvLocalID, RootPath: gammaDir},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-alpha", ProjectID: "p-alpha", EnvID: coreprojects.EnvLocalID, Path: alphaDir, IsMain: true},
			{ID: "ws-beta", ProjectID: "p-beta", EnvID: coreprojects.EnvLocalID, Path: betaDir, IsMain: true},
		},
	})

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	sh.OpenLeftPane(LeftWorkspace)
	tt.Frame()

	if err := tt.Click("Project Alpha"); err != nil {
		t.Fatalf("click Project Alpha: %v", err)
	}
	tt.Frame()
	if got := sh.wb.filesModel.Root(); !strings.EqualFold(filepath.Clean(got), filepath.Clean(alphaDir)) {
		t.Fatalf("files root after selecting Alpha = %q, want %q", got, alphaDir)
	}
	if err := tt.Click("Sidebar Files"); err != nil {
		t.Fatalf("click Sidebar Files: %v", err)
	}
	tt.Frame()
	if !tt.HasText("alpha.go") {
		t.Fatalf("Files sidebar did not render Alpha files: texts=%v", tt.Texts())
	}

	if err := tt.Click("Sidebar Workspace"); err != nil {
		t.Fatalf("click Sidebar Workspace: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Project Gamma"); err != nil {
		t.Fatalf("click Project Gamma: %v", err)
	}
	tt.Frame()
	if got := sh.wb.filesModel.Root(); !strings.EqualFold(filepath.Clean(got), filepath.Clean(gammaDir)) {
		t.Fatalf("files root after selecting HostSetup-only Gamma = %q, want %q", got, gammaDir)
	}
	if err := tt.Click("Sidebar Files"); err != nil {
		t.Fatalf("click Sidebar Files for Gamma: %v", err)
	}
	tt.Frame()
	if !tt.HasText("gamma.md") {
		t.Fatalf("Files sidebar did not render Gamma files: texts=%v", tt.Texts())
	}

	sh.syncActiveWorkspaceFromBinding(tabWorkspaceBinding{
		ProjectID:    "p-beta",
		WorkspaceID:  "ws-uncached",
		EnvID:        coreprojects.EnvLocalID,
		WorkspaceDir: betaDir,
	}, "chat-beta")
	tt.Frame()
	if got := sh.wb.filesModel.Root(); !strings.EqualFold(filepath.Clean(got), filepath.Clean(betaDir)) {
		t.Fatalf("files root after binding fallback to Beta = %q, want %q", got, betaDir)
	}
	if !tt.HasText("beta.txt") {
		t.Fatalf("Files sidebar did not update to Beta files: texts=%v", tt.Texts())
	}
}

func TestSelectingWSLProjectLoadsFilesViaDaemonBrowseDir(t *testing.T) {
	initialDir := t.TempDir()
	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "local.go"), []byte("package local\n"), 0o644); err != nil {
		t.Fatalf("write local.go: %v", err)
	}

	const wslEnvID = "wsl:Ubuntu-24.04-F"
	const metisRoot = "/home/xu/project/harness/metis-pi/metis"

	srv := ipc.NewServer(ipc.ServerConfig{})
	var metisDeleted atomic.Bool
	var browsedMu sync.Mutex
	var browsed []string
	srv.Register(rpcv1.MethodEnvBrowseDir, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req rpcv1.EnvBrowseDirParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		browsedMu.Lock()
		browsed = append(browsed, req.EnvID+":"+req.Path)
		browsedMu.Unlock()
		switch req.Path {
		case metisRoot:
			entries := []rpcv1.DirEntry{
				{Name: "src", Path: metisRoot + "/src", IsDir: true},
				{Name: "README.md", Path: metisRoot + "/README.md", IsDir: false},
			}
			if !metisDeleted.Load() {
				entries = append(entries, rpcv1.DirEntry{Name: "stale-dir", Path: metisRoot + "/stale-dir", IsDir: true})
			}
			return rpcv1.EnvBrowseDirResult{
				EnvID:   req.EnvID,
				Path:    metisRoot,
				Entries: entries,
			}, nil
		case metisRoot + "/src":
			return rpcv1.EnvBrowseDirResult{
				EnvID: req.EnvID,
				Path:  metisRoot + "/src",
				Entries: []rpcv1.DirEntry{
					{Name: "metis_core.ts", Path: metisRoot + "/src/metis_core.ts", IsDir: false},
				},
			}, nil
		default:
			return rpcv1.EnvBrowseDirResult{EnvID: req.EnvID, Path: req.Path}, nil
		}
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: initialDir,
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

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-wsl-files"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	sh.wb.projectsState.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
			{ID: wslEnvID, Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04-F", WSLDistro: "Ubuntu-24.04-F"},
		},
		Projects: []rpcv1.Project{
			{ID: "p-local", DisplayName: "NeoWarp"},
			{ID: "p-metis", DisplayName: "metis"},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-local", ProjectID: "p-local", EnvID: coreprojects.EnvLocalID, Path: localDir, IsMain: true},
			{ID: "ws-metis", ProjectID: "p-metis", EnvID: wslEnvID, Path: metisRoot, IsMain: true},
		},
	})

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	sh.wb.filesPollInterval = 40 * time.Millisecond
	sh.OpenLeftPane(LeftWorkspace)
	tt.Frame()

	if err := tt.Click("Project metis"); err != nil {
		t.Fatalf("click Project metis: %v", err)
	}
	if err := tt.Click("Sidebar Files"); err != nil {
		t.Fatalf("click Sidebar Files: %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.wb.filesModel.Root() == metisRoot && tt.HasText("README.md") && tt.HasText("src") && tt.HasText("stale-dir")
	}) {
		t.Fatalf("WSL project metis files did not load in Files sidebar: root=%q texts=%v",
			sh.wb.filesModel.Root(), tt.Texts())
	}

	metisDeleted.Store(true)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return !tt.HasText("stale-dir")
	}) {
		t.Fatalf("externally deleted WSL directory stale-dir did not auto-refresh away: texts=%v", tt.Texts())
	}

	if err := tt.Click("src"); err != nil {
		t.Fatalf("expand WSL subfolder src: %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("metis_core.ts")
	}) {
		t.Fatalf("expanding WSL subfolder src did not load metis_core.ts: texts=%v", tt.Texts())
	}

	if runtime.GOOS == "windows" {
		winPath, ok := sh.resolveFilesNativePath(files.VisibleRow{FullPath: metisRoot + "/README.md"})
		wantWin := `\\wsl.localhost\Ubuntu-24.04-F\home\xu\project\harness\metis-pi\metis\README.md`
		if !ok || !strings.EqualFold(winPath, wantWin) {
			t.Fatalf("resolveFilesNativePath(WSL) = (%q, %v), want (%q, true)", winPath, ok, wantWin)
		}
	}

	if err := tt.Click("Sidebar Workspace"); err != nil {
		t.Fatalf("click Sidebar Workspace: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Project NeoWarp"); err != nil {
		t.Fatalf("click Project NeoWarp: %v", err)
	}
	if err := tt.Click("Sidebar Files"); err != nil {
		t.Fatalf("click Sidebar Files for NeoWarp: %v", err)
	}
	tt.Frame()
	if !tt.HasText("local.go") {
		t.Fatalf("switching back from WSL to local project did not restore local files: root=%q texts=%v",
			sh.wb.filesModel.Root(), tt.Texts())
	}
}

func TestDesktopChatRandomIDsNoRestartCollision(t *testing.T) {
	sh1, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell(1): %v", err)
	}
	defer func() { _ = sh1.Close() }()

	sh2, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell(2): %v", err)
	}
	defer func() { _ = sh2.Close() }()

	tab1 := sh1.OpenChatTab("First")
	tab2 := sh2.OpenChatTab("Second")
	id1 := strings.TrimPrefix(tab1, chatTabPrefix)
	id2 := strings.TrimPrefix(tab2, chatTabPrefix)
	if id1 == "chat-1" || id2 == "chat-1" {
		t.Fatalf("expected cryptographic random chat IDs, got id1=%q id2=%q", id1, id2)
	}
	if !strings.HasPrefix(id1, "chat-") || len(id1) != len("chat-")+16 {
		t.Fatalf("unexpected chat ID format: %q", id1)
	}
	if id1 == id2 {
		t.Fatalf("two fresh shells minted colliding chat ID %q", id1)
	}
	split := sh1.OpenSplitChat("Split")
	if split == nil || !strings.HasPrefix(split.SessionID, "split-chat-") || split.SessionID == "split-chat-1" {
		t.Fatalf("unexpected split chat ID: %v", split)
	}
}

func TestNewWorkspaceChatPopulatesSidebarOverlayWithoutHijackingExistingChat1(t *testing.T) {
	localDir := t.TempDir()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	const wslEnvID = "wsl:Ubuntu-24.04-F"
	projNeo := rpcv1.Project{ID: "p-neo", DisplayName: "NeoWarp", Kind: "git"}
	projMetis := rpcv1.Project{ID: "p-metis", DisplayName: "metis-pi", Kind: "git"}
	wsNeo := rpcv1.Workspace{
		ID:        "ws-neo-main",
		ProjectID: projNeo.ID,
		EnvID:     coreprojects.EnvLocalID,
		Path:      localDir,
		Branch:    "main",
		IsMain:    true,
		ChatSessions: []rpcv1.ChatSessionSummary{{
			SessionID:   "chat-1",
			WorkspaceID: "ws-neo-main",
			EnvID:       coreprojects.EnvLocalID,
			Agent:       "agy",
			Title:       "NeoWarp · main",
		}},
	}
	wsMetis := rpcv1.Workspace{
		ID:        "ws-metis-main",
		ProjectID: projMetis.ID,
		EnvID:     wslEnvID,
		Path:      "/home/dev/metis-pi",
		Branch:    "main",
		IsMain:    true,
	}
	envLocal := rpcv1.Environment{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"}
	envWSL := rpcv1.Environment{ID: wslEnvID, Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04-F", WSLDistro: "Ubuntu-24.04-F"}

	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{envLocal, envWSL},
		Projects:     []rpcv1.Project{projNeo, projMetis},
		Workspaces:   []rpcv1.Workspace{wsNeo, wsMetis},
	})

	tabID := sh.OpenChatTabForWorkspace(projMetis, wsMetis, envWSL, "pi", "", "", "")
	if tabID == "" {
		t.Fatal("OpenChatTabForWorkspace returned empty tab ID")
	}
	sessID := strings.TrimPrefix(tabID, chatTabPrefix)
	if sessID == "chat-1" {
		t.Fatalf("new metis-pi chat collided with persisted NeoWarp chat-1")
	}
	if got := sh.ProjectsState().ActiveProjectID.Peek(); got != projMetis.ID {
		t.Fatalf("ActiveProjectID = %q, want %q", got, projMetis.ID)
	}
	if got := sh.ProjectsState().ActiveWorkspaceID.Peek(); got != wsMetis.ID {
		t.Fatalf("ActiveWorkspaceID = %q, want %q", got, wsMetis.ID)
	}
	if got := sh.ProjectsState().ActiveChatSessionID.Peek(); got != sessID {
		t.Fatalf("ActiveChatSessionID = %q, want %q", got, sessID)
	}

	foundUnderMetis := false
	for _, row := range sh.ProjectsState().VisibleRows() {
		if row.Kind == projects.RowAgent && row.WorkspaceID == wsMetis.ID && row.SessionID == sessID {
			foundUnderMetis = true
			break
		}
	}
	if !foundUnderMetis {
		t.Fatalf("expected fresh metis-pi chat %q immediately in VisibleRows, got %+v",
			sessID, sh.ProjectsState().VisibleRows())
	}
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil || sess.PermissionMode.Peek() != chatui.PermissionFullAccess {
		t.Fatalf("expected Pi workspace chat PermissionMode=full-access, got %v", sess)
	}

	sh.ProjectsState().SetActiveProject(projNeo.ID)
	sh.selectProject(projNeo.ID)
	if got := sh.ProjectsState().ActiveChatSessionID.Peek(); got != "" {
		t.Fatalf("cross-project selectProject left ActiveChatSessionID=%q, want empty", got)
	}
	if got := sh.ProjectsState().ActiveWorkspaceID.Peek(); got != wsNeo.ID {
		t.Fatalf("cross-project selectProject ActiveWorkspaceID=%q, want %q", got, wsNeo.ID)
	}
}

func TestSwitchFromWSLWorkspaceTabToUnboundLocalTerminalClearsSelectionAndRestoresLocalFiles(t *testing.T) {
	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "local_marker.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("write local marker: %v", err)
	}
	const wslEnvID = "wsl:Ubuntu-24.04-F"
	const metisRoot = "/home/dev/metis-pi"

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	projMetis := rpcv1.Project{ID: "p-metis", DisplayName: "metis-pi", Kind: "git"}
	wsMetis := rpcv1.Workspace{
		ID:        "ws-metis",
		ProjectID: projMetis.ID,
		EnvID:     wslEnvID,
		Path:      metisRoot,
		Branch:    "main",
		IsMain:    true,
	}
	envWSL := rpcv1.Environment{ID: wslEnvID, Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04-F", WSLDistro: "Ubuntu-24.04-F"}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
			envWSL,
		},
		Projects:   []rpcv1.Project{projMetis},
		Workspaces: []rpcv1.Workspace{wsMetis},
	})

	unboundTermID := sh.Workspace().ActiveTabID()
	chatTabID := sh.OpenChatTabForWorkspace(projMetis, wsMetis, envWSL, "pi", "", "", "")
	if chatTabID == "" {
		t.Fatal("OpenChatTabForWorkspace returned empty tab ID")
	}
	if sh.wb.filesModel.Host().Kind != wscontract.HostWSL {
		t.Fatalf("expected WSL files host on metis-pi tab, got %+v", sh.wb.filesModel.Host())
	}

	if err := sh.SelectTab(unboundTermID); err != nil {
		t.Fatalf("SelectTab(unboundTermID): %v", err)
	}
	if p := sh.ProjectsState().ActiveProjectID.Peek(); p != "" {
		t.Fatalf("ActiveProjectID = %q, want empty after switching to unbound local terminal", p)
	}
	if w := sh.ProjectsState().ActiveWorkspaceID.Peek(); w != "" {
		t.Fatalf("ActiveWorkspaceID = %q, want empty after switching to unbound local terminal", w)
	}
	if c := sh.ProjectsState().ActiveChatSessionID.Peek(); c != "" {
		t.Fatalf("ActiveChatSessionID = %q, want empty after switching to unbound local terminal", c)
	}
	if sh.wb.filesModel.Host().Kind != wscontract.HostLocal {
		t.Fatalf("filesModel host = %+v, want HostLocal restored", sh.wb.filesModel.Host())
	}
	if got := sh.wb.filesModel.Root(); !strings.EqualFold(filepath.Clean(got), filepath.Clean(localDir)) {
		t.Fatalf("filesModel root = %q, want %q", got, localDir)
	}
}

func TestWSLTerminalSkipsTildeAndTracksLinuxCWDForReviewAndFiles(t *testing.T) {
	localDir := t.TempDir()
	const distro = "Ubuntu-24.04"
	const wslEnvID = "wsl:" + distro

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	envWSL := rpcv1.Environment{
		ID:        wslEnvID,
		Kind:      coreprojects.EnvKindWSL,
		Label:     distro,
		WSLDistro: distro,
	}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
			envWSL,
		},
	})

	if _, err := sh.LaunchEnvTab(envWSL, newTabScopeStandalone, ""); err != nil {
		t.Fatalf("LaunchEnvTab(WSL): %v", err)
	}
	if got := sh.wb.reviewState.RepoRoot(); got == "~" {
		t.Fatalf("reviewState.RepoRoot() leaked unexpanded tilde %q", got)
	}
	if got := sh.wb.filesModel.Root(); got == "~" {
		t.Fatalf("filesModel.Root() leaked unexpanded tilde %q", got)
	}

	wslHost := wscontract.Host{Kind: wscontract.HostWSL, ID: wscontract.HostID(distro), Distro: distro}
	sh.setReviewTarget(wslHost, "~")
	if got := sh.wb.reviewState.RepoRoot(); got == "~" {
		t.Fatalf("setReviewTarget accepted unexpanded tilde %q for HostWSL", got)
	}

	paneID := sh.Workspace().ActivePaneID()
	const repoPath = "/home/xu/project/harness/EverTrace"
	sh.Workspace().HandleOSC7(paneID, termcontract.OSC7Event{Path: "/home/xu"})
	sh.syncActiveTabMetadata()
	if gotHost, _ := sh.activeReviewGitService(); gotHost.Kind != wscontract.HostWSL || gotHost.Distro != distro {
		t.Fatalf("after OSC 7 /home/xu: reviewHost = %+v, want HostWSL(%s)", gotHost, distro)
	}
	if got := sh.wb.reviewState.RepoRoot(); got != "/home/xu" {
		t.Fatalf("after OSC 7 /home/xu: reviewState.RepoRoot() = %q, want /home/xu", got)
	}

	sh.Workspace().HandleOSC7(paneID, termcontract.OSC7Event{Path: repoPath})
	sh.syncActiveTabMetadata()
	if got := sh.wb.reviewState.RepoRoot(); got != repoPath {
		t.Fatalf("after cd OSC 7: reviewState.RepoRoot() = %q, want %q", got, repoPath)
	}
	if sh.wb.filesModel.Host().Kind != wscontract.HostWSL || sh.wb.filesModel.Root() != repoPath {
		t.Fatalf("after cd OSC 7: filesModel = (%+v, %q), want (HostWSL, %q)", sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), repoPath)
	}

	sh.syncClickedPaneWorkspace(paneID, repoPath)
	if gotHost, _ := sh.activeReviewGitService(); gotHost.Kind != wscontract.HostWSL || gotHost.Distro != distro {
		t.Fatalf("after syncClickedPaneWorkspace: reviewHost = %+v, want HostWSL(%s)", gotHost, distro)
	}
	if got := sh.wb.reviewState.RepoRoot(); got != repoPath {
		t.Fatalf("after syncClickedPaneWorkspace: reviewState.RepoRoot() = %q, want %q", got, repoPath)
	}

	sh.Workspace().HandleEnv(paneID, map[string]string{"HOME": "/home/xu"})
	sh.syncClickedPaneWorkspace(paneID, "~/project/harness/EverTrace")
	if gotHost, _ := sh.activeReviewGitService(); gotHost.Kind != wscontract.HostWSL {
		t.Fatalf("after tilde click with HOME: reviewHost = %+v, want HostWSL", gotHost)
	}
	if got := sh.wb.reviewState.RepoRoot(); got != repoPath {
		t.Fatalf("after tilde click with HOME: reviewState.RepoRoot() = %q, want %q", got, repoPath)
	}
}

func TestSlashNewForkAndForceRefreshPreserveWSLEnvWithoutInputStamp(t *testing.T) {
	const wslEnvID = "wsl:Ubuntu-24.04-F"
	const metisRoot = "/home/dev/metis-pi"

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "wsl-models-probe"})
	defer srv.CloseConnections()

	var (
		mu         sync.Mutex
		modelCalls []map[string]any
	)
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		modelCalls = append(modelCalls, req)
		mu.Unlock()
		return catalog.Entry{
			ScopeKey:     wslEnvID + "::pi",
			AgentKind:    "pi",
			DefaultModel: "kimi-coding/k3.2-flash",
			Models: []catalog.ModelInfo{{
				ID:          "kimi-coding/k3.2-flash",
				DisplayName: "Kimi K3.2 Flash",
				Preferred:   false,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionFork, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodProjectCatalog, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.CatalogSnapshot{}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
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

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	projMetis := rpcv1.Project{ID: "p-metis", DisplayName: "metis-pi", Kind: "git"}
	wsMetis := rpcv1.Workspace{
		ID:        "ws-metis",
		ProjectID: projMetis.ID,
		EnvID:     wslEnvID,
		Path:      metisRoot,
		Branch:    "main",
		IsMain:    true,
	}
	envWSL := rpcv1.Environment{ID: wslEnvID, Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04-F", WSLDistro: "Ubuntu-24.04-F"}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{envWSL},
		Projects:     []rpcv1.Project{projMetis},
		Workspaces:   []rpcv1.Workspace{wsMetis},
	})

	srcTabID := sh.OpenChatTabForWorkspace(projMetis, wsMetis, envWSL, "pi", "", "", "")
	srcSess := sh.ChatSessionForTab(srcTabID)
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(modelCalls) >= 1
	})

	srcSess.AppendRow(chatui.NewMessageRow("row-1", "turn-1", chatui.RoleUser, "hello", false))
	sh.forkChatFromRow(srcSess, "row-1")
	forkTabID := sh.ActiveChatTabID()
	forkSess := sh.ChatSessionForTab(forkTabID)
	if forkSess == nil || forkSess.SessionID == srcSess.SessionID {
		t.Fatalf("expected forked session, got %v", forkSess)
	}
	if b, ok := sh.chatSessionBinding(forkSess.SessionID); !ok || b.EnvID != wslEnvID || b.WorkspaceID != wsMetis.ID {
		t.Fatalf("forked chat lost WSL binding: (%+v, %v)", b, ok)
	}
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(modelCalls) >= 2
	})

	handled, _ := sh.handleLocalSlashCommand(srcSess, chatui.SendPayload{Text: "/new"})
	if !handled {
		t.Fatal("/new was not handled locally")
	}
	newTabID := sh.ActiveChatTabID()
	newSess := sh.ChatSessionForTab(newTabID)
	if newSess == nil || newSess.SessionID == srcSess.SessionID || newSess.SessionID == forkSess.SessionID {
		t.Fatalf("expected fresh /new session, got %v", newSess)
	}
	if b, ok := sh.chatSessionBinding(newSess.SessionID); !ok || b.EnvID != wslEnvID || b.WorkspaceID != wsMetis.ID {
		t.Fatalf("/new chat lost WSL binding: (%+v, %v)", b, ok)
	}
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(modelCalls) >= 3
	})

	sh.chatActionsFor(srcSess, "").RefreshModels("pi", true)
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(modelCalls) >= 4
	})

	mu.Lock()
	calls := append([]map[string]any(nil), modelCalls...)
	mu.Unlock()
	for i, c := range calls {
		if c["env_id"] != wslEnvID || c["wsl_distro"] != "Ubuntu-24.04-F" {
			t.Fatalf("model call[%d] probed wrong env: %+v", i, c)
		}
		if _, hasStamp := c["input_stamp"]; hasStamp {
			t.Fatalf("model call[%d] sent deprecated synthetic input_stamp: %+v", i, c)
		}
	}
	last := calls[len(calls)-1]
	if force, _ := last["force_refresh"].(bool); !force {
		t.Fatalf("manual refresh did not send force_refresh=true: %+v", last)
	}
}

func TestTransientAndLegacyPrunerNoticesRouteToBottomTrayNotTranscript(t *testing.T) {
	sess := chatui.NewSessionState("s-pruner-route", "Pruner")
	applyPreparedWireEventUI(sess, preparedWireEvent{
		ev: journal.WireEvent{
			Type:        journal.WireEventBatch,
			TurnRunning: true,
			NoticeText:  "pruner: 12 turns queued — will evaluate packing",
			NoticeLevel: "info",
		},
	})
	if len(sess.Rows.Peek()) != 0 {
		t.Fatalf("live transient notice must not insert transcript row; rows=%d", len(sess.Rows.Peek()))
	}
	if got := sess.TrayNotices.Peek(); len(got) != 1 || got[0].Text != "pruner: 12 turns queued — will evaluate packing" {
		t.Fatalf("live transient notice missing from tray: %+v", got)
	}

	applyWireItemToChatSession(sess, journal.WireItem{
		ItemID:      "ntc-legacy-1",
		Kind:        journal.ItemKindStatus,
		Role:        "system",
		Text:        "pruner: skipped pruning turn 21",
		PayloadJSON: `{"notice":true,"text":"pruner: skipped pruning turn 21"}`,
	})
	if len(sess.Rows.Peek()) != 0 {
		t.Fatalf("legacy generic notice item must not insert transcript row; rows=%d", len(sess.Rows.Peek()))
	}
	if got := sess.TrayNotices.Peek(); len(got) != 2 || got[0].Text != "pruner: skipped pruning turn 21" {
		t.Fatalf("legacy generic notice missing from tray: %+v", got)
	}

	batch := mapHistoryPageToBatch(chatHistoryPage{
		Items: []chatHistoryItem{
			{
				ItemID:      "ntc-hist-1",
				Kind:        journal.ItemKindStatus,
				Role:        "system",
				PayloadJSON: `{"notice":true,"text":"pruner: context budget reached"}`,
			},
			{
				ItemID:      "cmp-hist-1",
				Kind:        journal.ItemKindStatus,
				Role:        "system",
				PayloadJSON: `{"presentation":"compaction","text":"Context compacted"}`,
			},
		},
	}, false)
	if len(batch.rows) != 1 || batch.rows[0].NoticeKind != "compaction" {
		t.Fatalf("expected only structural compaction divider in transcript rows; got %+v", batch.rows)
	}
	if len(batch.trayNotices) != 1 || batch.trayNotices[0] != "pruner: context budget reached" {
		t.Fatalf("expected legacy pruner notice extracted into trayNotices; got %+v", batch.trayNotices)
	}
}

func TestChatHeaderSplitRightToggleAndCloseRestoreNormalChat(t *testing.T) {
	loadGhosttyForTest(t)

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Primary Chat")
	if tabID == "" {
		t.Fatal("OpenChatTab failed")
	}
	tt.Frame()

	if _, ok := tt.Find("Chat header"); ok {
		t.Fatal("regular Chat tab must not render a top Chat header bar")
	}
	if _, ok := tt.Find("Split Right"); ok {
		t.Fatal("regular Chat tab must not render removed Split Right button")
	}
	if _, ok := tt.Find("Chat settings"); ok {
		t.Fatal("regular Chat tab must not render removed Chat settings button")
	}

	if sh.OpenSplitChat("") == nil {
		t.Fatal("OpenSplitChat returned nil")
	}
	tt.Frame()

	if sh.ActiveChatTabID() != tabID {
		t.Fatalf("OpenSplitChat must preserve active chat tab %q, got %q", tabID, sh.ActiveChatTabID())
	}
	if sh.Mode() != ModeSplit || sh.Inspector() != PaneChat || sh.SplitChatSession() == nil {
		t.Fatalf("expected ModeSplit + PaneChat with split session; mode=%q insp=%q split=%v",
			sh.Mode(), sh.Inspector(), sh.SplitChatSession() != nil)
	}
	if _, ok := tt.Find("Swap split panes"); !ok {
		t.Fatal("expected Swap split panes button on right split chat pane header")
	}
	if _, ok := tt.Find("Close panel"); !ok {
		t.Fatal("expected Close panel button on right split chat pane header")
	}
	if err := tt.Click("Swap split panes"); err != nil {
		t.Fatalf("click Swap split panes on split chat: %v", err)
	}
	tt.Frame()
	if !sh.SplitSwapped() {
		t.Fatal("expected SplitSwapped=true after clicking Swap split panes on split chat")
	}
	if err := tt.Click("Close panel"); err != nil {
		t.Fatalf("click Close panel on split chat: %v", err)
	}
	tt.Frame()
	if sh.ActiveChatTabID() != tabID || sh.Mode() == ModeSplit || sh.SplitChatSession() != nil {
		t.Fatalf("Close panel on split chat must restore normal chat tab %q; active=%q mode=%q split=%v",
			tabID, sh.ActiveChatTabID(), sh.Mode(), sh.SplitChatSession() != nil)
	}
	assertReactiveClean(t, tt)
}

func TestBuildWireToolBlockExtractsMetisActionFusionThenRun(t *testing.T) {
	rawIn := []byte(`{"path":"/repo/notes.md","content":"hello","then_run":{"command":"go test ./...","timeout":30}}`)
	rawOut := []byte(`{"content":[{"type":"text","text":"Successfully wrote to /repo/notes.md"}],` +
		`"details":{"metisActionFusion":{"version":1,"mutationStatus":"success",` +
		`"command":{"status":"running","command":"go test ./...","outputBlock":2}}}}`)
	blk, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "tc-tr",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "write",
		LifecycleState: "running",
		RawInput:       rawIn,
		RawOutput:      rawOut,
	})
	if !ok {
		t.Fatal("buildWireToolBlock returned ok=false")
	}
	if blk.ThenRunCommand != "go test ./..." || blk.ThenRunStatus != "running" {
		t.Fatalf("unexpected then_run fields: cmd=%q status=%q", blk.ThenRunCommand, blk.ThenRunStatus)
	}
	merged := mergeExistingToolBlocks([]chatui.ToolBlock{blk}, []chatui.ToolBlock{{
		ID:     "tc-tr",
		Name:   "write",
		Output: "Successfully wrote to /repo/notes.md\n[then_run:running] go test ./...\nok",
		Status: chatui.ToolStatusRunning,
	}})
	if len(merged) != 1 || merged[0].ThenRunCommand != "go test ./..." || merged[0].ThenRunStatus != "running" {
		t.Fatalf("mergeExistingToolBlocks dropped then_run fields: %+v", merged)
	}
}

func TestBuildWireToolBlockSwarmAndManageSubagentActions(t *testing.T) {
	addBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "sw-add-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "swarm",
		LifecycleState: "completed",
		RawInput:       []byte(`{"action":"add","name":"daemon-agent-audit","brief":"Audit daemon"}`),
	})
	if !ok || addBlk.Name != "spawn_subagent" || addBlk.Summary != "daemon-agent-audit" {
		t.Fatalf("swarm add block = %+v (ok=%v), want spawn_subagent / daemon-agent-audit", addBlk, ok)
	}

	shardedBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "sw-add-n",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "swarm",
		LifecycleState: "running",
		RawInput:       []byte(`{"action":"add","name":"hunter","tasks":["a","b","c"],"brief":"Hunt"}`),
	})
	if !ok || shardedBlk.Name != "spawn_subagent" || shardedBlk.Summary != "hunter \u00d73" {
		t.Fatalf("swarm sharded add block = %+v (ok=%v)", shardedBlk, ok)
	}

	killBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "sw-kill-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "swarm",
		LifecycleState: "completed",
		RawInput:       []byte(`{"action":"kill","name":"plugin-arch-verifier"}`),
	})
	if !ok || killBlk.Name != "kill_subagent" || killBlk.Summary != "plugin-arch-verifier" {
		t.Fatalf("swarm kill block = %+v (ok=%v), want kill_subagent / plugin-arch-verifier", killBlk, ok)
	}

	merged := mergeExistingToolBlocks([]chatui.ToolBlock{killBlk}, []chatui.ToolBlock{{
		ID:      "sw-kill-1",
		Name:    "swarm",
		Summary: "swarm",
		Status:  chatui.ToolStatusDone,
	}})
	if len(merged) != 1 || merged[0].Name != "kill_subagent" || merged[0].Summary != "plugin-arch-verifier" {
		t.Fatalf("mergeExistingToolBlocks lost specialized swarm kill metadata: %+v", merged)
	}

	statusBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "sw-status-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "swarm",
		LifecycleState: "completed",
		RawInput:       []byte(`{"action":"status"}`),
	})
	if !ok || statusBlk.Name != "swarm_status" {
		t.Fatalf("swarm status block = %+v (ok=%v), want swarm_status", statusBlk, ok)
	}
	mergedStatus := mergeExistingToolBlocks([]chatui.ToolBlock{statusBlk}, []chatui.ToolBlock{{
		ID:      "sw-status-1",
		Name:    "swarm",
		Summary: "swarm",
		Status:  chatui.ToolStatusDone,
	}})
	if len(mergedStatus) != 1 || mergedStatus[0].Name != "swarm_status" {
		t.Fatalf("mergeExistingToolBlocks lost swarm_status specialization: %+v", mergedStatus)
	}

	manageKill, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "ms-kill-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "manage_subagents",
		LifecycleState: "completed",
		RawInput:       []byte(`{"Action":"kill","ConversationIds":["conv-abc"]}`),
	})
	if !ok || manageKill.Name != "kill_subagent" || manageKill.Summary != "conv-abc" {
		t.Fatalf("manage_subagents kill = %+v (ok=%v)", manageKill, ok)
	}

	manageKillAll, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "ms-kill-all",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "manage_subagents",
		LifecycleState: "completed",
		RawInput:       []byte(`{"Action":"kill_all"}`),
	})
	if !ok || manageKillAll.Name != "kill_subagent" || manageKillAll.Summary != "all" {
		t.Fatalf("manage_subagents kill_all = %+v (ok=%v)", manageKillAll, ok)
	}
}

func TestCrossHarnessAndACPSubagentSpawnAndKillDisplay(t *testing.T) {
	t.Run("CodexSpawnAndCloseReconcilesNameAndWorkerState", func(t *testing.T) {
		sess := chatui.NewSessionState("s-codex-sub", "Codex")
		applyWireItemToChatSession(sess, journal.WireItem{
			ItemID:         "c-spawn",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "t1",
			LifecycleState: "running",
			ToolName:       "subagent",
			RawInput: []byte(`{"type":"collabAgentToolCall","tool":"spawnAgent","prompt":"Check CI",` +
				`"receiverThreadIds":["th-child-1"],"agentsStates":{"th-child-1":{"nickname":"ci-checker"}}}`),
		})
		workers := sess.Workers.Peek()
		if len(workers) != 1 || workers[0].ID != "th-child-1" || workers[0].Name != "ci-checker" || workers[0].Status != "running" {
			t.Fatalf("unexpected codex worker after spawn: %+v", workers)
		}
		spawnRow := sess.Row("c-spawn")
		if spawnRow == nil || len(spawnRow.Tools.Peek()) != 1 || !spawnRow.Tools.Peek()[0].IsSubagent ||
			spawnRow.Tools.Peek()[0].Name != "ci-checker" {
			t.Fatalf("unexpected codex spawn row: %+v", spawnRow)
		}

		applyWireItemToChatSession(sess, journal.WireItem{
			ItemID:         "c-close",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "t1",
			LifecycleState: "completed",
			ToolName:       "subagent",
			RawOutput:      []byte(`{"type":"collabAgentToolCall","tool":"closeAgent","receiverThreadIds":["th-child-1"]}`),
		})
		closeRow := sess.Row("c-close")
		if closeRow == nil || len(closeRow.Tools.Peek()) != 1 {
			t.Fatalf("missing codex close row: %+v", closeRow)
		}
		cb := closeRow.Tools.Peek()[0]
		if cb.IsSubagent || cb.Name != "kill_subagent" || cb.Summary != "ci-checker" {
			t.Fatalf("codex close block = %+v, want non-card kill_subagent / ci-checker", cb)
		}
		workers = sess.Workers.Peek()
		if len(workers) != 1 || workers[0].Status != "stopped" {
			t.Fatalf("expected codex worker marked stopped after closeAgent, got %+v", workers)
		}
	})

	t.Run("PiSubagentsSpawnCloseAndList", func(t *testing.T) {
		sess := chatui.NewSessionState("s-pi-sub", "Pi")
		applyWireItemToChatSession(sess, journal.WireItem{
			ItemID:         "pi-spawn",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "t1",
			LifecycleState: "running",
			ToolName:       "subagents_spawn_agent",
			RawInput:       []byte(`{"agent_name":"sec-auditor","task":"Audit auth"}`),
			RawOutput:      []byte(`{"details":{"agent_id":"pi_sub_1"}}`),
		})
		applyWireItemToChatSession(sess, journal.WireItem{
			ItemID:         "pi-list",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "t1",
			LifecycleState: "completed",
			ToolName:       "subagents_list",
			RawInput:       []byte(`{}`),
		})
		applyWireItemToChatSession(sess, journal.WireItem{
			ItemID:         "pi-close",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "t1",
			LifecycleState: "completed",
			ToolName:       "subagents_close_agent",
			RawInput:       []byte(`{"agent_id":"pi_sub_1"}`),
		})
		if listRow := sess.Row("pi-list"); listRow == nil || listRow.Tools.Peek()[0].IsSubagent {
			t.Fatalf("subagents_list must not create subagent spawn card: %+v", listRow)
		}
		closeBlk := sess.Row("pi-close").Tools.Peek()[0]
		if closeBlk.IsSubagent || closeBlk.Name != "kill_subagent" || closeBlk.Summary != "sec-auditor" {
			t.Fatalf("pi close block = %+v, want kill_subagent / sec-auditor", closeBlk)
		}
		if ws := sess.Workers.Peek(); len(ws) != 1 || ws[0].Status != "stopped" {
			t.Fatalf("expected pi worker marked stopped after close, got %+v", ws)
		}
	})

	t.Run("ClaudeAndNamespacedACPSubagentTools", func(t *testing.T) {
		cases := []struct {
			tool     string
			in       string
			wantSub  bool
			wantName string
			wantSum  string
		}{
			{"TaskStop", `{"task_id":"agent-42"}`, false, "kill_subagent", "agent-42"},
			{"TeamDelete", `{"team_name":"review-team"}`, false, "kill_subagent", "review-team"},
			{"SendMessage", `{"recipient":"researcher","message":{"type":"shutdown_request"}}`, false, "kill_subagent", "researcher"},
			{"mcp__subagents__close_agent", `{"name":"db-debugger"}`, false, "kill_subagent", "db-debugger"},
			{"default_api:swarm", `{"action":"add","name":"perf-check"}`, false, "spawn_subagent", "perf-check"},
			{"mcp__subagents__spawn_agent", `{"role":"Test Writer","prompt":"Write tests"}`, true, "Test Writer", "Write tests"},
			{"delegate_to_agent", `{"name":"Lint Bot","prompt":"Run lint"}`, true, "Lint Bot", "Run lint"},
		}
		for _, tc := range cases {
			blk, ok := buildWireToolBlock(journal.WireItem{
				ItemID:         "case-" + tc.tool,
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				ToolName:       tc.tool,
				LifecycleState: "completed",
				RawInput:       []byte(tc.in),
			})
			if !ok || blk.IsSubagent != tc.wantSub || blk.Name != tc.wantName || blk.Summary != tc.wantSum {
				t.Fatalf("case %s: got (ok=%v sub=%v name=%q sum=%q), want (sub=%v name=%q sum=%q)",
					tc.tool, ok, blk.IsSubagent, blk.Name, blk.Summary, tc.wantSub, tc.wantName, tc.wantSum)
			}
		}
	})

	t.Run("MCPToolCallsExtractNameArgsAndMerge", func(t *testing.T) {
		inRaw := []byte(
			`{"ServerName":"neowarp-ade_d14335e4","ToolName":"neowarp_bot_collab",` +
				`"Arguments":{"action":"read","params":{"session_id":"chat-1","limit":6}}}`,
		)
		blk, ok := buildWireToolBlock(journal.WireItem{
			ItemID:         "mcp-call-1",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			ToolName:       "call_mcp_tool",
			LifecycleState: "running",
			RawInput:       inRaw,
		})
		if !ok || blk.Kind != "mcp" || blk.Name != "neowarp-ade/neowarp_bot_collab" {
			t.Fatalf("running MCP block = %+v (ok=%v)", blk, ok)
		}
		if !strings.Contains(blk.Summary, "action=read") || !strings.Contains(blk.Summary, "session_id=chat-1") {
			t.Fatalf("running MCP summary = %q", blk.Summary)
		}
		if !strings.Contains(blk.ArgsJSON, `"session_id": "chat-1"`) {
			t.Fatalf("running MCP ArgsJSON = %q", blk.ArgsJSON)
		}

		doneBlk, ok := buildWireToolBlock(journal.WireItem{
			ItemID:         "mcp-call-1",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			ToolName:       "call_mcp_tool",
			LifecycleState: "completed",
			RawOutput:      []byte(`{"ok":true,"messages":2}`),
		})
		if !ok {
			t.Fatalf("expected completed MCP block")
		}
		merged := mergeExistingToolBlocks([]chatui.ToolBlock{blk}, []chatui.ToolBlock{doneBlk})
		if len(merged) != 1 || merged[0].Kind != "mcp" || merged[0].Name != "neowarp-ade/neowarp_bot_collab" ||
			merged[0].ArgsJSON == "" || !strings.Contains(merged[0].Output, `"messages": 2`) {
			t.Fatalf("merged MCP block lost metadata or structured output: %+v", merged)
		}
	})
}

func TestChatFileClickOpensPreviewWithActionsMenuAndRealTimeDiffCounts(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	subDir := filepath.Join(wsDir, "src")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	targetFile := filepath.Join(subDir, "hello.go")
	if err := os.WriteFile(targetFile, []byte("package src\n\nfunc Hello() string { return \"hi\" }\n"), 0o600); err != nil {
		t.Fatalf("write hello.go: %v", err)
	}

	var copied string
	var extOpened preview.ResolvedLink
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		ClipboardCopy: func(text string) error {
			copied = text
			return nil
		},
		ExternalOpener: func(link preview.ResolvedLink) error {
			extOpened = link
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Edit Check")
	sess := sh.ChatSessionForTab(tabID)
	blk, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "ed-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		ToolName:       "edit",
		LifecycleState: "completed",
		RawInput:       []byte(`{"path":"src/hello.go","edits":[{"oldText":"old","newText":"new1\nnew2"}]}`),
		RawOutput:      []byte(`{"details":{"metisWriteDiff":{"kind":"update","added":4,"removed":1}}}`),
	})
	if !ok || blk.Additions != 4 || blk.Deletions != 1 {
		t.Fatalf("expected authoritative metisWriteDiff +4 -1, got ok=%v +%d -%d", ok, blk.Additions, blk.Deletions)
	}
	row := chatui.NewMessageRow("m-ed1", "turn-1", chatui.RoleTool, "", false)
	row.SetTools([]chatui.ToolBlock{blk})
	sess.AppendRow(row)
	tt.Frame()

	if !tt.HasText("+4") || !tt.HasText("-1") {
		t.Fatalf("expected +4 -1 rendered beside filename, texts=%v", tt.Texts())
	}
	if err := tt.Click("Open src/hello.go"); err != nil {
		t.Fatalf("click file link in chat: %v", err)
	}
	tt.Frame()

	if sh.Mode() != ModeSplit || sh.Inspector() != PanePreview {
		t.Fatalf("clicking file in chat must open right PanePreview; mode=%q insp=%q", sh.Mode(), sh.Inspector())
	}
	if sh.PreviewState().Mode() != preview.ModeText {
		t.Fatalf("expected Preview ModeText, got %v err=%+v", sh.PreviewState().Mode(), sh.PreviewState().Error())
	}
	if err := tt.Click("Preview file actions"); err != nil {
		t.Fatalf("click vertical three-dots preview actions: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Copy relative path"); err != nil {
		t.Fatalf("click Copy relative path: %v", err)
	}
	if copied != "src/hello.go" {
		t.Fatalf("copied relative path = %q, want src/hello.go", copied)
	}
	if err := tt.Click("Preview file actions"); err != nil {
		t.Fatalf("re-open preview actions: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Open with default app"); err != nil {
		t.Fatalf("click Open with default app: %v", err)
	}
	if extOpened.HostPath != targetFile {
		t.Fatalf("external open target = %q, want %q", extOpened.HostPath, targetFile)
	}
	assertReactiveClean(t, tt)
}

type scriptedGitService struct {
	mu     sync.Mutex
	calls  int
	status wscontract.RepoStatus
	diffs  []wscontract.FileDiff
}

func (g *scriptedGitService) setState(st wscontract.RepoStatus, diffs []wscontract.FileDiff) {
	g.mu.Lock()
	g.status = st
	g.diffs = diffs
	g.mu.Unlock()
}

func (g *scriptedGitService) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *scriptedGitService) Status(_ context.Context, _ string) (wscontract.RepoStatus, error) {
	g.mu.Lock()
	g.calls++
	st := g.status
	g.mu.Unlock()
	return st, nil
}

func (g *scriptedGitService) DiffWorktree(_ context.Context, _ string) ([]wscontract.FileDiff, error) {
	g.mu.Lock()
	out := append([]wscontract.FileDiff(nil), g.diffs...)
	g.mu.Unlock()
	return out, nil
}

func (g *scriptedGitService) DiffMergeBase(ctx context.Context, root, _ string) ([]wscontract.FileDiff, error) {
	return g.DiffWorktree(ctx, root)
}

func (g *scriptedGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func TestGitReviewAutoRefreshesOnChatFileChangeAndVisiblePoll(t *testing.T) {
	loadGhosttyForTest(t)

	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{Branch: "main"},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.gitPollInterval = 40 * time.Millisecond
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.ToggleGitReview()
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return gitSvc.callCount() >= 1 }) {
		t.Fatal("initial review refresh did not run")
	}

	gitSvc.setState(
		wscontract.RepoStatus{
			Branch:  "main",
			Entries: []wscontract.StatusEntry{{Path: "a.go", Worktree: 'M'}},
		},
		[]wscontract.FileDiff{{
			Path: "a.go", Additions: 2, Deletions: 1,
			Patch: "--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n-old\n+new1\n+new2\n",
		}},
	)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cards := sh.ReviewState().WorktreeCards()
		return len(cards) == 1 && cards[0].Path == "a.go" && cards[0].Additions == 2
	}) {
		t.Fatalf("visible PaneReview poller did not pick up updated diff: cards=%+v", sh.ReviewState().WorktreeCards())
	}

	sh.ToggleGitReview()
	tt.Frame()
	beforeEdit := gitSvc.callCount()
	gitSvc.setState(
		wscontract.RepoStatus{
			Branch:  "main",
			Entries: []wscontract.StatusEntry{{Path: "b.go", Worktree: 'M'}},
		},
		[]wscontract.FileDiff{{
			Path: "b.go", Additions: 3, Deletions: 0,
			Patch: "--- a/b.go\n+++ b/b.go\n@@ -0,0 +1,3 @@\n+1\n+2\n+3\n",
		}},
	)
	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)
	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		TurnRunning: true,
		Items: []journal.WireItem{{
			ItemID:         "tc-edit",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			ToolName:       "edit",
			LifecycleState: "completed",
			Added:          3,
		}},
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return gitSvc.callCount() > beforeEdit && len(sh.ReviewState().RepoStatus().Entries) == 1 &&
			sh.ReviewState().RepoStatus().Entries[0].Path == "b.go"
	}) {
		t.Fatalf("chat tool completion did not trigger fast git refresh: calls=%d status=%+v",
			gitSvc.callCount(), sh.ReviewState().RepoStatus())
	}
	assertReactiveClean(t, tt)
}

func TestUnifiedRightSidebarTitlebarToggleAndThreeTabs(t *testing.T) {
	loadGhosttyForTest(t)

	dir := t.TempDir()
	st := config.DefaultSettings()
	st.Locale = "en"
	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{Branch: "main"},
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		Settings:    &st,
		TerminalDir: dir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	settingsRect, okSet := tt.Find("Open Settings")
	rightBtnRect, okRight := tt.Find("Toggle Right Sidebar")
	if !okSet || !okRight {
		t.Fatalf("missing titlebar buttons: settings=%v rightSidebar=%v", okSet, okRight)
	}
	if rightBtnRect.X <= settingsRect.X {
		t.Fatalf("Toggle Right Sidebar must be right of Open Settings: settings.X=%.1f right.X=%.1f",
			settingsRect.X, rightBtnRect.X)
	}
	if sh.RightSidebarOpen() {
		t.Fatal("right sidebar must start closed by default")
	}

	if err := tt.Click("Toggle Right Sidebar"); err != nil {
		t.Fatalf("Click Toggle Right Sidebar: %v", err)
	}
	tt.Frame()
	if !sh.RightSidebarOpen() || sh.RightPane() != RightDiff {
		t.Fatalf("expected right sidebar open on Diff, open=%v pane=%q", sh.RightSidebarOpen(), sh.RightPane())
	}
	for _, lbl := range []string{"Right Sidebar Diff", "Right Sidebar Board", "Right Sidebar Subagent"} {
		if _, ok := tt.Find(lbl); !ok {
			t.Fatalf("expected right sidebar tab %q visible", lbl)
		}
	}
	if _, ok := tt.Find("Git Review Header"); !ok {
		t.Fatal("expected embedded Git Review panel in Diff tab")
	}

	if err := tt.Click("Right Sidebar Board"); err != nil {
		t.Fatalf("Click Right Sidebar Board: %v", err)
	}
	tt.Frame()
	if sh.RightPane() != RightBoard {
		t.Fatalf("RightPane = %q, want %q", sh.RightPane(), RightBoard)
	}
	if _, ok := tt.Find("Board gallery body"); !ok {
		t.Fatal("expected Board gallery body in Board tab")
	}

	if err := tt.Click("Right Sidebar Subagent"); err != nil {
		t.Fatalf("Click Right Sidebar Subagent: %v", err)
	}
	tt.Frame()
	if sh.RightPane() != RightSubagent {
		t.Fatalf("RightPane = %q, want %q", sh.RightPane(), RightSubagent)
	}
	if _, ok := tt.Find("Subagent empty state"); !ok {
		t.Fatal("expected Subagent empty state when no chat tab is active")
	}

	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)
	subTranscript := chatui.NewSessionState("sub-1", "Researcher")
	subTranscript.AppendRow(
		chatui.NewMessageRow("m-sub-1", "t1", chatui.RoleAssistant, "Subagent inspection output", false),
	)
	sess.Workers.Set([]chatui.WorkerEntry{{
		ID:         "w-1",
		Name:       "Researcher",
		Status:     "running",
		Summary:    "Scanning codebase",
		Transcript: subTranscript,
	}})
	tt.Frame()

	if err := tt.Click("Inspect subagent Researcher"); err != nil {
		t.Fatalf("Click Inspect subagent Researcher: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Subagent inspection output") {
		t.Fatalf("expected subagent transcript output in detail view, texts=%v", tt.Texts())
	}
	if err := tt.Click("Back to subagents"); err != nil {
		t.Fatalf("Click Back to subagents: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Subagent list"); !ok {
		t.Fatal("expected Subagent list after navigating back")
	}

	if err := tt.Click("Close right sidebar"); err != nil {
		t.Fatalf("Click Close right sidebar: %v", err)
	}
	tt.Frame()
	if sh.RightSidebarOpen() {
		t.Fatal("Close right sidebar button did not close right sidebar")
	}
	assertReactiveClean(t, tt)
}

func TestSubagentWireRoutingAndClickOpensRightSidebarChatView(t *testing.T) {
	loadGhosttyForTest(t)

	dir := t.TempDir()
	st := config.DefaultSettings()
	st.Locale = "en"
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		Settings:    &st,
		TerminalDir: dir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: true,
		Items: []journal.WireItem{
			{
				ItemID:         "call-sub-agy",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "running",
				ToolName:       "invoke_subagent",
				RawInput:       json.RawMessage(`{"Role":"Codebase Researcher","Prompt":"Inspect auth token flow"}`),
			},
			{
				ItemID:          "sub-think-1",
				Kind:            journal.ItemKindMessage,
				Role:            "reasoning",
				ProducerAgentID: "call-sub-agy",
				TurnItemID:      "turn-1",
				LifecycleState:  "completed",
				Text:            "Checking middleware chain",
			},
			{
				ItemID:          "sub-tool-1",
				Kind:            journal.ItemKindToolCall,
				Role:            "tool",
				ProducerAgentID: "call-sub-agy",
				TurnItemID:      "turn-1",
				LifecycleState:  "completed",
				ToolName:        "read_file",
				FilePath:        "auth/token.go",
				OutputHead:      "package auth",
			},
			{
				ItemID:          "sub-reply-1",
				Kind:            journal.ItemKindMessage,
				Role:            "assistant",
				ProducerAgentID: "call-sub-agy",
				TurnItemID:      "turn-1",
				LifecycleState:  "completed",
				Text:            "Subagent found token refresh bug in auth/token.go.",
			},
		},
	})
	tt.Frame()

	for _, r := range sess.Rows.Peek() {
		if strings.Contains(r.Text.Peek(), "Subagent found token refresh bug") ||
			strings.Contains(r.Text.Peek(), "Checking middleware chain") {
			t.Fatalf("subagent content leaked into main chat rows: %+v", r)
		}
	}
	workers := sess.Workers.Peek()
	if len(workers) != 1 || workers[0].ID != "call-sub-agy" || workers[0].Name != "Codebase Researcher" || workers[0].Transcript == nil {
		t.Fatalf("unexpected workers after wire event: %+v", workers)
	}

	if err := tt.Click("Subagent Codebase Researcher"); err != nil {
		t.Fatalf("Click Subagent Codebase Researcher row in chat: %v", err)
	}
	tt.Frame()
	if !sh.RightSidebarOpen() || sh.RightPane() != RightSubagent {
		t.Fatalf("clicking subagent in chat must open right sidebar Subagent tab: open=%v pane=%q",
			sh.RightSidebarOpen(), sh.RightPane())
	}
	if !tt.HasText("Subagent found token refresh bug in auth/token.go.") {
		t.Fatalf("expected subagent assistant reply rendered in right sidebar chat view, texts=%v", tt.Texts())
	}
	if !tt.HasText("Inspect auth token flow") {
		t.Fatalf("expected subagent task prompt rendered in right sidebar chat view, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestSubagentDockClearedOnNewPromptAndHistoryReplay(t *testing.T) {
	loadGhosttyForTest(t)

	dir := t.TempDir()
	st := config.DefaultSettings()
	st.Locale = "en"
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		Settings:    &st,
		TerminalDir: dir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: false,
		Items: []journal.WireItem{
			{
				ItemID:         "u-turn-1",
				Kind:           journal.ItemKindMessage,
				Role:           "user",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				Text:           "Audit performance",
			},
			{
				ItemID:         "call-sub-1",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				ToolName:       "invoke_subagent",
				RawInput:       json.RawMessage(`{"Role":"Auditor 1","Prompt":"Audit GUI"}`),
				OutputHead:     "GUI audit finished",
			},
			{
				ItemID:         "call-sub-2",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				ToolName:       "invoke_subagent",
				RawInput:       json.RawMessage(`{"Role":"Auditor 2","Prompt":"Audit DB"}`),
				OutputHead:     "DB audit finished",
			},
		},
	})
	tt.Frame()

	if got := chatui.DockWorkers(sess.Workers.Peek()); len(got) != 2 {
		t.Fatalf("expected 2 dock workers before new prompt, got %+v", got)
	}
	if _, ok := tt.Find("Worker dock roster"); !ok {
		t.Fatal("expected Worker dock roster visible for completed turn-1 subagents")
	}

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: true,
		Items: []journal.WireItem{
			{
				ItemID:         "u-turn-2",
				Kind:           journal.ItemKindMessage,
				Role:           "user",
				TurnItemID:     "turn-2",
				LifecycleState: "completed",
				Text:           "Now optimize everything",
			},
		},
	})
	tt.Frame()
	tt.Frame()

	if chatui.HasDockWorkers(sess.Workers.Peek()) {
		t.Fatalf("expected dock workers cleared on new prompt, got %+v", chatui.DockWorkers(sess.Workers.Peek()))
	}
	if _, ok := tt.Find("Worker dock roster"); ok {
		t.Fatal("expected Worker dock roster hidden after new prompt")
	}

	if err := tt.Click("Subagent Auditor 1"); err != nil {
		t.Fatalf("expected historical subagent card still clickable after dismiss: %v", err)
	}
	tt.Frame()
	if !sh.RightSidebarOpen() || sh.RightPane() != RightSubagent {
		t.Fatalf("expected right sidebar Subagent open for historical card: open=%v pane=%q",
			sh.RightSidebarOpen(), sh.RightPane())
	}

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: true,
		Items: []journal.WireItem{
			{
				ItemID:         "call-sub-3",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-2",
				LifecycleState: "running",
				ToolName:       "invoke_subagent",
				RawInput:       json.RawMessage(`{"Role":"Fixer 1","Prompt":"Apply fix"}`),
			},
		},
	})
	tt.Frame()
	if got := chatui.DockWorkers(sess.Workers.Peek()); len(got) != 1 || got[0].ID != "call-sub-3" {
		t.Fatalf("expected only turn-2 subagent in dock, got %+v", got)
	}

	rehydrated := chatui.NewSessionState("rehydrated", "Rehydrated")
	batch := mapHistoryItemsToBatch([]chatHistoryItem{
		{
			ItemID:         "h-u-1",
			Kind:           journal.ItemKindMessage,
			Role:           "user",
			TurnItemID:     "turn-1",
			LifecycleState: "completed",
			PayloadJSON:    `{"text":"Turn 1"}`,
		},
		{
			ItemID:         "h-sub-1",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "turn-1",
			LifecycleState: "completed",
			PayloadJSON:    `{"tool_name":"invoke_subagent","raw_input":{"Role":"Old Sub","Prompt":"Inspect"},"output":"Done"}`,
		},
		{
			ItemID:          "h-prior-child-tool",
			Kind:            journal.ItemKindToolCall,
			Role:            "tool",
			TurnItemID:      "turn-1",
			LifecycleState:  "completed",
			ProducerAgentID: "16c8de72-6a3c-4ec0-82e1-e93107e5d153",
			PayloadJSON:     `{"tool_name":"read_file","raw_input":{"Path":"budget-reservations.ts"},"output":"ok"}`,
		},
		{
			ItemID:         "h-u-2",
			Kind:           journal.ItemKindMessage,
			Role:           "user",
			TurnItemID:     "turn-2",
			LifecycleState: "completed",
			PayloadJSON:    `{"text":"Turn 2"}`,
		},
	}, false)
	applyHistorySubagentsToSession(rehydrated, batch, false)
	if chatui.HasDockWorkers(rehydrated.Workers.Peek()) {
		t.Fatalf("expected rehydrated prior-turn subagents dismissed from dock, got %+v",
			chatui.DockWorkers(rehydrated.Workers.Peek()))
	}
	if len(rehydrated.Workers.Peek()) != 2 {
		t.Fatalf("expected rehydrated prior-turn subagents kept for inspection, got %d", len(rehydrated.Workers.Peek()))
	}

	existingWorkers := append([]chatui.WorkerEntry(nil), rehydrated.Workers.Peek()...)
	rehydrated.Workers.Set(append(existingWorkers, chatui.WorkerEntry{
		ID:         "live-active-sub",
		Name:       "Live Active Sub",
		Kind:       "subagent",
		Status:     "running",
		Transcript: chatui.NewSessionState("live-active-sub", "Live Active Sub"),
	}))

	olderBatch := mapHistoryItemsToBatch([]chatHistoryItem{
		{
			ItemID:         "h-sub-0",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			TurnItemID:     "turn-0",
			LifecycleState: "completed",
			PayloadJSON:    `{"tool_name":"invoke_subagent","raw_input":{"Role":"Ancient Sub","Prompt":"Old"},"output":"Done"}`,
		},
		{
			ItemID:          "h-sub-child-tool",
			Kind:            journal.ItemKindToolCall,
			Role:            "tool",
			TurnItemID:      "turn-0",
			LifecycleState:  "completed",
			ProducerAgentID: "09a85534-48ba-4690-b0d2-09087577d0aa",
			PayloadJSON:     `{"tool_name":"read_file","raw_input":{"Path":"handle-event-for-ui.ts"},"output":"ok"}`,
		},
		{
			ItemID:          "h-sub-child-running-status",
			Kind:            journal.ItemKindStatus,
			Role:            "system",
			TurnItemID:      "turn-0",
			LifecycleState:  "running",
			ProducerAgentID: "8712220c-1081-4646-9579-694a1a6943a3",
			PayloadJSON:     `{"subagent_status":"running"}`,
		},
		{
			ItemID:          "h-live-older-tool",
			Kind:            journal.ItemKindToolCall,
			Role:            "tool",
			TurnItemID:      "turn-0",
			LifecycleState:  "completed",
			ProducerAgentID: "live-active-sub",
			PayloadJSON:     `{"tool_name":"read_file","raw_input":{"Path":"earlier.go"},"output":"ok"}`,
		},
	}, false)
	applyHistorySubagentsToSession(rehydrated, olderBatch, true)
	dockAfterOlder := chatui.DockWorkers(rehydrated.Workers.Peek())
	if len(dockAfterOlder) != 1 || dockAfterOlder[0].ID != "live-active-sub" || dockAfterOlder[0].Status != "running" {
		t.Fatalf("expected only still-live subagent in dock after older-history prepend, got %+v", dockAfterOlder)
	}
	for _, w := range rehydrated.Workers.Peek() {
		if w.ID == "live-active-sub" {
			continue
		}
		if w.Status == "running" {
			t.Fatalf("expected older-history worker %q settled out of running, got %+v", w.ID, w)
		}
		if w.Transcript != nil && w.Transcript.Busy.Peek() {
			t.Fatalf("expected older-history worker %q transcript Busy=false", w.ID)
		}
	}
	assertReactiveClean(t, tt)
}

func TestHistorySubagentsReconcileLegacyOrphanInvocations(t *testing.T) {
	t.Run("legacy_wiped_status_reconciles_three_completed_subagents", func(t *testing.T) {
		sess := chatui.NewSessionState("legacy-sub", "Legacy")
		batch := mapHistoryItemsToBatch([]chatHistoryItem{
			{
				ItemID:         "u-1",
				Kind:           journal.ItemKindMessage,
				Role:           "user",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"text":"Simplify and push"}`,
			},
			{
				ItemID:         "call-1",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"tool_name":"invoke_subagent","raw_input":{"Role":"Core Edge Plugins Simplifier","Prompt":"Simplify core"}}`,
			},
			{
				ItemID:         "call-2",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"tool_name":"invoke_subagent","raw_input":{"Role":"Desktop Pollers DX11 Simplifier","Prompt":"Simplify desktop"}}`,
			},
			{
				ItemID:         "call-3",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"tool_name":"invoke_subagent","raw_input":{"Role":"UI Bloub Shimmer Simplifier","Prompt":"Simplify UI"}}`,
			},
			{
				ItemID:          "sub-status:286fc3b8-56d2-4d71-ab9a-2fd24b0e4e24",
				Kind:            journal.ItemKindStatus,
				Role:            "system",
				TurnItemID:      "turn-1",
				LifecycleState:  "completed",
				ProducerAgentID: "286fc3b8-56d2-4d71-ab9a-2fd24b0e4e24",
				PayloadJSON:     `{"subagent_status":"done","stop_reason":"done"}`,
			},
			{
				ItemID:          "sub-status:6b9bcc49-1dd9-4ae3-a12e-85bef6bdbe3a",
				Kind:            journal.ItemKindStatus,
				Role:            "system",
				TurnItemID:      "turn-1",
				LifecycleState:  "completed",
				ProducerAgentID: "6b9bcc49-1dd9-4ae3-a12e-85bef6bdbe3a",
				PayloadJSON:     `{"subagent_status":"done","stop_reason":"done"}`,
			},
			{
				ItemID:          "sub-status:ee042d64-1032-4236-9927-3e7cd6ee4318",
				Kind:            journal.ItemKindStatus,
				Role:            "system",
				TurnItemID:      "turn-1",
				LifecycleState:  "completed",
				ProducerAgentID: "ee042d64-1032-4236-9927-3e7cd6ee4318",
				PayloadJSON:     `{"subagent_status":"done","stop_reason":"done"}`,
			},
			{
				ItemID:          "child-msg-1",
				Kind:            journal.ItemKindMessage,
				Role:            "assistant",
				TurnItemID:      "turn-1",
				LifecycleState:  "completed",
				ProducerAgentID: "ee042d64-1032-4236-9927-3e7cd6ee4318",
				PayloadJSON:     `{"text":"Simplification complete and verified"}`,
			},
		}, false)

		applyHistorySubagentsToSession(sess, batch, false)
		workers := sess.Workers.Peek()
		if len(workers) != 3 {
			t.Fatalf("expected 3 reconciled workers (no duplicates), got %d: %+v", len(workers), workers)
		}
		want := []struct {
			id   string
			name string
		}{
			{"286fc3b8-56d2-4d71-ab9a-2fd24b0e4e24", "Core Edge Plugins Simplifier"},
			{"6b9bcc49-1dd9-4ae3-a12e-85bef6bdbe3a", "Desktop Pollers DX11 Simplifier"},
			{"ee042d64-1032-4236-9927-3e7cd6ee4318", "UI Bloub Shimmer Simplifier"},
		}
		for i, w := range workers {
			if w.ID != want[i].id || w.Name != want[i].name || w.Status != "done" {
				t.Fatalf("worker[%d] = {id:%q name:%q status:%q}, want {id:%q name:%q status:done}",
					i, w.ID, w.Name, w.Status, want[i].id, want[i].name)
			}
			if w.Transcript != nil && w.Transcript.Busy.Peek() {
				t.Fatalf("worker[%d] transcript should not be busy", i)
			}
		}
	})

	t.Run("active_background_subagent_stays_running_on_idle_parent", func(t *testing.T) {
		sess := chatui.NewSessionState("bg-sub", "BG")
		batch := mapHistoryItemsToBatch([]chatHistoryItem{
			{
				ItemID:         "u-1",
				Kind:           journal.ItemKindMessage,
				Role:           "user",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"text":"Run background check"}`,
			},
			{
				ItemID:         "call-bg-1",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"tool_name":"invoke_subagent","raw_input":{"Role":"BG Worker","Prompt":"Work"}}`,
			},
			{
				ItemID:          "sub-status:uuid-bg-1",
				Kind:            journal.ItemKindStatus,
				Role:            "system",
				TurnItemID:      "turn-1",
				LifecycleState:  "running",
				ProducerAgentID: "uuid-bg-1",
				PayloadJSON:     `{"subagent_status":"running","alias_id":"call-bg-1","name":"BG Worker"}`,
			},
			{
				ItemID:         "turn-1",
				Kind:           journal.ItemKindTurn,
				Role:           "system",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				PayloadJSON:    `{"duration_ms":1200}`,
			},
		}, false)

		applyHistorySubagentsToSession(sess, batch, false)
		workers := sess.Workers.Peek()
		if len(workers) != 1 || workers[0].ID != "uuid-bg-1" || workers[0].Name != "BG Worker" || workers[0].Status != "running" {
			t.Fatalf("expected active background subagent to stay running, got %+v", workers)
		}
	})
}

func TestAsyncSubagentLaunchStaysRunningUntilCompletedAndCoexistsWithSwarmTab(t *testing.T) {
	loadGhosttyForTest(t)

	dir := t.TempDir()
	st := config.DefaultSettings()
	st.Locale = "zh-CN"
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		Settings:    &st,
		TerminalDir: dir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer sh.Close()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)
	sess.AgentID.Set("agy")
	sh.OpenRightSidebar(RightSubagent)
	tt.Frame()

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: true,
		Items: []journal.WireItem{
			{
				ItemID:         "call-async-1",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				ToolName:       "invoke_subagent",
				RawInput:       json.RawMessage(`{"Role":"Backend Title Sync Engineer","Prompt":"Implement title sync"}`),
				OutputHead: "Created the following subagent:\n" +
					`{"conversationId":"sub-conv-1","logAbsoluteUri":"file:///tmp/t.jsonl"}` +
					"\nThe subagent will send you a message when it has completed its task.",
			},
		},
	})
	tt.Frame()

	workers := sess.Workers.Peek()
	if len(workers) != 1 || workers[0].ID != "sub-conv-1" || workers[0].Status != "running" {
		t.Fatalf("expected async invoke_subagent to remain running after launch receipt, got %+v", workers)
	}
	if workers[0].Transcript != nil && workers[0].Transcript.Row("sub-result-sub-conv-1") != nil {
		t.Fatal("async launch receipt should not be written as final subagent assistant reply")
	}

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: true,
		Items: []journal.WireItem{
			{
				ItemID:          "sub-status:sub-conv-1",
				Kind:            journal.ItemKindStatus,
				Role:            "system",
				TurnItemID:      "turn-1",
				ProducerAgentID: "sub-conv-1",
				LifecycleState:  "completed",
				PayloadJSON:     `{"subagent_status":"done"}`,
			},
		},
	})
	tt.Frame()

	workers = sess.Workers.Peek()
	if len(workers) != 1 || workers[0].Status != "done" {
		t.Fatalf("expected subagent status done after completion event, got %+v", workers)
	}

	sh.handleSwarmEvent(sess.SessionID, swarmcore.Snapshot{
		HasSwarm:    true,
		Status:      swarmcore.StatusLive,
		Title:       "Cluster Test",
		ActiveCount: 1,
		Members:     []swarmcore.Member{{Name: "coordinator", Group: "working"}},
	})
	tt.Frame()

	if _, ok := tt.Find("Right Sidebar Subagent"); !ok {
		t.Fatal("expected separate Right Sidebar Subagent tab to remain visible alongside Swarm")
	}
	if _, ok := tt.Find("Right Sidebar Swarm"); !ok {
		t.Fatal("expected Right Sidebar Swarm tab when swarm is active")
	}
	if !tt.HasText("集群 1") {
		t.Fatalf("expected zh-CN swarm tab label to use 集群, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestSubagentAliasStatusMergesEmptyACPInvokeAndUpdatesBusy(t *testing.T) {
	loadGhosttyForTest(t)

	dir := t.TempDir()
	st := config.DefaultSettings()
	st.Locale = "en"
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		Settings:    &st,
		TerminalDir: dir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer sh.Close()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)
	sess.AgentID.Set("agy")

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: true,
		Items: []journal.WireItem{
			{
				ItemID:         "call-acp-empty",
				Kind:           journal.ItemKindToolCall,
				Role:           "tool",
				TurnItemID:     "turn-1",
				LifecycleState: "completed",
				ToolName:       "invoke_subagent",
				RawInput:       json.RawMessage(`{"Role":"Transcript Watcher","Prompt":"Audit logs"}`),
			},
			{
				ItemID:          "sub-status:sub-conv-acp",
				Kind:            journal.ItemKindStatus,
				Role:            "system",
				TurnItemID:      "turn-1",
				ProducerAgentID: "sub-conv-acp",
				LifecycleState:  "running",
				PayloadJSON:     `{"subagent_status":"running","alias_id":"call-acp-empty","name":"Transcript Watcher"}`,
			},
			{
				ItemID:          "sub-tool-acp-1",
				Kind:            journal.ItemKindToolCall,
				Role:            "tool",
				TurnItemID:      "turn-1",
				ProducerAgentID: "sub-conv-acp",
				LifecycleState:  "running",
				ToolName:        "read_file",
				FilePath:        "core/chat/live.go",
			},
		},
	})
	tt.Frame()

	workers := sess.Workers.Peek()
	if len(workers) != 1 || workers[0].ID != "sub-conv-acp" || workers[0].Status != "running" {
		t.Fatalf("expected alias merge into single running sub-conv-acp worker, got %+v", workers)
	}
	if workers[0].Transcript == nil || !workers[0].Transcript.Busy.Peek() {
		t.Fatalf("expected merged subagent transcript Busy=true")
	}
	if workers[0].Transcript.Row("sub-tool-acp-1") == nil {
		t.Fatalf("expected live tool call routed into merged subagent transcript")
	}

	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		Type:        journal.WireEventBatch,
		TurnRunning: false,
		Items: []journal.WireItem{
			{
				ItemID:          "sub-status:sub-conv-acp",
				Kind:            journal.ItemKindStatus,
				Role:            "system",
				TurnItemID:      "turn-1",
				ProducerAgentID: "sub-conv-acp",
				LifecycleState:  "completed",
				PayloadJSON:     `{"subagent_status":"done"}`,
			},
		},
	})
	tt.Frame()

	workers = sess.Workers.Peek()
	if len(workers) != 1 || workers[0].Status != "done" {
		t.Fatalf("expected subagent status done after completion status, got %+v", workers)
	}
	if workers[0].Transcript.Busy.Peek() {
		t.Fatalf("expected subagent transcript Busy=false after completion")
	}
	assertReactiveClean(t, tt)
}

func TestRightSidebarAdaptive70PercentExpandAndSplit(t *testing.T) {
	loadGhosttyForTest(t)

	dir := t.TempDir()
	st := config.DefaultSettings()
	st.Locale = "en"
	st.Layout.SidebarOpen = false
	st.Layout.RightBoardOpen = true
	st.Layout.RightBoardWidth = 380

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		Settings:    &st,
		TerminalDir: dir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1600, 800)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	rightRect, ok := tt.Find("Right Sidebar")
	if !ok {
		t.Fatal("Right Sidebar not found")
	}
	if rightRect.W != 380 {
		t.Fatalf("initial right sidebar width = %.1f, want 380", rightRect.W)
	}

	splitter, ok := tt.Find("Resize right sidebar")
	if !ok {
		t.Fatal("Resize right sidebar handle not found")
	}
	if _, ok := tt.Find("Expand right sidebar to full width"); ok {
		t.Fatal("expand button must not be visible before dragging past 70%")
	}

	startPt := splitter.Center()
	tt.Press(startPt, 0)
	tt.MoveTo(ui.Point{X: startPt.X - 780, Y: startPt.Y})
	tt.Frame()
	tt.Release(ui.Point{X: startPt.X - 780, Y: startPt.Y})
	tt.Frame()

	rightRect, _ = tt.Find("Right Sidebar")
	if rightRect.W < 1118 || rightRect.W > 1122 {
		t.Fatalf("right sidebar width capped at 70%% of 1600 = %.1f, want ~1120", rightRect.W)
	}
	expandBtn, ok := tt.Find("Expand right sidebar to full width")
	if !ok {
		t.Fatal("expected expand button after pulling left past 70%")
	}
	rightMidY := rightRect.Y + rightRect.H/2
	btnMidY := expandBtn.Y + expandBtn.H/2
	if btnMidY < rightMidY-4 || btnMidY > rightMidY+4 {
		t.Fatalf("expand button vertical center = %.1f, want near %.1f", btnMidY, rightMidY)
	}
	if expandBtn.X+expandBtn.W/2 < rightRect.X-3 || expandBtn.X+expandBtn.W/2 > rightRect.X+3 {
		t.Fatalf("expand button horizontal center = %.1f, want straddling left border %.1f",
			expandBtn.X+expandBtn.W/2, rightRect.X)
	}

	splitter, _ = tt.Find("Resize right sidebar")
	dragBackStart := ui.Point{X: splitter.Center().X, Y: rightRect.Y + 40}
	tt.Press(dragBackStart, 0)
	tt.MoveTo(ui.Point{X: dragBackStart.X + 80, Y: dragBackStart.Y})
	tt.Frame()
	tt.Release(ui.Point{X: dragBackStart.X + 80, Y: dragBackStart.Y})
	tt.Frame()
	if _, ok := tt.Find("Expand right sidebar to full width"); ok {
		t.Fatal("expand button must hide after dragging back below 70%")
	}

	splitter, _ = tt.Find("Resize right sidebar")
	pullAgain := ui.Point{X: splitter.Center().X, Y: rightRect.Y + 40}
	tt.Press(pullAgain, 0)
	tt.MoveTo(ui.Point{X: pullAgain.X - 160, Y: pullAgain.Y})
	tt.Frame()
	tt.Release(ui.Point{X: pullAgain.X - 160, Y: pullAgain.Y})
	tt.Frame()

	if err := tt.Click("Expand right sidebar to full width"); err != nil {
		t.Fatalf("Click expand button: %v", err)
	}
	tt.Frame()
	if !sh.RightSidebarExpanded() {
		t.Fatal("expected RightSidebarExpanded() == true after clicking expand button")
	}
	rightRect, _ = tt.Find("Right Sidebar")
	if rightRect.X > 1 || rightRect.W < 1598 {
		t.Fatalf("expanded right sidebar (left closed) rect = %+v, want flush [0, 1600]", rightRect)
	}
	if _, ok := tt.Find("Split right sidebar back to 70%"); ok {
		t.Fatal("split button must stay hidden until hovering the middle of the left border")
	}

	sh.ToggleSidebar()
	tt.Frame()
	tt.Frame()
	leftRect, ok := tt.Find("Workbench sidebar")
	if !ok {
		t.Fatal("Workbench sidebar not found after toggling open")
	}
	rightRect, _ = tt.Find("Right Sidebar")
	wantLeftEdge := leftRect.X + leftRect.W
	if rightRect.X < wantLeftEdge-1 || rightRect.X > wantLeftEdge+1 {
		t.Fatalf("expanded right sidebar X = %.1f, want flush with left sidebar %.1f", rightRect.X, wantLeftEdge)
	}
	if rightRect.W < 1600-wantLeftEdge-1 || rightRect.W > 1600-wantLeftEdge+1 {
		t.Fatalf("expanded right sidebar W = %.1f, want %.1f", rightRect.W, 1600-wantLeftEdge)
	}

	tt.MoveTo(ui.Point{X: rightRect.X + 4, Y: rightRect.Y + 40})
	tt.Frame()
	if _, ok := tt.Find("Split right sidebar back to 70%"); ok {
		t.Fatal("hovering top of left border must not show split button")
	}

	splitEdge, ok := tt.Find("Right sidebar split edge")
	if !ok {
		t.Fatal("Right sidebar split edge hover zone not found")
	}
	tt.MoveTo(splitEdge.Center())
	tt.Frame()
	splitBtn, ok := tt.Find("Split right sidebar back to 70%")
	if !ok {
		t.Fatal("expected split button when hovering middle of left border in expanded mode")
	}
	tt.ClickAt(splitBtn.Center())
	tt.Frame()
	tt.Frame()

	if sh.RightSidebarExpanded() {
		t.Fatal("expected RightSidebarExpanded() == false after clicking split button")
	}
	availW := 1600 - wantLeftEdge
	want70 := rightSidebarMaxNormalWidth(availW)
	rightRect, _ = tt.Find("Right Sidebar")
	if rightRect.W < want70-2 || rightRect.W > want70+2 {
		t.Fatalf("split-back right sidebar width = %.1f, want 70%% of %.1f (~%.1f)", rightRect.W, availW, want70)
	}

	tt.Resize(1000, 800)
	tt.Frame()
	tt.Frame()
	leftRect, _ = tt.Find("Workbench sidebar")
	availSmall := 1000 - (leftRect.X + leftRect.W)
	wantSmall70 := rightSidebarMaxNormalWidth(availSmall)
	rightRect, _ = tt.Find("Right Sidebar")
	if rightRect.W < wantSmall70-2 || rightRect.W > wantSmall70+2 {
		t.Fatalf("resized right sidebar width = %.1f, want 70%% of %.1f (~%.1f)", rightRect.W, availSmall, wantSmall70)
	}

	assertReactiveClean(t, tt)
}

type resolvingGitService struct {
	topRoot string
	status  wscontract.RepoStatus
	diffs   []wscontract.FileDiff
}

func (g *resolvingGitService) ResolveRepoRoot(_ context.Context, _ string) (string, error) {
	return g.topRoot, nil
}

func (g *resolvingGitService) Status(_ context.Context, _ string) (wscontract.RepoStatus, error) {
	return g.status, nil
}

func (g *resolvingGitService) DiffWorktree(_ context.Context, _ string) ([]wscontract.FileDiff, error) {
	return g.diffs, nil
}

func (g *resolvingGitService) MergeBase(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

func (g *resolvingGitService) DiffMergeBase(_ context.Context, _, _ string) ([]wscontract.FileDiff, error) {
	return g.diffs, nil
}

func (g *resolvingGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func TestReviewOpenFileUsesResolvedSubdirTopLevelRoot(t *testing.T) {
	loadGhosttyForTest(t)

	topDir := t.TempDir()
	subDir := filepath.Join(topDir, "desktop")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	targetFile := filepath.Join(subDir, "sample.go")
	if err := os.WriteFile(targetFile, []byte("package desktop\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	gitSvc := &resolvingGitService{
		topRoot: topDir,
		status: wscontract.RepoStatus{
			Branch:  "main",
			Entries: []wscontract.StatusEntry{{Path: "desktop/sample.go", Worktree: 'M'}},
		},
		diffs: []wscontract.FileDiff{{
			Path:      "desktop/sample.go",
			Additions: 1,
			Patch:     "--- a/desktop/sample.go\n+++ b/desktop/sample.go\n@@ -1 +1,2 @@\n package desktop\n+// hi\n",
		}},
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: subDir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.ToggleGitReview()
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return len(sh.ReviewState().WorktreeCards()) == 1
	}) {
		t.Fatal("review cards did not load")
	}
	if got := sh.ReviewState().EffectiveRepoRoot(); !strings.EqualFold(filepath.Clean(got), filepath.Clean(topDir)) {
		t.Fatalf("EffectiveRepoRoot() = %q, want %q", got, topDir)
	}

	if err := tt.Click("Open file desktop/sample.go"); err != nil {
		t.Fatalf("click Open file desktop/sample.go: %v", err)
	}
	tt.Frame()
	gotLink := sh.PreviewState().CurrentLink()
	if !strings.EqualFold(filepath.Clean(gotLink.NativePath), filepath.Clean(targetFile)) {
		t.Fatalf("PreviewState opened %q, want %q", gotLink.NativePath, targetFile)
	}
	if sh.PreviewState().Mode() != preview.ModeText {
		t.Fatalf("PreviewState().Mode() = %v, want ModeText", sh.PreviewState().Mode())
	}
}

func TestSSHWorkspaceClearsReviewTargetAndBlocksRemoteOpenAndOSC7(t *testing.T) {
	loadGhosttyForTest(t)

	localDir := t.TempDir()
	extCalls := 0
	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{Branch: "main"},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
		ExternalOpener: func(_ preview.ResolvedLink) error {
			extCalls++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.gitPollInterval = 40 * time.Millisecond
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.ToggleGitReview()
	tt.Frame()
	sh.wb.gitPollMu.Lock()
	pollerRunning := sh.wb.gitPollCancel != nil
	sh.wb.gitPollMu.Unlock()
	if !pollerRunning {
		t.Fatal("expected git poller running on local repo before SSH switch")
	}

	envSSH := rpcv1.Environment{
		ID:    "ssh:prod",
		Kind:  coreprojects.EnvKindSSH,
		Label: "prod",
		SSHConfig: &rpcv1.SSHConfig{
			Host: "prod.example",
			User: "ops",
		},
	}
	wsSSH := rpcv1.Workspace{
		ID:    "ws-ssh",
		EnvID: envSSH.ID,
		Path:  "/srv/app",
	}
	sh.syncWorkspaceContext(wsSSH, envSSH)
	tt.Frame()

	if got := sh.ReviewState().RepoRoot(); got != "" {
		t.Fatalf("reviewState.RepoRoot() after SSH switch = %q, want empty", got)
	}
	revHost, revSvc := sh.activeReviewGitService()
	if revHost.Kind != wscontract.HostRemote || revSvc != nil {
		t.Fatalf("activeReviewGitService() = (%+v, %v), want (HostRemote, nil)", revHost, revSvc)
	}
	sh.wb.gitPollMu.Lock()
	stillPolling := sh.wb.gitPollCancel != nil
	sh.wb.gitPollMu.Unlock()
	if stillPolling {
		t.Fatal("git poller must stop after switching to SSH workspace")
	}

	sshSpec := termcontract.SessionLaunchSpec{
		Host: termcontract.HostLocal,
		SSH:  &termcontract.SSHSpec{Host: "prod.example"},
	}
	for _, remotePath := range []string{"/etc/hosts", "/mnt/d/repo", "~", "relative"} {
		if dir, ok := resolvePaneGitDir(sshSpec, remotePath); ok {
			t.Fatalf("resolvePaneGitDir(sshSpec, %q) = (%q, true), want (\"\", false)", remotePath, dir)
		}
	}

	remoteLink := preview.ResolvedLink{
		Raw:      "/etc/hosts",
		Host:     wscontract.Host{Kind: wscontract.HostRemote, ID: "ssh:prod"},
		HostPath: "/etc/hosts",
	}
	if err := sh.openLinkExternal(remoteLink); !errors.Is(err, preview.ErrRemoteNotLocal) {
		t.Fatalf("openLinkExternal(HostRemote) err = %v, want ErrRemoteNotLocal", err)
	}
	if extCalls != 0 {
		t.Fatalf("ExternalOpener called %d times for HostRemote link, want 0", extCalls)
	}
}

func TestUnexpandedTildeWSLTabClearsStaleRepoAndPopulatesOnOSC7(t *testing.T) {
	loadGhosttyForTest(t)

	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "local.txt"), []byte("local"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	const distro = "Ubuntu-24.04"
	const wslEnvID = "wsl:" + distro

	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{Branch: "main"},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.gitPollInterval = 40 * time.Millisecond
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.ToggleGitReview()
	tt.Frame()
	if sh.wb.filesModel.Root() == "" || len(sh.wb.filesModel.VisibleRows()) == 0 {
		t.Fatalf("expected populated local filesModel before WSL switch, root=%q rows=%d",
			sh.wb.filesModel.Root(), len(sh.wb.filesModel.VisibleRows()))
	}

	envWSL := rpcv1.Environment{
		ID:        wslEnvID,
		Kind:      coreprojects.EnvKindWSL,
		Label:     distro,
		WSLDistro: distro,
	}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
			envWSL,
		},
	})

	if _, err := sh.LaunchEnvTab(envWSL, newTabScopeStandalone, ""); err != nil {
		t.Fatalf("LaunchEnvTab(WSL): %v", err)
	}
	tt.Frame()

	if got := sh.wb.reviewState.RepoRoot(); got != "" {
		t.Fatalf("reviewState.RepoRoot() on unexpanded-tilde WSL tab = %q, want empty", got)
	}
	sh.wb.gitPollMu.Lock()
	polling := sh.wb.gitPollCancel != nil
	sh.wb.gitPollMu.Unlock()
	if polling {
		t.Fatal("git poller must stop when switching to unexpanded-tilde WSL tab")
	}
	if sh.wb.filesModel.Host().Kind != wscontract.HostWSL || sh.wb.filesModel.Host().Distro != distro {
		t.Fatalf("filesModel host = %+v, want HostWSL(%s)", sh.wb.filesModel.Host(), distro)
	}
	if got := sh.wb.filesModel.Root(); got != "" {
		t.Fatalf("filesModel.Root() on unexpanded-tilde WSL tab = %q, want empty", got)
	}
	if rows := sh.wb.filesModel.VisibleRows(); len(rows) != 0 {
		t.Fatalf("filesModel.VisibleRows() on unexpanded-tilde WSL tab = %d, want 0", len(rows))
	}

	paneID := sh.Workspace().ActivePaneID()
	sh.Workspace().HandleOSC7(paneID, termcontract.OSC7Event{Path: "/home/xu/repo"})
	sh.syncActiveTabMetadata()
	if got := sh.wb.reviewState.RepoRoot(); got != "/home/xu/repo" {
		t.Fatalf("after OSC 7: reviewState.RepoRoot() = %q, want /home/xu/repo", got)
	}
	if got := sh.wb.filesModel.Root(); got != "/home/xu/repo" {
		t.Fatalf("after OSC 7: filesModel.Root() = %q, want /home/xu/repo", got)
	}
}

func TestLaunchProfileTabInGroupScopeSkipsForeignWSLandSSHContext(t *testing.T) {
	localDir := t.TempDir()
	var (
		mu    sync.Mutex
		specs []termcontract.SessionLaunchSpec
	)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: func(fctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			mu.Lock()
			specs = append(specs, spec)
			mu.Unlock()
			return pipeConnFactory(fctx, spec)
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	envWSL := rpcv1.Environment{
		ID:        "wsl:Ubuntu-24.04",
		Kind:      coreprojects.EnvKindWSL,
		Label:     "Ubuntu-24.04",
		WSLDistro: "Ubuntu-24.04",
	}
	envSSH := rpcv1.Environment{
		ID:    "ssh:prod",
		Kind:  coreprojects.EnvKindSSH,
		Label: "prod",
		SSHConfig: &rpcv1.SSHConfig{
			Host: "prod.example",
			User: "ops",
		},
	}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
			envWSL,
			envSSH,
		},
		Projects: []rpcv1.Project{
			{ID: "proj-remote", DisplayName: "RemoteProj"},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-wsl", ProjectID: "proj-remote", EnvID: envWSL.ID, Path: "/home/xu/repo"},
			{ID: "ws-ssh", ProjectID: "proj-remote", EnvID: envSSH.ID, Path: "/srv/app"},
		},
	})

	profile := LocalShellProfile{Kind: termcontract.ShellPwsh}

	wslTabID, err := sh.openAndActivateTerminalTab(
		termcontract.SessionLaunchSpec{Host: termcontract.HostWSL, WSLDistro: "Ubuntu-24.04", CWD: "/home/xu/repo"},
		tabWorkspaceBinding{ProjectID: "proj-remote", WorkspaceID: "ws-wsl", EnvID: envWSL.ID, WorkspaceDir: "/home/xu/repo"},
		"",
	)
	if err != nil {
		t.Fatalf("open WSL tab: %v", err)
	}
	_ = wslTabID

	localFromWSL, err := sh.LaunchProfileTab(profile, newTabScopeGroup, "")
	if err != nil {
		t.Fatalf("LaunchProfileTab from WSL group: %v", err)
	}
	mu.Lock()
	wslLaunched := specs[len(specs)-1]
	mu.Unlock()
	if wslLaunched.CWD == "/home/xu/repo" || strings.HasPrefix(wslLaunched.CWD, "~") {
		t.Fatalf("local tab from WSL group copied foreign CWD %q", wslLaunched.CWD)
	}
	if b, ok := sh.terminalTabBinding(localFromWSL); ok && (b.EnvID == envWSL.ID || b.WorkspaceDir == "/home/xu/repo") {
		t.Fatalf("local tab from WSL group copied foreign binding %+v", b)
	}

	_, err = sh.openAndActivateTerminalTab(
		termcontract.SessionLaunchSpec{Host: termcontract.HostLocal, SSH: &termcontract.SSHSpec{Host: "prod.example", RemoteDir: "/srv/app"}},
		tabWorkspaceBinding{ProjectID: "proj-remote", WorkspaceID: "ws-ssh", EnvID: envSSH.ID, WorkspaceDir: "/srv/app"},
		"",
	)
	if err != nil {
		t.Fatalf("open SSH tab: %v", err)
	}

	localFromSSH, err := sh.LaunchProfileTab(profile, newTabScopeGroup, "")
	if err != nil {
		t.Fatalf("LaunchProfileTab from SSH group: %v", err)
	}
	mu.Lock()
	sshLaunched := specs[len(specs)-1]
	mu.Unlock()
	if sshLaunched.CWD == "/srv/app" {
		t.Fatalf("local tab from SSH group copied foreign CWD %q", sshLaunched.CWD)
	}
	if b, ok := sh.terminalTabBinding(localFromSSH); ok && (b.EnvID == envSSH.ID || b.WorkspaceDir == "/srv/app") {
		t.Fatalf("local tab from SSH group copied foreign binding %+v", b)
	}
}

type gatedSwitchGitService struct {
	mu       sync.Mutex
	calls    []string
	blockDir string
	started  chan struct{}
	release  chan struct{}
	branches map[string]string
}

func (g *gatedSwitchGitService) Status(ctx context.Context, root string) (wscontract.RepoStatus, error) {
	g.mu.Lock()
	g.calls = append(g.calls, root)
	shouldBlock := g.blockDir != "" && root == g.blockDir
	started := g.started
	release := g.release
	branch := g.branches[root]
	if shouldBlock {
		g.blockDir = ""
	}
	g.mu.Unlock()

	if shouldBlock {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return wscontract.RepoStatus{}, ctx.Err()
		}
	}
	return wscontract.RepoStatus{Branch: branch}, nil
}

func (g *gatedSwitchGitService) DiffWorktree(_ context.Context, _ string) ([]wscontract.FileDiff, error) {
	return nil, nil
}

func (g *gatedSwitchGitService) MergeBase(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

func (g *gatedSwitchGitService) DiffMergeBase(_ context.Context, _, _ string) ([]wscontract.FileDiff, error) {
	return nil, nil
}

func (g *gatedSwitchGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func (g *gatedSwitchGitService) recordedCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

func TestGitRefreshCancelsDebounceTimerAndPreservesDirtyPaneIDOnSwitch(t *testing.T) {
	loadGhosttyForTest(t)

	dirA := t.TempDir()
	dirB := t.TempDir()
	gitSvc := &gatedSwitchGitService{
		blockDir: dirA,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		branches: map[string]string{
			dirA: "branch-a",
			dirB: "branch-b",
		},
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: dirA,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	tabA := sh.Workspace().ActiveTabID()
	paneA := sh.Workspace().ActivePaneID()
	tabB, err := sh.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	paneB := tabB.ActivePaneID

	sh.applyReviewTarget(sh.wb.host, gitSvc, dirA, true)
	sh.refreshGitWithDelay(dirA, paneA, 40*time.Millisecond)
	sh.applyReviewTarget(sh.wb.host, gitSvc, dirB, true)
	time.Sleep(80 * time.Millisecond)
	for _, c := range gitSvc.recordedCalls() {
		if c == dirA {
			t.Fatalf("cancelled debounce timer still invoked git service on stale dirA %q", dirA)
		}
	}

	sh.applyReviewTarget(sh.wb.host, gitSvc, dirA, true)
	sh.runGitRefresh(dirA, paneA, false)
	select {
	case <-gitSvc.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight dirA git refresh to start")
	}

	sh.applyReviewTarget(sh.wb.host, gitSvc, dirB, true)
	sh.runGitRefresh(dirB, paneB, false)
	close(gitSvc.release)

	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.ReviewState().RepoStatus().Branch == "branch-b"
	}) {
		t.Fatalf("dirty follow-up did not apply branch-b: status=%+v", sh.ReviewState().RepoStatus())
	}
	tt.Frame()
	if !tt.HasText("branch-b") {
		t.Fatalf("expected paneB footer to render branch-b, texts=%v", tt.Texts())
	}
	if err := sh.Workspace().SelectTab(tabA); err != nil {
		t.Fatalf("SelectTab(tabA): %v", err)
	}
	tt.Frame()
	if tt.HasText("branch-b") {
		t.Fatalf("paneA was corrupted with paneB's branch-b, texts=%v", tt.Texts())
	}
}

func TestWindowPausedAtomicMirrorPausesReviewPollerSafely(t *testing.T) {
	loadGhosttyForTest(t)

	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{Branch: "main"},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.gitPollInterval = 25 * time.Millisecond
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.ToggleGitReview()
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return gitSvc.callCount() >= 1 }) {
		t.Fatal("initial review refresh did not run")
	}

	sh.postWindowPausedUI(true)
	if !sh.windowPausedAtomic.Load() {
		t.Fatal("windowPausedAtomic must immediately reflect true")
	}
	tt.Frame()
	waitUntilFrame(tt, 2*time.Second, func() bool {
		sh.wb.gitRefreshMu.Lock()
		inFlight := sh.wb.gitRefreshInFlight
		sh.wb.gitRefreshMu.Unlock()
		return !inFlight
	})
	pausedCount := gitSvc.callCount()
	time.Sleep(80 * time.Millisecond)
	tt.Frame()
	if got := gitSvc.callCount(); got != pausedCount {
		t.Fatalf("git poller ran while windowPausedAtomic was true: before=%d after=%d", pausedCount, got)
	}

	sh.postWindowPausedUI(false)
	if sh.windowPausedAtomic.Load() {
		t.Fatal("windowPausedAtomic must immediately reflect false")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return gitSvc.callCount() > pausedCount }) {
		t.Fatal("git poller did not resume after unpausing window")
	}
}

func TestEmptyWSLResetInPlaceAndUnboundSSHLocalRoundTrip(t *testing.T) {
	loadGhosttyForTest(t)

	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "local.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{Branch: "main"},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.filesPollInterval = 25 * time.Millisecond
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	origModel := sh.wb.filesModel
	localTabID := sh.Workspace().ActiveTabID()
	sh.OpenLeftPane(LeftFiles)
	tt.Frame()
	if sh.wb.filesModel.Host().Kind != wscontract.HostLocal || sh.wb.filesModel.Root() == "" {
		t.Fatalf("expected local filesModel populated before switch, host=%+v root=%q",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root())
	}

	envWSL := rpcv1.Environment{
		ID:        "wsl:Ubuntu-24.04",
		Kind:      coreprojects.EnvKindWSL,
		Label:     "Ubuntu-24.04",
		WSLDistro: "Ubuntu-24.04",
	}
	envSSH := rpcv1.Environment{
		ID:    "ssh:prod",
		Kind:  coreprojects.EnvKindSSH,
		Label: "prod",
		SSHConfig: &rpcv1.SSHConfig{
			Host: "prod.example",
			User: "ops",
		},
	}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
			envWSL,
			envSSH,
		},
		Projects: []rpcv1.Project{
			{ID: "proj-local", DisplayName: "LocalProj"},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-local", ProjectID: "proj-local", EnvID: coreprojects.EnvLocalID, Path: localDir, IsMain: true},
		},
	})

	if _, err := sh.LaunchEnvTab(envWSL, newTabScopeStandalone, ""); err != nil {
		t.Fatalf("LaunchEnvTab(WSL): %v", err)
	}
	tt.Frame()
	if sh.wb.filesModel != origModel {
		t.Fatal("resetEmptyWSLContext replaced filesModel pointer instead of clearing in-place")
	}
	if sh.wb.filesModel.Host().Kind != wscontract.HostWSL || sh.wb.filesModel.Root() != "" || len(sh.wb.filesModel.VisibleRows()) != 0 {
		t.Fatalf("unexpected filesModel after empty WSL switch: host=%+v root=%q rows=%d",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), len(sh.wb.filesModel.VisibleRows()))
	}

	if err := sh.SelectTab(localTabID); err != nil {
		t.Fatalf("SelectTab(local after WSL): %v", err)
	}
	tt.Frame()
	revHost, _ := sh.activeReviewGitService()
	if sh.wb.filesModel.Host().Kind != wscontract.HostLocal ||
		!sameFilesTarget(sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), sh.wb.host, localDir) {
		t.Fatalf("local filesModel not restored after WSL: host=%+v root=%q",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root())
	}
	if revHost.Kind != wscontract.HostLocal ||
		!sameFilesTarget(revHost, sh.wb.reviewState.RepoRoot(), sh.wb.host, localDir) {
		t.Fatalf("local review target not restored after WSL: host=%+v root=%q",
			revHost, sh.wb.reviewState.RepoRoot())
	}

	if _, err := sh.LaunchEnvTab(envSSH, newTabScopeStandalone, ""); err != nil {
		t.Fatalf("LaunchEnvTab(SSH): %v", err)
	}
	tt.Frame()
	if sh.wb.filesModel != origModel {
		t.Fatal("unbound SSH switch replaced filesModel pointer instead of clearing in-place")
	}
	if sh.wb.filesModel.Host().Kind != wscontract.HostRemote ||
		sh.wb.filesModel.Root() != "" || len(sh.wb.filesModel.VisibleRows()) != 0 {
		t.Fatalf("unbound SSH tab left stale filesModel: host=%+v root=%q rows=%d",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), len(sh.wb.filesModel.VisibleRows()))
	}
	revHost, _ = sh.activeReviewGitService()
	if revHost.Kind != wscontract.HostRemote || sh.wb.reviewState.RepoRoot() != "" {
		t.Fatalf("unbound SSH tab did not clear review target: host=%+v root=%q",
			revHost, sh.wb.reviewState.RepoRoot())
	}

	if err := sh.SelectTab(localTabID); err != nil {
		t.Fatalf("SelectTab(local after SSH): %v", err)
	}
	tt.Frame()
	revHost, _ = sh.activeReviewGitService()
	if sh.wb.filesModel.Host().Kind != wscontract.HostLocal ||
		!sameFilesTarget(sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), sh.wb.host, localDir) {
		t.Fatalf("local filesModel not restored after SSH: host=%+v root=%q",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root())
	}
	if revHost.Kind != wscontract.HostLocal ||
		!sameFilesTarget(revHost, sh.wb.reviewState.RepoRoot(), sh.wb.host, localDir) {
		t.Fatalf("local review target not restored after SSH: host=%+v root=%q",
			revHost, sh.wb.reviewState.RepoRoot())
	}

	sh.clearReviewTarget(wscontract.Host{Kind: wscontract.HostRemote, ID: "ssh:prod"})
	wsLocal := rpcv1.Workspace{ID: "ws-local", ProjectID: "proj-local", EnvID: coreprojects.EnvLocalID, Path: localDir}
	envLocal := rpcv1.Environment{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal}
	sh.syncWorkspaceContextIfChanged(wsLocal, envLocal)
	revHost, _ = sh.activeReviewGitService()
	if revHost.Kind != wscontract.HostLocal ||
		!sameFilesTarget(revHost, sh.wb.reviewState.RepoRoot(), sh.wb.host, localDir) {
		t.Fatalf("bound local workspace did not restore review target: host=%+v root=%q",
			revHost, sh.wb.reviewState.RepoRoot())
	}

	sh.clearReviewTarget(wscontract.Host{Kind: wscontract.HostRemote, ID: "ssh:prod"})
	sh.syncUnboundActiveTerminalFiles(localTabID)
	revHost, _ = sh.activeReviewGitService()
	if revHost.Kind != wscontract.HostLocal ||
		!sameFilesTarget(revHost, sh.wb.reviewState.RepoRoot(), sh.wb.host, localDir) {
		t.Fatalf("unbound local tab did not restore review target when filesModel matched: host=%+v root=%q",
			revHost, sh.wb.reviewState.RepoRoot())
	}
}

func TestFilesAutoRefreshAppliesPartialListingAndReviewRefreshIsAsync(t *testing.T) {
	loadGhosttyForTest(t)

	rootDir := t.TempDir()
	subDir := filepath.Join(rootDir, "gone")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatalf("WriteFile keep: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "inside.txt"), []byte("inside"), 0o600); err != nil {
		t.Fatalf("WriteFile inside: %v", err)
	}

	gitSvc := &gatedSwitchGitService{
		started: make(chan struct{}),
		release: make(chan struct{}),
		branches: map[string]string{
			rootDir: "initial-branch",
		},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: rootDir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	var partialErr atomic.Bool
	reader := files.DirReaderFunc(func(_ context.Context, hostDir string) ([]files.DirEntry, error) {
		if strings.EqualFold(filepath.Clean(hostDir), filepath.Clean(rootDir)) {
			if partialErr.Load() {
				return []files.DirEntry{
					{Name: "keep.txt", IsDir: false},
					{Name: "fresh.txt", IsDir: false},
				}, nil
			}
			return []files.DirEntry{
				{Name: "gone", IsDir: true},
				{Name: "keep.txt", IsDir: false},
			}, nil
		}
		if partialErr.Load() {
			return nil, errors.New("permission denied")
		}
		return []files.DirEntry{{Name: "inside.txt", IsDir: false}}, nil
	})
	sh.wb.filesModel.SetHost(sh.wb.host, sh.wb.mapper, reader)
	if err := sh.wb.filesModel.SetRoot(context.Background(), rootDir); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	if _, err := sh.wb.filesModel.ToggleExpand(context.Background(), "gone"); err != nil {
		t.Fatalf("ToggleExpand(gone): %v", err)
	}
	partialErr.Store(true)
	sh.refreshFilesModelAsync()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		hasFresh := false
		hasGone := false
		for _, row := range sh.wb.filesModel.VisibleRows() {
			if row.Name == "fresh.txt" {
				hasFresh = true
			}
			if row.Name == "gone" {
				hasGone = true
			}
		}
		return hasFresh && !hasGone
	}) {
		t.Fatalf("refreshFilesModelAsync did not apply partial listing: rows=%+v", sh.wb.filesModel.VisibleRows())
	}

	sh.ToggleGitReview()
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.ReviewState().RepoStatus().Branch == "initial-branch"
	}) {
		t.Fatalf("initial review branch not loaded: %+v", sh.ReviewState().RepoStatus())
	}
	sh.stopGitReviewAutoRefresh()

	gitSvc.mu.Lock()
	gitSvc.blockDir = rootDir
	gitSvc.branches[rootDir] = "refreshed-branch"
	gitSvc.mu.Unlock()

	clickDone := make(chan error, 1)
	go func() {
		clickDone <- tt.Click("Refresh changes")
	}()
	select {
	case cerr := <-clickDone:
		if cerr != nil {
			t.Fatalf("click Refresh changes: %v", cerr)
		}
	case <-time.After(1 * time.Second):
		close(gitSvc.release)
		t.Fatal("clicking Review Refresh blocked the UI thread while git Status was in flight")
	}
	select {
	case <-gitSvc.started:
	case <-time.After(2 * time.Second):
		close(gitSvc.release)
		t.Fatal("timed out waiting for async Review Refresh to start")
	}
	close(gitSvc.release)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.ReviewState().RepoStatus().Branch == "refreshed-branch"
	}) {
		t.Fatalf("async Review Refresh did not apply refreshed-branch: %+v", sh.ReviewState().RepoStatus())
	}
}

type feedPipeConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func newFeedPipeConn() *feedPipeConn {
	r, w := io.Pipe()
	return &feedPipeConn{r: r, w: w}
}

func (c *feedPipeConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *feedPipeConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *feedPipeConn) Close() error {
	_ = c.w.Close()
	return c.r.Close()
}

func TestBoundSSHTerminalTabPreservesFilesOnOSC7AndSelectTab(t *testing.T) {
	loadGhosttyForTest(t)

	const sshEnvID = "ssh:prod"
	const sshRoot = "/srv/app"
	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "local.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	srv := ipc.NewServer(ipc.ServerConfig{})
	srv.Register(rpcv1.MethodEnvBrowseDir, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req rpcv1.EnvBrowseDirParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.EnvID != sshEnvID {
			return nil, errors.New("unexpected env")
		}
		return rpcv1.EnvBrowseDirResult{
			EnvID: req.EnvID,
			Path:  sshRoot,
			Entries: []rpcv1.DirEntry{
				{Name: "srv_main.go", Path: sshRoot + "/srv_main.go", IsDir: false},
			},
		}, nil
	})

	var (
		connMu  sync.Mutex
		sshConn *feedPipeConn
	)
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: localDir,
		ConnFactory: func(_ context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			if spec.SSH != nil {
				c := newFeedPipeConn()
				connMu.Lock()
				sshConn = c
				connMu.Unlock()
				return c, nil
			}
			return newPipeConn(), nil
		},
		DaemonDialer: func(ctx context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			go func() { _ = srv.ServeConn(ctx, sSide) }()
			return ipc.NewClient(cSide, cfg), nil
		},
		GitService: &scriptedGitService{
			status: wscontract.RepoStatus{Branch: "main"},
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	localTabID := sh.Workspace().ActiveTabID()
	sh.OpenLeftPane(LeftFiles)
	tt.Frame()

	envSSH := rpcv1.Environment{
		ID:    sshEnvID,
		Kind:  coreprojects.EnvKindSSH,
		Label: "prod",
		SSHConfig: &rpcv1.SSHConfig{
			Host: "prod.example",
			User: "ops",
		},
	}
	projSSH := rpcv1.Project{ID: "proj-ssh", DisplayName: "ProdApp"}
	wsSSH := rpcv1.Workspace{ID: "ws-ssh", ProjectID: projSSH.ID, EnvID: sshEnvID, Path: sshRoot, IsMain: true}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"},
			envSSH,
		},
		Projects:   []rpcv1.Project{projSSH},
		Workspaces: []rpcv1.Workspace{wsSSH},
	})

	sshTabID, err := sh.OpenTerminalTabForWorkspace(projSSH, wsSSH, envSSH, "")
	if err != nil {
		t.Fatalf("OpenTerminalTabForWorkspace(SSH): %v", err)
	}
	hasSSHFile := func() bool {
		if sh.wb.filesModel.Host().Kind != wscontract.HostRemote ||
			sh.wb.filesModel.Host().ID != wscontract.HostID(sshEnvID) ||
			sh.wb.filesModel.Root() != sshRoot {
			return false
		}
		for _, row := range sh.wb.filesModel.VisibleRows() {
			if row.Name == "srv_main.go" {
				return true
			}
		}
		return false
	}
	if !waitUntilFrame(tt, 2*time.Second, hasSSHFile) {
		t.Fatalf("bound SSH filesModel did not populate: host=%+v root=%q rows=%+v",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), sh.wb.filesModel.VisibleRows())
	}

	connMu.Lock()
	activeSSHConn := sshConn
	connMu.Unlock()
	if activeSSHConn == nil {
		t.Fatal("expected SSH pipe conn")
	}
	if _, err := activeSSHConn.w.Write([]byte("\x1b]7;file://prod.example/srv/app/sub\x07")); err != nil {
		t.Fatalf("Write OSC 7: %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.activeCWD.Peek() == "/srv/app/sub"
	}) {
		t.Fatalf("expected OSC 7 CWD update to /srv/app/sub, got %q", sh.activeCWD.Peek())
	}
	if !hasSSHFile() {
		t.Fatalf("OSC 7 CWD wiped bound SSH filesModel: host=%+v root=%q rows=%+v",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), sh.wb.filesModel.VisibleRows())
	}
	revHost, _ := sh.activeReviewGitService()
	if revHost.Kind != wscontract.HostRemote || sh.wb.reviewState.RepoRoot() != "" {
		t.Fatalf("expected cleared remote review target after OSC 7, host=%+v root=%q",
			revHost, sh.wb.reviewState.RepoRoot())
	}

	if err := sh.SelectTab(localTabID); err != nil {
		t.Fatalf("SelectTab(local): %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sh.wb.filesModel.Host().Kind == wscontract.HostLocal &&
			sameFilesTarget(sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), sh.wb.host, localDir)
	}) {
		t.Fatalf("local filesModel not restored: host=%+v root=%q",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root())
	}

	if err := sh.SelectTab(sshTabID); err != nil {
		t.Fatalf("SelectTab(ssh): %v", err)
	}
	if !waitUntilFrame(tt, 2*time.Second, hasSSHFile) {
		t.Fatalf("SelectTab(ssh) wiped bound SSH filesModel: host=%+v root=%q rows=%+v",
			sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), sh.wb.filesModel.VisibleRows())
	}
	revHost, _ = sh.activeReviewGitService()
	if revHost.Kind != wscontract.HostRemote || sh.wb.reviewState.RepoRoot() != "" {
		t.Fatalf("expected cleared remote review target after SelectTab(ssh), host=%+v root=%q",
			revHost, sh.wb.reviewState.RepoRoot())
	}
}

func TestEdgeManagerLazyWiringFeedsMCPAndRemoteLSPLifecycle(t *testing.T) {
	loadGhosttyForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	edgeDataDir := t.TempDir()
	edgeEP, err := ipc.NamedEndpoint(edgeDataDir, "edge-wire-test")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(edgeEP)
	if err != nil {
		t.Fatalf("ipc.Listen edge: %v", err)
	}
	defer func() { _ = ln.Close() }()

	var (
		edgeFeedReads    atomic.Int32
		edgeFeedAcquires atomic.Int32
		edgeLSPAcquires  atomic.Int32
		edgeLSPShutdowns atomic.Int32
		daemonFeedReads  atomic.Int32
		gatewaySyncMu    sync.Mutex
		syncedGateways   []rpcv1.EdgeGatewayConfig
	)

	edgeSrv := ipc.NewServer(ipc.ServerConfig{
		ServerName: "neowarp-edge",
		Version:    "1.0.0-test",
		Features:   []string{"feeds.v1", "mcp.gateway.v1", "lsp.v1"},
	})
	edgeSrv.Register(rpcv1.MethodEventSubscribe, func(rctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"ok": true}, edgeSrv.SubscribeConn(rctx, p.Topic)
	})
	edgeSrv.Register(rpcv1.MethodEventUnsubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	edgeSrv.Register(rpcv1.MethodEdgeMCPInfo, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.EdgeMCPInfoResult{
			Enabled: true,
			URL:     "http://127.0.0.1:49321/ade/mcp",
			MCPURL:  "http://127.0.0.1:49321/ade/mcp",
			Port:    49321,
		}, nil
	})
	edgeSrv.Register(rpcv1.MethodFeedLeaseAcquire, func(_ context.Context, _ json.RawMessage) (any, error) {
		edgeFeedAcquires.Add(1)
		return map[string]any{"state": "running"}, nil
	})
	edgeSrv.Register(rpcv1.MethodFeedRead, func(_ context.Context, _ json.RawMessage) (any, error) {
		edgeFeedReads.Add(1)
		return map[string]any{"status": "running", "seq": 7, "source": "edge"}, nil
	})
	edgeSrv.Register(rpcv1.MethodLSPAcquire, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.LSPAcquireParams
		_ = json.Unmarshal(raw, &p)
		edgeLSPAcquires.Add(1)
		return rpcv1.LSPAcquireResult{
			LeaseID:     "lease-edge-1",
			Language:    p.Language,
			WorkspaceID: p.WorkspaceID,
			Active:      true,
		}, nil
	})
	edgeSrv.Register(rpcv1.MethodLSPRelease, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	edgeSrv.Register(rpcv1.MethodLSPStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.LSPStatusResult{ActiveCount: int(edgeLSPAcquires.Load())}, nil
	})
	edgeSrv.Register(rpcv1.MethodLSPShutdown, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.LSPShutdownParams
		_ = json.Unmarshal(raw, &p)
		if p.All {
			edgeLSPShutdowns.Add(1)
		}
		return rpcv1.LSPShutdownResult{OK: true, Stopped: 1}, nil
	})

	srvCtx, srvCancel := context.WithCancel(ctx)
	defer srvCancel()
	go func() { _ = edgeSrv.Serve(srvCtx, ln) }()

	daemonSrv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd", Version: "1.0.0-test"})
	daemonSrv.Register(rpcv1.MethodDaemonSetEdgeGateway, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.DaemonSetEdgeGatewayParams
		_ = json.Unmarshal(raw, &p)
		gatewaySyncMu.Lock()
		syncedGateways = append(syncedGateways, p.EdgeGatewayConfig)
		gatewaySyncMu.Unlock()
		return rpcv1.DaemonSetEdgeGatewayResult{OK: true, Enabled: p.Enabled, MCPURL: p.MCPURL}, nil
	})
	daemonSrv.Register(rpcv1.MethodFeedRead, func(_ context.Context, _ json.RawMessage) (any, error) {
		daemonFeedReads.Add(1)
		return map[string]any{"status": "running", "source": "daemon"}, nil
	})
	daemonDialer := func(dctx context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
		cSide, sSide := net.Pipe()
		go func() { _ = daemonSrv.ServeConn(dctx, sSide) }()
		return ipc.NewClient(cSide, cfg), nil
	}

	edgeMgr := edge.NewManager(edge.ManagerConfig{
		DataDir:         edgeDataDir,
		DefaultEndpoint: &edgeEP,
	})
	defer edgeMgr.Close()

	sh, err := NewShell(ShellConfig{
		DataDir:      t.TempDir(),
		ConnFactory:  pipeConnFactory,
		DaemonDialer: daemonDialer,
		EdgeManager:  edgeMgr,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}

	if d := sh.ADEDiagnostics(); !d.BasicModeClean || d.EdgeConnected {
		t.Fatalf("cold startup must keep BasicModeClean=true and EdgeConnected=false, got %+v", d)
	}
	if edgeMgr.Connected() || sh.LSPManager().ActiveCount() != 0 {
		t.Fatalf("expected zero cold-start edge connection or LSP servers")
	}

	daemonEP := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: "mock-daemon"}
	if _, err := sh.wb.ade.ConnectDaemon(ctx, &daemonEP); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	st, err := sh.wb.ade.FeedLeaseAcquire(ctx, "board-1", "feed-edge-1")
	if err != nil || st != "running" {
		t.Fatalf("FeedLeaseAcquire via edge = (%q, %v), want (running, nil)", st, err)
	}
	snap, err := sh.wb.ade.FeedReadWithOptions(ctx, "feed-edge-1", nil, false)
	if err != nil || snap["source"] != "edge" {
		t.Fatalf("FeedReadWithOptions via edge = (%+v, %v)", snap, err)
	}
	if edgeFeedAcquires.Load() != 1 || edgeFeedReads.Load() != 1 || daemonFeedReads.Load() != 0 {
		t.Fatalf("unexpected feed routing counts: edgeAcq=%d edgeRead=%d daemonRead=%d",
			edgeFeedAcquires.Load(), edgeFeedReads.Load(), daemonFeedReads.Load())
	}

	waitSynced := func(wantCount int) {
		t.Helper()
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			gatewaySyncMu.Lock()
			n := len(syncedGateways)
			gatewaySyncMu.Unlock()
			if n >= wantCount {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		gatewaySyncMu.Lock()
		defer gatewaySyncMu.Unlock()
		t.Fatalf("expected >= %d daemon.set_edge_gateway syncs, got %+v", wantCount, syncedGateways)
	}
	waitSynced(1)
	gatewaySyncMu.Lock()
	firstSync := syncedGateways[0]
	gatewaySyncMu.Unlock()
	if !firstSync.Enabled || firstSync.MCPURL != "http://127.0.0.1:49321/ade/mcp" || firstSync.EndpointAddress != edgeEP.Address {
		t.Fatalf("unexpected synced EdgeGatewayConfig: %+v", firstSync)
	}

	if _, err := edgeSrv.PublishEvent("feed", rpcv1.MethodFeedEvent, map[string]any{
		"feed_id": "feed-edge-1",
		"state":   "idle_grace",
	}); err != nil {
		t.Fatalf("PublishEvent feed: %v", err)
	}
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		sh.feedStatesMu.Lock()
		got := sh.feedStatesCache["feed-edge-1"]
		sh.feedStatesMu.Unlock()
		if got == "idle_grace" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	sh.feedStatesMu.Lock()
	gotFeedState := sh.feedStatesCache["feed-edge-1"]
	sh.feedStatesMu.Unlock()
	if gotFeedState != "idle_grace" {
		t.Fatalf("edge feed.event subscription did not update shell feed state: got %q", gotFeedState)
	}

	if oldCli := sh.wb.ade.DaemonClient(); oldCli != nil {
		_ = oldCli.Close()
	}
	snapAfterDrop, err := sh.wb.ade.FeedReadWithOptions(ctx, "feed-edge-1", nil, false)
	if err != nil || snapAfterDrop["source"] != "edge" {
		t.Fatalf("edge feed read must survive neowarpd drop: snap=%+v err=%v", snapAfterDrop, err)
	}

	if _, err := sh.wb.ade.ConnectDaemon(ctx, &daemonEP); err != nil {
		t.Fatalf("reconnect daemon: %v", err)
	}
	waitSynced(2)

	wsMeta := wscontract.Workspace{ID: "ws-edge", Host: wscontract.Host{Kind: wscontract.HostLocal, ID: "local"}}
	conn, rel, err := sh.LSPManager().Acquire(ctx, "go", wsMeta)
	if err != nil || conn == nil || rel == nil {
		t.Fatalf("RemoteLSP.Acquire via edge failed: %v", err)
	}
	if edgeLSPAcquires.Load() != 1 {
		t.Fatalf("expected 1 lsp.acquire on edge, got %d", edgeLSPAcquires.Load())
	}

	if err := sh.CloseForHotSwap(); err != nil {
		t.Fatalf("CloseForHotSwap: %v", err)
	}
	if edgeLSPShutdowns.Load() != 0 {
		t.Fatalf("CloseForHotSwap must NOT shut down remote edge LSP servers, got %d shutdowns", edgeLSPShutdowns.Load())
	}

	sh2, err := NewShell(ShellConfig{
		DataDir:      t.TempDir(),
		ConnFactory:  pipeConnFactory,
		DaemonDialer: daemonDialer,
		EdgeManager:  edgeMgr,
	})
	if err != nil {
		t.Fatalf("NewShell sh2: %v", err)
	}
	conn2, rel2, err := sh2.LSPManager().Acquire(ctx, "go", wsMeta)
	if err != nil || conn2 == nil || rel2 == nil {
		t.Fatalf("sh2 RemoteLSP.Acquire failed: %v", err)
	}
	if err := sh2.Close(); err != nil {
		t.Fatalf("sh2.Close: %v", err)
	}
	if edgeLSPShutdowns.Load() != 1 {
		t.Fatalf("normal Close() must shut down remote edge LSP servers cleanly, got %d", edgeLSPShutdowns.Load())
	}

	fallbackHost, err := NewADEHost(ADEHostConfig{
		DataDir:        t.TempDir(),
		DaemonDialer:   daemonDialer,
		EdgeBinaryPath: filepath.Join(t.TempDir(), "missing-neowarp-edge"),
	})
	if err != nil {
		t.Fatalf("NewADEHost fallback: %v", err)
	}
	defer func() { _ = fallbackHost.Close(ctx) }()
	if fallbackHost.EdgeManager().Available() {
		t.Fatal("missing edge binary must report Available() == false")
	}
	if _, err := fallbackHost.ConnectDaemon(ctx, &daemonEP); err != nil {
		t.Fatalf("fallback ConnectDaemon: %v", err)
	}
	fbSnap, err := fallbackHost.FeedReadWithOptions(ctx, "feed-fallback", nil, false)
	if err != nil || fbSnap["source"] != "daemon" || daemonFeedReads.Load() != 1 {
		t.Fatalf("missing edge binary must fall back to primary neowarpd: snap=%+v err=%v count=%d",
			fbSnap, err, daemonFeedReads.Load())
	}
}

type statsScriptedGitService struct {
	mu            sync.Mutex
	status        wscontract.RepoStatus
	stats         wsgit.WorktreeDiffStats
	diffs         []wscontract.FileDiff
	statsCalls    int
	fullDiffCalls int
}

func (g *statsScriptedGitService) setState(
	st wscontract.RepoStatus,
	stats wsgit.WorktreeDiffStats,
	diffs []wscontract.FileDiff,
) {
	g.mu.Lock()
	g.status = st
	g.stats = stats
	g.diffs = diffs
	g.mu.Unlock()
}

func (g *statsScriptedGitService) counts() (statsCalls, fullDiffCalls int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.statsCalls, g.fullDiffCalls
}

func (g *statsScriptedGitService) Status(_ context.Context, _ string) (wscontract.RepoStatus, error) {
	g.mu.Lock()
	st := g.status
	g.mu.Unlock()
	return st, nil
}

func (g *statsScriptedGitService) DiffWorktree(_ context.Context, _ string) ([]wscontract.FileDiff, error) {
	g.mu.Lock()
	g.fullDiffCalls++
	out := append([]wscontract.FileDiff(nil), g.diffs...)
	g.mu.Unlock()
	return out, nil
}

func (g *statsScriptedGitService) DiffMergeBase(ctx context.Context, root, _ string) ([]wscontract.FileDiff, error) {
	return g.DiffWorktree(ctx, root)
}

func (g *statsScriptedGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func (g *statsScriptedGitService) DiffWorktreeStats(
	_ context.Context,
	_ string,
	_ wscontract.RepoStatus,
) (wsgit.WorktreeDiffStats, error) {
	g.mu.Lock()
	g.statsCalls++
	out := g.stats
	g.mu.Unlock()
	return out, nil
}

func (g *statsScriptedGitService) DiffMergeBaseStats(
	ctx context.Context,
	root, _ string,
	status wscontract.RepoStatus,
) (wsgit.WorktreeDiffStats, error) {
	return g.DiffWorktreeStats(ctx, root, status)
}

func TestTitlebarGitDiffBadgeUpdatesWithoutOpeningDiffSidebar(t *testing.T) {
	loadGhosttyForTest(t)

	gitSvc := &statsScriptedGitService{
		status: wscontract.RepoStatus{
			Branch:  "main",
			Entries: []wscontract.StatusEntry{{Path: "a.go", Worktree: 'M'}},
		},
		stats: wsgit.WorktreeDiffStats{Files: 1, Additions: 7, Deletions: 2},
		diffs: []wscontract.FileDiff{{
			Path:      "a.go",
			Additions: 7,
			Deletions: 2,
			Patch:     "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n",
		}},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.gitBgPollInterval = 35 * time.Millisecond
	sh.syncGitReviewAutoRefresh()
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	if sh.isGitReviewVisible() {
		t.Fatal("expected Diff sidebar closed at start")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("+7") && tt.HasText("−2")
	}) {
		t.Fatalf("titlebar diff badge did not update via background summary poll: texts=%v", tt.Texts())
	}
	if _, fullCalls := gitSvc.counts(); fullCalls != 0 {
		t.Fatalf("background summary poll invoked full DiffWorktree %d times, want 0", fullCalls)
	}
	if len(sh.ReviewState().WorktreeCards()) != 0 {
		t.Fatalf("background summary poll built %d cards while Diff sidebar closed, want 0", len(sh.ReviewState().WorktreeCards()))
	}

	sh.postWindowPausedUI(true)
	tt.Frame()
	waitUntilFrame(tt, 2*time.Second, func() bool {
		sh.wb.gitRefreshMu.Lock()
		inFlight := sh.wb.gitRefreshInFlight
		sh.wb.gitRefreshMu.Unlock()
		return !inFlight
	})
	pausedStats, _ := gitSvc.counts()
	time.Sleep(90 * time.Millisecond)
	tt.Frame()
	if gotStats, _ := gitSvc.counts(); gotStats != pausedStats {
		t.Fatalf("background summary poller ran while window paused: before=%d after=%d", pausedStats, gotStats)
	}

	sh.stopGitReviewAutoRefresh()
	sh.wb.gitBgPollInterval = 10 * time.Second
	sh.postWindowPausedUI(false)
	sh.syncGitReviewAutoRefresh()
	tt.Frame()

	gitSvc.setState(
		wscontract.RepoStatus{
			Branch:  "main",
			Entries: []wscontract.StatusEntry{{Path: "a.go", Worktree: 'M'}},
		},
		wsgit.WorktreeDiffStats{Files: 1, Additions: 19, Deletions: 4},
		[]wscontract.FileDiff{{
			Path:      "a.go",
			Additions: 19,
			Deletions: 4,
			Patch:     "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+newer\n",
		}},
	)
	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)
	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		TurnRunning: true,
		Items: []journal.WireItem{{
			ItemID:         "tc-same-file-edit",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			ToolName:       "edit",
			LifecycleState: "completed",
			Added:          12,
		}},
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return tt.HasText("+19") && tt.HasText("−4")
	}) {
		t.Fatalf("titlebar diff badge did not update on same-file chat edit: texts=%v", tt.Texts())
	}
	if _, fullCalls := gitSvc.counts(); fullCalls != 0 {
		t.Fatalf("chat edit while Diff closed invoked full DiffWorktree %d times, want 0", fullCalls)
	}

	gitSvc.setState(wscontract.RepoStatus{Branch: "main"}, wsgit.WorktreeDiffStats{}, nil)
	sh.scheduleGitReviewRefresh(10 * time.Millisecond)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return !tt.HasText("+19") && !tt.HasText("−4")
	}) {
		t.Fatalf("titlebar diff badge did not clear after worktree became clean: texts=%v", tt.Texts())
	}

	gitSvc.setState(
		wscontract.RepoStatus{
			Branch:  "main",
			Entries: []wscontract.StatusEntry{{Path: "a.go", Worktree: 'M'}},
		},
		wsgit.WorktreeDiffStats{Files: 1, Additions: 5, Deletions: 1},
		[]wscontract.FileDiff{{
			Path:      "a.go",
			Additions: 5,
			Deletions: 1,
			Patch:     "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n",
		}},
	)
	sh.ToggleGitReview()
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		_, fullCalls := gitSvc.counts()
		return fullCalls >= 1 && len(sh.ReviewState().WorktreeCards()) == 1 && tt.HasText("+5") && tt.HasText("−1")
	}) {
		t.Fatalf("opening Diff sidebar did not load full cards: cards=%d texts=%v",
			len(sh.ReviewState().WorktreeCards()), tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestBuildWireToolBlockExtractsLineRangeAcrossHarnesses(t *testing.T) {
	cases := []struct {
		name      string
		item      journal.WireItem
		wantStart int
		wantEnd   int
	}{
		{
			name: "agy_start_end_numeric",
			item: journal.WireItem{
				ItemID: "t1", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "read_file",
				RawInput: []byte(`{"file_path":"engine.go","start_line":100,"end_line":115}`),
			},
			wantStart: 100, wantEnd: 115,
		},
		{
			name: "agy_start_end_string",
			item: journal.WireItem{
				ItemID: "t2", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "read_file",
				RawInput: []byte(`{"Path":"engine.go","StartLine":"100","EndLine":"115"}`),
			},
			wantStart: 100, wantEnd: 115,
		},
		{
			name: "claude_pi_offset_limit",
			item: journal.WireItem{
				ItemID: "t3", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "Read",
				RawInput: []byte(`{"file_path":"layout.go","offset":100,"limit":16}`),
			},
			wantStart: 100, wantEnd: 115,
		},
		{
			name: "read_limit_without_offset",
			item: journal.WireItem{
				ItemID: "t4", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "read",
				RawInput: []byte(`{"path":"go.mod","limit":50}`),
			},
			wantStart: 1, wantEnd: 50,
		},
		{
			name: "view_range_array",
			item: journal.WireItem{
				ItemID: "t5", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "view_file",
				RawInput: []byte(`{"path":"rows.go","view_range":[100,115]}`),
			},
			wantStart: 100, wantEnd: 115,
		},
		{
			name: "agy_omitted_end_with_showing_header",
			item: journal.WireItem{
				ItemID: "t6", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "read_file",
				RawInput:   []byte(`{"file_path":"go.mod","start_line":1}`),
				OutputHead: "Created At: 2026-12-27T21:15:46+08:00\nCompleted At: 2026-12-27T21:15:47+08:00\nShowing lines 1-80 of 80\nmodule x\n",
			},
			wantStart: 1, wantEnd: 80,
		},
		{
			name: "agy_overrequested_end_tightened_by_showing_header",
			item: journal.WireItem{
				ItemID: "t7", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "read_file",
				RawInput:   []byte(`{"file_path":"short.go","start_line":100,"end_line":200}`),
				OutputHead: "Showing lines 100-110 of 110\nfunc end() {}\n",
			},
			wantStart: 100, wantEnd: 110,
		},
		{
			name: "pi_showing_footer",
			item: journal.WireItem{
				ItemID: "t8", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "read",
				RawInput:   []byte(`{"path":"big.go"}`),
				OutputHead: "package big\n...\n[Showing lines 1-2000 of 3500. Use offset=2001 to continue.]\n",
			},
			wantStart: 1, wantEnd: 2000,
		},
		{
			name: "claude_numbered_output_without_limit",
			item: journal.WireItem{
				ItemID: "t9", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "Read",
				RawInput:   []byte(`{"file_path":"state.go","offset":100}`),
				OutputHead: "   100\u2192func a() {\n   101\u2192\n   102\u2192\treturn\n   103\u2192}\n",
			},
			wantStart: 100, wantEnd: 103,
		},
		{
			name: "body_text_showing_lines_must_not_override_explicit_range",
			item: journal.WireItem{
				ItemID: "t10", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "read_file",
				RawInput:   []byte(`{"file_path":"wire.go","start_line":100,"end_line":115}`),
				OutputHead: "a\nb\nc\nd\ne\nf\nShowing lines 1-2 of 9\ng\nh\ni\n",
			},
			wantStart: 100, wantEnd: 115,
		},
		{
			name: "non_read_tool_limit_must_not_set_line_range",
			item: journal.WireItem{
				ItemID: "t11", Kind: journal.ItemKindToolCall, Role: "tool", ToolName: "run_command",
				RawInput: []byte(`{"command":"git log","limit":10}`),
			},
			wantStart: 0, wantEnd: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blk, ok := buildWireToolBlock(tc.item)
			if !ok {
				t.Fatalf("buildWireToolBlock returned false")
			}
			if blk.Line != tc.wantStart || blk.EndLine != tc.wantEnd {
				t.Fatalf("line range = (%d, %d), want (%d, %d)", blk.Line, blk.EndLine, tc.wantStart, tc.wantEnd)
			}
		})
	}

	preserved := mergeExistingToolBlocks(
		[]chatui.ToolBlock{{ID: "m1", Name: "read_file", Path: "engine.go", Line: 100, EndLine: 115}},
		[]chatui.ToolBlock{{ID: "m1", Name: "read_file", Path: "engine.go", Output: "ok"}},
	)
	if len(preserved) != 1 || preserved[0].Line != 100 || preserved[0].EndLine != 115 {
		t.Fatalf("mergeExistingToolBlocks lost range: %+v", preserved)
	}
	updated := mergeExistingToolBlocks(
		[]chatui.ToolBlock{{ID: "m2", Name: "read_file", Path: "go.mod", Line: 1}},
		[]chatui.ToolBlock{{ID: "m2", Name: "read_file", Path: "go.mod", Line: 1, EndLine: 80}},
	)
	if len(updated) != 1 || updated[0].Line != 1 || updated[0].EndLine != 80 {
		t.Fatalf("mergeExistingToolBlocks did not adopt incoming EndLine: %+v", updated)
	}
}

func TestColdStartModelLabelHydrationAndContextWindowPercentage(t *testing.T) {
	u := parseWireContextUsage(`{"total_tokens":450000,"context_window":512000,"percentage":43,"instructions_tokens":20245}`)
	if u == nil || u.WindowTokens != 512000 || u.Percentage < 87.8 || u.Percentage > 88.0 || !u.Critical {
		t.Fatalf("parseWireContextUsage must recompute pct/critical from used/window: %+v", u)
	}
	uHealed := parseWireContextUsage(`{"total_tokens":0,"context_window":512000,"instructions_tokens":20245,"context_reset":true}`)
	if uHealed == nil || uHealed.UsedTokens != 20245 || uHealed.InstructionsTokens != 20245 ||
		uHealed.ConversationTokens != 0 || !uHealed.ContextReset || uHealed.Percentage < 3.9 || uHealed.Percentage > 4.0 {
		t.Fatalf("parseWireContextUsage must heal reset snapshot using instructions baseline: %+v", uHealed)
	}
	uUnknownReset := parseWireContextUsage(`{"total_tokens":0,"context_window":512000,"context_reset":true}`)
	if uUnknownReset == nil || uUnknownReset.UsedTokens != 0 || !uUnknownReset.ContextReset {
		t.Fatalf("parseWireContextUsage must preserve ContextReset on unknown post-compact total: %+v", uUnknownReset)
	}

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "cold-model-label"})
	defer srv.CloseConnections()

	var modelsReqCount atomic.Int32
	var failModels atomic.Bool
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"prompts": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"cards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"session":     map[string]any{"id": "s-agy-cold", "provider_kind": "agy"},
			"model":       "gemini-4-neon",
			"model_label": "Gemini Neon",
			"effort":      "xhigh",
			"context_usage": map[string]any{
				"total_tokens":        450000,
				"context_window":      512000,
				"instructions_tokens": 20245,
			},
		}, nil
	})
	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, _ json.RawMessage) (any, error) {
		modelsReqCount.Add(1)
		if failModels.Load() {
			return nil, errors.New("offline")
		}
		return catalog.Entry{
			ScopeKey:  "agy",
			AgentKind: "agy",
			Status:    catalog.StatusReady,
			Models: []catalog.ModelInfo{{
				ID:            "gemini-4-neon",
				DisplayName:   "Gemini Neon",
				Efforts:       []string{"low", "medium", "high", "xhigh"},
				ContextWindow: 512000,
			}},
		}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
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

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	failModels.Store(true)
	sess := sh.openConfiguredChatSessionWithOptions("s-agy-cold", "AGY", chatOpenOptions{
		AgentID:    "agy",
		ModelID:    "gemini-4-neon",
		ModelLabel: "Gemini 4 Neon",
		SkipProbe:  true,
	})
	sh.hydrateChatHistoryAsync(sess)
	waitUntil(t, func() bool {
		sh.flushPendingChatUI(sess)
		return sess.ModelLabel.Peek() == "Gemini Neon" &&
			sess.ContextUsage.Peek() != nil &&
			modelsReqCount.Load() >= 1 &&
			!sess.ModelsLoading.Peek()
	})
	if sess.ModelsError.Peek() != "" {
		t.Fatalf("silent background catalog fetch must not surface ModelsError: %q", sess.ModelsError.Peek())
	}
	if cu := sess.ContextUsage.Peek(); cu == nil || cu.WindowTokens != 512000 || cu.Percentage < 87.8 || !cu.Critical {
		t.Fatalf("hydrated ContextUsage mismatch: %+v", cu)
	}

	failModels.Store(false)
	sess.ModelID.Set("gemini-4-neon-xhigh")
	sess.ModelLabel.Set("Gemini 4 Neon")
	sh.fetchChatModelsAsyncWithOptions(sess, "agy", false, false, true)
	waitUntil(t, func() bool {
		sh.flushPendingChatUI(sess)
		return len(sess.Models.Peek()) == 1 && sess.ModelLabel.Peek() == "Gemini Neon"
	})
	if sess.ModelID.Peek() != "gemini-4-neon" {
		t.Fatalf("unfolded agy model ID must normalize to folded family ID, got %q", sess.ModelID.Peek())
	}
}

func TestFailedTurnPreservesAssistantAndReasoningRowsWhileRenderingStatusError(t *testing.T) {
	asstRow, ok := mapWireItemToChatRow(journal.WireItem{
		ItemID:         "asst-1",
		TurnItemID:     "turn-1",
		Kind:           journal.ItemKindMessage,
		Role:           "assistant",
		LifecycleState: "failed",
		Text:           "CI is green (4/4).",
	}, false)
	if !ok || asstRow == nil {
		t.Fatal("expected assistant row mapped")
	}
	if asstRow.ReportsFailure {
		t.Fatal("assistant message on a failed turn must not set ReportsFailure (renders as red error card)")
	}
	if asstRow.Streaming.Peek() || !asstRow.Done.Peek() {
		t.Fatalf("settled failed-turn assistant row must be done and non-streaming: streaming=%v done=%v",
			asstRow.Streaming.Peek(), asstRow.Done.Peek())
	}

	reasonRow, ok := mapWireItemToChatRow(journal.WireItem{
		ItemID:         "reason-1",
		TurnItemID:     "turn-1",
		Kind:           journal.ItemKindMessage,
		Role:           "reasoning",
		LifecycleState: "failed",
		Text:           "Checking CI jobs...",
	}, false)
	if !ok || reasonRow == nil {
		t.Fatal("expected reasoning row mapped")
	}
	if reasonRow.ReportsFailure {
		t.Fatal("reasoning row on a failed turn must not set ReportsFailure")
	}

	statusRow, ok := mapWireItemToChatRow(journal.WireItem{
		ItemID:         "err-1",
		TurnItemID:     "turn-1",
		Kind:           journal.ItemKindStatus,
		Role:           "system",
		LifecycleState: "failed",
		Text:           "send to antigravity failed: rpc error -32011: context deadline exceeded",
	}, false)
	if !ok || statusRow == nil {
		t.Fatal("expected status error row mapped")
	}
	if !statusRow.ReportsFailure {
		t.Fatal("failed status row must set ReportsFailure=true so error card renders")
	}
}

func TestChatHostPerfTempCleanupSlashPruneFileLRUAndPatchDedup(t *testing.T) {
	dataDir := t.TempDir()
	sh, err := NewShell(ShellConfig{DataDir: dataDir, TerminalDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tmpDir := sh.chatAttachmentsTempDir()
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("MkdirAll tmpDir: %v", err)
	}
	staleFile := filepath.Join(tmpDir, "stale.png")
	freshFile := filepath.Join(tmpDir, "fresh.png")
	if err := os.WriteFile(staleFile, []byte("old"), 0o600); err != nil {
		t.Fatalf("write stale: %v", err)
	}
	if err := os.WriteFile(freshFile, []byte("new"), 0o600); err != nil {
		t.Fatalf("write fresh: %v", err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(staleFile, oldTime, oldTime)
	sweepStaleAttachmentTempDir(tmpDir, time.Hour)
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale attachment tmp file removed, err=%v", err)
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatalf("expected fresh attachment tmp file preserved, err=%v", err)
	}
	sh.cleanupTempAttachmentPath(freshFile)
	if _, err := os.Stat(freshFile); !os.IsNotExist(err) {
		t.Fatalf("cleanupTempAttachmentPath did not remove temp file, err=%v", err)
	}

	outsideFile := filepath.Join(dataDir, "outside.png")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	sh.cleanupTempAttachmentPath(outsideFile)
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("cleanupTempAttachmentPath must never delete files outside attachments-tmp: %v", err)
	}

	sess := chatui.NewSessionState("s-slash-prune", "Prune")
	sh.applyLiveSlashCommands(sess, `[{"name":"goal","description":"Run goal"}]`)
	sh.deleteSlashIndexForSession(sess.SessionID)
	sh.slashIndex.mu.Lock()
	for k := range sh.slashIndex.entries {
		if strings.HasSuffix(k, "\x00"+sess.SessionID) {
			sh.slashIndex.mu.Unlock()
			t.Fatalf("session slashIndex entry was not deleted: %q", k)
		}
	}
	sh.slashIndex.mu.Unlock()

	r1 := chatui.NewMessageRow("t1-a", "turn-1", chatui.RoleTool, "", false)
	r1.SetTools([]chatui.ToolBlock{{ID: "b1", Path: "a.go", DiffPatch: "@@ -1 +1 @@\n-old\n+new", Additions: 1, Deletions: 1}})
	r2 := chatui.NewMessageRow("t1-b", "turn-1", chatui.RoleTool, "", false)
	r2.SetTools([]chatui.ToolBlock{{ID: "b2", Path: "a.go", DiffPatch: "@@ -1 +1 @@\n-old\n+new", Additions: 1, Deletions: 1}})
	sum := buildTurnSummaryFromRows([]*chatui.MessageRow{r1, r2}, "turn-1", 500, 0, 0, nil)
	if len(sum.Files) != 1 || sum.Files[0].Patch != "@@ -1 +1 @@\n-old\n+new" {
		t.Fatalf("duplicate diff patch was not deduplicated: %+v", sum.Files)
	}

	updateRow := chatui.NewMessageRow("m-inplace", "t1", chatui.RoleAssistant, "Hel", true)
	sess.AppendRow(updateRow)
	applyWireItemToChatSession(sess, journal.WireItem{
		ItemID: "m-inplace", TurnItemID: "t1", Kind: journal.ItemKindMessage,
		Role: "assistant", LifecycleState: "running", Text: "Hello world",
	})
	if sess.Row("m-inplace") != updateRow || updateRow.Text.Peek() != "Hello world" || !updateRow.Streaming.Peek() {
		t.Fatalf("in-place wire delta did not preserve MessageRow pointer/text: ptr=%p text=%q",
			sess.Row("m-inplace"), updateRow.Text.Peek())
	}
}

func TestWireTodoStepsAndManageTaskFormatting(t *testing.T) {
	blk, ok := buildWireToolBlock(journal.WireItem{
		ItemID: "tc-steps", Kind: journal.ItemKindToolCall, Role: "tool",
		ToolName:       "Run update_steps",
		LifecycleState: "completed",
		RawInput: json.RawMessage(`{"steps":[` +
			`{"title":"Inspect parser","status":"done"},` +
			`{"title":"Render checklist","status":"in_progress"},` +
			`{"title":"Run tests","status":"pending"}]}`),
	})
	if !ok {
		t.Fatal("buildWireToolBlock(update_steps) returned ok=false")
	}
	if blk.Name != "update_steps" {
		t.Fatalf("Name = %q, want update_steps", blk.Name)
	}
	if blk.Summary != "1/3 \u00b7 Render checklist" {
		t.Fatalf("Summary = %q, want %q", blk.Summary, "1/3 \u00b7 Render checklist")
	}
	parsed := chatui.ParsePlanStepsJSON(blk.TodoStepsJSON)
	if len(parsed) != 3 || parsed[0].Status != "completed" || parsed[1].Status != "in_progress" {
		t.Fatalf("TodoStepsJSON parsed = %+v", parsed)
	}

	strBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID: "tc-steps-str", Kind: journal.ItemKindToolCall, Role: "tool",
		ToolName:       "update_steps",
		LifecycleState: "completed",
		RawInput:       json.RawMessage(`{"steps":"[{\"title\":\"All done\",\"status\":\"done\"}]"}`),
	})
	if !ok || strBlk.Summary != "1/1" || len(chatui.ParsePlanStepsJSON(strBlk.TodoStepsJSON)) != 1 {
		t.Fatalf("stringified update_steps = %+v (ok=%v)", strBlk, ok)
	}

	mtBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID: "tc-mt", Kind: journal.ItemKindToolCall, Role: "tool",
		ToolName:       "manage_task",
		LifecycleState: "completed",
		RawInput:       json.RawMessage(`{"Action":"status","TaskId":"e814496e/task-4300"}`),
	})
	if !ok || mtBlk.Summary != "status \u00b7 task-4300" {
		t.Fatalf("manage_task summary = %q (ok=%v), want %q", mtBlk.Summary, ok, "status \u00b7 task-4300")
	}

	wfBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID: "tc-wf", Kind: journal.ItemKindToolCall, Role: "tool",
		ToolName:       "Run run_workflow",
		LifecycleState: "running",
		RawInput:       json.RawMessage(`{"Description":"Delphi Idea-Spark breadth","ScriptPath":"/repo/ideaspark_workflow.wf"}`),
	})
	if !ok || wfBlk.Name != "run_workflow" || wfBlk.Summary != "Delphi Idea-Spark breadth" {
		t.Fatalf("run_workflow wire block = %+v (ok=%v)", wfBlk, ok)
	}
	wfFallbackBlk, ok := buildWireToolBlock(journal.WireItem{
		ItemID: "tc-wf-script", Kind: journal.ItemKindToolCall, Role: "tool",
		ToolName:       "run_workflow",
		LifecycleState: "completed",
		RawInput:       json.RawMessage(`{"ScriptPath":"/repo/delphi/ideaspark_workflow.wf"}`),
	})
	if !ok || wfFallbackBlk.Summary != "ideaspark_workflow.wf" {
		t.Fatalf("run_workflow script fallback = %+v (ok=%v)", wfFallbackBlk, ok)
	}
	wfSess := chatui.NewSessionState("s-wf", "Workflow")
	applyWireItemToChatSession(wfSess, journal.WireItem{
		ItemID: "tc-wf", Kind: journal.ItemKindToolCall, Role: "tool",
		ToolName:       "run_workflow",
		LifecycleState: "running",
		RawInput:       json.RawMessage(`{"Description":"Delphi Idea-Spark"}`),
	})
	if got := len(wfSess.Workers.Peek()); got != 0 {
		t.Fatalf("run_workflow tool call must not create synthetic worker, got %d", got)
	}
	applyWireItemToChatSession(wfSess, journal.WireItem{
		ItemID:          "sub-status:de1af0ee-8fab-4eda-8a49-d04d95e7912d",
		Kind:            journal.ItemKindStatus,
		Role:            "system",
		ProducerAgentID: "de1af0ee-8fab-4eda-8a49-d04d95e7912d",
		LifecycleState:  "running",
		PayloadJSON:     `{"subagent_status":"running","name":"Ideator 1 (Track A)"}`,
	})
	if workers := wfSess.Workers.Peek(); len(workers) != 1 || workers[0].Name != "Ideator 1 (Track A)" || workers[0].Status != "running" {
		t.Fatalf("workflow subagent worker = %+v", workers)
	}

	plan, planOK := parseWirePlanSteps(`[{"content":"Step A","status":"done"},{"content":"Step B","status":"inProgress"}]`)
	if !planOK || len(plan) != 2 || plan[0].Status != "completed" || plan[1].Status != "in_progress" {
		t.Fatalf("parseWirePlanSteps normalization = %+v (ok=%v)", plan, planOK)
	}
}

func TestChatHydrateFullSessionOutlineAndJumpToUnloadedMessage(t *testing.T) {
	loadGhosttyForTest(t)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "hydrate-outline"})
	defer srv.CloseConnections()
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"session": map[string]any{"id": "s-out", "provider_kind": "acp"}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"prompts": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"cards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req struct {
			BeforeSequence int64 `json:"before_sequence"`
		}
		_ = json.Unmarshal(raw, &req)
		makePair := func(i int) []map[string]any {
			id := strconv.Itoa(i)
			return []map[string]any{
				{
					"item_id": "u-" + id, "turn_item_id": "t-" + id,
					"kind": string(journal.ItemKindMessage), "role": "user", "lifecycle_state": "completed",
					"payload_json": `{"text":"Prompt ` + id + `"}`,
				},
				{
					"item_id": "a-" + id, "turn_item_id": "t-" + id,
					"kind": string(journal.ItemKindMessage), "role": "assistant", "lifecycle_state": "completed",
					"payload_json": `{"text":"Reply ` + id + `"}`,
				},
			}
		}
		switch req.BeforeSequence {
		case 0:
			var outline []journal.OutlineItem
			for i := 1; i <= 6; i++ {
				id := strconv.Itoa(i)
				outline = append(outline, journal.OutlineItem{
					ItemID: "u-" + id, Sequence: int64(i * 10), Text: "Prompt " + id,
				})
			}
			items := append(makePair(5), makePair(6)...)
			return map[string]any{
				"has_more_before": true, "before_sequence": 50,
				"items": items, "outline": outline,
			}, nil
		case 50:
			items := append(makePair(3), makePair(4)...)
			return map[string]any{"has_more_before": true, "before_sequence": 30, "items": items}, nil
		case 30:
			items := append(makePair(1), makePair(2)...)
			return map[string]any{"has_more_before": false, "before_sequence": 10, "items": items}, nil
		default:
			return map[string]any{"has_more_before": false, "items": []any{}}, nil
		}
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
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

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-hydrate-outline"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 960, 640)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Outline Session")
	sess := sh.ChatSessionForTab(tabID)
	go sh.hydrateChatHistoryAsync(sess)
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return len(sess.Outline.Peek()) == 6 && len(sess.Rows.Peek()) == 4
	}) {
		t.Fatalf("hydrate outline/rows mismatch: outline=%d rows=%d", len(sess.Outline.Peek()), len(sess.Rows.Peek()))
	}
	if sess.Row("u-1") != nil {
		t.Fatal("expected u-1 not yet loaded in initial tail window")
	}

	sh.jumpToOutlineAsync(sess, sess.Outline.Peek()[0])
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return sess.Row("u-1") != nil && !sess.HasOlderHistory.Peek()
	}) {
		t.Fatalf("jumpToOutlineAsync did not backfill u-1: row=%v hasOlder=%v rows=%d",
			sess.Row("u-1") != nil, sess.HasOlderHistory.Peek(), len(sess.Rows.Peek()))
	}
}

func TestShellAltCommaPeriodStepsActiveChatEffortAndSupportsRebinding(t *testing.T) {
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1100, 700)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Effort Shortcut Tab")
	sess := sh.ChatSessionForTab(tabID)
	sess.AgentID.Set("codex")
	sess.ModelID.Set("gpt-5.4")
	sess.ModelLabel.Set("GPT-5.4")
	sess.Effort.Set("medium")
	sess.Models.Set([]chatui.ModelChoice{{
		AgentID:       "codex",
		ModelID:       "gpt-5.4",
		ModelLabel:    "GPT-5.4",
		Efforts:       []string{"low", "medium", "high"},
		DefaultEffort: "medium",
	}})
	tt.Frame()

	tt.Key(ui.Alt, ui.KeyPeriod)
	tt.Frame()
	if got := sess.Effort.Peek(); got != "high" {
		t.Fatalf("shell Alt+. on active chat tab = %q, want high", got)
	}
	if sh.SettingsActive() {
		t.Fatal("shell Alt+. must not open settings")
	}

	tt.Key(ui.Alt, ui.KeyComma)
	tt.Frame()
	if got := sess.Effort.Peek(); got != "medium" {
		t.Fatalf("shell Alt+, on active chat tab = %q, want medium", got)
	}
	if sh.SettingsActive() {
		t.Fatal("shell Alt+, on active chat tab must not open settings")
	}

	tt.Key(ui.Cmd, ui.KeyComma)
	tt.Frame()
	if !sh.SettingsActive() {
		t.Fatal("primary settings shortcut must still open settings on active chat tab")
	}
	sh.CloseSettings()
	tt.Frame()

	if err := sh.UpdateKeybinding(config.ActionReasoningEffortUp, "Alt+]"); err != nil {
		t.Fatalf("UpdateKeybinding up: %v", err)
	}
	if err := sh.UpdateKeybinding(config.ActionReasoningEffortDown, "unbound"); err != nil {
		t.Fatalf("UpdateKeybinding down unbound: %v", err)
	}
	tt.Frame()

	tt.Key(ui.Alt, ui.KeyPeriod)
	tt.Frame()
	if got := sess.Effort.Peek(); got != "medium" {
		t.Fatalf("old Alt+. fired after rebinding to Alt+]: got %q", got)
	}
	tt.Key(ui.Alt, ui.KeyBracketRight)
	tt.Frame()
	if got := sess.Effort.Peek(); got != "high" {
		t.Fatalf("rebound Alt+] did not increase effort: got %q, want high", got)
	}
	tt.Key(ui.Alt, ui.KeyComma)
	tt.Frame()
	if got := sess.Effort.Peek(); got != "high" {
		t.Fatalf("unbound Alt+, must not decrease effort: got %q", got)
	}
}

func TestShellAltPeriodAppliesQueuedEffortStepAfterColdModelCatalogFetch(t *testing.T) {
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "cold-effort-shortcut"})
	defer srv.CloseConnections()

	srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return catalog.Entry{
			ScopeKey:     "agy",
			AgentKind:    "agy",
			Status:       catalog.StatusReady,
			DefaultModel: "gemini-neon",
			Models: []catalog.ModelInfo{{
				ID:            "gemini-neon",
				DisplayName:   "Gemini Neon",
				Efforts:       []string{"low", "medium", "high", "xhigh"},
				DefaultEffort: "medium",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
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

	if _, err := sh.ADE().ConnectDaemon(context.Background(), nil); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	tt := ui.NewTester(sh.View, 1100, 700)
	defer tt.Close()
	tt.Frame()

	tabID := sh.OpenChatTab("Cold AGY Effort")
	sess := sh.ChatSessionForTab(tabID)
	sess.AgentID.Set("agy")
	sess.ModelID.Set("")
	sess.Effort.Set("")
	sess.Models.Set(nil)
	sess.ModelsLoading.Set(false)
	tt.Frame()

	tt.Key(ui.Alt, ui.KeyPeriod)
	tt.Frame()

	waitUntil(t, func() bool {
		sh.flushPendingChatUI(sess)
		tt.Frame()
		return sess.ModelID.Peek() == "gemini-neon" && sess.Effort.Peek() == "high"
	})
}

func TestReviewToolChangesTrackCurrentTurnOnlyAndResetOnNewPrompt(t *testing.T) {
	wsDir := filepath.ToSlash(t.TempDir())
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.ReviewState().SetRepoRoot(wsDir)
	tabID := sh.OpenChatTab("Tool Diff Session")
	sess := sh.ChatSessionForTab(tabID)
	if tabID == "" || sess == nil {
		t.Fatal("OpenChatTab returned empty tab/session")
	}

	user1 := chatui.NewMessageRow("u1", "t1", chatui.RoleUser, "edit untracked notes", false)
	asst1 := chatui.NewMessageRow("a1", "t1", chatui.RoleAssistant, "updated files", false)
	asst1.SetTools([]chatui.ToolBlock{
		{
			ID:        "tc-1",
			Name:      "edit_file",
			Path:      wsDir + "/.work/note.md",
			Status:    chatui.ToolStatusDone,
			DiffPatch: "@@ -1 +1 @@\n-old1\n+new1\n",
			Additions: 1,
			Deletions: 1,
		},
		{
			ID:        "tc-2",
			Name:      "edit_file",
			Path:      wsDir + "/.work/note.md",
			Status:    chatui.ToolStatusDone,
			DiffPatch: "@@ -1 +1 @@\n-new1\n+new2\n",
			Additions: 1,
			Deletions: 1,
		},
		{
			ID:        "tc-3",
			Name:      "apply_patch",
			Status:    chatui.ToolStatusDone,
			DiffPatch: "*** Begin Patch\n*** Update File: AGENTS.md\n@@\n-a\n+b\n*** Add File: scratch/extra.txt\n+hi\n*** End Patch",
		},
		{
			ID:        "tc-err",
			Name:      "write_file",
			Path:      wsDir + "/failed.txt",
			Status:    chatui.ToolStatusFailed,
			DiffPatch: "+should not appear\n",
			Additions: 1,
		},
	})
	sess.AppendRow(user1)
	sess.AppendRow(asst1)

	sh.syncReviewToolChanges(false)
	if len(sh.ReviewState().ToolCards()) != 0 {
		t.Fatalf("lazy sync while review hidden must not build DiffState cards, got %d", len(sh.ReviewState().ToolCards()))
	}
	if got := sh.ReviewState().ToolSummaryCount(); got != 3 {
		t.Fatalf("lazy ToolSummaryCount = %d, want 3 (.work/note.md, AGENTS.md, scratch/extra.txt)", got)
	}

	sh.OpenRightSidebar(RightDiff)
	sh.ReviewState().SetViewMode(review.ViewToolClaimedEdits)
	sh.syncReviewToolChanges(true)

	cards := sh.ReviewState().ToolCards()
	if len(cards) != 3 {
		t.Fatalf("ToolCards len = %d, want 3: %+v", len(cards), cards)
	}
	if cards[0].Path != ".work/note.md" || cards[0].Additions != 2 || cards[0].Deletions != 2 {
		t.Fatalf("cards[0] = %+v, want .work/note.md (+2/-2)", cards[0])
	}
	if cards[1].Path != "AGENTS.md" || cards[2].Path != "scratch/extra.txt" {
		t.Fatalf("multi-file apply_patch cards = %q, %q", cards[1].Path, cards[2].Path)
	}
	ds := sh.ReviewState().CardDiffState(review.ViewToolClaimedEdits, cards[0].ID)
	if ds == nil || len(ds.Hunks()) != 2 {
		t.Fatalf("sequential edits to .work/note.md should preserve 2 non-cancelling hunks, got %v", ds)
	}

	user2 := chatui.NewMessageRow("u2", "t2", chatui.RoleUser, "next prompt", false)
	sess.AppendRow(user2)
	sh.syncReviewToolChangesForSession(sess, false)
	if got := sh.ReviewState().ToolCards(); len(got) != 0 {
		t.Fatalf("new user prompt must immediately clear prior turn tool edits, got %+v", got)
	}

	asst2 := chatui.NewMessageRow("a2", "t2", chatui.RoleAssistant, "turn 2 edit", false)
	asst2.SetTools([]chatui.ToolBlock{{
		ID:        "tc-4",
		Name:      "Write",
		Path:      wsDir + "/.work/turn2.md",
		Status:    chatui.ToolStatusDone,
		DiffPatch: "--- /dev/null\n+++ b/.work/turn2.md\n@@ -0,0 +1,1 @@\n+turn2\n",
		Additions: 1,
	}})
	sess.AppendRow(asst2)
	sh.syncReviewToolChangesForSession(sess, false)
	cards2 := sh.ReviewState().ToolCards()
	if len(cards2) != 1 || cards2[0].Path != ".work/turn2.md" {
		t.Fatalf("turn 2 ToolCards = %+v, want only [.work/turn2.md]", cards2)
	}

	tab2ID := sh.OpenChatTab("Empty Session")
	sess2 := sh.ChatSessionForTab(tab2ID)
	if tab2ID == "" || sess2 == nil {
		t.Fatal("second OpenChatTab failed")
	}
	if got := sh.ReviewState().ToolCards(); len(got) != 0 {
		t.Fatalf("switching to clean chat tab must clear active ToolCards, got %+v", got)
	}
	sh.ActivateChatTab(tabID)
	cardsBack := sh.ReviewState().ToolCards()
	if len(cardsBack) != 1 || cardsBack[0].Path != ".work/turn2.md" {
		t.Fatalf("switching back to first chat tab must restore its current-turn ToolCards, got %+v", cardsBack)
	}
}

func TestChatSessionTitleWireRenameAndCreatePlaceholder(t *testing.T) {
	var (
		mu             sync.Mutex
		createdTitle   string
		createCalled   bool
		updatedTitle   string
		updatedSessID  string
		catalogTitle   = ""
		catalogCalls   atomic.Int32
		createDoneCh   = make(chan struct{}, 1)
		catalogReadyCh = make(chan struct{}, 4)
	)

	proj := rpcv1.Project{ID: "p-nw", DisplayName: "NeoWarp", Kind: coreprojects.ProjectKindGit}
	wsDir := t.TempDir()
	ws := rpcv1.Workspace{
		ID:          "ws-main",
		ProjectID:   proj.ID,
		EnvID:       coreprojects.EnvLocalID,
		Path:        wsDir,
		Branch:      "main",
		DisplayName: "main",
		IsMain:      true,
	}
	env := rpcv1.Environment{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local Windows"}

	srv := ipc.NewServer(ipc.ServerConfig{})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "not found"}
	})
	srv.Register(rpcv1.MethodChatSessionCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		createCalled = true
		createdTitle = p.Title
		mu.Unlock()
		select {
		case createDoneCh <- struct{}{}:
		default:
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionSend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSessionUpdate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
			Title     string `json:"title"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		updatedSessID = p.SessionID
		updatedTitle = p.Title
		catalogTitle = p.Title
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodProjectCatalog, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		curTitle := catalogTitle
		sid := updatedSessID
		mu.Unlock()
		wsCopy := ws
		if sid != "" {
			wsCopy.ChatSessions = []rpcv1.ChatSessionSummary{{
				SessionID:   sid,
				WorkspaceID: ws.ID,
				EnvID:       env.ID,
				Agent:       "codex",
				Title:       curTitle,
			}}
		}
		catalogCalls.Add(1)
		select {
		case catalogReadyCh <- struct{}{}:
		default:
		}
		return rpcv1.CatalogSnapshot{
			Environments: []rpcv1.Environment{env},
			Projects:     []rpcv1.Project{proj},
			Workspaces:   []rpcv1.Workspace{wsCopy},
		}, nil
	})
	defer srv.CloseConnections()

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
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

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-chat-title-test"}
	if _, err := sh.ADE().ConnectDaemon(context.Background(), &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{env},
		Projects:     []rpcv1.Project{proj},
		Workspaces:   []rpcv1.Workspace{ws},
	})

	tabID := sh.OpenChatTabForWorkspace(proj, ws, env, "codex", "", "", "")
	sessID := strings.TrimPrefix(tabID, chatTabPrefix)
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil {
		t.Fatal("expected ChatSessionForTab to return session")
	}

	if got := sh.persistedCreateChatTitle(sess, "codex"); got != "" {
		t.Fatalf("fresh project chat must pass empty title to chat.session.create, got %q", got)
	}
	sh.sendChatPayload(sess, chatui.SendPayload{Text: "hello harness"})
	select {
	case <-createDoneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for chat.session.create")
	}
	mu.Lock()
	gotCreateCalled, gotCreatedTitle := createCalled, createdTitle
	mu.Unlock()
	if !gotCreateCalled || gotCreatedTitle != "" {
		t.Fatalf("chat.session.create called=%v title=%q, want called=true title=\"\"", gotCreateCalled, gotCreatedTitle)
	}

	wsWithPersisted := ws
	wsWithPersisted.ChatSessions = []rpcv1.ChatSessionSummary{{
		SessionID:   sessID,
		WorkspaceID: ws.ID,
		EnvID:       env.ID,
		Agent:       "codex",
		Title:       "Persisted Harness Title",
	}}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{env},
		Projects:     []rpcv1.Project{proj},
		Workspaces:   []rpcv1.Workspace{wsWithPersisted},
	})
	sh.syncOpenChatsToSidebar()
	openChats := sh.ProjectsState().OpenChats.Peek()
	if len(openChats) != 1 || openChats[0].Title != "Persisted Harness Title" {
		t.Fatalf("syncOpenChatsToSidebar must preserve persisted real title over placeholder, got %+v", openChats)
	}

	sess.Busy.Set(true)
	rawEv, _ := json.Marshal(map[string]any{
		"session_id": sessID,
		"event": map[string]any{
			"type":   "session_title",
			"title":  "Fix Sidebar Live Title",
			"source": "harness",
		},
	})
	sh.ADE().handleChatEventNotification(rawEv)
	tt.Frame()
	if !sess.Busy.Peek() {
		t.Fatal("session_title wire event must not settle or clear Busy on an active turn")
	}
	if got := sess.Title.Peek(); got != "Fix Sidebar Live Title" {
		t.Fatalf("sess.Title = %q, want Fix Sidebar Live Title", got)
	}
	entry, _, ok := findChatTab(sh.chatTabs.Peek(), tabID)
	if !ok || entry.Title != "Fix Sidebar Live Title" {
		t.Fatalf("chatTab entry.Title = %q (ok=%v), want Fix Sidebar Live Title", entry.Title, ok)
	}
	if got := sh.ProjectsState().ActiveChatSessionID.Peek(); got != sessID {
		t.Fatalf("ActiveChatSessionID lost on live title update: got %q want %q", got, sessID)
	}
	foundLiveTitle := false
	for _, row := range sh.ProjectsState().VisibleRows() {
		if row.Kind == projects.RowAgent && row.SessionID == sessID && row.Title == "Fix Sidebar Live Title" {
			foundLiveTitle = true
			break
		}
	}
	if !foundLiveTitle {
		t.Fatalf("sidebar VisibleRows did not reflect live harness title: %+v", sh.ProjectsState().VisibleRows())
	}

	renameDone := make(chan error, 1)
	sh.projectsActions().RenameChatSession(proj.ID, ws.ID, sessID, "  Renamed By User  ", func(err error) {
		renameDone <- err
	})
	deadline := time.Now().Add(3 * time.Second)
	var renameErr error
	renamed := false
	for time.Now().Before(deadline) {
		tt.Frame()
		select {
		case renameErr = <-renameDone:
			renamed = true
		default:
		}
		if renamed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !renamed {
		t.Fatal("timed out waiting for RenameChatSession callback")
	}
	if renameErr != nil {
		t.Fatalf("RenameChatSession returned error: %v", renameErr)
	}
	tt.Frame()
	mu.Lock()
	gotUpdID, gotUpdTitle := updatedSessID, updatedTitle
	mu.Unlock()
	if gotUpdID != sessID || gotUpdTitle != "Renamed By User" {
		t.Fatalf("chat.session.update = (%q, %q), want (%q, %q)", gotUpdID, gotUpdTitle, sessID, "Renamed By User")
	}
	if got := sess.Title.Peek(); got != "Renamed By User" {
		t.Fatalf("after rename sess.Title = %q, want Renamed By User", got)
	}
	entry, _, ok = findChatTab(sh.chatTabs.Peek(), tabID)
	if !ok || entry.Title != "Renamed By User" {
		t.Fatalf("after rename chatTab entry.Title = %q (ok=%v), want Renamed By User", entry.Title, ok)
	}
	select {
	case <-catalogReadyCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected RenameChatSession to trigger projects catalog refresh")
	}
}

func TestFactoryShellHiddenBasicModeCleanAndConditionalVisibility(t *testing.T) {
	openTrue := true
	sh, err := NewShell(ShellConfig{
		DataDir:         t.TempDir(),
		TerminalDir:     t.TempDir(),
		LeftSidebarOpen: &openTrue,
		ConnFactory:     pipeConnFactory,
		InitialMode:     ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if sh.FactoryEnabled() || sh.FactoryVisible() || sh.FactoryState() != nil {
		t.Fatalf("default shell must hide Factory: enabled=%v visible=%v state=%v",
			sh.FactoryEnabled(), sh.FactoryVisible(), sh.FactoryState() != nil)
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 || d.DaemonConnected {
		t.Fatalf("cold startup with Factory disabled must keep BasicModeClean=true, got %+v", d)
	}

	sh.OpenLeftPane(LeftFactories)
	if sh.LeftPane() == LeftFactories {
		t.Fatal("OpenLeftPane(LeftFactories) must be ignored when Factory is disabled")
	}
	if got := sh.OpenFactoryPane("fac-1"); got != nil || sh.FactoryTabOpen() || sh.Inspector() == PaneFactory {
		t.Fatalf("OpenFactoryPane must be ignored when Factory is disabled: got=%v open=%v insp=%q",
			got != nil, sh.FactoryTabOpen(), sh.Inspector())
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	if _, ok := tt.Find("Sidebar Factories"); ok {
		t.Fatal("Sidebar Factories tab must not render when FactoryPlugin.Enabled is false")
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 {
		t.Fatalf("rendering sidebar with Factory disabled must keep BasicModeClean=true, got %+v", d)
	}

	sh.SetFactoryPluginEnabled(true)
	sh.botsEnabledSig.Set(true)
	tt.Frame()
	if !sh.FactoryEnabled() || !sh.FactoryVisible() {
		t.Fatal("expected FactoryEnabled and FactoryVisible true after SetFactoryPluginEnabled(true)")
	}
	if _, ok := tt.Find("Sidebar Factories"); ok {
		t.Fatal("Sidebar Factories must not render as a top sidebar tab")
	}
	botsBtn, okBots := tt.Find("Collapse Bots")
	facBtn, okFac := tt.Find(sh.T(i18n.KeyFactoryCollapseSidebar))
	projBtn, okProj := tt.Find("Toggle Projects")
	if !okBots || !okFac || !okProj {
		t.Fatalf("expected Bots/Factory/Projects collapsible headers: bots=%v fac=%v proj=%v", okBots, okFac, okProj)
	}
	if !(botsBtn.Y < facBtn.Y && facBtn.Y < projBtn.Y) {
		t.Fatalf("expected vertical order Bots < Factory < Projects, got Y=%.1f / %.1f / %.1f",
			botsBtn.Y, facBtn.Y, projBtn.Y)
	}
	if err := tt.Click(sh.T(i18n.KeyFactoryCollapseSidebar)); err != nil {
		t.Fatalf("click collapse Factory section: %v", err)
	}
	tt.Frame()
	if !sh.wb.factoriesCollapsed.Peek() {
		t.Fatal("expected Factory section collapsed after clicking collapse")
	}
	sh.OpenLeftPane(LeftFactories)
	tt.Frame()
	if sh.LeftPane() != LeftWorkspace || sh.wb.factoriesCollapsed.Peek() {
		t.Fatalf("OpenLeftPane(LeftFactories) must expand Factory inside Workspace: pane=%q collapsed=%v",
			sh.LeftPane(), sh.wb.factoriesCollapsed.Peek())
	}

	sh.SetFactoryPluginEnabled(false)
	tt.Frame()
	if sh.FactoryVisible() || sh.FactoryTabOpen() || sh.FactoryTabActive() ||
		sh.LeftPane() == LeftFactories || sh.Inspector() == PaneFactory {
		t.Fatalf("disabling Factory must dismiss Factory section/tab: vis=%v open=%v active=%v left=%q insp=%q",
			sh.FactoryVisible(), sh.FactoryTabOpen(), sh.FactoryTabActive(), sh.LeftPane(), sh.Inspector())
	}
	if _, ok := tt.Find(sh.T(i18n.KeyFactoryCollapseSidebar)); ok {
		t.Fatal("Factory section must disappear after disabling Factory")
	}
}

func TestFactoryShellSidebarEmptyCTARegisterModalOpens(t *testing.T) {
	for _, tc := range []struct {
		name            string
		leftSidebarOpen bool
	}{
		{name: "sidebar_closed_on_start", leftSidebarOpen: false},
		{name: "sidebar_open_on_start", leftSidebarOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			cfgStore, err := config.NewFileStore(dataDir)
			if err != nil {
				t.Fatalf("NewFileStore: %v", err)
			}
			cfg := config.DefaultSettings()
			cfg.Locale = "zh-CN"
			cfg.FactoryPlugin.Enabled = true
			if err := cfgStore.Save(context.Background(), cfg); err != nil {
				t.Fatalf("save settings: %v", err)
			}

			leftOpen := tc.leftSidebarOpen
			sh, err := NewShell(ShellConfig{
				DataDir:         dataDir,
				ConfigStore:     cfgStore,
				TerminalDir:     t.TempDir(),
				LeftSidebarOpen: &leftOpen,
				ConnFactory:     pipeConnFactory,
				InitialMode:     ModeTerminal,
			})
			if err != nil {
				t.Fatalf("NewShell: %v", err)
			}
			defer func() { _ = sh.Close() }()

			tt := ui.NewTester(sh.View, 1280, 760)
			defer tt.Close()
			tt.Frame()

			if !tc.leftSidebarOpen {
				sh.wb.leftSidebar.SetOpen(true)
				tt.Frame()
			}

			ctaLabel := sh.T(i18n.KeyFactorySidebarEmptyAction)
			if err := tt.Click(ctaLabel); err != nil {
				t.Fatalf("click %q: %v (texts=%v)", ctaLabel, err, tt.Texts())
			}
			tt.Frame()

			st := sh.existingFactoryState()
			if st == nil || st.RegisterModal.Peek() == nil {
				t.Fatalf("expected RegisterModal state non-nil after clicking %q", ctaLabel)
			}
			dialogField := sh.T(i18n.KeyFactoryFieldRootDir)
			if !tt.HasText(dialogField) {
				t.Fatalf("expected setup dialog field %q visible after clicking %q, texts=%v", dialogField, ctaLabel, tt.Texts())
			}

			if err := tt.Click(sh.T(i18n.KeyFactoryAdvancedOptions)); err != nil {
				t.Fatalf("click advanced options: %v", err)
			}
			tt.Frame()
			prefixField := sh.T(i18n.KeyFactoryFieldIssuePrefix)
			if !tt.HasText(prefixField) {
				t.Fatalf("expected advanced field %q visible after expanding, texts=%v", prefixField, tt.Texts())
			}

			sh.SyncFactoryOnline(true)
			tt.Frame()
			if !tt.HasText(dialogField) || !tt.HasText(prefixField) {
				t.Fatalf("expected setup dialog state to survive SyncFactoryOnline(true), texts=%v", tt.Texts())
			}

			if err := tt.Click(sh.T(i18n.KeyCommonCancel)); err != nil {
				t.Fatalf("click cancel: %v", err)
			}
			tt.Frame()
			if st.RegisterModal.Peek() != nil {
				t.Fatal("expected RegisterModal cleared after cancel")
			}

			sh.wb.factoriesCollapsed.Set(true)
			tt.Frame()
			if err := tt.Click(sh.T(i18n.KeyFactoryRegister)); err != nil {
				t.Fatalf("click collapsed factory register button: %v", err)
			}
			tt.Frame()
			if st.RegisterModal.Peek() == nil || !tt.HasText(dialogField) {
				t.Fatalf("expected setup dialog visible from collapsed bar register button, texts=%v", tt.Texts())
			}
		})
	}
}

func TestFactoryShellWorktreeProvisionRollbackAndProjectOptions(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	repoDir := filepath.Join(base, "demo-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repoDir: %v", err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(repoDir, "init", "-b", "main")
	runGit(repoDir, "config", "user.name", "Test User")
	runGit(repoDir, "config", "user.email", "test@example.com")
	runGit(repoDir, "remote", "add", "origin", "https://github.com/acme/demo-repo.git")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "initial")

	var (
		mu             sync.Mutex
		failRegister   = true
		registeredDirs []string
		srv            = ipc.NewServer(ipc.ServerConfig{ServerName: "factory-wt-test"})
	)
	defer srv.CloseConnections()

	srv.Register(rpcv1.MethodFactoryStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.FactoryStatusResult{
			Installed: true, Enabled: true, Running: true,
			PluginID: "factory", State: string(factoryv1.StateConnected),
			SafetyPreset: factoryv1.SafetyBalanced,
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"factories": []factoryui.FactoryItem{}}, nil
	})
	srv.Register(rpcv1.MethodFactoryRegister, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p FactoryRegisterRequest
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		shouldFail := failRegister
		registeredDirs = append(registeredDirs, p.RootDir)
		mu.Unlock()
		if shouldFail {
			return nil, errors.New("simulated register failure")
		}
		return factoryui.FactoryItem{
			ID:      "fac-wt-1",
			Name:    p.Name,
			Status:  "active",
			RootDir: p.RootDir,
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryCompile, func(_ context.Context, _ json.RawMessage) (any, error) {
		return FactoryCompileResult{BlueprintName: "Demo Factory", Stages: []string{"plan", "implement", "review"}}, nil
	})
	srv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"approvals": []any{}}, nil
	})
	srv.Register(rpcv1.MethodFactoryApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return factoryv1.ApprovalListResult{}, nil
	})

	settings := config.DefaultSettings()
	settings.FactoryPlugin.Enabled = true
	openTrue := true
	sh, err := NewShell(ShellConfig{
		DataDir:         t.TempDir(),
		TerminalDir:     repoDir,
		Settings:        &settings,
		LeftSidebarOpen: &openTrue,
		ConnFactory:     pipeConnFactory,
		InitialMode:     ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(ctx, c1) }()
			return ipc.NewClient(c2, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	existingWTPath := filepath.Join(base, "demo-repo-worktrees", "existing-wt")
	archivedAt := "2027-01-01T00:00:00Z"
	sh.wb.projectsState.Catalog.Set(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{{ID: "local", Kind: "local", Label: "Local"}},
		Projects:     []rpcv1.Project{{ID: "p1", DisplayName: "DemoRepo"}},
		HostSetups:   []rpcv1.ProjectHostSetup{{ID: "hs1", ProjectID: "p1", EnvID: "local", RootPath: repoDir}},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-main", ProjectID: "p1", EnvID: "local", Path: repoDir, Branch: "main", IsMain: true},
			{ID: "ws-wt", ProjectID: "p1", EnvID: "local", Path: existingWTPath, Branch: "feat/existing", DisplayName: "existing"},
			{ID: "ws-arch", ProjectID: "p1", EnvID: "local", Path: filepath.Join(base, "archived"), ArchivedAt: &archivedAt},
		},
	})
	opts, skipped := sh.factoryLocalProjectOptions()
	if skipped != 0 || len(opts) != 2 || opts[0].Path != repoDir || opts[1].Path != existingWTPath ||
		!strings.Contains(opts[1].Name, "existing") {
		t.Fatalf("expected main checkout + non-archived worktree in project options, got opts=%+v skipped=%d", opts, skipped)
	}

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-factory-wt-test"}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	wtTarget := filepath.Join(base, "demo-repo-worktrees", "factory-demo")
	req := factoryui.RegisterRequest{
		Name:           "Demo Factory",
		RootDir:        repoDir,
		InitStarter:    true,
		TemplateID:     factoryui.StarterTemplateStandard,
		AgentID:        "codex",
		CreateWorktree: true,
		WorktreeDir:    wtTarget,
		WorktreeBranch: "factory/demo",
	}

	doneCh := make(chan error, 1)
	sh.saveFactoryAsync(req, func(err error) { doneCh <- err })
	deadline := time.Now().Add(8 * time.Second)
	var firstErr error
	gotFirst := false
	for time.Now().Before(deadline) && !gotFirst {
		tt.Frame()
		select {
		case firstErr = <-doneCh:
			gotFirst = true
		default:
			time.Sleep(15 * time.Millisecond)
		}
	}
	if !gotFirst || firstErr == nil {
		t.Fatalf("expected simulated register error on first attempt: got=%v err=%v", gotFirst, firstErr)
	}
	if _, err := os.Stat(wtTarget); !os.IsNotExist(err) {
		t.Fatalf("expected failed register to roll back created worktree dir %q, stat err=%v", wtTarget, err)
	}

	mu.Lock()
	failRegister = false
	mu.Unlock()

	sh.saveFactoryAsync(req, func(err error) { doneCh <- err })
	deadline = time.Now().Add(8 * time.Second)
	var secondErr error
	gotSecond := false
	for time.Now().Before(deadline) && !gotSecond {
		tt.Frame()
		select {
		case secondErr = <-doneCh:
			gotSecond = true
		default:
			time.Sleep(15 * time.Millisecond)
		}
	}
	if !gotSecond || secondErr != nil {
		t.Fatalf("expected retry after rollback to succeed cleanly: got=%v err=%v", gotSecond, secondErr)
	}

	if _, err := os.Stat(filepath.Join(repoDir, "factory.yaml")); !os.IsNotExist(err) {
		t.Fatalf("main checkout must stay clean without factory.yaml, stat err=%v", err)
	}
	wtYAML, err := os.ReadFile(filepath.Join(wtTarget, "factory.yaml"))
	if err != nil {
		t.Fatalf("expected factory.yaml inside new worktree: %v", err)
	}
	if !strings.Contains(string(wtYAML), "owner: acme") || !strings.Contains(string(wtYAML), "name: demo-repo") {
		t.Fatalf("expected remote owner/repo inferred inside real git worktree:\n%s", string(wtYAML))
	}
	if _, err := os.Stat(filepath.Join(wtTarget, "workers", "foreman", "worker.md")); err != nil {
		t.Fatalf("expected starter worker doc inside new worktree: %v", err)
	}
	mu.Lock()
	lastRegDir := registeredDirs[len(registeredDirs)-1]
	mu.Unlock()
	if !strings.EqualFold(filepath.Clean(lastRegDir), filepath.Clean(wtTarget)) {
		t.Fatalf("factory.register root_dir = %q, want %q", lastRegDir, wtTarget)
	}
}

func TestFactoryShellLoadsPersistedFactoriesOnFirstConnectAndPluginOnline(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	wtDir := filepath.Join(t.TempDir(), "factory-neowarp")

	var (
		mu              sync.Mutex
		subscribedTopic []string
		failListOnce    = true
		listCalls       int
		srv             = ipc.NewServer(ipc.ServerConfig{ServerName: "factory-first-connect-test"})
	)
	defer srv.CloseConnections()

	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		subscribedTopic = append(subscribedTopic, p.Topic)
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChannelList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"channels": []any{}}, nil
	})
	srv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"approvals": []any{}}, nil
	})
	srv.Register(rpcv1.MethodFactoryApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return factoryv1.ApprovalListResult{}, nil
	})
	srv.Register(rpcv1.MethodFactoryStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		booting := failListOnce
		mu.Unlock()
		if booting {
			return rpcv1.FactoryStatusResult{
				Installed: true, Enabled: true, Running: false,
				PluginID: "factory", State: string(factoryv1.StateDisconnected),
			}, nil
		}
		return rpcv1.FactoryStatusResult{
			Installed: true, Enabled: true, Running: true,
			PluginID: "factory", State: string(factoryv1.StateConnected),
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		listCalls++
		shouldFail := failListOnce
		mu.Unlock()
		if shouldFail {
			return nil, errors.New("factory plugin booting")
		}
		return map[string]any{
			"factories": []factoryui.FactoryItem{{
				ID:      "fac-persisted",
				Name:    "NeoWarp-Persisted",
				Status:  "active",
				RootDir: wtDir,
			}},
		}, nil
	})

	settings := config.DefaultSettings()
	settings.FactoryPlugin.Enabled = true
	leftClosed := false
	sh, err := NewShell(ShellConfig{
		DataDir:         t.TempDir(),
		TerminalDir:     wsDir,
		Settings:        &settings,
		LeftSidebarOpen: &leftClosed,
		ConnFactory:     pipeConnFactory,
		InitialMode:     ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(ctx, c1) }()
			return ipc.NewClient(c2, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-factory-first-connect"}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	waitFrame := func(pred func() bool) bool {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if pred() {
				return true
			}
			time.Sleep(15 * time.Millisecond)
		}
		tt.Frame()
		return pred()
	}

	if !waitFrame(func() bool {
		mu.Lock()
		defer mu.Unlock()
		hasFactoryTopic := false
		for _, top := range subscribedTopic {
			if top == "factory" {
				hasFactoryTopic = true
				break
			}
		}
		return hasFactoryTopic && listCalls >= 1
	}) {
		mu.Lock()
		t.Fatalf("expected first daemon connect to subscribe 'factory' and call factory.list: topics=%v listCalls=%d",
			subscribedTopic, listCalls)
		mu.Unlock()
	}

	mu.Lock()
	failListOnce = false
	mu.Unlock()

	rawStatus, _ := json.Marshal(factoryv1.FactoryEventNotification{
		Kind:  factoryv1.EventPluginStatus,
		State: factoryv1.StateConnected,
	})
	sh.handleFactoryDaemonNotification(rpcv1.MethodFactoryEvent, rawStatus)

	if !waitFrame(func() bool {
		st := sh.existingFactoryState()
		return st != nil && len(st.Factories.Peek()) == 1 && st.Factories.Peek()[0].ID == "fac-persisted" &&
			st.ErrorBanner.Peek() == ""
	}) {
		st := sh.existingFactoryState()
		t.Fatalf("expected plugin connected event to load persisted factory: st=%v", st)
	}

	sh.ToggleSidebar()
	tt.Frame()
	if !tt.HasText("NeoWarp-Persisted") {
		t.Fatalf("expected persisted factory visible in sidebar after opening, texts=%v", tt.Texts())
	}
}

func TestFactoryShellSplitPaneSwapSiblingDaemonAndStageCallbacks(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()

	var (
		mu               sync.Mutex
		pinnedReq        BoardPinRequest
		emergencyStopped bool
		stopCalls        []factoryv1.EmergencyStopParams
		resumeCalls      []factoryv1.EmergencyResumeParams
		forkReqs         []FactoryForkRewindRequest
		serverConnReady  = make(chan struct{})
		srv              = ipc.NewServer(ipc.ServerConfig{ServerName: "factory-shell-test"})
	)
	defer srv.CloseConnections()

	snapJSON := json.RawMessage(`{
		"schema_version":"1.0",
		"factory_name":"Core Factory",
		"safety_preset":"balanced",
		"stage_order":["triage","implement"],
		"stages":{
			"triage":{"key":"triage","display_name":"Triage","workspace_isolation":"worktree","transitions":[{"stage":"implement","label":"ok"}]},
			"implement":{"key":"implement","display_name":"Implement","workspace_isolation":"worktree"}
		}
	}`)

	srv.Register(rpcv1.MethodFactoryStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		return rpcv1.FactoryStatusResult{
			Installed: true, Enabled: true, Running: true,
			PluginID: "factory", State: string(factoryv1.StateConnected),
			SafetyPreset: factoryv1.SafetyBalanced,
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		stopped := emergencyStopped
		mu.Unlock()
		st := "active"
		if stopped {
			st = "paused"
		}
		return map[string]any{
			"factories": []factoryui.FactoryItem{{
				ID: "fac-core", Name: "Core Factory", Status: st,
				RootDir: wsDir, SafetyPreset: factoryv1.SafetyBalanced,
				ActiveRuns: 1, PendingApprovals: 1, EmergencyStopped: stopped,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryRunList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"runs": []factoryui.RunSummary{{
				RunID: "run-42", FactoryID: "fac-core", BlueprintName: "Core Factory",
				Status: "running", CurrentStageKey: "implement",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryRunGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			RunID string `json:"run_id"`
		}
		_ = json.Unmarshal(raw, &p)
		rid := firstNonEmptyString(p.RunID, "run-42")
		return factoryui.RunDetail{
			RunSummary: factoryui.RunSummary{
				RunID: rid, FactoryID: "fac-core", BlueprintName: "Core Factory",
				Status: "running", CurrentStageKey: "implement",
			},
			BlueprintSnapshotJSON: snapJSON,
			Stages: []factoryui.StageRunView{
				{StageRunID: "sr-1", StageKey: "triage", Status: "succeeded", VisitNum: 1, AttemptNum: 1},
				{
					StageRunID: "sr-2", StageKey: "implement", Status: "running",
					VisitNum: 1, AttemptNum: 1, ConversationID: "stage-sess-42",
					GitCommitSHA: "abcdef1234567890abcdef1234567890abcdef12",
				},
			},
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryRunFork, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req FactoryForkRewindRequest
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		forkReqs = append(forkReqs, req)
		mu.Unlock()
		return FactoryForkRewindResult{
			NewRunID:     "run-fork-99",
			SourceRunID:  req.SourceRunID,
			CheckpointID: "cp-sr-2",
			Status:       "queued",
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryQuotaSummary, func(_ context.Context, _ json.RawMessage) (any, error) {
		return factoryv1.QuotaSummaryResult{
			Scopes: []factoryv1.QuotaScopeUsage{{
				ScopeType: factoryv1.ScopeFactory, ScopeID: "fac-core",
				WeightedTokensLimit: 10_000_000, WeightedTokensUsed: 4_000_000,
				TurnsLimit: 200, TurnsUsed: 40,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodFactoryBrakeStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		stopped := emergencyStopped
		mu.Unlock()
		return factoryui.BrakeView{FactoryID: "fac-core", State: "closed", EmergencyStopped: stopped}, nil
	})
	srv.Register(rpcv1.MethodFactoryPRWatchList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"open_prs": 2, "attention_count": 1, "fix_pushes": 1}, nil
	})
	srv.Register(rpcv1.MethodFactoryEmergencyStop, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p factoryv1.EmergencyStopParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		emergencyStopped = true
		stopCalls = append(stopCalls, p)
		mu.Unlock()
		return factoryv1.EmergencyStopResult{OK: true, FactoryID: p.FactoryID, VerifiedStopped: true}, nil
	})
	srv.Register(rpcv1.MethodFactoryEmergencyResume, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p factoryv1.EmergencyResumeParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		emergencyStopped = false
		resumeCalls = append(resumeCalls, p)
		mu.Unlock()
		return factoryv1.EmergencyResumeResult{OK: true, FactoryID: p.FactoryID}, nil
	})
	srv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"approvals": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"prompts": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPermissionRulesList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"rules": []any{}}, nil
	})
	srv.Register(rpcv1.MethodFactoryApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return factoryv1.ApprovalListResult{
			Approvals: []factoryv1.ApprovalRecord{{
				ApprovalID:   "fac-app-1",
				FactoryID:    "fac-core",
				RunID:        "run-42",
				ApprovalType: string(approvals.FactoryGateHuman),
				RiskLevel:    factoryv1.RiskL3,
				Status:       "pending",
				Title:        "release_gate",
				Summary:      "Approve release candidate",
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodBoardPin, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req BoardPinRequest
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		pinnedReq = req
		mu.Unlock()
		return bothome.BoardRecord{
			ID:           req.ID,
			Title:        req.Title,
			Subtitle:     req.Subtitle,
			OpenUISource: req.OpenUISource,
		}, nil
	})

	settings := config.DefaultSettings()
	settings.FactoryPlugin.Enabled = true
	openTrue := true
	sh, err := NewShell(ShellConfig{
		DataDir:         t.TempDir(),
		TerminalDir:     wsDir,
		Settings:        &settings,
		LeftSidebarOpen: &openTrue,
		ConnFactory:     pipeConnFactory,
		InitialMode:     ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				select {
				case <-serverConnReady:
				default:
					close(serverConnReady)
				}
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-factory-shell-test"}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	st := sh.OpenFactoryPaneWithDir("fac-core", termcontract.SplitHorizontal)
	if st == nil || !sh.FactoryTabOpen() || !sh.FactoryTabActive() || sh.Mode() == ModeSplit || sh.Inspector() == PaneFactory {
		t.Fatalf("OpenFactoryPaneWithDir must open Factory as main page: st=%v open=%v active=%v mode=%q insp=%q",
			st != nil, sh.FactoryTabOpen(), sh.FactoryTabActive(), sh.Mode(), sh.Inspector())
	}
	if sh.SplitDirection() != termcontract.SplitHorizontal {
		t.Fatalf("SplitDirection = %q, want horizontal", sh.SplitDirection())
	}
	if got := sh.activeTabIDPeek(); got != factoryTabID {
		t.Fatalf("activeTabIDPeek = %q, want %q", got, factoryTabID)
	}

	waitFrame := func(pred func() bool) bool {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if pred() {
				return true
			}
			time.Sleep(15 * time.Millisecond)
		}
		tt.Frame()
		return pred()
	}

	if !waitFrame(func() bool {
		r := st.ActiveRun.Peek()
		return len(st.Factories.Peek()) == 1 && r != nil && r.RunID == "run-42" && len(r.Stages) == 2
	}) {
		t.Fatalf("timed out waiting for factory daemon sync: factories=%+v activeRun=%+v",
			st.Factories.Peek(), st.ActiveRun.Peek())
	}
	tt.Frame()
	if _, ok := tt.Find(sh.T(i18n.KeyFactoryClosePane)); ok {
		t.Fatal("Factory main page header must not render side-panel close button")
	}
	if _, ok := tt.Find("Close panel"); ok {
		t.Fatal("Factory main page must not render inside closable inspector wrapper")
	}
	mainRegion, okMain := tt.Find("Factory Header")
	if !okMain || mainRegion.W < 700 {
		t.Fatalf("Factory main page header expected full workspace width, got found=%v rect=%+v", okMain, mainRegion)
	}
	dagRegion, okDAG := tt.Find(sh.T(i18n.KeyFactoryDAGTitle))
	if !okDAG || dagRegion.W < 700 {
		t.Fatalf("Factory main page DAG expected full workspace width, got found=%v rect=%+v", okDAG, dagRegion)
	}

	sh.OpenApprovalsPane()
	tt.Frame()
	if !sh.FactoryTabActive() || sh.Mode() != ModeSplit || sh.Inspector() != PaneApprovals {
		t.Fatalf("OpenApprovalsPane must keep Factory primary in split: active=%v mode=%q insp=%q",
			sh.FactoryTabActive(), sh.Mode(), sh.Inspector())
	}
	if !sh.SwapSplitPanes() || !sh.SplitSwapped() {
		t.Fatal("SwapSplitPanes must swap split alongside Factory horizontally")
	}
	sh.OpenFactoryPaneWithDir("fac-core", termcontract.SplitVertical)
	if sh.SplitDirection() != termcontract.SplitVertical {
		t.Fatalf("SplitDirection = %q, want vertical", sh.SplitDirection())
	}
	prevSwap := sh.SplitSwapped()
	if !sh.SwapSplitPanes() || sh.SplitSwapped() == prevSwap {
		t.Fatal("SwapSplitPanes must toggle swap in vertical split mode")
	}
	sh.SetMode(ModeTerminal)
	tt.Frame()
	if !sh.FactoryTabActive() || sh.Mode() != ModeTerminal {
		t.Fatalf("closing inspector split must return to full Factory main page: active=%v mode=%q",
			sh.FactoryTabActive(), sh.Mode())
	}

	actions := sh.factoryActions()
	stage := st.ActiveRun.Peek().Stages[1]
	actions.OnOpenStageChat(stage)
	tt.Frame()
	if got := sh.ActiveChatTabID(); got != chatTabPrefix+"stage-sess-42" {
		t.Fatalf("OnOpenStageChat ActiveChatTabID = %q, want %q", got, chatTabPrefix+"stage-sess-42")
	}
	if !sh.FactoryTabOpen() || sh.FactoryTabActive() {
		t.Fatalf("OnOpenStageChat must focus chat tab while keeping Factory tab open: open=%v active=%v",
			sh.FactoryTabOpen(), sh.FactoryTabActive())
	}
	if !sh.ActivateFactoryTab() || !sh.FactoryTabActive() || sh.ActiveChatTabID() != "" {
		t.Fatalf("ActivateFactoryTab must switch back to Factory main page: active=%v chat=%q",
			sh.FactoryTabActive(), sh.ActiveChatTabID())
	}
	sh.CloseFactoryPane()
	tt.Frame()
	if sh.FactoryTabOpen() || sh.FactoryTabActive() {
		t.Fatalf("CloseFactoryPane must close Factory tab: open=%v active=%v",
			sh.FactoryTabOpen(), sh.FactoryTabActive())
	}
	sh.OpenFactoryPane("fac-core")
	tt.Frame()

	actions.OnOpenStageDiff(stage)
	tt.Frame()
	if !sh.RightSidebarOpen() || sh.RightPane() != RightDiff {
		t.Fatalf("OnOpenStageDiff must open RightDiff: open=%v pane=%q", sh.RightSidebarOpen(), sh.RightPane())
	}
	if got := sh.ReviewState().BaseRef(); got != stage.GitCommitSHA {
		t.Fatalf("OnOpenStageDiff BaseRef = %q, want %q", got, stage.GitCommitSHA)
	}

	actions.OnPinToBoard("fac-core", "Core Factory", "Running", "")
	if !waitFrame(func() bool {
		mu.Lock()
		id := pinnedReq.ID
		mu.Unlock()
		return id == "factory-fac-core" && sh.RightSidebarOpen() && sh.RightPane() == RightBoard
	}) {
		mu.Lock()
		gotReq := pinnedReq
		mu.Unlock()
		t.Fatalf("OnPinToBoard did not pin OpenUI card: req=%+v open=%v pane=%q",
			gotReq, sh.RightSidebarOpen(), sh.RightPane())
	}
	mu.Lock()
	if !strings.Contains(pinnedReq.OpenUISource, "Core Factory") {
		mu.Unlock()
		t.Fatalf("pinned OpenUISource missing factory summary: %q", pinnedReq.OpenUISource)
	}
	mu.Unlock()

	rawEv, _ := json.Marshal(factoryv1.FactoryEventNotification{
		Kind:       factoryv1.EventApprovalNeeded,
		FactoryID:  "fac-core",
		RunID:      "run-42",
		ApprovalID: "fac-app-1",
		Summary:    "Human approval required",
	})
	sh.handleFactoryDaemonNotification(rpcv1.MethodFactoryEvent, rawEv)
	if !waitFrame(func() bool {
		items := sh.ADE().ApprovalsState().Pending.Peek()
		return len(items) == 1 && items[0].Source == approvals.SourceFactoryGate && items[0].RequestID == "fac-app-1"
	}) {
		t.Fatalf("factory approval.needed event did not sync SourceFactoryGate: %+v",
			sh.ADE().ApprovalsState().Pending.Peek())
	}

	actions.OnEmergencyStop("fac-core", "operator stop")
	if !waitFrame(func() bool { return st.Brake.Peek().EmergencyStopped }) {
		t.Fatal("EmergencyStop did not update brake state on UI thread")
	}
	actions.OnEmergencyResume("fac-core")
	if !waitFrame(func() bool { return !st.Brake.Peek().EmergencyStopped }) {
		t.Fatal("EmergencyResume did not clear EmergencyStopped on UI thread")
	}
	mu.Lock()
	if len(stopCalls) != 1 || stopCalls[0].CallerKind != factoryv1.CallerHumanDesktop ||
		len(resumeCalls) != 1 || resumeCalls[0].CallerKind != factoryv1.CallerHumanDesktop {
		mu.Unlock()
		t.Fatalf("EmergencyStop/Resume must pass CallerHumanDesktop: stop=%+v resume=%+v", stopCalls, resumeCalls)
	}
	mu.Unlock()

	otherRunEv, _ := json.Marshal(factoryv1.FactoryEventNotification{
		Kind:      factoryv1.EventRunUpdated,
		FactoryID: "fac-other",
		RunID:     "run-other-999",
		Summary:   "Other factory run updated",
	})
	var bgWG sync.WaitGroup
	bgWG.Add(2)
	go func() {
		defer bgWG.Done()
		sh.handleFactoryDaemonNotification(rpcv1.MethodFactoryEvent, otherRunEv)
	}()
	go func() {
		defer bgWG.Done()
		statusEv, _ := json.Marshal(factoryv1.FactoryEventNotification{
			Kind:  factoryv1.EventPluginStatus,
			State: factoryv1.StateConnected,
		})
		sh.handleFactoryDaemonNotification(rpcv1.MethodFactoryEvent, statusEv)
	}()
	bgWG.Wait()
	for range 4 {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	if gotF, gotR := st.SelectedFactoryID.Peek(), st.SelectedRunID.Peek(); gotF != "fac-core" || gotR != "run-42" {
		t.Fatalf("non-selected factory.event hijacked selection: factory=%q run=%q", gotF, gotR)
	}

	actions.OnForkStage("run-42", "sr-2", stage.GitCommitSHA)
	if !waitFrame(func() bool {
		mu.Lock()
		n := len(forkReqs)
		mu.Unlock()
		return n == 1 && st.SelectedRunID.Peek() == "run-fork-99"
	}) {
		t.Fatalf("OnForkStage did not dispatch fork RPC: selRun=%q", st.SelectedRunID.Peek())
	}
	mu.Lock()
	gotFork := forkReqs[0]
	mu.Unlock()
	if gotFork.SourceRunID != "run-42" || gotFork.StageRunID != "sr-2" || gotFork.CheckpointID != "" {
		t.Fatalf("OnForkStage must send stage_run_id (not checkpoint_id): %+v", gotFork)
	}

	if err := sh.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional: %v", err)
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true after DeactivateAllOptional, got %+v", d)
	}
	if sh.FactoryTabOpen() || sh.FactoryTabActive() || sh.Inspector() == PaneFactory || sh.FactoryVisible() {
		t.Fatalf("DeactivateAllOptional must close Factory tab and hide Factory: open=%v active=%v insp=%q vis=%v",
			sh.FactoryTabOpen(), sh.FactoryTabActive(), sh.Inspector(), sh.FactoryVisible())
	}
}

func TestAskQuestionWireHistoryAndLiveAnswerMerge(t *testing.T) {
	toolPayload := `{"text":"ask_question","tool_name":"ask_question","raw_input":{"questions":[` +
		`{"question":"1. 产品定位：工厂和 Bots 怎么配合？","options":["独立模块","嵌入 Bots"]},` +
		`{"question":"2. 执行底座如何选择？","options":["原生工具链","外部容器"]}` +
		`]},"status":"completed","lifecycle_state":"completed"}`
	promptPayload := `{"text":"elicitation/create","prompt":{"prompt_id":"prm-ask-1","tool_use_id":"call-ask-1",` +
		`"tool_name":"elicitation/create","kind":"form","status":"answered","questions":[` +
		`{"id":"q1","prompt":"1. 产品定位：工厂和 Bots 怎么配合？","options":[{"id":"1","label":"独立模块"},{"id":"2","label":"嵌入 Bots"}]},` +
		`{"id":"q2","prompt":"2. 执行底座如何选择？","options":[{"id":"1","label":"原生工具链"},{"id":"2","label":"外部容器"}]}],` +
		`"resolution":{"decision":"approve","answers":{"q1":["1"]},"custom_answers":{"q2":"原生 + 可选 Docker 插件"}}}}`

	batch := mapHistoryItemsToBatch([]chatHistoryItem{
		{ItemID: "prm-ask-1", Kind: journal.ItemKindQuestion, Role: "system", LifecycleState: "answered", PayloadJSON: promptPayload},
		{ItemID: "call-ask-1", Kind: journal.ItemKindToolCall, Role: "tool", LifecycleState: "completed", PayloadJSON: toolPayload},
	}, false)
	if len(batch.rows) != 1 {
		t.Fatalf("history batch rows = %d, want 1", len(batch.rows))
	}
	tools := batch.rows[0].Tools.Peek()
	if len(tools) != 1 {
		t.Fatalf("history tool count = %d, want 1", len(tools))
	}
	blk := tools[0]
	if blk.QuestionCount != 2 || !blk.QuestionResolved || blk.Summary != "1. 产品定位：工厂和 Bots 怎么配合？" {
		t.Fatalf("history ask_question block = %+v", blk)
	}
	if !strings.Contains(blk.Output, "A1: 独立模块") || !strings.Contains(blk.Output, "A2: 原生 + 可选 Docker 插件") {
		t.Fatalf("history ask_question output missing resolved answers: %q", blk.Output)
	}

	sess := chatui.NewSessionState("s-live-ask", "Live Ask")
	applyWireItemToChatSession(sess, journal.WireItem{
		ItemID:         "call-ask-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		LifecycleState: "running",
		PayloadJSON:    strings.ReplaceAll(toolPayload, `"completed"`, `"running"`),
	})
	row := sess.Row("call-ask-1")
	if row == nil || len(row.Tools.Peek()) != 1 {
		t.Fatalf("live ask_question row missing")
	}
	if initBlk := row.Tools.Peek()[0]; initBlk.QuestionCount != 2 || !strings.Contains(initBlk.Output, "Q1: 1. 产品定位：工厂和 Bots 怎么配合？") {
		t.Fatalf("initial live ask_question block = %+v", initBlk)
	}

	applyWireItemToChatSession(sess, journal.WireItem{
		ItemID:         "prm-ask-1",
		Kind:           journal.ItemKindQuestion,
		Role:           "system",
		LifecycleState: "answered",
		PayloadJSON:    promptPayload,
	})
	applyWireItemToChatSession(sess, journal.WireItem{
		ItemID:         "call-ask-1",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		LifecycleState: "completed",
		PayloadJSON:    toolPayload,
	})
	finalBlk := sess.Row("call-ask-1").Tools.Peek()[0]
	if finalBlk.Status != chatui.ToolStatusDone || !finalBlk.QuestionResolved {
		t.Fatalf("final live ask_question block lost resolved state: %+v", finalBlk)
	}
	if !strings.Contains(finalBlk.Output, "A1: 独立模块") || !strings.Contains(finalBlk.Output, "A2: 原生 + 可选 Docker 插件") {
		t.Fatalf("final live tool_call completion overwrote resolved answers: %q", finalBlk.Output)
	}
}

func TestBuildWireToolBlockPreservesTrailingBlankDiffContextLine(t *testing.T) {
	rawPatch := "--- a/pkg/engine.go\n+++ b/pkg/engine.go\n@@ -10,3 +10,3 @@\n-old\n+new\n }\n "
	tb, ok := buildWireToolBlock(journal.WireItem{
		ItemID:         "call-diff-blank",
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		LifecycleState: "completed",
		ToolName:       "edit_file",
		FilePath:       "pkg/engine.go",
		DiffPatch:      rawPatch,
	})
	if !ok {
		t.Fatal("buildWireToolBlock returned ok=false")
	}
	if tb.DiffPatch != rawPatch {
		t.Fatalf("buildWireToolBlock stripped trailing blank context line: got %q, want %q", tb.DiffPatch, rawPatch)
	}
}

func TestPrepareWireEventDetectsMutatingToolsPayloadAndSubagents(t *testing.T) {
	ade, err := NewADEHost(ADEHostConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(context.Background()) }()

	cases := []struct {
		name string
		item journal.WireItem
		want bool
	}{
		{
			name: "codex file_change",
			item: journal.WireItem{
				ItemID: "c1", Kind: journal.ItemKindToolCall, Role: "tool",
				ToolName: "file_change", LifecycleState: "completed",
			},
			want: true,
		},
		{
			name: "antigravity replace_file_content",
			item: journal.WireItem{
				ItemID: "c2", Kind: journal.ItemKindToolCall, Role: "tool",
				ToolName: "replace_file_content", LifecycleState: "completed",
			},
			want: true,
		},
		{
			name: "payload-only tool_name",
			item: journal.WireItem{
				ItemID: "c3", Kind: journal.ItemKindToolCall, Role: "tool",
				LifecycleState: "completed",
				PayloadJSON:    `{"tool_name":"edit_file","file_path":"main.go"}`,
			},
			want: true,
		},
		{
			name: "subagent edit via payload",
			item: journal.WireItem{
				ItemID: "c4", Kind: journal.ItemKindToolCall, Role: "tool",
				ProducerAgentID: "sub-1", LifecycleState: "completed",
				PayloadJSON: `{"toolName":"multi_replace_file_content"}`,
			},
			want: true,
		},
		{
			name: "running tool with streamed diff",
			item: journal.WireItem{
				ItemID: "c5", Kind: journal.ItemKindToolCall, Role: "tool",
				ToolName: "edit_file", LifecycleState: "running",
				DiffPatch: "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n",
			},
			want: true,
		},
		{
			name: "read-only read_file",
			item: journal.WireItem{
				ItemID: "r1", Kind: journal.ItemKindToolCall, Role: "tool",
				ToolName: "read_file", LifecycleState: "completed",
			},
			want: false,
		},
		{
			name: "read-only command_status",
			item: journal.WireItem{
				ItemID: "r2", Kind: journal.ItemKindToolCall, Role: "tool",
				ToolName: "command_status", LifecycleState: "completed",
			},
			want: false,
		},
		{
			name: "read-only read_terminal",
			item: journal.WireItem{
				ItemID: "r3", Kind: journal.ItemKindToolCall, Role: "tool",
				ToolName: "read_terminal", LifecycleState: "completed",
			},
			want: false,
		},
		{
			name: "read-only list_branches",
			item: journal.WireItem{
				ItemID: "r4", Kind: journal.ItemKindToolCall, Role: "tool",
				ToolName: "list_branches", LifecycleState: "completed",
			},
			want: false,
		},
	}

	for _, tc := range cases {
		p := ade.prepareWireEvent(journal.WireEvent{
			Type:        journal.WireEventBatch,
			TurnRunning: true,
			Items:       []journal.WireItem{tc.item},
		})
		if p.worktreeDirty != tc.want {
			t.Fatalf("%s: worktreeDirty=%v, want %v", tc.name, p.worktreeDirty, tc.want)
		}
	}
}

func TestGitReviewPendingStatusOnlyTimerDoesNotWipeVisibleDiffOrBranchComparison(t *testing.T) {
	loadGhosttyForTest(t)

	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{
			Branch:  "feat/live",
			Entries: []wscontract.StatusEntry{{Path: "a.go", Worktree: 'M'}},
		},
		diffs: []wscontract.FileDiff{{
			Path: "a.go", Additions: 2, Deletions: 1,
			Patch: "--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n-old\n+new1\n+new2\n",
		}},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.wb.gitPollInterval = 10 * time.Second
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	sh.scheduleGitReviewRefresh(40 * time.Millisecond)
	sh.OpenRightSidebar(RightDiff)
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cards := sh.ReviewState().WorktreeCards()
		return len(cards) == 1 && cards[0].Path == "a.go"
	}) {
		t.Fatalf("visible RightDiff did not load initial cards: cards=%+v", sh.ReviewState().WorktreeCards())
	}

	time.Sleep(80 * time.Millisecond)
	tt.Frame()
	if cards := sh.ReviewState().WorktreeCards(); len(cards) != 1 || cards[0].Path != "a.go" {
		t.Fatalf("pending status-only timer wiped visible diff cards: cards=%+v", cards)
	}

	sh.ReviewState().SetComparisonMode(review.CompareMergeBase, "main")
	gitSvc.setState(
		wscontract.RepoStatus{
			Branch:  "feat/live",
			Entries: []wscontract.StatusEntry{{Path: "b.go", Worktree: 'M'}},
		},
		[]wscontract.FileDiff{{
			Path: "b.go", Additions: 4, Deletions: 0,
			Patch: "--- a/b.go\n+++ b/b.go\n@@ -0,0 +1,4 @@\n+1\n+2\n+3\n+4\n",
		}},
	)
	tabID := sh.OpenChatTab("Agent")
	sess := sh.ChatSessionForTab(tabID)
	sh.ADE().applyWireEventToChatSession(sess, journal.WireEvent{
		TurnRunning: true,
		Items: []journal.WireItem{{
			ItemID:         "tc-branch-edit",
			Kind:           journal.ItemKindToolCall,
			Role:           "tool",
			ToolName:       "replace_file_content",
			LifecycleState: "completed",
		}},
	})
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cards := sh.ReviewState().WorktreeCards()
		return len(cards) == 1 && cards[0].Path == "b.go" &&
			sh.ReviewState().ComparisonMode() == review.CompareMergeBase &&
			sh.ReviewState().BaseRef() == "main"
	}) {
		t.Fatalf("branch comparison did not refresh after replace_file_content: mode=%q base=%q cards=%+v",
			sh.ReviewState().ComparisonMode(), sh.ReviewState().BaseRef(), sh.ReviewState().WorktreeCards())
	}
	assertReactiveClean(t, tt)
}

func TestHotSwapRestoresBranchComparisonAfterActiveChatTabSetsRepoRoot(t *testing.T) {
	loadGhosttyForTest(t)

	repoDir := t.TempDir()
	gitSvc := &scriptedGitService{
		status: wscontract.RepoStatus{
			Branch:  "feat/hot",
			Entries: []wscontract.StatusEntry{{Path: "hot.go", Worktree: 'M'}},
		},
		diffs: []wscontract.FileDiff{{
			Path: "hot.go", Additions: 3, Deletions: 1,
			Patch: "--- a/hot.go\n+++ b/hot.go\n@@ -1 +1,3 @@\n-old\n+a\n+b\n+c\n",
		}},
	}
	manifest := HotSwapManifest{
		SchemaVersion: 1,
		ChatTabs: []swapChatTabEntry{{
			ID:           "chat:s-hot",
			SessionID:    "s-hot",
			Title:        "Agent",
			ProjectID:    "proj-1",
			WorkspaceID:  "ws-1",
			EnvID:        "local",
			WorkspaceDir: repoDir,
		}},
		ActiveChatTab: "chat:s-hot",
		RightOpen:     true,
		RightPane:     RightDiff,
		DiffCompare:   review.CompareMergeBase,
		DiffBaseRef:   "origin/main",
	}
	sh, err := NewShell(ShellConfig{
		DataDir:      t.TempDir(),
		ConnFactory:  pipeConnFactory,
		GitService:   gitSvc,
		incomingSwap: &incomingHotSwap{manifest: manifest},
	})
	if err != nil {
		t.Fatalf("NewShell(incomingSwap): %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	if sh.ReviewState().RepoRoot() != repoDir {
		t.Fatalf("RepoRoot() = %q, want %q", sh.ReviewState().RepoRoot(), repoDir)
	}
	if sh.ReviewState().ComparisonMode() != review.CompareMergeBase || sh.ReviewState().BaseRef() != "origin/main" {
		t.Fatalf("comparison = (%q, %q), want (%q, %q)",
			sh.ReviewState().ComparisonMode(), sh.ReviewState().BaseRef(), review.CompareMergeBase, "origin/main")
	}
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cards := sh.ReviewState().WorktreeCards()
		return len(cards) == 1 && cards[0].Path == "hot.go"
	}) {
		t.Fatalf("hot-swapped visible branch diff did not hydrate: cards=%+v", sh.ReviewState().WorktreeCards())
	}
	assertReactiveClean(t, tt)
}

func TestLeftSidebarCollapseStatesPersistAcrossReopenRestartAndHotSwap(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	seed := config.DefaultSettings()
	seed.BotsEnabled = true
	seed.FactoryPlugin.Enabled = true
	seed.Layout.SidebarOpen = true
	if err := store.Save(ctx, seed); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	sh1, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell sh1: %v", err)
	}
	defer func() { _ = sh1.Close() }()

	sh1.wb.projectsState.SetCatalog(rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{
			{ID: "proj-1", DisplayName: "Alpha", Kind: "folder"},
			{ID: "proj-2", DisplayName: "Beta", Kind: "folder"},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-1", ProjectID: "proj-1", EnvID: "local", Branch: "main", IsMain: true, Path: t.TempDir()},
			{ID: "ws-2", ProjectID: "proj-2", EnvID: "local", Branch: "main", IsMain: true, Path: t.TempDir()},
		},
	})
	mod1 := sh1.ensureBotsModule()
	if mod1 == nil {
		t.Fatal("expected bots module enabled on sh1")
	}
	mod1.State.Bots.Set([]botsui.BotSummary{
		{ID: "bot-1", Name: "Monitor", Agent: "agy"},
		{ID: "bot-2", Name: "Helper", Agent: "agy"},
	})

	tt1 := ui.NewTester(sh1.View, 1280, 760)
	defer tt1.Close()
	tt1.Frame()

	if err := tt1.Click("Toggle bot Monitor"); err != nil {
		t.Fatalf("click collapse bot-1: %v", err)
	}
	tt1.Frame()
	if err := tt1.Click("Collapse Bots"); err != nil {
		t.Fatalf("click Collapse Bots: %v", err)
	}
	tt1.Frame()
	if err := tt1.Click(sh1.T(i18n.KeyFactoryCollapseSidebar)); err != nil {
		t.Fatalf("click collapse Factory: %v", err)
	}
	tt1.Frame()
	sh1.wb.projectsState.ToggleProjectCollapsed("proj-1")
	if err := tt1.Click("Toggle Projects"); err != nil {
		t.Fatalf("click Toggle Projects: %v", err)
	}
	tt1.Frame()

	if err := tt1.Click("Sidebar Files"); err != nil {
		t.Fatalf("switch to Files tab: %v", err)
	}
	tt1.Frame()
	if err := tt1.Click("Sidebar Workspace"); err != nil {
		t.Fatalf("switch back to Workspace tab: %v", err)
	}
	tt1.Frame()
	sh1.ToggleSidebar()
	tt1.Frame()
	sh1.ToggleSidebar()
	tt1.Frame()
	sh1.OpenLeftPane(LeftWorkspace)
	tt1.Frame()

	if !sh1.wb.botsCollapsed.Peek() || !sh1.wb.factoriesCollapsed.Peek() ||
		!sh1.wb.projectsState.SectionCollapsed.Peek() ||
		!sh1.wb.projectsState.CollapsedProjects.PeekHas("proj-1") ||
		!mod1.State.CollapsedBots.PeekHas("bot-1") {
		t.Fatalf("reopening sidebar/workspace reset collapse states: bots=%v fac=%v proj=%v cProj=%v cBots=%v",
			sh1.wb.botsCollapsed.Peek(), sh1.wb.factoriesCollapsed.Peek(),
			sh1.wb.projectsState.SectionCollapsed.Peek(),
			sh1.wb.projectsState.CollapsedProjects.PeekKeys(),
			mod1.State.CollapsedBots.PeekKeys())
	}

	diskLayout, err := store.LoadLayout(ctx)
	if err != nil {
		t.Fatalf("LoadLayout before close: %v", err)
	}
	if !diskLayout.BotsCollapsed || !diskLayout.FactoriesCollapsed || !diskLayout.ProjectsCollapsed ||
		!slices.Equal(diskLayout.CollapsedProjects, []string{"proj-1"}) ||
		!slices.Equal(diskLayout.CollapsedBots, []string{"bot-1"}) {
		t.Fatalf("layout.json did not persist immediately: %+v", diskLayout)
	}

	sh1.ToggleSidebar()
	tt1.Frame()
	if err := sh1.Close(); err != nil {
		t.Fatalf("sh1.Close: %v", err)
	}

	sh2, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell sh2: %v", err)
	}
	defer func() { _ = sh2.Close() }()

	if sh2.wb.leftSidebar.IsOpen() {
		t.Fatal("expected sh2 sidebar closed from saved layout")
	}
	if sh2.wb.ade.BotsModule() != nil {
		t.Fatal("expected lazy BotsModule nil while sidebar starts closed")
	}
	sh2.setFactoriesCollapsed(false)
	sh2.setFactoriesCollapsed(true)
	afterLazySave, err := store.LoadLayout(ctx)
	if err != nil {
		t.Fatalf("LoadLayout after lazy save: %v", err)
	}
	if !slices.Equal(afterLazySave.CollapsedBots, []string{"bot-1"}) {
		t.Fatalf("saving layout before BotsModule init wiped CollapsedBots: %+v", afterLazySave.CollapsedBots)
	}

	sh2.ToggleSidebar()
	mod2 := sh2.ensureBotsModule()
	if mod2 == nil {
		t.Fatal("expected bots module on sh2 after sidebar reopen")
	}
	if !sh2.wb.botsCollapsed.Peek() || !sh2.wb.factoriesCollapsed.Peek() ||
		!sh2.wb.projectsState.SectionCollapsed.Peek() ||
		!sh2.wb.projectsState.CollapsedProjects.PeekHas("proj-1") ||
		!mod2.State.CollapsedBots.PeekHas("bot-1") {
		t.Fatalf("cold restart did not restore collapse states: bots=%v fac=%v proj=%v cProj=%v cBots=%v",
			sh2.wb.botsCollapsed.Peek(), sh2.wb.factoriesCollapsed.Peek(),
			sh2.wb.projectsState.SectionCollapsed.Peek(),
			sh2.wb.projectsState.CollapsedProjects.PeekKeys(),
			mod2.State.CollapsedBots.PeekKeys())
	}

	manifest := sh2.captureHotSwapManifest()
	sh3, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		Settings:    &config.Settings{BotsEnabled: true, FactoryPlugin: config.FactoryPluginConfig{Enabled: true}},
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell sh3: %v", err)
	}
	defer func() { _ = sh3.Close() }()
	sh3.applyHotSwapManifest(ctx, manifest)
	mod3 := sh3.wb.ade.BotsModule()
	if mod3 == nil || !sh3.wb.botsCollapsed.Peek() || !sh3.wb.factoriesCollapsed.Peek() ||
		!sh3.wb.projectsState.SectionCollapsed.Peek() ||
		!sh3.wb.projectsState.CollapsedProjects.PeekHas("proj-1") ||
		!mod3.State.CollapsedBots.PeekHas("bot-1") {
		t.Fatalf("hot-swap did not preserve collapse states: mod=%v bots=%v fac=%v proj=%v cProj=%v",
			mod3 != nil, sh3.wb.botsCollapsed.Peek(), sh3.wb.factoriesCollapsed.Peek(),
			sh3.wb.projectsState.SectionCollapsed.Peek(),
			sh3.wb.projectsState.CollapsedProjects.PeekKeys())
	}

	mod2.State.ToggleBotCollapsed("bot-1")
	sh2.wb.projectsState.ExpandAllProjects()
	afterClear, err := store.LoadLayout(ctx)
	if err != nil {
		t.Fatalf("LoadLayout after clear: %v", err)
	}
	if len(afterClear.CollapsedBots) != 0 || len(afterClear.CollapsedProjects) != 0 {
		t.Fatalf("expected cleared collapse sets persisted: bots=%v projects=%v",
			afterClear.CollapsedBots, afterClear.CollapsedProjects)
	}
}
