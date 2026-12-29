package pi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
)

type pipeCloser struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p pipeCloser) Close() error {
	_ = p.r.Close()
	return p.w.Close()
}

func TestPiVersionGatesSessionVsForkAndSkippedEventSalvage(t *testing.T) {
	if _, err := BuildLaunchArgs(adapters.SessionConfig{
		PermissionMode: adapters.PermissionAsk,
		CLIVersion:     "1.6.0",
	}, "", "", ""); !errors.Is(err, ErrFullAccessOnly) {
		t.Fatalf("Pi non-full-access must fail with ErrFullAccessOnly, got %v", err)
	}

	if _, err := BuildLaunchArgs(adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		ReadOnlyMode:   adapters.ReadOnlyLookAround,
		CLIVersion:     "1.0.3",
	}, "", "", ""); !errors.Is(err, ErrVersionTooOld) {
		t.Fatalf("Pi < 1.0.4 read-only must fail closed, got %v", err)
	}

	if _, err := BuildLaunchArgs(adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		ReadOnlyMode:   adapters.ReadOnlyToolFree,
		CLIVersion:     "1.6.0",
		ExtraArgs:      []string{"--tools", "bash"},
	}, "", "", ""); !errors.Is(err, ErrConflictingToolFlags) {
		t.Fatalf("Pi conflicting --tools flag must fail closed, got %v", err)
	}

	args, err := BuildLaunchArgs(adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		ReadOnlyMode:   adapters.ReadOnlyLookAround,
		CLIVersion:     "1.6.0",
		SkillDirs:      []string{"/skills/a", "/skills/b"},
	}, "/tmp/prompt.md", "--session", "/tmp/s.jsonl")
	if err != nil {
		t.Fatalf("BuildLaunchArgs valid read-only: %v", err)
	}
	joined := strings.Join(args, " ")
	wants := []string{
		"--mode rpc",
		"--tools read,grep,find,ls --no-mcp",
		"--append-system-prompt /tmp/prompt.md",
		"--skill /skills/a",
		"--skill /skills/b",
	}
	for _, want := range wants {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in args %v", want, args)
		}
	}

	dir := t.TempDir()
	sessFile := filepath.Join(dir, "s1.jsonl")
	hdr, _ := json.Marshal(map[string]any{"type": "session", "cwd": dir})
	if err := os.WriteFile(sessFile, append(hdr, '\n'), 0o600); err != nil {
		t.Fatalf("write session file: %v", err)
	}
	if mode, err := ResolveSessionFileMode(sessFile, dir, "windows"); err != nil || mode != "--session" {
		t.Fatalf("same cwd should pick --session, got (%q, %v)", mode, err)
	}
	if mode, err := ResolveSessionFileMode(sessFile, t.TempDir(), "windows"); err != nil || mode != "--fork" {
		t.Fatalf("different cwd should pick --fork, got (%q, %v)", mode, err)
	}

	if res, ok := SalvageSkippedEvent(`{"type":"turn_end","messages":[`); !ok || res.Type != "turn_end" || res.ContentLost {
		t.Fatalf("unexpected lifecycle salvage: (%+v, %v)", res, ok)
	}
	toolPrefix := `{"type":"tool_execution_end","toolCallId":"c1","toolName":"read","result":"huge`
	if res, ok := SalvageSkippedEvent(toolPrefix); !ok || res.ToolCallID != "c1" || !res.ContentLost {
		t.Fatalf("unexpected tool salvage: (%+v, %v)", res, ok)
	}
}

func TestPiSessionCompactionWaitOversizeRecoveryAndProbeAutoCancel(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var stateCalls atomic.Int32
	var dialogCancelled atomic.Bool
	var gotPromptSteer atomic.Bool
	var srv *jsonlrpc.Peer

	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var cmd map[string]any
			if json.Unmarshal(line, &cmd) != nil {
				return true
			}
			typ, _ := cmd["type"].(string)
			id, _ := cmd["id"].(string)
			switch typ {
			case "get_state":
				n := stateCalls.Add(1)
				compacting := n == 2
				_ = srv.SendRaw(map[string]any{
					"id": id, "type": "response", "command": "get_state", "success": true,
					"data": map[string]any{
						"sessionFile":  "/tmp/pi.jsonl",
						"isCompacting": compacting,
						"model":        map[string]any{"provider": "anthropic", "id": "claude-sonnet"},
					},
				})
			case "prompt":
				if cmd["streamingBehavior"] == "steer" {
					gotPromptSteer.Store(true)
				}
				_ = srv.SendRaw(map[string]any{
					"id": id, "type": "response", "command": "prompt", "success": true,
				})
			case "get_available_models":
				_ = srv.SendRaw(map[string]any{
					"type": "extension_ui_request", "id": "dlg-1", "method": "confirm", "title": "Trust?",
				})
				_ = srv.SendRaw(map[string]any{
					"id": id, "type": "response", "command": "get_available_models", "success": true,
					"data": map[string]any{
						"models": []map[string]any{
							{"id": "claude-sonnet", "name": "Claude Sonnet", "provider": "anthropic", "reasoning": true, "contextWindow": 200000},
						},
					},
				})
			case "extension_ui_response":
				if cmd["cancelled"] == true {
					dialogCancelled.Store(true)
				}
			}
			return true
		},
	})
	defer func() { _ = srv.Close() }()

	var evMu sync.Mutex
	var events []adapters.SessionEvent
	turnEnd := make(chan struct{}, 2)

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
			if ev.Kind == adapters.EventTurnCompleted {
				turnEnd <- struct{}{}
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if err := sess.Send(ctx, adapters.PromptRequest{Text: "steer now", Steer: true}); err != nil {
		t.Fatalf("Send after compaction wait: %v", err)
	}
	if !gotPromptSteer.Load() || stateCalls.Load() < 3 {
		t.Fatalf("expected compaction wait + steer dispatch, stateCalls=%d steer=%v", stateCalls.Load(), gotPromptSteer.Load())
	}

	_ = srv.SendRaw(map[string]any{"type": "turn_end"})
	select {
	case <-turnEnd:
		t.Fatal("intermediate turn_end must not emit EventTurnCompleted")
	case <-time.After(30 * time.Millisecond):
	}
	_ = srv.SendRaw(map[string]any{"type": "agent_end"})
	select {
	case <-turnEnd:
	case <-time.After(time.Second):
		t.Fatal("expected agent_end EventTurnCompleted")
	}

	pC2SR, pC2SW := io.Pipe()
	pS2CR, pS2CW := io.Pipe()
	dlgDone := make(chan struct{}, 1)
	var probeSrv *jsonlrpc.Peer
	probeSrv = jsonlrpc.NewPeer(pC2SR, pS2CW, pipeCloser{r: pC2SR, w: pS2CW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var cmd map[string]any
			_ = json.Unmarshal(line, &cmd)
			typ, _ := cmd["type"].(string)
			id, _ := cmd["id"].(string)
			switch typ {
			case "get_state":
				go func() {
					_ = probeSrv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_state", "success": true,
						"data": map[string]any{
							"sessionFile": "/tmp/p.jsonl",
							"model":       map[string]any{"provider": "anthropic", "id": "claude-sonnet"},
						},
					})
				}()
			case "get_available_models":
				go func() {
					_ = probeSrv.SendRaw(map[string]any{
						"type": "extension_ui_request", "id": "dlg-probe", "method": "confirm", "title": "Skip",
					})
					<-dlgDone
					_ = probeSrv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_available_models", "success": true,
						"data": map[string]any{
							"models": []map[string]any{
								{"id": "claude-sonnet", "name": "Sonnet", "provider": "anthropic", "reasoning": true},
							},
						},
					})
				}()
			case "extension_ui_response":
				if cmd["cancelled"] == true {
					dialogCancelled.Store(true)
					select {
					case dlgDone <- struct{}{}:
					default:
					}
				}
			}
			return true
		},
	})
	defer func() { _ = probeSrv.Close() }()

	probeRes, err := ProbeWithStream(ctx, pS2CR, pC2SW)
	if err != nil || len(probeRes.Models) != 1 || probeRes.DefaultModel != "anthropic/claude-sonnet" {
		t.Fatalf("ProbeWithStream = (%+v, %v)", probeRes, err)
	}
	if !dialogCancelled.Load() {
		t.Fatal("expected extension_ui_request to be auto-cancelled during probe")
	}
}

