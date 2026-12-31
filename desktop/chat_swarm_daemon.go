package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/chat/termback"
	"github.com/Rycen7822/NeoWarp/core/projects"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const paneSwarmKeyPrefix = "pane:"

var paneSwarmDiscoverBackoff = [...]time.Duration{
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
	20 * time.Second,
}

func paneSwarmDiscoverDelay(step int) (time.Duration, int) {
	if step < 0 {
		step = 0
	}
	if step >= len(paneSwarmDiscoverBackoff) {
		step = len(paneSwarmDiscoverBackoff) - 1
	}
	next := step + 1
	if next >= len(paneSwarmDiscoverBackoff) {
		next = len(paneSwarmDiscoverBackoff) - 1
	}
	return paneSwarmDiscoverBackoff[step], next
}

type paneSwarmEntry struct {
	appDataRoot       string
	providerSessionID string
	watcher           *swarmcore.Watcher
	cancel            context.CancelFunc
	discoverCancel    context.CancelFunc
	discoverNudge     chan struct{}
	probeCancel       context.CancelFunc
	probeGen          uint64
	agyCmdSeen        bool
}

func (e *paneSwarmEntry) stop() {
	if e == nil {
		return
	}
	if e.discoverCancel != nil {
		e.discoverCancel()
	}
	if e.probeCancel != nil {
		e.probeCancel()
	}
	if e.cancel != nil {
		e.cancel()
	}
	if e.watcher != nil {
		e.watcher.Stop()
	}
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

func isAntigravityAgent(agentID string) bool {
	return chatui.CanonicalAgentID(agentID) == "agy"
}

func (sh *Shell) isChatAgentAntigravity(sess *chatui.SessionState, agentRaw string) bool {
	if sess == nil {
		return false
	}
	if clean := strings.TrimSpace(agentRaw); clean != "" {
		return isAntigravityAgent(clean)
	}
	if sh == nil {
		return false
	}
	return isAntigravityAgent(sh.effectiveChatAgent(sess))
}

func (sh *Shell) isChatSessionAntigravity(sess *chatui.SessionState) bool {
	if sess == nil {
		return false
	}
	agentRaw := ""
	if sess.AgentID != nil {
		agentRaw = sess.AgentID.Peek()
	}
	return sh.isChatAgentAntigravity(sess, agentRaw)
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
				return sh.isChatSessionAntigravity(sess)
			}
		}
	}
	if sess := sh.SplitChatSession(); sess != nil && sess.SessionID == key {
		return sh.isChatSessionAntigravity(sess)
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
		sh.OpenRightSidebar(RightSwarm)
	}
}

func setSessionSwarmActive(sess *chatui.SessionState, snap swarmcore.Snapshot) {
	if sess == nil || sess.SwarmActive == nil {
		return
	}
	active := snap.HasSwarm && (snap.Status == swarmcore.StatusLive || snap.ActiveCount > 0)
	if sess.SwarmActive.Peek() != active {
		sess.SwarmActive.Set(active)
	}
}

func (sh *Shell) handleSwarmEvent(sessionID string, snap swarmcore.Snapshot) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" || sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.ChatSession(sid) == nil {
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
		if sh.wb == nil || sh.wb.ade == nil {
			return
		}
		sess := sh.wb.ade.ChatSession(sid)
		if sess == nil {
			return
		}
		if !sh.isChatSessionAntigravity(sess) {
			sh.releaseChatSwarm(sid)
			return
		}
		if sh.swarmStateIfExists(sid) != st {
			return
		}
		st.ApplySnapshot(snap)
		setSessionSwarmActive(sess, snap)
		sh.bumpSwarmHint()
		sh.maybeAutoOpenSwarmSidebarOnUI(sid, snap)
		if worker := strings.TrimSpace(st.SelectedWorker.Peek()); worker != "" {
			sh.fetchSwarmWorkerTranscript(sid, worker, false)
		}
	})
}

func (sh *Shell) clearSwarmWatched() {
	if sh == nil {
		return
	}
	sh.swarmMu.Lock()
	clear(sh.swarmWatched)
	sh.swarmMu.Unlock()
}

