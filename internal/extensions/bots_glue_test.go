package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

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

type stubPluginNotifier struct {
	mu       sync.Mutex
	events   []notifiedEvent
	inactive map[string]bool
}

type notifiedEvent struct {
	pluginID string
	method   string
	event    BotEvent
}

func (s *stubPluginNotifier) NotifyPlugin(pluginID, method string, params any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inactive[pluginID] {
		return ErrPluginNotActive
	}
	ev, _ := params.(BotEvent)
	s.events = append(s.events, notifiedEvent{pluginID: pluginID, method: method, event: ev})
	return nil
}

func TestBotEventRouterSubscribeFilterCapCheckAndPrune(t *testing.T) {
	tmp := t.TempDir()
	reg := NewRegistry()

	writeManifest := func(id string, caps string) {
		dir := filepath.Join(tmp, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.mjs"), []byte("export {};\n"), 0o644); err != nil {
			t.Fatalf("write entry: %v", err)
		}
		raw := `{"id":"` + id + `","version":"1.0.0","apiVersion":"1","runtime":"node","entry":"index.mjs",` +
			`"activation":["*"],"capabilities":` + caps + `,` +
			`"lifecycle":{"group":"local-glue","idleTimeoutMs":30000,"isolation":"shared"},` +
			`"limits":{"concurrentRequests":4,"queueBytes":65536}}`
		if err := os.WriteFile(filepath.Join(dir, ManifestFileName), []byte(raw), 0o644); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := reg.RegisterFromDir(dir, OriginBuiltIn); err != nil {
			t.Fatalf("RegisterFromDir %s: %v", id, err)
		}
	}

	writeManifest("local.sub-a", `["bots.read"]`)
	writeManifest("local.sub-b", `["bots.read"]`)
	writeManifest("local.nocap", `["workspace.read"]`)

	notifier := &stubPluginNotifier{inactive: map[string]bool{}}
	router := NewBotEventRouterWithNotifier(notifier, reg)

	if _, err := router.Subscribe("local.nocap", BotsSubscribeRequest{Topics: []string{"items"}}); !errors.Is(err, ErrCapabilityDenied) {
		t.Fatalf("expected ErrCapabilityDenied for plugin without CapBotsRead, got %v", err)
	}

	subA, err := router.Subscribe("local.sub-a", BotsSubscribeRequest{
		BotIDs: []string{"bot-1"},
		Topics: []string{"items", "workers"},
	})
	if err != nil || !subA.Active {
		t.Fatalf("Subscribe sub-a failed: (%+v, %v)", subA, err)
	}
	subB, err := router.Subscribe("local.sub-b", BotsSubscribeRequest{
		Topics: []string{"messages"},
	})
	if err != nil || !subB.Active {
		t.Fatalf("Subscribe sub-b failed: (%+v, %v)", subB, err)
	}

	if _, err := router.PublishBotEvent("slack", "bot-1", nil); err == nil {
		t.Fatal("expected error for unsupported bot topic")
	}

	delivered, err := router.PublishBotEvent("items", "bot-1", map[string]string{"itemUid": "it-1"})
	if err != nil || delivered != 1 {
		t.Fatalf("PublishBotEvent items bot-1 = (%d, %v), want (1, nil)", delivered, err)
	}
	delivered, err = router.PublishBotEvent("items", "bot-2", map[string]string{"itemUid": "it-2"})
	if err != nil || delivered != 0 {
		t.Fatalf("PublishBotEvent items bot-2 = (%d, %v), want (0, nil)", delivered, err)
	}
	delivered, err = router.PublishBotEvent("messages", "bot-2", map[string]string{"text": "hi"})
	if err != nil || delivered != 1 {
		t.Fatalf("PublishBotEvent messages bot-2 = (%d, %v), want (1, nil)", delivered, err)
	}

	notifier.mu.Lock()
	if len(notifier.events) != 2 ||
		notifier.events[0].pluginID != "local.sub-a" ||
		notifier.events[0].method != rpcv1.MethodHostBotsEvent ||
		notifier.events[0].event.SubscriptionID != subA.SubscriptionID ||
		notifier.events[1].pluginID != "local.sub-b" {
		notifier.mu.Unlock()
		t.Fatalf("unexpected delivered events: %+v", notifier.events)
	}
	notifier.inactive["local.sub-a"] = true
	notifier.mu.Unlock()

	delivered, err = router.PublishBotEvent("workers", "bot-1", map[string]string{"worker": "w1"})
	if err != nil || delivered != 0 {
		t.Fatalf("inactive plugin should not receive events and should be pruned: (%d, %v)", delivered, err)
	}

	notifier.mu.Lock()
	notifier.inactive["local.sub-a"] = false
	notifier.mu.Unlock()
	delivered, err = router.PublishBotEvent("workers", "bot-1", map[string]string{"worker": "w2"})
	if err != nil || delivered != 0 {
		t.Fatalf("pruned subscription should remain inactive until re-subscribe: (%d, %v)", delivered, err)
	}
}

