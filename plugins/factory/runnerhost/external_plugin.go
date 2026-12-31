package runnerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

const (
	// RunnerProtocolVersion matches protocol/factoryrunnerv1.ProtocolVersion.
	RunnerProtocolVersion = 1
	maxRunnerManifestSize = 1 << 20
	maxRunnerIDLen        = 64

	methodRunnerInitialize        = "runner.initialize"
	methodRunnerPrepareEnv        = "runner.prepare_env"
	methodRunnerExecStage         = "runner.exec_stage"
	methodRunnerExecShell         = "runner.exec_shell"
	methodRunnerPause             = "runner.pause"
	methodRunnerResume            = "runner.resume"
	methodRunnerExportPatch       = "runner.export_patch"
	methodRunnerDestroy           = "runner.destroy"
	methodRunnerShutdown          = "runner.shutdown"
	notificationRunnerStreamEvent = "runner.stream_event"
)

// RunnerCapabilities mirrors protocol/factoryrunnerv1.Capabilities for external runners.
type RunnerCapabilities struct {
	PauseResume   bool `json:"pause_resume,omitempty"`
	NetworkPolicy bool `json:"network_policy,omitempty"`
	SecretLookup  bool `json:"secret_lookup,omitempty"`
	Snapshot      bool `json:"snapshot,omitempty"`
}

// RunnerManifest mirrors protocol/factoryrunnerv1.Manifest loaded from factory-runners.d/*.json.
type RunnerManifest struct {
	ProtocolVersion int                `json:"protocol_version"`
	ID              string             `json:"id"`
	DisplayName     string             `json:"display_name,omitempty"`
	SandboxTier     int                `json:"sandbox_tier"`
	Command         string             `json:"command"`
	Args            []string           `json:"args,omitempty"`
	Env             map[string]string  `json:"env,omitempty"`
	Capabilities    RunnerCapabilities `json:"capabilities,omitempty"`
	SourcePath      string             `json:"-"`
}

type runnerInitParams struct {
	ProtocolVersion int            `json:"protocol_version"`
	Client          string         `json:"client"`
	ClientVersion   string         `json:"client_version,omitempty"`
	Settings        map[string]any `json:"settings,omitempty"`
}

type runnerInitResult struct {
	ProtocolVersion int                `json:"protocol_version"`
	RunnerID        string             `json:"runner_id,omitempty"`
	RunnerVersion   string             `json:"runner_version,omitempty"`
	UpstreamVersion string             `json:"upstream_version,omitempty"`
	Compatible      bool               `json:"compatible"`
	SandboxTier     int                `json:"sandbox_tier"`
	Capabilities    RunnerCapabilities `json:"capabilities,omitempty"`
	Message         string             `json:"message,omitempty"`
}

type runnerPrepareEnvParams struct {
	EnvID         string            `json:"env_id"`
	WorkspaceDir  string            `json:"workspace_dir"`
	Image         string            `json:"image,omitempty"`
	NetworkPolicy *NetworkPolicy    `json:"network_policy,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	ReadOnly      bool              `json:"read_only,omitempty"`
	Config        map[string]any    `json:"config,omitempty"`
}

type runnerPrepareEnvResult struct {
	EnvID       string `json:"env_id"`
	WorkDir     string `json:"work_dir,omitempty"`
	SandboxTier int    `json:"sandbox_tier"`
}

type runnerExecStageParams struct {
	EnvID        string            `json:"env_id"`
	StageRunID   string            `json:"stage_run_id"`
	Harness      string            `json:"harness,omitempty"`
	Model        string            `json:"model,omitempty"`
	Prompt       string            `json:"prompt"`
	SystemPrompt string            `json:"system_prompt,omitempty"`
	TimeoutMs    int               `json:"timeout_ms,omitempty"`
	AfterSeq     int64             `json:"after_seq,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
}

