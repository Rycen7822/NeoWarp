package factoryhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type mockFactoryPlugin struct {
	mu            sync.Mutex
	initCount     int
	configCount   int
	shutdownCount int
	lastShutdown  factoryv1.ShutdownParams
	approvalCalls int
	lastApproval  factoryv1.ApprovalDecideParams
	checkoutCalls int
	peer          *jsonlrpc.Peer
	exitNow       func()
}

func newMockLauncher(st *mockFactoryPlugin) TransportLauncher {
	return func(manifest factoryv1.Manifest) (*PluginTransport, error) {
		hostR, pluginW := io.Pipe()
		pluginR, hostW := io.Pipe()

		var peer *jsonlrpc.Peer
		peer = jsonlrpc.NewPeerPaused(pluginR, pluginW, jsonlrpc.StreamCloser(pluginR, pluginW), jsonlrpc.Config{
			OnRequest: func(ctx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case factoryv1.MethodFactoryInitialize:
					st.mu.Lock()
					st.initCount++
					epoch := int64(st.initCount)
					st.mu.Unlock()
					return factoryv1.InitializeResult{
						ProtocolVersion: factoryv1.ProtocolVersion,
						PluginID:        manifest.ID,
						PluginVersion:   "0.1.0-mock",
						Capabilities:    manifest.Capabilities,
						BootEpoch:       epoch,
					}, nil
				case factoryv1.MethodFactoryConfigure:
					var p factoryv1.ConfigureParams
					if err := json.Unmarshal(params, &p); err != nil {
						return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeInvalidParams, Message: err.Error()}
					}
					st.mu.Lock()
					st.configCount++
					st.mu.Unlock()
					preset := factoryv1.TightenSafetyPreset(p.SafetyPreset)
					_ = peer.Notify(factoryv1.NotificationFactoryEvent, factoryv1.FactoryEventNotification{
						Seq:     1,
						Kind:    factoryv1.EventPluginStatus,
						State:   factoryv1.StateConnected,
						Summary: "mock ready",
					})
					return factoryv1.ConfigureResult{
						OK:                    true,
						State:                 factoryv1.StateConnected,
						EffectiveSafetyPreset: preset,
					}, nil
				case factoryv1.MethodFactoryIssueCheckout:
					var p factoryv1.IssueCheckoutParams
					if err := json.Unmarshal(params, &p); err != nil {
						return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeInvalidParams, Message: err.Error()}
					}
					st.mu.Lock()
					st.checkoutCalls++
					st.mu.Unlock()
					return factoryv1.IssueCheckoutResult{
						CheckedOut:    true,
						IssueID:       p.IssueID,
						HolderAgentID: p.AgentID,
						HolderRunID:   p.RunID,
						Status:        "in_progress",
					}, nil
				case factoryv1.MethodFactoryApprovalDecide:
					var p factoryv1.ApprovalDecideParams
					if err := json.Unmarshal(params, &p); err != nil {
						return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeInvalidParams, Message: err.Error()}
					}
					st.mu.Lock()
					st.approvalCalls++
					st.lastApproval = p
					st.mu.Unlock()
					return factoryv1.ApprovalDecideResult{
						OK:         true,
						ApprovalID: p.ApprovalID,
						Status:     "approved",
					}, nil
				case factoryv1.MethodFactoryShutdown:
					var p factoryv1.ShutdownParams
					_ = json.Unmarshal(params, &p)
					st.mu.Lock()
					st.shutdownCount++
					st.lastShutdown = p
					st.mu.Unlock()
					go func() {
						time.Sleep(5 * time.Millisecond)
						_ = peer.Close()
					}()
					return factoryv1.ShutdownResult{OK: true, Drained: true}, nil
				default:
					return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeMethodNotFound, Message: "unknown: " + method}
				}
			},
		})
		peer.Start()

		st.mu.Lock()
		st.peer = peer
		st.exitNow = func() {
			_ = peer.Close()
			_ = pluginW.Close()
			_ = pluginR.Close()
		}
		st.mu.Unlock()

		return &PluginTransport{
			Reader: hostR,
			Writer: hostW,
			Close: func(_ time.Duration) error {
				_ = hostW.Close()
				_ = hostR.Close()
				_ = peer.Close()
				<-peer.Done()
				return nil
			},
		}, nil
	}
}

