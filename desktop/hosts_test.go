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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/chat/termback"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/projects"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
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

func (p *pipeConn) snapshotWritten() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written.String()
}

func TestPathBTermBackLiveCoverStreamSendStopAndCleanup(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	var connMu sync.Mutex
	var activeConn *pipeConn
	connFactory := func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
		c := newPipeConn()
		connMu.Lock()
		activeConn = c
		connMu.Unlock()
		return c, nil
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: connFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	paneID := sh.Workspace().ActivePaneID()
	if got := sh.Workspace().PaneCWD(paneID); got != wsDir {
		t.Fatalf("PaneCWD(%q) = %q, want %q", paneID, got, wsDir)
	}
	if got := sh.Workspace().PaneCWD("nonexistent-pane"); got != "" {
		t.Fatalf("PaneCWD(nonexistent) = %q, want empty", got)
	}
	if err := sh.Workspace().WritePaneInput("nonexistent-pane", "x"); err == nil {
		t.Fatal("WritePaneInput(nonexistent) expected error")
	}

	transcriptPath := filepath.Join(t.TempDir(), "codex-live.jsonl")
	initialLines := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:00Z","payload":{"type":"user_message","message":"hello from pty"}}`,
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:01Z","payload":{"type":"agent_message","message":"reply from pty"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(initialLines), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	if !sh.SetTerminalChatCover(paneID, true) {
		t.Fatal("SetTerminalChatCover(true) failed")
	}
	tt.Frame()

	wslPath := `\\wsl$\Ubuntu-24.04\home\me\.codex\sessions\stopped.jsonl`
	if err := sh.attachPaneTermBackTranscript(paneID, "codex", wslPath); !errors.Is(err, termback.ErrWSLDistroStopped) {
		t.Fatalf("attachPaneTermBackTranscript(WSL) err = %v, want ErrWSLDistroStopped", err)
	}

	if err := sh.attachPaneTermBackTranscript(paneID, "codex", transcriptPath); err != nil {
		t.Fatalf("attachPaneTermBackTranscript: %v", err)
	}
	sess := sh.ADE().ChatSession("cover-" + paneID)
	if sess == nil {
		t.Fatal("cover SessionState nil")
	}

	if !waitUntilFrame(tt, 3*time.Second, func() bool { return len(sess.Rows.Peek()) == 2 }) {
		t.Fatalf("expected 2 streamed transcript rows, got %d", len(sess.Rows.Peek()))
	}
	rows := sess.Rows.Peek()
	if rows[0].Role != chatui.RoleUser || rows[0].Text.Peek() != "hello from pty" ||
		rows[1].Role != chatui.RoleAssistant || rows[1].Text.Peek() != "reply from pty" {
		t.Fatalf("unexpected initial rows: [0]=(%v,%q) [1]=(%v,%q)",
			rows[0].Role, rows[0].Text.Peek(), rows[1].Role, rows[1].Text.Peek())
	}

	f, err := os.OpenFile(transcriptPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open transcript append: %v", err)
	}
	_, _ = f.WriteString(
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:02Z","payload":{"type":"agent_message","message":"streamed follow-up"}}` + "\n",
	)
	_ = f.Close()
	if ctrl := sh.paneTermBackFor(paneID); ctrl != nil && ctrl.watcher != nil {
		ctrl.watcher.NotifyChange()
	}
	if !waitUntilFrame(tt, 3*time.Second, func() bool { return len(sess.Rows.Peek()) == 3 }) {
		t.Fatalf("expected 3 rows after append, got %d", len(sess.Rows.Peek()))
	}

	connMu.Lock()
	ptyPipe := activeConn
	connMu.Unlock()
	if ptyPipe == nil {
		t.Fatal("expected captured pipeConn")
	}

	actions := sh.chatActionsFor(sess, paneID)
	actions.Send(chatui.SendPayload{Text: "line1\nline2"})
	wantPaste := termback.BracketedPasteStart + "line1\rline2" + termback.BracketedPasteEnd + termback.EnterKey
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		return strings.Contains(ptyPipe.snapshotWritten(), wantPaste)
	}) {
		t.Fatalf("PTY did not receive bracketed paste %q, got %q", wantPaste, ptyPipe.snapshotWritten())
	}

	beforeStopLen := len(ptyPipe.snapshotWritten())
	actions.Stop()
	wantStop := strings.Join(termback.StopKeySequence("codex"), "")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cur := ptyPipe.snapshotWritten()
		return len(cur) > beforeStopLen && strings.Contains(cur[beforeStopLen:], wantStop)
	}) {
		t.Fatalf("PTY did not receive StopKeySequence %q, got tail %q", wantStop, ptyPipe.snapshotWritten()[beforeStopLen:])
	}

	beforeApproveLen := len(ptyPipe.snapshotWritten())
	actions.ResolvePrompt(chatui.PromptResolution{Decision: "allow"})
	wantApprove := termback.ApprovalAcceptKey("codex")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cur := ptyPipe.snapshotWritten()
		return len(cur) > beforeApproveLen && strings.Contains(cur[beforeApproveLen:], wantApprove)
	}) {
		t.Fatalf("PTY did not receive ApprovalAcceptKey %q, got tail %q", wantApprove, ptyPipe.snapshotWritten()[beforeApproveLen:])
	}

	if sh.SetTerminalChatCover(paneID, false) {
		t.Fatal("expected SetTerminalChatCover(false) to return false")
	}
	tt.Frame()
	if sh.paneTermBackFor(paneID) != nil {
		t.Fatal("expected paneTermBack controller removed on cover close")
	}
	if len(sh.ADE().ChatSessionIDs()) != 0 || !sh.ADEDiagnostics().BasicModeClean {
		t.Fatalf("cover close leaked ADE state: ids=%v diag=%+v", sh.ADE().ChatSessionIDs(), sh.ADEDiagnostics())
	}
	assertReactiveClean(t, tt)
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
	runRow.SetTools([]chatui.ToolBlock{{ID: "run-disc", Name: "bash", Status: chatui.ToolStatusRunning}})
	sess.AppendRow(runRow)
	sess.Busy.Set(true)
	ade.settleAllChatSessionsOnDisconnect()
	if sess.Busy.Peek() || runRow.Streaming.Peek() || runRow.Tools.Peek()[0].Status != chatui.ToolStatusInterrupted {
		t.Fatalf("disconnect must settle streaming row & running tool: busy=%v stream=%v tools=%+v",
			sess.Busy.Peek(), runRow.Streaming.Peek(), runRow.Tools.Peek())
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
	if sess.PermissionMode.Peek() != chatui.PermissionAuto || !sess.PlanMode.Peek() ||
		len(sess.PlanSteps.Peek()) != 1 || !sess.QueuePause.Peek().Paused {
		t.Fatalf("hydration missed snapshot state: perm=%q plan=%v steps=%+v pause=%+v",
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
	actions.Send(chatui.SendPayload{Text: "/plan", Mode: chatui.DeliverySend})
	if !sess.PlanMode.Peek() {
		t.Fatal("expected /plan to toggle PlanMode=true")
	}
	slashItems := actions.QueryPicker(chatui.PickerSlash, "")
	foundSkillDesc := false
	for _, it := range slashItems {
		if it.Label == "/custom-skill" && it.Detail == "Run custom checks" {
			foundSkillDesc = true
		}
	}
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
	botCB := sh.chatActionsFor(botSess, "").(*chatui.CallbackActions)
	if botCB.OnSplitRight != nil || botCB.OnContinueInTerminal != nil {
		t.Fatal("bot session must not wire OnSplitRight or OnContinueInTerminal")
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
