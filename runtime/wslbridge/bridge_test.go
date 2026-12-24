package wslbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pipeAddr string

func (a pipeAddr) Network() string { return "mem" }
func (a pipeAddr) String() string  { return string(a) }

type memListener struct {
	addr   pipeAddr
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newMemListener(name string) *memListener {
	return &memListener{
		addr:   pipeAddr(name),
		ch:     make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *memListener) Addr() net.Addr { return l.addr }

func (l *memListener) Dial(ctx context.Context) (net.Conn, error) {
	clientConn, serverConn := net.Pipe()
	select {
	case l.ch <- serverConn:
		return clientConn, nil
	case <-l.closed:
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, ctx.Err()
	}
}

func TestEndToEndBridgeConcurrentRPCAndMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		gotAuth   atomic.Value
		gotOrigin atomic.Value
		mcpCalls  atomic.Int32
	)
	localMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcpCalls.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		gotOrigin.Store(r.Header.Get("Origin"))
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-NeoWarp-Bridge", "ok")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer localMCP.Close()

	mcpHandler, err := NewLoopbackMCPHandler(localMCP.URL+"/ade/mcp", localMCP.Client())
	if err != nil {
		t.Fatalf("NewLoopbackMCPHandler failed: %v", err)
	}

	const workers = 6
	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		barrierCh   = make(chan struct{})
		arrived     atomic.Int32
	)
	rpcHandler := func(ctx context.Context, reqPayload []byte) ([]byte, error) {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if arrived.Add(1) == workers {
			close(barrierCh)
		}
		select {
		case <-barrierCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(reqPayload, &req); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"echo": req.Method},
		})
	}

	g2hR, g2hW := io.Pipe()
	h2gR, h2gW := io.Pipe()
	readyR, readyW := io.Pipe()

	host := NewHostBridge(g2hR, h2gW, HostConfig{
		RPCHandler: rpcHandler,
		MCPHandler: mcpHandler,
	})

	sockPath := filepath.Join(t.TempDir(), "bridge.sock")
	var memLn *memListener
	guestCfg := GuestConfig{
		SocketPath:    sockPath,
		MCPListenAddr: "127.0.0.1:0",
		ReadyWriter:   readyW,
	}
	if probeLn, err := listenUnixSocket(sockPath); err == nil {
		_ = probeLn.Close()
	} else {
		memLn = newMemListener(sockPath)
		guestCfg.RPCListener = memLn
	}

	guest := NewGuestBridge(h2gR, g2hW, guestCfg)

	hostDone := make(chan error, 1)
	go func() { hostDone <- host.Serve(ctx) }()

	guestDone := make(chan error, 1)
	go func() {
		defer readyW.Close()
		guestDone <- guest.Serve(ctx)
	}()

	readyInfo, err := ReadReadyInfo(readyR)
	if err != nil {
		t.Fatalf("ReadReadyInfo failed: %v", err)
	}
	if readyInfo.UnixSocket == "" || !strings.HasPrefix(readyInfo.MCPURL, "http://127.0.0.1:") {
		t.Fatalf("unexpected ReadyInfo: %+v", readyInfo)
	}
	if !strings.HasSuffix(readyInfo.MCPURL, "/ade/mcp") {
		t.Fatalf("MCPURL missing /ade/mcp suffix: %q", readyInfo.MCPURL)
	}

	if err := host.Ping(ctx); err != nil {
		t.Fatalf("host.Ping failed: %v", err)
	}

	var rpcWG sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 1; i <= workers; i++ {
		rpcWG.Add(1)
		go func(id int) {
			defer rpcWG.Done()
			reqBody := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"op.%d","params":{}}`, id, id)
			var resp []byte
			var callErr error
			if memLn != nil {
				conn, dialErr := memLn.Dial(ctx)
				if dialErr != nil {
					errCh <- dialErr
					return
				}
				defer conn.Close()
				resp, callErr = CallRPCConn(ctx, conn, []byte(reqBody))
			} else {
				resp, callErr = CallUnixRPC(ctx, readyInfo.UnixSocket, []byte(reqBody))
			}
			if callErr != nil {
				errCh <- callErr
				return
			}
			var decoded struct {
				ID     int               `json:"id"`
				Result map[string]string `json:"result"`
			}
			if err := json.Unmarshal(resp, &decoded); err != nil {
				errCh <- fmt.Errorf("decode rpc response %q: %w", string(resp), err)
				return
			}
			wantMethod := fmt.Sprintf("op.%d", id)
			if decoded.ID != id || decoded.Result["echo"] != wantMethod {
				errCh <- fmt.Errorf("id=%d echo=%q, want %d/%q", decoded.ID, decoded.Result["echo"], id, wantMethod)
			}
		}(i)
	}
	rpcWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent RPC failed: %v", err)
	}
	if maxInFlight.Load() < workers {
		t.Fatalf("expected %d concurrent in-flight RPCs, observed max %d", workers, maxInFlight.Load())
	}

	mcpReqBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, readyInfo.MCPURL, strings.NewReader(mcpReqBody))
	if err != nil {
		t.Fatalf("new http request: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer test-session-token-256")

	httpResp, err := (&http.Client{Timeout: 5 * time.Second}).Do(httpReq)
	if err != nil {
		t.Fatalf("HTTP POST /ade/mcp failed: %v", err)
	}
	defer httpResp.Body.Close()
	respBytes, err := io.ReadAll(httpResp.Body)
	if err != nil {
		t.Fatalf("read mcp response: %v", err)
	}
	if httpResp.StatusCode != http.StatusOK {
		t.Fatalf("MCP status = %d, want 200 (body=%s)", httpResp.StatusCode, string(respBytes))
	}
	if string(respBytes) != mcpReqBody {
		t.Fatalf("MCP body = %q, want %q", string(respBytes), mcpReqBody)
	}
	if httpResp.Header.Get("X-NeoWarp-Bridge") != "ok" {
		t.Fatalf("missing response header X-NeoWarp-Bridge")
	}
	if gotAuth.Load() != "Bearer test-session-token-256" {
		t.Fatalf("host Authorization = %v, want Bearer token", gotAuth.Load())
	}
	if gotOrigin.Load() != "" {
		t.Fatalf("host Origin = %v, want empty", gotOrigin.Load())
	}
	if mcpCalls.Load() != 1 {
		t.Fatalf("expected 1 MCP backend call, got %d", mcpCalls.Load())
	}

	cancel()
	_ = guest.Close()
	_ = host.Close()

	if err := <-guestDone; err != nil {
		t.Fatalf("guest.Serve teardown error: %v", err)
	}
	if err := <-hostDone; err != nil {
		t.Fatalf("host.Serve teardown error: %v", err)
	}
}

func TestMCPSecurityGuards(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var backendHits atomic.Int32
	mcpHandler := func(ctx context.Context, req MCPRequestPayload) (MCPResponsePayload, error) {
		backendHits.Add(1)
		return MCPResponsePayload{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
	}

	g2hR, g2hW := io.Pipe()
	h2gR, h2gW := io.Pipe()

	host := NewHostBridge(g2hR, h2gW, HostConfig{MCPHandler: mcpHandler})
	memLn := newMemListener("security-test")
	guest := NewGuestBridge(h2gR, g2hW, GuestConfig{
		RPCListener:   memLn,
		MCPListenAddr: "127.0.0.1:0",
		ReadyWriter:   io.Discard,
	})

	go func() { _ = host.Serve(ctx) }()
	go func() { _ = guest.Serve(ctx) }()

	select {
	case <-guest.ReadyCh():
	case <-ctx.Done():
		t.Fatal("timed out waiting for guest ready")
	}

	client := &http.Client{Timeout: 5 * time.Second}
	originReq, err := http.NewRequestWithContext(ctx, http.MethodPost, guest.Ready().MCPURL, strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("new origin request: %v", err)
	}
	originReq.Header.Set("Origin", "https://evil.example")
	originResp, err := client.Do(originReq)
	if err != nil {
		t.Fatalf("origin request failed: %v", err)
	}
	originResp.Body.Close()
	if originResp.StatusCode != http.StatusForbidden {
		t.Fatalf("Origin header status = %d, want 403", originResp.StatusCode)
	}

	hostReq, err := http.NewRequestWithContext(ctx, http.MethodPost, guest.Ready().MCPURL, strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("new bad host request: %v", err)
	}
	hostReq.Host = "evil.example:9999"
	hostResp, err := client.Do(hostReq)
	if err != nil {
		t.Fatalf("bad host request failed: %v", err)
	}
	hostResp.Body.Close()
	if hostResp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-loopback Host status = %d, want 403", hostResp.StatusCode)
	}

	oversizeBody := bytes.Repeat([]byte("a"), MaxMCPBodySize+1)
	bigReq, err := http.NewRequestWithContext(ctx, http.MethodPost, guest.Ready().MCPURL, bytes.NewReader(oversizeBody))
	if err != nil {
		t.Fatalf("new oversize request: %v", err)
	}
	bigResp, err := client.Do(bigReq)
	if err != nil {
		t.Fatalf("oversize request failed: %v", err)
	}
	bigResp.Body.Close()
	if bigResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize MCP body status = %d, want 413", bigResp.StatusCode)
	}

	rawOriginPayload, _ := json.Marshal(MCPRequestPayload{
		Method:  http.MethodPost,
		Path:    "/ade/mcp",
		Headers: map[string][]string{"Origin": {"https://bypass.example"}},
	})
	hostFrame, err := host.handleFrame(ctx, Frame{Type: FrameMCPReq, StreamID: 9, Payload: rawOriginPayload})
	if err != nil {
		t.Fatalf("host.handleFrame direct origin check error: %v", err)
	}
	var directResp MCPResponsePayload
	if err := json.Unmarshal(hostFrame.Payload, &directResp); err != nil {
		t.Fatalf("unmarshal direct origin response: %v", err)
	}
	if directResp.StatusCode != http.StatusForbidden {
		t.Fatalf("host defense-in-depth Origin status = %d, want 403", directResp.StatusCode)
	}
	if backendHits.Load() != 0 {
		t.Fatalf("backend should never be invoked on rejected requests, got %d hits", backendHits.Load())
	}

	if _, err := NewLoopbackMCPHandler("http://example.com/ade/mcp", nil); !errors.Is(err, ErrNonLoopbackTarget) {
		t.Fatalf("expected ErrNonLoopbackTarget, got %v", err)
	}

	cancel()
	_ = guest.Close()
	_ = host.Close()
}

func TestOversizedFrameRejection(t *testing.T) {
	var buf bytes.Buffer
	oversized := make([]byte, MaxFrameSize+1)
	err := WriteFrame(&buf, Frame{Version: ProtocolVersion, Type: FrameRPCReq, StreamID: 1, Payload: oversized}, 0)
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("WriteFrame oversized err = %v, want ErrFrameTooLarge", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("WriteFrame wrote %d bytes for oversized frame", buf.Len())
	}

	var rawHdr [frameHeaderSize]byte
	rawHdr[0] = ProtocolVersion
	rawHdr[1] = byte(FrameRPCReq)
	binary.BigEndian.PutUint64(rawHdr[2:10], 7)
	binary.BigEndian.PutUint32(rawHdr[10:14], uint32(MaxFrameSize+1))

	_, err = ReadFrame(bytes.NewReader(rawHdr[:]), 0)
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("ReadFrame oversized header err = %v, want ErrFrameTooLarge", err)
	}

	m := NewMux(bytes.NewReader(nil), &bytes.Buffer{})
	if _, err := m.Call(context.Background(), FrameRPCReq, oversized); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("Mux.Call oversized err = %v, want ErrFrameTooLarge", err)
	}
}

func TestBuildWSLENVSingleSlashRules(t *testing.T) {
	got := BuildWSLENV("PATH/l:EXISTING/u", []WSLENVEntry{
		{Name: "NEOWARP_SESSION_ID", Value: "sess-1", Flags: "/u"},
		{Name: "NEOWARP_CLI_PATH", Value: `D:\dev\NeoWarp\neowarpd.exe`, Flags: "/p/u"},
		{Name: "NEOWARP_DIR", Value: `D:\dev\NeoWarp`, Flags: "p"},
		{Name: "NEOWARP_EMPTY", Value: "", Flags: "u"},
		{Name: "existing", Value: "override-attempt", Flags: "pu"},
		{Name: "NEOWARP_SESSION_ID", Value: "duplicate", Flags: "pu"},
	})
	want := "PATH/l:EXISTING/u:NEOWARP_SESSION_ID/u:NEOWARP_CLI_PATH/pu:NEOWARP_DIR/p"
	if got != want {
		t.Fatalf("BuildWSLENV = %q, want %q", got, want)
	}
	for _, token := range strings.Split(got, ":") {
		if strings.Count(token, "/") > 1 {
			t.Fatalf("WSLENV token %q violates single-slash rule", token)
		}
	}

	baseEnv := []string{"FOO=1", "WSLENV=EXISTING/u"}
	applied := ApplyWSLENV(baseEnv, []WSLENVEntry{
		{Name: "NEOWARP_TOKEN", Value: "abc", Flags: "/u"},
		{Name: "NEOWARP_EMPTY", Value: "", Flags: "/u"},
	})
	if len(baseEnv) != 2 || baseEnv[1] != "WSLENV=EXISTING/u" {
		t.Fatalf("ApplyWSLENV mutated caller slice: %v", baseEnv)
	}
	foundToken := false
	foundWSLENV := ""
	for _, kv := range applied {
		if kv == "NEOWARP_TOKEN=abc" {
			foundToken = true
		}
		if strings.HasPrefix(kv, "NEOWARP_EMPTY=") {
			t.Fatalf("ApplyWSLENV must skip empty values, saw %q", kv)
		}
		if strings.HasPrefix(kv, "WSLENV=") {
			foundWSLENV = strings.TrimPrefix(kv, "WSLENV=")
		}
	}
	if !foundToken {
		t.Fatalf("ApplyWSLENV did not include NEOWARP_TOKEN=abc")
	}
	if foundWSLENV != "EXISTING/u:NEOWARP_TOKEN/u" {
		t.Fatalf("ApplyWSLENV WSLENV = %q", foundWSLENV)
	}
}

func TestBuildWSLBridgeCommandAndDistroGate(t *testing.T) {
	safeDir := t.TempDir()
	cmd, err := BuildWSLBridgeCommand("Ubuntu-24.04", "/home/u/.local/lib/neowarp/neowarp-wsl-bridge", safeDir)
	if err != nil {
		t.Fatalf("BuildWSLBridgeCommand failed: %v", err)
	}
	if cmd.Dir != safeDir {
		t.Fatalf("cmd.Dir = %q, want %q", cmd.Dir, safeDir)
	}
	wantArgs := []string{
		"wsl.exe",
		"--distribution", "Ubuntu-24.04",
		"--exec", "/home/u/.local/lib/neowarp/neowarp-wsl-bridge",
		"serve",
	}
	if len(cmd.Args) != len(wantArgs) {
		t.Fatalf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
	}
	for i := range wantArgs {
		if cmd.Args[i] != wantArgs[i] {
			t.Fatalf("cmd.Args[%d] = %q, want %q", i, cmd.Args[i], wantArgs[i])
		}
	}
	assertHiddenWindowAttr(t, cmd)

	unsafeDirs := []string{
		"",
		`\\wsl$\Ubuntu-24.04\home\user\repo`,
		`\\wsl.localhost\Ubuntu-24.04\home\user\repo`,
		`//wsl.localhost/Ubuntu-24.04/home/user/repo`,
		`\\?\UNC\wsl.localhost\Ubuntu-24.04\repo`,
	}
	for _, dir := range unsafeDirs {
		if _, err := BuildWSLBridgeCommand("Ubuntu-24.04", "/usr/local/bin/bridge", dir); !errors.Is(err, ErrUnsafeWorkingDir) {
			t.Fatalf("dir %q err = %v, want ErrUnsafeWorkingDir", dir, err)
		}
	}
	if _, err := BuildWSLBridgeCommand("Ubuntu-24.04", "/mnt/c/bridge", safeDir); !errors.Is(err, ErrInvalidGuestBinary) {
		t.Fatalf("expected ErrInvalidGuestBinary for /mnt/ path, got %v", err)
	}

	probeCalls := 0
	stoppedProbe := DistroStateProbeFunc(func(ctx context.Context, distro string) (DistroState, error) {
		probeCalls++
		return DistroStateStopped, nil
	})
	allow, err := ShouldSpawnBridge(context.Background(), stoppedProbe, "Ubuntu-24.04", true)
	if err != nil || allow {
		t.Fatalf("gateSpawns=true on stopped distro: allow=%v err=%v, want false/nil", allow, err)
	}
	if probeCalls != 1 {
		t.Fatalf("expected 1 probe call, got %d", probeCalls)
	}

	runningProbe := DistroStateProbeFunc(func(ctx context.Context, distro string) (DistroState, error) {
		return DistroStateRunning, nil
	})
	allow, err = ShouldSpawnBridge(context.Background(), runningProbe, "Ubuntu-24.04", true)
	if err != nil || !allow {
		t.Fatalf("gateSpawns=true on running distro: allow=%v err=%v, want true/nil", allow, err)
	}
}

