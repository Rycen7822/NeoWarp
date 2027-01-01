package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type testChannelSealer struct{}

func (testChannelSealer) Available() bool { return true }

func (testChannelSealer) Seal(plain []byte) ([]byte, error) {
	out := make([]byte, len(plain))
	for i, b := range plain {
		out[i] = b ^ 0x5A
	}
	return out, nil
}

func (testChannelSealer) Unseal(ciphertext []byte) ([]byte, error) {
	return testChannelSealer{}.Seal(ciphertext)
}

func TestChannelDaemonRPCsPreviewOfflineAndDrainShutdown(t *testing.T) {
	if os.Getenv("NEOWARP_DAEMON_MOCK_CHANNEL") == "1" {
		runDaemonMockChannelHelper()
		return
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	shutdownMarker := filepath.Join(dataDir, "channel-shutdown.marker")

	channelsDir := channels.PluginDir(dataDir)
	if err := os.MkdirAll(channelsDir, 0o755); err != nil {
		t.Fatalf("mkdir channels.d: %v", err)
	}
	manifest := channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "mockbot",
		DisplayName:     "Mock Channel Bot",
		Command:         exe,
		Args:            []string{"-test.run=TestChannelDaemonRPCsPreviewOfflineAndDrainShutdown"},
		Env: map[string]string{
			"NEOWARP_DAEMON_MOCK_CHANNEL": "1",
			"NEOWARP_SHUTDOWN_MARKER":     shutdownMarker,
		},
		Capabilities: channelv1.Capabilities{RealtimeSurface: true, NativeChart: true, StreamingChat: true},
		Limits:       channelv1.Limits{MinUpdateIntervalMs: 3000, MaxChartPoints: 120},
		ConfigSchema: []channelv1.ConfigField{
			{Key: "endpoint", Type: channelv1.ConfigFieldString, Required: true},
			{Key: "api_secret", Type: channelv1.ConfigFieldSecret, Required: true},
		},
	}
	rawManifest, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(channelsDir, "mockbot.json"), rawManifest, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	if _, err := bothome.PinBoard(dataDir, bothome.BoardRecord{
		ID:           "board-rpc-1",
		Title:        "Daemon Board",
		OpenUISource: `root = Card("Daemon Board", [Stat("Epoch", 3)])`,
	}); err != nil {
		t.Fatalf("PinBoard: %v", err)
	}

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir}, nil, nil, daemonOptions{
		ChannelSecretSealer: testChannelSealer{},
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)

	listRaw, err := d.handleChannelList(ctx, nil)
	if err != nil {
		t.Fatalf("channel.list: %v", err)
	}
	listRes := listRaw.(rpcv1.ChannelListResult)
	if len(listRes.Channels) != 1 || listRes.Channels[0].ID != "mockbot" {
		t.Fatalf("channel.list = %+v, want [mockbot]", listRes)
	}

	testParams, _ := json.Marshal(rpcv1.ChannelTestParams{
		ChannelID: "mockbot",
		Settings:  map[string]any{"endpoint": "https://example.invalid"},
		Secrets:   map[string]string{"api_secret": "s-1"},
	})
	testRaw, err := d.handleChannelTest(ctx, testParams)
	if err != nil {
		t.Fatalf("channel.test: %v", err)
	}
	testRes := testRaw.(rpcv1.ChannelTestResult)
	if !testRes.OK || testRes.LatencyMs <= 0 {
		t.Fatalf("channel.test = %+v, want ok", testRes)
	}

	cfgParams, _ := json.Marshal(rpcv1.ChannelConfigureParams{
		ChannelID:      "mockbot",
		Enabled:        true,
		Settings:       map[string]any{"endpoint": "https://example.invalid", "api_secret": "should-be-stripped"},
		Secrets:        map[string]string{"api_secret": "sealed-secret-xyz"},
		AllowedSenders: []string{"owner-1"},
	})
	cfgRaw, err := d.handleChannelConfigure(ctx, cfgParams)
	if err != nil {
		t.Fatalf("channel.configure: %v", err)
	}
	cfgRes := cfgRaw.(rpcv1.ChannelConfigureResult)
	if !cfgRes.OK || cfgRes.State != string(channelv1.StateConnected) {
		t.Fatalf("channel.configure = %+v, want connected", cfgRes)
	}

	settingsBytes, err := os.ReadFile(filepath.Join(dataDir, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if strings.Contains(string(settingsBytes), "sealed-secret-xyz") || strings.Contains(string(settingsBytes), "should-be-stripped") {
		t.Fatal("secret leaked into settings.json")
	}

	pairParams, _ := json.Marshal(rpcv1.ChannelPairingCreateParams{ChannelID: "mockbot"})
	pairRaw, err := d.handleChannelPairingCreate(ctx, pairParams)
	if err != nil {
		t.Fatalf("channel.pairing.create: %v", err)
	}
	pairRes := pairRaw.(rpcv1.ChannelPairingCreateResult)
	if len(pairRes.Code) != 6 || pairRes.ExpiresAt == "" {
		t.Fatalf("channel.pairing.create = %+v", pairRes)
	}

	watchStartParams, _ := json.Marshal(rpcv1.ChannelWatchStartParams{
		ChannelID:        "mockbot",
		SourceKind:       "board",
		SourceID:         "board-rpc-1",
		ExternalThreadID: "thread-rpc-1",
		RefreshSec:       4,
	})
	wsRaw, err := d.handleChannelWatchStart(ctx, watchStartParams)
	if err != nil {
		t.Fatalf("channel.watch.start: %v", err)
	}
	wsRes := wsRaw.(rpcv1.ChannelWatchStartResult)
	if wsRes.WatchID == "" || !wsRes.Active {
		t.Fatalf("channel.watch.start = %+v", wsRes)
	}

	wlParams, _ := json.Marshal(rpcv1.ChannelWatchListParams{ChannelID: "mockbot", SourceKind: "board", SourceID: "board-rpc-1"})
	wlRaw, err := d.handleChannelWatchList(ctx, wlParams)
	if err != nil {
		t.Fatalf("channel.watch.list: %v", err)
	}
	wlRes := wlRaw.(rpcv1.ChannelWatchListResult)
	if len(wlRes.Watches) != 1 || wlRes.Watches[0].WatchID != wsRes.WatchID {
		t.Fatalf("channel.watch.list = %+v", wlRes)
	}

	prevRes, err := daemonPreviewCapturer{d: d}.CapturePreview(ctx, channelv1.CapturePreviewParams{
		Kind:   "svg",
		Source: "<svg/>",
	})
	if err != nil || prevRes.Available {
		t.Fatalf("offline CapturePreview = (%+v, %v), want available=false gracefully", prevRes, err)
	}

	var capCalled atomic.Int32
	d.opts.UIExecutor = control.UIActionExecutorFunc(func(_ context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
		if req.Kind == control.UIActionPreviewCapture {
			capCalled.Add(1)
			return control.UIActionReceipt{CapturePNGBase64: "iVBORw0KGgo=", CaptureWidth: 320, CaptureHeight: 180}, nil
		}
		return control.UIActionReceipt{}, nil
	})
	onRes, err := daemonPreviewCapturer{d: d}.CapturePreview(ctx, channelv1.CapturePreviewParams{
		Kind:   "svg",
		Source: "<svg/>",
		Theme:  "dark",
	})
	if err != nil || !onRes.Available || onRes.PNGBase64 != "iVBORw0KGgo=" || capCalled.Load() != 1 {
		t.Fatalf("online CapturePreview = (%+v, %v) calls=%d", onRes, err, capCalled.Load())
	}

	stopParams, _ := json.Marshal(rpcv1.ChannelWatchStopParams{WatchID: wsRes.WatchID})
	stopRaw, err := d.handleChannelWatchStop(ctx, stopParams)
	if err != nil {
		t.Fatalf("channel.watch.stop: %v", err)
	}
	stopRes := stopRaw.(rpcv1.ChannelWatchStopResult)
	if !stopRes.OK || stopRes.Stopped != 1 {
		t.Fatalf("channel.watch.stop = %+v", stopRes)
	}

	drainRaw, err := d.handleDaemonDrain(ctx, json.RawMessage(`{"timeout_ms":3000}`))
	if err != nil {
		t.Fatalf("daemon.drain: %v", err)
	}
	drainRes := drainRaw.(rpcv1.DaemonDrainResult)
	if !drainRes.DrainedCleanly {
		t.Fatalf("daemon.drain = %+v", drainRes)
	}
	if _, statErr := os.Stat(shutdownMarker); statErr != nil {
		t.Fatalf("expected channel.shutdown before drain finished (marker missing): %v", statErr)
	}
}

func runDaemonMockChannelHelper() {
	marker := os.Getenv("NEOWARP_SHUTDOWN_MARKER")
	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(os.Stdin, os.Stdout, nil, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, rawParams json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case channelv1.MethodChannelInitialize:
				return channelv1.InitializeResult{ProtocolVersion: 1, PluginID: "mockbot", PluginVersion: "1.0.0"}, nil
			case channelv1.MethodChannelConfigure:
				_ = peer.Notify(channelv1.NotificationChannelStatus, channelv1.ChannelStatusNotification{
					State:     channelv1.StateConnected,
					LatencyMs: 7,
					Details:   "connected",
				})
				return channelv1.ConfigureResult{OK: true, State: channelv1.StateConnected}, nil
			case channelv1.MethodChannelTest:
				return channelv1.TestResult{OK: true, LatencyMs: 5, Message: "ok"}, nil
			case channelv1.MethodSurfacePublish:
				return channelv1.SurfacePublishResult{ExternalRef: json.RawMessage(`{"card_id":"c-1","sequence":0}`)}, nil
			case channelv1.MethodSurfaceUpdate:
				return channelv1.SurfaceUpdateResult{ExternalRef: json.RawMessage(`{"card_id":"c-1","sequence":1}`)}, nil
			case channelv1.MethodApprovalPrompt:
				if apFile := os.Getenv("NEOWARP_APPROVAL_PROMPT_FILE"); apFile != "" {
					_ = os.WriteFile(apFile, rawParams, 0o600)
				}
				return channelv1.ApprovalPromptResult{ExternalRef: json.RawMessage(`{"card_id":"appr-card-1"}`)}, nil
			case channelv1.MethodChatReply:
				if failMarker := os.Getenv("NEOWARP_CHAT_REPLY_FAIL_MARKER"); failMarker != "" {
					if _, err := os.Stat(failMarker); err == nil {
						return nil, &jsonlrpc.RPCError{Code: -32002, Message: "simulated network down"}
					}
				}
				if repFile := os.Getenv("NEOWARP_CHAT_REPLY_FILE"); repFile != "" {
					_ = os.WriteFile(repFile, rawParams, 0o600)
				}
				if logFile := os.Getenv("NEOWARP_CHAT_REPLY_LOG"); logFile != "" {
					if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
						_, _ = f.Write(append(rawParams, '\n'))
						_ = f.Close()
					}
				}
				return channelv1.ChatReplyResult{ExternalRef: json.RawMessage(`{"card_id":"reply-card-1","sequence":1}`)}, nil
			case channelv1.MethodChannelShutdown:
				if marker != "" {
					_ = os.WriteFile(marker, []byte("shutdown\n"), 0o600)
				}
				go func() {
					time.Sleep(10 * time.Millisecond)
					os.Exit(0)
				}()
				return channelv1.ShutdownResult{OK: true}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: -32601, Message: "unknown method"}
			}
		},
	})
	peer.Start()
	<-peer.Done()
	os.Exit(0)
}

