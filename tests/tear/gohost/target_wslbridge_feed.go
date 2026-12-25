package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/runtime/wslbridge"
)

func init() {
	registerTarget("wslbridge_feed", openWSLBridgeFeedTarget)
}

const wslFeedFrameLimit = 4096

type wslFeedAct struct {
	Op     string `json:"op"`
	Mode   string `json:"mode,omitempty"`
	FeedID string `json:"feedId,omitempty"`
}

type wslFeedReply struct {
	OK                 bool   `json:"ok"`
	Panicked           bool   `json:"panicked,omitempty"`
	Panic              string `json:"panic,omitempty"`
	Error              string `json:"error,omitempty"`
	Detail             string `json:"detail,omitempty"`
	Deadlocked         bool   `json:"deadlocked,omitempty"`
	OutOfOrder         bool   `json:"outOfOrder,omitempty"`
	ConcurrentPushRace bool   `json:"concurrentPushRace,omitempty"`
	SideEffectExecuted bool   `json:"sideEffectExecuted,omitempty"`
	CleanEOFOnTrunc    bool   `json:"cleanEofOnTrunc,omitempty"`
	TypeMismatchAccept bool   `json:"typeMismatchAccept,omitempty"`
	ServeErr           string `json:"serveErr,omitempty"`
	Desynced           bool   `json:"desynced,omitempty"`
	MissingPushes      int    `json:"missingPushes,omitempty"`
}

type wslFeedSnap struct {
	Alive                bool  `json:"alive"`
	CtrlOK               int64 `json:"ctrlOk"`
	PushSent             int64 `json:"pushSent"`
	PushReceived         int64 `json:"pushReceived"`
	PushOutOfOrder       int64 `json:"pushOutOfOrder"`
	PushConcurrentActive int64 `json:"pushConcurrentActive"`
	RPCMismatch          int64 `json:"rpcMismatch"`
	CtrlMismatch         int64 `json:"ctrlMismatch"`
	OnCloseCount         int64 `json:"onCloseCount"`
	Deadlocks            int64 `json:"deadlocks"`
}

type wslFeedMemAddr string

func (a wslFeedMemAddr) Network() string { return "mem" }
func (a wslFeedMemAddr) String() string  { return string(a) }

type wslFeedMemListener struct {
	addr   wslFeedMemAddr
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newWSLFeedMemListener(name string) *wslFeedMemListener {
	return &wslFeedMemListener{
		addr:   wslFeedMemAddr(name),
		ch:     make(chan net.Conn, 32),
		closed: make(chan struct{}),
	}
}

func (l *wslFeedMemListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *wslFeedMemListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *wslFeedMemListener) Addr() net.Addr { return l.addr }

func (l *wslFeedMemListener) Dial(ctx context.Context) (net.Conn, error) {
	c1, c2 := net.Pipe()
	select {
	case l.ch <- c2:
		return c1, nil
	case <-l.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

type wslFeedFragWriter struct {
	wc    io.WriteCloser
	chunk int
}

func (f *wslFeedFragWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := f.chunk
		if n > len(p) {
			n = len(p)
		}
		written, err := f.wc.Write(p[:n])
		total += written
		if err != nil {
			return total, err
		}
		p = p[written:]
	}
	return total, nil
}

func (f *wslFeedFragWriter) Close() error { return f.wc.Close() }

type wslFeedFragReader struct {
	r     io.Reader
	chunk int
}

func (f *wslFeedFragReader) Read(p []byte) (int, error) {
	if len(p) > f.chunk {
		p = p[:f.chunk]
	}
	return f.r.Read(p)
}

type wslFeedPartialFailWriter struct {
	mu       sync.Mutex
	dst      io.Writer
	failOnce bool
	limit    int
	written  int
}

func (w *wslFeedPartialFailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failOnce {
		rem := w.limit - w.written
		if rem <= 0 {
			w.failOnce = false
			return 0, io.ErrShortWrite
		}
		if len(p) > rem {
			n, _ := w.dst.Write(p[:rem])
			w.written += n
			w.failOnce = false
			return n, io.ErrShortWrite
		}
		n, err := w.dst.Write(p)
		w.written += n
		if w.written >= w.limit {
			w.failOnce = false
			return n, io.ErrShortWrite
		}
		return n, err
	}
	return w.dst.Write(p)
}

type wslFeedTarget struct {
	mu           sync.Mutex
	reopenMu     sync.Mutex
	host         *wslbridge.HostBridge
	guest        *wslbridge.GuestBridge
	rpcLn        *wslFeedMemListener
	mcpLn        *wslFeedMemListener
	hostDone     chan error
	guestDone    chan error
	cancel       context.CancelFunc
	alive        bool
	reopenCount  int
	pushMu       sync.Mutex
	pushByFeed   map[string][]uint64
	pushWaiters  map[string]chan struct{}
	pushInFlight atomic.Int32

	reqSeq            atomic.Uint64
	pushSeq           atomic.Uint64
	precanceledHits   atomic.Int64
	ctrlOK            atomic.Int64
	pushSent          atomic.Int64
	pushReceived      atomic.Int64
	pushOutOfOrder    atomic.Int64
	pushConcurrentMax atomic.Int64
	rpcMismatch       atomic.Int64
	ctrlMismatch      atomic.Int64
	onCloseCount      atomic.Int64
	deadlocks         atomic.Int64
}

func openWSLBridgeFeedTarget(_ context.Context, _ openRequest) (targetInstance, error) {
	t := &wslFeedTarget{
		pushByFeed:  make(map[string][]uint64),
		pushWaiters: make(map[string]chan struct{}),
	}
	if err := t.startBridgePair(false); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *wslFeedTarget) startBridgePair(fragmented bool) error {
	ctx, cancel := context.WithCancel(context.Background())
	g2hR, g2hW := io.Pipe()
	h2gR, h2gW := io.Pipe()

	var hostW io.Writer = h2gW
	var guestW io.Writer = g2hW
	if fragmented {
		hostW = &wslFeedFragWriter{wc: h2gW, chunk: 3}
		guestW = &wslFeedFragWriter{wc: g2hW, chunk: 3}
	}

	rpcHandler := func(_ context.Context, payload []byte) ([]byte, error) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"echo": req.Method},
		})
	}

	feedPushHandler := func(p wslbridge.FeedPushPayload) {
		cur := t.pushInFlight.Add(1)
		for {
			prev := t.pushConcurrentMax.Load()
			if int64(cur) <= prev || t.pushConcurrentMax.CompareAndSwap(prev, int64(cur)) {
				break
			}
		}
		runtime.Gosched()
		t.pushMu.Lock()
		list := t.pushByFeed[p.FeedID]
		if len(list) > 0 && p.Seq <= list[len(list)-1] {
			t.pushOutOfOrder.Add(1)
		}
		t.pushByFeed[p.FeedID] = append(list, p.Seq)
		if ch, ok := t.pushWaiters[p.FeedID]; ok {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		t.pushMu.Unlock()
		t.pushReceived.Add(1)
		t.pushInFlight.Add(-1)
	}

	feedCtrlHandler := func(hctx context.Context, req wslbridge.FeedCtrlRequest) (wslbridge.FeedCtrlResponse, error) {
		switch req.Op {
		case "ok":
			return wslbridge.FeedCtrlResponse{
				OK:     true,
				Result: []byte(fmt.Sprintf(`{"feed":"%s","op":"ok"}`, req.FeedID)),
			}, nil
		case "biz_err":
			return wslbridge.FeedCtrlResponse{
				OK:    false,
				Error: "feed_not_found:" + req.FeedID,
			}, nil
		case "handler_err":
			return wslbridge.FeedCtrlResponse{}, errors.New("guest feed handler failed")
		case "exact_echo":
			return wslbridge.FeedCtrlResponse{OK: true, Result: req.Params}, nil
		case "over_max_resp":
			return wslbridge.FeedCtrlResponse{
				OK:     true,
				Result: bytes.Repeat([]byte("R"), wslFeedFrameLimit+64),
			}, nil
		case "slow":
			select {
			case <-time.After(45 * time.Millisecond):
				return wslbridge.FeedCtrlResponse{OK: true, Result: []byte(`{"slow":true}`)}, nil
			case <-hctx.Done():
				return wslbridge.FeedCtrlResponse{}, hctx.Err()
			}
		case "precanceled":
			t.precanceledHits.Add(1)
			return wslbridge.FeedCtrlResponse{OK: true, Result: []byte(`{"executed":true}`)}, nil
		default:
			return wslbridge.FeedCtrlResponse{OK: true}, nil
		}
	}

	host := wslbridge.NewHostBridge(g2hR, hostW, wslbridge.HostConfig{
		RPCHandler:      rpcHandler,
		FeedPushHandler: feedPushHandler,
		MaxFrameSize:    wslFeedFrameLimit,
	})
	rpcLn := newWSLFeedMemListener("feed-rpc")
	mcpLn := newWSLFeedMemListener("feed-mcp")
	guest := wslbridge.NewGuestBridge(h2gR, guestW, wslbridge.GuestConfig{
		RPCListener:     rpcLn,
		MCPListener:     mcpLn,
		ReadyWriter:     io.Discard,
		MaxFrameSize:    wslFeedFrameLimit,
		FeedCtrlHandler: feedCtrlHandler,
		OnClose: func() {
			t.onCloseCount.Add(1)
		},
	})

	hostDone := make(chan error, 1)
	guestDone := make(chan error, 1)
	go func() { hostDone <- host.Serve(ctx) }()
	go func() { guestDone <- guest.Serve(ctx) }()

	select {
	case <-guest.ReadyCh():
	case <-time.After(3 * time.Second):
		cancel()
		_ = guest.Close()
		_ = host.Close()
		return errors.New("guest ready timeout")
	}

	t.mu.Lock()
	t.host = host
	t.guest = guest
	t.rpcLn = rpcLn
	t.mcpLn = mcpLn
	t.hostDone = hostDone
	t.guestDone = guestDone
	t.cancel = cancel
	t.alive = true
	t.mu.Unlock()
	return nil
}

