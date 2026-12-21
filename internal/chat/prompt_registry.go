package chat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

const (
	// DefaultPromptRetention keeps terminal prompts queryable by late pollers.
	DefaultPromptRetention = 10 * time.Minute
	// MaxRetainedTerminalPrompts bounds in-memory terminal prompt history.
	MaxRetainedTerminalPrompts = 256
)

var (
	// ErrPromptNotFound indicates the requested prompt ID does not exist or has expired.
	ErrPromptNotFound = errors.New("chat: prompt not found")
	// ErrPromptSettled indicates the target prompt has already reached a terminal state.
	ErrPromptSettled = errors.New("chat: prompt already settled")
	// ErrInvalidPrompt indicates a malformed prompt or cyclic/backward WhenCondition.
	ErrInvalidPrompt = errors.New("chat: invalid prompt")
	// ErrPermissionRuleNotFound indicates no persisted or session permission rule matched ruleID.
	ErrPermissionRuleNotFound = errors.New("chat: permission rule not found")
)

// PromptKind distinguishes tool approvals, multi-step questions, and structured forms.
type PromptKind string

const (
	PromptKindApproval PromptKind = "approval"
	PromptKindQuestion PromptKind = "question"
	PromptKindForm     PromptKind = "form"
)

// PromptStatus tracks the lifecycle state of a unified interactive prompt.
type PromptStatus string

const (
	PromptStatusPending   PromptStatus = "pending"
	PromptStatusAnswered  PromptStatus = "answered"
	PromptStatusRejected  PromptStatus = "rejected"
	PromptStatusCancelled PromptStatus = "cancelled"
)

// PromptScope controls how long an approval decision applies.
type PromptScope string

const (
	PromptScopeOnce    PromptScope = "once"
	PromptScopeSession PromptScope = "session"
	PromptScopeProject PromptScope = "project"
)

// PromptOption is one selectable choice in a question or form field.
type PromptOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// WhenCondition gates visibility of a question/form field on an earlier field's value.
type WhenCondition struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}

// PromptQuestion defines one step or field inside a question/form prompt.
type PromptQuestion struct {
	ID          string          `json:"id"`
	Header      string          `json:"header,omitempty"`
	Prompt      string          `json:"prompt,omitempty"`
	Type        string          `json:"type,omitempty"`
	Required    bool            `json:"required,omitempty"`
	MultiSelect bool            `json:"multi_select,omitempty"`
	FreeText    bool            `json:"free_text,omitempty"`
	Options     []PromptOption  `json:"options,omitempty"`
	When        []WhenCondition `json:"when,omitempty"`
}

// PendingPrompt represents a live or recently settled interactive approval,
// question, or structured form awaiting or resolved by the user.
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
}

// CanAutoApprove reports whether this prompt may be satisfied automatically by
// session permission mode or a saved session/project rule.
func (p PendingPrompt) CanAutoApprove() bool {
	if p.Kind != PromptKindApproval {
		return false
	}
	if p.RequiresUserInteraction || strings.TrimSpace(p.SecurityWarning) != "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(p.RiskLevel), "L3") {
		return false
	}
	return true
}

// PromptResolution records the settled outcome of an interactive prompt.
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

// PromptResolveRequest carries an operator decision for an active PendingPrompt.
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

// PermissionRule represents a saved session or SQLite project approval rule.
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

// PromptRegistry manages blocking interactive prompts, OpenCode v2 Defect
// Tunnel rejection cascades, scoped permission rules, and bounded terminal
// prompt retention without holding in-memory locks across SQLite I/O.
type PromptRegistry struct {
	db          *sql.DB
	nowFn       func() time.Time
	retention   time.Duration
	maxTerminal int

	schemaMu    sync.Mutex
	schemaReady bool

	mu            sync.Mutex
	closed        bool
	pending       map[string]*promptEntry
	terminal      map[string]*PendingPrompt
	terminalOrder []string
	sessionRules  map[string][]PermissionRule
}

// NewPromptRegistry constructs a PromptRegistry optionally backed by db for
// project-scoped SQLite permission rules.
func NewPromptRegistry(db *sql.DB) *PromptRegistry {
	return &PromptRegistry{
		db:           db,
		nowFn:        func() time.Time { return time.Now().UTC() },
		retention:    DefaultPromptRetention,
		maxTerminal:  MaxRetainedTerminalPrompts,
		pending:      make(map[string]*promptEntry),
		terminal:     make(map[string]*PendingPrompt),
		sessionRules: make(map[string][]PermissionRule),
	}
}

