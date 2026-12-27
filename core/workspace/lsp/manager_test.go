package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/workspace"
)

type fakeConn struct {
	mu     sync.Mutex
	calls  []string
	notifs []string
	onCall func(ctx context.Context, method string, params, result any) error
}

func (f *fakeConn) Call(ctx context.Context, method string, params, result any) error {
	f.mu.Lock()
	f.calls = append(f.calls, method)
	fn := f.onCall
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, method, params, result)
	}
	return nil
}

func (f *fakeConn) Notify(_ context.Context, method string, _ any) error {
	f.mu.Lock()
	f.notifs = append(f.notifs, method)
	f.mu.Unlock()
	return nil
}

type fakeServer struct {
	id         int64
	lang       string
	wsID       workspace.WorkspaceID
	conn       *fakeConn
	shutdowns  atomic.Int64
	onShutdown func()
}

func (s *fakeServer) Conn() workspace.LSPConn {
	return s.conn
}

func (s *fakeServer) Shutdown(_ context.Context) error {
	s.shutdowns.Add(1)
	if s.onShutdown != nil {
		s.onShutdown()
	}
	return nil
}

func testWorkspace(id string) workspace.Workspace {
	return workspace.Workspace{
		ID:      workspace.WorkspaceID(id),
		Host:    workspace.Host{Kind: workspace.HostLocal, ID: "local"},
		RootURI: "file:///tmp/" + id,
	}
}

func TestDetectCapabilitiesZeroAutoStartOnPyprojectGoModPackageJSON(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"pyproject.toml", "go.mod", "package.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("# marker\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	var starts atomic.Int64
	mgr := NewManager(ManagerConfig{
		Launcher: LauncherFunc(func(_ context.Context, _ string, _ workspace.Workspace) (ServerInstance, error) {
			starts.Add(1)
			return &fakeServer{conn: &fakeConn{}}, nil
		}),
	})
	defer mgr.Close()

	ws := testWorkspace("ws-polyglot")
	caps := mgr.AnnotateWorkspace(ws.ID, dir)

	if len(caps) != 3 {
		t.Fatalf("len(caps) = %d, want 3 (%+v)", len(caps), caps)
	}
	wantLangs := map[string]string{
		"go":         "go.mod",
		"python":     "pyproject.toml",
		"typescript": "package.json",
	}
	for _, cap := range caps {
		wantMarker, ok := wantLangs[cap.Language]
		if !ok {
			t.Fatalf("unexpected detected language %q", cap.Language)
		}
		if !cap.Available {
			t.Errorf("language %q Available = false, want true", cap.Language)
		}
		if cap.Active {
			t.Errorf("language %q Active = true before Acquire, want false", cap.Language)
		}
		if len(cap.Markers) != 1 || cap.Markers[0] != wantMarker {
			t.Errorf("language %q markers = %v, want [%s]", cap.Language, cap.Markers, wantMarker)
		}
	}

	if got := starts.Load(); got != 0 {
		t.Fatalf("launcher started %d server(s) on pyproject.toml/go.mod/package.json detection, want 0", got)
	}
	if got := mgr.ActiveCount(); got != 0 {
		t.Fatalf("ActiveCount = %d after detection, want 0", got)
	}

	fromNames := mgr.AnnotateWorkspaceFromNames("ws-wsl", []string{"pyproject.toml", "README.md"})
	if len(fromNames) != 1 || fromNames[0].Language != "python" || !fromNames[0].Available || fromNames[0].Active {
		t.Fatalf("AnnotateWorkspaceFromNames = %+v, want python available/inactive", fromNames)
	}
	if starts.Load() != 0 {
		t.Fatalf("AnnotateWorkspaceFromNames triggered %d server starts, want 0", starts.Load())
	}
}

