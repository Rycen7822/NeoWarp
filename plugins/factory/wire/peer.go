// Package wire implements bidirectional NDJSON JSON-RPC 2.0 framing and
// factory.v1 message contracts for the standalone NeoWarp Factory plugin.
package wire

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

const (
	// ProtocolVersion is the frozen factory.v1 stdio JSONL wire version.
	ProtocolVersion = 1
	// DefaultMaxLineBytes bounds a single inbound NDJSON frame (16 MiB).
	DefaultMaxLineBytes = 16 << 20
	// UnitsPerUSD scales USD display values to fixed-point 1e-7 USD micro-cents.
	UnitsPerUSD int64 = model.UnitsPerUSD

	// ErrCodeForbidden signals caller authorization or L3 human-redline denial.
	ErrCodeForbidden = 403
	// ErrCodeNotFound signals a missing factory, issue, reservation, or approval.
	ErrCodeNotFound = 404
	// ErrCodeConflict signals CAS checkout contention or quota hard-stop conflict.
	ErrCodeConflict = 409
	// ErrCodeParseError is the JSON-RPC 2.0 parse error code.
	ErrCodeParseError = -32700
	// ErrCodeInvalidRequest is the JSON-RPC 2.0 invalid request code.
	ErrCodeInvalidRequest = -32600
	// ErrCodeMethodNotFound is the JSON-RPC 2.0 method not found code.
	ErrCodeMethodNotFound = -32601
	// ErrCodeInvalidParams is the JSON-RPC 2.0 invalid params code.
	ErrCodeInvalidParams = -32602
	// ErrCodeInternal is the JSON-RPC 2.0 internal error code.
	ErrCodeInternal = -32603
)

// Frozen factory.v1 JSON-RPC 2.0 method and notification names matching protocol/factoryv1.
const (
	MethodFactoryInitialize = "factory.initialize"
	MethodFactoryConfigure  = "factory.configure"
	MethodFactoryShutdown   = "factory.shutdown"

	MethodFactoryRegister          = "factory.register"
	MethodFactoryList              = "factory.list"
	MethodFactoryGet               = "factory.get"
	MethodFactoryCompile           = "factory.compile"
	MethodFactoryReload            = "factory.reload"
	MethodFactoryDelete            = "factory.delete"
	MethodFactoryRunStart          = "factory.run.start"
	MethodFactoryRunList           = "factory.run.list"
	MethodFactoryRunGet            = "factory.run.get"
	MethodFactoryRunPause          = "factory.run.pause"
	MethodFactoryRunResume         = "factory.run.resume"
	MethodFactoryRunCancel         = "factory.run.cancel"
	MethodFactoryRunFork           = "factory.run.fork"
	MethodFactoryRunRewind         = "factory.run.rewind"
	MethodFactoryStageLogs         = "factory.stage.logs"
	MethodFactoryIssueCreate       = "factory.issue.create"
	MethodFactoryIssueList         = "factory.issue.list"
	MethodFactoryIssueSearch       = "factory.issue.search"
	MethodFactoryIssueCheckout     = "factory.issue.checkout"
	MethodFactoryIssueWakeup       = "factory.issue.wakeup"
	MethodFactoryQuotaPolicyUpsert = "factory.quota.policy.upsert"
	MethodFactoryQuotaReserve      = "factory.quota.reserve"
	MethodFactoryQuotaSettle       = "factory.quota.settle"
	MethodFactoryQuotaSummary      = "factory.quota.summary"
	MethodFactoryBrakeStatus       = "factory.brake.status"
	MethodFactoryBrakeReset        = "factory.brake.reset"
	MethodFactoryEmergencyStop     = "factory.emergency_stop"
	MethodFactoryEmergencyResume   = "factory.emergency_resume"
	MethodFactoryApprovalList      = "factory.approval.list"
	MethodFactoryApprovalDecide    = "factory.approval.decide"
	MethodFactoryPRWatchList       = "factory.prwatch.list"
	MethodFactoryPRWatchSync       = "factory.prwatch.sync"
	MethodFactoryScorerList        = "factory.scorer.list"
	MethodFactoryBenchmarkRun      = "factory.benchmark.run"
	MethodFactoryBenchmarkCompare  = "factory.benchmark.compare"
	MethodFactoryBackupSnapshot    = "factory.backup.snapshot"

	NotificationFactoryEvent        = "factory.event"
	MethodHostAgentOpenOrReattach   = "host.agent.open_or_reattach"
	MethodHostAgentSendTurn         = "host.agent.send_turn"
	MethodHostAgentCancel           = "host.agent.cancel"
	MethodHostAgentStatus           = "host.agent.status"
	NotificationHostAgentEvent      = "host.agent.event"
	MethodHostWorkspacePrepare      = "host.workspace.worktree_prepare"
	MethodHostWorkspaceCleanup      = "host.workspace.worktree_cleanup"
	MethodHostWorkspaceGitStatus    = "host.workspace.git_status"
	MethodHostWorkspaceGitDiff      = "host.workspace.git_diff"
	MethodHostWorkspaceCheckpoint   = "host.workspace.git_checkpoint"
	MethodHostSecretLookup          = "host.secret.lookup"
	MethodHostChannelPromptApproval = "host.channel.prompt_approval"
	MethodHostBoardPublishSummary   = "host.board.publish_summary"
)

