package codex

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

func TestCodexPermissionPolicyFilterArgsAndWindowsAutoReopen(t *testing.T) {
	full := PermissionPolicy(adapters.PermissionFullAccess)
	rawFull, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full policy: %v", err)
	}
	if full.ApprovalPolicy != "never" || full.Sandbox != "danger-full-access" || strings.Contains(string(rawFull), "approvalsReviewer") {
		t.Fatalf("full-access policy must omit approvalsReviewer, got %s", string(rawFull))
	}

	ask := PermissionPolicy(adapters.PermissionAsk)
	if ask.ApprovalPolicy != "on-request" || ask.Sandbox != "read-only" || ask.ApprovalsReviewer != "user" {
		t.Fatalf("unexpected ask policy: %+v", ask)
	}
	auto := PermissionPolicy(adapters.PermissionAuto)
	if auto.ApprovalPolicy != "on-request" || auto.Sandbox != "workspace-write" || auto.ApprovalsReviewer != "auto_review" {
		t.Fatalf("unexpected auto policy: %+v", auto)
	}
	if !NeedsThreadReopenOnPermissionChange("windows", adapters.PermissionAsk, adapters.PermissionAuto) {
		t.Fatal("Windows live switch into auto must require thread reopen")
	}
	if NeedsThreadReopenOnPermissionChange("darwin", adapters.PermissionAsk, adapters.PermissionAuto) {
		t.Fatal("non-Windows live switch into auto should not force reopen")
	}

	args, err := FilterLaunchArgs([]string{
		"--yolo", "-a", "never", "-s", "workspace-write", "-c", "approval_policy=never",
		"-c", "mcp_servers.github.url=https://x", "--search", "-m", "o4-mini",
	})
	if err != nil {
		t.Fatalf("FilterLaunchArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "--yolo") || strings.Contains(joined, "approval_policy") || !strings.Contains(joined, "mcp_servers.github.url") {
		t.Fatalf("unexpected filtered args: %v", args)
	}
	names := ExtractArgMCPServerNames(args)
	if len(names) != 1 || names[0] != "github" {
		t.Fatalf("ExtractArgMCPServerNames = %v, want [github]", names)
	}

	roWin := ReadOnlyThreadConfig(adapters.ReadOnlyLookAround, "windows")
	if roWin["allow_login_shell"] != false || roWin["features.plugins"] != false || roWin["web_search"] != "disabled" {
		t.Fatalf("unexpected Windows read-only config: %+v", roWin)
	}
	tf := ReadOnlyThreadConfig(adapters.ReadOnlyToolFree, "linux")
	if tf["features.shell_tool"] != false || tf["features.memories"] != false {
		t.Fatalf("expected tool-free features disabled, got %+v", tf)
	}
}

