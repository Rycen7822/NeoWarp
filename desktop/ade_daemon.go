package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/desktop/approvals"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/dataview"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
)

type daemonStartFlight struct {
	done     chan struct{}
	refs     int
	gen      uint64
	deactGen uint64
	cancel   context.CancelFunc
	err      error
}

// ConnectDaemon connects on demand to a running local neowarpd IPC endpoint;
// basic terminal mode never invokes it automatically.
func (h *ADEHost) ConnectDaemon(ctx context.Context, ep *ipc.Endpoint) (*ipc.Client, error) {
	return h.connectDaemonWithGen(ctx, ep, false, 0, 0)
}

func (h *ADEHost) daemonDemandActiveLocked() bool {
	return h.botsEnabled || len(h.chatSessions) > 0 || h.projectsActive || h.boardsActive
}

func (h *ADEHost) clearDaemonClientStateLocked() {
	h.daemonClient = nil
	h.daemonVersion = ""
	h.daemonBinaryHash = ""
	h.daemonSupportsHandoff = false
	h.chatDecoders = nil
	h.botsDaemonSuspended = false
	h.botsSuspendSynced = false
	h.botsSuspendedGen = 0
	h.clearADEWireAuxLocked()
}

func (h *ADEHost) detachDrainingClientsLocked() []*ipc.Client {
	if len(h.drainingClients) == 0 && len(h.drainingMeta) == 0 && len(h.drainingBusy) == 0 {
		return nil
	}
	seen := make(map[*ipc.Client]struct{}, len(h.drainingClients))
	out := make([]*ipc.Client, 0, len(h.drainingClients))
	for _, c := range h.drainingClients {
		if c == nil {
			continue
		}
		if _, dup := seen[c]; !dup {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	clear(h.drainingClients)
	clear(h.drainingMeta)
	clear(h.drainingBusy)
	return out
}

func (h *ADEHost) drainingDaemonCallersLocked() []approvals.DaemonCaller {
	if len(h.drainingClients) == 0 {
		return nil
	}
	seen := make(map[*ipc.Client]struct{}, len(h.drainingClients))
	out := make([]approvals.DaemonCaller, 0, len(h.drainingClients))
	for sid, c := range h.drainingClients {
		if c == nil || c.Closed() {
			delete(h.drainingClients, sid)
			delete(h.drainingBusy, sid)
			if c != nil {
				delete(h.drainingMeta, c)
			}
			continue
		}
		if _, dup := seen[c]; !dup {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}

func (h *ADEHost) syncApprovalsDrainingClients() {
	if h == nil {
		return
	}
	h.mu.Lock()
	appState := h.approvalsState
	extra := h.drainingDaemonCallersLocked()
	h.mu.Unlock()
	if appState != nil {
		appState.SetExtraDaemonClients(extra)
	}
}

// ExportDrainingDaemons returns live draining daemon endpoint and pinned session metadata for hot-swap persistence.
func (h *ADEHost) ExportDrainingDaemons() []DrainingDaemonInfo {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.drainingClients) == 0 {
		return nil
	}
	byClient := make(map[*ipc.Client]*DrainingDaemonInfo)
	for sid, c := range h.drainingClients {
		if c == nil || c.Closed() {
			delete(h.drainingClients, sid)
			delete(h.drainingBusy, sid)
			if c != nil {
				delete(h.drainingMeta, c)
			}
			continue
		}
		info := byClient[c]
		if info == nil {
			meta := h.drainingMeta[c]
			if meta == nil || strings.TrimSpace(meta.endpoint.Address) == "" {
				continue
			}
			info = &DrainingDaemonInfo{
				Endpoint:   meta.endpoint,
				PID:        meta.pid,
				BinaryHash: meta.binaryHash,
			}
			byClient[c] = info
		}
		info.SessionIDs = append(info.SessionIDs, sid)
	}
	if len(byClient) == 0 {
		return nil
	}
	out := make([]DrainingDaemonInfo, 0, len(byClient))
	for _, info := range byClient {
		slices.Sort(info.SessionIDs)
		out = append(out, *info)
	}
	slices.SortFunc(out, func(a, b DrainingDaemonInfo) int {
		if c := strings.Compare(a.Endpoint.Address, b.Endpoint.Address); c != 0 {
			return c
		}
		return strings.Compare(string(a.Endpoint.Kind), string(b.Endpoint.Kind))
	})
	return out
}

// SetDrainingSessionCompacting updates cached compaction state for a draining session so it stays pinned.
func (h *ADEHost) SetDrainingSessionCompacting(sessionID string, compacting bool) {
	if h == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	h.mu.Lock()
	if h.drainingClientForSessionLocked(sid) == nil {
		h.mu.Unlock()
		return
	}
	if h.drainingBusy == nil {
		h.drainingBusy = make(map[string]*drainingSessionBusyState)
	}
	st := h.drainingBusy[sid]
	if st == nil {
		st = &drainingSessionBusyState{}
		h.drainingBusy[sid] = st
	}
	st.compacting = compacting
	h.mu.Unlock()
}

func (h *ADEHost) updateDrainingBusyLocked(sid string, ev journal.WireEvent) bool {
	if h.drainingClientForSessionLocked(sid) == nil {
		return false
	}
	if h.drainingBusy == nil {
		h.drainingBusy = make(map[string]*drainingSessionBusyState)
	}
	st := h.drainingBusy[sid]
	if st == nil {
		st = &drainingSessionBusyState{}
		h.drainingBusy[sid] = st
	}
	st.pendingPromptCount = max(ev.PendingPrompts, 0)
	hasTurnItem := false
	for _, it := range ev.Items {
		if it.Kind == journal.ItemKindTurn {
			hasTurnItem = true
		}
		if it.Kind != journal.ItemKindApproval && it.Kind != journal.ItemKindQuestion {
			continue
		}
		req, status := parseWirePromptRequest(it)
		promptID := strings.TrimSpace(it.ItemID)
		if req != nil && strings.TrimSpace(req.ID) != "" {
			promptID = strings.TrimSpace(req.ID)
		}
		switch status {
		case "pending":
			if promptID != "" {
				if st.pendingPromptIDs == nil {
					st.pendingPromptIDs = make(map[string]struct{})
				}
				st.pendingPromptIDs[promptID] = struct{}{}
			}
		case "answered", "rejected", "cancelled":
			if promptID != "" {
				delete(st.pendingPromptIDs, promptID)
			}
			if strings.TrimSpace(it.ItemID) != "" {
				delete(st.pendingPromptIDs, strings.TrimSpace(it.ItemID))
			}
		}
	}
	if ev.Compacting != nil {
		st.compacting = *ev.Compacting
	} else if !ev.TurnRunning && hasTurnItem {
		st.compacting = false
	}
	return !ev.TurnRunning && !st.compacting && st.pendingPromptCount == 0 && len(st.pendingPromptIDs) == 0
}

func (h *ADEHost) recordDrainingPendingPromptLocked(sid, promptID string) {
	if sid == "" || promptID == "" || h.drainingClientForSessionLocked(sid) == nil {
		return
	}
	if h.drainingBusy == nil {
		h.drainingBusy = make(map[string]*drainingSessionBusyState)
	}
	st := h.drainingBusy[sid]
	if st == nil {
		st = &drainingSessionBusyState{}
		h.drainingBusy[sid] = st
	}
	if st.pendingPromptIDs == nil {
		st.pendingPromptIDs = make(map[string]struct{})
	}
	st.pendingPromptIDs[promptID] = struct{}{}
}

func (h *ADEHost) clearDrainingPendingPrompt(sessionID, promptID string) {
	if h == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	pid := strings.TrimSpace(promptID)
	if sid == "" || pid == "" {
		return
	}
	h.mu.Lock()
	if st := h.drainingBusy[sid]; st != nil && st.pendingPromptIDs != nil {
		delete(st.pendingPromptIDs, pid)
	}
	h.mu.Unlock()
}

func (h *ADEHost) DaemonSupportsHandoff() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liveDaemonClientLocked() != nil && h.daemonSupportsHandoff
}

func (h *ADEHost) DrainingClientForSession(sessionID string) *ipc.Client {
	if h == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.drainingClientForSessionLocked(sid)
}

func (h *ADEHost) drainingClientForSessionLocked(sid string) *ipc.Client {
	if sid == "" || h.drainingClients == nil {
		return nil
	}
	dc := h.drainingClients[sid]
	if dc == nil {
		return nil
	}
	if dc.Closed() {
		delete(h.drainingClients, sid)
		return nil
	}
	return dc
}

func (h *ADEHost) clientForChatSessionLocked(sid string) *ipc.Client {
	if dc := h.drainingClientForSessionLocked(sid); dc != nil {
		return dc
	}
	return h.liveDaemonClientLocked()
}

func (h *ADEHost) DaemonClientForSession(sessionID string) *ipc.Client {
	if h == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clientForChatSessionLocked(sid)
}

func (h *ADEHost) IsSessionDraining(sessionID string) bool {
	return h.DrainingClientForSession(sessionID) != nil
}

func (h *ADEHost) DrainingSessionCount() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for sid, c := range h.drainingClients {
		if c == nil || c.Closed() {
			delete(h.drainingClients, sid)
			continue
		}
		n++
	}
	return n
}

func (h *ADEHost) AttachDrainingDaemon(
	ctx context.Context,
	ep ipc.Endpoint,
	sessionIDs []string,
) (*ipc.Client, error) {
	return h.AttachDrainingDaemonWithMeta(ctx, ep, sessionIDs, 0, "")
}

// AttachDrainingDaemonWithMeta dials a draining neowarpd, pins sessionIDs, registers DesktopBridge, and tracks metadata.
func (h *ADEHost) AttachDrainingDaemonWithMeta(
	ctx context.Context,
	ep ipc.Endpoint,
	sessionIDs []string,
	pid int,
	binaryHash string,
) (*ipc.Client, error) {
	if h == nil {
		return nil, ipc.ErrClientClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleaned := make([]string, 0, len(sessionIDs))
	seenSID := make(map[string]struct{}, len(sessionIDs))
	for _, raw := range sessionIDs {
		sid := strings.TrimSpace(raw)
		if sid == "" {
			continue
		}
		if _, dup := seenSID[sid]; dup {
			continue
		}
		seenSID[sid] = struct{}{}
		cleaned = append(cleaned, sid)
	}
	if len(cleaned) == 0 {
		return nil, nil
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	dialer := h.cfg.DaemonDialer
	clientCfg := h.cfg.DaemonClientConfig
	h.mu.Unlock()

	origNotif := clientCfg.OnNotification
	clientCfg.OnNotification = func(method string, params json.RawMessage) {
		if origNotif != nil {
			origNotif(method, params)
		}
		h.handleDaemonNotification(method, params)
	}
	if dialer == nil {
		dialer = ipc.Dial
	}
	drainCli, err := dialer(ctx, ep, clientCfg)
	if err != nil {
		return nil, err
	}
	if drainCli.Closed() {
		_ = drainCli.Close()
		return nil, ipc.ErrClientClosed
	}

	var replaced []*ipc.Client
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = drainCli.Close()
		return nil, ipc.ErrClientClosed
	}
	if h.drainingClients == nil {
		h.drainingClients = make(map[string]*ipc.Client)
	}
	if h.drainingMeta == nil {
		h.drainingMeta = make(map[*ipc.Client]*drainingClientMeta)
	}
	h.drainingMeta[drainCli] = &drainingClientMeta{
		endpoint:   ep,
		pid:        pid,
		binaryHash: strings.TrimSpace(binaryHash),
	}
	for _, sid := range cleaned {
		if prev := h.drainingClients[sid]; prev != nil && prev != drainCli {
			replaced = append(replaced, prev)
		}
		h.drainingClients[sid] = drainCli
		delete(h.chatDecoders, sid)
		delete(h.drainingBusy, sid)
	}
	var toClose []*ipc.Client
	if len(replaced) > 0 {
		closedSet := make(map[*ipc.Client]struct{}, len(replaced))
		for _, prev := range replaced {
			if _, dup := closedSet[prev]; dup {
				continue
			}
			stillUsed := false
			for _, cur := range h.drainingClients {
				if cur == prev {
					stillUsed = true
					break
				}
			}
			if !stillUsed {
				closedSet[prev] = struct{}{}
				delete(h.drainingMeta, prev)
				toClose = append(toClose, prev)
			}
		}
	}
	h.mu.Unlock()

	for _, prev := range toClose {
		_ = prev.Close()
	}

	subCtx, cancel := boundedRPCCtx(ctx, 4*time.Second)
	h.notifyDrainingDaemonAttached(subCtx, drainCli)
	h.syncApprovalsDrainingClients()

	pendingBySession := fetchDrainingPendingPrompts(subCtx, drainCli)
	if len(pendingBySession) > 0 {
		h.mu.Lock()
		for sid, promptIDs := range pendingBySession {
			for _, pidVal := range promptIDs {
				h.recordDrainingPendingPromptLocked(sid, pidVal)
			}
		}
		h.mu.Unlock()
	}

	for _, sid := range cleaned {
		var subRes chatSubscribeResponse
		if err := drainCli.Call(subCtx, rpcv1.MethodChatSubscribe, map[string]any{
			"session_id":            sid,
			"include_live_snapshot": true,
		}, &subRes); err == nil && subRes.LiveSnapshot != nil {
			if sess := h.ChatSession(sid); sess != nil {
				h.applyWireEventToChatSession(sess, *subRes.LiveSnapshot)
			}
			h.mu.Lock()
			canUnpin := h.updateDrainingBusyLocked(sid, *subRes.LiveSnapshot)
			h.mu.Unlock()
			if canUnpin {
				h.UnpinDrainingSession(sid)
			}
		}
	}
	cancel()

	h.refreshApprovalsFromDaemonAsync()

	go func() {
		<-drainCli.Done()
		var unpinned []string
		h.mu.Lock()
		for sid, c := range h.drainingClients {
			if c == drainCli {
				delete(h.drainingClients, sid)
				delete(h.chatDecoders, sid)
				delete(h.drainingBusy, sid)
				unpinned = append(unpinned, sid)
			}
		}
		delete(h.drainingMeta, drainCli)
		primary := h.liveDaemonClientLocked()
		h.mu.Unlock()
		h.syncApprovalsDrainingClients()
		if primary != nil && len(unpinned) > 0 {
			h.resubscribeSessionListAsync(primary, unpinned)
		}
		h.refreshApprovalsFromDaemonAsync()
	}()

	return drainCli, nil
}

func fetchDrainingPendingPrompts(ctx context.Context, client *ipc.Client) map[string][]string {
	if client == nil || client.Closed() {
		return nil
	}
	var raw json.RawMessage
	if err := client.Call(ctx, rpcv1.MethodChatPromptList, map[string]any{}, &raw); err != nil || len(raw) == 0 {
		return nil
	}
	var wrapped struct {
		Prompts []struct {
			PromptID  string `json:"prompt_id"`
			SessionID string `json:"session_id"`
			Status    string `json:"status"`
		} `json:"prompts"`
	}
	items := wrapped.Prompts
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Prompts != nil {
		items = wrapped.Prompts
	} else {
		_ = json.Unmarshal(raw, &items)
	}
	if len(items) == 0 {
		return nil
	}
	out := make(map[string][]string)
	for _, it := range items {
		sid := strings.TrimSpace(it.SessionID)
		pid := strings.TrimSpace(it.PromptID)
		st := strings.ToLower(strings.TrimSpace(it.Status))
		if sid == "" || pid == "" || (st != "" && st != "pending") {
			continue
		}
		out[sid] = append(out[sid], pid)
	}
	return out
}

func (h *ADEHost) UnpinDrainingSession(sessionID string) {
	if h == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	h.mu.Lock()
	if h.drainingClients == nil {
		h.mu.Unlock()
		return
	}
	dc := h.drainingClients[sid]
	if dc == nil {
		h.mu.Unlock()
		return
	}
	delete(h.drainingClients, sid)
	delete(h.chatDecoders, sid)
	delete(h.drainingBusy, sid)
	stillUsed := false
	for _, other := range h.drainingClients {
		if other == dc {
			stillUsed = true
			break
		}
	}
	if !stillUsed {
		delete(h.drainingMeta, dc)
	}
	primary := h.liveDaemonClientLocked()
	h.mu.Unlock()

	h.syncApprovalsDrainingClients()
	if primary != nil {
		h.resubscribeSessionListAsync(primary, []string{sid})
	}
	if !stillUsed {
		_ = dc.Close()
	}
}

// BeginDaemonHandoff suppresses disconnect-time chat settlement during a planned neowarpd swap.
func (h *ADEHost) BeginDaemonHandoff() func(succeeded bool) {
	if h == nil {
		return func(bool) {}
	}
	h.mu.Lock()
	hadClient := h.liveDaemonClientLocked() != nil
	h.daemonHandoffDepth++
	h.mu.Unlock()
	var once sync.Once
	return func(succeeded bool) {
		once.Do(func() {
			h.mu.Lock()
			if h.daemonHandoffDepth > 0 {
				h.daemonHandoffDepth--
			}
			if h.daemonHandoffDepth > 0 {
				h.mu.Unlock()
				return
			}
			disconnected := h.daemonHandoffDisconnected
			h.daemonHandoffDisconnected = false
			stillConnected := h.liveDaemonClientLocked() != nil
			finalizeDisconnect := !stillConnected && (disconnected || (hadClient && !succeeded))
			shouldReconnect := finalizeDisconnect && !h.closed &&
				!h.drainingSwap.Load() && h.daemonDemandActiveLocked()
			h.mu.Unlock()
			if finalizeDisconnect {
				h.settleAllChatSessionsOnDisconnect()
				if shouldReconnect {
					h.startDaemonReconnect()
				}
			}
		})
	}
}

func (h *ADEHost) DetachPrimaryClientForHandoff(oldClient *ipc.Client) {
	if h == nil || oldClient == nil {
		return
	}
	h.mu.Lock()
	flightCancel := h.cancelDaemonFlightLocked()
	var detached *ipc.Client
	if h.daemonClient == oldClient {
		detached, _ = h.detachDaemonLocked(true)
	}
	h.mu.Unlock()
	if flightCancel != nil {
		flightCancel()
	}
	if detached != nil {
		_ = detached.Close()
	} else {
		_ = oldClient.Close()
	}
}

// DaemonVersion returns the version string reported by neowarpd during rpc.hello.
func (h *ADEHost) DaemonVersion() string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemonVersion
}

// DaemonBinaryHash returns the SHA-256 hex digest reported by neowarpd during rpc.hello.
func (h *ADEHost) DaemonBinaryHash() string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemonBinaryHash
}