func TestPiLegacyImageCapEnforcedBelow151(t *testing.T) {
	run := func(cliVer string, wantErr error) {
		t.Helper()
		ctx := context.Background()
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		var srv *jsonlrpc.Peer
		srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
			OnRawLine: func(line []byte) bool {
				var cmd map[string]any
				_ = json.Unmarshal(line, &cmd)
				typ, _ := cmd["type"].(string)
				id, _ := cmd["id"].(string)
				switch typ {
				case "get_state":
					_ = srv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_state", "success": true,
						"data": map[string]any{"sessionFile": "/tmp/p.jsonl"},
					})
				case "prompt":
					_ = srv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "prompt", "success": true,
					})
				}
				return true
			},
		})
		defer func() { _ = srv.Close() }()

		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
			PermissionMode: adapters.PermissionFullAccess,
			CLIVersion:     cliVer,
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream(%s): %v", cliVer, err)
		}
		defer func() { _ = sess.Close(ctx) }()

		oversized := strings.Repeat("A", (MaxLegacyImageBytes/3+4)*4)
		err = sess.Send(ctx, adapters.PromptRequest{
			Text: "check image",
			Parts: []adapters.ContentPart{
				{Type: "image", MIMEType: "image/png", Data: oversized},
			},
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("CLIVersion=%s Send oversized image err=%v, want %v", cliVer, err, wantErr)
		}
	}

	run("1.5.0", ErrLegacyImageTooLarge)
	run("1.5.1", nil)
}

func TestPiExtensionDialogCancelsOnSessionCloseAndPeerClose(t *testing.T) {
	runCase := func(closeBySession bool) {
		t.Helper()
		ctx := context.Background()
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()

		var srv *jsonlrpc.Peer
		srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
			OnRawLine: func(line []byte) bool {
				var cmd map[string]any
				_ = json.Unmarshal(line, &cmd)
				if cmd["type"] == "get_state" {
					id, _ := cmd["id"].(string)
					_ = srv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_state", "success": true,
						"data": map[string]any{"sessionFile": "/tmp/p.jsonl"},
					})
				}
				return true
			},
		})
		defer func() { _ = srv.Close() }()

		started := make(chan struct{}, 1)
		exited := make(chan error, 1)
		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
			PermissionMode: adapters.PermissionFullAccess,
			OnInboundRequest: func(reqCtx context.Context, _ adapters.InboundRequest) (adapters.InboundDecision, error) {
				started <- struct{}{}
				<-reqCtx.Done()
				exited <- reqCtx.Err()
				return adapters.InboundDecision{Cancel: true}, reqCtx.Err()
			},
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		_ = srv.SendRaw(map[string]any{
			"type": "extension_ui_request", "id": "dlg-block", "method": "confirm", "title": "Block",
		})
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for extension dialog handler")
		}

		if closeBySession {
			_ = sess.Close(ctx)
		} else {
			_ = srv.Close()
		}

		select {
		case gotErr := <-exited:
			if !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", gotErr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("blocked extension dialog was not cancelled on close")
		}
	}

	runCase(true)
	runCase(false)
}

func TestPiAuditRegressionsAgentEndSalvageAndEOF(t *testing.T) {
	prefix := `{"id":"e1","type":"turn_end","payload":"` + strings.Repeat("a", 200)
	if res, ok := SalvageSkippedEvent(prefix); !ok || res.Type != "turn_end" || res.ContentLost {
		t.Fatalf("SalvageSkippedEvent failed for non-leading type key: (%+v, %v)", res, ok)
	}
	spaced := `{ "id" : "e2", "type" : "agent_end", "rest": 1`
	if res, ok := SalvageSkippedEvent(spaced); !ok || res.Type != "agent_end" {
		t.Fatalf("SalvageSkippedEvent failed for spaced JSON: (%+v, %v)", res, ok)
	}

	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	go func() {
		dec := json.NewDecoder(c2sR)
		enc := json.NewEncoder(s2cW)
		for {
			var msg struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			}
			if err := dec.Decode(&msg); err != nil {
				return
			}
			switch msg.Type {
			case "get_state":
				_ = enc.Encode(map[string]any{
					"id": msg.ID, "type": "response", "command": "get_state",
					"success": true, "data": map[string]any{"sessionId": "pi-reg"},
				})
			case "prompt":
				_ = enc.Encode(map[string]any{"id": msg.ID, "type": "response", "command": "prompt", "success": true})
				_ = enc.Encode(map[string]any{"type": "tool_execution_start", "toolCallId": "tc1", "toolName": "bash"})
				_ = enc.Encode(map[string]any{"type": "turn_end"})
				_ = enc.Encode(map[string]any{"type": "tool_execution_end", "toolCallId": "tc1", "toolName": "bash"})
				_ = enc.Encode(map[string]any{"type": "turn_end"})
				_ = enc.Encode(map[string]any{"type": "agent_end"})
				_ = s2cW.Close()
				return
			}
		}
	}()

	var completedCount atomic.Int32
	completedCh := make(chan struct{}, 4)
	lostCh := make(chan adapters.SessionEvent, 2)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTurnCompleted {
				completedCount.Add(1)
				completedCh <- struct{}{}
			} else if ev.Kind == adapters.EventSessionLost {
				lostCh <- ev
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	if err := sess.Send(ctx, adapters.PromptRequest{Text: "go"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case <-completedCh:
	case <-time.After(time.Second):
		t.Fatal("missing agent_end EventTurnCompleted")
	}
	select {
	case <-lostCh:
	case <-time.After(time.Second):
		t.Fatal("expected EventSessionLost on unexpected Pi peer EOF")
	}
	if n := completedCount.Load(); n != 1 {
		t.Fatalf("expected exactly 1 EventTurnCompleted for multi-step turn, got %d", n)
	}
	_ = sess.Close(ctx)
}

func TestPiEmitsTurnStartedUsagePartialToolAndErrors(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		sessionID: "pi-parity",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}

	lines := []string{
		`{"type":"agent_start"}`,
		`{"type":"turn_start"}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"plan"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","delta":"{\"command\":\"git status\"}"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"hello"}}`,
		`{"type":"tool_execution_update","toolCallId":"tc-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"step 1"}]}}`,
		`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","usage":{"input":80,"output":20,"cacheRead":10,"contextWindow":200000}}}`,
		`{"type":"agent_end"}`,
		`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"provider failed"}}`,
	}
	for _, line := range lines {
		sess.handleRawLine([]byte(line))
	}

	var startCount int
	var gotText, gotThinking string
	var gotUsage *adapters.TokenUsage
	var gotPartial string
	var gotErr string
	for _, ev := range events {
		switch ev.Kind {
		case adapters.EventTurnStarted:
			startCount++
		case adapters.EventTextDelta:
			gotText += ev.Delta
		case adapters.EventThinkingDelta:
			gotThinking += ev.Delta
		case adapters.EventUsage:
			gotUsage = ev.Usage
		case adapters.EventToolUpdate:
			gotPartial = ev.Delta
		case adapters.EventError:
			gotErr = ev.Detail
		}
	}
	if startCount != 1 {
		t.Fatalf("expected 1 EventTurnStarted for agent_start+turn_start, got %d", startCount)
	}
	if gotText != "hello" {
		t.Fatalf("expected EventTextDelta 'hello' without toolcall_delta leakage, got %q", gotText)
	}
	if gotThinking != "plan" {
		t.Fatalf("expected EventThinkingDelta 'plan', got %q", gotThinking)
	}
	if gotUsage == nil || gotUsage.InputTokens != 80 || gotUsage.OutputTokens != 20 ||
		gotUsage.TotalTokens != 110 || gotUsage.ContextWindow != 200000 {
		t.Fatalf("unexpected Pi usage: %+v", gotUsage)
	}
	if gotPartial != "step 1" {
		t.Fatalf("expected tool partialResult delta 'step 1', got %q", gotPartial)
	}
	if gotErr != "provider failed" {
		t.Fatalf("expected message_end error, got %q", gotErr)
	}
}

