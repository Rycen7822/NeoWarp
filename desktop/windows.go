package desktop

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	appicons "github.com/Rycen7822/NeoWarp/assets/icons"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/egoist/mygo"
)

type transferTabKind uint8

const (
	transferTabTerminal transferTabKind = iota + 1
	transferTabChat
	transferTabBlank
)

type transferredTab struct {
	kind           transferTabKind
	tabID          string
	groupID        string
	termTab        *workspace.ExtractedWorkspaceTab
	termBinding    tabWorkspaceBinding
	hasTermBinding bool
	chatEntry      chatTabEntry
	chatSession    *chatui.SessionState
	chatBinding    tabWorkspaceBinding
	hasChatBinding bool
	chatDaemonLive bool
	blankEntry     blankTabEntry
}

type activeWindowDrag struct {
	src    *Shell
	target *Shell
	drop   kit.TabDropResult
}

// WindowManager coordinates same-process NeoWarp windows, shared host lifetimes,
// Chrome/Windows Terminal tab tear-off, and cross-window tab docking.
type WindowManager struct {
	mu            sync.Mutex
	baseCfg       ShellConfig
	shells        []*Shell
	sharedPTYHost *ptyhost.Manager
	sharedBudget  *session.BudgetManager
	sharedEdgeMgr *edge.Manager
	openWindowFn  func(sh *Shell, pos *mygo.Point, size *mygo.Size) (*mygo.Window, error)

	dragMu     sync.Mutex
	activeDrag *activeWindowDrag
}

func NewWindowManager(baseCfg ShellConfig) *WindowManager {
	wm := &WindowManager{baseCfg: baseCfg}
	wm.openWindowFn = wm.defaultOpenWindow
	return wm
}

func (wm *WindowManager) RegisterPrimary(sh *Shell) {
	if wm == nil || sh == nil {
		return
	}
	wm.mu.Lock()
	sh.winMgr = wm
	if sh.ownsPTYHost && sh.ptyHost != nil {
		wm.sharedPTYHost = sh.ptyHost
		sh.ownsPTYHost = false
	} else if wm.sharedPTYHost == nil && sh.ptyHost != nil {
		wm.sharedPTYHost = sh.ptyHost
	}
	if wm.sharedBudget == nil && sh.workspace != nil {
		wm.sharedBudget = sh.workspace.Budget()
	}
	if wm.sharedEdgeMgr == nil && sh.wb != nil && sh.wb.ade != nil {
		wm.sharedEdgeMgr = sh.wb.ade.EdgeManager()
	}
	wm.shells = append(wm.shells, sh)
	wm.mu.Unlock()
}

func (wm *WindowManager) HasOtherWindows(sh *Shell) bool {
	if wm == nil {
		return false
	}
	wm.mu.Lock()
	defer wm.mu.Unlock()
	for _, cur := range wm.shells {
		if cur != nil && cur != sh && !cur.closed.Load() {
			return true
		}
	}
	return false
}

func (wm *WindowManager) Shells() []*Shell {
	if wm == nil {
		return nil
	}
	wm.mu.Lock()
	defer wm.mu.Unlock()
	out := make([]*Shell, 0, len(wm.shells))
	for _, cur := range wm.shells {
		if cur != nil && !cur.closed.Load() {
			out = append(out, cur)
		}
	}
	return out
}

func (wm *WindowManager) Unregister(sh *Shell) {
	if wm == nil || sh == nil {
		return
	}
	var closePTY *ptyhost.Manager
	wm.mu.Lock()
	next := wm.shells[:0]
	for _, cur := range wm.shells {
		if cur != sh {
			next = append(next, cur)
		}
	}
	wm.shells = next
	if len(wm.shells) == 0 && wm.sharedPTYHost != nil {
		closePTY = wm.sharedPTYHost
		wm.sharedPTYHost = nil
	}
	wm.mu.Unlock()
	if closePTY != nil {
		closePTY.Close()
	}
}