func TestManifestValidationAndDiscoverySecurity(t *testing.T) {
	dataDir := t.TempDir()
	factoryD := PluginDir(dataDir)
	binDir := filepath.Join(dataDir, "plugins", "factory")
	if err := os.MkdirAll(factoryD, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(binDir, "neowarp-plugin-factory.exe")
	if err := os.WriteFile(fakeBin, []byte("bin"), 0o700); err != nil {
		t.Fatal(err)
	}

	validJSON := `{
		"protocol_version": 1,
		"id": "factory",
		"display_name": "Software Factory",
		"command": "./factory/neowarp-plugin-factory.exe",
		"args": ["serve"],
		"bot_mcp": {"name": "neowarp-factory", "args": ["mcp"]},
		"skill_dir": "./factory/skills"
	}`
	if err := os.WriteFile(filepath.Join(factoryD, "factory.json"), []byte(validJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	manifests, err := DiscoverManifests(dataDir)
	if err != nil {
		t.Fatalf("DiscoverManifests valid: %v", err)
	}
	if len(manifests) != 1 || manifests[0].ID != "factory" {
		t.Fatalf("unexpected manifests: %+v", manifests)
	}
	resolved, err := ResolveCommandPath(manifests[0])
	if err != nil {
		t.Fatalf("ResolveCommandPath: %v", err)
	}
	if resolved != fakeBin {
		t.Fatalf("resolved = %q, want %q", resolved, fakeBin)
	}

	badManifests := []factoryv1.Manifest{
		{ProtocolVersion: 2, ID: "factory", Command: "bin"},
		{ProtocolVersion: 1, ID: "../bad", Command: "bin"},
		{ProtocolVersion: 1, ID: "factory", Command: "../escape/bin"},
		{ProtocolVersion: 1, ID: "factory", Command: "bin\x00evil"},
		{ProtocolVersion: 1, ID: "factory", Command: "bin", Args: []string{"ok", "bad\x00arg"}},
		{ProtocolVersion: 1, ID: "factory", Command: "bin", Env: map[string]string{"A=B": "1"}},
		{ProtocolVersion: 1, ID: "factory", Command: "bin", Env: map[string]string{"A": "x\x00y"}},
		{ProtocolVersion: 1, ID: "factory", Command: "bin", SkillDir: "../outside"},
		{ProtocolVersion: 1, ID: "factory", Command: "bin", BotMCP: &factoryv1.BotMCPSpec{Name: "m", Transport: "http"}},
	}
	for i, bm := range badManifests {
		if err := ValidateManifest(bm); err == nil {
			t.Fatalf("badManifests[%d] unexpectedly passed validation: %+v", i, bm)
		}
	}

	outsideFile := filepath.Join(t.TempDir(), "evil.json")
	if err := os.WriteFile(outsideFile, []byte(validJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkManifest := filepath.Join(factoryD, "symlink.json")
	if err := os.Symlink(outsideFile, symlinkManifest); err == nil {
		got, derr := DiscoverManifests(dataDir)
		if derr == nil || !errors.Is(derr, ErrInvalidManifest) {
			t.Fatalf("expected symlink rejection ErrInvalidManifest, got manifests=%d err=%v", len(got), derr)
		}
		if len(got) != 1 || got[0].ID != "factory" {
			t.Fatalf("valid manifest should still load while symlink rejected: %+v", got)
		}
		_ = os.Remove(symlinkManifest)
	} else if runtime.GOOS != "windows" {
		t.Fatalf("os.Symlink failed: %v", err)
	}
}

func TestHostLifecycleReverseRPCBackoffAndDrain(t *testing.T) {
	st := &mockFactoryPlugin{}
	var events atomic.Int32
	var secretCalls atomic.Int32
	var customCalls atomic.Int32

	h := NewHost(HostOptions{
		DataDir:         t.TempDir(),
		BaseBackoff:     15 * time.Millisecond,
		MaxBackoff:      60 * time.Millisecond,
		ShutdownTimeout: 500 * time.Millisecond,
		Launcher:        newMockLauncher(st),
		Handlers: ReverseHandlers{
			OnEvent: func(_ string, _ factoryv1.FactoryEventNotification) {
				events.Add(1)
			},
			OnSecretLookup: func(_ context.Context, _ string, p factoryv1.HostSecretLookupParams) (factoryv1.HostSecretLookupResult, error) {
				secretCalls.Add(1)
				return factoryv1.HostSecretLookupResult{Found: true, Value: "sec:" + p.Key}, nil
			},
		},
	})
	h.RegisterReverseHandler("host.custom.ping", func(_ context.Context, _ string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
		customCalls.Add(1)
		return map[string]bool{"pong": true}, nil
	})

	if err := h.RegisterManifest(factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		Command:         "mock-factory",
		Capabilities:    factoryv1.Capabilities{ControlPlane: true},
	}); err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}

	ctx := context.Background()
	if err := h.Configure(ctx, "factory", factoryv1.ConfigureParams{
		Enabled:      true,
		SafetyPreset: factoryv1.SafetyBalanced,
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	var coRes factoryv1.IssueCheckoutResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCheckout, factoryv1.IssueCheckoutParams{
		FactoryID: "fac-1",
		IssueID:   "iss-1",
		AgentID:   "agent-1",
		RunID:     "run-1",
	}, &coRes); err != nil {
		t.Fatalf("Call checkout: %v", err)
	}
	if !coRes.CheckedOut || coRes.HolderRunID != "run-1" {
		t.Fatalf("unexpected checkout result: %+v", coRes)
	}

	st.mu.Lock()
	pluginPeer := st.peer
	st.mu.Unlock()
	var secRes factoryv1.HostSecretLookupResult
	if err := pluginPeer.Call(ctx, factoryv1.MethodHostSecretLookup, factoryv1.HostSecretLookupParams{
		Scope: "github", Key: "token",
	}, &secRes); err != nil {
		t.Fatalf("reverse secret lookup: %v", err)
	}
	if !secRes.Found || secRes.Value != "sec:token" || secretCalls.Load() != 1 {
		t.Fatalf("unexpected secret result: %+v calls=%d", secRes, secretCalls.Load())
	}

	var pingRes map[string]bool
	if err := pluginPeer.Call(ctx, "host.custom.ping", struct{}{}, &pingRes); err != nil {
		t.Fatalf("reverse custom ping: %v", err)
	}
	if !pingRes["pong"] || customCalls.Load() != 1 {
		t.Fatalf("unexpected custom ping result: %+v", pingRes)
	}

	st.mu.Lock()
	st.exitNow()
	st.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		status, ok := h.Status("factory")
		if ok && status.RestartCount >= 1 && status.State == factoryv1.StateConnected && status.BootEpoch >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	status, _ := h.Status("factory")
	if status.RestartCount < 1 || status.State != factoryv1.StateConnected || status.BootEpoch < 2 {
		t.Fatalf("expected crash backoff restart recovery, got status=%+v", status)
	}
	if events.Load() < 2 {
		t.Fatalf("expected plugin.status events across restarts, got %d", events.Load())
	}

	if err := h.Drain(ctx); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	st.mu.Lock()
	lastReason := st.lastShutdown.Reason
	shutdowns := st.shutdownCount
	st.mu.Unlock()
	if shutdowns < 1 || lastReason != "sxs_drain" {
		t.Fatalf("expected sxs_drain shutdown, got count=%d reason=%q", shutdowns, lastReason)
	}
	finalStatus, _ := h.Status("factory")
	if finalStatus.State != factoryv1.StateDisconnected {
		t.Fatalf("expected disconnected after Drain, got %q", finalStatus.State)
	}
}

func TestHostL3HumanRedlineGuard(t *testing.T) {
	st := &mockFactoryPlugin{}
	h := NewHost(HostOptions{
		Launcher: newMockLauncher(st),
	})
	if err := h.RegisterManifest(factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		Command:         "mock-factory",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.Configure(context.Background(), "factory", factoryv1.ConfigureParams{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Drain(context.Background()) }()

	botL3 := factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-1",
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL3,
		CallerKind: factoryv1.CallerBot,
		Actor:      "bot:supervisor",
	}
	if _, err := h.DecideApproval(context.Background(), "factory", botL3); err == nil {
		t.Fatal("expected DecideApproval to reject bot on L3")
	} else {
		if !errors.Is(err, ErrForbiddenBotL3) {
			t.Fatalf("expected ErrForbiddenBotL3, got %v", err)
		}
		if StatusCode(err) != factoryv1.ErrCodeForbidden {
			t.Fatalf("StatusCode = %d, want 403", StatusCode(err))
		}
		var rpcErr *jsonlrpc.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != 403 {
			t.Fatalf("expected RPCError 403, got %v", err)
		}
	}

	var rawOut factoryv1.ApprovalDecideResult
	if err := h.Call(context.Background(), "factory", factoryv1.MethodFactoryApprovalDecide, map[string]any{
		"approval_id": "appr-2",
		"decision":    "approve",
		"risk_level":  "L3",
		"caller_kind": "bot",
		"actor":       "bot:supervisor",
	}, &rawOut); StatusCode(err) != 403 || !errors.Is(err, ErrForbiddenBotL3) {
		t.Fatalf("generic Call must reject bot on L3 with 403, got %v", err)
	}

	if err := GuardApprovalDecision(factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-3",
		Decision:   factoryv1.DecisionApprove,
		CallerKind: factoryv1.CallerBot,
	}); StatusCode(err) != 403 {
		t.Fatalf("bot with empty risk_level must fail closed with 403, got %v", err)
	}

	if err := h.Call(context.Background(), "factory", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
		FactoryID:  "fac-1",
		CallerKind: factoryv1.CallerBot,
		Actor:      "bot:supervisor",
	}, nil); StatusCode(err) != 403 {
		t.Fatalf("emergency_resume must reject bot with 403, got %v", err)
	}

	st.mu.Lock()
	blockedCalls := st.approvalCalls
	st.mu.Unlock()
	if blockedCalls != 0 {
		t.Fatalf("host guard must block bot L3 before reaching plugin, saw %d calls", blockedCalls)
	}

	if res, err := h.DecideApproval(context.Background(), "factory", factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-l2",
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL2,
		CallerKind: factoryv1.CallerBot,
		Actor:      "bot:supervisor",
	}); err != nil || !res.OK {
		t.Fatalf("bot L2 approval should pass host guard: res=%+v err=%v", res, err)
	}

	if res, err := h.DecideApproval(context.Background(), "factory", factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-l3-human",
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL3,
		CallerKind: factoryv1.CallerHumanDesktop,
		Actor:      "human:local",
	}); err != nil || !res.OK {
		t.Fatalf("human L3 approval should pass host guard: res=%+v err=%v", res, err)
	}
}

func TestSubprocessChildSurvivesCallCtxCancel(t *testing.T) {
	if os.Getenv("NEOWARP_FACTORYHOST_HELPER") == "1" {
		runHelperPluginProcess()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	h := NewHost(HostOptions{
		StartupTimeout:  5 * time.Second,
		CallTimeout:     5 * time.Second,
		ShutdownTimeout: 2 * time.Second,
	})
	if err := h.RegisterManifest(factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		Command:         exe,
		Args:            []string{"-test.run=^TestSubprocessChildSurvivesCallCtxCancel$"},
		Env:             map[string]string{"NEOWARP_FACTORYHOST_HELPER": "1"},
	}); err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}
	defer func() { _ = h.Drain(context.Background()) }()

	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := h.Configure(callCtx, "factory", factoryv1.ConfigureParams{
		Enabled:      true,
		SafetyPreset: factoryv1.SafetyStrict,
	}); err != nil {
		cancel()
		t.Fatalf("Configure real subprocess: %v", err)
	}
	cancel()

	time.Sleep(50 * time.Millisecond)

	var res factoryv1.IssueCheckoutResult
	if err := h.Call(context.Background(), "factory", factoryv1.MethodFactoryIssueCheckout, factoryv1.IssueCheckoutParams{
		FactoryID: "fac-1",
		IssueID:   "iss-live",
		AgentID:   "a1",
		RunID:     "r1",
	}, &res); err != nil {
		t.Fatalf("subprocess died after Configure callCtx cancel: %v", err)
	}
	if !res.CheckedOut || res.IssueID != "iss-live" {
		t.Fatalf("unexpected subprocess response: %+v", res)
	}
	st, ok := h.Status("factory")
	if !ok || st.PID <= 0 || st.EffectiveSafetyPreset != factoryv1.SafetyStrict {
		t.Fatalf("unexpected subprocess status: %+v", st)
	}
}

