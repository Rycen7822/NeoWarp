package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func init() {
	registerTarget("ipc_reverse_events", openIPCReverseEventsTarget)
	registerTarget("ipc_ui_wake", openIPCUIWakeTarget)
}

type revIPCClientSlot struct {
	mu             sync.Mutex
	cid            int
	cli            *ipc.Client
	serveDone      chan error
	alive          bool
	slowMode       bool
	gateCh         chan struct{}
	gateBlocked    bool
	events         []ipc.EventEnvelope
	subTopics      map[string]bool
	wildEverSubbed bool
	wildStartSeq   uint64
	wildContiguous bool
	hangStarted    chan struct{}
	hangCancelled  chan struct{}
}

type ipcReverseEventsTarget struct {
	bug              string
	srv              *ipc.Server
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	slots            [4]*revIPCClientSlot
	slotMu           [4]sync.Mutex
	staleReleases    []func()
	srvHangStarted   chan struct{}
	srvHangCancelled chan struct{}
	disconnectCount  atomic.Int64
}

type ipcReverseEventsAct struct {
	Op       string `json:"op"`
	CID      int    `json:"cid,omitempty"`
	Slow     bool   `json:"slow,omitempty"`
	HostID   string `json:"hostId,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Size     int    `json:"size,omitempty"`
	Topic    string `json:"topic,omitempty"`
	Burst    int    `json:"burst,omitempty"`
	Oversize bool   `json:"oversize,omitempty"`
}

type ipcReverseEventsReply struct {
	OK              bool     `json:"ok"`
	Error           string   `json:"error,omitempty"`
	ErrKind         string   `json:"errKind,omitempty"`
	EchoLen         int      `json:"echoLen,omitempty"`
	HashMatch       bool     `json:"hashMatch,omitempty"`
	RemoteCancelled bool     `json:"remoteCancelled,omitempty"`
	Seqs            []uint64 `json:"seqs,omitempty"`
	Removed         bool     `json:"removed,omitempty"`
	SlowEvicted     bool     `json:"slowEvicted,omitempty"`
	DesktopBefore   string   `json:"desktopBefore,omitempty"`
	DesktopAfter    string   `json:"desktopAfter,omitempty"`
}

type revIPCSlotSnap struct {
	CID              int      `json:"cid"`
	Alive            bool     `json:"alive"`
	SlowBlocked      bool     `json:"slowBlocked"`
	EventCount       int      `json:"eventCount"`
	NonMonotonic     bool     `json:"nonMonotonic"`
	DuplicateSeq     bool     `json:"duplicateSeq"`
	WildMidstreamGap bool     `json:"wildMidstreamGap"`
	Topics           []string `json:"topics"`
	LastSeq          uint64   `json:"lastSeq"`
}

type ipcReverseEventsSnap struct {
	Attached          int              `json:"attached"`
	HasDesktop        bool             `json:"hasDesktop"`
	DesktopHostID     string           `json:"desktopHostId"`
	EventSeq          uint64           `json:"eventSeq"`
	DisconnectCount   int64            `json:"disconnectCount"`
	StaleReleaseCount int              `json:"staleReleaseCount"`
	Slots             []revIPCSlotSnap `json:"slots"`
}

func openIPCReverseEventsTarget(_ context.Context, req openRequest) (targetInstance, error) {
	ctx, cancel := context.WithCancel(context.Background())
	t := &ipcReverseEventsTarget{
		bug:              req.Bug,
		ctx:              ctx,
		cancel:           cancel,
		srvHangStarted:   make(chan struct{}, 16),
		srvHangCancelled: make(chan struct{}, 16),
	}
	t.srv = ipc.NewServer(ipc.ServerConfig{
		ServerName:         "tear-reverse-ipc",
		MaxMessageBytes:    256 << 10,
		MaxConcurrentCalls: 16,
		DefaultCallTimeout: 3 * time.Second,
		NotifyQueueSize:    4,
		WriteTimeout:       500 * time.Millisecond,
		OnDisconnect: func(_ *ipc.Conn) {
			t.disconnectCount.Add(1)
		},
	})

	t.srv.Register("desktop.register", func(hctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID string   `json:"host_id"`
			Caps   []string `json:"caps"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		rel, err := t.srv.RegisterDesktop(hctx, p.HostID, p.Caps)
		if err != nil {
			return nil, err
		}
		t.mu.Lock()
		t.staleReleases = append(t.staleReleases, rel)
		if len(t.staleReleases) > 8 {
			t.staleReleases = t.staleReleases[len(t.staleReleases)-8:]
		}
		t.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	})
	t.srv.Register("desktop.unregister", func(hctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]bool{"removed": t.srv.UnregisterDesktop(hctx)}, nil
	})
	t.srv.Register("event.sub", func(hctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "seq": t.srv.EventSeq()}, t.srv.SubscribeConn(hctx, p.Topic)
	})
	t.srv.Register("event.unsub", func(hctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, t.srv.UnsubscribeConn(hctx, p.Topic)
	})
	t.srv.Register("server.echo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Tag  string `json:"tag"`
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(p.Data))
		return map[string]any{
			"tag":  p.Tag,
			"len":  len(p.Data),
			"hash": hex.EncodeToString(sum[:8]),
		}, nil
	})
	t.srv.Register("server.hang", func(hctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case t.srvHangStarted <- struct{}{}:
		default:
		}
		<-hctx.Done()
		select {
		case t.srvHangCancelled <- struct{}{}:
		default:
		}
		return nil, hctx.Err()
	})
	return t, nil
}

