package chat

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type lifecycleScriptAdapter struct {
	sendFn func(ctx context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error
}

func (a *lifecycleScriptAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "script", Provider: "codex"}
}

func (a *lifecycleScriptAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *lifecycleScriptAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return &lifecycleScriptSession{cfg: cfg, sendFn: a.sendFn}, nil
}

type lifecycleScriptSession struct {
	cfg    adapters.SessionConfig
	sendFn func(ctx context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error
}

func (s *lifecycleScriptSession) SessionID() string { return "script-sess-1" }

func (s *lifecycleScriptSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.sendFn != nil {
		return s.sendFn(ctx, s.cfg, req)
	}
	return nil
}

func (s *lifecycleScriptSession) Interrupt(context.Context) error                { return nil }
func (s *lifecycleScriptSession) SetModel(context.Context, string, string) error { return nil }
func (s *lifecycleScriptSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *lifecycleScriptSession) Close(context.Context) error { return nil }

func TestLiveInterleavingChronologyAndTerminalSettlement(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	turnDone := make(chan struct{}, 2)
	exitOne := 1
	adp := &lifecycleScriptAdapter{
		sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
			switch req.Text {
			case "interleave":
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-il"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventThinkingDelta, TurnID: "turn-il", Delta: "think step 1"})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:     adapters.EventToolStart,
					TurnID:   "turn-il",
					ItemID:   "tool-edit",
					ToolName: "edit_file",
					FilePath: "internal/chat/live.go",
					RawInput: json.RawMessage(`{"file_path":"internal/chat/live.go"}`),
				})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventToolEnd,
					TurnID:    "turn-il",
					ItemID:    "tool-edit",
					ToolName:  "edit_file",
					FilePath:  "internal/chat/live.go",
					DiffPatch: "@@ -1 +1 @@\n-old\n+new\n",
					Added:     1,
					Removed:   1,
					RawOutput: json.RawMessage(`{"output":"patched ok"}`),
				})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventThinkingDelta, TurnID: "turn-il", Delta: "think step 2"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-il", Delta: "before tool"})
				cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventToolStart,
					TurnID:    "turn-il",
					ItemID:    "tool-open-fail",
					ToolName:  "run_command",
					RawInput:  json.RawMessage(`{"command":"go test"}`),
					RawOutput: json.RawMessage(`{"stderr":"boom"}`),
					ExitCode:  &exitOne,
					IsError:   true,
				})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-il", Delta: "final prose"})
				cfg.OnEvent(adapters.SessionEvent{
					Kind: adapters.EventPlan,
					Plan: []adapters.PlanStep{{Content: "Fix live ordering", Status: "completed"}},
				})
				cfg.OnEvent(adapters.SessionEvent{
					Kind: adapters.EventUsage,
					Usage: &adapters.TokenUsage{
						TotalTokens:   4200,
						ContextWindow: 128000,
					},
				})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-il"})
				turnDone <- struct{}{}
			case "/compact":
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-cmp"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventCompaction, Detail: "Compacted 12 messages"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-cmp"})
				turnDone <- struct{}{}
			}
			return nil
		},
	}

	var wireMu sync.Mutex
	var rawEvents []chatjournal.WireEvent
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			wireMu.Lock()
			rawEvents = append(rawEvents, ev)
			wireMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-il",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-il", MessageID: "u-1", Text: "interleave"}); err != nil {
		t.Fatalf("Send interleave: %v", err)
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for interleaved turn")
	}

	wireMu.Lock()
	captured := slices.Clone(rawEvents)
	wireMu.Unlock()

	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
	var seenOrder []string
	seenSet := map[string]bool{}
	finalState := map[string]string{}
	sawPlanWire := false
	var terminalTurn *chatjournal.WireItem
	for _, raw := range captured {
		ev, derr := dec.Decode(raw)
		if derr != nil {
			t.Fatalf("Decode failed on %+v: %v", raw, derr)
		}
		if ev.PlanJSON != "" {
			sawPlanWire = true
		}
		for _, it := range ev.Items {
			if it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" &&
				it.LifecycleState == "running" && it.Text == "" {
				t.Fatalf("EventTurnStarted must not pre-emit empty assistant item: %+v", it)
			}
			if !seenSet[it.ItemID] {
				seenSet[it.ItemID] = true
				seenOrder = append(seenOrder, string(it.Kind)+":"+it.Role)
			}
			finalState[it.ItemID] = it.LifecycleState
			if it.Kind == chatjournal.ItemKindTurn && it.LifecycleState == "completed" {
				cp := it
				terminalTurn = &cp
			}
		}
	}

	wantOrder := []string{
		"turn:",
		"message:reasoning",
		"tool-call:tool",
		"message:reasoning",
		"message:assistant",
		"tool-call:tool",
		"message:assistant",
	}
	if !slices.Equal(seenOrder, wantOrder) {
		t.Fatalf("live order = %v, want %v", seenOrder, wantOrder)
	}
	for id, st := range finalState {
		if st == "running" {
			t.Fatalf("item %s remained running after turn completion", id)
		}
	}
	if finalState["tool-open-fail"] != "failed" {
		t.Fatalf("failed running tool overwritten to %q, want failed", finalState["tool-open-fail"])
	}
	if !sawPlanWire {
		t.Fatal("expected PlanJSON emitted on wire")
	}
	if terminalTurn == nil || !strings.Contains(terminalTurn.PayloadJSON, `"toolCount":2`) ||
		!strings.Contains(terminalTurn.PayloadJSON, `"errorCount":1`) || terminalTurn.Added != 1 || terminalTurn.Removed != 1 {
		t.Fatalf("unexpected terminal turn summary: %+v", terminalTurn)
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-il"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var reloadKinds []string
	var editPayload map[string]any
	var failPayload map[string]any
	for _, it := range page.Items {
		reloadKinds = append(reloadKinds, string(it.Kind)+":"+it.Role)
		if it.ItemID == "tool-edit" {
			_ = json.Unmarshal([]byte(it.PayloadJSON), &editPayload)
		}
		if it.ItemID == "tool-open-fail" {
			_ = json.Unmarshal([]byte(it.PayloadJSON), &failPayload)
		}
	}
	wantReload := append([]string{"message:user"}, wantOrder...)
	if !slices.Equal(reloadKinds, wantReload) {
		t.Fatalf("reload order = %v, want %v", reloadKinds, wantReload)
	}
	if editPayload["file_path"] != "internal/chat/live.go" || editPayload["output"] != "patched ok" ||
		editPayload["status"] != "completed" || !strings.Contains(editPayload["text"].(string), "patched ok") {
		t.Fatalf("unexpected edit tool payload: %+v", editPayload)
	}
	if failPayload["is_error"] != true || failPayload["status"] != "failed" || failPayload["output"] != "boom" {
		t.Fatalf("unexpected failed tool payload: %+v", failPayload)
	}

	snap, err := svc.GetSession(ctx, "s-il")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if snap.Busy || snap.ContextUsage == nil || snap.ContextUsage.TotalTokens != 4200 ||
		len(snap.PlanSteps) != 1 || snap.PlanSteps[0].Content != "Fix live ordering" {
		t.Fatalf("unexpected enriched snapshot: %+v", snap)
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-il", MessageID: "u-2", Text: "/compact"}); err != nil {
		t.Fatalf("Send compact: %v", err)
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for compaction turn")
	}

	page2, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-il"})
	if err != nil {
		t.Fatalf("HistoryPage(2): %v", err)
	}
	sawCompaction := false
	for _, it := range page2.Items {
		if it.TurnItemID == "turn-cmp" && it.Role == "assistant" {
			t.Fatalf("compaction turn must not create empty assistant row: %+v", it)
		}
		if it.TurnItemID == "turn-cmp" && it.Kind == chatjournal.ItemKindStatus &&
			strings.Contains(it.PayloadJSON, `"presentation":"compaction"`) {
			sawCompaction = true
		}
	}
	if !sawCompaction {
		t.Fatalf("missing persisted compaction status item in %+v", page2.Items)
	}
}

