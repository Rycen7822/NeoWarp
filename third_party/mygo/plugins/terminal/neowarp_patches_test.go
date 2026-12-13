package terminal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// throttledPipe slows writes to a fixed rate (matching P0a's 16 KiB / 5 ms
// paste backpressure probe) and timestamps the first 0x03 (Ctrl-C) byte seen.
type throttledPipe struct {
	chunkBytes int
	chunkDelay time.Duration

	closed chan struct{}
	mu     sync.Mutex
	buf    bytes.Buffer

	ctrlCOnce        sync.Once
	ctrlCCh          chan time.Time
	bytesBeforeCtrlC int
	totalBytes       atomic.Int64
}

func newThrottledPipe(chunkBytes int, chunkDelay time.Duration) *throttledPipe {
	return &throttledPipe{
		chunkBytes: chunkBytes,
		chunkDelay: chunkDelay,
		closed:     make(chan struct{}),
		ctrlCCh:    make(chan time.Time, 1),
	}
}

func (p *throttledPipe) Read([]byte) (int, error) {
	<-p.closed
	return 0, os.ErrClosed
}

func (p *throttledPipe) Write(b []byte) (int, error) {
	rem := b
	written := 0
	for len(rem) > 0 {
		select {
		case <-p.closed:
			return written, os.ErrClosed
		default:
		}
		n := min(len(rem), p.chunkBytes)
		part := rem[:n]
		rem = rem[n:]

		now := time.Now()
		p.mu.Lock()
		if idx := bytes.IndexByte(part, 0x03); idx >= 0 {
			before := p.buf.Len() + idx
			p.ctrlCOnce.Do(func() {
				p.bytesBeforeCtrlC = before
				p.ctrlCCh <- now
			})
		}
		p.buf.Write(part)
		p.mu.Unlock()
		written += n
		p.totalBytes.Add(int64(n))

		if p.chunkDelay > 0 {
			delay := p.chunkDelay * time.Duration(n) / time.Duration(p.chunkBytes)
			if delay < time.Millisecond {
				delay = time.Millisecond
			}
			select {
			case <-p.closed:
				return written, os.ErrClosed
			case <-time.After(delay):
			}
		}
	}
	return written, nil
}

func (p *throttledPipe) Close() error {
	select {
	case <-p.closed:
	default:
		close(p.closed)
	}
	return nil
}

// blockedPipe blocks writes while gate is closed, then records all written
// bytes once released.
type blockedPipe struct {
	closed     chan struct{}
	firstWrite chan struct{}
	firstOnce  sync.Once
	release    chan struct{}
	relOnce    sync.Once

	mu     sync.Mutex
	chunks [][]byte
	all    bytes.Buffer
}

func newBlockedPipe() *blockedPipe {
	return &blockedPipe{
		closed:     make(chan struct{}),
		firstWrite: make(chan struct{}),
		release:    make(chan struct{}),
	}
}

func (p *blockedPipe) Read([]byte) (int, error) {
	<-p.closed
	return 0, os.ErrClosed
}

func (p *blockedPipe) Write(b []byte) (int, error) {
	p.firstOnce.Do(func() { close(p.firstWrite) })
	select {
	case <-p.closed:
		return 0, os.ErrClosed
	case <-p.release:
	}
	cp := append([]byte(nil), b...)
	p.mu.Lock()
	p.chunks = append(p.chunks, cp)
	p.all.Write(cp)
	p.mu.Unlock()
	return len(b), nil
}

func (p *blockedPipe) Release() {
	p.relOnce.Do(func() { close(p.release) })
}

func (p *blockedPipe) Data() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]byte(nil), p.all.Bytes()...)
}

func (p *blockedPipe) Close() error {
	select {
	case <-p.closed:
	default:
		close(p.closed)
	}
	return nil
}