func (t *ipcReverseEventsTarget) connectSlot(cid int, slow bool) {
	t.slotMu[cid].Lock()
	defer t.slotMu[cid].Unlock()
	t.disconnectSlotLocked(cid)

	sConn, cConn := newIPCPipePair()
	slot := &revIPCClientSlot{
		cid:           cid,
		serveDone:     make(chan error, 1),
		alive:         true,
		slowMode:      slow,
		subTopics:     make(map[string]bool),
		hangStarted:   make(chan struct{}, 8),
		hangCancelled: make(chan struct{}, 8),
	}
	if slow {
		slot.gateCh = make(chan struct{})
		slot.gateBlocked = true
	}

	var cli *ipc.Client
	cli = ipc.NewClient(cConn, ipc.ClientConfig{
		MaxMessageBytes: 256 << 10,
		OnNotification: func(method string, raw json.RawMessage) {
			if method != rpcv1.MethodEventNotify {
				return
			}
			var env ipc.EventEnvelope
			if json.Unmarshal(raw, &env) != nil {
				return
			}
			slot.mu.Lock()
			slot.events = append(slot.events, env)
			if t.bug == "ipc_dup_event_seq" && len(slot.events) == 2 {
				slot.events = append(slot.events, env)
			}
			blocked := slot.gateBlocked
			gate := slot.gateCh
			slot.mu.Unlock()
			if blocked && gate != nil {
				select {
				case <-gate:
				case <-t.ctx.Done():
				}
			}
		},
		OnRequest: func(reqCtx context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case "desktop.echo":
				var p struct {
					Tag  string `json:"tag"`
					Data string `json:"data"`
				}
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				sum := sha256.Sum256([]byte(p.Data))
				return map[string]any{
					"tag":  p.Tag,
					"len":  len(p.Data),
					"hash": hex.EncodeToString(sum[:8]),
				}, nil
			case "desktop.bounce":
				var p struct {
					Data string `json:"data"`
				}
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				var out struct {
					Len  int    `json:"len"`
					Hash string `json:"hash"`
				}
				if err := cli.Call(reqCtx, "server.echo", map[string]any{"tag": "bounce", "data": p.Data}, &out); err != nil {
					return nil, err
				}
				return out, nil
			case "desktop.error":
				return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "desktop-rejected"}
			case "desktop.hang":
				select {
				case slot.hangStarted <- struct{}{}:
				default:
				}
				<-reqCtx.Done()
				select {
				case slot.hangCancelled <- struct{}{}:
				default:
				}
				return nil, reqCtx.Err()
			default:
				return nil, &rpcv1.Error{Code: rpcv1.CodeMethodNotFound, Message: method}
			}
		},
	})
	slot.cli = cli

	go func() {
		slot.serveDone <- t.srv.ServeConn(t.ctx, sConn)
		slot.mu.Lock()
		slot.alive = false
		slot.mu.Unlock()
	}()

	t.mu.Lock()
	t.slots[cid] = slot
	t.mu.Unlock()

	cctx, ccancel := context.WithTimeout(t.ctx, time.Second)
	defer ccancel()
	_, _ = cli.Hello(cctx, fmt.Sprintf("c%d", cid), "1.0")
}

func (t *ipcReverseEventsTarget) disconnectSlot(cid int) {
	t.slotMu[cid].Lock()
	defer t.slotMu[cid].Unlock()
	t.disconnectSlotLocked(cid)
}

