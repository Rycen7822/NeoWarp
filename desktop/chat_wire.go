package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type chatHistoryItem struct {
	ItemID            string           `json:"item_id"`
	TurnItemID        string           `json:"turn_item_id"`
	Kind              journal.ItemKind `json:"kind"`
	Role              string           `json:"role"`
	ProducerAgentID   string           `json:"producer_agent_id,omitempty"`
	ProducerParentRef string           `json:"producer_parent_ref,omitempty"`
	LifecycleState    string           `json:"lifecycle_state"`
	PayloadJSON       string           `json:"payload_json"`
	CreatedAt         string           `json:"created_at"`
	UpdatedAt         string           `json:"updated_at"`
}

type chatHistoryPage struct {
	HasMoreBefore  bool                  `json:"has_more_before"`
	BeforeSequence int64                 `json:"before_sequence"`
	Items          []chatHistoryItem     `json:"items"`
	LatestTurn     *chatHistoryItem      `json:"latest_turn,omitempty"`
	Outline        []journal.OutlineItem `json:"outline,omitempty"`
}

func buildWireOutlineEntries(items []journal.OutlineItem) []chatui.OutlineEntry {
	if len(items) == 0 {
		return nil
	}
	out := make([]chatui.OutlineEntry, 0, len(items))
	for i, it := range items {
		id := strings.TrimSpace(it.ItemID)
		if id == "" {
			continue
		}
		seq := it.Sequence
		if seq <= 0 {
			seq = int64(i + 1)
		}
		out = append(out, chatui.NewOutlineEntry(id, seq, chatui.RoleUser, it.Text, it.CreatedAt))
	}
	return out
}

const defaultChatHistoryPageLimit = 250

func extractJSONTextField(raw string) string {
	var p struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal([]byte(raw), &p)
	return p.Text
}

type wireToolPayload struct {
	Text            string          `json:"text,omitempty"`
	ToolName        string          `json:"tool_name,omitempty"`
	ToolNameCC      string          `json:"toolName,omitempty"`
	RawInput        json.RawMessage `json:"raw_input,omitempty"`
	RawInputCC      json.RawMessage `json:"rawInput,omitempty"`
	RawOutput       json.RawMessage `json:"raw_output,omitempty"`
	RawOutCC        json.RawMessage `json:"rawOutput,omitempty"`
	Output          string          `json:"output,omitempty"`
	OutputTruncated bool            `json:"output_truncated,omitempty"`
	FilePath        string          `json:"file_path,omitempty"`
	FilePathCC      string          `json:"filePath,omitempty"`
	Path            string          `json:"path,omitempty"`
	DiffPatch       string          `json:"diff_patch,omitempty"`
	DiffCC          string          `json:"diffPatch,omitempty"`
	Added           int             `json:"added,omitempty"`
	Removed         int             `json:"removed,omitempty"`
	ExitCode        *int            `json:"exit_code,omitempty"`
	ExitCodeCC      *int            `json:"exitCode,omitempty"`
	IsError         bool            `json:"is_error,omitempty"`
	IsErrorCC       bool            `json:"isError,omitempty"`
	Status          string          `json:"status,omitempty"`
	Lifecycle       string          `json:"lifecycle_state,omitempty"`
	DurationMs      int64           `json:"duration_ms,omitempty"`
	DurationCC      int64           `json:"durationMs,omitempty"`
}

type wireTurnPayload struct {
	TurnID      string   `json:"turnID,omitempty"`
	TurnIDSnake string   `json:"turn_id,omitempty"`
	UserItemID  string   `json:"userItemId,omitempty"`
	StartedAt   string   `json:"startedAt,omitempty"`
	CompletedAt string   `json:"completedAt,omitempty"`
	DurationMs  int64    `json:"durationMs,omitempty"`
	DurationSN  int64    `json:"duration_ms,omitempty"`
	Outcome     string   `json:"outcome,omitempty"`
	ToolCount   int      `json:"toolCount,omitempty"`
	ErrorCount  int      `json:"errorCount,omitempty"`
	Added       int      `json:"added,omitempty"`
	Removed     int      `json:"removed,omitempty"`
	Files       []string `json:"files,omitempty"`
}

type wireStatusPayload struct {
	Text          string `json:"text,omitempty"`
	Notice        bool   `json:"notice,omitempty"`
	Presentation  string `json:"presentation,omitempty"`
	Detail        string `json:"detail,omitempty"`
	Meta          string `json:"meta,omitempty"`
	HarnessSwitch *struct {
		FromAgent string `json:"fromAgent,omitempty"`
		ToAgent   string `json:"toAgent,omitempty"`
		ToModel   string `json:"toModel,omitempty"`
	} `json:"harnessSwitch,omitempty"`
}

type wireMessageMetaPayload struct {
	StartedAt   string                    `json:"startedAt,omitempty"`
	StartedSN   string                    `json:"started_at,omitempty"`
	CompletedAt string                    `json:"completedAt,omitempty"`
	CompletedSN string                    `json:"completed_at,omitempty"`
	CreatedAt   string                    `json:"created_at,omitempty"`
	Timestamp   string                    `json:"timestamp,omitempty"`
	DurationMs  int64                     `json:"duration_ms,omitempty"`
	DurationCC  int64                     `json:"durationMs,omitempty"`
	Attachments []rpcv1.ChatAttachmentRef `json:"attachments,omitempty"`
	Reply       *chatui.ReplyTarget       `json:"reply,omitempty"`
}

type wirePromptOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

type wireWhenCondition struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}

type wirePromptQuestion struct {
	ID           string              `json:"id"`
	Header       string              `json:"header,omitempty"`
	Prompt       string              `json:"prompt,omitempty"`
	Type         string              `json:"type,omitempty"`
	Required     bool                `json:"required,omitempty"`
	MultiSelect  bool                `json:"multi_select,omitempty"`
	FreeText     bool                `json:"free_text,omitempty"`
	Secret       bool                `json:"secret,omitempty"`
	OtherFieldID string              `json:"other_field_id,omitempty"`
	Default      any                 `json:"default,omitempty"`
	Options      []wirePromptOption  `json:"options,omitempty"`
	When         []wireWhenCondition `json:"when,omitempty"`
}

type wirePromptResolution struct {
	Decision      string              `json:"decision,omitempty"`
	Feedback      string              `json:"feedback,omitempty"`
	Answers       map[string][]string `json:"answers,omitempty"`
	CustomAnswers map[string]string   `json:"custom_answers,omitempty"`
	FormResponse  map[string]any      `json:"form_response,omitempty"`
}

type wirePendingPrompt struct {
	PromptID        string                `json:"prompt_id"`
	RequestID       string                `json:"request_id,omitempty"`
	ToolUseID       string                `json:"tool_use_id,omitempty"`
	Kind            string                `json:"kind,omitempty"`
	Status          string                `json:"status,omitempty"`
	RiskLevel       string                `json:"risk_level,omitempty"`
	Title           string                `json:"title,omitempty"`
	ToolName        string                `json:"tool_name,omitempty"`
	Summary         string                `json:"summary,omitempty"`
	CommandPreview  string                `json:"command_preview,omitempty"`
	DiffPreview     string                `json:"diff_preview,omitempty"`
	SecurityWarning string                `json:"security_warning,omitempty"`
	AllowSession    bool                  `json:"allow_session,omitempty"`
	AllowProject    bool                  `json:"allow_project,omitempty"`
	Questions       []wirePromptQuestion  `json:"questions,omitempty"`
	Resolution      *wirePromptResolution `json:"resolution,omitempty"`
}

func firstJSONString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var reShowingLineRange = regexp.MustCompile(`(?i)^\s*\[?showing\s+lines?\s+(\d+)\s*(?:-|–|—|~|\.\.|to)\s*(\d+)\b`)

func jsonPositiveInt(v any) int {
	switch tv := v.(type) {
	case float64:
		if tv > 0 {
			return int(tv)
		}
	case int:
		if tv > 0 {
			return tv
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(tv)); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func firstJSONInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if n := jsonPositiveInt(m[k]); n > 0 {
			return n
		}
	}
	return 0
}

func isReadLikeToolName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(low, "read") || strings.Contains(low, "view")
}

func matchShowingLineRange(line string) (int, int, bool) {
	m := reShowingLineRange.FindStringSubmatch(line)
	if len(m) != 3 {
		return 0, 0, false
	}
	start, err1 := strconv.Atoi(m[1])
	end, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil || start <= 0 || end < start {
		return 0, 0, false
	}
	return start, end, true
}

func parseReadOutputShowingRange(output string) (int, int) {
	if strings.TrimSpace(output) == "" {
		return 0, 0
	}
	norm := strings.ReplaceAll(output, "\r\n", "\n")
	headNonEmpty := 0
	for pos := 0; pos < len(norm) && headNonEmpty < 5; {
		nl := strings.IndexByte(norm[pos:], '\n')
		var line string
		if nl < 0 {
			line = norm[pos:]
			pos = len(norm)
		} else {
			line = norm[pos : pos+nl]
			pos += nl + 1
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		headNonEmpty++
		if s, e, ok := matchShowingLineRange(line); ok {
			return s, e
		}
	}
	tailNonEmpty := 0
	for end := len(norm); end > 0 && tailNonEmpty < 2; {
		nl := strings.LastIndexByte(norm[:end], '\n')
		var line string
		if nl < 0 {
			line = norm[:end]
			end = 0
		} else {
			line = norm[nl+1 : end]
			end = nl
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		tailNonEmpty++
		if s, e, ok := matchShowingLineRange(line); ok {
			return s, e
		}
	}
	return 0, 0
}

func parseNumberedLinePrefix(line string) (int, string, bool) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	start := i
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i == start || i-start > 7 {
		return 0, "", false
	}
	num, err := strconv.Atoi(line[start:i])
	if err != nil || num <= 0 {
		return 0, "", false
	}
	rest := line[i:]
	switch {
	case strings.HasPrefix(rest, "\u2192"):
		return num, "\u2192", true
	case strings.HasPrefix(rest, "\t"):
		return num, "\t", true
	case strings.HasPrefix(rest, "|"):
		return num, "|", true
	case strings.HasPrefix(rest, ":"):
		if len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t' {
			return num, ":", true
		}
	}
	return 0, "", false
}

func parseReadOutputNumberedRange(output string, expectedStart int) (int, int) {
	if strings.TrimSpace(output) == "" {
		return 0, 0
	}
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	firstIdx, firstNum, firstSep := -1, 0, ""
	checked := 0
	for i, raw := range lines {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if n, sep, ok := parseNumberedLinePrefix(raw); ok {
			firstIdx, firstNum, firstSep = i, n, sep
			break
		}
		checked++
		if checked >= 4 {
			return 0, 0
		}
	}
	if firstIdx < 0 || (expectedStart > 0 && firstNum != expectedStart) {
		return 0, 0
	}
	lastNum := firstNum
	matchedCount := 1
	sawNext := false
	for i := firstIdx + 1; i < len(lines); i++ {
		if n, sep, ok := parseNumberedLinePrefix(lines[i]); ok && sep == firstSep && n > lastNum {
			if matchedCount == 1 && n == firstNum+1 {
				sawNext = true
			}
			lastNum = n
			matchedCount++
		}
	}
	if matchedCount >= 2 && !sawNext {
		return 0, 0
	}
	if matchedCount == 1 && expectedStart == 0 && firstSep == ":" {
		return 0, 0
	}
	return firstNum, lastNum
}

func extractToolLineRange(name, filePath string, inMap, outMap map[string]any, output string) (int, int) {
	isRead := isReadLikeToolName(name)
	var start, end int
	if inMap != nil {
		start = firstJSONInt(inMap,
			"start_line", "StartLine", "line_start", "lineStart",
			"from_line", "fromLine", "offset", "line", "Line",
		)
		end = firstJSONInt(inMap,
			"end_line", "EndLine", "line_end", "lineEnd", "to_line", "toLine",
		)
		for _, k := range []string{"view_range", "line_range", "lineRange", "range"} {
			arr, ok := inMap[k].([]any)
			if !ok || len(arr) < 2 {
				continue
			}
			if start == 0 {
				start = jsonPositiveInt(arr[0])
			}
			if end == 0 {
				end = jsonPositiveInt(arr[1])
			}
		}
		if end == 0 && (isRead || jsonPositiveInt(inMap["offset"]) > 0) {
			if limit := firstJSONInt(inMap, "limit", "num_lines", "line_count", "lineCount", "max_lines", "maxLines"); limit > 0 {
				if start == 0 && isRead && filePath != "" {
					start = 1
				}
				if start > 0 {
					end = start + limit - 1
				}
			}
		}
	}
	if isRead {
		if outMap != nil {
			if outStart := firstJSONInt(outMap, "start_line", "StartLine", "line_start", "lineStart"); outStart > 0 && start == 0 {
				start = outStart
			}
			if outEnd := firstJSONInt(outMap, "end_line", "EndLine", "line_end", "lineEnd"); outEnd > 0 {
				if end == 0 || (start > 0 && outEnd >= start && outEnd < end) {
					end = outEnd
				}
			}
		}
		if outStart, outEnd := parseReadOutputShowingRange(output); outStart > 0 && outEnd >= outStart {
			if start == 0 {
				start, end = outStart, outEnd
			} else if start == outStart && (end == 0 || outEnd < end) {
				end = outEnd
			}
		}
		if end == 0 && output != "" {
			if outStart, outEnd := parseReadOutputNumberedRange(output, start); outStart > 0 && outEnd >= outStart {
				if start == 0 {
					start = outStart
				}
				end = outEnd
			}
		}
	}
	if end > 0 && end < start {
		end = 0
	}
	return start, end
}

func firstJSONIntPtr(m map[string]any, keys ...string) *int {
	for _, k := range keys {
		if f, ok := m[k].(float64); ok {
			v := int(f)
			return &v
		}
	}
	return nil
}

