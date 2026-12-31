package factoryhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

type mockFactoryPlugin struct {
	mu            sync.Mutex
	initCount     int
	configCount   int
	shutdownCount int
	lastShutdown  factoryv1.ShutdownParams
	approvalCalls int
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
