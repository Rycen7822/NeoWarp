package workspace

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

// TerminalPrefs configures user-customizable terminal behavior and appearance
// applied to live and newly created workspace sessions.
type TerminalPrefs struct {
	CursorType        config.CursorStyle
	CursorBlink       bool
	MinimumContrast   float32
	FontLigatures     bool
	ScrollMultiplier  float32
	CopyOnSelect      bool
	OptionAsAlt       bool
	MiddleClickPaste  bool
	RightClickAction  config.RightClickAction
	ClipboardPolicy   config.ClipboardPolicy
	ShowExitMessage   bool
	Padding           int
	DimInactivePanes  bool
	FocusFollowsMouse bool
	InputPosition     config.InputPosition
}

// TerminalPrefsFromSettings converts persisted config.Settings into Workspace preferences.
func TerminalPrefsFromSettings(st config.Settings) TerminalPrefs {
	return TerminalPrefs{
		CursorType:        st.EffectiveCursorType(),
		CursorBlink:       st.CursorBlinkEnabled(),
		MinimumContrast:   st.MinimumContrast,
		FontLigatures:     st.TerminalFontLigaturesEnabled(),
		ScrollMultiplier:  st.EffectiveScrollMultiplier(),
		CopyOnSelect:      st.CopyOnSelectEnabled(),
		OptionAsAlt:       st.OptionAsAlt,
		MiddleClickPaste:  st.MiddleClickPasteEnabled(),
		RightClickAction:  st.EffectiveRightClickAction(),
		ClipboardPolicy:   st.EffectiveClipboardPolicy(),
		ShowExitMessage:   st.ShowExitMessage,
		Padding:           st.EffectiveTerminalPadding(),
		DimInactivePanes:  st.DimInactivePanesEnabled(),
		FocusFollowsMouse: st.FocusFollowsMouse,
		InputPosition:     st.EffectiveInputPosition(),
	}
}

func defaultTerminalPrefs(noBlink bool) TerminalPrefs {
	return TerminalPrefs{
		CursorType:       config.CursorBlock,
		CursorBlink:      !noBlink,
		ScrollMultiplier: config.DefaultScrollMultiplier,
		CopyOnSelect:     true,
		MiddleClickPaste: true,
		RightClickAction: config.RightClickContextMenu,
		ClipboardPolicy:  config.ClipboardWriteOnly,
		Padding:          config.DefaultTerminalPadding,
		DimInactivePanes: true,
		InputPosition:    config.InputPositionBottom,
	}
}

func normalizeTerminalPrefs(p TerminalPrefs) TerminalPrefs {
	if !p.CursorType.Valid() {
		p.CursorType = config.CursorBlock
	}
	if p.MinimumContrast < 0 || p.MinimumContrast > 21 {
		p.MinimumContrast = 0
	}
	if p.ScrollMultiplier < 1.0 || p.ScrollMultiplier > 10.0 {
		p.ScrollMultiplier = config.DefaultScrollMultiplier
	}
	if !p.RightClickAction.Valid() {
		p.RightClickAction = config.RightClickContextMenu
	}
	if !p.ClipboardPolicy.Valid() {
		p.ClipboardPolicy = config.ClipboardWriteOnly
	}
	if p.Padding < 0 {
		p.Padding = 0
	}
	if p.Padding > 24 {
		p.Padding = 24
	}
	if !p.InputPosition.Valid() {
		p.InputPosition = config.InputPositionBottom
	}
	return p
}

// Config configures a native MyGo multi-tab / split-pane terminal Workspace.
type Config struct {
	// Theme supplies semantic palette and layout ruler tokens (defaults to Campbell).
	Theme theme.Theme
	// Budget overrides the global scrollback budget manager (defaults to 4 MiB / 256 MiB LRU).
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
	// OnPaneCoverCleared notifies the shell when closing a pane or tab removes an active pane cover.
	OnPaneCoverCleared func(paneID string)
	// TerminalFont overrides the default terminal monospace font.
	TerminalFont mygoterm.Font
	// UIFont overrides the UI font used for split headers and menus.
	UIFont config.FontSpec
	// Locale controls UI strings inside split pane menus.
	Locale config.Locale
	// NoBlink disables default cursor blinking unless requested by programs.
	NoBlink bool
	// Prefs overrides default terminal behavior preferences when non-nil.
	Prefs *TerminalPrefs
}

