package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
	"unicode/utf8"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/assets/bootstrap"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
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

	ws := New(Config{InputMode: config.InputModeShell, ConnFactory: pipeConnFactory})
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

func TestWarpInputDockSubmitHistoryCompletionAndRemount(t *testing.T) {
	loadGhostty(t)

	tmpDir := t.TempDir()
	cjkDir := filepath.Join(tmpDir, "测试目录")
	if err := os.MkdirAll(cjkDir, 0o755); err != nil {
		t.Fatalf("mkdir cjkDir: %v", err)
	}

	var conn *testPipeConn
	metaHits := 0
	remountSig := ui.NewSignal(0)

	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			conn = newTestPipeConn()
			return conn, nil
		},
		OnMetadataChange: func() {
			metaHits++
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		CWD:              tmpDir,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.SetPaneGitInfo(paneID, PaneGitInfo{Branch: "main", Files: 2, Added: 6, Deleted: 2})

	tt := ui.NewTester(func() {
		ui.Dynamic(func() {
			_ = remountSig.Get()
			ui.Untrack(func() struct{} {
				ws.View()
				return struct{}{}
			})
		})
	}, 1024, 640)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Warp input " + paneID) {
		t.Fatalf("expected Warp bottom input dock rendered")
	}

	waitWritten := func(wantSubstr string) string {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			conn.mu.Lock()
			s := conn.written.String()
			conn.mu.Unlock()
			if strings.Contains(s, wantSubstr) {
				return s
			}
			time.Sleep(5 * time.Millisecond)
		}
		conn.mu.Lock()
		defer conn.mu.Unlock()
		return conn.written.String()
	}

	if !ws.SubmitCommand(paneID, "echo raw_first") {
		t.Fatal("SubmitCommand returned false")
	}
	rawWritten := waitWritten("echo raw_first\r")
	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()
	if strings.Contains(rawWritten, "NW_V1:") || !strings.Contains(rawWritten, "echo raw_first\r") {
		t.Fatalf("unbootstrapped submit = %q, want plain command without NW_V1", rawWritten)
	}

	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	tt.Frame()
	if !ws.SubmitCommand(paneID, "echo 中文") {
		t.Fatal("SubmitCommand framed returned false")
	}
	wantFramed := string(EncodeWarpPowerShellCommand("main", "echo 中文"))
	framed := waitWritten(wantFramed)
	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()
	if framed != wantFramed {
		t.Fatalf("framed submit = %q, want %q", framed, wantFramed)
	}

	ed := ws.PaneInputEditor(paneID)
	ed.Buffer.Set("draft_text")
	st := ws.inputStateFor(paneID)
	if !st.navigateHistory(-1) || ed.Buffer.String() != "echo 中文" {
		t.Fatalf("history Up #1 = %q, want %q", ed.Buffer.String(), "echo 中文")
	}
	if !st.navigateHistory(1) || ed.Buffer.String() != "draft_text" {
		t.Fatalf("history Down restore = %q, want %q", ed.Buffer.String(), "draft_text")
	}
	completed, ok := completeCommandPath("cd 测", tmpDir)
	if !ok || !strings.Contains(completed, "测试目录") {
		t.Fatalf("completeCommandPath = (%q, %v), want CJK dir", completed, ok)
	}

	ed.Buffer.Set("")
	sessID := paneID
	if sess := ws.SessionForPane(paneID); sess != nil {
		sessID = sess.ID()
	}
	pasteData := transfer.New(transfer.NewItem(transfer.Bytes(transfer.Text, []byte("echo pasted\r\n"))))
	if !ws.handleTerminalPaste(sessID, pasteData) {
		t.Fatal("handleTerminalPaste in Warp mode should intercept paste into editor")
	}
	tt.Frame()
	if got := ed.Buffer.String(); got != "echo pasted" {
		t.Fatalf("editor buffer after Warp terminal paste = %q, want %q", got, "echo pasted")
	}
	ws.SetInputMode(config.InputModeShell)
	tt.Frame()
	if tt.HasText("Warp input " + paneID) {
		t.Fatal("Warp input dock must hide in InputModeShell")
	}
	if ws.handleTerminalPaste(sessID, pasteData) {
		t.Fatal("handleTerminalPaste in Shell mode must pass through to PTY")
	}
	ws.SetInputMode(config.InputModeWarp)
	tt.Frame()
	if !tt.HasText("Warp input " + paneID) {
		t.Fatal("Warp input dock must reappear in InputModeWarp")
	}

	remountSig.Set(1)
	tt.Frame()
	beforeHits := metaHits
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: cjkDir})
	tt.Frame()
	if metaHits <= beforeHits {
		t.Fatalf("OnMetadataChange did not fire after Workspace.View() remount (hits=%d)", metaHits)
	}
	if got := ws.ActivePaneCWD(); got != cjkDir {
		t.Fatalf("ActivePaneCWD after remount OSC7 = %q, want %q", got, cjkDir)
	}

	assertReactiveClean(t, tt)
}

func TestWarpInputHistoryByteBudgetResetAndChunkedSend(t *testing.T) {
	loadGhostty(t)

	t.Run("history_byte_budget_and_reset", func(t *testing.T) {
		ws := New(Config{
			InputMode:   config.InputModeWarp,
			ConnFactory: pipeConnFactory,
		})
		defer func() { _ = ws.Close() }()

		tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
		if err != nil {
			t.Fatalf("OpenTab: %v", err)
		}
		paneID := tab.ActivePaneID
		st := ws.inputStateFor(paneID)
		ed := st.ed

		oversized := "echo " + strings.Repeat("A", warpMaxHistoryEntryBytes+1024)
		if !ws.SubmitCommand(paneID, oversized) {
			t.Fatal("SubmitCommand(oversized) returned false")
		}
		if hist := ws.PaneInputHistory(paneID); len(hist) != 0 {
			t.Fatalf("oversized entry should be skipped from history, got len=%d", len(hist))
		}

		entry := strings.Repeat("x", 32<<10)
		for i := range 200 {
			cmd := string(rune('a'+(i%26))) + entry + string(rune('0'+(i%10)))
			ed.Buffer.Reset(cmd)
			ws.SubmitCommand(paneID, cmd)
		}
		hist := ws.PaneInputHistory(paneID)
		if len(hist) == 0 {
			t.Fatal("history should retain entries within byte budget")
		}
		totalBytes := 0
		for _, h := range hist {
			totalBytes += len(h)
		}
		if totalBytes > warpMaxHistoryBytes {
			t.Fatalf("history totalBytes = %d, exceeds 4 MiB cap %d", totalBytes, warpMaxHistoryBytes)
		}
		if !st.navigateHistory(-1) || ed.Buffer.CanUndo() {
			t.Fatalf("navigateHistory should use Buffer.Reset (CanUndo=%v)", ed.Buffer.CanUndo())
		}
	})

	t.Run("chunked_large_command_send", func(t *testing.T) {
		var conn *testPipeConn
		ws := New(Config{
			InputMode: config.InputModeWarp,
			ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
				conn = newTestPipeConn()
				return conn, nil
			},
		})
		defer func() { _ = ws.Close() }()

		tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
		if err != nil {
			t.Fatalf("OpenTab: %v", err)
		}
		paneID := tab.ActivePaneID

		largeCmd := "echo " + strings.Repeat("Z", warpChunkedSendThreshold+32<<10)
		if !ws.SubmitCommand(paneID, largeCmd) {
			t.Fatal("SubmitCommand(largeCmd) returned false")
		}
		want := largeCmd + "\r"
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			conn.mu.Lock()
			gotLen := conn.written.Len()
			conn.mu.Unlock()
			if gotLen >= len(want) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		conn.mu.Lock()
		got := conn.written.String()
		conn.mu.Unlock()
		if got != want {
			t.Fatalf("chunked large command delivered %d bytes (match=%v), want %d", len(got), got == want, len(want))
		}
		if d := ws.TerminalForPane(paneID).Diagnostics(); d.InputDroppedBytes != 0 {
			t.Fatalf("chunked large command dropped %d bytes", d.InputDroppedBytes)
		}
	})
}

