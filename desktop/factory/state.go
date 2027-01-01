// Package factory provides native MyGo views and reactive state for NeoWarp's Software Factory plugin.
package factory

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/diagram"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	maxEventQueueSize        = 256
	maxStageLogsCacheEntries = 16
	maxStageLogCacheBytes    = 64 * 1024
)

// FactoryItem summarizes one registered software factory shown in the left rail and pane header.
type FactoryItem struct {
	ID                      string                 `json:"factory_id"`
	Name                    string                 `json:"name"`
	Status                  string                 `json:"status"`
	RootDir                 string                 `json:"root_dir,omitempty"`
	IssuePrefix             string                 `json:"issue_prefix,omitempty"`
	SafetyPreset            factoryv1.SafetyPreset `json:"safety_preset,omitempty"`
	EffectiveSafetyPreset   factoryv1.SafetyPreset `json:"effective_safety_preset,omitempty"`
	ActiveRuns              int                    `json:"active_runs,omitempty"`
	PendingApprovals        int                    `json:"pending_approvals,omitempty"`
	EmergencyStopped        bool                   `json:"emergency_stopped,omitempty"`
	ControlEpoch            int64                  `json:"control_epoch,omitempty"`
	LatestBlueprintSnapshot json.RawMessage        `json:"latest_blueprint_snapshot_json,omitempty"`
}

// RunSummary summarizes one blueprint run in the factory run selector and status strip.
type RunSummary struct {
	RunID           string                 `json:"run_id"`
	FactoryID       string                 `json:"factory_id"`
	ProjectID       string                 `json:"project_id,omitempty"`
	IssueID         string                 `json:"issue_id,omitempty"`
	BlueprintName   string                 `json:"blueprint_name"`
	BlueprintSHA256 string                 `json:"blueprint_sha256,omitempty"`
	SafetyPreset    factoryv1.SafetyPreset `json:"safety_preset,omitempty"`
	TaskSummary     string                 `json:"task_summary,omitempty"`
	Status          string                 `json:"status"`
	CurrentStageKey string                 `json:"current_stage_key,omitempty"`
	ControlEpoch    int64                  `json:"control_epoch,omitempty"`
	TotalVisits     int                    `json:"total_visits,omitempty"`
	CreatedAtMS     int64                  `json:"created_at_ms,omitempty"`
	UpdatedAtMS     int64                  `json:"updated_at_ms,omitempty"`
	FinishedAtMS    int64                  `json:"finished_at_ms,omitempty"`
}

// BlueprintEdgeMeta describes one directed transition edge parsed from blueprint_snapshot_jsonb.
type BlueprintEdgeMeta struct {
	From          string `json:"from,omitempty"`
	To            string `json:"stage"`
	Label         string `json:"label,omitempty"`
	Condition     string `json:"condition,omitempty"`
	When          string `json:"when,omitempty"`
	Unconditional bool   `json:"unconditional,omitempty"`
	OnFailure     bool   `json:"on_failure,omitempty"`
}

// BlueprintHarnessMeta describes an agent harness binding parsed from blueprint_snapshot_jsonb.
type BlueprintHarnessMeta struct {
	Type           string `json:"type,omitempty"`
	Model          string `json:"model,omitempty"`
	ReasoningLevel string `json:"reasoning_level,omitempty"`
}

// BlueprintWorkerMeta describes a worker role parsed from blueprint_snapshot_jsonb.
type BlueprintWorkerMeta struct {
	Name    string                `json:"name,omitempty"`
	Role    string                `json:"role,omitempty"`
	Model   string                `json:"model,omitempty"`
	Harness *BlueprintHarnessMeta `json:"harness,omitempty"`
}

// BlueprintChecksMeta summarizes configured stage verification commands.
type BlueprintChecksMeta struct {
	Mode     string `json:"mode,omitempty"`
	Commands []struct {
		Name string `json:"name,omitempty"`
		Run  string `json:"run,omitempty"`
	} `json:"commands,omitempty"`
}

// BlueprintGateMeta summarizes one human approval gate configured on a stage.
type BlueprintGateMeta struct {
	Name   string `json:"name,omitempty"`
	Prompt string `json:"prompt,omitempty"`
}

// BlueprintStageMeta describes one immutable stage definition parsed from blueprint_snapshot_jsonb.
type BlueprintStageMeta struct {
	Key                string                `json:"key"`
	DisplayName        string                `json:"display_name,omitempty"`
	Description        string                `json:"description,omitempty"`
	Kind               string                `json:"kind,omitempty"`
	Worker             string                `json:"worker,omitempty"`
	Model              string                `json:"model,omitempty"`
	Harness            *BlueprintHarnessMeta `json:"harness,omitempty"`
	WorkspaceIsolation string                `json:"workspace_isolation,omitempty"`
	GoalGate           bool                  `json:"goal_gate,omitempty"`
	OnFailure          string                `json:"on_failure,omitempty"`
	MaxVisits          int                   `json:"max_visits,omitempty"`
	Prompt             string                `json:"prompt,omitempty"`
	Checks             *BlueprintChecksMeta  `json:"checks,omitempty"`
	Gates              []BlueprintGateMeta   `json:"gates,omitempty"`
	Transitions        []BlueprintEdgeMeta   `json:"transitions,omitempty"`
}