func TestChannelBotBindingAndProactiveApprovalPush(t *testing.T) {
	if os.Getenv("NEOWARP_DAEMON_MOCK_CHANNEL") == "1" {
		runDaemonMockChannelHelper()
		return
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	approvalPromptFile := filepath.Join(dataDir, "approval-prompt.json")

	channelsDir := channels.PluginDir(dataDir)
	if err := os.MkdirAll(channelsDir, 0o755); err != nil {
		t.Fatalf("mkdir channels.d: %v", err)
	}
	manifest := channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "mockbot",
		DisplayName:     "Mock Channel Bot",
		Command:         exe,
		Args:            []string{"-test.run=TestChannelBotBindingAndProactiveApprovalPush"},
		Env: map[string]string{
			"NEOWARP_DAEMON_MOCK_CHANNEL":  "1",
			"NEOWARP_APPROVAL_PROMPT_FILE": approvalPromptFile,
		},
		Capabilities: channelv1.Capabilities{ApprovalCard: true, StreamingChat: true},
		Limits:       channelv1.Limits{MinUpdateIntervalMs: 3000},
	}
	rawManifest, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(channelsDir, "mockbot.json"), rawManifest, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir}, nil, nil, daemonOptions{
		ChannelSecretSealer: testChannelSealer{},
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)

	botSvc, err := d.ensureBotsService(ctx)
	if err != nil {
		t.Fatalf("ensureBotsService: %v", err)
	}
	botRec, err := botSvc.CreateBot(ctx, rpcv1.BotCreateParams{
		Slug:  "exp-monitor",
		Name:  "Exp Monitor",
		Agent: "codex",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	defaultBotID := botRec.ID
	cfgParams, _ := json.Marshal(rpcv1.ChannelConfigureParams{
		ChannelID:           "mockbot",
		Enabled:             true,
		AllowedSenders:      []string{"owner-1"},
		DefaultBotID:        &defaultBotID,
		BotSessionMode:      config.ChannelBotSessionPerThread,
		ReplyTimeoutMinutes: 45,
	})
	if _, err := d.handleChannelConfigure(ctx, cfgParams); err != nil {
		t.Fatalf("channel.configure: %v", err)
	}

	listRaw, err := d.handleChannelList(ctx, nil)
	if err != nil {
		t.Fatalf("channel.list: %v", err)
	}
	listRes := listRaw.(rpcv1.ChannelListResult)
	if len(listRes.Channels) != 1 || listRes.Channels[0].DefaultBotID != botRec.ID ||
		listRes.Channels[0].BotSessionMode != config.ChannelBotSessionPerThread ||
		listRes.Channels[0].ReplyTimeoutMinutes != 45 {
		t.Fatalf("channel.list bot binding = %+v", listRes.Channels)
	}
	if got := d.channelReplyStreamTimeout(ctx, "mockbot"); got != 45*time.Minute {
		t.Fatalf("channelReplyStreamTimeout(mockbot) = %v, want 45m", got)
	}

	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		t.Fatalf("ensureChannelsRuntime: %v", err)
	}
	sess1, err := rt.botBridge.EnsureBotSession(ctx, channels.BotSessionRequest{
		ChannelID:        "mockbot",
		ExternalThreadID: "chat-win-1",
		BotRef:           "exp-monitor",
		SessionMode:      channels.BotSessionModePerThread,
	})
	if err != nil || !strings.HasPrefix(sess1.SessionID, "bot-"+botRec.ID+"-ch-") {
		t.Fatalf("per_thread EnsureBotSession = (%+v, %v)", sess1, err)
	}
	sessReused, err := rt.botBridge.EnsureBotSession(ctx, channels.BotSessionRequest{
		ChannelID:         "mockbot",
		ExternalThreadID:  "chat-win-1",
		BotRef:            "exp-monitor",
		SessionMode:       channels.BotSessionModePerThread,
		ExistingSessionID: sess1.SessionID,
	})
	if err != nil || sessReused.SessionID != sess1.SessionID {
		t.Fatalf("EnsureBotSession reuse open session = (%+v, %v), want %q", sessReused, err, sess1.SessionID)
	}
	useRes, err := rt.router.HandleInboundMessage(ctx, "mockbot", channelv1.InboundMessageParams{
		EventID: "ev-bind-bot-1", ThreadID: "chat-win-1", SenderID: "owner-1", Text: "/bot use Exp Monitor",
	})
	if err != nil || !useRes.Accepted || !strings.Contains(useRes.ReplyText, "Exp Monitor") {
		t.Fatalf("/bot use by name = (%+v, %v)", useRes, err)
	}
	msgRes, err := rt.router.HandleInboundMessage(ctx, "mockbot", channelv1.InboundMessageParams{
		EventID: "ev-msg-bot-1", ThreadID: "chat-win-1", SenderID: "owner-1", Text: "hello bound bot",
	})
	if err != nil || !msgRes.Accepted || msgRes.Error != "" {
		t.Fatalf("inbound message to bound bot session = (%+v, %v)", msgRes, err)
	}
	bind1, err := rt.store.GetChatBinding(ctx, "mockbot", "chat-win-1")
	if err != nil || bind1.ChatSessionID != sess1.SessionID {
		t.Fatalf("chat-win-1 binding = (%+v, %v), want %q", bind1, err, sess1.SessionID)
	}
	chatSvc, err := d.ensureChatService(ctx)
	if err != nil {
		t.Fatalf("ensureChatService: %v", err)
	}
	hist, err := chatSvc.HistoryPage(ctx, chat.HistoryPageRequest{SessionID: bind1.ChatSessionID, Limit: 10})
	if err != nil || len(hist.Items) == 0 {
		t.Fatalf("expected persisted user message in bound bot session %s, got items=%d err=%v", bind1.ChatSessionID, len(hist.Items), err)
	}
	sessHome, err := rt.botBridge.EnsureBotSession(ctx, channels.BotSessionRequest{
		ChannelID:        "mockbot",
		ExternalThreadID: "chat-win-1",
		BotRef:           "exp-monitor",
		SessionMode:      channels.BotSessionModeHome,
	})
	if err != nil || sessHome.SessionID != "bot-"+botRec.ID+"-default" {
		t.Fatalf("home EnsureBotSession = (%+v, %v)", sessHome, err)
	}

	if err := rt.store.UpsertChatBinding(ctx, channels.ChatBinding{
		ChannelID:        "mockbot",
		ExternalThreadID: "chat-win-1",
		ChatSessionID:    sess1.SessionID,
		SenderID:         "owner-1",
	}); err != nil {
		t.Fatalf("UpsertChatBinding: %v", err)
	}

	dec, err := d.policyEngine().EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    "appr-bot-push-1",
		RunID:        "run-bot-1",
		BotID:        botRec.ID,
		Initiator:    policy.InitiatorPerson,
		Action:       policy.ActionPushDefaultBranch,
		WorktreeRoot: "/repo",
		PlanDigest:   "plan-1",
		PlanMaxLevel: policy.LevelL3,
		RequestedAt:  time.Now().UTC(),
	}, nil, policy.ApprovalPreview{Summary: "Push experimental branch", CommandPreview: "git push origin main"})
	if err != nil || dec.Outcome != policy.DecisionRequireApproval {
		t.Fatalf("EvaluateWithPreview = (%+v, %v)", dec, err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var rawPrompt []byte
	for time.Now().Before(deadline) {
		if data, rerr := os.ReadFile(approvalPromptFile); rerr == nil && len(data) > 0 {
			rawPrompt = data
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(rawPrompt) == 0 {
		t.Fatal("timed out waiting for proactive approval.prompt delivery to bound channel")
	}
	var sentPrompt channelv1.ApprovalPromptParams
	if err := json.Unmarshal(rawPrompt, &sentPrompt); err != nil {
		t.Fatalf("unmarshal approval prompt: %v", err)
	}
	if sentPrompt.ApprovalID != "appr-bot-push-1" || sentPrompt.ExternalThreadID != "chat-win-1" ||
		sentPrompt.RiskLevel != "high" || !strings.Contains(sentPrompt.Title, "Exp Monitor") {
		t.Fatalf("unexpected proactive approval prompt: %+v", sentPrompt)
	}

	step1, err := rt.router.HandleInboundAction(ctx, "mockbot", channelv1.InboundActionParams{
		EventID:  "act-appr-1",
		SenderID: "owner-1",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-bot-push-1"},
	})
	if err != nil || !step1.NeedsConfirm || step1.ConfirmToken == "" {
		t.Fatalf("expected 2-step confirmation for approval.approve, got (%+v, %v)", step1, err)
	}
	step2, err := rt.router.HandleInboundAction(ctx, "mockbot", channelv1.InboundActionParams{
		EventID:  "act-appr-2",
		SenderID: "owner-1",
		ActionID: "approval.approve",
		Params:   map[string]any{"approval_id": "appr-bot-push-1", "confirm_token": step1.ConfirmToken},
	})
	if err != nil || !step2.OK {
		t.Fatalf("confirm approval.approve = (%+v, %v)", step2, err)
	}
	if got, ok := d.policyEngine().GetApproval("appr-bot-push-1"); !ok || got.Status != policy.ApprovalApproved {
		t.Fatalf("policy approval status = (%+v, %v), want approved", got, ok)
	}
}

func TestChannelReplyRelaysToNewPrimaryDuringHandoffDrain(t *testing.T) {
	if os.Getenv("NEOWARP_DAEMON_MOCK_CHANNEL") == "1" {
		runDaemonMockChannelHelper()
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	setupDaemonWithMockChannel := func(replyFile string) (*Daemon, string) {
		dir := t.TempDir()
		chDir := channels.PluginDir(dir)
		if err := os.MkdirAll(chDir, 0o755); err != nil {
			t.Fatalf("mkdir channels.d: %v", err)
		}
		manifest := channelv1.Manifest{
			ProtocolVersion: 1,
			ID:              "mockbot",
			DisplayName:     "Mock Channel Bot",
			Command:         exe,
			Args:            []string{"-test.run=TestChannelReplyRelaysToNewPrimaryDuringHandoffDrain"},
			Env: map[string]string{
				"NEOWARP_DAEMON_MOCK_CHANNEL": "1",
				"NEOWARP_CHAT_REPLY_FILE":     replyFile,
			},
			Capabilities: channelv1.Capabilities{StreamingChat: true},
		}
		raw, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(chDir, "mockbot.json"), raw, 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		d, err := newDaemonWithOptions(ctx, Config{DataDir: dir}, nil, nil, daemonOptions{})
		if err != nil {
			t.Fatalf("newDaemonWithOptions: %v", err)
		}
		t.Cleanup(d.Close)
		cfgParams, _ := json.Marshal(rpcv1.ChannelConfigureParams{
			ChannelID:      "mockbot",
			Enabled:        true,
			AllowedSenders: []string{"owner-1"},
		})
		if _, err := d.handleChannelConfigure(ctx, cfgParams); err != nil {
			t.Fatalf("channel.configure: %v", err)
		}
		return d, dir
	}

	v1ReplyFile := filepath.Join(t.TempDir(), "v1-reply.json")
	v2ReplyFile := filepath.Join(t.TempDir(), "v2-reply.json")
	d1, _ := setupDaemonWithMockChannel(v1ReplyFile)
	d2, d2Dir := setupDaemonWithMockChannel(v2ReplyFile)

	v2EP, err := ipc.DefaultEndpoint(d2Dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint d2: %v", err)
	}
	v2Ln, err := ipc.Listen(v2EP)
	if err != nil {
		t.Fatalf("Listen d2: %v", err)
	}
	serveCtx, serveCancel := context.WithCancel(ctx)
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = d2.server.Serve(serveCtx, v2Ln)
	}()
	t.Cleanup(func() {
		serveCancel()
		_ = v2Ln.Close()
		<-serveDone
	})

	d1.channelRelayEP = v2EP
	chatSvc, err := d1.ensureChatService(ctx)
	if err != nil {
		t.Fatalf("ensureChatService d1: %v", err)
	}
	if _, err := chatSvc.CreateSession(ctx, chat.CreateSessionRequest{
		ID:           "s-handoff-reply",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rt1 := d1.currentChannelsRuntime()
	st := newChannelReplyStreamer(d1, rt1.host, chatSvc, "s-handoff-reply", "sub-hr-1", "reply-hr-1", "mockbot", "th-feishu-1", "")
	st.Start()

	d1.handoffDraining.Store(true)
	d1.shutdownChannels(ctx)

	st.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: true,
		Items: []chatjournal.WireItem{{
			ItemID:         "asst-1",
			Kind:           chatjournal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "completed",
			Text:           "completed answer after hot reload",
		}},
	})
	st.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: false,
	})

	deadline := time.Now().Add(6 * time.Second)
	var rawReply []byte
	for time.Now().Before(deadline) {
		if data, rerr := os.ReadFile(v2ReplyFile); rerr == nil && len(data) > 0 {
			rawReply = data
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(rawReply) == 0 {
		t.Fatal("timed out waiting for v2 primary daemon to receive relayed chat.reply after v1 handoff drain")
	}
	var got channelv1.ChatReplyParams
	if err := json.Unmarshal(rawReply, &got); err != nil {
		t.Fatalf("unmarshal relayed chat.reply: %v", err)
	}
	if got.Phase != channelv1.ChatReplyFinish || got.ExternalThreadID != "th-feishu-1" ||
		got.Text != "completed answer after hot reload" {
		t.Fatalf("unexpected relayed chat.reply: %+v", got)
	}
	if _, statErr := os.Stat(v1ReplyFile); statErr == nil {
		t.Fatal("closed v1 channel plugin must not receive reply during handoff drain")
	}
	inflightDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(inflightDeadline) {
		d1.handoffMu.Lock()
		in := d1.handoffInflight
		d1.handoffMu.Unlock()
		if in == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	d1.handoffMu.Lock()
	defer d1.handoffMu.Unlock()
	if d1.handoffInflight != 0 {
		t.Fatalf("d1.handoffInflight = %d after reply delivery, want 0", d1.handoffInflight)
	}
}

func readNDJSONChatReplies(path string) []channelv1.ChatReplyParams {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []channelv1.ChatReplyParams
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item channelv1.ChatReplyParams
		if json.Unmarshal([]byte(line), &item) == nil {
			out = append(out, item)
		}
	}
	return out
}

func waitChatReplyMatch(
	t *testing.T,
	logPath string,
	timeout time.Duration,
	desc string,
	pred func(channelv1.ChatReplyParams) bool,
) channelv1.ChatReplyParams {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, item := range readNDJSONChatReplies(logPath) {
			if pred(item) {
				return item
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; got replies=%+v", desc, readNDJSONChatReplies(logPath))
	return channelv1.ChatReplyParams{}
}

func TestChannelReplyHeartbeatStallErrorsAndCrashRecovery(t *testing.T) {
	if os.Getenv("NEOWARP_DAEMON_MOCK_CHANNEL") == "1" {
		runDaemonMockChannelHelper()
		return
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	replyLog := filepath.Join(t.TempDir(), "replies.ndjson")
	failMarker := filepath.Join(t.TempDir(), "fail-network.marker")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	chDir := channels.PluginDir(dataDir)
	if err := os.MkdirAll(chDir, 0o755); err != nil {
		t.Fatalf("mkdir channels.d: %v", err)
	}
	manifest := channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "mockbot",
		DisplayName:     "Mock Channel Bot",
		Command:         exe,
		Args:            []string{"-test.run=TestChannelReplyHeartbeatStallErrorsAndCrashRecovery"},
		Env: map[string]string{
			"NEOWARP_DAEMON_MOCK_CHANNEL":    "1",
			"NEOWARP_CHAT_REPLY_LOG":         replyLog,
			"NEOWARP_CHAT_REPLY_FAIL_MARKER": failMarker,
		},
		Capabilities: channelv1.Capabilities{StreamingChat: true},
	}
	rawM, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(chDir, "mockbot.json"), rawM, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir}, nil, nil, daemonOptions{
		ChannelSecretSealer: testChannelSealer{},
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)

	cfgParams, _ := json.Marshal(rpcv1.ChannelConfigureParams{
		ChannelID:      "mockbot",
		Enabled:        true,
		AllowedSenders: []string{"owner-1"},
	})
	if _, err := d.handleChannelConfigure(ctx, cfgParams); err != nil {
		t.Fatalf("channel.configure: %v", err)
	}
	rt := d.currentChannelsRuntime()
	chatSvc, err := d.ensureChatService(ctx)
	if err != nil {
		t.Fatalf("ensureChatService: %v", err)
	}
	if _, err := chatSvc.CreateSession(ctx, chat.CreateSessionRequest{
		ID:           "s-obs-1",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	st1 := newChannelReplyStreamerWithOptions(
		d, rt.host, chatSvc, "s-obs-1", "sub-obs-1", "reply-obs-1", "mockbot", "th-obs-1", "",
		channelReplyStreamerOptions{
			interactive:       true,
			heartbeatInterval: 45 * time.Millisecond,
			stallThreshold:    110 * time.Millisecond,
			flushInterval:     30 * time.Millisecond,
		},
	)
	st1.Start()
	st1.SetSubmission("u-1", false, 0)

	waitChatReplyMatch(t, replyLog, 3*time.Second, "immediate start card", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-1" && r.Phase == channelv1.ChatReplyStart && strings.Contains(r.Text, "已收到消息")
	})

	st1.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: true,
		Items: []chatjournal.WireItem{{
			ItemID:         "tc-1",
			Kind:           chatjournal.ItemKindToolCall,
			LifecycleState: "running",
			ToolName:       "Bash",
			FilePath:       "/tmp/run.sh",
		}},
	})
	waitChatReplyMatch(t, replyLog, 3*time.Second, "tool activity delta", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-1" && r.Phase == channelv1.ChatReplyDelta &&
			strings.Contains(r.Text, "正在执行：Bash (run.sh)")
	})

	waitChatReplyMatch(t, replyLog, 3*time.Second, "stall warning heartbeat", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-1" && r.Phase == channelv1.ChatReplyDelta &&
			strings.Contains(r.Text, "无新进展") && strings.Contains(r.Text, "/stop")
	})

	if err := rt.store.UpsertChatBinding(ctx, channels.ChatBinding{
		ChannelID:        "mockbot",
		ExternalThreadID: "th-obs-1",
		ChatSessionID:    "s-obs-1",
		SenderID:         "owner-1",
	}); err != nil {
		t.Fatalf("UpsertChatBinding: %v", err)
	}
	statusRes, err := rt.router.HandleInboundMessage(ctx, "mockbot", channelv1.InboundMessageParams{
		EventID: "ev-obs-status", ThreadID: "th-obs-1", SenderID: "owner-1", Text: "/status",
	})
	if err != nil || !strings.Contains(statusRes.ReplyText, "running") || !strings.Contains(statusRes.ReplyText, "Bash (run.sh)") {
		t.Fatalf("live /status = (%+v, %v)", statusRes, err)
	}

	st1.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: false,
		Items: []chatjournal.WireItem{
			{ItemID: "a-1", Kind: chatjournal.ItemKindMessage, Role: "assistant", LifecycleState: "completed", Text: "all done"},
			{ItemID: "t-1", Kind: chatjournal.ItemKindTurn, LifecycleState: "completed"},
		},
	})
	waitChatReplyMatch(t, replyLog, 3*time.Second, "clean finish reply", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-1" && r.Phase == channelv1.ChatReplyFinish && r.Text == "all done"
	})
	bindAfter, err := rt.store.GetChatBinding(ctx, "mockbot", "th-obs-1")
	if err != nil || channels.ParseActiveReplyMeta(bindAfter.Metadata) != nil {
		t.Fatalf("active_reply should be cleared after finish, got %s err=%v", string(bindAfter.Metadata), err)
	}

	stErr := newChannelReplyStreamerWithOptions(
		d, rt.host, chatSvc, "s-obs-1", "sub-obs-err", "reply-obs-err", "mockbot", "th-obs-1", "",
		channelReplyStreamerOptions{interactive: true, flushInterval: 30 * time.Millisecond},
	)
	stErr.Start()
	stErr.SetSubmission("u-2", false, 0)
	stErr.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: false,
		Items: []chatjournal.WireItem{
			{ItemID: "st-fail", Kind: chatjournal.ItemKindStatus, Role: "system", LifecycleState: "failed", Text: "upstream 503"},
			{ItemID: "t-fail", Kind: chatjournal.ItemKindTurn, LifecycleState: "failed"},
		},
	})
	waitChatReplyMatch(t, replyLog, 3*time.Second, "zero-text failure error", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-err" && r.Phase == channelv1.ChatReplyError && strings.Contains(r.Error, "upstream 503")
	})

	stTimeout := newChannelReplyStreamerWithOptions(
		d, rt.host, chatSvc, "s-obs-1", "sub-obs-to", "reply-obs-to", "mockbot", "th-obs-1", "",
		channelReplyStreamerOptions{
			interactive:       true,
			streamTimeout:     90 * time.Millisecond,
			heartbeatInterval: 200 * time.Millisecond,
			flushInterval:     30 * time.Millisecond,
		},
	)
	stTimeout.Start()
	stTimeout.SetSubmission("u-3", false, 0)
	waitChatReplyMatch(t, replyLog, 3*time.Second, "timeout error", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-to" && r.Phase == channelv1.ChatReplyError && strings.Contains(r.Error, "执行超时")
	})

	stQueued := newChannelReplyStreamerWithOptions(
		d, rt.host, chatSvc, "s-obs-1", "sub-obs-q", "reply-obs-q", "mockbot", "th-obs-1", "",
		channelReplyStreamerOptions{interactive: true, flushInterval: 30 * time.Millisecond},
	)
	stQueued.Start()
	stQueued.SetSubmission("u-q-2", true, 1)
	waitChatReplyMatch(t, replyLog, 3*time.Second, "queued status card", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-q" && r.Phase == channelv1.ChatReplyStart && strings.Contains(r.Text, "已排入队列（第 1 位）")
	})
	stQueued.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: false,
		Items: []chatjournal.WireItem{
			{ItemID: "prev-a", Kind: chatjournal.ItemKindMessage, Role: "assistant", Text: "old turn output"},
			{ItemID: "prev-t", Kind: chatjournal.ItemKindTurn, LifecycleState: "completed"},
		},
	})
	stQueued.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: true,
		Items: []chatjournal.WireItem{
			{ItemID: "u-q-2", Kind: chatjournal.ItemKindMessage, Role: "user", Text: "queued prompt"},
		},
	})
	stQueued.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: false,
		Items: []chatjournal.WireItem{
			{ItemID: "a-q-2", Kind: chatjournal.ItemKindMessage, Role: "assistant", Text: "second turn output"},
			{ItemID: "t-q-2", Kind: chatjournal.ItemKindTurn, LifecycleState: "completed"},
		},
	})
	waitChatReplyMatch(t, replyLog, 3*time.Second, "queued turn finish", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-q" && r.Phase == channelv1.ChatReplyFinish && r.Text == "second turn output"
	})

	if err := os.WriteFile(failMarker, []byte("down"), 0o600); err != nil {
		t.Fatalf("write failMarker: %v", err)
	}
	rt.enqueuePendingReply("mockbot", channelv1.ChatReplyParams{
		ReplyID:          "reply-pend-1",
		ExternalThreadID: "th-obs-1",
		Phase:            channelv1.ChatReplyFinish,
		Text:             "recovered after reconnect",
	})
	d.flushPendingChannelReplies(rt, "mockbot")
	for _, r := range readNDJSONChatReplies(replyLog) {
		if r.ReplyID == "reply-pend-1" {
			t.Fatal("pending reply must remain queued while network is down")
		}
	}
	_ = os.Remove(failMarker)

	rt.isProcessAlive = func(pid int) bool { return pid == 88881 }
	if err := rt.store.SaveActiveReply(ctx, "mockbot", "th-live-handoff", &channels.ActiveReplyMeta{
		ReplyID:     "reply-live-v1",
		SessionID:   "s-live-v1",
		ExternalRef: json.RawMessage(`{"card_id":"c-live","sequence":1}`),
		OwnerPID:    88881,
	}); err != nil {
		t.Fatalf("SaveActiveReply live: %v", err)
	}
	if err := rt.store.SaveActiveReply(ctx, "mockbot", "th-crashed-orphan", &channels.ActiveReplyMeta{
		ReplyID:     "reply-dead-v1",
		SessionID:   "s-dead-v1",
		ExternalRef: json.RawMessage(`{"card_id":"c-dead","sequence":2}`),
		OwnerPID:    88882,
	}); err != nil {
		t.Fatalf("SaveActiveReply dead: %v", err)
	}

	d.onChannelConnected(rt, "mockbot")

	waitChatReplyMatch(t, replyLog, 3*time.Second, "flushed pending terminal reply", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-pend-1" && r.Phase == channelv1.ChatReplyFinish && r.Text == "recovered after reconnect"
	})
	waitChatReplyMatch(t, replyLog, 3*time.Second, "reconciled orphan error", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-dead-v1" && r.Phase == channelv1.ChatReplyError && strings.Contains(r.Error, "服务已重启或异常中断")
	})

	liveBind, err := rt.store.GetChatBinding(ctx, "mockbot", "th-live-handoff")
	if err != nil || channels.ParseActiveReplyMeta(liveBind.Metadata) == nil {
		t.Fatalf("live foreign PID active_reply must be preserved during hot-reload, got %s err=%v", string(liveBind.Metadata), err)
	}
	deadBind, err := rt.store.GetChatBinding(ctx, "mockbot", "th-crashed-orphan")
	if err != nil || channels.ParseActiveReplyMeta(deadBind.Metadata) != nil {
		t.Fatalf("dead PID active_reply must be cleared after reconcile, got %s err=%v", string(deadBind.Metadata), err)
	}

	stStop := newChannelReplyStreamerWithOptions(
		d, rt.host, chatSvc, "s-obs-1", "sub-obs-stop", "reply-obs-stop", "mockbot", "th-obs-1", "",
		channelReplyStreamerOptions{interactive: true, flushInterval: 30 * time.Millisecond},
	)
	stStop.Start()
	stStop.SetSubmission("u-stop-1", true, 1)
	stopRes, err := rt.router.HandleInboundMessage(ctx, "mockbot", channelv1.InboundMessageParams{
		EventID: "ev-obs-stop", ThreadID: "th-obs-1", SenderID: "owner-1", Text: "/stop",
	})
	if err != nil || !stopRes.Accepted || !strings.Contains(stopRes.ReplyText, "Stopped running task") {
		t.Fatalf("/stop = (%+v, %v)", stopRes, err)
	}
	waitChatReplyMatch(t, replyLog, 3*time.Second, "stopped queued streamer error", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-stop" && r.Phase == channelv1.ChatReplyError && strings.Contains(r.Error, "/stop")
	})

	stGrace := newChannelReplyStreamerWithOptions(
		d, rt.host, chatSvc, "s-obs-1", "sub-obs-grace", "reply-obs-grace", "mockbot", "th-obs-1", "",
		channelReplyStreamerOptions{
			interactive:       true,
			heartbeatInterval: 40 * time.Millisecond,
			minLiveInterval:   20 * time.Millisecond,
			endGrace:          200 * time.Millisecond,
			flushInterval:     20 * time.Millisecond,
		},
	)
	stGrace.Start()
	stGrace.SetSubmission("u-grace-1", false, 0)
	stGrace.onWireEvent(chatjournal.WireEvent{Type: chatjournal.WireEventBatch, TurnRunning: true})
	stGrace.onWireEvent(chatjournal.WireEvent{Type: chatjournal.WireEventBatch, TurnRunning: false, ContextUsageJSON: `{"total_tokens":100}`})
	stGrace.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: true,
		Items: []chatjournal.WireItem{{
			ItemID:         "tc-mcp-1",
			Kind:           chatjournal.ItemKindToolCall,
			LifecycleState: "running",
			ToolName:       "call_mcp_tool",
			RawInput:       json.RawMessage(`{"ServerName":"agy-app-bridge_74292f30","ToolName":"agy_bridge","Arguments":{"action":"status"}}`),
		}},
	})
	waitChatReplyMatch(t, replyLog, 3*time.Second, "MCP tool label after grace cancel", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-grace" && r.Phase == channelv1.ChatReplyDelta &&
			strings.Contains(r.Text, "MCP agy-app-bridge/agy_bridge")
	})
	stGrace.onWireEvent(chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		TurnRunning: false,
		Items: []chatjournal.WireItem{
			{ItemID: "a-quiet", Kind: chatjournal.ItemKindMessage, Role: "assistant", LifecycleState: "completed", Text: "NO_REPLY"},
			{ItemID: "a-real", Kind: chatjournal.ItemKindMessage, Role: "assistant", LifecycleState: "completed", Text: "最终监控已上线"},
			{ItemID: "t-grace", Kind: chatjournal.ItemKindTurn, LifecycleState: "completed"},
		},
	})
	waitChatReplyMatch(t, replyLog, 3*time.Second, "grace recovered finish without NO_REPLY", func(r channelv1.ChatReplyParams) bool {
		return r.ReplyID == "reply-obs-grace" && r.Phase == channelv1.ChatReplyFinish &&
			r.Text == "最终监控已上线" && !strings.Contains(r.Text, "NO_REPLY")
	})
	for _, r := range readNDJSONChatReplies(replyLog) {
		if r.ReplyID == "reply-obs-grace" && r.Phase == channelv1.ChatReplyError {
			t.Fatalf("unexpected error during transient TurnRunning=false blip: %+v", r)
		}
	}
}