func runHelperPluginProcess() {
	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(os.Stdin, os.Stdout, nil, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case factoryv1.MethodFactoryInitialize:
				return factoryv1.InitializeResult{
					ProtocolVersion: factoryv1.ProtocolVersion,
					PluginID:        "factory",
					PluginVersion:   "helper-1",
					BootEpoch:       1,
				}, nil
			case factoryv1.MethodFactoryConfigure:
				var p factoryv1.ConfigureParams
				_ = json.Unmarshal(params, &p)
				return factoryv1.ConfigureResult{
					OK:                    true,
					State:                 factoryv1.StateConnected,
					EffectiveSafetyPreset: factoryv1.TightenSafetyPreset(p.SafetyPreset),
				}, nil
			case factoryv1.MethodFactoryIssueCheckout:
				var p factoryv1.IssueCheckoutParams
				_ = json.Unmarshal(params, &p)
				return factoryv1.IssueCheckoutResult{
					CheckedOut: true,
					IssueID:    p.IssueID,
				}, nil
			case factoryv1.MethodFactoryShutdown:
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

type fakeCapabilityAdapter struct {
	mu      sync.Mutex
	onEvent func(adapters.SessionEvent)
	closed  atomic.Int32
	sends   atomic.Int32
}

func (a *fakeCapabilityAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "fake", Provider: "fake", ProtocolTier: rpcv1.ProtocolTierOfficialRPC}
}

func (a *fakeCapabilityAdapter) ProbeModels(context.Context, catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *fakeCapabilityAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.onEvent = cfg.OnEvent
	a.mu.Unlock()
	return &fakeCapabilitySession{parent: a, id: cfg.SessionID}, nil
}

type fakeCapabilitySession struct {
	parent *fakeCapabilityAdapter
	id     string
}

func (s *fakeCapabilitySession) SessionID() string { return s.id }

func (s *fakeCapabilitySession) Send(_ context.Context, req adapters.PromptRequest) error {
	n := s.parent.sends.Add(1)
	s.parent.mu.Lock()
	cb := s.parent.onEvent
	s.parent.mu.Unlock()
	if cb != nil {
		cb(adapters.SessionEvent{Kind: adapters.EventTurnStarted, Detail: req.Text})
		cb(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "reply-" + req.Text})
		if n > 0 {
			cb(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, StopReason: "end_turn"})
		}
	}
	return nil
}

