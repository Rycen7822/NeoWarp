package codex

import (
	"context"
	"encoding/json"
	"errors"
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
	cm, _ := gotTurnStart["collaborationMode"].(map[string]any)
	st := gotTurnStart["serviceTier"]
	mu.Unlock()
	if sp["type"] != "dangerFullAccess" || cm["mode"] != "plan" || st != "fast" {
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

func TestCodexAuditRegressionsTurnIDUserInputPermRaceAndEOF(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	var steerCalled atomic.Bool
	srv1 := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OmitJSONRPCVersion: true,
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "thread/start":
				return map[string]any{"thread": map[string]any{"id": "thr-nil"}}, nil
			case "turn/start":
				return map[string]any{"turn": map[string]any{"id": "turn-1"}}, nil
			case "turn/steer":
				steerCalled.Store(true)
				return nil, &jsonlrpc.RPCError{Code: CodeInvalidParams, Message: "no active turn"}
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv1.Close() }()

	sess1, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{CWD: t.TempDir()}, "windows")
	if err != nil {
		t.Fatalf("OpenWithStream(nil OnEvent): %v", err)
	}
	defer func() { _ = sess1.Close(ctx) }()

	if err := sess1.Send(ctx, adapters.PromptRequest{Text: "first"}); err != nil {
		t.Fatalf("Send(1): %v", err)
	}
	_ = srv1.Notify("turn/completed", map[string]any{"turnId": "turn-1"})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		sess1.mu.Lock()
		tid := sess1.turnID
		sess1.mu.Unlock()
		if tid == "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := sess1.Send(ctx, adapters.PromptRequest{Text: "second", Steer: true}); err != nil {
		t.Fatalf("Send(2): %v", err)
	}
	if steerCalled.Load() {
		t.Fatal("OnEvent==nil ignored turn/completed and sent turn/steer to stale turn")
	}

	c2sR2, c2sW2 := io.Pipe()
	s2cR2, s2cW2 := io.Pipe()
	defer func() { _ = c2sR2.Close(); _ = c2sW2.Close(); _ = s2cR2.Close(); _ = s2cW2.Close() }()

	resumeEntered := make(chan struct{})
	resumeRelease := make(chan struct{})
	resume2Entered := make(chan struct{})
	resume2Release := make(chan struct{})
	var resumeCount atomic.Int32
	var lastSandbox atomic.Value
	srv2 := jsonlrpc.NewPeer(c2sR2, s2cW2, pipeCloser{r: c2sR2, w: s2cW2}, jsonlrpc.Config{
		OmitJSONRPCVersion: true,
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "thread/start":
				return map[string]any{"thread": map[string]any{"id": "thr-2"}}, nil
			case "thread/resume":
				switch resumeCount.Add(1) {
				case 1:
					close(resumeEntered)
					<-resumeRelease
					return nil, &jsonlrpc.RPCError{Code: -32000, Message: "reopen failed"}
				case 2:
					close(resume2Entered)
					<-resume2Release
					return map[string]any{"thread": map[string]any{"id": "thr-2"}}, nil
				default:
					return map[string]any{"thread": map[string]any{"id": "thr-2"}}, nil
				}
			case "turn/start":
				var p struct {
					SandboxPolicy struct {
						Type string `json:"type"`
					} `json:"sandboxPolicy"`
				}
				_ = json.Unmarshal(params, &p)
				lastSandbox.Store(p.SandboxPolicy.Type)
				return map[string]any{"turn": map[string]any{"id": "t2"}}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})

	var sawUserInteraction atomic.Bool
	lostCh := make(chan adapters.SessionEvent, 2)
	sess2, err := OpenWithStream(ctx, s2cR2, c2sW2, nil, adapters.SessionConfig{
		CWD:            t.TempDir(),
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventSessionLost {
				lostCh <- ev
			}
		},
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			if req.Method == "item/tool/requestUserInput" && req.RequiresUserInteraction {
				sawUserInteraction.Store(true)
			}
			return adapters.InboundDecision{
				Allow:        true,
				FormResponse: map[string]any{"q1": map[string]any{"answers": []string{"yes"}}},
			}, nil
		},
	}, "windows")
	if err != nil {
		_ = srv2.Close()
		t.Fatalf("OpenWithStream(2): %v", err)
	}

	var uiOut map[string]any
	if err := srv2.Call(ctx, "item/tool/requestUserInput", map[string]any{"questions": []any{}}, &uiOut); err != nil {
		t.Fatalf("item/tool/requestUserInput failed: %v", err)
	}
	if !sawUserInteraction.Load() || uiOut["answers"] == nil {
		t.Fatalf("unexpected requestUserInput reply: saw=%v out=%+v", sawUserInteraction.Load(), uiOut)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- sess2.SetPermissionMode(ctx, adapters.PermissionAuto) }()
	<-resumeEntered
	fullErrCh := make(chan error, 1)
	go func() { fullErrCh <- sess2.SetPermissionMode(ctx, adapters.PermissionFullAccess) }()
	select {
	case err := <-fullErrCh:
		close(resumeRelease)
		<-errCh
		t.Fatalf("concurrent SetPermissionMode(full-access) did not serialize behind in-flight reopen: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(resumeRelease)
	if <-errCh == nil {
		t.Fatal("expected failing Auto reopen error")
	}
	if err := <-fullErrCh; err != nil {
		t.Fatalf("concurrent SetPermissionMode(full-access): %v", err)
	}
	if err := sess2.Send(ctx, adapters.PromptRequest{Text: "check"}); err != nil {
		t.Fatalf("Send after concurrent mode switch: %v", err)
	}
	if got, _ := lastSandbox.Load().(string); got != "dangerFullAccess" {
		t.Fatalf("failed Auto reopen clobbered FullAccess: got sandboxPolicy=%q", got)
	}

	autoErr1 := make(chan error, 1)
	go func() { autoErr1 <- sess2.SetPermissionMode(ctx, adapters.PermissionAuto) }()
	<-resume2Entered
	autoErr2 := make(chan error, 1)
	go func() { autoErr2 <- sess2.SetPermissionMode(ctx, adapters.PermissionAuto) }()
	close(resume2Release)
	if err := <-autoErr1; err != nil {
		t.Fatalf("SetPermissionMode(auto) #1: %v", err)
	}
	if err := <-autoErr2; err != nil {
		t.Fatalf("SetPermissionMode(auto) #2: %v", err)
	}
	if got := resumeCount.Load(); got != 2 {
		t.Fatalf("expected serialized Auto switches to reopen once, got resumeCount=%d", got)
	}
	if err := sess2.Send(ctx, adapters.PromptRequest{Text: "check-auto"}); err != nil {
		t.Fatalf("Send after Auto reopen: %v", err)
	}
	if got, _ := lastSandbox.Load().(string); got != "workspaceWrite" {
		t.Fatalf("expected workspaceWrite after serialized Auto reopen, got %q", got)
	}

	_ = srv2.Close()
	select {
	case ev := <-lostCh:
		if ev.Kind != adapters.EventSessionLost {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("expected EventSessionLost on unexpected Codex peer EOF")
	}
	_ = sess2.Close(ctx)
}

func TestCodexItemLifecycleFiltersNonToolItems(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		id: "thr-filter",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}
	send := func(method string, payload map[string]any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		sess.handleNotification(method, raw)
	}

	send("item/started", map[string]any{"item": map[string]any{"type": "userMessage", "id": "u-1"}})
	send("item/completed", map[string]any{"item": map[string]any{"type": "userMessage", "id": "u-1"}})
	send("item/started", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "a-1"}})
	send("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "id": "a-1"}})
	send("item/started", map[string]any{"item": map[string]any{"type": "reasoning", "id": "r-1"}})
	send("item/completed", map[string]any{"item": map[string]any{"type": "reasoning", "id": "r-1"}})
	send("item/started", map[string]any{"item": map[string]any{"type": "commandExecution", "id": "exec-1", "command": "echo hi"}})
	send("item/completed", map[string]any{"item": map[string]any{"type": "commandExecution", "id": "exec-1", "status": "completed"}})

	if len(events) != 2 {
		t.Fatalf("expected 2 tool events (start+end for commandExecution), got %d: %+v", len(events), events)
	}
	if events[0].Kind != adapters.EventToolStart || events[0].ItemID != "exec-1" || events[0].ToolName != "shell" {
		t.Fatalf("unexpected start event: %+v", events[0])
	}
	if events[1].Kind != adapters.EventToolEnd || events[1].ItemID != "exec-1" || events[1].ToolName != "shell" {
		t.Fatalf("unexpected end event: %+v", events[1])
	}
}