func TestFeedCtrlAndPushFrames(t *testing.T) {
	hostToGuestR, hostToGuestW := io.Pipe()
	guestToHostR, guestToHostW := io.Pipe()

	pushCh := make(chan FeedPushPayload, 1)
	onCloseCh := make(chan struct{}, 1)

	host := NewHostBridge(guestToHostR, hostToGuestW, HostConfig{
		FeedPushHandler: func(p FeedPushPayload) {
			pushCh <- p
		},
	})
	guest := NewGuestBridge(hostToGuestR, guestToHostW, GuestConfig{
		RPCListener: newMemListener("rpc"),
		MCPListener: newMemListener("mcp"),
		ReadyWriter: io.Discard,
		FeedCtrlHandler: func(_ context.Context, req FeedCtrlRequest) (FeedCtrlResponse, error) {
			return FeedCtrlResponse{OK: true, Result: []byte(`{"op":"` + req.Op + `"}`)}, nil
		},
		OnClose: func() {
			select {
			case onCloseCh <- struct{}{}:
			default:
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = host.Serve(ctx) }()
	go func() { _ = guest.Serve(ctx) }()

	select {
	case <-guest.ReadyCh():
	case <-time.After(2 * time.Second):
		t.Fatal("guest bridge not ready")
	}

	resp, err := host.CallFeedCtrl(ctx, FeedCtrlRequest{Op: "status", FeedID: "s:a:mon"})
	if err != nil || !resp.OK || string(resp.Result) != `{"op":"status"}` {
		t.Fatalf("CallFeedCtrl = (%+v, %v)", resp, err)
	}
	if err := guest.PushFeed(FeedPushPayload{FeedID: "s:a:mon", Seq: 7, Data: []byte(`{"loss":0.2}`)}); err != nil {
		t.Fatalf("PushFeed: %v", err)
	}
	select {
	case got := <-pushCh:
		if got.FeedID != "s:a:mon" || got.Seq != 7 {
			t.Fatalf("unexpected push payload: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for feed push")
	}

	_ = host.Close()
	select {
	case <-onCloseCh:
	case <-time.After(2 * time.Second):
		t.Fatal("guest OnClose was not invoked after host close")
	}
}
