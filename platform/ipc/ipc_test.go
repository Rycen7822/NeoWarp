package ipc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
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

	hello, err := cli.Hello(ctx, "test-client", "0.1")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.APIVersion != rpcv1.APIVersion || hello.Server != "neowarpd-test" {
		t.Fatalf("unexpected hello result: %+v", hello)
	}

	err = cli.Call(ctx, rpcv1.MethodHello, rpcv1.HelloParams{APIVersion: "99", Client: "bad"}, nil)
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeVersionMismatch {
		t.Fatalf("expected CodeVersionMismatch, got %v", err)
	}

	big := strings.Repeat("a", 3000)
	if err := cli.Call(ctx, "test.echo", map[string]string{"x": big}, nil); !errors.Is(err, rpcv1.ErrMessageTooLarge) {
		t.Fatalf("expected ErrMessageTooLarge, got %v", err)
	}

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

	child := filepath.Join(dir, "not-created-yet")
	epBefore, err := DefaultEndpoint(child)
	if err != nil {
		t.Fatalf("DefaultEndpoint(before mkdir): %v", err)
	}
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatalf("MkdirAll(child): %v", err)
	}
	epAfter, err := DefaultEndpoint(child)
	if err != nil {
		t.Fatalf("DefaultEndpoint(after mkdir): %v", err)
	}
	if epBefore != epAfter {
		t.Fatalf("DefaultEndpoint changed across MkdirAll: before=%+v after=%+v", epBefore, epAfter)
	}
}

func TestResolveUnixSocketPathLongDataDir(t *testing.T) {
	shortSock, err := resolveUnixSocketPath("/var/lib/neowarp", 501)
	if err != nil {
		t.Fatalf("resolveUnixSocketPath short: %v", err)
	}
	if shortSock != "/var/lib/neowarp/run/neowarpd.sock" {
		t.Fatalf("short socket = %q, want /var/lib/neowarp/run/neowarpd.sock", shortSock)
	}

	suffixLen := len("/run/neowarpd.sock")
	atLimitDir := "/" + strings.Repeat("a", maxUnixSocketPathLen-suffixLen-1)
	atLimitSock, err := resolveUnixSocketPath(atLimitDir, 501)
	if err != nil {
		t.Fatalf("resolveUnixSocketPath atLimit: %v", err)
	}
	if len(atLimitSock) != maxUnixSocketPathLen || atLimitSock != atLimitDir+"/run/neowarpd.sock" {
		t.Fatalf("at-limit socket = %q (len %d), want in-place len %d", atLimitSock, len(atLimitSock), maxUnixSocketPathLen)
	}
	overLimitDir := "/" + strings.Repeat("a", maxUnixSocketPathLen-suffixLen)
	overLimitSock, err := resolveUnixSocketPath(overLimitDir, 501)
	if err != nil {
		t.Fatalf("resolveUnixSocketPath overLimit: %v", err)
	}
	if !strings.HasPrefix(overLimitSock, "/tmp/nw-501-") || len(overLimitSock) > 48 {
		t.Fatalf("over-limit socket = %q (len %d), want /tmp/nw-501-... <= 48 bytes", overLimitSock, len(overLimitSock))
	}

	longDir := "/var/folders/xx/" + strings.Repeat("b", 119) + "/data"
	if len(longDir) != 140 {
		t.Fatalf("test setup: expected 140-byte dir, got %d", len(longDir))
	}
	sock1, err := resolveUnixSocketPath(longDir, 501)
	if err != nil {
		t.Fatalf("resolveUnixSocketPath long 1: %v", err)
	}
	sock2, err := resolveUnixSocketPath(longDir+"/", 501)
	if err != nil {
		t.Fatalf("resolveUnixSocketPath long 2: %v", err)
	}
	if sock1 != sock2 {
		t.Fatalf("expected deterministic path across clean equivalents: %q vs %q", sock1, sock2)
	}
	if len(sock1) > 48 || len(sock1) > maxUnixSocketPathLen {
		t.Fatalf("expected short mapped socket <= 48 bytes, got %q (len %d)", sock1, len(sock1))
	}
	if !strings.HasPrefix(sock1, "/tmp/nw-501-") || !strings.HasSuffix(sock1, "/d.sock") {
		t.Fatalf("unexpected short socket format: %q", sock1)
	}

	sockOtherUID, err := resolveUnixSocketPath(longDir, 502)
	if err != nil {
		t.Fatalf("resolveUnixSocketPath other uid: %v", err)
	}
	if sockOtherUID == sock1 {
		t.Fatalf("expected distinct socket path for distinct uid, got %q", sockOtherUID)
	}
	sockOtherDir, err := resolveUnixSocketPath(longDir+"2", 501)
	if err != nil {
		t.Fatalf("resolveUnixSocketPath other dir: %v", err)
	}
	if sockOtherDir == sock1 {
		t.Fatalf("expected distinct socket path for distinct dataDir, got %q", sockOtherDir)
	}

	if _, err := resolveUnixSocketPath("   ", 501); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("expected ErrInvalidEndpoint for blank dataDir, got %v", err)
	}
}

type slowCloseListener struct {
	acceptCh   chan struct{}
	closeOnce  sync.Once
	closeDelay time.Duration
	closeDone  atomic.Bool
}

func (l *slowCloseListener) Accept() (net.Conn, error) {
	<-l.acceptCh
	return nil, net.ErrClosed
}

func (l *slowCloseListener) Close() error {
	l.closeOnce.Do(func() {
		close(l.acceptCh)
		time.Sleep(l.closeDelay)
		l.closeDone.Store(true)
	})
	return nil
}

func (l *slowCloseListener) Addr() net.Addr {
	return localAddr{network: "test", address: "slow-close"}
}

func TestServeWaitsForListenerCloseCompletion(t *testing.T) {
	ln := &slowCloseListener{
		acceptCh:   make(chan struct{}),
		closeDelay: 40 * time.Millisecond,
	}
	srv := NewServer(ServerConfig{ServerName: "test-slow-close"})
	ctx, cancel := context.WithCancel(context.Background())

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx, ln)
	}()

	time.Sleep(10 * time.Millisecond)
	cancel()

	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after context cancellation")
	}
	if !ln.closeDone.Load() {
		t.Fatal("Serve returned before listener Close() cleanup completed")
	}
}

