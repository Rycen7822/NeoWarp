package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/terminal/shell"
	"github.com/Rycen7822/NeoWarp/internal/wslbridge"
)

func init() {
	registerTarget("wslbridge_mux_mcp", openWSLBridgePromoTarget)
}

type wslMemPipeAddr string

func (a wslMemPipeAddr) Network() string { return "mem" }
func (a wslMemPipeAddr) String() string  { return string(a) }

type wslMemListener struct {
	addr   wslMemPipeAddr
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newWSLMemListener(name string) *wslMemListener {
	return &wslMemListener{
		addr:   wslMemPipeAddr(name),
		ch:     make(chan net.Conn, 32),
		closed: make(chan struct{}),
	}
}

func (l *wslMemListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *wslMemListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *wslMemListener) Addr() net.Addr { return l.addr }

func (l *wslMemListener) Dial(ctx context.Context) (net.Conn, error) {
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

const wslPromoFrameLimit = 4096

type wslBridgePromoTarget struct {
	dir    string
	ownDir bool
	bug    string

	mu        sync.Mutex
	backend   *httptest.Server
	mcpHandle wslbridge.MCPHandler
	httpCli   *http.Client
	host      *wslbridge.HostBridge
	guest     *wslbridge.GuestBridge
	memLn     *wslMemListener
	hostDone  chan error
	guestDone chan error
	cancel    context.CancelFunc
	mcpURL    string
	alive     bool

	reqSeq                atomic.Uint64
	blockedReachedBackend atomic.Int64
	originLeaked          atomic.Int64
	authMismatch          atomic.Int64
	queryDropped          atomic.Int64
	rpcMismatch           atomic.Int64
	serveDeadlocks        atomic.Int64
	handlerLeaks          atomic.Int64
}

type wslBridgePromoAct struct {
	Op   string `json:"op"`
	Mode string `json:"mode,omitempty"`
}

type wslBridgePromoReply struct {
	OK               bool   `json:"ok"`
	Error            string `json:"error,omitempty"`
	StatusCode       int    `json:"statusCode,omitempty"`
	Detail           string `json:"detail,omitempty"`
	Deadlocked       bool   `json:"deadlocked"`
	HandlersLeaked   int    `json:"handlersLeaked"`
	ServeErr         string `json:"serveErr,omitempty"`
	DoubleSlashFound bool   `json:"doubleSlashFound"`
	MissingUserKey   bool   `json:"missingUserKey"`
	StaleEntryFound  bool   `json:"staleEntryFound"`
	DuplicateWSLENV  bool   `json:"duplicateWslenv"`
	MutatedBase      bool   `json:"mutatedBase"`
	Allowed          bool   `json:"allowed"`
	CmdAccepted      bool   `json:"cmdAccepted"`
	ExactBoundaryOK  bool   `json:"exactBoundaryOk"`
}

type wslBridgePromoSnap struct {
	Alive                 bool  `json:"alive"`
	BlockedReachedBackend int64 `json:"blockedReachedBackend"`
	OriginLeaked          int64 `json:"originLeaked"`
	AuthMismatch          int64 `json:"authMismatch"`
	QueryDropped          int64 `json:"queryDropped"`
	RPCMismatch           int64 `json:"rpcMismatch"`
	ServeDeadlocks        int64 `json:"serveDeadlocks"`
	HandlerLeaks          int64 `json:"handlerLeaks"`
}

func openWSLBridgePromoTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	t := &wslBridgePromoTarget{
		dir:     dir,
		ownDir:  ownDir,
		bug:     req.Bug,
		httpCli: &http.Client{Timeout: 2 * time.Second},
	}
	t.backend = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Expect-Blocked") == "1" {
			t.blockedReachedBackend.Add(1)
		}
		if strings.TrimSpace(r.Header.Get("Origin")) != "" {
			t.originLeaked.Add(1)
		}
		if wantAuth := r.Header.Get("X-Want-Auth"); wantAuth != "" {
			if r.Header.Get("Authorization") != wantAuth {
				t.authMismatch.Add(1)
			}
		}
		if wantQuery := r.Header.Get("X-Want-Query"); wantQuery != "" {
			if r.URL.RawQuery != wantQuery {
				t.queryDropped.Add(1)
			}
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Backend-Query", r.URL.RawQuery)
		w.Header().Set("X-Backend-Auth", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	mcpHandler, err := wslbridge.NewLoopbackMCPHandler(t.backend.URL+"/ade/mcp", t.backend.Client())
	if err != nil {
		t.backend.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t.mcpHandle = mcpHandler
	if err := t.startBridgePair(); err != nil {
		t.backend.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	return t, nil
}

func (t *wslBridgePromoTarget) startBridgePair() error {
	ctx, cancel := context.WithCancel(context.Background())
	g2hR, g2hW := io.Pipe()
	h2gR, h2gW := io.Pipe()

	rpcHandler := func(hctx context.Context, payload []byte) ([]byte, error) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, fmt.Errorf("bad rpc json: %w", err)
		}
		switch req.Method {
		case "fail":
			return nil, errors.New("intentional handler failure")
		case "slow":
			select {
			case <-time.After(60 * time.Millisecond):
			case <-hctx.Done():
				return nil, hctx.Err()
			}
		case "exact_echo":
			return payload, nil
		}
		return json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"echo": req.Method},
		})
	}

	host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{
		RPCHandler:   rpcHandler,
		MCPHandler:   t.mcpHandle,
		MaxFrameSize: wslPromoFrameLimit,
	})
	memLn := newWSLMemListener("tear-wsl-rpc")
	guest := wslbridge.NewGuestBridge(h2gR, g2hW, wslbridge.GuestConfig{
		RPCListener:   memLn,
		MCPListenAddr: "127.0.0.1:0",
		ReadyWriter:   io.Discard,
		MaxFrameSize:  wslPromoFrameLimit,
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
		return errors.New("guest bridge ready timeout")
	}

	t.mu.Lock()
	t.host = host
	t.guest = guest
	t.memLn = memLn
	t.hostDone = hostDone
	t.guestDone = guestDone
	t.cancel = cancel
	t.mcpURL = guest.Ready().MCPURL
	t.alive = true
	t.mu.Unlock()
	return nil
}

