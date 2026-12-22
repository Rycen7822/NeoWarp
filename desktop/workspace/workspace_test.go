package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/shell"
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

func (p *testPipeConn) writtenString() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written.String()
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
	if ws.CreatedTerminalCount() != 0 {
		t.Fatalf("CreatedTerminalCount = %d after RestoreTabs, want 0", ws.CreatedTerminalCount())
	}
	if got := mygoterm.NativeHandleStats(); got != base {
		t.Fatalf("native handles allocated for dormant tabs: before=%+v after=%+v", base, got)
	}
	if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
		t.Fatalf("budget reserved for dormant tabs: %+v", snap)
	}

	tt := ui.NewTester(ws.View, 800, 480)
	defer tt.Close()
	tt.Frame()
	if ws.CreatedTerminalCount() != 0 {
		t.Fatalf("View triggered eager terminal creation: %d", ws.CreatedTerminalCount())
	}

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

	tab, err = ws.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane horizontal: %v", err)
	}
	p2 := tab.ActivePaneID
	splitNodeID := tab.Root.ID
	tt.Frame()

	tab, err = ws.SplitPane(context.Background(), p2, terminal.SplitVertical, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane vertical: %v", err)
	}
	p3 := tab.ActivePaneID
	tt.Frame()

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

	if !ws.SessionForPane(p3).Focused() || ws.SessionForPane(p1).Focused() || ws.SessionForPane(p2).Focused() {
		t.Fatal("expected only p3 focused before navigation")
	}

	if got, err := ws.FocusDirection(session.FocusUp); err != nil || got != p2 {
		t.Fatalf("FocusUp = (%q, %v), want %q", got, err, p2)
	}
	tt.Frame()
	if got, err := ws.FocusDirection(session.FocusLeft); err != nil || got != p1 {
		t.Fatalf("FocusLeft = (%q, %v), want %q", got, err, p1)
	}
	tt.Frame()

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

	bm := session.NewBudgetManager(terminal.BudgetConfig{
		PerTerminalScrollbackBytes: 4 << 20,
		GlobalScrollbackBytes:      64 << 20,
	})
	ws := New(Config{ConnFactory: pipeConnFactory, Budget: bm})
	defer func() { _ = ws.Close() }()

	tt := ui.NewTester(ws.View, 640, 360)
	defer tt.Close()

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
			if err := tt.Focus("Terminal"); err == nil {
				tt.Key(0, ui.KeyEnter)
			}
		}
	}
	tt.Frame()

	if d0 := firstTerm.Diagnostics(); d0.ViewAttached || d0.ActiveKeyEncoders != 0 {
		t.Fatalf("hidden tab 0 was not detached: %+v", d0)
	}

	if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 16 || snap.ReservedScrollback != 64<<20 {
		t.Fatalf("saturated budget = %+v, want 16 / 64 MiB", snap)
	}

	if _, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); !errors.Is(err, terminal.ErrBudgetExceeded) {
		t.Fatalf("17th OpenTab err = %v, want ErrBudgetExceeded", err)
	}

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

	if cur, _ := ws.Manager().Tab(tab.ID); cur.ActivePaneID != p2 {
		t.Fatalf("expected p2 active initially, got %q", cur.ActivePaneID)
	}
	tt.Press(ui.Point{X: 100, Y: 100}, 0)
	tt.Release(ui.Point{X: 100, Y: 100})
	tt.Frame()
	if cur, _ := ws.Manager().Tab(tab.ID); cur.ActivePaneID != p1 {
		t.Fatalf("clicking inactive left pane did not focus p1: got %q", cur.ActivePaneID)
	}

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

