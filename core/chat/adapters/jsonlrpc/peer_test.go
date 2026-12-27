package jsonlrpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type duplexCloser struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (d duplexCloser) Close() error {
	_ = d.r.Close()
	return d.w.Close()
}

func newPipePeers(cfgA, cfgB Config) (*Peer, *Peer) {
	rA, wB := io.Pipe()
	rB, wA := io.Pipe()
	return NewPeer(rA, wA, duplexCloser{r: rA, w: wA}, cfgA),
		NewPeer(rB, wB, duplexCloser{r: rB, w: wB}, cfgB)
}

func TestPeerBidirectionalRPCOversizeSalvageBackpressureAndTimeout(t *testing.T) {
	var timeoutCalled atomic.Bool
	var oversizePrefix sync.Map
	var notifCount atomic.Int32
	notifSeen := make(chan struct{}, 4)

	client, server := newPipePeers(
		Config{
			MaxLineBytes:       128,
			SalvagePrefixBytes: 48,
			OnOversizeLine: func(prefix string, totalBytes int) {
				oversizePrefix.Store("prefix", prefix)
				oversizePrefix.Store("total", totalBytes)
			},
			OnNotification: func(method string, _ json.RawMessage) {
				if method == "tick" {
					notifCount.Add(1)
					notifSeen <- struct{}{}
				}
			},
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *RPCError) {
				if method == "client/ping" {
					return map[string]any{"pong": true}, nil
				}
				return nil, &RPCError{Code: -32601, Message: "unknown"}
			},
			OnCallTimeout: func(_ int64, method string) {
				if method == "server/hang" {
					timeoutCalled.Store(true)
				}
			},
		},
		Config{
			OnRequest: func(ctx context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *RPCError) {
				switch method {
				case "server/echo":
					return map[string]any{"ok": true}, nil
				case "server/hang":
					<-ctx.Done()
					return nil, &RPCError{Code: -32800, Message: "cancelled"}
				default:
					return nil, &RPCError{Code: -32601, Message: "not found"}
				}
			},
		},
	)
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()

	ctx := context.Background()
	var echoRes struct {
		OK bool `json:"ok"`
	}
	if err := client.Call(ctx, "server/echo", map[string]any{"a": 1}, &echoRes); err != nil || !echoRes.OK {
		t.Fatalf("client.Call server/echo = (%+v, %v)", echoRes, err)
	}

	var pingRes struct {
		Pong bool `json:"pong"`
	}
	if err := server.Call(ctx, "client/ping", nil, &pingRes); err != nil || !pingRes.Pong {
		t.Fatalf("server.Call client/ping = (%+v, %v)", pingRes, err)
	}

	huge := `{"type":"tool_execution_end","toolCallId":"t1","payload":"` + strings.Repeat("x", 300) + `"}`
	if err := server.SendBytes([]byte(huge)); err != nil {
		t.Fatalf("send oversized line: %v", err)
	}
	if err := server.Notify("tick", map[string]any{"n": 1}); err != nil {
		t.Fatalf("send tick after oversize: %v", err)
	}
	select {
	case <-notifSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("stream failed to recover after oversized line")
	}
	pVal, ok := oversizePrefix.Load("prefix")
	if !ok || !strings.HasPrefix(pVal.(string), `{"type":"tool_execution_end"`) {
		t.Fatalf("unexpected salvaged prefix: %v", pVal)
	}

	client.Pause()
	notifyErr := make(chan error, 1)
	go func() {
		notifyErr <- server.Notify("tick", map[string]any{"n": 2})
	}()
	time.Sleep(40 * time.Millisecond)
	if notifCount.Load() != 1 {
		t.Fatalf("paused client should not dispatch tick yet, count=%d", notifCount.Load())
	}
	client.Resume()
	select {
	case err := <-notifyErr:
		if err != nil {
			t.Fatalf("send paused tick: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("paused notify did not complete after resume")
	}
	select {
	case <-notifSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("resumed client did not dispatch buffered tick")
	}

	toCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if err := client.Call(toCtx, "server/hang", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if !timeoutCalled.Load() {
		t.Fatal("expected OnCallTimeout hook to run on deadline")
	}
}

func TestPeerMultiChunkOversizePrefixCapAndImmediateEOFReply(t *testing.T) {
	var gotPrefix string
	doneCh := make(chan struct{}, 1)
	rA, wB := io.Pipe()
	rB, wA := io.Pipe()
	peer := NewPeer(rA, wA, duplexCloser{r: rA, w: wA}, Config{
		MaxLineBytes:       128 << 10,
		SalvagePrefixBytes: 64,
		OnOversizeLine: func(prefix string, _ int) {
			gotPrefix = prefix
			doneCh <- struct{}{}
		},
	})
	defer func() {
		_ = peer.Close()
		_ = rB.Close()
		_ = wB.Close()
	}()

	huge := `{"type":"tool_execution_end","payload":"` + strings.Repeat("z", 140<<10) + "\"}\n"
	go func() {
		_, _ = wB.Write([]byte(huge))
	}()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for multi-chunk oversize callback")
	}
	if len(gotPrefix) != 64 || !strings.HasPrefix(gotPrefix, `{"type":"tool_execution_end"`) {
		t.Fatalf("expected prefix capped at 64B, got len=%d %q", len(gotPrefix), gotPrefix)
	}

	for i := 0; i < 20; i++ {
		cR, sW := io.Pipe()
		sR, cW := io.Pipe()
		cli := NewPeer(cR, cW, duplexCloser{r: cR, w: cW}, Config{})
		go func() {
			var tmp [256]byte
			_, _ = sR.Read(tmp[:])
			_, _ = sW.Write([]byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"ok\":true}}\n"))
			_ = sW.Close()
			_ = sR.Close()
		}()
		var out struct {
			OK bool `json:"ok"`
		}
		if err := cli.Call(context.Background(), "oneshot", nil, &out); err != nil || !out.OK {
			_ = cli.Close()
			t.Fatalf("iteration %d: reply+immediate EOF lost result: out=%+v err=%v", i, out, err)
		}
		_ = cli.Close()
	}
}