func TestServerTopicSubscriptionRoutingAndDisconnectCleanup(t *testing.T) {
	srv := NewServer(ServerConfig{ServerName: "test-topics"})
	if err := srv.SubscribeConn(context.Background(), "chat:s1"); !errors.Is(err, ErrNoConnInContext) {
		t.Fatalf("SubscribeConn without conn ctx = %v, want ErrNoConnInContext", err)
	}
	if err := srv.NotifyTopic("   ", rpcv1.MethodEventNotify, nil); !errors.Is(err, ErrEmptyTopic) {
		t.Fatalf("NotifyTopic empty topic = %v, want ErrEmptyTopic", err)
	}

	type topicReq struct {
		Topic string `json:"topic"`
	}
	srv.Register("test.sub", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p topicReq
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, srv.SubscribeConn(ctx, p.Topic)
	})
	srv.Register("test.unsub", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p topicReq
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, srv.UnsubscribeConn(ctx, p.Topic)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvA, cliSideA := newInMemoryStreamPair()
	srvB, cliSideB := newInMemoryStreamPair()
	doneA := make(chan error, 1)
	doneB := make(chan error, 1)
	go func() { doneA <- srv.ServeConn(ctx, srvA) }()
	go func() { doneB <- srv.ServeConn(ctx, srvB) }()

	var muA, muB sync.Mutex
	var notesA, notesB []string
	rec := func(mu *sync.Mutex, dst *[]string) func(string, json.RawMessage) {
		return func(_ string, raw json.RawMessage) {
			var payload struct {
				Tag string `json:"tag"`
			}
			if json.Unmarshal(raw, &payload) == nil {
				mu.Lock()
				*dst = append(*dst, payload.Tag)
				mu.Unlock()
			}
		}
	}

	cliA := NewClient(cliSideA, ClientConfig{OnNotification: rec(&muA, &notesA)})
	defer cliA.Close()
	cliB := NewClient(cliSideB, ClientConfig{OnNotification: rec(&muB, &notesB)})
	defer cliB.Close()

	if err := cliA.Call(ctx, "test.sub", topicReq{Topic: "chat:s1"}, nil); err != nil {
		t.Fatalf("cliA sub chat:s1: %v", err)
	}
	if err := cliA.Call(ctx, "test.sub", topicReq{Topic: "chat:shared"}, nil); err != nil {
		t.Fatalf("cliA sub chat:shared: %v", err)
	}
	if err := cliB.Call(ctx, "test.sub", topicReq{Topic: "chat:s2"}, nil); err != nil {
		t.Fatalf("cliB sub chat:s2: %v", err)
	}
	if err := cliB.Call(ctx, "test.sub", topicReq{Topic: "chat:shared"}, nil); err != nil {
		t.Fatalf("cliB sub chat:shared: %v", err)
	}
	if srv.TopicSubscribers("chat:s1") != 1 || srv.TopicSubscribers("chat:shared") != 2 {
		t.Fatalf("unexpected subscriber counts: s1=%d shared=%d",
			srv.TopicSubscribers("chat:s1"), srv.TopicSubscribers("chat:shared"))
	}

	const burst = 20
	for i := 0; i < burst; i++ {
		if err := srv.NotifyTopic("chat:s1", rpcv1.MethodEventNotify, map[string]string{"tag": "s1"}); err != nil {
			t.Fatalf("NotifyTopic s1 #%d: %v", i, err)
		}
	}
	if err := srv.NotifyTopic("chat:shared", rpcv1.MethodEventNotify, map[string]string{"tag": "shared-1"}); err != nil {
		t.Fatalf("NotifyTopic shared-1: %v", err)
	}
	if err := cliA.Call(ctx, "test.unsub", topicReq{Topic: "chat:shared"}, nil); err != nil {
		t.Fatalf("cliA unsub chat:shared: %v", err)
	}
	if err := srv.NotifyTopic("chat:shared", rpcv1.MethodEventNotify, map[string]string{"tag": "shared-2"}); err != nil {
		t.Fatalf("NotifyTopic shared-2: %v", err)
	}
	if err := srv.BroadcastNotification(rpcv1.MethodEventNotify, map[string]string{"tag": "bcast"}); err != nil {
		t.Fatalf("BroadcastNotification: %v", err)
	}

	waitFor := func(cond func() bool, msg string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for !cond() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !cond() {
			t.Fatal(msg)
		}
	}
	waitFor(func() bool {
		muA.Lock()
		defer muA.Unlock()
		return len(notesA) == burst+2
	}, "cliA did not receive expected notifications")
	waitFor(func() bool {
		muB.Lock()
		defer muB.Unlock()
		return len(notesB) == 3
	}, "cliB did not receive expected notifications")

	muB.Lock()
	for _, tag := range notesB {
		if tag == "s1" {
			t.Fatalf("unsubscribed cliB received chat:s1 notification: %v", notesB)
		}
	}
	muB.Unlock()

	muA.Lock()
	for _, tag := range notesA {
		if tag == "shared-2" {
			t.Fatalf("unsubscribed cliA received shared-2 notification: %v", notesA)
		}
	}
	muA.Unlock()

	_ = cliA.Close()
	select {
	case <-doneA:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn A did not exit after client close")
	}
	if srv.TopicSubscribers("chat:s1") != 0 || srv.TopicSubscribers("chat:shared") != 1 {
		t.Fatalf("subscriptions leaked after cliA disconnect: s1=%d shared=%d",
			srv.TopicSubscribers("chat:s1"), srv.TopicSubscribers("chat:shared"))
	}

	_ = cliB.Close()
	select {
	case <-doneB:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn B did not exit after client close")
	}
	if srv.TopicSubscribers("chat:s2") != 0 || srv.TopicSubscribers("chat:shared") != 0 {
		t.Fatalf("subscriptions leaked after cliB disconnect: s2=%d shared=%d",
			srv.TopicSubscribers("chat:s2"), srv.TopicSubscribers("chat:shared"))
	}
}

func TestNotifyTopicSlowSubscriberIsolatedAndClosed(t *testing.T) {
	srv := NewServer(ServerConfig{
		ServerName:      "test-slow-sub",
		NotifyQueueSize: 4,
		WriteTimeout:    500 * time.Millisecond,
	})
	srv.Register("test.sub", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, srv.SubscribeConn(ctx, p.Topic)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvSlow, cliSlowSide := newInMemoryStreamPair()
	srvFast, cliFastSide := newInMemoryStreamPair()
	doneSlow := make(chan error, 1)
	doneFast := make(chan error, 1)
	go func() { doneSlow <- srv.ServeConn(ctx, srvSlow) }()
	go func() { doneFast <- srv.ServeConn(ctx, srvFast) }()

	slowGate := make(chan struct{})
	defer func() {
		select {
		case <-slowGate:
		default:
			close(slowGate)
		}
	}()
	slowStarted := make(chan struct{}, 1)
	cliSlow := NewClient(cliSlowSide, ClientConfig{
		OnNotification: func(string, json.RawMessage) {
			select {
			case slowStarted <- struct{}{}:
			default:
			}
			<-slowGate
		},
	})
	defer cliSlow.Close()

	fastCh := make(chan string, 16)
	cliFast := NewClient(cliFastSide, ClientConfig{
		OnNotification: func(_ string, raw json.RawMessage) {
			var p struct {
				Tag string `json:"tag"`
			}
			if json.Unmarshal(raw, &p) == nil {
				fastCh <- p.Tag
			}
		},
	})
	defer cliFast.Close()

	if err := cliSlow.Call(ctx, "test.sub", map[string]string{"topic": "chat:s1"}, nil); err != nil {
		t.Fatalf("cliSlow sub: %v", err)
	}
	if err := cliFast.Call(ctx, "test.sub", map[string]string{"topic": "chat:s1"}, nil); err != nil {
		t.Fatalf("cliFast sub: %v", err)
	}

	if err := srv.NotifyTopic("chat:s1", rpcv1.MethodEventNotify, map[string]string{"tag": "first"}); err != nil {
		t.Fatalf("NotifyTopic first: %v", err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow subscriber never received initial notification")
	}
	select {
	case tag := <-fastCh:
		if tag != "first" {
			t.Fatalf("fast subscriber got %q, want %q", tag, "first")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fast subscriber stalled on initial notification")
	}

	const burst = 6
	for i := 0; i < burst; i++ {
		notifyDone := make(chan error, 1)
		go func() {
			notifyDone <- srv.NotifyTopic("chat:s1", rpcv1.MethodEventNotify, map[string]string{"tag": "burst"})
		}()
		select {
		case err := <-notifyDone:
			if err != nil {
				t.Fatalf("NotifyTopic burst #%d failed: %v", i, err)
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("NotifyTopic burst #%d stalled on slow subscriber", i)
		}
		select {
		case tag := <-fastCh:
			if tag != "burst" {
				t.Fatalf("fast subscriber got %q, want %q", tag, "burst")
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("fast subscriber stalled on burst #%d while slow subscriber blocked", i)
		}
	}

	select {
	case <-doneSlow:
	case <-time.After(2 * time.Second):
		t.Fatal("slow subscriber ServeConn was not closed after queue overflow")
	}
	close(slowGate)

	deadline := time.Now().Add(2 * time.Second)
	for srv.TopicSubscribers("chat:s1") != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := srv.TopicSubscribers("chat:s1"); got != 1 {
		t.Fatalf("TopicSubscribers = %d, want 1 after slow subscriber eviction", got)
	}

	_ = cliFast.Close()
	select {
	case <-doneFast:
	case <-time.After(2 * time.Second):
		t.Fatal("fast subscriber ServeConn did not exit after client close")
	}
}

func growGoroutineStack(depth int) int {
	if depth <= 0 {
		return 1
	}
	var pad [128]byte
	pad[0] = byte(depth)
	return int(pad[0]) + growGoroutineStack(depth-1)
}

func TestLocalIPCOverlappedConcurrencyAndStackGrowth(t *testing.T) {
	ep, err := DefaultEndpoint(t.TempDir())
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	ln, err := Listen(ep)
	if err != nil {
		t.Fatalf("Listen(%v): %v", ep, err)
	}
	defer func() { _ = ln.Close() }()

	srv := NewServer(ServerConfig{ServerName: "ipc-stress"})
	srv.Register("stress.echo", func(ctx context.Context, raw json.RawMessage) (any, error) {
		_ = growGoroutineStack(48)
		return map[string]any{"payload": json.RawMessage(raw)}, nil
	})
	srv.Register("stress.sub", func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, srv.SubscribeConn(ctx, "stress:topic")
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ctx, ln) }()

	const clients = 4
	const callsPerClient = 25
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	recordErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
	}

	for c := 0; c < clients; c++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			var notes atomic.Int32
			cli, err := Dial(ctx, ln.Endpoint(), ClientConfig{
				OnNotification: func(string, json.RawMessage) {
					_ = growGoroutineStack(32)
					notes.Add(1)
				},
			})
			if err != nil {
				recordErr(err)
				return
			}
			defer func() { _ = cli.Close() }()
			if err := cli.Call(ctx, "stress.sub", nil, nil); err != nil {
				recordErr(err)
				return
			}
			for i := 0; i < callsPerClient; i++ {
				_ = growGoroutineStack(48)
				var out struct {
					Payload struct {
						Client int `json:"client"`
						Seq    int `json:"seq"`
					} `json:"payload"`
				}
				if err := cli.Call(ctx, "stress.echo", map[string]int{"client": id, "seq": i}, &out); err != nil {
					recordErr(err)
					return
				}
				if out.Payload.Client != id || out.Payload.Seq != i {
					recordErr(errors.New("echo payload mismatch"))
					return
				}
				_ = srv.NotifyTopic("stress:topic", rpcv1.MethodEventNotify, map[string]int{"seq": i})
			}
		}(c)
	}
	wg.Wait()
	if firstErr != nil {
		t.Fatalf("concurrent local IPC stress failed: %v", firstErr)
	}

	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not stop after cancel")
	}
}

