package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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
)

var mentionPlaceholderRe = regexp.MustCompile(`@_user_\d+\s*`)

// ActionForwarder forwards card action callbacks to the host and returns an optional toast receipt.
type ActionForwarder func(ctx context.Context, params InboundActionParams) (InboundActionResult, error)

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
	OnStatus         StatusReporter
}

// WSBridge wraps larkws.Client with proxy support, status reporting, and a 2s callback ACK guard.
type WSBridge struct {
	cfg        WSBridgeConfig
	ackTimeout time.Duration
	dispatcher *dispatcher.EventDispatcher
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
	b.dispatcher = evDispatcher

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
		stopCtx, stopCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		_ = b.client.CloseAndWait(stopCtx)
		stopCancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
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
		fwdCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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
	if b.cfg.OnAction == nil {
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: "info", Content: FallbackActionToastText},
		}, nil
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

	timer := time.NewTimer(b.ackTimeout)
	defer timer.Stop()

	select {
	case out := <-ch:
		if out.err != nil {
			return &callback.CardActionTriggerResponse{
				Toast: &callback.Toast{Type: "warning", Content: FallbackActionToastText},
			}, nil
		}
		toastText := strings.TrimSpace(out.res.Toast)
		if toastText == "" {
			toastText = strings.TrimSpace(out.res.Message)
		}
		if toastText == "" {
			toastText = "OK"
		}
		toastType := normalizeToastType(out.res.ToastType)
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: toastType, Content: toastText},
		}, nil
	case <-timer.C:
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: "info", Content: FallbackActionToastText},
		}, nil
	case <-ctx.Done():
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: "info", Content: FallbackActionToastText},
		}, nil
	}
}

func (b *WSBridge) emitStatus(status, errMsg string) {
	if b.cfg.OnStatus != nil {
		b.cfg.OnStatus(status, errMsg)
	}
}

func buildInboundActionParams(event *callback.CardActionTriggerEvent) InboundActionParams {
	var params InboundActionParams
	if event == nil {
		if params.Timestamp == "" {
			params.Timestamp = time.Now().UTC().Format(time.RFC3339)
		}
		return params
	}
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		params.EventID = event.EventV2Base.Header.EventID
	}
	if event.Event == nil {
		if params.Timestamp == "" {
			params.Timestamp = time.Now().UTC().Format(time.RFC3339)
		}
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
			if sub, ok := val["params"].(map[string]any); ok {
				params.Params = sub
			} else {
				params.Params = val
			}
		}
		if params.ActionID == "" {
			params.ActionID = act.Name
		}
	}
	if params.Timestamp == "" {
		params.Timestamp = time.Now().UTC().Format(time.RFC3339)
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

func normalizeToastType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "success", "info", "warning", "error":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "info"
	}
}

func buildWebSocketDialer(proxyURL string) (*websocket.Dialer, error) {
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 15 * time.Second
	if strings.TrimSpace(proxyURL) != "" {
		parsed, err := url.Parse(strings.TrimSpace(proxyURL))
		if err != nil {
			return nil, fmt.Errorf("invalid proxy_url %q: %w", proxyURL, err)
		}
		dialer.Proxy = http.ProxyURL(parsed)
	}
	return &dialer, nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
