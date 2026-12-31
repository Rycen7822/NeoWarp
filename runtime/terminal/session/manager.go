package session

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

var (
	ErrTabNotFound      = errors.New("session: tab not found")
	ErrUndoStackEmpty   = errors.New("session: undo-close stack is empty")
	ErrNoSessionFactory = errors.New("session: session factory not configured")
)

type PromptPhase string

const (
	PromptPhaseUnknown  PromptPhase = ""
	PromptPhasePrompt   PromptPhase = "prompt"   // OSC 133;A
	PromptPhaseInput    PromptPhase = "input"    // OSC 133;B
	PromptPhaseRunning  PromptPhase = "running"  // OSC 133;C
	PromptPhaseFinished PromptPhase = "finished" // OSC 133;D
)

type PanePromptState struct {
	PaneID        string              `json:"pane_id"`
	SessionID     string              `json:"session_id"`
	Phase         PromptPhase         `json:"phase"`
	PromptCount   int                 `json:"prompt_count"`
	CommandCount  int                 `json:"command_count"`
	FinishedCount int                 `json:"finished_count"`
	Running       bool                `json:"running"`
	LastExitCode  *int                `json:"last_exit_code,omitempty"`
	LastMarker    terminal.OSC133Kind `json:"last_marker,omitempty"`
	LastMarkerAt  time.Time           `json:"last_marker_at,omitempty"`
	CWD           string              `json:"cwd,omitempty"`
	Title         string              `json:"title,omitempty"`
	Dormant       bool                `json:"dormant"`
}

type ChangeKind int

const (
	ChangeStructure ChangeKind = iota // tabs/splits added, removed, or active tab changed
	ChangeFocus                       // active pane changed within the active tab
	ChangeMetadata                    // OSC 7, OSC 133, title, or exit code updated
	ChangeResize                      // split ratio changed
)

// SessionFactory creates a SessionHandle; TabManager never invokes it while holding internal locks.
type SessionFactory func(ctx context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error)

type ManagerOption func(*TabManager)

func WithBudget(b terminal.BudgetTracker) ManagerOption {
	return func(m *TabManager) {
		if b != nil {
			m.budget = b
		}
	}
}

func WithMaxUndo(maxUndo int) ManagerOption {
	return func(m *TabManager) {
		m.undo = NewUndoCloseStack(maxUndo)
	}
}

func WithClock(now func() time.Time) ManagerOption {
	return func(m *TabManager) {
		if now != nil {
			m.now = now
		}
	}
}

func WithChangeListener(fn func(ChangeKind)) ManagerOption {
	return func(m *TabManager) {
		m.onChange = fn
	}
}

func WithEnvSealProvider(fn EnvSealProvider) ManagerOption {
	return func(m *TabManager) {
		m.envSealProvider = fn
	}
}

type paneRecord struct {
	id        string
	sessionID string
	spec      terminal.SessionLaunchSpec
	handle    terminal.SessionHandle
	title     string
	cwd       string
	liveEnv   map[string]string
	promptMu  sync.Mutex
	prompt    PanePromptState
}

type tabRecord struct {
	id        string
	title     string
	explicit  bool
	tree      *SplitTree
	panes     map[string]*paneRecord
	bySession map[string]*paneRecord
	visible   bool
}

// TabManager implements terminal.TabController with dormant lazy materialization,
// scrollback budgeting, bounded undo-close history, split trees, and OSC 133 tracking.
type TabManager struct {
	viewMu       sync.Mutex
	visMu        sync.RWMutex
	mu           sync.RWMutex
	tabs         []*tabRecord
	tabIndex     map[string]*tabRecord
	paneIndex    map[string]*tabRecord
	sessionIndex map[string]*tabRecord
	pending      map[string][]pendingSessionEvent
	activeID     string

	factory            SessionFactory
	budget             terminal.BudgetTracker
	undo               *UndoCloseStack
	undoEnabled        bool
	insertAfterCurrent bool
	now                func() time.Time
	onChange           func(ChangeKind)
	envSealProvider    EnvSealProvider

	idSeq atomic.Uint64
}

type pendingEventKind uint8

const (
	pendingEventOSC133 pendingEventKind = iota
	pendingEventOSC7
	pendingEventTitle
	pendingEventEnv
	pendingEventExit
	pendingEventPromptRestore

	maxPendingSessionEvents = 128
)

type pendingPromptRestore struct {
	promptCount  int
	phase        PromptPhase
	running      bool
	lastExitCode *int
}

type pendingSessionEvent struct {
	kind          pendingEventKind
	osc133        terminal.OSC133Event
	osc7          terminal.OSC7Event
	title         string
	env           map[string]string
	exitCode      int
	promptRestore pendingPromptRestore
}

var _ terminal.TabController = (*TabManager)(nil)

func NewTabManager(factory SessionFactory, opts ...ManagerOption) *TabManager {
	m := &TabManager{
		tabIndex:     make(map[string]*tabRecord),
		paneIndex:    make(map[string]*tabRecord),
		sessionIndex: make(map[string]*tabRecord),
		pending:      make(map[string][]pendingSessionEvent),
		factory:      factory,
		budget:       NewDefaultBudgetManager(),
		undo:         NewUndoCloseStack(DefaultMaxUndo),
		undoEnabled:  true,
		now:          time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	if bm, ok := m.budget.(*BudgetManager); ok {
		bm.EnableExplicitProtection()
	}
	return m
}

func (m *TabManager) Budget() terminal.BudgetTracker {
	return m.budget
}

func (m *TabManager) UndoStack() *UndoCloseStack {
	return m.undo
}

func (m *TabManager) SetChangeListener(fn func(ChangeKind)) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

func (m *TabManager) SetEnvSealProvider(fn EnvSealProvider) {
	m.mu.Lock()
	m.envSealProvider = fn
	m.mu.Unlock()
}

func (m *TabManager) SetNewTabAfterCurrent(afterCurrent bool) {
	m.mu.Lock()
	m.insertAfterCurrent = afterCurrent
	m.mu.Unlock()
}

func (m *TabManager) SetUndoCloseConfig(enabled bool, maxUndo int) {
	m.mu.Lock()
	m.undoEnabled = enabled
	m.mu.Unlock()
	if maxUndo > 0 {
		m.undo.SetMaxSize(maxUndo)
	}
	if !enabled {
		m.undo.Clear()
	}
}

func (m *TabManager) nextID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, m.idSeq.Add(1))
}

func (m *TabManager) notify(kind ChangeKind) {
	m.mu.RLock()
	fn := m.onChange
	m.mu.RUnlock()
	if fn != nil {
		fn(kind)
	}
}

func (m *TabManager) Tabs() []terminal.TabState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]terminal.TabState, len(m.tabs))
	for i, tab := range m.tabs {
		out[i] = snapshotTabLocked(tab)
	}
	return out
}

func (m *TabManager) Tab(tabID string) (terminal.TabState, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	tab, ok := m.tabIndex[tabID]
	if !ok {
		return terminal.TabState{}, false
	}
	return snapshotTabLocked(tab), true
}

func (m *TabManager) ActiveTabID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeID
}

// IsTabDormant reports whether tabID exists with no materialized SessionHandles yet.
func (m *TabManager) IsTabDormant(tabID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	tab, ok := m.tabIndex[tabID]
	return ok && m.isTabDormantLocked(tab)
}

func (m *TabManager) IsTabTitleExplicit(tabID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	tab, ok := m.tabIndex[tabID]
	return ok && tab.explicit
}

func (m *TabManager) SessionHandle(paneID string) (terminal.SessionHandle, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, p := m.findPaneLocked(paneID); p != nil && p.handle != nil {
		return p.handle, true
	}
	return nil, false
}

func (m *TabManager) SessionHandleBySessionID(sessionID string) (terminal.SessionHandle, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if tab := m.sessionIndex[sessionID]; tab != nil {
		if p, ok := tab.bySession[sessionID]; ok && p.handle != nil {
			return p.handle, true
		}
	}
	return nil, false
}

// PaneIDForSession resolves a pane or session ID to its leaf pane ID in O(1).
func (m *TabManager) PaneIDForSession(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, pane := m.findPaneOrSessionLocked(id); pane != nil {
		return pane.id, true
	}
	return "", false
}

func (m *TabManager) IsSessionVisible(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	tab := m.sessionIndex[sessionID]
	return tab != nil && tab.visible
}

func (m *TabManager) PanePrompt(paneID string) (PanePromptState, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, p := m.findPaneLocked(paneID); p != nil {
		return clonePanePromptLocked(p), true
	}
	return PanePromptState{}, false
}

// PaneLiveEnv returns a cloned snapshot of allowlisted OSC 1337 env vars, or nil if unset.
func (m *TabManager) PaneLiveEnv(paneID string) map[string]string {
	if paneID == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, p := m.findPaneLocked(paneID); p != nil {
		return cloneEnvMap(p.liveEnv)
	}
	return nil
}