func TestCodexHandshakeStreamingResumeReadOnlyMCPAndProbe(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var mu sync.Mutex
	var gotInit map[string]any
	var gotThreadStart map[string]any
	var gotThreadResume map[string]any
	var gotTurnStart map[string]any
	var initializedSeen atomic.Bool
	var unarchived atomic.Bool

	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OmitJSONRPCVersion: true,
		OnNotification: func(method string, _ json.RawMessage) {
			if method == "initialized" {
				initializedSeen.Store(true)
			}
		},
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			switch method {
			case "initialize":
				mu.Lock()
				gotInit = p
				mu.Unlock()
				return map[string]any{"userAgent": "codex-test/0.178.0"}, nil
			case "thread/start":
				mu.Lock()
				gotThreadStart = p
				mu.Unlock()
				return map[string]any{"thread": map[string]any{"id": "thr-1"}}, nil
			case "thread/resume":
				mu.Lock()
				gotThreadResume = p
				mu.Unlock()
				if !unarchived.Load() {
					return nil, &jsonlrpc.RPCError{Code: CodeInvalidParams, Message: "thread is archived"}
				}
				return map[string]any{"thread": map[string]any{"id": "thr-1"}}, nil
			case "thread/unarchive":
				unarchived.Store(true)
				return map[string]any{}, nil
			case "turn/start":
				mu.Lock()
				gotTurnStart = p
				mu.Unlock()
				return map[string]any{"turn": map[string]any{"id": "turn-1"}}, nil
			case "config/read":
				return map[string]any{
					"config": map[string]any{
						"mcp_servers": map[string]any{"alpha": map[string]any{"enabled": true}},
					},
					"origins": map[string]any{
						"mcp_servers.alpha.enabled": map[string]any{"name": map[string]any{"type": "user"}},
					},
				}, nil
			case "account/read":
				return map[string]any{"account": map[string]any{"type": "chatgpt"}, "requiresOpenaiAuth": true}, nil
			case "model/list":
				return map[string]any{
					"data": []map[string]any{
						{
							"id": "gpt-5.4", "model": "gpt-5.4", "displayName": "GPT-5.4", "isDefault": true,
							"defaultReasoningEffort": "medium",
							"supportedReasoningEfforts": []map[string]any{
								{"reasoningEffort": "low"}, {"reasoningEffort": "medium"}, {"reasoningEffort": "high"},
							},
						},
					},
				}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: -32601, Message: "unknown"}
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var events []adapters.SessionEvent
	var evMu sync.Mutex
	deltaCh := make(chan struct{}, 2)

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		CWD:            `D:\repo`,
		PermissionMode: adapters.PermissionFullAccess,
		Env:            map[string]string{"CUSTOM_TOKEN": "xyz"},
		OnEvent: func(ev adapters.SessionEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
			if ev.Kind == adapters.EventTextDelta {
				deltaCh <- struct{}{}
			}
		},
	}, "windows")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if sess.SessionID() != "thr-1" || !initializedSeen.Load() {
		t.Fatalf("unexpected session=%q initialized=%v", sess.SessionID(), initializedSeen.Load())
	}
	mu.Lock()
	caps, _ := gotInit["capabilities"].(map[string]any)
	_, hasReviewer := gotThreadStart["approvalsReviewer"]
	threadSource := gotThreadStart["threadSource"]
	mu.Unlock()
	if caps["experimentalApi"] != true || caps["requestAttestation"] != false || hasReviewer || threadSource != "user" {
		t.Fatalf("handshake/threadStart contract mismatch: caps=%+v thread=%+v", caps, gotThreadStart)
	}

	plan := true
	fast := true
	if err := sess.Send(ctx, adapters.PromptRequest{Text: "hello", PlanMode: &plan, Fast: &fast}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	sp, _ := gotTurnStart["sandboxPolicy"].(map[string]any)
	cm := gotTurnStart["collaborationMode"]
	st := gotTurnStart["serviceTier"]
	mu.Unlock()
	if sp["type"] != "dangerFullAccess" || cm != "plan" || st != "fast" {
		t.Fatalf("turn/start payload mismatch: %+v", gotTurnStart)
	}

	_ = srv.Notify("item/agentMessage/delta", map[string]any{"itemId": "m1", "delta": "hi"})
	select {
	case <-deltaCh:
	case <-time.After(time.Second):
		t.Fatal("missing text delta notification")
	}

	if err := sess.SetPermissionMode(ctx, adapters.PermissionAuto); err != nil {
		t.Fatalf("Windows auto switch resume+unarchive failed: %v", err)
	}
	if !unarchived.Load() {
		t.Fatal("expected thread/unarchive retry on archived resume")
	}
	mu.Lock()
	resumeCfg, _ := gotThreadResume["config"].(map[string]any)
	mu.Unlock()
	if resumeCfg["shell_environment_policy.set.CUSTOM_TOKEN"] != "xyz" {
		t.Fatalf("thread/resume dropped threadCfg on Windows auto reopen: %+v", gotThreadResume)
	}

	off, err := DisableAllMCPServers(ctx, sess.peer, `D:\repo`)
	if err != nil || !off["mcp_servers.alpha.enabled"] == false || len(off) != 1 {
		t.Fatalf("DisableAllMCPServers = (%+v, %v)", off, err)
	}

	homeDir := t.TempDir()
	cachePath := filepath.Join(homeDir, "models_cache.json")
	if err := os.WriteFile(cachePath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	oldTime := time.Now().Add(-10 * time.Minute)
	_ = os.Chtimes(cachePath, oldTime, oldTime)
	before := ReadModelsCacheStat(homeDir)

	probeRes, err := ProbeWithPeer(ctx, sess.peer, homeDir, before, time.Now())
	if err != nil || len(probeRes.Models) != 1 || probeRes.DefaultModel != "gpt-5.4" || !probeRes.OfflineFallback {
		t.Fatalf("ProbeWithPeer = (%+v, %v)", probeRes, err)
	}
}

func TestCodexReadOnlyForcesAskModeAndHomeLockNormalizesDefault(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var mu sync.Mutex
	var gotThreadStart map[string]any
	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OmitJSONRPCVersion: true,
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			switch method {
			case "initialize":
				return map[string]any{"userAgent": "codex-test/0.178.0"}, nil
			case "config/read":
				return map[string]any{"config": map[string]any{}, "origins": map[string]any{}}, nil
			case "thread/start":
				mu.Lock()
				gotThreadStart = p
				mu.Unlock()
				return map[string]any{"thread": map[string]any{"id": "thr-ro"}}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: -32601, Message: "unknown"}
			}
		},
	})
	defer func() { _ = srv.Close() }()

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		CWD:            `D:\repo`,
		PermissionMode: adapters.PermissionFullAccess,
		ReadOnlyMode:   adapters.ReadOnlyLookAround,
	}, "windows")
	if err != nil {
		t.Fatalf("OpenWithStream read-only: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	mu.Lock()
	sandbox := gotThreadStart["sandbox"]
	approval := gotThreadStart["approvalPolicy"]
	reviewer := gotThreadStart["approvalsReviewer"]
	mu.Unlock()
	if sandbox != "read-only" || approval != "on-request" || reviewer != "user" {
		t.Fatalf("read-only run must force PermissionAsk, got %+v", gotThreadStart)
	}
	if err := sess.SetPermissionMode(ctx, adapters.PermissionFullAccess); !errors.Is(err, ErrReadOnlyModeLocked) {
		t.Fatalf("SetPermissionMode in read-only must fail with ErrReadOnlyModeLocked, got %v", err)
	}

	homeDir := t.TempDir()
	t.Setenv("CODEX_HOME", homeDir)
	entered := make(chan struct{})
	release := make(chan struct{})
	secondDone := make(chan struct{})
	go func() {
		_ = WithCodexHomeLock("", func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	go func() {
		_ = WithCodexHomeLock(homeDir, func() error {
			close(secondDone)
			return nil
		})
	}()
	select {
	case <-secondDone:
		t.Fatal("empty and explicit default CODEX_HOME must serialize on the same mutex")
	case <-time.After(60 * time.Millisecond):
	}
	close(release)
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("second WithCodexHomeLock did not unblock after release")
	}
}

func TestCodexProbeWithPeerConfigReadLocalCatalogAndUnsupportedFallback(t *testing.T) {
	runCase := func(configReadErr *jsonlrpc.RPCError, configPayload map[string]any, wantOffline bool) {
		t.Helper()
		ctx := context.Background()
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()

		srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
			OmitJSONRPCVersion: true,
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case "initialize":
					return map[string]any{"userAgent": "codex-test/0.178.0"}, nil
				case "account/read":
					return map[string]any{"account": map[string]any{"type": "chatgpt"}, "requiresOpenaiAuth": true}, nil
				case "config/read":
					if configReadErr != nil {
						return nil, configReadErr
					}
					return map[string]any{"config": configPayload}, nil
				case "model/list":
					return map[string]any{
						"data": []map[string]any{
							{"id": "gpt-custom", "model": "gpt-custom", "isDefault": true},
						},
					}, nil
				default:
					return nil, &jsonlrpc.RPCError{Code: -32601, Message: "unknown"}
				}
			},
		})
		defer func() { _ = srv.Close() }()

		homeDir := t.TempDir()
		cachePath := filepath.Join(homeDir, "models_cache.json")
		if err := os.WriteFile(cachePath, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		oldTime := time.Now().Add(-10 * time.Minute)
		_ = os.Chtimes(cachePath, oldTime, oldTime)
		before := ReadModelsCacheStat(homeDir)

		peer := jsonlrpc.NewPeer(s2cR, c2sW, pipeCloser{r: s2cR, w: c2sW}, jsonlrpc.Config{OmitJSONRPCVersion: true})
		defer func() { _ = peer.Close() }()

		res, err := ProbeWithPeer(ctx, peer, homeDir, before, time.Now())
		if err != nil {
			t.Fatalf("ProbeWithPeer: %v", err)
		}
		if res.OfflineFallback != wantOffline {
			t.Fatalf("OfflineFallback = %v, want %v (res=%+v)", res.OfflineFallback, wantOffline, res)
		}
	}

	runCase(nil, map[string]any{"model_catalog_json": "/tmp/custom-models.json"}, false)
	runCase(&jsonlrpc.RPCError{Code: -32601, Message: "method not found"}, nil, true)
}
