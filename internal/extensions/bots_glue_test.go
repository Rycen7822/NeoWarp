package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type stubBotsBridge struct {
	listCalls      int
	deliverCalls   int
	updateCalls    int
	subscribeCalls int
	lastPluginID   string
	lastTopics     []string
}

func (s *stubBotsBridge) ListBots(_ context.Context, pluginID string, _ BotsListRequest) (BotsListResult, error) {
	s.listCalls++
	s.lastPluginID = pluginID
	return BotsListResult{
		Bots: []BotSummary{{
			ID:             "bot-1",
			Slug:           "ops",
			Name:           "Ops Bot",
			Agent:          "codex",
			PermissionMode: "ask",
		}},
	}, nil
}

func (s *stubBotsBridge) DeliverBotMessage(
	_ context.Context,
	pluginID string,
	req BotDeliverMessageRequest,
) (BotDeliverMessageResult, error) {
	s.deliverCalls++
	s.lastPluginID = pluginID
	return BotDeliverMessageResult{
		BotID:     req.BotID,
		SessionID: "sess-1",
		MessageID: "msg-1",
		Accepted:  true,
	}, nil
}

func (s *stubBotsBridge) UpdateBotItem(
	_ context.Context,
	pluginID string,
	req BotItemUpdateRequest,
) (BotItemUpdateResult, error) {
	s.updateCalls++
	s.lastPluginID = pluginID
	return BotItemUpdateResult{
		ItemUID: req.ItemUID,
		Version: 2,
		Status:  req.Status,
		Updated: true,
	}, nil
}

func (s *stubBotsBridge) SubscribeBots(
	_ context.Context,
	pluginID string,
	req BotsSubscribeRequest,
) (BotsSubscribeResult, error) {
	s.subscribeCalls++
	s.lastPluginID = pluginID
	s.lastTopics = append([]string(nil), req.Topics...)
	return BotsSubscribeResult{
		SubscriptionID: "sub-1",
		Topics:         req.Topics,
		Active:         true,
	}, nil
}

func testPluginManifestWithCaps(id string, caps ...rpcv1.Capability) PluginManifest {
	return PluginManifest{
		ID:           id,
		Version:      "1.0.0",
		APIVersion:   rpcv1.APIVersion,
		Runtime:      rpcv1.RuntimeNode,
		Entry:        "dist/main.js",
		Activation:   []string{"command:local.glue"},
		Capabilities: caps,
		Lifecycle:    rpcv1.LifecycleConfig{Group: "local-glue", IdleTimeoutMs: 30000},
		Limits:       rpcv1.LimitsConfig{ConcurrentRequests: 4, QueueBytes: 1048576},
	}
}