func TestServerOversizedResponseAndNotifications(t *testing.T) {
	srv := NewServer(ServerConfig{
		ServerName:         "test-oversize",
		MaxMessageBytes:    256,
		DefaultCallTimeout: 500 * time.Millisecond,
	})
	srv.Register("test.bigResult", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]string{"blob": strings.Repeat("x", 512)}, nil
	})
	srv.Register("test.bigError", func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeInvalidParams,
			Message: strings.Repeat("e", 512),
			Data:    json.RawMessage(`{"detail":"` + strings.Repeat("d", 512) + `"}`),
		}
	})
	srv.Register("test.sub", func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, srv.SubscribeConn(ctx, "updates")
	})

	srvSide, cliSide := newInMemoryStreamPair()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.ServeConn(ctx, srvSide) }()

	cli := NewClient(cliSide, ClientConfig{MaxMessageBytes: 256})
	defer cli.Close()

	if err := cli.Call(ctx, "test.sub", nil, nil); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	callCtx, callCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer callCancel()
	err := cli.Call(callCtx, "test.bigResult", nil, nil)
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeMessageTooLarge {
		t.Fatalf("oversized result err = %v, want rpcv1.CodeMessageTooLarge", err)
	}

	err = cli.Call(callCtx, "test.bigError", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeMessageTooLarge {
		t.Fatalf("oversized error err = %v, want rpcv1.CodeMessageTooLarge", err)
	}

	hugePayload := map[string]string{"blob": strings.Repeat("n", 512)}
	if err := srv.BroadcastNotification(rpcv1.MethodEventNotify, hugePayload); !errors.Is(err, rpcv1.ErrMessageTooLarge) {
		t.Fatalf("BroadcastNotification oversized err = %v, want ErrMessageTooLarge", err)
	}
	if err := srv.NotifyTopic("updates", rpcv1.MethodEventNotify, hugePayload); !errors.Is(err, rpcv1.ErrMessageTooLarge) {
		t.Fatalf("NotifyTopic oversized err = %v, want ErrMessageTooLarge", err)
	}

	if err := cli.Call(callCtx, rpcv1.MethodPing, nil, nil); err != nil {
		t.Fatalf("healthy client disconnected after oversized notifications: %v", err)
	}
	if srv.AttachedClients() != 1 || srv.TopicSubscribers("updates") != 1 {
		t.Fatalf("client/subscription lost: attached=%d subs=%d",
			srv.AttachedClients(), srv.TopicSubscribers("updates"))
	}

	_ = cli.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn did not exit")
	}
}

func TestClientDoneAndClosedLifecycle(t *testing.T) {
	var nilCli *Client
	if !nilCli.Closed() {
		t.Fatal("nil client must report Closed() == true")
	}
	select {
	case <-nilCli.Done():
	default:
		t.Fatal("nil client Done() must be closed")
	}

	srvSide1, cliSide1 := newInMemoryStreamPair()
	cli1 := NewClient(cliSide1, ClientConfig{})
	if cli1.Closed() {
		t.Fatal("fresh client reported Closed() == true")
	}
	select {
	case <-cli1.Done():
		t.Fatal("fresh client Done() closed prematurely")
	default:
	}

	_ = srvSide1.Close()
	select {
	case <-cli1.Done():
	case <-time.After(time.Second):
		t.Fatal("client Done() did not close after peer closed transport")
	}
	if !cli1.Closed() {
		t.Fatal("client Closed() must be true after Done() closes")
	}
	if err := cli1.Notify(context.Background(), rpcv1.MethodEventNotify, nil); !errors.Is(err, ErrClientClosed) {
		t.Fatalf("Notify after peer close = %v, want ErrClientClosed", err)
	}
	if err := cli1.Close(); err != nil {
		t.Fatalf("idempotent Close after peer EOF: %v", err)
	}

	srvSide2, cliSide2 := newInMemoryStreamPair()
	defer srvSide2.Close()
	cli2 := NewClient(cliSide2, ClientConfig{})
	if err := cli2.Close(); err != nil {
		t.Fatalf("explicit Close: %v", err)
	}
	if !cli2.Closed() {
		t.Fatal("client Closed() must be true immediately after Close()")
	}
	select {
	case <-cli2.Done():
	default:
		t.Fatal("client Done() must be closed immediately after Close()")
	}
	if err := cli2.Close(); err != nil {
		t.Fatalf("second Close must be idempotent: %v", err)
	}
}

func TestClientBidirectionalHalfCloseAndMalformedFrames(t *testing.T) {
	peerToHostR, peerToHostW := io.Pipe()
	hostToPeerR, hostToPeerW := io.Pipe()
	var pipeConn *StdioConn
	pipeConn = NewStdioConnWithClose(peerToHostR, hostToPeerW, func() error {
		return errors.Join(pipeConn.CloseWrite(), peerToHostR.Close())
	})

	cli := NewClient(pipeConn, ClientConfig{
		MaxMessageBytes: 256,
		OnRequest: func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "host.ping" {
				return map[string]bool{"ok": true}, nil
			}
			return nil, &rpcv1.Error{Code: rpcv1.CodeMethodNotFound, Message: method}
		},
	})
	defer func() {
		_ = peerToHostW.Close()
		_ = hostToPeerR.Close()
		_ = cli.Close()
		cli.Wait()
	}()

	peerReader := bufio.NewReader(hostToPeerR)
	readResp := func() rpcv1.Response {
		t.Helper()
		raw, err := rpcv1.ReadMessage(peerReader, 256)
		if err != nil {
			t.Fatalf("ReadMessage: %v", err)
		}
		var resp rpcv1.Response
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		return resp
	}

	if _, err := peerToHostW.Write([]byte("{not-json\n")); err != nil {
		t.Fatalf("write invalid json: %v", err)
	}
	if resp := readResp(); resp.Error == nil || resp.Error.Code != rpcv1.CodeParseError {
		t.Fatalf("expected CodeParseError, got %+v", resp)
	}

	if _, err := peerToHostW.Write([]byte(`{"jsonrpc":"2.0","method":"` + strings.Repeat("a", 300) + "\"}\n")); err != nil {
		t.Fatalf("write oversized frame: %v", err)
	}
	if resp := readResp(); resp.Error == nil || resp.Error.Code != rpcv1.CodeMessageTooLarge {
		t.Fatalf("expected CodeMessageTooLarge, got %+v", resp)
	}

	req, _ := rpcv1.NewRequest(rpcv1.IntID(7), "host.ping", nil)
	if err := rpcv1.WriteMessageBounded(peerToHostW, req, 256); err != nil {
		t.Fatalf("write request: %v", err)
	}
	if resp := readResp(); resp.Error != nil || resp.ID == nil || resp.ID.String() != "7" {
		t.Fatalf("unexpected host.ping response: %+v", resp)
	}

	if err := cli.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	if _, err := rpcv1.ReadMessage(peerReader, 256); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF on peer stdout after CloseWrite, got %v", err)
	}
	if cli.Closed() {
		t.Fatal("CloseWrite must leave client open while inbound stream drains")
	}
}

