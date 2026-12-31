package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type daemonFactoryFakeAdapter struct {
	mu      sync.Mutex
	onEvent func(adapters.SessionEvent)
	closed  atomic.Int32
}

func (a *daemonFactoryFakeAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "fake", Provider: "fake", ProtocolTier: rpcv1.ProtocolTierOfficialRPC}
}

func (a *daemonFactoryFakeAdapter) ProbeModels(context.Context, catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *daemonFactoryFakeAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.onEvent = cfg.OnEvent
	a.mu.Unlock()
	return &daemonFactoryFakeSession{parent: a, id: cfg.SessionID}, nil
}

type daemonFactoryFakeSession struct {
	parent *daemonFactoryFakeAdapter
	id     string
}

func (s *daemonFactoryFakeSession) SessionID() string { return s.id }

func (s *daemonFactoryFakeSession) Send(_ context.Context, req adapters.PromptRequest) error {
	s.parent.mu.Lock()
	cb := s.parent.onEvent
	s.parent.mu.Unlock()
	if cb != nil {
		cb(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "ok:" + req.Text})
		cb(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, StopReason: "end_turn"})
	}
	return nil
}

func (s *daemonFactoryFakeSession) Interrupt(context.Context) error { return nil }

func (s *daemonFactoryFakeSession) SetModel(context.Context, string, string) error { return nil }

func (s *daemonFactoryFakeSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}

func (s *daemonFactoryFakeSession) Close(context.Context) error {
	s.parent.closed.Add(1)
	return nil
}

func TestFactoryDaemonLazyMountProxyEventFanOutL3GuardAndDrain(t *testing.T) {
	if os.Getenv("NEOWARP_DAEMON_MOCK_FACTORY") == "1" {
		runDaemonMockFactoryPlugin()
		return
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	fakeAdapter := &daemonFactoryFakeAdapter{}

	dDisabled, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir}, nil, nil, daemonOptions{
		AdapterFactory: func(string) (adapters.Adapter, error) { return fakeAdapter, nil },
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions disabled: %v", err)
	}
	if dDisabled.currentFactoryRuntime() != nil {
		t.Fatal("factory runtime must remain nil when disabled and uninstalled")
	}
	rawSt, err := dDisabled.handleFactoryStatus(ctx, nil)
	if err != nil {
		t.Fatalf("factory.status disabled: %v", err)
	}
	stDisabled := rawSt.(rpcv1.FactoryStatusResult)
	if stDisabled.Installed || stDisabled.Enabled || stDisabled.Running {
		t.Fatalf("unexpected disabled status: %+v", stDisabled)
	}
	if _, err := dDisabled.makeFactoryProxyHandler(rpcv1.MethodFactoryList)(ctx, nil); err == nil {
		t.Fatal("expected disabled factory proxy call to fail")
	}
	dDisabled.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	drainMarker := filepath.Join(dataDir, "factory-drain.marker")
	factoryD := factoryhost.PluginDir(dataDir)
	if err := os.MkdirAll(factoryD, 0o755); err != nil {
		t.Fatalf("mkdir factory.d: %v", err)
	}
	manifest := factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		DisplayName:     "Mock Factory",
		Command:         exe,
		Args:            []string{"-test.run=^TestFactoryDaemonLazyMountProxyEventFanOutL3GuardAndDrain$"},
		Env: map[string]string{
			"NEOWARP_DAEMON_MOCK_FACTORY": "1",
			"NEOWARP_DRAIN_MARKER":        drainMarker,
		},
		Capabilities: factoryv1.Capabilities{Blueprints: true, ControlPlane: true, Approvals: true},
	}
	rawManifest, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(factoryD, "factory.json"), rawManifest, 0o600); err != nil {
		t.Fatalf("write factory.json: %v", err)
	}

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir}, nil, nil, daemonOptions{
		AdapterFactory: func(string) (adapters.Adapter, error) { return fakeAdapter, nil },
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions with manifest: %v", err)
	}
	t.Cleanup(d.Close)
	if d.currentFactoryRuntime() != nil {
		t.Fatal("factory runtime must stay lazy/unstarted while FactoryPlugin.Enabled is false")
	}

	ep, err := ipc.NamedEndpoint(dataDir, "factory-rpc-test")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("ipc.Listen: %v", err)
	}
	serveCtx, serveCancel := context.WithCancel(ctx)
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = d.server.Serve(serveCtx, ln)
	}()
	defer func() {
		serveCancel()
		_ = ln.Close()
		<-serveDone
	}()

	evCh := make(chan ipc.EventEnvelope, 8)
	cli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{
		OnNotification: func(method string, params json.RawMessage) {
			if method != rpcv1.MethodEventNotify {
				return
			}
			var env ipc.EventEnvelope
			if json.Unmarshal(params, &env) == nil && env.Topic == "factory" {
				evCh <- env
			}
		},
	})
	if err != nil {
		t.Fatalf("ipc.Dial: %v", err)
	}
	defer cli.Close()
	if _, err := cli.Hello(ctx, "test-client", "1.0"); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topics": []string{"factory"}}, nil); err != nil {
		t.Fatalf("event.subscribe factory: %v", err)
	}

	enabled := true
	preset := factoryv1.SafetyStrict
	var cfgRes rpcv1.FactoryConfigureResult
	if err := cli.Call(ctx, rpcv1.MethodFactoryConfigure, rpcv1.FactoryConfigureParams{
		Enabled:      &enabled,
		SafetyPreset: &preset,
	}, &cfgRes); err != nil {
		t.Fatalf("factory.configure enable: %v", err)
	}
	if !cfgRes.OK || !cfgRes.Status.Running || cfgRes.Status.EffectiveSafetyPreset != factoryv1.SafetyStrict {
		t.Fatalf("unexpected configure result: %+v", cfgRes)
	}

	fs, _ := config.NewFileStore(dataDir)
	saved, err := fs.Load(ctx)
	if err != nil || !saved.FactoryPlugin.Enabled || saved.EffectiveFactoryPlugin().SafetyPreset != config.FactorySafetyStrict {
		t.Fatalf("settings.json did not persist FactoryPlugin: %+v err=%v", saved.FactoryPlugin, err)
	}

	select {
	case ev := <-evCh:
		if ev.Type != rpcv1.MethodFactoryEvent {
			t.Fatalf("unexpected event type %q", ev.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for factory.event fan-out")
	}

	var botL3Out json.RawMessage
	err = cli.Call(ctx, rpcv1.MethodFactoryApprovalDecide, factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-l3",
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL3,
		CallerKind: factoryv1.CallerBot,
		Actor:      "bot:1",
	}, &botL3Out)
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != 403 {
		t.Fatalf("expected 403 RPC error for bot on L3 approval, got %v", err)
	}

	var runRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodFactoryRunStart, map[string]any{
		"workspace_dir": dataDir,
		"prompt":        "ping-agent",
	}, &runRes); err != nil {
		t.Fatalf("factory.run.start reverse-RPC roundtrip failed: %v", err)
	}
	if runRes["accepted"] != true || runRes["agent_event"] != "ok:ping-agent" {
		t.Fatalf("unexpected run.start reverse-RPC result: %+v", runRes)
	}

	var drainRep rpcv1.DaemonDrainResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{TimeoutMs: 2000}, &drainRep); err != nil {
		t.Fatalf("daemon.drain: %v", err)
	}
	if !drainRep.DrainedCleanly {
		t.Fatalf("expected clean drain, got %+v", drainRep)
	}
	markerBytes, err := os.ReadFile(drainMarker)
	if err != nil || string(markerBytes) != "sxs_drain" {
		t.Fatalf("expected factory plugin sxs_drain shutdown marker, got %q err=%v", string(markerBytes), err)
	}
	if fakeAdapter.closed.Load() != 0 {
		t.Fatalf("daemon.drain must detach without killing live agent sessions, closed=%d", fakeAdapter.closed.Load())
	}
}

