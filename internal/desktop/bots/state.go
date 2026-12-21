package bots

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/egoist/mygo/ui"
)

const (
	// NeedsYouCap is the default visible row cap for non-approval Needs you items.
	NeedsYouCap = 5
)

// WorkerState enumerates the 6 native worker indicator states shown in the
// sidebar Bots tree.
type WorkerState string

const (
	WorkerRunning     WorkerState = "running"
	WorkerNeedsYou    WorkerState = "needs-you"
	WorkerAskingBot   WorkerState = "asking-bot"
	WorkerUnreachable WorkerState = "unreachable"
	WorkerDone        WorkerState = "done"
	WorkerFailed      WorkerState = "failed"
)

// BotWorkerNode represents one worker row nested under a Bot chat or group.
type BotWorkerNode struct {
	ID                string
	DispatchID        string
	Title             string
	State             WorkerState
	StartedAt         time.Time
	SettledAt         time.Time
	WorktreePath      string
	Branch            string
	HasDiff           bool
	UsageLimitStopped bool
	Note              string
}

// BotChatNode represents a direct chat thread under a Bot in the sidebar tree.
type BotChatNode struct {
	ID        string
	Title     string
	NeedsYou  int
	Running   int
	IsDefault bool
	Workers   []BotWorkerNode
}

// BotGroupNode represents a pure-local multi-bot group row in the sidebar tree.
type BotGroupNode struct {
	ID          string
	Name        string
	MemberNames []string
	NeedsYou    int
	Running     int
	Workers     []BotWorkerNode
}

// BotSummary describes one Bot entry rendered in the sidebar tree and headers.
type BotSummary struct {
	ID                string
	Slug              string
	Name              string
	Agent             string
	Model             string
	Paused            bool
	UsageLimitStopped bool
	NeedsYouCount     int
	RunningCount      int
	Chats             []BotChatNode
	Groups            []BotGroupNode
}

// NeedKind classifies rows displayed in the unified Needs you section.
type NeedKind string

const (
	NeedApproval      NeedKind = "approval"
	NeedQuestion      NeedKind = "question"
	NeedItem          NeedKind = "item"
	NeedSkillProposal NeedKind = "skill-proposal"
)

// QuickOption represents a structured one-click answer button on a Needs you
// question or Work Item detail screen.
type QuickOption struct {
	Label       string
	Detail      string
	Recommended bool
}

// NeedRow is one unified action row inside a Bot's or Chief of Staff's Needs you list.
type NeedRow struct {
	Key              string
	BotID            string
	BotName          string
	Kind             NeedKind
	Approval         bool
	Title            string
	Detail           string
	CommandChip      string
	ApprovalID       string
	ItemID           string
	ItemNumber       int
	SessionID        string
	WorkerID         string
	ProposalID       string
	ProposalSkill    string
	ProposalOp       string
	ProposalDiff     string
	ProposalEvidence string
	QuickOptions     []QuickOption
}

// NeedsYouFoldResult is the deterministic visibility plan for Needs you rows.
type NeedsYouFoldResult struct {
	Ordered []NeedRow
	Visible []NeedRow
	Hidden  int
	Folds   bool
}

// ComputeNeedsYouFold orders approvals first (never folded) and caps remaining
// rows at NeedsYouCap unless expanded or showAll is set, always keeping focusedKey.
func ComputeNeedsYouFold(
	rows []NeedRow,
	expanded bool,
	focusedKey string,
	showAll bool,
) NeedsYouFoldResult {
	approvals := make([]NeedRow, 0, len(rows))
	others := make([]NeedRow, 0, len(rows))
	for _, r := range rows {
		if r.Approval || r.Kind == NeedApproval {
			r.Approval = true
			approvals = append(approvals, r)
		} else {
			others = append(others, r)
		}
	}
	ordered := make([]NeedRow, 0, len(rows))
	ordered = append(ordered, approvals...)
	ordered = append(ordered, others...)

	capShown := max(NeedsYouCap, len(approvals))
	folds := !showAll && len(ordered) > capShown
	if !folds || expanded {
		return NeedsYouFoldResult{
			Ordered: ordered,
			Visible: ordered,
			Hidden:  0,
			Folds:   folds,
		}
	}

	visible := slices.Clone(ordered[:capShown])
	if focusedKey != "" && !slices.ContainsFunc(visible, func(r NeedRow) bool { return r.Key == focusedKey }) {
		if idx := slices.IndexFunc(ordered[capShown:], func(r NeedRow) bool { return r.Key == focusedKey }); idx >= 0 {
			visible = append(visible, ordered[capShown+idx])
		}
	}
	return NeedsYouFoldResult{
		Ordered: ordered,
		Visible: visible,
		Hidden:  len(ordered) - len(visible),
		Folds:   true,
	}
}

// ItemLinkChip represents a linked PR, worker, or file chip on a Work Item.
type ItemLinkChip struct {
	Kind   string
	Label  string
	Target string
	Status string
}

// WorkItemAsk models one structured question inside a Work Item detail screen.
type WorkItemAsk struct {
	ID       string
	Question string
	Multi    bool
	Options  []QuickOption
}

