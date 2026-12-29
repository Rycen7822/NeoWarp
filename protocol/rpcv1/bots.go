package rpcv1

type BotRecord struct {
	ID                   string            `json:"id"`
	Slug                 string            `json:"slug"`
	Name                 string            `json:"name"`
	Agent                string            `json:"agent"`
	Model                string            `json:"model,omitempty"`
	Effort               string            `json:"effort,omitempty"`
	PermissionMode       string            `json:"permission_mode"`
	Folder               string            `json:"folder"`
	EnvID                string            `json:"env_id,omitempty"`
	WorkingDir           string            `json:"working_dir,omitempty"`
	RuntimeEnv           string            `json:"runtime_env,omitempty"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	AGUIHasAuthToken     bool              `json:"agui_has_auth_token,omitempty"`
	Paused               bool              `json:"paused"`
	LookAroundEnabled    bool              `json:"look_around_enabled"`
	TidyUpEnabled        bool              `json:"tidy_up_enabled"`
	SkillLearningEnabled bool              `json:"skill_learning_enabled"`
	TemplateID           string            `json:"template_id,omitempty"`
	NeedsYouCount        int               `json:"needs_you_count,omitempty"`
	RunningCount         int               `json:"running_count,omitempty"`
	LastActivityAt       string            `json:"last_activity_at,omitempty"`
	IdleSeconds          *int64            `json:"idle_seconds,omitempty"`
	LastActivityAgo      string            `json:"last_activity_ago,omitempty"`
	DefaultSessionID     string            `json:"default_session_id,omitempty"`
	ActiveSessionCount   int               `json:"active_session_count,omitempty"`
}

type BotItem struct {
	UID          string `json:"uid"`
	BotID        string `json:"bot_id"`
	Number       int    `json:"number"`
	Version      int64  `json:"version"`
	Title        string `json:"title"`
	Description  string `json:"description,omitempty"`
	DoneMeans    string `json:"done_means,omitempty"`
	Status       string `json:"status"`
	Urgency      string `json:"urgency"`
	SnoozedUntil string `json:"snoozed_until,omitempty"`
}

type ApprovalPreview struct {
	Summary        string `json:"summary,omitempty"`
	CommandPreview string `json:"command_preview,omitempty"`
	DiffPreview    string `json:"diff_preview,omitempty"`
}

type PendingApproval struct {
	RequestID     string          `json:"request_id"`
	RunID         string          `json:"run_id"`
	StepID        string          `json:"step_id"`
	BotID         string          `json:"bot_id,omitempty"`
	Action        string          `json:"action"`
	RequiredLevel string          `json:"required_level"`
	Reason        string          `json:"reason"`
	Preview       ApprovalPreview `json:"preview,omitempty"`
	Status        string          `json:"status,omitempty"`
}

type SkillProposal struct {
	ID        string `json:"id"`
	BotID     string `json:"bot_id"`
	SkillName string `json:"skill_name"`
	Operation string `json:"operation,omitempty"`
	Summary   string `json:"summary"`
	ContentMD string `json:"content_md"`
	Status    string `json:"status"`
	ItemUID   string `json:"item_uid,omitempty"`
}

type BotActor struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// BotIDParams addresses a single bot by ID or slug.
type BotIDParams struct {
	BotID string `json:"bot_id"`
}

type BotRuntimeSuspendParams struct {
	Suspended *bool `json:"suspended,omitempty"`
}

// BotRuntimeKeepAliveParams configures whether neowarpd stays alive without clients.
type BotRuntimeKeepAliveParams struct {
	KeepAlive bool `json:"keep_alive"`
}

type BotCreateParams struct {
	Slug                 string            `json:"slug"`
	Name                 string            `json:"name,omitempty"`
	Agent                string            `json:"agent"`
	Model                string            `json:"model,omitempty"`
	Effort               string            `json:"effort,omitempty"`
	PermissionMode       string            `json:"permission_mode,omitempty"`
	EnvID                string            `json:"env_id,omitempty"`
	WorkingDir           string            `json:"working_dir,omitempty"`
	RuntimeEnv           string            `json:"runtime_env,omitempty"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals,omitempty"`
	LookAroundEnabled    bool              `json:"look_around_enabled,omitempty"`
	TidyUpEnabled        bool              `json:"tidy_up_enabled,omitempty"`
	SkillLearningEnabled bool              `json:"skill_learning_enabled,omitempty"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	AGUIAuthToken        string            `json:"agui_auth_token,omitempty"`
	TemplateID           string            `json:"template_id,omitempty"`
	Soul                 string            `json:"soul,omitempty"`
	SelectedSkills       []string          `json:"selected_skills,omitempty"`
}

type BotListResult struct {
	Bots      []BotRecord `json:"bots"`
	Suspended bool        `json:"suspended,omitempty"`
}

type BotUpdateParams struct {
	BotID                string            `json:"bot_id"`
	Name                 *string           `json:"name,omitempty"`
	Agent                *string           `json:"agent,omitempty"`
	Model                *string           `json:"model,omitempty"`
	Effort               *string           `json:"effort,omitempty"`
	PermissionMode       *string           `json:"permission_mode,omitempty"`
	EnvID                *string           `json:"env_id,omitempty"`
	WorkingDir           *string           `json:"working_dir,omitempty"`
	RuntimeEnv           *string           `json:"runtime_env,omitempty"`
	AllowWorkerApprovals *bool             `json:"allow_worker_approvals,omitempty"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	ReplaceCLIOverrides  bool              `json:"replace_cli_overrides,omitempty"`
	AGUIAuthToken        string            `json:"agui_auth_token,omitempty"`
	ClearAGUIAuthToken   bool              `json:"clear_agui_auth_token,omitempty"`
	Paused               *bool             `json:"paused,omitempty"`
	LookAroundEnabled    *bool             `json:"look_around_enabled,omitempty"`
	TidyUpEnabled        *bool             `json:"tidy_up_enabled,omitempty"`
	SkillLearningEnabled *bool             `json:"skill_learning_enabled,omitempty"`
}