// ErrClosed is returned when an operation targets a closed wire Peer.
var ErrClosed = errors.New("factory wire: peer closed")

// SafetyPreset defines the three monotonically ordered factory security tiers.
type SafetyPreset = model.SafetyPreset

const (
	SafetyStrict     SafetyPreset = model.SafetyStrict
	SafetyBalanced   SafetyPreset = model.SafetyBalanced
	SafetyPermissive SafetyPreset = model.SafetyPermissive
)

// TightenSafetyPreset returns the strictest preset across inputs (unknown fails closed to strict).
func TightenSafetyPreset(presets ...SafetyPreset) SafetyPreset {
	return model.TightenSafetyPreset(presets...)
}

// CallerKind identifies the verified origin of an approval or control-plane call.
type CallerKind = model.CallerKind

const (
	CallerHumanDesktop CallerKind = model.CallerHumanDesktop
	CallerHumanChannel CallerKind = model.CallerHumanChannel
	CallerBot          CallerKind = model.CallerBot
)

// RiskLevel classifies approval sensitivity where L3 strictly requires a human caller.
type RiskLevel = model.RiskLevel

const (
	RiskL1 RiskLevel = model.RiskL1
	RiskL2 RiskLevel = model.RiskL2
	RiskL3 RiskLevel = model.RiskL3
)

// ConnectionState reports the live lifecycle state of the factory plugin.
type ConnectionState string

const (
	StateDisconnected ConnectionState = "disconnected"
	StateConnecting   ConnectionState = "connecting"
	StateConnected    ConnectionState = "connected"
	StateDraining     ConnectionState = "draining"
	StateError        ConnectionState = "error"
)

// ApprovalDecision represents an explicit approve or reject decision.
type ApprovalDecision string

const (
	DecisionApprove ApprovalDecision = "approve"
	DecisionReject  ApprovalDecision = "reject"
)

// QuotaScopeType identifies one tier of the three-tier Token+Turn budget hierarchy.
type QuotaScopeType = model.BudgetScopeType

const (
	ScopeFactory QuotaScopeType = model.BudgetScopeFactory
	ScopeProject QuotaScopeType = model.BudgetScopeProject
	ScopeAgent   QuotaScopeType = model.BudgetScopeAgent
)

// EventKind classifies plugin-to-host factory.event notifications.
type EventKind string

const (
	EventPluginStatus    EventKind = "plugin.status"
	EventRunUpdated      EventKind = "run.updated"
	EventStageUpdated    EventKind = "stage.updated"
	EventApprovalNeeded  EventKind = "approval.needed"
	EventApprovalDecided EventKind = "approval.decided"
	EventQuotaWarning    EventKind = "quota.warning"
	EventQuotaHardStop   EventKind = "quota.hard_stop"
	EventBrakeChanged    EventKind = "brake.changed"
	EventBoardSummary    EventKind = "board.summary"
)

// Capabilities declares feature groups supported by this factory plugin build.
type Capabilities struct {
	Blueprints      bool `json:"blueprints,omitempty"`
	ControlPlane    bool `json:"control_plane,omitempty"`
	Approvals       bool `json:"approvals,omitempty"`
	ExternalRunners bool `json:"external_runners,omitempty"`
	Benchmarks      bool `json:"benchmarks,omitempty"`
	Backup          bool `json:"backup,omitempty"`
}

// InitializeParams carries host handshake metadata for factory.initialize.
type InitializeParams struct {
	ProtocolVersion int    `json:"protocol_version"`
	Client          string `json:"client"`
	ClientVersion   string `json:"client_version,omitempty"`
	DataDir         string `json:"data_dir,omitempty"`
}

// InitializeResult reports plugin identity, capabilities, and boot epoch.
type InitializeResult struct {
	ProtocolVersion int          `json:"protocol_version"`
	PluginID        string       `json:"plugin_id,omitempty"`
	PluginVersion   string       `json:"plugin_version,omitempty"`
	Capabilities    Capabilities `json:"capabilities,omitempty"`
	BootEpoch       int64        `json:"boot_epoch,omitempty"`
}

// ConfigureParams delivers runtime enablement, safety presets, durability, and quotas.
type ConfigureParams struct {
	Enabled                      bool                    `json:"enabled"`
	DataDir                      string                  `json:"data_dir,omitempty"`
	SafetyPreset                 SafetyPreset            `json:"safety_preset,omitempty"`
	FactorySafetyOverrides       map[string]SafetyPreset `json:"factory_safety_overrides,omitempty"`
	AllowWorkerApprovals         bool                    `json:"allow_worker_approvals,omitempty"`
	AllowFeishuL3Approval        bool                    `json:"allow_feishu_l3_approval,omitempty"`
	StrictDurability             bool                    `json:"strict_durability,omitempty"`
	LitestreamMode               bool                    `json:"litestream_mode,omitempty"`
	DefaultMaxConcurrent         int                     `json:"default_max_concurrent,omitempty"`
	DefaultMonthlyWeightedTokens int64                   `json:"default_monthly_weighted_tokens,omitempty"`
	DefaultMonthlyTurns          int64                   `json:"default_monthly_turns,omitempty"`
	PricingTablePath             string                  `json:"pricing_table_path,omitempty"`
	Settings                     map[string]any          `json:"settings,omitempty"`
}

