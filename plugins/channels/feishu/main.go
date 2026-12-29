package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Plugin coordinates stdio JSON-RPC 2.0 handling, CardKit API operations, and larkws lifecycle.
type Plugin struct {
	peer *WirePeer

	mu        sync.Mutex
	enabled   bool
	domain    string
	baseURL   string
	appID     string
	appSecret string
	proxyURL  string
	cardkit   *CardKitService
	ws        *WSBridge
	disableWS bool
	shutdown  chan struct{}
	stopOnce  sync.Once
}

// NewPlugin creates a Feishu channel plugin instance ready to attach to a WirePeer.
func NewPlugin() *Plugin {
	return &Plugin{
		domain:   "feishu",
		shutdown: make(chan struct{}),
	}
}

// AttachPeer binds the bidirectional stdio JSON-RPC 2.0 peer to the plugin.
func (p *Plugin) AttachPeer(peer *WirePeer) {
	p.peer = peer
}

// HandleRPC dispatches all channel.v1 Host->Plugin JSON-RPC 2.0 requests.
func (p *Plugin) HandleRPC(ctx context.Context, method string, rawParams json.RawMessage) (any, *RPCError) {
	switch method {
	case "channel.initialize":
		return p.handleInitialize(rawParams)
	case "channel.configure":
		return p.handleConfigure(ctx, rawParams)
	case "channel.test":
		return p.handleTest(ctx, rawParams)
	case "surface.publish":
		return p.handleSurfacePublish(ctx, rawParams)
	case "surface.update":
		return p.handleSurfaceUpdate(ctx, rawParams)
	case "surface.alert":
		return p.handleSurfaceAlert(ctx, rawParams)
	case "chat.reply":
		return p.handleChatReply(ctx, rawParams)
	case "approval.prompt":
		return p.handleApprovalPrompt(ctx, rawParams)
	case "channel.shutdown":
		return p.handleShutdown(ctx, rawParams)
	default:
		return nil, &RPCError{Code: -32601, Message: "method not found: " + method}
	}
}

func (p *Plugin) handleInitialize(raw json.RawMessage) (any, *RPCError) {
	var params InitializeParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &RPCError{Code: -32602, Message: "invalid initialize params: " + err.Error()}
		}
	}
	if params.ProtocolVersion != 0 && params.ProtocolVersion != ProtocolVersion {
		return nil, &RPCError{
			Code:    -32000,
			Message: fmt.Sprintf("unsupported protocol_version %d (want %d)", params.ProtocolVersion, ProtocolVersion),
		}
	}
	return InitializeResult{
		ProtocolVersion: ProtocolVersion,
		ID:              PluginID,
		PluginID:        PluginID,
		PluginVersion:   PluginVersion,
		DisplayName:     "Feishu / Lark",
		Version:         PluginVersion,
		Capabilities: Capabilities{
			RealtimeSurface: true,
			NativeChart:     true,
			StreamingChat:   true,
			ImageUpload:     true,
			ApprovalCard:    true,
		},
		Limits: Limits{
			MinUpdateIntervalMS: 3000,
			MaxChartPoints:      DefaultMaxChartPoints,
			MaxChartsPerSurface: MaxChartsPerCard,
			MaxTablesPerSurface: MaxTablesPerCard,
		},
	}, nil
}