func (wm *WindowManager) newSecondaryShell(anchor *Shell) (*Shell, error) {
	wm.mu.Lock()
	cfg := wm.baseCfg
	ptyMgr := wm.sharedPTYHost
	budget := wm.sharedBudget
	edgeMgr := wm.sharedEdgeMgr
	wm.mu.Unlock()

	cfg.SecondaryWindow = true
	cfg.incomingSwap = nil
	cfg.TerminalConn = nil
	if ptyMgr != nil {
		cfg.PTYHost = ptyMgr
	}
	if budget != nil {
		cfg.Budget = budget
	}
	if edgeMgr != nil {
		cfg.EdgeManager = edgeMgr
	}
	if anchor != nil {
		st := anchor.Settings()
		cfg.Settings = &st
		cfg.initialCustomThemes = anchor.CustomThemes()
		cfg.initialCustomThemesReady = true
		if cfg.ConfigStore == nil {
			cfg.ConfigStore = anchor.store
		}
		if cfg.CrashReporter == nil {
			cfg.CrashReporter = anchor.crashReporter
		}
		if cfg.DataDir == "" {
			cfg.DataDir = anchor.cfg.DataDir
		}
		if cfg.BootstrapDir == "" {
			cfg.BootstrapDir = anchor.cfg.BootstrapDir
		}
		if cfg.TerminalDir == "" {
			cfg.TerminalDir = anchor.cfg.TerminalDir
		}
	}

	sh, err := NewShell(cfg)
	if err != nil {
		return nil, err
	}
	sh.winMgr = wm
	wm.mu.Lock()
	wm.shells = append(wm.shells, sh)
	wm.mu.Unlock()
	return sh, nil
}

func (wm *WindowManager) defaultOpenWindow(sh *Shell, pos *mygo.Point, size *mygo.Size) (*mygo.Window, error) {
	opts, err := MainWindowOptions(sh)
	if err != nil {
		return nil, err
	}
	opts.Maximized = false
	opts.Hidden = false
	if size != nil {
		if size.Width >= 640 {
			opts.Width = size.Width
		}
		if size.Height >= 420 {
			opts.Height = size.Height
		}
	}
	if pos != nil {
		pt := *pos
		opts.Position = &pt
	} else {
		opts.Position = nil
	}
	win := mygo.NewWindow(opts)
	if iconPNG := appicons.AppIconPNG(); len(iconPNG) > 0 {
		_ = win.SetIcon(iconPNG)
	}
	sh.AttachWindow(win)
	win.OnClosed(func() {
		_ = sh.Close()
		wm.Unregister(sh)
	})
	win.Show()
	win.Focus()
	return win, nil
}

func (wm *WindowManager) preferredSizeAndOffsetPos(anchor *Shell, explicitPos *mygo.Point) (*mygo.Point, *mygo.Size) {
	var size *mygo.Size
	pos := explicitPos
	if anchor == nil {
		return pos, size
	}
	anchor.mu.RLock()
	win := anchor.win
	anchor.mu.RUnlock()
	if win == nil || win.IsDestroyed() {
		return pos, size
	}
	b := win.Bounds()
	if !win.IsMaximized() && b.Width >= 640 && b.Height >= 420 {
		size = &mygo.Size{Width: b.Width, Height: b.Height}
	}
	if pos == nil {
		pos = &mygo.Point{X: b.X + 36, Y: b.Y + 36}
	}
	return pos, size
}

// OpenNewWindow spawns a standalone NeoWarp window sharing backend hosts with existing windows.
func (wm *WindowManager) OpenNewWindow(anchor *Shell, pos *mygo.Point) (*Shell, error) {
	if wm == nil {
		return nil, fmt.Errorf("desktop: window manager unavailable")
	}
	dst, err := wm.newSecondaryShell(anchor)
	if err != nil {
		return nil, err
	}
	spec := dst.defaultLaunchSpec()
	if tab, oerr := dst.workspace.OpenTab(context.Background(), spec); oerr == nil {
		dst.insertTabInOrder(tab.ID, "")
		dst.syncActiveContextFromCurrentTab(false)
		dst.syncActiveTabMetadataMode(false)
		dst.bumpTabs()
	} else {
		dst.OpenBlankTab()
	}
	winPos, winSize := wm.preferredSizeAndOffsetPos(anchor, pos)
	if wm.openWindowFn != nil {
		if _, werr := wm.openWindowFn(dst, winPos, winSize); werr != nil {
			_ = dst.Close()
			wm.Unregister(dst)
			return nil, werr
		}
	}
	return dst, nil
}