// ConfigureResult reports the immediate outcome of factory.configure.
type ConfigureResult struct {
	OK                    bool            `json:"ok"`
	State                 ConnectionState `json:"state,omitempty"`
	EffectiveSafetyPreset SafetyPreset    `json:"effective_safety_preset,omitempty"`
	Message               string          `json:"message,omitempty"`
}

// ShutdownParams instructs the factory plugin to drain and exit cleanly.
type ShutdownParams struct {
	Reason    string `json:"reason,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// ShutdownResult confirms graceful plugin shutdown and drain completion.
type ShutdownResult struct {
	OK      bool `json:"ok"`
	Drained bool `json:"drained,omitempty"`
}

// IssueCreateParams creates a factory issue tracked by the control plane.
type IssueCreateParams struct {
	FactoryID   string          `json:"factory_id"`
	IssueID     string          `json:"issue_id,omitempty"`
	ProjectID   string          `json:"project_id,omitempty"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	Priority    int             `json:"priority,omitempty"`
	Metadata    json.RawMessage `json:"metadata,omitempty"`
}

// IssueCreateResult returns the created issue identifier and initial status.
type IssueCreateResult struct {
	IssueID string `json:"issue_id"`
	Status  string `json:"status"`
}

// IssueCheckoutParams requests atomic CAS checkout of an issue for a run.
type IssueCheckoutParams struct {
	FactoryID        string   `json:"factory_id"`
	IssueID          string   `json:"issue_id"`
	AgentID          string   `json:"agent_id"`
	RunID            string   `json:"run_id"`
	ExpectedStatuses []string `json:"expected_statuses,omitempty"`
}

// IssueCheckoutResult reports atomic checkout success or current lock holder metadata.
type IssueCheckoutResult struct {
	CheckedOut    bool   `json:"checked_out"`
	Reentered     bool   `json:"reentered,omitempty"`
	IssueID       string `json:"issue_id"`
	HolderAgentID string `json:"holder_agent_id,omitempty"`
	HolderRunID   string `json:"holder_run_id,omitempty"`
	Status        string `json:"status,omitempty"`
}

// IssueWakeupParams enqueues, coalesces, or defers an execution wakeup for an issue.
type IssueWakeupParams struct {
	FactoryID      string          `json:"factory_id"`
	IssueID        string          `json:"issue_id"`
	AgentID        string          `json:"agent_id,omitempty"`
	Source         string          `json:"source,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	Payload        json.RawMessage `json:"payload,omitempty"`
}

// IssueWakeupResult reports wakeup admission, coalescing, or deferral state.
type IssueWakeupResult struct {
	WakeupID  string `json:"wakeup_id"`
	Status    string `json:"status"`
	Coalesced bool   `json:"coalesced,omitempty"`
	Deferred  bool   `json:"deferred,omitempty"`
}

// QuotaPolicyUpsertParams creates or updates a scoped Token+Turn budget policy.
type QuotaPolicyUpsertParams struct {
	FactoryID                  string         `json:"factory_id"`
	ScopeType                  QuotaScopeType `json:"scope_type"`
	ScopeID                    string         `json:"scope_id"`
	WindowKind                 string         `json:"window_kind,omitempty"`
	WeightedTokensLimit        int64          `json:"weighted_tokens_limit"`
	TurnsLimit                 int64          `json:"turns_limit"`
	WarnPercent                int            `json:"warn_percent,omitempty"`
	HardStopEnabled            *bool          `json:"hard_stop_enabled,omitempty"`
	DisplayUSDBudgetMicroCents int64          `json:"display_usd_budget_micro_cents,omitempty"`
}

// QuotaPolicyUpsertResult confirms persistence of a budget policy.
type QuotaPolicyUpsertResult struct {
	PolicyID string `json:"policy_id"`
	OK       bool   `json:"ok"`
}

// QuotaReserveParams requests atomic three-tier Token+Turn pre-reservation.
type QuotaReserveParams struct {
	FactoryID             string `json:"factory_id"`
	ProjectID             string `json:"project_id,omitempty"`
	AgentID               string `json:"agent_id,omitempty"`
	RunID                 string `json:"run_id"`
	StageRunID            string `json:"stage_run_id,omitempty"`
	WeightedTokens        int64  `json:"weighted_tokens"`
	Turns                 int64  `json:"turns"`
	DisplayCostMicroCents int64  `json:"display_cost_micro_cents,omitempty"`
}

// QuotaReserveResult returns the reservation handle and optional warning or incident IDs.
type QuotaReserveResult struct {
	ReservationID string `json:"reservation_id"`
	Warning       bool   `json:"warning,omitempty"`
	ApprovalID    string `json:"approval_id,omitempty"`
	IncidentID    string `json:"incident_id,omitempty"`
}

// QuotaSettleParams settles or releases a previously reserved quota hold.
type QuotaSettleParams struct {
	ReservationID     string `json:"reservation_id"`
	InputTokens       int64  `json:"input_tokens"`
	OutputTokens      int64  `json:"output_tokens"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	ActualTurns       int64  `json:"actual_turns"`
	CostMicroCents    int64  `json:"cost_micro_cents,omitempty"`
	CostStatus        string `json:"cost_status,omitempty"`
	Release           bool   `json:"release,omitempty"`
}

