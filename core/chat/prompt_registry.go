package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
)

const (
	// DefaultPromptRetention keeps terminal prompts queryable by late pollers.
	DefaultPromptRetention = 10 * time.Minute
	// MaxRetainedTerminalPrompts bounds in-memory terminal prompt history.
	MaxRetainedTerminalPrompts = 256
)

var (
	ErrPromptNotFound         = errors.New("chat: prompt not found")
	ErrPromptSettled          = errors.New("chat: prompt already settled")
	ErrInvalidPrompt          = errors.New("chat: invalid prompt")
	ErrPermissionRuleNotFound = errors.New("chat: permission rule not found")
)

type PromptKind string

const (
	PromptKindApproval PromptKind = "approval"
	PromptKindQuestion PromptKind = "question"
	PromptKindForm     PromptKind = "form"
)

type PromptStatus string

const (
	PromptStatusPending   PromptStatus = "pending"
	PromptStatusAnswered  PromptStatus = "answered"
	PromptStatusRejected  PromptStatus = "rejected"
	PromptStatusCancelled PromptStatus = "cancelled"
)

type PromptScope string

const (
	PromptScopeOnce    PromptScope = "once"
	PromptScopeSession PromptScope = "session"
	PromptScopeProject PromptScope = "project"
)

type PromptOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

type WhenCondition struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}

type PromptQuestion struct {
	ID           string          `json:"id"`
	Header       string          `json:"header,omitempty"`
	Prompt       string          `json:"prompt,omitempty"`
	Type         string          `json:"type,omitempty"`
	ItemType     string          `json:"item_type,omitempty"`
	Required     bool            `json:"required,omitempty"`
	MultiSelect  bool            `json:"multi_select,omitempty"`
	FreeText     bool            `json:"free_text,omitempty"`
	Secret       bool            `json:"secret,omitempty"`
	OtherFieldID string          `json:"other_field_id,omitempty"`
	Default      any             `json:"default,omitempty"`
	Options      []PromptOption  `json:"options,omitempty"`
	When         []WhenCondition `json:"when,omitempty"`
}

type PendingPrompt struct {
	PromptID                string            `json:"prompt_id"`
	RequestID               string            `json:"request_id,omitempty"`
	SessionID               string            `json:"session_id"`
	Epoch                   string            `json:"epoch,omitempty"`
	TurnItemID              string            `json:"turn_item_id,omitempty"`
	ToolUseID               string            `json:"tool_use_id,omitempty"`
	ToolName                string            `json:"tool_name,omitempty"`
	ActionPattern           string            `json:"action_pattern,omitempty"`
	ProjectKey              string            `json:"project_key,omitempty"`
	Kind                    PromptKind        `json:"kind"`
	Status                  PromptStatus      `json:"status"`
	RiskLevel               string            `json:"risk_level,omitempty"`
	Title                   string            `json:"title,omitempty"`
	Summary                 string            `json:"summary,omitempty"`
	CommandPreview          string            `json:"command_preview,omitempty"`
	DiffPreview             string            `json:"diff_preview,omitempty"`
	SecurityWarning         string            `json:"security_warning,omitempty"`
	RequiresUserInteraction bool              `json:"requires_user_interaction,omitempty"`
	AllowSession            bool              `json:"allow_session,omitempty"`
	AllowProject            bool              `json:"allow_project,omitempty"`
	Questions               []PromptQuestion  `json:"questions,omitempty"`
	RawPayload              json.RawMessage   `json:"raw_payload,omitempty"`
	CreatedAt               time.Time         `json:"created_at"`
	SettledAt               *time.Time        `json:"settled_at,omitempty"`
	Resolution              *PromptResolution `json:"resolution,omitempty"`
	clearGen                uint64
}

// CanAutoApprove reports whether this prompt may be satisfied automatically by permission mode or a saved rule.
func (p PendingPrompt) CanAutoApprove() bool {
	return p.Kind == PromptKindApproval &&
		!p.RequiresUserInteraction &&
		strings.TrimSpace(p.SecurityWarning) == "" &&
		!strings.EqualFold(strings.TrimSpace(p.RiskLevel), "L3")
}

type PromptResolution struct {
	PromptID              string              `json:"prompt_id"`
	SessionID             string              `json:"session_id,omitempty"`
	Decision              string              `json:"decision"`
	Scope                 PromptScope         `json:"scope,omitempty"`
	OptionID              string              `json:"option_id,omitempty"`
	Feedback              string              `json:"feedback,omitempty"`
	Answers               map[string][]string `json:"answers,omitempty"`
	CustomAnswers         map[string]string   `json:"custom_answers,omitempty"`
	FormResponse          map[string]any      `json:"form_response,omitempty"`
	UpdatedInput          json.RawMessage     `json:"updated_input,omitempty"`
	AutoApproved          bool                `json:"auto_approved,omitempty"`
	Cascaded              bool                `json:"cascaded,omitempty"`
	RuleID                string              `json:"rule_id,omitempty"`
	AutoApprovedPromptIDs []string            `json:"auto_approved_prompt_ids,omitempty"`
	CascadedPromptIDs     []string            `json:"cascaded_prompt_ids,omitempty"`
}

