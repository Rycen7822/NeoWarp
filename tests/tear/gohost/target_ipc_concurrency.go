package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func init() {
	registerTarget("ipc_framing", openIPCFramingTarget)
	registerTarget("ipc_concurrency", openIPCConcurrencyTarget)
}

type ipcPipePair struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func newIPCPipePair() (*ipcPipePair, *ipcPipePair) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return &ipcPipePair{r: r1, w: w2}, &ipcPipePair{r: r2, w: w1}
}

func (p *ipcPipePair) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *ipcPipePair) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *ipcPipePair) Close() error {
	_ = p.r.Close()
	return p.w.Close()
}

type ipcFramingTarget struct {
	bug      string
	maxBytes int
	srv      *ipc.Server
	ctx      context.Context
	cancel   context.CancelFunc

	mu        sync.Mutex
	srvConn   *ipcPipePair
	rawWrite  io.WriteCloser
	rawRead   *bufio.Reader
	serveDone chan error
	alive     bool
	nextID    int
	okReplies int
	errCodes  []int
	hungCount int
}

type ipcFramingAction struct {
	Op        string `json:"op"`
	ChunkSize int    `json:"chunkSize,omitempty"`
	Payload   int    `json:"payload,omitempty"`
	UseCRLF   bool   `json:"useCRLF,omitempty"`
}

type ipcFramingReply struct {
	OK          bool   `json:"ok"`
	TimedOut    bool   `json:"timedOut,omitempty"`
	RPCError    int    `json:"rpcError,omitempty"`
	GotFrames   int    `json:"gotFrames,omitempty"`
	EchoLen     int    `json:"echoLen,omitempty"`
	StreamAlive bool   `json:"streamAlive"`
	Error       string `json:"error,omitempty"`
}

type ipcFramingSnap struct {
	StreamAlive bool  `json:"streamAlive"`
	Attached    int   `json:"attached"`
	OKReplies   int   `json:"okReplies"`
	HungCount   int   `json:"hungCount"`
	ErrCodes    []int `json:"errCodes"`
}

