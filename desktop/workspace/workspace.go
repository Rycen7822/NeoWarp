package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/plugins/terminal/core"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
)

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

type Config struct {
	// Theme supplies semantic palette and layout ruler tokens (defaults to Campbell).
	Theme theme.Theme
	// Budget overrides the global scrollback budget manager (defaults to 4 MiB / 256 MiB LRU).
	Budget *session.BudgetManager
	// MaxUndo overrides the undo-close stack depth (defaults to 20).
	MaxUndo int
	// ShowPromptIndicator enables the 1px OSC 133 top indicator (defaults to true when nil).
	ShowPromptIndicator *bool
	// ConnFactory overrides local PTY + Job creation with a custom io.ReadWriteCloser transport.
	ConnFactory func(ctx context.Context, spec terminal.SessionLaunchSpec) (io.ReadWriteCloser, error)
	PTYHost     *ptyhost.Manager
	// OSCParserFactory builds a per-session OSCStreamParser feeding OSC 7/133/Title into TabManager.
	OSCParserFactory func() terminal.OSCStreamParser
	// OnKey intercepts terminal key presses before default keybinds.
	OnKey    func(sessionID string, mods ui.Modifiers, key ui.Key) bool
	OnSearch func(sessionID string, status mygoterm.SearchStatus)
	// OnMetadataChange runs on the UI thread when tab titles or OSC 7 CWD metadata change.
	OnMetadataChange func()
	OnFocusChange    func(paneID string)
	// PrepareSpec optionally transforms launch specs before materializing any session.
	PrepareSpec func(ctx context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionLaunchSpec, error)
	InputMode   config.InputMode
	// ToolbeltActive reports whether an external CLI Toolbelt overrides the bottom dock.
	ToolbeltActive     func() bool
	OnClickCWD         func(paneID, cwd string)
	OnClickGit         func(paneID, cwd string)
	OnSplitPane        func(paneID string, dir terminal.SplitDirection)
	OnCopyPath         func(path string)
	OnCommandSubmitted func(paneID, cmd, cwd string)
	// OnCommandFinished notifies the shell when a running command returns to prompt (OSC 133;D/A).
	OnCommandFinished func(paneID string)
	// OnPaneCoverCleared notifies the shell when closing a pane or tab removes an active pane cover.
	OnPaneCoverCleared func(paneID string)
	// OnPaneClosed notifies the shell whenever closing a pane or tab removes a terminal pane.
	OnPaneClosed func(paneID string)
	// PostUI optionally supplies a persistent UI-thread poster when Workspace is unmounted.
	PostUI       func(func()) bool
	TerminalFont mygoterm.Font
	UIFont       config.FontSpec
	Locale       config.Locale
	// NoBlink disables default cursor blinking unless requested by programs.
	NoBlink bool
	Prefs   *TerminalPrefs
}

// Workspace binds session.TabManager to MyGo rendering and terminal lifecycles
// (lazy creation, synchronous DetachView on hide, deterministic Close + job + budget release).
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
	pendingUIMu    sync.Mutex
	pendingUI      []func()
	startTime      time.Time
	closed         atomic.Bool
	compComputeFn  func(warpCompletionContext) warpCompletionResult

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

// SetDefaultScrollbackBytes updates the per-terminal scrollback cap for live and future sessions.
func (w *Workspace) SetDefaultScrollbackBytes(bytes int) {
	if w.budget != nil {
		w.budget.SetDefaultPerTerminalScrollback(bytes)
		bytes = w.budget.Config().PerTerminalScrollbackBytes
	}
	if bytes < 0 {
		bytes = 0
	}
	w.forEachLiveSession(func(_ string, sess *TerminalSession, _ *mygoterm.Terminal) {
		if w.budget != nil && w.budget.ReservedFor(sess.ID()) == 0 {
			return
		}
		sess.SetScrollbackLimit(bytes)
	})
}

func (w *Workspace) Manager() *session.TabManager { return w.mgr }

func (w *Workspace) Budget() *session.BudgetManager { return w.budget }

// CreatedTerminalCount returns total native terminal instances created (0 for dormant restored tabs).
func (w *Workspace) CreatedTerminalCount() int64 { return w.createdCount.Load() }

func (w *Workspace) Tabs() []terminal.TabState { return w.mgr.Tabs() }

func (w *Workspace) ActiveTabID() string { return w.mgr.ActiveTabID() }

func (w *Workspace) OpenTab(ctx context.Context, spec terminal.SessionLaunchSpec) (terminal.TabState, error) {
	return w.mgr.OpenTab(ctx, spec)
}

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

// ActiveTerminalSummary describes a terminal pane with active foreground work.
type ActiveTerminalSummary struct {
	TabID           string `json:"tab_id"`
	PaneID          string `json:"pane_id"`
	Title           string `json:"title"`
	RunningCmd      bool   `json:"running_cmd"`
	ChildProcs      bool   `json:"child_procs"`
	IsSSH           bool   `json:"is_ssh"`
	SurvivesHotSwap bool   `json:"survives_hot_swap,omitempty"`
}

// HasActiveTerminalWork reports panes running commands (OSC 133), child processes (Job > 1), or live SSH.
func (w *Workspace) HasActiveTerminalWork() []ActiveTerminalSummary {
	if w == nil || w.mgr == nil {
		return nil
	}
	var out []ActiveTerminalSummary
	for _, tab := range w.mgr.Tabs() {
		visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
			paneID := leaf.ID
			ps, hasPS := w.mgr.PanePrompt(paneID)
			runningCmd := hasPS && (ps.Running || ps.Phase == session.PromptPhaseRunning)
			sess := w.SessionForPane(paneID)
			var childProcs, isSSH, survives bool
			if sess != nil && !sess.Closed() {
				survives = sess.SurvivesHotSwap()
				if sess.ActiveProcessCountNonBlocking() > 1 {
					childProcs = true
				}
				if sess.Spec().SSH != nil {
					isSSH = true
				}
			}
			if !runningCmd && !childProcs && !isSSH {
				return
			}
			title := strings.TrimSpace(ps.Title)
			if title == "" {
				title = strings.TrimSpace(tab.Title)
			}
			if title == "" && sess != nil && sess.Spec().SSH != nil {
				title = strings.TrimSpace(sess.Spec().SSH.Host)
			}
			if title == "" {
				title = paneID
			}
			out = append(out, ActiveTerminalSummary{
				TabID:           tab.ID,
				PaneID:          paneID,
				Title:           title,
				RunningCmd:      runningCmd,
				ChildProcs:      childProcs,
				IsSSH:           isSSH,
				SurvivesHotSwap: survives,
			})
		})
	}
	return out
}

