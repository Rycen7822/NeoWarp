package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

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
