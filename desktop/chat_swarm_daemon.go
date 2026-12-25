package desktop

import (
	"context"
	"os"
	"strings"
	"time"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

const paneSwarmKeyPrefix = "pane:"

type paneSwarmEntry struct {
	appDataRoot       string
	providerSessionID string
	watcher           *swarmcore.Watcher
	cancel            context.CancelFunc
	discoverCancel    context.CancelFunc
	agyCmdSeen        bool
}

func paneSwarmKey(paneID string) string {
	id := strings.TrimSpace(paneID)
	if id == "" {
		return ""
	}
	return paneSwarmKeyPrefix + id
}

func (sh *Shell) swarmStateFor(key string) *swarmui.PanelState {
	k := strings.TrimSpace(key)
	if sh == nil || k == "" {
		return nil
	}
	sh.swarmMu.Lock()
	defer sh.swarmMu.Unlock()
	if sh.swarmStates == nil {
		sh.swarmStates = make(map[string]*swarmui.PanelState)
	}
	if st, ok := sh.swarmStates[k]; ok {
		return st
	}
	st := swarmui.NewPanelState(k)
	sh.swarmStates[k] = st
	return st
}

func (sh *Shell) swarmStateIfExists(key string) *swarmui.PanelState {
	k := strings.TrimSpace(key)
	if sh == nil || k == "" {
		return nil
	}
	sh.swarmMu.Lock()
	defer sh.swarmMu.Unlock()
	return sh.swarmStates[k]
}

func (sh *Shell) bumpSwarmHint() {
	if sh == nil || sh.swarmHintRev == nil {
		return
	}
	sh.swarmHintRev.Set(sh.swarmHintRev.Peek() + 1)
}

func (sh *Shell) isSwarmKeyCurrentlyActive(key string) bool {
	if sh == nil || strings.TrimSpace(key) == "" {
		return false
	}
	if strings.HasPrefix(key, paneSwarmKeyPrefix) {
		paneID := strings.TrimPrefix(key, paneSwarmKeyPrefix)
		if sh.activeChatTab != nil && strings.TrimSpace(sh.activeChatTab.Peek()) != "" {
			return false
		}
		return sh.workspace != nil && strings.TrimSpace(sh.workspace.ActivePaneID()) == paneID
	}
	if sh.activeChatTab != nil {
		if tabID := strings.TrimSpace(sh.activeChatTab.Peek()); tabID != "" {
			if sess := sh.ChatSessionForTab(tabID); sess != nil && sess.SessionID == key {
				return true
			}
		}
	}
	if sess := sh.SplitChatSession(); sess != nil && sess.SessionID == key {
		return true
	}
	return false
}

func (sh *Shell) maybeAutoOpenSwarmSidebarOnUI(key string, snap swarmcore.Snapshot) {
	if sh == nil || !snap.HasSwarm || snap.Status != swarmcore.StatusLive {
		return
	}
	if !sh.isSwarmKeyCurrentlyActive(key) {
		return
	}
	sh.swarmMu.Lock()
	if sh.swarmAutoOpened == nil {
		sh.swarmAutoOpened = make(map[string]bool)
	}
	already := sh.swarmAutoOpened[key]
	if !already {
		sh.swarmAutoOpened[key] = true
	}
	sh.swarmMu.Unlock()
	if already {
		return
	}
	if sh.rightBoardOpen != nil && !sh.rightBoardOpen.Peek() {
		sh.OpenRightSidebar(RightSubagent)
	}
}

func (sh *Shell) handleSwarmEvent(sessionID string, snap swarmcore.Snapshot) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" {
		return
	}
	st := sh.swarmStateFor(sid)
	if st == nil {
		return
	}
	if snap.HasSwarm {
		sh.ensureSwarmWatchAsync(sid)
	}
	sh.postUI(func() {
		st.ApplySnapshot(snap)
		sh.bumpSwarmHint()
		sh.maybeAutoOpenSwarmSidebarOnUI(sid, snap)
		if worker := strings.TrimSpace(st.SelectedWorker.Peek()); worker != "" {
			sh.fetchSwarmWorkerTranscriptAsync(sid, worker)
		}
	})
}