// PaneLaunchSpec returns a cloned launch spec for paneID with its latest tracked CWD applied.
func (m *TabManager) PaneLaunchSpec(paneID string) (terminal.SessionLaunchSpec, bool) {
	if paneID == "" {
		return terminal.SessionLaunchSpec{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, p := m.findPaneLocked(paneID); p != nil {
		spec := p.spec.Clone()
		if p.cwd != "" {
			spec.CWD = p.cwd
		}
		return spec, true
	}
	return terminal.SessionLaunchSpec{}, false
}

// OpenTab creates and activates a tab, hiding prior sessions, reserving budget, and materializing.
func (m *TabManager) OpenTab(ctx context.Context, spec terminal.SessionLaunchSpec) (terminal.TabState, error) {
	return m.OpenTabWithTitle(ctx, spec, "")
}

func (m *TabManager) OpenTabWithTitle(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
	title string,
) (terminal.TabState, error) {
	return m.openTab(ctx, spec, title, strings.TrimSpace(title) != "")
}

func (m *TabManager) openTab(
	ctx context.Context,
	spec terminal.SessionLaunchSpec,
	title string,
	explicit bool,
) (terminal.TabState, error) {
	norm := m.normalizeSpec(spec)
	tabID := m.nextID("tab")
	paneID := m.nextID("pane")
	m.beginPendingSession(norm.SessionID)
	defer m.discardPendingSession(norm.SessionID)
	m.setSessionProtected(norm.SessionID, true)

	handle, grantedSpec, err := m.materializeSession(ctx, tabID, paneID, norm)
	if err != nil {
		m.setSessionProtected(norm.SessionID, false)
		return terminal.TabState{}, err
	}

	tab := newTabRecord(tabID, paneID, grantedSpec, title, explicit, handle)

	m.visMu.Lock()
	m.mu.Lock()
	inserted := false
	if m.insertAfterCurrent && m.activeID != "" {
		for i, cur := range m.tabs {
			if cur.id == m.activeID {
				pos := i + 1
				m.tabs = append(m.tabs, nil)
				copy(m.tabs[pos+1:], m.tabs[pos:])
				m.tabs[pos] = tab
				inserted = true
				break
			}
		}
	}
	if !inserted {
		m.tabs = append(m.tabs, tab)
	}
	m.tabIndex[tabID] = tab
	m.indexTabLocked(tab)
	m.activateTabLocked(tab)
	m.drainPendingLocked(grantedSpec.SessionID, tab, tab.panes[paneID])
	newPair := makePaneHandlePair(tab.panes[paneID])
	snap := snapshotTabLocked(tab)
	m.mu.Unlock()
	m.visMu.Unlock()

	m.syncViewState()
	m.touchHandles([]paneHandlePair{newPair}, paneID)
	m.syncHandleScrollback(grantedSpec.SessionID, handle)
	m.notify(ChangeStructure)
	return snap, nil
}

// OpenBackgroundTab adds a dormant tab without budget or SessionFactory until first SelectTab.
func (m *TabManager) OpenBackgroundTab(spec terminal.SessionLaunchSpec, title string) (terminal.TabState, error) {
	return m.OpenBackgroundTabWithExplicit(spec, title, strings.TrimSpace(title) != "")
}

func (m *TabManager) OpenBackgroundTabWithExplicit(
	spec terminal.SessionLaunchSpec,
	title string,
	explicit bool,
) (terminal.TabState, error) {
	norm := m.normalizeSpec(spec)
	tabID := m.nextID("tab")
	paneID := m.nextID("pane")
	tab := newTabRecord(tabID, paneID, norm, title, explicit, nil)
	tab.visible = false

	m.mu.Lock()
	m.tabs = append(m.tabs, tab)
	m.tabIndex[tabID] = tab
	m.indexTabLocked(tab)
	snap := snapshotTabLocked(tab)
	m.mu.Unlock()

	m.notify(ChangeStructure)
	return snap, nil
}

// RestoreTabs registers persisted tabs in dormant state without budget or SessionFactory.
// Call SelectTab or RestoreAndActivate to materialize only the active tab.
func (m *TabManager) RestoreTabs(layouts []config.TabLayout) ([]terminal.TabState, error) {
	if len(layouts) == 0 {
		return nil, nil
	}
	prepared := make([]*tabRecord, 0, len(layouts))
	for _, layout := range layouts {
		raw := SpecFromTabLayout(layout)
		explicitScrollback := raw.Budget.PerTerminalScrollbackBytes
		spec := m.normalizeSpec(raw)
		if explicitScrollback <= 0 {
			spec.Budget.PerTerminalScrollbackBytes = 0
		}
		tabID := m.nextID("tab")
		paneID := m.nextID("pane")
		tab := newTabRecord(tabID, paneID, spec, layout.Title, false, nil)
		tab.visible = false
		prepared = append(prepared, tab)
	}
	out := make([]terminal.TabState, 0, len(prepared))
	m.mu.Lock()
	for _, tab := range prepared {
		m.tabs = append(m.tabs, tab)
		m.tabIndex[tab.id] = tab
		m.indexTabLocked(tab)
		out = append(out, snapshotTabLocked(tab))
	}
	m.mu.Unlock()
	m.notify(ChangeStructure)
	return out, nil
}

// RestoreAndActivate restores dormant tabs and materializes only activeIdx (clamped).
func (m *TabManager) RestoreAndActivate(
	ctx context.Context,
	layouts []config.TabLayout,
	activeIdx int,
) ([]terminal.TabState, error) {
	restored, err := m.RestoreTabs(layouts)
	if err != nil || len(restored) == 0 {
		return restored, err
	}
	if activeIdx < 0 || activeIdx >= len(restored) {
		activeIdx = 0
	}
	if err := m.SelectTabContext(ctx, restored[activeIdx].ID); err != nil {
		return m.Tabs(), err
	}
	return m.Tabs(), nil
}

// ExportLayout serializes all open tabs (including dormant ones) for JSON layout persistence.
func (m *TabManager) ExportLayout() []config.TabLayout {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]config.TabLayout, 0, len(m.tabs))
	for _, tab := range m.tabs {
		out = append(out, tab.tree.ToTabLayout(func(paneID string) TabMetadata {
			p := tab.panes[paneID]
			if p == nil {
				return TabMetadata{Title: tab.title}
			}
			title := tab.title
			if title == "" {
				title = p.title
			}
			cwd := p.cwd
			if cwd == "" {
				cwd = p.spec.CWD
			}
			return TabMetadata{
				Title:     title,
				Host:      p.spec.Host,
				WSLDistro: p.spec.WSLDistro,
				Shell:     p.spec.Shell,
				CWD:       cwd,
			}
		}))
	}
	return out
}

// SelectTab switches to tabID, detaching prior sessions and lazily materializing if dormant.
func (m *TabManager) SelectTab(tabID string) error {
	return m.SelectTabContext(context.Background(), tabID)
}

func (m *TabManager) SelectTabContext(ctx context.Context, tabID string) error {
	return m.materializeTabPanes(ctx, tabID, true)
}

func (m *TabManager) MaterializeBackgroundTabContext(ctx context.Context, tabID string) error {
	return m.materializeTabPanes(ctx, tabID, false)
}