type BotDeleteParams struct {
	BotID       string `json:"bot_id"`
	RemoveFiles bool   `json:"remove_files,omitempty"`
}

type BotSessionRecord struct {
	BotID            string `json:"bot_id"`
	ChatID           string `json:"chat_id"`
	SessionID        string `json:"session_id"`
	Title            string `json:"title"`
	IsHome           bool   `json:"is_home,omitempty"`
	Kind             string `json:"kind"`
	LastActivityAt   string `json:"last_activity_at,omitempty"`
	CreatedAt        string `json:"created_at,omitempty"`
	IsRunning        bool   `json:"is_running,omitempty"`
	ActiveTurnItemID string `json:"active_turn_item_id,omitempty"`
	QueuedCount      int    `json:"queued_count,omitempty"`
	IdleSeconds      *int64 `json:"idle_seconds,omitempty"`
	LastActivityAgo  string `json:"last_activity_ago,omitempty"`
}

type BotSessionCreateParams struct {
	BotID        string `json:"bot_id"`
	ChatID       string `json:"chat_id,omitempty"`
	Title        string `json:"title,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
	IsHome       bool   `json:"is_home,omitempty"`
}

type BotSessionListParams struct {
	BotID string `json:"bot_id,omitempty"`
}

type BotSessionListResult struct {
	Sessions []BotSessionRecord `json:"sessions"`
}

type BotSessionRenameParams struct {
	BotID  string `json:"bot_id"`
	ChatID string `json:"chat_id"`
	Title  string `json:"title"`
}

type BotSessionDeleteParams struct {
	BotID  string `json:"bot_id"`
	ChatID string `json:"chat_id"`
}

type BotItemListParams struct {
	BotID         string   `json:"bot_id,omitempty"`
	Statuses      []string `json:"statuses,omitempty"`
	IncludeClosed bool     `json:"include_closed,omitempty"`
	LinkRef       string   `json:"link_ref,omitempty"`
	Limit         int      `json:"limit,omitempty"`
}

type BotItemListResult struct {
	Items []BotItem `json:"items"`
}

type BotItemShowParams struct {
	ItemUID string `json:"item_uid"`
}

type BotItemEvent struct {
	ID        int64          `json:"id"`
	ItemUID   string         `json:"item_uid"`
	Kind      string         `json:"kind"`
	Actor     BotActor       `json:"actor"`
	Data      map[string]any `json:"data,omitempty"`
	CreatedAt string         `json:"created_at,omitempty"`
}

type BotItemLink struct {
	ItemUID   string         `json:"item_uid"`
	Kind      string         `json:"kind"`
	Ref       string         `json:"ref"`
	Label     string         `json:"label,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	CreatedAt string         `json:"created_at,omitempty"`
}