func (sh *Shell) rewatchOpenChatSwarmsOnConnect() {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	prevIDs := make(map[string]bool)
	sh.swarmMu.Lock()
	for k := range sh.swarmWatched {
		if !strings.HasPrefix(k, paneSwarmKeyPrefix) {
			prevIDs[k] = true
		}
	}
	for k := range sh.swarmStates {
		if !strings.HasPrefix(k, paneSwarmKeyPrefix) {
			prevIDs[k] = true
		}
	}
	clear(sh.swarmWatched)
	sh.swarmMu.Unlock()

	for sid := range prevIDs {
		if sh.wb.ade.ChatSession(sid) != nil {
			sh.ensureSwarmWatchAsync(sid)
		}
	}
	scanOpen := func() {
		if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
			return
		}
		sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
			if sess == nil {
				return
			}
			sid := strings.TrimSpace(sess.SessionID)
			if sid == "" {
				return
			}
			if sh.isChatSessionAntigravity(sess) {
				sh.ensureSwarmWatchAsync(sid)
			}
		})
	}
	if !sh.uiCtx.Post(scanOpen) {
		scanOpen()
	}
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
	if sh.isChatSessionAntigravity(sess) {
		sh.ensureSwarmWatchAsync(sid)
	}
}

func (sh *Shell) ensureSwarmWatchAsync(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" || sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.ChatSession(sid) == nil {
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
		client := sh.wb.ade.DaemonClientForSession(sid)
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
			if cur := sh.wb.ade.DaemonClientForSession(sid); cur == nil || cur == client {
				sh.swarmMu.Lock()
				delete(sh.swarmWatched, sid)
				sh.swarmMu.Unlock()
			}
			return
		}
		sh.swarmMu.Lock()
		stillWatched := sh.swarmWatched[sid]
		hasState := sh.swarmStates[sid] != nil
		sh.swarmMu.Unlock()
		sessionOpen := sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.ChatSession(sid) != nil
		if !sessionOpen || (!stillWatched && !hasState) {
			if !sessionOpen {
				sh.swarmMu.Lock()
				delete(sh.swarmWatched, sid)
				delete(sh.swarmStates, sid)
				sh.swarmMu.Unlock()
			}
			if !client.Closed() {
				uctx, ucancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer ucancel()
				_ = client.Call(uctx, rpcv1.MethodChatSwarmUnwatch, map[string]any{"session_id": sid}, nil)
			}
			return
		}
		if snap.HasSwarm && st != nil {
			sh.postUI(func() {
				if sh.wb == nil || sh.wb.ade == nil {
					return
				}
				sess := sh.wb.ade.ChatSession(sid)
				if sess == nil || !sh.isChatSessionAntigravity(sess) {
					return
				}
				if sh.swarmStateIfExists(sid) != st {
					return
				}
				st.ApplySnapshot(snap)
				setSessionSwarmActive(sess, snap)
				sh.bumpSwarmHint()
				sh.maybeAutoOpenSwarmSidebarOnUI(sid, snap)
			})
		}
	}()
}

func (sh *Shell) detachChatSwarmLocal(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" {
		return
	}
	sh.swarmMu.Lock()
	delete(sh.swarmStates, sid)
	delete(sh.swarmWatched, sid)
	delete(sh.swarmWorkerGen, sid)
	delete(sh.swarmAutoOpened, sid)
	sh.swarmMu.Unlock()
	sh.bumpSwarmHint()
}

func (sh *Shell) releaseChatSwarm(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sh == nil || sid == "" {
		return
	}
	sh.swarmMu.Lock()
	oldSt := sh.swarmStates[sid]
	delete(sh.swarmStates, sid)
	delete(sh.swarmWatched, sid)
	delete(sh.swarmWorkerGen, sid)
	delete(sh.swarmAutoOpened, sid)
	sh.swarmMu.Unlock()

	sh.postUI(func() {
		if oldSt != nil {
			oldSt.ApplySnapshot(swarmcore.Snapshot{})
		}
		if sh.wb != nil && sh.wb.ade != nil {
			setSessionSwarmActive(sh.wb.ade.ChatSession(sid), swarmcore.Snapshot{})
		}
		sh.bumpSwarmHint()
	})

	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	if client := sh.wb.ade.DaemonClientForSession(sid); client != nil && !client.Closed() {
		go func(id string, cli *ipc.Client) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = cli.Call(ctx, rpcv1.MethodChatSwarmUnwatch, map[string]any{"session_id": id}, nil)
		}(sid, client)
	}
}

