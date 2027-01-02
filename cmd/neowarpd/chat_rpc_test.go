package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/attachments"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	"github.com/Rycen7822/NeoWarp/core/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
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
	if status.SchemaVersion < 1 {
		t.Fatalf("expected schema >= 1, got %d", status.SchemaVersion)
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
	if _, err := d.chatSvc.Delivery().AcquireEditLease(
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
	if err := d.chatSvc.Delivery().ReleaseEditLease(ctx, "sess-1", created.State.Epoch, leaseKey, "q-1"); err != nil {
		t.Fatalf("ReleaseEditLease: %v", err)
	}
	if _, err := d.lazyDB.ExecContext(ctx, `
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

type fakeChatAdapter struct {
	openErr error
	mu      sync.Mutex
	opened  int
	last    *fakeLiveSession
	configs []adapters.SessionConfig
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
	f.configs = append(f.configs, cfg)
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
	if len(page.Items) != 3 || page.Items[0].Role != "user" ||
		page.Items[1].Kind != chatjournal.ItemKindTurn || page.Items[1].LifecycleState != "completed" ||
		page.Items[2].Role != "assistant" || !strings.Contains(page.Items[2].PayloadJSON, "hello back") {
		t.Fatalf("expected user + completed turn + persisted assistant item, got %+v", page.Items)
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
							return adapters.ErrTransportClosed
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

	if !chat.AgentSupportsApproval("antigravity") || !chat.AgentSupportsApproval("agy") ||
		!chat.AgentSupportsApproval("gemini") || !chat.AgentSupportsApproval("opencode") ||
		chat.AgentSupportsApproval("pi") || chat.AgentSupportsApproval("unknown-agent") {
		t.Fatal("AgentSupportsApproval mismatch for ACP/non-ACP agents")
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
			if it.Role == "assistant" &&
				strings.Contains(it.PayloadJSON, "antigravity:") &&
				strings.Contains(it.PayloadJSON, "codex:hello") &&
				strings.Contains(it.PayloadJSON, "hi-acp") {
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
	waitUntil(t, 2*time.Second, "ErrTransportClosed transparent reopen", func() bool {
		var ds string
		_ = d.lazyDB.QueryRowContext(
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
		_ = d.lazyDB.QueryRowContext(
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
	if _, err := d.lazyDB.ExecContext(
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
	type inboundOut struct {
		dec adapters.InboundDecision
		err error
	}
	rejectCh := make(chan inboundOut, 1)
	go func() {
		dec, ierr := permSess.onInbound(ctx, adapters.InboundRequest{Kind: "tool", Method: "exec"})
		rejectCh <- inboundOut{dec: dec, err: ierr}
	}()
	var promptID string
	waitUntil(t, 2*time.Second, "pending prompt listed after ask downgrade", func() bool {
		var list struct {
			Prompts []chat.PendingPrompt `json:"prompts"`
		}
		if cli.Call(ctx, rpcv1.MethodChatPromptList, map[string]any{"session_id": "s-perm"}, &list) != nil {
			return false
		}
		if len(list.Prompts) == 1 {
			promptID = list.Prompts[0].PromptID
			return true
		}
		return false
	})
	if err := cli.Call(ctx, rpcv1.MethodChatPromptResolve, map[string]any{
		"session_id": "s-perm",
		"prompt_id":  promptID,
		"decision":   "reject",
	}, nil); err != nil {
		t.Fatalf("chat.prompt.resolve(reject): %v", err)
	}
	select {
	case out := <-rejectCh:
		if out.err != nil || out.dec.Allow || !out.dec.Cancel {
			t.Fatalf("expected Allow=false Cancel=true on empty reject, got (%+v, %v)", out.dec, out.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for rejected onInbound")
	}

	allowCh := make(chan inboundOut, 1)
	go func() {
		dec, ierr := permSess.onInbound(ctx, adapters.InboundRequest{Kind: "tool", Method: "exec"})
		allowCh <- inboundOut{dec: dec, err: ierr}
	}()
	var allowPromptID string
	waitUntil(t, 2*time.Second, "second pending prompt listed", func() bool {
		var list struct {
			Prompts []chat.PendingPrompt `json:"prompts"`
		}
		if cli.Call(ctx, rpcv1.MethodChatPromptList, map[string]any{"session_id": "s-perm"}, &list) != nil {
			return false
		}
		if len(list.Prompts) == 1 {
			allowPromptID = list.Prompts[0].PromptID
			return true
		}
		return false
	})
	if err := cli.Call(ctx, rpcv1.MethodChatPromptResolve, map[string]any{
		"session_id": "s-perm",
		"prompt_id":  allowPromptID,
		"decision":   "approve",
		"scope":      "once",
	}, nil); err != nil {
		t.Fatalf("chat.prompt.resolve(approve): %v", err)
	}
	select {
	case out := <-allowCh:
		if out.err != nil || !out.dec.Allow || out.dec.Cancel {
			t.Fatalf("expected Allow=true Cancel=false on approve, got (%+v, %v)", out.dec, out.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for approved onInbound")
	}
}

func writeAGUISSEEvent(w http.ResponseWriter, ev map[string]any) {
	raw, _ := json.Marshal(ev)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func TestChatLiveAGUIDispatchEndToEnd(t *testing.T) {
	const authHeader = "x-agui-test-token"
	const authToken = "agui-wiring-token-42"

	var reqMu sync.Mutex
	var gotAuth string
	var gotUserText string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(authHeader) != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"defaultModel":"agui-v1","models":[{"id":"agui-v1","displayName":"AG-UI v1"}]}`))
			return
		}
		var input struct {
			ThreadID string `json:"threadId"`
			RunID    string `json:"runId"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reqMu.Lock()
		gotAuth = r.Header.Get(authHeader)
		if n := len(input.Messages); n > 0 {
			if s, ok := input.Messages[n-1].Content.(string); ok {
				gotUserText = s
			}
		}
		reqMu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeAGUISSEEvent(w, map[string]any{
			"type":     "RUN_STARTED",
			"threadId": input.ThreadID,
			"runId":    input.RunID,
		})
		writeAGUISSEEvent(w, map[string]any{
			"type":      "TEXT_MESSAGE_START",
			"messageId": "agui-msg-1",
		})
		writeAGUISSEEvent(w, map[string]any{
			"type":      "TEXT_MESSAGE_CONTENT",
			"messageId": "agui-msg-1",
			"delta":     "Hello from ",
		})
		writeAGUISSEEvent(w, map[string]any{
			"type":      "TEXT_MESSAGE_CONTENT",
			"messageId": "agui-msg-1",
			"delta":     "AG-UI!",
		})
		writeAGUISSEEvent(w, map[string]any{
			"type":      "TEXT_MESSAGE_END",
			"messageId": "agui-msg-1",
		})
		writeAGUISSEEvent(w, map[string]any{
			"type":     "RUN_FINISHED",
			"threadId": input.ThreadID,
			"runId":    input.RunID,
		})
	}))
	defer srv.Close()

	t.Setenv("NEOWARP_AGUI_URL", srv.URL)
	t.Setenv("AGUI_AUTH_HEADER", authHeader)
	t.Setenv("AGUI_AUTH_TOKEN", authToken)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: true},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var models catalog.Entry
	if err := cli.Call(ctx, rpcv1.MethodChatModelsList, map[string]any{"agent_kind": "agui"}, &models); err != nil {
		t.Fatalf("chat.models.list(agui): %v", err)
	}
	if models.DefaultModel != "agui-v1" || len(models.Models) != 1 {
		t.Fatalf("unexpected agui models probe result: %+v", models)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "sess-agui-1",
		"workspace_dir": t.TempDir(),
		"provider_kind": "agui",
	}, nil); err != nil {
		t.Fatalf("chat.session.create(agui): %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "sess-agui-1",
		"message_id": "m-agui-1",
		"text":       "ping agui",
	}, nil); err != nil {
		t.Fatalf("chat.session.send(agui): %v", err)
	}

	var assistantPayload string
	waitUntil(t, 3*time.Second, "agui assistant reply persisted", func() bool {
		var page chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "sess-agui-1"}, &page) != nil {
			return false
		}
		for _, it := range page.Items {
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "Hello from AG-UI!") {
				assistantPayload = it.PayloadJSON
				return true
			}
		}
		return false
	})

	reqMu.Lock()
	auth := gotAuth
	userText := gotUserText
	reqMu.Unlock()
	if auth != authToken || userText != "ping agui" || !strings.Contains(assistantPayload, "Hello from AG-UI!") {
		t.Fatalf("unexpected round-trip state: auth=%q userText=%q payload=%q", auth, userText, assistantPayload)
	}
}

type testAGUIMemSealer struct{}

func (testAGUIMemSealer) Available() bool                 { return true }
func (testAGUIMemSealer) Seal(p []byte) ([]byte, error)   { return append([]byte("S:"), p...), nil }
func (testAGUIMemSealer) Unseal(c []byte) ([]byte, error) { return append([]byte(nil), c[2:]...), nil }

func TestBotAGUICreateSealedCredentialProbeAndLiveChatEndToEnd(t *testing.T) {
	const authHeader = "X-Bot-AGUI-Key"
	const authToken = "agui-sealed-bot-secret-99"

	var mu sync.Mutex
	var gotModelsAuth, gotRunAuth, gotUserText string
	var otherHostAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			mu.Lock()
			gotModelsAuth = r.Header.Get(authHeader)
			mu.Unlock()
			if r.Header.Get(authHeader) != authToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"defaultModel":"bot-agui-v2","models":[{"id":"bot-agui-v2","displayName":"Bot AG-UI v2"}]}`))
			return
		}
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotRunAuth = r.Header.Get(authHeader)
		for i := len(body.Messages) - 1; i >= 0; i-- {
			if body.Messages[i].Role == "user" {
				if s, ok := body.Messages[i].Content.(string); ok {
					gotUserText = s
				}
				break
			}
		}
		mu.Unlock()
		if r.Header.Get(authHeader) != authToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeAGUISSEEvent(w, map[string]any{"type": "RUN_STARTED", "threadId": "th-bot", "runId": "run-bot"})
		writeAGUISSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_START", "messageId": "m1", "role": "assistant"})
		writeAGUISSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m1", "delta": "Bot AG-UI reply!"})
		writeAGUISSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_END", "messageId": "m1"})
		writeAGUISSEEvent(w, map[string]any{"type": "RUN_FINISHED", "threadId": "th-bot", "runId": "run-bot"})
	}))
	defer srv.Close()

	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		otherHostAuth = r.Header.Get(authHeader)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"defaultModel":"other-v1","models":[{"id":"other-v1","displayName":"Other"}]}`))
	}))
	defer otherSrv.Close()

	t.Setenv("NEOWARP_AGUI_URL", "")
	t.Setenv("AGUI_AUTH_HEADER", "")
	t.Setenv("AGUI_AUTH_TOKEN", "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	credStore := relay.NewCredentialStore(dataDir, testAGUIMemSealer{})
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			RelayConfig:        &relay.RelayConfig{Store: credStore},
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:             "bad-agui",
		Name:             "Bad AG-UI",
		Agent:            "agui",
		CLIHomeOverrides: map[string]string{"agui": "https://user:pass@example.com/agui"},
	}, nil); err == nil {
		t.Fatal("expected bot.create to reject URL with embedded credentials")
	}

	var created rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:  "remote-agui",
		Name:  "Remote AG-UI",
		Agent: "agui",
		CLIHomeOverrides: map[string]string{
			"agui":             srv.URL,
			"agui_auth_header": authHeader,
		},
		AGUIAuthToken: authToken,
	}, &created); err != nil {
		t.Fatalf("bot.create(agui): %v", err)
	}
	if !created.AGUIHasAuthToken {
		t.Fatalf("expected AGUIHasAuthToken=true, got %+v", created)
	}
	rawBotJSON, err := os.ReadFile(filepath.Join(created.Folder, "bot.json"))
	if err != nil {
		t.Fatalf("read bot.json: %v", err)
	}
	if strings.Contains(string(rawBotJSON), authToken) {
		t.Fatalf("bot.json must never store plaintext AG-UI auth token: %s", string(rawBotJSON))
	}

	var models catalog.Entry
	if err := cli.Call(ctx, rpcv1.MethodChatModelsList, map[string]any{
		"agent_kind": "agui",
		"bot_id":     created.ID,
	}, &models); err != nil {
		t.Fatalf("chat.models.list(bot_id): %v", err)
	}
	if models.DefaultModel != "bot-agui-v2" || len(models.Models) != 1 {
		t.Fatalf("unexpected bot AG-UI models: %+v", models)
	}

	var otherModels catalog.Entry
	if err := cli.Call(ctx, rpcv1.MethodChatModelsList, map[string]any{
		"agent_kind":  "agui",
		"bot_id":      created.ID,
		"account_key": otherSrv.URL,
		"input_stamp": "other-host",
	}, &otherModels); err != nil {
		t.Fatalf("chat.models.list(other host): %v", err)
	}
	mu.Lock()
	leakedAuth := otherHostAuth
	mAuth := gotModelsAuth
	mu.Unlock()
	if leakedAuth != "" {
		t.Fatalf("saved AG-UI token must never be forwarded to a different endpoint URL, got %q", leakedAuth)
	}
	if mAuth != authToken {
		t.Fatalf("expected /models auth %q, got %q", authToken, mAuth)
	}

	var sessRec rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID:        created.ID,
		ChatID:       "default",
		WorkspaceDir: created.Folder,
		IsHome:       true,
	}, &sessRec); err != nil {
		t.Fatalf("bot.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": sessRec.SessionID,
		"message_id": "m-bot-agui-1",
		"text":       "hello bot agui",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}
	waitUntil(t, 3*time.Second, "bot agui reply persisted", func() bool {
		var page chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": sessRec.SessionID}, &page) != nil {
			return false
		}
		for _, it := range page.Items {
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "Bot AG-UI reply!") {
				return true
			}
		}
		return false
	})
	mu.Lock()
	rAuth := gotRunAuth
	uText := gotUserText
	mu.Unlock()
	if rAuth != authToken || uText != "hello bot agui" {
		t.Fatalf("unexpected bot AG-UI run state: auth=%q text=%q", rAuth, uText)
	}

	var updated rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
		BotID:              created.ID,
		ClearAGUIAuthToken: true,
	}, &updated); err != nil {
		t.Fatalf("bot.update(clear token): %v", err)
	}
	if updated.AGUIHasAuthToken {
		t.Fatalf("expected AGUIHasAuthToken=false after ClearAGUIAuthToken, got %+v", updated)
	}
}

func TestChatAttachmentUploadDedupAndSendPartsForwarding(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var reqMu sync.Mutex
	var capturedReqs []adapters.PromptRequest
	gotReq := make(chan adapters.PromptRequest, 4)

	factory := func(providerKind string) (adapters.Adapter, error) {
		return &scriptedLiveAdapter{
			provider: providerKind,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				ls := &scriptedLiveSession{
					sid:     "att-stub-1",
					onEvent: cfg.OnEvent,
				}
				ls.sendFn = func(_ context.Context, req adapters.PromptRequest, self *scriptedLiveSession) error {
					reqMu.Lock()
					capturedReqs = append(capturedReqs, req)
					reqMu.Unlock()
					gotReq <- req
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-att"})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-att", Delta: "received"})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-att"})
					return nil
				}
				return ls, nil
			},
		}, nil
	}

	dataDir := t.TempDir()
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: true, AdapterFactory: factory},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("empty upload = %v, want CodeInvalidParams", err)
	}
	err = cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{
		SourcePath: filepath.Join(t.TempDir(), "does-not-exist.txt"),
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeNotFound {
		t.Fatalf("missing source_path = %v, want CodeNotFound", err)
	}
	err = cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{
		SourcePath: t.TempDir(),
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("directory source_path = %v, want CodeInvalidParams", err)
	}
	err = cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{
		DataBase64: "!!!not-valid-base64!!!",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("invalid base64 = %v, want CodeInvalidParams", err)
	}

	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "notes.txt")
	noteBytes := []byte("hello staged attachment")
	if err := os.WriteFile(srcFile, noteBytes, 0o600); err != nil {
		t.Fatalf("write source file: %v", err)
	}

	var up1 rpcv1.ChatAttachmentUploadResult
	if err := cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{
		SessionID:  "sess-att-1",
		SourcePath: srcFile,
	}, &up1); err != nil {
		t.Fatalf("chat.attachment.upload(source_path): %v", err)
	}
	attRoot := filepath.Join(dataDir, "chat-attachments")
	if up1.Deduplicated || up1.Attachment.ID == "" || up1.Attachment.Name != "notes.txt" ||
		up1.Attachment.SizeBytes != int64(len(noteBytes)) || up1.Attachment.SHA256 == "" ||
		up1.Attachment.MimeType != "text/plain" || !attachments.IsInsidePasteFolder(attRoot, up1.Attachment.Path) {
		t.Fatalf("unexpected first upload result: %+v", up1)
	}
	stagedBytes, err := os.ReadFile(up1.Attachment.Path)
	if err != nil || string(stagedBytes) != string(noteBytes) {
		t.Fatalf("staged file mismatch: bytes=%q err=%v", string(stagedBytes), err)
	}

	var upDup rpcv1.ChatAttachmentUploadResult
	if err := cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{
		SessionID:  "sess-att-1",
		Name:       "copy.txt",
		DataBase64: base64.StdEncoding.EncodeToString(noteBytes),
	}, &upDup); err != nil {
		t.Fatalf("chat.attachment.upload(dedup): %v", err)
	}
	if !upDup.Deduplicated || upDup.Attachment.ID != up1.Attachment.ID ||
		upDup.Attachment.Path != up1.Attachment.Path || upDup.Attachment.SHA256 != up1.Attachment.SHA256 {
		t.Fatalf("expected content-hash dedup reuse, got %+v vs %+v", upDup, up1)
	}

	imgBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 1}
	imgB64 := base64.StdEncoding.EncodeToString(imgBytes)
	var upImg rpcv1.ChatAttachmentUploadResult
	if err := cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{
		SessionID:  "sess-att-1",
		Name:       "shot.png",
		DataBase64: imgB64,
	}, &upImg); err != nil {
		t.Fatalf("chat.attachment.upload(image): %v", err)
	}
	if upImg.Attachment.MimeType != "image/png" {
		t.Fatalf("expected image/png mime_type, got %+v", upImg.Attachment)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "sess-att-1",
		"workspace_dir": t.TempDir(),
		"provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}

	err = cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "sess-att-1",
		"message_id": "m-empty",
		"text":       "   ",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("empty text and attachments = %v, want CodeInvalidParams", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id":  "sess-att-1",
		"message_id":  "m-att-only",
		"text":        "",
		"attachments": []rpcv1.ChatAttachmentRef{up1.Attachment, upImg.Attachment},
	}, nil); err != nil {
		t.Fatalf("chat.session.send with attachments only: %v", err)
	}

	var dispatched adapters.PromptRequest
	select {
	case dispatched = <-gotReq:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stub adapter Send")
	}
	if len(dispatched.Parts) != 2 {
		t.Fatalf("len(Parts) = %d, want 2 (%+v)", len(dispatched.Parts), dispatched.Parts)
	}
	pFile := dispatched.Parts[0]
	if pFile.Type != "file" || pFile.FilePath != up1.Attachment.Path ||
		pFile.MIMEType != "text/plain" || !strings.Contains(pFile.Text, "notes.txt") {
		t.Fatalf("unexpected file ContentPart: %+v", pFile)
	}
	pImg := dispatched.Parts[1]
	if pImg.Type != "image" || pImg.FilePath != upImg.Attachment.Path ||
		pImg.MIMEType != "image/png" || pImg.Data != imgB64 {
		t.Fatalf("unexpected image ContentPart: %+v", pImg)
	}

	var page chatjournal.HistoryPage
	if err := cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "sess-att-1"}, &page); err != nil {
		t.Fatalf("chat.history.page: %v", err)
	}
	var userPayload map[string]any
	for _, it := range page.Items {
		if it.ItemID == "m-att-only" {
			if err := json.Unmarshal([]byte(it.PayloadJSON), &userPayload); err != nil {
				t.Fatalf("unmarshal user payload: %v", err)
			}
		}
	}
	if _, hasText := userPayload["text"]; !hasText {
		t.Fatalf("user payload missing backward-compatible text key: %+v", userPayload)
	}
	rawAtts, ok := userPayload["attachments"].([]any)
	if !ok || len(rawAtts) != 2 {
		t.Fatalf("user payload missing persisted attachments: %+v", userPayload)
	}

	var claimCount int
	if err := d.lazyDB.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM chat_attachment_claims WHERE session_id = ?`, "sess-att-1",
	).Scan(&claimCount); err != nil || claimCount != 2 {
		t.Fatalf("expected 2 claimed attachments, got count=%d err=%v", claimCount, err)
	}

	var upGone rpcv1.ChatAttachmentUploadResult
	if err := cli.Call(ctx, rpcv1.MethodChatAttachmentUpload, rpcv1.ChatAttachmentUploadParams{
		SessionID:  "sess-att-1",
		Name:       "gone.txt",
		DataBase64: base64.StdEncoding.EncodeToString([]byte("ephemeral-payload")),
	}, &upGone); err != nil {
		t.Fatalf("upload gone.txt: %v", err)
	}
	if err := os.Remove(upGone.Attachment.Path); err != nil {
		t.Fatalf("remove staged file: %v", err)
	}
	err = cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id":  "sess-att-1",
		"message_id":  "m-gone",
		"text":        "use deleted file",
		"attachments": []rpcv1.ChatAttachmentRef{upGone.Attachment},
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("expired attachment send = %v, want CodeOperationConflict", err)
	}
}