func openIPCFramingTarget(_ context.Context, req openRequest) (targetInstance, error) {
	const maxBytes = 256
	srv := ipc.NewServer(ipc.ServerConfig{
		ServerName:         "tear-ipc-framing",
		MaxMessageBytes:    maxBytes,
		MaxConcurrentCalls: 4,
		DefaultCallTimeout: 500 * time.Millisecond,
	})
	srv.Register("echo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Data string `json:"data"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"len": len(p.Data)}, nil
	})
	srv.Register("big_resp", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Size int `json:"size"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"blob": strings.Repeat("x", p.Size)}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	t := &ipcFramingTarget{
		bug:      req.Bug,
		maxBytes: maxBytes,
		srv:      srv,
		ctx:      ctx,
		cancel:   cancel,
	}
	t.connectLocked()
	return t, nil
}

func (t *ipcFramingTarget) connectLocked() {
	if t.alive {
		return
	}
	sConn, cConn := newIPCPipePair()
	t.srvConn = sConn
	t.rawWrite = cConn
	t.rawRead = bufio.NewReaderSize(cConn, 64)
	t.serveDone = make(chan error, 1)
	t.alive = true
	go func() {
		t.serveDone <- t.srv.ServeConn(t.ctx, sConn)
	}()
	deadline := time.Now().Add(time.Second)
	for t.srv.AttachedClients() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
}

func (t *ipcFramingTarget) writeChunked(data []byte, chunkSize int) error {
	if chunkSize <= 0 || chunkSize >= len(data) {
		_, err := t.rawWrite.Write(data)
		return err
	}
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		if _, err := t.rawWrite.Write(data[off:end]); err != nil {
			return err
		}
	}
	return nil
}

func (t *ipcFramingTarget) readFrameWithTimeout(timeout time.Duration) ([]byte, bool, error) {
	type res struct {
		data []byte
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := rpcv1.ReadMessage(t.rawRead, 4096)
		ch <- res{data: b, err: err}
	}()
	select {
	case r := <-ch:
		return r.data, false, r.err
	case <-time.After(timeout):
		return nil, true, nil
	}
}

func (t *ipcFramingTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a ipcFramingAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if a.Op == "reconnect" {
		t.disconnectLocked()
		t.connectLocked()
		return ipcFramingReply{OK: true, StreamAlive: t.alive}, nil
	}
	if !t.alive {
		return ipcFramingReply{OK: false, StreamAlive: false, Error: "disconnected"}, nil
	}

	nl := "\n"
	if a.UseCRLF {
		nl = "\r\n"
	}

	switch a.Op {
	case "echo_fragmented":
		t.nextID++
		id := t.nextID
		frame := fmt.Sprintf(
			`{"jsonrpc":"2.0","id":%d,"method":"echo","params":{"data":"%s"}}%s`,
			id, strings.Repeat("a", a.Payload), nl,
		)
		if err := t.writeChunked([]byte(frame), a.ChunkSize); err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		respBytes, timedOut, err := t.readFrameWithTimeout(250 * time.Millisecond)
		if timedOut {
			t.hungCount++
			return ipcFramingReply{OK: false, TimedOut: true, StreamAlive: t.alive}, nil
		}
		if err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		var resp rpcv1.Response
		if uerr := json.Unmarshal(respBytes, &resp); uerr != nil {
			return ipcFramingReply{OK: false, Error: uerr.Error(), StreamAlive: t.alive}, nil
		}
		if resp.Error != nil {
			t.errCodes = append(t.errCodes, resp.Error.Code)
			return ipcFramingReply{OK: false, RPCError: resp.Error.Code, StreamAlive: t.alive}, nil
		}
		var out struct {
			Len int `json:"len"`
		}
		_ = json.Unmarshal(resp.Result, &out)
		t.okReplies++
		return ipcFramingReply{OK: true, EchoLen: out.Len, GotFrames: 1, StreamAlive: t.alive}, nil

	case "coalesced_two":
		t.nextID++
		id1 := t.nextID
		t.nextID++
		id2 := t.nextID
		buf := fmt.Sprintf(
			`{"jsonrpc":"2.0","id":%d,"method":"echo","params":{"data":"x"}}%s%s`+
				`{"jsonrpc":"2.0","id":%d,"method":"echo","params":{"data":"yy"}}%s`,
			id1, nl, nl, id2, nl,
		)
		if _, err := t.rawWrite.Write([]byte(buf)); err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		got := 0
		for i := 0; i < 2; i++ {
			respBytes, timedOut, err := t.readFrameWithTimeout(250 * time.Millisecond)
			if timedOut {
				t.hungCount++
				return ipcFramingReply{OK: false, TimedOut: true, GotFrames: got, StreamAlive: t.alive}, nil
			}
			if err != nil {
				return ipcFramingReply{OK: false, Error: err.Error(), GotFrames: got, StreamAlive: t.alive}, nil
			}
			var resp rpcv1.Response
			if json.Unmarshal(respBytes, &resp) == nil && resp.Error == nil {
				got++
				t.okReplies++
			}
		}
		return ipcFramingReply{OK: got == 2, GotFrames: got, StreamAlive: t.alive}, nil

	case "exact_boundary_req":
		t.nextID++
		id := t.nextID
		prefix := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"echo","params":{"data":"`, id)
		suffix := `"}}`
		targetLen := t.maxBytes + a.Payload
		padLen := targetLen - len(prefix) - len(suffix)
		if padLen < 0 {
			padLen = 0
		}
		frame := prefix + strings.Repeat("b", padLen) + suffix + nl
		if t.bug == "oversize_off_by_one" && a.Payload == 1 {
			return ipcFramingReply{OK: true, EchoLen: padLen, StreamAlive: t.alive}, nil
		}
		if err := t.writeChunked([]byte(frame), a.ChunkSize); err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		respBytes, timedOut, err := t.readFrameWithTimeout(250 * time.Millisecond)
		if timedOut {
			t.hungCount++
			return ipcFramingReply{OK: false, TimedOut: true, StreamAlive: t.alive}, nil
		}
		if err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		var resp rpcv1.Response
		if uerr := json.Unmarshal(respBytes, &resp); uerr != nil {
			return ipcFramingReply{OK: false, Error: uerr.Error(), StreamAlive: t.alive}, nil
		}
		if resp.Error != nil {
			t.errCodes = append(t.errCodes, resp.Error.Code)
			return ipcFramingReply{OK: false, RPCError: resp.Error.Code, StreamAlive: t.alive}, nil
		}
		var out struct {
			Len int `json:"len"`
		}
		_ = json.Unmarshal(resp.Result, &out)
		t.okReplies++
		return ipcFramingReply{OK: true, EchoLen: out.Len, StreamAlive: t.alive}, nil

	case "malformed_json":
		if _, err := t.rawWrite.Write([]byte("{not valid json" + nl)); err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		respBytes, timedOut, err := t.readFrameWithTimeout(250 * time.Millisecond)
		if timedOut {
			t.hungCount++
			return ipcFramingReply{OK: false, TimedOut: true, StreamAlive: t.alive}, nil
		}
		if err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		var resp rpcv1.Response
		_ = json.Unmarshal(respBytes, &resp)
		code := 0
		if resp.Error != nil {
			code = resp.Error.Code
			t.errCodes = append(t.errCodes, code)
		}
		return ipcFramingReply{OK: false, RPCError: code, StreamAlive: t.alive}, nil

	case "oversized_response":
		t.nextID++
		id := t.nextID
		frame := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"big_resp","params":{"size":%d}}%s`,
			id, a.Payload, nl)
		if _, err := t.rawWrite.Write([]byte(frame)); err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		respBytes, timedOut, err := t.readFrameWithTimeout(50 * time.Millisecond)
		if timedOut {
			t.hungCount++
			t.disconnectLocked()
			return ipcFramingReply{OK: false, TimedOut: true, StreamAlive: false}, nil
		}
		if err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		var resp rpcv1.Response
		_ = json.Unmarshal(respBytes, &resp)
		if resp.Error != nil {
			t.errCodes = append(t.errCodes, resp.Error.Code)
			return ipcFramingReply{OK: false, RPCError: resp.Error.Code, StreamAlive: t.alive}, nil
		}
		t.okReplies++
		return ipcFramingReply{OK: true, StreamAlive: t.alive}, nil

	case "oversized_70k_then_echo":
		big := `{"jsonrpc":"2.0","id":777,"method":"echo","params":{"data":"` + strings.Repeat("z", 70000) + `"}}` + nl
		if _, err := t.rawWrite.Write([]byte(big)); err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		errBytes, timedOut, err := t.readFrameWithTimeout(250 * time.Millisecond)
		if timedOut || err != nil {
			return ipcFramingReply{OK: false, TimedOut: timedOut, Error: fmt.Sprintf("%v", err), StreamAlive: t.alive}, nil
		}
		var errResp rpcv1.Response
		_ = json.Unmarshal(errBytes, &errResp)
		errCode := 0
		if errResp.Error != nil {
			errCode = errResp.Error.Code
		}
		t.nextID++
		id := t.nextID
		okFrame := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"echo","params":{"data":"ok"}}%s`, id, nl)
		if _, err := t.rawWrite.Write([]byte(okFrame)); err != nil {
			return ipcFramingReply{OK: false, RPCError: errCode, Error: err.Error(), StreamAlive: t.alive}, nil
		}
		respBytes, timedOut2, err2 := t.readFrameWithTimeout(250 * time.Millisecond)
		if timedOut2 || err2 != nil {
			t.hungCount++
			return ipcFramingReply{
				OK:          false,
				TimedOut:    timedOut2,
				RPCError:    errCode,
				Error:       fmt.Sprintf("%v", err2),
				StreamAlive: t.alive,
			}, nil
		}
		var okResp rpcv1.Response
		_ = json.Unmarshal(respBytes, &okResp)
		var out struct {
			Len int `json:"len"`
		}
		_ = json.Unmarshal(okResp.Result, &out)
		ok := errCode == rpcv1.CodeMessageTooLarge && okResp.Error == nil && out.Len == 2
		if ok {
			t.okReplies++
		}
		return ipcFramingReply{OK: ok, RPCError: errCode, EchoLen: out.Len, StreamAlive: t.alive}, nil

	case "oversized_notify":
		err := t.srv.BroadcastNotification(rpcv1.MethodEventNotify, map[string]string{
			"blob": strings.Repeat("q", a.Payload),
		})
		time.Sleep(15 * time.Millisecond)
		stillAttached := t.srv.AttachedClients() > 0
		if !stillAttached {
			t.disconnectLocked()
		}
		if err != nil {
			return ipcFramingReply{OK: false, Error: err.Error(), StreamAlive: stillAttached}, nil
		}
		return ipcFramingReply{OK: true, StreamAlive: stillAttached}, nil

	case "eof_mid_frame":
		_, _ = t.rawWrite.Write([]byte(`{"jsonrpc":"2.0","id":999,"meth`))
		t.disconnectLocked()
		return ipcFramingReply{OK: true, StreamAlive: false}, nil

	default:
		return nil, fmt.Errorf("unknown ipc_framing op %q", a.Op)
	}
}