func TestWarpCtrlUResetsHistoryCursor(t *testing.T) {
	loadGhostty(t)
	ws := New(Config{InputMode: config.InputModeWarp, ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	if !ws.SubmitCommand(paneID, "echo first") {
		t.Fatal("SubmitCommand failed")
	}
	ed := ws.PaneInputEditor(paneID)
	ed.Buffer.Reset("draft")
	if !ed.OnInput(editor.InputEvent{Kind: editor.InputKeyDown, Key: ui.KeyUp}) {
		t.Fatal("Up should navigate history")
	}
	if !ed.OnInput(editor.InputEvent{Kind: editor.InputKeyDown, Mods: ui.Ctrl, Key: ui.KeyU}) {
		t.Fatal("Ctrl+U should clear editor")
	}
	if ed.OnInput(editor.InputEvent{Kind: editor.InputKeyDown, Key: ui.KeyDown}) {
		t.Fatal("Down after Ctrl+U must not revive history cursor")
	}
	if got := ed.Buffer.String(); got != "" {
		t.Fatalf("editor after Ctrl+U + Down = %q, want empty", got)
	}
}

func TestWarpWSLPromptChipsHomeCompactionAndZshFraming(t *testing.T) {
	loadGhostty(t)
	var conn *testPipeConn
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			conn = newTestPipeConn()
			return conn, nil
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu-24.04",
		CWD:              "/home/xu",
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab(wsl): %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: "/home/xu"})
	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133CommandStart})
	ws.HandleEnv(paneID, map[string]string{
		"HOME":               "/home/xu",
		"NEOWARP_SHELL":      "zsh",
		"NEOWARP_GIT_BRANCH": "master",
		"CONDA_DEFAULT_ENV":  "test",
		"NVM_BIN":            "/home/xu/.nvm/versions/node/v24.15.0/bin",
	})
	ws.syncPaneRuntimeStates()

	tt := ui.NewTester(ws.View, 1000, 640)
	defer tt.Close()
	tt.Frame()

	for _, want := range []string{"test", "JS", "v24.15.0", "~", "master"} {
		if !tt.HasText(want) {
			t.Fatalf("expected Warp prompt chip text %q, got texts=%v", want, tt.Texts())
		}
	}
	if tt.HasExactText("/home/xu") {
		t.Fatalf("expected /home/xu compacted to ~ in prompt chips, got texts=%v", tt.Texts())
	}

	if !ws.SubmitCommand(paneID, "conda activate test") {
		t.Fatal("SubmitCommand(wsl zsh) returned false")
	}
	wantPayload := string(EncodeWarpPowerShellCommand("master", "conda activate test"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		got := conn.written.String()
		conn.mu.Unlock()
		if got == wantPayload {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn.mu.Lock()
	got := conn.written.String()
	conn.mu.Unlock()
	t.Fatalf("WSL zsh framed payload = %q, want %q", got, wantPayload)
}

func TestWarpCommandCompletionGhostAndPopup(t *testing.T) {
	loadGhostty(t)
	tmpRoot := t.TempDir()
	homeDir := filepath.Join(tmpRoot, "home")
	condaEnvs := filepath.Join(homeDir, "miniconda3", "envs")
	for _, d := range []string{
		filepath.Join(condaEnvs, "test"),
		filepath.Join(condaEnvs, "ml"),
		filepath.Join(homeDir, "projects"),
		filepath.Join(homeDir, "docs"),
		filepath.Join(tmpRoot, ".git", "refs", "heads"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmpRoot, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatalf("write HEAD: %v", err)
	}
	for _, br := range []string{"main", "feat-completion"} {
		if err := os.WriteFile(filepath.Join(tmpRoot, ".git", "refs", "heads", br), []byte("0123456789abcdef\n"), 0o644); err != nil {
			t.Fatalf("write ref %s: %v", br, err)
		}
	}

	ws := New(Config{InputMode: config.InputModeWarp, ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  tmpRoot,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: tmpRoot})
	ws.HandleEnv(paneID, map[string]string{"HOME": homeDir})
	ws.syncPaneRuntimeStates()

	st := ws.inputStateFor(paneID)
	st.recordHistory("conda activate test")

	tt := ui.NewTester(ws.View, 1000, 640)
	defer tt.Close()
	tt.Frame()

	tt.Type("con")
	tt.Frame()
	if st.ghostFull != "conda activate test" {
		t.Fatalf("ghostFull = %q, want %q", st.ghostFull, "conda activate test")
	}
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if got := st.ed.Buffer.String(); got != "conda activate test" {
		t.Fatalf("after Right accept = %q, want %q", got, "conda activate test")
	}

	waitCond := func(msg string, fn func() bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if fn() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		tt.Frame()
		if !fn() {
			t.Fatal(msg)
		}
	}

	st.setEditorText("conda activate ")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	waitCond("expected completion popover open for 'conda activate '", func() bool {
		return st.compOpen.Peek()
	})
	if !tt.HasText("test") || !tt.HasText("ml") || !tt.HasText("base") {
		t.Fatalf("expected conda envs in popover, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := st.ed.Buffer.String(); got != "conda activate ml " {
		t.Fatalf("after Down+Enter on conda env = %q, want %q", got, "conda activate ml ")
	}
	if st.compOpen.Peek() {
		t.Fatal("completion popover should close after Enter acceptance")
	}

	st.setEditorText("git checkout fe")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	waitCond("git branch completion did not apply", func() bool {
		return st.ed.Buffer.String() == "git checkout feat-completion "
	})

	st.setEditorText("cd ~/pr")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	wantCD := "cd ~/projects" + string(filepath.Separator)
	waitCond("cd ~/pr completion did not apply", func() bool {
		return st.ed.Buffer.String() == wantCD
	})

	st.setEditorText("git ")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	waitCond("expected completion popover open for 'git '", func() bool {
		return st.compOpen.Peek()
	})
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if st.compOpen.Peek() {
		t.Fatal("Escape must close completion popover")
	}
	if got := st.ed.Buffer.String(); got != "git " {
		t.Fatalf("buffer after Escape = %q, want %q", got, "git ")
	}
}

func TestWarpCommandSyntaxHighlightAndNativeCompletionPriority(t *testing.T) {
	loadGhostty(t)
	tmpRoot := t.TempDir()
	homeDir := filepath.Join(tmpRoot, "home")
	for _, d := range []string{
		filepath.Join(homeDir, "miniconda3", "envs", "test"),
		filepath.Join(homeDir, "miniconda3", "envs", "ml"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	line := `GOOS=linux git checkout -b "feat/$USER" ~/proj | rg 42 # note`
	toks, endState := tokenizeWarpCommandLine(line, warpLexGround, nil)
	if endState != warpLexGround {
		t.Fatalf("endState = %d, want ground", endState)
	}
	kindOf := func(sub string) editor.TokenKind {
		t.Helper()
		pos := strings.Index(line, sub)
		if pos < 0 {
			t.Fatalf("substring %q not found", sub)
		}
		for _, tk := range toks {
			if pos < tk.End {
				return tk.Kind
			}
		}
		t.Fatalf("no token covers %q", sub)
		return editor.TokenText
	}
	checks := []struct {
		sub  string
		want editor.TokenKind
	}{
		{"GOOS", editor.TokenVariable},
		{"git", editor.TokenFunction},
		{"checkout", editor.TokenProperty},
		{"-b", editor.TokenType},
		{"$USER", editor.TokenVariable},
		{"~/proj", editor.TokenLink},
		{"|", editor.TokenOperator},
		{"rg", editor.TokenFunction},
		{"42", editor.TokenNumber},
		{"# note", editor.TokenComment},
	}
	for _, tc := range checks {
		if got := kindOf(tc.sub); got != tc.want {
			t.Fatalf("token %q kind = %v, want %v (tokens=%+v)", tc.sub, got, tc.want, toks)
		}
	}
	_, openState := tokenizeWarpCommandLine(`echo "unterminated`, warpLexGround, nil)
	if openState != warpLexDQuote {
		t.Fatalf("openState = %d, want warpLexDQuote", openState)
	}
	_, closedState := tokenizeWarpCommandLine(`still in string"`, openState, nil)
	if closedState != warpLexGround {
		t.Fatalf("closedState = %d, want warpLexGround", closedState)
	}

	var conn *testPipeConn
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			conn = newTestPipeConn()
			return conn, nil
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellZsh,
		CWD:              tmpRoot,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: tmpRoot})
	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleEnv(paneID, map[string]string{"NEOWARP_SHELL": "zsh", "HOME": homeDir})
	ws.syncPaneRuntimeStates()

	st := ws.inputStateFor(paneID)
	if st.ed.Buffer.Language() == nil || st.ed.Buffer.Language().Name != "WarpCommand" {
		t.Fatalf("expected WarpCommand language attached to Warp input buffer")
	}

	tt := ui.NewTester(ws.View, 1000, 640)
	defer tt.Close()
	tt.Frame()

	st.setEditorText("git ch")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()

	deadline := time.Now().Add(time.Second)
	written := ""
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		written = conn.written.String()
		conn.mu.Unlock()
		if strings.Contains(written, "NW_COMP:") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	wantReq := string(EncodeWarpCompletionRequest(1, "git ch"))
	if !strings.Contains(written, wantReq) {
		t.Fatalf("written = %q, want %q", written, wantReq)
	}
	if st.compOpen.Peek() {
		t.Fatal("popover must wait for native response before falling back")
	}

	ws.HandleNativeCompletion(paneID, terminal.NativeCompletionResponse{
		RequestID:     999,
		ReplaceStart:  4,
		ReplaceLength: 2,
		Candidates:    []terminal.NativeCompletionCandidate{{InsertText: "stale", Label: "stale"}},
	})
	tt.Frame()
	if st.compOpen.Peek() {
		t.Fatal("stale RequestID must be ignored")
	}

	ws.HandleNativeCompletion(paneID, terminal.NativeCompletionResponse{
		RequestID:     1,
		ReplaceStart:  4,
		ReplaceLength: 2,
		Candidates: []terminal.NativeCompletionCandidate{
			{InsertText: "checkout", Label: "checkout", Detail: "checkout branch", Kind: "sh"},
			{InsertText: "cherry-pick", Label: "cherry-pick", Detail: "apply commits", Kind: "sh"},
		},
	})
	tt.Frame()
	if !st.compOpen.Peek() {
		t.Fatal("expected native completion popover open")
	}
	if got := st.compSourceSig.Peek(); got != "zsh" {
		t.Fatalf("compSource = %q, want zsh", got)
	}
	if !tt.HasText("checkout") || !tt.HasText("cherry-pick") {
		t.Fatalf("expected native zsh items in popover, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := st.ed.Buffer.String(); got != "git checkout " {
		t.Fatalf("after accepting native zsh item = %q, want %q", got, "git checkout ")
	}

	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()

	st.setEditorText("conda activate ")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	st.mu.Lock()
	req2 := st.compPendingID
	st.mu.Unlock()
	if req2 == 0 {
		t.Fatal("expected pending native completion request for conda activate")
	}
	ws.HandleNativeCompletion(paneID, terminal.NativeCompletionResponse{
		RequestID:     req2,
		ReplaceStart:  -1,
		ReplaceLength: 0,
		Candidates:    nil,
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if st.compOpen.Peek() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !st.compOpen.Peek() {
		t.Fatal("expected NeoWarp fallback popover open when native shell returned 0 matches")
	}
	if got := st.compSourceSig.Peek(); got != "neowarp" {
		t.Fatalf("fallback compSource = %q, want neowarp", got)
	}
	if !tt.HasText("test") || !tt.HasText("ml") {
		t.Fatalf("expected NeoWarp fallback conda envs, texts=%v", tt.Texts())
	}
}

func TestWarpPromptChipEnvSwitchersCondaAndNode(t *testing.T) {
	loadGhostty(t)
	tmpRoot := t.TempDir()
	homeDir := filepath.Join(tmpRoot, "home")
	for _, d := range []string{
		filepath.Join(homeDir, "miniconda3", "envs", "test"),
		filepath.Join(homeDir, "miniconda3", "envs", "ml"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v22.12.0"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v24.15.0"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v26.5.1"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	var conn *testPipeConn
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			conn = newTestPipeConn()
			return conn, nil
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  tmpRoot,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: tmpRoot})
	ws.HandleEnv(paneID, map[string]string{
		"HOME":              homeDir,
		"CONDA_DEFAULT_ENV": "test",
		"NVM_DIR":           filepath.Join(homeDir, ".nvm"),
		"NVM_BIN":           filepath.Join(homeDir, ".nvm", "versions", "node", "v24.15.0", "bin"),
	})
	ws.syncPaneRuntimeStates()

	st := ws.inputStateFor(paneID)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(st.condaChoices.Peek()) >= 3 && len(st.nodeChoices.Peek().Versions) >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := st.nodeChoices.Peek().Versions; len(got) < 3 || got[0] != "v26.5.1" || got[1] != "v24.15.0" || got[2] != "v22.12.0" {
		t.Fatalf("node versions sorted desc = %v, want [v26.5.1 v24.15.0 v22.12.0]", got)
	}

	tt := ui.NewTester(ws.View, 1100, 700)
	defer tt.Close()
	tt.Frame()

	waitWritten := func(want string) string {
		t.Helper()
		dl := time.Now().Add(time.Second)
		for time.Now().Before(dl) {
			conn.mu.Lock()
			s := conn.written.String()
			conn.mu.Unlock()
			if strings.Contains(s, want) {
				return s
			}
			time.Sleep(5 * time.Millisecond)
		}
		conn.mu.Lock()
		defer conn.mu.Unlock()
		return conn.written.String()
	}

	tt.Click("Python environment " + paneID)
	tt.Frame()
	if !st.condaMenuOpen.Peek() {
		t.Fatal("clicking Python environment chip must open conda menu")
	}
	if !tt.HasText("ml") || !tt.HasText("base") {
		t.Fatalf("expected conda envs in menu, texts=%v", tt.Texts())
	}
	tt.Click("ml")
	tt.Frame()
	if st.condaMenuOpen.Peek() {
		t.Fatal("conda menu should close after selecting an environment")
	}
	if got := waitWritten("conda activate ml\r"); !strings.Contains(got, "conda activate ml\r") {
		t.Fatalf("written after conda click = %q, want conda activate ml", got)
	}

	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()

	tt.Click("Node version " + paneID)
	tt.Frame()
	if !st.nodeMenuOpen.Peek() {
		t.Fatal("clicking Node version chip must open node menu")
	}
	if !tt.HasText("v26.5.1") || !tt.HasText("v22.12.0") {
		t.Fatalf("expected node versions in menu, texts=%v", tt.Texts())
	}
	tt.Click("v26.5.1")
	tt.Frame()
	if st.nodeMenuOpen.Peek() {
		t.Fatal("node menu should close after selecting a version")
	}
	wantNodeCmd := buildNodeSwitchCommand(st.nodeChoices.Peek().Manager, "v26.5.1", false) + "\r"
	if got := waitWritten(wantNodeCmd); !strings.Contains(got, wantNodeCmd) {
		t.Fatalf("written after node click = %q, want %q", got, wantNodeCmd)
	}
}

func TestWarpInputCompletionSwitcherHighlightRegressions(t *testing.T) {
	condaCases := []struct {
		name  string
		shell terminal.ShellKind
		isWSL bool
		want  string
	}{
		{"ml", terminal.ShellZsh, false, "conda activate ml"},
		{"my env", terminal.ShellZsh, false, `conda activate "my env"`},
		{"bad;id", terminal.ShellZsh, false, "conda activate 'bad;id'"},
		{"$(whoami)", terminal.ShellPwsh, false, "conda activate '$(whoami)'"},
		{"a'b", terminal.ShellZsh, true, `conda activate 'a'\''b'`},
		{"a'b", terminal.ShellPwsh, false, "conda activate 'a''b'"},
		{`a\'b`, terminal.ShellFish, false, `conda activate 'a\\\'b'`},
		{"bad&id", terminal.ShellCmd, false, ""},
		{"bad\nid", terminal.ShellZsh, false, ""},
		{"bad\u2019id", terminal.ShellPwsh, false, ""},
	}
	for _, tc := range condaCases {
		if got := buildCondaActivateCommand(tc.name, tc.shell, tc.isWSL); got != tc.want {
			t.Fatalf("buildCondaActivateCommand(%q, %q, %v) = %q, want %q", tc.name, tc.shell, tc.isWSL, got, tc.want)
		}
	}

	orig := "cd 中文"
	res := convertNativeCompletionResponse(terminal.NativeCompletionResponse{
		RequestID:     1,
		ReplaceStart:  4,
		ReplaceLength: 2,
		Candidates:    []terminal.NativeCompletionCandidate{{InsertText: "中文目录/", Kind: "dir"}},
	}, orig, len(orig))
	if res.TokenStart != 3 || res.TokenEnd != len(orig) {
		t.Fatalf("mid-UTF8 native span = [%d,%d], want [3,%d]", res.TokenStart, res.TokenEnd, len(orig))
	}

	ws := New(Config{InputMode: config.InputModeWarp})
	defer func() { _ = ws.Close() }()
	st := ws.inputStateFor("pane-reg")
	st.ed.Buffer.Reset(orig)
	st.ed.Select(len(orig), len(orig))
	st.compTokStart = 4
	st.compTokEnd = 5
	ws.acceptCompletionItem(st, WarpCompletionItem{InsertText: "中文目录/", IsDir: true})
	if got := st.ed.Buffer.String(); !utf8.ValidString(got) || got != "cd 中文目录/文" {
		t.Fatalf("defensive acceptCompletionItem = %q (valid=%v), want valid UTF-8", got, utf8.ValidString(got))
	}

	st.ed.Buffer.Reset(`cd "my f`)
	st.ed.Select(len(`cd "my f`), len(`cd "my f`))
	ws.applyCompletionResult(st, warpCompletionResult{
		TokenStart: 3,
		TokenEnd:   8,
		Quote:      `"`,
		Items: []WarpCompletionItem{
			{InsertText: `"my file1"`, Label: `"my file1"`},
			{InsertText: `"my file2"`, Label: `"my file2"`},
		},
	}, false, "zsh", true)
	if got := st.ed.Buffer.String(); got != `cd "my file` {
		t.Fatalf("quoted native LCP = %q, want %q", got, `cd "my file`)
	}

	homeDir := t.TempDir()
	for _, d := range []string{
		filepath.Join(homeDir, "miniconda3", "envs", "ml"),
		filepath.Join(homeDir, ".conda"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v22.12.0"),
		filepath.Join(homeDir, ".fnm", "node-versions", "v24.15.0"),
		filepath.Join(homeDir, ".volta", "tools", "image", "node", "24.15.0"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	envTxt := filepath.Join(homeDir, "miniconda3") + "\n" +
		filepath.Join(homeDir, "miniconda3", "envs", "ml") + "\n"
	if err := os.WriteFile(filepath.Join(homeDir, ".conda", "environments.txt"), []byte(envTxt), 0o644); err != nil {
		t.Fatalf("write environments.txt: %v", err)
	}
	condaEnvs, ok := discoverCondaEnvsUncached(
		terminal.SessionLaunchSpec{Host: terminal.HostLocal},
		PaneEnvInfo{Home: homeDir},
		nil,
	)
	if !ok {
		t.Fatal("expected conda discovered")
	}
	for _, e := range condaEnvs {
		if e == "miniconda3" {
			t.Fatalf("conda root dir miniconda3 leaked into envs: %v", condaEnvs)
		}
	}

	fnmCat := discoverNodeVersionsUncached(
		terminal.SessionLaunchSpec{Host: terminal.HostLocal},
		PaneEnvInfo{Home: homeDir},
		map[string]string{"FNM_MULTISHELL_PATH": filepath.Join(homeDir, ".fnm", "node-versions", "v24.15.0", "installation", "bin")},
	)
	if fnmCat.Manager != "fnm" {
		t.Fatalf("fnmCat.Manager = %q, want fnm", fnmCat.Manager)
	}
	voltaCat := discoverNodeVersionsUncached(
		terminal.SessionLaunchSpec{Host: terminal.HostLocal},
		PaneEnvInfo{Home: homeDir},
		map[string]string{"VOLTA_HOME": filepath.Join(homeDir, ".volta")},
	)
	if voltaCat.Manager != "volta" {
		t.Fatalf("voltaCat.Manager = %q, want volta", voltaCat.Manager)
	}

	line := `FOO="bar" BAR='a b' git status`
	toks, endState := tokenizeWarpCommandLine(line, warpLexGround, nil)
	if endState != warpLexGround {
		t.Fatalf("endState = %d, want ground", endState)
	}
	kindAt := func(sub string) editor.TokenKind {
		pos := strings.Index(line, sub)
		for _, tk := range toks {
			if pos < tk.End {
				return tk.Kind
			}
		}
		return editor.TokenText
	}
	if kindAt("git") != editor.TokenFunction || kindAt("status") != editor.TokenProperty {
		t.Fatalf("quoted env assign highlight: git=%v status=%v", kindAt("git"), kindAt("status"))
	}
}

func TestHasActiveTerminalWorkGuard(t *testing.T) {
	loadGhostty(t)
	w := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = w.Close() }()

	tab1, err := w.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellPwsh,
		CWD:   "D:/proj",
	}, "local-idle")
	if err != nil {
		t.Fatalf("OpenTab local: %v", err)
	}
	if _, err := w.OpenBackgroundTab(terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		SSH:  &terminal.SSHSpec{Host: "dormant.example.com"},
	}, "dormant-ssh"); err != nil {
		t.Fatalf("OpenBackgroundTab ssh: %v", err)
	}
	if got := w.HasActiveTerminalWork(); len(got) != 0 {
		t.Fatalf("idle local + dormant ssh should have no active work, got %+v", got)
	}

	w.HandleOSC133(tab1.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	got := w.HasActiveTerminalWork()
	if len(got) != 1 || got[0].PaneID != tab1.ActivePaneID || !got[0].RunningCmd || got[0].IsSSH {
		t.Fatalf("OSC133 running active work = %+v", got)
	}

	exitZero := 0
	w.HandleOSC133(tab1.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &exitZero})
	if got := w.HasActiveTerminalWork(); len(got) != 0 {
		t.Fatalf("after command finished expected empty active work, got %+v", got)
	}

	sshTab, err := w.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		SSH:  &terminal.SSHSpec{Host: "prod.example.com", User: "ops", Port: 2222},
	}, "prod-ssh")
	if err != nil {
		t.Fatalf("OpenTab ssh: %v", err)
	}
	got = w.HasActiveTerminalWork()
	if len(got) != 1 || got[0].PaneID != sshTab.ActivePaneID || !got[0].IsSSH || got[0].Title != "prod-ssh" {
		t.Fatalf("live ssh active work = %+v", got)
	}
}

func TestWorkspaceHandoffStateSplitTreeSSHWarpRoundTrip(t *testing.T) {
	loadGhostty(t)
	w1 := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = w1.Close() }()

	tab1, err := w1.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		CWD:              "D:/repo/a",
		ShellIntegration: true,
	}, "Dev Split")
	if err != nil {
		t.Fatalf("OpenTab 1: %v", err)
	}
	paneA := tab1.ActivePaneID

	tab1, err = w1.SplitPane(context.Background(), paneA, terminal.SplitHorizontal, terminal.SessionLaunchSpec{
		Host:      terminal.HostWSL,
		WSLDistro: "Ubuntu",
		Shell:     terminal.ShellBash,
		CWD:       "/home/dev/work",
	})
	if err != nil {
		t.Fatalf("SplitPane H: %v", err)
	}
	paneB := tab1.ActivePaneID
	splitH := tab1.Root.ID
	if err := w1.ResizeSplit(splitH, 0.35); err != nil {
		t.Fatalf("ResizeSplit H: %v", err)
	}

	tab1, err = w1.SplitPane(context.Background(), paneB, terminal.SplitVertical, terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		SSH: &terminal.SSHSpec{
			Host:      "prod.example.com",
			User:      "deploy",
			Port:      2222,
			RemoteDir: "/srv/app",
			ExtraArgs: []string{"-A"},
		},
	})
	if err != nil {
		t.Fatalf("SplitPane V: %v", err)
	}
	paneC := tab1.ActivePaneID
	splitV := tab1.Root.Second.ID
	if err := w1.ResizeSplit(splitV, 0.72); err != nil {
		t.Fatalf("ResizeSplit V: %v", err)
	}

	if err := w1.FocusPane(paneB); err != nil {
		t.Fatalf("FocusPane B: %v", err)
	}
	w1.restorePaneInput(paneB, "git status --short", []string{"ls -la", "go test ./..."})
	w1.restorePaneInput(paneC, "htop", []string{"uptime"})

	if _, err := w1.OpenBackgroundTab(terminal.SessionLaunchSpec{
		Host:      terminal.HostWSL,
		WSLDistro: "Debian",
		Shell:     terminal.ShellZsh,
		CWD:       "/var/log",
	}, "Logs Dormant"); err != nil {
		t.Fatalf("OpenBackgroundTab: %v", err)
	}

	exported := w1.ExportHandoffState()
	raw, err := json.Marshal(exported)
	if err != nil {
		t.Fatalf("marshal WorkspaceHandoffState: %v", err)
	}
	var decoded WorkspaceHandoffState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal WorkspaceHandoffState: %v", err)
	}

	w2 := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = w2.Close() }()
	if err := w2.RestoreHandoffState(decoded); err != nil {
		t.Fatalf("RestoreHandoffState: %v", err)
	}

	tabs := w2.Tabs()
	if len(tabs) != 2 {
		t.Fatalf("restored tabs = %d, want 2", len(tabs))
	}
	if w2.CreatedTerminalCount() != 3 {
		t.Fatalf("CreatedTerminalCount = %d, want 3 (tab 2 must stay dormant)", w2.CreatedTerminalCount())
	}
	if !w2.Manager().IsTabDormant(tabs[1].ID) {
		t.Fatal("tab 2 should remain dormant after RestoreHandoffState")
	}

	rtab := tabs[0]
	if rtab.Title != "Dev Split" || w2.ActiveTabID() != rtab.ID {
		t.Fatalf("active tab mismatch: title=%q active=%q", rtab.Title, w2.ActiveTabID())
	}
	if rtab.Root == nil || rtab.Root.Direction != terminal.SplitHorizontal || rtab.Root.Ratio != 0.35 {
		t.Fatalf("root split mismatch: %+v", rtab.Root)
	}
	if rtab.Root.First == nil || !rtab.Root.First.IsLeaf() {
		t.Fatalf("expected leaf on root.First: %+v", rtab.Root.First)
	}
	rightSplit := rtab.Root.Second
	if rightSplit == nil || rightSplit.Direction != terminal.SplitVertical || rightSplit.Ratio != 0.72 {
		t.Fatalf("right split mismatch: %+v", rightSplit)
	}
	newA := rtab.Root.First.ID
	newB := rightSplit.First.ID
	newC := rightSplit.Second.ID

	if rtab.ActivePaneID != newB {
		t.Fatalf("ActivePaneID = %q, want %q (pane B)", rtab.ActivePaneID, newB)
	}
	specA, okA := w2.PaneLaunchSpec(newA)
	specB, okB := w2.PaneLaunchSpec(newB)
	specC, okC := w2.PaneLaunchSpec(newC)
	if !okA || specA.Host != terminal.HostLocal || specA.Shell != terminal.ShellPwsh || specA.CWD != "D:/repo/a" {
		t.Fatalf("pane A spec mismatch: ok=%v spec=%+v", okA, specA)
	}
	if !okB || specB.Host != terminal.HostWSL || specB.WSLDistro != "Ubuntu" || specB.Shell != terminal.ShellBash || specB.CWD != "/home/dev/work" {
		t.Fatalf("pane B spec mismatch: ok=%v spec=%+v", okB, specB)
	}
	if !okC || specC.SSH == nil || specC.SSH.Host != "prod.example.com" || specC.SSH.User != "deploy" ||
		specC.SSH.Port != 2222 || specC.SSH.RemoteDir != "/srv/app" || !reflect.DeepEqual(specC.SSH.ExtraArgs, []string{"-A"}) {
		t.Fatalf("pane C SSH spec mismatch: ok=%v spec=%+v", okC, specC)
	}

	draftB, histB := w2.exportPaneInput(newB)
	if draftB != "git status --short" || !reflect.DeepEqual(histB, []string{"ls -la", "go test ./..."}) {
		t.Fatalf("pane B input mismatch: draft=%q hist=%v", draftB, histB)
	}
	draftC, histC := w2.exportPaneInput(newC)
	if draftC != "htop" || !reflect.DeepEqual(histC, []string{"uptime"}) {
		t.Fatalf("pane C input mismatch: draft=%q hist=%v", draftC, histC)
	}
}

