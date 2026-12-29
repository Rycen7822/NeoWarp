package main

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

const (
	// DefaultActionACKTimeout caps host inbound.action wait so Feishu always receives ACK within 3s.
	DefaultActionACKTimeout = 2 * time.Second
	// FallbackActionToastText is returned immediately when host processing exceeds DefaultActionACKTimeout.
	FallbackActionToastText = "已提交本机后台处理"

	confirmCancelActionID = "__feishu.confirm_cancel"
)

var mentionPlaceholderRe = regexp.MustCompile(`@_user_\d+\s*`)

// ActionForwarder forwards card action callbacks to the host and returns an optional toast receipt.
type ActionForwarder func(ctx context.Context, params InboundActionParams) (InboundActionResult, error)

// ConfirmPromptSender delivers a follow-up interactive confirmation card for 2-step high-risk actions.
type ConfirmPromptSender func(
	ctx context.Context,
	params InboundActionParams,
	res InboundActionResult,
	card map[string]any,
) error

// MessageForwarder forwards incoming Feishu messages to the host.
type MessageForwarder func(ctx context.Context, params InboundMessageParams) error

// StatusReporter emits channel.status notifications to the host.
type StatusReporter func(status, errMsg string)

// WSBridgeConfig configures the Feishu long-connection client and callback forwarding hooks.
type WSBridgeConfig struct {
	Domain           string
	BaseURL          string
	AppID            string
	AppSecret        string
	ProxyURL         string
	ActionACKTimeout time.Duration
	OnMessage        MessageForwarder
	OnAction         ActionForwarder
	OnConfirm        ConfirmPromptSender
	OnStatus         StatusReporter
}

