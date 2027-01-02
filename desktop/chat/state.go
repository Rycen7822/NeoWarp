package chat

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/config"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type reasoningOptsCacheKey struct {
	isLight   bool
	canvas    s.Color
	mutedInk  s.Color
	hintInk   s.Color
	findBG    s.Color
	fontScale int
	uiFont    string
	monoFont  string
}

type userOptsCacheKey struct {
	isLight        bool
	bodyInk        s.Color
	strongInk      s.Color
	mutedInk       s.Color
	linkInk        s.Color
	inlineCodeBG   s.Color
	codeBG         s.Color
	hairlineSubtle s.Color
	hairlineStrong s.Color
	findBG         s.Color
	fontScale      int
	uiFont         string
	monoFont       string
}

type PermissionMode string

const (
	PermissionAsk         PermissionMode = "ask"
	PermissionAcceptEdits PermissionMode = "accept-edits"
	PermissionAuto        PermissionMode = "auto"
	PermissionFullAccess  PermissionMode = "full-access"
	PermissionOwn         PermissionMode = "own"
)

func AllPermissionModes() []PermissionMode {
	return []PermissionMode{
		PermissionAsk,
		PermissionAcceptEdits,
		PermissionAuto,
		PermissionFullAccess,
		PermissionOwn,
	}
}

func CanonicalAgentID(id string) string {
	norm := strings.ToLower(strings.TrimSpace(id))
	switch norm {
	case "antigravity":
		return "agy"
	case "ag-ui":
		return "agui"
	default:
		return norm
	}
}

func SupportedPermissionModes(agentID string) []PermissionMode {
	if CanonicalAgentID(agentID) == "pi" {
		return []PermissionMode{PermissionFullAccess}
	}
	return AllPermissionModes()
}

func PermissionLabel(mode PermissionMode) string {
	switch mode {
	case PermissionAsk:
		return "Ask"
	case PermissionAcceptEdits:
		return "Accept edits"
	case PermissionAuto:
		return "Auto"
	case PermissionFullAccess:
		return "Full access"
	case PermissionOwn:
		return "Own"
	default:
		return "Ask"
	}
}

type ContentWidth string

const (
	ContentWidthDefault ContentWidth = "default"
	ContentWidthWide    ContentWidth = "wide"
	ContentWidthFull    ContentWidth = "full"

	DefaultFontScale = 100
	MinFontScale     = 85
	MaxFontScale     = 130
)

type ExpandHeight string

const (
	ExpandHeightCompact ExpandHeight = "compact"
	ExpandHeightLarge   ExpandHeight = "large"
	ExpandHeightFull    ExpandHeight = "full"
)

type ExpandHeights struct {
	Steps      ExpandHeight `json:"steps,omitempty"`
	Thinking   ExpandHeight `json:"thinking,omitempty"`
	ToolOutput ExpandHeight `json:"tool_output,omitempty"`
	InlineDiff ExpandHeight `json:"inline_diff,omitempty"`
}

func DefaultExpandHeights() ExpandHeights {
	return ExpandHeights{
		Steps:      ExpandHeightLarge,
		Thinking:   ExpandHeightLarge,
		ToolOutput: ExpandHeightLarge,
		InlineDiff: ExpandHeightLarge,
	}
}

func ExpandHeightsUniform(mode ExpandHeight) ExpandHeights {
	m := NormalizeExpandHeight(mode)
	return ExpandHeights{
		Steps:      m,
		Thinking:   NormalizeBoundedExpandHeight(m),
		ToolOutput: m,
		InlineDiff: NormalizeBoundedExpandHeight(m),
	}
}

func NormalizeExpandHeight(mode ExpandHeight) ExpandHeight {
	switch mode {
	case ExpandHeightCompact, ExpandHeightLarge, ExpandHeightFull:
		return mode
	default:
		return ExpandHeightLarge
	}
}

func NormalizeBoundedExpandHeight(mode ExpandHeight) ExpandHeight {
	if mode == ExpandHeightCompact {
		return ExpandHeightCompact
	}
	return ExpandHeightLarge
}

func NormalizeExpandHeights(h ExpandHeights) ExpandHeights {
	norm := func(mode ExpandHeight, spec config.ChatSizeSpec) ExpandHeight {
		if v, ok := config.NormalizeChatExpandHeight(string(mode), spec); ok {
			return ExpandHeight(v)
		}
		return ExpandHeightLarge
	}
	return ExpandHeights{
		Steps:      norm(h.Steps, config.ChatStepsExpandSpec),
		Thinking:   norm(h.Thinking, config.ChatThinkingExpandSpec),
		ToolOutput: norm(h.ToolOutput, config.ChatToolOutputExpandSpec),
		InlineDiff: norm(h.InlineDiff, config.ChatInlineDiffExpandSpec),
	}
}

// ContentWidthPX returns the column max width in DIPs (0 means 100% fill).
func ContentWidthPX(w ContentWidth) float32 {
	px, full := config.ResolveChatContentWidthPX(string(w))
	if full {
		return 0
	}
	return float32(px)
}

// ClampFontScale clamps pct into [MinFontScale, MaxFontScale], defaulting 0 to DefaultFontScale.
func ClampFontScale(pct int) int {
	if pct == 0 {
		return DefaultFontScale
	}
	return min(max(pct, MinFontScale), MaxFontScale)
}

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleReasoning Role = "reasoning"
	RoleTool      Role = "tool"
	RoleSystem    Role = "system"
)

type DeliveryMode string

const (
	DeliverySend  DeliveryMode = "send"
	DeliveryQueue DeliveryMode = "queue"
	DeliverySteer DeliveryMode = "steer"
)

type ToolStatus string

const (
	ToolStatusRunning     ToolStatus = "running"
	ToolStatusDone        ToolStatus = "done"
	ToolStatusFailed      ToolStatus = "failed"
	ToolStatusInterrupted ToolStatus = "interrupted"
)

type ToolBlock struct {
	ID               string
	Kind             string
	Name             string
	Summary          string
	Path             string
	Line             int
	EndLine          int
	Command          string
	ArgsJSON         string
	Output           string
	OutputTruncated  bool
	ThenRunCommand   string
	ThenRunStatus    string
	Status           ToolStatus
	DurationMs       int64
	DiffPatch        string
	Additions        int
	Deletions        int
	ActiveThinking   bool
	IsQuestion       bool
	QuestionCount    int
	QuestionResolved bool
	IsSubagent       bool
	SubagentID       string
	IsBackgroundTask bool
	IsReceipt        bool
	ViewedImage      string
	TodoStepsJSON    string
}

type DiffFileSummary struct {
	Path      string
	Additions int
	Deletions int
	Patch     string
}

type TurnSummary struct {
	TurnID         string
	Duration       time.Duration
	Settled        bool
	Files          []DiffFileSummary
	TotalAdditions int
	TotalDeletions int
}

type QuestionPromptQA struct {
	Count    int
	Summary  string
	Output   string
	Resolved bool
}

type ResolutionReceipt struct {
	ID        string
	Kind      string
	Summary   string
	Answer    string
	Device    string
	Timestamp time.Time
}

// MessageRow is a stable ui.List pointer whose mutable fields live in inner signals
// so streaming updates never trigger sibling row rebuilds.
type MessageRow struct {
	ID                  string
	TurnID              string
	Role                Role
	AgentLabel          string
	CreatedAt           time.Time
	CompletedAt         time.Time
	DurationMs          int64
	OutlivesTurn        bool
	ExplainsTurn        bool
	ReportsFailure      bool
	EndsAnswer          bool
	HasReceipt          bool
	Receipt             *ResolutionReceipt
	TurnSummary         *TurnSummary
	Attachments         []Attachment
	Reply               *ReplyTarget
	NoticeKind          string
	NoticeDetail        string
	NoticeMeta          string
	OnNoticeClick       func()
	DeclarativeHost     *declarative.DeclarativeHost
	DeclarativeViewID   string
	OnExpandDeclarative func(viewID string)

	Text           *ui.Signal[string]
	Done           *ui.Signal[bool]
	Streaming      *ui.Signal[bool]
	Tools          *ui.Signal[[]ToolBlock]
	UserExpanded   *ui.Signal[bool]
	DiffOpen       *ui.Signal[bool]
	Metadata       *ui.Signal[string]
	OpenUISource   *ui.Signal[string]
	turnSummaryRev *ui.Signal[uint64]
	attachRev      *ui.Signal[uint64]

	textMu       sync.Mutex
	outlineCache rowOutlineCache
	openuiMu     sync.Mutex
	openuiRT     map[int]*openui.Runtime
}

func NewMessageRow(id, turnID string, role Role, text string, streaming bool) *MessageRow {
	return &MessageRow{
		ID:             id,
		TurnID:         turnID,
		Role:           role,
		CreatedAt:      time.Now(),
		Text:           ui.NewSignal(text),
		Done:           ui.NewSignal(!streaming),
		Streaming:      ui.NewSignal(streaming),
		Tools:          ui.NewSignalFunc[[]ToolBlock](nil, slices.Equal),
		UserExpanded:   ui.NewSignal(false),
		DiffOpen:       ui.NewSignal(false),
		Metadata:       ui.NewSignal(""),
		OpenUISource:   ui.NewSignal(""),
		turnSummaryRev: ui.NewSignal(uint64(0)),
		attachRev:      ui.NewSignal(uint64(0)),
	}
}

func (r *MessageRow) bumpTurnSummary() {
	if r == nil || r.turnSummaryRev == nil {
		return
	}
	r.turnSummaryRev.Set(r.turnSummaryRev.Peek() + 1)
}

func (r *MessageRow) bumpAttachments() {
	if r == nil || r.attachRev == nil {
		return
	}
	r.attachRev.Set(r.attachRev.Peek() + 1)
}

func (r *MessageRow) SetText(text string) {
	if r == nil || r.Text == nil {
		return
	}
	r.textMu.Lock()
	r.Text.Set(text)
	r.textMu.Unlock()
}

func (r *MessageRow) SetAttachments(atts []Attachment) {
	if r == nil {
		return
	}
	r.Attachments = slices.Clone(atts)
	r.bumpAttachments()
}

func (r *MessageRow) UpdateAttachmentThumb(attID, path string, thumb *ui.Bitmap) bool {
	if r == nil || thumb == nil || len(r.Attachments) == 0 {
		return false
	}
	updated := false
	for i := range r.Attachments {
		if (attID != "" && r.Attachments[i].ID == attID) || (path != "" && r.Attachments[i].Path == path) {
			if r.Attachments[i].Thumb == nil {
				r.Attachments[i].Thumb = thumb
				updated = true
			}
		}
	}
	if updated {
		r.bumpAttachments()
	}
	return updated
}

func (r *MessageRow) UpdateAttachmentPath(oldPath, newPath string) bool {
	if r == nil || oldPath == "" || newPath == "" || oldPath == newPath || len(r.Attachments) == 0 {
		return false
	}
	updated := false
	for i := range r.Attachments {
		if r.Attachments[i].Path == oldPath {
			r.Attachments[i].Path = newPath
			updated = true
		}
	}
	if updated {
		r.bumpAttachments()
	}
	return updated
}

func (r *MessageRow) openuiRuntime(slot int, toolHandler openui.ToolHandlerCtx) *openui.Runtime {
	if r == nil {
		return openui.NewRuntimeCtx(toolHandler)
	}
	r.openuiMu.Lock()
	defer r.openuiMu.Unlock()
	if r.openuiRT == nil {
		r.openuiRT = make(map[int]*openui.Runtime)
	}
	rt, ok := r.openuiRT[slot]
	if !ok {
		rt = openui.NewRuntimeCtx(toolHandler)
		r.openuiRT[slot] = rt
		return rt
	}
	rt.SetToolHandlerCtx(toolHandler)
	return rt
}

func (r *MessageRow) cancelOpenUIRuntimes() {
	if r == nil {
		return
	}
	var rts []*openui.Runtime
	r.openuiMu.Lock()
	for _, rt := range r.openuiRT {
		if rt != nil {
			rts = append(rts, rt)
		}
	}
	clear(r.openuiRT)
	r.openuiMu.Unlock()
	for _, rt := range rts {
		rt.CancelInFlight()
	}
}

func (r *MessageRow) AppendText(delta string) {
	if r == nil || delta == "" {
		return
	}
	r.textMu.Lock()
	r.Text.Set(r.Text.Peek() + delta)
	r.textMu.Unlock()
}

func (r *MessageRow) MarkDone() {
	if r == nil {
		return
	}
	if r.CompletedAt.IsZero() {
		r.CompletedAt = time.Now()
	}
	if r.DurationMs <= 0 && !r.CreatedAt.IsZero() {
		if d := r.CompletedAt.Sub(r.CreatedAt).Milliseconds(); d > 0 {
			r.DurationMs = d
		}
	}
	r.Streaming.Set(false)
	r.Done.Set(true)
}

func (r *MessageRow) SetTools(blocks []ToolBlock) {
	if r == nil {
		return
	}
	if slices.Equal(r.Tools.Peek(), blocks) {
		return
	}
	r.Tools.Set(slices.Clone(blocks))
}

// HasHeavyDiff reports whether the row should defer inline diff rendering via MadeWhileShown.
func (r *MessageRow) HasHeavyDiff() bool {
	if r == nil {
		return false
	}
	if r.TurnSummary != nil && len(r.TurnSummary.Files) > 0 {
		return true
	}
	for _, tb := range r.Tools.Peek() {
		if tb.DiffPatch != "" {
			return true
		}
	}
	return false
}

type ReplyTarget struct {
	ID         string
	MessageID  string
	Author     Role
	AgentLabel string
	Excerpt    string
	Linked     bool
}

type SelectionQuote struct {
	ID         string
	SourcePath string
	LineStart  int
	LineEnd    int
	Text       string
}

type Attachment struct {
	ID        string
	Name      string
	Path      string
	MimeType  string
	SizeBytes int64
	Thumb     *ui.Bitmap
	RawPNG    []byte
	Uploading bool
	Progress  float32
}

type QueuedMessage struct {
	ID           string
	Text         string
	TargetAgent  string
	DeliveryMode DeliveryMode
	State        string
	HoldReason   string
	EditText     string
}

type QueuePauseState struct {
	Paused     bool
	Reason     string
	UsageLimit bool
	Detail     string
}

type PlanStep struct {
	Title  string
	Status string
}

func NormalizePlanStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "done", "completed", "complete", "finished":
		return "completed"
	case "in_progress", "in-progress", "inprogress", "running", "active":
		return "in_progress"
	case "skipped":
		return "skipped"
	case "failed", "error":
		return "failed"
	case "cancelled", "canceled":
		return "cancelled"
	default:
		return "pending"
	}
}

func ParsePlanStepsJSON(raw string) []PlanStep {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil
	}
	var wire []struct {
		Title   string `json:"title"`
		Content string `json:"content"`
		Status  string `json:"status"`
	}
	if json.Unmarshal([]byte(clean), &wire) != nil || len(wire) == 0 {
		return nil
	}
	out := make([]PlanStep, 0, len(wire))
	for _, st := range wire {
		title := strings.TrimSpace(st.Title)
		if title == "" {
			title = strings.TrimSpace(st.Content)
		}
		if title == "" {
			continue
		}
		out = append(out, PlanStep{
			Title:  title,
			Status: NormalizePlanStatus(st.Status),
		})
	}
	return out
}

func CountCompletedPlanSteps(steps []PlanStep) int {
	done := 0
	for _, st := range steps {
		if NormalizePlanStatus(st.Status) == "completed" {
			done++
		}
	}
	return done
}

func ActivePlanStepTitle(steps []PlanStep) string {
	var firstPending string
	for _, st := range steps {
		title := strings.TrimSpace(st.Title)
		if title == "" {
			continue
		}
		switch NormalizePlanStatus(st.Status) {
		case "in_progress":
			return title
		case "pending":
			if firstPending == "" {
				firstPending = title
			}
		}
	}
	return firstPending
}

func SummarizePlanSteps(steps []PlanStep) string {
	if len(steps) == 0 {
		return ""
	}
	done := CountCompletedPlanSteps(steps)
	active := ActivePlanStepTitle(steps)
	if active != "" {
		return fmt.Sprintf("%d/%d \u00b7 %s", done, len(steps), active)
	}
	return fmt.Sprintf("%d/%d", done, len(steps))
}

type ContextUsageCategory struct {
	Name       string
	Tokens     int
	Percentage float32
	Deferred   bool
}

type ContextUsage struct {
	UsedTokens           int
	WindowTokens         int
	InstructionsTokens   int
	ConversationTokens   int
	InputTokens          int
	CacheReadTokens      int
	CacheWriteTokens     int
	OutputTokens         int
	CacheHitPct          float64
	HasCacheHitPct       bool
	OutputTokensPerSec   float64
	OutputSpeedKind      string
	Percentage           float32
	AutoCompactThreshold float32
	Critical             bool
	ContextReset         bool
	Categories           []ContextUsageCategory
}