func TestCodexTurnErrorNestedToolFieldsAndCompletedTextFallback(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		id: "thr-parity",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}
	send := func(method string, payload map[string]any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		sess.handleNotification(method, raw)
	}

	send("turn/started", map[string]any{"turnId": "t-1"})
	send("item/started", map[string]any{
		"item": map[string]any{"type": "commandExecution", "id": "cmd-1", "command": "go test", "cwd": "/repo"},
	})
	send("item/completed", map[string]any{
		"item": map[string]any{
			"type": "commandExecution", "id": "cmd-1", "command": "go test",
			"aggregatedOutput": "FAIL pkg", "exitCode": 1, "status": "failed",
		},
	})
	send("item/completed", map[string]any{
		"item": map[string]any{
			"type": "fileChange", "id": "fc-1", "status": "completed",
			"changes": []map[string]any{{"path": "a.go", "diff": "--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,1 @@\n-old\n+new"}},
		},
	})
	send("item/completed", map[string]any{
		"item": map[string]any{"type": "agentMessage", "id": "msg-missed", "text": "fallback reply"},
	})
	send("item/agentMessage/delta", map[string]any{"itemId": "msg-streamed", "delta": "live"})
	send("item/completed", map[string]any{
		"item": map[string]any{"type": "agentMessage", "id": "msg-streamed", "text": "live"},
	})
	send("turn/completed", map[string]any{
		"turn": map[string]any{"id": "t-1", "status": "failed", "error": map[string]any{"message": "rate limit"}},
	})

	if len(events) != 7 {
		t.Fatalf("expected 7 events, got %d: %+v", len(events), events)
	}
	if events[1].Kind != adapters.EventToolStart || !strings.Contains(string(events[1].RawInput), `"command":"go test"`) {
		t.Fatalf("commandExecution start must unpack command: %+v", events[1])
	}
	if events[2].Kind != adapters.EventToolEnd || !events[2].IsError || events[2].ExitCode == nil || *events[2].ExitCode != 1 ||
		events[2].Delta != "FAIL pkg" {
		t.Fatalf("commandExecution end mismatch: %+v", events[2])
	}
	if events[3].Kind != adapters.EventToolEnd || events[3].FilePath != "a.go" ||
		events[3].Added != 1 || events[3].Removed != 1 {
		t.Fatalf("fileChange end mismatch: %+v", events[3])
	}
	if events[4].Kind != adapters.EventTextDelta || events[4].ItemID != "msg-missed" || events[4].Delta != "fallback reply" {
		t.Fatalf("missed delta fallback mismatch: %+v", events[4])
	}
	if events[5].Kind != adapters.EventTextDelta || events[5].ItemID != "msg-streamed" || events[5].Delta != "live" {
		t.Fatalf("streamed delta mismatch: %+v", events[5])
	}
	if events[6].Kind != adapters.EventError || !events[6].IsError || events[6].Detail != "rate limit" {
		t.Fatalf("turn.error must emit EventError: %+v", events[6])
	}
}

