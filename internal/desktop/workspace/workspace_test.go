package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

type testPipeConn struct {
	mu      sync.Mutex
	written bytes.Buffer
	closed  chan struct{}
}

func newTestPipeConn() *testPipeConn {
	return &testPipeConn{closed: make(chan struct{})}
}

func (p *testPipeConn) Read([]byte) (int, error) {
	<-p.closed
	return 0, io.EOF
}

func (p *testPipeConn) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written.Write(b)
}

func (p *testPipeConn) Close() error {
	select {
	case <-p.closed:
	default:
		close(p.closed)
	}
	return nil
}

func pipeConnFactory(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
	return newTestPipeConn(), nil
}

func loadGhostty(t *testing.T) {
	t.Helper()
	if err := mygoterm.Load(); err != nil {
		t.Fatalf("terminal.Load failed (set MYGO_GHOSTTY_VT): %v", err)
	}
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func TestWorkspaceDefaultBudgetsAndPaletteTokens(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	pal := DefaultPalette()
	if pal.InactivePaneOverlay.Hex() != "#CCCCCC19" {
		t.Fatalf("InactivePaneOverlay = %s, want #CCCCCC19", pal.InactivePaneOverlay.Hex())
	}
	if pal.SplitPaneBorder.Hex() != "#CCCCCC26" {
		t.Fatalf("SplitPaneBorder = %s, want #CCCCCC26", pal.SplitPaneBorder.Hex())
	}
	if pal.StatusGreen.Hex() != "#1CA05A" || pal.StatusError.Hex() != "#BC362A" {
		t.Fatalf("status colors mismatch: green=%s error=%s", pal.StatusGreen.Hex(), pal.StatusError.Hex())
	}

	uiTh := BuildWorkspaceUITheme(pal)
	if uiTh.Border != ToStyleColor(pal.SplitPaneBorder) {
		t.Fatalf("workspace UI border = %+v, want SplitPaneBorder %+v", uiTh.Border, ToStyleColor(pal.SplitPaneBorder))
	}

	// Verify PromptIndicatorColor across all OSC 133 states.
	if c := PromptIndicatorColor(pal, session.PanePromptState{}); c.A != 0 {
		t.Fatalf("unknown phase indicator should be transparent, got %s", c.Hex())
	}
	if c := PromptIndicatorColor(pal, session.PanePromptState{Phase: session.PromptPhaseRunning}); c != pal.Raw.Accent {
		t.Fatalf("running phase indicator = %s, want Accent %s", c.Hex(), pal.Raw.Accent.Hex())
	}
	okCode, errCode := 0, 1
	if c := PromptIndicatorColor(pal, session.PanePromptState{
		Phase:        session.PromptPhaseFinished,
		LastExitCode: &okCode,
	}); c != pal.StatusGreen {
		t.Fatalf("exit 0 indicator = %s, want StatusGreen %s", c.Hex(), pal.StatusGreen.Hex())
	}
	if c := PromptIndicatorColor(pal, session.PanePromptState{
		Phase:        session.PromptPhaseFinished,
		LastExitCode: &errCode,
	}); c != pal.StatusError {
		t.Fatalf("exit 1 indicator = %s, want StatusError %s", c.Hex(), pal.StatusError.Hex())
	}
	if c := PromptIndicatorColor(pal, session.PanePromptState{Phase: session.PromptPhasePrompt}); c != pal.Outline {
		t.Fatalf("initial prompt indicator = %s, want Outline %s", c.Hex(), pal.Outline.Hex())
	}

	// Verify native terminal inherits ADE §4.1 limits (4 MiB scrollback, ImageLimit -1, 1 MiB input queue).
	ws := New(Config{ConnFactory: pipeConnFactory})
	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	term := ws.TerminalForPane(tab.ActivePaneID)
	if term == nil {
		t.Fatal("active terminal is nil")
	}
	diag := term.Diagnostics()
	if diag.ScrollbackLimit != 4<<20 {
		t.Fatalf("ScrollbackLimit = %d, want 4 MiB", diag.ScrollbackLimit)
	}
	if diag.ImageLimit != -1 {
		t.Fatalf("ImageLimit = %d, want -1", diag.ImageLimit)
	}
	if diag.InputQueueLimit != 1<<20 {
		t.Fatalf("InputQueueLimit = %d, want 1 MiB", diag.InputQueueLimit)
	}
	if diag.QueryQueueLimit != 64<<10 {
		t.Fatalf("QueryQueueLimit = %d, want 64 KiB", diag.QueryQueueLimit)
	}

	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	if diagAfter := term.Diagnostics(); diagAfter.ActiveNativeHandles != 0 || !diagAfter.Closed {
		t.Fatalf("handles remained after Close: %+v", diagAfter)
	}
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handles leaked: before=%+v after=%+v", base, after)
	}
}