// SetDrainingForSwap toggles the hot-swap drain guard that suppresses reconnects and bridge registration.
func (h *ADEHost) SetDrainingForSwap(draining bool) {
	if h == nil {
		return
	}
	h.drainingSwap.Store(draining)
	if draining {
		h.stopDaemonReconnect()
		return
	}
	h.mu.Lock()
	needReconnect := !h.closed && h.daemonDemandActiveLocked() && h.liveDaemonClientLocked() == nil
	h.mu.Unlock()
	if needReconnect {
		h.startDaemonReconnect()
	}
}

// IsDrainingForSwap reports whether ADEHost is draining for a desktop hot swap.
func (h *ADEHost) IsDrainingForSwap() bool {
	return h != nil && h.drainingSwap.Load()
}

// PrepareForHotSwap detaches the local IPC client without shutting down neowarpd, suspending bots, or killing daemonProc.
func (h *ADEHost) PrepareForHotSwap() {
	if h == nil {
		return
	}
	h.drainingSwap.Store(true)
	h.stopDaemonReconnect()
	h.mu.Lock()
	flightCancel := h.cancelDaemonFlightLocked()
	client, _ := h.detachDaemonLocked(true)
	drainClients := h.detachDrainingClientsLocked()
	h.mu.Unlock()
	if flightCancel != nil {
		flightCancel()
	}
	if client != nil {
		_ = client.Close()
	}
	for _, dc := range drainClients {
		if dc != nil {
			_ = dc.Close()
		}
	}
}

