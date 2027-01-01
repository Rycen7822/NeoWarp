package channels

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/core/openui"
	"github.com/Rycen7822/NeoWarp/platform/store"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

type xorTestSealer struct {
	available bool
	mask      byte
}

func (s xorTestSealer) Available() bool { return s.available }

func (s xorTestSealer) Seal(plain []byte) ([]byte, error) {
	if !s.available {
		return nil, ErrKeystoreUnavailable
	}
	out := make([]byte, len(plain))
	for i, b := range plain {
		out[i] = b ^ s.mask
	}
	return out, nil
}

func (s xorTestSealer) Unseal(ciphertext []byte) ([]byte, error) {
	if !s.available {
		return nil, ErrKeystoreUnavailable
	}
	out := make([]byte, len(ciphertext))
	for i, b := range ciphertext {
		out[i] = b ^ s.mask
	}
	return out, nil
}

type mockPluginState struct {
	mu           sync.Mutex
	initCount    int
	configCount  int
	testCount    int
	publishCount int
	updateCount  int
	alertCount   int
	replyCount   int
	promptCount  int
	shutdowns    int
	lastConfig   channelv1.ConfigureParams
	lastPublish  channelv1.SurfacePublishParams
	lastUpdate   channelv1.SurfaceUpdateParams
	lastAlert    channelv1.SurfaceAlertParams
	seq          int
	peer         *jsonlrpc.Peer
	exitNow      func()
}

func newPipeMockLauncher(state *mockPluginState) TransportLauncher {
	return func(manifest channelv1.Manifest) (*PluginTransport, error) {
		hostR, pluginW := io.Pipe()
		pluginR, hostW := io.Pipe()

		var peer *jsonlrpc.Peer
		peer = jsonlrpc.NewPeerPaused(pluginR, pluginW, jsonlrpc.StreamCloser(pluginR, pluginW), jsonlrpc.Config{
			OnRequest: func(ctx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case channelv1.MethodChannelInitialize:
					state.mu.Lock()
					state.initCount++
					state.mu.Unlock()
					return channelv1.InitializeResult{
						ProtocolVersion: channelv1.ProtocolVersion,
						PluginID:        manifest.ID,
						PluginVersion:   "0.1.0-mock",
						Capabilities:    manifest.Capabilities,
						Limits:          manifest.Limits,
					}, nil

				case channelv1.MethodChannelConfigure:
					var p channelv1.ConfigureParams
					if err := json.Unmarshal(params, &p); err != nil {
						return nil, &jsonlrpc.RPCError{Code: -32602, Message: err.Error()}
					}
					state.mu.Lock()
					state.configCount++
					state.lastConfig = p
					state.mu.Unlock()
					_ = peer.Notify(channelv1.NotificationChannelStatus, channelv1.ChannelStatusNotification{
						State:     channelv1.StateConnected,
						LatencyMs: 12,
						Details:   "mock connected",
					})
					return channelv1.ConfigureResult{OK: true, State: channelv1.StateConnected}, nil

				case channelv1.MethodChannelTest:
					state.mu.Lock()
					state.testCount++
					state.mu.Unlock()
					return channelv1.TestResult{OK: true, LatencyMs: 9, BotName: "MockBot"}, nil

				case channelv1.MethodSurfacePublish:
					var p channelv1.SurfacePublishParams
					if err := json.Unmarshal(params, &p); err != nil {
						return nil, &jsonlrpc.RPCError{Code: -32602, Message: err.Error()}
					}
					state.mu.Lock()
					state.publishCount++
					state.seq++
					seq := state.seq
					state.lastPublish = p
					state.mu.Unlock()
					ref := fmt.Sprintf(`{"card_id":"card-%d","sequence":%d}`, seq, seq)
					return channelv1.SurfacePublishResult{ExternalRef: json.RawMessage(ref)}, nil

				case channelv1.MethodSurfaceUpdate:
					var p channelv1.SurfaceUpdateParams
					if err := json.Unmarshal(params, &p); err != nil {
						return nil, &jsonlrpc.RPCError{Code: -32602, Message: err.Error()}
					}
					state.mu.Lock()
					state.updateCount++
					state.seq++
					seq := state.seq
					state.lastUpdate = p
					state.mu.Unlock()
					var prev map[string]any
					_ = json.Unmarshal(p.ExternalRef, &prev)
					cardID, _ := prev["card_id"].(string)
					if cardID == "" {
						cardID = "card-recovered"
					}
					ref := fmt.Sprintf(`{"card_id":%q,"sequence":%d}`, cardID, seq)
					return channelv1.SurfaceUpdateResult{ExternalRef: json.RawMessage(ref)}, nil

				case channelv1.MethodSurfaceAlert:
					var p channelv1.SurfaceAlertParams
					if err := json.Unmarshal(params, &p); err != nil {
						return nil, &jsonlrpc.RPCError{Code: -32602, Message: err.Error()}
					}
					state.mu.Lock()
					state.alertCount++
					state.lastAlert = p
					state.mu.Unlock()
					return channelv1.SurfaceAlertResult{Delivered: true}, nil

				case channelv1.MethodChatReply:
					state.mu.Lock()
					state.replyCount++
					state.mu.Unlock()
					return channelv1.ChatReplyResult{ExternalRef: json.RawMessage(`{"msg_id":"m-1"}`)}, nil

				case channelv1.MethodApprovalPrompt:
					state.mu.Lock()
					state.promptCount++
					state.mu.Unlock()
					return channelv1.ApprovalPromptResult{ExternalRef: json.RawMessage(`{"prompt_id":"ap-1"}`)}, nil

				case channelv1.MethodChannelShutdown:
					state.mu.Lock()
					state.shutdowns++
					state.mu.Unlock()
					go func() {
						time.Sleep(5 * time.Millisecond)
						_ = peer.Close()
					}()
					return channelv1.ShutdownResult{OK: true}, nil

				default:
					return nil, &jsonlrpc.RPCError{Code: -32601, Message: "unknown method"}
				}
			},
		})
		peer.Start()

		state.mu.Lock()
		state.peer = peer
		state.exitNow = func() {
			_ = peer.Close()
			_ = pluginW.Close()
			_ = pluginR.Close()
		}
		state.mu.Unlock()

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

type fakeEvaluator struct {
	mu      sync.Mutex
	snap    channelv1.SurfaceSnapshot
	sources []SourceSummary
	evals   int
}

func (e *fakeEvaluator) EvaluateSurface(_ context.Context, req EvaluateRequest) (channelv1.SurfaceSnapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.evals++
	s := e.snap
	s.SurfaceID = req.SurfaceID
	return s, nil
}

func (e *fakeEvaluator) ListSources(_ context.Context) ([]SourceSummary, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.sources), nil
}

type fakePreviewer struct {
	calls int
}