// Workspace binds session.TabManager to MyGo native UI rendering and manages
// native plugins/terminal lifecycles (lazy creation, immediate DetachView on
// hide, and deterministic Close + Job Object + budget release on close).
type Workspace struct {
	cfg    Config
	budget *session.BudgetManager
	mgr    *session.TabManager

	mu            sync.RWMutex
	palette       theme.DerivedPalette
	ruler         theme.LayoutRuler
	termTheme     *mygoterm.Theme
	termFont      mygoterm.Font
	uiFont        config.FontSpec
	locale        config.Locale
	showIndicator bool
	prefs         TerminalPrefs

	splitMu      sync.Mutex
	splitSignals map[string]*ui.Signal[float32]
	inputMu      sync.Mutex
	paneInputs   map[string]*paneInputState
	inputMode    *ui.Signal[config.InputMode]
	coverMu      sync.RWMutex
	paneCovers   map[string]func() ui.Element

	treeRev        *ui.Signal[uint64]
	overlayRev     *ui.Signal[uint64]
	treeSeq        atomic.Uint64
	overlaySeq     atomic.Uint64
	uiCtx          kit.ContextBinder
	overlayPosted  atomic.Bool
	overlayDirty   atomic.Bool
	overlayLastRun atomic.Int64
	overlayBurst   atomic.Int32
	overlayTimerMu sync.Mutex
	overlayTimer   *time.Timer
	startTime      time.Time
	closed         atomic.Bool

	createdCount atomic.Int64
}

const (
	overlayCoalesceInterval = 16 * time.Millisecond
	overlayImmediateBurst   = 2
)

// New constructs a native Workspace with zero eager terminal instances.
func New(cfg Config) *Workspace {
	pal, ruler := ResolvePaletteAndRuler(cfg.Theme)
	showInd := true
	if cfg.ShowPromptIndicator != nil {
		showInd = *cfg.ShowPromptIndicator
	}
	mode := cfg.InputMode
	if !mode.Valid() {
		mode = config.InputModeWarp
	}
	prefs := defaultTerminalPrefs(cfg.NoBlink)
	if cfg.Prefs != nil {
		prefs = normalizeTerminalPrefs(*cfg.Prefs)
	}
	w := &Workspace{
		cfg:           cfg,
		palette:       pal,
		ruler:         ruler,
		termTheme:     theme.ToTerminalTheme(pal),
		termFont:      cfg.TerminalFont,
		uiFont:        cfg.UIFont,
		locale:        cfg.Locale,
		showIndicator: showInd,
		prefs:         prefs,
		splitSignals:  make(map[string]*ui.Signal[float32]),
		paneInputs:    make(map[string]*paneInputState),
		paneCovers:    make(map[string]func() ui.Element),
		inputMode:     ui.NewSignal(mode),
		treeRev:       ui.NewSignal[uint64](0),
		overlayRev:    ui.NewSignal[uint64](0),
		startTime:     time.Now(),
	}

	bm := cfg.Budget
	if bm == nil {
		bm = session.NewDefaultBudgetManager(
			session.WithMaxPerTerminalScrollback(terminal.MaxPerTerminalScrollbackBytes),
			session.WithOverflowPolicy(session.OverflowEvictLRU),
			session.WithEvictionProtection(func(sessionID string) bool {
				return w.mgr != nil && w.mgr.IsSessionVisible(sessionID)
			}),
			session.WithEvictionHandler(func(sessionID string, _ int) {
				w.onScrollbackEvicted(sessionID)
			}),
		)
	}
	w.budget = bm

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

func (w *Workspace) onScrollbackEvicted(sessionID string) {
	if w.mgr != nil {
		w.mgr.SyncSessionScrollback(sessionID)
	}
}

func (w *Workspace) forEachLiveSession(fn func(paneID string, sess *TerminalSession, term *mygoterm.Terminal)) {
	for _, tab := range w.mgr.Tabs() {
		visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
			if sess := w.SessionForPane(leaf.ID); sess != nil {
				if term := sess.Terminal(); term != nil {
					fn(leaf.ID, sess, term)
				}
			}
		})
	}
}

