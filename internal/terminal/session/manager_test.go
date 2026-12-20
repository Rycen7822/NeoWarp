package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

type fakeHandle struct {
	id   string
	spec terminal.SessionLaunchSpec

	mu           sync.Mutex
	visible      bool
	focused      bool
	closed       bool
	visibleCalls []bool
	focusedCalls []bool
	closeCalls   int
}

func (f *fakeHandle) ID() string                       { return f.id }
func (f *fakeHandle) Spec() terminal.SessionLaunchSpec { return f.spec }
func (f *fakeHandle) Resize(_, _ int) error            { return nil }

func (f *fakeHandle) SetVisible(v bool) {
	f.mu.Lock()
	f.visible = v
	f.visibleCalls = append(f.visibleCalls, v)
	f.mu.Unlock()
}

func (f *fakeHandle) SetFocused(v bool) {
	f.mu.Lock()
	f.focused = v
	f.focusedCalls = append(f.focusedCalls, v)
	f.mu.Unlock()
}

func (f *fakeHandle) Close() error {
	f.mu.Lock()
	f.closed = true
	f.closeCalls++
	f.mu.Unlock()
	return nil
}

func (f *fakeHandle) state() (visible, focused, closed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.visible, f.focused, f.closed
}

type fakeFactory struct {
	created atomic.Int64
	mu      sync.Mutex
	handles map[string]*fakeHandle
	failErr error
}

func newFakeFactory() *fakeFactory {
	return &fakeFactory{handles: make(map[string]*fakeHandle)}
}

func (ff *fakeFactory) make(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
	ff.mu.Lock()
	err := ff.failErr
	ff.mu.Unlock()
	if err != nil {
		return nil, err
	}
	h := &fakeHandle{id: spec.SessionID, spec: spec}
	ff.created.Add(1)
	ff.mu.Lock()
	ff.handles[spec.SessionID] = h
	ff.mu.Unlock()
	return h, nil
}

func (ff *fakeFactory) get(sessionID string) *fakeHandle {
	ff.mu.Lock()
	defer ff.mu.Unlock()
	return ff.handles[sessionID]
}

func TestTabManagerDormantZeroEagerCreationUntilActivation(t *testing.T) {
	ff := newFakeFactory()
	bm := NewBudgetManager(terminal.BudgetConfig{
		PerTerminalScrollbackBytes: 4 << 20,
		GlobalScrollbackBytes:      64 << 20,
	})
	mgr := NewTabManager(ff.make, WithBudget(bm))
	defer func() { _ = mgr.CloseAll() }()

	layouts := []config.TabLayout{
		{Title: "Main", Host: "local", Shell: "pwsh", CWD: `D:\dev\main`},
		{Title: "Ubuntu", Host: "wsl", WSLDistro: "Ubuntu-24.04", Shell: "zsh", CWD: "/home/dev"},
		{Title: "Logs", Host: "local", Shell: "bash", CWD: `D:\dev\logs`},
	}

	restored, err := mgr.RestoreTabs(layouts)
	if err != nil {
		t.Fatalf("RestoreTabs: %v", err)
	}
	if len(restored) != 3 {
		t.Fatalf("restored count = %d, want 3", len(restored))
	}
	if ff.created.Load() != 0 {
		t.Fatalf("factory called %d times on RestoreTabs, want 0", ff.created.Load())
	}
	if snap := bm.Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
		t.Fatalf("budget reserved on dormant RestoreTabs: %+v", snap)
	}
	for _, tab := range restored {
		if !mgr.IsTabDormant(tab.ID) || tab.Visible {
			t.Fatalf("expected tab %s dormant and hidden, got dormant=%v visible=%v",
				tab.ID, mgr.IsTabDormant(tab.ID), tab.Visible)
		}
	}

	bgTab, err := mgr.OpenBackgroundTab(terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  `D:\dev\bg`,
	}, "Background")
	if err != nil {
		t.Fatalf("OpenBackgroundTab: %v", err)
	}
	if ff.created.Load() != 0 || !mgr.IsTabDormant(bgTab.ID) {
		t.Fatalf("OpenBackgroundTab materialized eagerly: created=%d dormant=%v",
			ff.created.Load(), mgr.IsTabDormant(bgTab.ID))
	}

	if err := mgr.SelectTab(restored[0].ID); err != nil {
		t.Fatalf("SelectTab(0): %v", err)
	}
	if ff.created.Load() != 1 {
		t.Fatalf("after activating tab 0, created = %d, want 1", ff.created.Load())
	}
	if mgr.IsTabDormant(restored[0].ID) {
		t.Fatal("tab 0 still dormant after activation")
	}
	for _, id := range []string{restored[1].ID, restored[2].ID, bgTab.ID} {
		if !mgr.IsTabDormant(id) {
			t.Fatalf("background tab %s should still be dormant", id)
		}
	}
	if snap := bm.Snapshot(); snap.ActiveSessions != 1 || snap.ReservedScrollback != 4<<20 {
		t.Fatalf("unexpected budget after 1 activation: %+v", snap)
	}

	h0Raw, _ := mgr.SessionHandle(restored[0].ActivePaneID)
	h0 := h0Raw.(*fakeHandle)
	if err := mgr.SelectTab(restored[1].ID); err != nil {
		t.Fatalf("SelectTab(1): %v", err)
	}
	if ff.created.Load() != 2 {
		t.Fatalf("after activating tab 1, created = %d, want 2", ff.created.Load())
	}
	if vis, foc, _ := h0.state(); vis || foc {
		t.Fatalf("tab 0 handle not hidden/unfocused on switch: vis=%v foc=%v", vis, foc)
	}
	h1Raw, ok := mgr.SessionHandle(restored[1].ActivePaneID)
	if !ok {
		t.Fatal("tab 1 handle missing after activation")
	}
	if vis, foc, _ := h1Raw.(*fakeHandle).state(); !vis || !foc {
		t.Fatalf("tab 1 handle not visible/focused: vis=%v foc=%v", vis, foc)
	}

	if err := mgr.SelectTab(restored[0].ID); err != nil {
		t.Fatalf("re-SelectTab(0): %v", err)
	}
	if ff.created.Load() != 2 {
		t.Fatalf("re-selecting materialized tab called factory again: %d", ff.created.Load())
	}
}