func (m *TabManager) materializeTabPanes(ctx context.Context, tabID string, activate bool) error {
	type pendingPane struct {
		paneID string
		spec   terminal.SessionLaunchSpec
	}
	type createdPane struct {
		paneID string
		spec   terminal.SessionLaunchSpec
		handle terminal.SessionHandle
	}
	releaseCreated := func(items []createdPane) {
		if len(items) == 0 {
			return
		}
		pairs := make([]paneHandlePair, 0, len(items))
		for _, c := range items {
			m.setSessionProtected(c.spec.SessionID, false)
			m.discardPendingSession(c.spec.SessionID)
			pairs = append(pairs, paneHandlePair{
				paneID:    c.paneID,
				sessionID: c.spec.SessionID,
				handle:    c.handle,
			})
		}
		_ = m.closePaneHandles(pairs)
		m.restoreActiveTabBudget()
	}

	var mounted []createdPane
	for {
		m.visMu.Lock()
		m.mu.Lock()
		target, ok := m.tabIndex[tabID]
		if !ok {
			m.mu.Unlock()
			m.visMu.Unlock()
			return fmt.Errorf("%w: %q", ErrTabNotFound, tabID)
		}
		var dormant []pendingPane
		for _, leaf := range target.tree.Leaves() {
			if p := target.panes[leaf.ID]; p != nil && p.handle == nil {
				spec := p.spec.Clone()
				spec.SessionID = m.nextID("sess")
				dormant = append(dormant, pendingPane{
					paneID: p.id,
					spec:   spec,
				})
			}
		}

		if len(dormant) == 0 {
			if !activate {
				changed := len(mounted) > 0
				m.mu.Unlock()
				m.visMu.Unlock()
				for _, c := range mounted {
					m.syncHandleScrollback(c.spec.SessionID, c.handle)
				}
				if changed {
					m.notify(ChangeStructure)
				}
				return nil
			}
			prevTab, activePaneID, handles := m.activateTabLocked(target)
			changed := prevTab != target || len(mounted) > 0
			m.mu.Unlock()
			m.visMu.Unlock()

			m.syncViewState()
			m.touchHandles(handles, activePaneID)
			for _, c := range mounted {
				m.syncHandleScrollback(c.spec.SessionID, c.handle)
			}
			if changed {
				m.notify(ChangeStructure)
			}
			return nil
		}
		m.mu.Unlock()
		m.visMu.Unlock()

		created := make([]createdPane, 0, len(dormant))
		var firstErr error
		if len(dormant) == 1 {
			item := dormant[0]
			m.beginPendingSession(item.spec.SessionID)
			m.setSessionProtected(item.spec.SessionID, true)
			handle, grantedSpec, err := m.materializeSession(ctx, tabID, item.paneID, item.spec)
			if err != nil {
				m.setSessionProtected(item.spec.SessionID, false)
				m.discardPendingSession(item.spec.SessionID)
				firstErr = err
			} else {
				created = append(created, createdPane{
					paneID: item.paneID,
					spec:   grantedSpec,
					handle: handle,
				})
			}
		} else {
			type matResult struct {
				pane createdPane
				ok   bool
				err  error
			}
			results := make([]matResult, len(dormant))
			var wg sync.WaitGroup
			for i, item := range dormant {
				m.beginPendingSession(item.spec.SessionID)
				m.setSessionProtected(item.spec.SessionID, true)
				wg.Add(1)
				go func(idx int, it pendingPane) {
					defer wg.Done()
					handle, grantedSpec, err := m.materializeSession(ctx, tabID, it.paneID, it.spec)
					if err != nil {
						m.setSessionProtected(it.spec.SessionID, false)
						m.discardPendingSession(it.spec.SessionID)
						results[idx] = matResult{err: err}
						return
					}
					results[idx] = matResult{
						pane: createdPane{paneID: it.paneID, spec: grantedSpec, handle: handle},
						ok:   true,
					}
				}(i, item)
			}
			wg.Wait()
			for _, r := range results {
				if r.ok {
					created = append(created, r.pane)
				} else if firstErr == nil && r.err != nil {
					firstErr = r.err
				}
			}
		}
		if firstErr != nil {
			releaseCreated(created)
			if len(mounted) > 0 {
				m.visMu.Lock()
				m.mu.Lock()
				if t := m.tabIndex[tabID]; t != nil && !t.visible {
					m.setTabProtectedLocked(t, false)
				}
				m.mu.Unlock()
				m.visMu.Unlock()
				for _, c := range mounted {
					m.syncHandleScrollback(c.spec.SessionID, c.handle)
				}
			}
			return firstErr
		}

		var orphaned []createdPane
		var stillDormant bool
		var activePaneID string
		var toShow []paneHandlePair

		m.visMu.Lock()
		m.mu.Lock()
		target, ok = m.tabIndex[tabID]
		if !ok {
			m.mu.Unlock()
			m.visMu.Unlock()
			releaseCreated(created)
			return fmt.Errorf("%w: %q", ErrTabNotFound, tabID)
		}
		for _, c := range created {
			p, exists := target.panes[c.paneID]
			if !exists || p.handle != nil {
				orphaned = append(orphaned, c)
				continue
			}
			p.spec = c.spec
			if p.sessionID != "" && p.sessionID != c.spec.SessionID {
				delete(target.bySession, p.sessionID)
				delete(m.sessionIndex, p.sessionID)
			}
			p.sessionID = c.spec.SessionID
			p.handle = c.handle
			target.tree.SetLeafSessionID(p.id, c.spec.SessionID)
			p.promptMu.Lock()
			p.prompt.SessionID = c.spec.SessionID
			p.prompt.Dormant = false
			p.promptMu.Unlock()
			target.bySession[c.spec.SessionID] = p
			m.sessionIndex[c.spec.SessionID] = target
			m.drainPendingLocked(c.spec.SessionID, target, p)
			mounted = append(mounted, c)
		}
		for _, leaf := range target.tree.Leaves() {
			if p := target.panes[leaf.ID]; p != nil && p.handle == nil {
				stillDormant = true
				break
			}
		}
		if stillDormant {
			if !target.visible {
				m.setTabProtectedLocked(target, false)
			}
			m.mu.Unlock()
			m.visMu.Unlock()
			releaseCreated(orphaned)
			continue
		}
		if !activate {
			if !target.visible {
				m.setTabProtectedLocked(target, false)
			}
			m.mu.Unlock()
			m.visMu.Unlock()

			releaseCreated(orphaned)
			for _, c := range mounted {
				m.syncHandleScrollback(c.spec.SessionID, c.handle)
			}
			if len(mounted) > 0 {
				m.notify(ChangeStructure)
			}
			return nil
		}
		_, activePaneID, toShow = m.activateTabLocked(target)
		m.mu.Unlock()
		m.visMu.Unlock()

		releaseCreated(orphaned)
		m.syncViewState()
		m.touchHandles(toShow, activePaneID)
		for _, c := range mounted {
			m.syncHandleScrollback(c.spec.SessionID, c.handle)
		}
		m.notify(ChangeStructure)
		return nil
	}
}

// CloseTab records undo-close state, closes materialized sessions, releases scrollback budget,
// and selects an adjacent tab when closing the active tab.
func (m *TabManager) CloseTab(tabID string) error {
	var toClose []paneHandlePair
	var nextActiveID string
	var closedRecord terminal.ClosedTabRecord
	var closedExplicit bool

	m.visMu.Lock()
	m.mu.Lock()
	tab, ok := m.tabIndex[tabID]
	if !ok {
		m.mu.Unlock()
		m.visMu.Unlock()
		return fmt.Errorf("%w: %q", ErrTabNotFound, tabID)
	}

	idx := -1
	for i, cur := range m.tabs {
		if cur.id == tabID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		m.visMu.Unlock()
		return fmt.Errorf("%w: %q", ErrTabNotFound, tabID)
	}

	closedRecord = buildClosedTabRecordLocked(tab, m.now())
	closedExplicit = tab.explicit
	toClose = collectPaneHandlesLocked(tab)
	tab.visible = false
	m.setTabProtectedLocked(tab, false)

	delete(m.tabIndex, tabID)
	m.unindexTabLocked(tab)
	m.tabs = append(m.tabs[:idx], m.tabs[idx+1:]...)

	wasActive := m.activeID == tabID
	nextIdx := idx
	if wasActive {
		m.activeID = ""
		if len(m.tabs) > 0 {
			if nextIdx >= len(m.tabs) {
				nextIdx = len(m.tabs) - 1
			}
			nextActiveID = m.tabs[nextIdx].id
		}
	}
	recordUndo := m.undoEnabled
	m.mu.Unlock()
	m.visMu.Unlock()

	if recordUndo {
		m.undo.pushWithExplicit(closedRecord, closedExplicit)
	}

	closeErr := m.closePaneHandles(toClose)

	if wasActive {
		for nextActiveID != "" {
			err := m.SelectTab(nextActiveID)
			if err == nil {
				return closeErr
			}
			if !errors.Is(err, ErrTabNotFound) {
				if closeErr == nil {
					closeErr = err
				}
				break
			}
			m.mu.RLock()
			if m.activeID != "" || len(m.tabs) == 0 {
				m.mu.RUnlock()
				break
			}
			pick := nextIdx
			if pick >= len(m.tabs) {
				pick = len(m.tabs) - 1
			}
			nextActiveID = m.tabs[pick].id
			m.mu.RUnlock()
		}
		m.syncViewState()
		m.notify(ChangeStructure)
		return closeErr
	}

	m.notify(ChangeStructure)
	return closeErr
}

// ExtractedTab holds a live tab detached from one TabManager for adoption by another.
type ExtractedTab struct {
	tab *tabRecord
}

// TabID returns the extracted tab's identifier.
func (e *ExtractedTab) TabID() string {
	if e == nil || e.tab == nil {
		return ""
	}
	return e.tab.id
}