type BotItemShowResult struct {
	Item   BotItem        `json:"item"`
	Events []BotItemEvent `json:"events,omitempty"`
	Links  []BotItemLink  `json:"links,omitempty"`
}

type BotItemCommentParams struct {
	ItemUID   string   `json:"item_uid"`
	Text      string   `json:"text"`
	Why       string   `json:"why,omitempty"`
	Files     []string `json:"files,omitempty"`
	Actor     BotActor `json:"actor,omitempty"`
	QueueMail bool     `json:"queue_mail,omitempty"`
}

type BotItemSnoozeParams struct {
	ItemUID         string   `json:"item_uid"`
	SnoozedUntil    string   `json:"snoozed_until"`
	ExpectedVersion int64    `json:"expected_version,omitempty"`
	Actor           BotActor `json:"actor,omitempty"`
}

type BotSkillProposalListParams struct {
	BotID  string `json:"bot_id,omitempty"`
	Status string `json:"status,omitempty"`
}

type BotSkillProposalListResult struct {
	Proposals []SkillProposal `json:"proposals"`
}

type BotSkillProposalIDParams struct {
	ProposalID string `json:"proposal_id"`
}

type ApprovalListResult struct {
	Approvals []PendingApproval `json:"approvals"`
}

type ApprovalResolveParams struct {
	RequestID string `json:"request_id"`
	Decision  string `json:"decision"`
	Actor     string `json:"actor,omitempty"`
	SingleUse bool   `json:"single_use,omitempty"`
}

type ChatAttachmentRef struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Path      string `json:"path"`
	MimeType  string `json:"mime_type,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

type ChatAttachmentUploadParams struct {
	SessionID  string `json:"session_id,omitempty"`
	Name       string `json:"name,omitempty"`
	SourcePath string `json:"source_path,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
}

type ChatAttachmentUploadResult struct {
	Attachment   ChatAttachmentRef `json:"attachment"`
	Deduplicated bool              `json:"deduplicated,omitempty"`
}

type BotImportSource struct {
	App     string `json:"app"`
	Label   string `json:"label"`
	RootDir string `json:"root_dir"`
}

type BotImportDetectParams struct {
	HomeDir    string `json:"home_dir,omitempty"`
	AppDataDir string `json:"app_data_dir,omitempty"`
}

type BotImportDetectResult struct {
	Sources []BotImportSource `json:"sources"`
}

type BotImportPlanParams struct {
	App     string `json:"app"`
	Label   string `json:"label,omitempty"`
	RootDir string `json:"root_dir"`
}

type BotImportPlanResult struct {
	SourceKind     string   `json:"source_kind"`
	RootDir        string   `json:"root_dir"`
	ProposedName   string   `json:"proposed_name"`
	SoulPreview    string   `json:"soul_preview,omitempty"`
	SkillsCount    int      `json:"skills_count"`
	SchedulesCount int      `json:"schedules_count"`
	RefusedSecrets []string `json:"refused_secrets,omitempty"`
}

type BotImportExecuteParams struct {
	App     string `json:"app"`
	RootDir string `json:"root_dir"`
	Slug    string `json:"slug,omitempty"`
	Name    string `json:"name,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model,omitempty"`
}

type BotImportExecuteResult struct {
	Bot               BotRecord `json:"bot"`
	SkillsImported    int       `json:"skills_imported"`
	SchedulesImported int       `json:"schedules_imported"`
	RefusedSecrets    []string  `json:"refused_secrets,omitempty"`
}

type BotExportPackageParams struct {
	BotID         string `json:"bot_id"`
	OutputPath    string `json:"output_path"`
	IncludeMemory bool   `json:"include_memory,omitempty"`
}

type BotExportPackageResult struct {
	ArchivePath string   `json:"archive_path"`
	SHA256      string   `json:"sha256"`
	FileCount   int      `json:"file_count"`
	Bytes       int64    `json:"bytes"`
	Warnings    []string `json:"warnings,omitempty"`
}