func (sh *Shell) ensureSwarmWatchIfAntigravity(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sess := sh.wb.ade.ChatSession(sid)
	if sess == nil {
		return
	}
	agent := strings.ToLower(strings.TrimSpace(sess.AgentID.Peek()))
	if agent == "agy" || agent == "antigravity" {
		sh.ensureSwarmWatchAsync(sid)
	}
}

func (sh *Shell) ensureSwarmWatchAsync(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.swarmMu.Lock()
	if sh.swarmWatched == nil {
		sh.swarmWatched = make(map[string]bool)
	}
	if sh.swarmWatched[sid] {
		sh.swarmMu.Unlock()
		return
	}
	sh.swarmWatched[sid] = true
	sh.swarmMu.Unlock()

	st := sh.swarmStateFor(sid)
	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			sh.swarmMu.Lock()
			delete(sh.swarmWatched, sid)
			sh.swarmMu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var snap swarmcore.Snapshot
		err := client.Call(ctx, rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": sid}, &snap)
		if err != nil {
			sh.swarmMu.Lock()
			delete(sh.swarmWatched, sid)
			sh.swarmMu.Unlock()
			return
		}
		if snap.HasSwarm && st != nil {
			sh.postUI(func() {
				st.ApplySnapshot(snap)
				sh.bumpSwarmHint()
				sh.maybeAutoOpenSwarmSidebarOnUI(sid, snap)
			})
		}
	}()
}

func (sh *Shell) fetchSwarmWorkerTranscriptAsync(sessionID, memberName string) {
	sid := strings.TrimSpace(sessionID)
	worker := strings.TrimSpace(memberName)
	if sh == nil || sid == "" || worker == "" || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	st := sh.swarmStateFor(sid)
	if st == nil {
		return
	}
	sh.swarmMu.Lock()
	if sh.swarmWorkerGen == nil {
		sh.swarmWorkerGen = make(map[string]uint64)
	}
	sh.swarmWorkerGen[sid]++
	gen := sh.swarmWorkerGen[sid]
	sh.swarmMu.Unlock()

	sh.postUI(func() {
		if strings.EqualFold(st.SelectedWorker.Peek(), worker) {
			st.WorkerLoading.Set(true)
		}
	})

	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			sh.postUI(func() { st.WorkerLoading.Set(false) })
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		var page swarmcore.WorkerTranscriptPage
		err := client.Call(ctx, rpcv1.MethodChatSwarmWorkerTranscript, map[string]any{
			"session_id": sid,
			"worker_id":  worker,
			"after_step": -1,
			"limit":      250,
		}, &page)

		sh.swarmMu.Lock()
		stale := sh.swarmWorkerGen[sid] != gen
		sh.swarmMu.Unlock()
		if stale {
			return
		}
		sh.postUI(func() {
			st.WorkerLoading.Set(false)
			if err == nil && strings.EqualFold(st.SelectedWorker.Peek(), worker) {
				st.WorkerTranscript.Set(page)
			}
		})
	}()
}

func (sh *Shell) swarmPanelActions(sessionID string) swarmui.Actions {
	sid := strings.TrimSpace(sessionID)
	return swarmui.Actions{
		OnSelectWorker: func(memberName string) {
			sh.fetchSwarmWorkerTranscriptAsync(sid, memberName)
		},
		OnRefreshWorker: func(memberName string) {
			sh.fetchSwarmWorkerTranscriptAsync(sid, memberName)
		},
		OnExportSVG: func(svgContent string) {
			if strings.TrimSpace(svgContent) == "" {
				return
			}
			sh.copyToClipboard(svgContent)
		},
		OnOpenURL: func(dest string) {
			if ui.SafeToOpen(dest) {
				if c := ui.Current(); c != nil {
					c.OpenURL(dest)
				}
			}
		},
	}
}

func (sh *Shell) paneSwarmPanelActions(paneID string) swarmui.Actions {
	pid := strings.TrimSpace(paneID)
	return swarmui.Actions{
		OnSelectWorker: func(memberName string) {
			sh.fetchPaneSwarmWorkerTranscriptAsync(pid, memberName)
		},
		OnRefreshWorker: func(memberName string) {
			sh.fetchPaneSwarmWorkerTranscriptAsync(pid, memberName)
		},
		OnExportSVG: func(svgContent string) {
			if strings.TrimSpace(svgContent) == "" {
				return
			}
			sh.copyToClipboard(svgContent)
		},
		OnOpenURL: func(dest string) {
			if ui.SafeToOpen(dest) {
				if c := ui.Current(); c != nil {
					c.OpenURL(dest)
				}
			}
		},
	}
}