type PromptResolveRequest struct {
	SessionID     string              `json:"session_id,omitempty"`
	PromptID      string              `json:"prompt_id"`
	Decision      string              `json:"decision"`
	Scope         PromptScope         `json:"scope,omitempty"`
	OptionID      string              `json:"option_id,omitempty"`
	Feedback      string              `json:"feedback,omitempty"`
	Answers       map[string][]string `json:"answers,omitempty"`
	CustomAnswers map[string]string   `json:"custom_answers,omitempty"`
	FormResponse  map[string]any      `json:"form_response,omitempty"`
	UpdatedInput  json.RawMessage     `json:"updated_input,omitempty"`
}

type PermissionRule struct {
	ID            string    `json:"id"`
	ProjectKey    string    `json:"project_key"`
	ToolName      string    `json:"tool_name"`
	ActionPattern string    `json:"action_pattern"`
	Scope         string    `json:"scope"`
	CreatedAt     time.Time `json:"created_at"`
}

type promptOutcome struct {
	decision adapters.InboundDecision
	settled  PendingPrompt
}

type promptEntry struct {
	prompt PendingPrompt
	ch     chan promptOutcome
}

// PromptRegistry manages blocking interactive prompts, rejection cascades,
// scoped permission rules, and bounded terminal retention without holding locks across SQLite I/O.
type PromptRegistry struct {
	db          *sql.DB
	nowFn       func() time.Time
	retention   time.Duration
	maxTerminal int

	schemaMu    sync.Mutex
	schemaReady bool

	mu             sync.Mutex
	closed         bool
	closedSessions map[string]struct{}
	sessionGen     map[string]uint64
	pending        map[string]*promptEntry
	inFlight       map[string]*promptEntry
	terminal       map[string]*PendingPrompt
	terminalOrder  []string
	sessionRules   map[string][]PermissionRule
}

// NewPromptRegistry constructs a PromptRegistry optionally backed by db for project permission rules.
func NewPromptRegistry(db *sql.DB) *PromptRegistry {
	return &PromptRegistry{
		db:             db,
		nowFn:          func() time.Time { return time.Now().UTC() },
		retention:      DefaultPromptRetention,
		maxTerminal:    MaxRetainedTerminalPrompts,
		closedSessions: make(map[string]struct{}),
		sessionGen:     make(map[string]uint64),
		pending:        make(map[string]*promptEntry),
		inFlight:       make(map[string]*promptEntry),
		terminal:       make(map[string]*PendingPrompt),
		sessionRules:   make(map[string][]PermissionRule),
	}
}

// SetClock overrides the clock used for prompt timestamps and terminal retention eviction.
func (r *PromptRegistry) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.nowFn = fn
	r.mu.Unlock()
}

func (r *PromptRegistry) prepareOrRegister(
	prompt PendingPrompt, insert, checkGen bool, expectedGen uint64,
) (PendingPrompt, *promptEntry, error) {
	if strings.TrimSpace(prompt.SessionID) == "" {
		return PendingPrompt{}, nil, fmt.Errorf("%w: session_id is required", ErrInvalidPrompt)
	}
	if prompt.Kind == "" {
		prompt.Kind = PromptKindApproval
	}
	if len(prompt.Questions) > 0 {
		if err := ValidateQuestions(prompt.Questions); err != nil {
			return PendingPrompt{}, nil, err
		}
	}
	if strings.TrimSpace(prompt.PromptID) == "" {
		prompt.PromptID = newChatID("prm")
	}
	prompt.ProjectKey = NormalizeProjectKey(prompt.ProjectKey)
	prompt.Status = PromptStatusPending
	if prompt.CreatedAt.IsZero() {
		prompt.CreatedAt = r.nowFn()
	}
	prepared := clonePendingPrompt(prompt)

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return PendingPrompt{}, nil, context.Canceled
	}
	if _, sessClosed := r.closedSessions[prepared.SessionID]; sessClosed {
		return PendingPrompt{}, nil, ErrSessionClosed
	}
	if checkGen && r.sessionGen[prepared.SessionID] != expectedGen {
		return PendingPrompt{}, nil, context.Canceled
	}
	r.pruneTerminalLocked(r.nowFn())
	if _, dup := r.pending[prepared.PromptID]; dup {
		return PendingPrompt{}, nil, fmt.Errorf("%w: duplicate prompt_id %q", ErrInvalidPrompt, prepared.PromptID)
	}
	if _, dup := r.inFlight[prepared.PromptID]; dup {
		return PendingPrompt{}, nil, fmt.Errorf("%w: duplicate prompt_id %q", ErrInvalidPrompt, prepared.PromptID)
	}
	if _, dup := r.terminal[prepared.PromptID]; dup {
		return PendingPrompt{}, nil, fmt.Errorf("%w: duplicate prompt_id %q", ErrInvalidPrompt, prepared.PromptID)
	}
	if !insert {
		return prepared, nil, nil
	}
	entry := &promptEntry{prompt: prepared, ch: make(chan promptOutcome, 1)}
	r.pending[prepared.PromptID] = entry
	return clonePendingPrompt(prepared), entry, nil
}

