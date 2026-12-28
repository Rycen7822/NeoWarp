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
	mc := newMirrorConn(nil, "flood", terminal.ShellIntegrationHooks{})
	defer mc.closeLocalReader()

	payload := make([]byte, 32<<10)
	for i := range payload {
		payload[i] = 'X'
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			mc.pushFrame(FrameNotification{
				Kind:     uint8(core.FrameDelta),
				Epoch:    1,
				Sequence: uint64(i + 1),
				ChunkIdx: 0,
				ChunkCnt: 1,
				Payload:  payload,
			})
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

func TestPTYHostPromptMetaLiveEnvReplaceGeometryAndWin32Mode(t *testing.T) {
	loadTestGhosttyOrSkip(t)

	srv, ep, cleanup := startInProcessHost(t, 5*time.Second, 5*time.Second, nil)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	var envMu sync.Mutex
	var envUpdates []map[string]string
	mc1, _, err := mgr.CreateAndAttach(ctx, CreateParams{
		Command:          testInteractiveShellCommand(),
		CWD:              t.TempDir(),
		Host:             string(terminal.HostLocal),
		Shell:            string(terminal.ShellPwsh),
		ShellIntegration: true,
		Cols:             132,
		Rows:             43,
		CellWidth:        10,
		CellHeight:       20,
	}, terminal.ShellIntegrationHooks{
		OnEnv: func(env map[string]string) {
			envMu.Lock()
			envUpdates = append(envUpdates, env)
			envMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("CreateAndAttach: %v", err)
	}
	for _, feat := range []string{
		FeatureClearV1,
		FeatureThemeV1,
		FeatureResyncV1,
		FeaturePromptMetaV1,
		FeatureWin32InputV1,
	} {
		if !mc1.HasFeature(feat) {
			t.Fatalf("missing advertised feature %q", feat)
		}
	}

	ref := mc1.HostRef()
	hs, err := srv.lookupSession(ref.SessionID)
	if err != nil {
		t.Fatalf("lookupSession: %v", err)
	}

	hs.conn.parser.Feed([]byte("\x1b]133;A\x07\x1b]133;B\x07\x1b]133;C\x07\x1b]133;D;7\x07\x1b]133;A\x07\x1b]133;B\x07"), hs.conn.hooks)
	hs.conn.hooks.OnEnv(map[string]string{"CONDA_DEFAULT_ENV": "ml", "HOME": "/tmp/u"})
	hs.conn.hooks.OnEnv(map[string]string{"HOME": "/tmp/u"})
	hs.conn.hooks.OnEnv(map[string]string{})
	hs.session.Feed([]byte("\x1b[?9001h"))

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		envMu.Lock()
		n := len(envUpdates)
		envMu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	envMu.Lock()
	if len(envUpdates) < 3 {
		envMu.Unlock()
		t.Fatalf("expected 3 env updates including clear, got %d", len(envUpdates))
	}
	if _, leaked := envUpdates[1]["CONDA_DEFAULT_ENV"]; leaked {
		envMu.Unlock()
		t.Fatalf("OnEnv merged instead of replacing: %+v", envUpdates[1])
	}
	if len(envUpdates[2]) != 0 {
		envMu.Unlock()
		t.Fatalf("OnEnv clear did not empty env map: %+v", envUpdates[2])
	}
	envMu.Unlock()

	if err := mc1.SetTheme(core.Theme{
		Foreground: core.RGB{R: 220, G: 220, B: 220},
		Background: core.RGB{R: 20, G: 20, B: 24},
	}); err != nil {
		t.Fatalf("SetTheme: %v", err)
	}
	if err := mc1.SetScrollbackLimit(2 << 20); err != nil {
		t.Fatalf("SetScrollbackLimit: %v", err)
	}
	if err := mc1.Clear(false); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if err := mc1.Resync(); err != nil {
		t.Fatalf("Resync: %v", err)
	}

	if err := mc1.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	_ = mc1.Close()

	mgr2 := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr2.Close()

	mc2, res, err := mgr2.AttachExistingPixels(ctx, ref, 0, 0, 0, 0, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("AttachExistingPixels: %v", err)
	}
	defer func() { _ = mc2.Close() }()

	if res.Cols != 132 || res.Rows != 43 || res.CellWidth != 10 || res.CellHeight != 20 {
		t.Fatalf("geometry not preserved on zero-size attach: got %dx%d (%dx%d)",
			res.Cols, res.Rows, res.CellWidth, res.CellHeight)
	}
	if res.PromptCount != 2 || res.PromptPhase != "input" || res.LastExitCode == nil || *res.LastExitCode != 7 {
		t.Fatalf("prompt metadata mismatch: count=%d phase=%q exit=%v",
			res.PromptCount, res.PromptPhase, res.LastExitCode)
	}
	if !res.Win32InputMode {
		t.Fatal("expected Win32InputMode=true in AttachResult")
	}
	col2 := newMirrorCollector(mc2)
	col2.waitContains(t, "\x1b[?9001h", 3*time.Second)
}

func TestMirrorConnChunkReassemblyResizeOrderAndExitDrain(t *testing.T) {
	mc := newMirrorConn(nil, "asm", terminal.ShellIntegrationHooks{})
	defer mc.closeLocalReader()

	var events []string
	var evMu sync.Mutex
	mc.SetResizeHandler(func(cols, rows int) {
		evMu.Lock()
		events = append(events, "resize")
		evMu.Unlock()
	})

	mc.pushFrame(FrameNotification{
		Kind: uint8(core.FrameResize),
		Cols: 110,
		Rows: 35,
	})
	utf8Text := []byte("你好世界-FULL-FRAME-END")
	mc.pushFrame(FrameNotification{
		Kind:     uint8(core.FrameFull),
		Epoch:    2,
		Sequence: 1,
		Cols:     110,
		Rows:     35,
		ChunkIdx: 0,
		ChunkCnt: 3,
		Payload:  utf8Text[:5],
	})
	mc.pushFrame(FrameNotification{
		Kind:     uint8(core.FrameFull),
		Epoch:    2,
		Sequence: 1,
		Cols:     110,
		Rows:     35,
		ChunkIdx: 1,
		ChunkCnt: 3,
		Payload:  utf8Text[5:12],
	})
	mc.pushFrame(FrameNotification{
		Kind:     uint8(core.FrameFull),
		Epoch:    2,
		Sequence: 1,
		Cols:     110,
		Rows:     35,
		ChunkIdx: 2,
		ChunkCnt: 3,
		Payload:  utf8Text[12:],
	})
	mc.markExited(0)

	got, err := io.ReadAll(mc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != string(utf8Text) {
		t.Fatalf("reassembled bytes = %q, want %q", string(got), string(utf8Text))
	}
	evMu.Lock()
	if len(events) != 1 || events[0] != "resize" {
		evMu.Unlock()
		t.Fatalf("expected 1 resize callback before payload, got %v", events)
	}
	evMu.Unlock()
	cols, rows, _, _ := mc.Dimensions()
	if cols != 110 || rows != 35 {
		t.Fatalf("Dimensions = %dx%d, want 110x35", cols, rows)
	}
}

func TestPTYHostStartupZeroSessionIdleExit(t *testing.T) {
	var idleFired atomic.Bool
	_, _, cleanup := startInProcessHost(t, 100*time.Millisecond, 100*time.Millisecond, func() {
		idleFired.Store(true)
	})
	defer cleanup()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if idleFired.Load() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("expected idle exit callback on zero-session startup")
}

func TestPTYHostListOrphanSessionsAndAutoRedial(t *testing.T) {
	loadTestGhosttyOrSkip(t)

	dataDir := t.TempDir()
	_, ep, cleanup := startInProcessHost(t, 10*time.Second, 10*time.Second, nil)
	defer cleanup()

	leasePath, err := ipc.WriteHostLease(dataDir, ipc.HostLease{
		Role:            "pty",
		Version:         "test-1",
		BinaryHash:      "deadbeef1234",
		ProtocolVersion: ProtocolVersion,
		EndpointKind:    string(ep.Kind),
		EndpointAddress: ep.Address,
	})
	if err != nil {
		t.Fatalf("WriteHostLease: %v", err)
	}
	defer ipc.RemoveHostLease(leasePath)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr := NewManager(ManagerConfig{DataDir: dataDir, DefaultEndpoint: &ep})
	defer mgr.Close()

	mc, _, err := mgr.CreateAndAttach(ctx, CreateParams{
		Command:          testInteractiveShellCommand(),
		CWD:              t.TempDir(),
		Host:             string(terminal.HostLocal),
		Shell:            string(terminal.ShellCmd),
		ShellIntegration: true,
		Cols:             104,
		Rows:             32,
		CellWidth:        9,
		CellHeight:       18,
	}, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("CreateAndAttach: %v", err)
	}
	col := newMirrorCollector(mc)
	sid := mc.HostRef().SessionID

	oldCli := mc.currentClient()
	_ = oldCli.cli.Close()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cur := mc.currentClient(); cur != nil && cur != oldCli && !cur.Closed() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur := mc.currentClient(); cur == nil || cur == oldCli || cur.Closed() {
		t.Fatal("MirrorConn did not auto-redial after transient pipe drop")
	}
	if _, err := mc.Write([]byte("echo AFTER_REDIAL_OK\r\n")); err != nil {
		t.Fatalf("Write after auto-redial: %v", err)
	}
	col.waitContains(t, "AFTER_REDIAL_OK", 5*time.Second)

	if err := mc.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	_ = mc.Close()

	scanner := NewManager(ManagerConfig{DataDir: dataDir})
	defer scanner.Close()
	orphans, err := scanner.ListOrphanSessions(ctx)
	if err != nil {
		t.Fatalf("ListOrphanSessions: %v", err)
	}
	if len(orphans) != 1 || orphans[0].Ref.SessionID != sid {
		t.Fatalf("orphans = %+v, want session %q", orphans, sid)
	}
	if orphans[0].Summary.Cols != 104 || orphans[0].Summary.Rows != 32 {
		t.Fatalf("orphan dims = %dx%d, want 104x32", orphans[0].Summary.Cols, orphans[0].Summary.Rows)
	}
}

func TestMirrorConnAcceptsOversizedSingleFullFrameWithoutResync(t *testing.T) {
	mc := newMirrorConn(nil, "sess-oversize", terminal.ShellIntegrationHooks{})
	payload := bytes.Repeat([]byte("A"), maxMirrorQueueBytes+(1<<20))
	mc.frameMu.Lock()
	needResync := mc.enqueueCompleteFrameLocked(readyFrame{
		kind:    uint8(core.FrameFull),
		cols:    120,
		rows:    40,
		payload: payload,
	})
	readyCount := len(mc.ready)
	readyBytes := mc.frameBytes
	mc.frameMu.Unlock()
	if needResync {
		t.Fatal("oversized single FrameFull triggered resync loop")
	}
	if readyCount != 1 || readyBytes != len(payload) {
		t.Fatalf("ready=%d bytes=%d, want 1/%d", readyCount, readyBytes, len(payload))
	}
}

func TestBinaryV2FrameDeliveryAndV1Fallback(t *testing.T) {
	raw := encodeBinaryFrameV2("sess-bin", 7, 42, uint8(core.FrameDelta), 120, 40, 1, 3, []byte("hello\x00\nvt"))
	fn, ok := decodeBinaryFrameV2(raw[ipc.BinaryFrameHeaderSize:])
	if !ok {
		t.Fatal("decodeBinaryFrameV2 returned false")
	}
	if fn.SessionID != "sess-bin" || fn.Epoch != 7 || fn.Sequence != 42 ||
		fn.Kind != uint8(core.FrameDelta) || fn.Cols != 120 || fn.Rows != 40 ||
		fn.ChunkIdx != 1 || fn.ChunkCnt != 3 || string(fn.Payload) != "hello\x00\nvt" {
		t.Fatalf("decoded mismatch: %+v", fn)
	}

	loadTestGhosttyOrSkip(t)
	_, ep, cleanup := startInProcessHost(t, 5*time.Second, 30*time.Second, nil)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cV2, err := Dial(ctx, ep)
	if err != nil {
		t.Fatalf("Dial v2: %v", err)
	}
	defer cV2.Close()
	if !cV2.HasFeature(FeatureMirrorBinaryV2) || !cV2.HasFeature(FeatureCompressV1) {
		t.Fatalf("expected binary-v2 & compress-v1 features advertised")
	}

	created, err := cV2.Create(ctx, CreateParams{
		Command: testInteractiveShellCommand(),
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	mcV2, _, err := cV2.Attach(ctx, AttachParams{SessionID: created.SessionID}, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("Attach v2: %v", err)
	}
	colV2 := newMirrorCollector(mcV2)
	if _, err := mcV2.Write([]byte("echo BINARY_V2_OK\r\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	colV2.waitContains(t, "BINARY_V2_OK", 5*time.Second)
	if err := mcV2.Compress(0); err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if err := mcV2.Detach(); err != nil {
		t.Fatalf("Detach v2: %v", err)
	}

	cV1, err := Dial(ctx, ep)
	if err != nil {
		t.Fatalf("Dial v1: %v", err)
	}
	defer cV1.Close()
	cV1.disableBinaryV2.Store(true)
	mcV1, _, err := cV1.Attach(ctx, AttachParams{SessionID: created.SessionID}, terminal.ShellIntegrationHooks{})
	if err != nil {
		t.Fatalf("Attach v1 fallback: %v", err)
	}
	colV1 := newMirrorCollector(mcV1)
	colV1.waitContains(t, "BINARY_V2_OK", 5*time.Second)
	_ = mcV1.Close()
}