// WorkItemEventView models one activity event/comment inside a Work Item detail screen.
type WorkItemEventView struct {
	ID        int64
	Kind      string
	ActorKind string
	Text      string
	CreatedAt string
}

// WorkItemView describes a Bot Work Item shown in Bot Home and item detail view.
type WorkItemView struct {
	ID           string
	BotID        string
	Number       int
	Version      int64
	Title        string
	Status       string
	Urgency      string
	Note         string
	SnoozedUntil string
	Links        []ItemLinkChip
	Asks         []WorkItemAsk
	Events       []WorkItemEventView
}

// UpNextSuggestion describes one read-only Look-Around suggestion card.
type UpNextSuggestion struct {
	ID      string
	BotID   string
	Title   string
	Summary string
	Ask     string
	Source  string
}

// UpcomingAutomation describes one scheduled Cron, --once, or PR Watch automation.
type UpcomingAutomation struct {
	ID            string
	BotID         string
	Name          string
	Schedule      string
	Prompt        string
	NextRunHint   string
	LastRunAt     string
	LastSessionID string
	Paused        bool
	Kind          string
}

// MemoryHistoryEntry describes one reversible memory edit recorded in bot_memory_history.
type MemoryHistoryEntry struct {
	ID         string
	Version    int
	AuthorKind string
	Summary    string
	CreatedAt  string
	CanUndo    bool
}

// BotToolEntry describes one MCP tool configured on a Bot.
type BotToolEntry struct {
	ID          string
	Name        string
	Kind        string
	URL         string
	Command     string
	Args        []string
	AuthKind    string
	AuthHeader  string
	Connected   bool
	NeedsSignIn bool
	StatusLabel string
	Problem     string
}

// BotSkillEntry describes one own or linked skill attached to a Bot.
type BotSkillEntry struct {
	Name        string
	Description string
	Source      string
	Linked      bool
	Enabled     bool
}

// BotModelOption describes one selectable model returned by the daemon catalog.
type BotModelOption struct {
	ID       string
	Label    string
	Subtitle string
	Efforts  []string
}

// BotSettingsData holds the editable settings snapshot for one Bot drill-in view.
type BotSettingsData struct {
	BotID                string
	Name                 string
	Agent                string
	Model                string
	Effort               string
	PermissionMode       string
	CodexHome            string
	PiAgentDir           string
	ClaudeConfigDir      string
	GeminiDir            string
	AllowWorkerApprovals bool
	LookAroundEnabled    bool
	LookAroundSchedule   string
	TidyUpEnabled        bool
	SkillLearningEnabled bool
	SoulText             string
	MemoryText           string
	MemoryTopicsCount    int
	MemoryHistory        []MemoryHistoryEntry
	Tools                []BotToolEntry
	OwnSkills            []BotSkillEntry
	LinkedSkills         []BotSkillEntry
	Paused               bool
}

// BotTemplate describes a built-in starter Bot template with selectable skills.
type BotTemplate struct {
	ID          string
	Name        string
	Description string
	Agent       string
	SoulPrompt  string
	Skills      []BotSkillEntry
}

func BuiltInTemplates() []BotTemplate {
	return []BotTemplate{
		{
			ID:          "code-reviewer",
			Name:        "Code Reviewer",
			Description: "Watches local PRs, reviews diffs, and surfaces actionable feedback.",
			Agent:       "codex",
			SoulPrompt:  "Review diffs thoroughly, prioritize correctness and regressions.",
			Skills: []BotSkillEntry{
				{Name: "pr-review", Description: "Structured PR diff review checklist", Enabled: true},
				{Name: "test-triage", Description: "Isolate flaky and failing test causes", Enabled: true},
			},
		},
		{
			ID:          "repo-maintainer",
			Name:        "Repo Maintainer",
			Description: "Keeps issues, dependencies, and nightly tidy-ups organized.",
			Agent:       "pi",
			SoulPrompt:  "Track work items, verify build health, and summarize concise next steps.",
			Skills: []BotSkillEntry{
				{Name: "work-items", Description: "Keep work item statuses and links current", Enabled: true},
				{Name: "release-notes", Description: "Draft changelog notes from merged commits", Enabled: false},
			},
		},
		{
			ID:          "research-assistant",
			Name:        "Research Assistant",
			Description: "Investigates architectures, benchmarks, and drafts local notes.",
			Agent:       "agy",
			SoulPrompt:  "Inspect codebases carefully and cite exact file and line evidence.",
			Skills: []BotSkillEntry{
				{Name: "code-audit", Description: "Trace call graphs and architecture boundaries", Enabled: true},
			},
		},
	}
}

// ImportSourceOption describes one detected external bot directory.
type ImportSourceOption struct {
	App     string
	Label   string
	RootDir string
}

// ImportPlanSummary previews an offline import from Orca/OpenBot/OpenClaw/Hermes.
type ImportPlanSummary struct {
	SourceKind     string
	SourcePath     string
	ProposedName   string
	SkillsCount    int
	SchedulesCount int
	RefusedSecrets []string
}

