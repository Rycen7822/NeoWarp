package core_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal/core"
)

func requireVTLoaded(t *testing.T) {
	t.Helper()
	if err := core.Load(core.LoadOptions{}); err != nil {
		t.Fatalf("core.Load failed (ensure MYGO_GHOSTTY_VT is set): %v", err)
	}
}

func TestFindLibraryClearErrorWhenMissing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-ghostty-vt.dll")
	_, err := core.FindLibrary(core.LoadOptions{
		ExplicitPath: missing,
		SkipCache:    true,
	})
	if !errors.Is(err, core.ErrLibraryNotFound) {
		t.Fatalf("expected ErrLibraryNotFound, got: %v", err)
	}
	if !strings.Contains(err.Error(), "missing-ghostty-vt.dll") {
		t.Fatalf("error should mention missing file path, got: %v", err)
	}
}

func TestSessionLifecycleAndZeroHandleLeaks(t *testing.T) {
	requireVTLoaded(t)
	before := core.LiveStats()

	for i := range 50 {
		var gotTitle, gotDir string
		var bells atomic.Int32
		sess, err := core.NewSession(core.SessionOptions{
			ID:            fmt.Sprintf("sess-%d", i),
			Offline:       true,
			Cols:          80,
			Rows:          24,
			NoExitMessage: true,
			OnTitle:       func(title string) { gotTitle = title },
			OnDir:         func(dir string) { gotDir = dir },
			OnBell:        func() { bells.Add(1) },
		})
		if err != nil {
			t.Fatalf("round %d NewSession: %v", i, err)
		}
		sess.Feed([]byte("hello \x1b]2;NeoWarp\x07\x1b]7;file://host/tmp/work\x07\x07world"))
		if !strings.Contains(sess.Text(), "hello world") {
			t.Fatalf("round %d text = %q", i, sess.Text())
		}
		if gotTitle != "NeoWarp" || sess.Title() != "NeoWarp" {
			t.Fatalf("round %d title = (%q, %q)", i, gotTitle, sess.Title())
		}
		if gotDir != "/tmp/work" || sess.Dir() != "/tmp/work" {
			t.Fatalf("round %d dir = (%q, %q)", i, gotDir, sess.Dir())
		}
		if bells.Load() != 1 {
			t.Fatalf("round %d bells = %d, want 1", i, bells.Load())
		}
		st := sess.Stats()
		if st.ScrollbackLimit != core.DefaultScrollbackBytes {
			t.Fatalf("default scrollback = %d, want %d", st.ScrollbackLimit, core.DefaultScrollbackBytes)
		}
		if st.ImageLimit != 0 {
			t.Fatalf("default image limit = %d, want 0 (disabled)", st.ImageLimit)
		}
		if st.ActiveMirrors != 0 || st.FramesEmitted != 0 {
			t.Fatalf("expected 0 mirrors & 0 frames when detached, got %+v", st)
		}
		if err := sess.Close(); err != nil {
			t.Fatalf("round %d Close: %v", i, err)
		}
	}

	after := core.LiveStats()
	if after != before {
		t.Fatalf("handle leak detected after 50 rounds: before=%+v after=%+v", before, after)
	}
}

