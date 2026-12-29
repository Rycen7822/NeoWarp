package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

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

	d, err := newDaemonWithOptions(ctx, Config{DataDir: dataDir}, nil, nil, daemonOptions{})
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
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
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
