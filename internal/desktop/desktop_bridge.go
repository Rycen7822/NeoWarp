package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/preview"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui/editor"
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

// DesktopBridge wires reverse JSON-RPC 2.0 control calls from neowarpd into
// the live MyGo Shell using bounded UI-thread hops and background-first
// non-focusing executors.
type DesktopBridge struct {
	sh        *Shell
	hostID    string
	uiTimeout time.Duration

	mu         sync.Mutex
	client     *ipc.Client
	regCancel  context.CancelFunc
	registered bool
	closed     bool

	headlessMu sync.Mutex
}

type desktopRegisterParams struct {
	HostID       string   `json:"host_id"`
	Capabilities []string `json:"capabilities"`
}

func desktopBridgeCapabilities() []string {
	return []string{
		"ui.execute",
		"terminal.op",
		"view.dispatch",
		"status.update",
		"tab.manage",
		"declarative.views",
	}
}

func newDesktopBridge(sh *Shell) *DesktopBridge {
	b := &DesktopBridge{
		sh:        sh,
		hostID:    fmt.Sprintf("neowarp-desktop-%d", os.Getpid()),
		uiTimeout: defaultBridgeUITimeout,
	}
	if sh != nil && sh.wb != nil && sh.wb.ade != nil {
		sh.wb.ade.SetDaemonRequestHandler(b.handleRequest)
		sh.wb.ade.SetDaemonLifecycleHooks(b.onDaemonConnect, b.onDaemonDisconnect)
	}
	return b
}

// HostID returns the desktop bridge registration identifier.
func (b *DesktopBridge) HostID() string {
	if b == nil {
		return ""
	}
	return b.hostID
}

// Registered reports whether desktop.register has succeeded on the active client.
func (b *DesktopBridge) Registered() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.registered && b.client != nil && !b.client.Closed()
}

// SetUITimeout overrides the bounded UI hop timeout (primarily for tests).
func (b *DesktopBridge) SetUITimeout(d time.Duration) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if d > 0 {
		b.uiTimeout = d
	} else {
		b.uiTimeout = defaultBridgeUITimeout
	}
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

func (b *DesktopBridge) onDaemonConnect(client *ipc.Client) {
	if b == nil || client == nil || client.Closed() {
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
	b.client = client
	b.regCancel = cancel
	b.registered = false
	hostID := b.hostID
	b.mu.Unlock()

	go func() {
		defer cancel()
		err := client.Call(regCtx, rpcv1.MethodDesktopRegister, desktopRegisterParams{
			HostID:       hostID,
			Capabilities: desktopBridgeCapabilities(),
		}, nil)
		b.mu.Lock()
		if b.client == client && !b.closed && err == nil {
			b.registered = true
		}
		b.mu.Unlock()
	}()
}

func (b *DesktopBridge) onDaemonDisconnect() {
	if b == nil {
		return
	}
	b.mu.Lock()
	cancel := b.regCancel
	b.regCancel = nil
	b.client = nil
	b.registered = false
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Close unregisters the active bridge (best-effort, bounded) and clears state.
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
	cancel := b.regCancel
	client := b.client
	wasReg := b.registered
	b.regCancel = nil
	b.client = nil
	b.registered = false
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
		return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: control.ErrRendererUnavailable.Error()}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	timeout := b.uiTimeout
	if timeout <= 0 {
		timeout = defaultBridgeUITimeout
	}
	b.mu.Unlock()

	hopCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := hopCtx.Err(); err != nil {
		return mapHopCtxError(err)
	}

	var state atomic.Int32
	done := make(chan error, 1)
	wrapped := func() {
		if b.sh.closed.Load() || !state.CompareAndSwap(hopPending, hopRunning) {
			return
		}
		done <- fn()
	}

	if b.sh.uiCtx.Post(wrapped) {
		lifeDone := b.sh.lifeCtx.Done()
		select {
		case err := <-done:
			return err
		case <-hopCtx.Done():
			state.CompareAndSwap(hopPending, hopCancelled)
			return mapHopCtxError(hopCtx.Err())
		case <-lifeDone:
			state.CompareAndSwap(hopPending, hopCancelled)
			return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: control.ErrRendererUnavailable.Error()}
		}
	}

	b.headlessMu.Lock()
	defer b.headlessMu.Unlock()
	if b.sh.closed.Load() {
		return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: control.ErrRendererUnavailable.Error()}
	}
	if err := hopCtx.Err(); err != nil {
		return mapHopCtxError(err)
	}
	if !state.CompareAndSwap(hopPending, hopRunning) {
		return mapHopCtxError(hopCtx.Err())
	}
	return fn()
}

func mapHopCtxError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &rpcv1.Error{Code: rpcv1.CodeTimeout, Message: "desktop UI thread timed out"}
	}
	return &rpcv1.Error{Code: rpcv1.CodeCancelled, Message: "desktop UI request cancelled"}
}

func (b *DesktopBridge) handleRequest(
	ctx context.Context,
	method string,
	params json.RawMessage,
) (any, error) {
	if b == nil || b.sh == nil || b.sh.closed.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: control.ErrRendererUnavailable.Error()}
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
	default:
		return nil, &rpcv1.Error{Code: rpcv1.CodeMethodNotFound, Message: "unsupported desktop method: " + method}
	}
}

type desktopUIExecuteParams struct {
	control.UIActionRequest
	TabKind string         `json:"tab_kind,omitempty"`
	TabID   string         `json:"tab_id,omitempty"`
	Title   string         `json:"title,omitempty"`
	CWD     string         `json:"cwd,omitempty"`
	Args    map[string]any `json:"args,omitempty"`
}

func (b *DesktopBridge) handleUIExecute(ctx context.Context, raw json.RawMessage) (any, error) {
	var req desktopUIExecuteParams
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid ui execute params: " + err.Error()}
	}
	kind := strings.TrimSpace(string(req.Kind))
	switch kind {
	case string(control.UIActionFileOpen):
		return b.execFileOpen(ctx, req.UIActionRequest)
	case string(control.UIActionFileDiff):
		return b.execFileDiff(ctx, req.UIActionRequest)
	case string(control.UIActionFileOpenChanged):
		return b.execFileOpenChanged(ctx, req.UIActionRequest)
	case string(control.UIActionBotChatsOpen):
		return b.execBotChatsOpen(ctx, req.UIActionRequest)
	case string(control.UIActionOfferProposal):
		return b.execOfferProposal(ctx, req.UIActionRequest)
	case "tab.list":
		return b.execTabList(ctx)
	case "tab.create":
		return b.execTabCreate(ctx, req)
	case "tab.focus":
		return b.execTabFocus(ctx, req)
	case "tab.close":
		return b.execTabClose(ctx, req)
	default:
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: fmt.Sprintf("unknown ui action kind %q", kind)}
	}
}

