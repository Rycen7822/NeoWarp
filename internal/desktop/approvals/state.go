package approvals

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/egoist/mygo/ui"
)

// RequestSource distinguishes scheduler policy approvals from interactive chat
// prompts surfaced through neowarpd.
type RequestSource string

const (
	SourcePolicy     RequestSource = "policy"
	SourceChatPrompt RequestSource = "chat_prompt"
)

// RequestItem is the UI view-model for one pending L2/L3 approval request or
// interactive chat approval prompt.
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
}

// PermissionRuleItem is the UI view-model for one persisted project or session
// chat permission rule backed by neowarpd.
type PermissionRuleItem struct {
	RuleID        string
	ProjectKey    string
	ToolName      string
	ActionPattern string
	Scope         string
	CreatedAt     time.Time
}

// GrantItem is the UI view-model for one active cached approval grant.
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
	LastNotice      *ui.Signal[string]

	daemonMu      sync.RWMutex
	daemonClient  DaemonCaller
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
		LastNotice:      ui.NewSignal(""),
	}
}

// SetDaemonClient attaches or clears an optional daemon RPC client used to
// unify PaneApprovals with neowarpd while preserving local policy fallback.
func (s *State) SetDaemonClient(client DaemonCaller, projectKey string) {
	if s == nil {
		return
	}
	s.daemonMu.Lock()
	s.daemonClient = client
	s.daemonProject = strings.TrimSpace(projectKey)
	s.daemonMu.Unlock()
}

// DaemonClient returns the currently attached daemon caller, or nil when offline.
func (s *State) DaemonClient() DaemonCaller {
	if s == nil {
		return nil
	}
	s.daemonMu.RLock()
	defer s.daemonMu.RUnlock()
	return s.daemonClient
}

// DaemonProject returns the optional project key filter for persisted rules.
func (s *State) DaemonProject() string {
	if s == nil {
		return ""
	}
	s.daemonMu.RLock()
	defer s.daemonMu.RUnlock()
	return s.daemonProject
}

// SetPostUI registers an optional persistent UI-thread poster (such as the
// outer Shell context) so background syncs remain UI-thread-safe when unmounted.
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

// BindContext installs an independent per-mount UI context binding for c and
// returns a cleanup callback that clears only this binding via CompareAndSwap.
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

// Post dispatches fn onto the mounted MyGo UI context or fallback poster.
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
	fn()
}

func (s *State) HasMountedContext() bool {
	if s == nil {
		return false
	}
	return s.uiCtx.Mounted()
}

// SetPending replaces the pending approval list and maintains a valid selection.
func (s *State) SetPending(items []RequestItem) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.applyPending(items) })
}

func (s *State) applyPending(items []RequestItem) {
	cp := make([]RequestItem, len(items))
	for i, it := range items {
		it.TargetPaths = append([]string(nil), it.TargetPaths...)
		it.InvalidationReasons = append([]policy.InvalidationReason(nil), it.InvalidationReasons...)
		cp[i] = it
	}
	s.Pending.Set(cp)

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

func (s *State) SetNotice(msg string) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.LastNotice.Set(strings.TrimSpace(msg)) })
}

// Clear resets Pending, ActiveGrants, SelectedID, and LastNotice, marshaling
// signal writes onto the mounted UI thread when mounted.
func (s *State) Clear() {
	if s == nil {
		return
	}
	s.postOrDefer(s.clearOnOwner)
}

func (s *State) clearOnOwner() {
	s.runSerialized(s.applyClear)
}

func (s *State) applyClear() {
	s.applyPending(nil)
	s.applyActiveGrants(nil)
	s.applyPermissionRules(nil)
	s.LastNotice.Set("")
}

// SelectedRequest returns the currently selected pending item, falling back to
// the first pending item if none is selected.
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

// SyncFromEngine refreshes Pending and ActiveGrants snapshots from a live
// headless policy.Engine, marshaling signal writes onto the mounted UI thread.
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

// FormatCostSummary formats tabular USD cost telemetry for an approval item.
func FormatCostSummary(cumulativeUSD, estimatedUSD float64) string {
	return fmt.Sprintf("Spent $%.2f  +  Est. $%.2f", cumulativeUSD, estimatedUSD)
}