func (sh *Shell) activeSwarmContext() (sess *chatui.SessionState, paneID string) {
	if sh == nil {
		return nil, ""
	}
	if sh.activeChatTab != nil {
		if tabID := strings.TrimSpace(sh.activeChatTab.Peek()); tabID != "" {
			if s := sh.ChatSessionForTab(tabID); s != nil {
				return s, ""
			}
		}
	}
	if s := sh.SplitChatSession(); s != nil {
		return s, ""
	}
	if sh.workspace != nil {
		if pid := strings.TrimSpace(sh.workspace.ActivePaneID()); pid != "" {
			return nil, pid
		}
	}
	return nil, ""
}

func (sh *Shell) attachPaneSwarmFromTranscript(paneID, transcriptPath string) {
	root, sid, ok := swarmcore.ExtractSwarmRefFromTranscriptPath(transcriptPath)
	if !ok {
		return
	}
	sh.attachPaneSwarmWatcher(paneID, root, sid, swarmcore.ResolveOptions{
		ProviderSessionID: sid,
		AppDataDir:        root,
	})
}

func (sh *Shell) attachPaneSwarmWatcher(paneID, appDataRoot, providerSessionID string, resolveOpts swarmcore.ResolveOptions) {
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	if sh == nil || sh.closed.Load() || key == "" || strings.TrimSpace(providerSessionID) == "" {
		return
	}
	if resolveOpts.ProviderSessionID == "" {
		resolveOpts.ProviderSessionID = providerSessionID
	}
	if resolveOpts.AppDataDir == "" && strings.TrimSpace(appDataRoot) != "" {
		resolveOpts.AppDataDir = appDataRoot
	}

	var prevWatcher *swarmcore.Watcher
	var prevCancel context.CancelFunc
	var prevDiscoverCancel context.CancelFunc

	sh.swarmMu.Lock()
	if sh.paneSwarmWatchers == nil {
		sh.paneSwarmWatchers = make(map[string]*paneSwarmEntry)
	}
	entry := sh.paneSwarmWatchers[key]
	if entry != nil && entry.watcher != nil && entry.appDataRoot == appDataRoot && entry.providerSessionID == providerSessionID {
		w := entry.watcher
		sh.swarmMu.Unlock()
		w.Nudge()
		return
	}
	agySeen := false
	if entry != nil {
		agySeen = entry.agyCmdSeen
		prevWatcher = entry.watcher
		prevCancel = entry.cancel
		prevDiscoverCancel = entry.discoverCancel
	}
	parentCtx := sh.lifeCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	wctx, wcancel := context.WithCancel(parentCtx)
	st := sh.swarmStates[key]
	if st == nil {
		if sh.swarmStates == nil {
			sh.swarmStates = make(map[string]*swarmui.PanelState)
		}
		st = swarmui.NewPanelState(key)
		sh.swarmStates[key] = st
	}
	w := swarmcore.NewWatcher(swarmcore.WatcherConfig{
		Resolve: resolveOpts,
		OnSnapshot: func(snap swarmcore.Snapshot) {
			sh.postUI(func() {
				st.ApplySnapshot(snap)
				sh.bumpSwarmHint()
				sh.maybeAutoOpenSwarmSidebarOnUI(key, snap)
				if worker := strings.TrimSpace(st.SelectedWorker.Peek()); worker != "" {
					sh.fetchPaneSwarmWorkerTranscriptAsync(pid, worker)
				}
			})
		},
	})
	sh.paneSwarmWatchers[key] = &paneSwarmEntry{
		appDataRoot:       appDataRoot,
		providerSessionID: providerSessionID,
		watcher:           w,
		cancel:            wcancel,
		agyCmdSeen:        agySeen,
	}
	sh.swarmMu.Unlock()

	if prevDiscoverCancel != nil {
		prevDiscoverCancel()
	}
	if prevCancel != nil {
		prevCancel()
	}
	if prevWatcher != nil {
		prevWatcher.Stop()
	}
	w.Start(wctx)
	w.Nudge()
}