type runnerExecStageResult struct {
	ExitCode          int    `json:"exit_code"`
	Output            string `json:"output,omitempty"`
	LastSeq           int64  `json:"last_seq,omitempty"`
	InputTokens       int64  `json:"input_tokens,omitempty"`
	OutputTokens      int64  `json:"output_tokens,omitempty"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	TimedOut          bool   `json:"timed_out,omitempty"`
}

type runnerExecShellParams struct {
	EnvID          string            `json:"env_id"`
	Command        string            `json:"command"`
	Args           []string          `json:"args,omitempty"`
	WorkDir        string            `json:"work_dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutMs      int               `json:"timeout_ms,omitempty"`
	MaxStderrBytes int               `json:"max_stderr_bytes,omitempty"`
}

type runnerExecShellResult struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout,omitempty"`
	StderrTail      string `json:"stderr_tail,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	DurationMs      int64  `json:"duration_ms,omitempty"`
}

type runnerPauseParams struct {
	EnvID  string `json:"env_id"`
	Reason string `json:"reason,omitempty"`
}

type runnerPauseResult struct {
	Paused     bool   `json:"paused"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

type runnerResumeParams struct {
	EnvID      string `json:"env_id"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

type runnerResumeResult struct {
	Resumed bool `json:"resumed"`
}

type runnerExportPatchParams struct {
	EnvID    string `json:"env_id"`
	BaseRef  string `json:"base_ref,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

type runnerDestroyParams struct {
	EnvID string `json:"env_id"`
	Force bool   `json:"force,omitempty"`
}

type runnerShutdownParams struct {
	Reason    string `json:"reason,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

type runnerStreamNotification struct {
	EnvID       string          `json:"env_id"`
	StageRunID  string          `json:"stage_run_id,omitempty"`
	Seq         int64           `json:"seq"`
	Stream      string          `json:"stream,omitempty"`
	Kind        string          `json:"kind"`
	Data        string          `json:"data,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMs int64           `json:"timestamp_ms,omitempty"`
}

// DiscoverRunnerManifests safely loads <dataDir>/plugins/factory-runners.d/*.json manifests.
func DiscoverRunnerManifests(dataDir string) ([]RunnerManifest, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return nil, nil
	}
	pluginsRoot := filepath.Join(trimmed, "plugins")
	if info, err := os.Lstat(pluginsRoot); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("%w: plugins root is not a regular directory", ErrInvalidManifest)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("runnerhost: stat plugins root: %w", err)
	}

	runnersDir := filepath.Join(pluginsRoot, "factory-runners.d")
	dirInfo, err := os.Lstat(runnersDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("runnerhost: stat factory-runners.d: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, fmt.Errorf("%w: factory-runners.d is not a regular directory", ErrInvalidManifest)
	}

	entries, err := os.ReadDir(runnersDir)
	if err != nil {
		return nil, fmt.Errorf("runnerhost: read factory-runners.d: %w", err)
	}

	byID := make(map[string]RunnerManifest)
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.EqualFold(filepath.Ext(name), ".json") {
			continue
		}
		if !isSafeManifestFilename(name) {
			errs = append(errs, fmt.Errorf("%w: unsafe runner manifest filename %q", ErrInvalidManifest, name))
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			errs = append(errs, fmt.Errorf("%w: symlink manifest %q is forbidden", ErrInvalidManifest, name))
			continue
		}
		if entry.IsDir() {
			continue
		}
		fullPath := filepath.Join(runnersDir, name)
		info, lerr := os.Lstat(fullPath)
		if lerr != nil {
			errs = append(errs, lerr)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			errs = append(errs, fmt.Errorf("%w: symlink manifest %q is forbidden", ErrInvalidManifest, name))
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > maxRunnerManifestSize {
			errs = append(errs, fmt.Errorf("%w: manifest %s exceeds size limit", ErrInvalidManifest, name))
			continue
		}
		raw, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			errs = append(errs, rerr)
			continue
		}
		raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
		var mf RunnerManifest
		if perr := json.Unmarshal(raw, &mf); perr != nil {
			errs = append(errs, fmt.Errorf("%w: parse %s: %v", ErrInvalidManifest, name, perr))
			continue
		}
		mf.SourcePath = fullPath
		norm, verr := NormalizeRunnerManifest(mf)
		if verr != nil {
			errs = append(errs, fmt.Errorf("runnerhost: %s: %w", name, verr))
			continue
		}
		byID[norm.ID] = norm
	}

	ids := slices.Sorted(maps.Keys(byID))
	out := make([]RunnerManifest, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out, errors.Join(errs...)
}