func (t *wslBridgePromoTarget) stopBridgePair() (deadlocked bool, errDetail string) {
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
	t.memLn = nil
	t.mu.Unlock()

	cancel()
	_ = guest.Close()
	_ = host.Close()

	var errs []string
	timer := time.NewTimer(1500 * time.Millisecond)
	defer timer.Stop()

	waitOne := func(name string, ch chan error) {
		select {
		case err := <-ch:
			if err != nil {
				errs = append(errs, name+": "+err.Error())
			}
		case <-timer.C:
			deadlocked = true
			t.serveDeadlocks.Add(1)
			errs = append(errs, name+": serve deadlock")
		}
	}
	waitOne("host", hostDone)
	waitOne("guest", guestDone)
	return deadlocked, strings.Join(errs, "; ")
}

func (t *wslBridgePromoTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a wslBridgePromoAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "rpc_call":
		return t.actRPCCall(ctx, a.Mode), nil
	case "host_ping":
		t.mu.Lock()
		h := t.host
		t.mu.Unlock()
		if h == nil {
			return wslBridgePromoReply{OK: false, Error: "bridge closed"}, nil
		}
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := h.Ping(pctx); err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}, nil
		}
		return wslBridgePromoReply{OK: true}, nil
	case "mcp_http":
		return t.actMCPHTTP(ctx, a.Mode), nil
	case "mux_oversize_resp":
		return t.actMuxOversizeResp(a.Mode), nil
	case "mux_saturate_close":
		return t.actMuxSaturateClose(), nil
	case "mux_reply_then_eof":
		return t.actMuxReplyThenEOF(), nil
	case "mux_close_netpipe":
		return t.actMuxCloseNetPipe(), nil
	case "bridge_close_reopen":
		deadlocked, detail := t.stopBridgePair()
		if err := t.startBridgePair(); err != nil {
			return wslBridgePromoReply{OK: false, Deadlocked: deadlocked, Error: err.Error()}, nil
		}
		return wslBridgePromoReply{OK: !deadlocked && detail == "", Deadlocked: deadlocked, Detail: detail}, nil
	case "check_wslenv":
		return t.actCheckWSLENV(a.Mode), nil
	case "check_bridge_cmd":
		return t.actCheckBridgeCmd(a.Mode), nil
	default:
		return nil, fmt.Errorf("unknown wslbridge_mux_mcp op %q", a.Op)
	}
}