func TestWorkspaceFocusCASSurvivesDynamicRemount(t *testing.T) {
	loadGhostty(t)
	ws := New(Config{InputMode: config.InputModeWarp, ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID
	tt := ui.NewTester(ws.View, 900, 540)
	defer tt.Close()
	tt.Frame()

	st1 := ws.inputStateFor(p1)
	if st1.focusTerm == nil || st1.focusInput == nil {
		t.Fatalf("initial mount missing focus callbacks: term=%v input=%v", st1.focusTerm != nil, st1.focusInput != nil)
	}

	if _, err := ws.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{}); err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	tt.Frame()
	if st1.focusTerm == nil || st1.focusInput == nil {
		t.Fatalf("surviving pane lost focus callbacks after SplitPane remount: term=%v input=%v",
			st1.focusTerm != nil, st1.focusInput != nil)
	}

	ws.SetTheme(theme.Campbell())
	tt.Frame()
	if st1.focusTerm == nil || st1.focusInput == nil {
		t.Fatalf("surviving pane lost focus callbacks after theme remount: term=%v input=%v",
			st1.focusTerm != nil, st1.focusInput != nil)
	}

	if !ws.SetPaneCover(p1, func() ui.Element { return ui.Box() }) {
		t.Fatal("SetPaneCover returned false")
	}
	tt.Frame()
	if st1.focusTerm != nil || st1.focusInput != nil {
		t.Fatalf("covered pane must clear focus callbacks: term=%v input=%v",
			st1.focusTerm != nil, st1.focusInput != nil)
	}
	ws.ClearPaneCover(p1)
	tt.Frame()
	if st1.focusTerm == nil || st1.focusInput == nil {
		t.Fatalf("uncovered pane must restore focus callbacks: term=%v input=%v",
			st1.focusTerm != nil, st1.focusInput != nil)
	}
	assertReactiveClean(t, tt)
}

func TestWorkspaceSetInputModeGuardsZshAndSSH(t *testing.T) {
	loadGhostty(t)
	conns := map[string]*testPipeConn{}
	var connMu sync.Mutex
	ws := New(Config{
		InputMode: config.InputModeShell,
		ConnFactory: func(_ context.Context, spec terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			c := newTestPipeConn()
			connMu.Lock()
			conns[spec.SessionID] = c
			connMu.Unlock()
			return c, nil
		},
	})
	defer func() { _ = ws.Close() }()

	pwshUnboot, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab pwsh: %v", err)
	}
	sshTab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		SSH:              &terminal.SSHSpec{Host: "prod.example.com"},
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab ssh: %v", err)
	}
	zshTab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu",
		Shell:            terminal.ShellZsh,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab zsh: %v", err)
	}

	ws.HandleOSC133(sshTab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleOSC133(zshTab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleEnv(zshTab.ActivePaneID, map[string]string{"NEOWARP_SHELL": "zsh"})

	ws.SetInputMode(config.InputModeWarp)

	connFor := func(paneID string) *testPipeConn {
		sess := ws.SessionForPane(paneID)
		connMu.Lock()
		defer connMu.Unlock()
		return conns[sess.ID()]
	}
	waitSubstr := func(c *testPipeConn, sub string) bool {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(c.writtenString(), sub) {
				return true
			}
			time.Sleep(5 * time.Millisecond)
		}
		return strings.Contains(c.writtenString(), sub)
	}

	if !waitSubstr(connFor(zshTab.ActivePaneID), "NW_MODE:warp\r") {
		t.Fatalf("bootstrapped zsh did not receive NW_MODE:warp, got %q", connFor(zshTab.ActivePaneID).writtenString())
	}
	if got := connFor(pwshUnboot.ActivePaneID).writtenString(); strings.Contains(got, "NW_MODE:") {
		t.Fatalf("unbootstrapped pwsh (PromptCount=0) leaked mode frame: %q", got)
	}
	if got := connFor(sshTab.ActivePaneID).writtenString(); strings.Contains(got, "NW_MODE:") {
		t.Fatalf("SSH pane leaked mode frame: %q", got)
	}

	if _, ok := ws.nativeCompletionShell(sshTab.ActivePaneID); ok {
		t.Fatal("nativeCompletionShell must return false for SSH panes")
	}
	if !ws.SubmitCommand(sshTab.ActivePaneID, "ls -la") {
		t.Fatal("SubmitCommand(ssh) returned false")
	}
	if !waitSubstr(connFor(sshTab.ActivePaneID), "ls -la\r") {
		t.Fatalf("SSH submit missing plain command: %q", connFor(sshTab.ActivePaneID).writtenString())
	}
	if got := connFor(sshTab.ActivePaneID).writtenString(); strings.Contains(got, "NW_V1:") {
		t.Fatalf("SSH submit leaked NW_V1 frame: %q", got)
	}

	rawZsh, err := bootstrap.Scripts.ReadFile("zsh.sh")
	if err != nil {
		t.Fatalf("read zsh.sh: %v", err)
	}
	zshSrc := string(rawZsh)
	for _, needle := range []string{
		"__neowarp_bind_zle_widgets",
		"zle -N accept-line __neowarp_accept_line",
		"__neowarp_enter_warp_mode",
		"__neowarp_enter_shell_mode",
		`[[ "$trimmed" == "NW_MODE:warp" ]]`,
		`[[ "$trimmed" == "NW_MODE:shell" ]]`,
	} {
		if !strings.Contains(zshSrc, needle) {
			t.Fatalf("zsh.sh missing %q", needle)
		}
	}
}