func TestCodexWillRetryAndFatalErrorTurnIDReset(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		id:            "thr-retry",
		streamedItems: make(map[string]bool),
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}
	send := func(method string, params map[string]any) {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		sess.handleNotification(method, raw)
	}

	send("turn/started", map[string]any{"turnId": "turn-1"})
	send("error", map[string]any{
		"turnId":    "turn-1",
		"willRetry": true,
		"error":     map[string]any{"message": "Reconnecting 1/5"},
	})
	send("item/agentMessage/delta", map[string]any{"itemId": "m-1", "delta": "ok"})
	send("error", map[string]any{
		"turnId":    "turn-1",
		"willRetry": false,
		"error":     map[string]any{"message": "fatal"},
	})

	if len(events) != 4 {
		t.Fatalf("expected 4 events, got %d: %+v", len(events), events)
	}
	if events[1].Kind != adapters.EventNotice || events[1].Detail != "Reconnecting 1/5" {
		t.Fatalf("willRetry error must emit EventNotice, got %+v", events[1])
	}
	if events[2].Kind != adapters.EventTextDelta || events[2].Delta != "ok" {
		t.Fatalf("expected post-retry delta, got %+v", events[2])
	}
	if events[3].Kind != adapters.EventError || events[3].Detail != "fatal" {
		t.Fatalf("expected fatal EventError, got %+v", events[3])
	}
	sess.mu.Lock()
	tid := sess.turnID
	sess.mu.Unlock()
	if tid != "" {
		t.Fatalf("fatal error must reset turnID, got %q", tid)
	}
}

