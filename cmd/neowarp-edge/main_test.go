package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wslsp "github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func TestHelperEdgeFeedWorker(t *testing.T) {
	if os.Getenv("NEOWARP_EDGE_FEED_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	w := bufio.NewWriter(os.Stdout)
	_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"method\":\"feed.ready\",\"params\":{\"protocol\":1}}\n")
	_, _ = fmt.Fprintf(
		w,
		"{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":1,\"status\":\"live\",\"metrics\":{\"loss\":0.5,\"pid\":%d}}}\n",
		os.Getpid(),
	)
	_ = w.Flush()

	seq := 1
	for sc.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "feed.poll":
			seq++
			_, _ = fmt.Fprintf(
				w,
				"{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"loss\":0.25,\"pid\":%d}}}\n",
				req.ID, seq, os.Getpid(),
			)
			_ = w.Flush()
		case "feed.shutdown":
			_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"ok\":true}}\n", req.ID)
			_ = w.Flush()
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func edgeRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func startInProcessEdgeServer(t *testing.T, cfg edgeServerConfig) (*edgeServer, ipc.Endpoint) {
	t.Helper()
	ep, err := ipc.NamedEndpoint(cfg.DataDir, "edge-test")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("ipc.Listen: %v", err)
	}
	srv := newEdgeServer(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-done
		srv.Close()
	})
	return srv, ep
}

func TestEdgeDependencyIsolation(t *testing.T) {
	root := edgeRepoRoot(t)
	cmd := exec.Command("go", "list", "-tags", "mygo_nowebview", "-deps", "./cmd/neowarp-edge")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/neowarp-edge failed: %v\n%s", err, string(out))
	}
	forbiddenPrefixes := []string{
		"github.com/Rycen7822/NeoWarp/core/chat",
		"github.com/Rycen7822/NeoWarp/core/bots/service",
		"github.com/Rycen7822/NeoWarp/desktop",
		"github.com/Rycen7822/NeoWarp/runtime/terminal",
		"github.com/Rycen7822/NeoWarp/platform/store",
		"github.com/egoist/mygo",
		"modernc.org/sqlite",
	}
	forbiddenSubstrings := []string{"ghostty", "webview", "webkit"}

	for _, line := range strings.Split(string(out), "\n") {
		dep := strings.TrimSpace(line)
		if dep == "" {
			continue
		}
		for _, pref := range forbiddenPrefixes {
			if dep == pref || strings.HasPrefix(dep, pref+"/") {
				t.Errorf("cmd/neowarp-edge imports forbidden package %s (prefix %s)", dep, pref)
			}
		}
		low := strings.ToLower(dep)
		for _, sub := range forbiddenSubstrings {
			if strings.Contains(low, sub) {
				t.Errorf("cmd/neowarp-edge imports forbidden package %s (contains %s)", dep, sub)
			}
		}
	}
}

