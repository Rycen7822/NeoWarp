package factoryv1

import "encoding/json"

// JSON-RPC 2.0 method and notification names for the frozen factory.v1 wire protocol.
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

// InitializeParams is sent by the host during the factory.initialize handshake.
type InitializeParams struct {
	ProtocolVersion int    `json:"protocol_version"`
	Client          string `json:"client"`
	ClientVersion   string `json:"client_version,omitempty"`
	DataDir         string `json:"data_dir,omitempty"`
}

// InitializeResult is returned by the factory plugin in response to factory.initialize.
type InitializeResult struct {
	ProtocolVersion int          `json:"protocol_version"`
	PluginID        string       `json:"plugin_id,omitempty"`
	PluginVersion   string       `json:"plugin_version,omitempty"`
	Capabilities    Capabilities `json:"capabilities,omitempty"`
	BootEpoch       int64        `json:"boot_epoch,omitempty"`
}

// ConfigureParams delivers runtime enablement, safety presets, durability, and quota defaults.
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

// ShutdownResult acknowledges graceful factory plugin shutdown and drain completion.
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

// QuotaReserveResult returns the reservation handle and optional 80% warning or incident IDs.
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

// ApprovalDecideResult reports the persisted approval decision and optional budget resume claim.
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