func TestE2EHostNotifyPluginAndBotsEventForwarding(t *testing.T) {
	nodeBin := requireLocalNode(t)
	tmp := t.TempDir()
	pluginDir := filepath.Join(tmp, "bots-glue-plugin")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin: %v", err)
	}
	manifest := `{
		"id": "builtin.bots-glue-test",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "index.mjs",
		"activation": ["*"],
		"capabilities": ["bots.read"],
		"lifecycle": {"group": "local-glue-test", "idleTimeoutMs": 5000, "isolation": "shared"},
		"limits": {"concurrentRequests": 4, "queueBytes": 65536}
	}`
	entryJS := `const received = [];
export function activate(ctx) {
  ctx.onRequest("host.bots.event", async (params) => {
    received.push(params);
  });
  ctx.onRequest("plugin.command.invoke", async (params) => {
    if (params?.command === "subscribe") {
      return await ctx.callHost("host.bots.subscribe", params.args || {});
    }
    if (params?.command === "events") {
      return { events: received };
    }
    throw new Error("unknown command: " + params?.command);
  });
  return { ok: true };
}
`
	if err := os.WriteFile(filepath.Join(pluginDir, ManifestFileName), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "index.mjs"), []byte(entryJS), 0o644); err != nil {
		t.Fatalf("write entry: %v", err)
	}

	rt, err := NewRuntimeManager(RuntimeManagerOptions{AllowSystemNode: true, SystemNodePath: nodeBin})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}
	proxy := NewCapabilityProxy()
	host, err := NewHost(HostOptions{Runtime: rt, Proxy: proxy})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	if _, err := host.Registry().RegisterFromDir(pluginDir, OriginBuiltIn); err != nil {
		t.Fatalf("RegisterFromDir: %v", err)
	}

	router := NewBotEventRouter(host)
	bridge := &routerBotsBridge{router: router}
	if err := RegisterBotsHostHandlers(proxy, bridge); err != nil {
		t.Fatalf("RegisterBotsHostHandlers: %v", err)
	}

	ctx := context.Background()
	lease, err := host.Activate(ctx, "builtin.bots-glue-test")
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	defer func() { _ = lease.Release(ctx) }()

	var subRes BotsSubscribeResult
	if err := host.InvokeCommand(ctx, "builtin.bots-glue-test", "subscribe", map[string]any{
		"botIds": []string{"bot-42"},
		"topics": []string{"items"},
	}, &subRes); err != nil {
		t.Fatalf("subscribe command: %v", err)
	}
	if !subRes.Active || subRes.SubscriptionID == "" {
		t.Fatalf("unexpected subscribe result: %+v", subRes)
	}

	delivered, err := router.PublishBotEvent("items", "bot-42", map[string]any{"status": "done"})
	if err != nil || delivered != 1 {
		t.Fatalf("PublishBotEvent = (%d, %v), want (1, nil)", delivered, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var evResp struct {
		Events []BotEvent `json:"events"`
	}
	for time.Now().Before(deadline) {
		if err := host.InvokeCommand(ctx, "builtin.bots-glue-test", "events", nil, &evResp); err != nil {
			t.Fatalf("events command: %v", err)
		}
		if len(evResp.Events) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(evResp.Events) != 1 || evResp.Events[0].Topic != "items" || evResp.Events[0].BotID != "bot-42" {
		t.Fatalf("expected 1 forwarded host.bots.event in plugin, got %+v", evResp.Events)
	}
}

type routerBotsBridge struct {
	router *BotEventRouter
}

func (b *routerBotsBridge) ListBots(context.Context, string, BotsListRequest) (BotsListResult, error) {
	return BotsListResult{Bots: []BotSummary{}}, nil
}

func (b *routerBotsBridge) DeliverBotMessage(context.Context, string, BotDeliverMessageRequest) (BotDeliverMessageResult, error) {
	return BotDeliverMessageResult{}, nil
}

func (b *routerBotsBridge) UpdateBotItem(context.Context, string, BotItemUpdateRequest) (BotItemUpdateResult, error) {
	return BotItemUpdateResult{}, nil
}

func (b *routerBotsBridge) SubscribeBots(_ context.Context, pluginID string, req BotsSubscribeRequest) (BotsSubscribeResult, error) {
	return b.router.Subscribe(pluginID, req)
}
