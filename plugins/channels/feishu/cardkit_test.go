package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

type recordedFeishuCall struct {
	Method string
	Path   string
	Body   string
}

type mockFeishuAPI struct {
	server *httptest.Server

	mu              sync.Mutex
	calls           []recordedFeishuCall
	cardSeqs        map[string][]int
	uuids           map[string]int
	cardCounter     atomic.Int32
	msgCounter      atomic.Int32
	imgCounter      atomic.Int32
	expireNextCard  bool
	failNextContent bool
	resources       map[string][]byte
	resourceErrCode int
	resourceErrMsg  string
}

func newMockFeishuAPI(t *testing.T) *mockFeishuAPI {
	t.Helper()
	m := &mockFeishuAPI{
		cardSeqs: make(map[string][]int),
		uuids:    make(map[string]int),
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockFeishuAPI) handle(w http.ResponseWriter, r *http.Request) {
	bodyBytes, _ := io.ReadAll(r.Body)
	bodyStr := string(bodyBytes)

	m.mu.Lock()
	m.calls = append(m.calls, recordedFeishuCall{
		Method: r.Method,
		Path:   r.URL.Path,
		Body:   bodyStr,
	})
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"t-mock-token","expire":7200}`))

	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/cardkit/v1/cards":
		id := fmt.Sprintf("card_%d", m.cardCounter.Add(1))
		_, _ = fmt.Fprintf(w, `{"code":0,"msg":"ok","data":{"card_id":"%s"}}`, id)

	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/im/v1/messages":
		id := fmt.Sprintf("om_%d", m.msgCounter.Add(1))
		_, _ = fmt.Fprintf(w, `{"code":0,"msg":"ok","data":{"message_id":"%s"}}`, id)

	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"):
		id := fmt.Sprintf("om_reply_%d", m.msgCounter.Add(1))
		_, _ = fmt.Fprintf(w, `{"code":0,"msg":"ok","data":{"message_id":"%s"}}`, id)

	case r.Method == http.MethodGet &&
		strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages/") &&
		strings.Contains(r.URL.Path, "/resources/"):
		m.mu.Lock()
		errCode := m.resourceErrCode
		errMsg := m.resourceErrMsg
		idx := strings.Index(r.URL.Path, "/resources/")
		key := r.URL.Path[idx+len("/resources/"):]
		data, ok := m.resources[key]
		m.mu.Unlock()
		if errCode != 0 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"code":%d,"msg":%q}`, errCode, errMsg)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"msg":"resource not found"}`))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.png"`, key))
		_, _ = w.Write(data)

	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/im/v1/images":
		id := fmt.Sprintf("img_v3_%d", m.imgCounter.Add(1))
		_, _ = fmt.Fprintf(w, `{"code":0,"msg":"ok","data":{"image_key":"%s"}}`, id)

	case strings.HasPrefix(r.URL.Path, "/open-apis/cardkit/v1/cards/"):
		m.handleCardMutation(w, r, bodyBytes)

	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":404,"msg":"not found"}`))
	}
}