func (t *wslBridgePromoTarget) actRPCCall(ctx context.Context, mode string) wslBridgePromoReply {
	t.mu.Lock()
	ln := t.memLn
	t.mu.Unlock()
	if ln == nil {
		return wslBridgePromoReply{OK: false, Error: "bridge closed"}
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := ln.Dial(callCtx)
	if err != nil {
		return wslBridgePromoReply{OK: false, Error: "dial: " + err.Error()}
	}
	defer conn.Close()

	id := int64(t.reqSeq.Add(1))
	switch mode {
	case "small", "medium":
		method := fmt.Sprintf("op.%d", id)
		pad := ""
		if mode == "medium" {
			pad = strings.Repeat("x", 512)
		}
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{"p":%q}}`, id, method, pad)
		resp, err := wslbridge.CallRPCConn(callCtx, conn, []byte(req))
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		var dec struct {
			ID     int64             `json:"id"`
			Result map[string]string `json:"result"`
		}
		if err := json.Unmarshal(resp, &dec); err != nil || dec.ID != id || dec.Result["echo"] != method {
			t.rpcMismatch.Add(1)
			return wslBridgePromoReply{OK: false, Error: "rpc response mismatch"}
		}
		return wslBridgePromoReply{OK: true}

	case "exact_max":
		prefix := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"exact_echo","params":"`, id)
		suffix := `"}`
		padLen := wslPromoFrameLimit - len(prefix) - len(suffix)
		req := prefix + strings.Repeat("a", padLen) + suffix
		resp, err := wslbridge.CallRPCConn(callCtx, conn, []byte(req))
		if err != nil {
			return wslBridgePromoReply{OK: false, ExactBoundaryOK: false, Error: err.Error()}
		}
		if string(resp) != req {
			return wslBridgePromoReply{OK: false, ExactBoundaryOK: false, Error: "exact_max echo mismatch"}
		}
		return wslBridgePromoReply{OK: true, ExactBoundaryOK: true}

	case "over_max":
		prefix := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"op.over","params":"`, id)
		suffix := `"}`
		padLen := wslPromoFrameLimit + 32 - len(prefix) - len(suffix)
		req := prefix + strings.Repeat("b", padLen) + suffix
		resp, err := wslbridge.CallRPCConn(callCtx, conn, []byte(req))
		if err != nil {
			return wslBridgePromoReply{OK: true, Detail: "err:" + err.Error()}
		}
		if strings.Contains(string(resp), "exceeds max size") {
			return wslBridgePromoReply{OK: true, Detail: "jsonrpc_oversize_error"}
		}
		return wslBridgePromoReply{OK: false, Detail: "unexpected response to over_max"}

	case "handler_err":
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"fail","params":{}}`, id)
		resp, err := wslbridge.CallRPCConn(callCtx, conn, []byte(req))
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		if !strings.Contains(string(resp), "intentional handler failure") {
			return wslBridgePromoReply{OK: false, Error: "missing handler error in rpc reply"}
		}
		return wslBridgePromoReply{OK: true}

	case "cancel_ctx":
		cctx, ccancel := context.WithTimeout(ctx, 10*time.Millisecond)
		defer ccancel()
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"slow","params":{}}`, id)
		_, err := wslbridge.CallRPCConn(cctx, conn, []byte(req))
		return wslBridgePromoReply{OK: err != nil, Detail: "canceled"}

	default:
		return wslBridgePromoReply{OK: false, Error: "unknown rpc mode"}
	}
}