func (p *fakePreviewer) CapturePreview(_ context.Context, req channelv1.CapturePreviewParams) (channelv1.CapturePreviewResult, error) {
	p.calls++
	return channelv1.CapturePreviewResult{
		Available: true,
		MIMEType:  "image/png",
		PNGBase64: base64.StdEncoding.EncodeToString([]byte("png:" + req.Kind)),
		Width:     640,
		Height:    320,
	}, nil
}

type fakeChatBridge struct {
	mu        sync.Mutex
	sessions  []ChatSessionSummary
	forwarded []ChatForwardRequest
	approvals []ApprovalDecisionRequest
}

func (b *fakeChatBridge) ListSessions(_ context.Context) ([]ChatSessionSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.sessions), nil
}

func (b *fakeChatBridge) SendMessage(_ context.Context, req ChatForwardRequest) (ChatForwardResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forwarded = append(b.forwarded, req)
	sid := req.ChatSessionID
	if sid == "" {
		sid = "sess-auto-1"
	}
	return ChatForwardResult{ChatSessionID: sid, WorkspaceID: "ws-1", ReplyText: "echo:" + req.Text}, nil
}

func (b *fakeChatBridge) ResolveApproval(_ context.Context, req ApprovalDecisionRequest) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.approvals = append(b.approvals, req)
	return nil
}

func openChannelTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := store.Open(context.Background(), store.OpenOptions{
		Path: filepath.Join(t.TempDir(), "automation.db"),
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	db, err := st.WriterDB()
	if err != nil {
		t.Fatalf("WriterDB: %v", err)
	}
	return NewStore(db)
}

func TestManifestDiscoveryAndValidation(t *testing.T) {
	dir := t.TempDir()
	channelsDir := PluginDir(dir)
	if err := os.MkdirAll(channelsDir, 0o755); err != nil {
		t.Fatalf("mkdir channels.d: %v", err)
	}
	binDir := filepath.Join(dir, "plugins", "channels")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir channels bin: %v", err)
	}
	fakeBin := filepath.Join(binDir, "mock-channel.exe")
	if err := os.WriteFile(fakeBin, []byte("bin"), 0o600); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}

	validJSON := `{
		"protocol_version": 1,
		"id": "demo",
		"display_name": "Demo Channel",
		"command": "./channels/mock-channel.exe",
		"capabilities": {"realtime_surface": true, "native_chart": true},
		"limits": {"min_update_interval_ms": 3000, "max_chart_points": 120},
		"config_schema": [
			{"key": "mode", "type": "enum", "enum": ["a", "b"], "default": "a", "label_key": "Mode"},
			{"key": "token", "type": "secret", "required": true, "label_key": "Token"}
		]
	}`
	if err := os.WriteFile(filepath.Join(channelsDir, "demo.json"), []byte(validJSON), 0o600); err != nil {
		t.Fatalf("write demo.json: %v", err)
	}
	badJSON := `{"protocol_version": 1, "id": "bad", "command": "../escape.exe"}`
	if err := os.WriteFile(filepath.Join(channelsDir, "bad.json"), []byte(badJSON), 0o600); err != nil {
		t.Fatalf("write bad.json: %v", err)
	}

	list, err := DiscoverManifests(dir)
	if err == nil {
		t.Fatal("expected partial error for traversal manifest")
	}
	if len(list) != 1 || list[0].ID != "demo" {
		t.Fatalf("DiscoverManifests = %+v, want [demo]", list)
	}
	resolved, err := ResolveCommandPath(list[0])
	if err != nil || resolved != fakeBin {
		t.Fatalf("ResolveCommandPath = (%q, %v), want %q", resolved, err, fakeBin)
	}

	if err := ValidateManifest(channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "dup-schema",
		Command:         "mock",
		ConfigSchema: []channelv1.ConfigField{
			{Key: "k", Type: channelv1.ConfigFieldString},
			{Key: "k", Type: channelv1.ConfigFieldSecret},
		},
	}); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("expected ErrInvalidManifest for duplicate schema key, got %v", err)
	}
	if err := ValidateManifest(channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "empty-enum",
		Command:         "mock",
		ConfigSchema:    []channelv1.ConfigField{{Key: "k", Type: channelv1.ConfigFieldEnum}},
	}); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("expected ErrInvalidManifest for empty enum, got %v", err)
	}
}

func TestSecretStoreFailClosedTamperAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	unavail := NewSecretStore(dir, xorTestSealer{available: false})
	if err := unavail.Set("demo", "api_secret", "top-secret"); !errors.Is(err, ErrKeystoreUnavailable) {
		t.Fatalf("Set with unavailable sealer = %v, want ErrKeystoreUnavailable", err)
	}

	ss := NewSecretStore(dir, xorTestSealer{available: true, mask: 0x5A})
	if err := ss.SetAll("demo", map[string]string{
		"api_secret": "s3cr3t-value",
		"webhook":    "hook-123",
	}); err != nil {
		t.Fatalf("SetAll: %v", err)
	}
	rawDisk, err := os.ReadFile(ss.Path())
	if err != nil {
		t.Fatalf("read sealed file: %v", err)
	}
	if strings.Contains(string(rawDisk), "s3cr3t-value") {
		t.Fatal("plaintext secret leaked to channel_secrets.sealed.json")
	}

	got, err := ss.Get("demo", "api_secret")
	if err != nil || got != "s3cr3t-value" {
		t.Fatalf("Get = (%q, %v), want s3cr3t-value", got, err)
	}
	keys, err := ss.HasKeys("demo")
	if err != nil || !slices.Equal(keys, []string{"api_secret", "webhook"}) {
		t.Fatalf("HasKeys = (%v, %v)", keys, err)
	}

	var doc map[string]any
	if err := json.Unmarshal(rawDisk, &doc); err != nil {
		t.Fatalf("unmarshal sealed doc: %v", err)
	}
	chMap := doc["channels"].(map[string]any)
	demoMap := chMap["demo"].(map[string]any)
	chMap["other"] = map[string]any{"api_secret": demoMap["api_secret"]}
	tampered, _ := json.Marshal(doc)
	if err := os.WriteFile(ss.Path(), tampered, 0o600); err != nil {
		t.Fatalf("write tampered file: %v", err)
	}
	if _, err := ss.Get("other", "api_secret"); !errors.Is(err, ErrSecretTampered) {
		t.Fatalf("expected ErrSecretTampered for moved envelope, got %v", err)
	}

	chMap["plain_chan"] = map[string]any{"tok": "plain:" + base64.StdEncoding.EncodeToString([]byte("{}"))}
	plainDoc, _ := json.Marshal(doc)
	if err := os.WriteFile(ss.Path(), plainDoc, 0o600); err != nil {
		t.Fatalf("write plain doc: %v", err)
	}
	if _, err := ss.Get("plain_chan", "tok"); !errors.Is(err, ErrUnsealedNotAllowed) {
		t.Fatalf("expected ErrUnsealedNotAllowed, got %v", err)
	}

	if DefaultSealer().Available() {
		osStore := NewSecretStore(t.TempDir(), nil)
		if err := osStore.Set("demo", "k", "os-sealed-val"); err != nil {
			t.Fatalf("DefaultSealer Set: %v", err)
		}
		v, err := osStore.Get("demo", "k")
		if err != nil || v != "os-sealed-val" {
			t.Fatalf("DefaultSealer Get = (%q, %v)", v, err)
		}
	}
}

