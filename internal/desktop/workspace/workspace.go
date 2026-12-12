package workspace

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

// Config configures a native MyGo multi-tab / split-pane terminal Workspace.
type Config struct {
	// Theme supplies semantic palette and layout ruler tokens (defaults to Campbell).
	Theme theme.Theme
	// Budget overrides the global scrollback budget manager (defaults to 4 MiB / 64 MiB).
	Budget *session.BudgetManager
	// MaxUndo overrides the undo-close stack depth (defaults to 20).
	MaxUndo int
	// ShowPromptIndicator controls the optional subtle 1px OSC 133 top indicator
	// (defaults to true when nil).
	ShowPromptIndicator *bool
	// ConnFactory, when non-nil, supplies a custom io.ReadWriteCloser (such as
	// a test pipe or persistent runner Mirror stream) instead of spawning a
	// local foreground PTY + Windows Job Object.
	ConnFactory func(ctx context.Context, spec terminal.SessionLaunchSpec) (io.ReadWriteCloser, error)
	// OSCParserFactory, when non-nil, constructs a per-session OSCStreamParser
	// to stream OSC 7 / OSC 133 / Title events into the TabManager.
	OSCParserFactory func() terminal.OSCStreamParser
	// OnKey intercepts terminal key presses before default keybinds.
	OnKey func(sessionID string, mods ui.Modifiers, key ui.Key) bool
	// OnSearch receives search progress updates for a session.
	OnSearch func(sessionID string, status mygoterm.SearchStatus)
	// OnMetadataChange is invoked on the UI thread when tab titles or OSC 7
	// working directory metadata change.
	OnMetadataChange func()
	// TerminalFont overrides the default terminal monospace font.
	TerminalFont mygoterm.Font
	// NoBlink disables default cursor blinking unless requested by programs.
	NoBlink bool
}

// Workspace binds session.TabManager to MyGo native UI rendering and manages
// native plugins/terminal lifecycles (lazy creation, immediate DetachView on
// hide, and deterministic Close + Job Object + budget release on close).
type Workspace struct {
	cfg    Config
	budget *session.BudgetManager
	mgr    *session.TabManager

	mu            sync.RWMutex
	th            theme.Theme
	palette       theme.DerivedPalette
	ruler         theme.LayoutRuler
	termTheme     *mygoterm.Theme
	showIndicator bool

	splitMu      sync.Mutex
	splitSignals map[string]*ui.Signal[float32]
	focusMu      sync.Mutex
	focusFns     map[string]func()

	treeRev       *ui.Signal[uint64]
	overlayRev    *ui.Signal[uint64]
	treeSeq       atomic.Uint64
	overlaySeq    atomic.Uint64
	uiCtx         atomic.Pointer[ui.Context]
	overlayPosted atomic.Bool

	createdCount atomic.Int64
}

// New constructs a native Workspace with zero eager terminal instances.
func New(cfg Config) *Workspace {
	bm := cfg.Budget
	if bm == nil {
		bm = session.NewDefaultBudgetManager()
	}
	pal, ruler := ResolvePaletteAndRuler(cfg.Theme)
	showInd := true
	if cfg.ShowPromptIndicator != nil {
		showInd = *cfg.ShowPromptIndicator
	}
	w := &Workspace{
		cfg:           cfg,
		budget:        bm,
		th:            cfg.Theme,
		palette:       pal,
		ruler:         ruler,
		termTheme:     BuildTerminalTheme(pal),
		showIndicator: showInd,
		splitSignals:  make(map[string]*ui.Signal[float32]),
		focusFns:      make(map[string]func()),
		treeRev:       ui.NewSignal[uint64](0),
		overlayRev:    ui.NewSignal[uint64](0),
	}

	opts := []session.ManagerOption{
		session.WithBudget(bm),
		session.WithChangeListener(w.onManagerChange),
	}
	if cfg.MaxUndo > 0 {
		opts = append(opts, session.WithMaxUndo(cfg.MaxUndo))
	}
	w.mgr = session.NewTabManager(w.createSession, opts...)
	return w
}

// Manager returns the underlying headless session.TabManager.
func (w *Workspace) Manager() *session.TabManager { return w.mgr }

// Budget returns the workspace's scrollback BudgetManager.
func (w *Workspace) Budget() *session.BudgetManager { return w.budget }

// CreatedTerminalCount returns the total number of native plugins/terminal
// instances constructed by this workspace (0 for dormant restored tabs).
func (w *Workspace) CreatedTerminalCount() int64 { return w.createdCount.Load() }

