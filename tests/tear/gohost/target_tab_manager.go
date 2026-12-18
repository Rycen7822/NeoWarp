package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

const (
	tmUnitBytes    = 1 << 20
	tmPerTermBytes = 4 << 20
	tmMaxTermBytes = 8 << 20
	tmGlobalBytes  = 12 << 20
	tmMaxUndo      = 3
)

type tmAuditHandle struct {
	id              string
	spec            terminal.SessionLaunchSpec
	mu              sync.Mutex
	scrollbackMu    sync.Mutex
	visible         bool
	focused         bool
	closed          bool
	closeCount      int
	scrollbackLimit int
}

func (h *tmAuditHandle) ID() string                       { return h.id }
func (h *tmAuditHandle) Spec() terminal.SessionLaunchSpec { return h.spec }
func (h *tmAuditHandle) Resize(_, _ int) error            { return nil }

func (h *tmAuditHandle) SetVisible(v bool) {
	if v {
		time.Sleep(time.Millisecond)
	}
	h.mu.Lock()
	h.visible = v
	h.mu.Unlock()
}

func (h *tmAuditHandle) SetFocused(f bool) {
	if f {
		time.Sleep(time.Millisecond)
	}
	h.mu.Lock()
	h.focused = f
	h.mu.Unlock()
}

func (h *tmAuditHandle) Close() error {
	h.mu.Lock()
	h.closed = true
	h.visible = false
	h.focused = false
	h.closeCount++
	h.mu.Unlock()
	return nil
}

func (h *tmAuditHandle) SyncScrollback(resolve func() int) {
	h.scrollbackMu.Lock()
	defer h.scrollbackMu.Unlock()
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed {
		return
	}
	lim := resolve()
	if lim < 0 {
		lim = 0
	}
	h.mu.Lock()
	h.scrollbackLimit = lim
	h.mu.Unlock()
}

type tabBudgetTarget struct {
	clock        *fakeClock
	bm           *session.BudgetManager
	mgr          *session.TabManager
	bug          string
	mu           sync.Mutex
	handles      map[string]*tmAuditHandle
	allHandles   []*tmAuditHandle
	evictLog     []tmEvictRecord
	explicitTabs map[string]string
	seq          atomic.Int64
}

type tmCtxKeyDelay struct{}
type tmCtxKeyFail struct{}

func withTMFactoryOpts(ctx context.Context, delay time.Duration, fail bool) context.Context {
	if delay > 0 {
		ctx = context.WithValue(ctx, tmCtxKeyDelay{}, delay)
	}
	if fail {
		ctx = context.WithValue(ctx, tmCtxKeyFail{}, true)
	}
	return ctx
}

type tmEvictRecord struct {
	SessionID   string `json:"sessionId"`
	WasVisible  bool   `json:"wasVisible"`
	BgWithBytes int    `json:"bgWithBytes"`
}

type tabBudgetAction struct {
	Op          string  `json:"op"`
	TabID       string  `json:"tabId,omitempty"`
	PaneID      string  `json:"paneId,omitempty"`
	NodeID      string  `json:"nodeId,omitempty"`
	Dir         string  `json:"dir,omitempty"`
	Ratio       float32 `json:"ratio,omitempty"`
	ScrollMiB   int     `json:"scrollMiB,omitempty"`
	Title       string  `json:"title,omitempty"`
	CWD         string  `json:"cwd,omitempty"`
	Slow        bool    `json:"slow,omitempty"`
	FailFactory bool    `json:"failFactory,omitempty"`
	Count       int     `json:"count,omitempty"`
	OSC133Kind  string  `json:"osc133Kind,omitempty"`
	ExitCode    int     `json:"exitCode,omitempty"`
}

type tabBudgetReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	TabID string `json:"tabId,omitempty"`
	Pane  string `json:"paneId,omitempty"`
}

type tmPaneSnap struct {
	PaneID          string `json:"paneId"`
	SessionID       string `json:"sessionId"`
	Dormant         bool   `json:"dormant"`
	HandleVisible   bool   `json:"handleVisible"`
	HandleFocused   bool   `json:"handleFocused"`
	HandleClosed    bool   `json:"handleClosed"`
	ScrollbackLimit int    `json:"scrollbackLimit"`
	ReservedBytes   int    `json:"reservedBytes"`
}