// KickoffStepStatus classifies each step in the new-Bot submission state.
type KickoffStepStatus string

const (
	KickoffPending KickoffStepStatus = "pending"
	KickoffRunning KickoffStepStatus = "running"
	KickoffDone    KickoffStepStatus = "done"
	KickoffFailed  KickoffStepStatus = "failed"
)

// KickoffState tracks in-flight new-Bot creation and retryable failures.
type KickoffState struct {
	Active       bool
	BotID        string
	BotName      string
	CreateStatus KickoffStepStatus
	StartStatus  KickoffStepStatus
	FirstMsg     KickoffStepStatus
	ErrorText    string
}

// DigestEntry is one categorized item in the Chief of Staff digest.
type DigestEntry struct {
	ID      string
	BotID   string
	BotName string
	Title   string
	Detail  string
	ItemID  string
}

// ChiefOfStaffDigest groups cross-bot Needs you items and the 4 status buckets.
type ChiefOfStaffDigest struct {
	Needs        []NeedRow
	Now          []DigestEntry
	Today        []DigestEntry
	BeingHandled []DigestEntry
	Done         []DigestEntry
}

type CreateBotRequest struct {
	Mode           string
	Name           string
	Agent          string
	Model          string
	Effort         string
	TemplateID     string
	Purpose        string
	SelectedSkills []string
	ImportSource   string
}

type ScheduleUpsertRequest struct {
	TriggerID string
	BotID     string
	Name      string
	Schedule  string
	Prompt    string
	Enabled   bool
}

type UpsertToolRequest struct {
	BotID      string
	Name       string
	Kind       string
	URL        string
	Command    string
	Args       []string
	AuthMode   string
	AuthHeader string
	APIKey     string
}

type DeleteBotModalState struct {
	BotID   string
	BotName string
}

type DeleteChatModalState struct {
	BotID  string
	ChatID string
	Title  string
}

type RenameModalState struct {
	Kind        string
	BotID       string
	ChatID      string
	CurrentName string
}

type ScheduleModalState struct {
	BotID     string
	TriggerID string
	Name      string
	Schedule  string
	Prompt    string
	Enabled   bool
}

type ToolModalState struct {
	BotID string
}

// BotActions defines the decoupled host callback contract for all Bot UI surfaces.
type BotActions interface {
	SelectBot(botID string)
	OpenBotHome(botID string)
	OpenBotSettings(botID string)
	OpenChat(botID, chatID string)
	CreateChat(botID string)
	DeleteChat(botID, chatID string)
	RenameBot(botID, name string)
	RenameChat(botID, chatID, title string)
	OpenGroup(botID, groupID string)
	OpenWorkerTerminal(botID, workerID string)
	OpenWorkerDiff(botID, workerID string)
	OpenNewBotWizard()
	OpenChiefOfStaff()
	ToggleChiefOfStaff()

	ApproveNeed(botID, approvalID string)
	DenyNeed(botID, approvalID string)
	OpenNeed(row NeedRow)
	ApproveSkillProposal(botID, proposalID string)
	RejectSkillProposal(botID, proposalID string)
	LoadWorkItemDetail(botID, itemID string)
	ReplyWorkItem(botID, itemID, answer string)
	UpdateWorkItemStatus(botID, itemID, status string, unsnooze bool)
	SnoozeWorkItem(botID, itemID, duration string)
	OpenLinkChip(botID string, chip ItemLinkChip)
	StartUpNext(botID, suggestionID string)
	DismissUpNext(botID, suggestionID string)
	TriggerLookNow(botID string)
	RunAutomationNow(botID, automationID string)
	UpsertSchedule(req ScheduleUpsertRequest)
	ToggleSchedule(botID, triggerID string, enabled bool)
	DeleteSchedule(botID, triggerID string)
	OpenScheduleRun(botID, sessionID string)

	SaveBotSettings(data BotSettingsData)
	UndoMemoryEntry(botID, entryID string)
	UpsertTool(req UpsertToolRequest)
	ConnectToolOAuth(botID, toolID string)
	RemoveTool(botID, toolID string)
	ToggleBotPaused(botID string, paused bool)
	DeleteBot(botID string)
	DeleteBotWithOptions(botID string, removeFiles bool)

	CreateBot(req CreateBotRequest)
	RetryKickoff(botID string)
	OpenDigestEntry(entry DigestEntry)
	RequestBotModels(agent string)
	RefreshImportSources(customPath string)
	BrowseFolder(title string, onPicked func(path string))
}

