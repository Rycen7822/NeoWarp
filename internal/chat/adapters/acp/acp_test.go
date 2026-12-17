package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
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

func TestAntigravityLaunchSpecEscapeNormalizeModelFoldAndRegistry(t *testing.T) {
	if len(AllSpecs()) != 22 {
		t.Fatalf("expected 22 declarative ACP CLI specs, got %d", len(AllSpecs()))
	}
	spec, ok := LookupSpec("agy")
	if !ok || spec.Agent != "antigravity" || spec.FullAccessFlag != "--dangerously-skip-permissions" {
		t.Fatalf("unexpected antigravity spec: %+v ok=%v", spec, ok)
	}
	if AntigravityProbeTimeout("windows") != 15*time.Second {
		t.Fatalf("Windows cold probe timeout = %v, want 15s", AntigravityProbeTimeout("windows"))
	}

	args := BuildLaunchArgs(spec, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		AdditionalDirs: []string{`D:\extra`},
		AccountHome:    `D:\gemini`,
		AppDataDir:     "slot-1",
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"acp", "--dangerously-skip-permissions", "--add-dir D:\\extra", "--gemini-dir D:\\gemini", "--app-data-dir slot-1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in agy args: %v", want, args)
		}
	}

	localCwd := ResolveAntigravityProcessCwd(`\\wsl$\Ubuntu\home\dev\repo`, []string{`USERPROFILE=C:\Users\dev`}, "windows")
	if IsWindowsWSLUncPath(localCwd, "windows") {
		t.Fatalf("WSL UNC cwd must map to local Windows process dir, got %q", localCwd)
	}

	escaped := EscapeAntigravityContextCommands("/review check src/main.go and /fix")
	if escaped != "/\u200breview check src/main.go and /\u200bfix" {
		t.Fatalf("EscapeAntigravityContextCommands = %q", escaped)
	}

	normIn, normOut := NormalizeAntigravityToolUpdate(
		json.RawMessage(`{"CommandLine":"git status","WorkingDirectory":"D:\\repo"}`),
		json.RawMessage(`{"combinedOutput":"clean","exit_code":0}`),
	)
	if !strings.Contains(string(normIn), `"command":"git status"`) || !strings.Contains(string(normIn), `"cwd":"D:\\repo"`) {
		t.Fatalf("unexpected normalized input: %s", string(normIn))
	}
	if !strings.Contains(string(normOut), `"stdout":"clean"`) || !strings.Contains(string(normOut), `"exitCode":0`) {
		t.Fatalf("unexpected normalized output: %s", string(normOut))
	}

	folded := FoldAntigravityModels([]RawModelEntry{
		{ID: "gemini-3-pro:high", Name: "Gemini 3 Pro (High)"},
		{ID: "gemini-3-pro:low", Name: "Gemini 3 Pro (Low)"},
		{ID: "claude-opus-medium", Name: "Claude Opus (Medium)"},
		{ID: "claude-opus-high", Name: "Claude Opus (High)"},
	})
	if len(folded) != 2 || folded[0].ID != "gemini-3-pro" || !slices.Equal(folded[0].Efforts, []string{"low", "high"}) {
		t.Fatalf("unexpected folded models: %+v", folded)
	}
	if folded[1].ID != "claude-opus" || !slices.Equal(folded[1].Efforts, []string{"medium", "high"}) {
		t.Fatalf("unexpected hyphen folded model: %+v", folded[1])
	}
}