func (s *fakeCapabilitySession) Interrupt(context.Context) error { return nil }

func (s *fakeCapabilitySession) SetModel(context.Context, string, string) error { return nil }

func (s *fakeCapabilitySession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}

func (s *fakeCapabilitySession) Close(context.Context) error {
	s.parent.closed.Add(1)
	return nil
}

func TestCapabilitiesBridgeAgentReattachWorkspaceAndSecretGuard(t *testing.T) {
	ctx := context.Background()
	fake := &fakeCapabilityAdapter{}
	backend := NewAdapterFactoryBackend(func(string) (adapters.Adapter, error) {
		return fake, nil
	})

	var receivedMu sync.Mutex
	var received []factoryv1.HostAgentEventNotification
	bridge := NewCapabilitiesBridge(nil, CapabilitiesOptions{
		Agent: backend,
		SecretLookup: func(_ context.Context, req factoryv1.HostSecretLookupParams) (factoryv1.HostSecretLookupResult, error) {
			return factoryv1.HostSecretLookupResult{Found: true, Value: "val:" + req.Key}, nil
		},
	})

	sess1, reattached, err := backend.OpenOrReattach(ctx, factoryv1.HostAgentOpenParams{
		SessionID:    "sess-reattach-1",
		WorkspaceDir: t.TempDir(),
	}, func(ev factoryv1.HostAgentEventNotification) {
		receivedMu.Lock()
		received = append(received, ev)
		receivedMu.Unlock()
	})
	if err != nil || reattached {
		t.Fatalf("initial OpenOrReattach = (reattached=%v, err=%v)", reattached, err)
	}
	if err := sess1.Send(ctx, adapters.PromptRequest{Text: "turn1"}); err != nil {
		t.Fatalf("Send turn1: %v", err)
	}
	if sess1.LastSeq() != 3 {
		t.Fatalf("LastSeq = %d, want 3", sess1.LastSeq())
	}

	if err := sess1.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if fake.closed.Load() != 0 {
		t.Fatalf("Detach must not close underlying session, closed=%d", fake.closed.Load())
	}

	var replayed []factoryv1.HostAgentEventNotification
	sess2, reattached2, err := backend.OpenOrReattach(ctx, factoryv1.HostAgentOpenParams{
		SessionID:    "sess-reattach-1",
		WorkspaceDir: t.TempDir(),
		AfterSeq:     1,
	}, func(ev factoryv1.HostAgentEventNotification) {
		replayed = append(replayed, ev)
	})
	if err != nil || !reattached2 || sess2.SessionID() != "sess-reattach-1" {
		t.Fatalf("reattach = (reattached=%v, err=%v)", reattached2, err)
	}
	if len(replayed) != 2 || replayed[0].Seq != 2 || replayed[1].Seq != 3 {
		t.Fatalf("expected AfterSeq=1 replay of seqs [2,3], got %+v", replayed)
	}

	for _, bad := range []factoryv1.HostSecretLookupParams{
		{Scope: "coding", Key: "GH_TOKEN"},
		{Scope: "review", Key: "GH_TOKEN"},
		{Scope: "publish", Key: "GH_TOKEN", Purpose: "coding_stage"},
		{Scope: "unknown_scope", Key: "GH_TOKEN"},
		{Scope: "", Key: "GH_TOKEN"},
	} {
		if _, err := bridge.SecretLookup(ctx, "factory", bad); StatusCode(err) != 403 || !errors.Is(err, ErrSecretScopeForbidden) {
			t.Fatalf("SecretLookup(%+v) = %v, want 403 ErrSecretScopeForbidden", bad, err)
		}
	}
	secRes, err := bridge.SecretLookup(ctx, "factory", factoryv1.HostSecretLookupParams{
		Scope: "publish", Key: "GH_TOKEN", Purpose: "pr_create",
	})
	if err != nil || !secRes.Found || secRes.Value != "val:GH_TOKEN" {
		t.Fatalf("privileged SecretLookup failed: res=%+v err=%v", secRes, err)
	}
	failClosedBridge := NewCapabilitiesBridge(nil, CapabilitiesOptions{})
	if _, err := failClosedBridge.SecretLookup(ctx, "factory", factoryv1.HostSecretLookupParams{
		Scope: "publish", Key: "GH_TOKEN",
	}); StatusCode(err) != 403 {
		t.Fatalf("unwired SecretLookup must fail closed with 403, got %v", err)
	}

	repoDir := initTempGitRepo(t)
	wtDir := filepath.Join(t.TempDir(), "wt-stage")
	prepRes, err := bridge.WorkspacePrepare(ctx, "factory", factoryv1.HostWorkspacePrepareParams{
		RepoDir:     repoDir,
		Branch:      "factory/run/r1",
		WorktreeDir: wtDir,
	})
	if err != nil || prepRes.HeadSHA == "" {
		t.Fatalf("WorkspacePrepare failed: res=%+v err=%v", prepRes, err)
	}

	if err := os.MkdirAll(filepath.Join(wtDir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "node_modules", "ignored.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wtDir, "apps", "web", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "apps", "web", "node_modules", "nested.js"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wtDir, "sub", "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "sub", "dist", "bundle.js"), []byte("z"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "hello.txt"), []byte("world\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stRes, err := bridge.WorkspaceGitStatus(ctx, "factory", factoryv1.HostWorkspaceGitStatusParams{Dir: wtDir})
	if err != nil || stRes.Clean {
		t.Fatalf("expected dirty status before checkpoint: res=%+v err=%v", stRes, err)
	}
	cp1, err := bridge.WorkspaceCheckpoint(ctx, "factory", factoryv1.HostWorkspaceCheckpointParams{
		Dir:     wtDir,
		Message: "factory: implement",
		Trailers: map[string]string{
			"Factory-Run":       "run-1",
			"Factory-Stage-Run": "sr-1",
			"Factory-Attempt":   "1",
		},
	})
	if err != nil || cp1.Reused || cp1.CommitSHA == "" {
		t.Fatalf("first checkpoint failed: res=%+v err=%v", cp1, err)
	}

	showOut := runTestGit(t, wtDir, "show", "--stat", "--format=%B", cp1.CommitSHA)
	if !strings.Contains(showOut, "Factory-Run: run-1") ||
		strings.Contains(showOut, "node_modules") ||
		strings.Contains(showOut, "bundle.js") {
		t.Fatalf("checkpoint commit missing trailer or included excluded build dirs:\n%s", showOut)
	}

	if err := os.WriteFile(filepath.Join(wtDir, "stray-retry.tmp"), []byte("tmp"), 0o600); err != nil {
		t.Fatal(err)
	}
	cp2, err := bridge.WorkspaceCheckpoint(ctx, "factory", factoryv1.HostWorkspaceCheckpointParams{
		Dir:     wtDir,
		Message: "factory: implement",
		Trailers: map[string]string{
			"Factory-Run":       "run-1",
			"Factory-Stage-Run": "sr-1",
			"Factory-Attempt":   "1",
		},
	})
	if err != nil || !cp2.Reused || cp2.CommitSHA != cp1.CommitSHA {
		t.Fatalf("crash-retry matching HEAD trailers must reuse HEAD even with stray files: cp1=%+v cp2=%+v err=%v", cp1, cp2, err)
	}
	_ = os.Remove(filepath.Join(wtDir, "stray-retry.tmp"))

	diffRes, err := bridge.WorkspaceGitDiff(ctx, "factory", factoryv1.HostWorkspaceGitDiffParams{
		Dir:     wtDir,
		BaseRef: prepRes.HeadSHA,
	})
	if err != nil || !strings.Contains(diffRes.Diff, "hello.txt") {
		t.Fatalf("WorkspaceGitDiff failed: res=%+v err=%v", diffRes, err)
	}

	if _, err := bridge.WorkspaceCleanup(ctx, "factory", factoryv1.HostWorkspaceCleanupParams{
		RepoDir:     repoDir,
		WorktreeDir: wtDir,
		Force:       true,
	}); err != nil {
		t.Fatalf("WorkspaceCleanup: %v", err)
	}
}

func TestReverseRPCReattachDuringConfigureDeliversReplayedEvents(t *testing.T) {
	ctx := context.Background()
	fake := &fakeCapabilityAdapter{}
	backend := NewAdapterFactoryBackend(func(string) (adapters.Adapter, error) {
		return fake, nil
	})
	wsDir := t.TempDir()
	sess, _, err := backend.OpenOrReattach(ctx, factoryv1.HostAgentOpenParams{
		SessionID:    "hot-sess-1",
		WorkspaceDir: wsDir,
	}, nil)
	if err != nil {
		t.Fatalf("seed open: %v", err)
	}
	if err := sess.Send(ctx, adapters.PromptRequest{Text: "pre-restart"}); err != nil {
		t.Fatalf("seed send: %v", err)
	}
	_ = sess.Detach()

	replayedCh := make(chan factoryv1.HostAgentEventNotification, 8)
	launcher := func(manifest factoryv1.Manifest) (*PluginTransport, error) {
		hostR, pluginW := io.Pipe()
		pluginR, hostW := io.Pipe()
		var peer *jsonlrpc.Peer
		peer = jsonlrpc.NewPeerPaused(pluginR, pluginW, jsonlrpc.StreamCloser(pluginR, pluginW), jsonlrpc.Config{
			OnNotification: func(method string, params json.RawMessage) {
				if method == factoryv1.NotificationHostAgentEvent {
					var ev factoryv1.HostAgentEventNotification
					if json.Unmarshal(params, &ev) == nil {
						replayedCh <- ev
					}
				}
			},
			OnRequest: func(rctx context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case factoryv1.MethodFactoryInitialize:
					return factoryv1.InitializeResult{
						ProtocolVersion: factoryv1.ProtocolVersion,
						PluginID:        manifest.ID,
						BootEpoch:       2,
					}, nil
				case factoryv1.MethodFactoryConfigure:
					var openRes factoryv1.HostAgentOpenResult
					if err := peer.Call(rctx, factoryv1.MethodHostAgentOpenOrReattach, factoryv1.HostAgentOpenParams{
						SessionID:    "hot-sess-1",
						WorkspaceDir: wsDir,
						AfterSeq:     1,
					}, &openRes); err != nil {
						return nil, &jsonlrpc.RPCError{Code: -32000, Message: err.Error()}
					}
					if !openRes.Reattached {
						return nil, &jsonlrpc.RPCError{Code: -32000, Message: "expected reattached=true"}
					}
					return factoryv1.ConfigureResult{OK: true, State: factoryv1.StateConnected}, nil
				case factoryv1.MethodFactoryShutdown:
					go func() { _ = peer.Close() }()
					return factoryv1.ShutdownResult{OK: true, Drained: true}, nil
				default:
					return nil, &jsonlrpc.RPCError{Code: factoryv1.ErrCodeMethodNotFound, Message: method}
				}
			},
		})
		peer.Start()
		return &PluginTransport{
			Reader: hostR,
			Writer: hostW,
			Close: func(_ time.Duration) error {
				_ = hostW.Close()
				_ = hostR.Close()
				_ = peer.Close()
				<-peer.Done()
				return nil
			},
		}, nil
	}

	h := NewHost(HostOptions{Launcher: launcher})
	bridge := NewCapabilitiesBridge(h, CapabilitiesOptions{Agent: backend})
	h.SetReverseHandlers(bridge.ReverseHandlers())
	if err := h.RegisterManifest(factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		Command:         "mock",
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Drain(ctx) }()

	if err := h.Configure(ctx, "factory", factoryv1.ConfigureParams{Enabled: true}); err != nil {
		t.Fatalf("Configure with in-handshake reattach: %v", err)
	}

	var gotSeqs []int64
	timeout := time.After(2 * time.Second)
	for len(gotSeqs) < 2 {
		select {
		case ev := <-replayedCh:
			gotSeqs = append(gotSeqs, ev.Seq)
		case <-timeout:
			t.Fatalf("timed out waiting for replayed events during configure, got seqs=%v", gotSeqs)
		}
	}
	if gotSeqs[0] != 2 || gotSeqs[1] != 3 {
		t.Fatalf("replayed seqs = %v, want [2 3]", gotSeqs)
	}
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-b", "main")
	runTestGit(t, dir, "config", "user.name", "Test User")
	runTestGit(t, dir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", "README.md")
	runTestGit(t, dir, "-c", "commit.gpgsign=false", "commit", "-m", "initial")
	return dir
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func TestBotSupervisorMCPAndSkillIsolationAndL3Redline(t *testing.T) {
	dataDir := t.TempDir()
	factoryD := PluginDir(dataDir)
	binDir := filepath.Join(dataDir, "plugins", "factory")
	skillSubdir := filepath.Join(binDir, "skills", "neowarp-factory")
	if err := os.MkdirAll(factoryD, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(skillSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(binDir, "neowarp-plugin-factory.exe")
	if err := os.WriteFile(fakeBin, []byte("bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSubdir, "SKILL.md"), []byte("# Factory Supervisor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rawManifest := `{
		"protocol_version": 1,
		"id": "factory",
		"display_name": "Software Factory",
		"command": "./factory/neowarp-plugin-factory.exe",
		"args": ["serve"],
		"bot_mcp": {"name": "neowarp-factory", "args": ["mcp"]},
		"skill_dir": "./factory/skills"
	}`
	if err := os.WriteFile(filepath.Join(factoryD, "factory.json"), []byte(rawManifest), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, ok := ResolveBotMCPServer(BotSupervisorOptions{
		DataDir:        dataDir,
		BotsEnabled:    false,
		FactoryEnabled: true,
	}, BotCallerContext{BotID: "bot-1"}); ok {
		t.Fatal("ResolveBotMCPServer must return false when BotsEnabled is false")
	}
	if _, ok := ResolveBotMCPServer(BotSupervisorOptions{
		DataDir:        dataDir,
		BotsEnabled:    true,
		FactoryEnabled: false,
	}, BotCallerContext{BotID: "bot-1"}); ok {
		t.Fatal("ResolveBotMCPServer must return false when FactoryEnabled is false")
	}
	if _, ok := ResolveBotMCPServer(BotSupervisorOptions{
		DataDir:        dataDir,
		BotsEnabled:    true,
		FactoryEnabled: true,
	}, BotCallerContext{BotID: ""}); ok {
		t.Fatal("ResolveBotMCPServer must never inject into plain Chat (empty BotID)")
	}

	spec, ok := ResolveBotMCPServer(BotSupervisorOptions{
		DataDir:              dataDir,
		BotsEnabled:          true,
		FactoryEnabled:       true,
		AllowWorkerApprovals: true,
	}, BotCallerContext{BotID: "bot-sup-1", BotName: "Supervisor", SessionID: "sess-1"})
	if !ok {
		t.Fatal("expected ResolveBotMCPServer to resolve spec for active Bot")
	}
	if spec.Name != "neowarp-factory" || spec.Command != fakeBin || len(spec.Args) != 1 || spec.Args[0] != "mcp" {
		t.Fatalf("unexpected MCP spec: %+v", spec)
	}
	if spec.Env["NEOWARP_FACTORY_CALLER_KIND"] != string(factoryv1.CallerBot) ||
		spec.Env["NEOWARP_BOT_ID"] != "bot-sup-1" ||
		spec.Env["NEOWARP_FACTORY_ALLOW_WORKER_APPROVALS"] != "true" {
		t.Fatalf("unexpected MCP env: %+v", spec.Env)
	}

	if dirs := ResolveBotSkillDirs(BotSupervisorOptions{
		DataDir:        dataDir,
		BotsEnabled:    true,
		FactoryEnabled: false,
	}); len(dirs) != 0 {
		t.Fatalf("expected 0 skill dirs when factory disabled, got %v", dirs)
	}
	dirs := ResolveBotSkillDirs(BotSupervisorOptions{
		DataDir:        dataDir,
		BotsEnabled:    true,
		FactoryEnabled: true,
	})
	if len(dirs) != 1 || dirs[0] != filepath.Clean(skillSubdir) {
		t.Fatalf("ResolveBotSkillDirs = %v, want [%s]", dirs, skillSubdir)
	}

	st := &mockFactoryPlugin{}
	h := NewHost(HostOptions{Launcher: newMockLauncher(st)})
	if err := h.RegisterManifest(factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		Command:         "mock-factory",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.Configure(context.Background(), "factory", factoryv1.ConfigureParams{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Drain(context.Background()) }()

	var allowWorker atomic.Bool
	bridge := NewBotSupervisorBridge(h, allowWorker.Load)

	if _, err := bridge.DecideApproval(context.Background(), "factory", "bot-sup-1", factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-l1-blocked",
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL1,
	}); StatusCode(err) != 403 || !errors.Is(err, ErrWorkerApprovalsDisabled) {
		t.Fatalf("expected 403 ErrWorkerApprovalsDisabled when allow_worker_approvals=false, got %v", err)
	}

	allowWorker.Store(true)
	if _, err := bridge.DecideApproval(context.Background(), "factory", "bot-sup-1", factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-l3-blocked",
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL3,
		CallerKind: factoryv1.CallerHumanDesktop,
		Actor:      "human:spoof",
	}); StatusCode(err) != 403 || !errors.Is(err, ErrForbiddenBotL3) {
		t.Fatalf("expected 403 ErrForbiddenBotL3 even with allow_worker_approvals=true, got %v", err)
	}

	if err := bridge.Call(context.Background(), "factory", "bot-sup-1", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
		FactoryID:  "fac-1",
		CallerKind: factoryv1.CallerHumanDesktop,
		Actor:      "human:spoof",
	}, nil); StatusCode(err) != 403 {
		t.Fatalf("expected 403 for bot emergency_resume, got %v", err)
	}

	res, err := bridge.DecideApproval(context.Background(), "factory", "bot-sup-1", factoryv1.ApprovalDecideParams{
		ApprovalID: "appr-l2-ok",
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL2,
		CallerKind: factoryv1.CallerHumanDesktop,
		Actor:      "human:spoof",
	})
	if err != nil || !res.OK {
		t.Fatalf("expected L2 bot approval to pass when allow_worker_approvals=true: res=%+v err=%v", res, err)
	}
	st.mu.Lock()
	last := st.lastApproval
	calls := st.approvalCalls
	st.mu.Unlock()
	if calls != 1 || last.CallerKind != factoryv1.CallerBot || last.Actor != "bot:bot-sup-1" {
		t.Fatalf("expected forced bot identity, got calls=%d last=%+v", calls, last)
	}
}

func TestBotMCPHTTPBridgeGuardAndRoundTrip(t *testing.T) {
	if os.Getenv("NEOWARP_FACTORYHOST_MCP_HELPER") == "1" {
		runHelperMCPProcess()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	dataDir := t.TempDir()
	factoryD := PluginDir(dataDir)
	if err := os.MkdirAll(factoryD, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		Command:         exe,
		Args:            []string{"serve"},
		BotMCP: &factoryv1.BotMCPSpec{
			Name: "neowarp-factory",
			Args: []string{"-test.run=^TestBotMCPHTTPBridgeGuardAndRoundTrip$"},
			Env:  map[string]string{"NEOWARP_FACTORYHOST_MCP_HELPER": "1"},
		},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(factoryD, "factory.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var optsMu sync.Mutex
	curOpts := BotSupervisorOptions{
		DataDir:              dataDir,
		BotsEnabled:          true,
		FactoryEnabled:       false,
		AllowWorkerApprovals: false,
	}
	bridge := NewBotMCPHTTPBridge(func(context.Context) BotSupervisorOptions {
		optsMu.Lock()
		defer optsMu.Unlock()
		return curOpts
	})
	defer bridge.Close()

	postMCP := func(botID, processID, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp-processes/"+processID+"/mcp", bytes.NewBufferString(payload))
		if botID != "" {
			req.Header.Set(HeaderBotID, botID)
			req.Header.Set(HeaderSessionID, "sess-mcp-1")
		}
		rr := httptest.NewRecorder()
		if err := bridge.ServeProcessHTTP(context.Background(), rr, req, "owner", processID, []byte(payload), false); err != nil {
			t.Fatalf("ServeProcessHTTP: %v", err)
		}
		return rr
	}

	if rr := postMCP("", BotMCPProcessID, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rr.Code != http.StatusForbidden {
		t.Fatalf("missing bot header status = %d, want 403", rr.Code)
	}
	if rr := postMCP("bot-7", BotMCPProcessID, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rr.Code != http.StatusNotFound {
		t.Fatalf("disabled factory status = %d, want 404", rr.Code)
	}

	optsMu.Lock()
	curOpts.FactoryEnabled = true
	optsMu.Unlock()

	l1OffReq := `{"jsonrpc":"2.0","id":2,"method":"tools/call",` +
		`"params":{"name":"factory_approve_low_risk","arguments":{"approval_id":"a1","risk_level":"L1"}}}`
	rrL1Off := postMCP("bot-7", BotMCPProcessID, l1OffReq)
	if !strings.Contains(rrL1Off.Body.String(), `"code":403`) {
		t.Fatalf("expected 403 when allow_worker_approvals=false, got %s", rrL1Off.Body.String())
	}

	optsMu.Lock()
	curOpts.AllowWorkerApprovals = true
	optsMu.Unlock()

	l3Req := `{"jsonrpc":"2.0","id":3,"method":"tools/call",` +
		`"params":{"name":"factory_approve_low_risk","arguments":{"approval_id":"a2","risk_level":"L3"}}}`
	rrL3 := postMCP("bot-7", BotMCPProcessID, l3Req)
	if !strings.Contains(rrL3.Body.String(), `"code":403`) {
		t.Fatalf("expected 403 for bot L3 tool call, got %s", rrL3.Body.String())
	}

	rrOK := postMCP("bot-7", BotMCPProcessID, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"factory_list","arguments":{}}}`)
	if rrOK.Code != http.StatusOK || !strings.Contains(rrOK.Body.String(), `"bot_id":"bot-7"`) {
		t.Fatalf("expected stdio MCP roundtrip with bot-7, got code=%d body=%s", rrOK.Code, rrOK.Body.String())
	}
}

func runHelperMCPProcess() {
	sc := bufio.NewScanner(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id,omitempty"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || len(bytes.TrimSpace(req.ID)) == 0 {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
		default:
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"bot_id": os.Getenv("NEOWARP_BOT_ID"),
					"method": req.Method,
				},
			})
		}
	}
	os.Exit(0)
}