// NormalizeProjectKey canonicalizes workspace root paths and project keys so
// rule storage and lookups match consistently across slashes and Windows case.
func NormalizeProjectKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	isWinDrive := len(s) >= 2 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':'
	isUNC := strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//")
	if isWinDrive || isUNC {
		s = strings.ReplaceAll(s, `\`, "/")
		prefix := ""
		if strings.HasPrefix(s, "//") {
			prefix = "//"
			s = strings.TrimLeft(s, "/")
		}
		cleaned := filepath.ToSlash(filepath.Clean(s))
		if prefix != "" {
			cleaned = prefix + strings.TrimLeft(cleaned, "/")
		}
		cleaned = strings.ToLower(cleaned)
		if len(cleaned) > 3 {
			cleaned = strings.TrimRight(cleaned, "/")
		}
		return cleaned
	}
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s
}

// ValidateQuestions checks that question IDs are non-empty and unique, and that
// every WhenCondition strictly references an earlier question (acyclic and
// forward-only) with a valid operator ("eq" or "neq").
func ValidateQuestions(questions []PromptQuestion) error {
	seen := make(map[string]bool, len(questions))
	earlier := make(map[string]PromptQuestion, len(questions))
	for _, q := range questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			return fmt.Errorf("%w: question id is required", ErrInvalidPrompt)
		}
		if seen[id] {
			return fmt.Errorf("%w: duplicate question id %q", ErrInvalidPrompt, id)
		}
		for _, cond := range q.When {
			key := strings.TrimSpace(cond.Key)
			if key == "" {
				return fmt.Errorf("%w: when condition key is required on %q", ErrInvalidPrompt, id)
			}
			target, ok := earlier[key]
			if !ok {
				return fmt.Errorf("%w: when condition on %q must reference an earlier question, got %q",
					ErrInvalidPrompt, id, key)
			}
			if cond.Op != "eq" && cond.Op != "neq" {
				return fmt.Errorf("%w: invalid when op %q on %q", ErrInvalidPrompt, cond.Op, id)
			}
			if len(target.Options) > 0 && !target.FreeText {
				if sval, ok := cond.Value.(string); ok && !questionHasOption(target, sval) {
					return fmt.Errorf("%w: when value %q is not an option on %q", ErrInvalidPrompt, sval, key)
				}
			}
		}
		seen[id] = true
		earlier[id] = q
	}
	return nil
}

// EvaluateWhen reports whether q is active given answers collected so far.
// Unanswered referenced fields evaluate false for both "eq" and "neq".
func EvaluateWhen(
	q PromptQuestion,
	answers map[string][]string,
	custom map[string]string,
	formResp map[string]any,
) bool {
	if len(q.When) == 0 {
		return true
	}
	for _, cond := range q.When {
		vals, present := collectQuestionAnswer(cond.Key, answers, custom, formResp)
		if !present {
			return false
		}
		hit := slices.ContainsFunc(vals, func(v any) bool {
			return whenValueEqual(v, cond.Value)
		})
		if cond.Op == "eq" && !hit {
			return false
		}
		if cond.Op == "neq" && hit {
			return false
		}
	}
	return true
}

// ValidatePromptAnswer checks required active fields and closed option lists
// for a question/form resolution.
func ValidatePromptAnswer(prompt PendingPrompt, req PromptResolveRequest) error {
	if len(prompt.Questions) == 0 {
		return nil
	}
	for _, q := range prompt.Questions {
		active := EvaluateWhen(q, req.Answers, req.CustomAnswers, req.FormResponse)
		vals, present := collectQuestionAnswer(q.ID, req.Answers, req.CustomAnswers, req.FormResponse)
		if !active {
			if present {
				return fmt.Errorf("%w: question %q is inactive due to when condition", ErrInvalidArgument, q.ID)
			}
			continue
		}
		if !present {
			if q.Required {
				return fmt.Errorf("%w: missing required question %q", ErrInvalidArgument, q.ID)
			}
			continue
		}
		if len(q.Options) > 0 && !q.FreeText {
			for _, v := range vals {
				if s, ok := v.(string); ok && !questionHasOption(q, s) {
					return fmt.Errorf("%w: invalid option %q for question %q", ErrInvalidArgument, s, q.ID)
				}
			}
		}
	}
	return nil
}

// Prepare validates prompt, normalizes its project key, assigns defaults, and
// checks that the registry is still open without exposing it in pending yet.
func (r *PromptRegistry) Prepare(prompt PendingPrompt) (PendingPrompt, error) {
	if strings.TrimSpace(prompt.SessionID) == "" {
		return PendingPrompt{}, fmt.Errorf("%w: session_id is required", ErrInvalidPrompt)
	}
	if prompt.Kind == "" {
		prompt.Kind = PromptKindApproval
	}
	if len(prompt.Questions) > 0 {
		if err := ValidateQuestions(prompt.Questions); err != nil {
			return PendingPrompt{}, err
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

	r.mu.Lock()
	closed := r.closed
	_, dup := r.pending[prompt.PromptID]
	r.mu.Unlock()
	if closed {
		return PendingPrompt{}, context.Canceled
	}
	if dup {
		return PendingPrompt{}, fmt.Errorf("%w: duplicate prompt_id %q", ErrInvalidPrompt, prompt.PromptID)
	}
	return clonePendingPrompt(prompt), nil
}

// Register validates and inserts a PendingPrompt into the pending table so it
// can be listed and resolved before Wait blocks.
func (r *PromptRegistry) Register(prompt PendingPrompt) (PendingPrompt, *promptEntry, error) {
	prepared, err := r.Prepare(prompt)
	if err != nil {
		return PendingPrompt{}, nil, err
	}
	entry := &promptEntry{
		prompt: clonePendingPrompt(prepared),
		ch:     make(chan promptOutcome, 1),
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return PendingPrompt{}, nil, context.Canceled
	}
	if _, exists := r.pending[prepared.PromptID]; exists {
		return PendingPrompt{}, nil, fmt.Errorf("%w: duplicate prompt_id %q", ErrInvalidPrompt, prepared.PromptID)
	}
	r.pending[prepared.PromptID] = entry
	return clonePendingPrompt(entry.prompt), entry, nil
}

// Wait blocks until entry is settled by Resolve/Cancel/Close or ctx expires.
// The third return value is true only when ctx.Done() itself settled the entry.
func (r *PromptRegistry) Wait(
	ctx context.Context,
	entry *promptEntry,
) (adapters.InboundDecision, PendingPrompt, bool, error) {
	if entry == nil {
		return adapters.InboundDecision{Allow: false, Cancel: true}, PendingPrompt{}, false, ErrPromptNotFound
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
		return adapters.InboundDecision{
			Allow:  false,
			Cancel: true,
			Reason: "prompt cancelled",
		}, settled, won, ctx.Err()
	}
}

// Await registers prompt and blocks until it is resolved, cancelled, or ctx ends.
func (r *PromptRegistry) Await(ctx context.Context, prompt PendingPrompt) (adapters.InboundDecision, error) {
	_, entry, err := r.Register(prompt)
	if err != nil {
		return adapters.InboundDecision{Allow: false, Cancel: true}, err
	}
	dec, _, _, err := r.Wait(ctx, entry)
	return dec, err
}

// Resolve settles a pending prompt according to OpenCode v2 Defect Tunnel and
// scoped permission rules, returning the resolution plus all newly settled
// prompts (including cascaded or auto-approved siblings).
func (r *PromptRegistry) Resolve(
	ctx context.Context,
	req PromptResolveRequest,
) (PromptResolution, []PendingPrompt, error) {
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
	r.pruneTerminalLocked(r.nowFn())
	entry, ok := r.pending[promptID]
	if !ok {
		_, isTerm := r.terminal[promptID]
		r.mu.Unlock()
		if isTerm {
			return PromptResolution{}, nil, ErrPromptSettled
		}
		return PromptResolution{}, nil, ErrPromptNotFound
	}
	if sessID := strings.TrimSpace(req.SessionID); sessID != "" && entry.prompt.SessionID != sessID {
		r.mu.Unlock()
		return PromptResolution{}, nil, fmt.Errorf("%w: prompt does not belong to session", ErrPromptNotFound)
	}
	targetSnap := clonePendingPrompt(entry.prompt)
	r.mu.Unlock()

	if decision == "approve" {
		if err := ValidatePromptAnswer(targetSnap, req); err != nil {
			return PromptResolution{}, nil, err
		}
	}

	var savedRule PermissionRule
	hasSavedRule := false
	if decision == "approve" && scope == PromptScopeProject && targetSnap.CanAutoApprove() {
		projectKey := NormalizeProjectKey(targetSnap.ProjectKey)
		toolKey := normalizeToolKey(targetSnap.ToolName)
		if projectKey != "" && toolKey != "" && r.db != nil {
			rule, rerr := r.addProjectRule(ctx, projectKey, toolKey, targetSnap.ActionPattern)
			if rerr != nil {
				return PromptResolution{}, nil, rerr
			}
			savedRule = rule
			hasSavedRule = true
		}
	}

	now := r.nowFn()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(now)

	entry, ok = r.pending[promptID]
	if !ok {
		if _, isTerm := r.terminal[promptID]; isTerm {
			return PromptResolution{}, nil, ErrPromptSettled
		}
		return PromptResolution{}, nil, ErrPromptNotFound
	}

	if decision == "approve" && scope == PromptScopeSession && entry.prompt.CanAutoApprove() {
		if toolKey := normalizeToolKey(entry.prompt.ToolName); toolKey != "" {
			savedRule = r.addSessionRuleLocked(
				entry.prompt.SessionID,
				entry.prompt.ProjectKey,
				toolKey,
				entry.prompt.ActionPattern,
				now,
			)
			hasSavedRule = true
		}
	}

	res := buildResolutionRecord(entry.prompt, decision, scope, feedback, req, savedRule.ID)
	inboundDec := decisionFromResolution(entry.prompt, decision, scope, feedback, req)
	status := statusForDecision(decision)
	settledTarget := r.settleEntryLocked(entry, status, res, inboundDec, now)
	settled := []PendingPrompt{settledTarget}

	if decision == "reject" && feedback == "" {
		cascadedIDs := make([]string, 0)
		for _, sib := range r.sortedPendingLocked() {
			if sib.prompt.SessionID != entry.prompt.SessionID ||
				sib.prompt.TurnItemID != entry.prompt.TurnItemID {
				continue
			}
			sibRes := PromptResolution{
				PromptID:  sib.prompt.PromptID,
				SessionID: sib.prompt.SessionID,
				Decision:  "cancel",
				Feedback:  "sibling prompt rejected",
				Cascaded:  true,
			}
			sibDec := adapters.InboundDecision{
				Allow:  false,
				Cancel: true,
				Reason: "sibling prompt rejected",
			}
			settled = append(settled, r.settleEntryLocked(sib, PromptStatusCancelled, sibRes, sibDec, now))
			cascadedIDs = append(cascadedIDs, sib.prompt.PromptID)
		}
		if len(cascadedIDs) > 0 {
			res.CascadedPromptIDs = cascadedIDs
			if term := r.terminal[promptID]; term != nil && term.Resolution != nil {
				term.Resolution.CascadedPromptIDs = slices.Clone(cascadedIDs)
				settled[0] = clonePendingPrompt(*term)
			}
		}
	}

	if hasSavedRule && (scope == PromptScopeSession || scope == PromptScopeProject) {
		autoIDs := make([]string, 0)
		for _, sib := range r.sortedPendingLocked() {
			if !sib.prompt.CanAutoApprove() {
				continue
			}
			if scope == PromptScopeSession {
				if sib.prompt.SessionID != entry.prompt.SessionID {
					continue
				}
			} else {
				if savedRule.ProjectKey != "" {
					if sib.prompt.ProjectKey != savedRule.ProjectKey {
						continue
					}
				} else if sib.prompt.SessionID != entry.prompt.SessionID {
					continue
				}
			}
			if !ruleMatchesPrompt(savedRule, sib.prompt) {
				continue
			}
			sibRes := PromptResolution{
				PromptID:     sib.prompt.PromptID,
				SessionID:    sib.prompt.SessionID,
				Decision:     "approve",
				Scope:        scope,
				AutoApproved: true,
				RuleID:       savedRule.ID,
			}
			sibDec := adapters.InboundDecision{
				Allow:           true,
				AllowForSession: true,
				OptionID:        defaultAllowOptionID(sib.prompt.RawPayload, true),
				Reason:          "auto-approved by saved permission rule",
			}
			settled = append(settled, r.settleEntryLocked(sib, PromptStatusAnswered, sibRes, sibDec, now))
			autoIDs = append(autoIDs, sib.prompt.PromptID)
		}
		if len(autoIDs) > 0 {
			res.AutoApprovedPromptIDs = autoIDs
			if term := r.terminal[promptID]; term != nil && term.Resolution != nil {
				term.Resolution.AutoApprovedPromptIDs = slices.Clone(autoIDs)
				settled[0] = clonePendingPrompt(*term)
			}
		}
	}

	return res, settled, nil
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

	entry, ok := r.pending[id]
	if !ok {
		if _, isTerm := r.terminal[id]; isTerm {
			return PendingPrompt{}, ErrPromptSettled
		}
		return PendingPrompt{}, ErrPromptNotFound
	}
	if sid := strings.TrimSpace(sessionID); sid != "" && entry.prompt.SessionID != sid {
		return PendingPrompt{}, ErrPromptNotFound
	}
	msg := strings.TrimSpace(reason)
	res := PromptResolution{
		PromptID:  entry.prompt.PromptID,
		SessionID: entry.prompt.SessionID,
		Decision:  "cancel",
		Feedback:  msg,
	}
	dec := adapters.InboundDecision{Allow: false, Cancel: true, Reason: msg}
	return r.settleEntryLocked(entry, PromptStatusCancelled, res, dec, now), nil
}

// CancelSession cancels every pending prompt belonging to sessionID.
func (r *PromptRegistry) CancelSession(sessionID, reason string) []PendingPrompt {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	now := r.nowFn()
	msg := strings.TrimSpace(reason)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(now)

	var settled []PendingPrompt
	for _, entry := range r.sortedPendingLocked() {
		if entry.prompt.SessionID != sid {
			continue
		}
		res := PromptResolution{
			PromptID:  entry.prompt.PromptID,
			SessionID: entry.prompt.SessionID,
			Decision:  "cancel",
			Feedback:  msg,
		}
		dec := adapters.InboundDecision{Allow: false, Cancel: true, Reason: msg}
		settled = append(settled, r.settleEntryLocked(entry, PromptStatusCancelled, res, dec, now))
	}
	return settled
}

// Close marks the registry closed and cancels all pending prompts.
func (r *PromptRegistry) Close(reason string) []PendingPrompt {
	now := r.nowFn()
	msg := strings.TrimSpace(reason)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.pruneTerminalLocked(now)

	var settled []PendingPrompt
	for _, entry := range r.sortedPendingLocked() {
		res := PromptResolution{
			PromptID:  entry.prompt.PromptID,
			SessionID: entry.prompt.SessionID,
			Decision:  "cancel",
			Feedback:  msg,
		}
		dec := adapters.InboundDecision{Allow: false, Cancel: true, Reason: msg}
		settled = append(settled, r.settleEntryLocked(entry, PromptStatusCancelled, res, dec, now))
	}
	return settled
}

// ListPending returns pending prompts for sessionID (or all sessions if empty).
func (r *PromptRegistry) ListPending(sessionID string) []PendingPrompt {
	sid := strings.TrimSpace(sessionID)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(r.nowFn())

	out := make([]PendingPrompt, 0, len(r.pending))
	for _, entry := range r.sortedPendingLocked() {
		if sid != "" && entry.prompt.SessionID != sid {
			continue
		}
		out = append(out, clonePendingPrompt(entry.prompt))
	}
	return out
}

// HasPendingForSession reports whether sessionID currently has any pending prompts.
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

// Get returns a pending or retained terminal prompt snapshot by ID.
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
	if term, ok := r.terminal[id]; ok && term != nil {
		return clonePendingPrompt(*term), true
	}
	return PendingPrompt{}, false
}

// ClearSessionRules discards all in-memory session-scoped approval rules for sessionID.
func (r *PromptRegistry) ClearSessionRules(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	r.mu.Lock()
	delete(r.sessionRules, sid)
	r.mu.Unlock()
}

// MatchRule checks in-memory session rules followed by SQLite project rules.
func (r *PromptRegistry) MatchRule(
	ctx context.Context,
	sessionID, projectKey string,
	prompt PendingPrompt,
) (PermissionRule, bool, error) {
	if !prompt.CanAutoApprove() {
		return PermissionRule{}, false, nil
	}
	r.mu.Lock()
	sessRules := slices.Clone(r.sessionRules[sessionID])
	r.mu.Unlock()
	for _, rule := range sessRules {
		if ruleMatchesPrompt(rule, prompt) {
			return rule, true, nil
		}
	}

	normProject := NormalizeProjectKey(projectKey)
	if normProject == "" || r.db == nil {
		return PermissionRule{}, false, nil
	}
	rules, err := r.ListProjectRules(ctx, normProject)
	if err != nil {
		return PermissionRule{}, false, err
	}
	for _, rule := range rules {
		if ruleMatchesPrompt(rule, prompt) {
			return rule, true, nil
		}
	}
	return PermissionRule{}, false, nil
}

// ListProjectRules returns persisted SQLite project permission rules, filtered
// by projectKey when non-empty.
func (r *PromptRegistry) ListProjectRules(ctx context.Context, projectKey string) ([]PermissionRule, error) {
	if r.db == nil {
		return []PermissionRule{}, nil
	}
	if err := r.ensurePermissionRulesTable(ctx); err != nil {
		return nil, err
	}
	normProject := NormalizeProjectKey(projectKey)
	var (
		rows *sql.Rows
		err  error
	)
	if normProject != "" {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, project_key, tool_name, action_pattern, created_at
			FROM chat_permission_rules
			WHERE project_key = ?
			ORDER BY created_at DESC, id ASC`, normProject)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, project_key, tool_name, action_pattern, created_at
			FROM chat_permission_rules
			ORDER BY created_at DESC, id ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PermissionRule{}
	for rows.Next() {
		var rule PermissionRule
		var createdRaw string
		if err := rows.Scan(&rule.ID, &rule.ProjectKey, &rule.ToolName, &rule.ActionPattern, &createdRaw); err != nil {
			return nil, err
		}
		rule.Scope = string(PromptScopeProject)
		rule.CreatedAt = chatjournal.ParseTime(createdRaw)
		out = append(out, rule)
	}
	return out, rows.Err()
}