func (p *Plugin) handleConfigure(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params ConfigureParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid configure params: " + err.Error()}
	}

	domain := settingString(params.Settings, "domain", "feishu")
	baseURL := settingString(params.Settings, "base_url", "")
	appID := settingString(params.Settings, "app_id", "")
	proxyURL := settingString(params.Settings, "proxy_url", "")
	appSecret := strings.TrimSpace(params.Secrets["app_secret"])

	p.stopWS(ctx)

	if !params.Enabled {
		p.mu.Lock()
		p.enabled = false
		p.domain = domain
		p.baseURL = baseURL
		p.appID = appID
		p.appSecret = appSecret
		p.proxyURL = proxyURL
		p.cardkit = nil
		p.mu.Unlock()
		p.notifyStatus("disconnected", "")
		return ConfigureResult{OK: true, State: "disconnected", Status: "disconnected"}, nil
	}

	if appID == "" || appSecret == "" {
		p.notifyStatus("error", "app_id and app_secret are required")
		return ConfigureResult{
			OK:      false,
			State:   "error",
			Status:  "error",
			Message: "app_id and app_secret are required",
			Error:   "app_id and app_secret are required",
		}, nil
	}

	ck, err := NewCardKitService(CardKitConfig{
		Domain:    domain,
		BaseURL:   baseURL,
		AppID:     appID,
		AppSecret: appSecret,
		ProxyURL:  proxyURL,
	})
	if err != nil {
		p.notifyStatus("error", err.Error())
		return ConfigureResult{OK: false, State: "error", Status: "error", Message: err.Error(), Error: err.Error()}, nil
	}

	p.mu.Lock()
	p.enabled = true
	p.domain = domain
	p.baseURL = baseURL
	p.appID = appID
	p.appSecret = appSecret
	p.proxyURL = proxyURL
	p.cardkit = ck
	skipWS := p.disableWS
	p.mu.Unlock()

	if skipWS {
		p.notifyStatus("connected", "")
		return ConfigureResult{OK: true, State: "connected", Status: "connected"}, nil
	}

	bridge, err := NewWSBridge(WSBridgeConfig{
		Domain:    domain,
		BaseURL:   baseURL,
		AppID:     appID,
		AppSecret: appSecret,
		ProxyURL:  proxyURL,
		OnMessage: p.forwardInboundMessage,
		OnAction:  p.forwardInboundAction,
		OnConfirm: p.sendConfirmPrompt,
		OnStatus:  p.notifyStatus,
	})
	if err != nil {
		p.notifyStatus("error", err.Error())
		return ConfigureResult{OK: false, State: "error", Status: "error", Message: err.Error(), Error: err.Error()}, nil
	}

	p.mu.Lock()
	p.ws = bridge
	p.mu.Unlock()

	if err := bridge.Start(context.Background()); err != nil {
		p.notifyStatus("error", err.Error())
		return ConfigureResult{OK: false, State: "error", Status: "error", Message: err.Error(), Error: err.Error()}, nil
	}
	return ConfigureResult{OK: true, State: "connecting", Status: "connecting"}, nil
}

func (p *Plugin) handleTest(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params TestParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &RPCError{Code: -32602, Message: "invalid test params: " + err.Error()}
		}
	}

	p.mu.Lock()
	domain := p.domain
	baseURL := p.baseURL
	appID := p.appID
	appSecret := p.appSecret
	proxyURL := p.proxyURL
	existing := p.cardkit
	p.mu.Unlock()

	override := len(params.Settings) > 0 || len(params.Secrets) > 0
	if override {
		domain = settingString(params.Settings, "domain", domain)
		baseURL = settingString(params.Settings, "base_url", baseURL)
		appID = settingString(params.Settings, "app_id", appID)
		proxyURL = settingString(params.Settings, "proxy_url", proxyURL)
		if sec := strings.TrimSpace(params.Secrets["app_secret"]); sec != "" {
			appSecret = sec
		}
	}

	ck := existing
	if override || ck == nil {
		var err error
		ck, err = NewCardKitService(CardKitConfig{
			Domain:    domain,
			BaseURL:   baseURL,
			AppID:     appID,
			AppSecret: appSecret,
			ProxyURL:  proxyURL,
		})
		if err != nil {
			return TestResult{OK: false, Error: err.Error()}, nil
		}
	}

	latency, err := ck.TestConnection(ctx)
	if err != nil {
		return TestResult{OK: false, LatencyMS: latency, Error: err.Error()}, nil
	}
	return TestResult{OK: true, LatencyMS: latency, Message: "Feishu credentials verified"}, nil
}

func (p *Plugin) handleSurfacePublish(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params SurfacePublishParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid surface.publish params: " + err.Error()}
	}
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if params.Snapshot.SurfaceID == "" {
		params.Snapshot.SurfaceID = params.SurfaceID
	}

	var ref ExternalRef
	compiled, err := CompileSurface(ctx, params.Snapshot, CompileOptions{
		MaxChartPoints: DefaultMaxChartPoints,
		ImageResolver:  p.makeImageResolver(ck, params.Snapshot.SurfaceID, &ref),
	})
	if err != nil {
		return nil, &RPCError{Code: -32001, Message: err.Error()}
	}
	published, err := ck.PublishCard(ctx, params.TargetThread(), params.ReceiveIDType, compiled.JSON, ref)
	if err != nil {
		return nil, &RPCError{Code: -32002, Message: err.Error()}
	}
	rawRef := published.MarshalJSONString()
	return SurfaceRefResult{
		ExternalRefJSON: rawRef,
		ExternalRef:     json.RawMessage(rawRef),
		CardID:          published.CardID,
		MessageID:       published.MessageID,
		Sequence:        published.Sequence,
	}, nil
}

