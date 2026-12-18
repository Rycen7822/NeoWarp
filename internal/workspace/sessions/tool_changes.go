package sessions

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

type pendingToolCall struct {
	name string
	args any
}

// ToolTracker tracks in-flight edit/write/patch tool calls and extracts bounded
// domain.ToolChange observations from successful provider tool results.
// Tool observations are never merged with Git working-tree truth.
type ToolTracker struct {
	pending     map[string]pendingToolCall
	nested      map[string]struct{}
	nestedOrder []string
	limited     bool
}

// NewToolTracker creates an initialized ToolTracker.
func NewToolTracker() *ToolTracker {
	return &ToolTracker{
		pending: make(map[string]pendingToolCall),
		nested:  make(map[string]struct{}),
	}
}

// NewRequest clears pending tool calls at a new user prompt boundary.
func (t *ToolTracker) NewRequest() {
	clear(t.pending)
}

// Limited reports whether any bound (MaxPending, oversized args, incomplete nestedCalls)
// was reached since the last TakeLimited call.
func (t *ToolTracker) Limited() bool {
	return t.limited
}

// TakeLimited returns and clears the limited flag.
func (t *ToolTracker) TakeLimited() bool {
	v := t.limited
	t.limited = false
	return v
}

// Observe inspects a single parsed JSONL transcript record for provider and
// returns any confirmed successful edit observations.
func (t *ToolTracker) Observe(record map[string]any, provider domain.Provider) []domain.ToolChange {
	if t.pending == nil {
		t.pending = make(map[string]pendingToolCall)
	}
	if t.nested == nil {
		t.nested = make(map[string]struct{})
	}
	switch provider {
	case domain.ProviderPi, domain.ProviderClaude:
		return t.observePiOrClaude(record, provider)
	case domain.ProviderCodex:
		return t.observeCodex(record)
	default:
		return nil
	}
}

func (t *ToolTracker) observePiOrClaude(record map[string]any, provider domain.Provider) []domain.ToolChange {
	var changes []domain.ToolChange
	if provider == domain.ProviderPi && asString(record["customType"]) == "context-prune-index" {
		t.observeArchive(record, &changes)
		return changes
	}
	message := asMap(record["message"])
	if message == nil {
		return nil
	}
	role := asString(message["role"])
	for _, rawPart := range asSlice(message["content"]) {
		part := asMap(rawPart)
		if part == nil {
			continue
		}
		switch asString(part["type"]) {
		case "toolCall", "tool_use":
			if role == "assistant" {
				args := firstNonNil(part["arguments"], part["input"])
				t.remember(asString(part["id"]), asString(part["name"]), args)
			}
		case "tool_result":
			if role == "user" {
				if call, ok := t.take(asString(part["tool_use_id"])); ok && !isTrue(part["is_error"]) {
					if ch, ok := extractToolChange(call.name, call.args, record["toolUseResult"]); ok {
						changes = append(changes, ch)
					}
				}
			}
		}
	}

	if role != "toolResult" {
		return changes
	}
	details := message["details"]
	if call, ok := t.take(asString(message["toolCallId"])); ok {
		if !isTrue(message["isError"]) || isPiActionFusionMutationOK(provider, details) {
			if ch, ok := extractToolChange(call.name, call.args, details); ok {
				changes = append(changes, ch)
			}
		}
	}
	// Pi records nested ctx.executeTool calls (including codemode) with
	// their own outcome, even when the parent call later fails.
	if provider == domain.ProviderPi {
		t.observeNestedCalls(asMap(message["nestedCalls"]), &changes)
	}
	return changes
}

func (t *ToolTracker) observeNestedCalls(nested map[string]any, changes *[]domain.ToolChange) {
	if nested == nil {
		return
	}
	for _, rawCall := range asSlice(nested["calls"]) {
		call := asMap(rawCall)
		if call == nil || asString(call["status"]) != "ok" {
			continue
		}
		name := asString(call["name"])
		if name == "" {
			continue
		}
		if ch, ok := t.nestedChange(asString(call["id"]), name, call["arguments"]); ok {
			*changes = append(*changes, ch)
		}
	}
	if isFalse(nested["complete"]) {
		t.limited = true
	}
}

func (t *ToolTracker) observeCodex(record map[string]any) []domain.ToolChange {
	payload := asMap(record["payload"])
	if payload == nil {
		return nil
	}
	switch asString(payload["type"]) {
	case "custom_tool_call":
		if asString(payload["name"]) == "apply_patch" {
			t.remember(asString(payload["call_id"]), asString(payload["name"]), payload["input"])
		}
	case "custom_tool_call_output":
		call, ok := t.take(asString(payload["call_id"]))
		if !ok {
			return nil
		}
		text := asString(payload["output"])
		var parsed map[string]any
		if json.Unmarshal([]byte(text), &parsed) == nil {
			if inner := asString(parsed["output"]); inner != "" {
				text = inner
			}
		}
		if strings.HasPrefix(text, "Success.") {
			return parsePatchChanges(asString(call.args))
		}
	}
	return nil
}

