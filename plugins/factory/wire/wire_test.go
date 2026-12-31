package wire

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
)

func newPipePair() (*io.PipeReader, *io.PipeWriter, *io.PipeReader, *io.PipeWriter) {
	a2bR, a2bW := io.Pipe()
	b2aR, b2aW := io.Pipe()
	return a2bR, a2bW, b2aR, b2aW
}

func TestPeerBidirectionalCallAndConcurrency(t *testing.T) {
	h2pR, h2pW, p2hR, p2hW := newPipePair()
	defer h2pR.Close()
	defer h2pW.Close()
	defer p2hR.Close()
	defer p2hW.Close()

	bothEntered := make(chan struct{})
	var entered atomic.Int32

	var pluginPeer *Peer
	pluginPeer = NewPeer(h2pR, p2hW, func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
		switch method {
		case MethodFactoryInitialize:
			var in InitializeParams
			if err := json.Unmarshal(params, &in); err != nil {
				return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
			}
			return InitializeResult{
				ProtocolVersion: ProtocolVersion,
				PluginID:        "factory",
				PluginVersion:   "0.1.0",
				Capabilities:    Capabilities{ControlPlane: true, Approvals: true, Backup: true},
				BootEpoch:       7,
			}, nil
		case "barrier":
			if entered.Add(1) == 2 {
				close(bothEntered)
			}
			select {
			case <-bothEntered:
			case <-ctx.Done():
				return nil, &RPCError{Code: ErrCodeInternal, Message: ctx.Err().Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "reverse":
			var hostRes HostAgentStatusResult
			err := pluginPeer.Call(ctx, MethodHostAgentStatus, HostAgentStatusParams{SessionID: "s-1"}, &hostRes)
			if err != nil {
				return nil, &RPCError{Code: ErrCodeInternal, Message: err.Error()}
			}
			return hostRes, nil
		case "nil_result":
			return nil, nil
		default:
			return nil, &RPCError{Code: ErrCodeMethodNotFound, Message: "unknown: " + method}
		}
	})

	hostPeer := NewPeer(p2hR, h2pW, func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
		if method == MethodHostAgentStatus {
			var in HostAgentStatusParams
			_ = json.Unmarshal(params, &in)
			return HostAgentStatusResult{SessionID: in.SessionID, Alive: true, State: "running", LastSeq: 42}, nil
		}
		return nil, &RPCError{Code: ErrCodeMethodNotFound, Message: "unknown"}
	})

	var runWG sync.WaitGroup
	runWG.Add(2)
	go func() {
		defer runWG.Done()
		_ = pluginPeer.Run()
	}()
	go func() {
		defer runWG.Done()
		_ = hostPeer.Run()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var initRes InitializeResult
	err := hostPeer.Call(ctx, MethodFactoryInitialize, InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Client:          "neowarpd",
		DataDir:         "/tmp/neowarp",
	}, &initRes)
	if err != nil {
		t.Fatalf("initialize call failed: %v", err)
	}
	if initRes.ProtocolVersion != ProtocolVersion || initRes.PluginID != "factory" || initRes.BootEpoch != 7 {
		t.Fatalf("unexpected initialize result: %+v", initRes)
	}

	var barrierWG sync.WaitGroup
	barrierErrs := make([]error, 2)
	for i := 0; i < 2; i++ {
		barrierWG.Add(1)
		go func(idx int) {
			defer barrierWG.Done()
			var out map[string]bool
			barrierErrs[idx] = hostPeer.Call(ctx, "barrier", nil, &out)
		}(i)
	}
	barrierWG.Wait()
	for i, berr := range barrierErrs {
		if berr != nil {
			t.Fatalf("concurrent barrier[%d] failed: %v", i, berr)
		}
	}

	var revOut HostAgentStatusResult
	if err := hostPeer.Call(ctx, "reverse", nil, &revOut); err != nil {
		t.Fatalf("reverse RPC failed: %v", err)
	}
	if !revOut.Alive || revOut.SessionID != "s-1" || revOut.LastSeq != 42 {
		t.Fatalf("unexpected reverse response: %+v", revOut)
	}

	var nilOut map[string]any
	if err := hostPeer.Call(ctx, "nil_result", nil, &nilOut); err != nil {
		t.Fatalf("nil_result call failed: %v", err)
	}

	err = hostPeer.Call(ctx, "no_such_method", nil, nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeMethodNotFound {
		t.Fatalf("expected ErrCodeMethodNotFound, got %v", err)
	}

	_ = h2pW.Close()
	_ = p2hW.Close()
	runWG.Wait()
	if err := pluginPeer.Err(); err != nil {
		t.Fatalf("plugin peer err on clean EOF: %v", err)
	}
	if err := hostPeer.Err(); err != nil {
		t.Fatalf("host peer err on clean EOF: %v", err)
	}
}

func TestPeerNotificationsAndStringIDs(t *testing.T) {
	h2pR, h2pW, p2hR, p2hW := newPipePair()
	defer h2pR.Close()
	defer h2pW.Close()
	defer p2hR.Close()
	defer p2hW.Close()

	notifDone := make(chan string, 2)
	var pluginPeer *Peer
	pluginPeer = NewPeer(h2pR, p2hW, func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
		return map[string]string{"method": method}, nil
	}, PeerOptions{
		OnNotification: func(ctx context.Context, method string, params json.RawMessage) {
			var ev HostAgentEventNotification
			if err := json.Unmarshal(params, &ev); err != nil {
				return
			}
			var res HostAgentStatusResult
			if err := pluginPeer.Call(ctx, MethodHostAgentStatus, HostAgentStatusParams{SessionID: ev.SessionID}, &res); err == nil {
				notifDone <- res.SessionID
			}
		},
	})

	hostPeer := NewPeer(p2hR, h2pW, func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
		var in HostAgentStatusParams
		_ = json.Unmarshal(params, &in)
		return HostAgentStatusResult{SessionID: in.SessionID, Alive: true}, nil
	})

	go func() { _ = pluginPeer.Run() }()
	go func() { _ = hostPeer.Run() }()

	if err := hostPeer.Notify(NotificationHostAgentEvent, HostAgentEventNotification{
		SessionID: "sess-9",
		Seq:       3,
		Kind:      "delta",
		Text:      "ok",
	}); err != nil {
		t.Fatalf("notify failed: %v", err)
	}
	select {
	case got := <-notifDone:
		if got != "sess-9" {
			t.Fatalf("unexpected notification ack: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for notification dispatch")
	}

	rawReq := `{"jsonrpc":"2.0","id":"req-str-1","method":"str.test","params":{}}` + "\n"
	var outBuf bytes.Buffer
	strPeer := NewPeer(strings.NewReader(rawReq), &outBuf, func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
		time.Sleep(15 * time.Millisecond)
		if err := ctx.Err(); err != nil {
			return nil, &RPCError{Code: ErrCodeInternal, Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	})
	if err := strPeer.Run(); err != nil {
		t.Fatalf("strPeer Run failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), `"id":"req-str-1"`) || !strings.Contains(outBuf.String(), `"ok":true`) {
		t.Fatalf("expected string id and clean EOF handler completion, got: %s", outBuf.String())
	}

	_ = h2pW.Close()
	_ = p2hW.Close()
	<-pluginPeer.Done()
	<-hostPeer.Done()
}

func TestPeerOversizeLineAndGracefulShutdown(t *testing.T) {
	if DefaultMaxLineBytes != 16<<20 {
		t.Fatalf("DefaultMaxLineBytes = %d, want %d", DefaultMaxLineBytes, 16<<20)
	}

	oversizePayload := `{"jsonrpc":"2.0","id":1,"method":"big","params":"` + strings.Repeat("a", 2048) + `"}` + "\n"
	malformedLine := "{not valid json}\n"
	validLine := `{"jsonrpc":"2.0","id":2,"method":"ok","params":{}}` + "\n"

	var oversizeSeen atomic.Int32
	var outBuf bytes.Buffer
	p := NewPeer(
		strings.NewReader(oversizePayload+malformedLine+validLine),
		&outBuf,
		func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
			return map[string]string{"handled": method}, nil
		},
		PeerOptions{
			MaxLineBytes: 512,
			OnOversizeLine: func(totalBytes int) {
				if totalBytes > 512 {
					oversizeSeen.Add(1)
				}
			},
		},
	)
	if err := p.Run(); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if oversizeSeen.Load() != 1 {
		t.Fatalf("oversize callback count = %d, want 1", oversizeSeen.Load())
	}
	if !strings.Contains(outBuf.String(), `"handled":"ok"`) {
		t.Fatalf("expected valid line after oversize/malformed to succeed, got: %s", outBuf.String())
	}

	h2pR, h2pW, p2hR, p2hW := newPipePair()
	defer h2pR.Close()
	defer h2pW.Close()
	defer p2hR.Close()
	defer p2hW.Close()

	shutCh := make(chan struct{})
	srv := NewPeer(h2pR, p2hW, func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
		if method == MethodFactoryShutdown {
			close(shutCh)
			time.Sleep(20 * time.Millisecond)
			return ShutdownResult{OK: true, Drained: true}, nil
		}
		return nil, &RPCError{Code: ErrCodeMethodNotFound, Message: "unknown"}
	})
	cli := NewPeer(p2hR, h2pW, nil)
	go func() { _ = srv.Run() }()
	go func() { _ = cli.Run() }()

	doneWait := make(chan struct{})
	go func() {
		<-shutCh
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		srv.WaitRequests(waitCtx)
		cancel()
		_ = srv.Close()
		close(doneWait)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var shutRes ShutdownResult
	if err := cli.Call(ctx, MethodFactoryShutdown, ShutdownParams{Reason: "sxs_drain", TimeoutMs: 1000}, &shutRes); err != nil {
		t.Fatalf("shutdown call failed: %v", err)
	}
	if !shutRes.OK || !shutRes.Drained {
		t.Fatalf("unexpected shutdown result: %+v", shutRes)
	}
	<-doneWait
	_ = h2pW.Close()
	_ = p2hW.Close()
	<-srv.Done()
	<-cli.Done()

	if err := srv.Call(ctx, "after.close", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed after Close, got %v", err)
	}
}

func TestPeerOrderedNotificationsBeforeResponse(t *testing.T) {
	h2pR, h2pW, p2hR, p2hW := newPipePair()
	defer h2pR.Close()
	defer h2pW.Close()
	defer p2hR.Close()
	defer p2hW.Close()

	var srv *Peer
	srv = NewPeer(h2pR, p2hW, func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
		_ = srv.Notify("stream.ev", map[string]int{"seq": 1})
		return map[string]bool{"done": true}, nil
	})
	var seen atomic.Int32
	cli := NewPeer(p2hR, h2pW, nil, PeerOptions{
		OrderedNotifications: true,
		OnNotification: func(_ context.Context, method string, _ json.RawMessage) {
			if method == "stream.ev" {
				seen.Add(1)
			}
		},
	})
	go func() { _ = srv.Run() }()
	go func() { _ = cli.Run() }()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var res map[string]bool
	if err := cli.Call(ctx, "run", nil, &res); err != nil {
		t.Fatalf("Call failed: %v", err)
	}
	if seen.Load() != 1 || !res["done"] {
		t.Fatalf("expected ordered notification before response: seen=%d res=%+v", seen.Load(), res)
	}
	_ = h2pW.Close()
	_ = p2hW.Close()
	<-srv.Done()
	<-cli.Done()
}

