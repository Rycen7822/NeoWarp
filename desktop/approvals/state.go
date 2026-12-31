package approvals

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/egoist/mygo/ui"
)

type RequestSource string

const (
	SourcePolicy      RequestSource = "policy"
	SourceChatPrompt  RequestSource = "chat_prompt"
	SourceFactoryGate RequestSource = "factory_gate"
)

// FactoryGateType identifies the category of a Factory plugin approval item.
type FactoryGateType string

const (
	FactoryGateHuman          FactoryGateType = "blueprint_human_gate"
	FactoryGateBudgetOverride FactoryGateType = "budget_override_required"
	FactoryGateSafePublish    FactoryGateType = "safe_output_publish"
	FactoryGateToolConfirm    FactoryGateType = "tool_confirmation"
)

// FactoryGateOption represents one selectable choice on a blueprint_human_gate approval.
type FactoryGateOption struct {
	Key   string
	Value string
	Label string
}

// FactoryGateDetails holds structured metadata for SourceFactoryGate approval items.
type FactoryGateDetails struct {
	FactoryID              string
	GateType               FactoryGateType
	GateName               string
	Prompt                 string
	Options                []FactoryGateOption
	DefaultChoice          string
	SelectedChoice         string
	QuorumApproved         int
	QuorumRequired         int
	QuotaScopeType         string
	QuotaScopeID           string
	QuotaMetric            string
	QuotaObserved          int64
	QuotaLimit             int64
	IncreaseWeightedTokens int64
	IncreaseTurns          int64
	DisplayUSDUsedMicro    int64
	DisplayUSDBudgetMicro  int64
	PublishBranch          string
	PublishPRTitle         string
	PublishPRURL           string
	PatchDigest            string
	TargetSummary          string
	PayloadJSON            string
}

func cloneFactoryGateDetails(src *FactoryGateDetails) *FactoryGateDetails {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Options = append([]FactoryGateOption(nil), src.Options...)
	return &cp
}

type RequestItem struct {
	RequestID           string
	Source              RequestSource
	SessionID           string
	PromptKind          string
	ToolName            string
	AllowSession        bool
	AllowProject        bool
	RunID               string
	StepID              string
	Action              policy.ActionKind
	Level               policy.Level
	WorktreeRoot        string
	TargetPaths         []string
	TargetBranch        string
	Summary             string
	CommandPreview      string
	DiffPreview         string
	ReasonCode          string
	Reason              string
	InvalidationReasons []policy.InvalidationReason
	CumulativeCostUSD   float64
	EstimatedCostUSD    float64
	RequestedAt         time.Time
	FactoryGate         *FactoryGateDetails
}

type PermissionRuleItem struct {
	RuleID        string
	ProjectKey    string
	ToolName      string
	ActionPattern string
	Scope         string
	CreatedAt     time.Time
}

type GrantItem struct {
	GrantID          string
	RunID            string
	ApprovedBy       string
	GrantedLevel     policy.Level
	WorktreeRoot     string
	SingleUse        bool
	UsedCount        int
	MaxCostUSDBudget float64
	ExpiresAt        time.Time
}

type State struct {
	Pending         *ui.Signal[[]RequestItem]
	ActiveGrants    *ui.Signal[[]GrantItem]
	PermissionRules *ui.Signal[[]PermissionRuleItem]
	SelectedID      *ui.Signal[string]
	SelectedChoices *ui.Signal[map[string]string]
	LastNotice      *ui.Signal[string]

	daemonMu      sync.RWMutex
	daemonClient  DaemonCaller
	extraClients  []DaemonCaller
	itemClients   map[string]DaemonCaller
	daemonProject string

	postMu    sync.RWMutex
	postUI    func(func()) bool
	pendingMu sync.Mutex
	pendingFn func()

	unmountedMu sync.Mutex
	uiCtx       kit.ContextBinder
}

func NewState() *State {
	return &State{
		Pending:         ui.NewSignalFunc([]RequestItem(nil), nil),
		ActiveGrants:    ui.NewSignalFunc([]GrantItem(nil), nil),
		PermissionRules: ui.NewSignalFunc([]PermissionRuleItem(nil), nil),
		SelectedID:      ui.NewSignal(""),
		SelectedChoices: ui.NewSignalFunc(map[string]string(nil), nil),
		LastNotice:      ui.NewSignal(""),
	}
}

func (s *State) SetDaemonClient(client DaemonCaller, projectKey string) {
	if s == nil {
		return
	}
	s.daemonMu.Lock()
	s.daemonClient = client
	s.daemonProject = strings.TrimSpace(projectKey)
	s.daemonMu.Unlock()
}

