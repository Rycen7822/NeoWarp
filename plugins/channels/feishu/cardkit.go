package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkcardkit "github.com/larksuite/oapi-sdk-go/v3/service/cardkit/v1"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

const (
	// CardRolloverAge triggers proactive card rollover before Feishu's 14-day card entity expiration.
	CardRolloverAge = 13*24*time.Hour + 12*time.Hour
	// ChatStreamingDowngradeAge closes streaming_mode before Feishu's 10-minute streaming cap.
	ChatStreamingDowngradeAge = 9 * time.Minute
	// ImageUploadThrottleInterval enforces a minimum interval between im/v1/images uploads.
	ImageUploadThrottleInterval = 15 * time.Second
	// PerCardRateLimitQPS caps writes per card below Feishu's 10 QPS per-card ceiling.
	PerCardRateLimitQPS = 5.0
	// GlobalRateLimitQPS caps aggregate CardKit API writes across all cards.
	GlobalRateLimitQPS = 30.0

	defaultChatElementID = "chat_body"
)

// ExternalRef is persisted opaquely by the host in channel_surfaces.external_ref_json.
type ExternalRef struct {
	CardID              string            `json:"card_id"`
	MessageID           string            `json:"message_id,omitempty"`
	Sequence            int32             `json:"sequence"`
	CardCreatedAt       string            `json:"card_created_at,omitempty"`
	ImageKeys           map[string]string `json:"image_keys,omitempty"`
	LastImageUploadAt   string            `json:"last_image_upload_at,omitempty"`
	StreamingMode       bool              `json:"streaming_mode,omitempty"`
	StreamingStartedAt  string            `json:"streaming_started_at,omitempty"`
	StreamingDowngraded bool              `json:"streaming_downgraded,omitempty"`
	ContentElementID    string            `json:"content_element_id,omitempty"`
}

// ParseExternalRef decodes an opaque external_ref_json string into an ExternalRef.
func ParseExternalRef(raw string) ExternalRef {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ExternalRef{}
	}
	var ref ExternalRef
	if err := json.Unmarshal([]byte(trimmed), &ref); err != nil {
		return ExternalRef{}
	}
	return ref
}

// MarshalJSONString encodes ExternalRef as compact JSON.
func (r ExternalRef) MarshalJSONString() string {
	b, err := json.Marshal(r)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// CardKitConfig configures the Feishu OpenAPI client and optional test hooks.
type CardKitConfig struct {
	Domain     string
	BaseURL    string
	AppID      string
	AppSecret  string
	ProxyURL   string
	HTTPClient *http.Client
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
	PerCardQPS float64
	GlobalQPS  float64
}

// CardKitService manages CardKit v1 card lifecycle, monotonic sequence state, and rate limiting.
type CardKitService struct {
	cfg    CardKitConfig
	client *lark.Client
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) error

	globalLimiter *tokenBucket
	mu            sync.Mutex
	cardLimiters  map[string]*tokenBucket
	cardLocks     map[string]*sync.Mutex
	seqHighWater  map[string]int32
}

