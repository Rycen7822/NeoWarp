package bots

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/ui"
)

const (
	// NeedsYouCap is the default visible row cap for non-approval Needs you items.
	NeedsYouCap = 5
)

type WorkerState string

const (
	WorkerRunning     WorkerState = "running"
	WorkerNeedsYou    WorkerState = "needs-you"
	WorkerAskingBot   WorkerState = "asking-bot"
	WorkerUnreachable WorkerState = "unreachable"
	WorkerDone        WorkerState = "done"
	WorkerFailed      WorkerState = "failed"
)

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

type BotChatNode struct {
	ID        string
	Title     string
	NeedsYou  int
	Running   int
	IsDefault bool
	Workers   []BotWorkerNode
}

type BotGroupNode struct {
	ID          string
	Name        string
	MemberNames []string
	NeedsYou    int
	Running     int
	Workers     []BotWorkerNode
}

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

type NeedKind string

const (
	NeedApproval      NeedKind = "approval"
	NeedQuestion      NeedKind = "question"
	NeedItem          NeedKind = "item"
	NeedSkillProposal NeedKind = "skill-proposal"
)

type QuickOption struct {
	Label       string
	Detail      string
	Recommended bool
}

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

type ItemLinkChip struct {
	Kind   string
	Label  string
	Target string
	Status string
}

type WorkItemAsk struct {
	ID       string
	Question string
	Multi    bool
	Options  []QuickOption
}

type WorkItemEventView struct {
	ID        int64
	Kind      string
	ActorKind string
	Text      string
	CreatedAt string
}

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

type UpNextSuggestion struct {
	ID      string
	BotID   string
	Title   string
	Summary string
	Ask     string
	Source  string
}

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

type MemoryHistoryEntry struct {
	ID         string
	Version    int
	AuthorKind string
	Summary    string
	CreatedAt  string
	CanUndo    bool
}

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

type BotSkillEntry struct {
	Name        string
	Description string
	Source      string
	Linked      bool
	Enabled     bool
}

type BotModelOption struct {
	ID       string
	Label    string
	Subtitle string
	Efforts  []string
}

type BotSettingsData struct {
	BotID                string
	Folder               string
	Name                 string
	Agent                string
	Model                string
	Effort               string
	PermissionMode       string
	CodexHome            string
	PiAgentDir           string
	ClaudeConfigDir      string
	GeminiDir            string
	AGUIEndpoint         string
	AGUIAuthHeader       string
	AGUIHasAuthToken     bool
	AGUIAuthToken        string
	ClearAGUIAuthToken   bool
	EnvID                string
	WorkingDir           string
	RuntimeEnv           string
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

type ImportSourceOption struct {
	App     string
	Label   string
	RootDir string
}

type ImportPlanSummary struct {
	SourceKind     string
	SourcePath     string
	ProposedName   string
	SkillsCount    int
	SchedulesCount int
	RefusedSecrets []string
}

type KickoffStepStatus string

const (
	KickoffPending KickoffStepStatus = "pending"
	KickoffRunning KickoffStepStatus = "running"
	KickoffDone    KickoffStepStatus = "done"
	KickoffFailed  KickoffStepStatus = "failed"
)

type KickoffState struct {
	Active       bool
	BotID        string
	BotName      string
	CreateStatus KickoffStepStatus
	StartStatus  KickoffStepStatus
	FirstMsg     KickoffStepStatus
	ErrorText    string
}

type DigestEntry struct {
	ID      string
	BotID   string
	BotName string
	Title   string
	Detail  string
	ItemID  string
}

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
	EnvID          string
	WorkingDir     string
	RuntimeEnv     string
	AGUIEndpoint   string
	AGUIAuthHeader string
	AGUIAuthToken  string
	TemplateID     string
	Purpose        string
	SelectedSkills []string
	ImportSource   string
}

type BotEnvOption struct {
	ID     string
	Label  string
	Detail string
}

type BotRuntimeEnvOption struct {
	Spec   string
	Kind   string
	Label  string
	Detail string
}

type BotModelsRequest struct {
	Agent      string
	BotID      string
	EnvID      string
	Endpoint   string
	AuthHeader string
	AuthToken  string
	Force      bool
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
	RequestBotModelsWithProbe(req BotModelsRequest)
	RefreshWorkEnvs()
	DiscoverRuntimeEnvs(envID, workingDir string)
	RefreshImportSources(customPath string)
	BrowseFolder(title string, onPicked func(path string))
	CopyText(text, label string)
}