func TestWorkspaceDefault256MiBAndScrollback16MiBHonored(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	ws := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	if got := ws.Budget().Config().GlobalScrollbackBytes; got != 256<<20 {
		t.Fatalf("default GlobalScrollbackBytes = %d, want 256 MiB", got)
	}
	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		Budget: terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 16 << 20,
		},
	})
	if err != nil {
		t.Fatalf("OpenTab(16 MiB): %v", err)
	}
	sess := ws.SessionForPane(tab.ActivePaneID)
	if sess == nil {
		t.Fatal("expected active session for 16 MiB scrollback tab")
	}
	if sess.Spec().Budget.PerTerminalScrollbackBytes != 16<<20 {
		t.Fatalf("16 MiB scrollback setting was clamped: spec=%+v", sess.Spec().Budget)
	}
	ws.SetDefaultScrollbackBytes(16 << 20)
	restored, err := ws.RestoreTabs([]config.TabLayout{{Title: "Restored"}})
	if err != nil || len(restored) != 1 {
		t.Fatalf("RestoreTabs: (%v, %v)", restored, err)
	}
	if err := ws.SelectTab(restored[0].ID); err != nil {
		t.Fatalf("SelectTab(restored): %v", err)
	}
	rs := ws.SessionForPane(restored[0].ActivePaneID)
	if rs == nil || rs.Spec().Budget.PerTerminalScrollbackBytes != 16<<20 {
		t.Fatalf("restored tab scrollback = %v, want 16 MiB", rs)
	}
	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak: before=%+v after=%+v", base, after)
	}
}

func TestWorkspaceEvictionLowersAndRestoresScrollbackLimit(t *testing.T) {
	if err := mygoterm.Load(); err != nil {
		t.Skipf("libghostty-vt unavailable: %v", err)
	}
	var ws *Workspace
	bm := session.NewBudgetManager(
		terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 8 << 20,
			GlobalScrollbackBytes:      16 << 20,
		},
		session.WithMaxPerTerminalScrollback(16<<20),
		session.WithOverflowPolicy(session.OverflowEvictLRU),
		session.WithEvictionProtection(func(sid string) bool {
			return ws != nil && ws.mgr != nil && ws.mgr.IsSessionVisible(sid)
		}),
		session.WithEvictionHandler(func(sid string, _ int) {
			if ws != nil {
				ws.onScrollbackEvicted(sid)
			}
		}),
	)
	ws = New(Config{
		Budget:      bm,
		ConnFactory: pipeConnFactory,
	})
	defer func() { _ = ws.Close() }()

	t1, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatal(err)
	}
	t3, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatal(err)
	}
	s1 := ws.SessionForPane(t1.ActivePaneID)
	s2 := ws.SessionForPane(t2.ActivePaneID)
	s3 := ws.SessionForPane(t3.ActivePaneID)
	if s1.Diagnostics().ScrollbackLimit != 0 {
		t.Fatalf("evicted t1 ScrollbackLimit = %d, want 0", s1.Diagnostics().ScrollbackLimit)
	}
	if s2.Diagnostics().ScrollbackLimit != 8<<20 || s3.Diagnostics().ScrollbackLimit != 8<<20 {
		t.Fatalf("live limits t2=%d t3=%d, want 8 MiB", s2.Diagnostics().ScrollbackLimit, s3.Diagnostics().ScrollbackLimit)
	}
	if err := ws.SelectTab(t1.ID); err != nil {
		t.Fatal(err)
	}
	if s1.Diagnostics().ScrollbackLimit != 8<<20 {
		t.Fatalf("re-focused t1 ScrollbackLimit = %d, want 8 MiB", s1.Diagnostics().ScrollbackLimit)
	}
	if bm.Snapshot().ReservedScrollback > 16<<20 {
		t.Fatalf("global scrollback exceeded cap: %+v", bm.Snapshot())
	}
}

func TestMergeTerminalEnvStripsInternalEnvKeys(t *testing.T) {
	const key = "NEOWARP_TEST_INTERNAL_ONLY"
	t.Setenv(key, "1")
	MarkInternalEnv(key)
	for _, kv := range mergeTerminalEnv(nil) {
		if strings.HasPrefix(kv, key+"=") {
			t.Fatalf("internal env key %q leaked into child terminal env", key)
		}
	}
}

