package rpcv1

// BotRecord is the wire DTO for a registered local bot returned by bot.* RPCs.
type BotRecord struct {
	ID                   string            `json:"id"`
	Slug                 string            `json:"slug"`
	Name                 string            `json:"name"`
	Agent                string            `json:"agent"`
	Model                string            `json:"model,omitempty"`
	Effort               string            `json:"effort,omitempty"`
	PermissionMode       string            `json:"permission_mode"`
	Folder               string            `json:"folder"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	Paused               bool              `json:"paused"`
	LookAroundEnabled    bool              `json:"look_around_enabled"`
	TidyUpEnabled        bool              `json:"tidy_up_enabled"`
	SkillLearningEnabled bool              `json:"skill_learning_enabled"`
	TemplateID           string            `json:"template_id,omitempty"`
}

// BotItem is the wire DTO for a local bot work item returned by bot.item.* RPCs.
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

// ApprovalPreview carries human-readable command and diff context for review.
type ApprovalPreview struct {
	Summary        string `json:"summary,omitempty"`
	CommandPreview string `json:"command_preview,omitempty"`
	DiffPreview    string `json:"diff_preview,omitempty"`
}

// PendingApproval is the wire DTO for an auditable approval request returned by
// approval.list.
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

// SkillProposal is the wire DTO for a pending or decided skill proposal.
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

// BotActor identifies who performed a bot work-item mutation.
type BotActor struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// BotIDParams addresses a single bot by ID or slug.
type BotIDParams struct {
	BotID string `json:"bot_id"`
}

// BotRuntimeSuspendParams toggles local bots runtime suspension.
type BotRuntimeSuspendParams struct {
	Suspended *bool `json:"suspended,omitempty"`
}

// BotRuntimeKeepAliveParams configures whether neowarpd stays alive without clients.
type BotRuntimeKeepAliveParams struct {
	KeepAlive bool `json:"keep_alive"`
}

// BotCreateParams specifies inputs for bot.create.
type BotCreateParams struct {
	Slug                 string            `json:"slug"`
	Name                 string            `json:"name,omitempty"`
	Agent                string            `json:"agent"`
	Model                string            `json:"model,omitempty"`
	Effort               string            `json:"effort,omitempty"`
	PermissionMode       string            `json:"permission_mode,omitempty"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals,omitempty"`
	LookAroundEnabled    bool              `json:"look_around_enabled,omitempty"`
	TidyUpEnabled        bool              `json:"tidy_up_enabled,omitempty"`
	SkillLearningEnabled bool              `json:"skill_learning_enabled,omitempty"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	TemplateID           string            `json:"template_id,omitempty"`
	Soul                 string            `json:"soul,omitempty"`
	SelectedSkills       []string          `json:"selected_skills,omitempty"`
}

// BotListResult is the response payload for bot.list.
type BotListResult struct {
	Bots      []BotRecord `json:"bots"`
	Suspended bool        `json:"suspended,omitempty"`
}

// BotUpdateParams specifies mutable bot fields for bot.update.
type BotUpdateParams struct {
	BotID                string            `json:"bot_id"`
	Name                 *string           `json:"name,omitempty"`
	Agent                *string           `json:"agent,omitempty"`
	Model                *string           `json:"model,omitempty"`
	Effort               *string           `json:"effort,omitempty"`
	PermissionMode       *string           `json:"permission_mode,omitempty"`
	AllowWorkerApprovals *bool             `json:"allow_worker_approvals,omitempty"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	ReplaceCLIOverrides  bool              `json:"replace_cli_overrides,omitempty"`
	Paused               *bool             `json:"paused,omitempty"`
	LookAroundEnabled    *bool             `json:"look_around_enabled,omitempty"`
	TidyUpEnabled        *bool             `json:"tidy_up_enabled,omitempty"`
	SkillLearningEnabled *bool             `json:"skill_learning_enabled,omitempty"`
}

// BotDeleteParams specifies inputs for bot.delete.
type BotDeleteParams struct {
	BotID       string `json:"bot_id"`
	RemoveFiles bool   `json:"remove_files,omitempty"`
}

// BotItemListParams filters bot.item.list queries.
type BotItemListParams struct {
	BotID         string   `json:"bot_id,omitempty"`
	Statuses      []string `json:"statuses,omitempty"`
	IncludeClosed bool     `json:"include_closed,omitempty"`
	LinkRef       string   `json:"link_ref,omitempty"`
	Limit         int      `json:"limit,omitempty"`
}

// BotItemListResult is the response payload for bot.item.list.
type BotItemListResult struct {
	Items []BotItem `json:"items"`
}

// BotItemShowParams addresses a single bot work item for bot.item.show.
type BotItemShowParams struct {
	ItemUID string `json:"item_uid"`
}