func TestServerErrorMapperHook(t *testing.T) {
	errMapped := errors.New("custom mapped error")
	errUnmapped := errors.New("unmapped internal error")
	var mapperCalls atomic.Int32

	srv := NewServer(ServerConfig{
		ServerName: "test-error-mapper",
		ErrorMapper: func(err error) *rpcv1.Error {
			mapperCalls.Add(1)
			if errors.Is(err, errMapped) {
				return &rpcv1.Error{
					Code:    rpcv1.CodeStaleFence,
					Message: "mapped: " + err.Error(),
					Data:    json.RawMessage(`{"reason":"stale"}`),
				}
			}
			return nil
		},
	})
	srv.Register("test.mapped", func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, errMapped
	})
	srv.Register("test.unmapped", func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, errUnmapped
	})
	srv.Register("test.explicit", func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "missing"}
	})
	srv.Register("test.canceled", func(_ context.Context, _ json.RawMessage) (any, error) {
		return nil, context.Canceled
	})

	srvSide, cliSide := newInMemoryStreamPair()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.ServeConn(ctx, srvSide) }()

	cli := NewClient(cliSide, ClientConfig{})
	defer cli.Close()

	var rpcErr *rpcv1.Error
	err := cli.Call(ctx, "test.mapped", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeStaleFence ||
		rpcErr.Message != "mapped: custom mapped error" ||
		string(rpcErr.Data) != `{"reason":"stale"}` {
		t.Fatalf("mapped error = %#v, want CodeStaleFence with data", err)
	}

	err = cli.Call(ctx, "test.unmapped", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInternalError {
		t.Fatalf("unmapped error = %#v, want CodeInternalError", err)
	}

	callsBefore := mapperCalls.Load()
	err = cli.Call(ctx, "test.explicit", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeNotFound {
		t.Fatalf("explicit error = %#v, want CodeNotFound", err)
	}
	err = cli.Call(ctx, "test.canceled", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCancelled {
		t.Fatalf("canceled error = %#v, want CodeCancelled", err)
	}
	if mapperCalls.Load() != callsBefore {
		t.Fatalf("ErrorMapper invoked for explicit/context errors: before=%d after=%d",
			callsBefore, mapperCalls.Load())
	}

	_ = cli.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn did not exit")
	}
}

func TestReverseRPCBidirectionalConcurrentAndCancel(t *testing.T) {
	srv := NewServer(ServerConfig{
		ServerName:         "test-reverse-rpc",
		MaxConcurrentCalls: 32,
		DefaultCallTimeout: 5 * time.Second,
	})

	var regMu sync.Mutex
	var lastRelease func()
	srv.Register("desktop.register", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID string   `json:"host_id"`
			Caps   []string `json:"caps"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		rel, err := srv.RegisterDesktop(ctx, p.HostID, p.Caps)
		if err != nil {
			return nil, err
		}
		regMu.Lock()
		lastRelease = rel
		regMu.Unlock()
		return map[string]bool{"ok": true}, nil
	})
	srv.Register("desktop.unregister", func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]bool{"removed": srv.UnregisterDesktop(ctx)}, nil
	})
	srv.Register("server.echo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Value int `json:"value"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]int{"echo": p.Value}, nil
	})
	srv.Register("server.bounce", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Value int `json:"value"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var out struct {
			Computed int `json:"computed"`
		}
		if err := srv.CallDesktop(ctx, "desktop.compute", map[string]int{"n": p.Value}, &out); err != nil {
			return nil, err
		}
		return map[string]int{"result": out.Computed}, nil
	})

	if srv.HasDesktop() {
		t.Fatal("HasDesktop must be false before registration")
	}
	if err := srv.CallDesktop(context.Background(), "desktop.compute", nil, nil); !errors.Is(err, ErrNoDesktopRegistered) {
		t.Fatalf("CallDesktop before register = %v, want ErrNoDesktopRegistered", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvSide, cliSide := newInMemoryStreamPair()
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.ServeConn(ctx, srvSide) }()

	hangStarted := make(chan struct{}, 1)
	hangCancelled := make(chan struct{}, 1)
	var cli *Client
	cli = NewClient(cliSide, ClientConfig{
		OnRequest: func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "desktop.compute":
				var p struct {
					N int `json:"n"`
				}
				if err := json.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				var echoOut struct {
					Echo int `json:"echo"`
				}
				if err := cli.Call(reqCtx, "server.echo", map[string]int{"value": p.N}, &echoOut); err != nil {
					return nil, err
				}
				return map[string]int{"computed": echoOut.Echo * 2}, nil
			case "desktop.error":
				return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "bad desktop op"}
			case "desktop.hang":
				select {
				case hangStarted <- struct{}{}:
				default:
				}
				<-reqCtx.Done()
				select {
				case hangCancelled <- struct{}{}:
				default:
				}
				return nil, reqCtx.Err()
			default:
				return nil, &rpcv1.Error{Code: rpcv1.CodeMethodNotFound, Message: method}
			}
		},
	})
	defer func() {
		_ = cli.Close()
		cli.Wait()
	}()

	if err := cli.Call(ctx, "desktop.register", map[string]any{
		"host_id": "desktop-1",
		"caps":    []string{"ui.toast", "terminal.split"},
	}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}
	if !srv.HasDesktop() {
		t.Fatal("HasDesktop = false after register")
	}
	info, ok := srv.DesktopInfo()
	if !ok || info.HostID != "desktop-1" || len(info.Capabilities) != 2 {
		t.Fatalf("unexpected DesktopInfo: ok=%v info=%+v", ok, info)
	}
	info.Capabilities[0] = "mutated"
	info2, _ := srv.DesktopInfo()
	if info2.Capabilities[0] != "ui.toast" {
		t.Fatalf("DesktopInfo exposed mutable slice: %+v", info2.Capabilities)
	}

	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers*3)
	for i := 1; i <= workers; i++ {
		wg.Add(3)
		go func(v int) {
			defer wg.Done()
			var out struct {
				Echo int `json:"echo"`
			}
			if err := cli.Call(ctx, "server.echo", map[string]int{"value": v}, &out); err != nil {
				errCh <- err
				return
			}
			if out.Echo != v {
				errCh <- errors.New("echo mismatch")
			}
		}(i)
		go func(v int) {
			defer wg.Done()
			var out struct {
				Result int `json:"result"`
			}
			if err := cli.Call(ctx, "server.bounce", map[string]int{"value": v}, &out); err != nil {
				errCh <- err
				return
			}
			if out.Result != v*2 {
				errCh <- errors.New("bounce mismatch")
			}
		}(i)
		go func(v int) {
			defer wg.Done()
			var out struct {
				Computed int `json:"computed"`
			}
			if err := srv.CallDesktop(ctx, "desktop.compute", map[string]int{"n": v}, &out); err != nil {
				errCh <- err
				return
			}
			if out.Computed != v*2 {
				errCh <- errors.New("CallDesktop mismatch")
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent bidirectional RPC error: %v", err)
	}

	var rpcErr *rpcv1.Error
	err := srv.CallDesktop(ctx, "desktop.error", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("CallDesktop desktop.error = %v, want CodeInvalidParams", err)
	}

	timeoutCtx, timeoutCancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer timeoutCancel()
	if err := srv.CallDesktop(timeoutCtx, "desktop.hang", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CallDesktop timeout = %v, want context.DeadlineExceeded", err)
	}
	select {
	case <-hangStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("desktop.hang never started")
	}
	select {
	case <-hangCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("server $/cancelRequest did not cancel client OnRequest context")
	}

	regMu.Lock()
	firstRelease := lastRelease
	regMu.Unlock()
	if err := cli.Call(ctx, "desktop.register", map[string]any{
		"host_id": "desktop-1-v2",
		"caps":    []string{"file.open"},
	}, nil); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	firstRelease()
	if info, ok := srv.DesktopInfo(); !ok || info.HostID != "desktop-1-v2" {
		t.Fatalf("stale release cleared newer registration: ok=%v info=%+v", ok, info)
	}

	var unregOut struct {
		Removed bool `json:"removed"`
	}
	if err := cli.Call(ctx, "desktop.unregister", nil, &unregOut); err != nil || !unregOut.Removed {
		t.Fatalf("desktop.unregister err=%v out=%+v", err, unregOut)
	}
	if srv.HasDesktop() {
		t.Fatal("HasDesktop must be false after unregister")
	}

	_ = cli.Close()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("ServeConn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn did not exit")
	}
}

func TestReverseRPCDesktopDisconnectCancelsInflightCall(t *testing.T) {
	disconnected := make(chan *Conn, 2)
	srv := NewServer(ServerConfig{
		ServerName: "test-disconnect-cancel",
		OnDisconnect: func(c *Conn) {
			disconnected <- c
		},
	})
	srv.Register("desktop.register", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID string `json:"host_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		_, err := srv.RegisterDesktop(ctx, p.HostID, nil)
		return map[string]bool{"ok": true}, err
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv1, cliSide1 := newInMemoryStreamPair()
	done1 := make(chan error, 1)
	go func() { done1 <- srv.ServeConn(ctx, srv1) }()

	blockStarted := make(chan struct{}, 1)
	cli1 := NewClient(cliSide1, ClientConfig{
		OnRequest: func(reqCtx context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "desktop.block" {
				blockStarted <- struct{}{}
				<-reqCtx.Done()
				return nil, reqCtx.Err()
			}
			return nil, nil
		},
	})

	if err := cli1.Call(ctx, "desktop.register", map[string]string{"host_id": "desktop-a"}, nil); err != nil {
		t.Fatalf("register desktop-a: %v", err)
	}

	callErrCh := make(chan error, 1)
	go func() {
		callErrCh <- srv.CallDesktop(ctx, "desktop.block", nil, nil)
	}()

	select {
	case <-blockStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("desktop.block did not reach client")
	}

	_ = cli1.Close()

	select {
	case err := <-callErrCh:
		if !errors.Is(err, ErrClientClosed) {
			t.Fatalf("in-flight CallDesktop after disconnect = %v, want ErrClientClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight CallDesktop did not abort on disconnect")
	}

	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn 1 did not exit")
	}
	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("OnDisconnect was not called")
	}
	if srv.HasDesktop() {
		t.Fatal("HasDesktop must be false after desktop disconnect")
	}
	if err := srv.CallDesktop(ctx, "desktop.block", nil, nil); !errors.Is(err, ErrNoDesktopRegistered) {
		t.Fatalf("CallDesktop after disconnect = %v, want ErrNoDesktopRegistered", err)
	}

	srvOld, cliOldSide := newInMemoryStreamPair()
	srvNew, cliNewSide := newInMemoryStreamPair()
	doneOld := make(chan error, 1)
	doneNew := make(chan error, 1)
	go func() { doneOld <- srv.ServeConn(ctx, srvOld) }()
	go func() { doneNew <- srv.ServeConn(ctx, srvNew) }()

	cliOld := NewClient(cliOldSide, ClientConfig{})
	cliNew := NewClient(cliNewSide, ClientConfig{})
	defer cliNew.Close()

	if err := cliOld.Call(ctx, "desktop.register", map[string]string{"host_id": "desktop-old"}, nil); err != nil {
		t.Fatalf("register old: %v", err)
	}
	if err := cliNew.Call(ctx, "desktop.register", map[string]string{"host_id": "desktop-new"}, nil); err != nil {
		t.Fatalf("register new: %v", err)
	}
	_ = cliOld.Close()
	select {
	case <-doneOld:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn old did not exit")
	}
	info, ok := srv.DesktopInfo()
	if !ok || info.HostID != "desktop-new" {
		t.Fatalf("old disconnect clobbered new desktop registration: ok=%v info=%+v", ok, info)
	}

	_ = cliNew.Close()
	select {
	case <-doneNew:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn new did not exit")
	}
}

