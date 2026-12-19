package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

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
	if err := d.chatSvc.db.QueryRowContext(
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
		_ = d.chatSvc.db.QueryRowContext(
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
		"id":            "s-ho-rpc",
		"workspace_dir": t.TempDir(),
		"provider_kind": "codex",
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
	if _, err := dManual.chatSvc.db.ExecContext(ctx, `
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
	d.persistChatItem(
		ctx, d.chatSvc, "s-hook", "epoch-1", "appr-hook", "turn-1",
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
