package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/desktop"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("live_shell_lifecycle", openLiveShellLifecycleTarget)
}

type liveShellDaemon struct {
	srv *ipc.Server

	mu                sync.Mutex
	canvases          map[string]bothome.CanvasRecord
	boards            []bothome.BoardRecord
	lastCreatedCanvas desktop.CanvasCreateRequest
	canvasPatchCalls  int
	boardListGate     chan struct{}
	boardListEntered  chan struct{}
	boardListStale    []bothome.BoardRecord
}

func newLiveShellDaemon() *liveShellDaemon {
	d := &liveShellDaemon{
		srv:      ipc.NewServer(ipc.ServerConfig{ServerName: "tear-live-shell"}),
		canvases: make(map[string]bothome.CanvasRecord),
	}
	d.srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		if _, err := d.srv.RegisterDesktop(ctx, p.HostID, p.Capabilities); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "host_id": p.HostID}, nil
	})
	d.srv.Register(rpcv1.MethodDesktopUnregister, func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "unregistered": d.srv.UnregisterDesktop(ctx)}, nil
	})
	d.srv.Register(rpcv1.MethodEventSubscribe, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic  string   `json:"topic"`
			Topics []string `json:"topics"`
		}
		_ = json.Unmarshal(raw, &p)
		for _, topic := range append([]string{p.Topic}, p.Topics...) {
			if clean := strings.TrimSpace(topic); clean != "" {
				_ = d.srv.SubscribeConn(ctx, clean)
			}
		}
		return map[string]any{"ok": true}, nil
	})
	d.srv.Register(rpcv1.MethodEventNotify, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	d.srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	d.srv.Register(rpcv1.MethodBotList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"bots": []map[string]any{}}, nil
	})
	d.srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"events": []any{}}, nil
	})
	d.srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	d.srv.Register(rpcv1.MethodChatModelsList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"models": []any{}}, nil
	})
	d.srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []bothome.WarehouseSummary{}}, nil
	})
	d.srv.Register(rpcv1.MethodCanvasList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			BotID     string `json:"bot_id"`
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		d.mu.Lock()
		defer d.mu.Unlock()
		out := make([]bothome.CanvasSummary, 0, len(d.canvases))
		for _, rec := range d.canvases {
			if p.BotID != "" && rec.BotID != "" && rec.BotID != p.BotID {
				continue
			}
			out = append(out, bothome.CanvasSummary{
				ID:        rec.ID,
				BotID:     rec.BotID,
				SessionID: rec.SessionID,
				Title:     rec.Title,
				BoardID:   rec.BoardID,
				Revision:  rec.Revision,
			})
		}
		return map[string]any{"canvases": out}, nil
	})
	d.srv.Register(rpcv1.MethodCanvasGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		d.mu.Lock()
		rec, ok := d.canvases[strings.TrimSpace(p.ID)]
		d.mu.Unlock()
		if !ok {
			return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "canvas not found"}
		}
		return rec, nil
	})
	d.srv.Register(rpcv1.MethodCanvasCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req desktop.CanvasCreateRequest
		_ = json.Unmarshal(raw, &req)
		d.mu.Lock()
		d.lastCreatedCanvas = req
		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = "c-created"
		}
		prev := d.canvases[id]
		rec := bothome.CanvasRecord{
			ID:           id,
			BotID:        req.BotID,
			SessionID:    req.SessionID,
			Title:        req.Title,
			Subtitle:     req.Subtitle,
			TemplateID:   req.TemplateID,
			BoardID:      req.BoardID,
			OpenUISource: req.OpenUISource,
			Revision:     max(prev.Revision+1, 2),
			State:        req.State,
		}
		d.canvases[id] = rec
		d.mu.Unlock()
		return rec, nil
	})
	d.srv.Register(rpcv1.MethodCanvasPatch, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req desktop.CanvasPatchRequest
		_ = json.Unmarshal(raw, &req)
		d.mu.Lock()
		d.canvasPatchCalls++
		id := strings.TrimSpace(req.ID)
		prev := d.canvases[id]
		merged := req.Patch
		if prev.OpenUISource != "" && !strings.Contains(req.Patch, "root =") {
			if out, err := openui.MergePatch(prev.OpenUISource, req.Patch); err == nil {
				merged = out
			}
		}
		title := prev.Title
		if strings.TrimSpace(req.Title) != "" {
			title = req.Title
		}
		if title == "" {
			title = "Patched Canvas"
		}
		rec := bothome.CanvasRecord{
			ID:           id,
			BotID:        req.BotID,
			SessionID:    req.SessionID,
			Title:        title,
			BoardID:      prev.BoardID,
			OpenUISource: merged,
			Revision:     prev.Revision + 1,
		}
		d.canvases[id] = rec
		d.mu.Unlock()
		return rec, nil
	})
	d.srv.Register(rpcv1.MethodBoardList, func(ctx context.Context, _ json.RawMessage) (any, error) {
		d.mu.Lock()
		gate := d.boardListGate
		entered := d.boardListEntered
		stale := slices.Clone(d.boardListStale)
		if gate != nil {
			d.boardListGate = nil
			d.boardListEntered = nil
			d.boardListStale = nil
		}
		cur := slices.Clone(d.boards)
		d.mu.Unlock()
		if gate != nil {
			if entered != nil {
				select {
				case entered <- struct{}{}:
				default:
				}
			}
			select {
			case <-gate:
				return map[string]any{"boards": stale}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{"boards": cur}, nil
	})
	d.srv.Register(rpcv1.MethodBoardPin, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req desktop.BoardPinRequest
		_ = json.Unmarshal(raw, &req)
		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = "b-live"
		}
		rec := bothome.BoardRecord{
			ID:             id,
			BotID:          req.BotID,
			SourceCanvasID: req.CanvasID,
			Title:          req.Title,
			OpenUISource:   req.OpenUISource,
			Revision:       1,
		}
		d.mu.Lock()
		d.upsertBoardLocked(rec)
		d.mu.Unlock()
		return rec, nil
	})
	d.srv.Register(rpcv1.MethodBoardUnpin, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		d.mu.Lock()
		next := make([]bothome.BoardRecord, 0, len(d.boards))
		for _, b := range d.boards {
			if b.ID != p.ID {
				next = append(next, b)
			}
		}
		d.boards = next
		d.mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	d.srv.Register(rpcv1.MethodBoardUpdateMeta, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req desktop.BoardUpdateMetaRequest
		_ = json.Unmarshal(raw, &req)
		d.mu.Lock()
		defer d.mu.Unlock()
		for i := range d.boards {
			if d.boards[i].ID == req.ID {
				if req.Collapsed != nil {
					d.boards[i].Collapsed = *req.Collapsed
				}
				if req.Title != nil {
					d.boards[i].Title = *req.Title
				}
				d.boards[i].Revision++
				return d.boards[i], nil
			}
		}
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "board not found"}
	})
	return d
}