func TestPublishEventSequencedAndOverflowFailFast(t *testing.T) {
	srv := NewServer(ServerConfig{
		ServerName:      "test-event-bus",
		MaxMessageBytes: 512,
		NotifyQueueSize: 4,
		WriteTimeout:    500 * time.Millisecond,
	})
	srv.Register("event.sub", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "seq": srv.EventSeq()}, srv.SubscribeConn(ctx, p.Topic)
	})

	if _, err := srv.PublishEvent("   ", "created", nil); !errors.Is(err, ErrEmptyTopic) {
		t.Fatalf("empty topic err = %v, want ErrEmptyTopic", err)
	}
	if _, err := srv.PublishEvent("workspace", "  ", nil); !errors.Is(err, ErrEmptyEventType) {
		t.Fatalf("empty event type err = %v, want ErrEmptyEventType", err)
	}
	if _, err := srv.PublishEvent("workspace", "huge", map[string]string{"x": strings.Repeat("a", 600)}); !errors.Is(err, rpcv1.ErrMessageTooLarge) {
		t.Fatalf("oversized event err = %v, want ErrMessageTooLarge", err)
	}
	if srv.EventSeq() != 0 {
		t.Fatalf("EventSeq advanced after failed publish: got %d, want 0", srv.EventSeq())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvExact, cliExactSide := newInMemoryStreamPair()
	srvWild, cliWildSide := newInMemoryStreamPair()
	srvSlow, cliSlowSide := newInMemoryStreamPair()
	doneExact := make(chan error, 1)
	doneWild := make(chan error, 1)
	doneSlow := make(chan error, 1)
	go func() { doneExact <- srv.ServeConn(ctx, srvExact) }()
	go func() { doneWild <- srv.ServeConn(ctx, srvWild) }()
	go func() { doneSlow <- srv.ServeConn(ctx, srvSlow) }()

	exactCh := make(chan EventEnvelope, 32)
	wildCh := make(chan EventEnvelope, 32)
	var slowMu sync.Mutex
	var slowSeqs []uint64
	slowStarted := make(chan struct{}, 1)
	slowGate := make(chan struct{})
	defer func() {
		select {
		case <-slowGate:
		default:
			close(slowGate)
		}
	}()

	decodeEnv := func(method string, raw json.RawMessage) (EventEnvelope, bool) {
		if method != rpcv1.MethodEventNotify {
			return EventEnvelope{}, false
		}
		var env EventEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			return EventEnvelope{}, false
		}
		return env, true
	}

	cliExact := NewClient(cliExactSide, ClientConfig{
		OnNotification: func(method string, raw json.RawMessage) {
			if env, ok := decodeEnv(method, raw); ok {
				exactCh <- env
			}
		},
	})
	defer cliExact.Close()

	cliWild := NewClient(cliWildSide, ClientConfig{
		OnNotification: func(method string, raw json.RawMessage) {
			if env, ok := decodeEnv(method, raw); ok {
				wildCh <- env
			}
		},
	})
	defer cliWild.Close()

	cliSlow := NewClient(cliSlowSide, ClientConfig{
		OnNotification: func(method string, raw json.RawMessage) {
			if env, ok := decodeEnv(method, raw); ok {
				slowMu.Lock()
				slowSeqs = append(slowSeqs, env.Seq)
				slowMu.Unlock()
				select {
				case slowStarted <- struct{}{}:
				default:
				}
				<-slowGate
			}
		},
	})
	defer cliSlow.Close()

	for _, sub := range []struct {
		cli   *Client
		topic string
	}{
		{cliExact, "workspace"},
		{cliWild, EventTopicAll},
		{cliWild, "workspace"},
		{cliSlow, "workspace"},
	} {
		if err := sub.cli.Call(ctx, "event.sub", map[string]string{"topic": sub.topic}, nil); err != nil {
			t.Fatalf("subscribe %s: %v", sub.topic, err)
		}
	}

	seq1, err := srv.PublishEvent("workspace", "created", map[string]string{"id": "ws-1"})
	if err != nil || seq1 != 1 {
		t.Fatalf("PublishEvent 1: seq=%d err=%v", seq1, err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow subscriber never got initial event")
	}
	for _, pair := range []struct {
		name string
		ch   <-chan EventEnvelope
	}{
		{"exact", exactCh},
		{"wildcard", wildCh},
	} {
		select {
		case env := <-pair.ch:
			if env.Seq != 1 || env.Topic != "workspace" || env.Type != "created" || env.Timestamp.IsZero() {
				t.Fatalf("%s subscriber got %+v, want seq=1 workspace/created", pair.name, env)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s subscriber timed out waiting for seq 1", pair.name)
		}
	}

	seq2, err := srv.PublishEvent("approval", "requested", map[string]string{"id": "ap-1"})
	if err != nil || seq2 != 2 {
		t.Fatalf("PublishEvent 2: seq=%d err=%v", seq2, err)
	}
	select {
	case env := <-wildCh:
		if env.Seq != 2 || env.Topic != "approval" || env.Type != "requested" {
			t.Fatalf("wildcard subscriber got %+v, want seq=2 approval/requested", env)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wildcard subscriber timed out waiting for seq 2")
	}

	const burst = 8
	for i := 0; i < burst; i++ {
		wantSeq := uint64(3 + i)
		seq, perr := srv.PublishEvent("workspace", "updated", map[string]int{"i": i})
		if perr != nil || seq != wantSeq {
			t.Fatalf("PublishEvent burst #%d: seq=%d err=%v", i, seq, perr)
		}
		for _, pair := range []struct {
			name string
			ch   <-chan EventEnvelope
		}{
			{"exact", exactCh},
			{"wildcard", wildCh},
		} {
			select {
			case env := <-pair.ch:
				if env.Seq != wantSeq || env.Topic != "workspace" || env.Timestamp.IsZero() {
					t.Fatalf("%s subscriber got %+v, want seq=%d topic=workspace", pair.name, env, wantSeq)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s subscriber timed out waiting for seq %d", pair.name, wantSeq)
			}
		}
	}
	if srv.EventSeq() != uint64(2+burst) {
		t.Fatalf("EventSeq = %d, want %d", srv.EventSeq(), 2+burst)
	}

	select {
	case <-doneSlow:
	case <-time.After(2 * time.Second):
		t.Fatal("slow subscriber was not closed fail-fast on queue overflow")
	}
	close(slowGate)
	select {
	case <-cliSlow.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("slow client did not observe disconnect")
	}

	slowMu.Lock()
	for i := 1; i < len(slowSeqs); i++ {
		if slowSeqs[i] != slowSeqs[i-1]+1 {
			t.Fatalf("slow subscriber observed mid-stream seq gap before close: %v", slowSeqs)
		}
	}
	slowMu.Unlock()

	select {
	case extra := <-exactCh:
		t.Fatalf("exact subscriber received unexpected extra event: %+v", extra)
	case extra := <-wildCh:
		t.Fatalf("wildcard subscriber received duplicate event: %+v", extra)
	default:
	}

	_ = cliExact.Close()
	_ = cliWild.Close()
	for _, ch := range []chan error{doneExact, doneWild} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("ServeConn did not exit")
		}
	}
}

func TestUIWakeSignalWaitAndCancellation(t *testing.T) {
	dir := t.TempDir()

	evName1, err := DefaultUIWakeEventName(dir)
	if err != nil {
		t.Fatalf("DefaultUIWakeEventName 1: %v", err)
	}
	evName2, err := DefaultUIWakeEventName(dir)
	if err != nil {
		t.Fatalf("DefaultUIWakeEventName 2: %v", err)
	}
	if evName1 != evName2 || !strings.HasPrefix(evName1, uiWakeEventPrefix) || len(evName1) != len(uiWakeEventPrefix)+16 {
		t.Fatalf("unexpected wake event name: %q vs %q", evName1, evName2)
	}

	shortWake, err := resolveUnixWakeSocketPath("/var/lib/neowarp", 501)
	if err != nil || shortWake != "/var/lib/neowarp/run/ui-wake.sock" {
		t.Fatalf("short wake socket = %q err=%v", shortWake, err)
	}
	longDir := "/var/folders/xx/" + strings.Repeat("w", 90) + "/data"
	longWake, err := resolveUnixWakeSocketPath(longDir, 501)
	if err != nil {
		t.Fatalf("long wake socket: %v", err)
	}
	if !strings.HasPrefix(longWake, "/tmp/nw-501-") || !strings.HasSuffix(longWake, "/w.sock") || len(longWake) > 48 {
		t.Fatalf("unexpected long wake socket: %q", longWake)
	}

	if err := SignalUIWake("   "); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("SignalUIWake blank = %v, want ErrInvalidEndpoint", err)
	}
	if err := WaitUIWake(context.Background(), "   ", nil); !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("WaitUIWake blank = %v, want ErrInvalidEndpoint", err)
	}
	if err := SignalUIWake(dir); err != nil {
		t.Fatalf("SignalUIWake with no listener = %v, want nil", err)
	}

	canceledCtx, cancelImmediate := context.WithCancel(context.Background())
	cancelImmediate()
	if err := WaitUIWake(canceledCtx, dir, nil); err != nil {
		t.Fatalf("WaitUIWake with canceled ctx = %v, want nil", err)
	}

	w, err := openUIWake(dir)
	if err != nil {
		t.Fatalf("openUIWake: %v", err)
	}
	waitCtx, waitCancel := context.WithCancel(context.Background())
	wokeCh := make(chan struct{}, 4)
	var wakes atomic.Int32
	waitDone := make(chan error, 1)
	go func() {
		defer func() { _ = w.close() }()
		waitDone <- w.wait(waitCtx, func() {
			wakes.Add(1)
			select {
			case wokeCh <- struct{}{}:
			default:
			}
		})
	}()

	for i := 1; i <= 2; i++ {
		if err := SignalUIWake(dir); err != nil {
			waitCancel()
			t.Fatalf("SignalUIWake #%d: %v", i, err)
		}
		select {
		case <-wokeCh:
		case <-time.After(2 * time.Second):
			waitCancel()
			t.Fatalf("WaitUIWake did not wake on signal #%d", i)
		}
	}
	if got := wakes.Load(); got != 2 {
		waitCancel()
		t.Fatalf("wake count = %d, want 2", got)
	}

	waitCancel()
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("wait returned error on cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitUIWake did not exit promptly after ctx cancel")
	}

	dir2 := t.TempDir()
	pubCtx, pubCancel := context.WithCancel(context.Background())
	pubDone := make(chan error, 1)
	go func() {
		pubDone <- WaitUIWake(pubCtx, dir2, func() {})
	}()
	pubCancel()
	select {
	case err := <-pubDone:
		if err != nil {
			t.Fatalf("WaitUIWake public cancel returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitUIWake did not exit after cancel")
	}
}

