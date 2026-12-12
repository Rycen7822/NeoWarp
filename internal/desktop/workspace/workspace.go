package workspace

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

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
	// OnFocusChange is invoked when active pane focus moves within the workspace.
	OnFocusChange func(paneID string)
	// PrepareSpec optionally transforms specs (adding shell bootstrap / env)
	// before materializing any session, including restored and split panes.
	PrepareSpec func(ctx context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionLaunchSpec, error)
	// InputMode selects Rust Warp bottom prompt+input dock vs classic Shell (PS1).
	InputMode config.InputMode
	// ToolbeltActive reports whether an external CLI Toolbelt overrides the bottom dock.
	ToolbeltActive func() bool
	// OnClickCWD handles clicks on a pane's working directory chip.
	OnClickCWD func(paneID, cwd string)
	// OnClickGit handles clicks on a pane's git branch or diff stats chip.
	OnClickGit func(paneID, cwd string)
	// OnSplitPane handles split requests triggered from a split pane's header menu.
	OnSplitPane func(paneID string, dir terminal.SplitDirection)
	// OnCopyPath handles clipboard copy requests from a split pane's header menu.
	OnCopyPath func(path string)
	// OnCommandSubmitted notifies the shell when a command is submitted via Warp input.
	OnCommandSubmitted func(paneID, cmd, cwd string)
	// OnCommandFinished notifies the shell when a running command returns to prompt (OSC 133;D/A).
	OnCommandFinished func(paneID string)
	// TerminalFont overrides the default terminal monospace font.
	TerminalFont mygoterm.Font
	// UIFont overrides the UI font used for split headers and menus.
	UIFont config.FontSpec
	// Locale controls UI strings inside split pane menus.
	Locale config.Locale
	// NoBlink disables default cursor blinking unless requested by programs.
	NoBlink bool
}

type uiCtxBinding struct {
	ctx *ui.Context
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
	termFont      mygoterm.Font
	uiFont        config.FontSpec
	locale        config.Locale
	showIndicator bool

	splitMu      sync.Mutex
	splitSignals map[string]*ui.Signal[float32]
	focusMu      sync.Mutex
	focusFns     map[string]func()
	inputMu      sync.Mutex
	paneInputs   map[string]*paneInputState
	inputMode    *ui.Signal[config.InputMode]

	treeRev       *ui.Signal[uint64]
	overlayRev    *ui.Signal[uint64]
	treeSeq       atomic.Uint64
	overlaySeq    atomic.Uint64
	uiCtx         atomic.Pointer[uiCtxBinding]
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
	mode := cfg.InputMode
	if !mode.Valid() {
		mode = config.InputModeWarp
	}
	w := &Workspace{
		cfg:           cfg,
		budget:        bm,
		th:            cfg.Theme,
		palette:       pal,
		ruler:         ruler,
		termTheme:     BuildTerminalTheme(pal),
		termFont:      cfg.TerminalFont,
		uiFont:        cfg.UIFont,
		locale:        cfg.Locale,
		showIndicator: showInd,
		splitSignals:  make(map[string]*ui.Signal[float32]),
		focusFns:      make(map[string]func()),
		paneInputs:    make(map[string]*paneInputState),
		inputMode:     ui.NewSignal(mode),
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
	prev := w.activePaneID()
	if err := w.mgr.FocusPane(paneID); err != nil {
		return err
	}
	w.focusMountedPane(paneID)
	if prev != paneID && w.cfg.OnFocusChange != nil {
		w.cfg.OnFocusChange(paneID)
	}
	return nil
}

// FocusDirection moves focus within the active tab's SplitTree.
func (w *Workspace) FocusDirection(dir session.FocusDirection) (string, error) {
	prev := w.activePaneID()
	paneID, err := w.mgr.FocusDirection(dir)
	if err != nil {
		return "", err
	}
	w.focusMountedPane(paneID)
	if prev != paneID && w.cfg.OnFocusChange != nil {
		w.cfg.OnFocusChange(paneID)
	}
	return paneID, nil
}

// FocusActivePane focuses the active tab's focused pane (Warp input box when
// visible, or the underlying terminal view otherwise).
func (w *Workspace) FocusActivePane() {
	if paneID := w.activePaneID(); paneID != "" {
		w.focusMountedPane(paneID)
	}
}

// ActivePaneID returns the active tab's focused leaf pane ID.
func (w *Workspace) ActivePaneID() string { return w.activePaneID() }

// ActivePaneCWD returns the active pane's live working directory.
func (w *Workspace) ActivePaneCWD() string {
	paneID := w.activePaneID()
	if paneID == "" {
		return ""
	}
	return w.livePaneCWD(paneID)
}

// InputMode returns the active terminal input mode (Warp or Shell).
func (w *Workspace) InputMode() config.InputMode { return w.inputMode.Peek() }

// SetInputMode switches between Warp bottom input dock and classic Shell (PS1)
// live across open panes.
func (w *Workspace) SetInputMode(mode config.InputMode) {
	if !mode.Valid() {
		mode = config.InputModeWarp
	}
	prev := w.inputMode.Peek()
	if prev == mode {
		return
	}
	w.inputMode.Set(mode)
	sentinel := []byte("NW_MODE:warp\r")
	if mode == config.InputModeShell {
		sentinel = []byte("NW_MODE:shell\r")
	}
	for _, tab := range w.mgr.Tabs() {
		visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
			sess := w.SessionForPane(leaf.ID)
			if sess == nil || sess.Terminal() == nil {
				return
			}
			spec := sess.Spec()
			if spec.ShellIntegration && spec.Shell == terminal.ShellPwsh {
				if ps, ok := w.mgr.PanePrompt(leaf.ID); !ok || ps.Phase != session.PromptPhaseRunning {
					sess.Terminal().Send(sentinel)
				}
			}
		})
	}
	w.FocusActivePane()
}