func TestDaemonFeedReadRoutesToEdgeWithSyncAndLease(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	edgeEP, err := ipc.NamedEndpoint(t.TempDir(), "edge-feed-test")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	edgeSrv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarp-edge"})
	var (
		mu          sync.Mutex
		synced      bool
		leased      bool
		removedID   string
		syncCount   int
		leaseClient string
	)
	edgeSrv.Register(rpcv1.MethodEdgeFeedSyncBoards, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		synced = true
		syncCount++
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	edgeSrv.Register(rpcv1.MethodEdgeFeedRemoveBoard, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			BoardID string `json:"board_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		removedID = p.BoardID
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	edgeSrv.Register(rpcv1.MethodFeedLeaseAcquire, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ClientID string `json:"client_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		leased = true
		leaseClient = p.ClientID
		mu.Unlock()
		return map[string]any{"state": "running"}, nil
	})
	edgeSrv.Register(rpcv1.MethodFeedRead, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if !synced {
			return nil, errors.New("feed not found")
		}
		if !leased {
			return map[string]any{"status": "stopped", "data": map[string]any{}}, nil
		}
		return map[string]any{
			"status": "running",
			"data":   map[string]any{"tok_s": 579, "suite": "BIRD"},
		}, nil
	})
	ln, err := ipc.Listen(edgeEP)
	if err != nil {
		t.Fatalf("edge Listen: %v", err)
	}
	srvCtx, srvCancel := context.WithCancel(ctx)
	t.Cleanup(func() {
		srvCancel()
		_ = ln.Close()
	})
	go func() { _ = edgeSrv.Serve(srvCtx, ln) }()

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir, Stdio: true}, nil, nil, daemonOptions{
		EdgeGateway: &rpcv1.EdgeGatewayConfig{
			Enabled:         true,
			EndpointKind:    string(edgeEP.Kind),
			EndpointAddress: edgeEP.Address,
		},
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)

	res, err := d.daemonFeedRead(ctx, map[string]any{"id": "b:board-1:rocoh"})
	if err != nil {
		t.Fatalf("daemonFeedRead: %v", err)
	}
	outMap, _ := res.(map[string]any)
	if status, _ := outMap["status"].(string); status != "running" {
		t.Fatalf("daemonFeedRead status = %q, want running (out=%+v)", status, outMap)
	}
	dataMap, _ := outMap["data"].(map[string]any)
	if suite, _ := dataMap["suite"].(string); suite != "BIRD" {
		t.Fatalf("daemonFeedRead data = %+v, want suite=BIRD", dataMap)
	}

	d.syncEdgeBoardFeeds(ctx, "board-old-1")
	mu.Lock()
	gotSync, gotClient, gotRemoved := syncCount, leaseClient, removedID
	mu.Unlock()
	if gotSync < 2 || gotClient != "channel-watch" || gotRemoved != "board-old-1" {
		t.Fatalf("edge sync/lease state = (sync=%d, client=%q, removed=%q)", gotSync, gotClient, gotRemoved)
	}
}