func (b *DesktopBridge) execFileOpen(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	path := strings.TrimSpace(req.Path)
	if path == "" {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "file.open requires path"}
	}
	if req.Line < 0 || req.Column < 0 || (req.Column > 0 && req.Line <= 0) {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid line/column"}
	}
	if b.sh.wb == nil || b.sh.wb.previewState == nil {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "preview panel unavailable"}
	}
	baseDir := strings.TrimSpace(req.WorktreeRoot)
	if baseDir == "" {
		baseDir = b.sh.activeWorkspaceRoot()
	}
	link, err := preview.ResolveLink(path, baseDir, b.sh.wb.host, b.sh.wb.mapper)
	if err != nil {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	var receipt control.UIActionReceipt
	err = b.postUIBounded(ctx, func() error {
		if openErr := b.sh.wb.previewState.OpenLink(ctx, link); openErr != nil {
			return openErr
		}
		if req.Line > 0 {
			if ed := b.sh.wb.previewState.EditorState(); ed != nil {
				col := max(req.Column-1, 0)
				ed.GoTo(editor.Pos{Line: req.Line - 1, Col: col})
				ed.ScrollTo(req.Line - 1)
			}
		}
		if req.Focus {
			b.sh.settingsState.Active.Set(false)
			b.sh.openInspectorPane(PanePreview)
		}
		receipt = control.UIActionReceipt{
			TabID:   b.sh.currentActiveTabID(),
			Focused: req.Focus,
			Opened:  []string{link.HostPath},
		}
		return nil
	})
	return receipt, err
}

func (b *DesktopBridge) execFileDiff(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	path := strings.TrimSpace(req.Path)
	if path == "" {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "file.diff requires path"}
	}
	if b.sh.wb == nil || b.sh.wb.reviewState == nil {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "review panel unavailable"}
	}
	root := strings.TrimSpace(req.WorktreeRoot)
	if root == "" {
		root = b.sh.activeWorkspaceRoot()
	}
	resolved := path
	if root != "" && !filepath.IsAbs(path) {
		resolved = filepath.Join(root, path)
	}
	var receipt control.UIActionReceipt
	err := b.postUIBounded(ctx, func() error {
		if root != "" && strings.TrimSpace(b.sh.wb.reviewState.RepoRoot()) == "" {
			b.sh.wb.reviewState.SetRepoRoot(root)
		}
		if root != "" {
			b.sh.refreshGitAsync(root, "")
		}
		for _, card := range b.sh.wb.reviewState.WorktreeCards() {
			if card.Path == path || filepath.Clean(card.Path) == filepath.Clean(path) {
				b.sh.wb.reviewState.SetCardExpanded(card.ID, true)
			}
		}
		if req.Focus {
			b.sh.settingsState.Active.Set(false)
			b.sh.openInspectorPane(PaneReview)
		}
		receipt = control.UIActionReceipt{
			TabID:   b.sh.currentActiveTabID(),
			Focused: req.Focus,
			Opened:  []string{resolved},
		}
		return nil
	})
	return receipt, err
}

func (b *DesktopBridge) execFileOpenChanged(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	if b.sh.wb == nil || b.sh.wb.reviewState == nil {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "review panel unavailable"}
	}
	root := strings.TrimSpace(req.WorktreeRoot)
	if root == "" {
		root = b.sh.activeWorkspaceRoot()
	}
	var receipt control.UIActionReceipt
	err := b.postUIBounded(ctx, func() error {
		if root != "" {
			b.sh.refreshGitAsync(root, "")
		}
		cards := b.sh.wb.reviewState.WorktreeCards()
		opened := make([]string, 0, len(cards))
		for _, c := range cards {
			opened = append(opened, c.Path)
		}
		if req.Focus {
			b.sh.settingsState.Active.Set(false)
			b.sh.openInspectorPane(PaneReview)
		}
		receipt = control.UIActionReceipt{
			TabID:   b.sh.currentActiveTabID(),
			Focused: req.Focus,
			Opened:  opened,
		}
		return nil
	})
	return receipt, err
}

func (b *DesktopBridge) execBotChatsOpen(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	chatID := strings.TrimSpace(req.ChatID)
	if chatID == "" {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "bot.chats.open requires chat_id"}
	}
	var receipt control.UIActionReceipt
	err := b.postUIBounded(ctx, func() error {
		tabID := b.sh.OpenBotChatTab(req.BotID, chatID, "", req.Focus)
		if tabID == "" {
			return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "chat host unavailable"}
		}
		receipt = control.UIActionReceipt{
			TabID:   tabID,
			Focused: req.Focus,
			Opened:  []string{tabID},
		}
		return nil
	})
	return receipt, err
}

func (b *DesktopBridge) execOfferProposal(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	if strings.TrimSpace(req.OfferTitle) == "" {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "offer.proposal requires offer_title"}
	}
	var receipt control.UIActionReceipt
	err := b.postUIBounded(ctx, func() error {
		if b.sh.toasts != nil {
			b.sh.toasts.Push(kit.ToastItem{
				Title:   req.OfferTitle,
				Message: req.OfferSummary,
				Tone:    kit.ToastInfo,
			})
		}
		receipt = control.UIActionReceipt{TabID: b.sh.currentActiveTabID(), Focused: false}
		return nil
	})
	return receipt, err
}

type desktopTabInfo struct {
	TabID   string   `json:"tab_id"`
	Kind    string   `json:"kind"`
	Title   string   `json:"title"`
	CWD     string   `json:"cwd,omitempty"`
	Active  bool     `json:"active"`
	PaneIDs []string `json:"pane_ids,omitempty"`
}

func (b *DesktopBridge) execTabList(ctx context.Context) (any, error) {
	var out struct {
		Tabs        []desktopTabInfo `json:"tabs"`
		ActiveTabID string           `json:"active_tab_id"`
	}
	err := b.postUIBounded(ctx, func() error {
		activeID := b.sh.currentActiveTabID()
		out.ActiveTabID = activeID
		if b.sh.workspace != nil {
			for _, tab := range b.sh.workspace.Tabs() {
				out.Tabs = append(out.Tabs, desktopTabInfo{
					TabID:   tab.ID,
					Kind:    "terminal",
					Title:   tab.Title,
					CWD:     tab.CWD,
					Active:  tab.ID == activeID,
					PaneIDs: collectPaneIDs(tab.Root),
				})
			}
		}
		if b.sh.chatTabs != nil {
			for _, c := range b.sh.chatTabs.Peek() {
				out.Tabs = append(out.Tabs, desktopTabInfo{
					TabID:  c.ID,
					Kind:   "chat",
					Title:  c.Title,
					CWD:    c.WorkspaceDir,
					Active: c.ID == activeID,
				})
			}
		}
		if b.sh.blankTabs != nil {
			for _, bl := range b.sh.blankTabs.Peek() {
				out.Tabs = append(out.Tabs, desktopTabInfo{
					TabID:  bl.ID,
					Kind:   "blank",
					Title:  bl.Title,
					CWD:    bl.WorkspaceDir,
					Active: bl.ID == activeID,
				})
			}
		}
		return nil
	})
	return out, err
}

