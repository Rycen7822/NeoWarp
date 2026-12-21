package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

func setupBridgeTestServer(t *testing.T) (*ipc.Server, *sync.Mutex, *[]map[string]any) {
	t.Helper()
	var notifyMu sync.Mutex
	var notifications []map[string]any

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-bridge-test"})
	srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		if _, err := srv.RegisterDesktop(ctx, p.HostID, p.Capabilities); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "host_id": p.HostID, "capabilities": p.Capabilities}, nil
	})
	srv.Register(rpcv1.MethodDesktopUnregister, func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "unregistered": srv.UnregisterDesktop(ctx)}, nil
	})
	srv.Register(rpcv1.MethodEventNotify, func(_ context.Context, raw json.RawMessage) (any, error) {
		var ev map[string]any
		_ = json.Unmarshal(raw, &ev)
		notifyMu.Lock()
		notifications = append(notifications, ev)
		notifyMu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	t.Cleanup(func() { srv.CloseConnections() })
	return srv, &notifyMu, &notifications
}

func callDesktopWithUI(
	t *testing.T,
	tt *ui.Tester,
	srv *ipc.Server,
	ctx context.Context,
	method string,
	params any,
	out any,
) error {
	t.Helper()
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.CallDesktop(ctx, method, params, out)
	}()
	for {
		tt.Frame()
		select {
		case err := <-errCh:
			tt.Frame()
			return err
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestDesktopBridgeEndToEndAndZeroGhostTimeout(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()
	sampleFile := filepath.Join(wsDir, "hello.txt")
	if err := os.WriteFile(sampleFile, []byte("line 1\nline 2\nline 3\n"), 0o600); err != nil {
		t.Fatalf("write sample file: %v", err)
	}

	srv, notifyMu, notifications := setupBridgeTestServer(t)

	var dialCount atomic.Int32
	st := config.DefaultSettings()
	st.AgentSelfControlPluginEnabled = false
	st.BotsEnabled = false

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			dialCount.Add(1)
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
	assertReactiveClean(t, tt)

	diag := sh.ADEDiagnostics()
	if !diag.BasicModeClean {
		t.Fatalf("fresh Shell must have BasicModeClean=true, got %+v", diag)
	}
	if sh.ToastHost().HasActiveTimer() {
		t.Fatal("fresh Shell ToastHost must have zero idle timers")
	}

	time.Sleep(40 * time.Millisecond)
	if err := ipc.SignalUIWake(dataDir); err != nil {
		t.Fatalf("SignalUIWake (disabled): %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if dialCount.Load() != 0 || srv.HasDesktop() {
		t.Fatalf("wake must not dial when disabled: dials=%d hasDesktop=%v", dialCount.Load(), srv.HasDesktop())
	}
	if !sh.ADEDiagnostics().BasicModeClean {
		t.Fatal("BasicModeClean must remain true after ignored wake")
	}

	sh.mu.Lock()
	sh.settings.AgentSelfControlPluginEnabled = true
	sh.mu.Unlock()
	if err := ipc.SignalUIWake(dataDir); err != nil {
		t.Fatalf("SignalUIWake (enabled): %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !srv.HasDesktop() {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if !srv.HasDesktop() {
		t.Fatalf("expected D1 wake to connect & register DesktopBridge (dials=%d)", dialCount.Load())
	}
	info, ok := srv.DesktopInfo()
	if !ok || info.HostID == "" || len(info.Capabilities) == 0 {
		t.Fatalf("unexpected DesktopInfo: ok=%v info=%+v", ok, info)
	}

	ctx := context.Background()
	initialTabID := sh.Workspace().ActiveTabID()

	var fileReceipt control.UIActionReceipt
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, control.UIActionRequest{
		Kind:         control.UIActionFileOpen,
		WorktreeRoot: wsDir,
		Path:         "hello.txt",
		Line:         2,
		Focus:        false,
	}, &fileReceipt); err != nil {
		t.Fatalf("file.open failed: %v", err)
	}
	if fileReceipt.Focused {
		t.Fatal("file.open with focus=false must report Focused=false")
	}
	if len(fileReceipt.Opened) != 1 || filepath.Base(fileReceipt.Opened[0]) != "hello.txt" {
		t.Fatalf("unexpected file.open receipt: %+v", fileReceipt)
	}
	if sh.Mode() != ModeTerminal {
		t.Fatalf("background file.open must not switch ModeTerminal, got %q", sh.Mode())
	}

	var listRes struct {
		Panes        []desktopTerminalPaneInfo `json:"panes"`
		ActivePaneID string                    `json:"active_pane_id"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op": "terminal.list",
	}, &listRes); err != nil {
		t.Fatalf("terminal.list failed: %v", err)
	}
	if len(listRes.Panes) != 1 || listRes.ActivePaneID == "" {
		t.Fatalf("unexpected initial terminal.list: %+v", listRes)
	}
	paneID := listRes.ActivePaneID

	term := sh.Workspace().TerminalForPane(paneID)
	if term == nil {
		t.Fatal("expected live terminal for initial pane")
	}
	term.Feed([]byte("alpha-line\r\nbeta-ready\r\n"))

	var readRes struct {
		PaneID string `json:"pane_id"`
		Text   string `json:"text"`
		Lines  int    `json:"lines"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.read",
		"args": map[string]any{"pane_id": paneID, "lines": 10},
	}, &readRes); err != nil {
		t.Fatalf("terminal.read failed: %v", err)
	}
	if !strings.Contains(readRes.Text, "beta-ready") {
		t.Fatalf("terminal.read text missing expected VT output: %q", readRes.Text)
	}

	var waitRes struct {
		Matched bool `json:"matched"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.wait",
		"args": map[string]any{"pane_id": paneID, "pattern": "beta-ready", "timeout_ms": 500},
	}, &waitRes); err != nil || !waitRes.Matched {
		t.Fatalf("terminal.wait failed: matched=%v err=%v", waitRes.Matched, err)
	}

	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.send",
		"args": map[string]any{"pane_id": paneID, "input": ""},
	}, nil); err == nil {
		t.Fatal("expected empty terminal.send input to fail")
	}

	var splitRes struct {
		PaneID  string `json:"pane_id"`
		Focused bool   `json:"focused"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.split",
		"args": map[string]any{"pane_id": paneID, "direction": "horizontal", "focus": false},
	}, &splitRes); err != nil {
		t.Fatalf("terminal.split failed: %v", err)
	}
	if splitRes.PaneID == "" || splitRes.PaneID == paneID || splitRes.Focused {
		t.Fatalf("unexpected background split result: %+v", splitRes)
	}
	if sh.Workspace().ActivePaneID() != paneID || sh.Workspace().ActiveTabID() != initialTabID {
		t.Fatalf("background terminal.split stole focus: activePane=%q activeTab=%q",
			sh.Workspace().ActivePaneID(), sh.Workspace().ActiveTabID())
	}

	var toastRes struct {
		ToastID string `json:"toast_id"`
		Visible int    `json:"visible"`
		Focused bool   `json:"focused"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
		"op": "ui.toast",
		"params": map[string]any{
			"title":   "Agent Ready",
			"message": "Background build finished",
			"level":   "success",
		},
	}, &toastRes); err != nil {
		t.Fatalf("ui.toast failed: %v", err)
	}
	if toastRes.ToastID == "" || toastRes.Visible != 1 || toastRes.Focused {
		t.Fatalf("unexpected ui.toast result: %+v", toastRes)
	}
	assertReactiveClean(t, tt)
	if !tt.HasText("Agent Ready") || !tt.HasText("Background build finished") {
		t.Fatal("expected rendered toast in Shell view")
	}

	var statusRes1, statusRes2 struct {
		Changed bool `json:"changed"`
		Deduped bool `json:"deduped"`
	}
	statusPayload := map[string]any{
		"op": "ui.status.set",
		"params": map[string]any{
			"workspace_id": "ws-1",
			"key":          "agent",
			"label":        "Running tests",
			"tone":         "info",
			"priority":     5,
		},
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopStatusUpdate, statusPayload, &statusRes1); err != nil {
		t.Fatalf("ui.status.set (1) failed: %v", err)
	}
	if !statusRes1.Changed || statusRes1.Deduped {
		t.Fatalf("first ui.status.set expected changed=true deduped=false, got %+v", statusRes1)
	}
	revAfterFirst := sh.StatusPills().Rev().Peek()

	if err := srv.CallDesktop(ctx, rpcv1.MethodDesktopStatusUpdate, statusPayload, &statusRes2); err != nil {
		t.Fatalf("ui.status.set (2) failed: %v", err)
	}
	if statusRes2.Changed || !statusRes2.Deduped {
		t.Fatalf("identical ui.status.set expected changed=false deduped=true, got %+v", statusRes2)
	}
	if sh.StatusPills().Rev().Peek() != revAfterFirst {
		t.Fatal("identical ui.status.set must not trigger redraw/rev bump")
	}
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Running tests") {
		t.Fatal("expected status pill rendered in Shell view")
	}

	mdSpec1, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "# Hello v1"})
	var openViewRes struct {
		ViewID   string `json:"view_id"`
		Revision uint64 `json:"revision"`
		Active   bool   `json:"active"`
		Focused  bool   `json:"focused"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewOpen,
		"params": map[string]any{
			"view_id": "v-bridge",
			"kind":    "markdown",
			"title":   "Agent Plan",
			"spec":    json.RawMessage(mdSpec1),
		},
	}, &openViewRes); err != nil {
		t.Fatalf("view.open failed: %v", err)
	}
	if openViewRes.ViewID != "v-bridge" || openViewRes.Revision != 1 || !openViewRes.Active || openViewRes.Focused {
		t.Fatalf("unexpected view.open result: %+v", openViewRes)
	}
	if sh.Mode() != ModeTerminal {
		t.Fatalf("background view.open must not steal focus, mode=%q", sh.Mode())
	}

	mdSpec2, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "# Hello v2"})
	var patchViewRes struct {
		Revision uint64 `json:"revision"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewPatch,
		"params": map[string]any{
			"view_id":       "v-bridge",
			"base_revision": 1,
			"patch":         json.RawMessage(mdSpec2),
		},
	}, &patchViewRes); err != nil {
		t.Fatalf("view.patch failed: %v", err)
	}
	if patchViewRes.Revision != 2 {
		t.Fatalf("view.patch revision = %d, want 2", patchViewRes.Revision)
	}

	sh.ADE().DeclarativeHost().Controller().TriggerAction("approve-step", map[string]any{"step": 1})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		notifyMu.Lock()
		n := len(*notifications)
		notifyMu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	notifyMu.Lock()
	if len(*notifications) == 0 {
		notifyMu.Unlock()
		t.Fatal("expected user-triggered view action to relay event.notify to neowarpd")
	}
	ev0 := (*notifications)[0]
	notifyMu.Unlock()
	if ev0["source"] != "desktop" || ev0["event_type"] != rpcv1.MethodViewAction {
		t.Fatalf("unexpected relayed event.notify payload: %+v", ev0)
	}

	beforeToasts := len(sh.ToastHost().Visible())
	sh.DesktopBridge().SetUITimeout(40 * time.Millisecond)
	shortCtx, shortCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer shortCancel()

	timeoutErr := srv.CallDesktop(shortCtx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
		"op": "ui.toast",
		"params": map[string]any{
			"title":   "Ghost Toast",
			"message": "Must never appear after timeout",
		},
	}, nil)
	if timeoutErr == nil {
		t.Fatal("expected timeout error when UI thread is stalled")
	}
	var rpcErr *rpcv1.Error
	if !errors.As(timeoutErr, &rpcErr) || rpcErr.Code != rpcv1.CodeTimeout {
		t.Fatalf("expected rpcv1.CodeTimeout, got %v", timeoutErr)
	}

	tt.Frame()
	tt.Frame()
	if got := len(sh.ToastHost().Visible()); got != beforeToasts {
		t.Fatalf("ghost side effect detected: toast count changed %d -> %d", beforeToasts, got)
	}
	if tt.HasText("Ghost Toast") {
		t.Fatal("ghost toast must never render after bounded UI hop timeout")
	}

	sh.DesktopBridge().SetUITimeout(defaultBridgeUITimeout)

	var bgTab control.UIActionReceipt
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind":     "tab.create",
		"tab_kind": "terminal",
		"title":    "BG Shell",
		"focus":    false,
	}, &bgTab); err != nil {
		t.Fatalf("tab.create background failed: %v", err)
	}
	if bgTab.TabID == "" || bgTab.TabID == initialTabID || bgTab.Focused {
		t.Fatalf("unexpected background tab.create receipt: %+v", bgTab)
	}
	if sh.Workspace().ActiveTabID() != initialTabID {
		t.Fatalf("background tab.create stole active tab: got %q want %q", sh.Workspace().ActiveTabID(), initialTabID)
	}

	var tabList struct {
		Tabs        []desktopTabInfo `json:"tabs"`
		ActiveTabID string           `json:"active_tab_id"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind": "tab.list",
	}, &tabList); err != nil || len(tabList.Tabs) < 2 {
		t.Fatalf("tab.list failed: tabs=%d err=%v", len(tabList.Tabs), err)
	}

	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind":   "tab.focus",
		"tab_id": bgTab.TabID,
	}, nil); err != nil || sh.Workspace().ActiveTabID() != bgTab.TabID {
		t.Fatalf("tab.focus failed: active=%q want %q err=%v", sh.Workspace().ActiveTabID(), bgTab.TabID, err)
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind":   "tab.close",
		"tab_id": bgTab.TabID,
	}, nil); err != nil {
		t.Fatalf("tab.close failed: %v", err)
	}

	var progRes1, progRes2 struct {
		Changed bool `json:"changed"`
		Deduped bool `json:"deduped"`
	}
	progPayload := map[string]any{
		"op": "ui.progress.set",
		"params": map[string]any{
			"workspace_id": "ws-1",
			"key":          "agent",
			"value":        0.5,
			"label":        "Indexing",
		},
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopStatusUpdate, progPayload, &progRes1); err != nil || !progRes1.Changed {
		t.Fatalf("ui.progress.set (1) failed: res=%+v err=%v", progRes1, err)
	}
	if err := srv.CallDesktop(ctx, rpcv1.MethodDesktopStatusUpdate, progPayload, &progRes2); err != nil || !progRes2.Deduped {
		t.Fatalf("ui.progress.set (2) dedupe failed: res=%+v err=%v", progRes2, err)
	}

	var snapRes struct {
		Active   bool   `json:"active"`
		Revision uint64 `json:"revision"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op":     rpcv1.MethodViewSnapshot,
		"params": map[string]any{"view_id": "v-bridge"},
	}, &snapRes); err != nil || !snapRes.Active || snapRes.Revision != 2 {
		t.Fatalf("view.snapshot failed: res=%+v err=%v", snapRes, err)
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op":     rpcv1.MethodViewClose,
		"params": map[string]any{"view_id": "v-bridge"},
	}, nil); err != nil || sh.ADE().DeclarativeHost().Active() {
		t.Fatalf("view.close failed: active=%v err=%v", sh.ADE().DeclarativeHost().Active(), err)
	}

	srv.CloseConnections()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sh.DesktopBridge().Registered() {
		time.Sleep(10 * time.Millisecond)
	}
	if sh.DesktopBridge().Registered() {
		t.Fatal("expected server disconnect to clear DesktopBridge.Registered()")
	}
}

func TestBotChatInlineDeclarativeViewExpandAndRegularChatOptOut(t *testing.T) {
	loadGhosttyForTest(t)

	srv, _, _ := setupBridgeTestServer(t)
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	st := config.DefaultSettings()
	st.BotsEnabled = true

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

	tt := ui.NewTester(sh.View, 1440, 860)
	defer tt.Close()
	tt.Frame()

	for _, item := range sh.commandItems() {
		if item.ID == "ade.views" {
			t.Fatal("command palette must not expose standalone right-hand ade.views entry")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ipc.SignalUIWake(dataDir); err != nil {
		t.Fatalf("SignalUIWake: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !srv.HasDesktop() {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if !srv.HasDesktop() {
		t.Fatal("DesktopBridge did not register")
	}

	regTabID := sh.OpenChatTab("Regular Chat")
	regSessID := strings.TrimPrefix(regTabID, chatTabPrefix)
	regSess := sh.ADE().ChatSession(regSessID)
	if regSess == nil || regSess.EnableOpenUI {
		t.Fatalf("regular chat must remain opt-out of generative UI, sess=%+v", regSess)
	}

	botTabID := sh.OpenBotChatTab("atlas", "main", "Atlas", true)
	botSessID := strings.TrimPrefix(botTabID, chatTabPrefix)
	botSess := sh.ADE().ChatSession(botSessID)
	if botSess == nil || !botSess.EnableOpenUI {
		t.Fatalf("bot chat must enable generative UI, sess=%+v", botSess)
	}
	tt.Frame()

	spec1, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "## Inline Report v1\n\nBot analysis output."})
	var openBot struct {
		ViewID    string `json:"view_id"`
		Revision  uint64 `json:"revision"`
		Inline    bool   `json:"inline"`
		Focused   bool   `json:"focused"`
		SessionID string `json:"session_id"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewOpen,
		"params": map[string]any{
			"view_id":    "v-inline-1",
			"session_id": botSessID,
			"kind":       "markdown",
			"title":      "Atlas Report",
			"spec":       json.RawMessage(spec1),
			"focus":      true,
		},
	}, &openBot); err != nil {
		t.Fatalf("bot view.open failed: %v", err)
	}
	if !openBot.Inline || openBot.SessionID != botSessID || openBot.Revision != 1 || !openBot.Focused {
		t.Fatalf("expected inline bot attachment, got %+v", openBot)
	}
	if sh.Mode() == ModeSplit && sh.inspector.Peek() == PaneDeclarative {
		t.Fatal("view.open must render inline inside Bot chat, not open right-hand PaneDeclarative")
	}
	tt.Frame()
	if !tt.HasText("Atlas Report") || !tt.HasText("Bot analysis output.") {
		t.Fatal("expected inline declarative view title and body rendered inside Bot chat stream")
	}

	spec2, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "## Inline Report v2\n\nUpdated inline body."})
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewPatch,
		"params": map[string]any{
			"view_id":       "v-inline-1",
			"base_revision": 1,
			"patch":         json.RawMessage(spec2),
		},
	}, nil); err != nil {
		t.Fatalf("bot view.patch failed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Updated inline body.") {
		t.Fatal("expected patched inline declarative content to update inside Bot chat")
	}

	var openReg struct {
		Inline bool `json:"inline"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewOpen,
		"params": map[string]any{
			"view_id":    "v-reg-blocked",
			"session_id": regSessID,
			"kind":       "markdown",
			"title":      "Should Not Attach",
			"spec":       json.RawMessage(spec1),
		},
	}, &openReg); err != nil {
		t.Fatalf("regular chat view.open dispatch failed: %v", err)
	}
	if openReg.Inline || len(regSess.Rows.Peek()) != 0 {
		t.Fatalf("regular chat must never receive inline declarative cards: inline=%v rows=%d", openReg.Inline, len(regSess.Rows.Peek()))
	}

	if err := tt.Click("Expand to side panel"); err != nil {
		t.Fatalf("clicking inline Expand button failed: %v", err)
	}
	tt.Frame()
	if sh.Mode() != ModeSplit || sh.inspector.Peek() != PaneDeclarative {
		t.Fatalf("explicit Expand click must open PaneDeclarative, got mode=%q pane=%q", sh.Mode(), sh.inspector.Peek())
	}

	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op":     rpcv1.MethodViewClose,
		"params": map[string]any{"view_id": "v-inline-1"},
	}, nil); err != nil {
		t.Fatalf("view.close v-inline-1 failed: %v", err)
	}
	tt.Frame()
	assertReactiveClean(t, tt)
}
