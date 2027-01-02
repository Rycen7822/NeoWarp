package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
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
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventCompactionStart, TurnID: "turn-cmp"})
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
		"message:user",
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
	if !slices.Equal(reloadKinds, wantOrder) {
		t.Fatalf("reload order = %v, want %v", reloadKinds, wantOrder)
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
	snap2, err := svc.GetSession(ctx, "s-il")
	if err != nil {
		t.Fatalf("GetSession(2): %v", err)
	}
	if snap2.ContextUsage == nil || !snap2.ContextUsage.ContextReset ||
		snap2.ContextUsage.ConversationTokens != 0 ||
		snap2.ContextUsage.TotalTokens != snap2.ContextUsage.InstructionsTokens ||
		snap2.ContextUsage.InstructionsTokens <= 0 ||
		snap2.ContextUsage.ContextWindow != 128000 {
		t.Fatalf("compaction must reset conversation tokens while keeping instructions baseline and window, got %+v", snap2.ContextUsage)
	}
	wireMu.Lock()
	var sawCompactStartWire, sawCompactEndWire, sawCompactUsageWire bool
	for _, ev := range rawEvents {
		if ev.Compacting != nil {
			if *ev.Compacting {
				sawCompactStartWire = true
			} else {
				sawCompactEndWire = true
				if ev.ContextUsageJSON != "" {
					sawCompactUsageWire = true
				}
			}
		}
	}
	wireMu.Unlock()
	if !sawCompactStartWire || !sawCompactEndWire || !sawCompactUsageWire {
		t.Fatalf("compaction wire events missing: start=%v end=%v usage=%v",
			sawCompactStartWire, sawCompactEndWire, sawCompactUsageWire)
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

type restoreRecoveryAdapter struct {
	mu           sync.Mutex
	openSessions []string
	sentPrompts  []string
	failWith     error
	freshID      string
	doneCh       chan struct{}
}

func (a *restoreRecoveryAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "acp-antigravity", Provider: "agy"}
}

func (a *restoreRecoveryAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *restoreRecoveryAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.openSessions = append(a.openSessions, cfg.SessionID)
	failWith := a.failWith
	freshID := a.freshID
	a.mu.Unlock()
	if cfg.SessionID != "" && failWith != nil {
		return nil, failWith
	}
	return &restoreRecoverySession{
		id:      freshID,
		cfg:     cfg,
		adapter: a,
	}, nil
}

type restoreRecoverySession struct {
	id      string
	cfg     adapters.SessionConfig
	adapter *restoreRecoveryAdapter
}

func (s *restoreRecoverySession) SessionID() string { return s.id }
func (s *restoreRecoverySession) Send(_ context.Context, req adapters.PromptRequest) error {
	s.adapter.mu.Lock()
	s.adapter.sentPrompts = append(s.adapter.sentPrompts, req.Text)
	s.adapter.mu.Unlock()
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-rec"})
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-rec", Delta: "recovered ok"})
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-rec"})
	s.adapter.doneCh <- struct{}{}
	return nil
}
func (s *restoreRecoverySession) Interrupt(context.Context) error                { return nil }
func (s *restoreRecoverySession) SetModel(context.Context, string, string) error { return nil }
func (s *restoreRecoverySession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *restoreRecoverySession) Close(context.Context) error { return nil }

func TestLiveStaleProviderSessionAutoRecoveryAndContextCarryOver(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	adp := &restoreRecoveryAdapter{
		failWith: errors.Join(adapters.ErrSessionRestoreFailed, errors.New("Failed to read session stale-9e67481f")),
		freshID:  "fresh-conv-2",
		doneCh:   make(chan struct{}, 2),
	}
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(_ string) (adapters.Adapter, error) {
			return adp, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:                "s-rec",
		WorkspaceDir:      t.TempDir(),
		ProviderKind:      "agy",
		ProviderSessionID: "stale-9e67481f",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for i, row := range []struct {
		id      string
		kind    chatjournal.ItemKind
		role    string
		state   string
		payload string
	}{
		{"h-1", chatjournal.ItemKindMessage, "user", "completed", `{"text":"prior user hello"}`},
		{"h-2", chatjournal.ItemKindMessage, "assistant", "completed", `{"text":"prior assistant reply"}`},
		{"h-3", chatjournal.ItemKindStatus, "system", "failed", `{"text":"start agy adapter failed: old noise"}`},
	} {
		seq := int64(i + 1)
		if err := svc.journal.UpsertItem(ctx, chatjournal.Item{
			SessionID: "s-rec", Epoch: "epoch-1", ItemID: row.id,
			Ordinal: seq, Revision: 1, Sequence: seq,
			Kind: row.kind, Role: row.role, LifecycleState: row.state, PayloadJSON: row.payload,
		}); err != nil {
			t.Fatalf("seed item %s: %v", row.id, err)
		}
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-rec", Text: "你好?"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-adp.doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for recovered turn")
	}

	adp.mu.Lock()
	opens := slices.Clone(adp.openSessions)
	prompts := slices.Clone(adp.sentPrompts)
	adp.mu.Unlock()
	if !slices.Equal(opens, []string{"stale-9e67481f", ""}) {
		t.Fatalf("Open sequence = %v, want [stale-9e67481f \"\"]", opens)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "prior user hello") ||
		!strings.Contains(prompts[0], "prior assistant reply") || !strings.Contains(prompts[0], "你好?") {
		t.Fatalf("replacement prompt missing carried-over history or user text: %q", prompts)
	}
	if strings.Contains(prompts[0], "old noise") {
		t.Fatalf("replacement prompt must omit prior error rows: %q", prompts[0])
	}
	snap, err := svc.GetSession(ctx, "s-rec")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if snap.Session.ProviderSessionID != "fresh-conv-2" {
		t.Fatalf("persisted provider_session_id = %q, want fresh-conv-2", snap.Session.ProviderSessionID)
	}
}

func TestLiveToolCoalescerMetadataContentBlocksAndBlankSegmentSuppression(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var wireMu sync.Mutex
	var toolFrames []chatjournal.WireItem
	var blankAssistantWire bool
	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true})
	done := make(chan struct{}, 1)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			decoded, derr := dec.Decode(ev)
			if derr != nil {
				t.Errorf("decode wire: %v", derr)
				return
			}
			wireMu.Lock()
			for _, it := range decoded.Items {
				if it.Kind == chatjournal.ItemKindToolCall {
					toolFrames = append(toolFrames, it)
				}
				if it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" && strings.TrimSpace(it.Text) == "" {
					blankAssistantWire = true
				}
			}
			wireMu.Unlock()
			if !decoded.TurnRunning {
				select {
				case done <- struct{}{}:
				default:
				}
			}
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-meta"})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "   \n\t  "})
					cfg.OnEvent(adapters.SessionEvent{
						Kind:     adapters.EventToolStart,
						ItemID:   "cmd-1",
						ToolName: "shell",
						RawInput: json.RawMessage(`{"command":"go test ./..."}`),
						FilePath: "core/chat/stream.go",
					})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventToolUpdate, ItemID: "cmd-1", Delta: "PASS ok\n"})
					time.Sleep(110 * time.Millisecond)
					cfg.OnEvent(adapters.SessionEvent{
						Kind:      adapters.EventToolEnd,
						ItemID:    "cmd-1",
						RawOutput: json.RawMessage(`{"content":[{"type":"text","text":"final block"}]}`),
					})
					cfg.OnEvent(adapters.SessionEvent{
						Kind:     adapters.EventToolStart,
						ItemID:   "read-1",
						ToolName: "read",
						RawInput: json.RawMessage(`{"path":"README.md"}`),
						FilePath: "README.md",
					})
					cfg.OnEvent(adapters.SessionEvent{
						Kind:      adapters.EventToolEnd,
						ItemID:    "read-1",
						RawOutput: json.RawMessage(`{"content":[{"type":"text","text":"readme text"}]}`),
					})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-meta"})
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-meta", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-meta", Text: "run"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-done

	wireMu.Lock()
	defer wireMu.Unlock()
	if blankAssistantWire {
		t.Fatal("whitespace-only assistant segment must not emit live WireItem")
	}
	var sawCoalescedMeta bool
	for _, f := range toolFrames {
		if f.ItemID == "cmd-1" && f.LifecycleState == "running" && f.OutputHead != "" {
			if len(f.RawInput) == 0 || f.FilePath != "core/chat/stream.go" || f.PayloadJSON == "" {
				t.Fatalf("coalesced running tool frame stripped metadata: %+v", f)
			}
			sawCoalescedMeta = true
		}
	}
	if !sawCoalescedMeta {
		t.Fatalf("expected coalesced running frame for cmd-1, got %+v", toolFrames)
	}
	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-meta"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var readOut string
	for _, it := range page.Items {
		if it.ItemID == "read-1" {
			var p struct {
				Output string `json:"output"`
			}
			_ = json.Unmarshal([]byte(it.PayloadJSON), &p)
			readOut = p.Output
		}
	}
	if readOut != "readme text" {
		t.Fatalf("extractRawOutputText content[] block = %q, want %q", readOut, "readme text")
	}
}

func TestLiveHarnessSwitchContextPackAndModelReset(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var mu sync.Mutex
	reqsByProvider := map[string][]adapters.PromptRequest{}
	doneCh := make(chan string, 4)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(kind string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
					mu.Lock()
					reqsByProvider[kind] = append(reqsByProvider[kind], req)
					mu.Unlock()
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + kind})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "reply-" + kind})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
					doneCh <- kind
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-sw", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	oldModel := "gpt-5.4"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{SessionID: "s-sw", Model: &oldModel}); err != nil {
		t.Fatalf("UpdateSessionOptions: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-sw", MessageID: "m1", Text: "Remember SECRET-42"}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	<-doneCh

	if _, err := svc.HandoffSession(ctx, HandoffRequest{SessionID: "s-sw", TargetAgent: "claude", TargetModel: ""}); err != nil {
		t.Fatalf("HandoffSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-sw", MessageID: "m2", Text: "Recall secret"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	<-doneCh

	mu.Lock()
	claudeReqs := slices.Clone(reqsByProvider["claude"])
	mu.Unlock()
	if len(claudeReqs) != 1 {
		t.Fatalf("expected 1 claude prompt, got %d", len(claudeReqs))
	}
	if !strings.Contains(claudeReqs[0].Text, "SECRET-42") {
		t.Fatalf("claude prompt missing harness-switch context pack: %q", claudeReqs[0].Text)
	}
	if claudeReqs[0].Model != "" {
		t.Fatalf("stale codex model leaked to claude: %q", claudeReqs[0].Model)
	}
}

type coldOpenAdapter struct {
	openFn func(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error)
}

func (a *coldOpenAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "cold", Provider: "codex"}
}
func (a *coldOpenAdapter) ProbeModels(context.Context, catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}
func (a *coldOpenAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(ctx, cfg)
}

func TestLiveStopDuringColdOpenTurnIDRebindCancelledAndClear(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	openEntered := make(chan struct{})
	openUnblock := make(chan struct{})
	sendCalled := make(chan struct{}, 1)
	var wireMu sync.Mutex
	var stopFalseEmitted bool

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			if !ev.TurnRunning {
				wireMu.Lock()
				stopFalseEmitted = true
				wireMu.Unlock()
			}
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(openCtx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					close(openEntered)
					select {
					case <-openUnblock:
					case <-openCtx.Done():
						return nil, openCtx.Err()
					}
					return &lifecycleScriptSession{
						cfg: cfg,
						sendFn: func(context.Context, adapters.SessionConfig, adapters.PromptRequest) error {
							sendCalled <- struct{}{}
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-cold", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-cold", MessageID: "m-cold", Text: "slow"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-openEntered
	if err := svc.StopSession(ctx, "s-cold"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	close(openUnblock)
	select {
	case <-sendCalled:
		t.Fatal("live.Send executed after StopSession during cold Open")
	case <-time.After(150 * time.Millisecond):
	}
	wireMu.Lock()
	emitted := stopFalseEmitted
	wireMu.Unlock()
	if !emitted {
		t.Fatal("StopSession during cold Open must emit TurnRunning=false")
	}

	var rebindDone = make(chan struct{}, 2)
	svc2, err := NewService(ServiceOptions{
		DB:                 openChatTestDB(t),
		AttachmentsDir:     filepath.Join(t.TempDir(), "att2"),
		EnableLiveAdapters: true,
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			if !ev.TurnRunning {
				select {
				case rebindDone <- struct{}{}:
				default:
				}
			}
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
					if req.Text == "rebind" {
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "EARLY_"})
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "prov-turn-77"})
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "MAIN"})
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "prov-turn-77", StopReason: "interrupted"})
						return nil
					}
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-2"})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-2"})
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService 2: %v", err)
	}
	t.Cleanup(svc2.Close)

	if _, err := svc2.CreateSession(ctx, CreateSessionRequest{ID: "s-rebind", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc2.Send(ctx, SendRequest{SessionID: "s-rebind", MessageID: "u-1", Text: "rebind"}); err != nil {
		t.Fatalf("Send rebind: %v", err)
	}
	<-rebindDone

	page, err := svc2.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-rebind"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var userTID, asstTID, turnLC string
	var gotEarly bool
	for _, it := range page.Items {
		if it.ItemID == "u-1" {
			userTID = it.TurnItemID
		}
		if it.Role == "assistant" {
			asstTID = it.TurnItemID
			gotEarly = strings.Contains(it.PayloadJSON, "EARLY_MAIN")
		}
		if it.Kind == chatjournal.ItemKindTurn {
			turnLC = it.LifecycleState
		}
	}
	if userTID != "prov-turn-77" || asstTID != "prov-turn-77" || !gotEarly {
		t.Fatalf("turn rebind mismatch: userTID=%q asstTID=%q gotEarly=%v", userTID, asstTID, gotEarly)
	}
	if turnLC != "cancelled" {
		t.Fatalf("interrupted stopReason lifecycle = %q, want cancelled", turnLC)
	}

	if _, err := svc2.Send(ctx, SendRequest{
		SessionID: "s-rebind", MessageID: "q-1", Text: "queued", Mode: delivery.ModeQueue, ForceQueue: true,
	}); err != nil {
		t.Fatalf("Send queued: %v", err)
	}
	clr, err := svc2.ClearSession(ctx, "s-rebind")
	if err != nil {
		t.Fatalf("ClearSession: %v", err)
	}
	if !clr.OK || !clr.QueuePaused || clr.ContextBoundary <= 0 || clr.DividerItemID == "" {
		t.Fatalf("unexpected ClearSession result: %+v", clr)
	}
	snap, err := svc2.GetSession(ctx, "s-rebind")
	if err != nil {
		t.Fatalf("GetSession after clear: %v", err)
	}
	if snap.State.ContextBoundary != clr.ContextBoundary || snap.Session.ProviderSessionID != "" ||
		snap.QueuePause == nil || !snap.QueuePause.HasReason(delivery.PauseCleared) {
		t.Fatalf("unexpected session state after ClearSession: %+v", snap)
	}
}

func TestLiveForkRewindContextCarryoverAndSendAllSwitch(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	gotPrompt := make(chan struct {
		provider string
		text     string
	}, 8)
	var openSeq int
	var mu sync.Mutex
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					mu.Lock()
					openSeq++
					id := fmt.Sprintf("%s-%d", provider, openSeq)
					mu.Unlock()
					return &lifecycleScriptSession{
						cfg: cfg,
						sendFn: func(_ context.Context, scfg adapters.SessionConfig, req adapters.PromptRequest) error {
							scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted})
							scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "ack:" + id + ":" + req.Text})
							scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, StopReason: "completed"})
							gotPrompt <- struct {
								provider string
								text     string
							}{provider: provider, text: req.Text}
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	waitIdle := func(sessID string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if snap, gerr := svc.GetSession(ctx, sessID); gerr == nil && !snap.Busy {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s idle", sessID)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-orig", WorkspaceDir: t.TempDir(), ProviderKind: "claude"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-orig", MessageID: "u1", Text: "codeword ALPHA-42"}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	<-gotPrompt
	waitIdle("s-orig")

	page, _ := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-orig"})
	var asstID string
	for _, it := range page.Items {
		if it.Role == "assistant" {
			asstID = it.ItemID
		}
	}
	if _, err := svc.ForkSession(ctx, ForkRequest{
		SourceSessionID: "s-orig", NewSessionID: "s-fork", ThroughItemID: asstID,
	}); err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-fork", MessageID: "uf1", Text: "recall codeword"}); err != nil {
		t.Fatalf("Send fork: %v", err)
	}
	forkP := <-gotPrompt
	if !strings.Contains(forkP.text, "ALPHA-42") {
		t.Fatalf("portable fork lost prior context: %q", forkP.text)
	}
	waitIdle("s-fork")

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-orig", MessageID: "u2", Text: "mistake turn"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	<-gotPrompt
	waitIdle("s-orig")
	if _, err := svc.RewindSession(ctx, RewindRequest{SessionID: "s-orig", ItemID: "u2"}); err != nil {
		t.Fatalf("RewindSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-orig", MessageID: "u3", Text: "after rewind"}); err != nil {
		t.Fatalf("Send 3: %v", err)
	}
	rewP := <-gotPrompt
	if !strings.Contains(rewP.text, "ALPHA-42") || strings.Contains(rewP.text, "mistake turn") {
		t.Fatalf("post-rewind prompt mismatch: %q", rewP.text)
	}
	waitIdle("s-orig")

	var wireMu sync.Mutex
	var wireIDs []string
	svc.SubscribeWire("s-orig", "sub-sw", func(ev chatjournal.WireEvent) bool {
		wireMu.Lock()
		for _, it := range ev.Items {
			wireIDs = append(wireIDs, it.ItemID)
		}
		wireMu.Unlock()
		return true
	})
	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-orig", MessageID: "q-sw", Text: "switch to codex", TargetAgent: "codex", ForceQueue: true,
	}); err != nil {
		t.Fatalf("ForceQueue: %v", err)
	}
	ql, err := svc.ListQueue(ctx, "s-orig", "")
	if err != nil {
		t.Fatalf("ListQueue: %v", err)
	}
	if _, err := svc.SendAllQueue(ctx, SendAllQueueRequest{SessionID: "s-orig", ExpectedRevision: ql.QueueRevision}); err != nil {
		t.Fatalf("SendAllQueue: %v", err)
	}
	swP := <-gotPrompt
	if swP.provider != "codex" {
		t.Fatalf("SendAllQueue dispatched to %q, want codex", swP.provider)
	}
	wireMu.Lock()
	sawSwitchDivider := false
	for _, id := range wireIDs {
		if strings.HasPrefix(id, "harness-switch:") {
			sawSwitchDivider = true
		}
	}
	wireMu.Unlock()
	if !sawSwitchDivider {
		t.Fatalf("SendAllQueue cross-agent switch did not emit harness-switch divider on wire: %v", wireIDs)
	}
}

func TestLiveToolReplaceLinearWirePerSessionOpenStopFenceAndClear(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	fastOpened := make(chan struct{}, 1)
	var lateCfg adapters.SessionConfig
	var sendMu sync.Mutex
	lateSends := 0
	lateSecondEntered := make(chan struct{})
	clearCloseEntered := make(chan struct{})
	releaseClearClose := make(chan struct{})
	racedSendStarted := make(chan struct{})
	clrOpens := 0

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(octx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					switch {
					case strings.Contains(cfg.CWD, "slow-ws"):
						close(slowStarted)
						select {
						case <-releaseSlow:
						case <-octx.Done():
							return nil, octx.Err()
						}
					case strings.Contains(cfg.CWD, "fast-ws"):
						fastOpened <- struct{}{}
					case strings.Contains(cfg.CWD, "late-ws"):
						lateCfg = cfg
						return &lifecycleScriptSession{
							cfg: cfg,
							sendFn: func(_ context.Context, scfg adapters.SessionConfig, _ adapters.PromptRequest) error {
								sendMu.Lock()
								lateSends++
								n := lateSends
								sendMu.Unlock()
								if n == 1 {
									scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t1"})
									scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t1"})
									return nil
								}
								close(lateSecondEntered)
								return nil
							},
						}, nil
					case strings.Contains(cfg.CWD, "clr-ws"):
						sendMu.Lock()
						clrOpens++
						cur := clrOpens
						sendMu.Unlock()
						return &clearRaceSession{
							cfg: cfg,
							sendFn: func(_ context.Context, scfg adapters.SessionConfig) error {
								if cur == 1 {
									scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "c1"})
									scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "c1"})
									return nil
								}
								scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "c-after"})
								close(racedSendStarted)
								return nil
							},
							closeFn: func() {
								if cur == 1 {
									close(clearCloseEntered)
									<-releaseClearClose
								}
							},
						}, nil
					case strings.Contains(cfg.CWD, "tool-ws"):
						return &lifecycleScriptSession{
							cfg: cfg,
							sendFn: func(_ context.Context, scfg adapters.SessionConfig, _ adapters.PromptRequest) error {
								scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "tt"})
								scfg.OnEvent(adapters.SessionEvent{
									Kind: adapters.EventToolStart, ItemID: "tc-1", ToolName: "shell",
									RawInput: json.RawMessage(`{"command":"seq"}`),
								})
								chunk := strings.Repeat("a", 1024)
								for i := 0; i < 20; i++ {
									scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventToolUpdate, ItemID: "tc-1", Delta: chunk})
									if i%2 == 1 {
										time.Sleep(65 * time.Millisecond)
									}
								}
								scfg.OnEvent(adapters.SessionEvent{
									Kind: adapters.EventToolUpdate, ItemID: "tc-1", Delta: "tail-only\n", ReplaceOutput: true,
								})
								scfg.OnEvent(adapters.SessionEvent{
									Kind: adapters.EventToolEnd, ItemID: "tc-1", ToolName: "shell",
									RawOutput: json.RawMessage(`{"content":[{"type":"text","text":"final-clean\n"}]}`),
								})
								scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "tt"})
								return nil
							},
						}, nil
					}
					return &lifecycleScriptSession{
						cfg: cfg,
						sendFn: func(_ context.Context, scfg adapters.SessionConfig, _ adapters.PromptRequest) error {
							scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted})
							scfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	mkDir := func(name string) string {
		d := filepath.Join(t.TempDir(), name)
		_ = os.MkdirAll(d, 0o755)
		return d
	}

	_, _ = svc.CreateSession(ctx, CreateSessionRequest{ID: "s-slow", WorkspaceDir: mkDir("slow-ws"), ProviderKind: "codex"})
	_, _ = svc.CreateSession(ctx, CreateSessionRequest{ID: "s-fast", WorkspaceDir: mkDir("fast-ws"), ProviderKind: "codex"})
	_, _ = svc.Send(ctx, SendRequest{SessionID: "s-slow", MessageID: "ms1", Text: "slow"})
	<-slowStarted
	_, _ = svc.Send(ctx, SendRequest{SessionID: "s-fast", MessageID: "mf1", Text: "fast"})
	select {
	case <-fastOpened:
	case <-time.After(1 * time.Second):
		close(releaseSlow)
		t.Fatal("per-session open lock must not block unrelated session")
	}
	close(releaseSlow)

	_, _ = svc.CreateSession(ctx, CreateSessionRequest{ID: "s-late", WorkspaceDir: mkDir("late-ws"), ProviderKind: "codex"})
	_, _ = svc.Send(ctx, SendRequest{SessionID: "s-late", MessageID: "ml1", Text: "warm"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ := svc.GetSession(ctx, "s-late"); !snap.Busy {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_, _ = svc.Send(ctx, SendRequest{SessionID: "s-late", MessageID: "ml2", Text: "stop-me"})
	<-lateSecondEntered
	if err := svc.StopSession(ctx, "s-late"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	lateCfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "late-ghost"})
	if snap, _ := svc.GetSession(ctx, "s-late"); snap.Busy || snap.ActiveTurnItemID != "" {
		t.Fatalf("late EventTurnStarted resurrected stopped turn: busy=%v active=%q", snap.Busy, snap.ActiveTurnItemID)
	}

	_, _ = svc.CreateSession(ctx, CreateSessionRequest{ID: "s-tool", WorkspaceDir: mkDir("tool-ws"), ProviderKind: "codex"})
	var wireMu sync.Mutex
	var runningWireBytes int
	svc.SubscribeWire("s-tool", "sub-tool", func(ev chatjournal.WireEvent) bool {
		b, _ := json.Marshal(ev)
		wireMu.Lock()
		for _, it := range ev.Items {
			if it.ItemID == "tc-1" && it.LifecycleState == "running" {
				runningWireBytes += len(b)
			}
		}
		wireMu.Unlock()
		return true
	})
	_, _ = svc.Send(ctx, SendRequest{SessionID: "s-tool", MessageID: "mt1", Text: "run"})
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ := svc.GetSession(ctx, "s-tool"); !snap.Busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	wireMu.Lock()
	gotWire := runningWireBytes
	wireMu.Unlock()
	if gotWire > 60*1024 {
		t.Fatalf("streaming tool wire bytes blew up quadratically: %d bytes for 20 KiB output", gotWire)
	}
	page, _ := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-tool"})
	for _, it := range page.Items {
		if it.ItemID == "tc-1" {
			var doc struct {
				Output string `json:"output"`
			}
			_ = json.Unmarshal([]byte(it.PayloadJSON), &doc)
			if doc.Output != "final-clean\n" {
				t.Fatalf("persisted tool output = %q, want %q", doc.Output, "final-clean\n")
			}
		}
	}

	_, _ = svc.CreateSession(ctx, CreateSessionRequest{ID: "s-clr", WorkspaceDir: mkDir("clr-ws"), ProviderKind: "codex"})
	_, _ = svc.Send(ctx, SendRequest{SessionID: "s-clr", MessageID: "mc1", Text: "first"})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ := svc.GetSession(ctx, "s-clr"); !snap.Busy {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	clrDone := make(chan ClearSessionResult, 1)
	go func() {
		r, _ := svc.ClearSession(ctx, "s-clr")
		clrDone <- r
	}()
	<-clearCloseEntered
	_, _ = svc.Send(ctx, SendRequest{SessionID: "s-clr", MessageID: "mc-after", Text: "after clear"})
	<-racedSendStarted
	close(releaseClearClose)
	clrRes := <-clrDone
	var afterSeq int64
	_ = db.QueryRowContext(ctx, `SELECT sequence FROM chat_items WHERE session_id = 's-clr' AND item_id = 'mc-after'`).Scan(&afterSeq)
	if afterSeq <= clrRes.ContextBoundary {
		t.Fatalf("concurrent Send raced behind ClearSession boundary: seq=%d boundary=%d", afterSeq, clrRes.ContextBoundary)
	}
	var divPayload string
	_ = db.QueryRowContext(ctx, `SELECT payload_json FROM chat_items WHERE session_id = 's-clr' AND item_id = ?`, clrRes.DividerItemID).Scan(&divPayload)
	if !strings.Contains(divPayload, `"presentation":"cleared"`) {
		t.Fatalf("ClearSession divider presentation mismatch: %s", divPayload)
	}
}

type clearRaceSession struct {
	cfg     adapters.SessionConfig
	sendFn  func(context.Context, adapters.SessionConfig) error
	closeFn func()
}

func (s *clearRaceSession) SessionID() string { return "clr-sess" }
func (s *clearRaceSession) Send(ctx context.Context, _ adapters.PromptRequest) error {
	return s.sendFn(ctx, s.cfg)
}
func (s *clearRaceSession) Interrupt(context.Context) error                { return nil }
func (s *clearRaceSession) SetModel(context.Context, string, string) error { return nil }
func (s *clearRaceSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *clearRaceSession) Close(context.Context) error {
	if s.closeFn != nil {
		s.closeFn()
	}
	return nil
}

type modelTrackSession struct {
	cfg       adapters.SessionConfig
	setModels *[]string
	mu        *sync.Mutex
	done      chan struct{}
}

func (s *modelTrackSession) SessionID() string { return "mod-track" }
func (s *modelTrackSession) Send(_ context.Context, _ adapters.PromptRequest) error {
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted})
	s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
	s.done <- struct{}{}
	return nil
}
func (s *modelTrackSession) Interrupt(context.Context) error { return nil }
func (s *modelTrackSession) SetModel(_ context.Context, model, effort string) error {
	s.mu.Lock()
	*s.setModels = append(*s.setModels, model+":"+effort)
	s.mu.Unlock()
	return nil
}
func (s *modelTrackSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *modelTrackSession) Close(context.Context) error { return nil }