func TestChatHandoffCommitRequiresTargetAcceptance(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	factory := func(providerKind string) (adapters.Adapter, error) {
		return &scriptedLiveAdapter{
			provider: providerKind,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				ls := &scriptedLiveSession{
					sid:     providerKind + "-live-1",
					onEvent: cfg.OnEvent,
				}
				ls.sendFn = func(_ context.Context, req adapters.PromptRequest, self *scriptedLiveSession) error {
					if req.Text == "fail-first" {
						return errors.New("provider rejected first turn")
					}
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-ho"})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-ho", Delta: providerKind + ":" + req.Text})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-ho"})
					return nil
				}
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
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":                  "s-ho",
		"workspace_dir":       t.TempDir(),
		"provider_kind":       "codex",
		"provider_session_id": "codex-orig-1",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}

	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":      "s-ho",
		"target_agent":    "antigravity",
		"permission_mode": "ask",
		"commit":          true,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("same-RPC switch+commit = %v, want CodeOperationConflict", err)
	}

	var gotSess struct {
		Session chatjournal.Session `json:"session"`
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-ho"}, &gotSess); err != nil {
		t.Fatalf("chat.session.get: %v", err)
	}
	if gotSess.Session.ProviderKind != "codex" || gotSess.Session.ProviderSessionID != "codex-orig-1" {
		t.Fatalf("rejected same-RPC commit mutated session: %+v", gotSess.Session)
	}

	var prepRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":      "s-ho",
		"target_agent":    "antigravity",
		"permission_mode": "ask",
	}, &prepRes); err != nil {
		t.Fatalf("prepare handoff: %v", err)
	}
	if prepRes["context_required"] != true {
		t.Fatalf("expected context_required=true, got %+v", prepRes)
	}

	err = cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":      "s-ho",
		"target_agent":    "antigravity",
		"permission_mode": "ask",
		"commit":          true,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("commit before any target send = %v, want CodeOperationConflict", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-ho",
		"message_id": "m-fail",
		"text":       "fail-first",
	}, nil); err != nil {
		t.Fatalf("send fail-first: %v", err)
	}
	waitUntil(t, 2*time.Second, "rejected first send on target", func() bool {
		var ds string
		_ = d.lazyDB.QueryRowContext(
			ctx, `SELECT dispatch_state FROM chat_submissions WHERE session_id = 's-ho' AND message_id = 'm-fail'`,
		).Scan(&ds)
		return ds == "rejected"
	})
	err = cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":      "s-ho",
		"target_agent":    "antigravity",
		"permission_mode": "ask",
		"commit":          true,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("commit after rejected send = %v, want CodeOperationConflict", err)
	}

	var revertRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":      "s-ho",
		"target_agent":    "codex",
		"permission_mode": "ask",
	}, &revertRes); err != nil {
		t.Fatalf("revert to codex: %v", err)
	}
	if revertRes["restored_original"] != true {
		t.Fatalf("expected restored_original=true after rejected target send, got %+v", revertRes)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":      "s-ho",
		"target_agent":    "antigravity",
		"permission_mode": "ask",
	}, nil); err != nil {
		t.Fatalf("re-prepare handoff: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-ho",
		"message_id": "m-ok",
		"text":       "ok-after",
	}, nil); err != nil {
		t.Fatalf("send ok-after: %v", err)
	}
	waitUntil(t, 2*time.Second, "handoff auto-committed on acceptance", func() bool {
		var got struct {
			Session chatjournal.Session `json:"session"`
		}
		if cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-ho"}, &got) != nil {
			return false
		}
		return got.Session.ProviderKind == "antigravity" && got.Session.ProviderHandoffJSON == ""
	})

	if err := cli.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":              "s-ho",
		"target_agent":            "antigravity",
		"permission_mode":         "ask",
		"commit":                  true,
		"new_provider_session_id": "agy-confirmed",
	}, nil); err != nil {
		t.Fatalf("post-acceptance commit: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-ho"}, &gotSess); err != nil {
		t.Fatalf("chat.session.get after commit: %v", err)
	}
	if gotSess.Session.ProviderSessionID != "agy-confirmed" || gotSess.Session.ProviderHandoffJSON != "" {
		t.Fatalf("unexpected committed session: %+v", gotSess.Session)
	}

	dManual, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions(manual): %v", err)
	}
	defer dManual.Close()

	cliManual := attachTestIPCClient(t, ctx, dManual, nil)
	if err := cliManual.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":                  "s-ho-rpc",
		"workspace_dir":       t.TempDir(),
		"provider_kind":       "codex",
		"provider_session_id": "codex-manual-1",
	}, nil); err != nil {
		t.Fatalf("create s-ho-rpc: %v", err)
	}
	if err := cliManual.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":      "s-ho-rpc",
		"target_agent":    "claude",
		"permission_mode": "ask",
	}, nil); err != nil {
		t.Fatalf("prepare s-ho-rpc: %v", err)
	}
	if err := cliManual.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-ho-rpc",
		"message_id": "m-pending",
		"text":       "hello claude",
	}, nil); err != nil {
		t.Fatalf("send m-pending: %v", err)
	}
	err = cliManual.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":              "s-ho-rpc",
		"target_agent":            "claude",
		"permission_mode":         "ask",
		"commit":                  true,
		"new_provider_session_id": "claude-new-1",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("RPC commit while submission pending = %v, want CodeOperationConflict", err)
	}
	if _, err := dManual.lazyDB.ExecContext(ctx, `
		UPDATE chat_submissions SET dispatch_state = 'accepted'
		WHERE session_id = 's-ho-rpc' AND message_id = 'm-pending' AND current = 1`,
	); err != nil {
		t.Fatalf("mark m-pending accepted: %v", err)
	}
	var commitRes map[string]any
	if err := cliManual.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":              "s-ho-rpc",
		"target_agent":            "claude",
		"permission_mode":         "ask",
		"commit":                  true,
		"new_provider_session_id": "claude-new-1",
	}, &commitRes); err != nil {
		t.Fatalf("RPC commit after submission accepted: %v", err)
	}
	if commitRes["context_required"] != false {
		t.Fatalf("expected context_required=false after commit, got %+v", commitRes)
	}
	if err := cliManual.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-ho-rpc"}, &gotSess); err != nil {
		t.Fatalf("get s-ho-rpc after commit: %v", err)
	}
	if gotSess.Session.ProviderSessionID != "claude-new-1" || gotSess.Session.ProviderHandoffJSON != "" {
		t.Fatalf("unexpected s-ho-rpc state after RPC commit: %+v", gotSess.Session)
	}
}