func TestReverseRPCOverLocalTransport(t *testing.T) {
	ep, err := DefaultEndpoint(t.TempDir())
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	ln, err := Listen(ep)
	if err != nil {
		t.Fatalf("Listen(%v): %v", ep, err)
	}
	defer func() { _ = ln.Close() }()

	srv := NewServer(ServerConfig{ServerName: "test-local-reverse"})
	srv.Register("desktop.register", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID string `json:"host_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		_, err := srv.RegisterDesktop(ctx, p.HostID, []string{"ui.toast"})
		return map[string]bool{"ok": true}, err
	})
	srv.Register("event.sub", func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, srv.SubscribeConn(ctx, EventTopicAll)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ctx, ln) }()

	evCh := make(chan EventEnvelope, 4)
	blockStarted := make(chan struct{}, 1)
	cli, err := Dial(ctx, ln.Endpoint(), ClientConfig{
		OnNotification: func(method string, raw json.RawMessage) {
			if method == rpcv1.MethodEventNotify {
				var env EventEnvelope
				if json.Unmarshal(raw, &env) == nil {
					evCh <- env
				}
			}
		},
		OnRequest: func(reqCtx context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case "desktop.ping":
				return map[string]any{"pong": true, "raw": json.RawMessage(raw)}, nil
			case "desktop.block":
				blockStarted <- struct{}{}
				<-reqCtx.Done()
				return nil, reqCtx.Err()
			default:
				return nil, &rpcv1.Error{Code: rpcv1.CodeMethodNotFound, Message: method}
			}
		},
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}

	if err := cli.Call(ctx, "desktop.register", map[string]string{"host_id": "win-shell"}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}
	if err := cli.Call(ctx, "event.sub", nil, nil); err != nil {
		t.Fatalf("event.sub: %v", err)
	}

	var pong struct {
		Pong bool `json:"pong"`
	}
	if err := srv.CallDesktop(ctx, "desktop.ping", map[string]string{"k": "v"}, &pong); err != nil || !pong.Pong {
		t.Fatalf("CallDesktop desktop.ping err=%v pong=%+v", err, pong)
	}

	seq, err := srv.PublishEvent("ui", "toast", map[string]string{"msg": "ready"})
	if err != nil || seq != 1 {
		t.Fatalf("PublishEvent: seq=%d err=%v", seq, err)
	}
	select {
	case env := <-evCh:
		if env.Seq != 1 || env.Topic != "ui" || env.Type != "toast" {
			t.Fatalf("unexpected event envelope: %+v", env)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sequenced event over local transport")
	}

	callErrCh := make(chan error, 1)
	go func() {
		callErrCh <- srv.CallDesktop(ctx, "desktop.block", nil, nil)
	}()
	select {
	case <-blockStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("desktop.block did not reach client over local transport")
	}

	_ = cli.Close()
	cli.Wait()

	select {
	case err := <-callErrCh:
		if !errors.Is(err, ErrClientClosed) {
			t.Fatalf("in-flight CallDesktop after close = %v, want ErrClientClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight CallDesktop did not abort over local transport")
	}

	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not exit")
	}
}

func TestHelloReturnsVersionBinaryHashAndFeatures(t *testing.T) {
	features := []string{"hot-update-v1", "chat-live-snapshot"}
	srv := NewServer(ServerConfig{
		ServerName: "neowarpd",
		Version:    "1.2.3",
		BinaryHash: "deadbeef01234567",
		Features:   features,
	})
	features[0] = "mutated"

	srvSide, cliSide := newInMemoryStreamPair()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.ServeConn(ctx, srvSide) }()

	cli := NewClient(cliSide, ClientConfig{})
	defer cli.Close()

	hello, err := cli.Hello(ctx, "desktop", "1.2.3")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.Version != "1.2.3" || hello.BinaryHash != "deadbeef01234567" {
		t.Fatalf("unexpected hello metadata: %+v", hello)
	}
	if len(hello.Features) != 2 || hello.Features[0] != "hot-update-v1" || hello.Features[1] != "chat-live-snapshot" {
		t.Fatalf("unexpected features: %+v", hello.Features)
	}
	hello.Features[1] = "client-mutated"
	hello2, err := cli.Hello(ctx, "desktop", "1.2.3")
	if err != nil {
		t.Fatalf("Hello 2: %v", err)
	}
	if hello2.Features[1] != "chat-live-snapshot" {
		t.Fatalf("Hello exposed mutable features slice: %+v", hello2.Features)
	}

	_ = cli.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeConn did not exit")
	}
}

func TestNamedEndpointsLocksAndHostLeases(t *testing.T) {
	dir := t.TempDir()
	ep1, err := NamedEndpoint(dir, "pty-abc123")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ep2, err := NamedEndpoint(dir, "toolsd")
	if err != nil {
		t.Fatalf("NamedEndpoint(toolsd): %v", err)
	}
	if ep1.Address == ep2.Address {
		t.Fatalf("distinct named endpoints collided: %+v vs %+v", ep1, ep2)
	}
	if _, err := NamedEndpoint(dir, "../escape"); err == nil {
		t.Fatal("expected traversal endpoint name rejected")
	}

	lockA, err := AcquireNamedInstanceLock(dir, "pty-abc123")
	if err != nil {
		t.Fatalf("AcquireNamedInstanceLock A: %v", err)
	}
	defer func() { _ = lockA.Release() }()
	if _, err := AcquireNamedInstanceLock(dir, "pty-abc123"); !errors.Is(err, ErrInstanceAlreadyRunning) {
		t.Fatalf("duplicate named lock = %v, want ErrInstanceAlreadyRunning", err)
	}
	lockB, err := AcquireNamedInstanceLock(dir, "toolsd")
	if err != nil {
		t.Fatalf("independent named lock B failed: %v", err)
	}
	_ = lockB.Release()

	livePath, err := WriteHostLease(dir, HostLease{
		Role:            "pty",
		Version:         "1.0.0-alpha.1",
		BinaryHash:      "abcdef012345",
		ProtocolVersion: 1,
		EndpointKind:    string(ep1.Kind),
		EndpointAddress: ep1.Address,
	})
	if err != nil {
		t.Fatalf("WriteHostLease live: %v", err)
	}
	defer RemoveHostLease(livePath)

	stalePath, err := WriteHostLease(dir, HostLease{
		PID:     99999999,
		Role:    "pty",
		Version: "1.0.0-old",
	})
	if err != nil {
		t.Fatalf("WriteHostLease stale: %v", err)
	}
	leases := ListLiveHostLeases(dir, "pty")
	if len(leases) != 1 || leases[0].PID != os.Getpid() || leases[0].Version != "1.0.0-alpha.1" {
		t.Fatalf("ListLiveHostLeases = %+v, want only live current pid", leases)
	}
	if _, statErr := os.Stat(stalePath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected dead PID lease pruned, stat err=%v", statErr)
	}
}

func TestResolveExecutableVersionAndHostLeaseIdentity(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{`C:\Users\dev\AppData\Local\NeoWarp ADE\versions\1.2.3-alpha.1\neowarpd.exe`, "1.2.3-alpha.1"},
		{`/opt/neowarp/versions/2.0.0+20261227/neowarp-pty`, "2.0.0+20261227"},
		{`/srv/versions/outer/versions/3.1.4/x64/OpenConsole.exe`, "3.1.4"},
		{`D:\dev\NeoWarp\bin\neowarpd.exe`, ""},
		{`/opt/neowarp/versions/../escape/neowarpd`, ""},
		{`/opt/neowarp/versions/.hidden/neowarpd`, ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ResolveExecutableVersion(tc.path); got != tc.want {
			t.Errorf("ResolveExecutableVersion(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}

	dir := t.TempDir()
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	livePath, err := WriteHostLease(dir, HostLease{
		Role:    "neowarpd",
		Version: "1.0.0-alpha.5",
	})
	if err != nil {
		t.Fatalf("WriteHostLease live: %v", err)
	}
	defer RemoveHostLease(livePath)

	leases := ListLiveHostLeases(dir, "neowarpd")
	if len(leases) != 1 {
		t.Fatalf("ListLiveHostLeases = %+v, want 1 live lease", leases)
	}
	if leases[0].ExePath == "" || leases[0].StartedAtUnix <= 0 {
		t.Fatalf("WriteHostLease did not populate identity fields: %+v", leases[0])
	}

	autoVerPath, err := WriteHostLease(dir, HostLease{
		PID:     99999998,
		Role:    "tools",
		Version: "1.0.0-dev",
		ExePath: filepath.Join(t.TempDir(), "versions", "4.5.6-beta.1", "neowarpd.exe"),
	})
	if err != nil {
		t.Fatalf("WriteHostLease auto version: %v", err)
	}
	rawAuto, err := os.ReadFile(autoVerPath)
	if err != nil {
		t.Fatalf("read autoVerPath: %v", err)
	}
	var parsedAuto HostLease
	if err := json.Unmarshal(rawAuto, &parsedAuto); err != nil {
		t.Fatalf("unmarshal autoVerPath: %v", err)
	}
	if parsedAuto.Version != "4.5.6-beta.1" {
		t.Fatalf("auto-filled Version = %q, want 4.5.6-beta.1", parsedAuto.Version)
	}
	RemoveHostLease(autoVerPath)

	leaseDir, err := HostLeaseDir(dir)
	if err != nil {
		t.Fatalf("HostLeaseDir: %v", err)
	}
	reusedExeFile := filepath.Join(leaseDir, "pty-reused-exe.json")
	reusedExeJSON := fmt.Sprintf(
		`{"pid":%d,"role":"pty","version":"1.0.0-stale","exe_path":%q,"started_at_unix":%d}`,
		os.Getpid(),
		filepath.Join(t.TempDir(), "versions", "1.0.0-stale", "neowarp-pty.exe"),
		leases[0].StartedAtUnix,
	)
	if err := os.WriteFile(reusedExeFile, []byte(reusedExeJSON), 0o600); err != nil {
		t.Fatalf("write reusedExeFile: %v", err)
	}
	reusedTimeFile := filepath.Join(leaseDir, "pty-reused-time.json")
	reusedTimeJSON := fmt.Sprintf(
		`{"pid":%d,"role":"pty","version":"1.0.0-stale","exe_path":%q,"started_at_unix":%d}`,
		os.Getpid(),
		selfExe,
		leases[0].StartedAtUnix-3600,
	)
	if err := os.WriteFile(reusedTimeFile, []byte(reusedTimeJSON), 0o600); err != nil {
		t.Fatalf("write reusedTimeFile: %v", err)
	}
	legacyFile := filepath.Join(leaseDir, "legacy-live.json")
	legacyJSON := fmt.Sprintf(`{"pid":%d,"role":"legacy","version":"1.0.0-legacy"}`, os.Getpid())
	if err := os.WriteFile(legacyFile, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacyFile: %v", err)
	}
	defer RemoveHostLease(legacyFile)

	if ptyLeases := ListLiveHostLeases(dir, "pty"); len(ptyLeases) != 0 {
		t.Fatalf("expected PID-reused pty leases pruned, got %+v", ptyLeases)
	}
	if _, statErr := os.Stat(reusedExeFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected reusedExeFile removed, stat err=%v", statErr)
	}
	if _, statErr := os.Stat(reusedTimeFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected reusedTimeFile removed, stat err=%v", statErr)
	}
	legacyLeases := ListLiveHostLeases(dir, "legacy")
	if len(legacyLeases) != 1 || legacyLeases[0].Version != "1.0.0-legacy" {
		t.Fatalf("legacy lease without exe_path/started_at_unix should stay valid, got %+v", legacyLeases)
	}
}

func TestServerConcurrentDualListenerServeNoWaitGroupReuse(t *testing.T) {
	dir := t.TempDir()
	ep1, err := NamedEndpoint(dir, "dual-1")
	if err != nil {
		t.Fatalf("NamedEndpoint 1: %v", err)
	}
	ep2, err := NamedEndpoint(dir, "dual-2")
	if err != nil {
		t.Fatalf("NamedEndpoint 2: %v", err)
	}
	ln1, err := Listen(ep1)
	if err != nil {
		t.Fatalf("Listen 1: %v", err)
	}
	ln2, err := Listen(ep2)
	if err != nil {
		_ = ln1.Close()
		t.Fatalf("Listen 2: %v", err)
	}

	srv := NewServer(ServerConfig{ServerName: "dual-test"})
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel1()
	defer cancel2()

	done1 := make(chan error, 1)
	done2 := make(chan error, 1)
	go func() { done1 <- srv.Serve(ctx1, ln1) }()
	go func() { done2 <- srv.Serve(ctx2, ln2) }()

	c1, err := Dial(ctx1, ep1, ClientConfig{})
	if err != nil {
		t.Fatalf("Dial 1: %v", err)
	}
	c2, err := Dial(ctx2, ep2, ClientConfig{})
	if err != nil {
		_ = c1.Close()
		t.Fatalf("Dial 2: %v", err)
	}
	defer func() { _ = c2.Close() }()

	if err := c1.Call(ctx1, rpcv1.MethodPing, nil, nil); err != nil {
		t.Fatalf("Ping 1: %v", err)
	}
	if err := c2.Call(ctx2, rpcv1.MethodPing, nil, nil); err != nil {
		t.Fatalf("Ping 2: %v", err)
	}

	cancel1()
	_ = c1.Close()
	for i := 0; i < 8; i++ {
		extra, derr := Dial(ctx2, ep2, ClientConfig{})
		if derr != nil {
			t.Fatalf("Dial 2 during ln1 close (#%d): %v", i, derr)
		}
		if perr := extra.Call(ctx2, rpcv1.MethodPing, nil, nil); perr != nil {
			_ = extra.Close()
			t.Fatalf("Ping 2 extra (#%d): %v", i, perr)
		}
		_ = extra.Close()
	}

	select {
	case err := <-done1:
		if err != nil {
			t.Fatalf("Serve 1 exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve 1 blocked on ln2 connections instead of exiting independently")
	}

	cancel2()
	_ = c2.Close()
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("Serve 2 exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve 2 did not exit after cancel")
	}
}

func TestServerRegisterWithNoCallTimeoutOutlivesDefaultAndHonorsCancel(t *testing.T) {
	dir := t.TempDir()
	ep, err := NamedEndpoint(dir, "no-timeout")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := Listen(ep)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	srv := NewServer(ServerConfig{
		ServerName:         "timeout-test",
		DefaultCallTimeout: 60 * time.Millisecond,
	})
	srv.Register("test.default_slow", func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-time.After(200 * time.Millisecond):
			return map[string]bool{"ok": true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	srv.RegisterWithTimeout("test.unlimited", NoCallTimeout, func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-time.After(150 * time.Millisecond):
			return map[string]bool{"ok": true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	startedCancel := make(chan struct{})
	srv.RegisterWithTimeout("test.unlimited_block", NoCallTimeout, func(ctx context.Context, _ json.RawMessage) (any, error) {
		close(startedCancel)
		<-ctx.Done()
		return nil, ctx.Err()
	})

	serveCtx, serveCancel := context.WithCancel(context.Background())
	defer serveCancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(serveCtx, ln) }()

	cli, err := Dial(serveCtx, ep, ClientConfig{})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = cli.Close() }()

	if err := cli.Call(serveCtx, "test.default_slow", nil, nil); err == nil {
		t.Fatal("expected default timeout RPC to fail")
	}
	var out map[string]bool
	if err := cli.Call(serveCtx, "test.unlimited", nil, &out); err != nil || !out["ok"] {
		t.Fatalf("NoCallTimeout RPC failed: out=%+v err=%v", out, err)
	}

	callCtx, callCancel := context.WithCancel(serveCtx)
	callErrCh := make(chan error, 1)
	go func() { callErrCh <- cli.Call(callCtx, "test.unlimited_block", nil, nil) }()
	<-startedCancel
	callCancel()
	select {
	case cerr := <-callErrCh:
		if !errors.Is(cerr, context.Canceled) {
			t.Fatalf("canceled NoCallTimeout RPC err = %v, want context.Canceled", cerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("NoCallTimeout RPC did not unblock on caller cancel")
	}

	serveCancel()
	_ = cli.Close()
	<-serveDone
}

func TestLargeFramesDecodeCleanlyOver32KiBReadBuffer(t *testing.T) {
	srv := NewServer(ServerConfig{ServerName: "large-frame-test"})
	srv.Register("test.big", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Blob string `json:"blob"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		return map[string]any{"len": len(in.Blob), "blob": in.Blob}, nil
	})
	srv.Register("test.sub", func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, srv.SubscribeConn(ctx, "big")
	})
	srv.Register("test.empty_raw", func(_ context.Context, _ json.RawMessage) (any, error) {
		return json.RawMessage{}, nil
	})

	srvSide, cliSide := newInMemoryStreamPair()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.ServeConn(ctx, srvSide) }()

	gotNote := make(chan int, 1)
	cli := NewClient(cliSide, ClientConfig{
		OnNotification: func(_ string, raw json.RawMessage) {
			var env EventEnvelope
			if json.Unmarshal(raw, &env) == nil {
				var p struct {
					Blob string `json:"blob"`
				}
				if json.Unmarshal(env.Payload, &p) == nil {
					gotNote <- len(p.Blob)
				}
			}
		},
	})
	defer cli.Close()

	if err := cli.Call(ctx, "test.sub", nil, nil); err != nil {
		t.Fatalf("sub: %v", err)
	}
	var emptyOut json.RawMessage
	if err := cli.Call(ctx, "test.empty_raw", nil, &emptyOut); err != nil || string(emptyOut) != "null" {
		t.Fatalf("empty json.RawMessage result = (%q, %v), want (\"null\", nil)", string(emptyOut), err)
	}

	blob := strings.Repeat("Z", 160<<10)
	var out struct {
		Len  int    `json:"len"`
		Blob string `json:"blob"`
	}
	if err := cli.Call(ctx, "test.big", map[string]string{"blob": blob}, &out); err != nil {
		t.Fatalf("big Call: %v", err)
	}
	if out.Len != len(blob) || out.Blob != blob {
		t.Fatalf("big Call roundtrip mismatch: got len=%d/%d want %d", out.Len, len(out.Blob), len(blob))
	}

	if _, err := srv.PublishEvent("big", "payload", map[string]string{"blob": blob}); err != nil {
		t.Fatalf("PublishEvent big: %v", err)
	}
	select {
	case n := <-gotNote:
		if n != len(blob) {
			t.Fatalf("big notification len = %d, want %d", n, len(blob))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for large notification")
	}

	_ = cli.Close()
	<-done
}

func TestBinaryFrameAndJSONInterleavedOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	srvSide, cliSide := newInMemoryStreamPair()
	srv := NewServer(ServerConfig{ServerName: "bin-test"})
	var srvConn *Conn
	srv.Register("test.bind", func(ctx context.Context, _ json.RawMessage) (any, error) {
		c, ok := ConnFromContext(ctx)
		if !ok {
			return nil, ErrNoConnInContext
		}
		srvConn = c
		return map[string]bool{"ok": true}, nil
	})
	done := make(chan error, 1)
	go func() { done <- srv.ServeConn(ctx, srvSide) }()

	var mu sync.Mutex
	var events []string
	var binPayloads [][]byte
	allDone := make(chan struct{})
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		if len(events) == 4 {
			close(allDone)
		}
		mu.Unlock()
	}

	cli := NewClient(cliSide, ClientConfig{
		OnNotification: func(method string, _ json.RawMessage) {
			record("json:" + method)
		},
		OnBinaryFrame: func(body []byte) {
			mu.Lock()
			binPayloads = append(binPayloads, append([]byte(nil), body...))
			mu.Unlock()
			record("bin")
		},
	})
	defer cli.Close()

	if err := cli.Call(ctx, "test.bind", nil, nil); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := srv.NotifyConn(srvConn, "n1", map[string]int{"i": 1}); err != nil {
		t.Fatalf("n1: %v", err)
	}
	bigBin := bytes.Repeat([]byte{0xAB, 0x00, '\n', 0xCD}, 16<<10)
	rawBin := make([]byte, BinaryFrameHeaderSize+len(bigBin))
	WriteBinaryFrameHeader(rawBin[:BinaryFrameHeaderSize], len(bigBin))
	copy(rawBin[BinaryFrameHeaderSize:], bigBin)
	if err := srv.NotifyConnRaw(srvConn, rawBin); err != nil {
		t.Fatalf("NotifyConnRaw: %v", err)
	}
	if err := srv.NotifyConn(srvConn, "n2", map[string]int{"i": 2}); err != nil {
		t.Fatalf("n2: %v", err)
	}
	smallBin := []byte{0x01, 0x02, 0x03}
	rawSmall := make([]byte, BinaryFrameHeaderSize+len(smallBin))
	WriteBinaryFrameHeader(rawSmall[:BinaryFrameHeaderSize], len(smallBin))
	copy(rawSmall[BinaryFrameHeaderSize:], smallBin)
	if err := srv.NotifyConnRaw(srvConn, rawSmall); err != nil {
		t.Fatalf("NotifyConnRaw small: %v", err)
	}

	select {
	case <-allDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for interleaved frames; got %v", events)
	}
	want := []string{"json:n1", "bin", "json:n2", "bin"}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("order mismatch at %d: got %v, want %v", i, events, want)
		}
	}
	if len(binPayloads) != 2 || !bytes.Equal(binPayloads[0], bigBin) || !bytes.Equal(binPayloads[1], smallBin) {
		t.Fatalf("binary payloads corrupted: lens=%d,%d", len(binPayloads[0]), len(binPayloads[1]))
	}
	if err := cli.Call(ctx, rpcv1.MethodPing, nil, nil); err != nil {
		t.Fatalf("ping after binary frames: %v", err)
	}
	_ = cli.Close()
	<-done
}

func TestServeSurvivesRapidClientDisconnectBeforeAccept(t *testing.T) {
	ep, err := DefaultEndpoint(t.TempDir())
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	ln, err := Listen(ep)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	srv := NewServer(ServerConfig{ServerName: "rapid-disconnect"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		if err := <-serveErr; err != nil {
			t.Errorf("Serve exited with error: %v", err)
		}
	})

	for i := 0; i < 25; i++ {
		c, derr := Dial(ctx, ep, ClientConfig{})
		if derr != nil {
			t.Fatalf("probe dial %d: %v", i, derr)
		}
		_ = c.Close()
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				c, derr := Dial(ctx, ep, ClientConfig{})
				if derr != nil {
					errCh <- derr
					return
				}
				_ = c.Close()
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for derr := range errCh {
		t.Fatalf("concurrent rapid disconnect dial failed: %v", derr)
	}

	cli, err := Dial(ctx, ep, ClientConfig{})
	if err != nil {
		t.Fatalf("final dial after rapid disconnects: %v", err)
	}
	defer cli.Close()
	if err := cli.Call(ctx, rpcv1.MethodPing, nil, nil); err != nil {
		t.Fatalf("final ping failed: %v", err)
	}
}