func TestMergeTerminalEnvScrubsHostSecrets(t *testing.T) {
	scrubbed := []string{
		"OAUTH_REFRESH_TOKEN",
		"CUSTOM_OAUTH_REFRESH_TOKEN",
		"NEOWARP_AUTH_TOKEN",
		"NEOWARP_MCP_TOKEN",
		"NEOWARP_INTERNAL_DEBUG",
		"MYGO_GPU",
		session.EnvIPCEndpoint,
		session.EnvTabID,
	}
	for _, k := range scrubbed {
		t.Setenv(k, "host-secret-"+k)
	}
	t.Setenv("NEOWARP_TEST_KEEP_HOST", "safe-value")
	t.Setenv("WSLENV", "USER_KEEP/u:OAUTH_REFRESH_TOKEN/u:NEOWARP_AUTH_TOKEN/u:"+session.EnvTabID+"/u")

	envMap := func(entries []string) map[string]string {
		m := make(map[string]string, len(entries))
		for _, kv := range entries {
			if k, v, ok := strings.Cut(kv, "="); ok {
				m[strings.ToUpper(k)] = v
			}
		}
		return m
	}

	got := envMap(mergeTerminalEnv(nil))
	for _, k := range scrubbed {
		if v, exists := got[strings.ToUpper(k)]; exists {
			t.Fatalf("host secret %q leaked into child terminal env with value %q", k, v)
		}
	}
	if got["NEOWARP_TEST_KEEP_HOST"] != "safe-value" {
		t.Fatalf("non-sensitive host var lost: got %q, want %q", got["NEOWARP_TEST_KEEP_HOST"], "safe-value")
	}
	if got["WSLENV"] != "USER_KEEP/u" {
		t.Fatalf("WSLENV = %q, want %q", got["WSLENV"], "USER_KEEP/u")
	}

	gotWithExtra := envMap(mergeTerminalEnv([]string{
		session.EnvIPCEndpoint + `=\\.\pipe\neowarp-live`,
		session.EnvTabID + "=tab-live",
	}))
	if gotWithExtra[session.EnvIPCEndpoint] != `\\.\pipe\neowarp-live` ||
		gotWithExtra[session.EnvTabID] != "tab-live" {
		t.Fatalf("sealed extra self-control env not preserved: endpoint=%q tab=%q",
			gotWithExtra[session.EnvIPCEndpoint], gotWithExtra[session.EnvTabID])
	}
	if _, leaked := gotWithExtra["OAUTH_REFRESH_TOKEN"]; leaked {
		t.Fatal("OAUTH_REFRESH_TOKEN leaked when merging extra env")
	}
}