// RevokeRule removes a permission rule by ID from in-memory session rules or SQLite.
func (r *PromptRegistry) RevokeRule(ctx context.Context, ruleID string) error {
	id := strings.TrimSpace(ruleID)
	if id == "" {
		return fmt.Errorf("%w: rule_id is required", ErrInvalidArgument)
	}
	r.mu.Lock()
	for sid, rules := range r.sessionRules {
		for i, rule := range rules {
			if rule.ID == id {
				r.sessionRules[sid] = slices.Delete(rules, i, i+1)
				r.mu.Unlock()
				return nil
			}
		}
	}
	r.mu.Unlock()

	if r.db == nil {
		return ErrPermissionRuleNotFound
	}
	if err := r.ensurePermissionRulesTable(ctx); err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM chat_permission_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPermissionRuleNotFound
	}
	return nil
}

func (r *PromptRegistry) ensurePermissionRulesTable(ctx context.Context) error {
	r.schemaMu.Lock()
	defer r.schemaMu.Unlock()
	if r.schemaReady {
		return nil
	}
	if r.db == nil {
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS chat_permission_rules (
			id TEXT PRIMARY KEY,
			project_key TEXT NOT NULL,
			tool_name TEXT NOT NULL,
			action_pattern TEXT NOT NULL DEFAULT '*',
			created_at TEXT NOT NULL,
			UNIQUE(project_key, tool_name, action_pattern)
		);
		CREATE INDEX IF NOT EXISTS idx_chat_permission_rules_project
			ON chat_permission_rules (project_key, tool_name);`); err != nil {
		return err
	}
	r.schemaReady = true
	return nil
}

func (r *PromptRegistry) addProjectRule(
	ctx context.Context,
	projectKey, toolName, actionPattern string,
) (PermissionRule, error) {
	if err := r.ensurePermissionRulesTable(ctx); err != nil {
		return PermissionRule{}, err
	}
	normProject := NormalizeProjectKey(projectKey)
	normTool := normalizeToolKey(toolName)
	normPattern := normalizeActionPattern(actionPattern)
	now := r.nowFn()
	id := newChatID("prule")
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO chat_permission_rules (id, project_key, tool_name, action_pattern, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_key, tool_name, action_pattern) DO NOTHING`,
		id, normProject, normTool, normPattern, chatjournal.FormatTime(now),
	); err != nil {
		return PermissionRule{}, err
	}
	var out PermissionRule
	var createdRaw string
	if err := r.db.QueryRowContext(ctx, `
		SELECT id, project_key, tool_name, action_pattern, created_at
		FROM chat_permission_rules
		WHERE project_key = ? AND tool_name = ? AND action_pattern = ?`,
		normProject, normTool, normPattern,
	).Scan(&out.ID, &out.ProjectKey, &out.ToolName, &out.ActionPattern, &createdRaw); err != nil {
		return PermissionRule{}, err
	}
	out.Scope = string(PromptScopeProject)
	out.CreatedAt = chatjournal.ParseTime(createdRaw)
	return out, nil
}