func TestHostWatchManagerAndRouterEndToEnd(t *testing.T) {
	ctx := context.Background()
	chStore := openChannelTestStore(t)

	nowVal := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return nowVal
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		nowVal = nowVal.Add(d)
		clockMu.Unlock()
	}

	mockState := &mockPluginState{}
	host := NewHost(HostOptions{
		Launcher:        newPipeMockLauncher(mockState),
		BaseBackoff:     20 * time.Millisecond,
		MaxBackoff:      80 * time.Millisecond,
		ShutdownTimeout: 500 * time.Millisecond,
		Clock:           clock,
	})
	manifest := channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "mockchan",
		DisplayName:     "Mock Channel",
		Command:         "mock-channel",
		Capabilities:    channelv1.Capabilities{RealtimeSurface: true, NativeChart: true},
		Limits:          channelv1.Limits{MinUpdateIntervalMs: 3000},
	}
	if err := host.RegisterManifest(manifest); err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}

	eval := &fakeEvaluator{
		sources: []SourceSummary{{SourceKind: "board", SourceID: "exp-1", Title: "Train Loss", Status: channelv1.StatusRunning}},
		snap: channelv1.SurfaceSnapshot{
			Title:  "Train Loss",
			Status: channelv1.StatusRunning,
			Blocks: []channelv1.SurfaceBlock{
				{NodeID: "m1", Kind: channelv1.BlockMetricRow, Metrics: []channelv1.MetricItem{{Label: "Loss", Value: "0.50"}}},
			},
		},
	}
	previewer := &fakePreviewer{}
	wm := NewWatchManager(WatchOptions{
		Store:             chStore,
		Evaluator:         eval,
		Deliverer:         host,
		Previewer:         previewer,
		DefaultInterval:   3 * time.Second,
		MinInterval:       3 * time.Second,
		IdleSlowdownAfter: 10 * time.Second,
		MaxIdleInterval:   6 * time.Second,
		AlertCooldown:     60 * time.Second,
		Clock:             clock,
	})

	allowlist := NewMemoryAllowlist(nil)
	chatBridge := &fakeChatBridge{
		sessions: []ChatSessionSummary{{SessionID: "sess-1", Title: "Main Agent", Status: "idle"}},
	}
	var slowExecCalled atomic.Int32
	var confirmedExecCalled atomic.Int32
	router := NewRouter(RouterOptions{
		Store:         chStore,
		Host:          host,
		Watch:         wm,
		Allowlist:     allowlist,
		Chat:          chatBridge,
		ActionTimeout: 200 * time.Millisecond,
		Clock:         clock,
		ActionExecutor: func(ctx context.Context, channelID string, params channelv1.InboundActionParams) (channelv1.InboundActionResult, error) {
			if params.ActionID == "slow.job" {
				slowExecCalled.Add(1)
				time.Sleep(350 * time.Millisecond)
				return channelv1.InboundActionResult{OK: true, Toast: "Slow finished"}, nil
			}
			confirmedExecCalled.Add(1)
			return channelv1.InboundActionResult{OK: true, Toast: "Executed " + params.ActionID}, nil
		},
	})
	host.SetInboundHandlers(router.InboundHandlers())

	testRes, err := host.TestConnection(ctx, "mockchan", channelv1.TestParams{Settings: map[string]any{"mode": "a"}})
	if err != nil || !testRes.OK || testRes.BotName != "MockBot" {
		t.Fatalf("TestConnection (ephemeral) = (%+v, %v)", testRes, err)
	}

	if err := host.Configure(ctx, "mockchan", channelv1.ConfigureParams{
		Enabled:  true,
		Settings: map[string]any{"mode": "a"},
		Secrets:  map[string]string{"token": "secret-1"},
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	t.Cleanup(func() {
		_ = host.ShutdownAll(context.Background())
	})

	st, ok := host.Status("mockchan")
	if !ok || st.State != channelv1.StateConnected || !st.Enabled {
		t.Fatalf("Status = (%+v, %v), want connected & enabled", st, ok)
	}

	rec, err := wm.Watch(ctx, WatchRequest{
		ChannelID:        "mockchan",
		SourceKind:       "board",
		SourceID:         "exp-1",
		ExternalThreadID: "thread-1",
		Title:            "Train Loss",
	})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if mockState.publishCount != 1 || mockState.updateCount != 0 {
		t.Fatalf("after initial Watch: publish=%d update=%d, want 1/0", mockState.publishCount, mockState.updateCount)
	}

	advanceClock(4 * time.Second)
	if err := wm.TickOnce(ctx); err != nil {
		t.Fatalf("TickOnce unchanged: %v", err)
	}
	if mockState.updateCount != 0 {
		t.Fatalf("expected SHA-256 dedup to skip unchanged update, got updateCount=%d", mockState.updateCount)
	}

	eval.mu.Lock()
	eval.snap.Blocks[0].Metrics[0].Value = "0.25"
	eval.mu.Unlock()
	advanceClock(4 * time.Second)
	if err := wm.TickOnce(ctx); err != nil {
		t.Fatalf("TickOnce changed: %v", err)
	}
	if mockState.updateCount != 1 {
		t.Fatalf("expected 1 update after content change, got %d", mockState.updateCount)
	}
	firstRef := string(mockState.lastUpdate.ExternalRef)
	if !strings.Contains(firstRef, "card-1") {
		t.Fatalf("expected first update to carry persisted card-1 ref, got %s", firstRef)
	}

	wmRestarted := NewWatchManager(WatchOptions{
		Store:           chStore,
		Evaluator:       eval,
		Deliverer:       host,
		Previewer:       previewer,
		DefaultInterval: 3 * time.Second,
		MinInterval:     3 * time.Second,
		AlertCooldown:   60 * time.Second,
		Clock:           clock,
	})
	loaded, err := wmRestarted.LoadFromStore(ctx)
	if err != nil || loaded != 1 {
		t.Fatalf("LoadFromStore = (%d, %v), want (1, nil)", loaded, err)
	}
	eval.mu.Lock()
	eval.snap.Status = channelv1.StatusError
	eval.snap.Blocks[0].Metrics[0].Value = "NaN"
	eval.mu.Unlock()
	advanceClock(4 * time.Second)
	if err := wmRestarted.TickOnce(ctx); err != nil {
		t.Fatalf("wmRestarted.TickOnce: %v", err)
	}
	if mockState.publishCount != 1 || mockState.updateCount != 2 {
		t.Fatalf("restart should preserve external_ref_json and call update: publish=%d update=%d",
			mockState.publishCount, mockState.updateCount)
	}
	if !strings.Contains(string(mockState.lastUpdate.ExternalRef), `"sequence":2`) {
		t.Fatalf("restarted update missed persisted external_ref_json: %s", string(mockState.lastUpdate.ExternalRef))
	}
	if mockState.alertCount != 1 || mockState.lastAlert.Severity != channelv1.AlertError {
		t.Fatalf("expected 1 error alert on status transition, got count=%d alert=%+v", mockState.alertCount, mockState.lastAlert)
	}

	eval.mu.Lock()
	eval.snap.Blocks[0].Metrics[0].Value = "NaN-2"
	eval.mu.Unlock()
	advanceClock(10 * time.Second)
	if err := wmRestarted.TickOnce(ctx); err != nil {
		t.Fatalf("wmRestarted cooldown tick: %v", err)
	}
	if mockState.alertCount != 1 {
		t.Fatalf("expected alert cooldown to suppress duplicate alert, got %d", mockState.alertCount)
	}

	mockState.mu.Lock()
	pluginPeer := mockState.peer
	mockState.mu.Unlock()

	var capRes channelv1.CapturePreviewResult
	if err := pluginPeer.Call(ctx, channelv1.MethodHostCapturePreview, channelv1.CapturePreviewParams{
		Kind: "svg", Source: "<svg/>",
	}, &capRes); err != nil {
		t.Fatalf("host.capture_preview RPC: %v", err)
	}
	if !capRes.Available || previewer.calls != 1 {
		t.Fatalf("capture_preview = %+v, calls=%d", capRes, previewer.calls)
	}

	var deniedRes channelv1.InboundMessageResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundMessage, channelv1.InboundMessageParams{
		EventID:  "ev-unauth-1",
		ThreadID: "thread-1",
		SenderID: "stranger",
		Text:     "/status",
	}, &deniedRes); err != nil {
		t.Fatalf("inbound.message unauth RPC: %v", err)
	}
	if deniedRes.Accepted {
		t.Fatalf("expected fail-closed denial for non-whitelisted sender, got %+v", deniedRes)
	}

	pair, err := router.GeneratePairingCode("mockchan", 5*time.Minute)
	if err != nil || len(pair.Code) != 6 {
		t.Fatalf("GeneratePairingCode = (%+v, %v)", pair, err)
	}
	var bindRes channelv1.InboundMessageResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundMessage, channelv1.InboundMessageParams{
		EventID:  "ev-bind-1",
		ThreadID: "thread-1",
		SenderID: "owner-1",
		Text:     "/bind " + pair.Code,
	}, &bindRes); err != nil || !bindRes.Accepted {
		t.Fatalf("pairing /bind failed: res=%+v err=%v", bindRes, err)
	}

	var replayBind channelv1.InboundMessageResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundMessage, channelv1.InboundMessageParams{
		EventID:  "ev-bind-2",
		ThreadID: "thread-1",
		SenderID: "attacker",
		Text:     "/bind " + pair.Code,
	}, &replayBind); err != nil || replayBind.Accepted {
		t.Fatalf("pairing code must be single-use: res=%+v err=%v", replayBind, err)
	}

	var boardsRes channelv1.InboundMessageResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundMessage, channelv1.InboundMessageParams{
		EventID:  "ev-boards-1",
		ThreadID: "thread-1",
		SenderID: "owner-1",
		Text:     "/boards",
	}, &boardsRes); err != nil || !boardsRes.Accepted || !strings.Contains(boardsRes.ReplyText, "exp-1") {
		t.Fatalf("/boards failed: res=%+v err=%v", boardsRes, err)
	}

	var dupRes channelv1.InboundMessageResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundMessage, channelv1.InboundMessageParams{
		EventID:  "ev-boards-1",
		ThreadID: "thread-1",
		SenderID: "owner-1",
		Text:     "/boards",
	}, &dupRes); err != nil || dupRes.Accepted {
		t.Fatalf("duplicate event_id should be ignored: res=%+v err=%v", dupRes, err)
	}

	var chatRes channelv1.InboundMessageResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundMessage, channelv1.InboundMessageParams{
		EventID:  "ev-chat-1",
		ThreadID: "thread-1",
		SenderID: "owner-1",
		Text:     "hello agent",
	}, &chatRes); err != nil || !chatRes.Accepted || chatRes.ReplyText != "echo:hello agent" {
		t.Fatalf("chat forward failed: res=%+v err=%v", chatRes, err)
	}
	binding, err := chStore.GetChatBinding(ctx, "mockchan", "thread-1")
	if err != nil || binding.ChatSessionID != "sess-auto-1" {
		t.Fatalf("chat binding = (%+v, %v), want sess-auto-1", binding, err)
	}

	var step1 channelv1.InboundActionResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundAction, channelv1.InboundActionParams{
		EventID:   "act-1",
		ThreadID:  "thread-1",
		SurfaceID: rec.SurfaceID,
		ActionID:  "experiment.stop",
		SenderID:  "owner-1",
		Params:    map[string]any{"job_id": "job-42"},
	}, &step1); err != nil || !step1.NeedsConfirm || step1.ConfirmToken == "" {
		t.Fatalf("high-risk step 1 = (%+v, %v), want NeedsConfirm with token", step1, err)
	}

	var tamperedStep2 channelv1.InboundActionResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundAction, channelv1.InboundActionParams{
		EventID:   "act-2",
		ThreadID:  "thread-1",
		SurfaceID: rec.SurfaceID,
		ActionID:  "experiment.stop",
		SenderID:  "owner-1",
		Params:    map[string]any{"job_id": "job-999", "confirm_token": step1.ConfirmToken},
	}, &tamperedStep2); err != nil || tamperedStep2.OK {
		t.Fatalf("tampered params must reject confirmation token: res=%+v err=%v", tamperedStep2, err)
	}

	var step2 channelv1.InboundActionResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundAction, channelv1.InboundActionParams{
		EventID:   "act-3",
		ThreadID:  "thread-1",
		SurfaceID: rec.SurfaceID,
		ActionID:  "experiment.stop",
		SenderID:  "owner-1",
		Params:    map[string]any{"job_id": "job-42", "confirm_token": step1.ConfirmToken},
	}, &step2); err != nil || !step2.OK || confirmedExecCalled.Load() != 1 {
		t.Fatalf("valid confirmation step 2 failed: res=%+v err=%v count=%d", step2, err, confirmedExecCalled.Load())
	}

	startSlow := time.Now()
	var slowRes channelv1.InboundActionResult
	if err := pluginPeer.Call(ctx, channelv1.MethodInboundAction, channelv1.InboundActionParams{
		EventID:  "act-slow",
		ThreadID: "thread-1",
		ActionID: "slow.job",
		SenderID: "owner-1",
	}, &slowRes); err != nil || !slowRes.OK {
		t.Fatalf("slow action failed: res=%+v err=%v", slowRes, err)
	}
	if elapsed := time.Since(startSlow); elapsed >= 1500*time.Millisecond {
		t.Fatalf("inbound.action took %v, must reply <1.5s", elapsed)
	}

	mockState.mu.Lock()
	crash := mockState.exitNow
	mockState.mu.Unlock()
	crash()

	deadline := time.Now().Add(2 * time.Second)
	restarted := false
	for time.Now().Before(deadline) {
		cur, _ := host.Status("mockchan")
		if cur.RestartCount >= 1 && cur.State == channelv1.StateConnected {
			restarted = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !restarted {
		cur, _ := host.Status("mockchan")
		t.Fatalf("expected plugin host auto-restart after crash, status=%+v", cur)
	}

	if err := host.ShutdownAll(ctx); err != nil {
		t.Fatalf("ShutdownAll: %v", err)
	}
	mockState.mu.Lock()
	shutdowns := mockState.shutdowns
	mockState.mu.Unlock()
	if shutdowns == 0 {
		t.Fatal("expected graceful channel.shutdown RPC during ShutdownAll")
	}
}

func TestSubprocessMockChannelPlugin(t *testing.T) {
	if os.Getenv("NEOWARP_MOCK_CHANNEL_HELPER") == "1" {
		runMockChannelHelperMain()
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	host := NewHost(HostOptions{
		StartupTimeout:  5 * time.Second,
		CallTimeout:     5 * time.Second,
		ShutdownTimeout: 2 * time.Second,
	})
	if err := host.RegisterManifest(channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "subproc",
		DisplayName:     "Subprocess Mock",
		Command:         exe,
		Args:            []string{"-test.run=TestSubprocessMockChannelPlugin"},
		Env:             map[string]string{"NEOWARP_MOCK_CHANNEL_HELPER": "1"},
	}); err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}
	t.Cleanup(func() {
		_ = host.ShutdownAll(context.Background())
	})

	handshakeCtx, handshakeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = host.Configure(handshakeCtx, "subproc", channelv1.ConfigureParams{Enabled: true})
	handshakeCancel()
	if err != nil {
		t.Fatalf("Configure subprocess: %v", err)
	}

	pubRes, err := host.PublishSurface(context.Background(), "subproc", channelv1.SurfacePublishParams{
		SurfaceID:        "surf-sub-1",
		ExternalThreadID: "th-1",
		Snapshot:         channelv1.SurfaceSnapshot{SurfaceID: "surf-sub-1", Title: "Sub", Status: channelv1.StatusRunning},
	})
	if err != nil || !strings.Contains(string(pubRes.ExternalRef), "sub-card-1") {
		t.Fatalf("PublishSurface after handshake ctx cancel = (%+v, %v)", pubRes, err)
	}

	st, ok := host.Status("subproc")
	if !ok || st.PID <= 0 || st.State != channelv1.StateConnected {
		t.Fatalf("subprocess status = (%+v, %v)", st, ok)
	}
	if err := host.ShutdownAll(context.Background()); err != nil {
		t.Fatalf("ShutdownAll subprocess: %v", err)
	}
}