// SetExtraDaemonClients registers additional draining daemon clients for approval fan-out and routing.
func (s *State) SetExtraDaemonClients(clients []DaemonCaller) {
	if s == nil {
		return
	}
	live := make([]DaemonCaller, 0, len(clients))
	for _, c := range clients {
		if isLiveDaemonCaller(c) {
			live = append(live, c)
		}
	}
	s.daemonMu.Lock()
	s.extraClients = live
	s.daemonMu.Unlock()
}

func (s *State) ExtraDaemonClients() []DaemonCaller {
	if s == nil {
		return nil
	}
	s.daemonMu.RLock()
	out := append([]DaemonCaller(nil), s.extraClients...)
	s.daemonMu.RUnlock()
	return out
}

func (s *State) setItemClients(mapping map[string]DaemonCaller) {
	if s == nil {
		return
	}
	s.daemonMu.Lock()
	s.itemClients = mapping
	s.daemonMu.Unlock()
}

// ClientForRequest returns the daemon client that originated item, falling back to the primary client.
func (s *State) ClientForRequest(item RequestItem) DaemonCaller {
	if s == nil {
		return nil
	}
	s.daemonMu.RLock()
	owner := s.itemClients[strings.TrimSpace(item.RequestID)]
	primary := s.daemonClient
	s.daemonMu.RUnlock()
	if isLiveDaemonCaller(owner) {
		return owner
	}
	if isLiveDaemonCaller(primary) {
		return primary
	}
	return nil
}

func (s *State) DaemonClient() DaemonCaller {
	if s == nil {
		return nil
	}
	s.daemonMu.RLock()
	defer s.daemonMu.RUnlock()
	return s.daemonClient
}

func (s *State) DaemonProject() string {
	if s == nil {
		return ""
	}
	s.daemonMu.RLock()
	defer s.daemonMu.RUnlock()
	return s.daemonProject
}

// SetPostUI registers a fallback UI-thread poster used when this state is unmounted.
func (s *State) SetPostUI(fn func(func()) bool) {
	if s == nil {
		return
	}
	s.postMu.Lock()
	s.postUI = fn
	s.postMu.Unlock()
}

func (s *State) hasPostUI() bool {
	if s == nil {
		return false
	}
	s.postMu.RLock()
	has := s.postUI != nil
	s.postMu.RUnlock()
	return has
}

// BindContext binds c via a per-mount slot and returns a CAS cleanup callback.
func (s *State) BindContext(c *ui.Context) func() {
	if s == nil {
		return func() {}
	}
	s.unmountedMu.Lock()
	unbind := s.uiCtx.Bind(c)
	s.unmountedMu.Unlock()
	s.pendingMu.Lock()
	pending := s.pendingFn
	s.pendingFn = nil
	s.pendingMu.Unlock()
	if pending != nil {
		if !s.uiCtx.Post(pending) {
			s.pendingMu.Lock()
			if s.pendingFn == nil {
				s.pendingFn = pending
			}
			s.pendingMu.Unlock()
		}
	}
	return unbind
}

func (s *State) runSerialized(fn func()) {
	if s.uiCtx.Live() != nil {
		fn()
		return
	}
	s.unmountedMu.Lock()
	defer s.unmountedMu.Unlock()
	fn()
}

func (s *State) Post(fn func()) bool {
	if s == nil || fn == nil {
		return false
	}
	if s.uiCtx.Post(fn) {
		return true
	}
	s.postMu.RLock()
	post := s.postUI
	s.postMu.RUnlock()
	if post != nil {
		return post(fn)
	}
	return false
}

func (s *State) postOrDefer(fn func()) {
	if s == nil || fn == nil {
		return
	}
	if s.Post(fn) {
		return
	}
	if s.hasPostUI() {
		s.pendingMu.Lock()
		s.pendingFn = fn
		s.pendingMu.Unlock()
		return
	}
	s.unmountedMu.Lock()
	if ctx := s.uiCtx.Live(); ctx != nil {
		s.unmountedMu.Unlock()
		ctx.Post(fn)
		return
	}
	defer s.unmountedMu.Unlock()
	fn()
}

func (s *State) HasMountedContext() bool {
	if s == nil {
		return false
	}
	return s.uiCtx.Mounted()
}

func (s *State) SetPending(items []RequestItem) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.applyPending(items) })
}

