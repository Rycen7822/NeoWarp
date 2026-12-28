package acp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	maxToolCacheEntries = 512
	maxDiffHunkLines    = 512
	maxDiffTotalLines   = 1024
	maxMyersEditDist    = 512
	diffContextLines    = 3
)

type acpOpenCodeCompaction struct {
	Status    string `json:"status"`
	MessageID string `json:"messageId"`
	Reason    string `json:"reason"`
	Error     *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type acpMeta struct {
	IsReplay           bool                   `json:"isReplay"`
	OpenCodeCompaction *acpOpenCodeCompaction `json:"opencode/compaction"`
}

type acpLocation struct {
	Path string `json:"path"`
	Line int    `json:"line"`
}

type acpPlanEntry struct {
	Content  string `json:"content"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
}

type acpNamedPlan struct {
	PlanID  string         `json:"planId"`
	Type    string         `json:"type"`
	Entries []acpPlanEntry `json:"entries"`
}

type acpUsagePayload struct {
	InputTokens        int64 `json:"inputTokens"`
	OutputTokens       int64 `json:"outputTokens"`
	ThoughtTokens      int64 `json:"thoughtTokens"`
	CacheReadTokens    int64 `json:"cacheReadTokens"`
	CachedReadTokens   int64 `json:"cachedReadTokens"`
	CacheWriteTokens   int64 `json:"cacheWriteTokens"`
	CachedWriteTokens  int64 `json:"cachedWriteTokens"`
	TotalTokens        int64 `json:"totalTokens"`
	ContextWindow      int64 `json:"contextWindow"`
	InstructionsTokens int64 `json:"instructionsTokens"`
	SystemTokens       int64 `json:"systemTokens"`
	ToolsTokens        int64 `json:"toolsTokens"`
	ConversationTokens int64 `json:"conversationTokens"`
}

func (p acpUsagePayload) hasAny() bool {
	return p.InputTokens > 0 || p.OutputTokens > 0 || p.ThoughtTokens > 0 ||
		p.CacheReadTokens > 0 || p.CachedReadTokens > 0 ||
		p.CacheWriteTokens > 0 || p.CachedWriteTokens > 0 ||
		p.TotalTokens > 0 || p.ContextWindow > 0 ||
		p.InstructionsTokens > 0 || p.SystemTokens > 0 || p.ToolsTokens > 0 || p.ConversationTokens > 0
}

type acpAvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Input       *struct {
		Hint string `json:"hint"`
	} `json:"input"`
	Meta *struct {
		CommandCategory string `json:"command_category"`
	} `json:"_meta"`
}

type acpUpdatePayload struct {
	SessionUpdate string           `json:"sessionUpdate"`
	ToolCallID    string           `json:"toolCallId"`
	Name          string           `json:"name"`
	Title         string           `json:"title"`
	Kind          string           `json:"kind"`
	Status        string           `json:"status"`
	MessageID     string           `json:"messageId"`
	Locations     []acpLocation    `json:"locations"`
	RawInput      json.RawMessage  `json:"rawInput"`
	RawOutput     json.RawMessage  `json:"rawOutput"`
	Content       json.RawMessage  `json:"content"`
	Entries       []acpPlanEntry   `json:"entries"`
	Plan          *acpNamedPlan    `json:"plan"`
	PlanID        string           `json:"planId"`
	CompactionID  string           `json:"compactionId"`
	Summary       string           `json:"summary"`
	Error         string           `json:"error"`
	Used          *int64           `json:"used"`
	Size          int64            `json:"size"`
	Usage         *acpUsagePayload `json:"usage"`
	acpUsagePayload
	AvailableCommands []acpAvailableCommand `json:"availableCommands"`
	Meta              acpMeta               `json:"_meta"`
}

type acpNotificationPayload struct {
	SessionID string           `json:"sessionId"`
	Meta      acpMeta          `json:"_meta"`
	Update    acpUpdatePayload `json:"update"`
}

type acpToolCache struct {
	name        string
	filePath    string
	rawInput    json.RawMessage
	emittedText string
	planKey     string
}

type acpDiffContent struct {
	Path    string
	OldText *string
	NewText string
}

type acpParsedContent struct {
	Texts []string
	Diffs []acpDiffContent
}

func (c acpParsedContent) joinedText() string {
	return strings.Join(c.Texts, "\n")
}

func parseACPContent(raw json.RawMessage) acpParsedContent {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return acpParsedContent{}
	}
	var out acpParsedContent
	switch trimmed[0] {
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(trimmed, &items) != nil {
			return out
		}
		for _, item := range items {
			parseACPContentBlock(item, &out)
		}
	case '{':
		parseACPContentBlock(trimmed, &out)
	}
	return out
}

func parseACPContentBlock(raw json.RawMessage, out *acpParsedContent) {
	var blk struct {
		Type    string  `json:"type"`
		Text    string  `json:"text"`
		Output  string  `json:"output"`
		Path    string  `json:"path"`
		OldText *string `json:"oldText"`
		NewText string  `json:"newText"`
		Content *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &blk) != nil {
		return
	}
	switch blk.Type {
	case "content":
		if blk.Content != nil && (blk.Content.Type == "text" || blk.Content.Type == "") && blk.Content.Text != "" {
			out.Texts = append(out.Texts, blk.Content.Text)
		}
	case "text":
		if blk.Text != "" {
			out.Texts = append(out.Texts, blk.Text)
		}
	case "diff":
		if blk.Path != "" || blk.NewText != "" || blk.OldText != nil {
			out.Diffs = append(out.Diffs, acpDiffContent{
				Path:    blk.Path,
				OldText: blk.OldText,
				NewText: blk.NewText,
			})
		}
	case "terminal":
		if blk.Output != "" {
			out.Texts = append(out.Texts, blk.Output)
		} else if blk.Text != "" {
			out.Texts = append(out.Texts, blk.Text)
		}
	default:
		if blk.Text != "" {
			out.Texts = append(out.Texts, blk.Text)
		}
	}
}

func buildPlanSteps(u acpUpdatePayload) ([]adapters.PlanStep, bool) {
	if u.SessionUpdate == "plan_removed" {
		return []adapters.PlanStep{}, true
	}
	entries := u.Entries
	if len(entries) == 0 && u.Plan != nil {
		planType := strings.ToLower(strings.TrimSpace(u.Plan.Type))
		if planType != "" && planType != "items" && len(u.Plan.Entries) == 0 {
			return nil, false
		}
		entries = u.Plan.Entries
	}
	steps := make([]adapters.PlanStep, 0, len(entries))
	for _, e := range entries {
		content := strings.TrimSpace(e.Content)
		if content == "" {
			continue
		}
		steps = append(steps, adapters.PlanStep{
			Content:  content,
			Status:   adapters.NormalizePlanStepStatus(e.Status),
			Priority: strings.TrimSpace(e.Priority),
		})
	}
	return steps, true
}

func buildUsageFromACP(u acpUpdatePayload, disjointInput bool) *adapters.TokenUsage {
	var usage adapters.TokenUsage
	rawU := u.Usage
	if rawU == nil && u.acpUsagePayload.hasAny() {
		cp := u.acpUsagePayload
		rawU = &cp
	}
	if rawU != nil {
		cacheRead := rawU.CachedReadTokens
		if cacheRead == 0 {
			cacheRead = rawU.CacheReadTokens
		}
		cacheWrite := rawU.CachedWriteTokens
		if cacheWrite == 0 {
			cacheWrite = rawU.CacheWriteTokens
		}
		normIn, normOut, normTot := adapters.NormalizeUsageCounts(
			rawU.InputTokens, rawU.OutputTokens,
			cacheRead, cacheWrite, rawU.ThoughtTokens, rawU.TotalTokens,
			disjointInput,
		)
		usage.InputTokens = normIn
		usage.OutputTokens = normOut
		usage.CacheReadTokens = max(cacheRead, 0)
		usage.CacheWriteTokens = max(cacheWrite, 0)
		usage.TotalTokens = normTot
		usage.ContextWindow = rawU.ContextWindow
		if rawU.InstructionsTokens > 0 {
			usage.InstructionsTokens = rawU.InstructionsTokens
		} else if rawU.SystemTokens+rawU.ToolsTokens > 0 {
			usage.InstructionsTokens = rawU.SystemTokens + rawU.ToolsTokens
		}
		if rawU.ConversationTokens > 0 {
			usage.ConversationTokens = rawU.ConversationTokens
		}
	}
	if u.Used != nil {
		if *u.Used > 0 {
			usage.TotalTokens = *u.Used
		} else if *u.Used == 0 && usage.TotalTokens == 0 {
			usage.AuthoritativeContext = true
		}
	}
	if u.Size > 0 && usage.ContextWindow == 0 {
		usage.ContextWindow = u.Size
	}
	if usage.TotalTokens == 0 && !usage.AuthoritativeContext {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
	}
	if usage.TotalTokens <= 0 && usage.ContextWindow <= 0 && !usage.AuthoritativeContext {
		return nil
	}
	return &usage
}

func isTerminalToolStatus(status string) (terminal bool, failed bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed":
		return true, false
	case "failed":
		return true, true
	case "cancelled", "canceled":
		return true, false
	default:
		return false, false
	}
}

func extractExitCodeAndError(rawOut json.RawMessage) (*int, bool) {
	if len(bytes.TrimSpace(rawOut)) == 0 {
		return nil, false
	}
	var m map[string]any
	if json.Unmarshal(rawOut, &m) != nil || m == nil {
		return nil, false
	}
	var exitCode *int
	hasErr := false
	if code, ok := firstInt(m, "exitCode", "exit_code"); ok {
		c := code
		exitCode = &c
		if c != 0 {
			hasErr = true
		}
	}
	if b, ok := m["isError"].(bool); ok && b {
		hasErr = true
	}
	if b, ok := m["is_error"].(bool); ok && b {
		hasErr = true
	}
	if rawErr, exists := m["error"]; exists && rawErr != nil {
		switch v := rawErr.(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				hasErr = true
			}
		case map[string]any:
			if len(v) > 0 {
				hasErr = true
			}
		case bool:
			if v {
				hasErr = true
			}
		}
	}
	return exitCode, hasErr
}

func normalizeACPFilePath(raw string) string {
	p := strings.TrimSpace(raw)
	if len(p) >= 3 && p[0] == '/' && ((p[1] >= 'A' && p[1] <= 'Z') || (p[1] >= 'a' && p[1] <= 'z')) && p[2] == ':' {
		return p[1:]
	}
	return p
}

func parseRawInputMap(rawInput json.RawMessage) map[string]any {
	if len(bytes.TrimSpace(rawInput)) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(rawInput, &m) != nil {
		return nil
	}
	return m
}

func extractToolFilePathFromMap(diffs []acpDiffContent, locs []acpLocation, inputMap map[string]any, cachedPath string) string {
	for _, d := range diffs {
		if p := normalizeACPFilePath(d.Path); p != "" {
			return p
		}
	}
	for _, loc := range locs {
		if p := normalizeACPFilePath(loc.Path); p != "" {
			return p
		}
	}
	if inputMap != nil {
		if p := normalizeACPFilePath(firstString(inputMap, "file_path", "path", "filepath", "file")); p != "" {
			return p
		}
	}
	return normalizeACPFilePath(cachedPath)
}

func extractToolFilePath(diffs []acpDiffContent, locs []acpLocation, rawInput json.RawMessage, cachedPath string) string {
	return extractToolFilePathFromMap(diffs, locs, parseRawInputMap(rawInput), cachedPath)
}

func enrichInputWithLocationMap(rawInput json.RawMessage, inputMap map[string]any, locs []acpLocation) (json.RawMessage, map[string]any) {
	if len(locs) == 0 || normalizeACPFilePath(locs[0].Path) == "" {
		return rawInput, inputMap
	}
	m := inputMap
	if m == nil {
		if len(bytes.TrimSpace(rawInput)) > 0 {
			return rawInput, nil
		}
		m = map[string]any{}
	}
	changed := false
	if firstString(m, "file_path", "path", "filepath", "file") == "" {
		m["file_path"] = normalizeACPFilePath(locs[0].Path)
		changed = true
	}
	if locs[0].Line > 0 {
		if _, hasLine := firstInt(m, "start_line", "line"); !hasLine {
			m["start_line"] = locs[0].Line
			changed = true
		}
	}
	if !changed {
		return rawInput, m
	}
	b, err := json.Marshal(m)
	if err != nil {
		return rawInput, m
	}
	return b, m
}

func enrichInputWithLocation(rawInput json.RawMessage, locs []acpLocation) json.RawMessage {
	out, _ := enrichInputWithLocationMap(rawInput, parseRawInputMap(rawInput), locs)
	return out
}

func normalizeACPToolTitleName(title string) string {
	trimmed := strings.TrimSpace(title)
	if len(trimmed) > 4 && strings.EqualFold(trimmed[:4], "run ") {
		rest := strings.TrimSpace(trimmed[4:])
		switch strings.ToLower(rest) {
		case "update_steps":
			return "update_steps"
		case "manage_task":
			return "manage_task"
		case "todowrite", "todo_write":
			return "todowrite"
		case "update_plan":
			return "update_plan"
		}
	}
	return trimmed
}

func resolveACPToolName(u acpUpdatePayload, cachedName string) string {
	if name := normalizeACPToolTitleName(u.Name); name != "" {
		return name
	}
	if cached := normalizeACPToolTitleName(cachedName); cached != "" {
		return cached
	}
	if title := normalizeACPToolTitleName(u.Title); title != "" {
		return title
	}
	return strings.TrimSpace(u.Kind)
}

func isACPChildToolCallID(toolCallID, sessionID string) bool {
	sep := strings.IndexByte(toolCallID, ':')
	if sep < 32 || sep >= len(toolCallID)-1 {
		return false
	}
	prefix := strings.TrimSpace(toolCallID[:sep])
	if prefix == "" || strings.EqualFold(prefix, strings.TrimSpace(sessionID)) {
		return false
	}
	return strings.Count(prefix, "-") == 4 && len(prefix) == 36
}

func planStepsFingerprint(steps []adapters.PlanStep) string {
	b, err := json.Marshal(steps)
	if err != nil {
		return ""
	}
	return string(b)
}

func buildDiffFromACPBlocks(diffs []acpDiffContent) (filePath, patch string, added, removed int) {
	if len(diffs) == 0 {
		return "", "", 0, 0
	}
	var patches []string
	for _, d := range diffs {
		p := normalizeACPFilePath(d.Path)
		if filePath == "" && p != "" {
			filePath = p
		}
		oldText := ""
		isNew := d.OldText == nil
		if d.OldText != nil {
			oldText = *d.OldText
			if oldText == "" && d.NewText != "" {
				isNew = true
			}
		}
		part, add, rem := buildUnifiedDiff(p, oldText, d.NewText, isNew)
		if part != "" {
			patches = append(patches, part)
			added += add
			removed += rem
		}
	}
	return filePath, strings.Join(patches, "\n"), added, removed
}

func buildDiffFromToolInput(toolName, fallbackPath string, rawInput json.RawMessage) (filePath, patch string, added, removed int) {
	return buildDiffFromToolInputMap(toolName, fallbackPath, parseRawInputMap(rawInput))
}

func buildDiffFromToolInputMap(toolName, fallbackPath string, m map[string]any) (filePath, patch string, added, removed int) {
	if m == nil {
		return fallbackPath, "", 0, 0
	}
	filePath = normalizeACPFilePath(firstString(m, "file_path", "path", "filepath", "file"))
	if filePath == "" {
		filePath = normalizeACPFilePath(fallbackPath)
	}
	if existing := firstString(m, "diff", "patch"); existing != "" {
		add, rem := countPatchDiffLines(existing)
		return filePath, existing, add, rem
	}
	oldStr, hasOld := m["old_string"].(string)
	newStr, hasNew := m["new_string"].(string)
	if hasOld || hasNew {
		p, add, rem := buildUnifiedDiff(filePath, oldStr, newStr, !hasOld && oldStr == "")
		return filePath, p, add, rem
	}
	if rawEdits, ok := m["edits"].([]any); ok && len(rawEdits) > 0 {
		type editPair struct {
			oldText string
			newText string
		}
		var pairs []editPair
		for _, item := range rawEdits {
			em, ok := item.(map[string]any)
			if !ok {
				continue
			}
			o, hasO := em["old_string"].(string)
			n, hasN := em["new_string"].(string)
			if hasO || hasN {
				pairs = append(pairs, editPair{oldText: o, newText: n})
			}
		}
		if len(pairs) > 0 {
			var hunks []string
			for _, pair := range pairs {
				hunk, add, rem := buildDiffHunk(pair.oldText, pair.newText)
				if hunk != "" {
					hunks = append(hunks, hunk)
					added += add
					removed += rem
				}
			}
			if len(hunks) > 0 {
				hdrPath := cleanDiffHeaderPath(filePath)
				patch = fmt.Sprintf("--- a/%s\n+++ b/%s\n%s", hdrPath, hdrPath, strings.Join(hunks, "\n"))
				return filePath, patch, added, removed
			}
		}
	}
	if isWriteToolName(toolName) {
		if content, ok := m["content"].(string); ok && content != "" {
			p, add, rem := buildUnifiedDiff(filePath, "", content, true)
			return filePath, p, add, rem
		}
	}
	return filePath, "", 0, 0
}

func isWriteToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "write_file", "write", "create_file", "write_to_file":
		return true
	default:
		return false
	}
}

func cleanDiffHeaderPath(filePath string) string {
	p := filepath.ToSlash(normalizeACPFilePath(filePath))
	if p == "" {
		return "file"
	}
	return p
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	return strings.Split(norm, "\n")
}

func buildUnifiedDiff(filePath, oldText, newText string, isNewFile bool) (patch string, added, removed int) {
	hunk, add, rem := buildDiffHunk(oldText, newText)
	if hunk == "" {
		return "", 0, 0
	}
	hdrPath := cleanDiffHeaderPath(filePath)
	oldHdr := "a/" + hdrPath
	if isNewFile || oldText == "" {
		oldHdr = "/dev/null"
	}
	newHdr := "b/" + hdrPath
	if newText == "" {
		newHdr = "/dev/null"
	}
	return fmt.Sprintf("--- %s\n+++ %s\n%s", oldHdr, newHdr, hunk), add, rem
}

type lineDiffOp struct {
	kind   byte
	oldIdx int
	newIdx int
}

func buildDiffHunk(oldText, newText string) (hunk string, added, removed int) {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	if prefix == len(oldLines) && prefix == len(newLines) {
		return "", 0, 0
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}

	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]

	if ops, ok := diffLinesMyers(oldMid, newMid, maxMyersEditDist); ok {
		return formatUnifiedHunks(oldLines, newLines, prefix, suffix, ops)
	}
	return formatFallbackDiffHunk(oldLines, newLines, prefix, suffix)
}

func formatUnifiedHunks(oldLines, newLines []string, prefix, suffix int, midOps []lineDiffOp) (string, int, int) {
	ctxBefore := min(prefix, diffContextLines)
	ctxAfter := min(suffix, diffContextLines)
	fullOps := make([]lineDiffOp, 0, ctxBefore+len(midOps)+ctxAfter)
	for i := prefix - ctxBefore; i < prefix; i++ {
		fullOps = append(fullOps, lineDiffOp{kind: ' ', oldIdx: i, newIdx: i})
	}
	for _, op := range midOps {
		fullOps = append(fullOps, lineDiffOp{
			kind:   op.kind,
			oldIdx: prefix + op.oldIdx,
			newIdx: prefix + op.newIdx,
		})
	}
	oldAfter := len(oldLines) - suffix
	newAfter := len(newLines) - suffix
	for i := 0; i < ctxAfter; i++ {
		fullOps = append(fullOps, lineDiffOp{kind: ' ', oldIdx: oldAfter + i, newIdx: newAfter + i})
	}

	added, removed := 0, 0
	for _, op := range midOps {
		switch op.kind {
		case '+':
			added++
		case '-':
			removed++
		}
	}

	type opRange struct{ start, end int }
	var changes []opRange
	for i := 0; i < len(fullOps); {
		if fullOps[i].kind == ' ' {
			i++
			continue
		}
		j := i + 1
		for j < len(fullOps) && fullOps[j].kind != ' ' {
			j++
		}
		changes = append(changes, opRange{start: i, end: j})
		i = j
	}
	if len(changes) == 0 {
		return "", 0, 0
	}

	var groups []opRange
	curStart := max(0, changes[0].start-diffContextLines)
	curEnd := min(len(fullOps), changes[0].end+diffContextLines)
	for _, ch := range changes[1:] {
		nextStart := max(0, ch.start-diffContextLines)
		nextEnd := min(len(fullOps), ch.end+diffContextLines)
		if nextStart <= curEnd {
			curEnd = nextEnd
		} else {
			groups = append(groups, opRange{start: curStart, end: curEnd})
			curStart, curEnd = nextStart, nextEnd
		}
	}
	groups = append(groups, opRange{start: curStart, end: curEnd})

	var hunks []string
	totalLines := 0
	for _, g := range groups {
		slice := fullOps[g.start:g.end]
		if len(slice) > maxDiffHunkLines {
			slice = slice[:maxDiffHunkLines]
		}
		if totalLines > 0 && totalLines+len(slice) > maxDiffTotalLines {
			break
		}
		body := make([]string, 0, len(slice))
		oldCount, newCount := 0, 0
		firstOld, firstNew := -1, -1
		for _, op := range slice {
			switch op.kind {
			case '+':
				if firstNew < 0 {
					firstNew = op.newIdx
				}
				if firstOld < 0 {
					firstOld = op.oldIdx
				}
				newCount++
				body = append(body, "+"+newLines[op.newIdx])
			case '-':
				if firstOld < 0 {
					firstOld = op.oldIdx
				}
				if firstNew < 0 {
					firstNew = op.newIdx
				}
				oldCount++
				body = append(body, "-"+oldLines[op.oldIdx])
			default:
				if firstOld < 0 {
					firstOld = op.oldIdx
				}
				if firstNew < 0 {
					firstNew = op.newIdx
				}
				oldCount++
				newCount++
				body = append(body, " "+oldLines[op.oldIdx])
			}
		}
		oldStart := firstOld + 1
		if oldCount == 0 {
			oldStart = firstOld
			if len(oldLines) == 0 {
				oldStart = 0
			}
		}
		newStart := firstNew + 1
		if newCount == 0 {
			newStart = firstNew
			if len(newLines) == 0 {
				newStart = 0
			}
		}
		header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
		hunks = append(hunks, header+"\n"+strings.Join(body, "\n"))
		totalLines += len(body)
	}
	return strings.Join(hunks, "\n"), added, removed
}

func formatFallbackDiffHunk(oldLines, newLines []string, prefix, suffix int) (string, int, int) {
	ctxBefore := min(prefix, diffContextLines)
	ctxAfter := min(suffix, diffContextLines)
	oldStartIdx := prefix - ctxBefore
	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]
	added, removed := len(newMid), len(oldMid)

	budget := maxDiffHunkLines - ctxBefore - ctxAfter
	oldCap, newCap := len(oldMid), len(newMid)
	if oldCap+newCap > budget && budget > 0 {
		half := budget / 2
		if oldCap > half && newCap > budget-half {
			oldCap = half
			newCap = budget - half
		} else if oldCap > half {
			oldCap = max(0, budget-newCap)
		} else {
			newCap = max(0, budget-oldCap)
		}
	}

	body := make([]string, 0, ctxBefore+oldCap+newCap+ctxAfter)
	for i := oldStartIdx; i < prefix; i++ {
		body = append(body, " "+oldLines[i])
	}
	for i := 0; i < oldCap; i++ {
		body = append(body, "-"+oldMid[i])
	}
	for i := 0; i < newCap; i++ {
		body = append(body, "+"+newMid[i])
	}
	afterStart := len(oldLines) - suffix
	for i := 0; i < ctxAfter; i++ {
		body = append(body, " "+oldLines[afterStart+i])
	}
	oldCount := ctxBefore + oldCap + ctxAfter
	newCount := ctxBefore + newCap + ctxAfter
	oldStart := oldStartIdx + 1
	if oldCount == 0 {
		oldStart = 0
	}
	newStart := oldStartIdx + 1
	if newCount == 0 {
		newStart = 0
	}
	header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
	return header + "\n" + strings.Join(body, "\n"), added, removed
}

func diffLinesMyers(a, b []string, maxD int) ([]lineDiffOp, bool) {
	n, m := len(a), len(b)
	limit := min(n+m, maxD)
	traceBuf := make([]int, 0, min((limit+1)*(limit+1), 4096))
	traceOff := make([]int, 0, min(limit+1, 64))
	foundD := -1

	for d := 0; d <= limit; d++ {
		width := 2*d + 1
		off := len(traceBuf)
		traceOff = append(traceOff, off)
		traceBuf = append(traceBuf, make([]int, width)...)
		cur := traceBuf[off : off+width]
		var prev []int
		if d > 0 {
			prevOff := traceOff[d-1]
			prev = traceBuf[prevOff : prevOff+2*(d-1)+1]
		}
		for k := -d; k <= d; k += 2 {
			var x int
			if d == 0 {
				x = 0
			} else {
				downX := -1
				if k < d {
					if px := prev[k+1+(d-1)]; px >= 0 && px-k <= m {
						downX = px
					}
				}
				rightX := -1
				if k > -d {
					if px := prev[k-1+(d-1)]; px >= 0 && px+1 <= n {
						rightX = px + 1
					}
				}
				if downX < 0 && rightX < 0 {
					cur[k+d] = -1
					continue
				}
				if downX >= rightX {
					x = downX
				} else {
					x = rightX
				}
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			cur[k+d] = x
			if x == n && y == m {
				foundD = d
				break
			}
		}
		if foundD >= 0 {
			break
		}
	}
	if foundD < 0 {
		return nil, false
	}

	ops := make([]lineDiffOp, 0, n+m)
	x, y := n, m
	for d := foundD; d > 0; d-- {
		prevOff := traceOff[d-1]
		prev := traceBuf[prevOff : prevOff+2*(d-1)+1]
		k := x - y
		downX := -1
		if k < d {
			if px := prev[k+1+(d-1)]; px >= 0 && px-k <= m {
				downX = px
			}
		}
		rightX := -1
		if k > -d {
			if px := prev[k-1+(d-1)]; px >= 0 && px+1 <= n {
				rightX = px + 1
			}
		}
		var prevK, prevX int
		if downX >= rightX {
			prevK = k + 1
			prevX = downX
		} else {
			prevK = k - 1
			prevX = rightX - 1
		}
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			ops = append(ops, lineDiffOp{kind: ' ', oldIdx: x - 1, newIdx: y - 1})
			x--
			y--
		}
		if x == prevX {
			ops = append(ops, lineDiffOp{kind: '+', oldIdx: x, newIdx: y - 1})
			y--
		} else {
			ops = append(ops, lineDiffOp{kind: '-', oldIdx: x - 1, newIdx: y})
			x--
		}
	}
	for x > 0 && y > 0 {
		ops = append(ops, lineDiffOp{kind: ' ', oldIdx: x - 1, newIdx: y - 1})
		x--
		y--
	}
	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}
	return ops, true
}

func isEmptyJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}"))
}

func countPatchDiffLines(patch string) (added, removed int) {
	for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		if strings.HasPrefix(line, "+") {
			added++
		} else if strings.HasPrefix(line, "-") {
			removed++
		}
	}
	return added, removed
}