// SetTerminalFont updates the monospace font on all live terminals and Warp input editors.
func (w *Workspace) SetTerminalFont(font mygoterm.Font) {
	w.mu.Lock()
	w.termFont = font
	w.mu.Unlock()
	for _, tab := range w.mgr.Tabs() {
		visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
			if term := w.TerminalForPane(leaf.ID); term != nil {
				term.SetFont(font)
			}
		})
	}
	w.bumpTree()
}

// SetUIFont updates the UI font used by split pane headers and menus.
func (w *Workspace) SetUIFont(font config.FontSpec) {
	w.mu.Lock()
	w.uiFont = font
	w.mu.Unlock()
	w.bumpTree()
}

// SetLocale updates the display locale used by split pane popover menus.
func (w *Workspace) SetLocale(loc config.Locale) {
	w.mu.Lock()
	w.locale = loc
	w.mu.Unlock()
	w.bumpTree()
}

func (w *Workspace) isZhCN() bool {
	w.mu.RLock()
	loc := w.locale
	w.mu.RUnlock()
	return loc == config.LocaleZhCN
}

// SetPaneGitInfo updates the Git branch and diff stats chips for paneID.
func (w *Workspace) SetPaneGitInfo(paneID string, info PaneGitInfo) {
	if paneID == "" {
		return
	}
	st := w.inputStateFor(paneID)
	if st.gitInfo.Peek() != info {
		st.gitInfo.Set(info)
	}
}

// PaneInputEditor returns the Warp bottom command editor state for paneID.
func (w *Workspace) PaneInputEditor(paneID string) *editor.State {
	if paneID == "" {
		return nil
	}
	return w.inputStateFor(paneID).ed
}

// PaneInputHistory returns a snapshot of paneID's submitted command history.
func (w *Workspace) PaneInputHistory(paneID string) []string {
	if paneID == "" {
		return nil
	}
	return w.inputStateFor(paneID).historySnapshot()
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
	w.disposeAllPaneInputs()
	return w.mgr.CloseAll()
}

func (w *Workspace) createSession(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
) (terminal.SessionHandle, error) {
	if w.cfg.PrepareSpec != nil {
		prepared, err := w.cfg.PrepareSpec(ctx, spec)
		if err != nil {
			return nil, err
		}
		spec = prepared
	}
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
	tf := w.termFont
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
		Font:            tf,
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
		OnPaste: func(d transfer.Data) bool {
			return w.handleTerminalPaste(sid, d)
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
	b := w.uiCtx.Load()
	if b == nil || b.ctx == nil {
		return
	}
	if w.overlayPosted.CompareAndSwap(false, true) {
		b.ctx.Post(func() {
			w.overlayPosted.Store(false)
			w.syncPaneRuntimeStates()
			w.overlayRev.Set(w.overlaySeq.Add(1))
			if w.cfg.OnMetadataChange != nil {
				w.cfg.OnMetadataChange()
			}
		})
	}
}

func (w *Workspace) postUI(fn func()) {
	if fn == nil {
		return
	}
	if b := w.uiCtx.Load(); b != nil && b.ctx != nil {
		b.ctx.Post(fn)
		return
	}
	fn()
}

func (w *Workspace) focusMountedPane(paneID string) {
	w.inputMu.Lock()
	st := w.paneInputs[paneID]
	w.inputMu.Unlock()
	if st != nil {
		if w.isWarpDockVisiblePeek(st) && st.focusInput != nil {
			st.focusInput()
			return
		}
		if st.focusTerm != nil {
			st.focusTerm()
			return
		}
	}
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