// NewCardKitService initializes a CardKitService backed by oapi-sdk-go/v3.
func NewCardKitService(cfg CardKitConfig) (*CardKitService, error) {
	baseURL := resolveOpenBaseURL(cfg.Domain, cfg.BaseURL)
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		var err error
		httpClient, err = buildHTTPClient(cfg.ProxyURL, 20*time.Second)
		if err != nil {
			return nil, err
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := cfg.Sleep
	if sleepFn == nil {
		sleepFn = contextSleep
	}
	perCardQPS := cfg.PerCardQPS
	if perCardQPS <= 0 {
		perCardQPS = PerCardRateLimitQPS
	}
	globalQPS := cfg.GlobalQPS
	if globalQPS <= 0 {
		globalQPS = GlobalRateLimitQPS
	}

	opts := []lark.ClientOptionFunc{
		lark.WithOpenBaseUrl(baseURL),
		lark.WithHttpClient(httpClient),
		lark.WithLogger(newStderrLarkLogger()),
		lark.WithLogLevel(larkcore.LogLevelWarn),
	}
	client := lark.NewClient(cfg.AppID, cfg.AppSecret, opts...)
	cfg.BaseURL = baseURL
	cfg.PerCardQPS = perCardQPS
	cfg.GlobalQPS = globalQPS

	return &CardKitService{
		cfg:           cfg,
		client:        client,
		now:           nowFn,
		sleep:         sleepFn,
		globalLimiter: newTokenBucket(globalQPS, globalQPS, nowFn, sleepFn),
		cardLimiters:  make(map[string]*tokenBucket),
		cardLocks:     make(map[string]*sync.Mutex),
		seqHighWater:  make(map[string]int32),
	}, nil
}

// TestConnection validates app credentials against Feishu's self-built tenant token endpoint.
func (s *CardKitService) TestConnection(ctx context.Context) (int64, error) {
	if strings.TrimSpace(s.cfg.AppID) == "" || strings.TrimSpace(s.cfg.AppSecret) == "" {
		return 0, errors.New("app_id and app_secret are required")
	}
	start := s.now()
	resp, err := s.client.GetTenantAccessTokenBySelfBuiltApp(ctx, &larkcore.SelfBuiltTenantAccessTokenReq{
		AppID:     s.cfg.AppID,
		AppSecret: s.cfg.AppSecret,
	})
	latency := s.now().Sub(start).Milliseconds()
	if err != nil {
		return latency, err
	}
	if resp == nil {
		return latency, errors.New("empty response from Feishu auth endpoint")
	}
	if resp.Code != 0 {
		return latency, fmt.Errorf("feishu auth error %d: %s", resp.Code, resp.Msg)
	}
	return latency, nil
}

// SendTextReply replies to an inbound Feishu message or sends a text message to threadID.
func (s *CardKitService) SendTextReply(
	ctx context.Context,
	threadID, receiveIDType, replyToMessageID, text string,
) (string, error) {
	trimmedText := strings.TrimSpace(text)
	if trimmedText == "" {
		return "", nil
	}
	contentBytes, err := json.Marshal(map[string]string{"text": trimmedText})
	if err != nil {
		return "", err
	}

	replyID := strings.TrimSpace(replyToMessageID)
	if replyID != "" {
		if err := s.waitRate(ctx, ""); err != nil {
			return "", err
		}
		req := larkim.NewReplyMessageReqBuilder().
			MessageId(replyID).
			Body(larkim.NewReplyMessageReqBodyBuilder().
				MsgType("text").
				Content(string(contentBytes)).
				Uuid(newUUIDv4()).
				Build()).
			Build()
		resp, err := s.client.Im.V1.Message.Reply(ctx, req)
		if err == nil && resp != nil && resp.Success() {
			if resp.Data != nil && resp.Data.MessageId != nil {
				return *resp.Data.MessageId, nil
			}
			return "", nil
		}
		if strings.TrimSpace(threadID) == "" {
			if err != nil {
				return "", fmt.Errorf("im message reply: %w", err)
			}
			return "", fmt.Errorf("im message reply failed: code=%d msg=%s", resp.Code, resp.Msg)
		}
	}

	target := strings.TrimSpace(threadID)
	if target == "" {
		return "", errors.New("target thread_id is required")
	}
	if err := s.waitRate(ctx, ""); err != nil {
		return "", err
	}
	recvType := resolveReceiveIDType(target, receiveIDType)
	msgReq := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(recvType).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(target).
			MsgType("text").
			Content(string(contentBytes)).
			Uuid(newUUIDv4()).
			Build()).
		Build()
	msgResp, err := s.client.Im.V1.Message.Create(ctx, msgReq)
	if err != nil {
		return "", fmt.Errorf("im message create: %w", err)
	}
	if !msgResp.Success() {
		return "", fmt.Errorf("im message create failed: code=%d msg=%s", msgResp.Code, msgResp.Msg)
	}
	if msgResp.Data != nil && msgResp.Data.MessageId != nil {
		return *msgResp.Data.MessageId, nil
	}
	return "", nil
}