func TestWorkspaceDormantRestoreZeroTerminalCreation(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	ws := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	layouts := []config.TabLayout{
		{Title: "Shell 1", Host: "local", Shell: "pwsh", CWD: `D:\dev\one`},
		{Title: "WSL", Host: "wsl", WSLDistro: "Ubuntu-24.04", Shell: "zsh", CWD: "/home/dev"},
		{Title: "Shell 3", Host: "local", Shell: "cmd", CWD: `D:\dev\three`},
	}

	tabs, err := ws.RestoreTabs(layouts)
	if err != nil {
		t.Fatalf("RestoreTabs: %v", err)
	}
	if len(tabs) != 3 {
		t.Fatalf("restored len = %d, want 3", len(tabs))
	}
	// ZERO terminal.New calls and ZERO native handles allocated for dormant tabs.
	if ws.CreatedTerminalCount() != 0 {
		t.Fatalf("CreatedTerminalCount = %d after RestoreTabs, want 0", ws.CreatedTerminalCount())
	}
	if got := mygoterm.NativeHandleStats(); got != base {
		t.Fatalf("native handles allocated for dormant tabs: before=%+v after=%+v", base, got)
	}
	if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
		t.Fatalf("budget reserved for dormant tabs: %+v", snap)
	}

	// Render workspace while no tab is active yet -> clean empty surface.
	tt := ui.NewTester(ws.View, 800, 480)
	defer tt.Close()
	tt.Frame()
	if ws.CreatedTerminalCount() != 0 {
		t.Fatalf("View triggered eager terminal creation: %d", ws.CreatedTerminalCount())
	}

	// Activating tab 1 creates ONLY 1 native terminal; tabs 0 and 2 remain dormant.
	if err := ws.SelectTab(tabs[1].ID); err != nil {
		t.Fatalf("SelectTab(1): %v", err)
	}
	tt.Frame()
	if ws.CreatedTerminalCount() != 1 {
		t.Fatalf("CreatedTerminalCount = %d after activating 1 tab, want 1", ws.CreatedTerminalCount())
	}
	if !ws.Manager().IsTabDormant(tabs[0].ID) || !ws.Manager().IsTabDormant(tabs[2].ID) {
		t.Fatal("background tabs should still be dormant")
	}
	if ws.ActiveTerminal() == nil {
		t.Fatal("ActiveTerminal is nil after activating tab 1")
	}

	assertReactiveClean(t, tt)
	if err := ws.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	tt.Frame()
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak after dormant restore test: before=%+v after=%+v", base, after)
	}
}

