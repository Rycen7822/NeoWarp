package pty

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
	"github.com/egoist/mygo/plugins/terminal/core"
)

func requireVTLoaded(t *testing.T) {
	t.Helper()
	if err := core.Load(core.LoadOptions{}); err != nil {
		t.Fatalf("core.Load failed (ensure MYGO_GHOSTTY_VT is set): %v", err)
	}
}

type duplexConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func newDuplexPair() (*duplexConn, *duplexConn) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return &duplexConn{r: r1, w: w2}, &duplexConn{r: r2, w: w1}
}

func (d *duplexConn) Read(p []byte) (int, error)  { return d.r.Read(p) }
func (d *duplexConn) Write(p []byte) (int, error) { return d.w.Write(p) }
func (d *duplexConn) Close() error {
	_ = d.w.Close()
	return d.r.Close()
}

func TestZeroMirrorAllocationsWithZeroAttachedClients(t *testing.T) {
	requireVTLoaded(t)
	beforeHandles := core.LiveStats()

	mgr := NewManager(ManagerOptions{})
	t.Cleanup(func() { _ = mgr.Close() })

	hs, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID: "zero-clients",
		Offline:   true,
		Cols:      80,
		Rows:      24,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	// Heavy VT output + rapid resizes with 0 attached clients must emit 0 Mirror frames.
	for i := range 100 {
		hs.Feed([]byte(fmt.Sprintf("headless-line-%03d\r\n", i)))
		if i%20 == 0 {
			if err := hs.Resize(uint16(60+i%40), uint16(15+i%10)); err != nil {
				t.Fatalf("Resize: %v", err)
			}
		}
	}

	st := hs.Stats()
	if st.ActiveClients != 0 || st.ActiveMirrors != 0 || st.FramesEmitted != 0 || st.MirrorBytesEmitted != 0 {
		t.Fatalf("expected 0 mirror activity with 0 clients, got %+v", st)
	}
	if core.LiveStats().Mirrors != beforeHandles.Mirrors {
		t.Fatalf("expected 0 live core Mirrors, got %d (baseline %d)", core.LiveStats().Mirrors, beforeHandles.Mirrors)
	}

	// Attach one client, consume initial full frame, then detach cleanly.
	att, err := hs.Attach(AttachmentOptions{})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	f0, err := att.Next(ctx)
	if err != nil {
		t.Fatalf("Next initial frame: %v", err)
	}
	if f0.Header.Epoch != 1 || f0.Header.Sequence != 0 || !f0.Header.Full {
		t.Fatalf("unexpected initial frame header: %+v", f0.Header)
	}

	// Detach immediately releases core.Mirror and stops all frame generation.
	att.Close()
	afterDetach := hs.Stats()
	if afterDetach.ActiveClients != 0 || afterDetach.ActiveMirrors != 0 {
		t.Fatalf("detach did not release mirror immediately: %+v", afterDetach)
	}
	if core.LiveStats().Mirrors != beforeHandles.Mirrors {
		t.Fatalf("mirror handle leaked after detach: got %d, want %d", core.LiveStats().Mirrors, beforeHandles.Mirrors)
	}

	framesAfterDetach := afterDetach.FramesEmitted
	for i := range 50 {
		hs.Feed([]byte(fmt.Sprintf("post-detach-%d\r\n", i)))
	}
	if hs.Stats().FramesEmitted != framesAfterDetach {
		t.Fatalf("frames emitted after detach: got %d, want %d", hs.Stats().FramesEmitted, framesAfterDetach)
	}

	_ = mgr.Close()
	if got := core.LiveStats(); got != beforeHandles {
		t.Fatalf("handle leak detected: before=%+v after=%+v", beforeHandles, got)
	}
}

