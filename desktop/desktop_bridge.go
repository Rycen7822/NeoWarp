package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
)

const (
	defaultBridgeUITimeout  = 10 * time.Second
	defaultBridgeRegTimeout = 5 * time.Second
	defaultTerminalReadMax  = 200
	maxTerminalReadLines    = 5000
	defaultTerminalWaitMs   = 5000
	maxTerminalWaitMs       = 30000
)

const (
	hopPending int32 = iota
	hopRunning
	hopCancelled
)

// DesktopBridge routes reverse JSON-RPC calls from neowarpd onto Shell via bounded UI-thread hops.
type DesktopBridge struct {
	sh         *Shell
	hostID     string
	uiTimeout  time.Duration
	mu         sync.Mutex
	client     *ipc.Client
	regCancel  context.CancelFunc
	registered bool
	closed     bool
	headlessMu sync.Mutex
}

var bridgeCapabilities = []string{
	"ui.execute", "terminal.op", "view.dispatch", "status.update",
	"tab.manage", "declarative.views", "canvas.sync", "board.sync", "hot.swap",
}

func newDesktopBridge(sh *Shell) *DesktopBridge {
	hostID := fmt.Sprintf("desktop-%d", os.Getpid())
	if sh != nil && sh.wb != nil && sh.wb.ade != nil {
		hostID = sh.wb.ade.ClientID()
	}
	b := &DesktopBridge{
		sh:        sh,
		hostID:    hostID,
		uiTimeout: defaultBridgeUITimeout,
	}
	if sh != nil && sh.wb != nil && sh.wb.ade != nil {
		sh.wb.ade.SetDaemonRequestHandler(b.handleRequest)
		sh.wb.ade.SetDaemonLifecycleHooks(b.onDaemonConnect, b.onDaemonDisconnect)
		sh.wb.ade.SetDrainingDaemonAttachHook(b.registerDrainingClient)
	}
	return b
}

func (b *DesktopBridge) HostID() string {
	if b == nil {
		return ""
	}
	return b.hostID
}

func (b *DesktopBridge) Registered() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.registered && b.client != nil && !b.client.Closed()
}

func (b *DesktopBridge) SetUITimeout(d time.Duration) {
	if b == nil {
		return
	}
	if d <= 0 {
		d = defaultBridgeUITimeout
	}
	b.mu.Lock()
	b.uiTimeout = d
	b.mu.Unlock()
}

func (b *DesktopBridge) activeClient() *ipc.Client {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	c := b.client
	b.mu.Unlock()
	if c == nil || c.Closed() {
		return nil
	}
	return c
}

func (b *DesktopBridge) detachClientLocked() (context.CancelFunc, *ipc.Client, bool) {
	cancel, client, wasReg := b.regCancel, b.client, b.registered
	b.regCancel, b.client, b.registered = nil, nil, false
	return cancel, client, wasReg
}

func (b *DesktopBridge) onDaemonConnect(client *ipc.Client) {
	if b == nil || client == nil || client.Closed() {
		return
	}
	if b.sh != nil && b.sh.wb != nil && b.sh.wb.ade != nil && b.sh.wb.ade.IsDrainingForSwap() {
		return
	}
	b.mu.Lock()
	if b.closed || b.client == client {
		b.mu.Unlock()
		return
	}
	if b.regCancel != nil {
		b.regCancel()
	}
	parent := context.Background()
	if b.sh != nil && b.sh.lifeCtx != nil {
		parent = b.sh.lifeCtx
	}
	regCtx, cancel := context.WithTimeout(parent, defaultBridgeRegTimeout)
	b.client, b.regCancel, b.registered = client, cancel, false
	hostID := b.hostID
	b.mu.Unlock()

	go func() {
		defer cancel()
		err := client.Call(regCtx, rpcv1.MethodDesktopRegister, map[string]any{
			"host_id": hostID, "capabilities": bridgeCapabilities,
		}, nil)
		if err != nil {
			return
		}
		b.mu.Lock()
		active := b.client == client && !b.closed
		b.mu.Unlock()
		if !active {
			return
		}
		_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "approval"}, nil)
		_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "feed"}, nil)
		_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "swarm"}, nil)
		_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "chat"}, nil)
		_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": ChannelEventTopic}, nil)
		_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "factory"}, nil)
		b.mu.Lock()
		stillActive := b.client == client && !b.closed
		if stillActive {
			b.registered = true
		}
		b.mu.Unlock()
		if stillActive && b.sh != nil {
			b.sh.refreshBoardsAndWarehouseOnConnect(client)
			b.sh.rewatchOpenChatSwarmsOnConnect()
			b.sh.refreshChannelsOnConnect(client)
			b.sh.refreshFactoriesOnConnect(client)
			if b.sh.hasPersistedProjectsDataOnDisk() {
				b.sh.postSurfaceUI(func() {
					if b.sh.wb != nil && b.sh.wb.projectsState != nil &&
						!b.sh.wb.projectsLoaded.Load() &&
						b.sh.wb.projectsCatalogSeq.Load() == 0 &&
						len(b.sh.wb.projectsState.Catalog.Peek().Environments) == 0 {
						b.sh.maybeLoadProjectsCatalogAsync(false)
					}
				})
			}
		}
	}()
}