func TestEdgeFeedWorkerSurvivesPrimaryDaemonSwap(t *testing.T) {
	dataDir := t.TempDir()
	primaryEP, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	primaryLn, err := ipc.Listen(primaryEP)
	if err != nil {
		t.Fatalf("listen primary #1: %v", err)
	}
	primarySrv1 := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-v1"})
	pCtx1, pCancel1 := context.WithCancel(context.Background())
	pDone1 := make(chan struct{})
	go func() {
		defer close(pDone1)
		_ = primarySrv1.Serve(pCtx1, primaryLn)
	}()

	_, edgeEP := startInProcessEdgeServer(t, edgeServerConfig{
		DataDir:         dataDir,
		Version:         "1.0.0-test",
		PrimaryEndpoint: &primaryEP,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli1, err := ipc.Dial(ctx, edgeEP, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("dial edge #1: %v", err)
	}

	feedID := "b:board-1:metrics"
	spec := home.FeedSpec{
		ID:         feedID,
		Slug:       "metrics",
		Mode:       home.FeedModeRPC,
		WorkingDir: dataDir,
		Command:    []string{os.Args[0], "-test.run=^TestHelperEdgeFeedWorker$"},
		IntervalMS: 200,
		Activation: home.FeedActivationVisible,
		EnvVars:    map[string]string{"NEOWARP_EDGE_FEED_HELPER": "1"},
	}
	if err := cli1.Call(ctx, rpcv1.MethodEdgeFeedRegister, map[string]any{
		"bot_id":     "bot-1",
		"scope":      feeds.ScopeBoard,
		"surface_id": "board-1",
		"spec":       spec,
	}, nil); err != nil {
		t.Fatalf("edge.feed.register: %v", err)
	}

	var st1 feeds.StatusRecord
	if err := cli1.Call(ctx, rpcv1.MethodFeedLeaseAcquire, map[string]any{
		"id":        feedID,
		"client_id": "desktop-1",
		"owner_id":  "board-1",
	}, &st1); err != nil {
		t.Fatalf("feed.lease.acquire: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	var snap1 feeds.Snapshot
	for time.Now().Before(deadline) {
		if err := cli1.Call(ctx, rpcv1.MethodFeedRead, map[string]any{
			"id":      feedID,
			"refresh": true,
		}, &snap1); err == nil && snap1.Seq >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if snap1.Seq < 2 {
		t.Fatalf("expected live feed snapshot seq>=2, got %+v", snap1)
	}
	var stBefore feeds.StatusRecord
	if err := cli1.Call(ctx, rpcv1.MethodFeedStatus, map[string]any{"id": feedID}, &stBefore); err != nil {
		t.Fatalf("feed.status before swap: %v", err)
	}
	if stBefore.PID <= 0 {
		t.Fatalf("expected live feed worker PID > 0, got %+v", stBefore)
	}

	_ = cli1.Close()
	pCancel1()
	_ = primaryLn.Close()
	<-pDone1

	primaryLn2, err := ipc.Listen(primaryEP)
	if err != nil {
		t.Fatalf("listen primary #2: %v", err)
	}
	primarySrv2 := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-v2"})
	pCtx2, pCancel2 := context.WithCancel(context.Background())
	pDone2 := make(chan struct{})
	go func() {
		defer close(pDone2)
		_ = primarySrv2.Serve(pCtx2, primaryLn2)
	}()
	defer func() {
		pCancel2()
		_ = primaryLn2.Close()
		<-pDone2
	}()

	cli2, err := ipc.Dial(ctx, edgeEP, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("dial edge #2: %v", err)
	}
	defer func() { _ = cli2.Close() }()

	var stAfter feeds.StatusRecord
	if err := cli2.Call(ctx, rpcv1.MethodFeedStatus, map[string]any{"id": feedID}, &stAfter); err != nil {
		t.Fatalf("feed.status after swap: %v", err)
	}
	if stAfter.PID != stBefore.PID {
		t.Fatalf("feed worker PID changed across primary daemon & client swap: before=%d after=%d", stBefore.PID, stAfter.PID)
	}

	var snap2 feeds.Snapshot
	if err := cli2.Call(ctx, rpcv1.MethodFeedRead, map[string]any{
		"id":      feedID,
		"refresh": true,
	}, &snap2); err != nil {
		t.Fatalf("feed.read after swap: %v", err)
	}
	if snap2.Seq <= snap1.Seq {
		t.Fatalf("expected advancing feed seq after swap: before=%d after=%d", snap1.Seq, snap2.Seq)
	}
}

func TestEdgeMCPProxySurvivesPrimaryDaemonRestartAndPersistsPortAndTokens(t *testing.T) {
	dataDir := t.TempDir()
	primaryEP, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	var callCount atomic.Int32
	var primaryV1Conns atomic.Int32
	startPrimary := func(tag string) func() {
		ln, lerr := ipc.Listen(primaryEP)
		if lerr != nil {
			t.Fatalf("listen primary %s: %v", tag, lerr)
		}
		srv := ipc.NewServer(ipc.ServerConfig{
			ServerName: "neowarpd-" + tag,
			OnClientChange: func(n int) {
				if tag == "daemon-v1" && n > 0 {
					primaryV1Conns.Add(1)
				}
			},
		})
		srv.Register(rpcv1.MethodControlExecute, func(_ context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			n := callCount.Add(1)
			return map[string]any{
				"ok":         true,
				"served_by":  tag,
				"operation":  p["operation"],
				"proxied_by": p["proxied_by"],
				"call_num":   n,
			}, nil
		})
		pCtx, pCancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Serve(pCtx, ln)
		}()
		return func() {
			pCancel()
			_ = ln.Close()
			<-done
		}
	}

	stopPrimary1 := startPrimary("daemon-v1")

	edgeSrv, edgeEP := startInProcessEdgeServer(t, edgeServerConfig{
		DataDir:         dataDir,
		Version:         "1.0.0-test",
		PrimaryEndpoint: &primaryEP,
	})
	edgeSrv.mcp.setRetryBackoffs([]time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli, err := ipc.Dial(ctx, edgeEP, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("dial edge: %v", err)
	}
	defer func() { _ = cli.Close() }()

	enabled := true
	var cfgRes rpcv1.EdgeMCPConfigureResult
	if err := cli.Call(ctx, rpcv1.MethodEdgeMCPConfigure, rpcv1.EdgeMCPConfigureParams{
		PluginEnabled:      &enabled,
		ExternalEnabled:    &enabled,
		EnsureListening:    true,
		ResetExternalToken: true,
	}, &cfgRes); err != nil {
		t.Fatalf("edge.mcp.configure: %v", err)
	}
	if !cfgRes.Enabled || cfgRes.Port <= 0 || cfgRes.URL == "" || cfgRes.TokenID == "" || cfgRes.ExternalToken == "" {
		t.Fatalf("incomplete edge.mcp.configure result: %+v", cfgRes)
	}

	var cachedCfgRes rpcv1.EdgeMCPConfigureResult
	if err := cli.Call(ctx, rpcv1.MethodEdgeMCPConfigure, rpcv1.EdgeMCPConfigureParams{
		PluginEnabled:   &enabled,
		ExternalEnabled: &enabled,
	}, &cachedCfgRes); err != nil {
		t.Fatalf("edge.mcp.configure (cached): %v", err)
	}
	if cachedCfgRes.ExternalToken != cfgRes.ExternalToken || cachedCfgRes.Port != cfgRes.Port {
		t.Fatalf("edge.mcp.configure without reset must return cached external token and port: got %+v want tok=%q port=%d",
			cachedCfgRes, cfgRes.ExternalToken, cfgRes.Port)
	}

	var mintRes rpcv1.EdgeMCPMintTokenResult
	if err := cli.Call(ctx, rpcv1.MethodEdgeMCPMintToken, rpcv1.EdgeMCPMintTokenParams{
		Preset:    string(controlspec.PresetChatAgent),
		Initiator: "chat",
		SessionID: "sess-1",
	}, &mintRes); err != nil {
		t.Fatalf("edge.mcp.mint_token: %v", err)
	}

	statePath := filepath.Join(dataDir, "run", "edge-mcp-state.json")
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read edge-mcp-state.json: %v", err)
	}
	if strings.Contains(string(rawState), mintRes.Token) || strings.Contains(string(rawState), cfgRes.ExternalToken) {
		t.Fatalf("edge-mcp-state.json must never store raw tokens")
	}

	httpClient := &http.Client{Transport: &http.Transport{}}
	defer httpClient.CloseIdleConnections()

	postMCP := func(mcpURL, bearer string) (int, string) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"neowarp_terminal_list","arguments":{}}}`
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, strings.NewReader(body))
		if rerr != nil {
			t.Fatalf("NewRequest: %v", rerr)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, derr := httpClient.Do(req)
		if derr != nil {
			t.Fatalf("POST %s: %v", mcpURL, derr)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	code1, body1 := postMCP(cfgRes.URL, mintRes.Token)
	if code1 != http.StatusOK || !strings.Contains(body1, "daemon-v1") {
		t.Fatalf("first MCP call failed: status=%d body=%s", code1, body1)
	}
	code1b, body1b := postMCP(cfgRes.URL, mintRes.Token)
	if code1b != http.StatusOK || !strings.Contains(body1b, "daemon-v1") {
		t.Fatalf("second MCP call failed: status=%d body=%s", code1b, body1b)
	}
	if gotConns := primaryV1Conns.Load(); gotConns != 1 {
		t.Fatalf("expected pooled persistent primary IPC client across 2 MCP calls, got %d connections", gotConns)
	}

	stopPrimary1()
	var stopPrimary2 func()
	var restartMu sync.Mutex
	go func() {
		time.Sleep(110 * time.Millisecond)
		stopFn := startPrimary("daemon-v2")
		restartMu.Lock()
		stopPrimary2 = stopFn
		restartMu.Unlock()
	}()

	code2, body2 := postMCP(cfgRes.URL, mintRes.Token)
	if code2 != http.StatusOK || !strings.Contains(body2, "daemon-v2") || strings.Contains(body2, `"isError":true`) {
		t.Fatalf("MCP call across primary restart failed: status=%d body=%s", code2, body2)
	}

	upstreamRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":9,"result":{"relayed":true,"path":"` + r.URL.Path + `"}}`))
	}))
	defer upstreamRelay.Close()

	upstreamURL := upstreamRelay.URL
	if err := cli.Call(ctx, rpcv1.MethodEdgeMCPConfigure, rpcv1.EdgeMCPConfigureParams{
		BotToolsUpstream: &upstreamURL,
	}, &cfgRes); err != nil {
		t.Fatalf("configure bot_tools_upstream: %v", err)
	}
	botReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		cfgRes.Origin+"/bot-tools/cred_12345678/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"ping"}`),
	)
	if err != nil {
		t.Fatalf("bot tool request: %v", err)
	}
	botResp, err := httpClient.Do(botReq)
	if err != nil {
		t.Fatalf("bot tool POST: %v", err)
	}
	botBody, _ := io.ReadAll(botResp.Body)
	_ = botResp.Body.Close()
	if botResp.StatusCode != http.StatusOK || !strings.Contains(string(botBody), `"relayed":true`) {
		t.Fatalf("bot tool proxy failed: status=%d body=%s", botResp.StatusCode, string(botBody))
	}

	savedPort := cfgRes.Port
	edgeSrv.mcp.close()
	httpClient.CloseIdleConnections()

	restartedGW := newEdgeMCPGateway(dataDir, "1.0.0-test", &primaryEP, 0)
	defer restartedGW.close()
	restartedInfo, err := restartedGW.info(true)
	if err != nil {
		t.Fatalf("restarted gateway info: %v", err)
	}
	if restartedInfo.Port != savedPort {
		t.Fatalf("preferred loopback port not preserved across restart: got=%d want=%d", restartedInfo.Port, savedPort)
	}
	if restartedInfo.TokenID != cfgRes.TokenID {
		t.Fatalf("external token_id not preserved across restart: got=%q want=%q", restartedInfo.TokenID, cfgRes.TokenID)
	}
	code3, body3 := postMCP(restartedInfo.URL, mintRes.Token)
	if code3 != http.StatusOK || !strings.Contains(body3, "daemon-v2") {
		t.Fatalf("persisted token failed after edge gateway restart: status=%d body=%s", code3, body3)
	}

	restartMu.Lock()
	fn := stopPrimary2
	restartMu.Unlock()
	if fn != nil {
		fn()
	}
}