// TearOutTab detaches tabID from src into a brand-new window without restarting its PTY or chat session.
func (wm *WindowManager) TearOutTab(
	src *Shell,
	tabID string,
	grabOffsetX float32,
	startInteractiveDrag bool,
) (*Shell, error) {
	if wm == nil || src == nil {
		return nil, fmt.Errorf("desktop: window manager unavailable")
	}
	if !src.CanTearOutTab(tabID) {
		return nil, fmt.Errorf("desktop: tab %q cannot be torn out", tabID)
	}
	tr, err := src.extractTransferTab(tabID, false)
	if err != nil {
		return nil, err
	}
	dst, err := wm.newSecondaryShell(src)
	if err != nil {
		_, _ = src.adoptTransferTab(tr, -1, tr.groupID)
		return nil, err
	}
	if _, err := dst.adoptTransferTab(tr, 0, tr.groupID); err != nil {
		_ = dst.Close()
		wm.Unregister(dst)
		_, _ = src.adoptTransferTab(tr, -1, tr.groupID)
		return nil, err
	}

	winPos, winSize := wm.computeTearOutPlacement(src, grabOffsetX, startInteractiveDrag)
	if wm.openWindowFn != nil {
		if _, werr := wm.openWindowFn(dst, winPos, winSize); werr != nil {
			if back, berr := dst.extractTransferTab(dst.soleDetachableTabID(), true); berr == nil {
				_, _ = src.adoptTransferTab(back, -1, back.groupID)
			}
			_ = dst.Close()
			wm.Unregister(dst)
			return nil, werr
		}
	}

	if startInteractiveDrag && primaryMouseButtonDown() {
		wm.runWindowDragForDock(dst)
	}
	return dst, nil
}

func (wm *WindowManager) computeTearOutPlacement(
	src *Shell,
	grabOffsetX float32,
	useCursor bool,
) (*mygo.Point, *mygo.Size) {
	pos, size := wm.preferredSizeAndOffsetPos(src, nil)
	if !useCursor {
		return pos, size
	}
	src.mu.RLock()
	hasWin := src.win != nil && !src.win.IsDestroyed()
	ruler := src.tokens.Ruler
	zoom := float32(1)
	if src.uiZoomSig != nil {
		if z := src.uiZoomSig.Peek(); z > 0 {
			zoom = z
		}
	}
	src.mu.RUnlock()
	if !hasWin {
		return pos, size
	}
	cursor := mygo.Screen.CursorScreenPoint()
	tabOffset := int(max(grabOffsetX, 24) * zoom)
	barMid := max(int(float32(kit.WindowTitleBarHeight(ruler))*zoom)/2, 16)
	x := cursor.X - tabOffset - 48
	y := cursor.Y - barMid
	w := DefaultWindowWidth
	h := DefaultWindowHeight
	if size != nil {
		w, h = size.Width, size.Height
	}
	if disp := mygo.Screen.DisplayNearestPoint(cursor); disp.WorkArea.Width > 0 && disp.WorkArea.Height > 0 {
		wa := disp.WorkArea
		if x+w > wa.X+wa.Width {
			x = max(wa.X, wa.X+wa.Width-w)
		}
		if x < wa.X {
			x = wa.X
		}
		if y+h > wa.Y+wa.Height {
			y = max(wa.Y, wa.Y+wa.Height-h)
		}
		if y < wa.Y {
			y = wa.Y
		}
	}
	return &mygo.Point{X: x, Y: y}, size
}