// BlueprintSnapshot holds the UI-relevant subset of a run's frozen blueprint_snapshot_jsonb.
type BlueprintSnapshot struct {
	SchemaVersion    string                         `json:"schema_version,omitempty"`
	FactoryName      string                         `json:"factory_name,omitempty"`
	SafetyPreset     factoryv1.SafetyPreset         `json:"safety_preset,omitempty"`
	Workers          map[string]BlueprintWorkerMeta `json:"workers,omitempty"`
	StartTransitions []BlueprintEdgeMeta            `json:"start_transitions,omitempty"`
	StageOrder       []string                       `json:"stage_order,omitempty"`
	Stages           map[string]BlueprintStageMeta  `json:"stages,omitempty"`
}

// ParseBlueprintSnapshot parses frozen blueprint_snapshot_jsonb into a UI-ready BlueprintSnapshot.
func ParseBlueprintSnapshot(raw []byte) (BlueprintSnapshot, error) {
	var snap BlueprintSnapshot
	if len(raw) == 0 {
		return snap, nil
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return BlueprintSnapshot{}, err
	}
	if len(snap.StageOrder) == 0 && len(snap.Stages) > 0 {
		keys := make([]string, 0, len(snap.Stages))
		for k := range snap.Stages {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		snap.StageOrder = keys
	}
	for k, st := range snap.Stages {
		if st.Key == "" {
			st.Key = k
		}
		snap.Stages[k] = st
	}
	return snap, nil
}

// ReviewFinding captures one L2 cross-model quorum review finding attached to a stage.
type ReviewFinding struct {
	Reviewer string `json:"reviewer,omitempty"`
	Model    string `json:"model,omitempty"`
	Severity string `json:"severity,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message,omitempty"`
	Passed   bool   `json:"passed,omitempty"`
}

// StageRunView represents one stage execution row projected onto the DAG and stage inspector.
type StageRunView struct {
	StageRunID         string          `json:"stage_run_id"`
	StageKey           string          `json:"stage_key"`
	Ordinal            int             `json:"ordinal"`
	VisitNum           int             `json:"visit_num"`
	AttemptNum         int             `json:"attempt_num"`
	BranchIndex        int             `json:"branch_index,omitempty"`
	Status             string          `json:"status"`
	Outcome            string          `json:"outcome,omitempty"`
	StopReason         string          `json:"stop_reason,omitempty"`
	Worker             string          `json:"worker,omitempty"`
	WorkspaceIsolation string          `json:"workspace_isolation,omitempty"`
	WorkspacePath      string          `json:"workspace_path,omitempty"`
	ConversationID     string          `json:"conversation_id,omitempty"`
	LastDurableSeq     int64           `json:"last_durable_seq,omitempty"`
	GitCommitSHA       string          `json:"git_commit_sha,omitempty"`
	WeightedTokens     int64           `json:"weighted_tokens,omitempty"`
	ElapsedMS          int64           `json:"elapsed_ms,omitempty"`
	L1StderrTail       string          `json:"l1_stderr_tail,omitempty"`
	DiffFilePath       string          `json:"diff_file_path,omitempty"`
	DiffPatch          string          `json:"diff_patch,omitempty"`
	L2PassedCount      int             `json:"l2_passed_count,omitempty"`
	L2TotalCount       int             `json:"l2_total_count,omitempty"`
	L2Verdict          string          `json:"l2_verdict,omitempty"`
	L2Findings         []ReviewFinding `json:"l2_findings,omitempty"`
	FinalOutputJSON    string          `json:"final_output_json,omitempty"`
	LatestSummary      string          `json:"latest_summary,omitempty"`
	ErrorMessage       string          `json:"error_message,omitempty"`
	CanFork            bool            `json:"can_fork,omitempty"`
	CanRewind          bool            `json:"can_rewind,omitempty"`
}

// RunDetail combines run metadata, its frozen blueprint snapshot, and all orthogonal stage runs.
type RunDetail struct {
	RunSummary
	BlueprintSnapshotJSON json.RawMessage   `json:"blueprint_snapshot_json,omitempty"`
	Blueprint             BlueprintSnapshot `json:"blueprint"`
	Stages                []StageRunView    `json:"stages"`
}

// QuotaScopeView aliases factoryv1.QuotaScopeUsage for Token+Turn utilization and USD display telemetry.
type QuotaScopeView = factoryv1.QuotaScopeUsage

// BrakeView represents the automatic run brake and emergency stop state for the selected factory.
type BrakeView struct {
	FactoryID        string `json:"factory_id,omitempty"`
	State            string `json:"state,omitempty"`
	Reason           string `json:"reason,omitempty"`
	NextProbeAtMS    int64  `json:"next_probe_at_ms,omitempty"`
	ProbeSuccesses   int    `json:"probe_successes,omitempty"`
	EmergencyStopped bool   `json:"emergency_stopped,omitempty"`
}

// PRWatchSummary summarizes active PR Watch state for the Pin-to-Board read-only card.
type PRWatchSummary struct {
	OpenPRs        int `json:"open_prs"`
	AttentionCount int `json:"attention_count"`
	FixPushes      int `json:"fix_pushes"`
}

// InspectorTab identifies one active tab inside the stage detail inspector drawer.
type InspectorTab string

const (
	TabChat       InspectorTab = "chat"
	TabDiff       InspectorTab = "diff"
	TabL1Logs     InspectorTab = "l1_logs"
	TabL2Findings InspectorTab = "l2_findings"
	TabOutput     InspectorTab = "output"
)

// EmergencyStopModalState tracks the factory targeted by the 2-step Emergency STOP modal.
type EmergencyStopModalState struct {
	FactoryID   string
	FactoryName string
}

// ProjectOption describes one existing NeoWarp local project selectable when setting up a factory.
type ProjectOption struct {
	ID   string
	Name string
	Path string
}

// RegisterRequest carries validated form inputs for creating or updating a Software Factory.
type RegisterRequest struct {
	FactoryID      string
	Name           string
	RootDir        string
	IssuePrefix    string
	InitStarter    bool
	TemplateID     string
	AgentID        string
	CreateWorktree bool
	WorktreeDir    string
	WorktreeBranch string
	WorktreeBase   string
}

// RegisterModalState tracks defaults and edit context for the Setup / Edit Factory dialog.
type RegisterModalState struct {
	EditFactoryID      string
	DefaultName        string
	DefaultRootDir     string
	DefaultIssuePrefix string
	DefaultAgent       string
	SkippedRemoteCount int
	Projects           []ProjectOption
}

// StartRunModalState tracks context for launching a pipeline run with a task objective.
type StartRunModalState struct {
	FactoryID    string
	FactoryName  string
	RootDir      string
	SafetyPreset factoryv1.SafetyPreset
	DefaultTask  string
	StageLabels  []string
	AgentSummary string
	TokensLimit  int64
	TurnsLimit   int64
}

// LaunchRunRequest carries operator inputs when launching a Software Factory pipeline run.
type LaunchRunRequest struct {
	FactoryID string
	Task      string
	BaseRef   string
	LocalOnly bool
}

// ConfirmModalState tracks one destructive or state-changing action awaiting operator confirmation.
type ConfirmModalState struct {
	Title       string
	Body        string
	ConfirmText string
	Danger      bool
	OnConfirm   func()
}

// Actions binds desktop shell and daemon RPC callbacks into the Factory sidebar and pane views.
type Actions struct {
	OnSelectFactory     func(factoryID string)
	OnOpenRegisterModal func(edit *FactoryItem)
	OnRegisterFactory   func(name, rootDir, issuePrefix string)
	OnSaveFactory       func(req RegisterRequest, done func(error))
	OnDeleteFactory     func(factoryID string)
	OnOpenConfig        func(factoryID, rootDir string)
	OnBrowseFolder      func(currentDir string, onPicked func(path string))
	OnInspectDir        func(dir string) DirInspection
	OnDetectAgents      func() map[string]bool
	OnCompileFactory    func(factoryID, rootDir string)
	OnStartRun          func(factoryID string)
	OnLaunchRun         func(req LaunchRunRequest, done func(error))
	OnSelectRun         func(runID string)
	OnPauseRun          func(runID string)
	OnResumeRun         func(runID string)
	OnCancelRun         func(runID string)
	OnRefresh           func()
	OnOpenApprovals     func(factoryID string)
	OnEmergencyStop     func(factoryID, reason string)
	OnEmergencyResume   func(factoryID string)
	OnResetBrake        func(factoryID string)
	OnPinToBoard        func(factoryID, title, subtitle, openUISource string)
	OnOpenStageChat     func(stage StageRunView)
	OnOpenStageDiff     func(stage StageRunView)
	OnLoadStageLogs     func(factoryID, stageRunID string)
	OnForkStage         func(runID, stageRunID, commitSHA string)
	OnRewindStage       func(runID, stageRunID, commitSHA string)
	OnOpenSettings      func()
	OnClosePane         func()
}

// StateSnapshot captures an immutable copy of current Factory UI state for safe background use.
type StateSnapshot struct {
	PluginConnected   bool
	SelectedFactoryID string
	SelectedFactory   *FactoryItem
	SelectedRunID     string
	ActiveRun         *RunDetail
	SelectedStageKey  string
	Quotas            []QuotaScopeView
	Brake             BrakeView
	PRWatch           PRWatchSummary
	NowMS             int64
}

type queuedUpdate struct {
	event *factoryv1.FactoryEventNotification
	fn    func(*State)
}

// State holds reactive UI signals, bounded UI-thread event marshaling, and async generation guards.
type State struct {
	PluginConnected   *ui.Signal[bool]
	PluginState       *ui.Signal[factoryv1.ConnectionState]
	Factories         *ui.Signal[[]FactoryItem]
	SelectedFactoryID *ui.Signal[string]
	Runs              *ui.Signal[[]RunSummary]
	SelectedRunID     *ui.Signal[string]
	ActiveRun         *ui.Signal[*RunDetail]
	PreviewBlueprint  *ui.Signal[*BlueprintSnapshot]
	SelectedStageKey  *ui.Signal[string]
	InspectorTab      *ui.Signal[InspectorTab]
	Quotas            *ui.Signal[[]QuotaScopeView]
	QuotaExpanded     *ui.Signal[bool]
	Brake             *ui.Signal[BrakeView]
	PRWatch           *ui.Signal[PRWatchSummary]
	PendingApprovals  *ui.Signal[[]factoryv1.ApprovalRecord]
	Notice            *ui.Signal[string]
	ErrorBanner       *ui.Signal[string]
	EmergencyModal    *ui.Signal[*EmergencyStopModalState]
	RegisterModal     *ui.Signal[*RegisterModalState]
	StartRunModal     *ui.Signal[*StartRunModalState]
	ConfirmModal      *ui.Signal[*ConfirmModalState]
	NowTick           *ui.Signal[int64]
	ReduceMotion      *ui.Signal[bool]
	StageLogsCache    *ui.Signal[map[string]string]

	uiCtx          kit.MultiContextBinder
	mu             sync.Mutex
	queue          []queuedUpdate
	drainScheduled bool
	closed         bool
	droppedEvents  uint64
	diagramState   *diagram.DiagramState
	quotaChart     *chart.ChartState
	stageLogOrder  []string
	diffCacheKey   stageDiffCacheKey
	diffCacheState *editor.DiffState

	factoryGen atomic.Uint64
	runGen     atomic.Uint64
	stageGen   atomic.Uint64
}

type stageDiffCacheKey struct {
	stageRunID string
	filePath   string
	patch      string
	palette    theme.DerivedPalette
	termFont   config.FontSpec
}

// NewState constructs an initialized State whose signals must only be mutated on the UI thread.
func NewState() *State {
	return &State{
		PluginConnected:   ui.NewSignal(false),
		PluginState:       ui.NewSignal(factoryv1.StateDisconnected),
		Factories:         ui.NewSignalFunc[[]FactoryItem](nil, factoryItemsEqual),
		SelectedFactoryID: ui.NewSignal(""),
		Runs:              ui.NewSignalFunc[[]RunSummary](nil, slices.Equal),
		SelectedRunID:     ui.NewSignal(""),
		ActiveRun:         ui.NewSignal[*RunDetail](nil),
		PreviewBlueprint:  ui.NewSignal[*BlueprintSnapshot](nil),
		SelectedStageKey:  ui.NewSignal(""),
		InspectorTab:      ui.NewSignal(TabChat),
		Quotas:            ui.NewSignalFunc[[]QuotaScopeView](nil, slices.Equal),
		QuotaExpanded:     ui.NewSignal(false),
		Brake:             ui.NewSignal(BrakeView{State: "closed"}),
		PRWatch:           ui.NewSignal(PRWatchSummary{}),
		PendingApprovals:  ui.NewSignalFunc[[]factoryv1.ApprovalRecord](nil, nil),
		Notice:            ui.NewSignal(""),
		ErrorBanner:       ui.NewSignal(""),
		EmergencyModal:    ui.NewSignal[*EmergencyStopModalState](nil),
		RegisterModal:     ui.NewSignal[*RegisterModalState](nil),
		StartRunModal:     ui.NewSignal[*StartRunModalState](nil),
		ConfirmModal:      ui.NewSignal[*ConfirmModalState](nil),
		NowTick:           ui.NewSignal(time.Now().UnixMilli()),
		ReduceMotion:      ui.NewSignal(false),
		StageLogsCache:    ui.NewSignalFunc(map[string]string{}, nil),
	}
}

// BindContext registers a mounted *ui.Context with CAS cleanup so remounts never clear newer binds.
func (st *State) BindContext(c *ui.Context) func() {
	if st == nil || c == nil {
		return func() {}
	}
	unbind := st.uiCtx.Bind(c)
	st.scheduleDrain()
	return unbind
}

// IsMounted reports whether at least one live *ui.Context is currently bound to State.
func (st *State) IsMounted() bool {
	return st != nil && st.uiCtx.Mounted()
}

// Close clears queued background updates, releases chart buffers, and detaches UI context bindings.
func (st *State) Close() {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.closed = true
	st.queue = nil
	st.drainScheduled = false
	qc := st.quotaChart
	st.quotaChart = nil
	st.diagramState = nil
	st.stageLogOrder = nil
	st.diffCacheState = nil
	st.diffCacheKey = stageDiffCacheKey{}
	st.mu.Unlock()
	if qc != nil {
		qc.Close()
	}
	st.uiCtx.Clear()
}

// NextFactoryGen increments and returns the factory-list async generation token.
func (st *State) NextFactoryGen() uint64 { return st.factoryGen.Add(1) }

// IsFactoryGenCurrent reports whether gen matches the latest factory-list generation.
func (st *State) IsFactoryGenCurrent(gen uint64) bool { return st.factoryGen.Load() == gen }

// NextRunGen increments and returns the run-detail async generation token.
func (st *State) NextRunGen() uint64 { return st.runGen.Add(1) }

// IsRunGenCurrent reports whether gen matches the latest run-detail generation.
func (st *State) IsRunGenCurrent(gen uint64) bool { return st.runGen.Load() == gen }

// NextStageGen increments and returns the stage-inspector async generation token.
func (st *State) NextStageGen() uint64 { return st.stageGen.Add(1) }

// IsStageGenCurrent reports whether gen matches the latest stage-inspector generation.
func (st *State) IsStageGenCurrent(gen uint64) bool { return st.stageGen.Load() == gen }

// EnqueueEvent queues a daemon factory.event notification and marshals it to the UI thread via Post.
func (st *State) EnqueueEvent(ev factoryv1.FactoryEventNotification) bool {
	if st == nil {
		return false
	}
	cp := ev
	if len(ev.Payload) > 0 {
		cp.Payload = slices.Clone(ev.Payload)
	}
	return st.enqueue(queuedUpdate{event: &cp})
}

// PostUpdate queues fn to run on the UI thread via uiCtx.Post (safe to call from any goroutine).
func (st *State) PostUpdate(fn func(*State)) bool {
	if st == nil || fn == nil {
		return false
	}
	return st.enqueue(queuedUpdate{fn: fn})
}

// DroppedEvents returns the number of queued updates dropped due to queue saturation.
func (st *State) DroppedEvents() uint64 {
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.droppedEvents
}

func (st *State) enqueue(item queuedUpdate) bool {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return false
	}
	if len(st.queue) >= maxEventQueueSize {
		st.queue = st.queue[1:]
		st.droppedEvents++
	}
	st.queue = append(st.queue, item)
	st.mu.Unlock()
	st.scheduleDrain()
	return true
}