func (sh *Shell) beginSwarmWorkerLoad(key, worker string, st *swarmui.PanelState, showLoading bool) uint64 {
	sh.swarmMu.Lock()
	if sh.swarmWorkerGen == nil {
		sh.swarmWorkerGen = make(map[string]uint64)
	}
	sh.swarmWorkerGen[key]++
	gen := sh.swarmWorkerGen[key]
	sh.swarmMu.Unlock()
	sh.postUI(func() {
		if !strings.EqualFold(strings.TrimSpace(st.SelectedWorker.Peek()), worker) {
			return
		}
		if !st.MatchesWorkerTranscript(worker) {
			st.WorkerTranscript.Set(swarmcore.WorkerTranscriptPage{})
			if st.WorkerError != nil {
				st.WorkerError.Set("")
			}
		}
		if showLoading {
			if st.WorkerError != nil {
				st.WorkerError.Set("")
			}
			if !st.HasTranscriptFor(worker) {
				st.WorkerLoading.Set(true)
			}
		}
	})
	return gen
}

func (sh *Shell) finishSwarmWorkerLoad(
	key, worker string,
	gen uint64,
	st *swarmui.PanelState,
	page swarmcore.WorkerTranscriptPage,
	err error,
	showLoading bool,
) {
	sh.swarmMu.Lock()
	stale := sh.swarmWorkerGen[key] != gen
	sh.swarmMu.Unlock()
	if stale {
		return
	}
	sh.postUI(func() {
		sh.swarmMu.Lock()
		stillCurrent := sh.swarmWorkerGen[key] == gen
		sh.swarmMu.Unlock()
		if !stillCurrent || !strings.EqualFold(strings.TrimSpace(st.SelectedWorker.Peek()), worker) {
			return
		}
		st.WorkerLoading.Set(false)
		if err == nil {
			if st.WorkerError != nil {
				st.WorkerError.Set("")
			}
			st.WorkerTranscript.Set(page)
			return
		}
		if !st.HasTranscriptFor(worker) {
			st.WorkerTranscript.Set(swarmcore.WorkerTranscriptPage{})
			if st.WorkerError != nil {
				st.WorkerError.Set(err.Error())
			}
			return
		}
		if showLoading && st.WorkerError != nil {
			st.WorkerError.Set(err.Error())
		}
	})
}

func (sh *Shell) fetchSwarmWorkerTranscriptAsync(sessionID, memberName string) {
	sh.fetchSwarmWorkerTranscript(sessionID, memberName, true)
}