// DragSingleTab starts an interactive OS move for a single-tab window and docks it if dropped onto another window.
func (wm *WindowManager) DragSingleTab(sh *Shell) {
	if wm == nil || sh == nil || sh.totalOpenTabs() != 1 {
		return
	}
	if !primaryMouseButtonDown() {
		return
	}
	wm.runWindowDragForDock(sh)
}

func (wm *WindowManager) runWindowDragForDock(dragSh *Shell) {
	if wm == nil || dragSh == nil {
		return
	}
	dragSh.mu.RLock()
	win := dragSh.win
	dragSh.mu.RUnlock()
	if win == nil || win.IsDestroyed() {
		return
	}

	wm.dragMu.Lock()
	if wm.activeDrag != nil {
		wm.dragMu.Unlock()
		return
	}
	wm.activeDrag = &activeWindowDrag{src: dragSh}
	wm.dragMu.Unlock()

	offMove := win.OnMove(func() {
		wm.updateWindowDragHover(dragSh)
	})
	win.StartDrag()
	if offMove != nil {
		offMove()
	}

	wm.updateWindowDragHover(dragSh)
	target, drop := wm.finishWindowDragHover(dragSh)
	if target != nil && target != dragSh && dragSh.totalOpenTabs() == 1 {
		if soleID := dragSh.soleDetachableTabID(); soleID != "" {
			_ = wm.MergeTabIntoWindow(dragSh, target, soleID, drop.TargetIndex, drop.TargetGroupID)
		}
	}
}

func (wm *WindowManager) updateWindowDragHover(dragSh *Shell) {
	cursor := mygo.Screen.CursorScreenPoint()
	var hitTarget *Shell
	var hitDrop kit.TabDropResult

	for _, cand := range wm.Shells() {
		if cand == dragSh {
			continue
		}
		cand.mu.RLock()
		cwin := cand.win
		ruler := cand.tokens.Ruler
		zoom := float32(1)
		if cand.uiZoomSig != nil {
			if z := cand.uiZoomSig.Peek(); z > 0 {
				zoom = z
			}
		}
		cand.mu.RUnlock()
		if cwin == nil || cwin.IsDestroyed() || cwin.IsMinimized() || !cwin.IsVisible() {
			continue
		}
		b := cwin.Bounds()
		barH := int(float32(kit.WindowTitleBarHeight(ruler)) * zoom)
		if barH < 32 {
			barH = 32
		}
		if cursor.X < b.X || cursor.X > b.X+b.Width || cursor.Y < b.Y-12 || cursor.Y > b.Y+barH+24 {
			continue
		}
		localX := float32(cursor.X-b.X) / zoom
		res := cand.tabBarDrop.SetExternalHover(localX)
		hitTarget = cand
		hitDrop = res
		break
	}

	wm.dragMu.Lock()
	ad := wm.activeDrag
	var prevTarget *Shell
	if ad != nil && ad.src == dragSh {
		prevTarget = ad.target
		ad.target = hitTarget
		ad.drop = hitDrop
	}
	wm.dragMu.Unlock()

	if prevTarget != nil && prevTarget != hitTarget {
		prevTarget.tabBarDrop.ClearExternalHover()
	}
}

func (wm *WindowManager) finishWindowDragHover(dragSh *Shell) (*Shell, kit.TabDropResult) {
	wm.dragMu.Lock()
	var target *Shell
	var drop kit.TabDropResult
	if wm.activeDrag != nil && wm.activeDrag.src == dragSh {
		target = wm.activeDrag.target
		drop = wm.activeDrag.drop
		wm.activeDrag = nil
	}
	wm.dragMu.Unlock()
	for _, sh := range wm.Shells() {
		sh.tabBarDrop.ClearExternalHover()
	}
	return target, drop
}