func TestWorkspaceOnCommandFinishedEdgeCounter(t *testing.T) {
	loadGhostty(t)
	var finished []string
	ws := New(Config{
		InputMode:   config.InputModeWarp,
		ConnFactory: pipeConnFactory,
		OnCommandFinished: func(paneID string) {
			finished = append(finished, paneID)
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p := tab.ActivePaneID
	exit0 := 0

	ws.HandleOSC133(p, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	ws.HandleOSC133(p, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &exit0})
	ws.HandleOSC133(p, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleOSC133(p, terminal.OSC133Event{Kind: terminal.OSC133CommandStart})
	ws.syncPaneRuntimeStates()
	if len(finished) != 1 || finished[0] != p {
		t.Fatalf("OnCommandFinished after coalesced D+A+B = %v, want [%s]", finished, p)
	}

	ws.HandleOSC7(p, terminal.OSC7Event{Path: "/tmp/a"})
	ws.syncPaneRuntimeStates()
	ws.syncPaneRuntimeStates()
	if len(finished) != 1 {
		t.Fatalf("OnCommandFinished double-fired on unrelated metadata: %v", finished)
	}

	ws.HandleOSC133(p, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &exit0})
	ws.syncPaneRuntimeStates()
	ws.HandleEnv(p, map[string]string{"HOME": "/tmp"})
	ws.syncPaneRuntimeStates()
	if len(finished) != 2 {
		t.Fatalf("OnCommandFinished after single D while staying in Finished phase = %v, want len 2", finished)
	}
}

func TestWorkspaceClosePaneAndTabNotifyAndPruneOnError(t *testing.T) {
	loadGhostty(t)
	var closedPanes []string
	var clearedCovers []string
	failNext := false
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			if failNext {
				return nil, errors.New("dormant conn boom")
			}
			return newTestPipeConn(), nil
		},
		OnPaneClosed: func(paneID string) {
			closedPanes = append(closedPanes, paneID)
		},
		OnPaneCoverCleared: func(paneID string) {
			clearedCovers = append(clearedCovers, paneID)
		},
	})
	defer func() { _ = ws.Close() }()

	tabA, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab A: %v", err)
	}
	p1 := tabA.ActivePaneID
	splitTab, err := ws.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := splitTab.ActivePaneID
	if _, err := ws.OpenBackgroundTab(terminal.SessionLaunchSpec{Host: terminal.HostLocal}, "Dormant"); err != nil {
		t.Fatalf("OpenBackgroundTab: %v", err)
	}

	ws.SetPaneCover(p2, func() ui.Element { return ui.Box() })
	if err := ws.ClosePane(p2); err != nil {
		t.Fatalf("ClosePane(p2): %v", err)
	}
	if !reflect.DeepEqual(closedPanes, []string{p2}) || !reflect.DeepEqual(clearedCovers, []string{p2}) {
		t.Fatalf("after ClosePane(p2): closed=%v covers=%v", closedPanes, clearedCovers)
	}

	ws.SetPaneCover(p1, func() ui.Element { return ui.Box() })
	_ = ws.inputStateFor(p1)
	failNext = true
	if err := ws.CloseTab(tabA.ID); err == nil {
		t.Fatal("expected CloseTab error when dormant next tab fails")
	}
	if !reflect.DeepEqual(closedPanes, []string{p2, p1}) {
		t.Fatalf("OnPaneClosed after CloseTab error = %v, want [%s %s]", closedPanes, p2, p1)
	}
	if !reflect.DeepEqual(clearedCovers, []string{p2, p1}) {
		t.Fatalf("OnPaneCoverCleared after CloseTab error = %v, want [%s %s]", clearedCovers, p2, p1)
	}
	ws.inputMu.Lock()
	_, leaked := ws.paneInputs[p1]
	ws.inputMu.Unlock()
	if leaked {
		t.Fatalf("paneInputs leaked %q after CloseTab error", p1)
	}
}