func (t *wslBridgePromoTarget) actMCPHTTP(ctx context.Context, mode string) wslBridgePromoReply {
	t.mu.Lock()
	mcpURL := t.mcpURL
	backendURL := t.backend.URL
	t.mu.Unlock()
	if mcpURL == "" {
		return wslBridgePromoReply{OK: false, Error: "bridge closed"}
	}

	switch mode {
	case "auth_ok":
		token := "Bearer tear-session-secret-256"
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", token)
		req.Header.Set("X-Want-Auth", token)
		resp, err := t.httpCli.Do(req)
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		defer resp.Body.Close()
		gotBody, _ := io.ReadAll(resp.Body)
		ok := resp.StatusCode == http.StatusOK && string(gotBody) == body && resp.Header.Get("X-Backend-Auth") == token
		return wslBridgePromoReply{OK: ok, StatusCode: resp.StatusCode}

	case "auth_query":
		token := "Bearer tear-query-token"
		body := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL+"?sessionId=s42&mode=stream", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", token)
		req.Header.Set("X-Want-Auth", token)
		req.Header.Set("X-Want-Query", "sessionId=s42&mode=stream")
		resp, err := t.httpCli.Do(req)
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		gotQ := resp.Header.Get("X-Backend-Query")
		return wslBridgePromoReply{
			OK:         resp.StatusCode == http.StatusOK && gotQ == "sessionId=s42&mode=stream",
			StatusCode: resp.StatusCode,
			Detail:     "backend_query=" + gotQ,
		}

	case "bad_origin":
		target := mcpURL
		if t.bug == "wslbridge-plant-bug" {
			target = backendURL + "/ade/mcp"
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(`{}`))
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("X-Expect-Blocked", "1")
		resp, err := t.httpCli.Do(req)
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		return wslBridgePromoReply{OK: true, StatusCode: resp.StatusCode}

	case "bad_host":
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, strings.NewReader(`{}`))
		req.Host = "evil.example:9999"
		req.Header.Set("X-Expect-Blocked", "1")
		resp, err := t.httpCli.Do(req)
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		return wslBridgePromoReply{OK: true, StatusCode: resp.StatusCode}

	case "oversize":
		big := bytes.Repeat([]byte("a"), wslbridge.MaxMCPBodySize+1)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(big))
		req.Header.Set("X-Expect-Blocked", "1")
		resp, err := t.httpCli.Do(req)
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		return wslBridgePromoReply{OK: true, StatusCode: resp.StatusCode}

	default:
		return wslBridgePromoReply{OK: false, Error: "unknown mcp mode"}
	}
}