// MergeTabIntoWindow moves tabID from src into dst and closes src if it has no remaining tabs.
func (wm *WindowManager) MergeTabIntoWindow(
	src, dst *Shell,
	tabID string,
	targetIndex int,
	targetGroupID string,
) error {
	if wm == nil || src == nil || dst == nil || src == dst {
		return fmt.Errorf("desktop: invalid merge target")
	}
	tr, err := src.extractTransferTab(tabID, true)
	if err != nil {
		return err
	}
	if _, err := dst.adoptTransferTab(tr, targetIndex, targetGroupID); err != nil {
		_, _ = src.adoptTransferTab(tr, -1, tr.groupID)
		return err
	}
	dst.mu.RLock()
	dstWin := dst.win
	dst.mu.RUnlock()
	if dstWin != nil && !dstWin.IsDestroyed() {
		dstWin.Show()
		dstWin.Focus()
	}
	if src.totalOpenTabs() == 0 {
		src.forceClose.Store(true)
		src.mu.RLock()
		srcWin := src.win
		src.mu.RUnlock()
		if srcWin != nil && !srcWin.IsDestroyed() {
			srcWin.Close()
		} else {
			_ = src.Close()
			wm.Unregister(src)
		}
	}
	return nil
}

func (sh *Shell) CanTearOutTab(tabID string) bool {
	if sh == nil || sh.winMgr == nil || strings.TrimSpace(tabID) == "" ||
		tabID == settingsui.TabID || tabID == factoryTabID {
		return false
	}
	return sh.totalOpenTabs() > 1
}

func (sh *Shell) activeDetachableTabID() string {
	if sh.SettingsActive() || sh.FactoryTabActive() {
		return ""
	}
	if blankID := sh.ActiveBlankTabID(); blankID != "" {
		return blankID
	}
	if chatID := sh.ActiveChatTabID(); chatID != "" {
		return chatID
	}
	if sh.workspace != nil {
		return sh.workspace.ActiveTabID()
	}
	return ""
}

func (sh *Shell) soleDetachableTabID() string {
	if sh == nil || sh.totalOpenTabs() != 1 {
		return ""
	}
	if (sh.settingsState != nil && sh.settingsState.IsOpen()) || sh.FactoryTabOpen() {
		return ""
	}
	if sh.blankTabs != nil {
		if list := sh.blankTabs.Peek(); len(list) == 1 {
			return list[0].ID
		}
	}
	if sh.chatTabs != nil {
		if list := sh.chatTabs.Peek(); len(list) == 1 {
			return list[0].ID
		}
	}
	if sh.workspace != nil {
		if tabs := sh.workspace.Tabs(); len(tabs) == 1 {
			return tabs[0].ID
		}
	}
	return ""
}