func (st *State) scheduleDrain() {
	st.mu.Lock()
	if st.closed || st.drainScheduled || len(st.queue) == 0 {
		st.mu.Unlock()
		return
	}
	if !st.uiCtx.Mounted() {
		st.mu.Unlock()
		return
	}
	st.drainScheduled = true
	st.mu.Unlock()

	if !st.uiCtx.Post(st.drainOnUIThread) {
		st.mu.Lock()
		st.drainScheduled = false
		st.mu.Unlock()
	}
}

func (st *State) drainOnUIThread() {
	for {
		st.mu.Lock()
		if st.closed || len(st.queue) == 0 {
			st.drainScheduled = false
			st.mu.Unlock()
			return
		}
		batch := st.queue
		st.queue = nil
		st.mu.Unlock()

		for _, item := range batch {
			if item.fn != nil {
				item.fn(st)
			}
			if item.event != nil {
				st.applyEventOnUI(*item.event)
			}
		}
	}
}

// DrainNow flushes queued updates synchronously; callers must invoke it on the UI thread only.
func (st *State) DrainNow() {
	if st == nil {
		return
	}
	st.drainOnUIThread()
}

func (st *State) applyEventOnUI(ev factoryv1.FactoryEventNotification) {
	switch ev.Kind {
	case factoryv1.EventPluginStatus:
		if ev.State != "" {
			st.PluginState.Set(ev.State)
			st.PluginConnected.Set(ev.State == factoryv1.StateConnected)
		}
	case factoryv1.EventBrakeChanged:
		cur := st.Brake.Peek()
		if ev.FactoryID == "" || cur.FactoryID == "" || cur.FactoryID == ev.FactoryID {
			if strings.Contains(strings.ToLower(ev.Summary), "emergency stop verified") {
				cur.EmergencyStopped = true
			} else if strings.Contains(strings.ToLower(ev.Summary), "resumed") {
				cur.EmergencyStopped = false
			}
			if ev.Summary != "" {
				cur.Reason = ev.Summary
			}
			st.Brake.Set(cur)
		}
	case factoryv1.EventQuotaWarning, factoryv1.EventQuotaHardStop:
		if ev.Summary != "" {
			st.Notice.Set(ev.Summary)
		}
	case factoryv1.EventApprovalNeeded, factoryv1.EventApprovalDecided:
		if ev.Summary != "" {
			st.Notice.Set(ev.Summary)
		}
	}
}