func TestWarpAsyncCompletionNonBlockingAndCancellation(t *testing.T) {
	loadGhostty(t)
	ws := New(Config{InputMode: config.InputModeWarp, ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	st := ws.inputStateFor(paneID)

	started1 := make(chan struct{})
	release1 := make(chan struct{})
	release2 := make(chan struct{})
	var callMu sync.Mutex
	calls := 0
	ws.compComputeFn = func(ctx warpCompletionContext) warpCompletionResult {
		callMu.Lock()
		calls++
		n := calls
		callMu.Unlock()
		if n == 1 {
			close(started1)
			<-release1
			return warpCompletionResult{
				TokenStart: 0,
				TokenEnd:   len(ctx.Input),
				Items: []WarpCompletionItem{
					{Label: "stale-one", InsertText: "stale-one", Kind: "cmd"},
					{Label: "stale-two", InsertText: "stale-two", Kind: "cmd"},
				},
			}
		}
		<-release2
		return warpCompletionResult{
			TokenStart: 0,
			TokenEnd:   len(ctx.Input),
			Items: []WarpCompletionItem{
				{Label: "fresh-one", InsertText: "fresh-one", Kind: "cmd"},
				{Label: "fresh-two", InsertText: "fresh-two", Kind: "cmd"},
			},
		}
	}

	tt := ui.NewTester(ws.View, 900, 540)
	defer tt.Close()
	tt.Frame()

	st.setEditorText("gi")
	tt.Frame()
	keyDone := make(chan struct{})
	go func() {
		tt.Key(0, ui.KeyTab)
		close(keyDone)
	}()
	select {
	case <-keyDone:
	case <-time.After(time.Second):
		t.Fatal("Tab blocked UI thread while completion scan was pending")
	}
	select {
	case <-started1:
	case <-time.After(time.Second):
		t.Fatal("async completion worker did not start")
	}

	st.setEditorText("git")
	tt.Frame()
	tt.Key(0, ui.KeyTab)

	close(release1)
	time.Sleep(25 * time.Millisecond)
	tt.Frame()
	if st.compOpen.Peek() {
		t.Fatalf("stale completion opened popover: %+v", st.compItems.Peek())
	}

	close(release2)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if st.compOpen.Peek() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !st.compOpen.Peek() {
		t.Fatal("fresh async completion did not open popover")
	}
	items := st.compItems.Peek()
	if len(items) != 2 || items[0].Label != "fresh-one" {
		t.Fatalf("unexpected fresh completion items: %+v", items)
	}
}

func TestWarpSSHSkipsLocalEnvDiscoveryAndSwitchers(t *testing.T) {
	loadGhostty(t)
	tmpHome := t.TempDir()
	for _, d := range []string{
		filepath.Join(tmpHome, "miniconda3", "envs", "local-ml"),
		filepath.Join(tmpHome, ".nvm", "versions", "node", "v22.12.0"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	sshSpec := terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		SSH:  &terminal.SSHSpec{Host: "remote.example.com", User: "ops"},
	}
	if envs, ok := discoverCondaEnvs(sshSpec, PaneEnvInfo{Home: tmpHome}, nil); ok || len(envs) != 0 {
		t.Fatalf("discoverCondaEnvs(ssh) = (%v, %v), want (nil, false)", envs, ok)
	}
	if cat := discoverNodeVersions(sshSpec, PaneEnvInfo{Home: tmpHome}, nil); len(cat.Versions) != 0 {
		t.Fatalf("discoverNodeVersions(ssh) = %+v, want empty", cat)
	}
	if comp := completeCondaEnvs("", warpCompletionContext{Spec: sshSpec, Env: PaneEnvInfo{Home: tmpHome}}); len(comp) != 0 {
		t.Fatalf("completeCondaEnvs(ssh) = %+v, want empty", comp)
	}

	var conn *testPipeConn
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			conn = newTestPipeConn()
			return conn, nil
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), sshSpec)
	if err != nil {
		t.Fatalf("OpenTab(ssh): %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleEnv(paneID, map[string]string{"HOME": tmpHome})
	ws.syncPaneRuntimeStates()

	st := ws.inputStateFor(paneID)
	if st.condaHasAvail.Peek() || st.nodeHasAvail.Peek() {
		t.Fatalf("SSH pane exposed local env catalogs: conda=%v node=%v",
			st.condaHasAvail.Peek(), st.nodeHasAvail.Peek())
	}

	ws.HandleEnv(paneID, map[string]string{
		"HOME":              tmpHome,
		"CONDA_DEFAULT_ENV": "remote-py",
		"NVM_BIN":           "/home/ops/.nvm/versions/node/v20.11.0/bin",
	})
	ws.syncPaneRuntimeStates()

	tt := ui.NewTester(ws.View, 1000, 640)
	defer tt.Close()
	tt.Frame()

	tt.Click("Python environment " + paneID)
	tt.Frame()
	if st.condaMenuOpen.Peek() {
		t.Fatal("SSH pane must not open local conda switcher popover")
	}
	tt.Click("Node version " + paneID)
	tt.Frame()
	if st.nodeMenuOpen.Peek() {
		t.Fatal("SSH pane must not open local node switcher popover")
	}
	if got := conn.writtenString(); got != "" {
		t.Fatalf("SSH pane emitted unexpected switch command: %q", got)
	}
}

func TestWorkspaceSetInputModeNotifiesBashAndFishSafely(t *testing.T) {
	loadGhostty(t)
	var connMu sync.Mutex
	conns := make(map[string]*testPipeConn)
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, spec terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			c := newTestPipeConn()
			connMu.Lock()
			conns[spec.SessionID] = c
			connMu.Unlock()
			return c, nil
		},
	})
	defer func() { _ = ws.Close() }()

	bashReady, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu",
		Shell:            terminal.ShellBash,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab bashReady: %v", err)
	}
	fishReady, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu",
		Shell:            terminal.ShellFish,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab fishReady: %v", err)
	}
	bashUnboot, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellBash,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab bashUnboot: %v", err)
	}
	sshTab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellBash,
		SSH:              &terminal.SSHSpec{Host: "prod.example.com"},
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab sshTab: %v", err)
	}
	cmdTab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellCmd,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab cmdTab: %v", err)
	}

	ws.HandleOSC133(bashReady.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleEnv(bashReady.ActivePaneID, map[string]string{"NEOWARP_SHELL": "bash"})
	ws.HandleOSC133(fishReady.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleEnv(fishReady.ActivePaneID, map[string]string{"NEOWARP_SHELL": "fish"})
	ws.HandleOSC133(sshTab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleEnv(sshTab.ActivePaneID, map[string]string{"NEOWARP_SHELL": "bash"})
	ws.HandleOSC133(cmdTab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})

	connFor := func(paneID string) *testPipeConn {
		sess := ws.SessionForPane(paneID)
		connMu.Lock()
		defer connMu.Unlock()
		return conns[sess.ID()]
	}
	waitSubstr := func(c *testPipeConn, sub string) bool {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(c.writtenString(), sub) {
				return true
			}
			time.Sleep(5 * time.Millisecond)
		}
		return strings.Contains(c.writtenString(), sub)
	}

	ws.SetInputMode(config.InputModeShell)
	if !waitSubstr(connFor(bashReady.ActivePaneID), "NW_MODE:shell\r") {
		t.Fatalf("bash pane missed NW_MODE:shell: %q", connFor(bashReady.ActivePaneID).writtenString())
	}
	if !waitSubstr(connFor(fishReady.ActivePaneID), "NW_MODE:shell\r") {
		t.Fatalf("fish pane missed NW_MODE:shell: %q", connFor(fishReady.ActivePaneID).writtenString())
	}
	for name, pid := range map[string]string{
		"bashUnboot": bashUnboot.ActivePaneID,
		"ssh":        sshTab.ActivePaneID,
		"cmd":        cmdTab.ActivePaneID,
	} {
		if got := connFor(pid).writtenString(); strings.Contains(got, "NW_MODE:") {
			t.Fatalf("%s pane unexpectedly received mode sentinel: %q", name, got)
		}
	}

	ws.SetInputMode(config.InputModeWarp)
	if !waitSubstr(connFor(bashReady.ActivePaneID), "NW_MODE:warp\r") {
		t.Fatalf("bash pane missed NW_MODE:warp: %q", connFor(bashReady.ActivePaneID).writtenString())
	}
	if !waitSubstr(connFor(fishReady.ActivePaneID), "NW_MODE:warp\r") {
		t.Fatalf("fish pane missed NW_MODE:warp: %q", connFor(fishReady.ActivePaneID).writtenString())
	}

	rawBash, err := bootstrap.Scripts.ReadFile("bash.sh")
	if err != nil {
		t.Fatalf("read bash.sh: %v", err)
	}
	bashSrc := string(rawBash)
	for _, needle := range []string{
		"__neowarp_orig_ps1",
		"__neowarp_enter_warp_mode",
		"__neowarp_enter_shell_mode",
		"NW_MODE:warp()",
		"NW_MODE:shell()",
		`\033[1A\033[2K\r\033[?25h`,
		`\033[1A\033[2K\r\033[?25l`,
		`"${PROMPT_COMMAND[@]}"`,
	} {
		if !strings.Contains(bashSrc, needle) {
			t.Fatalf("bash.sh missing %q", needle)
		}
	}

	rawFish, err := bootstrap.Scripts.ReadFile("fish.fish")
	if err != nil {
		t.Fatalf("read fish.fish: %v", err)
	}
	fishSrc := string(rawFish)
	for _, needle := range []string{
		"function NW_MODE:warp",
		"function NW_MODE:shell",
		"__neowarp_enter_warp_mode",
		"__neowarp_enter_shell_mode",
		`\033[1A\033[2K\r\033[?25h`,
		`\033[1A\033[2K\r\033[?25l`,
		"__neowarp_original_fish_prompt",
		"__neowarp_original_fish_right_prompt",
	} {
		if !strings.Contains(fishSrc, needle) {
			t.Fatalf("fish.fish missing %q", needle)
		}
	}
}