func TestCodexSetModelDefaultClearsPreviousModel(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	sentModels := make(chan string, 2)

	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{}, nil
			case "thread/start":
				return map[string]any{"thread": map[string]any{"id": "th-default"}}, nil
			case "turn/start":
				var p map[string]any
				_ = json.Unmarshal(params, &p)
				m, _ := p["model"].(string)
				sentModels <- m
				return map[string]any{"turn": map[string]any{"id": "turn-default"}}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		CWD:    t.TempDir(),
		Model:  "o3",
		Effort: "high",
	}, "linux")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if err := sess.SetModel(ctx, "", ""); err != nil {
		t.Fatalf("SetModel default: %v", err)
	}
	if err := sess.Send(ctx, adapters.PromptRequest{Text: "hi"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := <-sentModels; got != "" {
		t.Fatalf("turn/start model after SetModel(\"\", \"\") = %q, want empty", got)
	}
}

func TestCodexListCommandsAndCompactRPC(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var compactedThread string

	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{}, nil
			case "thread/start":
				return map[string]any{"thread": map[string]any{"id": "th-cmp"}}, nil
			case "skills/list":
				return map[string]any{
					"data": []map[string]any{{
						"skills": []map[string]any{
							{"name": "$code-review", "description": "Review PR", "enabled": true},
							{"name": "disabled-skill", "description": "Off", "enabled": false},
						},
					}},
				}, nil
			case "thread/compact/start":
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(params, &p)
				compactedThread = p.ThreadID
				return map[string]any{}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{CWD: t.TempDir()}, "linux")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	cmds, err := sess.ListCommands(ctx)
	if err != nil || len(cmds) != 1 || cmds[0].Name != "code-review" || cmds[0].Source != "skill" {
		t.Fatalf("ListCommands = %+v, err=%v", cmds, err)
	}
	if err := sess.Compact(ctx, ""); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if compactedThread != "th-cmp" {
		t.Fatalf("compacted threadId = %q, want th-cmp", compactedThread)
	}
}

func TestCodexCollabSubagentItemAndSnapshotProjection(t *testing.T) {
	payload := map[string]any{
		"item": map[string]any{
			"type":              "collabAgentToolCall",
			"id":                "call-collab-1",
			"tool":              "spawnAgent",
			"prompt":            "Check CI failures",
			"receiverThreadIds": []any{"th-child-1"},
			"status":            "inProgress",
		},
	}
	id, name, ok := parseCodexToolItem(payload)
	if !ok || id != "call-collab-1" || name != "subagent" {
		t.Fatalf("parseCodexToolItem = (%q, %q, %v), want (call-collab-1, subagent, true)", id, name, ok)
	}

	closePayload := map[string]any{
		"item": map[string]any{
			"type":              "collabAgentToolCall",
			"id":                "call-collab-close",
			"tool":              "closeAgent",
			"receiverThreadIds": []any{"th-child-1"},
			"status":            "completed",
		},
	}
	cid, cname, cok := parseCodexToolItem(closePayload)
	if !cok || cid != "call-collab-close" || cname != "close_agent" {
		t.Fatalf("parseCodexToolItem(closeAgent) = (%q, %q, %v), want (call-collab-close, close_agent, true)", cid, cname, cok)
	}
	closeEv := buildCodexToolEvent(adapters.EventToolEnd, "th-parent", cid, cname, closePayload, nil, false)
	if len(closeEv.RawInput) == 0 || len(closeEv.RawOutput) == 0 {
		t.Fatalf("expected collabAgentToolCall end event to populate both RawInput and RawOutput: %+v", closeEv)
	}

	mcpPayload := map[string]any{
		"item": map[string]any{
			"type":   "mcpToolCall",
			"id":     "call-mcp-1",
			"server": "neowarp-ade",
			"tool":   "neowarp_tab_list",
		},
	}
	mid, mname, mok := parseCodexToolItem(mcpPayload)
	if !mok || mid != "call-mcp-1" || mname != "mcp__neowarp-ade__neowarp_tab_list" {
		t.Fatalf("parseCodexToolItem(mcpToolCall) = (%q, %q, %v), want mcp__neowarp-ade__neowarp_tab_list", mid, mname, mok)
	}

	var events []adapters.SessionEvent
	sess := &Session{
		id: "th-parent",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}
	poller := newCodexSubagentPoller(sess)
	defer poller.stopAll()

	emittedText := map[string]string{}
	emittedTool := map[string]string{}
	threadObj := map[string]any{
		"turns": []any{
			map[string]any{
				"status": "completed",
				"items": []any{
					map[string]any{"type": "reasoning", "id": "r1", "text": "Checking build logs"},
					map[string]any{
						"type":             "commandExecution",
						"id":               "c1",
						"command":          "go test ./...",
						"status":           "completed",
						"aggregatedOutput": "ok",
						"exitCode":         float64(0),
					},
					map[string]any{"type": "agentMessage", "id": "a1", "text": "All tests pass."},
				},
			},
		},
	}
	progressed, active := poller.applyChildThreadSnapshot("th-child-1", threadObj, emittedText, emittedTool)
	if !progressed || active {
		t.Fatalf("applyChildThreadSnapshot = (progressed=%v, active=%v), want (true, false)", progressed, active)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 subagent events, got %d: %+v", len(events), events)
	}
	for _, ev := range events {
		if ev.ProducerAgentID != "th-child-1" {
			t.Fatalf("unexpected ProducerAgentID %q", ev.ProducerAgentID)
		}
	}
	if events[0].Kind != adapters.EventThinkingDelta || events[1].Kind != adapters.EventToolEnd || events[2].Kind != adapters.EventTextDelta {
		t.Fatalf("unexpected event kinds: %+v", events)
	}
}