// NormalizeRunnerManifest validates a factoryrunner.v1 manifest against tier and path rules.
func NormalizeRunnerManifest(m RunnerManifest) (RunnerManifest, error) {
	if m.ProtocolVersion != RunnerProtocolVersion {
		return RunnerManifest{}, fmt.Errorf("%w: unsupported protocol_version %d", ErrInvalidManifest, m.ProtocolVersion)
	}
	id := strings.ToLower(strings.TrimSpace(m.ID))
	if !isValidRunnerSlug(id) {
		return RunnerManifest{}, fmt.Errorf("%w: invalid runner id %q", ErrInvalidManifest, m.ID)
	}
	if m.SandboxTier < int(TierContainer) || m.SandboxTier > int(TierMicroVM) {
		return RunnerManifest{}, fmt.Errorf("%w: sandbox_tier %d outside 3..5", ErrInvalidManifest, m.SandboxTier)
	}
	cmd := strings.TrimSpace(m.Command)
	if err := validateRunnerCommandPath(cmd); err != nil {
		return RunnerManifest{}, err
	}
	for _, arg := range m.Args {
		if strings.ContainsRune(arg, '\x00') {
			return RunnerManifest{}, fmt.Errorf("%w: arg contains NUL byte", ErrInvalidManifest)
		}
	}
	var env map[string]string
	if len(m.Env) > 0 {
		env = make(map[string]string, len(m.Env))
		for k, v := range m.Env {
			ck := strings.TrimSpace(k)
			if ck == "" || strings.ContainsAny(ck, "=\x00\r\n") || strings.ContainsRune(v, '\x00') {
				return RunnerManifest{}, fmt.Errorf("%w: invalid env entry %q", ErrInvalidManifest, k)
			}
			env[ck] = v
		}
	}
	display := strings.TrimSpace(m.DisplayName)
	if display == "" {
		display = id
	}
	return RunnerManifest{
		ProtocolVersion: RunnerProtocolVersion,
		ID:              id,
		DisplayName:     display,
		SandboxTier:     m.SandboxTier,
		Command:         cmd,
		Args:            slices.Clone(m.Args),
		Env:             env,
		Capabilities:    m.Capabilities,
		SourcePath:      m.SourcePath,
	}, nil
}

// ExternalRunnerOptions configures an on-demand factoryrunner.v1 subprocess supervisor.
type ExternalRunnerOptions struct {
	Logs           *store.LogStore
	StartupTimeout time.Duration
	Settings       map[string]any
}

type streamListener struct {
	factoryID  string
	stageRunID string
	appender   *store.LogAppender
	cb         func(StreamEvent)
}

type externalProc struct {
	child  managedChild
	stdin  io.WriteCloser
	stdout io.ReadCloser
	peer   *wire.Peer
	done   chan struct{}
}

// ExternalRunner supervises one on-demand Tier 3-5 factoryrunner.v1 subprocess with zero idle polling.
type ExternalRunner struct {
	manifest       RunnerManifest
	startupTimeout time.Duration
	settings       map[string]any

	procMu sync.Mutex
	proc   *externalProc

	mu        sync.Mutex
	logs      *store.LogStore
	listeners map[string]*streamListener
}

