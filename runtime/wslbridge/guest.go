package wslbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxUnixSocketPathLen = 90
	defaultMCPListenAddr = "127.0.0.1:0"
)

type FeedCtrlHandler func(ctx context.Context, req FeedCtrlRequest) (FeedCtrlResponse, error)

type GuestConfig struct {
	SocketPath      string
	MCPListenAddr   string
	ReadyWriter     io.Writer
	RPCListener     net.Listener
	MCPListener     net.Listener
	MaxFrameSize    int
	FeedCtrlHandler FeedCtrlHandler
	OnClose         func()
}

// GuestBridge bridges a 0600 Unix NDJSON RPC socket and 127.0.0.1 /ade/mcp endpoint over a stdio Mux.
type GuestBridge struct {
	mux *Mux
	cfg GuestConfig

	mu      sync.Mutex
	ready   ReadyInfo
	readyCh chan struct{}
	once    sync.Once
}

func NewGuestBridge(r io.Reader, w io.Writer, cfg GuestConfig) *GuestBridge {
	return &GuestBridge{
		mux:     NewMuxWithLimit(r, w, cfg.MaxFrameSize),
		cfg:     cfg,
		readyCh: make(chan struct{}),
	}
}

// DefaultGuestSocketPath uses $XDG_RUNTIME_DIR/neowarp/bridge.sock if within sun_path limits, else /tmp/nw-wsl-<uid>/bridge.sock.
func DefaultGuestSocketPath() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		candidate := filepath.Join(xdg, "neowarp", "bridge.sock")
		if len(candidate) <= maxUnixSocketPathLen {
			return candidate
		}
	}
	uid := os.Getuid()
	if uid < 0 {
		uid = 0
	}
	return fmt.Sprintf("/tmp/nw-wsl-%d/bridge.sock", uid)
}

func (g *GuestBridge) Ready() ReadyInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ready
}

// ReadyCh closes once both listeners are active and the ready JSON line has been written.
func (g *GuestBridge) ReadyCh() <-chan struct{} {
	return g.readyCh
}

func (g *GuestBridge) Close() error {
	return g.mux.Close()
}

func (g *GuestBridge) PushFeed(payload FeedPushPayload) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("wslbridge: encode feed push: %w", err)
	}
	return g.mux.SendPush(FrameFeedPush, raw)
}

func (g *GuestBridge) handleHostFrame(ctx context.Context, req Frame) (Frame, error) {
	switch req.Type {
	case FramePing:
		return Frame{Type: FramePong, Payload: req.Payload}, nil
	case FrameFeedCtrlReq:
		if g.cfg.FeedCtrlHandler == nil {
			return Frame{}, errors.New("feed control handler unavailable")
		}
		var ctrlReq FeedCtrlRequest
		if err := json.Unmarshal(req.Payload, &ctrlReq); err != nil {
			return Frame{}, fmt.Errorf("decode feed ctrl request: %w", err)
		}
		ctrlResp, err := g.cfg.FeedCtrlHandler(ctx, ctrlReq)
		if err != nil {
			return Frame{}, err
		}
		raw, err := json.Marshal(ctrlResp)
		if err != nil {
			return Frame{}, fmt.Errorf("encode feed ctrl response: %w", err)
		}
		return Frame{Type: FrameFeedCtrlResp, Payload: raw}, nil
	default:
		return Frame{}, fmt.Errorf("%w: %d", ErrInvalidFrameType, req.Type)
	}
}