func (b *DesktopBridge) registerDrainingClient(ctx context.Context, client *ipc.Client) {
	if b == nil || client == nil || client.Closed() {
		return
	}
	if b.sh != nil && b.sh.wb != nil && b.sh.wb.ade != nil && b.sh.wb.ade.IsDrainingForSwap() {
		return
	}
	b.mu.Lock()
	closed := b.closed
	hostID := b.hostID
	b.mu.Unlock()
	if closed {
		return
	}
	regCtx, cancel := boundedRPCCtx(ctx, 2*time.Second)
	defer cancel()
	_ = client.Call(regCtx, rpcv1.MethodDesktopRegister, map[string]any{
		"host_id": hostID, "capabilities": bridgeCapabilities,
	}, nil)
	_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "approval"}, nil)
	_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "feed"}, nil)
	_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "swarm"}, nil)
	_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "chat"}, nil)
	_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": ChannelEventTopic}, nil)
	_ = client.Call(regCtx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "factory"}, nil)
}

func (b *DesktopBridge) onDaemonDisconnect() {
	if b == nil {
		return
	}
	b.mu.Lock()
	cancel, _, _ := b.detachClientLocked()
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if b.sh != nil {
		b.sh.clearSwarmWatched()
		b.sh.factoryLoadedOnce.Store(false)
	}
}

// CloseForHotSwap detaches the bridge without sending desktop.unregister so v2 keeps bridge ownership.
func (b *DesktopBridge) CloseForHotSwap() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	cancel, _, _ := b.detachClientLocked()
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (b *DesktopBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	cancel, client, wasReg := b.detachClientLocked()
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if wasReg && client != nil && !client.Closed() {
		unregCtx, unregCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = client.Call(unregCtx, rpcv1.MethodDesktopUnregister, nil, nil)
		unregCancel()
	}
}

func (b *DesktopBridge) postUIBounded(ctx context.Context, fn func() error) error {
	if fn == nil {
		return nil
	}
	if b == nil || b.sh == nil || b.sh.closed.Load() {
		return unavailableErr(control.ErrRendererUnavailable.Error())
	}
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	timeout := b.uiTimeout
	b.mu.Unlock()
	if timeout <= 0 {
		timeout = defaultBridgeUITimeout
	}

	hopCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := hopCtx.Err(); err != nil {
		return mapHopCtxError(err)
	}

	var state atomic.Int32
	done := make(chan error, 1)
	if b.sh.uiCtx.Post(func() {
		if b.sh.closed.Load() || !state.CompareAndSwap(hopPending, hopRunning) {
			return
		}
		done <- fn()
	}) {
		select {
		case err := <-done:
			return err
		case <-hopCtx.Done():
			state.CompareAndSwap(hopPending, hopCancelled)
			return mapHopCtxError(hopCtx.Err())
		case <-b.sh.lifeCtx.Done():
			state.CompareAndSwap(hopPending, hopCancelled)
			return unavailableErr(control.ErrRendererUnavailable.Error())
		}
	}

	b.headlessMu.Lock()
	defer b.headlessMu.Unlock()
	if b.sh.closed.Load() {
		return unavailableErr(control.ErrRendererUnavailable.Error())
	}
	if err := hopCtx.Err(); err != nil || !state.CompareAndSwap(hopPending, hopRunning) {
		return mapHopCtxError(hopCtx.Err())
	}
	return fn()
}