func (w *Workspace) HasInterruptibleTerminalWork() []ActiveTerminalSummary {
	all := w.HasActiveTerminalWork()
	if len(all) == 0 {
		return nil
	}
	var out []ActiveTerminalSummary
	for _, item := range all {
		if !item.SurvivesHotSwap {
			out = append(out, item)
		}
	}
	return out
}

// PaneHandoffState captures per-pane launch specification and Warp input draft/history.
type PaneHandoffState struct {
	PaneID           string                  `json:"pane_id"`
	Title            string                  `json:"title,omitempty"`
	Host             terminal.HostTarget     `json:"host,omitempty"`
	WSLDistro        string                  `json:"wsl_distro,omitempty"`
	Shell            terminal.ShellKind      `json:"shell,omitempty"`
	CWD              string                  `json:"cwd,omitempty"`
	Command          []string                `json:"command,omitempty"`
	SSH              *terminal.SSHSpec       `json:"ssh,omitempty"`
	ShellIntegration bool                    `json:"shell_integration,omitempty"`
	Cols             int                     `json:"cols,omitempty"`
	Rows             int                     `json:"rows,omitempty"`
	CellWidth        int                     `json:"cell_width,omitempty"`
	CellHeight       int                     `json:"cell_height,omitempty"`
	Draft            string                  `json:"draft,omitempty"`
	History          []string                `json:"history,omitempty"`
	PTYHost          *terminal.PTYHostAttach `json:"pty_host,omitempty"`
}

// TabHandoffState captures one terminal tab's full SplitTree JSON and per-pane metadata.
type TabHandoffState struct {
	ID            string                      `json:"id,omitempty"`
	Title         string                      `json:"title,omitempty"`
	ExplicitTitle bool                        `json:"explicit_title,omitempty"`
	ActivePaneID  string                      `json:"active_pane_id,omitempty"`
	SplitTree     json.RawMessage             `json:"split_tree,omitempty"`
	Panes         map[string]PaneHandoffState `json:"panes,omitempty"`
}

// WorkspaceHandoffState captures the full terminal workspace layout and Warp input states for hot swap.
type WorkspaceHandoffState struct {
	ActiveTabIndex int               `json:"active_tab_index"`
	ActiveTabID    string            `json:"active_tab_id,omitempty"`
	InputMode      config.InputMode  `json:"input_mode,omitempty"`
	Tabs           []TabHandoffState `json:"tabs,omitempty"`
}

// ExportHandoffState exports all tabs, SplitTree topologies, per-pane launch specs, and Warp input drafts/history.
func (w *Workspace) ExportHandoffState() WorkspaceHandoffState {
	if w == nil || w.mgr == nil {
		return WorkspaceHandoffState{}
	}
	tabs := w.mgr.Tabs()
	activeTabID := w.mgr.ActiveTabID()
	out := WorkspaceHandoffState{
		ActiveTabIndex: -1,
		ActiveTabID:    activeTabID,
		InputMode:      w.InputMode(),
		Tabs:           make([]TabHandoffState, 0, len(tabs)),
	}
	for i, tab := range tabs {
		if tab.ID == activeTabID {
			out.ActiveTabIndex = i
		}
		ts := TabHandoffState{
			ID:            tab.ID,
			Title:         tab.Title,
			ExplicitTitle: w.mgr.IsTabTitleExplicit(tab.ID),
			ActivePaneID:  tab.ActivePaneID,
			Panes:         make(map[string]PaneHandoffState),
		}
		if tree, err := session.NewSplitTreeFromRoot(tab.Root, tab.ActivePaneID); err == nil && !tree.IsEmpty() {
			if raw, err := tree.MarshalJSON(); err == nil {
				ts.SplitTree = raw
			}
		}
		visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
			spec, _ := w.mgr.PaneLaunchSpec(leaf.ID)
			ps, _ := w.mgr.PanePrompt(leaf.ID)
			cwd := w.livePaneCWD(leaf.ID)
			if cwd == "" {
				cwd = spec.CWD
			}
			draft, hist := w.exportPaneInput(leaf.ID)
			var sshCopy *terminal.SSHSpec
			if spec.SSH != nil {
				cp := *spec.SSH
				cp.ExtraArgs = slices.Clone(spec.SSH.ExtraArgs)
				sshCopy = &cp
			}
			cols, rows, cellW, cellH := spec.Cols, spec.Rows, spec.CellWidth, spec.CellHeight
			var ptyAttach *terminal.PTYHostAttach
			if sess := w.SessionForPane(leaf.ID); sess != nil {
				if sc, sr, sw, sh := sess.Dimensions(); sc > 0 && sr > 0 {
					cols, rows = sc, sr
					if sw > 0 {
						cellW = sw
					}
					if sh > 0 {
						cellH = sh
					}
				}
				if sess.SurvivesHotSwap() {
					if ref, ok := sess.HostRef(); ok {
						ptyAttach = &terminal.PTYHostAttach{
							EndpointKind:    string(ref.Endpoint.Kind),
							EndpointAddress: ref.Endpoint.Address,
							SessionID:       ref.SessionID,
							ProtocolVersion: ref.ProtocolVersion,
							BinaryHash:      ref.BinaryHash,
						}
					}
				}
			}
			ts.Panes[leaf.ID] = PaneHandoffState{
				PaneID:           leaf.ID,
				Title:            ps.Title,
				Host:             spec.Host,
				WSLDistro:        spec.WSLDistro,
				Shell:            spec.Shell,
				CWD:              cwd,
				Command:          slices.Clone(spec.Command),
				SSH:              sshCopy,
				ShellIntegration: spec.ShellIntegration,
				Cols:             cols,
				Rows:             rows,
				CellWidth:        cellW,
				CellHeight:       cellH,
				Draft:            draft,
				History:          hist,
				PTYHost:          ptyAttach,
			}
		})
		out.Tabs = append(out.Tabs, ts)
	}
	return out
}