type CallbackActions struct {
	OnSelectBot            func(botID string)
	OnOpenBotHome          func(botID string)
	OnOpenBotSettings      func(botID string)
	OnOpenChat             func(botID, chatID string)
	OnCreateChat           func(botID string)
	OnDeleteChat           func(botID, chatID string)
	OnRenameBot            func(botID, name string)
	OnRenameChat           func(botID, chatID, title string)
	OnOpenGroup            func(botID, groupID string)
	OnOpenWorkerTerminal   func(botID, workerID string)
	OnOpenWorkerDiff       func(botID, workerID string)
	OnOpenNewBotWizard     func()
	OnOpenChiefOfStaff     func()
	OnToggleChiefOfStaff   func()
	OnApproveNeed          func(botID, approvalID string)
	OnDenyNeed             func(botID, approvalID string)
	OnOpenNeed             func(row NeedRow)
	OnApproveSkillProposal func(botID, proposalID string)
	OnRejectSkillProposal  func(botID, proposalID string)
	OnLoadWorkItemDetail   func(botID, itemID string)
	OnReplyWorkItem        func(botID, itemID, answer string)
	OnUpdateWorkItemStatus func(botID, itemID, status string, unsnooze bool)
	OnSnoozeWorkItem       func(botID, itemID, duration string)
	OnOpenLinkChip         func(botID string, chip ItemLinkChip)
	OnStartUpNext          func(botID, suggestionID string)
	OnDismissUpNext        func(botID, suggestionID string)
	OnTriggerLookNow       func(botID string)
	OnRunAutomationNow     func(botID, automationID string)
	OnUpsertSchedule       func(req ScheduleUpsertRequest)
	OnToggleSchedule       func(botID, triggerID string, enabled bool)
	OnDeleteSchedule       func(botID, triggerID string)
	OnOpenScheduleRun      func(botID, sessionID string)
	OnSaveBotSettings      func(data BotSettingsData)
	OnUndoMemoryEntry      func(botID, entryID string)
	OnUpsertTool           func(req UpsertToolRequest)
	OnConnectToolOAuth     func(botID, toolID string)
	OnRemoveTool           func(botID, toolID string)
	OnToggleBotPaused      func(botID string, paused bool)
	OnDeleteBot            func(botID string)
	OnDeleteBotWithOptions func(botID string, removeFiles bool)
	OnCreateBot            func(req CreateBotRequest)
	OnRetryKickoff         func(botID string)
	OnOpenDigestEntry      func(entry DigestEntry)
	OnRequestBotModels     func(agent string)
	OnRefreshImportSources func(customPath string)
	OnBrowseFolder         func(title string, onPicked func(path string))
}

func (a *CallbackActions) SelectBot(botID string) {
	if a == nil {
		return
	}
	if a.OnSelectBot != nil {
		a.OnSelectBot(botID)
		return
	}
	if a.OnOpenBotHome != nil {
		a.OnOpenBotHome(botID)
	}
}

func (a *CallbackActions) OpenBotHome(botID string) {
	if a != nil && a.OnOpenBotHome != nil {
		a.OnOpenBotHome(botID)
	}
}

func (a *CallbackActions) OpenBotSettings(botID string) {
	if a == nil {
		return
	}
	if a.OnOpenBotSettings != nil {
		a.OnOpenBotSettings(botID)
		return
	}
	if a.OnOpenBotHome != nil {
		a.OnOpenBotHome(botID)
	}
}

func (a *CallbackActions) OpenChat(botID, chatID string) {
	if a != nil && a.OnOpenChat != nil {
		a.OnOpenChat(botID, chatID)
	}
}

func (a *CallbackActions) CreateChat(botID string) {
	if a != nil && a.OnCreateChat != nil {
		a.OnCreateChat(botID)
	}
}

func (a *CallbackActions) DeleteChat(botID, chatID string) {
	if a != nil && a.OnDeleteChat != nil {
		a.OnDeleteChat(botID, chatID)
	}
}

func (a *CallbackActions) RenameBot(botID, name string) {
	if a != nil && a.OnRenameBot != nil {
		a.OnRenameBot(botID, name)
	}
}

func (a *CallbackActions) RenameChat(botID, chatID, title string) {
	if a != nil && a.OnRenameChat != nil {
		a.OnRenameChat(botID, chatID, title)
	}
}

func (a *CallbackActions) OpenGroup(botID, groupID string) {
	if a != nil && a.OnOpenGroup != nil {
		a.OnOpenGroup(botID, groupID)
	}
}

func (a *CallbackActions) OpenWorkerTerminal(botID, workerID string) {
	if a != nil && a.OnOpenWorkerTerminal != nil {
		a.OnOpenWorkerTerminal(botID, workerID)
	}
}

func (a *CallbackActions) OpenWorkerDiff(botID, workerID string) {
	if a != nil && a.OnOpenWorkerDiff != nil {
		a.OnOpenWorkerDiff(botID, workerID)
	}
}

func (a *CallbackActions) OpenNewBotWizard() {
	if a != nil && a.OnOpenNewBotWizard != nil {
		a.OnOpenNewBotWizard()
	}
}

func (a *CallbackActions) OpenChiefOfStaff() {
	if a != nil && a.OnOpenChiefOfStaff != nil {
		a.OnOpenChiefOfStaff()
	}
}

func (a *CallbackActions) ToggleChiefOfStaff() {
	if a == nil {
		return
	}
	if a.OnToggleChiefOfStaff != nil {
		a.OnToggleChiefOfStaff()
		return
	}
	if a.OnOpenChiefOfStaff != nil {
		a.OnOpenChiefOfStaff()
	}
}