func TestLiveSyncModelBackToDefault(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	var mu sync.Mutex
	var setModels []string
	done := make(chan struct{}, 2)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					return &modelTrackSession{cfg: cfg, setModels: &setModels, mu: &mu, done: done}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-mod", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	m1, e1 := "o3", "high"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{SessionID: "s-mod", Model: &m1, Effort: &e1}); err != nil {
		t.Fatalf("UpdateSessionOptions 1: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-mod", MessageID: "m1", Text: "first"}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ := svc.GetSession(ctx, "s-mod"); !snap.Busy {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	empty := ""
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{SessionID: "s-mod", Model: &empty, Effort: &empty}); err != nil {
		t.Fatalf("UpdateSessionOptions default: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-mod", MessageID: "m2", Text: "second"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	<-done

	mu.Lock()
	got := slices.Clone(setModels)
	mu.Unlock()
	if !slices.Equal(got, []string{":"}) {
		t.Fatalf("syncLiveSessionModel calls = %v, want [:] (explicit reset to Default)", got)
	}
}

type syncInterruptRevertSession struct {
	id          string
	onSend      func(ctx context.Context, req adapters.PromptRequest) error
	onInterrupt func(ctx context.Context) error
	onRevert    func(ctx context.Context, turnID string) error
	onSetModel  func(ctx context.Context, model, effort string) error
	onSetPerm   func(ctx context.Context, mode adapters.PermissionMode) error
	onClose     func(ctx context.Context) error
}

func (s *syncInterruptRevertSession) SessionID() string { return s.id }
func (s *syncInterruptRevertSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.onSend != nil {
		return s.onSend(ctx, req)
	}
	return nil
}
func (s *syncInterruptRevertSession) Interrupt(ctx context.Context) error {
	if s.onInterrupt != nil {
		return s.onInterrupt(ctx)
	}
	return nil
}
func (s *syncInterruptRevertSession) Revert(ctx context.Context, turnID string) error {
	if s.onRevert != nil {
		return s.onRevert(ctx, turnID)
	}
	return nil
}
func (s *syncInterruptRevertSession) SetModel(ctx context.Context, model, effort string) error {
	if s.onSetModel != nil {
		return s.onSetModel(ctx, model, effort)
	}
	return nil
}
func (s *syncInterruptRevertSession) SetPermissionMode(ctx context.Context, mode adapters.PermissionMode) error {
	if s.onSetPerm != nil {
		return s.onSetPerm(ctx, mode)
	}
	return nil
}
func (s *syncInterruptRevertSession) Close(ctx context.Context) error {
	if s.onClose != nil {
		return s.onClose(ctx)
	}
	return nil
}

func TestClearSessionConcurrentToolEndAndPendingPrompt(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	inSend := make(chan struct{}, 2)
	promptReady := make(chan struct{}, 1)
	var onEvent func(adapters.SessionEvent)
	var svc *Service
	var err error
	svc, err = NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					onEvent = cfg.OnEvent
					return &syncInterruptRevertSession{
						id: "p-clr",
						onSend: func(sctx context.Context, req adapters.PromptRequest) error {
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-1"})
							if req.Text == "with-prompt" {
								go func() {
									_, _ = cfg.OnInboundRequest(sctx, adapters.InboundRequest{
										RequestID: "req-clr", Kind: "permission", ToolName: "bash",
										Payload: json.RawMessage(`{"toolName":"bash","command":"echo 1"}`),
									})
								}()
								go func() {
									for i := 0; i < 100; i++ {
										if ps, _ := svc.ListPrompts(ctx, "s-clr"); len(ps) > 0 {
											select {
											case promptReady <- struct{}{}:
											default:
											}
											return
										}
										time.Sleep(10 * time.Millisecond)
									}
								}()
							}
							select {
							case inSend <- struct{}{}:
							default:
							}
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-clr", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-clr", Text: "with-prompt"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-inSend
	select {
	case <-promptReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pending prompt")
	}

	evDone := make(chan struct{})
	clrDone := make(chan error, 1)
	start := make(chan struct{})
	go func() {
		defer close(evDone)
		<-start
		for i := 0; i < 20; i++ {
			onEvent(adapters.SessionEvent{
				Kind: adapters.EventToolEnd, TurnID: "t-1", ItemID: fmt.Sprintf("tool-%d", i),
				ToolName: "bash", RawOutput: json.RawMessage(`{"output":"ok"}`),
			})
		}
	}()
	go func() {
		<-start
		_, cerr := svc.ClearSession(ctx, "s-clr")
		clrDone <- cerr
	}()
	close(start)

	select {
	case cerr := <-clrDone:
		if cerr != nil {
			t.Fatalf("ClearSession: %v", cerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ClearSession deadlocked with concurrent EventToolEnd")
	}
	<-evDone

	res, err := svc.Send(ctx, SendRequest{SessionID: "s-clr", Text: "after-clear"})
	if err != nil {
		t.Fatalf("Send after clear: %v", err)
	}
	if res.Admission.Outcome != delivery.AdmissionImmediate {
		t.Fatalf("post-clear Send outcome = %q, want immediate", res.Admission.Outcome)
	}
}

func TestStopAndRewindReleaseSendMuBeforeProviderRPC(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	inSend := make(chan struct{}, 2)
	var svc *Service
	var err error
	svc, err = NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					return &syncInterruptRevertSession{
						id: "p-rpc",
						onSend: func(_ context.Context, _ adapters.PromptRequest) error {
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-1"})
							select {
							case inSend <- struct{}{}:
							default:
							}
							return nil
						},
						onInterrupt: func(ictx context.Context) error {
							svc.PersistItem(ictx, "s-rpc", "epoch-1", "during-int", "turn-1", chatjournal.ItemKindStatus, "system", "completed", "ok")
							return nil
						},
						onRevert: func(rctx context.Context, _ string) error {
							svc.PersistItem(rctx, "s-rpc", "epoch-1", "during-rev", "turn-1", chatjournal.ItemKindStatus, "system", "completed", "ok")
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-rpc", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-rpc", MessageID: "m-1", Text: "run"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-inSend

	stopCtx, stopCancel := context.WithTimeout(ctx, 2*time.Second)
	defer stopCancel()
	if err := svc.StopSession(stopCtx, "s-rpc"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	rewCtx, rewCancel := context.WithTimeout(ctx, 2*time.Second)
	defer rewCancel()
	if _, err := svc.RewindSession(rewCtx, RewindRequest{SessionID: "s-rpc", ItemID: "m-1"}); err != nil {
		t.Fatalf("RewindSession: %v", err)
	}
}

func TestSendImmediateTargetAgentQueuedCommitAndExplicitFalseOptions(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	var mu sync.Mutex
	var dispatches []struct {
		provider string
		fast     *bool
		plan     *bool
	}
	turnDone := make(chan struct{}, 4)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					return &syncInterruptRevertSession{
						id: provider + "-sess",
						onSend: func(_ context.Context, req adapters.PromptRequest) error {
							mu.Lock()
							dispatches = append(dispatches, struct {
								provider string
								fast     *bool
								plan     *bool
							}{provider: provider, fast: req.Fast, plan: req.PlanMode})
							mu.Unlock()
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + provider})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-" + provider})
							turnDone <- struct{}{}
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{ID: "s-sw", WorkspaceDir: t.TempDir(), ProviderKind: "codex"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	on, off := true, false
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{SessionID: "s-sw", Fast: &on, PlanMode: &on}); err != nil {
		t.Fatalf("UpdateSessionOptions(on): %v", err)
	}
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{SessionID: "s-sw", Fast: &off, PlanMode: &off}); err != nil {
		t.Fatalf("UpdateSessionOptions(off): %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-sw", Text: "imm-switch", TargetAgent: "claude"}); err != nil {
		t.Fatalf("Send immediate switch: %v", err)
	}
	<-turnDone
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ := svc.GetSession(ctx, "s-sw"); !snap.Busy && snap.Session.ProviderHandoffJSON == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, err := svc.GetSession(ctx, "s-sw")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if snap.Session.ProviderKind != "claude" || snap.Session.ProviderHandoffJSON != "" {
		t.Fatalf("immediate TargetAgent switch did not commit: provider=%q handoff=%q",
			snap.Session.ProviderKind, snap.Session.ProviderHandoffJSON)
	}

	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-sw", MessageID: "q-back", Text: "queued-back", TargetAgent: "codex", ForceQueue: true,
	}); err != nil {
		t.Fatalf("Send queued: %v", err)
	}
	qList, err := svc.ListQueue(ctx, "s-sw", "")
	if err != nil {
		t.Fatalf("ListQueue: %v", err)
	}
	if _, err := svc.SendAllQueue(ctx, SendAllQueueRequest{SessionID: "s-sw", ExpectedRevision: qList.QueueRevision}); err != nil {
		t.Fatalf("SendAllQueue: %v", err)
	}
	<-turnDone
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ = svc.GetSession(ctx, "s-sw"); !snap.Busy && snap.Session.ProviderHandoffJSON == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if snap.Session.ProviderKind != "codex" || snap.Session.ProviderHandoffJSON != "" {
		t.Fatalf("SendAllQueue cross-agent switch did not commit: provider=%q handoff=%q",
			snap.Session.ProviderKind, snap.Session.ProviderHandoffJSON)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(dispatches) != 2 || dispatches[0].provider != "claude" || dispatches[1].provider != "codex" {
		t.Fatalf("unexpected dispatches: %+v", dispatches)
	}
	for i, d := range dispatches {
		if d.fast == nil || *d.fast || d.plan == nil || *d.plan {
			t.Fatalf("dispatch %d expected explicit &false for fast/plan, got fast=%v plan=%v", i, d.fast, d.plan)
		}
	}
}

func TestDetachedLiveSessionEventsAndClearInFlightGhostFencing(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	t.Run("clear_ignores_detached_events", func(t *testing.T) {
		turnStarted := make(chan struct{})
		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &coldOpenAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						return &syncInterruptRevertSession{
							id: "old-cli",
							onSend: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-old"})
								close(turnStarted)
								return nil
							},
							onInterrupt: func(_ context.Context) error {
								cfg.OnEvent(adapters.SessionEvent{
									Kind:      adapters.EventToolEnd,
									ItemID:    "late-tool-after-clear",
									ToolName:  "shell",
									RawOutput: json.RawMessage(`{"output":"leaked"}`),
								})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "leaked"})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
								return nil
							},
						}, nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(svc.Close)

		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: "s-det-clr", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-det-clr", Text: "run"}); err != nil {
			t.Fatalf("Send: %v", err)
		}
		<-turnStarted
		clrRes, err := svc.ClearSession(ctx, "s-det-clr")
		if err != nil {
			t.Fatalf("ClearSession: %v", err)
		}
		page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-det-clr"})
		if err != nil {
			t.Fatalf("HistoryPage: %v", err)
		}
		for _, it := range page.Items {
			if it.Sequence > clrRes.ContextBoundary {
				t.Fatalf("detached event persisted after context_boundary=%d: %+v", clrRes.ContextBoundary, it)
			}
		}
		if snap, _ := svc.GetSession(ctx, "s-det-clr"); snap.Busy {
			t.Fatalf("expected idle after clear, got busy=%v", snap.Busy)
		}
	})

	t.Run("handoff_ignores_detached_events_and_inbound_requests", func(t *testing.T) {
		var onEventA func(adapters.SessionEvent)
		var onInboundA func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
		aDone := make(chan struct{})
		bStarted := make(chan struct{})
		releaseCloseA := make(chan struct{})

		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			AdapterFactory: func(provider string) (adapters.Adapter, error) {
				return &coldOpenAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						if provider == "codex" {
							onEventA = cfg.OnEvent
							onInboundA = cfg.OnInboundRequest
							return &syncInterruptRevertSession{
								id: "codex-1",
								onSend: func(_ context.Context, _ adapters.PromptRequest) error {
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-a"})
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-a"})
									close(aDone)
									return nil
								},
								onClose: func(_ context.Context) error {
									<-releaseCloseA
									return nil
								},
							}, nil
						}
						return &syncInterruptRevertSession{
							id: "claude-1",
							onSend: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-b"})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-b", Delta: "ok"})
								close(bStarted)
								return nil
							},
						}, nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(func() {
			select {
			case <-releaseCloseA:
			default:
				close(releaseCloseA)
			}
			svc.Close()
		})

		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: "s-det-ho", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-det-ho", MessageID: "m-a", Text: "a"}); err != nil {
			t.Fatalf("Send A: %v", err)
		}
		<-aDone
		for i := 0; i < 100; i++ {
			if sn, _ := svc.GetSession(ctx, "s-det-ho"); !sn.Busy {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		hoDone := make(chan error, 1)
		go func() {
			_, herr := svc.HandoffSession(ctx, HandoffRequest{SessionID: "s-det-ho", TargetAgent: "claude"})
			hoDone <- herr
		}()
		for i := 0; i < 100; i++ {
			if sn, _ := svc.GetSession(ctx, "s-det-ho"); sn.Session.ProviderKind == "claude" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-det-ho", MessageID: "m-b", Text: "b"}); err != nil {
			t.Fatalf("Send B: %v", err)
		}
		<-bStarted

		onEventA(adapters.SessionEvent{Kind: adapters.EventError, Detail: "stale exit"})
		dec, _ := onInboundA(ctx, adapters.InboundRequest{
			RequestID: "stale-req", Kind: "permission", ToolName: "bash",
			Payload: json.RawMessage(`{"toolName":"bash","command":"echo hi"}`),
		})
		if !dec.Cancel || dec.Allow {
			t.Fatalf("detached inbound request must cancel, got %+v", dec)
		}
		close(releaseCloseA)
		if err := <-hoDone; err != nil {
			t.Fatalf("HandoffSession: %v", err)
		}

		snap, _ := svc.GetSession(ctx, "s-det-ho")
		page, _ := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-det-ho"})
		var tbState string
		for _, it := range page.Items {
			if it.ItemID == "t-b" {
				tbState = it.LifecycleState
			}
		}
		if tbState != "running" || !snap.Busy {
			t.Fatalf("detached Agent A corrupted Agent B: t-b=%q busy=%v", tbState, snap.Busy)
		}
		if ps, _ := svc.ListPrompts(ctx, "s-det-ho"); len(ps) != 0 {
			t.Fatalf("detached inbound request created pending prompt: %+v", ps)
		}
	})

	t.Run("clear_concurrent_stream_zero_post_clear_ghosts", func(t *testing.T) {
		var onEvent func(adapters.SessionEvent)
		ready := make(chan struct{}, 1)
		var wireMu sync.Mutex
		var events []chatjournal.WireEvent

		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
				wireMu.Lock()
				events = append(events, ev)
				wireMu.Unlock()
			},
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &coldOpenAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						onEvent = cfg.OnEvent
						return &syncInterruptRevertSession{
							id: "live-clr-ghost",
							onSend: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-clr"})
								ready <- struct{}{}
								return nil
							},
						}, nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(svc.Close)

		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: "s-clr-ghost", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-clr-ghost", Text: "stream"}); err != nil {
			t.Fatalf("Send: %v", err)
		}
		<-ready

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 30; i++ {
				onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-clr", Delta: "tok "})
				onEvent(adapters.SessionEvent{
					Kind: adapters.EventToolEnd, TurnID: "t-clr", ItemID: "tool-x",
					ToolName: "shell", RawOutput: json.RawMessage(`{"output":"out"}`),
				})
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = svc.ClearSession(ctx, "s-clr-ghost")
		}()
		close(start)
		wg.Wait()
		time.Sleep(90 * time.Millisecond)

		wireMu.Lock()
		defer wireMu.Unlock()
		sawClear := false
		for _, ev := range events {
			for _, it := range ev.Items {
				if strings.HasPrefix(it.ItemID, "context-clear:") {
					sawClear = true
					continue
				}
				if sawClear {
					t.Fatalf("ghost wire item emitted after clear divider: %+v", it)
				}
			}
		}
		if !sawClear {
			t.Fatal("expected clear divider wire item")
		}
	})
}

func TestStopSessionFinalizesCapturedTurnWithoutCancellingSubsequentTurn(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	turn1Started := make(chan struct{})
	turn2Started := make(chan struct{})
	inInterrupt := make(chan struct{})
	releaseInterrupt := make(chan struct{})
	var sendCount atomic.Int32

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					return &syncInterruptRevertSession{
						id: "live-stop-race",
						onSend: func(_ context.Context, _ adapters.PromptRequest) error {
							if sendCount.Add(1) == 1 {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-1"})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-1", Delta: "old"})
								close(turn1Started)
								return nil
							}
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-2"})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-2", Delta: "new"})
							close(turn2Started)
							return nil
						},
						onInterrupt: func(_ context.Context) error {
							close(inInterrupt)
							<-releaseInterrupt
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-stop-turn", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-stop-turn", MessageID: "m-1", Text: "first"}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	<-turn1Started
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-stop-turn", MessageID: "m-2", Text: "second"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}

	stopDone := make(chan error, 1)
	go func() {
		stopDone <- svc.StopSession(ctx, "s-stop-turn")
	}()
	<-inInterrupt

	if _, err := svc.ResumeQueue(ctx, "s-stop-turn", ""); err != nil {
		t.Fatalf("ResumeQueue: %v", err)
	}
	<-turn2Started

	close(releaseInterrupt)
	if err := <-stopDone; err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-stop-turn"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	states := map[string]string{}
	for _, it := range page.Items {
		if it.Kind == chatjournal.ItemKindTurn {
			states[it.ItemID] = it.LifecycleState
		}
	}
	snap, err := svc.GetSession(ctx, "s-stop-turn")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if states["turn-1"] != "cancelled" || states["turn-2"] != "running" ||
		!snap.Busy || snap.ActiveTurnItemID != "turn-2" {
		t.Fatalf("unexpected stop race state: turns=%+v busy=%v active=%q",
			states, snap.Busy, snap.ActiveTurnItemID)
	}
}

func TestUpdateSessionOptionsPreservesConcurrentUpdatesAndRejectsCrossProviderRace(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	inSetModel := make(chan struct{})
	releaseSetModel := make(chan struct{})
	inSetPerm := make(chan struct{})
	releaseSetPerm := make(chan struct{})
	sent := make(chan struct{}, 2)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					return &syncInterruptRevertSession{
						id: "live-opt-race",
						onSend: func(_ context.Context, _ adapters.PromptRequest) error {
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-init"})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-init"})
							sent <- struct{}{}
							return nil
						},
						onSetModel: func(_ context.Context, model, _ string) error {
							if model == "opus" {
								close(inSetModel)
								<-releaseSetModel
							}
							return nil
						},
						onSetPerm: func(_ context.Context, mode adapters.PermissionMode) error {
							if mode == adapters.PermissionAsk {
								close(inSetPerm)
								<-releaseSetPerm
							}
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-opt-merge", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-opt-merge", Text: "boot"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-sent

	mOpus := "opus"
	fastOn := true
	updDone := make(chan error, 1)
	go func() {
		_, uerr := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
			SessionID: "s-opt-merge", Model: &mOpus,
		})
		updDone <- uerr
	}()
	<-inSetModel

	if snapFast, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-opt-merge", Fast: &fastOn,
	}); err != nil || !snapFast.Fast {
		t.Fatalf("UpdateSessionOptions(Fast=true): fast=%v err=%v", snapFast.Fast, err)
	}
	close(releaseSetModel)
	if err := <-updDone; err != nil {
		t.Fatalf("UpdateSessionOptions(Model=opus): %v", err)
	}
	finalSnap, err := svc.GetSession(ctx, "s-opt-merge")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if finalSnap.Model != "opus" || !finalSnap.Fast {
		t.Fatalf("lost concurrent Fast update: model=%q fast=%v", finalSnap.Model, finalSnap.Fast)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-opt-xprov", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-opt-xprov", PermissionMode: "full-access",
	}); err != nil {
		t.Fatalf("set full-access: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-opt-xprov", Text: "boot2"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	<-sent
	for i := 0; i < 100; i++ {
		if sn, _ := svc.GetSession(ctx, "s-opt-xprov"); !sn.Busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mO3 := "o3"
	upd2Done := make(chan error, 1)
	go func() {
		_, uerr := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
			SessionID: "s-opt-xprov", PermissionMode: "ask", Model: &mO3,
		})
		upd2Done <- uerr
	}()
	<-inSetPerm

	if _, err := svc.HandoffSession(ctx, HandoffRequest{
		SessionID: "s-opt-xprov", TargetAgent: "pi",
	}); err != nil {
		t.Fatalf("HandoffSession -> pi: %v", err)
	}
	close(releaseSetPerm)
	if err := <-upd2Done; err == nil {
		t.Fatal("expected UpdateSessionOptions to abort after provider handoff")
	}

	finalSnap2, err := svc.GetSession(ctx, "s-opt-xprov")
	if err != nil {
		t.Fatalf("GetSession 2: %v", err)
	}
	var rawPerm string
	if err := db.QueryRow(`SELECT permission_mode FROM chat_state WHERE session_id = 's-opt-xprov'`).Scan(&rawPerm); err != nil {
		t.Fatalf("query permission_mode: %v", err)
	}
	if finalSnap2.Session.ProviderKind != "pi" || rawPerm != "full-access" || finalSnap2.Model != "" {
		t.Fatalf("cross-provider clobber: provider=%q perm=%q model=%q",
			finalSnap2.Session.ProviderKind, rawPerm, finalSnap2.Model)
	}
}