type UsageLimitNotice struct {
	Active         bool
	Interrupted    bool
	Reason         string
	ResetHint      string
	CanContinue    bool
	CanSwitchAgent bool
}

const maxTrayNotices = 40

type TrayNotice struct {
	Level string
	Text  string
	Count int
}

type RecoverySession struct {
	SessionID    string
	Title        string
	AgentLabel   string
	Status       string
	LatestPrompt string
}

type RecoveryBannerState struct {
	Visible  bool
	Phase    string
	Expanded bool
	Sessions []RecoverySession
}

type ModelChoice struct {
	AgentID       string
	AgentLabel    string
	ModelID       string
	ModelLabel    string
	Efforts       []string
	DefaultEffort string
	SupportsFast  bool
	Preferred     bool
	ContextWindow int
}

func DefaultAgentChoices() []string {
	return []string{"codex", "pi", "agy", "claude"}
}

func AgentDisplayName(agentID string) string {
	switch strings.ToLower(strings.TrimSpace(agentID)) {
	case "codex":
		return "Codex"
	case "pi":
		return "Pi"
	case "agy", "antigravity":
		return "Antigravity"
	case "claude":
		return "Claude"
	case "opencode":
		return "OpenCode"
	case "agui":
		return "AG-UI"
	case "":
		return "Codex"
	default:
		return strings.TrimSpace(agentID)
	}
}

type WorkerEntry struct {
	ID             string
	ParentID       string
	Name           string
	Kind           string
	Status         string
	Summary        string
	NeedsAttention bool
	DockDismissed  bool
	Transcript     *SessionState
}

func HasDockWorkers(workers []WorkerEntry) bool {
	for _, w := range workers {
		if !w.DockDismissed || isWorkerStoppable(w) {
			return true
		}
	}
	return false
}

func DockWorkers(workers []WorkerEntry) []WorkerEntry {
	var out []WorkerEntry
	for _, w := range workers {
		if !w.DockDismissed || isWorkerStoppable(w) {
			out = append(out, w)
		}
	}
	return out
}

func (s *SessionState) DismissWorkerDock() {
	if s == nil {
		return
	}
	if s.WorkerRosterOpen != nil && s.WorkerRosterOpen.Peek() {
		s.WorkerRosterOpen.Set(false)
	}
	if s.Workers == nil {
		return
	}
	workers := s.Workers.Peek()
	if len(workers) == 0 {
		return
	}
	changed := false
	for _, w := range workers {
		if !w.DockDismissed {
			changed = true
			break
		}
	}
	if !changed {
		return
	}
	next := slices.Clone(workers)
	for i := range next {
		next[i].DockDismissed = true
	}
	s.Workers.Set(next)
}

type SendPayload struct {
	Text           string
	Mode           DeliveryMode
	Reply          *ReplyTarget
	Quote          *SelectionQuote
	Attachments    []Attachment
	PermissionMode PermissionMode
	ModelID        string
	Effort         string
	FastMode       bool
	PlanMode       bool
}

type PromptResolution struct {
	RequestID       string
	SubagentID      string
	Kind            string
	Decision        string
	Scope           string
	Answers         map[string][]string
	CustomAnswers   map[string]string
	DeclineFeedback string
	Prompt          *PromptRequest
}

type ChatActions interface {
	Send(payload SendPayload)
	Stop()
	LoadOlderHistory(cursor string, limit int)
	OpenFile(path string, line int)
	OpenFileExternal(path string)
	OpenDiff(path string)
	RunInTerminal(code, language string)
	UpdateSettings(fontScale int, width ContentWidth)
	SetPermissionMode(mode PermissionMode)
	SetPlanMode(on bool)
	SetModel(agentID, modelID, effort string, fast bool)
	RefreshModels(agentID string, force bool)
	PickAttachments()
	ClearGoal()
	SendAllQueued()
	ResumeQueue()
	EditQueued(id, text string)
	MoveQueued(id string, delta int)
	RemoveQueued(id string)
	SteerQueued(id string)
	ResolvePrompt(res PromptResolution)
	ContinueInterrupted()
	SwitchAgent()
	QueryPicker(mode PickerMode, query string) []PickerItem
	AttachFiles(paths []string)
	AttachImageBytes(name, mime string, raw []byte)
	StopWorker(workerID string)
	StopAllWorkers()
	OpenSubagentPanel(workerID string) bool
	OpenSwarmPanel() bool
	ResumeRecovery(sessionIDs []string)
	OpenRecoverySession(sessionID string)
	DismissRecovery()
	RewindToMessage(messageID string)
	OpenUIAction(messageID string, ev openui.ActionEvent)
	JumpToOutline(entry OutlineEntry)
	SearchHistory(query, anchorID string) []FindMatch
	LoadFullToolOutput(itemID string, done func(fullOutput string, err error))
}

type CallbackActions struct {
	OnSend                func(SendPayload)
	OnStop                func()
	OnLoadOlderHistory    func(cursor string, limit int)
	OnOpenFile            func(path string, line int)
	OnOpenFileExternal    func(path string)
	OnOpenDiff            func(path string)
	OnRunInTerminal       func(code, language string)
	OnUpdateSettings      func(fontScale int, width ContentWidth)
	OnSetPermissionMode   func(PermissionMode)
	OnSetPlanMode         func(bool)
	OnSetModel            func(agentID, modelID, effort string, fast bool)
	OnRefreshModels       func(agentID string, force bool)
	OnPickAttachments     func()
	OnClearGoal           func()
	OnSendAllQueued       func()
	OnResumeQueue         func()
	OnEditQueued          func(id, text string)
	OnMoveQueued          func(id string, delta int)
	OnRemoveQueued        func(id string)
	OnSteerQueued         func(id string)
	OnResolvePrompt       func(PromptResolution)
	OnContinueInterrupted func()
	OnSwitchAgent         func()
	OnQueryPicker         func(mode PickerMode, query string) []PickerItem
	OnAttachFiles         func(paths []string)
	OnAttachImageBytes    func(name, mime string, raw []byte)
	OnStopWorker          func(workerID string)
	OnStopAllWorkers      func()
	OnOpenSubagentPanel   func(workerID string) bool
	OnOpenSwarmPanel      func() bool
	OnResumeRecovery      func(sessionIDs []string)
	OnOpenRecoverySession func(sessionID string)
	OnDismissRecovery     func()
	OnRewindToMessage     func(messageID string)
	OnOpenUIAction        func(messageID string, ev openui.ActionEvent)
	OnJumpToOutline       func(entry OutlineEntry)
	OnSearchHistory       func(query, anchorID string) []FindMatch
	OnLoadFullToolOutput  func(itemID string, done func(fullOutput string, err error))
	OnSendPrompt          func(prompt string)
	OnTaskToggle          func(rowID string, line int, checked bool)
}

func (a *CallbackActions) Send(p SendPayload) {
	if a != nil && a.OnSend != nil {
		a.OnSend(p)
	}
}

func (a *CallbackActions) Stop() {
	if a != nil && a.OnStop != nil {
		a.OnStop()
	}
}

func (a *CallbackActions) LoadOlderHistory(cursor string, limit int) {
	if a != nil && a.OnLoadOlderHistory != nil {
		a.OnLoadOlderHistory(cursor, limit)
	}
}

func (a *CallbackActions) OpenFile(path string, line int) {
	if a != nil && a.OnOpenFile != nil {
		a.OnOpenFile(path, line)
	}
}

func (a *CallbackActions) OpenFileExternal(path string) {
	if a == nil {
		return
	}
	if a.OnOpenFileExternal != nil {
		a.OnOpenFileExternal(path)
		return
	}
	if a.OnOpenFile != nil {
		a.OnOpenFile(path, 1)
	}
}

func (a *CallbackActions) OpenDiff(path string) {
	if a != nil && a.OnOpenDiff != nil {
		a.OnOpenDiff(path)
	}
}

func (a *CallbackActions) RunInTerminal(code, language string) {
	if a != nil && a.OnRunInTerminal != nil {
		a.OnRunInTerminal(code, language)
	}
}

func (a *CallbackActions) UpdateSettings(fontScale int, width ContentWidth) {
	if a != nil && a.OnUpdateSettings != nil {
		a.OnUpdateSettings(fontScale, width)
	}
}

func (a *CallbackActions) SetPermissionMode(mode PermissionMode) {
	if a != nil && a.OnSetPermissionMode != nil {
		a.OnSetPermissionMode(mode)
	}
}

func (a *CallbackActions) SetPlanMode(on bool) {
	if a != nil && a.OnSetPlanMode != nil {
		a.OnSetPlanMode(on)
	}
}

func (a *CallbackActions) SetModel(agentID, modelID, effort string, fast bool) {
	if a != nil && a.OnSetModel != nil {
		a.OnSetModel(agentID, modelID, effort, fast)
	}
}

func (a *CallbackActions) RefreshModels(agentID string, force bool) {
	if a != nil && a.OnRefreshModels != nil {
		a.OnRefreshModels(agentID, force)
	}
}

func (a *CallbackActions) PickAttachments() {
	if a != nil && a.OnPickAttachments != nil {
		a.OnPickAttachments()
	}
}

func (a *CallbackActions) ClearGoal() {
	if a != nil && a.OnClearGoal != nil {
		a.OnClearGoal()
	}
}

func (a *CallbackActions) SendAllQueued() {
	if a != nil && a.OnSendAllQueued != nil {
		a.OnSendAllQueued()
	}
}

func (a *CallbackActions) ResumeQueue() {
	if a != nil && a.OnResumeQueue != nil {
		a.OnResumeQueue()
	}
}

func (a *CallbackActions) EditQueued(id, text string) {
	if a != nil && a.OnEditQueued != nil {
		a.OnEditQueued(id, text)
	}
}

func (a *CallbackActions) MoveQueued(id string, delta int) {
	if a != nil && a.OnMoveQueued != nil {
		a.OnMoveQueued(id, delta)
	}
}

func (a *CallbackActions) RemoveQueued(id string) {
	if a != nil && a.OnRemoveQueued != nil {
		a.OnRemoveQueued(id)
	}
}

func (a *CallbackActions) SteerQueued(id string) {
	if a != nil && a.OnSteerQueued != nil {
		a.OnSteerQueued(id)
	}
}

func (a *CallbackActions) ResolvePrompt(res PromptResolution) {
	if a != nil && a.OnResolvePrompt != nil {
		a.OnResolvePrompt(res)
	}
}

func (a *CallbackActions) ContinueInterrupted() {
	if a != nil && a.OnContinueInterrupted != nil {
		a.OnContinueInterrupted()
	}
}

func (a *CallbackActions) SwitchAgent() {
	if a != nil && a.OnSwitchAgent != nil {
		a.OnSwitchAgent()
	}
}

func (a *CallbackActions) QueryPicker(mode PickerMode, query string) []PickerItem {
	if a != nil && a.OnQueryPicker != nil {
		return a.OnQueryPicker(mode, query)
	}
	return nil
}

func (a *CallbackActions) AttachFiles(paths []string) {
	if a != nil && a.OnAttachFiles != nil {
		a.OnAttachFiles(paths)
	}
}

func (a *CallbackActions) AttachImageBytes(name, mime string, raw []byte) {
	if a != nil && a.OnAttachImageBytes != nil {
		a.OnAttachImageBytes(name, mime, raw)
	}
}

func (a *CallbackActions) StopWorker(workerID string) {
	if a != nil && a.OnStopWorker != nil {
		a.OnStopWorker(workerID)
	}
}

func (a *CallbackActions) StopAllWorkers() {
	if a != nil && a.OnStopAllWorkers != nil {
		a.OnStopAllWorkers()
	}
}

func (a *CallbackActions) OpenSubagentPanel(workerID string) bool {
	if a != nil && a.OnOpenSubagentPanel != nil {
		return a.OnOpenSubagentPanel(workerID)
	}
	return false
}

func (a *CallbackActions) OpenSwarmPanel() bool {
	if a != nil && a.OnOpenSwarmPanel != nil {
		return a.OnOpenSwarmPanel()
	}
	return false
}

func (a *CallbackActions) ResumeRecovery(sessionIDs []string) {
	if a != nil && a.OnResumeRecovery != nil {
		a.OnResumeRecovery(sessionIDs)
	}
}

func (a *CallbackActions) OpenRecoverySession(sessionID string) {
	if a != nil && a.OnOpenRecoverySession != nil {
		a.OnOpenRecoverySession(sessionID)
	}
}

func (a *CallbackActions) DismissRecovery() {
	if a != nil && a.OnDismissRecovery != nil {
		a.OnDismissRecovery()
	}
}

func (a *CallbackActions) RewindToMessage(messageID string) {
	if a != nil && a.OnRewindToMessage != nil {
		a.OnRewindToMessage(messageID)
	}
}

func (a *CallbackActions) OpenUIAction(messageID string, ev openui.ActionEvent) {
	if a != nil && a.OnOpenUIAction != nil {
		a.OnOpenUIAction(messageID, ev)
	}
}

func (a *CallbackActions) JumpToOutline(entry OutlineEntry) {
	if a != nil && a.OnJumpToOutline != nil {
		a.OnJumpToOutline(entry)
	}
}

func (a *CallbackActions) SearchHistory(query, anchorID string) []FindMatch {
	if a != nil && a.OnSearchHistory != nil {
		return a.OnSearchHistory(query, anchorID)
	}
	return nil
}

func (a *CallbackActions) LoadFullToolOutput(itemID string, done func(fullOutput string, err error)) {
	if a != nil && a.OnLoadFullToolOutput != nil {
		a.OnLoadFullToolOutput(itemID, done)
		return
	}
	if done != nil {
		done("", fmt.Errorf("full tool output unavailable"))
	}
}

// SendPrompt dispatches prompt via OnSendPrompt, falling back to OnSend.
func (a *CallbackActions) SendPrompt(prompt string) {
	if a == nil {
		return
	}
	if a.OnSendPrompt != nil {
		a.OnSendPrompt(prompt)
		return
	}
	if a.OnSend != nil {
		a.OnSend(SendPayload{Text: prompt})
	}
}

func (a *CallbackActions) ToggleTask(rowID string, line int, checked bool) {
	if a != nil && a.OnTaskToggle != nil {
		a.OnTaskToggle(rowID, line, checked)
	}
}

type SecretScope string

const (
	SecretScopeOnce    SecretScope = "once"
	SecretScopeSession SecretScope = "session"
	SecretScopeBot     SecretScope = "bot"
)

type SecretRequest struct {
	ID           string
	Key          string
	Title        string
	Description  string
	Placeholder  string
	DefaultScope SecretScope
}

type reasoningScrollEntry struct {
	scroll         *ui.ScrollState
	autoFollow     bool
	holdAutoFollow bool
}