func (s *State) applyPending(items []RequestItem) {
	cp := make([]RequestItem, len(items))
	present := make(map[string]struct{}, len(items))
	for i, it := range items {
		it.TargetPaths = append([]string(nil), it.TargetPaths...)
		it.InvalidationReasons = append([]policy.InvalidationReason(nil), it.InvalidationReasons...)
		it.FactoryGate = cloneFactoryGateDetails(it.FactoryGate)
		cp[i] = it
		present[it.RequestID] = struct{}{}
	}
	s.Pending.Set(cp)

	if prevChoices := s.SelectedChoices.Peek(); len(prevChoices) > 0 {
		pruned := make(map[string]string, len(prevChoices))
		changed := false
		for id, ch := range prevChoices {
			if _, ok := present[id]; ok {
				pruned[id] = ch
			} else {
				changed = true
			}
		}
		if changed {
			s.SelectedChoices.Set(pruned)
		}
	}

	cur := s.SelectedID.Peek()
	if cur != "" {
		for _, it := range cp {
			if it.RequestID == cur {
				return
			}
		}
	}
	if len(cp) > 0 {
		s.SelectedID.Set(cp[0].RequestID)
	} else {
		s.SelectedID.Set("")
	}
}

func (s *State) SetActiveGrants(grants []GrantItem) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.applyActiveGrants(grants) })
}

func (s *State) applyActiveGrants(grants []GrantItem) {
	cp := append([]GrantItem(nil), grants...)
	s.ActiveGrants.Set(cp)
}

func (s *State) SetPermissionRules(rules []PermissionRuleItem) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.applyPermissionRules(rules) })
}

func (s *State) applyPermissionRules(rules []PermissionRuleItem) {
	cp := append([]PermissionRuleItem(nil), rules...)
	s.PermissionRules.Set(cp)
}

func (s *State) SelectRequest(requestID string) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.SelectedID.Set(strings.TrimSpace(requestID)) })
}

// SelectGateChoice updates the selected option value for a blueprint_human_gate request.
func (s *State) SelectGateChoice(requestID, choice string) {
	if s == nil {
		return
	}
	id := strings.TrimSpace(requestID)
	val := strings.TrimSpace(choice)
	if id == "" {
		return
	}
	s.runSerialized(func() {
		prev := s.SelectedChoices.Peek()
		next := make(map[string]string, len(prev)+1)
		for k, v := range prev {
			next[k] = v
		}
		next[id] = val
		s.SelectedChoices.Set(next)
	})
}

// SelectedGateChoice returns the active choice for a Factory gate request (reactive read).
func (s *State) SelectedGateChoice(item RequestItem) string {
	var cur map[string]string
	if s != nil && s.SelectedChoices != nil {
		cur = s.SelectedChoices.Get()
	}
	return resolveGateChoice(item, cur)
}

func (s *State) selectedGateChoicePeek(item RequestItem) string {
	var cur map[string]string
	if s != nil && s.SelectedChoices != nil {
		cur = s.SelectedChoices.Peek()
	}
	return resolveGateChoice(item, cur)
}

func resolveGateChoice(item RequestItem, choices map[string]string) string {
	if v := strings.TrimSpace(choices[item.RequestID]); v != "" {
		return v
	}
	if item.FactoryGate == nil {
		return ""
	}
	if v := strings.TrimSpace(item.FactoryGate.SelectedChoice); v != "" {
		return v
	}
	if v := strings.TrimSpace(item.FactoryGate.DefaultChoice); v != "" {
		return v
	}
	if len(item.FactoryGate.Options) > 0 {
		opt := item.FactoryGate.Options[0]
		if v := strings.TrimSpace(opt.Value); v != "" {
			return v
		}
		return strings.TrimSpace(opt.Key)
	}
	return ""
}

func (s *State) SetNotice(msg string) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.LastNotice.Set(strings.TrimSpace(msg)) })
}

// Clear resets all approval signals, marshaling writes onto the UI thread when mounted.
func (s *State) Clear() {
	if s == nil {
		return
	}
	s.postOrDefer(s.applyClear)
}

func (s *State) applyClear() {
	s.applyPending(nil)
	s.applyActiveGrants(nil)
	s.applyPermissionRules(nil)
	s.SelectedChoices.Set(nil)
	s.LastNotice.Set("")
}

// SelectedRequest returns the selected pending item, falling back to the first item.
func (s *State) SelectedRequest() (RequestItem, bool) {
	items := s.Pending.Get()
	if len(items) == 0 {
		return RequestItem{}, false
	}
	sel := s.SelectedID.Get()
	for _, it := range items {
		if it.RequestID == sel {
			return it, true
		}
	}
	return items[0], true
}