func TestStopAndHandoffVsClearSessionNoLeakPastBoundary(t *testing.T) {
	ctx := context.Background()

	runCase := func(t *testing.T, useHandoff bool) {
		t.Helper()
		db := openChatTestDB(t)
		var wireMu sync.Mutex
		wireBySess := map[string][]chatjournal.WireEvent{}
		ready := make(chan struct{}, 1)

		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			EmitWireEvent: func(sessionID string, ev chatjournal.WireEvent) {
				wireMu.Lock()
				wireBySess[sessionID] = append(wireBySess[sessionID], ev)
				wireMu.Unlock()
			},
			AdapterFactory: func(provider string) (adapters.Adapter, error) {
				return &coldOpenAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						return &syncInterruptRevertSession{
							id: provider + "-race",
							onSend: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-pre"})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-pre", Delta: "partial text"})
								cfg.OnEvent(adapters.SessionEvent{
									Kind: adapters.EventToolStart, TurnID: "t-pre", ItemID: "tool-a1", ToolName: "bash",
								})
								select {
								case ready <- struct{}{}:
								default:
								}
								return nil
							},
						}, nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(svc.Close)

		ws := t.TempDir()
		for i := 0; i < 40; i++ {
			sid := fmt.Sprintf("s-clr-race-%v-%d", useHandoff, i)
			if _, err := svc.CreateSession(ctx, CreateSessionRequest{
				ID: sid, WorkspaceDir: ws, ProviderKind: "codex",
			}); err != nil {
				t.Fatalf("CreateSession(%s): %v", sid, err)
			}
			select {
			case <-ready:
			default:
			}
			if _, err := svc.Send(ctx, SendRequest{SessionID: sid, MessageID: fmt.Sprintf("m-%d", i), Text: "run"}); err != nil {
				t.Fatalf("Send(%s): %v", sid, err)
			}
			select {
			case <-ready:
			case <-time.After(10 * time.Second):
				t.Fatalf("iter %d: timed out waiting for turn start", i)
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			var clrRes ClearSessionResult
			var clrErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				if useHandoff {
					_, _ = svc.HandoffSession(ctx, HandoffRequest{SessionID: sid, TargetAgent: "claude"})
				} else {
					_ = svc.StopSession(ctx, sid)
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				clrRes, clrErr = svc.ClearSession(ctx, sid)
			}()
			close(start)
			wg.Wait()
			if clrErr != nil {
				t.Fatalf("iter %d: ClearSession: %v", i, clrErr)
			}

			page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: sid})
			if err != nil {
				t.Fatalf("iter %d: HistoryPage: %v", i, err)
			}
			for _, it := range page.Items {
				if it.Sequence > clrRes.ContextBoundary {
					if useHandoff && it.Kind == chatjournal.ItemKindStatus && strings.HasPrefix(it.ItemID, "harness-switch:") {
						continue
					}
					t.Fatalf("iter %d: pre-clear item leaked past boundary=%d: %+v", i, clrRes.ContextBoundary, it)
				}
			}

			wireMu.Lock()
			evs := slices.Clone(wireBySess[sid])
			wireMu.Unlock()
			sawClear := false
			for _, ev := range evs {
				for _, it := range ev.Items {
					if strings.HasPrefix(it.ItemID, "context-clear:") {
						sawClear = true
						continue
					}
					if sawClear {
						if useHandoff && it.Kind == chatjournal.ItemKindStatus && strings.HasPrefix(it.ItemID, "harness-switch:") {
							continue
						}
						t.Fatalf("iter %d: ghost wire emitted after context-clear: %+v", i, it)
					}
				}
			}
			if !sawClear {
				t.Fatalf("iter %d: missing context-clear wire", i)
			}
		}
	}

	t.Run("stop_vs_clear_race", func(t *testing.T) { runCase(t, false) })
	t.Run("handoff_vs_clear_race", func(t *testing.T) { runCase(t, true) })
}

func TestHandoffAndClearEmitDividerBeforeBlockingClose(t *testing.T) {
	ctx := context.Background()

	t.Run("handoff_divider_before_close", func(t *testing.T) {
		db := openChatTestDB(t)
		aDone := make(chan struct{})
		bStarted := make(chan struct{})
		inCloseA := make(chan struct{})
		releaseCloseA := make(chan struct{})
		var wireMu sync.Mutex
		var wireEvents []chatjournal.WireEvent

		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
				wireMu.Lock()
				wireEvents = append(wireEvents, ev)
				wireMu.Unlock()
			},
			AdapterFactory: func(provider string) (adapters.Adapter, error) {
				return &coldOpenAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						if provider == "codex" {
							return &syncInterruptRevertSession{
								id: "codex-a",
								onSend: func(_ context.Context, _ adapters.PromptRequest) error {
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-a"})
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-a"})
									close(aDone)
									return nil
								},
								onClose: func(_ context.Context) error {
									close(inCloseA)
									<-releaseCloseA
									return nil
								},
							}, nil
						}
						return &syncInterruptRevertSession{
							id: "claude-b",
							onSend: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-b"})
								close(bStarted)
								return nil
							},
						}, nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(func() {
			select {
			case <-releaseCloseA:
			default:
				close(releaseCloseA)
			}
			svc.Close()
		})

		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: "s-ho-div", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-ho-div", MessageID: "m-a", Text: "a"}); err != nil {
			t.Fatalf("Send A: %v", err)
		}
		<-aDone
		for i := 0; i < 100; i++ {
			if sn, _ := svc.GetSession(ctx, "s-ho-div"); !sn.Busy {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		hoDone := make(chan error, 1)
		go func() {
			_, herr := svc.HandoffSession(ctx, HandoffRequest{SessionID: "s-ho-div", TargetAgent: "claude"})
			hoDone <- herr
		}()
		<-inCloseA

		wireMu.Lock()
		sawDivBeforeClose := false
		for _, ev := range wireEvents {
			for _, it := range ev.Items {
				if it.Kind == chatjournal.ItemKindStatus && strings.Contains(it.Text, "Switched from") {
					sawDivBeforeClose = true
				}
			}
		}
		wireMu.Unlock()
		if !sawDivBeforeClose {
			t.Fatal("HandoffSession must emit switch divider before blocking on detachedLive.Close")
		}

		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-ho-div", MessageID: "m-b", Text: "b"}); err != nil {
			t.Fatalf("Send B: %v", err)
		}
		<-bStarted
		close(releaseCloseA)
		if err := <-hoDone; err != nil {
			t.Fatalf("HandoffSession: %v", err)
		}

		wireMu.Lock()
		defer wireMu.Unlock()
		sawTB := false
		for _, ev := range wireEvents {
			for _, it := range ev.Items {
				if it.ItemID == "t-b" {
					sawTB = true
				}
			}
			if sawTB && !ev.TurnRunning {
				t.Fatalf("TurnRunning=false emitted after Agent B started: %+v", ev)
			}
		}
		if !sawTB {
			t.Fatal("expected t-b turn wire event")
		}
	})

	t.Run("clear_divider_before_close", func(t *testing.T) {
		db := openChatTestDB(t)
		firstStarted := make(chan struct{})
		secondStarted := make(chan struct{})
		inCloseOld := make(chan struct{})
		releaseCloseOld := make(chan struct{})
		var opens atomic.Int32
		var wireMu sync.Mutex
		var wireEvents []chatjournal.WireEvent

		svc, err := NewService(ServiceOptions{
			DB:                 db,
			AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
			EnableLiveAdapters: true,
			EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
				wireMu.Lock()
				wireEvents = append(wireEvents, ev)
				wireMu.Unlock()
			},
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &coldOpenAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						if opens.Add(1) == 1 {
							return &syncInterruptRevertSession{
								id: "old-clr",
								onSend: func(_ context.Context, _ adapters.PromptRequest) error {
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-old"})
									close(firstStarted)
									return nil
								},
								onClose: func(_ context.Context) error {
									close(inCloseOld)
									<-releaseCloseOld
									return nil
								},
							}, nil
						}
						return &syncInterruptRevertSession{
							id: "new-clr",
							onSend: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-new"})
								close(secondStarted)
								return nil
							},
						}, nil
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		t.Cleanup(func() {
			select {
			case <-releaseCloseOld:
			default:
				close(releaseCloseOld)
			}
			svc.Close()
		})

		if _, err := svc.CreateSession(ctx, CreateSessionRequest{
			ID: "s-clr-div", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-clr-div", MessageID: "m-old", Text: "old"}); err != nil {
			t.Fatalf("Send old: %v", err)
		}
		<-firstStarted

		clrDone := make(chan error, 1)
		go func() {
			_, cerr := svc.ClearSession(ctx, "s-clr-div")
			clrDone <- cerr
		}()
		<-inCloseOld

		wireMu.Lock()
		sawClrBeforeClose := false
		for _, ev := range wireEvents {
			for _, it := range ev.Items {
				if strings.HasPrefix(it.ItemID, "context-clear:") {
					sawClrBeforeClose = true
				}
			}
		}
		wireMu.Unlock()
		if !sawClrBeforeClose {
			t.Fatal("ClearSession must emit context-clear divider before blocking on detachedLive.Close")
		}

		if _, err := svc.Send(ctx, SendRequest{SessionID: "s-clr-div", MessageID: "m-new", Text: "new"}); err != nil {
			t.Fatalf("Send new: %v", err)
		}
		<-secondStarted
		close(releaseCloseOld)
		if err := <-clrDone; err != nil {
			t.Fatalf("ClearSession: %v", err)
		}

		wireMu.Lock()
		defer wireMu.Unlock()
		sawNew := false
		for _, ev := range wireEvents {
			for _, it := range ev.Items {
				if it.ItemID == "t-new" {
					sawNew = true
				}
			}
			if sawNew && !ev.TurnRunning {
				t.Fatalf("TurnRunning=false emitted after post-clear turn started: %+v", ev)
			}
		}
		if !sawNew {
			t.Fatal("expected t-new turn wire event")
		}
	})
}

func TestSendAndDrainRespectInMemoryTurnRunningBeforeTurnStarted(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var onEvent func(adapters.SessionEvent)
	var sendCalls atomic.Int32
	sent1 := make(chan struct{}, 1)
	sent2 := make(chan struct{}, 1)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					onEvent = cfg.OnEvent
					return &syncInterruptRevertSession{
						id: "async-turn-start",
						onSend: func(_ context.Context, _ adapters.PromptRequest) error {
							n := sendCalls.Add(1)
							if n == 1 {
								sent1 <- struct{}{}
							} else if n == 2 {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-2"})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-2"})
								sent2 <- struct{}{}
							}
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-mem-busy", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	res1, err := svc.Send(ctx, SendRequest{SessionID: "s-mem-busy", MessageID: "m-1", Text: "first"})
	if err != nil || res1.Admission.Outcome != delivery.AdmissionImmediate {
		t.Fatalf("Send 1 = (%+v, %v), want immediate", res1, err)
	}
	<-sent1

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var dispState string
		_ = db.QueryRowContext(ctx, `SELECT dispatch_state FROM chat_submissions WHERE message_id = 'm-1'`).Scan(&dispState)
		if dispState == "accepted" && !svc.hasActiveDispatch("s-mem-busy") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, err := svc.GetSession(ctx, "s-mem-busy")
	if err != nil || !snap.Busy || snap.State.ActiveTurnItemID != "" {
		t.Fatalf("expected in-memory busy before EventTurnStarted: busy=%v activeDB=%q err=%v",
			snap.Busy, snap.State.ActiveTurnItemID, err)
	}

	res2, err := svc.Send(ctx, SendRequest{SessionID: "s-mem-busy", MessageID: "m-2", Text: "second"})
	if err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	if res2.Admission.Outcome != delivery.AdmissionQueued {
		t.Fatalf("Send 2 outcome = %q, want queued while Turn 1 is active in memory", res2.Admission.Outcome)
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("sendCalls = %d, want 1 before Turn 1 completes", sendCalls.Load())
	}

	svc.tryDrainNextQueued(ctx, "s-mem-busy", "epoch-1")
	time.Sleep(30 * time.Millisecond)
	if sendCalls.Load() != 1 {
		t.Fatalf("tryDrainNextQueued prematurely drained while Turn 1 active in memory: sendCalls=%d", sendCalls.Load())
	}

	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
	select {
	case <-sent2:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued m-2 to drain after Turn 1 completed")
	}
	if sendCalls.Load() != 2 {
		t.Fatalf("sendCalls = %d, want 2 after Turn 1 completed", sendCalls.Load())
	}
}

func TestSteerFailureAfterTurnCompletedDrainsQueuedCard(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	turn1Started := make(chan struct{})
	queuedDone := make(chan struct{}, 1)
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
					if req.Steer {
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-1", StopReason: "completed"})
						return errors.New("codex: activeTurnNotSteerable")
					}
					if req.Text == "turn-1" {
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-1"})
						close(turn1Started)
						return nil
					}
					if req.Text == "queued-followup" {
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-2"})
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-2"})
						queuedDone <- struct{}{}
					}
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-steer-drain", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-steer-drain", Text: "turn-1"}); err != nil {
		t.Fatalf("Send turn-1: %v", err)
	}
	<-turn1Started
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := svc.GetSession(ctx, "s-steer-drain")
		if snap.State.ActiveTurnItemID == "t-1" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	resQ, err := svc.Send(ctx, SendRequest{SessionID: "s-steer-drain", Text: "queued-followup"})
	if err != nil || resQ.Admission.Outcome != delivery.AdmissionQueued {
		t.Fatalf("Send queued-followup = (%+v, %v), want queued", resQ, err)
	}
	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-steer-drain", Text: "steer-msg", Mode: delivery.ModeSteer,
	}); err != nil {
		t.Fatalf("Send steer: %v", err)
	}
	select {
	case <-queuedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("queued card remained stranded after failed mid-turn steer")
	}
	q, err := svc.ListQueue(ctx, "s-steer-drain", "")
	if err != nil || len(q.Cards) != 0 {
		t.Fatalf("ListQueue = (%d cards, %v), want 0", len(q.Cards), err)
	}
}

func TestSendAllQueueBlockedWhileTurnRunningInMemory(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	turn1Sent := make(chan struct{})
	var sendCalls atomic.Int32
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, _ adapters.SessionConfig, _ adapters.PromptRequest) error {
					if sendCalls.Add(1) == 1 {
						close(turn1Sent)
					}
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-sendall-busy", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-sendall-busy", Text: "turn-1"}); err != nil {
		t.Fatalf("Send turn-1: %v", err)
	}
	<-turn1Sent
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svc.isTurnRunning("s-sendall-busy") && !svc.hasActiveDispatch("s-sendall-busy") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	resQ, err := svc.Send(ctx, SendRequest{SessionID: "s-sendall-busy", Text: "queued-card"})
	if err != nil || resQ.Admission.Outcome != delivery.AdmissionQueued {
		t.Fatalf("Send queued-card = (%+v, %v), want queued", resQ, err)
	}
	q, err := svc.ListQueue(ctx, "s-sendall-busy", "")
	if err != nil {
		t.Fatalf("ListQueue: %v", err)
	}
	if _, err := svc.SendAllQueue(ctx, SendAllQueueRequest{
		SessionID:        "s-sendall-busy",
		ExpectedRevision: q.QueueRevision,
	}); !errors.Is(err, delivery.ErrSendAllUnavailable) {
		t.Fatalf("SendAllQueue err = %v, want ErrSendAllUnavailable", err)
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("sendCalls = %d, want 1", sendCalls.Load())
	}
}

func TestNewProviderTurnResetsToolStateWithoutCrossTurnLeak(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var onEvent func(adapters.SessionEvent)
	ready := make(chan struct{})
	var mu sync.Mutex
	var wireItems []chatjournal.WireItem
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			mu.Lock()
			wireItems = append(wireItems, ev.Items...)
			mu.Unlock()
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
					onEvent = cfg.OnEvent
					close(ready)
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-turn-reset", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-turn-reset", Text: "go"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-ready

	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-1"})
	onEvent(adapters.SessionEvent{Kind: adapters.EventToolStart, ItemID: "tool-1", ToolName: "bash", Delta: "[T1:a1]\n"})
	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-2"})
	onEvent(adapters.SessionEvent{Kind: adapters.EventToolStart, ItemID: "tool-1", ToolName: "bash", Delta: "[T2:b2]\n"})
	onEvent(adapters.SessionEvent{Kind: adapters.EventToolEnd, ItemID: "tool-1", ToolName: "bash"})
	svc.FlushStream("s-turn-reset")

	mu.Lock()
	items := slices.Clone(wireItems)
	mu.Unlock()
	for _, it := range items {
		if it.TurnItemID == "turn-2" && it.Kind == chatjournal.ItemKindToolCall && strings.Contains(it.OutputHead, "[T1:") {
			t.Fatalf("turn-2 tool leaked turn-1 output: %+v", it)
		}
	}
}

func TestTurnCompletedResetSynchronizedWithDispatchDrain(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var onEvent func(adapters.SessionEvent)
	ready := make(chan struct{}, 1)
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
					onEvent = cfg.OnEvent
					select {
					case ready <- struct{}{}:
					default:
					}
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-turn-comp-race", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-turn-comp-race", Text: "go"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-ready

	turn := svc.currentLiveTurn("s-turn-comp-race")
	if turn == nil {
		t.Fatal("expected active liveTurnState")
	}
	for i := 0; i < 20; i++ {
		tid1 := fmt.Sprintf("turn-a-%d", i)
		tid2 := fmt.Sprintf("turn-b-%d", i)
		onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: tid1})

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: tid1})
			onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: tid2})
		}()
		go func() {
			defer wg.Done()
			svc.finishDispatchAndDrain("s-turn-comp-race", 0, turn.dispatchGen, turn, ctx, turn.epoch)
		}()
		wg.Wait()

		svc.liveMu.Lock()
		completed := turn.completed
		svc.liveMu.Unlock()
		if completed {
			t.Fatalf("iter %d: turn.completed = true while %s is running", i, tid2)
		}
		onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: tid2})
	}
}

type fakeWSLAdapter struct {
	mu           sync.Mutex
	openedCfgs   []adapters.SessionConfig
	probedScopes []catalog.Scope
	openedCh     chan adapters.SessionConfig
}

func (a *fakeWSLAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "fake-wsl", Provider: "codex"}
}

func (a *fakeWSLAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.openedCfgs = append(a.openedCfgs, cfg)
	a.mu.Unlock()
	if a.openedCh != nil {
		a.openedCh <- cfg
	}
	return &fakeWSLLiveSession{id: "prov-" + cfg.WSLDistro, onEvent: cfg.OnEvent}, nil
}

func (a *fakeWSLAdapter) ProbeModels(_ context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	a.mu.Lock()
	a.probedScopes = append(a.probedScopes, scope)
	a.mu.Unlock()
	modelID := "local-model"
	if scope.WSLDistro != "" {
		modelID = "wsl-" + scope.WSLDistro + "-model"
	}
	return catalog.ProbeResult{
		Models:       []catalog.ModelInfo{{ID: modelID}},
		DefaultModel: modelID,
	}, nil
}

type fakeWSLLiveSession struct {
	id      string
	onEvent func(adapters.SessionEvent)
}

func (s *fakeWSLLiveSession) SessionID() string { return s.id }

func (s *fakeWSLLiveSession) Send(_ context.Context, _ adapters.PromptRequest) error {
	if s.onEvent != nil {
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, SessionID: s.id})
	}
	return nil
}

func (s *fakeWSLLiveSession) Interrupt(context.Context) error { return nil }

func (s *fakeWSLLiveSession) SetModel(context.Context, string, string) error { return nil }

func (s *fakeWSLLiveSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}

func (s *fakeWSLLiveSession) Close(context.Context) error { return nil }

func openChatTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	return db
}