// RestoreHandoffState rebuilds all tabs, SplitTree topologies, per-pane launch specs, and Warp inputs.
func (w *Workspace) RestoreHandoffState(state WorkspaceHandoffState) error {
	if w == nil || w.mgr == nil {
		return nil
	}
	if state.InputMode.Valid() {
		w.inputMode.Set(state.InputMode)
	}
	if len(state.Tabs) == 0 {
		return nil
	}
	if len(w.mgr.Tabs()) > 0 {
		closedPanes := w.allPaneIDs()
		w.prunePaneInputs(nil)
		w.prunePaneCovers(nil)
		_ = w.mgr.CloseAll()
		w.notifyClosedPanes(closedPanes, nil)
	}

	type restoredTab struct {
		origID       string
		liveTabID    string
		activePaneID string
		hasHostedRef bool
	}
	restored := make([]restoredTab, 0, len(state.Tabs))

	for _, tabSnap := range state.Tabs {
		tabHasHosted := false
		for _, ps := range tabSnap.Panes {
			if ps.PTYHost != nil && ps.PTYHost.SessionID != "" {
				tabHasHosted = true
				break
			}
		}
		var tree session.SplitTree
		if len(tabSnap.SplitTree) > 0 {
			if err := json.Unmarshal(tabSnap.SplitTree, &tree); err != nil {
				return fmt.Errorf("workspace: unmarshal split tree for tab %q: %w", tabSnap.ID, err)
			}
		}
		root := tree.Root()
		if root == nil {
			var fallback PaneHandoffState
			for _, ps := range tabSnap.Panes {
				fallback = ps
				break
			}
			spec := launchSpecFromPaneHandoff(fallback)
			created, err := w.mgr.OpenBackgroundTabWithExplicit(spec, tabSnap.Title, tabSnap.ExplicitTitle)
			if err != nil {
				return err
			}
			w.restorePaneInput(created.ActivePaneID, fallback.Draft, fallback.History)
			restored = append(restored, restoredTab{
				origID:       tabSnap.ID,
				liveTabID:    created.ID,
				activePaneID: created.ActivePaneID,
				hasHostedRef: tabHasHosted,
			})
			continue
		}

		firstOrig := leftmostLeafNode(root)
		firstState := tabSnap.Panes[firstOrig.ID]
		created, err := w.mgr.OpenBackgroundTabWithExplicit(
			launchSpecFromPaneHandoff(firstState),
			tabSnap.Title,
			tabSnap.ExplicitTitle,
		)
		if err != nil {
			return err
		}
		origToLive := make(map[string]string, len(tabSnap.Panes))
		if err := w.replaySplitSubtree(root, created.ActivePaneID, tabSnap.Panes, origToLive); err != nil {
			return err
		}
		for origID, liveID := range origToLive {
			if ps, ok := tabSnap.Panes[origID]; ok {
				w.restorePaneInput(liveID, ps.Draft, ps.History)
			}
		}
		origActive := tabSnap.ActivePaneID
		if origActive == "" {
			origActive = tree.ActivePaneID()
		}
		liveActive := origToLive[origActive]
		if liveActive == "" {
			liveActive = created.ActivePaneID
		}
		w.mgr.SetTabActivePane(created.ID, liveActive)
		restored = append(restored, restoredTab{
			origID:       tabSnap.ID,
			liveTabID:    created.ID,
			activePaneID: liveActive,
			hasHostedRef: tabHasHosted,
		})
	}

	if len(restored) == 0 {
		return nil
	}
	targetIdx := -1
	if state.ActiveTabID != "" {
		for i, rt := range restored {
			if rt.origID == state.ActiveTabID {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx < 0 {
		if state.ActiveTabIndex >= 0 && state.ActiveTabIndex < len(restored) {
			targetIdx = state.ActiveTabIndex
		} else {
			targetIdx = 0
		}
	}
	active := restored[targetIdx]
	var materializeIDs []string
	for i, rt := range restored {
		if i != targetIdx && rt.hasHostedRef {
			materializeIDs = append(materializeIDs, rt.liveTabID)
		}
	}
	if len(materializeIDs) > 0 {
		var wg sync.WaitGroup
		wg.Add(len(materializeIDs) + 1)
		var activeErr error
		go func() {
			defer wg.Done()
			activeErr = w.mgr.MaterializeBackgroundTabContext(context.Background(), active.liveTabID)
		}()
		for _, id := range materializeIDs {
			tabID := id
			go func() {
				defer wg.Done()
				_ = w.mgr.MaterializeBackgroundTabContext(context.Background(), tabID)
			}()
		}
		wg.Wait()
		if activeErr != nil {
			return activeErr
		}
	}
	if err := w.mgr.SelectTabContext(context.Background(), active.liveTabID); err != nil {
		return err
	}
	if active.activePaneID != "" {
		if err := w.mgr.FocusPane(active.activePaneID); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workspace) replaySplitSubtree(
	origNode *terminal.PaneNode,
	targetLivePaneID string,
	panes map[string]PaneHandoffState,
	origToLive map[string]string,
) error {
	if origNode == nil {
		return nil
	}
	if origNode.IsLeaf() {
		origToLive[origNode.ID] = targetLivePaneID
		return nil
	}
	secondFirst := leftmostLeafNode(origNode.Second)
	var secondSpec terminal.SessionLaunchSpec
	if secondFirst != nil {
		secondSpec = launchSpecFromPaneHandoff(panes[secondFirst.ID])
	}
	updated, err := w.mgr.SplitPane(context.Background(), targetLivePaneID, origNode.Direction, secondSpec)
	if err != nil {
		return err
	}
	splitNode := findSplitNodeWithFirstLeaf(updated.Root, targetLivePaneID)
	if splitNode == nil || splitNode.Second == nil {
		return fmt.Errorf("workspace: split node not found for pane %q", targetLivePaneID)
	}
	if err := w.ResizeSplit(splitNode.ID, origNode.Ratio); err != nil {
		return err
	}
	if err := w.replaySplitSubtree(origNode.First, targetLivePaneID, panes, origToLive); err != nil {
		return err
	}
	return w.replaySplitSubtree(origNode.Second, splitNode.Second.ID, panes, origToLive)
}

func launchSpecFromPaneHandoff(p PaneHandoffState) terminal.SessionLaunchSpec {
	var sshCopy *terminal.SSHSpec
	if p.SSH != nil {
		cp := *p.SSH
		cp.ExtraArgs = slices.Clone(p.SSH.ExtraArgs)
		sshCopy = &cp
	}
	var ptyCopy *terminal.PTYHostAttach
	if p.PTYHost != nil && p.PTYHost.SessionID != "" {
		cp := *p.PTYHost
		ptyCopy = &cp
	}
	return terminal.SessionLaunchSpec{
		Host:             p.Host,
		WSLDistro:        p.WSLDistro,
		Shell:            p.Shell,
		CWD:              p.CWD,
		Command:          slices.Clone(p.Command),
		SSH:              sshCopy,
		ShellIntegration: p.ShellIntegration,
		Cols:             p.Cols,
		Rows:             p.Rows,
		CellWidth:        p.CellWidth,
		CellHeight:       p.CellHeight,
		PTYHostAttach:    ptyCopy,
	}
}

func leftmostLeafNode(n *terminal.PaneNode) *terminal.PaneNode {
	for n != nil && !n.IsLeaf() {
		n = n.First
	}
	return n
}

func findSplitNodeWithFirstLeaf(n *terminal.PaneNode, leafID string) *terminal.PaneNode {
	if n == nil || n.IsLeaf() {
		return nil
	}
	if n.First != nil && n.First.IsLeaf() && n.First.ID == leafID {
		return n
	}
	if found := findSplitNodeWithFirstLeaf(n.First, leafID); found != nil {
		return found
	}
	return findSplitNodeWithFirstLeaf(n.Second, leafID)
}

func (w *Workspace) ExportLayout() []config.TabLayout { return w.mgr.ExportLayout() }

// SelectTab activates tabID, detaching the previous tab's views and lazily creating dormant terminals.
func (w *Workspace) SelectTab(tabID string) error { return w.mgr.SelectTab(tabID) }

func (w *Workspace) SelectTabContext(ctx context.Context, tabID string) error {
	return w.mgr.SelectTabContext(ctx, tabID)
}

// CloseTab closes tabID, releases its native handles, Job Object, and scrollback budget.
func (w *Workspace) CloseTab(tabID string) error {
	candidates := w.tabPaneIDs(tabID)
	err := w.mgr.CloseTab(tabID)
	keep := w.collectLivePaneIDs()
	w.prunePaneCovers(keep)
	w.prunePaneInputs(keep)
	w.notifyClosedPanes(candidates, keep)
	return err
}

type transferredPaneInput struct {
	draft   string
	history []string
}

// ExtractedWorkspaceTab bundles a live terminal tab and its per-pane input state for cross-window transfer.
type ExtractedWorkspaceTab struct {
	mgrTab *session.ExtractedTab
	inputs map[string]transferredPaneInput
}

// ExtractTab detaches tabID from w without closing its PTY or scrollback for adoption by another Workspace.
func (w *Workspace) ExtractTab(tabID string) (*ExtractedWorkspaceTab, error) {
	if w == nil || w.mgr == nil {
		return nil, session.ErrTabNotFound
	}
	candidates := w.tabPaneIDs(tabID)
	inputs := make(map[string]transferredPaneInput, len(candidates))
	for _, pid := range candidates {
		draft, history := w.exportPaneInput(pid)
		if draft != "" || len(history) > 0 {
			inputs[pid] = transferredPaneInput{draft: draft, history: history}
		}
	}
	ext, err := w.mgr.ExtractTab(tabID)
	if err != nil {
		return nil, err
	}
	keep := w.collectLivePaneIDs()
	w.prunePaneCovers(keep)
	w.prunePaneInputs(keep)
	return &ExtractedWorkspaceTab{mgrTab: ext, inputs: inputs}, nil
}

// AdoptTab attaches an extracted live tab into w and rebinds session callbacks to w.
func (w *Workspace) AdoptTab(ext *ExtractedWorkspaceTab, activate bool) (terminal.TabState, error) {
	if w == nil || w.mgr == nil || ext == nil || ext.mgrTab == nil {
		return terminal.TabState{}, session.ErrTabNotFound
	}
	tab, err := w.mgr.AdoptTab(ext.mgrTab, activate)
	if err != nil {
		return terminal.TabState{}, err
	}
	visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
		if sess := w.SessionForPane(leaf.ID); sess != nil {
			sess.setOwner(w)
		}
		if saved, ok := ext.inputs[leaf.ID]; ok {
			w.restorePaneInput(leaf.ID, saved.draft, saved.history)
		}
	})
	w.bumpTree()
	return tab, nil
}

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

func (w *Workspace) FocusPane(paneID string) error {
	prev := w.activePaneID()
	if err := w.mgr.FocusPane(paneID); err != nil {
		return err
	}
	w.finishFocusChange(prev, paneID)
	return nil
}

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

// FocusActivePane focuses the active pane's Warp input box when visible, else its terminal view.
func (w *Workspace) FocusActivePane() {
	if paneID := w.activePaneID(); paneID != "" {
		w.focusMountedPane(paneID)
	}
}

func (w *Workspace) ActivePaneID() string { return w.activePaneID() }

func (w *Workspace) ActivePaneCWD() string {
	paneID := w.activePaneID()
	if paneID == "" {
		return ""
	}
	return w.livePaneCWD(paneID)
}

func (w *Workspace) PaneCWD(paneID string) string {
	if w == nil || w.mgr == nil || paneID == "" || !w.HasLivePane(paneID) {
		return ""
	}
	return w.livePaneCWD(paneID)
}

// PaneLiveEnv returns a cloned allowlisted live shell env map for paneID, or nil if unset.
func (w *Workspace) PaneLiveEnv(paneID string) map[string]string {
	if w == nil || w.mgr == nil || paneID == "" {
		return nil
	}
	return w.mgr.PaneLiveEnv(paneID)
}

func (w *Workspace) ActivePaneLiveEnv() map[string]string {
	if w == nil || w.mgr == nil {
		return nil
	}
	paneID := w.activePaneID()
	if paneID == "" {
		return nil
	}
	return w.mgr.PaneLiveEnv(paneID)
}

func (w *Workspace) PaneLaunchSpec(paneID string) (terminal.SessionLaunchSpec, bool) {
	if w == nil || w.mgr == nil || paneID == "" {
		return terminal.SessionLaunchSpec{}, false
	}
	return w.mgr.PaneLaunchSpec(paneID)
}

func (w *Workspace) ActivePaneLaunchSpec() (terminal.SessionLaunchSpec, bool) {
	if w == nil || w.mgr == nil {
		return terminal.SessionLaunchSpec{}, false
	}
	paneID := w.activePaneID()
	if paneID == "" {
		return terminal.SessionLaunchSpec{}, false
	}
	return w.mgr.PaneLaunchSpec(paneID)
}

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

func (w *Workspace) InputMode() config.InputMode { return w.inputMode.Peek() }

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
		if !spec.ShellIntegration || spec.SSH != nil {
			return
		}
		shellName := strings.TrimSpace(w.mgr.PaneLiveEnv(paneID)["NEOWARP_SHELL"])
		supportsLiveToggle := shellName == "pwsh" || shellName == "zsh" ||
			shellName == "bash" || shellName == "fish" ||
			(shellName == "" && spec.Shell == terminal.ShellPwsh)
		if !supportsLiveToggle {
			return
		}
		if ps, ok := w.mgr.PanePrompt(paneID); ok && ps.PromptCount > 0 && ps.Phase != session.PromptPhaseRunning {
			term.Send(sentinel)
		}
	})
	w.FocusActivePane()
}