type SessionState struct {
	SessionID string

	Title             *ui.Signal[string]
	AgentID           *ui.Signal[string]
	AgentLabel        *ui.Signal[string]
	ModelID           *ui.Signal[string]
	ModelLabel        *ui.Signal[string]
	Effort            *ui.Signal[string]
	FastMode          *ui.Signal[bool]
	PermissionMode    *ui.Signal[PermissionMode]
	PlanMode          *ui.Signal[bool]
	ContentWidth      *ui.Signal[ContentWidth]
	ExpandHeights     *ui.Signal[ExpandHeights]
	FontScale         *ui.Signal[int]
	BotHomeName       *ui.Signal[string]
	BotHomeSummary    *ui.Signal[string]
	BotHomeOpen       *ui.Signal[bool]
	EnableOpenUI      bool
	IsBotSession      bool
	OpenUIToolHandler openui.ToolHandlerCtx
	OpenUIHostPaused  ui.Reader[bool]
	OpenUILivePolicy  ui.Reader[openui.LivePolicy]

	Rows                 *ui.Signal[[]*MessageRow]
	Scroll               *ui.ScrollState
	FollowingEnd         *ui.Signal[bool]
	Hydrating            *ui.Signal[bool]
	HasOlderHistory      *ui.Signal[bool]
	LoadingOlder         *ui.Signal[bool]
	DeferOlderAutoLoad   *ui.Signal[bool]
	OlderCursor          *ui.Signal[string]
	prependSeq           *ui.Signal[uint64]
	ExpandedToolRuns     *ui.Set[string]
	FullExpandedToolRuns *ui.Set[string]
	ExpandedTurns        *ui.Set[string]
	SettledTurns         *ui.Set[string]

	Draft                   *ui.TextBuffer
	Attachments             *ui.Signal[[]Attachment]
	ReplyTarget             *ui.Signal[*ReplyTarget]
	SelectionQuote          *ui.Signal[*SelectionQuote]
	Queue                   *ui.Signal[[]QueuedMessage]
	QueuePause              *ui.Signal[QueuePauseState]
	QueueRevision           *ui.Signal[string]
	PlanSteps               *ui.Signal[[]PlanStep]
	ThreadGoal              *ui.Signal[string]
	ActivePrompt            *ui.Signal[*PromptRequest]
	ContextUsage            *ui.Signal[*ContextUsage]
	UsageLimit              *ui.Signal[UsageLimitNotice]
	RecoveryBanner          *ui.Signal[RecoveryBannerState]
	Workers                 *ui.Signal[[]WorkerEntry]
	SwarmActive             *ui.Signal[bool]
	ActiveSubagentID        *ui.Signal[string]
	SelectedSidebarSubagent *ui.Signal[string]
	ActivityLine            *ui.Signal[string]
	Busy                    *ui.Signal[bool]
	Compacting              *ui.Signal[bool]
	CompactingStartedAt     *ui.Signal[time.Time]
	QueueFollowUps          *ui.Signal[bool]
	EnvID                   *ui.Signal[string]
	Models                  *ui.Signal[[]ModelChoice]
	ModelsAgent             *ui.Signal[string]
	ModelsEnvID             *ui.Signal[string]
	ModelsLoading           *ui.Signal[bool]
	ModelsError             *ui.Signal[string]
	ModelPickerOpen         *ui.Signal[bool]
	PermPickerOpen          *ui.Signal[bool]
	WorkerRosterOpen        *ui.Signal[bool]
	SubagentSwitcherOpen    *ui.Signal[bool]
	Notice                  *ui.Signal[string]
	TrayNotices             *ui.Signal[[]TrayNotice]
	TrayNoticesExpanded     *ui.Signal[bool]
	Outline                 *ui.Signal[[]OutlineEntry]
	ActiveOutlineID         *ui.Signal[string]
	Lightbox                *ui.Signal[*LightboxImage]
	LightboxZoom            *ui.Signal[float32]
	Gallery                 *ui.Signal[[]LightboxImage]
	LightboxIndex           *ui.Signal[int]
	UnreadAnchorRowID       *ui.Signal[string]
	LandedRowID             *ui.Signal[string]
	OnForkFromRow           func(rowID string)
	OnToggleBotHome         func()
	OnDownloadImage         func(img LightboxImage)
	OnCopyImage             func(img LightboxImage)
	OnOpenImageFile         func(path string)
	OnRemoveAttachment      func(att Attachment)
	OnFollowUp              func(prompt string)
	OnTaskToggle            func(rowID string, line int, checked bool)
	OnSubmitSecret          func(key, value, scope string)
	OnCancelSecret          func(key string)
	OnQuoteAnnotate         func(anchor, snippet, note string)
	OnReportNotDrawn        func(surfaceID string, diagnostics []openui.Diagnostic)
	OnCanvasPersistOpen     func(surfaceID, title, openuiSource string)
	OnCanvasUndo            func(canvasID string)
	OnCanvasPinToBoard      func(canvasID, boardID, title, openuiSource string)
	OnCanvasSaveWarehouse   func(canvasID, title, openuiSource string)
	OnCanvasFromWarehouse   func()
	OnCanvasSelect          func(canvasID string)
	OnOpenUIPatchFence      func(targetID, patchSource string)

	CanvasOpen      *ui.Signal[bool]
	CanvasID        *ui.Signal[string]
	CanvasSurfaceID *ui.Signal[string]
	CanvasTitle     *ui.Signal[string]
	CanvasSource    *ui.Signal[string]
	CanvasRevision  *ui.Signal[int64]
	CanvasBoardID   *ui.Signal[string]
	CanvasCanUndo   *ui.Signal[bool]
	CanvasList      *ui.Signal[[]bothome.CanvasSummary]
	CanvasWidth     *ui.Signal[float32]
	ActiveSecret    *ui.Signal[*SecretRequest]

	History *HistoryRing
	Picker  *PickerState
	Find    *FindState

	mu                      sync.RWMutex
	rows                    []*MessageRow
	rowByID                 map[string]*MessageRow
	rowIdxByID              map[string]int
	visibleRowsSnap         atomic.Pointer[[]*MessageRow]
	pendingInlineOpenUI     map[string]map[int]openui.RuntimeSnapshot
	pendingRestoreScrollY   float32
	pendingRestoreAnchorID  string
	hasPendingRestoreScroll bool
	canvasMu                sync.Mutex
	canvasRT                *openui.Runtime
	canvasRTID              string
	canvasState             map[string]any
	notDrawnMu              sync.Mutex
	notDrawnReported        map[string]string
	patchFenceMu            sync.Mutex
	patchFenceApplied       map[string]bool
	patchFenceLive          map[string]bool
	disclosureMu            sync.Mutex
	disclosureOpen          map[string]*ui.Signal[bool]
	disclosureTouched       map[string]bool
	toolRunTouched          map[string]bool
	toolScroll              map[string]*ui.ScrollState
	reasoningStart          map[string]time.Time
	reasoningDurMs          map[string]int64
	reasoningLive           map[string]bool
	reasoningScroll         map[string]*reasoningScrollEntry
	codeWrapMu              sync.Mutex
	codeWrap                map[string]*ui.Signal[bool]
	mdCacheMu               sync.Mutex
	reasoningMdOpts         map[reasoningOptsCacheKey]*markdown.Options
	userMdBase              weak.Pointer[markdown.Options]
	userMdOpts              map[userOptsCacheKey]*markdown.Options
	promptMu                sync.Mutex
	promptCard              *PromptCardState
	pendingPromptDraft      *PromptDraftSnapshot
	questionAnswers         map[string]QuestionPromptQA
	promptEpoch             atomic.Uint64
	unmountedMu             sync.Mutex
	rowSeq                  atomic.Int64
	attachSeq               atomic.Uint64
	uiCtx                   kit.ContextBinder
	listRef                 atomic.Pointer[ui.ListElement[*MessageRow, string]]
	listMountSeq            atomic.Uint64
	mountSeq                atomic.Uint64
	pendingEffortDelta      atomic.Int64
}

func NewSessionState(sessionID, title string) *SessionState {
	if strings.TrimSpace(title) == "" {
		title = "Chat"
	}
	return &SessionState{
		SessionID:               sessionID,
		Title:                   ui.NewSignal(title),
		AgentID:                 ui.NewSignal(""),
		AgentLabel:              ui.NewSignal("Agent"),
		ModelID:                 ui.NewSignal(""),
		ModelLabel:              ui.NewSignal("Default"),
		Effort:                  ui.NewSignal(""),
		FastMode:                ui.NewSignal(false),
		PermissionMode:          ui.NewSignal(PermissionAsk),
		PlanMode:                ui.NewSignal(false),
		ContentWidth:            ui.NewSignal(ContentWidthDefault),
		ExpandHeights:           ui.NewSignal(DefaultExpandHeights()),
		FontScale:               ui.NewSignal(DefaultFontScale),
		BotHomeName:             ui.NewSignal(""),
		BotHomeSummary:          ui.NewSignal(""),
		BotHomeOpen:             ui.NewSignal(false),
		EnableOpenUI:            true,
		Rows:                    ui.NewSignalFunc[[]*MessageRow](nil, nil),
		Scroll:                  ui.NewScrollState(),
		FollowingEnd:            ui.NewSignal(true),
		Hydrating:               ui.NewSignal(false),
		HasOlderHistory:         ui.NewSignal(false),
		LoadingOlder:            ui.NewSignal(false),
		DeferOlderAutoLoad:      ui.NewSignal(false),
		OlderCursor:             ui.NewSignal(""),
		prependSeq:              ui.NewSignal(uint64(0)),
		ExpandedToolRuns:        ui.NewSet[string](),
		FullExpandedToolRuns:    ui.NewSet[string](),
		ExpandedTurns:           ui.NewSet[string](),
		SettledTurns:            ui.NewSet[string](),
		Draft:                   ui.NewTextBuffer(""),
		Attachments:             ui.NewSignalFunc[[]Attachment](nil, nil),
		ReplyTarget:             ui.NewSignal[*ReplyTarget](nil),
		SelectionQuote:          ui.NewSignal[*SelectionQuote](nil),
		Queue:                   ui.NewSignalFunc[[]QueuedMessage](nil, nil),
		QueuePause:              ui.NewSignal(QueuePauseState{}),
		QueueRevision:           ui.NewSignal(""),
		PlanSteps:               ui.NewSignalFunc[[]PlanStep](nil, slices.Equal),
		ThreadGoal:              ui.NewSignal(""),
		ActivePrompt:            ui.NewSignal[*PromptRequest](nil),
		ContextUsage:            ui.NewSignalFunc[*ContextUsage](nil, contextUsageEqual),
		UsageLimit:              ui.NewSignal(UsageLimitNotice{}),
		RecoveryBanner:          ui.NewSignalFunc(RecoveryBannerState{}, nil),
		Workers:                 ui.NewSignalFunc[[]WorkerEntry](nil, nil),
		SwarmActive:             ui.NewSignal(false),
		ActiveSubagentID:        ui.NewSignal(""),
		SelectedSidebarSubagent: ui.NewSignal(""),
		ActivityLine:            ui.NewSignal(""),
		Busy:                    ui.NewSignal(false),
		Compacting:              ui.NewSignal(false),
		CompactingStartedAt:     ui.NewSignal(time.Time{}),
		QueueFollowUps:          ui.NewSignal(true),
		EnvID:                   ui.NewSignal(""),
		Models:                  ui.NewSignalFunc[[]ModelChoice](nil, nil),
		ModelsAgent:             ui.NewSignal(""),
		ModelsEnvID:             ui.NewSignal(""),
		ModelsLoading:           ui.NewSignal(false),
		ModelsError:             ui.NewSignal(""),
		ModelPickerOpen:         ui.NewSignal(false),
		PermPickerOpen:          ui.NewSignal(false),
		WorkerRosterOpen:        ui.NewSignal(false),
		SubagentSwitcherOpen:    ui.NewSignal(false),
		Notice:                  ui.NewSignal(""),
		TrayNotices:             ui.NewSignalFunc[[]TrayNotice](nil, nil),
		TrayNoticesExpanded:     ui.NewSignal(false),
		Outline:                 ui.NewSignalFunc[[]OutlineEntry](nil, slices.Equal),
		ActiveOutlineID:         ui.NewSignal(""),
		Lightbox:                ui.NewSignal[*LightboxImage](nil),
		LightboxZoom:            ui.NewSignal[float32](1.0),
		Gallery:                 ui.NewSignalFunc[[]LightboxImage](nil, nil),
		LightboxIndex:           ui.NewSignal(-1),
		UnreadAnchorRowID:       ui.NewSignal(""),
		LandedRowID:             ui.NewSignal(""),
		CanvasOpen:              ui.NewSignal(false),
		CanvasID:                ui.NewSignal(""),
		CanvasSurfaceID:         ui.NewSignal(""),
		CanvasTitle:             ui.NewSignal(""),
		CanvasSource:            ui.NewSignal(""),
		CanvasRevision:          ui.NewSignal[int64](0),
		CanvasBoardID:           ui.NewSignal(""),
		CanvasCanUndo:           ui.NewSignal(false),
		CanvasList:              ui.NewSignalFunc[[]bothome.CanvasSummary](nil, nil),
		CanvasWidth:             ui.NewSignal[float32](DefaultCanvasWidthPX),
		ActiveSecret:            ui.NewSignal[*SecretRequest](nil),
		History:                 NewHistoryRing(DefaultMaxHistoryItems, DefaultMaxHistoryBytes),
		Picker:                  NewPickerState(),
		Find:                    NewFindState(),
		rowByID:                 make(map[string]*MessageRow),
		rowIdxByID:              make(map[string]int),
	}
}

func (s *SessionState) rowIndex(id string) (int, bool) {
	if s == nil || id == "" {
		return -1, false
	}
	s.mu.RLock()
	idx, ok := s.rowIdxByID[id]
	s.mu.RUnlock()
	return idx, ok
}

func (s *SessionState) setVisibleRowsSnapshot(rows []*MessageRow) {
	if s == nil {
		return
	}
	cp := rows
	s.visibleRowsSnap.Store(&cp)
}

func (s *SessionState) visibleRowsSnapshot() []*MessageRow {
	if s == nil {
		return nil
	}
	p := s.visibleRowsSnap.Load()
	if p == nil {
		return nil
	}
	return *p
}

// SetHistoryOutline installs the full-session outline while preserving any live user rows appended after it.
func (s *SessionState) SetHistoryOutline(entries []OutlineEntry) {
	if s == nil || s.Outline == nil || len(entries) == 0 {
		return
	}
	s.runSerialized(func() {
		seen := make(map[string]struct{}, len(entries))
		merged := make([]OutlineEntry, 0, len(entries))
		var maxSeq int64
		for _, ent := range entries {
			if ent.MessageID == "" {
				continue
			}
			if _, dup := seen[ent.MessageID]; dup {
				continue
			}
			seen[ent.MessageID] = struct{}{}
			if ent.Sequence > maxSeq {
				maxSeq = ent.Sequence
			}
			merged = append(merged, ent)
		}
		for _, r := range s.Rows.Peek() {
			if r == nil || r.Role != RoleUser || r.ID == "" {
				continue
			}
			if _, ok := seen[r.ID]; ok {
				continue
			}
			seen[r.ID] = struct{}{}
			maxSeq++
			merged = append(merged, outlineEntryFromUserRow(r, maxSeq))
		}
		if len(merged) > 0 {
			s.Outline.Set(merged)
		}
	})
}

func (s *SessionState) syncUserRowOutline(row *MessageRow) {
	if s == nil || row == nil || row.Role != RoleUser || row.ID == "" || s.Outline == nil {
		return
	}
	cur := s.Outline.Peek()
	if len(cur) == 0 {
		return
	}
	nextSeq := int64(len(cur) + 1)
	if last := cur[len(cur)-1].Sequence; last >= nextSeq {
		nextSeq = last + 1
	}
	entry := outlineEntryFromUserRow(row, nextSeq)
	for i := range cur {
		if cur[i].MessageID == row.ID {
			entry.Sequence = cur[i].Sequence
			if entry.CreatedAtUnix == 0 {
				entry.CreatedAtUnix = cur[i].CreatedAtUnix
			}
			if cur[i] == entry {
				return
			}
			next := slices.Clone(cur)
			next[i] = entry
			s.Outline.Set(next)
			return
		}
	}
	next := make([]OutlineEntry, len(cur)+1)
	copy(next, cur)
	next[len(cur)] = entry
	s.Outline.Set(next)
}

func (s *SessionState) SetCompacting(active bool) {
	s.SetCompactingWithStart(active, time.Time{})
}

func (s *SessionState) SetCompactingWithStart(active bool, startedAt time.Time) {
	if s == nil {
		return
	}
	if active {
		if s.CompactingStartedAt != nil {
			cur := s.CompactingStartedAt.Peek()
			wasActive := s.Compacting != nil && s.Compacting.Peek()
			switch {
			case !startedAt.IsZero():
				if !wasActive || cur.IsZero() || !cur.Equal(startedAt) {
					s.CompactingStartedAt.Set(startedAt)
				}
			case !wasActive || cur.IsZero():
				s.CompactingStartedAt.Set(time.Now())
			}
		}
		if s.Compacting != nil && !s.Compacting.Peek() {
			s.Compacting.Set(true)
		}
		return
	}
	if s.Compacting != nil && s.Compacting.Peek() {
		s.Compacting.Set(false)
	}
	if s.CompactingStartedAt != nil && !s.CompactingStartedAt.Peek().IsZero() {
		s.CompactingStartedAt.Set(time.Time{})
	}
}

func (s *SessionState) ClosePopovers() bool {
	if s == nil {
		return false
	}
	closed := false
	for _, sig := range []*ui.Signal[bool]{
		s.ModelPickerOpen,
		s.PermPickerOpen,
		s.WorkerRosterOpen,
	} {
		if sig != nil && sig.Peek() {
			sig.Set(false)
			closed = true
		}
	}
	return closed
}