func (t *wslFeedTarget) stopBridgePair() (deadlocked bool, detail string) {
	t.mu.Lock()
	if !t.alive {
		t.mu.Unlock()
		return false, ""
	}
	host := t.host
	guest := t.guest
	cancel := t.cancel
	hostDone := t.hostDone
	guestDone := t.guestDone
	t.alive = false
	t.host = nil
	t.guest = nil
	t.rpcLn = nil
	t.mcpLn = nil
	t.mu.Unlock()

	cancel()
	_ = guest.Close()
	_ = host.Close()

	var errs []string
	timer := time.NewTimer(1500 * time.Millisecond)
	defer timer.Stop()
	for _, item := range []struct {
		name string
		ch   chan error
	}{{"host", hostDone}, {"guest", guestDone}} {
		select {
		case err := <-item.ch:
			if err != nil {
				errs = append(errs, item.name+": "+err.Error())
			}
		case <-timer.C:
			deadlocked = true
			t.deadlocks.Add(1)
			errs = append(errs, item.name+": serve deadlock")
		}
	}
	return deadlocked, strings.Join(errs, "; ")
}

func (t *wslFeedTarget) Close() error {
	t.reopenMu.Lock()
	defer t.reopenMu.Unlock()
	_, _ = t.stopBridgePair()
	return nil
}

func (t *wslFeedTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	alive := t.alive
	t.mu.Unlock()
	return wslFeedSnap{
		Alive:                alive,
		CtrlOK:               t.ctrlOK.Load(),
		PushSent:             t.pushSent.Load(),
		PushReceived:         t.pushReceived.Load(),
		PushOutOfOrder:       t.pushOutOfOrder.Load(),
		PushConcurrentActive: t.pushConcurrentMax.Load(),
		RPCMismatch:          t.rpcMismatch.Load(),
		CtrlMismatch:         t.ctrlMismatch.Load(),
		OnCloseCount:         t.onCloseCount.Load(),
		Deadlocks:            t.deadlocks.Load(),
	}, nil
}

func (t *wslFeedTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a wslFeedAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "feed_ctrl":
		return t.actFeedCtrl(ctx, a.Mode, a.FeedID), nil
	case "push_feed":
		return t.actPushFeed(a.Mode, a.FeedID), nil
	case "mux_other":
		return t.actMuxOther(ctx, a.Mode), nil
	case "bridge_close_reopen":
		return t.actBridgeCloseReopen(), nil
	case "frame_fuzz":
		return t.actFrameFuzz(a.Mode), nil
	case "fault_backpressure":
		return t.actFaultBackpressure(a.Mode), nil
	case "fault_disconnect":
		return t.actFaultDisconnect(a.Mode), nil
	default:
		return nil, fmt.Errorf("unknown wslbridge_feed op %q", a.Op)
	}
}