func TestMirrorEventDrivenOrderResizeAndSlowConsumerReset(t *testing.T) {
	requireVTLoaded(t)

	sess, err := core.NewSession(core.SessionOptions{
		ID:              "mirror-order",
		Offline:         true,
		Cols:            40,
		Rows:            6,
		NoExitMessage:   true,
		SyncHoldTimeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer sess.Close()

	// Replay client verifies reconstructed VT screen matches source cell-for-cell.
	client, err := core.NewSession(core.SessionOptions{
		ID:            "mirror-client",
		Offline:       true,
		Cols:          40,
		Rows:          6,
		NoExitMessage: true,
	})
	if err != nil {
		t.Fatalf("client NewSession: %v", err)
	}
	defer client.Close()

	applyFrame := func(f core.MirrorFrame) {
		t.Helper()
		if f.Kind == core.FrameResize {
			if err := client.Resize(f.Dimensions.Cols, f.Dimensions.Rows); err != nil {
				t.Fatalf("client.Resize: %v", err)
			}
			return
		}
		if len(f.Payload) > 0 {
			client.Feed(f.Payload)
		}
	}

	var dirtyCallbacks atomic.Int32
	m, err := sess.NewMirror(core.MirrorOptions{
		OnDirty: func() { dirtyCallbacks.Add(1) },
	})
	if err != nil {
		t.Fatalf("NewMirror: %v", err)
	}
	defer m.Close()

	// 1. Initial attach: Epoch 1, Seq 1, FrameFull.
	sess.Feed([]byte("LINE_ONE_INITIAL\r\nLINE_TWO"))
	f1, ok := m.NextFrame()
	if !ok {
		t.Fatal("expected initial FrameFull")
	}
	if f1.SessionID != "mirror-order" || f1.Epoch != 1 || f1.Sequence != 1 || f1.Kind != core.FrameFull || !f1.Reset {
		t.Fatalf("unexpected initial frame header: %+v", f1)
	}
	if f1.Dimensions.Cols != 40 || f1.Dimensions.Rows != 6 {
		t.Fatalf("unexpected initial dims: %+v", f1.Dimensions)
	}
	applyFrame(f1)
	if client.Text() != sess.Text() {
		t.Fatalf("initial mirror mismatch:\nclient=%q\nsource=%q", client.Text(), sess.Text())
	}

	// 2. Idle zero-polling check: NextFrame returns ok=false without incrementing FramesEmitted.
	framesBeforeIdle := m.Stats().FramesEmitted
	if idle, ok := m.NextFrame(); ok || idle.Due {
		t.Fatalf("expected clean idle no-op, got ok=%v frame=%+v", ok, idle)
	}
	if m.Stats().FramesEmitted != framesBeforeIdle {
		t.Fatalf("idle NextFrame mutated FramesEmitted")
	}
	if m.Dirty() {
		t.Fatal("expected Dirty()==false when idle")
	}

	// 3. Incremental delta wakes Notify() and increments Sequence within Epoch 1.
	select {
	case <-m.Notify():
	default:
	}
	sess.Feed([]byte("\r\nDELTA_LINE_THREE"))
	select {
	case <-m.Notify():
	case <-time.After(time.Second):
		t.Fatal("Mirror.Notify did not fire on Feed")
	}
	f2, ok := m.NextFrame()
	if !ok || f2.Epoch != 1 || f2.Sequence != 2 || f2.Kind != core.FrameDelta || f2.Reset {
		t.Fatalf("unexpected delta frame: ok=%v %+v", ok, f2)
	}
	applyFrame(f2)
	if client.Text() != sess.Text() {
		t.Fatalf("delta mirror mismatch:\nclient=%q\nsource=%q", client.Text(), sess.Text())
	}

	// 4. Resize serialization: FrameResize (Epoch 2, Seq 1) MUST precede FrameFull (Epoch 2, Seq 2).
	if err := sess.Resize(60, 10); err != nil {
		t.Fatalf("sess.Resize: %v", err)
	}
	sess.Feed([]byte("\r\nAFTER_RESIZE_60x10"))
	resizeFrames := m.DrainFrames()
	if len(resizeFrames) != 2 {
		t.Fatalf("expected [FrameResize, FrameFull], got %d frames: %+v", len(resizeFrames), resizeFrames)
	}
	if resizeFrames[0].Kind != core.FrameResize || resizeFrames[0].Epoch != 2 || resizeFrames[0].Sequence != 1 {
		t.Fatalf("first resize stream frame must be FrameResize(E=2,S=1): %+v", resizeFrames[0])
	}
	if resizeFrames[0].Dimensions.Cols != 60 || resizeFrames[0].Dimensions.Rows != 10 {
		t.Fatalf("FrameResize dims mismatch: %+v", resizeFrames[0].Dimensions)
	}
	if resizeFrames[1].Kind != core.FrameFull || resizeFrames[1].Epoch != 2 || resizeFrames[1].Sequence != 2 {
		t.Fatalf("second resize stream frame must be FrameFull(E=2,S=2): %+v", resizeFrames[1])
	}
	for _, rf := range resizeFrames {
		applyFrame(rf)
	}
	if client.Dimensions().Cols != 60 || client.Dimensions().Rows != 10 {
		t.Fatalf("client dims = %+v, want 60x10", client.Dimensions())
	}
	if client.Text() != sess.Text() {
		t.Fatalf("post-resize mirror mismatch:\nclient=%q\nsource=%q", client.Text(), sess.Text())
	}

	// 5. Mode 2026 synchronized output hold + automatic timeout wakeup (zero polling).
	select {
	case <-m.Notify():
	default:
	}
	sess.Feed([]byte("\x1b[?2026h\r\nHELD_SYNC_LINE"))
	heldFrame, ok := m.NextFrame()
	if ok || !heldFrame.Due {
		t.Fatalf("expected Due=true while mode 2026 active, got ok=%v frame=%+v", ok, heldFrame)
	}
	select {
	case <-m.Notify():
	case <-time.After(time.Second):
		t.Fatal("mode 2026 sync hold timeout did not notify Mirror")
	}
	afterHold, ok := m.NextFrame()
	if !ok {
		t.Fatal("expected frame after mode 2026 timeout")
	}
	applyFrame(afterHold)
	if !strings.Contains(client.Text(), "HELD_SYNC_LINE") {
		t.Fatalf("client missing HELD_SYNC_LINE:\n%s", client.Text())
	}
	sess.Feed([]byte("\x1b[?2026l"))
	_, _ = m.NextFrame()

	// 6. Slow-consumer bounded queue overflow triggers Reset -> new Epoch resync.
	slow, err := sess.NewMirror(core.MirrorOptions{
		MaxQueueFrames: 2,
		MaxQueueBytes:  4096,
	})
	if err != nil {
		t.Fatalf("slow NewMirror: %v", err)
	}
	defer slow.Close()

	if slow.Enqueue() {
		t.Fatal("initial enqueue should fit within 2-frame budget")
	}
	sess.Feed([]byte("\r\nSLOW_1"))
	if slow.Enqueue() {
		t.Fatal("second enqueue should fit within 2-frame budget")
	}
	sess.Feed([]byte("\r\nSLOW_2_OVERFLOW"))
	if !slow.Enqueue() {
		t.Fatal("third enqueue must trigger slow-consumer Reset when MaxQueueFrames=2")
	}
	st := slow.Stats()
	if st.SlowConsumerResets != 1 || st.QueuedFrames != 0 {
		t.Fatalf("expected SlowConsumerResets=1 QueuedFrames=0, got %+v", st)
	}
	resync, ok := slow.Dequeue()
	if !ok || resync.Kind != core.FrameFull || !resync.Reset || resync.Epoch != 2 || resync.Sequence != 1 {
		t.Fatalf("expected fresh Epoch 2 FrameFull after slow-consumer reset, got ok=%v %+v", ok, resync)
	}
	if dirtyCallbacks.Load() == 0 {
		t.Fatal("expected OnDirty callback invocations > 0")
	}
}

type blockedConn struct {
	mu      sync.Mutex
	gate    chan struct{}
	writes  [][]byte
	writeCh chan []byte
	closed  chan struct{}
}

func newBlockedConn() *blockedConn {
	return &blockedConn{
		gate:    make(chan struct{}),
		writeCh: make(chan []byte, 256),
		closed:  make(chan struct{}),
	}
}

func (c *blockedConn) Read([]byte) (int, error) {
	<-c.closed
	return 0, io.EOF
}

func (c *blockedConn) Write(p []byte) (int, error) {
	select {
	case <-c.gate:
	case <-c.closed:
		return 0, io.ErrClosedPipe
	}
	cp := append([]byte(nil), p...)
	c.mu.Lock()
	c.writes = append(c.writes, cp)
	c.mu.Unlock()
	select {
	case c.writeCh <- cp:
	default:
	}
	return len(p), nil
}

func (c *blockedConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

func (c *blockedConn) unblock() {
	select {
	case <-c.gate:
	default:
		close(c.gate)
	}
}

func TestInputQueuePriorityCancelAndProtocolFlood(t *testing.T) {
	requireVTLoaded(t)
	conn := newBlockedConn()
	var floods atomic.Int32

	sess, err := core.NewSession(core.SessionOptions{
		ID:              "input-bounds",
		Conn:            conn,
		Cols:            80,
		Rows:            24,
		NoExitMessage:   true,
		MaxInputBytes:   4096,
		MaxQueryBytes:   64,
		PasteChunkBytes: 1024,
		OnProtocolFlood: func(err error) {
			if errors.Is(err, core.ErrProtocolQueryFlood) {
				floods.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer sess.Close()

	// Fill normal queue to limit while conn.Write is blocked on the first write.
	if err := sess.Send(bytes.Repeat([]byte("A"), 1024)); err != nil {
		t.Fatalf("first Send: %v", err)
	}
	// Wait briefly until writer goroutine has dequeued the first chunk and blocked in Write.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && sess.Stats().InputQueuedBytes != 0 {
		time.Sleep(5 * time.Millisecond)
	}

	// Fill normal queue to exact 4096 cap; next non-blocking Send must fail with ErrInputQueueFull.
	if err := sess.Send(bytes.Repeat([]byte("B"), 4096)); err != nil {
		t.Fatalf("fill Send: %v", err)
	}
	if err := sess.Send([]byte("overflow")); !errors.Is(err, core.ErrInputQueueFull) {
		t.Fatalf("overflow Send err = %v, want ErrInputQueueFull", err)
	}

	// Start a cancelable chunked paste that enters backpressure wait.
	ctx, cancel := context.WithCancel(context.Background())
	pasteErrCh := make(chan error, 1)
	go func() {
		pasteErrCh <- sess.SendContext(ctx, bytes.Repeat([]byte("P"), 2048))
	}()
	// Wait until backpressure counter increments.
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) && sess.Stats().InputBackpressure == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-pasteErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled SendContext err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SendContext did not abort promptly on cancel")
	}

	// Enqueue Ctrl-C via priority lane BEFORE unblocking conn: it MUST jump ahead of "B"*4096.
	if err := sess.SendPriority([]byte{0x03}); err != nil {
		t.Fatalf("SendPriority: %v", err)
	}

	// Flood VT with DSR (\x1b[6n -> "\x1b[1;1R", 6 bytes each) while writer is blocked.
	// MaxQueryBytes = 64 -> at most 10 complete 6-byte replies (60 bytes) fit; rest rejected intact!
	sess.Feed(bytes.Repeat([]byte("\x1b[6n"), 20))
	if floods.Load() == 0 {
		t.Fatal("expected OnProtocolFlood on DSR burst > MaxQueryBytes")
	}

	// Unblock writer and inspect exact delivery order & intact VT replies.
	conn.unblock()
	var got [][]byte
	for len(got) < 13 {
		select {
		case chunk := <-conn.writeCh:
			got = append(got, chunk)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out draining writes, got %d chunks", len(got))
		}
	}
	// Chunk 0 was the already-in-flight "A"*1024; Chunk 1 MUST be priority Ctrl-C (\x03)!
	if !bytes.Equal(got[1], []byte{0x03}) {
		t.Fatalf("Ctrl-C did not preempt bulk paste: got[1]=%q", got[1])
	}
	// Query replies (chunks 2..11) MUST all be complete "\x1b[1;1R" with zero half-truncated sequences!
	queryCount := 0
	for _, w := range got[2:] {
		if bytes.HasPrefix(w, []byte("\x1b[")) {
			if string(w) != "\x1b[1;1R" {
				t.Fatalf("truncated or corrupted VT query reply: %q", w)
			}
			queryCount++
		}
	}
	if queryCount != 10 {
		t.Fatalf("expected 10 intact 6-byte DSR replies under 64B cap, got %d", queryCount)
	}
	st := sess.Stats()
	if st.QueryFloodDrops != 10 {
		t.Fatalf("QueryFloodDrops = %d, want 10", st.QueryFloodDrops)
	}
	if st.PrioritySentCount != 1 {
		t.Fatalf("PrioritySentCount = %d, want 1", st.PrioritySentCount)
	}
}

func TestMirrorFullFrameVTAndCompressRoundTrip(t *testing.T) {
	requireVTLoaded(t)
	sess, err := core.NewSession(core.SessionOptions{
		ID:            "vt-full-compress",
		Offline:       true,
		Cols:          80,
		Rows:          12,
		NoExitMessage: true,
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer sess.Close()

	var payload bytes.Buffer
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&payload, "\x1b[38;2;%d;%d;200mline-%03d\x1b[0m\r\n", (i*3)%255, (i*5)%255, i)
	}
	payload.WriteString("\x1b]133;A\a$ \x1b]133;B\aactive-prompt")
	sess.Feed(payload.Bytes())

	m, err := sess.NewMirror(core.MirrorOptions{})
	if err != nil {
		t.Fatalf("NewMirror: %v", err)
	}
	defer m.Close()

	full, ok := m.NextFrame()
	if !ok || full.Kind != core.FrameFull || len(full.Payload) == 0 {
		t.Fatalf("expected FrameFull, got ok=%v kind=%v len=%d", ok, full.Kind, len(full.Payload))
	}

	replica, err := core.NewSession(core.SessionOptions{
		ID:            "vt-full-replica",
		Offline:       true,
		Cols:          80,
		Rows:          12,
		NoExitMessage: true,
	})
	if err != nil {
		t.Fatalf("replica NewSession: %v", err)
	}
	defer replica.Close()
	replica.Feed(full.Payload)

	txt := replica.Text()
	for _, want := range []string{"line-000", "line-040", "line-079", "active-prompt"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("replica missing %q after FrameFull (text len=%d)", want, len(txt))
		}
	}

	sess.Feed([]byte("\r\nDELTA_AFTER_VT"))
	delta, ok := m.NextFrame()
	if !ok || delta.Kind != core.FrameDelta {
		t.Fatalf("expected FrameDelta after FrameFull, got ok=%v kind=%v", ok, delta.Kind)
	}
	replica.Feed(delta.Payload)
	if !strings.Contains(replica.Text(), "DELTA_AFTER_VT") {
		t.Fatalf("replica missing DELTA_AFTER_VT after incremental delta")
	}

	if sess.LastOutputAt().IsZero() {
		t.Fatal("expected non-zero LastOutputAt after Feed")
	}
	_ = sess.Compress()
	if !strings.Contains(sess.Text(), "line-000") || !strings.Contains(sess.Text(), "DELTA_AFTER_VT") {
		t.Fatal("scrollback corrupted after Compress()")
	}
}