func (m *mockFeishuAPI) handleCardMutation(w http.ResponseWriter, r *http.Request, body []byte) {
	rest := strings.TrimPrefix(r.URL.Path, "/open-apis/cardkit/v1/cards/")
	cardID := strings.Split(rest, "/")[0]

	var payload struct {
		Sequence int    `json:"sequence"`
		UUID     string `json:"uuid"`
	}
	_ = json.Unmarshal(body, &payload)

	m.mu.Lock()
	if m.expireNextCard && r.Method == http.MethodPut && !strings.Contains(rest, "/elements/") {
		m.expireNextCard = false
		m.mu.Unlock()
		_, _ = w.Write([]byte(`{"code":200710,"msg":"card entity expired"}`))
		return
	}
	if m.failNextContent && strings.HasSuffix(r.URL.Path, "/content") {
		m.failNextContent = false
		m.mu.Unlock()
		_, _ = w.Write([]byte(`{"code":500,"msg":"transient content error"}`))
		return
	}
	m.cardSeqs[cardID] = append(m.cardSeqs[cardID], payload.Sequence)
	if payload.UUID != "" {
		m.uuids[payload.UUID]++
	}
	m.mu.Unlock()

	_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{}}`))
}

func (m *mockFeishuAPI) snapshotCalls() []recordedFeishuCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedFeishuCall, len(m.calls))
	copy(out, m.calls)
	return out
}

func (m *mockFeishuAPI) sequencesFor(cardID string) []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]int, len(m.cardSeqs[cardID]))
	copy(out, m.cardSeqs[cardID])
	return out
}

func TestCardKitSequenceMonotonicityPatchBatchAnd14DayRollover(t *testing.T) {
	api := newMockFeishuAPI(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	svc, err := NewCardKitService(CardKitConfig{
		BaseURL:    api.server.URL,
		AppID:      "cli_test",
		AppSecret:  "sec_test",
		HTTPClient: api.server.Client(),
		Now:        func() time.Time { return now },
		Sleep:      func(_ context.Context, _ time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewCardKitService: %v", err)
	}

	cardJSON := `{"schema":"2.0","config":{"update_multi":true,"width_mode":"fill"},"body":{"elements":[]}}`
	ref, err := svc.PublishCard(context.Background(), "oc_chat_1", "", cardJSON, ExternalRef{})
	if err != nil {
		t.Fatalf("PublishCard: %v", err)
	}
	if ref.CardID != "card_1" || ref.MessageID != "om_1" || ref.Sequence != 0 {
		t.Fatalf("unexpected published ref: %+v", ref)
	}

	ref, rolled, err := svc.UpdateSurfaceCard(context.Background(), "oc_chat_1", "", cardJSON, ref)
	if err != nil || rolled || ref.Sequence != 1 {
		t.Fatalf("first update: ref=%+v rolled=%v err=%v", ref, rolled, err)
	}
	ref, err = svc.PatchElement(context.Background(), ref, "el_1", map[string]any{"content": "patched"})
	if err != nil || ref.Sequence != 2 {
		t.Fatalf("patch element: ref=%+v err=%v", ref, err)
	}
	ref, err = svc.BatchUpdate(context.Background(), ref, []map[string]any{{"type": "update_element", "data": map[string]any{}}})
	if err != nil || ref.Sequence != 3 {
		t.Fatalf("batch update: ref=%+v err=%v", ref, err)
	}

	seqs := api.sequencesFor("card_1")
	if len(seqs) != 3 || seqs[0] != 1 || seqs[1] != 2 || seqs[2] != 3 {
		t.Fatalf("expected monotonic sequences [1 2 3], got %v", seqs)
	}

	now = now.Add(13*24*time.Hour + 13*time.Hour)
	rolledRef, rolled, err := svc.UpdateSurfaceCard(context.Background(), "oc_chat_1", "", cardJSON, ref)
	if err != nil {
		t.Fatalf("13.5-day rollover update failed: %v", err)
	}
	if !rolled || rolledRef.CardID != "card_2" || rolledRef.Sequence != 0 {
		t.Fatalf("expected rollover to card_2: rolled=%v ref=%+v", rolled, rolledRef)
	}

	api.mu.Lock()
	api.expireNextCard = true
	api.mu.Unlock()
	expiredRollRef, rolled, err := svc.UpdateSurfaceCard(context.Background(), "oc_chat_1", "", cardJSON, rolledRef)
	if err != nil {
		t.Fatalf("expired error rollover failed: %v", err)
	}
	if !rolled || expiredRollRef.CardID != "card_3" {
		t.Fatalf("expected rollover on expired code to card_3: rolled=%v ref=%+v", rolled, expiredRollRef)
	}
}

func TestChatReplyStreamingMode9MinDowngradeAndMandatoryClose(t *testing.T) {
	api := newMockFeishuAPI(t)
	now := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	svc, err := NewCardKitService(CardKitConfig{
		BaseURL:    api.server.URL,
		AppID:      "cli_test",
		AppSecret:  "sec_test",
		HTTPClient: api.server.Client(),
		Now:        func() time.Time { return now },
		Sleep:      func(_ context.Context, _ time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewCardKitService: %v", err)
	}

	startRes, err := svc.HandleChatReply(context.Background(), ChatReplyParams{
		ThreadID: "oc_chat_chat",
		Phase:    "start",
		Text:     "Hello",
	})
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}
	deltaRes, err := svc.HandleChatReply(context.Background(), ChatReplyParams{
		ThreadID:        "oc_chat_chat",
		Phase:           "delta",
		Text:            "Hello world",
		ExternalRefJSON: startRes.ExternalRefJSON,
	})
	if err != nil || deltaRes.Downgraded {
		t.Fatalf("early delta failed: res=%+v err=%v", deltaRes, err)
	}

	now = now.Add(9*time.Minute + 5*time.Second)
	downRes, err := svc.HandleChatReply(context.Background(), ChatReplyParams{
		ThreadID:        "oc_chat_chat",
		Phase:           "delta",
		Text:            "Hello world after 9 minutes",
		ExternalRefJSON: deltaRes.ExternalRefJSON,
	})
	if err != nil || !downRes.Downgraded {
		t.Fatalf("expected 9-min auto-downgrade: res=%+v err=%v", downRes, err)
	}

	finishRes, err := svc.HandleChatReply(context.Background(), ChatReplyParams{
		ThreadID:        "oc_chat_chat",
		Phase:           "finish",
		Text:            "Final answer",
		ExternalRefJSON: downRes.ExternalRefJSON,
	})
	if err != nil || !finishRes.StreamingClosed {
		t.Fatalf("finish failed: res=%+v err=%v", finishRes, err)
	}

	calls := api.snapshotCalls()
	var sawStreamConfig, sawStreamContent, sawCloseSettings, sawElementPatch bool
	for _, c := range calls {
		if c.Method == http.MethodPost && strings.HasSuffix(c.Path, "/open-apis/cardkit/v1/cards") &&
			strings.Contains(c.Body, `\"streaming_config\"`) && strings.Contains(c.Body, `\"print_strategy\":\"fast\"`) {
			sawStreamConfig = true
		}
		if c.Method == http.MethodPut && strings.HasSuffix(c.Path, "/elements/chat_body/content") {
			sawStreamContent = true
		}
		if c.Method == http.MethodPatch && strings.HasSuffix(c.Path, "/settings") && strings.Contains(c.Body, `\"streaming_mode\":false`) {
			sawCloseSettings = true
		}
		if c.Method == http.MethodPatch && strings.HasSuffix(c.Path, "/elements/chat_body") {
			sawElementPatch = true
		}
	}
	if !sawStreamConfig || !sawStreamContent || !sawCloseSettings || !sawElementPatch {
		t.Fatalf("missing expected calls: config=%v content=%v settingsClose=%v patch=%v",
			sawStreamConfig, sawStreamContent, sawCloseSettings, sawElementPatch)
	}

	errStart, err := svc.HandleChatReply(context.Background(), ChatReplyParams{
		ThreadID: "oc_chat_err",
		Phase:    "start",
		Text:     "Working",
	})
	if err != nil {
		t.Fatalf("error-case start failed: %v", err)
	}
	api.mu.Lock()
	api.failNextContent = true
	api.mu.Unlock()
	errClose, _ := svc.HandleChatReply(context.Background(), ChatReplyParams{
		ThreadID:        "oc_chat_err",
		Phase:           "error",
		Text:            "Partial",
		Error:           "tool crashed",
		ExternalRefJSON: errStart.ExternalRefJSON,
	})
	if !errClose.StreamingClosed {
		t.Fatalf("streaming_mode MUST be closed even on error phase: %+v", errClose)
	}
}

