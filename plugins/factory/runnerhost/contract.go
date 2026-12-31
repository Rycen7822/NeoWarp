// Package runnerhost provides the unified Runner abstraction, Tier 1-2 NativeHostRunner
// and LocalCommandRunner, and the Tier 3-5 factoryrunner.v1 external plugin supervisor.
package runnerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

// SandboxTier classifies runner isolation strength from Tier 1 (local repo) to Tier 5 (microVM).
type SandboxTier int

const (
	TierLocalRepo SandboxTier = 1
	TierWorktree  SandboxTier = 2
	TierContainer SandboxTier = 3
	TierCloud     SandboxTier = 4
	TierMicroVM   SandboxTier = 5
)

// Sentinel errors returned by runnerhost components.
var (
	ErrRunnerNotFound       = errors.New("runnerhost: runner not found")
	ErrUnsupportedOperation = errors.New("runnerhost: operation not supported by runner")
	ErrInvalidManifest      = errors.New("runnerhost: invalid runner manifest")
	ErrIncompatibleRunner   = errors.New("runnerhost: incompatible external runner")
	ErrNoHostPeer           = errors.New("runnerhost: host reverse-RPC peer is not attached")
	ErrDetaching            = errors.New("runnerhost: detaching without cancelling live agent")
)

// RPCCaller abstracts wire.Peer outbound JSON-RPC calls and notifications for testability.
type RPCCaller interface {
	Call(ctx context.Context, method string, params any, out any) error
	Notify(method string, params any) error
}

// WorkspaceBridge delegates isolated Git worktree and checkpoint operations to the host.
type WorkspaceBridge interface {
	PrepareWorktree(ctx context.Context, params wire.HostWorkspacePrepareParams) (wire.HostWorkspacePrepareResult, error)
	CleanupWorktree(ctx context.Context, params wire.HostWorkspaceCleanupParams) (wire.HostWorkspaceCleanupResult, error)
	GitStatus(ctx context.Context, params wire.HostWorkspaceGitStatusParams) (wire.HostWorkspaceGitStatusResult, error)
	GitDiff(ctx context.Context, params wire.HostWorkspaceGitDiffParams) (wire.HostWorkspaceGitDiffResult, error)
	GitCheckpoint(ctx context.Context, params wire.HostWorkspaceCheckpointParams) (wire.HostWorkspaceCheckpointResult, error)
}

// NetworkPolicy constrains outbound network egress for Tier 3-5 sandboxed environments.
type NetworkPolicy struct {
	Mode         string   `json:"mode"`
	AllowDomains []string `json:"allow_domains,omitempty"`
	AllowCIDRs   []string `json:"allow_cidrs,omitempty"`
}

// StreamEvent represents one incremental log, delta, or status event emitted during execution.
type StreamEvent struct {
	EnvID       string          `json:"env_id,omitempty"`
	StageRunID  string          `json:"stage_run_id,omitempty"`
	SessionID   string          `json:"session_id,omitempty"`
	Seq         int64           `json:"seq"`
	Stream      string          `json:"stream,omitempty"`
	Kind        string          `json:"kind"`
	Data        string          `json:"data,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMS int64           `json:"timestamp_ms,omitempty"`
}

// StageExecRequest describes one agent stage execution or hot-restart reattachment.
type StageExecRequest struct {
	FactoryID     string
	RunID         string
	StageRunID    string
	EnvID         string
	SessionID     string
	WorkspaceDir  string
	Harness       string
	Model         string
	Prompt        string
	SystemPrompt  string
	AfterSeq      int64
	Timeout       time.Duration
	ReadOnly      bool
	Env           map[string]string
	RunnerID      string
	SandboxTier   SandboxTier
	Image         string
	NetworkPolicy *NetworkPolicy
	Config        map[string]any
	OnSession     func(sessionID string, lastSeq int64)
	OnEvent       func(StreamEvent)
}

// StageExecResult summarizes the outcome, replay cursor, and token usage of a stage run.
type StageExecResult struct {
	SessionID         string `json:"session_id,omitempty"`
	Reattached        bool   `json:"reattached,omitempty"`
	ExitCode          int    `json:"exit_code"`
	Output            string `json:"output,omitempty"`
	LastSeq           int64  `json:"last_seq,omitempty"`
	PID               int    `json:"pid,omitempty"`
	InputTokens       int64  `json:"input_tokens,omitempty"`
	OutputTokens      int64  `json:"output_tokens,omitempty"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	TimedOut          bool   `json:"timed_out,omitempty"`
}

// ShellExecRequest describes one bounded L1 shell or command execution.
type ShellExecRequest struct {
	FactoryID      string
	RunID          string
	StageRunID     string
	EnvID          string
	Command        string
	Args           []string
	Shell          bool
	WorkDir        string
	Env            map[string]string
	Timeout        time.Duration
	MaxStderrBytes int
	MaxStdoutBytes int
	RunnerID       string
	SandboxTier    SandboxTier
}