// BotItemShowResult decodes the item object from bot.item.show.
type BotItemShowResult struct {
	Item BotItem `json:"item"`
}

// BotItemCommentParams specifies inputs for bot.item.comment.
type BotItemCommentParams struct {
	ItemUID   string   `json:"item_uid"`
	Text      string   `json:"text"`
	Why       string   `json:"why,omitempty"`
	Files     []string `json:"files,omitempty"`
	Actor     BotActor `json:"actor,omitempty"`
	QueueMail bool     `json:"queue_mail,omitempty"`
}

// BotItemSnoozeParams specifies inputs for bot.item.snooze.
type BotItemSnoozeParams struct {
	ItemUID         string   `json:"item_uid"`
	SnoozedUntil    string   `json:"snoozed_until"`
	ExpectedVersion int64    `json:"expected_version,omitempty"`
	Actor           BotActor `json:"actor,omitempty"`
}

// BotSkillProposalListParams filters bot.skill.proposal.list queries.
type BotSkillProposalListParams struct {
	BotID  string `json:"bot_id,omitempty"`
	Status string `json:"status,omitempty"`
}

// BotSkillProposalListResult is the response payload for bot.skill.proposal.list.
type BotSkillProposalListResult struct {
	Proposals []SkillProposal `json:"proposals"`
}

// BotSkillProposalIDParams addresses a single skill proposal for approve/reject.
type BotSkillProposalIDParams struct {
	ProposalID string `json:"proposal_id"`
}

// ApprovalListResult is the response payload for approval.list.
type ApprovalListResult struct {
	Approvals []PendingApproval `json:"approvals"`
}

// ApprovalResolveParams specifies inputs for approval.resolve.
type ApprovalResolveParams struct {
	RequestID string `json:"request_id"`
	Decision  string `json:"decision"`
	Actor     string `json:"actor,omitempty"`
	SingleUse bool   `json:"single_use,omitempty"`
}

// ChatAttachmentRef describes one staged or referenced chat attachment.
type ChatAttachmentRef struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Path      string `json:"path"`
	MimeType  string `json:"mime_type,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

// ChatAttachmentUploadParams specifies inputs for chat.attachment.upload.
type ChatAttachmentUploadParams struct {
	SessionID  string `json:"session_id,omitempty"`
	Name       string `json:"name,omitempty"`
	SourcePath string `json:"source_path,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
}

// ChatAttachmentUploadResult is the response payload for chat.attachment.upload.
type ChatAttachmentUploadResult struct {
	Attachment   ChatAttachmentRef `json:"attachment"`
	Deduplicated bool              `json:"deduplicated,omitempty"`
}

// BotImportSource identifies one detected external bot directory for import.
type BotImportSource struct {
	App     string `json:"app"`
	Label   string `json:"label"`
	RootDir string `json:"root_dir"`
}

// BotImportDetectParams optionally overrides scan directories for bot.import.detect.
type BotImportDetectParams struct {
	HomeDir    string `json:"home_dir,omitempty"`
	AppDataDir string `json:"app_data_dir,omitempty"`
}

// BotImportDetectResult lists detected external bot import sources.
type BotImportDetectResult struct {
	Sources []BotImportSource `json:"sources"`
}

// BotImportPlanParams selects one import source for dry-run inspection.
type BotImportPlanParams struct {
	App     string `json:"app"`
	Label   string `json:"label,omitempty"`
	RootDir string `json:"root_dir"`
}

// BotImportPlanResult summarizes sanitized items and refused secret files.
type BotImportPlanResult struct {
	SourceKind     string   `json:"source_kind"`
	RootDir        string   `json:"root_dir"`
	ProposedName   string   `json:"proposed_name"`
	SoulPreview    string   `json:"soul_preview,omitempty"`
	SkillsCount    int      `json:"skills_count"`
	SchedulesCount int      `json:"schedules_count"`
	RefusedSecrets []string `json:"refused_secrets,omitempty"`
}

// BotImportExecuteParams creates a bot from a detected external import source.
type BotImportExecuteParams struct {
	App     string `json:"app"`
	RootDir string `json:"root_dir"`
	Slug    string `json:"slug,omitempty"`
	Name    string `json:"name,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model,omitempty"`
}

// BotImportExecuteResult summarizes a completed safe bot import.
type BotImportExecuteResult struct {
	Bot               BotRecord `json:"bot"`
	SkillsImported    int       `json:"skills_imported"`
	SchedulesImported int       `json:"schedules_imported"`
	RefusedSecrets    []string  `json:"refused_secrets,omitempty"`
}

// BotExportPackageParams specifies inputs for bot.export.package.
type BotExportPackageParams struct {
	BotID         string `json:"bot_id"`
	OutputPath    string `json:"output_path"`
	IncludeMemory bool   `json:"include_memory,omitempty"`
}