// Tabs returns ordered snapshots of all open tabs.
func (w *Workspace) Tabs() []terminal.TabState { return w.mgr.Tabs() }

// ActiveTabID returns the currently active tab ID.
func (w *Workspace) ActiveTabID() string { return w.mgr.ActiveTabID() }

// OpenTab opens and activates a new foreground terminal tab.
func (w *Workspace) OpenTab(ctx context.Context, spec terminal.SessionLaunchSpec) (terminal.TabState, error) {
	return w.mgr.OpenTab(ctx, spec)
}

// OpenTabWithTitle opens and activates a new tab with an explicit display title.
func (w *Workspace) OpenTabWithTitle(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
	title string,
) (terminal.TabState, error) {
	return w.mgr.OpenTabWithTitle(ctx, spec, title)
}

// OpenBackgroundTab adds a dormant tab without calling terminal.New until activated.
func (w *Workspace) OpenBackgroundTab(spec terminal.SessionLaunchSpec, title string) (terminal.TabState, error) {
	return w.mgr.OpenBackgroundTab(spec, title)
}

// RestoreTabs registers persisted tabs in dormant state (zero terminal.New calls).
func (w *Workspace) RestoreTabs(layouts []config.TabLayout) ([]terminal.TabState, error) {
	return w.mgr.RestoreTabs(layouts)
}

// RestoreAndActivate restores layouts dormant and activates only activeIdx.
func (w *Workspace) RestoreAndActivate(
	ctx context.Context,
	layouts []config.TabLayout,
	activeIdx int,
) ([]terminal.TabState, error) {
	return w.mgr.RestoreAndActivate(ctx, layouts, activeIdx)
}

// ExportLayout serializes all open tabs to config.TabLayout slices.
func (w *Workspace) ExportLayout() []config.TabLayout { return w.mgr.ExportLayout() }

// SelectTab activates tabID (detaching previous tab's views immediately and
// lazily creating tabID's terminal if dormant).
func (w *Workspace) SelectTab(tabID string) error { return w.mgr.SelectTab(tabID) }

// SelectTabContext activates tabID with context cancellation support.
func (w *Workspace) SelectTabContext(ctx context.Context, tabID string) error {
	return w.mgr.SelectTabContext(ctx, tabID)
}

// CloseTab closes tabID, releases its native handles, Job Object, and scrollback budget.
func (w *Workspace) CloseTab(tabID string) error { return w.mgr.CloseTab(tabID) }

// UndoCloseTab reopens the most recently closed tab from the bounded undo stack.
func (w *Workspace) UndoCloseTab(ctx context.Context) (terminal.TabState, error) {
	return w.mgr.UndoCloseTab(ctx)
}

// SplitPane splits paneID along dir, inheriting target pane host/distro/CWD.
func (w *Workspace) SplitPane(
	ctx context.Context,
	paneID string,
	dir terminal.SplitDirection,
	spec terminal.SessionLaunchSpec,
) (terminal.TabState, error) {
	return w.mgr.SplitPane(ctx, paneID, dir, spec)
}

// FocusPane moves focus to leaf paneID and focuses its mounted terminal view.
func (w *Workspace) FocusPane(paneID string) error {
	if err := w.mgr.FocusPane(paneID); err != nil {
		return err
	}
	w.focusMountedPane(paneID)
	return nil
}

// FocusDirection moves focus within the active tab's SplitTree.
func (w *Workspace) FocusDirection(dir session.FocusDirection) (string, error) {
	paneID, err := w.mgr.FocusDirection(dir)
	if err != nil {
		return "", err
	}
	w.focusMountedPane(paneID)
	return paneID, nil
}

// ResizeSplit updates internal split node nodeID's ratio (clamped 0.1..0.9)
// and synchronizes its live UI split signal.
func (w *Workspace) ResizeSplit(nodeID string, ratio float32) error {
	clamped := session.ClampRatio(ratio)
	if err := w.mgr.ResizeSplit(nodeID, clamped); err != nil {
		return err
	}
	w.splitMu.Lock()
	sig := w.splitSignals[nodeID]
	w.splitMu.Unlock()
	if sig != nil {
		sig.Set(clamped * 100)
	}
	return nil
}

// ClosePane closes paneID, promotes its sibling, and releases its native
// handles, Job Object, and scrollback budget.
func (w *Workspace) ClosePane(paneID string) error { return w.mgr.ClosePane(paneID) }