func TestWorkspaceSplitRenderDimmingFocusAndOSC133(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	ws := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  `D:\dev\repo`,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID

	tt := ui.NewTester(ws.View, 960, 600)
	defer tt.Close()
	tt.Frame()

	// Horizontal split: p1 (left) | p2 (right).
	tab, err = ws.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane horizontal: %v", err)
	}
	p2 := tab.ActivePaneID
	splitNodeID := tab.Root.ID
	tt.Frame()

	// Vertical split on p2: p2 (top) / p3 (bottom).
	tab, err = ws.SplitPane(context.Background(), p2, terminal.SplitVertical, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane vertical: %v", err)
	}
	p3 := tab.ActivePaneID
	tt.Frame()

	// Verify ratio clamping via Workspace.ResizeSplit (0.1..0.9).
	if err := ws.ResizeSplit(splitNodeID, 0.02); err != nil {
		t.Fatalf("ResizeSplit low: %v", err)
	}
	tt.Frame()
	if curTab, _ := ws.Manager().Tab(tab.ID); curTab.Root.Ratio != session.MinSplitRatio {
		t.Fatalf("low ratio = %v, want %v", curTab.Root.Ratio, session.MinSplitRatio)
	}
	if err := ws.ResizeSplit(splitNodeID, 0.98); err != nil {
		t.Fatalf("ResizeSplit high: %v", err)
	}
	tt.Frame()
	if curTab, _ := ws.Manager().Tab(tab.ID); curTab.Root.Ratio != session.MaxSplitRatio {
		t.Fatalf("high ratio = %v, want %v", curTab.Root.Ratio, session.MaxSplitRatio)
	}
	if err := ws.ResizeSplit(splitNodeID, 0.5); err != nil {
		t.Fatalf("ResizeSplit 0.5: %v", err)
	}
	tt.Frame()

	// Verify active vs inactive pane focus states (dimming applies to p1 and p2 while p3 is active).
	if !ws.SessionForPane(p3).Focused() || ws.SessionForPane(p1).Focused() || ws.SessionForPane(p2).Focused() {
		t.Fatal("expected only p3 focused before navigation")
	}

	// Focus navigation: Up -> p2, Left -> p1.
	if got, err := ws.FocusDirection(session.FocusUp); err != nil || got != p2 {
		t.Fatalf("FocusUp = (%q, %v), want %q", got, err, p2)
	}
	tt.Frame()
	if got, err := ws.FocusDirection(session.FocusLeft); err != nil || got != p1 {
		t.Fatalf("FocusLeft = (%q, %v), want %q", got, err, p1)
	}
	tt.Frame()

	// Feed OSC 133 lifecycle events to p1 and verify prompt state + overlay repaint.
	ws.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	tt.Frame()
	if ps, ok := ws.PanePromptState(p1); !ok || ps.Phase != session.PromptPhaseRunning {
		t.Fatalf("p1 prompt state = (%+v, %v), want running", ps, ok)
	}
	failCode := 2
	ws.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &failCode})
	tt.Frame()
	if ps, _ := ws.PanePromptState(p1); ps.LastExitCode == nil || *ps.LastExitCode != 2 {
		t.Fatalf("p1 last exit code = %+v, want 2", ps.LastExitCode)
	}
	ws.SetShowPromptIndicator(false)
	tt.Frame()
	ws.SetShowPromptIndicator(true)
	tt.Frame()

	// Closing p3 frees its native handles + 4 MiB budget and promotes p2.
	term3 := ws.TerminalForPane(p3)
	if err := ws.ClosePane(p3); err != nil {
		t.Fatalf("ClosePane(p3): %v", err)
	}
	tt.Frame()
	if d3 := term3.Diagnostics(); d3.ActiveNativeHandles != 0 || !d3.Closed {
		t.Fatalf("closed split pane p3 leaked handles: %+v", d3)
	}
	if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 2 || snap.ReservedScrollback != 8<<20 {
		t.Fatalf("budget after ClosePane(p3) = %+v, want 2 sessions / 8 MiB", snap)
	}

	assertReactiveClean(t, tt)
	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	tt.Frame()
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak after split test: before=%+v after=%+v", base, after)
	}
}