func postUIResult[T any](b *DesktopBridge, ctx context.Context, fn func() (T, error)) (T, error) {
	var out T
	err := b.postUIBounded(ctx, func() error {
		var ferr error
		out, ferr = fn()
		return ferr
	})
	return out, err
}

func mapHopCtxError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return rpcErr(rpcv1.CodeTimeout, "desktop UI thread timed out")
	}
	return rpcErr(rpcv1.CodeCancelled, "desktop UI request cancelled")
}

func (b *DesktopBridge) handleRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if b == nil || b.sh == nil || b.sh.closed.Load() {
		return nil, unavailableErr(control.ErrRendererUnavailable.Error())
	}
	switch method {
	case rpcv1.MethodDesktopUIExecute:
		return b.handleUIExecute(ctx, params)
	case rpcv1.MethodDesktopTerminalOp:
		return b.handleTerminalOp(ctx, params)
	case rpcv1.MethodDesktopViewDispatch:
		return b.handleViewDispatch(ctx, params)
	case rpcv1.MethodDesktopStatusUpdate:
		return b.handleStatusUpdate(ctx, params)
	case rpcv1.MethodDesktopCanvasSync:
		return b.handleCanvasSync(ctx, params)
	case rpcv1.MethodDesktopBoardSync:
		return b.handleBoardSync(ctx, params)
	case rpcv1.MethodDesktopHotSwap:
		return b.handleHotSwap(ctx, params)
	case rpcv1.MethodEventNotify:
		return b.handleEventNotify(params)
	default:
		return nil, rpcErr(rpcv1.CodeMethodNotFound, "unsupported desktop method: "+method)
	}
}

func (b *DesktopBridge) handleHotSwap(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.DesktopHotSwapParams
	if len(raw) > 0 && strings.TrimSpace(string(raw)) != "null" {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, rpcErr(rpcv1.CodeInvalidParams, "invalid hot-swap params: "+err.Error())
		}
	}
	hc := b.sh.HotUpdate()
	if hc == nil {
		return nil, unavailableErr("hot-update controller unavailable")
	}
	if params.Force {
		hc.clearFailedVersions()
	}
	if _, err := hc.CheckNow(); err != nil {
		return nil, rpcErr(rpcv1.CodeInternalError, "hot-update check failed: "+err.Error())
	}
	return postUIResult(b, ctx, func() (rpcv1.DesktopHotSwapResult, error) {
		return hc.executeRemoteHotSwapOnUI(params), nil
	})
}

func (b *DesktopBridge) handleEventNotify(raw json.RawMessage) (any, error) {
	ev, _ := decodeObj(raw, "event.notify")
	topic, evType := ev.str("topic"), ev.str("type", "event_type")
	if (topic == "feed" || evType == rpcv1.MethodFeedEvent) && b.sh.wb != nil && b.sh.wb.ade != nil {
		if payload := ev.raw("payload"); len(payload) > 0 {
			b.sh.wb.ade.handleFeedEventPayload(payload)
		}
		return map[string]any{"ok": true}, nil
	}
	if (topic == "swarm" || evType == rpcv1.MethodChatSwarmEvent) && b.sh.wb != nil && b.sh.wb.ade != nil {
		if payload := ev.raw("payload"); len(payload) > 0 {
			b.sh.wb.ade.handleSwarmEventPayload(payload)
		}
		return map[string]any{"ok": true}, nil
	}
	if (topic == "" || topic == "approval" || strings.HasPrefix(evType, "approval.") || strings.HasPrefix(evType, "chat.prompt.")) &&
		b.sh.wb != nil && b.sh.wb.ade != nil {
		b.sh.wb.ade.refreshApprovalsFromDaemonAsync()
	}
	return map[string]any{"ok": true}, nil
}