// Serve binds the Unix RPC socket and loopback MCP server, emits the ready JSON line, and runs until ctx/EOF.
func (g *GuestBridge) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	rpcLn, sockAddr, err := g.openRPCListener()
	if err != nil {
		return err
	}
	defer rpcLn.Close()

	mcpLn, err := g.openMCPListener()
	if err != nil {
		return err
	}
	defer mcpLn.Close()

	info := ReadyInfo{
		UnixSocket: sockAddr,
		MCPURL:     fmt.Sprintf("http://%s/ade/mcp", mcpLn.Addr().String()),
	}

	httpSrv := &http.Server{
		Handler:           http.HandlerFunc(g.handleMCPHTTP),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return runCtx
		},
	}

	var wg sync.WaitGroup

	muxErrCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := g.mux.Serve(runCtx, g.handleHostFrame)
		muxErrCh <- err
		cancel()
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		g.acceptRPCLoop(runCtx, rpcLn)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = httpSrv.Serve(mcpLn)
	}()

	if err := g.emitReady(info); err != nil {
		cancel()
		_ = rpcLn.Close()
		_ = httpSrv.Close()
		_ = g.mux.Close()
		wg.Wait()
		return err
	}

	<-runCtx.Done()

	_ = rpcLn.Close()
	_ = g.mux.Close()
	_ = httpSrv.Close()

	wg.Wait()

	if g.cfg.OnClose != nil {
		g.cfg.OnClose()
	}

	select {
	case err := <-muxErrCh:
		return err
	default:
		return nil
	}
}

func (g *GuestBridge) openRPCListener() (net.Listener, string, error) {
	if g.cfg.RPCListener != nil {
		return g.cfg.RPCListener, g.cfg.RPCListener.Addr().String(), nil
	}
	sockPath := strings.TrimSpace(g.cfg.SocketPath)
	if sockPath == "" {
		sockPath = DefaultGuestSocketPath()
	}
	ln, err := listenUnixSocket(sockPath)
	if err != nil {
		return nil, "", err
	}
	return ln, sockPath, nil
}

func (g *GuestBridge) openMCPListener() (net.Listener, error) {
	if g.cfg.MCPListener != nil {
		return g.cfg.MCPListener, nil
	}
	addr := strings.TrimSpace(g.cfg.MCPListenAddr)
	if addr == "" {
		addr = defaultMCPListenAddr
	}
	if !isLoopbackHost(addr) {
		return nil, fmt.Errorf("%w: %q", ErrNonLoopbackTarget, addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("wslbridge: listen loopback mcp %s: %w", addr, err)
	}
	return ln, nil
}

func (g *GuestBridge) emitReady(info ReadyInfo) error {
	raw, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("wslbridge: encode ready info: %w", err)
	}
	raw = append(raw, '\n')
	w := g.cfg.ReadyWriter
	if w == nil {
		w = os.Stderr
	}
	if err := writeFull(w, raw); err != nil {
		return fmt.Errorf("wslbridge: write ready info: %w", err)
	}
	g.mu.Lock()
	g.ready = info
	g.mu.Unlock()
	g.once.Do(func() { close(g.readyCh) })
	return nil
}

func (g *GuestBridge) acceptRPCLoop(ctx context.Context, ln net.Listener) {
	var connWG sync.WaitGroup
	defer connWG.Wait()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		connWG.Add(1)
		go func(c net.Conn) {
			defer connWG.Done()
			g.handleRPCConn(ctx, c)
		}(conn)
	}
}

func (g *GuestBridge) handleRPCConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	br := bufio.NewReaderSize(conn, 4096)
	for {
		rawLine, tooLong, err := readBoundedNDJSONLine(br, g.mux.maxFrameSize)
		if tooLong {
			errLine := buildJSONRPCErrorLine(nil, ErrFrameTooLarge.Error())
			_ = writeFull(conn, append(errLine, '\n'))
			if err != nil {
				return
			}
			continue
		}
		if err != nil {
			return
		}
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		reqCopy := make([]byte, len(line))
		copy(reqCopy, line)

		respFrame, callErr := g.mux.Call(ctx, FrameRPCReq, reqCopy)
		var out []byte
		if callErr != nil {
			if ctx.Err() != nil || errors.Is(callErr, ErrMuxClosed) {
				return
			}
			out = buildJSONRPCErrorLine(reqCopy, callErr.Error())
		} else {
			out = bytes.TrimRight(respFrame.Payload, "\r\n")
		}
		if err := writeFull(conn, append(out, '\n')); err != nil {
			return
		}
	}
}