// PublishCard creates a CardKit v1 entity and delivers it via im/v1/messages.
func (s *CardKitService) PublishCard(
	ctx context.Context,
	threadID, receiveIDType, cardJSON string,
	seed ExternalRef,
) (ExternalRef, error) {
	if strings.TrimSpace(threadID) == "" {
		return seed, errors.New("target thread_id is required")
	}
	if err := s.waitRate(ctx, ""); err != nil {
		return seed, err
	}

	createReq := larkcardkit.NewCreateCardReqBuilder().
		Body(larkcardkit.NewCreateCardReqBodyBuilder().
			Type("card_json").
			Data(cardJSON).
			Build()).
		Build()
	createResp, err := s.client.Cardkit.V1.Card.Create(ctx, createReq)
	if err != nil {
		return seed, fmt.Errorf("cardkit create: %w", err)
	}
	if !createResp.Success() || createResp.Data == nil || createResp.Data.CardId == nil || *createResp.Data.CardId == "" {
		return seed, fmt.Errorf("cardkit create failed: code=%d msg=%s", createResp.Code, createResp.Msg)
	}
	cardID := *createResp.Data.CardId

	msgContent, err := json.Marshal(map[string]any{
		"type": "card",
		"data": map[string]any{"card_id": cardID},
	})
	if err != nil {
		return seed, err
	}
	if err := s.waitRate(ctx, cardID); err != nil {
		return seed, err
	}
	recvType := resolveReceiveIDType(threadID, receiveIDType)
	msgReq := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(recvType).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(threadID).
			MsgType("interactive").
			Content(string(msgContent)).
			Uuid(newUUIDv4()).
			Build()).
		Build()
	msgResp, err := s.client.Im.V1.Message.Create(ctx, msgReq)
	if err != nil {
		return seed, fmt.Errorf("im message create: %w", err)
	}
	if !msgResp.Success() {
		return seed, fmt.Errorf("im message create failed: code=%d msg=%s", msgResp.Code, msgResp.Msg)
	}
	messageID := ""
	if msgResp.Data != nil && msgResp.Data.MessageId != nil {
		messageID = *msgResp.Data.MessageId
	}

	next := ExternalRef{
		CardID:            cardID,
		MessageID:         messageID,
		Sequence:          0,
		CardCreatedAt:     s.now().UTC().Format(time.RFC3339),
		ImageKeys:         cloneStringMap(seed.ImageKeys),
		LastImageUploadAt: seed.LastImageUploadAt,
	}
	s.recordHighWater(cardID, 0)
	return next, nil
}

// UpdateSurfaceCard updates an existing CardKit entity in place or rolls over when near/past 14-day expiry.
func (s *CardKitService) UpdateSurfaceCard(
	ctx context.Context,
	threadID, receiveIDType, cardJSON string,
	ref ExternalRef,
) (ExternalRef, bool, error) {
	if strings.TrimSpace(ref.CardID) == "" || s.needsRollover(ref) {
		rolled, err := s.PublishCard(ctx, threadID, receiveIDType, cardJSON, ref)
		return rolled, true, err
	}

	cardMu := s.lockForCard(ref.CardID)
	cardMu.Lock()
	defer cardMu.Unlock()

	if err := s.waitRate(ctx, ref.CardID); err != nil {
		return ref, false, err
	}

	seq, err := s.nextSequence(&ref)
	if err != nil {
		rolled, pubErr := s.PublishCard(ctx, threadID, receiveIDType, cardJSON, ref)
		return rolled, true, pubErr
	}
	req := larkcardkit.NewUpdateCardReqBuilder().
		CardId(ref.CardID).
		Body(larkcardkit.NewUpdateCardReqBodyBuilder().
			Card(larkcardkit.NewCardBuilder().
				Type("card_json").
				Data(cardJSON).
				Build()).
			Uuid(newUUIDv4()).
			Sequence(int(seq)).
			Build()).
		Build()
	resp, err := s.client.Cardkit.V1.Card.Update(ctx, req)
	if err != nil {
		return ref, false, fmt.Errorf("cardkit update: %w", err)
	}
	if !resp.Success() {
		if isCardExpiredError(resp.Code, resp.Msg) {
			rolled, pubErr := s.PublishCard(ctx, threadID, receiveIDType, cardJSON, ref)
			return rolled, true, pubErr
		}
		return ref, false, fmt.Errorf("cardkit update failed: code=%d msg=%s", resp.Code, resp.Msg)
	}
	return ref, false, nil
}