func TestImageUploadCacheAnd15SecondThrottle(t *testing.T) {
	api := newMockFeishuAPI(t)
	now := time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC)
	svc, err := NewCardKitService(CardKitConfig{
		BaseURL:    api.server.URL,
		AppID:      "cli_test",
		AppSecret:  "sec_test",
		HTTPClient: api.server.Client(),
		Now:        func() time.Time { return now },
		Sleep:      func(_ context.Context, _ time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewCardKitService: %v", err)
	}

	ref := ExternalRef{CardID: "card_img"}
	key1, cached, err := svc.UploadImageCached(context.Background(), &ref, "hash_a", []byte{0x89, 'P', 'N', 'G'})
	if err != nil || cached || key1 == "" {
		t.Fatalf("first upload failed: key=%q cached=%v err=%v", key1, cached, err)
	}

	key1Again, cached, err := svc.UploadImageCached(context.Background(), &ref, "hash_a", []byte{0x89, 'P', 'N', 'G'})
	if err != nil || !cached || key1Again != key1 {
		t.Fatalf("expected cache hit for same source_hash: key=%q cached=%v err=%v", key1Again, cached, err)
	}

	now = now.Add(5 * time.Second)
	if _, _, err := svc.UploadImageCached(context.Background(), &ref, "hash_b", []byte{0x89, 'P', 'N', 'G'}); err == nil {
		t.Fatalf("expected upload within 15s throttle window to be rejected")
	}

	now = now.Add(11 * time.Second)
	key2, cached, err := svc.UploadImageCached(context.Background(), &ref, "hash_b", []byte{0x89, 'P', 'N', 'G'})
	if err != nil || cached || key2 == "" || key2 == key1 {
		t.Fatalf("post-throttle upload failed: key=%q cached=%v err=%v", key2, cached, err)
	}
	if api.imgCounter.Load() != 2 {
		t.Fatalf("expected exactly 2 im/v1/images uploads, got %d", api.imgCounter.Load())
	}
}

func TestRateLimiterPerCard5QPSAndGlobal30QPS(t *testing.T) {
	now := time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
	var slept []time.Duration
	sleepFn := func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		now = now.Add(d)
		return nil
	}

	bucket := newTokenBucket(PerCardRateLimitQPS, PerCardRateLimitQPS, func() time.Time { return now }, sleepFn)
	for i := 0; i < 8; i++ {
		if err := bucket.Wait(context.Background()); err != nil {
			t.Fatalf("Wait %d: %v", i, err)
		}
	}
	if len(slept) != 3 {
		t.Fatalf("expected 3 throttled waits after 5-token burst, got %d (%v)", len(slept), slept)
	}
	for _, d := range slept {
		if d < 190*time.Millisecond || d > 210*time.Millisecond {
			t.Fatalf("expected ~200ms per-token pacing at 5 QPS, got %v", d)
		}
	}

	slept = nil
	global := newTokenBucket(GlobalRateLimitQPS, GlobalRateLimitQPS, func() time.Time { return now }, sleepFn)
	for i := 0; i < 31; i++ {
		if err := global.Wait(context.Background()); err != nil {
			t.Fatalf("global Wait %d: %v", i, err)
		}
	}
	if len(slept) != 1 || slept[0] < 30*time.Millisecond {
		t.Fatalf("expected global 30 QPS throttle on 31st request, got %v", slept)
	}
}