func (w *Workspace) SetTerminalFont(font mygoterm.Font) {
	w.mu.Lock()
	w.termFont = font
	w.mu.Unlock()
	w.forEachLiveSession(func(_ string, _ *TerminalSession, term *mygoterm.Terminal) {
		term.SetFont(font)
	})
	w.bumpTree()
}

func (w *Workspace) SetUIFont(font config.FontSpec) {
	w.mu.Lock()
	w.uiFont = font
	w.mu.Unlock()
	w.bumpTree()
}

func (w *Workspace) SetLocale(loc config.Locale) {
	w.mu.Lock()
	w.locale = loc
	w.mu.Unlock()
	w.bumpTree()
}

func (w *Workspace) TerminalPrefs() TerminalPrefs {
	w.mu.RLock()
	p := w.prefs
	w.mu.RUnlock()
	return p
}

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
	noClipWrite, clipRead := mapClipboardPolicy(norm.ClipboardPolicy)
	cursorStyle := mapCursorStyle(norm.CursorType)
	rightClick := mapRightClickAction(norm.RightClickAction)
	w.forEachLiveSession(func(_ string, _ *TerminalSession, term *mygoterm.Terminal) {
		term.SetCursor(cursorStyle)
		term.SetNoBlink(!norm.CursorBlink)
		term.SetOptionAsAlt(norm.OptionAsAlt)
		term.SetMiddleClickPaste(norm.MiddleClickPaste)
		term.SetRightClickAction(rightClick)
		term.SetClipboardPolicy(noClipWrite, clipRead)
		term.SetShowExitMessage(norm.ShowExitMessage)
		term.SetCopyOnSelect(copyMode)
		term.SetScrollMultiplier(scrollMul)
		term.SetMinimumContrast(norm.MinimumContrast)
		term.SetNoLigatures(!norm.FontLigatures)
	})
	w.bumpTree()
	w.bumpOverlay()
}