func TestTabManagerRestoreAndActivateAndExportLayout(t *testing.T) {
	ff := newFakeFactory()
	mgr := NewTabManager(ff.make)
	defer func() { _ = mgr.CloseAll() }()

	layouts := []config.TabLayout{
		{Title: "One", Host: "local", Shell: "pwsh", CWD: `D:\one`},
		{Title: "Two", Host: "wsl", WSLDistro: "Ubuntu-24.04", Shell: "zsh", CWD: "/srv/two"},
		{Title: "Three", Host: "local", Shell: "cmd", CWD: `D:\three`},
	}
	tabs, err := mgr.RestoreAndActivate(context.Background(), layouts, 1)
	if err != nil {
		t.Fatalf("RestoreAndActivate: %v", err)
	}
	if ff.created.Load() != 1 {
		t.Fatalf("RestoreAndActivate created %d sessions, want 1", ff.created.Load())
	}
	if mgr.ActiveTabID() != tabs[1].ID {
		t.Fatalf("ActiveTabID = %q, want %q", mgr.ActiveTabID(), tabs[1].ID)
	}
	if !mgr.IsTabDormant(tabs[0].ID) || mgr.IsTabDormant(tabs[1].ID) || !mgr.IsTabDormant(tabs[2].ID) {
		t.Fatal("expected only active tab 1 materialized and tabs 0, 2 dormant")
	}

	exported := mgr.ExportLayout()
	if len(exported) != 3 {
		t.Fatalf("ExportLayout len = %d, want 3", len(exported))
	}
	for i := range layouts {
		if exported[i] != layouts[i] {
			t.Fatalf("ExportLayout[%d] = %+v, want %+v", i, exported[i], layouts[i])
		}
	}
}