func extractContentBlocksText(v any) string {
	switch tv := v.(type) {
	case string:
		return tv
	case map[string]any:
		if text := firstJSONString(tv, "text", "output", "content"); text != "" {
			return text
		}
		if inner, ok := tv["content"]; ok {
			return extractContentBlocksText(inner)
		}
		return ""
	case []any:
		var parts []string
		for _, elem := range tv {
			blk, ok := elem.(map[string]any)
			if !ok {
				if s, ok := elem.(string); ok && strings.TrimSpace(s) != "" {
					parts = append(parts, s)
				}
				continue
			}
			if text, ok := blk["text"].(string); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, text)
			} else if inner, ok := blk["content"]; ok {
				if nested := extractContentBlocksText(inner); strings.TrimSpace(nested) != "" {
					parts = append(parts, nested)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func formatRawToolOutput(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if text := firstJSONString(m, "combinedOutput", "output", "text", "content"); text != "" {
			return text
		}
		if contentRaw, ok := m["content"]; ok {
			if text := extractContentBlocksText(contentRaw); strings.TrimSpace(text) != "" {
				return text
			}
		}
		stdout := firstJSONString(m, "stdout")
		stderr := firstJSONString(m, "stderr")
		if stdout != "" && stderr != "" {
			return stdout + "\n" + stderr
		}
		if stdout != "" {
			return stdout
		}
		if stderr != "" {
			return stderr
		}
		if text := firstJSONString(m, "error", "message"); text != "" {
			return text
		}
		return ""
	}
	var blocks []any
	if json.Unmarshal(raw, &blocks) == nil {
		return extractContentBlocksText(blocks)
	}
	return trimmed
}

func toolStatusFromWire(lifecycle string, isErr bool) chatui.ToolStatus {
	switch strings.ToLower(strings.TrimSpace(lifecycle)) {
	case "running", "in_progress", "pending":
		return chatui.ToolStatusRunning
	case "failed", "error":
		return chatui.ToolStatusFailed
	case "interrupted", "cancelled", "canceled":
		return chatui.ToolStatusInterrupted
	default:
		if isErr {
			return chatui.ToolStatusFailed
		}
		return chatui.ToolStatusDone
	}
}

func isRedundantToolSummary(summary, name string) bool {
	s := strings.ToLower(strings.TrimSpace(summary))
	if s == "" {
		return true
	}
	if strings.EqualFold(s, strings.TrimSpace(name)) {
		return true
	}
	switch s {
	case "read_file", "edit_file", "write_file", "run_command", "execute", "bash", "shell", "tool":
		return true
	default:
		return false
	}
}

func buildWireToolBlock(it journal.WireItem) (chatui.ToolBlock, bool) {
	blk, _, ok := buildWireToolBlockWithSubagent(it)
	return blk, ok
}

func buildWireToolBlockWithSubagent(it journal.WireItem) (chatui.ToolBlock, *subagentInvocation, bool) {
	var tp wireToolPayload
	if strings.TrimSpace(it.PayloadJSON) != "" {
		_ = json.Unmarshal([]byte(it.PayloadJSON), &tp)
	}
	rawIn := it.RawInput
	if len(rawIn) == 0 {
		rawIn = tp.RawInput
	}
	if len(rawIn) == 0 {
		rawIn = tp.RawInputCC
	}
	rawOut := it.RawOutput
	if len(rawOut) == 0 {
		rawOut = tp.RawOutput
	}
	if len(rawOut) == 0 {
		rawOut = tp.RawOutCC
	}
	toolName := firstNonEmptyString(it.ToolName, tp.ToolName, tp.ToolNameCC)
	filePath := normalizeChatFilePath(firstNonEmptyString(it.FilePath, tp.FilePath, tp.FilePathCC, tp.Path))
	diffPatch := firstNonBlankRawString(it.DiffPatch, tp.DiffPatch, tp.DiffCC)
	exitCode := it.ExitCode
	if exitCode == nil {
		exitCode = tp.ExitCode
	}
	if exitCode == nil {
		exitCode = tp.ExitCodeCC
	}
	hasStructured := toolName != "" ||
		filePath != "" ||
		diffPatch != "" ||
		exitCode != nil ||
		len(rawIn) > 0 ||
		len(rawOut) > 0 ||
		strings.TrimSpace(it.OutputHead) != "" ||
		strings.TrimSpace(tp.Output) != "" ||
		it.IsError ||
		tp.IsError ||
		tp.IsErrorCC
	if !hasStructured {
		return chatui.ToolBlock{}, nil, false
	}

	name := normalizeWireToolName(firstNonEmptyString(toolName, it.Text, "tool"))
	lifecycle := firstNonEmptyString(it.LifecycleState, tp.Lifecycle, tp.Status)
	output := firstNonEmptyString(it.OutputHead, tp.Output, formatRawToolOutput(rawOut))

	var command, summary, thenRunCmd, thenRunStatus, todoStepsJSON string
	var questionCount int
	var inMap map[string]any
	if len(rawIn) > 0 {
		if json.Unmarshal(rawIn, &inMap) == nil {
			command = firstJSONString(inMap, "command", "cmd", "CommandLine")
			thenRunCmd = extractThenRunCommand(inMap["then_run"])
			if filePath == "" {
				filePath = normalizeChatFilePath(firstJSONString(
					inMap, "file_path", "path", "filepath", "file",
					"Path", "AbsolutePath", "TargetFile", "DirectoryPath",
				))
			}
			summary = firstJSONString(
				inMap, "toolSummary", "tool_summary", "ToolSummary",
				"Description", "description", "focus", "Focus",
				"title", "Title", "pattern", "Pattern", "query", "Query",
				"url", "Url", "action", "Action", "prompt", "Prompt",
			)
			if diffPatch == "" {
				diffPatch = firstJSONString(inMap, "diff_patch", "diff", "patch")
			}
		}
	}
	var added, removed int
	var outMap map[string]any
	if len(rawOut) > 0 {
		if json.Unmarshal(rawOut, &outMap) == nil {
			if diffPatch == "" {
				diffPatch = firstJSONString(outMap, "diff_patch", "diff", "patch")
			}
			if exitCode == nil {
				exitCode = firstJSONIntPtr(outMap, "exit_code", "exitCode")
			}
			if trCmd, trStatus, trExit := extractMetisActionFusion(outMap); trCmd != "" || trStatus != "" {
				if trCmd != "" {
					thenRunCmd = trCmd
				}
				if trStatus != "" {
					thenRunStatus = trStatus
				}
				if exitCode == nil && trExit != nil {
					exitCode = trExit
				}
			}
			if dPatch, dAdd, dRem := extractToolOutputDiffDetails(outMap); dPatch != "" || dAdd > 0 || dRem > 0 {
				if diffPatch == "" && dPatch != "" {
					diffPatch = dPatch
				}
				if dAdd > 0 || dRem > 0 {
					added = dAdd
					removed = dRem
				}
			}
			if diffPatch == "" {
				if outPath, outPatch, outAdd, outRem := adapters.ExtractToolOutputDiffMap(filePath, outMap); outPatch != "" {
					if filePath == "" && outPath != "" {
						filePath = normalizeChatFilePath(outPath)
					}
					diffPatch = outPatch
					if added == 0 && removed == 0 {
						added, removed = outAdd, outRem
					}
				}
			}
		}
	}
	if diffPatch == "" && inMap != nil {
		if inPath, inPatch, inAdd, inRem := adapters.ExtractToolInputDiffMap(name, filePath, inMap); inPatch != "" {
			if filePath == "" && inPath != "" {
				filePath = normalizeChatFilePath(inPath)
			}
			diffPatch = inPatch
			if added == 0 && removed == 0 {
				added, removed = inAdd, inRem
			}
		}
	}
	if todoJSON, todoSum := extractWireTodoToolDisplay(name, inMap, outMap); todoJSON != "" || todoSum != "" {
		todoStepsJSON = todoJSON
		if todoSum != "" {
			summary = todoSum
		}
	} else if taskSum := formatWireManageTaskSummary(name, inMap); taskSum != "" {
		summary = taskSum
	} else if wfSum := formatWireWorkflowSummary(name, inMap); wfSum != "" {
		summary = wfSum
	} else if qCount, qSum, qOut, isAsk := extractWireAskQuestionDisplay(name, inMap, output); isAsk {
		questionCount = qCount
		if qSum != "" {
			summary = qSum
		}
		if qOut != "" {
			output = qOut
		}
	}
	isErr := it.IsError || tp.IsError || tp.IsErrorCC ||
		strings.EqualFold(lifecycle, "failed") ||
		(exitCode != nil && *exitCode != 0)
	if added == 0 && removed == 0 {
		added = it.Added
		if added == 0 {
			added = tp.Added
		}
		removed = it.Removed
		if removed == 0 {
			removed = tp.Removed
		}
	}
	if added == 0 && removed == 0 && diffPatch != "" {
		added, removed = countUnifiedDiffLines(diffPatch)
	}
	if added == 0 && removed == 0 && inMap != nil {
		added, removed = estimateToolInputDiffCounts(name, inMap)
	}
	suppressSubagentCard := false
	if subName, subSummary, suppress, matched := resolveSubagentActionDisplay(name, inMap, outMap); matched {
		name = subName
		summary = subSummary
		suppressSubagentCard = suppress
	}
	blockKind := "tool"
	var argsJSON string
	if mcpName, mcpArgSum, mcpArgsJSON, isMCP := chatui.ParseMCPToolCall(name, inMap); isMCP {
		blockKind = "mcp"
		if mcpName != "" {
			name = mcpName
		}
		summary = mcpArgSum
		argsJSON = mcpArgsJSON
		filePath = ""
		command = ""
		if output == "" && len(rawOut) > 0 {
			output = chatui.FormatPrettyJSONString(string(rawOut))
		} else if output != "" && !strings.Contains(output, "\n") {
			if pretty := chatui.FormatPrettyJSONString(output); pretty != "" {
				output = pretty
			}
		}
	} else {
		if filePath != "" && isRedundantToolSummary(summary, name) {
			summary = filePath
		} else if command != "" && isRedundantToolSummary(summary, name) {
			summary = command
		} else if summary == "" {
			summary = firstNonEmptyString(filePath, command, name)
		}
		if name != "" && len(summary) > len(name)+1 && strings.EqualFold(summary[:len(name)], name) && summary[len(name)] == ' ' {
			if trimmed := strings.TrimSpace(summary[len(name)+1:]); trimmed != "" {
				summary = trimmed
			}
		}
	}

	line, endLine := extractToolLineRange(name, filePath, inMap, outMap, output)
	st := toolStatusFromWire(lifecycle, isErr)
	outputTruncated := it.OutputTruncated || tp.OutputTruncated ||
		strings.Contains(output, " bytes truncated] ...")
	blk := chatui.ToolBlock{
		ID:              it.ItemID,
		Kind:            blockKind,
		Name:            name,
		Summary:         summary,
		Path:            filePath,
		Line:            line,
		EndLine:         endLine,
		Command:         command,
		ArgsJSON:        argsJSON,
		Output:          output,
		OutputTruncated: outputTruncated,
		ThenRunCommand:  thenRunCmd,
		ThenRunStatus:   thenRunStatus,
		Status:          st,
		QuestionCount:   questionCount,
		DiffPatch:       diffPatch,
		Additions:       added,
		Deletions:       removed,
		TodoStepsJSON:   todoStepsJSON,
	}
	var subInv *subagentInvocation
	if !suppressSubagentCard {
		if inv, ok := extractSubagentInvocation(name, it.ItemID, inMap, outMap, output, st); ok {
			blk.Kind = "subagent"
			blk.IsSubagent = true
			blk.SubagentID = inv.workerID
			if inv.name != "" {
				blk.Name = inv.name
			}
			if inv.summary != "" {
				blk.Summary = inv.summary
			}
			subInv = &inv
		}
	}
	return blk, subInv, true
}

func firstJSONStringSlice(m map[string]any, keys ...string) []string {
	for _, k := range keys {
		list, ok := m[k].([]any)
		if !ok || len(list) == 0 {
			continue
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func isRawSubagentManagerTool(name string) bool {
	switch normalizeSubagentToolBase(name) {
	case "swarm", "manage_subagents", "subagent", "collabagenttoolcall",
		"sendmessage", "send_message", "taskstop", "task_stop",
		"close_agent", "closeagent", "kill_agent", "interrupt_agent":
		return true
	default:
		return isSubagentKillToolName(name)
	}
}

func isSpecializedSubagentActionTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "spawn_subagent", "kill_subagent", "wait_agent", "send_input", "swarm_status":
		return true
	default:
		return false
	}
}

func extractThenRunCommand(v any) string {
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv)
	case map[string]any:
		return firstJSONString(tv, "command", "cmd")
	default:
		return ""
	}
}

func extractMetisActionFusion(outMap map[string]any) (cmd, status string, exitCode *int) {
	details, ok := outMap["details"].(map[string]any)
	if !ok {
		return "", "", nil
	}
	fusion, ok := details["metisActionFusion"].(map[string]any)
	if !ok {
		return "", "", nil
	}
	cmdObj, ok := fusion["command"].(map[string]any)
	if !ok {
		return "", "", nil
	}
	return firstJSONString(cmdObj, "command"),
		strings.ToLower(firstJSONString(cmdObj, "status")),
		firstJSONIntPtr(cmdObj, "exitCode", "exit_code")
}

func extractToolOutputDiffDetails(outMap map[string]any) (diffPatch string, added, removed int) {
	details, ok := outMap["details"].(map[string]any)
	if !ok {
		return "", 0, 0
	}
	if wd, ok := details["metisWriteDiff"].(map[string]any); ok {
		added = firstJSONInt(wd, "added")
		removed = firstJSONInt(wd, "removed")
	}
	if d := firstJSONString(details, "diff_patch", "diff", "patch"); d != "" {
		diffPatch = d
		if added == 0 && removed == 0 {
			added, removed = countUnifiedDiffLines(d)
		}
	}
	return diffPatch, added, removed
}

func countUnifiedDiffLines(diff string) (added, removed int) {
	for _, line := range strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "@@") {
			continue
		}
		switch line[0] {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return added, removed
}

func estimateToolInputDiffCounts(toolName string, inMap map[string]any) (added, removed int) {
	low := strings.ToLower(strings.TrimSpace(toolName))
	if !(strings.Contains(low, "edit") || strings.Contains(low, "write") ||
		strings.Contains(low, "patch") || strings.Contains(low, "create")) {
		return 0, 0
	}
	if edits, ok := inMap["edits"].([]any); ok && len(edits) > 0 {
		for _, item := range edits {
			em, ok := item.(map[string]any)
			if !ok {
				continue
			}
			oldText := firstJSONStringRaw(em, "oldText", "old_text", "old_string", "Target", "target")
			newText := firstJSONStringRaw(em, "newText", "new_text", "new_string", "Replacement", "replacement")
			a, r := wireDiffLineDelta(oldText, newText)
			added += a
			removed += r
		}
		return added, removed
	}
	oldText := firstJSONStringRaw(inMap, "oldText", "old_text", "old_string", "Target", "target")
	newText := firstJSONStringRaw(inMap, "newText", "new_text", "new_string", "Replacement", "replacement")
	if oldText != "" || newText != "" {
		return wireDiffLineDelta(oldText, newText)
	}
	if content := firstJSONStringRaw(inMap, "content", "Content"); content != "" {
		return wireCountTextLines(content), 0
	}
	return 0, 0
}

func firstJSONStringRaw(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			return s
		}
	}
	return ""
}

func wireCountTextLines(s string) int {
	if s == "" {
		return 0
	}
	norm := strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if norm == "" {
		return 1
	}
	return strings.Count(norm, "\n") + 1
}

func wireDiffLineDelta(oldText, newText string) (added, removed int) {
	if oldText == newText {
		return 0, 0
	}
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		norm := strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
		return strings.Split(norm, "\n")
	}
	a := split(oldText)
	b := split(newText)
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	a = a[p:]
	b = b[p:]
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a = a[:len(a)-1]
		b = b[:len(b)-1]
	}
	return len(b), len(a)
}