func TestMirrorStrictResizeAndIncrementalOrderingRapidResizes(t *testing.T) {
	requireVTLoaded(t)
	beforeHandles := core.LiveStats()

	mgr := NewManager(ManagerOptions{})
	defer func() {
		_ = mgr.Close()
		if got := core.LiveStats(); got != beforeHandles {
			t.Errorf("handle leak: before=%+v after=%+v", beforeHandles, got)
		}
	}()

	hs, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID: "rapid-resize",
		Offline:   true,
		Cols:      40,
		Rows:      10,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	hs.Feed([]byte("INIT_40x10"))

	// Wire full runnerv1 ServeConn <-> RPCClient over duplex pipes.
	srvConn, cliConn := newDuplexPair()
	srvCtx, cancelSrv := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- ServeConn(srvCtx, srvConn, mgr, ServerOptions{
			QueueOpts: AttachmentOptions{MaxQueueFrames: 256, MaxQueueBytes: 8 << 20},
		})
	}()
	defer func() {
		_ = cliConn.Close()
		_ = srvConn.Close()
		cancelSrv()
		<-srvDone
	}()

	rpc := NewRPCClient(cliConn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hello, err := rpc.Hello(ctx, "test-gui")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.ProtocolVersion != runnerv1.Version1 {
		t.Fatalf("unexpected hello: %+v", hello)
	}

	const ch uint16 = runnerv1.ChannelFirstDynamic
	stream, err := rpc.AttachPTY(ctx, "rapid-resize", ch)
	if err != nil {
		t.Fatalf("AttachPTY: %v", err)
	}
	if stream.Epoch != 1 {
		t.Fatalf("attach epoch = %d, want 1", stream.Epoch)
	}

	mc, err := NewMirrorClient("rapid-resize", core.LoadOptions{}, nil)
	if err != nil {
		t.Fatalf("NewMirrorClient: %v", err)
	}
	defer func() { _ = mc.Close() }()

	// Consume initial Full frame (epoch=1, seq=0, 40x10).
	f0, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("initial Next: %v", err)
	}
	if f0.Header.Epoch != 1 || f0.Header.Sequence != 0 || !f0.Header.Full || f0.Header.Cols != 40 || f0.Header.Rows != 10 {
		t.Fatalf("unexpected initial frame header: %+v", f0.Header)
	}
	if err := mc.Apply(f0.Header, f0.State); err != nil {
		t.Fatalf("Apply f0: %v", err)
	}

	// Interleave rapid resizes and incremental outputs on the single ordered stream.
	sizes := [][2]uint16{
		{60, 14}, {80, 20}, {50, 12}, {100, 30}, {70, 18},
		{120, 36}, {45, 11}, {90, 24}, {110, 28}, {64, 16},
	}
	for i, sz := range sizes {
		if err := rpc.ResizePTY(ctx, "rapid-resize", sz[0], sz[1]); err != nil {
			t.Fatalf("ResizePTY #%d (%dx%d): %v", i, sz[0], sz[1], err)
		}
		hs.Feed([]byte(fmt.Sprintf("\r\nMARK_%02d_%dx%d", i, sz[0], sz[1])))
	}
	hs.Feed([]byte("\r\nFINAL_SYNC_MARKER"))

	// Drain frames until client reconstructs FINAL_SYNC_MARKER at final dimensions 64x16.
	// Every single frame MUST pass MirrorCursor.Accept with zero gaps and ordered dimensions!
	var prevEpoch uint64 = 1
	var prevSeq uint64 = 0
	seenSizes := make(map[[2]uint16]bool)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		fctx, fcancel := context.WithTimeout(ctx, 200*time.Millisecond)
		wf, err := stream.Next(fctx)
		fcancel()
		if err != nil {
			if strings.Contains(mc.Text(), "FINAL_SYNC_MARKER") {
				break
			}
			t.Fatalf("Next while draining rapid resizes: %v (client text=%q)", err, mc.Text())
		}
		// Strictly ordered epoch/sequence verification.
		if wf.Header.Epoch == prevEpoch && wf.Header.Sequence != prevSeq+1 {
			t.Fatalf("sequence gap: got E=%d S=%d after E=%d S=%d", wf.Header.Epoch, wf.Header.Sequence, prevEpoch, prevSeq)
		}
		if err := mc.Apply(wf.Header, wf.State); err != nil {
			t.Fatalf("MirrorClient.Apply rejected frame %+v: %v", wf.Header, err)
		}
		// Dimensions must already match header immediately after Apply.
		c, r := mc.Dimensions()
		if c != wf.Header.Cols || r != wf.Header.Rows {
			t.Fatalf("post-Apply dims = %dx%d, want %dx%d", c, r, wf.Header.Cols, wf.Header.Rows)
		}
		seenSizes[[2]uint16{c, r}] = true
		prevEpoch, prevSeq = wf.Header.Epoch, wf.Header.Sequence
		if c == 64 && r == 16 && strings.Contains(mc.Text(), "FINAL_SYNC_MARKER") {
			break
		}
	}

	gotCols, gotRows := mc.Dimensions()
	if gotCols != 64 || gotRows != 16 {
		t.Fatalf("final client dims = %dx%d, want 64x16", gotCols, gotRows)
	}
	if !strings.Contains(mc.Text(), "FINAL_SYNC_MARKER") {
		t.Fatalf("client missing FINAL_SYNC_MARKER:\nclient=%q\nhost=%q", mc.Text(), hs.Text())
	}
	if mc.Text() != hs.Text() {
		t.Fatalf("final reconstructed VT text mismatch:\nclient=%q\nhost=%q", mc.Text(), hs.Text())
	}
	if len(seenSizes) < 5 {
		t.Fatalf("expected multiple distinct resized dimensions applied in-stream, saw %v", seenSizes)
	}
	if err := rpc.DetachPTY(ctx, "rapid-resize", ch); err != nil {
		t.Fatalf("DetachPTY: %v", err)
	}
}