func (d *liveShellDaemon) upsertBoardLocked(rec bothome.BoardRecord) {
	for i := range d.boards {
		if d.boards[i].ID == rec.ID {
			d.boards[i] = rec
			return
		}
	}
	d.boards = append(d.boards, rec)
}

func (d *liveShellDaemon) setBoards(list []bothome.BoardRecord) {
	d.mu.Lock()
	d.boards = slices.Clone(list)
	d.mu.Unlock()
}

func (d *liveShellDaemon) setCanvas(rec bothome.CanvasRecord) {
	d.mu.Lock()
	d.canvases[rec.ID] = rec
	d.mu.Unlock()
}

func (d *liveShellDaemon) patchCalls() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return int64(d.canvasPatchCalls)
}

func (d *liveShellDaemon) armBoardListRace(stale []bothome.BoardRecord) (chan struct{}, chan struct{}) {
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	d.mu.Lock()
	d.boardListGate = gate
	d.boardListEntered = entered
	d.boardListStale = slices.Clone(stale)
	d.mu.Unlock()
	return gate, entered
}

func (d *liveShellDaemon) clearBoardListRace() {
	d.mu.Lock()
	gate := d.boardListGate
	d.boardListGate = nil
	d.boardListEntered = nil
	d.boardListStale = nil
	d.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

func (d *liveShellDaemon) Dial(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
	c1, c2 := net.Pipe()
	go func() { _ = d.srv.ServeConn(context.Background(), c2) }()
	return ipc.NewClient(c1, cfg), nil
}

func (d *liveShellDaemon) Close() {
	d.clearBoardListRace()
	d.srv.CloseConnections()
}

type liveShellAction struct {
	Op            string `json:"op"`
	Surface       string `json:"surface,omitempty"`
	MinRefreshSec int    `json:"minRefreshSec,omitempty"`
	LoopbackHTTP  *bool  `json:"loopbackHttp,omitempty"`
}

type liveShellReply struct {
	OK                   bool    `json:"ok"`
	Error                string  `json:"error,omitempty"`
	ActiveSurface        string  `json:"activeSurface,omitempty"`
	BotAPaused           bool    `json:"botAPaused"`
	BotBPaused           bool    `json:"botBPaused"`
	RegularChatToolNil   bool    `json:"regularChatToolNil"`
	LogStep              int64   `json:"logStep,omitempty"`
	LogLoss              float64 `json:"logLoss,omitempty"`
	LogMetricValid       bool    `json:"logMetricValid"`
	StatePreserved       bool    `json:"statePreserved"`
	CrossBotBlocked      bool    `json:"crossBotBlocked"`
	PatchLiveFiredOnce   bool    `json:"patchLiveFiredOnce"`
	SpuriousPatchDelta   int64   `json:"spuriousPatchDelta"`
	CollapsedPolls       int64   `json:"collapsedPolls"`
	ClosedPolls          int64   `json:"closedPolls"`
	EditPreservedSource  bool    `json:"editPreservedSource"`
	LivePolledWhenOpen   bool    `json:"livePolledWhenOpen"`
	PolicyMinRefresh     int     `json:"policyMinRefresh,omitempty"`
	HTTPAllowed          bool    `json:"httpAllowed"`
	HTTPErrorBlocked     bool    `json:"httpErrorBlocked"`
	PausedInSettings     bool    `json:"pausedInSettings"`
	DeactivatedClean     bool    `json:"deactivatedClean"`
	RegistryStayedClosed bool    `json:"registryStayedClosed"`
	ReenabledOK          bool    `json:"reenabledOk"`
}

type liveShellSnap struct {
	OwnedWrites           int    `json:"ownedWrites"`
	Untracked             int    `json:"untracked"`
	StaticEffects         int    `json:"staticEffects"`
	StoreWrites           int    `json:"storeWrites"`
	RegularChatToolNil    bool   `json:"regularChatToolNil"`
	RegularChatPatchFires int64  `json:"regularChatPatchFires"`
	CrossBotLeaks         int64  `json:"crossBotLeaks"`
	SpuriousPatchFires    int64  `json:"spuriousPatchFires"`
	DeactivateLeaks       int64  `json:"deactivateLeaks"`
	BoardsCount           int    `json:"boardsCount"`
	RightBoardOpen        bool   `json:"rightBoardOpen"`
	BotsEnabled           bool   `json:"botsEnabled"`
	ActiveSurface         string `json:"activeSurface"`
	MinRefreshSec         int    `json:"minRefreshSec"`
	LoopbackHTTPEnabled   bool   `json:"loopbackHttpEnabled"`
	HTTPPolls             int64  `json:"httpPolls"`
}

type liveShellTarget struct {
	mu      sync.Mutex
	dir     string
	wsDir   string
	logPath string
	ownDir  bool
	bugMode string
	store   *config.FileStore

	httpSrv   *httptest.Server
	httpPolls atomic.Int64
	daemon    *liveShellDaemon
	shell     *desktop.Shell
	tester    *ui.Tester

	termTabID  string
	blankTabID string
	regTabID   string
	botATabID  string
	botBTabID  string

	seq                   atomic.Int64
	logStep               atomic.Int64
	boardRev              atomic.Int64
	regularChatPatchFires atomic.Int64
	crossBotLeaks         atomic.Int64
	spuriousPatchFires    atomic.Int64
	deactivateLeaks       atomic.Int64
	closed                atomic.Bool
}

func openLiveShellLifecycleTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	cleanupDir := func() {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
	}
	wsDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		cleanupDir()
		return nil, err
	}
	logPath := filepath.Join(dir, "train.log")
	if err := os.WriteFile(logPath, []byte("step=0 loss=2.5000 acc=50.0% stage=\"初始化\"\n"), 0o600); err != nil {
		cleanupDir()
		return nil, err
	}
	store, err := config.NewFileStore(dir)
	if err != nil {
		cleanupDir()
		return nil, err
	}

	t := &liveShellTarget{
		dir:     dir,
		wsDir:   wsDir,
		logPath: logPath,
		ownDir:  ownDir,
		bugMode: req.Bug,
		store:   store,
		daemon:  newLiveShellDaemon(),
	}
	t.httpSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := t.httpPolls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","polls":%d,"gpu_util":92.5}`, n)
	}))

	st := config.DefaultSettings()
	st.BotsEnabled = true
	st.LiveUIMinRefreshSec = 1
	st.LiveUILoopbackHTTPEnabled = config.BoolPtr(true)
	if err := store.Save(ctx, st); err != nil {
		t.httpSrv.Close()
		t.daemon.Close()
		cleanupDir()
		return nil, err
	}

	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:   "tear-live-shell",
		DataDir:      dir,
		TerminalDir:  wsDir,
		ConfigStore:  store,
		Settings:     &st,
		InitialMode:  desktop.ModeTerminal,
		DaemonDialer: t.daemon.Dial,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		t.httpSrv.Close()
		t.daemon.Close()
		cleanupDir()
		return nil, err
	}
	t.shell = sh

	t.withUI(func() {
		t.tester = ui.NewTester(sh.View, 1360, 1800)
		t.tester.Frame()
		t.termTabID = sh.Workspace().ActiveTabID()
		t.blankTabID = sh.OpenBlankTab()
		t.tester.Frame()
	})

	if err := t.connectDaemonAndRegister(ctx); err != nil {
		_ = t.Close()
		return nil, err
	}
	t.withUI(func() {
		t.reopenCoreChatTabsLocked()
		t.tester.Frame()
	})
	return t, nil
}