func (w *Workspace) SetNewTabAfterCurrent(afterCurrent bool) {
	w.mgr.SetNewTabAfterCurrent(afterCurrent)
}

func (w *Workspace) SetUndoCloseConfig(enabled bool, maxUndo int) {
	w.mgr.SetUndoCloseConfig(enabled, maxUndo)
}

func (w *Workspace) currentLocale() config.Locale {
	w.mu.RLock()
	loc := w.locale
	w.mu.RUnlock()
	return loc
}

func (w *Workspace) SetPaneGitInfo(paneID string, info PaneGitInfo) {
	if paneID == "" {
		return
	}
	st := w.inputStateFor(paneID)
	if st.gitInfo.Peek() != info {
		st.gitInfo.Set(info)
	}
}

func (w *Workspace) PaneInputEditor(paneID string) *editor.State {
	if paneID == "" {
		return nil
	}
	return w.inputStateFor(paneID).ed
}

func (w *Workspace) PaneInputHistory(paneID string) []string {
	if paneID == "" {
		return nil
	}
	return w.inputStateFor(paneID).historySnapshot()
}

// ResizeSplit clamps nodeID's ratio to [0.1, 0.9] and syncs its live split signal.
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

// ClosePane closes paneID, promotes its sibling, and releases native handles, job, and budget.
func (w *Workspace) ClosePane(paneID string) error {
	var candidates []string
	if w.HasLivePane(paneID) {
		candidates = []string{paneID}
	}
	err := w.mgr.ClosePane(paneID)
	keep := w.collectLivePaneIDs()
	w.prunePaneCovers(keep)
	w.prunePaneInputs(keep)
	w.notifyClosedPanes(candidates, keep)
	return err
}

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

// SetPaneCover mounts an overlay over paneID without closing its live PTY; nil clears the cover.
// Returns false without installing a cover if paneID is not a live pane.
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

func (w *Workspace) ClearPaneCover(paneID string) {
	if w.deletePaneCover(paneID) {
		w.bumpTree()
	}
}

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

func (w *Workspace) tabPaneIDs(tabID string) []string {
	tab, ok := w.mgr.Tab(tabID)
	if !ok || tab.Root == nil {
		return nil
	}
	var ids []string
	visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
		ids = append(ids, leaf.ID)
	})
	return ids
}

func (w *Workspace) allPaneIDs() []string {
	var ids []string
	for _, tab := range w.mgr.Tabs() {
		visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
			ids = append(ids, leaf.ID)
		})
	}
	return ids
}