// HandleOSC133 updates per-pane OSC 133 prompt boundary and exit code state.
func (w *Workspace) HandleOSC133(paneOrSessionID string, ev terminal.OSC133Event) bool {
	return w.mgr.HandleOSC133(paneOrSessionID, ev)
}

// HandleOSC7 updates per-pane working directory state.
func (w *Workspace) HandleOSC7(paneOrSessionID string, ev terminal.OSC7Event) bool {
	return w.mgr.HandleOSC7(paneOrSessionID, ev)
}

// PanePromptState returns the OSC 133 prompt state snapshot for paneID.
func (w *Workspace) PanePromptState(paneID string) (session.PanePromptState, bool) {
	return w.mgr.PanePrompt(paneID)
}

// SessionForPane returns the materialized *TerminalSession for paneID, or nil.
func (w *Workspace) SessionForPane(paneID string) *TerminalSession {
	h, ok := w.mgr.SessionHandle(paneID)
	if !ok {
		return nil
	}
	ts, _ := h.(*TerminalSession)
	return ts
}

// TerminalForPane returns the materialized *mygoterm.Terminal for paneID, or nil.
func (w *Workspace) TerminalForPane(paneID string) *mygoterm.Terminal {
	if s := w.SessionForPane(paneID); s != nil {
		return s.Terminal()
	}
	return nil
}

// ActiveTerminal returns the *mygoterm.Terminal of the active tab's focused pane.
func (w *Workspace) ActiveTerminal() *mygoterm.Terminal {
	tab, ok := w.mgr.Tab(w.mgr.ActiveTabID())
	if !ok {
		return nil
	}
	return w.TerminalForPane(tab.ActivePaneID)
}

// SetTheme updates the workspace palette, layout ruler, and all live terminal themes.
func (w *Workspace) SetTheme(th theme.Theme) {
	pal, ruler := ResolvePaletteAndRuler(th)
	tt := BuildTerminalTheme(pal)
	w.mu.Lock()
	w.th = th
	w.palette = pal
	w.ruler = ruler
	w.termTheme = tt
	w.mu.Unlock()

	for _, tab := range w.mgr.Tabs() {
		visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
			if term := w.TerminalForPane(leaf.ID); term != nil {
				term.SetTheme(tt, tt)
			}
		})
	}
	w.bumpTree()
}

// SetShowPromptIndicator enables or disables the optional 1px OSC 133 prompt indicator.
func (w *Workspace) SetShowPromptIndicator(show bool) {
	w.mu.Lock()
	changed := w.showIndicator != show
	w.showIndicator = show
	w.mu.Unlock()
	if changed {
		w.bumpOverlay()
	}
}

// ShowPromptIndicator reports whether the subtle 1px OSC 133 indicator is enabled.
func (w *Workspace) ShowPromptIndicator() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.showIndicator
}

// Palette returns the active resolved theme.DerivedPalette.
func (w *Workspace) Palette() theme.DerivedPalette {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.palette
}

// Ruler returns the active resolved theme.LayoutRuler.
func (w *Workspace) Ruler() theme.LayoutRuler {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.ruler
}

// DetachActiveTab immediately detaches views for the active tab (e.g. when the
// terminal workspace is hidden behind another top-level mode).
func (w *Workspace) DetachActiveTab() {
	w.mgr.DetachActiveTab()
}

// Close closes every open tab/session, releases all native handles, reaps
// foreground Job Objects, and releases all scrollback budget reservations.
func (w *Workspace) Close() error {
	return w.mgr.CloseAll()
}