func (p *Plugin) handleSurfaceUpdate(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params SurfaceUpdateParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid surface.update params: " + err.Error()}
	}
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if params.Snapshot.SurfaceID == "" {
		params.Snapshot.SurfaceID = params.SurfaceID
	}

	ref := ParseExternalRef(params.RawExternalRef())
	compiled, err := CompileSurface(ctx, params.Snapshot, CompileOptions{
		MaxChartPoints: DefaultMaxChartPoints,
		ImageResolver:  p.makeImageResolver(ck, params.Snapshot.SurfaceID, &ref),
	})
	if err != nil {
		return nil, &RPCError{Code: -32001, Message: err.Error()}
	}

	updated, rolledOver, err := ck.UpdateSurfaceCard(ctx, params.TargetThread(), params.ReceiveIDType, compiled.JSON, ref)
	if err != nil {
		return nil, &RPCError{Code: -32002, Message: err.Error()}
	}
	rawRef := updated.MarshalJSONString()
	return SurfaceRefResult{
		ExternalRefJSON: rawRef,
		ExternalRef:     json.RawMessage(rawRef),
		CardID:          updated.CardID,
		MessageID:       updated.MessageID,
		Sequence:        updated.Sequence,
		RolledOver:      rolledOver,
	}, nil
}

func (p *Plugin) handleSurfaceAlert(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params SurfaceAlertParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid surface.alert params: " + err.Error()}
	}
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return nil, rpcErr
	}
	cardJSON, err := CompileAlertCard(params)
	if err != nil {
		return nil, &RPCError{Code: -32001, Message: err.Error()}
	}
	published, err := ck.PublishCard(ctx, params.TargetThread(), params.ReceiveIDType, cardJSON, ExternalRef{})
	if err != nil {
		return nil, &RPCError{Code: -32002, Message: err.Error()}
	}
	rawRef := published.MarshalJSONString()
	return SurfaceAlertResult{
		Delivered:   true,
		CardID:      published.CardID,
		MessageID:   published.MessageID,
		ExternalRef: json.RawMessage(rawRef),
	}, nil
}

func (p *Plugin) handleChatReply(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params ChatReplyParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid chat.reply params: " + err.Error()}
	}
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := ck.HandleChatReply(ctx, params)
	if err != nil {
		return nil, &RPCError{Code: -32002, Message: err.Error()}
	}
	return res, nil
}

func (p *Plugin) handleApprovalPrompt(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params ApprovalPromptParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid approval.prompt params: " + err.Error()}
	}
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return nil, rpcErr
	}
	cardJSON, err := CompileApprovalCard(params)
	if err != nil {
		return nil, &RPCError{Code: -32001, Message: err.Error()}
	}
	published, err := ck.PublishCard(ctx, params.TargetThread(), params.ReceiveIDType, cardJSON, ExternalRef{})
	if err != nil {
		return nil, &RPCError{Code: -32002, Message: err.Error()}
	}
	rawRef := published.MarshalJSONString()
	return ApprovalPromptResult{
		CardID:          published.CardID,
		MessageID:       published.MessageID,
		ExternalRefJSON: rawRef,
		ExternalRef:     json.RawMessage(rawRef),
	}, nil
}

func (p *Plugin) handleShutdown(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params ShutdownParams
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &params)
	}
	p.stopWS(ctx)
	p.notifyStatus("disconnected", "")
	p.stopOnce.Do(func() {
		close(p.shutdown)
	})
	return ShutdownResult{OK: true}, nil
}