func TestExtractCodexTokenUsageUncachedAndTotals(t *testing.T) {
	raw := json.RawMessage(`{
		"tokenUsage": {
			"last": {"inputTokens": 10000, "cachedInputTokens": 9000, "outputTokens": 500, "totalTokens": 10500},
			"total": {"inputTokens": 50000, "cachedInputTokens": 42000, "outputTokens": 3200},
			"modelContextWindow": 200000
		}
	}`)
	u := extractCodexTokenUsage(raw)
	if u == nil {
		t.Fatal("extractCodexTokenUsage returned nil")
	}
	if u.InputTokens != 1000 || u.CacheReadTokens != 9000 || u.OutputTokens != 500 || u.TotalTokens != 10500 {
		t.Fatalf("last usage = %+v, want uncached=1000 cached=9000 out=500 total=10500", u)
	}
	if u.SessionInputTokens != 8000 || u.SessionCacheReadTokens != 42000 || u.SessionOutputTokens != 3200 || u.ContextWindow != 200000 {
		t.Fatalf("session totals = %+v, want in=8000 cached=42000 out=3200 win=200000", u)
	}
}

func TestBuildCodexInputWSLImagePaths(t *testing.T) {
	req := adapters.PromptRequest{
		Text: "inspect these",
		Parts: []adapters.ContentPart{
			{Type: "image", FilePath: `D:\attachments\shot.png`},
			{Type: "image", FilePath: `\\?\C:\Users\u\clip.png`},
			{Type: "image", FilePath: `\\wsl.localhost\Ubuntu\tmp\in_wsl.png`},
			{Type: "image", FilePath: "/home/u/already.png"},
			{Type: "text", Text: "note"},
		},
	}

	localItems := buildCodexInput(req, "")
	if len(localItems) != 6 || localItems[0]["type"] != "localImage" || localItems[0]["path"] != `D:\attachments\shot.png` {
		t.Fatalf("non-WSL buildCodexInput = %+v", localItems)
	}

	wslItems := buildCodexInput(req, "Ubuntu")
	wantPaths := []string{
		"/mnt/d/attachments/shot.png",
		"/mnt/c/Users/u/clip.png",
		"/tmp/in_wsl.png",
		"/home/u/already.png",
	}
	if len(wslItems) != 6 {
		t.Fatalf("WSL buildCodexInput len = %d, want 6: %+v", len(wslItems), wslItems)
	}
	for i, want := range wantPaths {
		if wslItems[i]["type"] != "localImage" || wslItems[i]["path"] != want {
			t.Fatalf("WSL item[%d] = %+v, want localImage path %q", i, wslItems[i], want)
		}
	}
}