func (t *liveShellTarget) withUI(fn func()) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	if t.closed.Load() {
		return
	}
	fn()
}

func (t *liveShellTarget) waitUI(timeout time.Duration, pred func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ok := false
		t.withUI(func() {
			if t.tester != nil {
				t.tester.Frame()
			}
			ok = pred()
		})
		if ok {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	ok := false
	t.withUI(func() {
		if t.tester != nil {
			t.tester.Frame()
		}
		ok = pred()
	})
	return ok
}

func (t *liveShellTarget) callDesktopPumped(ctx context.Context, method string, params any, out any) error {
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- t.daemon.srv.CallDesktop(callCtx, method, params, out)
	}()
	for {
		t.withUI(func() {
			if t.tester != nil {
				t.tester.Frame()
			}
		})
		select {
		case err := <-errCh:
			t.withUI(func() {
				if t.tester != nil {
					t.tester.Frame()
				}
			})
			return err
		case <-time.After(3 * time.Millisecond):
		}
	}
}

func (t *liveShellTarget) connectDaemonAndRegister(ctx context.Context) error {
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: fmt.Sprintf("tear-live-%d", t.seq.Add(1))}
	if _, err := t.shell.ADE().ConnectDaemon(ctx, &ep); err != nil {
		return err
	}
	ok := t.waitUI(2*time.Second, func() bool {
		return t.shell.DesktopBridge().Registered() && t.daemon.srv.HasDesktop()
	})
	if !ok {
		return errors.New("desktop bridge did not register")
	}
	return nil
}

func (t *liveShellTarget) reopenCoreChatTabsLocked() {
	t.regTabID = t.shell.OpenChatTab("Regular Chat")
	t.botBTabID = t.shell.OpenBotChatTab("bot-b", "default", "Bot B", false)
	t.botATabID = t.shell.OpenBotChatTab("bot-a", "default", "Bot A", true)
}

func (t *liveShellTarget) activeSurfaceLocked() string {
	switch {
	case t.shell.SettingsActive():
		return "settings"
	case t.shell.ActiveBlankTabID() != "":
		return "blank"
	case t.shell.ActiveChatTabID() == t.botATabID:
		return "bot-a"
	case t.shell.ActiveChatTabID() == t.botBTabID:
		return "bot-b"
	case t.shell.ActiveChatTabID() == t.regTabID:
		return "regular-chat"
	default:
		return "terminal"
	}
}

func (t *liveShellTarget) regularChatToolNilLocked() bool {
	reg := t.shell.ChatSessionForTab(t.regTabID)
	if reg == nil {
		return true
	}
	return !reg.EnableOpenUI &&
		reg.OpenUIToolHandler == nil &&
		reg.OpenUIHostPaused == nil &&
		reg.OpenUILivePolicy == nil &&
		reg.OnOpenUIPatchFence == nil
}

func (t *liveShellTarget) rightBoardOpenLocked() bool {
	if t.tester == nil {
		return false
	}
	_, ok := t.tester.Find("Board dock body")
	return ok
}