func parseWireTimestamp(raw string) time.Time {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return time.Time{}
	}
	if ts := journal.ParseTime(clean); !ts.IsZero() {
		return ts.Local()
	}
	if ts, err := time.Parse(time.RFC3339, clean); err == nil {
		return ts.Local()
	}
	return time.Time{}
}

func isFallbackToolSummary(summary, name, command, path string) bool {
	s := strings.TrimSpace(summary)
	if isRedundantToolSummary(s, name) {
		return true
	}
	return (command != "" && s == strings.TrimSpace(command)) ||
		(path != "" && s == strings.TrimSpace(path))
}

func parseWireMetaAndTiming(it journal.WireItem) (time.Time, time.Time, int64, wireMessageMetaPayload) {
	var meta wireMessageMetaPayload
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &meta)
	}
	created := parseWireTimestamp(firstNonEmptyString(
		it.CreatedAt, meta.StartedAt, meta.StartedSN, meta.CreatedAt, meta.Timestamp,
	))
	durMs := it.DurationMs
	if durMs <= 0 {
		durMs = meta.DurationMs
	}
	if durMs <= 0 {
		durMs = meta.DurationCC
	}
	var completed time.Time
	if it.LifecycleState != "running" {
		completed = parseWireTimestamp(firstNonEmptyString(it.UpdatedAt, meta.CompletedAt, meta.CompletedSN))
		if durMs <= 0 && !created.IsZero() && !completed.IsZero() && completed.After(created) {
			durMs = completed.Sub(created).Milliseconds()
		}
		if completed.IsZero() && !created.IsZero() && durMs > 0 {
			completed = created.Add(time.Duration(durMs) * time.Millisecond)
		}
	}
	return created, completed, durMs, meta
}

func wireItemFromHistoryItem(it chatHistoryItem) journal.WireItem {
	return journal.WireItem{
		ItemID:            it.ItemID,
		Kind:              it.Kind,
		Role:              it.Role,
		ProducerAgentID:   it.ProducerAgentID,
		ProducerParentRef: it.ProducerParentRef,
		TurnItemID:        it.TurnItemID,
		LifecycleState:    it.LifecycleState,
		Text:              extractJSONTextField(it.PayloadJSON),
		PayloadJSON:       it.PayloadJSON,
		CreatedAt:         it.CreatedAt,
		UpdatedAt:         it.UpdatedAt,
	}
}

func mapWireStatusPresentation(it journal.WireItem, body string) (string, string, string, string) {
	var sp wireStatusPayload
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &sp)
	}
	if body == "" {
		body = sp.Text
	}
	pres := strings.ToLower(strings.TrimSpace(sp.Presentation))
	meta := strings.TrimSpace(sp.Meta)
	detail := strings.TrimSpace(sp.Detail)
	switch pres {
	case "harness-switched", "switched":
		if sp.HarnessSwitch != nil {
			if meta == "" && strings.TrimSpace(sp.HarnessSwitch.ToModel) != "" {
				meta = strings.TrimSpace(sp.HarnessSwitch.ToModel)
			}
			fromLbl := chatui.AgentDisplayName(sp.HarnessSwitch.FromAgent)
			toLbl := chatui.AgentDisplayName(sp.HarnessSwitch.ToAgent)
			if fromLbl != "" && toLbl != "" {
				body = fmt.Sprintf("%s → %s", fromLbl, toLbl)
			}
		}
		return "switched", body, detail, meta
	case "compaction":
		trimmed := strings.TrimSpace(body)
		const compactPrefix = "Context compacted ("
		if strings.EqualFold(trimmed, "Context compacted") {
			body = ""
		} else if len(trimmed) > len(compactPrefix) &&
			strings.EqualFold(trimmed[:len(compactPrefix)], compactPrefix) &&
			strings.HasSuffix(trimmed, ")") {
			if meta == "" {
				meta = strings.TrimSpace(trimmed[len(compactPrefix) : len(trimmed)-1])
			}
			body = ""
		}
		return "compaction", body, detail, meta
	case "forked":
		return "forked", body, detail, meta
	case "cleared", "context-cleared":
		if strings.EqualFold(strings.TrimSpace(body), "Context cleared") {
			body = ""
		}
		return "cleared", body, detail, meta
	case "account_switch":
		return "account_switch", body, detail, meta
	default:
		if sp.Notice {
			return "notice", body, detail, meta
		}
		return "", body, detail, meta
	}
}

func parseWireTurnSettlement(it journal.WireItem) (string, int64, int, int, []string, bool) {
	if it.Kind != journal.ItemKindTurn {
		return "", 0, 0, 0, nil, false
	}
	var tp wireTurnPayload
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &tp)
	}
	turnID := firstNonEmptyString(it.TurnItemID, tp.TurnID, tp.TurnIDSnake, it.ItemID)
	lifecycle := strings.ToLower(strings.TrimSpace(firstNonEmptyString(it.LifecycleState, tp.Outcome)))
	settled := lifecycle == "completed" || lifecycle == "failed" ||
		lifecycle == "interrupted" || lifecycle == "cancelled" || lifecycle == "canceled"
	if !settled || turnID == "" {
		return turnID, 0, 0, 0, nil, false
	}
	durMs := it.DurationMs
	if durMs <= 0 {
		durMs = tp.DurationMs
	}
	if durMs <= 0 {
		durMs = tp.DurationSN
	}
	if durMs <= 0 {
		start := parseWireTimestamp(firstNonEmptyString(it.CreatedAt, tp.StartedAt))
		end := parseWireTimestamp(firstNonEmptyString(it.UpdatedAt, tp.CompletedAt))
		if !start.IsZero() && !end.IsZero() && end.After(start) {
			durMs = end.Sub(start).Milliseconds()
		}
	}
	added := it.Added
	if added == 0 {
		added = tp.Added
	}
	removed := it.Removed
	if removed == 0 {
		removed = tp.Removed
	}
	return turnID, durMs, added, removed, tp.Files, true
}

func buildTurnSummaryFromRows(
	rows []*chatui.MessageRow,
	turnID string,
	durMs int64,
	fallbackAdded, fallbackRemoved int,
	payloadFiles []string,
) *chatui.TurnSummary {
	type filePatchAcc struct {
		summary     chatui.DiffFileSummary
		parts       []string
		seenPatches map[string]struct{}
	}
	fileOrder := make([]string, 0, len(payloadFiles))
	fileMap := make(map[string]*filePatchAcc)
	for _, r := range rows {
		if r == nil || r.TurnID != turnID {
			continue
		}
		for _, tb := range r.Tools.Peek() {
			fp := normalizeChatFilePath(tb.Path)
			if fp == "" || (tb.DiffPatch == "" && tb.Additions == 0 && tb.Deletions == 0) {
				continue
			}
			ent, ok := fileMap[fp]
			if !ok {
				ent = &filePatchAcc{summary: chatui.DiffFileSummary{Path: fp}}
				fileMap[fp] = ent
				fileOrder = append(fileOrder, fp)
			}
			ent.summary.Additions += tb.Additions
			ent.summary.Deletions += tb.Deletions
			if tb.DiffPatch != "" {
				if len(ent.parts) == 0 {
					ent.parts = append(ent.parts, tb.DiffPatch)
				} else if len(ent.parts) == 1 && ent.parts[0] == tb.DiffPatch {
					continue
				} else {
					if ent.seenPatches == nil {
						ent.seenPatches = map[string]struct{}{ent.parts[0]: {}}
					}
					if _, dup := ent.seenPatches[tb.DiffPatch]; dup {
						continue
					}
					ent.seenPatches[tb.DiffPatch] = struct{}{}
					ent.parts = append(ent.parts, tb.DiffPatch)
				}
			}
		}
	}
	for _, rawFP := range payloadFiles {
		fp := normalizeChatFilePath(rawFP)
		if fp == "" {
			continue
		}
		if _, exists := fileMap[fp]; !exists {
			fileMap[fp] = &filePatchAcc{summary: chatui.DiffFileSummary{Path: fp}}
			fileOrder = append(fileOrder, fp)
		}
	}
	files := make([]chatui.DiffFileSummary, 0, len(fileOrder))
	totalAdd, totalDel := 0, 0
	for _, fp := range fileOrder {
		ent := fileMap[fp]
		switch len(ent.parts) {
		case 1:
			ent.summary.Patch = ent.parts[0]
		default:
			if len(ent.parts) > 1 {
				ent.summary.Patch = strings.Join(ent.parts, "\n")
			}
		}
		files = append(files, ent.summary)
		totalAdd += ent.summary.Additions
		totalDel += ent.summary.Deletions
	}
	if totalAdd == 0 && fallbackAdded > 0 {
		totalAdd = fallbackAdded
	}
	if totalDel == 0 && fallbackRemoved > 0 {
		totalDel = fallbackRemoved
	}
	return &chatui.TurnSummary{
		TurnID:         turnID,
		Duration:       time.Duration(durMs) * time.Millisecond,
		Settled:        true,
		Files:          files,
		TotalAdditions: totalAdd,
		TotalDeletions: totalDel,
	}
}

func findTurnAnchorRow(rows []*chatui.MessageRow, turnID string) *chatui.MessageRow {
	var lastAsst, lastFailure, lastAny *chatui.MessageRow
	for _, r := range rows {
		if r == nil || r.TurnID != turnID || r.Role == chatui.RoleUser || r.NoticeKind != "" {
			continue
		}
		lastAny = r
		if r.Role == chatui.RoleAssistant && !r.OutlivesTurn && !r.ExplainsTurn {
			hasBody := strings.TrimSpace(r.Text.Peek()) != "" ||
				(r.OpenUISource != nil && strings.TrimSpace(r.OpenUISource.Peek()) != "")
			if hasBody {
				lastAsst = r
			}
		} else if r.Role == chatui.RoleSystem && r.ReportsFailure {
			lastFailure = r
		}
	}
	if lastAsst != nil {
		return lastAsst
	}
	if lastFailure != nil {
		return lastFailure
	}
	return lastAny
}

func mapWireAttachments(refs []rpcv1.ChatAttachmentRef, decodeThumbs bool) []chatui.Attachment {
	if len(refs) == 0 {
		return nil
	}
	out := make([]chatui.Attachment, 0, len(refs))
	for i, ref := range refs {
		cleanPath := strings.TrimSpace(ref.Path)
		name := strings.TrimSpace(ref.Name)
		if name == "" && cleanPath != "" {
			name = baseNameOrFallback(cleanPath, cleanPath)
		}
		id := strings.TrimSpace(ref.ID)
		if id == "" {
			id = fmt.Sprintf("att-%d", i+1)
		}
		mime := strings.TrimSpace(ref.MimeType)
		if mime == "" && cleanPath != "" {
			mime = imageMIMETypeForPath(cleanPath)
		}
		att := chatui.Attachment{
			ID:        id,
			Name:      name,
			Path:      cleanPath,
			MimeType:  mime,
			SizeBytes: ref.SizeBytes,
		}
		if decodeThumbs && cleanPath != "" && strings.HasPrefix(mime, "image/") {
			att.Thumb = decodeImageAttachmentThumb(cleanPath)
		}
		out = append(out, att)
	}
	return out
}

func mapWireItemToChatRow(it journal.WireItem, decodeThumbs bool) (*chatui.MessageRow, bool) {
	row, _, ok := mapWireItemToChatRowWithSubagent(it, decodeThumbs)
	return row, ok
}

func mapWireItemToChatRowWithSubagent(it journal.WireItem, decodeThumbs bool) (*chatui.MessageRow, *subagentInvocation, bool) {
	if it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion || it.Kind == journal.ItemKindTurn {
		return nil, nil, false
	}
	createdAt, completedAt, durMs, meta := parseWireMetaAndTiming(it)
	streaming := it.LifecycleState == "running"

	if it.Kind == journal.ItemKindToolCall || it.Role == "tool" {
		if blk, inv, ok := buildWireToolBlockWithSubagent(it); ok {
			if blk.DurationMs <= 0 && durMs > 0 {
				blk.DurationMs = durMs
			}
			row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, chatui.RoleTool, "", streaming)
			if !createdAt.IsZero() {
				row.CreatedAt = createdAt
			}
			if !completedAt.IsZero() {
				row.CompletedAt = completedAt
			}
			row.DurationMs = durMs
			row.SetTools([]chatui.ToolBlock{blk})
			if it.Kind != journal.ItemKindToolCall {
				inv = nil
			}
			return row, inv, true
		}
	}

	body := it.Text
	if body == "" && strings.TrimSpace(it.PayloadJSON) != "" {
		body = extractJSONTextField(it.PayloadJSON)
	}
	if it.Kind == journal.ItemKindToolCall && it.OutputHead != "" {
		if body != "" {
			body += "\n" + it.OutputHead
		} else {
			body = it.OutputHead
		}
	}

	role := chatRoleFromWire(it.Kind, it.Role)
	row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, role, body, streaming)
	if !createdAt.IsZero() {
		row.CreatedAt = createdAt
	}
	if !completedAt.IsZero() {
		row.CompletedAt = completedAt
	}
	row.DurationMs = durMs
	if it.LifecycleState == "failed" && (it.Kind == journal.ItemKindStatus || role == chatui.RoleSystem) {
		row.ReportsFailure = true
	}
	if it.Kind == journal.ItemKindStatus || role == chatui.RoleSystem {
		noticeKind, noticeBody, noticeDetail, noticeMeta := mapWireStatusPresentation(it, body)
		if noticeKind != "" {
			row.NoticeKind = noticeKind
			row.NoticeDetail = noticeDetail
			row.NoticeMeta = noticeMeta
			row.Text.Set(noticeBody)
		} else if noticeDetail != "" {
			row.NoticeDetail = noticeDetail
		}
	}
	if len(meta.Attachments) > 0 {
		row.Attachments = mapWireAttachments(meta.Attachments, decodeThumbs)
	}
	if meta.Reply != nil {
		copied := *meta.Reply
		row.Reply = &copied
	}
	return row, nil, true
}

func decodeWirePendingPrompt(raw string) (wirePendingPrompt, bool) {
	var wp wirePendingPrompt
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return wp, true
	}
	var wrapped struct {
		Prompt *wirePendingPrompt `json:"prompt"`
	}
	if json.Unmarshal([]byte(trimmed), &wrapped) == nil && wrapped.Prompt != nil {
		return *wrapped.Prompt, true
	}
	if json.Unmarshal([]byte(trimmed), &wp) != nil {
		return wp, false
	}
	return wp, true
}

