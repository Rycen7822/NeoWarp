package bots

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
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

// WorkItemView describes a Bot Work Item shown in Bot Home and item detail view.
type WorkItemView struct {
	ID           string
	BotID        string
	Number       int
	Title        string
	Status       string
	Urgency      string
	Note         string
	SnoozedUntil string
	Links        []ItemLinkChip
	Asks         []WorkItemAsk
}

// UpNextSuggestion describes one read-only Look-Around suggestion card.
type UpNextSuggestion struct {
	ID      string
	BotID   string
	Title   string
	Summary string
	Source  string
}

// UpcomingAutomation describes one scheduled Cron, --once, or PR Watch automation.
type UpcomingAutomation struct {
	ID          string
	BotID       string
	Name        string
	Schedule    string
	NextRunHint string
	Paused      bool
	Kind        string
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
	URL         string
	AuthKind    string
	Connected   bool
	StatusLabel string
}

// BotSkillEntry describes one own or linked skill attached to a Bot.
type BotSkillEntry struct {
	Name        string
	Description string
	Source      string
	Linked      bool
	Enabled     bool
}

// BotSettingsData holds the editable settings snapshot for one Bot drill-in view.
type BotSettingsData struct {
	BotID                string
	Name                 string
	Agent                string
	Model                string
	PermissionMode       string
	CodexHome            string
	PiAgentDir           string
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

// BuiltInTemplates returns NeoWarp's default starter Bot templates.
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

// ImportPlanSummary previews an offline import from Orca/OpenBot/OpenClaw/Hermes.
type ImportPlanSummary struct {
	SourceKind     string
	SourcePath     string
	ProposedName   string
	SkillsCount    int
	SchedulesCount int
	RefusedSecrets []string
}

// KickoffStepStatus classifies each step in the 3-step first-run kickoff bar.
type KickoffStepStatus string

const (
	KickoffPending KickoffStepStatus = "pending"
	KickoffRunning KickoffStepStatus = "running"
	KickoffDone    KickoffStepStatus = "done"
	KickoffFailed  KickoffStepStatus = "failed"
)

// KickoffState tracks the 3-step new-Bot kickoff flow:
// Create bot -> Start Agent -> First message.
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

// CreateBotRequest captures the New Bot wizard submission payload.
type CreateBotRequest struct {
	Mode           string
	Name           string
	Agent          string
	Model          string
	TemplateID     string
	Purpose        string
	SelectedSkills []string
	ImportSource   string
}

// BotActions defines the decoupled host callback contract for all Bot UI surfaces.
type BotActions interface {
	OpenBotHome(botID string)
	OpenChat(botID, chatID string)
	OpenGroup(botID, groupID string)
	OpenWorkerTerminal(botID, workerID string)
	OpenWorkerDiff(botID, workerID string)
	OpenNewBotWizard()
	OpenChiefOfStaff()

	ApproveNeed(botID, approvalID string)
	DenyNeed(botID, approvalID string)
	OpenNeed(row NeedRow)
	ApproveSkillProposal(botID, proposalID string)
	RejectSkillProposal(botID, proposalID string)
	ReplyWorkItem(botID, itemID, answer string)
	SnoozeWorkItem(botID, itemID, duration string)
	OpenLinkChip(botID string, chip ItemLinkChip)
	StartUpNext(botID, suggestionID string)
	DismissUpNext(botID, suggestionID string)
	TriggerLookNow(botID string)
	RunAutomationNow(botID, automationID string)

	SaveBotSettings(data BotSettingsData)
	UndoMemoryEntry(botID, entryID string)
	ConnectToolOAuth(botID, toolID string)
	RemoveTool(botID, toolID string)
	ToggleBotPaused(botID string, paused bool)
	DeleteBot(botID string)

	CreateBot(req CreateBotRequest)
	RetryKickoff(botID string)
	OpenDigestEntry(entry DigestEntry)
}

// CallbackActions adapts optional callback functions to BotActions.
type CallbackActions struct {
	OnOpenBotHome          func(botID string)
	OnOpenChat             func(botID, chatID string)
	OnOpenGroup            func(botID, groupID string)
	OnOpenWorkerTerminal   func(botID, workerID string)
	OnOpenWorkerDiff       func(botID, workerID string)
	OnOpenNewBotWizard     func()
	OnOpenChiefOfStaff     func()
	OnApproveNeed          func(botID, approvalID string)
	OnDenyNeed             func(botID, approvalID string)
	OnOpenNeed             func(row NeedRow)
	OnApproveSkillProposal func(botID, proposalID string)
	OnRejectSkillProposal  func(botID, proposalID string)
	OnReplyWorkItem        func(botID, itemID, answer string)
	OnSnoozeWorkItem       func(botID, itemID, duration string)
	OnOpenLinkChip         func(botID string, chip ItemLinkChip)
	OnStartUpNext          func(botID, suggestionID string)
	OnDismissUpNext        func(botID, suggestionID string)
	OnTriggerLookNow       func(botID string)
	OnRunAutomationNow     func(botID, automationID string)
	OnSaveBotSettings      func(data BotSettingsData)
	OnUndoMemoryEntry      func(botID, entryID string)
	OnConnectToolOAuth     func(botID, toolID string)
	OnRemoveTool           func(botID, toolID string)
	OnToggleBotPaused      func(botID string, paused bool)
	OnDeleteBot            func(botID string)
	OnCreateBot            func(req CreateBotRequest)
	OnRetryKickoff         func(botID string)
	OnOpenDigestEntry      func(entry DigestEntry)
}

func (a *CallbackActions) OpenBotHome(botID string) {
	if a != nil && a.OnOpenBotHome != nil {
		a.OnOpenBotHome(botID)
	}
}

func (a *CallbackActions) OpenChat(botID, chatID string) {
	if a != nil && a.OnOpenChat != nil {
		a.OnOpenChat(botID, chatID)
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

func (a *CallbackActions) ReplyWorkItem(botID, itemID, answer string) {
	if a != nil && a.OnReplyWorkItem != nil {
		a.OnReplyWorkItem(botID, itemID, answer)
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
	if a != nil && a.OnDeleteBot != nil {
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

type uiCtxBinding struct {
	id  uint64
	ctx *ui.Context
}

type wizardDraftState struct {
	mode           *ui.Signal[string]
	name           *ui.Signal[string]
	agent          *ui.Signal[string]
	purpose        *ui.Signal[string]
	err            *ui.Signal[string]
	selectedTpl    *ui.Signal[string]
	selectedSkills *ui.Set[string]
}

// State owns all reactive signals for the Bots plugin UI surfaces.
type State struct {
	Bots              *ui.Signal[[]BotSummary]
	SelectedBotID     *ui.Signal[string]
	CollapsedBots     *ui.Set[string]
	NeedsYou          *ui.Signal[[]NeedRow]
	NeedsExpanded     *ui.Signal[bool]
	WorkItems         *ui.Signal[[]WorkItemView]
	ActiveItemID      *ui.Signal[string]
	UpNext            *ui.Signal[[]UpNextSuggestion]
	Upcoming          *ui.Signal[[]UpcomingAutomation]
	SettingsOpen      *ui.Signal[bool]
	SettingsPage      *ui.Signal[string]
	Settings          *ui.Signal[BotSettingsData]
	WizardOpen        *ui.Signal[bool]
	ImportPlan        *ui.Signal[*ImportPlanSummary]
	Kickoff           *ui.Signal[KickoffState]
	ChiefOfStaff      *ui.Signal[ChiefOfStaffDigest]
	ChiefOfStaffOpen  *ui.Signal[bool]
	NowTick           *ui.Signal[time.Time]
	Notice            *ui.Signal[string]
	ExpandedProposals *ui.Set[string]

	wizardMu    sync.Mutex
	wizardDraft *wizardDraftState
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
		purpose:        ui.NewSignal(""),
		err:            ui.NewSignal(""),
		selectedTpl:    ui.NewSignal(tplID),
		selectedSkills: ui.NewSet(initSkills...),
	}
	return s.wizardDraft
}

// ResetWizardDraft clears any in-progress New Bot wizard draft inputs.
func (s *State) ResetWizardDraft() {
	if s == nil {
		return
	}
	s.wizardMu.Lock()
	s.wizardDraft = nil
	s.wizardMu.Unlock()
}

// NewState initializes a reactive Bots UI State with safe defaults.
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
		Upcoming:          ui.NewSignalFunc[[]UpcomingAutomation](nil, nil),
		SettingsOpen:      ui.NewSignal(false),
		SettingsPage:      ui.NewSignal("root"),
		Settings:          ui.NewSignalFunc(BotSettingsData{}, nil),
		WizardOpen:        ui.NewSignal(false),
		ImportPlan:        ui.NewSignal[*ImportPlanSummary](nil),
		Kickoff:           ui.NewSignal(KickoffState{}),
		ChiefOfStaff:      ui.NewSignalFunc(ChiefOfStaffDigest{}, nil),
		ChiefOfStaffOpen:  ui.NewSignal(false),
		NowTick:           ui.NewSignal(time.Now()),
		Notice:            ui.NewSignal(""),
		ExpandedProposals: ui.NewSet[string](),
	}
}

// Module is the lazy-mounted Bots UI lifecycle container held by ADEHost.
// Calling Unmount or Suspend clears all mounted UI context bindings and timers.
type Module struct {
	State   *State
	Actions BotActions

	mu          sync.Mutex
	mounted     atomic.Bool
	nextBindID  uint64
	bindings    []*uiCtxBinding
	teardownFns []func()
}

// NewModule creates a decoupled Bots UI Module ready for lazy ADEHost mount.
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
	m.mu.Lock()
	m.nextBindID++
	binding := &uiCtxBinding{id: m.nextBindID, ctx: c}
	m.bindings = append(m.bindings, binding)
	m.mounted.Store(true)
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			if idx := slices.Index(m.bindings, binding); idx >= 0 {
				m.bindings = slices.Delete(m.bindings, idx, idx+1)
			}
			m.mounted.Store(len(m.bindings) > 0)
			m.mu.Unlock()
		})
	}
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
	if m == nil || fn == nil {
		return false
	}
	m.mu.Lock()
	var ctx *ui.Context
	for i := len(m.bindings) - 1; i >= 0; i-- {
		if b := m.bindings[i]; b != nil && b.ctx != nil && *b.ctx != (ui.Context{}) {
			ctx = b.ctx
			break
		}
	}
	m.mu.Unlock()
	if ctx == nil {
		return false
	}
	ctx.Post(fn)
	return true
}