func TestPiToolPartialResultDiffAndWillRetry(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		sessionID:   "pi-diff",
		toolPartial: make(map[string]string),
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}

	lines := []string{
		`{"type":"agent_start"}`,
		`{"type":"tool_execution_start","toolCallId":"tc-1","toolName":"bash","args":{"command":"echo hi"}}`,
		`{"type":"tool_execution_update","toolCallId":"tc-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"part1"}]}}`,
		`{"type":"tool_execution_update","toolCallId":"tc-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"part1-part2"}]}}`,
		`{"type":"tool_execution_update","toolCallId":"tc-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"part1-part2"}]}}`,
		`{"type":"tool_execution_end","toolCallId":"tc-1","toolName":"bash","result":{"content":[{"type":"text","text":"part1-part2"}]},"isError":false}`,
		`{"type":"message_end","willRetry":true,"message":{"role":"assistant","stopReason":"error","errorMessage":"retrying 1/3"}}`,
		`{"type":"error","willRetry":true,"error":"transient network"}`,
		`{"type":"agent_end","willRetry":true}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"recovered"}}`,
		`{"type":"error","error":"fatal failure"}`,
	}
	for _, line := range lines {
		sess.handleRawLine([]byte(line))
	}

	var toolOut strings.Builder
	var notices, errorsCount, completions int
	var gotText string
	for _, ev := range events {
		switch ev.Kind {
		case adapters.EventToolUpdate:
			toolOut.WriteString(ev.Delta)
		case adapters.EventNotice:
			notices++
		case adapters.EventError:
			errorsCount++
		case adapters.EventTurnCompleted:
			completions++
		case adapters.EventTextDelta:
			gotText += ev.Delta
		}
	}
	if toolOut.String() != "part1-part2" {
		t.Fatalf("cumulative partialResult diff = %q, want %q", toolOut.String(), "part1-part2")
	}
	if notices != 2 || errorsCount != 1 || completions != 0 || gotText != "recovered" {
		t.Fatalf("willRetry handling mismatch: notices=%d errors=%d completions=%d text=%q", notices, errorsCount, completions, gotText)
	}
	sess.mu.Lock()
	active := sess.turnActive
	partialLen := len(sess.toolPartial)
	sess.mu.Unlock()
	if active || partialLen != 0 {
		t.Fatalf("fatal error must reset turnActive and toolPartial: active=%v partialLen=%d", active, partialLen)
	}
}

func TestPiFileAttachmentsReplaceToolOutputAndMessageEndError(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	gotPrompts := make(chan string, 2)

	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var cmd map[string]any
			if json.Unmarshal(line, &cmd) != nil {
				return true
			}
			id, _ := cmd["id"].(string)
			switch cmd["type"] {
			case "get_state":
				_ = srv.SendRaw(map[string]any{
					"type": "response", "id": id, "command": "get_state", "success": true,
					"data": map[string]any{"sessionId": "pi-reg", "isCompacting": false},
				})
			case "prompt":
				msg, _ := cmd["message"].(string)
				gotPrompts <- msg
				_ = srv.SendRaw(map[string]any{
					"type": "response", "id": id, "command": "prompt", "success": true,
				})
			}
			return true
		},
	})
	defer func() { _ = srv.Close() }()

	var evMu sync.Mutex
	var events []adapters.SessionEvent
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if err := sess.Send(ctx, adapters.PromptRequest{
		Text: "summarize this",
		Parts: []adapters.ContentPart{{
			Type:     "file",
			Text:     "[attachment: notes.txt] /tmp/notes.txt",
			MIMEType: "text/plain",
			FilePath: "/tmp/notes.txt",
		}},
	}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	msg1 := <-gotPrompts
	if !strings.Contains(msg1, "[attachment: notes.txt] /tmp/notes.txt") || !strings.Contains(msg1, "summarize this") {
		t.Fatalf("Pi Send dropped file attachment ref: %q", msg1)
	}

	sess.handleRawLine([]byte(`{"type":"tool_execution_start","toolCallId":"tc-r","toolName":"bash"}`))
	sess.handleRawLine([]byte(`{"type":"tool_execution_update","toolCallId":"tc-r","toolName":"bash",` +
		`"partialResult":{"content":[{"type":"text","text":"line1\nline2\n"}]}}`))
	sess.handleRawLine([]byte(`{"type":"tool_execution_update","toolCallId":"tc-r","toolName":"bash",` +
		`"partialResult":{"content":[{"type":"text","text":"line2\nline3\n"}]}}`))
	sess.handleRawLine([]byte(`{"type":"message_end","message":{"stopReason":"error","errorMessage":"quota exceeded"}}`))

	if err := sess.Send(ctx, adapters.PromptRequest{Text: "retry"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	<-gotPrompts

	evMu.Lock()
	defer evMu.Unlock()
	turnStarts := 0
	sawReplace := false
	for _, ev := range events {
		if ev.Kind == adapters.EventTurnStarted {
			turnStarts++
		}
		if ev.Kind == adapters.EventToolUpdate && ev.ItemID == "tc-r" && ev.ReplaceOutput && ev.Delta == "line2\nline3\n" {
			sawReplace = true
		}
	}
	if !sawReplace {
		t.Fatalf("expected ReplaceOutput=true for rolling-tail partialResult, events=%+v", events)
	}
	if turnStarts != 2 {
		t.Fatalf("expected 2 EventTurnStarted after message_end error reset, got %d (%+v)", turnStarts, events)
	}
}

func TestPiOpenMissingSessionFileWrapsErrSessionRestoreFailed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	missing := filepath.Join(dir, "does-not-exist.jsonl")

	adp := &Adapter{}
	_, err := adp.Open(ctx, adapters.SessionConfig{
		CWD:            dir,
		SessionID:      missing,
		PermissionMode: adapters.PermissionFullAccess,
		CLIVersion:     "1.6.0",
	})
	if err == nil {
		t.Fatal("expected error when saved Pi session file is missing")
	}
	if !errors.Is(err, adapters.ErrSessionRestoreFailed) {
		t.Fatalf("expected ErrSessionRestoreFailed wrapper, got %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected underlying os.ErrNotExist preserved, got %v", err)
	}
}

func TestPiProbeThinkingLevelMapAndInitialModelEffort(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pC2SR, pC2SW := io.Pipe()
	pS2CR, pS2CW := io.Pipe()
	var probeSrv *jsonlrpc.Peer
	probeSrv = jsonlrpc.NewPeer(pC2SR, pS2CW, pipeCloser{r: pC2SR, w: pS2CW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var cmd map[string]any
			_ = json.Unmarshal(line, &cmd)
			typ, _ := cmd["type"].(string)
			id, _ := cmd["id"].(string)
			switch typ {
			case "get_state":
				go func() {
					_ = probeSrv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_state", "success": true,
						"data": map[string]any{
							"thinkingLevel": "max",
							"model":         map[string]any{"provider": "kimi-coding", "id": "k3.2-flash"},
						},
					})
				}()
			case "get_available_models":
				go func() {
					_ = probeSrv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_available_models", "success": true,
						"data": map[string]any{
							"models": []map[string]any{
								{
									"id": "k3.2-flash", "name": "Kimi K3.2 Flash", "provider": "kimi-coding", "reasoning": true,
									"thinkingLevelMap": map[string]any{
										"off": nil, "minimal": nil, "low": "low", "medium": nil, "high": "high", "xhigh": nil, "max": "max",
									},
								},
								{
									"id": "kimi-k3", "name": "Kimi K3", "provider": "opencode-go", "reasoning": true,
									"thinkingLevelMap": map[string]any{
										"off": nil, "minimal": nil, "low": nil, "medium": nil, "high": nil, "xhigh": nil, "max": "max",
									},
								},
								{
									"id": "gemini-3.5-flash-lite", "name": "Gemini 3.5 Flash-Lite", "provider": "google-ai-ultra", "reasoning": true,
									"thinkingLevelMap": map[string]any{
										"off": nil, "minimal": "minimal", "low": "low", "medium": "medium", "high": "high", "xhigh": nil, "max": nullStr(),
									},
								},
								{"id": "custom-reasoner", "name": "Custom", "provider": "custom", "reasoning": true},
								{"id": "plain-chat", "name": "Plain", "provider": "custom", "reasoning": false},
							},
						},
					})
				}()
			}
			return true
		},
	})
	defer func() { _ = probeSrv.Close() }()

	res, err := ProbeWithStream(ctx, pS2CR, pC2SW)
	if err != nil {
		t.Fatalf("ProbeWithStream: %v", err)
	}
	if res.DefaultModel != "kimi-coding/k3.2-flash" || len(res.Models) != 5 {
		t.Fatalf("unexpected probe result: %+v", res)
	}
	if !slices.Equal(res.Models[0].Efforts, []string{"low", "high", "max"}) || res.Models[0].DefaultEffort != "max" {
		t.Fatalf("kimi k3.2-flash efforts=%v default=%q, want [low high max] / max", res.Models[0].Efforts, res.Models[0].DefaultEffort)
	}
	if !slices.Equal(res.Models[1].Efforts, []string{"max"}) {
		t.Fatalf("opencode-go/kimi-k3 efforts=%v, want [max]", res.Models[1].Efforts)
	}
	if !slices.Equal(res.Models[2].Efforts, []string{"minimal", "low", "medium", "high"}) {
		t.Fatalf("gemini-3.5-flash-lite efforts=%v, want [minimal low medium high]", res.Models[2].Efforts)
	}
	if !slices.Equal(res.Models[3].Efforts, []string{"off", "minimal", "low", "medium", "high"}) {
		t.Fatalf("default reasoning efforts=%v, want [off minimal low medium high]", res.Models[3].Efforts)
	}
	if len(res.Models[4].Efforts) != 0 {
		t.Fatalf("non-reasoning model efforts=%v, want empty", res.Models[4].Efforts)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var cmdsMu sync.Mutex
	var cmds []string
	var openSrv *jsonlrpc.Peer
	openSrv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var cmd map[string]any
			_ = json.Unmarshal(line, &cmd)
			typ, _ := cmd["type"].(string)
			id, _ := cmd["id"].(string)
			cmdsMu.Lock()
			switch typ {
			case "set_model":
				cmds = append(cmds, fmt.Sprintf("set_model:%v/%v", cmd["provider"], cmd["modelId"]))
			case "set_thinking_level":
				cmds = append(cmds, fmt.Sprintf("set_thinking_level:%v", cmd["level"]))
			}
			cmdsMu.Unlock()
			switch typ {
			case "get_state":
				go func() {
					_ = openSrv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_state", "success": true,
						"data": map[string]any{
							"sessionId":     "pi-s1",
							"thinkingLevel": "low",
							"model":         map[string]any{"provider": "anthropic", "id": "claude-sonnet"},
						},
					})
				}()
			case "set_model", "set_thinking_level":
				go func() {
					_ = openSrv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": typ, "success": true,
					})
				}()
			}
			return true
		},
	})
	defer func() { _ = openSrv.Close() }()

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		Model:          "kimi-coding/k3.2-flash",
		Effort:         "max",
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream with initial model+effort: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	cmdsMu.Lock()
	gotCmds := append([]string(nil), cmds...)
	cmdsMu.Unlock()
	wantCmds := []string{"set_model:kimi-coding/k3.2-flash", "set_thinking_level:max"}
	if !slices.Equal(gotCmds, wantCmds) {
		t.Fatalf("OpenWithStream commands = %v, want %v", gotCmds, wantCmds)
	}
}