// SyncFromEngine refreshes Pending and ActiveGrants from eng on the UI thread when mounted.
func (s *State) SyncFromEngine(eng *policy.Engine) {
	if s == nil || eng == nil {
		return
	}
	if s.Post(func() { s.syncFromEngine(eng) }) {
		return
	}
	s.syncFromEngine(eng)
}

func (s *State) syncFromEngine(eng *policy.Engine) {
	s.runSerialized(func() {
		pending := eng.PendingApprovals()
		reqItems := make([]RequestItem, 0, len(pending))
		for _, p := range pending {
			branch := ""
			if p.GitOp != nil {
				branch = p.GitOp.TargetBranch
			}
			reqItems = append(reqItems, RequestItem{
				RequestID:           p.RequestID,
				RunID:               p.RunID,
				StepID:              p.StepID,
				Action:              p.Action,
				Level:               p.RequiredLevel,
				WorktreeRoot:        p.WorktreeRoot,
				TargetPaths:         p.TargetPaths,
				TargetBranch:        branch,
				Summary:             p.Preview.Summary,
				CommandPreview:      p.Preview.CommandPreview,
				DiffPreview:         p.Preview.DiffPreview,
				ReasonCode:          p.ReasonCode,
				Reason:              p.Reason,
				InvalidationReasons: p.InvalidationReasons,
				CumulativeCostUSD:   p.CumulativeCostUSD,
				EstimatedCostUSD:    p.EstimatedCostUSD,
				RequestedAt:         p.CreatedAt,
			})
		}
		s.applyPending(reqItems)

		grants := eng.ActiveGrants("")
		grantItems := make([]GrantItem, 0, len(grants))
		for _, g := range grants {
			grantItems = append(grantItems, GrantItem{
				GrantID:          g.GrantID,
				RunID:            g.RunID,
				ApprovedBy:       g.ApprovedBy,
				GrantedLevel:     g.GrantedLevel,
				WorktreeRoot:     g.WorktreeRoot,
				SingleUse:        g.SingleUse,
				UsedCount:        g.UsedCount,
				MaxCostUSDBudget: g.MaxCostUSDBudget,
				ExpiresAt:        g.ExpiresAt,
			})
		}
		s.applyActiveGrants(grantItems)
	})
}

func RiskBadgeTone(level policy.Level) kit.BadgeTone {
	switch level {
	case policy.LevelL3:
		return kit.BadgeError
	case policy.LevelL2:
		return kit.BadgeWarning
	case policy.LevelL1:
		return kit.BadgeAccent
	default:
		return kit.BadgeMuted
	}
}

func RiskBadgeText(level policy.Level) string {
	switch level {
	case policy.LevelL3:
		return "L3 High Risk"
	case policy.LevelL2:
		return "L2 External"
	case policy.LevelL1:
		return "L1 Worktree"
	case policy.LevelL0:
		return "L0 Read-Only"
	default:
		return "L3 Unknown"
	}
}

func FormatInvalidationWarning(reason policy.InvalidationReason) string {
	switch reason {
	case policy.InvalidatePlanEscalation:
		return "Grant invalidated: plan change added a higher-risk step"
	case policy.InvalidatePathEscapesWorktree:
		return "Grant invalidated: target path escaped approved worktree root"
	case policy.InvalidateBudgetExceeded:
		return "Grant invalidated: cost budget threshold exceeded"
	case policy.InvalidateGrantRevoked:
		return "Grant invalidated: previously revoked by operator"
	case policy.InvalidateGrantExpired:
		return "Grant invalidated: approval grant expired"
	case policy.InvalidateGrantRunMismatch:
		return "Grant invalidated: run identifier mismatch"
	case policy.InvalidateGrantActionNotAllowed:
		return "Grant invalidated: action outside approved grant scope"
	case policy.InvalidateGrantSingleUseExhausted:
		return "Grant invalidated: single-use approval already consumed"
	default:
		return fmt.Sprintf("Grant invalidated: %s", string(reason))
	}
}

func FormatCostSummary(cumulativeUSD, estimatedUSD float64) string {
	return fmt.Sprintf("Spent $%.2f  +  Est. $%.2f", cumulativeUSD, estimatedUSD)
}

// MicroCentsToUSD converts fixed-point 1e-7 USD micro-cents into display-only USD dollars.
func MicroCentsToUSD(microCents int64) float64 {
	return float64(microCents) / float64(factoryv1.UnitsPerUSD)
}

// FormatCountWithCommas formats an integer quota count with ASCII thousands separators.
func FormatCountWithCommas(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	raw := strconv.FormatInt(n, 10)
	if len(raw) <= 3 {
		if neg {
			return "-" + raw
		}
		return raw
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if rem < len(raw) {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}