func (r *PromptRegistry) addSessionRuleLocked(
	sessionID, projectKey, toolName, actionPattern string,
	now time.Time,
) PermissionRule {
	normTool := normalizeToolKey(toolName)
	normPattern := normalizeActionPattern(actionPattern)
	for _, existing := range r.sessionRules[sessionID] {
		if existing.ToolName == normTool && existing.ActionPattern == normPattern {
			return existing
		}
	}
	rule := PermissionRule{
		ID:            newChatID("srule"),
		ProjectKey:    NormalizeProjectKey(projectKey),
		ToolName:      normTool,
		ActionPattern: normPattern,
		Scope:         string(PromptScopeSession),
		CreatedAt:     now,
	}
	r.sessionRules[sessionID] = append(r.sessionRules[sessionID], rule)
	return rule
}

func (r *PromptRegistry) cancelEntryOnCtxDone(promptID string, cause error) (PendingPrompt, bool) {
	now := r.nowFn()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTerminalLocked(now)
	entry, ok := r.pending[promptID]
	if !ok {
		if term, exists := r.terminal[promptID]; exists && term != nil {
			return clonePendingPrompt(*term), false
		}
		return PendingPrompt{}, false
	}
	reason := "request cancelled"
	if cause != nil {
		reason = cause.Error()
	}
	res := PromptResolution{
		PromptID:  entry.prompt.PromptID,
		SessionID: entry.prompt.SessionID,
		Decision:  "cancel",
		Feedback:  reason,
	}
	dec := adapters.InboundDecision{Allow: false, Cancel: true, Reason: reason}
	return r.settleEntryLocked(entry, PromptStatusCancelled, res, dec, now), true
}

func (r *PromptRegistry) settleEntryLocked(
	entry *promptEntry,
	status PromptStatus,
	res PromptResolution,
	dec adapters.InboundDecision,
	now time.Time,
) PendingPrompt {
	delete(r.pending, entry.prompt.PromptID)
	settledAt := now
	resCopy := clonePromptResolution(res)
	entry.prompt.Status = status
	entry.prompt.SettledAt = &settledAt
	entry.prompt.Resolution = &resCopy

	snap := clonePendingPrompt(entry.prompt)
	r.storeTerminalLocked(snap, now)
	select {
	case entry.ch <- promptOutcome{decision: dec, settled: snap}:
	default:
	}
	return snap
}

func (r *PromptRegistry) storeTerminalLocked(prompt PendingPrompt, now time.Time) {
	cp := clonePendingPrompt(prompt)
	if _, exists := r.terminal[cp.PromptID]; !exists {
		r.terminalOrder = append(r.terminalOrder, cp.PromptID)
	}
	r.terminal[cp.PromptID] = &cp
	r.pruneTerminalLocked(now)
}