func nullStr() any { return nil }

func TestPiApplyEnabledModelsOrderingGlobsAndThinkingSuffix(t *testing.T) {
	all := []catalog.ModelInfo{
		{ID: "google-ai-ultra/gemini-3.5-flash-lite", DisplayName: "Gemini 3.5 Flash-Lite", Efforts: []string{"minimal", "low", "medium", "high"}},
		{ID: "kimi-coding/k3", DisplayName: "Kimi K3", Efforts: []string{"low", "high", "max"}},
		{ID: "kimi-coding/k3.2-flash", DisplayName: "Kimi K3.2 Flash", Efforts: []string{"low", "high", "max"}},
		{ID: "openai/gpt-6.2-sol", DisplayName: "GPT-6.2 Sol", Efforts: []string{"low", "medium", "high", "xhigh"}},
		{ID: "opencode-go/deepseek-v4.1-flash", DisplayName: "DeepSeek V4.1 Flash", Efforts: []string{"low", "high", "max"}},
	}

	got := applyEnabledModels(all, []string{
		"openai/gpt-6.2-*",
		"kimi-coding/k3:max",
		"deepseek-v4.1-flash",
		"nonexistent/model",
	})
	if len(got) != len(all) {
		t.Fatalf("expected all %d models preserved, got %d", len(all), len(got))
	}
	wantOrder := []string{
		"openai/gpt-6.2-sol",
		"kimi-coding/k3",
		"opencode-go/deepseek-v4.1-flash",
		"google-ai-ultra/gemini-3.5-flash-lite",
		"kimi-coding/k3.2-flash",
	}
	for i, wantID := range wantOrder {
		if got[i].ID != wantID {
			t.Fatalf("index %d ID = %q, want %q (all=%+v)", i, got[i].ID, wantID, got)
		}
		wantPref := i < 3
		if got[i].Preferred != wantPref {
			t.Fatalf("index %d (%s) Preferred = %v, want %v", i, got[i].ID, got[i].Preferred, wantPref)
		}
	}
	if got[1].DefaultEffort != "max" {
		t.Fatalf("thinking suffix on enabledModels pattern did not set DefaultEffort=max: %+v", got[1])
	}

	unmatched := applyEnabledModels(all, []string{"no-such-provider/*"})
	for _, m := range unmatched {
		if m.Preferred {
			t.Fatalf("unmatched enabledModels must not mark Preferred: %+v", m)
		}
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"enabledModels":["kimi-coding/k3","openai/gpt-6.2-sol"]}`), 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	patterns := readPiEnabledModels(context.Background(), catalog.Scope{AccountKey: dir})
	if !slices.Equal(patterns, []string{"kimi-coding/k3", "openai/gpt-6.2-sol"}) {
		t.Fatalf("readPiEnabledModels(local) = %v", patterns)
	}
}

func TestPiSessionEnrichesUsageWithModelContextWindow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var cmd map[string]any
			_ = json.Unmarshal(line, &cmd)
			typ, _ := cmd["type"].(string)
			id, _ := cmd["id"].(string)
			switch typ {
			case "get_state":
				go func() {
					_ = srv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "get_state", "success": true,
						"data": map[string]any{
							"sessionId": "pi-ctx-1",
							"model":     map[string]any{"provider": "kimi-coding", "id": "k3.2-flash", "contextWindow": 1048576},
						},
					})
				}()
			case "set_model":
				go func() {
					_ = srv.SendRaw(map[string]any{
						"id": id, "type": "response", "command": "set_model", "success": true,
						"data": map[string]any{"provider": "openai", "id": "gpt-6.2-sol", "contextWindow": 400000},
					})
				}()
			}
			return true
		},
	})
	defer func() { _ = srv.Close() }()

	var gotMu sync.Mutex
	var gotUsages []*adapters.TokenUsage
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventUsage && ev.Usage != nil {
				gotMu.Lock()
				gotUsages = append(gotUsages, ev.Usage)
				gotMu.Unlock()
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	sess.handleRawLine([]byte(
		`{"type":"message_end","message":{"role":"assistant","stopReason":"stop",` +
			`"usage":{"input":12000,"output":500,"cacheRead":3000}}}`,
	))
	if err := sess.SetModel(ctx, "openai/gpt-6.2-sol", ""); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	sess.handleRawLine([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","usage":{"input":20000,"output":1000}}}`))

	gotMu.Lock()
	defer gotMu.Unlock()
	if len(gotUsages) != 2 {
		t.Fatalf("expected 2 usage events, got %d", len(gotUsages))
	}
	if gotUsages[0].TotalTokens != 15500 || gotUsages[0].ContextWindow != 1048576 {
		t.Fatalf("usage[0] = %+v, want total=15500 window=1048576", gotUsages[0])
	}
	if gotUsages[1].TotalTokens != 21000 || gotUsages[1].ContextWindow != 400000 {
		t.Fatalf("usage[1] = %+v, want total=21000 window=400000", gotUsages[1])
	}
	gotMu.Unlock()

	telPayload := `{"contextUsage":{"tokens":350000,"contextWindow":1048576},` +
		`"sessionUsage":{"input":120000,"output":18500,"cacheRead":980000,"cacheWrite":40000},` +
		`"cacheLastPct":89.2,"throughput":{"tokensPerSecond":61.8,"kind":"calibrated"}}`
	telLine, _ := json.Marshal(map[string]any{
		"type":       "extension_ui_request",
		"method":     "setStatus",
		"statusKey":  "metis:telemetry",
		"statusText": telPayload,
	})
	sess.handleRawLine(telLine)
	sess.handleRawLine(telLine)

	gotMu.Lock()
	if len(gotUsages) != 3 {
		t.Fatalf("expected 1 deduplicated metis:telemetry usage event (total 3), got %d", len(gotUsages))
	}
	tu := gotUsages[2]
	if tu.TotalTokens != 350000 || tu.ContextWindow != 1048576 ||
		tu.SessionInputTokens != 120000 || tu.SessionCacheReadTokens != 980000 ||
		tu.SessionOutputTokens != 18500 || !tu.HasCacheHitPct ||
		tu.CacheHitPct < 89.1 || tu.CacheHitPct > 89.3 ||
		tu.OutputTokensPerSec < 61.7 || tu.OutputTokensPerSec > 61.9 ||
		tu.OutputSpeedKind != "calibrated" {
		t.Fatalf("metis:telemetry usage = %+v", tu)
	}
	gotMu.Unlock()

	ctxLine, _ := json.Marshal(map[string]any{
		"type":       "extension_ui_request",
		"method":     "setStatus",
		"statusKey":  "neowarp:context",
		"statusText": `{"instructionsTokens":9240,"systemTokens":6800,"toolsTokens":2440,"toolCount":9}`,
	})
	sess.handleRawLine(ctxLine)
	sess.handleRawLine(ctxLine)
	sess.handleRawLine([]byte(
		`{"type":"message_end","message":{"role":"assistant","stopReason":"stop",` +
			`"usage":{"input":1000,"cacheRead":49000,"output":500}}}`,
	))

	gotMu.Lock()
	if len(gotUsages) != 5 {
		t.Fatalf("expected 1 deduplicated neowarp:context + 1 message_end usage (total 5), got %d", len(gotUsages))
	}
	if gotUsages[3].InstructionsTokens != 9240 || gotUsages[3].ContextWindow != 1048576 {
		t.Fatalf("neowarp:context usage = %+v, want instructions=9240 window=1048576", gotUsages[3])
	}
	if gotUsages[4].InstructionsTokens != 9240 || gotUsages[4].TotalTokens != 50500 {
		t.Fatalf("post-context message_end usage = %+v, want instructions=9240 total=50500", gotUsages[4])
	}
	if got := wspath.ToWSLGuestPath(`D:\dev\NeoWarp\.work\tmp\ext.mjs`, "Ubuntu-24.04-F"); got != "/mnt/d/dev/NeoWarp/.work/tmp/ext.mjs" {
		t.Fatalf("ToWSLGuestPath(WSL) = %q", got)
	}
	if got := wspath.ToWSLGuestPath(`D:\dev\NeoWarp\.work\tmp\ext.mjs`, ""); got != `D:\dev\NeoWarp\.work\tmp\ext.mjs` {
		t.Fatalf("ToWSLGuestPath(native) = %q", got)
	}
	extArgs, err := buildLaunchArgs(adapters.SessionConfig{CLIVersion: "1.10.0"}, "/mnt/d/p.md", "/mnt/d/ext.mjs", "", "")
	if err != nil || !strings.Contains(strings.Join(extArgs, " "), "-e /mnt/d/ext.mjs --append-system-prompt /mnt/d/p.md") {
		t.Fatalf("buildLaunchArgs with telemetry ext = (%v, %v)", extArgs, err)
	}
	gotMu.Unlock()

	curTime := time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)
	sess.nowFn = func() time.Time { return curTime }
	sess.handleRawLine([]byte(`{"type":"message_start","message":{"role":"assistant"}}`))
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"` + strings.Repeat("a", 40) + `"}}`))
	curTime = curTime.Add(500 * time.Millisecond)
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"` + strings.Repeat("b", 200) + `"}}`))
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_end"}}`))
	curTime = curTime.Add(1500 * time.Millisecond)
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_start"}}`))
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","delta":"` + strings.Repeat("c", 40) + `"}}`))
	curTime = curTime.Add(500 * time.Millisecond)
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","delta":"` + strings.Repeat("d", 200) + `"}}`))
	sess.handleRawLine([]byte(
		`{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","usage":{"input":1000,"output":100}}}`,
	))
	curTime = curTime.Add(10 * time.Second)
	sess.handleRawLine([]byte(`{"type":"message_start","message":{"role":"assistant"}}`))
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"` + strings.Repeat("e", 40) + `"}}`))
	curTime = curTime.Add(500 * time.Millisecond)
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"` + strings.Repeat("f", 200) + `"}}`))
	curTime = curTime.Add(500 * time.Millisecond)
	sess.handleRawLine([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"` + strings.Repeat("g", 200) + `"}}`))
	sess.handleRawLine([]byte(
		`{"type":"message_end","message":{"role":"assistant","stopReason":"stop","usage":{"input":1200,"output":100}}}`,
	))

	gotMu.Lock()
	if len(gotUsages) != 7 {
		t.Fatalf("expected 7 usage events after 2 timed messages, got %d", len(gotUsages))
	}
	step1 := gotUsages[5]
	step2 := gotUsages[6]
	if step1.OutputSpeedKind != "calibrated" || step1.OutputTokensPerSec < 80 || step1.OutputTokensPerSec > 90 {
		t.Fatalf("step 1 (thinking+toolcall with 1.5s break) speed = (%.2f, %q), want ~83 tok/s", step1.OutputTokensPerSec, step1.OutputSpeedKind)
	}
	if step2.OutputSpeedKind != "calibrated" || step2.OutputTokensPerSec < 85 || step2.OutputTokensPerSec > 95 {
		t.Fatalf("step 2 must reset prior step duration, got (%.2f, %q), want ~91 tok/s", step2.OutputTokensPerSec, step2.OutputSpeedKind)
	}
}

func TestPiSlashCommandsHandledTurnDecorationsDialogsCustomAndCompact(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var (
		mu             sync.Mutex
		events         []adapters.SessionEvent
		inboundReqs    []adapters.InboundRequest
		uiResponses    []map[string]any
		compactInst    string
		dialogReplySig = make(chan struct{}, 4)
	)

	go func() {
		defer func() { _ = s2cW.Close() }()
		dec := json.NewDecoder(c2sR)
		enc := json.NewEncoder(s2cW)
		for {
			var req map[string]any
			if err := dec.Decode(&req); err != nil {
				return
			}
			typ, _ := req["type"].(string)
			id, _ := req["id"].(string)
			switch typ {
			case "get_state":
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "get_state", "success": true,
					"data": map[string]any{"sessionId": "pi-slash", "isCompacting": false},
				})
			case "get_commands":
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "get_commands", "success": true,
					"data": map[string]any{"commands": []map[string]any{
						{"name": "context", "description": "Inspect context", "source": "extension"},
						{"name": "skill:code-review", "description": "Review code", "source": "skill"},
						{"name": "fix-bug", "description": "Bug template", "source": "prompt"},
					}},
				})
			case "prompt":
				_ = enc.Encode(map[string]any{
					"type": "extension_ui_request", "id": "dec-1",
					"method": "setStatus", "statusKey": "k", "statusText": "v",
				})
				_ = enc.Encode(map[string]any{
					"type": "extension_ui_request", "id": "dec-2",
					"method": "notify", "message": "Context 18% used", "notifyType": "info",
				})
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "prompt", "success": true,
					"data": map[string]any{"disposition": "handled"},
				})
			case "compact":
				mu.Lock()
				compactInst, _ = req["customInstructions"].(string)
				mu.Unlock()
				_ = enc.Encode(map[string]any{
					"type": "compaction_end",
					"result": map[string]any{
						"tokensBefore": 120000, "estimatedTokensAfter": 34000,
					},
				})
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "compact", "success": true,
				})
			case "extension_ui_response":
				mu.Lock()
				uiResponses = append(uiResponses, req)
				mu.Unlock()
				select {
				case dialogReplySig <- struct{}{}:
				default:
				}
			}
		}
	}()

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		OnEvent: func(ev adapters.SessionEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			mu.Lock()
			inboundReqs = append(inboundReqs, req)
			mu.Unlock()
			switch req.Method {
			case "input":
				return adapters.InboundDecision{Allow: true, FormResponse: map[string]any{"q0": ""}}, nil
			case "select":
				return adapters.InboundDecision{Allow: true, OptionID: "Beta"}, nil
			default:
				return adapters.InboundDecision{Allow: true}, nil
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	cmds, err := sess.ListCommands(ctx)
	if err != nil || len(cmds) != 3 {
		t.Fatalf("ListCommands = %+v, err=%v", cmds, err)
	}
	if cmds[0].Name != "context" || cmds[0].Source != "extension" || cmds[1].Name != "skill:code-review" || cmds[2].Source != "prompt" {
		t.Fatalf("unexpected ListCommands entries: %+v", cmds)
	}

	if err := sess.Send(ctx, adapters.PromptRequest{Text: "/context"}); err != nil {
		t.Fatalf("Send /context: %v", err)
	}
	if err := sess.Compact(ctx, "keep test output"); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	sess.handleRawLine([]byte(`{"type":"message_end","message":{"role":"custom","display":true,"content":"Subagent finished"}}`))
	sess.handleRawLine([]byte(`{"type":"extension_ui_request","id":"dlg-in","method":"input","title":"Filter"}`))
	sess.handleRawLine([]byte(`{"type":"extension_ui_request","id":"dlg-sel","method":"select","title":"Pick","options":["Alpha","Beta"]}`))
	for i := 0; i < 2; i++ {
		select {
		case <-dialogReplySig:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for extension_ui_response")
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if compactInst != "keep test output" {
		t.Fatalf("compact customInstructions = %q, want %q", compactInst, "keep test output")
	}
	if len(inboundReqs) != 2 {
		t.Fatalf("decorations must not invoke OnInboundRequest; got %d inbound reqs: %+v", len(inboundReqs), inboundReqs)
	}
	for _, req := range inboundReqs {
		if !req.RequiresUserInteraction {
			t.Fatalf("Pi dialog %q must set RequiresUserInteraction=true", req.Method)
		}
	}
	if len(uiResponses) != 2 {
		t.Fatalf("expected exactly 2 extension_ui_response frames (no replies for decorations), got %+v", uiResponses)
	}
	gotVals := map[string]any{}
	for _, r := range uiResponses {
		id, _ := r["id"].(string)
		gotVals[id] = r["value"]
	}
	if v, ok := gotVals["dlg-in"]; !ok || v != "" {
		t.Fatalf("input empty-string response = %#v (ok=%v), want empty string", v, ok)
	}
	if gotVals["dlg-sel"] != "Beta" {
		t.Fatalf("select response = %#v, want Beta", gotVals["dlg-sel"])
	}
	var sawNotify, sawTurnDone, sawTurnStart, sawCustom, sawCompaction bool
	for _, ev := range events {
		switch ev.Kind {
		case adapters.EventTurnStarted:
			sawTurnStart = true
		case adapters.EventTurnCompleted:
			sawTurnDone = true
		case adapters.EventNotice:
			if ev.Detail == "Context 18% used" && ev.Transient && ev.NoticeLevel == "info" {
				sawNotify = true
			}
			if ev.Detail == "Subagent finished" {
				sawCustom = true
			}
		case adapters.EventCompaction:
			if strings.Contains(ev.Detail, "120.0k") && strings.Contains(ev.Detail, "34.0k") {
				sawCompaction = true
			}
		}
	}
	if sawTurnStart || !sawTurnDone || !sawNotify || !sawCustom || !sawCompaction {
		t.Fatalf("events mismatch: start=%v done=%v notify=%v custom=%v compaction=%v events=%+v",
			sawTurnStart, sawTurnDone, sawNotify, sawCustom, sawCompaction, events)
	}
}

func TestPiToolDiffCountsExtractionOnStartUpdateAndEnd(t *testing.T) {
	fp, _, add, rem := extractPiToolInputDiff("edit", json.RawMessage(
		`{"path":"/repo/a.go","edits":[{"oldText":"a\nb\nc","newText":"a\nb2\nb3\nc"}]}`,
	))
	if fp != "/repo/a.go" || add != 2 || rem != 1 {
		t.Fatalf("edit input diff = (%q, +%d -%d), want (/repo/a.go, +2 -1)", fp, add, rem)
	}
	fp2, _, add2, rem2 := extractPiToolInputDiff("write", json.RawMessage(
		`{"path":"/repo/b.md","content":"line1\nline2\nline3\n"}`,
	))
	if fp2 != "/repo/b.md" || add2 != 3 || rem2 != 0 {
		t.Fatalf("write input diff = (%q, +%d -%d), want (/repo/b.md, +3 -0)", fp2, add2, rem2)
	}
	_, add3, rem3 := extractPiToolOutputDiff(json.RawMessage(
		`{"content":[{"type":"text","text":"ok"}],"details":{"metisWriteDiff":{"kind":"update","added":5,"removed":2}}}`,
	))
	if add3 != 5 || rem3 != 2 {
		t.Fatalf("metisWriteDiff output = (+%d -%d), want (+5 -2)", add3, rem3)
	}
	patch, add4, rem4 := extractPiToolOutputDiff(json.RawMessage(
		`{"details":{"diff":"--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n keep\n-old\n+new1\n+new2\n"}}`,
	))
	if patch == "" || add4 != 2 || rem4 != 1 {
		t.Fatalf("details.diff output = (patch=%v, +%d -%d), want (+2 -1)", patch != "", add4, rem4)
	}
}

func TestPiSubagentTailerEmitsThinkingToolsAndText(t *testing.T) {
	dir := t.TempDir()
	jsonlPath := filepath.Join(dir, "sub.jsonl")
	lines := strings.Join([]string{
		`{"type":"session","version":3,"id":"sub-sess-1"}`,
		`{"type":"message","id":"m1","message":{"role":"assistant","content":[` +
			`{"type":"thinking","thinking":"Inspecting codebase"},` +
			`{"type":"toolCall","id":"tc-sub-1","name":"read","arguments":{"path":"/repo/main.go"}}` +
			`]}}`,
		`{"type":"message","id":"m2","message":{"role":"toolResult","toolCallId":"tc-sub-1","toolName":"read",` +
			`"content":[{"type":"text","text":"package main"}]}}`,
		`{"type":"message","id":"m3","message":{"role":"assistant","content":[{"type":"text","text":"Audit complete."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(jsonlPath, []byte(lines), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var mu sync.Mutex
	var events []adapters.SessionEvent
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tailer := newPiSubagentTailer(ctx, adapters.SessionConfig{}, func() string { return "parent-1" }, func(ev adapters.SessionEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	tailer.pollEvery = 20 * time.Millisecond
	defer tailer.stopAll()

	innerText, _ := json.Marshal(map[string]any{"agent_id": "pi_sub_1", "session_file": jsonlPath})
	rawOut, _ := json.Marshal(map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(innerText)}},
	})
	tailer.observeTool("subagents_spawn_agent", nil, rawOut)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	var sawThink, sawToolStart, sawToolEnd, sawText bool
	for _, ev := range events {
		if ev.ProducerAgentID != "pi_sub_1" {
			t.Fatalf("unexpected ProducerAgentID %q", ev.ProducerAgentID)
		}
		switch ev.Kind {
		case adapters.EventThinkingDelta:
			if strings.Contains(ev.Delta, "Inspecting codebase") {
				sawThink = true
			}
		case adapters.EventToolStart:
			if ev.ItemID == "tc-sub-1" && ev.ToolName == "read" && ev.FilePath == "/repo/main.go" {
				sawToolStart = true
			}
		case adapters.EventToolEnd:
			if ev.ItemID == "tc-sub-1" && ev.ToolName == "read" {
				sawToolEnd = true
			}
		case adapters.EventTextDelta:
			if strings.Contains(ev.Delta, "Audit complete.") {
				sawText = true
			}
		}
	}
	if !sawThink || !sawToolStart || !sawToolEnd || !sawText {
		t.Fatalf("missing subagent events: think=%v start=%v end=%v text=%v events=%+v",
			sawThink, sawToolStart, sawToolEnd, sawText, events)
	}
}

func TestPiCompactionLifecycleAndSessionStatsHydration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	go func() {
		sc := bufio.NewScanner(c2sR)
		enc := json.NewEncoder(s2cW)
		for sc.Scan() {
			var req map[string]any
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			id, _ := req["id"].(string)
			switch req["type"] {
			case "get_state":
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "get_state", "success": true,
					"data": map[string]any{
						"sessionId":    "pi-stats",
						"messageCount": 12,
						"model":        map[string]any{"id": "kimi-k3.2", "contextWindow": 1048576},
					},
				})
			case "get_session_stats":
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "get_session_stats", "success": true,
					"data": map[string]any{
						"tokens": map[string]any{
							"input": 1207754, "output": 221964, "cacheRead": 24197089, "cacheWrite": 0,
						},
						"contextUsage": map[string]any{
							"tokens": nil, "contextWindow": 1048576, "percent": nil,
						},
					},
				})
			}
		}
	}()

	var mu sync.Mutex
	var events []adapters.SessionEvent
	usageCh := make(chan struct{}, 4)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		OnEvent: func(ev adapters.SessionEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			if ev.Kind == adapters.EventUsage {
				select {
				case usageCh <- struct{}{}:
				default:
				}
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	select {
	case <-usageCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial get_session_stats usage event")
	}

	sess.handleRawLine([]byte(`{"type":"compaction_start","reason":"manual"}`))
	sess.handleRawLine([]byte(
		`{"type":"compaction_end","result":{"tokensBefore":350130,"estimatedTokensAfter":28400,` +
			`"usage":{"input":186488,"output":9599}}}`,
	))
	select {
	case <-usageCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-compaction get_session_stats usage event")
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	var sawStart, sawCompact, sawStatsReset, sawStatsPostCompact bool
	for _, ev := range events {
		switch ev.Kind {
		case adapters.EventCompactionStart:
			sawStart = true
		case adapters.EventCompaction:
			if ev.Usage != nil && ev.Usage.ResetContext && ev.Usage.TotalTokens == 28400 &&
				ev.Usage.InputTokens == 186488 && ev.Usage.OutputTokens == 9599 {
				sawCompact = true
			}
		case adapters.EventUsage:
			if ev.Usage != nil && ev.Usage.SessionInputTokens == 1207754 &&
				ev.Usage.SessionCacheReadTokens == 24197089 && ev.Usage.SessionOutputTokens == 221964 {
				if ev.Usage.ResetContext && ev.Usage.TotalTokens == 0 {
					sawStatsReset = true
				}
				if ev.Usage.ResetContext && ev.Usage.TotalTokens == 28400 {
					sawStatsPostCompact = true
				}
			}
		}
	}
	if !sawStart || !sawCompact || !sawStatsReset || !sawStatsPostCompact {
		t.Fatalf("missing events: start=%v compact=%v statsReset=%v statsPostCompact=%v events=%+v",
			sawStart, sawCompact, sawStatsReset, sawStatsPostCompact, events)
	}
}

func TestPiSubagentTailerWaitsForDelayedFileAndStopsOnIdleOrCancel(t *testing.T) {
	dir := t.TempDir()
	delayedPath := filepath.Join(dir, "delayed-subagent.jsonl")

	evCh := make(chan adapters.SessionEvent, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tailer := newPiSubagentTailer(ctx, adapters.SessionConfig{}, func() string { return "parent-delay" }, func(ev adapters.SessionEvent) {
		select {
		case evCh <- ev:
		default:
		}
	})
	tailer.pollEvery = 15 * time.Millisecond
	tailer.missingTicks = 20
	defer tailer.stopAll()

	innerText, _ := json.Marshal(map[string]any{"agent_id": "pi_sub_delayed", "session_file": delayedPath})
	rawOut, _ := json.Marshal(map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(innerText)}},
	})
	tailer.observeTool("subagents_spawn_agent", nil, rawOut)

	time.Sleep(60 * time.Millisecond)
	line := `{"type":"message","id":"m1","message":{"role":"assistant","content":[{"type":"text","text":"Delayed ready."}]}}` + "\n"
	if err := os.WriteFile(delayedPath, []byte(line), 0o600); err != nil {
		t.Fatalf("WriteFile delayed jsonl: %v", err)
	}

	select {
	case ev := <-evCh:
		if ev.Kind != adapters.EventTextDelta || ev.ProducerAgentID != "pi_sub_delayed" || ev.Delta != "Delayed ready." {
			t.Fatalf("unexpected delayed subagent event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for delayed Pi subagent jsonl event")
	}

	idleDone := make(chan struct{})
	go func() {
		defer close(idleDone)
		idleTailer := newPiSubagentTailer(context.Background(), adapters.SessionConfig{}, nil, func(adapters.SessionEvent) {})
		idleTailer.pollEvery = 5 * time.Millisecond
		idleTailer.missingTicks = 4
		idleTailer.runTail(context.Background(), "pi_missing", filepath.Join(dir, "never-created.jsonl"))
	}()
	select {
	case <-idleDone:
	case <-time.After(2 * time.Second):
		t.Fatal("expected runTail to stop cleanly after missing-file idle timeout")
	}

	cancelCtx, cancelWait := context.WithCancel(context.Background())
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		cTailer := newPiSubagentTailer(cancelCtx, adapters.SessionConfig{}, nil, func(adapters.SessionEvent) {})
		cTailer.pollEvery = 50 * time.Millisecond
		cTailer.missingTicks = 100
		cTailer.runTail(cancelCtx, "pi_cancel", filepath.Join(dir, "still-missing.jsonl"))
	}()
	time.Sleep(20 * time.Millisecond)
	cancelWait()
	select {
	case <-cancelDone:
	case <-time.After(2 * time.Second):
		t.Fatal("expected runTail to stop cleanly on context cancel")
	}
}