func (a *CallbackActions) ApproveNeed(botID, approvalID string) {
	if a != nil && a.OnApproveNeed != nil {
		a.OnApproveNeed(botID, approvalID)
	}
}

func (a *CallbackActions) DenyNeed(botID, approvalID string) {
	if a != nil && a.OnDenyNeed != nil {
		a.OnDenyNeed(botID, approvalID)
	}
}

func (a *CallbackActions) OpenNeed(row NeedRow) {
	if a != nil && a.OnOpenNeed != nil {
		a.OnOpenNeed(row)
	}
}

func (a *CallbackActions) ApproveSkillProposal(botID, proposalID string) {
	if a != nil && a.OnApproveSkillProposal != nil {
		a.OnApproveSkillProposal(botID, proposalID)
	}
}

func (a *CallbackActions) RejectSkillProposal(botID, proposalID string) {
	if a != nil && a.OnRejectSkillProposal != nil {
		a.OnRejectSkillProposal(botID, proposalID)
	}
}

func (a *CallbackActions) LoadWorkItemDetail(botID, itemID string) {
	if a != nil && a.OnLoadWorkItemDetail != nil {
		a.OnLoadWorkItemDetail(botID, itemID)
	}
}

func (a *CallbackActions) ReplyWorkItem(botID, itemID, answer string) {
	if a != nil && a.OnReplyWorkItem != nil {
		a.OnReplyWorkItem(botID, itemID, answer)
	}
}

func (a *CallbackActions) UpdateWorkItemStatus(botID, itemID, status string, unsnooze bool) {
	if a != nil && a.OnUpdateWorkItemStatus != nil {
		a.OnUpdateWorkItemStatus(botID, itemID, status, unsnooze)
	}
}

func (a *CallbackActions) SnoozeWorkItem(botID, itemID, duration string) {
	if a != nil && a.OnSnoozeWorkItem != nil {
		a.OnSnoozeWorkItem(botID, itemID, duration)
	}
}

func (a *CallbackActions) OpenLinkChip(botID string, chip ItemLinkChip) {
	if a != nil && a.OnOpenLinkChip != nil {
		a.OnOpenLinkChip(botID, chip)
	}
}

func (a *CallbackActions) StartUpNext(botID, suggestionID string) {
	if a != nil && a.OnStartUpNext != nil {
		a.OnStartUpNext(botID, suggestionID)
	}
}

func (a *CallbackActions) DismissUpNext(botID, suggestionID string) {
	if a != nil && a.OnDismissUpNext != nil {
		a.OnDismissUpNext(botID, suggestionID)
	}
}

func (a *CallbackActions) TriggerLookNow(botID string) {
	if a != nil && a.OnTriggerLookNow != nil {
		a.OnTriggerLookNow(botID)
	}
}

func (a *CallbackActions) RunAutomationNow(botID, automationID string) {
	if a != nil && a.OnRunAutomationNow != nil {
		a.OnRunAutomationNow(botID, automationID)
	}
}

func (a *CallbackActions) UpsertSchedule(req ScheduleUpsertRequest) {
	if a != nil && a.OnUpsertSchedule != nil {
		a.OnUpsertSchedule(req)
	}
}

func (a *CallbackActions) ToggleSchedule(botID, triggerID string, enabled bool) {
	if a != nil && a.OnToggleSchedule != nil {
		a.OnToggleSchedule(botID, triggerID, enabled)
	}
}

func (a *CallbackActions) DeleteSchedule(botID, triggerID string) {
	if a != nil && a.OnDeleteSchedule != nil {
		a.OnDeleteSchedule(botID, triggerID)
	}
}

func (a *CallbackActions) OpenScheduleRun(botID, sessionID string) {
	if a != nil && a.OnOpenScheduleRun != nil {
		a.OnOpenScheduleRun(botID, sessionID)
	}
}

func (a *CallbackActions) SaveBotSettings(data BotSettingsData) {
	if a != nil && a.OnSaveBotSettings != nil {
		a.OnSaveBotSettings(data)
	}
}

func (a *CallbackActions) UndoMemoryEntry(botID, entryID string) {
	if a != nil && a.OnUndoMemoryEntry != nil {
		a.OnUndoMemoryEntry(botID, entryID)
	}
}

func (a *CallbackActions) UpsertTool(req UpsertToolRequest) {
	if a != nil && a.OnUpsertTool != nil {
		a.OnUpsertTool(req)
	}
}

func (a *CallbackActions) ConnectToolOAuth(botID, toolID string) {
	if a != nil && a.OnConnectToolOAuth != nil {
		a.OnConnectToolOAuth(botID, toolID)
	}
}

func (a *CallbackActions) RemoveTool(botID, toolID string) {
	if a != nil && a.OnRemoveTool != nil {
		a.OnRemoveTool(botID, toolID)
	}
}

func (a *CallbackActions) ToggleBotPaused(botID string, paused bool) {
	if a != nil && a.OnToggleBotPaused != nil {
		a.OnToggleBotPaused(botID, paused)
	}
}

