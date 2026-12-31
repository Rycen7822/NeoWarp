package runnerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

func TestHelperRunnerProcess(t *testing.T) {
	mode := os.Getenv("GO_WANT_RUNNERHOST_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "stderr_spam":
		prefix := bytes.Repeat([]byte("X"), 20*1024)
		_, _ = os.Stderr.Write(prefix)
		_, _ = os.Stderr.WriteString("TAIL_SENTINEL_END")
		_, _ = os.Stdout.WriteString("stdout-ok")
		os.Exit(7)
	case "spawn_grandchild_sleep":
		pidFile := os.Getenv("RUNNERHOST_CHILD_PID_FILE")
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperRunnerProcess$")
		cmd.Env = append(os.Environ(), "GO_WANT_RUNNERHOST_HELPER=sleep_forever")
		if err := cmd.Start(); err != nil {
			os.Exit(2)
		}
		if pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "sleep_forever":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "external_runner":
		runStubExternalRunner(os.Getenv("RUNNERHOST_COMPATIBLE") != "false")
		os.Exit(0)
	}
}

func runStubExternalRunner(compatible bool) {
	var peer *wire.Peer
	peer = wire.NewPeer(os.Stdin, os.Stdout, func(ctx context.Context, method string, raw json.RawMessage) (any, *wire.RPCError) {
		switch method {
		case methodRunnerInitialize:
			return runnerInitResult{
				ProtocolVersion: RunnerProtocolVersion,
				RunnerID:        "stub-docker",
				RunnerVersion:   "0.1.0",
				UpstreamVersion: "27.0",
				Compatible:      compatible,
				SandboxTier:     int(TierContainer),
				Capabilities: RunnerCapabilities{
					PauseResume:   true,
					NetworkPolicy: true,
					Snapshot:      true,
				},
			}, nil
		case methodRunnerPrepareEnv:
			var p runnerPrepareEnvParams
			_ = json.Unmarshal(raw, &p)
			return runnerPrepareEnvResult{
				EnvID:       p.EnvID,
				WorkDir:     p.WorkspaceDir,
				SandboxTier: int(TierContainer),
			}, nil
		case methodRunnerExecStage:
			var p runnerExecStageParams
			_ = json.Unmarshal(raw, &p)
			_ = peer.Notify(notificationRunnerStreamEvent, runnerStreamNotification{
				EnvID:      p.EnvID,
				StageRunID: p.StageRunID,
				Seq:        1,
				Stream:     "stdout",
				Kind:       "delta",
				Data:       "external-delta:" + p.Prompt,
			})
			return runnerExecStageResult{
				ExitCode:     0,
				Output:       "external-ok:" + p.Prompt,
				LastSeq:      1,
				InputTokens:  120,
				OutputTokens: 45,
			}, nil
		case methodRunnerExecShell:
			var p runnerExecShellParams
			_ = json.Unmarshal(raw, &p)
			return runnerExecShellResult{
				ExitCode:   0,
				Stdout:     "shell:" + p.Command,
				DurationMs: 5,
			}, nil
		case methodRunnerPause:
			return runnerPauseResult{Paused: true, SnapshotID: "snap-1"}, nil
		case methodRunnerResume:
			return runnerResumeResult{Resumed: true}, nil
		case methodRunnerExportPatch:
			return PatchExport{Patch: "diff --git a/x b/x", BaseSHA: "aaa", HeadSHA: "bbb", SHA256: "deadbeef"}, nil
		case methodRunnerDestroy:
			return map[string]bool{"destroyed": true}, nil
		case methodRunnerShutdown:
			return map[string]bool{"ok": true}, nil
		default:
			return nil, &wire.RPCError{Code: wire.ErrCodeMethodNotFound, Message: "unknown: " + method}
		}
	})
	_ = peer.Run()
}

func TestRingBufferTruncationAndExactTail(t *testing.T) {
	rb := NewRingBuffer(DefaultStderrRingBytes)
	small := []byte("hello world")
	if _, err := rb.Write(small); err != nil {
		t.Fatalf("write small: %v", err)
	}
	if rb.Truncated() {
		t.Fatal("expected Truncated=false for small write")
	}
	if rb.String() != "hello world" {
		t.Fatalf("unexpected small content: %q", rb.String())
	}

	rb2 := NewRingBuffer(16)
	_, _ = rb2.Write([]byte("0123456789"))
	_, _ = rb2.Write([]byte("abcdefghij"))
	_, _ = rb2.Write([]byte("XYZ"))
	if !rb2.Truncated() {
		t.Fatal("expected Truncated=true")
	}
	if rb2.TotalWritten() != 23 {
		t.Fatalf("TotalWritten = %d, want 23", rb2.TotalWritten())
	}
	want := "789abcdefghijXYZ"
	if got := rb2.String(); got != want {
		t.Fatalf("ring tail = %q, want %q", got, want)
	}
}