func TestResolveForegroundPTYDirFallback(t *testing.T) {
	validDir := t.TempDir()
	if got := resolveForegroundPTYDir(validDir); got != validDir {
		t.Fatalf("resolveForegroundPTYDir(valid) = %q, want %q", got, validDir)
	}
	missing := filepath.Join(validDir, "does-not-exist")
	gotMissing := resolveForegroundPTYDir(missing)
	if info, err := os.Stat(gotMissing); err != nil || !info.IsDir() {
		t.Fatalf("resolveForegroundPTYDir(missing) = %q, want existing dir (err=%v)", gotMissing, err)
	}
	filePath := filepath.Join(validDir, "file.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gotFile := resolveForegroundPTYDir(filePath)
	if gotFile == filePath {
		t.Fatalf("resolveForegroundPTYDir(file) must not return regular file %q", filePath)
	}
	if info, err := os.Stat(gotFile); err != nil || !info.IsDir() {
		t.Fatalf("resolveForegroundPTYDir(file) = %q, want existing dir (err=%v)", gotFile, err)
	}

	t.Setenv("USERPROFILE", filePath)
	t.Setenv("HOME", filePath)
	gotBrokenHome := resolveForegroundPTYDir(missing)
	if gotBrokenHome == filePath {
		t.Fatalf("resolveForegroundPTYDir must reject non-dir UserHomeDir %q", filePath)
	}
	if info, err := os.Stat(gotBrokenHome); err != nil || !info.IsDir() {
		t.Fatalf("resolveForegroundPTYDir(broken home) = %q, want existing dir (err=%v)", gotBrokenHome, err)
	}
}

func TestWorkspacePaneCoverSuspendsRestoresAndCleansUp(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	var connsMu sync.Mutex
	conns := make([]*testPipeConn, 0, 2)
	ws := New(Config{
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			c := newTestPipeConn()
			connsMu.Lock()
			conns = append(conns, c)
			connsMu.Unlock()
			return c, nil
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  `D:\dev\repo`,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID
	origSess := ws.SessionForPane(p1)
	if origSess == nil || origSess.Terminal() == nil {
		t.Fatal("expected materialized terminal session for p1")
	}

	tt := ui.NewTester(ws.View, 800, 500)
	defer tt.Close()
	tt.Frame()

	if ws.HasPaneCover(p1) {
		t.Fatal("p1 should not have cover initially")
	}
	if ws.inputStateFor(p1).focusTerm == nil {
		t.Fatal("expected terminal view mounted before cover")
	}

	coverRenders := 0
	ws.SetPaneCover(p1, func() ui.Element {
		coverRenders++
		return ui.Text("Chat Cover Overlay").Label("ChatCoverNode")
	})
	tt.Frame()

	if !ws.HasPaneCover(p1) || coverRenders == 0 {
		t.Fatalf("expected active pane cover rendered: has=%v renders=%d", ws.HasPaneCover(p1), coverRenders)
	}
	if !tt.HasText("Chat Cover Overlay") {
		t.Fatalf("expected Chat Cover Overlay mounted inside covered pane, texts=%v", tt.Texts())
	}
	if ws.inputStateFor(p1).focusTerm != nil {
		t.Fatal("underlying terminal view must be unmounted while covered")
	}
	if ws.CreatedTerminalCount() != 1 || ws.SessionForPane(p1) != origSess || origSess.Terminal().Diagnostics().Closed {
		t.Fatalf("live PTY/terminal session must stay intact while covered: created=%d diag=%+v",
			ws.CreatedTerminalCount(), origSess.Terminal().Diagnostics())
	}
	origSess.Terminal().Send([]byte("echo alive\r"))
	deadline := time.Now().Add(time.Second)
	var written string
	for time.Now().Before(deadline) {
		connsMu.Lock()
		written = conns[0].writtenString()
		connsMu.Unlock()
		if strings.Contains(written, "echo alive") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(written, "echo alive") {
		t.Fatalf("underlying PTY must remain live while covered, wrote=%q", written)
	}

	ws.ClearPaneCover(p1)
	tt.Frame()

	if ws.HasPaneCover(p1) {
		t.Fatal("p1 cover should be cleared")
	}
	if tt.HasText("Chat Cover Overlay") {
		t.Fatalf("cover element must unmount after ClearPaneCover, texts=%v", tt.Texts())
	}
	if ws.inputStateFor(p1).focusTerm == nil {
		t.Fatal("underlying terminal view must remount after ClearPaneCover")
	}
	if ws.CreatedTerminalCount() != 1 || ws.SessionForPane(p1) != origSess {
		t.Fatalf("ClearPaneCover must reuse existing live terminal, created=%d", ws.CreatedTerminalCount())
	}

	tab, err = ws.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := tab.ActivePaneID
	ws.SetPaneCover(p2, func() ui.Element {
		return ui.Text("Split Cover").Label("SplitCoverNode")
	})
	tt.Frame()
	if !ws.HasPaneCover(p2) || !tt.HasText("Split Cover") {
		t.Fatalf("expected p2 cover mounted, texts=%v", tt.Texts())
	}
	if err := ws.ClosePane(p2); err != nil {
		t.Fatalf("ClosePane(p2): %v", err)
	}
	if ws.HasPaneCover(p2) {
		t.Fatal("ClosePane must immediately clean up pane cover closure")
	}
	tt.Frame()

	ws.SetPaneCover(p1, func() ui.Element {
		return ui.Text("Tab Cover").Label("TabCoverNode")
	})
	tt.Frame()
	if err := ws.CloseTab(tab.ID); err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	if ws.HasPaneCover(p1) {
		t.Fatal("CloseTab must clean up pane cover closures")
	}
	tt.Frame()

	assertReactiveClean(t, tt)
	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	tt.Frame()
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak after pane cover test: before=%+v after=%+v", base, after)
	}
}

func TestWorkspaceCoverGuardsCallbackAndImmediateInputPrune(t *testing.T) {
	loadGhostty(t)
	var cleared []string
	ws := New(Config{
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newTestPipeConn(), nil
		},
		OnPaneCoverCleared: func(paneID string) {
			cleared = append(cleared, paneID)
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID
	if !ws.HasLivePane(p1) || ws.HasLivePane("nonexistent-pane") {
		t.Fatalf("HasLivePane unexpected: p1=%v bogus=%v", ws.HasLivePane(p1), ws.HasLivePane("nonexistent-pane"))
	}
	if ok := ws.SetPaneCover("nonexistent-pane", func() ui.Element { return ui.Text("x") }); ok {
		t.Fatal("SetPaneCover must reject nonexistent paneID")
	}
	if ws.HasPaneCover("nonexistent-pane") {
		t.Fatal("nonexistent paneID must not be stored in paneCovers")
	}
	if len(cleared) != 1 || cleared[0] != "nonexistent-pane" {
		t.Fatalf("SetPaneCover rejection must notify OnPaneCoverCleared, got %v", cleared)
	}

	if ok := ws.SetPaneCover(p1, func() ui.Element { return ui.Text("ok") }); !ok {
		t.Fatal("SetPaneCover must succeed for live pane")
	}
	ws.ClearPaneCover(p1)
	if len(cleared) != 2 || cleared[1] != p1 {
		t.Fatalf("ClearPaneCover must invoke OnPaneCoverCleared(%q), got %v", p1, cleared)
	}

	splitTab, err := ws.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := splitTab.ActivePaneID
	_ = ws.PaneInputEditor(p2)
	if err := ws.ClosePane(p2); err != nil {
		t.Fatalf("ClosePane: %v", err)
	}
	ws.inputMu.Lock()
	_, p2StillCached := ws.paneInputs[p2]
	ws.inputMu.Unlock()
	if p2StillCached {
		t.Fatalf("ClosePane must immediately prune paneInputs for %q", p2)
	}

	tab2, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab 2: %v", err)
	}
	p3 := tab2.ActivePaneID
	_ = ws.PaneInputEditor(p3)
	if err := ws.CloseTab(tab2.ID); err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	ws.inputMu.Lock()
	_, p3StillCached := ws.paneInputs[p3]
	ws.inputMu.Unlock()
	if p3StillCached {
		t.Fatalf("CloseTab must immediately prune paneInputs for %q", p3)
	}
}

func TestWorkspaceActivePaneLiveEnvAndLaunchSpec(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	conn := newChunkPipeConn()
	ws := New(Config{
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return conn, nil
		},
		OSCParserFactory: func() terminal.OSCStreamParser {
			return shell.NewOSCParser(shell.WithHostTarget(terminal.HostLocal))
		},
	})
	defer func() { _ = ws.Close() }()

	if ws.ActivePaneLiveEnv() != nil {
		t.Fatal("expected nil ActivePaneLiveEnv before any tab opens")
	}
	if _, ok := ws.ActivePaneLaunchSpec(); ok {
		t.Fatal("expected false ActivePaneLaunchSpec before any tab opens")
	}

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellPwsh,
		CWD:   `D:\dev\app`,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID

	b64 := base64.StdEncoding.EncodeToString([]byte("CONDA_DEFAULT_ENV=dev\nVIRTUAL_ENV=D:\\dev\\app\\.venv\nSECRET=no\n"))
	conn.ch <- []byte("\x1b]7;file://host/D:/dev/app/sub\x07\x1b]1337;NeoWarpEnv=" + b64 + "\x07")

	wantEnv := map[string]string{
		"CONDA_DEFAULT_ENV": "dev",
		"VIRTUAL_ENV":       `D:\dev\app\.venv`,
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reflect.DeepEqual(ws.ActivePaneLiveEnv(), wantEnv) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := ws.ActivePaneLiveEnv(); !reflect.DeepEqual(got, wantEnv) {
		t.Fatalf("ActivePaneLiveEnv = %+v, want %+v", got, wantEnv)
	}
	if got := ws.PaneLiveEnv(p1); !reflect.DeepEqual(got, wantEnv) {
		t.Fatalf("PaneLiveEnv(p1) = %+v, want %+v", got, wantEnv)
	}

	spec, ok := ws.ActivePaneLaunchSpec()
	if !ok {
		t.Fatal("ActivePaneLaunchSpec returned false")
	}
	if spec.Host != terminal.HostLocal || spec.Shell != terminal.ShellPwsh || spec.CWD != `D:\dev\app\sub` {
		t.Fatalf("unexpected ActivePaneLaunchSpec: %+v", spec)
	}

	conn.ch <- []byte("\x1b]1337;NeoWarpEnv=\x07")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ws.ActivePaneLiveEnv() == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := ws.ActivePaneLiveEnv(); got != nil {
		t.Fatalf("ActivePaneLiveEnv after clear = %+v, want nil", got)
	}

	if err := ws.Close(); err != nil {
		t.Fatalf("ws.Close: %v", err)
	}
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak: before=%+v after=%+v", base, after)
	}
}

func TestWorkspace100RoundsTabOpenHideCloseZeroNativeHandleLeak(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	ws := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tt := ui.NewTester(ws.View, 480, 240)
	defer tt.Close()

	for round := range 100 {
		tabA, err := ws.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
			CWD:  fmt.Sprintf(`D:\dev\round-%03d`, round),
		}, fmt.Sprintf("A-%03d", round))
		if err != nil {
			t.Fatalf("round %d: OpenTab A: %v", round, err)
		}
		termA := ws.TerminalForPane(tabA.ActivePaneID)
		if termA == nil {
			t.Fatalf("round %d: termA is nil", round)
		}

		var termSplit *mygoterm.Terminal
		if round%3 == 0 {
			splitTab, err := ws.SplitPane(
				context.Background(),
				tabA.ActivePaneID,
				terminal.SplitHorizontal,
				terminal.SessionLaunchSpec{},
			)
			if err != nil {
				t.Fatalf("round %d: SplitPane: %v", round, err)
			}
			termSplit = ws.TerminalForPane(splitTab.ActivePaneID)
		}

		termA.Feed([]byte("hello neowarp round\r\n"))
		tt.Frame()
		pt := ui.Point{X: 40, Y: 60}
		ptDrag := ui.Point{X: 72, Y: 60}
		tt.Press(pt, 0)
		tt.Release(pt)
		tt.Key(0, ui.KeyEnter)

		termA.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
		tt.Frame()
		tt.Press(pt, 0)
		tt.Release(pt)

		termA.Feed([]byte("\x1b[?1000l"))
		tt.Frame()
		tt.Press(pt, 0)
		tt.MoveTo(ptDrag)
		tt.Release(ptDrag)

		if round == 0 {
			stLive := termA.Diagnostics()
			if !stLive.ViewAttached ||
				stLive.ActiveKeyEncoders != 1 ||
				stLive.ActiveMouseEncoders != 1 ||
				stLive.ActiveGestures != 1 {
				t.Fatalf("round 0: expected mounted view with all 3 encoders live, got %+v", stLive)
			}
		}

		tabB, err := ws.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
		}, fmt.Sprintf("B-%03d", round))
		if err != nil {
			t.Fatalf("round %d: OpenTab B: %v", round, err)
		}
		termB := ws.TerminalForPane(tabB.ActivePaneID)

		stHidden := termA.Diagnostics()
		if stHidden.ViewAttached ||
			stHidden.ActiveKeyEncoders != 0 ||
			stHidden.ActiveMouseEncoders != 0 ||
			stHidden.ActiveGestures != 0 {
			t.Fatalf("round %d: hidden Tab A retained view/encoders: %+v", round, stHidden)
		}
		if termSplit != nil {
			if stSplit := termSplit.Diagnostics(); stSplit.ViewAttached {
				t.Fatalf("round %d: hidden split pane remained attached: %+v", round, stSplit)
			}
		}

		termA.Feed([]byte("background output while hidden\r\n"))
		tt.Frame()

		if err := ws.CloseTab(tabA.ID); err != nil {
			t.Fatalf("round %d: CloseTab A: %v", round, err)
		}
		if dA := termA.Diagnostics(); dA.ActiveNativeHandles != 0 || !dA.Closed || dA.ViewAttached {
			t.Fatalf("round %d: Tab A handles remained after Close: %+v", round, dA)
		}
		if termSplit != nil {
			if dS := termSplit.Diagnostics(); dS.ActiveNativeHandles != 0 || !dS.Closed {
				t.Fatalf("round %d: split pane handles remained after Close: %+v", round, dS)
			}
		}

		if err := ws.CloseTab(tabB.ID); err != nil {
			t.Fatalf("round %d: CloseTab B: %v", round, err)
		}
		tt.Frame()
		if dB := termB.Diagnostics(); dB.ActiveNativeHandles != 0 || !dB.Closed || dB.ViewAttached {
			t.Fatalf("round %d: Tab B handles remained after Close: %+v", round, dB)
		}

		if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
			t.Fatalf("round %d: budget leaked after closing all tabs: %+v", round, snap)
		}
	}

	assertReactiveClean(t, tt)
	if err := ws.Close(); err != nil {
		t.Fatalf("final ws.Close: %v", err)
	}
	tt.Frame()

	after := mygoterm.NativeHandleStats()
	if after != base {
		t.Fatalf("native handle leak across 100 rounds: before=%+v after=%+v", base, after)
	}
}