func runMockChannelHelperMain() {
	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(os.Stdin, os.Stdout, nil, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case channelv1.MethodChannelInitialize:
				return channelv1.InitializeResult{
					ProtocolVersion: channelv1.ProtocolVersion,
					PluginID:        "subproc",
					PluginVersion:   "1.0.0",
				}, nil
			case channelv1.MethodChannelConfigure:
				_ = peer.Notify(channelv1.NotificationChannelStatus, channelv1.ChannelStatusNotification{
					State: channelv1.StateConnected,
				})
				return channelv1.ConfigureResult{OK: true, State: channelv1.StateConnected}, nil
			case channelv1.MethodSurfacePublish:
				return channelv1.SurfacePublishResult{ExternalRef: json.RawMessage(`{"card_id":"sub-card-1"}`)}, nil
			case channelv1.MethodChannelShutdown:
				go func() {
					time.Sleep(10 * time.Millisecond)
					os.Exit(0)
				}()
				return channelv1.ShutdownResult{OK: true}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: -32601, Message: "not found"}
			}
		},
	})
	peer.Start()
	<-peer.Done()
	os.Exit(0)
}

func TestChannelOpenUISurfaceEvaluatorAndConvert(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	logPath := filepath.Join(dataDir, "train.jsonl")
	initialLines := "{\"step\":1,\"loss\":1.5}\n{\"step\":2,\"loss\":1.0}\n"
	if err := os.WriteFile(logPath, []byte(initialLines), 0o600); err != nil {
		t.Fatalf("write jsonl: %v", err)
	}
	src := strings.Join([]string{
		fmt.Sprintf(`m = Query("stream.parse", {source: "file", path: %q, format: "jsonl", x_field: "step", alert_pattern: "OOM|NaN"}, {}, 3)`, logPath),
		`root = Card("Train Board", [`,
		`  Stat("Loss", m.latest.loss),`,
		`  LineChart(m.labels, [Series("Loss", m.columns.loss)], "Loss Curve")`,
		`])`,
	}, "\n")
	board, err := home.PinBoard(dataDir, home.BoardRecord{
		ID:           "board-train-1",
		Title:        "Train Board",
		OpenUISource: src,
	})
	if err != nil {
		t.Fatalf("PinBoard: %v", err)
	}

	reg := livestream.NewRegistry(livestream.Options{})
	t.Cleanup(reg.Close)
	eval := NewOpenUISurfaceEvaluator(OpenUIEvaluatorOptions{
		DataDir:    dataDir,
		Livestream: reg,
	})
	t.Cleanup(eval.Close)

	sources, err := eval.ListSources(ctx)
	if err != nil || len(sources) != 1 || sources[0].SourceID != board.ID {
		t.Fatalf("ListSources = (%+v, %v)", sources, err)
	}

	snap1, err := eval.EvaluateSurface(ctx, EvaluateRequest{
		SurfaceID:  "surf-eval-1",
		SourceKind: "board",
		SourceID:   board.ID,
	})
	if err != nil {
		t.Fatalf("EvaluateSurface 1: %v", err)
	}
	if snap1.ContentHash == "" || snap1.Title != "Train Board" {
		t.Fatalf("unexpected snap1 header: %+v", snap1)
	}
	var chartPts []channelv1.ChartPoint
	for _, b := range snap1.Blocks {
		if b.Kind == channelv1.BlockChart && b.Chart != nil && len(b.Chart.Series) > 0 {
			chartPts = b.Chart.Series[0].Points
		}
	}
	if len(chartPts) != 2 || fmt.Sprint(chartPts[0].X) != "1" || chartPts[1].Y != 1.0 {
		t.Fatalf("chart points = %+v, want 2 points with X=\"1\" and Y=1.0", chartPts)
	}

	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString("{\"step\":3,\"loss\":0.4}\nERROR: CUDA OOM NaN\n")
	_ = f.Close()

	snap2, err := eval.EvaluateSurface(ctx, EvaluateRequest{
		SurfaceID:  "surf-eval-1",
		SourceKind: "board",
		SourceID:   board.ID,
	})
	if err != nil {
		t.Fatalf("EvaluateSurface 2: %v", err)
	}
	if snap2.ContentHash == snap1.ContentHash {
		t.Fatal("expected ContentHash to change after new metrics")
	}
	if snap2.Status != channelv1.StatusError {
		t.Fatalf("expected StatusError after OOM/NaN alert line, got %q", snap2.Status)
	}

	yVal := 42.0
	converted := ConvertSurfaceModel(openui.SurfaceModel{
		SurfaceID: "s-conv",
		Title:     "Conv",
		Status:    "ok",
		Blocks: []openui.SurfaceBlock{
			{NodeID: "md1", Kind: openui.BlockMarkdown, Markdown: "hello"},
			{NodeID: "t1", Kind: openui.BlockTable, Table: &openui.SurfaceTable{
				Title:   "T",
				Columns: []openui.SurfaceTableColumn{{Key: "k", Label: "Key"}, {Key: "v", Label: "Val", Kind: "number"}},
				Rows:    []map[string]any{{"k": "a", "v": 10.5}},
			}},
			{NodeID: "c1", Kind: openui.BlockChart, Chart: &openui.SurfaceChart{
				ChartType:  "bar",
				Categories: []string{"catA"},
				Series:     []openui.SurfaceChartSeries{{Name: "S1", Points: []openui.SurfaceChartPoint{{X: 0, Y: &yVal}}}},
			}},
			{NodeID: "f1", Kind: openui.BlockForm, Form: &openui.SurfaceForm{
				Name:         "cfg",
				SubmitAction: "cfg.save",
				Fields: []openui.SurfaceFormField{{
					Name: "mode", FieldType: "select", Options: []openui.SurfaceFormOption{{Value: "fast", Label: "Fast"}},
				}},
			}},
			{NodeID: "a1", Kind: openui.BlockActions, Actions: []openui.SurfaceAction{{ActionID: "go", Label: "Go"}}},
		},
	})
	if converted.ContentHash == "" || len(converted.Blocks) != 5 {
		t.Fatalf("ConvertSurfaceModel = %+v", converted)
	}
	if converted.Blocks[1].Table.Rows[0][1] != "10.5" || converted.Blocks[2].Chart.Series[0].Points[0].X != "catA" {
		t.Fatalf("unexpected converted table/chart: %+v %+v", converted.Blocks[1].Table, converted.Blocks[2].Chart)
	}
}

