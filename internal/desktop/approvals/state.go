package approvals

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/egoist/mygo/ui"
)

// RequestItem is the UI view-model for one pending L2/L3 approval request.
type RequestItem struct {
	RequestID           string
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

type uiBinding struct {
	ctx *ui.Context
}

// State holds the reactive MyGo signals backing the native Approval Panel.
type State struct {
	Pending      *ui.Signal[[]RequestItem]
	ActiveGrants *ui.Signal[[]GrantItem]
	SelectedID   *ui.Signal[string]
	LastNotice   *ui.Signal[string]

	unmountedMu sync.Mutex
	binding     atomic.Pointer[uiBinding]
}

// NewState initializes an empty reactive Approval Panel state.
func NewState() *State {
	return &State{
		Pending:      ui.NewSignalFunc([]RequestItem(nil), nil),
		ActiveGrants: ui.NewSignalFunc([]GrantItem(nil), nil),
		SelectedID:   ui.NewSignal(""),
		LastNotice:   ui.NewSignal(""),
	}
}

// BindContext installs an independent per-mount UI context binding for c and
// returns a cleanup callback that clears only this binding via CompareAndSwap.
func (s *State) BindContext(c *ui.Context) func() {
	if s == nil {
		return func() {}
	}
	b := &uiBinding{ctx: c}
	s.unmountedMu.Lock()
	s.binding.Store(b)
	s.unmountedMu.Unlock()
	return func() {
		s.binding.CompareAndSwap(b, nil)
	}
}

func (s *State) liveContext() *ui.Context {
	if s == nil {
		return nil
	}
	b := s.binding.Load()
	if b == nil || b.ctx == nil || *b.ctx == (ui.Context{}) {
		return nil
	}
	return b.ctx
}

func (s *State) runSerialized(fn func()) {
	if s.liveContext() != nil {
		fn()
		return
	}
	s.unmountedMu.Lock()
	defer s.unmountedMu.Unlock()
	fn()
}

// Post dispatches fn onto the currently mounted MyGo UI context if present.
func (s *State) Post(fn func()) bool {
	if fn == nil {
		return false
	}
	ctx := s.liveContext()
	if ctx == nil {
		return false
	}
	ctx.Post(fn)
	return true
}

// HasMountedContext reports whether a live mount binding is currently attached.
func (s *State) HasMountedContext() bool {
	if s == nil {
		return false
	}
	b := s.binding.Load()
	return b != nil && b.ctx != nil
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

// SetActiveGrants replaces the active approval grant list.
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

// SelectRequest selects a pending request by ID if present.
func (s *State) SelectRequest(requestID string) {
	if s == nil {
		return
	}
	s.runSerialized(func() { s.SelectedID.Set(strings.TrimSpace(requestID)) })
}

// SetNotice sets a transient status banner message.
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
	if s.Post(s.clearOnOwner) {
		return
	}
	s.clearOnOwner()
}

func (s *State) clearOnOwner() {
	s.runSerialized(s.applyClear)
}

func (s *State) applyClear() {
	s.applyPending(nil)
	s.applyActiveGrants(nil)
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
				TargetPaths:         append([]string(nil), p.TargetPaths...),
				TargetBranch:        branch,
				Summary:             p.Preview.Summary,
				CommandPreview:      p.Preview.CommandPreview,
				DiffPreview:         p.Preview.DiffPreview,
				ReasonCode:          p.ReasonCode,
				Reason:              p.Reason,
				InvalidationReasons: append([]policy.InvalidationReason(nil), p.InvalidationReasons...),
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

// RiskBadgeTone maps a policy.Level to a semantic kit.BadgeTone.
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

// RiskBadgeText formats a concise human-readable risk label.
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

// FormatInvalidationWarning returns a clear operator-facing warning for an
// approval grant invalidation reason.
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
