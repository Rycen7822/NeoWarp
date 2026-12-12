package ipc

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

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type pipePairConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func newInMemoryStreamPair() (*pipePairConn, *pipePairConn) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return &pipePairConn{r: r1, w: w2}, &pipePairConn{r: r2, w: w1}
}

func (p *pipePairConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipePairConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipePairConn) Close() error {
	_ = p.r.Close()
	return p.w.Close()
}

func TestStdioJSONRPCHandshakeAndLimits(t *testing.T) {
	var clientChanges []int
	var mu sync.Mutex

	srv := NewServer(ServerConfig{
		ServerName:         "neowarpd-test",
		MaxMessageBytes:    2048,
		MaxConcurrentCalls: 2,
		DefaultCallTimeout: 300 * time.Millisecond,
		OnClientChange: func(n int) {
			mu.Lock()
			clientChanges = append(clientChanges, n)
			mu.Unlock()
		},
	})

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	srv.Register("test.block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		started <- struct{}{}
		select {
		case <-release:
			return map[string]any{"done": true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	srv.Register("test.echo", func(_ context.Context, raw json.RawMessage) (any, error) {
		return map[string]any{"echo": string(raw)}, nil
	})

	serverSide, clientSide := newInMemoryStreamPair()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- ServeStdio(ctx, srv, serverSide, serverSide)
	}()

	var gotNote atomic.Bool
	cli := NewClient(clientSide, ClientConfig{
		MaxMessageBytes: 2048,
		OnNotification: func(method string, _ json.RawMessage) {
			if method == rpcv1.MethodEventNotify {
				gotNote.Store(true)
			}
		},
	})
	defer cli.Close()

	// 1. Hello handshake succeeds for API version 1.
	hello, err := cli.Hello(ctx, "test-client", "0.1")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.APIVersion != rpcv1.APIVersion || hello.Server != "neowarpd-test" {
		t.Fatalf("unexpected hello result: %+v", hello)
	}

	// 2. Mismatched version fails with CodeVersionMismatch.
	err = cli.Call(ctx, rpcv1.MethodHello, rpcv1.HelloParams{APIVersion: "99", Client: "bad"}, nil)
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeVersionMismatch {
		t.Fatalf("expected CodeVersionMismatch, got %v", err)
	}

	// 3. Oversized request rejected locally by bounded client & server.
	big := strings.Repeat("a", 3000)
	if err := cli.Call(ctx, "test.echo", map[string]string{"x": big}, nil); !errors.Is(err, rpcv1.ErrMessageTooLarge) {
		t.Fatalf("expected ErrMessageTooLarge, got %v", err)
	}

	// 4. MaxConcurrentCalls (2) enforced with CodeResourceExhausted on 3rd call.
	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			_ = cli.Call(ctx, "test.block", nil, nil)
		}()
	}
	<-started
	<-started

	err = cli.Call(ctx, "test.echo", map[string]string{"k": "v"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeResourceExhausted {
		t.Fatalf("expected CodeResourceExhausted when semaphore full, got %v", err)
	}
	close(release)
	wg.Wait()

	// 5. Server broadcast notification arrives cleanly on stdout stream.
	if err := srv.BroadcastNotification(rpcv1.MethodEventNotify, map[string]string{"type": "ping"}); err != nil {
		t.Fatalf("BroadcastNotification: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for !gotNote.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !gotNote.Load() {
		t.Fatal("expected broadcast notification to arrive")
	}

	// 6. Per-call server deadline triggers CodeTimeout.
	srv.Register("test.hang", func(callCtx context.Context, _ json.RawMessage) (any, error) {
		<-callCtx.Done()
		return nil, callCtx.Err()
	})
	err = cli.Call(ctx, "test.hang", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeTimeout {
		t.Fatalf("expected CodeTimeout from server deadline, got %v", err)
	}

	_ = cli.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeStdio returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeStdio did not exit after client close")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(clientChanges) < 2 || clientChanges[0] != 1 || clientChanges[len(clientChanges)-1] != 0 {
		t.Fatalf("unexpected client attach/detach sequence: %v", clientChanges)
	}
}

func TestStdioServerRejectsOversizedWireFrame(t *testing.T) {
	srv := NewServer(ServerConfig{MaxMessageBytes: 128})
	in := bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"rpc.ping","params":"` + strings.Repeat("z", 256) + `"}` + "\n")
	var out bytes.Buffer
	if err := ServeStdio(context.Background(), srv, in, &out); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}
	var resp rpcv1.Response
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("decode response %q: %v", out.String(), err)
	}
	if resp.Error == nil || resp.Error.Code != rpcv1.CodeMessageTooLarge {
		t.Fatalf("expected CodeMessageTooLarge response, got %+v", resp)
	}
}

func TestDefaultEndpointAndHashDeterminism(t *testing.T) {
	dir := t.TempDir()
	h1, err := DataDirHash(dir)
	if err != nil {
		t.Fatalf("DataDirHash: %v", err)
	}
	h2, err := DataDirHash(dir)
	if err != nil {
		t.Fatalf("DataDirHash 2: %v", err)
	}
	if h1 != h2 || len(h1) != 16 {
		t.Fatalf("unexpected hashes: %q vs %q", h1, h2)
	}
	ep, err := DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	if ep.Address == "" {
		t.Fatal("expected non-empty default endpoint address")
	}
}