func (r *PromptRegistry) pruneTerminalLocked(now time.Time) {
	keep := r.terminalOrder[:0]
	for _, id := range r.terminalOrder {
		p, ok := r.terminal[id]
		if !ok || p == nil {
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
		evictID := r.terminalOrder[0]
		r.terminalOrder = r.terminalOrder[1:]
		delete(r.terminal, evictID)
	}
}

func (r *PromptRegistry) sortedPendingLocked() []*promptEntry {
	entries := make([]*promptEntry, 0, len(r.pending))
	for _, entry := range r.pending {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b *promptEntry) int {
		if !a.prompt.CreatedAt.Equal(b.prompt.CreatedAt) {
			if a.prompt.CreatedAt.Before(b.prompt.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.prompt.PromptID, b.prompt.PromptID)
	})
	return entries
}

// ListPrompts returns pending prompts for sessionID (or all live sessions if
// empty). For an idle/cold session without a live entry it short-circuits to an
// empty slice and never boots an adapter or queries SQLite.
func (s *Service) ListPrompts(_ context.Context, sessionID string) ([]PendingPrompt, error) {
	if s == nil || s.prompts == nil {
		return []PendingPrompt{}, nil
	}
	id := strings.TrimSpace(sessionID)
	if id != "" && !s.hasLiveSession(id) && !s.prompts.HasPendingForSession(id) {
		return []PendingPrompt{}, nil
	}
	return s.prompts.ListPending(id), nil
}

// GetPrompt returns a pending or retained terminal prompt snapshot by ID.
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

// ResolvePrompt resolves a pending approval, question, or form prompt, applying
// Defect Tunnel rejection cascades and session/project permission grants.
func (s *Service) ResolvePrompt(ctx context.Context, req PromptResolveRequest) (PromptResolution, error) {
	if s == nil || s.prompts == nil {
		return PromptResolution{}, ErrPromptNotFound
	}
	res, settled, err := s.prompts.Resolve(ctx, req)
	if err != nil {
		return PromptResolution{}, err
	}
	s.recordSettledPrompts(ctx, settled)
	return res, nil
}

// CancelPrompt cancels a single pending prompt cleanly.
func (s *Service) CancelPrompt(ctx context.Context, sessionID, promptID, reason string) (PendingPrompt, error) {
	if s == nil || s.prompts == nil {
		return PendingPrompt{}, ErrPromptNotFound
	}
	settled, err := s.prompts.Cancel(sessionID, promptID, reason)
	if err != nil {
		return PendingPrompt{}, err
	}
	s.recordSettledPrompts(ctx, []PendingPrompt{settled})
	return settled, nil
}

// ListPermissionRules lists persisted project permission rules, filtered by
// projectKey when non-empty.
func (s *Service) ListPermissionRules(ctx context.Context, projectKey string) ([]PermissionRule, error) {
	if s == nil || s.prompts == nil {
		return []PermissionRule{}, nil
	}
	return s.prompts.ListProjectRules(ctx, projectKey)
}

// RevokePermissionRule deletes a persisted project or in-memory session rule.
func (s *Service) RevokePermissionRule(ctx context.Context, ruleID string) error {
	if s == nil || s.prompts == nil {
		return ErrPermissionRuleNotFound
	}
	return s.prompts.RevokeRule(ctx, ruleID)
}

func (s *Service) hasLiveSession(sessionID string) bool {
	s.liveMu.Lock()
	entry := s.liveSessions[sessionID]
	s.liveMu.Unlock()
	return entry != nil && entry.session != nil
}

func (s *Service) handleLiveInboundRequest(
	reqCtx context.Context,
	sessionID, fallbackEpoch, providerKind, projectKey string,
	req adapters.InboundRequest,
) (adapters.InboundDecision, error) {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	if reqCtx.Err() != nil || s.isSessionClosed(sessionID) {
		return adapters.InboundDecision{Allow: false, Cancel: true, Reason: "session closed"}, reqCtx.Err()
	}
	turn := s.getLiveTurn(sessionID, fallbackEpoch)
	turn.mu.Lock()
	tid := turn.turnID
	epoch := turn.epoch
	turn.mu.Unlock()

	prompt := buildPromptFromInboundRequest(sessionID, epoch, tid, projectKey, req)
	if prompt.CanAutoApprove() {
		curPerm := s.currentLivePermissionMode(reqCtx, sessionID, providerKind)
		if curPerm == adapters.PermissionFullAccess || curPerm == adapters.PermissionOwn {
			return adapters.InboundDecision{
				Allow:    true,
				OptionID: defaultAllowOptionID(req.Payload, false),
				Reason:   "governed by session permission mode",
			}, nil
		}
		if rule, matched, err := s.prompts.MatchRule(reqCtx, sessionID, projectKey, prompt); err == nil && matched {
			return adapters.InboundDecision{
				Allow:           true,
				AllowForSession: true,
				OptionID:        defaultAllowOptionID(req.Payload, true),
				Reason:          "allowed by saved permission rule " + rule.ID,
			}, nil
		}
	}

	prepared, err := s.prompts.Prepare(prompt)
	if err != nil {
		return adapters.InboundDecision{Allow: false, Cancel: true, Reason: err.Error()}, err
	}
	s.persistAndEmitPrompt(reqCtx, prepared, true)

	_, entry, err := s.prompts.Register(prepared)
	if err != nil {
		now := s.prompts.nowFn()
		prepared.Status = PromptStatusCancelled
		prepared.SettledAt = &now
		prepared.Resolution = &PromptResolution{
			PromptID:  prepared.PromptID,
			SessionID: prepared.SessionID,
			Decision:  "cancel",
			Feedback:  err.Error(),
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		s.recordSettledPrompts(bgCtx, []PendingPrompt{prepared})
		cancel()
		return adapters.InboundDecision{Allow: false, Cancel: true, Reason: err.Error()}, err
	}

	dec, settled, settledByCtx, waitErr := s.prompts.Wait(reqCtx, entry)
	if settledByCtx {
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		s.recordSettledPrompts(bgCtx, []PendingPrompt{settled})
		cancel()
	}
	return dec, waitErr
}

func (s *Service) recordSettledPrompts(ctx context.Context, settled []PendingPrompt) {
	for _, p := range settled {
		running := s.isTurnRunning(p.SessionID)
		s.persistAndEmitPrompt(ctx, p, running)
	}
}

func (s *Service) emitSettledPromptWires(settled []PendingPrompt) {
	for _, p := range settled {
		itemKind := promptJournalKind(p.Kind)
		payloadJSON := encodePromptPayload(p)
		s.emitWireBatch(p.SessionID, p.Epoch, []chatjournal.WireItem{{
			ItemID:         p.PromptID,
			Kind:           itemKind,
			Role:           "system",
			TurnItemID:     p.TurnItemID,
			LifecycleState: string(p.Status),
			Text:           promptDisplayText(p),
			ToolName:       p.ToolName,
			PayloadJSON:    payloadJSON,
		}}, false)
	}
}

func (s *Service) persistAndEmitPrompt(ctx context.Context, p PendingPrompt, turnRunning bool) {
	itemKind := promptJournalKind(p.Kind)
	payloadJSON := encodePromptPayload(p)
	s.PersistItemPayload(ctx, p.SessionID, p.Epoch, p.PromptID, p.TurnItemID, itemKind, "system", string(p.Status), payloadJSON)
	s.emitWireBatch(p.SessionID, p.Epoch, []chatjournal.WireItem{{
		ItemID:         p.PromptID,
		Kind:           itemKind,
		Role:           "system",
		TurnItemID:     p.TurnItemID,
		LifecycleState: string(p.Status),
		Text:           promptDisplayText(p),
		ToolName:       p.ToolName,
		PayloadJSON:    payloadJSON,
	}}, turnRunning)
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
	if wd := strings.TrimSpace(sess.WorkspaceDir); wd != "" {
		return NormalizeProjectKey(wd)
	}
	return NormalizeProjectKey(sess.WorkspaceID)
}

func promptJournalKind(kind PromptKind) chatjournal.ItemKind {
	if kind == PromptKindApproval {
		return chatjournal.ItemKindApproval
	}
	return chatjournal.ItemKindQuestion
}

func promptDisplayText(p PendingPrompt) string {
	if t := strings.TrimSpace(p.Title); t != "" {
		return t
	}
	if sum := strings.TrimSpace(p.Summary); sum != "" {
		return sum
	}
	if cmd := strings.TrimSpace(p.CommandPreview); cmd != "" {
		return cmd
	}
	if tool := strings.TrimSpace(p.ToolName); tool != "" {
		return tool
	}
	return string(p.Kind)
}

func encodePromptPayload(p PendingPrompt) string {
	payload := struct {
		Text   string        `json:"text,omitempty"`
		Prompt PendingPrompt `json:"prompt"`
	}{
		Text:   promptDisplayText(p),
		Prompt: p,
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func buildPromptFromInboundRequest(
	sessionID, epoch, turnID, projectKey string,
	req adapters.InboundRequest,
) PendingPrompt {
	var body map[string]any
	if len(req.Payload) > 0 {
		_ = json.Unmarshal(req.Payload, &body)
	}
	kind := classifyInboundPromptKind(req, body)
	toolName := extractInboundToolName(req, body)
	toolUseID := strings.TrimSpace(req.ToolUseID)
	if toolUseID == "" {
		toolUseID = firstNonEmptyString(body, "tool_use_id", "toolCallId")
		if toolUseID == "" {
			if tc, ok := body["toolCall"].(map[string]any); ok {
				toolUseID = firstNonEmptyString(tc, "toolCallId", "id")
			}
		}
	}
	title, summary, cmdPreview, diffPreview, riskLevel, actionPattern := extractInboundMetadata(req, body, toolName)
	questions := extractInboundQuestions(body)
	needsHuman := req.RequiresUserInteraction || kind != PromptKindApproval || strings.TrimSpace(req.SecurityWarning) != ""
	normProject := NormalizeProjectKey(projectKey)

	p := PendingPrompt{
		PromptID:                newChatID("prm"),
		RequestID:               strings.TrimSpace(req.RequestID),
		SessionID:               sessionID,
		Epoch:                   epoch,
		TurnItemID:              turnID,
		ToolUseID:               toolUseID,
		ToolName:                toolName,
		ActionPattern:           actionPattern,
		ProjectKey:              normProject,
		Kind:                    kind,
		Status:                  PromptStatusPending,
		RiskLevel:               riskLevel,
		Title:                   title,
		Summary:                 summary,
		CommandPreview:          cmdPreview,
		DiffPreview:             diffPreview,
		SecurityWarning:         strings.TrimSpace(req.SecurityWarning),
		RequiresUserInteraction: needsHuman,
		Questions:               questions,
		RawPayload:              bytes.Clone(req.Payload),
	}
	p.AllowSession = p.CanAutoApprove()
	p.AllowProject = p.CanAutoApprove() && normProject != ""
	return p
}

func classifyInboundPromptKind(req adapters.InboundRequest, body map[string]any) PromptKind {
	k := strings.ToLower(strings.TrimSpace(req.Kind))
	m := strings.ToLower(strings.TrimSpace(req.Method))
	tool := strings.TrimSpace(req.ToolName)
	if k == "question" || tool == "AskUserQuestion" || m == "item/tool/requestuserinput" {
		return PromptKindQuestion
	}
	if k == "form" || k == "elicitation" || m == "elicitation/create" || m == "mcpserver/elicitation/request" {
		return PromptKindForm
	}
	if k == "extension_ui_request" {
		extMethod := strings.ToLower(firstNonEmptyString(body, "method"))
		if extMethod == "select" || extMethod == "input" || extMethod == "editor" {
			return PromptKindQuestion
		}
		return PromptKindApproval
	}
	if body != nil {
		if _, hasQ := body["questions"]; hasQ {
			return PromptKindQuestion
		}
		if _, hasF := body["fields"]; hasF {
			return PromptKindForm
		}
		if _, hasS := body["requestedSchema"]; hasS {
			return PromptKindForm
		}
	}
	return PromptKindApproval
}

func extractInboundToolName(req adapters.InboundRequest, body map[string]any) string {
	if t := strings.TrimSpace(req.ToolName); t != "" {
		return t
	}
	if t := firstNonEmptyString(body, "tool_name", "toolName"); t != "" {
		return t
	}
	if tc, ok := body["toolCall"].(map[string]any); ok {
		if t := firstNonEmptyString(tc, "kind", "title"); t != "" {
			return t
		}
	}
	if m := strings.TrimSpace(req.Method); m != "" {
		return m
	}
	return strings.TrimSpace(req.Kind)
}

func extractInboundMetadata(
	req adapters.InboundRequest,
	body map[string]any,
	toolName string,
) (title, summary, cmdPreview, diffPreview, riskLevel, actionPattern string) {
	title = firstNonEmptyString(body, "title", "header")
	summary = firstNonEmptyString(body, "summary", "message", "reason", "decision_reason", "description")
	cmdPreview = firstNonEmptyString(body, "command_preview", "command", "cmd")
	diffPreview = firstNonEmptyString(body, "diff_preview", "diff")
	riskLevel = firstNonEmptyString(body, "risk_level", "riskLevel")
	actionPattern = firstNonEmptyString(body, "action_pattern", "pattern")

	if inMap, ok := body["input"].(map[string]any); ok {
		if cmdPreview == "" {
			cmdPreview = firstNonEmptyString(inMap, "command", "cmd", "file_path", "path")
		}
		if summary == "" {
			summary = firstNonEmptyString(inMap, "description", "prompt")
		}
	}
	if tc, ok := body["toolCall"].(map[string]any); ok {
		if title == "" {
			title = firstNonEmptyString(tc, "title")
		}
		if rawIn, ok := tc["rawInput"].(map[string]any); ok && cmdPreview == "" {
			cmdPreview = firstNonEmptyString(rawIn, "command", "CommandLine", "path")
		}
	}
	if strings.TrimSpace(req.SecurityWarning) != "" {
		if summary == "" {
			summary = strings.TrimSpace(req.SecurityWarning)
		}
		if riskLevel == "" {
			riskLevel = "L3"
		}
	}
	if title == "" && toolName != "" {
		title = toolName
	}
	return title, summary, cmdPreview, diffPreview, riskLevel, actionPattern
}

func extractInboundQuestions(body map[string]any) []PromptQuestion {
	if body == nil {
		return nil
	}
	if rawList, ok := body["questions"].([]any); ok {
		return parseQuestionList(rawList)
	}
	if inMap, ok := body["input"].(map[string]any); ok {
		if rawList, ok := inMap["questions"].([]any); ok {
			return parseQuestionList(rawList)
		}
	}
	if rawFields, ok := body["fields"].([]any); ok {
		return parseQuestionList(rawFields)
	}
	if schemaMap, ok := body["requestedSchema"].(map[string]any); ok {
		return parseJSONSchemaQuestions(schemaMap)
	}
	if rawOpts, ok := body["options"].([]any); ok && firstNonEmptyString(body, "method") != "" {
		q := PromptQuestion{
			ID:       "q0",
			Header:   firstNonEmptyString(body, "title"),
			Prompt:   firstNonEmptyString(body, "message", "title"),
			FreeText: firstNonEmptyString(body, "method") == "input" || firstNonEmptyString(body, "method") == "editor",
			Options:  parsePromptOptions(rawOpts),
		}
		return []PromptQuestion{q}
	}
	return nil
}

func parseQuestionList(rawList []any) []PromptQuestion {
	out := make([]PromptQuestion, 0, len(rawList))
	for i, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := firstNonEmptyString(m, "id", "key")
		if id == "" {
			id = fmt.Sprintf("q%d", i)
		}
		q := PromptQuestion{
			ID:          id,
			Header:      firstNonEmptyString(m, "header", "title"),
			Prompt:      firstNonEmptyString(m, "question", "prompt", "description"),
			Type:        firstNonEmptyString(m, "type"),
			Required:    boolField(m, "required"),
			MultiSelect: boolField(m, "multiSelect") || boolField(m, "multi_select") || boolField(m, "multiple"),
			FreeText:    boolField(m, "free_text") || boolField(m, "custom"),
		}
		if q.Type == "multiselect" {
			q.MultiSelect = true
		}
		if opts, ok := m["options"].([]any); ok {
			q.Options = parsePromptOptions(opts)
		}
		if whenList, ok := m["when"].([]any); ok {
			for _, w := range whenList {
				wm, ok := w.(map[string]any)
				if !ok {
					continue
				}
				q.When = append(q.When, WhenCondition{
					Key:   firstNonEmptyString(wm, "key"),
					Op:    firstNonEmptyString(wm, "op"),
					Value: wm["value"],
				})
			}
		}
		out = append(out, q)
	}
	return out
}

func parseJSONSchemaQuestions(schema map[string]any) []PromptQuestion {
	props, ok := schema["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}
	reqSet := make(map[string]bool)
	if reqList, ok := schema["required"].([]any); ok {
		for _, r := range reqList {
			if s, ok := r.(string); ok {
				reqSet[s] = true
			}
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]PromptQuestion, 0, len(keys))
	for _, k := range keys {
		pm, ok := props[k].(map[string]any)
		if !ok {
			continue
		}
		q := PromptQuestion{
			ID:       k,
			Header:   firstNonEmptyString(pm, "title"),
			Prompt:   firstNonEmptyString(pm, "description", "title"),
			Type:     firstNonEmptyString(pm, "type"),
			Required: reqSet[k],
			FreeText: true,
		}
		if enumVals, ok := pm["enum"].([]any); ok && len(enumVals) > 0 {
			q.FreeText = false
			for _, ev := range enumVals {
				if s, ok := ev.(string); ok {
					q.Options = append(q.Options, PromptOption{ID: s, Label: s})
				}
			}
		}
		out = append(out, q)
	}
	return out
}

func parsePromptOptions(raw []any) []PromptOption {
	out := make([]PromptOption, 0, len(raw))
	for _, item := range raw {
		switch v := item.(type) {
		case string:
			out = append(out, PromptOption{ID: v, Label: v})
		case map[string]any:
			id := firstNonEmptyString(v, "id", "value", "optionId", "label", "name")
			label := firstNonEmptyString(v, "label", "name", "value", "id")
			if id == "" && label == "" {
				continue
			}
			out = append(out, PromptOption{
				ID:          id,
				Label:       label,
				Description: firstNonEmptyString(v, "description"),
				Recommended: boolField(v, "recommended"),
			})
		}
	}
	return out
}

func normalizePromptDecision(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "approve", "allow", "accept", "answer":
		return "approve", nil
	case "reject", "deny", "decline":
		return "reject", nil
	case "cancel", "dismiss":
		return "cancel", nil
	default:
		return "", fmt.Errorf("%w: unsupported prompt decision %q", ErrInvalidArgument, raw)
	}
}

func normalizePromptScope(raw PromptScope) (PromptScope, error) {
	switch strings.ToLower(strings.TrimSpace(string(raw))) {
	case "", "once", "allow_once":
		return PromptScopeOnce, nil
	case "session", "allow_session":
		return PromptScopeSession, nil
	case "project", "allow_project", "always":
		return PromptScopeProject, nil
	default:
		return "", fmt.Errorf("%w: unsupported prompt scope %q", ErrInvalidArgument, raw)
	}
}

func statusForDecision(decision string) PromptStatus {
	switch decision {
	case "approve":
		return PromptStatusAnswered
	case "reject":
		return PromptStatusRejected
	default:
		return PromptStatusCancelled
	}
}

func buildResolutionRecord(
	p PendingPrompt,
	decision string,
	scope PromptScope,
	feedback string,
	req PromptResolveRequest,
	ruleID string,
) PromptResolution {
	res := PromptResolution{
		PromptID:     p.PromptID,
		SessionID:    p.SessionID,
		Decision:     decision,
		Scope:        scope,
		OptionID:     strings.TrimSpace(req.OptionID),
		Feedback:     feedback,
		UpdatedInput: bytes.Clone(req.UpdatedInput),
		RuleID:       ruleID,
	}
	if len(req.Answers) > 0 {
		res.Answers = make(map[string][]string, len(req.Answers))
		for k, vals := range req.Answers {
			res.Answers[k] = slices.Clone(vals)
		}
	}
	if len(req.CustomAnswers) > 0 {
		res.CustomAnswers = maps.Clone(req.CustomAnswers)
	}
	if len(req.FormResponse) > 0 {
		res.FormResponse = maps.Clone(req.FormResponse)
	}
	return res
}

func decisionFromResolution(
	p PendingPrompt,
	decision string,
	scope PromptScope,
	feedback string,
	req PromptResolveRequest,
) adapters.InboundDecision {
	switch decision {
	case "reject":
		if feedback == "" {
			return adapters.InboundDecision{Allow: false, Cancel: true}
		}
		return adapters.InboundDecision{Allow: false, Cancel: false, Reason: feedback}
	case "cancel":
		return adapters.InboundDecision{Allow: false, Cancel: true, Reason: feedback}
	}

	formResp, answersByID := buildFormResponse(p, req)
	updatedInput := bytes.Clone(req.UpdatedInput)
	if len(updatedInput) == 0 && p.ToolName == "AskUserQuestion" && len(answersByID) > 0 {
		updatedInput = buildAskUserUpdatedInput(p, answersByID)
	}
	optionID := strings.TrimSpace(req.OptionID)
	if optionID == "" {
		if p.Kind == PromptKindApproval {
			optionID = defaultAllowOptionID(p.RawPayload, scope != PromptScopeOnce)
		} else if len(answersByID) == 1 {
			for _, vals := range answersByID {
				if len(vals) > 0 {
					optionID = vals[0]
				}
			}
		}
	}
	return adapters.InboundDecision{
		Allow:           true,
		AllowForSession: scope == PromptScopeSession || scope == PromptScopeProject,
		OptionID:        optionID,
		UpdatedInput:    updatedInput,
		FormResponse:    formResp,
	}
}

func buildFormResponse(p PendingPrompt, req PromptResolveRequest) (map[string]any, map[string][]string) {
	var formResp map[string]any
	if len(req.FormResponse) > 0 {
		formResp = maps.Clone(req.FormResponse)
	}
	answersByID := make(map[string][]string)
	qMeta := make(map[string]PromptQuestion, len(p.Questions))
	for _, q := range p.Questions {
		qMeta[q.ID] = q
	}
	for k, vals := range req.Answers {
		if len(vals) > 0 {
			answersByID[k] = slices.Clone(vals)
		}
	}
	for k, txt := range req.CustomAnswers {
		if clean := strings.TrimSpace(txt); clean != "" {
			answersByID[k] = append(answersByID[k], clean)
		}
	}
	if len(answersByID) == 0 {
		return formResp, answersByID
	}
	if formResp == nil {
		formResp = make(map[string]any, len(answersByID)+1)
	}
	answersObj := make(map[string]any, len(answersByID))
	for k, vals := range answersByID {
		answersObj[k] = vals
		q := qMeta[k]
		if _, exists := formResp[k]; !exists {
			if q.MultiSelect || len(vals) > 1 {
				formResp[k] = vals
			} else if len(vals) == 1 {
				formResp[k] = vals[0]
			}
		}
	}
	if p.Kind == PromptKindQuestion {
		if _, exists := formResp["answers"]; !exists {
			formResp["answers"] = answersObj
		}
	}
	return formResp, answersByID
}

func buildAskUserUpdatedInput(p PendingPrompt, answersByID map[string][]string) json.RawMessage {
	base := make(map[string]any)
	if len(p.RawPayload) > 0 {
		var body map[string]any
		if json.Unmarshal(p.RawPayload, &body) == nil {
			if orig, ok := body["input"].(map[string]any); ok {
				maps.Copy(base, orig)
			}
		}
	}
	flat := make(map[string]string, len(answersByID))
	qByID := make(map[string]PromptQuestion, len(p.Questions))
	for _, q := range p.Questions {
		qByID[q.ID] = q
	}
	for id, vals := range answersByID {
		key := id
		if q, ok := qByID[id]; ok {
			if strings.TrimSpace(q.Prompt) != "" {
				key = q.Prompt
			} else if strings.TrimSpace(q.Header) != "" {
				key = q.Header
			}
		}
		flat[key] = strings.Join(vals, ", ")
	}
	base["answers"] = flat
	b, err := json.Marshal(base)
	if err != nil {
		return nil
	}
	return b
}

func defaultAllowOptionID(rawPayload json.RawMessage, preferAlways bool) string {
	if len(rawPayload) == 0 {
		return ""
	}
	var req struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(rawPayload, &req); err != nil {
		return ""
	}
	if preferAlways {
		for _, opt := range req.Options {
			if opt.Kind == "allow_always" && opt.OptionID != "" {
				return opt.OptionID
			}
		}
	}
	for _, opt := range req.Options {
		if opt.Kind == "allow_once" && opt.OptionID != "" {
			return opt.OptionID
		}
	}
	for _, opt := range req.Options {
		if strings.HasPrefix(opt.Kind, "allow") && opt.OptionID != "" {
			return opt.OptionID
		}
	}
	return ""
}

func ruleMatchesPrompt(rule PermissionRule, prompt PendingPrompt) bool {
	if !prompt.CanAutoApprove() {
		return false
	}
	ruleTool := normalizeToolKey(rule.ToolName)
	promptTool := normalizeToolKey(prompt.ToolName)
	if ruleTool != "*" && ruleTool != promptTool {
		return false
	}
	pat := normalizeActionPattern(rule.ActionPattern)
	if pat == "*" {
		return true
	}
	target := strings.TrimSpace(prompt.ActionPattern)
	if target == "" {
		target = strings.TrimSpace(prompt.CommandPreview)
	}
	return matchActionPattern(pat, target)
}

func matchActionPattern(pattern, target string) bool {
	if pattern == "" || pattern == "*" {
		return true
	}
	if target == "" {
		return false
	}
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(target) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == target[ti]) {
			pi++
			ti++
			continue
		}
		if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
			continue
		}
		if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
			continue
		}
		return false
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func normalizeToolKey(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func normalizeActionPattern(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "*"
	}
	return p
}

func questionHasOption(q PromptQuestion, needle string) bool {
	for _, opt := range q.Options {
		if opt.ID == needle || opt.Label == needle {
			return true
		}
	}
	return false
}

func collectQuestionAnswer(
	key string,
	answers map[string][]string,
	custom map[string]string,
	formResp map[string]any,
) ([]any, bool) {
	var vals []any
	for _, s := range answers[key] {
		if s != "" {
			vals = append(vals, s)
		}
	}
	if txt := strings.TrimSpace(custom[key]); txt != "" {
		vals = append(vals, txt)
	}
	if len(vals) > 0 {
		return vals, true
	}
	if formResp == nil {
		return nil, false
	}
	raw, ok := formResp[key]
	if !ok || raw == nil {
		return nil, false
	}
	switch v := raw.(type) {
	case string:
		if v == "" {
			return nil, false
		}
		return []any{v}, true
	case []string:
		if len(v) == 0 {
			return nil, false
		}
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, item)
		}
		return out, true
	case []any:
		if len(v) == 0 {
			return nil, false
		}
		return v, true
	default:
		return []any{v}, true
	}
}