func (t *wslBridgePromoTarget) actMuxOversizeResp(mode string) wslBridgePromoReply {
	const limit = 256
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	clientMux := wslbridge.NewMuxWithLimit(s2cR, c2sW, limit)
	serverMux := wslbridge.NewMuxWithLimit(c2sR, s2cW, limit)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var handler wslbridge.FrameHandler
	switch mode {
	case "oversize_payload":
		handler = func(_ context.Context, _ wslbridge.Frame) (wslbridge.Frame, error) {
			return wslbridge.Frame{Type: wslbridge.FrameRPCResp, Payload: bytes.Repeat([]byte("x"), limit+64)}, nil
		}
	case "oversize_err_msg":
		handler = func(_ context.Context, _ wslbridge.Frame) (wslbridge.Frame, error) {
			return wslbridge.Frame{}, errors.New(strings.Repeat("E", limit+128))
		}
	case "invalid_resp_type":
		handler = func(_ context.Context, _ wslbridge.Frame) (wslbridge.Frame, error) {
			return wslbridge.Frame{Type: wslbridge.FrameType(99), Payload: []byte("bad")}, nil
		}
	default:
		return wslBridgePromoReply{OK: false, Error: "unknown oversize_resp mode"}
	}

	cDone := make(chan error, 1)
	sDone := make(chan error, 1)
	go func() { cDone <- clientMux.Serve(ctx, nil) }()
	go func() { sDone <- serverMux.Serve(ctx, handler) }()

	callCtx, callCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer callCancel()
	_, callErr := clientMux.Call(callCtx, wslbridge.FrameRPCReq, []byte("ping"))

	cancel()
	_ = clientMux.Close()
	_ = serverMux.Close()
	<-cDone
	<-sDone

	if errors.Is(callErr, context.DeadlineExceeded) {
		return wslBridgePromoReply{OK: false, Deadlocked: true, Error: "caller hung waiting for response"}
	}
	if errors.Is(callErr, wslbridge.ErrRemoteError) {
		return wslBridgePromoReply{OK: true, Detail: "remote_error_returned"}
	}
	return wslBridgePromoReply{OK: false, Error: fmt.Sprintf("unexpected callErr: %v", callErr)}
}

func (t *wslBridgePromoTarget) actMuxSaturateClose() wslBridgePromoReply {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	serverMux := wslbridge.NewMuxWithLimit(c2sR, s2cW, 1024)

	outerCtx, outerCancel := context.WithCancel(context.Background())
	defer outerCancel()

	var started atomic.Int32
	var activeHandlers atomic.Int32
	allStarted := make(chan struct{})

	handler := func(hctx context.Context, _ wslbridge.Frame) (wslbridge.Frame, error) {
		activeHandlers.Add(1)
		defer activeHandlers.Add(-1)
		if started.Add(1) == 64 {
			close(allStarted)
		}
		<-hctx.Done()
		return wslbridge.Frame{}, hctx.Err()
	}

	serveDone := make(chan error, 1)
	go func() { serveDone <- serverMux.Serve(outerCtx, handler) }()
	go func() { _, _ = io.Copy(io.Discard, s2cR) }()

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for i := uint64(1); i <= 65; i++ {
			if err := wslbridge.WriteFrame(c2sW, wslbridge.Frame{
				Version:  wslbridge.ProtocolVersion,
				Type:     wslbridge.FrameRPCReq,
				StreamID: i,
				Payload:  []byte("x"),
			}, 1024); err != nil {
				return
			}
		}
	}()

	select {
	case <-allStarted:
	case <-time.After(1 * time.Second):
		outerCancel()
		_ = serverMux.Close()
		_ = c2sW.Close()
		_ = s2cR.Close()
		<-serveDone
		return wslBridgePromoReply{OK: false, Error: "did not reach 64 handlers"}
	}
	select {
	case <-writeDone:
	case <-time.After(100 * time.Millisecond):
	}
	time.Sleep(5 * time.Millisecond)

	_ = serverMux.Close()

	deadlocked := false
	select {
	case <-serveDone:
	case <-time.After(300 * time.Millisecond):
		deadlocked = true
		t.serveDeadlocks.Add(1)
		outerCancel()
		_ = c2sW.Close()
		_ = s2cR.Close()
		<-serveDone
	}
	_ = c2sW.Close()
	_ = s2cR.Close()
	<-writeDone

	leaked := int(activeHandlers.Load())
	if leaked > 0 {
		t.handlerLeaks.Add(int64(leaked))
	}
	return wslBridgePromoReply{
		OK:             !deadlocked && leaked == 0,
		Deadlocked:     deadlocked,
		HandlersLeaked: leaked,
	}
}