// NewExternalRunner constructs an ExternalRunner without launching its subprocess until first use.
func NewExternalRunner(manifest RunnerManifest, opts ExternalRunnerOptions) *ExternalRunner {
	startup := opts.StartupTimeout
	if startup <= 0 {
		startup = 10 * time.Second
	}
	return &ExternalRunner{
		manifest:       manifest,
		startupTimeout: startup,
		settings:       maps.Clone(opts.Settings),
		logs:           opts.Logs,
		listeners:      make(map[string]*streamListener),
	}
}

// ID returns the external runner manifest identifier.
func (r *ExternalRunner) ID() string {
	return r.manifest.ID
}

// Tier returns the external runner's declared SandboxTier (3..5).
func (r *ExternalRunner) Tier() SandboxTier {
	return SandboxTier(r.manifest.SandboxTier)
}

// SetLogStore attaches or updates the Tier 2 LogStore for runner.stream_event persistence.
func (r *ExternalRunner) SetLogStore(logs *store.LogStore) {
	r.mu.Lock()
	r.logs = logs
	r.mu.Unlock()
}

// PrepareEnv ensures the external runner subprocess is initialized and provisions an environment.
func (r *ExternalRunner) PrepareEnv(ctx context.Context, req StageExecRequest) (string, error) {
	peer, err := r.ensureStarted(ctx)
	if err != nil {
		return "", err
	}
	envID := strings.TrimSpace(req.EnvID)
	if envID == "" {
		envID = model.NewUUIDv7()
	}
	var res runnerPrepareEnvResult
	err = peer.Call(ctx, methodRunnerPrepareEnv, runnerPrepareEnvParams{
		EnvID:         envID,
		WorkspaceDir:  req.WorkspaceDir,
		Image:         req.Image,
		NetworkPolicy: req.NetworkPolicy,
		Env:           req.Env,
		ReadOnly:      req.ReadOnly,
		Config:        req.Config,
	}, &res)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(res.EnvID) != "" {
		return res.EnvID, nil
	}
	return envID, nil
}

// ExecStage provisions a sandbox environment when needed and runs runner.exec_stage over stdio JSONL.
func (r *ExternalRunner) ExecStage(ctx context.Context, req StageExecRequest) (StageExecResult, error) {
	peer, err := r.ensureStarted(ctx)
	if err != nil {
		return StageExecResult{}, err
	}
	envID := strings.TrimSpace(req.EnvID)
	if envID == "" {
		envID, err = r.PrepareEnv(ctx, req)
		if err != nil {
			return StageExecResult{}, err
		}
	}

	listenerKey := strings.TrimSpace(req.StageRunID)
	if listenerKey == "" {
		listenerKey = envID
	}
	r.mu.Lock()
	logs := r.logs
	r.mu.Unlock()
	var appender *store.LogAppender
	if logs != nil && req.FactoryID != "" && req.StageRunID != "" {
		if app, aerr := logs.OpenAppender(req.FactoryID, req.StageRunID); aerr == nil {
			appender = app
		}
	}
	listener := &streamListener{
		factoryID:  req.FactoryID,
		stageRunID: req.StageRunID,
		appender:   appender,
		cb:         req.OnEvent,
	}
	r.mu.Lock()
	r.listeners[listenerKey] = listener
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		if cur, ok := r.listeners[listenerKey]; ok && cur == listener {
			delete(r.listeners, listenerKey)
		}
		r.mu.Unlock()
		if appender != nil {
			_ = appender.Close()
		}
	}()

	timeoutMs := 0
	if req.Timeout > 0 {
		timeoutMs = int(req.Timeout / time.Millisecond)
	}
	var res runnerExecStageResult
	err = peer.Call(ctx, methodRunnerExecStage, runnerExecStageParams{
		EnvID:        envID,
		StageRunID:   req.StageRunID,
		Harness:      req.Harness,
		Model:        req.Model,
		Prompt:       req.Prompt,
		SystemPrompt: req.SystemPrompt,
		TimeoutMs:    timeoutMs,
		AfterSeq:     req.AfterSeq,
		Env:          req.Env,
	}, &res)
	if err != nil {
		return StageExecResult{SessionID: envID}, err
	}
	return StageExecResult{
		SessionID:         envID,
		ExitCode:          res.ExitCode,
		Output:            res.Output,
		LastSeq:           res.LastSeq,
		InputTokens:       res.InputTokens,
		OutputTokens:      res.OutputTokens,
		CachedInputTokens: res.CachedInputTokens,
		TimedOut:          res.TimedOut,
	}, nil
}