func (h *ADEHost) liveDaemonClientLocked() *ipc.Client {
	if h.daemonClient == nil {
		return nil
	}
	if h.daemonClient.Closed() {
		h.clearDaemonClientStateLocked()
		return nil
	}
	return h.daemonClient
}

func (h *ADEHost) detachDaemonLocked(keepProc bool) (*ipc.Client, io.Closer) {
	client := h.daemonClient
	h.clearDaemonClientStateLocked()
	var proc io.Closer
	if keepProc {
		h.daemonProc = nil
	} else {
		proc = h.daemonProc
		h.daemonProc = nil
	}
	return client, proc
}

func (h *ADEHost) watchDaemonClient(client *ipc.Client) {
	if client == nil {
		return
	}
	doneCh := client.Done()
	go func() {
		<-doneCh
		h.mu.Lock()
		wasCurrent := h.daemonClient == client
		if wasCurrent {
			h.clearDaemonClientStateLocked()
		}
		stillConnected := h.liveDaemonClientLocked() != nil
		inHandoff := h.daemonHandoffDepth > 0
		if !stillConnected && inHandoff {
			h.daemonHandoffDisconnected = true
		}
		shouldReconnect := wasCurrent && !stillConnected && !h.closed &&
			!h.drainingSwap.Load() && !inHandoff && h.daemonDemandActiveLocked()
		appState := h.approvalsState
		h.mu.Unlock()
		if !stillConnected {
			if appState != nil {
				appState.SetDaemonClient(nil, "")
			}
			if !inHandoff {
				h.settleAllChatSessionsOnDisconnect()
			}
			h.notifyDaemonDisconnected()
			if shouldReconnect {
				h.startDaemonReconnect()
			}
		}
	}()
}