func TestManagerLazyRefCountStartStopAndIdempotentRelease(t *testing.T) {
	var nextID atomic.Int64
	var mu sync.Mutex
	var spawned []*fakeServer

	mgr := NewManager(ManagerConfig{
		Launcher: LauncherFunc(func(_ context.Context, lang string, ws workspace.Workspace) (ServerInstance, error) {
			srv := &fakeServer{
				id:   nextID.Add(1),
				lang: lang,
				wsID: ws.ID,
				conn: &fakeConn{},
			}
			mu.Lock()
			spawned = append(spawned, srv)
			mu.Unlock()
			return srv, nil
		}),
	})
	defer mgr.Close()

	wsA := testWorkspace("ws-a")
	wsB := testWorkspace("ws-b")

	mgr.AnnotateWorkspaceFromNames(wsA.ID, []string{"pyproject.toml"})
	if mgr.ActiveCount() != 0 {
		t.Fatalf("ActiveCount = %d before Acquire, want 0", mgr.ActiveCount())
	}

	conn1, rel1, err := mgr.Acquire(context.Background(), "py", wsA)
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	if mgr.ActiveCount() != 1 || mgr.RefCount("python", wsA.ID) != 1 {
		t.Fatalf("active=%d refs=%d, want 1/1", mgr.ActiveCount(), mgr.RefCount("python", wsA.ID))
	}
	caps := mgr.Capabilities(wsA.ID)
	if len(caps) != 1 || !caps[0].Active {
		t.Fatalf("Capabilities after Acquire = %+v, want python Active=true", caps)
	}

	conn2, rel2, err := mgr.Acquire(context.Background(), "python", wsA)
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	if conn1 != conn2 {
		t.Fatal("expected shared LSPConn for same (lang, workspace)")
	}
	if len(spawned) != 1 {
		t.Fatalf("spawned = %d, want 1", len(spawned))
	}
	if mgr.RefCount("python", wsA.ID) != 2 {
		t.Fatalf("RefCount = %d, want 2", mgr.RefCount("python", wsA.ID))
	}

	_, relGo, err := mgr.Acquire(context.Background(), "go", wsA)
	if err != nil {
		t.Fatalf("Acquire go: %v", err)
	}
	_, relPyB, err := mgr.Acquire(context.Background(), "python", wsB)
	if err != nil {
		t.Fatalf("Acquire py wsB: %v", err)
	}
	if mgr.ActiveCount() != 3 || len(spawned) != 3 {
		t.Fatalf("active=%d spawned=%d, want 3/3", mgr.ActiveCount(), len(spawned))
	}

	rel1()
	rel1()
	rel1()
	if mgr.RefCount("python", wsA.ID) != 1 {
		t.Fatalf("RefCount after repeated rel1 = %d, want 1", mgr.RefCount("python", wsA.ID))
	}
	if spawned[0].shutdowns.Load() != 0 {
		t.Fatalf("server 0 shut down prematurely while refCount=1")
	}

	rel2()
	if mgr.RefCount("python", wsA.ID) != 0 {
		t.Fatalf("RefCount after rel2 = %d, want 0", mgr.RefCount("python", wsA.ID))
	}
	if spawned[0].shutdowns.Load() != 1 {
		t.Fatalf("server 0 shutdown count = %d, want 1", spawned[0].shutdowns.Load())
	}
	caps = mgr.Capabilities(wsA.ID)
	if len(caps) != 1 || caps[0].Active {
		t.Fatalf("Capabilities after final release = %+v, want Active=false", caps)
	}

	conn3, rel3, err := mgr.Acquire(context.Background(), "python", wsA)
	if err != nil {
		t.Fatalf("re-Acquire python: %v", err)
	}
	if conn3 == conn1 || len(spawned) != 4 {
		t.Fatalf("expected fresh server after prior shutdown (spawned=%d)", len(spawned))
	}

	rel3()
	relGo()
	relPyB()
	if mgr.ActiveCount() != 0 {
		t.Fatalf("ActiveCount after all releases = %d, want 0", mgr.ActiveCount())
	}
	for i, srv := range spawned {
		if srv.shutdowns.Load() != 1 {
			t.Errorf("server %d shutdowns = %d, want 1", i, srv.shutdowns.Load())
		}
	}
}

func TestManagerConcurrentAcquireCoalescesSingleSpawn(t *testing.T) {
	gate := make(chan struct{})
	var starts atomic.Int64

	mgr := NewManager(ManagerConfig{
		Launcher: LauncherFunc(func(ctx context.Context, lang string, ws workspace.Workspace) (ServerInstance, error) {
			starts.Add(1)
			select {
			case <-gate:
				return &fakeServer{lang: lang, wsID: ws.ID, conn: &fakeConn{}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}),
	})
	defer mgr.Close()

	ws := testWorkspace("ws-race")
	const workers = 8
	conns := make([]workspace.LSPConn, workers)
	rels := make([]func(), workers)
	errs := make([]error, workers)

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			conns[idx], rels[idx], errs[idx] = mgr.Acquire(context.Background(), "go", ws)
		}(i)
	}

	deadline := time.Now().Add(2 * time.Second)
	for starts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(gate)
	wg.Wait()

	if starts.Load() != 1 {
		t.Fatalf("concurrent Acquire spawned %d servers, want 1", starts.Load())
	}
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d err = %v", i, errs[i])
		}
		if conns[i] != conns[0] {
			t.Fatalf("worker %d received distinct connection", i)
		}
	}
	if mgr.RefCount("go", ws.ID) != workers {
		t.Fatalf("RefCount = %d, want %d", mgr.RefCount("go", ws.ID), workers)
	}
	for _, rel := range rels {
		rel()
	}
	if mgr.ActiveCount() != 0 {
		t.Fatalf("ActiveCount = %d after releasing all workers, want 0", mgr.ActiveCount())
	}
}