// ExecShell runs a bounded verification command inside the external runner sandbox.
func (r *ExternalRunner) ExecShell(ctx context.Context, req ShellExecRequest) (ShellExecResult, error) {
	peer, err := r.ensureStarted(ctx)
	if err != nil {
		return ShellExecResult{}, err
	}
	maxStderr := req.MaxStderrBytes
	if maxStderr <= 0 {
		maxStderr = DefaultStderrRingBytes
	}
	timeoutMs := 0
	if req.Timeout > 0 {
		timeoutMs = int(req.Timeout / time.Millisecond)
	}
	var res runnerExecShellResult
	err = peer.Call(ctx, methodRunnerExecShell, runnerExecShellParams{
		EnvID:          req.EnvID,
		Command:        req.Command,
		Args:           req.Args,
		WorkDir:        req.WorkDir,
		Env:            req.Env,
		TimeoutMs:      timeoutMs,
		MaxStderrBytes: maxStderr,
	}, &res)
	if err != nil {
		return ShellExecResult{}, err
	}
	return ShellExecResult{
		ExitCode:        res.ExitCode,
		Stdout:          res.Stdout,
		StderrTail:      res.StderrTail,
		StderrTruncated: res.StderrTruncated,
		TimedOut:        res.TimedOut,
		Duration:        time.Duration(res.DurationMs) * time.Millisecond,
	}, nil
}

// CancelStage tears down the external environment mapped to sessionID.
func (r *ExternalRunner) CancelStage(ctx context.Context, sessionID, _ string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return r.DestroyEnv(ctx, sessionID, true)
}

// PauseEnv suspends a sandbox environment during waiting_human with zero active compute.
func (r *ExternalRunner) PauseEnv(ctx context.Context, envID, reason string) (string, error) {
	peer, err := r.ensureStarted(ctx)
	if err != nil {
		return "", err
	}
	var res runnerPauseResult
	if err := peer.Call(ctx, methodRunnerPause, runnerPauseParams{EnvID: envID, Reason: reason}, &res); err != nil {
		return "", err
	}
	return res.SnapshotID, nil
}

// ResumeEnv restores a previously paused sandbox environment.
func (r *ExternalRunner) ResumeEnv(ctx context.Context, envID, snapshotID string) error {
	peer, err := r.ensureStarted(ctx)
	if err != nil {
		return err
	}
	var res runnerResumeResult
	return peer.Call(ctx, methodRunnerResume, runnerResumeParams{EnvID: envID, SnapshotID: snapshotID}, &res)
}

// ExportPatch extracts an offline patch bundle from the sandbox for host inspection.
func (r *ExternalRunner) ExportPatch(ctx context.Context, envID, baseRef string, maxBytes int) (PatchExport, error) {
	peer, err := r.ensureStarted(ctx)
	if err != nil {
		return PatchExport{}, err
	}
	var res PatchExport
	err = peer.Call(ctx, methodRunnerExportPatch, runnerExportPatchParams{
		EnvID:    envID,
		BaseRef:  baseRef,
		MaxBytes: maxBytes,
	}, &res)
	return res, err
}

// DestroyEnv tears down an external sandbox environment when the subprocess is live.
func (r *ExternalRunner) DestroyEnv(ctx context.Context, envID string, force bool) error {
	r.procMu.Lock()
	proc := r.proc
	r.procMu.Unlock()
	if proc == nil {
		return nil
	}
	return proc.peer.Call(ctx, methodRunnerDestroy, runnerDestroyParams{EnvID: envID, Force: force}, nil)
}