// CaptureSnapshot reads signals on the UI thread and returns an immutable snapshot for async tasks.
func (st *State) CaptureSnapshot() StateSnapshot {
	if st == nil {
		return StateSnapshot{}
	}
	selFID := st.SelectedFactoryID.Peek()
	var selFactory *FactoryItem
	for _, item := range st.Factories.Peek() {
		if item.ID == selFID {
			cp := item
			selFactory = &cp
			break
		}
	}
	var runCopy *RunDetail
	if cur := st.ActiveRun.Peek(); cur != nil {
		cp := cloneRunDetail(*cur)
		runCopy = &cp
	}
	return StateSnapshot{
		PluginConnected:   st.PluginConnected.Peek(),
		SelectedFactoryID: selFID,
		SelectedFactory:   selFactory,
		SelectedRunID:     st.SelectedRunID.Peek(),
		ActiveRun:         runCopy,
		SelectedStageKey:  st.SelectedStageKey.Peek(),
		Quotas:            slices.Clone(st.Quotas.Peek()),
		Brake:             st.Brake.Peek(),
		PRWatch:           st.PRWatch.Peek(),
		NowMS:             st.NowTick.Peek(),
	}
}

// ApplyFactoriesSnapshot updates the factory list on the UI thread if gen is still current.
func (st *State) ApplyFactoriesSnapshot(gen uint64, items []FactoryItem) bool {
	if st == nil || !st.IsFactoryGenCurrent(gen) {
		return false
	}
	cloned := make([]FactoryItem, len(items))
	for i, it := range items {
		it.LatestBlueprintSnapshot = slices.Clone(it.LatestBlueprintSnapshot)
		cloned[i] = it
	}
	st.Factories.Set(cloned)
	sel := st.SelectedFactoryID.Peek()
	selExists := false
	for _, it := range cloned {
		if it.ID == sel {
			selExists = true
			break
		}
	}
	if !selExists {
		if len(cloned) > 0 {
			st.SelectedFactoryID.Set(cloned[0].ID)
		} else {
			st.SelectedFactoryID.Set("")
			st.Runs.Set(nil)
			st.SelectedRunID.Set("")
			st.ActiveRun.Set(nil)
			st.PreviewBlueprint.Set(nil)
			st.PendingApprovals.Set(nil)
			st.SelectedStageKey.Set("")
		}
	}
	return true
}