// ExtractTab detaches tabID without closing sessions or releasing scrollback budgets.
func (m *TabManager) ExtractTab(tabID string) (*ExtractedTab, error) {
	var toDetach []paneHandlePair
	var nextActiveID string
	var nextIdx int
	var extracted *tabRecord

	m.visMu.Lock()
	m.mu.Lock()
	tab, ok := m.tabIndex[tabID]
	if !ok {
		m.mu.Unlock()
		m.visMu.Unlock()
		return nil, fmt.Errorf("%w: %q", ErrTabNotFound, tabID)
	}
	idx := -1
	for i, cur := range m.tabs {
		if cur.id == tabID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		m.visMu.Unlock()
		return nil, fmt.Errorf("%w: %q", ErrTabNotFound, tabID)
	}

	toDetach = collectPaneHandlesLocked(tab)
	tab.visible = false
	m.setTabProtectedLocked(tab, false)
	delete(m.tabIndex, tabID)
	m.unindexTabLocked(tab)
	m.tabs = append(m.tabs[:idx], m.tabs[idx+1:]...)
	extracted = tab

	wasActive := m.activeID == tabID
	nextIdx = idx
	if wasActive {
		m.activeID = ""
		if len(m.tabs) > 0 {
			if nextIdx >= len(m.tabs) {
				nextIdx = len(m.tabs) - 1
			}
			nextActiveID = m.tabs[nextIdx].id
		}
	}
	m.mu.Unlock()
	m.visMu.Unlock()

	for _, pair := range toDetach {
		if pair.handle != nil {
			pair.handle.SetFocused(false)
			pair.handle.SetVisible(false)
		}
	}

	if wasActive {
		for nextActiveID != "" {
			err := m.SelectTab(nextActiveID)
			if err == nil {
				return &ExtractedTab{tab: extracted}, nil
			}
			if !errors.Is(err, ErrTabNotFound) {
				break
			}
			m.mu.RLock()
			if m.activeID != "" || len(m.tabs) == 0 {
				m.mu.RUnlock()
				break
			}
			pick := nextIdx
			if pick >= len(m.tabs) {
				pick = len(m.tabs) - 1
			}
			nextActiveID = m.tabs[pick].id
			m.mu.RUnlock()
		}
		m.syncViewState()
	}

	m.notify(ChangeStructure)
	return &ExtractedTab{tab: extracted}, nil
}

// AdoptTab inserts an extracted live tab into m and optionally activates it.
func (m *TabManager) AdoptTab(ext *ExtractedTab, activate bool) (terminal.TabState, error) {
	if ext == nil || ext.tab == nil {
		return terminal.TabState{}, ErrTabNotFound
	}
	tab := ext.tab
	ext.tab = nil

	var toTouch []paneHandlePair
	var activePaneID string

	m.visMu.Lock()
	m.mu.Lock()
	for _, exists := m.tabIndex[tab.id]; exists; _, exists = m.tabIndex[tab.id] {
		tab.id = m.nextID("tab")
	}
	m.tabs = append(m.tabs, tab)
	m.tabIndex[tab.id] = tab
	m.indexTabLocked(tab)

	shouldActivate := activate || m.activeID == ""
	if shouldActivate {
		_, activePaneID, toTouch = m.activateTabLocked(tab)
	} else {
		tab.visible = false
		m.setTabProtectedLocked(tab, false)
	}
	snap := snapshotTabLocked(tab)
	m.mu.Unlock()
	m.visMu.Unlock()

	if len(toTouch) > 0 {
		m.touchHandles(toTouch, activePaneID)
	}
	m.syncViewState()
	m.notify(ChangeStructure)
	return snap, nil
}

// UndoCloseTab pops and reopens the most recently closed tab in its prior host and CWD.
// If reopening fails (e.g. budget exceeded), the record is restored to the stack.
func (m *TabManager) UndoCloseTab(ctx context.Context) (terminal.TabState, error) {
	m.mu.RLock()
	enabled := m.undoEnabled
	m.mu.RUnlock()
	if !enabled {
		return terminal.TabState{}, ErrUndoStackEmpty
	}
	rec, explicitTitle, ok := m.undo.popWithExplicit()
	if !ok {
		return terminal.TabState{}, ErrUndoStackEmpty
	}
	spec := rec.Spec.Clone()
	spec.SessionID = ""
	tab, err := m.openTab(ctx, spec, rec.Title, explicitTitle)
	if err != nil {
		m.undo.pushWithExplicit(rec, explicitTitle)
		return terminal.TabState{}, err
	}
	return tab, nil
}

// SplitPane splits leaf paneID along dir, inheriting unset host/distro/shell/CWD defaults.
// Active tabs materialize immediately; dormant tabs split lazily without SessionFactory.
func (m *TabManager) SplitPane(
	ctx context.Context,
	paneID string,
	dir terminal.SplitDirection,
	spec terminal.SessionLaunchSpec,
) (terminal.TabState, error) {
	if !validSplitDirection(dir) {
		return terminal.TabState{}, fmt.Errorf("%w: %q", ErrInvalidSplitDirection, dir)
	}

	var handle terminal.SessionHandle
	var grantedSpec terminal.SessionLaunchSpec
	var materialized bool
	var newPaneID string
	releaseHandle := func() {
		if handle == nil {
			return
		}
		m.setSessionProtected(grantedSpec.SessionID, false)
		m.discardPendingSession(grantedSpec.SessionID)
		_ = m.closePaneHandles([]paneHandlePair{{sessionID: grantedSpec.SessionID, handle: handle}})
	}

	for {
		m.mu.RLock()
		tab, target := m.findPaneLocked(paneID)
		if tab == nil || target == nil {
			m.mu.RUnlock()
			releaseHandle()
			return terminal.TabState{}, fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
		}
		tabID := tab.id
		tabWasVisible := tab.visible
		needsMaterialize := tab.visible || target.handle != nil
		inherited := inheritLaunchSpec(spec, target)
		m.mu.RUnlock()

		if newPaneID == "" {
			newPaneID = m.nextID("pane")
		}
		if needsMaterialize && !materialized {
			norm := m.normalizeSpec(inherited)
			m.beginPendingSession(norm.SessionID)
			if tabWasVisible {
				m.setSessionProtected(norm.SessionID, true)
			}
			h, gSpec, err := m.materializeSession(ctx, tabID, newPaneID, norm)
			if err != nil {
				m.setSessionProtected(norm.SessionID, false)
				m.discardPendingSession(norm.SessionID)
				return terminal.TabState{}, err
			}
			handle = h
			grantedSpec = gSpec
			materialized = true
		} else if !materialized {
			grantedSpec = m.normalizeSpec(inherited)
		}

		splitID := m.nextID("split")

		m.visMu.Lock()
		m.mu.Lock()
		tab, target = m.findPaneLocked(paneID)
		if tab == nil || tab.id != tabID || target == nil {
			m.mu.Unlock()
			m.visMu.Unlock()
			releaseHandle()
			return terminal.TabState{}, fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
		}
		if handle == nil && (tab.visible || target.handle != nil) {
			m.mu.Unlock()
			m.visMu.Unlock()
			continue
		}
		if err := tab.tree.Split(paneID, dir, splitID, newPaneID, grantedSpec.SessionID, DefaultSplitRatio); err != nil {
			m.mu.Unlock()
			m.visMu.Unlock()
			releaseHandle()
			return terminal.TabState{}, err
		}
		newPane := newPaneRecord(newPaneID, grantedSpec, handle)
		tab.panes[newPaneID] = newPane
		tab.bySession[grantedSpec.SessionID] = newPane
		m.paneIndex[newPaneID] = tab
		m.sessionIndex[grantedSpec.SessionID] = tab
		if handle != nil {
			m.drainPendingLocked(grantedSpec.SessionID, tab, newPane)
			m.setSessionProtected(grantedSpec.SessionID, tab.visible)
		}
		tabVisible := tab.visible
		newPair := makePaneHandlePair(newPane)
		snap := snapshotTabLocked(tab)
		m.mu.Unlock()
		m.visMu.Unlock()

		m.syncViewState()
		if handle != nil {
			if tabVisible {
				m.touchHandles([]paneHandlePair{newPair}, newPaneID)
			} else {
				m.restoreActiveTabBudget()
			}
			m.syncHandleScrollback(grantedSpec.SessionID, handle)
		}
		m.notify(ChangeStructure)
		return snap, nil
	}
}

