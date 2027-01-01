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
	"slices"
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
	maxTrackedCards      = 512
	evictTrackedCardsTo  = 384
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

type cardLockEntry struct {
	mu   sync.Mutex
	refs int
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
	cardLocks     map[string]*cardLockEntry
	seqHighWater  map[string]int32
	cardLastUsed  map[string]time.Time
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
		cardLocks:     make(map[string]*cardLockEntry),
		seqHighWater:  make(map[string]int32),
		cardLastUsed:  make(map[string]time.Time),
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
	return s.createIMMessage(ctx, target, receiveIDType, "", "text", string(contentBytes))
}

func (s *CardKitService) createIMMessage(
	ctx context.Context,
	threadID, receiveIDType, rateKey, msgType, content string,
) (string, error) {
	if err := s.waitRate(ctx, rateKey); err != nil {
		return "", err
	}
	recvType := resolveReceiveIDType(threadID, receiveIDType)
	msgReq := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(recvType).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(threadID).
			MsgType(msgType).
			Content(content).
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
	messageID, err := s.createIMMessage(ctx, threadID, receiveIDType, cardID, "interactive", string(msgContent))
	if err != nil {
		return seed, err
	}

	next := ExternalRef{
		CardID:            cardID,
		MessageID:         messageID,
		Sequence:          0,
		CardCreatedAt:     s.now().UTC().Format(time.RFC3339),
		ImageKeys:         cloneMap(seed.ImageKeys),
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

	releaseCardLock := s.acquireCardLock(ref.CardID)
	defer releaseCardLock()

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
	raw, err := json.Marshal(partial)
	if err != nil {
		return ref, err
	}
	return s.withCardSequence(ctx, ref, "cardkit patch element", func(seq int) (bool, int, string, error) {
		req := larkcardkit.NewPatchCardElementReqBuilder().
			CardId(ref.CardID).
			ElementId(elementID).
			Body(larkcardkit.NewPatchCardElementReqBodyBuilder().
				PartialElement(string(raw)).
				Uuid(newUUIDv4()).
				Sequence(seq).
				Build()).
			Build()
		resp, err := s.client.Cardkit.V1.CardElement.Patch(ctx, req)
		if err != nil {
			return false, 0, "", err
		}
		return resp.Success(), resp.Code, resp.Msg, nil
	})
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
	raw, err := json.Marshal(actions)
	if err != nil {
		return ref, err
	}
	return s.withCardSequence(ctx, ref, "cardkit batch update", func(seq int) (bool, int, string, error) {
		req := larkcardkit.NewBatchUpdateCardReqBuilder().
			CardId(ref.CardID).
			Body(larkcardkit.NewBatchUpdateCardReqBodyBuilder().
				Actions(string(raw)).
				Uuid(newUUIDv4()).
				Sequence(seq).
				Build()).
			Build()
		resp, err := s.client.Cardkit.V1.Card.BatchUpdate(ctx, req)
		if err != nil {
			return false, 0, "", err
		}
		return resp.Success(), resp.Code, resp.Msg, nil
	})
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
		created, err := s.publishChatCard(ctx, p, ref, p.Text, true)
		if err != nil {
			return ChatReplyResult{}, err
		}
		return makeChatReplyResult(created, false, false), nil

	case "delta":
		if strings.TrimSpace(ref.CardID) == "" {
			created, err := s.publishChatCard(ctx, p, ref, p.Text, true)
			if err != nil {
				return ChatReplyResult{}, err
			}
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

		nextRef, err := s.writeChatContent(ctx, ref, p.Text)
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
			created, err := s.publishChatCard(ctx, p, ref, finalText, false)
			if err != nil {
				return ChatReplyResult{}, err
			}
			return makeChatReplyResult(created, true, false), nil
		}

		var contentErr error
		if finalText != "" {
			if nextRef, err := s.writeChatContent(ctx, ref, finalText); err != nil {
				contentErr = err
			} else {
				ref = nextRef
			}
		}

		closed := !ref.StreamingMode
		var closeErr error
		if ref.StreamingMode {
			if nextRef, err := s.closeStreamingMode(ctx, ref); err != nil {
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

func (s *CardKitService) publishChatCard(
	ctx context.Context,
	p ChatReplyParams,
	ref ExternalRef,
	text string,
	streaming bool,
) (ExternalRef, error) {
	cardJSON, err := CompileChatStreamCard(text, streaming)
	if err != nil {
		return ExternalRef{}, err
	}
	created, err := s.PublishCard(ctx, p.TargetThread(), p.ReceiveIDType, cardJSON, ref)
	if err != nil {
		return ExternalRef{}, err
	}
	created.StreamingMode = streaming
	if streaming {
		created.StreamingStartedAt = s.now().UTC().Format(time.RFC3339)
	}
	created.ContentElementID = defaultChatElementID
	return created, nil
}

func (s *CardKitService) writeChatContent(ctx context.Context, ref ExternalRef, content string) (ExternalRef, error) {
	if ref.StreamingMode {
		return s.updateStreamingContent(ctx, ref, content)
	}
	return s.PatchElement(ctx, ref, ref.ContentElementID, map[string]any{"content": content})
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
	if elapsed, ok := s.elapsedSinceRFC3339(ref.LastImageUploadAt); ok && elapsed < ImageUploadThrottleInterval {
		return "", false, errors.New("image upload throttled (<15s)")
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

// DownloadMessageImage downloads an inbound Feishu image resource bounded by maxBytes.
func (s *CardKitService) DownloadMessageImage(
	ctx context.Context,
	messageID, imageKey string,
	maxBytes int64,
) ([]byte, string, string, error) {
	mid := strings.TrimSpace(messageID)
	key := strings.TrimSpace(imageKey)
	if mid == "" || key == "" {
		return nil, "", "", errors.New("message_id and image_key are required")
	}
	if maxBytes <= 0 || maxBytes > maxInboundAttachmentBytes {
		maxBytes = maxInboundAttachmentBytes
	}

	req := larkim.NewGetMessageResourceReqBuilder().
		MessageId(mid).
		FileKey(key).
		Type("image").
		Build()
	resp, err := s.client.Im.V1.MessageResource.Get(ctx, req)
	if err != nil {
		return nil, "", "", fmt.Errorf("download feishu image %s: %w", key, err)
	}
	if !resp.Success() {
		return nil, "", "", formatFeishuResourceError(key, resp.Code, resp.Msg)
	}
	if resp.File == nil {
		return nil, "", "", fmt.Errorf("download feishu image %s: empty response body", key)
	}
	if closer, ok := resp.File.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}

	data, err := io.ReadAll(io.LimitReader(resp.File, maxBytes+1))
	if err != nil {
		return nil, "", "", fmt.Errorf("read feishu image %s: %w", key, err)
	}
	if len(data) == 0 {
		return nil, "", "", fmt.Errorf("download feishu image %s: zero-byte image", key)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", "", fmt.Errorf("feishu image %s exceeds max size (%d MiB)", key, maxBytes>>20)
	}

	mimeType := detectInboundImageMIME(data, resp.ApiResp)
	fileName := strings.TrimSpace(resp.FileName)
	if fileName == "" {
		fileName = key + extForImageMIME(mimeType)
	}
	return data, fileName, mimeType, nil
}

func formatFeishuResourceError(imageKey string, code int, msg string) error {
	low := strings.ToLower(strings.TrimSpace(msg))
	if code == 99991672 || code == 99991663 || code == 99991679 ||
		strings.Contains(low, "im:resource") || strings.Contains(low, "permission") ||
		strings.Contains(low, "scope") || strings.Contains(low, "no authority") {
		return fmt.Errorf(
			"飞书下载图片失败 (code=%d): 缺少应用权限 im:resource，请在飞书开放平台开通「获取消息中资源文件 (im:resource)」权限后重新发布应用 (%s)",
			code, strings.TrimSpace(msg),
		)
	}
	return fmt.Errorf("download feishu image %s failed: code=%d msg=%s", imageKey, code, strings.TrimSpace(msg))
}

func detectInboundImageMIME(data []byte, rawResp *larkcore.ApiResp) string {
	detected := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	if rawResp != nil && rawResp.Header != nil {
		hdr := strings.ToLower(strings.TrimSpace(strings.Split(rawResp.Header.Get("Content-Type"), ";")[0]))
		if strings.HasPrefix(hdr, "image/") {
			return hdr
		}
	}
	return "image/png"
}

func extForImageMIME(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/bmp":
		return ".bmp"
	default:
		return ".png"
	}
}

func (s *CardKitService) withCardSequence(
	ctx context.Context,
	ref ExternalRef,
	op string,
	fn func(seq int) (bool, int, string, error),
) (ExternalRef, error) {
	releaseCardLock := s.acquireCardLock(ref.CardID)
	defer releaseCardLock()

	if err := s.waitRate(ctx, ref.CardID); err != nil {
		return ref, err
	}
	seq, err := s.nextSequence(&ref)
	if err != nil {
		return ref, err
	}
	ok, code, msg, err := fn(int(seq))
	if err != nil {
		return ref, fmt.Errorf("%s: %w", op, err)
	}
	if !ok {
		return ref, fmt.Errorf("%s failed: code=%d msg=%s", op, code, msg)
	}
	return ref, nil
}

func (s *CardKitService) updateStreamingContent(ctx context.Context, ref ExternalRef, content string) (ExternalRef, error) {
	return s.withCardSequence(ctx, ref, "cardkit stream content", func(seq int) (bool, int, string, error) {
		req := larkcardkit.NewContentCardElementReqBuilder().
			CardId(ref.CardID).
			ElementId(ref.ContentElementID).
			Body(larkcardkit.NewContentCardElementReqBodyBuilder().
				Content(content).
				Uuid(newUUIDv4()).
				Sequence(seq).
				Build()).
			Build()
		resp, err := s.client.Cardkit.V1.CardElement.Content(ctx, req)
		if err != nil {
			return false, 0, "", err
		}
		return resp.Success(), resp.Code, resp.Msg, nil
	})
}

func (s *CardKitService) closeStreamingMode(ctx context.Context, ref ExternalRef) (ExternalRef, error) {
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
	nextRef, err := s.withCardSequence(ctx, ref, "cardkit close streaming_mode", func(seq int) (bool, int, string, error) {
		req := larkcardkit.NewSettingsCardReqBuilder().
			CardId(ref.CardID).
			Body(larkcardkit.NewSettingsCardReqBodyBuilder().
				Settings(string(settingsJSON)).
				Uuid(newUUIDv4()).
				Sequence(seq).
				Build()).
			Build()
		resp, err := s.client.Cardkit.V1.Card.Settings(ctx, req)
		if err != nil {
			return false, 0, "", err
		}
		return resp.Success(), resp.Code, resp.Msg, nil
	})
	if err != nil {
		return nextRef, err
	}
	nextRef.StreamingMode = false
	return nextRef, nil
}

func (s *CardKitService) elapsedSinceRFC3339(raw string) (time.Duration, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	ts, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return 0, false
	}
	return s.now().Sub(ts), true
}

func (s *CardKitService) needsRollover(ref ExternalRef) bool {
	elapsed, ok := s.elapsedSinceRFC3339(ref.CardCreatedAt)
	return ok && elapsed >= CardRolloverAge
}

func (s *CardKitService) shouldDowngradeStreaming(ref ExternalRef) bool {
	elapsed, ok := s.elapsedSinceRFC3339(ref.StreamingStartedAt)
	return ok && elapsed >= ChatStreamingDowngradeAge
}

func (s *CardKitService) touchCardLocked(cardID string) {
	if cardID == "" {
		return
	}
	s.cardLastUsed[cardID] = s.now()
	if len(s.cardLastUsed) <= maxTrackedCards {
		return
	}
	type cardAge struct {
		id string
		at time.Time
	}
	ages := make([]cardAge, 0, len(s.cardLastUsed)-1)
	for id, at := range s.cardLastUsed {
		if id != cardID {
			ages = append(ages, cardAge{id: id, at: at})
		}
	}
	slices.SortFunc(ages, func(a, b cardAge) int { return a.at.Compare(b.at) })
	for _, cand := range ages {
		if len(s.cardLastUsed) <= evictTrackedCardsTo {
			break
		}
		if e := s.cardLocks[cand.id]; e != nil {
			if e.refs > 0 {
				continue
			}
			delete(s.cardLocks, cand.id)
		}
		delete(s.cardLimiters, cand.id)
		delete(s.seqHighWater, cand.id)
		delete(s.cardLastUsed, cand.id)
	}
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
	s.touchCardLocked(ref.CardID)
	return next, nil
}

func (s *CardKitService) recordHighWater(cardID string, seq int32) {
	s.mu.Lock()
	s.seqHighWater[cardID] = seq
	s.touchCardLocked(cardID)
	s.mu.Unlock()
}

func (s *CardKitService) acquireCardLock(cardID string) func() {
	s.mu.Lock()
	e, ok := s.cardLocks[cardID]
	if !ok {
		e = &cardLockEntry{}
		s.cardLocks[cardID] = e
	}
	e.refs++
	s.touchCardLocked(cardID)
	s.mu.Unlock()

	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		s.mu.Lock()
		e.refs--
		s.mu.Unlock()
	}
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
	s.touchCardLocked(cardID)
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

func parseProxyFunc(proxyURL string) (func(*http.Request) (*url.URL, error), error) {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return nil, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy_url %q: %w", proxyURL, err)
	}
	return http.ProxyURL(parsed), nil
}

func buildHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	proxyFn, err := parseProxyFunc(proxyURL)
	if err != nil {
		return nil, err
	}
	if proxyFn != nil {
		tr.Proxy = proxyFn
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