func TestChatJournalUpsertFlushesCoalescerHookBeforeApproval(t *testing.T) {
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

	type notif struct {
		SessionID string                `json:"session_id"`
		Event     chatjournal.WireEvent `json:"event"`
	}
	evCh := make(chan notif, 8)
	cli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodChatEvent {
			return
		}
		var n notif
		if json.Unmarshal(params, &n) == nil {
			evCh <- n
		}
	})

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "s-hook",
		"workspace_dir": t.TempDir(),
		"provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-hook"}, nil); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}

	if err := d.PublishChatDelta(
		ctx, "s-hook", "epoch-1", "asst-hook", chatjournal.ItemKindMessage, "assistant", "turn-1", "buffered-before-approval",
	); err != nil {
		t.Fatalf("PublishChatDelta: %v", err)
	}
	d.chatSvc.PersistItem(
		ctx, "s-hook", "epoch-1", "appr-hook", "turn-1",
		chatjournal.ItemKindApproval, "system", "pending", "approve command",
	)

	select {
	case got := <-evCh:
		if got.SessionID != "s-hook" || len(got.Event.Items) != 1 || got.Event.Items[0].Text != "buffered-before-approval" {
			t.Fatalf("unexpected flushed delta event: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for UpsertItem hook to flush buffered chat delta")
	}

	var page chatjournal.HistoryPage
	if err := cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-hook"}, &page); err != nil {
		t.Fatalf("chat.history.page: %v", err)
	}
	foundApproval := false
	for _, it := range page.Items {
		if it.ItemID == "appr-hook" && it.Kind == chatjournal.ItemKindApproval {
			foundApproval = true
		}
	}
	if !foundApproval {
		t.Fatalf("expected appr-hook persisted in journal, got %+v", page.Items)
	}
}

type optionsTrackingSession struct {
	sid     string
	onEvent func(adapters.SessionEvent)
	mu      sync.Mutex
	models  []string
	efforts []string
	perms   []adapters.PermissionMode
	sends   []adapters.PromptRequest
	sendFn  func(ctx context.Context, req adapters.PromptRequest, s *optionsTrackingSession) error
}

func (s *optionsTrackingSession) SessionID() string { return s.sid }

func (s *optionsTrackingSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	s.mu.Lock()
	s.sends = append(s.sends, req)
	fn := s.sendFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, s)
	}
	if s.onEvent != nil {
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + req.Text})
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-" + req.Text, Delta: "ack:" + req.Text})
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-" + req.Text})
	}
	return nil
}

func (s *optionsTrackingSession) Interrupt(context.Context) error { return nil }

func (s *optionsTrackingSession) SetModel(_ context.Context, model, effort string) error {
	s.mu.Lock()
	s.models = append(s.models, model)
	s.efforts = append(s.efforts, effort)
	s.mu.Unlock()
	return nil
}

func (s *optionsTrackingSession) SetPermissionMode(_ context.Context, mode adapters.PermissionMode) error {
	s.mu.Lock()
	s.perms = append(s.perms, mode)
	s.mu.Unlock()
	return nil
}

func (s *optionsTrackingSession) Close(context.Context) error { return nil }

func TestChatSessionUpdateQueueSteerDrainAndRestartRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var liveSessions []*optionsTrackingSession
	turn1Started := make(chan struct{}, 1)
	releaseTurn1 := make(chan struct{})
	steeredCh := make(chan string, 2)

	factory := func(providerKind string) (adapters.Adapter, error) {
		return &scriptedLiveAdapter{
			provider: providerKind,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				ls := &optionsTrackingSession{sid: providerKind + "-opt-1", onEvent: cfg.OnEvent}
				ls.sendFn = func(_ context.Context, req adapters.PromptRequest, self *optionsTrackingSession) error {
					if req.Steer {
						steeredCh <- req.Text
						return nil
					}
					if req.Text == "hold-turn-1" {
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-hold"})
						select {
						case turn1Started <- struct{}{}:
						default:
						}
						<-releaseTurn1
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-hold", Delta: "done-1"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-hold"})
						return nil
					}
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + req.Text})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-" + req.Text, Delta: "reply:" + req.Text})
					self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-" + req.Text})
					return nil
				}
				mu.Lock()
				liveSessions = append(liveSessions, ls)
				mu.Unlock()
				return ls, nil
			},
		}, nil
	}

	dataDir := t.TempDir()
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: true, AdapterFactory: factory},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)
	ws := t.TempDir()

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-opt", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create s-opt: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-pi", "workspace_dir": ws, "provider_kind": "pi",
	}, nil); err != nil {
		t.Fatalf("create s-pi: %v", err)
	}

	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodChatSessionUpdate, map[string]any{
		"session_id":      "s-pi",
		"permission_mode": "ask",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("pi non-full-access update = %v, want CodeCapabilityDenied", err)
	}

	var upd chat.SessionSnapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSessionUpdate, map[string]any{
		"session_id":      "s-opt",
		"permission_mode": "full-access",
		"model":           "gemini-neon",
		"effort":          "high",
		"fast":            true,
		"plan_mode":       true,
		"thread_goal":     "Ship Wave 1",
	}, &upd); err != nil {
		t.Fatalf("chat.session.update: %v", err)
	}
	if upd.PermissionMode != "full-access" || upd.Model != "gemini-neon" || upd.Effort != "high" ||
		!upd.Fast || !upd.PlanMode || upd.ThreadGoal == nil || upd.ThreadGoal.Text != "Ship Wave 1" {
		t.Fatalf("unexpected updated snapshot: %+v", upd)
	}

	var send1 chat.SendResult
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id":      "s-opt",
		"message_id":      "m-hold",
		"text":            "hold-turn-1",
		"permission_mode": "full-access",
	}, &send1); err != nil {
		t.Fatalf("send hold-turn-1: %v", err)
	}
	if send1.Admission.EffectiveMode != delivery.PermissionFullAccess {
		t.Fatalf("Send clamped updated full-access to %q", send1.Admission.EffectiveMode)
	}
	<-turn1Started

	var liveGet chat.SessionSnapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-opt"}, &liveGet); err != nil {
		t.Fatalf("chat.session.get(live): %v", err)
	}
	if !liveGet.Busy || liveGet.ActiveTurnItemID != "turn-hold" || liveGet.Model != "gemini-neon" || liveGet.Effort != "high" {
		t.Fatalf("unexpected live session.get snapshot: %+v", liveGet)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionUpdate, map[string]any{
		"session_id": "s-opt",
		"model":      "gpt-5.4",
		"effort":     "low",
	}, nil); err != nil {
		t.Fatalf("chat.session.update(live model): %v", err)
	}
	mu.Lock()
	activeLS := liveSessions[0]
	mu.Unlock()
	activeLS.mu.Lock()
	gotModels := append([]string(nil), activeLS.models...)
	gotEfforts := append([]string(nil), activeLS.efforts...)
	activeLS.mu.Unlock()
	if len(gotModels) == 0 || gotModels[len(gotModels)-1] != "gpt-5.4" || gotEfforts[len(gotEfforts)-1] != "low" {
		t.Fatalf("live SetModel not propagated: models=%v efforts=%v", gotModels, gotEfforts)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSteer, map[string]any{
		"session_id": "s-opt",
		"message_id": "m-direct-steer",
		"text":       "steer-without-flag",
	}, nil); err != nil {
		t.Fatalf("chat.session.steer without explicit child_ready failed: %v", err)
	}
	select {
	case got := <-steeredCh:
		if got != "steer-without-flag" {
			t.Fatalf("steered text = %q, want steer-without-flag", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live steer")
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-opt", "message_id": "q-slash", "text": "/compact", "force_queue": true,
	}, nil); err != nil {
		t.Fatalf("queue slash: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-opt", "message_id": "q-steer", "text": "steer-card", "force_queue": true,
	}, nil); err != nil {
		t.Fatalf("queue steer-card: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-opt", "message_id": "q-drain", "text": "auto-drained", "force_queue": true,
	}, nil); err != nil {
		t.Fatalf("queue auto-drained: %v", err)
	}

	err = cli.Call(ctx, rpcv1.MethodChatQueueSteer, map[string]any{
		"session_id": "s-opt", "message_id": "q-slash",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("queue.steer on slash card = %v, want CodeOperationConflict", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatQueueRemove, map[string]any{
		"session_id": "s-opt", "message_id": "q-slash",
	}, nil); err != nil {
		t.Fatalf("remove slash card: %v", err)
	}

	var qSteerRes chat.SteerQueuedCardResult
	if err := cli.Call(ctx, rpcv1.MethodChatQueueSteer, map[string]any{
		"session_id": "s-opt", "message_id": "q-steer",
	}, &qSteerRes); err != nil {
		t.Fatalf("chat.queue.steer: %v", err)
	}
	if !qSteerRes.OK || qSteerRes.MessageID != "q-steer" || qSteerRes.SteerTurnItemID != "turn-hold" {
		t.Fatalf("unexpected queue steer result: %+v", qSteerRes)
	}
	select {
	case got := <-steeredCh:
		if got != "steer-card" {
			t.Fatalf("queue steered text = %q, want steer-card", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued steer dispatch")
	}

	close(releaseTurn1)
	waitUntil(t, 3*time.Second, "queued card auto-drained after completeLiveTurn", func() bool {
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-opt"}, &p) != nil {
			return false
		}
		for _, it := range p.Items {
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "reply:auto-drained") {
				return true
			}
		}
		return false
	})

	if err := cli.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": "s-opt"}, nil); err != nil {
		t.Fatalf("stop idle s-opt: %v", err)
	}
	var idleStopSnap chat.SessionSnapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-opt"}, &idleStopSnap); err != nil {
		t.Fatalf("get idle stop snap: %v", err)
	}
	if idleStopSnap.QueuePause != nil && idleStopSnap.QueuePause.IsPaused() {
		t.Fatalf("stopping with empty queue must not pause queue: %+v", idleStopSnap.QueuePause)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-opt", "message_id": "q-resume", "text": "after-resume", "force_queue": true,
	}, nil); err != nil {
		t.Fatalf("queue card before stop: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": "s-opt"}, nil); err != nil {
		t.Fatalf("stop s-opt with queued card: %v", err)
	}
	var pausedSnap chat.SessionSnapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-opt"}, &pausedSnap); err != nil {
		t.Fatalf("get paused snap: %v", err)
	}
	if pausedSnap.QueuePause == nil || !pausedSnap.QueuePause.HasReason(delivery.PauseStopped) {
		t.Fatalf("expected PauseStopped when stopping with queued card: %+v", pausedSnap.QueuePause)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatQueueResume, map[string]any{"session_id": "s-opt"}, nil); err != nil {
		t.Fatalf("queue.resume: %v", err)
	}
	waitUntil(t, 3*time.Second, "ResumeQueue drained q-resume", func() bool {
		var p chatjournal.HistoryPage
		if cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "s-opt"}, &p) != nil {
			return false
		}
		for _, it := range p.Items {
			if it.Role == "assistant" && strings.Contains(it.PayloadJSON, "reply:after-resume") {
				return true
			}
		}
		return false
	})

	if _, err := d.lazyDB.ExecContext(ctx, `
		UPDATE chat_state SET active_turn_item_id = 'turn-crashed' WHERE session_id = 's-opt'`); err != nil {
		t.Fatalf("seed crashed turn state: %v", err)
	}
	nowRaw := chatjournal.FormatTime(time.Now().UTC())
	if _, err := d.lazyDB.ExecContext(ctx, `
		INSERT INTO chat_items (
			session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
			kind, role, lifecycle_state, payload_json, created_at, updated_at
		) VALUES
		('s-opt', 'epoch-1', 'turn-crashed', 900, 1, 900, 'turn-crashed', 'turn', '', 'running', '{}', ?, ?),
		('s-opt', 'epoch-1', 'think-crashed', 901, 1, 901, 'turn-crashed', 'message', 'reasoning', 'running', '{"text":"stale"}', ?, ?)`,
		nowRaw, nowRaw, nowRaw, nowRaw,
	); err != nil {
		t.Fatalf("seed crashed running items: %v", err)
	}
	if err := d.chatSvc.RecoverOnRestart(ctx); err != nil {
		t.Fatalf("RecoverOnRestart: %v", err)
	}
	var afterRec chat.SessionSnapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "s-opt"}, &afterRec); err != nil {
		t.Fatalf("get after recovery: %v", err)
	}
	if afterRec.Busy || afterRec.ActiveTurnItemID != "" {
		t.Fatalf("expected active turn cleared on RecoverOnRestart, got %+v", afterRec)
	}
	var thinkLC string
	if err := d.lazyDB.QueryRowContext(ctx,
		`SELECT lifecycle_state FROM chat_items WHERE session_id = 's-opt' AND item_id = 'think-crashed'`,
	).Scan(&thinkLC); err != nil || thinkLC != "interrupted" {
		t.Fatalf("orphaned running reasoning item = (%q, %v), want interrupted", thinkLC, err)
	}
}