// PatchElement patches a single CardKit element using a strictly monotonic int32 sequence and idempotent UUID.
func (s *CardKitService) PatchElement(
	ctx context.Context,
	ref ExternalRef,
	elementID string,
	partial map[string]any,
) (ExternalRef, error) {
	if strings.TrimSpace(ref.CardID) == "" {
		return ref, errors.New("card_id is required for element patch")
	}
	cardMu := s.lockForCard(ref.CardID)
	cardMu.Lock()
	defer cardMu.Unlock()

	if err := s.waitRate(ctx, ref.CardID); err != nil {
		return ref, err
	}
	raw, err := json.Marshal(partial)
	if err != nil {
		return ref, err
	}
	seq, err := s.nextSequence(&ref)
	if err != nil {
		return ref, err
	}
	req := larkcardkit.NewPatchCardElementReqBuilder().
		CardId(ref.CardID).
		ElementId(elementID).
		Body(larkcardkit.NewPatchCardElementReqBodyBuilder().
			PartialElement(string(raw)).
			Uuid(newUUIDv4()).
			Sequence(int(seq)).
			Build()).
		Build()
	resp, err := s.client.Cardkit.V1.CardElement.Patch(ctx, req)
	if err != nil {
		return ref, fmt.Errorf("cardkit patch element: %w", err)
	}
	if !resp.Success() {
		return ref, fmt.Errorf("cardkit patch element failed: code=%d msg=%s", resp.Code, resp.Msg)
	}
	return ref, nil
}

// BatchUpdate executes multiple CardKit element mutations atomically with monotonic sequence and UUID.
func (s *CardKitService) BatchUpdate(
	ctx context.Context,
	ref ExternalRef,
	actions []map[string]any,
) (ExternalRef, error) {
	if strings.TrimSpace(ref.CardID) == "" {
		return ref, errors.New("card_id is required for batch update")
	}
	cardMu := s.lockForCard(ref.CardID)
	cardMu.Lock()
	defer cardMu.Unlock()

	if err := s.waitRate(ctx, ref.CardID); err != nil {
		return ref, err
	}
	raw, err := json.Marshal(actions)
	if err != nil {
		return ref, err
	}
	seq, err := s.nextSequence(&ref)
	if err != nil {
		return ref, err
	}
	req := larkcardkit.NewBatchUpdateCardReqBuilder().
		CardId(ref.CardID).
		Body(larkcardkit.NewBatchUpdateCardReqBodyBuilder().
			Actions(string(raw)).
			Uuid(newUUIDv4()).
			Sequence(int(seq)).
			Build()).
		Build()
	resp, err := s.client.Cardkit.V1.Card.BatchUpdate(ctx, req)
	if err != nil {
		return ref, fmt.Errorf("cardkit batch update: %w", err)
	}
	if !resp.Success() {
		return ref, fmt.Errorf("cardkit batch update failed: code=%d msg=%s", resp.Code, resp.Msg)
	}
	return ref, nil
}