func (h *ADEHost) isClosed() bool {
	if h == nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

// TriggerReconnectWake signals the auto-reconnect loop to attempt immediate reconnection.
func (h *ADEHost) TriggerReconnectWake() {
	if h == nil || h.reconnectWakeCh == nil {
		return
	}
	if !h.reconnectRunning.Load() {
		h.startDaemonReconnect()
	}
	select {
	case h.reconnectWakeCh <- struct{}{}:
	default:
	}
}

func (h *ADEHost) stopDaemonReconnect() {
	if h == nil {
		return
	}
	h.reconnectMu.Lock()
	h.reconnectGen++
	cancel := h.reconnectCancel
	h.reconnectCancel = nil
	h.reconnectRunning.Store(false)
	h.reconnectMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ReconnectDaemon re-establishes the daemon connection using the last known endpoint if available.
func (h *ADEHost) ReconnectDaemon(ctx context.Context) (*ipc.Client, error) {
	if h == nil {
		return nil, ipc.ErrClientClosed
	}
	h.mu.Lock()
	var epCopy *ipc.Endpoint
	if h.lastDaemonEndpoint != nil {
		ep := *h.lastDaemonEndpoint
		epCopy = &ep
	}
	h.mu.Unlock()
	return h.EnsureDaemonRunning(ctx, epCopy)
}

func (h *ADEHost) startDaemonReconnect() {
	if h == nil || h.drainingSwap.Load() {
		return
	}
	h.mu.Lock()
	if h.closed || !h.daemonDemandActiveLocked() || h.liveDaemonClientLocked() != nil {
		h.mu.Unlock()
		return
	}
	base := h.reconnectBaseBackoff
	if base <= 0 {
		base = time.Second
	}
	maxBackoff := h.reconnectMaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = 15 * time.Second
	}
	var epCopy *ipc.Endpoint
	if h.lastDaemonEndpoint != nil {
		ep := *h.lastDaemonEndpoint
		epCopy = &ep
	}
	h.mu.Unlock()

	h.reconnectMu.Lock()
	if h.reconnectCancel != nil {
		h.reconnectMu.Unlock()
		return
	}
	h.reconnectGen++
	myGen := h.reconnectGen
	rCtx, cancel := context.WithCancel(context.Background())
	h.reconnectCancel = cancel
	h.reconnectRunning.Store(true)
	h.reconnectMu.Unlock()

	go func() {
		defer func() {
			h.reconnectMu.Lock()
			if h.reconnectGen == myGen {
				h.reconnectCancel = nil
				h.reconnectRunning.Store(false)
			}
			h.reconnectMu.Unlock()
			cancel()
		}()
		backoff := base
		for {
			timer := time.NewTimer(backoff)
			select {
			case <-rCtx.Done():
				timer.Stop()
				return
			case <-h.reconnectWakeCh:
				timer.Stop()
				backoff = base
			case <-timer.C:
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
			if rCtx.Err() != nil || h.drainingSwap.Load() {
				return
			}
			h.mu.Lock()
			stop := h.closed || !h.daemonDemandActiveLocked() || h.liveDaemonClientLocked() != nil
			if !stop && h.lastDaemonEndpoint != nil {
				ep := *h.lastDaemonEndpoint
				epCopy = &ep
			}
			h.mu.Unlock()
			if stop {
				return
			}
			attemptCtx, attemptCancel := context.WithTimeout(rCtx, 5*time.Second)
			_, err := h.EnsureDaemonRunning(attemptCtx, epCopy)
			attemptCancel()
			if err == nil {
				return
			}
			if errors.Is(err, ErrDeactivated) || (errors.Is(err, ipc.ErrClientClosed) && h.isClosed()) {
				return
			}
		}
	}()
}

func (h *ADEHost) daemonFlightErrLocked(deactGen, daemonGen uint64, requireDemand bool) error {
	if h.closed {
		return ipc.ErrClientClosed
	}
	if h.drainingSwap.Load() {
		return ErrDeactivated
	}
	if h.deactivateGen != deactGen || h.daemonGen != daemonGen {
		return ErrDeactivated
	}
	if requireDemand && !h.daemonDemandActiveLocked() {
		return ErrDeactivated
	}
	return nil
}

func (h *ADEHost) cancelDaemonFlightLocked() context.CancelFunc {
	h.daemonGen++
	if h.daemonFlight == nil {
		return nil
	}
	cancel := h.daemonFlight.cancel
	h.daemonFlight = nil
	return cancel
}

func resolveDaemonEndpoint(ep *ipc.Endpoint, dataDir string) (ipc.Endpoint, error) {
	if ep != nil {
		return *ep, nil
	}
	target, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		return ipc.Endpoint{}, fmt.Errorf("desktop: resolve daemon ipc endpoint: %w", err)
	}
	return target, nil
}

func (h *ADEHost) connectDaemonWithGen(
	ctx context.Context,
	ep *ipc.Endpoint,
	hasExpected bool,
	expectedDeactGen, expectedDaemonGen uint64,
) (*ipc.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if h.drainingSwap.Load() {
		h.mu.Unlock()
		return nil, ErrDeactivated
	}
	if hasExpected {
		if err := h.daemonFlightErrLocked(expectedDeactGen, expectedDaemonGen, true); err != nil {
			h.mu.Unlock()
			return nil, err
		}
	} else if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if c := h.liveDaemonClientLocked(); c != nil {
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	}
	gen := h.deactivateGen
	dGen := h.daemonGen
	if hasExpected {
		gen = expectedDeactGen
		dGen = expectedDaemonGen
	}
	dataDir := h.dataDir
	dialer := h.cfg.DaemonDialer
	clientCfg := h.cfg.DaemonClientConfig
	h.mu.Unlock()

	origNotif := clientCfg.OnNotification
	clientCfg.OnNotification = func(method string, params json.RawMessage) {
		if origNotif != nil {
			origNotif(method, params)
		}
		h.handleDaemonNotification(method, params)
	}

	target, err := resolveDaemonEndpoint(ep, dataDir)
	if err != nil {
		return nil, err
	}
	if dialer == nil {
		dialer = ipc.Dial
	}
	client, err := dialer(ctx, target, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("desktop: dial neowarpd %s: %w", target.Address, err)
	}
	if client.Closed() {
		_ = client.Close()
		return nil, ipc.ErrClientClosed
	}

	h.mu.Lock()
	if err := h.daemonFlightErrLocked(gen, dGen, hasExpected); err != nil {
		h.mu.Unlock()
		_ = client.Close()
		return nil, err
	}
	if existing := h.liveDaemonClientLocked(); existing != nil {
		h.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	h.mu.Unlock()

	helloCtx, helloCancel := boundedRPCCtx(ctx, 2*time.Second)
	helloRes, helloErr := client.Hello(helloCtx, "neowarp-desktop", buildinfo.Version)
	helloCancel()
	if client.Closed() {
		_ = client.Close()
		return nil, ipc.ErrClientClosed
	}

	h.mu.Lock()
	if err := h.daemonFlightErrLocked(gen, dGen, hasExpected); err != nil {
		h.mu.Unlock()
		_ = client.Close()
		return nil, err
	}
	if existing := h.liveDaemonClientLocked(); existing != nil {
		h.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	h.clearDaemonClientStateLocked()
	h.daemonClient = client
	if ep != nil {
		epCopy := *ep
		h.lastDaemonEndpoint = &epCopy
	}
	var daemonVer, daemonHash string
	if helloErr == nil {
		daemonVer = strings.TrimSpace(helloRes.Version)
		daemonHash = strings.TrimSpace(helloRes.BinaryHash)
		h.daemonVersion = daemonVer
		h.daemonBinaryHash = daemonHash
		h.daemonSupportsHandoff = slices.Contains(helloRes.Features, "side-by-side-handoff")
	}
	isReconnect := h.hasConnectedOnce
	h.hasConnectedOnce = true
	var appState *approvals.State
	if h.approvalsActive {
		appState = h.approvalsState
	}
	wsRoot := h.workspaceRoot
	extraCallers := h.drainingDaemonCallersLocked()
	h.mu.Unlock()
	h.stopDaemonReconnect()
	if appState != nil {
		appState.SetDaemonClient(client, wsRoot)
		appState.SetExtraDaemonClients(extraCallers)
		go func() {
			_ = appState.SyncFromDaemon(context.Background(), client)
		}()
	}
	h.notifyDaemonConnected(client)
	if h.edgeMgr != nil && h.edgeMgr.Connected() {
		go func() {
			_ = h.SyncEdgeGatewayToDaemon(context.Background())
		}()
	}
	if helloErr == nil && (daemonVer != "" || daemonHash != "") {
		h.notifyDaemonHello(daemonVer, daemonHash)
	}
	h.resubscribeOpenChatSessionsAsync(client)
	if isReconnect {
		h.notifyDaemonReconnected(client)
	}
	h.watchDaemonClient(client)
	return client, nil
}

func (h *ADEHost) DaemonClient() *ipc.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liveDaemonClientLocked()
}

func (h *ADEHost) DaemonConnected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liveDaemonClientLocked() != nil
}

// SetBotsKeepDaemonAlive controls whether a spawned neowarpd survives Close and DisableBots.
func (h *ADEHost) SetBotsKeepDaemonAlive(keep bool) {
	h.mu.Lock()
	h.keepDaemonAlive = keep
	client := h.liveDaemonClientLocked()
	h.mu.Unlock()
	_ = callDaemonBounded(nil, client, rpcv1.MethodBotRuntimeKeepAlive, rpcv1.BotRuntimeKeepAliveParams{KeepAlive: keep})
}

func (h *ADEHost) BotsKeepDaemonAlive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.keepDaemonAlive
}

// EnsureDaemonRunning connects to or spawns neowarpd on demand via HideWindow (never in basic mode).
func (h *ADEHost) EnsureDaemonRunning(ctx context.Context, ep *ipc.Endpoint) (*ipc.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if !h.daemonDemandActiveLocked() {
		h.mu.Unlock()
		return nil, ErrDeactivated
	}
	if c := h.liveDaemonClientLocked(); c != nil {
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	}
	target, err := resolveDaemonEndpoint(ep, h.dataDir)
	if err != nil {
		h.mu.Unlock()
		return nil, err
	}

	flight := h.daemonFlight
	if flight != nil {
		flight.refs++
		h.mu.Unlock()
	} else {
		flightCtx, cancel := context.WithCancel(context.Background())
		flight = &daemonStartFlight{
			done:     make(chan struct{}),
			refs:     1,
			gen:      h.daemonGen,
			deactGen: h.deactivateGen,
			cancel:   cancel,
		}
		h.daemonFlight = flight
		dataDir := h.dataDir
		spawner := h.cfg.DaemonSpawner
		keepAlive := h.keepDaemonAlive
		h.mu.Unlock()
		go h.runDaemonStartFlight(flight, flightCtx, dataDir, target, spawner, keepAlive)
	}

	select {
	case <-flight.done:
		h.releaseDaemonFlight(flight, false)
		if flight.err != nil {
			return nil, flight.err
		}
		h.mu.Lock()
		if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
			h.mu.Unlock()
			return nil, err
		}
		c := h.liveDaemonClientLocked()
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if c == nil {
			return nil, ErrDeactivated
		}
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	case <-ctx.Done():
		h.releaseDaemonFlight(flight, true)
		return nil, ctx.Err()
	}
}