func (a *CallbackActions) DeleteBot(botID string) {
	if a == nil {
		return
	}
	if a.OnDeleteBotWithOptions != nil {
		a.OnDeleteBotWithOptions(botID, false)
		return
	}
	if a.OnDeleteBot != nil {
		a.OnDeleteBot(botID)
	}
}

func (a *CallbackActions) DeleteBotWithOptions(botID string, removeFiles bool) {
	if a == nil {
		return
	}
	if a.OnDeleteBotWithOptions != nil {
		a.OnDeleteBotWithOptions(botID, removeFiles)
		return
	}
	if a.OnDeleteBot != nil {
		a.OnDeleteBot(botID)
	}
}

func (a *CallbackActions) CreateBot(req CreateBotRequest) {
	if a != nil && a.OnCreateBot != nil {
		a.OnCreateBot(req)
	}
}

func (a *CallbackActions) RetryKickoff(botID string) {
	if a != nil && a.OnRetryKickoff != nil {
		a.OnRetryKickoff(botID)
	}
}

func (a *CallbackActions) OpenDigestEntry(entry DigestEntry) {
	if a != nil && a.OnOpenDigestEntry != nil {
		a.OnOpenDigestEntry(entry)
	}
}

func (a *CallbackActions) RequestBotModels(agent string) {
	if a != nil && a.OnRequestBotModels != nil {
		a.OnRequestBotModels(agent)
	}
}

func (a *CallbackActions) RefreshImportSources(customPath string) {
	if a != nil && a.OnRefreshImportSources != nil {
		a.OnRefreshImportSources(customPath)
	}
}

func (a *CallbackActions) BrowseFolder(title string, onPicked func(path string)) {
	if a != nil && a.OnBrowseFolder != nil {
		a.OnBrowseFolder(title, onPicked)
	}
}

type wizardDraftState struct {
	mode           *ui.Signal[string]
	name           *ui.Signal[string]
	agent          *ui.Signal[string]
	model          *ui.Signal[string]
	effort         *ui.Signal[string]
	purpose        *ui.Signal[string]
	importPath     *ui.Signal[string]
	err            *ui.Signal[string]
	selectedTpl    *ui.Signal[string]
	selectedSkills *ui.Set[string]
	nameEdited     bool
	purposeEdited  bool
}

type State struct {
	Bots              *ui.Signal[[]BotSummary]
	SelectedBotID     *ui.Signal[string]
	CollapsedBots     *ui.Set[string]
	NeedsYou          *ui.Signal[[]NeedRow]
	NeedsExpanded     *ui.Signal[bool]
	WorkItems         *ui.Signal[[]WorkItemView]
	ActiveItemID      *ui.Signal[string]
	UpNext            *ui.Signal[[]UpNextSuggestion]
	LookAroundRunning *ui.Signal[bool]
	Upcoming          *ui.Signal[[]UpcomingAutomation]
	SettingsOpen      *ui.Signal[bool]
	SettingsPage      *ui.Signal[string]
	Settings          *ui.Signal[BotSettingsData]
	SettingsLoading   *ui.Signal[bool]
	Models            *ui.Signal[[]BotModelOption]
	ModelsAgent       *ui.Signal[string]
	ModelsLoading     *ui.Signal[bool]
	WizardOpen        *ui.Signal[bool]
	ImportSources     *ui.Signal[[]ImportSourceOption]
	ImportPlan        *ui.Signal[*ImportPlanSummary]
	Kickoff           *ui.Signal[KickoffState]
	ChiefOfStaff      *ui.Signal[ChiefOfStaffDigest]
	ChiefOfStaffOpen  *ui.Signal[bool]
	NowTick           *ui.Signal[time.Time]
	Notice            *ui.Signal[string]
	ExpandedProposals *ui.Set[string]

	DeleteBotModal  *ui.Signal[*DeleteBotModalState]
	DeleteChatModal *ui.Signal[*DeleteChatModalState]
	RenameModal     *ui.Signal[*RenameModalState]
	ScheduleModal   *ui.Signal[*ScheduleModalState]
	ToolModal       *ui.Signal[*ToolModalState]

	wizardMu         sync.Mutex
	wizardDraft      *wizardDraftState
	pointerNavTarget string
	openuiMu         sync.Mutex
	openuiRT         map[string]*openui.Runtime
}

func (s *State) workItemOpenUIRuntime(itemID string, slot int) *openui.Runtime {
	if s == nil {
		return openui.NewRuntime(nil)
	}
	key := fmt.Sprintf("%s#%d", itemID, slot)
	s.openuiMu.Lock()
	defer s.openuiMu.Unlock()
	if s.openuiRT == nil {
		s.openuiRT = make(map[string]*openui.Runtime)
	}
	rt, ok := s.openuiRT[key]
	if !ok {
		rt = openui.NewRuntime(nil)
		s.openuiRT[key] = rt
	}
	return rt
}

