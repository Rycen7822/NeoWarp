package runnerhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

// DefaultHeartbeatThrottle caps Lane1 last_output_at_ms heartbeat writes to once per 60s.
const DefaultHeartbeatThrottle = 60 * time.Second

// NativeHostOptions configures the built-in Tier 1-2 NativeHostRunner.
type NativeHostOptions struct {
	Peer              RPCCaller
	Store             *store.Store
	Logs              *store.LogStore
	LocalShell        *LocalCommandRunner
	HeartbeatInterval time.Duration
}

type agentEventSub struct {
	ch   chan wire.HostAgentEventNotification
	done chan struct{}
}

// NativeHostRunner delegates workspace and agent execution to neowarpd via reverse-RPC.
type NativeHostRunner struct {
	mu                sync.Mutex
	peer              RPCCaller
	st                *store.Store
	logs              *store.LogStore
	localShell        *LocalCommandRunner
	heartbeatInterval time.Duration
	subs              map[string]*agentEventSub
}

// NewNativeHostRunner creates the built-in Tier 1-2 NativeHostRunner.
func NewNativeHostRunner(opts NativeHostOptions) *NativeHostRunner {
	shell := opts.LocalShell
	if shell == nil {
		shell = NewLocalCommandRunner()
	}
	hb := opts.HeartbeatInterval
	if hb <= 0 {
		hb = DefaultHeartbeatThrottle
	}
	logs := opts.Logs
	if logs == nil && opts.Store != nil {
		logs = store.NewLogStore(opts.Store.DataDir())
	}
	return &NativeHostRunner{
		peer:              opts.Peer,
		st:                opts.Store,
		logs:              logs,
		localShell:        shell,
		heartbeatInterval: hb,
		subs:              make(map[string]*agentEventSub),
	}
}

// ID returns the built-in runner identifier.
func (r *NativeHostRunner) ID() string {
	return "native_host"
}

// Tier returns TierWorktree (Tier 2).
func (r *NativeHostRunner) Tier() SandboxTier {
	return TierWorktree
}

// SetPeer attaches or replaces the reverse-RPC peer connected to neowarpd.
func (r *NativeHostRunner) SetPeer(peer RPCCaller) {
	r.mu.Lock()
	r.peer = peer
	r.mu.Unlock()
}

// SetStore attaches or replaces the SQLite control store and Tier 2 LogStore.
func (r *NativeHostRunner) SetStore(st *store.Store, logs *store.LogStore) {
	if logs == nil && st != nil {
		logs = store.NewLogStore(st.DataDir())
	}
	r.mu.Lock()
	r.st = st
	r.logs = logs
	r.mu.Unlock()
}

// PrepareWorktree invokes host.workspace.worktree_prepare on neowarpd.
func (r *NativeHostRunner) PrepareWorktree(
	ctx context.Context,
	params wire.HostWorkspacePrepareParams,
) (wire.HostWorkspacePrepareResult, error) {
	peer, err := r.requirePeer()
	if err != nil {
		return wire.HostWorkspacePrepareResult{}, err
	}
	var res wire.HostWorkspacePrepareResult
	err = peer.Call(ctx, wire.MethodHostWorkspacePrepare, params, &res)
	return res, err
}

// CleanupWorktree invokes host.workspace.worktree_cleanup on neowarpd.
func (r *NativeHostRunner) CleanupWorktree(
	ctx context.Context,
	params wire.HostWorkspaceCleanupParams,
) (wire.HostWorkspaceCleanupResult, error) {
	peer, err := r.requirePeer()
	if err != nil {
		return wire.HostWorkspaceCleanupResult{}, err
	}
	var res wire.HostWorkspaceCleanupResult
	err = peer.Call(ctx, wire.MethodHostWorkspaceCleanup, params, &res)
	return res, err
}