func isPiActionFusionMutationOK(provider domain.Provider, details any) bool {
	if provider != domain.ProviderPi {
		return false
	}
	d := asMap(details)
	if d == nil {
		return false
	}
	fusion := asMap(d["metisActionFusion"])
	if fusion == nil {
		return false
	}
	ver, ok := asInt(fusion["version"])
	if !ok || ver != 1 {
		return false
	}
	if asString(fusion["mutationStatus"]) != "success" {
		return false
	}
	return isString(d["patch"]) || isString(d["diff"]) || asMap(d["metisWriteDiff"]) != nil
}

func (t *ToolTracker) observeArchive(record map[string]any, changes *[]domain.ToolChange) {
	data := asMap(record["data"])
	if data == nil {
		return
	}
	for _, rawCall := range asSlice(data["toolCalls"]) {
		call := asMap(rawCall)
		if call == nil {
			continue
		}
		if isString(call["parentToolCallId"]) &&
			isString(call["toolCallId"]) &&
			isTrue(call["archiveOnly"]) &&
			asString(call["toolName"]) == "edit" &&
			isFalse(call["isError"]) {
			if ch, ok := t.nestedChange(asString(call["toolCallId"]), "edit", call["args"]); ok {
				*changes = append(*changes, ch)
			}
		}
	}
}

func (t *ToolTracker) nestedChange(id, name string, args any) (domain.ToolChange, bool) {
	if id != "" {
		if _, seen := t.nested[id]; seen {
			return domain.ToolChange{}, false
		}
	}
	ch, ok := extractToolChange(name, args, nil)
	if !ok {
		return domain.ToolChange{}, false
	}
	if id != "" {
		if len(t.nestedOrder) >= domain.MaxNestedEdits {
			old := t.nestedOrder[0]
			t.nestedOrder = t.nestedOrder[1:]
			delete(t.nested, old)
		}
		t.nestedOrder = append(t.nestedOrder, id)
		t.nested[id] = struct{}{}
	}
	return ch, true
}

func (t *ToolTracker) remember(id, name string, args any) {
	if id == "" || name == "" {
		return
	}
	if !isTrackedToolName(name) {
		return
	}
	if len(t.pending) >= domain.MaxPending {
		clear(t.pending)
		t.limited = true
	}
	stored := args
	if name == "write" || name == "Write" || encodedJSONSize(args) > domain.MaxDiffBytes {
		p := toolPath(args)
		if p == "" {
			t.limited = true
			return
		}
		stored = map[string]any{"path": p}
	}
	t.pending[id] = pendingToolCall{name: name, args: stored}
}

func (t *ToolTracker) take(id string) (pendingToolCall, bool) {
	if id == "" {
		return pendingToolCall{}, false
	}
	call, ok := t.pending[id]
	if ok {
		delete(t.pending, id)
	}
	return call, ok
}

func isTrackedToolName(name string) bool {
	switch name {
	case "edit", "Edit", "MultiEdit", "write", "Write", "apply_patch":
		return true
	}
	return false
}

func toolPath(args any) string {
	m := asMap(args)
	if m == nil {
		return ""
	}
	if p := asString(m["path"]); p != "" {
		return p
	}
	return asString(m["file_path"])
}

func extractToolChange(name string, args any, details any) (domain.ToolChange, bool) {
	switch name {
	case "edit", "Edit", "MultiEdit", "write", "Write":
	default:
		return domain.ToolChange{}, false
	}
	p := toolPath(args)
	if p == "" {
		return domain.ToolChange{}, false
	}
	d := asMap(details)

	if d != nil {
		if patchStr := asString(d["patch"]); patchStr != "" {
			if idx := strings.Index(patchStr, "\n@@ "); idx >= 0 {
				return domain.NewToolChange(p, patchStr[idx+1:])
			}
		}
		if diffStr := asString(d["diff"]); diffStr != "" {
			if isNumber(d["firstChangedLine"]) {
				return domain.NewToolChange(p, stripPiLineNumbers(diffStr))
			}
			return domain.NewToolChange(p, diffStr)
		}
		if diff, ok := formatStructuredPatch(d["structuredPatch"]); ok {
			return domain.NewToolChange(p, diff)
		}
	}

	if name == "write" || name == "Write" {
		diff, ok := formatMetisWriteDiff(d)
		if !ok {
			return domain.ToolChange{}, false
		}
		return domain.NewToolChange(p, diff)
	}

	diff, ok := formatEditArgsDiff(args)
	if !ok {
		return domain.ToolChange{}, false
	}
	return domain.NewToolChange(p, diff)
}