// Prepare validates prompt, normalizes its project key, assigns defaults, and checks openness without exposing it in pending.
func (r *PromptRegistry) Prepare(prompt PendingPrompt) (PendingPrompt, error) {
	p, _, err := r.prepareOrRegister(prompt, false, false, 0)
	return p, err
}

// Register validates and inserts a PendingPrompt into pending so it can be listed and resolved before Wait blocks.
func (r *PromptRegistry) Register(prompt PendingPrompt) (PendingPrompt, *promptEntry, error) {
	return r.prepareOrRegister(prompt, true, false, 0)
}

func (r *PromptRegistry) sessionGeneration(sessionID string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionGen[strings.TrimSpace(sessionID)]
}

func (r *PromptRegistry) registerAtGen(prompt PendingPrompt, expectedGen uint64) (PendingPrompt, *promptEntry, error) {
	return r.prepareOrRegister(prompt, true, true, expectedGen)
}

// Wait blocks until entry is settled by Resolve/Cancel/Close or ctx expires; the third return value is true when ctx settled it.
func (r *PromptRegistry) Wait(ctx context.Context, entry *promptEntry) (adapters.InboundDecision, PendingPrompt, bool, error) {
	if entry == nil {
		return adapters.InboundDecision{Cancel: true}, PendingPrompt{}, false, ErrPromptNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case out := <-entry.ch:
		return out.decision, out.settled, false, nil
	case <-ctx.Done():
		settled, won := r.cancelEntryOnCtxDone(entry.prompt.PromptID, ctx.Err())
		if !won {
			select {
			case out := <-entry.ch:
				return out.decision, out.settled, false, nil
			default:
			}
		}
		return adapters.InboundDecision{Cancel: true, Reason: "prompt cancelled"}, settled, won, ctx.Err()
	}
}

// Await registers prompt and blocks until it is resolved, cancelled, or ctx ends.
func (r *PromptRegistry) Await(ctx context.Context, prompt PendingPrompt) (adapters.InboundDecision, error) {
	_, entry, err := r.Register(prompt)
	if err != nil {
		return adapters.InboundDecision{Cancel: true}, err
	}
	dec, _, _, err := r.Wait(ctx, entry)
	return dec, err
}