// IsMounted reports whether the Bots UI module currently holds a live UI binding.
func (m *Module) IsMounted() bool {
	return m != nil && m.mounted.Load()
}

// Unmount tears down all registered timers/subscriptions and clears the active
// UI context bindings so BotsEnabled=false leaves zero live resources.
func (m *Module) Unmount() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clear(m.bindings)
	m.bindings = nil
	m.mounted.Store(false)
	fns := m.teardownFns
	m.teardownFns = nil
	m.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// Suspend pauses active UI overlays via the UI thread when mounted and tears
// down module timers cleanly.
func (m *Module) Suspend() {
	if m == nil {
		return
	}
	closeOverlays := func() {
		m.State.SettingsOpen.Set(false)
		m.State.WizardOpen.Set(false)
		m.State.ResetWizardDraft()
		m.State.ChiefOfStaffOpen.Set(false)
	}
	if !m.Post(closeOverlays) {
		closeOverlays()
	}
	m.Unmount()
}

// FormatElapsed renders concise worker elapsed durations (e.g. "12s", "4m 5s").
func FormatElapsed(startedAt, endAt time.Time) string {
	if startedAt.IsZero() {
		return ""
	}
	if endAt.IsZero() {
		endAt = time.Now()
	}
	d := endAt.Sub(startedAt)
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	if sec < 3600 {
		return fmt.Sprintf("%dm %ds", sec/60, sec%60)
	}
	return fmt.Sprintf("%dh %dm", sec/3600, (sec%3600)/60)
}