// ReleaseColdUIState clears rebuildable UI caches for inactive chat tabs without losing content or scroll state.
func (s *SessionState) ReleaseColdUIState() {
	if s == nil {
		return
	}
	s.mdCacheMu.Lock()
	droppedOpts := make([]*markdown.Options, 0, len(s.reasoningMdOpts)+len(s.userMdOpts))
	for _, opt := range s.reasoningMdOpts {
		if opt != nil {
			droppedOpts = append(droppedOpts, opt)
		}
	}
	for _, opt := range s.userMdOpts {
		if opt != nil {
			droppedOpts = append(droppedOpts, opt)
		}
	}
	clear(s.reasoningMdOpts)
	clear(s.userMdOpts)
	s.userMdBase = weak.Pointer[markdown.Options]{}
	s.mdCacheMu.Unlock()
	for _, opt := range droppedOpts {
		unregisterChatMarkdownMeta(opt)
	}

	s.visibleRowsSnap.Store(nil)
	s.ClosePopovers()
	if s.SubagentSwitcherOpen != nil && s.SubagentSwitcherOpen.Peek() {
		s.SubagentSwitcherOpen.Set(false)
	}
	if s.Picker != nil {
		s.Picker.Close()
		if s.Picker.Items != nil && len(s.Picker.Items.Peek()) > 0 {
			s.Picker.Items.Set(nil)
		}
	}
	if (s.Lightbox != nil && s.Lightbox.Peek() != nil) || (s.Gallery != nil && len(s.Gallery.Peek()) > 0) {
		s.CloseLightbox()
	}
	if s.Find != nil {
		s.Find.invalidate()
		if s.Find.Open != nil && s.Find.Open.Peek() {
			s.Find.Open.Set(false)
		}
		if s.Find.AnchorRowID != nil && s.Find.AnchorRowID.Peek() != "" {
			s.Find.AnchorRowID.Set("")
		}
		if s.Find.Result != nil {
			res := s.Find.Result.Peek()
			if len(res.Matches) > 0 || res.Total > 0 || res.ActiveIndex != -1 {
				res.Matches, res.Total, res.ActiveIndex, res.Phase = nil, 0, -1, "complete"
				s.Find.Result.Set(res)
			}
		}
	}
	if s.Rows != nil {
		for _, r := range s.Rows.Peek() {
			if r != nil {
				r.textMu.Lock()
				r.outlineCache = rowOutlineCache{}
				r.textMu.Unlock()
			}
		}
	}
	if s.Workers != nil {
		for _, w := range s.Workers.Peek() {
			if w.Transcript != nil && w.Transcript != s {
				w.Transcript.ReleaseColdUIState()
			}
		}
	}
}

// BindContext binds c via a per-mount slot and returns a CAS cleanup callback.
func (s *SessionState) BindContext(c *ui.Context) func() {
	if s == nil {
		return func() {}
	}
	s.mdCacheMu.Lock()
	clear(s.reasoningMdOpts)
	clear(s.userMdOpts)
	s.userMdBase = weak.Pointer[markdown.Options]{}
	s.mdCacheMu.Unlock()
	s.unmountedMu.Lock()
	unbind := s.uiCtx.Bind(c)
	s.unmountedMu.Unlock()
	s.mountSeq.Add(1)
	return unbind
}

func (s *SessionState) runSerialized(fn func()) {
	if s.HasMountedContext() {
		fn()
		return
	}
	s.unmountedMu.Lock()
	defer s.unmountedMu.Unlock()
	fn()
}

func (s *SessionState) Post(fn func()) bool {
	if s == nil {
		return false
	}
	return s.uiCtx.Post(fn)
}

func (s *SessionState) HasMountedContext() bool {
	if s == nil {
		return false
	}
	return s.uiCtx.Mounted()
}

func (s *SessionState) NextAttachmentID(prefix string) string {
	if prefix == "" {
		prefix = "att"
	}
	return fmt.Sprintf("%s-%d", prefix, s.attachSeq.Add(1))
}

// PromptCardStateFor retains a stable *PromptCardState for req across resizes until req changes.
func (s *SessionState) PromptCardStateFor(req *PromptRequest) *PromptCardState {
	if s == nil || req == nil {
		return nil
	}
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	if s.promptCard != nil && s.promptCard.Request == req {
		if s.promptCard.FontScale == nil {
			s.promptCard.FontScale = s.FontScale
		}
		return s.promptCard
	}
	card := NewPromptCardState(req)
	card.FontScale = s.FontScale
	if s.pendingPromptDraft != nil && s.pendingPromptDraft.RequestID != "" && s.pendingPromptDraft.RequestID == req.ID {
		applyPromptDraftSnapshot(card, *s.pendingPromptDraft)
		s.pendingPromptDraft = nil
	}
	s.promptCard = card
	s.promptEpoch.Add(1)
	return s.promptCard
}

func (s *SessionState) PromptEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.promptEpoch.Load()
}

func (s *SessionState) BumpPromptEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.promptEpoch.Add(1)
}

func (s *SessionState) ListMountCount() uint64 {
	if s == nil {
		return 0
	}
	return s.listMountSeq.Load()
}

// HoldPlace freezes the transcript list scroll anchor before toggling a fold.
func (s *SessionState) HoldPlace() {
	if s == nil {
		return
	}
	if list := s.listRef.Load(); list != nil {
		list.HoldPlace()
	}
}

// DisclosureOpenSignal returns a persistent open signal for key across streaming updates.
func (s *SessionState) DisclosureOpenSignal(key string, initOpen bool) *ui.Signal[bool] {
	if s == nil || key == "" {
		return ui.NewSignal(initOpen)
	}
	s.disclosureMu.Lock()
	defer s.disclosureMu.Unlock()
	if s.disclosureOpen == nil {
		s.disclosureOpen = make(map[string]*ui.Signal[bool], 16)
	}
	if sig, ok := s.disclosureOpen[key]; ok {
		return sig
	}
	sig := ui.NewSignal(initOpen)
	s.disclosureOpen[key] = sig
	return sig
}

// SetDisclosureOpenManual sets key and marks user intent so SyncDisclosureAuto will not override it.
func (s *SessionState) SetDisclosureOpenManual(key string, open bool) {
	if s == nil || key == "" {
		return
	}
	s.disclosureMu.Lock()
	if s.disclosureTouched == nil {
		s.disclosureTouched = make(map[string]bool, 8)
	}
	s.disclosureTouched[key] = true
	if s.disclosureOpen == nil {
		s.disclosureOpen = make(map[string]*ui.Signal[bool], 16)
	}
	sig, ok := s.disclosureOpen[key]
	if !ok {
		sig = ui.NewSignal(open)
		s.disclosureOpen[key] = sig
		s.disclosureMu.Unlock()
		return
	}
	s.disclosureMu.Unlock()
	if sig.Peek() != open {
		sig.Set(open)
	}
}

// SyncDisclosureAuto updates key only if not manually toggled via SetDisclosureOpenManual.
func (s *SessionState) SyncDisclosureAuto(key string, open bool) {
	if s == nil || key == "" {
		return
	}
	s.disclosureMu.Lock()
	if s.disclosureTouched[key] {
		s.disclosureMu.Unlock()
		return
	}
	sig := s.disclosureOpen[key]
	s.disclosureMu.Unlock()
	if sig != nil && sig.Peek() != open {
		sig.Set(open)
	}
}

func (s *SessionState) reasoningTimerStart(key string, clockNow, createdAt time.Time) time.Time {
	if s == nil || key == "" {
		return clockNow
	}
	s.disclosureMu.Lock()
	defer s.disclosureMu.Unlock()
	if s.reasoningStart == nil {
		s.reasoningStart = make(map[string]time.Time, 8)
	}
	if start, ok := s.reasoningStart[key]; ok && !start.IsZero() {
		return start
	}
	start := clockNow
	if !createdAt.IsZero() {
		if wallElapsed := time.Since(createdAt); wallElapsed > 500*time.Millisecond && wallElapsed < 24*time.Hour {
			start = clockNow.Add(-wallElapsed)
		}
	}
	s.reasoningStart[key] = start
	return start
}

func (s *SessionState) markReasoningLive(key string, live bool) (wasLive bool) {
	if s == nil || key == "" {
		return false
	}
	s.disclosureMu.Lock()
	defer s.disclosureMu.Unlock()
	if s.reasoningLive == nil {
		s.reasoningLive = make(map[string]bool, 8)
	}
	wasLive = s.reasoningLive[key]
	if live {
		s.reasoningLive[key] = true
	} else {
		delete(s.reasoningLive, key)
	}
	return wasLive
}

func (s *SessionState) reasoningScrollState(key string) *reasoningScrollEntry {
	if s == nil || key == "" {
		return &reasoningScrollEntry{scroll: ui.NewScrollState(), autoFollow: true}
	}
	s.disclosureMu.Lock()
	defer s.disclosureMu.Unlock()
	if s.reasoningScroll == nil {
		s.reasoningScroll = make(map[string]*reasoningScrollEntry, 8)
	}
	if ent, ok := s.reasoningScroll[key]; ok && ent != nil {
		return ent
	}
	ent := &reasoningScrollEntry{
		scroll:     ui.NewScrollState(),
		autoFollow: true,
	}
	s.reasoningScroll[key] = ent
	return ent
}

func (s *SessionState) pauseReasoningAutoFollow(key string, hold bool) {
	if s == nil || key == "" {
		return
	}
	ent := s.reasoningScrollState(key)
	ent.autoFollow = false
	ent.holdAutoFollow = hold
}

func (s *SessionState) toolScrollState(key string) *ui.ScrollState {
	if s == nil || key == "" {
		return ui.NewScrollState()
	}
	s.disclosureMu.Lock()
	defer s.disclosureMu.Unlock()
	if s.toolScroll == nil {
		s.toolScroll = make(map[string]*ui.ScrollState, 16)
	}
	if sc, ok := s.toolScroll[key]; ok && sc != nil {
		return sc
	}
	sc := ui.NewScrollState()
	s.toolScroll[key] = sc
	return sc
}

// ReplaceToolOutput updates a truncated tool block's output in place across main and worker rows.
func (s *SessionState) ReplaceToolOutput(itemID, fullOutput string) bool {
	if s == nil || itemID == "" {
		return false
	}
	if replaceToolOutputInRows(s.Rows.Peek(), itemID, fullOutput) {
		return true
	}
	for _, w := range s.Workers.Peek() {
		if w.Transcript != nil && w.Transcript != s && w.Transcript.ReplaceToolOutput(itemID, fullOutput) {
			return true
		}
	}
	return false
}

func replaceToolOutputInRows(rows []*MessageRow, itemID, fullOutput string) bool {
	for _, r := range rows {
		if replaceRowToolOutput(r, itemID, fullOutput) {
			return true
		}
	}
	return false
}

func replaceRowToolOutput(r *MessageRow, itemID, fullOutput string) bool {
	if r == nil || itemID == "" {
		return false
	}
	blocks := r.Tools.Peek()
	for i := range blocks {
		if blocks[i].ID != itemID {
			continue
		}
		updated := slices.Clone(blocks)
		updated[i].Output = fullOutput
		updated[i].OutputTruncated = false
		r.SetTools(updated)
		return true
	}
	return false
}

func (s *SessionState) isDisclosureManuallyOpen(key string) bool {
	if s == nil || key == "" {
		return false
	}
	s.disclosureMu.Lock()
	touched := s.disclosureTouched[key]
	sig := s.disclosureOpen[key]
	s.disclosureMu.Unlock()
	return touched && sig != nil && sig.Peek()
}

func (s *SessionState) hasManuallyExpandedToolBlock(row *MessageRow, blocks []ToolBlock) bool {
	if s == nil || len(blocks) == 0 {
		return false
	}
	for _, blk := range blocks {
		if s.isDisclosureManuallyOpen(toolBlockDisclosureKey(row, blk)) {
			return true
		}
	}
	return false
}

func (s *SessionState) hasManuallyExpandedWorkRun(rows []*MessageRow) bool {
	if s == nil || len(rows) == 0 {
		return false
	}
	for _, r := range rows {
		if r == nil {
			continue
		}
		if r.Role == RoleReasoning && s.isDisclosureManuallyOpen(r.ID+"-reasoning") {
			return true
		}
		if s.hasManuallyExpandedToolBlock(r, r.Tools.Peek()) {
			return true
		}
	}
	return false
}

func (s *SessionState) markToolRunManual(runKey string) {
	if s == nil || runKey == "" {
		return
	}
	s.disclosureMu.Lock()
	if s.toolRunTouched == nil {
		s.toolRunTouched = make(map[string]bool, 8)
	}
	s.toolRunTouched[runKey] = true
	s.disclosureMu.Unlock()
}

func (s *SessionState) isToolRunManuallySet(runKey string) bool {
	if s == nil || runKey == "" {
		return false
	}
	s.disclosureMu.Lock()
	touched := s.toolRunTouched[runKey]
	s.disclosureMu.Unlock()
	return touched
}

func (s *SessionState) recordReasoningDurationMs(key string, ms int64) {
	if s == nil || key == "" || ms <= 0 {
		return
	}
	s.disclosureMu.Lock()
	defer s.disclosureMu.Unlock()
	if s.reasoningDurMs == nil {
		s.reasoningDurMs = make(map[string]int64, 8)
	}
	if ms > s.reasoningDurMs[key] {
		s.reasoningDurMs[key] = ms
	}
}

func (s *SessionState) reasoningDurationMs(key string) int64 {
	if s == nil || key == "" {
		return 0
	}
	s.disclosureMu.Lock()
	defer s.disclosureMu.Unlock()
	return s.reasoningDurMs[key]
}

// CodeWrapSignal returns a session-persistent line-wrap signal for a code block key.
func (s *SessionState) CodeWrapSignal(key string) *ui.Signal[bool] {
	if s == nil || key == "" {
		return ui.NewSignal(false)
	}
	s.codeWrapMu.Lock()
	defer s.codeWrapMu.Unlock()
	if s.codeWrap == nil {
		s.codeWrap = make(map[string]*ui.Signal[bool], 16)
	}
	if sig, ok := s.codeWrap[key]; ok {
		return sig
	}
	sig := ui.NewSignal(false)
	s.codeWrap[key] = sig
	return sig
}

func (s *SessionState) ScrollToEnd() {
	if s == nil {
		return
	}
	if s.FollowingEnd != nil && !s.FollowingEnd.Peek() {
		s.FollowingEnd.Set(true)
	}
	if s.Scroll != nil {
		s.Scroll.ScrollTo(0, math.MaxFloat32)
	}
	if list := s.listRef.Load(); list != nil {
		list.FollowEnd()
		list.ScrollToEnd()
	}
}

// ScrollToRowNoExpand scrolls to messageID without expanding folds, returning false if hidden.
func (s *SessionState) ScrollToRowNoExpand(messageID string) bool {
	if s == nil || messageID == "" {
		return false
	}
	rows := s.Rows.Peek()
	visibleIdx := visibleRowIndexWithRuns(rows, peekSetToMap(s.SettledTurns), peekSetToMap(s.ExpandedTurns), messageID)
	if visibleIdx < 0 {
		return false
	}
	if s.FollowingEnd != nil && s.FollowingEnd.Peek() {
		s.FollowingEnd.Set(false)
	}
	s.HoldPlace()
	scroll := func() {
		if list := s.listRef.Load(); list != nil {
			curRows := s.Rows.Peek()
			idx := visibleRowIndexWithRuns(curRows, peekSetToMap(s.SettledTurns), peekSetToMap(s.ExpandedTurns), messageID)
			if idx >= 0 {
				list.HoldPlace()
				list.ScrollTo(idx, 0, ui.Smooth)
			}
		}
	}
	if !s.Post(scroll) {
		scroll()
	}
	return true
}

// RevealRow expands any enclosing fold if hidden and scrolls smoothly to messageID.
func (s *SessionState) RevealRow(messageID string) bool {
	return s.RevealRowAnimated(messageID, true)
}

// RevealRowAnimated reveals messageID and scrolls to it (snapping immediately when animate is false).
func (s *SessionState) RevealRowAnimated(messageID string, animate bool) bool {
	if s == nil || messageID == "" {
		return false
	}
	rows := s.Rows.Peek()
	var target *MessageRow
	for _, r := range rows {
		if r != nil && r.ID == messageID {
			target = r
			break
		}
	}
	if target == nil {
		return false
	}
	settled := peekSetToMap(s.SettledTurns)
	expanded := peekSetToMap(s.ExpandedTurns)
	fold := ComputeTurnFold(rows, settled, expanded)
	if fold.FoldedRowIDs[messageID] && target.TurnID != "" && settled[target.TurnID] {
		s.ExpandedTurns.Add(target.TurnID)
		expanded[target.TurnID] = true
		fold = ComputeTurnFold(rows, settled, expanded)
	}
	if runKey, inRun := fold.WorkRuns.RunByRowID[messageID]; inRun && runKey != "" {
		s.ExpandedToolRuns.Add(runKey)
	}
	visibleIdx, visibleCount := visibleRowIndexAndCountWithRuns(rows, settled, expanded, messageID)
	if visibleIdx < 0 {
		return false
	}
	isNonEnd := visibleCount <= 0 || visibleIdx < visibleCount-1
	if isNonEnd {
		s.HoldPlace()
		if s.FollowingEnd != nil && s.FollowingEnd.Peek() {
			s.FollowingEnd.Set(false)
		}
	}
	scroll := func() {
		if list := s.listRef.Load(); list != nil {
			curRows := s.Rows.Peek()
			idx, count := visibleRowIndexAndCountWithRuns(
				curRows,
				peekSetToMap(s.SettledTurns),
				peekSetToMap(s.ExpandedTurns),
				messageID,
			)
			if idx >= 0 {
				if count <= 0 || idx < count-1 {
					list.HoldPlace()
					if s.FollowingEnd != nil && s.FollowingEnd.Peek() {
						s.FollowingEnd.Set(false)
					}
				}
				if animate {
					list.ScrollTo(idx, 0, ui.Smooth)
				} else {
					list.ScrollTo(idx, 0)
				}
			}
		}
	}
	if !s.Post(scroll) {
		scroll()
	}
	return true
}