// FocusPane focuses leaf paneID, selecting its owning tab if inactive.
func (m *TabManager) FocusPane(paneID string) error {
	m.mu.RLock()
	tab, target := m.findPaneLocked(paneID)
	if tab == nil || target == nil {
		m.mu.RUnlock()
		return fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
	}
	tabID := tab.id
	needsTabSwitch := m.activeID != tabID || m.isTabDormantLocked(tab)
	m.mu.RUnlock()

	if needsTabSwitch {
		m.mu.Lock()
		if t := m.tabIndex[tabID]; t != nil {
			_ = t.tree.Focus(paneID)
		}
		m.mu.Unlock()
		return m.SelectTab(tabID)
	}

	var nextPair paneHandlePair
	hasHandle := false
	m.mu.Lock()
	tab = m.tabIndex[tabID]
	if tab == nil {
		m.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrTabNotFound, tabID)
	}
	oldPaneID := tab.tree.ActivePaneID()
	changed := oldPaneID != paneID
	if changed {
		if err := tab.tree.Focus(paneID); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	if cur := tab.panes[paneID]; cur != nil && cur.handle != nil {
		nextPair = makePaneHandlePair(cur)
		hasHandle = true
	}
	stillActiveVisible := m.activeID == tabID && tab.visible && !m.isTabDormantLocked(tab)
	m.mu.Unlock()

	if !stillActiveVisible {
		return m.SelectTab(tabID)
	}
	m.syncViewState()
	if hasHandle {
		m.touchHandles([]paneHandlePair{nextPair}, paneID)
	}
	if changed {
		m.notify(ChangeFocus)
	}
	return nil
}

func (m *TabManager) FocusDirection(dir FocusDirection) (string, error) {
	m.mu.RLock()
	tab := m.tabIndex[m.activeID]
	if tab == nil {
		m.mu.RUnlock()
		return "", ErrTabNotFound
	}
	curPaneID := tab.tree.ActivePaneID()
	nextPaneID, ok := tab.tree.Neighbor(curPaneID, dir)
	m.mu.RUnlock()
	if !ok || nextPaneID == curPaneID {
		return curPaneID, nil
	}
	if err := m.FocusPane(nextPaneID); err != nil {
		return "", err
	}
	return nextPaneID, nil
}

// ResizeSplit updates internal split nodeID's ratio, clamped to [0.1, 0.9].
func (m *TabManager) ResizeSplit(nodeID string, ratio float32) error {
	m.mu.Lock()
	found := false
	for _, tab := range m.tabs {
		err := tab.tree.Resize(nodeID, ratio)
		if errors.Is(err, ErrSplitNodeNotFound) || errors.Is(err, ErrEmptySplitTree) {
			continue
		}
		if err != nil {
			m.mu.Unlock()
			return err
		}
		found = true
		break
	}
	m.mu.Unlock()
	if !found {
		return fmt.Errorf("%w: %q", ErrSplitNodeNotFound, nodeID)
	}
	m.notify(ChangeResize)
	return nil
}

func (m *TabManager) SwapPaneSibling(paneID string) (string, float32, error) {
	m.mu.Lock()
	tab, target := m.findPaneLocked(paneID)
	if tab == nil || target == nil {
		m.mu.Unlock()
		return "", 0, fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
	}
	nodeID, ratio, err := tab.tree.SwapSibling(paneID)
	m.mu.Unlock()
	if err != nil {
		return "", 0, err
	}
	if nodeID != "" {
		m.notify(ChangeStructure)
	}
	return nodeID, ratio, nil
}

// ClosePane closes leaf paneID and promotes its sibling, delegating to CloseTab if last.
func (m *TabManager) ClosePane(paneID string) error {
	m.visMu.Lock()
	m.mu.Lock()
	tab, target := m.findPaneLocked(paneID)
	if tab == nil || target == nil {
		m.mu.Unlock()
		m.visMu.Unlock()
		return fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
	}
	if tab.tree.LeafCount() <= 1 {
		tabID := tab.id
		m.mu.Unlock()
		m.visMu.Unlock()
		return m.CloseTab(tabID)
	}

	closedHandle := target.handle
	closedSessionID := target.sessionID
	if _, _, _, err := tab.tree.Close(paneID); err != nil {
		m.mu.Unlock()
		m.visMu.Unlock()
		return err
	}
	delete(tab.panes, paneID)
	delete(tab.bySession, closedSessionID)
	delete(m.paneIndex, paneID)
	delete(m.sessionIndex, closedSessionID)
	m.setSessionProtected(closedSessionID, false)

	var activePaneID string
	var visibleHandles []paneHandlePair
	if tab.visible {
		activePaneID = tab.tree.ActivePaneID()
		visibleHandles = collectPaneHandlesLocked(tab)
	}
	m.mu.Unlock()
	m.visMu.Unlock()

	var closeErr error
	if closedHandle != nil {
		closeErr = m.closePaneHandles([]paneHandlePair{{sessionID: closedSessionID, handle: closedHandle}})
	}
	m.syncViewState()
	if len(visibleHandles) > 0 {
		m.touchHandles(visibleHandles, activePaneID)
	}
	m.notify(ChangeStructure)
	return closeErr
}

// HandleOSC133 updates prompt-boundary and exit-code state for paneOrSessionID.
// Returns true if updated or buffered while the session is still materializing.
func (m *TabManager) HandleOSC133(paneOrSessionID string, ev terminal.OSC133Event) bool {
	if paneOrSessionID == "" {
		paneOrSessionID = ev.SessionID
	}
	return m.dispatchPromptEvent(paneOrSessionID, pendingSessionEvent{
		kind:   pendingEventOSC133,
		osc133: ev,
	})
}

// HandleOSC7 updates tracked CWD so splits and undo-close inherit the latest directory.
func (m *TabManager) HandleOSC7(paneOrSessionID string, ev terminal.OSC7Event) bool {
	if paneOrSessionID == "" {
		paneOrSessionID = ev.SessionID
	}
	if ev.Path == "" {
		return false
	}
	return m.dispatchTabEvent(paneOrSessionID, pendingSessionEvent{
		kind: pendingEventOSC7,
		osc7: ev,
	})
}

// HandleTitle updates a pane's OSC 0/2 title and the owning tab title unless explicitly locked.
func (m *TabManager) HandleTitle(paneOrSessionID, title string) bool {
	return m.dispatchTabEvent(paneOrSessionID, pendingSessionEvent{
		kind:  pendingEventTitle,
		title: title,
	})
}

// HandleEnv updates captured allowlisted OSC 1337 env vars; nil/empty clears them.
func (m *TabManager) HandleEnv(paneOrSessionID string, env map[string]string) bool {
	return m.dispatchTabEvent(paneOrSessionID, pendingSessionEvent{
		kind: pendingEventEnv,
		env:  cloneEnvMap(env),
	})
}

func (m *TabManager) SetTabActivePane(tabID, paneID string) bool {
	if tabID == "" || paneID == "" {
		return false
	}
	m.mu.Lock()
	tab := m.tabIndex[tabID]
	ok := tab != nil && tab.tree.Focus(paneID) == nil
	m.mu.Unlock()
	return ok
}

func (m *TabManager) RestorePanePromptState(
	paneOrSessionID string,
	promptCount int,
	phase PromptPhase,
	running bool,
	lastExitCode *int,
) bool {
	var codeCopy *int
	if lastExitCode != nil {
		c := *lastExitCode
		codeCopy = &c
	}
	return m.dispatchPromptEvent(paneOrSessionID, pendingSessionEvent{
		kind: pendingEventPromptRestore,
		promptRestore: pendingPromptRestore{
			promptCount:  promptCount,
			phase:        phase,
			running:      running,
			lastExitCode: codeCopy,
		},
	})
}

func (m *TabManager) HandleProcessExit(paneOrSessionID string, exitCode int) bool {
	return m.dispatchPromptEvent(paneOrSessionID, pendingSessionEvent{
		kind:     pendingEventExit,
		exitCode: exitCode,
	})
}

func (m *TabManager) dispatchPromptEvent(paneOrSessionID string, ev pendingSessionEvent) bool {
	if paneOrSessionID == "" {
		return false
	}
	apply := func(pane *paneRecord) {
		switch ev.kind {
		case pendingEventOSC133:
			m.applyOSC133Locked(pane, ev.osc133)
		case pendingEventPromptRestore:
			m.applyPromptRestoreLocked(pane, ev.promptRestore)
		default:
			m.applyProcessExitLocked(pane, ev.exitCode)
		}
	}

	m.mu.RLock()
	_, pane := m.findPaneOrSessionLocked(paneOrSessionID)
	if pane != nil {
		apply(pane)
		m.mu.RUnlock()
		m.notify(ChangeMetadata)
		return true
	}
	m.mu.RUnlock()

	m.mu.Lock()
	tab, pane := m.findPaneOrSessionLocked(paneOrSessionID)
	if tab == nil || pane == nil {
		if ev.kind == pendingEventOSC133 {
			ev.osc133 = cloneOSC133Event(ev.osc133)
		}
		buffered := m.bufferPendingLocked(paneOrSessionID, ev)
		m.mu.Unlock()
		return buffered
	}
	apply(pane)
	m.mu.Unlock()
	m.notify(ChangeMetadata)
	return true
}

