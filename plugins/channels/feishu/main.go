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

type connSettings struct {
	domain    string
	baseURL   string
	appID     string
	appSecret string
	proxyURL  string
}

func (c connSettings) withOverrides(settings map[string]any, secrets map[string]string) connSettings {
	c.domain = settingString(settings, "domain", c.domain)
	c.baseURL = settingString(settings, "base_url", c.baseURL)
	c.appID = settingString(settings, "app_id", c.appID)
	c.proxyURL = settingString(settings, "proxy_url", c.proxyURL)
	if sec := strings.TrimSpace(secrets["app_secret"]); sec != "" {
		c.appSecret = sec
	}
	return c
}

func (c connSettings) cardKitConfig() CardKitConfig {
	return CardKitConfig{
		Domain:    c.domain,
		BaseURL:   c.baseURL,
		AppID:     c.appID,
		AppSecret: c.appSecret,
		ProxyURL:  c.proxyURL,
	}
}

// Plugin coordinates stdio JSON-RPC 2.0 handling, CardKit API operations, and larkws lifecycle.
type Plugin struct {
	peer *WirePeer

	mu        sync.Mutex
	conn      connSettings
	cardkit   *CardKitService
	ws        *WSBridge
	disableWS bool
	shutdown  chan struct{}
	stopOnce  sync.Once
}