func TestTabManagerUndoCloseBoundedAndCWDInheritance(t *testing.T) {
	ff := newFakeFactory()
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	mgr := NewTabManager(ff.make, WithClock(func() time.Time { return now }))
	defer func() { _ = mgr.CloseAll() }()

	for i := range 25 {
		tab, err := mgr.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
			Host:      terminal.HostWSL,
			WSLDistro: "Ubuntu-24.04",
			Shell:     terminal.ShellZsh,
			CWD:       fmt.Sprintf("/work/dir-%02d", i),
		}, fmt.Sprintf("tab-%02d", i))
		if err != nil {
			t.Fatalf("OpenTab %d: %v", i, err)
		}
		if i == 24 {
			mgr.HandleOSC7(tab.ActivePaneID, terminal.OSC7Event{Path: "/work/updated-24"})
		}
		if err := mgr.CloseTab(tab.ID); err != nil {
			t.Fatalf("CloseTab %d: %v", i, err)
		}
		now = now.Add(time.Second)
	}

	if mgr.UndoStack().Len() != DefaultMaxUndo || mgr.UndoStack().Cap() != DefaultMaxUndo {
		t.Fatalf("UndoStack len=%d cap=%d, want %d/%d",
			mgr.UndoStack().Len(), mgr.UndoStack().Cap(), DefaultMaxUndo, DefaultMaxUndo)
	}

	reopened, err := mgr.UndoCloseTab(context.Background())
	if err != nil {
		t.Fatalf("UndoCloseTab(1): %v", err)
	}
	if reopened.Title != "tab-24" || reopened.CWD != "/work/updated-24" ||
		reopened.Host != terminal.HostWSL || reopened.WSLDistro != "Ubuntu-24.04" {
		t.Fatalf("reopened tab-24 mismatch: %+v", reopened)
	}

	var lastTitle string
	for range 19 {
		tab, err := mgr.UndoCloseTab(context.Background())
		if err != nil {
			t.Fatalf("UndoCloseTab drain: %v", err)
		}
		lastTitle = tab.Title
		if err := mgr.CloseAll(); err != nil {
			t.Fatal(err)
		}
	}
	if lastTitle != "tab-05" {
		t.Fatalf("oldest retained undo tab = %q, want tab-05", lastTitle)
	}
	if _, err := mgr.UndoCloseTab(context.Background()); !errors.Is(err, ErrUndoStackEmpty) {
		t.Fatalf("UndoCloseTab on empty stack = %v, want ErrUndoStackEmpty", err)
	}
}

func TestTabManagerSplitCloseFocusOSC133AndGlobalCap(t *testing.T) {
	ff := newFakeFactory()
	bm := NewBudgetManager(terminal.BudgetConfig{
		PerTerminalScrollbackBytes: 4 << 20,
		GlobalScrollbackBytes:      64 << 20,
	})
	mgr := NewTabManager(ff.make, WithBudget(bm))
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellPwsh,
		CWD:   `D:\dev\app`,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID

	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandStart})
	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	ps, ok := mgr.PanePrompt(p1)
	if !ok || ps.Phase != PromptPhaseRunning || !ps.Running || ps.PromptCount != 1 || ps.CommandCount != 1 {
		t.Fatalf("unexpected running prompt state: %+v", ps)
	}
	exitCode := 42
	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &exitCode})
	ps, _ = mgr.PanePrompt(p1)
	if ps.Phase != PromptPhaseFinished || ps.Running || ps.LastExitCode == nil || *ps.LastExitCode != 42 {
		t.Fatalf("unexpected finished prompt state: %+v", ps)
	}
	snap, _ := mgr.Tab(tab.ID)
	if snap.LastExitCode == nil || *snap.LastExitCode != 42 || snap.Running {
		t.Fatalf("TabState did not reflect OSC 133 exit code: %+v", snap)
	}

	mgr.HandleOSC7(p1, terminal.OSC7Event{Path: `D:\dev\app\sub`})
	splitSnap, err := mgr.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := splitSnap.ActivePaneID
	if p2 == p1 || splitSnap.CWD != `D:\dev\app\sub` || splitSnap.Host != terminal.HostLocal {
		t.Fatalf("split pane did not inherit CWD/Host: p1=%s p2=%s snap=%+v", p1, p2, splitSnap)
	}

	moved, err := mgr.FocusDirection(FocusLeft)
	if err != nil || moved != p1 {
		t.Fatalf("FocusDirection(Left) = (%q, %v), want %q", moved, err, p1)
	}
	h1Raw, _ := mgr.SessionHandle(p1)
	h2Raw, _ := mgr.SessionHandle(p2)
	if _, foc1, _ := h1Raw.(*fakeHandle).state(); !foc1 {
		t.Fatal("p1 should be focused after FocusLeft")
	}
	if _, foc2, _ := h2Raw.(*fakeHandle).state(); foc2 {
		t.Fatal("p2 should be unfocused after FocusLeft")
	}

	var extraTabs []string
	for i := range 14 {
		et, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
			CWD:  fmt.Sprintf(`D:\dev\t-%d`, i),
		})
		if err != nil {
			t.Fatalf("OpenTab extra %d: %v", i, err)
		}
		extraTabs = append(extraTabs, et.ID)
	}
	if snap := bm.Snapshot(); snap.ReservedScrollback != 64<<20 || snap.ActiveSessions != 16 {
		t.Fatalf("expected saturated 64 MiB budget, got %+v", snap)
	}

	beforeCreate := ff.created.Load()
	if _, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); !errors.Is(err, terminal.ErrBudgetExceeded) {
		t.Fatalf("17th OpenTab err = %v, want ErrBudgetExceeded", err)
	}
	if ff.created.Load() != beforeCreate {
		t.Fatal("factory was invoked despite global scrollback budget exceeded")
	}

	if err := mgr.ClosePane(p2); err != nil {
		t.Fatalf("ClosePane(p2): %v", err)
	}
	if _, _, closed := h2Raw.(*fakeHandle).state(); !closed {
		t.Fatal("p2 handle was not closed")
	}
	if bm.Remaining() != 4<<20 {
		t.Fatalf("Remaining after ClosePane = %d, want 4 MiB", bm.Remaining())
	}

	if _, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); err != nil {
		t.Fatalf("OpenTab after ClosePane release failed: %v", err)
	}
	_ = extraTabs
}