// QuotaSettleResult confirms reservation settlement and computed weighted tokens.
type QuotaSettleResult struct {
	OK             bool  `json:"ok"`
	WeightedTokens int64 `json:"weighted_tokens"`
}

// QuotaSummaryParams queries Token+Turn usage and USD display telemetry for scopes.
type QuotaSummaryParams struct {
	FactoryID string         `json:"factory_id"`
	ScopeType QuotaScopeType `json:"scope_type,omitempty"`
	ScopeID   string         `json:"scope_id,omitempty"`
}

// QuotaScopeUsage summarizes Token+Turn limits, usage, holds, and display USD telemetry.
type QuotaScopeUsage struct {
	ScopeType                  QuotaScopeType `json:"scope_type"`
	ScopeID                    string         `json:"scope_id"`
	WeightedTokensLimit        int64          `json:"weighted_tokens_limit"`
	WeightedTokensUsed         int64          `json:"weighted_tokens_used"`
	WeightedTokensHeld         int64          `json:"weighted_tokens_held"`
	TurnsLimit                 int64          `json:"turns_limit"`
	TurnsUsed                  int64          `json:"turns_used"`
	TurnsHeld                  int64          `json:"turns_held"`
	DisplayUSDBudgetMicroCents int64          `json:"display_usd_budget_micro_cents,omitempty"`
	DisplayUSDUsedMicroCents   int64          `json:"display_usd_used_micro_cents,omitempty"`
	Paused                     bool           `json:"paused,omitempty"`
}

// QuotaSummaryResult returns quota snapshots across matching budget scopes.
type QuotaSummaryResult struct {
	Scopes []QuotaScopeUsage `json:"scopes"`
}

// EmergencyStopParams triggers Commit-Before-Cleanup factory freeze and run termination.
type EmergencyStopParams struct {
	FactoryID  string     `json:"factory_id"`
	Reason     string     `json:"reason,omitempty"`
	Actor      string     `json:"actor,omitempty"`
	CallerKind CallerKind `json:"caller_kind,omitempty"`
}

// EmergencyStopResult reports freeze latency and verified post-cleanup termination state.
type EmergencyStopResult struct {
	OK               bool   `json:"ok"`
	FactoryID        string `json:"factory_id"`
	CommitMs         int64  `json:"commit_ms,omitempty"`
	CancelledWakeups int    `json:"cancelled_wakeups,omitempty"`
	TerminatedRuns   int    `json:"terminated_runs,omitempty"`
	VerifiedStopped  bool   `json:"verified_stopped"`
}

// EmergencyResumeParams lifts an active factory emergency stop under human authorization.
type EmergencyResumeParams struct {
	FactoryID  string     `json:"factory_id"`
	Actor      string     `json:"actor"`
	CallerKind CallerKind `json:"caller_kind"`
	Reason     string     `json:"reason,omitempty"`
}

// EmergencyResumeResult confirms resumption of factory dispatch.
type EmergencyResumeResult struct {
	OK        bool   `json:"ok"`
	FactoryID string `json:"factory_id"`
}

// ApprovalListParams lists pending or historical factory approvals.
type ApprovalListParams struct {
	FactoryID string    `json:"factory_id,omitempty"`
	Status    string    `json:"status,omitempty"`
	RiskLevel RiskLevel `json:"risk_level,omitempty"`
}

// ApprovalRecord describes one factory approval item surfaced to desktop or remote channels.
type ApprovalRecord struct {
	ApprovalID   string          `json:"approval_id"`
	FactoryID    string          `json:"factory_id"`
	RunID        string          `json:"run_id,omitempty"`
	ApprovalType string          `json:"approval_type"`
	RiskLevel    RiskLevel       `json:"risk_level"`
	Status       string          `json:"status"`
	Title        string          `json:"title,omitempty"`
	Summary      string          `json:"summary,omitempty"`
	Payload      json.RawMessage `json:"payload,omitempty"`
	CreatedAtMs  int64           `json:"created_at_ms,omitempty"`
}

// ApprovalListResult returns matching approval records.
type ApprovalListResult struct {
	Approvals []ApprovalRecord `json:"approvals"`
}

// ApprovalDecideParams delivers an explicit approval or rejection with verified caller identity.
type ApprovalDecideParams struct {
	ApprovalID             string           `json:"approval_id"`
	Decision               ApprovalDecision `json:"decision"`
	RiskLevel              RiskLevel        `json:"risk_level"`
	CallerKind             CallerKind       `json:"caller_kind"`
	Actor                  string           `json:"actor"`
	Comment                string           `json:"comment,omitempty"`
	IncreaseWeightedTokens int64            `json:"increase_weighted_tokens,omitempty"`
	IncreaseTurns          int64            `json:"increase_turns,omitempty"`
}