// Resolve settles a pending prompt with rejection cascading and scoped permission
// rules, returning all newly settled prompts.
func (r *PromptRegistry) Resolve(ctx context.Context, req PromptResolveRequest) (PromptResolution, []PendingPrompt, error) {
	promptID := strings.TrimSpace(req.PromptID)
	if promptID == "" {
		return PromptResolution{}, nil, fmt.Errorf("%w: prompt_id is required", ErrInvalidArgument)
	}
	decision, err := normalizePromptDecision(req.Decision)
	if err != nil {
		return PromptResolution{}, nil, err
	}
	scope, err := normalizePromptScope(req.Scope)
	if err != nil {
		return PromptResolution{}, nil, err
	}
	feedback := strings.TrimSpace(req.Feedback)

	r.mu.Lock()
	now := r.nowFn()
	r.pruneTerminalLocked(now)
	entry, err := r.lookupPendingLocked(promptID, req.SessionID)
	if err != nil {
		r.mu.Unlock()
		return PromptResolution{}, nil, err
	}
	if decision == "approve" {
		if err := ValidatePromptAnswer(entry.prompt, req); err != nil {
			r.mu.Unlock()
			return PromptResolution{}, nil, err
		}
	}

	var savedRule PermissionRule
	hasSavedRule := false
	needsProjectRule := decision == "approve" && scope == PromptScopeProject && entry.prompt.CanAutoApprove() && r.db != nil
	if needsProjectRule {
		projectKey, toolKey := NormalizeProjectKey(entry.prompt.ProjectKey), normalizeToolKey(entry.prompt.ToolName)
		if projectKey != "" && toolKey != "" {
			actionPattern := entry.prompt.ActionPattern
			sid := entry.prompt.SessionID
			startGen := r.sessionGen[sid]
			delete(r.pending, promptID)
			r.inFlight[promptID] = entry
			r.mu.Unlock()

			rule, inserted, rerr := r.addProjectRule(ctx, projectKey, toolKey, actionPattern)

			now = r.nowFn()
			r.mu.Lock()
			delete(r.inFlight, promptID)
			r.pruneTerminalLocked(now)
			if r.closed {
				r.cancelEntryLocked(entry, "registry closed", false, now)
				r.mu.Unlock()
				if inserted {
					r.deleteProjectRuleBackground(rule.ID)
				}
				if rerr != nil {
					return PromptResolution{}, nil, rerr
				}
				return PromptResolution{}, nil, ErrPromptSettled
			}
			if _, sessClosed := r.closedSessions[sid]; sessClosed {
				r.cancelEntryLocked(entry, "session closed", false, now)
				r.mu.Unlock()
				if inserted {
					r.deleteProjectRuleBackground(rule.ID)
				}
				if rerr != nil {
					return PromptResolution{}, nil, rerr
				}
				return PromptResolution{}, nil, ErrSessionClosed
			}
			if r.sessionGen[sid] != startGen {
				cancelled := r.cancelEntryLocked(entry, "session cancelled", false, now)
				r.mu.Unlock()
				if inserted {
					r.deleteProjectRuleBackground(rule.ID)
				}
				if rerr != nil {
					return PromptResolution{}, []PendingPrompt{cancelled}, rerr
				}
				return PromptResolution{}, []PendingPrompt{cancelled}, ErrPromptSettled
			}
			if rerr != nil {
				r.pending[promptID] = entry
				r.mu.Unlock()
				if inserted {
					r.deleteProjectRuleBackground(rule.ID)
				}
				return PromptResolution{}, nil, rerr
			}
			savedRule, hasSavedRule = rule, true
		}
	}
	defer r.mu.Unlock()

	if decision == "approve" && scope == PromptScopeSession && entry.prompt.CanAutoApprove() {
		if toolKey := normalizeToolKey(entry.prompt.ToolName); toolKey != "" {
			savedRule = r.addSessionRuleLocked(entry.prompt.SessionID, entry.prompt.ProjectKey, toolKey, entry.prompt.ActionPattern, now)
			hasSavedRule = true
		}
	}

	res := buildResolutionRecord(entry.prompt, decision, scope, feedback, req, savedRule.ID)
	inboundDec := decisionFromResolution(entry.prompt, decision, scope, feedback, req)
	settled := []PendingPrompt{r.settleEntryLocked(entry, statusForDecision(decision), res, inboundDec, now)}

	if decision == "reject" && feedback == "" {
		res.CascadedPromptIDs, settled = r.cascadeRejectSiblingsLocked(entry.prompt, settled, now)
	}
	if hasSavedRule && (scope == PromptScopeSession || scope == PromptScopeProject) {
		res.AutoApprovedPromptIDs, settled = r.autoApproveSiblingsLocked(entry.prompt, scope, savedRule, settled, now)
	}
	if len(res.CascadedPromptIDs) > 0 || len(res.AutoApprovedPromptIDs) > 0 {
		if term := r.terminal[promptID]; term != nil && term.Resolution != nil {
			term.Resolution.CascadedPromptIDs = slices.Clone(res.CascadedPromptIDs)
			term.Resolution.AutoApprovedPromptIDs = slices.Clone(res.AutoApprovedPromptIDs)
			settled[0] = clonePendingPrompt(*term)
		}
	}
	return res, settled, nil
}

func (r *PromptRegistry) cascadeRejectSiblingsLocked(target PendingPrompt, settled []PendingPrompt, now time.Time) ([]string, []PendingPrompt) {
	var ids []string
	for _, sib := range r.sortedPendingLocked() {
		if sib.prompt.SessionID == target.SessionID && sib.prompt.TurnItemID == target.TurnItemID {
			settled = append(settled, r.cancelEntryLocked(sib, "sibling prompt rejected", true, now))
			ids = append(ids, sib.prompt.PromptID)
		}
	}
	return ids, settled
}

func (r *PromptRegistry) autoApproveSiblingsLocked(
	target PendingPrompt, scope PromptScope, rule PermissionRule, settled []PendingPrompt, now time.Time,
) ([]string, []PendingPrompt) {
	var ids []string
	for _, sib := range r.sortedPendingLocked() {
		sameScope := sib.prompt.SessionID == target.SessionID
		if scope == PromptScopeProject && rule.ProjectKey != "" {
			sameScope = sib.prompt.ProjectKey == rule.ProjectKey
		}
		if !sameScope || !ruleMatchesPrompt(rule, sib.prompt) {
			continue
		}
		sibRes := PromptResolution{
			PromptID:     sib.prompt.PromptID,
			SessionID:    sib.prompt.SessionID,
			Decision:     "approve",
			Scope:        scope,
			AutoApproved: true,
			RuleID:       rule.ID,
		}
		sibDec := adapters.InboundDecision{
			Allow:           true,
			AllowForSession: true,
			OptionID:        defaultAllowOptionID(sib.prompt.RawPayload, true),
			Reason:          "auto-approved by saved permission rule",
		}
		settled = append(settled, r.settleEntryLocked(sib, PromptStatusAnswered, sibRes, sibDec, now))
		ids = append(ids, sib.prompt.PromptID)
	}
	return ids, settled
}

// Cancel settles a single pending prompt as cancelled without cascading siblings.
func (r *PromptRegistry) Cancel(sessionID, promptID, reason string) (PendingPrompt, error) {
	id := strings.TrimSpace(promptID)
	if id == "" {
		return PendingPrompt{}, fmt.Errorf("%w: prompt_id is required", ErrInvalidArgument)
	}
	now := r.nowFn()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(now)
	entry, err := r.lookupPendingLocked(id, sessionID)
	if err != nil {
		return PendingPrompt{}, err
	}
	return r.cancelEntryLocked(entry, strings.TrimSpace(reason), false, now), nil
}