func TestWorkspaceHandoffPreservesExplicitVsAutoTitle(t *testing.T) {
	loadGhostty(t)
	w1 := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = w1.Close() }()

	autoTab, err := w1.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellBash,
		CWD:   "/work/alpha",
	})
	if err != nil {
		t.Fatalf("OpenTab auto: %v", err)
	}
	pinnedTab, err := w1.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellPwsh,
		CWD:   "/work/prod",
	}, "Pinned Prod")
	if err != nil {
		t.Fatalf("OpenTabWithTitle pinned: %v", err)
	}
	if err := w1.SelectTab(autoTab.ID); err != nil {
		t.Fatalf("SelectTab auto: %v", err)
	}

	raw, err := json.Marshal(w1.ExportHandoffState())
	if err != nil {
		t.Fatalf("marshal handoff: %v", err)
	}
	var decoded WorkspaceHandoffState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal handoff: %v", err)
	}

	w2 := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = w2.Close() }()
	if err := w2.RestoreHandoffState(decoded); err != nil {
		t.Fatalf("RestoreHandoffState: %v", err)
	}

	tabs := w2.Tabs()
	if len(tabs) != 2 {
		t.Fatalf("restored tabs = %d, want 2", len(tabs))
	}
	if tabs[0].Title != "alpha" || w2.Manager().IsTabTitleExplicit(tabs[0].ID) {
		t.Fatalf("restored auto tab froze title: title=%q explicit=%v",
			tabs[0].Title, w2.Manager().IsTabTitleExplicit(tabs[0].ID))
	}
	if tabs[1].Title != "Pinned Prod" || !w2.Manager().IsTabTitleExplicit(tabs[1].ID) {
		t.Fatalf("restored explicit tab lost explicit flag: title=%q explicit=%v",
			tabs[1].Title, w2.Manager().IsTabTitleExplicit(tabs[1].ID))
	}

	w2.HandleOSC7(tabs[0].ActivePaneID, terminal.OSC7Event{Path: "/work/beta"})
	got0, _ := w2.Manager().Tab(tabs[0].ID)
	if got0.Title != "beta" {
		t.Fatalf("restored auto tab did not update on OSC 7: got %q, want beta", got0.Title)
	}
	w2.Manager().HandleTitle(tabs[0].ActivePaneID, "nvim README.md")
	got0, _ = w2.Manager().Tab(tabs[0].ID)
	if got0.Title != "nvim README.md" {
		t.Fatalf("restored auto tab did not update on OSC 0/2: got %q, want nvim README.md", got0.Title)
	}

	if err := w2.SelectTab(tabs[1].ID); err != nil {
		t.Fatalf("SelectTab pinned: %v", err)
	}
	tabs = w2.Tabs()
	w2.HandleOSC7(tabs[1].ActivePaneID, terminal.OSC7Event{Path: "/work/other"})
	w2.Manager().HandleTitle(tabs[1].ActivePaneID, "ignored")
	got1, _ := w2.Manager().Tab(tabs[1].ID)
	if got1.Title != "Pinned Prod" || pinnedTab.Title != "Pinned Prod" {
		t.Fatalf("restored explicit tab title mutated: got %q, want Pinned Prod", got1.Title)
	}
}

func TestWarpInputPostEditSyncOnCommandsAndShortcuts(t *testing.T) {
	loadGhostty(t)
	ws := New(Config{InputMode: config.InputModeWarp, ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	tt := ui.NewTester(ws.View, 900, 540)
	defer tt.Close()
	tt.Frame()

	st := ws.inputStateFor(paneID)

	for _, cmdName := range []string{"paste", "pasteAndMatchStyle", "cut", "undo", "redo"} {
		st.ed.Buffer.Reset("echo a")
		st.linesSig.Set(1)
		st.ghostFull = "echo alpha"
		st.ed.SetSuggestion(st.ed.Buffer.Len(), "lpha")
		if ws.handlePaneInputEvent(st, editor.InputEvent{Kind: editor.InputCommand, Text: cmdName}) {
			t.Fatalf("InputCommand(%q) must not be swallowed before native editor dispatch", cmdName)
		}
		st.ed.Buffer.Reset("line1\nline2\nline3")
		tt.Frame()
		if st.linesSig.Peek() != 3 {
			t.Fatalf("InputCommand(%q) linesSig = %d, want 3", cmdName, st.linesSig.Peek())
		}
		if st.ghostFull != "" {
			t.Fatalf("InputCommand(%q) left stale ghost %q", cmdName, st.ghostFull)
		}
	}

	shortcutCases := []struct {
		name string
		mods ui.Modifiers
		key  ui.Key
	}{
		{name: "Ctrl+V", mods: ui.Ctrl, key: ui.KeyV},
		{name: "Cmd+V", mods: ui.Cmd, key: ui.KeyV},
		{name: "Ctrl+Z", mods: ui.Ctrl, key: ui.KeyZ},
		{name: "Cmd+Z", mods: ui.Cmd, key: ui.KeyZ},
		{name: "Ctrl+Shift+Z", mods: ui.Ctrl | ui.Shift, key: ui.KeyZ},
		{name: "Cmd+Shift+Z", mods: ui.Cmd | ui.Shift, key: ui.KeyZ},
		{name: "Ctrl+Y", mods: ui.Ctrl, key: ui.KeyY},
		{name: "Cmd+Y", mods: ui.Cmd, key: ui.KeyY},
		{name: "Ctrl+X", mods: ui.Ctrl, key: ui.KeyX},
		{name: "Cmd+X", mods: ui.Cmd, key: ui.KeyX},
	}
	for _, tc := range shortcutCases {
		st.ed.Buffer.Reset("echo a")
		st.linesSig.Set(1)
		st.ghostFull = "echo alpha"
		st.ed.SetSuggestion(st.ed.Buffer.Len(), "lpha")
		if ws.handlePaneInputEvent(st, editor.InputEvent{Kind: editor.InputKeyDown, Mods: tc.mods, Key: tc.key}) {
			t.Fatalf("%s must not be swallowed before native editor dispatch", tc.name)
		}
		st.ed.Buffer.Reset("first\nsecond")
		tt.Frame()
		if st.linesSig.Peek() != 2 {
			t.Fatalf("%s linesSig = %d, want 2", tc.name, st.linesSig.Peek())
		}
		if st.ghostFull != "" {
			t.Fatalf("%s left stale ghost %q", tc.name, st.ghostFull)
		}
	}
}

func TestWorkspaceSetInputModeRequiresConfirmedShellForUnixShells(t *testing.T) {
	loadGhostty(t)
	var connMu sync.Mutex
	conns := make(map[string]*testPipeConn)
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, spec terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			c := newTestPipeConn()
			connMu.Lock()
			conns[spec.SessionID] = c
			connMu.Unlock()
			return c, nil
		},
	})
	defer func() { _ = ws.Close() }()

	pwshTab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab pwsh: %v", err)
	}
	type unixCase struct {
		name      string
		shell     terminal.ShellKind
		host      terminal.HostTarget
		wslDistro string
		paneID    string
	}
	unixCases := []unixCase{
		{name: "zsh", shell: terminal.ShellZsh, host: terminal.HostWSL, wslDistro: "Ubuntu"},
		{name: "bash", shell: terminal.ShellBash, host: terminal.HostWSL, wslDistro: "Ubuntu"},
		{name: "fish", shell: terminal.ShellFish, host: terminal.HostLocal},
	}
	for i := range unixCases {
		tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
			Host:             unixCases[i].host,
			WSLDistro:        unixCases[i].wslDistro,
			Shell:            unixCases[i].shell,
			ShellIntegration: true,
		})
		if err != nil {
			t.Fatalf("OpenTab %s: %v", unixCases[i].name, err)
		}
		unixCases[i].paneID = tab.ActivePaneID
		ws.HandleOSC133(tab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	}
	ws.HandleOSC133(pwshTab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})

	connFor := func(paneID string) *testPipeConn {
		sess := ws.SessionForPane(paneID)
		connMu.Lock()
		defer connMu.Unlock()
		return conns[sess.ID()]
	}
	waitSubstr := func(c *testPipeConn, sub string) bool {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(c.writtenString(), sub) {
				return true
			}
			time.Sleep(5 * time.Millisecond)
		}
		return strings.Contains(c.writtenString(), sub)
	}

	ws.SetInputMode(config.InputModeShell)
	if !waitSubstr(connFor(pwshTab.ActivePaneID), "NW_MODE:shell\r") {
		t.Fatalf("pwsh pane missed NW_MODE:shell: %q", connFor(pwshTab.ActivePaneID).writtenString())
	}
	ws.SetInputMode(config.InputModeWarp)
	if !waitSubstr(connFor(pwshTab.ActivePaneID), "NW_MODE:warp\r") {
		t.Fatalf("pwsh pane missed NW_MODE:warp: %q", connFor(pwshTab.ActivePaneID).writtenString())
	}
	for _, tc := range unixCases {
		if got := connFor(tc.paneID).writtenString(); strings.Contains(got, "NW_MODE:") {
			t.Fatalf("unconfirmed %s pane with PromptCount>0 leaked mode frame: %q", tc.name, got)
		}
	}

	for _, tc := range unixCases {
		ws.HandleEnv(tc.paneID, map[string]string{"NEOWARP_SHELL": tc.name})
	}
	ws.SetInputMode(config.InputModeShell)
	for _, tc := range unixCases {
		if !waitSubstr(connFor(tc.paneID), "NW_MODE:shell\r") {
			t.Fatalf("confirmed %s pane missed NW_MODE:shell: %q", tc.name, connFor(tc.paneID).writtenString())
		}
		got := connFor(tc.paneID).writtenString()
		if strings.Count(got, "NW_MODE:shell\r") != 1 || strings.Contains(got, "NW_MODE:warp") {
			t.Fatalf("confirmed %s pane saw pre-confirmation mode leak: %q", tc.name, got)
		}
	}

	ws.SetInputMode(config.InputModeWarp)
	for _, tc := range unixCases {
		if !waitSubstr(connFor(tc.paneID), "NW_MODE:warp\r") {
			t.Fatalf("confirmed %s pane missed NW_MODE:warp: %q", tc.name, connFor(tc.paneID).writtenString())
		}
	}
}