func (b *DesktopBridge) relayViewAction(payload map[string]any) {
	client := b.activeClient()
	if client == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = client.Notify(ctx, rpcv1.MethodEventNotify, map[string]any{
			"source": "desktop", "event_type": rpcv1.MethodViewAction, "payload": payload,
		})
	}()
}

func (sh *Shell) wrapDeclarativeCallbacks(orig declarative.HostCallbacks) declarative.HostCallbacks {
	relay := func(payload map[string]any) {
		if sh.bridge != nil {
			sh.bridge.relayViewAction(payload)
		}
	}
	return declarative.HostCallbacks{
		OnAction: func(a viewsv1.ViewAction) {
			if orig.OnAction != nil {
				orig.OnAction(a)
			}
			relay(map[string]any{"kind": "action", "view_id": a.ViewID, "action_id": a.ActionID, "payload": a.Payload})
		},
		OnPageRequest: func(viewID string, req viewsv1.PageRequest) {
			if orig.OnPageRequest != nil {
				orig.OnPageRequest(viewID, req)
			}
			relay(map[string]any{"kind": "page_request", "view_id": viewID, "offset": req.Offset, "limit": req.Limit})
		},
		OnOpenArtifact: func(viewID string, a viewsv1.ArtifactSpec) {
			if orig.OnOpenArtifact != nil {
				orig.OnOpenArtifact(viewID, a)
			}
			relay(map[string]any{"kind": "open_artifact", "view_id": viewID, "artifact_id": a.ArtifactID, "path": a.Path})
		},
		OnRetry: func(viewID string) {
			if orig.OnRetry != nil {
				orig.OnRetry(viewID)
			}
			relay(map[string]any{"kind": "retry", "view_id": viewID})
		},
		OnForceStop: func(viewID string) {
			if orig.OnForceStop != nil {
				orig.OnForceStop(viewID)
			}
			relay(map[string]any{"kind": "force_stop", "view_id": viewID})
		},
		OnFormSubmit: func(viewID, formID string, values map[string]string) {
			if orig.OnFormSubmit != nil {
				orig.OnFormSubmit(viewID, formID, values)
			}
			relay(map[string]any{"kind": "form_submit", "view_id": viewID, "form_id": formID, "values": values})
		},
		OnEditorCommit: func(viewID, path, content string) {
			if orig.OnEditorCommit != nil {
				orig.OnEditorCommit(viewID, path, content)
			}
			relay(map[string]any{"kind": "editor_commit", "view_id": viewID, "path": path, "content": content})
		},
		OnMarkdownLink: func(viewID, url string) {
			if orig.OnMarkdownLink != nil {
				orig.OnMarkdownLink(viewID, url)
			}
			relay(map[string]any{"kind": "markdown_link", "view_id": viewID, "url": url})
		},
	}
}

type shellFocusSnapshot struct {
	tabID, paneID, chatID, blankID string
	settings                       bool
	factory                        bool
}

func (sh *Shell) captureFocusState() shellFocusSnapshot {
	snap := shellFocusSnapshot{
		chatID:   sh.ActiveChatTabID(),
		blankID:  sh.ActiveBlankTabID(),
		settings: sh.SettingsActive(),
		factory:  sh.FactoryTabActive(),
	}
	if sh.workspace != nil {
		snap.tabID, snap.paneID = sh.workspace.ActiveTabID(), sh.workspace.ActivePaneID()
	}
	return snap
}

func (sh *Shell) restoreFocusState(snap shellFocusSnapshot) {
	if sh.workspace != nil && snap.tabID != "" && snap.tabID != sh.workspace.ActiveTabID() {
		_ = sh.workspace.SelectTab(snap.tabID)
	}
	if snap.factory && sh.FactoryTabOpen() {
		if sh.factoryTabActive != nil {
			sh.factoryTabActive.Set(true)
		}
		if sh.workspace != nil {
			sh.workspace.DetachActiveTab()
		}
	} else {
		sh.clearFactoryTabActive()
	}
	if snap.chatID != "" {
		if sh.activeChatTab != nil {
			sh.activeChatTab.Set(snap.chatID)
		}
		if sh.workspace != nil {
			sh.workspace.DetachActiveTab()
		}
	}
	if snap.blankID != "" {
		if sh.activeBlankTab != nil {
			sh.activeBlankTab.Set(snap.blankID)
		}
		if sh.workspace != nil {
			sh.workspace.DetachActiveTab()
		}
	}
	if snap.settings && sh.settingsState != nil {
		sh.settingsState.Active.Set(true)
		if sh.workspace != nil {
			sh.workspace.DetachActiveTab()
		}
	}
	sh.bumpTabs()
}

