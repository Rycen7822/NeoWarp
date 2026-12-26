package ptyhost

import (
	"bytes"
	"context"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal/core"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

func loadTestGhosttyOrSkip(t *testing.T) {
	t.Helper()
	if err := core.Load(core.LoadOptions{}); err != nil {
		t.Skipf("libghostty-vt unavailable in test env: %v", err)
	}
}

func testInteractiveShellCommand() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/Q"}
	}
	return []string{"/bin/sh"}
}

func startInProcessHost(
	t *testing.T,
	grace, idle time.Duration,
	onIdle func(),
) (*Server, ipc.Endpoint, func()) {
	t.Helper()
	dir := t.TempDir()
	ep, err := ipc.NamedEndpoint(dir, "pty-test")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := NewServer(ServerConfig{
		Version:      "test-1",
		BinaryHash:   "deadbeef1234",
		GraceTimeout: grace,
		IdleTimeout:  idle,
		OnIdleExit: func() {
			if onIdle != nil {
				onIdle()
			}
			cancel()
		},
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	cleanup := func() {
		cancel()
		_ = ln.Close()
		srv.Close()
		<-done
	}
	return srv, ln.Endpoint(), cleanup
}

type mirrorCollector struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	notify chan struct{}
}

func newMirrorCollector(r *MirrorConn) *mirrorCollector {
	c := &mirrorCollector{notify: make(chan struct{}, 1)}
	go func() {
		tmp := make([]byte, 4096)
		for {
			n, err := r.Read(tmp)
			if n > 0 {
				c.mu.Lock()
				c.buf.Write(tmp[:n])
				c.mu.Unlock()
				select {
				case c.notify <- struct{}{}:
				default:
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return c
}

func (c *mirrorCollector) waitContains(t *testing.T, want string, timeout time.Duration) string {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		got := c.buf.String()
		c.mu.Unlock()
		if strings.Contains(got, want) {
			return got
		}
		select {
		case <-c.notify:
		case <-deadline.C:
			c.mu.Lock()
			got = c.buf.String()
			c.mu.Unlock()
			t.Fatalf("timed out waiting for %q in mirror output; got=%q", want, got)
			return ""
		}
	}
}

func TestPTYHostDetachReattachSurvivesAndReplaysScreen(t *testing.T) {
	loadTestGhosttyOrSkip(t)

	_, ep, cleanup := startInProcessHost(t, 5*time.Second, 5*time.Second, nil)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr1 := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr1.Close()

	mc1, _, err := mgr1.CreateAndAttach(ctx, CreateParams{
		Command: testInteractiveShellCommand(),
		CWD:     t.TempDir(),
		Cols:    100,
		Rows:    30,
	}, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("CreateAndAttach: %v", err)
	}
	col1 := newMirrorCollector(mc1)
	ref := mc1.HostRef()
	pid := mc1.Pid()
	if ref.SessionID == "" || ref.ProtocolVersion != ProtocolVersion || pid <= 0 {
		t.Fatalf("unexpected HostRef/PID: ref=%+v pid=%d", ref, pid)
	}

	if _, err := mc1.Write([]byte("echo PTY_BEFORE_DETACH_9876\r\n")); err != nil {
		t.Fatalf("Write before detach: %v", err)
	}
	col1.waitContains(t, "PTY_BEFORE_DETACH_9876", 5*time.Second)

	if err := mc1.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if err := mc1.Close(); err != nil {
		t.Fatalf("Close after Detach: %v", err)
	}

	if !procutil.IsProcessAlive(pid) {
		t.Fatalf("shell PID %d died on Detach (must survive hot-swap)", pid)
	}

	mgr2 := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr2.Close()

	mc2, attachRes, err := mgr2.AttachExisting(ctx, ref, 100, 30, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("AttachExisting: %v", err)
	}
	col2 := newMirrorCollector(mc2)
	if attachRes.PID != pid {
		t.Fatalf("reattached PID = %d, want %d", attachRes.PID, pid)
	}

	col2.waitContains(t, "PTY_BEFORE_DETACH_9876", 5*time.Second)

	if _, err := mc2.Write([]byte("echo PTY_AFTER_REATTACH_5432\r\n")); err != nil {
		t.Fatalf("Write after reattach: %v", err)
	}
	col2.waitContains(t, "PTY_AFTER_REATTACH_5432", 5*time.Second)

	if err := mc2.Close(); err != nil {
		t.Fatalf("Close mc2: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && procutil.IsProcessAlive(pid) {
		time.Sleep(30 * time.Millisecond)
	}
	if procutil.IsProcessAlive(pid) {
		t.Fatalf("shell PID %d still alive after explicit Close", pid)
	}
}

func TestPTYHostOrphanGraceReapsDisconnectedSessionAndIdleExits(t *testing.T) {
	loadTestGhosttyOrSkip(t)

	var idleFired atomic.Bool
	_, ep, cleanup := startInProcessHost(t, 120*time.Millisecond, 120*time.Millisecond, func() {
		idleFired.Store(true)
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	cli, err := Dial(ctx, ep)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	created, err := cli.Create(ctx, CreateParams{
		Command: testInteractiveShellCommand(),
		CWD:     t.TempDir(),
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	mc, _, err := cli.Attach(ctx, AttachParams{SessionID: created.SessionID, Cols: 80, Rows: 24}, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	pid := mc.Pid()
	_ = cli.Close()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if !procutil.IsProcessAlive(pid) && idleFired.Load() {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if procutil.IsProcessAlive(pid) {
		t.Fatalf("orphaned shell PID %d was not reaped after grace timeout", pid)
	}
	if !idleFired.Load() {
		t.Fatal("expected idle exit callback after last session reaped")
	}
}

func TestMirrorConnPushFrameNeverBlocksUnderStalledReaderFlood(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	mc := &MirrorConn{
		pr:        pr,
		pw:        pw,
		frameWake: make(chan struct{}, 1),
		stopCh:    make(chan struct{}),
		exitCode:  -1,
	}
	defer mc.closeLocalReader()

	payload := make([]byte, 32<<10)
	for i := range payload {
		payload[i] = 'X'
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			mc.pushFrame(FrameNotification{Payload: payload})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pushFrame blocked under stalled reader flood")
	}
	mc.frameMu.Lock()
	queuedBytes := mc.frameBytes
	mc.frameMu.Unlock()
	if queuedBytes > maxMirrorQueueBytes {
		t.Fatalf("queuedBytes = %d, exceeds cap %d", queuedBytes, maxMirrorQueueBytes)
	}
}