func (t *liveShellTarget) countRenderedBoardsLocked() int {
	if t.tester == nil {
		return 0
	}
	all := t.tester.AccessAll()
	if t.rightBoardOpenLocked() {
		count := 0
		for _, a := range all {
			if a.Role == ui.RoleGroup && strings.HasPrefix(a.Name, "Board ") {
				count++
			}
		}
		return count
	}
	btnLabel := t.shell.T(i18n.KeyBoardToggle)
	btn, ok := t.tester.AccessNamed(btnLabel)
	if !ok {
		return 0
	}
	b := btn.Bounds
	for _, a := range all {
		if a.Name == btnLabel || a.Bounds.W <= 0 || a.Bounds.H <= 0 {
			continue
		}
		inside := a.Bounds.X >= b.X-1 && a.Bounds.Y >= b.Y-1 &&
			a.Bounds.X+a.Bounds.W <= b.X+b.W+1 && a.Bounds.Y+a.Bounds.H <= b.Y+b.H+1
		if !inside {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(a.Name)); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func (t *liveShellTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	var a liveShellAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "switch_surface":
		return t.opSwitchSurface(a.Surface), nil
	case "append_live_log_and_poll":
		return t.opAppendLiveLogAndPoll(ctx), nil
	case "canvas_sync_and_cross_bot":
		return t.opCanvasSyncAndCrossBot(ctx), nil
	case "openui_patch_fence_matrix":
		return t.opOpenUIPatchFenceMatrix(), nil
	case "board_sync_pin_collapse_edit":
		return t.opBoardSyncPinCollapseEdit(ctx), nil
	case "toggle_live_settings":
		return t.opToggleLiveSettings(ctx, a), nil
	case "deactivate_and_reenable":
		return t.opDeactivateAndReenable(ctx), nil
	default:
		return nil, fmt.Errorf("unknown live_shell_lifecycle op %q", a.Op)
	}
}

func (t *liveShellTarget) opSwitchSurface(surface string) liveShellReply {
	var rep liveShellReply
	rep.OK = true
	t.withUI(func() {
		switch surface {
		case "bot-a":
			if !t.shell.ActivateChatTab(t.botATabID) {
				rep.OK = false
				rep.Error = "activate bot-a failed"
			}
		case "bot-b":
			if !t.shell.ActivateChatTab(t.botBTabID) {
				rep.OK = false
				rep.Error = "activate bot-b failed"
			}
		case "regular-chat":
			if !t.shell.ActivateChatTab(t.regTabID) {
				rep.OK = false
				rep.Error = "activate regular-chat failed"
			}
		case "terminal":
			if err := t.shell.SelectTab(t.termTabID); err != nil {
				rep.OK = false
				rep.Error = err.Error()
			}
		case "blank":
			if !t.shell.ActivateBlankTab(t.blankTabID) {
				rep.OK = false
				rep.Error = "activate blank failed"
			}
		default:
			rep.OK = false
			rep.Error = "unknown surface " + surface
		}
		t.tester.Frame()
		rep.ActiveSurface = t.activeSurfaceLocked()
		rep.RegularChatToolNil = t.regularChatToolNilLocked()
		if botA := t.shell.ChatSessionForTab(t.botATabID); botA != nil && botA.OpenUIHostPaused != nil {
			rep.BotAPaused = botA.OpenUIHostPaused.Peek()
		}
		if botB := t.shell.ChatSessionForTab(t.botBTabID); botB != nil && botB.OpenUIHostPaused != nil {
			rep.BotBPaused = botB.OpenUIHostPaused.Peek()
		}
	})
	return rep
}

func (t *liveShellTarget) opAppendLiveLogAndPoll(ctx context.Context) liveShellReply {
	step := t.logStep.Add(1)
	loss := math.Round((1.0/float64(step+1))*10000) / 10000
	line := fmt.Sprintf(
		"\x1b[36m训练进度\x1b[0m 40%%|████      | 40/100 step=%d loss=9.9999\r"+
			"\x1b[32m训练完成\x1b[0m 100%%|██████████| 100/100 [00:12<00:00, 8.2it/s] "+
			"step=%d loss=%.4f acc=98.5%% stage=\"微调阶段\"\n",
		step, step, loss,
	)
	f, err := os.OpenFile(t.logPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return liveShellReply{OK: false, Error: err.Error()}
	}
	_, wErr := f.WriteString(line)
	cErr := f.Close()
	if wErr != nil || cErr != nil {
		return liveShellReply{OK: false, Error: fmt.Sprintf("write=%v close=%v", wErr, cErr)}
	}

	var (
		botHandler openui.ToolHandlerCtx
		regNil     bool
	)
	t.withUI(func() {
		if botA := t.shell.ChatSessionForTab(t.botATabID); botA != nil {
			botHandler = botA.OpenUIToolHandler
		}
		regNil = t.regularChatToolNilLocked()
	})
	if botHandler == nil {
		return liveShellReply{OK: false, Error: "bot-a OpenUIToolHandler is nil"}
	}
	res, err := botHandler(ctx, "stream.parse", map[string]any{
		"source": "file",
		"path":   t.logPath,
		"format": "kv",
	})
	if err != nil {
		return liveShellReply{OK: false, Error: "stream.parse: " + err.Error()}
	}
	m, _ := res.(map[string]any)
	latest, _ := m["latest"].(map[string]any)
	gotStep, _ := latest["step"].(float64)
	gotLoss, _ := latest["loss"].(float64)
	gotAcc, _ := latest["acc"].(float64)
	gotStage, _ := latest["stage"].(string)

	tailClean := false
	if tailSlice, ok := m["tail"].([]any); ok && len(tailSlice) > 0 {
		lastLine, _ := tailSlice[len(tailSlice)-1].(string)
		tailClean = strings.Contains(lastLine, "训练完成") &&
			!strings.Contains(lastLine, "\x1b") &&
			!strings.Contains(lastLine, "9.9999")
	}
	valid := int64(gotStep) == step &&
		math.Abs(gotLoss-loss) < 1e-6 &&
		math.Abs(gotAcc-98.5) < 1e-6 &&
		gotStage == "微调阶段" &&
		tailClean

	return liveShellReply{
		OK:                 true,
		LogStep:            int64(gotStep),
		LogLoss:            gotLoss,
		LogMetricValid:     valid,
		RegularChatToolNil: regNil,
	}
}

func (t *liveShellTarget) opCanvasSyncAndCrossBot(ctx context.Context) liveShellReply {
	seq := t.seq.Add(1)
	canvasID := fmt.Sprintf("status-a-%d", seq)
	mutatedTag := fmt.Sprintf("kept-bot-a-%d", seq)
	expectedStateText := "StateTag: " + mutatedTag
	rev1Marker := fmt.Sprintf("BOT-A-REV1-%d", seq)
	rev2Marker := fmt.Sprintf("BOT-A-REV2-%d", seq)

	var botASessID, botBSessID, regSessID string
	t.withUI(func() {
		t.shell.ActivateChatTab(t.botATabID)
		t.tester.Frame()
		if s := t.shell.ChatSessionForTab(t.botATabID); s != nil {
			botASessID = s.SessionID
		}
		if s := t.shell.ChatSessionForTab(t.botBTabID); s != nil {
			botBSessID = s.SessionID
		}
		if s := t.shell.ChatSessionForTab(t.regTabID); s != nil {
			regSessID = s.SessionID
		}
	})
	if botASessID == "" || botBSessID == "" || regSessID == "" {
		return liveShellReply{OK: false, Error: "missing core chat sessions"}
	}

	rev1 := fmt.Sprintf(
		"$tag = \"initial\"\nroot = Stack([Text(%q), Text(\"StateTag: \" + $tag), "+
			"Button(\"Mutate BotA State\", Action([@Set($tag, %q)]))])",
		rev1Marker, mutatedTag,
	)
	var syncRes map[string]any
	if err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       true,
		"bot_id":     "bot-a",
		"session_id": botASessID,
		"canvas": bothome.CanvasRecord{
			ID:           canvasID,
			BotID:        "bot-a",
			SessionID:    botASessID,
			Title:        "Bot A Status",
			OpenUISource: rev1,
			Revision:     1,
		},
	}, &syncRes); err != nil || syncRes["synced"] != true {
		return liveShellReply{OK: false, Error: fmt.Sprintf("seed bot-a canvas failed: res=%+v err=%v", syncRes, err)}
	}
	if !t.waitUI(2*time.Second, func() bool {
		return t.tester.HasText(rev1Marker) && t.tester.HasText("StateTag: initial")
	}) {
		return liveShellReply{OK: false, Error: "bot-a rev1 canvas did not render"}
	}

	var clickErr error
	t.withUI(func() {
		clickErr = t.tester.Click("Mutate BotA State")
		t.tester.Frame()
	})
	if clickErr != nil {
		return liveShellReply{OK: false, Error: "click Mutate BotA State: " + clickErr.Error()}
	}
	if !t.waitUI(2*time.Second, func() bool { return t.tester.HasText(expectedStateText) }) {
		return liveShellReply{OK: false, Error: "bot-a state mutation did not render"}
	}

	rev2 := fmt.Sprintf("$tag = \"initial\"\nroot = Stack([Text(%q), Text(\"StateTag: \" + $tag)])", rev2Marker)
	syncRes = nil
	if err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       true,
		"bot_id":     "bot-a",
		"session_id": botASessID,
		"canvas": bothome.CanvasRecord{
			ID:           canvasID,
			BotID:        "bot-a",
			SessionID:    botASessID,
			Title:        "Bot A Status",
			OpenUISource: rev2,
			Revision:     2,
		},
	}, &syncRes); err != nil || syncRes["synced"] != true {
		return liveShellReply{OK: false, Error: fmt.Sprintf("rev2 bot-a sync failed: res=%+v err=%v", syncRes, err)}
	}
	statePreserved := t.waitUI(2*time.Second, func() bool {
		return t.tester.HasText(rev2Marker) && t.tester.HasText(expectedStateText)
	})

	crossBlocked := true
	syncRes = nil
	if err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       false,
		"bot_id":     "bot-b",
		"session_id": botBSessID,
		"canvas": bothome.CanvasRecord{
			ID:           canvasID,
			BotID:        "bot-b",
			SessionID:    botBSessID,
			Title:        "Bot B Hijack",
			OpenUISource: `root = Stack([Text("BOT-B-HIJACK")])`,
			Revision:     1,
		},
	}, &syncRes); err != nil {
		crossBlocked = false
	}

	syncRes = nil
	if err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       false,
		"bot_id":     "bot-ghost",
		"session_id": "bot-bot-ghost-main",
		"canvas": bothome.CanvasRecord{
			ID:           canvasID,
			BotID:        "bot-ghost",
			SessionID:    "bot-bot-ghost-main",
			OpenUISource: `root = Stack([Text("GHOST-HIJACK")])`,
			Revision:     1,
		},
	}, &syncRes); err != nil || syncRes["synced"] != false {
		crossBlocked = false
	}

	syncRes = nil
	if err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"bot_id":     "bot-b",
		"session_id": botBSessID,
		"deleted_id": canvasID,
	}, &syncRes); err != nil {
		crossBlocked = false
	}

	syncRes = nil
	if err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       true,
		"session_id": regSessID,
		"canvas": bothome.CanvasRecord{
			ID:           "reg-blocked",
			SessionID:    regSessID,
			OpenUISource: `root = Stack([Text("REG-BLOCKED")])`,
			Revision:     1,
		},
	}, &syncRes); err != nil || syncRes["synced"] != false {
		crossBlocked = false
	}

	syncRes = nil
	_ = t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"open":       false,
		"bot_id":     "bot-a",
		"session_id": botASessID,
		"canvas": bothome.CanvasRecord{
			ID:           "bg-a",
			BotID:        "bot-a",
			SessionID:    botASessID,
			Title:        "BG Only",
			OpenUISource: `root = Stack([Text("BG-ONLY")])`,
			Revision:     1,
		},
	}, &syncRes)
	_ = t.callDesktopPumped(ctx, rpcv1.MethodDesktopCanvasSync, map[string]any{
		"bot_id":     "bot-a",
		"session_id": botASessID,
		"deleted_id": "bg-a",
	}, &syncRes)

	t.withUI(func() {
		t.tester.Frame()
		botA := t.shell.ChatSessionForTab(t.botATabID)
		reg := t.shell.ChatSessionForTab(t.regTabID)
		if botA == nil || !botA.CanvasOpen.Peek() || botA.CanvasID.Peek() != canvasID ||
			strings.Contains(botA.CanvasSource.Peek(), "BOT-B-HIJACK") ||
			!t.tester.HasText(expectedStateText) ||
			(reg != nil && reg.CanvasOpen.Peek()) {
			crossBlocked = false
		}
	})
	if t.bugMode == "planted_live_shell_invariant" {
		crossBlocked = false
		t.crossBotLeaks.Add(1)
	} else if !crossBlocked || !statePreserved {
		t.crossBotLeaks.Add(1)
	}
	return liveShellReply{
		OK:              true,
		StatePreserved:  statePreserved,
		CrossBotBlocked: crossBlocked,
	}
}