func TestBotsHostHandlersCapabilityGatingAndValidation(t *testing.T) {
	ctx := context.Background()
	proxy := NewCapabilityProxy()
	bridge := &stubBotsBridge{}
	if err := RegisterBotsHostHandlers(proxy, bridge); err != nil {
		t.Fatalf("RegisterBotsHostHandlers: %v", err)
	}
	if err := RegisterBotsHostHandlers(nil, bridge); err == nil {
		t.Fatal("expected error for nil proxy")
	}

	var audits []CapabilityAuditEvent
	proxy.SetAuditHook(func(ev CapabilityAuditEvent) {
		audits = append(audits, ev)
	})

	noCaps := testPluginManifestWithCaps("local.none", rpcv1.CapWorkspaceRead)
	readOnly := testPluginManifestWithCaps("local.reader", rpcv1.CapBotsRead)
	full := testPluginManifestWithCaps("local.full", rpcv1.CapBotsRead, rpcv1.CapBotsDeliver)
	if err := full.Validate(); err != nil {
		t.Fatalf("full manifest Validate(): %v", err)
	}

	for _, method := range []string{
		rpcv1.MethodHostBotsList,
		rpcv1.MethodHostBotsSubscribe,
		rpcv1.MethodHostBotsDeliverMessage,
		rpcv1.MethodHostBotsItemUpdate,
	} {
		if _, err := proxy.Dispatch(ctx, noCaps, method, json.RawMessage(`{}`)); !errors.Is(err, ErrCapabilityDenied) {
			t.Fatalf("method %s without bots caps: got %v, want ErrCapabilityDenied", method, err)
		}
	}
	if bridge.listCalls+bridge.deliverCalls+bridge.updateCalls+bridge.subscribeCalls != 0 {
		t.Fatal("unauthorized calls must never reach BotsBridge")
	}

	listRes, err := proxy.Dispatch(ctx, readOnly, rpcv1.MethodHostBotsList, nil)
	if err != nil {
		t.Fatalf("host.bots.list with CapBotsRead: %v", err)
	}
	gotList := listRes.(BotsListResult)
	if len(gotList.Bots) != 1 || gotList.Bots[0].Slug != "ops" || bridge.lastPluginID != "local.reader" {
		t.Fatalf("unexpected list result: %+v plugin=%q", gotList, bridge.lastPluginID)
	}

	subRes, err := proxy.Dispatch(ctx, readOnly, rpcv1.MethodHostBotsSubscribe, json.RawMessage(`{"topics":["items","workers"]}`))
	if err != nil {
		t.Fatalf("host.bots.subscribe with CapBotsRead: %v", err)
	}
	if !subRes.(BotsSubscribeResult).Active || len(bridge.lastTopics) != 2 {
		t.Fatalf("unexpected subscribe result: %+v", subRes)
	}

	if _, err := proxy.Dispatch(ctx, readOnly, rpcv1.MethodHostBotsDeliverMessage,
		json.RawMessage(`{"botId":"bot-1","text":"hello"}`)); !errors.Is(err, ErrCapabilityDenied) {
		t.Fatalf("deliverMessage without CapBotsDeliver: got %v, want ErrCapabilityDenied", err)
	}
	if _, err := proxy.Dispatch(ctx, readOnly, rpcv1.MethodHostBotsItemUpdate,
		json.RawMessage(`{"itemUid":"item-1","status":"done"}`)); !errors.Is(err, ErrCapabilityDenied) {
		t.Fatalf("itemUpdate without CapBotsDeliver: got %v, want ErrCapabilityDenied", err)
	}

	delRes, err := proxy.Dispatch(ctx, full, rpcv1.MethodHostBotsDeliverMessage,
		json.RawMessage(`{"botId":"bot-1","text":"ping local"}`))
	if err != nil {
		t.Fatalf("host.bots.deliverMessage with CapBotsDeliver: %v", err)
	}
	if !delRes.(BotDeliverMessageResult).Accepted || bridge.deliverCalls != 1 {
		t.Fatalf("unexpected deliver result: %+v", delRes)
	}

	updRes, err := proxy.Dispatch(ctx, full, rpcv1.MethodHostBotsItemUpdate,
		json.RawMessage(`{"itemUid":"item-1","status":"waiting","note":"pending build"}`))
	if err != nil {
		t.Fatalf("host.bots.itemUpdate with CapBotsDeliver: %v", err)
	}
	if !updRes.(BotItemUpdateResult).Updated || bridge.updateCalls != 1 {
		t.Fatalf("unexpected itemUpdate result: %+v", updRes)
	}

	var rpcErr *rpcv1.Error
	_, err = proxy.Dispatch(ctx, full, rpcv1.MethodHostBotsDeliverMessage, json.RawMessage(`{"botId":"bot-1","text":"   "}`))
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("expected invalid params for blank text, got %v", err)
	}
	_, err = proxy.Dispatch(ctx, full, rpcv1.MethodHostBotsItemUpdate, json.RawMessage(`{"itemUid":"item-1"}`))
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("expected invalid params for empty item update, got %v", err)
	}
	_, err = proxy.Dispatch(ctx, full, rpcv1.MethodHostBotsSubscribe, json.RawMessage(`{"topics":["slack"]}`))
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("expected invalid params for non-local channel topic, got %v", err)
	}
	if len(audits) < 10 {
		t.Fatalf("expected audit trail for capability checks, got %d", len(audits))
	}
}