func (m *TabManager) dispatchTabEvent(paneOrSessionID string, ev pendingSessionEvent) bool {
	if paneOrSessionID == "" {
		return false
	}
	m.mu.Lock()
	tab, pane := m.findPaneOrSessionLocked(paneOrSessionID)
	if tab == nil || pane == nil {
		buffered := m.bufferPendingLocked(paneOrSessionID, ev)
		m.mu.Unlock()
		return buffered
	}
	var changed bool
	switch ev.kind {
	case pendingEventOSC7:
		changed = m.applyOSC7Locked(tab, pane, ev.osc7)
	case pendingEventEnv:
		changed = m.applyEnvLocked(pane, ev.env)
	default:
		changed = m.applyTitleLocked(tab, pane, ev.title)
	}
	m.mu.Unlock()
	if changed {
		m.notify(ChangeMetadata)
	}
	return true
}

func (m *TabManager) beginPendingSession(sessionID string) {
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	m.pending[sessionID] = nil
	m.mu.Unlock()
}

func (m *TabManager) discardPendingSession(sessionID string) {
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	delete(m.pending, sessionID)
	m.mu.Unlock()
}

func (m *TabManager) bufferPendingLocked(sessionID string, ev pendingSessionEvent) bool {
	buf, ok := m.pending[sessionID]
	if !ok {
		return false
	}
	if len(buf) >= maxPendingSessionEvents {
		copy(buf, buf[1:])
		buf[len(buf)-1] = ev
	} else {
		buf = append(buf, ev)
	}
	m.pending[sessionID] = buf
	return true
}

func (m *TabManager) drainPendingLocked(sessionID string, tab *tabRecord, pane *paneRecord) {
	events, ok := m.pending[sessionID]
	if !ok {
		return
	}
	delete(m.pending, sessionID)
	if tab == nil || pane == nil {
		return
	}
	for _, ev := range events {
		switch ev.kind {
		case pendingEventOSC133:
			m.applyOSC133Locked(pane, ev.osc133)
		case pendingEventOSC7:
			m.applyOSC7Locked(tab, pane, ev.osc7)
		case pendingEventTitle:
			m.applyTitleLocked(tab, pane, ev.title)
		case pendingEventEnv:
			m.applyEnvLocked(pane, ev.env)
		case pendingEventExit:
			m.applyProcessExitLocked(pane, ev.exitCode)
		case pendingEventPromptRestore:
			m.applyPromptRestoreLocked(pane, ev.promptRestore)
		}
	}
}

func (m *TabManager) applyOSC133Locked(pane *paneRecord, ev terminal.OSC133Event) {
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = m.now()
	}
	pane.promptMu.Lock()
	defer pane.promptMu.Unlock()
	pane.prompt.LastMarker = ev.Kind
	pane.prompt.LastMarkerAt = ts
	switch ev.Kind {
	case terminal.OSC133PromptStart:
		pane.prompt.Phase = PromptPhasePrompt
		pane.prompt.Running = false
		pane.prompt.PromptCount++
	case terminal.OSC133CommandStart:
		pane.prompt.Phase = PromptPhaseInput
		pane.prompt.Running = false
	case terminal.OSC133CommandExecuted:
		pane.prompt.Phase = PromptPhaseRunning
		pane.prompt.Running = true
		pane.prompt.CommandCount++
	case terminal.OSC133CommandFinished:
		pane.prompt.Phase = PromptPhaseFinished
		pane.prompt.Running = false
		pane.prompt.FinishedCount++
		if ev.ExitCode != nil {
			code := *ev.ExitCode
			pane.prompt.LastExitCode = &code
		}
	}
}

func (m *TabManager) applyOSC7Locked(tab *tabRecord, pane *paneRecord, ev terminal.OSC7Event) bool {
	pane.promptMu.Lock()
	changed := pane.cwd != ev.Path || pane.spec.CWD != ev.Path || pane.prompt.CWD != ev.Path
	pane.cwd = ev.Path
	pane.spec.CWD = ev.Path
	pane.prompt.CWD = ev.Path
	pane.promptMu.Unlock()
	if !tab.explicit && tab.tree.ActivePaneID() == pane.id && pane.title == "" {
		nextTitle := defaultTitleForSpec(pane.spec)
		if tab.title != nextTitle {
			tab.title = nextTitle
			changed = true
		}
	}
	return changed
}

func (m *TabManager) applyTitleLocked(tab *tabRecord, pane *paneRecord, title string) bool {
	pane.promptMu.Lock()
	changed := pane.title != title || pane.prompt.Title != title
	pane.title = title
	pane.prompt.Title = title
	pane.promptMu.Unlock()
	if !tab.explicit && title != "" && tab.tree.ActivePaneID() == pane.id && tab.title != title {
		tab.title = title
		changed = true
	}
	return changed
}

func (m *TabManager) applyEnvLocked(pane *paneRecord, env map[string]string) bool {
	next := cloneEnvMap(env)
	if maps.Equal(pane.liveEnv, next) {
		return false
	}
	pane.liveEnv = next
	return true
}

func cloneEnvMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	return maps.Clone(src)
}

func (m *TabManager) applyPromptRestoreLocked(pane *paneRecord, r pendingPromptRestore) {
	pane.promptMu.Lock()
	defer pane.promptMu.Unlock()
	if r.promptCount > pane.prompt.PromptCount {
		pane.prompt.PromptCount = r.promptCount
	}
	if pane.prompt.FinishedCount == 0 {
		if r.phase != "" {
			pane.prompt.Phase = r.phase
		}
		pane.prompt.Running = r.running || r.phase == PromptPhaseRunning
		if pane.prompt.Running {
			pane.prompt.CommandCount = 0
		}
		if r.lastExitCode != nil {
			c := *r.lastExitCode
			pane.prompt.LastExitCode = &c
		}
	}
}

func (m *TabManager) applyProcessExitLocked(pane *paneRecord, exitCode int) {
	code := exitCode
	pane.promptMu.Lock()
	pane.prompt.Running = false
	pane.prompt.LastExitCode = &code
	pane.promptMu.Unlock()
}

func cloneOSC133Event(ev terminal.OSC133Event) terminal.OSC133Event {
	if ev.ExitCode != nil {
		c := *ev.ExitCode
		ev.ExitCode = &c
	}
	if len(ev.Params) > 0 {
		cp := make(map[string]string, len(ev.Params))
		for k, v := range ev.Params {
			cp[k] = v
		}
		ev.Params = cp
	}
	return ev
}

// DetachActiveTab marks active sessions invisible and unfocused without closing them.
func (m *TabManager) DetachActiveTab() {
	m.visMu.Lock()
	m.mu.Lock()
	tab := m.tabIndex[m.activeID]
	if tab != nil {
		tab.visible = false
		m.setTabProtectedLocked(tab, false)
	}
	m.mu.Unlock()
	m.visMu.Unlock()
	m.syncViewState()
}

func (m *TabManager) CloseAll() error {
	m.visMu.Lock()
	m.mu.Lock()
	var toClose []paneHandlePair
	for _, tab := range m.tabs {
		tab.visible = false
		m.setTabProtectedLocked(tab, false)
		toClose = append(toClose, collectPaneHandlesLocked(tab)...)
	}
	m.tabs = nil
	m.tabIndex = make(map[string]*tabRecord)
	m.paneIndex = make(map[string]*tabRecord)
	m.sessionIndex = make(map[string]*tabRecord)
	m.activeID = ""
	m.mu.Unlock()
	m.visMu.Unlock()

	firstErr := m.closePaneHandles(toClose)
	m.notify(ChangeStructure)
	return firstErr
}

func (m *TabManager) normalizeSpec(spec terminal.SessionLaunchSpec) terminal.SessionLaunchSpec {
	out := spec.Clone()
	if out.SessionID == "" {
		out.SessionID = m.nextID("sess")
	}
	if !out.Host.Valid() {
		if out.WSLDistro != "" {
			out.Host = terminal.HostWSL
		} else {
			out.Host = terminal.HostLocal
		}
	}
	if bm, ok := m.budget.(*BudgetManager); ok {
		out.Budget = bm.EffectiveSpecBudget(out)
	} else {
		cfg := m.budget.Config()
		if out.Budget.PerTerminalScrollbackBytes <= 0 {
			out.Budget.PerTerminalScrollbackBytes = cfg.PerTerminalScrollbackBytes
		}
		if out.Budget.GlobalScrollbackBytes <= 0 {
			out.Budget.GlobalScrollbackBytes = cfg.GlobalScrollbackBytes
		}
		if out.Budget.ImageLimitBytes == 0 {
			out.Budget.ImageLimitBytes = cfg.ImageLimitBytes
		}
		if out.Budget.InputQueueBytes <= 0 {
			out.Budget.InputQueueBytes = cfg.InputQueueBytes
		}
		if out.Budget.QueryQueueBytes <= 0 {
			out.Budget.QueryQueueBytes = cfg.QueryQueueBytes
		}
	}
	return out
}