func TestChatResubscribeResetsEncoderAndSessionClearRPC(t *testing.T) {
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

	type chatNotif struct {
		SessionID string                `json:"session_id"`
		Event     chatjournal.WireEvent `json:"event"`
	}
	evCh := make(chan chatNotif, 16)
	cli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodChatEvent {
			return
		}
		var n chatNotif
		if json.Unmarshal(params, &n) == nil {
			evCh <- n
		}
	})

	ws := t.TempDir()
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-resub", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-resub"}, nil); err != nil {
		t.Fatalf("subscribe 1: %v", err)
	}
	if err := d.PublishChatDelta(ctx, "s-resub", "", "a-1", chatjournal.ItemKindMessage, "assistant", "t-1", "Hello"); err != nil {
		t.Fatalf("delta 1: %v", err)
	}
	d.FlushChatStream("s-resub")
	select {
	case <-evCh:
	case <-time.After(2 * time.Second):
		t.Fatal("missing frame 1")
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-resub"}, nil); err != nil {
		t.Fatalf("resubscribe: %v", err)
	}
	if err := d.PublishChatDelta(ctx, "s-resub", "", "a-1", chatjournal.ItemKindMessage, "assistant", "t-1", " world"); err != nil {
		t.Fatalf("delta 2: %v", err)
	}
	d.FlushChatStream("s-resub")
	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true})
	select {
	case n := <-evCh:
		if len(n.Event.Items) != 1 || n.Event.Items[0].TextAppend != nil || n.Event.Items[0].Text != "Hello world" {
			t.Fatalf("resubscribe must reset encoder and send full baseline, got %+v", n.Event)
		}
		if _, err := dec.Decode(n.Event); err != nil {
			t.Fatalf("fresh decoder failed after resubscribe: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing frame 2 after resubscribe")
	}

	var clearRes chat.ClearSessionResult
	if err := cli.Call(ctx, rpcv1.MethodChatSessionClear, map[string]any{"session_id": "s-resub"}, &clearRes); err != nil {
		t.Fatalf("chat.session.clear: %v", err)
	}
	if !clearRes.OK || clearRes.ContextBoundary <= 0 || clearRes.DividerItemID == "" {
		t.Fatalf("unexpected clear RPC result: %+v", clearRes)
	}
	select {
	case n := <-evCh:
		if n.Event.TurnRunning || len(n.Event.Items) != 1 || n.Event.Items[0].ItemID != clearRes.DividerItemID {
			t.Fatalf("unexpected clear wire event: %+v", n.Event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing clear wire event")
	}
}

func TestChatSubscribeIncludeLiveSnapshotOverRPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var onEvent func(adapters.SessionEvent)
	turnReady := make(chan struct{}, 1)
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &daemonTestAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						onEvent = cfg.OnEvent
						return &daemonTestLiveSession{
							id: "rpc-snap",
							sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-rpc-snap"})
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
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli1 := attachTestIPCClient(t, ctx, d, nil)
	if err := cli1.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-rpc-snap", "workspace_dir": t.TempDir(), "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := cli1.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-rpc-snap", "message_id": "m-1", "text": "go",
	}, nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	<-turnReady

	onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-rpc-snap", Delta: "Mid-turn "})
	onEvent(adapters.SessionEvent{Kind: adapters.EventCompactionStart})
	d.FlushChatStream("s-rpc-snap")

	type chatNotif struct {
		SessionID string                `json:"session_id"`
		Event     chatjournal.WireEvent `json:"event"`
	}
	evCh := make(chan chatNotif, 16)
	cli2 := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodChatEvent {
			return
		}
		var n chatNotif
		if json.Unmarshal(params, &n) == nil {
			evCh <- n
		}
	})

	var subResp struct {
		OK           bool                   `json:"ok"`
		LiveSnapshot *chatjournal.WireEvent `json:"live_snapshot"`
	}
	if err := cli2.Call(ctx, rpcv1.MethodChatSubscribe, rpcv1.ChatSubscribeParams{
		SessionID:           "s-rpc-snap",
		IncludeLiveSnapshot: true,
	}, &subResp); err != nil {
		t.Fatalf("chat.subscribe with snapshot: %v", err)
	}
	if !subResp.OK || subResp.LiveSnapshot == nil || subResp.LiveSnapshot.Type != chatjournal.WireEventSnapshot {
		t.Fatalf("expected live_snapshot in subscribe response, got %+v", subResp)
	}

	onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-rpc-snap", Delta: "catchup!"})
	d.FlushChatStream("s-rpc-snap")
	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-rpc-snap"})

	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true})
	sawSnapshot := false
	gotFull := false
	timeout := time.After(3 * time.Second)
	for !gotFull {
		select {
		case n := <-evCh:
			decoded, derr := dec.Decode(n.Event)
			if derr != nil {
				t.Fatalf("Decode chat.event failed (%v): %+v", derr, n.Event)
			}
			if decoded.Type == chatjournal.WireEventSnapshot {
				sawSnapshot = true
				if decoded.Compacting == nil || !*decoded.Compacting {
					t.Fatalf("expected compacting=true on snapshot notification, got %+v", decoded.Compacting)
				}
			}
			for _, it := range decoded.Items {
				if it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" && it.Text == "Mid-turn catchup!" {
					gotFull = true
				}
			}
		case <-timeout:
			t.Fatalf("timed out waiting for reconstructed mid-turn text (sawSnapshot=%v)", sawSnapshot)
		}
	}
	if !sawSnapshot {
		t.Fatal("did not receive WireEventSnapshot notification as first frame")
	}
}

func TestResolveSessionMCPServersScopesAntigravityNames(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: true},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	d.mcpSrv.SetPolicy(true, false)
	db, err := d.ensureDB(ctx)
	if err != nil {
		t.Fatalf("ensureDB: %v", err)
	}
	sess := chatjournal.Session{ID: "chat-agy-mcp", ProviderKind: "antigravity"}
	s1 := d.resolveSessionMCPServers(ctx, db, sess, "antigravity")
	s2 := d.resolveSessionMCPServers(ctx, db, sess, "agy")
	if len(s1) != 1 || len(s2) != 1 {
		t.Fatalf("expected 1 ADE MCP spec for antigravity/agy, got %+v / %+v", s1, s2)
	}
	wantPrefix := mcpserver.DefaultServerName + "_"
	if !strings.HasPrefix(s1[0].Name, wantPrefix) || s1[0].Name != s2[0].Name {
		t.Fatalf("expected stable scoped %s<8hex> name across antigravity/agy, got %q vs %q",
			wantPrefix, s1[0].Name, s2[0].Name)
	}
}

func TestChatSwarmRPCGetWatchTranscriptAndDisconnectCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	geminiDir := filepath.Join(t.TempDir(), "gemini-home")
	appDataRoot := filepath.Join(geminiDir, "antigravity-cli")
	provSID := "agy-swarm-rpc-1"
	swarmDir := filepath.Join(appDataRoot, "brain", provSID, ".system_generated", "swarm")
	workerLogDir := filepath.Join(appDataRoot, "brain", "worker-conv-1", ".system_generated", "logs")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workerLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(swarmDir, "swarm.json"),
		[]byte(`{"version":1,"backend":"local","swarm_id":"agy-swarm-rpc-1","created_at":"2026-12-25T10:00:00Z"}`), 0o600)
	membersJSON := `{"title":"RPC Smoke Swarm","members":{` +
		`"coordinator":{"conversation_id":"agy-swarm-rpc-1","role":"coordinator","phase":"RUNNING","wake_mode":"mentions","model":"gemini-4-neon-high"},` +
		`"worker-a":{"conversation_id":"worker-conv-1","role":"worker","phase":"RUNNING","wake_mode":"working","model":"gemini-4-neon-high"}}}`
	_ = os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(membersJSON), 0o600)
	_ = os.WriteFile(filepath.Join(swarmDir, "board.jsonl"),
		[]byte(`{"seq":1,"agent":"coordinator","text":"@worker-a Implement RPC","time":"2026-12-25 18:00:01","kind":"brief"}`+"\n"), 0o600)
	workerLine := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
		`"model":"gemini-4-neon-high","content":"Working on RPC"}` + "\n"
	_ = os.WriteFile(filepath.Join(workerLogDir, "transcript.jsonl"), []byte(workerLine), 0o600)

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: false},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var created struct {
		Session chatjournal.Session `json:"session"`
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":                  "chat-swarm-rpc",
		"workspace_dir":       dataDir,
		"provider_kind":       "antigravity",
		"provider_session_id": provSID,
		"account_home":        geminiDir,
	}, &created); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	sessID := created.Session.ID

	var got swarm.Snapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSwarmGet, map[string]any{"session_id": sessID}, &got); err != nil {
		t.Fatalf("chat.swarm.get: %v", err)
	}
	if !got.HasSwarm || got.Title != "RPC Smoke Swarm" || got.TotalPosts != 1 {
		t.Fatalf("unexpected chat.swarm.get snapshot: %+v", got)
	}

	var watched swarm.Snapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": sessID}, &watched); err != nil {
		t.Fatalf("chat.swarm.watch: %v", err)
	}
	if !watched.HasSwarm {
		t.Fatalf("expected chat.swarm.watch to return HasSwarm=true")
	}

	var page swarm.WorkerTranscriptPage
	if err := cli.Call(ctx, rpcv1.MethodChatSwarmWorkerTranscript, map[string]any{
		"session_id": sessID,
		"worker_id":  "worker-a",
	}, &page); err != nil {
		t.Fatalf("chat.swarm.worker.transcript: %v", err)
	}
	if page.WorkerName != "worker-a" || len(page.Items) != 1 || page.Items[0].Text != "Working on RPC" {
		t.Fatalf("unexpected worker transcript: %+v", page)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSwarmWorkerTranscript, map[string]any{
		"session_id": sessID,
		"worker_id":  "../outside-conv",
	}, &page); err == nil {
		t.Fatal("expected unknown/escaped worker_id to fail")
	}

	_ = cli.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.swarmMu.Lock()
		n := len(d.swarmWatchers)
		d.swarmMu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected swarm watcher to be released after IPC client disconnect")
}