// NewPlugin creates a Feishu channel plugin instance ready to attach to a WirePeer.
func NewPlugin() *Plugin {
	return &Plugin{
		conn:     connSettings{domain: "feishu"},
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

func (p *Plugin) configureError(msg string) ConfigureResult {
	p.notifyStatus("error", msg)
	return ConfigureResult{OK: false, State: "error", Status: "error", Message: msg, Error: msg}
}

func (p *Plugin) handleConfigure(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var params ConfigureParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid configure params: " + err.Error()}
	}

	cfg := (connSettings{domain: "feishu"}).withOverrides(params.Settings, params.Secrets)

	p.stopWS(ctx)

	if !params.Enabled {
		p.mu.Lock()
		p.conn = cfg
		p.cardkit = nil
		p.mu.Unlock()
		p.notifyStatus("disconnected", "")
		return ConfigureResult{OK: true, State: "disconnected", Status: "disconnected"}, nil
	}

	if cfg.appID == "" || cfg.appSecret == "" {
		return p.configureError("app_id and app_secret are required"), nil
	}

	ck, err := NewCardKitService(cfg.cardKitConfig())
	if err != nil {
		return p.configureError(err.Error()), nil
	}

	p.mu.Lock()
	p.conn = cfg
	p.cardkit = ck
	skipWS := p.disableWS
	p.mu.Unlock()

	if skipWS {
		p.notifyStatus("connected", "")
		return ConfigureResult{OK: true, State: "connected", Status: "connected"}, nil
	}

	bridge, err := NewWSBridge(WSBridgeConfig{
		Domain:        cfg.domain,
		BaseURL:       cfg.baseURL,
		AppID:         cfg.appID,
		AppSecret:     cfg.appSecret,
		ProxyURL:      cfg.proxyURL,
		OnMessage:     p.forwardInboundMessage,
		DownloadImage: p.downloadInboundImage,
		OnReplyError:  p.replyInboundError,
		OnAction:      p.forwardInboundAction,
		OnConfirm:     p.sendConfirmPrompt,
		OnStatus:      p.notifyStatus,
	})
	if err != nil {
		return p.configureError(err.Error()), nil
	}

	p.mu.Lock()
	p.ws = bridge
	p.mu.Unlock()

	if err := bridge.Start(context.Background()); err != nil {
		return p.configureError(err.Error()), nil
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
	cfg := p.conn
	existing := p.cardkit
	p.mu.Unlock()

	override := len(params.Settings) > 0 || len(params.Secrets) > 0
	if override {
		cfg = cfg.withOverrides(params.Settings, params.Secrets)
	}

	ck := existing
	if override || ck == nil {
		var err error
		ck, err = NewCardKitService(cfg.cardKitConfig())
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

func newSurfaceRefResult(ref ExternalRef, rolledOver bool) SurfaceRefResult {
	rawRef := ref.MarshalJSONString()
	return SurfaceRefResult{
		ExternalRefJSON: rawRef,
		ExternalRef:     json.RawMessage(rawRef),
		CardID:          ref.CardID,
		MessageID:       ref.MessageID,
		Sequence:        ref.Sequence,
		RolledOver:      rolledOver,
	}
}

func withCardKitReq[Req any](
	p *Plugin,
	method string,
	raw json.RawMessage,
	fn func(ck *CardKitService, params Req) (any, *RPCError),
) (any, *RPCError) {
	var params Req
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: -32602, Message: "invalid " + method + " params: " + err.Error()}
	}
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return nil, rpcErr
	}
	return fn(ck, params)
}

func (p *Plugin) handleSurfacePublish(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	return withCardKitReq(p, "surface.publish", raw, func(ck *CardKitService, params SurfacePublishParams) (any, *RPCError) {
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
		return newSurfaceRefResult(published, false), nil
	})
}

func (p *Plugin) handleSurfaceUpdate(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	return withCardKitReq(p, "surface.update", raw, func(ck *CardKitService, params SurfaceUpdateParams) (any, *RPCError) {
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
		return newSurfaceRefResult(updated, rolledOver), nil
	})
}

func (p *Plugin) handleSurfaceAlert(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	return withCardKitReq(p, "surface.alert", raw, func(ck *CardKitService, params SurfaceAlertParams) (any, *RPCError) {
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
	})
}

func (p *Plugin) handleChatReply(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	return withCardKitReq(p, "chat.reply", raw, func(ck *CardKitService, params ChatReplyParams) (any, *RPCError) {
		res, err := ck.HandleChatReply(ctx, params)
		if err != nil {
			return nil, &RPCError{Code: -32002, Message: err.Error()}
		}
		return res, nil
	})
}

func (p *Plugin) handleApprovalPrompt(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	return withCardKitReq(p, "approval.prompt", raw, func(ck *CardKitService, params ApprovalPromptParams) (any, *RPCError) {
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
	})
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
		if err != nil || res.Unavailable || strings.TrimSpace(res.PNGBase64) == "" {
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

func (p *Plugin) downloadInboundImage(
	ctx context.Context,
	messageID, imageKey string,
	maxBytes int64,
) (InboundAttachment, error) {
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return InboundAttachment{}, fmt.Errorf("%s", rpcErr.Message)
	}
	data, fileName, mimeType, err := ck.DownloadMessageImage(ctx, messageID, imageKey, maxBytes)
	if err != nil {
		return InboundAttachment{}, err
	}
	return InboundAttachment{
		Name:       fileName,
		MimeType:   mimeType,
		DataBase64: base64.StdEncoding.EncodeToString(data),
		ByteLength: int64(len(data)),
	}, nil
}

func (p *Plugin) replyInboundError(ctx context.Context, threadID, messageID, text string) error {
	ck, rpcErr := p.requireCardKit()
	if rpcErr != nil {
		return fmt.Errorf("%s", rpcErr.Message)
	}
	_, err := ck.SendTextReply(ctx, threadID, "", messageID, text)
	return err
}

func (p *Plugin) forwardInboundMessage(ctx context.Context, params InboundMessageParams) error {
	if p.peer == nil {
		return nil
	}
	var res InboundMessageResult
	if err := p.peer.Call(ctx, "inbound.message", params, &res); err != nil {
		if ck, rpcErr := p.requireCardKit(); rpcErr == nil {
			_, _ = ck.SendTextReply(ctx, params.ThreadID, "", params.MessageID, "NeoWarp error: "+err.Error())
		}
		return err
	}
	reply := strings.TrimSpace(res.ReplyText)
	if reply == "" && strings.TrimSpace(res.Error) != "" {
		reply = "Error: " + strings.TrimSpace(res.Error)
	}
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
	cardBytes, err := json.Marshal(card)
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
	applyDefaultRuntimeLimits(2, 30, 48<<20)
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