func TestSessionWorkspaceEnvBindingAndWSLPassthrough(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	nowRaw := "2026-12-19T12:00:00.000000000Z"
	for _, stmt := range []string{
		`INSERT INTO runtime_environments (id, kind, label, wsl_distro, created_at, updated_at)
		 VALUES ('wsl:Fedora', 'wsl', 'Fedora', 'Fedora', '` + nowRaw + `', '` + nowRaw + `')`,
		`INSERT INTO projects (id, display_name, kind, created_at, updated_at)
		 VALUES ('proj-1', 'Demo', 'git', '` + nowRaw + `', '` + nowRaw + `')`,
		`INSERT INTO project_host_setups (id, project_id, env_id, root_path, created_at, updated_at)
		 VALUES ('setup-1', 'proj-1', 'wsl:Fedora', '/home/dev/demo', '` + nowRaw + `', '` + nowRaw + `')`,
		`INSERT INTO workspaces (id, project_id, host_setup_id, env_id, path, last_activity_at, created_at)
		 VALUES ('ws-fedora', 'proj-1', 'setup-1', 'wsl:Fedora', '/home/dev/demo', '` + nowRaw + `', '` + nowRaw + `')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed workspace fixture: %v", err)
		}
	}

	fake := &fakeWSLAdapter{openedCh: make(chan adapters.SessionConfig, 4)}
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return fake, nil },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	wslSnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-wsl-env",
		WorkspaceID:  "ws-ubuntu",
		EnvID:        "wsl:Ubuntu-24.04",
		WorkspaceDir: "/home/dev/repo",
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(env_id): %v", err)
	}
	if wslSnap.Session.WorkspaceID != "ws-ubuntu" || wslSnap.Session.EnvID != "wsl:Ubuntu-24.04" {
		t.Fatalf("persisted WSL session binding = %+v", wslSnap.Session)
	}

	distroOnlySnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-wsl-distro",
		WSLDistro:    "Debian",
		WorkspaceDir: "/home/dev/debian",
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(wsl_distro): %v", err)
	}
	if distroOnlySnap.Session.EnvID != "wsl:Debian" {
		t.Fatalf("expected env_id derived from wsl_distro, got %q", distroOnlySnap.Session.EnvID)
	}

	wsLookupSnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-ws-lookup",
		WorkspaceID:  "ws-fedora",
		WorkspaceDir: "/home/dev/demo",
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(workspace_id lookup): %v", err)
	}
	if wsLookupSnap.Session.EnvID != "wsl:Fedora" {
		t.Fatalf("expected env_id resolved from workspaces table, got %q", wsLookupSnap.Session.EnvID)
	}

	localSnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-local",
		WorkspaceDir: `D:\dev\NeoWarp`,
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(local): %v", err)
	}
	if localSnap.Session.EnvID != "local" || localSnap.Session.WorkspaceID != "" {
		t.Fatalf("local session defaults = %+v", localSnap.Session)
	}

	listed, err := svc.ListSessions(ctx, ListSessionsRequest{})
	if err != nil || len(listed) != 4 {
		t.Fatalf("ListSessions = (%d, %v)", len(listed), err)
	}
	byID := make(map[string]string, len(listed))
	for _, s := range listed {
		byID[s.ID] = s.WorkspaceID + "|" + s.EnvID
	}
	if byID["s-wsl-env"] != "ws-ubuntu|wsl:Ubuntu-24.04" ||
		byID["s-wsl-distro"] != "|wsl:Debian" ||
		byID["s-ws-lookup"] != "ws-fedora|wsl:Fedora" ||
		byID["s-local"] != "|local" {
		t.Fatalf("ListSessions workspace/env mismatch: %+v", byID)
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-wsl-env", Text: "hello"}); err != nil {
		t.Fatalf("Send WSL: %v", err)
	}
	select {
	case cfg := <-fake.openedCh:
		if cfg.WSLDistro != "Ubuntu-24.04" || cfg.CWD != "/home/dev/repo" {
			t.Fatalf("live Open SessionConfig = %+v, want WSLDistro=Ubuntu-24.04 CWD=/home/dev/repo", cfg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WSL live adapter Open")
	}

	localModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex"})
	if err != nil || localModels.ScopeKey != "codex" || localModels.Models[0].ID != "local-model" {
		t.Fatalf("ListModels local = (%+v, %v)", localModels, err)
	}
	ubuntuModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", EnvID: "wsl:Ubuntu-24.04"})
	if err != nil || ubuntuModels.ScopeKey != "wsl:Ubuntu-24.04::codex" || ubuntuModels.Models[0].ID != "wsl-Ubuntu-24.04-model" {
		t.Fatalf("ListModels ubuntu = (%+v, %v)", ubuntuModels, err)
	}
	debianModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", WSLDistro: "Debian"})
	if err != nil || debianModels.ScopeKey != "wsl:Debian::codex" || debianModels.Models[0].ID != "wsl-Debian-model" {
		t.Fatalf("ListModels debian = (%+v, %v)", debianModels, err)
	}
	fedoraModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", WorkspaceID: "ws-fedora"})
	if err != nil || fedoraModels.ScopeKey != "wsl:Fedora::codex" || fedoraModels.Models[0].ID != "wsl-Fedora-model" {
		t.Fatalf("ListModels fedora via workspace_id = (%+v, %v)", fedoraModels, err)
	}
	sessFallbackModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", SessionID: "s-wsl-env"})
	if err != nil || sessFallbackModels.ScopeKey != "wsl:Ubuntu-24.04::codex" || sessFallbackModels.Models[0].ID != "wsl-Ubuntu-24.04-model" {
		t.Fatalf("ListModels session_id env fallback = (%+v, %v)", sessFallbackModels, err)
	}
	sessWSFallback, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", SessionID: "s-ws-lookup"})
	if err != nil || sessWSFallback.ScopeKey != "wsl:Fedora::codex" || sessWSFallback.Models[0].ID != "wsl-Fedora-model" {
		t.Fatalf("ListModels session_id workspace fallback = (%+v, %v)", sessWSFallback, err)
	}
}

func TestInitialPermissionNoAskDowngradeAndForceRefreshModels(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	if CanonicalProvider("agy") != "antigravity" || CanonicalProvider("antigravity") != "antigravity" {
		t.Fatalf("CanonicalProvider agy/antigravity mismatch: %q / %q", CanonicalProvider("agy"), CanonicalProvider("antigravity"))
	}

	var probeCalls atomic.Int32
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		CatalogProbe: catalog.ProbeFunc(func(_ context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
			n := probeCalls.Add(1)
			return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: fmt.Sprintf("%s-v%d", scope.WSLDistro, n)}}}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	snapFull, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:             "s-full",
		WorkspaceDir:   t.TempDir(),
		ProviderKind:   "codex",
		PermissionMode: delivery.PermissionFullAccess,
	})
	if err != nil || snapFull.State.PermissionMode != string(delivery.PermissionFullAccess) {
		t.Fatalf("CreateSession(full-access) = (%+v, %v)", snapFull, err)
	}
	sendRes, err := svc.Send(ctx, SendRequest{
		SessionID:           "s-full",
		Text:                "first turn",
		RequestedPermission: delivery.PermissionFullAccess,
	})
	if err != nil || sendRes.Admission.EffectiveMode != delivery.PermissionFullAccess {
		t.Fatalf("first send downgraded full-access permission: (%+v, %v)", sendRes, err)
	}

	snapPi, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:             "s-pi-init",
		WorkspaceDir:   t.TempDir(),
		ProviderKind:   "pi",
		PermissionMode: delivery.PermissionAsk,
	})
	if err != nil || snapPi.State.PermissionMode != string(delivery.PermissionFullAccess) {
		t.Fatalf("CreateSession(pi) must persist full-access, got (%+v, %v)", snapPi, err)
	}
	hoRes, err := svc.HandoffSession(ctx, HandoffRequest{
		SessionID:           "s-pi-init",
		TargetAgent:         "codex",
		RequestedPermission: delivery.PermissionFullAccess,
	})
	if err != nil || hoRes.TargetAgent != "codex" || hoRes.EffectiveMode != delivery.PermissionFullAccess {
		t.Fatalf("HandoffSession pi->codex = (%+v, %v)", hoRes, err)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-wsl-models",
		EnvID:        "wsl:Ubuntu-24.04",
		WorkspaceDir: "/home/dev/repo",
		ProviderKind: "pi",
	}); err != nil {
		t.Fatalf("CreateSession(s-wsl-models): %v", err)
	}
	m1, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "pi", SessionID: "s-wsl-models"})
	if err != nil || m1.ScopeKey != "wsl:Ubuntu-24.04::pi" || m1.Models[0].ID != "Ubuntu-24.04-v1" || probeCalls.Load() != 1 {
		t.Fatalf("ListModels initial = (%+v, %v) calls=%d", m1, err, probeCalls.Load())
	}
	m2, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "pi", SessionID: "s-wsl-models", ForceRefresh: true})
	if err != nil || m2.Models[0].ID != "Ubuntu-24.04-v2" || m2.InputStamp != "" || probeCalls.Load() != 2 {
		t.Fatalf("ListModels ForceRefresh = (%+v, %v) calls=%d", m2, err, probeCalls.Load())
	}
	m3, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "pi", SessionID: "s-wsl-models"})
	if err != nil || m3.Models[0].ID != "Ubuntu-24.04-v2" || probeCalls.Load() != 2 {
		t.Fatalf("ListModels after ForceRefresh must hit cache: (%+v, %v) calls=%d", m3, err, probeCalls.Load())
	}
}

func TestSubscribeWireWithSnapshotMidTurnAndActiveWorkStats(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	var onEvent func(adapters.SessionEvent)
	var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
	turnReady := make(chan struct{}, 1)

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &coldOpenAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					onEvent = cfg.OnEvent
					onInbound = cfg.OnInboundRequest
					return &syncInterruptRevertSession{
						id: "snap-sess",
						onSend: func(_ context.Context, _ adapters.PromptRequest) error {
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-snap-1"})
							select {
							case turnReady <- struct{}{}:
							default:
							}
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-snap", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-snap", MessageID: "m-snap-1", Text: "work"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-turnReady

	onEvent(adapters.SessionEvent{
		Kind:     adapters.EventCommands,
		Commands: []adapters.SlashCommand{{Name: "compact", Description: "Compact context"}},
	})
	onEvent(adapters.SessionEvent{
		Kind: adapters.EventPlan,
		Plan: []adapters.PlanStep{{Content: "Inspect state", Status: "in_progress"}},
	})
	onEvent(adapters.SessionEvent{
		Kind:  adapters.EventUsage,
		Usage: &adapters.TokenUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150, ContextWindow: 1000},
	})
	onEvent(adapters.SessionEvent{
		Kind:     adapters.EventToolStart,
		TurnID:   "turn-snap-1",
		ItemID:   "tool-sub-1",
		ToolName: "subagent",
		Delta:    "booting worker\n",
	})
	onEvent(adapters.SessionEvent{
		Kind:              adapters.EventToolStart,
		TurnID:            "turn-snap-1",
		ItemID:            "tool-child-1",
		ToolName:          "shell",
		ProducerAgentID:   "sub-worker-1",
		ProducerParentRef: "tool-sub-1",
		Delta:             "running child cmd\n",
	})
	onEvent(adapters.SessionEvent{
		Kind:              adapters.EventTextDelta,
		TurnID:            "turn-snap-1",
		ItemID:            "sub-asst-1",
		ProducerAgentID:   "sub-worker-1",
		ProducerParentRef: "tool-sub-1",
		Delta:             "subagent partial ",
	})
	onEvent(adapters.SessionEvent{
		Kind:   adapters.EventTextDelta,
		TurnID: "turn-snap-1",
		Delta:  "Hello ",
	})
	onEvent(adapters.SessionEvent{
		Kind: adapters.EventCompactionStart,
	})

	promptDone := make(chan struct{})
	go func() {
		defer close(promptDone)
		_, _ = onInbound(ctx, adapters.InboundRequest{
			RequestID: "req-snap-1",
			Kind:      "permission",
			ToolName:  "bash",
			Payload:   json.RawMessage(`{"toolName":"bash","command":"ls"}`),
		})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ps, _ := svc.ListPrompts(ctx, "s-snap"); len(ps) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	turns, subs, prompts := svc.ActiveWorkStats()
	if turns != 1 || subs != 1 || prompts != 1 {
		t.Fatalf("ActiveWorkStats mid-turn = (turns=%d, subs=%d, prompts=%d), want (1, 1, 1)", turns, subs, prompts)
	}
	sessSnap, err := svc.GetSession(ctx, "s-snap")
	if err != nil || !sessSnap.Busy || !sessSnap.Compacting || sessSnap.CompactingStartedAt == "" {
		t.Fatalf("GetSession mid-turn = (busy=%v, compacting=%v, started=%q, err=%v), want active with start time",
			sessSnap.Busy, sessSnap.Compacting, sessSnap.CompactingStartedAt, err)
	}
	origCompStart := sessSnap.CompactingStartedAt
	time.Sleep(15 * time.Millisecond)
	onEvent(adapters.SessionEvent{Kind: adapters.EventCompactionStart})
	if dupSnap, derr := svc.GetSession(ctx, "s-snap"); derr != nil || dupSnap.CompactingStartedAt != origCompStart {
		t.Fatalf("duplicate EventCompactionStart reset start time: got=%q want=%q err=%v",
			dupSnap.CompactingStartedAt, origCompStart, derr)
	}

	var evMu sync.Mutex
	var received []chatjournal.WireEvent
	unsub, liveSnap := svc.SubscribeWireWithSnapshot("s-snap", "v2-sub", func(ev chatjournal.WireEvent) {
		evMu.Lock()
		received = append(received, ev)
		evMu.Unlock()
	})
	defer unsub()

	if liveSnap == nil {
		t.Fatal("SubscribeWireWithSnapshot returned nil snapshot during active turn")
	}
	if liveSnap.Type != chatjournal.WireEventSnapshot || !liveSnap.TurnRunning {
		t.Fatalf("unexpected snapshot header: %+v", liveSnap)
	}
	if liveSnap.Compacting == nil || !*liveSnap.Compacting || liveSnap.CompactingStartedAt != origCompStart {
		t.Fatalf("snapshot compacting mismatch: flag=%v started=%q want=%q",
			liveSnap.Compacting, liveSnap.CompactingStartedAt, origCompStart)
	}
	if liveSnap.ContextUsageJSON == "" || liveSnap.PlanJSON == "" || liveSnap.CommandsJSON == "" {
		t.Fatalf("snapshot missing metadata: usage=%q plan=%q cmds=%q",
			liveSnap.ContextUsageJSON, liveSnap.PlanJSON, liveSnap.CommandsJSON)
	}

	var mainAsstID string
	sawSubTool := false
	sawChildTool := false
	sawSubText := false
	for _, it := range liveSnap.Items {
		switch {
		case it.ItemID == "tool-sub-1" && it.Kind == chatjournal.ItemKindToolCall && it.OutputHead == "booting worker\n":
			sawSubTool = true
		case it.ItemID == "tool-child-1" && it.ProducerAgentID == "sub-worker-1" &&
			it.ProducerParentRef == "tool-sub-1" && it.OutputHead == "running child cmd\n":
			sawChildTool = true
		case it.ItemID == "sub-asst-1" && it.ProducerAgentID == "sub-worker-1" && it.Text == "subagent partial ":
			sawSubText = true
		case it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" && it.ProducerAgentID == "" && it.Text == "Hello ":
			mainAsstID = it.ItemID
		}
	}
	if !sawSubTool || !sawChildTool || !sawSubText || mainAsstID == "" {
		t.Fatalf("snapshot missing live items: subTool=%v childTool=%v subText=%v mainAsst=%q items=%+v",
			sawSubTool, sawChildTool, sawSubText, mainAsstID, liveSnap.Items)
	}

	onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-snap-1", Delta: "world!"})
	onEvent(adapters.SessionEvent{
		Kind: adapters.EventToolUpdate, TurnID: "turn-snap-1", ItemID: "tool-sub-1",
		ToolName: "subagent", Delta: "step 2\n",
	})
	svc.FlushStream("s-snap")
	onEvent(adapters.SessionEvent{Kind: adapters.EventCompaction, Detail: "Compacted"})
	onEvent(adapters.SessionEvent{
		Kind: adapters.EventToolEnd, TurnID: "turn-snap-1", ItemID: "tool-child-1",
		ToolName: "shell", ProducerAgentID: "sub-worker-1", ProducerParentRef: "tool-sub-1",
	})
	onEvent(adapters.SessionEvent{
		Kind: adapters.EventToolEnd, TurnID: "turn-snap-1", ItemID: "tool-sub-1",
		ToolName: "subagent",
	})
	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-snap-1"})

	ps, _ := svc.ListPrompts(ctx, "s-snap")
	if len(ps) == 1 {
		if _, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
			SessionID: "s-snap", PromptID: ps[0].PromptID, Decision: "allow", Scope: PromptScopeOnce,
		}); err != nil {
			t.Fatalf("ResolvePrompt: %v", err)
		}
	}
	<-promptDone

	evMu.Lock()
	frames := append([]chatjournal.WireEvent(nil), received...)
	evMu.Unlock()
	if len(frames) < 2 || frames[0].Type != chatjournal.WireEventSnapshot {
		t.Fatalf("expected snapshot as first frame followed by batches, got %d frames: %+v", len(frames), frames)
	}

	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true})
	var finalMainText string
	var finalSubOut string
	sawTextAppend := false
	sawCompactingCleared := false
	for i, fr := range frames {
		for _, it := range fr.Items {
			if it.ItemID == mainAsstID && it.TextAppend != nil {
				sawTextAppend = true
			}
		}
		decoded, derr := dec.Decode(fr)
		if derr != nil {
			t.Fatalf("frame %d Decode failed (%v): %+v", i, derr, fr)
		}
		if decoded.Compacting != nil && !*decoded.Compacting {
			sawCompactingCleared = true
		}
		for _, it := range decoded.Items {
			if it.ItemID == mainAsstID {
				finalMainText = it.Text
			}
			if it.ItemID == "tool-sub-1" {
				finalSubOut = it.OutputHead
			}
		}
	}
	if !sawTextAppend {
		t.Fatal("expected incremental TextAppend delta after seeded snapshot")
	}
	if finalMainText != "Hello world!" {
		t.Fatalf("reconstructed assistant text = %q, want %q", finalMainText, "Hello world!")
	}
	if finalSubOut != "booting worker\nstep 2\n" {
		t.Fatalf("reconstructed tool output = %q, want %q", finalSubOut, "booting worker\nstep 2\n")
	}
	if !sawCompactingCleared {
		t.Fatal("expected compacting=false wire event after compaction completion")
	}

	turns, subs, prompts = svc.ActiveWorkStats()
	if turns != 0 || subs != 0 || prompts != 0 {
		t.Fatalf("ActiveWorkStats after completion = (%d, %d, %d), want (0, 0, 0)", turns, subs, prompts)
	}
	if afterSnap, aerr := svc.GetSession(ctx, "s-snap"); aerr != nil || afterSnap.Compacting || afterSnap.CompactingStartedAt != "" {
		t.Fatalf("compacting state must clear after completion: compacting=%v started=%q err=%v",
			afterSnap.Compacting, afterSnap.CompactingStartedAt, aerr)
	}
}

func TestListCommandsAntigravityCanonicalScopeAndNoColdProbe(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	var factoryCalls atomic.Int32
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: t.TempDir(),
		AdapterFactory: func(_ string) (adapters.Adapter, error) {
			factoryCalls.Add(1)
			return &coldOpenAdapter{}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	ws := t.TempDir()
	res, err := svc.ListCommands(ctx, ListCommandsRequest{ProviderKind: "agy", WorkspaceDir: ws})
	if err != nil || len(res.Commands) != 0 || factoryCalls.Load() != 0 {
		t.Fatalf("cold agy ListCommands must not spawn adapter: res=%+v err=%v calls=%d",
			res, err, factoryCalls.Load())
	}

	scopeKey := commandScopeCacheKey("antigravity", "", ws, "")
	svc.storeSessionAndScopeCommands("", scopeKey, []adapters.SlashCommand{{Name: "review"}}, true)
	cached, err := svc.ListCommands(ctx, ListCommandsRequest{ProviderKind: "agy", WorkspaceDir: ws})
	if err != nil || !cached.Cached || !cached.FromAgent || len(cached.Commands) != 1 || cached.Commands[0].Name != "review" {
		t.Fatalf("agy alias must hit antigravity cached commands: res=%+v err=%v", cached, err)
	}

	sentCh := make(chan struct{}, 1)
	openCmdsAdapter := &openCommandsScriptAdapter{
		cmds: []adapters.SlashCommand{
			{Name: "swarm", Description: "Run a swarm", Source: "skill"},
			{Name: "goal", Description: "Run until goal finished", Source: "command"},
		},
		sentCh: sentCh,
	}
	svcLive, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     t.TempDir(),
		EnableLiveAdapters: true,
		AdapterFactory: func(_ string) (adapters.Adapter, error) {
			return openCmdsAdapter, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService(live): %v", err)
	}
	t.Cleanup(svcLive.Close)

	if _, err := svcLive.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-agy-cmds",
		WorkspaceDir: ws,
		ProviderKind: "agy",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svcLive.Send(ctx, SendRequest{
		SessionID: "s-agy-cmds",
		MessageID: "m-agy-cmds",
		Text:      "hi",
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-sentCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for agy live send")
	}
	liveGot, err := svcLive.ListCommands(ctx, ListCommandsRequest{SessionID: "s-agy-cmds"})
	if err != nil || len(liveGot.Commands) != 2 || liveGot.Commands[0].Name != "swarm" {
		t.Fatalf("live agy ListCommands after Open = (%+v, %v), want swarm+goal", liveGot, err)
	}
	svcLive.Close()

	var coldCalls atomic.Int32
	svcRestart, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: t.TempDir(),
		AdapterFactory: func(_ string) (adapters.Adapter, error) {
			coldCalls.Add(1)
			return &coldOpenAdapter{}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService(restart): %v", err)
	}
	t.Cleanup(svcRestart.Close)

	reloaded, err := svcRestart.ListCommands(ctx, ListCommandsRequest{
		SessionID:    "s-agy-cmds",
		ProviderKind: "agy",
		WorkspaceDir: ws,
	})
	if err != nil || !reloaded.FromAgent || !reloaded.Cached || len(reloaded.Commands) != 2 ||
		reloaded.Commands[0].Name != "swarm" || coldCalls.Load() != 0 {
		t.Fatalf("persisted agy commands must survive restart without cold probe: res=%+v err=%v calls=%d",
			reloaded, err, coldCalls.Load())
	}

	otherWS := t.TempDir()
	fallback, err := svcRestart.ListCommands(ctx, ListCommandsRequest{
		ProviderKind: "agy",
		WorkspaceDir: otherWS,
	})
	if err != nil || !fallback.FromAgent || len(fallback.Commands) != 2 ||
		fallback.Commands[0].Name != "swarm" || coldCalls.Load() != 0 {
		t.Fatalf("persisted agy commands must fallback across workspaces without cold probe: res=%+v err=%v calls=%d",
			fallback, err, coldCalls.Load())
	}

	if _, err := svcRestart.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-no-compact-cursor",
		WorkspaceDir: ws,
		ProviderKind: "cursor",
	}); err != nil {
		t.Fatalf("CreateSession(cursor): %v", err)
	}
	noCmp, err := svcRestart.CompactSession(ctx, CompactSessionRequest{SessionID: "s-no-compact-cursor"})
	if err != nil || noCmp.Supported || noCmp.FallbackPrompt {
		t.Fatalf("cursor (Compaction=false) must report Supported=false without FallbackPrompt: res=%+v err=%v", noCmp, err)
	}

	svcRestart.liveMu.Lock()
	svcRestart.liveTurns["s-between-turn-compact"] = &liveTurnState{finished: true, compacting: true}
	svcRestart.liveMu.Unlock()
	if !svcRestart.isLiveTurnCompacting("s-between-turn-compact") {
		t.Fatal("between-turn compaction (finished=true, compacting=true) must report isLiveTurnCompacting=true")
	}
}

type openCommandsScriptAdapter struct {
	cmds   []adapters.SlashCommand
	sentCh chan struct{}
}

func (a *openCommandsScriptAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "acp:antigravity", Provider: "antigravity"}
}

func (a *openCommandsScriptAdapter) ProbeModels(context.Context, catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *openCommandsScriptAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	if cfg.OnEvent != nil {
		cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventCommands, Commands: slices.Clone(a.cmds)})
	}
	return &openCommandsScriptSession{cfg: cfg, cmds: slices.Clone(a.cmds), sentCh: a.sentCh}, nil
}

type openCommandsScriptSession struct {
	cfg    adapters.SessionConfig
	cmds   []adapters.SlashCommand
	sentCh chan struct{}
}

func (s *openCommandsScriptSession) SessionID() string { return "agy-live-cmds" }
func (s *openCommandsScriptSession) ListCommands(context.Context) ([]adapters.SlashCommand, error) {
	return slices.Clone(s.cmds), nil
}
func (s *openCommandsScriptSession) Send(_ context.Context, _ adapters.PromptRequest) error {
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-cmds"})
		s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-cmds"})
	}
	if s.sentCh != nil {
		select {
		case s.sentCh <- struct{}{}:
		default:
		}
	}
	return nil
}
func (s *openCommandsScriptSession) Interrupt(context.Context) error { return nil }
func (s *openCommandsScriptSession) SetModel(context.Context, string, string) error {
	return nil
}
func (s *openCommandsScriptSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *openCommandsScriptSession) Close(context.Context) error { return nil }

func TestLiveWSLNonImageAttachmentPathsTranslated(t *testing.T) {
	parts := attachmentsToContentParts([]rpcv1.ChatAttachmentRef{
		{Path: `D:\dev\NeoWarp\data\attachments\report.pdf`, Name: "report.pdf", MimeType: "application/pdf"},
		{Path: `\\?\C:\Users\me\notes.txt`, MimeType: "text/plain"},
		{Path: `\\wsl.localhost\Ubuntu-24.04\home\me\main.go`, Name: "main.go", MimeType: "text/plain"},
		{Path: `\\wsl.localhost\Debian\home\me\other.go`, Name: "other.go", MimeType: "text/plain"},
	}, "Ubuntu-24.04")
	if len(parts) != 4 {
		t.Fatalf("expected 4 parts, got %d", len(parts))
	}
	wantTexts := []string{
		"[attachment: report.pdf] /mnt/d/dev/NeoWarp/data/attachments/report.pdf",
		"[attachment: notes.txt] /mnt/c/Users/me/notes.txt",
		"[attachment: main.go] /home/me/main.go",
		`[attachment: other.go] \\wsl.localhost\Debian\home\me\other.go`,
	}
	for i, want := range wantTexts {
		if parts[i].Text != want {
			t.Fatalf("parts[%d].Text = %q, want %q", i, parts[i].Text, want)
		}
	}

	hostParts := attachmentsToContentParts([]rpcv1.ChatAttachmentRef{
		{Path: `D:\dev\NeoWarp\data\attachments\report.pdf`, Name: "report.pdf", MimeType: "application/pdf"},
	}, "")
	if len(hostParts) != 1 || hostParts[0].Text != `[attachment: report.pdf] D:\dev\NeoWarp\data\attachments\report.pdf` {
		t.Fatalf("host session should keep Windows path verbatim, got %+v", hostParts)
	}

	ctx := context.Background()
	db := openChatTestDB(t)
	gotPartsCh := make(chan []adapters.ContentPart, 2)
	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
					gotPartsCh <- slices.Clone(req.Parts)
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-wsl-att"})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-wsl-att"})
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-wsl-att",
		EnvID:        "wsl:Ubuntu-24.04",
		WorkspaceDir: "/home/me/repo",
		ProviderKind: "claude",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-wsl-att",
		MessageID: "m-wsl-att",
		Text:      "read attached log",
		Attachments: []rpcv1.ChatAttachmentRef{
			{Path: `D:\attachments\app.log`, Name: "app.log", MimeType: "text/plain"},
		},
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	select {
	case got := <-gotPartsCh:
		if len(got) != 1 || got[0].Text != "[attachment: app.log] /mnt/d/attachments/app.log" ||
			got[0].FilePath != "/mnt/d/attachments/app.log" {
			t.Fatalf("dispatched WSL attachment parts = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WSL attachment dispatch")
	}
}

type compactPromptScriptAdapter struct {
	onCompact func(cfg adapters.SessionConfig) error
	sendFn    func(ctx context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error
}

func (a *compactPromptScriptAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "compact-script", Provider: "codex"}
}

func (a *compactPromptScriptAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *compactPromptScriptAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return &compactPromptScriptSession{cfg: cfg, onCompact: a.onCompact, sendFn: a.sendFn}, nil
}

type compactPromptScriptSession struct {
	cfg       adapters.SessionConfig
	onCompact func(cfg adapters.SessionConfig) error
	sendFn    func(ctx context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error
}

func (s *compactPromptScriptSession) SessionID() string { return "compact-script-1" }

func (s *compactPromptScriptSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.sendFn != nil {
		return s.sendFn(ctx, s.cfg, req)
	}
	return nil
}

func (s *compactPromptScriptSession) Compact(_ context.Context, _ string) error {
	if s.onCompact != nil {
		return s.onCompact(s.cfg)
	}
	return nil
}

func (s *compactPromptScriptSession) Interrupt(context.Context) error                { return nil }
func (s *compactPromptScriptSession) SetModel(context.Context, string, string) error { return nil }
func (s *compactPromptScriptSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *compactPromptScriptSession) Close(context.Context) error { return nil }

func TestRecoverOnRestartSkipsLiveOtherPIDAndAutoDrainGuard(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	const pid1 = 41001
	const pid2 = 41002
	const deadPID = 41099

	aliveMu := sync.Mutex{}
	alivePIDs := map[int]bool{pid1: true, pid2: true}
	isAlive := func(pid int) bool {
		aliveMu.Lock()
		defer aliveMu.Unlock()
		return alivePIDs[pid]
	}

	var allowDrain atomic.Bool
	allowDrain.Store(true)

	turn1Started := make(chan struct{}, 1)
	var onEventMu sync.Mutex
	var emitFn func(adapters.SessionEvent)
	var v1SendCount atomic.Int32

	svc1, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att1"),
		EnableLiveAdapters: true,
		OwnerPID:           pid1,
		IsProcessAlive:     isAlive,
		AllowQueueAutoDrain: func() bool {
			return allowDrain.Load()
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
					v1SendCount.Add(1)
					onEventMu.Lock()
					emitFn = cfg.OnEvent
					onEventMu.Unlock()
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-split-1"})
					select {
					case turn1Started <- struct{}{}:
					default:
					}
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService svc1: %v", err)
	}
	t.Cleanup(svc1.Close)

	if _, err := svc1.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-split",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc1.Send(ctx, SendRequest{
		SessionID: "s-split",
		MessageID: "m-split-1",
		Text:      "first turn",
	}); err != nil {
		t.Fatalf("Send turn1: %v", err)
	}
	select {
	case <-turn1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn1 start")
	}

	if _, err := svc1.Send(ctx, SendRequest{
		SessionID: "s-split",
		MessageID: "m-split-2",
		Text:      "queued second turn",
	}); err != nil {
		t.Fatalf("Send queued turn2: %v", err)
	}

	var claimStatus string
	var ownerPID int
	var activeTurn string
	if err := db.QueryRowContext(ctx, `
		SELECT cs.claim_status, cs.owner_pid, st.active_turn_item_id
		FROM chat_sessions cs JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.id = ?`, "s-split",
	).Scan(&claimStatus, &ownerPID, &activeTurn); err != nil {
		t.Fatalf("query ownership before v2: %v", err)
	}
	if claimStatus != "active" || ownerPID != pid1 || activeTurn != "turn-split-1" {
		t.Fatalf("got claim=%q owner=%d activeTurn=%q, want active/%d/turn-split-1", claimStatus, ownerPID, activeTurn, pid1)
	}

	var v2SendCount atomic.Int32
	svc2, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att2"),
		EnableLiveAdapters: true,
		OwnerPID:           pid2,
		IsProcessAlive:     isAlive,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, _ adapters.SessionConfig, _ adapters.PromptRequest) error {
					v2SendCount.Add(1)
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService svc2: %v", err)
	}
	t.Cleanup(svc2.Close)

	if v2SendCount.Load() != 0 {
		t.Fatalf("svc2 must not spawn duplicate turn for live owner_pid=%d, got sends=%d", pid1, v2SendCount.Load())
	}
	var turnLifecycle string
	if err := db.QueryRowContext(ctx, `
		SELECT lifecycle_state FROM chat_items WHERE session_id = ? AND item_id = ?`,
		"s-split", "turn-split-1",
	).Scan(&turnLifecycle); err != nil {
		t.Fatalf("query turn lifecycle: %v", err)
	}
	if turnLifecycle != "running" {
		t.Fatalf("svc2 RecoverOnRestart corrupted live turn lifecycle to %q, want running", turnLifecycle)
	}
	if err := db.QueryRowContext(ctx, `
		SELECT active_turn_item_id FROM chat_state WHERE session_id = ?`, "s-split",
	).Scan(&activeTurn); err != nil {
		t.Fatalf("query active_turn_item_id: %v", err)
	}
	if activeTurn != "turn-split-1" {
		t.Fatalf("svc2 cleared active_turn_item_id to %q, want turn-split-1", activeTurn)
	}

	allowDrain.Store(false)
	onEventMu.Lock()
	emit := emitFn
	onEventMu.Unlock()
	emit(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-split-1"})

	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		_ = db.QueryRowContext(ctx, `SELECT claim_status, owner_pid FROM chat_sessions WHERE id = ?`, "s-split").Scan(&claimStatus, &ownerPID)
		if claimStatus == "idle" && ownerPID == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if claimStatus != "idle" || ownerPID != 0 {
		t.Fatalf("expected ownership released after turn1 completion, got claim=%q owner=%d", claimStatus, ownerPID)
	}
	if v1SendCount.Load() != 1 {
		t.Fatalf("draining svc1 must not auto-drain queued turn2, sends=%d", v1SendCount.Load())
	}
	var queuedState string
	if err := db.QueryRowContext(ctx, `
		SELECT state FROM chat_queue_cards WHERE session_id = ? AND message_id = ?`,
		"s-split", "m-split-2",
	).Scan(&queuedState); err != nil {
		t.Fatalf("query queued card state: %v", err)
	}
	if queuedState != "waiting" {
		t.Fatalf("queued turn2 state = %q, want waiting", queuedState)
	}

	if _, err := svc1.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-dead-owner",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession dead owner: %v", err)
	}
	stDead, err := svc1.GetState(ctx, "s-dead-owner")
	if err != nil {
		t.Fatalf("GetState dead owner: %v", err)
	}
	nowRaw := chatjournal.FormatTime(time.Now().UTC())
	if _, err := db.ExecContext(ctx, `
		UPDATE chat_sessions SET claim_status = 'active', owner_pid = ?, runtime_fence = 3, updated_at = ?
		WHERE id = ?`, deadPID, nowRaw, "s-dead-owner"); err != nil {
		t.Fatalf("seed dead owner session: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		UPDATE chat_state SET active_turn_item_id = 'turn-dead', last_activity_at = ? WHERE session_id = ?`,
		nowRaw, "s-dead-owner"); err != nil {
		t.Fatalf("seed dead active turn: %v", err)
	}
	svc1.PersistItem(ctx, "s-dead-owner", stDead.Epoch, "turn-dead", "turn-dead", chatjournal.ItemKindTurn, "", "running", "dead")

	svc3, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att3"),
		OwnerPID:       pid2,
		IsProcessAlive: isAlive,
	})
	if err != nil {
		t.Fatalf("NewService svc3: %v", err)
	}
	t.Cleanup(svc3.Close)

	if err := db.QueryRowContext(ctx, `
		SELECT cs.claim_status, cs.owner_pid, st.active_turn_item_id, ci.lifecycle_state
		FROM chat_sessions cs
		JOIN chat_state st ON st.session_id = cs.id
		JOIN chat_items ci ON ci.session_id = cs.id AND ci.item_id = 'turn-dead'
		WHERE cs.id = ?`, "s-dead-owner",
	).Scan(&claimStatus, &ownerPID, &activeTurn, &turnLifecycle); err != nil {
		t.Fatalf("query recovered dead owner: %v", err)
	}
	if claimStatus != "idle" || ownerPID != 0 || activeTurn != "" || turnLifecycle != "interrupted" {
		t.Fatalf(
			"dead owner not recovered cleanly: claim=%q owner=%d activeTurn=%q lifecycle=%q",
			claimStatus, ownerPID, activeTurn, turnLifecycle,
		)
	}
}