func (b *DesktopBridge) execTabCreate(ctx context.Context, req desktopUIExecuteParams) (control.UIActionReceipt, error) {
	tabKind := strings.ToLower(strings.TrimSpace(firstNonEmptyString(req.TabKind, stringArg(req.Args, "kind"))))
	if tabKind == "" {
		tabKind = "terminal"
	}
	if tabKind != "terminal" && tabKind != "chat" && tabKind != "file" {
		return control.UIActionReceipt{}, &rpcv1.Error{
			Code:    rpcv1.CodeInvalidParams,
			Message: fmt.Sprintf("unsupported tab kind %q", tabKind),
		}
	}
	title := strings.TrimSpace(firstNonEmptyString(req.Title, stringArg(req.Args, "title")))
	cwd := strings.TrimSpace(firstNonEmptyString(req.CWD, stringArg(req.Args, "cwd")))
	focus := req.Focus || boolArg(req.Args, "focus")
	filePath := strings.TrimSpace(firstNonEmptyString(req.Path, stringArg(req.Args, "path")))

	var receipt control.UIActionReceipt
	err := b.postUIBounded(ctx, func() error {
		switch tabKind {
		case "terminal":
			tab, err := b.sh.openManagedTerminalTab(ctx, cwd, "", title, focus)
			if err != nil {
				return err
			}
			receipt = control.UIActionReceipt{TabID: tab.ID, Focused: focus, Opened: []string{tab.ID}}
		case "chat":
			tabID := b.sh.openManagedChatTab(title, focus)
			if tabID == "" {
				return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "chat host unavailable"}
			}
			receipt = control.UIActionReceipt{TabID: tabID, Focused: focus, Opened: []string{tabID}}
		case "file":
			if filePath != "" {
				if err := b.sh.OpenBotFilePreview(filePath, focus); err != nil {
					return err
				}
				receipt = control.UIActionReceipt{
					TabID:   b.sh.currentActiveTabID(),
					Focused: focus,
					Opened:  []string{filePath},
				}
				return nil
			}
			tabID := b.sh.openManagedBlankTab(title, focus)
			receipt = control.UIActionReceipt{TabID: tabID, Focused: focus, Opened: []string{tabID}}
		}
		return nil
	})
	return receipt, err
}

func (b *DesktopBridge) execTabFocus(ctx context.Context, req desktopUIExecuteParams) (control.UIActionReceipt, error) {
	tabID := strings.TrimSpace(firstNonEmptyString(req.TabID, stringArg(req.Args, "tab_id")))
	if tabID == "" {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "tab.focus requires tab_id"}
	}
	var receipt control.UIActionReceipt
	err := b.postUIBounded(ctx, func() error {
		if !b.sh.jumpToTab(tabID) {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("tab %q not found", tabID)}
		}
		receipt = control.UIActionReceipt{TabID: tabID, Focused: true}
		return nil
	})
	return receipt, err
}

func (b *DesktopBridge) execTabClose(ctx context.Context, req desktopUIExecuteParams) (control.UIActionReceipt, error) {
	tabID := strings.TrimSpace(firstNonEmptyString(req.TabID, stringArg(req.Args, "tab_id")))
	if tabID == "" {
		return control.UIActionReceipt{}, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "tab.close requires tab_id"}
	}
	var receipt control.UIActionReceipt
	err := b.postUIBounded(ctx, func() error {
		switch {
		case strings.HasPrefix(tabID, chatTabPrefix):
			if !b.sh.CloseChatTab(tabID) {
				return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("chat tab %q not found", tabID)}
			}
		case strings.HasPrefix(tabID, blankTabPrefix):
			if !b.sh.CloseBlankTab(tabID) {
				return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("blank tab %q not found", tabID)}
			}
		default:
			if err := b.sh.CloseTab(tabID); err != nil {
				if errors.Is(err, session.ErrTabNotFound) {
					return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
				}
				return err
			}
		}
		receipt = control.UIActionReceipt{TabID: tabID, Focused: false}
		return nil
	})
	return receipt, err
}

type desktopTerminalOpParams struct {
	Op   string         `json:"op"`
	Args map[string]any `json:"args,omitempty"`
}

func (b *DesktopBridge) handleTerminalOp(ctx context.Context, raw json.RawMessage) (any, error) {
	var req desktopTerminalOpParams
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid terminal op params: " + err.Error()}
	}
	if b.sh.workspace == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "terminal workspace unavailable"}
	}
	switch strings.TrimSpace(req.Op) {
	case "terminal.list":
		return b.execTerminalList(ctx, req.Args)
	case "terminal.create":
		return b.execTerminalCreate(ctx, req.Args)
	case "terminal.split":
		return b.execTerminalSplit(ctx, req.Args)
	case "terminal.send":
		return b.execTerminalSend(ctx, req.Args)
	case "terminal.read":
		return b.execTerminalRead(ctx, req.Args)
	case "terminal.wait":
		return b.execTerminalWait(ctx, req.Args)
	case "terminal.close":
		return b.execTerminalClose(ctx, req.Args)
	default:
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: fmt.Sprintf("unknown terminal op %q", req.Op)}
	}
}

type desktopTerminalPaneInfo struct {
	PaneID      string `json:"pane_id"`
	TabID       string `json:"tab_id"`
	Title       string `json:"title"`
	CWD         string `json:"cwd,omitempty"`
	Active      bool   `json:"active"`
	HasTerminal bool   `json:"has_terminal"`
}