type tmSplitNodeSnap struct {
	ID    string  `json:"id"`
	Ratio float32 `json:"ratio"`
}

type tmTabSnap struct {
	ID            string            `json:"id"`
	Title         string            `json:"title"`
	ExplicitTitle string            `json:"explicitTitle,omitempty"`
	ActivePaneID  string            `json:"activePaneId"`
	Visible       bool              `json:"visible"`
	Dormant       bool              `json:"dormant"`
	LeafIDs       []string          `json:"leafIds"`
	SplitNodes    []tmSplitNodeSnap `json:"splitNodes"`
	Panes         []tmPaneSnap      `json:"panes"`
	LayoutAreaSum float64           `json:"layoutAreaSum"`
	LayoutOverlap bool              `json:"layoutOverlap"`
	LayoutNonPos  bool              `json:"layoutNonPos"`
}

type tmHandleSnap struct {
	SessionID     string `json:"sessionId"`
	Closed        bool   `json:"closed"`
	ReservedBytes int    `json:"reservedBytes"`
	InTabs        bool   `json:"inTabs"`
}

type tabBudgetSnap struct {
	ActiveTabID        string          `json:"activeTabId"`
	Tabs               []tmTabSnap     `json:"tabs"`
	BudgetActive       int             `json:"budgetActive"`
	BudgetReserved     int64           `json:"budgetReserved"`
	BudgetGlobalLimit  int64           `json:"budgetGlobalLimit"`
	UndoLen            int             `json:"undoLen"`
	UndoCap            int             `json:"undoCap"`
	AllHandles         []tmHandleSnap  `json:"allHandles"`
	Evictions          []tmEvictRecord `json:"evictions"`
	DuplicateSessionID bool            `json:"duplicateSessionId"`
}

func init() {
	registerTarget("tab_manager_budget", openTabBudgetTarget)
}