// SetDefaultScrollbackBytes updates the default per-terminal scrollback budget
// for newly created and lazily materialized restored sessions.
func (w *Workspace) SetDefaultScrollbackBytes(bytes int) {
	if w.budget != nil {
		w.budget.SetDefaultPerTerminalScrollback(bytes)
	}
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
func (w *Workspace) CloseTab(tabID string) error {
	if err := w.mgr.CloseTab(tabID); err != nil {
		return err
	}
	keep := w.collectLivePaneIDs()
	w.prunePaneCovers(keep)
	w.prunePaneInputs(keep)
	return nil
}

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
	w.finishFocusChange(prev, paneID)
	return nil
}

// FocusDirection moves focus within the active tab's SplitTree.
func (w *Workspace) FocusDirection(dir session.FocusDirection) (string, error) {
	prev := w.activePaneID()
	paneID, err := w.mgr.FocusDirection(dir)
	if err != nil {
		return "", err
	}
	w.finishFocusChange(prev, paneID)
	return paneID, nil
}

func (w *Workspace) finishFocusChange(prev, paneID string) {
	w.focusMountedPane(paneID)
	if prev != paneID && w.cfg.OnFocusChange != nil {
		w.cfg.OnFocusChange(paneID)
	}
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

// PaneCWD returns paneID's live working directory, falling back safely to empty.
func (w *Workspace) PaneCWD(paneID string) string {
	if w == nil || w.mgr == nil || paneID == "" || !w.HasLivePane(paneID) {
		return ""
	}
	return w.livePaneCWD(paneID)
}

// WritePaneInput writes raw input bytes to paneID's live terminal PTY.
func (w *Workspace) WritePaneInput(paneID, data string) error {
	if w == nil || w.mgr == nil || paneID == "" {
		return fmt.Errorf("workspace: pane %q unavailable", paneID)
	}
	sess := w.SessionForPane(paneID)
	if sess == nil || sess.Closed() {
		return fmt.Errorf("workspace: session for pane %q unavailable", paneID)
	}
	term := sess.Terminal()
	if term == nil {
		return fmt.Errorf("workspace: terminal for pane %q unavailable", paneID)
	}
	if data == "" {
		return nil
	}
	return term.SendContext(context.Background(), []byte(data))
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
	w.forEachLiveSession(func(paneID string, sess *TerminalSession, term *mygoterm.Terminal) {
		spec := sess.Spec()
		if spec.ShellIntegration && spec.Shell == terminal.ShellPwsh {
			if ps, ok := w.mgr.PanePrompt(paneID); !ok || ps.Phase != session.PromptPhaseRunning {
				term.Send(sentinel)
			}
		}
	})
	w.FocusActivePane()
}

// SetTerminalFont updates the monospace font on all live terminals and Warp input editors.
func (w *Workspace) SetTerminalFont(font mygoterm.Font) {
	w.mu.Lock()
	w.termFont = font
	w.mu.Unlock()
	w.forEachLiveSession(func(_ string, _ *TerminalSession, term *mygoterm.Terminal) {
		term.SetFont(font)
	})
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

// TerminalPrefs returns the active terminal behavior preferences snapshot.
func (w *Workspace) TerminalPrefs() TerminalPrefs {
	w.mu.RLock()
	p := w.prefs
	w.mu.RUnlock()
	return p
}

// SetTerminalPrefs applies updated terminal preferences to live sessions and
// future panes, updating contrast, scroll speed, copy-on-select, and layout live.
func (w *Workspace) SetTerminalPrefs(prefs TerminalPrefs) {
	norm := normalizeTerminalPrefs(prefs)
	w.mu.Lock()
	w.prefs = norm
	w.mu.Unlock()

	copyMode := mygoterm.CopyOnSelectNone
	if norm.CopyOnSelect {
		copyMode = mygoterm.CopyOnSelectClipboard
	}
	scrollMul := mygoterm.ScrollMultiplier{Discrete: norm.ScrollMultiplier}
	w.forEachLiveSession(func(_ string, _ *TerminalSession, term *mygoterm.Terminal) {
		term.SetCopyOnSelect(copyMode)
		term.SetScrollMultiplier(scrollMul)
		term.SetMinimumContrast(norm.MinimumContrast)
		term.SetNoLigatures(!norm.FontLigatures)
	})
	w.bumpTree()
	w.bumpOverlay()
}

// SetNewTabAfterCurrent configures whether new tabs insert after the active tab.
func (w *Workspace) SetNewTabAfterCurrent(afterCurrent bool) {
	w.mgr.SetNewTabAfterCurrent(afterCurrent)
}

// SetUndoCloseConfig toggles closed-tab recovery and updates stack capacity.
func (w *Workspace) SetUndoCloseConfig(enabled bool, maxUndo int) {
	w.mgr.SetUndoCloseConfig(enabled, maxUndo)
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
func (w *Workspace) ClosePane(paneID string) error {
	if err := w.mgr.ClosePane(paneID); err != nil {
		return err
	}
	w.deletePaneCover(paneID)
	w.prunePaneInputs(w.collectLivePaneIDs())
	return nil
}

// HasLivePane reports whether paneID is an existing leaf pane in any open tab.
func (w *Workspace) HasLivePane(paneID string) bool {
	if paneID == "" || w.mgr == nil {
		return false
	}
	found := false
	for _, t := range w.mgr.Tabs() {
		visitLeaves(t.Root, func(leaf *terminal.PaneNode) {
			if leaf.ID == paneID {
				found = true
			}
		})
		if found {
			return true
		}
	}
	return false
}

// SetPaneCover mounts a generic overlay render callback over paneID, suspending
// rendering of the underlying Terminal view while keeping its live PTY intact.
// Passing a nil render callback clears any active cover for paneID. Returns
// false without installing a cover if paneID does not match a live pane.
func (w *Workspace) SetPaneCover(paneID string, render func() ui.Element) bool {
	if paneID == "" {
		return false
	}
	if render == nil {
		w.ClearPaneCover(paneID)
		return false
	}
	if !w.HasLivePane(paneID) {
		if w.cfg.OnPaneCoverCleared != nil {
			w.cfg.OnPaneCoverCleared(paneID)
		}
		return false
	}
	w.coverMu.Lock()
	w.paneCovers[paneID] = render
	w.coverMu.Unlock()
	w.bumpTree()
	return true
}

// ClearPaneCover removes any active overlay cover from paneID and immediately
// restores rendering of the underlying live Terminal view.
func (w *Workspace) ClearPaneCover(paneID string) {
	if w.deletePaneCover(paneID) {
		w.bumpTree()
	}
}

// HasPaneCover reports whether paneID currently has an active overlay cover.
func (w *Workspace) HasPaneCover(paneID string) bool {
	if paneID == "" {
		return false
	}
	w.coverMu.RLock()
	_, ok := w.paneCovers[paneID]
	w.coverMu.RUnlock()
	return ok
}

func (w *Workspace) paneCoverFor(paneID string) func() ui.Element {
	w.coverMu.RLock()
	fn := w.paneCovers[paneID]
	w.coverMu.RUnlock()
	return fn
}

func (w *Workspace) deletePaneCover(paneID string) bool {
	if paneID == "" {
		return false
	}
	w.coverMu.Lock()
	_, existed := w.paneCovers[paneID]
	delete(w.paneCovers, paneID)
	w.coverMu.Unlock()
	if existed && w.cfg.OnPaneCoverCleared != nil {
		w.cfg.OnPaneCoverCleared(paneID)
	}
	return existed
}

func (w *Workspace) prunePaneCovers(keep map[string]struct{}) {
	var removed []string
	w.coverMu.Lock()
	if len(keep) == 0 {
		for id := range w.paneCovers {
			removed = append(removed, id)
		}
		clear(w.paneCovers)
	} else {
		for id := range w.paneCovers {
			if _, ok := keep[id]; !ok {
				removed = append(removed, id)
				delete(w.paneCovers, id)
			}
		}
	}
	w.coverMu.Unlock()
	if w.cfg.OnPaneCoverCleared != nil {
		for _, id := range removed {
			w.cfg.OnPaneCoverCleared(id)
		}
	}
}

func (w *Workspace) collectLivePaneIDs() map[string]struct{} {
	keep := make(map[string]struct{})
	for _, t := range w.mgr.Tabs() {
		visitLeaves(t.Root, func(leaf *terminal.PaneNode) {
			keep[leaf.ID] = struct{}{}
		})
	}
	return keep
}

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
	tt := theme.ToTerminalTheme(pal)
	w.mu.Lock()
	w.palette = pal
	w.ruler = ruler
	w.termTheme = tt
	w.mu.Unlock()

	w.forEachLiveSession(func(_ string, _ *TerminalSession, term *mygoterm.Terminal) {
		term.SetTheme(tt, tt)
	})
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
	w.closed.Store(true)
	w.overlayTimerMu.Lock()
	if w.overlayTimer != nil {
		w.overlayTimer.Stop()
		w.overlayTimer = nil
	}
	w.overlayTimerMu.Unlock()
	w.prunePaneInputs(nil)
	w.prunePaneCovers(nil)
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
	prefs := w.prefs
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

	copyMode := mygoterm.CopyOnSelectNone
	if prefs.CopyOnSelect {
		copyMode = mygoterm.CopyOnSelectClipboard
	}
	noClipWrite, clipRead := mapClipboardPolicy(prefs.ClipboardPolicy)
	opts := mygoterm.Options{
		Conn:             conn,
		Theme:            tt,
		DarkTheme:        tt,
		Font:             tf,
		Cursor:           mapCursorStyle(prefs.CursorType),
		NoBlink:          !prefs.CursorBlink,
		NoExitMessage:    !prefs.ShowExitMessage,
		Scrollback:       scrollback,
		ScrollMultiplier: mygoterm.ScrollMultiplier{Discrete: prefs.ScrollMultiplier},
		OptionAsAlt:      prefs.OptionAsAlt,
		CopyOnSelect:     copyMode,
		RightClick:       mapRightClickAction(prefs.RightClickAction),
		MiddleClickPaste: prefs.MiddleClickPaste,
		NoClipboardWrite: noClipWrite,
		ClipboardRead:    clipRead,
		MinimumContrast:  prefs.MinimumContrast,
		NoLigatures:      !prefs.FontLigatures,
		ImageLimit:       imageLimit,
		InputQueueLimit:  inputLimit,
		QueryQueueLimit:  queryLimit,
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
	}
}

func (w *Workspace) bumpTree() {
	w.treeRev.Set(w.treeSeq.Add(1))
}

func (w *Workspace) bumpOverlay() {
	w.overlayRev.Set(w.overlaySeq.Add(1))
}

func mapCursorStyle(c config.CursorStyle) mygoterm.CursorStyle {
	switch c {
	case config.CursorBar:
		return mygoterm.CursorBar
	case config.CursorUnderline:
		return mygoterm.CursorUnderline
	default:
		return mygoterm.CursorBlock
	}
}

func mapRightClickAction(a config.RightClickAction) mygoterm.RightClickAction {
	switch a {
	case config.RightClickPaste:
		return mygoterm.RightClickPaste
	case config.RightClickCopyOrPaste:
		return mygoterm.RightClickCopyOrPaste
	case config.RightClickCopy:
		return mygoterm.RightClickCopy
	default:
		return mygoterm.RightClickContextMenu
	}
}

func mapClipboardPolicy(p config.ClipboardPolicy) (noWrite bool, read mygoterm.ClipboardAccess) {
	switch p {
	case config.ClipboardDeny:
		return true, mygoterm.ClipboardDeny
	case config.ClipboardReadWrite:
		return false, mygoterm.ClipboardAllow
	default:
		return false, mygoterm.ClipboardDeny
	}
}

func (w *Workspace) bumpOverlayAsync() {
	if w.closed.Load() {
		return
	}
	w.overlayDirty.Store(true)
	ctx := w.uiCtx.Live()
	if ctx == nil {
		return
	}
	if !w.overlayPosted.CompareAndSwap(false, true) {
		return
	}
	now := w.monotonicNowNano()
	last := w.overlayLastRun.Load()
	elapsed := time.Duration(now - last)
	if last == 0 || elapsed >= overlayCoalesceInterval {
		w.overlayBurst.Store(0)
		ctx.Post(w.flushOverlayUI)
		return
	}
	if w.overlayBurst.Add(1) <= overlayImmediateBurst {
		ctx.Post(w.flushOverlayUI)
		return
	}
	w.scheduleOverlayFlush(overlayCoalesceInterval - elapsed)
}

func (w *Workspace) monotonicNowNano() int64 {
	d := time.Since(w.startTime).Nanoseconds()
	if d < 0 {
		d = 0
	}
	return d + 1
}

func (w *Workspace) scheduleOverlayFlush(delay time.Duration) {
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	if delay > overlayCoalesceInterval {
		delay = overlayCoalesceInterval
	}
	w.overlayTimerMu.Lock()
	if w.closed.Load() {
		w.overlayTimerMu.Unlock()
		w.overlayPosted.Store(false)
		return
	}
	if w.overlayTimer != nil {
		w.overlayTimer.Stop()
	}
	w.overlayTimer = time.AfterFunc(delay, func() {
		if w.closed.Load() {
			w.overlayPosted.Store(false)
			return
		}
		if w.uiCtx.Post(w.flushOverlayUI) {
			return
		}
		w.overlayPosted.Store(false)
		if !w.closed.Load() && w.overlayDirty.Load() && w.uiCtx.Live() != nil {
			w.bumpOverlayAsync()
		}
	})
	w.overlayTimerMu.Unlock()
}

func (w *Workspace) flushOverlayUI() {
	if w.closed.Load() {
		w.overlayPosted.Store(false)
		return
	}
	w.overlayDirty.Store(false)
	w.syncPaneRuntimeStates()
	w.overlayRev.Set(w.overlaySeq.Add(1))
	if w.cfg.OnMetadataChange != nil {
		w.cfg.OnMetadataChange()
	}
	w.overlayLastRun.Store(w.monotonicNowNano())
	w.overlayPosted.Store(false)
	if w.overlayDirty.Load() && !w.closed.Load() && w.overlayPosted.CompareAndSwap(false, true) {
		w.scheduleOverlayFlush(overlayCoalesceInterval)
	}
}

func (w *Workspace) postUI(fn func()) {
	if fn == nil || w.closed.Load() {
		return
	}
	if w.uiCtx.Post(func() {
		if w.closed.Load() {
			return
		}
		fn()
	}) {
		return
	}
	fn()
}

func (w *Workspace) focusMountedPane(paneID string) {
	if w.HasPaneCover(paneID) {
		return
	}
	w.inputMu.Lock()
	st := w.paneInputs[paneID]
	w.inputMu.Unlock()
	if st == nil {
		return
	}
	if w.isWarpDockVisiblePeek(st) && st.focusInput != nil {
		st.focusInput()
		return
	}
	if st.focusTerm != nil {
		st.focusTerm()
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