func (p *Plugin) makeImageResolver(ck *CardKitService, surfaceID string, ref *ExternalRef) ImageResolver {
	return func(ctx context.Context, blk VisualFallbackBlock) (string, error) {
		if ref != nil && blk.SourceHash != "" && ref.ImageKeys != nil {
			if existing := strings.TrimSpace(ref.ImageKeys[blk.SourceHash]); existing != "" {
				return existing, nil
			}
		}
		if p.peer == nil {
			return "", nil
		}
		capCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		var res CapturePreviewResult
		err := p.peer.Call(capCtx, "host.capture_preview", CapturePreviewParams{
			SurfaceID:  surfaceID,
			Kind:       blk.Kind,
			Source:     blk.Source,
			SourceHash: blk.SourceHash,
			Width:      blk.Width,
			Height:     blk.Height,
		}, &res)
		if err != nil || res.Unavailable || (!res.Available && strings.TrimSpace(res.PNGBase64) == "") || strings.TrimSpace(res.PNGBase64) == "" {
			return "", err
		}
		pngBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(res.PNGBase64))
		if err != nil {
			return "", err
		}
		imgKey, _, err := ck.UploadImageCached(ctx, ref, blk.SourceHash, pngBytes)
		if err != nil {
			return "", err
		}
		return imgKey, nil
	}
}

func (p *Plugin) forwardInboundMessage(ctx context.Context, params InboundMessageParams) error {
	if p.peer == nil {
		return nil
	}
	var res InboundMessageResult
	if err := p.peer.Call(ctx, "inbound.message", params, &res); err != nil {
		return err
	}
	reply := strings.TrimSpace(res.ReplyText)
	if reply == "" {
		return nil
	}
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return nil
	}
	_, err := ck.SendTextReply(ctx, params.ThreadID, "", params.MessageID, reply)
	return err
}

func (p *Plugin) forwardInboundAction(ctx context.Context, params InboundActionParams) (InboundActionResult, error) {
	if p.peer == nil {
		return InboundActionResult{OK: true, Toast: FallbackActionToastText, ToastType: "info"}, nil
	}
	var res InboundActionResult
	err := p.peer.Call(ctx, "inbound.action", params, &res)
	return res, err
}

func (p *Plugin) sendConfirmPrompt(
	ctx context.Context,
	params InboundActionParams,
	_ InboundActionResult,
	card map[string]any,
) error {
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return fmt.Errorf("%s", rpcErr.Message)
	}
	cardBytes, err := marshalCardBytes(card)
	if err != nil {
		return err
	}
	_, err = ck.PublishCard(ctx, params.ThreadID, "", string(cardBytes), ExternalRef{})
	return err
}

func (p *Plugin) notifyStatus(status, errMsg string) {
	if p.peer == nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_ = p.peer.Notify("channel.status", ChannelStatusNotification{
		State:     status,
		Status:    status,
		Error:     errMsg,
		Timestamp: now,
		UpdatedAt: now,
	})
}

func (p *Plugin) requireCardKit() (*CardKitService, *RPCError) {
	p.mu.Lock()
	ck := p.cardkit
	p.mu.Unlock()
	if ck == nil {
		return nil, &RPCError{Code: -32003, Message: "feishu channel is not configured or disabled"}
	}
	return ck, nil
}

func (p *Plugin) stopWS(ctx context.Context) {
	p.mu.Lock()
	ws := p.ws
	p.ws = nil
	p.mu.Unlock()
	if ws != nil {
		ws.Stop(ctx)
	}
}

func settingString(m map[string]any, key, fallback string) string {
	if m == nil {
		return fallback
	}
	v, ok := m[key]
	if !ok || v == nil {
		return fallback
	}
	if s, ok := v.(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

func main() {
	rpcOut := os.Stdout
	os.Stdout = os.Stderr

	plugin := NewPlugin()
	peer := NewWirePeer(os.Stdin, rpcOut, plugin.HandleRPC)
	plugin.AttachPeer(peer)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	runDone := make(chan error, 1)
	go func() {
		runDone <- peer.Run()
	}()

	select {
	case <-plugin.shutdown:
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		peer.WaitRequests(waitCtx)
		cancel()
		peer.Close()
	case <-sigCh:
		plugin.stopWS(context.Background())
		peer.Close()
	case err := <-runDone:
		plugin.stopWS(context.Background())
		if err != nil {
			fmt.Fprintf(os.Stderr, "feishu plugin exited with error: %v\n", err)
			os.Exit(1)
		}
	}
}