type wslSyncReplyEOFWriter struct {
	buf       bytes.Buffer
	needBytes int
	s2cW      *io.PipeWriter
	serveDone <-chan error
	triggered bool
}

func (w *wslSyncReplyEOFWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	if !w.triggered && w.buf.Len() >= w.needBytes {
		w.triggered = true
		req, err := wslbridge.ReadFrame(bytes.NewReader(w.buf.Bytes()), 1024)
		if err == nil {
			_ = wslbridge.WriteFrame(w.s2cW, wslbridge.Frame{
				Version:  wslbridge.ProtocolVersion,
				Type:     wslbridge.FrameRPCResp,
				StreamID: req.StreamID,
				Payload:  []byte("ok"),
			}, 1024)
			_ = w.s2cW.Close()
			<-w.serveDone
		}
	}
	return len(p), nil
}

func (t *wslBridgePromoTarget) actMuxReplyThenEOF() wslBridgePromoReply {
	dropped := 0
	for iter := 0; iter < 16; iter++ {
		s2cR, s2cW := io.Pipe()
		serveDone := make(chan error, 1)
		sw := &wslSyncReplyEOFWriter{needBytes: 16, s2cW: s2cW, serveDone: serveDone}
		client := wslbridge.NewMuxWithLimit(s2cR, sw, 1024)
		ctx, cancel := context.WithCancel(context.Background())

		go func() { serveDone <- client.Serve(ctx, nil) }()

		resp, err := client.Call(ctx, wslbridge.FrameRPCReq, []byte("hi"))
		if err != nil || string(resp.Payload) != "ok" {
			dropped++
		}
		cancel()
		_ = client.Close()
		_ = s2cW.Close()
		_ = s2cR.Close()
	}
	return wslBridgePromoReply{OK: dropped == 0, Detail: fmt.Sprintf("dropped=%v", dropped > 0)}
}

func (t *wslBridgePromoTarget) actMuxCloseNetPipe() wslBridgePromoReply {
	c1, c2 := net.Pipe()
	defer c2.Close()
	m := wslbridge.NewMux(c1, c1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- m.Serve(ctx, nil) }()
	time.Sleep(2 * time.Millisecond)
	_ = m.Close()

	select {
	case err := <-done:
		if err != nil {
			return wslBridgePromoReply{OK: false, ServeErr: err.Error()}
		}
		return wslBridgePromoReply{OK: true}
	case <-time.After(500 * time.Millisecond):
		cancel()
		<-done
		return wslBridgePromoReply{OK: false, Deadlocked: true}
	}
}

func wslHasDoubleSlashToken(wslenv string) bool {
	if wslenv == "" {
		return false
	}
	for _, tok := range strings.Split(wslenv, ":") {
		if strings.Count(tok, "/") > 1 {
			return true
		}
	}
	return false
}