func (t *liveShellTarget) opOpenUIPatchFenceMatrix() liveShellReply {
	seq := t.seq.Add(1)
	patchCallsBeforeReg := t.daemon.patchCalls()

	t.withUI(func() {
		t.shell.ActivateChatTab(t.regTabID)
		t.tester.Frame()
		if reg := t.shell.ChatSessionForTab(t.regTabID); reg != nil {
			regPatch := "```openui-patch target=c-patch\nroot = Stack([Text(\"REG-PATCH\")])\n```"
			regRow := chatui.NewMessageRow(fmt.Sprintf("m-reg-patch-%d", seq), "t-reg", chatui.RoleAssistant, regPatch, true)
			reg.AppendRow(regRow)
			t.tester.Frame()
			regRow.MarkDone()
			t.tester.Frame()
			if reg.OnOpenUIPatchFence != nil || reg.CanvasOpen.Peek() {
				t.regularChatPatchFires.Add(1)
			}
		}
	})
	time.Sleep(20 * time.Millisecond)
	if t.daemon.patchCalls() != patchCallsBeforeReg {
		t.regularChatPatchFires.Add(1)
	}

	marker := fmt.Sprintf("LIVE-PATCH-OK-%d", seq)
	var (
		beforeCalls   int64
		spuriousDelta int64
		liveRow       *chatui.MessageRow
	)
	t.withUI(func() {
		t.shell.ActivateChatTab(t.botATabID)
		t.tester.Frame()
		botA := t.shell.ChatSessionForTab(t.botATabID)
		if botA == nil {
			return
		}
		baseRec := bothome.CanvasRecord{
			ID:           "c-patch",
			BotID:        "bot-a",
			SessionID:    botA.SessionID,
			Title:        "Patch Target",
			OpenUISource: `root = Stack([Text("PATCH-BASE")])`,
			Revision:     1,
		}
		t.daemon.setCanvas(baseRec)
		botA.SyncCanvas(baseRec, true)
		t.tester.Frame()

		beforeCalls = t.daemon.patchCalls()

		histSrc := "```openui-patch target=c-patch\nroot = Stack([Text(\"HIST-STALE\")])\n```"
		histRow := chatui.NewMessageRow(fmt.Sprintf("m-hist-%d", seq), "t-h", chatui.RoleAssistant, histSrc, false)
		botA.AppendRow(histRow)
		t.tester.Frame()
		t.tester.Frame()

		abortSrc := "```openui-patch target=c-patch\ntitle = Text(\"ABORT-HALF\")\n"
		abortRow := chatui.NewMessageRow(fmt.Sprintf("m-abort-%d", seq), "t-a", chatui.RoleAssistant, abortSrc, true)
		botA.AppendRow(abortRow)
		t.tester.Frame()
		abortRow.MarkDone()
		t.tester.Frame()
		t.tester.Frame()

		liveSrc := fmt.Sprintf("```openui-patch target=c-patch\nroot = Stack([Text(%q)])\n```", marker)
		liveRow = chatui.NewMessageRow(fmt.Sprintf("m-live-%d", seq), "t-l", chatui.RoleAssistant, liveSrc, true)
		botA.AppendRow(liveRow)
		t.tester.Frame()
	})

	time.Sleep(25 * time.Millisecond)
	t.withUI(func() { t.tester.Frame() })
	if d := t.daemon.patchCalls() - beforeCalls; d != 0 {
		spuriousDelta += d
		t.spuriousPatchFires.Add(d)
	}

	if liveRow != nil {
		t.withUI(func() {
			liveRow.MarkDone()
			t.tester.Frame()
		})
	}
	patchedVisible := t.waitUI(2*time.Second, func() bool {
		return t.daemon.patchCalls() >= beforeCalls+spuriousDelta+1 && t.tester.HasText(marker)
	})
	afterLive := t.daemon.patchCalls() - beforeCalls - spuriousDelta

	t.withUI(func() {
		if botA := t.shell.ChatSessionForTab(t.botATabID); botA != nil {
			botA.StepFontScale(5)
			t.tester.Frame()
			botA.ResetFontScale()
			t.tester.Frame()
		}
	})
	time.Sleep(25 * time.Millisecond)
	t.withUI(func() { t.tester.Frame() })
	afterDedup := t.daemon.patchCalls() - beforeCalls - spuriousDelta
	if afterDedup > afterLive {
		extra := afterDedup - afterLive
		spuriousDelta += extra
		t.spuriousPatchFires.Add(extra)
	}

	return liveShellReply{
		OK:                 true,
		PatchLiveFiredOnce: afterLive == 1 && afterDedup == 1 && patchedVisible,
		SpuriousPatchDelta: spuriousDelta,
	}
}