func (t *ipcReverseEventsTarget) disconnectSlotLocked(cid int) {
	t.mu.Lock()
	slot := t.slots[cid]
	t.slots[cid] = nil
	t.mu.Unlock()
	if slot == nil {
		return
	}
	slot.mu.Lock()
	if slot.gateBlocked && slot.gateCh != nil {
		close(slot.gateCh)
		slot.gateBlocked = false
	}
	slot.mu.Unlock()
	if slot.cli != nil {
		_ = slot.cli.Close()
		slot.cli.Wait()
	}
	select {
	case <-slot.serveDone:
	case <-time.After(2 * time.Second):
	}
}

func (t *ipcReverseEventsTarget) getSlot(cid int) *revIPCClientSlot {
	if cid < 0 || cid >= len(t.slots) {
		return nil
	}
	t.mu.Lock()
	s := t.slots[cid]
	t.mu.Unlock()
	return s
}

func classifyRevIPCError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ipc.ErrNoDesktopRegistered) {
		return "no_desktop"
	}
	if errors.Is(err, ipc.ErrClientClosed) {
		return "client_closed"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "cancelled"
	}
	if errors.Is(err, rpcv1.ErrMessageTooLarge) {
		return "too_large"
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return fmt.Sprintf("rpc_%d", rpcErr.Code)
	}
	return "other"
}

func makeRevIPCPayload(tag string, size int) (string, string) {
	if size < 0 {
		size = 0
	}
	var b strings.Builder
	b.Grow(size)
	for b.Len() < size {
		b.WriteString(tag)
		b.WriteByte(':')
	}
	data := b.String()[:size]
	sum := sha256.Sum256([]byte(data))
	return data, hex.EncodeToString(sum[:8])
}

