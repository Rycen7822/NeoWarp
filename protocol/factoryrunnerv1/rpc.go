package factoryrunnerv1

import "encoding/json"

// JSON-RPC 2.0 method and notification names for the frozen factoryrunner.v1 wire protocol.
const (
	MethodRunnerInitialize        = "runner.initialize"
	MethodRunnerPrepareEnv        = "runner.prepare_env"
	MethodRunnerExecStage         = "runner.exec_stage"
	MethodRunnerExecShell         = "runner.exec_shell"
	MethodRunnerPause             = "runner.pause"
	MethodRunnerResume            = "runner.resume"
	MethodRunnerExportPatch       = "runner.export_patch"
	MethodRunnerDestroy           = "runner.destroy"
	MethodRunnerShutdown          = "runner.shutdown"
	NotificationRunnerStreamEvent = "runner.stream_event"
)

// InitializeParams is sent during runner.initialize handshake and compatibility probing.
type InitializeParams struct {
	ProtocolVersion int            `json:"protocol_version"`
	Client          string         `json:"client"`
	ClientVersion   string         `json:"client_version,omitempty"`
	Settings        map[string]any `json:"settings,omitempty"`
}

// InitializeResult reports runner identity, sandbox tier, and upstream compatibility.
type InitializeResult struct {
	ProtocolVersion int          `json:"protocol_version"`
	RunnerID        string       `json:"runner_id,omitempty"`
	RunnerVersion   string       `json:"runner_version,omitempty"`
	UpstreamVersion string       `json:"upstream_version,omitempty"`
	Compatible      bool         `json:"compatible"`
	SandboxTier     int          `json:"sandbox_tier"`
	Capabilities    Capabilities `json:"capabilities,omitempty"`
	Message         string       `json:"message,omitempty"`
}

// NetworkPolicy constrains outbound network egress inside a sandboxed environment.
type NetworkPolicy struct {
	Mode         string   `json:"mode"`
	AllowDomains []string `json:"allow_domains,omitempty"`
	AllowCIDRs   []string `json:"allow_cidrs,omitempty"`
}

// PrepareEnvParams provisions an isolated sandbox environment for a run or stage.
type PrepareEnvParams struct {
	EnvID         string            `json:"env_id"`
	WorkspaceDir  string            `json:"workspace_dir"`
	Image         string            `json:"image,omitempty"`
	NetworkPolicy *NetworkPolicy    `json:"network_policy,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	ReadOnly      bool              `json:"read_only,omitempty"`
	Config        map[string]any    `json:"config,omitempty"`
}

// PrepareEnvResult returns the provisioned sandbox identifier and active tier.
type PrepareEnvResult struct {
	EnvID       string `json:"env_id"`
	WorkDir     string `json:"work_dir,omitempty"`
	SandboxTier int    `json:"sandbox_tier"`
}

// ExecStageParams executes an agent stage inside a provisioned sandbox environment.
type ExecStageParams struct {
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

// ExecStageResult returns stage exit status, replay sequence, and token accounting.
type ExecStageResult struct {
	ExitCode          int    `json:"exit_code"`
	Output            string `json:"output,omitempty"`
	LastSeq           int64  `json:"last_seq,omitempty"`
	InputTokens       int64  `json:"input_tokens,omitempty"`
	OutputTokens      int64  `json:"output_tokens,omitempty"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	TimedOut          bool   `json:"timed_out,omitempty"`
}

// ExecShellParams executes a bounded shell verification command inside a sandbox.
type ExecShellParams struct {
	EnvID          string            `json:"env_id"`
	Command        string            `json:"command"`
	Args           []string          `json:"args,omitempty"`
	WorkDir        string            `json:"work_dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutMs      int               `json:"timeout_ms,omitempty"`
	MaxStderrBytes int               `json:"max_stderr_bytes,omitempty"`
}

// ExecShellResult returns bounded shell output, stderr ring tail, and timeout status.
type ExecShellResult struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout,omitempty"`
	StderrTail      string `json:"stderr_tail,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	DurationMs      int64  `json:"duration_ms,omitempty"`
}

// PauseParams suspends a sandbox environment during waiting_human with zero active compute.
type PauseParams struct {
	EnvID  string `json:"env_id"`
	Reason string `json:"reason,omitempty"`
}

// PauseResult confirms environment suspension and optional snapshot reference.
type PauseResult struct {
	Paused     bool   `json:"paused"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// ResumeParams restores a previously paused sandbox environment.
type ResumeParams struct {
	EnvID      string `json:"env_id"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// ResumeResult confirms sandbox restoration.
type ResumeResult struct {
	Resumed bool `json:"resumed"`
}

// ExportPatchParams extracts an offline patch bundle from the sandbox for host inspection.
type ExportPatchParams struct {
	EnvID    string `json:"env_id"`
	BaseRef  string `json:"base_ref,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// ExportPatchResult returns the exported patch payload, git SHAs, and content digest.
type ExportPatchResult struct {
	Patch     string `json:"patch"`
	BaseSHA   string `json:"base_sha,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// DestroyParams tears down a sandbox environment on completion or emergency stop.
type DestroyParams struct {
	EnvID string `json:"env_id"`
	Force bool   `json:"force,omitempty"`
}

// DestroyResult confirms sandbox environment teardown.
type DestroyResult struct {
	Destroyed bool `json:"destroyed"`
}

// ShutdownParams instructs the runner plugin process to close resources and exit cleanly.
type ShutdownParams struct {
	Reason    string `json:"reason,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// ShutdownResult acknowledges graceful runner plugin shutdown.
type ShutdownResult struct {
	OK bool `json:"ok"`
}

// StreamEventNotification streams incremental stdout, stderr, or agent events from a runner.
type StreamEventNotification struct {
	EnvID       string          `json:"env_id"`
	StageRunID  string          `json:"stage_run_id,omitempty"`
	Seq         int64           `json:"seq"`
	Stream      string          `json:"stream,omitempty"`
	Kind        string          `json:"kind"`
	Data        string          `json:"data,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMs int64           `json:"timestamp_ms,omitempty"`
}