func (t *wslBridgePromoTarget) actCheckWSLENV(mode string) wslBridgePromoReply {
	switch mode {
	case "normal_single_slash":
		base := []string{"FOO=1", "WSLENV=USER_KEEP/u"}
		orig := slices.Clone(base)
		applied := wslbridge.ApplyWSLENV(base, []wslbridge.WSLENVEntry{
			{Name: "NEOWARP_CLI_PATH", Value: `D:\dev\NeoWarp\neowarpd.exe`, Flags: "/p/u"},
			{Name: "NEOWARP_SESSION_ID", Value: "s-1", Flags: "/u"},
			{Name: "NEOWARP_EMPTY", Value: "", Flags: "/u"},
		})
		mutated := !slices.Equal(base, orig)
		wslenv := ""
		wslCount := 0
		hasEmpty := false
		for _, kv := range applied {
			k, v, _ := strings.Cut(kv, "=")
			if strings.EqualFold(k, "WSLENV") {
				wslenv = v
				wslCount++
			}
			if strings.EqualFold(k, "NEOWARP_EMPTY") {
				hasEmpty = true
			}
		}
		if t.bug == "wslbridge-plant-bug" {
			wslenv += ":PLANTED/p/u"
		}
		doubleSlash := wslHasDoubleSlashToken(wslenv)
		missingUser := !strings.Contains(wslenv, "USER_KEEP/u")
		return wslBridgePromoReply{
			OK:               !mutated && !doubleSlash && !missingUser && !hasEmpty && wslCount == 1,
			MutatedBase:      mutated,
			DoubleSlashFound: doubleSlash,
			MissingUserKey:   missingUser,
			StaleEntryFound:  hasEmpty,
			DuplicateWSLENV:  wslCount != 1,
			Detail:           wslenv,
		}

	case "existing_double_slash":
		got := wslbridge.BuildWSLENV("USER_BAD/p/u:USER_KEEP/u", []wslbridge.WSLENVEntry{
			{Name: "NEOWARP_TAB_ID", Value: "tab-1", Flags: "/u"},
		})
		return wslBridgePromoReply{
			OK:               !wslHasDoubleSlashToken(got),
			DoubleSlashFound: wslHasDoubleSlashToken(got),
			MissingUserKey:   !strings.Contains(got, "USER_KEEP/u"),
			Detail:           got,
		}

	case "duplicate_wslenv_in_base":
		base := []string{"WSLENV=USER_A/u", "wslenv=USER_B/u", "FOO=1"}
		applied := wslbridge.ApplyWSLENV(base, []wslbridge.WSLENVEntry{
			{Name: "NEOWARP_TAB_ID", Value: "tab-1", Flags: "u"},
		})
		wslenv := ""
		wslCount := 0
		for _, kv := range applied {
			k, v, _ := strings.Cut(kv, "=")
			if strings.EqualFold(k, "WSLENV") {
				wslenv = v
				wslCount++
			}
		}
		missingUser := !strings.Contains(wslenv, "USER_A/u") || !strings.Contains(wslenv, "USER_B/u")
		return wslBridgePromoReply{
			OK:              !missingUser && wslCount == 1 && !wslHasDoubleSlashToken(wslenv),
			MissingUserKey:  missingUser,
			DuplicateWSLENV: wslCount != 1,
			Detail:          wslenv,
		}

	case "stale_unset_in_shell_wslenv":
		got, err := shell.BuildWSLENV(
			[]shell.WSLENVEntry{
				{Name: "TERM_PROGRAM", Flags: "u"},
				{Name: "NEOWARP_INITIAL_CWD", Flags: "pu"},
			},
			map[string]string{"TERM_PROGRAM": "NeoWarp"},
			"NEOWARP_INITIAL_CWD/pu:USER_KEEP/u",
		)
		if err != nil {
			return wslBridgePromoReply{OK: false, Error: err.Error()}
		}
		stale := strings.Contains(got, "NEOWARP_INITIAL_CWD")
		return wslBridgePromoReply{
			OK:              !stale && strings.Contains(got, "USER_KEEP/u"),
			StaleEntryFound: stale,
			MissingUserKey:  !strings.Contains(got, "USER_KEEP/u"),
			Detail:          got,
		}

	case "apply_empty_clears_stale":
		base := []string{"NEOWARP_STALE=old", "WSLENV=NEOWARP_STALE/u:USER_KEEP/u"}
		applied := wslbridge.ApplyWSLENV(base, []wslbridge.WSLENVEntry{
			{Name: "NEOWARP_STALE", Value: "", Flags: "u"},
		})
		wslenv := ""
		hasStaleVar := false
		for _, kv := range applied {
			k, v, _ := strings.Cut(kv, "=")
			if strings.EqualFold(k, "WSLENV") {
				wslenv = v
			}
			if strings.EqualFold(k, "NEOWARP_STALE") {
				hasStaleVar = true
			}
		}
		staleInWSLENV := strings.Contains(wslenv, "NEOWARP_STALE")
		return wslBridgePromoReply{
			OK:              !staleInWSLENV && !hasStaleVar,
			StaleEntryFound: staleInWSLENV || hasStaleVar,
			Detail:          wslenv,
		}

	default:
		return wslBridgePromoReply{OK: false, Error: "unknown wslenv mode"}
	}
}