func TestWireSnapshotAndEventsReportCompactingAndPendingPrompts(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var cfgMu sync.Mutex
	var savedCfg adapters.SessionConfig
	turnDone := make(chan struct{}, 2)
	promptWaiting := make(chan struct{}, 1)
	promptRes := make(chan adapters.InboundDecision, 1)

	adp := &compactPromptScriptAdapter{
		sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
			cfgMu.Lock()
			savedCfg = cfg
			cfgMu.Unlock()
			switch req.Text {
			case "seed":
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-seed"})
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-seed"})
				turnDone <- struct{}{}
			case "prompt":
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-prompt"})
				go func() {
					promptWaiting <- struct{}{}
					dec, _ := cfg.OnInboundRequest(context.Background(), adapters.InboundRequest{
						RequestID: "req-pr-1",
						Kind:      "approval",
						ToolName:  "run_command",
						Payload:   json.RawMessage(`{"command":"echo hi","title":"Approve command"}`),
					})
					promptRes <- dec
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-prompt"})
					turnDone <- struct{}{}
				}()
			}
			return nil
		},
		onCompact: func(cfg adapters.SessionConfig) error {
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventCompactionStart})
			return nil
		},
	}

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		OwnerPID:           52001,
		AdapterFactory:     func(string) (adapters.Adapter, error) { return adp, nil },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-acct",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-acct", MessageID: "m-seed", Text: "seed"}); err != nil {
		t.Fatalf("Send seed: %v", err)
	}
	<-turnDone

	compRes, err := svc.CompactSession(ctx, CompactSessionRequest{SessionID: "s-acct"})
	if err != nil || !compRes.InProgress {
		t.Fatalf("CompactSession = %+v, err=%v (want InProgress=true)", compRes, err)
	}
	if !slices.Contains(svc.ActiveSessionIDs(), "s-acct") {
		t.Fatalf("ActiveSessionIDs missing compacting session: %v", svc.ActiveSessionIDs())
	}
	unsubComp, compSnap := svc.SubscribeWireWithSnapshot("s-acct", "sub-comp", func(chatjournal.WireEvent) {})
	unsubComp()
	if compSnap == nil || compSnap.Compacting == nil || !*compSnap.Compacting || compSnap.TurnRunning {
		t.Fatalf("unexpected between-turn compacting snapshot: %+v", compSnap)
	}

	cfgMu.Lock()
	c := savedCfg
	cfgMu.Unlock()
	c.OnEvent(adapters.SessionEvent{Kind: adapters.EventCompaction, Detail: "Compacted ok"})
	if svc.isLiveTurnCompacting("s-acct") {
		t.Fatal("session should stop compacting after EventCompaction")
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-acct", MessageID: "m-pr", Text: "prompt"}); err != nil {
		t.Fatalf("Send prompt: %v", err)
	}
	<-promptWaiting

	var prompts []PendingPrompt
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		prompts, _ = svc.ListPrompts(ctx, "s-acct")
		if len(prompts) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(prompts) != 1 {
		t.Fatalf("expected 1 pending prompt, got %d", len(prompts))
	}

	unsubPrompt, promptSnap := svc.SubscribeWireWithSnapshot("s-acct", "sub-prompt", func(chatjournal.WireEvent) {})
	unsubPrompt()
	if promptSnap == nil || promptSnap.PendingPrompts != 1 {
		t.Fatalf("expected snapshot with PendingPrompts=1, got %+v", promptSnap)
	}

	if _, err := svc.ResolvePrompt(ctx, PromptResolveRequest{
		SessionID: "s-acct",
		PromptID:  prompts[0].PromptID,
		Decision:  "approve",
	}); err != nil {
		t.Fatalf("ResolvePrompt: %v", err)
	}
	dec := <-promptRes
	if !dec.Allow {
		t.Fatalf("expected Allow=true decision, got %+v", dec)
	}
	<-turnDone
	if got := svc.pendingPromptCount("s-acct"); got != 0 {
		t.Fatalf("expected 0 pending prompts after resolve, got %d", got)
	}
}

func TestStaleAgentHostStartupEvictionBusyReattachAndPostTurnRollover(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	db := openChatTestDB(t)
	dataDir := t.TempDir()

	var (
		mu              sync.Mutex
		oldOpens        = make(map[string]int)
		newOpens        = make(map[string]int)
		newResumeIDs    = make(map[string]string)
		busyStarted     = make(chan struct{}, 2)
		releaseBusy     = make(chan struct{})
		busyOnEvent     func(adapters.SessionEvent)
		bufferedStarted = make(chan struct{}, 2)
		releaseBuffered = make(chan struct{})
		bufferedOnEvent func(adapters.SessionEvent)
		oldClosedCount  atomic.Int32
	)

	makeServer := func(tag, hash string) (*agenthost.Server, ipc.Endpoint, func()) {
		ep, err := ipc.NamedEndpoint(dataDir, "agent-"+tag)
		if err != nil {
			t.Fatalf("NamedEndpoint %s: %v", tag, err)
		}
		ln, err := ipc.Listen(ep)
		if err != nil {
			t.Fatalf("Listen %s: %v", tag, err)
		}
		srv := agenthost.NewServer(agenthost.ServerConfig{
			Version:      "1.0.0-" + tag,
			BinaryHash:   hash,
			Endpoint:     ep,
			GraceTimeout: 15 * time.Second,
			IdleTimeout:  15 * time.Second,
			AdapterFactory: func(_ string) (adapters.Adapter, error) {
				return &hostedRolloverAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						ws := filepath.Base(cfg.CWD)
						mu.Lock()
						if tag == "old" {
							oldOpens[ws]++
							if ws == "ws-busy" {
								busyOnEvent = cfg.OnEvent
							}
							if ws == "ws-buffered" {
								bufferedOnEvent = cfg.OnEvent
							}
						} else {
							newOpens[ws]++
							newResumeIDs[ws] = cfg.SessionID
						}
						mu.Unlock()
						if tag == "new" && cfg.SessionID != "" {
							cfg.OnEvent(adapters.SessionEvent{
								Kind: adapters.EventUsage,
								Usage: &adapters.TokenUsage{
									InstructionsTokens: 20245,
									ContextWindow:      1048576,
									PreserveContext:    true,
								},
							})
						}
						return &hostedRolloverSession{
							id:  "prov-" + ws,
							cfg: cfg,
							sendFn: func(_ context.Context, req adapters.PromptRequest) error {
								if tag == "old" && ws == "ws-busy" && req.Text == "hold" {
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-busy-1"})
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-busy-1", Delta: "part1 "})
									select {
									case busyStarted <- struct{}{}:
									default:
									}
									<-releaseBusy
									return nil
								}
								if tag == "old" && ws == "ws-buffered" && req.Text == "hold-buf" {
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-buf-1"})
									cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-buf-1", Delta: "buf1 "})
									select {
									case bufferedStarted <- struct{}{}:
									default:
									}
									<-releaseBuffered
									return nil
								}
								tid := "t-" + tag + "-" + req.Text
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: tid})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: tid, Delta: tag + ":" + req.Text})
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: tid})
								return nil
							},
							closeFn: func() {
								if tag == "old" {
									oldClosedCount.Add(1)
								}
							},
						}, nil
					},
				}, nil
			},
		})
		go func() { _ = srv.IPCServer().Serve(ctx, ln) }()
		leaseDir, err := ipc.HostLeaseDir(dataDir)
		if err != nil {
			t.Fatalf("HostLeaseDir %s: %v", tag, err)
		}
		if err := os.MkdirAll(leaseDir, 0o700); err != nil {
			t.Fatalf("mkdir leaseDir %s: %v", tag, err)
		}
		exePath, _ := os.Executable()
		leasePath := filepath.Join(leaseDir, "agent-"+tag+".json")
		rawLease, _ := json.Marshal(ipc.HostLease{
			PID:             os.Getpid(),
			Role:            "agent",
			Version:         "1.0.0-" + tag,
			BinaryHash:      hash,
			ProtocolVersion: agenthost.ProtocolVersion,
			EndpointKind:    string(ep.Kind),
			EndpointAddress: ep.Address,
			ExePath:         exePath,
			StartedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		})
		if err := os.WriteFile(leasePath, rawLease, 0o600); err != nil {
			t.Fatalf("write lease %s: %v", tag, err)
		}
		cleanup := func() {
			_ = os.Remove(leasePath)
			srv.Close()
			_ = ln.Close()
		}
		return srv, ep, cleanup
	}

	_, epOld, cleanupOld := makeServer("old", strings.Repeat("1", 64))
	defer cleanupOld()
	_, epNew, cleanupNew := makeServer("new", strings.Repeat("2", 64))
	defer cleanupNew()

	mgrOld := agenthost.NewManager(agenthost.ManagerConfig{DataDir: dataDir, DefaultEndpoint: &epOld})
	svc1, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(dataDir, "att"),
		EnableLiveAdapters: true,
		AgentHost:          mgrOld,
		HandoffDataDir:     dataDir,
	})
	if err != nil {
		t.Fatalf("NewService v1: %v", err)
	}

	idleDir := filepath.Join(dataDir, "ws-idle")
	busyDir := filepath.Join(dataDir, "ws-busy")
	bufDir := filepath.Join(dataDir, "ws-buffered")
	_ = os.MkdirAll(idleDir, 0o755)
	_ = os.MkdirAll(busyDir, 0o755)
	_ = os.MkdirAll(bufDir, 0o755)
	if _, err := svc1.CreateSession(ctx, CreateSessionRequest{ID: "s-idle", WorkspaceDir: idleDir, ProviderKind: "agy"}); err != nil {
		t.Fatalf("CreateSession idle: %v", err)
	}
	if _, err := svc1.CreateSession(ctx, CreateSessionRequest{ID: "s-busy", WorkspaceDir: busyDir, ProviderKind: "agy"}); err != nil {
		t.Fatalf("CreateSession busy: %v", err)
	}
	if _, err := svc1.CreateSession(ctx, CreateSessionRequest{ID: "s-buffered", WorkspaceDir: bufDir, ProviderKind: "agy"}); err != nil {
		t.Fatalf("CreateSession buffered: %v", err)
	}

	waitAssistantContains := func(svc *Service, sid, substr string) {
		t.Helper()
		dl := time.Now().Add(4 * time.Second)
		for time.Now().Before(dl) {
			page, perr := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: sid, Limit: 50})
			if perr == nil {
				for _, it := range page.Items {
					if it.Role == "assistant" && strings.Contains(it.PayloadJSON, substr) {
						return
					}
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("session %s never recorded assistant text %q", sid, substr)
	}

	if _, err := svc1.Send(ctx, SendRequest{SessionID: "s-idle", MessageID: "m-idle-1", Text: "one"}); err != nil {
		t.Fatalf("Send idle-1: %v", err)
	}
	waitAssistantContains(svc1, "s-idle", "old:one")

	if _, err := db.ExecContext(ctx, `UPDATE chat_state SET context_usage_json = ? WHERE session_id = ?`,
		`{"total_tokens":80000,"context_window":1048576,"conversation_tokens":80000}`, "s-idle",
	); err != nil {
		t.Fatalf("seed s-idle usage: %v", err)
	}

	if _, err := svc1.Send(ctx, SendRequest{SessionID: "s-busy", MessageID: "m-busy-1", Text: "hold"}); err != nil {
		t.Fatalf("Send busy-1: %v", err)
	}
	if _, err := svc1.Send(ctx, SendRequest{SessionID: "s-buffered", MessageID: "m-buf-1", Text: "hold-buf"}); err != nil {
		t.Fatalf("Send buf-1: %v", err)
	}
	select {
	case <-busyStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for busy turn")
	}
	select {
	case <-bufferedStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for buffered turn")
	}
	waitBusyDL := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitBusyDL) && (!svc1.isTurnRunning("s-busy") || !svc1.isTurnRunning("s-buffered")) {
		time.Sleep(15 * time.Millisecond)
	}
	if !svc1.isTurnRunning("s-busy") || !svc1.isTurnRunning("s-buffered") {
		t.Fatal("busy/buffered turns did not enter running state before hot-swap detach")
	}

	mu.Lock()
	emitBusyPre := busyOnEvent
	mu.Unlock()
	emitBusyPre(adapters.SessionEvent{Kind: adapters.EventCompactionStart, TurnID: "t-busy-1"})
	compDL := time.Now().Add(2 * time.Second)
	for time.Now().Before(compDL) && !svc1.isLiveTurnCompacting("s-busy") {
		time.Sleep(10 * time.Millisecond)
	}
	preSnap, err := svc1.GetSession(ctx, "s-busy")
	if err != nil || !preSnap.Compacting || preSnap.CompactingStartedAt == "" {
		t.Fatalf("s-busy GetSession before handoff = (comp=%v started=%q err=%v)",
			preSnap.Compacting, preSnap.CompactingStartedAt, err)
	}
	origCompStartedAt := preSnap.CompactingStartedAt

	detached, err := svc1.DetachHostedSessionsForHotSwap(ctx)
	if err != nil || detached != 3 {
		t.Fatalf("DetachHostedSessionsForHotSwap = (%d, %v), want (3, nil)", detached, err)
	}
	svc1.Close()
	mgrOld.Close()

	mu.Lock()
	emitBuffered := bufferedOnEvent
	mu.Unlock()
	emitBuffered(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-buf-1", Delta: "buf2!"})
	emitBuffered(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-buf-1"})
	close(releaseBuffered)

	mgrNew := agenthost.NewManager(agenthost.ManagerConfig{DataDir: dataDir, DefaultEndpoint: &epNew})
	defer mgrNew.Close()
	svc2, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(dataDir, "att"),
		EnableLiveAdapters: true,
		AgentHost:          mgrNew,
		HandoffDataDir:     dataDir,
	})
	if err != nil {
		t.Fatalf("NewService v2: %v", err)
	}
	defer svc2.Close()

	if svc2.hasHostedLiveSession("s-idle") {
		t.Fatal("idle stale-hash session must be evicted on startup, not reattached")
	}
	if !svc2.hasHostedLiveSession("s-busy") {
		t.Fatal("busy stale-hash session must be reattached seamlessly on startup")
	}
	postSnap, err := svc2.GetSession(ctx, "s-busy")
	if err != nil || !postSnap.Compacting || postSnap.CompactingStartedAt != origCompStartedAt {
		t.Fatalf("s-busy compacting start lost across daemon handoff: got=(%v, %q) want=(true, %q) err=%v",
			postSnap.Compacting, postSnap.CompactingStartedAt, origCompStartedAt, err)
	}
	unsubBusy, busyWireSnap := svc2.SubscribeWireWithSnapshot("s-busy", "v2-handoff-sub", func(chatjournal.WireEvent) {})
	unsubBusy()
	if busyWireSnap == nil || busyWireSnap.Compacting == nil || !*busyWireSnap.Compacting ||
		busyWireSnap.CompactingStartedAt != origCompStartedAt {
		t.Fatalf("s-busy wire snapshot lost compacting start across daemon handoff: %+v want=%q",
			busyWireSnap, origCompStartedAt)
	}
	waitAssistantContains(svc2, "s-buffered", "buf1 buf2!")
	bufDL := time.Now().Add(4 * time.Second)
	for time.Now().Before(bufDL) {
		if !svc2.hasHostedLiveSession("s-buffered") && oldClosedCount.Load() >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if svc2.hasHostedLiveSession("s-buffered") || oldClosedCount.Load() != 2 {
		t.Fatalf("buffered-completed stale session did not roll over after startup replay: hosted=%v closed=%d",
			svc2.hasHostedLiveSession("s-buffered"), oldClosedCount.Load())
	}
	mu.Lock()
	if newOpens["ws-idle"] != 0 || newOpens["ws-busy"] != 0 || newOpens["ws-buffered"] != 0 {
		mu.Unlock()
		t.Fatalf("startup stale eviction must not eagerly spawn new host sessions: %+v", newOpens)
	}
	emitBusy := busyOnEvent
	mu.Unlock()

	emitBusy(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-busy-1", Delta: "part2!"})
	emitBusy(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-busy-1"})
	close(releaseBusy)
	waitAssistantContains(svc2, "s-busy", "part1 part2!")

	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		if !svc2.hasHostedLiveSession("s-busy") && oldClosedCount.Load() == 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if svc2.hasHostedLiveSession("s-busy") || oldClosedCount.Load() != 3 {
		t.Fatalf("busy stale session did not roll over after turn completion: hosted=%v closed=%d",
			svc2.hasHostedLiveSession("s-busy"), oldClosedCount.Load())
	}

	if _, err := svc2.Send(ctx, SendRequest{SessionID: "s-idle", MessageID: "m-idle-2", Text: "two"}); err != nil {
		t.Fatalf("Send idle-2 on v2: %v", err)
	}
	waitAssistantContains(svc2, "s-idle", "new:two")
	if _, err := svc2.Send(ctx, SendRequest{SessionID: "s-busy", MessageID: "m-busy-2", Text: "next"}); err != nil {
		t.Fatalf("Send busy-2 on v2: %v", err)
	}
	waitAssistantContains(svc2, "s-busy", "new:next")

	mu.Lock()
	if newOpens["ws-idle"] != 1 || newOpens["ws-busy"] != 1 ||
		newResumeIDs["ws-idle"] != "prov-ws-idle" || newResumeIDs["ws-busy"] != "prov-ws-busy" {
		mu.Unlock()
		t.Fatalf("expected both sessions resumed on new host: opens=%+v resumeIDs=%+v", newOpens, newResumeIDs)
	}
	mu.Unlock()

	var idleUsageRaw string
	if err := db.QueryRowContext(ctx, `SELECT context_usage_json FROM chat_state WHERE session_id = ?`, "s-idle").Scan(&idleUsageRaw); err != nil {
		t.Fatalf("query s-idle usage after rollover: %v", err)
	}
	var idleUsage adapters.TokenUsage
	if json.Unmarshal([]byte(idleUsageRaw), &idleUsage) != nil ||
		idleUsage.TotalTokens != 80000 || idleUsage.InstructionsTokens != 20245 || idleUsage.ConversationTokens != 59755 {
		t.Fatalf("resume-seed EventUsage across agenthost IPC not preserved on rollover: %+v", idleUsage)
	}

	svc2.liveMu.Lock()
	if ent := svc2.liveSessions["s-idle"]; ent != nil {
		ent.staleAgentHost = true
	}
	svc2.liveMu.Unlock()
	if _, err := svc2.Send(ctx, SendRequest{SessionID: "s-idle", MessageID: "m-idle-3", Text: "three"}); err != nil {
		t.Fatalf("Send idle-3 after attached stale mark: %v", err)
	}
	waitAssistantContains(svc2, "s-idle", "new:three")
	mu.Lock()
	idleReopens := newOpens["ws-idle"]
	mu.Unlock()
	if idleReopens != 2 {
		t.Fatalf("already-attached stale idle session must close and reopen on next turn: opens=%d want 2", idleReopens)
	}
}

type hostedRolloverAdapter struct {
	openFn func(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error)
}

func (a *hostedRolloverAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "rollover", Provider: "antigravity"}
}

func (a *hostedRolloverAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *hostedRolloverAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(ctx, cfg)
}

type hostedRolloverSession struct {
	id      string
	cfg     adapters.SessionConfig
	sendFn  func(ctx context.Context, req adapters.PromptRequest) error
	closeFn func()
}

func (s *hostedRolloverSession) SessionID() string { return s.id }

func (s *hostedRolloverSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.sendFn != nil {
		return s.sendFn(ctx, req)
	}
	return nil
}

func (s *hostedRolloverSession) Interrupt(context.Context) error                { return nil }
func (s *hostedRolloverSession) SetModel(context.Context, string, string) error { return nil }
func (s *hostedRolloverSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}

func (s *hostedRolloverSession) Close(context.Context) error {
	if s.closeFn != nil {
		s.closeFn()
	}
	return nil
}

type hostedCompactingSession struct {
	hostedRolloverSession
	compactFn      func(ctx context.Context, instructions string) error
	listCommandsFn func(ctx context.Context) ([]adapters.SlashCommand, error)
	listModelsFn   func(ctx context.Context) ([]catalog.ModelInfo, error)
	revertFn       func(ctx context.Context, turnID string) error
}

func (s *hostedCompactingSession) Compact(ctx context.Context, instructions string) error {
	if s.compactFn != nil {
		return s.compactFn(ctx, instructions)
	}
	return nil
}

func (s *hostedCompactingSession) ListCommands(ctx context.Context) ([]adapters.SlashCommand, error) {
	if s.listCommandsFn != nil {
		return s.listCommandsFn(ctx)
	}
	return nil, nil
}

func (s *hostedCompactingSession) ListModels(ctx context.Context) ([]catalog.ModelInfo, error) {
	if s.listModelsFn != nil {
		return s.listModelsFn(ctx)
	}
	return nil, nil
}

func (s *hostedCompactingSession) Revert(ctx context.Context, turnID string) error {
	if s.revertFn != nil {
		return s.revertFn(ctx, turnID)
	}
	return nil
}

func TestAgentHostRemoteSessionCapabilityGatingForCompactAndRewind(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "ws-agy")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}

	ep, err := ipc.NamedEndpoint(dataDir, "agent-cap-gate")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	var compactCalls atomic.Int32
	var listCmdCalls atomic.Int32
	var revertCalls atomic.Int32
	srv := agenthost.NewServer(agenthost.ServerConfig{
		Version:      "1.0.0-test",
		BinaryHash:   "capgatehash01",
		Endpoint:     ep,
		GraceTimeout: 10 * time.Second,
		IdleTimeout:  10 * time.Second,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			return &hostedRolloverAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					base := hostedRolloverSession{
						id:  "prov-" + provider,
						cfg: cfg,
						sendFn: func(_ context.Context, req adapters.PromptRequest) error {
							tid := "t-" + req.Text
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: tid})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: tid, Delta: "ok:" + req.Text})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: tid})
							return nil
						},
					}
					if provider == "pi" {
						return &hostedCompactingSession{
							hostedRolloverSession: base,
							compactFn: func(_ context.Context, instructions string) error {
								compactCalls.Add(1)
								cfg.OnEvent(adapters.SessionEvent{
									Kind:   adapters.EventCompaction,
									Detail: "Context compacted (" + instructions + ")",
								})
								return nil
							},
							listCommandsFn: func(_ context.Context) ([]adapters.SlashCommand, error) {
								listCmdCalls.Add(1)
								return []adapters.SlashCommand{{Name: "review", Description: "Review changes"}}, nil
							},
							revertFn: func(_ context.Context, _ string) error {
								revertCalls.Add(1)
								return nil
							},
						}, nil
					}
					return &base, nil
				},
			}, nil
		},
	})
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	defer func() {
		_ = ln.Close()
		srv.Close()
		<-serveDone
	}()

	db := openChatTestDB(t)
	mgr := agenthost.NewManager(agenthost.ManagerConfig{DataDir: dataDir, DefaultEndpoint: &ep})
	defer mgr.Close()

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(dataDir, "att"),
		EnableLiveAdapters: true,
		AgentHost:          mgr,
		HandoffDataDir:     dataDir,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	waitIdleWithReply := func(sid, want string) {
		t.Helper()
		dl := time.Now().Add(5 * time.Second)
		for time.Now().Before(dl) {
			if !svc.isLiveTurnOrCompacting(sid) {
				page, perr := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: sid, Limit: 20})
				if perr == nil {
					for _, it := range page.Items {
						if it.Role == "assistant" && strings.Contains(it.PayloadJSON, want) {
							return
						}
					}
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("session %s never settled with assistant reply %q", sid, want)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-agy-cap",
		ProviderKind: "agy",
		WorkspaceDir: wsDir,
	}); err != nil {
		t.Fatalf("CreateSession agy: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-agy-cap",
		MessageID: "m-agy-1",
		Text:      "hello",
	}); err != nil {
		t.Fatalf("Send agy: %v", err)
	}
	waitIdleWithReply("s-agy-cap", "ok:hello")

	agyLive, _ := svc.currentLiveSession("s-agy-cap")
	if agyLive == nil {
		t.Fatal("expected live remote session for s-agy-cap")
	}
	if _, ok := liveCapability[adapters.CommandLister](
		agyLive, func(c agenthost.SessionCapabilities) bool { return c.CommandLister },
	); ok {
		t.Fatal("non-CommandLister remote session must not satisfy CommandLister gate")
	}
	if _, ok := liveCapability[adapters.ModelLister](
		agyLive, func(c agenthost.SessionCapabilities) bool { return c.ModelLister },
	); ok {
		t.Fatal("non-ModelLister remote session must not satisfy ModelLister gate")
	}

	compRes, err := svc.CompactSession(ctx, CompactSessionRequest{
		SessionID:    "s-agy-cap",
		Instructions: "keep summary",
	})
	if err != nil {
		t.Fatalf("CompactSession on non-Compactor agenthost session failed: %v", err)
	}
	if !compRes.Supported || !compRes.FallbackPrompt || compRes.Compacted {
		t.Fatalf("CompactSession on non-Compactor agenthost session = %+v, want Supported=true FallbackPrompt=true", compRes)
	}

	st, err := svc.journal.GetState(ctx, "s-agy-cap")
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	outcome, err := svc.revertProvider(ctx, checkpoints.RewindRecord{
		SessionID:     "s-agy-cap",
		ExpectedEpoch: st.Epoch,
		ItemID:        "nonexistent-item",
	})
	if err != nil || !outcome.OK {
		t.Fatalf("revertProvider on non-Reverter agenthost session = (%+v, %v), want fallback OK without error", outcome, err)
	}

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-pi-cap",
		ProviderKind: "pi",
		WorkspaceDir: wsDir,
	}); err != nil {
		t.Fatalf("CreateSession pi: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-pi-cap",
		MessageID: "m-pi-1",
		Text:      "hello-pi",
	}); err != nil {
		t.Fatalf("Send pi: %v", err)
	}
	waitIdleWithReply("s-pi-cap", "ok:hello-pi")

	cmdRes, err := svc.ListCommands(ctx, ListCommandsRequest{
		SessionID: "s-pi-cap",
		Refresh:   true,
	})
	if err != nil {
		t.Fatalf("ListCommands on CommandLister-capable agenthost session failed: %v", err)
	}
	if !cmdRes.FromAgent || len(cmdRes.Commands) != 1 || cmdRes.Commands[0].Name != "review" || listCmdCalls.Load() == 0 {
		t.Fatalf("pi ListCommands = %+v (calls=%d), want FromAgent=true review command", cmdRes, listCmdCalls.Load())
	}

	piRes, err := svc.CompactSession(ctx, CompactSessionRequest{
		SessionID:    "s-pi-cap",
		Instructions: "focus",
	})
	if err != nil {
		t.Fatalf("CompactSession on Compactor-capable agenthost session failed: %v", err)
	}
	if !piRes.Supported || !piRes.Compacted || piRes.FallbackPrompt || compactCalls.Load() != 1 {
		t.Fatalf("pi CompactSession = %+v (calls=%d), want Compacted=true FallbackPrompt=false calls=1",
			piRes, compactCalls.Load())
	}

	piSt, err := svc.journal.GetState(ctx, "s-pi-cap")
	if err != nil {
		t.Fatalf("GetState pi: %v", err)
	}
	piOutcome, err := svc.revertProvider(ctx, checkpoints.RewindRecord{
		SessionID:     "s-pi-cap",
		ExpectedEpoch: piSt.Epoch,
		ItemID:        "turn-1",
	})
	if err != nil || !piOutcome.OK || revertCalls.Load() != 1 {
		t.Fatalf("pi revertProvider = (%+v, %v, calls=%d), want OK=true calls=1", piOutcome, err, revertCalls.Load())
	}
}