func parseWirePromptRequest(it journal.WireItem) (*chatui.PromptRequest, string) {
	wp, _ := decodeWirePendingPrompt(it.PayloadJSON)
	status := strings.ToLower(strings.TrimSpace(firstNonEmptyString(it.LifecycleState, wp.Status)))
	promptID := firstNonEmptyString(wp.PromptID, wp.RequestID, it.ItemID)
	if promptID == "" {
		return nil, status
	}
	kind := strings.ToLower(strings.TrimSpace(wp.Kind))
	if kind == "" {
		if it.Kind == journal.ItemKindApproval {
			kind = "approval"
		} else {
			kind = "question"
		}
	}
	qs := make([]chatui.PromptQuestion, 0, len(wp.Questions))
	for _, q := range wp.Questions {
		opts := make([]chatui.PromptOption, 0, len(q.Options))
		for _, o := range q.Options {
			opts = append(opts, chatui.PromptOption{
				ID:          o.ID,
				Label:       o.Label,
				Description: o.Description,
				Recommended: o.Recommended,
			})
		}
		when := make([]chatui.PromptWhenCondition, 0, len(q.When))
		for _, w := range q.When {
			when = append(when, chatui.PromptWhenCondition{
				Key:   w.Key,
				Op:    w.Op,
				Value: w.Value,
			})
		}
		qs = append(qs, chatui.PromptQuestion{
			ID:           q.ID,
			Header:       q.Header,
			Prompt:       q.Prompt,
			Type:         q.Type,
			Required:     q.Required,
			MultiSelect:  q.MultiSelect,
			FreeText:     q.FreeText,
			Secret:       q.Secret,
			OtherFieldID: q.OtherFieldID,
			Default:      q.Default,
			Options:      opts,
			When:         when,
		})
	}
	title := firstNonEmptyString(wp.Title, wp.ToolName, it.ToolName, it.Text)
	summary := firstNonEmptyString(wp.Summary, wp.SecurityWarning)
	return &chatui.PromptRequest{
		ID:             promptID,
		Kind:           kind,
		Title:          title,
		Summary:        summary,
		CommandPreview: wp.CommandPreview,
		DiffPreview:    wp.DiffPreview,
		RiskLevel:      wp.RiskLevel,
		AllowSession:   wp.AllowSession,
		AllowProject:   wp.AllowProject,
		Questions:      qs,
	}, status
}

func parseWireContextUsage(raw string) *chatui.ContextUsage {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil
	}
	var p struct {
		InputTokens             int64   `json:"input_tokens"`
		OutputTokens            int64   `json:"output_tokens"`
		CacheReadTokens         int64   `json:"cache_read_tokens"`
		CacheWriteTokens        int64   `json:"cache_write_tokens"`
		TotalTokens             int64   `json:"total_tokens"`
		ContextWindow           int64   `json:"context_window"`
		InstructionsTokens      int64   `json:"instructions_tokens"`
		ConversationTokens      int64   `json:"conversation_tokens"`
		SessionInputTokens      int64   `json:"session_input_tokens"`
		SessionCacheReadTokens  int64   `json:"session_cache_read_tokens"`
		SessionCacheWriteTokens int64   `json:"session_cache_write_tokens"`
		SessionOutputTokens     int64   `json:"session_output_tokens"`
		CacheHitPct             float64 `json:"cache_hit_pct"`
		HasCacheHitPct          bool    `json:"has_cache_hit_pct"`
		OutputTokensPerSec      float64 `json:"output_tokens_per_sec"`
		OutputSpeedKind         string  `json:"output_speed_kind"`
		UsedTokens              int     `json:"used_tokens"`
		WindowTokens            int     `json:"window_tokens"`
		Used                    int     `json:"used"`
		Size                    int     `json:"size"`
		Percentage              float32 `json:"percentage"`
		Critical                bool    `json:"critical"`
		ContextReset            bool    `json:"context_reset"`
	}
	if json.Unmarshal([]byte(clean), &p) != nil {
		return nil
	}
	used := int(p.TotalTokens)
	if used <= 0 {
		used = int(p.InputTokens + p.OutputTokens + p.CacheReadTokens + p.CacheWriteTokens)
	}
	if used <= 0 {
		used = p.UsedTokens
	}
	if used <= 0 {
		used = p.Used
	}
	if used <= 0 && p.ContextReset && p.InstructionsTokens > 0 {
		used = int(p.InstructionsTokens)
	}
	window := int(p.ContextWindow)
	if window <= 0 {
		window = p.WindowTokens
	}
	if window <= 0 {
		window = p.Size
	}
	pct := p.Percentage
	if window > 0 && used > 0 {
		pct = float32(used) * 100 / float32(window)
	}
	if pct > 100 {
		pct = 100
	}
	inTok := int(p.SessionInputTokens)
	if inTok <= 0 {
		inTok = int(p.InputTokens)
	}
	crTok := int(p.SessionCacheReadTokens)
	if crTok <= 0 {
		crTok = int(p.CacheReadTokens)
	}
	cwTok := int(p.SessionCacheWriteTokens)
	if cwTok <= 0 {
		cwTok = int(p.CacheWriteTokens)
	}
	outTok := int(p.SessionOutputTokens)
	if outTok <= 0 {
		outTok = int(p.OutputTokens)
	}
	if used <= 0 && window <= 0 && pct <= 0 && !p.ContextReset &&
		inTok <= 0 && crTok <= 0 && cwTok <= 0 && outTok <= 0 {
		return nil
	}
	instr := min(max(int(p.InstructionsTokens), 0), used)
	conv := min(max(int(p.ConversationTokens), 0), used)
	if instr > 0 {
		conv = max(used-instr, 0)
	} else if conv == 0 {
		conv = used
	}
	hasHit := p.HasCacheHitPct && p.CacheHitPct >= 0 && p.CacheHitPct <= 100
	hitPct := p.CacheHitPct
	if !hasHit {
		if denom := p.InputTokens + p.CacheReadTokens + p.CacheWriteTokens; denom > 0 {
			hitPct = float64(p.CacheReadTokens) * 100.0 / float64(denom)
			hasHit = true
		}
	}
	critical := pct >= 85 || (p.Critical && (window <= 0 || used <= 0))
	return &chatui.ContextUsage{
		UsedTokens:         used,
		WindowTokens:       window,
		InstructionsTokens: instr,
		ConversationTokens: conv,
		InputTokens:        max(inTok, 0),
		CacheReadTokens:    max(crTok, 0),
		CacheWriteTokens:   max(cwTok, 0),
		OutputTokens:       max(outTok, 0),
		CacheHitPct:        hitPct,
		HasCacheHitPct:     hasHit,
		OutputTokensPerSec: max(p.OutputTokensPerSec, 0),
		OutputSpeedKind:    strings.TrimSpace(p.OutputSpeedKind),
		Percentage:         pct,
		Critical:           critical,
		ContextReset:       p.ContextReset,
	}
}

func normalizeWireToolName(name string) string {
	trimmed := strings.TrimSpace(name)
	if len(trimmed) > 4 && strings.EqualFold(trimmed[:4], "run ") {
		rest := strings.TrimSpace(trimmed[4:])
		switch strings.ToLower(rest) {
		case "update_steps":
			return "update_steps"
		case "manage_task":
			return "manage_task"
		case "run_workflow":
			return "run_workflow"
		case "todowrite", "todo_write":
			return "todowrite"
		case "update_plan":
			return "update_plan"
		}
	}
	return trimmed
}