func (w *Workspace) createSession(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
) (terminal.SessionHandle, error) {
	var parser terminal.OSCStreamParser
	if w.cfg.OSCParserFactory != nil {
		parser = w.cfg.OSCParserFactory()
	}
	sid := spec.SessionID
	hooks := terminal.ShellIntegrationHooks{
		OnOSC7: func(ev terminal.OSC7Event) {
			ev.SessionID = sid
			w.mgr.HandleOSC7(sid, ev)
		},
		OnOSC133: func(ev terminal.OSC133Event) {
			ev.SessionID = sid
			w.mgr.HandleOSC133(sid, ev)
		},
		OnTitle: func(title string) {
			w.mgr.HandleTitle(sid, title)
		},
	}

	var conn io.ReadWriteCloser
	var job *session.ProcessJob
	if w.cfg.ConnFactory != nil {
		rawConn, err := w.cfg.ConnFactory(ctx, spec)
		if err != nil {
			return nil, fmt.Errorf("workspace: custom conn factory: %w", err)
		}
		if rawConn == nil {
			return nil, fmt.Errorf("workspace: custom conn factory returned nil")
		}
		conn = wrapConnWithOSC(rawConn, parser, hooks)
	} else {
		ptyConn, ptyJob, err := startForegroundPTY(spec, parser, hooks)
		if err != nil {
			return nil, err
		}
		conn = ptyConn
		job = ptyJob
	}

	w.mu.RLock()
	tt := w.termTheme
	w.mu.RUnlock()

	scrollback := spec.Budget.PerTerminalScrollbackBytes
	if scrollback <= 0 {
		scrollback = w.budget.Config().PerTerminalScrollbackBytes
	}
	imageLimit := spec.Budget.ImageLimitBytes
	if imageLimit == 0 {
		imageLimit = terminal.DefaultImageLimitBytes
	}
	inputLimit := spec.Budget.InputQueueBytes
	if inputLimit <= 0 {
		inputLimit = terminal.DefaultInputQueueBytes
	}
	queryLimit := spec.Budget.QueryQueueBytes
	if queryLimit <= 0 {
		queryLimit = terminal.DefaultQueryQueueBytes
	}

	opts := mygoterm.Options{
		Conn:            conn,
		Theme:           tt,
		DarkTheme:       tt,
		Font:            w.cfg.TerminalFont,
		NoBlink:         w.cfg.NoBlink,
		NoExitMessage:   true,
		Scrollback:      scrollback,
		ImageLimit:      imageLimit,
		InputQueueLimit: inputLimit,
		QueryQueueLimit: queryLimit,
		CopyOnSelect:    mygoterm.CopyOnSelectClipboard,
		OnTitle: func(title string) {
			w.mgr.HandleTitle(sid, title)
		},
		OnExit: func(code int) {
			w.mgr.HandleProcessExit(sid, code)
		},
	}
	if w.cfg.OnKey != nil {
		onKey := w.cfg.OnKey
		opts.OnKey = func(mods ui.Modifiers, key ui.Key) bool {
			return onKey(sid, mods, key)
		}
	}
	if w.cfg.OnSearch != nil {
		onSearch := w.cfg.OnSearch
		opts.OnSearch = func(status mygoterm.SearchStatus) {
			onSearch(sid, status)
		}
	}

	term, err := mygoterm.New(opts)
	if err != nil {
		_ = conn.Close()
		if job != nil {
			_ = job.Close()
		}
		return nil, fmt.Errorf("workspace: create native terminal: %w", err)
	}
	w.createdCount.Add(1)
	return NewTerminalSession(sid, spec, term, job), nil
}

func (w *Workspace) onManagerChange(kind session.ChangeKind) {
	switch kind {
	case session.ChangeStructure:
		w.bumpTree()
	case session.ChangeFocus:
		w.bumpOverlay()
	case session.ChangeMetadata:
		w.bumpOverlayAsync()
	case session.ChangeResize:
		// Split divider drags update the live signal directly; no remount needed.
	}
}

func (w *Workspace) bumpTree() {
	w.treeRev.Set(w.treeSeq.Add(1))
}

func (w *Workspace) bumpOverlay() {
	w.overlayRev.Set(w.overlaySeq.Add(1))
}

// bumpOverlayAsync marshals metadata-driven overlay repaints (OSC 7/133, title,
// process exit) safely onto the MyGo UI thread via ui.Context.Post so terminal
// reader goroutines never write ui.Signal concurrently.
func (w *Workspace) bumpOverlayAsync() {
	c := w.uiCtx.Load()
	if c == nil {
		return
	}
	if w.overlayPosted.CompareAndSwap(false, true) {
		c.Post(func() {
			w.overlayPosted.Store(false)
			w.overlayRev.Set(w.overlaySeq.Add(1))
			if w.cfg.OnMetadataChange != nil {
				w.cfg.OnMetadataChange()
			}
		})
	}
}

func (w *Workspace) focusMountedPane(paneID string) {
	w.focusMu.Lock()
	fn := w.focusFns[paneID]
	w.focusMu.Unlock()
	if fn != nil {
		fn()
	}
}

func visitLeaves(n *terminal.PaneNode, fn func(*terminal.PaneNode)) {
	if n == nil {
		return
	}
	if n.IsLeaf() {
		fn(n)
		return
	}
	visitLeaves(n.First, fn)
	visitLeaves(n.Second, fn)
}