func TestStopAndFailurePreservePartialOutputAndSettleOpenItems(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	ready := make(chan struct{}, 2)
	releaseStop := make(chan struct{})
	adp := &lifecycleScriptAdapter{
		sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
			if req.Text == "stop-me" {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-stop"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventThinkingDelta, TurnID: "turn-stop", Delta: "half thought"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-stop", Delta: "half answer"})
				ready <- struct{}{}
				<-releaseStop
				return nil
			}
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-err"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventThinkingDelta, TurnID: "turn-err", Delta: "before error"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventError, Detail: "upstream 500"})
			ready <- struct{}{}
			return errors.New("upstream 500")
		},
	}

	var mu sync.Mutex
	var events []chatjournal.WireEvent
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() {
		close(releaseStop)
		svc.Close()
	})

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-stop", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-stop", MessageID: "m-stop", Text: "stop-me"}); err != nil {
		t.Fatalf("Send stop-me: %v", err)
	}
	<-ready
	if err := svc.StopSession(ctx, "s-stop"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-stop"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var sawThought, sawPartialAsst, sawCancelledTurn bool
	for _, it := range page.Items {
		if it.LifecycleState == "running" {
			t.Fatalf("item remained running after StopSession: %+v", it)
		}
		if it.Role == "reasoning" && strings.Contains(it.PayloadJSON, "half thought") {
			sawThought = true
		}
		if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "half answer") && it.LifecycleState == "cancelled" {
			sawPartialAsst = true
		}
		if it.Kind == chatjournal.ItemKindTurn && it.LifecycleState == "cancelled" {
			sawCancelledTurn = true
		}
	}
	if !sawThought || !sawPartialAsst || !sawCancelledTurn {
		t.Fatalf("StopSession dropped partial output: thought=%v asst=%v turn=%v items=%+v",
			sawThought, sawPartialAsst, sawCancelledTurn, page.Items)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-err", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession(err): %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-err", MessageID: "m-err", Text: "fail-me"}); err != nil {
		t.Fatalf("Send fail-me: %v", err)
	}
	<-ready

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p, perr := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-err"})
		if perr == nil {
			var gotThought, gotErr bool
			for _, it := range p.Items {
				if it.Role == "reasoning" && it.LifecycleState == "failed" && strings.Contains(it.PayloadJSON, "before error") {
					gotThought = true
				}
				if it.Kind == chatjournal.ItemKindStatus && it.LifecycleState == "failed" {
					gotErr = true
				}
			}
			if gotThought && gotErr {
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for failed turn to preserve reasoning and emit failed status")
}

func TestStreamPerSubscriberEncodersAndCoalescerProtection(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-sub", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	var sub1Evs, sub2Evs []chatjournal.WireEvent
	svc.SubscribeWire("s-sub", "sub-1", func(ev chatjournal.WireEvent) bool {
		sub1Evs = append(sub1Evs, ev)
		return true
	})

	if err := svc.PublishDelta(ctx, "s-sub", "epoch-1", "asst-1", chatjournal.ItemKindMessage, "assistant", "t-1", "Hello"); err != nil {
		t.Fatalf("PublishDelta 1: %v", err)
	}
	svc.FlushStream("s-sub")

	svc.SubscribeWire("s-sub", "sub-2", func(ev chatjournal.WireEvent) bool {
		sub2Evs = append(sub2Evs, ev)
		return true
	})

	if err := svc.PublishDelta(ctx, "s-sub", "epoch-1", "asst-1", chatjournal.ItemKindMessage, "assistant", "t-1", " world"); err != nil {
		t.Fatalf("PublishDelta 2: %v", err)
	}
	svc.FlushStream("s-sub")

	if len(sub1Evs) != 2 || sub1Evs[1].Items[0].TextAppend == nil || sub1Evs[1].Items[0].TextAppend.Text != " world" {
		t.Fatalf("sub-1 encoder must stay compressed across sub-2 join, got %+v", sub1Evs)
	}
	if len(sub2Evs) != 1 || sub2Evs[0].Items[0].TextAppend != nil || sub2Evs[0].Items[0].Text != "Hello world" {
		t.Fatalf("sub-2 must receive full baseline, got %+v", sub2Evs)
	}

	svc.protectStreamItem("s-sub", "epoch-1", "asst-1")
	for i := 0; i < chatjournal.MaxCoalescedStreams+8; i++ {
		id := newChatID("noise")
		if err := svc.PublishDelta(ctx, "s-sub", "epoch-1", id, chatjournal.ItemKindMessage, "assistant", "t-1", "x"); err != nil {
			t.Fatalf("PublishDelta noise %d: %v", i, err)
		}
	}
	st := svc.getOrCreateStream("s-sub", "epoch-1")
	if snap, ok := st.coalescer.Snapshot("asst-1"); !ok || snap.Text != "Hello world" {
		t.Fatalf("protected live stream evicted under coalescer pressure: ok=%v snap=%+v", ok, snap)
	}
}