// ShellExecResult reports bounded stdout, 8 KiB stderr ring tail, exit status, and timing.
type ShellExecResult struct {
	ExitCode        int           `json:"exit_code"`
	Stdout          string        `json:"stdout,omitempty"`
	StderrTail      string        `json:"stderr_tail,omitempty"`
	StderrTruncated bool          `json:"stderr_truncated,omitempty"`
	TimedOut        bool          `json:"timed_out,omitempty"`
	Duration        time.Duration `json:"duration"`
	PID             int           `json:"pid,omitempty"`
}

// PatchExport holds an offline diff bundle extracted from a sandbox environment.
type PatchExport struct {
	Patch     string `json:"patch"`
	BaseSHA   string `json:"base_sha,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// RunHandle tracks an asynchronous stage execution with cancellation and join support.
type RunHandle interface {
	SessionID() string
	PID() int
	Wait(ctx context.Context) (StageExecResult, error)
	Cancel(ctx context.Context, reason string) error
}

// Runner abstracts native host/local execution (Tier 1-2) and external sandboxes (Tier 3-5).
type Runner interface {
	ID() string
	Tier() SandboxTier
	ExecStage(ctx context.Context, req StageExecRequest) (StageExecResult, error)
	ExecShell(ctx context.Context, req ShellExecRequest) (ShellExecResult, error)
	CancelStage(ctx context.Context, sessionID, reason string) error
	PauseEnv(ctx context.Context, envID, reason string) (string, error)
	ResumeEnv(ctx context.Context, envID, snapshotID string) error
	ExportPatch(ctx context.Context, envID, baseRef string, maxBytes int) (PatchExport, error)
	DestroyEnv(ctx context.Context, envID string, force bool) error
	Close(ctx context.Context) error
}

// ManagerOptions configures the unified RunnerHost Manager.
type ManagerOptions struct {
	Peer              RPCCaller
	Store             *store.Store
	Logs              *store.LogStore
	HeartbeatInterval time.Duration
	DataDir           string
}

// Manager dispatches Tier 1-2 runs to native/local runners and Tier 3-5 to external plugins.
type Manager struct {
	mu       sync.RWMutex
	localCmd *LocalCommandRunner
	native   *NativeHostRunner
	external map[string]*ExternalRunner
	custom   map[string]Runner
	logs     *store.LogStore
}

// NewManager constructs a RunnerHost Manager with built-in Tier 1-2 runners attached.
func NewManager(opts ManagerOptions) *Manager {
	logs := opts.Logs
	if logs == nil && opts.Store != nil {
		logs = store.NewLogStore(opts.Store.DataDir())
	}
	local := NewLocalCommandRunner()
	native := NewNativeHostRunner(NativeHostOptions{
		Peer:              opts.Peer,
		Store:             opts.Store,
		Logs:              logs,
		LocalShell:        local,
		HeartbeatInterval: opts.HeartbeatInterval,
	})
	m := &Manager{
		localCmd: local,
		native:   native,
		external: make(map[string]*ExternalRunner),
		custom:   make(map[string]Runner),
		logs:     logs,
	}
	return m
}

// SetPeer updates the reverse-RPC peer used by the built-in NativeHostRunner.
func (m *Manager) SetPeer(peer RPCCaller) {
	m.native.SetPeer(peer)
}

// SetStore updates the control store and Tier 2 LogStore used for streaming and heartbeats.
func (m *Manager) SetStore(st *store.Store, logs *store.LogStore) {
	if logs == nil && st != nil {
		logs = store.NewLogStore(st.DataDir())
	}
	m.mu.Lock()
	m.logs = logs
	for _, ext := range m.external {
		ext.SetLogStore(logs)
	}
	m.mu.Unlock()
	m.native.SetStore(st, logs)
}

// Native returns the built-in Tier 1-2 NativeHostRunner.
func (m *Manager) Native() *NativeHostRunner {
	return m.native
}

// LocalShell returns the built-in deterministic LocalCommandRunner.
func (m *Manager) LocalShell() *LocalCommandRunner {
	return m.localCmd
}

// Workspace returns the host WorkspaceBridge backed by NativeHostRunner.
func (m *Manager) Workspace() WorkspaceBridge {
	return m.native
}

// RegisterRunner registers a custom or test Runner implementation by its ID.
func (m *Manager) RegisterRunner(r Runner) {
	if r == nil || strings.TrimSpace(r.ID()) == "" {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.ID()))
	m.mu.Lock()
	m.custom[id] = r
	m.mu.Unlock()
}

// DiscoverExternalRunners loads <dataDir>/plugins/factory-runners.d/*.json manifests.
func (m *Manager) DiscoverExternalRunners(dataDir string) (int, error) {
	manifests, err := DiscoverRunnerManifests(dataDir)
	count := 0
	m.mu.Lock()
	logs := m.logs
	for _, mf := range manifests {
		if existing, ok := m.external[mf.ID]; ok {
			_ = existing.Close(context.Background())
		}
		m.external[mf.ID] = NewExternalRunner(mf, ExternalRunnerOptions{Logs: logs})
		count++
	}
	m.mu.Unlock()
	return count, err
}

// ListRunnerIDs returns sorted IDs of all available built-in, custom, and external runners.
func (m *Manager) ListRunnerIDs() []string {
	m.mu.RLock()
	seen := map[string]struct{}{
		m.native.ID():   {},
		m.localCmd.ID(): {},
	}
	for id := range m.custom {
		seen[id] = struct{}{}
	}
	for id := range m.external {
		seen[id] = struct{}{}
	}
	m.mu.RUnlock()
	return slices.Sorted(maps.Keys(seen))
}

// Resolve selects the appropriate Runner for runnerID and desired SandboxTier.
func (m *Manager) Resolve(runnerID string, tier SandboxTier) (Runner, error) {
	id := strings.ToLower(strings.TrimSpace(runnerID))
	m.mu.RLock()
	defer m.mu.RUnlock()

	if id != "" {
		if r, ok := m.custom[id]; ok {
			return r, nil
		}
		if r, ok := m.external[id]; ok {
			return r, nil
		}
		switch id {
		case m.native.ID(), "native", "local", "worktree":
			return m.native, nil
		case m.localCmd.ID(), "shell", "command":
			return m.localCmd, nil
		default:
			return nil, fmt.Errorf("%w: %q", ErrRunnerNotFound, runnerID)
		}
	}

	if tier >= TierContainer {
		var best Runner
		for _, idKey := range slices.Sorted(maps.Keys(m.custom)) {
			r := m.custom[idKey]
			if r.Tier() >= tier && (best == nil || r.Tier() < best.Tier()) {
				best = r
			}
		}
		for _, idKey := range slices.Sorted(maps.Keys(m.external)) {
			r := m.external[idKey]
			if r.Tier() >= tier && (best == nil || r.Tier() < best.Tier()) {
				best = r
			}
		}
		if best != nil {
			return best, nil
		}
		return nil, fmt.Errorf("%w: no external runner satisfies sandbox tier %d", ErrRunnerNotFound, tier)
	}
	return m.native, nil
}

// ExecStage resolves a runner and executes the requested stage.
func (m *Manager) ExecStage(ctx context.Context, req StageExecRequest) (StageExecResult, error) {
	r, err := m.Resolve(req.RunnerID, req.SandboxTier)
	if err != nil {
		return StageExecResult{}, err
	}
	return r.ExecStage(ctx, req)
}

// ExecShell resolves a runner (defaulting to LocalCommandRunner for Tier 1-2) and runs req.
func (m *Manager) ExecShell(ctx context.Context, req ShellExecRequest) (ShellExecResult, error) {
	if strings.TrimSpace(req.RunnerID) == "" && req.SandboxTier < TierContainer {
		return m.localCmd.ExecShell(ctx, req)
	}
	r, err := m.Resolve(req.RunnerID, req.SandboxTier)
	if err != nil {
		return ShellExecResult{}, err
	}
	return r.ExecShell(ctx, req)
}

// CancelStage cancels an active stage session on the resolved runner.
func (m *Manager) CancelStage(ctx context.Context, runnerID string, tier SandboxTier, sessionID, reason string) error {
	r, err := m.Resolve(runnerID, tier)
	if err != nil {
		return err
	}
	return r.CancelStage(ctx, sessionID, reason)
}

// DestroyEnv tears down a sandbox environment on the resolved runner or all external runners.
func (m *Manager) DestroyEnv(ctx context.Context, runnerID string, tier SandboxTier, envID string, force bool) error {
	if strings.TrimSpace(runnerID) != "" || tier >= TierContainer {
		r, err := m.Resolve(runnerID, tier)
		if err != nil {
			return err
		}
		return r.DestroyEnv(ctx, envID, force)
	}
	m.mu.RLock()
	exts := make([]*ExternalRunner, 0, len(m.external))
	for _, ext := range m.external {
		exts = append(exts, ext)
	}
	m.mu.RUnlock()
	var errs []error
	for _, ext := range exts {
		if err := ext.DestroyEnv(ctx, envID, force); err != nil && !errors.Is(err, ErrUnsupportedOperation) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// HandleHostAgentEvent forwards inbound host.agent.event notifications to NativeHostRunner.
func (m *Manager) HandleHostAgentEvent(ev wire.HostAgentEventNotification) {
	m.native.HandleHostAgentEvent(ev)
}

// Close shuts down all built-in and external runner subprocesses cleanly.
func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	exts := make([]*ExternalRunner, 0, len(m.external))
	for k, ext := range m.external {
		exts = append(exts, ext)
		delete(m.external, k)
	}
	customs := make([]Runner, 0, len(m.custom))
	for k, r := range m.custom {
		customs = append(customs, r)
		delete(m.custom, k)
	}
	m.mu.Unlock()

	var errs []error
	if err := m.native.Close(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := m.localCmd.Close(ctx); err != nil {
		errs = append(errs, err)
	}
	for _, ext := range exts {
		if err := ext.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	for _, r := range customs {
		if err := r.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