func (s *State) pruneWorkItemOpenUIRuntimes(items []WorkItemView) {
	if s == nil {
		return
	}
	s.openuiMu.Lock()
	defer s.openuiMu.Unlock()
	if len(s.openuiRT) == 0 {
		return
	}
	live := make(map[string]bool, len(items))
	for _, it := range items {
		live[it.ID] = true
	}
	for key := range s.openuiRT {
		itemID, _, _ := strings.Cut(key, "#")
		if !live[itemID] {
			delete(s.openuiRT, key)
		}
	}
}

func (s *State) clearWorkItemOpenUIRuntimes() {
	if s == nil {
		return
	}
	s.openuiMu.Lock()
	clear(s.openuiRT)
	s.openuiMu.Unlock()
}

// MarkPointerNav records the sidebar row target last activated via pointer click.
func (s *State) MarkPointerNav(target string) {
	if s == nil {
		return
	}
	s.wizardMu.Lock()
	s.pointerNavTarget = target
	s.wizardMu.Unlock()
}

// IsPointerNav reports whether target matches the most recent pointer sidebar click.
func (s *State) IsPointerNav(target string) bool {
	if s == nil || target == "" {
		return false
	}
	s.wizardMu.Lock()
	ok := s.pointerNavTarget == target
	s.wizardMu.Unlock()
	return ok
}

func (s *State) ensureWizardDraft(templates []BotTemplate) *wizardDraftState {
	s.wizardMu.Lock()
	defer s.wizardMu.Unlock()
	if s.wizardDraft != nil {
		return s.wizardDraft
	}
	tplID := ""
	var initSkills []string
	if len(templates) > 0 {
		tplID = templates[0].ID
		for _, sk := range templates[0].Skills {
			if sk.Enabled {
				initSkills = append(initSkills, sk.Name)
			}
		}
	}
	s.wizardDraft = &wizardDraftState{
		mode:           ui.NewSignal("blank"),
		name:           ui.NewSignal(""),
		agent:          ui.NewSignal("codex"),
		model:          ui.NewSignal(""),
		effort:         ui.NewSignal(""),
		purpose:        ui.NewSignal(""),
		importPath:     ui.NewSignal(""),
		err:            ui.NewSignal(""),
		selectedTpl:    ui.NewSignal(tplID),
		selectedSkills: ui.NewSet(initSkills...),
	}
	return s.wizardDraft
}

// ResetWizardDraft clears cached New Bot wizard input signals so the next dialog
// open starts from a clean blank form.
func (s *State) ResetWizardDraft() {
	if s == nil {
		return
	}
	s.wizardMu.Lock()
	s.wizardDraft = nil
	s.wizardMu.Unlock()
}

func NewState() *State {
	return &State{
		Bots:              ui.NewSignalFunc[[]BotSummary](nil, nil),
		SelectedBotID:     ui.NewSignal(""),
		CollapsedBots:     ui.NewSet[string](),
		NeedsYou:          ui.NewSignalFunc[[]NeedRow](nil, nil),
		NeedsExpanded:     ui.NewSignal(false),
		WorkItems:         ui.NewSignalFunc[[]WorkItemView](nil, nil),
		ActiveItemID:      ui.NewSignal(""),
		UpNext:            ui.NewSignalFunc[[]UpNextSuggestion](nil, nil),
		LookAroundRunning: ui.NewSignal(false),
		Upcoming:          ui.NewSignalFunc[[]UpcomingAutomation](nil, nil),
		SettingsOpen:      ui.NewSignal(false),
		SettingsPage:      ui.NewSignal("root"),
		Settings:          ui.NewSignalFunc(BotSettingsData{}, nil),
		SettingsLoading:   ui.NewSignal(false),
		Models:            ui.NewSignalFunc[[]BotModelOption](nil, nil),
		ModelsAgent:       ui.NewSignal(""),
		ModelsLoading:     ui.NewSignal(false),
		WizardOpen:        ui.NewSignal(false),
		ImportSources:     ui.NewSignalFunc[[]ImportSourceOption](nil, nil),
		ImportPlan:        ui.NewSignal[*ImportPlanSummary](nil),
		Kickoff:           ui.NewSignal(KickoffState{}),
		ChiefOfStaff:      ui.NewSignalFunc(ChiefOfStaffDigest{}, nil),
		ChiefOfStaffOpen:  ui.NewSignal(false),
		NowTick:           ui.NewSignal(time.Now()),
		Notice:            ui.NewSignal(""),
		ExpandedProposals: ui.NewSet[string](),
		DeleteBotModal:    ui.NewSignal[*DeleteBotModalState](nil),
		DeleteChatModal:   ui.NewSignal[*DeleteChatModalState](nil),
		RenameModal:       ui.NewSignal[*RenameModalState](nil),
		ScheduleModal:     ui.NewSignal[*ScheduleModalState](nil),
		ToolModal:         ui.NewSignal[*ToolModalState](nil),
	}
}

// FormatBotSessionTitle localizes default Bot session titles ("Main chat" and
// auto-numbered "Session N") while preserving custom user or prompt titles.
func FormatBotSessionTitle(t kit.Tokens, raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" || strings.EqualFold(clean, "Main chat") {
		return t.T(i18n.KeyBotsMainChat)
	}
	if n, ok := ParseAutoBotSessionNumber(clean); ok {
		return t.Tf(i18n.KeyBotsSessionN, n)
	}
	return clean
}