func TestPiResumeStatsPreservesCacheStaleGuardAgentEndDedupAndAbortedCompaction(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		sessionID:     "pi-audit",
		contextWindow: 200000,
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}

	tok := int64(42000)
	var stats piSessionStats
	stats.Tokens.Input = 1000
	stats.Tokens.CacheRead = 40000
	stats.Tokens.Output = 1000
	stats.ContextUsage = &struct {
		Tokens        *int64 `json:"tokens"`
		ContextWindow int64  `json:"contextWindow"`
	}{Tokens: &tok, ContextWindow: 200000}
	resumed := sess.buildStatsUsage(stats, true)
	if resumed == nil || !resumed.AuthoritativeContext || resumed.ResetContext || resumed.TotalTokens != 42000 {
		t.Fatalf("normal resume stats must set AuthoritativeContext without ResetContext: %+v", resumed)
	}

	sess.handleRawLine([]byte(`{"type":"turn_start"}`))
	sess.handleRawLine([]byte(
		`{"type":"message_end","message":{"id":"m1","role":"assistant","stopReason":"stop",` +
			`"usage":{"input":500,"cacheRead":9000,"output":200,"totalTokens":9700}}}`,
	))
	sess.handleRawLine([]byte(
		`{"type":"agent_end","usage":{"input":500,"cacheRead":9000,"output":200,"totalTokens":9700}}`,
	))

	usageCount := 0
	for _, ev := range events {
		if ev.Kind == adapters.EventUsage {
			usageCount++
		}
	}
	if usageCount != 1 {
		t.Fatalf("agent_end must not double-emit usage after message_end, got %d usage events (%+v)", usageCount, events)
	}

	events = nil
	sess.handleRawLine([]byte(`{"type":"compaction_end","aborted":true}`))
	sess.handleRawLine([]byte(`{"type":"compaction_end","errorMessage":"context too short"}`))
	if len(events) != 2 ||
		events[0].Kind != adapters.EventCompaction || !events[0].IsError || events[0].StopReason != "aborted" ||
		events[1].Kind != adapters.EventCompaction || !events[1].IsError || events[1].Detail != "context too short" {
		t.Fatalf("aborted/failed compaction_end must emit error EventCompaction: %+v", events)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()
	gotMsgCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(c2sR)
		enc := json.NewEncoder(s2cW)
		for sc.Scan() {
			var req map[string]any
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			switch req["type"] {
			case "get_state":
				_ = enc.Encode(map[string]any{
					"id": req["id"], "type": "response", "command": "get_state", "success": true,
					"data": map[string]any{"sessionId": "pi-slash-att", "isCompacting": false},
				})
			case "prompt":
				msg, _ := req["message"].(string)
				gotMsgCh <- msg
				_ = enc.Encode(map[string]any{
					"id": req["id"], "type": "response", "command": "prompt", "success": true,
					"data": map[string]any{"disposition": "handled"},
				})
			}
		}
	}()
	piSess := &Session{pending: jsonlrpc.NewPendingTable[piResponse]()}
	piSess.peer = jsonlrpc.NewPeerPaused(s2cR, c2sW, jsonlrpc.StreamCloser(s2cR, c2sW), jsonlrpc.Config{
		OnRawLine: piSess.handleRawLine,
		OnClose:   piSess.onPeerClose,
	})
	piSess.peer.Start()
	defer func() { _ = piSess.Close(context.Background()) }()
	if err := piSess.Send(context.Background(), adapters.PromptRequest{
		Text:  "/skill:code-review check",
		Parts: []adapters.ContentPart{{Type: "text", Text: "[attachment: app.log] /tmp/app.log"}},
	}); err != nil {
		t.Fatalf("pi Send slash+attachment: %v", err)
	}
	gotMsg := <-gotMsgCh
	if !strings.HasPrefix(gotMsg, "/skill:code-review check\n\n[attachment: app.log]") {
		t.Fatalf("pi slash command must stay at message start ahead of attachment text, got %q", gotMsg)
	}
}