var (
	noopActions     BotActions = &CallbackActions{}
	botAgentChoices            = []string{"codex", "pi", "agy", "claude"}
)

func (m *Module) actions() BotActions {
	if m == nil || m.Actions == nil {
		return noopActions
	}
	return m.Actions
}

func bindView(tokens kit.Tokens, mod *Module) (kit.Tokens, *Module) {
	t := kit.ResolveTokensOrDefault(tokens)
	if mod == nil {
		mod = NewModule(nil)
	}
	unbind := mod.BindContext(ui.Current())
	ui.OnCleanup(unbind)
	return t, mod
}

type chipVariant uint8

const (
	chipNeutral chipVariant = iota
	chipPrimary
	chipDanger
)

func chipTone(primary bool) chipVariant {
	if primary {
		return chipPrimary
	}
	return chipNeutral
}

func actionChip(t kit.Tokens, label, accessLabel string, variant chipVariant, onClick func()) ui.Element {
	p := t.Palette
	r := t.Ruler
	bg := p.Surface2
	fg := p.TextMain
	border := p.Outline
	switch variant {
	case chipPrimary:
		bg = p.Raw.Accent
		fg = p.AccentText
		border = p.Raw.Accent
	case chipDanger:
		fg = p.StatusError
		border = p.StatusError
	}
	if strings.TrimSpace(accessLabel) == "" {
		accessLabel = label
	}
	btn := ui.Row().Role(ui.RoleButton).Label(accessLabel).Focusable().Style(
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(3, 8),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(bg)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(border)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface3))),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
	return btn
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}