func (m *TabManager) materializeSession(
	ctx context.Context,
	tabID, paneID string,
	spec terminal.SessionLaunchSpec,
) (terminal.SessionHandle, terminal.SessionLaunchSpec, error) {
	if m.factory == nil {
		return nil, terminal.SessionLaunchSpec{}, ErrNoSessionFactory
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.RLock()
	sealFn := m.envSealProvider
	m.mu.RUnlock()
	var sealOpts SealEnvOptions
	if sealFn != nil {
		sealOpts = sealFn(tabID, paneID, spec)
	}
	if sealOpts.TabID == "" {
		sealOpts.TabID = tabID
	}
	if sealOpts.PaneID == "" {
		sealOpts.PaneID = paneID
	}
	if sealOpts.LifecycleID == "" {
		sealOpts.LifecycleID = spec.SessionID
	}
	if spec.Host == terminal.HostWSL || spec.WSLDistro != "" {
		sealOpts.IsWSL = true
		if sealOpts.WSLDistro == "" {
			sealOpts.WSLDistro = spec.WSLDistro
		}
	}
	spec.Env = SealTerminalEnv(spec.Env, sealOpts)

	m.visMu.RLock()
	granted, err := m.budget.Reserve(spec.SessionID, spec.Budget.PerTerminalScrollbackBytes)
	m.visMu.RUnlock()
	if err != nil {
		return nil, terminal.SessionLaunchSpec{}, err
	}
	spec.Budget.PerTerminalScrollbackBytes = granted
	handle, err := m.factory(ctx, spec)
	if err == nil && handle == nil {
		err = errors.New("session: factory returned nil SessionHandle")
	}
	if err != nil {
		m.setSessionProtected(spec.SessionID, false)
		m.budget.Release(spec.SessionID)
		m.restoreActiveTabBudget()
		return nil, terminal.SessionLaunchSpec{}, err
	}
	return handle, spec, nil
}

func (m *TabManager) restoreActiveTabBudget() {
	m.mu.RLock()
	tab := m.tabIndex[m.activeID]
	if tab == nil || !tab.visible {
		m.mu.RUnlock()
		return
	}
	activePaneID := tab.tree.ActivePaneID()
	handles := collectPaneHandlesLocked(tab)
	m.mu.RUnlock()
	if len(handles) > 0 {
		m.touchHandles(handles, activePaneID)
	}
}

func newTabRecord(
	tabID, paneID string,
	spec terminal.SessionLaunchSpec,
	title string,
	explicit bool,
	handle terminal.SessionHandle,
) *tabRecord {
	if strings.TrimSpace(title) == "" {
		title = defaultTitleForSpec(spec)
		explicit = false
	}
	pane := newPaneRecord(paneID, spec, handle)
	return &tabRecord{
		id:        tabID,
		title:     title,
		explicit:  explicit,
		tree:      NewSplitTree(paneID, spec.SessionID),
		panes:     map[string]*paneRecord{paneID: pane},
		bySession: map[string]*paneRecord{spec.SessionID: pane},
	}
}

func newPaneRecord(
	paneID string,
	spec terminal.SessionLaunchSpec,
	handle terminal.SessionHandle,
) *paneRecord {
	return &paneRecord{
		id:        paneID,
		sessionID: spec.SessionID,
		spec:      spec.Clone(),
		handle:    handle,
		cwd:       spec.CWD,
		prompt: PanePromptState{
			PaneID:    paneID,
			SessionID: spec.SessionID,
			CWD:       spec.CWD,
			Dormant:   handle == nil,
		},
	}
}

func inheritLaunchSpec(
	spec terminal.SessionLaunchSpec,
	parent *paneRecord,
) terminal.SessionLaunchSpec {
	out := spec.Clone()
	explicitTarget := out.Host.Valid() ||
		out.WSLDistro != "" ||
		out.SSH != nil ||
		out.Shell.Valid() ||
		len(out.Command) > 0
	if !out.Host.Valid() {
		if out.WSLDistro != "" {
			out.Host = terminal.HostWSL
		} else {
			out.Host = parent.spec.Host
		}
	}
	if out.SSH == nil && !explicitTarget && parent.spec.SSH != nil {
		sshCopy := *parent.spec.SSH
		sshCopy.ExtraArgs = slices.Clone(parent.spec.SSH.ExtraArgs)
		out.SSH = &sshCopy
	}
	if out.WSLDistro == "" && out.Host == terminal.HostWSL && out.SSH == nil {
		out.WSLDistro = parent.spec.WSLDistro
	}
	if !out.Shell.Valid() && out.SSH == nil && len(out.Command) == 0 && out.Host == parent.spec.Host {
		out.Shell = parent.spec.Shell
	}
	if len(out.Command) == 0 && !explicitTarget && len(parent.spec.Command) > 0 {
		out.Command = slices.Clone(parent.spec.Command)
	}
	if out.CWD == "" && (!explicitTarget ||
		(out.Host == parent.spec.Host && out.WSLDistro == parent.spec.WSLDistro && out.SSH == nil)) {
		if parent.cwd != "" {
			out.CWD = parent.cwd
		} else {
			out.CWD = parent.spec.CWD
		}
	}
	return out
}

func defaultTitleForSpec(spec terminal.SessionLaunchSpec) string {
	if spec.CWD != "" {
		clean := strings.TrimRight(spec.CWD, `/\`)
		if clean == "" {
			return "/"
		}
		if spec.Host == terminal.HostWSL || strings.HasPrefix(clean, "/") {
			if base := path.Base(clean); base != "" && base != "." {
				return base
			}
		}
		if base := filepath.Base(clean); base != "" && base != "." {
			return base
		}
	}
	if spec.SSH != nil && spec.SSH.Host != "" {
		return spec.SSH.Host
	}
	if spec.WSLDistro != "" {
		return spec.WSLDistro
	}
	if spec.Shell.Valid() {
		return string(spec.Shell)
	}
	return "Terminal"
}

func buildClosedTabRecordLocked(tab *tabRecord, closedAt time.Time) terminal.ClosedTabRecord {
	var spec terminal.SessionLaunchSpec
	if p := activePaneLocked(tab); p != nil {
		spec = p.spec.Clone()
		spec.PTYHostAttach = nil
		if p.cwd != "" {
			spec.CWD = p.cwd
		}
	}
	return terminal.ClosedTabRecord{
		Title:    tab.title,
		Spec:     spec,
		ClosedAt: closedAt,
	}
}

func activePaneLocked(tab *tabRecord) *paneRecord {
	if tab == nil {
		return nil
	}
	if p := tab.panes[tab.tree.ActivePaneID()]; p != nil {
		return p
	}
	for _, leaf := range tab.tree.Leaves() {
		if p := tab.panes[leaf.ID]; p != nil {
			return p
		}
	}
	return nil
}

func snapshotTabLocked(tab *tabRecord) terminal.TabState {
	st := terminal.TabState{
		ID:           tab.id,
		Title:        tab.title,
		ActivePaneID: tab.tree.ActivePaneID(),
		Root:         tab.tree.Root(),
		Visible:      tab.visible,
	}
	if p := activePaneLocked(tab); p != nil {
		st.Host = p.spec.Host
		st.WSLDistro = p.spec.WSLDistro
		st.CWD = p.cwd
		if st.CWD == "" {
			st.CWD = p.spec.CWD
		}
		p.promptMu.Lock()
		st.Running = p.prompt.Running
		if p.prompt.LastExitCode != nil {
			code := *p.prompt.LastExitCode
			st.LastExitCode = &code
		}
		p.promptMu.Unlock()
	}
	return st
}

func clonePanePromptLocked(p *paneRecord) PanePromptState {
	p.promptMu.Lock()
	st := p.prompt
	st.Dormant = p.handle == nil
	if p.prompt.LastExitCode != nil {
		code := *p.prompt.LastExitCode
		st.LastExitCode = &code
	}
	p.promptMu.Unlock()
	return st
}

func (m *TabManager) activateTabLocked(target *tabRecord) (*tabRecord, string, []paneHandlePair) {
	prev := m.tabIndex[m.activeID]
	if prev != nil && prev != target {
		prev.visible = false
		m.setTabProtectedLocked(prev, false)
	}
	m.activeID = target.id
	target.visible = true
	m.setTabProtectedLocked(target, true)
	return prev, target.tree.ActivePaneID(), collectPaneHandlesLocked(target)
}

func (m *TabManager) indexTabLocked(tab *tabRecord) {
	for pid, p := range tab.panes {
		m.paneIndex[pid] = tab
		if p.sessionID != "" {
			m.sessionIndex[p.sessionID] = tab
		}
	}
}

func (m *TabManager) unindexTabLocked(tab *tabRecord) {
	for pid, p := range tab.panes {
		delete(m.paneIndex, pid)
		if p.sessionID != "" {
			delete(m.sessionIndex, p.sessionID)
		}
	}
}

type scrollbackLimiter interface {
	SetScrollbackLimit(bytes int)
}

type scrollbackSyncer interface {
	SyncScrollback(resolve func() int)
}

func syncHandleWithBudget(bm *BudgetManager, sessionID string, handle terminal.SessionHandle) {
	if bm == nil || sessionID == "" || handle == nil {
		return
	}
	if syncer, ok := handle.(scrollbackSyncer); ok {
		syncer.SyncScrollback(func() int {
			return bm.ReservedFor(sessionID)
		})
		return
	}
	if lim, ok := handle.(scrollbackLimiter); ok {
		lim.SetScrollbackLimit(bm.ReservedFor(sessionID))
	}
}

func (m *TabManager) SyncSessionScrollback(sessionID string) {
	if m.budget == nil || sessionID == "" {
		return
	}
	bm, ok := m.budget.(*BudgetManager)
	if !ok {
		return
	}
	if h, ok := m.SessionHandleBySessionID(sessionID); ok {
		syncHandleWithBudget(bm, sessionID, h)
	}
}

func (m *TabManager) syncHandleScrollback(sessionID string, handle terminal.SessionHandle) {
	if bm, ok := m.budget.(*BudgetManager); ok {
		syncHandleWithBudget(bm, sessionID, handle)
	}
}

func (m *TabManager) setSessionProtected(sessionID string, protected bool) {
	if bm, ok := m.budget.(*BudgetManager); ok && sessionID != "" {
		bm.SetProtected(sessionID, protected)
	}
}

func (m *TabManager) setTabProtectedLocked(tab *tabRecord, protected bool) {
	if tab == nil {
		return
	}
	bm, ok := m.budget.(*BudgetManager)
	if !ok {
		return
	}
	for _, p := range tab.panes {
		if p.sessionID != "" {
			bm.SetProtected(p.sessionID, protected)
		}
	}
}

func (m *TabManager) isLiveSession(sessionID string, handle terminal.SessionHandle) (live bool, visible bool) {
	if sessionID == "" {
		return false, false
	}
	m.mu.RLock()
	tab := m.sessionIndex[sessionID]
	if tab != nil {
		if p, ok := tab.bySession[sessionID]; ok && p.handle != nil && (handle == nil || p.handle == handle) {
			live = true
			visible = tab.visible
		}
	}
	m.mu.RUnlock()
	return live, visible
}

func (m *TabManager) syncViewState() {
	m.viewMu.Lock()
	defer m.viewMu.Unlock()

	type viewTarget struct {
		handle  terminal.SessionHandle
		focused bool
	}

	m.mu.RLock()
	var toHide []terminal.SessionHandle
	var toShow []viewTarget
	for _, tab := range m.tabs {
		vis := tab.visible
		activePaneID := ""
		if vis {
			activePaneID = tab.tree.ActivePaneID()
		}
		for _, leaf := range tab.tree.Leaves() {
			p := tab.panes[leaf.ID]
			if p == nil || p.handle == nil {
				continue
			}
			if vis {
				toShow = append(toShow, viewTarget{
					handle:  p.handle,
					focused: leaf.ID == activePaneID,
				})
			} else {
				toHide = append(toHide, p.handle)
			}
		}
	}
	m.mu.RUnlock()

	for _, h := range toHide {
		h.SetFocused(false)
		h.SetVisible(false)
	}
	for _, t := range toShow {
		if !t.focused {
			t.handle.SetFocused(false)
		}
		t.handle.SetVisible(true)
	}
	for _, t := range toShow {
		if t.focused {
			t.handle.SetFocused(true)
		}
	}
}

func (m *TabManager) touchHandles(handles []paneHandlePair, activePaneID string) {
	if m.budget == nil || len(handles) == 0 {
		return
	}
	bm, isBM := m.budget.(*BudgetManager)
	toucher, canTouch := m.budget.(interface{ Touch(string) })
	if !isBM {
		if canTouch {
			for _, ph := range handles {
				if live, _ := m.isLiveSession(ph.sessionID, ph.handle); live {
					toucher.Touch(ph.sessionID)
				}
			}
		}
		return
	}
	sumTabReserved := func() int64 {
		var total int64
		for _, ph := range handles {
			if ph.sessionID != "" {
				total += int64(bm.ReservedFor(ph.sessionID))
			}
		}
		return total
	}
	reserveIfLive := func(ph paneHandlePair) {
		m.visMu.RLock()
		live, vis := m.isLiveSession(ph.sessionID, ph.handle)
		if !live || !vis {
			m.visMu.RUnlock()
			return
		}
		_, _ = bm.Reserve(ph.sessionID, ph.scrollbackBytes)
		m.visMu.RUnlock()
		if stillLive, _ := m.isLiveSession(ph.sessionID, ph.handle); !stillLive {
			bm.Release(ph.sessionID)
			return
		}
		syncHandleWithBudget(bm, ph.sessionID, ph.handle)
	}

	cfg := bm.Config()
	globalLimit := cfg.GlobalScrollbackBytes
	var activePair *paneHandlePair
	var reserved []paneHandlePair
	var evicted []paneHandlePair
	for i := range handles {
		ph := handles[i]
		if ph.sessionID == "" {
			continue
		}
		cur := bm.ReservedFor(ph.sessionID)
		if ph.paneID == activePaneID && activePair == nil {
			cp := ph
			activePair = &cp
			continue
		}
		if cur > 0 {
			reserved = append(reserved, ph)
		} else {
			evicted = append(evicted, ph)
		}
	}

	for _, ph := range reserved {
		if live, _ := m.isLiveSession(ph.sessionID, ph.handle); live {
			bm.Touch(ph.sessionID)
		}
	}
	if activePair != nil {
		if bm.ReservedFor(activePair.sessionID) > 0 {
			if live, _ := m.isLiveSession(activePair.sessionID, activePair.handle); live {
				bm.Touch(activePair.sessionID)
			}
		} else {
			reserveIfLive(*activePair)
		}
	}
	for _, ph := range evicted {
		live, vis := m.isLiveSession(ph.sessionID, ph.handle)
		if !live || !vis {
			continue
		}
		want := ph.scrollbackBytes
		if want <= 0 {
			want = cfg.PerTerminalScrollbackBytes
		}
		if sumTabReserved()+int64(want) <= globalLimit {
			reserveIfLive(ph)
		} else {
			syncHandleWithBudget(bm, ph.sessionID, ph.handle)
		}
	}
	if activePair != nil && len(evicted) > 0 {
		if live, _ := m.isLiveSession(activePair.sessionID, activePair.handle); live {
			bm.Touch(activePair.sessionID)
		}
	}
}

func (m *TabManager) findPaneLocked(paneID string) (*tabRecord, *paneRecord) {
	if tab := m.paneIndex[paneID]; tab != nil {
		if p, ok := tab.panes[paneID]; ok {
			return tab, p
		}
	}
	return nil, nil
}

func (m *TabManager) findPaneOrSessionLocked(id string) (*tabRecord, *paneRecord) {
	if tab, p := m.findPaneLocked(id); p != nil {
		return tab, p
	}
	if tab := m.sessionIndex[id]; tab != nil {
		if p, ok := tab.bySession[id]; ok {
			return tab, p
		}
	}
	return nil, nil
}

func (m *TabManager) isTabDormantLocked(tab *tabRecord) bool {
	for _, p := range tab.panes {
		if p.handle != nil {
			return false
		}
	}
	return true
}

type paneHandlePair struct {
	paneID          string
	sessionID       string
	scrollbackBytes int
	handle          terminal.SessionHandle
}

func makePaneHandlePair(p *paneRecord) paneHandlePair {
	return paneHandlePair{
		paneID:          p.id,
		sessionID:       p.sessionID,
		scrollbackBytes: p.spec.Budget.PerTerminalScrollbackBytes,
		handle:          p.handle,
	}
}

func collectPaneHandlesLocked(tab *tabRecord) []paneHandlePair {
	var out []paneHandlePair
	for _, leaf := range tab.tree.Leaves() {
		if p := tab.panes[leaf.ID]; p != nil && p.handle != nil {
			out = append(out, makePaneHandlePair(p))
		}
	}
	return out
}

func (m *TabManager) closePaneHandles(handles []paneHandlePair) error {
	var firstErr error
	if len(handles) > 0 {
		m.viewMu.Lock()
		for _, ph := range handles {
			ph.handle.SetFocused(false)
			ph.handle.SetVisible(false)
			if err := ph.handle.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		m.viewMu.Unlock()
	}
	for _, ph := range handles {
		m.setSessionProtected(ph.sessionID, false)
		m.budget.Release(ph.sessionID)
	}
	return firstErr
}
