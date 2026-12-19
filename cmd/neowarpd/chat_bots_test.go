package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"log/slog"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/groups"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/bots/items"
	"github.com/Rycen7822/NeoWarp/internal/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func attachTestIPCClient(
	t *testing.T,
	ctx context.Context,
	d *Daemon,
	onNotif func(method string, params json.RawMessage),
) *ipc.Client {
	t.Helper()
	serverSide, clientSide := net.Pipe()
	go func() {
		_ = d.server.ServeConn(ctx, serverSide)
	}()
	cli := ipc.NewClient(clientSide, ipc.ClientConfig{OnNotification: onNotif})
	t.Cleanup(func() {
		_ = cli.Close()
		_ = serverSide.Close()
	})
	if _, err := cli.Hello(ctx, "test-client", "0.1"); err != nil {
		t.Fatalf("ipc client Hello: %v", err)
	}
	return cli
}

func TestLazyChatAndBotsZeroOverheadAtStartup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var status rpcv1.DaemonStatusResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &status); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	if status.SchemaVersion < 3 {
		t.Fatalf("expected schema >= 3, got %d", status.SchemaVersion)
	}
	if d.lazyDB != nil || d.chatSvc != nil || d.botsSvc != nil {
		t.Fatal("chat/bots services and lazy DB must remain nil when unused")
	}

	var suspRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}, &suspRes); err != nil {
		t.Fatalf("bot.runtime.suspend while idle: %v", err)
	}
	if suspRes["suspended"] != true {
		t.Fatalf("expected suspended=true, got %+v", suspRes)
	}
	if d.lazyDB != nil || d.botsSvc != nil {
		t.Fatal("bot.runtime.suspend must not initialize botsSvc or lazyDB when already idle")
	}
}