func (b *DesktopBridge) execTerminalList(ctx context.Context, args map[string]any) (any, error) {
	tabFilter := strings.TrimSpace(stringArg(args, "tab_id"))
	var out struct {
		Panes        []desktopTerminalPaneInfo `json:"panes"`
		ActivePaneID string                    `json:"active_pane_id"`
		ActiveTabID  string                    `json:"active_tab_id"`
	}
	err := b.postUIBounded(ctx, func() error {
		activePane := b.sh.workspace.ActivePaneID()
		activeTab := b.sh.workspace.ActiveTabID()
		out.ActivePaneID = activePane
		out.ActiveTabID = activeTab
		for _, tab := range b.sh.workspace.Tabs() {
			if tabFilter != "" && tab.ID != tabFilter {
				continue
			}
			for _, pid := range collectPaneIDs(tab.Root) {
				cwd := b.sh.workspace.PaneCWD(pid)
				if cwd == "" {
					cwd = tab.CWD
				}
				out.Panes = append(out.Panes, desktopTerminalPaneInfo{
					PaneID:      pid,
					TabID:       tab.ID,
					Title:       tab.Title,
					CWD:         cwd,
					Active:      pid == activePane && tab.ID == activeTab,
					HasTerminal: b.sh.workspace.TerminalForPane(pid) != nil,
				})
			}
		}
		return nil
	})
	return out, err
}

func (b *DesktopBridge) execTerminalCreate(ctx context.Context, args map[string]any) (any, error) {
	cwd := strings.TrimSpace(stringArg(args, "cwd"))
	shellName := strings.TrimSpace(stringArg(args, "shell"))
	title := strings.TrimSpace(stringArg(args, "title"))
	focus := boolArg(args, "focus")
	var out struct {
		TabID   string `json:"tab_id"`
		PaneID  string `json:"pane_id"`
		CWD     string `json:"cwd,omitempty"`
		Focused bool   `json:"focused"`
	}
	err := b.postUIBounded(ctx, func() error {
		tab, err := b.sh.openManagedTerminalTab(ctx, cwd, shellName, title, focus)
		if err != nil {
			return err
		}
		out.TabID = tab.ID
		out.PaneID = tab.ActivePaneID
		out.CWD = tab.CWD
		out.Focused = focus
		return nil
	})
	return out, err
}

func (b *DesktopBridge) execTerminalSplit(ctx context.Context, args map[string]any) (any, error) {
	paneID := strings.TrimSpace(stringArg(args, "pane_id"))
	if paneID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "terminal.split requires pane_id"}
	}
	dir := termcontract.SplitHorizontal
	switch strings.ToLower(strings.TrimSpace(stringArg(args, "direction"))) {
	case "", "horizontal":
		dir = termcontract.SplitHorizontal
	case "vertical":
		dir = termcontract.SplitVertical
	default:
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "direction must be horizontal or vertical"}
	}
	cwd := strings.TrimSpace(stringArg(args, "cwd"))
	focus := boolArg(args, "focus")

	var out struct {
		TabID     string `json:"tab_id"`
		PaneID    string `json:"pane_id"`
		Direction string `json:"direction"`
		Focused   bool   `json:"focused"`
	}
	err := b.postUIBounded(ctx, func() error {
		if !b.sh.workspace.HasLivePane(paneID) {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("pane %q not found", paneID)}
		}
		prevTab := b.sh.workspace.ActiveTabID()
		prevPane := b.sh.workspace.ActivePaneID()
		prevChat := b.sh.ActiveChatTabID()
		prevBlank := b.sh.ActiveBlankTabID()
		prevSettings := b.sh.SettingsActive()

		before := make(map[string]struct{})
		for _, tab := range b.sh.workspace.Tabs() {
			for _, pid := range collectPaneIDs(tab.Root) {
				before[pid] = struct{}{}
			}
		}

		spec := b.sh.defaultLaunchSpec()
		if cwd != "" {
			spec.CWD = cwd
		}
		updated, err := b.sh.workspace.SplitPane(ctx, paneID, dir, spec)
		if err != nil {
			return err
		}
		newPaneID := updated.ActivePaneID
		for _, pid := range collectPaneIDs(updated.Root) {
			if _, existed := before[pid]; !existed {
				newPaneID = pid
				break
			}
		}
		if !focus {
			if prevPane != "" && b.sh.workspace.HasLivePane(prevPane) {
				_ = b.sh.workspace.Manager().FocusPane(prevPane)
			}
			b.sh.restoreActiveFocusState(prevTab, prevChat, prevBlank, prevSettings)
		} else {
			b.sh.settingsState.Active.Set(false)
			if b.sh.activeChatTab != nil {
				b.sh.activeChatTab.Set("")
			}
			if b.sh.activeBlankTab != nil {
				b.sh.activeBlankTab.Set("")
			}
			_ = b.sh.workspace.FocusPane(newPaneID)
			b.sh.syncActiveTabMetadata()
			b.sh.focusActiveTerminal()
		}
		out.TabID = updated.ID
		out.PaneID = newPaneID
		out.Direction = string(dir)
		out.Focused = focus
		return nil
	})
	return out, err
}