func TestChannelSecurityFixesAndConfigureRejection(t *testing.T) {
	ctx := context.Background()
	chStore := openChannelTestStore(t)

	rejectLauncher := func(manifest channelv1.Manifest) (*PluginTransport, error) {
		hostR, pluginW := io.Pipe()
		pluginR, hostW := io.Pipe()
		peer := jsonlrpc.NewPeerPaused(pluginR, pluginW, jsonlrpc.StreamCloser(pluginR, pluginW), jsonlrpc.Config{
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case channelv1.MethodChannelInitialize:
					return channelv1.InitializeResult{ProtocolVersion: 1, PluginID: manifest.ID}, nil
				case channelv1.MethodChannelConfigure:
					return channelv1.ConfigureResult{OK: false, State: channelv1.StateError, Message: "missing secret"}, nil
				case channelv1.MethodChannelShutdown:
					return channelv1.ShutdownResult{OK: true}, nil
				default:
					return nil, &jsonlrpc.RPCError{Code: -32601, Message: "unknown"}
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
	host := NewHost(HostOptions{Launcher: rejectLauncher, ShutdownTimeout: 200 * time.Millisecond})
	_ = host.RegisterManifest(channelv1.Manifest{ProtocolVersion: 1, ID: "rej", Command: "rej"})
	t.Cleanup(func() { _ = host.ShutdownAll(context.Background()) })

	err := host.Configure(ctx, "rej", channelv1.ConfigureParams{Enabled: true})
	if err == nil || !strings.Contains(err.Error(), "missing secret") {
		t.Fatalf("expected Configure error for OK=false, got %v", err)
	}
	st, _ := host.Status("rej")
	if st.State != channelv1.StateError || !strings.Contains(st.LastError, "missing secret") {
		t.Fatalf("expected LastError preserved on rejected configure, got %+v", st)
	}

	allow := NewMemoryAllowlist(map[string][]string{"chan-a": {"u1"}, "chan-b": {"u2"}})
	chatB := &fakeChatBridge{}
	wm := NewWatchManager(WatchOptions{Store: chStore})
	router := NewRouter(RouterOptions{Store: chStore, Watch: wm, Allowlist: allow, Chat: chatB})

	pair, err := router.GeneratePairingCode("chan-a", 5*time.Minute)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	for i := range maxPairingCodeAttempts {
		res, _ := router.HandleInboundMessage(ctx, "chan-a", channelv1.InboundMessageParams{
			EventID: fmt.Sprintf("brute-%d", i), SenderID: "evil", Text: "/bind 000000",
		})
		if res.Accepted {
			t.Fatalf("wrong pairing code accepted at attempt %d", i)
		}
	}
	resLocked, _ := router.HandleInboundMessage(ctx, "chan-a", channelv1.InboundMessageParams{
		EventID: "brute-after", SenderID: "owner", Text: "/bind " + pair.Code,
	})
	if resLocked.Accepted {
		t.Fatal("expected pairing code to be invalidated after max failed attempts")
	}

	_ = chStore.UpsertSurface(ctx, SurfaceRecord{
		SurfaceID: "surf-a", ChannelID: "chan-a", SourceKind: "board", SourceID: "b1", ExternalThreadID: "t1",
	})
	crossRes, _ := router.HandleInboundAction(ctx, "chan-b", channelv1.InboundActionParams{
		EventID: "cross-1", SurfaceID: "surf-a", ActionID: "surface.pause", SenderID: "u2",
	})
	if crossRes.OK {
		t.Fatalf("expected cross-channel surface mutation to fail, got %+v", crossRes)
	}

	emptyAppr, _ := router.HandleInboundAction(ctx, "chan-a", channelv1.InboundActionParams{
		EventID: "appr-empty", ActionID: "approval.reject", SenderID: "u1", Params: map[string]any{},
	})
	if emptyAppr.OK {
		t.Fatalf("expected empty approval_id to fail, got %+v", emptyAppr)
	}
	validDeny, _ := router.HandleInboundAction(ctx, "chan-a", channelv1.InboundActionParams{
		EventID: "appr-reject", ActionID: "approval.reject", SenderID: "u1", Params: map[string]any{"approval_id": "ap-1"},
	})
	if !validDeny.OK || len(chatB.approvals) != 1 || chatB.approvals[0].Approve {
		t.Fatalf("expected approval.reject alias to resolve deny, got %+v approvals=%+v", validDeny, chatB.approvals)
	}
}

type fakeBotBridge struct {
	bots   []BotSummary
	paused map[string]bool
	calls  []BotSessionRequest
	seq    int
}

func (f *fakeBotBridge) ListBots(_ context.Context) ([]BotSummary, error) {
	return append([]BotSummary(nil), f.bots...), nil
}

func (f *fakeBotBridge) EnsureBotSession(_ context.Context, req BotSessionRequest) (BotSessionResult, error) {
	f.calls = append(f.calls, req)
	for _, b := range f.bots {
		if strings.EqualFold(b.ID, req.BotRef) || strings.EqualFold(b.Slug, req.BotRef) {
			if f.paused[b.ID] || b.Paused {
				return BotSessionResult{}, fmt.Errorf("bot %q is paused", b.Name)
			}
			sessID := fmt.Sprintf("bot-%s-%s", b.ID, req.ExternalThreadID)
			if req.SessionMode == BotSessionModeHome && !req.ForceNew {
				sessID = fmt.Sprintf("bot-%s-default", b.ID)
			} else if req.ForceNew {
				f.seq++
				sessID = fmt.Sprintf("bot-%s-new-%d", b.ID, f.seq)
			} else if req.ExistingSessionID != "" && strings.HasPrefix(req.ExistingSessionID, "bot-"+b.ID+"-") {
				sessID = req.ExistingSessionID
			}
			return BotSessionResult{BotID: b.ID, BotSlug: b.Slug, BotName: b.Name, SessionID: sessID}, nil
		}
	}
	return BotSessionResult{}, fmt.Errorf("bot %q not found", req.BotRef)
}

type fakeBindingConfig struct {
	defaultBot string
	mode       string
}

func (f fakeBindingConfig) DefaultBotBinding(_ string) (string, string) {
	return f.defaultBot, f.mode
}

func TestRouterBotBindingCommandsPerThreadAndFailClosed(t *testing.T) {
	ctx := context.Background()
	chStore := openChannelTestStore(t)
	allow := NewMemoryAllowlist(map[string][]string{"feishu": {"u1"}})
	chatB := &fakeChatBridge{}
	botB := &fakeBotBridge{
		bots: []BotSummary{
			{ID: "bot-exp", Slug: "exp", Name: "Exp Bot", Agent: "codex"},
			{ID: "bot-ops", Slug: "ops", Name: "Ops Bot", Agent: "claude"},
		},
		paused: map[string]bool{},
	}
	bindCfg := &fakeBindingConfig{defaultBot: "bot-exp", mode: BotSessionModePerThread}
	router := NewRouter(RouterOptions{
		Store:         chStore,
		Allowlist:     allow,
		Chat:          chatB,
		Bots:          botB,
		BindingConfig: bindCfg,
	})

	botsRes, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-bots", ThreadID: "th-1", SenderID: "u1", Text: "/bots",
	})
	if err != nil || !botsRes.Accepted || !strings.Contains(botsRes.ReplyText, "exp (Exp Bot)") ||
		!strings.Contains(botsRes.ReplyText, "[active]") {
		t.Fatalf("/bots reply = (%+v, %v)", botsRes, err)
	}

	if _, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-msg-1", ThreadID: "th-1", SenderID: "u1", Text: "check loss",
	}); err != nil {
		t.Fatalf("msg th-1: %v", err)
	}
	if _, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-msg-2", ThreadID: "th-2", SenderID: "u1", Text: "check gpu",
	}); err != nil {
		t.Fatalf("msg th-2: %v", err)
	}
	if len(chatB.forwarded) != 2 || chatB.forwarded[0].BotID != "bot-exp" || chatB.forwarded[1].BotID != "bot-exp" ||
		chatB.forwarded[0].ChatSessionID == chatB.forwarded[1].ChatSessionID {
		t.Fatalf("expected isolated per-thread bot sessions, got %+v", chatB.forwarded)
	}

	useRes, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-use", ThreadID: "th-2", SenderID: "u1", Text: "/bot use ops",
	})
	if err != nil || !strings.Contains(useRes.ReplyText, "Ops Bot") {
		t.Fatalf("/bot use ops = (%+v, %v)", useRes, err)
	}
	if _, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-msg-3", ThreadID: "th-2", SenderID: "u1", Text: "deploy status",
	}); err != nil {
		t.Fatalf("msg th-2 ops: %v", err)
	}
	if chatB.forwarded[2].BotID != "bot-ops" {
		t.Fatalf("expected th-2 routed to bot-ops, got %+v", chatB.forwarded[2])
	}

	newRes, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-new", ThreadID: "th-2", SenderID: "u1", Text: "/new",
	})
	if err != nil || !strings.Contains(newRes.ReplyText, "bot-bot-ops-new-1") {
		t.Fatalf("/new = (%+v, %v)", newRes, err)
	}

	botB.paused["bot-ops"] = true
	pausedRes, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-paused", ThreadID: "th-2", SenderID: "u1", Text: "hello paused",
	})
	if err != nil || !pausedRes.Accepted || !strings.Contains(pausedRes.ReplyText, "paused") {
		t.Fatalf("expected fail-closed paused reply, got (%+v, %v)", pausedRes, err)
	}
	if len(chatB.forwarded) != 3 {
		t.Fatalf("paused bot must not forward to ChatBridge, sent=%d", len(chatB.forwarded))
	}

	clearRes, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-clear", ThreadID: "th-2", SenderID: "u1", Text: "/bot clear",
	})
	if err != nil || !strings.Contains(clearRes.ReplyText, "bot-exp") {
		t.Fatalf("/bot clear = (%+v, %v)", clearRes, err)
	}
}