func TestSlowConsumerOverflowResetsToNextEpochFullResync(t *testing.T) {
	requireVTLoaded(t)

	for _, tc := range []struct {
		name string
		opts AttachmentOptions
	}{
		{"frame-budget", AttachmentOptions{MaxQueueFrames: 2, MaxQueueBytes: 1 << 20}},
		{"byte-budget", AttachmentOptions{MaxQueueFrames: 64, MaxQueueBytes: 120}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewManager(ManagerOptions{})
			defer func() { _ = mgr.Close() }()

			hs, err := mgr.OpenSession(context.Background(), OpenOptions{
				SessionID: "slow-" + tc.name,
				Offline:   true,
				Cols:      50,
				Rows:      10,
			})
			if err != nil {
				t.Fatalf("OpenSession: %v", err)
			}
			hs.Feed([]byte("EPOCH1_INITIAL"))

			att, err := hs.Attach(tc.opts)
			if err != nil {
				t.Fatalf("Attach: %v", err)
			}
			defer att.Close()

			mc, err := NewMirrorClient("slow-"+tc.name, core.LoadOptions{}, nil)
			if err != nil {
				t.Fatalf("NewMirrorClient: %v", err)
			}
			defer func() { _ = mc.Close() }()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			// Consume initial epoch=1, seq=0 Full frame.
			f0, err := att.Next(ctx)
			if err != nil {
				t.Fatalf("Next initial: %v", err)
			}
			if f0.Header.Epoch != 1 || f0.Header.Sequence != 0 || !f0.Header.Full {
				t.Fatalf("unexpected initial frame: %+v", f0.Header)
			}
			if err := mc.Apply(f0.Header, f0.State); err != nil {
				t.Fatalf("Apply f0: %v", err)
			}

			// Simulate slow consumer: stop calling Next while flooding output + resize.
			for i := range 20 {
				hs.Feed([]byte(fmt.Sprintf("\r\nBURST_LINE_%02d_PADDING_TEXT_TO_EXCEED_BUDGET", i)))
				att.Pump()
			}
			if err := hs.Resize(72, 18); err != nil {
				t.Fatalf("Resize during slow consumer: %v", err)
			}
			hs.Feed([]byte("\r\nLATEST_AFTER_OVERFLOW"))
			att.Pump()

			st := att.Stats()
			if st.SlowConsumerResets == 0 {
				t.Fatalf("expected SlowConsumerResets > 0, got %+v", st)
			}
			if st.QueuedFrames != 0 || st.QueuedBytes != 0 {
				t.Fatalf("expected aborted queue empty after Reset, got %+v", st)
			}

			// Consumer resumes: MUST receive epoch+1, seq=0, Full=true at latest 72x18!
			resync, err := att.Next(ctx)
			if err != nil {
				t.Fatalf("Next resync: %v", err)
			}
			if resync.Header.Epoch <= 1 || resync.Header.Sequence != 0 || !resync.Header.Full {
				t.Fatalf("expected fresh epoch+1 seq=0 Full=true resync, got %+v", resync.Header)
			}
			if resync.Header.Cols != 72 || resync.Header.Rows != 18 {
				t.Fatalf("resync dims = %dx%d, want 72x18", resync.Header.Cols, resync.Header.Rows)
			}
			if err := mc.Apply(resync.Header, resync.State); err != nil {
				t.Fatalf("MirrorClient rejected resync frame: %v", err)
			}
			if !strings.Contains(mc.Text(), "LATEST_AFTER_OVERFLOW") {
				t.Fatalf("resynced client missing latest state:\n%q", mc.Text())
			}

			// Subsequent delta continues cleanly at (newEpoch, seq=1).
			hs.Feed([]byte("\r\nPOST_RESYNC_DELTA"))
			delta, err := att.Next(ctx)
			if err != nil {
				t.Fatalf("Next post-resync delta: %v", err)
			}
			if delta.Header.Epoch != resync.Header.Epoch || delta.Header.Sequence != 1 {
				t.Fatalf("expected (E=%d, S=1), got %+v", resync.Header.Epoch, delta.Header)
			}
			if err := mc.Apply(delta.Header, delta.State); err != nil {
				t.Fatalf("Apply post-resync delta: %v", err)
			}
			if !strings.Contains(mc.Text(), "POST_RESYNC_DELTA") {
				t.Fatalf("client missing POST_RESYNC_DELTA:\n%q", mc.Text())
			}
		})
	}
}

