package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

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
		vals, present := collectQuestionAnswer(key, answers, custom, formResp)
		if !present {
			return false
		}
		target, hasTarget := earlier[key]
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

// ValidatePromptAnswer checks required active fields and closed option lists for a question/form resolution.
func ValidatePromptAnswer(prompt PendingPrompt, req PromptResolveRequest) error {
	earlier := make(map[string]PromptQuestion, len(prompt.Questions))
	for _, q := range prompt.Questions {
		qid := strings.TrimSpace(q.ID)
		active := evaluateWhenWithQuestions(q, earlier, req.Answers, req.CustomAnswers, req.FormResponse)
		vals, present := collectQuestionAnswer(qid, req.Answers, req.CustomAnswers, req.FormResponse)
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
		if !q.MultiSelect && len(vals) > 1 {
			return fmt.Errorf("%w: question %q does not allow multiple selections", ErrInvalidArgument, q.ID)
		}
		if len(q.Options) > 0 && !q.FreeText {
			for _, v := range vals {
				s, ok := v.(string)
				if !ok || !questionHasOption(q, s) {
					return fmt.Errorf("%w: invalid option %v for question %q", ErrInvalidArgument, v, q.ID)
				}
			}
		}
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
			firstNonEmptyString(body, "command_preview", "command", "cmd"),
			firstNonEmptyString(inMap, "command", "cmd", "file_path", "path"),
			firstNonEmptyString(fieldAs[map[string]any](tc, "rawInput"), "command", "CommandLine", "path"),
		),
		DiffPreview:     firstNonEmptyString(body, "diff_preview", "diff"),
		SecurityWarning: warn,
		RequiresUserInteraction: req.RequiresUserInteraction || kind != PromptKindApproval || warn != "" ||
			strings.EqualFold(strings.TrimSpace(req.Kind), "extension_ui_request"),
		Questions:  extractInboundQuestions(body),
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
	return PromptKindApproval
}

func extractInboundQuestions(body map[string]any) []PromptQuestion {
	for _, list := range [][]any{
		fieldAs[[]any](body, "questions"),
		fieldAs[[]any](fieldAs[map[string]any](body, "input"), "questions"),
		fieldAs[[]any](body, "fields"),
	} {
		if list != nil {
			return parseQuestionList(list)
		}
	}
	if schema := fieldAs[map[string]any](body, "requestedSchema"); schema != nil {
		return parseJSONSchemaQuestions(schema)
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
		q := PromptQuestion{
			ID:          firstNonEmpty(firstNonEmptyString(m, "id", "key"), fmt.Sprintf("q%d", i)),
			Header:      firstNonEmptyString(m, "header", "title"),
			Prompt:      firstNonEmptyString(m, "question", "prompt", "description"),
			Type:        firstNonEmptyString(m, "type"),
			Required:    anyBoolField(m, "required"),
			MultiSelect: anyBoolField(m, "multiSelect", "multi_select", "multiple"),
			FreeText:    anyBoolField(m, "free_text", "custom"),
		}
		if q.Type == "multiselect" {
			q.MultiSelect = true
		}
		if opts := fieldAs[[]any](m, "options"); opts != nil {
			q.Options = parsePromptOptions(opts)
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
	out := make([]PromptQuestion, 0, len(props))
	for _, k := range slices.Sorted(maps.Keys(props)) {
		pm := fieldAs[map[string]any](props, k)
		if pm == nil {
			continue
		}
		q := PromptQuestion{
			ID: k, Header: firstNonEmptyString(pm, "title"), Prompt: firstNonEmptyString(pm, "description", "title"),
			Type: firstNonEmptyString(pm, "type"), Required: reqSet[k], FreeText: true,
		}
		if enumVals := fieldAs[[]any](pm, "enum"); len(enumVals) > 0 {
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
			if id != "" || label != "" {
				out = append(out, PromptOption{
					ID: id, Label: label,
					Description: firstNonEmptyString(v, "description"), Recommended: anyBoolField(v, "recommended"),
				})
			}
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
	out := make(map[string]PromptQuestion, len(questions))
	for _, q := range questions {
		out[q.ID] = q
	}
	return out
}

func buildFormResponse(
	p PendingPrompt, qMeta map[string]PromptQuestion, req PromptResolveRequest,
) (map[string]any, map[string][]string) {
	formResp := maps.Clone(req.FormResponse)
	answersByID := make(map[string][]string)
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
		if _, exists := formResp[k]; !exists {
			if qMeta[k].MultiSelect || len(vals) > 1 {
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
	raw, ok := formResp[cleanKey]
	if (!ok || raw == nil) && cleanKey != key {
		raw, ok = formResp[key]
	}
	if !ok || raw == nil {
		return nil, false
	}
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, false
		}
		return []any{v}, true
	case []string:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if strings.TrimSpace(item) != "" {
				out = append(out, item)
			}
		}
		return out, len(out) > 0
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
		return out, len(out) > 0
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