func decodeWirePlanEntries(raw any, primaryKey string) []chatui.PlanStep {
	if raw == nil {
		return nil
	}
	if str, ok := raw.(string); ok {
		trimmed := strings.TrimSpace(str)
		if trimmed == "" {
			return nil
		}
		var parsed []any
		if json.Unmarshal([]byte(trimmed), &parsed) != nil {
			return nil
		}
		raw = parsed
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	steps := make([]chatui.PlanStep, 0, len(list))
	for _, item := range list {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		title := firstJSONString(em, primaryKey, "title", "content", "step", "subject")
		if title == "" {
			continue
		}
		steps = append(steps, chatui.PlanStep{
			Title:  title,
			Status: chatui.NormalizePlanStatus(firstJSONString(em, "status")),
		})
	}
	return steps
}

func marshalWirePlanSteps(steps []chatui.PlanStep) string {
	if len(steps) == 0 {
		return ""
	}
	type wireStep struct {
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	payload := make([]wireStep, len(steps))
	for i, st := range steps {
		payload[i] = wireStep{Title: st.Title, Status: chatui.NormalizePlanStatus(st.Status)}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(b)
}

func extractWireTodoToolDisplay(name string, inMap, outMap map[string]any) (string, string) {
	low := strings.ToLower(strings.TrimSpace(name))
	switch low {
	case "update_steps":
		if inMap == nil {
			return "", ""
		}
		steps := decodeWirePlanEntries(inMap["steps"], "title")
		return marshalWirePlanSteps(steps), chatui.SummarizePlanSteps(steps)
	case "todowrite", "todo_write":
		if inMap == nil {
			return "", ""
		}
		steps := decodeWirePlanEntries(inMap["todos"], "content")
		return marshalWirePlanSteps(steps), chatui.SummarizePlanSteps(steps)
	case "update_plan":
		if inMap == nil {
			return "", ""
		}
		steps := decodeWirePlanEntries(inMap["plan"], "step")
		if len(steps) == 0 {
			steps = decodeWirePlanEntries(inMap["steps"], "title")
		}
		return marshalWirePlanSteps(steps), chatui.SummarizePlanSteps(steps)
	case "taskcreate", "task_create":
		subj := ""
		if outMap != nil {
			if tm, ok := outMap["task"].(map[string]any); ok {
				subj = firstJSONString(tm, "subject", "title")
			}
		}
		if subj == "" && inMap != nil {
			subj = firstJSONString(inMap, "subject", "title")
		}
		return "", subj
	case "taskupdate", "task_update":
		if inMap == nil {
			return "", ""
		}
		id := firstJSONString(inMap, "taskId", "id")
		subj := firstJSONString(inMap, "subject", "title")
		st := firstJSONString(inMap, "status")
		label := subj
		if label == "" && id != "" {
			label = "#" + id
		}
		if label != "" && st != "" {
			return "", label + " \u00b7 " + st
		}
		return "", firstNonEmptyString(label, st)
	case "tasklist", "task_list":
		if outMap == nil {
			return "", ""
		}
		steps := decodeWirePlanEntries(outMap["tasks"], "subject")
		return marshalWirePlanSteps(steps), chatui.SummarizePlanSteps(steps)
	default:
		return "", ""
	}
}

func formatWireManageTaskSummary(name string, inMap map[string]any) string {
	low := strings.ToLower(strings.TrimSpace(name))
	if low != "manage_task" && low != "managetask" {
		return ""
	}
	if inMap == nil {
		return ""
	}
	action := strings.ToLower(firstJSONString(inMap, "action", "Action"))
	taskID := firstJSONString(inMap, "task_id", "taskId", "TaskId")
	if idx := strings.LastIndexAny(taskID, `/\`); idx >= 0 && idx+1 < len(taskID) {
		taskID = strings.TrimSpace(taskID[idx+1:])
	}
	if action != "" && taskID != "" {
		return action + " \u00b7 " + taskID
	}
	return firstNonEmptyString(taskID, action)
}

func formatWireWorkflowSummary(name string, inMap map[string]any) string {
	if !adapters.IsWorkflowToolName(name) || inMap == nil {
		return ""
	}
	if desc := firstJSONString(inMap, "Description", "description", "toolSummary", "tool_summary", "ToolSummary"); desc != "" {
		return collapseInlineText(desc)
	}
	script := firstJSONString(inMap, "ScriptPath", "script_path", "scriptPath")
	if idx := strings.LastIndexAny(script, `/\`); idx >= 0 && idx+1 < len(script) {
		script = strings.TrimSpace(script[idx+1:])
	}
	return script
}

func collapseInlineText(raw string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
}

type wireAskQuestionEntry struct {
	question string
	options  []string
}

func decodeWireAskQuestionEntries(inMap map[string]any) []wireAskQuestionEntry {
	if inMap == nil {
		return nil
	}
	var rawList []any
	switch v := inMap["questions"].(type) {
	case []any:
		rawList = v
	case string:
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			_ = json.Unmarshal([]byte(trimmed), &rawList)
		}
	}
	out := make([]wireAskQuestionEntry, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		qText := firstJSONString(m, "question", "prompt", "text", "title", "header")
		if qText == "" {
			continue
		}
		var opts []string
		if rawOpts, ok := m["options"].([]any); ok {
			for _, rawOpt := range rawOpts {
				switch ov := rawOpt.(type) {
				case string:
					if lbl := collapseInlineText(ov); lbl != "" {
						opts = append(opts, lbl)
					}
				case map[string]any:
					if lbl := collapseInlineText(firstJSONString(ov, "label", "title", "value", "id")); lbl != "" {
						opts = append(opts, lbl)
					}
				}
			}
		}
		out = append(out, wireAskQuestionEntry{question: qText, options: opts})
	}
	if len(out) == 0 {
		if single := firstJSONString(inMap, "question", "prompt", "message", "text"); single != "" {
			out = append(out, wireAskQuestionEntry{question: single})
		}
	}
	return out
}

func formatWireAskQuestionLines(entries []wireAskQuestionEntry) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	for i, e := range entries {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "Q%d: %s", i+1, strings.TrimSpace(e.question))
		for _, opt := range e.options {
			b.WriteString("\n  - ")
			b.WriteString(opt)
		}
	}
	return b.String()
}

func extractWireAskQuestionDisplay(name string, inMap map[string]any, existingOutput string) (int, string, string, bool) {
	if !chatui.IsAskQuestionToolName(name) {
		return 0, "", "", false
	}
	entries := decodeWireAskQuestionEntries(inMap)
	if len(entries) == 0 {
		return 0, "", strings.TrimSpace(existingOutput), true
	}
	firstSummary := collapseInlineText(entries[0].question)
	formatted := formatWireAskQuestionLines(entries)
	curOut := strings.TrimSpace(existingOutput)
	if curOut == "" {
		return len(entries), firstSummary, formatted, true
	}
	if formatted != "" && !strings.Contains(curOut, strings.TrimSpace(entries[0].question)) {
		return len(entries), firstSummary, formatted + "\n\n" + curOut, true
	}
	return len(entries), firstSummary, curOut, true
}

func formatWireFormResponseValue(v any) string {
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv)
	case []any:
		parts := make([]string, 0, len(tv))
		for _, item := range tv {
			if s := formatWireFormResponseValue(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "; ")
	case bool:
		if tv {
			return "true"
		}
		return "false"
	case float64:
		if tv == float64(int64(tv)) {
			return strconv.FormatInt(int64(tv), 10)
		}
		return strconv.FormatFloat(tv, 'f', -1, 64)
	default:
		return ""
	}
}

func collectWireQuestionAnswer(q wirePromptQuestion, res *wirePromptResolution) string {
	if res == nil {
		return ""
	}
	optLabels := make(map[string]string, len(q.Options))
	for _, o := range q.Options {
		if id := strings.TrimSpace(o.ID); id != "" {
			optLabels[id] = firstNonEmptyString(collapseInlineText(o.Label), id)
		}
	}
	var parts []string
	seen := make(map[string]struct{})
	addPart := func(raw string) {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			return
		}
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		parts = append(parts, clean)
	}
	for _, rawVal := range res.Answers[q.ID] {
		val := strings.TrimSpace(rawVal)
		if lbl, ok := optLabels[val]; ok && lbl != "" {
			addPart(lbl)
		} else {
			addPart(val)
		}
	}
	addPart(res.CustomAnswers[q.ID])
	if q.OtherFieldID != "" {
		addPart(res.CustomAnswers[q.OtherFieldID])
	}
	if len(parts) == 0 && len(res.FormResponse) > 0 {
		addPart(formatWireFormResponseValue(res.FormResponse[q.ID]))
		if q.OtherFieldID != "" {
			addPart(formatWireFormResponseValue(res.FormResponse[q.OtherFieldID]))
		}
	}
	return strings.Join(parts, "; ")
}

func extractWireQuestionPromptQA(it journal.WireItem) (string, chatui.QuestionPromptQA, bool) {
	if it.Kind != journal.ItemKindQuestion {
		return "", chatui.QuestionPromptQA{}, false
	}
	wp, ok := decodeWirePendingPrompt(it.PayloadJSON)
	if !ok {
		return "", chatui.QuestionPromptQA{}, false
	}
	toolUseID := strings.TrimSpace(wp.ToolUseID)
	if toolUseID == "" {
		return "", chatui.QuestionPromptQA{}, false
	}
	status := strings.ToLower(strings.TrimSpace(firstNonEmptyString(it.LifecycleState, wp.Status)))
	resolved := status == "answered" || status == "rejected" || status == "cancelled" || wp.Resolution != nil
	if len(wp.Questions) == 0 && wp.Resolution == nil {
		return "", chatui.QuestionPromptQA{}, false
	}
	var firstQ string
	var b strings.Builder
	answeredAny := false
	for i, q := range wp.Questions {
		qText := firstNonEmptyString(strings.TrimSpace(q.Prompt), strings.TrimSpace(q.Header))
		if qText == "" {
			continue
		}
		if firstQ == "" {
			firstQ = collapseInlineText(qText)
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "Q%d: %s", i+1, qText)
		if ans := collectWireQuestionAnswer(q, wp.Resolution); ans != "" {
			answeredAny = true
			fmt.Fprintf(&b, "\nA%d: %s", i+1, ans)
		} else if !resolved {
			for _, o := range q.Options {
				if lbl := collapseInlineText(o.Label); lbl != "" {
					b.WriteString("\n  - ")
					b.WriteString(lbl)
				}
			}
		}
	}
	if wp.Resolution != nil {
		if fb := strings.TrimSpace(wp.Resolution.Feedback); fb != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(fb)
			answeredAny = true
		} else if !answeredAny {
			dec := strings.ToLower(strings.TrimSpace(wp.Resolution.Decision))
			if dec != "" && dec != "approve" {
				if b.Len() > 0 {
					b.WriteString("\n\n")
				}
				b.WriteString(dec)
				answeredAny = true
			}
		}
	}
	return toolUseID, chatui.QuestionPromptQA{
		Count:    len(wp.Questions),
		Summary:  firstQ,
		Output:   b.String(),
		Resolved: resolved && (answeredAny || status != "pending"),
	}, true
}

func applyQuestionQAToToolBlock(blk *chatui.ToolBlock, qa chatui.QuestionPromptQA) bool {
	if blk == nil || !chatui.IsAskQuestionToolName(blk.Name) {
		return false
	}
	changed := false
	if qa.Count > 0 && (blk.QuestionCount == 0 || qa.Resolved) && blk.QuestionCount != qa.Count {
		blk.QuestionCount = qa.Count
		changed = true
	}
	if qa.Summary != "" &&
		(blk.Summary == "" || strings.EqualFold(strings.TrimSpace(blk.Summary), strings.TrimSpace(blk.Name))) &&
		blk.Summary != qa.Summary {
		blk.Summary = qa.Summary
		changed = true
	}
	if qa.Output != "" && (qa.Resolved || (!blk.QuestionResolved && blk.Output == "")) {
		if blk.Output != qa.Output || blk.QuestionResolved != qa.Resolved {
			blk.Output = qa.Output
			blk.OutputTruncated = false
			blk.QuestionResolved = qa.Resolved
			changed = true
		}
	}
	return changed
}

func applyQuestionQAToSessionRow(sess *chatui.SessionState, toolUseID string, qa chatui.QuestionPromptQA) {
	if sess == nil || strings.TrimSpace(toolUseID) == "" {
		return
	}
	sess.RememberQuestionQA(toolUseID, qa)
	row := sess.Row(toolUseID)
	if row == nil {
		return
	}
	tools := row.Tools.Peek()
	if len(tools) == 0 {
		return
	}
	next := slices.Clone(tools)
	changed := false
	for i := range next {
		if next[i].ID == toolUseID && applyQuestionQAToToolBlock(&next[i], qa) {
			changed = true
		}
	}
	if changed {
		row.SetTools(next)
	}
}

func applyHistoryQuestionQAsToSession(sess *chatui.SessionState, batch mappedHistoryBatch) {
	if sess == nil || len(batch.questionQAs) == 0 {
		return
	}
	for toolUseID, qa := range batch.questionQAs {
		applyQuestionQAToSessionRow(sess, toolUseID, qa)
	}
}

func parseWirePlanSteps(raw string) ([]chatui.PlanStep, bool) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil, false
	}
	var steps []struct {
		Title   string `json:"title"`
		Content string `json:"content"`
		Status  string `json:"status"`
	}
	if json.Unmarshal([]byte(clean), &steps) != nil {
		return nil, false
	}
	out := make([]chatui.PlanStep, 0, len(steps))
	for _, st := range steps {
		title := firstNonEmptyString(st.Title, st.Content)
		if title == "" {
			continue
		}
		out = append(out, chatui.PlanStep{
			Title:  title,
			Status: chatui.NormalizePlanStatus(st.Status),
		})
	}
	return out, true
}

func mergeExistingToolBlocks(existing, incoming []chatui.ToolBlock) []chatui.ToolBlock {
	if len(existing) == 0 || len(incoming) == 0 {
		return incoming
	}
	byID := make(map[string]chatui.ToolBlock, len(existing))
	for _, blk := range existing {
		if blk.ID != "" {
			byID[blk.ID] = blk
		}
	}
	merged := slices.Clone(incoming)
	for i := range merged {
		inc := &merged[i]
		prev, ok := byID[inc.ID]
		if !ok && len(existing) == 1 && len(merged) == 1 {
			prev = existing[0]
			ok = true
		}
		if !ok {
			continue
		}
		rawIncName := inc.Name
		if prev.Kind == "mcp" {
			inc.Kind = "mcp"
			if prev.Name != "" && !chatui.IsMCPToolName(prev.Name) &&
				(inc.Name == "" || strings.EqualFold(inc.Name, "tool") || chatui.IsMCPToolName(inc.Name)) {
				inc.Name = prev.Name
			}
		}
		if (inc.Name == "" || strings.EqualFold(inc.Name, "tool") ||
			(isSpecializedSubagentActionTool(prev.Name) && isRawSubagentManagerTool(inc.Name))) && prev.Name != "" {
			inc.Name = prev.Name
		}
		if inc.Command == "" && prev.Command != "" {
			inc.Command = prev.Command
		}
		if inc.ArgsJSON == "" && prev.ArgsJSON != "" {
			inc.ArgsJSON = prev.ArgsJSON
		}
		if inc.ThenRunCommand == "" && prev.ThenRunCommand != "" {
			inc.ThenRunCommand = prev.ThenRunCommand
		}
		if inc.ThenRunStatus == "" && prev.ThenRunStatus != "" {
			inc.ThenRunStatus = prev.ThenRunStatus
		}
		if !inc.IsSubagent && prev.IsSubagent {
			inc.IsSubagent = true
			inc.Kind = "subagent"
		}
		if prev.IsSubagent && inc.IsSubagent && prev.Name != "" &&
			!strings.EqualFold(prev.Name, "subagent") &&
			(strings.EqualFold(inc.Name, "subagent") || (inc.SubagentID != "" && strings.EqualFold(inc.Name, inc.SubagentID))) {
			inc.Name = prev.Name
		}
		if inc.SubagentID == "" && prev.SubagentID != "" {
			inc.SubagentID = prev.SubagentID
		}
		if inc.Path == "" && prev.Path != "" {
			inc.Path = prev.Path
		}
		if inc.Line == 0 && prev.Line > 0 {
			inc.Line = prev.Line
		}
		if inc.EndLine == 0 && prev.EndLine > 0 && inc.Line == prev.Line {
			inc.EndLine = prev.EndLine
		}
		if inc.DiffPatch == "" && prev.DiffPatch != "" {
			inc.DiffPatch = prev.DiffPatch
		}
		if inc.Output == "" && prev.Output != "" {
			inc.Output = prev.Output
			inc.OutputTruncated = prev.OutputTruncated
		} else if prev.QuestionResolved && !inc.QuestionResolved && prev.Output != "" {
			inc.Output = prev.Output
			inc.OutputTruncated = prev.OutputTruncated
			inc.QuestionResolved = true
		} else if prev.Output != "" && !prev.OutputTruncated && inc.OutputTruncated && len(prev.Output) > len(inc.Output) {
			inc.Output = prev.Output
			inc.OutputTruncated = false
		}
		if inc.QuestionCount == 0 && prev.QuestionCount > 0 {
			inc.QuestionCount = prev.QuestionCount
		}
		if prev.QuestionResolved && !inc.QuestionResolved {
			inc.QuestionResolved = true
		}
		if inc.TodoStepsJSON == "" && prev.TodoStepsJSON != "" {
			inc.TodoStepsJSON = prev.TodoStepsJSON
		}
		if inc.Additions == 0 && inc.Deletions == 0 {
			inc.Additions = prev.Additions
			inc.Deletions = prev.Deletions
		}
		if inc.DurationMs <= 0 && prev.DurationMs > 0 &&
			(inc.Status != chatui.ToolStatusRunning || prev.Status == chatui.ToolStatusRunning) {
			inc.DurationMs = prev.DurationMs
		}
		if (isFallbackToolSummary(inc.Summary, inc.Name, inc.Command, inc.Path) ||
			isFallbackToolSummary(inc.Summary, rawIncName, inc.Command, inc.Path)) &&
			!isFallbackToolSummary(prev.Summary, prev.Name, prev.Command, prev.Path) {
			inc.Summary = prev.Summary
		} else if inc.Summary == "" && prev.Summary != "" {
			inc.Summary = prev.Summary
		}
	}
	return merged
}

func updateExistingChatRowFromWire(
	sess *chatui.SessionState,
	existing *chatui.MessageRow,
	it journal.WireItem,
	preTool *preparedToolItem,
) {
	createdAt, completedAt, durMs, meta := parseWireMetaAndTiming(it)
	streaming := it.LifecycleState == "running"

	if it.Kind == journal.ItemKindToolCall || it.Role == "tool" {
		var (
			blk chatui.ToolBlock
			inv *subagentInvocation
			ok  bool
		)
		if preTool != nil && preTool.ok {
			blk, inv, ok = preTool.blk, preTool.inv, true
		} else {
			blk, inv, ok = buildWireToolBlockWithSubagent(it)
		}
		if ok {
			if it.Kind == journal.ItemKindToolCall && inv != nil {
				syncSubagentFromInvocation(sess, *inv)
			}
			if streaming {
				existing.CompletedAt = time.Time{}
				existing.DurationMs = 0
				sess.MarkPatchFenceLive(existing.ID)
			} else {
				if blk.DurationMs <= 0 && durMs > 0 {
					blk.DurationMs = durMs
				}
				if durMs > 0 {
					existing.DurationMs = durMs
				}
				if !completedAt.IsZero() {
					existing.CompletedAt = completedAt
				}
			}
			if !createdAt.IsZero() {
				existing.CreatedAt = createdAt
			}
			if qa, ok := sess.LookupQuestionQA(blk.ID); ok {
				applyQuestionQAToToolBlock(&blk, qa)
			}
			incTools := []chatui.ToolBlock{blk}
			if prevTools := existing.Tools.Peek(); len(prevTools) > 0 {
				incTools = mergeExistingToolBlocks(prevTools, incTools)
			}
			existing.SetTools(incTools)
			existing.Done.Set(!streaming)
			existing.Streaming.Set(streaming)
			reconcileSubagentKillRow(sess, existing)
			reconcileSubagentLifecycleRow(sess, existing)
			if !streaming {
				existing.MarkDone()
			}
			return
		}
	}

	body := it.Text
	if body == "" && strings.TrimSpace(it.PayloadJSON) != "" {
		body = extractJSONTextField(it.PayloadJSON)
	}
	if it.Kind == journal.ItemKindToolCall && it.OutputHead != "" {
		if body != "" {
			body += "\n" + it.OutputHead
		} else {
			body = it.OutputHead
		}
	}

	role := chatRoleFromWire(it.Kind, it.Role)
	if it.Kind == journal.ItemKindStatus || role == chatui.RoleSystem {
		noticeKind, noticeBody, noticeDetail, noticeMeta := mapWireStatusPresentation(it, body)
		if noticeKind == "notice" {
			if msg := strings.TrimSpace(firstNonEmptyString(noticeBody, noticeDetail)); msg != "" {
				sess.PushTrayNotice("", msg)
			}
			return
		}
		if noticeKind != "" {
			existing.NoticeKind = noticeKind
			existing.NoticeDetail = noticeDetail
			existing.NoticeMeta = noticeMeta
			body = noticeBody
		} else if noticeDetail != "" {
			existing.NoticeDetail = noticeDetail
		}
	}
	if it.LifecycleState == "failed" && (it.Kind == journal.ItemKindStatus || role == chatui.RoleSystem) {
		existing.ReportsFailure = true
	}
	if streaming {
		existing.CompletedAt = time.Time{}
		existing.DurationMs = 0
	} else {
		if durMs > 0 {
			existing.DurationMs = durMs
		}
		if !completedAt.IsZero() {
			existing.CompletedAt = completedAt
		}
	}
	if !createdAt.IsZero() {
		existing.CreatedAt = createdAt
	}
	if len(meta.Attachments) > 0 {
		mapped := mapWireAttachments(meta.Attachments, false)
		for i := range mapped {
			if mapped[i].Thumb != nil {
				continue
			}
			for _, prev := range existing.Attachments {
				if prev.Thumb != nil &&
					((mapped[i].ID != "" && prev.ID == mapped[i].ID) ||
						(mapped[i].Path != "" && prev.Path == mapped[i].Path) ||
						(mapped[i].Name != "" && prev.Name == mapped[i].Name)) {
					mapped[i].Thumb = prev.Thumb
					break
				}
			}
		}
		existing.SetAttachments(mapped)
	}
	if meta.Reply != nil {
		copied := *meta.Reply
		existing.Reply = &copied
	}
	if streaming {
		sess.MarkPatchFenceLive(existing.ID)
	}
	existing.SetText(body)
	existing.Done.Set(!streaming)
	existing.Streaming.Set(streaming)
	reconcileSubagentKillRow(sess, existing)
	reconcileSubagentLifecycleRow(sess, existing)
	if !streaming {
		existing.MarkDone()
	}
}

func applyWireItemToChatSession(sess *chatui.SessionState, it journal.WireItem) {
	applyWireItemToChatSessionWithTool(sess, it, nil)
}

func applyWireItemToChatSessionWithTool(
	sess *chatui.SessionState,
	it journal.WireItem,
	preTool *preparedToolItem,
) {
	if sess == nil {
		return
	}
	if strings.TrimSpace(it.ProducerAgentID) != "" {
		applySubagentWireItem(sess, it)
		return
	}
	if it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion {
		req, status := parseWirePromptRequest(it)
		switch status {
		case "pending":
			if req != nil {
				sess.ActivePrompt.Set(req)
			}
		case "answered", "rejected", "cancelled":
			cur := sess.ActivePrompt.Peek()
			if cur != nil && (cur.ID == it.ItemID || (req != nil && cur.ID == req.ID)) {
				sess.ActivePrompt.Set(nil)
			}
		}
		if toolUseID, qa, ok := extractWireQuestionPromptQA(it); ok {
			applyQuestionQAToSessionRow(sess, toolUseID, qa)
		}
		return
	}
	if it.Kind == journal.ItemKindTurn {
		turnID, durMs, added, removed, files, settled := parseWireTurnSettlement(it)
		if settled && turnID != "" {
			sess.SettledTurns.Add(turnID)
			rows := sess.Rows.Peek()
			sum := buildTurnSummaryFromRows(rows, turnID, durMs, added, removed, files)
			if anchor := findTurnAnchorRow(rows, turnID); anchor != nil {
				anchor.TurnSummary = sum
				sess.AppendRow(anchor)
			}
		}
		return
	}
	if it.ItemID != "" {
		if existing := sess.Row(it.ItemID); existing != nil {
			updateExistingChatRowFromWire(sess, existing, it, preTool)
			return
		}
	}
	row, inv, ok := mapWireItemToChatRowWithSubagent(it, false)
	if inv != nil {
		syncSubagentFromInvocation(sess, *inv)
	}
	if !ok || row == nil {
		return
	}
	if tools := row.Tools.Peek(); len(tools) > 0 {
		nextTools := slices.Clone(tools)
		changed := false
		for i := range nextTools {
			if qa, found := sess.LookupQuestionQA(nextTools[i].ID); found && applyQuestionQAToToolBlock(&nextTools[i], qa) {
				changed = true
			}
		}
		if changed {
			row.SetTools(nextTools)
		}
	}
	if row.NoticeKind == "notice" {
		if msg := strings.TrimSpace(firstNonEmptyString(row.Text.Peek(), row.NoticeDetail)); msg != "" {
			sess.PushTrayNotice("", msg)
		}
		return
	}
	if row.Role == chatui.RoleUser || row.NoticeKind == "cleared" {
		sess.DismissWorkerDock()
	}
	applied := sess.AppendRow(row)
	if applied != nil {
		reconcileSubagentKillRow(sess, applied)
		reconcileSubagentLifecycleRow(sess, applied)
		if !row.Streaming.Peek() {
			applied.MarkDone()
		}
	}
}

type pendingTurnSummary struct {
	turnID  string
	durMs   int64
	added   int
	removed int
	files   []string
}

type historySubagentItem struct {
	wire        journal.WireItem
	promptEpoch int
}

type mappedHistoryBatch struct {
	rows              []*chatui.MessageRow
	settledTurns      []string
	settledMeta       []pendingTurnSummary
	pendingPrompt     *chatui.PromptRequest
	questionQAs       map[string]chatui.QuestionPromptQA
	userPrompts       []string
	trayNotices       []string
	subagentInvokes   []subagentInvocation
	subagentItems     []historySubagentItem
	latestPromptEpoch int
}

func mapHistoryPageToBatch(page chatHistoryPage, decodeThumbs bool) mappedHistoryBatch {
	items := page.Items
	if page.LatestTurn != nil && strings.TrimSpace(page.LatestTurn.ItemID) != "" {
		found := false
		for _, it := range items {
			if it.ItemID == page.LatestTurn.ItemID {
				found = true
				break
			}
		}
		if !found {
			items = append(slices.Clone(items), *page.LatestTurn)
		}
	}
	return mapHistoryItemsToBatch(items, decodeThumbs)
}

func mapHistoryItemsToBatch(items []chatHistoryItem, decodeThumbs bool) mappedHistoryBatch {
	var batch mappedHistoryBatch
	rowIdxByID := make(map[string]int, len(items))
	promptEpoch := 0

	for _, hi := range items {
		wire := wireItemFromHistoryItem(hi)
		if strings.TrimSpace(wire.ProducerAgentID) != "" {
			batch.subagentItems = append(batch.subagentItems, historySubagentItem{
				wire:        wire,
				promptEpoch: promptEpoch,
			})
			continue
		}
		if wire.Kind == journal.ItemKindApproval || wire.Kind == journal.ItemKindQuestion {
			req, status := parseWirePromptRequest(wire)
			switch status {
			case "pending":
				if req != nil {
					batch.pendingPrompt = req
				}
			case "answered", "rejected", "cancelled":
				if batch.pendingPrompt != nil && (batch.pendingPrompt.ID == wire.ItemID || (req != nil && batch.pendingPrompt.ID == req.ID)) {
					batch.pendingPrompt = nil
				}
			}
			if toolUseID, qa, ok := extractWireQuestionPromptQA(wire); ok {
				if batch.questionQAs == nil {
					batch.questionQAs = make(map[string]chatui.QuestionPromptQA)
				}
				prev, exists := batch.questionQAs[toolUseID]
				if !exists || !prev.Resolved || qa.Resolved {
					batch.questionQAs[toolUseID] = qa
				}
			}
			continue
		}
		if wire.Kind == journal.ItemKindTurn {
			if tid, durMs, added, removed, files, ok := parseWireTurnSettlement(wire); ok {
				batch.settledMeta = append(batch.settledMeta, pendingTurnSummary{
					turnID: tid, durMs: durMs, added: added, removed: removed, files: files,
				})
				batch.settledTurns = append(batch.settledTurns, tid)
			}
			continue
		}
		row, inv, ok := mapWireItemToChatRowWithSubagent(wire, decodeThumbs)
		if inv != nil {
			inv.promptEpoch = promptEpoch
			inv.turnID = strings.TrimSpace(wire.TurnItemID)
			batch.subagentInvokes = append(batch.subagentInvokes, *inv)
		}
		if !ok || row == nil {
			continue
		}
		if row.NoticeKind == "notice" {
			if msg := strings.TrimSpace(firstNonEmptyString(row.Text.Peek(), row.NoticeDetail)); msg != "" {
				batch.trayNotices = append(batch.trayNotices, msg)
			}
			continue
		}
		if row.Role == chatui.RoleUser {
			if txt := strings.TrimSpace(row.Text.Peek()); txt != "" {
				batch.userPrompts = append(batch.userPrompts, txt)
			}
		}
		if idx, exists := rowIdxByID[row.ID]; exists {
			batch.rows[idx] = row
		} else {
			if row.Role == chatui.RoleUser || row.NoticeKind == "cleared" {
				promptEpoch++
			}
			rowIdxByID[row.ID] = len(batch.rows)
			batch.rows = append(batch.rows, row)
		}
	}
	batch.latestPromptEpoch = promptEpoch

	if len(batch.questionQAs) > 0 {
		for _, row := range batch.rows {
			if row == nil {
				continue
			}
			tools := row.Tools.Peek()
			if len(tools) == 0 {
				continue
			}
			next := slices.Clone(tools)
			changed := false
			for i := range next {
				if qa, ok := batch.questionQAs[next[i].ID]; ok && applyQuestionQAToToolBlock(&next[i], qa) {
					changed = true
				}
			}
			if changed {
				row.SetTools(next)
			}
		}
	}

	for _, st := range batch.settledMeta {
		sum := buildTurnSummaryFromRows(batch.rows, st.turnID, st.durMs, st.added, st.removed, st.files)
		if anchor := findTurnAnchorRow(batch.rows, st.turnID); anchor != nil {
			anchor.TurnSummary = sum
		}
	}
	return batch
}

func turnSummaryStructEqual(a, b *chatui.TurnSummary) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.TurnID == b.TurnID &&
		a.Duration == b.Duration &&
		a.Settled == b.Settled &&
		a.TotalAdditions == b.TotalAdditions &&
		a.TotalDeletions == b.TotalDeletions &&
		slices.Equal(a.Files, b.Files)
}

func reconcileHistoryTurnSummaries(
	sess *chatui.SessionState,
	settled []pendingTurnSummary,
	touchedRows ...*chatui.MessageRow,
) {
	if sess == nil || (len(settled) == 0 && len(touchedRows) == 0) {
		return
	}
	allRows := sess.Rows.Peek()
	if len(allRows) == 0 {
		return
	}
	affected := make(map[string]struct{}, len(settled)+4)
	metaByTurn := make(map[string]pendingTurnSummary, len(settled))
	for _, st := range settled {
		if st.turnID != "" {
			metaByTurn[st.turnID] = st
			affected[st.turnID] = struct{}{}
		}
	}
	for _, r := range touchedRows {
		if r != nil && r.TurnID != "" {
			affected[r.TurnID] = struct{}{}
		}
	}
	if len(affected) == 0 {
		return
	}
	for _, r := range allRows {
		if r == nil || r.TurnSummary == nil || r.TurnID == "" {
			continue
		}
		if _, ok := affected[r.TurnID]; !ok {
			continue
		}
		if _, exists := metaByTurn[r.TurnID]; !exists {
			metaByTurn[r.TurnID] = pendingTurnSummary{
				turnID:  r.TurnID,
				durMs:   r.TurnSummary.Duration.Milliseconds(),
				added:   r.TurnSummary.TotalAdditions,
				removed: r.TurnSummary.TotalDeletions,
			}
		}
	}
	for tid, st := range metaByTurn {
		anchor := findTurnAnchorRow(allRows, tid)
		if anchor == nil {
			continue
		}
		for _, r := range allRows {
			if r != nil && r != anchor && r.TurnID == tid && r.TurnSummary != nil {
				r.TurnSummary = nil
				sess.AppendRow(r)
			}
		}
		nextSum := buildTurnSummaryFromRows(allRows, tid, st.durMs, st.added, st.removed, st.files)
		if turnSummaryStructEqual(anchor.TurnSummary, nextSum) {
			continue
		}
		anchor.TurnSummary = nextSum
		sess.AppendRow(anchor)
	}
}

func settleChatSessionStreamingRows(sess *chatui.SessionState, interrupted bool) {
	if sess == nil {
		return
	}
	finalToolStatus := chatui.ToolStatusDone
	if interrupted {
		finalToolStatus = chatui.ToolStatusInterrupted
	}
	for _, row := range sess.Rows.Peek() {
		if row == nil {
			continue
		}
		if row.Streaming.Peek() {
			row.MarkDone()
		}
		tools := row.Tools.Peek()
		changed := false
		for i := range tools {
			if tools[i].Status == chatui.ToolStatusRunning || tools[i].ActiveThinking {
				if !changed {
					tools = append([]chatui.ToolBlock(nil), tools...)
					changed = true
				}
				if tools[i].Status == chatui.ToolStatusRunning {
					tools[i].Status = finalToolStatus
				}
				tools[i].ActiveThinking = false
			}
		}
		if changed {
			row.SetTools(tools)
		}
	}
	sess.Busy.Set(false)
	sess.ActivityLine.Set("")
}

func (h *ADEHost) settleAllChatSessionsOnDisconnect() {
	h.ForEachChatSession(func(sess *chatui.SessionState) {
		if h.IsSessionDraining(sess.SessionID) {
			return
		}
		h.applyChatSessionUpdate(sess, func() {
			sess.SetCompacting(false)
			settleChatSessionStreamingRows(sess, true)
		})
	})
}

func (h *ADEHost) resubscribeOpenChatSessionsAsync(client *ipc.Client) {
	if client == nil || client.Closed() {
		return
	}
	ids := h.ChatSessionIDs()
	if len(ids) == 0 {
		return
	}
	h.resubscribeSessionListAsync(client, ids)
}

func (h *ADEHost) resubscribeSessionListAsync(client *ipc.Client, ids []string) {
	if client == nil || client.Closed() || len(ids) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, id := range ids {
			if client.Closed() || ctx.Err() != nil {
				return
			}
			if h.IsSessionDraining(id) {
				continue
			}
			sess := h.ChatSession(id)
			startGen := h.chatLiveEventGen(sess)
			h.mu.Lock()
			delete(h.chatDecoders, id)
			h.mu.Unlock()
			subRes, err := callChatSubscribeRPC(ctx, client, id, true, true)
			if err == nil && subRes.LiveSnapshot != nil && sess != nil && h.chatLiveEventGen(sess) == startGen {
				h.applyWireEventToChatSession(sess, *subRes.LiveSnapshot)
			}
		}
	}()
}

func (h *ADEHost) resyncChatSessionFromHistory(sessID string, sess *chatui.SessionState, client *ipc.Client) {
	h.resyncChatSessionFromHistoryAtGen(sessID, sess, client, h.chatLiveEventGen(sess))
}

func (h *ADEHost) resyncChatSessionFromHistoryAtGen(
	sessID string,
	sess *chatui.SessionState,
	client *ipc.Client,
	startLiveGen uint64,
) {
	defer func() {
		h.mu.Lock()
		delete(h.chatResyncInFlight, sessID)
		h.mu.Unlock()
	}()
	if sess == nil || client == nil || client.Closed() || pendingChatUI.isClosed(sess) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const maxCalibrationAttempts = 2
	var (
		subRes       chatSubscribeResponse
		page         chatHistoryPage
		hasPage      bool
		attemptGen   = startLiveGen
		afterSubGen  uint64
		liveAdvanced bool
	)

	for attempt := 0; attempt < maxCalibrationAttempts; attempt++ {
		if pendingChatUI.isClosed(sess) || h.ChatSession(sessID) != sess || client.Closed() {
			return
		}
		if attempt > 0 {
			attemptGen = h.chatLiveEventGen(sess)
		}
		h.mu.Lock()
		delete(h.chatDecoders, sessID)
		h.mu.Unlock()

		subRes, _ = callChatSubscribeRPC(ctx, client, sessID, true, true)
		afterSubGen = h.chatLiveEventGen(sess)

		page = chatHistoryPage{}
		hasPage = client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
			"session_id": sessID,
			"limit":      defaultChatHistoryPageLimit,
		}, &page) == nil

		curGen := h.chatLiveEventGen(sess)
		liveAdvanced = curGen > attemptGen
		if curGen > afterSubGen && attempt+1 < maxCalibrationAttempts {
			continue
		}
		break
	}

	if pendingChatUI.isClosed(sess) || h.ChatSession(sessID) != sess {
		return
	}
	hasHistory := hasPage && (len(page.Items) > 0 || page.LatestTurn != nil)
	if !hasHistory && subRes.LiveSnapshot == nil {
		return
	}

	var batch mappedHistoryBatch
	if hasHistory {
		batch = mapHistoryPageToBatch(page, true)
	}
	update := func() {
		if pendingChatUI.isClosed(sess) || h.ChatSession(sessID) != sess {
			return
		}
		liveMoved := liveAdvanced || h.chatLiveEventGen(sess) > startLiveGen
		if hasHistory {
			for _, tid := range batch.settledTurns {
				sess.SettledTurns.Add(tid)
			}
			for _, row := range batch.rows {
				if existing := sess.Row(row.ID); existing != nil {
					if liveMoved {
						continue
					}
					if row.DurationMs > 0 {
						existing.DurationMs = row.DurationMs
					}
					if !row.CreatedAt.IsZero() {
						existing.CreatedAt = row.CreatedAt
					}
					if !row.CompletedAt.IsZero() {
						existing.CompletedAt = row.CompletedAt
					}
					if incTools := row.Tools.Peek(); len(incTools) > 0 {
						if prevTools := existing.Tools.Peek(); len(prevTools) > 0 {
							row.SetTools(mergeExistingToolBlocks(prevTools, incTools))
						}
					}
				}
				applied := sess.AppendRow(row)
				if applied != nil && !row.Streaming.Peek() {
					applied.MarkDone()
				}
			}
			reconcileHistoryTurnSummaries(sess, batch.settledMeta, batch.rows...)
			if len(page.Outline) > 0 {
				sess.SetHistoryOutline(buildWireOutlineEntries(page.Outline))
			}
			applyHistorySubagentsToSession(sess, batch, false)
			applyHistoryQuestionQAsToSession(sess, batch)
			for _, note := range batch.trayNotices {
				sess.PushTrayNotice("", note)
			}
			if batch.pendingPrompt != nil && !liveMoved {
				sess.ActivePrompt.Set(batch.pendingPrompt)
			}
		}
		if subRes.LiveSnapshot != nil && h.chatLiveEventGen(sess) == attemptGen {
			p := h.prepareWireEvent(*subRes.LiveSnapshot)
			h.recordChatLiveWireFields(sess, p)
			h.bumpChatLiveEventGen(sess)
			applyPreparedWireEventUI(sess, p)
			if strings.TrimSpace(subRes.LiveSnapshot.CommandsJSON) != "" {
				h.notifyChatCommandsUI(sess, subRes.LiveSnapshot.CommandsJSON)
			}
		}
	}
	h.applyChatSessionUpdate(sess, update)
}

func chatRoleFromWire(kind journal.ItemKind, role string) chatui.Role {
	switch {
	case kind == journal.ItemKindStatus || role == "system":
		return chatui.RoleSystem
	case kind == journal.ItemKindToolCall || role == "tool":
		return chatui.RoleTool
	case role == "reasoning":
		return chatui.RoleReasoning
	case role == "user":
		return chatui.RoleUser
	default:
		return chatui.RoleAssistant
	}
}

func (h *ADEHost) applyChatSessionUpdate(sess *chatui.SessionState, update func()) {
	if sess == nil || update == nil {
		return
	}
	if sess.Post(update) {
		return
	}
	if postUI := h.cfg.ApprovalsPostUI; postUI != nil {
		if postUI(update) {
			return
		}
		pendingChatUI.enqueue(sess, update)
		flush := func() {
			for _, fn := range pendingChatUI.drain(sess) {
				fn()
			}
		}
		if sess.Post(flush) || postUI(flush) {
			return
		}
		return
	}
	h.chatApplyMu.Lock()
	defer h.chatApplyMu.Unlock()
	if sess.Post(update) {
		return
	}
	update()
}

func (h *ADEHost) wireActivityLabel(ev journal.WireEvent) string {
	return h.wireActivityLabelWithTools(ev, nil)
}

func parseWireTurnPauseReason(it journal.WireItem) (string, bool) {
	if it.Kind != journal.ItemKindTurn {
		return "", false
	}
	var tp wireTurnPayload
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &tp)
	}
	outcome := strings.ToLower(strings.TrimSpace(firstNonEmptyString(tp.Outcome, it.LifecycleState)))
	switch outcome {
	case "failed", "error":
		return "failed", false
	case "interrupted", "cancelled", "canceled":
		return "stopped", false
	case "usage_limit", "usage-limit":
		return "usage_limit", true
	default:
		return "", false
	}
}

const maxStaleQueueSyncReruns = 2

func (h *ADEHost) syncChatQueueAndPauseAsync(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	sessID := strings.TrimSpace(sess.SessionID)
	if sessID == "" {
		return
	}
	client := h.DaemonClientForSession(sessID)
	if client == nil || client.Closed() {
		return
	}
	if !h.markADEQueueSyncStart(sessID) {
		return
	}
	startGen := h.chatLiveEventGen(sess)
	startQueueSeq := h.bumpChatQueueSeq(sess)
	go func() {
		staleReruns := 0
		for {
			nextClient := h.DaemonClientForSession(sessID)
			if nextClient == nil || nextClient.Closed() || pendingChatUI.isClosed(sess) {
				h.clearADEQueueSync(sessID)
				return
			}
			stale := h.runChatQueueSyncOnce(nextClient, sess, startGen, startQueueSeq)
			wantRerun := stale && staleReruns < maxStaleQueueSyncReruns
			rerun, fromDirty := h.finishOrContinueADEQueueSync(sessID, sess, wantRerun)
			if !rerun {
				return
			}
			if fromDirty {
				staleReruns = 0
			} else {
				staleReruns++
			}
			startGen = h.chatLiveEventGen(sess)
			startQueueSeq = h.bumpChatQueueSeq(sess)
		}
	}()
}

func (h *ADEHost) runChatQueueSyncOnce(
	client *ipc.Client,
	sess *chatui.SessionState,
	startGen uint64,
	startQueueSeq uint64,
) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var snap wireSessionSnapshot
	hasSnap := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sess.SessionID}, &snap) == nil

	var qRes struct {
		QueueRevision string `json:"queue_revision"`
		Cards         []struct {
			MessageID    string `json:"message_id"`
			State        string `json:"state"`
			DeliveryMode string `json:"delivery_mode"`
			HoldReason   string `json:"hold_reason"`
			TargetAgent  string `json:"target_agent"`
			PayloadJSON  string `json:"payload_json"`
		} `json:"cards"`
	}
	hasQueue := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sess.SessionID}, &qRes) == nil
	if !hasSnap && !hasQueue {
		return false
	}
	if pendingChatUI.isClosed(sess) || h.chatQueueSeq(sess) != startQueueSeq {
		return false
	}
	if h.chatLiveEventGen(sess) > startGen {
		return true
	}
	var items []chatui.QueuedMessage
	if hasQueue {
		items = make([]chatui.QueuedMessage, 0, len(qRes.Cards))
		for _, c := range qRes.Cards {
			items = append(items, chatui.QueuedMessage{
				ID:           c.MessageID,
				Text:         extractJSONTextField(c.PayloadJSON),
				TargetAgent:  c.TargetAgent,
				DeliveryMode: chatui.DeliveryMode(c.DeliveryMode),
				State:        c.State,
				HoldReason:   c.HoldReason,
			})
		}
	}
	rev := strings.TrimSpace(qRes.QueueRevision)
	qp, hasPause := parseQueuePauseSnapshot(snap.QueuePause, snap.State.QueuePauseJSON)
	h.applyChatSessionUpdate(sess, func() {
		if pendingChatUI.isClosed(sess) || h.chatQueueSeq(sess) != startQueueSeq {
			return
		}
		if h.chatLiveEventGen(sess) > startGen {
			h.syncChatQueueAndPauseAsync(sess)
			return
		}
		if hasQueue {
			sess.Queue.Set(items)
			if sess.QueueRevision != nil {
				sess.QueueRevision.Set(rev)
			}
		}
		if hasSnap && hasPause {
			sess.QueuePause.Set(qp)
		}
	})
	return false
}

type preparedToolItem struct {
	blk chatui.ToolBlock
	inv *subagentInvocation
	ok  bool
}

type preparedWireEvent struct {
	ev                 journal.WireEvent
	isSessionTitle     bool
	sessionTitle       string
	sessionTitleSource string
	lifecycleChanged   bool
	worktreeDirty      bool
	toolChangesDirty   bool
	promptEvent        bool
	turnEvent          bool
	drainedUserIDs     []string
	pauseReason        string
	pauseUsageLimit    bool
	usage              *chatui.ContextUsage
	planSteps          []chatui.PlanStep
	hasPlan            bool
	activity           string
	tools              map[int]preparedToolItem
}

type wireSessionTitlePayload struct {
	SessionID string `json:"session_id,omitempty"`
	Title     string `json:"title,omitempty"`
	Source    string `json:"source,omitempty"`
}

func parseWireSessionTitleJSON(raw []byte) (string, string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", "", false
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		inner := strings.TrimSpace(str)
		if inner == "" {
			return "", "", false
		}
		if strings.HasPrefix(inner, "{") {
			return parseWireSessionTitleJSON([]byte(inner))
		}
		return inner, "", true
	}
	var p wireSessionTitlePayload
	if json.Unmarshal(raw, &p) != nil {
		return "", "", false
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		return "", "", false
	}
	return title, strings.TrimSpace(p.Source), true
}

func parseRawChatEventSessionTitle(rawEvent json.RawMessage) (string, string, bool) {
	var env struct {
		journal.WireEvent
		Title            string          `json:"title,omitempty"`
		Source           string          `json:"source,omitempty"`
		Payload          json.RawMessage `json:"payload,omitempty"`
		SessionTitleJSON string          `json:"session_title_json,omitempty"`
	}
	if json.Unmarshal(rawEvent, &env) != nil {
		return "", "", false
	}
	env.Type = journal.WireEventType(strings.TrimSpace(string(env.Type)))
	if env.Type != journal.WireEventSessionTitle {
		return "", "", false
	}
	srcFallback := strings.TrimSpace(env.Source)
	if title := strings.TrimSpace(env.Title); title != "" {
		return title, srcFallback, true
	}
	for _, raw := range [][]byte{env.Payload, []byte(env.PayloadJSON), []byte(env.SessionTitleJSON)} {
		if title, src, ok := parseWireSessionTitleJSON(raw); ok {
			return title, src, true
		}
	}
	title, src, ok := parseWireEventSessionTitle(env.WireEvent)
	if src == "" {
		src = srcFallback
	}
	return title, src, ok
}

func parseWireEventSessionTitle(ev journal.WireEvent) (string, string, bool) {
	if ev.Type != journal.WireEventSessionTitle {
		return "", "", false
	}
	if raw := strings.TrimSpace(ev.PayloadJSON); raw != "" {
		if title, src, ok := parseWireSessionTitleJSON([]byte(raw)); ok {
			return title, src, true
		}
	}
	if raw := strings.TrimSpace(ev.NoticeText); raw != "" {
		if title, src, ok := parseWireSessionTitleJSON([]byte(raw)); ok {
			return title, src, true
		}
		if !strings.HasPrefix(raw, "{") {
			return raw, "", true
		}
	}
	for _, it := range ev.Items {
		if title, src, ok := parseWireSessionTitleJSON([]byte(it.PayloadJSON)); ok {
			return title, src, true
		}
		if plain := strings.TrimSpace(it.Text); plain != "" {
			return plain, "", true
		}
	}
	return "", "", true
}

func isMutatingWireTool(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" || isReadLikeToolName(low) {
		return false
	}
	for _, kw := range [...]string{
		"edit", "write", "patch", "create", "delete", "replace",
		"file_change", "update_file", "modify_file", "save_file",
		"remove", "move", "rename", "mkdir", "touch", "format", "refactor",
		"bash", "shell", "exec", "run", "cmd",
		"git", "commit", "checkout", "switch", "merge", "rebase", "reset", "stash", "revert",
		"notebook",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func wireToolItemMutatesWorktree(it journal.WireItem, blk chatui.ToolBlock, hasBlk bool) bool {
	if it.DiffPatch != "" || it.Added > 0 || it.Removed > 0 {
		return true
	}
	if hasBlk {
		if blk.DiffPatch != "" || blk.Additions > 0 || blk.Deletions > 0 {
			return true
		}
		if blk.Status != chatui.ToolStatusRunning {
			return isMutatingWireTool(blk.Name) || isMutatingWireTool(it.ToolName)
		}
		return false
	}
	if strings.EqualFold(strings.TrimSpace(it.LifecycleState), "running") {
		return false
	}
	if isMutatingWireTool(it.ToolName) {
		return true
	}
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		var tp wireToolPayload
		if json.Unmarshal([]byte(raw), &tp) == nil {
			if tp.DiffPatch != "" || tp.DiffCC != "" || tp.Added > 0 || tp.Removed > 0 {
				return true
			}
			status := strings.ToLower(strings.TrimSpace(firstNonEmptyString(it.LifecycleState, tp.Lifecycle, tp.Status)))
			if status != "running" && isMutatingWireTool(firstNonEmptyString(tp.ToolName, tp.ToolNameCC)) {
				return true
			}
		}
	}
	return false
}

func (h *ADEHost) prepareWireEvent(ev journal.WireEvent) preparedWireEvent {
	if title, src, isTitle := parseWireEventSessionTitle(ev); isTitle {
		return preparedWireEvent{
			ev:                 ev,
			isSessionTitle:     true,
			sessionTitle:       title,
			sessionTitleSource: src,
		}
	}
	p := preparedWireEvent{
		ev:               ev,
		lifecycleChanged: !ev.TurnRunning,
		worktreeDirty:    !ev.TurnRunning,
		toolChangesDirty: !ev.TurnRunning,
	}
	for i, it := range ev.Items {
		var (
			parsedBlk    chatui.ToolBlock
			hasParsedBlk bool
		)
		if it.Kind == journal.ItemKindToolCall || it.Role == "tool" {
			if strings.TrimSpace(it.ProducerAgentID) == "" {
				blk, inv, ok := buildWireToolBlockWithSubagent(it)
				if ok {
					if p.tools == nil {
						p.tools = make(map[int]preparedToolItem, 2)
					}
					p.tools[i] = preparedToolItem{blk: blk, inv: inv, ok: true}
					parsedBlk = blk
					hasParsedBlk = true
					if blk.DiffPatch != "" || blk.Additions > 0 || blk.Deletions > 0 ||
						blk.Status == chatui.ToolStatusFailed || blk.Status == chatui.ToolStatusInterrupted {
						p.toolChangesDirty = true
					}
				}
			}
		}
		if it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion {
			p.lifecycleChanged = true
			p.promptEvent = true
		} else if it.Kind == journal.ItemKindTurn {
			p.lifecycleChanged = true
			p.turnEvent = true
			if it.LifecycleState != "running" {
				p.worktreeDirty = true
				p.toolChangesDirty = true
			}
		} else if it.Kind == journal.ItemKindToolCall || it.Role == "tool" {
			if wireToolItemMutatesWorktree(it, parsedBlk, hasParsedBlk) {
				p.worktreeDirty = true
				p.toolChangesDirty = true
			}
		}
		if it.Kind == journal.ItemKindMessage && it.Role == "user" {
			p.toolChangesDirty = true
			if strings.TrimSpace(it.ItemID) != "" {
				p.drainedUserIDs = append(p.drainedUserIDs, strings.TrimSpace(it.ItemID))
			}
		}
		if it.Kind == journal.ItemKindStatus {
			p.toolChangesDirty = true
		}
		if reason, usageLimit := parseWireTurnPauseReason(it); reason != "" {
			p.pauseReason = reason
			p.pauseUsageLimit = usageLimit
		}
	}
	p.usage = parseWireContextUsage(ev.ContextUsageJSON)
	p.planSteps, p.hasPlan = parseWirePlanSteps(ev.PlanJSON)
	p.activity = h.wireActivityLabelWithTools(ev, p.tools)
	return p
}

func (h *ADEHost) wireActivityLabelWithTools(ev journal.WireEvent, tools map[int]preparedToolItem) string {
	if !ev.TurnRunning {
		return ""
	}
	for i := len(ev.Items) - 1; i >= 0; i-- {
		it := ev.Items[i]
		if it.Kind == journal.ItemKindToolCall {
			var (
				blk chatui.ToolBlock
				ok  bool
			)
			if tools != nil {
				if pt, found := tools[i]; found {
					blk, ok = pt.blk, pt.ok
				}
			} else {
				blk, ok = buildWireToolBlock(it)
			}
			if ok && blk.Status == chatui.ToolStatusRunning {
				if lbl := firstNonEmptyString(blk.Path, blk.Summary, blk.Command, blk.Name); lbl != "" {
					return lbl
				}
			}
			return h.tokens.T(i18n.KeyChatWorking)
		}
		if it.Kind == journal.ItemKindMessage && it.Role == "reasoning" && it.LifecycleState == "running" {
			return h.tokens.T(i18n.KeyChatThinking)
		}
		if it.Kind == journal.ItemKindMessage && it.Role == "assistant" && it.LifecycleState == "running" {
			return h.tokens.T(i18n.KeyChatWorking)
		}
	}
	return ""
}

func applyPreparedWireEventUI(sess *chatui.SessionState, p preparedWireEvent) bool {
	if p.isSessionTitle {
		if p.sessionTitle != "" && sess != nil && sess.Title != nil {
			sess.Title.Set(p.sessionTitle)
		}
		return false
	}
	if msg := strings.TrimSpace(p.ev.NoticeText); msg != "" {
		sess.PushTrayNotice(p.ev.NoticeLevel, msg)
	}
	for i, it := range p.ev.Items {
		var preTool *preparedToolItem
		if pt, ok := p.tools[i]; ok {
			cp := pt
			preTool = &cp
		}
		applyWireItemToChatSessionWithTool(sess, it, preTool)
	}
	if len(p.drainedUserIDs) > 0 {
		curQ := sess.Queue.Peek()
		if len(curQ) > 0 {
			nextQ := slices.DeleteFunc(slices.Clone(curQ), func(q chatui.QueuedMessage) bool {
				return slices.Contains(p.drainedUserIDs, q.ID)
			})
			if len(nextQ) != len(curQ) {
				sess.Queue.Set(nextQ)
			}
		}
	}
	if p.ev.Compacting != nil {
		sess.SetCompactingWithStart(*p.ev.Compacting, parseWireTimestamp(p.ev.CompactingStartedAt))
	}
	if p.usage != nil {
		sess.ContextUsage.Set(p.usage)
	}
	if p.hasPlan {
		sess.PlanSteps.Set(p.planSteps)
	}
	if p.pauseReason != "" && len(sess.Queue.Peek()) > 0 {
		sess.QueuePause.Set(chatui.QueuePauseState{
			Paused:     true,
			Reason:     p.pauseReason,
			UsageLimit: p.pauseUsageLimit,
		})
	}
	if !p.ev.TurnRunning {
		if p.ev.Compacting == nil && p.turnEvent {
			sess.SetCompacting(false)
		}
		settleChatSessionStreamingRows(sess, p.pauseReason == "stopped")
	} else {
		sess.Busy.Set(true)
		if p.activity != "" {
			sess.ActivityLine.Set(p.activity)
		}
	}
	return (p.lifecycleChanged || p.turnEvent || len(p.drainedUserIDs) > 0 || p.pauseReason != "") &&
		(len(sess.Queue.Peek()) > 0 || sess.QueuePause.Peek().Paused || p.pauseReason != "")
}

func (h *ADEHost) notifyChatCommandsUI(sess *chatui.SessionState, commandsJSON string) {
	if sess == nil || strings.TrimSpace(commandsJSON) == "" {
		return
	}
	h.mu.Lock()
	hook := h.onChatCommands
	h.mu.Unlock()
	if hook != nil {
		hook(sess, commandsJSON)
	}
}

func (h *ADEHost) notifyChatTitleUI(sessionID, title, source string) {
	cleanID := strings.TrimSpace(sessionID)
	cleanTitle := strings.TrimSpace(title)
	if cleanID == "" || cleanTitle == "" {
		return
	}
	h.mu.Lock()
	hook := h.onChatTitle
	h.mu.Unlock()
	if hook != nil {
		hook(cleanID, cleanTitle, strings.TrimSpace(source))
	}
}

func (h *ADEHost) handleChatSessionTitleEnvelope(topic string, payload json.RawMessage) {
	var p wireSessionTitlePayload
	if json.Unmarshal(payload, &p) != nil {
		return
	}
	sessID := strings.TrimSpace(p.SessionID)
	if sessID == "" {
		if trimmed, ok := strings.CutPrefix(strings.TrimSpace(topic), "chat:"); ok {
			sessID = strings.TrimSpace(trimmed)
		}
	}
	h.handleChatSessionTitleEvent(sessID, p.Title, p.Source)
}

func (h *ADEHost) handleChatSessionTitleEvent(sessID, title, source string) {
	cleanID := strings.TrimSpace(sessID)
	cleanTitle := strings.TrimSpace(title)
	if cleanID == "" || cleanTitle == "" {
		return
	}
	cleanSource := strings.TrimSpace(source)
	sess := h.ChatSession(cleanID)
	if sess != nil && !pendingChatUI.isClosed(sess) {
		h.applyChatSessionUpdate(sess, func() {
			if pendingChatUI.isClosed(sess) {
				return
			}
			if sess.Title != nil {
				sess.Title.Set(cleanTitle)
			}
			h.notifyChatTitleUI(cleanID, cleanTitle, cleanSource)
		})
		return
	}
	if postUI := h.cfg.ApprovalsPostUI; postUI != nil {
		postUI(func() {
			h.notifyChatTitleUI(cleanID, cleanTitle, cleanSource)
		})
		return
	}
	h.notifyChatTitleUI(cleanID, cleanTitle, cleanSource)
}

func (h *ADEHost) notifyChatFileChangeUI(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	h.mu.Lock()
	fileHook := h.onChatFileChange
	h.mu.Unlock()
	if fileHook != nil {
		fileHook(sess.SessionID)
	}
}

func (h *ADEHost) notifyChatToolChangesUI(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	h.mu.Lock()
	hook := h.onChatToolChanges
	h.mu.Unlock()
	if hook != nil {
		hook(sess)
	}
}

func (h *ADEHost) notifyWireEventSideEffects(sess *chatui.SessionState, promptEvent, lifecycleChanged bool) {
	if promptEvent {
		h.refreshApprovalsFromDaemonAsync()
	}
	if sess == nil {
		return
	}
	if lifecycleChanged {
		h.mu.Lock()
		hook := h.onChatLifecycle
		h.mu.Unlock()
		if hook != nil {
			hook(sess.SessionID)
		}
	}
}

type chatDrainState struct {
	prepMu      sync.Mutex
	mu          sync.Mutex
	prepared    []preparedWireEvent
	drainPosted bool
}

var (
	chatDrainMu sync.Mutex
	chatDrains  = make(map[*chatui.SessionState]*chatDrainState)
)

func chatDrainStateFor(sess *chatui.SessionState) *chatDrainState {
	chatDrainMu.Lock()
	defer chatDrainMu.Unlock()
	st := chatDrains[sess]
	if st == nil {
		st = &chatDrainState{}
		chatDrains[sess] = st
	}
	return st
}

func deleteChatDrainState(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	chatDrainMu.Lock()
	st := chatDrains[sess]
	delete(chatDrains, sess)
	chatDrainMu.Unlock()
	if st != nil {
		st.mu.Lock()
		st.prepared = nil
		st.drainPosted = false
		st.mu.Unlock()
	}
}

func isCoalescableSingleItemEvent(ev journal.WireEvent) (string, journal.ItemKind, bool) {
	if ev.Type != journal.WireEventBatch || len(ev.Items) != 1 || len(ev.RemovedItemIDs) > 0 ||
		ev.Compacting != nil || ev.NoticeText != "" || ev.PlanJSON != "" ||
		ev.CommandsJSON != "" || ev.ContextUsageJSON != "" {
		return "", "", false
	}
	it := ev.Items[0]
	if it.ItemID == "" || it.LifecycleState != "running" || it.ProducerAgentID != "" || it.TextAppend != nil {
		return "", "", false
	}
	if it.Kind != journal.ItemKindMessage && it.Kind != journal.ItemKindToolCall {
		return "", "", false
	}
	return it.ItemID, it.Kind, true
}

func coalescePendingWireEvents(batch []journal.WireEvent) []journal.WireEvent {
	if len(batch) < 2 {
		return batch
	}
	out := make([]journal.WireEvent, 0, len(batch))
	for _, ev := range batch {
		if len(out) > 0 {
			prev := out[len(out)-1]
			if prev.TurnRunning == ev.TurnRunning {
				if id1, k1, ok1 := isCoalescableSingleItemEvent(prev); ok1 {
					if id2, k2, ok2 := isCoalescableSingleItemEvent(ev); ok2 && id1 == id2 && k1 == k2 {
						out[len(out)-1] = ev
						continue
					}
				}
			}
		}
		out = append(out, ev)
	}
	return out
}

func (h *ADEHost) scheduleChatEventDrain(sessID string, sess *chatui.SessionState) {
	if sess == nil || pendingChatUI.isClosed(sess) {
		return
	}
	st := chatDrainStateFor(sess)
	st.prepMu.Lock()
	h.mu.Lock()
	if h.chatSessions[sessID] != sess {
		h.mu.Unlock()
		st.prepMu.Unlock()
		return
	}
	rawBatch := h.chatPendingEvents[sessID]
	if len(rawBatch) == 0 {
		h.mu.Unlock()
		st.prepMu.Unlock()
		return
	}
	h.chatPendingEvents[sessID] = nil
	h.mu.Unlock()

	rawBatch = coalescePendingWireEvents(rawBatch)
	promptEvent := false
	lifecycleChanged := false
	preparedBatch := make([]preparedWireEvent, 0, len(rawBatch))
	for _, ev := range rawBatch {
		p := h.prepareWireEvent(ev)
		h.recordChatLiveWireFields(sess, p)
		if p.promptEvent {
			promptEvent = true
		}
		if p.lifecycleChanged {
			lifecycleChanged = true
		}
		preparedBatch = append(preparedBatch, p)
	}
	st.mu.Lock()
	if len(st.prepared) == 0 {
		st.prepared = preparedBatch
	} else {
		st.prepared = append(st.prepared, preparedBatch...)
	}
	shouldPost := !st.drainPosted
	if shouldPost {
		st.drainPosted = true
	}
	st.mu.Unlock()
	st.prepMu.Unlock()

	if shouldPost {
		h.applyChatSessionUpdate(sess, func() {
			needQueueSync := false
			worktreeDirty := false
			toolChangesDirty := false
			latestCommandsJSON := ""
			latestTitle := ""
			latestTitleSource := ""
			for {
				st.mu.Lock()
				batch := st.prepared
				st.prepared = nil
				if len(batch) == 0 {
					st.drainPosted = false
					st.mu.Unlock()
					break
				}
				st.mu.Unlock()

				h.mu.Lock()
				stillActive := h.chatSessions[sessID] == sess
				h.mu.Unlock()
				if !stillActive || pendingChatUI.isClosed(sess) {
					st.mu.Lock()
					st.prepared = nil
					st.drainPosted = false
					st.mu.Unlock()
					return
				}
				for _, p := range batch {
					if p.isSessionTitle && p.sessionTitle != "" {
						latestTitle = p.sessionTitle
						latestTitleSource = p.sessionTitleSource
					}
					if strings.TrimSpace(p.ev.CommandsJSON) != "" {
						latestCommandsJSON = p.ev.CommandsJSON
					}
					if p.worktreeDirty {
						worktreeDirty = true
					}
					if p.toolChangesDirty {
						toolChangesDirty = true
					}
					if applyPreparedWireEventUI(sess, p) {
						needQueueSync = true
					}
				}
			}
			if latestTitle != "" {
				h.notifyChatTitleUI(sess.SessionID, latestTitle, latestTitleSource)
			}
			if latestCommandsJSON != "" {
				h.notifyChatCommandsUI(sess, latestCommandsJSON)
			}
			if toolChangesDirty {
				h.notifyChatToolChangesUI(sess)
			}
			if worktreeDirty {
				h.notifyChatFileChangeUI(sess)
			}
			if needQueueSync {
				h.syncChatQueueAndPauseAsync(sess)
			}
		})
	}
	h.notifyWireEventSideEffects(sess, promptEvent, lifecycleChanged)
}

func (h *ADEHost) applyWireEventToChatSession(sess *chatui.SessionState, ev journal.WireEvent) {
	if sess != nil && pendingChatUI.isClosed(sess) {
		return
	}
	if title, source, isTitle := parseWireEventSessionTitle(ev); isTitle {
		if sess != nil {
			h.handleChatSessionTitleEvent(sess.SessionID, title, source)
		}
		return
	}
	p := h.prepareWireEvent(ev)
	h.recordChatLiveWireFields(sess, p)
	h.bumpChatLiveEventGen(sess)
	h.applyChatSessionUpdate(sess, func() {
		if applyPreparedWireEventUI(sess, p) {
			h.syncChatQueueAndPauseAsync(sess)
		}
		if strings.TrimSpace(ev.CommandsJSON) != "" {
			h.notifyChatCommandsUI(sess, ev.CommandsJSON)
		}
		if p.toolChangesDirty {
			h.notifyChatToolChangesUI(sess)
		}
		if p.worktreeDirty {
			h.notifyChatFileChangeUI(sess)
		}
	})
	h.notifyWireEventSideEffects(sess, p.promptEvent, p.lifecycleChanged)
}