func (t *wslBridgePromoTarget) actCheckBridgeCmd(mode string) wslBridgePromoReply {
	stoppedProbe := wslbridge.DistroStateProbeFunc(func(_ context.Context, _ string) (wslbridge.DistroState, error) {
		return wslbridge.DistroStateStopped, nil
	})
	runningProbe := wslbridge.DistroStateProbeFunc(func(_ context.Context, _ string) (wslbridge.DistroState, error) {
		return wslbridge.DistroStateRunning, nil
	})

	switch mode {
	case "gate_stopped":
		allow, err := wslbridge.ShouldSpawnBridge(context.Background(), stoppedProbe, "Ubuntu-24.04", true)
		return wslBridgePromoReply{OK: err == nil, Allowed: allow}
	case "gate_running":
		allow, err := wslbridge.ShouldSpawnBridge(context.Background(), runningProbe, "Ubuntu-24.04", true)
		return wslBridgePromoReply{OK: err == nil, Allowed: allow}
	case "nogate_stopped":
		allow, err := wslbridge.ShouldSpawnBridge(context.Background(), stoppedProbe, "Ubuntu-24.04", false)
		return wslBridgePromoReply{OK: err == nil, Allowed: allow}
	case "safe_dir":
		cmd, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/home/u/.local/bin/bridge", t.dir)
		return wslBridgePromoReply{OK: err == nil && cmd != nil && cmd.Dir == t.dir, CmdAccepted: err == nil}
	case "wsl_dollar_dir":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/home/u/bridge", `\\wsl$\Ubuntu-24.04\home\u`)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	case "wsl_localhost_dir":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/home/u/bridge", `\\wsl.localhost\Ubuntu-24.04\home\u`)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	case "ext_unc_q_dir":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/home/u/bridge", `\\?\UNC\wsl.localhost\Ubuntu-24.04\home`)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	case "ext_unc_dot_dir":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/home/u/bridge", `\\.\UNC\wsl.localhost\Ubuntu-24.04\home`)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	case "ext_unc_dot_dollar_dir":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/home/u/bridge", `\\.\UNC\wsl$\Ubuntu-24.04\home`)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	case "mnt_bin":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/mnt/c/bridge", t.dir)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	case "dotdot_mnt_bin":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "/usr/../mnt/c/bridge", t.dir)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	case "double_slash_mnt_bin":
		_, err := wslbridge.BuildWSLBridgeCommand("Ubuntu-24.04", "//mnt/c/bridge", t.dir)
		return wslBridgePromoReply{OK: true, CmdAccepted: err == nil}
	default:
		return wslBridgePromoReply{OK: false, Error: "unknown bridge_cmd mode"}
	}
}

func (t *wslBridgePromoTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	alive := t.alive
	t.mu.Unlock()
	return wslBridgePromoSnap{
		Alive:                 alive,
		BlockedReachedBackend: t.blockedReachedBackend.Load(),
		OriginLeaked:          t.originLeaked.Load(),
		AuthMismatch:          t.authMismatch.Load(),
		QueryDropped:          t.queryDropped.Load(),
		RPCMismatch:           t.rpcMismatch.Load(),
		ServeDeadlocks:        t.serveDeadlocks.Load(),
		HandlerLeaks:          t.handlerLeaks.Load(),
	}, nil
}

func (t *wslBridgePromoTarget) Close() error {
	_, _ = t.stopBridgePair()
	if t.httpCli != nil {
		t.httpCli.CloseIdleConnections()
	}
	if t.backend != nil {
		t.backend.Close()
		t.backend = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