type CallbackActions struct {
	OnSelectBot                 func(botID string)
	OnOpenBotHome               func(botID string)
	OnOpenBotSettings           func(botID string)
	OnOpenChat                  func(botID, chatID string)
	OnCreateChat                func(botID string)
	OnDeleteChat                func(botID, chatID string)
	OnRenameBot                 func(botID, name string)
	OnRenameChat                func(botID, chatID, title string)
	OnOpenGroup                 func(botID, groupID string)
	OnOpenWorkerTerminal        func(botID, workerID string)
	OnOpenWorkerDiff            func(botID, workerID string)
	OnOpenNewBotWizard          func()
	OnOpenChiefOfStaff          func()
	OnToggleChiefOfStaff        func()
	OnApproveNeed               func(botID, approvalID string)
	OnDenyNeed                  func(botID, approvalID string)
	OnOpenNeed                  func(row NeedRow)
	OnApproveSkillProposal      func(botID, proposalID string)
	OnRejectSkillProposal       func(botID, proposalID string)
	OnLoadWorkItemDetail        func(botID, itemID string)
	OnReplyWorkItem             func(botID, itemID, answer string)
	OnUpdateWorkItemStatus      func(botID, itemID, status string, unsnooze bool)
	OnSnoozeWorkItem            func(botID, itemID, duration string)
	OnOpenLinkChip              func(botID string, chip ItemLinkChip)
	OnStartUpNext               func(botID, suggestionID string)
	OnDismissUpNext             func(botID, suggestionID string)
	OnTriggerLookNow            func(botID string)
	OnRunAutomationNow          func(botID, automationID string)
	OnUpsertSchedule            func(req ScheduleUpsertRequest)
	OnToggleSchedule            func(botID, triggerID string, enabled bool)
	OnDeleteSchedule            func(botID, triggerID string)
	OnOpenScheduleRun           func(botID, sessionID string)
	OnSaveBotSettings           func(data BotSettingsData)
	OnUndoMemoryEntry           func(botID, entryID string)
	OnUpsertTool                func(req UpsertToolRequest)
	OnConnectToolOAuth          func(botID, toolID string)
	OnRemoveTool                func(botID, toolID string)
	OnToggleBotPaused           func(botID string, paused bool)
	OnDeleteBot                 func(botID string)
	OnDeleteBotWithOptions      func(botID string, removeFiles bool)
	OnCreateBot                 func(req CreateBotRequest)
	OnRetryKickoff              func(botID string)
	OnOpenDigestEntry           func(entry DigestEntry)
	OnRequestBotModels          func(agent string)
	OnRequestBotModelsWithProbe func(req BotModelsRequest)
	OnRefreshWorkEnvs           func()
	OnDiscoverRuntimeEnvs       func(envID, workingDir string)
	OnRefreshImportSources      func(customPath string)
	OnBrowseFolder              func(title string, onPicked func(path string))
	OnCopyText                  func(text, label string)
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

func (a *CallbackActions) RequestBotModelsWithProbe(req BotModelsRequest) {
	if a != nil && a.OnRequestBotModelsWithProbe != nil {
		a.OnRequestBotModelsWithProbe(req)
		return
	}
	a.RequestBotModels(req.Agent)
}

func (a *CallbackActions) RefreshWorkEnvs() {
	if a != nil && a.OnRefreshWorkEnvs != nil {
		a.OnRefreshWorkEnvs()
	}
}

func (a *CallbackActions) DiscoverRuntimeEnvs(envID, workingDir string) {
	if a != nil && a.OnDiscoverRuntimeEnvs != nil {
		a.OnDiscoverRuntimeEnvs(envID, workingDir)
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

func (a *CallbackActions) CopyText(text, label string) {
	if a != nil && a.OnCopyText != nil {
		a.OnCopyText(text, label)
	}
}

type wizardDraftState struct {
	mode           *ui.Signal[string]
	name           *ui.Signal[string]
	agent          *ui.Signal[string]
	model          *ui.Signal[string]
	effort         *ui.Signal[string]
	envID          *ui.Signal[string]
	workingDir     *ui.Signal[string]
	runtimeEnv     *ui.Signal[string]
	aguiEndpoint   *ui.Signal[string]
	aguiAuthHeader *ui.Signal[string]
	aguiAuthToken  *ui.Signal[string]
	purpose        *ui.Signal[string]
	importPath     *ui.Signal[string]
	err            *ui.Signal[string]
	selectedTpl    *ui.Signal[string]
	selectedSkills *ui.Set[string]
	nameEdited     bool
	purposeEdited  bool
}

type State struct {
	Bots               *ui.Signal[[]BotSummary]
	BotsLoading        *ui.Signal[bool]
	SelectedBotID      *ui.Signal[string]
	CollapsedBots      *ui.Set[string]
	OnCollapseChange   func()
	NeedsYou           *ui.Signal[[]NeedRow]
	NeedsExpanded      *ui.Signal[bool]
	WorkItems          *ui.Signal[[]WorkItemView]
	ActiveItemID       *ui.Signal[string]
	UpNext             *ui.Signal[[]UpNextSuggestion]
	LookAroundRunning  *ui.Signal[bool]
	Upcoming           *ui.Signal[[]UpcomingAutomation]
	SettingsOpen       *ui.Signal[bool]
	SettingsPage       *ui.Signal[string]
	Settings           *ui.Signal[BotSettingsData]
	SettingsLoading    *ui.Signal[bool]
	Models             *ui.Signal[[]BotModelOption]
	ModelsAgent        *ui.Signal[string]
	ModelsLoading      *ui.Signal[bool]
	ModelsNotice       *ui.Signal[string]
	WorkEnvs           *ui.Signal[[]BotEnvOption]
	RuntimeEnvs        *ui.Signal[[]BotRuntimeEnvOption]
	RuntimeEnvsLoading *ui.Signal[bool]
	RuntimeEnvsKey     *ui.Signal[string]
	WizardOpen         *ui.Signal[bool]
	ImportSources      *ui.Signal[[]ImportSourceOption]
	ImportPlan         *ui.Signal[*ImportPlanSummary]
	Kickoff            *ui.Signal[KickoffState]
	ChiefOfStaff       *ui.Signal[ChiefOfStaffDigest]
	ChiefOfStaffOpen   *ui.Signal[bool]
	NowTick            *ui.Signal[time.Time]
	Notice             *ui.Signal[string]
	ExpandedProposals  *ui.Set[string]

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

func (s *State) workItemOpenUIRuntime(itemID string, slot int, toolHandler openui.ToolHandlerCtx) *openui.Runtime {
	if s == nil {
		return openui.NewRuntimeCtx(toolHandler)
	}
	key := fmt.Sprintf("%s#%d", itemID, slot)
	s.openuiMu.Lock()
	defer s.openuiMu.Unlock()
	if s.openuiRT == nil {
		s.openuiRT = make(map[string]*openui.Runtime)
	}
	rt, ok := s.openuiRT[key]
	if !ok {
		rt = openui.NewRuntimeCtx(toolHandler)
		s.openuiRT[key] = rt
		return rt
	}
	rt.SetToolHandlerCtx(toolHandler)
	return rt
}

func (s *State) pruneWorkItemOpenUIRuntimes(items []WorkItemView) {
	if s == nil {
		return
	}
	var evicted []*openui.Runtime
	s.openuiMu.Lock()
	if len(s.openuiRT) > 0 {
		live := make(map[string]bool, len(items))
		for _, it := range items {
			live[it.ID] = true
		}
		for key, rt := range s.openuiRT {
			itemID, _, _ := strings.Cut(key, "#")
			if !live[itemID] {
				evicted = append(evicted, rt)
				delete(s.openuiRT, key)
			}
		}
	}
	s.openuiMu.Unlock()
	for _, rt := range evicted {
		rt.CancelInFlight()
	}
}

func (s *State) clearWorkItemOpenUIRuntimes() {
	if s == nil {
		return
	}
	var evicted []*openui.Runtime
	s.openuiMu.Lock()
	for _, rt := range s.openuiRT {
		evicted = append(evicted, rt)
	}
	clear(s.openuiRT)
	s.openuiMu.Unlock()
	for _, rt := range evicted {
		rt.CancelInFlight()
	}
}

func (s *State) MarkPointerNav(target string) {
	if s == nil {
		return
	}
	s.wizardMu.Lock()
	s.pointerNavTarget = target
	s.wizardMu.Unlock()
}

func (s *State) IsPointerNav(target string) bool {
	if s == nil || target == "" {
		return false
	}
	s.wizardMu.Lock()
	ok := s.pointerNavTarget == target
	s.wizardMu.Unlock()
	return ok
}

func (s *State) ConsumePointerNav(target string) bool {
	if s == nil || target == "" {
		return false
	}
	s.wizardMu.Lock()
	ok := s.pointerNavTarget == target
	if ok {
		s.pointerNavTarget = ""
	}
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
		envID:          ui.NewSignal(""),
		workingDir:     ui.NewSignal(""),
		runtimeEnv:     ui.NewSignal(""),
		aguiEndpoint:   ui.NewSignal(""),
		aguiAuthHeader: ui.NewSignal(""),
		aguiAuthToken:  ui.NewSignal(""),
		purpose:        ui.NewSignal(""),
		importPath:     ui.NewSignal(""),
		err:            ui.NewSignal(""),
		selectedTpl:    ui.NewSignal(tplID),
		selectedSkills: ui.NewSet(initSkills...),
	}
	return s.wizardDraft
}

func (s *State) ToggleBotCollapsed(botID string) {
	if s == nil || s.CollapsedBots == nil || botID == "" {
		return
	}
	s.CollapsedBots.Toggle(botID)
	if s.OnCollapseChange != nil {
		s.OnCollapseChange()
	}
}

func (s *State) SetBotCollapsed(botID string, collapsed bool) {
	if s == nil || s.CollapsedBots == nil || botID == "" {
		return
	}
	if s.CollapsedBots.Set(botID, collapsed) && s.OnCollapseChange != nil {
		s.OnCollapseChange()
	}
}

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
		Bots:               ui.NewSignalFunc[[]BotSummary](nil, nil),
		BotsLoading:        ui.NewSignal(false),
		SelectedBotID:      ui.NewSignal(""),
		CollapsedBots:      ui.NewSet[string](),
		NeedsYou:           ui.NewSignalFunc[[]NeedRow](nil, nil),
		NeedsExpanded:      ui.NewSignal(false),
		WorkItems:          ui.NewSignalFunc[[]WorkItemView](nil, nil),
		ActiveItemID:       ui.NewSignal(""),
		UpNext:             ui.NewSignalFunc[[]UpNextSuggestion](nil, nil),
		LookAroundRunning:  ui.NewSignal(false),
		Upcoming:           ui.NewSignalFunc[[]UpcomingAutomation](nil, nil),
		SettingsOpen:       ui.NewSignal(false),
		SettingsPage:       ui.NewSignal("root"),
		Settings:           ui.NewSignalFunc(BotSettingsData{}, nil),
		SettingsLoading:    ui.NewSignal(false),
		Models:             ui.NewSignalFunc[[]BotModelOption](nil, nil),
		ModelsAgent:        ui.NewSignal(""),
		ModelsLoading:      ui.NewSignal(false),
		ModelsNotice:       ui.NewSignal(""),
		WorkEnvs:           ui.NewSignalFunc[[]BotEnvOption](nil, nil),
		RuntimeEnvs:        ui.NewSignalFunc[[]BotRuntimeEnvOption](nil, nil),
		RuntimeEnvsLoading: ui.NewSignal(false),
		RuntimeEnvsKey:     ui.NewSignal(""),
		WizardOpen:         ui.NewSignal(false),
		ImportSources:      ui.NewSignalFunc[[]ImportSourceOption](nil, nil),
		ImportPlan:         ui.NewSignal[*ImportPlanSummary](nil),
		Kickoff:            ui.NewSignal(KickoffState{}),
		ChiefOfStaff:       ui.NewSignalFunc(ChiefOfStaffDigest{}, nil),
		ChiefOfStaffOpen:   ui.NewSignal(false),
		NowTick:            ui.NewSignal(time.Now()),
		Notice:             ui.NewSignal(""),
		ExpandedProposals:  ui.NewSet[string](),
		DeleteBotModal:     ui.NewSignal[*DeleteBotModalState](nil),
		DeleteChatModal:    ui.NewSignal[*DeleteChatModalState](nil),
		RenameModal:        ui.NewSignal[*RenameModalState](nil),
		ScheduleModal:      ui.NewSignal[*ScheduleModalState](nil),
		ToolModal:          ui.NewSignal[*ToolModalState](nil),
	}
}

// FormatBotSessionTitle localizes default Bot session titles while preserving custom ones.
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

// Module holds lazy-mounted Bots UI state; Unmount/Suspend release UI bindings and teardowns.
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

func (m *Module) BindContext(c *ui.Context) func() {
	if m == nil {
		return func() {}
	}
	return m.uiCtx.Bind(c)
}

func (m *Module) RegisterTeardown(fn func()) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	m.teardownFns = append(m.teardownFns, fn)
	m.mu.Unlock()
}

func (m *Module) Post(fn func()) bool {
	if m == nil {
		return false
	}
	return m.uiCtx.Post(fn)
}

func (m *Module) IsMounted() bool {
	return m != nil && m.uiCtx.Mounted()
}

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

// Suspend unmounts UI hooks and closes overlays while preserving on-disk bot definitions.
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

var botAgentChoices = []string{"codex", "pi", "agy", "claude", "agui"}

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