func (sh *Shell) clearOverlaysForTerminal() {
	sh.settingsState.Active.Set(false)
	sh.clearFactoryTabActive()
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
}

func (sh *Shell) hasPrimaryTab() bool {
	if sh.workspace != nil && len(sh.workspace.Tabs()) > 0 {
		return true
	}
	if sh.chatTabs != nil && len(sh.chatTabs.Peek()) > 0 {
		return true
	}
	if sh.FactoryTabOpen() {
		return true
	}
	return sh.blankTabs != nil && len(sh.blankTabs.Peek()) > 0
}

func (sh *Shell) focusInspectorPane(pane InspectorPane) {
	if sh.hasPrimaryTab() {
		sh.settingsState.Active.Set(false)
		if !sh.FactoryTabActive() && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" &&
			(sh.workspace == nil || sh.workspace.ActiveTabID() == "") {
			if sh.chatTabs != nil && len(sh.chatTabs.Peek()) > 0 {
				sh.ActivateChatTab(sh.chatTabs.Peek()[0].ID)
			} else if sh.blankTabs != nil && len(sh.blankTabs.Peek()) > 0 {
				sh.ActivateBlankTab(sh.blankTabs.Peek()[0].ID)
			} else if sh.FactoryTabOpen() {
				sh.ActivateFactoryTab()
			}
		}
	}
	sh.openInspectorPane(pane)
}

func (sh *Shell) currentActiveTabID() string {
	if sh.settingsState != nil && sh.settingsState.IsVisible() {
		return "settings"
	}
	if sh.FactoryTabActive() {
		return factoryTabID
	}
	if id := firstNonEmptyString(sh.ActiveBlankTabID(), sh.ActiveChatTabID()); id != "" {
		return id
	}
	if sh.workspace != nil {
		return sh.workspace.ActiveTabID()
	}
	return "legacy"
}

func (sh *Shell) jumpToTab(tabID string) bool {
	clean := strings.TrimSpace(tabID)
	if clean == "" {
		return false
	}
	if clean == factoryTabID {
		return sh.ActivateFactoryTab()
	}
	if strings.HasPrefix(clean, chatTabPrefix) {
		return sh.ActivateChatTab(clean)
	}
	if strings.HasPrefix(clean, blankTabPrefix) {
		return sh.ActivateBlankTab(clean)
	}
	if sh.workspace == nil {
		return false
	}
	if _, ok := sh.workspace.Manager().Tab(clean); !ok {
		return false
	}
	sh.settingsState.Active.Set(false)
	return sh.SelectTab(clean) == nil
}

func (sh *Shell) openManagedTerminalTab(ctx context.Context, cwd, shellName, title string, focus bool) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	prev := sh.captureFocusState()
	spec := sh.defaultLaunchSpec()
	if cwd != "" {
		spec.CWD = cwd
	}
	if shellName != "" {
		applyConfiguredStartupShell(&spec, shellName, "")
	}
	tab, err := sh.workspace.OpenTabWithTitle(ctx, spec, title)
	if err != nil {
		return termcontract.TabState{}, err
	}
	sh.insertTabInOrder(tab.ID, "")
	if !focus {
		sh.restoreFocusState(prev)
		return tab, nil
	}
	sh.clearOverlaysForTerminal()
	sh.syncActiveTabMetadata()
	sh.focusActiveTerminal()
	return tab, nil
}