func (t *liveShellTarget) opBoardSyncPinCollapseEdit(ctx context.Context) liveShellReply {
	rev := t.boardRev.Add(1) + 1
	staleCanvas := bothome.CanvasRecord{
		ID:           "c-board-src",
		BotID:        "bot-a",
		SessionID:    "bot-bot-a-default",
		Title:        "Stale Canvas",
		BoardID:      "b-live",
		OpenUISource: `root = Stack([Text("STALE-CANVAS-V1")])`,
		Revision:     1,
	}
	t.daemon.setCanvas(staleCanvas)

	boardSrc := "m = Query(\"http.get_local\", {url: " + strconv.Quote(t.httpSrv.URL) +
		"}, {latest: {gpu_util: \"idle\"}}, 1)\n" +
		"root = Stack([Text(\"BOARD-PATCHED-V2\"), Text(\"GPU: \" + m.latest.gpu_util)])"
	boardRec := bothome.BoardRecord{
		ID:             "b-live",
		Title:          "Live GPU Board",
		BotID:          "bot-a",
		SourceCanvasID: "c-board-src",
		OpenUISource:   boardSrc,
		Revision:       rev,
	}
	t.daemon.setBoards([]bothome.BoardRecord{boardRec})

	t.withUI(func() {
		_ = t.shell.SelectTab(t.termTabID)
		t.tester.Frame()
	})

	var boardRes map[string]any
	if err := t.callDesktopPumped(ctx, rpcv1.MethodDesktopBoardSync, map[string]any{
		"boards": []bothome.BoardRecord{boardRec},
	}, &boardRes); err != nil || boardRes["count"] != float64(1) {
		return liveShellReply{OK: false, Error: fmt.Sprintf("desktop.board.sync failed: res=%+v err=%v", boardRes, err)}
	}

	loopbackOn := t.shell.Settings().EffectiveLiveUILoopbackHTTPEnabled()
	pollsBeforeOpen := t.httpPolls.Load()

	t.withUI(func() {
		t.shell.SetRightBoardOpen(true)
		t.tester.Frame()
	})
	if !t.waitUI(2*time.Second, func() bool { return t.tester.HasText("Live GPU Board") }) {
		return liveShellReply{OK: false, Error: "Right Board Gallery did not render Live GPU Board"}
	}
	var clickErr error
	t.withUI(func() {
		clickErr = t.tester.Click("Live GPU Board")
		t.tester.Frame()
	})
	if clickErr != nil {
		return liveShellReply{OK: false, Error: "click Live GPU Board card: " + clickErr.Error()}
	}
	if !t.waitUI(2*time.Second, func() bool { return t.tester.HasText("BOARD-PATCHED-V2") }) {
		return liveShellReply{OK: false, Error: "Right Board Detail did not render BOARD-PATCHED-V2"}
	}

	livePolled := !loopbackOn
	if loopbackOn {
		livePolled = t.waitUI(2*time.Second, func() bool {
			return t.httpPolls.Load() > pollsBeforeOpen && t.tester.HasText("GPU: 92.5")
		})
	}

	backLabel := t.shell.T(i18n.KeyBoardBackToGallery)
	t.withUI(func() {
		clickErr = t.tester.Click(backLabel)
		t.tester.Frame()
	})
	if clickErr != nil {
		return liveShellReply{OK: false, Error: "click Back to gallery: " + clickErr.Error()}
	}
	if !t.waitUI(2*time.Second, func() bool {
		return t.tester.HasText("Live GPU Board") && !t.tester.HasText("BOARD-PATCHED-V2")
	}) {
		return liveShellReply{OK: false, Error: "board did not return to gallery"}
	}
	time.Sleep(25 * time.Millisecond)
	t.withUI(func() { t.tester.Frame() })
	pollsCollapsedStart := t.httpPolls.Load()
	for range 3 {
		t.withUI(func() {
			t.tester.Advance(2 * time.Second)
			t.tester.Frame()
		})
		time.Sleep(10 * time.Millisecond)
	}
	collapsedPolls := t.httpPolls.Load() - pollsCollapsedStart

	t.withUI(func() {
		clickErr = t.tester.Click("Live GPU Board")
		t.tester.Frame()
	})
	if clickErr != nil {
		return liveShellReply{OK: false, Error: "reopen Live GPU Board card: " + clickErr.Error()}
	}
	if !t.waitUI(2*time.Second, func() bool { return t.tester.HasText("BOARD-PATCHED-V2") }) {
		return liveShellReply{OK: false, Error: "board detail did not reopen"}
	}

	t.withUI(func() {
		t.shell.SetRightBoardOpen(false)
		t.tester.Frame()
	})
	if !t.waitUI(2*time.Second, func() bool { return !t.rightBoardOpenLocked() }) {
		return liveShellReply{OK: false, Error: "Right Board Dock did not close"}
	}
	time.Sleep(25 * time.Millisecond)
	t.withUI(func() { t.tester.Frame() })
	pollsClosedStart := t.httpPolls.Load()
	for range 3 {
		t.withUI(func() {
			t.tester.Advance(2 * time.Second)
			t.tester.Frame()
		})
		time.Sleep(10 * time.Millisecond)
	}
	closedPolls := t.httpPolls.Load() - pollsClosedStart

	t.withUI(func() {
		t.shell.SetRightBoardOpen(true)
		t.tester.Frame()
	})
	if !t.waitUI(2*time.Second, func() bool { return t.tester.HasText("BOARD-PATCHED-V2") }) {
		return liveShellReply{OK: false, Error: "Right Board Dock did not reopen"}
	}
	editLabel := t.shell.T(i18n.KeyBoardEditInCanvas)
	t.withUI(func() {
		clickErr = t.tester.Click(editLabel)
		t.tester.Frame()
	})
	if clickErr != nil {
		return liveShellReply{OK: false, Error: "click Edit in Canvas: " + clickErr.Error()}
	}
	editOK := t.waitUI(2*time.Second, func() bool {
		if t.shell.ActiveChatTabID() != t.botATabID {
			return false
		}
		botA := t.shell.ChatSessionForTab(t.botATabID)
		if botA == nil || !botA.CanvasOpen.Peek() {
			return false
		}
		return botA.CanvasID.Peek() == "c-board-src" &&
			botA.CanvasBoardID.Peek() == "b-live" &&
			strings.Contains(botA.CanvasSource.Peek(), "BOARD-PATCHED-V2") &&
			!strings.Contains(botA.CanvasSource.Peek(), "STALE-CANVAS-V1") &&
			t.tester.HasText("BOARD-PATCHED-V2") &&
			!t.tester.HasText("STALE-CANVAS-V1")
	})
	t.daemon.mu.Lock()
	created := t.daemon.lastCreatedCanvas
	t.daemon.mu.Unlock()
	if created.ID != "c-board-src" || created.BoardID != "b-live" || !strings.Contains(created.OpenUISource, "BOARD-PATCHED-V2") {
		editOK = false
	}

	return liveShellReply{
		OK:                  true,
		CollapsedPolls:      collapsedPolls,
		ClosedPolls:         closedPolls,
		EditPreservedSource: editOK,
		LivePolledWhenOpen:  livePolled,
	}
}