func TestWorkspaceForegroundPTYJobObjectLifecycle(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	cmd := []string{"/bin/sh", "-c", "sleep 30"}
	if runtime.GOOS == "windows" {
		cmd = []string{"cmd.exe", "/C", "ping -n 30 127.0.0.1 >nul"}
	}

	ws := New(Config{})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Command: cmd,
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatalf("OpenTab foreground PTY: %v", err)
	}
	sess := ws.SessionForPane(tab.ActivePaneID)
	if sess == nil {
		t.Fatal("foreground session is nil")
	}
	job := sess.Job()
	if job == nil {
		t.Fatal("expected foreground PTY session to own a procutil.Job")
	}
	if job.Closed() {
		t.Fatal("procutil.Job prematurely closed while tab is open")
	}
	term := sess.Terminal()

	if err := ws.CloseTab(tab.ID); err != nil {
		t.Fatalf("CloseTab foreground PTY: %v", err)
	}
	if !job.Closed() {
		t.Fatal("procutil.Job was not closed when tab closed")
	}
	if d := term.Diagnostics(); d.ActiveNativeHandles != 0 || !d.Closed {
		t.Fatalf("foreground PTY terminal retained handles after CloseTab: %+v", d)
	}
	if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
		t.Fatalf("budget not released after foreground PTY CloseTab: %+v", snap)
	}
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak after foreground PTY CloseTab: before=%+v after=%+v", base, after)
	}
}