func TestChatRPCsAndTopicSubscriptionFiltering(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	probe := catalog.ProbeFunc(func(_ context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
		return catalog.ProbeResult{
			DefaultModel: "gpt-5",
			Models:       []catalog.ModelInfo{{ID: "gpt-5", DisplayName: "GPT-5"}},
		}, nil
	})
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{CatalogProbe: probe},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	type chatNotif struct {
		SessionID string                `json:"session_id"`
		Event     chatjournal.WireEvent `json:"event"`
	}
	var subMu sync.Mutex
	var subEvents []chatNotif
	subCh := make(chan chatNotif, 16)
	subCli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodChatEvent {
			return
		}
		var n chatNotif
		if json.Unmarshal(params, &n) == nil {
			subMu.Lock()
			subEvents = append(subEvents, n)
			subMu.Unlock()
			subCh <- n
		}
	})

	var otherMu sync.Mutex
	var otherCount int
	otherCli := attachTestIPCClient(t, ctx, d, func(method string, _ json.RawMessage) {
		if method == rpcv1.MethodChatEvent {
			otherMu.Lock()
			otherCount++
			otherMu.Unlock()
		}
	})

	ws := t.TempDir()
	var created struct {
		Session chatjournal.Session `json:"session"`
		State   chatjournal.State   `json:"state"`
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "sess-1",
		"workspace_dir": ws,
		"provider_kind": "codex",
		"title":         "First Chat",
	}, &created); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if created.Session.ID != "sess-1" || created.State.Epoch == "" {
		t.Fatalf("unexpected created session: %+v", created)
	}

	var listed struct {
		Sessions []chatjournal.Session `json:"sessions"`
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionList, map[string]any{"workspace_dir": ws}, &listed); err != nil {
		t.Fatalf("chat.session.list: %v", err)
	}
	if len(listed.Sessions) != 1 {
		t.Fatalf("len(sessions) = %d, want 1", len(listed.Sessions))
	}

	var sendRes struct {
		MessageID string                       `json:"message_id"`
		Admission delivery.SendAdmissionResult `json:"admission"`
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "sess-1",
		"message_id": "m-1",
		"text":       "hello world",
	}, &sendRes); err != nil {
		t.Fatalf("chat.session.send immediate: %v", err)
	}
	if sendRes.Admission.Outcome != delivery.AdmissionImmediate {
		t.Fatalf("expected immediate admission, got %+v", sendRes.Admission)
	}

	var page chatjournal.HistoryPage
	if err := subCli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "sess-1"}, &page); err != nil {
		t.Fatalf("chat.history.page: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].ItemID != "m-1" {
		t.Fatalf("unexpected history page: %+v", page)
	}

	if err := subCli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "sess-1", "message_id": "q-1", "text": "queued 1", "force_queue": true,
	}, nil); err != nil {
		t.Fatalf("chat.session.send force_queue 1: %v", err)
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "sess-1", "message_id": "q-2", "text": "queued 2", "force_queue": true,
	}, nil); err != nil {
		t.Fatalf("chat.session.send force_queue 2: %v", err)
	}

	var qList struct {
		QueueRevision string               `json:"queue_revision"`
		Cards         []delivery.QueueCard `json:"cards"`
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": "sess-1"}, &qList); err != nil {
		t.Fatalf("chat.queue.list: %v", err)
	}
	if len(qList.Cards) != 2 || qList.QueueRevision == "" {
		t.Fatalf("unexpected queue list: %+v", qList)
	}

	if err := subCli.Call(ctx, rpcv1.MethodChatQueueEdit, map[string]any{
		"session_id": "sess-1", "message_id": "q-1", "text": "queued 1 edited",
	}, nil); err != nil {
		t.Fatalf("chat.queue.edit: %v", err)
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatQueueReorder, map[string]any{
		"session_id": "sess-1", "message_ids": []string{"q-2", "q-1"},
	}, nil); err != nil {
		t.Fatalf("chat.queue.reorder: %v", err)
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatQueueRemove, map[string]any{
		"session_id": "sess-1", "message_id": "q-2",
	}, nil); err != nil {
		t.Fatalf("chat.queue.remove: %v", err)
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": "sess-1"}, &qList); err != nil {
		t.Fatalf("chat.queue.list after mutate: %v", err)
	}
	if len(qList.Cards) != 1 || qList.Cards[0].MessageID != "q-1" {
		t.Fatalf("expected only q-1 remaining, got %+v", qList.Cards)
	}

	leaseKey := delivery.EditLeaseKey{OwnerID: "owner-1", CallerKey: "ui-1", EditID: "ed-1"}
	if _, err := d.chatSvc.delivery.AcquireEditLease(
		ctx, "sess-1", created.State.Epoch, leaseKey, "q-1", qList.Cards[0].Fingerprint(),
	); err != nil {
		t.Fatalf("AcquireEditLease: %v", err)
	}
	var rpcErr *rpcv1.Error
	err = subCli.Call(ctx, rpcv1.MethodChatQueueEdit, map[string]any{
		"session_id": "sess-1", "message_id": "q-1", "text": "blocked by lease",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("expected CodeOperationConflict when editing leased card without lease key, got %v", err)
	}
	err = subCli.Call(ctx, rpcv1.MethodChatQueueReorder, map[string]any{
		"session_id": "sess-1", "message_ids": []string{"q-1"},
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("expected CodeOperationConflict on reorder with active lease, got %v", err)
	}
	err = subCli.Call(ctx, rpcv1.MethodChatQueueRemove, map[string]any{
		"session_id": "sess-1", "message_id": "q-1",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("expected CodeOperationConflict on remove with active lease, got %v", err)
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatQueueEdit, map[string]any{
		"session_id": "sess-1", "message_id": "q-1",
		"owner_id": "owner-1", "caller_key": "ui-1", "edit_id": "ed-1",
		"text": "edited by lease owner",
	}, nil); err != nil {
		t.Fatalf("chat.queue.edit by lease owner: %v", err)
	}
	if err := d.chatSvc.delivery.ReleaseEditLease(ctx, "sess-1", created.State.Epoch, leaseKey, "q-1"); err != nil {
		t.Fatalf("ReleaseEditLease: %v", err)
	}
	if _, err := d.chatSvc.db.ExecContext(ctx, `
		INSERT INTO chat_queue_cards (session_id, epoch, message_id, position, state, delivery_mode, options_json, payload_json)
		VALUES ('sess-1', ?, 'q-dispatched', 99.0, 'dispatched', 'queue', '{}', '{"text":"done"}')`, created.State.Epoch); err != nil {
		t.Fatalf("insert dispatched card: %v", err)
	}
	err = subCli.Call(ctx, rpcv1.MethodChatQueueEdit, map[string]any{
		"session_id": "sess-1", "message_id": "q-dispatched", "text": "mutate dispatched",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeNotFound {
		t.Fatalf("expected CodeNotFound editing already-dispatched card, got %v", err)
	}
	err = subCli.Call(ctx, rpcv1.MethodChatQueueRemove, map[string]any{
		"session_id": "sess-1", "message_id": "q-dispatched",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeNotFound {
		t.Fatalf("expected CodeNotFound removing already-dispatched card, got %v", err)
	}

	var modelsEntry catalog.Entry
	if err := subCli.Call(ctx, rpcv1.MethodChatModelsList, map[string]any{
		"agent_kind": "codex", "input_stamp": "stamp-1",
	}, &modelsEntry); err != nil {
		t.Fatalf("chat.models.list: %v", err)
	}
	if len(modelsEntry.Models) != 1 || modelsEntry.Models[0].ID != "gpt-5" {
		t.Fatalf("unexpected catalog models: %+v", modelsEntry)
	}

	err = subCli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id": "sess-1", "target_agent": "pi",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("expected CodeCapabilityDenied switching ask session to pi without approval support, got %v", err)
	}
	err = subCli.Call(ctx, rpcv1.MethodChatQueueEdit, map[string]any{
		"session_id": "sess-1", "message_id": "q-1",
		"target_agent": "pi", "permission_mode": "auto",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("expected CodeCapabilityDenied widening permission on queue edit, got %v", err)
	}
	var handoffRes map[string]any
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id": "sess-1", "target_agent": "claude",
	}, &handoffRes); err != nil {
		t.Fatalf("chat.session.handoff to claude: %v", err)
	}
	if handoffRes["target_agent"] != "claude" || handoffRes["divider_item_id"] == "" {
		t.Fatalf("unexpected handoff result: %+v", handoffRes)
	}
	var restoreRes map[string]any
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id": "sess-1", "target_agent": "codex",
	}, &restoreRes); err != nil {
		t.Fatalf("chat.session.handoff restore codex: %v", err)
	}
	if restoreRes["restored_original"] != true {
		t.Fatalf("expected restored_original=true on claude->codex revert, got %+v", restoreRes)
	}

	var forkRes handoff.ForkResult
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionFork, map[string]any{
		"source_session_id": "sess-1", "new_session_id": "sess-fork", "through_item_id": "m-1",
	}, &forkRes); err != nil {
		t.Fatalf("chat.session.fork: %v", err)
	}
	if forkRes.NewSessionID != "sess-fork" || forkRes.CopiedItemCount != 1 {
		t.Fatalf("unexpected fork result: %+v", forkRes)
	}

	var subAck map[string]any
	if err := subCli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "sess-1"}, &subAck); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}
	if subAck["text_append"] != true || subAck["tool_output_append"] != true {
		t.Fatalf("expected text_append + tool_output_append caps, got %+v", subAck)
	}

	subDec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
		TextAppend: true, ToolOutputAppend: true,
	})
	if err := d.PublishChatDelta(ctx, "sess-1", "", "reply-1", chatjournal.ItemKindMessage, "assistant", "turn-1", "Hello"); err != nil {
		t.Fatalf("PublishChatDelta 1: %v", err)
	}
	select {
	case ev := <-subCh:
		decoded, derr := subDec.Decode(ev.Event)
		if derr != nil || len(decoded.Items) != 1 || decoded.Items[0].Text != "Hello" {
			t.Fatalf("first event mismatch: ev=%+v derr=%v", ev, derr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first coalesced chat.event")
	}

	if err := d.PublishChatDelta(ctx, "sess-1", "", "reply-1", chatjournal.ItemKindMessage, "assistant", "turn-1", " world"); err != nil {
		t.Fatalf("PublishChatDelta 2: %v", err)
	}
	select {
	case ev := <-subCh:
		if len(ev.Event.Items) != 1 || ev.Event.Items[0].TextAppend == nil ||
			ev.Event.Items[0].TextAppend.From != 5 || ev.Event.Items[0].TextAppend.Text != " world" {
			t.Fatalf("expected compressed textAppend suffix, got %+v", ev)
		}
		decoded, derr := subDec.Decode(ev.Event)
		if derr != nil || decoded.Items[0].Text != "Hello world" {
			t.Fatalf("decode second event: derr=%v decoded=%+v", derr, decoded)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second textAppend chat.event")
	}

	lateCh := make(chan chatNotif, 16)
	lateCli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodChatEvent {
			return
		}
		var n chatNotif
		if json.Unmarshal(params, &n) == nil {
			lateCh <- n
		}
	})
	lateDec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
		TextAppend: true, ToolOutputAppend: true,
	})
	if err := lateCli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "sess-1"}, nil); err != nil {
		t.Fatalf("mid-stream chat.subscribe: %v", err)
	}
	if err := d.PublishChatDelta(ctx, "sess-1", "", "reply-1", chatjournal.ItemKindMessage, "assistant", "turn-1", "!"); err != nil {
		t.Fatalf("PublishChatDelta mid-stream 3: %v", err)
	}
	select {
	case ev := <-lateCh:
		if len(ev.Event.Items) != 1 || ev.Event.Items[0].TextAppend != nil || ev.Event.Items[0].Text != "Hello world!" {
			t.Fatalf("mid-stream subscriber expected full baseline text, got %+v", ev)
		}
		if _, derr := lateDec.Decode(ev.Event); derr != nil {
			t.Fatalf("lateDec decode baseline: %v", derr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mid-stream baseline chat.event")
	}
	select {
	case ev := <-subCh:
		if _, derr := subDec.Decode(ev.Event); derr != nil {
			t.Fatalf("subDec decode after reset: %v", derr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subCh event 3")
	}
	if err := d.PublishChatDelta(ctx, "sess-1", "", "reply-1", chatjournal.ItemKindMessage, "assistant", "turn-1", "?"); err != nil {
		t.Fatalf("PublishChatDelta mid-stream 4: %v", err)
	}
	select {
	case ev := <-lateCh:
		if len(ev.Event.Items) != 1 || ev.Event.Items[0].TextAppend == nil ||
			ev.Event.Items[0].TextAppend.From != 12 || ev.Event.Items[0].TextAppend.Text != "?" {
			t.Fatalf("mid-stream subscriber expected compressed suffix after baseline, got %+v", ev)
		}
		decoded, derr := lateDec.Decode(ev.Event)
		if derr != nil || decoded.Items[0].Text != "Hello world!?" {
			t.Fatalf("lateDec decode suffix: derr=%v decoded=%+v", derr, decoded)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mid-stream suffix chat.event")
	}
	select {
	case ev := <-subCh:
		if _, derr := subDec.Decode(ev.Event); derr != nil {
			t.Fatalf("subDec decode suffix 4: %v", derr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subCh event 4")
	}

	var ping map[string]any
	if err := otherCli.Call(ctx, rpcv1.MethodPing, nil, &ping); err != nil {
		t.Fatalf("otherCli ping: %v", err)
	}
	otherMu.Lock()
	gotOther := otherCount
	otherMu.Unlock()
	if gotOther != 0 {
		t.Fatalf("unsubscribed client received %d chat.event frames, want 0", gotOther)
	}

	if err := subCli.Call(ctx, rpcv1.MethodChatUnsubscribe, map[string]any{"session_id": "sess-1"}, nil); err != nil {
		t.Fatalf("chat.unsubscribe: %v", err)
	}
	if err := d.PublishChatDelta(ctx, "sess-1", "", "reply-1", chatjournal.ItemKindMessage, "assistant", "turn-1", "."); err != nil {
		t.Fatalf("PublishChatDelta 5: %v", err)
	}
	d.FlushChatStream("sess-1")
	if err := subCli.Call(ctx, rpcv1.MethodPing, nil, &ping); err != nil {
		t.Fatalf("subCli ping after unsub: %v", err)
	}
	subMu.Lock()
	gotSub := len(subEvents)
	subMu.Unlock()
	if gotSub != 4 {
		t.Fatalf("expected exactly 4 events before unsubscribe, got %d", gotSub)
	}

	if err := subCli.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": "sess-1"}, nil); err != nil {
		t.Fatalf("chat.session.stop: %v", err)
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatQueueResume, map[string]any{"session_id": "sess-1"}, nil); err != nil {
		t.Fatalf("chat.queue.resume: %v", err)
	}
	if err := subCli.Call(ctx, rpcv1.MethodChatSessionClose, map[string]any{"session_id": "sess-1"}, nil); err != nil {
		t.Fatalf("chat.session.close: %v", err)
	}
	for _, tc := range []struct {
		method string
		params map[string]any
	}{
		{rpcv1.MethodChatSessionSend, map[string]any{"session_id": "sess-1", "text": "after close"}},
		{rpcv1.MethodChatSessionSteer, map[string]any{"session_id": "sess-1", "text": "after close"}},
		{rpcv1.MethodChatSessionStop, map[string]any{"session_id": "sess-1"}},
		{rpcv1.MethodChatSessionRewind, map[string]any{"session_id": "sess-1", "item_id": "m-1"}},
		{rpcv1.MethodChatSessionFork, map[string]any{"source_session_id": "sess-1", "through_item_id": "m-1"}},
		{rpcv1.MethodChatSessionHandoff, map[string]any{"session_id": "sess-1", "target_agent": "claude"}},
		{rpcv1.MethodChatQueueResume, map[string]any{"session_id": "sess-1"}},
	} {
		err = subCli.Call(ctx, tc.method, tc.params, nil)
		if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
			t.Fatalf("%s on closed session = %v, want CodeOperationConflict", tc.method, err)
		}
	}
}

func TestBotsRPCsSuspendRelayRevocationGroupsAndSkillProposals(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	autoApprove := false
	var execCalls int
	var lastFocused bool
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			AutoApproveUI: func() bool { return autoApprove },
			UIExecutor: control.UIActionExecutorFunc(func(_ context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
				execCalls++
				lastFocused = req.Focus
				return control.UIActionReceipt{TabID: "tab-1", Focused: req.Focus, Opened: []string{req.Path}}, nil
			}),
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var botA bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "ops-bot", "name": "Ops", "agent": "codex",
	}, &botA); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	if botA.ID == "" || botA.Slug != "ops-bot" {
		t.Fatalf("unexpected bot: %+v", botA)
	}

	grant, err := d.GrantBotRelay(ctx, botA.ID, relay.RelayFolders{Bot: botA.Folder}, relay.GrantOptions{})
	if err != nil {
		t.Fatalf("GrantBotRelay: %v", err)
	}
	if !d.botsSvc.relay.Listening() || d.botsSvc.relay.BotOf(grant.Token) != botA.ID {
		t.Fatal("expected active BotToolRelay listener and valid token before suspend")
	}

	var suspRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}, &suspRes); err != nil {
		t.Fatalf("bot.runtime.suspend: %v", err)
	}
	if d.botsSvc.relay.Listening() || d.botsSvc.relay.BotOf(grant.Token) != "" {
		t.Fatal("bot.runtime.suspend must revoke active tokens and stop relay listener")
	}
	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "blocked-bot", "agent": "codex"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginUnavailable {
		t.Fatalf("expected CodePluginUnavailable while suspended, got %v", err)
	}
	for _, blockedMethod := range []string{
		rpcv1.MethodBotOrchReply,
		rpcv1.MethodBotOrchGateCreate,
		rpcv1.MethodBotOrchApprove,
	} {
		err = cli.Call(ctx, blockedMethod, map[string]any{}, nil)
		if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginUnavailable {
			t.Fatalf("%s must fail with CodePluginUnavailable while suspended, got %v", blockedMethod, err)
		}
	}
	if _, err := d.GrantBotRelay(ctx, botA.ID, relay.RelayFolders{Bot: botA.Folder}, relay.GrantOptions{}); err == nil {
		t.Fatal("GrantBotRelay must refuse while suspended")
	}

	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": false}, nil); err != nil {
		t.Fatalf("bot.runtime.suspend resume: %v", err)
	}

	var item items.Item
	if err := cli.Call(ctx, rpcv1.MethodBotItemAdd, map[string]any{
		"bot_id": botA.ID, "title": "Ship daemon RPCs",
	}, &item); err != nil {
		t.Fatalf("bot.item.add: %v", err)
	}
	var run control.Run
	if err := cli.Call(ctx, rpcv1.MethodBotOrchRunCreate, map[string]any{
		"bot_id": botA.ID, "objective": "verify rpc",
	}, &run); err != nil {
		t.Fatalf("bot.orchestration.runCreate: %v", err)
	}
	var worker control.WorkerDispatch
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerStart, map[string]any{
		"run_id": run.ID, "bot_id": botA.ID, "item_uid": item.UID, "agent": "codex", "spec": "check",
	}, &worker); err != nil {
		t.Fatalf("bot.orchestration.workerStart: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerDone, map[string]any{
		"dispatch_id": worker.DispatchID, "outcome": "succeeded", "body": "all green", "archive_content": "tail log",
	}, nil); err != nil {
		t.Fatalf("bot.orchestration.workerDone: %v", err)
	}
	var readRes control.WorkerReadResult
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerRead, map[string]any{"dispatch_id": worker.DispatchID}, &readRes); err != nil {
		t.Fatalf("bot.orchestration.workerRead: %v", err)
	}
	if readRes.Content != "tail log" {
		t.Fatalf("unexpected worker read content: %q", readRes.Content)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerRelease, map[string]any{"dispatch_id": worker.DispatchID}, nil); err != nil {
		t.Fatalf("bot.orchestration.workerRelease: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotItemDone, map[string]any{"item_uid": item.UID, "note": "done"}, nil); err != nil {
		t.Fatalf("bot.item.done: %v", err)
	}

	var grp groups.Group
	if err := cli.Call(ctx, rpcv1.MethodBotGroupCreate, map[string]any{
		"slug": "local-team", "name": "Local Team", "member_bot_ids": []string{botA.ID},
	}, &grp); err != nil {
		t.Fatalf("bot.group.create: %v", err)
	}
	if grp.Folder == "" {
		t.Fatalf("expected hidden group-<slug> folder reserved, got %+v", grp)
	}
	if _, err := os.Stat(grp.Folder); err != nil {
		t.Fatalf("expected group folder %q on disk: %v", grp.Folder, err)
	}
	var sendGrp map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotGroupSend, map[string]any{
		"group_id": grp.ID, "operation_id": "op-1", "body": "@Ops check build",
	}, &sendGrp); err != nil {
		t.Fatalf("bot.group.send: %v", err)
	}
	if sendGrp["pending_handoffs"] != float64(1) {
		t.Fatalf("expected 1 pending handoff, got %+v", sendGrp)
	}
	err = cli.Call(ctx, rpcv1.MethodBotGroupSend, map[string]any{
		"group_id": grp.ID, "operation_id": "op-1", "body": "@Ops conflicting payload",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("expected CodeOperationConflict on conflicting operation_id replay, got %v", err)
	}
	var stopGrp map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotGroupStop, map[string]any{"group_id": grp.ID}, &stopGrp); err != nil {
		t.Fatalf("bot.group.stop: %v", err)
	}
	if stopGrp["canceled_pending"] != float64(1) || stopGrp["watermark_sequence"] != float64(1) {
		t.Fatalf("expected 1 canceled pending handoff + watermark 1, got %+v", stopGrp)
	}
	err = cli.Call(ctx, rpcv1.MethodBotGroupStop, map[string]any{"group_id": "missing-group"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeNotFound {
		t.Fatalf("expected CodeNotFound stopping unknown group, got %v", err)
	}

	prop1, err := d.botsSvc.proposals.DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
		BotID:     botA.ID,
		SkillName: "deploy-check",
		Operation: maintenance.SkillOpAdd,
		Summary:   "Check build",
		ContentMD: "# Deploy Check\n\nRun checks before deploy.\n",
	})
	if err != nil {
		t.Fatalf("DraftProposal 1: %v", err)
	}
	prop2, err := d.botsSvc.proposals.DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
		BotID:     botA.ID,
		SkillName: "old-check",
		Operation: maintenance.SkillOpAdd,
		Summary:   "Old",
		ContentMD: "# Old\n\nOld workflow.\n",
	})
	if err != nil {
		t.Fatalf("DraftProposal 2: %v", err)
	}
	now := chatjournal.FormatTime(time.Now().UTC())
	_, err = d.botsSvc.db.ExecContext(ctx, `
		INSERT INTO bot_skill_proposals (id, bot_id, skill_name, summary, content_md, evidence_json, status, created_at)
		VALUES ('prop-secret', ?, 'secret-skill', 'Secret', ?, '[]', 'pending', ?)`,
		botA.ID, "OPENAI_API_KEY=sk-1234567890abcdefghijklmnop\n", now)
	if err != nil {
		t.Fatalf("insert secret skill proposal: %v", err)
	}
	var propList struct {
		Proposals []maintenance.SkillProposal `json:"proposals"`
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalList, map[string]any{"bot_id": botA.ID, "status": "pending"}, &propList); err != nil {
		t.Fatalf("bot.skill.proposal.list: %v", err)
	}
	if len(propList.Proposals) != 3 {
		t.Fatalf("expected 3 pending proposals, got %d", len(propList.Proposals))
	}
	err = cli.Call(ctx, rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": "prop-secret"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("expected secret skill proposal blocked with CodeCapabilityDenied, got %v", err)
	}
	var approveRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": prop1.ID}, &approveRes); err != nil {
		t.Fatalf("bot.skill.proposal.approve: %v", err)
	}
	skillPath := filepath.Join(botA.Folder, "skills", "deploy-check", "SKILL.md")
	rawSkill, err := os.ReadFile(skillPath)
	if err != nil || !bytes.Contains(rawSkill, []byte("name: deploy-check")) {
		t.Fatalf("expected sanitized SKILL.md on disk, err=%v raw=%q", err, string(rawSkill))
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalReject, map[string]any{"proposal_id": prop2.ID}, nil); err != nil {
		t.Fatalf("bot.skill.proposal.reject: %v", err)
	}
	var auditCount int
	if err := d.botsSvc.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM bot_audit_events
		WHERE bot_id = ? AND action IN ('skill_proposal.approve', 'skill_proposal.reject')`, botA.ID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("expected 2 skill proposal audit events, got %d err=%v", auditCount, err)
	}

	var botB bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "del-bot", "agent": "codex"}, &botB); err != nil {
		t.Fatalf("bot.create del-bot: %v", err)
	}
	if _, err := d.GrantBotRelay(ctx, botB.ID, relay.RelayFolders{Bot: botB.Folder, Host: botB.Folder}, relay.GrantOptions{}); err != nil {
		t.Fatalf("GrantBotRelay del-bot: %v", err)
	}
	prevHostGen := d.botsSvc.relay.HostRevocationGeneration(botB.ID)
	if err := cli.Call(ctx, rpcv1.MethodBotDelete, map[string]any{"bot_id": botB.ID, "remove_files": true}, nil); err != nil {
		t.Fatalf("bot.delete del-bot: %v", err)
	}
	if d.botsSvc.relay.HostRevocationGeneration(botB.ID) <= prevHostGen {
		t.Fatal("bot.delete must also revoke host MCP relay generation")
	}
	d.botsSvc.relayMu.Lock()
	_, stillTracked := d.botsSvc.relayOwners[botB.ID]
	d.botsSvc.relayMu.Unlock()
	if stillTracked {
		t.Fatal("bot.delete must remove deleted bot from relayOwners")
	}

	wsRoot := t.TempDir()
	sampleFile := filepath.Join(wsRoot, "README.md")
	if err := os.WriteFile(sampleFile, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write sample file: %v", err)
	}
	var uiOut control.UIActionOutcome
	if err := cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionFileOpen,
		WorktreeRoot: wsRoot,
		Path:         sampleFile,
	}, &uiOut); err != nil {
		t.Fatalf("bot.ui.action background file.open: %v", err)
	}
	if uiOut.Status != control.UIStatusExecuted || uiOut.Focused || execCalls != 1 || lastFocused {
		t.Fatalf("expected background file.open executed with focus=false, got %+v execCalls=%d", uiOut, execCalls)
	}

	if err := cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionOfferProposal,
		OfferKind:    "config",
		OfferTitle:   "Update setting",
		OfferSummary: "Enable background sync",
	}, &uiOut); err != nil {
		t.Fatalf("bot.ui.action offer.proposal confirmation card: %v", err)
	}
	if uiOut.Status != control.UIStatusConfirmationRequired || uiOut.Card == nil || uiOut.Focused || execCalls != 1 {
		t.Fatalf("expected confirmation_required card, got %+v execCalls=%d", uiOut, execCalls)
	}

	autoApprove = true
	if err := cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionOfferProposal,
		OfferKind:    "config",
		OfferTitle:   "Update setting",
		OfferSummary: "Enable background sync",
	}, &uiOut); err != nil {
		t.Fatalf("bot.ui.action auto-approve: %v", err)
	}
	if uiOut.Status != control.UIStatusExecuted || !uiOut.AutoApproved || execCalls != 2 || lastFocused {
		t.Fatalf("expected auto-approved execution without focus, got %+v execCalls=%d focused=%v", uiOut, execCalls, lastFocused)
	}
}

func TestConsoleCLISubcommandsOverLocalIPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	var uiReqs []control.UIActionRequest
	var uiMu sync.Mutex
	ready := make(chan struct{})
	daemonErr := make(chan error, 1)
	go func() {
		daemonErr <- runDaemonWithOptions(ctx, Config{DataDir: dir, IdleTimeout: 0}, bytes.NewReader(nil), io.Discard, io.Discard, daemonOptions{
			AutoApproveUI: func() bool { return true },
			UIExecutor: control.UIActionExecutorFunc(func(_ context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
				uiMu.Lock()
				uiReqs = append(uiReqs, req)
				uiMu.Unlock()
				return control.UIActionReceipt{TabID: "tab-cli", Focused: req.Focus, Opened: []string{req.Path}}, nil
			}),
			OnReady: func(*Daemon) {
				close(ready)
			},
		})
	}()
	select {
	case <-ready:
	case err := <-daemonErr:
		t.Fatalf("daemon exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon ready")
	}
	time.Sleep(40 * time.Millisecond)

	t.Setenv("NEOWARP_IPC_ENDPOINT", ep.Address)

	runCmd := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := runCLI(args, bytes.NewReader(nil), &out, &errBuf)
		if code != 0 {
			t.Fatalf("runCLI(%v) exited %d: stderr=%s", args, code, errBuf.String())
		}
		return out.String()
	}

	verOut := runCmd("--version")
	if !bytes.Contains([]byte(verOut), []byte("neowarpd")) {
		t.Fatalf("unexpected --version output: %q", verOut)
	}

	botRaw := runCmd("bot", "create", "--slug", "cli-bot", "--agent", "codex")
	var createdBot bots.Bot
	if err := json.Unmarshal([]byte(botRaw), &createdBot); err != nil || createdBot.Slug != "cli-bot" {
		t.Fatalf("bot create CLI output mismatch: %q err=%v", botRaw, err)
	}
	_ = runCmd("bot", "list")

	itemRaw := runCmd("bot", "item", "add", "--bot", createdBot.ID, "--title", "CLI Task")
	var createdItem items.Item
	if err := json.Unmarshal([]byte(itemRaw), &createdItem); err != nil || createdItem.Title != "CLI Task" {
		t.Fatalf("bot item add CLI mismatch: %q err=%v", itemRaw, err)
	}
	_ = runCmd("bot", "item", "show", createdItem.UID)

	workerRaw := runCmd("worker", "start", "--bot", createdBot.ID, "--agent", "codex", "--spec", "build repo", "--item", createdItem.UID)
	var disp control.WorkerDispatch
	if err := json.Unmarshal([]byte(workerRaw), &disp); err != nil || disp.DispatchID == "" {
		t.Fatalf("worker start CLI mismatch: %q err=%v", workerRaw, err)
	}
	_ = runCmd("worker", "list", "--bot", createdBot.ID)
	_ = runCmd("orchestration", "send", "--run", disp.RunID, "--to", disp.Handle, "--subject", "status", "--body", "go")
	_ = runCmd("orchestration", "inbox", "--run", disp.RunID)

	wsRoot := t.TempDir()
	fPath := filepath.Join(wsRoot, "main.go")
	if err := os.WriteFile(fPath, []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	_ = runCmd("file", "open", fPath, "--worktree-root", wsRoot, "--line", "1")
	_ = runCmd("file", "diff", fPath, "--worktree-root", wsRoot, "--staged")
	_ = runCmd("file", "open-changed", "--worktree-root", wsRoot, "--mode", "diff")
	_ = runCmd("bot", "chats", "open", "--bot", createdBot.ID, "--chat", "c-1")

	uiMu.Lock()
	gotUI := append([]control.UIActionRequest(nil), uiReqs...)
	uiMu.Unlock()
	if len(gotUI) != 4 {
		t.Fatalf("expected 4 UI action CLI calls, got %d", len(gotUI))
	}
	for i, req := range gotUI {
		if req.Focus {
			t.Fatalf("UI action %d (%s) defaulted Focus=true; must default false", i, req.Kind)
		}
	}

	_ = runCmd("bot", "suspend")
	cancel()
	select {
	case err := <-daemonErr:
		if err != nil {
			t.Fatalf("daemon shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon exit")
	}
}

func TestBotsRPCGuardsKeepaliveRewindAndCLISpoofing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var revertCalls int
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			RevertProvider: func(_ context.Context, _ checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
				revertCalls++
				if revertCalls == 1 {
					return checkpoints.RewindProviderOutcome{OK: false, RefusalReason: "provider-refused"}, nil
				}
				return checkpoints.RewindProviderOutcome{OK: true}, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	var keepaliveCount int
	var kaMu sync.Mutex
	cli := attachTestIPCClient(t, ctx, d, func(method string, _ json.RawMessage) {
		if method == methodBotOrchKeepalive {
			kaMu.Lock()
			keepaliveCount++
			kaMu.Unlock()
		}
	})

	var rpcErr *rpcv1.Error
	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}, nil); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	for _, tc := range []struct {
		method string
		params map[string]any
	}{
		{rpcv1.MethodBotUpdate, map[string]any{"bot_id": "b1", "name": "x"}},
		{rpcv1.MethodBotDelete, map[string]any{"bot_id": "b1"}},
		{rpcv1.MethodBotItemAdd, map[string]any{"bot_id": "b1", "title": "x"}},
		{rpcv1.MethodBotItemSet, map[string]any{"item_uid": "i1", "note": "x"}},
		{rpcv1.MethodBotItemSnooze, map[string]any{"item_uid": "i1", "snoozed_until": "2030-01-01T00:00:00Z"}},
		{rpcv1.MethodBotItemComment, map[string]any{"item_uid": "i1", "text": "x"}},
		{rpcv1.MethodBotItemDone, map[string]any{"item_uid": "i1"}},
		{rpcv1.MethodBotItemCancel, map[string]any{"item_uid": "i1", "reason": "x"}},
		{rpcv1.MethodBotItemLink, map[string]any{"item_uid": "i1", "links": []any{}}},
		{rpcv1.MethodBotOrchGateResolve, map[string]any{"gate_id": "g1", "resolution": "ok"}},
		{rpcv1.MethodBotOrchDeny, map[string]any{"bot_id": "b1", "dispatch_id": "d1", "approval_id": "a1", "reason": "no"}},
		{rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": "p1"}},
		{rpcv1.MethodBotSkillProposalReject, map[string]any{"proposal_id": "p1"}},
	} {
		err = cli.Call(ctx, tc.method, tc.params, nil)
		if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginUnavailable {
			t.Fatalf("%s while suspended = %v, want CodePluginUnavailable", tc.method, err)
		}
	}
	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": false}, nil); err != nil {
		t.Fatalf("resume: %v", err)
	}

	err = cli.Call(ctx, rpcv1.MethodBotOrchApprove, map[string]any{
		"bot_id": "b1", "dispatch_id": "d1", "approval_id": "a1", "reason": "spoof", "initiator": "person",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("approve with initiator=person = %v, want CodeCapabilityDenied", err)
	}
	err = cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind: control.UIActionFileOpen, BotID: "b1", WorktreeRoot: t.TempDir(), Path: "a.go", Initiator: policy.InitiatorPerson,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("bot.ui.action with bot_id and initiator=person = %v, want CodeCapabilityDenied", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "rew-sess", "workspace_dir": t.TempDir(), "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create rewind session: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "rew-sess", "message_id": "m-rew-1", "text": "turn 1",
	}, nil); err != nil {
		t.Fatalf("send m-rew-1: %v", err)
	}
	var rewRes1 checkpoints.RewindResult
	if err := cli.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
		"session_id": "rew-sess", "item_id": "m-rew-1", "operation_id": "op-rew-1",
	}, &rewRes1); err != nil || rewRes1.Phase != checkpoints.PhaseRefused {
		t.Fatalf("first rewind should reflect RevertProvider refusal, got res=%+v err=%v", rewRes1, err)
	}
	var rewRes2 checkpoints.RewindResult
	if err := cli.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
		"session_id": "rew-sess", "item_id": "m-rew-1", "operation_id": "op-rew-2",
	}, &rewRes2); err != nil || rewRes2.Phase != checkpoints.PhaseCompleted {
		t.Fatalf("second rewind should complete, got res=%+v err=%v", rewRes2, err)
	}

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "ka-bot", "agent": "codex"}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var run control.Run
	if err := cli.Call(ctx, rpcv1.MethodBotOrchRunCreate, map[string]any{"bot_id": bot.ID, "objective": "wait"}, &run); err != nil {
		t.Fatalf("runCreate: %v", err)
	}
	var chk control.CheckResult
	if err := cli.Call(ctx, rpcv1.MethodBotOrchCheck, map[string]any{
		"run_id": run.ID, "wait": true, "timeout_ms": 80, "keepalive_ms": 15,
	}, &chk); err != nil || !chk.TimedOut {
		t.Fatalf("check wait = (%+v, %v), want TimedOut=true", chk, err)
	}
	kaMu.Lock()
	gotKA := keepaliveCount
	kaMu.Unlock()
	if gotKA == 0 {
		t.Fatal("expected at least 1 bot.orchestration.check.keepalive notification while waiting")
	}

	target := cliTargetConfig{JSON: true}
	var errBuf bytes.Buffer
	_, _, err = buildOrchestrationCall("check", []string{"--run", "r1", "--wait", "--wait-timeout", "45s"}, &target, &errBuf)
	if err != nil {
		t.Fatalf("buildOrchestrationCall check --wait 45s: %v", err)
	}
	if target.Timeout <= 45*time.Second {
		t.Fatalf("expected target.Timeout > 45s for --wait-timeout 45s, got %v", target.Timeout)
	}

	parsedTarget, rest, err := extractGlobalTargetFlags([]string{"--json", "false", "bot", "list"})
	if err != nil || parsedTarget.JSON || len(rest) != 2 || rest[0] != "bot" {
		t.Fatalf("extractGlobalTargetFlags(--json false): target=%+v rest=%v err=%v", parsedTarget, rest, err)
	}
	if !isControlPlaneSubcommand([]string{"--json", "false", "bot", "list"}) {
		t.Fatal("isControlPlaneSubcommand must skip --json false value")
	}

	t.Setenv("NEOWARP_BOT_CLI", "")
	t.Setenv("NEOWARP_BOT_INITIATOR", "")
	if gotInit, ierr := resolveCLIInitiator(""); ierr != nil || gotInit != policy.InitiatorEvent {
		t.Fatalf("default CLI initiator = (%q, %v), want event", gotInit, ierr)
	}
	t.Setenv("NEOWARP_BOT_CLI", "neowarpd")
	if gotInit, ierr := resolveCLIInitiator(""); ierr != nil || gotInit != policy.InitiatorHandoff {
		t.Fatalf("bot CLI initiator = (%q, %v), want handoff", gotInit, ierr)
	}
	if _, ierr := resolveCLIInitiator("person"); ierr == nil {
		t.Fatal("bot CLI must reject --initiator person")
	}

	dir2 := t.TempDir()
	ep2, err := ipc.DefaultEndpoint(dir2)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	dCtx, dCancel := context.WithCancel(ctx)
	defer dCancel()
	ready := make(chan struct{})
	dErr := make(chan error, 1)
	go func() {
		dErr <- runDaemonWithOptions(dCtx, Config{DataDir: dir2, IdleTimeout: 0}, bytes.NewReader(nil), io.Discard, io.Discard, daemonOptions{
			OnReady: func(*Daemon) { close(ready) },
		})
	}()
	<-ready
	time.Sleep(40 * time.Millisecond)
	t.Setenv("NEOWARP_IPC_ENDPOINT", ep2.Address)

	var compactOut, compactErr bytes.Buffer
	if code := runCLI([]string{"bot", "list", "--json", "false"}, bytes.NewReader(nil), &compactOut, &compactErr); code != 0 {
		t.Fatalf("compact bot list exited %d: %s", code, compactErr.String())
	}
	if strings.Contains(strings.TrimSpace(compactOut.String()), "\n") {
		t.Fatalf("expected compact single-line JSON with --json false, got %q", compactOut.String())
	}
	dCancel()
	<-dErr

	kaCfg, err := parseFlags([]string{"-keep-alive"}, io.Discard)
	if err != nil || !kaCfg.KeepAlive || kaCfg.IdleTimeout <= 0 {
		t.Fatalf("parseFlags(-keep-alive) = (%+v, %v), want KeepAlive=true and positive IdleTimeout", kaCfg, err)
	}
	kaDaemon, err := newDaemonWithOptions(ctx, Config{DataDir: t.TempDir(), IdleTimeout: 30 * time.Second, KeepAlive: true}, nil, nil, daemonOptions{})
	if err != nil {
		t.Fatalf("newDaemonWithOptions(-keep-alive): %v", err)
	}
	defer kaDaemon.Close()
	if !kaDaemon.keepAlive.Load() {
		t.Fatal("expected d.keepAlive initialized from Config.KeepAlive")
	}
	if _, err := kaDaemon.handleBotRuntimeKeepAlive(ctx, json.RawMessage(`{"keep_alive":false}`)); err != nil {
		t.Fatalf("handleBotRuntimeKeepAlive(false): %v", err)
	}
	if kaDaemon.keepAlive.Load() {
		t.Fatal("expected d.keepAlive to become false after RPC update")
	}
}

type fakeChatAdapter struct {
	openErr error
	mu      sync.Mutex
	opened  int
	last    *fakeLiveSession
}

func (f *fakeChatAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "fake", Provider: "codex"}
}

func (f *fakeChatAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{DefaultModel: "fake-model", Models: []catalog.ModelInfo{{ID: "fake-model", DisplayName: "Fake"}}}, nil
}

func (f *fakeChatAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened++
	if f.openErr != nil {
		return nil, f.openErr
	}
	ls := &fakeLiveSession{onEvent: cfg.OnEvent, sid: "prov-sess-1"}
	f.last = ls
	return ls, nil
}

type fakeLiveSession struct {
	mu          sync.Mutex
	sid         string
	onEvent     func(adapters.SessionEvent)
	sent        []adapters.PromptRequest
	interrupted int
	closed      int
}

func (s *fakeLiveSession) SessionID() string { return s.sid }

func (s *fakeLiveSession) Send(_ context.Context, req adapters.PromptRequest) error {
	s.mu.Lock()
	s.sent = append(s.sent, req)
	onEv := s.onEvent
	s.mu.Unlock()
	if onEv != nil {
		onEv(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-1"})
		onEv(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-1", Delta: "hello "})
		onEv(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-1", Delta: "back"})
		onEv(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-1"})
	}
	return nil
}

func (s *fakeLiveSession) Interrupt(_ context.Context) error {
	s.mu.Lock()
	s.interrupted++
	s.mu.Unlock()
	return nil
}

func (s *fakeLiveSession) SetModel(_ context.Context, _, _ string) error { return nil }
func (s *fakeLiveSession) SetPermissionMode(_ context.Context, _ adapters.PermissionMode) error {
	return nil
}

func (s *fakeLiveSession) Close(_ context.Context) error {
	s.mu.Lock()
	s.closed++
	s.mu.Unlock()
	return nil
}

func TestChatLiveAdapterDispatchStreamAndLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	adp := &fakeChatAdapter{}
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			AdapterFactory:     func(string) (adapters.Adapter, error) { return adp, nil },
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	evCh := make(chan chatjournal.WireEvent, 32)
	cli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodChatEvent {
			return
		}
		var n struct {
			Event chatjournal.WireEvent `json:"event"`
		}
		if json.Unmarshal(params, &n) == nil {
			evCh <- n.Event
		}
	})

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "live-1",
		"workspace_dir": t.TempDir(),
		"provider_kind": "codex",
		"title":         "Live Chat",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "live-1"}, nil); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "live-1",
		"message_id": "u-1",
		"text":       "ping",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}

	deadline := time.After(3 * time.Second)
	gotCompleted := false
	for !gotCompleted {
		select {
		case ev := <-evCh:
			for _, it := range ev.Items {
				if it.Role == "assistant" && it.LifecycleState == "completed" && it.Text == "hello back" {
					gotCompleted = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for completed assistant event from live adapter")
		}
	}

	var page chatjournal.HistoryPage
	if err := cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "live-1"}, &page); err != nil {
		t.Fatalf("chat.history.page: %v", err)
	}
	if len(page.Items) != 2 || page.Items[1].Role != "assistant" || !strings.Contains(page.Items[1].PayloadJSON, "hello back") {
		t.Fatalf("expected user + persisted assistant item, got %+v", page.Items)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": "live-1"}, nil); err != nil {
		t.Fatalf("chat.session.stop: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionClose, map[string]any{"session_id": "live-1"}, nil); err != nil {
		t.Fatalf("chat.session.close: %v", err)
	}
	adp.mu.Lock()
	ls := adp.last
	adp.mu.Unlock()
	if ls == nil || ls.interrupted != 1 || ls.closed != 1 {
		t.Fatalf("expected live session interrupted=1 closed=1, got %+v", ls)
	}
}

type scriptedLiveAdapter struct {
	provider string
	openFn   func(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error)
}

func (a *scriptedLiveAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: a.provider, Provider: a.provider}
}

func (a *scriptedLiveAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *scriptedLiveAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(ctx, cfg)
}

type scriptedLiveSession struct {
	sid       string
	onEvent   func(adapters.SessionEvent)
	onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
	sendFn    func(ctx context.Context, req adapters.PromptRequest, s *scriptedLiveSession) error
	mu        sync.Mutex
	permModes []adapters.PermissionMode
	closed    atomic.Int32
}

func (s *scriptedLiveSession) SessionID() string { return s.sid }

func (s *scriptedLiveSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.sendFn != nil {
		return s.sendFn(ctx, req, s)
	}
	return nil
}

func (s *scriptedLiveSession) Interrupt(_ context.Context) error             { return nil }
func (s *scriptedLiveSession) SetModel(_ context.Context, _, _ string) error { return nil }

func (s *scriptedLiveSession) SetPermissionMode(_ context.Context, mode adapters.PermissionMode) error {
	s.mu.Lock()
	s.permModes = append(s.permModes, mode)
	s.mu.Unlock()
	return nil
}

func (s *scriptedLiveSession) Close(_ context.Context) error {
	s.closed.Add(1)
	return nil
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestChatLiveSessionRecoverySteerCloseHandoffAndPerms(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var openedByProvider = map[string][]*scriptedLiveSession{}
	var slowOpenStarted = make(chan struct{}, 1)
	var slowOpenCanceled = make(chan struct{}, 1)
	var steerPart1Done = make(chan struct{}, 1)
	var steerReceived = make(chan string, 1)
	var steerAllowFinish = make(chan struct{})

	factory := func(providerKind string) (adapters.Adapter, error) {
		return &scriptedLiveAdapter{
			provider: providerKind,
			openFn: func(octx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				if strings.HasSuffix(cfg.CWD, "slow-open") {
					select {
					case slowOpenStarted <- struct{}{}:
					default:
					}
					<-octx.Done()
					select {
					case slowOpenCanceled <- struct{}{}:
					default:
					}
					return nil, octx.Err()
				}
				mu.Lock()
				idx := len(openedByProvider[providerKind]) + 1
				ls := &scriptedLiveSession{
					sid:       fmt.Sprintf("%s-sess-%d", providerKind, idx),
					onEvent:   cfg.OnEvent,
					onInbound: cfg.OnInboundRequest,
				}
				ls.sendFn = func(sctx context.Context, req adapters.PromptRequest, self *scriptedLiveSession) error {
					switch {
					case req.Steer:
						if req.Text == "fail-steer" {
							return errors.New("steer rejected by backend")
						}
						steerReceived <- req.Text
						return nil
					case req.Text == "rich-turn":
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-rich"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventThinkingDelta, TurnID: "t-rich", Delta: "pondering"})
						self.onEvent(adapters.SessionEvent{
							Kind: adapters.EventToolStart, TurnID: "t-rich", ItemID: "tool-1", ToolName: "shell",
						})
						self.onEvent(adapters.SessionEvent{
							Kind: adapters.EventToolUpdate, TurnID: "t-rich", ItemID: "tool-1", Delta: "ok-out",
						})
						self.onEvent(adapters.SessionEvent{
							Kind: adapters.EventToolEnd, TurnID: "t-rich", ItemID: "tool-1", ToolName: "shell",
						})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-rich", Delta: "final answer"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-rich"})
						return nil
					case req.Text == "crash-mid-turn":
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-crash"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-crash", Delta: "partial"})
						go func() {
							time.Sleep(15 * time.Millisecond)
							self.onEvent(adapters.SessionEvent{Kind: adapters.EventSessionLost, Detail: "process crashed"})
						}()
						return nil
					case req.Text == "peer-closed-once":
						if idx == 1 {
							return jsonlrpc.ErrPeerClosed
						}
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-reopen"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-reopen", Delta: "reopened-ok"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-reopen"})
						return nil
					case req.Text == "slow-steer":
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-steer"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-steer", Delta: "part1"})
						steerPart1Done <- struct{}{}
						go func() {
							s := <-steerReceived
							self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-steer", Delta: "+steered:" + s})
							<-steerAllowFinish
							self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-steer"})
						}()
						return nil
					default:
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-echo"})
						self.onEvent(adapters.SessionEvent{
							Kind: adapters.EventTextDelta, TurnID: "t-echo", Delta: providerKind + ":" + req.Text,
						})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-echo"})
						return nil
					}
				}
				openedByProvider[providerKind] = append(openedByProvider[providerKind], ls)
				mu.Unlock()
				return ls, nil
			},
		}, nil
	}

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: true, AdapterFactory: factory},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	if !agentSupportsApproval("antigravity") || !agentSupportsApproval("agy") ||
		!agentSupportsApproval("gemini") || !agentSupportsApproval("opencode") ||
		agentSupportsApproval("pi") || agentSupportsApproval("unknown-agent") {
		t.Fatal("agentSupportsApproval mismatch for ACP/non-ACP agents")
	}

	ws := t.TempDir()
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-life", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create s-life: %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-life", "message_id": "m-rich", "text": "rich-turn",
	}, nil); err != nil {
		t.Fatalf("send rich-turn: %v", err)
	}
	waitUntil(t, 2*time.Second, "rich-turn persistence", func() bool {
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-life"}, &p) != nil {
			return false
		}
		var hasReas, hasTool, hasAsst bool
		for _, it := range p.Items {
			if it.Role == "reasoning" && strings.Contains(it.PayloadJSON, "pondering") {
				hasReas = true
			}
			if it.Kind == chatjournal.ItemKindToolCall && it.Role == "tool" && strings.Contains(it.PayloadJSON, "ok-out") {
				hasTool = true
			}
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "final answer") {
				hasAsst = true
			}
		}
		return hasReas && hasTool && hasAsst
	})

	mu.Lock()
	sess1 := openedByProvider["codex"][0]
	mu.Unlock()
	sess1.onEvent(adapters.SessionEvent{Kind: adapters.EventSessionLost, Detail: "clean exit after turn"})
	waitUntil(t, 2*time.Second, "sess1 evicted on post-turn exit", func() bool {
		return sess1.closed.Load() >= 1
	})
	var afterExitPage chatjournal.HistoryPage
	if err := cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-life"}, &afterExitPage); err != nil {
		t.Fatalf("history after post-turn exit: %v", err)
	}
	for _, it := range afterExitPage.Items {
		if it.Kind == chatjournal.ItemKindStatus && it.LifecycleState == "failed" {
			t.Fatalf("post-completion EventSessionLost must not persist failed status item: %+v", it)
		}
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-life", "message_id": "m-crash", "text": "crash-mid-turn",
	}, nil); err != nil {
		t.Fatalf("send crash-mid-turn: %v", err)
	}
	waitUntil(t, 2*time.Second, "crash clears active turn and records failure", func() bool {
		var got struct {
			State chatjournal.State `json:"state"`
		}
		if cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-life"}, &got) != nil {
			return false
		}
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-life"}, &p) != nil {
			return false
		}
		hasFail := false
		for _, it := range p.Items {
			if it.Kind == chatjournal.ItemKindStatus && it.LifecycleState == "failed" {
				hasFail = true
			}
		}
		return got.State.ActiveTurnItemID == "" && hasFail
	})

	mu.Lock()
	crashedSess := openedByProvider["codex"][len(openedByProvider["codex"])-1]
	mu.Unlock()

	var afterCrashRes struct {
		Admission delivery.SendAdmissionResult `json:"admission"`
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-life", "message_id": "m-after-crash", "text": "hello",
	}, &afterCrashRes); err != nil {
		t.Fatalf("send after crash: %v", err)
	}
	if afterCrashRes.Admission.Outcome != delivery.AdmissionImmediate {
		t.Fatalf("expected immediate admission after crash recovery, got %+v", afterCrashRes.Admission)
	}
	waitUntil(t, 2*time.Second, "recovered codex reply", func() bool {
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-life"}, &p) != nil {
			return false
		}
		for _, it := range p.Items {
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "codex:hello") {
				return true
			}
		}
		return false
	})

	mu.Lock()
	liveSess3 := openedByProvider["codex"][len(openedByProvider["codex"])-1]
	mu.Unlock()
	crashedSess.onEvent(adapters.SessionEvent{Kind: adapters.EventSessionLost, Detail: "late duplicate EOF"})
	if liveSess3.closed.Load() != 0 {
		t.Fatal("stale EventSessionLost must not evict replacement LiveSession")
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id": "s-life", "target_agent": "antigravity", "permission_mode": "ask",
	}, nil); err != nil {
		t.Fatalf("handoff codex->antigravity: %v", err)
	}
	if liveSess3.closed.Load() != 1 {
		t.Fatalf("handoff must close old provider LiveSession, closed=%d", liveSess3.closed.Load())
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-life", "message_id": "m-agy", "text": "hi-acp",
	}, nil); err != nil {
		t.Fatalf("send after handoff: %v", err)
	}
	waitUntil(t, 2*time.Second, "antigravity reply and handoff commit", func() bool {
		var got struct {
			Session chatjournal.Session `json:"session"`
		}
		if cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-life"}, &got) != nil ||
			got.Session.ProviderHandoffJSON != "" {
			return false
		}
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-life"}, &p) != nil {
			return false
		}
		for _, it := range p.Items {
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "antigravity:hi-acp") {
				return true
			}
		}
		return false
	})
	if err := cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id": "s-life", "target_agent": "antigravity", "permission_mode": "ask", "commit": true,
	}, nil); err != nil {
		t.Fatalf("post-acceptance handoff commit: %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-reopen", "workspace_dir": ws, "provider_kind": "claude",
	}, nil); err != nil {
		t.Fatalf("create s-reopen: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-reopen", "message_id": "m-reopen", "text": "peer-closed-once",
	}, nil); err != nil {
		t.Fatalf("send peer-closed-once: %v", err)
	}
	waitUntil(t, 2*time.Second, "ErrPeerClosed transparent reopen", func() bool {
		var ds string
		_ = d.chatSvc.db.QueryRowContext(
			ctx, `SELECT dispatch_state FROM chat_submissions WHERE session_id = 's-reopen' AND message_id = 'm-reopen'`,
		).Scan(&ds)
		return ds == "accepted"
	})

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-steer", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create s-steer: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-steer", "message_id": "m-slow", "text": "slow-steer",
	}, nil); err != nil {
		t.Fatalf("send slow-steer: %v", err)
	}
	<-steerPart1Done
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSteer, map[string]any{
		"session_id": "s-steer", "message_id": "m-steer-fail", "text": "fail-steer", "child_ready": true,
	}, nil); err != nil {
		t.Fatalf("steer fail: %v", err)
	}
	waitUntil(t, 2*time.Second, "failed steer rejected", func() bool {
		var ds string
		_ = d.chatSvc.db.QueryRowContext(
			ctx, `SELECT dispatch_state FROM chat_submissions WHERE session_id = 's-steer' AND message_id = 'm-steer-fail'`,
		).Scan(&ds)
		return ds == "rejected"
	})
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSteer, map[string]any{
		"session_id": "s-steer", "message_id": "m-steer-ok", "text": "redirect", "child_ready": true,
	}, nil); err != nil {
		t.Fatalf("steer ok: %v", err)
	}
	close(steerAllowFinish)
	waitUntil(t, 2*time.Second, "steered reply preserves part1", func() bool {
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-steer"}, &p) != nil {
			return false
		}
		for _, it := range p.Items {
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "part1+steered:redirect") {
				return true
			}
		}
		return false
	})

	slowWS := filepath.Join(ws, "slow-open")
	if err := os.MkdirAll(slowWS, 0o755); err != nil {
		t.Fatalf("mkdir slow-open: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-close-race", "workspace_dir": slowWS, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create s-close-race: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-close-race", "message_id": "m-race", "text": "hello",
	}, nil); err != nil {
		t.Fatalf("send s-close-race: %v", err)
	}
	<-slowOpenStarted
	if err := cli.Call(ctx, rpcv1.MethodChatSessionClose, map[string]any{"session_id": "s-close-race"}, nil); err != nil {
		t.Fatalf("close s-close-race: %v", err)
	}
	select {
	case <-slowOpenCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("chat.session.close did not cancel in-flight adapter Open")
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-perm", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create s-perm: %v", err)
	}
	if _, err := d.chatSvc.db.ExecContext(
		ctx, `UPDATE chat_state SET permission_mode = 'full-access' WHERE session_id = 's-perm'`,
	); err != nil {
		t.Fatalf("seed full-access: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-perm", "message_id": "m-perm-1", "text": "one", "permission_mode": "full-access",
	}, nil); err != nil {
		t.Fatalf("send perm 1: %v", err)
	}
	waitUntil(t, 2*time.Second, "perm turn 1 done", func() bool {
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-perm"}, &p) != nil {
			return false
		}
		return len(p.Items) >= 2
	})
	mu.Lock()
	permSess := openedByProvider["codex"][len(openedByProvider["codex"])-1]
	mu.Unlock()
	decBefore, err := permSess.onInbound(ctx, adapters.InboundRequest{Kind: "tool", Method: "exec"})
	if err != nil || !decBefore.Allow {
		t.Fatalf("expected Allow=true while full-access, got (%+v, %v)", decBefore, err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-perm", "message_id": "m-perm-2", "text": "two", "permission_mode": "ask",
	}, nil); err != nil {
		t.Fatalf("send perm 2 downgrade: %v", err)
	}
	waitUntil(t, 2*time.Second, "perm turn 2 done", func() bool {
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-perm"}, &p) != nil {
			return false
		}
		return len(p.Items) >= 4
	})
	decAfter, err := permSess.onInbound(ctx, adapters.InboundRequest{Kind: "tool", Method: "exec"})
	if err != nil || decAfter.Allow {
		t.Fatalf("expected Allow=false after permission downgrade to ask, got (%+v, %v)", decAfter, err)
	}
}

func TestDaemonConcurrencyCLIDoubleDashSnoozeAutonomyAndSelectedSkills(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var created bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug":                   "skilled-bot",
		"name":                   "Skilled Bot",
		"agent":                  "codex",
		"look_around_enabled":    true,
		"tidy_up_enabled":        false,
		"skill_learning_enabled": true,
		"selected_skills":        []string{"pr-review", "test-triage", "pr-review"},
	}, &created); err != nil {
		t.Fatalf("bot.create with autonomy & skills: %v", err)
	}
	if !created.LookAroundEnabled || created.TidyUpEnabled || !created.SkillLearningEnabled {
		t.Fatalf("unexpected created autonomy flags: %+v", created)
	}
	skillDirs, err := home.BotOwnSkillFolders(created.Folder)
	if err != nil || len(skillDirs) != 2 {
		t.Fatalf("expected 2 installed starter skills, got dirs=%v err=%v", skillDirs, err)
	}
	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug":            "bad-skill-bot",
		"agent":           "codex",
		"selected_skills": []string{"../escape"},
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("invalid selected_skills = %v, want CodeInvalidParams", err)
	}

	var updated bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, map[string]any{
		"bot_id":              created.ID,
		"look_around_enabled": false,
		"tidy_up_enabled":     true,
	}, &updated); err != nil {
		t.Fatalf("bot.update autonomy: %v", err)
	}
	if updated.LookAroundEnabled || !updated.TidyUpEnabled || !updated.SkillLearningEnabled {
		t.Fatalf("unexpected updated autonomy flags: %+v", updated)
	}
	var fetched bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotGet, map[string]any{"bot_id": created.ID}, &fetched); err != nil {
		t.Fatalf("bot.get: %v", err)
	}
	if fetched.LookAroundEnabled || !fetched.TidyUpEnabled || !fetched.SkillLearningEnabled {
		t.Fatalf("bot.get lost autonomy flags: %+v", fetched)
	}
	var listed struct {
		Bots []bots.Bot `json:"bots"`
	}
	if err := cli.Call(ctx, rpcv1.MethodBotList, nil, &listed); err != nil || len(listed.Bots) != 1 {
		t.Fatalf("bot.list = (%+v, %v)", listed, err)
	}
	if listed.Bots[0].LookAroundEnabled || !listed.Bots[0].TidyUpEnabled || !listed.Bots[0].SkillLearningEnabled {
		t.Fatalf("bot.list lost autonomy flags: %+v", listed.Bots[0])
	}

	var item items.Item
	if err := cli.Call(ctx, rpcv1.MethodBotItemAdd, map[string]any{
		"bot_id": created.ID, "title": "Needs owner decision", "status": "needs-you",
	}, &item); err != nil {
		t.Fatalf("bot.item.add: %v", err)
	}
	snoozeUntil := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	var snoozed items.Item
	if err := cli.Call(ctx, rpcv1.MethodBotItemSnooze, map[string]any{
		"item_uid":         item.UID,
		"snoozed_until":    snoozeUntil.Format(time.RFC3339),
		"expected_version": item.Version,
		"actor":            map[string]any{"kind": "owner", "id": "owner"},
	}, &snoozed); err != nil {
		t.Fatalf("bot.item.snooze on needs-you: %v", err)
	}
	if snoozed.SnoozedUntil == nil || !snoozed.SnoozedUntil.Equal(snoozeUntil) || snoozed.Version != item.Version+1 {
		t.Fatalf("unexpected snoozed item: %+v", snoozed)
	}
	err = cli.Call(ctx, rpcv1.MethodBotItemSnooze, map[string]any{
		"item_uid": item.UID, "snoozed_until": "not-a-time",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("invalid snoozed_until = %v, want CodeInvalidParams", err)
	}
	err = cli.Call(ctx, rpcv1.MethodBotItemSnooze, map[string]any{
		"item_uid": item.UID, "snoozed_until": snoozeUntil.Format(time.RFC3339), "expected_version": item.Version,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeStaleRevision {
		t.Fatalf("stale expected_version snooze = %v, want CodeStaleRevision", err)
	}

	var run control.Run
	if err := cli.Call(ctx, rpcv1.MethodBotOrchRunCreate, map[string]any{
		"bot_id": created.ID, "objective": "concurrency test",
	}, &run); err != nil {
		t.Fatalf("runCreate: %v", err)
	}
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()
	var wg sync.WaitGroup
	waiters := make([]*ipc.Client, 6)
	for i := range waiters {
		wc := attachTestIPCClient(t, ctx, d, nil)
		waiters[i] = wc
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = wc.Call(waitCtx, rpcv1.MethodBotOrchCheck, map[string]any{
				"run_id":         run.ID,
				"mailbox_handle": fmt.Sprintf("worker-%d", idx),
				"wait":           true,
				"timeout_ms":     2000,
			}, nil)
		}()
	}
	waitUntil(t, 2*time.Second, "6 waiters active", func() bool {
		return len(d.botsSvc.orchWaitSem) == 6
	})

	probe := attachTestIPCClient(t, ctx, d, nil)
	var st rpcv1.DaemonStatusResult
	if err := probe.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status starved by 6 waiters: %v", err)
	}
	if err := probe.Call(ctx, rpcv1.MethodBotOrchSend, map[string]any{
		"run_id": run.ID, "from_handle": "coordinator", "to_handle": "worker-0", "subject": "wake", "body": "go",
	}, nil); err != nil {
		t.Fatalf("bot.orchestration.send starved by 6 waiters: %v", err)
	}
	cancelWait()
	for _, wc := range waiters {
		_ = wc.Close()
	}
	wg.Wait()
	waitUntil(t, 2*time.Second, "waiter sem drained", func() bool {
		return len(d.botsSvc.orchWaitSem) == 0
	})

	for i := 0; i < cap(d.botsSvc.orchWaitSem); i++ {
		d.botsSvc.orchWaitSem <- struct{}{}
	}
	err = probe.Call(ctx, rpcv1.MethodBotOrchCheck, map[string]any{
		"run_id": run.ID, "mailbox_handle": "overflow", "wait": true, "timeout_ms": 500,
	}, nil)
	for i := 0; i < cap(d.botsSvc.orchWaitSem); i++ {
		<-d.botsSvc.orchWaitSem
	}
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeResourceExhausted {
		t.Fatalf("overflow wait check = %v, want CodeResourceExhausted", err)
	}
	if err := probe.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status must stay available when wait pool is saturated: %v", err)
	}

	target := cliTargetConfig{JSON: true}
	var errBuf bytes.Buffer
	m1, p1, err := buildBotItemCall("show", []string{"--", "-dash-item"}, &target, &errBuf)
	if err != nil || m1 != rpcv1.MethodBotItemShow {
		t.Fatalf("bot item show -- -dash-item failed: method=%q err=%v stderr=%s", m1, err, errBuf.String())
	}
	if p1.(map[string]any)["item_uid"] != "-dash-item" {
		t.Fatalf("expected item_uid=-dash-item, got %+v", p1)
	}
	m2, p2, err := buildFileCall("open", []string{"--worktree-root", t.TempDir(), "--", "-dash-file.txt"}, &target, &errBuf)
	if err != nil || m2 != rpcv1.MethodBotUIAction {
		t.Fatalf("file open -- -dash-file.txt failed: method=%q err=%v stderr=%s", m2, err, errBuf.String())
	}
	if p2.(control.UIActionRequest).Path != "-dash-file.txt" {
		t.Fatalf("expected path=-dash-file.txt, got %+v", p2)
	}
}

func TestDaemonDrainClosesLazyServicesAndReleasesSQLiteHandles(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := filepath.Join(t.TempDir(), "drain-data")
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "drain-sess",
		"workspace_dir": t.TempDir(),
		"provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if d.lazyDB == nil || d.chatSvc == nil {
		t.Fatal("expected lazyDB and chatSvc initialized after chat RPC")
	}

	var rep map[string]any
	if err := cli.Call(ctx, rpcv1.MethodDaemonDrain, map[string]any{"timeout_ms": 1000}, &rep); err != nil {
		t.Fatalf("daemon.drain: %v", err)
	}
	if rep["writer_lock_released"] != true {
		t.Fatalf("expected writer_lock_released=true, got %+v", rep)
	}
	if d.lazyDB != nil || d.chatSvc != nil || d.botsSvc != nil {
		t.Fatal("expected lazyDB and lazy services cleared after daemon.drain")
	}

	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodChatSessionList, map[string]any{}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginDraining {
		t.Fatalf("chat.session.list after drain = %v, want CodePluginDraining", err)
	}
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatalf("os.RemoveAll(%s) after daemon.drain failed (leaked SQLite handles?): %v", dataDir, err)
	}
}