// GitStatus invokes host.workspace.git_status on neowarpd.
func (r *NativeHostRunner) GitStatus(
	ctx context.Context,
	params wire.HostWorkspaceGitStatusParams,
) (wire.HostWorkspaceGitStatusResult, error) {
	peer, err := r.requirePeer()
	if err != nil {
		return wire.HostWorkspaceGitStatusResult{}, err
	}
	var res wire.HostWorkspaceGitStatusResult
	err = peer.Call(ctx, wire.MethodHostWorkspaceGitStatus, params, &res)
	return res, err
}

// GitDiff invokes host.workspace.git_diff on neowarpd.
func (r *NativeHostRunner) GitDiff(
	ctx context.Context,
	params wire.HostWorkspaceGitDiffParams,
) (wire.HostWorkspaceGitDiffResult, error) {
	peer, err := r.requirePeer()
	if err != nil {
		return wire.HostWorkspaceGitDiffResult{}, err
	}
	var res wire.HostWorkspaceGitDiffResult
	err = peer.Call(ctx, wire.MethodHostWorkspaceGitDiff, params, &res)
	return res, err
}

// GitCheckpoint invokes host.workspace.git_checkpoint on neowarpd.
func (r *NativeHostRunner) GitCheckpoint(
	ctx context.Context,
	params wire.HostWorkspaceCheckpointParams,
) (wire.HostWorkspaceCheckpointResult, error) {
	peer, err := r.requirePeer()
	if err != nil {
		return wire.HostWorkspaceCheckpointResult{}, err
	}
	var res wire.HostWorkspaceCheckpointResult
	err = peer.Call(ctx, wire.MethodHostWorkspaceCheckpoint, params, &res)
	return res, err
}

// HandleHostAgentEvent routes an inbound host.agent.event notification to its waiting ExecStage.
func (r *NativeHostRunner) HandleHostAgentEvent(ev wire.HostAgentEventNotification) {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return
	}
	r.mu.Lock()
	sub := r.subs[sid]
	r.mu.Unlock()
	if sub == nil {
		return
	}
	select {
	case sub.ch <- ev:
	case <-sub.done:
	}
}

// ExecStage opens or reattaches a host agent session, streams deltas to Tier 2 logs, and awaits completion.
func (r *NativeHostRunner) ExecStage(ctx context.Context, req StageExecRequest) (StageExecResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	peer, err := r.requirePeer()
	if err != nil {
		return StageExecResult{}, err
	}

	execCtx := ctx
	var cancel context.CancelFunc
	if req.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	sub := &agentEventSub{
		ch:   make(chan wire.HostAgentEventNotification, 256),
		done: make(chan struct{}),
	}
	registeredID := strings.TrimSpace(req.SessionID)
	if registeredID != "" {
		r.registerSub(registeredID, sub)
	}
	defer func() {
		close(sub.done)
		r.unregisterSub(registeredID, sub)
	}()

	var openRes wire.HostAgentOpenResult
	err = peer.Call(execCtx, wire.MethodHostAgentOpenOrReattach, wire.HostAgentOpenParams{
		SessionID:    registeredID,
		WorkspaceDir: req.WorkspaceDir,
		Harness:      req.Harness,
		Model:        req.Model,
		AfterSeq:     req.AfterSeq,
		Env:          req.Env,
		ReadOnly:     req.ReadOnly,
	}, &openRes)
	if err != nil {
		return StageExecResult{}, fmt.Errorf("runnerhost: host.agent.open_or_reattach: %w", err)
	}

	sessionID := strings.TrimSpace(openRes.SessionID)
	if sessionID == "" {
		sessionID = registeredID
	}
	if sessionID == "" {
		return StageExecResult{}, errors.New("runnerhost: host.agent.open_or_reattach returned empty session_id")
	}
	if sessionID != registeredID {
		r.unregisterSub(registeredID, sub)
		registeredID = sessionID
		r.registerSub(registeredID, sub)
	}
	if req.OnSession != nil {
		req.OnSession(sessionID, max(req.AfterSeq, openRes.LastSeq))
	}
	if isDetachingCtx(execCtx, ctx) {
		return StageExecResult{
			SessionID:  sessionID,
			Reattached: openRes.Reattached,
			LastSeq:    max(req.AfterSeq, openRes.LastSeq),
			PID:        openRes.PID,
		}, ErrDetaching
	}

	shouldSendTurn := !openRes.Reattached || strings.TrimSpace(req.Prompt) != ""
	if shouldSendTurn && strings.TrimSpace(req.Prompt) != "" {
		meta := map[string]any{}
		if req.FactoryID != "" {
			meta["factory_id"] = req.FactoryID
		}
		if req.RunID != "" {
			meta["run_id"] = req.RunID
		}
		if req.StageRunID != "" {
			meta["stage_run_id"] = req.StageRunID
		}
		var turnRes wire.HostAgentSendTurnResult
		err = peer.Call(execCtx, wire.MethodHostAgentSendTurn, wire.HostAgentSendTurnParams{
			SessionID:    sessionID,
			Prompt:       req.Prompt,
			SystemPrompt: req.SystemPrompt,
			Metadata:     meta,
		}, &turnRes)
		if err != nil {
			res := StageExecResult{
				SessionID:  sessionID,
				Reattached: openRes.Reattached,
				LastSeq:    max(req.AfterSeq, openRes.LastSeq),
				PID:        openRes.PID,
			}
			if isDetachingCtx(execCtx, ctx) {
				return res, ErrDetaching
			}
			return res, fmt.Errorf("runnerhost: host.agent.send_turn: %w", err)
		}
	}

	return r.consumeAgentStream(execCtx, ctx, req, sessionID, openRes, sub)
}