func (sh *Shell) extractTransferTab(tabID string, allowEmpty bool) (*transferredTab, error) {
	if strings.TrimSpace(tabID) == "" || tabID == settingsui.TabID || tabID == factoryTabID {
		return nil, fmt.Errorf("desktop: tab %q is not transferable", tabID)
	}
	if !allowEmpty && sh.totalOpenTabs() <= 1 {
		return nil, fmt.Errorf("desktop: cannot tear out sole tab %q", tabID)
	}

	if strings.HasPrefix(tabID, blankTabPrefix) {
		entries := sh.blankTabs.Peek()
		entry, idx, ok := findBlankTab(entries, tabID)
		if !ok {
			return nil, fmt.Errorf("desktop: blank tab %q not found", tabID)
		}
		next := make([]blankTabEntry, 0, len(entries)-1)
		next = append(next, entries[:idx]...)
		next = append(next, entries[idx+1:]...)
		removedOrderIdx := sh.removeTabFromOrder(tabID)
		sh.blankTabs.Set(next)
		if sh.activeBlankTab.Peek() == tabID {
			sh.activeBlankTab.Set("")
			if !allowEmpty || sh.totalOpenTabs() > 0 {
				sh.activateAdjacentAfterClose(removedOrderIdx)
			}
		}
		sh.bumpTabs()
		return &transferredTab{
			kind:       transferTabBlank,
			tabID:      entry.ID,
			groupID:    entry.ProjectID,
			blankEntry: entry,
		}, nil
	}

	if strings.HasPrefix(tabID, chatTabPrefix) {
		entries := sh.chatTabs.Peek()
		entry, idx, ok := findChatTab(entries, tabID)
		if !ok {
			return nil, fmt.Errorf("desktop: chat tab %q not found", tabID)
		}
		next := make([]chatTabEntry, 0, len(entries)-1)
		next = append(next, entries[:idx]...)
		next = append(next, entries[idx+1:]...)
		removedOrderIdx := sh.removeTabFromOrder(tabID)
		sh.chatTabs.Set(next)

		var sess *chatui.SessionState
		daemonLive := false
		detachedSession := false
		if sh.wb != nil && sh.wb.ade != nil {
			daemonLive = sh.wb.ade.DaemonClient() != nil
			if !sh.isChatSessionReferencedLocked(entry.SessionID) {
				sess = sh.wb.ade.ExtractChatSession(entry.SessionID)
				detachedSession = true
			} else {
				sess = sh.wb.ade.ChatSession(entry.SessionID)
			}
		}
		if detachedSession {
			if sess != nil {
				pendingChatUI.drop(sess)
			}
			sh.detachChatSwarmLocal(entry.SessionID)
			sh.deleteCanvasGens(entry.SessionID)
			sh.deleteSlashIndexForSession(entry.SessionID)
		}
		binding, hasBinding := sh.chatSessionBinding(entry.SessionID)
		sh.deleteChatSessionBinding(entry.SessionID)
		sh.syncOpenChatsToSidebar()
		if sh.activeChatTab.Peek() == tabID {
			sh.activeChatTab.Set("")
			if !allowEmpty || sh.totalOpenTabs() > 0 {
				sh.activateAdjacentAfterClose(removedOrderIdx)
			}
		}
		sh.syncBotHomeOpenIndicators()
		sh.bumpTabs()
		return &transferredTab{
			kind:           transferTabChat,
			tabID:          entry.ID,
			groupID:        entry.ProjectID,
			chatEntry:      entry,
			chatSession:    sess,
			chatBinding:    binding,
			hasChatBinding: hasBinding,
			chatDaemonLive: daemonLive,
		}, nil
	}

	if sh.workspace == nil {
		return nil, fmt.Errorf("desktop: workspace unavailable")
	}
	var extractedPaneIDs []string
	if tab, exists := sh.workspace.Manager().Tab(tabID); exists {
		extractedPaneIDs = collectPaneIDs(tab.Root)
	}
	termTab, err := sh.workspace.ExtractTab(tabID)
	if err != nil {
		return nil, err
	}
	for _, pid := range extractedPaneIDs {
		sh.stopPaneSwarm(pid)
	}
	binding, hasBinding := sh.terminalTabBinding(tabID)
	sh.deleteTerminalTabBinding(tabID)
	removedOrderIdx := sh.removeTabFromOrder(tabID)
	if sh.totalOpenTabs() > 0 {
		if !sh.SettingsActive() && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
			if len(sh.workspace.Tabs()) == 0 {
				sh.activateAdjacentAfterClose(removedOrderIdx)
			}
		}
		sh.syncActiveContextFromCurrentTab(false)
		sh.syncActiveTabMetadataMode(false)
		sh.syncFindActivePane()
		sh.bumpTabs()
		if !sh.SettingsActive() && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
			sh.postUI(sh.focusActiveTerminal)
		}
	} else if !allowEmpty {
		sh.ensureBlankTabIfEmpty()
	} else {
		sh.bumpTabs()
	}
	return &transferredTab{
		kind:           transferTabTerminal,
		tabID:          tabID,
		groupID:        binding.ProjectID,
		termTab:        termTab,
		termBinding:    binding,
		hasTermBinding: hasBinding,
	}, nil
}

func (sh *Shell) isChatSessionReferencedLocked(sessionID string) bool {
	return sh.splitChatID == sessionID
}