func (b *DesktopBridge) execTerminalSend(ctx context.Context, args map[string]any) (any, error) {
	paneID := strings.TrimSpace(stringArg(args, "pane_id"))
	if paneID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "terminal.send requires pane_id"}
	}
	input := stringArg(args, "input")
	if input == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "terminal.send requires non-empty input"}
	}
	payload := input
	if boolArg(args, "enter") && !strings.HasSuffix(payload, "\r") && !strings.HasSuffix(payload, "\n") {
		payload += "\r"
	}
	var term *terminal.Terminal
	err := b.postUIBounded(ctx, func() error {
		term = b.sh.workspace.TerminalForPane(paneID)
		if term == nil {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("terminal pane %q not found", paneID)}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := term.SendContext(ctx, []byte(payload)); err != nil {
		return nil, err
	}
	return map[string]any{
		"pane_id":       paneID,
		"bytes_written": len(payload),
	}, nil
}

func (b *DesktopBridge) execTerminalRead(ctx context.Context, args map[string]any) (any, error) {
	paneID := strings.TrimSpace(stringArg(args, "pane_id"))
	if paneID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "terminal.read requires pane_id"}
	}
	maxLines := intArg(args, "lines", defaultTerminalReadMax)
	if maxLines <= 0 {
		maxLines = defaultTerminalReadMax
	}
	if maxLines > maxTerminalReadLines {
		maxLines = maxTerminalReadLines
	}

	var term *terminal.Terminal
	err := b.postUIBounded(ctx, func() error {
		term = b.sh.workspace.TerminalForPane(paneID)
		if term == nil {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("terminal pane %q not found", paneID)}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	text, lineCount, totalLines := tailPlainText(term.Text(), maxLines)
	return map[string]any{
		"pane_id":     paneID,
		"text":        text,
		"lines":       lineCount,
		"total_lines": totalLines,
	}, nil
}

func (b *DesktopBridge) execTerminalWait(ctx context.Context, args map[string]any) (any, error) {
	paneID := strings.TrimSpace(stringArg(args, "pane_id"))
	if paneID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "terminal.wait requires pane_id"}
	}
	pattern := stringArg(args, "pattern")
	timeoutMs := intArg(args, "timeout_ms", defaultTerminalWaitMs)
	if timeoutMs <= 0 {
		timeoutMs = defaultTerminalWaitMs
	}
	if timeoutMs > maxTerminalWaitMs {
		timeoutMs = maxTerminalWaitMs
	}

	var re *regexp.Regexp
	if pattern != "" {
		if compiled, err := regexp.Compile(pattern); err == nil {
			re = compiled
		}
	}
	matches := func(text string) bool {
		if pattern == "" {
			if ps, ok := b.sh.workspace.PanePromptState(paneID); ok {
				return ps.Phase != session.PromptPhaseRunning
			}
			return true
		}
		if re != nil {
			return re.MatchString(text)
		}
		return strings.Contains(text, pattern)
	}

	var term *terminal.Terminal
	err := b.postUIBounded(ctx, func() error {
		term = b.sh.workspace.TerminalForPane(paneID)
		if term == nil {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("terminal pane %q not found", paneID)}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	started := time.Now()
	if cur := term.Text(); matches(cur) {
		tail, _, _ := tailPlainText(cur, defaultTerminalReadMax)
		return map[string]any{
			"pane_id":    paneID,
			"matched":    true,
			"timed_out":  false,
			"text":       tail,
			"elapsed_ms": time.Since(started).Milliseconds(),
		}, nil
	}

	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	dirtyCh := make(chan struct{}, 1)
	signalDirty := func() {
		select {
		case dirtyCh <- struct{}{}:
		default:
		}
	}
	mirror, merr := term.NewMirrorWithCallback(signalDirty)
	if merr == nil && mirror != nil {
		defer mirror.Close()
	}

	var fallbackCh <-chan time.Time
	if merr != nil {
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		fallbackCh = ticker.C
	}

	for {
		select {
		case <-dirtyCh:
			if cur := term.Text(); matches(cur) {
				tail, _, _ := tailPlainText(cur, defaultTerminalReadMax)
				return map[string]any{
					"pane_id":    paneID,
					"matched":    true,
					"timed_out":  false,
					"text":       tail,
					"elapsed_ms": time.Since(started).Milliseconds(),
				}, nil
			}
		case <-fallbackCh:
			if cur := term.Text(); matches(cur) {
				tail, _, _ := tailPlainText(cur, defaultTerminalReadMax)
				return map[string]any{
					"pane_id":    paneID,
					"matched":    true,
					"timed_out":  false,
					"text":       tail,
					"elapsed_ms": time.Since(started).Milliseconds(),
				}, nil
			}
		case <-term.Done():
			cur := term.Text()
			tail, _, _ := tailPlainText(cur, defaultTerminalReadMax)
			return map[string]any{
				"pane_id":    paneID,
				"matched":    matches(cur),
				"timed_out":  false,
				"exited":     true,
				"text":       tail,
				"elapsed_ms": time.Since(started).Milliseconds(),
			}, nil
		case <-waitCtx.Done():
			cur := term.Text()
			tail, _, _ := tailPlainText(cur, defaultTerminalReadMax)
			return map[string]any{
				"pane_id":    paneID,
				"matched":    matches(cur),
				"timed_out":  errors.Is(waitCtx.Err(), context.DeadlineExceeded),
				"text":       tail,
				"elapsed_ms": time.Since(started).Milliseconds(),
			}, nil
		}
	}
}

func (b *DesktopBridge) execTerminalClose(ctx context.Context, args map[string]any) (any, error) {
	paneID := strings.TrimSpace(stringArg(args, "pane_id"))
	if paneID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "terminal.close requires pane_id"}
	}
	err := b.postUIBounded(ctx, func() error {
		if !b.sh.workspace.HasLivePane(paneID) {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("pane %q not found", paneID)}
		}
		if err := b.sh.workspace.ClosePane(paneID); err != nil {
			return err
		}
		b.sh.syncActiveTabMetadata()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"pane_id": paneID, "closed": true}, nil
}