func TestSessionSurvivesGUIDisconnectAndReattachesCleanly(t *testing.T) {
	requireVTLoaded(t)

	fj, err := journal.Open(t.TempDir() + "/pty-journal.jsonl")
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer func() { _ = fj.Close() }()

	mgr := NewManager(ManagerOptions{Journal: fj})
	defer func() { _ = mgr.Close() }()

	hs, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID:  "persistent-1",
		Offline:    true,
		FenceToken: 2,
		Cols:       80,
		Rows:       24,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	hs.Feed([]byte("BEFORE_DISCONNECT"))

	// GUI Connection #1 attaches and receives epoch 1.
	srv1, cli1 := newDuplexPair()
	srv1Done := make(chan error, 1)
	go func() { srv1Done <- ServeConn(context.Background(), srv1, mgr, ServerOptions{}) }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rpc1 := NewRPCClient(cli1)
	if _, err := rpc1.Hello(ctx, "gui-1"); err != nil {
		t.Fatalf("gui-1 Hello: %v", err)
	}
	stream1, err := rpc1.AttachPTY(ctx, "persistent-1", 16)
	if err != nil {
		t.Fatalf("gui-1 AttachPTY: %v", err)
	}
	f1, err := stream1.Next(ctx)
	if err != nil || f1.Header.Epoch != 1 || f1.Header.Sequence != 0 || !f1.Header.Full {
		t.Fatalf("gui-1 initial frame = (%+v, %v)", f1.Header, err)
	}

	// Abruptly disconnect GUI #1 (without calling pty.detach).
	_ = cli1.Close()
	_ = srv1.Close()
	select {
	case <-srv1Done:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn #1 did not exit on disconnect")
	}

	// Immediately after GUI #1 disconnect: mirror released, 0 frames emitted while detached, session STILL alive!
	if st := hs.Stats(); st.ActiveClients != 0 || st.ActiveMirrors != 0 || st.Closed {
		t.Fatalf("session state after GUI disconnect: %+v", st)
	}
	emittedBefore := hs.Stats().FramesEmitted
	hs.Feed([]byte("\r\nPRODUCED_WHILE_GUI_DISCONNECTED"))
	if hs.Stats().FramesEmitted != emittedBefore {
		t.Fatalf("unexpected Mirror frame generated while 0 clients attached")
	}

	// GUI Connection #2 reconnects to the SAME Manager & session.
	srv2, cli2 := newDuplexPair()
	srv2Done := make(chan error, 1)
	go func() { srv2Done <- ServeConn(context.Background(), srv2, mgr, ServerOptions{}) }()
	defer func() {
		_ = cli2.Close()
		_ = srv2.Close()
		<-srv2Done
	}()

	rpc2 := NewRPCClient(cli2)
	if _, err := rpc2.Hello(ctx, "gui-2"); err != nil {
		t.Fatalf("gui-2 Hello: %v", err)
	}
	stream2, err := rpc2.AttachPTY(ctx, "persistent-1", 16)
	if err != nil {
		t.Fatalf("gui-2 AttachPTY: %v", err)
	}
	if stream2.Epoch <= stream1.Epoch {
		t.Fatalf("reattach epoch %d must be > prior epoch %d", stream2.Epoch, stream1.Epoch)
	}

	mc2, err := NewMirrorClient("persistent-1", core.LoadOptions{}, nil)
	if err != nil {
		t.Fatalf("NewMirrorClient: %v", err)
	}
	defer func() { _ = mc2.Close() }()

	f2, err := stream2.Next(ctx)
	if err != nil {
		t.Fatalf("gui-2 Next: %v", err)
	}
	if f2.Header.Epoch != stream2.Epoch || f2.Header.Sequence != 0 || !f2.Header.Full {
		t.Fatalf("gui-2 initial frame = %+v, want epoch=%d seq=0 Full=true", f2.Header, stream2.Epoch)
	}
	if err := mc2.Apply(f2.Header, f2.State); err != nil {
		t.Fatalf("mc2.Apply: %v", err)
	}
	if !strings.Contains(mc2.Text(), "PRODUCED_WHILE_GUI_DISCONNECTED") {
		t.Fatalf("reconnected GUI missing output emitted during disconnect:\n%q", mc2.Text())
	}

	// Verify job.status and stale-fence rejection on job.cancel over RPC.
	status, err := rpc2.JobStatus(ctx, "persistent-1")
	if err != nil || status.State != string(runner.JobRunning) {
		t.Fatalf("JobStatus = (%+v, %v), want running", status, err)
	}
	_, err = rpc2.JobCancel(ctx, "persistent-1", 1) // stale: session has FenceToken=2
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeStaleFence {
		t.Fatalf("stale JobCancel err = %v, want CodeStaleFence", err)
	}
	// Session must STILL be running after stale cancel!
	if hs.Stats().Closed {
		t.Fatal("stale JobCancel closed session")
	}
	// Valid cancel with fence=2 succeeds.
	cancelled, err := rpc2.JobCancel(ctx, "persistent-1", 2)
	if err != nil || cancelled.State != string(runner.JobCancelled) {
		t.Fatalf("valid JobCancel = (%+v, %v), want cancelled", cancelled, err)
	}
	statusAfter, err := rpc2.JobStatus(ctx, "persistent-1")
	if err != nil || statusAfter.State != string(runner.JobCancelled) {
		t.Fatalf("JobStatus after cancel = (%+v, %v), want cancelled", statusAfter, err)
	}
}