func (sh *Shell) buildPaneSwarmDiscoverOptions(paneID, cwd string, allowFallback bool) swarmcore.WorkspaceDiscoverOptions {
	opts := swarmcore.WorkspaceDiscoverOptions{
		WorkspaceDir:      strings.TrimSpace(cwd),
		AllowFallbackLive: allowFallback,
	}
	if h, err := os.UserHomeDir(); err == nil {
		opts.UserHome = h
	}
	if sh == nil || sh.workspace == nil {
		return opts
	}
	if opts.WorkspaceDir == "" {
		opts.WorkspaceDir = strings.TrimSpace(sh.workspace.PaneCWD(paneID))
	}
	paneSess := sh.workspace.SessionForPane(paneID)
	if paneSess == nil {
		return opts
	}
	spec := paneSess.Spec()
	if wsl := strings.TrimSpace(spec.WSLDistro); wsl != "" {
		opts.WSLDistro = wsl
		opts.WSLChecker = termBackWSLCheckerFactory()
		if strings.HasPrefix(opts.WorkspaceDir, "/home/") {
			parts := strings.Split(strings.TrimPrefix(opts.WorkspaceDir, "/"), "/")
			if len(parts) >= 2 {
				opts.WSLHome = "/" + parts[0] + "/" + parts[1]
			}
		}
	}
	envMap := parseEnvSlice(spec.Env)
	if g := strings.TrimSpace(envMap["GEMINI_DIR"]); g != "" {
		opts.AccountHome = g
	}
	return opts
}

func (sh *Shell) onTerminalCommandSubmitted(paneID, cmd, cwd string) {
	if sh == nil || sh.closed.Load() || !swarmcore.IsAgyCLICommand(cmd) {
		return
	}
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	if key == "" {
		return
	}
	parentCtx := sh.lifeCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	dctx, dcancel := context.WithCancel(parentCtx)

	var prevDiscoverCancel context.CancelFunc
	sh.swarmMu.Lock()
	if sh.paneSwarmWatchers == nil {
		sh.paneSwarmWatchers = make(map[string]*paneSwarmEntry)
	}
	entry := sh.paneSwarmWatchers[key]
	if entry == nil {
		entry = &paneSwarmEntry{}
		sh.paneSwarmWatchers[key] = entry
	}
	entry.agyCmdSeen = true
	prevDiscoverCancel = entry.discoverCancel
	entry.discoverCancel = dcancel
	sh.swarmMu.Unlock()

	if prevDiscoverCancel != nil {
		prevDiscoverCancel()
	}

	go func() {
		defer dcancel()
		probe := func() bool {
			opts := sh.buildPaneSwarmDiscoverOptions(pid, cwd, true)
			root, sid, ok := swarmcore.DiscoverActiveSwarmForWorkspace(dctx, opts)
			if !ok {
				return false
			}
			sh.attachPaneSwarmWatcher(pid, root, sid, swarmcore.ResolveOptions{
				ProviderSessionID: sid,
				AppDataDir:        root,
				WSLDistro:         opts.WSLDistro,
				WSLHome:           opts.WSLHome,
				WSLChecker:        opts.WSLChecker,
			})
			return true
		}
		if probe() {
			return
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-dctx.Done():
				return
			case <-ticker.C:
				if probe() {
					return
				}
			}
		}
	}()
}

func (sh *Shell) onTerminalCommandFinished(paneID string) {
	key := paneSwarmKey(paneID)
	if sh == nil || key == "" {
		return
	}
	var cancel context.CancelFunc
	sh.swarmMu.Lock()
	if entry := sh.paneSwarmWatchers[key]; entry != nil {
		cancel = entry.discoverCancel
		entry.discoverCancel = nil
	}
	sh.swarmMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (sh *Shell) ensurePaneSwarmDiscoveryAsync(paneID string) {
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	if sh == nil || sh.closed.Load() || key == "" {
		return
	}
	sh.swarmMu.Lock()
	entry := sh.paneSwarmWatchers[key]
	if entry != nil && entry.watcher != nil {
		w := entry.watcher
		sh.swarmMu.Unlock()
		w.Nudge()
		return
	}
	agySeen := entry != nil && entry.agyCmdSeen
	sh.swarmMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		opts := sh.buildPaneSwarmDiscoverOptions(pid, "", agySeen)
		root, sid, ok := swarmcore.DiscoverActiveSwarmForWorkspace(ctx, opts)
		if !ok {
			return
		}
		sh.attachPaneSwarmWatcher(pid, root, sid, swarmcore.ResolveOptions{
			ProviderSessionID: sid,
			AppDataDir:        root,
			WSLDistro:         opts.WSLDistro,
			WSLHome:           opts.WSLHome,
			WSLChecker:        opts.WSLChecker,
		})
	}()
}