func (h *ADEHost) releaseDaemonFlight(flight *daemonStartFlight, cancelIfEmpty bool) {
	var cancelFn context.CancelFunc
	h.mu.Lock()
	if flight.refs > 0 {
		flight.refs--
	}
	if cancelIfEmpty && flight.refs == 0 {
		if h.daemonFlight == flight {
			h.daemonFlight = nil
		}
		cancelFn = flight.cancel
	}
	h.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

func (h *ADEHost) finishDaemonFlight(flight *daemonStartFlight, err error) {
	h.mu.Lock()
	if h.daemonFlight == flight {
		h.daemonFlight = nil
	}
	h.mu.Unlock()
	flight.err = err
	close(flight.done)
	flight.cancel()
}

func (h *ADEHost) runDaemonStartFlight(
	flight *daemonStartFlight,
	ctx context.Context,
	dataDir string,
	target ipc.Endpoint,
	spawner DaemonSpawnFunc,
	keepAlive bool,
) {
	if _, err := h.connectDaemonWithGen(ctx, &target, true, flight.deactGen, flight.gen); err == nil {
		h.finishDaemonFlight(flight, nil)
		return
	} else if errors.Is(err, ErrDeactivated) || (errors.Is(err, ipc.ErrClientClosed) && h.isClosed()) || ctx.Err() != nil {
		h.finishDaemonFlight(flight, err)
		return
	}

	if spawner == nil {
		spawner = func(sctx context.Context, dir string, endpoint ipc.Endpoint) (io.Closer, error) {
			return defaultSpawnDaemon(sctx, dir, endpoint, keepAlive)
		}
	}

	h.mu.Lock()
	if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
		h.mu.Unlock()
		h.finishDaemonFlight(flight, err)
		return
	}
	alreadySpawned := h.daemonProc != nil
	h.mu.Unlock()

	var spawned io.Closer
	if !alreadySpawned {
		proc, err := spawner(ctx, dataDir, target)
		if err != nil {
			h.finishDaemonFlight(flight, fmt.Errorf("desktop: spawn neowarpd: %w", err))
			return
		}
		h.mu.Lock()
		if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
			h.mu.Unlock()
			if proc != nil {
				_ = proc.Close()
			}
			h.finishDaemonFlight(flight, err)
			return
		}
		if h.daemonProc == nil {
			h.daemonProc = proc
			spawned = proc
			h.watchSpawnedDaemonLocked(proc)
			h.mu.Unlock()
		} else {
			h.mu.Unlock()
			if proc != nil {
				_ = proc.Close()
			}
		}
	}

	var lastErr error
	backoff := 20 * time.Millisecond
	for attempt := 0; attempt < 25; attempt++ {
		_, err := h.connectDaemonWithGen(ctx, &target, true, flight.deactGen, flight.gen)
		if err == nil {
			h.finishDaemonFlight(flight, nil)
			return
		}
		lastErr = err
		if errors.Is(err, ErrDeactivated) || (errors.Is(err, ipc.ErrClientClosed) && h.isClosed()) || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			lastErr = ctx.Err()
			goto dialFailed
		case <-timer.C:
		}
		if backoff < 100*time.Millisecond {
			backoff += 20 * time.Millisecond
		}
	}

dialFailed:
	if spawned != nil {
		h.mu.Lock()
		if h.daemonProc == spawned {
			h.daemonProc = nil
		}
		h.mu.Unlock()
		_ = spawned.Close()
	}
	h.finishDaemonFlight(flight, lastErr)
}

type daemonExitNotifier interface {
	Done() <-chan struct{}
}

func (h *ADEHost) watchSpawnedDaemonLocked(proc io.Closer) {
	notifier, ok := proc.(daemonExitNotifier)
	if !ok {
		return
	}
	doneCh := notifier.Done()
	if doneCh == nil {
		return
	}
	go func() {
		<-doneCh
		h.mu.Lock()
		var staleClient *ipc.Client
		var appState *approvals.State
		wasCurrent := h.daemonProc == proc
		if wasCurrent {
			h.daemonProc = nil
			staleClient = h.daemonClient
			h.clearDaemonClientStateLocked()
			appState = h.approvalsState
		}
		stillConnected := h.liveDaemonClientLocked() != nil
		inHandoff := h.daemonHandoffDepth > 0
		if !stillConnected && inHandoff {
			h.daemonHandoffDisconnected = true
		}
		shouldReconnect := wasCurrent && !stillConnected && !h.closed &&
			!h.drainingSwap.Load() && !inHandoff && h.daemonDemandActiveLocked()
		h.mu.Unlock()
		if staleClient != nil {
			_ = staleClient.Close()
			if !stillConnected {
				if appState != nil {
					appState.SetDaemonClient(nil, "")
				}
				if !inHandoff {
					h.settleAllChatSessionsOnDisconnect()
				}
				h.notifyDaemonDisconnected()
				if shouldReconnect {
					h.startDaemonReconnect()
				}
			}
		}
	}()
}

type spawnedDaemonHandle struct {
	cmd  *exec.Cmd
	done chan struct{}
	once sync.Once
}

func (s *spawnedDaemonHandle) Done() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.done
}

func (s *spawnedDaemonHandle) Close() error {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	var err error
	s.once.Do(func() {
		select {
		case <-s.done:
			return
		case <-time.After(250 * time.Millisecond):
		}
		err = s.cmd.Process.Kill()
		<-s.done
	})
	return err
}

func defaultSpawnDaemon(_ context.Context, dataDir string, ep ipc.Endpoint, keepAlive bool) (io.Closer, error) {
	bin, err := resolveDaemonBinary()
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, 6)
	if strings.TrimSpace(dataDir) != "" {
		args = append(args, "-data-dir", dataDir)
	}
	if strings.TrimSpace(ep.Address) != "" {
		if ep.Kind == ipc.TransportNamedPipe {
			args = append(args, "-pipe", ep.Address)
		} else if ep.Kind == ipc.TransportUnixSocket {
			args = append(args, "-socket", ep.Address)
		}
	}
	if keepAlive {
		args = append(args, "-keep-alive")
	}
	cmd := exec.Command(bin, args...)
	procutil.HideWindow(cmd)
	if logFile, logErr := procutil.OpenBoundedStderrLog(dataDir, "neowarpd.stderr.log", 2<<20); logErr == nil && logFile != nil {
		cmd.Stderr = logFile
		defer func() { _ = logFile.Close() }()
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return &spawnedDaemonHandle{cmd: cmd, done: done}, nil
}

func resolveDaemonBinary() (string, error) {
	return resolveDaemonBinaryWithAppRoot(strings.TrimSpace(os.Getenv(EnvAppRoot)))
}

func resolveDaemonBinaryWithAppRoot(appRoot string) (string, error) {
	name := "neowarpd"
	if runtime.GOOS == "windows" {
		name = "neowarpd.exe"
	}
	if appRoot != "" {
		if ptr, err := sxs.ReadCurrentPointer(appRoot); err == nil {
			if resolved, rerr := sxs.ResolveFastOrVerify(appRoot, ptr); rerr == nil && resolved.VersionDir != "" {
				cand := filepath.Join(resolved.VersionDir, name)
				if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
					return cand, nil
				}
			}
		}
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
	}
	return exec.LookPath(name)
}

func (h *ADEHost) stopIdleDaemonLocked(removed bool) func() {
	if !removed || h.botsEnabled || h.botsMod != nil || h.projectsActive || h.boardsActive {
		return nil
	}
	flightCancel := h.cancelDaemonFlightLocked()
	client, proc := h.detachDaemonLocked(false)
	appState := h.approvalsState
	return func() {
		if flightCancel != nil {
			flightCancel()
		}
		_ = closeDetachedDaemon(context.Background(), client, proc)
		if client != nil && !h.DaemonConnected() {
			if appState != nil {
				appState.SetDaemonClient(nil, "")
			}
			h.settleAllChatSessionsOnDisconnect()
			h.notifyDaemonDisconnected()
		}
	}
}