type failWriteRW struct {
	r        io.Reader
	writeErr error
}

func (f *failWriteRW) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *failWriteRW) Write([]byte) (int, error)  { return 0, f.writeErr }

func TestAttachWriteFailureCleansUpWithoutDeadlock(t *testing.T) {
	requireVTLoaded(t)
	beforeHandles := core.LiveStats()

	mgr := NewManager(ManagerOptions{})
	defer func() {
		_ = mgr.Close()
		if got := core.LiveStats(); got != beforeHandles {
			t.Errorf("handle leak after attach write failure: before=%+v after=%+v", beforeHandles, got)
		}
	}()

	hs, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID: "attach-fail",
		Offline:   true,
		Cols:      80,
		Rows:      24,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	// Build a valid pty.attach JSON-RPC control frame.
	id := uint64(1)
	rawParams, err := json.Marshal(runnerv1.PTYAttachParams{
		SessionID: "attach-fail",
		Channel:   runnerv1.ChannelFirstDynamic,
	})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	reqPayload, err := json.Marshal(runnerv1.Request{
		JSONRPC: runnerv1.JSONRPCVersion,
		ID:      &id,
		Method:  runnerv1.MethodPTYAttach,
		Params:  rawParams,
	})
	if err != nil {
		t.Fatalf("marshal req: %v", err)
	}
	wireBytes, err := runnerv1.Encode(nil, runnerv1.Frame{
		Channel: runnerv1.ChannelControl,
		Kind:    runnerv1.KindControl,
		Payload: reqPayload,
	})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	writeBoom := errors.New("simulated broken pipe on attach response")
	rw := &failWriteRW{r: bytes.NewReader(wireBytes), writeErr: writeBoom}

	done := make(chan error, 1)
	go func() {
		done <- ServeConn(context.Background(), rw, mgr, ServerOptions{})
	}()

	select {
	case err := <-done:
		if !errors.Is(err, writeBoom) {
			t.Fatalf("ServeConn err = %v, want %v", err, writeBoom)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn deadlocked on pty.attach writeResponse failure")
	}

	if st := hs.Stats(); st.ActiveClients != 0 || st.ActiveMirrors != 0 {
		t.Fatalf("attach write failure leaked client/mirror: %+v", st)
	}
}

func TestFastExitingSessionPreservesPIDAndStartTimeAndRejectsConcurrentOpen(t *testing.T) {
	requireVTLoaded(t)

	fj, err := journal.Open(t.TempDir() + "/fast-exit.jsonl")
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer func() { _ = fj.Close() }()

	mgr := NewManager(ManagerOptions{Journal: fj})
	defer func() { _ = mgr.Close() }()

	var argv []string
	if runtime.GOOS == "windows" {
		argv = []string{"cmd.exe", "/c", "exit", "7"}
	} else {
		argv = []string{"/bin/sh", "-c", "exit 7"}
	}

	hs, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID:  "fast-exit-7",
		FenceToken: 3,
		Argv:       argv,
		Cols:       80,
		Rows:       24,
	})
	if err != nil {
		t.Fatalf("OpenSession fast-exit: %v", err)
	}

	select {
	case <-hs.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("fast-exiting session did not finish in time")
	}

	// Wait briefly for journal JobExited callback to complete.
	var rec runner.JournalRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var getErr error
		rec, getErr = fj.Get(context.Background(), "fast-exit-7")
		if getErr == nil && rec.State == runner.JobExited {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if rec.State != runner.JobExited {
		t.Fatalf("final journal state = %q, want exited (rec=%+v)", rec.State, rec)
	}
	if rec.PID <= 0 || rec.ProcessStartTime == 0 {
		t.Fatalf("fast-exiting JobExited lost PID/StartTime: %+v", rec)
	}
	if !rec.Identity().Same(hs.Identity()) {
		t.Fatalf("journal identity %+v != session identity %+v", rec.Identity(), hs.Identity())
	}
	if rec.ExitCode == nil || *rec.ExitCode != 7 {
		t.Fatalf("fast-exiting ExitCode = %v, want 7", rec.ExitCode)
	}

	// Concurrent OpenSession with identical ID must allow only one winner.
	const contenders = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	succeeded := 0
	var dupErrs int
	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, openErr := mgr.OpenSession(context.Background(), OpenOptions{
				SessionID: "concurrent-dup",
				Offline:   true,
				Cols:      80,
				Rows:      24,
			})
			mu.Lock()
			switch {
			case openErr == nil:
				succeeded++
			case errors.Is(openErr, ErrSessionExists):
				dupErrs++
			default:
				t.Errorf("unexpected concurrent OpenSession err: %v", openErr)
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if succeeded != 1 || dupErrs != contenders-1 {
		t.Fatalf("concurrent opens: succeeded=%d dupErrs=%d, want 1 and %d", succeeded, dupErrs, contenders-1)
	}
}

func TestSlowMirrorStreamDoesNotDeadlockChannel0OrDetach(t *testing.T) {
	requireVTLoaded(t)

	mgr := NewManager(ManagerOptions{})
	defer func() { _ = mgr.Close() }()

	slowSess, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID: "slow-stream-a",
		Offline:   true,
		Cols:      60,
		Rows:      12,
	})
	if err != nil {
		t.Fatalf("OpenSession slow-stream-a: %v", err)
	}
	sibSess, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID: "sibling-b",
		Offline:   true,
		Cols:      60,
		Rows:      12,
	})
	if err != nil {
		t.Fatalf("OpenSession sibling-b: %v", err)
	}
	sibSess.Feed([]byte("SIBLING_READY"))

	srvConn, cliConn := newDuplexPair()
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- ServeConn(context.Background(), srvConn, mgr, ServerOptions{
			QueueOpts: AttachmentOptions{MaxQueueFrames: 512, MaxQueueBytes: 16 << 20},
		})
	}()
	defer func() {
		_ = cliConn.Close()
		_ = srvConn.Close()
		<-srvDone
	}()

	rpc := NewRPCClient(cliConn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := rpc.Hello(ctx, "slow-stream-test"); err != nil {
		t.Fatalf("Hello: %v", err)
	}

	// Attach channel 16 (slow/unconsumed) and channel 17 (healthy sibling).
	slowStream, err := rpc.AttachPTY(ctx, "slow-stream-a", 16)
	if err != nil {
		t.Fatalf("AttachPTY slow-stream-a: %v", err)
	}
	sibStream, err := rpc.AttachPTY(ctx, "sibling-b", 17)
	if err != nil {
		t.Fatalf("AttachPTY sibling-b: %v", err)
	}

	// Flood >200 frames onto slow-stream-a WITHOUT ever calling slowStream.Next()!
	// This exceeds MirrorStream's 128-frame local buffer.
	for i := range 220 {
		slowSess.Feed([]byte(fmt.Sprintf("FLOOD_%03d\r\n", i)))
		slowSess.pumpAllAttachments()
	}

	// Wait briefly for frames to hit RPCClient.readLoop and trigger non-blocking drop.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && slowStream.Dropped() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if slowStream.Dropped() == 0 {
		t.Fatal("expected slowStream.Dropped() > 0 after flooding >128 unconsumed frames")
	}

	// Channel 0 RPC MUST remain completely responsive (zero head-of-line deadlock!).
	st, err := rpc.JobStatus(ctx, "slow-stream-a")
	if err != nil || st.State != string(runner.JobRunning) {
		t.Fatalf("JobStatus during slow stream = (%+v, %v), want running", st, err)
	}

	// Sibling channel 17 MUST continue delivering frames cleanly!
	sibFrame, err := sibStream.Next(ctx)
	if err != nil || !sibFrame.Header.Full || sibFrame.Header.Sequence != 0 {
		t.Fatalf("sibling stream blocked or invalid: (%+v, %v)", sibFrame.Header, err)
	}

	// DetachPTY on stalled channel 16 MUST succeed promptly without deadlocking!
	if err := rpc.DetachPTY(ctx, "slow-stream-a", 16); err != nil {
		t.Fatalf("DetachPTY on stalled stream failed: %v", err)
	}
	if stats := slowSess.Stats(); stats.ActiveClients != 0 || stats.ActiveMirrors != 0 {
		t.Fatalf("slow-stream-a mirrors not released on detach: %+v", stats)
	}
	if err := rpc.DetachPTY(ctx, "sibling-b", 17); err != nil {
		t.Fatalf("DetachPTY sibling-b: %v", err)
	}
}