type desktopViewDispatchParams struct {
	Op     string          `json:"op"`
	Params json.RawMessage `json:"params,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
}

func (b *DesktopBridge) handleViewDispatch(ctx context.Context, raw json.RawMessage) (any, error) {
	var req desktopViewDispatchParams
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid view dispatch params: " + err.Error()}
	}
	if b.sh.wb == nil || b.sh.wb.ade == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "ade host unavailable"}
	}
	payload := req.Params
	if len(payload) == 0 {
		payload = req.Args
	}
	switch strings.TrimSpace(req.Op) {
	case rpcv1.MethodViewOpen:
		return b.execViewOpen(ctx, payload)
	case rpcv1.MethodViewPatch:
		return b.execViewPatch(ctx, payload)
	case rpcv1.MethodViewClose:
		return b.execViewClose(ctx, payload)
	case rpcv1.MethodViewSnapshot:
		return b.execViewSnapshot(ctx, payload)
	case rpcv1.MethodViewAction:
		return b.execViewAction(ctx, payload)
	case rpcv1.MethodViewStreamChunk:
		return b.execViewStreamChunk(ctx, payload)
	default:
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: fmt.Sprintf("unknown view op %q", req.Op)}
	}
}

func (b *DesktopBridge) execViewOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	env, focus, err := decodeViewOpenParams(raw)
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	var out map[string]any
	err = b.postUIBounded(ctx, func() error {
		dh := b.sh.wb.ade.DeclarativeHost()
		if err := dh.ApplyEnvelope(env); err != nil {
			return mapDeclarativeError(err)
		}
		if focus {
			b.sh.settingsState.Active.Set(false)
			b.sh.openInspectorPane(PaneDeclarative)
		}
		out = map[string]any{
			"view_id":  env.ViewID,
			"kind":     string(env.Kind),
			"revision": dh.Controller().Envelope().Revision,
			"active":   dh.Active(),
			"focused":  focus,
		}
		return nil
	})
	return out, err
}

func (b *DesktopBridge) execViewPatch(ctx context.Context, raw json.RawMessage) (any, error) {
	patch, err := decodeViewPatchParams(raw)
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	var out map[string]any
	err = b.postUIBounded(ctx, func() error {
		dh := b.sh.wb.ade.DeclarativeHost()
		cur := dh.Controller().Envelope()
		if !patch.Kind.Valid() {
			patch.Kind = cur.Kind
		}
		if patch.APIVersion == "" {
			patch.APIVersion = viewsv1.APIVersion
		}
		if patch.BaseRevision == 0 && cur.Revision > 0 {
			patch.BaseRevision = cur.Revision
		}
		if patch.Revision == 0 {
			patch.Revision = patch.BaseRevision + 1
		}
		if err := dh.ApplyPatch(patch); err != nil {
			return mapDeclarativeError(err)
		}
		out = map[string]any{
			"view_id":  patch.ViewID,
			"revision": dh.Controller().Envelope().Revision,
		}
		return nil
	})
	return out, err
}

func (b *DesktopBridge) execViewClose(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ViewID      string `json:"view_id"`
		ViewIDCamel string `json:"viewId"`
	}
	_ = json.Unmarshal(raw, &p)
	targetID := strings.TrimSpace(firstNonEmptyString(p.ViewID, p.ViewIDCamel))

	var closedID string
	err := b.postUIBounded(ctx, func() error {
		dh := b.sh.wb.ade.DeclarativeHost()
		curID := dh.Controller().Envelope().ViewID
		if targetID != "" && curID != "" && curID != targetID {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("view %q not active", targetID)}
		}
		closedID = firstNonEmptyString(curID, targetID)
		dh.ClearStreams()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"view_id": closedID, "closed": true}, nil
}

func (b *DesktopBridge) execViewSnapshot(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ViewID      string `json:"view_id"`
		ViewIDCamel string `json:"viewId"`
	}
	_ = json.Unmarshal(raw, &p)
	targetID := strings.TrimSpace(firstNonEmptyString(p.ViewID, p.ViewIDCamel))

	var out map[string]any
	err := b.postUIBounded(ctx, func() error {
		dh := b.sh.wb.ade.DeclarativeHost()
		ctrl := dh.Controller()
		env := ctrl.Envelope()
		if targetID != "" && env.ViewID != "" && env.ViewID != targetID {
			return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("view %q not active", targetID)}
		}
		out = map[string]any{
			"active":      dh.Active(),
			"view_id":     env.ViewID,
			"kind":        string(env.Kind),
			"title":       env.Title,
			"revision":    env.Revision,
			"status":      string(ctrl.Status()),
			"envelope":    env,
			"form_values": ctrl.FormValues(),
		}
		return nil
	})
	return out, err
}

func (b *DesktopBridge) execViewAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		ViewID        string          `json:"view_id"`
		ViewIDCamel   string          `json:"viewId"`
		ActionID      string          `json:"action_id"`
		ActionIDCamel string          `json:"actionId"`
		Payload       json.RawMessage `json:"payload,omitempty"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid view.action params: " + err.Error()}
	}
	actionID := strings.TrimSpace(firstNonEmptyString(p.ActionID, p.ActionIDCamel))
	if actionID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "view.action requires action_id"}
	}
	viewID := strings.TrimSpace(firstNonEmptyString(p.ViewID, p.ViewIDCamel))
	err := b.postUIBounded(ctx, func() error {
		dh := b.sh.wb.ade.DeclarativeHost()
		var parsed any
		if len(p.Payload) > 0 {
			_ = json.Unmarshal(p.Payload, &parsed)
		}
		dh.Controller().TriggerAction(actionID, parsed)
		if viewID == "" {
			viewID = dh.Controller().Envelope().ViewID
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"view_id": viewID, "action_id": actionID, "dispatched": true}, nil
}

func (b *DesktopBridge) execViewStreamChunk(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		APIVersion string             `json:"apiVersion"`
		StreamID   string             `json:"streamId"`
		StreamIDSn string             `json:"stream_id"`
		ChunkSeq   uint64             `json:"chunkSeq"`
		ChunkSeqSn uint64             `json:"chunk_seq"`
		Kind       viewsv1.StreamKind `json:"kind"`
		Data       string             `json:"data"`
		EOF        bool               `json:"eof"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid stream chunk: " + err.Error()}
	}
	seq := p.ChunkSeq
	if seq == 0 {
		seq = p.ChunkSeqSn
	}
	chunk := viewsv1.StreamChunk{
		APIVersion: p.APIVersion,
		StreamID:   strings.TrimSpace(firstNonEmptyString(p.StreamID, p.StreamIDSn)),
		ChunkSeq:   seq,
		Kind:       p.Kind,
		Data:       p.Data,
		EOF:        p.EOF,
	}
	if err := chunk.Validate(); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	err := b.postUIBounded(ctx, func() error {
		return mapDeclarativeError(b.sh.wb.ade.DeclarativeHost().AppendStreamChunk(chunk))
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"stream_id": chunk.StreamID, "chunk_seq": chunk.ChunkSeq, "accepted": true}, nil
}

type desktopStatusUpdateParams struct {
	Op     string          `json:"op"`
	Params json.RawMessage `json:"params,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
}

func (b *DesktopBridge) handleStatusUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	var req desktopStatusUpdateParams
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid status update params: " + err.Error()}
	}
	payload := req.Params
	if len(payload) == 0 {
		payload = req.Args
	}
	switch strings.TrimSpace(req.Op) {
	case "ui.toast":
		return b.execUIToast(ctx, payload)
	case "ui.status.set":
		return b.execUIStatusSet(ctx, payload)
	case "ui.progress.set":
		return b.execUIProgressSet(ctx, payload)
	default:
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: fmt.Sprintf("unknown status op %q", req.Op)}
	}
}