func (s *SessionState) Row(id string) *MessageRow {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rowByID[id]
}

func (s *SessionState) HasRow(messageID string) bool {
	if s == nil || messageID == "" {
		return false
	}
	for _, r := range s.Rows.Get() {
		if r.ID == messageID {
			return true
		}
	}
	return false
}

// AppendRow appends row or updates the existing pointer in place if row.ID already exists.
func (s *SessionState) AppendRow(row *MessageRow) *MessageRow {
	if s == nil || row == nil {
		return nil
	}
	var out *MessageRow
	s.runSerialized(func() {
		s.mu.Lock()
		if strings.TrimSpace(row.ID) == "" {
			for {
				candidate := fmt.Sprintf("msg-%d", s.rowSeq.Add(1))
				if _, exists := s.rowByID[candidate]; !exists {
					row.ID = candidate
					break
				}
			}
		}
		if existing, ok := s.rowByID[row.ID]; ok {
			prevTurnSummary := existing.TurnSummary
			existing.OutlivesTurn = row.OutlivesTurn
			existing.ExplainsTurn = row.ExplainsTurn
			existing.ReportsFailure = row.ReportsFailure
			existing.EndsAnswer = row.EndsAnswer
			existing.HasReceipt = row.HasReceipt
			existing.Receipt = row.Receipt
			existing.TurnSummary = row.TurnSummary
			if row.DurationMs > 0 {
				existing.DurationMs = row.DurationMs
			}
			if !row.CreatedAt.IsZero() && existing.CreatedAt.IsZero() {
				existing.CreatedAt = row.CreatedAt
			}
			if !row.CompletedAt.IsZero() {
				existing.CompletedAt = row.CompletedAt
			}
			if len(row.Attachments) > 0 {
				existing.Attachments = slices.Clone(row.Attachments)
			}
			if row.Reply != nil {
				existing.Reply = row.Reply
			}
			if row.NoticeKind != "" {
				existing.NoticeKind = row.NoticeKind
			}
			if row.NoticeDetail != "" {
				existing.NoticeDetail = row.NoticeDetail
			}
			if row.NoticeMeta != "" {
				existing.NoticeMeta = row.NoticeMeta
			}
			if row.OnNoticeClick != nil {
				existing.OnNoticeClick = row.OnNoticeClick
			}
			if row.DeclarativeHost != nil {
				existing.DeclarativeHost = row.DeclarativeHost
			}
			if row.DeclarativeViewID != "" {
				existing.DeclarativeViewID = row.DeclarativeViewID
			}
			if row.OnExpandDeclarative != nil {
				existing.OnExpandDeclarative = row.OnExpandDeclarative
			}
			if existing.turnSummaryRev == nil {
				existing.turnSummaryRev = ui.NewSignal(uint64(0))
			}
			rowID := existing.ID
			isStreaming := row.Streaming.Peek()
			s.mu.Unlock()
			if s.EnableOpenUI && isStreaming {
				s.markPatchFenceLive(rowID, true)
			}
			existing.textMu.Lock()
			existing.Text.Set(row.Text.Peek())
			existing.textMu.Unlock()
			existing.Done.Set(row.Done.Peek())
			existing.Streaming.Set(isStreaming)
			if newTools := row.Tools.Peek(); !slices.Equal(existing.Tools.Peek(), newTools) {
				existing.Tools.Set(newTools)
			}
			existing.Metadata.Set(row.Metadata.Peek())
			if existing.OpenUISource != nil && row.OpenUISource != nil {
				existing.OpenUISource.Set(row.OpenUISource.Peek())
			}
			if len(row.Attachments) > 0 {
				existing.bumpAttachments()
			}
			if row == existing || row.TurnSummary != nil || prevTurnSummary != nil {
				existing.bumpTurnSummary()
			}
			s.syncUserRowOutline(existing)
			out = existing
			return
		}
		if row.turnSummaryRev == nil {
			row.turnSummaryRev = ui.NewSignal(uint64(0))
		}
		rowID := row.ID
		isStreaming := row.Streaming.Peek()
		s.rowByID[row.ID] = row
		s.rows = append(s.rows, row)
		if s.rowIdxByID == nil {
			s.rowIdxByID = make(map[string]int, len(s.rows))
		}
		s.rowIdxByID[row.ID] = len(s.rows) - 1
		var pendingInline map[int]openui.RuntimeSnapshot
		if s.pendingInlineOpenUI != nil {
			pendingInline = s.pendingInlineOpenUI[row.ID]
			delete(s.pendingInlineOpenUI, row.ID)
		}
		next := slices.Clone(s.rows)
		s.mu.Unlock()
		if len(pendingInline) > 0 {
			s.hydrateRowOpenUISnapshots(row, pendingInline)
		}
		if s.EnableOpenUI && isStreaming {
			s.markPatchFenceLive(rowID, true)
		}
		s.Rows.Set(next)
		s.syncUserRowOutline(row)
		out = row
	})
	return out
}

// PrependHistory prepends deduplicated older rows while preserving existing row pointers.
func (s *SessionState) PrependHistory(older []*MessageRow, hasMore bool, nextCursor string) int {
	if s == nil {
		return 0
	}
	addedCount := 0
	s.runSerialized(func() {
		s.mu.Lock()
		var added []*MessageRow
		for _, r := range older {
			if r == nil || r.ID == "" {
				continue
			}
			if _, exists := s.rowByID[r.ID]; exists {
				continue
			}
			if r.turnSummaryRev == nil {
				r.turnSummaryRev = ui.NewSignal(uint64(0))
			}
			s.rowByID[r.ID] = r
			added = append(added, r)
		}
		addedCount = len(added)
		var next []*MessageRow
		var pendingByRow map[*MessageRow]map[int]openui.RuntimeSnapshot
		if addedCount > 0 {
			if len(s.pendingInlineOpenUI) > 0 {
				for _, r := range added {
					if snapMap, ok := s.pendingInlineOpenUI[r.ID]; ok {
						if pendingByRow == nil {
							pendingByRow = make(map[*MessageRow]map[int]openui.RuntimeSnapshot)
						}
						pendingByRow[r] = snapMap
						delete(s.pendingInlineOpenUI, r.ID)
					}
				}
			}
			merged := make([]*MessageRow, 0, addedCount+len(s.rows))
			merged = append(merged, added...)
			merged = append(merged, s.rows...)
			s.rows = merged
			s.rowIdxByID = make(map[string]int, len(s.rows))
			for i, r := range s.rows {
				if r != nil {
					s.rowIdxByID[r.ID] = i
				}
			}
			next = slices.Clone(s.rows)
		}
		s.mu.Unlock()
		for r, snapMap := range pendingByRow {
			s.hydrateRowOpenUISnapshots(r, snapMap)
		}

		if addedCount > 0 {
			s.Rows.Set(next)
			if s.prependSeq != nil {
				s.prependSeq.Set(s.prependSeq.Peek() + 1)
			}
		}
		s.HasOlderHistory.Set(hasMore)
		s.OlderCursor.Set(nextCursor)
		s.LoadingOlder.Set(false)
		if addedCount > 0 {
			s.consumePendingRestoreScroll()
			s.consumePendingFindReveal()
		}
	})
	return addedCount
}

func (s *SessionState) consumePendingRestoreScroll() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.hasPendingRestoreScroll {
		s.mu.Unlock()
		return
	}
	anchor := s.pendingRestoreAnchorID
	scrollY := s.pendingRestoreScrollY
	hasAnchor := anchor != "" && s.rowByID[anchor] != nil
	hasRows := len(s.rows) > 0
	if !hasRows {
		s.mu.Unlock()
		return
	}
	s.hasPendingRestoreScroll = false
	s.pendingRestoreAnchorID = ""
	s.pendingRestoreScrollY = 0
	s.mu.Unlock()

	if hasAnchor && s.ScrollToRowNoExpand(anchor) {
		return
	}
	if s.Scroll != nil && scrollY > 0 {
		s.Scroll.ScrollTo(0, scrollY)
	}
}

// RemoveRowsAfter rewinds rows after messageID (inclusive if includeTarget) and prunes find/outline state.
func (s *SessionState) RemoveRowsAfter(messageID string, includeTarget bool) {
	if s == nil {
		return
	}
	s.runSerialized(func() {
		s.mu.Lock()
		cut := len(s.rows)
		for i, r := range s.rows {
			if r.ID == messageID {
				if includeTarget {
					cut = i
				} else {
					cut = i + 1
				}
				break
			}
		}
		if cut >= len(s.rows) {
			s.mu.Unlock()
			return
		}
		removedRows := slices.Clone(s.rows[cut:])
		removedIDs := make(map[string]bool, len(removedRows))
		for _, removed := range removedRows {
			delete(s.rowByID, removed.ID)
			delete(s.rowIdxByID, removed.ID)
			removedIDs[removed.ID] = true
		}
		s.rows = slices.Clone(s.rows[:cut])
		kept := slices.Clone(s.rows)
		s.mu.Unlock()
		for _, removed := range removedRows {
			removed.cancelOpenUIRuntimes()
		}
		s.Rows.Set(kept)
		s.promptEpoch.Add(1)
		s.pruneFindAndOutline(removedIDs, false)
	})
}

func (s *SessionState) Clear() {
	if s == nil {
		return
	}
	s.runSerialized(func() {
		s.mu.Lock()
		removedRows := s.rows
		removedIDs := make(map[string]bool, len(removedRows))
		for _, r := range removedRows {
			removedIDs[r.ID] = true
		}
		s.rows = nil
		clear(s.rowByID)
		clear(s.rowIdxByID)
		s.mu.Unlock()
		for _, r := range removedRows {
			r.cancelOpenUIRuntimes()
		}
		s.Rows.Set(nil)
		if s.WorkerRosterOpen != nil && s.WorkerRosterOpen.Peek() {
			s.WorkerRosterOpen.Set(false)
		}
		if s.Workers != nil && len(s.Workers.Peek()) > 0 {
			s.Workers.Set(nil)
		}
		if s.SwarmActive != nil && s.SwarmActive.Peek() {
			s.SwarmActive.Set(false)
		}
		s.ClearTrayNotices()
		s.promptMu.Lock()
		clear(s.questionAnswers)
		s.promptMu.Unlock()
		s.promptEpoch.Add(1)
		s.pruneFindAndOutline(removedIDs, true)
	})
}

func normalizeTrayNoticeLevel(level, text string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "error":
		return "error"
	case "warning", "warn":
		return "warning"
	case "info":
		return "info"
	}
	low := strings.ToLower(strings.TrimSpace(text))
	if strings.HasPrefix(low, "error:") {
		return "error"
	}
	if strings.HasPrefix(low, "warning:") {
		return "warning"
	}
	return "info"
}

func (s *SessionState) PushTrayNotice(level, text string) {
	if s == nil || s.TrayNotices == nil {
		return
	}
	clean := strings.TrimSpace(text)
	if clean == "" {
		return
	}
	lvl := normalizeTrayNoticeLevel(level, clean)
	cur := s.TrayNotices.Peek()
	next := make([]TrayNotice, 0, min(len(cur)+1, maxTrayNotices))
	merged := false
	for _, n := range cur {
		if n.Text == clean {
			n.Count++
			if lvl == "error" || (lvl == "warning" && n.Level == "info") {
				n.Level = lvl
			}
			next = append([]TrayNotice{n}, next...)
			merged = true
			continue
		}
		next = append(next, n)
	}
	if !merged {
		next = append([]TrayNotice{{Level: lvl, Text: clean, Count: 1}}, next...)
	}
	if len(next) > maxTrayNotices {
		next = next[:maxTrayNotices]
	}
	s.TrayNotices.Set(next)
}

func (s *SessionState) RememberQuestionQA(toolID string, qa QuestionPromptQA) {
	if s == nil {
		return
	}
	id := strings.TrimSpace(toolID)
	if id == "" || (qa.Count <= 0 && strings.TrimSpace(qa.Summary) == "" && strings.TrimSpace(qa.Output) == "") {
		return
	}
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	if s.questionAnswers == nil {
		s.questionAnswers = make(map[string]QuestionPromptQA)
	}
	prev, ok := s.questionAnswers[id]
	if ok && prev.Resolved && !qa.Resolved {
		return
	}
	if qa.Count <= 0 {
		qa.Count = prev.Count
	}
	if strings.TrimSpace(qa.Summary) == "" {
		qa.Summary = prev.Summary
	}
	if strings.TrimSpace(qa.Output) == "" {
		qa.Output = prev.Output
	}
	s.questionAnswers[id] = qa
}

func (s *SessionState) LookupQuestionQA(toolID string) (QuestionPromptQA, bool) {
	if s == nil {
		return QuestionPromptQA{}, false
	}
	id := strings.TrimSpace(toolID)
	if id == "" {
		return QuestionPromptQA{}, false
	}
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	qa, ok := s.questionAnswers[id]
	return qa, ok
}

func (s *SessionState) ClearTrayNotices() {
	if s == nil {
		return
	}
	if s.TrayNotices != nil {
		s.TrayNotices.Set(nil)
	}
	if s.TrayNoticesExpanded != nil {
		s.TrayNoticesExpanded.Set(false)
	}
}

func disclosureKeyRowID(key string) string {
	for _, sep := range []string{":tool:", ":diff:", ":diff-rollup", ":diff-all", ":full"} {
		if rowID, _, ok := strings.Cut(key, sep); ok {
			return rowID
		}
	}
	if rowID, ok := strings.CutSuffix(key, "-reasoning"); ok {
		return rowID
	}
	return key
}

func toolRunKeyRowID(key string) string {
	if rowID, ok := strings.CutPrefix(key, "workrun:"); ok {
		return rowID
	}
	if rowID, _, ok := strings.Cut(key, ":run:"); ok {
		return rowID
	}
	return key
}

func (s *SessionState) pruneDisclosures(removedIDs map[string]bool, clearAll bool) {
	s.disclosureMu.Lock()
	if clearAll {
		clear(s.disclosureOpen)
		clear(s.disclosureTouched)
		clear(s.toolRunTouched)
		clear(s.toolScroll)
		clear(s.reasoningStart)
		clear(s.reasoningDurMs)
		clear(s.reasoningLive)
		clear(s.reasoningScroll)
	} else {
		for k := range s.disclosureOpen {
			if removedIDs[k] || removedIDs[disclosureKeyRowID(k)] {
				delete(s.disclosureOpen, k)
			}
		}
		for k := range s.disclosureTouched {
			if removedIDs[k] || removedIDs[disclosureKeyRowID(k)] {
				delete(s.disclosureTouched, k)
			}
		}
		for k := range s.toolRunTouched {
			if removedIDs[k] || removedIDs[toolRunKeyRowID(k)] {
				delete(s.toolRunTouched, k)
			}
		}
		for k := range s.toolScroll {
			if removedIDs[k] || removedIDs[disclosureKeyRowID(k)] {
				delete(s.toolScroll, k)
			}
		}
		for k := range s.reasoningStart {
			if removedIDs[k] || removedIDs[disclosureKeyRowID(k)] {
				delete(s.reasoningStart, k)
			}
		}
		for k := range s.reasoningDurMs {
			if removedIDs[k] || removedIDs[disclosureKeyRowID(k)] {
				delete(s.reasoningDurMs, k)
			}
		}
		for k := range s.reasoningLive {
			if removedIDs[k] || removedIDs[disclosureKeyRowID(k)] {
				delete(s.reasoningLive, k)
			}
		}
		for k := range s.reasoningScroll {
			if removedIDs[k] || removedIDs[disclosureKeyRowID(k)] {
				delete(s.reasoningScroll, k)
			}
		}
	}
	s.disclosureMu.Unlock()
	s.codeWrapMu.Lock()
	if clearAll {
		clear(s.codeWrap)
	} else {
		for k := range s.codeWrap {
			if rowID, _, ok := strings.Cut(k, ":code:"); ok && removedIDs[rowID] {
				delete(s.codeWrap, k)
			}
		}
	}
	s.codeWrapMu.Unlock()
	s.patchFenceMu.Lock()
	if clearAll {
		clear(s.patchFenceApplied)
		clear(s.patchFenceLive)
	} else {
		for k := range s.patchFenceApplied {
			if rowID, _, ok := strings.Cut(k, ":patch:"); ok && removedIDs[rowID] {
				delete(s.patchFenceApplied, k)
			}
		}
		for rowID := range s.patchFenceLive {
			if removedIDs[rowID] {
				delete(s.patchFenceLive, rowID)
			}
		}
	}
	s.patchFenceMu.Unlock()
}