func (w *Workspace) notifyClosedPanes(candidates []string, keep map[string]struct{}) {
	if w.cfg.OnPaneClosed == nil || len(candidates) == 0 {
		return
	}
	for _, id := range candidates {
		if _, alive := keep[id]; !alive {
			w.cfg.OnPaneClosed(id)
		}
	}
}

func (w *Workspace) HandleOSC133(paneOrSessionID string, ev terminal.OSC133Event) bool {
	return w.mgr.HandleOSC133(paneOrSessionID, ev)
}

func (w *Workspace) HandleOSC7(paneOrSessionID string, ev terminal.OSC7Event) bool {
	return w.mgr.HandleOSC7(paneOrSessionID, ev)
}

func (w *Workspace) HandleEnv(paneOrSessionID string, env map[string]string) bool {
	return w.mgr.HandleEnv(paneOrSessionID, env)
}

func (w *Workspace) PanePromptState(paneID string) (session.PanePromptState, bool) {
	return w.mgr.PanePrompt(paneID)
}

func (w *Workspace) SessionForPane(paneID string) *TerminalSession {
	h, ok := w.mgr.SessionHandle(paneID)
	if !ok {
		return nil
	}
	ts, _ := h.(*TerminalSession)
	return ts
}

func (w *Workspace) TerminalForPane(paneID string) *mygoterm.Terminal {
	if s := w.SessionForPane(paneID); s != nil {
		return s.Terminal()
	}
	return nil
}

func (w *Workspace) ActiveTerminal() *mygoterm.Terminal {
	tab, ok := w.mgr.Tab(w.mgr.ActiveTabID())
	if !ok {
		return nil
	}
	return w.TerminalForPane(tab.ActivePaneID)
}

func toCoreTheme(tt *mygoterm.Theme) core.Theme {
	if tt == nil {
		return core.Theme{}
	}
	th := core.Theme{
		Foreground: core.RGB{R: tt.Foreground.R, G: tt.Foreground.G, B: tt.Foreground.B},
		Background: core.RGB{R: tt.Background.R, G: tt.Background.G, B: tt.Background.B},
	}
	if tt.Cursor.A > 0 {
		c := core.RGB{R: tt.Cursor.R, G: tt.Cursor.G, B: tt.Cursor.B}
		th.Cursor = &c
	}
	for i := range tt.Palette {
		th.Palette[i] = core.RGB{R: tt.Palette[i].R, G: tt.Palette[i].G, B: tt.Palette[i].B}
	}
	return th
}

func (w *Workspace) SetTheme(th theme.Theme) {
	pal, ruler := ResolvePaletteAndRuler(th)
	tt := theme.ToTerminalTheme(pal)
	w.mu.Lock()
	w.palette = pal
	w.ruler = ruler
	w.termTheme = tt
	w.mu.Unlock()

	coreTh := toCoreTheme(tt)
	w.forEachLiveSession(func(_ string, sess *TerminalSession, term *mygoterm.Terminal) {
		term.SetTheme(tt, tt)
		sess.SetTheme(coreTh)
	})
	w.bumpTree()
}

func (w *Workspace) SetShowPromptIndicator(show bool) {
	w.mu.Lock()
	changed := w.showIndicator != show
	w.showIndicator = show
	w.mu.Unlock()
	if changed {
		w.bumpOverlay()
	}
}

func (w *Workspace) ShowPromptIndicator() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.showIndicator
}

func (w *Workspace) Palette() theme.DerivedPalette {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.palette
}

func (w *Workspace) Ruler() theme.LayoutRuler {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.ruler
}

// DetachActiveTab synchronously detaches views for the active tab when hidden behind another mode.
func (w *Workspace) DetachActiveTab() {
	w.mgr.DetachActiveTab()
}

func (w *Workspace) DetachForHotSwap() error {
	if w == nil {
		return nil
	}
	w.closed.Store(true)
	w.overlayTimerMu.Lock()
	if w.overlayTimer != nil {
		w.overlayTimer.Stop()
		w.overlayTimer = nil
	}
	w.overlayTimerMu.Unlock()
	closedPanes := w.allPaneIDs()
	var sessions []*TerminalSession
	w.forEachLiveSession(func(_ string, sess *TerminalSession, _ *mygoterm.Terminal) {
		sessions = append(sessions, sess)
	})
	if len(sessions) > 0 {
		var wg sync.WaitGroup
		done := make(chan struct{})
		for _, sess := range sessions {
			s := sess
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = s.Detach()
			}()
		}
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2500 * time.Millisecond):
		}
	}
	w.prunePaneInputs(nil)
	w.prunePaneCovers(nil)
	err := w.mgr.CloseAll()
	w.notifyClosedPanes(closedPanes, nil)
	return err
}

// Close shuts down all tabs/sessions, releasing native handles, foreground jobs, and budgets.
func (w *Workspace) Close() error {
	w.closed.Store(true)
	w.overlayTimerMu.Lock()
	if w.overlayTimer != nil {
		w.overlayTimer.Stop()
		w.overlayTimer = nil
	}
	w.overlayTimerMu.Unlock()
	closedPanes := w.allPaneIDs()
	w.prunePaneInputs(nil)
	w.prunePaneCovers(nil)
	err := w.mgr.CloseAll()
	w.notifyClosedPanes(closedPanes, nil)
	return err
}

func hostRefFromAttach(a terminal.PTYHostAttach) ptyhost.HostRef {
	return ptyhost.HostRef{
		Endpoint: ipc.Endpoint{
			Kind:    ipc.TransportKind(a.EndpointKind),
			Address: a.EndpointAddress,
		},
		SessionID:       a.SessionID,
		ProtocolVersion: a.ProtocolVersion,
		BinaryHash:      a.BinaryHash,
	}
}