func openTabBudgetTarget(_ context.Context, req openRequest) (targetInstance, error) {
	t := &tabBudgetTarget{
		clock:        newFakeClock(),
		bug:          req.Bug,
		handles:      make(map[string]*tmAuditHandle),
		explicitTabs: make(map[string]string),
	}

	var mgr *session.TabManager
	t.bm = session.NewBudgetManager(
		terminal.BudgetConfig{
			PerTerminalScrollbackBytes: tmPerTermBytes,
			GlobalScrollbackBytes:      tmGlobalBytes,
		},
		session.WithMaxPerTerminalScrollback(tmMaxTermBytes),
		session.WithOverflowPolicy(session.OverflowEvictLRU),
		session.WithEvictionProtection(func(sid string) bool {
			return mgr != nil && mgr.IsSessionVisible(sid)
		}),
		session.WithEvictionHandler(func(sid string, _ int) {
			wasVis := mgr != nil && mgr.IsSessionVisible(sid)
			bgWithBytes := 0
			if mgr != nil {
				for _, tab := range mgr.Tabs() {
					if tab.Visible {
						continue
					}
					for _, leaf := range collectTMLeafNodes(tab.Root) {
						if leaf.SessionID == "" || leaf.SessionID == sid {
							continue
						}
						if _, live := mgr.SessionHandleBySessionID(leaf.SessionID); live && t.bm.ReservedFor(leaf.SessionID) > 0 {
							bgWithBytes++
						}
					}
				}
			}
			t.mu.Lock()
			t.evictLog = append(t.evictLog, tmEvictRecord{
				SessionID:   sid,
				WasVisible:  wasVis,
				BgWithBytes: bgWithBytes,
			})
			t.mu.Unlock()
			if mgr != nil && req.Bug != "skip-evict-sync" {
				mgr.SyncSessionScrollback(sid)
			}
		}),
	)

	factory := func(ctx context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
		if d, ok := ctx.Value(tmCtxKeyDelay{}).(time.Duration); ok && d > 0 {
			time.Sleep(d)
		} else {
			runtime.Gosched()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if fail, _ := ctx.Value(tmCtxKeyFail{}).(bool); fail {
			return nil, errors.New("injected factory failure")
		}
		h := &tmAuditHandle{
			id:              spec.SessionID,
			spec:            spec,
			scrollbackLimit: spec.Budget.PerTerminalScrollbackBytes,
		}
		t.mu.Lock()
		t.handles[spec.SessionID] = h
		t.allHandles = append(t.allHandles, h)
		t.mu.Unlock()
		return h, nil
	}

	mgr = session.NewTabManager(
		factory,
		session.WithBudget(t.bm),
		session.WithMaxUndo(tmMaxUndo),
		session.WithClock(t.clock.Now),
	)
	t.mgr = mgr
	return t, nil
}

func (t *tabBudgetTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a tabBudgetAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	t.clock.Advance(time.Second)

	switch a.Op {
	case "open_tab":
		var delay time.Duration
		if a.Slow {
			delay = 3 * time.Millisecond
		}
		callCtx := withTMFactoryOpts(ctx, delay, a.FailFactory)
		spec := terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
			CWD:  a.CWD,
		}
		if spec.CWD == "" {
			spec.CWD = fmt.Sprintf("/workspace/w%d", t.seq.Add(1))
		}
		if a.ScrollMiB > 0 {
			spec.Budget.PerTerminalScrollbackBytes = a.ScrollMiB * tmUnitBytes
		}
		var tab terminal.TabState
		var err error
		if a.Title != "" {
			tab, err = t.mgr.OpenTabWithTitle(callCtx, spec, a.Title)
		} else {
			tab, err = t.mgr.OpenTab(callCtx, spec)
		}
		if err != nil {
			return tabBudgetReply{OK: false, Error: err.Error()}, nil
		}
		if a.Title != "" {
			t.mu.Lock()
			t.explicitTabs[tab.ID] = a.Title
			t.mu.Unlock()
		}
		return tabBudgetReply{OK: true, TabID: tab.ID, Pane: tab.ActivePaneID}, nil

	case "open_bg_tab":
		spec := terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
			CWD:  fmt.Sprintf("/workspace/bg%d", t.seq.Add(1)),
		}
		if a.ScrollMiB > 0 {
			spec.Budget.PerTerminalScrollbackBytes = a.ScrollMiB * tmUnitBytes
		}
		tab, err := t.mgr.OpenBackgroundTab(spec, a.Title)
		if err != nil {
			return tabBudgetReply{OK: false, Error: err.Error()}, nil
		}
		if a.Title != "" {
			t.mu.Lock()
			t.explicitTabs[tab.ID] = a.Title
			t.mu.Unlock()
		}
		return tabBudgetReply{OK: true, TabID: tab.ID, Pane: tab.ActivePaneID}, nil

	case "restore_tabs":
		n := a.Count
		if n <= 0 {
			n = 2
		}
		layouts := make([]config.TabLayout, n)
		for i := range n {
			layouts[i] = config.TabLayout{
				Title: fmt.Sprintf("Restored-%d", t.seq.Add(1)),
				Host:  "local",
				Shell: "pwsh",
				CWD:   fmt.Sprintf("/workspace/restored-%d", i),
			}
		}
		tabs, err := t.mgr.RestoreTabs(layouts)
		if err != nil {
			return tabBudgetReply{OK: false, Error: err.Error()}, nil
		}
		t.mu.Lock()
		for i, tab := range tabs {
			t.explicitTabs[tab.ID] = layouts[i].Title
		}
		t.mu.Unlock()
		firstID := ""
		if len(tabs) > 0 {
			firstID = tabs[0].ID
		}
		return tabBudgetReply{OK: true, TabID: firstID}, nil

	case "select_tab":
		var delay time.Duration
		if a.Slow {
			delay = 4 * time.Millisecond
		}
		callCtx := withTMFactoryOpts(ctx, delay, a.FailFactory)
		if err := t.mgr.SelectTabContext(callCtx, a.TabID); err != nil {
			return tabBudgetReply{OK: false, Error: err.Error(), TabID: a.TabID}, nil
		}
		return tabBudgetReply{OK: true, TabID: a.TabID}, nil

	case "close_tab":
		if err := t.mgr.CloseTab(a.TabID); err != nil {
			return tabBudgetReply{OK: false, Error: err.Error(), TabID: a.TabID}, nil
		}
		return tabBudgetReply{OK: true, TabID: a.TabID}, nil

	case "undo_close_tab":
		tab, err := t.mgr.UndoCloseTab(ctx)
		if err != nil {
			return tabBudgetReply{OK: false, Error: err.Error()}, nil
		}
		return tabBudgetReply{OK: true, TabID: tab.ID, Pane: tab.ActivePaneID}, nil

	case "split_pane":
		var delay time.Duration
		if a.Slow {
			delay = 3 * time.Millisecond
		}
		callCtx := withTMFactoryOpts(ctx, delay, a.FailFactory)
		dir := terminal.SplitHorizontal
		if a.Dir == "vertical" {
			dir = terminal.SplitVertical
		}
		spec := terminal.SessionLaunchSpec{}
		if a.ScrollMiB > 0 {
			spec.Budget.PerTerminalScrollbackBytes = a.ScrollMiB * tmUnitBytes
		}
		tab, err := t.mgr.SplitPane(callCtx, a.PaneID, dir, spec)
		if err != nil {
			return tabBudgetReply{OK: false, Error: err.Error()}, nil
		}
		return tabBudgetReply{OK: true, TabID: tab.ID, Pane: tab.ActivePaneID}, nil

	case "focus_pane":
		if err := t.mgr.FocusPane(a.PaneID); err != nil {
			return tabBudgetReply{OK: false, Error: err.Error(), Pane: a.PaneID}, nil
		}
		return tabBudgetReply{OK: true, Pane: a.PaneID}, nil

	case "focus_dir":
		p, err := t.mgr.FocusDirection(session.FocusDirection(a.Dir))
		if err != nil {
			return tabBudgetReply{OK: false, Error: err.Error()}, nil
		}
		return tabBudgetReply{OK: true, Pane: p}, nil

	case "resize_split":
		if err := t.mgr.ResizeSplit(a.NodeID, a.Ratio); err != nil {
			return tabBudgetReply{OK: false, Error: err.Error()}, nil
		}
		return tabBudgetReply{OK: true}, nil

	case "close_pane":
		if err := t.mgr.ClosePane(a.PaneID); err != nil {
			return tabBudgetReply{OK: false, Error: err.Error(), Pane: a.PaneID}, nil
		}
		return tabBudgetReply{OK: true, Pane: a.PaneID}, nil

	case "set_default_scrollback":
		t.bm.SetDefaultPerTerminalScrollback(a.ScrollMiB * tmUnitBytes)
		return tabBudgetReply{OK: true}, nil

	case "handle_osc7":
		ok := t.mgr.HandleOSC7(a.PaneID, terminal.OSC7Event{Path: a.CWD, Timestamp: t.clock.Now()})
		return tabBudgetReply{OK: ok, Pane: a.PaneID}, nil

	case "handle_title":
		ok := t.mgr.HandleTitle(a.PaneID, a.Title)
		return tabBudgetReply{OK: ok, Pane: a.PaneID}, nil

	case "handle_osc133":
		ev := terminal.OSC133Event{
			Kind:      terminal.OSC133Kind(a.OSC133Kind),
			Timestamp: t.clock.Now(),
		}
		if ev.Kind == terminal.OSC133CommandFinished {
			code := a.ExitCode
			ev.ExitCode = &code
		}
		ok := t.mgr.HandleOSC133(a.PaneID, ev)
		return tabBudgetReply{OK: ok, Pane: a.PaneID}, nil

	case "detach_active":
		t.mgr.DetachActiveTab()
		return tabBudgetReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown tab_manager_budget op %q", a.Op)
	}
}