func TestLocalCommandRunnerStderrRingAndTimeoutKill(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	runner := NewLocalCommandRunner()
	ctx := context.Background()

	res, err := runner.ExecShell(ctx, ShellExecRequest{
		Command: exe,
		Args:    []string{"-test.run=^TestHelperRunnerProcess$"},
		Env:     map[string]string{"GO_WANT_RUNNERHOST_HELPER": "stderr_spam"},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("ExecShell stderr_spam error: %v", err)
	}
	if res.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", res.ExitCode)
	}
	if !res.StderrTruncated {
		t.Fatal("expected StderrTruncated=true for >8 KiB stderr")
	}
	if len(res.StderrTail) != DefaultStderrRingBytes {
		t.Fatalf("stderr tail len = %d, want %d", len(res.StderrTail), DefaultStderrRingBytes)
	}
	if !strings.HasSuffix(res.StderrTail, "TAIL_SENTINEL_END") {
		t.Fatalf("stderr tail lost end sentinel")
	}
	if res.Stdout != "stdout-ok" {
		t.Fatalf("stdout = %q, want stdout-ok", res.Stdout)
	}

	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	start := time.Now()
	timeoutRes, err := runner.ExecShell(ctx, ShellExecRequest{
		Command: exe,
		Args:    []string{"-test.run=^TestHelperRunnerProcess$"},
		Env: map[string]string{
			"GO_WANT_RUNNERHOST_HELPER": "spawn_grandchild_sleep",
			"RUNNERHOST_CHILD_PID_FILE": pidFile,
		},
		Timeout: 400 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ExecShell timeout returned unexpected err: %v", err)
	}
	if !timeoutRes.TimedOut {
		t.Fatalf("expected TimedOut=true, got %+v", timeoutRes)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("timeout kill took too long (%s); grandchild may have leaked pipes", elapsed)
	}

	shellRes, err := runner.ExecShell(ctx, ShellExecRequest{
		Command: "echo hello-shell",
		Shell:   true,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("ExecShell shell mode err: %v", err)
	}
	if shellRes.ExitCode != 0 || !strings.Contains(shellRes.Stdout, "hello-shell") {
		t.Fatalf("unexpected shell mode result: %+v", shellRes)
	}
}

type mockHostPeer struct {
	mu      sync.Mutex
	calls   []string
	handler func(ctx context.Context, method string, params any, out any) error
}

func (m *mockHostPeer) Call(ctx context.Context, method string, params any, out any) error {
	m.mu.Lock()
	m.calls = append(m.calls, method)
	h := m.handler
	m.mu.Unlock()
	return h(ctx, method, params, out)
}

func (m *mockHostPeer) Notify(_ string, _ any) error {
	return nil
}

func TestNativeHostRunnerStreamReattachAndWorkspaceBridge(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, store.OpenOptions{DataDir: tmpDir})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	now := time.Now().UTC().UnixMilli()
	err = st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO factories (id, name, status, issue_prefix, created_at_ms, updated_at_ms)
			 VALUES ('f1', 'f1', 'active', 'F1', ?, ?)`,
			now, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO agents (id, factory_id, name, status, lifecycle_state, created_at_ms, updated_at_ms)
			 VALUES ('a1', 'f1', 'a1', 'idle', 'ready', ?, ?)`,
			now, now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (id, factory_id, agent_id, status, created_at_ms, updated_at_ms)
			 VALUES ('sr1', 'f1', 'a1', 'running', ?, ?)`,
			now, now,
		)
		return err
	})
	if err != nil {
		t.Fatalf("seed rows: %v", err)
	}

	logs := store.NewLogStore(st.DataDir())
	var native *NativeHostRunner
	sendTurnCount := 0
	peer := &mockHostPeer{}
	peer.handler = func(_ context.Context, method string, params any, out any) error {
		switch method {
		case wire.MethodHostWorkspacePrepare:
			*out.(*wire.HostWorkspacePrepareResult) = wire.HostWorkspacePrepareResult{
				WorktreeDir: "/wt/1", Branch: "factory/run/1", HeadSHA: "abc123",
			}
		case wire.MethodHostWorkspaceGitDiff:
			*out.(*wire.HostWorkspaceGitDiffResult) = wire.HostWorkspaceGitDiffResult{Diff: "diff-data"}
		case wire.MethodHostWorkspaceCheckpoint:
			*out.(*wire.HostWorkspaceCheckpointResult) = wire.HostWorkspaceCheckpointResult{CommitSHA: "def456", Reused: true}
		case wire.MethodHostAgentOpenOrReattach:
			p := params.(wire.HostAgentOpenParams)
			if p.SessionID == "sess-1" {
				*out.(*wire.HostAgentOpenResult) = wire.HostAgentOpenResult{
					SessionID: "sess-1", Reattached: true, LastSeq: 3, PID: 4242,
				}
				go func() {
					native.HandleHostAgentEvent(wire.HostAgentEventNotification{SessionID: "sess-1", Seq: 3, Kind: "text_delta", Text: "dup"})
					native.HandleHostAgentEvent(wire.HostAgentEventNotification{SessionID: "sess-1", Seq: 4, Kind: "text_delta", Text: "reattached-"})
					native.HandleHostAgentEvent(wire.HostAgentEventNotification{
						SessionID: "sess-1", Seq: 5, Kind: "turn_completed", Text: "ok",
						Payload: json.RawMessage(`{"usage":{"input_tokens":50,"output_tokens":20}}`),
					})
				}()
				return nil
			}
			*out.(*wire.HostAgentOpenResult) = wire.HostAgentOpenResult{
				SessionID: "sess-1", Reattached: false, LastSeq: 0, PID: 4242,
			}
		case wire.MethodHostAgentSendTurn:
			sendTurnCount++
			*out.(*wire.HostAgentSendTurnResult) = wire.HostAgentSendTurnResult{TurnID: "t1", Accepted: true}
			go func() {
				native.HandleHostAgentEvent(wire.HostAgentEventNotification{SessionID: "sess-1", Seq: 1, Kind: "text_delta", Text: "hello "})
				native.HandleHostAgentEvent(wire.HostAgentEventNotification{SessionID: "sess-1", Seq: 1, Kind: "text_delta", Text: "duplicate"})
				native.HandleHostAgentEvent(wire.HostAgentEventNotification{
					SessionID: "sess-1", Seq: 2, Kind: "usage",
					Payload: json.RawMessage(`{"usage":{"input_tokens":100,"output_tokens":30,"cache_read_tokens":10}}`),
				})
				native.HandleHostAgentEvent(wire.HostAgentEventNotification{
					SessionID: "sess-1", Seq: 3, Kind: "turn_completed", Text: "world",
				})
			}()
		default:
			return fmt.Errorf("unexpected method %s", method)
		}
		return nil
	}

	mgr := NewManager(ManagerOptions{
		Peer:              peer,
		Store:             st,
		Logs:              logs,
		HeartbeatInterval: 10 * time.Millisecond,
	})
	native = mgr.Native()
	defer func() { _ = mgr.Close(ctx) }()

	wt, err := mgr.Workspace().PrepareWorktree(ctx, wire.HostWorkspacePrepareParams{RepoDir: "/repo", Branch: "factory/run/1"})
	if err != nil || wt.HeadSHA != "abc123" {
		t.Fatalf("PrepareWorktree: %+v err=%v", wt, err)
	}
	ckpt, err := mgr.Workspace().GitCheckpoint(ctx, wire.HostWorkspaceCheckpointParams{Dir: "/wt/1", Message: "m"})
	if err != nil || !ckpt.Reused {
		t.Fatalf("GitCheckpoint: %+v err=%v", ckpt, err)
	}
	patch, err := native.ExportPatch(ctx, "/wt/1", "HEAD", 4096)
	if err != nil || patch.Patch != "diff-data" || len(patch.SHA256) != 64 {
		t.Fatalf("ExportPatch: %+v err=%v", patch, err)
	}

	res1, err := mgr.ExecStage(ctx, StageExecRequest{
		FactoryID:    "f1",
		RunID:        "r1",
		StageRunID:   "sr1",
		WorkspaceDir: "/wt/1",
		Prompt:       "implement feature",
	})
	if err != nil {
		t.Fatalf("ExecStage new: %v", err)
	}
	if res1.Output != "hello world" || res1.LastSeq != 3 || res1.InputTokens != 100 || res1.CachedInputTokens != 10 || sendTurnCount != 1 {
		t.Fatalf("unexpected ExecStage result: %+v sendTurns=%d", res1, sendTurnCount)
	}
	if err := st.FlushLane1(ctx); err != nil {
		t.Fatalf("FlushLane1: %v", err)
	}
	var durableSeq int64
	if err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(rctx, `SELECT last_durable_seq FROM stage_runs WHERE id = 'sr1'`).Scan(&durableSeq)
	}); err != nil {
		t.Fatalf("read last_durable_seq: %v", err)
	}
	if durableSeq != 3 {
		t.Fatalf("last_durable_seq = %d, want 3", durableSeq)
	}

	res2, err := mgr.ExecStage(ctx, StageExecRequest{
		FactoryID:    "f1",
		RunID:        "r1",
		StageRunID:   "sr1",
		SessionID:    "sess-1",
		AfterSeq:     3,
		WorkspaceDir: "/wt/1",
	})
	if err != nil {
		t.Fatalf("ExecStage reattach: %v", err)
	}
	if !res2.Reattached || res2.Output != "reattached-ok" || res2.LastSeq != 5 || sendTurnCount != 1 {
		t.Fatalf("unexpected reattach result: %+v sendTurns=%d", res2, sendTurnCount)
	}

	rawLogs, _, _, err := logs.Tail("f1", "sr1", 0, 64*1024)
	if err != nil {
		t.Fatalf("logs.Tail: %v", err)
	}
	if strings.Contains(string(rawLogs), "duplicate") || strings.Contains(string(rawLogs), `"dup"`) {
		t.Fatalf("duplicate seq event leaked into Tier 2 log: %s", string(rawLogs))
	}
	if !strings.Contains(string(rawLogs), "hello ") || !strings.Contains(string(rawLogs), "reattached-") {
		t.Fatalf("expected Tier 2 log entries missing: %s", string(rawLogs))
	}

	cancelCalls := 0
	var detachNative *NativeHostRunner
	detachPeer := &mockHostPeer{
		handler: func(_ context.Context, method string, _ any, out any) error {
			switch method {
			case wire.MethodHostAgentOpenOrReattach:
				*out.(*wire.HostAgentOpenResult) = wire.HostAgentOpenResult{SessionID: "sess-detach", LastSeq: 1, PID: 99}
			case wire.MethodHostAgentSendTurn:
				*out.(*wire.HostAgentSendTurnResult) = wire.HostAgentSendTurnResult{TurnID: "t2", Accepted: true}
			case wire.MethodHostAgentCancel:
				cancelCalls++
			}
			return nil
		},
	}
	detachNative = NewNativeHostRunner(NativeHostOptions{Peer: detachPeer, Store: st, Logs: logs})
	detachCtx, detachCancel := context.WithCancelCause(ctx)
	var gotSession string
	var gotSeq int64
	detachRes, detachErr := detachNative.ExecStage(detachCtx, StageExecRequest{
		FactoryID:    "f1",
		StageRunID:   "sr1",
		WorkspaceDir: "/wt/1",
		Prompt:       "long task",
		OnSession: func(sid string, seq int64) {
			gotSession = sid
			gotSeq = seq
			detachCancel(ErrDetaching)
		},
	})
	if !errors.Is(detachErr, ErrDetaching) {
		t.Fatalf("expected ErrDetaching, got %v", detachErr)
	}
	if gotSession != "sess-detach" || gotSeq != 1 || detachRes.SessionID != "sess-detach" {
		t.Fatalf("unexpected OnSession/detach result: sid=%q seq=%d res=%+v", gotSession, gotSeq, detachRes)
	}
	if cancelCalls != 0 {
		t.Fatalf("ErrDetaching must not call host.agent.cancel, got %d calls", cancelCalls)
	}
}

func TestExternalRunnerDiscoveryAndSubprocessLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	dataDir := t.TempDir()
	runnersDir := filepath.Join(dataDir, "plugins", "factory-runners.d")
	if err := os.MkdirAll(runnersDir, 0o700); err != nil {
		t.Fatalf("mkdir factory-runners.d: %v", err)
	}

	validManifest := RunnerManifest{
		ProtocolVersion: RunnerProtocolVersion,
		ID:              "stub-docker",
		DisplayName:     "Stub Docker",
		SandboxTier:     int(TierContainer),
		Command:         exe,
		Args:            []string{"-test.run=^TestHelperRunnerProcess$"},
		Env:             map[string]string{"GO_WANT_RUNNERHOST_HELPER": "external_runner"},
		Capabilities:    RunnerCapabilities{PauseResume: true, NetworkPolicy: true, Snapshot: true},
	}
	rawValid, _ := json.Marshal(validManifest)
	if err := os.WriteFile(filepath.Join(runnersDir, "stub-docker.json"), rawValid, 0o600); err != nil {
		t.Fatalf("write valid manifest: %v", err)
	}

	badTraversal := `{"protocol_version":1,"id":"bad-trav","sandbox_tier":3,"command":"../escape.exe"}`
	if err := os.WriteFile(filepath.Join(runnersDir, "bad.json"), []byte(badTraversal), 0o600); err != nil {
		t.Fatalf("write bad manifest: %v", err)
	}
	badTier := `{"protocol_version":1,"id":"bad-tier","sandbox_tier":2,"command":"ok.exe"}`
	if err := os.WriteFile(filepath.Join(runnersDir, "bad-tier.json"), []byte(badTier), 0o600); err != nil {
		t.Fatalf("write bad tier manifest: %v", err)
	}

	logs := store.NewLogStore(filepath.Join(dataDir, "factory"))
	mgr := NewManager(ManagerOptions{Logs: logs})
	defer func() { _ = mgr.Close(context.Background()) }()

	count, discErr := mgr.DiscoverExternalRunners(dataDir)
	if count != 1 || discErr == nil {
		t.Fatalf("DiscoverExternalRunners count=%d err=%v, want count=1 and invalid manifest err", count, discErr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var seenEvents []StreamEvent
	stageRes, err := mgr.ExecStage(ctx, StageExecRequest{
		FactoryID:    "f1",
		StageRunID:   "ext-sr1",
		SandboxTier:  TierContainer,
		WorkspaceDir: dataDir,
		Prompt:       "build-in-container",
		OnEvent: func(ev StreamEvent) {
			seenEvents = append(seenEvents, ev)
		},
	})
	if err != nil {
		t.Fatalf("external ExecStage: %v", err)
	}
	if stageRes.ExitCode != 0 || stageRes.Output != "external-ok:build-in-container" || stageRes.InputTokens != 120 {
		t.Fatalf("unexpected external stageRes: %+v", stageRes)
	}
	if len(seenEvents) != 1 || seenEvents[0].Data != "external-delta:build-in-container" {
		t.Fatalf("unexpected external stream events: %+v", seenEvents)
	}

	rawLogs, _, _, err := logs.Tail("f1", "ext-sr1", 0, 8192)
	if err != nil || !strings.Contains(string(rawLogs), "external-delta:build-in-container") {
		t.Fatalf("external stream event not persisted to Tier 2 logs: %q err=%v", string(rawLogs), err)
	}

	shRes, err := mgr.ExecShell(ctx, ShellExecRequest{
		RunnerID: "stub-docker",
		EnvID:    stageRes.SessionID,
		Command:  "go test ./...",
	})
	if err != nil || shRes.Stdout != "shell:go test ./..." {
		t.Fatalf("external ExecShell: %+v err=%v", shRes, err)
	}

	extRunner, err := mgr.Resolve("stub-docker", TierContainer)
	if err != nil {
		t.Fatalf("Resolve stub-docker: %v", err)
	}
	snapID, err := extRunner.PauseEnv(ctx, stageRes.SessionID, "waiting_human")
	if err != nil || snapID != "snap-1" {
		t.Fatalf("PauseEnv: snap=%q err=%v", snapID, err)
	}
	if err := extRunner.ResumeEnv(ctx, stageRes.SessionID, snapID); err != nil {
		t.Fatalf("ResumeEnv: %v", err)
	}
	patch, err := extRunner.ExportPatch(ctx, stageRes.SessionID, "HEAD", 4096)
	if err != nil || patch.SHA256 != "deadbeef" {
		t.Fatalf("ExportPatch: %+v err=%v", patch, err)
	}
	if err := mgr.DestroyEnv(ctx, "stub-docker", TierContainer, stageRes.SessionID, true); err != nil {
		t.Fatalf("DestroyEnv: %v", err)
	}

	incompatManifest := validManifest
	incompatManifest.ID = "bad-compat"
	incompatManifest.Env = map[string]string{
		"GO_WANT_RUNNERHOST_HELPER": "external_runner",
		"RUNNERHOST_COMPATIBLE":     "false",
	}
	incompat := NewExternalRunner(incompatManifest, ExternalRunnerOptions{})
	defer func() { _ = incompat.Close(ctx) }()
	_, err = incompat.ExecStage(ctx, StageExecRequest{WorkspaceDir: dataDir, Prompt: "fail"})
	if !errors.Is(err, ErrIncompatibleRunner) {
		t.Fatalf("expected ErrIncompatibleRunner, got %v", err)
	}
}