type fakeInspectableChatBridge struct {
	fakeChatBridge
	status     SessionRunStatus
	stopBusy   bool
	stoppedIDs []string
}

func (b *fakeInspectableChatBridge) SessionStatus(_ context.Context, _ string) (SessionRunStatus, error) {
	return b.status, nil
}

func (b *fakeInspectableChatBridge) StopSession(_ context.Context, sessionID string) (bool, error) {
	b.stoppedIDs = append(b.stoppedIDs, sessionID)
	was := b.stopBusy
	b.stopBusy = false
	return was, nil
}

func TestActiveReplyMetaStorePreservationAndStatusStopCommands(t *testing.T) {
	ctx := context.Background()
	store := openChannelTestStore(t)

	if err := store.UpsertChatBinding(ctx, ChatBinding{
		ChannelID:        "feishu",
		ExternalThreadID: "th-status-1",
		ChatSessionID:    "sess-live-1",
		SenderID:         "u1",
		Metadata:         json.RawMessage(`{"bot_id":"bot-1","bot_name":"Monitor"}`),
	}); err != nil {
		t.Fatalf("UpsertChatBinding initial: %v", err)
	}

	wantActive := &ActiveReplyMeta{
		ReplyID:     "reply-1",
		SessionID:   "sess-live-1",
		ExternalRef: json.RawMessage(`{"card_id":"c-9","sequence":2}`),
		OwnerPID:    12345,
		StartedAt:   "2026-12-30T00:00:00Z",
	}
	if err := store.SaveActiveReply(ctx, "feishu", "th-status-1", wantActive); err != nil {
		t.Fatalf("SaveActiveReply: %v", err)
	}

	if err := store.UpsertChatBinding(ctx, ChatBinding{
		ChannelID:        "feishu",
		ExternalThreadID: "th-status-1",
		ChatSessionID:    "sess-live-1",
		SenderID:         "u1",
		Metadata:         json.RawMessage(`{"bot_id":"bot-1","bot_name":"Monitor"}`),
	}); err != nil {
		t.Fatalf("UpsertChatBinding preserve: %v", err)
	}
	gotBind, err := store.GetChatBinding(ctx, "feishu", "th-status-1")
	if err != nil {
		t.Fatalf("GetChatBinding: %v", err)
	}
	gotActive := ParseActiveReplyMeta(gotBind.Metadata)
	if gotActive == nil || gotActive.ReplyID != "reply-1" || gotActive.OwnerPID != 12345 {
		t.Fatalf("active_reply lost across UpsertChatBinding: %+v (meta=%s)", gotActive, string(gotBind.Metadata))
	}

	if err := store.ClearActiveReplyIfMatch(ctx, "feishu", "th-status-1", "reply-other"); err != nil {
		t.Fatalf("ClearActiveReplyIfMatch mismatch: %v", err)
	}
	gotBind, _ = store.GetChatBinding(ctx, "feishu", "th-status-1")
	if ParseActiveReplyMeta(gotBind.Metadata) == nil {
		t.Fatal("mismatched ClearActiveReplyIfMatch must not remove active_reply")
	}
	if err := store.ClearActiveReplyIfMatch(ctx, "feishu", "th-status-1", "reply-1"); err != nil {
		t.Fatalf("ClearActiveReplyIfMatch exact: %v", err)
	}
	gotBind, _ = store.GetChatBinding(ctx, "feishu", "th-status-1")
	if ParseActiveReplyMeta(gotBind.Metadata) != nil {
		t.Fatalf("expected active_reply cleared, got %s", string(gotBind.Metadata))
	}

	now := time.Date(2026, 12, 30, 5, 50, 0, 0, time.UTC)
	chatB := &fakeInspectableChatBridge{
		status: SessionRunStatus{
			SessionID:      "sess-live-1",
			Running:        true,
			ActiveStep:     "Bash",
			ElapsedSec:     75,
			QueueCount:     1,
			PendingPrompts: 1,
			LastActivityAt: now.Add(-65 * time.Second),
			Stalled:        true,
			StalledSec:     65,
		},
		stopBusy: true,
	}
	router := NewRouter(RouterOptions{
		Store:     store,
		Allowlist: NewMemoryAllowlist(map[string][]string{"feishu": {"u1"}}),
		Chat:      chatB,
		Clock:     func() time.Time { return now },
	})

	statusRes, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-st-1", ThreadID: "th-status-1", SenderID: "u1", Text: "/status",
	})
	if err != nil || !statusRes.Accepted {
		t.Fatalf("/status = (%+v, %v)", statusRes, err)
	}
	for _, want := range []string{"STALLED 1m05s", "elapsed 1m15s", "step=Bash", "pending_approvals=1", "queue=1"} {
		if !strings.Contains(statusRes.ReplyText, want) {
			t.Fatalf("/status reply missing %q: %s", want, statusRes.ReplyText)
		}
	}

	stop1, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-stop-1", ThreadID: "th-status-1", SenderID: "u1", Text: "/stop",
	})
	if err != nil || !stop1.Accepted || !strings.Contains(stop1.ReplyText, "Stopped running task") {
		t.Fatalf("/stop busy = (%+v, %v)", stop1, err)
	}
	if len(chatB.stoppedIDs) != 1 || chatB.stoppedIDs[0] != "sess-live-1" {
		t.Fatalf("stoppedIDs = %v, want [sess-live-1]", chatB.stoppedIDs)
	}
	stop2, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID: "ev-stop-2", ThreadID: "th-status-1", SenderID: "u1", Text: "/stop",
	})
	if err != nil || !stop2.Accepted || !strings.Contains(stop2.ReplyText, "already idle") {
		t.Fatalf("/stop idle = (%+v, %v)", stop2, err)
	}
}