func (s *SessionState) pruneFindAndOutline(removedIDs map[string]bool, clearAll bool) {
	s.pruneDisclosures(removedIDs, clearAll)
	if s.Find != nil {
		s.Find.invalidate()
		pruneFindResult(s.Find, removedIDs, clearAll)
	}
	if s.Outline != nil {
		if clearAll {
			if len(s.Outline.Peek()) > 0 {
				s.Outline.Set(nil)
			}
		} else if outline := s.Outline.Peek(); len(outline) > 0 {
			kept := slices.DeleteFunc(slices.Clone(outline), func(ent OutlineEntry) bool {
				return removedIDs[ent.MessageID]
			})
			if len(kept) != len(outline) {
				s.Outline.Set(kept)
			}
		}
	}
	if s.ActiveOutlineID != nil {
		if activeOut := s.ActiveOutlineID.Peek(); activeOut != "" && (clearAll || removedIDs[activeOut]) {
			s.ActiveOutlineID.Set("")
		}
	}
	if s.UnreadAnchorRowID != nil {
		if id := s.UnreadAnchorRowID.Peek(); id != "" && (clearAll || removedIDs[id]) {
			s.UnreadAnchorRowID.Set("")
		}
	}
	if s.LandedRowID != nil {
		if id := s.LandedRowID.Peek(); id != "" && (clearAll || removedIDs[id]) {
			s.LandedRowID.Set("")
		}
	}
}

func pruneFindResult(find *FindState, removedIDs map[string]bool, clearAll bool) {
	res := find.Result.Peek()
	if clearAll {
		if len(res.Matches) > 0 || res.Total > 0 || res.ActiveIndex != -1 {
			res.Matches = nil
			res.Total = 0
			res.ActiveIndex = -1
			res.Phase = "complete"
			find.Result.Set(res)
		}
		return
	}
	if len(res.Matches) == 0 {
		return
	}
	oldActiveID, oldActiveOcc := "", -1
	if res.ActiveIndex >= 0 && res.ActiveIndex < len(res.Matches) {
		oldActiveID = res.Matches[res.ActiveIndex].MessageID
		oldActiveOcc = res.Matches[res.ActiveIndex].Occurrence
	}
	kept := make([]FindMatch, 0, len(res.Matches))
	newActive := -1
	for _, m := range res.Matches {
		if removedIDs[m.MessageID] {
			continue
		}
		m.GlobalIndex = len(kept)
		if newActive < 0 && m.MessageID == oldActiveID && m.Occurrence == oldActiveOcc {
			newActive = len(kept)
		}
		kept = append(kept, m)
	}
	if len(kept) == len(res.Matches) {
		return
	}
	if len(kept) == 0 {
		newActive = -1
	} else if newActive < 0 {
		newActive = max(0, min(res.ActiveIndex, len(kept)-1))
	}
	res.Matches = kept
	res.Total = len(kept)
	res.ActiveIndex = newActive
	find.Result.Set(res)
}

func (s *SessionState) SetReplyTarget(target *ReplyTarget) {
	if s == nil {
		return
	}
	s.ReplyTarget.Set(target)
}

func (s *SessionState) ClearReplyTarget() {
	if s == nil {
		return
	}
	s.ReplyTarget.Set(nil)
}

func (s *SessionState) SetSelectionQuote(q *SelectionQuote) {
	if s == nil {
		return
	}
	s.SelectionQuote.Set(q)
}

func (s *SessionState) ClearSelectionQuote() {
	if s == nil {
		return
	}
	s.SelectionQuote.Set(nil)
}

func (s *SessionState) AddAttachment(att Attachment) {
	if s == nil {
		return
	}
	s.runSerialized(func() {
		cur := s.Attachments.Peek()
		next := make([]Attachment, len(cur)+1)
		copy(next, cur)
		next[len(cur)] = att
		s.Attachments.Set(next)
	})
}

// RemoveAttachment deletes id and closes the lightbox if it is previewing that attachment.
func (s *SessionState) RemoveAttachment(id string) {
	if s == nil {
		return
	}
	var removed []Attachment
	s.runSerialized(func() {
		cur := s.Attachments.Peek()
		next := make([]Attachment, 0, len(cur))
		for _, a := range cur {
			if a.ID == id {
				removed = append(removed, a)
				continue
			}
			next = append(next, a)
		}
		s.Attachments.Set(next)
		if lb := s.Lightbox.Peek(); lb != nil && lb.AttachmentID != "" && lb.AttachmentID == id {
			s.CloseLightbox()
		}
	})
	if cb := s.OnRemoveAttachment; cb != nil {
		for _, att := range removed {
			cb(att)
		}
	}
}

func (s *SessionState) MarkPatchFenceLive(rowID string) {
	if s == nil || !s.EnableOpenUI || rowID == "" {
		return
	}
	s.markPatchFenceLive(rowID, true)
}

func contextUsageEqual(a, b *ContextUsage) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.UsedTokens == b.UsedTokens &&
		a.WindowTokens == b.WindowTokens &&
		a.InstructionsTokens == b.InstructionsTokens &&
		a.ConversationTokens == b.ConversationTokens &&
		a.InputTokens == b.InputTokens &&
		a.CacheReadTokens == b.CacheReadTokens &&
		a.CacheWriteTokens == b.CacheWriteTokens &&
		a.OutputTokens == b.OutputTokens &&
		a.CacheHitPct == b.CacheHitPct &&
		a.HasCacheHitPct == b.HasCacheHitPct &&
		a.OutputTokensPerSec == b.OutputTokensPerSec &&
		a.OutputSpeedKind == b.OutputSpeedKind &&
		a.Percentage == b.Percentage &&
		a.AutoCompactThreshold == b.AutoCompactThreshold &&
		a.Critical == b.Critical &&
		a.ContextReset == b.ContextReset &&
		slices.Equal(a.Categories, b.Categories)
}

func (s *SessionState) ClearAttachments() {
	if s == nil {
		return
	}
	s.runSerialized(func() {
		s.Attachments.Set(nil)
		if lb := s.Lightbox.Peek(); lb != nil && lb.AttachmentID != "" {
			s.CloseLightbox()
		}
	})
}

func (s *SessionState) OpenSubagent(workerID string) {
	if s == nil {
		return
	}
	if s.SubagentSwitcherOpen != nil && s.SubagentSwitcherOpen.Peek() {
		s.SubagentSwitcherOpen.Set(false)
	}
	if w, ok := findWorkerByID(s.Workers.Peek(), workerID); ok && w.Transcript != nil {
		w.Transcript.ScrollToEnd()
	}
	s.ActiveSubagentID.Set(workerID)
}

func (s *SessionState) CloseSubagent() {
	if s == nil {
		return
	}
	if s.SubagentSwitcherOpen != nil && s.SubagentSwitcherOpen.Peek() {
		s.SubagentSwitcherOpen.Set(false)
	}
	s.ActiveSubagentID.Set("")
}

func (s *SessionState) OpenLightbox(img *LightboxImage) {
	if s == nil || img == nil {
		return
	}
	s.LightboxZoom.Set(1.0)
	if s.Gallery != nil {
		s.Gallery.Set([]LightboxImage{*img})
	}
	if s.LightboxIndex != nil {
		s.LightboxIndex.Set(0)
	}
	s.Lightbox.Set(img)
}

func (s *SessionState) OpenLightboxGallery(images []LightboxImage, index int) {
	if s == nil || len(images) == 0 {
		return
	}
	if index < 0 {
		index = 0
	}
	if index >= len(images) {
		index = len(images) - 1
	}
	cloned := slices.Clone(images)
	if s.Gallery != nil {
		s.Gallery.Set(cloned)
	}
	if s.LightboxIndex != nil {
		s.LightboxIndex.Set(index)
	}
	s.LightboxZoom.Set(1.0)
	chosen := cloned[index]
	s.Lightbox.Set(&chosen)
}

func (s *SessionState) StepLightboxGallery(delta int) bool {
	if s == nil || s.Gallery == nil || s.LightboxIndex == nil {
		return false
	}
	items := s.Gallery.Peek()
	if len(items) == 0 {
		return false
	}
	next := s.LightboxIndex.Peek() + delta
	if next < 0 || next >= len(items) {
		return false
	}
	s.LightboxIndex.Set(next)
	s.LightboxZoom.Set(1.0)
	chosen := items[next]
	s.Lightbox.Set(&chosen)
	return true
}

func (s *SessionState) CloseLightbox() {
	if s == nil {
		return
	}
	resetSessionLightboxGallery(s)
	if s.Gallery != nil {
		s.Gallery.Set(nil)
	}
	if s.LightboxIndex != nil {
		s.LightboxIndex.Set(-1)
	}
	s.Lightbox.Set(nil)
}

func (s *SessionState) ResetFontScale() int {
	if s == nil || s.FontScale == nil {
		return DefaultFontScale
	}
	s.FontScale.Set(DefaultFontScale)
	return DefaultFontScale
}

func (s *SessionState) StepFontScale(delta int) int {
	if s == nil || s.FontScale == nil {
		return ClampFontScale(DefaultFontScale + delta)
	}
	next := ClampFontScale(s.FontScale.Peek() + delta)
	s.FontScale.Set(next)
	return next
}

func (s *SessionState) ZoomLightbox(delta float32) {
	if s == nil {
		return
	}
	s.LightboxZoom.Set(ClampLightboxZoom(s.LightboxZoom.Peek() + delta))
}

func (s *SessionState) ResetLightboxZoom() {
	if s == nil {
		return
	}
	s.LightboxZoom.Set(1.0)
}

// ToggleFind toggles the inline find bar and cancels any in-flight history search when closing.
func (s *SessionState) ToggleFind(open bool) {
	if s == nil || s.Find == nil {
		return
	}
	if !open {
		s.Find.invalidate()
	} else if s.Find.FocusRev != nil {
		s.Find.FocusRev.Set(s.Find.FocusRev.Peek() + 1)
	}
	s.Find.Open.Set(open)
}

func (s *SessionState) CloseFind() {
	s.ToggleFind(false)
}

// OpenCanvas opens the OpenUI Canvas panel, preserving runtime state when surfaceID matches.
func (s *SessionState) OpenCanvas(surfaceID, title, src string) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(surfaceID)
	if sid == "" {
		sid = "default"
	}
	var oldRT *openui.Runtime
	switched := false
	s.canvasMu.Lock()
	if s.canvasRTID != sid {
		oldRT = s.canvasRT
		s.canvasRT = nil
		s.canvasRTID = sid
		s.canvasState = nil
		switched = true
	}
	s.canvasMu.Unlock()
	if oldRT != nil {
		oldRT.CancelInFlight()
	}
	if switched {
		if s.CanvasID != nil && s.CanvasID.Peek() != sid {
			s.CanvasID.Set("")
		}
		if s.CanvasID == nil || s.CanvasID.Peek() == "" {
			if s.CanvasRevision != nil {
				s.CanvasRevision.Set(0)
			}
			if s.CanvasBoardID != nil {
				s.CanvasBoardID.Set("")
			}
			if s.CanvasCanUndo != nil {
				s.CanvasCanUndo.Set(false)
			}
		}
	}
	if s.CanvasSurfaceID != nil {
		s.CanvasSurfaceID.Set(sid)
	}
	if s.CanvasTitle != nil {
		s.CanvasTitle.Set(strings.TrimSpace(title))
	}
	if s.CanvasSource != nil {
		s.CanvasSource.Set(src)
	}
	if s.CanvasOpen != nil {
		s.CanvasOpen.Set(true)
	}
}

// SyncCanvas updates persisted Canvas metadata and source while preserving runtime state for matching IDs.
func (s *SessionState) SyncCanvas(rec bothome.CanvasRecord, open bool) {
	if s == nil {
		return
	}
	id := strings.TrimSpace(rec.ID)
	sid := id
	if sid == "" {
		sid = "default"
	}
	normState := normalizeCanvasStateMap(rec.State)
	var oldRT *openui.Runtime
	s.canvasMu.Lock()
	if s.canvasRTID != sid {
		oldRT = s.canvasRT
		s.canvasRT = nil
		s.canvasRTID = sid
	}
	s.canvasState = normState
	s.canvasMu.Unlock()
	if oldRT != nil {
		oldRT.CancelInFlight()
	}
	if len(normState) > 0 {
		s.hydrateCanvasState(s.canvasRuntime(sid))
	}
	if s.CanvasID != nil {
		s.CanvasID.Set(id)
	}
	if s.CanvasSurfaceID != nil {
		s.CanvasSurfaceID.Set(sid)
	}
	if s.CanvasTitle != nil {
		s.CanvasTitle.Set(strings.TrimSpace(rec.Title))
	}
	if s.CanvasSource != nil {
		s.CanvasSource.Set(rec.OpenUISource)
	}
	if s.CanvasRevision != nil {
		s.CanvasRevision.Set(rec.Revision)
	}
	if s.CanvasBoardID != nil {
		s.CanvasBoardID.Set(strings.TrimSpace(rec.BoardID))
	}
	if s.CanvasCanUndo != nil {
		s.CanvasCanUndo.Set(len(rec.History) > 0)
	}
	if open && s.CanvasOpen != nil {
		s.CanvasOpen.Set(true)
	}
}

// SetCanvasList updates the available persisted canvases for the Canvas header switcher.
func (s *SessionState) SetCanvasList(list []bothome.CanvasSummary) {
	if s == nil || s.CanvasList == nil {
		return
	}
	s.CanvasList.Set(slices.Clone(list))
}

// UpdateCanvas refreshes the Canvas source in place when surfaceID is empty or matches active.
func (s *SessionState) UpdateCanvas(surfaceID, src string) bool {
	if s == nil || s.CanvasSource == nil {
		return false
	}
	sid := strings.TrimSpace(surfaceID)
	cur := ""
	if s.CanvasSurfaceID != nil {
		cur = s.CanvasSurfaceID.Peek()
	}
	if sid != "" && cur != "" && cur != sid {
		return false
	}
	if sid != "" && cur == "" && s.CanvasSurfaceID != nil {
		s.CanvasSurfaceID.Set(sid)
	}
	s.CanvasSource.Set(src)
	return true
}

// CloseCanvas hides the OpenUI Canvas panel while retaining its last surface source.
func (s *SessionState) CloseCanvas() {
	if s == nil || s.CanvasOpen == nil {
		return
	}
	s.CanvasOpen.Set(false)
}

func (s *SessionState) activeOpenUIToolHandler() openui.ToolHandlerCtx {
	if s == nil || !s.EnableOpenUI {
		return nil
	}
	return s.OpenUIToolHandler
}

func (s *SessionState) canvasRuntime(canvasOrSurfaceID string) *openui.Runtime {
	if s == nil {
		return openui.NewRuntime(nil)
	}
	key := strings.TrimSpace(canvasOrSurfaceID)
	handler := s.activeOpenUIToolHandler()
	var oldRT *openui.Runtime
	s.canvasMu.Lock()
	if s.canvasRT == nil || (key != "" && s.canvasRTID != key) {
		oldRT = s.canvasRT
		s.canvasRT = openui.NewRuntimeCtx(handler)
		s.canvasRTID = key
	} else {
		s.canvasRT.SetToolHandlerCtx(handler)
	}
	rt := s.canvasRT
	s.canvasMu.Unlock()
	if oldRT != nil {
		oldRT.CancelInFlight()
	}
	return rt
}

