package agui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
)

func writeSSEEvent(w http.ResponseWriter, ev map[string]any) {
	raw, _ := json.Marshal(ev)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func TestAGUIPostSSERoundTripToolApprovalAndCancel(t *testing.T) {
	const secretToken = "agui-secret-token-998877"
	var runCount atomic.Int32
	streamStarted := make(chan struct{}, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-openbot-agent-token") != secretToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("rejected token " + secretToken))
			return
		}
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"defaultModel":"gpt-6","models":[{"id":"gpt-6","displayName":"GPT-6","efforts":["low","high"],"defaultEffort":"high"}]}`))
			return
		}
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "https://evil.example/steal")
			w.WriteHeader(http.StatusFound)
			return
		}
		if r.URL.Path == "/truncated" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			writeSSEEvent(w, map[string]any{"type": "RUN_STARTED", "threadId": "t1", "runId": "r-trunc"})
			return
		}
		if r.URL.Path == "/stall" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			writeSSEEvent(w, map[string]any{"type": "RUN_STARTED", "threadId": "t1", "runId": "r-stall"})
			streamStarted <- struct{}{}
			<-r.Context().Done()
			return
		}

		var input struct {
			ThreadID string    `json:"threadId"`
			RunID    string    `json:"runId"`
			Messages []Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		n := runCount.Add(1)
		writeSSEEvent(w, map[string]any{"type": "RUN_STARTED", "threadId": input.ThreadID, "runId": input.RunID})
		if n == 1 {
			writeSSEEvent(w, map[string]any{"type": "REASONING_MESSAGE_CONTENT", "messageId": "r1", "delta": "checking weather"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-1", "toolCallName": "read_file"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_ARGS", "toolCallId": "tc-1", "delta": `{"path":"README.md"}`})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_END", "toolCallId": "tc-1"})
			writeSSEEvent(w, map[string]any{
				"type":     "RUN_FINISHED",
				"threadId": input.ThreadID,
				"runId":    input.RunID,
				"outcome":  map[string]any{"type": "success", "pendingToolCallIds": []string{"tc-1"}},
			})
			return
		}

		sawToolResult := false
		for _, m := range input.Messages {
			if m.Role == "tool" && m.ToolCallID == "tc-1" && m.Content == "readme-contents" {
				sawToolResult = true
			}
		}
		if !sawToolResult {
			writeSSEEvent(w, map[string]any{"type": "RUN_ERROR", "message": "missing tool result for tc-1"})
			return
		}
		writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_START", "messageId": "m-final"})
		writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m-final", "delta": "Summary: "})
		writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m-final", "delta": "all good."})
		writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_END", "messageId": "m-final"})
		writeSSEEvent(w, map[string]any{
			"type":     "RUN_FINISHED",
			"threadId": input.ThreadID,
			"runId":    input.RunID,
			"usage":    []map[string]any{{"inputTokens": 120, "outputTokens": 45}},
		})
	}))
	defer srv.Close()

	adapter := &Adapter{
		Endpoint:   srv.URL,
		AuthHeader: "x-openbot-agent-token",
		AuthToken:  secretToken,
		Tools:      []ToolDefinition{{Name: "read_file", Description: "Read a file"}},
		ToolExecutor: func(_ context.Context, call ToolCall) (string, error) {
			if call.ID != "tc-1" || call.Name != "read_file" {
				return "", fmt.Errorf("unexpected call %+v", call)
			}
			return "readme-contents", nil
		},
	}

	probeRes, err := adapter.ProbeModels(context.Background(), catalog.Scope{})
	if err != nil || probeRes.DefaultModel != "gpt-6" || len(probeRes.Models) != 1 || probeRes.Models[0].DefaultEffort != "high" {
		t.Fatalf("ProbeModels = (%+v, %v)", probeRes, err)
	}

	var mu sync.Mutex
	var gotText, gotThinking strings.Builder
	var gotUsage *adapters.TokenUsage
	var approvalAsked atomic.Bool
	var turnCompleted atomic.Bool

	sess, err := adapter.Open(context.Background(), adapters.SessionConfig{
		PermissionMode: adapters.PermissionAsk,
		Instructions:   "Be concise.",
		OnEvent: func(ev adapters.SessionEvent) {
			mu.Lock()
			defer mu.Unlock()
			switch ev.Kind {
			case adapters.EventTextDelta:
				gotText.WriteString(ev.Delta)
			case adapters.EventThinkingDelta:
				gotThinking.WriteString(ev.Delta)
			case adapters.EventUsage:
				gotUsage = ev.Usage
			case adapters.EventTurnCompleted:
				turnCompleted.Store(true)
			}
		},
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			approvalAsked.Store(true)
			if req.ToolName != "read_file" || req.ToolUseID != "tc-1" {
				t.Errorf("unexpected inbound tool approval req: %+v", req)
			}
			return adapters.InboundDecision{Allow: true}, nil
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "read README"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !approvalAsked.Load() || !turnCompleted.Load() || runCount.Load() != 2 {
		t.Fatalf("approval=%v completed=%v runs=%d", approvalAsked.Load(), turnCompleted.Load(), runCount.Load())
	}
	mu.Lock()
	text := gotText.String()
	thinking := gotThinking.String()
	usage := gotUsage
	mu.Unlock()
	if text != "Summary: all good." || thinking != "checking weather" || usage == nil || usage.TotalTokens != 165 {
		t.Fatalf("unexpected stream output: text=%q thinking=%q usage=%+v", text, thinking, usage)
	}

	redirAdapter := &Adapter{Endpoint: srv.URL + "/redirect", AuthHeader: "x-openbot-agent-token", AuthToken: secretToken}
	redirSess, err := redirAdapter.Open(context.Background(), adapters.SessionConfig{})
	if err != nil {
		t.Fatalf("Open redirect: %v", err)
	}
	if err := redirSess.Send(context.Background(), adapters.PromptRequest{Text: "hi"}); !errors.Is(err, ErrRedirectRefused) {
		t.Fatalf("3xx redirect must return ErrRedirectRefused, got %v", err)
	}

	badAuthAdapter := &Adapter{Endpoint: srv.URL, AuthHeader: "x-openbot-agent-token", AuthToken: "wrong-" + secretToken}
	badAuthSess, err := badAuthAdapter.Open(context.Background(), adapters.SessionConfig{})
	if err != nil {
		t.Fatalf("Open badAuth: %v", err)
	}
	badErr := badAuthSess.Send(context.Background(), adapters.PromptRequest{Text: "hi"})
	if badErr == nil || strings.Contains(badErr.Error(), "wrong-"+secretToken) {
		t.Fatalf("error must fail and never leak auth token, got %v", badErr)
	}

	stallAdapter := &Adapter{Endpoint: srv.URL + "/stall", AuthHeader: "x-openbot-agent-token", AuthToken: secretToken}
	stallSess, err := stallAdapter.Open(context.Background(), adapters.SessionConfig{ReadOnlyMode: adapters.ReadOnlyToolFree})
	if err != nil {
		t.Fatalf("Open stall: %v", err)
	}
	if err := stallSess.SetPermissionMode(context.Background(), adapters.PermissionFullAccess); !errors.Is(err, ErrReadOnlyModeLocked) {
		t.Fatalf("SetPermissionMode in ReadOnlyToolFree must return ErrReadOnlyModeLocked, got %v", err)
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- stallSess.Send(context.Background(), adapters.PromptRequest{Text: "wait"})
	}()
	<-streamStarted
	_ = stallSess.Interrupt(context.Background())
	select {
	case cancelErr := <-errCh:
		if !errors.Is(cancelErr, context.Canceled) {
			t.Fatalf("Interrupt must cancel SSE stream cleanly, got %v", cancelErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Interrupt did not cancel active AG-UI stream in time")
	}

	truncAdapter := &Adapter{Endpoint: srv.URL + "/truncated", AuthHeader: "x-openbot-agent-token", AuthToken: secretToken}
	truncSess, err := truncAdapter.Open(context.Background(), adapters.SessionConfig{})
	if err != nil {
		t.Fatalf("Open truncated: %v", err)
	}
	if err := truncSess.Send(context.Background(), adapters.PromptRequest{Text: "hi"}); !errors.Is(err, ErrStreamTruncated) {
		t.Fatalf("SSE EOF before RUN_FINISHED must return ErrStreamTruncated, got %v", err)
	}
}

func TestAGUIToolsArrayProbeTrimAndServerToolResultOrdering(t *testing.T) {
	const token = "trim-secret-token"
	var mu sync.Mutex
	var rawBodies []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-openbot-agent-token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"defaultModel":"m1","models":[{"id":"m1","displayName":"M1"}]}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		rawBodies = append(rawBodies, string(body))
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeSSEEvent(w, map[string]any{"type": "RUN_STARTED", "threadId": "t1", "runId": "r1"})
		writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-srv", "toolCallName": "lookup"})
		writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_ARGS", "toolCallId": "tc-srv", "delta": `{"q":"go"}`})
		writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_END", "toolCallId": "tc-srv"})
		writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_RESULT", "toolCallId": "tc-srv", "content": "ok-result"})

		switch r.URL.Path {
		case "/trunc-tool":
			return
		case "/err-tool":
			writeSSEEvent(w, map[string]any{"type": "RUN_ERROR", "message": "boom after tool result"})
			return
		default:
			writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m1", "delta": "done"})
			writeSSEEvent(w, map[string]any{"type": "RUN_FINISHED", "threadId": "t1", "runId": "r1"})
		}
	}))
	defer srv.Close()

	nilToolsAdapter := &Adapter{
		Endpoint:   srv.URL,
		AuthHeader: "x-openbot-agent-token",
		AuthToken:  "  " + token + " \n",
	}
	if res, err := nilToolsAdapter.ProbeModels(context.Background(), catalog.Scope{}); err != nil || res.DefaultModel != "m1" {
		t.Fatalf("ProbeModels with padded token failed: (%+v, %v)", res, err)
	}

	live, err := nilToolsAdapter.Open(context.Background(), adapters.SessionConfig{})
	if err != nil {
		t.Fatalf("Open nilTools: %v", err)
	}
	sess := live.(*Session)
	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "check"}); err != nil {
		t.Fatalf("Send nilTools: %v", err)
	}

	msgs := sess.Messages()
	if len(msgs) != 3 || msgs[0].Role != "user" || msgs[1].Role != "assistant" || msgs[2].Role != "tool" {
		t.Fatalf("expected [user, assistant, tool] order, got %+v", msgs)
	}
	if len(msgs[1].ToolCalls) != 1 || msgs[1].ToolCalls[0].ID != "tc-srv" || msgs[2].ToolCallID != "tc-srv" {
		t.Fatalf("unexpected tool linkage in messages: %+v", msgs)
	}

	toolFreeAdapter := &Adapter{
		Endpoint:   srv.URL,
		AuthHeader: "x-openbot-agent-token",
		AuthToken:  token,
		Tools:      []ToolDefinition{{Name: "read_file"}},
	}
	tfSess, err := toolFreeAdapter.Open(context.Background(), adapters.SessionConfig{ReadOnlyMode: adapters.ReadOnlyToolFree})
	if err != nil {
		t.Fatalf("Open toolFree: %v", err)
	}
	if err := tfSess.Send(context.Background(), adapters.PromptRequest{Text: "no tools"}); err != nil {
		t.Fatalf("Send toolFree: %v", err)
	}

	mu.Lock()
	bodies := append([]string(nil), rawBodies...)
	mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("expected 2 captured request bodies, got %d", len(bodies))
	}
	for i, raw := range bodies {
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("body %d invalid JSON: %v", i, err)
		}
		if string(parsed["tools"]) != "[]" {
			t.Fatalf("body %d must encode tools as [], got %s", i, string(parsed["tools"]))
		}
	}

	for _, tc := range []struct {
		path    string
		wantErr error
	}{
		{path: "/trunc-tool", wantErr: ErrStreamTruncated},
		{path: "/err-tool"},
	} {
		a := &Adapter{Endpoint: srv.URL + tc.path, AuthHeader: "x-openbot-agent-token", AuthToken: token}
		sLive, err := a.Open(context.Background(), adapters.SessionConfig{})
		if err != nil {
			t.Fatalf("Open %s: %v", tc.path, err)
		}
		s := sLive.(*Session)
		sendErr := s.Send(context.Background(), adapters.PromptRequest{Text: "fail"})
		if sendErr == nil || (tc.wantErr != nil && !errors.Is(sendErr, tc.wantErr)) {
			t.Fatalf("%s expected err (%v), got %v", tc.path, tc.wantErr, sendErr)
		}
		for _, m := range s.Messages() {
			if m.Role == "tool" {
				t.Fatalf("%s leaked orphaned tool message on stream failure: %+v", tc.path, s.Messages())
			}
		}
	}
}

func TestAGUIAuditRegressionsPendingDedupTurnIDAndCancelHistory(t *testing.T) {
	var round atomic.Int32
	var modeMu sync.Mutex
	serverMode := "dup"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ThreadID string `json:"threadId"`
			RunID    string `json:"runId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		modeMu.Lock()
		m := serverMode
		modeMu.Unlock()
		n := round.Add(1)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeSSEEvent(w, map[string]any{"type": "RUN_STARTED", "threadId": input.ThreadID, "runId": input.RunID})
		if m == "dup" && n == 1 {
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-dup", "toolCallName": "read_file"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_END", "toolCallId": "tc-dup"})
			writeSSEEvent(w, map[string]any{
				"type":     "RUN_FINISHED",
				"threadId": input.ThreadID,
				"runId":    input.RunID,
				"outcome":  map[string]any{"type": "success", "pendingToolCallIds": []string{"tc-dup", "tc-dup"}},
			})
			return
		}
		if m == "two_cancel" && n == 1 {
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-1", "toolCallName": "step_one"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_END", "toolCallId": "tc-1"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-2", "toolCallName": "step_two"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_END", "toolCallId": "tc-2"})
			writeSSEEvent(w, map[string]any{
				"type":     "RUN_FINISHED",
				"threadId": input.ThreadID,
				"runId":    input.RunID,
				"outcome":  map[string]any{"type": "success", "pendingToolCallIds": []string{"tc-1", "tc-2"}},
			})
			return
		}
		writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m-ok", "delta": "done"})
		writeSSEEvent(w, map[string]any{"type": "RUN_FINISHED", "threadId": input.ThreadID, "runId": input.RunID})
	}))
	defer srv.Close()

	var execMu sync.Mutex
	execCounts := map[string]int{}
	var sess *Session
	adapter := &Adapter{
		Endpoint: srv.URL,
		Tools:    []ToolDefinition{{Name: "read_file"}, {Name: "step_one"}, {Name: "step_two"}},
		ToolExecutor: func(_ context.Context, call ToolCall) (string, error) {
			execMu.Lock()
			execCounts[call.ID]++
			execMu.Unlock()
			if call.ID == "tc-1" && sess != nil {
				_ = sess.Interrupt(context.Background())
			}
			return "ok:" + call.ID, nil
		},
	}

	var evMu sync.Mutex
	var missingTurnID int
	live, err := adapter.Open(context.Background(), adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventToolEnd && strings.TrimSpace(ev.TurnID) == "" {
				evMu.Lock()
				missingTurnID++
				evMu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sess = live.(*Session)

	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "dup"}); err != nil {
		t.Fatalf("Send(dup): %v", err)
	}
	execMu.Lock()
	dupCount := execCounts["tc-dup"]
	execMu.Unlock()
	if dupCount != 1 {
		t.Fatalf("duplicate pendingToolCallIds executed %d times, want 1", dupCount)
	}

	round.Store(0)
	modeMu.Lock()
	serverMode = "two_cancel"
	modeMu.Unlock()
	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "cancel"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on mid-tool interrupt, got %v", err)
	}

	evMu.Lock()
	missing := missingTurnID
	evMu.Unlock()
	if missing != 0 {
		t.Fatalf("observed %d EventToolEnd events with empty TurnID", missing)
	}

	msgs := sess.Messages()
	for i, m := range msgs {
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		answered := map[string]int{}
		for j := i + 1; j < len(msgs) && msgs[j].Role == "tool"; j++ {
			answered[msgs[j].ToolCallID]++
		}
		for _, tc := range m.ToolCalls {
			if answered[tc.ID] != 1 {
				t.Fatalf("tool call %s answered %d times in messages: %+v", tc.ID, answered[tc.ID], msgs)
			}
		}
	}
}