// HandleChatReply drives streaming chat cards with 9-minute auto-downgrade and mandatory streaming_mode close.
func (s *CardKitService) HandleChatReply(ctx context.Context, p ChatReplyParams) (ChatReplyResult, error) {
	phase := strings.ToLower(strings.TrimSpace(p.Phase))
	ref := ParseExternalRef(p.RawExternalRef())
	if ref.ContentElementID == "" {
		ref.ContentElementID = defaultChatElementID
	}

	switch phase {
	case "start":
		cardJSON, err := CompileChatStreamCard(p.Text, true)
		if err != nil {
			return ChatReplyResult{}, err
		}
		created, err := s.PublishCard(ctx, p.TargetThread(), p.ReceiveIDType, cardJSON, ref)
		if err != nil {
			return ChatReplyResult{}, err
		}
		created.StreamingMode = true
		created.StreamingStartedAt = s.now().UTC().Format(time.RFC3339)
		created.ContentElementID = defaultChatElementID
		return makeChatReplyResult(created, false, false), nil

	case "delta":
		if strings.TrimSpace(ref.CardID) == "" {
			cardJSON, err := CompileChatStreamCard(p.Text, true)
			if err != nil {
				return ChatReplyResult{}, err
			}
			created, err := s.PublishCard(ctx, p.TargetThread(), p.ReceiveIDType, cardJSON, ref)
			if err != nil {
				return ChatReplyResult{}, err
			}
			created.StreamingMode = true
			created.StreamingStartedAt = s.now().UTC().Format(time.RFC3339)
			created.ContentElementID = defaultChatElementID
			return makeChatReplyResult(created, false, false), nil
		}

		downgraded := false
		if ref.StreamingMode && s.shouldDowngradeStreaming(ref) {
			nextRef, err := s.closeStreamingMode(ctx, ref)
			if err != nil {
				return makeChatReplyResult(ref, false, false), err
			}
			ref = nextRef
			ref.StreamingDowngraded = true
			downgraded = true
		}

		if ref.StreamingMode {
			nextRef, err := s.updateStreamingContent(ctx, ref, p.Text)
			if err != nil {
				return makeChatReplyResult(ref, false, downgraded), err
			}
			return makeChatReplyResult(nextRef, false, downgraded), nil
		}
		nextRef, err := s.PatchElement(ctx, ref, ref.ContentElementID, map[string]any{"content": p.Text})
		if err != nil {
			return makeChatReplyResult(ref, false, downgraded), err
		}
		return makeChatReplyResult(nextRef, false, downgraded), nil

	case "finish", "error":
		finalText := p.Text
		if phase == "error" {
			errMsg := strings.TrimSpace(p.Error)
			if errMsg != "" {
				if strings.TrimSpace(finalText) != "" {
					finalText = finalText + "\n\n**Error:** " + errMsg
				} else {
					finalText = "**Error:** " + errMsg
				}
			}
		}
		if strings.TrimSpace(ref.CardID) == "" {
			cardJSON, err := CompileChatStreamCard(finalText, false)
			if err != nil {
				return ChatReplyResult{}, err
			}
			created, err := s.PublishCard(ctx, p.TargetThread(), p.ReceiveIDType, cardJSON, ref)
			if err != nil {
				return ChatReplyResult{}, err
			}
			created.StreamingMode = false
			created.ContentElementID = defaultChatElementID
			return makeChatReplyResult(created, true, false), nil
		}

		var contentErr error
		if finalText != "" {
			if ref.StreamingMode {
				nextRef, err := s.updateStreamingContent(ctx, ref, finalText)
				if err != nil {
					contentErr = err
				} else {
					ref = nextRef
				}
			} else {
				nextRef, err := s.PatchElement(ctx, ref, ref.ContentElementID, map[string]any{"content": finalText})
				if err != nil {
					contentErr = err
				} else {
					ref = nextRef
				}
			}
		}

		closed := !ref.StreamingMode
		var closeErr error
		if ref.StreamingMode {
			nextRef, err := s.closeStreamingMode(ctx, ref)
			if err != nil {
				closeErr = err
			} else {
				ref = nextRef
				closed = true
			}
		}
		res := makeChatReplyResult(ref, closed, ref.StreamingDowngraded)
		if closeErr != nil {
			return res, closeErr
		}
		return res, contentErr

	default:
		return ChatReplyResult{}, fmt.Errorf("unsupported chat.reply phase %q", p.Phase)
	}
}

// UploadImageCached uploads PNG bytes via im/v1/images with >=15s throttling and source_hash caching.
func (s *CardKitService) UploadImageCached(
	ctx context.Context,
	ref *ExternalRef,
	sourceHash string,
	pngBytes []byte,
) (string, bool, error) {
	if ref == nil {
		return "", false, errors.New("external ref is required")
	}
	if len(pngBytes) == 0 {
		return "", false, errors.New("empty png image")
	}
	hashKey := strings.TrimSpace(sourceHash)
	if hashKey != "" && ref.ImageKeys != nil {
		if existing := strings.TrimSpace(ref.ImageKeys[hashKey]); existing != "" {
			return existing, true, nil
		}
	}
	if strings.TrimSpace(ref.LastImageUploadAt) != "" {
		if lastAt, err := time.Parse(time.RFC3339, ref.LastImageUploadAt); err == nil {
			if s.now().Sub(lastAt) < ImageUploadThrottleInterval {
				return "", false, errors.New("image upload throttled (<15s)")
			}
		}
	}
	if err := s.waitRate(ctx, ref.CardID); err != nil {
		return "", false, err
	}

	req := larkim.NewCreateImageReqBuilder().
		Body(larkim.NewCreateImageReqBodyBuilder().
			ImageType("message").
			Image(bytes.NewReader(pngBytes)).
			Build()).
		Build()
	resp, err := s.client.Im.V1.Image.Create(ctx, req)
	if err != nil {
		return "", false, fmt.Errorf("im upload image: %w", err)
	}
	if !resp.Success() || resp.Data == nil || resp.Data.ImageKey == nil || *resp.Data.ImageKey == "" {
		return "", false, fmt.Errorf("im upload image failed: code=%d msg=%s", resp.Code, resp.Msg)
	}
	imageKey := *resp.Data.ImageKey
	if ref.ImageKeys == nil {
		ref.ImageKeys = make(map[string]string)
	}
	if hashKey != "" {
		ref.ImageKeys[hashKey] = imageKey
	}
	ref.LastImageUploadAt = s.now().UTC().Format(time.RFC3339)
	return imageKey, false, nil
}