func (h *ADEHost) reconcileBotsSuspend(ctx context.Context, client *ipc.Client) error {
	if client == nil || client.Closed() {
		return nil
	}
	h.botsSuspendMu.Lock()
	defer h.botsSuspendMu.Unlock()

	var lastErr error
	for range 8 {
		h.mu.Lock()
		curClient := h.liveDaemonClientLocked()
		if curClient == nil || curClient != client {
			h.mu.Unlock()
			return lastErr
		}
		desiredSuspended := !h.botsEnabled
		gen := h.botsToggleGen
		if h.botsSuspendSynced && h.botsDaemonSuspended == desiredSuspended && h.botsSuspendedGen == gen {
			h.mu.Unlock()
			return nil
		}
		h.mu.Unlock()

		err := suspendDaemonBots(ctx, client, desiredSuspended)
		h.mu.Lock()
		stillSame := h.liveDaemonClientLocked() == client
		changed := h.botsToggleGen != gen
		if err == nil && stillSame {
			h.botsDaemonSuspended = desiredSuspended
			h.botsSuspendSynced = true
			h.botsSuspendedGen = gen
			if !changed {
				h.mu.Unlock()
				return nil
			}
			h.mu.Unlock()
			continue
		}
		if err != nil {
			if stillSame || !errors.Is(err, ipc.ErrClientClosed) {
				lastErr = err
			}
		}
		if !stillSame || !changed {
			h.mu.Unlock()
			return lastErr
		}
		h.mu.Unlock()
	}
	return lastErr
}

