package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("dock_feed_visibility", openDockFeedVisTarget)
	registerTarget("desktop_feed_leases", openDesktopFeedLeasesTarget)
}

type dockFeedVisAct struct {
	Op        string `json:"op"`
	Open      bool   `json:"open,omitempty"`
	Pane      string `json:"pane,omitempty"`
	Paused    bool   `json:"paused,omitempty"`
	Mode      string `json:"mode,omitempty"`
	BoardID   string `json:"boardId,omitempty"`
	Collapsed bool   `json:"collapsed,omitempty"`
	WithFeed  bool   `json:"withFeed,omitempty"`
}

type dockFeedVisReply struct {
	OK                 bool `json:"ok"`
	EventCount         int  `json:"eventCount"`
	SnapshotRestoredOK bool `json:"snapshotRestoredOk,omitempty"`
}

type dockFeedVisBoard struct {
	ID        string `json:"id"`
	Collapsed bool   `json:"collapsed"`
	HasFeed   bool   `json:"hasFeed"`
}

type dockFeedVisSnap struct {
	Open            bool               `json:"open"`
	Pane            string             `json:"pane"`
	WindowPaused    bool               `json:"windowPaused"`
	ViewMode        string             `json:"viewMode"`
	ActiveBoardID   string             `json:"activeBoardId"`
	Boards          []dockFeedVisBoard `json:"boards"`
	ExpectedVisible map[string]bool    `json:"expectedVisible"`
	CallbackVisible map[string]bool    `json:"callbackVisible"`
	OwnedWrites     int                `json:"ownedWrites"`
	Untracked       int                `json:"untracked"`
	StaticEffects   int                `json:"staticEffects"`
	StoreWrites     int                `json:"storeWrites"`
}

type dockFeedVisTarget struct {
	mu              sync.Mutex
	dockState       *boards.DockState
	openSig         *ui.Signal[bool]
	paneSig         *ui.Signal[string]
	remountSig      *ui.Signal[int]
	windowPausedSig *ui.Signal[bool]
	boardsSig       *ui.Signal[[]bothome.BoardRecord]
	feedStatesSig   *ui.Signal[map[string]string]
	tester          *ui.Tester
	stepEventCount  int
	callbackVisible map[string]bool
	boardRev        int64
}

func makeTearDockBoard(id string, collapsed, withFeed bool, rev int64) bothome.BoardRecord {
	rec := bothome.BoardRecord{
		ID:           id,
		Title:        "Board " + id,
		OpenUISource: `root = Text("` + id + `")`,
		Revision:     rev,
		Collapsed:    collapsed,
	}
	if withFeed {
		rec.Feeds = []bothome.FeedSpec{{
			ID:      "b:" + id + ":mon",
			Slug:    "mon",
			Mode:    bothome.FeedModeRPC,
			Command: []string{"python3", "m.py"},
		}}
	}
	return rec
}

func openDockFeedVisTarget(_ context.Context, _ openRequest) (targetInstance, error) {
	t := &dockFeedVisTarget{
		dockState:       boards.NewDockState(),
		openSig:         ui.NewSignal(true),
		paneSig:         ui.NewSignal("board"),
		remountSig:      ui.NewSignal(0),
		windowPausedSig: ui.NewSignal(false),
		boardsSig: ui.NewSignalFunc([]bothome.BoardRecord{
			makeTearDockBoard("b1", false, true, 1),
			makeTearDockBoard("b2", false, true, 1),
		}, nil),
		feedStatesSig: ui.NewSignalFunc(map[string]string{
			"b:b1:mon": "running",
			"b:b2:mon": "running",
		}, nil),
		callbackVisible: make(map[string]bool),
		boardRev:        1,
	}
	toks := kit.TokensFromTheme(theme.Campbell(), config.FontSpec{}, config.FontSpec{})
	toks.Locale = config.LocaleEN

	uiThreadMu.Lock()
	t.tester = ui.NewTester(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(t.openSig, func() {
				ui.Dynamic(func() {
					pane := t.paneSig.Get()
					_ = t.remountSig.Get()
					ui.Untrack(func() struct{} {
						if pane == "board" {
							boards.RenderBoardPanel(boards.BoardDockProps{
								Tokens:       toks,
								State:        t.dockState,
								Open:         t.openSig,
								Boards:       t.boardsSig,
								FeedStates:   t.feedStatesSig,
								WindowPaused: t.windowPausedSig,
								OnBoardVisibleChange: func(board bothome.BoardRecord, visible bool) {
									t.stepEventCount++
									if visible {
										t.callbackVisible[board.ID] = true
									} else {
										delete(t.callbackVisible, board.ID)
									}
								},
							})
						} else {
							ui.Box().Label("Right Diff").Children(func() { ui.Text("Diff") })
						}
						return struct{}{}
					})
				})
			})
		})
	}, 960, 720)
	t.tester.Frame()
	t.stepEventCount = 0
	uiThreadMu.Unlock()
	return t, nil
}