func (t *liveShellTarget) clickSettingsControlLocked(label string) error {
	if err := t.tester.Click(label); err == nil {
		t.tester.Frame()
		return nil
	}
	t.tester.Scroll(ui.Point{X: 800, Y: 400}, 0, 500)
	t.tester.Frame()
	if err := t.tester.Click(label); err != nil {
		return err
	}
	t.tester.Frame()
	return nil
}

func (t *liveShellTarget) opToggleLiveSettings(ctx context.Context, a liveShellAction) liveShellReply {
	targetRefresh := a.MinRefreshSec
	if targetRefresh != 1 && targetRefresh != 5 {
		if t.shell.Settings().EffectiveLiveUIMinRefreshSec() == 1 {
			targetRefresh = 5
		} else {
			targetRefresh = 1
		}
	}
	targetLoopback := !t.shell.Settings().EffectiveLiveUILoopbackHTTPEnabled()
	if a.LoopbackHTTP != nil {
		targetLoopback = *a.LoopbackHTTP
	}

	var (
		opErr            error
		pausedInSettings bool
		policyMinRefresh int
		botHandler       openui.ToolHandlerCtx
	)
	t.withUI(func() {
		t.shell.ActivateChatTab(t.botATabID)
		t.tester.Frame()
		t.shell.OpenSettings()
		t.tester.Frame()
		if botA := t.shell.ChatSessionForTab(t.botATabID); botA != nil && botA.OpenUIHostPaused != nil {
			pausedInSettings = botA.OpenUIHostPaused.Peek()
		}
		if err := t.tester.Click("ADE & Plugins"); err != nil {
			opErr = fmt.Errorf("click ADE & Plugins: %w", err)
			t.shell.CloseSettings()
			t.tester.Frame()
			return
		}
		t.tester.Frame()

		if t.shell.Settings().EffectiveLiveUIMinRefreshSec() != targetRefresh {
			if err := t.clickSettingsControlLocked("Live monitoring minimum refresh selector"); err != nil {
				opErr = fmt.Errorf("open min refresh selector: %w", err)
				t.shell.CloseSettings()
				t.tester.Frame()
				return
			}
			optLabel := fmt.Sprintf("%ds", targetRefresh)
			if err := t.tester.Click(optLabel); err != nil {
				opErr = fmt.Errorf("select %s: %w", optLabel, err)
				t.shell.CloseSettings()
				t.tester.Frame()
				return
			}
			t.tester.Frame()
		}

		if t.shell.Settings().EffectiveLiveUILoopbackHTTPEnabled() != targetLoopback {
			if err := t.clickSettingsControlLocked("Allow local loopback HTTP probes"); err != nil {
				opErr = fmt.Errorf("toggle loopback HTTP: %w", err)
				t.shell.CloseSettings()
				t.tester.Frame()
				return
			}
		}

		t.shell.CloseSettings()
		t.tester.Frame()
		if botA := t.shell.ChatSessionForTab(t.botATabID); botA != nil {
			if botA.OpenUILivePolicy != nil {
				policyMinRefresh = botA.OpenUILivePolicy.Peek().MinRefreshSeconds
			}
			botHandler = botA.OpenUIToolHandler
		}
	})
	if opErr != nil {
		return liveShellReply{OK: false, Error: opErr.Error()}
	}
	if botHandler == nil {
		return liveShellReply{OK: false, Error: "bot-a tool handler nil after settings toggle"}
	}

	pollsBefore := t.httpPolls.Load()
	res, err := botHandler(ctx, "http.get_local", map[string]any{"url": t.httpSrv.URL})
	pollsAfter := t.httpPolls.Load()

	httpAllowed := false
	httpBlocked := false
	if targetLoopback {
		if err == nil {
			if m, ok := res.(map[string]any); ok && m["status"] == "live" && pollsAfter > pollsBefore {
				httpAllowed = true
			}
		}
	} else {
		if errors.Is(err, livestream.ErrLoopbackHTTPDisabled) && pollsAfter == pollsBefore {
			httpBlocked = true
		}
	}

	return liveShellReply{
		OK:               true,
		PolicyMinRefresh: policyMinRefresh,
		HTTPAllowed:      httpAllowed,
		HTTPErrorBlocked: httpBlocked,
		PausedInSettings: pausedInSettings,
	}
}

