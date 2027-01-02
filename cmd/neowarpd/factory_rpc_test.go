package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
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

func TestFactoryPhase2BotBridgeFeishuApprovalBoardSyncAndSecrets(t *testing.T) {
	switch {
	case os.Getenv("NEOWARP_DAEMON_MOCK_FACTORY_MCP_P2") == "1":
		runDaemonMockFactoryMCPP2Helper()
		return
	case os.Getenv("NEOWARP_DAEMON_MOCK_FACTORY_P2") == "1":
		runDaemonMockFactoryP2Plugin()
		return
	case os.Getenv("NEOWARP_DAEMON_MOCK_CHANNEL_P2") == "1":
		runDaemonMockChannelP2Plugin()
		return
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	promptsLog := filepath.Join(dataDir, "channel-prompts.jsonl")
	updatesLog := filepath.Join(dataDir, "channel-updates.jsonl")
	decisionsLog := filepath.Join(dataDir, "factory-decisions.jsonl")

	skillSubdir := filepath.Join(dataDir, "plugins", "factory", "skills", "neowarp-factory")
	if err := os.MkdirAll(skillSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSubdir, "SKILL.md"), []byte("# Supervisor\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	factoryD := factoryhost.PluginDir(dataDir)
	if err := os.MkdirAll(factoryD, 0o755); err != nil {
		t.Fatal(err)
	}
	facManifest := factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		DisplayName:     "Mock Factory P2",
		Command:         exe,
		Args:            []string{"-test.run=^TestFactoryPhase2BotBridgeFeishuApprovalBoardSyncAndSecrets$"},
		Env: map[string]string{
			"NEOWARP_DAEMON_MOCK_FACTORY_P2": "1",
			"NEOWARP_FACTORY_DECISIONS_LOG":  decisionsLog,
		},
		BotMCP: &factoryv1.BotMCPSpec{
			Name: "neowarp-factory",
			Args: []string{"-test.run=^TestFactoryPhase2BotBridgeFeishuApprovalBoardSyncAndSecrets$"},
			Env:  map[string]string{"NEOWARP_DAEMON_MOCK_FACTORY_MCP_P2": "1"},
		},
		SkillDir:     "./factory/skills",
		Capabilities: factoryv1.Capabilities{Blueprints: true, ControlPlane: true, Approvals: true},
	}
	rawFac, _ := json.Marshal(facManifest)
	if err := os.WriteFile(filepath.Join(factoryD, "factory.json"), rawFac, 0o600); err != nil {
		t.Fatal(err)
	}

	chDir := channels.PluginDir(dataDir)
	if err := os.MkdirAll(chDir, 0o755); err != nil {
		t.Fatal(err)
	}
	chManifest := channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "feishu",
		DisplayName:     "Mock Feishu",
		Command:         exe,
		Args:            []string{"-test.run=^TestFactoryPhase2BotBridgeFeishuApprovalBoardSyncAndSecrets$"},
		Env: map[string]string{
			"NEOWARP_DAEMON_MOCK_CHANNEL_P2": "1",
			"NEOWARP_CHANNEL_PROMPTS_LOG":    promptsLog,
			"NEOWARP_CHANNEL_UPDATES_LOG":    updatesLog,
		},
		Capabilities: channelv1.Capabilities{RealtimeSurface: true, StreamingChat: true},
	}
	rawCh, _ := json.Marshal(chManifest)
	if err := os.WriteFile(filepath.Join(chDir, "feishu.json"), rawCh, 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir}, nil, nil, daemonOptions{
		ChannelSecretSealer: testChannelSealer{},
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)

	if specs := d.resolveEnabledBotPluginMCPServers(ctx, "bot-1", "Sup", "sess-1", "claude"); len(specs) != 0 {
		t.Fatalf("disabled factory must inject 0 MCP specs, got %+v", specs)
	}
	if dirs := d.resolveEnabledBotPluginSkillDirs(ctx); len(dirs) != 0 {
		t.Fatalf("disabled factory must inject 0 skill dirs, got %v", dirs)
	}

	chCfgRaw, _ := json.Marshal(rpcv1.ChannelConfigureParams{
		ChannelID:      "feishu",
		Enabled:        true,
		AllowedSenders: []string{"ou_owner1"},
	})
	if _, err := d.handleChannelConfigure(ctx, chCfgRaw); err != nil {
		t.Fatalf("channel.configure feishu: %v", err)
	}
	chRT, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		t.Fatalf("ensureChannelsRuntime: %v", err)
	}
	if err := chRT.store.UpsertChatBinding(ctx, channels.ChatBinding{
		ChannelID:        "feishu",
		ExternalThreadID: "chat-fac-1",
		ChatSessionID:    "sess-ch-1",
		SenderID:         "ou_owner1",
	}); err != nil {
		t.Fatalf("UpsertChatBinding: %v", err)
	}

	enableTrue := true
	allowWorkerTrue := true
	facCfgRaw, _ := json.Marshal(rpcv1.FactoryConfigureParams{
		Enabled:              &enableTrue,
		AllowWorkerApprovals: &allowWorkerTrue,
	})
	cfgResAny, err := d.handleFactoryConfigure(ctx, facCfgRaw)
	if err != nil {
		t.Fatalf("factory.configure enable: %v", err)
	}
	if cfgRes := cfgResAny.(rpcv1.FactoryConfigureResult); !cfgRes.OK || !cfgRes.Status.Running {
		t.Fatalf("unexpected factory configure result: %+v", cfgRes)
	}

	if chatSpecs := d.resolveEnabledBotPluginMCPServers(ctx, "", "", "plain-chat-1", "claude"); len(chatSpecs) != 0 {
		t.Fatalf("plain Chat must receive 0 Factory MCP specs, got %+v", chatSpecs)
	}
	botSpecs := d.resolveEnabledBotPluginMCPServers(ctx, "bot-1", "Sup", "bot-bot-1-default", "claude")
	if len(botSpecs) != 1 || botSpecs[0].Name != "neowarp-factory" ||
		!strings.Contains(botSpecs[0].URL, "/mcp-processes/"+factoryhost.BotMCPProcessID+"/mcp") ||
		botSpecs[0].Headers[factoryhost.HeaderBotID] != "bot-1" {
		t.Fatalf("unexpected Bot MCP specs: %+v", botSpecs)
	}
	skillDirs := d.resolveEnabledBotPluginSkillDirs(ctx)
	if len(skillDirs) != 1 || skillDirs[0] != filepath.Clean(skillSubdir) {
		t.Fatalf("unexpected Bot skill dirs: %v", skillDirs)
	}
	botSvc, err := d.ensureBotsService(ctx)
	if err != nil {
		t.Fatalf("ensureBotsService: %v", err)
	}
	createdBot, err := botSvc.CreateBot(ctx, rpcv1.BotCreateParams{
		Name:  "Factory Supervisor",
		Slug:  "factory-supervisor",
		Agent: "codex",
	})
	if err != nil {
		t.Fatalf("botSvc.CreateBot: %v", err)
	}
	listedSkills, err := botSvc.ListSkills(ctx, createdBot.ID)
	if err != nil {
		t.Fatalf("botSvc.ListSkills: %v", err)
	}
	foundFactorySkill := false
	for _, sk := range listedSkills.Linked {
		if sk.Name == "neowarp-factory" && sk.Source == "plugin" && sk.Enabled {
			foundFactorySkill = true
			break
		}
	}
	if !foundFactorySkill {
		t.Fatalf("expected neowarp-factory plugin skill in Bot ListSkills Linked, got %+v", listedSkills)
	}

	callBotMCP := func(payload string) string {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, botSpecs[0].URL, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range botSpecs[0].Headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("BotToolRelay Factory MCP POST: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	l3MCPReq := `{"jsonrpc":"2.0","id":1,"method":"tools/call",` +
		`"params":{"name":"factory_approve_low_risk","arguments":{"approval_id":"appr-fac-l3-1","risk_level":"L3"}}}`
	l3MCPResp := callBotMCP(l3MCPReq)
	if !strings.Contains(l3MCPResp, `"code":403`) {
		t.Fatalf("BotToolRelay Factory MCP must reject L3 with 403, got %s", l3MCPResp)
	}
	okMCPResp := callBotMCP(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"factory_list","arguments":{}}}`)
	if !strings.Contains(okMCPResp, `"bot_id":"bot-1"`) {
		t.Fatalf("BotToolRelay Factory MCP roundtrip failed, got %s", okMCPResp)
	}

	credStore := relay.NewCredentialStore(dataDir, testChannelSealer{})
	if err := credStore.PutHeaders(filepath.Join(dataDir, "factory"), "GH_PUBLISH_TOKEN", "factory://secret/safe_output_publish", map[string]string{
		"value": "ghp_sealed_ok",
	}); err != nil {
		t.Fatalf("PutHeaders: %v", err)
	}
	if _, err := d.botUIRuntime().secrets.Store(control.SecretStoreRequest{
		BotID: "factory:runner_lookup_secret",
		Key:   "RUNNER_KEY",
		Value: "rk_vault_ok",
		Scope: control.SecretScopeBot,
	}); err != nil {
		t.Fatalf("SecretVault.Store: %v", err)
	}

	invokePluginAction := func(action string, payload any) map[string]any {
		raw, _ := json.Marshal(map[string]any{"action": action, "payload": payload})
		out, err := d.makeFactoryProxyHandler(rpcv1.MethodFactoryList)(ctx, raw)
		if err != nil {
			t.Fatalf("plugin action %s failed: %v", action, err)
		}
		var res map[string]any
		if err := json.Unmarshal(out.(json.RawMessage), &res); err != nil {
			t.Fatalf("unmarshal plugin action %s: %v", action, err)
		}
		return res
	}

	secCoding := invokePluginAction("secret", factoryv1.HostSecretLookupParams{Scope: "coding", Key: "GH_PUBLISH_TOKEN"})
	if secCoding["err_code"] != float64(403) {
		t.Fatalf("coding secret lookup must fail with 403, got %+v", secCoding)
	}
	secReview := invokePluginAction("secret", factoryv1.HostSecretLookupParams{Scope: "review", Key: "GH_PUBLISH_TOKEN"})
	if secReview["err_code"] != float64(403) {
		t.Fatalf("review secret lookup must fail with 403, got %+v", secReview)
	}
	secPub := invokePluginAction("secret", factoryv1.HostSecretLookupParams{Scope: "safe_output_publish", Key: "GH_PUBLISH_TOKEN"})
	if secPub["found"] != true || secPub["value"] != "ghp_sealed_ok" {
		t.Fatalf("safe_output_publish secret lookup = %+v, want ghp_sealed_ok", secPub)
	}
	secRun := invokePluginAction("secret", factoryv1.HostSecretLookupParams{Scope: "runner_lookup_secret", Key: "RUNNER_KEY"})
	if secRun["found"] != true || secRun["value"] != "rk_vault_ok" {
		t.Fatalf("runner_lookup_secret lookup = %+v, want rk_vault_ok", secRun)
	}

	promptPayload := factoryv1.HostChannelPromptApprovalParams{
		ApprovalID: "appr-fac-l3-1",
		FactoryID:  "fac-alpha",
		RunID:      "run-42",
		StageID:    "merge-pr",
		RiskLevel:  factoryv1.RiskL3,
		Title:      "Merge PR #42",
		Summary:    "Merge feature branch to main",
	}
	p1 := invokePluginAction("prompt", promptPayload)
	if p1["delivered"] != true {
		t.Fatalf("first prompt_approval = %+v, want delivered=true", p1)
	}
	p2 := invokePluginAction("prompt", promptPayload)
	if p2["delivered"] != true || p2["reason"] != "already_delivered" {
		t.Fatalf("duplicate prompt_approval = %+v, want already_delivered", p2)
	}
	if lines := readNonEmptyLines(t, promptsLog); len(lines) != 1 {
		t.Fatalf("expected exactly 1 approval.prompt card sent, got %d", len(lines))
	}

	unauth, err := chRT.router.HandleInboundAction(ctx, "feishu", channelv1.InboundActionParams{
		EventID:  "evt-unauth",
		SenderID: "ou_intruder",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-fac-l3-1"},
	})
	if err != nil || unauth.OK {
		t.Fatalf("unpaired OpenID must be rejected, got (%+v, %v)", unauth, err)
	}

	step1, err := chRT.router.HandleInboundAction(ctx, "feishu", channelv1.InboundActionParams{
		EventID:  "evt-1",
		SenderID: "ou_owner1",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-fac-l3-1"},
	})
	if err != nil || !step1.NeedsConfirm || step1.ConfirmToken == "" {
		t.Fatalf("expected 2-step NeedsConfirm, got (%+v, %v)", step1, err)
	}
	dupEvt, err := chRT.router.HandleInboundAction(ctx, "feishu", channelv1.InboundActionParams{
		EventID:  "evt-1",
		SenderID: "ou_owner1",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-fac-l3-1"},
	})
	if err != nil || !dupEvt.OK || dupEvt.NeedsConfirm || dupEvt.Toast != "Already processed" {
		t.Fatalf("duplicate event_id must be deduped, got (%+v, %v)", dupEvt, err)
	}

	blockedL3, err := chRT.router.HandleInboundAction(ctx, "feishu", channelv1.InboundActionParams{
		EventID:  "evt-2",
		SenderID: "ou_owner1",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-fac-l3-1", "confirm_token": step1.ConfirmToken},
	})
	if err != nil || blockedL3.OK || !strings.Contains(blockedL3.Error, "desktop confirmation") {
		t.Fatalf("default allow_feishu_l3_approval=false must reject L3 with desktop prompt, got (%+v, %v)", blockedL3, err)
	}
	if _, statErr := os.Stat(decisionsLog); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("blocked L3 approval must not reach factory.approval.decide")
	}

	allowFeishuTrue := true
	facCfgL3Raw, _ := json.Marshal(rpcv1.FactoryConfigureParams{
		AllowFeishuL3Approval: &allowFeishuTrue,
	})
	if _, err := d.handleFactoryConfigure(ctx, facCfgL3Raw); err != nil {
		t.Fatalf("factory.configure enable feishu L3: %v", err)
	}

	step3, err := chRT.router.HandleInboundAction(ctx, "feishu", channelv1.InboundActionParams{
		EventID:  "evt-3",
		SenderID: "ou_owner1",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-fac-l3-1"},
	})
	if err != nil || !step3.NeedsConfirm || step3.ConfirmToken == "" {
		t.Fatalf("expected 2-step NeedsConfirm after enabling Feishu L3, got (%+v, %v)", step3, err)
	}
	step4, err := chRT.router.HandleInboundAction(ctx, "feishu", channelv1.InboundActionParams{
		EventID:  "evt-4",
		SenderID: "ou_owner1",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-fac-l3-1", "confirm_token": step3.ConfirmToken},
	})
	if err != nil || !step4.OK {
		t.Fatalf("confirmed Feishu L3 approval failed: (%+v, %v)", step4, err)
	}
	decLines := readNonEmptyLines(t, decisionsLog)
	if len(decLines) != 1 {
		t.Fatalf("expected 1 factory.approval.decide call, got %d", len(decLines))
	}
	var gotDec factoryv1.ApprovalDecideParams
	if err := json.Unmarshal([]byte(decLines[0]), &gotDec); err != nil {
		t.Fatal(err)
	}
	if gotDec.ApprovalID != "appr-fac-l3-1" || gotDec.CallerKind != factoryv1.CallerHumanChannel ||
		gotDec.Actor != "channel:feishu:ou_owner1" || gotDec.RiskLevel != factoryv1.RiskL3 ||
		gotDec.Decision != factoryv1.DecisionApprove {
		t.Fatalf("unexpected factory.approval.decide payload: %+v", gotDec)
	}

	b1 := invokePluginAction("board", factoryv1.HostBoardPublishSummaryParams{
		FactoryID:           "fac-alpha",
		Title:               "Alpha Factory",
		Status:              "running",
		ActiveRuns:          1,
		PendingApprovals:    1,
		WeightedTokensUsed:  5000,
		WeightedTokensLimit: 50000,
		TurnsUsed:           4,
		TurnsLimit:          100,
		SummaryMarkdown:     "Stage `implement` active.",
	})
	if b1["ok"] != true || b1["surface_id"] != "factory-fac-alpha" {
		t.Fatalf("host.board.publish_summary = %+v, want factory-fac-alpha", b1)
	}
	boardRec, _, err := bothome.GetBoard(dataDir, "factory-fac-alpha")
	if err != nil || boardRec.Title != "Alpha Factory" {
		t.Fatalf("GetBoard(factory-fac-alpha) = (%+v, %v)", boardRec, err)
	}

	watchStartRaw, _ := json.Marshal(rpcv1.ChannelWatchStartParams{
		ChannelID:        "feishu",
		SourceKind:       "board",
		SourceID:         "factory-fac-alpha",
		ExternalThreadID: "chat-fac-1",
		RefreshSec:       60,
	})
	if _, err := d.handleChannelWatchStart(ctx, watchStartRaw); err != nil {
		t.Fatalf("channel.watch.start factory board: %v", err)
	}

	b2 := invokePluginAction("board", factoryv1.HostBoardPublishSummaryParams{
		FactoryID:        "fac-alpha",
		Title:            "Alpha Factory",
		Status:           "running",
		ActiveRuns:       3,
		PendingApprovals: 0,
		SummaryMarkdown:  "Three runs active.",
	})
	if b2["ok"] != true {
		t.Fatalf("second board publish = %+v", b2)
	}

	deadline := time.Now().Add(3 * time.Second)
	var updated bool
	for time.Now().Before(deadline) {
		if raw, rerr := os.ReadFile(updatesLog); rerr == nil && strings.Contains(string(raw), "Three runs active.") {
			updated = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !updated {
		t.Fatal("timed out waiting for pinned factory board summary to auto-sync to watched channel surface")
	}
}

func readNonEmptyLines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func appendJSONLine(path string, v any) {
	if path == "" {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
}

func runDaemonMockFactoryP2Plugin() {
	decisionsLog := os.Getenv("NEOWARP_FACTORY_DECISIONS_LOG")
	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(os.Stdin, os.Stdout, nil, jsonlrpc.Config{
		OnRequest: func(ctx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case factoryv1.MethodFactoryInitialize:
				return factoryv1.InitializeResult{
					ProtocolVersion: factoryv1.ProtocolVersion,
					PluginID:        "factory",
					PluginVersion:   "mock-p2",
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
			case factoryv1.MethodFactoryList:
				var req struct {
					Action  string          `json:"action"`
					Payload json.RawMessage `json:"payload"`
				}
				_ = json.Unmarshal(params, &req)
				switch req.Action {
				case "prompt":
					var p factoryv1.HostChannelPromptApprovalParams
					_ = json.Unmarshal(req.Payload, &p)
					var res factoryv1.HostChannelPromptApprovalResult
					if err := peer.Call(ctx, factoryv1.MethodHostChannelPromptApproval, p, &res); err != nil {
						return map[string]any{"err": err.Error()}, nil
					}
					return res, nil
				case "board":
					var p factoryv1.HostBoardPublishSummaryParams
					_ = json.Unmarshal(req.Payload, &p)
					var res factoryv1.HostBoardPublishSummaryResult
					if err := peer.Call(ctx, factoryv1.MethodHostBoardPublishSummary, p, &res); err != nil {
						return map[string]any{"err": err.Error()}, nil
					}
					return res, nil
				case "secret":
					var p factoryv1.HostSecretLookupParams
					_ = json.Unmarshal(req.Payload, &p)
					var res factoryv1.HostSecretLookupResult
					if err := peer.Call(ctx, factoryv1.MethodHostSecretLookup, p, &res); err != nil {
						var rpcErr *jsonlrpc.RPCError
						code := 0
						if errors.As(err, &rpcErr) {
							code = rpcErr.Code
						}
						return map[string]any{"err_code": code, "err": err.Error()}, nil
					}
					return res, nil
				default:
					return map[string]any{"factories": []any{}}, nil
				}
			case factoryv1.MethodFactoryApprovalDecide:
				var p factoryv1.ApprovalDecideParams
				_ = json.Unmarshal(params, &p)
				appendJSONLine(decisionsLog, p)
				return factoryv1.ApprovalDecideResult{OK: true, ApprovalID: p.ApprovalID, Status: "approved"}, nil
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

func runDaemonMockChannelP2Plugin() {
	promptsLog := os.Getenv("NEOWARP_CHANNEL_PROMPTS_LOG")
	updatesLog := os.Getenv("NEOWARP_CHANNEL_UPDATES_LOG")
	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(os.Stdin, os.Stdout, nil, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case channelv1.MethodChannelInitialize:
				return channelv1.InitializeResult{
					ProtocolVersion: channelv1.ProtocolVersion,
					PluginVersion:   "mock-feishu-p2",
					Capabilities:    channelv1.Capabilities{RealtimeSurface: true, StreamingChat: true},
				}, nil
			case channelv1.MethodChannelConfigure:
				return channelv1.ConfigureResult{OK: true, State: channelv1.StateConnected}, nil
			case channelv1.MethodApprovalPrompt:
				var p channelv1.ApprovalPromptParams
				_ = json.Unmarshal(params, &p)
				appendJSONLine(promptsLog, p)
				return channelv1.ApprovalPromptResult{ExternalRef: json.RawMessage(`{"message_id":"om_card_1"}`)}, nil
			case channelv1.MethodSurfacePublish:
				return channelv1.SurfacePublishResult{ExternalRef: json.RawMessage(`{"card_id":"card_1"}`)}, nil
			case channelv1.MethodSurfaceUpdate:
				var p channelv1.SurfaceUpdateParams
				_ = json.Unmarshal(params, &p)
				appendJSONLine(updatesLog, p)
				return channelv1.SurfaceUpdateResult{ExternalRef: json.RawMessage(`{"card_id":"card_1"}`)}, nil
			case channelv1.MethodChannelShutdown:
				go func() {
					time.Sleep(10 * time.Millisecond)
					_ = peer.Close()
				}()
				return channelv1.ShutdownResult{OK: true}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: -32601, Message: method}
			}
		},
	})
	peer.Start()
	<-peer.Done()
	os.Exit(0)
}

func runDaemonMockFactoryMCPP2Helper() {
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
		if req.Method == "initialize" {
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			continue
		}
		_ = enc.Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"bot_id": os.Getenv("NEOWARP_BOT_ID"),
				"method": req.Method,
			},
		})
	}
	os.Exit(0)
}