func TestPeerNotificationsStrictFIFO(t *testing.T) {
	var raw bytes.Buffer
	for i := 1; i <= 100; i++ {
		b, _ := json.Marshal(rpcNotifyFrame{
			JSONRPC: "2.0",
			Method:  NotificationHostAgentEvent,
			Params:  HostAgentEventNotification{SessionID: "s1", Seq: int64(i), Kind: "delta"},
		})
		raw.Write(b)
		raw.WriteByte('\n')
	}

	var got []int64
	var outBuf bytes.Buffer
	p := NewPeer(&raw, &outBuf, nil, PeerOptions{
		OnNotification: func(_ context.Context, _ string, params json.RawMessage) {
			var ev HostAgentEventNotification
			if err := json.Unmarshal(params, &ev); err == nil {
				got = append(got, ev.Seq)
			}
		},
	})
	if err := p.Run(); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(got) != 100 {
		t.Fatalf("received %d notifications, want 100", len(got))
	}
	for i, seq := range got {
		if seq != int64(i+1) {
			t.Fatalf("out-of-order notification at %d: got seq=%d, want %d", i, seq, i+1)
		}
	}
}

func TestTightenSafetyPresetAndWireJSONRoundTrip(t *testing.T) {
	if got := TightenSafetyPreset(); got != SafetyBalanced {
		t.Fatalf("empty TightenSafetyPreset = %q, want %q", got, SafetyBalanced)
	}
	if got := TightenSafetyPreset(SafetyPermissive, SafetyBalanced); got != SafetyBalanced {
		t.Fatalf("permissive+balanced = %q, want balanced", got)
	}
	if got := TightenSafetyPreset(SafetyPermissive, SafetyStrict); got != SafetyStrict {
		t.Fatalf("permissive+strict = %q, want strict", got)
	}
	if got := TightenSafetyPreset("unknown_tier"); got != SafetyStrict {
		t.Fatalf("unknown preset = %q, want strict", got)
	}

	cfg := ConfigureParams{
		Enabled:                      true,
		DataDir:                      "/data",
		SafetyPreset:                 SafetyBalanced,
		FactorySafetyOverrides:       map[string]SafetyPreset{"f1": SafetyStrict},
		AllowWorkerApprovals:         true,
		AllowFeishuL3Approval:        false,
		StrictDurability:             true,
		LitestreamMode:               false,
		DefaultMaxConcurrent:         4,
		DefaultMonthlyWeightedTokens: 100000,
		DefaultMonthlyTurns:          50,
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal ConfigureParams: %v", err)
	}
	var decoded ConfigureParams
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal ConfigureParams: %v", err)
	}
	if decoded.DefaultMonthlyWeightedTokens != 100000 || decoded.FactorySafetyOverrides["f1"] != SafetyStrict {
		t.Fatalf("decoded ConfigureParams mismatch: %+v", decoded)
	}
}