func (t *wslFeedTarget) actFeedCtrl(ctx context.Context, mode, feedID string) wslFeedReply {
	if feedID == "" {
		feedID = "s:a:mon"
	}
	t.mu.Lock()
	h := t.host
	t.mu.Unlock()
	if h == nil {
		return wslFeedReply{OK: false, Error: "bridge closed"}
	}

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	switch mode {
	case "ok":
		resp, err := h.CallFeedCtrl(callCtx, wslbridge.FeedCtrlRequest{
			Op:     "ok",
			FeedID: feedID,
			Params: []byte(`{"n":1}`),
		})
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		want := fmt.Sprintf(`{"feed":"%s","op":"ok"}`, feedID)
		if !resp.OK || string(resp.Result) != want {
			t.ctrlMismatch.Add(1)
			return wslFeedReply{OK: false, Error: fmt.Sprintf("mismatch got=%+v want=%s", resp, want)}
		}
		t.ctrlOK.Add(1)
		return wslFeedReply{OK: true}

	case "biz_err":
		resp, err := h.CallFeedCtrl(callCtx, wslbridge.FeedCtrlRequest{
			Op:     "biz_err",
			FeedID: feedID,
		})
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		if resp.OK || resp.Error != "feed_not_found:"+feedID {
			t.ctrlMismatch.Add(1)
			return wslFeedReply{OK: false, Error: fmt.Sprintf("unexpected biz_err resp=%+v", resp)}
		}
		return wslFeedReply{OK: true}

	case "handler_err":
		_, err := h.CallFeedCtrl(callCtx, wslbridge.FeedCtrlRequest{
			Op:     "handler_err",
			FeedID: feedID,
		})
		if !errors.Is(err, wslbridge.ErrRemoteError) || !strings.Contains(err.Error(), "guest feed handler failed") {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("expected RemoteError, got %v", err)}
		}
		return wslFeedReply{OK: true}

	case "exact_max":
		rawParams := bytes.Repeat([]byte("A"), 2400)
		req := wslbridge.FeedCtrlRequest{Op: "exact_echo", FeedID: feedID, Params: rawParams}
		encoded, _ := json.Marshal(req)
		if rem := wslFeedFrameLimit - len(encoded); rem > 0 {
			req.FeedID = feedID + strings.Repeat("f", rem)
			encoded, _ = json.Marshal(req)
		}
		if len(encoded) != wslFeedFrameLimit {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("internal test framing len=%d", len(encoded))}
		}
		resp, err := h.CallFeedCtrl(callCtx, req)
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		if !resp.OK || !bytes.Equal(resp.Result, rawParams) {
			t.ctrlMismatch.Add(1)
			return wslFeedReply{OK: false, Error: "exact_max echo mismatch"}
		}
		t.ctrlOK.Add(1)
		return wslFeedReply{OK: true, Detail: fmt.Sprintf("len=%d", len(encoded))}

	case "over_max_req":
		_, err := h.CallFeedCtrl(callCtx, wslbridge.FeedCtrlRequest{
			Op:     "ok",
			FeedID: feedID,
			Params: bytes.Repeat([]byte("X"), wslFeedFrameLimit),
		})
		if !errors.Is(err, wslbridge.ErrFrameTooLarge) {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("expected ErrFrameTooLarge, got %v", err)}
		}
		return wslFeedReply{OK: true}

	case "over_max_resp":
		tctx, tcancel := context.WithTimeout(ctx, 400*time.Millisecond)
		defer tcancel()
		_, err := h.CallFeedCtrl(tctx, wslbridge.FeedCtrlRequest{
			Op:     "over_max_resp",
			FeedID: feedID,
		})
		if errors.Is(err, context.DeadlineExceeded) {
			t.deadlocks.Add(1)
			return wslFeedReply{OK: false, Deadlocked: true, Error: "hung waiting for oversize FeedCtrlResp"}
		}
		if !errors.Is(err, wslbridge.ErrRemoteError) {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("expected ErrRemoteError, got %v", err)}
		}
		return wslFeedReply{OK: true}

	case "slow_timeout":
		tctx, tcancel := context.WithTimeout(ctx, 12*time.Millisecond)
		defer tcancel()
		_, err := h.CallFeedCtrl(tctx, wslbridge.FeedCtrlRequest{
			Op:     "slow",
			FeedID: feedID,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("expected DeadlineExceeded, got %v", err)}
		}
		time.Sleep(55 * time.Millisecond)
		if err := h.Ping(callCtx); err != nil {
			return wslFeedReply{OK: false, Error: "post-late-resp ping failed: " + err.Error()}
		}
		return wslFeedReply{OK: true}

	case "precanceled_ctx":
		before := t.precanceledHits.Load()
		cctx, ccancel := context.WithCancel(ctx)
		ccancel()
		_, err := h.CallFeedCtrl(cctx, wslbridge.FeedCtrlRequest{
			Op:     "precanceled",
			FeedID: feedID,
		})
		_ = h.Ping(callCtx)
		after := t.precanceledHits.Load()
		executed := after > before
		return wslFeedReply{
			OK:                 errors.Is(err, context.Canceled) && !executed,
			SideEffectExecuted: executed,
			Error:              fmt.Sprintf("err=%v executed=%v", err, executed),
		}

	default:
		return wslFeedReply{OK: false, Error: "unknown feed_ctrl mode: " + mode}
	}
}

func (t *wslFeedTarget) waitPushCount(feedID string, want int, timeout time.Duration) []uint64 {
	t.pushMu.Lock()
	ch, ok := t.pushWaiters[feedID]
	if !ok {
		ch = make(chan struct{}, 1)
		t.pushWaiters[feedID] = ch
	}
	t.pushMu.Unlock()

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		t.pushMu.Lock()
		got := append([]uint64(nil), t.pushByFeed[feedID]...)
		t.pushMu.Unlock()
		if len(got) >= want {
			return got
		}
		select {
		case <-ch:
		case <-deadline.C:
			t.pushMu.Lock()
			got = append([]uint64(nil), t.pushByFeed[feedID]...)
			t.pushMu.Unlock()
			return got
		}
	}
}