func formatStructuredPatch(raw any) (string, bool) {
	hunks := asSlice(raw)
	if hunks == nil {
		return "", false
	}
	var b strings.Builder
	for _, rawHunk := range hunks {
		hunk := asMap(rawHunk)
		if hunk == nil {
			return "", false
		}
		lines := asSlice(hunk["lines"])
		if lines == nil {
			return "", false
		}
		fmt.Fprintf(
			&b, "@@ -%v,%v +%v,%v @@\n",
			formatJSONNum(hunk["oldStart"]),
			formatJSONNum(hunk["oldLines"]),
			formatJSONNum(hunk["newStart"]),
			formatJSONNum(hunk["newLines"]),
		)
		for _, rawLine := range lines {
			line, ok := rawLine.(string)
			if !ok {
				return "", false
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String(), b.Len() > 0
}

func formatMetisWriteDiff(details map[string]any) (string, bool) {
	if details == nil {
		return "", false
	}
	writeDiff := asMap(details["metisWriteDiff"])
	if writeDiff == nil {
		return "", false
	}
	kind := asString(writeDiff["kind"])
	if kind != "add" && kind != "update" {
		return "", false
	}
	rows := asSlice(writeDiff["rows"])
	if rows == nil {
		return "", false
	}
	var b strings.Builder
	for _, rawRow := range rows {
		row := asMap(rawRow)
		if row == nil {
			return "", false
		}
		rowKind, ok := row["kind"].(string)
		if !ok {
			return "", false
		}
		var marker byte
		switch rowKind {
		case "add":
			marker = '+'
		case "remove":
			marker = '-'
		case "context":
			marker = ' '
		case "separator":
			b.WriteString("@@\n")
			continue
		default:
			continue
		}
		content, ok := row["content"].(string)
		if !ok {
			return "", false
		}
		b.WriteByte(marker)
		b.WriteString(content)
		b.WriteByte('\n')
	}
	return b.String(), true
}

func formatEditArgsDiff(args any) (string, bool) {
	argsMap := asMap(args)
	if argsMap == nil {
		return "", false
	}
	var edits []map[string]any
	if rawEdits := asSlice(argsMap["edits"]); rawEdits != nil {
		for _, rawEdit := range rawEdits {
			if em := asMap(rawEdit); em != nil {
				edits = append(edits, em)
			}
		}
	} else {
		edits = []map[string]any{argsMap}
	}

	var b strings.Builder
	for _, edit := range edits {
		before, okBefore := firstString(edit, "oldText", "old_string")
		after, okAfter := firstString(edit, "newText", "new_string")
		if !okBefore || !okAfter {
			return "", false
		}
		if before == after {
			continue
		}
		b.WriteString("@@ replacement @@\n")
		for _, line := range splitLines(before) {
			b.WriteByte('-')
			b.WriteString(line)
			b.WriteByte('\n')
		}
		for _, line := range splitLines(after) {
			b.WriteByte('+')
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String(), true
}

func stripPiLineNumbers(diff string) string {
	var b strings.Builder
	b.Grow(len(diff))
	for _, line := range splitLines(diff) {
		if len(line) == 0 || (line[0] != ' ' && line[0] != '+' && line[0] != '-') {
			b.WriteString(line)
			b.WriteByte('\n')
			continue
		}
		marker := line[0]
		rest := strings.TrimLeft(line[1:], " ")
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		if digits > 0 && digits < len(rest) && rest[digits] == ' ' {
			b.WriteByte(marker)
			b.WriteString(rest[digits+1:])
		} else if marker == ' ' && rest == "..." {
			b.WriteString("@@")
		} else {
			b.WriteString(line)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func parsePatchChanges(patch string) []domain.ToolChange {
	var changes []domain.ToolChange
	var curPath string
	var diff strings.Builder

	flush := func() {
		if curPath == "" {
			return
		}
		if ch, ok := domain.NewToolChange(curPath, diff.String()); ok {
			changes = append(changes, ch)
		}
		curPath = ""
		diff.Reset()
	}

	for _, line := range splitLines(patch) {
		if strings.HasPrefix(line, "*** ") {
			if moved, ok := strings.CutPrefix(line, "*** Move to: "); ok {
				curPath = moved
				continue
			}
			flush()
			if updated, ok := strings.CutPrefix(line, "*** Update File: "); ok {
				curPath = updated
			} else if added, ok := strings.CutPrefix(line, "*** Add File: "); ok {
				curPath = added
			}
		} else if curPath != "" {
			diff.WriteString(line)
			diff.WriteByte('\n')
		}
	}
	flush()
	return changes
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	parts := strings.Split(s, "\n")
	for i := range parts {
		parts[i] = strings.TrimSuffix(parts[i], "\r")
	}
	return parts
}

func encodedJSONSize(v any) int {
	if v == nil {
		return 4
	}
	b, err := json.Marshal(v)
	if err != nil {
		return domain.MaxDiffBytes + 1
	}
	return len(b)
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

func isTrue(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func isFalse(v any) bool {
	b, ok := v.(bool)
	return ok && !b
}

func isNumber(v any) bool {
	switch v.(type) {
	case float64, int, int64, json.Number:
		return true
	}
	return false
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if float64(int(n)) == n {
			return int(n), true
		}
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}

func formatJSONNum(v any) string {
	if f, ok := v.(float64); ok && float64(int64(f)) == f {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%v", v)
}

func firstString(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			return v, true
		}
	}
	return "", false
}