// ApprovalDecideResult reports the persisted approval decision and optional resume claim ID.
type ApprovalDecideResult struct {
	OK            bool   `json:"ok"`
	ApprovalID    string `json:"approval_id"`
	Status        string `json:"status"`
	ResumeClaimID string `json:"resume_claim_id,omitempty"`
}

// BackupSnapshotParams requests a hot VACUUM INTO SQLite backup at DestPath.
type BackupSnapshotParams struct {
	DestPath string `json:"dest_path"`
}

// BackupSnapshotResult reports backup file path, size, and elapsed milliseconds.
type BackupSnapshotResult struct {
	OK         bool   `json:"ok"`
	Path       string `json:"path"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
}

// FactoryEventNotification streams status, run, approval, quota, and brake updates to the host.
type FactoryEventNotification struct {
	Seq         int64           `json:"seq,omitempty"`
	Kind        EventKind       `json:"kind"`
	FactoryID   string          `json:"factory_id,omitempty"`
	RunID       string          `json:"run_id,omitempty"`
	StageRunID  string          `json:"stage_run_id,omitempty"`
	ApprovalID  string          `json:"approval_id,omitempty"`
	State       ConnectionState `json:"state,omitempty"`
	Summary     string          `json:"summary,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMs int64           `json:"timestamp_ms,omitempty"`
}

// HostAgentEventNotification carries native host agent session deltas sent to the plugin.
type HostAgentEventNotification struct {
	SessionID   string          `json:"session_id"`
	Seq         int64           `json:"seq"`
	Kind        string          `json:"kind"`
	Text        string          `json:"text,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMs int64           `json:"timestamp_ms,omitempty"`
}

// HostAgentOpenParams requests opening or reattaching a native host agent session.
type HostAgentOpenParams struct {
	SessionID    string            `json:"session_id,omitempty"`
	WorkspaceDir string            `json:"workspace_dir"`
	Harness      string            `json:"harness,omitempty"`
	Model        string            `json:"model,omitempty"`
	AfterSeq     int64             `json:"after_seq,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	ReadOnly     bool              `json:"read_only,omitempty"`
}

// HostAgentOpenResult returns the live agent session ID, replay cursor, and process ID.
type HostAgentOpenResult struct {
	SessionID  string `json:"session_id"`
	Reattached bool   `json:"reattached,omitempty"`
	LastSeq    int64  `json:"last_seq,omitempty"`
	PID        int    `json:"pid,omitempty"`
}