func runDaemonMockFactoryPlugin() {
	evMu := sync.Mutex{}
	agentEvents := make(chan factoryv1.HostAgentEventNotification, 8)
	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(os.Stdin, os.Stdout, nil, jsonlrpc.Config{
		OnNotification: func(method string, params json.RawMessage) {
			if method == factoryv1.NotificationHostAgentEvent {
				var ev factoryv1.HostAgentEventNotification
				if json.Unmarshal(params, &ev) == nil {
					evMu.Lock()
					select {
					case agentEvents <- ev:
					default:
					}
					evMu.Unlock()
				}
			}
		},
		OnRequest: func(ctx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case factoryv1.MethodFactoryInitialize:
				return factoryv1.InitializeResult{
					ProtocolVersion: factoryv1.ProtocolVersion,
					PluginID:        "factory",
					PluginVersion:   "mock-p1",
					BootEpoch:       1,
				}, nil
			case factoryv1.MethodFactoryConfigure:
				var p factoryv1.ConfigureParams
				_ = json.Unmarshal(params, &p)
				_ = peer.Notify(factoryv1.NotificationFactoryEvent, factoryv1.FactoryEventNotification{
					Seq:     1,
					Kind:    factoryv1.EventPluginStatus,
					State:   factoryv1.StateConnected,
					Summary: "configured",
				})
				return factoryv1.ConfigureResult{
					OK:                    true,
					State:                 factoryv1.StateConnected,
					EffectiveSafetyPreset: factoryv1.TightenSafetyPreset(p.SafetyPreset),
				}, nil
			case factoryv1.MethodFactoryRunStart:
				var req struct {
					WorkspaceDir string `json:"workspace_dir"`
					Prompt       string `json:"prompt"`
				}
				_ = json.Unmarshal(params, &req)
				var openRes factoryv1.HostAgentOpenResult
				if err := peer.Call(ctx, factoryv1.MethodHostAgentOpenOrReattach, factoryv1.HostAgentOpenParams{
					SessionID:    "stage-sess-1",
					WorkspaceDir: req.WorkspaceDir,
				}, &openRes); err != nil {
					return nil, &jsonlrpc.RPCError{Code: -32000, Message: err.Error()}
				}
				var turnRes factoryv1.HostAgentSendTurnResult
				if err := peer.Call(ctx, factoryv1.MethodHostAgentSendTurn, factoryv1.HostAgentSendTurnParams{
					SessionID: openRes.SessionID,
					Prompt:    req.Prompt,
				}, &turnRes); err != nil {
					return nil, &jsonlrpc.RPCError{Code: -32000, Message: err.Error()}
				}
				var firstText string
				select {
				case ev := <-agentEvents:
					firstText = ev.Text
				case <-time.After(2 * time.Second):
				}
				return map[string]any{
					"accepted":    turnRes.Accepted,
					"session_id":  openRes.SessionID,
					"agent_event": firstText,
				}, nil
			case factoryv1.MethodFactoryShutdown:
				var p factoryv1.ShutdownParams
				_ = json.Unmarshal(params, &p)
				if marker := os.Getenv("NEOWARP_DRAIN_MARKER"); marker != "" {
					_ = os.WriteFile(marker, []byte(p.Reason), 0o600)
				}
				go func() {
					time.Sleep(10 * time.Millisecond)
					_ = peer.Close()
				}()
				return factoryv1.ShutdownResult{OK: true, Drained: true}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeMethodNotFound, Message: method}
			}
		},
	})
	peer.Start()
	<-peer.Done()
	os.Exit(0)
}