func TestWorkspace64MiBGlobalCapHiddenDetachAndUndoClose(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	ws := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tt := ui.NewTester(ws.View, 640, 360)
	defer tt.Close()

	// Open 16 tabs * 4 MiB = 64 MiB global scrollback cap.
	var tabIDs []string
	var firstTerm *mygoterm.Terminal
	for i := range 16 {
		tab, err := ws.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
			CWD:  fmt.Sprintf(`D:\dev\tab-%02d`, i),
		}, fmt.Sprintf("tab-%02d", i))
		if err != nil {
			t.Fatalf("OpenTab %d: %v", i, err)
		}
		tabIDs = append(tabIDs, tab.ID)
		if i == 0 {
			firstTerm = ws.TerminalForPane(tab.ActivePaneID)
			tt.Frame()
			// Allocate key encoder on tab 0 while visible.
			if err := tt.Focus("Terminal"); err == nil {
				tt.Key(0, ui.KeyEnter)
			}
		}
	}
	tt.Frame()

	// Hidden tab 0 must have been detached immediately when tab 1 opened.
	if d0 := firstTerm.Diagnostics(); d0.ViewAttached || d0.ActiveKeyEncoders != 0 {
		t.Fatalf("hidden tab 0 was not detached: %+v", d0)
	}

	if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 16 || snap.ReservedScrollback != 64<<20 {
		t.Fatalf("saturated budget = %+v, want 16 / 64 MiB", snap)
	}

	// 17th tab must reject cleanly with ErrBudgetExceeded.
	if _, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); !errors.Is(err, terminal.ErrBudgetExceeded) {
		t.Fatalf("17th OpenTab err = %v, want ErrBudgetExceeded", err)
	}

	// Closing tab 15 frees 4 MiB so UndoCloseTab can immediately restore it!
	lastTab, _ := ws.Manager().Tab(tabIDs[15])
	lastTerm := ws.TerminalForPane(lastTab.ActivePaneID)
	if err := ws.CloseTab(tabIDs[15]); err != nil {
		t.Fatalf("CloseTab(15): %v", err)
	}
	tt.Frame()
	if dLast := lastTerm.Diagnostics(); dLast.ActiveNativeHandles != 0 || !dLast.Closed {
		t.Fatalf("closed tab 15 retained native handles: %+v", dLast)
	}

	reopened, err := ws.UndoCloseTab(context.Background())
	if err != nil {
		t.Fatalf("UndoCloseTab: %v", err)
	}
	if reopened.Title != "tab-15" || reopened.CWD != `D:\dev\tab-15` {
		t.Fatalf("UndoCloseTab restored mismatch: %+v", reopened)
	}

	// Explicit DetachActiveTab detaches the active terminal view synchronously.
	activeTerm := ws.ActiveTerminal()
	tt.Frame()
	ws.DetachActiveTab()
	if activeTerm.Diagnostics().ViewAttached {
		t.Fatal("DetachActiveTab left ViewAttached == true")
	}

	assertReactiveClean(t, tt)
	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	tt.Frame()
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak: before=%+v after=%+v", base, after)
	}
}

type customTheme struct {
	pal   theme.DerivedPalette
	ruler theme.LayoutRuler
}

func (c customTheme) ID() string                                       { return "custom" }
func (c customTheme) Name() string                                     { return "Custom" }
func (c customTheme) IsLight() bool                                    { return c.pal.Raw.IsLight }
func (c customTheme) Palette() theme.DerivedPalette                    { return c.pal }
func (c customTheme) Ruler() theme.LayoutRuler                         { return c.ruler }
func (c customTheme) TextOn(_ theme.RGBA, _ theme.TextTier) theme.RGBA { return c.pal.TextMain }