// HostAgentSendTurnParams submits a prompt turn to an attached host agent session.
type HostAgentSendTurnParams struct {
	SessionID    string         `json:"session_id"`
	Prompt       string         `json:"prompt"`
	SystemPrompt string         `json:"system_prompt,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
}

// HostAgentSendTurnResult confirms turn acceptance on the host agent session.
type HostAgentSendTurnResult struct {
	TurnID   string `json:"turn_id"`
	Accepted bool   `json:"accepted"`
}

// HostAgentCancelParams requests cancellation of an active host agent session.
type HostAgentCancelParams struct {
	SessionID string `json:"session_id"`
	Reason    string `json:"reason,omitempty"`
}

// HostAgentCancelResult reports cancellation and stop verification state.
type HostAgentCancelResult struct {
	OK      bool `json:"ok"`
	Stopped bool `json:"stopped,omitempty"`
}

// HostAgentStatusParams queries live status of a host agent session.
type HostAgentStatusParams struct {
	SessionID string `json:"session_id"`
}

// HostAgentStatusResult reports live status, sequence cursor, and PID of a host agent session.
type HostAgentStatusResult struct {
	SessionID string `json:"session_id"`
	Alive     bool   `json:"alive"`
	State     string `json:"state,omitempty"`
	LastSeq   int64  `json:"last_seq,omitempty"`
	PID       int    `json:"pid,omitempty"`
}

// HostWorkspacePrepareParams requests isolated worktree preparation via the host git bridge.
type HostWorkspacePrepareParams struct {
	RepoDir     string `json:"repo_dir"`
	Branch      string `json:"branch"`
	BaseRef     string `json:"base_ref,omitempty"`
	WorktreeDir string `json:"worktree_dir,omitempty"`
	Isolation   string `json:"isolation,omitempty"`
}

// HostWorkspacePrepareResult returns the prepared worktree path, branch, and HEAD commit SHA.
type HostWorkspacePrepareResult struct {
	WorktreeDir string `json:"worktree_dir"`
	Branch      string `json:"branch"`
	HeadSHA     string `json:"head_sha,omitempty"`
}

// HostWorkspaceCleanupParams removes an isolated worktree created for a factory run.
type HostWorkspaceCleanupParams struct {
	RepoDir     string `json:"repo_dir"`
	WorktreeDir string `json:"worktree_dir"`
	Force       bool   `json:"force,omitempty"`
}

// HostWorkspaceCleanupResult confirms worktree cleanup completion.
type HostWorkspaceCleanupResult struct {
	OK bool `json:"ok"`
}

// HostWorkspaceGitStatusParams requests clean-tree and HEAD verification for Dir.
type HostWorkspaceGitStatusParams struct {
	Dir string `json:"dir"`
}

// HostWorkspaceGitStatusResult reports working tree cleanliness, HEAD SHA, and porcelain status.
type HostWorkspaceGitStatusResult struct {
	Clean     bool   `json:"clean"`
	HeadSHA   string `json:"head_sha,omitempty"`
	Porcelain string `json:"porcelain,omitempty"`
}

// HostWorkspaceGitDiffParams requests a bounded git diff against BaseRef in Dir.
type HostWorkspaceGitDiffParams struct {
	Dir      string `json:"dir"`
	BaseRef  string `json:"base_ref,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// HostWorkspaceGitDiffResult returns the diff text and truncation flag.
type HostWorkspaceGitDiffResult struct {
	Diff      string `json:"diff"`
	Truncated bool   `json:"truncated,omitempty"`
}

// HostWorkspaceCheckpointParams requests an idempotent git trailer checkpoint commit.
type HostWorkspaceCheckpointParams struct {
	Dir          string            `json:"dir"`
	Message      string            `json:"message"`
	Trailers     map[string]string `json:"trailers,omitempty"`
	ExcludeGlobs []string          `json:"exclude_globs,omitempty"`
}

// HostWorkspaceCheckpointResult returns the checkpoint commit SHA and reuse indicator.
type HostWorkspaceCheckpointResult struct {
	CommitSHA string `json:"commit_sha"`
	Reused    bool   `json:"reused,omitempty"`
}

// HostSecretLookupParams requests a scoped OS-sealed secret for privileged host publishing.
type HostSecretLookupParams struct {
	Scope   string `json:"scope"`
	Key     string `json:"key"`
	Purpose string `json:"purpose,omitempty"`
}

// HostSecretLookupResult returns whether a scoped secret was found and its memory-only value.
type HostSecretLookupResult struct {
	Found bool   `json:"found"`
	Value string `json:"value,omitempty"`
}

// HostChannelPromptApprovalParams requests posting an interactive approval card to a channel.
type HostChannelPromptApprovalParams struct {
	ApprovalID       string    `json:"approval_id"`
	FactoryID        string    `json:"factory_id"`
	RunID            string    `json:"run_id,omitempty"`
	StageID          string    `json:"stage_id,omitempty"`
	RiskLevel        RiskLevel `json:"risk_level"`
	Title            string    `json:"title"`
	Summary          string    `json:"summary"`
	ChannelID        string    `json:"channel_id,omitempty"`
	ExternalThreadID string    `json:"external_thread_id,omitempty"`
	ExpiresAt        string    `json:"expires_at,omitempty"`
}

// HostChannelPromptApprovalResult reports channel approval card delivery and external ref.
type HostChannelPromptApprovalResult struct {
	Delivered   bool            `json:"delivered"`
	ExternalRef json.RawMessage `json:"external_ref,omitempty"`
	Reason      string          `json:"reason,omitempty"`
}

// HostBoardPublishSummaryParams publishes a read-only Factory status summary to host boards.
type HostBoardPublishSummaryParams struct {
	FactoryID           string          `json:"factory_id"`
	Title               string          `json:"title"`
	Status              string          `json:"status"`
	ActiveRuns          int             `json:"active_runs"`
	PendingApprovals    int             `json:"pending_approvals"`
	WeightedTokensUsed  int64           `json:"weighted_tokens_used,omitempty"`
	WeightedTokensLimit int64           `json:"weighted_tokens_limit,omitempty"`
	TurnsUsed           int64           `json:"turns_used,omitempty"`
	TurnsLimit          int64           `json:"turns_limit,omitempty"`
	SummaryMarkdown     string          `json:"summary_markdown,omitempty"`
	Payload             json.RawMessage `json:"payload,omitempty"`
}

// HostBoardPublishSummaryResult confirms board summary publication.
type HostBoardPublishSummaryResult struct {
	OK        bool   `json:"ok"`
	SurfaceID string `json:"surface_id,omitempty"`
}

// RPCError is a standard JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error formats the RPC error for Go callers.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// RequestHandler processes an inbound JSON-RPC 2.0 request.
type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError)

// NotificationHandler processes an inbound JSON-RPC 2.0 notification.
type NotificationHandler func(ctx context.Context, method string, params json.RawMessage)

// PeerOptions configures optional Peer limits, lifecycle callbacks, and cleanup hooks.
type PeerOptions struct {
	MaxLineBytes         int
	Closer               io.Closer
	OnNotification       NotificationHandler
	OrderedNotifications bool
	OnOversizeLine       func(totalBytes int)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcCallFrame struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNotifyFrame struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResultFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type rpcErrorFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *RPCError       `json:"error"`
}

type callResult struct {
	result json.RawMessage
	err    *RPCError
}

type notifItem struct {
	method string
	params json.RawMessage
}

// Peer implements bidirectional NDJSON JSON-RPC 2.0 framing compatible with jsonlrpc.Peer.
type Peer struct {
	r       io.Reader
	w       io.Writer
	handler RequestHandler
	opts    PeerOptions
	writeMu sync.Mutex
	nextID  atomic.Int64

	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	closed     bool
	readErr    error
	pending    map[string]chan callResult
	pendingInt map[int64]chan callResult
	done       chan struct{}
	closeOnce  sync.Once
	reqWG      sync.WaitGroup

	notifMu      sync.Mutex
	notifCond    *sync.Cond
	notifQueue   []notifItem
	notifStarted bool
	notifStopped bool
	notifDone    chan struct{}
}