func TestChatSwarmPendingWatchPromotesOnProviderBindAndToolObserved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	geminiDir := filepath.Join(t.TempDir(), "gemini-home")
	appDataRoot := filepath.Join(geminiDir, "antigravity-cli")
	provSID := "agy-swarm-late-bind"
	swarmDir := filepath.Join(appDataRoot, "brain", provSID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(swarmDir, "swarm.json"),
		[]byte(`{"version":1,"backend":"local","swarm_id":"agy-swarm-late-bind","created_at":"2026-12-25T10:00:00Z"}`), 0o600)
	lateMembersJSON := `{"title":"Late Bind Swarm","members":{` +
		`"coordinator":{"conversation_id":"agy-swarm-late-bind","role":"coordinator","phase":"RUNNING","wake_mode":"mentions"},` +
		`"w1":{"conversation_id":"w1-conv","role":"worker","phase":"RUNNING","wake_mode":"working"}}}`
	_ = os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(lateMembersJSON), 0o600)
	_ = os.WriteFile(filepath.Join(swarmDir, "board.jsonl"),
		[]byte(`{"seq":1,"agent":"coordinator","text":"@w1 start","time":"2026-12-25 18:00:01","kind":"brief"}`+"\n"), 0o600)

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: false},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	evCh := make(chan swarm.Snapshot, 8)
	cli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodEventNotify {
			return
		}
		var env ipc.EventEnvelope
		if json.Unmarshal(params, &env) != nil || env.Topic != "swarm" {
			return
		}
		var body struct {
			SessionID string         `json:"session_id"`
			Snapshot  swarm.Snapshot `json:"snapshot"`
		}
		if json.Unmarshal(env.Payload, &body) == nil && body.Snapshot.HasSwarm {
			select {
			case evCh <- body.Snapshot:
			default:
			}
		}
	})
	if err := cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "swarm"}, nil); err != nil {
		t.Fatalf("event.subscribe swarm: %v", err)
	}

	var created struct {
		Session chatjournal.Session `json:"session"`
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "chat-swarm-late",
		"workspace_dir": dataDir,
		"provider_kind": "antigravity",
		"account_home":  geminiDir,
	}, &created); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	sessID := created.Session.ID

	var early swarm.Snapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": sessID}, &early); err != nil {
		t.Fatalf("early chat.swarm.watch: %v", err)
	}
	if early.HasSwarm {
		t.Fatalf("expected early watch before provider_session_id to return HasSwarm=false")
	}

	db, err := d.ensureDB(ctx)
	if err != nil {
		t.Fatalf("ensureDB: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE chat_sessions SET provider_session_id = ? WHERE id = ?`, provSID, sessID); err != nil {
		t.Fatalf("bind provider_session_id: %v", err)
	}
	d.onProviderSessionBound(sessID)

	select {
	case snap := <-evCh:
		if !snap.HasSwarm || snap.Title != "Late Bind Swarm" {
			t.Fatalf("unexpected promoted snapshot: %+v", snap)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for promoted swarm event after provider_session_id bind")
	}

	_ = cli.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.swarmMu.Lock()
		nW := len(d.swarmWatchers)
		nP := len(d.pendingSwarmConns)
		d.swarmMu.Unlock()
		if nW == 0 && nP == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected watchers and pending watches to be empty after disconnect")
}

type fakeDaemonWSLChecker struct{ running bool }

func (f fakeDaemonWSLChecker) IsDistroRunning(context.Context, string) (bool, error) {
	return f.running, nil
}

func TestResolveSwarmOptionsForWSLNonHomeWorkspaces(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()

	prevCheckerFn := swarmWSLCheckerFactory
	prevQueryFn := swarmWSLHomeQueryFunc
	t.Cleanup(func() {
		swarmWSLCheckerFactory = prevCheckerFn
		swarmWSLHomeQueryFunc = prevQueryFn
	})

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: false},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)
	createSess := func(id, wsDir, acctHome string) string {
		t.Helper()
		var created struct {
			Session chatjournal.Session `json:"session"`
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id":                  id,
			"env_id":              "wsl:Ubuntu",
			"workspace_dir":       wsDir,
			"provider_kind":       "antigravity",
			"provider_session_id": "pid-" + id,
			"account_home":        acctHome,
		}, &created); err != nil {
			t.Fatalf("chat.session.create(%s): %v", id, err)
		}
		return created.Session.ID
	}

	queried := 0
	swarmWSLCheckerFactory = func() swarm.WSLRunningChecker { return fakeDaemonWSLChecker{running: true} }
	swarmWSLHomeQueryFunc = func(context.Context, string) string {
		queried++
		return "/home/wsluser"
	}

	rootSID := createSess("wsl-root", "/root/project", "")
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, rootSID)
	if err != nil || !isAgy || !hasPID || opts.WSLDistro != "Ubuntu" || opts.WSLHome != "/root" || queried != 0 {
		t.Fatalf("/root workspace resolve = (%+v, %v, %v, %v) queried=%d", opts, isAgy, hasPID, err, queried)
	}

	acctSID := createSess("wsl-acct", "/workspace/repo", "/home/carol/.gemini")
	opts, isAgy, hasPID, err = d.resolveSwarmOptionsForSession(ctx, acctSID)
	if err != nil || !isAgy || !hasPID || opts.WSLHome != "/home/carol" || opts.AccountHome != "/home/carol/.gemini" || queried != 0 {
		t.Fatalf("account_home derive resolve = (%+v, %v, %v, %v) queried=%d", opts, isAgy, hasPID, err, queried)
	}

	mntSID := createSess("wsl-mnt", "/mnt/d/dev/repo", "")
	opts, isAgy, hasPID, err = d.resolveSwarmOptionsForSession(ctx, mntSID)
	if err != nil || !isAgy || !hasPID || opts.WSLHome != "/home/wsluser" || queried != 1 {
		t.Fatalf("/mnt/d running WSL resolve = (%+v, %v, %v, %v) queried=%d", opts, isAgy, hasPID, err, queried)
	}

	swarmWSLCheckerFactory = func() swarm.WSLRunningChecker { return fakeDaemonWSLChecker{running: false} }
	stoppedSID := createSess("wsl-stopped", "/mnt/d/dev/other", "")
	opts, isAgy, hasPID, err = d.resolveSwarmOptionsForSession(ctx, stoppedSID)
	if err != nil || !isAgy || !hasPID || opts.WSLHome != "" || opts.WSLChecker == nil || queried != 1 {
		t.Fatalf("stopped WSL resolve must not invoke wsl home query: (%+v, %v, %v, %v) queried=%d",
			opts, isAgy, hasPID, err, queried)
	}
}

func TestChatSwarmToolObservedAndProviderBindNoOrphanWatchers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	geminiDir := filepath.Join(t.TempDir(), "gemini-home")
	provSID := "agy-swarm-no-orphan"
	swarmDir := filepath.Join(geminiDir, "antigravity-cli", "brain", provSID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(swarmDir, "swarm.json"),
		[]byte(`{"version":1,"backend":"local","swarm_id":"agy-swarm-no-orphan","created_at":"2026-12-25T10:00:00Z"}`), 0o600)
	_ = os.WriteFile(filepath.Join(swarmDir, "members.json"),
		[]byte(`{"title":"No Orphan Swarm","members":{"coordinator":{"conversation_id":"agy-swarm-no-orphan","role":"coordinator","phase":"RUNNING"}}}`),
		0o600)
	_ = os.WriteFile(filepath.Join(swarmDir, "board.jsonl"),
		[]byte(`{"seq":1,"agent":"coordinator","text":"ready","time":"2026-12-25 18:00:01","kind":"message"}`+"\n"), 0o600)

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: false},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	evCh := make(chan swarm.Snapshot, 8)
	cli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodEventNotify {
			return
		}
		var env ipc.EventEnvelope
		if json.Unmarshal(params, &env) != nil || env.Topic != "swarm" {
			return
		}
		var body struct {
			SessionID string         `json:"session_id"`
			Snapshot  swarm.Snapshot `json:"snapshot"`
		}
		if json.Unmarshal(env.Payload, &body) == nil && body.Snapshot.HasSwarm {
			select {
			case evCh <- body.Snapshot:
			default:
			}
		}
	})
	if err := cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "swarm"}, nil); err != nil {
		t.Fatalf("event.subscribe swarm: %v", err)
	}

	var created struct {
		Session chatjournal.Session `json:"session"`
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":                  "chat-swarm-orphan-check",
		"workspace_dir":       dataDir,
		"provider_kind":       "antigravity",
		"provider_session_id": provSID,
		"account_home":        geminiDir,
	}, &created); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	sessID := created.Session.ID

	d.onSwarmToolObserved(sessID)
	d.onProviderSessionBound(sessID)
	d.swarmMu.Lock()
	orphanCount := len(d.swarmWatchers)
	d.swarmMu.Unlock()
	if orphanCount != 0 {
		t.Fatalf("expected 0 watchers when no client watches or subscribes to session, got %d", orphanCount)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sessID}, nil); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}
	d.onSwarmToolObserved(sessID)

	select {
	case snap := <-evCh:
		if !snap.HasSwarm || snap.Title != "No Orphan Swarm" {
			t.Fatalf("unexpected swarm snapshot: %+v", snap)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for swarm event for active chat subscriber")
	}

	d.swarmMu.Lock()
	entry := d.swarmWatchers[sessID]
	connCount := 0
	if entry != nil {
		connCount = len(entry.conns)
	}
	d.swarmMu.Unlock()
	if connCount != 1 {
		t.Fatalf("expected watcher attached to 1 active conn, got %d", connCount)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSwarmUnwatch, map[string]any{"session_id": sessID}, nil); err != nil {
		t.Fatalf("chat.swarm.unwatch: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatUnsubscribe, map[string]any{"session_id": sessID}, nil); err != nil {
		t.Fatalf("chat.unsubscribe: %v", err)
	}

	d.onSwarmToolObserved(sessID)
	d.onProviderSessionBound(sessID)
	d.swarmMu.Lock()
	afterCloseCount := len(d.swarmWatchers)
	d.swarmMu.Unlock()
	if afterCloseCount != 0 {
		t.Fatalf("expected 0 watchers after unwatch+unsubscribe, got %d", afterCloseCount)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sessID}, nil); err != nil {
		t.Fatalf("chat.subscribe 2: %v", err)
	}
	d.onProviderSessionBound(sessID)
	d.swarmMu.Lock()
	boundCount := len(d.swarmWatchers)
	d.swarmMu.Unlock()
	if boundCount != 1 {
		t.Fatalf("expected 1 watcher after provider bind with active chat subscriber, got %d", boundCount)
	}

	_ = cli.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.swarmMu.Lock()
		nW := len(d.swarmWatchers)
		nC := len(d.connSwarmWatches)
		d.swarmMu.Unlock()
		if nW == 0 && nC == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected watcher started via onProviderSessionBound to stop on client disconnect")
}