func TestRouterForwardsImageOnlyInboundMessageAndLargeFrameLimit(t *testing.T) {
	encodedMax := int64(base64.StdEncoding.EncodedLen(int(channelv1.MaxInboundTotalAttachmentBytes)))
	if encodedMax+1<<20 >= int64(channelv1.MaxChannelRPCFrameBytes) {
		t.Fatalf("MaxChannelRPCFrameBytes (%d) too small for max base64 attachments (%d)",
			channelv1.MaxChannelRPCFrameBytes, encodedMax)
	}

	ctx := context.Background()
	st := openChannelTestStore(t)
	chatB := &fakeChatBridge{}
	router := NewRouter(RouterOptions{
		Store:     st,
		Allowlist: NewMemoryAllowlist(map[string][]string{"feishu": {"u-img"}}),
		Chat:      chatB,
	})
	imgB64 := base64.StdEncoding.EncodeToString([]byte("fake-png-bytes"))
	res, err := router.HandleInboundMessage(ctx, "feishu", channelv1.InboundMessageParams{
		EventID:  "ev-img-only",
		ThreadID: "th-img-1",
		SenderID: "u-img",
		Text:     "",
		Attachments: []channelv1.InboundAttachment{{
			Name:       "img_v3_test.png",
			MimeType:   "image/png",
			DataBase64: imgB64,
			ByteLength: 14,
		}},
	})
	if err != nil || !res.Accepted {
		t.Fatalf("HandleInboundMessage(image-only) = (%+v, %v)", res, err)
	}
	chatB.mu.Lock()
	forwarded := slices.Clone(chatB.forwarded)
	chatB.mu.Unlock()
	if len(forwarded) != 1 || forwarded[0].Text != "" || len(forwarded[0].Attachments) != 1 ||
		forwarded[0].Attachments[0].Name != "img_v3_test.png" {
		t.Fatalf("forwarded chat request mismatch: %+v", forwarded)
	}
}