type fakeLSPConn struct {
	mu      sync.Mutex
	methods []string
	onOpen  func(uri string)
}

func (f *fakeLSPConn) Call(_ context.Context, method string, _ any, result any) error {
	f.mu.Lock()
	f.methods = append(f.methods, method)
	f.mu.Unlock()
	var payload any
	switch method {
	case "initialize":
		payload = map[string]any{"capabilities": map[string]any{"hoverProvider": true}}
	case "textDocument/hover":
		payload = map[string]any{"contents": "func Hello() string"}
	case "textDocument/definition":
		payload = map[string]any{"uri": "file:///main.go", "range": map[string]any{"start": map[string]any{"line": 1}}}
	case "textDocument/completion":
		payload = map[string]any{"items": []map[string]any{{"label": "Println"}}}
	default:
		payload = map[string]any{"ok": true}
	}
	if result != nil {
		raw, _ := json.Marshal(payload)
		return json.Unmarshal(raw, result)
	}
	return nil
}

func (f *fakeLSPConn) Notify(_ context.Context, method string, params any) error {
	f.mu.Lock()
	f.methods = append(f.methods, method)
	cb := f.onOpen
	f.mu.Unlock()
	if method == "textDocument/didOpen" && cb != nil {
		raw, _ := json.Marshal(params)
		var doc struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(raw, &doc) == nil && doc.TextDocument.URI != "" {
			cb(doc.TextDocument.URI)
		}
	}
	return nil
}

