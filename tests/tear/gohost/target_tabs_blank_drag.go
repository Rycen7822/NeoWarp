package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	settingsui "github.com/Rycen7822/NeoWarp/internal/desktop/settings"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("tabs_blank_drag", openTabsBlankDragTarget)
}

type tabsBlankAction struct {
	Op            string  `json:"op"`
	Scope         string  `json:"scope,omitempty"`
	ProjectID     string  `json:"projectId,omitempty"`
	TabID         string  `json:"tabId,omitempty"`
	TargetIndex   int     `json:"targetIndex,omitempty"`
	TargetGroupID string  `json:"targetGroupId,omitempty"`
	PointerFrac   float32 `json:"pointerFrac,omitempty"`
}

type tabsBlankReply struct {
	OK                   bool   `json:"ok"`
	Error                string `json:"error,omitempty"`
	CreatedID            string `json:"createdId,omitempty"`
	Closed               bool   `json:"closed"`
	DropValid            bool   `json:"dropValid"`
	DropDeterministic    bool   `json:"dropDeterministic"`
	DropTargetIndex      int    `json:"dropTargetIndex"`
	DropTargetGroupID    string `json:"dropTargetGroupId,omitempty"`
	DropOrigIndex        int    `json:"dropOrigIndex"`
	DropOrigGroupID      string `json:"dropOrigGroupId,omitempty"`
	DropRestLen          int    `json:"dropRestLen"`
	SettingsActiveBefore bool   `json:"settingsActiveBefore"`
	SettingsActiveAfter  bool   `json:"settingsActiveAfter"`
}

type tabsRenderedSnap struct {
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	Selected    bool    `json:"selected"`
	Closable    bool    `json:"closable"`
	X           float32 `json:"x"`
	W           float32 `json:"w"`
}

type tabsBlankSnap struct {
	TotalTabs          int                `json:"totalTabs"`
	TermTabIDs         []string           `json:"termTabIds"`
	ChatTabIDs         []string           `json:"chatTabIds"`
	BlankTabIDs        []string           `json:"blankTabIds"`
	SettingsOpen       bool               `json:"settingsOpen"`
	SettingsActive     bool               `json:"settingsActive"`
	ActiveTabKind      string             `json:"activeTabKind"`
	ActiveTabID        string             `json:"activeTabId"`
	ActiveTermDetached bool               `json:"activeTermDetached"`
	RenderedTabs       []tabsRenderedSnap `json:"renderedTabs"`
	RenderedOrderIDs   []string           `json:"renderedOrderIds"`
	RenderedGroups     []string           `json:"renderedGroups"`
	GroupsContiguous   bool               `json:"groupsContiguous"`
	DuplicateTabIDs    bool               `json:"duplicateTabIds"`
	ActiveTabInOpenSet bool               `json:"activeTabInOpenSet"`
	UndoStackLen       int                `json:"undoStackLen"`
	BasicModeClean     bool               `json:"basicModeClean"`
	UntrackedCount     int                `json:"untrackedCount"`
	OwnedWritesCount   int                `json:"ownedWritesCount"`
	StoreWritesCount   int                `json:"storeWritesCount"`
	StaticEffectsCount int                `json:"staticEffectsCount"`
}

type tabsBlankDragTarget struct {
	mu        sync.Mutex
	dir       string
	ownDir    bool
	bugMode   string
	shell     *desktop.Shell
	tester    *ui.Tester
	projA     rpcv1.Project
	projB     rpcv1.Project
	wsA       rpcv1.Workspace
	wsB       rpcv1.Workspace
	envLocal  rpcv1.Environment
	seq       int
	titleToID map[string]string
	idToTitle map[string]string
	idToGroup map[string]string
}

func openTabsBlankDragTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	wsADir := filepath.Join(dir, "proj-alpha")
	wsBDir := filepath.Join(dir, "proj-beta")
	baseDir := filepath.Join(dir, "base-ws")
	for _, d := range []string{wsADir, wsBDir, baseDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, err
		}
	}

	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:  "tear-tabs-blank-drag",
		DataDir:     dir,
		TerminalDir: baseDir,
		InitialMode: desktop.ModeTerminal,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	projA := rpcv1.Project{ID: "proj-a", DisplayName: "Alpha", Kind: "git", BadgeColor: "#8b5cf6"}
	projB := rpcv1.Project{ID: "proj-b", DisplayName: "Beta", Kind: "folder", BadgeColor: "#22c55e"}
	wsA := rpcv1.Workspace{ID: "ws-a", ProjectID: projA.ID, EnvID: "local", Path: wsADir, IsMain: true}
	wsB := rpcv1.Workspace{ID: "ws-b", ProjectID: projB.ID, EnvID: "local", Path: wsBDir, IsMain: true}
	envLocal := rpcv1.Environment{ID: "local", Kind: "local", Label: "Local"}
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{envLocal},
		Projects:     []rpcv1.Project{projA, projB},
		Workspaces:   []rpcv1.Workspace{wsA, wsB},
	})

	uiThreadMu.Lock()
	tt := ui.NewTester(sh.View, 1600, 860)
	tt.Frame()
	uiThreadMu.Unlock()

	return &tabsBlankDragTarget{
		dir:       dir,
		ownDir:    ownDir,
		bugMode:   req.Bug,
		shell:     sh,
		tester:    tt,
		projA:     projA,
		projB:     projB,
		wsA:       wsA,
		wsB:       wsB,
		envLocal:  envLocal,
		titleToID: make(map[string]string),
		idToTitle: make(map[string]string),
		idToGroup: make(map[string]string),
	}, nil
}

func (t *tabsBlankDragTarget) nextUniqueTitle(prefix string) string {
	t.seq++
	return fmt.Sprintf("%s-%d", prefix, t.seq)
}

func (t *tabsBlankDragTarget) renderedTabOrderLocked() ([]tabsRenderedSnap, []string, []string) {
	all := t.tester.AccessAll()
	closeButtons := make(map[string]bool)
	var tabs []tabsRenderedSnap
	for _, node := range all {
		if node.Role == ui.RoleButton && strings.HasPrefix(node.Name, "Close ") {
			closeButtons[strings.TrimPrefix(node.Name, "Close ")] = true
		}
	}
	for _, node := range all {
		if node.Role != ui.RoleTab || node.Bounds.Y >= 50 || node.Bounds.W <= 0 {
			continue
		}
		tabs = append(tabs, tabsRenderedSnap{
			Name:        node.Name,
			Description: node.Description,
			Selected:    node.Selected,
			Closable:    closeButtons[node.Name],
			X:           node.Bounds.X,
			W:           node.Bounds.W,
		})
	}
	sort.SliceStable(tabs, func(i, j int) bool {
		return tabs[i].X < tabs[j].X
	})

	groupFromDesc := func(desc string) string {
		clean := strings.TrimSpace(desc)
		if idx := strings.Index(clean, " \u00b7 "); idx >= 0 {
			clean = clean[:idx]
		}
		switch clean {
		case t.projA.DisplayName:
			return t.projA.ID
		case t.projB.DisplayName:
			return t.projB.ID
		default:
			return ""
		}
	}

	blankQueue := append([]string(nil), t.shell.BlankTabIDs()...)
	termSet := make(map[string]termcontract.TabState)
	for _, tab := range t.shell.Workspace().Tabs() {
		termSet[tab.ID] = tab
	}
	chatSet := make(map[string]bool)
	for _, id := range t.shell.ChatTabIDs() {
		chatSet[id] = true
	}

	used := make(map[string]bool)
	orderIDs := make([]string, 0, len(tabs))
	groups := make([]string, 0, len(tabs))
	settingsTitle := t.shell.T(i18n.KeySettingsTitle)
	newTabTitle := t.shell.T(i18n.KeyShellNewTab)

	for _, rt := range tabs {
		realGroup := groupFromDesc(rt.Description)
		if rt.Name == settingsTitle && t.shell.SettingsOpen() && !used[settingsui.TabID] {
			used[settingsui.TabID] = true
			orderIDs = append(orderIDs, settingsui.TabID)
			groups = append(groups, "")
			continue
		}
		if id, ok := t.titleToID[rt.Name]; ok && !used[id] {
			if _, okT := termSet[id]; okT || chatSet[id] {
				used[id] = true
				orderIDs = append(orderIDs, id)
				groups = append(groups, realGroup)
				continue
			}
		}
		if rt.Name == newTabTitle && len(blankQueue) > 0 {
			picked := ""
			for i, bid := range blankQueue {
				if !used[bid] {
					picked = bid
					blankQueue = append(blankQueue[:i], blankQueue[i+1:]...)
					break
				}
			}
			if picked != "" {
				used[picked] = true
				orderIDs = append(orderIDs, picked)
				groups = append(groups, realGroup)
				continue
			}
		}
		matched := ""
		for _, tab := range t.shell.Workspace().Tabs() {
			if !used[tab.ID] {
				matched = tab.ID
				break
			}
		}
		if matched != "" {
			used[matched] = true
			orderIDs = append(orderIDs, matched)
			groups = append(groups, realGroup)
		} else {
			orderIDs = append(orderIDs, "unknown:"+rt.Name)
			groups = append(groups, realGroup)
		}
	}
	return tabs, orderIDs, groups
}