func TestCodexSubagentUsageFilterCompactionLifecycleAndCacheWrite(t *testing.T) {
	var events []adapters.SessionEvent
	sess := &Session{
		id:                     "th-main",
		compactionBeforeTokens: make(map[string]int64),
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				events = append(events, ev)
			},
		},
	}

	sess.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{
		"threadId": "th-main",
		"tokenUsage": {
			"last": {"inputTokens": 20000, "cachedInputTokens": 12000, "cacheWriteInputTokens": 3000, "outputTokens": 400, "totalTokens": 20400},
			"total": {"inputTokens": 60000, "cachedInputTokens": 40000, "cacheWriteInputTokens": 5000, "outputTokens": 1200},
			"modelContextWindow": 258400
		}
	}`))
	sess.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{
		"threadId": "th-subagent-1",
		"tokenUsage": {
			"last": {"inputTokens": 500, "cachedInputTokens": 0, "outputTokens": 20, "totalTokens": 520},
			"total": {"inputTokens": 500, "cachedInputTokens": 0, "outputTokens": 20},
			"modelContextWindow": 258400
		}
	}`))
	sess.handleNotification("turn/completed", json.RawMessage(`{"threadId":"th-subagent-1","turn":{"id":"t-sub","status":"completed"}}`))

	if len(events) != 1 || events[0].Kind != adapters.EventUsage || events[0].Usage == nil {
		t.Fatalf("expected only main thread usage event (subagent filtered), got %+v", events)
	}
	u := events[0].Usage
	if u.InputTokens != 5000 || u.CacheReadTokens != 12000 || u.CacheWriteTokens != 3000 ||
		u.SessionInputTokens != 15000 || u.SessionCacheReadTokens != 40000 || u.SessionCacheWriteTokens != 5000 {
		t.Fatalf("cacheWriteInputTokens must be parsed and deducted from input: %+v", u)
	}

	sess.handleNotification("item/started", json.RawMessage(`{"threadId":"th-main","item":{"type":"contextCompaction","id":"cmp-1"}}`))
	sess.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{
		"threadId": "th-main",
		"tokenUsage": {
			"last": {"inputTokens": 4200, "cachedInputTokens": 0, "outputTokens": 0, "totalTokens": 4200},
			"total": {"inputTokens": 4200, "cachedInputTokens": 0, "outputTokens": 0},
			"modelContextWindow": 258400
		}
	}`))
	sess.handleNotification("item/completed", json.RawMessage(
		`{"threadId":"th-main","item":{"type":"contextCompaction","id":"cmp-1","status":"completed"}}`,
	))

	if len(events) != 4 || events[1].Kind != adapters.EventCompactionStart || events[3].Kind != adapters.EventCompaction {
		t.Fatalf("expected CompactionStart + usage + Compaction, got %+v", events)
	}
	if events[3].Usage == nil || !events[3].Usage.ResetContext ||
		events[3].Usage.TotalTokens != 4200 || events[3].Usage.ContextWindow != 258400 ||
		events[3].Detail != "Context compacted (20.4k → 4.2k tokens)" {
		t.Fatalf("completed contextCompaction must retain post-compaction TotalTokens=4200 and detail, got %+v", events[3])
	}

	skillMap := map[string]codexSkillRef{
		"code-review": {Name: "code-review", Path: "/repo/.agents/skills/code-review/SKILL.md"},
		"debugging":   {Name: "debugging", Path: "/repo/.agents/skills/debugging/SKILL.md"},
	}
	skillItems := buildCodexInputWithSkills(
		adapters.PromptRequest{Text: "/code-review check auth.go"},
		"",
		skillMap,
	)
	if len(skillItems) != 2 ||
		skillItems[0]["text"] != "$code-review check auth.go" ||
		skillItems[1]["type"] != "skill" ||
		skillItems[1]["name"] != "code-review" ||
		skillItems[1]["path"] != "/repo/.agents/skills/code-review/SKILL.md" {
		t.Fatalf("codex leading /skill must rewrite to $skill and attach structured skill item: %+v", skillItems)
	}

	multiItems := buildCodexInputWithSkills(
		adapters.PromptRequest{
			Text: "/code-review /debugging， 并用 /code-review 排查 /etc/hosts 与 /code-review/SKILL.md\n/unknown",
		},
		"",
		skillMap,
	)
	wantMultiText := "$code-review $debugging， 并用 $code-review 排查 /etc/hosts 与 /code-review/SKILL.md\n/unknown"
	if len(multiItems) != 3 ||
		multiItems[0]["text"] != wantMultiText ||
		multiItems[1]["type"] != "skill" || multiItems[1]["name"] != "code-review" ||
		multiItems[2]["type"] != "skill" || multiItems[2]["name"] != "debugging" {
		t.Fatalf("codex multi /skill must rewrite all known skills, deduplicate items, and preserve paths: %+v", multiItems)
	}

	mixedItems := buildCodexInputWithSkills(
		adapters.PromptRequest{Text: "请先用 $debugging 再跑 /code-review."},
		"",
		skillMap,
	)
	if len(mixedItems) != 3 ||
		mixedItems[0]["text"] != "请先用 $debugging 再跑 $code-review." ||
		mixedItems[1]["name"] != "debugging" ||
		mixedItems[2]["name"] != "code-review" {
		t.Fatalf("codex mixed $skill and mid-sentence /skill must preserve order and punctuation: %+v", mixedItems)
	}

	sess.handleNotification("item/started", json.RawMessage(
		`{"threadId":"th-main","item":{"type":"contextCompaction","id":"cmp-2"}}`,
	))
	sess.handleNotification("item/completed", json.RawMessage(
		`{"threadId":"th-main","item":{"type":"contextCompaction","id":"cmp-2","status":"failed","error":"busy"}}`,
	))
	if len(events) != 6 || events[5].Kind != adapters.EventCompaction || !events[5].IsError || events[5].StopReason != "failed" {
		t.Fatalf("failed contextCompaction must emit error EventCompaction, got %+v", events)
	}
}

func TestCodexSubagentPollerContinuesAfterProgressAndIdleBackoff(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() {
		_ = c2sR.Close()
		_ = c2sW.Close()
		_ = s2cR.Close()
		_ = s2cW.Close()
	}()

	var polls atomic.Int32
	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			if method != "thread/read" {
				return map[string]any{}, nil
			}
			n := polls.Add(1)
			switch {
			case n <= 4:
				return map[string]any{
					"thread": map[string]any{
						"turns": []any{
							map[string]any{
								"status": "inProgress",
								"items": []any{
									map[string]any{"type": "agentMessage", "id": "m1", "text": "part 1"},
								},
							},
						},
					},
				}, nil
			case n == 5:
				return map[string]any{
					"thread": map[string]any{
						"turns": []any{
							map[string]any{
								"status": "completed",
								"items": []any{
									map[string]any{"type": "agentMessage", "id": "m1", "text": "part 1 + part 2"},
								},
							},
						},
					},
				}, nil
			default:
				return map[string]any{
					"thread": map[string]any{
						"turns": []any{
							map[string]any{
								"status": "completed",
								"items": []any{
									map[string]any{"type": "agentMessage", "id": "m1", "text": "part 1 + part 2"},
								},
							},
						},
					},
				}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	cli := jsonlrpc.NewPeer(s2cR, c2sW, pipeCloser{r: s2cR, w: c2sW}, jsonlrpc.Config{})
	defer func() { _ = cli.Close() }()

	var mu sync.Mutex
	var deltas []string
	sess := &Session{
		id:   "th-parent",
		peer: cli,
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventTextDelta {
					mu.Lock()
					deltas = append(deltas, ev.Delta)
					mu.Unlock()
				}
			},
		},
	}
	poller := newCodexSubagentPoller(sess)
	poller.pollInterval = 10 * time.Millisecond
	poller.maxPollInterval = 40 * time.Millisecond
	defer poller.stopAll()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		poller.runPoll(ctx, "th-child-progress")
	}()

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("runPoll did not finish after completed turn (polls=%d)", polls.Load())
	}

	mu.Lock()
	got := strings.Join(deltas, "")
	nDeltas := len(deltas)
	mu.Unlock()
	if got != "part 1 + part 2" || nDeltas != 2 {
		t.Fatalf("expected 2 incremental deltas totaling %q, got %d (%q), polls=%d",
			"part 1 + part 2", nDeltas, got, polls.Load())
	}
	if polls.Load() < 9 {
		t.Fatalf("expected poller to continue through progress + 4 completed idle ticks, got %d polls", polls.Load())
	}
}

func TestCodexTurnPlanUpdatedEmitsEventPlan(t *testing.T) {
	var plans [][]adapters.PlanStep
	sess := &Session{
		id:     "th-plan",
		turnID: "turn-plan-1",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventPlan {
					plans = append(plans, ev.Plan)
				}
			},
		},
	}
	sess.handleNotification("turn/plan/updated", json.RawMessage(`{
		"threadId": "th-plan",
		"turnId": "turn-plan-1",
		"plan": [
			{"step": "Read files", "status": "completed"},
			{"step": "Patch handler", "status": "inProgress"},
			{"step": "Run tests", "status": "pending"}
		]
	}`))
	if len(plans) != 1 || len(plans[0]) != 3 {
		t.Fatalf("expected 1 plan with 3 steps, got %+v", plans)
	}
	if plans[0][0].Content != "Read files" || plans[0][0].Status != "completed" ||
		plans[0][1].Content != "Patch handler" || plans[0][1].Status != "in_progress" ||
		plans[0][2].Status != "pending" {
		t.Fatalf("unexpected codex plan normalization: %+v", plans[0])
	}
}

func TestCodexTitleDiscoveryAndDeferredSetTitle(t *testing.T) {
	ctx := context.Background()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var rolloutReady atomic.Bool
	nameSetCh := make(chan string, 4)

	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OmitJSONRPCVersion: true,
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			switch method {
			case "initialize":
				return map[string]any{"userAgent": "codex-test/0.178.0"}, nil
			case "thread/start":
				return map[string]any{
					"thread": map[string]any{"id": "thr-title-1", "name": "Codex Initial Name"},
				}, nil
			case "thread/name/set":
				if !rolloutReady.Load() {
					return nil, &jsonlrpc.RPCError{Code: -32600, Message: "no rollout found for thread thr-title-1"}
				}
				name, _ := p["name"].(string)
				nameSetCh <- name
				return map[string]any{}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: -32601, Message: "unknown"}
			}
		},
	})
	defer func() { _ = srv.Close() }()

	titleCh := make(chan string, 4)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, adapters.SessionConfig{
		CWD:            t.TempDir(),
		PermissionMode: adapters.PermissionFullAccess,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTitle {
				titleCh <- ev.Detail
			}
		},
	}, "windows")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if got := <-titleCh; got != "Codex Initial Name" {
		t.Fatalf("initial thread.name = %q, want Codex Initial Name", got)
	}

	if err := srv.Notify("thread/name/updated", map[string]any{
		"threadId":   "thr-title-1",
		"threadName": "Codex Auto Title",
	}); err != nil {
		t.Fatalf("notify thread/name/updated: %v", err)
	}
	select {
	case got := <-titleCh:
		if got != "Codex Auto Title" {
			t.Fatalf("thread/name/updated = %q, want Codex Auto Title", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for EventTitle from thread/name/updated")
	}

	if err := sess.SetTitle(ctx, "Deferred User Title"); err != nil {
		t.Fatalf("SetTitle before rollout: %v", err)
	}

	rolloutReady.Store(true)
	if err := srv.Notify("turn/started", map[string]any{
		"threadId": "thr-title-1",
		"turnId":   "turn-1",
	}); err != nil {
		t.Fatalf("notify turn/started: %v", err)
	}
	select {
	case got := <-nameSetCh:
		if got != "Deferred User Title" {
			t.Fatalf("deferred thread/name/set = %q, want Deferred User Title", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for deferred thread/name/set flush")
	}

	if err := sess.SetTitle(ctx, "Live Rename Title"); err != nil {
		t.Fatalf("SetTitle live: %v", err)
	}
	select {
	case got := <-nameSetCh:
		if got != "Live Rename Title" {
			t.Fatalf("live thread/name/set = %q, want Live Rename Title", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live thread/name/set")
	}
}

func TestCodexRequestUserInputAndEmptyElicitationResponseShape(t *testing.T) {
	ctx := context.Background()
	s := &Session{cfg: adapters.SessionConfig{
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			if req.Method == "item/tool/requestUserInput" {
				return adapters.InboundDecision{
					Allow: true,
					FormResponse: map[string]any{
						" choice ": "A",
						"answers":  map[string]any{" choice ": []string{"A"}, "multi": []string{"x", "y"}},
					},
				}, nil
			}
			return adapters.InboundDecision{Allow: true}, nil
		},
	}}

	rawUI, rpcErr := s.handleServerRequest(ctx, json.RawMessage(`1`), "item/tool/requestUserInput", json.RawMessage(`{"questions":[]}`))
	if rpcErr != nil {
		t.Fatalf("requestUserInput rpcErr = %v", rpcErr)
	}
	uiMap, ok := rawUI.(map[string]any)
	if !ok || len(uiMap) != 1 {
		t.Fatalf("requestUserInput must only contain 'answers' key, got %#v", rawUI)
	}
	ansMap, _ := uiMap["answers"].(map[string]any)
	choiceObj, _ := ansMap[" choice "].(map[string]any)
	if got, ok := choiceObj["answers"].([]string); !ok || !slices.Equal(got, []string{"A"}) {
		t.Fatalf("codex choice answer = %#v, want {answers: [A]}", choiceObj)
	}

	rawEl, rpcErr := s.handleServerRequest(ctx, json.RawMessage(`2`), "mcpServer/elicitation/request", json.RawMessage(`{"mode":"form"}`))
	if rpcErr != nil {
		t.Fatalf("elicitation rpcErr = %v", rpcErr)
	}
	elMap, _ := rawEl.(map[string]any)
	if elMap["action"] != "accept" || elMap["content"] == nil {
		t.Fatalf("empty accepted elicitation must return accept with non-nil content, got %#v", elMap)
	}
}