func TestResolveProcessIdentityLiveAndFastExitFallback(t *testing.T) {
	ctx := context.Background()
	spawnTime := time.Date(2026, 12, 12, 2, 56, 34, 532_627_000, time.UTC)
	wantFallback := uint64(spawnTime.UnixNano())

	t.Run("preserves exact OS start time for live process", func(t *testing.T) {
		const livePID = 4242
		const osStart uint64 = 123_456_789_000
		insp := journal.ProcessInspectorFunc(func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
			if pid != livePID {
				return runner.ProcessIdentity{}, false, nil
			}
			return runner.ProcessIdentity{PID: livePID, StartTime: osStart}, true, nil
		})
		got := resolveProcessIdentity(ctx, insp, livePID, spawnTime)
		if got.PID != livePID || got.StartTime != osStart {
			t.Fatalf("resolveProcessIdentity(live) = %+v, want {PID:%d StartTime:%d}", got, livePID, osStart)
		}

		// Reconcile confirms exact match and rejects PID reuse with a different OS start time.
		mem := journal.NewMemoryJournal()
		if err := mem.Append(ctx, runner.JournalRecord{
			JobID: "live-job", OperationID: "op-live", FenceToken: 1,
			PID: got.PID, ProcessStartTime: got.StartTime, StartedAt: spawnTime, State: runner.JobRunning,
		}); err != nil {
			t.Fatalf("append live-job: %v", err)
		}
		rep, err := mem.Reconcile(ctx, insp)
		if err != nil || len(rep.Running) != 1 || len(rep.PIDReused) != 0 {
			t.Fatalf("reconcile exact live match = (%+v, %v), want 1 Running", rep, err)
		}
		reusedInsp := journal.ProcessInspectorFunc(func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
			return runner.ProcessIdentity{PID: pid, StartTime: osStart + 1_000}, true, nil
		})
		repReused, err := mem.Reconcile(ctx, reusedInsp)
		if err != nil || len(repReused.Running) != 0 || len(repReused.PIDReused) != 1 {
			t.Fatalf("reconcile reused PID = (%+v, %v), want 1 PIDReused", repReused, err)
		}
	})

	t.Run("falls back deterministically when child exits before lookup", func(t *testing.T) {
		cases := []struct {
			name string
			insp journal.ProcessInspectorFunc
		}{
			{
				name: "already-exited",
				insp: func(_ context.Context, _ int) (runner.ProcessIdentity, bool, error) {
					return runner.ProcessIdentity{}, false, nil
				},
			},
			{
				name: "zero-starttime",
				insp: func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
					return runner.ProcessIdentity{PID: pid, StartTime: 0}, true, nil
				},
			},
			{
				name: "lookup-error",
				insp: func(_ context.Context, _ int) (runner.ProcessIdentity, bool, error) {
					return runner.ProcessIdentity{}, false, errors.New("boom")
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := resolveProcessIdentity(ctx, tc.insp, 3627, spawnTime)
				if got.PID != 3627 || got.StartTime != wantFallback {
					t.Fatalf("resolveProcessIdentity(%s) = %+v, want {PID:3627 StartTime:%d}", tc.name, got, wantFallback)
				}
				if !got.Same(runner.ProcessIdentity{PID: 3627, StartTime: wantFallback}) {
					t.Fatalf("fallback identity %+v failed Same self-check", got)
				}

				// Fallback timestamp MUST NOT falsely claim a later process reusing PID 3627.
				mem := journal.NewMemoryJournal()
				if err := mem.Append(ctx, runner.JournalRecord{
					JobID: "fast-lost", OperationID: "op-fast", FenceToken: 1,
					PID: got.PID, ProcessStartTime: got.StartTime, StartedAt: spawnTime, State: runner.JobRunning,
				}); err != nil {
					t.Fatalf("append fast-lost: %v", err)
				}
				laterPIDOwner := journal.ProcessInspectorFunc(func(_ context.Context, pid int) (runner.ProcessIdentity, bool, error) {
					return runner.ProcessIdentity{PID: pid, StartTime: wantFallback + 5_000_000}, true, nil
				})
				rep, err := mem.Reconcile(ctx, laterPIDOwner)
				if err != nil || len(rep.Running) != 0 || len(rep.PIDReused) != 1 {
					t.Fatalf("fallback identity falsely matched reused PID: rep=%+v err=%v", rep, err)
				}
			})
		}
	})
}