func tabsDragGroupsContiguous(groups []string) bool {
	seenClosed := make(map[string]bool)
	prev := ""
	for _, g := range groups {
		if g != prev {
			if prev != "" {
				seenClosed[prev] = true
			}
			if g != "" && seenClosed[g] {
				return false
			}
			prev = g
		}
	}
	return true
}

func (t *tabsBlankDragTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	var a tabsBlankAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	settingsBefore := t.shell.SettingsActive()

	switch a.Op {
	case "open_blank":
		id := t.shell.OpenBlankTab()
		t.tester.Frame()
		return tabsBlankReply{
			OK: id != "", CreatedID: id,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "replace_blank_terminal":
		blankID := t.shell.ActiveBlankTabID()
		if blankID == "" {
			blanks := t.shell.BlankTabIDs()
			if len(blanks) == 0 {
				return tabsBlankReply{OK: true}, nil
			}
			blankID = blanks[0]
			t.shell.ActivateBlankTab(blankID)
		}
		scope := deskBridgeFirstNonEmpty(a.Scope, "standalone")
		prof := desktop.LocalShellProfile{ID: "tear-sh", Label: "Tear Shell", Kind: termcontract.ShellBash, Command: []string{"bash"}}
		newID, err := t.shell.LaunchProfileTab(prof, scope, blankID)
		if err != nil {
			return tabsBlankReply{OK: false, Error: err.Error()}, nil
		}
		if scope == "standalone" {
			t.idToGroup[newID] = ""
		} else if g := t.idToGroup[blankID]; g != "" {
			t.idToGroup[newID] = g
		}
		delete(t.idToGroup, blankID)
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, CreatedID: newID,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "replace_blank_chat":
		blankID := t.shell.ActiveBlankTabID()
		if blankID == "" {
			blanks := t.shell.BlankTabIDs()
			if len(blanks) == 0 {
				return tabsBlankReply{OK: true}, nil
			}
			blankID = blanks[0]
			t.shell.ActivateBlankTab(blankID)
		}
		scope := deskBridgeFirstNonEmpty(a.Scope, "standalone")
		newID := t.shell.LaunchChatForScope(scope, blankID)
		if newID != "" && scope == "group" {
			if g := t.idToGroup[blankID]; g != "" {
				t.idToGroup[newID] = g
			}
		}
		delete(t.idToGroup, blankID)
		t.tester.Frame()
		return tabsBlankReply{
			OK: newID != "", CreatedID: newID,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "open_term_standalone":
		tab, err := t.shell.NewTab(ctx)
		if err != nil {
			return tabsBlankReply{OK: false, Error: err.Error()}, nil
		}
		title := t.nextUniqueTitle("Term")
		t.shell.Workspace().Manager().HandleTitle(tab.ActivePaneID, title)
		t.titleToID[title] = tab.ID
		t.idToTitle[tab.ID] = title
		t.idToGroup[tab.ID] = ""
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, CreatedID: tab.ID,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "open_term_group":
		proj, ws := t.projA, t.wsA
		if a.ProjectID == t.projB.ID {
			proj, ws = t.projB, t.wsB
		}
		id, err := t.shell.OpenTerminalTabForWorkspace(proj, ws, t.envLocal, "")
		if err != nil {
			return tabsBlankReply{OK: false, Error: err.Error()}, nil
		}
		if tab, ok := t.shell.Workspace().Manager().Tab(id); ok {
			title := t.nextUniqueTitle(proj.DisplayName)
			t.shell.Workspace().Manager().HandleTitle(tab.ActivePaneID, title)
			t.titleToID[title] = id
			t.idToTitle[id] = title
		}
		t.idToGroup[id] = proj.ID
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, CreatedID: id,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "open_chat":
		title := t.nextUniqueTitle("Chat")
		id := t.shell.OpenChatTab(title)
		if id != "" {
			t.titleToID[title] = id
			t.idToTitle[id] = title
			t.idToGroup[id] = ""
		}
		t.tester.Frame()
		return tabsBlankReply{
			OK: id != "", CreatedID: id,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "open_settings":
		t.shell.OpenSettings()
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "close_settings":
		t.shell.CloseSettings()
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, Closed: true,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "select_tab":
		id := a.TabID
		var ok bool
		switch {
		case id == settingsui.TabID:
			t.shell.OpenSettings()
			ok = true
		case strings.HasPrefix(id, "blank:"):
			ok = t.shell.ActivateBlankTab(id)
		case strings.HasPrefix(id, "chat:"):
			ok = t.shell.ActivateChatTab(id)
		default:
			t.shell.CloseSettings()
			ok = t.shell.SelectTab(id) == nil
		}
		t.tester.Frame()
		return tabsBlankReply{
			OK: ok, SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "close_tab":
		id := a.TabID
		var closed bool
		switch {
		case id == settingsui.TabID:
			t.shell.CloseSettings()
			closed = true
		case strings.HasPrefix(id, "blank:"):
			if t.bugMode == "allow_close_sole_blank" {
				closed = true
			} else {
				closed = t.shell.CloseBlankTab(id)
			}
			if closed {
				delete(t.idToGroup, id)
			}
		case strings.HasPrefix(id, "chat:"):
			closed = t.shell.CloseChatTab(id)
			if closed {
				delete(t.idToGroup, id)
			}
		default:
			err := t.shell.CloseTab(id)
			closed = err == nil
			if closed {
				delete(t.idToGroup, id)
			}
		}
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, Closed: closed,
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "close_active_pane":
		err := t.shell.CloseActivePane()
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, Closed: err == nil, Error: deskBridgeErrStr(err),
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "undo_close_tab":
		tab, err := t.shell.UndoCloseTab(ctx)
		if err == nil {
			title := t.nextUniqueTitle("Undo")
			t.shell.Workspace().Manager().HandleTitle(tab.ActivePaneID, title)
			t.titleToID[title] = tab.ID
			t.idToTitle[tab.ID] = title
			t.idToGroup[tab.ID] = ""
		}
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, CreatedID: tab.ID, Error: deskBridgeErrStr(err),
			SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "deactivate_all":
		_ = t.shell.DeactivateAllOptional(ctx)
		t.tester.Frame()
		return tabsBlankReply{
			OK:                   true,
			SettingsActiveBefore: settingsBefore,
			SettingsActiveAfter:  t.shell.SettingsActive(),
		}, nil

	case "move_tab":
		t.shell.MoveTab(a.TabID, a.TargetIndex, a.TargetGroupID)
		if a.TabID != "" && a.TabID != settingsui.TabID {
			t.idToGroup[a.TabID] = strings.TrimSpace(a.TargetGroupID)
		}
		t.tester.Frame()
		return tabsBlankReply{
			OK: true, SettingsActiveBefore: settingsBefore, SettingsActiveAfter: t.shell.SettingsActive(),
		}, nil

	case "drop_target_and_move":
		_, orderIDs, groups := t.renderedTabOrderLocked()
		const tabW = float32(120)
		rects := make([]kit.TabDropRect, 0, len(orderIDs))
		origIdx := -1
		origGroup := ""
		for i, id := range orderIDs {
			g := groups[i]
			var col s.Color
			hasCol := false
			if g == t.projA.ID {
				col, hasCol = kit.ParseHexColor(t.projA.BadgeColor)
			} else if g == t.projB.ID {
				col, hasCol = kit.ParseHexColor(t.projB.BadgeColor)
			}
			if id == a.TabID {
				origIdx = i
				origGroup = g
			}
			rects = append(rects, kit.TabDropRect{
				ID: id, GroupID: g, GroupColor: col, HasColor: hasCol,
				X: float32(i) * tabW, W: tabW,
			})
		}
		if origIdx < 0 || len(rects) <= 1 {
			return tabsBlankReply{OK: true, DropDeterministic: true}, nil
		}
		pointerX := a.PointerFrac * tabW
		res1 := kit.ComputeTabDropTarget(rects, a.TabID, pointerX)
		res2 := kit.ComputeTabDropTarget(rects, a.TabID, pointerX)
		if res1.Valid {
			t.shell.MoveTab(a.TabID, res1.TargetIndex, res1.TargetGroupID)
			if a.TabID != settingsui.TabID {
				t.idToGroup[a.TabID] = strings.TrimSpace(res1.TargetGroupID)
			}
			t.tester.Frame()
		}
		return tabsBlankReply{
			OK:                   true,
			DropValid:            res1.Valid,
			DropDeterministic:    res1 == res2,
			DropTargetIndex:      res1.TargetIndex,
			DropTargetGroupID:    res1.TargetGroupID,
			DropOrigIndex:        origIdx,
			DropOrigGroupID:      origGroup,
			DropRestLen:          len(rects) - 1,
			SettingsActiveBefore: settingsBefore,
			SettingsActiveAfter:  t.shell.SettingsActive(),
		}, nil

	default:
		return nil, fmt.Errorf("unknown tabs_blank_drag op %q", a.Op)
	}
}

func (t *tabsBlankDragTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()

	activeKind, activeID, totalTabs := deskBridgeActiveTabSummary(t.shell)
	termTabs := t.shell.Workspace().Tabs()
	termIDs := make([]string, 0, len(termTabs))
	openSet := make(map[string]bool, totalTabs)
	dupIDs := false
	addOpen := func(id string) {
		if openSet[id] {
			dupIDs = true
		}
		openSet[id] = true
	}
	for _, tab := range termTabs {
		termIDs = append(termIDs, tab.ID)
		addOpen(tab.ID)
	}
	chatIDs := nonNilSlice(t.shell.ChatTabIDs())
	for _, id := range chatIDs {
		addOpen(id)
	}
	blankIDs := nonNilSlice(t.shell.BlankTabIDs())
	for _, id := range blankIDs {
		addOpen(id)
	}
	if t.shell.SettingsOpen() {
		addOpen(settingsui.TabID)
	}

	renderedTabs, orderIDs, groups := t.renderedTabOrderLocked()
	nonSettingsGroups := make([]string, 0, len(groups))
	for i, id := range orderIDs {
		if id != settingsui.TabID {
			nonSettingsGroups = append(nonSettingsGroups, groups[i])
		}
	}

	activeTermDetached := false
	if activeKind == "terminal" {
		if activeTerm := t.shell.Workspace().ActiveTerminal(); activeTerm != nil {
			activeTermDetached = !activeTerm.Diagnostics().ViewAttached
		}
	}

	u, ow, sw, se := deskBridgeReactiveCounts(t.tester)
	return tabsBlankSnap{
		TotalTabs:          totalTabs,
		TermTabIDs:         termIDs,
		ChatTabIDs:         chatIDs,
		BlankTabIDs:        blankIDs,
		SettingsOpen:       t.shell.SettingsOpen(),
		SettingsActive:     t.shell.SettingsActive(),
		ActiveTabKind:      activeKind,
		ActiveTabID:        activeID,
		ActiveTermDetached: activeTermDetached,
		RenderedTabs:       renderedTabs,
		RenderedOrderIDs:   orderIDs,
		RenderedGroups:     groups,
		GroupsContiguous:   tabsDragGroupsContiguous(nonSettingsGroups),
		DuplicateTabIDs:    dupIDs,
		ActiveTabInOpenSet: activeID != "" && openSet[activeID],
		UndoStackLen:       t.shell.Workspace().Manager().UndoStack().Len(),
		BasicModeClean:     t.shell.ADEDiagnostics().BasicModeClean,
		UntrackedCount:     u,
		OwnedWritesCount:   ow,
		StoreWritesCount:   sw,
		StaticEffectsCount: se,
	}, nil
}

func (t *tabsBlankDragTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	if t.shell != nil {
		_ = t.shell.Close()
		t.shell = nil
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
