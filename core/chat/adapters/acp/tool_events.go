package acp

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const maxToolCacheEntries = 512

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

type acpSessionInfo struct {
	Title string `json:"title"`
}

type acpUpdatePayload struct {
	SessionUpdate string           `json:"sessionUpdate"`
	ToolCallID    string           `json:"toolCallId"`
	Name          string           `json:"name"`
	Title         string           `json:"title"`
	SessionInfo   *acpSessionInfo  `json:"sessionInfo"`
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
	return adapters.ExtractToolInputDiffMap(toolName, fallbackPath, m)
}

func buildUnifiedDiff(filePath, oldText, newText string, isNewFile bool) (patch string, added, removed int) {
	return adapters.BuildUnifiedDiff(filePath, oldText, newText, isNewFile)
}

func isEmptyJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}"))
}
