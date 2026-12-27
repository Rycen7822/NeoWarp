package edge

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wslsp "github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
)

func edgeTestRepoRoot(t *testing.T) string {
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

func TestManagerColdStartZeroProcAndMissingBinaryFallback(t *testing.T) {
	dataDir := t.TempDir()
	missingBin := filepath.Join(t.TempDir(), "does-not-exist-neowarp-edge")
	mgr := NewManager(ManagerConfig{
		DataDir:    dataDir,
		BinaryPath: missingBin,
	})
	defer mgr.Close()

	if mgr.Connected() {
		t.Fatal("NewManager must not connect or spawn on cold start")
	}
	if mgr.Available() {
		t.Fatal("expected Available() == false when binary is missing")
	}
	if _, err := mgr.EnsureConnected(context.Background()); !errors.Is(err, ErrBinaryNotFound) {
		t.Fatalf("EnsureConnected err = %v, want ErrBinaryNotFound", err)
	}

	var fallbackStarts atomic.Int32
	fallbackLSP := wslsp.NewManager(wslsp.ManagerConfig{
		Launcher: wslsp.LauncherFunc(func(_ context.Context, _ string, _ workspace.Workspace) (wslsp.ServerInstance, error) {
			fallbackStarts.Add(1)
			return noopLSPInstance{}, nil
		}),
	})
	remoteLSP := NewRemoteLSP(mgr, fallbackLSP)
	defer func() { _ = remoteLSP.Close() }()

	if remoteLSP.ActiveCount() != 0 {
		t.Fatalf("cold-start RemoteLSP.ActiveCount = %d, want 0", remoteLSP.ActiveCount())
	}

	ws := workspace.Workspace{
		ID:   "ws-fallback",
		Host: workspace.Host{Kind: workspace.HostLocal, ID: "local"},
	}
	conn, rel, err := remoteLSP.Acquire(context.Background(), "go", ws)
	if err != nil || conn == nil || rel == nil {
		t.Fatalf("RemoteLSP fallback Acquire failed: conn=%v err=%v", conn, err)
	}
	if fallbackStarts.Load() != 1 || remoteLSP.ActiveCount() != 1 {
		t.Fatalf("expected fallback LSP active=1 starts=1, got active=%d starts=%d", remoteLSP.ActiveCount(), fallbackStarts.Load())
	}
	rel()
	if remoteLSP.ActiveCount() != 0 {
		t.Fatalf("expected active=0 after release, got %d", remoteLSP.ActiveCount())
	}
}

type noopLSPConn struct{}

func (noopLSPConn) Call(context.Context, string, any, any) error { return nil }
func (noopLSPConn) Notify(context.Context, string, any) error    { return nil }

type noopLSPInstance struct{}

func (noopLSPInstance) Conn() workspace.LSPConn        { return noopLSPConn{} }
func (noopLSPInstance) Shutdown(context.Context) error { return nil }

func TestManagerLazySingleflightSpawnLeaseAndShutdown(t *testing.T) {
	root := edgeTestRepoRoot(t)
	binDir := t.TempDir()
	binName := "neowarp-edge"
	if runtime.GOOS == "windows" {
		binName = "neowarp-edge.exe"
	}
	binPath := filepath.Join(binDir, binName)
	buildCmd := exec.Command(
		"go", "build",
		"-trimpath",
		"-buildvcs=false",
		"-ldflags", "-s -w",
		"-tags", "mygo_nowebview",
		"-o", binPath,
		"./cmd/neowarp-edge",
	)
	buildCmd.Dir = root
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build neowarp-edge failed: %v\n%s", err, string(out))
	}

	dataDir := t.TempDir()
	mgr := NewManager(ManagerConfig{
		DataDir:    dataDir,
		BinaryPath: binPath,
	})
	defer mgr.Close()

	if mgr.Connected() {
		t.Fatal("Manager must stay idle before first EnsureConnected")
	}
	if leases := ipc.ListLiveHostLeases(dataDir, "edge"); len(leases) != 0 {
		t.Fatalf("expected 0 edge leases on cold start, got %d", len(leases))
	}
	if !mgr.Available() {
		t.Fatal("expected Available() == true with built binary")
	}
	wantHash, err := mgr.BinaryHash()
	if err != nil || len(wantHash) != 64 {
		t.Fatalf("BinaryHash = (%q, %v), want 64-char sha256", wantHash, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const callers = 4
	clients := make([]*Client, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			clients[idx], errs[idx] = mgr.EnsureConnected(ctx)
		}(i)
	}
	wg.Wait()
	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d EnsureConnected failed: %v", i, errs[i])
		}
		if clients[i] != clients[0] {
			t.Fatalf("singleflight returned distinct clients for caller %d", i)
		}
	}

	st, err := mgr.Status(ctx)
	if err != nil {
		t.Fatalf("edge.status: %v", err)
	}
	if st.PID <= 0 || st.BinaryHash != wantHash {
		t.Fatalf("unexpected edge.status: %+v (want hash %s)", st, wantHash)
	}

	leases := ipc.ListLiveHostLeases(dataDir, "edge")
	if len(leases) != 1 || leases[0].Role != "edge" || leases[0].PID != st.PID {
		t.Fatalf("unexpected edge host leases: %+v", leases)
	}

	var events atomic.Int32
	unsub, err := mgr.Subscribe(ctx, "lsp", func(_ ipc.EventEnvelope) {
		events.Add(1)
	})
	if err != nil {
		t.Fatalf("Subscribe lsp: %v", err)
	}
	defer unsub()

	remoteLSP := NewRemoteLSP(mgr, nil)
	caps := remoteLSP.AnnotateWorkspaceFromNames("ws-1", []string{"go.mod"})
	if len(caps) != 1 || caps[0].Language != "go" {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	if lspSt, lerr := remoteLSP.Status(ctx); lerr != nil || lspSt.ActiveCount != 0 {
		t.Fatalf("expected 0 active LSP servers after annotate, got st=%+v err=%v", lspSt, lerr)
	}

	shutRes, err := mgr.Shutdown(ctx, true)
	if err != nil || !shutRes.OK {
		t.Fatalf("edge.shutdown failed: res=%+v err=%v", shutRes, err)
	}
	select {
	case <-clients[0].Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for neowarp-edge shutdown")
	}
}