// ReattachOrphanPTYSessions discovers detached sessions from live PTY hosts and opens tabs for them.
func (w *Workspace) ReattachOrphanPTYSessions(ctx context.Context) int {
	if w == nil || w.cfg.PTYHost == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	orphans, err := w.cfg.PTYHost.ListOrphanSessions(ctx)
	if err != nil || len(orphans) == 0 {
		return 0
	}
	existing := make(map[string]struct{})
	w.forEachLiveSession(func(_ string, sess *TerminalSession, _ *mygoterm.Terminal) {
		if ref, ok := sess.HostRef(); ok {
			existing[ref.Endpoint.Address+"\x00"+ref.SessionID] = struct{}{}
		}
	})
	reattached := 0
	for _, orph := range orphans {
		key := orph.Ref.Endpoint.Address + "\x00" + orph.Ref.SessionID
		if _, dup := existing[key]; dup {
			continue
		}
		sum := orph.Summary
		var sshCopy *terminal.SSHSpec
		if sum.SSH != nil {
			cp := *sum.SSH
			cp.ExtraArgs = slices.Clone(sum.SSH.ExtraArgs)
			sshCopy = &cp
		}
		spec := terminal.SessionLaunchSpec{
			Host:             terminal.HostTarget(sum.Host),
			WSLDistro:        sum.WSLDistro,
			Shell:            terminal.ShellKind(sum.Shell),
			CWD:              sum.CWD,
			Command:          slices.Clone(sum.Command),
			SSH:              sshCopy,
			ShellIntegration: sum.ShellIntegration,
			Cols:             sum.Cols,
			Rows:             sum.Rows,
			CellWidth:        sum.CellWidth,
			CellHeight:       sum.CellHeight,
			PTYHostAttach: &terminal.PTYHostAttach{
				EndpointKind:    string(orph.Ref.Endpoint.Kind),
				EndpointAddress: orph.Ref.Endpoint.Address,
				SessionID:       orph.Ref.SessionID,
				ProtocolVersion: orph.Ref.ProtocolVersion,
				BinaryHash:      orph.Ref.BinaryHash,
			},
		}
		tab, openErr := w.mgr.OpenTabWithTitle(ctx, spec, sum.Title)
		if openErr != nil {
			continue
		}
		if sess := w.SessionForPane(tab.ActivePaneID); sess != nil {
			if ref, ok := sess.HostRef(); ok && ref.SessionID == orph.Ref.SessionID {
				existing[key] = struct{}{}
				reattached++
				continue
			}
		}
		_ = w.CloseTab(tab.ID)
	}
	return reattached
}

func (w *Workspace) startHostedPTY(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
	hooks terminal.ShellIntegrationHooks,
) (*ptyhost.MirrorConn, ptyhost.AttachResult, error) {
	var cmdArgv []string
	if len(spec.Command) > 0 {
		path, args, err := resolveShellCommand(spec.Command)
		if err != nil {
			return nil, ptyhost.AttachResult{}, err
		}
		cmdArgv = append([]string{path}, args[1:]...)
	}
	dir := resolveForegroundPTYDir(spec.CWD)
	cols, rows := spec.Cols, spec.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	cellW, cellH := spec.CellWidth, spec.CellHeight
	if cellW <= 0 {
		cellW = 8
	}
	if cellH <= 0 {
		cellH = 16
	}
	conptyDLL := spec.ConPTY.DLLPath
	if spec.ConPTY.Mode == terminal.ConPTYModeSystem {
		conptyDLL = "kernel32.dll"
	}
	scrollback := spec.Budget.PerTerminalScrollbackBytes
	if scrollback <= 0 {
		scrollback = w.budget.Config().PerTerminalScrollbackBytes
	}
	mc, res, err := w.cfg.PTYHost.CreateAndAttach(ctx, ptyhost.CreateParams{
		SessionID:        spec.SessionID,
		Command:          cmdArgv,
		CWD:              dir,
		Env:              mergeTerminalEnv(spec.Env),
		Host:             string(spec.Host),
		WSLDistro:        spec.WSLDistro,
		Shell:            string(spec.Shell),
		IsSSH:            spec.SSH != nil,
		SSH:              spec.SSH,
		ShellIntegration: spec.ShellIntegration,
		Cols:             cols,
		Rows:             rows,
		CellWidth:        cellW,
		CellHeight:       cellH,
		ConPTYDLL:        conptyDLL,
		ScrollbackBytes:  scrollback,
	}, hooks)
	if err != nil {
		return nil, ptyhost.AttachResult{}, err
	}
	return mc, res, nil
}