func (sh *Shell) fetchSwarmWorkerTranscript(sessionID, memberName string, showLoading bool) {
	sid := strings.TrimSpace(sessionID)
	worker := strings.TrimSpace(memberName)
	if sh == nil || sid == "" || worker == "" || sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.ChatSession(sid) == nil {
		return
	}
	st := sh.swarmStateFor(sid)
	if st == nil {
		return
	}
	gen := sh.beginSwarmWorkerLoad(sid, worker, st, showLoading)
	go func() {
		client := sh.wb.ade.DaemonClientForSession(sid)
		if client == nil {
			sh.finishSwarmWorkerLoad(sid, worker, gen, st, swarmcore.WorkerTranscriptPage{}, errors.New("daemon unavailable"), showLoading)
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
		sh.finishSwarmWorkerLoad(sid, worker, gen, st, page, err, showLoading)
	}()
}

func buildSwarmWorkerToolBlock(item swarmcore.WorkerStepItem, st chatui.ToolStatus) (chatui.ToolBlock, bool) {
	lifecycle := "completed"
	switch st {
	case chatui.ToolStatusRunning:
		lifecycle = "running"
	case chatui.ToolStatusFailed:
		lifecycle = "failed"
	case chatui.ToolStatusInterrupted:
		lifecycle = "interrupted"
	}
	wire := journal.WireItem{
		ItemID:         firstNonEmptyString(item.CallID, fmt.Sprintf("sw-tool-%d", item.StepIndex)),
		Kind:           journal.ItemKindToolCall,
		Role:           "tool",
		LifecycleState: lifecycle,
		ToolName:       item.ToolName,
		OutputHead:     item.ToolOutput,
		ExitCode:       item.ExitCode,
		IsError:        item.IsError,
	}
	if raw := strings.TrimSpace(item.ToolInput); raw != "" && json.Valid([]byte(raw)) {
		wire.RawInput = json.RawMessage(raw)
	}
	blk, ok := buildWireToolBlock(wire)
	if !ok {
		return chatui.ToolBlock{}, false
	}
	blk.Status = st
	return blk, true
}

func (sh *Shell) buildSwarmPanelActions(
	fetchWorker func(string),
	hostSess *chatui.SessionState,
	chatActs chatui.ChatActions,
) swarmui.Actions {
	return swarmui.Actions{
		OnSelectWorker:  fetchWorker,
		OnRefreshWorker: fetchWorker,
		OnExportSVG: func(svgContent string) {
			if strings.TrimSpace(svgContent) != "" {
				sh.copyToClipboard(svgContent)
			}
		},
		OnOpenURL: func(dest string) {
			chatui.HandleMarkdownLink(chatActs, dest)
		},
		ChatActions:      chatActs,
		ToolBlockBuilder: buildSwarmWorkerToolBlock,
		HostSession:      hostSess,
	}
}

func (sh *Shell) swarmPanelActions(sessionID string, hostSess *chatui.SessionState) swarmui.Actions {
	sid := strings.TrimSpace(sessionID)
	var chatActs chatui.ChatActions
	if hostSess != nil {
		chatActs = sh.chatActionsFor(hostSess, "")
	}
	return sh.buildSwarmPanelActions(func(memberName string) {
		sh.fetchSwarmWorkerTranscriptAsync(sid, memberName)
	}, hostSess, chatActs)
}

func (sh *Shell) paneSwarmPanelActions(paneID string) swarmui.Actions {
	pid := strings.TrimSpace(paneID)
	return sh.buildSwarmPanelActions(func(memberName string) {
		sh.fetchPaneSwarmWorkerTranscriptAsync(pid, memberName)
	}, nil, nil)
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

var termBackWSLCheckerFactory = defaultTermBackWSLChecker

func defaultTermBackWSLChecker() termback.WSLRunningChecker {
	probe := projects.NewWSLProbe("", nil)
	return termback.WSLRunningCheckerFunc(func(ctx context.Context, distro string) (bool, error) {
		state, err := probe.DistroState(ctx, distro)
		if err != nil {
			return false, err
		}
		return state == projects.DistroRunning, nil
	})
}

func (sh *Shell) wslDistroChecker() swarmcore.WSLRunningChecker {
	return termBackWSLCheckerFactory()
}

func parseEnvSlice(env []string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if clean := strings.TrimSpace(v); clean != "" {
			return clean
		}
	}
	return ""
}

func firstNonBlankRawString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func inferWSLHomeFromLinuxPath(linuxPath string) string {
	p := strings.TrimSpace(linuxPath)
	if p == "" {
		return ""
	}
	if idx := strings.Index(p, "/.gemini/"); idx > 0 {
		return strings.TrimRight(p[:idx], "/")
	}
	if strings.HasSuffix(p, "/.gemini") && len(p) > len("/.gemini") {
		return strings.TrimRight(strings.TrimSuffix(p, "/.gemini"), "/")
	}
	if strings.HasPrefix(p, "/home/") {
		parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
		if len(parts) >= 2 && parts[1] != "" {
			return "/" + parts[0] + "/" + parts[1]
		}
	}
	if p == "/root" || strings.HasPrefix(p, "/root/") {
		return "/root"
	}
	return ""
}

func inferWSLHomeFromUser(user string) string {
	u := strings.TrimSpace(user)
	if u == "" || u == "." || u == ".." || strings.ContainsAny(u, "/\\\x00") {
		return ""
	}
	if u == "root" {
		return "/root"
	}
	return "/home/" + u
}

func resolvePaneWSLHome(workspaceDir string, liveEnv, specEnv map[string]string) string {
	for _, envMap := range []map[string]string{liveEnv, specEnv} {
		if h := strings.TrimRight(strings.TrimSpace(envMap["HOME"]), "/"); strings.HasPrefix(h, "/") && h != "" {
			return h
		}
	}
	if u, ok := wspath.ParseWSLUNC(workspaceDir); ok {
		if h := inferWSLHomeFromLinuxPath(u.LinuxPath); h != "" {
			return h
		}
	}
	if h := inferWSLHomeFromLinuxPath(workspaceDir); h != "" {
		return h
	}
	for _, envMap := range []map[string]string{liveEnv, specEnv} {
		if h := inferWSLHomeFromUser(envMap["USER"]); h != "" {
			return h
		}
	}
	return ""
}

func (sh *Shell) attachPaneSwarmFromTranscript(paneID, transcriptPath string) {
	root, sid, ok := swarmcore.ExtractSwarmRefFromTranscriptPath(transcriptPath)
	if !ok {
		return
	}
	resolveOpts := swarmcore.ResolveOptions{
		ProviderSessionID: sid,
		AppDataDir:        root,
	}
	if u, isWSL := wspath.ParseWSLUNC(root); isWSL && u.Distro != "" {
		resolveOpts.WSLDistro = u.Distro
		resolveOpts.WSLChecker = sh.wslDistroChecker()
		resolveOpts.WSLHome = inferWSLHomeFromLinuxPath(u.LinuxPath)
	} else if u, isWSL := wspath.ParseWSLUNC(transcriptPath); isWSL && u.Distro != "" {
		resolveOpts.WSLDistro = u.Distro
		resolveOpts.WSLChecker = sh.wslDistroChecker()
		resolveOpts.WSLHome = inferWSLHomeFromLinuxPath(u.LinuxPath)
	}
	sh.attachPaneSwarmWatcher(paneID, root, sid, resolveOpts)
}

func (sh *Shell) paneIsLiveOrHeadless(paneID string) bool {
	return sh.workspace == nil || sh.workspace.HasLivePane(paneID)
}

func (sh *Shell) attachPaneSwarmWatcher(paneID, appDataRoot, providerSessionID string, resolveOpts swarmcore.ResolveOptions) {
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	if sh == nil || sh.closed.Load() || key == "" || strings.TrimSpace(providerSessionID) == "" {
		return
	}
	if !sh.paneIsLiveOrHeadless(pid) {
		return
	}
	if resolveOpts.ProviderSessionID == "" {
		resolveOpts.ProviderSessionID = providerSessionID
	}
	if resolveOpts.AppDataDir == "" && strings.TrimSpace(appDataRoot) != "" {
		resolveOpts.AppDataDir = appDataRoot
	}

	var prevEntry *paneSwarmEntry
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
		prevEntry = entry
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
				if sh.swarmStateIfExists(key) != st || !sh.paneIsLiveOrHeadless(pid) {
					return
				}
				st.ApplySnapshot(snap)
				sh.bumpSwarmHint()
				sh.maybeAutoOpenSwarmSidebarOnUI(key, snap)
				if worker := strings.TrimSpace(st.SelectedWorker.Peek()); worker != "" {
					sh.fetchPaneSwarmWorkerTranscript(pid, worker, false)
				}
			})
		},
	})
	newEntry := &paneSwarmEntry{
		appDataRoot:       appDataRoot,
		providerSessionID: providerSessionID,
		watcher:           w,
		cancel:            wcancel,
		agyCmdSeen:        agySeen,
	}
	sh.paneSwarmWatchers[key] = newEntry
	sh.swarmMu.Unlock()

	prevEntry.stop()
	if sh.closed.Load() || !sh.paneIsLiveOrHeadless(pid) {
		sh.swarmMu.Lock()
		if sh.paneSwarmWatchers[key] == newEntry {
			delete(sh.paneSwarmWatchers, key)
			delete(sh.swarmStates, key)
			delete(sh.swarmWorkerGen, key)
			delete(sh.swarmAutoOpened, key)
		}
		sh.swarmMu.Unlock()
		newEntry.stop()
		return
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
	liveEnv := sh.workspace.PaneLiveEnv(paneID)
	envMap := parseEnvSlice(spec.Env)
	if wsl := strings.TrimSpace(spec.WSLDistro); wsl != "" {
		opts.WSLDistro = wsl
		opts.WSLChecker = sh.wslDistroChecker()
		opts.WSLHome = resolvePaneWSLHome(opts.WorkspaceDir, liveEnv, envMap)
	}
	if g := strings.TrimSpace(liveEnv["GEMINI_DIR"]); g != "" {
		opts.AccountHome = g
	} else if g := strings.TrimSpace(envMap["GEMINI_DIR"]); g != "" {
		opts.AccountHome = g
	}
	return opts
}