func TestWSBridge3SecondACKGuardAndMessageForwarding(t *testing.T) {
	fastBridge, err := NewWSBridge(WSBridgeConfig{
		AppID:            "cli_ws",
		AppSecret:        "sec_ws",
		ActionACKTimeout: 80 * time.Millisecond,
		OnAction: func(_ context.Context, params InboundActionParams) (InboundActionResult, error) {
			if params.ActionID != "refresh" || params.SurfaceID != "exp_1" {
				t.Errorf("unexpected action params: %+v", params)
			}
			return InboundActionResult{OK: true, Toast: "已刷新", ToastType: "success"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewWSBridge fast: %v", err)
	}

	ev := &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev_act_1"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_user_1"},
			Context:  &callback.Context{OpenChatID: "oc_1", OpenMessageID: "om_1"},
			Action: &callback.CallBackAction{
				Value: map[string]any{"surface_id": "exp_1", "action_id": "refresh"},
			},
		},
	}
	resp, err := fastBridge.HandleCardActionEvent(context.Background(), ev)
	if err != nil || resp == nil || resp.Toast == nil {
		t.Fatalf("fast action response invalid: resp=%+v err=%v", resp, err)
	}
	if resp.Toast.Content != "已刷新" || resp.Toast.Type != "success" {
		t.Fatalf("unexpected fast toast: %+v", resp.Toast)
	}

	slowDone := make(chan struct{})
	slowBridge, err := NewWSBridge(WSBridgeConfig{
		AppID:            "cli_ws",
		AppSecret:        "sec_ws",
		ActionACKTimeout: 60 * time.Millisecond,
		OnAction: func(ctx context.Context, _ InboundActionParams) (InboundActionResult, error) {
			defer close(slowDone)
			select {
			case <-time.After(300 * time.Millisecond):
			case <-ctx.Done():
			}
			return InboundActionResult{OK: true, Toast: "too late"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewWSBridge slow: %v", err)
	}

	start := time.Now()
	slowResp, err := slowBridge.HandleCardActionEvent(context.Background(), ev)
	elapsed := time.Since(start)
	if err != nil || slowResp == nil || slowResp.Toast == nil {
		t.Fatalf("slow action response invalid: resp=%+v err=%v", slowResp, err)
	}
	if slowResp.Toast.Content != FallbackActionToastText {
		t.Fatalf("got toast %q, want %q", slowResp.Toast.Content, FallbackActionToastText)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("ACK guard took too long: %v", elapsed)
	}

	msgCh := make(chan InboundMessageParams, 1)
	msgBridge, err := NewWSBridge(WSBridgeConfig{
		AppID:     "cli_ws",
		AppSecret: "sec_ws",
		OnMessage: func(_ context.Context, params InboundMessageParams) error {
			msgCh <- params
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewWSBridge msg: %v", err)
	}
	openID := "ou_alice"
	senderType := "user"
	chatID := "oc_group_1"
	msgID := "om_msg_1"
	chatType := "group"
	msgType := "text"
	content := `{"text":"@_user_1 /bind 123456"}`
	if err := msgBridge.HandleMessageEvent(context.Background(), &larkim.P2MessageReceiveV1{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev_msg_1"}},
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{
				SenderType: &senderType,
				SenderId:   &larkim.UserId{OpenId: &openID},
			},
			Message: &larkim.EventMessage{
				ChatId:      &chatID,
				MessageId:   &msgID,
				ChatType:    &chatType,
				MessageType: &msgType,
				Content:     &content,
				Mentions:    []*larkim.MentionEvent{{}},
			},
		},
	}); err != nil {
		t.Fatalf("HandleMessageEvent: %v", err)
	}

	select {
	case got := <-msgCh:
		if got.EventID != "ev_msg_1" || got.SenderID != "ou_alice" || got.Text != "/bind 123456" || !got.IsGroup || !got.Mentioned {
			t.Fatalf("unexpected inbound.message payload: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for forwarded inbound.message")
	}
}

func TestWirePeerEndToEndChannelV1LifecycleAndPreviewCapture(t *testing.T) {
	api := newMockFeishuAPI(t)

	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()

	plugin := NewPlugin()
	plugin.disableWS = true
	pluginPeer := NewWirePeer(hostToPluginR, pluginToHostW, plugin.HandleRPC)
	plugin.AttachPeer(pluginPeer)

	var captureCalls atomic.Int32

	hostPeer := NewWirePeer(pluginToHostR, hostToPluginW, func(_ context.Context, method string, raw json.RawMessage) (any, *RPCError) {
		if method == "host.capture_preview" {
			captureCalls.Add(1)
			return CapturePreviewResult{
				Available: true,
				PNGBase64: base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A}),
				MimeType:  "image/png",
			}, nil
		}
		return nil, &RPCError{Code: -32601, Message: "unknown host method"}
	})

	pluginDone := make(chan error, 1)
	go func() {
		pluginDone <- pluginPeer.Run()
	}()
	hostDone := make(chan error, 1)
	go func() {
		hostDone <- hostPeer.Run()
	}()
	t.Cleanup(func() {
		_ = hostToPluginW.Close()
		_ = pluginToHostW.Close()
		<-pluginDone
		<-hostDone
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var initRes InitializeResult
	if err := hostPeer.Call(ctx, "channel.initialize", InitializeParams{ProtocolVersion: 1}, &initRes); err != nil {
		t.Fatalf("channel.initialize: %v", err)
	}
	if initRes.ProtocolVersion != 1 || initRes.ID != "feishu" || !initRes.Capabilities.NativeChart {
		t.Fatalf("unexpected initialize result: %+v", initRes)
	}

	var cfgRes ConfigureResult
	if err := hostPeer.Call(ctx, "channel.configure", ConfigureParams{
		Enabled: true,
		Settings: map[string]any{
			"domain":   "feishu",
			"base_url": api.server.URL,
			"app_id":   "cli_wire_test",
		},
		Secrets: map[string]string{
			"app_secret": "sec_wire_test",
		},
	}, &cfgRes); err != nil || !cfgRes.OK {
		t.Fatalf("channel.configure failed: res=%+v err=%v", cfgRes, err)
	}

	var testRes TestResult
	if err := hostPeer.Call(ctx, "channel.test", TestParams{}, &testRes); err != nil || !testRes.OK {
		t.Fatalf("channel.test failed: res=%+v err=%v", testRes, err)
	}

	var pubRes SurfaceRefResult
	if err := hostPeer.Call(ctx, "surface.publish", SurfacePublishParams{
		SurfaceID:        "board_1",
		ExternalThreadID: "oc_wire_1",
		Snapshot: SurfaceSnapshot{
			SurfaceID: "board_1",
			Title:     "Wire Board",
			Status:    "running",
			Revision:  1,
			Blocks: []SurfaceBlock{
				{
					NodeID: "vis_1",
					Kind:   "visual_fallback",
					Visual: &VisualFallbackBlock{
						Kind:        "svg",
						Title:       "Topology",
						Source:      "<svg/>",
						SourceHash:  "hash_topo_1",
						TextSummary: "topology fallback",
					},
				},
			},
		},
	}, &pubRes); err != nil {
		t.Fatalf("surface.publish: %v", err)
	}
	if pubRes.CardID == "" || pubRes.MessageID == "" || captureCalls.Load() != 1 {
		t.Fatalf("unexpected publish result: %+v captures=%d", pubRes, captureCalls.Load())
	}

	var updRes SurfaceRefResult
	if err := hostPeer.Call(ctx, "surface.update", SurfaceUpdateParams{
		SurfaceID:        "board_1",
		ExternalThreadID: "oc_wire_1",
		ExternalRefJSON:  pubRes.ExternalRefJSON,
		Snapshot: SurfaceSnapshot{
			SurfaceID: "board_1",
			Title:     "Wire Board",
			Status:    "ok",
			Revision:  2,
			Blocks: []SurfaceBlock{
				{
					NodeID: "vis_1",
					Kind:   "visual_fallback",
					Visual: &VisualFallbackBlock{
						Kind:        "svg",
						Title:       "Topology",
						Source:      "<svg/>",
						SourceHash:  "hash_topo_1",
						TextSummary: "topology fallback",
					},
				},
			},
		},
	}, &updRes); err != nil {
		t.Fatalf("surface.update: %v", err)
	}
	if updRes.Sequence != 1 || captureCalls.Load() != 1 {
		t.Fatalf("expected sequence=1 and cached preview (captures=1), got seq=%d captures=%d", updRes.Sequence, captureCalls.Load())
	}

	var alertRes SurfaceAlertResult
	if err := hostPeer.Call(ctx, "surface.alert", SurfaceAlertParams{
		SurfaceID: "board_1",
		ThreadID:  "oc_wire_1",
		Severity:  "error",
		Title:     "Loss NaN",
		Message:   "Training diverged at step 4200",
		Metric:    "loss",
		Value:     "NaN",
	}, &alertRes); err != nil || alertRes.MessageID == "" {
		t.Fatalf("surface.alert failed: res=%+v err=%v", alertRes, err)
	}

	var appRes ApprovalPromptResult
	if err := hostPeer.Call(ctx, "approval.prompt", ApprovalPromptParams{
		ApprovalID: "apr_1",
		SurfaceID:  "board_1",
		ThreadID:   "oc_wire_1",
		Title:      "Stop Experiment",
		Summary:    "Terminate training job PID 4210",
		RiskLevel:  "high",
	}, &appRes); err != nil || appRes.CardID == "" {
		t.Fatalf("approval.prompt failed: res=%+v err=%v", appRes, err)
	}

	var shutRes ShutdownResult
	if err := hostPeer.Call(ctx, "channel.shutdown", ShutdownParams{Reason: "test"}, &shutRes); err != nil || !shutRes.OK {
		t.Fatalf("channel.shutdown failed: res=%+v err=%v", shutRes, err)
	}
}

func TestWSBridgeErrorToastRequiresConfirmAndTwoStepConfirmFlow(t *testing.T) {
	errBridge, err := NewWSBridge(WSBridgeConfig{
		AppID:     "cli_ws",
		AppSecret: "sec_ws",
		OnAction: func(_ context.Context, params InboundActionParams) (InboundActionResult, error) {
			if req, _ := params.Params["requires_confirm"].(bool); !req {
				t.Errorf("requires_confirm stripped from params: %#v", params.Params)
			}
			if params.Params["job_id"] != "job_9" {
				t.Errorf("expected job_id=job_9, got %#v", params.Params)
			}
			return InboundActionResult{OK: false, Error: "sender unauthorized"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewWSBridge errBridge: %v", err)
	}
	origSubParams := map[string]any{"job_id": "job_9"}
	evErr := &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev_err_1"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_u1"},
			Context:  &callback.Context{OpenChatID: "oc_1", OpenMessageID: "om_1"},
			Action: &callback.CallBackAction{
				Value: map[string]any{
					"surface_id":       "surf_1",
					"action_id":        "custom.stop",
					"requires_confirm": true,
					"params":           origSubParams,
				},
			},
		},
	}
	errResp, err := errBridge.HandleCardActionEvent(context.Background(), evErr)
	if err != nil || errResp == nil || errResp.Toast == nil {
		t.Fatalf("error action response invalid: resp=%+v err=%v", errResp, err)
	}
	if errResp.Toast.Type != "error" || errResp.Toast.Content != "sender unauthorized" {
		t.Fatalf("expected error toast with error text, got %+v", errResp.Toast)
	}
	if _, mutated := origSubParams["requires_confirm"]; mutated {
		t.Fatalf("original event params map must not be mutated")
	}

	var calls int
	var gotFormVal string
	twoStepBridge, err := NewWSBridge(WSBridgeConfig{
		AppID:     "cli_ws",
		AppSecret: "sec_ws",
		OnAction: func(_ context.Context, params InboundActionParams) (InboundActionResult, error) {
			calls++
			if calls == 1 {
				if params.Params["approval_id"] != "apr_42" {
					t.Errorf("step 1 missing approval_id: %#v", params.Params)
				}
				return InboundActionResult{
					OK:             true,
					Toast:          "Confirmation required",
					NeedsConfirm:   true,
					ConfirmToken:   "cfm_tok_123",
					ConfirmTitle:   "Confirm Approval",
					ConfirmMessage: "Approve apr_42?",
				}, nil
			}
			if params.ActionID != "approval.approve" || params.SurfaceID != "surf_apr" {
				t.Errorf("step 2 action mismatch: %+v", params)
			}
			if params.Params["confirm_token"] != "cfm_tok_123" || params.Params["approval_id"] != "apr_42" {
				t.Errorf("step 2 missing confirm_token or approval_id: %#v", params.Params)
			}
			if req, _ := params.Params["requires_confirm"].(bool); !req {
				t.Errorf("step 2 lost requires_confirm: %#v", params.Params)
			}
			gotFormVal, _ = params.FormValues["reason"].(string)
			return InboundActionResult{OK: true, Toast: "Approved", ToastType: "success"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewWSBridge twoStepBridge: %v", err)
	}

	step1Ev := &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev_cfm_1"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_u1"},
			Context:  &callback.Context{OpenChatID: "oc_1", OpenMessageID: "om_1"},
			Action: &callback.CallBackAction{
				FormValue: map[string]any{"reason": "looks safe"},
				Value: map[string]any{
					"surface_id":       "surf_apr",
					"action_id":        "approval.approve",
					"requires_confirm": true,
					"params":           map[string]any{"approval_id": "apr_42"},
				},
			},
		},
	}
	step1Resp, err := twoStepBridge.HandleCardActionEvent(context.Background(), step1Ev)
	if err != nil || step1Resp == nil || step1Resp.Card == nil {
		t.Fatalf("step 1 should return confirmation card: resp=%+v err=%v", step1Resp, err)
	}
	cardMap, ok := step1Resp.Card.Data.(map[string]any)
	if !ok {
		t.Fatalf("confirm card data type = %T, want map[string]any", step1Resp.Card.Data)
	}
	confirmVal := extractConfirmButtonValue(t, cardMap, "btn_confirm")
	cancelVal := extractConfirmButtonValue(t, cardMap, "btn_cancel")

	cancelResp, err := twoStepBridge.HandleCardActionEvent(context.Background(), &callback.CardActionTriggerEvent{
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_u1"},
			Context:  &callback.Context{OpenChatID: "oc_1", OpenMessageID: "om_2"},
			Action:   &callback.CallBackAction{Value: cancelVal},
		},
	})
	if err != nil || cancelResp == nil || cancelResp.Toast == nil || cancelResp.Toast.Content != "Action cancelled" {
		t.Fatalf("cancel button unexpected response: %+v err=%v", cancelResp, err)
	}

	step2Ev := &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev_cfm_2"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_u1"},
			Context:  &callback.Context{OpenChatID: "oc_1", OpenMessageID: "om_2"},
			Action:   &callback.CallBackAction{Value: confirmVal},
		},
	}
	step2Resp, err := twoStepBridge.HandleCardActionEvent(context.Background(), step2Ev)
	if err != nil || step2Resp == nil || step2Resp.Toast == nil {
		t.Fatalf("step 2 invalid response: resp=%+v err=%v", step2Resp, err)
	}
	if step2Resp.Toast.Content != "Approved" || step2Resp.Toast.Type != "success" || gotFormVal != "looks safe" {
		t.Fatalf("step 2 mismatch: toast=%+v formReason=%q", step2Resp.Toast, gotFormVal)
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	twoStepBridge.Stop(cancelledCtx)
}

func TestInboundMessageReplyTextDeliveredToFeishu(t *testing.T) {
	api := newMockFeishuAPI(t)

	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()

	plugin := NewPlugin()
	plugin.disableWS = true
	pluginPeer := NewWirePeer(hostToPluginR, pluginToHostW, plugin.HandleRPC)
	plugin.AttachPeer(pluginPeer)

	hostPeer := NewWirePeer(pluginToHostR, hostToPluginW, func(_ context.Context, method string, raw json.RawMessage) (any, *RPCError) {
		if method == "inbound.message" {
			var p InboundMessageParams
			_ = json.Unmarshal(raw, &p)
			if p.Text == "/help" {
				return InboundMessageResult{Accepted: true, ReplyText: "Commands:\n/help - show help"}, nil
			}
			return InboundMessageResult{Accepted: true}, nil
		}
		return nil, &RPCError{Code: -32601, Message: "unknown method"}
	})

	pluginDone := make(chan error, 1)
	go func() { pluginDone <- pluginPeer.Run() }()
	hostDone := make(chan error, 1)
	go func() { hostDone <- hostPeer.Run() }()
	t.Cleanup(func() {
		_ = hostToPluginW.Close()
		_ = pluginToHostW.Close()
		<-pluginDone
		<-hostDone
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var initRes InitializeResult
	if err := hostPeer.Call(ctx, "channel.initialize", InitializeParams{
		ProtocolVersion: 1,
		Client:          "neowarp-daemon",
		ClientVersion:   "0.2.0",
	}, &initRes); err != nil {
		t.Fatalf("channel.initialize: %v", err)
	}

	var cfgRes ConfigureResult
	if err := hostPeer.Call(ctx, "channel.configure", ConfigureParams{
		Enabled: true,
		Settings: map[string]any{
			"domain":   "feishu",
			"base_url": api.server.URL,
			"app_id":   "cli_reply_test",
		},
		Secrets: map[string]string{"app_secret": "sec_reply_test"},
	}, &cfgRes); err != nil || !cfgRes.OK {
		t.Fatalf("channel.configure: res=%+v err=%v", cfgRes, err)
	}

	if err := plugin.forwardInboundMessage(ctx, InboundMessageParams{
		EventID:   "ev_help_1",
		ThreadID:  "oc_chat_help",
		MessageID: "om_user_help",
		SenderID:  "ou_alice",
		Text:      "/help",
	}); err != nil {
		t.Fatalf("forwardInboundMessage reply: %v", err)
	}

	if err := plugin.forwardInboundMessage(ctx, InboundMessageParams{
		EventID:  "ev_help_2",
		ThreadID: "oc_chat_help",
		SenderID: "ou_alice",
		Text:     "/help",
	}); err != nil {
		t.Fatalf("forwardInboundMessage create fallback: %v", err)
	}

	calls := api.snapshotCalls()
	var sawReply, sawCreate bool
	for _, c := range calls {
		if c.Method == http.MethodPost && c.Path == "/open-apis/im/v1/messages/om_user_help/reply" && strings.Contains(c.Body, "/help - show help") {
			sawReply = true
		}
		if c.Method == http.MethodPost && c.Path == "/open-apis/im/v1/messages" && strings.Contains(c.Body, "/help - show help") {
			sawCreate = true
		}
	}
	if !sawReply || !sawCreate {
		t.Fatalf("expected both reply and create text calls, got reply=%v create=%v calls=%+v", sawReply, sawCreate, calls)
	}

	cfmBridge, err := NewWSBridge(WSBridgeConfig{
		AppID:     "cli_reply_test",
		AppSecret: "sec_reply_test",
		OnAction: func(_ context.Context, _ InboundActionParams) (InboundActionResult, error) {
			return InboundActionResult{
				OK:             true,
				Toast:          "Confirmation required",
				NeedsConfirm:   true,
				ConfirmToken:   "cfm_followup_99",
				ConfirmTitle:   "Confirm Stop",
				ConfirmMessage: "Stop experiment now?",
			}, nil
		},
		OnConfirm: plugin.sendConfirmPrompt,
	})
	if err != nil {
		t.Fatalf("NewWSBridge cfmBridge: %v", err)
	}
	cfmResp, err := cfmBridge.HandleCardActionEvent(ctx, &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev_cfm_pub"}},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_alice"},
			Context:  &callback.Context{OpenChatID: "oc_chat_help", OpenMessageID: "om_src"},
			Action: &callback.CallBackAction{
				Value: map[string]any{
					"surface_id": "surf_1",
					"action_id":  "experiment.stop",
					"params":     map[string]any{"run_id": "r1"},
				},
			},
		},
	})
	if err != nil || cfmResp == nil || cfmResp.Toast == nil {
		t.Fatalf("follow-up confirm response invalid: resp=%+v err=%v", cfmResp, err)
	}
	if cfmResp.Card != nil {
		t.Fatalf("expected follow-up CardKit card instead of overwriting original surface card")
	}
	var sawConfirmCard bool
	for _, c := range api.snapshotCalls() {
		if c.Method == http.MethodPost && c.Path == "/open-apis/cardkit/v1/cards" && strings.Contains(c.Body, "cfm_followup_99") {
			sawConfirmCard = true
		}
	}
	if !sawConfirmCard {
		t.Fatalf("expected follow-up confirmation card published via CardKit with confirm_token")
	}
}

func extractConfirmButtonValue(t *testing.T, card map[string]any, elementID string) map[string]any {
	t.Helper()
	body, _ := card["body"].(map[string]any)
	elems, _ := extractElementSlice(body["elements"])
	for _, el := range elems {
		cols, ok := extractElementSlice(el["columns"])
		if !ok {
			continue
		}
		for _, col := range cols {
			colElems, _ := extractElementSlice(col["elements"])
			for _, btn := range colElems {
				if btn["element_id"] != elementID {
					continue
				}
				behaviors, _ := extractElementSlice(btn["behaviors"])
				if len(behaviors) == 0 {
					t.Fatalf("button %s missing behaviors", elementID)
				}
				val, ok := behaviors[0]["value"].(map[string]any)
				if !ok {
					t.Fatalf("button %s value missing", elementID)
				}
				return val
			}
		}
	}
	t.Fatalf("button %s not found in confirmation card", elementID)
	return nil
}

func TestCardKitBoundedEvictionAndConcurrentLockSafety(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	svc, err := NewCardKitService(CardKitConfig{
		BaseURL:   "https://example.invalid",
		AppID:     "app",
		AppSecret: "sec",
		Now: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			now = now.Add(time.Millisecond)
			return now
		},
		Sleep:      func(context.Context, time.Duration) error { return nil },
		PerCardQPS: 1e6,
		GlobalQPS:  1e6,
	})
	if err != nil {
		t.Fatalf("NewCardKitService: %v", err)
	}

	var (
		wg          sync.WaitGroup
		activeHot   int
		maxObserved int
		checkMu     sync.Mutex
	)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				rel := svc.acquireCardLock("hot-card")
				checkMu.Lock()
				activeHot++
				if activeHot > maxObserved {
					maxObserved = activeHot
				}
				checkMu.Unlock()
				time.Sleep(50 * time.Microsecond)
				checkMu.Lock()
				activeHot--
				checkMu.Unlock()
				rel()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < maxTrackedCards+160; i++ {
			svc.recordHighWater(fmt.Sprintf("evict-card-%04d", i), 1)
		}
	}()
	wg.Wait()

	if maxObserved != 1 {
		t.Fatalf("hot-card concurrent critical section overlap: maxObserved=%d, want 1", maxObserved)
	}
	svc.mu.Lock()
	gotCards := len(svc.cardLastUsed)
	gotLocks := len(svc.cardLocks)
	gotSeqs := len(svc.seqHighWater)
	svc.mu.Unlock()
	if gotCards > maxTrackedCards || gotLocks > maxTrackedCards || gotSeqs > maxTrackedCards {
		t.Fatalf("card maps exceeded cap %d: lastUsed=%d locks=%d seqs=%d", maxTrackedCards, gotCards, gotLocks, gotSeqs)
	}
}