func (s *CardKitService) updateStreamingContent(ctx context.Context, ref ExternalRef, content string) (ExternalRef, error) {
	cardMu := s.lockForCard(ref.CardID)
	cardMu.Lock()
	defer cardMu.Unlock()

	if err := s.waitRate(ctx, ref.CardID); err != nil {
		return ref, err
	}
	seq, err := s.nextSequence(&ref)
	if err != nil {
		return ref, err
	}
	req := larkcardkit.NewContentCardElementReqBuilder().
		CardId(ref.CardID).
		ElementId(ref.ContentElementID).
		Body(larkcardkit.NewContentCardElementReqBodyBuilder().
			Content(content).
			Uuid(newUUIDv4()).
			Sequence(int(seq)).
			Build()).
		Build()
	resp, err := s.client.Cardkit.V1.CardElement.Content(ctx, req)
	if err != nil {
		return ref, fmt.Errorf("cardkit stream content: %w", err)
	}
	if !resp.Success() {
		return ref, fmt.Errorf("cardkit stream content failed: code=%d msg=%s", resp.Code, resp.Msg)
	}
	return ref, nil
}

func (s *CardKitService) closeStreamingMode(ctx context.Context, ref ExternalRef) (ExternalRef, error) {
	cardMu := s.lockForCard(ref.CardID)
	cardMu.Lock()
	defer cardMu.Unlock()

	if err := s.waitRate(ctx, ref.CardID); err != nil {
		return ref, err
	}
	seq, err := s.nextSequence(&ref)
	if err != nil {
		return ref, err
	}
	settingsJSON, err := json.Marshal(map[string]any{
		"config": map[string]any{
			"streaming_mode": false,
			"update_multi":   true,
			"width_mode":     "fill",
		},
	})
	if err != nil {
		return ref, err
	}
	req := larkcardkit.NewSettingsCardReqBuilder().
		CardId(ref.CardID).
		Body(larkcardkit.NewSettingsCardReqBodyBuilder().
			Settings(string(settingsJSON)).
			Uuid(newUUIDv4()).
			Sequence(int(seq)).
			Build()).
		Build()
	resp, err := s.client.Cardkit.V1.Card.Settings(ctx, req)
	if err != nil {
		return ref, fmt.Errorf("cardkit close streaming_mode: %w", err)
	}
	if !resp.Success() {
		return ref, fmt.Errorf("cardkit close streaming_mode failed: code=%d msg=%s", resp.Code, resp.Msg)
	}
	ref.StreamingMode = false
	return ref, nil
}

func (s *CardKitService) needsRollover(ref ExternalRef) bool {
	if strings.TrimSpace(ref.CardCreatedAt) == "" {
		return false
	}
	createdAt, err := time.Parse(time.RFC3339, ref.CardCreatedAt)
	if err != nil {
		return false
	}
	return s.now().Sub(createdAt) >= CardRolloverAge
}

func (s *CardKitService) shouldDowngradeStreaming(ref ExternalRef) bool {
	if strings.TrimSpace(ref.StreamingStartedAt) == "" {
		return false
	}
	startedAt, err := time.Parse(time.RFC3339, ref.StreamingStartedAt)
	if err != nil {
		return false
	}
	return s.now().Sub(startedAt) >= ChatStreamingDowngradeAge
}

func (s *CardKitService) nextSequence(ref *ExternalRef) (int32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := ref.Sequence
	if hw := s.seqHighWater[ref.CardID]; hw > cur {
		cur = hw
	}
	if cur >= math.MaxInt32 {
		return 0, errors.New("card sequence exhausted int32")
	}
	next := cur + 1
	ref.Sequence = next
	s.seqHighWater[ref.CardID] = next
	return next, nil
}

func (s *CardKitService) recordHighWater(cardID string, seq int32) {
	s.mu.Lock()
	s.seqHighWater[cardID] = seq
	s.mu.Unlock()
}

func (s *CardKitService) lockForCard(cardID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.cardLocks[cardID]
	if !ok {
		m = &sync.Mutex{}
		s.cardLocks[cardID] = m
	}
	return m
}