// TestNeowarpPaste2MiBCtrlCPriorityAndCancel verifies bounded 1 MiB input queue,
// chunked 2 MiB paste without UI blocking, immediate (<50ms) Ctrl-C priority
// preemption without head-of-line blocking, and cancelable backpressure.
func TestNeowarpPaste2MiBCtrlCPriorityAndCancel(t *testing.T) {
	loadLib(t)

	t.Run("2MiB_paste_CtrlC_priority_under_50ms", func(t *testing.T) {
		tp := newThrottledPipe(16<<10, 5*time.Millisecond)
		term, err := New(Options{Conn: tp})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close()

		// Enable bracketed paste so Paste wraps payload in ESC[200~..ESC[201~.
		term.Feed([]byte("\x1b[?2004h"))

		const pasteSize = 2 << 20
		payload := strings.Repeat("A", pasteSize)

		t0 := time.Now()
		term.Paste(payload)
		pasteDur := time.Since(t0)
		if pasteDur > 100*time.Millisecond {
			t.Fatalf("Paste(2 MiB) blocked caller for %v, want non-blocking", pasteDur)
		}

		// Queue occupancy must stay strictly within the 1 MiB cap.
		st := term.Stats()
		if st.InputQueueLimit != DefaultInputQueueLimit {
			t.Fatalf("InputQueueLimit = %d, want %d", st.InputQueueLimit, DefaultInputQueueLimit)
		}
		if st.InputQueueBytes > DefaultInputQueueLimit {
			t.Fatalf("InputQueueBytes = %d exceeded limit %d", st.InputQueueBytes, DefaultInputQueueLimit)
		}

		// Immediately send Ctrl-C while the 2 MiB paste is draining slowly.
		ctrlCSent := time.Now()
		term.Send([]byte{0x03})

		select {
		case gotAt := <-tp.ctrlCCh:
			lat := gotAt.Sub(ctrlCSent)
			if lat >= 50*time.Millisecond {
				t.Fatalf("Ctrl-C latency = %v, want < 50ms (HOL blocked)", lat)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for priority Ctrl-C delivery")
		}

		tp.mu.Lock()
		before := tp.bytesBeforeCtrlC
		tp.mu.Unlock()
		if before >= 256<<10 {
			t.Fatalf("Ctrl-C waited behind %d bytes of paste; expected priority preemption", before)
		}

		// Wait for the full paste + bracket markers + Ctrl-C to finish draining
		// while verifying the input queue high-water mark stays <= 1 MiB.
		wantTotal := int64(pasteSize + len("\x1b[200~") + len("\x1b[201~") + 1)
		deadline := time.Now().Add(5 * time.Second)
		for tp.totalBytes.Load() < wantTotal {
			if cur := term.Stats().InputQueueBytes; cur > DefaultInputQueueLimit {
				t.Fatalf("InputQueueBytes %d exceeded cap %d during drain", cur, DefaultInputQueueLimit)
			}
			if time.Now().After(deadline) {
				t.Fatalf("drain timed out at %d / %d bytes", tp.totalBytes.Load(), wantTotal)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if hw := term.Stats().InputHighWaterBytes; hw > DefaultInputQueueLimit {
			t.Fatalf("InputHighWaterBytes = %d exceeded cap %d", hw, DefaultInputQueueLimit)
		}
	})

	t.Run("cancelable_backpressure_and_CancelInput", func(t *testing.T) {
		bp := newBlockedPipe()
		const capBytes = 64 << 10
		term, err := New(Options{Conn: bp, InputQueueLimit: capBytes})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close()

		// Trigger first blocked write so subsequent writes queue up.
		term.Send([]byte("seed"))
		select {
		case <-bp.firstWrite:
		case <-time.After(time.Second):
			t.Fatal("first write never started")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		err = term.SendContext(ctx, bytes.Repeat([]byte("X"), 256<<10))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("SendContext err = %v, want context.DeadlineExceeded", err)
		}

		// VT lock must never be held across backpressure waits.
		term.Resize(90, 30)
		cols, rows := term.Size()
		if cols != 90 || rows != 30 {
			t.Fatalf("Resize failed while backpressured: got %dx%d", cols, rows)
		}

		st := term.Stats()
		if st.InputQueueBytes > capBytes || st.InputHighWaterBytes > capBytes {
			t.Fatalf("queue exceeded cap %d: cur=%d highWater=%d", capBytes, st.InputQueueBytes, st.InputHighWaterBytes)
		}
		if st.InputBackpressureWait == 0 || st.InputCanceledBytes == 0 {
			t.Fatalf("expected backpressure wait & canceled bytes, got %+v", st)
		}

		// CancelInput clears queued normal bytes immediately without dropping
		// priority Ctrl-C capability.
		canceled := term.CancelInput()
		if canceled == 0 {
			t.Fatal("CancelInput returned 0 bytes")
		}
		if cur := term.Stats().InputQueueBytes; cur != 0 {
			t.Fatalf("InputQueueBytes after CancelInput = %d, want 0", cur)
		}

		// Non-blocking large paste + CancelInput cleans up bulk feeder cleanly.
		term.Paste(strings.Repeat("B", 256<<10))
		time.Sleep(15 * time.Millisecond)
		if term.Stats().InputQueueBytes > capBytes {
			t.Fatalf("paste exceeded cap %d: %d", capBytes, term.Stats().InputQueueBytes)
		}
		if n := term.CancelInput(); n == 0 {
			t.Fatal("CancelInput did not cancel pending bulk paste")
		}
		if st := term.Stats(); st.InputQueueBytes != 0 || st.InputPendingBytes != 0 {
			t.Fatalf("post-cancel queue not empty: cur=%d pending=%d", st.InputQueueBytes, st.InputPendingBytes)
		}
		bp.Release()
	})

	t.Run("CtrlC_view_key_preempts_paste", func(t *testing.T) {
		tp := newThrottledPipe(16<<10, 5*time.Millisecond)
		term, err := New(Options{Conn: tp})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close()

		tt := newTester(func() { show(term) }, 400, 200)
		defer tt.Close()

		term.Paste(strings.Repeat("Z", 1<<20))
		ctrlCSent := time.Now()
		tt.Key(ui.Ctrl, ui.KeyC)
		select {
		case gotAt := <-tp.ctrlCCh:
			if lat := gotAt.Sub(ctrlCSent); lat >= 50*time.Millisecond {
				t.Fatalf("View Ctrl-C latency = %v, want < 50ms", lat)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for View Ctrl-C")
		}
	})
}

// TestNeowarpProtocolQueryFloodNoHalfSequence verifies that a flood of VT
// protocol queries fills the separate reserved query queue cleanly, rejects
// overflowing replies atomically (never truncating half a VT sequence), and
// stays isolated from a saturated normal paste queue.
func TestNeowarpProtocolQueryFloodNoHalfSequence(t *testing.T) {
	loadLib(t)

	t.Run("flood_rejects_whole_sequences_without_truncation", func(t *testing.T) {
		bp := newBlockedPipe()
		var overflows atomic.Int64
		var droppedBytes atomic.Int64
		const queryCap = 128

		term, err := New(Options{
			Conn:            bp,
			QueryQueueLimit: queryCap,
			OnQueryOverflow: func(n int) {
				overflows.Add(1)
				droppedBytes.Add(int64(n))
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close()

		// Block writer goroutine with a single seed byte.
		term.Send([]byte("S"))
		select {
		case <-bp.firstWrite:
		case <-time.After(time.Second):
			t.Fatal("seed write did not start")
		}

		// Flood 200 DSR (ESC[6n -> ESC[1;1R, 6 bytes each = 1200 B >> 128 B).
		term.Feed([]byte(strings.Repeat("\x1b[6n", 200)))

		st := term.Stats()
		if st.QueryQueueBytes > queryCap || st.QueryHighWaterBytes > queryCap {
			t.Fatalf("query queue exceeded cap %d: cur=%d hw=%d", queryCap, st.QueryQueueBytes, st.QueryHighWaterBytes)
		}
		if st.QueryDroppedCount == 0 || st.QueryDroppedBytes == 0 {
			t.Fatalf("expected query flood drops, got %+v", st)
		}
		if overflows.Load() == 0 || droppedBytes.Load() == 0 {
			t.Fatalf("OnQueryOverflow not invoked: count=%d bytes=%d", overflows.Load(), droppedBytes.Load())
		}

		bp.Release()
		written(term)

		got := string(bp.Data())
		rest, ok := strings.CutPrefix(got, "S")
		if !ok {
			t.Fatalf("missing seed byte prefix in %q", got)
		}
		// Every single emitted query reply must be a complete ESC[1;1R sequence.
		const reply = "\x1b[1;1R"
		if len(rest) == 0 {
			t.Fatal("no query replies were delivered")
		}
		if len(rest)%len(reply) != 0 {
			t.Fatalf("truncated VT sequence detected: len=%d data=%q", len(rest), rest)
		}
		for i := 0; i < len(rest); i += len(reply) {
			if rest[i:i+len(reply)] != reply {
				t.Fatalf("corrupted/truncated VT reply at %d: %q", i, rest[i:min(i+len(reply), len(rest))])
			}
		}
	})

	t.Run("isolated_from_full_normal_queue_and_disconnect_option", func(t *testing.T) {
		bp := newBlockedPipe()
		term, err := New(Options{
			Conn:            bp,
			InputQueueLimit: 1024,
			QueryQueueLimit: 256,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close()

		term.Send([]byte("S"))
		<-bp.firstWrite

		// Saturate normal queue completely to 1024 bytes.
		term.Send(bytes.Repeat([]byte("N"), 1024))
		// Subsequent normal write must drop, while VT DSR query still succeeds.
		term.Send([]byte("overflow"))
		term.Feed([]byte("\x1b[6n"))

		st := term.Stats()
		if st.InputDroppedCount == 0 {
			t.Fatal("expected saturated normal queue to drop extra normal input")
		}
		if st.QueryQueueBytes == 0 || st.QueryDroppedCount != 0 {
			t.Fatalf("reserved query queue blocked by normal queue: %+v", st)
		}

		bp.Release()
		written(term)
		got := string(bp.Data())
		// Query response must arrive ahead of the buffered normal paste payload.
		idxQuery := strings.Index(got, "\x1b[1;1R")
		idxNormal := strings.Index(got, "NNNN")
		if idxQuery < 0 || idxNormal < 0 || idxQuery > idxNormal {
			t.Fatalf("expected query reply before normal payload: query=%d normal=%d", idxQuery, idxNormal)
		}

		// DisconnectOnQueryFlood closes Conn cleanly on overflow.
		bp2 := newBlockedPipe()
		term2, err := New(Options{
			Conn:                   bp2,
			QueryQueueLimit:        32,
			DisconnectOnQueryFlood: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer term2.Close()
		term2.Send([]byte("S"))
		<-bp2.firstWrite
		term2.Feed([]byte(strings.Repeat("\x1b[6n", 50)))
		select {
		case <-term2.Done():
		case <-time.After(time.Second):
			t.Fatal("DisconnectOnQueryFlood did not close terminal on query flood")
		}
	})
}

// TestNeowarpInactiveHiddenAndIdleBlinkSuppression verifies that cursor blink
// timers stop immediately when the window becomes inactive or hidden, and also
// stop after BlinkIdleTimeout while keeping the cursor visible.
func TestNeowarpInactiveHiddenAndIdleBlinkSuppression(t *testing.T) {
	loadLib(t)
	term, err := New(Options{
		Conn:             newPipe(),
		BlinkIdleTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()

	tt := newTester(func() { show(term) }, 400, 200)
	defer tt.Close()
	term.Feed([]byte("$ \x1b[?25h\x1b[1 q"))
	tt.Frame()

	// Active focused window blinks initially.
	p0 := term.v.painted
	tt.Advance(blinkPeriod)
	if term.v.painted <= p0 {
		t.Fatalf("active window did not blink: painted %d -> %d", p0, term.v.painted)
	}

	// Inactive window must cancel blinkTimer and emit zero blink repaints.
	tt.SetWindowActive(false)
	tt.Frame()
	if term.v.blinkTimer != nil {
		t.Fatal("blinkTimer still active while window is inactive")
	}
	pInactive := term.v.painted
	tt.Advance(5 * time.Second)
	if term.v.painted != pInactive || term.v.blinkTimer != nil {
		t.Fatalf("inactive window blinked: painted %d -> %d timer=%v",
			pInactive, term.v.painted, term.v.blinkTimer != nil)
	}

	// Re-activating window resumes blinking.
	tt.SetWindowActive(true)
	tt.Frame()
	pActive := term.v.painted
	tt.Advance(blinkPeriod)
	if term.v.painted <= pActive {
		t.Fatalf("reactivated window did not resume blink: %d -> %d", pActive, term.v.painted)
	}

	// Hidden/minimized window stops blinking immediately.
	tt.SetWindowHidden(true)
	tt.Frame()
	if term.v.blinkTimer != nil {
		t.Fatal("blinkTimer still active while window is hidden")
	}
	pHidden := term.v.painted
	tt.Advance(5 * time.Second)
	if term.v.painted != pHidden || term.v.blinkTimer != nil {
		t.Fatalf("hidden window blinked: painted %d -> %d", pHidden, term.v.painted)
	}

	// Restoring window and idling past BlinkIdleTimeout stops blink repaints.
	tt.SetWindowHidden(false)
	tt.Frame()
	tt.Advance(4 * time.Second)
	if term.v.blinkTimer != nil {
		t.Fatal("blinkTimer still scheduled after BlinkIdleTimeout")
	}
	if term.v.blinkOff {
		t.Fatal("cursor stayed invisible after idle blink timeout")
	}
	pIdle := term.v.painted
	tt.Advance(10 * time.Second)
	if term.v.painted != pIdle || term.v.blinkTimer != nil {
		t.Fatalf("steady idle window repainted on blink: %d -> %d", pIdle, term.v.painted)
	}

	// Typing wakes blinking back up cleanly.
	tt.Type("x")
	pTyped := term.v.painted
	tt.Advance(blinkPeriod)
	if term.v.painted <= pTyped {
		t.Fatalf("typing did not restart blink: %d -> %d", pTyped, term.v.painted)
	}
}

// TestNeowarpHiddenUnmountedClosedLifecycle100Rounds exercises 100 rounds of
// create -> mount -> key/mouse/gesture encoder allocation -> unmount/detach ->
// Close(), verifying zero invalidation wakes and zero native FFI handle leaks.
func TestNeowarpHiddenUnmountedClosedLifecycle100Rounds(t *testing.T) {
	loadLib(t)
	base := NativeHandleStats()

	for round := range 100 {
		term, err := New(Options{Conn: newPipe()})
		if err != nil {
			t.Fatalf("round %d: New: %v", round, err)
		}
		visible := ui.NewSignal(true)
		tt := newTester(func() {
			ui.Show(visible.Get, func() { show(term) }, nil)
		}, 320, 160)

		// Allocate all three native view encoders: keys, mouse, and gesture.
		term.Feed([]byte("hello world line\r\n"))
		tt.Frame()
		tt.Key(0, ui.KeyEnter) // allocates v.keys

		term.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
		tt.Frame()
		x, y := cellCenter(term, 2, 0)
		tt.Press(x, y)   // allocates v.mouse
		tt.Release(x, y) // ends mouse press

		term.Feed([]byte("\x1b[?1000l"))
		tt.Frame()
		tt.Press(x, y) // allocates v.gesture
		tt.Move(x+24, y)
		tt.Release(x+24, y)

		st := term.Stats()
		if st.ActiveKeyEncoders != 1 || st.ActiveMouseEncoders != 1 || st.ActiveGestures != 1 {
			t.Fatalf("round %d: expected all 3 encoders live before teardown, got %+v", round, st)
		}

		hiddenView := term.v
		switch round % 3 {
		case 0:
			// Unmount before Close() — reproduces the P0a native FFI leak bug.
			visible.Set(false)
			tt.Frame()
			stUnmounted := term.Stats()
			if stUnmounted.ViewAttached {
				t.Fatalf("round %d: ViewAttached true after unmount", round)
			}
			if stUnmounted.ActiveKeyEncoders != 0 ||
				stUnmounted.ActiveMouseEncoders != 0 ||
				stUnmounted.ActiveGestures != 0 {
				t.Fatalf("round %d: encoders leaked on unmount: %+v", round, stUnmounted)
			}
			if stUnmounted.ViewShapedEntries != 0 || stUnmounted.ViewLineCaches != 0 {
				t.Fatalf("round %d: caches retained on unmount: %+v", round, stUnmounted)
			}
			// Output while unmounted must never queue a frame wakeup.
			for range 10 {
				term.Feed([]byte("background line\r\n"))
			}
			if hiddenView.queued.Load() || hiddenView.posts.Load() != nil {
				t.Fatalf("round %d: unmounted view woke window", round)
			}
			term.Close()
		case 1:
			// Explicit DetachView() while mounted, then background output, then Close().
			term.DetachView()
			tt.Frame()
			stDetached := term.Stats()
			if stDetached.ViewAttached ||
				stDetached.ActiveKeyEncoders != 0 ||
				stDetached.ActiveMouseEncoders != 0 ||
				stDetached.ActiveGestures != 0 {
				t.Fatalf("round %d: DetachView leaked state: %+v", round, stDetached)
			}
			term.Feed([]byte("after detach\r\n"))
			if hiddenView.queued.Load() || hiddenView.posts.Load() != nil {
				t.Fatalf("round %d: detached view woke window", round)
			}
			term.Close()
		default:
			// Close() while mounted, then feed output after close.
			term.Close()
			tt.Frame()
			term.Feed([]byte("after close\r\n"))
			if hiddenView.queued.Load() || hiddenView.posts.Load() != nil {
				t.Fatalf("round %d: closed view woke window", round)
			}
		}

		stClosed := term.Stats()
		if stClosed.ActiveNativeHandles != 0 || !stClosed.Closed || stClosed.ViewAttached {
			t.Fatalf("round %d: handles remained after Close: %+v", round, stClosed)
		}
		tt.Close()
	}

	after := NativeHandleStats()
	if after != base {
		t.Fatalf("native handle leak across 100 rounds: before=%+v after=%+v", base, after)
	}
}

// TestNeowarpEventDrivenMirrorZeroPollAndSyncTimeout verifies zero mirror work
// when no client is attached, zero-poll idle Wait, event-driven wakeups on VT
// output/mode/resize/Reset, sync-output timeout wakeup, clean-frame skips, and
// zero handle leaks on Mirror/Terminal close.
func TestNeowarpEventDrivenMirrorZeroPollAndSyncTimeout(t *testing.T) {
	loadLib(t)
	baseHandles := NativeHandleStats()

	src, err := New(Options{Conn: newPipe()})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := New(Options{Conn: newPipe()})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	// Zero mirror work or sync timer when no client is attached.
	src.Feed([]byte("no client yet\r\n"))
	src.Resize(60, 12)
	dst.Resize(60, 12)
	if st := src.Stats(); st.MirrorCount != 0 || st.MirrorFramesEmitted != 0 || st.MirrorCleanSkips != 0 {
		t.Fatalf("unexpected mirror activity with 0 subscribers: %+v", st)
	}

	var dirtyHits atomic.Int64
	m, err := src.NewMirrorWithCallback(func() { dirtyHits.Add(1) })
	if err != nil {
		t.Fatal(err)
	}

	// Initial Wait returns immediately for the starting snapshot frame.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := m.Wait(ctx); err != nil {
		t.Fatalf("initial Wait failed: %v", err)
	}
	f, due := m.Frame()
	if due || len(f) == 0 {
		t.Fatalf("initial Frame returned len=%d due=%v", len(f), due)
	}
	dst.Feed(f)

	// Calling Frame when clean skips FFI work and returns nil.
	f2, due2 := m.Frame()
	if due2 || f2 != nil {
		t.Fatalf("clean Frame returned len=%d due=%v, want nil,false", len(f2), due2)
	}
	if ms := m.Stats(); ms.CleanSkips != 1 || ms.Dirty {
		t.Fatalf("expected 1 clean skip and Dirty=false, got %+v", ms)
	}

	// Zero-poll idle Wait must block cleanly until ctx expires.
	idleCtx, idleCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer idleCancel()
	if err := m.Wait(idleCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("idle Wait returned %v, want DeadlineExceeded", err)
	}
	if dirtyHits.Load() != 0 {
		t.Fatalf("idle terminal fired OnDirty %d times", dirtyHits.Load())
	}

	// VT output wakes Wait without polling.
	waitDone := make(chan error, 1)
	go func() {
		wctx, wcancel := context.WithTimeout(context.Background(), time.Second)
		defer wcancel()
		waitDone <- m.Wait(wctx)
	}()
	time.Sleep(15 * time.Millisecond)
	src.Feed([]byte("event driven line\r\n"))
	if err := <-waitDone; err != nil {
		t.Fatalf("Wait did not wake on VT output: %v", err)
	}
	if dirtyHits.Load() == 0 {
		t.Fatal("OnDirty callback did not fire on VT output")
	}
	f, due = m.Frame()
	if due || len(f) == 0 {
		t.Fatalf("post-output Frame len=%d due=%v", len(f), due)
	}
	dst.Feed(f)
	if !strings.Contains(dst.Text(), "event driven line") {
		t.Fatalf("dst missed mirrored output: %q", dst.Text())
	}

	// Mode change (mouse tracking) wakes mirror and reuses m.mouse + m.rs.
	dirtyBefore := dirtyHits.Load()
	src.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
	if dirtyHits.Load() <= dirtyBefore {
		t.Fatal("mode change did not fire OnDirty")
	}
	f, _ = m.Frame()
	dst.Feed(f)
	if st := src.Stats(); st.ActiveRenderStates != 2 || st.ActiveMouseEncoders != 1 {
		t.Fatalf("expected reused mirror rs+mouse handles, got %+v", st)
	}

	// Sync-output (mode 2026) timeout triggers automatic wakeup without polling.
	origTimeout := syncHoldTimeout
	syncHoldTimeout = 60 * time.Millisecond
	t.Cleanup(func() { syncHoldTimeout = origTimeout })

	src.Feed([]byte("\x1b[?2026hsync timeout payload"))
	if f, due := m.Frame(); f != nil || !due {
		t.Fatalf("during sync hold expected (nil, true), got (len=%d, %v)", len(f), due)
	}
	syncCtx, syncCancel := context.WithTimeout(context.Background(), time.Second)
	defer syncCancel()
	if err := m.Wait(syncCtx); err != nil {
		t.Fatalf("Wait did not wake on sync-output timeout: %v", err)
	}
	f, due = m.Frame()
	if due || len(f) == 0 {
		t.Fatalf("post-timeout Frame returned len=%d due=%v", len(f), due)
	}
	dst.Feed(f)
	if !strings.Contains(dst.Text(), "sync timeout payload") {
		t.Fatalf("dst missing sync-timeout content: %q", dst.Text())
	}

	// Closing mirror frees its reusable native handles immediately.
	m.Close()
	if st := src.Stats(); st.MirrorCount != 0 || st.ActiveRenderStates != 1 || st.ActiveMouseEncoders != 0 {
		t.Fatalf("mirror close left active handles: %+v", st)
	}
	if err := m.Wait(context.Background()); !errors.Is(err, ErrMirrorClosed) {
		t.Fatalf("Wait on closed mirror = %v, want ErrMirrorClosed", err)
	}

	src.Close()
	dst.Close()
	if got := NativeHandleStats(); got != baseHandles {
		t.Fatalf("mirror test leaked native handles: before=%+v after=%+v", baseHandles, got)
	}
}

// TestNeowarpDiagnosticsAccuracy verifies that Terminal.Diagnostics() / Stats()
// accurately reports queues, scrollback, mirrors, view caches, and handle counts.
func TestNeowarpDiagnosticsAccuracy(t *testing.T) {
	loadLib(t)
	bp := newBlockedPipe()
	term, err := New(Options{
		Conn:            bp,
		Scrollback:      4 << 20,
		ImageLimit:      -1,
		InputQueueLimit: 32 << 10,
		QueryQueueLimit: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()

	// Seed blocked write so queued bytes remain measurable.
	term.Send([]byte("S"))
	<-bp.firstWrite
	term.Send([]byte("normal-input-1234"))
	term.SendPriority([]byte{0x03})
	term.Feed([]byte("\x1b[6n")) // enqueues 6-byte DSR reply into query queue

	// Push scrollback lines past initial 24-row screen.
	var sb strings.Builder
	for i := range 40 {
		sb.WriteString("scrollback-line-" + itoa(i) + "\r\n")
	}
	term.Feed([]byte(sb.String()))

	m, err := term.NewMirror()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.Frame()
	m.Frame() // triggers 1 clean skip

	term.Search("scrollback-line")

	tt := newTester(func() { show(term) }, 400, 200)
	defer tt.Close()
	tt.Key(0, ui.KeyEnter)

	d := term.Diagnostics()
	s := term.Stats()
	if d != s {
		t.Fatalf("Diagnostics() != Stats(): %+v vs %+v", d, s)
	}
	if d.InputQueueLimit != 32<<10 || d.InputQueueBytes < len("normal-input-1234") {
		t.Fatalf("unexpected normal input stats: %+v", d)
	}
	if d.PriorityQueueBytes != 1 || d.PriorityQueueItems != 1 {
		t.Fatalf("unexpected priority queue stats: %+v", d)
	}
	if d.QueryQueueLimit != 1024 || d.QueryQueueBytes != len("\x1b[1;1R") || d.QueryQueueItems != 1 {
		t.Fatalf("unexpected query queue stats: %+v", d)
	}
	if d.ScrollbackLimit != 4<<20 || d.ScrollbackRows == 0 || d.ImageLimit != -1 {
		t.Fatalf("unexpected scrollback/image stats: %+v", d)
	}
	if d.MirrorCount != 1 || d.MirrorFramesEmitted != 1 || d.MirrorCleanSkips != 1 || d.MirrorFullRestarts != 1 {
		t.Fatalf("unexpected mirror stats: %+v", d)
	}
	if !d.ViewAttached || d.ViewLineCaches == 0 || d.ViewShapedEntries == 0 {
		t.Fatalf("unexpected view stats: %+v", d)
	}
	if d.ActiveTerminals != 1 || d.ActiveSearches != 1 || d.ActiveKeyEncoders != 1 {
		t.Fatalf("unexpected handle stats: %+v", d)
	}
	wantSum := d.ActiveTerminals + d.ActiveRenderStates + d.ActiveKeyEncoders +
		d.ActiveMouseEncoders + d.ActiveGestures + d.ActiveSearches
	if d.ActiveNativeHandles != wantSum {
		t.Fatalf("ActiveNativeHandles = %d, want sum %d", d.ActiveNativeHandles, wantSum)
	}

	term.EndSearch()
	if term.Stats().ActiveSearches != 0 {
		t.Fatalf("ActiveSearches after EndSearch = %d, want 0", term.Stats().ActiveSearches)
	}

	bp.Release()
	m.Close()
	term.Close()
	tt.Frame()
	closed := term.Stats()
	if !closed.Closed || closed.ViewAttached || closed.ActiveNativeHandles != 0 || closed.MirrorCount != 0 {
		t.Fatalf("unexpected post-close stats: %+v", closed)
	}
}

// TestNeowarpDetachThenCloseWithoutFrameAndOpenMirrorClose verifies that:
//  1. Calling DetachView() followed immediately by Close() (without an
//     intervening UI frame) safely synchronizes cache teardown on the UI
//     thread without racing v.shaped/v.c or leaking native handles.
//  2. Closing a Terminal while a Mirror is still open immediately closes and
//     detaches the Mirror (MirrorCount == 0, ActiveNativeHandles == 0) and
//     makes a subsequent m.Close() an idempotent no-op.
func TestNeowarpDetachThenCloseWithoutFrameAndOpenMirrorClose(t *testing.T) {
	loadLib(t)
	base := NativeHandleStats()

	t.Run("DetachView_then_Close_without_intervening_frame", func(t *testing.T) {
		for round := range 25 {
			term, err := New(Options{Conn: newPipe()})
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			tt := newTester(func() { show(term) }, 320, 160)
			term.Feed([]byte("detach-close race check\r\n"))
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
			x, y := cellCenter(term, 2, 0)
			tt.Press(x, y)
			tt.Move(x+20, y)
			tt.Release(x+20, y)

			v := term.v
			// Back-to-back DetachView() + Close() with no intervening tt.Frame().
			term.DetachView()
			term.Close()

			st := term.Stats()
			if !st.Closed || st.ViewAttached || st.ActiveNativeHandles != 0 {
				t.Fatalf("round %d: expected zero handles after Close, got %+v", round, st)
			}
			// Now pump the UI frame so the posted detachOnMain runs safely.
			tt.Frame()
			stAfter := term.Stats()
			if stAfter.ViewShapedEntries != 0 || stAfter.ViewLineCaches != 0 || stAfter.ActiveNativeHandles != 0 {
				t.Fatalf("round %d: caches/handles remained after UI teardown: %+v", round, stAfter)
			}
			// Subsequent output or pointer events must not panic or wake window.
			term.Feed([]byte("after close\r\n"))
			tt.Move(x, y)
			tt.Frame()
			if v.queued.Load() || v.posts.Load() != nil {
				t.Fatalf("round %d: detached+closed view woke window", round)
			}
			tt.Close()
		}
	})

	t.Run("Terminal_Close_with_open_Mirror_clears_subscribers_and_handles", func(t *testing.T) {
		term, err := New(Options{Conn: newPipe()})
		if err != nil {
			t.Fatal(err)
		}
		var wakes atomic.Int64
		m, err := term.NewMirrorWithCallback(func() { wakes.Add(1) })
		if err != nil {
			t.Fatal(err)
		}
		// Allocate both reusable Mirror RenderState and MouseEncoder.
		term.Feed([]byte("\x1b[?1000h\x1b[?1006hopen mirror payload\r\n"))
		f, due := m.Frame()
		if due || len(f) == 0 {
			t.Fatalf("initial mirror frame failed: len=%d due=%v", len(f), due)
		}
		if st := term.Stats(); st.MirrorCount != 1 || st.ActiveRenderStates != 2 || st.ActiveMouseEncoders != 1 {
			t.Fatalf("unexpected pre-close mirror stats: %+v", st)
		}

		// Close Terminal BEFORE closing Mirror.
		term.Close()

		st := term.Stats()
		if !st.Closed || st.MirrorCount != 0 || st.ActiveNativeHandles != 0 {
			t.Fatalf("Terminal.Close with open Mirror left state: %+v", st)
		}
		ms := m.Stats()
		if !ms.Closed || ms.Dirty {
			t.Fatalf("open Mirror not marked closed on Terminal.Close: %+v", ms)
		}
		if f, due := m.Frame(); f != nil || due {
			t.Fatalf("Frame after Terminal.Close returned len=%d due=%v", len(f), due)
		}
		if err := m.Wait(context.Background()); !errors.Is(err, ErrMirrorClosed) {
			t.Fatalf("Wait after Terminal.Close = %v, want ErrMirrorClosed", err)
		}
		// Subsequent m.Close() must be an idempotent no-op (no double-free).
		m.Close()
		m.Close()
	})

	if after := NativeHandleStats(); after != base {
		t.Fatalf("native handle leak: before=%+v after=%+v", base, after)
	}
}

func TestASCIIFastPathMatchesShapedAndTogglesLigatures(t *testing.T) {
	if err := Load(); err != nil {
		t.Skip(err)
	}
	term, err := New(Options{Conn: newPipe(), NoLigatures: true})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()

	tt := newTester(func() { View(term).Style(fill) }, 800, 300)
	tt.SetScale(2)
	term.write([]byte("Hello 12345 a->b != === [ok]\r\n"))
	tt.Frame()

	v := term.v
	if v == nil || !v.ascii[0].ready {
		t.Fatalf("expected ASCII glyph table ready for default font variant")
	}
	if len(v.lines) == 0 || len(v.lines[0].runs) == 0 {
		t.Fatalf("expected painted row 0 runs")
	}
	fastGlyphs := append([]ui.Glyph(nil), v.lines[0].runs[0].glyphs...)

	// Compare against full ui.Shape on a plain run without ligatures.
	var shapedLine rowCache
	sample := []rune("Hello 12345 [ok]")
	cols := make([]int16, len(sample))
	widths := make([]int8, len(sample))
	for i := range sample {
		cols[i] = int16(i)
		widths[i] = 1
	}
	v.ascii[0].ready = false
	v.shapeRun(&shapedLine, sample, cols, widths, v.lines[0].runs[0].c, 0)
	v.ascii[0].ready = true
	var fastLine rowCache
	v.shapeRun(&fastLine, sample, cols, widths, v.lines[0].runs[0].c, 0)

	if len(shapedLine.runs) != 1 || len(fastLine.runs) != 1 {
		t.Fatalf("unexpected run counts: shaped=%d fast=%d", len(shapedLine.runs), len(fastLine.runs))
	}
	sg, fg := shapedLine.runs[0].glyphs, fastLine.runs[0].glyphs
	if len(sg) != len(fg) {
		t.Fatalf("glyph count mismatch: shaped=%d fast=%d", len(sg), len(fg))
	}
	for i := range sg {
		want := sg[i]
		got := fg[i]
		want.Cluster = 0
		got.Cluster = 0
		if want != got {
			t.Fatalf("glyph[%d] mismatch: shaped=%+v fast=%+v", i, want, got)
		}
	}

	if v.font.features == "" || !strings.Contains(v.font.features, "calt=0") || !strings.Contains(v.font.features, "liga=0") {
		t.Fatalf("expected calt=0,liga=0 in fontKey when NoLigatures=true, got %q", v.font.features)
	}

	term.SetNoLigatures(false)
	tt.Frame()
	if v.noLigatures {
		t.Fatalf("expected v.noLigatures=false after SetNoLigatures(false)")
	}
	if strings.Contains(v.font.features, "calt=0") || strings.Contains(v.font.features, "liga=0") {
		t.Fatalf("expected ligature disables cleared when NoLigatures=false, got %q", v.font.features)
	}
	if len(fastGlyphs) == 0 {
		t.Fatalf("expected non-empty fastGlyphs")
	}
}

func TestPasteContextCancelClosesBracketedPasteAndCloseClearsAltScreen(t *testing.T) {
	if err := Load(); err != nil {
		t.Skip(err)
	}
	tp := newThrottledPipe(32, 8*time.Millisecond)
	term, err := New(Options{Conn: tp, InputQueueLimit: 128})
	if err != nil {
		t.Fatal(err)
	}
	term.write([]byte("\x1b[?2004h\x1b[?1049h"))
	if !term.AltScreen() {
		t.Fatalf("expected AltScreen=true")
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	payload := strings.Repeat("abcdefgh", 128)
	err = term.PasteContext(ctx, payload)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("PasteContext err = %v, want context.Canceled", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		tp.mu.Lock()
		got := append([]byte(nil), tp.buf.Bytes()...)
		tp.mu.Unlock()
		if bytes.Contains(got, []byte("\x1b[201~")) {
			found = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		t.Fatal("missing closing bracketed paste trailer after cancel")
	}

	tp2 := newThrottledPipe(16, 8*time.Millisecond)
	term2, err := New(Options{Conn: tp2, InputQueueLimit: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer term2.Close()
	term2.write([]byte("\x1b[?2004h"))
	if err := term2.PasteContext(context.Background(), strings.Repeat("Z", 512)); err != nil {
		t.Fatalf("PasteContext small bracketed: %v", err)
	}
	time.Sleep(15 * time.Millisecond)
	term2.CancelInput()
	term2.CancelInput()
	deadline2 := time.Now().Add(2 * time.Second)
	found2 := false
	for time.Now().Before(deadline2) {
		tp2.mu.Lock()
		got := append([]byte(nil), tp2.buf.Bytes()...)
		tp2.mu.Unlock()
		if bytes.Contains(got, []byte("\x1b[201~")) {
			found2 = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found2 {
		t.Fatal("missing closing bracketed paste trailer after repeated CancelInput on fresh terminal")
	}

	_ = term.Close()
	term.write([]byte("\x1b[?1049h"))
	if term.AltScreen() {
		t.Fatalf("AltScreen() = true after Close()+write()")
	}
}

func TestInputQueueConcurrentStreamsAndNilContextNoDeadlock(t *testing.T) {
	if err := Load(); err != nil {
		t.Skip(err)
	}
	tp := newThrottledPipe(32, 2*time.Millisecond)
	term, err := New(Options{Conn: tp, InputQueueLimit: 128})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	if err := term.PasteContext(nil, "ok"); err != nil {
		t.Fatalf("PasteContext(nil): %v", err)
	}
	done := make(chan error, 2)
	pA := bytes.Repeat([]byte("A"), 384)
	pB := bytes.Repeat([]byte("B"), 384)
	go func() { done <- term.SendContext(context.Background(), pA) }()
	go func() { done <- term.SendContext(context.Background(), pB) }()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("concurrent SendContext: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("deadlock in concurrent SendContext")
		}
	}
}