func TestToolPayloadDedupBlobSpillPrunerTransientAndUsageThrottle(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	var bigRead strings.Builder
	bigRead.WriteString("Showing lines 1-900 of 900\n")
	for i := 1; i <= 900; i++ {
		fmt.Fprintf(&bigRead, "%d\tcontent line %04d padding-abcdefghij-0123456789\n", i, i)
	}
	bigReadText := bigRead.String()
	bigB64 := strings.Repeat("A", 16*1024)

	var wireMu sync.Mutex
	var wireNotices []string
	var toolEndWires []chatjournal.WireItem
	wireDec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true})
	turnDone := make(chan struct{}, 2)

	adp := &lifecycleScriptAdapter{
		sendFn: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-opt"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventNotice, Detail: "pruner: 10 turns queued"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventNotice, Detail: "pruner: 10 turns queued"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventNotice, Detail: "pruner: skipped turn 5"})
			cfg.OnEvent(adapters.SessionEvent{
				Kind:     adapters.EventToolStart,
				ItemID:   "read-big",
				ToolName: "read_file",
				FilePath: "big.go",
				RawInput: json.RawMessage(`{"path":"big.go"}`),
			})
			rawOutBytes, _ := json.Marshal(map[string]any{
				"output": bigReadText,
				"content": []map[string]any{
					{"type": "text", "text": bigReadText},
					{"type": "image", "mimeType": "image/png", "data": bigB64},
				},
				"start_line": 1,
				"end_line":   900,
			})
			cfg.OnEvent(adapters.SessionEvent{
				Kind:      adapters.EventToolEnd,
				ItemID:    "read-big",
				ToolName:  "read_file",
				FilePath:  "big.go",
				RawOutput: rawOutBytes,
			})
			cfg.OnEvent(adapters.SessionEvent{
				Kind: adapters.EventUsage,
				Usage: &adapters.TokenUsage{
					InputTokens: 1000, OutputTokens: 10, TotalTokens: 1010,
					ContextWindow: 128000, OutputTokensPerSec: 30.1, OutputSpeedKind: "live",
				},
			})
			cfg.OnEvent(adapters.SessionEvent{
				Kind: adapters.EventUsage,
				Usage: &adapters.TokenUsage{
					InputTokens: 1000, OutputTokens: 10, TotalTokens: 1010,
					ContextWindow: 128000, OutputTokensPerSec: 45.7, OutputSpeedKind: "live",
				},
			})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "all set"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-opt"})
			turnDone <- struct{}{}
			return nil
		},
	}

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		EmitWireEvent: func(_ string, rawEv chatjournal.WireEvent) {
			wireMu.Lock()
			ev, derr := wireDec.Decode(rawEv)
			if derr != nil {
				ev = rawEv
			}
			if ev.NoticeText != "" {
				wireNotices = append(wireNotices, ev.NoticeText)
			}
			for _, it := range ev.Items {
				if it.ItemID == "read-big" && it.LifecycleState == "completed" {
					toolEndWires = append(toolEndWires, it)
				}
			}
			wireMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-opt", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-opt", MessageID: "u-opt", Text: "go"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn")
	}

	wireMu.Lock()
	notices := slices.Clone(wireNotices)
	ends := slices.Clone(toolEndWires)
	wireMu.Unlock()

	if !slices.Equal(notices, []string{"pruner: 10 turns queued", "pruner: skipped turn 5"}) {
		t.Fatalf("unexpected transient pruner notices: %v", notices)
	}
	if len(ends) != 1 || ends[0].PayloadJSON != "" || !strings.Contains(ends[0].OutputHead, "Showing lines 1-900") {
		t.Fatalf("unexpected completed tool wire item: %+v", ends)
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-opt"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var toolPayload string
	for _, it := range page.Items {
		if it.Kind == chatjournal.ItemKindStatus && strings.Contains(it.PayloadJSON, "pruner:") {
			t.Fatalf("pruner notice must not persist in chat_items: %+v", it)
		}
		if it.ItemID == "read-big" {
			toolPayload = it.PayloadJSON
		}
	}
	if toolPayload == "" || len(toolPayload) >= len(bigReadText) {
		t.Fatalf("tool payload not compacted/spilled: payloadLen=%d rawLen=%d", len(toolPayload), len(bigReadText))
	}
	var parsed struct {
		Text            string          `json:"text"`
		Output          string          `json:"output"`
		OutputTruncated bool            `json:"output_truncated"`
		RawOutput       json.RawMessage `json:"raw_output"`
	}
	if err := json.Unmarshal([]byte(toolPayload), &parsed); err != nil {
		t.Fatalf("unmarshal tool payload: %v", err)
	}
	if parsed.Text != "" {
		t.Fatalf("large tool payload should omit duplicate text field, got len=%d", len(parsed.Text))
	}
	if !parsed.OutputTruncated || len(parsed.Output) > 9*1024 {
		t.Fatalf("expected 8 KiB truncated preview with output_truncated=true, got truncated=%v len=%d",
			parsed.OutputTruncated, len(parsed.Output))
	}
	if !strings.Contains(parsed.Output, "Showing lines 1-900") || !strings.Contains(parsed.Output, "900\tcontent line 0900") {
		t.Fatalf("head+tail preview must preserve read line range endpoints")
	}
	if strings.Contains(string(parsed.RawOutput), bigB64[:128]) || !strings.Contains(string(parsed.RawOutput), `"end_line":900`) {
		t.Fatalf("raw_output must strip base64 and keep structured metadata: %s", string(parsed.RawOutput))
	}

	fullBlob, err := svc.journal.ReadItemOutputBlob(ctx, "s-opt", "epoch-1", "read-big")
	if err != nil || string(fullBlob) != bigReadText {
		t.Fatalf("gzip output_blob round-trip failed: err=%v len=%d want=%d", err, len(fullBlob), len(bigReadText))
	}

	st, err := svc.GetState(ctx, "s-opt")
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	var finalUsage adapters.TokenUsage
	if err := json.Unmarshal([]byte(st.ContextUsageJSON), &finalUsage); err != nil {
		t.Fatalf("unmarshal final context_usage_json: %v", err)
	}
	if finalUsage.OutputTokensPerSec < 40 {
		t.Fatalf("final usage speed must flush on turn end, got %+v", finalUsage)
	}

	turn := svc.currentLiveTurn("s-opt")
	if turn != nil {
		turn.mu.Lock()
		orderLen := len(turn.order)
		toolsLen := len(turn.tools)
		turn.mu.Unlock()
		if orderLen != 0 || toolsLen != 0 {
			t.Fatalf("finalizeLiveTurn must release turn.order (%d) and turn.tools (%d)", orderLen, toolsLen)
		}
	}
}