func (s *CardKitService) waitRate(ctx context.Context, cardID string) error {
	if err := s.globalLimiter.Wait(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(cardID) == "" {
		return nil
	}
	s.mu.Lock()
	lim, ok := s.cardLimiters[cardID]
	if !ok {
		lim = newTokenBucket(s.cfg.PerCardQPS, s.cfg.PerCardQPS, s.now, s.sleep)
		s.cardLimiters[cardID] = lim
	}
	s.mu.Unlock()
	return lim.Wait(ctx)
}

func isCardExpiredError(code int, msg string) bool {
	switch code {
	case 200710, 200711, 300301, 300309, 300317, 230099:
		return true
	}
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "expired") ||
		strings.Contains(lower, "not exist") ||
		strings.Contains(lower, "card_id invalid")
}

func resolveOpenBaseURL(domain, explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimRight(strings.TrimSpace(explicit), "/")
	}
	switch strings.ToLower(strings.TrimSpace(domain)) {
	case "lark", "global", "international":
		return lark.LarkBaseUrl
	default:
		return lark.FeishuBaseUrl
	}
}

func resolveReceiveIDType(threadID, explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	switch {
	case strings.HasPrefix(threadID, "ou_"):
		return "open_id"
	case strings.HasPrefix(threadID, "on_"):
		return "union_id"
	case strings.HasPrefix(threadID, "oc_"):
		return "chat_id"
	default:
		return "chat_id"
	}
}

func buildHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if strings.TrimSpace(proxyURL) != "" {
		parsed, err := url.Parse(strings.TrimSpace(proxyURL))
		if err != nil {
			return nil, fmt.Errorf("invalid proxy_url %q: %w", proxyURL, err)
		}
		tr.Proxy = http.ProxyURL(parsed)
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}, nil
}

func makeChatReplyResult(ref ExternalRef, streamingClosed, downgraded bool) ChatReplyResult {
	raw := ref.MarshalJSONString()
	return ChatReplyResult{
		ExternalRefJSON: raw,
		ExternalRef:     json.RawMessage(raw),
		CardID:          ref.CardID,
		MessageID:       ref.MessageID,
		Sequence:        ref.Sequence,
		StreamingClosed: streamingClosed,
		Downgraded:      downgraded,
	}
}

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func newUUIDv4() string {
	var b [16]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		now := time.Now().UnixNano()
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", now&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type tokenBucket struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) error
}

func newTokenBucket(
	rate, burst float64,
	nowFn func() time.Time,
	sleepFn func(ctx context.Context, d time.Duration) error,
) *tokenBucket {
	return &tokenBucket{
		rate:   rate,
		burst:  burst,
		tokens: burst,
		last:   nowFn(),
		now:    nowFn,
		sleep:  sleepFn,
	}
}

func (b *tokenBucket) Wait(ctx context.Context) error {
	for {
		b.mu.Lock()
		now := b.now()
		elapsed := now.Sub(b.last).Seconds()
		if elapsed > 0 {
			b.tokens = math.Min(b.burst, b.tokens+elapsed*b.rate)
			b.last = now
		}
		if b.tokens >= 1.0 {
			b.tokens -= 1.0
			b.mu.Unlock()
			return nil
		}
		deficit := 1.0 - b.tokens
		waitDur := time.Duration(math.Ceil((deficit / b.rate) * float64(time.Second)))
		if waitDur <= 0 {
			waitDur = time.Millisecond
		}
		b.mu.Unlock()

		if err := b.sleep(ctx, waitDur); err != nil {
			return err
		}
	}
}

func contextSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type stderrLarkLogger struct {
	mu sync.Mutex
}

func newStderrLarkLogger() *stderrLarkLogger {
	return &stderrLarkLogger{}
}

func (l *stderrLarkLogger) write(level string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(os.Stderr, "[feishu-sdk:%s] %s\n", level, fmt.Sprint(args...))
}

func (l *stderrLarkLogger) Debug(_ context.Context, args ...interface{}) { l.write("DEBUG", args...) }
func (l *stderrLarkLogger) Info(_ context.Context, args ...interface{})  { l.write("INFO", args...) }
func (l *stderrLarkLogger) Warn(_ context.Context, args ...interface{})  { l.write("WARN", args...) }
func (l *stderrLarkLogger) Error(_ context.Context, args ...interface{}) { l.write("ERROR", args...) }