func (t *dockFeedVisTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var a dockFeedVisAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	t.stepEventCount = 0
	rep := dockFeedVisReply{OK: true}
	switch a.Op {
	case "set_open":
		t.openSig.Set(a.Open)
		t.tester.Frame()
	case "set_pane":
		t.paneSig.Set(a.Pane)
		t.tester.Frame()
	case "remount":
		t.remountSig.Set(t.remountSig.Peek() + 1)
		t.tester.Frame()
	case "set_window_paused":
		t.windowPausedSig.Set(a.Paused)
		t.tester.Frame()
	case "set_view_mode":
		snap := t.dockState.ExportSnapshot()
		snap.ViewMode = a.Mode
		t.dockState.ImportSnapshot(snap)
		t.tester.Frame()
	case "select_active_board":
		snap := t.dockState.ExportSnapshot()
		snap.ActiveBoardID = a.BoardID
		t.dockState.ImportSnapshot(snap)
		t.tester.Frame()
	case "toggle_collapse":
		cur := slices.Clone(t.boardsSig.Peek())
		for i := range cur {
			if cur[i].ID == a.BoardID {
				cur[i].Collapsed = a.Collapsed
				t.boardRev++
				cur[i].Revision = t.boardRev
			}
		}
		t.boardsSig.Set(cur)
		t.tester.Frame()
	case "pin_board":
		cur := slices.Clone(t.boardsSig.Peek())
		found := false
		for _, b := range cur {
			if b.ID == a.BoardID {
				found = true
				break
			}
		}
		if !found {
			t.boardRev++
			cur = append(cur, makeTearDockBoard(a.BoardID, false, a.WithFeed, t.boardRev))
			t.boardsSig.Set(cur)
			t.tester.Frame()
		}
	case "unpin_board":
		cur := t.boardsSig.Peek()
		next := make([]bothome.BoardRecord, 0, len(cur))
		for _, b := range cur {
			if b.ID != a.BoardID {
				next = append(next, b)
			}
		}
		t.boardsSig.Set(next)
		t.tester.Frame()
	case "attach_feed":
		cur := slices.Clone(t.boardsSig.Peek())
		for i := range cur {
			if cur[i].ID == a.BoardID && len(cur[i].Feeds) == 0 {
				t.boardRev++
				cur[i].Revision = t.boardRev
				cur[i].Feeds = []bothome.FeedSpec{{
					ID:      "b:" + a.BoardID + ":mon",
					Slug:    "mon",
					Mode:    bothome.FeedModeRPC,
					Command: []string{"python3", "m.py"},
				}}
			}
		}
		t.boardsSig.Set(cur)
		t.tester.Frame()
	case "reacquire_visible_leases":
		t.dockState.ReacquireVisibleFeedLeases()
	case "snapshot_roundtrip":
		snap := t.dockState.ExportSnapshot()
		buf, err := json.Marshal(snap)
		if err != nil {
			return nil, err
		}
		var dec boards.DockSnapshot
		if err := json.Unmarshal(buf, &dec); err != nil {
			return nil, err
		}
		t.dockState.ImportSnapshot(dec)
		t.tester.Frame()
		rep.SnapshotRestoredOK = true
	default:
		return nil, fmt.Errorf("unknown dock_feed_visibility op %q", a.Op)
	}
	rep.EventCount = t.stepEventCount
	return rep, nil
}

func (t *dockFeedVisTarget) expectedVisibleLocked() map[string]bool {
	out := make(map[string]bool)
	if !t.openSig.Peek() || t.paneSig.Peek() != "board" || t.windowPausedSig.Peek() {
		return out
	}
	list := t.boardsSig.Peek()
	if len(list) == 0 {
		return out
	}
	snap := t.dockState.ExportSnapshot()
	if snap.ViewMode == "focused" && len(list) > 1 {
		targetID := list[0].ID
		for _, b := range list {
			if b.ID == snap.ActiveBoardID {
				targetID = b.ID
				break
			}
		}
		for _, b := range list {
			if b.ID == targetID && !b.Collapsed && len(b.Feeds) > 0 {
				out[b.ID] = true
			}
		}
		return out
	}
	for _, b := range list {
		if !b.Collapsed && len(b.Feeds) > 0 {
			out[b.ID] = true
		}
	}
	return out
}