func normalizeCanvasStateMap(state map[string]any) map[string]any {
	if len(state) == 0 {
		return nil
	}
	out := make(map[string]any, len(state))
	for k, v := range state {
		clean := strings.TrimSpace(k)
		if clean == "" {
			continue
		}
		if !strings.HasPrefix(clean, "$") {
			clean = "$" + clean
		}
		out[clean] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *SessionState) canvasContextJSON() string {
	if s == nil {
		return ""
	}
	s.canvasMu.Lock()
	st := maps.Clone(s.canvasState)
	s.canvasMu.Unlock()
	if len(st) == 0 {
		return ""
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return ""
	}
	return string(raw)
}

func (s *SessionState) hydrateCanvasState(rt *openui.Runtime) {
	if s == nil || rt == nil {
		return
	}
	s.canvasMu.Lock()
	st := maps.Clone(s.canvasState)
	s.canvasMu.Unlock()
	if len(st) == 0 {
		return
	}
	for _, k := range slices.Sorted(maps.Keys(st)) {
		val := st[k]
		if !reflect.DeepEqual(rt.GetState(k), val) {
			rt.Signal(k).OwnedWrite().Set(val)
		}
	}
}

func (s *SessionState) hydrateRowOpenUISnapshots(row *MessageRow, snaps map[int]openui.RuntimeSnapshot) {
	if s == nil || row == nil || len(snaps) == 0 {
		return
	}
	handler := s.activeOpenUIToolHandler()
	for slot, rtSnap := range snaps {
		row.openuiRuntime(slot, handler).ImportRuntimeSnapshot(rtSnap)
	}
}

// Snapshot returns a chronological copy of recorded prompt history entries.
func (h *HistoryRing) Snapshot() []string {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.entries) == 0 {
		return nil
	}
	return slices.Clone(h.entries)
}

// Restore replaces recorded prompt history entries while respecting ring capacity limits.
func (h *HistoryRing) Restore(entries []string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.entries = nil
	h.totalBytes = 0
	h.cursor = -1
	h.savedDraft = ""
	h.mu.Unlock()
	for _, entry := range entries {
		h.Push(entry)
	}
}

// PromptDraftSnapshot holds JSON-serializable wizard and decline-feedback input for an active prompt card.
type PromptDraftSnapshot struct {
	RequestID       string              `json:"request_id,omitempty"`
	StepIndex       int                 `json:"step_index,omitempty"`
	FocusedOption   int                 `json:"focused_option,omitempty"`
	Collapsed       bool                `json:"collapsed,omitempty"`
	Selected        map[string][]string `json:"selected,omitempty"`
	CustomAnswers   map[string]string   `json:"custom_answers,omitempty"`
	DeclineFeedback string              `json:"decline_feedback,omitempty"`
}