func (w *Workspace) createSession(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
) (terminal.SessionHandle, error) {
	sid := spec.SessionID
	ownerRef := &sessionOwnerRef{}
	ownerRef.ptr.Store(w)
	hooks := terminal.ShellIntegrationHooks{
		OnOSC7: func(ev terminal.OSC7Event) {
			ev.SessionID = sid
			if cur := ownerRef.ptr.Load(); cur != nil {
				cur.mgr.HandleOSC7(sid, ev)
			}
		},
		OnOSC133: func(ev terminal.OSC133Event) {
			ev.SessionID = sid
			if cur := ownerRef.ptr.Load(); cur != nil {
				cur.mgr.HandleOSC133(sid, ev)
			}
		},
		OnTitle: func(title string) {
			if cur := ownerRef.ptr.Load(); cur != nil {
				cur.mgr.HandleTitle(sid, title)
			}
		},
		OnEnv: func(env map[string]string) {
			if cur := ownerRef.ptr.Load(); cur != nil {
				cur.mgr.HandleEnv(sid, env)
			}
		},
		OnComp: func(resp terminal.NativeCompletionResponse) {
			if cur := ownerRef.ptr.Load(); cur != nil {
				cur.HandleNativeCompletion(sid, resp)
			}
		},
	}

	var conn io.ReadWriteCloser
	var job *procutil.Job
	var hosted hostedPTYConn
	var mirrorConn *ptyhost.MirrorConn
	var attachRes ptyhost.AttachResult
	var attached bool

	if w.cfg.ConnFactory == nil && w.cfg.PTYHost != nil && spec.PTYHostAttach != nil {
		ref := hostRefFromAttach(*spec.PTYHostAttach)
		mc, res, err := w.cfg.PTYHost.AttachExistingPixels(
			ctx, ref, spec.Cols, spec.Rows, spec.CellWidth, spec.CellHeight, hooks,
		)
		if err == nil {
			conn = mc
			hosted = mc
			mirrorConn = mc
			attachRes = res
			attached = true
			if res.PromptCount > 0 || res.PromptPhase != "" || res.RunningCmd || res.LastExitCode != nil {
				w.mgr.RestorePanePromptState(
					sid,
					res.PromptCount,
					session.PromptPhase(res.PromptPhase),
					res.RunningCmd,
					res.LastExitCode,
				)
			}
		} else if spec.SSH == nil {
			if spec.Host == terminal.HostWSL ||
				(spec.Host == terminal.HostLocal && spec.ShellIntegration && len(spec.Command) > 1) {
				spec.Command = nil
			}
		}
		spec.PTYHostAttach = nil
	}

	if conn == nil {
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
			if setter, ok := parser.(interface{ SetHostTarget(terminal.HostTarget) }); ok && spec.Host.Valid() {
				setter.SetHostTarget(spec.Host)
			}
		}
		if w.cfg.ConnFactory != nil {
			rawConn, err := w.cfg.ConnFactory(ctx, spec)
			if err != nil {
				return nil, fmt.Errorf("workspace: custom conn factory: %w", err)
			}
			if rawConn == nil {
				return nil, fmt.Errorf("workspace: custom conn factory returned nil")
			}
			conn = wrapConnWithOSC(rawConn, parser, hooks)
		} else if w.cfg.PTYHost != nil && w.cfg.PTYHost.Available() {
			if mc, res, err := w.startHostedPTY(ctx, spec, hooks); err == nil {
				conn = mc
				hosted = mc
				mirrorConn = mc
				attachRes = res
				attached = true
			} else {
				ptyConn, ptyJob, ferr := startForegroundPTY(spec, parser, hooks)
				if ferr != nil {
					return nil, ferr
				}
				conn = ptyConn
				job = ptyJob
			}
		} else {
			ptyConn, ptyJob, err := startForegroundPTY(spec, parser, hooks)
			if err != nil {
				return nil, err
			}
			conn = ptyConn
			job = ptyJob
		}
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

	initCols, initRows, initCellW, initCellH := spec.Cols, spec.Rows, spec.CellWidth, spec.CellHeight
	if attached {
		if attachRes.Cols > 0 {
			initCols = attachRes.Cols
		}
		if attachRes.Rows > 0 {
			initRows = attachRes.Rows
		}
		if attachRes.CellWidth > 0 {
			initCellW = attachRes.CellWidth
		}
		if attachRes.CellHeight > 0 {
			initCellH = attachRes.CellHeight
		}
	}

	copyMode := mygoterm.CopyOnSelectNone
	if prefs.CopyOnSelect {
		copyMode = mygoterm.CopyOnSelectClipboard
	}
	noClipWrite, clipRead := mapClipboardPolicy(prefs.ClipboardPolicy)
	var termPtr atomic.Pointer[mygoterm.Terminal]
	opts := mygoterm.Options{
		Conn:             conn,
		ResizeByConn:     hosted != nil,
		Cols:             initCols,
		Rows:             initRows,
		CellWidth:        initCellW,
		CellHeight:       initCellH,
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
			if cur := ownerRef.ptr.Load(); cur != nil {
				cur.mgr.HandleTitle(sid, title)
			}
		},
		OnExit: func(code int) {
			if cur := ownerRef.ptr.Load(); cur != nil {
				cur.mgr.HandleProcessExit(sid, code)
			}
		},
		OnPaste: func(d transfer.Data) bool {
			if cur := ownerRef.ptr.Load(); cur != nil {
				return cur.handleTerminalPaste(sid, d)
			}
			return false
		},
	}
	if hosted != nil {
		hostedRef := hosted
		opts.OnClear = func(c mygoterm.Clear) bool {
			scrollbackOnly := c == mygoterm.ClearScrollback
			go func() {
				if err := hostedRef.Clear(scrollbackOnly); err != nil {
					if t := termPtr.Load(); t != nil {
						if scrollbackOnly {
							t.ClearScrollback()
						} else {
							t.ClearScreen()
						}
					}
				}
			}()
			return true
		}
	}
	if w.cfg.OnKey != nil {
		opts.OnKey = func(mods ui.Modifiers, key ui.Key) bool {
			if cur := ownerRef.ptr.Load(); cur != nil && cur.cfg.OnKey != nil {
				return cur.cfg.OnKey(sid, mods, key)
			}
			return false
		}
	}
	if w.cfg.OnSearch != nil {
		opts.OnSearch = func(status mygoterm.SearchStatus) {
			if cur := ownerRef.ptr.Load(); cur != nil && cur.cfg.OnSearch != nil {
				cur.cfg.OnSearch(sid, status)
			}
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
	termPtr.Store(term)
	if mirrorConn != nil {
		mirrorConn.SetResizeHandler(func(cols, rows int) {
			term.Resize(cols, rows)
		})
		coreTh := toCoreTheme(tt)
		go func() { _ = mirrorConn.SetTheme(coreTh) }()
	}
	w.createdCount.Add(1)
	var sess *TerminalSession
	if hosted != nil {
		sess = NewHostedTerminalSession(sid, spec, term, hosted)
	} else {
		sess = NewTerminalSession(sid, spec, term, job)
	}
	sess.owner = ownerRef
	return sess, nil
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
	w.FlushPendingUI()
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

// FlushPendingUI drains queued UI callbacks on the UI thread after mount.
func (w *Workspace) FlushPendingUI() {
	if w == nil || w.closed.Load() {
		return
	}
	w.pendingUIMu.Lock()
	queued := w.pendingUI
	w.pendingUI = nil
	w.pendingUIMu.Unlock()
	for _, fn := range queued {
		if w.closed.Load() {
			return
		}
		fn()
	}
}

func (w *Workspace) postUI(fn func()) {
	if fn == nil || w.closed.Load() {
		return
	}
	wrapped := func() {
		if w.closed.Load() {
			return
		}
		fn()
	}
	if w.uiCtx.Post(wrapped) {
		return
	}
	if w.cfg.PostUI != nil {
		if w.cfg.PostUI(wrapped) {
			return
		}
		w.pendingUIMu.Lock()
		if len(w.pendingUI) >= 64 {
			w.pendingUI = append(w.pendingUI[1:], fn)
		} else {
			w.pendingUI = append(w.pendingUI, fn)
		}
		w.pendingUIMu.Unlock()
		return
	}
	if !w.uiCtx.Mounted() {
		fn()
	}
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