type capturePromptAdapter struct {
	mu   sync.Mutex
	reqs []adapters.PromptRequest
	done chan struct{}
}

func (a *capturePromptAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "acp-antigravity", Provider: "agy"}
}

func (a *capturePromptAdapter) ProbeModels(context.Context, catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *capturePromptAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return &capturePromptSession{a: a, cfg: cfg}, nil
}

type capturePromptSession struct {
	a   *capturePromptAdapter
	cfg adapters.SessionConfig
}

func (s *capturePromptSession) SessionID() string { return "agy-img-test" }
func (s *capturePromptSession) Send(_ context.Context, req adapters.PromptRequest) error {
	s.a.mu.Lock()
	s.a.reqs = append(s.a.reqs, req)
	s.a.mu.Unlock()
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-img"})
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-img", Delta: "saw image"})
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-img"})
	select {
	case s.a.done <- struct{}{}:
	default:
	}
	return nil
}
func (s *capturePromptSession) Interrupt(context.Context) error                { return nil }
func (s *capturePromptSession) SetModel(context.Context, string, string) error { return nil }
func (s *capturePromptSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *capturePromptSession) Close(context.Context) error { return nil }

func TestDaemonChannelBridgeUploadsInboundImageAttachments(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	adp := &capturePromptAdapter{done: make(chan struct{}, 2)}

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir, Stdio: true}, nil, nil, daemonOptions{
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return adp, nil
		},
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)

	chatSvc, err := d.ensureChatService(ctx)
	if err != nil {
		t.Fatalf("ensureChatService: %v", err)
	}
	if _, err := chatSvc.CreateSession(ctx, chat.CreateSessionRequest{
		ID:           "s-ch-img",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "agy",
		EnvID:        "wsl:Ubuntu-24.04-F",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	pngBytes := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
	}
	bridge := &daemonChannelChatBridge{d: d}
	if _, err := bridge.SendMessage(ctx, channels.ChatForwardRequest{
		ChannelID:        "feishu",
		ExternalThreadID: "oc_img_1",
		SenderID:         "ou_1",
		ChatSessionID:    "s-ch-img",
		Text:             "",
		Attachments: []channelv1.InboundAttachment{{
			Name:       "img_v3_0218u.png",
			MimeType:   "image/png",
			DataBase64: base64.StdEncoding.EncodeToString(pngBytes),
			ByteLength: int64(len(pngBytes)),
		}},
	}); err != nil {
		t.Fatalf("bridge.SendMessage: %v", err)
	}

	select {
	case <-adp.done:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for live adapter to receive image prompt")
	}

	adp.mu.Lock()
	reqs := append([]adapters.PromptRequest(nil), adp.reqs...)
	adp.mu.Unlock()
	if len(reqs) != 1 || len(reqs[0].Parts) != 1 {
		t.Fatalf("expected 1 prompt with 1 image part, got %+v", reqs)
	}
	part := reqs[0].Parts[0]
	if part.Type != "image" || part.MIMEType != "image/png" || part.Data != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatalf("unexpected image content part: %+v", part)
	}
	if !strings.HasPrefix(part.FilePath, filepath.Join(dataDir, "chat-attachments")) {
		t.Fatalf("expected attachment staged under chat-attachments, got %q", part.FilePath)
	}
}