func (b *DesktopBridge) execUIToast(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Title       string `json:"title"`
		Message     string `json:"message"`
		Level       string `json:"level"`
		Tone        string `json:"tone"`
		TabID       string `json:"tab_id"`
		TargetTabID string `json:"target_tab_id"`
		TTLMs       int    `json:"ttl_ms"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid ui.toast params: " + err.Error()}
	}
	msg := strings.TrimSpace(p.Message)
	if msg == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "ui.toast requires message"}
	}
	if b.sh.toasts == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "toast host unavailable"}
	}
	item := kit.ToastItem{
		Title:       strings.TrimSpace(p.Title),
		Message:     msg,
		Tone:        kit.NormalizeToastTone(kit.ToastTone(firstNonEmptyString(p.Level, p.Tone))),
		TargetTabID: strings.TrimSpace(firstNonEmptyString(p.TabID, p.TargetTabID)),
	}
	if p.TTLMs > 0 {
		item.TTL = time.Duration(p.TTLMs) * time.Millisecond
	} else if p.TTLMs < 0 {
		item.TTL = -1
	}

	var toastID string
	var visible int
	err := b.postUIBounded(ctx, func() error {
		toastID = b.sh.toasts.Push(item)
		visible = len(b.sh.toasts.Visible())
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"toast_id": toastID, "visible": visible, "focused": false}, nil
}

func (b *DesktopBridge) execUIStatusSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Scope       string `json:"scope"`
		TabID       string `json:"tab_id"`
		WorkspaceID string `json:"workspace_id"`
		ProjectID   string `json:"project_id"`
		Key         string `json:"key"`
		Label       string `json:"label"`
		Tone        string `json:"tone"`
		Color       string `json:"color"`
		Icon        string `json:"icon"`
		Priority    int    `json:"priority"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid ui.status.set params: " + err.Error()}
	}
	key := strings.TrimSpace(p.Key)
	if key == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "ui.status.set requires key"}
	}
	if b.sh.statusPills == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "status store unavailable"}
	}
	scope := resolveStatusScope(p.Scope, p.TabID, p.WorkspaceID, p.ProjectID)
	pill := kit.StatusPill{
		Scope:    scope,
		Key:      key,
		Label:    p.Label,
		Tone:     p.Tone,
		Color:    p.Color,
		Icon:     p.Icon,
		Priority: p.Priority,
	}
	if b.sh.statusPills.MatchesPill(pill) {
		return map[string]any{"scope": scope, "key": key, "changed": false, "deduped": true}, nil
	}
	var changed bool
	err := b.postUIBounded(ctx, func() error {
		changed = b.sh.statusPills.SetPill(pill)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"scope": scope, "key": key, "changed": changed, "deduped": !changed}, nil
}

func (b *DesktopBridge) execUIProgressSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Scope       string  `json:"scope"`
		TabID       string  `json:"tab_id"`
		WorkspaceID string  `json:"workspace_id"`
		ProjectID   string  `json:"project_id"`
		Key         string  `json:"key"`
		Value       float64 `json:"value"`
		Label       string  `json:"label"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "invalid ui.progress.set params: " + err.Error()}
	}
	key := strings.TrimSpace(p.Key)
	if key == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "ui.progress.set requires key"}
	}
	if b.sh.statusPills == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: "status store unavailable"}
	}
	scope := resolveStatusScope(p.Scope, p.TabID, p.WorkspaceID, p.ProjectID)
	prog := kit.StatusProgress{
		Scope: scope,
		Key:   key,
		Value: p.Value,
		Label: p.Label,
	}
	if b.sh.statusPills.MatchesProgress(prog) {
		return map[string]any{"scope": scope, "key": key, "changed": false, "deduped": true}, nil
	}
	var changed bool
	err := b.postUIBounded(ctx, func() error {
		changed = b.sh.statusPills.SetProgress(prog)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"scope": scope, "key": key, "changed": changed, "deduped": !changed}, nil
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
			"source":     "desktop",
			"event_type": rpcv1.MethodViewAction,
			"payload":    payload,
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
		OnAction: func(action viewsv1.ViewAction) {
			if orig.OnAction != nil {
				orig.OnAction(action)
			}
			relay(map[string]any{
				"kind":      "action",
				"view_id":   action.ViewID,
				"action_id": action.ActionID,
				"payload":   action.Payload,
			})
		},
		OnPageRequest: func(viewID string, req viewsv1.PageRequest) {
			if orig.OnPageRequest != nil {
				orig.OnPageRequest(viewID, req)
			}
			relay(map[string]any{
				"kind":    "page_request",
				"view_id": viewID,
				"offset":  req.Offset,
				"limit":   req.Limit,
			})
		},
		OnOpenArtifact: func(viewID string, artifact viewsv1.ArtifactSpec) {
			if orig.OnOpenArtifact != nil {
				orig.OnOpenArtifact(viewID, artifact)
			}
			relay(map[string]any{
				"kind":        "open_artifact",
				"view_id":     viewID,
				"artifact_id": artifact.ArtifactID,
				"path":        artifact.Path,
			})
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
			relay(map[string]any{
				"kind":    "form_submit",
				"view_id": viewID,
				"form_id": formID,
				"values":  values,
			})
		},
		OnEditorCommit: func(viewID, path, content string) {
			if orig.OnEditorCommit != nil {
				orig.OnEditorCommit(viewID, path, content)
			}
			relay(map[string]any{
				"kind":    "editor_commit",
				"view_id": viewID,
				"path":    path,
				"content": content,
			})
		},
		OnMarkdownLink: func(viewID, url string) {
			if orig.OnMarkdownLink != nil {
				orig.OnMarkdownLink(viewID, url)
			}
			relay(map[string]any{
				"kind":    "markdown_link",
				"view_id": viewID,
				"url":     url,
			})
		},
	}
}

func (sh *Shell) currentActiveTabID() string {
	if sh.settingsState != nil && sh.settingsState.IsVisible() {
		return "settings"
	}
	if id := sh.ActiveBlankTabID(); id != "" {
		return id
	}
	if id := sh.ActiveChatTabID(); id != "" {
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

func (sh *Shell) restoreActiveFocusState(prevTab, prevChat, prevBlank string, prevSettings bool) {
	if sh.workspace != nil && prevTab != "" && prevTab != sh.workspace.ActiveTabID() {
		_ = sh.workspace.SelectTab(prevTab)
	}
	if prevChat != "" {
		if sh.activeChatTab != nil {
			sh.activeChatTab.Set(prevChat)
		}
		if sh.workspace != nil {
			sh.workspace.DetachActiveTab()
		}
	}
	if prevBlank != "" {
		if sh.activeBlankTab != nil {
			sh.activeBlankTab.Set(prevBlank)
		}
		if sh.workspace != nil {
			sh.workspace.DetachActiveTab()
		}
	}
	if prevSettings && sh.settingsState != nil {
		sh.settingsState.Active.Set(true)
	}
	sh.bumpTabs()
}

func (sh *Shell) openManagedTerminalTab(
	ctx context.Context,
	cwd, shellName, title string,
	focus bool,
) (termcontract.TabState, error) {
	if sh.workspace == nil {
		return termcontract.TabState{}, fmt.Errorf("desktop: workspace unavailable")
	}
	prevTab := sh.workspace.ActiveTabID()
	prevChat := sh.ActiveChatTabID()
	prevBlank := sh.ActiveBlankTabID()
	prevSettings := sh.SettingsActive()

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
		sh.restoreActiveFocusState(prevTab, prevChat, prevBlank, prevSettings)
		return tab, nil
	}
	sh.settingsState.Active.Set(false)
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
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
	seq := sh.chatSeq.Add(1)
	sessID := fmt.Sprintf("chat-%d", seq)
	tabID := chatTabPrefix + sessID
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = fmt.Sprintf("%s %d", sh.T(i18n.KeyChatTitle), seq)
	}
	if sh.openConfiguredChatSession(sessID, cleanTitle) == nil {
		return ""
	}
	cur := append([]chatTabEntry(nil), sh.chatTabs.Peek()...)
	cur = append(cur, chatTabEntry{ID: tabID, SessionID: sessID, Title: cleanTitle})
	sh.chatTabs.Set(cur)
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
	seq := sh.blankSeq.Add(1)
	tabID := fmt.Sprintf("%s%d", blankTabPrefix, seq)
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = sh.T(i18n.KeyShellNewTab)
	}
	cur := append([]blankTabEntry(nil), sh.blankTabs.Peek()...)
	cur = append(cur, blankTabEntry{ID: tabID, Title: cleanTitle})
	sh.blankTabs.Set(cur)
	sh.insertTabInOrder(tabID, "")
	sh.bumpTabs()
	return tabID
}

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
	out := collectPaneIDs(node.First)
	return append(out, collectPaneIDs(node.Second)...)
}

func tailPlainText(raw string, maxLines int) (string, int, int) {
	if raw == "" {
		return "", 0, 0
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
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

func resolveStatusScope(explicit, tabID, workspaceID, projectID string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if s := strings.TrimSpace(tabID); s != "" {
		return "tab:" + s
	}
	if s := strings.TrimSpace(workspaceID); s != "" {
		return "workspace:" + s
	}
	if s := strings.TrimSpace(projectID); s != "" {
		return "project:" + s
	}
	return "global"
}

func normalizeViewKind(raw string) viewsv1.ViewKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tree":
		return viewsv1.KindTree
	case "table":
		return viewsv1.KindTable
	case "form":
		return viewsv1.KindForm
	case "markdown":
		return viewsv1.KindMarkdown
	case "diff":
		return viewsv1.KindDiff
	case "editor":
		return viewsv1.KindEditor
	case "chart":
		return viewsv1.KindChart
	case "artifact":
		return viewsv1.KindArtifact
	default:
		return viewsv1.ViewKind(strings.TrimSpace(raw))
	}
}

func decodeViewOpenParams(raw json.RawMessage) (viewsv1.ViewEnvelope, bool, error) {
	var p struct {
		APIVersion  string          `json:"apiVersion"`
		ViewID      string          `json:"viewId"`
		ViewIDSnake string          `json:"view_id"`
		Kind        string          `json:"kind"`
		Title       string          `json:"title"`
		Revision    uint64          `json:"revision"`
		ReadOnly    bool            `json:"readOnly"`
		ReadOnlySn  bool            `json:"read_only"`
		Payload     json.RawMessage `json:"payload"`
		Spec        json.RawMessage `json:"spec"`
		Focus       bool            `json:"focus"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return viewsv1.ViewEnvelope{}, false, fmt.Errorf("invalid view.open params: %w", err)
	}
	apiVer := strings.TrimSpace(p.APIVersion)
	if apiVer == "" {
		apiVer = viewsv1.APIVersion
	}
	rev := p.Revision
	if rev == 0 {
		rev = 1
	}
	body := p.Payload
	if len(body) == 0 {
		body = p.Spec
	}
	env := viewsv1.ViewEnvelope{
		APIVersion: apiVer,
		ViewID:     strings.TrimSpace(firstNonEmptyString(p.ViewID, p.ViewIDSnake)),
		Kind:       normalizeViewKind(p.Kind),
		Title:      strings.TrimSpace(p.Title),
		Revision:   rev,
		ReadOnly:   p.ReadOnly || p.ReadOnlySn,
		Payload:    body,
	}
	if err := env.Validate(); err != nil {
		return viewsv1.ViewEnvelope{}, false, err
	}
	if _, err := declarative.DecodeViewSpec(env.Kind, env.Payload); err != nil {
		return viewsv1.ViewEnvelope{}, false, err
	}
	return env, p.Focus, nil
}