func (sh *Shell) probeAndAttachPaneSwarm(ctx context.Context, paneID, cwd string, allowFallback bool) bool {
	if ctx.Err() != nil || !sh.paneIsLiveOrHeadless(paneID) {
		return false
	}
	opts := sh.buildPaneSwarmDiscoverOptions(paneID, cwd, allowFallback)
	root, sid, ok := swarmcore.DiscoverActiveSwarmForWorkspace(ctx, opts)
	if !ok || ctx.Err() != nil || !sh.paneIsLiveOrHeadless(paneID) {
		return false
	}
	sh.attachPaneSwarmWatcher(paneID, root, sid, swarmcore.ResolveOptions{
		ProviderSessionID: sid,
		AppDataDir:        root,
		WSLDistro:         opts.WSLDistro,
		WSLHome:           opts.WSLHome,
		WSLChecker:        opts.WSLChecker,
	})
	return true
}

func (sh *Shell) nudgePaneSwarmDiscovery(paneID string) {
	key := paneSwarmKey(paneID)
	if sh == nil || key == "" {
		return
	}
	sh.swarmMu.Lock()
	var ch chan struct{}
	if entry := sh.paneSwarmWatchers[key]; entry != nil {
		ch = entry.discoverNudge
	}
	sh.swarmMu.Unlock()
	sendNonBlocking(ch)
}