// AttachmentSnapshot holds JSON-serializable attachment metadata and optional inline PNG bytes.
type AttachmentSnapshot struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Path      string `json:"path,omitempty"`
	MimeType  string `json:"mime_type,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	RawPNG    []byte `json:"raw_png,omitempty"`
}

// SessionHandoffSnapshot captures transient per-session UI state for hot swap without secrets.
type SessionHandoffSnapshot struct {
	DraftText               string                                    `json:"draft_text,omitempty"`
	Attachments             []AttachmentSnapshot                      `json:"attachments,omitempty"`
	ReplyTarget             *ReplyTarget                              `json:"reply_target,omitempty"`
	SelectionQuote          *SelectionQuote                           `json:"selection_quote,omitempty"`
	PromptDraft             *PromptDraftSnapshot                      `json:"prompt_draft,omitempty"`
	History                 []string                                  `json:"history,omitempty"`
	FollowingEnd            bool                                      `json:"following_end"`
	ScrollY                 float32                                   `json:"scroll_y,omitempty"`
	AnchorRowID             string                                    `json:"anchor_row_id,omitempty"`
	UnreadAnchorRowID       string                                    `json:"unread_anchor_row_id,omitempty"`
	ExpandedTurns           []string                                  `json:"expanded_turns,omitempty"`
	ExpandedToolRuns        []string                                  `json:"expanded_tool_runs,omitempty"`
	FullExpandedToolRuns    []string                                  `json:"full_expanded_tool_runs,omitempty"`
	ManualDisclosures       map[string]bool                           `json:"manual_disclosures,omitempty"`
	ManualToolRuns          []string                                  `json:"manual_tool_runs,omitempty"`
	CodeWrap                map[string]bool                           `json:"code_wrap,omitempty"`
	ActiveSubagentID        string                                    `json:"active_subagent_id,omitempty"`
	SelectedSidebarSubagent string                                    `json:"selected_sidebar_subagent,omitempty"`
	FindOpen                bool                                      `json:"find_open,omitempty"`
	FindQuery               string                                    `json:"find_query,omitempty"`
	AgentID                 string                                    `json:"agent_id,omitempty"`
	AgentLabel              string                                    `json:"agent_label,omitempty"`
	ModelID                 string                                    `json:"model_id,omitempty"`
	ModelLabel              string                                    `json:"model_label,omitempty"`
	Effort                  string                                    `json:"effort,omitempty"`
	FastMode                bool                                      `json:"fast_mode,omitempty"`
	PermissionMode          PermissionMode                            `json:"permission_mode,omitempty"`
	PlanMode                bool                                      `json:"plan_mode,omitempty"`
	ContentWidth            ContentWidth                              `json:"content_width,omitempty"`
	ExpandHeight            ExpandHeight                              `json:"expand_height,omitempty"`
	ExpandHeights           *ExpandHeights                            `json:"expand_heights,omitempty"`
	FontScale               int                                       `json:"font_scale,omitempty"`
	QueueFollowUps          bool                                      `json:"queue_follow_ups"`
	Compacting              bool                                      `json:"compacting,omitempty"`
	CompactingStartedAt     string                                    `json:"compacting_started_at,omitempty"`
	CanvasOpen              bool                                      `json:"canvas_open,omitempty"`
	CanvasID                string                                    `json:"canvas_id,omitempty"`
	CanvasSurfaceID         string                                    `json:"canvas_surface_id,omitempty"`
	CanvasTitle             string                                    `json:"canvas_title,omitempty"`
	CanvasSource            string                                    `json:"canvas_source,omitempty"`
	CanvasRevision          int64                                     `json:"canvas_revision,omitempty"`
	CanvasBoardID           string                                    `json:"canvas_board_id,omitempty"`
	CanvasCanUndo           bool                                      `json:"canvas_can_undo,omitempty"`
	CanvasWidth             float32                                   `json:"canvas_width,omitempty"`
	CanvasState             map[string]any                            `json:"canvas_state,omitempty"`
	CanvasRuntime           *openui.RuntimeSnapshot                   `json:"canvas_runtime,omitempty"`
	InlineOpenUI            map[string]map[int]openui.RuntimeSnapshot `json:"inline_openui,omitempty"`
}

// ExportSessionSnapshot captures transient composer, scroll, folding, Canvas, and OpenUI state (excluding ActiveSecret).
func (s *SessionState) ExportSessionSnapshot() SessionHandoffSnapshot {
	if s == nil {
		return SessionHandoffSnapshot{}
	}
	snap := SessionHandoffSnapshot{
		FollowingEnd:   true,
		QueueFollowUps: true,
	}
	if s.Draft != nil {
		snap.DraftText = s.Draft.String()
	}
	if s.Attachments != nil {
		if atts := s.Attachments.Peek(); len(atts) > 0 {
			snap.Attachments = make([]AttachmentSnapshot, len(atts))
			for i, a := range atts {
				var rawPNG []byte
				if !attachmentFileExists(a.Path) {
					rawPNG = slices.Clone(a.RawPNG)
				}
				snap.Attachments[i] = AttachmentSnapshot{
					ID:        a.ID,
					Name:      a.Name,
					Path:      a.Path,
					MimeType:  a.MimeType,
					SizeBytes: a.SizeBytes,
					RawPNG:    rawPNG,
				}
			}
		}
	}
	if s.ReplyTarget != nil {
		if rt := s.ReplyTarget.Peek(); rt != nil {
			cp := *rt
			snap.ReplyTarget = &cp
		}
	}
	if s.SelectionQuote != nil {
		if sq := s.SelectionQuote.Peek(); sq != nil {
			cp := *sq
			snap.SelectionQuote = &cp
		}
	}
	s.promptMu.Lock()
	if s.promptCard != nil && s.promptCard.Request != nil {
		draft := exportPromptDraftSnapshot(s.promptCard)
		snap.PromptDraft = &draft
	} else if s.pendingPromptDraft != nil {
		cp := clonePromptDraftSnapshot(*s.pendingPromptDraft)
		snap.PromptDraft = &cp
	}
	s.promptMu.Unlock()
	if s.History != nil {
		snap.History = s.History.Snapshot()
	}
	if s.FollowingEnd != nil {
		snap.FollowingEnd = s.FollowingEnd.Peek()
	}
	if s.Scroll != nil {
		snap.ScrollY = ui.Untrack(func() float32 { return s.Scroll.Y() })
	}
	if s.ActiveOutlineID != nil && s.ActiveOutlineID.Peek() != "" {
		snap.AnchorRowID = s.ActiveOutlineID.Peek()
	} else if s.LandedRowID != nil && s.LandedRowID.Peek() != "" {
		snap.AnchorRowID = s.LandedRowID.Peek()
	}
	s.mu.RLock()
	if s.hasPendingRestoreScroll {
		if snap.ScrollY == 0 && s.pendingRestoreScrollY > 0 {
			snap.ScrollY = s.pendingRestoreScrollY
		}
		if snap.AnchorRowID == "" && s.pendingRestoreAnchorID != "" {
			snap.AnchorRowID = s.pendingRestoreAnchorID
		}
	}
	s.mu.RUnlock()
	if s.UnreadAnchorRowID != nil {
		snap.UnreadAnchorRowID = s.UnreadAnchorRowID.Peek()
	}
	if s.ExpandedTurns != nil {
		if keys := s.ExpandedTurns.PeekKeys(); len(keys) > 0 {
			slices.Sort(keys)
			snap.ExpandedTurns = keys
		}
	}
	if s.ExpandedToolRuns != nil {
		if keys := s.ExpandedToolRuns.PeekKeys(); len(keys) > 0 {
			slices.Sort(keys)
			snap.ExpandedToolRuns = keys
		}
	}
	if s.FullExpandedToolRuns != nil {
		if keys := s.FullExpandedToolRuns.PeekKeys(); len(keys) > 0 {
			slices.Sort(keys)
			snap.FullExpandedToolRuns = keys
		}
	}

	s.disclosureMu.Lock()
	if len(s.disclosureTouched) > 0 {
		snap.ManualDisclosures = make(map[string]bool, len(s.disclosureTouched))
		for k, touched := range s.disclosureTouched {
			if !touched {
				continue
			}
			if sig := s.disclosureOpen[k]; sig != nil {
				snap.ManualDisclosures[k] = sig.Peek()
			}
		}
		if len(snap.ManualDisclosures) == 0 {
			snap.ManualDisclosures = nil
		}
	}
	if len(s.toolRunTouched) > 0 {
		for k, touched := range s.toolRunTouched {
			if touched {
				snap.ManualToolRuns = append(snap.ManualToolRuns, k)
			}
		}
		slices.Sort(snap.ManualToolRuns)
	}
	s.disclosureMu.Unlock()

	s.codeWrapMu.Lock()
	for k, sig := range s.codeWrap {
		if sig != nil && sig.Peek() {
			if snap.CodeWrap == nil {
				snap.CodeWrap = make(map[string]bool)
			}
			snap.CodeWrap[k] = true
		}
	}
	s.codeWrapMu.Unlock()

	if s.ActiveSubagentID != nil {
		snap.ActiveSubagentID = s.ActiveSubagentID.Peek()
	}
	if s.SelectedSidebarSubagent != nil {
		snap.SelectedSidebarSubagent = s.SelectedSidebarSubagent.Peek()
	}
	if s.Find != nil {
		if s.Find.Open != nil {
			snap.FindOpen = s.Find.Open.Peek()
		}
		if s.Find.Query != nil {
			snap.FindQuery = s.Find.Query.Peek()
		}
	}
	if s.AgentID != nil {
		snap.AgentID = s.AgentID.Peek()
	}
	if s.AgentLabel != nil {
		snap.AgentLabel = s.AgentLabel.Peek()
	}
	if s.ModelID != nil {
		snap.ModelID = s.ModelID.Peek()
	}
	if s.ModelLabel != nil {
		snap.ModelLabel = s.ModelLabel.Peek()
	}
	if s.Effort != nil {
		snap.Effort = s.Effort.Peek()
	}
	if s.FastMode != nil {
		snap.FastMode = s.FastMode.Peek()
	}
	if s.PermissionMode != nil {
		snap.PermissionMode = s.PermissionMode.Peek()
	}
	if s.PlanMode != nil {
		snap.PlanMode = s.PlanMode.Peek()
	}
	if s.ContentWidth != nil {
		snap.ContentWidth = s.ContentWidth.Peek()
	}
	if s.ExpandHeights != nil {
		norm := NormalizeExpandHeights(s.ExpandHeights.Peek())
		snap.ExpandHeights = &norm
	}
	if s.FontScale != nil {
		snap.FontScale = s.FontScale.Peek()
	}
	if s.QueueFollowUps != nil {
		snap.QueueFollowUps = s.QueueFollowUps.Peek()
	}
	if s.Compacting != nil && s.Compacting.Peek() {
		snap.Compacting = true
		if s.CompactingStartedAt != nil {
			if startedAt := s.CompactingStartedAt.Peek(); !startedAt.IsZero() {
				snap.CompactingStartedAt = startedAt.UTC().Format(time.RFC3339Nano)
			}
		}
	}

	if s.CanvasOpen != nil {
		snap.CanvasOpen = s.CanvasOpen.Peek()
	}
	if s.CanvasID != nil {
		snap.CanvasID = s.CanvasID.Peek()
	}
	if s.CanvasSurfaceID != nil {
		snap.CanvasSurfaceID = s.CanvasSurfaceID.Peek()
	}
	if s.CanvasTitle != nil {
		snap.CanvasTitle = s.CanvasTitle.Peek()
	}
	if s.CanvasSource != nil {
		snap.CanvasSource = s.CanvasSource.Peek()
	}
	if s.CanvasRevision != nil {
		snap.CanvasRevision = s.CanvasRevision.Peek()
	}
	if s.CanvasBoardID != nil {
		snap.CanvasBoardID = s.CanvasBoardID.Peek()
	}
	if s.CanvasCanUndo != nil {
		snap.CanvasCanUndo = s.CanvasCanUndo.Peek()
	}
	if s.CanvasWidth != nil {
		snap.CanvasWidth = s.CanvasWidth.Peek()
	}
	s.canvasMu.Lock()
	canvasRT := s.canvasRT
	if len(s.canvasState) > 0 {
		snap.CanvasState = maps.Clone(s.canvasState)
	}
	s.canvasMu.Unlock()
	if canvasRT != nil {
		rtSnap := canvasRT.ExportRuntimeSnapshot()
		snap.CanvasRuntime = &rtSnap
	}

	s.mu.RLock()
	rows := slices.Clone(s.rows)
	var pendingCopy map[string]map[int]openui.RuntimeSnapshot
	if len(s.pendingInlineOpenUI) > 0 {
		pendingCopy = make(map[string]map[int]openui.RuntimeSnapshot, len(s.pendingInlineOpenUI))
		for rowID, slots := range s.pendingInlineOpenUI {
			pendingCopy[rowID] = maps.Clone(slots)
		}
	}
	s.mu.RUnlock()

	inline := make(map[string]map[int]openui.RuntimeSnapshot)
	for rowID, slots := range pendingCopy {
		if len(slots) > 0 {
			inline[rowID] = slots
		}
	}
	for _, r := range rows {
		if r == nil || r.ID == "" {
			continue
		}
		r.openuiMu.Lock()
		if len(r.openuiRT) > 0 {
			slotMap := make(map[int]openui.RuntimeSnapshot, len(r.openuiRT))
			for slot, rt := range r.openuiRT {
				if rt != nil {
					slotMap[slot] = rt.ExportRuntimeSnapshot()
				}
			}
			if len(slotMap) > 0 {
				inline[r.ID] = slotMap
			}
		}
		r.openuiMu.Unlock()
	}
	if len(inline) > 0 {
		snap.InlineOpenUI = inline
	}
	return snap
}

// ApplySessionSnapshot restores transient composer, scroll, folding, Canvas, and OpenUI state onto s.
func (s *SessionState) ApplySessionSnapshot(snap SessionHandoffSnapshot) {
	if s == nil {
		return
	}
	if s.Draft != nil {
		s.Draft.Set(snap.DraftText)
	}
	if s.Attachments != nil {
		if len(snap.Attachments) > 0 {
			atts := make([]Attachment, len(snap.Attachments))
			for i, a := range snap.Attachments {
				raw := slices.Clone(a.RawPNG)
				thumb := decodeAttachmentThumbFromSnapshot(a.Path, a.MimeType, raw)
				atts[i] = Attachment{
					ID:        a.ID,
					Name:      a.Name,
					Path:      a.Path,
					MimeType:  a.MimeType,
					SizeBytes: a.SizeBytes,
					Thumb:     thumb,
					RawPNG:    raw,
				}
			}
			s.Attachments.Set(atts)
		} else {
			s.Attachments.Set(nil)
		}
	}
	if s.ReplyTarget != nil {
		if snap.ReplyTarget != nil {
			cp := *snap.ReplyTarget
			s.ReplyTarget.Set(&cp)
		} else {
			s.ReplyTarget.Set(nil)
		}
	}
	if s.SelectionQuote != nil {
		if snap.SelectionQuote != nil {
			cp := *snap.SelectionQuote
			s.SelectionQuote.Set(&cp)
		} else {
			s.SelectionQuote.Set(nil)
		}
	}
	s.promptMu.Lock()
	if snap.PromptDraft != nil && snap.PromptDraft.RequestID != "" {
		if s.promptCard != nil && s.promptCard.Request != nil && s.promptCard.Request.ID == snap.PromptDraft.RequestID {
			applyPromptDraftSnapshot(s.promptCard, *snap.PromptDraft)
			s.pendingPromptDraft = nil
		} else {
			cp := clonePromptDraftSnapshot(*snap.PromptDraft)
			s.pendingPromptDraft = &cp
		}
	} else {
		s.pendingPromptDraft = nil
	}
	s.promptMu.Unlock()
	if s.History != nil && len(snap.History) > 0 {
		s.History.Restore(snap.History)
	}
	if s.FollowingEnd != nil {
		s.FollowingEnd.Set(snap.FollowingEnd)
	}
	if !snap.FollowingEnd && (snap.ScrollY > 0 || strings.TrimSpace(snap.AnchorRowID) != "") {
		s.mu.Lock()
		hasRows := len(s.rows) > 0
		if !hasRows {
			s.pendingRestoreScrollY = snap.ScrollY
			s.pendingRestoreAnchorID = strings.TrimSpace(snap.AnchorRowID)
			s.hasPendingRestoreScroll = true
		}
		s.mu.Unlock()
		if hasRows {
			anchor := strings.TrimSpace(snap.AnchorRowID)
			if anchor == "" || !s.ScrollToRowNoExpand(anchor) {
				if s.Scroll != nil && snap.ScrollY > 0 {
					s.Scroll.ScrollTo(0, snap.ScrollY)
				}
			}
		}
	} else {
		s.mu.Lock()
		s.hasPendingRestoreScroll = false
		s.pendingRestoreAnchorID = ""
		s.pendingRestoreScrollY = 0
		s.mu.Unlock()
	}
	if s.ActiveOutlineID != nil && snap.AnchorRowID != "" {
		s.ActiveOutlineID.Set(snap.AnchorRowID)
	}
	if s.UnreadAnchorRowID != nil {
		s.UnreadAnchorRowID.Set(snap.UnreadAnchorRowID)
	}
	if s.ExpandedTurns != nil {
		for _, k := range snap.ExpandedTurns {
			s.ExpandedTurns.Add(k)
		}
	}
	if s.ExpandedToolRuns != nil {
		for _, k := range snap.ExpandedToolRuns {
			s.ExpandedToolRuns.Add(k)
		}
	}
	if s.FullExpandedToolRuns != nil {
		for _, k := range snap.FullExpandedToolRuns {
			s.FullExpandedToolRuns.Add(k)
		}
	}
	for k, open := range snap.ManualDisclosures {
		s.SetDisclosureOpenManual(k, open)
	}
	for _, k := range snap.ManualToolRuns {
		s.markToolRunManual(k)
	}
	for k, wrapped := range snap.CodeWrap {
		s.CodeWrapSignal(k).Set(wrapped)
	}
	if s.ActiveSubagentID != nil {
		s.ActiveSubagentID.Set(snap.ActiveSubagentID)
	}
	if s.SelectedSidebarSubagent != nil {
		s.SelectedSidebarSubagent.Set(snap.SelectedSidebarSubagent)
	}
	if s.Find != nil {
		if s.Find.Query != nil {
			s.Find.Query.Set(snap.FindQuery)
		}
		if s.Find.Open != nil {
			s.Find.Open.Set(snap.FindOpen)
		}
	}
	if s.AgentID != nil && snap.AgentID != "" {
		s.AgentID.Set(snap.AgentID)
	}
	if s.AgentLabel != nil && snap.AgentLabel != "" {
		s.AgentLabel.Set(snap.AgentLabel)
	}
	if s.ModelID != nil && snap.ModelID != "" {
		s.ModelID.Set(snap.ModelID)
	}
	if s.ModelLabel != nil && snap.ModelLabel != "" {
		s.ModelLabel.Set(snap.ModelLabel)
	}
	if s.Effort != nil && snap.Effort != "" {
		s.Effort.Set(snap.Effort)
	}
	if s.FastMode != nil {
		s.FastMode.Set(snap.FastMode)
	}
	if s.PermissionMode != nil && snap.PermissionMode != "" {
		s.PermissionMode.Set(snap.PermissionMode)
	}
	if s.PlanMode != nil {
		s.PlanMode.Set(snap.PlanMode)
	}
	if s.ContentWidth != nil && snap.ContentWidth != "" {
		s.ContentWidth.Set(snap.ContentWidth)
	}
	if s.ExpandHeights != nil {
		if snap.ExpandHeights != nil {
			s.ExpandHeights.Set(NormalizeExpandHeights(*snap.ExpandHeights))
		} else if snap.ExpandHeight != "" {
			s.ExpandHeights.Set(ExpandHeightsUniform(snap.ExpandHeight))
		}
	}
	if s.FontScale != nil && snap.FontScale > 0 {
		s.FontScale.Set(ClampFontScale(snap.FontScale))
	}
	if s.QueueFollowUps != nil {
		s.QueueFollowUps.Set(snap.QueueFollowUps)
	}
	if snap.Compacting {
		var startedAt time.Time
		if raw := strings.TrimSpace(snap.CompactingStartedAt); raw != "" {
			if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				startedAt = ts.Local()
			}
		}
		s.SetCompactingWithStart(true, startedAt)
	} else {
		s.SetCompacting(false)
	}

	if s.CanvasWidth != nil && snap.CanvasWidth > 0 {
		s.CanvasWidth.Set(ClampCanvasWidth(snap.CanvasWidth))
	}
	if s.CanvasID != nil {
		s.CanvasID.Set(snap.CanvasID)
	}
	if s.CanvasSurfaceID != nil {
		s.CanvasSurfaceID.Set(snap.CanvasSurfaceID)
	}
	if s.CanvasTitle != nil {
		s.CanvasTitle.Set(snap.CanvasTitle)
	}
	if s.CanvasSource != nil {
		s.CanvasSource.Set(snap.CanvasSource)
	}
	if s.CanvasRevision != nil {
		s.CanvasRevision.Set(snap.CanvasRevision)
	}
	if s.CanvasBoardID != nil {
		s.CanvasBoardID.Set(snap.CanvasBoardID)
	}
	if s.CanvasCanUndo != nil {
		s.CanvasCanUndo.Set(snap.CanvasCanUndo)
	}
	if s.CanvasOpen != nil {
		s.CanvasOpen.Set(snap.CanvasOpen)
	}
	normCanvasState := normalizeCanvasStateMap(snap.CanvasState)
	canvasKey := strings.TrimSpace(snap.CanvasID)
	if canvasKey == "" {
		canvasKey = strings.TrimSpace(snap.CanvasSurfaceID)
	}
	s.canvasMu.Lock()
	s.canvasState = normCanvasState
	s.canvasMu.Unlock()
	if len(normCanvasState) > 0 || snap.CanvasRuntime != nil {
		rt := s.canvasRuntime(canvasKey)
		if len(normCanvasState) > 0 {
			s.hydrateCanvasState(rt)
		}
		if snap.CanvasRuntime != nil {
			rt.ImportRuntimeSnapshot(*snap.CanvasRuntime)
		}
	}

	if len(snap.InlineOpenUI) > 0 {
		var immediate map[*MessageRow]map[int]openui.RuntimeSnapshot
		s.mu.Lock()
		for rowID, slots := range snap.InlineOpenUI {
			if rowID == "" || len(slots) == 0 {
				continue
			}
			if row := s.rowByID[rowID]; row != nil {
				if immediate == nil {
					immediate = make(map[*MessageRow]map[int]openui.RuntimeSnapshot)
				}
				immediate[row] = maps.Clone(slots)
			} else {
				if s.pendingInlineOpenUI == nil {
					s.pendingInlineOpenUI = make(map[string]map[int]openui.RuntimeSnapshot)
				}
				s.pendingInlineOpenUI[rowID] = maps.Clone(slots)
			}
		}
		s.mu.Unlock()
		for row, slots := range immediate {
			s.hydrateRowOpenUISnapshots(row, slots)
		}
	}
}

func attachmentFileExists(rawPath string) bool {
	clean := strings.TrimSpace(rawPath)
	if clean == "" {
		return false
	}
	info, err := os.Stat(clean)
	return err == nil && !info.IsDir()
}

func isImageAttachmentMeta(rawPath, mimeType string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "image/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(rawPath))) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	default:
		return false
	}
}

func decodeAttachmentThumbFromSnapshot(rawPath, mimeType string, rawPNG []byte) *ui.Bitmap {
	const maxDiskThumbBytes = 16 << 20
	data := rawPNG
	if len(data) == 0 && isImageAttachmentMeta(rawPath, mimeType) {
		clean := strings.TrimSpace(rawPath)
		if info, err := os.Stat(clean); err == nil && !info.IsDir() && info.Size() > 0 && info.Size() <= maxDiskThumbBytes {
			if fileBytes, rerr := os.ReadFile(clean); rerr == nil && len(fileBytes) > 0 {
				data = fileBytes
			}
		}
	}
	if len(data) == 0 {
		return nil
	}
	bmp, _ := ui.DecodeBitmapScaled(data, AttachmentThumbMaxSidePX)
	if bmp != nil {
		bmp.ReleasePixels()
	}
	return bmp
}

func exportPromptDraftSnapshot(card *PromptCardState) PromptDraftSnapshot {
	snap := PromptDraftSnapshot{}
	if card == nil || card.Request == nil {
		return snap
	}
	snap.RequestID = card.Request.ID
	if card.StepIndex != nil {
		snap.StepIndex = card.StepIndex.Peek()
	}
	if card.FocusedOption != nil {
		snap.FocusedOption = card.FocusedOption.Peek()
	}
	if card.Collapsed != nil {
		snap.Collapsed = card.Collapsed.Peek()
	}
	if card.DeclineFeedback != nil {
		snap.DeclineFeedback = card.DeclineFeedback.Peek()
	}
	if len(card.Selected) > 0 {
		snap.Selected = make(map[string][]string, len(card.Selected))
		for k, vals := range card.Selected {
			if len(vals) > 0 {
				snap.Selected[k] = slices.Clone(vals)
			}
		}
	}
	if len(card.CustomAnswers) > 0 {
		for k, sig := range card.CustomAnswers {
			if sig == nil {
				continue
			}
			if val := sig.Peek(); val != "" {
				if snap.CustomAnswers == nil {
					snap.CustomAnswers = make(map[string]string)
				}
				snap.CustomAnswers[k] = val
			}
		}
	}
	return snap
}

func clonePromptDraftSnapshot(src PromptDraftSnapshot) PromptDraftSnapshot {
	dst := src
	if len(src.Selected) > 0 {
		dst.Selected = make(map[string][]string, len(src.Selected))
		for k, vals := range src.Selected {
			dst.Selected[k] = slices.Clone(vals)
		}
	}
	if len(src.CustomAnswers) > 0 {
		dst.CustomAnswers = maps.Clone(src.CustomAnswers)
	}
	return dst
}

func applyPromptDraftSnapshot(card *PromptCardState, snap PromptDraftSnapshot) {
	if card == nil || card.Request == nil {
		return
	}
	if card.StepIndex != nil {
		step := snap.StepIndex
		if len(card.Request.Questions) > 0 {
			step = min(max(step, 0), len(card.Request.Questions)-1)
		} else {
			step = 0
		}
		card.StepIndex.Set(step)
	}
	if card.FocusedOption != nil && snap.FocusedOption >= 0 {
		card.FocusedOption.Set(snap.FocusedOption)
	}
	if card.Collapsed != nil {
		card.Collapsed.Set(snap.Collapsed)
	}
	if card.DeclineFeedback != nil {
		card.DeclineFeedback.Set(snap.DeclineFeedback)
	}
	if len(snap.Selected) > 0 {
		if card.Selected == nil {
			card.Selected = make(map[string][]string, len(snap.Selected))
		}
		for k, vals := range snap.Selected {
			card.Selected[k] = slices.Clone(vals)
		}
		if card.SelectionRev != nil {
			card.SelectionRev.Set(card.SelectionRev.Peek() + 1)
		}
	}
	for k, val := range snap.CustomAnswers {
		if card.CustomAnswers == nil {
			card.CustomAnswers = make(map[string]*ui.Signal[string])
		}
		if sig := card.CustomAnswers[k]; sig != nil {
			sig.Set(val)
		} else {
			card.CustomAnswers[k] = ui.NewSignal(val)
		}
	}
}

func (s *SessionState) markPatchFenceLive(rowID string, live bool) (wasLive bool) {
	if s == nil || rowID == "" {
		return false
	}
	s.patchFenceMu.Lock()
	defer s.patchFenceMu.Unlock()
	if s.patchFenceLive == nil {
		if !live {
			return false
		}
		s.patchFenceLive = make(map[string]bool)
	}
	wasLive = s.patchFenceLive[rowID]
	if live {
		s.patchFenceLive[rowID] = true
	} else {
		delete(s.patchFenceLive, rowID)
	}
	return wasLive
}

func openUIPatchFenceKey(rowID string, slot int) string {
	if rowID != "" {
		return rowID + ":patch:" + strconv.Itoa(slot)
	}
	return "patch:" + strconv.Itoa(slot)
}

func (s *SessionState) applyOpenUIPatchFence(rowID string, slot int, targetID, patchSource string) bool {
	if s == nil || !s.EnableOpenUI || s.OnOpenUIPatchFence == nil || strings.TrimSpace(patchSource) == "" {
		return false
	}
	key := openUIPatchFenceKey(rowID, slot)
	s.patchFenceMu.Lock()
	if s.patchFenceApplied == nil {
		s.patchFenceApplied = make(map[string]bool)
	}
	if s.patchFenceApplied[key] {
		s.patchFenceMu.Unlock()
		return true
	}
	s.patchFenceApplied[key] = true
	s.patchFenceMu.Unlock()
	s.OnOpenUIPatchFence(targetID, patchSource)
	return true
}

func (s *SessionState) SetActiveSecret(req *SecretRequest) {
	if s == nil || s.ActiveSecret == nil {
		return
	}
	s.ActiveSecret.Set(req)
}

func (s *SessionState) ClearActiveSecret() {
	if s == nil || s.ActiveSecret == nil {
		return
	}
	s.ActiveSecret.Set(nil)
}

func (s *SessionState) reportOpenUINotDrawn(surfaceID, sourceText string, diagnostics []openui.Diagnostic) {
	if s == nil || s.OnReportNotDrawn == nil {
		return
	}
	s.notDrawnMu.Lock()
	if s.notDrawnReported == nil {
		s.notDrawnReported = make(map[string]string)
	}
	if prev, ok := s.notDrawnReported[surfaceID]; ok && prev == sourceText {
		s.notDrawnMu.Unlock()
		return
	}
	s.notDrawnReported[surfaceID] = sourceText
	s.notDrawnMu.Unlock()
	ui.Untrack(func() struct{} {
		s.OnReportNotDrawn(surfaceID, slices.Clone(diagnostics))
		return struct{}{}
	})
}

func (s *SessionState) clearOpenUINotDrawn(surfaceID string) {
	if s == nil {
		return
	}
	s.notDrawnMu.Lock()
	delete(s.notDrawnReported, surfaceID)
	s.notDrawnMu.Unlock()
}

func (s *SessionState) QueuePendingEffortStep(delta int) {
	if s == nil || delta == 0 {
		return
	}
	s.pendingEffortDelta.Add(int64(delta))
}

func (s *SessionState) TakePendingEffortStep() int {
	if s == nil {
		return 0
	}
	return int(s.pendingEffortDelta.Swap(0))
}

func (s *SessionState) ClearPendingEffortStep() {
	if s == nil {
		return
	}
	s.pendingEffortDelta.Store(0)
}

func FormatDuration(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	sec := int(d.Round(time.Second).Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm %ds", sec/60, sec%60)
}

func formatLiveReasoningElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d / time.Second)
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm %ds", sec/60, sec%60)
}