func collectTMLeafNodes(n *terminal.PaneNode) []*terminal.PaneNode {
	if n == nil {
		return nil
	}
	if n.IsLeaf() {
		return []*terminal.PaneNode{n}
	}
	return append(collectTMLeafNodes(n.First), collectTMLeafNodes(n.Second)...)
}

func collectTMSplitNodes(n *terminal.PaneNode, out *[]tmSplitNodeSnap) {
	if n == nil || n.IsLeaf() {
		return
	}
	*out = append(*out, tmSplitNodeSnap{ID: n.ID, Ratio: n.Ratio})
	collectTMSplitNodes(n.First, out)
	collectTMSplitNodes(n.Second, out)
}

func (t *tabBudgetTarget) Observe(_ context.Context) (any, error) {
	tabs := t.mgr.Tabs()
	activeID := t.mgr.ActiveTabID()
	bmSnap := t.bm.Snapshot()

	liveSessions := make(map[string]bool)
	dupSession := false
	tabSnaps := make([]tmTabSnap, 0, len(tabs))

	t.mu.Lock()
	explicitCopy := make(map[string]string, len(t.explicitTabs))
	for k, v := range t.explicitTabs {
		explicitCopy[k] = v
	}
	allH := append([]*tmAuditHandle(nil), t.allHandles...)
	evictions := append([]tmEvictRecord(nil), t.evictLog...)
	t.mu.Unlock()

	for _, tab := range tabs {
		leaves := collectTMLeafNodes(tab.Root)
		leafIDs := make([]string, 0, len(leaves))
		panes := make([]tmPaneSnap, 0, len(leaves))
		for _, leaf := range leaves {
			leafIDs = append(leafIDs, leaf.ID)
			if leaf.SessionID != "" {
				if liveSessions[leaf.SessionID] {
					dupSession = true
				}
				liveSessions[leaf.SessionID] = true
			}
			ps, _ := t.mgr.PanePrompt(leaf.ID)
			pSnap := tmPaneSnap{
				PaneID:        leaf.ID,
				SessionID:     leaf.SessionID,
				Dormant:       ps.Dormant,
				ReservedBytes: t.bm.ReservedFor(leaf.SessionID),
			}
			if hRaw, ok := t.mgr.SessionHandle(leaf.ID); ok {
				if ah, ok := hRaw.(*tmAuditHandle); ok {
					ah.mu.Lock()
					pSnap.HandleVisible = ah.visible
					pSnap.HandleFocused = ah.focused
					pSnap.HandleClosed = ah.closed
					pSnap.ScrollbackLimit = ah.scrollbackLimit
					ah.mu.Unlock()
				}
			}
			panes = append(panes, pSnap)
		}
		var splits []tmSplitNodeSnap
		collectTMSplitNodes(tab.Root, &splits)
		if splits == nil {
			splits = []tmSplitNodeSnap{}
		}

		areaSum := 0.0
		overlap := false
		nonPos := false
		if st, err := session.NewSplitTreeFromRoot(tab.Root, tab.ActivePaneID); err == nil {
			rects := st.LayoutRects()
			for i, r := range rects {
				if r.W <= 0 || r.H <= 0 || math.IsNaN(float64(r.W)) || math.IsNaN(float64(r.H)) {
					nonPos = true
				}
				areaSum += float64(r.W) * float64(r.H)
				for j := i + 1; j < len(rects); j++ {
					o := rects[j]
					const eps = float32(1e-4)
					if r.X < o.X+o.W-eps && r.X+r.W > o.X+eps && r.Y < o.Y+o.H-eps && r.Y+r.H > o.Y+eps {
						overlap = true
					}
				}
			}
		}

		tabSnaps = append(tabSnaps, tmTabSnap{
			ID:            tab.ID,
			Title:         tab.Title,
			ExplicitTitle: explicitCopy[tab.ID],
			ActivePaneID:  tab.ActivePaneID,
			Visible:       tab.Visible,
			Dormant:       t.mgr.IsTabDormant(tab.ID),
			LeafIDs:       leafIDs,
			SplitNodes:    splits,
			Panes:         panes,
			LayoutAreaSum: areaSum,
			LayoutOverlap: overlap,
			LayoutNonPos:  nonPos,
		})
	}

	handleSnaps := make([]tmHandleSnap, 0, len(allH))
	for _, ah := range allH {
		ah.mu.Lock()
		hs := tmHandleSnap{
			SessionID:     ah.id,
			Closed:        ah.closed,
			ReservedBytes: t.bm.ReservedFor(ah.id),
			InTabs:        liveSessions[ah.id],
		}
		ah.mu.Unlock()
		handleSnaps = append(handleSnaps, hs)
	}
	sort.Slice(handleSnaps, func(i, j int) bool {
		return handleSnaps[i].SessionID < handleSnaps[j].SessionID
	})
	if evictions == nil {
		evictions = []tmEvictRecord{}
	}

	return tabBudgetSnap{
		ActiveTabID:        activeID,
		Tabs:               tabSnaps,
		BudgetActive:       bmSnap.ActiveSessions,
		BudgetReserved:     bmSnap.ReservedScrollback,
		BudgetGlobalLimit:  bmSnap.GlobalScrollbackLimit,
		UndoLen:            t.mgr.UndoStack().Len(),
		UndoCap:            t.mgr.UndoStack().Cap(),
		AllHandles:         handleSnaps,
		Evictions:          evictions,
		DuplicateSessionID: dupSession,
	}, nil
}

func (t *tabBudgetTarget) Close() error {
	return t.mgr.CloseAll()
}