func closeDetachedDaemon(ctx context.Context, client *ipc.Client, proc io.Closer) error {
	var errs []error
	if proc != nil {
		_ = callDaemonBounded(ctx, client, rpcv1.MethodDaemonShutdown, nil)
	}
	if client != nil {
		if err := client.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if proc != nil {
		if err := proc.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func suspendDaemonBots(ctx context.Context, client *ipc.Client, suspended bool) error {
	return callDaemonBounded(ctx, client, rpcv1.MethodBotRuntimeSuspend, rpcv1.BotRuntimeSuspendParams{
		Suspended: &suspended,
	})
}

func callDaemonBounded(ctx context.Context, client *ipc.Client, method string, params any) error {
	if client == nil {
		return nil
	}
	rpcCtx, cancel := boundedRPCCtx(ctx, 2*time.Second)
	defer cancel()
	return client.Call(rpcCtx, method, params, nil)
}

func boundedRPCCtx(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		return context.WithTimeout(context.Background(), d)
	}
	if _, hasDeadline := parent.Deadline(); hasDeadline {
		return parent, func() {}
	}
	return context.WithTimeout(parent, d)
}

func (h *ADEHost) refreshApprovalsFromDaemonAsync() {
	h.mu.Lock()
	var appState *approvals.State
	if h.approvalsActive {
		appState = h.approvalsState
	}
	client := h.liveDaemonClientLocked()
	extra := h.drainingDaemonCallersLocked()
	wsRoot := h.workspaceRoot
	h.mu.Unlock()
	if appState == nil || (client == nil && len(extra) == 0) {
		return
	}
	appState.SetDaemonClient(client, wsRoot)
	appState.SetExtraDaemonClients(extra)
	if h.cfg.ApprovalsPostUI != nil || appState.HasMountedContext() {
		go func() {
			_ = appState.SyncFromDaemon(context.Background(), client)
		}()
	}
}

func (h *ADEHost) handleDaemonNotification(method string, params json.RawMessage) {
	if len(params) == 0 {
		return
	}
	if method == rpcv1.MethodChatEvent {
		h.handleChatEventNotification(params)
		return
	}
	if method == rpcv1.MethodFeedEvent {
		h.handleFeedEventPayload(params)
		return
	}
	if method == rpcv1.MethodChatSwarmEvent {
		h.handleSwarmEventPayload(params)
		return
	}
	if method == MethodChannelStatusEvent {
		h.handleChannelStatusPayload(params)
		return
	}
	if method == rpcv1.MethodEventNotify {
		var env ipc.EventEnvelope
		if json.Unmarshal(params, &env) == nil {
			topic := strings.TrimSpace(env.Topic)
			if topic == "feed" || env.Type == rpcv1.MethodFeedEvent {
				h.handleFeedEventPayload(env.Payload)
				return
			}
			if topic == "swarm" || env.Type == rpcv1.MethodChatSwarmEvent {
				h.handleSwarmEventPayload(env.Payload)
				return
			}
			if env.Type == string(journal.WireEventSessionTitle) || env.Type == "chat.session.title_changed" {
				h.handleChatSessionTitleEnvelope(topic, env.Payload)
				return
			}
			if env.Type == "bot.session.changed" {
				h.handleBotSessionChangedEnvelope(env.Payload)
				return
			}
			if env.Type == MethodChannelStatusEvent || (topic == ChannelEventTopic && env.Type == "") {
				h.handleChannelStatusPayload(env.Payload)
				return
			}
			if topic == ChannelEventTopic {
				return
			}
		}
		h.refreshApprovalsFromDaemonAsync()
		return
	}
}

func (h *ADEHost) handleBotSessionChangedEnvelope(raw json.RawMessage) {
	var ev struct {
		BotID     string `json:"bot_id"`
		SessionID string `json:"session_id"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &ev)
	}
	h.mu.Lock()
	hook := h.onBotSessionChanged
	h.mu.Unlock()
	if hook != nil {
		hook(strings.TrimSpace(ev.BotID), strings.TrimSpace(ev.SessionID))
	}
}

func (h *ADEHost) handleSwarmEventPayload(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var ev struct {
		SessionID string             `json:"session_id"`
		Snapshot  swarmcore.Snapshot `json:"snapshot"`
	}
	if json.Unmarshal(raw, &ev) != nil || strings.TrimSpace(ev.SessionID) == "" {
		return
	}
	h.notifySwarmEvent(ev.SessionID, ev.Snapshot)
}

func (h *ADEHost) handleFeedEventPayload(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var ev struct {
		FeedID string `json:"feed_id"`
		State  string `json:"state"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	if strings.TrimSpace(ev.FeedID) != "" && strings.TrimSpace(ev.State) != "" {
		h.notifyFeedEvent(ev.FeedID, ev.State)
	}
}

const (
	maxEarlyChatSessions  = 16
	maxEarlyChatEvents    = 32
	earlyChatBufferTTL    = 5 * time.Second
	maxChatResyncBackoff  = 2 * time.Second
	baseChatResyncBackoff = 200 * time.Millisecond
)

type earlyChatBuffer struct {
	dec     *journal.TextAppendDecoder
	events  []journal.WireEvent
	updated time.Time
}

type chatResyncState struct {
	lastAttempt time.Time
	failures    int
}

type chatQueueSyncState struct {
	inFlight bool
	dirty    bool
}

func (h *ADEHost) clearADEWireAuxLocked() {
	clear(h.chatEarly)
	clear(h.chatResync)
	clear(h.chatQueueSync)
	clear(h.chatPendingEvents)
}

func (h *ADEHost) markADEQueueSyncStart(sessID string) bool {
	if h == nil || sessID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.chatQueueSync == nil {
		h.chatQueueSync = make(map[string]*chatQueueSyncState)
	}
	if st := h.chatQueueSync[sessID]; st != nil && st.inFlight {
		st.dirty = true
		return false
	}
	h.chatQueueSync[sessID] = &chatQueueSyncState{inFlight: true}
	return true
}

func (h *ADEHost) finishOrContinueADEQueueSync(
	sessID string,
	sess *chatui.SessionState,
	forceRerun bool,
) (bool, bool) {
	if h == nil || sessID == "" {
		return false, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.chatQueueSync[sessID]
	if st == nil || h.closed {
		delete(h.chatQueueSync, sessID)
		return false, false
	}
	if cur, ok := h.chatSessions[sessID]; ok && cur != sess {
		delete(h.chatQueueSync, sessID)
		return false, false
	}
	if st.dirty {
		st.dirty = false
		return true, true
	}
	if forceRerun {
		return true, false
	}
	delete(h.chatQueueSync, sessID)
	return false, false
}

func (h *ADEHost) clearADEQueueSync(sessID string) {
	if h == nil || sessID == "" {
		return
	}
	h.mu.Lock()
	delete(h.chatQueueSync, sessID)
	h.mu.Unlock()
}

func (h *ADEHost) enqueueChatEventLocked(
	sessID string,
	sess *chatui.SessionState,
	ev journal.WireEvent,
) bool {
	if h == nil || sess == nil || pendingChatUI.isClosed(sess) {
		return false
	}
	h.bumpChatLiveEventGen(sess)
	if h.chatPendingEvents == nil {
		h.chatPendingEvents = make(map[string][]journal.WireEvent)
	}
	h.chatPendingEvents[sessID] = append(h.chatPendingEvents[sessID], ev)
	return true
}

func (h *ADEHost) enqueueChatEventsLocked(
	sessID string,
	sess *chatui.SessionState,
	events []journal.WireEvent,
) bool {
	if h == nil || sess == nil || len(events) == 0 || pendingChatUI.isClosed(sess) {
		return false
	}
	for range events {
		h.bumpChatLiveEventGen(sess)
	}
	if h.chatPendingEvents == nil {
		h.chatPendingEvents = make(map[string][]journal.WireEvent)
	}
	h.chatPendingEvents[sessID] = append(h.chatPendingEvents[sessID], events...)
	return true
}

func newChatAppendDecoder() *journal.TextAppendDecoder {
	return journal.NewTextAppendDecoder(journal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
}

func (h *ADEHost) bufferEarlyChatEventLocked(sessID string, ev journal.WireEvent) {
	if h == nil {
		return
	}
	now := time.Now()
	if h.chatEarly == nil {
		h.chatEarly = make(map[string]*earlyChatBuffer)
	}
	for id, buf := range h.chatEarly {
		if now.Sub(buf.updated) > earlyChatBufferTTL {
			delete(h.chatEarly, id)
		}
	}
	buf := h.chatEarly[sessID]
	if buf == nil {
		if len(h.chatEarly) >= maxEarlyChatSessions {
			var oldestID string
			var oldestAt time.Time
			for id, b := range h.chatEarly {
				if oldestID == "" || b.updated.Before(oldestAt) {
					oldestID = id
					oldestAt = b.updated
				}
			}
			if oldestID != "" {
				delete(h.chatEarly, oldestID)
			}
		}
		buf = &earlyChatBuffer{dec: newChatAppendDecoder()}
		h.chatEarly[sessID] = buf
	}
	decoded, err := buf.dec.Decode(ev)
	if err != nil {
		delete(h.chatEarly, sessID)
		return
	}
	buf.updated = now
	if len(buf.events) >= maxEarlyChatEvents {
		buf.events = append(buf.events[1:], decoded)
	} else {
		buf.events = append(buf.events, decoded)
	}
}

func (h *ADEHost) takeEarlyChatBufferLocked(sessID string) (*journal.TextAppendDecoder, []journal.WireEvent) {
	if h == nil || h.chatEarly == nil {
		return nil, nil
	}
	buf := h.chatEarly[sessID]
	if buf == nil {
		return nil, nil
	}
	delete(h.chatEarly, sessID)
	if time.Since(buf.updated) > earlyChatBufferTTL {
		return nil, nil
	}
	return buf.dec, buf.events
}

func (h *ADEHost) discardEarlyChatBuffer(sessID string) {
	if h == nil || strings.TrimSpace(sessID) == "" {
		return
	}
	h.mu.Lock()
	delete(h.chatEarly, strings.TrimSpace(sessID))
	h.mu.Unlock()
}

func (h *ADEHost) resetChatResyncThrottle(sessID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	delete(h.chatResync, sessID)
	h.mu.Unlock()
}

func (h *ADEHost) allowChatResyncAttemptLocked(sessID string) bool {
	if h == nil {
		return true
	}
	now := time.Now()
	if h.chatResync == nil {
		h.chatResync = make(map[string]*chatResyncState)
	}
	st := h.chatResync[sessID]
	if st == nil {
		h.chatResync[sessID] = &chatResyncState{lastAttempt: now, failures: 1}
		return true
	}
	backoff := baseChatResyncBackoff << min(st.failures-1, 4)
	if backoff > maxChatResyncBackoff {
		backoff = maxChatResyncBackoff
	}
	if now.Sub(st.lastAttempt) < backoff {
		return false
	}
	st.lastAttempt = now
	st.failures++
	return true
}

func (h *ADEHost) handleChatEventNotification(params json.RawMessage) {
	var msg struct {
		SessionID string            `json:"session_id"`
		Event     journal.WireEvent `json:"event"`
	}
	if json.Unmarshal(params, &msg) != nil {
		return
	}
	sessID := strings.TrimSpace(msg.SessionID)
	if sessID == "" {
		return
	}
	ev := msg.Event
	if ev.Type == "" && !ev.TurnRunning && len(ev.Items) == 0 && !bytes.Contains(params, []byte(`"event"`)) {
		return
	}
	if journal.WireEventType(strings.TrimSpace(string(ev.Type))) == journal.WireEventSessionTitle {
		var rawMsg struct {
			Event json.RawMessage `json:"event"`
		}
		if json.Unmarshal(params, &rawMsg) == nil && len(rawMsg.Event) > 0 {
			if title, source, isTitleEvent := parseRawChatEventSessionTitle(rawMsg.Event); isTitleEvent {
				h.handleChatSessionTitleEvent(sessID, title, source)
				return
			}
		}
	}
	h.mu.Lock()
	sess := h.chatSessions[sessID]
	if sess == nil {
		h.bufferEarlyChatEventLocked(sessID, ev)
		h.mu.Unlock()
		return
	}
	if h.chatDecoders == nil {
		h.chatDecoders = make(map[string]*journal.TextAppendDecoder)
	}
	var pendingEarly []journal.WireEvent
	dec := h.chatDecoders[sessID]
	if dec == nil {
		if earlyDec, earlyEvents := h.takeEarlyChatBufferLocked(sessID); earlyDec != nil {
			dec = earlyDec
			pendingEarly = earlyEvents
		} else {
			dec = newChatAppendDecoder()
		}
		h.chatDecoders[sessID] = dec
	}
	decoded, err := dec.Decode(ev)
	if err != nil {
		delete(h.chatDecoders, sessID)
		client := h.clientForChatSessionLocked(sessID)
		shouldResync := client != nil && !h.chatResyncInFlight[sessID] && h.allowChatResyncAttemptLocked(sessID)
		if shouldResync {
			if h.chatResyncInFlight == nil {
				h.chatResyncInFlight = make(map[string]bool)
			}
			h.chatResyncInFlight[sessID] = true
		}
		enqueued := h.enqueueChatEventsLocked(sessID, sess, pendingEarly)
		h.mu.Unlock()
		if enqueued {
			h.scheduleChatEventDrain(sessID, sess)
		}
		if shouldResync {
			startLiveGen := h.chatLiveEventGen(sess)
			go h.resyncChatSessionFromHistoryAtGen(sessID, sess, client, startLiveGen)
		}
		return
	}
	if len(pendingEarly) > 0 {
		h.enqueueChatEventsLocked(sessID, sess, pendingEarly)
	}
	enqueued := h.enqueueChatEventLocked(sessID, sess, decoded)
	shouldUnpin := h.updateDrainingBusyLocked(sessID, decoded)
	h.mu.Unlock()
	h.resetChatResyncThrottle(sessID)
	if enqueued {
		h.scheduleChatEventDrain(sessID, sess)
	}
	if shouldUnpin {
		go h.UnpinDrainingSession(sessID)
	}
}

// SyncEdgeGatewayToDaemon queries edge.mcp.info on an active neowarp-edge host and registers it with primary neowarpd.
func (h *ADEHost) SyncEdgeGatewayToDaemon(ctx context.Context) error {
	if h == nil || h.edgeMgr == nil || !h.edgeMgr.Connected() {
		return nil
	}
	daemonCli := h.DaemonClient()
	if daemonCli == nil {
		return nil
	}
	sctx, cancel := boundedRPCCtx(ctx, 2*time.Second)
	defer cancel()
	edgeCli, err := h.edgeMgr.EnsureConnected(sctx)
	if err != nil || edgeCli == nil {
		return err
	}
	info, err := edgeCli.MCPInfo(sctx)
	if err != nil {
		return err
	}
	ep := edgeCli.Endpoint()
	mcpURL := strings.TrimSpace(info.MCPURL)
	if mcpURL == "" {
		mcpURL = strings.TrimSpace(info.URL)
	}
	params := rpcv1.DaemonSetEdgeGatewayParams{
		EdgeGatewayConfig: rpcv1.EdgeGatewayConfig{
			Enabled:         true,
			EndpointKind:    string(ep.Kind),
			EndpointAddress: strings.TrimSpace(ep.Address),
			MCPURL:          mcpURL,
		},
	}
	return daemonCli.Call(sctx, rpcv1.MethodDaemonSetEdgeGateway, params, nil)
}

// ReloadDaemonConfig invokes daemon.reload_config on an already-connected primary neowarpd without spawning one.
func (h *ADEHost) ReloadDaemonConfig(ctx context.Context, reason string) (rpcv1.DaemonReloadConfigResult, error) {
	if h == nil {
		return rpcv1.DaemonReloadConfigResult{}, errBotUIHostNil
	}
	cli := h.DaemonClient()
	if cli == nil {
		return rpcv1.DaemonReloadConfigResult{}, errBotUIClientNil
	}
	rctx, cancel := boundedRPCCtx(ctx, 3*time.Second)
	defer cancel()
	var res rpcv1.DaemonReloadConfigResult
	err := cli.Call(rctx, rpcv1.MethodDaemonReloadConfig, rpcv1.DaemonReloadConfigParams{
		Reason: strings.TrimSpace(reason),
	}, &res)
	return res, err
}

func (h *ADEHost) ensureEdgeFeedSub(ctx context.Context, cli *edge.Client) {
	if h == nil || cli == nil || cli.Closed() {
		return
	}
	h.edgeFeedSubMu.Lock()
	if h.edgeFeedSubCli == cli && h.edgeFeedUnsub != nil {
		h.edgeFeedSubMu.Unlock()
		return
	}
	oldUnsub := h.edgeFeedUnsub
	h.edgeFeedUnsub = nil
	h.edgeFeedSubCli = nil
	h.edgeFeedSubMu.Unlock()
	if oldUnsub != nil {
		oldUnsub()
	}

	sctx, cancel := boundedRPCCtx(ctx, 2*time.Second)
	unsub, err := cli.Subscribe(sctx, "feed", func(env ipc.EventEnvelope) {
		h.handleFeedEventPayload(env.Payload)
	})
	cancel()
	if err != nil {
		return
	}
	h.edgeFeedSubMu.Lock()
	if h.edgeFeedSubCli == nil && !cli.Closed() {
		h.edgeFeedSubCli = cli
		h.edgeFeedUnsub = unsub
		h.edgeFeedSubMu.Unlock()
		if h.DaemonClient() != nil {
			go func() {
				_ = h.SyncEdgeGatewayToDaemon(context.Background())
			}()
		}
		return
	}
	h.edgeFeedSubMu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (h *ADEHost) stopEdgeFeedSub() {
	if h == nil {
		return
	}
	h.edgeFeedSubMu.Lock()
	unsub := h.edgeFeedUnsub
	h.edgeFeedUnsub = nil
	h.edgeFeedSubCli = nil
	h.edgeFeedSubMu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func isFeedNotFoundRPCError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "unknown feed")
}

func (h *ADEHost) callEdgeOrDaemonFeed(
	ctx context.Context,
	method string,
	payload map[string]any,
	out any,
	allowSpawn bool,
) error {
	if h == nil {
		return errBotUIHostNil
	}
	if h.edgeMgr != nil && ((allowSpawn && h.edgeMgr.Available()) || (!allowSpawn && h.edgeMgr.Connected())) {
		edgeCli, err := h.edgeMgr.EnsureConnected(ctx)
		if err == nil && edgeCli != nil {
			h.ensureEdgeFeedSub(ctx, edgeCli)
			callErr := edgeCli.Call(ctx, method, payload, out)
			if callErr != nil && isFeedNotFoundRPCError(callErr) {
				_ = edgeCli.Call(ctx, rpcv1.MethodEdgeFeedSyncBoards, nil, nil)
				callErr = edgeCli.Call(ctx, method, payload, out)
			}
			if callErr == nil {
				return nil
			}
			if !errors.Is(callErr, ipc.ErrClientClosed) && !(isFeedNotFoundRPCError(callErr) && h.DaemonClient() != nil) {
				return callErr
			}
		} else if !allowSpawn {
			if cli := h.DaemonClient(); cli != nil {
				return cli.Call(ctx, method, payload, out)
			}
			return errBotUIClientNil
		}
	}
	cli, err := h.daemonClientOrSpawn(ctx, allowSpawn)
	if err != nil {
		return err
	}
	return cli.Call(ctx, method, payload, out)
}

func (h *ADEHost) syncEdgeBoardsAsync() {
	if h == nil || h.edgeMgr == nil || !h.edgeMgr.Connected() {
		return
	}
	mgr := h.edgeMgr
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = mgr.Call(ctx, rpcv1.MethodEdgeFeedSyncBoards, nil, nil)
	}()
}

func (h *ADEHost) removeEdgeBoardAsync(boardID string) {
	clean := strings.TrimSpace(boardID)
	if h == nil || clean == "" || h.edgeMgr == nil || !h.edgeMgr.Connected() {
		return
	}
	mgr := h.edgeMgr
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = mgr.Call(ctx, rpcv1.MethodEdgeFeedRemoveBoard, map[string]any{"board_id": clean}, nil)
	}()
}

func (h *ADEHost) ensureUtilityDaemonClient(ctx context.Context) (*ipc.Client, error) {
	if h == nil {
		return nil, dataview.ErrSQLiteUnavailable
	}
	if cli := h.DaemonClient(); cli != nil {
		return cli, nil
	}
	h.ActivateProjects()
	return h.EnsureDaemonRunning(ctx, nil)
}

// InspectSQLite delegates read-only SQLite inspection to neowarpd so neowarp.exe links zero SQLite driver.
func (h *ADEHost) InspectSQLite(ctx context.Context, dbPath, table string, limit int) (*dataview.SQLiteSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cli, err := h.ensureUtilityDaemonClient(ctx)
	if err != nil {
		return nil, err
	}
	var res rpcv1.SQLiteInspectResult
	if err := cli.Call(ctx, rpcv1.MethodSQLiteInspect, rpcv1.SQLiteInspectParams{
		Path:  dbPath,
		Table: table,
		Limit: limit,
	}, &res); err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "sqlite table not found"):
			return nil, fmt.Errorf("%w: %v", dataview.ErrSQLiteTableNotFound, err)
		case strings.Contains(msg, "invalid sqlite database path"):
			return nil, fmt.Errorf("%w: %v", dataview.ErrInvalidSQLitePath, err)
		default:
			return nil, err
		}
	}
	snap := &dataview.SQLiteSnapshot{
		Path:        res.Path,
		Tables:      res.Tables,
		ActiveTable: res.ActiveTable,
	}
	if len(res.Schema) > 0 {
		snap.Schema = make([]dataview.SQLiteColumn, len(res.Schema))
		for i, col := range res.Schema {
			snap.Schema[i] = dataview.SQLiteColumn{
				Name:       col.Name,
				Type:       col.Type,
				NotNull:    col.NotNull,
				PrimaryKey: col.PrimaryKey,
			}
		}
	}
	if res.Data != nil {
		snap.Data = &dataview.TabularData{
			Delimiter: ',',
			Headers:   res.Data.Headers,
			Rows:      res.Data.Rows,
			TotalRows: res.Data.TotalRows,
			Truncated: res.Data.Truncated,
		}
	}
	return snap, nil
}