// ApplyPreviewBlueprint parses raw frozen blueprint JSON for static DAG preview prior to running.
func (st *State) ApplyPreviewBlueprint(raw []byte) {
	if st == nil {
		return
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		st.PreviewBlueprint.Set(nil)
		return
	}
	if parsed, err := ParseBlueprintSnapshot(raw); err == nil && len(parsed.Stages) > 0 {
		cp := parsed
		st.PreviewBlueprint.Set(&cp)
		if st.ActiveRun.Peek() == nil && strings.TrimSpace(st.SelectedStageKey.Peek()) == "" && len(cp.StageOrder) > 0 {
			st.SelectedStageKey.Set(cp.StageOrder[0])
		}
	}
}

// ApplyRunsSnapshot updates the run list on the UI thread if gen matches the factory generation.
func (st *State) ApplyRunsSnapshot(gen uint64, runs []RunSummary) bool {
	if st == nil || !st.IsFactoryGenCurrent(gen) {
		return false
	}
	cloned := slices.Clone(runs)
	st.Runs.Set(cloned)
	cur := st.SelectedRunID.Peek()
	curExists := false
	for _, r := range cloned {
		if r.RunID == cur {
			curExists = true
			break
		}
	}
	if !curExists {
		if len(cloned) > 0 {
			st.SelectedRunID.Set(cloned[0].RunID)
		} else {
			st.SelectedRunID.Set("")
			st.ActiveRun.Set(nil)
			st.SelectedStageKey.Set("")
		}
	}
	return true
}