func (t *ipcReverseEventsTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a ipcReverseEventsAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "connect":
		t.connectSlot(a.CID, a.Slow)
		return ipcReverseEventsReply{OK: true}, nil

	case "disconnect":
		t.disconnectSlot(a.CID)
		return ipcReverseEventsReply{OK: true}, nil

	case "register_desktop":
		slot := t.getSlot(a.CID)
		if slot == nil || slot.cli == nil || slot.cli.Closed() {
			return ipcReverseEventsReply{OK: false, ErrKind: "not_connected"}, nil
		}
		cctx, ccancel := context.WithTimeout(t.ctx, time.Second)
		defer ccancel()
		err := slot.cli.Call(cctx, "desktop.register", map[string]any{
			"host_id": a.HostID,
			"caps":    []string{"ui.toast", "term.split"},
		}, nil)
		if err != nil {
			return ipcReverseEventsReply{OK: false, Error: err.Error(), ErrKind: classifyRevIPCError(err)}, nil
		}
		return ipcReverseEventsReply{OK: true}, nil

	case "unregister_desktop":
		slot := t.getSlot(a.CID)
		if slot == nil || slot.cli == nil || slot.cli.Closed() {
			return ipcReverseEventsReply{OK: false, ErrKind: "not_connected"}, nil
		}
		cctx, ccancel := context.WithTimeout(t.ctx, time.Second)
		defer ccancel()
		var out struct {
			Removed bool `json:"removed"`
		}
		err := slot.cli.Call(cctx, "desktop.unregister", nil, &out)
		if err != nil {
			return ipcReverseEventsReply{OK: false, Error: err.Error(), ErrKind: classifyRevIPCError(err)}, nil
		}
		return ipcReverseEventsReply{OK: true, Removed: out.Removed}, nil

	case "release_stale_desktop":
		infoBefore, _ := t.srv.DesktopInfo()
		t.mu.Lock()
		var fn func()
		if len(t.staleReleases) > 1 {
			fn = t.staleReleases[0]
			t.staleReleases = t.staleReleases[1:]
		}
		t.mu.Unlock()
		if fn != nil {
			fn()
		}
		infoAfter, _ := t.srv.DesktopInfo()
		return ipcReverseEventsReply{
			OK:            true,
			DesktopBefore: infoBefore.HostID,
			DesktopAfter:  infoAfter.HostID,
		}, nil

	case "call_desktop":
		switch a.Mode {
		case "echo", "bounce":
			data, wantHash := makeRevIPCPayload(fmt.Sprintf("d%d", a.Size), a.Size)
			method := "desktop.echo"
			if a.Mode == "bounce" {
				method = "desktop.bounce"
			}
			cctx, ccancel := context.WithTimeout(t.ctx, 2*time.Second)
			defer ccancel()
			var out struct {
				Len  int    `json:"len"`
				Hash string `json:"hash"`
			}
			err := t.srv.CallDesktop(cctx, method, map[string]any{"tag": a.Mode, "data": data}, &out)
			if err != nil {
				return ipcReverseEventsReply{OK: false, Error: err.Error(), ErrKind: classifyRevIPCError(err)}, nil
			}
			return ipcReverseEventsReply{
				OK:        true,
				EchoLen:   out.Len,
				HashMatch: out.Hash == wantHash && out.Len == a.Size,
			}, nil

		case "error":
			cctx, ccancel := context.WithTimeout(t.ctx, time.Second)
			defer ccancel()
			err := t.srv.CallDesktop(cctx, "desktop.error", nil, nil)
			return ipcReverseEventsReply{
				OK:      err == nil,
				Error:   fmt.Sprintf("%v", err),
				ErrKind: classifyRevIPCError(err),
			}, nil

		case "cancel":
			if !t.srv.HasDesktop() {
				return ipcReverseEventsReply{OK: false, ErrKind: "no_desktop"}, nil
			}
			for i := 0; i < 4; i++ {
				if sl := t.getSlot(i); sl != nil {
					for len(sl.hangStarted) > 0 {
						<-sl.hangStarted
					}
					for len(sl.hangCancelled) > 0 {
						<-sl.hangCancelled
					}
				}
			}
			cctx, ccancel := context.WithCancel(t.ctx)
			errCh := make(chan error, 1)
			go func() {
				errCh <- t.srv.CallDesktop(cctx, "desktop.hang", nil, nil)
			}()
			var activeSlot *revIPCClientSlot
			deadline := time.After(400 * time.Millisecond)
		waitStart:
			for {
				for i := 0; i < 4; i++ {
					if sl := t.getSlot(i); sl != nil {
						select {
						case <-sl.hangStarted:
							activeSlot = sl
							break waitStart
						default:
						}
					}
				}
				select {
				case err := <-errCh:
					ccancel()
					return ipcReverseEventsReply{OK: false, Error: fmt.Sprintf("%v", err), ErrKind: classifyRevIPCError(err)}, nil
				case <-deadline:
					break waitStart
				case <-time.After(2 * time.Millisecond):
				}
			}
			ccancel()
			callErr := <-errCh
			remoteCancelled := false
			if activeSlot != nil {
				select {
				case <-activeSlot.hangCancelled:
					remoteCancelled = true
				case <-time.After(time.Second):
				}
			}
			return ipcReverseEventsReply{
				OK:              errors.Is(callErr, context.Canceled),
				ErrKind:         classifyRevIPCError(callErr),
				RemoteCancelled: remoteCancelled,
			}, nil
		}

	case "client_call":
		slot := t.getSlot(a.CID)
		if slot == nil || slot.cli == nil || slot.cli.Closed() {
			return ipcReverseEventsReply{OK: false, ErrKind: "not_connected"}, nil
		}
		switch a.Mode {
		case "echo":
			data, wantHash := makeRevIPCPayload(fmt.Sprintf("c%d", a.CID), a.Size)
			cctx, ccancel := context.WithTimeout(t.ctx, 2*time.Second)
			defer ccancel()
			var out struct {
				Len  int    `json:"len"`
				Hash string `json:"hash"`
			}
			err := slot.cli.Call(cctx, "server.echo", map[string]any{"tag": "cli", "data": data}, &out)
			if err != nil {
				return ipcReverseEventsReply{OK: false, Error: err.Error(), ErrKind: classifyRevIPCError(err)}, nil
			}
			return ipcReverseEventsReply{
				OK:        true,
				EchoLen:   out.Len,
				HashMatch: out.Hash == wantHash && out.Len == a.Size,
			}, nil

		case "cancel":
			for len(t.srvHangStarted) > 0 {
				<-t.srvHangStarted
			}
			for len(t.srvHangCancelled) > 0 {
				<-t.srvHangCancelled
			}
			cctx, ccancel := context.WithCancel(t.ctx)
			errCh := make(chan error, 1)
			go func() {
				errCh <- slot.cli.Call(cctx, "server.hang", nil, nil)
			}()
			started := false
			select {
			case <-t.srvHangStarted:
				started = true
			case err := <-errCh:
				ccancel()
				return ipcReverseEventsReply{OK: false, Error: fmt.Sprintf("%v", err), ErrKind: classifyRevIPCError(err)}, nil
			case <-time.After(400 * time.Millisecond):
			}
			ccancel()
			callErr := <-errCh
			remoteCancelled := false
			if started {
				select {
				case <-t.srvHangCancelled:
					remoteCancelled = true
				case <-time.After(time.Second):
				}
			}
			return ipcReverseEventsReply{
				OK:              errors.Is(callErr, context.Canceled),
				ErrKind:         classifyRevIPCError(callErr),
				RemoteCancelled: remoteCancelled,
			}, nil
		}

	case "subscribe":
		slot := t.getSlot(a.CID)
		if slot == nil || slot.cli == nil || slot.cli.Closed() {
			return ipcReverseEventsReply{OK: false, ErrKind: "not_connected"}, nil
		}
		cctx, ccancel := context.WithTimeout(t.ctx, time.Second)
		defer ccancel()
		var out struct {
			Seq uint64 `json:"seq"`
		}
		err := slot.cli.Call(cctx, "event.sub", map[string]string{"topic": a.Topic}, &out)
		if err != nil {
			return ipcReverseEventsReply{OK: false, Error: err.Error(), ErrKind: classifyRevIPCError(err)}, nil
		}
		slot.mu.Lock()
		slot.subTopics[a.Topic] = true
		if a.Topic == ipc.EventTopicAll && !slot.wildEverSubbed {
			slot.wildEverSubbed = true
			slot.wildStartSeq = out.Seq
			slot.wildContiguous = true
		}
		slot.mu.Unlock()
		return ipcReverseEventsReply{OK: true}, nil

	case "unsubscribe":
		slot := t.getSlot(a.CID)
		if slot == nil || slot.cli == nil || slot.cli.Closed() {
			return ipcReverseEventsReply{OK: false, ErrKind: "not_connected"}, nil
		}
		cctx, ccancel := context.WithTimeout(t.ctx, time.Second)
		defer ccancel()
		err := slot.cli.Call(cctx, "event.unsub", map[string]string{"topic": a.Topic}, nil)
		if err != nil {
			return ipcReverseEventsReply{OK: false, Error: err.Error(), ErrKind: classifyRevIPCError(err)}, nil
		}
		slot.mu.Lock()
		delete(slot.subTopics, a.Topic)
		if a.Topic == ipc.EventTopicAll {
			slot.wildContiguous = false
		}
		slot.mu.Unlock()
		return ipcReverseEventsReply{OK: true}, nil

	case "publish_event":
		if a.Oversize {
			_, err := t.srv.PublishEvent(a.Topic, "huge", map[string]string{
				"blob": strings.Repeat("x", (256<<10)+128),
			})
			return ipcReverseEventsReply{
				OK:      err == nil,
				ErrKind: classifyRevIPCError(err),
			}, nil
		}
		burst := a.Burst
		if burst <= 0 {
			burst = 1
		}
		seqs := make([]uint64, 0, burst)
		for i := 0; i < burst; i++ {
			seq, err := t.srv.PublishEvent(a.Topic, "evt", map[string]int{"i": i})
			if err != nil {
				return ipcReverseEventsReply{OK: false, Error: err.Error(), ErrKind: classifyRevIPCError(err), Seqs: seqs}, nil
			}
			seqs = append(seqs, seq)
		}
		time.Sleep(4 * time.Millisecond)
		slowEvicted := false
		if sl := t.getSlot(3); sl != nil && sl.slowMode {
			select {
			case <-sl.cli.Done():
				slowEvicted = true
			default:
			}
		}
		return ipcReverseEventsReply{OK: true, Seqs: seqs, SlowEvicted: slowEvicted}, nil

	case "unblock_slow":
		slot := t.getSlot(a.CID)
		if slot != nil {
			slot.mu.Lock()
			if slot.gateBlocked && slot.gateCh != nil {
				close(slot.gateCh)
				slot.gateBlocked = false
			}
			slot.mu.Unlock()
		}
		return ipcReverseEventsReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown ipc_reverse_events op %q", a.Op)
	}
	return ipcReverseEventsReply{OK: false, Error: "unhandled ipc_reverse_events mode"}, nil
}