func whenValueEqual(a, b any) bool {
	if sa, ok := a.(string); ok {
		sb, ok := b.(string)
		return ok && sa == sb
	}
	if ba, ok := a.(bool); ok {
		bb, ok := b.(bool)
		return ok && ba == bb
	}
	fa, oka := toFloat64(a)
	fb, okb := toFloat64(b)
	if oka && okb {
		return fa == fb
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	default:
		return 0, false
	}
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func boolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	b, _ := m[key].(bool)
	return b
}

func clonePendingPrompt(p PendingPrompt) PendingPrompt {
	cp := p
	cp.RawPayload = bytes.Clone(p.RawPayload)
	if len(p.Questions) > 0 {
		cp.Questions = make([]PromptQuestion, len(p.Questions))
		for i, q := range p.Questions {
			qc := q
			qc.Options = slices.Clone(q.Options)
			qc.When = slices.Clone(q.When)
			cp.Questions[i] = qc
		}
	}
	if p.SettledAt != nil {
		t := *p.SettledAt
		cp.SettledAt = &t
	}
	if p.Resolution != nil {
		rc := clonePromptResolution(*p.Resolution)
		cp.Resolution = &rc
	}
	return cp
}

func clonePromptResolution(r PromptResolution) PromptResolution {
	cp := r
	cp.UpdatedInput = bytes.Clone(r.UpdatedInput)
	cp.AutoApprovedPromptIDs = slices.Clone(r.AutoApprovedPromptIDs)
	cp.CascadedPromptIDs = slices.Clone(r.CascadedPromptIDs)
	if len(r.Answers) > 0 {
		cp.Answers = make(map[string][]string, len(r.Answers))
		for k, v := range r.Answers {
			cp.Answers[k] = slices.Clone(v)
		}
	}
	if len(r.CustomAnswers) > 0 {
		cp.CustomAnswers = maps.Clone(r.CustomAnswers)
	}
	if len(r.FormResponse) > 0 {
		cp.FormResponse = maps.Clone(r.FormResponse)
	}
	return cp
}