func TestWorkspaceHostedPTYHotSwapPreservesLiveShellAndBackgroundTab(t *testing.T) {
	loadGhostty(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ep, err := ipc.NamedEndpoint(t.TempDir(), "pty-ws-swap")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("ipc.Listen: %v", err)
	}
	srv := ptyhost.NewServer(ptyhost.ServerConfig{
		Version:      "test",
		BinaryHash:   strings.Repeat("c", 64),
		GraceTimeout: 10 * time.Second,
		IdleTimeout:  time.Minute,
	})
	defer srv.Close()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	defer func() {
		cancel()
		_ = ln.Close()
		<-srvDone
	}()

	shellCmd := []string{"/bin/sh"}
	if runtime.GOOS == "windows" {
		shellCmd = []string{"cmd.exe"}
	}

	mgr1 := ptyhost.NewManager(ptyhost.ManagerConfig{DefaultEndpoint: &ep})
	defer mgr1.Close()
	w1 := New(Config{PTYHost: mgr1})

	tab1, err := w1.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Command: shellCmd,
		CWD:     t.TempDir(),
	}, "bg-live")
	if err != nil {
		t.Fatalf("OpenTab 1: %v", err)
	}
	tab2, err := w1.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Command: shellCmd,
		CWD:     t.TempDir(),
	}, "fg-live")
	if err != nil {
		t.Fatalf("OpenTab 2: %v", err)
	}
	if _, err := w1.OpenBackgroundTab(terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Command: shellCmd,
		CWD:     t.TempDir(),
	}, "dormant-tab"); err != nil {
		t.Fatalf("OpenBackgroundTab: %v", err)
	}

	sess1 := w1.SessionForPane(tab1.ActivePaneID)
	sess2 := w1.SessionForPane(tab2.ActivePaneID)
	ref1, ok1 := sess1.HostRef()
	ref2, ok2 := sess2.HostRef()
	if !ok1 || !ok2 {
		t.Fatalf("expected hosted refs: ok1=%v ok2=%v", ok1, ok2)
	}

	w1.HandleOSC133(tab2.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	if active := w1.HasActiveTerminalWork(); len(active) != 1 || !active[0].SurvivesHotSwap {
		t.Fatalf("HasActiveTerminalWork = %+v, want 1 surviving hosted pane", active)
	}
	if interruptible := w1.HasInterruptibleTerminalWork(); len(interruptible) != 0 {
		t.Fatalf("HasInterruptibleTerminalWork = %+v, want empty for hosted pane", interruptible)
	}

	cliCheck, err := ptyhost.Dial(ctx, ep)
	if err != nil {
		t.Fatalf("ptyhost.Dial: %v", err)
	}
	defer func() { _ = cliCheck.Close() }()
	st1, err := cliCheck.Status(ctx, ref1.SessionID)
	if err != nil || st1.PID <= 0 {
		t.Fatalf("Status(ref1): st=%+v err=%v", st1, err)
	}
	st2, err := cliCheck.Status(ctx, ref2.SessionID)
	if err != nil || st2.PID <= 0 {
		t.Fatalf("Status(ref2): st=%+v err=%v", st2, err)
	}

	if err := w1.WritePaneInput(tab2.ActivePaneID, "echo BEFORE_WS_SWAP\r"); err != nil {
		t.Fatalf("WritePaneInput before swap: %v", err)
	}
	waitTermContains := func(term *mygoterm.Terminal, needle string) {
		t.Helper()
		dl := time.Now().Add(5 * time.Second)
		for time.Now().Before(dl) {
			if strings.Contains(term.Text(), needle) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("terminal text never contained %q; got %q", needle, term.Text())
	}
	waitTermContains(sess2.Terminal(), "BEFORE_WS_SWAP")

	raw, err := json.Marshal(w1.ExportHandoffState())
	if err != nil {
		t.Fatalf("Marshal handoff: %v", err)
	}
	var decoded WorkspaceHandoffState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal handoff: %v", err)
	}

	mgr2 := ptyhost.NewManager(ptyhost.ManagerConfig{DefaultEndpoint: &ep})
	defer mgr2.Close()
	w2 := New(Config{PTYHost: mgr2})
	if err := w2.RestoreHandoffState(decoded); err != nil {
		t.Fatalf("RestoreHandoffState: %v", err)
	}
	if err := w1.DetachForHotSwap(); err != nil {
		t.Fatalf("w1.DetachForHotSwap: %v", err)
	}
	mgr1.Close()

	tabs2 := w2.Tabs()
	if len(tabs2) != 3 {
		t.Fatalf("w2 tabs = %d, want 3", len(tabs2))
	}
	if !w2.Manager().IsTabDormant(tabs2[2].ID) {
		t.Fatal("tab 3 should stay dormant across hot swap")
	}
	rRef1, rOK1 := w2.SessionForPane(tabs2[0].ActivePaneID).HostRef()
	rRef2, rOK2 := w2.SessionForPane(tabs2[1].ActivePaneID).HostRef()
	if !rOK1 || rRef1.SessionID != ref1.SessionID || !rOK2 || rRef2.SessionID != ref2.SessionID {
		t.Fatalf("reattached refs mismatch: got (%v,%q) (%v,%q), want %q & %q",
			rOK1, rRef1.SessionID, rOK2, rRef2.SessionID, ref1.SessionID, ref2.SessionID)
	}
	if !procutil.IsProcessAlive(st1.PID) || !procutil.IsProcessAlive(st2.PID) {
		t.Fatalf("expected shell PIDs %d and %d to stay alive after v1 detach", st1.PID, st2.PID)
	}

	if err := w2.WritePaneInput(tabs2[1].ActivePaneID, "echo AFTER_WS_SWAP\r"); err != nil {
		t.Fatalf("WritePaneInput after swap: %v", err)
	}
	waitTermContains(w2.TerminalForPane(tabs2[1].ActivePaneID), "AFTER_WS_SWAP")

	if err := w2.Close(); err != nil {
		t.Fatalf("w2.Close: %v", err)
	}
	dl := time.Now().Add(5 * time.Second)
	for time.Now().Before(dl) {
		list, lerr := cliCheck.List(ctx)
		if lerr == nil && len(list.Sessions) == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	list, _ := cliCheck.List(ctx)
	t.Fatalf("expected normal w2.Close to reap hosted sessions, still have %+v", list.Sessions)
}

func TestWorkspaceHotSwapPreservesGeometryPromptMetaLivePrefsAndReload(t *testing.T) {
	loadGhostty(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ep, err := ipc.NamedEndpoint(t.TempDir(), "pty-ws-geom")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("ipc.Listen: %v", err)
	}
	srv := ptyhost.NewServer(ptyhost.ServerConfig{
		Version:      "test",
		BinaryHash:   strings.Repeat("d", 64),
		GraceTimeout: 10 * time.Second,
		IdleTimeout:  time.Minute,
	})
	defer srv.Close()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	defer func() {
		cancel()
		_ = ln.Close()
		<-srvDone
	}()

	shellCmd := []string{"/bin/sh"}
	if runtime.GOOS == "windows" {
		shellCmd = []string{"cmd.exe"}
	}

	mgr1 := ptyhost.NewManager(ptyhost.ManagerConfig{DefaultEndpoint: &ep})
	defer mgr1.Close()
	w1 := New(Config{PTYHost: mgr1, InputMode: config.InputModeWarp})

	tab1, err := w1.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{
		Host:       terminal.HostLocal,
		Command:    shellCmd,
		CWD:        t.TempDir(),
		Cols:       120,
		Rows:       38,
		CellWidth:  9,
		CellHeight: 18,
	}, "bg-split")
	if err != nil {
		t.Fatalf("OpenTab 1: %v", err)
	}
	splitTab, err := w1.SplitPane(ctx, tab1.ActivePaneID, terminal.SplitHorizontal, terminal.SessionLaunchSpec{
		Host:       terminal.HostLocal,
		Command:    shellCmd,
		CWD:        t.TempDir(),
		Cols:       118,
		Rows:       36,
		CellWidth:  9,
		CellHeight: 18,
	})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	bgSecondPane := splitTab.ActivePaneID
	if bgSecondPane == tab1.ActivePaneID {
		t.Fatalf("expected split to activate second pane, got %q", bgSecondPane)
	}

	tab2, err := w1.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		Command:          shellCmd,
		CWD:              t.TempDir(),
		ShellIntegration: true,
		Cols:             140,
		Rows:             44,
		CellWidth:        10,
		CellHeight:       20,
	}, "fg-geom")
	if err != nil {
		t.Fatalf("OpenTab 2: %v", err)
	}

	w1.SetTerminalPrefs(TerminalPrefs{
		CursorType:       config.CursorBar,
		CursorBlink:      false,
		MinimumContrast:  4.5,
		FontLigatures:    false,
		ScrollMultiplier: 4,
		CopyOnSelect:     false,
		OptionAsAlt:      true,
		MiddleClickPaste: false,
		RightClickAction: config.RightClickPaste,
		ClipboardPolicy:  config.ClipboardReadWrite,
		ShowExitMessage:  true,
		Padding:          4,
		DimInactivePanes: false,
		InputPosition:    config.InputPositionBottom,
	})
	w1.SetTheme(theme.Campbell())
	w1.SetDefaultScrollbackBytes(2 << 20)

	handoff := w1.ExportHandoffState()
	bgSnap := handoff.Tabs[0].Panes[bgSecondPane]
	if bgSnap.Cols != 118 || bgSnap.Rows != 36 {
		t.Fatalf("exported bg pane dims = %dx%d, want 118x36", bgSnap.Cols, bgSnap.Rows)
	}
	fgSnap := handoff.Tabs[1].Panes[tab2.ActivePaneID]
	if fgSnap.Cols != 140 || fgSnap.Rows != 44 || fgSnap.CellWidth != 10 || fgSnap.CellHeight != 20 {
		t.Fatalf("exported fg pane dims = %dx%d (%dx%d), want 140x44 (10x20)",
			fgSnap.Cols, fgSnap.Rows, fgSnap.CellWidth, fgSnap.CellHeight)
	}

	mgr2 := ptyhost.NewManager(ptyhost.ManagerConfig{DefaultEndpoint: &ep})
	defer mgr2.Close()
	w2 := New(Config{PTYHost: mgr2, InputMode: config.InputModeWarp})
	defer func() { _ = w2.Close() }()
	if err := w2.RestoreHandoffState(handoff); err != nil {
		t.Fatalf("RestoreHandoffState: %v", err)
	}
	if err := w1.DetachForHotSwap(); err != nil {
		t.Fatalf("DetachForHotSwap: %v", err)
	}

	tabs2 := w2.Tabs()
	if len(tabs2) != 2 {
		t.Fatalf("restored tabs = %d, want 2", len(tabs2))
	}
	if tabs2[0].ActivePaneID == tabs2[0].Root.First.ID {
		t.Fatalf("background split tab lost active second pane: active=%q first=%q",
			tabs2[0].ActivePaneID, tabs2[0].Root.First.ID)
	}
	bgCols, bgRows, _, _ := w2.SessionForPane(tabs2[0].ActivePaneID).Dimensions()
	if bgCols != 118 || bgRows != 36 {
		t.Fatalf("background hosted pane squeezed to %dx%d, want 118x36", bgCols, bgRows)
	}
	fgCols, fgRows := w2.TerminalForPane(tabs2[1].ActivePaneID).Size()
	if fgCols != 140 || fgRows != 44 {
		t.Fatalf("foreground terminal size = %dx%d, want 140x44", fgCols, fgRows)
	}

	var pipeConn *testPipeConn
	wsReload := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			pipeConn = newTestPipeConn()
			return pipeConn, nil
		},
	})
	defer func() { _ = wsReload.Close() }()
	rtab, err := wsReload.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab reload: %v", err)
	}
	wsReload.HandleOSC133(rtab.ActivePaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	wsReload.HandleEnv(rtab.ActivePaneID, map[string]string{
		"NEOWARP_SHELL":                 "pwsh",
		"NEOWARP_SHELL_INTEGRATION_VER": "00000000",
	})
	wsReload.syncPaneRuntimeStates()
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && !strings.Contains(pipeConn.writtenString(), "NW_RELOAD\r") {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(pipeConn.writtenString(), "NW_RELOAD\r") {
		t.Fatalf("expected NW_RELOAD sentinel on version mismatch, got %q", pipeConn.writtenString())
	}
	wsReload.syncPaneRuntimeStates()
	time.Sleep(30 * time.Millisecond)
	if strings.Count(pipeConn.writtenString(), "NW_RELOAD\r") != 1 {
		t.Fatalf("expected NW_RELOAD once per target version, got %q", pipeConn.writtenString())
	}
}

func TestWorkspaceReattachOrphanPTYSessions(t *testing.T) {
	loadGhostty(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	ep, err := ipc.NamedEndpoint(dataDir, "pty-orphan-ws")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("ipc.Listen: %v", err)
	}
	srv := ptyhost.NewServer(ptyhost.ServerConfig{
		Version:      "test",
		BinaryHash:   strings.Repeat("e", 64),
		GraceTimeout: 10 * time.Second,
		IdleTimeout:  time.Minute,
	})
	defer srv.Close()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	defer func() {
		cancel()
		_ = ln.Close()
		<-srvDone
	}()

	leasePath, err := ipc.WriteHostLease(dataDir, ipc.HostLease{
		Role:            "pty",
		Version:         "test",
		BinaryHash:      strings.Repeat("e", 64),
		ProtocolVersion: ptyhost.ProtocolVersion,
		EndpointKind:    string(ep.Kind),
		EndpointAddress: ep.Address,
	})
	if err != nil {
		t.Fatalf("WriteHostLease: %v", err)
	}
	defer ipc.RemoveHostLease(leasePath)

	shellCmd := []string{"/bin/sh"}
	if runtime.GOOS == "windows" {
		shellCmd = []string{"cmd.exe"}
	}

	mgr1 := ptyhost.NewManager(ptyhost.ManagerConfig{DataDir: dataDir, DefaultEndpoint: &ep})
	mc, _, err := mgr1.CreateAndAttach(ctx, ptyhost.CreateParams{
		Command: shellCmd,
		CWD:     t.TempDir(),
		Host:    string(terminal.HostLocal),
		Shell:   string(terminal.ShellCmd),
		Cols:    112,
		Rows:    34,
	}, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("CreateAndAttach: %v", err)
	}
	origID := mc.HostRef().SessionID
	if _, err := mc.Write([]byte("echo ORPHAN_SURVIVED_777\r\n")); err != nil {
		t.Fatalf("Write orphan: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	_ = mc.Detach()
	_ = mc.Close()
	mgr1.Close()

	mgr2 := ptyhost.NewManager(ptyhost.ManagerConfig{DataDir: dataDir})
	defer mgr2.Close()
	ws := New(Config{PTYHost: mgr2})
	defer func() { _ = ws.Close() }()

	if n := ws.ReattachOrphanPTYSessions(ctx); n != 1 {
		t.Fatalf("ReattachOrphanPTYSessions() = %d, want 1", n)
	}
	if n := ws.ReattachOrphanPTYSessions(ctx); n != 0 {
		t.Fatalf("second ReattachOrphanPTYSessions() = %d, want 0", n)
	}
	tabs := ws.Tabs()
	if len(tabs) != 1 {
		t.Fatalf("tabs = %d, want 1", len(tabs))
	}
	ref, ok := ws.SessionForPane(tabs[0].ActivePaneID).HostRef()
	if !ok || ref.SessionID != origID {
		t.Fatalf("reattached ref = (%+v, %v), want %q", ref, ok, origID)
	}
	cols, rows := ws.TerminalForPane(tabs[0].ActivePaneID).Size()
	if cols != 112 || rows != 34 {
		t.Fatalf("reattached orphan dims = %dx%d, want 112x34", cols, rows)
	}
}

func TestWorkspaceHotSwapFallbackClearsStaleWSLCommandAndRestoresPromptState(t *testing.T) {
	loadGhostty(t)
	ctx := context.Background()

	var preparedSpec terminal.SessionLaunchSpec
	var pipeConn *testPipeConn
	deadEP, err := ipc.NamedEndpoint(t.TempDir(), "pty-dead-fallback")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	deadMgr := ptyhost.NewManager(ptyhost.ManagerConfig{DefaultEndpoint: &deadEP})
	defer deadMgr.Close()

	ws := New(Config{
		PTYHost:   deadMgr,
		InputMode: config.InputModeWarp,
		PrepareSpec: func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionLaunchSpec, error) {
			preparedSpec = spec.Clone()
			return spec, nil
		},
		ConnFactory: nil,
	})
	_ = ws.Close()

	wsFallback := New(Config{
		PTYHost:   deadMgr,
		InputMode: config.InputModeWarp,
		PrepareSpec: func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionLaunchSpec, error) {
			preparedSpec = spec.Clone()
			return spec, nil
		},
		OSCParserFactory: func() terminal.OSCStreamParser {
			return shell.NewOSCParser()
		},
	})
	defer func() { _ = wsFallback.Close() }()

	_, _ = wsFallback.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu",
		Shell:            terminal.ShellZsh,
		CWD:              "/home/dev/live-dir",
		Command:          []string{"wsl.exe", "--distribution", "Ubuntu", "--cd", "/home/dev/stale-dir"},
		ShellIntegration: true,
		PTYHostAttach: &terminal.PTYHostAttach{
			EndpointKind:    string(deadEP.Kind),
			EndpointAddress: deadEP.Address,
			SessionID:       "missing-session",
			ProtocolVersion: ptyhost.ProtocolVersion,
		},
	})
	if len(preparedSpec.Command) != 0 {
		t.Fatalf("expected stale WSL command cleared before PrepareSpec, got %v", preparedSpec.Command)
	}
	if preparedSpec.CWD != "/home/dev/live-dir" {
		t.Fatalf("expected live CWD preserved for fallback PrepareSpec, got %q", preparedSpec.CWD)
	}

	wsPrompt := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			pipeConn = newTestPipeConn()
			return pipeConn, nil
		},
	})
	defer func() { _ = wsPrompt.Close() }()
	tab, err := wsPrompt.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab prompt: %v", err)
	}
	exitCode := 0
	wsPrompt.Manager().RestorePanePromptState(tab.ActivePaneID, 3, session.PromptPhaseInput, false, &exitCode)
	wsPrompt.HandleEnv(tab.ActivePaneID, map[string]string{"NEOWARP_SHELL": "pwsh"})
	if !wsPrompt.SubmitCommand(tab.ActivePaneID, "echo hello") {
		t.Fatal("SubmitCommand failed after RestorePanePromptState")
	}
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && !strings.Contains(pipeConn.writtenString(), "NW_V1:") {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(pipeConn.writtenString(), "NW_V1:") {
		t.Fatalf("expected NW_V1 Warp framing after RestorePanePromptState, got %q", pipeConn.writtenString())
	}
	wsPrompt.SetInputMode(config.InputModeShell)
	dl = time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && !strings.Contains(pipeConn.writtenString(), "NW_MODE:shell\r") {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(pipeConn.writtenString(), "NW_MODE:shell\r") {
		t.Fatalf("expected NW_MODE:shell after RestorePanePromptState, got %q", pipeConn.writtenString())
	}
}