func TestClearFinishedPlanOnNewTurnPreservesUnfinished(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	var wireMu sync.Mutex
	var clearedPlanJSON string
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			if ev.PlanJSON != "" {
				wireMu.Lock()
				clearedPlanJSON = ev.PlanJSON
				wireMu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-plan-clear", WorkspaceDir: t.TempDir(), ProviderKind: "antigravity",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	turn := svc.resetLiveTurn("s-plan-clear", "epoch-1", "turn-1", "m-1", nil)
	svc.handleLivePlanEvent(ctx, "s-plan-clear", turn, []adapters.PlanStep{
		{Content: "Step 1", Status: "completed"},
		{Content: "Step 2", Status: "in_progress"},
	})
	svc.clearFinishedPlanOnNewTurn(ctx, "s-plan-clear", "epoch-1", turn.clearGen)
	if got := svc.getCachedPlanSteps("s-plan-clear"); len(got) != 2 {
		t.Fatalf("unfinished plan must not clear on new turn, got %+v", got)
	}

	svc.handleLivePlanEvent(ctx, "s-plan-clear", turn, []adapters.PlanStep{
		{Content: "Step 1", Status: "completed"},
		{Content: "Step 2", Status: "completed"},
	})
	svc.clearFinishedPlanOnNewTurn(ctx, "s-plan-clear", "epoch-1", turn.clearGen)
	if got := svc.getCachedPlanSteps("s-plan-clear"); len(got) != 0 {
		t.Fatalf("finished plan must clear on new turn, got %+v", got)
	}
	wireMu.Lock()
	gotPlanJSON := clearedPlanJSON
	wireMu.Unlock()
	if gotPlanJSON != "[]" {
		t.Fatalf("expected PlanJSON=\"[]\" broadcast on clear, got %q", gotPlanJSON)
	}
	if opts := svc.loadSessionOptions(ctx, "s-plan-clear"); opts.PlanStepsJSON != "" {
		t.Fatalf("expected persisted plan_steps_json cleared, got %q", opts.PlanStepsJSON)
	}
}

func TestRunIdleDBMaintenanceIdempotentAndPreservesData(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	jst, err := chatjournal.NewStore(chatjournal.StoreOptions{Writer: db})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if err := jst.CreateSession(ctx, chatjournal.Session{
		ID: "s-maint", WorkspaceDir: t.TempDir(), ProviderKind: "antigravity", Title: "Maint",
	}, "ep-cur"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, err := db.ExecContext(ctx,
		`CREATE INDEX IF NOT EXISTS idx_chat_items_sequence ON chat_items (session_id, epoch, sequence, ordinal);`); err != nil {
		t.Fatalf("seed redundant index: %v", err)
	}

	bigOut := strings.Repeat("line-data-0123456789\n", 2500)
	legacyRawOut, _ := json.Marshal(map[string]any{"output": bigOut, "meta": "keep"})
	legacyPayload, _ := json.Marshal(map[string]any{
		"tool_name":  "read_file",
		"text":       "read_file\n" + bigOut,
		"output":     bigOut,
		"raw_output": json.RawMessage(legacyRawOut),
		"custom_tag": "preserve-me",
	})

	nowRaw := chatjournal.FormatTime(time.Now().UTC())
	seedRows := []struct {
		epoch, id, kind, role, payload string
		seq                            int64
	}{
		{"ep-cur", "u-keep", "message", "user", `{"text":"hello"}`, 1},
		{"ep-cur", "a-keep", "message", "assistant", `{"text":"world"}`, 2},
		{"ep-cur", "st-pruner-1", "status", "system", `{"text":"pruner: 10 turns queued"}`, 3},
		{"ep-cur", "st-pruner-2", "status", "system", `{"text":"PRUNER: skipped turn 2"}`, 4},
		{"ep-cur", "st-real", "status", "system", `{"text":"Note about pruner: keep this real status"}`, 5},
		{"ep-cur", "tc-legacy", "tool-call", "tool", string(legacyPayload), 6},
		{"ep-old", "u-stale", "message", "user", `{"text":"old epoch item"}`, 1},
	}
	for _, r := range seedRows {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO chat_items (
				session_id, epoch, item_id, ordinal, revision, sequence,
				kind, role, lifecycle_state, payload_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, 1, ?, ?, ?, 'completed', ?, ?, ?)`,
			"s-maint", r.epoch, r.id, r.seq, r.seq, r.kind, r.role, r.payload, nowRaw, nowRaw,
		); err != nil {
			t.Fatalf("seed item %s: %v", r.id, err)
		}
	}

	rep, err := RunIdleDBMaintenance(ctx, db)
	if err != nil {
		t.Fatalf("RunIdleDBMaintenance(1): %v", err)
	}
	if rep.Skipped || rep.PrunerDeleted != 2 || rep.StaleEpochDeleted != 1 || rep.ToolsCompacted != 1 || rep.BytesSaved <= 0 {
		t.Fatalf("unexpected maintenance report: %+v", rep)
	}

	var keptCount int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_items WHERE session_id = 's-maint' AND item_id IN ('u-keep', 'a-keep', 'st-real', 'tc-legacy')`,
	).Scan(&keptCount); err != nil || keptCount != 4 {
		t.Fatalf("normal items kept = (%d, %v), want 4", keptCount, err)
	}
	var goneCount int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_items WHERE session_id = 's-maint' AND item_id IN ('st-pruner-1', 'st-pruner-2', 'u-stale')`,
	).Scan(&goneCount); err != nil || goneCount != 0 {
		t.Fatalf("cleaned items remaining = (%d, %v), want 0", goneCount, err)
	}

	var compactedPayload string
	if err := db.QueryRowContext(ctx,
		`SELECT payload_json FROM chat_items WHERE session_id = 's-maint' AND epoch = 'ep-cur' AND item_id = 'tc-legacy'`,
	).Scan(&compactedPayload); err != nil {
		t.Fatalf("read compacted payload: %v", err)
	}
	if len(compactedPayload) >= 12*1024 || !strings.Contains(compactedPayload, `"custom_tag":"preserve-me"`) ||
		!strings.Contains(compactedPayload, `"output_truncated":true`) {
		t.Fatalf("compacted legacy tool payload invalid: len=%d body=%s", len(compactedPayload), compactedPayload)
	}
	fullBlob, err := jst.ReadItemOutputBlob(ctx, "s-maint", "ep-cur", "tc-legacy")
	if err != nil || string(fullBlob) != bigOut {
		t.Fatalf("spilled output_blob round-trip failed: err=%v len=%d want=%d", err, len(fullBlob), len(bigOut))
	}

	var idxExists int
	_ = db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_chat_items_sequence'`,
	).Scan(&idxExists)
	if idxExists != 0 {
		t.Fatalf("redundant idx_chat_items_sequence still exists")
	}

	var integrity string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check;`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("PRAGMA integrity_check = (%q, %v), want ok", integrity, err)
	}
	var userVer int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&userVer); err != nil || userVer != 1 {
		t.Fatalf("PRAGMA user_version = (%d, %v), want 1", userVer, err)
	}

	rep2, err := RunIdleDBMaintenance(ctx, db)
	if err != nil || !rep2.Skipped {
		t.Fatalf("second RunIdleDBMaintenance = (%+v, %v), want Skipped=true", rep2, err)
	}
}

type titleSyncFakeSession struct {
	id         string
	cfg        adapters.SessionConfig
	mu         sync.Mutex
	setTitles  []string
	onSetTitle func(title string) error
}

func (f *titleSyncFakeSession) SessionID() string                                      { return f.id }
func (f *titleSyncFakeSession) Send(_ context.Context, _ adapters.PromptRequest) error { return nil }
func (f *titleSyncFakeSession) Interrupt(_ context.Context) error                      { return nil }
func (f *titleSyncFakeSession) SetModel(_ context.Context, _, _ string) error          { return nil }
func (f *titleSyncFakeSession) SetPermissionMode(_ context.Context, _ adapters.PermissionMode) error {
	return nil
}
func (f *titleSyncFakeSession) Close(_ context.Context) error { return nil }
func (f *titleSyncFakeSession) SetTitle(_ context.Context, title string) error {
	f.mu.Lock()
	f.setTitles = append(f.setTitles, title)
	fn := f.onSetTitle
	f.mu.Unlock()
	if fn != nil {
		return fn(title)
	}
	return nil
}

type titleSyncFakeAdapter struct {
	openFn func(cfg adapters.SessionConfig) adapters.LiveSession
}

func (a *titleSyncFakeAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "title-fake", Provider: "codex"}
}
func (a *titleSyncFakeAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}
func (a *titleSyncFakeAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(cfg), nil
}

func TestBidirectionalSessionTitleSyncAndUserProtection(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	if _, err := db.ExecContext(ctx, `
		CREATE TABLE chat_session_options (
			session_id TEXT PRIMARY KEY,
			model TEXT NOT NULL DEFAULT '',
			effort TEXT NOT NULL DEFAULT '',
			fast INTEGER NOT NULL DEFAULT 0 CHECK (fast IN (0, 1)),
			plan_steps_json TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		) WITHOUT ROWID;`); err != nil {
		t.Fatalf("seed legacy chat_session_options: %v", err)
	}

	var fakeLive *titleSyncFakeSession
	var hookMu sync.Mutex
	var hookCalls []string
	var wireMu sync.Mutex
	var titleWires []chatjournal.WireEvent

	var svc *Service
	var err error
	svc, err = NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     t.TempDir(),
		EnableLiveAdapters: true,
		AdapterFactory: func(_ string) (adapters.Adapter, error) {
			return &titleSyncFakeAdapter{
				openFn: func(cfg adapters.SessionConfig) adapters.LiveSession {
					fakeLive = &titleSyncFakeSession{
						id:  "prov-title-1",
						cfg: cfg,
						onSetTitle: func(title string) error {
							svc.sendMu.Lock()
							svc.sendMu.Unlock()
							return nil
						},
					}
					return fakeLive
				},
			}, nil
		},
		OnSessionTitleChanged: func(sessionID, title, source string) {
			hookMu.Lock()
			hookCalls = append(hookCalls, fmt.Sprintf("%s|%s|%s", sessionID, title, source))
			hookMu.Unlock()
		},
		EmitWireEvent: func(_ string, ev chatjournal.WireEvent) {
			if ev.Type == chatjournal.WireEventSessionTitle {
				wireMu.Lock()
				titleWires = append(titleWires, ev)
				wireMu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	workDir := t.TempDir()
	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-title-1", WorkspaceDir: workDir, ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-title-1", Text: "hello"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if svc.hasActiveLiveSession("s-title-1") && fakeLive != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if fakeLive == nil {
		t.Fatal("timed out waiting for live session")
	}

	fakeLive.cfg.OnEvent(adapters.SessionEvent{
		Kind:      adapters.EventTitle,
		SessionID: fakeLive.id,
		Detail:    "Harness Default Title",
	})
	snap, err := svc.GetSession(ctx, "s-title-1")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if snap.Session.Title != "Harness Default Title" {
		t.Fatalf("title after EventTitle = %q, want Harness Default Title", snap.Session.Title)
	}
	if opts := svc.loadSessionOptions(ctx, "s-title-1"); opts.TitleSource != "harness" {
		t.Fatalf("title_source = %q, want harness", opts.TitleSource)
	}

	userTitle := "User Custom Title"
	snap, err = svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-title-1",
		Title:     &userTitle,
	})
	if err != nil {
		t.Fatalf("UpdateSessionOptions rename: %v", err)
	}
	if snap.Session.Title != "User Custom Title" {
		t.Fatalf("title after user rename = %q, want User Custom Title", snap.Session.Title)
	}
	if opts := svc.loadSessionOptions(ctx, "s-title-1"); opts.TitleSource != "user" {
		t.Fatalf("title_source after user rename = %q, want user", opts.TitleSource)
	}
	fakeLive.mu.Lock()
	synced := slices.Clone(fakeLive.setTitles)
	fakeLive.mu.Unlock()
	if !slices.Equal(synced, []string{"User Custom Title"}) {
		t.Fatalf("live SetTitle calls = %v, want [User Custom Title]", synced)
	}

	fakeLive.cfg.OnEvent(adapters.SessionEvent{
		Kind:      adapters.EventTitle,
		SessionID: fakeLive.id,
		Detail:    "Late Harness Override Attempt",
	})
	snap, err = svc.GetSession(ctx, "s-title-1")
	if err != nil {
		t.Fatalf("GetSession after late EventTitle: %v", err)
	}
	if snap.Session.Title != "User Custom Title" {
		t.Fatalf("late harness EventTitle overwrote user title: got %q", snap.Session.Title)
	}

	hookMu.Lock()
	gotHooks := slices.Clone(hookCalls)
	hookMu.Unlock()
	wantHooks := []string{
		"s-title-1|Harness Default Title|harness",
		"s-title-1|User Custom Title|user",
	}
	if !slices.Equal(gotHooks, wantHooks) {
		t.Fatalf("OnSessionTitleChanged hooks = %v, want %v", gotHooks, wantHooks)
	}

	wireMu.Lock()
	gotWires := slices.Clone(titleWires)
	wireMu.Unlock()
	if len(gotWires) != 2 ||
		gotWires[0].PayloadJSON != `{"title":"Harness Default Title","source":"harness"}` ||
		gotWires[1].PayloadJSON != `{"title":"User Custom Title","source":"user"}` {
		t.Fatalf("unexpected session_title wire events: %+v", gotWires)
	}

	claudeHome := filepath.Join(t.TempDir(), "claude-home")
	claudeWork := filepath.Join(t.TempDir(), "claude-proj")
	var encB strings.Builder
	for _, r := range strings.TrimRight(strings.ReplaceAll(claudeWork, `\`, "/"), "/") {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			encB.WriteRune(r)
		} else {
			encB.WriteByte('-')
		}
	}
	claudeProjDir := filepath.Join(claudeHome, "projects", encB.String())
	if err := os.MkdirAll(claudeProjDir, 0o755); err != nil {
		t.Fatalf("MkdirAll claude: %v", err)
	}
	claudeFile := filepath.Join(claudeProjDir, "cl-off-1.jsonl")
	if err := os.WriteFile(claudeFile, []byte("{\"type\":\"user\"}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile claude: %v", err)
	}
	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-claude-off", WorkspaceDir: claudeWork, ProviderKind: "claude",
		ProviderSessionID: "cl-off-1", AccountHome: claudeHome,
	}); err != nil {
		t.Fatalf("CreateSession claude offline: %v", err)
	}
	clTitle := "Offline Claude Title"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-claude-off", Title: &clTitle,
	}); err != nil {
		t.Fatalf("UpdateSessionOptions claude offline: %v", err)
	}
	clRaw, _ := os.ReadFile(claudeFile)
	if !strings.Contains(string(clRaw), `"customTitle":"Offline Claude Title"`) {
		t.Fatalf("offline claude jsonl missing customTitle: %s", string(clRaw))
	}

	piFile := filepath.Join(t.TempDir(), "pi-off-1.jsonl")
	if err := os.WriteFile(piFile, []byte("{\"type\":\"session\",\"id\":\"r0\"}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile pi: %v", err)
	}
	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID: "s-pi-off", WorkspaceDir: t.TempDir(), ProviderKind: "pi", ProviderSessionID: piFile,
	}); err != nil {
		t.Fatalf("CreateSession pi offline: %v", err)
	}
	piTitle := "Offline Pi Title"
	if _, err := svc.UpdateSessionOptions(ctx, UpdateSessionOptionsRequest{
		SessionID: "s-pi-off", Title: &piTitle,
	}); err != nil {
		t.Fatalf("UpdateSessionOptions pi offline: %v", err)
	}
	piRaw, _ := os.ReadFile(piFile)
	if !strings.Contains(string(piRaw), `"type":"session_info"`) ||
		!strings.Contains(string(piRaw), `"name":"Offline Pi Title"`) {
		t.Fatalf("offline pi jsonl missing session_info: %s", string(piRaw))
	}
}

func TestCrossDaemonSendQueuesWhileForeignOwnerActiveThenAutoDrainsOnRelease(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)

	const pid1 = 42001
	const pid2 = 42002
	isAlive := func(pid int) bool { return pid == pid1 || pid == pid2 }

	var allowDrain atomic.Bool
	allowDrain.Store(true)

	turn1Started := make(chan struct{}, 1)
	var onEventMu sync.Mutex
	var emitFn func(adapters.SessionEvent)
	var v1SendCount atomic.Int32

	svc1, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att1"),
		EnableLiveAdapters: true,
		OwnerPID:           pid1,
		IsProcessAlive:     isAlive,
		AllowQueueAutoDrain: func() bool {
			return allowDrain.Load()
		},
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, _ adapters.PromptRequest) error {
					v1SendCount.Add(1)
					onEventMu.Lock()
					emitFn = cfg.OnEvent
					onEventMu.Unlock()
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-xd-1"})
					select {
					case turn1Started <- struct{}{}:
					default:
					}
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService svc1: %v", err)
	}
	t.Cleanup(svc1.Close)

	if _, err := svc1.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-xdaemon",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc1.Send(ctx, SendRequest{
		SessionID: "s-xdaemon",
		MessageID: "m-xd-1",
		Text:      "turn 1 on old daemon",
	}); err != nil {
		t.Fatalf("Send turn1: %v", err)
	}
	select {
	case <-turn1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn1 start on svc1")
	}

	v2Delivered := make(chan string, 1)
	var v2SendCount atomic.Int32
	svc2, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att2"),
		EnableLiveAdapters: true,
		OwnerPID:           pid2,
		IsProcessAlive:     isAlive,
		AdapterFactory: func(string) (adapters.Adapter, error) {
			return &lifecycleScriptAdapter{
				sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
					v2SendCount.Add(1)
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-xd-2"})
					cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-xd-2"})
					select {
					case v2Delivered <- req.Text:
					default:
					}
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService svc2: %v", err)
	}
	t.Cleanup(svc2.Close)

	res2, err := svc2.Send(ctx, SendRequest{
		SessionID: "s-xdaemon",
		MessageID: "m-xd-2",
		Text:      "bot followup during handoff",
	})
	if err != nil {
		t.Fatalf("svc2.Send during foreign turn: %v", err)
	}
	if res2.Admission.Outcome != delivery.AdmissionQueued {
		t.Fatalf("expected AdmissionQueued while svc1 owns session, got %+v", res2.Admission)
	}
	if v2SendCount.Load() != 0 {
		t.Fatalf("svc2 dispatched immediately while svc1 still owns session")
	}

	allowDrain.Store(false)
	onEventMu.Lock()
	emit := emitFn
	onEventMu.Unlock()
	emit(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-xd-1"})

	select {
	case gotText := <-v2Delivered:
		if gotText != "bot followup during handoff" {
			t.Fatalf("svc2 delivered text = %q, want bot followup during handoff", gotText)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for svc2 foreign queue watcher to drain queued message")
	}
	if v1SendCount.Load() != 1 || v2SendCount.Load() != 1 {
		t.Fatalf("send counts = (v1=%d, v2=%d), want (1, 1)", v1SendCount.Load(), v2SendCount.Load())
	}
}

func TestSendEmitsImmediateUserWireEventForLiveSubscribers(t *testing.T) {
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
		ID:           "s-remote-user-wire",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	gotUser := make(chan chatjournal.WireItem, 4)
	svc.SubscribeWire("s-remote-user-wire", "desktop-sub", func(ev chatjournal.WireEvent) bool {
		for _, it := range ev.Items {
			if it.Kind == chatjournal.ItemKindMessage && it.Role == "user" {
				gotUser <- it
			}
		}
		return true
	})

	res, err := svc.Send(ctx, SendRequest{
		SessionID: "s-remote-user-wire",
		MessageID: "m-feishu-1",
		Text:      "hello from feishu",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if res.Admission.Outcome != delivery.AdmissionImmediate {
		t.Fatalf("expected immediate admission, got %+v", res.Admission)
	}
	select {
	case it := <-gotUser:
		if it.ItemID != "m-feishu-1" || it.Text != "hello from feishu" || it.LifecycleState != "completed" {
			t.Fatalf("unexpected user wire item: %+v", it)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for immediate user WireItem from Service.Send")
	}
}

func TestExternalTranscriptCatchUpOnHistoryPageAndSend(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	rootDir := t.TempDir()
	provSID := "conv-ext-sync-1"
	logsDir := filepath.Join(rootDir, "antigravity-cli", "brain", provSID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	trPath := filepath.Join(logsDir, "transcript.jsonl")
	fullPath := filepath.Join(logsDir, "transcript_full.jsonl")

	writeLines := func(path string, lines []string) {
		t.Helper()
		content := strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	t0 := time.Date(2026, 12, 29, 22, 50, 0, 0, time.UTC)
	initialShort := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T22:40:00Z","content":"<USER_REQUEST>prior compacted summary</USER_REQUEST>"}`,
		`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T22:50:00Z","content":"<USER_REQUEST>继续</USER_REQUEST>"}`,
		`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T22:50:10Z","content":"第一次回复完成"}`,
		`{"step_index":12,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T22:55:00Z","content":"<USER_REQUEST>继续</USER_REQUEST>"}`,
		`{"step_index":13,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T22:55:02Z","thinking":"check status",` +
			`"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"git status\""}}]}`,
		`{"step_index":14,"source":"MODEL","type":"GENERIC","status":"DONE",` +
			`"created_at":"2026-12-29T22:55:05Z",` +
			`"content":"Created At: 2026-12-29T22:55:05Z\nOn branch main\nnothing to commit"}`,
		`{"step_index":15,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T22:55:08Z","content":"truncated...","truncated_fields":["content"]}`,
		`{not valid json line`,
	}
	fullLines := []string{
		`{"step_index":15,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T22:55:08Z","content":"来自外部 agy --hub 的完整回复内容"}`,
	}
	writeLines(trPath, initialShort)
	writeLines(fullPath, fullLines)

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		RevertProvider: func(context.Context, checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
			return checkpoints.RewindProviderOutcome{OK: true}, nil
		},
		ResolveExternalTranscript: func(_ context.Context, sess chatjournal.Session) (string, error) {
			if sess.ProviderSessionID == provSID {
				return trPath, nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	snap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:                "s-ext-sync",
		WorkspaceDir:      t.TempDir(),
		ProviderKind:      "antigravity",
		ProviderSessionID: provSID,
		AccountHome:       rootDir,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	epoch := snap.State.Epoch
	seedItems := []chatjournal.Item{
		{
			SessionID: "s-ext-sync", Epoch: epoch, ItemID: "u-1", Ordinal: 1, Sequence: 1,
			TurnItemID: "turn-u-1", Kind: chatjournal.ItemKindMessage, Role: "user",
			LifecycleState: "completed", PayloadJSON: `{"text":"继续"}`, CreatedAt: t0, UpdatedAt: t0,
		},
		{
			SessionID: "s-ext-sync", Epoch: epoch, ItemID: "asst-1", Ordinal: 2, Sequence: 2,
			TurnItemID: "turn-u-1", Kind: chatjournal.ItemKindMessage, Role: "assistant",
			LifecycleState: "completed", PayloadJSON: `{"text":"第一次回复完成"}`,
			CreatedAt: t0.Add(10 * time.Second), UpdatedAt: t0.Add(10 * time.Second),
		},
	}
	if err := svc.journal.UpsertItems(ctx, seedItems); err != nil {
		t.Fatalf("seed UpsertItems: %v", err)
	}

	page1, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-ext-sync"})
	if err != nil {
		t.Fatalf("HistoryPage 1: %v", err)
	}
	var userTexts, asstTexts, thinkTexts []string
	var toolOutputs []string
	var toolNames []string
	for _, it := range page1.Items {
		switch {
		case it.Kind == chatjournal.ItemKindMessage && it.Role == "user":
			userTexts = append(userTexts, extractJSONPayloadText(it.PayloadJSON))
		case it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant":
			asstTexts = append(asstTexts, extractJSONPayloadText(it.PayloadJSON))
		case it.Kind == chatjournal.ItemKindMessage && it.Role == "reasoning":
			thinkTexts = append(thinkTexts, extractJSONPayloadText(it.PayloadJSON))
		case it.Kind == chatjournal.ItemKindToolCall:
			var tp struct {
				ToolName string `json:"tool_name"`
				Output   string `json:"output"`
			}
			_ = json.Unmarshal([]byte(it.PayloadJSON), &tp)
			toolNames = append(toolNames, tp.ToolName)
			toolOutputs = append(toolOutputs, tp.Output)
		}
	}
	if len(userTexts) != 2 || userTexts[0] != "继续" || userTexts[1] != "继续" {
		t.Fatalf("userTexts = %v, want [继续, 继续] (second external turn with identical prompt must be caught up)", userTexts)
	}
	if len(asstTexts) != 2 || asstTexts[0] != "第一次回复完成" || asstTexts[1] != "来自外部 agy --hub 的完整回复内容" {
		t.Fatalf("asstTexts = %v, want full enriched external assistant reply without duplicate", asstTexts)
	}
	if len(thinkTexts) != 1 || thinkTexts[0] != "check status" {
		t.Fatalf("thinkTexts = %v, want [check status]", thinkTexts)
	}
	if len(toolNames) != 1 || toolNames[0] != "run_command" || !strings.Contains(toolOutputs[0], "nothing to commit") {
		t.Fatalf("tools = names:%v outputs:%v, want paired run_command output", toolNames, toolOutputs)
	}

	page2, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-ext-sync"})
	if err != nil {
		t.Fatalf("HistoryPage 2: %v", err)
	}
	if len(page2.Items) != len(page1.Items) || page2.HeadCursor.Sequence != page1.HeadCursor.Sequence {
		t.Fatalf("second HistoryPage was not idempotent: items %d->%d seq %d->%d",
			len(page1.Items), len(page2.Items), page1.HeadCursor.Sequence, page2.HeadCursor.Sequence)
	}

	extTurn2 := append(initialShort,
		`{"step_index":16,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",`+
			`"created_at":"2026-12-29T22:56:00Z","content":"<USER_REQUEST>外部补充问题</USER_REQUEST>"}`,
		`{"step_index":17,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",`+
			`"created_at":"2026-12-29T22:56:05Z","content":"外部补充回答"}`,
	)
	writeLines(trPath, extTurn2)

	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-ext-sync",
		MessageID: "u-neowarp-next",
		Text:      "回到 NeoWarp 继续问",
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	page3, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-ext-sync"})
	if err != nil {
		t.Fatalf("HistoryPage 3: %v", err)
	}
	var orderedUsers []string
	for _, it := range page3.Items {
		if it.Kind == chatjournal.ItemKindMessage && it.Role == "user" {
			orderedUsers = append(orderedUsers, extractJSONPayloadText(it.PayloadJSON))
		}
	}
	wantUsers := []string{"继续", "继续", "外部补充问题", "回到 NeoWarp 继续问"}
	if !slices.Equal(orderedUsers, wantUsers) {
		t.Fatalf("orderedUsers = %v, want %v", orderedUsers, wantUsers)
	}
}

func TestExternalTranscriptLiveSubscriberPollAndToolUpgrade(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	trPath := filepath.Join(t.TempDir(), "transcript.jsonl")
	provSID := "conv-ext-poll-1"

	writeLines := func(lines []string) {
		t.Helper()
		if err := os.WriteFile(trPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}
	}
	baseLines := []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T23:00:00Z","content":"<USER_REQUEST>hello</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T23:00:02Z","content":"world"}`,
	}
	writeLines(baseLines)

	svc, err := NewService(ServiceOptions{
		DB:                       db,
		AttachmentsDir:           filepath.Join(t.TempDir(), "att"),
		ExternalSyncPollInterval: 25 * time.Millisecond,
		ResolveExternalTranscript: func(_ context.Context, sess chatjournal.Session) (string, error) {
			if sess.ProviderSessionID == provSID {
				return trPath, nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	snap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:                "s-ext-poll",
		WorkspaceDir:      t.TempDir(),
		ProviderKind:      "antigravity",
		ProviderSessionID: provSID,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := svc.journal.UpsertItems(ctx, []chatjournal.Item{
		{
			SessionID: "s-ext-poll", Epoch: snap.State.Epoch, ItemID: "u-0", Ordinal: 1, Sequence: 1,
			TurnItemID: "turn-0", Kind: chatjournal.ItemKindMessage, Role: "user",
			LifecycleState: "completed", PayloadJSON: `{"text":"hello"}`,
		},
		{
			SessionID: "s-ext-poll", Epoch: snap.State.Epoch, ItemID: "a-0", Ordinal: 2, Sequence: 2,
			TurnItemID: "turn-0", Kind: chatjournal.ItemKindMessage, Role: "assistant",
			LifecycleState: "completed", PayloadJSON: `{"text":"world"}`,
		},
	}); err != nil {
		t.Fatalf("seed UpsertItems: %v", err)
	}

	wireCh := make(chan chatjournal.WireEvent, 32)
	unsub, _ := svc.SubscribeWireWithSnapshot("s-ext-poll", "sub-1", func(ev chatjournal.WireEvent) {
		wireCh <- ev
	})
	defer unsub()

	midTurn := append(slices.Clone(baseLines),
		`{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",`+
			`"created_at":"2026-12-29T23:01:00Z","content":"<USER_REQUEST>external live turn</USER_REQUEST>"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",`+
			`"created_at":"2026-12-29T23:01:01Z","tool_calls":[{"name":"read_file","args":{"Path":"\"README.md\""}}]}`,
	)
	writeLines(midTurn)

	wireDec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
	var runningToolID string
	deadline := time.After(3 * time.Second)
	for runningToolID == "" {
		select {
		case ev := <-wireCh:
			ev, _ = wireDec.Decode(ev)
			for _, it := range ev.Items {
				if it.Kind == chatjournal.ItemKindToolCall && it.ToolName == "read_file" && it.LifecycleState == "running" {
					runningToolID = it.ItemID
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for live external running tool call")
		}
	}

	doneTurn := append(slices.Clone(midTurn),
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-29T23:01:03Z","content":"README contents ok"}`,
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-29T23:01:05Z","content":"done reading"}`,
	)
	writeLines(doneTurn)

	gotCompletedTool := false
	gotFinalAsst := false
	deadline2 := time.After(3 * time.Second)
	for !gotCompletedTool || !gotFinalAsst {
		select {
		case ev := <-wireCh:
			ev, _ = wireDec.Decode(ev)
			for _, it := range ev.Items {
				if it.ItemID == runningToolID && it.LifecycleState == "completed" && strings.Contains(it.OutputHead, "README contents ok") {
					gotCompletedTool = true
				}
				if it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" && it.Text == "done reading" {
					gotFinalAsst = true
				}
			}
		case <-deadline2:
			t.Fatalf("timed out waiting for live tool upgrade / final reply (tool=%v asst=%v)", gotCompletedTool, gotFinalAsst)
		}
	}
}

func TestExternalTranscriptRewindBaselineSkipsRewoundTurns(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	trPath := filepath.Join(t.TempDir(), "transcript.jsonl")
	provSID := "conv-ext-rewind-1"

	writeLines := func(lines []string) {
		t.Helper()
		if err := os.WriteFile(trPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}
	}
	beforeRewind := []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T23:10:00Z","content":"<USER_REQUEST>turn one</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T23:10:02Z","content":"reply one"}`,
		`{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T23:11:00Z","content":"<USER_REQUEST>turn two rewound</USER_REQUEST>"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T23:11:02Z","content":"reply two rewound"}`,
	}
	writeLines(beforeRewind)

	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		RevertProvider: func(context.Context, checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
			return checkpoints.RewindProviderOutcome{OK: true}, nil
		},
		ResolveExternalTranscript: func(_ context.Context, sess chatjournal.Session) (string, error) {
			if sess.ProviderSessionID == provSID {
				return trPath, nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	snap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:                "s-ext-rewind",
		WorkspaceDir:      t.TempDir(),
		ProviderKind:      "antigravity",
		ProviderSessionID: provSID,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	ep := snap.State.Epoch
	if err := svc.journal.UpsertItems(ctx, []chatjournal.Item{
		{
			SessionID: "s-ext-rewind", Epoch: ep, ItemID: "u-1", Ordinal: 1, Sequence: 1,
			TurnItemID: "t-1", Kind: chatjournal.ItemKindMessage, Role: "user",
			LifecycleState: "completed", PayloadJSON: `{"text":"turn one"}`,
		},
		{
			SessionID: "s-ext-rewind", Epoch: ep, ItemID: "a-1", Ordinal: 2, Sequence: 2,
			TurnItemID: "t-1", Kind: chatjournal.ItemKindMessage, Role: "assistant",
			LifecycleState: "completed", PayloadJSON: `{"text":"reply one"}`,
		},
		{
			SessionID: "s-ext-rewind", Epoch: ep, ItemID: "u-2", Ordinal: 3, Sequence: 3,
			TurnItemID: "t-2", Kind: chatjournal.ItemKindMessage, Role: "user",
			LifecycleState: "completed", PayloadJSON: `{"text":"turn two rewound"}`,
		},
		{
			SessionID: "s-ext-rewind", Epoch: ep, ItemID: "a-2", Ordinal: 4, Sequence: 4,
			TurnItemID: "t-2", Kind: chatjournal.ItemKindMessage, Role: "assistant",
			LifecycleState: "completed", PayloadJSON: `{"text":"reply two rewound"}`,
		},
	}); err != nil {
		t.Fatalf("seed UpsertItems: %v", err)
	}

	if _, err := svc.RewindSession(ctx, RewindRequest{
		SessionID: "s-ext-rewind",
		ItemID:    "u-2",
	}); err != nil {
		t.Fatalf("RewindSession: %v", err)
	}

	pageAfterRewind, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-ext-rewind"})
	if err != nil {
		t.Fatalf("HistoryPage after rewind: %v", err)
	}
	for _, it := range pageAfterRewind.Items {
		if strings.Contains(it.PayloadJSON, "rewound") {
			t.Fatalf("rewound item unexpectedly re-imported: %+v", it)
		}
	}

	afterRewind := append(slices.Clone(beforeRewind),
		`{"step_index":5,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",`+
			`"created_at":"2026-12-29T23:12:00Z","content":"<USER_REQUEST>turn after rewind</USER_REQUEST>"}`,
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",`+
			`"created_at":"2026-12-29T23:12:02Z","content":"reply after rewind"}`,
	)
	writeLines(afterRewind)

	pagePostExt, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-ext-rewind"})
	if err != nil {
		t.Fatalf("HistoryPage post external: %v", err)
	}
	foundNew := false
	for _, it := range pagePostExt.Items {
		if strings.Contains(it.PayloadJSON, "rewound") {
			t.Fatalf("rewound item leaked after post-rewind sync: %+v", it)
		}
		if it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" &&
			extractJSONPayloadText(it.PayloadJSON) == "reply after rewind" {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatal("expected post-rewind external reply to be synced")
	}
}

func TestExternalTranscriptMultiHarnessAccountHomeDiscovery(t *testing.T) {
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

	workDir := t.TempDir()
	baseHome := t.TempDir()

	cpHome := filepath.Join(baseHome, "copilot-acct")
	cpFile := filepath.Join(cpHome, "session-state", "cp-ext-1", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(cpFile), 0o755); err != nil {
		t.Fatal(err)
	}
	cpLines := strings.Join([]string{
		`{"type":"user.message","id":"c1","timestamp":"2026-12-29T23:20:00Z","data":{"content":"copilot first"}}`,
		`{"type":"assistant.message","id":"c2","timestamp":"2026-12-29T23:20:01Z","data":{"content":"copilot r1"}}`,
		`{"type":"user.message","id":"c3","timestamp":"2026-12-29T23:21:00Z","data":{"content":"copilot ext"}}`,
		`{"type":"assistant.message","id":"c4","timestamp":"2026-12-29T23:21:02Z","data":{"content":"copilot ext reply"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(cpFile, []byte(cpLines), 0o600); err != nil {
		t.Fatal(err)
	}

	gkHome := filepath.Join(baseHome, "grok-acct")
	gkFile := filepath.Join(gkHome, "sessions", "proj-a", "gk-ext-1", "chat_history.jsonl")
	if err := os.MkdirAll(filepath.Dir(gkFile), 0o755); err != nil {
		t.Fatal(err)
	}
	gkLines := strings.Join([]string{
		`{"id":"g1","role":"user","timestamp":"2026-12-29T23:20:00Z","message":{"content":"grok first"}}`,
		`{"id":"g2","role":"assistant","timestamp":"2026-12-29T23:20:01Z","message":{"content":"grok r1"}}`,
		`{"id":"g3","role":"user","timestamp":"2026-12-29T23:21:00Z","message":{"content":"grok ext"}}`,
		`{"id":"g4","role":"assistant","timestamp":"2026-12-29T23:21:02Z","message":{"content":"grok ext reply"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(gkFile, []byte(gkLines), 0o600); err != nil {
		t.Fatal(err)
	}

	clHome := filepath.Join(baseHome, "claude-acct")
	var clEnc strings.Builder
	for _, r := range strings.TrimRight(strings.ReplaceAll(workDir, `\`, "/"), "/") {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			clEnc.WriteRune(r)
		} else {
			clEnc.WriteByte('-')
		}
	}
	clFile := filepath.Join(clHome, "projects", clEnc.String(), "cl-ext-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(clFile), 0o755); err != nil {
		t.Fatal(err)
	}
	workJSON, _ := json.Marshal(workDir)
	clLines := strings.Join([]string{
		`{"type":"user","sessionId":"cl-ext-1","cwd":` + string(workJSON) +
			`,"uuid":"u1","timestamp":"2026-12-29T23:20:00Z","message":{"role":"user","content":"claude first"}}`,
		`{"type":"assistant","sessionId":"cl-ext-1","cwd":` + string(workJSON) +
			`,"uuid":"a1","timestamp":"2026-12-29T23:20:01Z","message":{"role":"assistant","content":[{"type":"text","text":"claude r1"}]}}`,
		`{"type":"user","sessionId":"cl-ext-1","cwd":` + string(workJSON) +
			`,"uuid":"u2","timestamp":"2026-12-29T23:21:00Z","message":{"role":"user","content":"claude ext"}}`,
		`{"type":"assistant","sessionId":"cl-ext-1","cwd":` + string(workJSON) +
			`,"uuid":"a2","timestamp":"2026-12-29T23:21:02Z","message":{"role":"assistant","content":[{"type":"text","text":"claude ext reply"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(clFile, []byte(clLines), 0o600); err != nil {
		t.Fatal(err)
	}

	cxHome := filepath.Join(baseHome, "codex-acct")
	cxFile := filepath.Join(cxHome, "sessions", "2026", "12", "29", "rollout-2026-12-29T23-20-00-cx-ext-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(cxFile), 0o755); err != nil {
		t.Fatal(err)
	}
	cxLines := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-29T23:20:00Z",` +
			`"payload":{"id":"cx-ext-1","cwd":` + string(workJSON) + `,"timestamp":"2026-12-29T23:20:00Z"}}`,
		`{"type":"event_msg","timestamp":"2026-12-29T23:20:01Z","payload":{"type":"user_message","message":"codex first"}}`,
		`{"type":"response_item","timestamp":"2026-12-29T23:20:02Z",` +
			`"payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"codex r1"}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-29T23:21:00Z","payload":{"type":"user_message","message":"codex ext"}}`,
		`{"type":"response_item","timestamp":"2026-12-29T23:21:02Z",` +
			`"payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"codex ext reply"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(cxFile, []byte(cxLines), 0o600); err != nil {
		t.Fatal(err)
	}

	ompHome := filepath.Join(baseHome, "omp-acct")
	ompFile := filepath.Join(ompHome, "sessions", "--proj--", "2026-12-29_omp-ext-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(ompFile), 0o755); err != nil {
		t.Fatal(err)
	}
	ompLines := strings.Join([]string{
		`{"type":"session","id":"omp-ext-1","cwd":` + string(workJSON) + `,"timestamp":"2026-12-29T23:20:00Z"}`,
		`{"type":"message","id":"o1","timestamp":"2026-12-29T23:20:01Z","message":{"role":"user","content":"omp first"}}`,
		`{"type":"message","id":"o2","timestamp":"2026-12-29T23:20:02Z","message":{"role":"assistant","content":"omp r1"}}`,
		`{"type":"message","id":"o3","timestamp":"2026-12-29T23:21:00Z","message":{"role":"user","content":"omp ext"}}`,
		`{"type":"message","id":"o4","timestamp":"2026-12-29T23:21:02Z","message":{"role":"assistant","content":"omp ext reply"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(ompFile, []byte(ompLines), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		sessID   string
		provider string
		provSID  string
		acctHome string
		seedUser string
		seedAsst string
		wantExt  string
	}{
		{"s-cp-ext", "copilot", "cp-ext-1", cpHome, "copilot first", "copilot r1", "copilot ext reply"},
		{"s-gk-ext", "grok", "gk-ext-1", gkHome, "grok first", "grok r1", "grok ext reply"},
		{"s-cl-ext", "claude", "cl-ext-1", clHome, "claude first", "claude r1", "claude ext reply"},
		{"s-cx-ext", "codex", "cx-ext-1", cxHome, "codex first", "codex r1", "codex ext reply"},
		{"s-omp-ext", "omp", "omp-ext-1", ompHome, "omp first", "omp r1", "omp ext reply"},
	}

	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			snap, err := svc.CreateSession(ctx, CreateSessionRequest{
				ID:                tc.sessID,
				WorkspaceDir:      workDir,
				ProviderKind:      tc.provider,
				ProviderSessionID: tc.provSID,
				AccountHome:       tc.acctHome,
			})
			if err != nil {
				t.Fatalf("CreateSession(%s): %v", tc.provider, err)
			}
			if err := svc.journal.UpsertItems(ctx, []chatjournal.Item{
				{
					SessionID: tc.sessID, Epoch: snap.State.Epoch, ItemID: "u-0", Ordinal: 1, Sequence: 1,
					TurnItemID: "t-0", Kind: chatjournal.ItemKindMessage, Role: "user",
					LifecycleState: "completed", PayloadJSON: `{"text":"` + tc.seedUser + `"}`,
				},
				{
					SessionID: tc.sessID, Epoch: snap.State.Epoch, ItemID: "a-0", Ordinal: 2, Sequence: 2,
					TurnItemID: "t-0", Kind: chatjournal.ItemKindMessage, Role: "assistant",
					LifecycleState: "completed", PayloadJSON: `{"text":"` + tc.seedAsst + `"}`,
				},
			}); err != nil {
				t.Fatalf("seed(%s): %v", tc.provider, err)
			}
			page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: tc.sessID})
			if err != nil {
				t.Fatalf("HistoryPage(%s): %v", tc.provider, err)
			}
			var assts []string
			for _, it := range page.Items {
				if it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" {
					assts = append(assts, extractJSONPayloadText(it.PayloadJSON))
				}
			}
			if !slices.Equal(assts, []string{tc.seedAsst, tc.wantExt}) {
				t.Fatalf("%s assistant texts = %v, want [%q, %q]", tc.provider, assts, tc.seedAsst, tc.wantExt)
			}
		})
	}
}

type replayScriptAdapter struct {
	openFn func(ctx context.Context, cfg adapters.SessionConfig) error
	sendFn func(ctx context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error
}

func (a *replayScriptAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "gemini", Provider: "gemini"}
}

func (a *replayScriptAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *replayScriptAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	if a.openFn != nil {
		if err := a.openFn(ctx, cfg); err != nil {
			return nil, err
		}
	}
	return &lifecycleScriptSession{cfg: cfg, sendFn: a.sendFn}, nil
}

func TestACPHistoryReplayShiftsPendingUserAndDeduplicates(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	promptDone := make(chan struct{}, 2)

	adp := &replayScriptAdapter{
		openFn: func(_ context.Context, cfg adapters.SessionConfig) error {
			if cfg.OnEvent != nil {
				cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventHistoryReplay,
					SessionID: cfg.SessionID,
					ReplayMessages: []adapters.HistoryReplayMessage{
						{
							ID:     "r-u1",
							Role:   "user",
							Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "initial neowarp prompt"}},
						},
						{
							ID:     "r-a1",
							Role:   "assistant",
							Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "initial neowarp reply"}},
						},
						{
							ID:     "r-u2",
							Role:   "user",
							Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "external cli prompt"}},
						},
						{
							ID:     "r-a2",
							Role:   "assistant",
							Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "external cli reply"}},
						},
					},
				})
			}
			return nil
		},
		sendFn: func(_ context.Context, cfg adapters.SessionConfig, req adapters.PromptRequest) error {
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, SessionID: cfg.SessionID, TurnID: "t-live"})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, SessionID: cfg.SessionID, Delta: "live reply to " + req.Text})
			cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, SessionID: cfg.SessionID, TurnID: "t-live"})
			promptDone <- struct{}{}
			return nil
		},
	}

	svc, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(t.TempDir(), "att"),
		EnableLiveAdapters: true,
		AdapterFactory: func(providerKind string) (adapters.Adapter, error) {
			return adp, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	snap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:                "s-acp-replay",
		WorkspaceDir:      t.TempDir(),
		ProviderKind:      "gemini",
		ProviderSessionID: "gem-prov-1",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := svc.journal.UpsertItems(ctx, []chatjournal.Item{
		{
			SessionID: "s-acp-replay", Epoch: snap.State.Epoch, ItemID: "u-init", Ordinal: 1, Sequence: 1,
			TurnItemID: "t-init", Kind: chatjournal.ItemKindMessage, Role: "user",
			LifecycleState: "completed", PayloadJSON: `{"text":"initial neowarp prompt"}`,
		},
		{
			SessionID: "s-acp-replay", Epoch: snap.State.Epoch, ItemID: "a-init", Ordinal: 2, Sequence: 2,
			TurnItemID: "t-init", Kind: chatjournal.ItemKindMessage, Role: "assistant",
			LifecycleState: "completed", PayloadJSON: `{"text":"initial neowarp reply"}`,
		},
	}); err != nil {
		t.Fatalf("seed UpsertItems: %v", err)
	}

	var wireMu sync.Mutex
	var sawShiftedBatch bool
	svc.SubscribeWire("s-acp-replay", "sub-1", func(ev chatjournal.WireEvent) bool {
		if slices.Contains(ev.RemovedItemIDs, "u-next") {
			wireMu.Lock()
			sawShiftedBatch = true
			wireMu.Unlock()
		}
		return true
	})

	if _, err := svc.Send(ctx, SendRequest{
		SessionID: "s-acp-replay",
		MessageID: "u-next",
		Text:      "back in neowarp",
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-promptDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for live prompt completion")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && svc.IsSessionLiveRunning("s-acp-replay") {
		time.Sleep(15 * time.Millisecond)
	}

	wireMu.Lock()
	shifted := sawShiftedBatch
	wireMu.Unlock()
	if !shifted {
		t.Fatal("expected WireEventBatch to shift pending u-next below replayed external items")
	}

	page, err := svc.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-acp-replay"})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	var transcript []string
	for _, it := range page.Items {
		if it.Kind == chatjournal.ItemKindMessage && (it.Role == "user" || it.Role == "assistant") {
			transcript = append(transcript, it.Role+":"+extractJSONPayloadText(it.PayloadJSON))
		}
	}
	want := []string{
		"user:initial neowarp prompt",
		"assistant:initial neowarp reply",
		"user:external cli prompt",
		"assistant:external cli reply",
		"user:back in neowarp",
		"assistant:live reply to back in neowarp",
	}
	if !slices.Equal(transcript, want) {
		t.Fatalf("transcript order = %v, want %v", transcript, want)
	}

	added := svc.applyLiveHistoryReplay(ctx, "s-acp-replay", snap.State.Epoch, "gem-prov-1", "", []adapters.HistoryReplayMessage{
		{ID: "r-u1", Role: "user", Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "initial neowarp prompt"}}},
		{ID: "r-a1", Role: "assistant", Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "initial neowarp reply"}}},
		{ID: "r-u2", Role: "user", Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "external cli prompt"}}},
		{ID: "r-a2", Role: "assistant", Blocks: []adapters.HistoryReplayBlock{{Type: "text", Text: "external cli reply"}}},
	}, nil)
	if added != 0 {
		t.Fatalf("repeat replay added %d items, want 0", added)
	}
}