func TestChatSwarmUnsubscribeClearAndHandoffCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	geminiDir := filepath.Join(t.TempDir(), "gemini-home")
	seedSwarm := func(provSID, title string) {
		swarmDir := filepath.Join(geminiDir, "antigravity-cli", "brain", provSID, ".system_generated", "swarm")
		if err := os.MkdirAll(swarmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(swarmDir, "swarm.json"),
			[]byte(`{"version":1,"backend":"local","swarm_id":"`+provSID+`","created_at":"2026-12-25T10:00:00Z"}`), 0o600)
		_ = os.WriteFile(filepath.Join(swarmDir, "members.json"),
			[]byte(`{"title":"`+title+`","members":{"coordinator":{"conversation_id":"`+provSID+`","role":"coordinator","phase":"RUNNING"}}}`),
			0o600)
		_ = os.WriteFile(filepath.Join(swarmDir, "board.jsonl"),
			[]byte(`{"seq":1,"agent":"coordinator","text":"ready","time":"2026-12-25 18:00:01","kind":"message"}`+"\n"), 0o600)
	}
	seedSwarm("agy-unsub-swarm", "Unsub Swarm")
	seedSwarm("agy-clear-swarm", "Clear Swarm")
	seedSwarm("agy-handoff-swarm", "Handoff Swarm")

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: false},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli1 := attachTestIPCClient(t, ctx, d, nil)
	cli2 := attachTestIPCClient(t, ctx, d, nil)

	createSess := func(id, provSID string) string {
		var created struct {
			Session chatjournal.Session `json:"session"`
		}
		if err := cli1.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id":                  id,
			"workspace_dir":       dataDir,
			"provider_kind":       "antigravity",
			"provider_session_id": provSID,
			"account_home":        geminiDir,
		}, &created); err != nil {
			t.Fatalf("chat.session.create(%s): %v", id, err)
		}
		return created.Session.ID
	}

	unsubSID := createSess("chat-swarm-unsub", "agy-unsub-swarm")
	if err := cli1.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": unsubSID}, nil); err != nil {
		t.Fatalf("cli1 chat.subscribe: %v", err)
	}
	if err := cli2.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": unsubSID}, nil); err != nil {
		t.Fatalf("cli2 chat.subscribe: %v", err)
	}
	d.onSwarmToolObserved(unsubSID)
	d.swarmMu.Lock()
	entry := d.swarmWatchers[unsubSID]
	connsBefore := 0
	if entry != nil {
		connsBefore = len(entry.conns)
	}
	d.swarmMu.Unlock()
	if connsBefore != 2 {
		t.Fatalf("expected 2 promoted conns, got %d", connsBefore)
	}
	if err := cli1.Call(ctx, rpcv1.MethodChatUnsubscribe, map[string]any{"session_id": unsubSID}, nil); err != nil {
		t.Fatalf("cli1 chat.unsubscribe: %v", err)
	}
	d.swarmMu.Lock()
	entryAfter1 := d.swarmWatchers[unsubSID]
	connsAfter1 := 0
	if entryAfter1 != nil {
		connsAfter1 = len(entryAfter1.conns)
	}
	d.swarmMu.Unlock()
	if connsAfter1 != 1 {
		t.Fatalf("expected 1 remaining conn after cli1 unsubscribe, got %d", connsAfter1)
	}
	if err := cli2.Call(ctx, rpcv1.MethodChatUnsubscribe, map[string]any{"session_id": unsubSID}, nil); err != nil {
		t.Fatalf("cli2 chat.unsubscribe: %v", err)
	}
	d.swarmMu.Lock()
	unsubWatchers := len(d.swarmWatchers)
	unsubPending := len(d.pendingSwarmConns)
	unsubConnWatches := len(d.connSwarmWatches)
	d.swarmMu.Unlock()
	if unsubWatchers != 0 || unsubPending != 0 || unsubConnWatches != 0 {
		t.Fatalf("promoted swarm watcher leaked after chat.unsubscribe: watchers=%d pending=%d connWatches=%d",
			unsubWatchers, unsubPending, unsubConnWatches)
	}

	pendingSID := createSess("chat-swarm-pending-unsub", "")
	if err := cli1.Call(ctx, rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": pendingSID}, nil); err != nil {
		t.Fatalf("chat.swarm.watch(pending): %v", err)
	}
	if err := cli1.Call(ctx, rpcv1.MethodChatUnsubscribe, map[string]any{"session_id": pendingSID}, nil); err != nil {
		t.Fatalf("chat.unsubscribe(pending): %v", err)
	}
	d.swarmMu.Lock()
	pendingLeft := len(d.pendingSwarmConns[pendingSID])
	connWatchesLeft := len(d.connSwarmWatches)
	d.swarmMu.Unlock()
	if pendingLeft != 0 || connWatchesLeft != 0 {
		t.Fatalf("pending swarm conn leaked after chat.unsubscribe: pending=%d connWatches=%d", pendingLeft, connWatchesLeft)
	}

	clearSID := createSess("chat-swarm-clear", "agy-clear-swarm")
	var watchSnap swarm.Snapshot
	if err := cli1.Call(ctx, rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": clearSID}, &watchSnap); err != nil {
		t.Fatalf("chat.swarm.watch(clear): %v", err)
	}
	if !watchSnap.HasSwarm {
		t.Fatalf("expected active swarm snapshot before clear, got %+v", watchSnap)
	}
	if err := cli1.Call(ctx, rpcv1.MethodChatSessionClear, map[string]any{"session_id": clearSID}, nil); err != nil {
		t.Fatalf("chat.session.clear: %v", err)
	}
	d.swarmMu.Lock()
	clearWatcher := d.swarmWatchers[clearSID]
	clearPending := len(d.pendingSwarmConns[clearSID])
	clearConnWatches := len(d.connSwarmWatches)
	d.swarmMu.Unlock()
	if clearWatcher != nil || clearPending != 0 || clearConnWatches != 0 {
		t.Fatalf("swarm watcher not stopped on chat.session.clear: watcher=%v pending=%d connWatches=%d",
			clearWatcher != nil, clearPending, clearConnWatches)
	}
	var afterClearSnap swarm.Snapshot
	if err := cli1.Call(ctx, rpcv1.MethodChatSwarmGet, map[string]any{"session_id": clearSID}, &afterClearSnap); err != nil {
		t.Fatalf("chat.swarm.get(after clear): %v", err)
	}
	if afterClearSnap.HasSwarm {
		t.Fatalf("expected HasSwarm=false after clear, got %+v", afterClearSnap)
	}

	handoffSID := createSess("chat-swarm-handoff", "agy-handoff-swarm")
	var handoffWatchSnap swarm.Snapshot
	if err := cli1.Call(ctx, rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": handoffSID}, &handoffWatchSnap); err != nil {
		t.Fatalf("chat.swarm.watch(handoff): %v", err)
	}
	if !handoffWatchSnap.HasSwarm {
		t.Fatalf("expected active swarm snapshot before handoff, got %+v", handoffWatchSnap)
	}
	if err := cli1.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":   handoffSID,
		"target_agent": "antigravity",
		"target_model": "gemini-3-pro",
	}, nil); err != nil {
		t.Fatalf("chat.session.handoff(same agent): %v", err)
	}
	d.swarmMu.Lock()
	sameAgentWatcher := d.swarmWatchers[handoffSID]
	d.swarmMu.Unlock()
	if sameAgentWatcher == nil {
		t.Fatal("same-provider antigravity handoff must keep active swarm watcher")
	}
	if err := cli1.Call(ctx, rpcv1.MethodChatSessionHandoff, map[string]any{
		"session_id":   handoffSID,
		"target_agent": "claude",
	}, nil); err != nil {
		t.Fatalf("chat.session.handoff(claude): %v", err)
	}
	d.swarmMu.Lock()
	handoffWatcher := d.swarmWatchers[handoffSID]
	handoffPending := len(d.pendingSwarmConns[handoffSID])
	handoffConnWatches := len(d.connSwarmWatches)
	d.swarmMu.Unlock()
	if handoffWatcher != nil || handoffPending != 0 || handoffConnWatches != 0 {
		t.Fatalf("swarm watcher not stopped on handoff away from antigravity: watcher=%v pending=%d connWatches=%d",
			handoffWatcher != nil, handoffPending, handoffConnWatches)
	}
	var afterHandoffSnap swarm.Snapshot
	if err := cli1.Call(ctx, rpcv1.MethodChatSwarmGet, map[string]any{"session_id": handoffSID}, &afterHandoffSnap); err != nil {
		t.Fatalf("chat.swarm.get(after handoff): %v", err)
	}
	if afterHandoffSnap.HasSwarm {
		t.Fatalf("expected HasSwarm=false after handoff to claude, got %+v", afterHandoffSnap)
	}
}