func (sh *Shell) onTerminalCommandSubmitted(paneID, cmd, cwd string) {
	if sh == nil || sh.closed.Load() || !swarmcore.IsAgyCLICommand(cmd) {
		return
	}
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	if key == "" || !sh.paneIsLiveOrHeadless(pid) {
		return
	}
	parentCtx := sh.lifeCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	dctx, dcancel := context.WithCancel(parentCtx)
	nudgeCh := make(chan struct{}, 1)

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
	entry.discoverNudge = nudgeCh
	sh.swarmMu.Unlock()

	if prevDiscoverCancel != nil {
		prevDiscoverCancel()
	}
	if sh.closed.Load() || !sh.paneIsLiveOrHeadless(pid) {
		dcancel()
		sh.stopPaneSwarm(pid)
		return
	}

	go func() {
		defer dcancel()
		if sh.probeAndAttachPaneSwarm(dctx, pid, cwd, true) {
			return
		}
		delay, step := paneSwarmDiscoverDelay(0)
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-dctx.Done():
				return
			case <-nudgeCh:
				delay, step = paneSwarmDiscoverDelay(0)
				timer.Stop()
				timer.Reset(delay)
			case <-timer.C:
				if sh.isWindowPollingSuppressed() {
					delay, step = paneSwarmDiscoverDelay(step)
					timer.Reset(delay)
					continue
				}
				if sh.probeAndAttachPaneSwarm(dctx, pid, cwd, true) {
					return
				}
				delay, step = paneSwarmDiscoverDelay(step)
				timer.Reset(delay)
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
		entry.discoverNudge = nil
	}
	sh.swarmMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (sh *Shell) ensurePaneSwarmDiscoveryAsync(paneID string) {
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	if sh == nil || sh.closed.Load() || key == "" || !sh.paneIsLiveOrHeadless(pid) {
		return
	}
	parentCtx := sh.lifeCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	dctx, dcancel := context.WithTimeout(parentCtx, 2*time.Second)

	var prevProbeCancel context.CancelFunc
	sh.swarmMu.Lock()
	if sh.paneSwarmWatchers == nil {
		sh.paneSwarmWatchers = make(map[string]*paneSwarmEntry)
	}
	entry := sh.paneSwarmWatchers[key]
	if entry != nil && entry.watcher != nil {
		w := entry.watcher
		sh.swarmMu.Unlock()
		dcancel()
		w.Nudge()
		return
	}
	if entry == nil {
		entry = &paneSwarmEntry{}
		sh.paneSwarmWatchers[key] = entry
	}
	agySeen := entry.agyCmdSeen
	discoverNudge := entry.discoverNudge
	prevProbeCancel = entry.probeCancel
	entry.probeGen++
	gen := entry.probeGen
	entry.probeCancel = dcancel
	sh.swarmMu.Unlock()

	sendNonBlocking(discoverNudge)

	if prevProbeCancel != nil {
		prevProbeCancel()
	}
	if sh.closed.Load() || !sh.paneIsLiveOrHeadless(pid) {
		dcancel()
		sh.swarmMu.Lock()
		if cur := sh.paneSwarmWatchers[key]; cur == entry && cur.probeGen == gen {
			cur.probeCancel = nil
			if cur.watcher == nil && !cur.agyCmdSeen && cur.discoverCancel == nil {
				delete(sh.paneSwarmWatchers, key)
			}
		}
		sh.swarmMu.Unlock()
		return
	}

	go func() {
		defer func() {
			dcancel()
			sh.swarmMu.Lock()
			if cur := sh.paneSwarmWatchers[key]; cur == entry && cur.probeGen == gen {
				cur.probeCancel = nil
				if cur.watcher == nil && !cur.agyCmdSeen && cur.discoverCancel == nil {
					delete(sh.paneSwarmWatchers, key)
				}
			}
			sh.swarmMu.Unlock()
		}()
		sh.probeAndAttachPaneSwarm(dctx, pid, "", agySeen)
	}()
}

func (sh *Shell) fetchPaneSwarmWorkerTranscriptAsync(paneID, memberName string) {
	sh.fetchPaneSwarmWorkerTranscript(paneID, memberName, true)
}

func (sh *Shell) fetchPaneSwarmWorkerTranscript(paneID, memberName string, showLoading bool) {
	pid := strings.TrimSpace(paneID)
	key := paneSwarmKey(pid)
	worker := strings.TrimSpace(memberName)
	if sh == nil || key == "" || worker == "" || !sh.paneIsLiveOrHeadless(pid) {
		return
	}
	st := sh.swarmStateIfExists(key)
	if st == nil {
		return
	}
	sh.swarmMu.Lock()
	appRoot := ""
	if entry := sh.paneSwarmWatchers[key]; entry != nil {
		appRoot = entry.appDataRoot
	}
	sh.swarmMu.Unlock()
	if appRoot == "" {
		if showLoading {
			sh.postUI(func() {
				if strings.EqualFold(strings.TrimSpace(st.SelectedWorker.Peek()), worker) {
					st.WorkerLoading.Set(false)
					if !st.MatchesWorkerTranscript(worker) {
						st.WorkerTranscript.Set(swarmcore.WorkerTranscriptPage{})
					}
				}
			})
		}
		return
	}

	gen := sh.beginSwarmWorkerLoad(key, worker, st, showLoading)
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
		sh.finishSwarmWorkerLoad(key, worker, gen, st, swarmcore.WorkerTranscriptPage{WorkerName: worker}, nil, showLoading)
		return
	}
	mCopy := *matched

	go func() {
		if u, isWSL := wspath.ParseWSLUNC(appRoot); isWSL && strings.TrimSpace(u.Distro) != "" {
			parentCtx := sh.lifeCtx
			if parentCtx == nil {
				parentCtx = context.Background()
			}
			ctx, cancel := context.WithTimeout(parentCtx, 3*time.Second)
			gerr := termback.GuardWSLPath(ctx, appRoot, sh.wslDistroChecker())
			cancel()
			if gerr != nil {
				sh.finishSwarmWorkerLoad(key, worker, gen, st, swarmcore.WorkerTranscriptPage{}, gerr, showLoading)
				return
			}
		}
		page, err := swarmcore.ReadWorkerTranscript(appRoot, mCopy.ConversationID, -1, 250)
		page.WorkerName = mCopy.Name
		page.Status = mCopy.Group
		page.WorkspaceMode = mCopy.WorkspaceMode
		page.WorkspacePath = mCopy.WorkspacePath
		if page.Model == "" {
			page.Model = mCopy.Model
		}
		sh.finishSwarmWorkerLoad(key, worker, gen, st, page, err, showLoading)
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
	delete(sh.swarmWorkerGen, key)
	delete(sh.swarmAutoOpened, key)
	sh.swarmMu.Unlock()
	entry.stop()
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
		e.stop()
	}
}

func (sh *Shell) openSwarmPanel() {
	if sh == nil {
		return
	}
	sess, paneID := sh.activeSwarmContext()
	if sess != nil {
		sh.ensureSwarmWatchIfAntigravity(sess.SessionID)
	} else if paneID != "" {
		sh.ensurePaneSwarmDiscoveryAsync(paneID)
	}
	sh.OpenRightSidebar(RightSwarm)
}