type BotImportArchiveParams struct {
	ArchivePath    string `json:"archive_path"`
	Slug           string `json:"slug,omitempty"`
	Name           string `json:"name,omitempty"`
	Agent          string `json:"agent,omitempty"`
	Model          string `json:"model,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

type BotImportArchiveResult struct {
	Bot               BotRecord `json:"bot"`
	SkillsImported    int       `json:"skills_imported"`
	SchedulesImported int       `json:"schedules_imported"`
}

type BotLookAroundRunParams struct {
	BotID     string `json:"bot_id"`
	ToolName  string `json:"tool_name,omitempty"`
	Command   string `json:"command,omitempty"`
	ReplyText string `json:"reply_text,omitempty"`
	Scheduled bool   `json:"scheduled,omitempty"`
}

type BotLookAroundRunResult struct {
	BotID            string `json:"bot_id"`
	Allowed          bool   `json:"allowed"`
	Quiet            bool   `json:"quiet,omitempty"`
	Status           string `json:"status"`
	Summary          string `json:"summary,omitempty"`
	Reason           string `json:"reason,omitempty"`
	RanAt            string `json:"ran_at"`
	SessionID        string `json:"session_id,omitempty"`
	SuggestionsAdded int    `json:"suggestions_added,omitempty"`
}

type BotTidyUpRunParams struct {
	BotID     string `json:"bot_id"`
	ReplyText string `json:"reply_text,omitempty"`
}

type BotTidyUpRunResult struct {
	BotID         string   `json:"bot_id"`
	SnapshotLines int      `json:"snapshot_lines"`
	AppliedOps    int      `json:"applied_ops"`
	Errors        []string `json:"errors,omitempty"`
	NewVersion    int64    `json:"new_version,omitempty"`
}

type BotChiefNeedsYou struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	BotID   string `json:"bot_id"`
	Summary string `json:"summary"`
	Urgency string `json:"urgency,omitempty"`
}

type BotChiefEntry struct {
	Section string `json:"section"`
	BotID   string `json:"bot_id"`
	Summary string `json:"summary"`
}

type BotChiefDigestResult struct {
	GeneratedAt   string             `json:"generated_at"`
	NeedsYouCount int                `json:"needs_you_count"`
	NeedsYou      []BotChiefNeedsYou `json:"needs_you,omitempty"`
	Highlights    []BotChiefEntry    `json:"highlights,omitempty"`
}

type BotScheduleRecord struct {
	TriggerID           string `json:"trigger_id"`
	BotID               string `json:"bot_id"`
	Name                string `json:"name"`
	Schedule            string `json:"schedule"`
	Prompt              string `json:"prompt,omitempty"`
	Enabled             bool   `json:"enabled"`
	NextRunAt           string `json:"next_run_at,omitempty"`
	LastRunAt           string `json:"last_run_at,omitempty"`
	LastSessionID       string `json:"last_session_id,omitempty"`
	ConsecutiveFailures int    `json:"consecutive_failures,omitempty"`
	AutoDisabled        bool   `json:"auto_disabled,omitempty"`
}

type BotScheduleListParams struct {
	BotID string `json:"bot_id,omitempty"`
}

type BotScheduleListResult struct {
	Schedules []BotScheduleRecord `json:"schedules"`
}

type BotScheduleSetParams struct {
	TriggerID      string `json:"trigger_id"`
	BotID          string `json:"bot_id"`
	Name           string `json:"name,omitempty"`
	Schedule       string `json:"schedule,omitempty"`
	Prompt         string `json:"prompt,omitempty"`
	Enabled        bool   `json:"enabled"`
	OptInConfirmed bool   `json:"opt_in_confirmed,omitempty"`
	ConfirmedBy    string `json:"confirmed_by,omitempty"`
	Remove         bool   `json:"remove,omitempty"`
}

type BotScheduleRunParams struct {
	TriggerID string `json:"trigger_id"`
}

type BotScheduleRunResult struct {
	TriggerID string `json:"trigger_id"`
	BotID     string `json:"bot_id"`
	SessionID string `json:"session_id,omitempty"`
	ChatID    string `json:"chat_id,omitempty"`
	Status    string `json:"status"`
	RanAt     string `json:"ran_at"`
}

type BotSuggestionRecord struct {
	ID        string `json:"id"`
	BotID     string `json:"bot_id"`
	Title     string `json:"title"`
	Why       string `json:"why,omitempty"`
	Ask       string `json:"ask,omitempty"`
	Link      string `json:"link,omitempty"`
	Source    string `json:"source,omitempty"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at,omitempty"`
}