func TestResolveSessionMCPServersExternalEdgeGatewayPrecedence(t *testing.T) {
	newCapturingDaemon := func(t *testing.T, dataDir string) (*Daemon, context.Context, func(string) []adapters.MCPServerSpec) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		var mu sync.Mutex
		captured := make(map[string][]adapters.MCPServerSpec)
		factory := func(providerKind string) (adapters.Adapter, error) {
			return &scriptedLiveAdapter{
				provider: providerKind,
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					ls := &scriptedLiveSession{sid: "stub-" + providerKind, onEvent: cfg.OnEvent}
					ls.sendFn = func(_ context.Context, req adapters.PromptRequest, self *scriptedLiveSession) error {
						mu.Lock()
						captured[req.Text] = append([]adapters.MCPServerSpec(nil), cfg.MCPServers...)
						mu.Unlock()
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + req.Text})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-" + req.Text, Delta: "ok"})
						self.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-" + req.Text})
						return nil
					}
					return ls, nil
				},
			}, nil
		}
		d, err := newDaemonWithOptions(
			ctx,
			Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			cancel,
			daemonOptions{EnableLiveAdapters: true, AdapterFactory: factory},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions: %v", err)
		}
		t.Cleanup(d.Close)

		getCaptured := func(key string) []adapters.MCPServerSpec {
			waitUntil(t, 2*time.Second, "capture "+key, func() bool {
				mu.Lock()
				_, ok := captured[key]
				mu.Unlock()
				return ok
			})
			mu.Lock()
			defer mu.Unlock()
			return captured[key]
		}
		return d, ctx, getCaptured
	}

	t.Run("daemon_set_edge_gateway_overrides_relay_and_falls_back_on_clear", func(t *testing.T) {
		d, ctx, getCaptured := newCapturingDaemon(t, t.TempDir())
		cli := attachTestIPCClient(t, ctx, d, nil)
		ws := t.TempDir()

		if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
			"plugin_enabled": true,
		}, nil); err != nil {
			t.Fatalf("self_control.set: %v", err)
		}

		err := cli.Call(ctx, rpcv1.MethodDaemonSetEdgeGateway, rpcv1.DaemonSetEdgeGatewayParams{
			EdgeGatewayConfig: rpcv1.EdgeGatewayConfig{
				Enabled: true,
				MCPURL:  "http://example.com/ade/mcp",
			},
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeInvalidParams)

		var setRes rpcv1.DaemonSetEdgeGatewayResult
		if err := cli.Call(ctx, rpcv1.MethodDaemonSetEdgeGateway, rpcv1.DaemonSetEdgeGatewayParams{
			EdgeGatewayConfig: rpcv1.EdgeGatewayConfig{
				Enabled:  true,
				MCPURL:   "http://127.0.0.1:19222/ade/mcp",
				MCPToken: "edge-stable-tok",
			},
		}, &setRes); err != nil {
			t.Fatalf("daemon.set_edge_gateway: %v", err)
		}
		if !setRes.OK || !setRes.Enabled || setRes.MCPURL != "http://127.0.0.1:19222/ade/mcp" || !setRes.HasMCPToken {
			t.Fatalf("unexpected set_edge_gateway result: %+v", setRes)
		}

		var st rpcv1.DaemonStatusResult
		if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
			t.Fatalf("daemon.status: %v", err)
		}
		if !st.EdgeGatewayEnabled || st.EdgeMCPURL != "http://127.0.0.1:19222/ade/mcp" {
			t.Fatalf("unexpected daemon.status edge fields: %+v", st)
		}

		for _, provider := range []string{"codex", "claude", "pi", "antigravity"} {
			sid := "edge-" + provider
			if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
				"id": sid, "workspace_dir": ws, "provider_kind": provider,
			}, nil); err != nil {
				t.Fatalf("create %s: %v", sid, err)
			}
			if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
				"session_id": sid, "message_id": "m-" + provider, "text": sid,
			}, nil); err != nil {
				t.Fatalf("send %s: %v", sid, err)
			}
			specs := getCaptured(sid)
			if len(specs) != 1 || specs[0].URL != "http://127.0.0.1:19222/ade/mcp" ||
				specs[0].Headers["Authorization"] != "Bearer edge-stable-tok" {
				t.Fatalf("provider %s did not receive external edge MCP spec: %+v", provider, specs)
			}
		}
		if d.botsSvc != nil {
			t.Fatal("external Edge MCP gateway must avoid instantiating embedded BotToolRelay/botsSvc")
		}

		if err := cli.Call(ctx, rpcv1.MethodDaemonSetEdgeGateway, rpcv1.DaemonSetEdgeGatewayParams{
			Clear: true,
		}, nil); err != nil {
			t.Fatalf("daemon.set_edge_gateway(clear): %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "fallback-codex", "workspace_dir": ws, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("create fallback-codex: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": "fallback-codex", "message_id": "m-fb", "text": "fallback-codex",
		}, nil); err != nil {
			t.Fatalf("send fallback-codex: %v", err)
		}
		fbSpecs := getCaptured("fallback-codex")
		if d.botsSvc == nil || d.botsSvc.Relay() == nil {
			t.Fatal("expected embedded BotToolRelay instantiated on fallback")
		}
		wantRelayURL := strings.TrimRight(d.botsSvc.Relay().Origin(), "/") + "/ade/mcp"
		if len(fbSpecs) != 1 || fbSpecs[0].URL != wantRelayURL ||
			fbSpecs[0].Headers["Authorization"] == "Bearer edge-stable-tok" {
			t.Fatalf("expected fallback to embedded BotToolRelay (%q) after clear, got %+v", wantRelayURL, fbSpecs)
		}
	})

	t.Run("env_var_edge_mcp_url_precedence", func(t *testing.T) {
		t.Setenv("NEOWARP_EDGE_MCP_URL", "http://127.0.0.1:19333")
		t.Setenv("NEOWARP_EDGE_MCP_TOKEN", "env-edge-tok")

		d, ctx, getCaptured := newCapturingDaemon(t, t.TempDir())
		cli := attachTestIPCClient(t, ctx, d, nil)
		ws := t.TempDir()

		if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
			"plugin_enabled": true,
		}, nil); err != nil {
			t.Fatalf("self_control.set: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "env-edge-sess", "workspace_dir": ws, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("create env-edge-sess: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": "env-edge-sess", "message_id": "m-env", "text": "env-edge-sess",
		}, nil); err != nil {
			t.Fatalf("send env-edge-sess: %v", err)
		}
		specs := getCaptured("env-edge-sess")
		if len(specs) != 1 || specs[0].URL != "http://127.0.0.1:19333/ade/mcp" ||
			specs[0].Headers["Authorization"] != "Bearer env-edge-tok" {
			t.Fatalf("env edge MCP config not applied: %+v", specs)
		}
	})

	t.Run("live_edge_lease_mints_per_session_token_and_falls_back_when_stopped", func(t *testing.T) {
		dataDir := t.TempDir()
		edgeEP, err := ipc.NamedEndpoint(dataDir, "edge")
		if err != nil {
			t.Fatalf("NamedEndpoint(edge): %v", err)
		}
		edgeLn, err := ipc.Listen(edgeEP)
		if err != nil {
			t.Fatalf("ipc.Listen(edge): %v", err)
		}
		edgeCtx, edgeCancel := context.WithCancel(context.Background())
		defer edgeCancel()

		var mintedMu sync.Mutex
		var mintedSessions []string
		edgeSrv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarp-edge"})
		edgeSrv.Register("edge.mcp.mint_token", func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				SessionID string `json:"session_id"`
				Preset    string `json:"preset"`
			}
			_ = json.Unmarshal(raw, &p)
			mintedMu.Lock()
			mintedSessions = append(mintedSessions, p.SessionID+":"+p.Preset)
			mintedMu.Unlock()
			return map[string]any{
				"token":   "minted-" + p.SessionID,
				"mcp_url": "http://127.0.0.1:19444/ade/mcp",
			}, nil
		})
		edgeSrv.Register("edge.mcp.revoke_session", func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		edgeDone := make(chan struct{})
		go func() {
			defer close(edgeDone)
			_ = edgeSrv.Serve(edgeCtx, edgeLn)
		}()
		leasePath, err := ipc.WriteHostLease(dataDir, ipc.HostLease{
			Role:            "edge",
			EndpointKind:    string(edgeEP.Kind),
			EndpointAddress: edgeEP.Address,
		})
		if err != nil {
			t.Fatalf("WriteHostLease(edge): %v", err)
		}
		t.Cleanup(func() {
			ipc.RemoveHostLease(leasePath)
			edgeCancel()
			_ = edgeLn.Close()
			<-edgeDone
		})

		d, ctx, getCaptured := newCapturingDaemon(t, dataDir)
		cli := attachTestIPCClient(t, ctx, d, nil)
		ws := t.TempDir()
		if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
			"plugin_enabled": true,
		}, nil); err != nil {
			t.Fatalf("self_control.set: %v", err)
		}

		if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "lease-edge-1", "workspace_dir": ws, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("create lease-edge-1: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": "lease-edge-1", "message_id": "m-lease-1", "text": "lease-edge-1",
		}, nil); err != nil {
			t.Fatalf("send lease-edge-1: %v", err)
		}
		specs := getCaptured("lease-edge-1")
		if len(specs) != 1 || specs[0].URL != "http://127.0.0.1:19444/ade/mcp" ||
			specs[0].Headers["Authorization"] != "Bearer minted-lease-edge-1" {
			t.Fatalf("live edge lease did not mint expected MCP spec: %+v", specs)
		}
		mintedMu.Lock()
		gotMinted := append([]string(nil), mintedSessions...)
		mintedMu.Unlock()
		if len(gotMinted) != 1 || gotMinted[0] != "lease-edge-1:"+string(controlspec.PresetChatAgent) {
			t.Fatalf("unexpected edge.mcp.mint_token calls: %+v", gotMinted)
		}

		ipc.RemoveHostLease(leasePath)
		edgeCancel()
		_ = edgeLn.Close()
		<-edgeDone

		if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "lease-edge-fallback", "workspace_dir": ws, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("create lease-edge-fallback: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": "lease-edge-fallback", "message_id": "m-lease-2", "text": "lease-edge-fallback",
		}, nil); err != nil {
			t.Fatalf("send lease-edge-fallback: %v", err)
		}
		fbSpecs := getCaptured("lease-edge-fallback")
		if d.botsSvc == nil || d.botsSvc.Relay() == nil {
			t.Fatal("expected embedded BotToolRelay instantiated on fallback")
		}
		wantRelayURL := strings.TrimRight(d.botsSvc.Relay().Origin(), "/") + "/ade/mcp"
		if len(fbSpecs) != 1 || fbSpecs[0].URL != wantRelayURL ||
			fbSpecs[0].Headers["Authorization"] == "Bearer minted-lease-edge-fallback" {
			t.Fatalf("expected fallback to embedded BotToolRelay (%q) after edge exit, got %+v", wantRelayURL, fbSpecs)
		}
	})

	t.Run("lazy_spawns_edge_manager_for_bot_mcp_and_preserves_edge_on_daemon_close", func(t *testing.T) {
		dataDir := t.TempDir()
		edgeEP, err := ipc.NamedEndpoint(dataDir, "edge-lazy-test")
		if err != nil {
			t.Fatalf("NamedEndpoint: %v", err)
		}
		edgeLn, err := ipc.Listen(edgeEP)
		if err != nil {
			t.Fatalf("ipc.Listen(edge): %v", err)
		}
		edgeCtx, edgeCancel := context.WithCancel(context.Background())
		var configureCalls, mintCalls atomic.Int32
		var revokePriorSeen atomic.Bool
		edgeSrv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarp-edge"})
		edgeSrv.Register(rpcv1.MethodEdgeMCPConfigure, func(_ context.Context, _ json.RawMessage) (any, error) {
			configureCalls.Add(1)
			return rpcv1.EdgeMCPConfigureResult{
				EdgeMCPInfoResult: rpcv1.EdgeMCPInfoResult{
					Enabled:         true,
					ExternalEnabled: true,
					MCPURL:          "http://127.0.0.1:19555/ade/mcp",
					URL:             "http://127.0.0.1:19555/ade/mcp",
					Origin:          "http://127.0.0.1:19555",
					Port:            19555,
				},
				ExternalToken: "ext-edge-tok-1",
			}, nil
		})
		edgeSrv.Register(rpcv1.MethodEdgeMCPMintToken, func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				SessionID          string `json:"session_id"`
				Preset             string `json:"preset"`
				RevokePriorSession bool   `json:"revoke_prior_session"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.RevokePriorSession {
				revokePriorSeen.Store(true)
			}
			mintCalls.Add(1)
			return map[string]any{
				"token":   "edge-bot-tok-" + p.SessionID,
				"mcp_url": "http://127.0.0.1:19555/ade/mcp",
			}, nil
		})
		edgeDone := make(chan struct{})
		go func() {
			defer close(edgeDone)
			_ = edgeSrv.Serve(edgeCtx, edgeLn)
		}()
		t.Cleanup(func() {
			edgeCancel()
			_ = edgeLn.Close()
			<-edgeDone
		})

		var dialCalls atomic.Int32
		edgeMgr := edge.NewManager(edge.ManagerConfig{
			DataDir:         dataDir,
			DefaultEndpoint: &edgeEP,
			Dialer: func(ctx context.Context, ep ipc.Endpoint) (*edge.Client, error) {
				dialCalls.Add(1)
				return edge.Dial(ctx, ep)
			},
		})
		t.Cleanup(edgeMgr.Close)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d, err := newDaemonWithOptions(
			ctx,
			Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			cancel,
			daemonOptions{EdgeHost: edgeMgr},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions: %v", err)
		}
		if dialCalls.Load() != 0 {
			t.Fatalf("expected zero eager edge dials at daemon startup, got %d", dialCalls.Load())
		}

		specs1 := d.resolveSessionMCPServers(ctx, nil, chatjournal.Session{ID: "bot-b1-default"}, "agy")
		if len(specs1) != 1 || specs1[0].URL != "http://127.0.0.1:19555/ade/mcp" ||
			specs1[0].Headers["Authorization"] != "Bearer edge-bot-tok-bot-b1-default" {
			t.Fatalf("expected lazy-started edge MCP spec for bot session, got %+v", specs1)
		}
		if dialCalls.Load() != 1 || configureCalls.Load() != 1 || mintCalls.Load() != 1 || revokePriorSeen.Load() {
			t.Fatalf("unexpected lazy edge counts: dials=%d cfg=%d mint=%d revokePrior=%v",
				dialCalls.Load(), configureCalls.Load(), mintCalls.Load(), revokePriorSeen.Load())
		}

		specs2 := d.resolveSessionMCPServers(ctx, nil, chatjournal.Session{ID: "bot-b1-ch-2"}, "codex")
		if len(specs2) != 1 || specs2[0].URL != "http://127.0.0.1:19555/ade/mcp" {
			t.Fatalf("second bot session spec = %+v", specs2)
		}
		if dialCalls.Load() != 1 || configureCalls.Load() != 1 || mintCalls.Load() != 2 {
			t.Fatalf("second session must reuse live edge without re-dialing: dials=%d cfg=%d mint=%d",
				dialCalls.Load(), configureCalls.Load(), mintCalls.Load())
		}
		if proxied, _, verr := d.verifyControlProxyOrigin("edge", ""); verr != nil || !proxied {
			t.Fatalf("verifyControlProxyOrigin(edge) = (%v, %v), want true/nil", proxied, verr)
		}

		extURL, extTok, ok := d.resolveExternalSelfControlInfo(ctx, true, true, false)
		if !ok || extURL != "http://127.0.0.1:19555/ade/mcp" || extTok != "ext-edge-tok-1" {
			t.Fatalf("resolveExternalSelfControlInfo = (%q, %q, %v)", extURL, extTok, ok)
		}

		d.Close()
		checkCli, derr := edge.Dial(context.Background(), edgeEP)
		if derr != nil {
			t.Fatalf("edge server must stay alive after neowarpd Close: %v", derr)
		}
		_ = checkCli.Close()
	})
}

func TestEventSubscribeFeedDefersSupervisorAndReaderDBReadYourWrites(t *testing.T) {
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

	if err := cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topics": []string{"feed", "approval"}}, nil); err != nil {
		t.Fatalf("event.subscribe: %v", err)
	}
	if d.currentFeedSupervisor() != nil {
		t.Fatal("event.subscribe(feed) must not eagerly boot feed supervisor when no feeds are active")
	}

	ws := t.TempDir()
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "rw-sess", "workspace_dir": ws, "provider_kind": "codex", "title": "RW",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "rw-sess", "message_id": "rw-msg-1", "text": "check wal",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}
	var snap chat.SessionSnapshot
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "rw-sess"}, &snap); err != nil {
		t.Fatalf("chat.session.get: %v", err)
	}
	if snap.Session.ID != "rw-sess" || snap.State.LastSequence != 1 {
		t.Fatalf("unexpected reader GetSession snapshot: %+v", snap)
	}
	var page chatjournal.HistoryPage
	if err := cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": "rw-sess"}, &page); err != nil {
		t.Fatalf("chat.history.page: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].ItemID != "rw-msg-1" {
		t.Fatalf("unexpected reader HistoryPage: %+v", page)
	}
}

func TestChatItemOutputRPC(t *testing.T) {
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
	ws := t.TempDir()
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-blob", "workspace_dir": ws, "provider_kind": "codex", "title": "Blob",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}

	fullText := strings.Repeat("full-tool-output-line\n", 2000)
	blob := chatjournal.CompressOutputBlob(fullText)
	nowRaw := chatjournal.FormatTime(time.Now().UTC())
	if _, err := d.lazyDB.ExecContext(ctx, `
		INSERT INTO chat_items (
			session_id, epoch, item_id, ordinal, revision, sequence,
			kind, role, lifecycle_state, payload_json, output_blob, created_at, updated_at
		) VALUES ('s-blob', 'epoch-1', 'tc-big', 1, 1, 1, 'tool-call', 'tool', 'completed',
			'{"tool_name":"read_file","output":"preview","output_truncated":true}', ?, ?, ?)`,
		blob, nowRaw, nowRaw,
	); err != nil {
		t.Fatalf("seed blob item: %v", err)
	}

	var res chat.ItemOutputResult
	if err := cli.Call(ctx, rpcv1.MethodChatItemOutput, map[string]any{
		"session_id": "s-blob",
		"item_id":    "tc-big",
	}, &res); err != nil {
		t.Fatalf("chat.item.output: %v", err)
	}
	if !res.Found || res.Output != fullText {
		t.Fatalf("chat.item.output = (found=%v len=%d), want (true, %d)", res.Found, len(res.Output), len(fullText))
	}

	var missing chat.ItemOutputResult
	if err := cli.Call(ctx, rpcv1.MethodChatItemOutput, map[string]any{
		"session_id": "s-blob",
		"item_id":    "tc-missing",
	}, &missing); err != nil {
		t.Fatalf("chat.item.output missing: %v", err)
	}
	if missing.Found || missing.Output != "" {
		t.Fatalf("expected Found=false for missing item, got %+v", missing)
	}
}

func TestChatSessionTitleChangedDaemonEvent(t *testing.T) {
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

	chatEvCh := make(chan chatjournal.WireEvent, 4)
	pubEvCh := make(chan ipc.EventEnvelope, 4)
	cli := attachTestIPCClient(t, ctx, d, func(method string, params json.RawMessage) {
		switch method {
		case rpcv1.MethodChatEvent:
			var msg struct {
				SessionID string                `json:"session_id"`
				Event     chatjournal.WireEvent `json:"event"`
			}
			if json.Unmarshal(params, &msg) == nil && msg.Event.Type == chatjournal.WireEventSessionTitle {
				chatEvCh <- msg.Event
			}
		case rpcv1.MethodEventNotify:
			var env ipc.EventEnvelope
			if json.Unmarshal(params, &env) == nil && env.Type == "chat.session.title_changed" {
				pubEvCh <- env
			}
		}
	})

	ws := t.TempDir()
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-title-rpc", "workspace_dir": ws, "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "s-title-rpc"}, nil); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topic": "chat"}, nil); err != nil {
		t.Fatalf("event.subscribe(chat): %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionUpdate, map[string]any{
		"session_id": "s-title-rpc",
		"title":      "Daemon Renamed Session",
	}, nil); err != nil {
		t.Fatalf("chat.session.update: %v", err)
	}

	select {
	case ev := <-chatEvCh:
		if ev.Type != chatjournal.WireEventSessionTitle ||
			ev.PayloadJSON != `{"title":"Daemon Renamed Session","source":"user"}` {
			t.Fatalf("unexpected chat.event wire: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for session_title wire event on chat.subscribe")
	}

	select {
	case env := <-pubEvCh:
		if env.Topic != "chat" || env.Type != "chat.session.title_changed" ||
			!strings.Contains(string(env.Payload), `"session_id":"s-title-rpc"`) ||
			!strings.Contains(string(env.Payload), `"title":"Daemon Renamed Session"`) ||
			!strings.Contains(string(env.Payload), `"source":"user"`) {
			t.Fatalf("unexpected event.notify envelope: %+v payload=%s", env, string(env.Payload))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chat.session.title_changed event.notify")
	}
}

func TestHarnessSessionsListAndResumeSyncsExternalHistory(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wsDir := filepath.Join(t.TempDir(), "NeoWarp")
	otherDir := filepath.Join(t.TempDir(), "Other")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	geminiDir := filepath.Join(t.TempDir(), ".gemini")
	agyRoot := filepath.Join(geminiDir, "antigravity-cli")
	if err := os.MkdirAll(agyRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(t.TempDir(), ".codex")
	claudeHome := filepath.Join(t.TempDir(), ".claude")
	piHome := filepath.Join(t.TempDir(), ".pi", "agent")
	t.Setenv("GEMINI_DIR", geminiDir)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	t.Setenv("PI_CODING_AGENT_DIR", piHome)

	agyDBPath := filepath.Join(agyRoot, "conversation_summaries.db")
	agyDB, err := sql.Open("sqlite", agyDBPath)
	if err != nil {
		t.Fatalf("open agy summary db: %v", err)
	}
	_, err = agyDB.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			preview TEXT NOT NULL DEFAULT '',
			step_count INTEGER NOT NULL DEFAULT 0,
			last_modified_time DATETIME NOT NULL,
			workspace_uris TEXT NOT NULL,
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			non_top_level NUMERIC NOT NULL DEFAULT 0,
			killed NUMERIC NOT NULL DEFAULT 0
		)`)
	if err != nil {
		t.Fatalf("create agy table: %v", err)
	}
	wsSlash := filepath.ToSlash(wsDir)
	if !strings.HasPrefix(wsSlash, "/") {
		wsSlash = "/" + wsSlash
	}
	otherSlash := filepath.ToSlash(otherDir)
	if !strings.HasPrefix(otherSlash, "/") {
		otherSlash = "/" + otherSlash
	}
	wsURI := fmt.Sprintf(`["file://%s"]`, wsSlash)
	otherURI := fmt.Sprintf(`["file://%s"]`, otherSlash)
	if _, err := agyDB.Exec(`
		INSERT INTO conversation_summaries
			(conversation_id, title, preview, step_count, last_modified_time, workspace_uris, parent_conversation_id, non_top_level, killed)
		VALUES
			('agy-top-1', 'AGY Top Title', 'AGY first prompt', 12, '2027-01-02 01:30:00+00:00', ?, '', 0, 0),
			('agy-sub-1', 'Subagent Row', 'Hidden', 4, '2027-01-02 01:40:00+00:00', ?, 'agy-top-1', 1, 0),
			('agy-other-1', 'Other Workspace', 'Ignore me', 5, '2027-01-02 01:50:00+00:00', ?, '', 0, 0)`,
		wsURI, wsURI, otherURI,
	); err != nil {
		t.Fatalf("insert agy rows: %v", err)
	}
	_ = agyDB.Close()

	codexDir := filepath.Join(codexHome, "sessions", "2027", "01", "02")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexFile := filepath.Join(codexDir, "rollout-codex.jsonl")
	codexLines := strings.Join([]string{
		fmt.Sprintf(`{"type":"session_meta","payload":{"id":"codex-sess-1","cwd":%q,"timestamp":"2027-01-02T01:00:00Z"}}`, wsDir),
		`{"type":"response_item","payload":{"id":"u1","type":"message","role":"user",` +
			`"content":[{"type":"input_text","text":"Debug resume flow"}]}}`,
		`{"type":"response_item","payload":{"id":"a1","type":"message","role":"assistant",` +
			`"content":[{"type":"output_text","text":"Checked resume flow."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(codexFile, []byte(codexLines), 0o600); err != nil {
		t.Fatal(err)
	}
	codexMod := time.Date(2027, 1, 2, 1, 20, 0, 0, time.UTC)
	_ = os.Chtimes(codexFile, codexMod, codexMod)

	piDir := filepath.Join(piHome, "sessions", "proj")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	piFile := filepath.Join(piDir, "2027-pi-sess.jsonl")
	piLines := strings.Join([]string{
		fmt.Sprintf(`{"type":"session","id":"pi-uuid-1","cwd":%q,"timestamp":"2027-01-02T01:10:00Z"}`, wsDir),
		`{"type":"message","id":"pm1","timestamp":"2027-01-02T01:10:01Z",` +
			`"message":{"role":"user","content":[{"type":"text","text":"Pi resume check"}]}}`,
		`{"type":"message","id":"pm2","parentId":"pm1","timestamp":"2027-01-02T01:10:02Z",` +
			`"message":{"role":"assistant","content":[{"type":"text","text":"Pi reply ok"}]}}`,
		`{"type":"session_info","id":"psi1","parentId":"pm2","timestamp":"2027-01-02T01:10:03Z","name":"Pi Named History"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(piFile, []byte(piLines), 0o600); err != nil {
		t.Fatal(err)
	}
	piMod := time.Date(2027, 1, 2, 1, 15, 0, 0, time.UTC)
	_ = os.Chtimes(piFile, piMod, piMod)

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

	var listed rpcv1.HarnessSessionsListResult
	if err := cli.Call(ctx, rpcv1.MethodChatHarnessSessionsList, rpcv1.HarnessSessionsListParams{
		WorkspaceDir: wsDir,
		Limit:        50,
	}, &listed); err != nil {
		t.Fatalf("chat.harness.sessions.list: %v", err)
	}
	if len(listed.Sessions) != 3 {
		t.Fatalf("got %d sessions, want 3 (agy-top-1, codex-sess-1, pi): %+v", len(listed.Sessions), listed.Sessions)
	}
	if listed.Sessions[0].Agent != "antigravity" || listed.Sessions[0].ProviderSessionID != "agy-top-1" ||
		listed.Sessions[0].Title != "AGY Top Title" {
		t.Fatalf("unexpected top session[0]: %+v", listed.Sessions[0])
	}
	if listed.Sessions[1].Agent != "codex" || listed.Sessions[1].ProviderSessionID != "codex-sess-1" ||
		listed.Sessions[1].Title != "Debug resume flow" {
		t.Fatalf("unexpected session[1]: %+v", listed.Sessions[1])
	}
	if listed.Sessions[2].Agent != "pi" || listed.Sessions[2].Title != "Pi Named History" ||
		!strings.HasSuffix(listed.Sessions[2].ProviderSessionID, "2027-pi-sess.jsonl") {
		t.Fatalf("unexpected session[2]: %+v", listed.Sessions[2])
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":                    "chat-resumed-pi",
		"workspace_dir":         wsDir,
		"provider_kind":         "pi",
		"provider_session_id":   listed.Sessions[2].ProviderSessionID,
		"title":                 listed.Sessions[2].Title,
		"sync_external_history": true,
	}, nil); err != nil {
		t.Fatalf("chat.session.create(pi resume): %v", err)
	}

	var page chatjournal.HistoryPage
	if err := cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
		"session_id": "chat-resumed-pi",
		"limit":      50,
	}, &page); err != nil {
		t.Fatalf("chat.history.page: %v", err)
	}
	if len(page.Items) < 2 {
		t.Fatalf("expected synced Pi history items in journal, got %d: %+v", len(page.Items), page.Items)
	}

	var listedAfter rpcv1.HarnessSessionsListResult
	if err := cli.Call(ctx, rpcv1.MethodChatHarnessSessionsList, rpcv1.HarnessSessionsListParams{
		WorkspaceDir: wsDir,
		Agent:        "pi",
	}, &listedAfter); err != nil {
		t.Fatalf("chat.harness.sessions.list(after resume): %v", err)
	}
	if len(listedAfter.Sessions) != 1 || listedAfter.Sessions[0].ExistingSessionID != "chat-resumed-pi" {
		t.Fatalf("expected ExistingSessionID=chat-resumed-pi, got %+v", listedAfter.Sessions)
	}
}

func TestAntigravityExternalResumeNormalizesToolsDiffsTailAndSettlesTrailing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wsDir := filepath.Join(t.TempDir(), "NeoWarp")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	geminiDir := filepath.Join(t.TempDir(), ".gemini")
	convID := "11111111-2222-3333-4444-555555555555"
	logsDir := filepath.Join(geminiDir, "antigravity-cli", "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_DIR", geminiDir)

	targetFile := filepath.Join(wsDir, "app.go")
	lines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2027-01-02T01:00:00Z",` +
			`"content":"<USER_REQUEST>Turn 1</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2027-01-02T01:00:01Z",` +
			`"content":"Reply 1"}`,
		`{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2027-01-02T01:01:00Z",` +
			`"content":"<USER_REQUEST>Turn 2</USER_REQUEST>"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2027-01-02T01:01:01Z",` +
			`"content":"Reply 2"}`,
		`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2027-01-02T01:02:00Z",` +
			`"content":"<USER_REQUEST>Turn 3 edit</USER_REQUEST>"}`,
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2027-01-02T01:02:01Z",`+
			`"thinking":"Checking app.go","tool_calls":[{"name":"edit_file","args":{"Path":%q,`+
			`"Target":"oldLine","Replacement":"newLineA\nnewLineB"}},`+
			`{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`, targetFile),
		`{"step_index":6,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2027-01-02T01:02:02Z",` +
			`"content":"Updated app.go"}`,
		`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2027-01-02T01:02:03Z",` +
			`"content":"Reply 3"}`,
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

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

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":                    "chat-agy-resumed",
		"workspace_dir":         wsDir,
		"provider_kind":         "antigravity",
		"provider_session_id":   convID,
		"title":                 "AGY History",
		"sync_external_history": true,
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}

	var tailPage chatjournal.HistoryPage
	if err := cli.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
		"session_id":    "chat-agy-resumed",
		"limit":         160,
		"tail_messages": 5,
	}, &tailPage); err != nil {
		t.Fatalf("chat.history.page(tail=5): %v", err)
	}
	if !tailPage.HasMoreBefore {
		t.Fatalf("expected HasMoreBefore=true for 6 messages with tail_messages=5: %+v", tailPage)
	}

	var (
		msgCount     int
		foundEdit    bool
		foundCommand bool
	)
	for _, it := range tailPage.Items {
		if it.Kind == chatjournal.ItemKindMessage && (it.Role == "user" || it.Role == "assistant") {
			msgCount++
		}
		if it.Kind == chatjournal.ItemKindToolCall {
			if it.LifecycleState != "completed" {
				t.Fatalf("historical tool %s stuck in lifecycle %q", it.ItemID, it.LifecycleState)
			}
			var p struct {
				ToolName  string         `json:"tool_name"`
				FilePath  string         `json:"file_path"`
				DiffPatch string         `json:"diff_patch"`
				Added     int            `json:"added"`
				Removed   int            `json:"removed"`
				RawInput  map[string]any `json:"raw_input"`
			}
			if err := json.Unmarshal([]byte(it.PayloadJSON), &p); err != nil {
				t.Fatalf("unmarshal tool payload: %v", err)
			}
			if p.ToolName == "edit_file" {
				foundEdit = true
				if p.FilePath != targetFile || p.DiffPatch == "" || p.Added != 2 || p.Removed != 1 {
					t.Fatalf("expected normalized edit_file diff, got %+v", p)
				}
			}
			if p.ToolName == "run_command" {
				foundCommand = true
				if cmd, _ := p.RawInput["command"].(string); cmd != "go test ./..." {
					t.Fatalf("expected normalized command arg, got %+v", p.RawInput)
				}
			}
		}
	}
	if msgCount != 5 || !foundEdit || !foundCommand {
		t.Fatalf("tailPage checks failed: msgCount=%d foundEdit=%v foundCommand=%v", msgCount, foundEdit, foundCommand)
	}
}