func TestPiTitleDiscoverySetTitleAndOfflineJSONL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	var nameMu sync.Mutex
	curName := "Pi Initial Title"
	var renamedTo string
	go func() {
		sc := bufio.NewScanner(c2sR)
		enc := json.NewEncoder(s2cW)
		for sc.Scan() {
			var req map[string]any
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			id, _ := req["id"].(string)
			switch req["type"] {
			case "get_state":
				nameMu.Lock()
				name := curName
				nameMu.Unlock()
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "get_state", "success": true,
					"data": map[string]any{
						"sessionId":   "pi-title-1",
						"sessionFile": "/tmp/pi-title-1.jsonl",
						"sessionName": name,
					},
				})
			case "set_session_name":
				n, _ := req["name"].(string)
				nameMu.Lock()
				curName = n
				renamedTo = n
				nameMu.Unlock()
				_ = enc.Encode(map[string]any{
					"id": id, "type": "response", "command": "set_session_name", "success": true,
				})
			}
		}
	}()

	titleCh := make(chan string, 4)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTitle {
				titleCh <- ev.Detail
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if got := <-titleCh; got != "Pi Initial Title" {
		t.Fatalf("initial get_state sessionName = %q, want Pi Initial Title", got)
	}

	nameMu.Lock()
	curName = "Pi Post-Turn Title"
	nameMu.Unlock()
	sess.handleRawLine([]byte(`{"type":"agent_end"}`))
	select {
	case got := <-titleCh:
		if got != "Pi Post-Turn Title" {
			t.Fatalf("post agent_end sessionName = %q, want Pi Post-Turn Title", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-agent_end EventTitle")
	}

	if err := sess.SetTitle(ctx, "User Renamed Pi"); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}
	nameMu.Lock()
	gotRename := renamedTo
	nameMu.Unlock()
	if gotRename != "User Renamed Pi" {
		t.Fatalf("set_session_name got %q, want User Renamed Pi", gotRename)
	}

	offlineFile := filepath.Join(t.TempDir(), "dormant.jsonl")
	seed := "{\"type\":\"session\",\"version\":3,\"id\":\"root-0\"}\n" +
		"{\"type\":\"message\",\"id\":\"leaf-9\",\"parentId\":null}\n"
	if err := os.WriteFile(offlineFile, []byte(seed), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := AppendSessionNameToFile(offlineFile, "Offline Pi Title"); err != nil {
		t.Fatalf("AppendSessionNameToFile: %v", err)
	}
	raw, err := os.ReadFile(offlineFile)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSONL lines, got %d: %s", len(lines), string(raw))
	}
	var infoRec struct {
		Type     string `json:"type"`
		ID       string `json:"id"`
		ParentID string `json:"parentId"`
		Name     string `json:"name"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &infoRec); err != nil {
		t.Fatalf("unmarshal session_info: %v", err)
	}
	if infoRec.Type != "session_info" || infoRec.ParentID != "leaf-9" || infoRec.Name != "Offline Pi Title" || infoRec.ID == "" {
		t.Fatalf("unexpected session_info record: %+v", infoRec)
	}
}