func (r *PromptRegistry) CancelSession(sessionID, reason string) []PendingPrompt {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	return r.cancelMatching(sid, reason, false)
}

// CloseSession marks sessionID closed, cancels its pending prompts, and clears session rules atomically.
func (r *PromptRegistry) CloseSession(sessionID, reason string) []PendingPrompt {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	now := r.nowFn()
	msg := strings.TrimSpace(reason)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closedSessions[sid] = struct{}{}
	r.sessionGen[sid]++
	delete(r.sessionRules, sid)
	r.pruneTerminalLocked(now)
	var settled []PendingPrompt
	for _, entry := range r.sortedPendingLocked() {
		if entry.prompt.SessionID == sid {
			settled = append(settled, r.cancelEntryLocked(entry, msg, false, now))
		}
	}
	return settled
}

// ReopenSession clears the closed-session barrier when sessionID is created anew.
func (r *PromptRegistry) ReopenSession(sessionID string) {
	if sid := strings.TrimSpace(sessionID); sid != "" {
		r.mu.Lock()
		delete(r.closedSessions, sid)
		r.mu.Unlock()
	}
}

func (r *PromptRegistry) Close(reason string) []PendingPrompt {
	return r.cancelMatching("", reason, true)
}

func (r *PromptRegistry) cancelMatching(sessionID, reason string, closeReg bool) []PendingPrompt {
	now := r.nowFn()
	msg := strings.TrimSpace(reason)
	r.mu.Lock()
	defer r.mu.Unlock()
	if closeReg {
		r.closed = true
	}
	if sessionID != "" {
		r.sessionGen[sessionID]++
	}
	r.pruneTerminalLocked(now)
	var settled []PendingPrompt
	for _, entry := range r.sortedPendingLocked() {
		if sessionID == "" || entry.prompt.SessionID == sessionID {
			settled = append(settled, r.cancelEntryLocked(entry, msg, false, now))
		}
	}
	return settled
}