func (t *ipcReverseEventsTarget) Observe(_ context.Context) (any, error) {
	time.Sleep(2 * time.Millisecond)
	info, hasDesktop := t.srv.DesktopInfo()
	t.mu.Lock()
	staleCnt := len(t.staleReleases)
	slots := make([]revIPCSlotSnap, 4)
	for i := 0; i < 4; i++ {
		sl := t.slots[i]
		if sl == nil {
			slots[i] = revIPCSlotSnap{CID: i, Topics: []string{}}
			continue
		}
		sl.mu.Lock()
		nonMono := false
		dup := false
		wildGap := false
		var lastSeq uint64
		for idx, ev := range sl.events {
			if idx > 0 {
				if ev.Seq == lastSeq {
					dup = true
				}
				if ev.Seq <= lastSeq {
					nonMono = true
				}
				if sl.wildContiguous && lastSeq > sl.wildStartSeq && ev.Seq > lastSeq+1 {
					wildGap = true
				}
			}
			lastSeq = ev.Seq
		}
		topics := make([]string, 0, len(sl.subTopics))
		for tp := range sl.subTopics {
			topics = append(topics, tp)
		}
		sort.Strings(topics)
		alive := sl.alive && sl.cli != nil && !sl.cli.Closed()
		slots[i] = revIPCSlotSnap{
			CID:              i,
			Alive:            alive,
			SlowBlocked:      sl.gateBlocked,
			EventCount:       len(sl.events),
			NonMonotonic:     nonMono,
			DuplicateSeq:     dup,
			WildMidstreamGap: wildGap,
			Topics:           topics,
			LastSeq:          lastSeq,
		}
		sl.mu.Unlock()
	}
	t.mu.Unlock()

	return ipcReverseEventsSnap{
		Attached:          t.srv.AttachedClients(),
		HasDesktop:        hasDesktop,
		DesktopHostID:     info.HostID,
		EventSeq:          t.srv.EventSeq(),
		DisconnectCount:   t.disconnectCount.Load(),
		StaleReleaseCount: staleCnt,
		Slots:             slots,
	}, nil
}