func decodeViewPatchParams(raw json.RawMessage) (viewsv1.ViewPatch, error) {
	var p struct {
		APIVersion   string          `json:"apiVersion"`
		ViewID       string          `json:"viewId"`
		ViewIDSnake  string          `json:"view_id"`
		Kind         string          `json:"kind"`
		BaseRevision uint64          `json:"baseRevision"`
		BaseRevSnake uint64          `json:"base_revision"`
		Revision     uint64          `json:"revision"`
		Title        *string         `json:"title,omitempty"`
		Payload      json.RawMessage `json:"payload"`
		Patch        json.RawMessage `json:"patch"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return viewsv1.ViewPatch{}, fmt.Errorf("invalid view.patch params: %w", err)
	}
	viewID := strings.TrimSpace(firstNonEmptyString(p.ViewID, p.ViewIDSnake))
	if viewID == "" {
		return viewsv1.ViewPatch{}, errors.New("view.patch requires view_id")
	}
	body := p.Payload
	if len(body) == 0 {
		body = p.Patch
	}
	if len(body) == 0 {
		return viewsv1.ViewPatch{}, errors.New("view.patch requires patch payload")
	}
	baseRev := p.BaseRevision
	if baseRev == 0 {
		baseRev = p.BaseRevSnake
	}
	return viewsv1.ViewPatch{
		APIVersion:   strings.TrimSpace(p.APIVersion),
		ViewID:       viewID,
		Kind:         normalizeViewKind(p.Kind),
		BaseRevision: baseRev,
		Revision:     p.Revision,
		Title:        p.Title,
		Payload:      body,
	}, nil
}

func mapDeclarativeError(err error) error {
	if err == nil {
		return nil
	}
	var revErr *declarative.RevisionConflictError
	if errors.As(err, &revErr) || errors.Is(err, viewsv1.ErrStaleRevision) {
		return &rpcv1.Error{Code: rpcv1.CodeStaleRevision, Message: err.Error()}
	}
	var draftErr *declarative.DraftConflictError
	if errors.As(err, &draftErr) || errors.Is(err, viewsv1.ErrDraftProtected) {
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	}
	if errors.Is(err, viewsv1.ErrInvalidEnvelope) ||
		errors.Is(err, viewsv1.ErrInvalidViewKind) ||
		errors.Is(err, viewsv1.ErrInvalidRevision) ||
		errors.Is(err, viewsv1.ErrInvalidStreamChunk) ||
		errors.Is(err, declarative.ErrUnsupportedSpec) {
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	return err
}

func stringArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, _ := args[key].(string)
	return v
}

func boolArg(args map[string]any, key string) bool {
	if args == nil {
		return false
	}
	v, _ := args[key].(bool)
	return v
}

func intArg(args map[string]any, key string, fallback int) int {
	if args == nil {
		return fallback
	}
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	default:
		return fallback
	}
}