// NewPeer constructs a bidirectional NDJSON JSON-RPC 2.0 peer without starting Run.
func NewPeer(r io.Reader, w io.Writer, handler RequestHandler, opts ...PeerOptions) *Peer {
	var cfg PeerOptions
	if len(opts) > 0 {
		cfg = opts[0]
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = DefaultMaxLineBytes
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Peer{
		r:          r,
		w:          w,
		handler:    handler,
		opts:       cfg,
		ctx:        ctx,
		cancel:     cancel,
		pending:    make(map[string]chan callResult),
		pendingInt: make(map[int64]chan callResult, 16),
		done:       make(chan struct{}),
		notifDone:  make(chan struct{}),
	}
	p.notifCond = sync.NewCond(&p.notifMu)
	return p
}

// Run reads NDJSON frames from r until EOF, error, or Close.
func (p *Peer) Run() error {
	var termErr error
	defer func() {
		if termErr != nil && !errors.Is(termErr, io.EOF) {
			p.cancel()
		}
		p.drainNotifications()
		p.reqWG.Wait()
		p.cancel()
		p.mu.Lock()
		p.closed = true
		if termErr != nil && !errors.Is(termErr, io.EOF) {
			p.readErr = termErr
		}
		for k, ch := range p.pending {
			close(ch)
			delete(p.pending, k)
		}
		for k, ch := range p.pendingInt {
			close(ch)
			delete(p.pendingInt, k)
		}
		p.mu.Unlock()
		close(p.done)
	}()

	reader := bufio.NewReaderSize(p.r, 64<<10)
	for {
		line, oversized, totalBytes, err := readBoundedNDJSONLine(reader, p.opts.MaxLineBytes)
		if oversized {
			if p.opts.OnOversizeLine != nil {
				p.opts.OnOversizeLine(totalBytes)
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				termErr = err
				return err
			}
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			p.dispatchLine(trimmed)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			termErr = err
			return err
		}
	}
}

// Done returns a channel closed once Run has exited and drained all handlers.
func (p *Peer) Done() <-chan struct{} {
	return p.done
}

// Err returns the terminal read error after Done closes (nil on clean EOF).
func (p *Peer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.readErr
}

// Close cancels active requests, unblocks pending calls, and closes any configured Closer.
func (p *Peer) Close() error {
	var closeErr error
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		for k, ch := range p.pending {
			close(ch)
			delete(p.pending, k)
		}
		for k, ch := range p.pendingInt {
			close(ch)
			delete(p.pendingInt, k)
		}
		p.mu.Unlock()
		p.cancel()
		if p.opts.Closer != nil {
			closeErr = p.opts.Closer.Close()
		}
	})
	return closeErr
}

// WaitRequests waits for in-flight inbound handlers to flush responses or ctx to expire.
func (p *Peer) WaitRequests(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		p.reqWG.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Notify sends a JSON-RPC 2.0 notification frame to the remote peer.
func (p *Peer) Notify(method string, params any) error {
	return p.sendFrame(rpcNotifyFrame{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

var callResultChanPool = sync.Pool{
	New: func() any {
		return make(chan callResult, 1)
	},
}

// Call invokes a JSON-RPC 2.0 method on the remote peer and decodes its result into out.
func (p *Peer) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := p.nextID.Add(1)
	ch := callResultChanPool.Get().(chan callResult)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		callResultChanPool.Put(ch)
		return ErrClosed
	}
	p.pendingInt[id] = ch
	p.mu.Unlock()

	if err := p.sendFrame(rpcCallFrame{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}); err != nil {
		if p.removePendingInt(id) {
			callResultChanPool.Put(ch)
		}
		return err
	}

	select {
	case res, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		callResultChanPool.Put(ch)
		return decodeCallResult(method, res, out)
	case <-ctx.Done():
		if p.removePendingInt(id) {
			callResultChanPool.Put(ch)
		}
		return ctx.Err()
	case <-p.done:
		select {
		case res, ok := <-ch:
			if ok {
				callResultChanPool.Put(ch)
				return decodeCallResult(method, res, out)
			}
		default:
		}
		return ErrClosed
	}
}

func (p *Peer) removePendingInt(id int64) bool {
	p.mu.Lock()
	_, ok := p.pendingInt[id]
	if ok {
		delete(p.pendingInt, id)
	}
	p.mu.Unlock()
	return ok
}

var wireFrameBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 512))
	},
}

func (p *Peer) sendFrame(v any) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrClosed
	}
	buf := wireFrameBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if err := json.NewEncoder(buf).Encode(v); err != nil {
		if buf.Cap() <= 64<<10 {
			wireFrameBufPool.Put(buf)
		}
		return err
	}
	p.writeMu.Lock()
	_, err := p.w.Write(buf.Bytes())
	p.writeMu.Unlock()
	if buf.Cap() <= 64<<10 {
		wireFrameBufPool.Put(buf)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrClosed, err)
	}
	return nil
}