func (sh *Shell) adoptTransferTab(tr *transferredTab, targetIndex int, targetGroupID string) (string, error) {
	if tr == nil {
		return "", fmt.Errorf("desktop: nil transferred tab")
	}
	switch tr.kind {
	case transferTabBlank:
		entry := tr.blankEntry
		if _, _, exists := findBlankTab(sh.blankTabs.Peek(), entry.ID); exists {
			entry.ID = fmt.Sprintf("%s%d", blankTabPrefix, sh.blankSeq.Add(1))
		}
		cur := append([]blankTabEntry(nil), sh.blankTabs.Peek()...)
		cur = append(cur, entry)
		sh.blankTabs.Set(cur)
		sh.insertTabInOrder(entry.ID, entry.ProjectID)
		if targetIndex >= 0 {
			sh.MoveTab(entry.ID, targetIndex, targetGroupID)
		}
		sh.ActivateBlankTab(entry.ID)
		return entry.ID, nil

	case transferTabChat:
		entry := tr.chatEntry
		if sh.wb != nil && sh.wb.ade != nil && tr.chatSession != nil {
			sh.wb.ade.AdoptChatSession(tr.chatSession)
		}
		if tr.hasChatBinding {
			sh.setChatSessionBinding(entry.SessionID, tr.chatBinding)
		}
		cur := append([]chatTabEntry(nil), sh.chatTabs.Peek()...)
		if _, _, exists := findChatTab(cur, entry.ID); !exists {
			cur = append(cur, entry)
			sh.chatTabs.Set(cur)
		}
		sh.syncOpenChatsToSidebar()
		sh.insertTabInOrder(entry.ID, entry.ProjectID)
		if targetIndex >= 0 {
			sh.MoveTab(entry.ID, targetIndex, targetGroupID)
		}
		sh.ActivateChatTab(entry.ID)
		if tr.chatDaemonLive && sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonClient() == nil {
			go func() {
				ctx, cancel := context.WithTimeout(sh.lifeCtx, 3*time.Second)
				defer cancel()
				if _, derr := sh.wb.ade.ConnectDaemon(ctx, nil); derr == nil {
					if sess := sh.wb.ade.ChatSession(entry.SessionID); sess != nil {
						sh.hydrateChatHistoryAsync(sess)
					}
				}
			}()
		}
		return entry.ID, nil

	case transferTabTerminal:
		if sh.workspace == nil {
			return "", fmt.Errorf("desktop: workspace unavailable")
		}
		tab, err := sh.workspace.AdoptTab(tr.termTab, true)
		if err != nil {
			return "", err
		}
		if tr.hasTermBinding {
			sh.setTerminalTabBinding(tab.ID, tr.termBinding)
		}
		sh.settingsState.Active.Set(false)
		if sh.activeChatTab != nil {
			sh.activeChatTab.Set("")
		}
		if sh.activeBlankTab != nil {
			sh.activeBlankTab.Set("")
		}
		sh.insertTabInOrder(tab.ID, tr.termBinding.ProjectID)
		if targetIndex >= 0 {
			sh.MoveTab(tab.ID, targetIndex, targetGroupID)
		}
		sh.syncActiveContextFromCurrentTab(false)
		sh.syncActiveTabMetadataMode(false)
		sh.syncFindActivePane()
		sh.bumpTabs()
		sh.postUI(sh.focusActiveTerminal)
		return tab.ID, nil

	default:
		return "", fmt.Errorf("desktop: unknown transfer tab kind %d", tr.kind)
	}
}

func (sh *Shell) OpenNewWindow() {
	if sh == nil || sh.winMgr == nil {
		return
	}
	_, _ = sh.winMgr.OpenNewWindow(sh, nil)
}

func (sh *Shell) MoveActiveTabToNewWindow() {
	if sh == nil || sh.winMgr == nil {
		return
	}
	tabID := sh.activeDetachableTabID()
	if !sh.CanTearOutTab(tabID) {
		return
	}
	_, _ = sh.winMgr.TearOutTab(sh, tabID, 0, false)
}