// WSBridge wraps larkws.Client with proxy support, status reporting, and a 2s callback ACK guard.
type WSBridge struct {
	cfg        WSBridgeConfig
	ackTimeout time.Duration
	client     *larkws.Client

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewWSBridge creates a Feishu long-connection bridge ready to Start.
func NewWSBridge(cfg WSBridgeConfig) (*WSBridge, error) {
	ackTimeout := cfg.ActionACKTimeout
	if ackTimeout <= 0 {
		ackTimeout = DefaultActionACKTimeout
	}
	baseURL := resolveOpenBaseURL(cfg.Domain, cfg.BaseURL)
	httpClient, err := buildHTTPClient(cfg.ProxyURL, 15*time.Second)
	if err != nil {
		return nil, err
	}
	dialer, err := buildWebSocketDialer(cfg.ProxyURL)
	if err != nil {
		return nil, err
	}

	b := &WSBridge{
		cfg:        cfg,
		ackTimeout: ackTimeout,
	}
	evDispatcher := dispatcher.NewEventDispatcher("", "").
		OnP2MessageReceiveV1(b.HandleMessageEvent).
		OnP2CardActionTrigger(b.HandleCardActionEvent)
	evDispatcher.InitConfig(
		larkevent.WithLogger(newStderrLarkLogger()),
		larkevent.WithLogLevel(larkcore.LogLevelWarn),
	)

	wsClient := larkws.NewClient(
		cfg.AppID,
		cfg.AppSecret,
		larkws.WithEventHandler(evDispatcher),
		larkws.WithDomain(baseURL),
		larkws.WithHttpClient(httpClient),
		larkws.WithWebSocketDialer(dialer),
		larkws.WithLogger(newStderrLarkLogger()),
		larkws.WithLogLevel(larkcore.LogLevelWarn),
		larkws.WithOnReady(func() {
			b.emitStatus("connected", "")
		}),
		larkws.WithOnReconnecting(func() {
			b.emitStatus("connecting", "")
		}),
		larkws.WithOnReconnected(func() {
			b.emitStatus("connected", "")
		}),
		larkws.WithOnDisconnected(func() {
			b.emitStatus("disconnected", "")
		}),
		larkws.WithOnError(func(err error) {
			if err != nil {
				b.emitStatus("error", err.Error())
			}
		}),
	)
	b.client = wsClient
	return b, nil
}

// Start launches the larkws long-connection loop in the background.
func (b *WSBridge) Start(parent context.Context) error {
	b.mu.Lock()
	if b.cancel != nil {
		b.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	b.cancel = cancel
	b.done = done
	b.mu.Unlock()

	b.emitStatus("connecting", "")
	go func() {
		defer close(done)
		err := b.client.Start(runCtx)
		if err != nil && runCtx.Err() == nil {
			b.emitStatus("error", err.Error())
			return
		}
		b.emitStatus("disconnected", "")
	}()
	return nil
}

// Stop immediately cancels and closes the Feishu long connection to prevent duplicate consumers.
func (b *WSBridge) Stop(ctx context.Context) {
	b.mu.Lock()
	cancel := b.cancel
	done := b.done
	b.cancel = nil
	b.done = nil
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if b.client != nil {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		stopCtx, stopCancel := context.WithTimeout(baseCtx, 1500*time.Millisecond)
		_ = b.client.CloseAndWait(stopCtx)
		stopCancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

// HandleMessageEvent normalizes an im.message.receive_v1 event and forwards it to the host.
func (b *WSBridge) HandleMessageEvent(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
	if event == nil || event.Event == nil || event.Event.Message == nil {
		return nil
	}
	msg := event.Event.Message
	sender := event.Event.Sender
	senderID := ""
	if sender != nil && sender.SenderId != nil && sender.SenderId.OpenId != nil {
		senderID = *sender.SenderId.OpenId
	}
	if sender != nil && sender.SenderType != nil && strings.EqualFold(*sender.SenderType, "bot") {
		return nil
	}

	eventID := ""
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		eventID = event.EventV2Base.Header.EventID
	}
	chatType := derefStr(msg.ChatType)
	rawContent := derefStr(msg.Content)
	text := extractMessageText(derefStr(msg.MessageType), rawContent)

	params := InboundMessageParams{
		EventID:   eventID,
		ThreadID:  derefStr(msg.ChatId),
		MessageID: derefStr(msg.MessageId),
		SenderID:  senderID,
		Text:      text,
		IsGroup:   strings.EqualFold(chatType, "group"),
		Mentioned: len(msg.Mentions) > 0,
		Timestamp: derefStr(msg.CreateTime),
	}
	if b.cfg.OnMessage == nil {
		return nil
	}
	go func() {
		fwdCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = b.cfg.OnMessage(fwdCtx, params)
	}()
	return nil
}

// HandleCardActionEvent forwards card.action.trigger to the host with a 2s guard for Feishu's 3s ACK rule.
func (b *WSBridge) HandleCardActionEvent(
	ctx context.Context,
	event *callback.CardActionTriggerEvent,
) (*callback.CardActionTriggerResponse, error) {
	params := buildInboundActionParams(event)
	if params.ActionID == confirmCancelActionID {
		return toastResponse("info", "Action cancelled"), nil
	}
	if b.cfg.OnAction == nil {
		return toastResponse("info", FallbackActionToastText), nil
	}

	type outcome struct {
		res InboundActionResult
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		hostCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := b.cfg.OnAction(hostCtx, params)
		ch <- outcome{res: res, err: err}
	}()

	start := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, b.ackTimeout)
	defer cancel()

	select {
	case out := <-ch:
		if out.err != nil {
			return toastResponse("error", firstNonEmpty(out.err.Error(), FallbackActionToastText)), nil
		}
		if out.res.NeedsConfirm && strings.TrimSpace(out.res.ConfirmToken) != "" {
			return b.handleConfirmActionResponse(ctx, params, out.res, b.ackTimeout-time.Since(start)), nil
		}
		if !out.res.OK {
			toastText := firstNonEmpty(out.res.Toast, out.res.Error, out.res.Message, "Action failed")
			return toastResponse(normalizeToastTypeWithDefault(out.res.ToastType, "error"), toastText), nil
		}
		toastText := firstNonEmpty(out.res.Toast, out.res.Message, "OK")
		return toastResponse(normalizeToastTypeWithDefault(out.res.ToastType, "info"), toastText), nil
	case <-waitCtx.Done():
		return toastResponse("info", FallbackActionToastText), nil
	}
}

func (b *WSBridge) handleConfirmActionResponse(
	ctx context.Context,
	params InboundActionParams,
	res InboundActionResult,
	remaining time.Duration,
) *callback.CardActionTriggerResponse {
	confirmCard := BuildConfirmCard(params, res)
	toastText := firstNonEmpty(res.Toast, res.ConfirmTitle, "Confirmation required")
	toastType := normalizeToastTypeWithDefault(res.ToastType, "warning")

	if b.cfg.OnConfirm != nil {
		errCh := make(chan error, 1)
		go func() {
			sendCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			errCh <- b.cfg.OnConfirm(sendCtx, params, res, confirmCard)
		}()
		waitCap := min(remaining, 500*time.Millisecond)
		if waitCap <= 0 {
			return toastResponse(toastType, toastText)
		}
		waitCtx, cancel := context.WithTimeout(ctx, waitCap)
		defer cancel()
		select {
		case err := <-errCh:
			if err == nil {
				return toastResponse(toastType, toastText)
			}
		case <-waitCtx.Done():
			return toastResponse(toastType, toastText)
		}
	}

	resp := toastResponse(toastType, toastText)
	resp.Card = &callback.Card{Type: "raw", Data: confirmCard}
	return resp
}

func toastResponse(toastType, content string) *callback.CardActionTriggerResponse {
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: toastType, Content: content},
	}
}