func (t *ipcReverseEventsTarget) Close() error {
	t.cancel()
	for i := 0; i < 4; i++ {
		t.disconnectSlot(i)
	}
	t.srv.CloseConnections()
	return nil
}

type uiWakeWaiterSlot struct {
	opMu   sync.Mutex
	mu     sync.Mutex
	active bool
	dirIdx int
	nilCb  bool
	cancel context.CancelFunc
	done   chan error
	wakes  atomic.Int64
}

type ipcUIWakeTarget struct {
	bug          string
	dir          string
	ownDir       bool
	dirs         [2]string
	baseGoro     int
	mu           sync.Mutex
	lifecycleGen atomic.Int64
	slots        [4]*uiWakeWaiterSlot
	signalsSent  [2]int64
	wakesTotal   [2]atomic.Int64
	waiterErrors int64
}

type ipcUIWakeAct struct {
	Op          string `json:"op"`
	Slot        int    `json:"slot,omitempty"`
	DirIdx      int    `json:"dirIdx,omitempty"`
	NilCb       bool   `json:"nilCb,omitempty"`
	PreCanceled bool   `json:"preCanceled,omitempty"`
	Burst       int    `json:"burst,omitempty"`
	PathVariant string `json:"pathVariant,omitempty"`
}

type ipcUIWakeReply struct {
	OK                   bool   `json:"ok"`
	Error                string `json:"error,omitempty"`
	ErrKind              string `json:"errKind,omitempty"`
	LifecycleStable      bool   `json:"lifecycleStable,omitempty"`
	WakesBefore          int64  `json:"wakesBefore,omitempty"`
	WakesAfter           int64  `json:"wakesAfter,omitempty"`
	ActiveOnDir          int    `json:"activeOnDir,omitempty"`
	ActiveNonNilDir      int    `json:"activeNonNilDir,omitempty"`
	ActiveOnDirAfter     int    `json:"activeOnDirAfter,omitempty"`
	ActiveNonNilDirAfter int    `json:"activeNonNilDirAfter,omitempty"`
	OtherDirWakesDif     int64  `json:"otherDirWakesDiff,omitempty"`
	ExitedPromptly       bool   `json:"exitedPromptly,omitempty"`
	GoroDelta            int    `json:"goroDelta,omitempty"`
}

type ipcUIWakeSnap struct {
	IsWindows      bool     `json:"isWindows"`
	ActiveWaiters  int      `json:"activeWaiters"`
	ActivePerDir   [2]int   `json:"activePerDir"`
	SignalsPerDir  [2]int64 `json:"signalsPerDir"`
	WakesPerDir    [2]int64 `json:"wakesPerDir"`
	WaiterErrors   int64    `json:"waiterErrors"`
	SlotActiveMask [4]bool  `json:"slotActiveMask"`
	GoroDelta      int      `json:"goroDelta"`
}

func openIPCUIWakeTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	d0 := filepath.Join(dir, "DataDir_Alpha")
	d1 := filepath.Join(dir, "DataDir_Beta")
	if err := os.MkdirAll(d0, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	if err := os.MkdirAll(d1, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t := &ipcUIWakeTarget{
		bug:      req.Bug,
		dir:      dir,
		ownDir:   ownDir,
		dirs:     [2]string{d0, d1},
		baseGoro: runtime.NumGoroutine(),
	}
	for i := range t.slots {
		t.slots[i] = &uiWakeWaiterSlot{}
	}
	return t, nil
}

func (t *ipcUIWakeTarget) stopSlot(idx int) (bool, error) {
	sl := t.slots[idx]
	sl.opMu.Lock()
	defer sl.opMu.Unlock()
	return t.stopSlotLocked(idx)
}

func (t *ipcUIWakeTarget) stopSlotLocked(idx int) (bool, error) {
	sl := t.slots[idx]
	sl.mu.Lock()
	if !sl.active && sl.cancel == nil {
		sl.mu.Unlock()
		return true, nil
	}
	cancel := sl.cancel
	done := sl.done
	sl.active = false
	sl.cancel = nil
	sl.done = nil
	sl.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done == nil {
		return true, nil
	}
	select {
	case err := <-done:
		if err != nil {
			t.mu.Lock()
			t.waiterErrors++
			t.mu.Unlock()
		}
		return true, err
	case <-time.After(2 * time.Second):
		return false, errors.New("waiter did not exit promptly after cancel")
	}
}

func (t *ipcUIWakeTarget) formatDirVariant(dirIdx int, variant string) string {
	d := t.dirs[dirIdx]
	switch variant {
	case "upper":
		if runtime.GOOS == "windows" {
			return strings.ToUpper(d)
		}
		return d + string(os.PathSeparator) + "."
	case "dots":
		return d + string(os.PathSeparator) + "."
	default:
		return d
	}
}

func (t *ipcUIWakeTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a ipcUIWakeAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "start_waiter":
		if a.Slot < 0 || a.Slot >= 4 || (a.DirIdx != 0 && a.DirIdx != 1) {
			return nil, fmt.Errorf("invalid slot/dirIdx")
		}
		if a.PreCanceled {
			cctx, ccancel := context.WithCancel(context.Background())
			ccancel()
			err := ipc.WaitUIWake(cctx, t.dirs[a.DirIdx], func() {
				t.wakesTotal[a.DirIdx].Add(1)
			})
			return ipcUIWakeReply{OK: err == nil, Error: fmt.Sprintf("%v", err), ExitedPromptly: true}, nil
		}
		sl := t.slots[a.Slot]
		sl.opMu.Lock()
		t.lifecycleGen.Add(1)
		exited, err := t.stopSlotLocked(a.Slot)
		if !exited || err != nil {
			sl.opMu.Unlock()
			return ipcUIWakeReply{OK: false, Error: fmt.Sprintf("%v", err), ExitedPromptly: exited}, nil
		}
		wctx, wcancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		dirIdx := a.DirIdx
		var cb func()
		if !a.NilCb {
			cb = func() {
				sl.wakes.Add(1)
				t.wakesTotal[dirIdx].Add(1)
			}
		}
		sl.mu.Lock()
		sl.dirIdx = dirIdx
		sl.nilCb = a.NilCb
		sl.cancel = wcancel
		sl.done = done
		sl.mu.Unlock()

		go func() {
			done <- ipc.WaitUIWake(wctx, t.dirs[dirIdx], cb)
		}()
		time.Sleep(6 * time.Millisecond)
		sl.mu.Lock()
		if sl.cancel != nil {
			sl.active = true
		}
		sl.mu.Unlock()
		t.lifecycleGen.Add(1)
		sl.opMu.Unlock()
		return ipcUIWakeReply{OK: true, ExitedPromptly: true}, nil

	case "cancel_waiter":
		if a.Slot < 0 || a.Slot >= 4 {
			return nil, fmt.Errorf("invalid slot")
		}
		t.lifecycleGen.Add(1)
		exited, err := t.stopSlot(a.Slot)
		t.lifecycleGen.Add(1)
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		return ipcUIWakeReply{OK: exited && err == nil, Error: errStr, ExitedPromptly: exited}, nil

	case "signal":
		if a.DirIdx != 0 && a.DirIdx != 1 {
			return nil, fmt.Errorf("invalid dirIdx")
		}
		genBefore := t.lifecycleGen.Load()
		burst := a.Burst
		if burst <= 0 {
			burst = 1
		}
		otherIdx := 1 - a.DirIdx
		activeOnDir := 0
		activeNonNil := 0
		for i := 0; i < 4; i++ {
			t.slots[i].mu.Lock()
			if t.slots[i].active && t.slots[i].dirIdx == a.DirIdx {
				activeOnDir++
				if !t.slots[i].nilCb {
					activeNonNil++
				}
			}
			t.slots[i].mu.Unlock()
		}
		wakesBefore := t.wakesTotal[a.DirIdx].Load()
		otherBefore := t.wakesTotal[otherIdx].Load()
		targetDir := t.formatDirVariant(a.DirIdx, a.PathVariant)

		if t.bug == "wake_drop_signal" && burst == 1 && activeNonNil > 0 {
			return ipcUIWakeReply{
				OK:                   true,
				LifecycleStable:      true,
				WakesBefore:          wakesBefore,
				WakesAfter:           wakesBefore,
				ActiveOnDir:          activeOnDir,
				ActiveNonNilDir:      activeNonNil,
				ActiveOnDirAfter:     activeOnDir,
				ActiveNonNilDirAfter: activeNonNil,
				OtherDirWakesDif:     0,
			}, nil
		}

		for i := 0; i < burst; i++ {
			if err := ipc.SignalUIWake(targetDir); err != nil {
				return ipcUIWakeReply{OK: false, Error: err.Error()}, nil
			}
			t.mu.Lock()
			t.signalsSent[a.DirIdx]++
			t.mu.Unlock()
		}

		if activeNonNil > 0 && activeOnDir == activeNonNil {
			deadline := time.Now().Add(300 * time.Millisecond)
			for t.wakesTotal[a.DirIdx].Load() == wakesBefore && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
		} else {
			time.Sleep(4 * time.Millisecond)
		}
		time.Sleep(2 * time.Millisecond)
		wakesAfter := t.wakesTotal[a.DirIdx].Load()
		otherAfter := t.wakesTotal[otherIdx].Load()
		activeOnDirAfter := 0
		activeNonNilAfter := 0
		for i := 0; i < 4; i++ {
			t.slots[i].mu.Lock()
			if t.slots[i].active && t.slots[i].dirIdx == a.DirIdx {
				activeOnDirAfter++
				if !t.slots[i].nilCb {
					activeNonNilAfter++
				}
			}
			t.slots[i].mu.Unlock()
		}
		genAfter := t.lifecycleGen.Load()
		return ipcUIWakeReply{
			OK:                   true,
			LifecycleStable:      genBefore == genAfter,
			WakesBefore:          wakesBefore,
			WakesAfter:           wakesAfter,
			ActiveOnDir:          activeOnDir,
			ActiveNonNilDir:      activeNonNil,
			ActiveOnDirAfter:     activeOnDirAfter,
			ActiveNonNilDirAfter: activeNonNilAfter,
			OtherDirWakesDif:     otherAfter - otherBefore,
		}, nil

	case "signal_blank":
		err := ipc.SignalUIWake("   ")
		kind := ""
		if errors.Is(err, ipc.ErrInvalidEndpoint) {
			kind = "invalid_endpoint"
		}
		return ipcUIWakeReply{OK: err == nil, ErrKind: kind}, nil

	case "stop_all_and_check_leaks":
		t.lifecycleGen.Add(1)
		allExited := true
		for i := 0; i < 4; i++ {
			ex, err := t.stopSlot(i)
			if !ex || err != nil {
				allExited = false
			}
		}
		t.lifecycleGen.Add(1)
		if err := ipc.SignalUIWake(t.dirs[0]); err != nil {
			return ipcUIWakeReply{OK: false, Error: "post-close signal d0: " + err.Error()}, nil
		}
		if err := ipc.SignalUIWake(t.dirs[1]); err != nil {
			return ipcUIWakeReply{OK: false, Error: "post-close signal d1: " + err.Error()}, nil
		}
		t.mu.Lock()
		t.signalsSent[0]++
		t.signalsSent[1]++
		t.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		delta := runtime.NumGoroutine() - t.baseGoro
		return ipcUIWakeReply{
			OK:             allExited,
			ExitedPromptly: allExited,
			GoroDelta:      delta,
		}, nil

	default:
		return nil, fmt.Errorf("unknown ipc_ui_wake op %q", a.Op)
	}
}

func (t *ipcUIWakeTarget) Observe(_ context.Context) (any, error) {
	snap := ipcUIWakeSnap{IsWindows: runtime.GOOS == "windows"}
	for i := 0; i < 4; i++ {
		t.slots[i].mu.Lock()
		if t.slots[i].active {
			snap.ActiveWaiters++
			snap.ActivePerDir[t.slots[i].dirIdx]++
			snap.SlotActiveMask[i] = true
		}
		t.slots[i].mu.Unlock()
	}
	t.mu.Lock()
	snap.SignalsPerDir = t.signalsSent
	snap.WaiterErrors = t.waiterErrors
	t.mu.Unlock()
	snap.WakesPerDir = [2]int64{t.wakesTotal[0].Load(), t.wakesTotal[1].Load()}
	if snap.ActiveWaiters == 0 {
		time.Sleep(4 * time.Millisecond)
	}
	snap.GoroDelta = runtime.NumGoroutine() - t.baseGoro
	return snap, nil
}

func (t *ipcUIWakeTarget) Close() error {
	for i := 0; i < 4; i++ {
		_, _ = t.stopSlot(i)
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