// BotExportPackageResult summarizes a sanitized .tar.gz bot export archive.
type BotExportPackageResult struct {
	ArchivePath string   `json:"archive_path"`
	SHA256      string   `json:"sha256"`
	FileCount   int      `json:"file_count"`
	Bytes       int64    `json:"bytes"`
	Warnings    []string `json:"warnings,omitempty"`
}

// BotImportArchiveParams specifies inputs for bot.import.archive.
type BotImportArchiveParams struct {
	ArchivePath    string `json:"archive_path"`
	Slug           string `json:"slug,omitempty"`
	Name           string `json:"name,omitempty"`
	Agent          string `json:"agent,omitempty"`
	Model          string `json:"model,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// BotImportArchiveResult summarizes an imported .tar.gz bot archive.
type BotImportArchiveResult struct {
	Bot               BotRecord `json:"bot"`
	SkillsImported    int       `json:"skills_imported"`
	SchedulesImported int       `json:"schedules_imported"`
}

// BotLookAroundRunParams triggers an on-demand or scheduled Look Around check.
type BotLookAroundRunParams struct {
	BotID     string `json:"bot_id"`
	ToolName  string `json:"tool_name,omitempty"`
	Command   string `json:"command,omitempty"`
	ReplyText string `json:"reply_text,omitempty"`
	Scheduled bool   `json:"scheduled,omitempty"`
}

// BotLookAroundRunResult reports the outcome of a Look Around check.
type BotLookAroundRunResult struct {
	BotID   string `json:"bot_id"`
	Allowed bool   `json:"allowed"`
	Quiet   bool   `json:"quiet,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
	Reason  string `json:"reason,omitempty"`
	RanAt   string `json:"ran_at"`
}

// BotTidyUpRunParams runs bounded memory tidy-up for a bot.
type BotTidyUpRunParams struct {
	BotID     string `json:"bot_id"`
	ReplyText string `json:"reply_text,omitempty"`
}

// BotTidyUpRunResult reports the outcome of a memory tidy-up pass.
type BotTidyUpRunResult struct {
	BotID         string   `json:"bot_id"`
	SnapshotLines int      `json:"snapshot_lines"`
	AppliedOps    int      `json:"applied_ops"`
	Errors        []string `json:"errors,omitempty"`
	NewVersion    int64    `json:"new_version,omitempty"`
}

// BotChiefNeedsYou summarizes one Chief-of-Staff needs-you entry.
type BotChiefNeedsYou struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	BotID   string `json:"bot_id"`
	Summary string `json:"summary"`
	Urgency string `json:"urgency,omitempty"`
}

// BotChiefEntry summarizes one Chief-of-Staff digest highlight.
type BotChiefEntry struct {
	Section string `json:"section"`
	BotID   string `json:"bot_id"`
	Summary string `json:"summary"`
}

// BotChiefDigestResult is the response payload for bot.chief_of_staff.digest.
type BotChiefDigestResult struct {
	GeneratedAt   string             `json:"generated_at"`
	NeedsYouCount int                `json:"needs_you_count"`
	NeedsYou      []BotChiefNeedsYou `json:"needs_you,omitempty"`
	Highlights    []BotChiefEntry    `json:"highlights,omitempty"`
}

// BotScheduleRecord describes one registered bot routine schedule.
type BotScheduleRecord struct {
	TriggerID           string `json:"trigger_id"`
	BotID               string `json:"bot_id"`
	Name                string `json:"name"`
	Schedule            string `json:"schedule"`
	Enabled             bool   `json:"enabled"`
	NextRunAt           string `json:"next_run_at,omitempty"`
	ConsecutiveFailures int    `json:"consecutive_failures,omitempty"`
	AutoDisabled        bool   `json:"auto_disabled,omitempty"`
}

// BotScheduleListParams filters bot.schedule.list queries.
type BotScheduleListParams struct {
	BotID string `json:"bot_id,omitempty"`
}

// BotScheduleListResult is the response payload for bot.schedule.list.
type BotScheduleListResult struct {
	Schedules []BotScheduleRecord `json:"schedules"`
}

// BotScheduleSetParams registers, updates, or removes one bot routine schedule.
type BotScheduleSetParams struct {
	TriggerID      string `json:"trigger_id"`
	BotID          string `json:"bot_id"`
	Name           string `json:"name,omitempty"`
	Schedule       string `json:"schedule,omitempty"`
	Enabled        bool   `json:"enabled"`
	OptInConfirmed bool   `json:"opt_in_confirmed,omitempty"`
	ConfirmedBy    string `json:"confirmed_by,omitempty"`
	Remove         bool   `json:"remove,omitempty"`
}