func (t *wslFeedTarget) actPushFeed(mode, feedID string) wslFeedReply {
	if feedID == "" {
		feedID = "s:a:mon"
	}
	t.mu.Lock()
	g := t.guest
	t.mu.Unlock()
	if g == nil {
		return wslFeedReply{OK: false, Error: "bridge closed"}
	}

	switch mode {
	case "single", "zero_data":
		uniqueFeed := fmt.Sprintf("%s:single:%d", feedID, t.reqSeq.Add(1))
		seq := t.pushSeq.Add(1)
		var data []byte
		if mode == "single" {
			data = []byte(`{"loss":0.125}`)
		}
		t.pushSent.Add(1)
		if err := g.PushFeed(wslbridge.FeedPushPayload{FeedID: uniqueFeed, Seq: seq, Data: data}); err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		got := t.waitPushCount(uniqueFeed, 1, 1*time.Second)
		if len(got) != 1 || got[0] != seq {
			return wslFeedReply{OK: false, MissingPushes: 1 - len(got), Error: fmt.Sprintf("push mismatch got=%v want=[%d]", got, seq)}
		}
		return wslFeedReply{OK: true}

	case "burst_ordered":
		uniqueFeed := fmt.Sprintf("%s:burst:%d", feedID, t.reqSeq.Add(1))
		const count = 24
		for i := uint64(1); i <= count; i++ {
			t.pushSent.Add(1)
			if err := g.PushFeed(wslbridge.FeedPushPayload{
				FeedID: uniqueFeed,
				Seq:    i,
				Data:   []byte(fmt.Sprintf(`{"i":%d}`, i)),
			}); err != nil {
				return wslFeedReply{OK: false, Error: err.Error()}
			}
		}
		got := t.waitPushCount(uniqueFeed, count, 1500*time.Millisecond)
		if len(got) != count {
			return wslFeedReply{OK: false, MissingPushes: count - len(got), Error: fmt.Sprintf("missing pushes got=%d want=%d", len(got), count)}
		}
		outOfOrder := false
		for i := 1; i < len(got); i++ {
			if got[i] <= got[i-1] {
				outOfOrder = true
				break
			}
		}
		return wslFeedReply{
			OK:                 !outOfOrder,
			OutOfOrder:         outOfOrder,
			ConcurrentPushRace: t.pushConcurrentMax.Load() > 1,
			Detail:             fmt.Sprintf("maxConcurrent=%d", t.pushConcurrentMax.Load()),
		}

	case "exact_max":
		uniqueFeed := fmt.Sprintf("%s:exact:%d", feedID, t.reqSeq.Add(1))
		seq := t.pushSeq.Add(1)
		p := wslbridge.FeedPushPayload{
			FeedID: uniqueFeed,
			Seq:    seq,
			Data:   bytes.Repeat([]byte("P"), 2400),
		}
		encoded, _ := json.Marshal(p)
		if rem := wslFeedFrameLimit - len(encoded); rem > 0 {
			p.FeedID = uniqueFeed + strings.Repeat("q", rem)
			encoded, _ = json.Marshal(p)
		}
		if len(encoded) != wslFeedFrameLimit {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("internal push len=%d", len(encoded))}
		}
		t.pushSent.Add(1)
		if err := g.PushFeed(p); err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		got := t.waitPushCount(p.FeedID, 1, 1*time.Second)
		if len(got) != 1 || got[0] != seq {
			return wslFeedReply{OK: false, MissingPushes: 1 - len(got), Error: "exact_max push lost"}
		}
		return wslFeedReply{OK: true}

	case "over_max":
		err := g.PushFeed(wslbridge.FeedPushPayload{
			FeedID: feedID,
			Seq:    1,
			Data:   bytes.Repeat([]byte("Z"), wslFeedFrameLimit),
		})
		if !errors.Is(err, wslbridge.ErrFrameTooLarge) {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("expected ErrFrameTooLarge, got %v", err)}
		}
		return wslFeedReply{OK: true}

	default:
		return wslFeedReply{OK: false, Error: "unknown push_feed mode: " + mode}
	}
}