func TestExternalTranscriptUpdatesContextUsageOnGetSessionAndLivePoll(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	trPath := filepath.Join(t.TempDir(), "transcript.jsonl")
	provSID := "conv-ext-usage-1"

	writeLines := func(lines []string) {
		t.Helper()
		if err := os.WriteFile(trPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}
	}
	baseLines := []string{
		`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T23:30:00Z","content":"<USER_REQUEST>turn 1</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T23:30:02Z","content":"reply 1",` +
			`"input_tokens":1000,"cache_read_tokens":50000,"output_tokens":500}`,
		`{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",` +
			`"created_at":"2026-12-29T23:31:00Z","content":"<USER_REQUEST>external turn 2</USER_REQUEST>"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"created_at":"2026-12-29T23:31:05Z","content":"external reply 2",` +
			`"input_tokens":4000,"cache_read_tokens":120000,"output_tokens":1000}`,
	}
	writeLines(baseLines)

	svc, err := NewService(ServiceOptions{
		DB:                       db,
		AttachmentsDir:           filepath.Join(t.TempDir(), "att"),
		ExternalSyncPollInterval: 25 * time.Millisecond,
		ResolveExternalTranscript: func(_ context.Context, sess chatjournal.Session) (string, error) {
			if sess.ProviderSessionID == provSID {
				return trPath, nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	snap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:                "s-ext-usage",
		WorkspaceDir:      t.TempDir(),
		ProviderKind:      "antigravity",
		ProviderSessionID: provSID,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := svc.journal.UpsertItems(ctx, []chatjournal.Item{
		{
			SessionID: "s-ext-usage", Epoch: snap.State.Epoch, ItemID: "u-1", Ordinal: 1, Sequence: 1,
			TurnItemID: "t-1", Kind: chatjournal.ItemKindMessage, Role: "user",
			LifecycleState: "completed", PayloadJSON: `{"text":"turn 1"}`,
		},
		{
			SessionID: "s-ext-usage", Epoch: snap.State.Epoch, ItemID: "a-1", Ordinal: 2, Sequence: 2,
			TurnItemID: "t-1", Kind: chatjournal.ItemKindMessage, Role: "assistant",
			LifecycleState: "completed", PayloadJSON: `{"text":"reply 1"}`,
		},
	}); err != nil {
		t.Fatalf("seed UpsertItems: %v", err)
	}
	prevUsage := `{"input_tokens":1000,"cache_read_tokens":50000,"output_tokens":500,"total_tokens":51500,` +
		`"context_window":512000,"instructions_tokens":20000,"conversation_tokens":31500,` +
		`"session_input_tokens":10000,"session_cache_read_tokens":500000,"session_output_tokens":5000}`
	if _, err := db.ExecContext(
		ctx, `UPDATE chat_state SET context_usage_json = ? WHERE session_id = ?`, prevUsage, "s-ext-usage",
	); err != nil {
		t.Fatalf("seed context_usage_json: %v", err)
	}

	gotSnap, err := svc.GetSession(ctx, "s-ext-usage")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if gotSnap.ContextUsage == nil {
		t.Fatal("expected updated ContextUsage on GetSession")
	}
	u := gotSnap.ContextUsage
	if u.TotalTokens != 125000 || u.ContextWindow != 512000 || u.InstructionsTokens != 20000 || u.ConversationTokens != 105000 {
		t.Fatalf("unexpected context popover breakdown: %+v", u)
	}
	if u.SessionInputTokens != 14000 || u.SessionCacheReadTokens != 620000 || u.SessionOutputTokens != 6000 {
		t.Fatalf("unexpected cumulative session totals: %+v", u)
	}
	if !u.HasCacheHitPct || u.CacheHitPct < 96.0 || u.CacheHitPct > 97.0 {
		t.Fatalf("unexpected cache hit pct: %+v", u)
	}

	gotSnap2, err := svc.GetSession(ctx, "s-ext-usage")
	if err != nil {
		t.Fatalf("GetSession 2: %v", err)
	}
	if gotSnap2.ContextUsage.SessionInputTokens != 14000 || gotSnap2.ContextUsage.SessionOutputTokens != 6000 {
		t.Fatalf("repeat GetSession double-counted session totals: %+v", gotSnap2.ContextUsage)
	}

	wireCh := make(chan chatjournal.WireEvent, 16)
	unsub, _ := svc.SubscribeWireWithSnapshot("s-ext-usage", "sub-usage", func(ev chatjournal.WireEvent) {
		wireCh <- ev
	})
	defer unsub()

	nextLines := append(slices.Clone(baseLines),
		`{"step_index":5,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE",`+
			`"created_at":"2026-12-29T23:32:00Z","content":"<USER_REQUEST>external turn 3</USER_REQUEST>"}`,
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",`+
			`"created_at":"2026-12-29T23:32:04Z","content":"external reply 3",`+
			`"input_tokens":2000,"cache_read_tokens":180000,"output_tokens":800}`,
	)
	writeLines(nextLines)

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-wireCh:
			if strings.Contains(ev.ContextUsageJSON, `"total_tokens":182800`) &&
				strings.Contains(ev.ContextUsageJSON, `"session_output_tokens":6800`) {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for live WireEvent with updated ContextUsageJSON")
		}
	}
}

func TestStreamEvictionCleansCommittedMetaAndPreservesConcurrentDelta(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "evict.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()
	if _, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-evict",
		WorkspaceDir: "/repo",
		ProviderKind: "codex",
		Epoch:        "ep-1",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	var (
		mu             sync.Mutex
		injected       bool
		sawSecondChunk bool
	)
	svc.SubscribeWire("s-evict", "sub-1", func(ev chatjournal.WireEvent) bool {
		for _, it := range ev.Items {
			if it.ItemID == "item-0" {
				mu.Lock()
				doInject := !injected
				if doInject {
					injected = true
				}
				if strings.Contains(it.Text, "second") || (it.TextAppend != nil && strings.Contains(it.TextAppend.Text, "second")) {
					sawSecondChunk = true
				}
				mu.Unlock()
				if doInject {
					_ = svc.PublishDelta(ctx, "s-evict", "ep-1", "item-0", chatjournal.ItemKindMessage, "assistant", "t-1", " second")
				}
			}
		}
		return true
	})

	for i := 0; i <= chatjournal.MaxCoalescedStreams+4; i++ {
		id := fmt.Sprintf("item-%d", i)
		if err := svc.PublishDelta(ctx, "s-evict", "ep-1", id, chatjournal.ItemKindMessage, "assistant", "t-1", "first"); err != nil {
			t.Fatalf("PublishDelta(%s): %v", id, err)
		}
	}
	svc.FlushStream("s-evict")

	mu.Lock()
	gotSecond := sawSecondChunk
	mu.Unlock()
	if !gotSecond {
		t.Fatal("aborted eviction dropped meta for concurrently appended item-0")
	}

	st := svc.getOrCreateStream("s-evict", "ep-1")
	st.mu.Lock()
	_, hasEvicted := st.meta["item-1"]
	st.mu.Unlock()
	if hasEvicted {
		t.Fatal("expected committed eviction to delete st.meta for item-1")
	}
}

func TestLiveSubagentStatusPreservesAliasAndNameOnCompletion(t *testing.T) {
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
		ID:           "s-sub-meta",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "agy",
		Epoch:        "ep-1",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	entry := &liveSessionEntry{}
	turn1 := &liveTurnState{entry: entry, epoch: "ep-1", turnID: "turn-1", active: true}
	turn2 := &liveTurnState{entry: entry, epoch: "ep-1", turnID: "turn-2", active: false, finished: true}
	prodID := "286fc3b8-56d2-4d71-ab9a-2fd24b0e4e24"

	svc.handleLiveSubagentStatus(ctx, "s-sub-meta", turn1, adapters.SessionEvent{
		Kind:            adapters.EventTurnStarted,
		ItemID:          "call-sub-1",
		ProducerAgentID: prodID,
		Detail:          "Core Edge Plugins Simplifier",
	}, "running", "running")

	svc.handleLiveSubagentCompleted(ctx, "s-sub-meta", turn2, adapters.SessionEvent{
		Kind:            adapters.EventTurnCompleted,
		ProducerAgentID: prodID,
		StopReason:      "done",
	})

	page, err := svc.journal.ReadHistoryPage(ctx, "s-sub-meta", chatjournal.HistoryPageRequest{Epoch: "ep-1", Limit: 50})
	if err != nil {
		t.Fatalf("ReadHistoryPage: %v", err)
	}
	var gotPayload string
	for _, it := range page.Items {
		if it.ItemID == "sub-status:"+prodID {
			gotPayload = it.PayloadJSON
		}
	}
	if gotPayload == "" {
		t.Fatal("missing persisted sub-status item")
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(gotPayload), &parsed); err != nil {
		t.Fatalf("unmarshal payload %q: %v", gotPayload, err)
	}
	if parsed["subagent_status"] != "done" ||
		parsed["alias_id"] != "call-sub-1" ||
		parsed["name"] != "Core Edge Plugins Simplifier" {
		t.Fatalf("unexpected persisted sub-status payload: %+v", parsed)
	}
}

func TestHostedSessionHandoffPreservesInFlightToolsOrderAndTiming(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	db := openChatTestDB(t)
	ep, err := ipc.NamedEndpoint(dataDir, "agent-tool-handoff")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	var (
		mu      sync.Mutex
		onEvent func(adapters.SessionEvent)
	)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	rawWorkflowIn := json.RawMessage(`{"Description":"Delphi Idea-Spark","ScriptPath":"wf.py"}`)

	srv := agenthost.NewServer(agenthost.ServerConfig{
		Version:      "1.0.0",
		BinaryHash:   strings.Repeat("a", 64),
		Endpoint:     ep,
		GraceTimeout: 15 * time.Second,
		IdleTimeout:  15 * time.Second,
		AdapterFactory: func(_ string) (adapters.Adapter, error) {
			return &hostedRolloverAdapter{
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					mu.Lock()
					onEvent = cfg.OnEvent
					mu.Unlock()
					return &hostedRolloverSession{
						id:  "prov-tool-handoff",
						cfg: cfg,
						sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-wf-1"})
							cfg.OnEvent(adapters.SessionEvent{
								Kind:     adapters.EventToolStart,
								TurnID:   "t-wf-1",
								ItemID:   "call-wf-1",
								ToolName: "run_workflow",
								RawInput: rawWorkflowIn,
							})
							cfg.OnEvent(adapters.SessionEvent{
								Kind:   adapters.EventToolUpdate,
								TurnID: "t-wf-1",
								ItemID: "call-wf-1",
								Delta:  "step 1\n",
							})
							cfg.OnEvent(adapters.SessionEvent{
								Kind:   adapters.EventTextDelta,
								TurnID: "t-wf-1",
								Delta:  "progress note",
							})
							select {
							case started <- struct{}{}:
							default:
							}
							<-release
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	defer srv.Close()
	go func() { _ = srv.IPCServer().Serve(ctx, ln) }()

	mgr1 := agenthost.NewManager(agenthost.ManagerConfig{DataDir: dataDir, DefaultEndpoint: &ep})
	svc1, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(dataDir, "att"),
		EnableLiveAdapters: true,
		AgentHost:          mgr1,
		HandoffDataDir:     dataDir,
	})
	if err != nil {
		t.Fatalf("NewService v1: %v", err)
	}

	wsDir := filepath.Join(dataDir, "ws-wf")
	_ = os.MkdirAll(wsDir, 0o755)
	if _, err := svc1.CreateSession(ctx, CreateSessionRequest{ID: "s-wf", WorkspaceDir: wsDir, ProviderKind: "agy"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc1.Send(ctx, SendRequest{SessionID: "s-wf", MessageID: "m-wf-1", Text: "run wf"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for workflow turn start")
	}

	dl := time.Now().Add(3 * time.Second)
	var preTurnStart, preToolStart time.Time
	for time.Now().Before(dl) {
		if turn := svc1.currentLiveTurn("s-wf"); turn != nil {
			turn.mu.Lock()
			ts := turn.tools["call-wf-1"]
			seg := turn.activeText[""]
			if ts != nil && seg != nil && seg.buf.String() == "progress note" {
				preTurnStart = turn.startedAt
				preToolStart = ts.startedAt
				turn.mu.Unlock()
				break
			}
			turn.mu.Unlock()
		}
		time.Sleep(15 * time.Millisecond)
	}
	if preTurnStart.IsZero() || preToolStart.IsZero() {
		t.Fatal("in-flight tool and text segment were not live before hot-swap detach")
	}
	time.Sleep(25 * time.Millisecond)

	detached, err := svc1.DetachHostedSessionsForHotSwap(ctx)
	if err != nil || detached != 1 {
		t.Fatalf("DetachHostedSessionsForHotSwap = (%d, %v), want (1, nil)", detached, err)
	}
	svc1.Close()
	mgr1.Close()

	mgr2 := agenthost.NewManager(agenthost.ManagerConfig{DataDir: dataDir, DefaultEndpoint: &ep})
	defer mgr2.Close()
	svc2, err := NewService(ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(dataDir, "att"),
		EnableLiveAdapters: true,
		AgentHost:          mgr2,
		HandoffDataDir:     dataDir,
	})
	if err != nil {
		t.Fatalf("NewService v2: %v", err)
	}
	defer svc2.Close()

	wireCh := make(chan chatjournal.WireEvent, 32)
	unsub, snap := svc2.SubscribeWireWithSnapshot("s-wf", "sub-v2", func(ev chatjournal.WireEvent) {
		select {
		case wireCh <- ev:
		default:
		}
	})
	defer unsub()
	if snap == nil || !snap.TurnRunning {
		t.Fatalf("expected running LiveSnapshot after handoff, got %+v", snap)
	}
	if len(snap.Items) != 2 {
		t.Fatalf("expected 2 live items [tool, assistant], got %d: %+v", len(snap.Items), snap.Items)
	}
	toolItem := snap.Items[0]
	asstItem := snap.Items[1]
	if toolItem.Kind != chatjournal.ItemKindToolCall || toolItem.ItemID != "call-wf-1" ||
		toolItem.ToolName != "run_workflow" || toolItem.LifecycleState != "running" ||
		toolItem.OutputHead != "step 1\n" || !strings.Contains(string(toolItem.RawInput), "Delphi Idea-Spark") {
		t.Fatalf("restored tool snapshot mismatch: %+v", toolItem)
	}
	if gotToolStart := chatjournal.ParseTime(toolItem.CreatedAt); !gotToolStart.Equal(preToolStart) {
		t.Fatalf("restored tool CreatedAt = %v, want %v", gotToolStart, preToolStart)
	}
	if asstItem.Kind != chatjournal.ItemKindMessage || asstItem.Role != "assistant" || asstItem.Text != "progress note" {
		t.Fatalf("restored assistant snapshot mismatch: %+v", asstItem)
	}

	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
	mu.Lock()
	emit := onEvent
	mu.Unlock()
	emit(adapters.SessionEvent{
		Kind:   adapters.EventToolUpdate,
		TurnID: "t-wf-1",
		ItemID: "call-wf-1",
		Delta:  "step 2\n",
	})
	updateDL := time.After(3 * time.Second)
	gotToolDelta := false
	for !gotToolDelta {
		select {
		case ev := <-wireCh:
			decoded, derr := dec.Decode(ev)
			if derr != nil {
				t.Fatalf("Decode wire event: %v", derr)
			}
			for _, it := range decoded.Items {
				if it.ItemID == "call-wf-1" && it.OutputHead == "step 1\nstep 2\n" {
					if it.ToolName != "run_workflow" {
						t.Fatalf("post-handoff tool delta lost ToolName: %+v", it)
					}
					gotToolDelta = true
				}
			}
		case <-updateDL:
			t.Fatal("timed out waiting for post-handoff incremental tool update")
		}
	}

	emit(adapters.SessionEvent{
		Kind:   adapters.EventToolEnd,
		TurnID: "t-wf-1",
		ItemID: "call-wf-1",
	})
	emit(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-wf-1"})
	close(release)

	histDL := time.Now().Add(4 * time.Second)
	var toolRow, turnRow *chatjournal.Item
	for time.Now().Before(histDL) {
		page, perr := svc2.HistoryPage(ctx, HistoryPageRequest{SessionID: "s-wf", Limit: 50})
		if perr == nil {
			for i := range page.Items {
				it := &page.Items[i]
				if it.ItemID == "call-wf-1" && it.LifecycleState == "completed" {
					toolRow = it
				}
				if it.Kind == chatjournal.ItemKindTurn && it.LifecycleState == "completed" {
					turnRow = it
				}
			}
			if toolRow != nil && turnRow != nil {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if toolRow == nil || turnRow == nil {
		t.Fatalf("persisted tool/turn not completed after handoff: tool=%v turn=%v", toolRow != nil, turnRow != nil)
	}
	if !strings.Contains(toolRow.PayloadJSON, "Delphi Idea-Spark") || !strings.Contains(toolRow.PayloadJSON, `step 1\nstep 2\n`) {
		t.Fatalf("persisted tool lost pre-handoff input or output: %s", toolRow.PayloadJSON)
	}
	var turnPayload struct {
		StartedAt  string `json:"startedAt"`
		DurationMs int64  `json:"durationMs"`
	}
	if err := json.Unmarshal([]byte(turnRow.PayloadJSON), &turnPayload); err != nil {
		t.Fatalf("unmarshal turn payload: %v", err)
	}
	if gotStart := chatjournal.ParseTime(turnPayload.StartedAt); !gotStart.Equal(preTurnStart) {
		t.Fatalf("persisted turn startedAt = %v, want pre-handoff %v", gotStart, preTurnStart)
	}
	if turnPayload.DurationMs < 20 {
		t.Fatalf("persisted turn durationMs = %d, want >= 20", turnPayload.DurationMs)
	}
}