func (t *dockFeedVisTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()
	snap := t.dockState.ExportSnapshot()
	list := t.boardsSig.Peek()
	bs := make([]dockFeedVisBoard, len(list))
	for i, b := range list {
		bs[i] = dockFeedVisBoard{ID: b.ID, Collapsed: b.Collapsed, HasFeed: len(b.Feeds) > 0}
	}
	return dockFeedVisSnap{
		Open:            t.openSig.Peek(),
		Pane:            t.paneSig.Peek(),
		WindowPaused:    t.windowPausedSig.Peek(),
		ViewMode:        snap.ViewMode,
		ActiveBoardID:   snap.ActiveBoardID,
		Boards:          bs,
		ExpectedVisible: t.expectedVisibleLocked(),
		CallbackVisible: maps.Clone(t.callbackVisible),
		OwnedWrites:     len(t.tester.OwnedWrites()),
		Untracked:       len(t.tester.Untracked()),
		StaticEffects:   len(t.tester.StaticEffects()),
		StoreWrites:     len(t.tester.StoreWrites()),
	}, nil
}

func (t *dockFeedVisTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	return nil
}

type tearFeedRec struct {
	state          string
	seq            int
	resetSeqOnWake bool
	leases         map[string]bool
}

type tearFeedCall struct {
	method   string
	clientID string
	ownerID  string
	feedID   string
}

type tearFeedMockDaemon struct {
	srv             *ipc.Server
	mu              sync.Mutex
	conns           []net.Conn
	boards          []bothome.BoardRecord
	feeds           map[string]*tearFeedRec
	calls           []tearFeedCall
	inFlight        atomic.Int32
	acquireDelayMs  int
	releaseDelayMs  int
	stopDelayMs     int
	noBumpOnRefresh bool
	markHotSwapAt   int
	stopCount       int
	readCount       int
	forcedReadCount int
}

func makeTearShellBoard(boardID, feedID string) bothome.BoardRecord {
	src := fmt.Sprintf(
		`m = Query("feed.read", {id: %q}, {status: "stopped", seq: 0}, 60)`+"\n"+
			`root = Stack([Text("board-%s"), Text(@Default(m.status, "stopped"))])`,
		feedID, boardID,
	)
	return bothome.BoardRecord{
		ID:           boardID,
		BotID:        "bot-a",
		Title:        "Board " + boardID,
		OpenUISource: src,
		Revision:     1,
		Feeds: []bothome.FeedSpec{{
			ID:      feedID,
			Slug:    "mon",
			Mode:    bothome.FeedModeRPC,
			Command: []string{"python3", "mon.py"},
		}},
	}
}