func TestFeishuInboundImageAndPostDownloadAndErrorDegradation(t *testing.T) {
	if encodedMax := int64(base64.StdEncoding.EncodedLen(int(maxInboundTotalAttachmentBytes))); encodedMax+1<<20 >= int64(defaultMaxLineBytes) {
		t.Fatalf("defaultMaxLineBytes (%d) must comfortably exceed max base64 attachment size (%d)", defaultMaxLineBytes, encodedMax)
	}

	pngBytes := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
	}

	api := newMockFeishuAPI(t)
	api.resources = map[string][]byte{
		"img_v3_pic1": pngBytes,
		"img_v3_pic2": pngBytes,
	}

	ck, err := NewCardKitService(CardKitConfig{
		BaseURL:    api.server.URL,
		AppID:      "cli_img",
		AppSecret:  "sec_img",
		PerCardQPS: 1e6,
		GlobalQPS:  1e6,
	})
	if err != nil {
		t.Fatalf("NewCardKitService: %v", err)
	}

	msgCh := make(chan InboundMessageParams, 4)
	errCh := make(chan string, 4)
	bridge, err := NewWSBridge(WSBridgeConfig{
		BaseURL:   api.server.URL,
		AppID:     "cli_img",
		AppSecret: "sec_img",
		OnMessage: func(_ context.Context, params InboundMessageParams) error {
			msgCh <- params
			return nil
		},
		DownloadImage: func(ctx context.Context, messageID, imageKey string, maxBytes int64) (InboundAttachment, error) {
			data, name, mimeType, derr := ck.DownloadMessageImage(ctx, messageID, imageKey, maxBytes)
			if derr != nil {
				return InboundAttachment{}, derr
			}
			return InboundAttachment{
				Name:       name,
				MimeType:   mimeType,
				DataBase64: base64.StdEncoding.EncodeToString(data),
				ByteLength: int64(len(data)),
			}, nil
		},
		OnReplyError: func(_ context.Context, _, _, text string) error {
			errCh <- text
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewWSBridge: %v", err)
	}

	sendEvt := func(evID, msgID, msgType, content string) {
		t.Helper()
		openID, senderType, chatID, chatType := "ou_user", "user", "oc_chat", "p2p"
		if err := bridge.HandleMessageEvent(context.Background(), &larkim.P2MessageReceiveV1{
			EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: evID}},
			Event: &larkim.P2MessageReceiveV1Data{
				Sender: &larkim.EventSender{
					SenderType: &senderType,
					SenderId:   &larkim.UserId{OpenId: &openID},
				},
				Message: &larkim.EventMessage{
					ChatId:      &chatID,
					MessageId:   &msgID,
					ChatType:    &chatType,
					MessageType: &msgType,
					Content:     &content,
				},
			},
		}); err != nil {
			t.Fatalf("HandleMessageEvent(%s): %v", evID, err)
		}
	}

	sendEvt("ev_img_1", "om_img_1", "image", `{"image_key":"img_v3_pic1"}`)
	select {
	case got := <-msgCh:
		if got.Text != "" {
			t.Fatalf("pure image message must not forward raw JSON as Text, got %q", got.Text)
		}
		if len(got.Attachments) != 1 || got.Attachments[0].MimeType != "image/png" {
			t.Fatalf("unexpected image attachments: %+v", got.Attachments)
		}
		decoded, derr := base64.StdEncoding.DecodeString(got.Attachments[0].DataBase64)
		if derr != nil || string(decoded) != string(pngBytes) {
			t.Fatalf("decoded attachment mismatch: err=%v len=%d", derr, len(decoded))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for image inbound message")
	}

	postContent := `{"zh_cn":{"title":"巡检截图","content":[` +
		`[{"tag":"text","text":"请看这张图"}],` +
		`[{"tag":"img","image_key":"img_v3_pic1"},{"tag":"img","image_key":"img_v3_pic2"}]]}}`
	sendEvt("ev_post_1", "om_post_1", "post", postContent)
	select {
	case got := <-msgCh:
		if !strings.Contains(got.Text, "巡检截图") || !strings.Contains(got.Text, "请看这张图") {
			t.Fatalf("post text mismatch: %q", got.Text)
		}
		if len(got.Attachments) != 2 {
			t.Fatalf("post attachments = %d, want 2", len(got.Attachments))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post inbound message")
	}

	api.mu.Lock()
	api.resourceErrCode = 99991672
	api.resourceErrMsg = "no permission: im:resource"
	api.mu.Unlock()
	sendEvt("ev_img_perm", "om_img_perm", "image", `{"image_key":"img_v3_pic1"}`)
	select {
	case errMsg := <-errCh:
		if !strings.Contains(errMsg, "im:resource") {
			t.Fatalf("expected im:resource permission hint in reply error, got %q", errMsg)
		}
	case got := <-msgCh:
		t.Fatalf("failed pure image download must not forward raw text to bot: %+v", got)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for permission error reply")
	}

	api.mu.Lock()
	api.resourceErrCode = 0
	api.resourceErrMsg = ""
	api.mu.Unlock()
	if _, _, _, err := ck.DownloadMessageImage(context.Background(), "om_big", "img_v3_pic1", 8); err == nil ||
		!strings.Contains(err.Error(), "exceeds max size") {
		t.Fatalf("expected size limit error, got %v", err)
	}
}