func TestTabManagerPreservesEarlyEventsDuringOpenAndSplit(t *testing.T) {
	var mgr *TabManager
	failNext := false
	earlyExit := 9

	factory := func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
		sid := spec.SessionID
		if !mgr.HandleOSC7(sid, terminal.OSC7Event{Path: "/early/" + sid}) {
			t.Errorf("HandleOSC7(%s) returned false during materialization", sid)
		}
		if !mgr.HandleTitle(sid, "early-title-"+sid) {
			t.Errorf("HandleTitle(%s) returned false during materialization", sid)
		}
		if !mgr.HandleOSC133(sid, terminal.OSC133Event{Kind: terminal.OSC133PromptStart}) {
			t.Errorf("HandleOSC133(A, %s) returned false during materialization", sid)
		}
		if !mgr.HandleOSC133(sid, terminal.OSC133Event{
			Kind:     terminal.OSC133CommandFinished,
			ExitCode: &earlyExit,
		}) {
			t.Errorf("HandleOSC133(D, %s) returned false during materialization", sid)
		}
		if failNext {
			return nil, errors.New("injected startup failure")
		}
		return &fakeHandle{id: sid, spec: spec}, nil
	}

	mgr = NewTabManager(factory)
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostWSL})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	sid1 := tab.Root.SessionID
	if tab.CWD != "/early/"+sid1 || tab.Title != "early-title-"+sid1 {
		t.Fatalf("OpenTab dropped early CWD/Title: %+v", tab)
	}
	if tab.LastExitCode == nil || *tab.LastExitCode != 9 {
		t.Fatalf("OpenTab dropped early OSC 133 exit code: %+v", tab)
	}
	ps1, ok := mgr.PanePrompt(tab.ActivePaneID)
	if !ok || ps1.PromptCount != 1 || ps1.Phase != PromptPhaseFinished || ps1.CWD != "/early/"+sid1 {
		t.Fatalf("unexpected OpenTab PanePrompt: %+v", ps1)
	}

	splitTab, err := mgr.SplitPane(
		context.Background(),
		tab.ActivePaneID,
		terminal.SplitHorizontal,
		terminal.SessionLaunchSpec{},
	)
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := splitTab.ActivePaneID
	ps2, ok := mgr.PanePrompt(p2)
	if !ok || ps2.Phase != PromptPhaseFinished || ps2.PromptCount != 1 ||
		ps2.LastExitCode == nil || *ps2.LastExitCode != 9 ||
		ps2.CWD != "/early/"+ps2.SessionID || ps2.Title != "early-title-"+ps2.SessionID {
		t.Fatalf("SplitPane dropped early events: %+v", ps2)
	}

	failNext = true
	if _, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); err == nil {
		t.Fatal("expected injected factory error")
	}
	mgr.mu.RLock()
	pendingLen := len(mgr.pending)
	mgr.mu.RUnlock()
	if pendingLen != 0 {
		t.Fatalf("pending map leaked %d entries after failed OpenTab", pendingLen)
	}
	if mgr.HandleOSC7("unknown-session", terminal.OSC7Event{Path: "/nope"}) {
		t.Fatal("unknown session ID should return false")
	}
}