func (t *liveShellTarget) opDeactivateAndReenable(ctx context.Context) liveShellReply {
	var oldHandler openui.ToolHandlerCtx
	t.withUI(func() {
		if botA := t.shell.ChatSessionForTab(t.botATabID); botA != nil {
			oldHandler = botA.OpenUIToolHandler
		}
	})
	if oldHandler == nil {
		return liveShellReply{OK: false, Error: "missing bot-a tool handler before deactivate"}
	}
	if _, err := oldHandler(ctx, "terminal.list", nil); err != nil {
		return liveShellReply{OK: false, Error: "pre-deactivate terminal.list failed: " + err.Error()}
	}

	liveRec := bothome.BoardRecord{
		ID:           "b-before-deact",
		Title:        "Live Before Deact",
		BotID:        "bot-a",
		OpenUISource: `root = Stack([Text("LIVE-BEFORE-DEACT")])`,
		Revision:     1,
	}
	t.daemon.setBoards([]bothome.BoardRecord{liveRec})
	var boardRes map[string]any
	_ = t.callDesktopPumped(ctx, rpcv1.MethodDesktopBoardSync, map[string]any{
		"boards": []bothome.BoardRecord{liveRec},
	}, &boardRes)

	t.withUI(func() {
		t.shell.SetRightBoardOpen(true)
		t.tester.Frame()
	})
	_ = t.waitUI(2*time.Second, func() bool { return t.rightBoardOpenLocked() })

	staleBoards := []bothome.BoardRecord{{
		ID:           "b-stale-race",
		Title:        "Stale Board",
		OpenUISource: `root = Stack([Text("STALE-BOARD-LEAK")])`,
		Revision:     99,
	}}
	gate, entered := t.daemon.armBoardListRace(staleBoards)
	t.withUI(func() {
		t.shell.SetRightBoardOpen(true)
	})
	select {
	case <-entered:
	case <-time.After(1 * time.Second):
	}
	close(gate)
	time.Sleep(15 * time.Millisecond)

	var (
		deactErr     error
		deactOpen    bool
		deactBoards  int
		deactBotsOn  bool
		deactStaleUI bool
	)
	t.withUI(func() {
		deactErr = t.shell.DeactivateAllOptional(ctx)
		t.tester.Frame()
		t.tester.Frame()
		deactOpen = t.rightBoardOpenLocked()
		deactBoards = t.countRenderedBoardsLocked()
		deactBotsOn = t.shell.BotsEnabled()
		deactStaleUI = t.tester.HasText("STALE-BOARD-LEAK")
	})
	if deactErr != nil {
		return liveShellReply{OK: false, Error: "DeactivateAllOptional: " + deactErr.Error()}
	}

	_, errTerm := oldHandler(ctx, "terminal.list", nil)
	_, errStream := oldHandler(ctx, "stream.parse", map[string]any{
		"source": "file",
		"path":   t.logPath,
		"format": "kv",
	})
	pollsBefore := t.httpPolls.Load()
	_, errHTTP := oldHandler(ctx, "http.get_local", map[string]any{"url": t.httpSrv.URL})
	pollsAfter := t.httpPolls.Load()

	regClosed := errors.Is(errTerm, livestream.ErrRegistryClosed) &&
		errors.Is(errStream, livestream.ErrRegistryClosed) &&
		errors.Is(errHTTP, livestream.ErrRegistryClosed) &&
		pollsAfter == pollsBefore
	deactClean := !deactOpen && deactBoards == 0 && !deactBotsOn && !deactStaleUI
	if !deactClean || !regClosed {
		t.deactivateLeaks.Add(1)
	}

	t.daemon.setBoards(nil)
	var reenableErr error
	t.withUI(func() {
		reenableErr = t.shell.SetBotsEnabled(true)
		t.tester.Frame()
	})
	if reenableErr != nil {
		return liveShellReply{OK: false, Error: "re-enable SetBotsEnabled(true): " + reenableErr.Error()}
	}
	if err := t.connectDaemonAndRegister(ctx); err != nil {
		return liveShellReply{OK: false, Error: "re-enable connectDaemon: " + err.Error()}
	}

	var (
		newHandler    openui.ToolHandlerCtx
		staleOnReopen bool
	)
	t.withUI(func() {
		t.reopenCoreChatTabsLocked()
		if len(t.shell.BlankTabIDs()) == 0 {
			t.blankTabID = t.shell.OpenBlankTab()
		} else {
			t.blankTabID = t.shell.BlankTabIDs()[0]
		}
		t.shell.ActivateChatTab(t.botATabID)
		t.shell.SetRightBoardOpen(true)
		t.tester.Frame()
		t.tester.Frame()
		staleOnReopen = t.tester.HasText("STALE-BOARD-LEAK")
		t.shell.SetRightBoardOpen(false)
		t.tester.Frame()
		if botA := t.shell.ChatSessionForTab(t.botATabID); botA != nil {
			newHandler = botA.OpenUIToolHandler
		}
	})
	if staleOnReopen {
		t.deactivateLeaks.Add(1)
	}
	reenabledOK := !staleOnReopen && newHandler != nil
	if newHandler != nil {
		if _, err := newHandler(ctx, "terminal.list", nil); err != nil {
			reenabledOK = false
		}
	}

	return liveShellReply{
		OK:                   true,
		DeactivatedClean:     deactClean && !staleOnReopen,
		RegistryStayedClosed: regClosed,
		ReenabledOK:          reenabledOK,
	}
}

func (t *liveShellTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	var snap liveShellSnap
	t.withUI(func() {
		t.tester.Frame()
		st := t.shell.Settings()
		snap = liveShellSnap{
			OwnedWrites:           len(t.tester.OwnedWrites()),
			Untracked:             len(t.tester.Untracked()),
			StaticEffects:         len(t.tester.StaticEffects()),
			StoreWrites:           len(t.tester.StoreWrites()),
			RegularChatToolNil:    t.regularChatToolNilLocked(),
			RegularChatPatchFires: t.regularChatPatchFires.Load(),
			CrossBotLeaks:         t.crossBotLeaks.Load(),
			SpuriousPatchFires:    t.spuriousPatchFires.Load(),
			DeactivateLeaks:       t.deactivateLeaks.Load(),
			BoardsCount:           t.countRenderedBoardsLocked(),
			RightBoardOpen:        t.rightBoardOpenLocked(),
			BotsEnabled:           t.shell.BotsEnabled(),
			ActiveSurface:         t.activeSurfaceLocked(),
			MinRefreshSec:         st.EffectiveLiveUIMinRefreshSec(),
			LoopbackHTTPEnabled:   st.EffectiveLiveUILoopbackHTTPEnabled(),
			HTTPPolls:             t.httpPolls.Load(),
		}
	})
	return snap, nil
}

func (t *liveShellTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed.Store(true)
	if t.daemon != nil {
		t.daemon.Close()
	}
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	var err error
	if t.shell != nil {
		err = t.shell.Close()
		t.shell = nil
	}
	uiThreadMu.Unlock()
	if t.httpSrv != nil {
		t.httpSrv.Close()
		t.httpSrv = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}