func TestFastExitSessionPreservesStartTimeWhenInspectorMissesChild(t *testing.T) {
	requireVTLoaded(t)

	fj, err := journal.Open(t.TempDir() + "/fast-exit-fallback.jsonl")
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer func() { _ = fj.Close() }()

	// Simulate a child exiting in <1ms before the OS inspector can read it.
	missedInspector := journal.ProcessInspectorFunc(func(_ context.Context, _ int) (runner.ProcessIdentity, bool, error) {
		return runner.ProcessIdentity{}, false, nil
	})
	mgr := NewManager(ManagerOptions{
		Journal:   fj,
		Inspector: missedInspector,
	})
	defer func() { _ = mgr.Close() }()

	argv := []string{"/bin/sh", "-c", "exit 7"}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd.exe", "/c", "exit", "7"}
	}
	hs, err := mgr.OpenSession(context.Background(), OpenOptions{
		SessionID:  "fast-exit-missed-7",
		FenceToken: 4,
		Argv:       argv,
		Cols:       80,
		Rows:       24,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	select {
	case <-hs.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("fast-exit-missed-7 did not finish in time")
	}

	var rec runner.JournalRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var getErr error
		rec, getErr = fj.Get(context.Background(), "fast-exit-missed-7")
		if getErr == nil && rec.State == runner.JobExited {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if rec.State != runner.JobExited {
		t.Fatalf("final state = %q, want exited (rec=%+v)", rec.State, rec)
	}
	if rec.PID <= 0 || rec.ProcessStartTime == 0 {
		t.Fatalf("fallback JobExited lost PID/StartTime: %+v", rec)
	}
	if !rec.Identity().Same(hs.Identity()) {
		t.Fatalf("journal identity %+v != session identity %+v", rec.Identity(), hs.Identity())
	}
	if rec.ExitCode == nil || *rec.ExitCode != 7 {
		t.Fatalf("ExitCode = %v, want 7", rec.ExitCode)
	}
}