func TestTabManagerPlacementAndUndoCloseConfig(t *testing.T) {
	ctx := context.Background()
	ff := newFakeFactory()
	mgr := NewTabManager(ff.make)
	t1, err := mgr.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{}, "t1")
	if err != nil {
		t.Fatalf("OpenTab t1: %v", err)
	}
	t2, err := mgr.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{}, "t2")
	if err != nil {
		t.Fatalf("OpenTab t2: %v", err)
	}
	if err := mgr.SelectTab(t1.ID); err != nil {
		t.Fatalf("SelectTab t1: %v", err)
	}
	mgr.SetNewTabAfterCurrent(true)
	t3, err := mgr.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{}, "t3")
	if err != nil {
		t.Fatalf("OpenTab t3: %v", err)
	}
	tabs := mgr.Tabs()
	if len(tabs) != 3 || tabs[0].ID != t1.ID || tabs[1].ID != t3.ID || tabs[2].ID != t2.ID {
		t.Fatalf("expected [t1, t3, t2] after insertAfterCurrent, got %+v", tabs)
	}

	mgr.SetUndoCloseConfig(false, 5)
	if mgr.UndoStack().Cap() != 5 {
		t.Fatalf("UndoStack.Cap = %d, want 5", mgr.UndoStack().Cap())
	}
	if err := mgr.CloseTab(t3.ID); err != nil {
		t.Fatalf("CloseTab t3: %v", err)
	}
	if _, err := mgr.UndoCloseTab(ctx); !errors.Is(err, ErrUndoStackEmpty) {
		t.Fatalf("UndoCloseTab while disabled = %v, want ErrUndoStackEmpty", err)
	}
}

func TestTabManagerPaneLiveEnvAndLaunchSpec(t *testing.T) {
	ctx := context.Background()
	var mgr *TabManager
	factory := func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
		if !mgr.HandleEnv(spec.SessionID, map[string]string{"VIRTUAL_ENV": "/early/.venv"}) {
			t.Errorf("HandleEnv(%s) returned false during materialization", spec.SessionID)
		}
		return &fakeHandle{id: spec.SessionID, spec: spec}, nil
	}
	mgr = NewTabManager(factory)
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:      terminal.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		Shell:     terminal.ShellZsh,
		CWD:       "/work/init",
		Env:       []string{"FOO=bar"},
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID

	if got := mgr.PaneLiveEnv(p1); got["VIRTUAL_ENV"] != "/early/.venv" || len(got) != 1 {
		t.Fatalf("early PaneLiveEnv = %+v, want VIRTUAL_ENV=/early/.venv", got)
	}

	input := map[string]string{"CONDA_DEFAULT_ENV": "py312", "UV_PYTHON": "3.12"}
	if !mgr.HandleEnv(p1, input) {
		t.Fatal("HandleEnv(p1) returned false")
	}
	input["CONDA_DEFAULT_ENV"] = "mutated"

	got := mgr.PaneLiveEnv(p1)
	if got["CONDA_DEFAULT_ENV"] != "py312" || got["UV_PYTHON"] != "3.12" || len(got) != 2 {
		t.Fatalf("PaneLiveEnv after write = %+v, want py312 + 3.12", got)
	}
	got["CONDA_DEFAULT_ENV"] = "caller-mutated"
	if again := mgr.PaneLiveEnv(p1); again["CONDA_DEFAULT_ENV"] != "py312" {
		t.Fatalf("PaneLiveEnv did not clone on read: %+v", again)
	}

	if !mgr.HandleEnv(p1, map[string]string{}) {
		t.Fatal("HandleEnv clear returned false")
	}
	if cleared := mgr.PaneLiveEnv(p1); cleared != nil {
		t.Fatalf("PaneLiveEnv after clear = %+v, want nil", cleared)
	}

	mgr.HandleOSC7(p1, terminal.OSC7Event{Path: "/work/updated"})
	spec, ok := mgr.PaneLaunchSpec(p1)
	if !ok {
		t.Fatal("PaneLaunchSpec(p1) returned false")
	}
	if spec.Host != terminal.HostWSL || spec.WSLDistro != "Ubuntu-24.04" ||
		spec.Shell != terminal.ShellZsh || spec.CWD != "/work/updated" ||
		len(spec.Env) != 1 || spec.Env[0] != "FOO=bar" {
		t.Fatalf("unexpected PaneLaunchSpec: %+v", spec)
	}
	spec.Env[0] = "MUTATED=1"
	specAgain, _ := mgr.PaneLaunchSpec(p1)
	if specAgain.Env[0] != "FOO=bar" {
		t.Fatalf("PaneLaunchSpec did not clone Env: %+v", specAgain.Env)
	}

	if mgr.PaneLiveEnv("missing") != nil {
		t.Fatal("expected nil PaneLiveEnv for missing pane")
	}
	if _, ok := mgr.PaneLaunchSpec("missing"); ok {
		t.Fatal("expected false PaneLaunchSpec for missing pane")
	}
}