func readBoundedNDJSONLine(br *bufio.Reader, maxLen int) ([]byte, bool, error) {
	var buf []byte
	tooLong := false
	drained := 0
	maxDrain := max(maxLen+65536, MaxFrameSize+2)
	for {
		frag, err := br.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) <= maxLen+2 {
				buf = append(buf, frag...)
			} else {
				tooLong = true
				buf = nil
				drained += len(frag)
			}
		} else {
			drained += len(frag)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if err != nil && (!errors.Is(err, io.EOF) || (len(buf) == 0 && !tooLong)) {
				return nil, tooLong, err
			}
			if !tooLong {
				trimmed := bytes.TrimRight(buf, "\r\n")
				if len(trimmed) > maxLen {
					return nil, true, nil
				}
				return trimmed, false, nil
			}
			return nil, true, nil
		}
		if tooLong && drained >= maxDrain {
			return nil, true, bufio.ErrTooLong
		}
	}
}

func buildJSONRPCErrorLine(reqLine []byte, msg string) []byte {
	var envelope struct {
		ID json.RawMessage `json:"id"`
	}
	if len(reqLine) > 0 {
		_ = json.Unmarshal(reqLine, &envelope)
	}
	id := envelope.ID
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	resp := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
	}
	resp.Error.Code = -32000
	resp.Error.Message = msg
	encoded, err := json.Marshal(resp)
	if err != nil {
		return []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"bridge error"}}`)
	}
	return encoded
}

func (g *GuestBridge) handleMCPHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/ade/mcp" {
		http.NotFound(w, r)
		return
	}
	if hasNonEmptyOrigin(r.Header) {
		writeJSONError(w, http.StatusForbidden, "origin header forbidden")
		return
	}
	if !isLoopbackHost(r.Host) {
		writeJSONError(w, http.StatusForbidden, "non-loopback host forbidden")
		return
	}

	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxMCPBodySize+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed reading request body")
		return
	}
	if len(body) > MaxMCPBodySize {
		writeJSONError(w, http.StatusRequestEntityTooLarge, ErrFrameTooLarge.Error())
		return
	}

	reqPayload := MCPRequestPayload{
		Method:  r.Method,
		Path:    r.URL.RequestURI(),
		Headers: sanitizeMCPForwardHeaders(r.Header),
		Body:    body,
	}
	encodedReq, err := json.Marshal(reqPayload)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed encoding mcp request")
		return
	}

	respFrame, err := g.mux.Call(r.Context(), FrameMCPReq, encodedReq)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	var mcpResp MCPResponsePayload
	if err := json.Unmarshal(respFrame.Payload, &mcpResp); err != nil {
		writeJSONError(w, http.StatusBadGateway, "invalid host mcp response")
		return
	}
	for k, vals := range copyResponseHeaders(http.Header(mcpResp.Headers)) {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	status := mcpResp.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if len(mcpResp.Body) > 0 {
		_, _ = w.Write(mcpResp.Body)
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// CallUnixRPC dials a guest Unix socket and exchanges one NDJSON JSON-RPC request/response line.
func CallUnixRPC(ctx context.Context, socketPath string, reqPayload []byte) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(socketPath) == "" {
		socketPath = DefaultGuestSocketPath()
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("wslbridge: dial unix %s: %w", socketPath, err)
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	return CallRPCConn(ctx, conn, reqPayload)
}

// CallRPCConn exchanges one NDJSON JSON-RPC line over conn.
func CallRPCConn(ctx context.Context, conn net.Conn, reqPayload []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(reqPayload)
	if len(trimmed) == 0 {
		return nil, errors.New("wslbridge: empty RPC request")
	}
	if len(trimmed) > MaxFrameSize {
		return nil, fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(trimmed), MaxFrameSize)
	}
	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	line := make([]byte, len(trimmed)+1)
	copy(line, trimmed)
	line[len(trimmed)] = '\n'
	if err := writeFull(conn, line); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), MaxFrameSize+2)
	if !scanner.Scan() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	out := make([]byte, len(scanner.Bytes()))
	copy(out, scanner.Bytes())
	return out, nil
}
