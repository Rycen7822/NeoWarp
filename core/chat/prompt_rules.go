package chat

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
)

// NormalizeProjectKey canonicalizes workspace root paths and project keys across slashes and Windows case.
func NormalizeProjectKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	isDrive := len(s) >= 2 && s[1] == ':' && (s[0]|0x20) >= 'a' && (s[0]|0x20) <= 'z'
	isUNC := strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//")
	if isDrive || isUNC {
		s = strings.ReplaceAll(s, `\`, "/")
		unc := strings.HasPrefix(s, "//")
		if unc {
			s = strings.TrimLeft(s, "/")
		}
		s = strings.ToLower(filepath.ToSlash(filepath.Clean(s)))
		if unc {
			s = "//" + strings.TrimLeft(s, "/")
		}
		if len(s) > 3 {
			s = strings.TrimRight(s, "/")
		}
		return s
	}
	if len(s) > 1 {
		return strings.TrimRight(s, "/")
	}
	return s
}

// ValidateQuestions checks unique non-empty IDs and forward-only acyclic WhenConditions.
func ValidateQuestions(questions []PromptQuestion) error {
	earlier := make(map[string]PromptQuestion, len(questions))
	for _, q := range questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			return fmt.Errorf("%w: question id is required", ErrInvalidPrompt)
		}
		if _, dup := earlier[id]; dup {
			return fmt.Errorf("%w: duplicate question id %q", ErrInvalidPrompt, id)
		}
		for _, cond := range q.When {
			key := strings.TrimSpace(cond.Key)
			if key == "" {
				return fmt.Errorf("%w: when condition key is required on %q", ErrInvalidPrompt, id)
			}
			target, ok := earlier[key]
			if !ok {
				return fmt.Errorf("%w: when condition on %q must reference an earlier question, got %q", ErrInvalidPrompt, id, key)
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
		earlier[id] = q
	}
	return nil
}

// EvaluateWhen reports whether q is active given answers collected so far; unanswered fields evaluate false.
func EvaluateWhen(q PromptQuestion, answers map[string][]string, custom map[string]string, formResp map[string]any) bool {
	return evaluateWhenWithQuestions(q, nil, answers, custom, formResp)
}

func evaluateWhenWithQuestions(
	q PromptQuestion, earlier map[string]PromptQuestion,
	answers map[string][]string, custom map[string]string, formResp map[string]any,
) bool {
	for _, cond := range q.When {
		key := strings.TrimSpace(cond.Key)
		target, hasTarget := earlier[key]
		var vals []any
		var present bool
		if hasTarget && strings.TrimSpace(target.OtherFieldID) != "" {
			sel, cust, raw, other := collectQuestionAnswerParts(target, answers, custom, formResp)
			for _, s := range sel {
				vals = append(vals, s)
			}
			if cust != "" {
				vals = append(vals, cust)
			}
			if len(vals) == 0 {
				vals = append(vals, raw...)
				vals = append(vals, other...)
			}
			present = len(vals) > 0
		} else {
			vals, present = collectQuestionAnswer(key, answers, custom, formResp)
		}
		if !present {
			return false
		}
		want := cond.Value
		if hasTarget {
			if sw, ok := want.(string); ok {
				want = canonicalOptionValue(target, sw)
			}
		}
		hit := slices.ContainsFunc(vals, func(v any) bool {
			if hasTarget {
				if sv, ok := v.(string); ok {
					v = canonicalOptionValue(target, sv)
				}
			}
			return whenValueEqual(v, want)
		})
		if (cond.Op == "eq" && !hit) || (cond.Op == "neq" && hit) {
			return false
		}
	}
	return true
}

// ValidatePromptAnswer checks required active fields, closed option lists, and typed schema bounds.
func ValidatePromptAnswer(prompt PendingPrompt, req PromptResolveRequest) error {
	schemaProps := extractSchemaPropertiesFromPayload(prompt.RawPayload)
	earlier := make(map[string]PromptQuestion, len(prompt.Questions))
	for _, q := range prompt.Questions {
		qid := strings.TrimSpace(q.ID)
		active := evaluateWhenWithQuestions(q, earlier, req.Answers, req.CustomAnswers, req.FormResponse)
		selVals, customVal, rawVals, otherVals := collectQuestionAnswerParts(q, req.Answers, req.CustomAnswers, req.FormResponse)
		present := len(selVals) > 0 || customVal != "" || len(rawVals) > 0 || len(otherVals) > 0
		earlier[qid] = q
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
		if err := validateQuestionParts(q, selVals, customVal, rawVals, otherVals, schemaProps); err != nil {
			return err
		}
	}
	return nil
}

func validateQuestionParts(
	q PromptQuestion,
	selVals []string,
	customVal string,
	rawVals []any,
	otherVals []any,
	schemaProps map[string]map[string]any,
) error {
	if !q.MultiSelect {
		if len(selVals) > 1 || len(rawVals) > 1 {
			return fmt.Errorf("%w: question %q does not allow multiple selections", ErrInvalidArgument, q.ID)
		}
		if len(selVals) > 0 && customVal != "" && !isOtherOptionNeedle(selVals[0]) {
			return fmt.Errorf("%w: question %q does not allow multiple selections", ErrInvalidArgument, q.ID)
		}
	}
	if len(q.Options) > 0 {
		if q.OtherFieldID != "" {
			for _, v := range selVals {
				if !questionHasOption(q, v) {
					return fmt.Errorf("%w: invalid option %q for question %q", ErrInvalidArgument, v, q.ID)
				}
			}
			for _, v := range rawVals {
				if !validateOptionAny(q, v) {
					return fmt.Errorf("%w: invalid option %v for question %q", ErrInvalidArgument, v, q.ID)
				}
			}
		} else if !q.FreeText {
			for _, v := range selVals {
				if !questionHasOption(q, v) {
					return fmt.Errorf("%w: invalid option %q for question %q", ErrInvalidArgument, v, q.ID)
				}
			}
			if customVal != "" && !questionHasOption(q, customVal) {
				return fmt.Errorf("%w: invalid option %q for question %q", ErrInvalidArgument, customVal, q.ID)
			}
			for _, v := range rawVals {
				if !validateOptionAny(q, v) {
					return fmt.Errorf("%w: invalid option %v for question %q", ErrInvalidArgument, v, q.ID)
				}
			}
		}
	}
	prop := schemaProps[strings.TrimSpace(q.ID)]
	otherProp := schemaProps[strings.TrimSpace(q.OtherFieldID)]
	if err := validateTypedValues(q, selVals, customVal, rawVals, otherVals, prop, otherProp); err != nil {
		return err
	}
	return nil
}

func validateOptionAny(q PromptQuestion, v any) bool {
	if s, ok := v.(string); ok {
		return questionHasOption(q, s)
	}
	if q.Type == "boolean" || q.Type == "integer" || q.Type == "number" {
		if s, ok := formatTypedOptionCandidate(q.Type, v); ok {
			return questionHasOption(q, s)
		}
	}
	return false
}

func formatTypedOptionCandidate(qType string, v any) (string, bool) {
	switch qType {
	case "boolean":
		b, ok := v.(bool)
		if !ok {
			return "", false
		}
		return strconv.FormatBool(b), true
	case "integer":
		f, ok := toFloat64(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return "", false
		}
		return strconv.FormatInt(int64(f), 10), true
	case "number":
		f, ok := toFloat64(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", false
		}
		return formatPromptNumber(f), true
	default:
		return "", false
	}
}

func validateTypedValues(
	q PromptQuestion,
	selVals []string,
	customVal string,
	rawVals []any,
	otherVals []any,
	prop map[string]any,
	otherProp map[string]any,
) error {
	var primary []any
	for _, s := range selVals {
		if len(q.Options) > 0 {
			s = canonicalOptionValue(q, s)
		}
		primary = append(primary, s)
	}
	if q.OtherFieldID == "" && customVal != "" {
		cv := customVal
		if len(q.Options) > 0 && !q.FreeText {
			cv = canonicalOptionValue(q, cv)
		}
		primary = append(primary, cv)
	}
	if len(primary) == 0 {
		for _, v := range rawVals {
			if s, ok := v.(string); ok && len(q.Options) > 0 {
				v = canonicalOptionValue(q, s)
			}
			primary = append(primary, v)
		}
	}
	switch q.Type {
	case "boolean":
		for _, v := range primary {
			if _, ok := coerceBoolValue(v); !ok {
				return fmt.Errorf("%w: invalid boolean value %v for question %q", ErrInvalidArgument, v, q.ID)
			}
		}
	case "integer":
		for _, v := range primary {
			n, ok := coerceIntValue(v)
			if !ok {
				return fmt.Errorf("%w: invalid integer value %v for question %q", ErrInvalidArgument, v, q.ID)
			}
			if err := checkNumericBounds(q.ID, float64(n), prop); err != nil {
				return err
			}
		}
	case "number":
		for _, v := range primary {
			f, ok := coerceFloatValue(v)
			if !ok {
				return fmt.Errorf("%w: invalid number value %v for question %q", ErrInvalidArgument, v, q.ID)
			}
			if err := checkNumericBounds(q.ID, f, prop); err != nil {
				return err
			}
		}
	case "string":
		for _, v := range primary {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("%w: invalid string value %v for question %q", ErrInvalidArgument, v, q.ID)
			}
			if err := checkStringBounds(q.ID, s, prop); err != nil {
				return err
			}
		}
	case "array":
		if len(primary) > 0 {
			if err := checkArrayBounds(q.ID, len(primary), prop); err != nil {
				return err
			}
			itemProp := fieldAs[map[string]any](prop, "items")
			for _, v := range primary {
				if err := validateArrayElement(q.ID, q.ItemType, v, itemProp); err != nil {
					return err
				}
			}
		}
	}
	if q.OtherFieldID != "" {
		if customVal != "" {
			if err := checkStringBounds(q.OtherFieldID, customVal, otherProp); err != nil {
				return err
			}
		}
		for _, v := range otherVals {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("%w: invalid string value %v for question %q", ErrInvalidArgument, v, q.OtherFieldID)
			}
			if err := checkStringBounds(q.OtherFieldID, s, otherProp); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateArrayElement(qid, itemType string, v any, itemProp map[string]any) error {
	switch itemType {
	case "boolean":
		if _, ok := coerceBoolValue(v); !ok {
			return fmt.Errorf("%w: invalid boolean item %v for question %q", ErrInvalidArgument, v, qid)
		}
	case "integer":
		n, ok := coerceIntValue(v)
		if !ok {
			return fmt.Errorf("%w: invalid integer item %v for question %q", ErrInvalidArgument, v, qid)
		}
		return checkNumericBounds(qid, float64(n), itemProp)
	case "number":
		f, ok := coerceFloatValue(v)
		if !ok {
			return fmt.Errorf("%w: invalid number item %v for question %q", ErrInvalidArgument, v, qid)
		}
		return checkNumericBounds(qid, f, itemProp)
	case "string":
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%w: invalid string item %v for question %q", ErrInvalidArgument, v, qid)
		}
		return checkStringBounds(qid, s, itemProp)
	}
	return nil
}

func checkNumericBounds(qid string, val float64, prop map[string]any) error {
	if len(prop) == 0 {
		return nil
	}
	if minV, ok := toFloat64(prop["minimum"]); ok && val < minV {
		return fmt.Errorf("%w: value %v below minimum %v for question %q", ErrInvalidArgument, val, minV, qid)
	}
	if maxV, ok := toFloat64(prop["maximum"]); ok && val > maxV {
		return fmt.Errorf("%w: value %v above maximum %v for question %q", ErrInvalidArgument, val, maxV, qid)
	}
	if exMin, ok := toFloat64(prop["exclusiveMinimum"]); ok && val <= exMin {
		return fmt.Errorf("%w: value %v must be greater than %v for question %q", ErrInvalidArgument, val, exMin, qid)
	}
	if exMax, ok := toFloat64(prop["exclusiveMaximum"]); ok && val >= exMax {
		return fmt.Errorf("%w: value %v must be less than %v for question %q", ErrInvalidArgument, val, exMax, qid)
	}
	return nil
}

func checkStringBounds(qid, val string, prop map[string]any) error {
	if len(prop) == 0 {
		return nil
	}
	n := utf8.RuneCountInString(val)
	if minLen, ok := toFloat64(prop["minLength"]); ok && float64(n) < minLen {
		return fmt.Errorf("%w: value shorter than minLength %v for question %q", ErrInvalidArgument, minLen, qid)
	}
	if maxLen, ok := toFloat64(prop["maxLength"]); ok && float64(n) > maxLen {
		return fmt.Errorf("%w: value longer than maxLength %v for question %q", ErrInvalidArgument, maxLen, qid)
	}
	return nil
}

func checkArrayBounds(qid string, count int, prop map[string]any) error {
	if len(prop) == 0 {
		return nil
	}
	if minItems, ok := toFloat64(prop["minItems"]); ok && float64(count) < minItems {
		return fmt.Errorf("%w: fewer than minItems %v selected for question %q", ErrInvalidArgument, minItems, qid)
	}
	if maxItems, ok := toFloat64(prop["maxItems"]); ok && float64(count) > maxItems {
		return fmt.Errorf("%w: more than maxItems %v selected for question %q", ErrInvalidArgument, maxItems, qid)
	}
	return nil
}

// ClearSessionRules discards all in-memory session-scoped approval rules for sessionID.
func (r *PromptRegistry) ClearSessionRules(sessionID string) {
	if sid := strings.TrimSpace(sessionID); sid != "" {
		r.mu.Lock()
		delete(r.sessionRules, sid)
		r.mu.Unlock()
	}
}

// MatchRule checks in-memory session rules followed by SQLite project rules.
func (r *PromptRegistry) MatchRule(ctx context.Context, sessionID, projectKey string, prompt PendingPrompt) (PermissionRule, bool, error) {
	if !prompt.CanAutoApprove() {
		return PermissionRule{}, false, nil
	}
	r.mu.Lock()
	sessRules := slices.Clone(r.sessionRules[sessionID])
	r.mu.Unlock()
	if rule, ok := findMatchingRule(sessRules, prompt); ok {
		return rule, true, nil
	}
	normProject := NormalizeProjectKey(projectKey)
	if normProject == "" || r.db == nil {
		return PermissionRule{}, false, nil
	}
	rules, err := r.ListProjectRules(ctx, normProject)
	if err != nil {
		return PermissionRule{}, false, err
	}
	rule, ok := findMatchingRule(rules, prompt)
	return rule, ok, nil
}

func findMatchingRule(rules []PermissionRule, prompt PendingPrompt) (PermissionRule, bool) {
	if idx := slices.IndexFunc(rules, func(rule PermissionRule) bool { return ruleMatchesPrompt(rule, prompt) }); idx >= 0 {
		return rules[idx], true
	}
	return PermissionRule{}, false
}

// ListProjectRules returns persisted SQLite project permission rules, filtered by projectKey when non-empty.
func (r *PromptRegistry) ListProjectRules(ctx context.Context, projectKey string) ([]PermissionRule, error) {
	if r.db == nil {
		return []PermissionRule{}, nil
	}
	if err := r.ensurePermissionRulesTable(ctx); err != nil {
		return nil, err
	}
	query := `SELECT id, project_key, tool_name, action_pattern, created_at FROM chat_permission_rules`
	var args []any
	if normProject := NormalizeProjectKey(projectKey); normProject != "" {
		query += ` WHERE project_key = ?`
		args = append(args, normProject)
	}
	rows, err := r.db.QueryContext(ctx, query+` ORDER BY created_at DESC, id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PermissionRule{}
	for rows.Next() {
		rule, serr := scanProjectRule(rows.Scan)
		if serr != nil {
			return nil, serr
		}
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
		if idx := slices.IndexFunc(rules, func(rule PermissionRule) bool { return rule.ID == id }); idx >= 0 {
			r.sessionRules[sid] = slices.Delete(rules, idx, idx+1)
			r.mu.Unlock()
			return nil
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
	if r.schemaReady || r.db == nil {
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
	ctx context.Context, projectKey, toolName, actionPattern string,
) (PermissionRule, bool, error) {
	if err := r.ensurePermissionRulesTable(ctx); err != nil {
		return PermissionRule{}, false, err
	}
	normProject := NormalizeProjectKey(projectKey)
	normTool := normalizeToolKey(toolName)
	normPattern := normalizeActionPattern(actionPattern)
	ruleID := newChatID("prule")
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO chat_permission_rules (id, project_key, tool_name, action_pattern, created_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(project_key, tool_name, action_pattern) DO NOTHING`,
		ruleID, normProject, normTool, normPattern, chatjournal.FormatTime(r.nowFn()),
	)
	if err != nil {
		return PermissionRule{}, false, err
	}
	n, _ := res.RowsAffected()
	inserted := n > 0
	rule, err := scanProjectRule(r.db.QueryRowContext(ctx, `
		SELECT id, project_key, tool_name, action_pattern, created_at FROM chat_permission_rules
		WHERE project_key = ? AND tool_name = ? AND action_pattern = ?`,
		normProject, normTool, normPattern,
	).Scan)
	if err != nil {
		if inserted {
			return PermissionRule{ID: ruleID}, true, err
		}
		return PermissionRule{}, false, err
	}
	return rule, inserted, nil
}

func (r *PromptRegistry) deleteProjectRuleBackground(ruleID string) {
	if r == nil || r.db == nil || strings.TrimSpace(ruleID) == "" {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = r.db.ExecContext(bgCtx, `DELETE FROM chat_permission_rules WHERE id = ?`, ruleID)
}

func scanProjectRule(scan func(...any) error) (PermissionRule, error) {
	var rule PermissionRule
	var createdRaw string
	if err := scan(&rule.ID, &rule.ProjectKey, &rule.ToolName, &rule.ActionPattern, &createdRaw); err != nil {
		return PermissionRule{}, err
	}
	rule.Scope = string(PromptScopeProject)
	rule.CreatedAt = chatjournal.ParseTime(createdRaw)
	return rule, nil
}

func (r *PromptRegistry) addSessionRuleLocked(sessionID, projectKey, toolName, actionPattern string, now time.Time) PermissionRule {
	normTool, normPattern := normalizeToolKey(toolName), normalizeActionPattern(actionPattern)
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

func buildPromptFromInboundRequest(sessionID, epoch, turnID, projectKey string, req adapters.InboundRequest) PendingPrompt {
	var body map[string]any
	if len(req.Payload) > 0 {
		_ = json.Unmarshal(req.Payload, &body)
	}
	inMap, tc := fieldAs[map[string]any](body, "input"), fieldAs[map[string]any](body, "toolCall")
	kind := classifyInboundPromptKind(req, body)
	toolName := firstNonEmpty(
		req.ToolName, firstNonEmptyString(body, "tool_name", "toolName"),
		firstNonEmptyString(tc, "kind", "title"), req.Method, req.Kind,
	)
	warn := strings.TrimSpace(req.SecurityWarning)
	riskLevel := firstNonEmptyString(body, "risk_level", "riskLevel")
	if warn != "" && riskLevel == "" {
		riskLevel = "L3"
	}
	normProject := NormalizeProjectKey(projectKey)

	p := PendingPrompt{
		PromptID:   newChatID("prm"),
		RequestID:  strings.TrimSpace(req.RequestID),
		SessionID:  sessionID,
		Epoch:      epoch,
		TurnItemID: turnID,
		ToolUseID: firstNonEmpty(
			req.ToolUseID, firstNonEmptyString(body, "tool_use_id", "toolCallId"), firstNonEmptyString(tc, "toolCallId", "id"),
		),
		ToolName:      toolName,
		ActionPattern: firstNonEmptyString(body, "action_pattern", "pattern"),
		ProjectKey:    normProject,
		Kind:          kind,
		Status:        PromptStatusPending,
		RiskLevel:     riskLevel,
		Title:         firstNonEmpty(firstNonEmptyString(body, "title", "header"), firstNonEmptyString(tc, "title"), toolName),
		Summary: firstNonEmpty(
			firstNonEmptyString(body, "summary", "message", "reason", "decision_reason", "description"),
			firstNonEmptyString(inMap, "toolSummary", "tool_summary", "ToolSummary", "description", "prompt"),
			firstNonEmptyString(fieldAs[map[string]any](tc, "rawInput"), "toolSummary", "tool_summary", "ToolSummary", "description"),
			warn,
		),
		CommandPreview: firstNonEmpty(
			firstNonEmptyString(body, "command_preview", "command", "cmd", "url"),
			firstNonEmptyString(inMap, "command", "cmd", "file_path", "path"),
			firstNonEmptyString(fieldAs[map[string]any](tc, "rawInput"), "command", "CommandLine", "path"),
		),
		DiffPreview:     firstNonEmptyString(body, "diff_preview", "diff"),
		SecurityWarning: warn,
		RequiresUserInteraction: req.RequiresUserInteraction || kind != PromptKindApproval || warn != "" ||
			strings.EqualFold(strings.TrimSpace(req.Kind), "extension_ui_request"),
		Questions:  extractInboundQuestions(body, req.Payload),
		RawPayload: bytes.Clone(req.Payload),
	}
	p.AllowSession = p.CanAutoApprove()
	p.AllowProject = p.CanAutoApprove() && normProject != ""
	return p
}

func classifyInboundPromptKind(req adapters.InboundRequest, body map[string]any) PromptKind {
	k, m := strings.ToLower(strings.TrimSpace(req.Kind)), strings.ToLower(strings.TrimSpace(req.Method))
	switch {
	case k == "question" || strings.TrimSpace(req.ToolName) == "AskUserQuestion" || m == "item/tool/requestuserinput":
		return PromptKindQuestion
	case k == "form" || k == "elicitation" || m == "elicitation/create" || m == "mcpserver/elicitation/request":
		return PromptKindForm
	case k == "extension_ui_request":
		if ext := strings.ToLower(firstNonEmptyString(body, "method")); ext == "select" || ext == "input" || ext == "editor" {
			return PromptKindQuestion
		}
		return PromptKindApproval
	}
	if _, ok := body["questions"]; ok {
		return PromptKindQuestion
	}
	if _, ok := body["fields"]; ok {
		return PromptKindForm
	}
	if _, ok := body["requestedSchema"]; ok {
		return PromptKindForm
	}
	if _, ok := body["schema"]; ok {
		return PromptKindForm
	}
	if _, ok := body["inputSchema"]; ok {
		return PromptKindForm
	}
	return PromptKindApproval
}

func extractInboundQuestions(body map[string]any, rawPayload []byte) []PromptQuestion {
	tcRaw := fieldAs[map[string]any](fieldAs[map[string]any](body, "toolCall"), "rawInput")
	for _, list := range [][]any{
		fieldAs[[]any](body, "questions"),
		fieldAs[[]any](fieldAs[map[string]any](body, "input"), "questions"),
		fieldAs[[]any](tcRaw, "questions"),
		fieldAs[[]any](body, "fields"),
	} {
		if list != nil {
			return parseQuestionList(list)
		}
	}
	for _, schemaKey := range []string{"requestedSchema", "schema", "inputSchema"} {
		if schema := fieldAs[map[string]any](body, schemaKey); schema != nil {
			keyOrder := extractJSONObjectKeyOrder(rawPayload, schemaKey, "properties")
			return parseJSONSchemaQuestionsOrdered(schema, keyOrder)
		}
	}
	if method := strings.ToLower(firstNonEmptyString(body, "method")); method != "" {
		if rawOpts := fieldAs[[]any](body, "options"); rawOpts != nil {
			return []PromptQuestion{{
				ID: "q0", Header: firstNonEmptyString(body, "title"),
				Prompt:   firstNonEmptyString(body, "message", "title"),
				FreeText: method == "input" || method == "editor",
				Options:  parsePromptOptions(rawOpts),
			}}
		}
		if method == "input" || method == "editor" {
			promptText := firstNonEmptyString(body, "message", "placeholder", "prefill", "title")
			return []PromptQuestion{{
				ID:       "q0",
				Header:   firstNonEmptyString(body, "title"),
				Prompt:   promptText,
				FreeText: true,
			}}
		}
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
		rawID := firstRawNonBlankString(m, "id", "key")
		if rawID == "" {
			rawID = fmt.Sprintf("q%d", i)
		}
		q := PromptQuestion{
			ID:          rawID,
			Header:      firstNonEmptyString(m, "header", "title"),
			Prompt:      firstNonEmptyString(m, "question", "prompt", "description"),
			Type:        extractPromptSchemaType(m["type"]),
			Required:    anyBoolField(m, "required"),
			MultiSelect: anyBoolField(m, "multiSelect", "multi_select", "is_multi_select", "multiple"),
			FreeText:    anyBoolField(m, "free_text", "custom", "isOther", "is_other", "allowOther", "allow_other"),
			Secret:      anyBoolField(m, "isSecret", "is_secret", "secret"),
			Default:     normalizePromptDefault(m["default"]),
		}
		if q.Type == "multiselect" || q.Type == "array" {
			q.MultiSelect = true
		}
		if opts := fieldAs[[]any](m, "options"); opts != nil {
			q.Options = parsePromptOptions(opts)
		} else {
			opts, multi, itemType, inferredType := extractSchemaPropertyChoices(m, m)
			if len(opts) > 0 {
				q.Options = opts
			}
			if multi {
				q.MultiSelect = true
			}
			if itemType != "" {
				q.ItemType = itemType
			}
			if q.Type == "" && inferredType != "" {
				q.Type = inferredType
			}
		}
		if len(q.Options) == 0 && q.Type == "boolean" {
			q.Options = defaultBooleanOptions()
		}
		if len(q.Options) == 0 && !explicitFalseBoolField(m, "free_text", "custom", "isOther", "is_other") {
			q.FreeText = true
		}
		for _, w := range fieldAs[[]any](m, "when") {
			if wm, ok := w.(map[string]any); ok {
				q.When = append(q.When, WhenCondition{
					Key: firstNonEmptyString(wm, "key"), Op: firstNonEmptyString(wm, "op"), Value: wm["value"],
				})
			}
		}
		out = append(out, q)
	}
	return out
}

func parseJSONSchemaQuestions(schema map[string]any) []PromptQuestion {
	return parseJSONSchemaQuestionsOrdered(schema, nil)
}

func parseJSONSchemaQuestionsOrdered(schema map[string]any, keyOrder []string) []PromptQuestion {
	props := fieldAs[map[string]any](schema, "properties")
	if len(props) == 0 {
		return nil
	}
	reqSet := make(map[string]bool)
	for _, r := range fieldAs[[]any](schema, "required") {
		if s, ok := r.(string); ok {
			reqSet[s] = true
		}
	}
	keys := orderedSchemaKeys(props, keyOrder)
	foldedOther := make(map[string]bool)
	resolved := make(map[string]map[string]any, len(keys))
	for _, k := range keys {
		if pm := fieldAs[map[string]any](props, k); pm != nil {
			resolved[k] = resolvePromptSchemaNode(schema, pm, 0)
		}
	}
	out := make([]PromptQuestion, 0, len(keys))
	for _, k := range keys {
		if foldedOther[k] {
			continue
		}
		pm := resolved[k]
		if pm == nil {
			continue
		}
		opts, multi, itemType, inferredType := extractSchemaPropertyChoices(schema, pm)
		qType := extractPromptSchemaType(pm["type"])
		if qType == "" {
			qType = inferredType
		}
		if qType == "array" {
			multi = true
		}
		if len(opts) == 0 && qType == "boolean" {
			opts = defaultBooleanOptions()
		}
		freeText := len(opts) == 0 || anyBoolField(pm, "x-allow-other", "allowOther", "allow_other", "free_text", "custom")
		otherFieldID := ""
		if len(opts) > 0 {
			otherKey := k + "_other"
			if otherPM := resolved[otherKey]; otherPM != nil && !reqSet[otherKey] && isFoldableOtherProperty(schema, otherPM) {
				freeText = true
				otherFieldID = otherKey
				foldedOther[otherKey] = true
			}
		}
		isSecret := anyBoolField(pm, "isSecret", "is_secret", "secret", "writeOnly") ||
			strings.EqualFold(firstNonEmptyString(pm, "format"), "password")
		q := PromptQuestion{
			ID:           k,
			Header:       firstNonEmptyString(pm, "title"),
			Prompt:       firstNonEmptyString(pm, "description", "title"),
			Type:         qType,
			ItemType:     itemType,
			Required:     reqSet[k],
			MultiSelect:  multi,
			FreeText:     freeText,
			Secret:       isSecret,
			OtherFieldID: otherFieldID,
			Default:      normalizePromptDefault(pm["default"]),
			Options:      opts,
		}
		out = append(out, q)
	}
	return out
}

func defaultBooleanOptions() []PromptOption {
	return []PromptOption{
		{ID: "true", Label: "True"},
		{ID: "false", Label: "False"},
	}
}

func isFoldableOtherProperty(root, pm map[string]any) bool {
	if pm == nil {
		return false
	}
	opts, _, _, _ := extractSchemaPropertyChoices(root, pm)
	if len(opts) > 0 {
		return false
	}
	t := extractPromptSchemaType(pm["type"])
	return t == "" || t == "string"
}

func extractSchemaPropertyChoices(root, pm map[string]any) (opts []PromptOption, multi bool, itemType string, inferredType string) {
	if pm == nil {
		return nil, false, "", ""
	}
	pType := extractPromptSchemaType(pm["type"])
	if pType == "array" {
		if items := fieldAs[map[string]any](pm, "items"); items != nil {
			resItems := resolvePromptSchemaNode(root, items, 0)
			iOpts, _, _, iInferred := extractSchemaScalarChoices(resItems, pm["enumNames"])
			iType := extractPromptSchemaType(resItems["type"])
			if iType == "" {
				iType = iInferred
			}
			return iOpts, true, iType, "array"
		}
		return nil, true, "", "array"
	}
	return extractSchemaScalarChoices(pm, pm["enumNames"])
}

func extractSchemaScalarChoices(pm map[string]any, fallbackEnumNames any) ([]PromptOption, bool, string, string) {
	if rawOneOf := fieldAs[[]any](pm, "oneOf"); len(rawOneOf) > 0 {
		if opts, inferred := parseSchemaChoiceBranches(rawOneOf); len(opts) > 0 {
			return opts, false, "", inferred
		}
	}
	if rawAnyOf := fieldAs[[]any](pm, "anyOf"); len(rawAnyOf) > 0 {
		if opts, inferred := parseSchemaChoiceBranches(rawAnyOf); len(opts) > 0 {
			return opts, false, "", inferred
		}
	}
	if enumVals := fieldAs[[]any](pm, "enum"); len(enumVals) > 0 {
		enumNames, _ := pm["enumNames"].([]any)
		if len(enumNames) == 0 {
			enumNames, _ = fallbackEnumNames.([]any)
		}
		opts := make([]PromptOption, 0, len(enumVals))
		var rawVals []any
		for i, ev := range enumVals {
			if ev == nil {
				continue
			}
			rawVals = append(rawVals, ev)
			id := formatSchemaScalar(ev)
			label := id
			if i < len(enumNames) {
				if name, ok := enumNames[i].(string); ok && strings.TrimSpace(name) != "" {
					label = strings.TrimSpace(name)
				}
			}
			cleanLabel, rec := stripRecommendedTag(label)
			opts = append(opts, PromptOption{ID: id, Label: cleanLabel, Recommended: rec})
		}
		return opts, false, "", inferScalarSliceType(rawVals)
	}
	return nil, false, "", ""
}

func parseSchemaChoiceBranches(branches []any) ([]PromptOption, string) {
	opts := make([]PromptOption, 0, len(branches))
	var rawVals []any
	for _, raw := range branches {
		bm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		val, hasVal := bm["const"]
		if !hasVal {
			if evs := fieldAs[[]any](bm, "enum"); len(evs) == 1 && evs[0] != nil {
				val, hasVal = evs[0], true
			}
		}
		if !hasVal || val == nil {
			continue
		}
		rawVals = append(rawVals, val)
		id := formatSchemaScalar(val)
		title := firstNonEmptyString(bm, "title", "label", "name")
		desc := firstNonEmptyString(bm, "description")
		label := title
		if label == "" {
			label = desc
			desc = ""
		} else if desc == label {
			desc = ""
		}
		if label == "" {
			label = id
		}
		cleanLabel, rec := stripRecommendedTag(label)
		opts = append(opts, PromptOption{
			ID:          id,
			Label:       cleanLabel,
			Description: desc,
			Recommended: rec || anyBoolField(bm, "recommended"),
		})
	}
	return opts, inferScalarSliceType(rawVals)
}

func resolvePromptSchemaNode(root, node map[string]any, depth int) map[string]any {
	if node == nil || depth > 8 {
		return node
	}
	cur := node
	if ref := firstNonEmptyString(cur, "$ref"); strings.HasPrefix(ref, "#/") {
		if target := lookupLocalSchemaRef(root, ref); target != nil {
			merged := make(map[string]any, len(target)+len(cur))
			maps.Copy(merged, target)
			for k, v := range cur {
				if k != "$ref" {
					merged[k] = v
				}
			}
			cur = resolvePromptSchemaNode(root, merged, depth+1)
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		branches := fieldAs[[]any](cur, key)
		if len(branches) < 2 {
			continue
		}
		if inner := unwrapNullableSchemaBranches(root, branches, depth+1); inner != nil {
			merged := make(map[string]any, len(inner)+len(cur))
			maps.Copy(merged, inner)
			for k, v := range cur {
				if k != key {
					merged[k] = v
				}
			}
			return resolvePromptSchemaNode(root, merged, depth+1)
		}
	}
	return cur
}

func unwrapNullableSchemaBranches(root map[string]any, branches []any, depth int) map[string]any {
	sawNull := false
	var nonNull map[string]any
	nonNullCount := 0
	for _, raw := range branches {
		bm, ok := raw.(map[string]any)
		if !ok {
			return nil
		}
		if _, hasConst := bm["const"]; hasConst {
			return nil
		}
		res := resolvePromptSchemaNode(root, bm, depth)
		if isNullOnlySchema(res) {
			sawNull = true
			continue
		}
		nonNull = res
		nonNullCount++
	}
	if sawNull && nonNullCount == 1 {
		return nonNull
	}
	return nil
}

func isNullOnlySchema(node map[string]any) bool {
	if node == nil {
		return false
	}
	if s, ok := node["type"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "null") {
		return true
	}
	if evs := fieldAs[[]any](node, "enum"); len(evs) == 1 && evs[0] == nil {
		return true
	}
	return false
}

func lookupLocalSchemaRef(root map[string]any, ref string) map[string]any {
	if root == nil || !strings.HasPrefix(ref, "#/") {
		return nil
	}
	var cur any = root
	for _, seg := range strings.Split(ref[2:], "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[seg]
	}
	out, _ := cur.(map[string]any)
	return out
}

func extractPromptSchemaType(raw any) string {
	switch t := raw.(type) {
	case string:
		norm := strings.ToLower(strings.TrimSpace(t))
		if norm == "null" {
			return ""
		}
		return norm
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok {
				norm := strings.ToLower(strings.TrimSpace(s))
				if norm != "" && norm != "null" {
					return norm
				}
			}
		}
	}
	return ""
}

func stripRecommendedTag(label string) (string, bool) {
	s := strings.TrimSpace(label)
	if s == "" {
		return "", false
	}
	low := strings.ToLower(s)
	for _, prefix := range []string{"(recommended)", "[recommended]", "（推荐）", "(推荐)"} {
		if strings.HasPrefix(low, prefix) {
			rest := strings.TrimSpace(s[len(prefix):])
			rest = strings.TrimLeft(rest, ":-–— ")
			if rest != "" {
				return rest, true
			}
			return s, true
		}
	}
	for _, suffix := range []string{"(recommended)", "[recommended]", "（推荐）", "(推荐)"} {
		if strings.HasSuffix(low, suffix) {
			rest := strings.TrimSpace(s[:len(s)-len(suffix)])
			if rest != "" {
				return rest, true
			}
			return s, true
		}
	}
	return s, false
}

func orderedSchemaKeys(props map[string]any, keyOrder []string) []string {
	seen := make(map[string]bool, len(props))
	out := make([]string, 0, len(props))
	for _, k := range keyOrder {
		if _, ok := props[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == len(props) {
		return out
	}
	rest := make([]string, 0, len(props)-len(out))
	for k := range props {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.SortFunc(rest, compareNaturalKeys)
	return append(out, rest...)
}

func compareNaturalKeys(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da := a[ia] >= '0' && a[ia] <= '9'
		db := b[ib] >= '0' && b[ib] <= '9'
		if da && db {
			ea, eb := ia, ib
			for ea < len(a) && a[ea] >= '0' && a[ea] <= '9' {
				ea++
			}
			for eb < len(b) && b[eb] >= '0' && b[eb] <= '9' {
				eb++
			}
			na := strings.TrimLeft(a[ia:ea], "0")
			nb := strings.TrimLeft(b[ib:eb], "0")
			if len(na) != len(nb) {
				return cmp.Compare(len(na), len(nb))
			}
			if na != nb {
				return cmp.Compare(na, nb)
			}
			if (ea - ia) != (eb - ib) {
				return cmp.Compare(ea-ia, eb-ib)
			}
			ia, ib = ea, eb
			continue
		}
		if a[ia] != b[ib] {
			return cmp.Compare(a[ia], b[ib])
		}
		ia++
		ib++
	}
	return cmp.Compare(len(a), len(b))
}

func extractJSONObjectKeyOrder(raw []byte, path ...string) []string {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if !descendJSONObjectPath(dec, path) {
		return nil
	}
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil
	}
	var keys []string
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil
		}
		k, ok := kt.(string)
		if !ok {
			return nil
		}
		keys = append(keys, k)
		if !skipJSONValue(dec) {
			return nil
		}
	}
	return keys
}

func descendJSONObjectPath(dec *json.Decoder, path []string) bool {
	for _, target := range path {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		delim, ok := tok.(json.Delim)
		if !ok || delim != '{' {
			return false
		}
		found := false
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return false
			}
			k, ok := kt.(string)
			if !ok {
				return false
			}
			if k == target {
				found = true
				break
			}
			if !skipJSONValue(dec) {
				return false
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func skipJSONValue(dec *json.Decoder) bool {
	var raw json.RawMessage
	return dec.Decode(&raw) == nil
}

func extractSchemaPropertiesFromPayload(raw []byte) map[string]map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	var schema map[string]any
	for _, k := range []string{"requestedSchema", "schema", "inputSchema"} {
		if s := fieldAs[map[string]any](body, k); s != nil {
			schema = s
			break
		}
	}
	if schema == nil {
		return nil
	}
	props := fieldAs[map[string]any](schema, "properties")
	if len(props) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(props))
	for k, v := range props {
		if pm, ok := v.(map[string]any); ok {
			out[k] = resolvePromptSchemaNode(schema, pm, 0)
		}
	}
	return out
}

func formatSchemaScalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return formatPromptNumber(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

func formatPromptNumber(f float64) string {
	if math.Trunc(f) == f && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func inferScalarSliceType(vals []any) string {
	if len(vals) == 0 {
		return ""
	}
	allBool, allInt, allNum := true, true, true
	for _, v := range vals {
		switch x := v.(type) {
		case bool:
			allInt, allNum = false, false
		case float64:
			allBool = false
			if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x {
				allInt = false
			}
		case int, int64:
			allBool = false
		default:
			return "string"
		}
	}
	if allBool {
		return "boolean"
	}
	if allInt {
		return "integer"
	}
	if allNum {
		return "number"
	}
	return "string"
}

func normalizePromptDefault(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case string, bool, float64, int, int64:
		return x
	case []string:
		return slices.Clone(x)
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if item != nil {
				out = append(out, formatSchemaScalar(item))
			}
		}
		return out
	default:
		return nil
	}
}

func parsePromptOptions(raw []any) []PromptOption {
	out := make([]PromptOption, 0, len(raw))
	for _, item := range raw {
		switch v := item.(type) {
		case string:
			clean, rec := stripRecommendedTag(v)
			out = append(out, PromptOption{ID: v, Label: clean, Recommended: rec})
		case map[string]any:
			id := firstNonEmpty(
				scalarMapString(v, "id"), scalarMapString(v, "value"), scalarMapString(v, "const"),
				scalarMapString(v, "optionId"), scalarMapString(v, "label"), scalarMapString(v, "title"), scalarMapString(v, "name"),
			)
			label := firstNonEmpty(
				scalarMapString(v, "label"), scalarMapString(v, "title"), scalarMapString(v, "name"),
				scalarMapString(v, "value"), scalarMapString(v, "const"), scalarMapString(v, "id"),
			)
			if id != "" || label != "" {
				cleanLabel, rec := stripRecommendedTag(label)
				desc := firstNonEmptyString(v, "description")
				if desc == label || desc == cleanLabel {
					desc = ""
				}
				out = append(out, PromptOption{
					ID: id, Label: cleanLabel,
					Description: desc, Recommended: rec || anyBoolField(v, "recommended"),
				})
			}
		}
	}
	return out
}

func scalarMapString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case bool, float64, int, int64:
		return formatSchemaScalar(x)
	default:
		return ""
	}
}

func explicitFalseBoolField(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if b, ok := m[k].(bool); ok && !b {
			return true
		}
	}
	return false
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
	if decision == "approve" {
		return PromptStatusAnswered
	}
	if decision == "reject" {
		return PromptStatusRejected
	}
	return PromptStatusCancelled
}

func buildResolutionRecord(
	p PendingPrompt, decision string, scope PromptScope, feedback string, req PromptResolveRequest, ruleID string,
) PromptResolution {
	return PromptResolution{
		PromptID: p.PromptID, SessionID: p.SessionID, Decision: decision, Scope: scope,
		OptionID: strings.TrimSpace(req.OptionID), Feedback: feedback,
		Answers: cloneStringSliceMap(req.Answers), CustomAnswers: maps.Clone(req.CustomAnswers),
		FormResponse: maps.Clone(req.FormResponse), UpdatedInput: bytes.Clone(req.UpdatedInput), RuleID: ruleID,
	}
}

func decisionFromResolution(
	p PendingPrompt, decision string, scope PromptScope, feedback string, req PromptResolveRequest,
) adapters.InboundDecision {
	if decision == "reject" {
		return adapters.InboundDecision{Cancel: feedback == "", Reason: feedback}
	}
	if decision == "cancel" {
		return adapters.InboundDecision{Cancel: true, Reason: feedback}
	}
	qByID := indexQuestions(p.Questions)
	formResp, answersByID := buildFormResponse(p, qByID, req)
	updatedInput := bytes.Clone(req.UpdatedInput)
	if len(updatedInput) == 0 && p.ToolName == "AskUserQuestion" && len(answersByID) > 0 {
		updatedInput = buildAskUserUpdatedInput(p, qByID, answersByID)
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
		Allow: true, AllowForSession: scope == PromptScopeSession || scope == PromptScopeProject,
		OptionID: optionID, UpdatedInput: updatedInput, FormResponse: formResp,
	}
}

func indexQuestions(questions []PromptQuestion) map[string]PromptQuestion {
	out := make(map[string]PromptQuestion, len(questions)*2)
	for _, q := range questions {
		out[q.ID] = q
		if clean := strings.TrimSpace(q.ID); clean != "" && clean != q.ID {
			if _, exists := out[clean]; !exists {
				out[clean] = q
			}
		}
	}
	return out
}

func resolveQuestionMetaKey(qMeta map[string]PromptQuestion, rawKey string) (PromptQuestion, string) {
	if q, ok := qMeta[rawKey]; ok {
		return q, q.ID
	}
	if clean := strings.TrimSpace(rawKey); clean != "" {
		if q, ok := qMeta[clean]; ok {
			return q, q.ID
		}
	}
	return PromptQuestion{}, rawKey
}

func buildFormResponse(
	p PendingPrompt, qMeta map[string]PromptQuestion, req PromptResolveRequest,
) (map[string]any, map[string][]string) {
	formResp := maps.Clone(req.FormResponse)
	if p.Kind == PromptKindForm && formResp == nil {
		formResp = make(map[string]any)
	}
	answersByID := make(map[string][]string)
	selectedByID := make(map[string][]string)
	for rawKey, vals := range req.Answers {
		q, k := resolveQuestionMetaKey(qMeta, rawKey)
		for _, v := range vals {
			if clean := strings.TrimSpace(v); clean != "" {
				canon := clean
				if len(q.Options) > 0 {
					canon = canonicalOptionValue(q, clean)
				}
				selectedByID[k] = append(selectedByID[k], canon)
			}
		}
	}
	customByID := make(map[string]string)
	for rawKey, txt := range req.CustomAnswers {
		_, k := resolveQuestionMetaKey(qMeta, rawKey)
		if clean := strings.TrimSpace(txt); clean != "" {
			customByID[k] = clean
		}
	}

	keys := make(map[string]struct{}, len(selectedByID)+len(customByID))
	for k := range selectedByID {
		keys[k] = struct{}{}
	}
	for k := range customByID {
		keys[k] = struct{}{}
	}
	if len(keys) == 0 {
		return formResp, answersByID
	}
	if formResp == nil {
		formResp = make(map[string]any, len(keys)+1)
	}
	answersObj := make(map[string]any, len(keys))
	for k := range keys {
		q := qMeta[k]
		sel := selectedByID[k]
		custom := customByID[k]

		if q.OtherFieldID != "" {
			if len(sel) > 0 {
				if _, exists := formResp[k]; !exists {
					formResp[k] = encodeFormFieldValue(q, sel)
				}
			}
			if custom != "" {
				if _, exists := formResp[q.OtherFieldID]; !exists {
					formResp[q.OtherFieldID] = custom
				}
				if len(sel) == 0 {
					if otherOptID := findOtherOptionID(q); otherOptID != "" {
						if _, exists := formResp[k]; !exists {
							formResp[k] = encodeFormFieldValue(q, []string{otherOptID})
						}
					}
				}
			}
			combined := slices.Clone(sel)
			if custom != "" {
				combined = append(combined, custom)
			}
			answersByID[k] = combined
			answersObj[k] = combined
			continue
		}

		combined := slices.Clone(sel)
		if custom != "" {
			combined = append(combined, custom)
		}
		answersByID[k] = combined
		answersObj[k] = combined
		if _, exists := formResp[k]; !exists {
			formResp[k] = encodeFormFieldValue(q, combined)
		}
	}
	if p.Kind == PromptKindQuestion {
		if _, exists := formResp["answers"]; !exists {
			formResp["answers"] = answersObj
		}
	}
	return formResp, answersByID
}

func encodeFormFieldValue(q PromptQuestion, vals []string) any {
	if q.MultiSelect || q.Type == "array" || len(vals) > 1 {
		if q.ItemType == "boolean" || q.ItemType == "integer" || q.ItemType == "number" {
			out := make([]any, len(vals))
			for i, v := range vals {
				out[i] = coerceScalarForType(q.ItemType, v)
			}
			return out
		}
		return slices.Clone(vals)
	}
	if len(vals) == 1 {
		return coerceScalarForType(q.Type, vals[0])
	}
	return nil
}

func coerceScalarForType(qType, raw string) any {
	switch qType {
	case "boolean":
		if b, ok := coerceBoolValue(raw); ok {
			return b
		}
	case "integer":
		if n, ok := coerceIntValue(raw); ok {
			return n
		}
	case "number":
		if f, ok := coerceFloatValue(raw); ok {
			return f
		}
	}
	return raw
}

func coerceBoolValue(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

func coerceIntValue(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x || x < -9223372036854775808.0 || x >= 9223372036854775808.0 {
			return 0, false
		}
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func coerceFloatValue(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func isOtherOptionNeedle(v string) bool {
	low := strings.ToLower(strings.TrimSpace(v))
	return low == "other" || low == "__other__"
}

func findOtherOptionID(q PromptQuestion) string {
	for _, opt := range q.Options {
		if isOtherOptionNeedle(opt.ID) {
			return opt.ID
		}
	}
	return ""
}

func buildAskUserUpdatedInput(
	p PendingPrompt, qByID map[string]PromptQuestion, answersByID map[string][]string,
) json.RawMessage {
	base := make(map[string]any)
	if len(p.RawPayload) > 0 {
		var body map[string]any
		if json.Unmarshal(p.RawPayload, &body) == nil {
			maps.Copy(base, fieldAs[map[string]any](body, "input"))
		}
	}
	flat := make(map[string]string, len(answersByID))
	for id, vals := range answersByID {
		q := qByID[id]
		key := firstNonEmpty(q.Prompt, q.Header, id)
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
	if json.Unmarshal(rawPayload, &req) != nil {
		return ""
	}
	var onceID, anyAllowID string
	for _, opt := range req.Options {
		if opt.OptionID == "" {
			continue
		}
		if preferAlways && opt.Kind == "allow_always" {
			return opt.OptionID
		}
		if opt.Kind == "allow_once" && onceID == "" {
			onceID = opt.OptionID
		} else if strings.HasPrefix(opt.Kind, "allow") && anyAllowID == "" {
			anyAllowID = opt.OptionID
		}
	}
	return firstNonEmpty(onceID, anyAllowID)
}

func ruleMatchesPrompt(rule PermissionRule, prompt PendingPrompt) bool {
	if !prompt.CanAutoApprove() {
		return false
	}
	ruleTool := normalizeToolKey(rule.ToolName)
	if ruleTool != "*" && ruleTool != normalizeToolKey(prompt.ToolName) {
		return false
	}
	pat := normalizeActionPattern(rule.ActionPattern)
	return pat == "*" || matchActionPattern(pat, firstNonEmpty(prompt.ActionPattern, prompt.CommandPreview))
}

func matchActionPattern(pattern, target string) bool {
	if pattern == "" || pattern == "*" {
		return true
	}
	if target == "" {
		return false
	}
	pi, ti, starIdx, matchIdx := 0, 0, -1, 0
	for ti < len(target) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == target[ti]) {
			pi++
			ti++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx, matchIdx = pi, ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func normalizeToolKey(raw string) string       { return strings.ToLower(strings.TrimSpace(raw)) }
func normalizeActionPattern(raw string) string { return firstNonEmpty(raw, "*") }

func questionHasOption(q PromptQuestion, needle string) bool {
	return slices.ContainsFunc(q.Options, func(opt PromptOption) bool {
		return opt.ID == needle || opt.Label == needle
	})
}

func canonicalOptionValue(q PromptQuestion, needle string) string {
	for _, opt := range q.Options {
		if opt.ID == needle || opt.Label == needle {
			if opt.ID != "" {
				return opt.ID
			}
			return opt.Label
		}
	}
	return needle
}

func collectQuestionAnswerParts(
	q PromptQuestion,
	answers map[string][]string,
	custom map[string]string,
	formResp map[string]any,
) (selVals []string, customVal string, rawVals []any, otherVals []any) {
	cleanKey := strings.TrimSpace(q.ID)
	for _, s := range answers[cleanKey] {
		if strings.TrimSpace(s) != "" {
			selVals = append(selVals, s)
		}
	}
	if cleanKey != q.ID && len(selVals) == 0 {
		for _, s := range answers[q.ID] {
			if strings.TrimSpace(s) != "" {
				selVals = append(selVals, s)
			}
		}
	}
	if txt := strings.TrimSpace(custom[cleanKey]); txt != "" {
		customVal = txt
	} else if cleanKey != q.ID {
		customVal = strings.TrimSpace(custom[q.ID])
	}
	if raw, ok := lookupFormKey(formResp, cleanKey, q.ID); ok {
		rawVals = flattenFormValue(raw)
	}
	if otherID := strings.TrimSpace(q.OtherFieldID); otherID != "" {
		if raw, ok := lookupFormKey(formResp, otherID, q.OtherFieldID); ok {
			otherVals = flattenFormValue(raw)
		}
	}
	return selVals, customVal, rawVals, otherVals
}

func lookupFormKey(formResp map[string]any, cleanKey, rawKey string) (any, bool) {
	if formResp == nil {
		return nil, false
	}
	if v, ok := formResp[cleanKey]; ok && v != nil {
		return v, true
	}
	if cleanKey != rawKey {
		if v, ok := formResp[rawKey]; ok && v != nil {
			return v, true
		}
	}
	return nil, false
}

func flattenFormValue(raw any) []any {
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []any{v}
	case []string:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if strings.TrimSpace(item) != "" {
				out = append(out, item)
			}
		}
		return out
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if item == nil {
				continue
			}
			if s, ok := item.(string); ok && strings.TrimSpace(s) == "" {
				continue
			}
			out = append(out, item)
		}
		return out
	default:
		return []any{v}
	}
}

func collectQuestionAnswer(key string, answers map[string][]string, custom map[string]string, formResp map[string]any) ([]any, bool) {
	cleanKey := strings.TrimSpace(key)
	var vals []any
	for _, s := range answers[cleanKey] {
		if strings.TrimSpace(s) != "" {
			vals = append(vals, s)
		}
	}
	if cleanKey != key && len(vals) == 0 {
		for _, s := range answers[key] {
			if strings.TrimSpace(s) != "" {
				vals = append(vals, s)
			}
		}
	}
	if txt := strings.TrimSpace(custom[cleanKey]); txt != "" {
		vals = append(vals, txt)
	} else if cleanKey != key {
		if txt := strings.TrimSpace(custom[key]); txt != "" {
			vals = append(vals, txt)
		}
	}
	if len(vals) > 0 {
		return vals, true
	}
	raw, ok := lookupFormKey(formResp, cleanKey, key)
	if !ok {
		return nil, false
	}
	out := flattenFormValue(raw)
	return out, len(out) > 0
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
	if fa, oka := toFloat64(a); oka {
		if fb, okb := toFloat64(b); okb {
			return fa == fb
		}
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

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func firstRawNonBlankString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func fieldAs[T any](m map[string]any, key string) T {
	v, _ := m[key].(T)
	return v
}

func anyBoolField(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if b, _ := m[k].(bool); b {
			return true
		}
	}
	return false
}

func cloneStringSliceMap(src map[string][]string) map[string][]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string][]string, len(src))
	for k, v := range src {
		dst[k] = slices.Clone(v)
	}
	return dst
}

func clonePendingPrompt(p PendingPrompt) PendingPrompt {
	cp := p
	cp.RawPayload = bytes.Clone(p.RawPayload)
	if len(p.Questions) > 0 {
		cp.Questions = make([]PromptQuestion, len(p.Questions))
		for i, q := range p.Questions {
			q.Options = slices.Clone(q.Options)
			q.When = slices.Clone(q.When)
			if defSlice, ok := q.Default.([]string); ok {
				q.Default = slices.Clone(defSlice)
			}
			cp.Questions[i] = q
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
	cp.Answers = cloneStringSliceMap(r.Answers)
	cp.CustomAnswers = maps.Clone(r.CustomAnswers)
	cp.FormResponse = maps.Clone(r.FormResponse)
	return cp
}