// QuerySQLiteRO delegates bounded read-only SQLite queries for LiveUI to neowarpd.
func (h *ADEHost) QuerySQLiteRO(
	ctx context.Context,
	dbPath, query string,
	maxRows, timeoutMS int,
) (livestream.SQLiteQueryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cli, err := h.ensureUtilityDaemonClient(ctx)
	if err != nil {
		return livestream.SQLiteQueryResult{}, err
	}
	var res rpcv1.SQLiteQueryROResult
	if err := cli.Call(ctx, rpcv1.MethodSQLiteQueryRO, rpcv1.SQLiteQueryROParams{
		Path:      dbPath,
		Query:     query,
		MaxRows:   maxRows,
		TimeoutMS: timeoutMS,
	}, &res); err != nil {
		if strings.Contains(err.Error(), "only permits single read-only queries") {
			return livestream.SQLiteQueryResult{}, fmt.Errorf("%w: %v", livestream.ErrReadOnlySQLViolation, err)
		}
		return livestream.SQLiteQueryResult{}, err
	}
	return livestream.SQLiteQueryResult{
		Path:      res.Path,
		Columns:   res.Columns,
		Rows:      res.Rows,
		RowCount:  res.RowCount,
		Truncated: res.Truncated,
		Latest:    res.Latest,
	}, nil
}