func (r *PromptRegistry) ListPending(sessionID string) []PendingPrompt {
	sid := strings.TrimSpace(sessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(r.nowFn())
	out := make([]PendingPrompt, 0, len(r.pending))
	for _, entry := range r.sortedPendingLocked() {
		if sid == "" || entry.prompt.SessionID == sid {
			out = append(out, clonePendingPrompt(entry.prompt))
		}
	}
	return out
}

func (r *PromptRegistry) HasPendingForSession(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.pending {
		if entry.prompt.SessionID == sid {
			return true
		}
	}
	return false
}

func (r *PromptRegistry) HasActiveForSession(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.pending {
		if entry.prompt.SessionID == sid {
			return true
		}
	}
	for _, entry := range r.inFlight {
		if entry.prompt.SessionID == sid {
			return true
		}
	}
	return false
}

func (r *PromptRegistry) Get(promptID string) (PendingPrompt, bool) {
	id := strings.TrimSpace(promptID)
	if id == "" {
		return PendingPrompt{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(r.nowFn())
	if entry, ok := r.pending[id]; ok {
		return clonePendingPrompt(entry.prompt), true
	}
	if entry, ok := r.inFlight[id]; ok {
		return clonePendingPrompt(entry.prompt), true
	}
	if term := r.terminal[id]; term != nil {
		return clonePendingPrompt(*term), true
	}
	return PendingPrompt{}, false
}

func (r *PromptRegistry) lookupPendingLocked(promptID, sessionID string) (*promptEntry, error) {
	entry, ok := r.pending[promptID]
	if !ok {
		if _, busy := r.inFlight[promptID]; busy {
			return nil, ErrPromptSettled
		}
		if _, isTerm := r.terminal[promptID]; isTerm {
			return nil, ErrPromptSettled
		}
		return nil, ErrPromptNotFound
	}
	if sid := strings.TrimSpace(sessionID); sid != "" && entry.prompt.SessionID != sid {
		return nil, fmt.Errorf("%w: prompt does not belong to session", ErrPromptNotFound)
	}
	return entry, nil
}

func (r *PromptRegistry) cancelEntryLocked(entry *promptEntry, reason string, cascaded bool, now time.Time) PendingPrompt {
	res := PromptResolution{
		PromptID:  entry.prompt.PromptID,
		SessionID: entry.prompt.SessionID,
		Decision:  "cancel",
		Feedback:  reason,
		Cascaded:  cascaded,
	}
	return r.settleEntryLocked(entry, PromptStatusCancelled, res, adapters.InboundDecision{Cancel: true, Reason: reason}, now)
}

func (r *PromptRegistry) cancelEntryOnCtxDone(promptID string, cause error) (PendingPrompt, bool) {
	now := r.nowFn()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(now)
	entry, ok := r.pending[promptID]
	if !ok {
		if term := r.terminal[promptID]; term != nil {
			return clonePendingPrompt(*term), false
		}
		return PendingPrompt{}, false
	}
	reason := "request cancelled"
	if cause != nil {
		reason = cause.Error()
	}
	return r.cancelEntryLocked(entry, reason, false, now), true
}

func (r *PromptRegistry) settleEntryLocked(
	entry *promptEntry, status PromptStatus, res PromptResolution, dec adapters.InboundDecision, now time.Time,
) PendingPrompt {
	delete(r.pending, entry.prompt.PromptID)
	settledAt := now
	resCopy := clonePromptResolution(res)
	entry.prompt.Status = status
	entry.prompt.SettledAt = &settledAt
	entry.prompt.Resolution = &resCopy

	snap := clonePendingPrompt(entry.prompt)
	cp := clonePendingPrompt(snap)
	if _, exists := r.terminal[cp.PromptID]; !exists {
		r.terminalOrder = append(r.terminalOrder, cp.PromptID)
	}
	r.terminal[cp.PromptID] = &cp
	r.pruneTerminalLocked(now)

	select {
	case entry.ch <- promptOutcome{decision: dec, settled: snap}:
	default:
	}
	return snap
}

func (r *PromptRegistry) pruneTerminalLocked(now time.Time) {
	keep := r.terminalOrder[:0]
	for _, id := range r.terminalOrder {
		p := r.terminal[id]
		if p == nil {
			continue
		}
		if p.SettledAt != nil && now.Sub(*p.SettledAt) > r.retention {
			delete(r.terminal, id)
			continue
		}
		keep = append(keep, id)
	}
	r.terminalOrder = keep
	for len(r.terminalOrder) > r.maxTerminal {
		delete(r.terminal, r.terminalOrder[0])
		r.terminalOrder = r.terminalOrder[1:]
	}
}

func (r *PromptRegistry) sortedPendingLocked() []*promptEntry {
	entries := make([]*promptEntry, 0, len(r.pending))
	for _, entry := range r.pending {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b *promptEntry) int {
		if c := a.prompt.CreatedAt.Compare(b.prompt.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.prompt.PromptID, b.prompt.PromptID)
	})
	return entries
}

// ListPrompts returns pending prompts for sessionID (or all live sessions if empty) without cold-booting idle sessions.
func (s *Service) ListPrompts(_ context.Context, sessionID string) ([]PendingPrompt, error) {
	if s == nil || s.prompts == nil {
		return []PendingPrompt{}, nil
	}
	id := strings.TrimSpace(sessionID)
	if id != "" {
		s.liveMu.Lock()
		live := s.liveSessions[id]
		s.liveMu.Unlock()
		if (live == nil || live.session == nil) && !s.prompts.HasPendingForSession(id) {
			return []PendingPrompt{}, nil
		}
	}
	return s.prompts.ListPending(id), nil
}

func (s *Service) GetPrompt(_ context.Context, promptID string) (PendingPrompt, error) {
	if s == nil || s.prompts == nil {
		return PendingPrompt{}, ErrPromptNotFound
	}
	p, ok := s.prompts.Get(promptID)
	if !ok {
		return PendingPrompt{}, ErrPromptNotFound
	}
	return p, nil
}

func (s *Service) ResolvePrompt(ctx context.Context, req PromptResolveRequest) (PromptResolution, error) {
	if s == nil || s.prompts == nil {
		return PromptResolution{}, ErrPromptNotFound
	}
	res, settled, err := s.prompts.Resolve(ctx, req)
	if len(settled) > 0 {
		s.recordSettledPrompts(ctx, settled)
		for _, p := range settled {
			s.maybeReleaseSessionOwnership(ctx, p.SessionID)
		}
	}
	if err != nil {
		return PromptResolution{}, err
	}
	return res, nil
}

func (s *Service) CancelPrompt(ctx context.Context, sessionID, promptID, reason string) (PendingPrompt, error) {
	if s == nil || s.prompts == nil {
		return PendingPrompt{}, ErrPromptNotFound
	}
	if err := ctx.Err(); err != nil {
		return PendingPrompt{}, err
	}
	settled, err := s.prompts.Cancel(sessionID, promptID, reason)
	if err != nil {
		return PendingPrompt{}, err
	}
	s.recordSettledPrompts(ctx, []PendingPrompt{settled})
	s.maybeReleaseSessionOwnership(ctx, settled.SessionID)
	return settled, nil
}

func (s *Service) ListPermissionRules(ctx context.Context, projectKey string) ([]PermissionRule, error) {
	if s == nil || s.prompts == nil {
		return []PermissionRule{}, nil
	}
	return s.prompts.ListProjectRules(ctx, projectKey)
}

func (s *Service) RevokePermissionRule(ctx context.Context, ruleID string) error {
	if s == nil || s.prompts == nil {
		return ErrPermissionRuleNotFound
	}
	return s.prompts.RevokeRule(ctx, ruleID)
}

func (s *Service) handleLiveInboundRequest(
	reqCtx context.Context,
	sessionID, fallbackEpoch, providerKind, projectKey string,
	liveEntry *liveSessionEntry,
	req adapters.InboundRequest,
) (adapters.InboundDecision, error) {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	if reqCtx.Err() != nil || s.isSessionClosed(sessionID) {
		return adapters.InboundDecision{Cancel: true, Reason: "session closed"}, reqCtx.Err()
	}
	sessCtx, turn, ok := s.acquireLiveEventTarget(sessionID, fallbackEpoch, liveEntry)
	if !ok {
		return adapters.InboundDecision{Cancel: true, Reason: "session detached"}, context.Canceled
	}
	waitCtx, waitCancel := context.WithCancel(reqCtx)
	defer waitCancel()
	stop := context.AfterFunc(sessCtx, waitCancel)
	defer stop()

	startGen := s.prompts.sessionGeneration(sessionID)
	turn.mu.Lock()
	tid, epoch, startClearGen := turn.turnID, turn.epoch, turn.clearGen
	turn.mu.Unlock()

	prompt := buildPromptFromInboundRequest(sessionID, epoch, tid, projectKey, req)
	prompt.clearGen = startClearGen
	if prompt.CanAutoApprove() {
		curPerm := s.currentLivePermissionMode(waitCtx, sessionID, providerKind)
		if curPerm == adapters.PermissionFullAccess || curPerm == adapters.PermissionOwn {
			return adapters.InboundDecision{
				Allow: true, OptionID: defaultAllowOptionID(req.Payload, false), Reason: "governed by session permission mode",
			}, nil
		}
		if rule, matched, err := s.prompts.MatchRule(waitCtx, sessionID, projectKey, prompt); err == nil && matched {
			return adapters.InboundDecision{
				Allow: true, AllowForSession: true,
				OptionID: defaultAllowOptionID(req.Payload, true), Reason: "allowed by saved permission rule " + rule.ID,
			}, nil
		}
	}

	prepared, err := s.prompts.Prepare(prompt)
	if err != nil {
		return adapters.InboundDecision{Cancel: true, Reason: err.Error()}, err
	}
	if waitCtx.Err() != nil || s.isSessionClosed(sessionID) ||
		s.sessionClearGen(sessionID) != startClearGen ||
		s.prompts.sessionGeneration(sessionID) != startGen || s.getSessionLiveCtx(sessionID, liveEntry) == nil {
		return adapters.InboundDecision{Cancel: true, Reason: "session stopped"}, context.Canceled
	}
	s.persistAndEmitPromptAtClearGen(waitCtx, prepared, true, startClearGen)
	if waitCtx.Err() != nil || s.isSessionClosed(sessionID) ||
		s.sessionClearGen(sessionID) != startClearGen || s.getSessionLiveCtx(sessionID, liveEntry) == nil {
		if !s.isSessionClosed(sessionID) {
			s.cancelPersistedPrompt(prepared, "session stopped", startClearGen)
		}
		err := waitCtx.Err()
		if err == nil {
			err = context.Canceled
		}
		return adapters.InboundDecision{Cancel: true, Reason: "session closed"}, err
	}

	_, entry, err := s.prompts.registerAtGen(prepared, startGen)
	if err != nil {
		if !errors.Is(err, ErrSessionClosed) && !s.isSessionClosed(sessionID) {
			s.cancelPersistedPrompt(prepared, err.Error(), startClearGen)
		}
		return adapters.InboundDecision{Cancel: true, Reason: err.Error()}, err
	}
	if s.getSessionLiveCtx(sessionID, liveEntry) == nil {
		waitCancel()
	}
	s.claimSessionOwnership(waitCtx, sessionID, "")
	dec, settled, settledByCtx, waitErr := s.prompts.Wait(waitCtx, entry)
	if settledByCtx {
		s.recordSettledPromptsTimeoutAtClearGen(startClearGen, settled)
	}
	s.maybeReleaseSessionOwnership(context.Background(), sessionID)
	return dec, waitErr
}

func (s *Service) cancelPersistedPrompt(p PendingPrompt, reason string, expectedClearGen uint64) {
	if s == nil || s.db == nil || strings.TrimSpace(p.PromptID) == "" {
		return
	}
	now := s.prompts.nowFn()
	p.Status = PromptStatusCancelled
	p.SettledAt = &now
	p.Resolution = &PromptResolution{
		PromptID:  p.PromptID,
		SessionID: p.SessionID,
		Decision:  "cancel",
		Feedback:  reason,
	}
	item := promptWireItem(p)
	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.sendMu.Lock()
	var updated int64
	if !s.isSessionClosed(p.SessionID) {
		if res, err := s.db.ExecContext(bgCtx, `
			UPDATE chat_items
			SET lifecycle_state = 'cancelled', payload_json = ?, updated_at = ?
			WHERE session_id = ? AND epoch = ? AND item_id = ? AND lifecycle_state = 'pending'`,
			item.PayloadJSON, chatjournal.FormatTime(now), p.SessionID, p.Epoch, p.PromptID,
		); err == nil {
			updated, _ = res.RowsAffected()
		}
	}
	s.sendMu.Unlock()
	if updated == 0 || s.isSessionClosed(p.SessionID) || s.sessionClearGen(p.SessionID) != expectedClearGen {
		return
	}
	s.emitWireBatchAtClearGen(p.SessionID, p.Epoch, expectedClearGen, []chatjournal.WireItem{item}, s.isTurnRunning(p.SessionID))
}

func (s *Service) recordSettledPrompts(ctx context.Context, settled []PendingPrompt) {
	if len(settled) == 0 {
		return
	}
	recordCtx := ctx
	var cancel context.CancelFunc
	if recordCtx == nil || recordCtx.Err() != nil {
		recordCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	}
	for _, p := range settled {
		if recordCtx.Err() != nil {
			if cancel != nil {
				cancel()
			}
			recordCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
		}
		s.persistAndEmitPromptAtClearGen(recordCtx, p, s.isTurnRunning(p.SessionID), p.clearGen)
	}
}

func (s *Service) recordSettledPromptsTimeoutAtClearGen(expectedClearGen uint64, settled ...PendingPrompt) {
	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.recordSettledPromptsAtClearGen(bgCtx, settled, expectedClearGen)
}

func (s *Service) recordSettledPromptsAtClearGen(ctx context.Context, settled []PendingPrompt, expectedClearGen uint64) {
	for _, p := range settled {
		s.persistAndEmitPromptAtClearGen(ctx, p, s.isTurnRunning(p.SessionID), expectedClearGen)
	}
}

func (s *Service) emitSettledPromptWires(settled []PendingPrompt) {
	for _, p := range settled {
		s.emitWireBatch(p.SessionID, p.Epoch, []chatjournal.WireItem{promptWireItem(p)}, false)
	}
}

func (s *Service) emitSettledPromptWiresAtClearGen(settled []PendingPrompt, expectedClearGen uint64) {
	for _, p := range settled {
		s.emitWireBatchAtClearGen(
			p.SessionID, p.Epoch, expectedClearGen,
			[]chatjournal.WireItem{promptWireItem(p)}, s.isTurnRunning(p.SessionID),
		)
	}
}

func (s *Service) persistAndEmitPromptAtClearGen(
	ctx context.Context, p PendingPrompt, turnRunning bool, expectedClearGen uint64,
) {
	if ctx.Err() != nil || s.isSessionClosed(p.SessionID) || s.sessionClearGen(p.SessionID) != expectedClearGen {
		return
	}
	item := promptWireItem(p)
	if !s.persistItem(ctx, persistItemReq{
		sessionID: p.SessionID, epoch: p.Epoch, itemID: p.PromptID, turnID: p.TurnItemID,
		kind: item.Kind, role: "system", lifecycle: string(p.Status),
		payloadJSON: item.PayloadJSON, checkClearGen: true, expectedClearGen: expectedClearGen,
	}) {
		return
	}
	if ctx.Err() != nil || s.isSessionClosed(p.SessionID) || s.sessionClearGen(p.SessionID) != expectedClearGen {
		return
	}
	pending := s.pendingPromptCount(p.SessionID)
	if p.Status == PromptStatusPending {
		pending++
	}
	s.emitWireEventAtClearGen(p.SessionID, expectedClearGen, chatjournal.WireEvent{
		Type:           chatjournal.WireEventBatch,
		Epoch:          p.Epoch,
		Items:          []chatjournal.WireItem{item},
		TurnRunning:    turnRunning,
		PendingPrompts: pending,
	})
}

func (s *Service) isTurnRunning(sessionID string) bool {
	s.liveMu.Lock()
	turn := s.liveTurns[sessionID]
	s.liveMu.Unlock()
	if turn == nil {
		return false
	}
	turn.mu.Lock()
	running := turn.active && !turn.finished
	turn.mu.Unlock()
	return running
}

func projectKeyForSession(sess chatjournal.Session) string {
	return NormalizeProjectKey(firstNonEmpty(sess.WorkspaceDir, sess.WorkspaceID))
}

func promptWireItem(p PendingPrompt) chatjournal.WireItem {
	kind := chatjournal.ItemKindQuestion
	if p.Kind == PromptKindApproval {
		kind = chatjournal.ItemKindApproval
	}
	text := firstNonEmpty(p.Title, p.Summary, p.CommandPreview, p.ToolName, string(p.Kind))
	b, _ := json.Marshal(struct {
		Text   string        `json:"text,omitempty"`
		Prompt PendingPrompt `json:"prompt"`
	}{Text: text, Prompt: p})
	return chatjournal.WireItem{
		ItemID:         p.PromptID,
		Kind:           kind,
		Role:           "system",
		TurnItemID:     p.TurnItemID,
		LifecycleState: string(p.Status),
		Text:           text,
		ToolName:       p.ToolName,
		PayloadJSON:    string(b),
	}
}