func TestManagerValidationAndErrorRecovery(t *testing.T) {
	failOnce := true
	mgr := NewManager(ManagerConfig{
		Launcher: LauncherFunc(func(_ context.Context, _ string, _ workspace.Workspace) (ServerInstance, error) {
			if failOnce {
				failOnce = false
				return nil, errors.New("boom")
			}
			return &fakeServer{conn: &fakeConn{}}, nil
		}),
	})

	ws := testWorkspace("ws-err")
	if _, _, err := mgr.Acquire(context.Background(), "", ws); !errors.Is(err, ErrInvalidLanguage) {
		t.Fatalf("empty lang err = %v, want ErrInvalidLanguage", err)
	}
	badWS := workspace.Workspace{ID: "ws-bad", Host: workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu"}}
	if _, _, err := mgr.Acquire(context.Background(), "go", badWS); !errors.Is(err, ErrInvalidWorkspace) {
		t.Fatalf("invalid host err = %v, want ErrInvalidWorkspace", err)
	}

	if _, _, err := mgr.Acquire(context.Background(), "go", ws); err == nil {
		t.Fatal("expected first Acquire to fail")
	}
	if mgr.ActiveCount() != 0 {
		t.Fatalf("ActiveCount after failed start = %d, want 0", mgr.ActiveCount())
	}

	_, rel, err := mgr.Acquire(context.Background(), "go", ws)
	if err != nil {
		t.Fatalf("retry Acquire err = %v", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rel()
	if _, _, err := mgr.Acquire(context.Background(), "go", ws); !errors.Is(err, ErrManagerClosed) {
		t.Fatalf("Acquire after Close err = %v, want ErrManagerClosed", err)
	}
}

func TestJSONRPCConnCallNotifyCancelAndNotifications(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var diagMethod atomic.Value
	diagCh := make(chan struct{}, 1)

	conn := NewJSONRPCConn(s2cR, c2sW, multiCloser{c2sW, s2cR}, JSONRPCConnOptions{
		MaxMessageBytes: 1 << 20,
		OnNotification: func(method string, _ json.RawMessage) {
			diagMethod.Store(method)
			select {
			case diagCh <- struct{}{}:
			default:
			}
		},
	})
	defer conn.Close()

	cancelSeen := make(chan int64, 1)
	go func() {
		defer s2cW.Close()
		defer c2sR.Close()
		br := bufio.NewReader(c2sR)
		for {
			payload, err := readLSPFrame(br, 1<<20)
			if err != nil {
				return
			}
			var req rpcEnvelope
			if err := json.Unmarshal(payload, &req); err != nil {
				continue
			}
			switch req.Method {
			case "initialize":
				writeTestFrame(s2cW, map[string]any{
					"jsonrpc": "2.0",
					"id":      *req.ID,
					"result":  map[string]any{"capabilities": map[string]any{"hoverProvider": true}},
				})
				writeTestFrame(s2cW, map[string]any{
					"jsonrpc": "2.0",
					"method":  "textDocument/publishDiagnostics",
					"params":  map[string]any{"uri": "file:///a.go"},
				})
			case "textDocument/hover":
				writeTestFrame(s2cW, map[string]any{
					"jsonrpc": "2.0",
					"id":      *req.ID,
					"error":   map[string]any{"code": -32601, "message": "not ready"},
				})
			case "slow/request":
			case "$/cancelRequest":
				var p struct {
					ID int64 `json:"id"`
				}
				if err := json.Unmarshal(req.Params, &p); err == nil {
					cancelSeen <- p.ID
				}
			}
		}
	}()

	var initRes struct {
		Capabilities struct {
			HoverProvider bool `json:"hoverProvider"`
		} `json:"capabilities"`
	}
	if err := conn.Call(context.Background(), "initialize", map[string]any{"rootUri": "file:///repo"}, &initRes); err != nil {
		t.Fatalf("Call initialize: %v", err)
	}
	if !initRes.Capabilities.HoverProvider {
		t.Fatal("expected hoverProvider=true in initialize response")
	}

	select {
	case <-diagCh:
		if got := diagMethod.Load(); got != "textDocument/publishDiagnostics" {
			t.Fatalf("notification method = %v, want publishDiagnostics", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server notification")
	}

	var rpcErr *RPCError
	err := conn.Call(context.Background(), "textDocument/hover", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
		t.Fatalf("hover err = %v, want RPCError(-32601)", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := conn.Call(ctx, "slow/request", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow/request err = %v, want DeadlineExceeded", err)
	}
	select {
	case canceledID := <-cancelSeen:
		if canceledID <= 0 {
			t.Fatalf("unexpected canceled id %d", canceledID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected $/cancelRequest notification on Call cancellation")
	}
}

func TestStdioLauncherRealSubprocessLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	mgr := NewManager(ManagerConfig{
		Launcher: &StdioLauncher{
			Specs: map[string]ServerSpec{
				"python": {
					Language: "python",
					Command:  exe,
					Args:     []string{"-test.run=TestHelperLSPProcess", "--"},
					Env:      []string{"NEOWARP_LSP_HELPER=1"},
				},
			},
			KillGrace: 500 * time.Millisecond,
		},
		ShutdownTimeout: 2 * time.Second,
	})
	defer mgr.Close()

	ws := testWorkspace("ws-stdio")
	conn, release, err := mgr.Acquire(context.Background(), "python", ws)
	if err != nil {
		t.Fatalf("Acquire real stdio server: %v", err)
	}

	var out struct {
		OK bool `json:"ok"`
	}
	if err := conn.Call(context.Background(), "initialize", map[string]any{"processId": os.Getpid()}, &out); err != nil {
		release()
		t.Fatalf("Call initialize on helper subprocess: %v", err)
	}
	if !out.OK {
		release()
		t.Fatal("expected ok=true from helper LSP subprocess")
	}

	release()
	if mgr.ActiveCount() != 0 {
		t.Fatalf("ActiveCount after release = %d, want 0", mgr.ActiveCount())
	}
}

func TestHelperLSPProcess(t *testing.T) {
	if os.Getenv("NEOWARP_LSP_HELPER") != "1" {
		return
	}
	br := bufio.NewReader(os.Stdin)
	for {
		payload, err := readLSPFrame(br, 1<<20)
		if err != nil {
			os.Exit(0)
		}
		var req rpcEnvelope
		if err := json.Unmarshal(payload, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			writeTestFrame(os.Stdout, map[string]any{
				"jsonrpc": "2.0",
				"id":      *req.ID,
				"result":  map[string]any{"ok": true},
			})
		case "shutdown":
			writeTestFrame(os.Stdout, map[string]any{
				"jsonrpc": "2.0",
				"id":      *req.ID,
				"result":  nil,
			})
		case "exit":
			os.Exit(0)
		}
	}
}

func TestServerSpecRejectsInvalidAndNUL(t *testing.T) {
	if err := (ServerSpec{}).Validate(); !errors.Is(err, ErrInvalidServerSpec) {
		t.Fatalf("empty command err = %v, want ErrInvalidServerSpec", err)
	}
	if err := (ServerSpec{Command: "gopls\x00evil"}).Validate(); !errors.Is(err, ErrInvalidServerSpec) {
		t.Fatalf("NUL command err = %v, want ErrInvalidServerSpec", err)
	}
	if err := (ServerSpec{Command: "gopls", Args: []string{"serve\x00"}}).Validate(); !errors.Is(err, ErrInvalidServerSpec) {
		t.Fatalf("NUL arg err = %v, want ErrInvalidServerSpec", err)
	}
}

type multiCloser []io.Closer

func (m multiCloser) Close() error {
	var first error
	for _, c := range m {
		if c != nil {
			if err := c.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

func writeTestFrame(w io.Writer, msg any) {
	data, _ := json.Marshal(msg)
	_, _ = fmt.Fprintf(w, "Content-Length: %d\r\n\r\n", len(data))
	_, _ = w.Write(data)
}

func TestManagerShutdownServerStopsTargetOnly(t *testing.T) {
	var stops atomic.Int32
	mgr := NewManager(ManagerConfig{
		Launcher: LauncherFunc(func(_ context.Context, _ string, _ workspace.Workspace) (ServerInstance, error) {
			return &fakeServer{
				conn: &fakeConn{},
				onShutdown: func() {
					stops.Add(1)
				},
			}, nil
		}),
	})
	defer func() { _ = mgr.Close() }()

	ws1 := testWorkspace("ws-1")
	ws2 := testWorkspace("ws-2")

	if _, _, err := mgr.Acquire(context.Background(), "go", ws1); err != nil {
		t.Fatalf("acquire ws1: %v", err)
	}
	if _, _, err := mgr.Acquire(context.Background(), "go", ws2); err != nil {
		t.Fatalf("acquire ws2: %v", err)
	}
	if mgr.ActiveCount() != 2 {
		t.Fatalf("ActiveCount = %d, want 2", mgr.ActiveCount())
	}

	if !mgr.ShutdownServer(context.Background(), "go", "ws-1") {
		t.Fatal("expected ShutdownServer(go, ws-1) == true")
	}
	if mgr.ActiveCount() != 1 || stops.Load() != 1 {
		t.Fatalf("after ShutdownServer: active=%d stops=%d, want 1/1", mgr.ActiveCount(), stops.Load())
	}
	if mgr.ShutdownServer(context.Background(), "go", "ws-1") {
		t.Fatal("expected second ShutdownServer(go, ws-1) == false")
	}
}