// Close sends runner.shutdown and terminates the external runner subprocess tree cleanly.
func (r *ExternalRunner) Close(ctx context.Context) error {
	r.procMu.Lock()
	proc := r.proc
	r.proc = nil
	r.procMu.Unlock()
	if proc == nil {
		return nil
	}
	shutdownCtx, cancel := context.WithTimeout(ctxOrBg(ctx), time.Second)
	_ = proc.peer.Call(shutdownCtx, methodRunnerShutdown, runnerShutdownParams{Reason: "close", TimeoutMs: 800}, nil)
	cancel()
	_ = proc.peer.Close()
	_ = proc.stdin.Close()
	select {
	case <-proc.done:
	case <-time.After(500 * time.Millisecond):
		_ = proc.child.KillTree()
		<-proc.done
	}
	_ = proc.child.Close()
	return nil
}

func (r *ExternalRunner) ensureStarted(ctx context.Context) (*wire.Peer, error) {
	r.procMu.Lock()
	defer r.procMu.Unlock()

	if r.proc != nil {
		select {
		case <-r.proc.peer.Done():
			_ = r.proc.child.Close()
			r.proc = nil
		default:
			return r.proc.peer, nil
		}
	}

	program, err := resolveRunnerCommandPath(r.manifest)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(program, r.manifest.Args...)
	if len(r.manifest.Env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), r.manifest.Env)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("runnerhost: runner stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("runnerhost: runner stdout pipe: %w", err)
	}
	stderrBuf := NewRingBuffer(4096)
	cmd.Stderr = stderrBuf

	child, err := startManagedCommand(cmd)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("runnerhost: launch external runner %q: %w", r.manifest.ID, err)
	}

	peer := wire.NewPeer(stdout, stdin, nil, wire.PeerOptions{
		Closer:               stdin,
		OnNotification:       r.handleNotification,
		OrderedNotifications: true,
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = peer.Run()
		_ = child.Wait()
	}()

	initCtx, cancel := context.WithTimeout(ctxOrBg(ctx), r.startupTimeout)
	defer cancel()
	var initRes runnerInitResult
	initErr := peer.Call(initCtx, methodRunnerInitialize, runnerInitParams{
		ProtocolVersion: RunnerProtocolVersion,
		Client:          "neowarp-plugin-factory",
		Settings:        r.settings,
	}, &initRes)
	if initErr != nil {
		_ = peer.Close()
		_ = child.KillTree()
		<-done
		_ = child.Close()
		detail := strings.TrimSpace(stderrBuf.String())
		if detail != "" {
			return nil, fmt.Errorf("runnerhost: initialize runner %q: %w (stderr: %s)", r.manifest.ID, initErr, detail)
		}
		return nil, fmt.Errorf("runnerhost: initialize runner %q: %w", r.manifest.ID, initErr)
	}

	if !initRes.Compatible || initRes.ProtocolVersion != RunnerProtocolVersion ||
		initRes.SandboxTier < int(TierContainer) || initRes.SandboxTier > int(TierMicroVM) {
		_ = peer.Close()
		_ = child.KillTree()
		<-done
		_ = child.Close()
		return nil, fmt.Errorf(
			"%w: runner %q compatible=%v proto=%d tier=%d (%s)",
			ErrIncompatibleRunner, r.manifest.ID, initRes.Compatible, initRes.ProtocolVersion, initRes.SandboxTier, initRes.Message,
		)
	}

	r.proc = &externalProc{
		child:  child,
		stdin:  stdin,
		stdout: stdout,
		peer:   peer,
		done:   done,
	}
	return peer, nil
}

