package pi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/jsonlrpc"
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
	case <-time.After(time.Second):
		t.Fatal("expected turn_end event")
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