func (sh *Shell) fetchPaneSwarmWorkerTranscriptAsync(paneID, memberName string) {
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	worker := strings.TrimSpace(memberName)
	if sh == nil || key == "" || worker == "" {
		return
	}
	st := sh.swarmStateFor(key)
	if st == nil {
		return
	}
	sh.swarmMu.Lock()
	entry := sh.paneSwarmWatchers[key]
	appRoot := ""
	if entry != nil {
		appRoot = entry.appDataRoot
	}
	if sh.swarmWorkerGen == nil {
		sh.swarmWorkerGen = make(map[string]uint64)
	}
	sh.swarmWorkerGen[key]++
	gen := sh.swarmWorkerGen[key]
	sh.swarmMu.Unlock()

	if appRoot == "" {
		return
	}
	sh.postUI(func() {
		if strings.EqualFold(st.SelectedWorker.Peek(), worker) {
			st.WorkerLoading.Set(true)
		}
	})

	snap := st.Snapshot.Peek()
	var matched *swarmcore.Member
	for i := range snap.Members {
		m := &snap.Members[i]
		if m.ConversationID == worker || strings.EqualFold(m.Name, worker) {
			matched = m
			break
		}
	}
	if matched == nil || matched.ConversationID == "" {
		sh.postUI(func() { st.WorkerLoading.Set(false) })
		return
	}
	mCopy := *matched

	go func() {
		page, err := swarmcore.ReadWorkerTranscript(appRoot, mCopy.ConversationID, -1, 250)
		page.WorkerName = mCopy.Name
		page.Status = mCopy.Group
		page.WorkspaceMode = mCopy.WorkspaceMode
		page.WorkspacePath = mCopy.WorkspacePath
		if page.Model == "" {
			page.Model = mCopy.Model
		}
		sh.swarmMu.Lock()
		stale := sh.swarmWorkerGen[key] != gen
		sh.swarmMu.Unlock()
		if stale {
			return
		}
		sh.postUI(func() {
			st.WorkerLoading.Set(false)
			if err == nil && strings.EqualFold(st.SelectedWorker.Peek(), worker) {
				st.WorkerTranscript.Set(page)
			}
		})
	}()
}

func (sh *Shell) stopPaneSwarm(paneID string) {
	key := paneSwarmKey(paneID)
	if sh == nil || key == "" {
		return
	}
	sh.swarmMu.Lock()
	entry := sh.paneSwarmWatchers[key]
	delete(sh.paneSwarmWatchers, key)
	delete(sh.swarmStates, key)
	delete(sh.swarmAutoOpened, key)
	sh.swarmMu.Unlock()
	if entry != nil {
		if entry.discoverCancel != nil {
			entry.discoverCancel()
		}
		if entry.cancel != nil {
			entry.cancel()
		}
		if entry.watcher != nil {
			entry.watcher.Stop()
		}
	}
}

func (sh *Shell) closeAllPaneSwarms() {
	if sh == nil {
		return
	}
	sh.swarmMu.Lock()
	entries := make([]*paneSwarmEntry, 0, len(sh.paneSwarmWatchers))
	for k, e := range sh.paneSwarmWatchers {
		delete(sh.paneSwarmWatchers, k)
		entries = append(entries, e)
	}
	sh.swarmMu.Unlock()
	for _, e := range entries {
		if e.discoverCancel != nil {
			e.discoverCancel()
		}
		if e.cancel != nil {
			e.cancel()
		}
		if e.watcher != nil {
			e.watcher.Stop()
		}
	}
}

func (sh *Shell) openSwarmPanel() {
	if sh == nil {
		return
	}
	sess, paneID := sh.activeSwarmContext()
	if sess != nil {
		sh.ensureSwarmWatchAsync(sess.SessionID)
	} else if paneID != "" {
		sh.ensurePaneSwarmDiscoveryAsync(paneID)
	}
	sh.OpenRightSidebar(RightSubagent)
}