func (t *wslFeedTarget) actMuxOther(ctx context.Context, mode string) wslFeedReply {
	t.mu.Lock()
	h := t.host
	ln := t.rpcLn
	t.mu.Unlock()
	if h == nil || ln == nil {
		return wslFeedReply{OK: false, Error: "bridge closed"}
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	switch mode {
	case "ping":
		if err := h.Ping(cctx); err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		return wslFeedReply{OK: true}
	case "rpc_small":
		conn, err := ln.Dial(cctx)
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		defer conn.Close()
		id := int64(t.reqSeq.Add(1))
		method := fmt.Sprintf("m.%d", id)
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q}`, id, method)
		resp, err := wslbridge.CallRPCConn(cctx, conn, []byte(req))
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		var dec struct {
			ID     int64             `json:"id"`
			Result map[string]string `json:"result"`
		}
		if err := json.Unmarshal(resp, &dec); err != nil || dec.ID != id || dec.Result["echo"] != method {
			t.rpcMismatch.Add(1)
			return wslFeedReply{OK: false, Error: "rpc mismatch"}
		}
		return wslFeedReply{OK: true}
	default:
		return wslFeedReply{OK: false, Error: "unknown mux_other mode: " + mode}
	}
}

func (t *wslFeedTarget) actBridgeCloseReopen() wslFeedReply {
	t.reopenMu.Lock()
	defer t.reopenMu.Unlock()
	beforeClose := t.onCloseCount.Load()
	deadlocked, detail := t.stopBridgePair()
	afterClose := t.onCloseCount.Load()
	t.reopenCount++
	frag := t.reopenCount%2 == 1
	if err := t.startBridgePair(frag); err != nil {
		return wslFeedReply{OK: false, Deadlocked: deadlocked, Error: err.Error()}
	}
	if afterClose <= beforeClose {
		return wslFeedReply{OK: false, Deadlocked: deadlocked, Error: "guest OnClose not invoked"}
	}
	return wslFeedReply{OK: !deadlocked && detail == "", Deadlocked: deadlocked, Detail: detail}
}

func wslFeedMakeHeader(version uint8, ftype uint8, streamID uint64, payloadLen uint32) []byte {
	hdr := make([]byte, 14)
	hdr[0] = version
	hdr[1] = ftype
	binary.BigEndian.PutUint64(hdr[2:10], streamID)
	binary.BigEndian.PutUint32(hdr[10:14], payloadLen)
	return hdr
}

func (t *wslFeedTarget) actFrameFuzz(mode string) wslFeedReply {
	switch mode {
	case "roundtrip_feed_types":
		types := []wslbridge.FrameType{
			wslbridge.FrameFeedCtrlReq,
			wslbridge.FrameFeedCtrlResp,
			wslbridge.FrameFeedPush,
		}
		ids := []uint64{0, 1, 0x0102030405060708, ^uint64(0)}
		lens := []int{0, 1, 13, 14, 255, wslFeedFrameLimit}
		for _, ft := range types {
			for _, id := range ids {
				for _, n := range lens {
					var buf bytes.Buffer
					var payload []byte
					if n > 0 {
						payload = bytes.Repeat([]byte{byte(ft)}, n)
					}
					in := wslbridge.Frame{
						Version:  wslbridge.ProtocolVersion,
						Type:     ft,
						StreamID: id,
						Payload:  payload,
					}
					if err := wslbridge.WriteFrame(&buf, in, wslFeedFrameLimit); err != nil {
						return wslFeedReply{OK: false, Error: err.Error()}
					}
					if buf.Len() != 14+n {
						return wslFeedReply{OK: false, Error: fmt.Sprintf("wire len=%d want=%d", buf.Len(), 14+n)}
					}
					out, err := wslbridge.ReadFrame(&wslFeedFragReader{r: &buf, chunk: 1}, wslFeedFrameLimit)
					if err != nil {
						return wslFeedReply{OK: false, Error: err.Error()}
					}
					if out.Version != in.Version || out.Type != in.Type || out.StreamID != in.StreamID || !bytes.Equal(out.Payload, in.Payload) {
						return wslFeedReply{OK: false, Error: "roundtrip frame mismatch"}
					}
				}
			}
		}
		return wslFeedReply{OK: true}

	case "bad_version":
		for _, v := range []uint8{0, 2, 255} {
			hdr := wslFeedMakeHeader(v, byte(wslbridge.FrameFeedCtrlReq), 1, 0)
			if _, err := wslbridge.ReadFrame(bytes.NewReader(hdr), wslFeedFrameLimit); !errors.Is(err, wslbridge.ErrUnsupportedVersion) {
				return wslFeedReply{OK: false, Error: fmt.Sprintf("version=%d got err=%v", v, err)}
			}
		}
		return wslFeedReply{OK: true}

	case "bad_type":
		for _, ft := range []uint8{0, 11, 255} {
			hdr := wslFeedMakeHeader(wslbridge.ProtocolVersion, ft, 1, 0)
			if _, err := wslbridge.ReadFrame(bytes.NewReader(hdr), wslFeedFrameLimit); !errors.Is(err, wslbridge.ErrInvalidFrameType) {
				return wslFeedReply{OK: false, Error: fmt.Sprintf("type=%d got err=%v", ft, err)}
			}
		}
		return wslFeedReply{OK: true}

	case "oversize_declared":
		for _, sz := range []uint32{wslFeedFrameLimit + 1, 0xFFFFFFFF} {
			hdr := wslFeedMakeHeader(wslbridge.ProtocolVersion, byte(wslbridge.FrameFeedPush), 0, sz)
			if _, err := wslbridge.ReadFrame(bytes.NewReader(hdr), wslFeedFrameLimit); !errors.Is(err, wslbridge.ErrFrameTooLarge) {
				return wslFeedReply{OK: false, Error: fmt.Sprintf("size=%d got err=%v", sz, err)}
			}
		}
		return wslFeedReply{OK: true}

	case "trunc_header":
		full := wslFeedMakeHeader(wslbridge.ProtocolVersion, byte(wslbridge.FrameFeedCtrlReq), 7, 10)
		for _, cut := range []int{1, 7, 13} {
			if _, err := wslbridge.ReadFrame(bytes.NewReader(full[:cut]), wslFeedFrameLimit); !errors.Is(err, io.ErrUnexpectedEOF) {
				return wslFeedReply{OK: false, Error: fmt.Sprintf("cut=%d got err=%v", cut, err)}
			}
		}
		return wslFeedReply{OK: true}

	case "trunc_payload_mid":
		raw := append(wslFeedMakeHeader(wslbridge.ProtocolVersion, byte(wslbridge.FrameFeedPush), 0, 32), bytes.Repeat([]byte("a"), 10)...)
		if _, err := wslbridge.ReadFrame(bytes.NewReader(raw), wslFeedFrameLimit); !errors.Is(err, io.ErrUnexpectedEOF) {
			return wslFeedReply{OK: false, Error: fmt.Sprintf("trunc mid got err=%v", err)}
		}
		return wslFeedReply{OK: true}

	case "trunc_payload_zero":
		hdr := wslFeedMakeHeader(wslbridge.ProtocolVersion, byte(wslbridge.FrameFeedPush), 0, 32)
		_, readErr := wslbridge.ReadFrame(bytes.NewReader(hdr), wslFeedFrameLimit)
		m := wslbridge.NewMuxWithLimit(bytes.NewReader(hdr), io.Discard, wslFeedFrameLimit)
		serveErr := m.ServeWithPush(context.Background(), nil, func(wslbridge.Frame) {})
		cleanEOF := errors.Is(readErr, io.EOF) || serveErr == nil
		return wslFeedReply{
			OK:              errors.Is(readErr, io.ErrUnexpectedEOF) && errors.Is(serveErr, io.ErrUnexpectedEOF),
			CleanEOFOnTrunc: cleanEOF,
			Detail:          fmt.Sprintf("readErr=%v serveErr=%v", readErr, serveErr),
		}

	case "resp_type_mismatch":
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		host := wslbridge.NewHostBridge(s2cR, c2sW, wslbridge.HostConfig{MaxFrameSize: wslFeedFrameLimit})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		serveDone := make(chan error, 1)
		go func() { serveDone <- host.Serve(ctx) }()

		peerDone := make(chan struct{})
		go func() {
			defer close(peerDone)
			req, err := wslbridge.ReadFrame(c2sR, wslFeedFrameLimit)
			if err != nil {
				return
			}
			_ = wslbridge.WriteFrame(s2cW, wslbridge.Frame{
				Version:  wslbridge.ProtocolVersion,
				Type:     wslbridge.FrameRPCResp,
				StreamID: req.StreamID,
				Payload:  []byte(`{"ok":true,"result":"e30="}`),
			}, wslFeedFrameLimit)
		}()

		cctx, ccancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer ccancel()
		resp, err := host.CallFeedCtrl(cctx, wslbridge.FeedCtrlRequest{Op: "status", FeedID: "f1"})
		cancel()
		_ = host.Close()
		_ = c2sR.Close()
		_ = s2cW.Close()
		<-peerDone
		<-serveDone

		return wslFeedReply{
			OK:                 errors.Is(err, wslbridge.ErrInvalidFrameType),
			TypeMismatchAccept: err == nil,
			Detail:             fmt.Sprintf("resp=%+v err=%v", resp, err),
		}

	case "partial_write_desync":
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		pw := &wslFeedPartialFailWriter{dst: c2sW, failOnce: true, limit: 18}
		client := wslbridge.NewMuxWithLimit(s2cR, pw, wslFeedFrameLimit)
		server := wslbridge.NewMuxWithLimit(c2sR, s2cW, wslFeedFrameLimit)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		cDone := make(chan error, 1)
		sDone := make(chan error, 1)
		go func() { cDone <- client.Serve(ctx, nil) }()
		go func() {
			sDone <- server.ServeWithPush(ctx, func(_ context.Context, _ wslbridge.Frame) (wslbridge.Frame, error) {
				return wslbridge.Frame{Type: wslbridge.FrameFeedCtrlResp, Payload: []byte(`{"ok":true}`)}, nil
			}, func(wslbridge.Frame) {})
		}()

		pushErr := client.SendPush(wslbridge.FrameFeedPush, bytes.Repeat([]byte("A"), 20))
		if pushErr == nil {
			cancel()
			_ = client.Close()
			_ = server.Close()
			<-cDone
			<-sDone
			return wslFeedReply{OK: false, Error: "expected injected partial write error"}
		}

		callCtx, callCancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer callCancel()
		_, callErr := client.Call(callCtx, wslbridge.FrameFeedCtrlReq, []byte(`{"op":"status"}`))

		cancel()
		_ = client.Close()
		_ = server.Close()
		_ = c2sW.Close()
		_ = s2cW.Close()
		<-cDone
		sErr := <-sDone

		desynced := errors.Is(callErr, context.DeadlineExceeded) ||
			errors.Is(sErr, wslbridge.ErrUnsupportedVersion) ||
			errors.Is(sErr, wslbridge.ErrInvalidFrameType) ||
			errors.Is(sErr, wslbridge.ErrFrameTooLarge)
		return wslFeedReply{
			OK:       !desynced && errors.Is(callErr, wslbridge.ErrMuxClosed),
			Desynced: desynced,
			Detail:   fmt.Sprintf("pushErr=%v callErr=%v serverErr=%v", pushErr, callErr, sErr),
		}

	default:
		return wslFeedReply{OK: false, Error: "unknown frame_fuzz mode: " + mode}
	}
}

func (t *wslFeedTarget) actFaultBackpressure(mode string) wslFeedReply {
	switch mode {
	case "slow_push_blocks_ctrl":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()
		pushCh := make(chan wslbridge.FeedPushPayload, 4)
		unblock := make(chan struct{})

		host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{
			MaxFrameSize: wslFeedFrameLimit,
			FeedPushHandler: func(p wslbridge.FeedPushPayload) {
				select {
				case pushCh <- p:
				case <-unblock:
				}
			},
		})
		guest := wslbridge.NewGuestBridge(h2gR, g2hW, wslbridge.GuestConfig{
			RPCListener:  newWSLFeedMemListener("bp-rpc"),
			MCPListener:  newWSLFeedMemListener("bp-mcp"),
			ReadyWriter:  io.Discard,
			MaxFrameSize: wslFeedFrameLimit,
			FeedCtrlHandler: func(_ context.Context, _ wslbridge.FeedCtrlRequest) (wslbridge.FeedCtrlResponse, error) {
				return wslbridge.FeedCtrlResponse{OK: true, Result: []byte(`{"stopped":true}`)}, nil
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		hDone := make(chan error, 1)
		gDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()
		go func() { gDone <- guest.Serve(ctx) }()
		<-guest.ReadyCh()

		pushStop := make(chan struct{})
		pushDone := make(chan struct{})
		go func() {
			defer close(pushDone)
			for i := uint64(1); i <= 80; i++ {
				select {
				case <-pushStop:
					return
				default:
				}
				if err := guest.PushFeed(wslbridge.FeedPushPayload{FeedID: "noisy", Seq: i, Data: []byte("d")}); err != nil {
					return
				}
			}
		}()

		time.Sleep(25 * time.Millisecond)

		callCtx, callCancel := context.WithTimeout(ctx, 350*time.Millisecond)
		_, callErr := host.CallFeedCtrl(callCtx, wslbridge.FeedCtrlRequest{Op: "stop", FeedID: "noisy"})
		callCancel()

		deadlocked := errors.Is(callErr, context.DeadlineExceeded)
		if deadlocked {
			t.deadlocks.Add(1)
		}

		close(pushStop)
		close(unblock)
		cancel()
		_ = host.Close()
		_ = guest.Close()
		<-pushDone
		<-hDone
		<-gDone

		return wslFeedReply{
			OK:         !deadlocked && callErr == nil,
			Deadlocked: deadlocked,
			Detail:     fmt.Sprintf("callErr=%v", callErr),
		}

	case "slow_push_blocks_close":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()
		entered := make(chan struct{}, 1)
		release := make(chan struct{})

		host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{
			MaxFrameSize: wslFeedFrameLimit,
			FeedPushHandler: func(wslbridge.FeedPushPayload) {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		hDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()

		raw, _ := json.Marshal(wslbridge.FeedPushPayload{FeedID: "f1", Seq: 1})
		_ = wslbridge.WriteFrame(g2hW, wslbridge.Frame{
			Version: wslbridge.ProtocolVersion,
			Type:    wslbridge.FrameFeedPush,
			Payload: raw,
		}, wslFeedFrameLimit)

		<-entered
		cancel()
		_ = host.Close()
		_ = g2hW.Close()
		_ = h2gR.Close()

		deadlocked := false
		select {
		case <-hDone:
		case <-time.After(350 * time.Millisecond):
			deadlocked = true
			t.deadlocks.Add(1)
		}
		close(release)
		if deadlocked {
			<-hDone
		}
		return wslFeedReply{
			OK:         !deadlocked,
			Deadlocked: deadlocked,
		}

	case "reentrant_push_calls_ctrl":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()

		var host *wslbridge.HostBridge
		var ctrlTimeouts atomic.Int32
		var acked atomic.Int32
		allAcked := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())

		const burst = 70
		host = wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{
			MaxFrameSize: wslFeedFrameLimit,
			FeedPushHandler: func(p wslbridge.FeedPushPayload) {
				cctx, ccancel := context.WithTimeout(ctx, 300*time.Millisecond)
				defer ccancel()
				if _, err := host.CallFeedCtrl(cctx, wslbridge.FeedCtrlRequest{Op: "ack", FeedID: p.FeedID}); err != nil {
					if errors.Is(err, context.DeadlineExceeded) {
						ctrlTimeouts.Add(1)
					}
					return
				}
				if acked.Add(1) == burst {
					close(allAcked)
				}
			},
		})
		guest := wslbridge.NewGuestBridge(h2gR, g2hW, wslbridge.GuestConfig{
			RPCListener:  newWSLFeedMemListener("re-rpc"),
			MCPListener:  newWSLFeedMemListener("re-mcp"),
			ReadyWriter:  io.Discard,
			MaxFrameSize: wslFeedFrameLimit,
			FeedCtrlHandler: func(_ context.Context, _ wslbridge.FeedCtrlRequest) (wslbridge.FeedCtrlResponse, error) {
				return wslbridge.FeedCtrlResponse{OK: true}, nil
			},
		})

		hDone := make(chan error, 1)
		gDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()
		go func() { gDone <- guest.Serve(ctx) }()
		<-guest.ReadyCh()

		pushDone := make(chan struct{})
		go func() {
			defer close(pushDone)
			for i := uint64(1); i <= burst; i++ {
				if err := guest.PushFeed(wslbridge.FeedPushPayload{FeedID: "re", Seq: i}); err != nil {
					return
				}
			}
		}()

		select {
		case <-allAcked:
		case <-time.After(1 * time.Second):
		}

		timeouts := ctrlTimeouts.Load()
		deadlocked := timeouts > 0 || acked.Load() < burst
		if deadlocked {
			t.deadlocks.Add(1)
		}

		cancel()
		_ = host.Close()
		_ = guest.Close()
		<-pushDone
		<-hDone
		<-gDone

		return wslFeedReply{
			OK:         !deadlocked,
			Deadlocked: deadlocked,
			Detail:     fmt.Sprintf("acked=%d timeouts=%d", acked.Load(), timeouts),
		}

	case "stalled_write_ignores_ctx":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()
		host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{MaxFrameSize: wslFeedFrameLimit})

		ctx, cancel := context.WithCancel(context.Background())
		hDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()

		callDone := make(chan error, 1)
		go func() {
			cctx, ccancel := context.WithTimeout(ctx, 25*time.Millisecond)
			defer ccancel()
			_, err := host.CallFeedCtrl(cctx, wslbridge.FeedCtrlRequest{Op: "status", FeedID: "f1"})
			callDone <- err
		}()

		deadlocked := false
		var callErr error
		select {
		case callErr = <-callDone:
		case <-time.After(350 * time.Millisecond):
			deadlocked = true
			t.deadlocks.Add(1)
		}

		cancel()
		_ = host.Close()
		_ = h2gR.Close()
		_ = g2hW.Close()
		if deadlocked {
			callErr = <-callDone
		}
		<-hDone

		return wslFeedReply{
			OK:         !deadlocked && errors.Is(callErr, context.DeadlineExceeded),
			Deadlocked: deadlocked,
			Detail:     fmt.Sprintf("callErr=%v", callErr),
		}

	default:
		return wslFeedReply{OK: false, Error: "unknown fault_backpressure mode: " + mode}
	}
}

func (t *wslFeedTarget) actFaultDisconnect(mode string) wslFeedReply {
	switch mode {
	case "half_close_inflight_ctrl":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()

		inHandler := make(chan struct{})
		onCloseFired := make(chan struct{}, 1)
		guest := wslbridge.NewGuestBridge(h2gR, g2hW, wslbridge.GuestConfig{
			RPCListener:  newWSLFeedMemListener("hc-rpc"),
			MCPListener:  newWSLFeedMemListener("hc-mcp"),
			ReadyWriter:  io.Discard,
			MaxFrameSize: wslFeedFrameLimit,
			FeedCtrlHandler: func(hctx context.Context, _ wslbridge.FeedCtrlRequest) (wslbridge.FeedCtrlResponse, error) {
				close(inHandler)
				<-hctx.Done()
				return wslbridge.FeedCtrlResponse{}, hctx.Err()
			},
			OnClose: func() {
				select {
				case onCloseFired <- struct{}{}:
				default:
				}
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		gDone := make(chan error, 1)
		go func() { gDone <- guest.Serve(ctx) }()
		<-guest.ReadyCh()

		raw, _ := json.Marshal(wslbridge.FeedCtrlRequest{Op: "watch", FeedID: "f1"})
		_ = wslbridge.WriteFrame(h2gW, wslbridge.Frame{
			Version:  wslbridge.ProtocolVersion,
			Type:     wslbridge.FrameFeedCtrlReq,
			StreamID: 1,
			Payload:  raw,
		}, wslFeedFrameLimit)

		<-inHandler
		_ = h2gW.Close()

		deadlocked := false
		select {
		case <-gDone:
		case <-time.After(350 * time.Millisecond):
			deadlocked = true
			t.deadlocks.Add(1)
		}

		cancel()
		_ = g2hR.Close()
		_ = guest.Close()
		if deadlocked {
			<-gDone
		}

		return wslFeedReply{
			OK:         !deadlocked && len(onCloseFired) == 1,
			Deadlocked: deadlocked,
			Detail:     fmt.Sprintf("deadlocked=%v onClose=%d", deadlocked, len(onCloseFired)),
		}

	case "ctx_cancel_inflight_stalled_w":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()
		inHandler := make(chan struct{})

		host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{
			MaxFrameSize: wslFeedFrameLimit,
			RPCHandler: func(hctx context.Context, _ []byte) ([]byte, error) {
				close(inHandler)
				<-hctx.Done()
				return nil, hctx.Err()
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		hDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()

		_ = wslbridge.WriteFrame(g2hW, wslbridge.Frame{
			Version:  wslbridge.ProtocolVersion,
			Type:     wslbridge.FrameRPCReq,
			StreamID: 1,
			Payload:  []byte(`{"id":1}`),
		}, wslFeedFrameLimit)

		<-inHandler
		cancel()

		deadlocked := false
		select {
		case <-hDone:
		case <-time.After(350 * time.Millisecond):
			deadlocked = true
			t.deadlocks.Add(1)
		}

		_ = h2gR.Close()
		_ = g2hW.Close()
		_ = host.Close()
		if deadlocked {
			<-hDone
		}

		return wslFeedReply{
			OK:         !deadlocked,
			Deadlocked: deadlocked,
		}

	case "close_os_pipe":
		r, w, err := os.Pipe()
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		defer w.Close()
		r2, w2, err := os.Pipe()
		if err != nil {
			_ = r.Close()
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		defer r2.Close()

		host := wslbridge.NewHostBridge(r, w2, wslbridge.HostConfig{MaxFrameSize: wslFeedFrameLimit})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()

		time.Sleep(5 * time.Millisecond)
		_ = host.Close()

		select {
		case err := <-hDone:
			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			return wslFeedReply{OK: err == nil, ServeErr: errStr}
		case <-time.After(500 * time.Millisecond):
			cancel()
			_ = w.Close()
			<-hDone
			t.deadlocks.Add(1)
			return wslFeedReply{OK: false, Deadlocked: true}
		}

	case "close_tcp_conn":
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		defer ln.Close()
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				accepted <- c
			}
		}()
		c1, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return wslFeedReply{OK: false, Error: err.Error()}
		}
		c2 := <-accepted
		defer c2.Close()

		m := wslbridge.NewMuxWithLimit(c1, c1, wslFeedFrameLimit)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- m.Serve(ctx, nil) }()

		time.Sleep(5 * time.Millisecond)
		_ = m.Close()

		select {
		case err := <-done:
			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			return wslFeedReply{OK: err == nil, ServeErr: errStr}
		case <-time.After(500 * time.Millisecond):
			cancel()
			<-done
			t.deadlocks.Add(1)
			return wslFeedReply{OK: false, Deadlocked: true}
		}

	case "no_feed_ctrl_handler":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()
		host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{MaxFrameSize: wslFeedFrameLimit})
		guest := wslbridge.NewGuestBridge(h2gR, g2hW, wslbridge.GuestConfig{
			RPCListener:  newWSLFeedMemListener("nh-rpc"),
			MCPListener:  newWSLFeedMemListener("nh-mcp"),
			ReadyWriter:  io.Discard,
			MaxFrameSize: wslFeedFrameLimit,
		})
		ctx, cancel := context.WithCancel(context.Background())
		hDone := make(chan error, 1)
		gDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()
		go func() { gDone <- guest.Serve(ctx) }()
		<-guest.ReadyCh()

		cctx, ccancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err := host.CallFeedCtrl(cctx, wslbridge.FeedCtrlRequest{Op: "status"})
		ccancel()
		pingErr := host.Ping(ctx)

		cancel()
		_ = host.Close()
		_ = guest.Close()
		<-hDone
		<-gDone

		ok := errors.Is(err, wslbridge.ErrRemoteError) && pingErr == nil
		return wslFeedReply{OK: ok, Detail: fmt.Sprintf("err=%v pingErr=%v", err, pingErr)}

	case "malformed_push_json":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()
		gotCh := make(chan wslbridge.FeedPushPayload, 4)
		host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{
			MaxFrameSize: wslFeedFrameLimit,
			FeedPushHandler: func(p wslbridge.FeedPushPayload) {
				gotCh <- p
			},
		})
		ctx, cancel := context.WithCancel(context.Background())
		hDone := make(chan error, 1)
		go func() { hDone <- host.Serve(ctx) }()

		_ = wslbridge.WriteFrame(g2hW, wslbridge.Frame{
			Version: wslbridge.ProtocolVersion,
			Type:    wslbridge.FrameFeedPush,
			Payload: []byte(`{broken-json`),
		}, wslFeedFrameLimit)
		validRaw, _ := json.Marshal(wslbridge.FeedPushPayload{FeedID: "ok-after-bad", Seq: 99})
		_ = wslbridge.WriteFrame(g2hW, wslbridge.Frame{
			Version: wslbridge.ProtocolVersion,
			Type:    wslbridge.FrameFeedPush,
			Payload: validRaw,
		}, wslFeedFrameLimit)

		var ok bool
		select {
		case p := <-gotCh:
			ok = p.FeedID == "ok-after-bad" && p.Seq == 99
		case <-time.After(500 * time.Millisecond):
		}

		cancel()
		_ = host.Close()
		_ = g2hW.Close()
		_ = h2gR.Close()
		<-hDone
		return wslFeedReply{OK: ok}

	case "onclose_races_inflight_ctrl":
		g2hR, g2hW := io.Pipe()
		h2gR, h2gW := io.Pipe()
		go func() { _, _ = io.Copy(io.Discard, g2hR) }()

		var activeHandlers atomic.Int32
		var activeAtOnClose atomic.Int32
		inHandler := make(chan struct{})
		guest := wslbridge.NewGuestBridge(h2gR, g2hW, wslbridge.GuestConfig{
			RPCListener:  newWSLFeedMemListener("oc-rpc"),
			MCPListener:  newWSLFeedMemListener("oc-mcp"),
			ReadyWriter:  io.Discard,
			MaxFrameSize: wslFeedFrameLimit,
			FeedCtrlHandler: func(hctx context.Context, _ wslbridge.FeedCtrlRequest) (wslbridge.FeedCtrlResponse, error) {
				activeHandlers.Add(1)
				defer activeHandlers.Add(-1)
				close(inHandler)
				<-hctx.Done()
				time.Sleep(20 * time.Millisecond)
				return wslbridge.FeedCtrlResponse{}, hctx.Err()
			},
			OnClose: func() {
				activeAtOnClose.Store(activeHandlers.Load())
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		gDone := make(chan error, 1)
		go func() { gDone <- guest.Serve(ctx) }()
		<-guest.ReadyCh()

		raw, _ := json.Marshal(wslbridge.FeedCtrlRequest{Op: "watch", FeedID: "f1"})
		_ = wslbridge.WriteFrame(h2gW, wslbridge.Frame{
			Version:  wslbridge.ProtocolVersion,
			Type:     wslbridge.FrameFeedCtrlReq,
			StreamID: 1,
			Payload:  raw,
		}, wslFeedFrameLimit)

		<-inHandler
		cancel()
		<-gDone
		_ = h2gW.Close()
		_ = g2hR.Close()

		leaked := activeAtOnClose.Load()
		return wslFeedReply{
			OK:     leaked == 0,
			Detail: fmt.Sprintf("activeFeedCtrlHandlersDuringOnClose=%d", leaked),
		}

	default:
		return wslFeedReply{OK: false, Error: "unknown fault_disconnect mode: " + mode}
	}
}