// ApplyRunDetailSnapshot updates the active run detail on the UI thread if gen is still current.
func (st *State) ApplyRunDetailSnapshot(gen uint64, detail *RunDetail) bool {
	if st == nil || !st.IsRunGenCurrent(gen) {
		return false
	}
	if detail == nil {
		if st.ActiveRun.Peek() != nil {
			st.ActiveRun.Set(nil)
		}
		st.SelectedStageKey.Set("")
		return true
	}
	cp := cloneRunDetail(*detail)
	if len(cp.Blueprint.Stages) == 0 && len(cp.BlueprintSnapshotJSON) > 0 {
		if cur := st.ActiveRun.Peek(); cur != nil &&
			cur.BlueprintSHA256 != "" &&
			cur.BlueprintSHA256 == cp.BlueprintSHA256 &&
			len(cur.Blueprint.Stages) > 0 {
			cp.Blueprint = cur.Blueprint
		} else if parsed, err := ParseBlueprintSnapshot(cp.BlueprintSnapshotJSON); err == nil {
			cp.Blueprint = parsed
		}
	}
	st.SelectedRunID.Set(cp.RunID)
	if !runDetailsEqual(st.ActiveRun.Peek(), &cp) {
		st.ActiveRun.Set(&cp)
	}
	return true
}