// ExecShell executes bounded L1 shell commands via LocalCommandRunner.
func (r *NativeHostRunner) ExecShell(ctx context.Context, req ShellExecRequest) (ShellExecResult, error) {
	return r.localShell.ExecShell(ctx, req)
}

// CancelStage invokes host.agent.cancel on neowarpd for sessionID.
func (r *NativeHostRunner) CancelStage(ctx context.Context, sessionID, reason string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	peer, err := r.requirePeer()
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var res wire.HostAgentCancelResult
	return peer.Call(ctx, wire.MethodHostAgentCancel, wire.HostAgentCancelParams{
		SessionID: sessionID,
		Reason:    reason,
	}, &res)
}

// PauseEnv is a no-op for Tier 1-2 host-managed worktrees.
func (r *NativeHostRunner) PauseEnv(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

// ResumeEnv is a no-op for Tier 1-2 host-managed worktrees.
func (r *NativeHostRunner) ResumeEnv(_ context.Context, _, _ string) error {
	return nil
}

// ExportPatch delegates diff extraction to host.workspace.git_diff and computes its SHA-256.
func (r *NativeHostRunner) ExportPatch(ctx context.Context, envID, baseRef string, maxBytes int) (PatchExport, error) {
	diffRes, err := r.GitDiff(ctx, wire.HostWorkspaceGitDiffParams{
		Dir:      envID,
		BaseRef:  baseRef,
		MaxBytes: maxBytes,
	})
	if err != nil {
		return PatchExport{}, err
	}
	sum := sha256.Sum256([]byte(diffRes.Diff))
	return PatchExport{
		Patch:     diffRes.Diff,
		SHA256:    hex.EncodeToString(sum[:]),
		Truncated: diffRes.Truncated,
	}, nil
}

// DestroyEnv is a no-op for Tier 1-2 runners (worktree cleanup uses CleanupWorktree).
func (r *NativeHostRunner) DestroyEnv(_ context.Context, _ string, _ bool) error {
	return nil
}

// Close releases in-memory subscriber tracking cleanly.
func (r *NativeHostRunner) Close(_ context.Context) error {
	r.mu.Lock()
	clear(r.subs)
	r.mu.Unlock()
	return nil
}

type agentUsagePayload struct {
	InputTokens       int64 `json:"input_tokens,omitempty"`
	OutputTokens      int64 `json:"output_tokens,omitempty"`
	CacheReadTokens   int64 `json:"cache_read_tokens,omitempty"`
	CachedInputTokens int64 `json:"cached_input_tokens,omitempty"`
}

type agentDonePayload struct {
	Output            string             `json:"output,omitempty"`
	Detail            string             `json:"detail,omitempty"`
	IsError           bool               `json:"is_error,omitempty"`
	ExitCode          *int               `json:"exit_code,omitempty"`
	InputTokens       int64              `json:"input_tokens,omitempty"`
	OutputTokens      int64              `json:"output_tokens,omitempty"`
	CachedInputTokens int64              `json:"cached_input_tokens,omitempty"`
	Usage             *agentUsagePayload `json:"usage,omitempty"`
	Error             string             `json:"error,omitempty"`
}

func (p agentDonePayload) mergeTokens(in, out, cached *int64) {
	if p.InputTokens > 0 {
		*in = max(*in, p.InputTokens)
	}
	if p.OutputTokens > 0 {
		*out = max(*out, p.OutputTokens)
	}
	if p.CachedInputTokens > 0 {
		*cached = max(*cached, p.CachedInputTokens)
	}
	if p.Usage != nil {
		if p.Usage.InputTokens > 0 {
			*in = max(*in, p.Usage.InputTokens)
		}
		if p.Usage.OutputTokens > 0 {
			*out = max(*out, p.Usage.OutputTokens)
		}
		c := max(p.Usage.CachedInputTokens, p.Usage.CacheReadTokens)
		if c > 0 {
			*cached = max(*cached, c)
		}
	}
}

func (r *NativeHostRunner) consumeAgentStream(
	execCtx context.Context,
	parentCtx context.Context,
	req StageExecRequest,
	sessionID string,
	openRes wire.HostAgentOpenResult,
	sub *agentEventSub,
) (StageExecResult, error) {
	r.mu.Lock()
	st := r.st
	logs := r.logs
	hbInterval := r.heartbeatInterval
	r.mu.Unlock()

	logAppender := openStageLogAppender(logs, req.FactoryID, req.StageRunID)
	if logAppender != nil {
		defer func() { _ = logAppender.Close() }()
	}

	lastSeq := req.AfterSeq
	if openRes.Reattached && lastSeq < 0 {
		lastSeq = -1
	}
	var (
		outputBuf    strings.Builder
		totalBytes   int64
		inTokens     int64
		outTokens    int64
		cachedTokens int64
		lastHBTime   time.Time
		hasSentHB    bool
		lastStream   = "stdout"
	)

	emitHeartbeat := func(force bool, stream string, tsMS int64) {
		if st == nil || req.FactoryID == "" || req.StageRunID == "" {
			return
		}
		now := time.Now()
		if !force && hasSentHB && now.Sub(lastHBTime) < hbInterval {
			return
		}
		if tsMS <= 0 {
			tsMS = model.NowMS()
		}
		hasSentHB = true
		lastHBTime = now
		_ = st.EnqueueHeartbeat(store.HeartbeatUpdate{
			FactoryID:        req.FactoryID,
			RunID:            req.StageRunID,
			LastOutputAtMS:   tsMS,
			LastOutputSeq:    max(lastSeq, 0),
			LastOutputStream: stream,
			LastOutputBytes:  totalBytes,
			LastDurableSeq:   lastSeq,
		})
	}

	for {
		select {
		case <-execCtx.Done():
			if isDetachingCtx(execCtx, parentCtx) {
				emitHeartbeat(true, lastStream, model.NowMS())
				return StageExecResult{
					SessionID:         sessionID,
					Reattached:        openRes.Reattached,
					ExitCode:          0,
					Output:            outputBuf.String(),
					LastSeq:           lastSeq,
					PID:               openRes.PID,
					InputTokens:       inTokens,
					OutputTokens:      outTokens,
					CachedInputTokens: cachedTokens,
				}, ErrDetaching
			}
			timedOut := errors.Is(execCtx.Err(), context.DeadlineExceeded) && parentCtx.Err() == nil
			cancelReason := "cancelled"
			if timedOut {
				cancelReason = "timeout"
			}
			cancelCtx, cancelFn := context.WithTimeout(context.Background(), 2*time.Second)
			_ = r.CancelStage(cancelCtx, sessionID, cancelReason)
			cancelFn()
			emitHeartbeat(true, lastStream, model.NowMS())
			res := StageExecResult{
				SessionID:  sessionID,
				Reattached: openRes.Reattached,
				ExitCode:   -1,
				Output:     outputBuf.String(),
				LastSeq:    lastSeq,
				PID:        openRes.PID,
				TimedOut:   timedOut,
			}
			if timedOut {
				return res, nil
			}
			return res, execCtx.Err()

		case ev := <-sub.ch:
			if ev.Seq > 0 && ev.Seq <= lastSeq {
				continue
			}
			if ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
			tsMS := ev.TimestampMs
			if tsMS <= 0 {
				tsMS = model.NowMS()
			}
			kind := strings.ToLower(strings.TrimSpace(ev.Kind))
			stream := classifyEventStream(kind)
			lastStream = stream

			streamEv := StreamEvent{
				StageRunID:  req.StageRunID,
				SessionID:   sessionID,
				Seq:         ev.Seq,
				Stream:      stream,
				Kind:        kind,
				Data:        ev.Text,
				Payload:     ev.Payload,
				TimestampMS: tsMS,
			}
			if off, logged, attempted := appendStageStreamEvent(logAppender, logs, req.FactoryID, req.StageRunID, streamEv); attempted {
				if logged {
					totalBytes = off
				}
			} else {
				totalBytes += int64(len(ev.Text) + len(ev.Payload))
			}

			if req.OnEvent != nil {
				req.OnEvent(streamEv)
			}

			switch kind {
			case "text_delta", "delta", "output", "assistant", "text", "stdout":
				if ev.Text != "" {
					outputBuf.WriteString(ev.Text)
				}
				emitHeartbeat(false, stream, tsMS)
			case "usage":
				var usage agentDonePayload
				if len(ev.Payload) > 0 {
					_ = json.Unmarshal(ev.Payload, &usage)
					usage.mergeTokens(&inTokens, &outTokens, &cachedTokens)
				}
				emitHeartbeat(false, "system", tsMS)
			case "done", "completed", "turn_completed", "turn.completed":
				var done agentDonePayload
				if len(ev.Payload) > 0 {
					_ = json.Unmarshal(ev.Payload, &done)
					done.mergeTokens(&inTokens, &outTokens, &cachedTokens)
				}
				if ev.Text != "" {
					outputBuf.WriteString(ev.Text)
				}
				outText := outputBuf.String()
				if strings.TrimSpace(outText) == "" && done.Output != "" {
					outText = done.Output
				}
				exitCode := 0
				if done.ExitCode != nil {
					exitCode = *done.ExitCode
				} else if done.IsError {
					exitCode = 1
				}
				emitHeartbeat(true, stream, tsMS)
				return StageExecResult{
					SessionID:         sessionID,
					Reattached:        openRes.Reattached,
					ExitCode:          exitCode,
					Output:            outText,
					LastSeq:           lastSeq,
					PID:               openRes.PID,
					InputTokens:       inTokens,
					OutputTokens:      outTokens,
					CachedInputTokens: cachedTokens,
				}, nil
			case "error", "failed", "turn_failed", "turn.failed", "session_lost":
				var done agentDonePayload
				if len(ev.Payload) > 0 {
					_ = json.Unmarshal(ev.Payload, &done)
					done.mergeTokens(&inTokens, &outTokens, &cachedTokens)
				}
				if ev.Text != "" {
					outputBuf.WriteString(ev.Text)
				}
				exitCode := 1
				if done.ExitCode != nil && *done.ExitCode != 0 {
					exitCode = *done.ExitCode
				}
				emitHeartbeat(true, "stderr", tsMS)
				errMsg := strings.TrimSpace(done.Error)
				if errMsg == "" {
					errMsg = strings.TrimSpace(done.Detail)
				}
				if errMsg == "" {
					errMsg = strings.TrimSpace(ev.Text)
				}
				if errMsg == "" && kind == "session_lost" {
					errMsg = "agent session lost"
				}
				res := StageExecResult{
					SessionID:         sessionID,
					Reattached:        openRes.Reattached,
					ExitCode:          exitCode,
					Output:            outputBuf.String(),
					LastSeq:           lastSeq,
					PID:               openRes.PID,
					InputTokens:       inTokens,
					OutputTokens:      outTokens,
					CachedInputTokens: cachedTokens,
				}
				if errMsg != "" {
					return res, errors.New(errMsg)
				}
				return res, nil
			case "cancelled", "interrupted":
				emitHeartbeat(true, "system", tsMS)
				return StageExecResult{
					SessionID:  sessionID,
					Reattached: openRes.Reattached,
					ExitCode:   -1,
					Output:     outputBuf.String(),
					LastSeq:    lastSeq,
					PID:        openRes.PID,
				}, context.Canceled
			default:
				emitHeartbeat(false, stream, tsMS)
			}
		}
	}
}

func (r *NativeHostRunner) requirePeer() (RPCCaller, error) {
	r.mu.Lock()
	peer := r.peer
	r.mu.Unlock()
	if peer == nil {
		return nil, ErrNoHostPeer
	}
	return peer, nil
}

func (r *NativeHostRunner) registerSub(sessionID string, sub *agentEventSub) {
	if sessionID == "" {
		return
	}
	r.mu.Lock()
	r.subs[sessionID] = sub
	r.mu.Unlock()
}

func (r *NativeHostRunner) unregisterSub(sessionID string, sub *agentEventSub) {
	if sessionID == "" {
		return
	}
	r.mu.Lock()
	if cur, ok := r.subs[sessionID]; ok && cur == sub {
		delete(r.subs, sessionID)
	}
	r.mu.Unlock()
}

func isDetachingCtx(a, b context.Context) bool {
	return errors.Is(context.Cause(a), ErrDetaching) || errors.Is(context.Cause(b), ErrDetaching)
}

func classifyEventStream(kind string) string {
	switch kind {
	case "stderr", "error", "failed", "turn_failed", "turn.failed":
		return "stderr"
	case "status", "system", "done", "completed", "turn_completed", "turn.completed", "cancelled", "interrupted":
		return "system"
	default:
		return "stdout"
	}
}

func openStageLogAppender(logs *store.LogStore, factoryID, stageRunID string) *store.LogAppender {
	if logs == nil || factoryID == "" || stageRunID == "" {
		return nil
	}
	app, err := logs.OpenAppender(factoryID, stageRunID)
	if err != nil {
		return nil
	}
	return app
}

func appendStageStreamEvent(
	appender *store.LogAppender,
	logs *store.LogStore,
	factoryID, stageRunID string,
	ev StreamEvent,
) (int64, bool, bool) {
	if appender == nil && (logs == nil || factoryID == "" || stageRunID == "") {
		return 0, false, false
	}
	encoded, err := json.Marshal(ev)
	if err != nil {
		return 0, false, true
	}
	var off int64
	if appender != nil {
		off, err = appender.Append(encoded)
	} else {
		off, err = logs.Append(factoryID, stageRunID, encoded)
	}
	return off, err == nil, true
}