func TestNewPeerPausedStartAndCloseBeforeStart(t *testing.T) {
	var seen atomic.Int32
	delivered := make(chan struct{}, 1)
	rA, wB := io.Pipe()
	rB, wA := io.Pipe()
	defer func() {
		_ = rB.Close()
		_ = wB.Close()
	}()

	var peer *Peer
	peer = NewPeerPaused(rA, wA, duplexCloser{r: rA, w: wA}, Config{
		OnRawLine: func(_ []byte) bool {
			if peer == nil {
				t.Error("callback observed nil peer before assignment")
			}
			seen.Add(1)
			select {
			case delivered <- struct{}{}:
			default:
			}
			return true
		},
	})
	go func() {
		_, _ = wB.Write([]byte("{\"ok\":true}\n"))
	}()
	time.Sleep(25 * time.Millisecond)
	if seen.Load() != 0 {
		t.Fatalf("NewPeerPaused dispatched %d lines before Start()", seen.Load())
	}
	peer.Start()
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("Start() did not dispatch queued line")
	}
	_ = peer.Close()

	var onCloseCalled atomic.Bool
	rC, wD := io.Pipe()
	rD, wC := io.Pipe()
	defer func() {
		_ = rD.Close()
		_ = wD.Close()
	}()
	unstarted := NewPeerPaused(rC, wC, duplexCloser{r: rC, w: wC}, Config{
		OnClose: func(_ error) { onCloseCalled.Store(true) },
	})
	_ = unstarted.Close()
	select {
	case <-unstarted.Done():
	case <-time.After(time.Second):
		t.Fatal("Close() before Start() did not close Done()")
	}
	if !onCloseCalled.Load() {
		t.Fatal("Close() before Start() did not invoke OnClose")
	}
}

func TestPeerWriteAndReadErrorsWrapErrPeerClosed(t *testing.T) {
	rA, wB := io.Pipe()
	rB, wA := io.Pipe()
	defer func() { _ = wB.Close() }()

	peer := NewPeer(rA, wA, duplexCloser{r: rA, w: wA}, Config{})
	defer func() { _ = peer.Close() }()

	_ = rB.Close()
	if err := peer.SendBytes([]byte(`{"jsonrpc":"2.0","method":"ping"}`)); !errors.Is(err, ErrPeerClosed) {
		t.Fatalf("SendBytes on broken pipe = %v, want errors.Is(ErrPeerClosed)", err)
	}
	if err := peer.Call(context.Background(), "session/prompt", nil, nil); !errors.Is(err, ErrPeerClosed) {
		t.Fatalf("Call on broken pipe = %v, want errors.Is(ErrPeerClosed)", err)
	}

	rC, wD := io.Pipe()
	rD, wC := io.Pipe()
	defer func() { _ = rD.Close() }()
	peer2 := NewPeer(rC, wC, duplexCloser{r: rC, w: wC}, Config{})
	defer func() { _ = peer2.Close() }()

	callCh := make(chan error, 1)
	go func() {
		callCh <- peer2.Call(context.Background(), "slow", nil, nil)
	}()
	go func() {
		buf := make([]byte, 256)
		_, _ = rD.Read(buf)
		_ = wD.CloseWithError(errors.New("pipe broken"))
	}()
	select {
	case err := <-callCh:
		if !errors.Is(err, ErrPeerClosed) {
			t.Fatalf("Call on read error = %v, want errors.Is(ErrPeerClosed)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Call error after pipe break")
	}
}