func TestWorkspaceSetThemeUpdatesLiveTerminals(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	ws := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	if _, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	pal := DefaultPalette()
	pal.Raw.IsLight = true
	pal.Raw.Background = theme.RGB(0xFF, 0xFF, 0xFF)
	pal.Raw.Foreground = theme.RGB(0x11, 0x11, 0x11)
	ws.SetTheme(customTheme{pal: pal, ruler: theme.DefaultLayoutRuler()})

	if !ws.Palette().Raw.IsLight {
		t.Fatal("SetTheme did not update workspace palette")
	}
	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak: before=%+v after=%+v", base, after)
	}
}

type chunkPipeConn struct {
	ch     chan []byte
	closed chan struct{}
	once   sync.Once
}

func newChunkPipeConn() *chunkPipeConn {
	return &chunkPipeConn{
		ch:     make(chan []byte, 4),
		closed: make(chan struct{}),
	}
}

func (c *chunkPipeConn) Read(p []byte) (int, error) {
	select {
	case data := <-c.ch:
		return copy(p, data), nil
	case <-c.closed:
		return 0, io.EOF
	}
}

func (c *chunkPipeConn) Write(p []byte) (int, error) { return len(p), nil }

func (c *chunkPipeConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

type stubOSCParser struct {
	onParsed func()
}

func (p stubOSCParser) Feed(chunk []byte, hooks terminal.ShellIntegrationHooks) {
	if bytes.Contains(chunk, []byte("OSC7")) && hooks.OnOSC7 != nil {
		hooks.OnOSC7(terminal.OSC7Event{Path: "/srv/project"})
	}
	if bytes.Contains(chunk, []byte("OSC133D7")) && hooks.OnOSC133 != nil {
		code := 7
		hooks.OnOSC133(terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &code})
	}
	if p.onParsed != nil && bytes.Contains(chunk, []byte("OSC133D7")) {
		p.onParsed()
	}
}

func (stubOSCParser) Reset() {}

func TestWorkspaceClickInactiveSplitPaneAndOSCTee(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	conn1 := newChunkPipeConn()
	conn2 := newChunkPipeConn()
	oscDone := make(chan struct{})
	var oscDoneOnce sync.Once
	var n int
	ws := New(Config{
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			n++
			if n == 1 {
				return conn1, nil
			}
			return conn2, nil
		},
		OSCParserFactory: func() terminal.OSCStreamParser {
			return stubOSCParser{
				onParsed: func() {
					oscDoneOnce.Do(func() { close(oscDone) })
				},
			}
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID
	tab, err = ws.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := tab.ActivePaneID

	tt := ui.NewTester(ws.View, 800, 400)
	defer tt.Close()
	tt.Frame()

	// p2 (right half) is initially active; clicking inside p1 (left half) focuses p1.
	if cur, _ := ws.Manager().Tab(tab.ID); cur.ActivePaneID != p2 {
		t.Fatalf("expected p2 active initially, got %q", cur.ActivePaneID)
	}
	tt.Press(ui.Point{X: 100, Y: 100}, 0)
	tt.Release(ui.Point{X: 100, Y: 100})
	tt.Frame()
	if cur, _ := ws.Manager().Tab(tab.ID); cur.ActivePaneID != p1 {
		t.Fatalf("clicking inactive left pane did not focus p1: got %q", cur.ActivePaneID)
	}

	// Stream OSC 7 and OSC 133;D;7 from background reader goroutine and synchronize
	// deterministically on parser completion before pumping the UI frame.
	conn1.ch <- []byte("OSC7+OSC133D7\r\n")
	select {
	case <-oscDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for oscTeeConn to parse OSC 7 + OSC 133;D;7")
	}
	tt.Frame()

	ps, ok := ws.PanePromptState(p1)
	if !ok || ps.CWD != "/srv/project" || ps.LastExitCode == nil || *ps.LastExitCode != 7 {
		t.Fatalf("OSC tee did not propagate CWD/exit code: %+v", ps)
	}

	assertReactiveClean(t, tt)
	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	tt.Frame()
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak: before=%+v after=%+v", base, after)
	}
}