// ApplyQuotaSnapshot updates the quota utilization scopes on the UI thread if gen is current.
func (st *State) ApplyQuotaSnapshot(gen uint64, scopes []QuotaScopeView) bool {
	if st == nil || !st.IsFactoryGenCurrent(gen) {
		return false
	}
	st.Quotas.Set(slices.Clone(scopes))
	return true
}

// ApplyBrakeSnapshot updates the brake state on the UI thread if gen is current.
func (st *State) ApplyBrakeSnapshot(gen uint64, brake BrakeView) bool {
	if st == nil || !st.IsFactoryGenCurrent(gen) {
		return false
	}
	st.Brake.Set(brake)
	return true
}

// ApplyPendingApprovalsSnapshot updates the pending approval records on the UI thread if gen is current.
func (st *State) ApplyPendingApprovalsSnapshot(gen uint64, items []factoryv1.ApprovalRecord) bool {
	if st == nil || !st.IsFactoryGenCurrent(gen) {
		return false
	}
	st.PendingApprovals.Set(slices.Clone(items))
	return true
}

// ApplyStageLogs caches fetched L1 log tail text on the UI thread if gen is still current.
func (st *State) ApplyStageLogs(gen uint64, stageRunID, text string) bool {
	if st == nil || !st.IsStageGenCurrent(gen) || strings.TrimSpace(stageRunID) == "" {
		return false
	}
	if len(text) > maxStageLogCacheBytes {
		start := len(text) - maxStageLogCacheBytes
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		text = text[start:]
	}
	cur := st.StageLogsCache.Peek()
	if prev, ok := cur[stageRunID]; ok && prev == text {
		return true
	}
	next := maps.Clone(cur)
	if next == nil {
		next = make(map[string]string, 1)
	}
	next[stageRunID] = text
	st.mu.Lock()
	if idx := slices.Index(st.stageLogOrder, stageRunID); idx >= 0 {
		st.stageLogOrder = slices.Delete(st.stageLogOrder, idx, idx+1)
	}
	st.stageLogOrder = append(st.stageLogOrder, stageRunID)
	for len(st.stageLogOrder) > maxStageLogsCacheEntries {
		evict := st.stageLogOrder[0]
		st.stageLogOrder = st.stageLogOrder[1:]
		delete(next, evict)
	}
	st.mu.Unlock()
	st.StageLogsCache.Set(next)
	return true
}

func (st *State) getOrBuildStageDiffState(t kit.Tokens, stageRunID, filePath, patch string) *editor.DiffState {
	key := stageDiffCacheKey{
		stageRunID: stageRunID,
		filePath:   filePath,
		patch:      patch,
		palette:    t.Palette,
		termFont:   t.TerminalFont,
	}
	st.mu.Lock()
	if st.diffCacheState != nil && st.diffCacheKey == key {
		ds := st.diffCacheState
		st.mu.Unlock()
		return ds
	}
	st.mu.Unlock()
	ds := buildFlatStageDiffState(t, filePath, patch)
	st.mu.Lock()
	st.diffCacheKey = key
	st.diffCacheState = ds
	st.mu.Unlock()
	return ds
}

func runDetailsEqual(a, b *RunDetail) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.RunSummary != b.RunSummary ||
		!bytes.Equal(a.BlueprintSnapshotJSON, b.BlueprintSnapshotJSON) {
		return false
	}
	return slices.EqualFunc(a.Stages, b.Stages, stageRunViewsEqual)
}