func (p *Peer) dispatchLine(line []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}
	rawID, hasID := trimJSON(env.ID)
	if env.Method != "" {
		paramsCopy := append(json.RawMessage(nil), env.Params...)
		if !hasID {
			if p.opts.OnNotification == nil {
				return
			}
			method := env.Method
			if p.opts.OrderedNotifications {
				p.opts.OnNotification(p.ctx, method, paramsCopy)
				return
			}
			p.enqueueNotification(method, paramsCopy)
			return
		}
		idCopy := append(json.RawMessage(nil), rawID...)
		method := env.Method
		p.reqWG.Add(1)
		go func() {
			defer p.reqWG.Done()
			var res any
			var rpcErr *RPCError
			if p.handler != nil {
				res, rpcErr = p.handler(p.ctx, method, paramsCopy)
			} else {
				rpcErr = &RPCError{Code: ErrCodeMethodNotFound, Message: "method not found: " + method}
			}
			if rpcErr != nil {
				_ = p.sendFrame(rpcErrorFrame{JSONRPC: "2.0", ID: idCopy, Error: rpcErr})
				return
			}
			if res == nil {
				res = struct{}{}
			}
			_ = p.sendFrame(rpcResultFrame{JSONRPC: "2.0", ID: idCopy, Result: res})
		}()
		return
	}
	if !hasID {
		return
	}
	var ch chan callResult
	if intID, ok := parseIntID(rawID); ok {
		p.mu.Lock()
		ch = p.pendingInt[intID]
		if ch != nil {
			delete(p.pendingInt, intID)
		}
		p.mu.Unlock()
	}
	if ch == nil {
		idKey := normalizeIDKey(rawID)
		p.mu.Lock()
		ch = p.pending[idKey]
		delete(p.pending, idKey)
		p.mu.Unlock()
	}
	if ch != nil {
		var resCopy json.RawMessage
		if len(env.Result) > 0 {
			resCopy = append(json.RawMessage(nil), env.Result...)
		}
		ch <- callResult{result: resCopy, err: env.Error}
	}
}

func parseIntID(raw []byte) (int64, bool) {
	if len(raw) == 0 || raw[0] < '0' || raw[0] > '9' {
		return 0, false
	}
	if len(raw) > 1 && raw[0] == '0' {
		return 0, false
	}
	var v int64
	for _, b := range raw {
		if b < '0' || b > '9' {
			return 0, false
		}
		d := int64(b - '0')
		if v > (math.MaxInt64-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	return v, true
}

func (p *Peer) enqueueNotification(method string, params json.RawMessage) {
	p.notifMu.Lock()
	if p.notifStopped {
		p.notifMu.Unlock()
		return
	}
	p.notifQueue = append(p.notifQueue, notifItem{method: method, params: params})
	if !p.notifStarted {
		p.notifStarted = true
		go p.runNotifWorker()
	}
	p.notifCond.Signal()
	p.notifMu.Unlock()
}

func (p *Peer) runNotifWorker() {
	defer close(p.notifDone)
	for {
		p.notifMu.Lock()
		for len(p.notifQueue) == 0 && !p.notifStopped {
			p.notifCond.Wait()
		}
		if len(p.notifQueue) == 0 && p.notifStopped {
			p.notifMu.Unlock()
			return
		}
		item := p.notifQueue[0]
		p.notifQueue[0] = notifItem{}
		p.notifQueue = p.notifQueue[1:]
		if len(p.notifQueue) == 0 && cap(p.notifQueue) > 64 {
			p.notifQueue = nil
		}
		p.notifMu.Unlock()

		p.opts.OnNotification(p.ctx, item.method, item.params)
	}
}

func (p *Peer) drainNotifications() {
	p.notifMu.Lock()
	p.notifStopped = true
	started := p.notifStarted
	p.notifCond.Broadcast()
	p.notifMu.Unlock()
	if started {
		<-p.notifDone
	}
}

func decodeCallResult(method string, res callResult, out any) error {
	if res.err != nil {
		return res.err
	}
	if trimmed, ok := trimJSON(res.result); out != nil && ok {
		if err := json.Unmarshal(trimmed, out); err != nil {
			return fmt.Errorf("factory wire: decode %s result: %w", method, err)
		}
	}
	return nil
}

func trimJSON(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
}

func normalizeIDKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if unq, err := strconv.Unquote(s); err == nil {
		return unq
	}
	return s
}

func readBoundedNDJSONLine(r *bufio.Reader, maxBytes int) ([]byte, bool, int, error) {
	chunk, err := r.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		if len(chunk) > maxBytes {
			return nil, true, len(chunk), err
		}
		return chunk, false, len(chunk), err
	}
	total := len(chunk)
	oversized := total > maxBytes
	var buf []byte
	if !oversized {
		buf = make([]byte, len(chunk), min(max(len(chunk)*2, 4096), maxBytes))
		copy(buf, chunk)
	}
	for {
		chunk, err = r.ReadSlice('\n')
		total += len(chunk)
		if !oversized {
			if len(buf)+len(chunk) > maxBytes {
				oversized = true
				buf = nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, oversized, total, err
	}
}