func (r *ExternalRunner) handleNotification(_ context.Context, method string, params json.RawMessage) {
	if method != notificationRunnerStreamEvent {
		return
	}
	var note runnerStreamNotification
	if err := json.Unmarshal(params, &note); err != nil {
		return
	}
	ev := StreamEvent{
		EnvID:       note.EnvID,
		StageRunID:  note.StageRunID,
		Seq:         note.Seq,
		Stream:      note.Stream,
		Kind:        note.Kind,
		Data:        note.Data,
		Payload:     note.Payload,
		TimestampMS: note.TimestampMs,
	}
	if ev.TimestampMS <= 0 {
		ev.TimestampMS = model.NowMS()
	}

	r.mu.Lock()
	logs := r.logs
	listener := r.listeners[note.StageRunID]
	if listener == nil {
		listener = r.listeners[note.EnvID]
	}
	r.mu.Unlock()

	if listener != nil {
		if listener.appender != nil {
			if raw, err := json.Marshal(ev); err == nil {
				_, _ = listener.appender.Append(raw)
			}
		} else if logs != nil && listener.factoryID != "" && listener.stageRunID != "" {
			if raw, err := json.Marshal(ev); err == nil {
				_, _ = logs.Append(listener.factoryID, listener.stageRunID, raw)
			}
		}
		if listener.cb != nil {
			listener.cb(ev)
		}
	}
}

func resolveRunnerCommandPath(m RunnerManifest) (string, error) {
	cmd := strings.TrimSpace(m.Command)
	if err := validateRunnerCommandPath(cmd); err != nil {
		return "", err
	}
	if isAbsCmdPath(cmd) || !strings.ContainsAny(cmd, `/\`) {
		return cmd, nil
	}
	if strings.TrimSpace(m.SourcePath) == "" {
		return cmd, nil
	}
	baseDir := filepath.Dir(m.SourcePath)
	rel := filepath.FromSlash(strings.ReplaceAll(cmd, `\`, "/"))
	resolved := filepath.Join(baseDir, rel)
	if !isWithinBaseDir(baseDir, resolved) {
		return "", fmt.Errorf("%w: relative runner command %q escapes manifest directory", ErrInvalidManifest, cmd)
	}
	if ok, err := checkRegularRunnerFile(resolved); err != nil {
		return "", err
	} else if ok {
		return resolved, nil
	}
	if strings.EqualFold(filepath.Base(baseDir), "factory-runners.d") {
		pluginsRoot := filepath.Dir(baseDir)
		alt := filepath.Join(pluginsRoot, rel)
		if isWithinBaseDir(pluginsRoot, alt) {
			if ok, err := checkRegularRunnerFile(alt); err != nil {
				return "", err
			} else if ok {
				return alt, nil
			}
		}
	}
	return resolved, nil
}

func checkRegularRunnerFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: runner command target %q must not be a symlink", ErrInvalidManifest, path)
	}
	if info.IsDir() {
		return false, fmt.Errorf("%w: runner command target %q is a directory", ErrInvalidManifest, path)
	}
	return true, nil
}

func validateRunnerCommandPath(cmd string) error {
	if cmd == "" {
		return fmt.Errorf("%w: command is required", ErrInvalidManifest)
	}
	if strings.ContainsAny(cmd, "\x00\r\n") {
		return fmt.Errorf("%w: command contains control characters", ErrInvalidManifest)
	}
	if !isAbsCmdPath(cmd) && hasTraversal(cmd) {
		return fmt.Errorf("%w: relative command %q must not traverse directories", ErrInvalidManifest, cmd)
	}
	return nil
}

func isAbsCmdPath(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	return len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) &&
		p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func hasTraversal(p string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(p, `\`, "/"), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isSafeManifestFilename(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\:`+"\x00") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func isWithinBaseDir(baseDir, candidate string) bool {
	rel, err := filepath.Rel(baseDir, candidate)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func isValidRunnerSlug(s string) bool {
	if len(s) == 0 || len(s) > maxRunnerIDLen || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLower && !isDigit {
			return false
		}
		if !isLower && !isDigit && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func ctxOrBg(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