type fakeLSPInstance struct {
	conn      *fakeLSPConn
	shutdowns *atomic.Int32
}

func (i *fakeLSPInstance) Conn() workspace.LSPConn { return i.conn }

func (i *fakeLSPInstance) Shutdown(context.Context) error {
	i.shutdowns.Add(1)
	return nil
}

func TestEdgeLSPRPCEndToEndLifecycle(t *testing.T) {
	dataDir := t.TempDir()
	var starts atomic.Int32
	var shutdowns atomic.Int32
	var srvRef *edgeServer

	launcher := wslsp.LauncherFunc(func(_ context.Context, lang string, ws workspace.Workspace) (wslsp.ServerInstance, error) {
		starts.Add(1)
		key := wslsp.ServerKey{Language: wslsp.NormalizeLanguage(lang), WorkspaceID: ws.ID}
		fc := &fakeLSPConn{
			onOpen: func(uri string) {
				if srvRef != nil && srvRef.lsp != nil {
					diagRaw := json.RawMessage(`[{"message":"unused var","severity":2}]`)
					payload, _ := json.Marshal(map[string]any{"uri": uri, "diagnostics": diagRaw})
					srvRef.lsp.handleNotification(key, "textDocument/publishDiagnostics", payload)
				}
			},
		}
		return &fakeLSPInstance{conn: fc, shutdowns: &shutdowns}, nil
	})

	srvRef, edgeEP := startInProcessEdgeServer(t, edgeServerConfig{
		DataDir:     dataDir,
		Version:     "1.0.0-test",
		LSPLauncher: launcher,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var diagNotified atomic.Int32
	cli, err := ipc.Dial(ctx, edgeEP, ipc.ClientConfig{
		OnNotification: func(method string, raw json.RawMessage) {
			if method == rpcv1.MethodEventNotify && strings.Contains(string(raw), "publishDiagnostics") {
				diagNotified.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatalf("dial edge: %v", err)
	}
	defer func() { _ = cli.Close() }()

	if err := cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "lsp"}, nil); err != nil {
		t.Fatalf("event.subscribe lsp: %v", err)
	}

	target := rpcv1.LSPTarget{Language: "go", WorkspaceID: "ws-edge-1", RootDir: dataDir}
	uri := "file:///project/main.go"

	if err := cli.Call(ctx, rpcv1.MethodLSPOpen, rpcv1.LSPOpenParams{
		LSPTarget: target,
		URI:       uri,
		Version:   1,
		Text:      "package main\nfunc main() {}\n",
	}, nil); err != nil {
		t.Fatalf("lsp.open: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodLSPChange, rpcv1.LSPChangeParams{
		LSPTarget: target,
		URI:       uri,
		Version:   2,
		Text:      "package main\nfunc main() { _ = 1 }\n",
	}, nil); err != nil {
		t.Fatalf("lsp.change: %v", err)
	}

	var hoverRes rpcv1.LSPCallResult
	if err := cli.Call(ctx, rpcv1.MethodLSPHover, rpcv1.LSPPositionParams{
		LSPTarget: target,
		URI:       uri,
		Position:  rpcv1.LSPPosition{Line: 1, Character: 5},
	}, &hoverRes); err != nil || !strings.Contains(string(hoverRes.Result), "Hello") {
		t.Fatalf("lsp.hover failed: res=%s err=%v", string(hoverRes.Result), err)
	}

	var defRes rpcv1.LSPCallResult
	if err := cli.Call(ctx, rpcv1.MethodLSPDefinition, rpcv1.LSPPositionParams{
		LSPTarget: target,
		URI:       uri,
		Position:  rpcv1.LSPPosition{Line: 1, Character: 5},
	}, &defRes); err != nil || !strings.Contains(string(defRes.Result), "file:///main.go") {
		t.Fatalf("lsp.definition failed: res=%s err=%v", string(defRes.Result), err)
	}

	var compRes rpcv1.LSPCallResult
	if err := cli.Call(ctx, rpcv1.MethodLSPCompletion, rpcv1.LSPPositionParams{
		LSPTarget: target,
		URI:       uri,
		Position:  rpcv1.LSPPosition{Line: 1, Character: 8},
	}, &compRes); err != nil || !strings.Contains(string(compRes.Result), "Println") {
		t.Fatalf("lsp.completion failed: res=%s err=%v", string(compRes.Result), err)
	}

	var diagRes rpcv1.LSPDiagnosticsResult
	if err := cli.Call(ctx, rpcv1.MethodLSPDiagnostics, rpcv1.LSPDiagnosticsParams{
		LSPTarget: target,
		URI:       uri,
	}, &diagRes); err != nil || !strings.Contains(string(diagRes.Diagnostics), "unused var") {
		t.Fatalf("lsp.diagnostics failed: res=%+v err=%v", diagRes, err)
	}

	var statusRes rpcv1.LSPStatusResult
	if err := cli.Call(ctx, rpcv1.MethodLSPStatus, nil, &statusRes); err != nil {
		t.Fatalf("lsp.status: %v", err)
	}
	if statusRes.ActiveCount != 1 || starts.Load() != 1 {
		t.Fatalf("expected 1 active LSP server, got status=%+v starts=%d", statusRes, starts.Load())
	}

	if err := cli.Call(ctx, rpcv1.MethodLSPClose, rpcv1.LSPCloseParams{
		LSPTarget: target,
		URI:       uri,
	}, nil); err != nil {
		t.Fatalf("lsp.close: %v", err)
	}

	var afterCloseDiag rpcv1.LSPDiagnosticsResult
	if err := cli.Call(ctx, rpcv1.MethodLSPDiagnostics, rpcv1.LSPDiagnosticsParams{
		LSPTarget: target,
		URI:       uri,
	}, &afterCloseDiag); err != nil || string(afterCloseDiag.Diagnostics) != "[]" {
		t.Fatalf("expected pruned diagnostics [] after lsp.close, got res=%+v err=%v", afterCloseDiag, err)
	}

	var shutRes rpcv1.LSPShutdownResult
	if err := cli.Call(ctx, rpcv1.MethodLSPShutdown, rpcv1.LSPShutdownParams{
		Language:    "go",
		WorkspaceID: "ws-edge-1",
	}, &shutRes); err != nil || !shutRes.OK || shutRes.Stopped != 1 {
		t.Fatalf("lsp.shutdown failed: res=%+v err=%v", shutRes, err)
	}
	if shutdowns.Load() != 1 {
		t.Fatalf("expected 1 LSP instance shutdown, got %d", shutdowns.Load())
	}
}

func TestEdgeStatelessProjectsEnvAndFileOps(t *testing.T) {
	dataDir := t.TempDir()
	workDir := t.TempDir()

	_, edgeEP := startInProcessEdgeServer(t, edgeServerConfig{
		DataDir: dataDir,
		Version: "1.0.0-test",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cli, err := ipc.Dial(ctx, edgeEP, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("dial edge: %v", err)
	}
	defer func() { _ = cli.Close() }()

	var envRes rpcv1.EnvListResult
	if err := cli.Call(ctx, rpcv1.MethodEnvList, nil, &envRes); err != nil {
		t.Fatalf("env.list: %v", err)
	}
	if len(envRes.Environments) == 0 || envRes.Environments[0].ID != "local" {
		t.Fatalf("expected local env, got %+v", envRes.Environments)
	}

	filePath := filepath.Join(workDir, "hello.txt")
	if err := cli.Call(ctx, rpcv1.MethodEnvFileOp, rpcv1.EnvFileOpParams{
		EnvID:    "local",
		RootPath: workDir,
		Op:       "create_file",
		Path:     filePath,
	}, nil); err != nil {
		t.Fatalf("env.fileOp create_file: %v", err)
	}

	var browseRes rpcv1.EnvBrowseDirResult
	if err := cli.Call(ctx, rpcv1.MethodEnvBrowseDir, rpcv1.EnvBrowseDirParams{
		EnvID: "local",
		Path:  workDir,
	}, &browseRes); err != nil {
		t.Fatalf("env.browseDir: %v", err)
	}
	if len(browseRes.Entries) != 1 || browseRes.Entries[0].Name != "hello.txt" {
		t.Fatalf("unexpected browse entries: %+v", browseRes.Entries)
	}

	escapeErr := cli.Call(ctx, rpcv1.MethodEnvFileOp, rpcv1.EnvFileOpParams{
		EnvID:    "local",
		RootPath: workDir,
		Op:       "delete",
		Path:     filepath.Join(workDir, "..", "escape.txt"),
	}, nil)
	if escapeErr == nil {
		t.Fatal("expected path escape in env.fileOp to be rejected")
	}

	root := edgeRepoRoot(t)
	var inspRes rpcv1.ProjectInspectResult
	if err := cli.Call(ctx, rpcv1.MethodProjectInspect, rpcv1.ProjectInspectParams{
		EnvID: "local",
		Path:  root,
	}, &inspRes); err != nil {
		t.Fatalf("project.inspect: %v", err)
	}
	if !inspRes.IsGit || inspRes.RepoRoot == "" {
		t.Fatalf("expected repo root IsGit=true, got %+v", inspRes)
	}

	var brRes rpcv1.WorkspaceBranchesResult
	if err := cli.Call(ctx, rpcv1.MethodWorkspaceBranches, map[string]any{
		"env_id":    "local",
		"root_path": root,
	}, &brRes); err != nil {
		t.Fatalf("workspace.branches: %v", err)
	}
	if len(brRes.Branches) == 0 {
		t.Fatalf("expected at least one git branch in %s, got %+v", root, brRes)
	}

	if _, err := os.Stat(filepath.Join(dataDir, "automation.db")); err == nil {
		t.Fatal("stateless edge ops must never create automation.db")
	}
}

func TestEdgeDeterministicBuildAndCLICheck(t *testing.T) {
	root := edgeRepoRoot(t)
	tmp := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	bin1 := filepath.Join(tmp, "neowarp-edge-1"+ext)
	bin2 := filepath.Join(tmp, "neowarp-edge-2"+ext)

	buildOne := func(outPath string) string {
		cmd := exec.Command(
			"go", "build",
			"-trimpath",
			"-buildvcs=false",
			"-ldflags", "-s -w",
			"-tags", "mygo_nowebview",
			"-o", outPath,
			"./cmd/neowarp-edge",
		)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s failed: %v\n%s", outPath, err, string(out))
		}
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatalf("open %s: %v", outPath, err)
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			t.Fatalf("hash %s: %v", outPath, err)
		}
		return hex.EncodeToString(h.Sum(nil))
	}

	h1 := buildOne(bin1)
	h2 := buildOne(bin2)
	if h1 != h2 {
		t.Fatalf("non-deterministic neowarp-edge build: sha1=%s sha2=%s", h1, h2)
	}

	var stdout, stderr bytes.Buffer
	verCmd := exec.Command(bin1, "-version")
	verCmd.Stdout = &stdout
	verCmd.Stderr = &stderr
	if err := verCmd.Run(); err != nil || !strings.HasPrefix(stdout.String(), "neowarp-edge ") {
		t.Fatalf("-version failed: out=%q err=%v stderr=%q", stdout.String(), err, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	chkCmd := exec.Command(bin1, "-check", "-data-dir", filepath.Join(tmp, "data"))
	chkCmd.Stdout = &stdout
	chkCmd.Stderr = &stderr
	if err := chkCmd.Run(); err != nil {
		t.Fatalf("-check failed: err=%v stderr=%q", err, stderr.String())
	}
	var rep edgeCheckReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode -check JSON: %v (%s)", err, stdout.String())
	}
	if !rep.OK || rep.Role != "edge" || rep.BinaryHash != h1 {
		t.Fatalf("unexpected -check report: %+v (want hash %s)", rep, h1)
	}
}

func TestEdgeFlagsIdleTimeoutDefaultZeroDisableAndBinaryHash(t *testing.T) {
	var errBuf bytes.Buffer
	defCfg, err := parseFlags(nil, &errBuf)
	if err != nil {
		t.Fatalf("parseFlags(default): %v", err)
	}
	if defCfg.IdleTimeout != 30*time.Second {
		t.Fatalf("default -idle-timeout = %v, want 30s", defCfg.IdleTimeout)
	}
	zeroCfg, err := parseFlags([]string{"-idle-timeout=0", "-binary-hash", strings.Repeat("a", 64)}, &errBuf)
	if err != nil {
		t.Fatalf("parseFlags(zero): %v", err)
	}
	if zeroCfg.IdleTimeout != 0 {
		t.Fatalf("explicit -idle-timeout=0 = %v, want 0", zeroCfg.IdleTimeout)
	}
	if got := resolveBinaryHash(zeroCfg.BinaryHash); got != strings.Repeat("a", 64) {
		t.Fatalf("resolveBinaryHash = %q, want 64x 'a'", got)
	}
}

func TestEdgeIdleExitRearmsAfterWorkloadDrainAndShrinksMemory(t *testing.T) {
	dataDir := t.TempDir()
	var shutdowns atomic.Int32
	var idleExited atomic.Int32
	var shrinkCalls atomic.Int32
	idleCh := make(chan struct{}, 2)

	launcher := wslsp.LauncherFunc(func(_ context.Context, _ string, _ workspace.Workspace) (wslsp.ServerInstance, error) {
		return &fakeLSPInstance{conn: &fakeLSPConn{}, shutdowns: &shutdowns}, nil
	})

	_, edgeEP := startInProcessEdgeServer(t, edgeServerConfig{
		DataDir:         dataDir,
		Version:         "1.0.0-test",
		LSPLauncher:     launcher,
		IdleTimeout:     60 * time.Millisecond,
		IdleShrinkDelay: 20 * time.Millisecond,
		OnIdleExit: func() {
			idleExited.Add(1)
			select {
			case idleCh <- struct{}{}:
			default:
			}
		},
		OnMemoryShrink: func() {
			shrinkCalls.Add(1)
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cli1, err := ipc.Dial(ctx, edgeEP, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("dial edge #1: %v", err)
	}
	target := rpcv1.LSPTarget{Language: "go", WorkspaceID: "ws-idle-1", RootDir: dataDir}
	if err := cli1.Call(ctx, rpcv1.MethodLSPOpen, rpcv1.LSPOpenParams{
		LSPTarget: target,
		URI:       "file:///idle/main.go",
		Version:   1,
		Text:      "package main\n",
	}, nil); err != nil {
		t.Fatalf("lsp.open: %v", err)
	}
	_ = cli1.Close()

	time.Sleep(150 * time.Millisecond)
	if idleExited.Load() != 0 {
		t.Fatalf("OnIdleExit fired while LSP server was still active")
	}
	if shrinkCalls.Load() == 0 {
		t.Fatalf("expected idle memory shrink to run after client disconnect")
	}

	cli2, err := ipc.Dial(ctx, edgeEP, ipc.ClientConfig{})
	if err != nil {
		t.Fatalf("dial edge #2: %v", err)
	}
	if err := cli2.Call(ctx, rpcv1.MethodLSPShutdown, rpcv1.LSPShutdownParams{All: true}, nil); err != nil {
		t.Fatalf("lsp.shutdown: %v", err)
	}
	_ = cli2.Close()

	select {
	case <-idleCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for idle exit after workload drained and clients disconnected")
	}
}