func TestDaemonEnabledChannelSuppressesIdleAutoExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	channelsDir := channels.PluginDir(dataDir)
	if err := os.MkdirAll(channelsDir, 0o755); err != nil {
		t.Fatalf("mkdir channels.d: %v", err)
	}
	manifest := channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "mockidle",
		DisplayName:     "Mock Idle Channel",
		Command:         exe,
		Args:            []string{"-test.run=TestChannelBotBindingAndProactiveApprovalPush"},
		Env:             map[string]string{"NEOWARP_DAEMON_MOCK_CHANNEL": "1"},
		Capabilities:    channelv1.Capabilities{StreamingChat: true},
		Limits:          channelv1.Limits{MinUpdateIntervalMs: 3000},
	}
	rawManifest, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(channelsDir, "mockidle.json"), rawManifest, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	d, err := newDaemonWithOptions(ctx, Config{
		DataDir:     dataDir,
		IdleTimeout: 120 * time.Millisecond,
	}, nil, cancel, daemonOptions{
		ChannelSecretSealer: testChannelSealer{},
	})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)

	enRaw, _ := json.Marshal(rpcv1.ChannelConfigureParams{ChannelID: "mockidle", Enabled: true})
	if _, err := d.handleChannelConfigure(ctx, enRaw); err != nil {
		t.Fatalf("enable channel: %v", err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("daemon auto-exited while channel plugin was enabled")
	case <-time.After(280 * time.Millisecond):
	}

	disRaw, _ := json.Marshal(rpcv1.ChannelConfigureParams{ChannelID: "mockidle", Enabled: false})
	if _, err := d.handleChannelConfigure(ctx, disRaw); err != nil {
		t.Fatalf("disable channel: %v", err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not auto-exit after last channel was disabled")
	}
}