func newTearFeedMockDaemon() *tearFeedMockDaemon {
	d := &tearFeedMockDaemon{
		srv: ipc.NewServer(ipc.ServerConfig{ServerName: "tear-desktop-feed-leases"}),
		boards: []bothome.BoardRecord{
			makeTearShellBoard("b1", "b:b1:mon"),
			makeTearShellBoard("b2", "b:b2:mon"),
		},
		feeds: map[string]*tearFeedRec{
			"b:b1:mon": {state: "stopped", seq: 1, leases: map[string]bool{}},
			"b:b2:mon": {state: "stopped", seq: 1, leases: map[string]bool{}},
		},
		markHotSwapAt: -1,
	}

	d.srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		_ = json.Unmarshal(raw, &p)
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
	d.srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		d.mu.Lock()
		list := slices.Clone(d.boards)
		d.mu.Unlock()
		return map[string]any{"boards": list}, nil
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
				d.boards[i].Revision++
				return d.boards[i], nil
			}
		}
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "board not found"}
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
			} else {
				for _, f := range b.Feeds {
					if rec, ok := d.feeds[f.ID]; ok {
						clear(rec.leases)
						rec.state = "stopped"
					}
				}
			}
		}
		d.boards = next
		d.mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	d.srv.Register(rpcv1.MethodFeedLeaseAcquire, func(ctx context.Context, raw json.RawMessage) (any, error) {
		d.inFlight.Add(1)
		defer d.inFlight.Add(-1)
		var p struct {
			FeedID    string `json:"feed_id"`
			ClientID  string `json:"client_id"`
			LeaseKind string `json:"lease_kind"`
			OwnerID   string `json:"owner_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if err := d.maybeDelay(ctx, "acquire"); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.calls = append(d.calls, tearFeedCall{
			method: rpcv1.MethodFeedLeaseAcquire, clientID: p.ClientID, ownerID: p.OwnerID, feedID: p.FeedID,
		})
		rec := d.ensureFeedLocked(p.FeedID)
		rec.leases[p.ClientID+"|"+p.LeaseKind+"|"+p.OwnerID] = true
		rec.state = "running"
		if rec.resetSeqOnWake {
			rec.seq = 1
			rec.resetSeqOnWake = false
		} else if !d.noBumpOnRefresh {
			rec.seq++
		}
		return map[string]any{"state": rec.state}, nil
	})
	d.srv.Register(rpcv1.MethodFeedLeaseRelease, func(ctx context.Context, raw json.RawMessage) (any, error) {
		d.inFlight.Add(1)
		defer d.inFlight.Add(-1)
		var p struct {
			FeedID    string `json:"feed_id"`
			ClientID  string `json:"client_id"`
			LeaseKind string `json:"lease_kind"`
			OwnerID   string `json:"owner_id"`
			Immediate bool   `json:"immediate"`
		}
		_ = json.Unmarshal(raw, &p)
		if err := d.maybeDelay(ctx, "release"); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.calls = append(d.calls, tearFeedCall{
			method: rpcv1.MethodFeedLeaseRelease, clientID: p.ClientID, ownerID: p.OwnerID, feedID: p.FeedID,
		})
		rec := d.ensureFeedLocked(p.FeedID)
		delete(rec.leases, p.ClientID+"|"+p.LeaseKind+"|"+p.OwnerID)
		if len(rec.leases) == 0 && rec.state == "running" {
			if p.Immediate {
				rec.state = "stopped"
			} else {
				rec.state = "idle_grace"
			}
		}
		return map[string]any{"ok": true, "state": rec.state}, nil
	})
	d.srv.Register(rpcv1.MethodFeedStart, func(ctx context.Context, raw json.RawMessage) (any, error) {
		d.inFlight.Add(1)
		defer d.inFlight.Add(-1)
		var p struct {
			FeedID   string `json:"feed_id"`
			ClientID string `json:"client_id"`
			OwnerID  string `json:"owner_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if err := d.maybeDelay(ctx, "acquire"); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.calls = append(d.calls, tearFeedCall{
			method: rpcv1.MethodFeedStart, clientID: p.ClientID, ownerID: p.OwnerID, feedID: p.FeedID,
		})
		rec := d.ensureFeedLocked(p.FeedID)
		rec.leases[p.ClientID+"|owner|"+p.OwnerID] = true
		rec.state = "running"
		rec.seq++
		return map[string]any{"state": rec.state}, nil
	})
	d.srv.Register(rpcv1.MethodFeedStop, func(ctx context.Context, raw json.RawMessage) (any, error) {
		d.inFlight.Add(1)
		defer d.inFlight.Add(-1)
		var p struct {
			FeedID string `json:"feed_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if err := d.maybeDelay(ctx, "stop"); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.stopCount++
		d.calls = append(d.calls, tearFeedCall{method: rpcv1.MethodFeedStop, feedID: p.FeedID})
		rec := d.ensureFeedLocked(p.FeedID)
		clear(rec.leases)
		rec.state = "stopped"
		return map[string]any{"ok": true, "id": p.FeedID}, nil
	})
	d.srv.Register(rpcv1.MethodFeedRead, func(_ context.Context, raw json.RawMessage) (any, error) {
		d.inFlight.Add(1)
		defer d.inFlight.Add(-1)
		var p struct {
			FeedID  string `json:"feed_id"`
			Refresh bool   `json:"refresh"`
		}
		_ = json.Unmarshal(raw, &p)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.readCount++
		if p.Refresh {
			d.forcedReadCount++
		}
		rec := d.ensureFeedLocked(p.FeedID)
		if rec.state == "running" && p.Refresh && !d.noBumpOnRefresh {
			rec.seq++
		}
		return map[string]any{
			"feed_id": p.FeedID,
			"status":  rec.state,
			"seq":     rec.seq,
			"data":    map[string]any{"seq": rec.seq},
		}, nil
	})
	return d
}

func (d *tearFeedMockDaemon) maybeDelay(ctx context.Context, kind string) error {
	d.mu.Lock()
	ms := 0
	switch kind {
	case "acquire":
		ms = d.acquireDelayMs
	case "release":
		ms = d.releaseDelayMs
	case "stop":
		ms = d.stopDelayMs
	}
	d.mu.Unlock()
	if ms <= 0 {
		return nil
	}
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (d *tearFeedMockDaemon) ensureFeedLocked(feedID string) *tearFeedRec {
	rec, ok := d.feeds[feedID]
	if !ok {
		rec = &tearFeedRec{state: "stopped", seq: 1, leases: map[string]bool{}}
		d.feeds[feedID] = rec
	}
	return rec
}

func (d *tearFeedMockDaemon) Dial(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
	c1, c2 := net.Pipe()
	d.mu.Lock()
	d.conns = append(d.conns, c1, c2)
	d.mu.Unlock()
	go func() {
		_ = d.srv.ServeConn(context.Background(), c2)
		d.mu.Lock()
		for _, rec := range d.feeds {
			clear(rec.leases)
			if rec.state == "running" {
				rec.state = "idle_grace"
			}
		}
		d.mu.Unlock()
	}()
	return ipc.NewClient(c1, cfg), nil
}

func (d *tearFeedMockDaemon) DropConnections() {
	d.mu.Lock()
	conns := slices.Clone(d.conns)
	d.conns = nil
	for _, rec := range d.feeds {
		clear(rec.leases)
		if rec.state == "running" {
			rec.state = "idle_grace"
		}
	}
	d.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (d *tearFeedMockDaemon) Close() {
	d.DropConnections()
	d.srv.CloseConnections()
}

type desktopFeedLeaseAct struct {
	Op             string `json:"op"`
	Pane           string `json:"pane,omitempty"`
	BoardID        string `json:"boardId,omitempty"`
	FeedID         string `json:"feedId,omitempty"`
	Status         string `json:"status,omitempty"`
	State          string `json:"state,omitempty"`
	ResetSeqOnWake bool   `json:"resetSeqOnWake,omitempty"`
	AcquireDelayMs int    `json:"acquireDelayMs,omitempty"`
	ReleaseDelayMs int    `json:"releaseDelayMs,omitempty"`
	StopDelayMs    int    `json:"stopDelayMs,omitempty"`
	NoBumpSeq      bool   `json:"noBumpSeq,omitempty"`
}

type desktopFeedLeaseReply struct {
	OK                   bool   `json:"ok"`
	Skipped              bool   `json:"skipped,omitempty"`
	ToggledAction        string `json:"toggledAction,omitempty"`
	ReadStatus           string `json:"readStatus,omitempty"`
	ReadStalled          bool   `json:"readStalled,omitempty"`
	ReadErrored          bool   `json:"readErrored,omitempty"`
	ReleasesAfterHotSwap int    `json:"releasesAfterHotSwap,omitempty"`
}

type desktopFeedLeaseSnap struct {
	RightOpen            bool                `json:"rightOpen"`
	RightPane            string              `json:"rightPane"`
	Deactivated          bool                `json:"deactivated"`
	HotSwapped           bool                `json:"hotSwapped"`
	AllClientIDsValid    bool                `json:"allClientIdsValid"`
	ReleasesAfterHotSwap int                 `json:"releasesAfterHotSwap"`
	BoardIDs             []string            `json:"boardIds"`
	BoardCollapsed       map[string]bool     `json:"boardCollapsed"`
	BoardFeedBadge       map[string]string   `json:"boardFeedBadge"`
	DaemonLeases         map[string][]string `json:"daemonLeases"`
	DaemonStates         map[string]string   `json:"daemonStates"`
	StopCount            int                 `json:"stopCount"`
	ReadCount            int                 `json:"readCount"`
	ForcedReadCount      int                 `json:"forcedReadCount"`
	OwnedWrites          int                 `json:"ownedWrites"`
	Untracked            int                 `json:"untracked"`
	StaticEffects        int                 `json:"staticEffects"`
	StoreWrites          int                 `json:"storeWrites"`
}

type desktopFeedLeasesTarget struct {
	dir         string
	ownDir      bool
	daemon      *tearFeedMockDaemon
	shell       *desktop.Shell
	tester      *ui.Tester
	handler     openui.ToolHandlerCtx
	stateMu     sync.Mutex
	deactivated bool
	hotSwapped  bool
	seq         atomic.Int64
	closed      atomic.Bool
}

func openDesktopFeedLeasesTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
	store, err := config.NewFileStore(dir)
	if err != nil {
		cleanupDir()
		return nil, err
	}
	st := config.DefaultSettings()
	st.Locale = config.LocaleEN
	st.BotsEnabled = true
	st.LiveUIMinRefreshSec = 60
	if err := store.Save(ctx, st); err != nil {
		cleanupDir()
		return nil, err
	}
	d := newTearFeedMockDaemon()
	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:   "tear-desktop-feed-leases",
		DataDir:      dir,
		TerminalDir:  wsDir,
		ConfigStore:  store,
		Settings:     &st,
		InitialMode:  desktop.ModeTerminal,
		DaemonDialer: d.Dial,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return io.NopCloser(strings.NewReader("")), nil
		},
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		d.Close()
		cleanupDir()
		return nil, err
	}
	t := &desktopFeedLeasesTarget{dir: dir, ownDir: ownDir, daemon: d, shell: sh}

	uiThreadMu.Lock()
	t.tester = ui.NewTester(sh.View, 1360, 1200)
	t.tester.Frame()
	uiThreadMu.Unlock()

	if err := t.connectAndRegister(ctx); err != nil {
		_ = t.Close()
		return nil, err
	}
	t.withUI(func() {
		tabID := sh.OpenBotChatTab("bot-a", "default", "Bot A", true)
		if sess := sh.ChatSessionForTab(tabID); sess != nil {
			t.handler = sess.OpenUIToolHandler
		}
		t.tester.Frame()
	})
	_ = t.callDesktopPumped(ctx, rpcv1.MethodDesktopBoardSync, map[string]any{"boards": d.boards}, nil)
	t.settle(80 * time.Millisecond)
	return t, nil
}

func (t *desktopFeedLeasesTarget) withUI(fn func()) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	if t.closed.Load() || t.tester == nil {
		return
	}
	fn()
}

func (t *desktopFeedLeasesTarget) waitUI(timeout time.Duration, pred func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ok := false
		t.withUI(func() {
			t.tester.Frame()
			ok = pred()
		})
		if ok {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	ok := false
	t.withUI(func() {
		t.tester.Frame()
		ok = pred()
	})
	return ok
}

func (t *desktopFeedLeasesTarget) settle(maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	quiet := 0
	for time.Now().Before(deadline) {
		t.withUI(func() { t.tester.Frame() })
		if t.daemon.inFlight.Load() == 0 {
			quiet++
			if quiet >= 4 {
				return
			}
		} else {
			quiet = 0
		}
		time.Sleep(8 * time.Millisecond)
	}
	t.withUI(func() { t.tester.Frame() })
}

func (t *desktopFeedLeasesTarget) callDesktopPumped(ctx context.Context, method string, params, out any) error {
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- t.daemon.srv.CallDesktop(callCtx, method, params, out) }()
	for {
		t.withUI(func() { t.tester.Frame() })
		select {
		case err := <-errCh:
			t.withUI(func() { t.tester.Frame() })
			return err
		case <-time.After(4 * time.Millisecond):
		}
	}
}

func (t *desktopFeedLeasesTarget) connectAndRegister(ctx context.Context) error {
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: fmt.Sprintf("tear-df-%d", t.seq.Add(1))}
	if _, err := t.shell.ADE().ConnectDaemon(ctx, &ep); err != nil {
		return err
	}
	if !t.waitUI(2*time.Second, func() bool {
		return t.shell.DesktopBridge().Registered() && t.daemon.srv.HasDesktop()
	}) {
		return errors.New("desktop bridge did not register")
	}
	return nil
}

func (t *desktopFeedLeasesTarget) findCardControlLocked(boardID string, names ...string) (ui.AccessInfo, bool) {
	all := t.tester.AccessAll()
	var cardBounds ui.Rect
	foundCard := false
	targetGroup := "Board " + boardID
	for _, a := range all {
		if a.Role == ui.RoleGroup && a.Name == targetGroup {
			cardBounds = a.Bounds
			foundCard = true
			break
		}
	}
	if !foundCard {
		return ui.AccessInfo{}, false
	}
	for _, a := range all {
		if a.Bounds.W <= 0 || a.Bounds.H <= 0 {
			continue
		}
		inside := a.Bounds.X >= cardBounds.X-1 && a.Bounds.Y >= cardBounds.Y-1 &&
			a.Bounds.X+a.Bounds.W <= cardBounds.X+cardBounds.W+1 &&
			a.Bounds.Y+a.Bounds.H <= cardBounds.Y+cardBounds.H+1
		if !inside {
			continue
		}
		for _, want := range names {
			if a.Name == want {
				return a, true
			}
		}
	}
	return ui.AccessInfo{}, false
}

func (t *desktopFeedLeasesTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a desktopFeedLeaseAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	t.stateMu.Lock()
	hs := t.hotSwapped
	t.stateMu.Unlock()
	if hs {
		return desktopFeedLeaseReply{OK: true, Skipped: true}, nil
	}

	rep := desktopFeedLeaseReply{OK: true}
	switch a.Op {
	case "open_right_board":
		t.withUI(func() {
			t.shell.SetRightBoardOpen(true)
			t.tester.Frame()
		})
		t.stateMu.Lock()
		t.deactivated = false
		t.stateMu.Unlock()
	case "close_right_sidebar":
		t.withUI(func() {
			t.shell.SetRightSidebarOpen(false)
			t.tester.Frame()
		})
	case "select_right_pane":
		pane := desktop.RightBoard
		if a.Pane == "diff" {
			pane = desktop.RightDiff
		} else if a.Pane == "subagent" {
			pane = desktop.RightSubagent
		}
		t.withUI(func() {
			t.shell.SelectRightPane(pane)
			t.tester.Frame()
		})
	case "click_collapse":
		clicked := false
		t.withUI(func() {
			t.tester.Frame()
			if btn, ok := t.findCardControlLocked(a.BoardID, "Collapse", "Expand"); ok {
				t.tester.ClickAt(ui.Point{X: btn.Bounds.X + btn.Bounds.W/2, Y: btn.Bounds.Y + btn.Bounds.H/2})
				t.tester.Frame()
				clicked = true
			}
		})
		rep.Skipped = !clicked
	case "click_feed_toggle":
		clicked := false
		t.withUI(func() {
			t.tester.Frame()
			if btn, ok := t.findCardControlLocked(a.BoardID, "Stop feed", "Start feed"); ok {
				if btn.Name == "Stop feed" {
					rep.ToggledAction = "stop"
				} else {
					rep.ToggledAction = "start"
				}
				t.tester.ClickAt(ui.Point{X: btn.Bounds.X + btn.Bounds.W/2, Y: btn.Bounds.Y + btn.Bounds.H/2})
				t.tester.Frame()
				clicked = true
			}
		})
		rep.Skipped = !clicked
	case "click_unpin":
		clicked := false
		t.withUI(func() {
			t.tester.Frame()
			if btn, ok := t.findCardControlLocked(a.BoardID, "Unpin"); ok {
				t.tester.ClickAt(ui.Point{X: btn.Bounds.X + btn.Bounds.W/2, Y: btn.Bounds.Y + btn.Bounds.H/2})
				t.tester.Frame()
				clicked = true
			}
		})
		rep.Skipped = !clicked
	case "daemon_sync_drop_board":
		t.daemon.mu.Lock()
		next := make([]bothome.BoardRecord, 0, len(t.daemon.boards))
		for _, b := range t.daemon.boards {
			if b.ID != a.BoardID {
				next = append(next, b)
			}
		}
		t.daemon.boards = next
		t.daemon.mu.Unlock()
		_ = t.callDesktopPumped(ctx, rpcv1.MethodDesktopBoardSync, map[string]any{"boards": next}, nil)
	case "repin_board":
		t.daemon.mu.Lock()
		found := false
		for _, b := range t.daemon.boards {
			if b.ID == a.BoardID {
				found = true
				break
			}
		}
		if !found {
			t.daemon.boards = append(t.daemon.boards, makeTearShellBoard(a.BoardID, "b:"+a.BoardID+":mon"))
		}
		list := slices.Clone(t.daemon.boards)
		t.daemon.mu.Unlock()
		_ = t.callDesktopPumped(ctx, rpcv1.MethodDesktopBoardSync, map[string]any{"boards": list}, nil)
	case "forced_feed_read", "bg_feed_read":
		if t.handler == nil {
			return nil, errors.New("OpenUIToolHandler is nil")
		}
		readCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		if a.Op == "forced_feed_read" {
			readCtx = openui.WithForcedRefresh(readCtx)
		}
		start := time.Now()
		res, err := t.handler(readCtx, "feed.read", map[string]any{"id": a.FeedID})
		rep.ReadStalled = time.Since(start) >= 1800*time.Millisecond
		cancel()
		if err != nil {
			rep.ReadErrored = true
		} else if m, ok := res.(map[string]any); ok {
			rep.ReadStatus, _ = m["status"].(string)
		}
	case "daemon_set_status":
		t.daemon.mu.Lock()
		rec := t.daemon.ensureFeedLocked(a.FeedID)
		if a.Status != "" {
			rec.state = a.Status
			if a.Status == "stopped" || a.Status == "error" {
				clear(rec.leases)
			}
		}
		if a.ResetSeqOnWake {
			if rec.seq < 5 {
				rec.seq = 5
			}
			rec.resetSeqOnWake = true
		}
		t.daemon.mu.Unlock()
	case "daemon_push_event":
		payload, _ := json.Marshal(map[string]any{
			"type":    "state",
			"feed_id": a.FeedID,
			"state":   a.State,
		})
		_, _ = t.daemon.srv.PublishEvent("feed", rpcv1.MethodFeedEvent, payload)
		t.withUI(func() { t.tester.Frame() })
	case "daemon_disconnect_reconnect":
		t.daemon.DropConnections()
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) && t.shell.ADE().DaemonConnected() {
			time.Sleep(5 * time.Millisecond)
		}
		t.stateMu.Lock()
		deact := t.deactivated
		t.stateMu.Unlock()
		if !deact {
			if err := t.connectAndRegister(ctx); err != nil {
				return nil, err
			}
		}
	case "set_rpc_delay":
		t.daemon.mu.Lock()
		t.daemon.acquireDelayMs = a.AcquireDelayMs
		t.daemon.releaseDelayMs = a.ReleaseDelayMs
		t.daemon.stopDelayMs = a.StopDelayMs
		t.daemon.noBumpOnRefresh = a.NoBumpSeq
		t.daemon.mu.Unlock()
	case "deactivate_all":
		var derr error
		t.withUI(func() {
			derr = t.shell.DeactivateAllOptional(ctx)
			t.tester.Frame()
		})
		if derr != nil {
			return nil, derr
		}
		t.stateMu.Lock()
		t.deactivated = true
		t.stateMu.Unlock()
	case "reopen_after_deactivate":
		t.withUI(func() {
			t.shell.SetRightBoardOpen(true)
			t.tester.Frame()
		})
		t.stateMu.Lock()
		t.deactivated = false
		t.stateMu.Unlock()
		if err := t.connectAndRegister(ctx); err != nil {
			return nil, err
		}
		t.daemon.mu.Lock()
		list := slices.Clone(t.daemon.boards)
		t.daemon.mu.Unlock()
		_ = t.callDesktopPumped(ctx, rpcv1.MethodDesktopBoardSync, map[string]any{"boards": list}, nil)
	case "hotswap_close":
		t.settle(100 * time.Millisecond)
		t.daemon.mu.Lock()
		t.daemon.markHotSwapAt = len(t.daemon.calls)
		t.daemon.mu.Unlock()
		t.withUI(func() { _ = t.shell.CloseForHotSwap() })
		time.Sleep(40 * time.Millisecond)
		t.stateMu.Lock()
		t.hotSwapped = true
		t.stateMu.Unlock()
		t.daemon.mu.Lock()
		if t.daemon.markHotSwapAt >= 0 && t.daemon.markHotSwapAt <= len(t.daemon.calls) {
			for _, c := range t.daemon.calls[t.daemon.markHotSwapAt:] {
				if c.method == rpcv1.MethodFeedLeaseRelease {
					rep.ReleasesAfterHotSwap++
				}
			}
		}
		t.daemon.mu.Unlock()
	default:
		return nil, fmt.Errorf("unknown desktop_feed_leases op %q", a.Op)
	}
	return rep, nil
}

func (t *desktopFeedLeasesTarget) Observe(_ context.Context) (any, error) {
	t.stateMu.Lock()
	deact := t.deactivated
	hs := t.hotSwapped
	t.stateMu.Unlock()
	if !hs {
		t.settle(300 * time.Millisecond)
	}
	snap := desktopFeedLeaseSnap{
		Deactivated:    deact,
		HotSwapped:     hs,
		BoardIDs:       []string{},
		BoardCollapsed: map[string]bool{},
		BoardFeedBadge: map[string]string{},
		DaemonLeases:   map[string][]string{},
		DaemonStates:   map[string]string{},
	}
	if !hs {
		t.withUI(func() {
			snap.RightOpen = t.shell.RightSidebarOpen()
			snap.RightPane = string(t.shell.RightPane())
			snap.OwnedWrites = len(t.tester.OwnedWrites())
			snap.Untracked = len(t.tester.Untracked())
			snap.StaticEffects = len(t.tester.StaticEffects())
			snap.StoreWrites = len(t.tester.StoreWrites())
			for _, a := range t.tester.AccessAll() {
				if a.Role == ui.RoleGroup && strings.HasPrefix(a.Name, "Board ") && a.Name != "Board dock body" {
					bid := strings.TrimPrefix(a.Name, "Board ")
					snap.BoardIDs = append(snap.BoardIDs, bid)
					if _, ok := t.findCardControlLocked(bid, "Expand"); ok {
						snap.BoardCollapsed[bid] = true
					} else if _, ok := t.findCardControlLocked(bid, "Collapse"); ok {
						snap.BoardCollapsed[bid] = false
					}
					if badge, ok := t.findCardControlLocked(bid, "Running", "Idle", "WSL stopped", "Error"); ok {
						snap.BoardFeedBadge[bid] = badge.Name
					}
				}
			}
			slices.Sort(snap.BoardIDs)
		})
	}
	wantCID := t.shell.ADE().ClientID()
	allValid := strings.HasPrefix(wantCID, "desktop-") && wantCID != "desktop"
	t.daemon.mu.Lock()
	snap.StopCount = t.daemon.stopCount
	snap.ReadCount = t.daemon.readCount
	snap.ForcedReadCount = t.daemon.forcedReadCount
	for _, c := range t.daemon.calls {
		if c.method == rpcv1.MethodFeedLeaseAcquire || c.method == rpcv1.MethodFeedLeaseRelease || c.method == rpcv1.MethodFeedStart {
			if c.clientID != wantCID {
				allValid = false
			}
		}
	}
	if t.daemon.markHotSwapAt >= 0 && t.daemon.markHotSwapAt <= len(t.daemon.calls) {
		for _, c := range t.daemon.calls[t.daemon.markHotSwapAt:] {
			if c.method == rpcv1.MethodFeedLeaseRelease {
				snap.ReleasesAfterHotSwap++
			}
		}
	}
	for fid, rec := range t.daemon.feeds {
		snap.DaemonStates[fid] = rec.state
		owners := make([]string, 0, len(rec.leases))
		for k := range rec.leases {
			parts := strings.Split(k, "|")
			if len(parts) == 3 {
				owners = append(owners, parts[2])
			} else {
				owners = append(owners, k)
			}
		}
		slices.Sort(owners)
		snap.DaemonLeases[fid] = owners
	}
	t.daemon.mu.Unlock()
	snap.AllClientIDsValid = allValid
	return snap, nil
}

func (t *desktopFeedLeasesTarget) Close() error {
	if !t.closed.CompareAndSwap(false, true) {
		return nil
	}
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	uiThreadMu.Unlock()
	if t.shell != nil {
		_ = t.shell.Close()
	}
	if t.daemon != nil {
		t.daemon.Close()
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