func TestAGUIProbeModelsRefusesRedirect(t *testing.T) {
	var followed atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			w.Header().Set("Location", srv.URL+"/redirected-models")
			w.WriteHeader(http.StatusFound)
		case "/redirected-models":
			followed.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"defaultModel":"leaked","models":[{"id":"leaked"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter := &Adapter{
		Endpoint:   srv.URL,
		AuthHeader: "x-openbot-agent-token",
		AuthToken:  "probe-secret-token",
	}
	if _, err := adapter.ProbeModels(context.Background(), catalog.Scope{}); !errors.Is(err, ErrRedirectRefused) {
		t.Fatalf("ProbeModels on HTTP 302 = %v, want ErrRedirectRefused", err)
	}
	if followed.Load() {
		t.Fatal("ProbeModels followed 302 redirect target")
	}
}

func TestAGUIMultiRoundPreservesTurnAndPlacesArgsInRawInput(t *testing.T) {
	var round atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ThreadID string `json:"threadId"`
			RunID    string `json:"runId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		n := round.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeSSEEvent(w, map[string]any{"type": "RUN_STARTED", "threadId": input.ThreadID, "runId": input.RunID})
		if n == 1 {
			writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m1", "delta": "round1 "})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-1", "toolCallName": "read_file"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_ARGS", "toolCallId": "tc-1", "delta": `{"path":`})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_ARGS", "toolCallId": "tc-1", "delta": `"go.mod"}`})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_END", "toolCallId": "tc-1"})
			writeSSEEvent(w, map[string]any{
				"type":     "RUN_FINISHED",
				"threadId": input.ThreadID,
				"runId":    input.RunID,
				"outcome":  map[string]any{"type": "success", "pendingToolCallIds": []string{"tc-1"}},
			})
			return
		}
		writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m2", "delta": "round2"})
		writeSSEEvent(w, map[string]any{"type": "RUN_FINISHED", "threadId": input.ThreadID, "runId": input.RunID})
	}))
	defer srv.Close()

	adapter := &Adapter{
		Endpoint: srv.URL,
		Tools:    []ToolDefinition{{Name: "read_file"}},
		ToolExecutor: func(_ context.Context, call ToolCall) (string, error) {
			return "module test", nil
		},
	}

	var events []adapters.SessionEvent
	sess, err := adapter.Open(context.Background(), adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			events = append(events, ev)
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "go"}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	var startCount int
	var firstTurnID string
	var gotArgsInput string
	var gotArgsPath string
	for _, ev := range events {
		if ev.TurnID != "" {
			if firstTurnID == "" {
				firstTurnID = ev.TurnID
			} else if ev.TurnID != firstTurnID {
				t.Fatalf("multi-round run changed TurnID from %q to %q (%+v)", firstTurnID, ev.TurnID, ev)
			}
		}
		switch ev.Kind {
		case adapters.EventTurnStarted:
			startCount++
		case adapters.EventToolUpdate:
			if ev.Delta != "" {
				t.Fatalf("TOOL_CALL_ARGS leaked into stdout Delta: %+v", ev)
			}
			gotArgsInput = string(ev.RawInput)
			gotArgsPath = ev.FilePath
		}
	}
	if startCount != 1 {
		t.Fatalf("expected exactly 1 EventTurnStarted across multi-round run, got %d", startCount)
	}
	if gotArgsInput != `{"path":"go.mod"}` || gotArgsPath != "go.mod" {
		t.Fatalf("expected TOOL_CALL_ARGS in RawInput with FilePath=go.mod, got input=%q path=%q", gotArgsInput, gotArgsPath)
	}
}

func TestAGUISetModelDefaultClearsPreviousModel(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ForwardedProps map[string]any `json:"forwardedProps"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body.ForwardedProps["model"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSEEvent(w, map[string]any{"type": "RUN_STARTED"})
		writeSSEEvent(w, map[string]any{"type": "RUN_FINISHED"})
	}))
	defer srv.Close()

	adp := &Adapter{Endpoint: srv.URL}
	sess, err := adp.Open(context.Background(), adapters.SessionConfig{Model: "gpt-4.1", Effort: "high"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if err := sess.SetModel(context.Background(), "", ""); err != nil {
		t.Fatalf("SetModel default: %v", err)
	}
	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "hi"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotModel != "" {
		t.Fatalf("forwardedProps.model after SetModel(\"\", \"\") = %q, want empty", gotModel)
	}
}

func TestAGUISubagentToolCallsExcludedFromTopLevelAssistantMessages(t *testing.T) {
	var round int
	var secondTurnMessages []Message
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		round++
		var body struct {
			Messages []Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch round {
		case 1:
			writeSSEEvent(w, map[string]any{"type": "RUN_STARTED"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-top", "toolCallName": "delegate"})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_ARGS", "toolCallId": "tc-top", "delta": `{"task":"inspect"}`})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_END", "toolCallId": "tc-top"})
			writeSSEEvent(w, map[string]any{
				"type":            "TOOL_CALL_START",
				"toolCallId":      "tc-sub-1",
				"toolCallName":    "read_file",
				"producerAgentId": "worker-1",
			})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_ARGS", "toolCallId": "tc-sub-1", "delta": `{"path":"a.go"}`})
			writeSSEEvent(w, map[string]any{
				"type":            "TOOL_CALL_RESULT",
				"toolCallId":      "tc-sub-1",
				"producerAgentId": "worker-1",
				"content":         "package a",
			})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_START", "toolCallId": "tc-sub-2", "toolCallName": "grep"})
			writeSSEEvent(w, map[string]any{
				"type":             "TOOL_CALL_RESULT",
				"toolCallId":       "tc-sub-2",
				"parentToolCallId": "tc-top",
				"content":          "match",
			})
			writeSSEEvent(w, map[string]any{"type": "TOOL_CALL_RESULT", "toolCallId": "tc-top", "content": "subagent done"})
			writeSSEEvent(w, map[string]any{"type": "TEXT_MESSAGE_CONTENT", "messageId": "m1", "delta": "all set"})
			writeSSEEvent(w, map[string]any{"type": "RUN_FINISHED"})
		case 2:
			secondTurnMessages = body.Messages
			writeSSEEvent(w, map[string]any{"type": "RUN_STARTED"})
			writeSSEEvent(w, map[string]any{
				"type":            "TOOL_CALL_START",
				"toolCallId":      "tc-sub-only",
				"toolCallName":    "read_file",
				"producerAgentId": "worker-2",
			})
			writeSSEEvent(w, map[string]any{
				"type":            "TOOL_CALL_RESULT",
				"toolCallId":      "tc-sub-only",
				"producerAgentId": "worker-2",
				"content":         "ignored in top history",
			})
			writeSSEEvent(w, map[string]any{"type": "RUN_FINISHED"})
		}
	}))
	defer srv.Close()

	var subStarts int
	adp := &Adapter{Endpoint: srv.URL}
	sess, err := adp.Open(context.Background(), adapters.SessionConfig{
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventToolStart && ev.ProducerAgentID != "" {
				subStarts++
			}
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "first"}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	if err := sess.Send(context.Background(), adapters.PromptRequest{Text: "second"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}

	if subStarts != 2 {
		t.Fatalf("expected 2 subagent EventToolStart emissions, got %d", subStarts)
	}
	toolResults := make(map[string]bool)
	for _, m := range secondTurnMessages {
		if m.Role == "tool" {
			toolResults[m.ToolCallID] = true
		}
	}
	var topCalls []string
	for _, m := range secondTurnMessages {
		if m.Role != "assistant" {
			continue
		}
		for _, tc := range m.ToolCalls {
			topCalls = append(topCalls, tc.ID)
			if !toolResults[tc.ID] {
				t.Fatalf("assistant toolCall %q has no matching role=tool message in %+v", tc.ID, secondTurnMessages)
			}
		}
	}
	if len(topCalls) != 1 || topCalls[0] != "tc-top" {
		t.Fatalf("top-level assistant toolCalls = %v, want [tc-top]", topCalls)
	}

	allMsgs := sess.(*Session).Messages()
	if len(allMsgs) != 4 || allMsgs[3].Role != "user" {
		t.Fatalf("subagent-only turn should not append empty assistant message: %+v", allMsgs)
	}
}

func TestAGUIUsageMultiStepContextAndCacheNormalization(t *testing.T) {
	multi := extractUsage(map[string]any{
		"usage": []any{
			map[string]any{
				"input_tokens":                float64(200),
				"cache_read_input_tokens":     float64(40000),
				"cache_creation_input_tokens": float64(5000),
				"output_tokens":               float64(300),
				"instructionsTokens":          float64(8000),
				"contextWindow":               float64(200000),
			},
			map[string]any{
				"input_tokens":                float64(300),
				"cache_read_input_tokens":     float64(46000),
				"cache_creation_input_tokens": float64(1000),
				"output_tokens":               float64(500),
				"instructionsTokens":          float64(8000),
				"contextWindow":               float64(200000),
			},
		},
	}, "run-multi", true)
	if multi == nil || !multi.TurnCumulative || multi.UsageKey != "agui-run:run-multi" {
		t.Fatalf("multi-step AG-UI usage metadata mismatch: %+v", multi)
	}
	if multi.InputTokens != 500 || multi.CacheReadTokens != 86000 || multi.CacheWriteTokens != 6000 || multi.OutputTokens != 800 {
		t.Fatalf("multi-step AG-UI billing sum mismatch: %+v", multi)
	}
	if multi.TotalTokens != 47800 || multi.InstructionsTokens != 8000 || multi.ContextWindow != 200000 {
		t.Fatalf("multi-step AG-UI context occupancy must reflect last step only (47800, instr=8000), got %+v", multi)
	}

	openai := extractUsage(map[string]any{
		"usage": map[string]any{
			"promptTokens":          float64(10000),
			"completionTokens":      float64(200),
			"prompt_tokens_details": map[string]any{"cached_tokens": float64(8000)},
		},
	}, "run-oai", true)
	if openai == nil || openai.InputTokens != 2000 || openai.CacheReadTokens != 8000 ||
		openai.OutputTokens != 200 || openai.TotalTokens != 10200 {
		t.Fatalf("OpenAI inclusive AG-UI usage normalization mismatch: %+v", openai)
	}
}

func TestAGUIEmitsPerStepUsageBeforeRunFinished(t *testing.T) {
	var usages []*adapters.TokenUsage
	st := &sseRunState{
		threadID:      "th-1",
		turnID:        "turn-1",
		runID:         "run-1",
		emitTurnStart: true,
		emit: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventUsage && ev.Usage != nil {
				cp := *ev.Usage
				usages = append(usages, &cp)
			}
		},
	}
	_ = st.applyEvent(map[string]any{
		"type": "STEP_FINISHED",
		"usage": map[string]any{
			"input_tokens":            float64(1000),
			"cache_read_input_tokens": float64(19000),
			"output_tokens":           float64(250),
			"contextWindow":           float64(200000),
		},
	})
	_ = st.applyEvent(map[string]any{
		"type": "RUN_FINISHED",
		"usage": map[string]any{
			"input_tokens":            float64(1500),
			"cache_read_input_tokens": float64(39000),
			"output_tokens":           float64(500),
			"contextWindow":           float64(200000),
		},
	})
	if len(usages) != 2 {
		t.Fatalf("expected 2 usage events (STEP_FINISHED + RUN_FINISHED), got %d: %+v", len(usages), usages)
	}
	if usages[0].TurnCumulative || usages[0].InputTokens != 1000 || usages[0].CacheReadTokens != 19000 {
		t.Fatalf("STEP_FINISHED usage must be non-cumulative per-step: %+v", usages[0])
	}
	if !usages[1].TurnCumulative || usages[1].OutputTokens != 500 {
		t.Fatalf("RUN_FINISHED after STEP_FINISHED must reconcile as TurnCumulative: %+v", usages[1])
	}
}

func TestAGUISessionCachesInstructionsTokensAcrossStepsAndRuns(t *testing.T) {
	sess := &Session{}
	var usages []*adapters.TokenUsage
	emit := func(ev adapters.SessionEvent) {
		if ev.Kind == adapters.EventUsage && ev.Usage != nil {
			cp := *ev.Usage
			usages = append(usages, &cp)
		}
	}

	run1 := &sseRunState{
		threadID:      "th-cache",
		turnID:        "turn-1",
		runID:         "run-1",
		emitTurnStart: true,
		emit:          emit,
		enrichUsage:   sess.enrichUsage,
	}
	_ = run1.applyEvent(map[string]any{
		"type": "STEP_FINISHED",
		"usage": map[string]any{
			"input_tokens":       float64(9000),
			"output_tokens":      float64(120),
			"instructionsTokens": float64(8400),
			"contextWindow":      float64(200000),
		},
	})
	_ = run1.applyEvent(map[string]any{
		"type": "RUN_FINISHED",
		"usage": map[string]any{
			"input_tokens":  float64(12000),
			"output_tokens": float64(300),
			"contextWindow": float64(200000),
		},
	})

	run2 := &sseRunState{
		threadID:      "th-cache",
		turnID:        "turn-2",
		runID:         "run-2",
		emitTurnStart: true,
		emit:          emit,
		enrichUsage:   sess.enrichUsage,
	}
	_ = run2.applyEvent(map[string]any{
		"type": "STEP_FINISHED",
		"usage": map[string]any{
			"input_tokens":  float64(14000),
			"output_tokens": float64(200),
		},
	})
	_ = run2.applyEvent(map[string]any{
		"type": "RUN_FINISHED",
		"usage": map[string]any{
			"input_tokens":       float64(16000),
			"output_tokens":      float64(400),
			"instructionsTokens": float64(9100),
		},
	})

	if len(usages) != 4 {
		t.Fatalf("expected 4 usage events across 2 runs, got %d: %+v", len(usages), usages)
	}
	if usages[0].InstructionsTokens != 8400 || usages[1].InstructionsTokens != 8400 ||
		usages[2].InstructionsTokens != 8400 || usages[3].InstructionsTokens != 9100 {
		t.Fatalf("cached instructionsTokens mismatch: got [%d, %d, %d, %d], want [8400, 8400, 8400, 9100]",
			usages[0].InstructionsTokens, usages[1].InstructionsTokens,
			usages[2].InstructionsTokens, usages[3].InstructionsTokens)
	}
}