func (b *WSBridge) emitStatus(status, errMsg string) {
	if b.cfg.OnStatus != nil {
		b.cfg.OnStatus(status, errMsg)
	}
}

func buildInboundActionParams(event *callback.CardActionTriggerEvent) InboundActionParams {
	params := InboundActionParams{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}
	if event == nil {
		return params
	}
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		params.EventID = event.EventV2Base.Header.EventID
	}
	if event.Event == nil {
		return params
	}
	if event.Event.Operator != nil {
		params.SenderID = event.Event.Operator.OpenID
	}
	if event.Event.Context != nil {
		params.ThreadID = event.Event.Context.OpenChatID
		params.MessageID = event.Event.Context.OpenMessageID
	}
	if event.Event.Action != nil {
		act := event.Event.Action
		params.FormValues = act.FormValue
		params.InputValue = act.InputValue
		params.Option = act.Option
		if val := act.Value; len(val) > 0 {
			if sid, ok := val["surface_id"].(string); ok {
				params.SurfaceID = sid
			}
			if aid, ok := val["action_id"].(string); ok {
				params.ActionID = aid
			}
			if len(params.FormValues) == 0 {
				if fv, ok := val["form_values"].(map[string]any); ok && len(fv) > 0 {
					params.FormValues = cloneMap(fv)
				}
			}
			if sub, ok := val["params"].(map[string]any); ok {
				merged := cloneMap(sub)
				if req, ok := val["requires_confirm"].(bool); ok && req {
					if merged == nil {
						merged = make(map[string]any, 1)
					}
					merged["requires_confirm"] = true
				}
				params.Params = merged
			} else {
				merged := make(map[string]any, len(val))
				for k, v := range val {
					if k == "form_values" {
						continue
					}
					merged[k] = v
				}
				params.Params = merged
			}
		}
		if params.ActionID == "" {
			params.ActionID = act.Name
		}
	}
	return params
}

func extractMessageText(msgType, rawContent string) string {
	trimmed := strings.TrimSpace(rawContent)
	if trimmed == "" {
		return ""
	}
	if strings.EqualFold(msgType, "text") || strings.HasPrefix(trimmed, "{") {
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(trimmed), &payload); err == nil && payload.Text != "" {
			return strings.TrimSpace(mentionPlaceholderRe.ReplaceAllString(payload.Text, ""))
		}
	}
	return strings.TrimSpace(mentionPlaceholderRe.ReplaceAllString(trimmed, ""))
}

func normalizeToastTypeWithDefault(raw, fallback string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "success", "info", "warning", "error":
		return s
	default:
		return firstNonEmpty(fallback, "info")
	}
}

func buildWebSocketDialer(proxyURL string) (*websocket.Dialer, error) {
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 15 * time.Second
	proxyFn, err := parseProxyFunc(proxyURL)
	if err != nil {
		return nil, err
	}
	if proxyFn != nil {
		dialer.Proxy = proxyFn
	}
	return &dialer, nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
