package mux

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

type pipeConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p *pipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeConn) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

func newPipePair() (io.ReadWriteCloser, io.ReadWriteCloser) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return &pipeConn{r: r1, w: w2}, &pipeConn{r: r2, w: w1}
}

func TestControlPlaneRPCAndNotification(t *testing.T) {
	cConn, sConn := newPipePair()
	var cLog, sLog bytes.Buffer
	client := New(cConn, Options{LogWriter: &cLog})
	server := New(sConn, Options{LogWriter: &sLog})
	defer client.Close()
	defer server.Close()

	server.Handle(runnerv1.MethodHello, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p runnerv1.HelloParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
		}
		return runnerv1.HelloResult{
			ProtocolVersion: p.ProtocolVersion,
			Runner:          "test-runner",
			Capabilities:    []string{"watch", "git", "jobs"},
			PID:             1234,
			MaxFrameBytes:   runnerv1.MaxFrameBytes,
		}, nil
	})

	notifCh := make(chan runnerv1.WatchEventParams, 1)
	client.HandleNotification(runnerv1.MethodWatchEvent, func(ctx context.Context, raw json.RawMessage) {
		var ev runnerv1.WatchEventParams
		if json.Unmarshal(raw, &ev) == nil {
			notifCh <- ev
		}
	})

	server.Start()
	client.Start()

	var res runnerv1.HelloResult
	err := client.Call(context.Background(), runnerv1.MethodHello, runnerv1.HelloParams{
		ProtocolVersion: runnerv1.Version1,
		Client:          "unit-test",
	}, &res)
	if err != nil {
		t.Fatalf("Call hello: %v", err)
	}
	if res.Runner != "test-runner" || res.PID != 1234 {
		t.Fatalf("unexpected hello result: %+v", res)
	}

	if err := server.Notify(context.Background(), runnerv1.MethodWatchEvent, runnerv1.WatchEventParams{
		WatchID: 7,
		Paths:   []string{"a.go"},
	}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	select {
	case ev := <-notifCh:
		if ev.WatchID != 7 || len(ev.Paths) != 1 || ev.Paths[0] != "a.go" {
			t.Fatalf("unexpected watch event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for notification")
	}

	err = client.Call(context.Background(), "unknown.method", nil, nil)
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeMethodNotFound {
		t.Fatalf("unknown method err = %v, want CodeMethodNotFound", err)
	}
}

func TestCancelRequestAndDeadlines(t *testing.T) {
	cConn, sConn := newPipePair()
	var sLog bytes.Buffer
	client := New(cConn, Options{LogWriter: io.Discard})
	server := New(sConn, Options{LogWriter: &sLog, RequestTimeout: 2 * time.Second})
	defer client.Close()
	defer server.Close()

	cancelledCh := make(chan struct{})
	server.Handle("slow.op", func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		close(cancelledCh)
		return nil, ctx.Err()
	})
	server.Start()
	client.Start()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	if err := client.Call(ctx, "slow.op", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Call err = %v, want context.Canceled", err)
	}
	select {
	case <-cancelledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("server handler did not observe $/cancelRequest")
	}

	// Verify server-side per-request deadline independently of client timeout.
	cConn2, sConn2 := newPipePair()
	client2 := New(cConn2, Options{LogWriter: io.Discard, RequestTimeout: 5 * time.Second})
	server2 := New(sConn2, Options{LogWriter: io.Discard, RequestTimeout: 60 * time.Millisecond})
	defer client2.Close()
	defer server2.Close()

	server2.Handle("hang", func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	server2.Start()
	client2.Start()

	err := client2.Call(context.Background(), "hang", nil, nil)
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeCancelled {
		t.Fatalf("server deadline err = %v, want CodeCancelled", err)
	}
}

func TestRequestConcurrencyLimitAndControlSizeBound(t *testing.T) {
	cConn, sConn := newPipePair()
	var sLog bytes.Buffer
	client := New(cConn, Options{LogWriter: io.Discard, MaxControlBytes: 4096})
	server := New(sConn, Options{LogWriter: &sLog, MaxControlBytes: 4096, MaxConcurrentRequests: 2})
	defer client.Close()
	defer server.Close()

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	server.Handle("hold", func(ctx context.Context, _ json.RawMessage) (any, error) {
		started <- struct{}{}
		select {
		case <-release:
			return map[string]bool{"ok": true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	server.Start()
	client.Start()

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = client.Call(context.Background(), "hold", nil, nil)
		}()
	}
	<-started
	<-started

	// Third concurrent request must be rejected immediately without stalling control plane.
	err := client.Call(context.Background(), "hold", nil, nil)
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeInternalError {
		t.Fatalf("3rd concurrent call = %v, want CodeInternalError", err)
	}
	close(release)
	wg.Wait()

	// Oversize control message rejected on send before touching wire.
	big := map[string]string{"blob": strings.Repeat("x", 5000)}
	if err := client.Call(context.Background(), "hold", big, nil); !errors.Is(err, ErrControlOversize) {
		t.Fatalf("oversize call = %v, want ErrControlOversize", err)
	}
}

func TestBinaryStreamingMultiFrameZeroBase64AndChannelReuse(t *testing.T) {
	cConn, sConn := newPipePair()
	client := New(cConn, Options{LogWriter: io.Discard})
	server := New(sConn, Options{LogWriter: io.Discard})
	defer client.Close()
	defer server.Close()

	// 2.25 MiB payload with NUL bytes and arbitrary binary values (> 2x MaxFrameBytes).
	wantPayload := make([]byte, (2*runnerv1.MaxFrameBytes)+(runnerv1.MaxFrameBytes/4))
	for i := range wantPayload {
		wantPayload[i] = byte(i % 251)
	}
	wantPayload[0] = 0x00
	wantPayload[len(wantPayload)-1] = 0xFF

	serverDone := make(chan struct{})
	server.HandleStream("stream.echo", func(ctx context.Context, raw json.RawMessage, respond func(any) error) error {
		defer close(serverDone)
		var p struct {
			Channel uint16 `json:"channel"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		s, err := server.AcceptChannel(p.Channel)
		if err != nil {
			return err
		}
		defer s.Close()

		if err := respond(map[string]int{"bytes": len(wantPayload)}); err != nil {
			return err
		}
		// Echo inbound bytes back? Here test full-duplex: read client bytes while writing wantPayload.
		inDone := make(chan []byte, 1)
		go func() {
			b, _ := io.ReadAll(s)
			inDone <- b
		}()
		if _, err := s.Write(wantPayload); err != nil {
			return err
		}
		if err := s.CloseWrite(""); err != nil {
			return err
		}
		inBytes := <-inDone
		if string(inBytes) != "client-stdin-bytes\x00!" {
			t.Errorf("server received unexpected stdin: %q", inBytes)
		}
		return nil
	})
	server.Start()
	client.Start()

	stream, err := client.AllocChannel()
	if err != nil {
		t.Fatalf("AllocChannel: %v", err)
	}
	if stream.Channel() < runnerv1.ChannelFirstDynamic {
		t.Fatalf("allocated reserved channel %d", stream.Channel())
	}

	var meta struct {
		Bytes int `json:"bytes"`
	}
	if err := client.Call(context.Background(), "stream.echo", map[string]uint16{"channel": stream.Channel()}, &meta); err != nil {
		t.Fatalf("Call stream.echo: %v", err)
	}
	if meta.Bytes != len(wantPayload) {
		t.Fatalf("meta.Bytes = %d, want %d", meta.Bytes, len(wantPayload))
	}

	// Send full-duplex inbound bytes to server while reading server's multi-frame output.
	go func() {
		_, _ = stream.Write([]byte("client-stdin-bytes\x00!"))
		_ = stream.CloseWrite("")
	}()
	got, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("ReadAll stream: %v", err)
	}
	if !bytes.Equal(got, wantPayload) {
		t.Fatalf("stream payload mismatch: got %d bytes, want %d", len(got), len(wantPayload))
	}
	chID := stream.Channel()
	_ = stream.Close()
	<-serverDone

	// Verify channel conflict detection and subsequent reuse.
	busy, err := server.AcceptChannel(chID)
	if err != nil {
		t.Fatalf("AcceptChannel(%d) after close: %v", chID, err)
	}
	if _, err := server.AcceptChannel(chID); !errors.Is(err, ErrChannelInUse) {
		t.Fatalf("duplicate AcceptChannel(%d) = %v, want ErrChannelInUse", chID, err)
	}
	_ = busy.Close()
}

func TestChannelBackpressureAndOverflowAbort(t *testing.T) {
	t.Run("OverflowBlock applies backpressure until drained", func(t *testing.T) {
		cConn, sConn := newPipePair()
		client := New(cConn, Options{LogWriter: io.Discard})
		server := New(sConn, Options{LogWriter: io.Discard})
		defer client.Close()
		defer server.Close()

		server.Start()
		client.Start()

		cStream, err := client.AllocChannel(StreamOptions{
			MaxQueueBytes:  2048,
			MaxQueueFrames: 2,
			Overflow:       OverflowBlock,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer cStream.Close()

		sStream, err := server.AcceptChannel(cStream.Channel())
		if err != nil {
			t.Fatal(err)
		}
		defer sStream.Close()

		var sentCount atomic.Int32
		writeDone := make(chan struct{})
		go func() {
			defer close(writeDone)
			chunk := bytes.Repeat([]byte("a"), 1024)
			for range 6 {
				if _, err := sStream.Write(chunk); err != nil {
					return
				}
				sentCount.Add(1)
			}
			_ = sStream.CloseWrite("")
		}()

		// Give sender a brief window; queue limit (2 frames) plus pipe must prevent sending all 6 before draining.
		time.Sleep(40 * time.Millisecond)
		if got := sentCount.Load(); got >= 6 {
			t.Fatalf("expected backpressure to block before 6th frame, got sent=%d", got)
		}

		all, err := io.ReadAll(cStream)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if len(all) != 6*1024 {
			t.Fatalf("ReadAll len = %d, want %d", len(all), 6*1024)
		}
		<-writeDone
	})

	t.Run("OverflowAbort isolates slow consumer without stalling channel 0", func(t *testing.T) {
		cConn, sConn := newPipePair()
		client := New(cConn, Options{LogWriter: io.Discard})
		server := New(sConn, Options{LogWriter: io.Discard})
		defer client.Close()
		defer server.Close()

		server.Handle("ping", func(ctx context.Context, _ json.RawMessage) (any, error) {
			return map[string]string{"pong": "ok"}, nil
		})
		server.Start()
		client.Start()

		cStream, err := client.AllocChannel(StreamOptions{
			MaxQueueBytes:  1024,
			MaxQueueFrames: 2,
			Overflow:       OverflowAbort,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer cStream.Close()

		sStream, err := server.AcceptChannel(cStream.Channel())
		if err != nil {
			t.Fatal(err)
		}
		defer sStream.Close()

		chunk := bytes.Repeat([]byte("b"), 600)
		for range 5 {
			if _, err := sStream.Write(chunk); err != nil {
				t.Fatalf("server write: %v", err)
			}
		}

		// Channel 0 RPC must stay responsive despite overflowed dynamic channel!
		var resp map[string]string
		if err := client.Call(context.Background(), "ping", nil, &resp); err != nil || resp["pong"] != "ok" {
			t.Fatalf("ping during overflow = (%+v, %v), want pong=ok", resp, err)
		}

		_, err = io.ReadAll(cStream)
		if !errors.Is(err, ErrQueueOverflow) {
			t.Fatalf("overflowed stream read = %v, want ErrQueueOverflow", err)
		}
	})
}

func TestHandlerPanicLogsToStderrOnly(t *testing.T) {
	cConn, sConn := newPipePair()
	var sLog bytes.Buffer
	client := New(cConn, Options{LogWriter: io.Discard})
	server := New(sConn, Options{LogWriter: &sLog})
	defer client.Close()
	defer server.Close()

	server.Handle("boom", func(ctx context.Context, _ json.RawMessage) (any, error) {
		panic("kaboom")
	})
	server.Handle("ok", func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]bool{"alive": true}, nil
	})
	server.Start()
	client.Start()

	err := client.Call(context.Background(), "boom", nil, nil)
	var rpcErr *runnerv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != runnerv1.CodeInternalError {
		t.Fatalf("panic call err = %v, want CodeInternalError", err)
	}
	if !strings.Contains(sLog.String(), "kaboom") {
		t.Fatalf("expected panic logged to stderr LogWriter, got %q", sLog.String())
	}

	var res map[string]bool
	if err := client.Call(context.Background(), "ok", nil, &res); err != nil || !res["alive"] {
		t.Fatalf("mux corrupted after panic: res=%+v err=%v", res, err)
	}
}

func TestCallAndStreamUnblockOnCloseAndCloseReason(t *testing.T) {
	cConn, sConn := newPipePair()
	client := New(cConn, Options{LogWriter: io.Discard})
	server := New(sConn, Options{LogWriter: io.Discard})
	defer client.Close()
	defer server.Close()

	blocked := make(chan struct{})
	server.Handle("block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		close(blocked)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	server.Start()
	client.Start()

	sClient, err := client.AllocChannel()
	if err != nil {
		t.Fatal(err)
	}
	sServer, err := server.AcceptChannel(sClient.Channel())
	if err != nil {
		t.Fatal(err)
	}
	if err := sServer.CloseWrite("cancelled by peer"); err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(sClient)
	var closeErr *StreamCloseError
	if !errors.As(err, &closeErr) || closeErr.Reason != "cancelled by peer" {
		t.Fatalf("ReadAll after CloseWrite(reason) = %v, want StreamCloseError", err)
	}
	_ = sClient.Close()
	_ = sServer.Close()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.Call(context.Background(), "block", nil, nil)
	}()
	<-blocked
	_ = server.Close()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("Call returned nil when peer transport closed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Call did not unblock on peer close")
	}
}

func TestMuxCloseUnblocksFullOverflowBlockStream(t *testing.T) {
	cConn, sConn := newPipePair()
	client := New(cConn, Options{LogWriter: io.Discard})
	server := New(sConn, Options{LogWriter: io.Discard})
	defer server.Close()

	server.Start()
	client.Start()

	cStream, err := client.AllocChannel(StreamOptions{
		MaxQueueBytes:  1024,
		MaxQueueFrames: 1,
		Overflow:       OverflowBlock,
	})
	if err != nil {
		t.Fatal(err)
	}
	sStream, err := server.AcceptChannel(cStream.Channel())
	if err != nil {
		t.Fatal(err)
	}

	// Push 3 frames while client is NOT reading so client's readLoop blocks in stream.push().
	chunk := bytes.Repeat([]byte("z"), 1024)
	go func() {
		for range 3 {
			if _, err := sStream.Write(chunk); err != nil {
				return
			}
		}
	}()

	// Wait until at least 1 frame is queued and readLoop is parked on the 2nd frame.
	deadline := time.Now().Add(2 * time.Second)
	for cStream.QueuedBytes() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)

	waitDone := make(chan struct{})
	go func() {
		_ = client.Close()
		client.Wait()
		close(waitDone)
	}()

	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Mux.Close() + Wait() deadlocked while OverflowBlock stream queue was full")
	}
	_ = cStream.Close()
	_ = sStream.Close()
}