func factoryItemsEqual(a, b []FactoryItem) bool {
	return slices.EqualFunc(a, b, func(x, y FactoryItem) bool {
		return x.ID == y.ID &&
			x.Name == y.Name &&
			x.Status == y.Status &&
			x.RootDir == y.RootDir &&
			x.IssuePrefix == y.IssuePrefix &&
			x.SafetyPreset == y.SafetyPreset &&
			x.EffectiveSafetyPreset == y.EffectiveSafetyPreset &&
			x.ActiveRuns == y.ActiveRuns &&
			x.PendingApprovals == y.PendingApprovals &&
			x.EmergencyStopped == y.EmergencyStopped &&
			x.ControlEpoch == y.ControlEpoch &&
			bytes.Equal(x.LatestBlueprintSnapshot, y.LatestBlueprintSnapshot)
	})
}

func stageRunViewsEqual(a, b StageRunView) bool {
	return a.StageRunID == b.StageRunID &&
		a.StageKey == b.StageKey &&
		a.Ordinal == b.Ordinal &&
		a.VisitNum == b.VisitNum &&
		a.AttemptNum == b.AttemptNum &&
		a.BranchIndex == b.BranchIndex &&
		a.Status == b.Status &&
		a.Outcome == b.Outcome &&
		a.StopReason == b.StopReason &&
		a.Worker == b.Worker &&
		a.WorkspaceIsolation == b.WorkspaceIsolation &&
		a.WorkspacePath == b.WorkspacePath &&
		a.ConversationID == b.ConversationID &&
		a.LastDurableSeq == b.LastDurableSeq &&
		a.GitCommitSHA == b.GitCommitSHA &&
		a.WeightedTokens == b.WeightedTokens &&
		a.ElapsedMS == b.ElapsedMS &&
		a.L1StderrTail == b.L1StderrTail &&
		a.DiffFilePath == b.DiffFilePath &&
		a.DiffPatch == b.DiffPatch &&
		a.L2PassedCount == b.L2PassedCount &&
		a.L2TotalCount == b.L2TotalCount &&
		a.L2Verdict == b.L2Verdict &&
		a.FinalOutputJSON == b.FinalOutputJSON &&
		a.LatestSummary == b.LatestSummary &&
		a.ErrorMessage == b.ErrorMessage &&
		a.CanFork == b.CanFork &&
		a.CanRewind == b.CanRewind &&
		slices.Equal(a.L2Findings, b.L2Findings)
}

func (st *State) ensureDiagramState(t kit.Tokens) *diagram.DiagramState {
	st.mu.Lock()
	ds := st.diagramState
	if ds == nil {
		ds = diagram.NewDiagramState(t)
		st.diagramState = ds
	}
	st.mu.Unlock()
	return ds
}

// DiagramState returns the current DiagramState if initialized, without mutating reactive signals.
func (st *State) DiagramState() *diagram.DiagramState {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.diagramState
}

func (st *State) ensureQuotaChartState(t kit.Tokens) *chart.ChartState {
	st.mu.Lock()
	cs := st.quotaChart
	if cs == nil {
		cs = chart.NewChartState(t)
		st.quotaChart = cs
	}
	st.mu.Unlock()
	return cs
}

func cloneRunDetail(in RunDetail) RunDetail {
	out := in
	if len(in.BlueprintSnapshotJSON) > 0 {
		out.BlueprintSnapshotJSON = slices.Clone(in.BlueprintSnapshotJSON)
	}
	if len(in.Blueprint.StageOrder) > 0 {
		out.Blueprint.StageOrder = slices.Clone(in.Blueprint.StageOrder)
	}
	if len(in.Blueprint.StartTransitions) > 0 {
		out.Blueprint.StartTransitions = slices.Clone(in.Blueprint.StartTransitions)
	}
	if len(in.Blueprint.Stages) > 0 {
		out.Blueprint.Stages = make(map[string]BlueprintStageMeta, len(in.Blueprint.Stages))
		for k, v := range in.Blueprint.Stages {
			v.Transitions = slices.Clone(v.Transitions)
			out.Blueprint.Stages[k] = v
		}
	}
	if len(in.Stages) > 0 {
		out.Stages = make([]StageRunView, len(in.Stages))
		for i, sr := range in.Stages {
			sr.L2Findings = slices.Clone(sr.L2Findings)
			out.Stages[i] = sr
		}
	}
	return out
}

func bindState(tokens kit.Tokens, st *State) (kit.Tokens, *State) {
	t := kit.ResolveTokensOrDefault(tokens)
	if st == nil {
		st = NewState()
	}
	if c := ui.Current(); c != nil {
		unbind := st.BindContext(c)
		ui.OnCleanup(unbind)
	}
	return t, st
}