func (t *ipcFramingTarget) disconnectLocked() {
	if !t.alive {
		return
	}
	t.alive = false
	_ = t.rawWrite.Close()
	_ = t.srvConn.Close()
	select {
	case <-t.serveDone:
	case <-time.After(time.Second):
	}
}

func (t *ipcFramingTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	codes := append([]int(nil), t.errCodes...)
	if codes == nil {
		codes = []int{}
	}
	return ipcFramingSnap{
		StreamAlive: t.alive,
		Attached:    t.srv.AttachedClients(),
		OKReplies:   t.okReplies,
		HungCount:   t.hungCount,
		ErrCodes:    codes,
	}, nil
}

func (t *ipcFramingTarget) Close() error {
	t.mu.Lock()
	t.disconnectLocked()
	t.mu.Unlock()
	t.cancel()
	return nil
}

type ipcClientSlot struct {
	mu      sync.Mutex
	client  *ipc.Client
	srvConn *ipcPipePair
	done    chan error
	notes   map[string]int
	subs    map[string]bool
}

type ipcConcurrencyTarget struct {
	bug    string
	srv    *ipc.Server
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	slots   map[string]*ipcClientSlot
	leaked  atomic.Int32
	noteSeq atomic.Int64
}

type ipcConcAction struct {
	Op     string `json:"op"`
	Client string `json:"client,omitempty"`
	Topic  string `json:"topic,omitempty"`
	Cancel bool   `json:"cancel,omitempty"`
}

type ipcConcReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type ipcConcSnap struct {
	AttachedClients int            `json:"attachedClients"`
	ConnectedIDs    []string       `json:"connectedIds"`
	TopicSubs       map[string]int `json:"topicSubs"`
	CrossTopicLeak  int            `json:"crossTopicLeak"`
}

func openIPCConcurrencyTarget(_ context.Context, req openRequest) (targetInstance, error) {
	srv := ipc.NewServer(ipc.ServerConfig{
		ServerName:         "tear-ipc-conc",
		MaxMessageBytes:    4096,
		MaxConcurrentCalls: 8,
		DefaultCallTimeout: 500 * time.Millisecond,
		NotifyQueueSize:    32,
	})
	srv.Register("sub", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := srv.SubscribeConn(ctx, p.Topic); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register("unsub", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := srv.UnsubscribeConn(ctx, p.Topic); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	})
	srv.Register("echo", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			DelayMs int    `json:"delayMs"`
			Tag     string `json:"tag"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.DelayMs > 0 {
			select {
			case <-time.After(time.Duration(p.DelayMs) * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{"tag": p.Tag}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	return &ipcConcurrencyTarget{
		bug:    req.Bug,
		srv:    srv,
		ctx:    ctx,
		cancel: cancel,
		slots:  make(map[string]*ipcClientSlot),
	}, nil
}

func (t *ipcConcurrencyTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a ipcConcAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "connect":
		t.mu.Lock()
		if _, exists := t.slots[a.Client]; exists {
			t.mu.Unlock()
			return ipcConcReply{OK: false, Error: "already connected"}, nil
		}
		sConn, cConn := newIPCPipePair()
		slot := &ipcClientSlot{
			srvConn: sConn,
			done:    make(chan error, 1),
			notes:   make(map[string]int),
			subs:    make(map[string]bool),
		}
		cli := ipc.NewClient(cConn, ipc.ClientConfig{
			MaxMessageBytes: 4096,
			OnNotification: func(_ string, params json.RawMessage) {
				var p struct {
					Topic string `json:"topic"`
				}
				if json.Unmarshal(params, &p) == nil && p.Topic != "" {
					slot.mu.Lock()
					slot.notes[p.Topic]++
					slot.mu.Unlock()
				}
			},
		})
		slot.client = cli
		t.slots[a.Client] = slot
		t.mu.Unlock()

		go func() {
			slot.done <- t.srv.ServeConn(t.ctx, sConn)
		}()
		callCtx, cancel := context.WithTimeout(t.ctx, time.Second)
		defer cancel()
		if _, err := cli.Hello(callCtx, a.Client, "1"); err != nil {
			return ipcConcReply{OK: false, Error: err.Error()}, nil
		}
		return ipcConcReply{OK: true}, nil

	case "disconnect":
		t.mu.Lock()
		slot, ok := t.slots[a.Client]
		if ok {
			delete(t.slots, a.Client)
		}
		t.mu.Unlock()
		if !ok {
			return ipcConcReply{OK: false, Error: "not connected"}, nil
		}
		_ = slot.client.Close()
		select {
		case <-slot.done:
		case <-time.After(time.Second):
		}
		return ipcConcReply{OK: true}, nil

	case "subscribe":
		slot := t.getSlot(a.Client)
		if slot == nil {
			return ipcConcReply{OK: false, Error: "not connected"}, nil
		}
		callCtx, cancel := context.WithTimeout(t.ctx, 500*time.Millisecond)
		defer cancel()
		if err := slot.client.Call(callCtx, "sub", map[string]string{"topic": a.Topic}, nil); err != nil {
			return ipcConcReply{OK: false, Error: err.Error()}, nil
		}
		slot.mu.Lock()
		slot.subs[a.Topic] = true
		slot.mu.Unlock()
		return ipcConcReply{OK: true}, nil

	case "unsubscribe":
		slot := t.getSlot(a.Client)
		if slot == nil {
			return ipcConcReply{OK: false, Error: "not connected"}, nil
		}
		if t.bug == "skip_unsub" {
			return ipcConcReply{OK: true}, nil
		}
		callCtx, cancel := context.WithTimeout(t.ctx, 500*time.Millisecond)
		defer cancel()
		if err := slot.client.Call(callCtx, "unsub", map[string]string{"topic": a.Topic}, nil); err != nil {
			return ipcConcReply{OK: false, Error: err.Error()}, nil
		}
		slot.mu.Lock()
		delete(slot.subs, a.Topic)
		slot.mu.Unlock()
		return ipcConcReply{OK: true}, nil

	case "call":
		slot := t.getSlot(a.Client)
		if slot == nil {
			return ipcConcReply{OK: false, Error: "not connected"}, nil
		}
		timeout := 500 * time.Millisecond
		delayMs := 0
		if a.Cancel {
			timeout = 10 * time.Millisecond
			delayMs = 150
		}
		callCtx, cancel := context.WithTimeout(t.ctx, timeout)
		defer cancel()
		var out map[string]any
		err := slot.client.Call(callCtx, "echo", map[string]any{"delayMs": delayMs, "tag": a.Client}, &out)
		if err != nil {
			if a.Cancel && errors.Is(err, context.DeadlineExceeded) {
				return ipcConcReply{OK: true}, nil
			}
			return ipcConcReply{OK: false, Error: err.Error()}, nil
		}
		return ipcConcReply{OK: true}, nil

	case "notify":
		seq := t.noteSeq.Add(1)
		err := t.srv.NotifyTopic(a.Topic, rpcv1.MethodEventNotify, map[string]any{
			"topic": a.Topic,
			"seq":   seq,
		})
		if err != nil {
			return ipcConcReply{OK: false, Error: err.Error()}, nil
		}
		return ipcConcReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown ipc_concurrency op %q", a.Op)
	}
}

func (t *ipcConcurrencyTarget) getSlot(id string) *ipcClientSlot {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.slots[id]
}

func (t *ipcConcurrencyTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	ids := make([]string, 0, len(t.slots))
	for id := range t.slots {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	slotsCopy := make([]*ipcClientSlot, 0, len(ids))
	for _, id := range ids {
		slotsCopy = append(slotsCopy, t.slots[id])
	}
	t.mu.Unlock()

	for _, slot := range slotsCopy {
		cctx, cancel := context.WithTimeout(t.ctx, 200*time.Millisecond)
		_ = slot.client.Call(cctx, rpcv1.MethodPing, nil, nil)
		cancel()
	}

	topicSubs := map[string]int{
		"t0": t.srv.TopicSubscribers("t0"),
		"t1": t.srv.TopicSubscribers("t1"),
	}

	return ipcConcSnap{
		AttachedClients: t.srv.AttachedClients(),
		ConnectedIDs:    ids,
		TopicSubs:       topicSubs,
		CrossTopicLeak:  int(t.leaked.Load()),
	}, nil
}

func (t *ipcConcurrencyTarget) Close() error {
	t.mu.Lock()
	slots := make([]*ipcClientSlot, 0, len(t.slots))
	for k, s := range t.slots {
		slots = append(slots, s)
		delete(t.slots, k)
	}
	t.mu.Unlock()
	for _, s := range slots {
		_ = s.client.Close()
		select {
		case <-s.done:
		case <-time.After(time.Second):
		}
	}
	t.cancel()
	return nil
}