// ParseAutoBotSessionNumber parses an auto-generated "Session N" title.
func ParseAutoBotSessionNumber(raw string) (int, bool) {
	clean := strings.TrimSpace(raw)
	if len(clean) < len("Session 1") || !strings.EqualFold(clean[:len("Session ")], "Session ") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(clean[len("Session "):]))
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

// Module is the lazy-mounted Bots UI lifecycle container held by ADEHost.
// Calling Unmount or Suspend clears all mounted UI context bindings and timers.
type Module struct {
	State   *State
	Actions BotActions

	uiCtx       kit.MultiContextBinder
	mu          sync.Mutex
	teardownFns []func()
}

func NewModule(actions BotActions) *Module {
	return &Module{
		State:   NewState(),
		Actions: actions,
	}
}

// BindContext installs an independent mount-binding pointer for c and returns
// a cleanup callback that removes only this binding.
func (m *Module) BindContext(c *ui.Context) func() {
	if m == nil {
		return func() {}
	}
	return m.uiCtx.Bind(c)
}

// RegisterTeardown registers a resource cleanup callback invoked on Unmount/Suspend.
func (m *Module) RegisterTeardown(fn func()) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	m.teardownFns = append(m.teardownFns, fn)
	m.mu.Unlock()
}

// Post dispatches fn onto a live mounted MyGo UI context when mounted.
func (m *Module) Post(fn func()) bool {
	if m == nil {
		return false
	}
	return m.uiCtx.Post(fn)
}

// IsMounted reports whether at least one Bots UI view is currently mounted.
func (m *Module) IsMounted() bool {
	return m != nil && m.uiCtx.Mounted()
}

// Unmount releases all mounted UI context bindings and runs teardown hooks.
func (m *Module) Unmount() {
	if m == nil {
		return
	}
	m.uiCtx.Clear()
	m.mu.Lock()
	fns := m.teardownFns
	m.teardownFns = nil
	m.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// Suspend unmounts UI hooks and closes transient overlays while preserving
// persisted bot definitions on disk.
func (m *Module) Suspend() {
	if m == nil {
		return
	}
	clearUI := func() {
		if m.State != nil {
			m.State.SettingsOpen.Set(false)
			m.State.WizardOpen.Set(false)
			m.State.ChiefOfStaffOpen.Set(false)
			m.State.DeleteBotModal.Set(nil)
			m.State.DeleteChatModal.Set(nil)
			m.State.RenameModal.Set(nil)
			m.State.ScheduleModal.Set(nil)
			m.State.ToolModal.Set(nil)
			m.State.ResetWizardDraft()
			m.State.clearWorkItemOpenUIRuntimes()
		}
	}
	if m.Post(clearUI) {
		m.Unmount()
		return
	}
	m.Unmount()
	clearUI()
}

func (m *Module) actions() BotActions {
	if m != nil && m.Actions != nil {
		return m.Actions
	}
	return &CallbackActions{}
}

func bindView(tokens kit.Tokens, mod *Module) (kit.Tokens, *Module) {
	t := kit.ResolveTokens(tokens)
	if mod == nil {
		mod = NewModule(nil)
	}
	if c := ui.Current(); c != nil {
		unbind := mod.BindContext(c)
		ui.OnCleanup(unbind)
	}
	return t, mod
}

var botAgentChoices = []string{"codex", "pi", "agy", "claude"}

type chipStyle int

const (
	chipNeutral chipStyle = iota
	chipPrimary
	chipDanger
)

func chipTone(recommended bool) chipStyle {
	if recommended {
		return chipPrimary
	}
	return chipNeutral
}

func chipVariant(st chipStyle) kit.ButtonVariant {
	switch st {
	case chipPrimary:
		return kit.ButtonPrimary
	case chipDanger:
		return kit.ButtonDanger
	default:
		return kit.ButtonSecondary
	}
}

func actionChip(t kit.Tokens, text, label string, st chipStyle, onClick func()) {
	kit.Button(kit.ButtonProps{
		Tokens:  t,
		Text:    text,
		Label:   label,
		Variant: chipVariant(st),
		Compact: true,
		OnClick: onClick,
	})
}

func actionButton(t kit.Tokens, text, label string, st chipStyle, onClick func()) {
	kit.Button(kit.ButtonProps{
		Tokens:  t,
		Text:    text,
		Label:   label,
		Variant: chipVariant(st),
		OnClick: onClick,
	})
}

func formatElapsed(start, end, now time.Time) string {
	if start.IsZero() {
		return ""
	}
	ref := end
	if ref.IsZero() {
		ref = now
	}
	d := ref.Sub(start)
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	min := sec / 60
	rem := sec % 60
	if min < 60 {
		if rem == 0 {
			return fmt.Sprintf("%dm", min)
		}
		return fmt.Sprintf("%dm %ds", min, rem)
	}
	hr := min / 60
	remMin := min % 60
	return fmt.Sprintf("%dh %dm", hr, remMin)
}