func (sh *Shell) openManagedChatTab(title string, focus bool) string {
	if focus {
		return sh.OpenChatTab(title)
	}
	if sh.wb == nil || sh.wb.ade == nil || sh.chatTabs == nil {
		return ""
	}
	sessID := newDesktopChatSessionID("chat")
	tabID := chatTabPrefix + sessID
	cleanTitle := firstNonEmptyString(title, sh.T(i18n.KeyChatTitle))
	if sh.openConfiguredChatSessionWithOptions(sessID, cleanTitle, chatOpenOptions{}) == nil {
		return ""
	}
	cur := append([]chatTabEntry(nil), sh.chatTabs.Peek()...)
	sh.chatTabs.Set(append(cur, chatTabEntry{ID: tabID, SessionID: sessID, Title: cleanTitle}))
	sh.insertTabInOrder(tabID, "")
	sh.bumpTabs()
	return tabID
}

func (sh *Shell) openManagedBlankTab(title string, focus bool) string {
	if focus {
		return sh.OpenBlankTab()
	}
	if sh.blankTabs == nil {
		return ""
	}
	tabID := fmt.Sprintf("%s%d", blankTabPrefix, sh.blankSeq.Add(1))
	cleanTitle := firstNonEmptyString(title, sh.T(i18n.KeyShellNewTab))
	cur := append([]blankTabEntry(nil), sh.blankTabs.Peek()...)
	sh.blankTabs.Set(append(cur, blankTabEntry{ID: tabID, Title: cleanTitle}))
	sh.insertTabInOrder(tabID, "")
	sh.bumpTabs()
	return tabID
}

func rpcErr(code int, msg string) error { return &rpcv1.Error{Code: code, Message: msg} }
func invalidParams(msg string) error    { return rpcErr(rpcv1.CodeInvalidParams, msg) }
func unavailableErr(msg string) error   { return rpcErr(rpcv1.CodePluginUnavailable, msg) }
func notFoundErr(format string, args ...any) error {
	return rpcErr(rpcv1.CodeNotFound, fmt.Sprintf(format, args...))
}

type rawObj map[string]json.RawMessage

func decodeObj(raw json.RawMessage, label string) (rawObj, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return rawObj{}, nil
	}
	var m rawObj
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, invalidParams("invalid " + label + " params: " + err.Error())
	}
	return m, nil
}

func decodeField[T any](m rawObj, keys ...string) (T, bool) {
	for _, k := range keys {
		if v := m[k]; len(v) > 0 && string(v) != "null" {
			var out T
			if json.Unmarshal(v, &out) == nil {
				return out, true
			}
		}
	}
	var zero T
	return zero, false
}

func (m rawObj) raw(keys ...string) json.RawMessage {
	for _, k := range keys {
		if v := m[k]; len(v) > 0 && string(v) != "null" {
			return v
		}
	}
	return nil
}

func (m rawObj) str(keys ...string) string {
	for _, k := range keys {
		if s, ok := decodeField[string](m, k); ok {
			if clean := strings.TrimSpace(s); clean != "" {
				return clean
			}
		}
	}
	return ""
}

func (m rawObj) rawStr(keys ...string) string { s, _ := decodeField[string](m, keys...); return s }

func (m rawObj) strPtr(keys ...string) *string {
	if s, ok := decodeField[string](m, keys...); ok {
		return &s
	}
	return nil
}

func (m rawObj) boolean(keys ...string) bool {
	for _, k := range keys {
		if b, ok := decodeField[bool](m, k); ok && b {
			return true
		}
	}
	return false
}

func (m rawObj) u64(keys ...string) uint64 {
	for _, k := range keys {
		if n, ok := decodeField[uint64](m, k); ok && n != 0 {
			return n
		}
	}
	return 0
}

func (m rawObj) i(fallback int, keys ...string) int {
	if n, ok := decodeField[int](m, keys...); ok {
		return n
	}
	return fallback
}

func (m rawObj) f64(keys ...string) float64 { v, _ := decodeField[float64](m, keys...); return v }

func collectPaneIDs(node *termcontract.PaneNode) []string {
	if node == nil {
		return nil
	}
	if node.IsLeaf() {
		if node.ID == "" {
			return nil
		}
		return []string{node.ID}
	}
	return append(collectPaneIDs(node.First), collectPaneIDs(node.Second)...)
}

func tailPlainText(raw string, maxLines int) (string, int, int) {
	if raw == "" {
		return "", 0, 0
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	total := len(lines)
	if total == 0 {
		return "", 0, 0
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n"), len(lines), total
}