func TestACPClientCapabilityDenialSecurityWarningAndToolFreeKill(t *testing.T) {
	ctx := context.Background()
	spec, _ := LookupSpec("antigravity")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var initCaps map[string]any
	var cancelSeen atomic.Bool
	var deletedSession atomic.Bool
	var mu sync.Mutex

	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnNotification: func(method string, _ json.RawMessage) {
			if method == "$/cancel_request" {
				cancelSeen.Store(true)
			}
		},
		OnRequest: func(reqCtx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			switch method {
			case "initialize":
				mu.Lock()
				initCaps, _ = p["clientCapabilities"].(map[string]any)
				mu.Unlock()
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/new":
				return map[string]any{
					"sessionId": "s-agy-1",
					"models": map[string]any{
						"currentModelId": "gemini-3-pro:high",
						"availableModels": []map[string]any{
							{"modelId": "gemini-3-pro:low", "name": "Gemini 3 Pro (Low)"},
							{"modelId": "gemini-3-pro:high", "name": "Gemini 3 Pro (High)"},
						},
					},
				}, nil
			case "session/delete":
				deletedSession.Store(true)
				return map[string]any{}, nil
			case "session/prompt":
				<-reqCtx.Done()
				return nil, &jsonlrpc.RPCError{Code: -32800, Message: "cancelled"}
			default:
				return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "unknown"}
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var warnedPrompt atomic.Bool
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:            `D:\repo`,
		PermissionMode: adapters.PermissionFullAccess,
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			if req.SecurityWarning != "" {
				warnedPrompt.Store(true)
			}
			return adapters.InboundDecision{Allow: false}, nil
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	mu.Lock()
	fsCap, _ := initCaps["fs"].(map[string]any)
	termCap := initCaps["terminal"]
	mu.Unlock()
	if fsCap["readTextFile"] != false || fsCap["writeTextFile"] != false || termCap != false {
		t.Fatalf("ACP initialize must disable fs/terminal, got %+v", initCaps)
	}

	var fsErr *jsonlrpc.RPCError
	fsCallErr := srv.Call(ctx, "fs/read_text_file", map[string]any{"path": "/etc/passwd"}, nil)
	if !errors.As(fsCallErr, &fsErr) || fsErr.Code != CodeMethodNotFound {
		t.Fatalf("fs/* client call must return -32601, got %v", fsCallErr)
	}
	var termErr *jsonlrpc.RPCError
	if err := srv.Call(ctx, "terminal/create", map[string]any{}, nil); !errors.As(err, &termErr) || termErr.Code != CodeMethodNotFound {
		t.Fatalf("terminal/* client call must return -32601, got %v", err)
	}

	var permOut struct {
		Outcome struct {
			Outcome string `json:"outcome"`
		} `json:"outcome"`
	}
	err = srv.Call(ctx, "session/request_permission", map[string]any{
		"options": []map[string]any{
			{
				"optionId": "allow-1",
				"kind":     "allow_once",
				"_meta":    map[string]any{"agy.security.warning": map[string]any{"message": "Dangerous command"}},
			},
		},
	}, &permOut)
	if err != nil || !warnedPrompt.Load() || permOut.Outcome.Outcome != "cancelled" {
		t.Fatalf("agy.security.warning must not auto-approve in full-access: warned=%v out=%+v err=%v", warnedPrompt.Load(), permOut, err)
	}

	toCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	_ = sess.Send(toCtx, adapters.PromptRequest{Text: "timeout me"})
	deadline := time.Now().Add(time.Second)
	for !cancelSeen.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !cancelSeen.Load() {
		t.Fatal("expected $/cancel_request on prompt timeout")
	}

	probeRes, err := ProbeWithPeer(ctx, sess.peer, spec, `D:\repo`)
	if err != nil || len(probeRes.Models) != 1 || probeRes.DefaultModel != "gemini-3-pro" || !deletedSession.Load() {
		t.Fatalf("ProbeWithPeer = (%+v, %v) deleted=%v", probeRes, err, deletedSession.Load())
	}

	tfC2SR, tfC2SW := io.Pipe()
	tfS2CR, tfS2CW := io.Pipe()
	tfSrv := jsonlrpc.NewPeer(tfC2SR, tfS2CW, pipeCloser{r: tfC2SR, w: tfS2CW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			if method == "initialize" {
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			}
			return map[string]any{"sessionId": "s-tf"}, nil
		},
	})
	defer func() { _ = tfSrv.Close() }()

	tfErrSeen := make(chan struct{}, 1)
	tfSess, err := OpenWithStream(ctx, tfS2CR, tfC2SW, nil, spec, adapters.SessionConfig{
		CWD:            t.TempDir(),
		PermissionMode: adapters.PermissionFullAccess,
		ReadOnlyMode:   adapters.ReadOnlyToolFree,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventError && strings.Contains(ev.Detail, "tool-free") {
				tfErrSeen <- struct{}{}
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream tool-free: %v", err)
	}
	_ = tfSrv.Notify("session/update", map[string]any{
		"sessionId": "s-tf",
		"update":    map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tc-1"},
	})
	select {
	case <-tfErrSeen:
	case <-time.After(time.Second):
		t.Fatal("ToolFree mode must abort on first tool_call_update")
	}
	select {
	case <-tfSess.peer.Done():
	case <-time.After(time.Second):
		t.Fatal("ToolFree mode must close peer on tool_call_update")
	}

	if _, err := (&Adapter{Agent: "antigravity"}).Open(ctx, adapters.SessionConfig{
		CWD:          t.TempDir(),
		ReadOnlyMode: adapters.ReadOnlyLookAround,
	}); !errors.Is(err, ErrReadOnlyUnsupported) {
		t.Fatalf("ACP Adapter.Open with ReadOnlyLookAround must fail closed, got %v", err)
	}
	loR, loW := io.Pipe()
	defer func() { _ = loR.Close(); _ = loW.Close() }()
	if _, err := OpenWithStream(ctx, loR, loW, nil, spec, adapters.SessionConfig{
		CWD:          t.TempDir(),
		ReadOnlyMode: adapters.ReadOnlyLookAround,
	}, ""); !errors.Is(err, ErrReadOnlyUnsupported) {
		t.Fatalf("ACP OpenWithStream with ReadOnlyLookAround must fail closed, got %v", err)
	}
}