type BotSuggestListParams struct {
	BotID string `json:"bot_id"`
}

type BotSuggestListResult struct {
	Suggestions   []BotSuggestionRecord `json:"suggestions"`
	LastLookedAt  string                `json:"last_looked_at,omitempty"`
	LastSessionID string                `json:"last_session_id,omitempty"`
	Running       bool                  `json:"running,omitempty"`
}

type BotSuggestAddParams struct {
	BotID  string `json:"bot_id"`
	Title  string `json:"title"`
	Why    string `json:"why,omitempty"`
	Ask    string `json:"ask,omitempty"`
	Link   string `json:"link,omitempty"`
	Source string `json:"source,omitempty"`
}

type BotSuggestIDParams struct {
	BotID        string `json:"bot_id"`
	SuggestionID string `json:"suggestion_id"`
}

type BotSuggestStartResult struct {
	Suggestion BotSuggestionRecord `json:"suggestion"`
	Session    BotSessionRecord    `json:"session"`
}

type BotToolRecord struct {
	Name        string            `json:"name"`
	Kind        string            `json:"kind"`
	URL         string            `json:"url,omitempty"`
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	AuthMode    string            `json:"auth_mode,omitempty"`
	AuthHeader  string            `json:"auth_header,omitempty"`
	Connected   bool              `json:"connected"`
	NeedsSignIn bool              `json:"needs_sign_in,omitempty"`
	Problem     string            `json:"problem,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
}

type BotToolsListParams struct {
	BotID string `json:"bot_id"`
}

type BotToolsListResult struct {
	Tools []BotToolRecord `json:"tools"`
}

type BotToolUpsertParams struct {
	BotID      string            `json:"bot_id"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	URL        string            `json:"url,omitempty"`
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	AuthMode   string            `json:"auth_mode,omitempty"`
	AuthHeader string            `json:"auth_header,omitempty"`
	APIKey     string            `json:"api_key,omitempty"`
}

type BotToolDeleteParams struct {
	BotID string `json:"bot_id"`
	Name  string `json:"name"`
}

type BotToolOAuthStartParams struct {
	BotID string `json:"bot_id"`
	Name  string `json:"name"`
}

type BotToolOAuthStartResult struct {
	BotID   string `json:"bot_id"`
	Name    string `json:"name"`
	AuthURL string `json:"auth_url"`
}

type BotSkillRecord struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source"`
	Enabled     bool   `json:"enabled"`
}

type BotSkillsListParams struct {
	BotID string `json:"bot_id"`
}

type BotSkillsListResult struct {
	Own    []BotSkillRecord `json:"own"`
	Linked []BotSkillRecord `json:"linked"`
}

type BotMemoryHistoryRecord struct {
	ID         string `json:"id"`
	Version    int64  `json:"version"`
	AuthorKind string `json:"author_kind"`
	Summary    string `json:"summary"`
	CreatedAt  string `json:"created_at"`
	Undoable   bool   `json:"undoable"`
}

type BotMemoryListParams struct {
	BotID string `json:"bot_id"`
}

type BotMemoryListResult struct {
	MemoryText  string                   `json:"memory_text"`
	TopicsCount int                      `json:"topics_count"`
	History     []BotMemoryHistoryRecord `json:"history"`
}

type BotMemoryUndoParams struct {
	BotID     string `json:"bot_id"`
	HistoryID string `json:"history_id"`
}

type BotMemoryUndoResult struct {
	Undone bool `json:"undone"`
}

type BotEnvDiscoverParams struct {
	EnvID      string `json:"env_id,omitempty"`
	WorkingDir string `json:"working_dir,omitempty"`
}

type BotRuntimeEnvOption struct {
	Spec   string `json:"spec"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

type BotEnvDiscoverResult struct {
	EnvID       string                `json:"env_id,omitempty"`
	WorkingDir  string                `json:"working_dir,omitempty"`
	RuntimeEnvs []BotRuntimeEnvOption `json:"runtime_envs"`
}
