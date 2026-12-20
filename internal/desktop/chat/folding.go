package chat

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/egoist/mygo/ui"
)

const (
	// UserMessageMaxUnfoldedRunes matches Orca's 600-character fold threshold.
	UserMessageMaxUnfoldedRunes = 600
	// UserMessageMaxUnfoldedLines matches Orca's 8-line fold threshold.
	UserMessageMaxUnfoldedLines = 8
	// UserMessageFoldedHeightPX matches Orca's 176px (max-h-44) folded height.
	UserMessageFoldedHeightPX float32 = 176
	// InlineDiffMaxHeightPX caps embedded editor.DiffView cards at 288px.
	InlineDiffMaxHeightPX float32 = 288
	// ToolOutputMaxPreviewRunes caps collapsed tool output before "Show full output".
	ToolOutputMaxPreviewRunes = 4000
	// ToolOutputMaxHeightPX caps scrollable tool output drawers at 256px.
	ToolOutputMaxHeightPX float32 = 256
	// ReasoningMaxHeightPX caps scrollable reasoning markdown drawers at 320px.
	ReasoningMaxHeightPX float32 = 320
)

// ShouldFoldUserMessage reports whether a user message exceeds 600 characters
// or 8 lines and should initially fold to 176px.
func ShouldFoldUserMessage(text string) bool {
	if utf8.RuneCountInString(text) > UserMessageMaxUnfoldedRunes {
		return true
	}
	return strings.Count(text, "\n")+1 > UserMessageMaxUnfoldedLines
}

// ToolSegment is either a single ungrouped tool/thinking block or a collapsed
// run of >=2 adjacent collapsible thinking/tool blocks.
type ToolSegment struct {
	RunKey  string
	Summary string
	Grouped bool
	Blocks  []ToolBlock
}

// IsToolBlockFoldable reports whether a tool/thinking block may participate in
// Layer 1 ToolRun grouping. Active thinking, questions, subagents, background
// tasks, viewed images, and answered receipts are never folded.
func IsToolBlockFoldable(b ToolBlock) bool {
	if b.ActiveThinking || b.IsQuestion || b.IsSubagent || b.IsBackgroundTask || b.IsReceipt {
		return false
	}
	if strings.TrimSpace(b.ViewedImage) != "" {
		return false
	}
	if isReasoningBlock(b) && b.Status == ToolStatusRunning {
		return false
	}
	return true
}

func isReasoningBlock(b ToolBlock) bool {
	kind := strings.ToLower(strings.TrimSpace(b.Kind))
	name := strings.ToLower(strings.TrimSpace(b.Name))
	return kind == "thinking" || kind == "reasoning" || name == "thinking" || name == "reasoning"
}

func isSubagentBlock(b ToolBlock) bool {
	if b.IsSubagent {
		return true
	}
	kind := strings.ToLower(strings.TrimSpace(b.Kind))
	return kind == "subagent" || kind == "agent"
}

func toolBlockIcon(b ToolBlock) string {
	if b.Status == ToolStatusFailed {
		return icons.AlertTriangle
	}
	if isSubagentBlock(b) {
		return icons.Agent
	}
	if isReasoningBlock(b) {
		return icons.Brain
	}
	if strings.TrimSpace(b.ViewedImage) != "" {
		return icons.Image
	}
	lower := strings.ToLower(strings.TrimSpace(b.Name + " " + b.Kind))
	switch {
	case strings.Contains(lower, "image") || strings.Contains(lower, "screenshot"):
		return icons.Image
	case strings.Contains(lower, "bash") || strings.Contains(lower, "shell") ||
		strings.Contains(lower, "exec") || strings.Contains(lower, "cmd") ||
		strings.Contains(lower, "terminal"):
		return icons.Terminal
	case strings.Contains(lower, "edit") || strings.Contains(lower, "write") ||
		strings.Contains(lower, "patch") || strings.Contains(lower, "apply") ||
		strings.Contains(lower, "create") || strings.Contains(lower, "delete"):
		return icons.FileEdit
	case strings.Contains(lower, "read") || strings.Contains(lower, "view") ||
		strings.Contains(lower, "cat") || strings.Contains(lower, "open"):
		return icons.Eye
	case strings.Contains(lower, "search") || strings.Contains(lower, "grep") ||
		strings.Contains(lower, "find") || strings.Contains(lower, "glob") ||
		strings.Contains(lower, "list"):
		return icons.Search
	case strings.Contains(lower, "web") || strings.Contains(lower, "fetch") ||
		strings.Contains(lower, "http") || strings.Contains(lower, "url") ||
		strings.Contains(lower, "browse"):
		return icons.Globe
	case strings.Contains(lower, "todo") || strings.Contains(lower, "task") ||
		strings.Contains(lower, "plan") || strings.Contains(lower, "check"):
		return icons.CheckCircle
	case strings.Contains(lower, "diff") || strings.Contains(lower, "git"):
		return icons.GitDiff
	case strings.Contains(lower, "run"):
		return icons.Terminal
	default:
		return icons.Wrench
	}
}

func toolRunStats(blocks []ToolBlock) (failed, interrupted int, live bool, primaryIcon string) {
	counts := make(map[string]int, len(blocks))
	bestIcon := icons.Wrench
	bestCount := 0
	for _, b := range blocks {
		switch b.Status {
		case ToolStatusRunning:
			live = true
		case ToolStatusFailed:
			failed++
		case ToolStatusInterrupted:
			interrupted++
		}
		ic := toolBlockIcon(ToolBlock{Kind: b.Kind, Name: b.Name, ViewedImage: b.ViewedImage})
		counts[ic]++
		if counts[ic] > bestCount {
			bestCount = counts[ic]
			bestIcon = ic
		}
	}
	return failed, interrupted, live, bestIcon
}

// GroupToolBlocks applies Layer 1 folding: adjacent runs of >=2 foldable
// thinking/tool blocks collapse into one ToolRun segment while preserving
// standalone non-foldable blocks in exact order.
func GroupToolBlocks(rowID string, blocks []ToolBlock) []ToolSegment {
	if len(blocks) == 0 {
		return nil
	}
	var out []ToolSegment
	var run []ToolBlock
	flush := func() {
		if len(run) == 0 {
			return
		}
		if len(run) >= 2 {
			firstID := run[0].ID
			if firstID == "" {
				firstID = fmt.Sprintf("%d", len(out))
			}
			out = append(out, ToolSegment{
				RunKey:  rowID + ":run:" + firstID,
				Summary: SummarizeToolRun(run),
				Grouped: true,
				Blocks:  append([]ToolBlock(nil), run...),
			})
		} else {
			out = append(out, ToolSegment{
				RunKey:  rowID + ":blk:" + run[0].ID,
				Grouped: false,
				Blocks:  []ToolBlock{run[0]},
			})
		}
		run = run[:0]
	}

	for _, b := range blocks {
		if IsToolBlockFoldable(b) {
			run = append(run, b)
			continue
		}
		flush()
		out = append(out, ToolSegment{
			RunKey:  rowID + ":solo:" + b.ID,
			Grouped: false,
			Blocks:  []ToolBlock{b},
		})
	}
	flush()
	return out
}

func pickVerb(live bool, prog, past string) string {
	if live {
		return prog
	}
	return past
}

// ToolVerb returns a humanized progressive or past verb for a tool name.
func ToolVerb(name string, status ToolStatus) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	live := status == ToolStatusRunning
	switch {
	case strings.Contains(lower, "read") || strings.Contains(lower, "view"):
		return pickVerb(live, "Reading", "Read")
	case strings.Contains(lower, "edit") || strings.Contains(lower, "write") || strings.Contains(lower, "patch"):
		return pickVerb(live, "Editing", "Edited")
	case strings.Contains(lower, "search") || strings.Contains(lower, "grep") || strings.Contains(lower, "find"):
		return pickVerb(live, "Searching", "Searched")
	case strings.Contains(lower, "web") || strings.Contains(lower, "fetch") || strings.Contains(lower, "http"):
		return pickVerb(live, "Fetching", "Fetched")
	case strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || strings.Contains(lower, "exec") ||
		strings.Contains(lower, "run") || strings.Contains(lower, "cmd"):
		return pickVerb(live, "Running", "Ran")
	case lower == "thinking" || lower == "reasoning":
		return pickVerb(live, "Thinking", "Thought")
	default:
		return pickVerb(live, "Running", "Ran")
	}
}

// SummarizeToolRun formats a concise one-line summary for a grouped ToolRun.
func SummarizeToolRun(blocks []ToolBlock) string {
	if len(blocks) == 0 {
		return ""
	}
	var reads, edits, searches, runs, thoughts, fetches, other int
	live := false
	for _, b := range blocks {
		if b.Status == ToolStatusRunning {
			live = true
		}
		if isReasoningBlock(b) {
			thoughts++
			continue
		}
		switch ToolVerb(b.Name, ToolStatusDone) {
		case "Read":
			reads++
		case "Edited":
			edits++
		case "Searched":
			searches++
		case "Fetched":
			fetches++
		case "Ran":
			runs++
		default:
			other++
		}
	}
	var parts []string
	if thoughts > 0 {
		parts = append(parts, pluralCount(thoughts, "thought", "thoughts"))
	}
	if reads > 0 {
		parts = append(parts, fmt.Sprintf("Read %s", pluralCount(reads, "file", "files")))
	}
	if searches > 0 {
		parts = append(parts, fmt.Sprintf("Searched %s", pluralCount(searches, "time", "times")))
	}
	if fetches > 0 {
		parts = append(parts, fmt.Sprintf("Fetched %s", pluralCount(fetches, "page", "pages")))
	}
	if edits > 0 {
		parts = append(parts, fmt.Sprintf("Edited %s", pluralCount(edits, "file", "files")))
	}
	if runs > 0 {
		parts = append(parts, fmt.Sprintf("Ran %s", pluralCount(runs, "command", "commands")))
	}
	if other > 0 {
		parts = append(parts, pluralCount(other, "tool call", "tool calls"))
	}
	if len(parts) == 0 {
		return pluralCount(len(blocks), "tool call", "tool calls")
	}
	prefix := ""
	if live {
		prefix = "Working: "
	}
	return prefix + strings.Join(parts, " \u00b7 ")
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func localizedToolVerb(t kit.Tokens, name string, status ToolStatus) string {
	v := ToolVerb(name, status)
	if !t.IsZH() {
		return v
	}
	switch v {
	case "Reading":
		return "正在读取"
	case "Read":
		return "已读取"
	case "Editing":
		return "正在编辑"
	case "Edited":
		return "已编辑"
	case "Searching":
		return "正在搜索"
	case "Searched":
		return "已搜索"
	case "Fetching":
		return "正在获取"
	case "Fetched":
		return "已获取"
	case "Running":
		return "正在运行"
	case "Ran":
		return "已运行"
	case "Thinking":
		return "正在思考"
	case "Thought":
		return "已思考"
	default:
		return v
	}
}

func localizedSummarizeToolRun(t kit.Tokens, blocks []ToolBlock) string {
	if !t.IsZH() {
		return SummarizeToolRun(blocks)
	}
	if len(blocks) == 0 {
		return ""
	}
	var reads, edits, searches, runs, thoughts, fetches, other int
	live := false
	for _, b := range blocks {
		if b.Status == ToolStatusRunning {
			live = true
		}
		if isReasoningBlock(b) {
			thoughts++
			continue
		}
		switch ToolVerb(b.Name, ToolStatusDone) {
		case "Read":
			reads++
		case "Edited":
			edits++
		case "Searched":
			searches++
		case "Fetched":
			fetches++
		case "Ran":
			runs++
		default:
			other++
		}
	}
	var parts []string
	if thoughts > 0 {
		parts = append(parts, fmt.Sprintf("%d 次思考", thoughts))
	}
	if reads > 0 {
		parts = append(parts, fmt.Sprintf("读取 %d 个文件", reads))
	}
	if searches > 0 {
		parts = append(parts, fmt.Sprintf("搜索 %d 次", searches))
	}
	if fetches > 0 {
		parts = append(parts, fmt.Sprintf("获取 %d 个页面", fetches))
	}
	if edits > 0 {
		parts = append(parts, fmt.Sprintf("编辑 %d 个文件", edits))
	}
	if runs > 0 {
		parts = append(parts, fmt.Sprintf("运行 %d 条命令", runs))
	}
	if other > 0 {
		parts = append(parts, fmt.Sprintf("%d 次工具调用", other))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%d 次工具调用", len(blocks))
	}
	prefix := ""
	if live {
		prefix = "处理中："
	}
	return prefix + strings.Join(parts, " \u00b7 ")
}

func isActivityRow(row *MessageRow) bool {
	if row == nil {
		return false
	}
	if row.Role == RoleTool || row.Role == RoleReasoning {
		return true
	}
	return row.Role == RoleAssistant && strings.TrimSpace(row.Text.Peek()) == "" && len(row.Tools.Peek()) > 0
}

func computeRowTopMargin(rows []*MessageRow, row *MessageRow) float32 {
	if row == nil || len(rows) == 0 {
		return 0
	}
	idx := -1
	for i, r := range rows {
		if r != nil && r.ID == row.ID {
			idx = i
			break
		}
	}
	if idx <= 0 {
		return 0
	}
	prev := rows[idx-1]
	if row.NoticeKind != "" {
		return 10
	}
	if row.Role == RoleUser || (prev != nil && prev.Role == RoleUser) {
		return 14
	}
	sameTurn := prev != nil && row.TurnID != "" && prev.TurnID == row.TurnID
	if sameTurn && isActivityRow(row) && isActivityRow(prev) {
		return 4
	}
	if sameTurn {
		return 6
	}
	return 14
}

// TurnFoldInfo describes the Layer 2 disclosure anchor for a settled turn.
type TurnFoldInfo struct {
	TurnID      string
	AnchorRowID string
	HiddenCount int
	Summary     *TurnSummary
}

type TurnFoldResult struct {
	FoldedRowIDs map[string]bool
	AnchorsByRow map[string]TurnFoldInfo
}

// ComputeTurnFold applies Layer 2 settled-turn folding: in settled turns,
// intermediate work rows fold behind a "Worked for X" disclosure attached to
// the turn's answer/anchor row, while user messages, final answers, durable
// subagent/task rows, turn explanations, and failures remain visible.
func ComputeTurnFold(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
) TurnFoldResult {
	res := TurnFoldResult{
		FoldedRowIDs: make(map[string]bool),
		AnchorsByRow: make(map[string]TurnFoldInfo),
	}
	if len(rows) == 0 || len(settled) == 0 {
		return res
	}

	answers := turnAnswerRows(rows)
	hiddenByTurn := make(map[string]int)
	summaryByTurn := make(map[string]*TurnSummary)
	anchorByTurn := make(map[string]string)

	for i, r := range rows {
		if r == nil || r.TurnID == "" || !settled[r.TurnID] {
			continue
		}
		if r.TurnSummary != nil {
			summaryByTurn[r.TurnID] = r.TurnSummary
		}
		if r.Role == RoleUser || r.OutlivesTurn || r.ExplainsTurn || r.HasReceipt {
			continue
		}
		if answers[i] {
			anchorByTurn[r.TurnID] = r.ID
			continue
		}
		hiddenByTurn[r.TurnID]++
		if !expanded[r.TurnID] {
			res.FoldedRowIDs[r.ID] = true
		}
	}

	for turnID, count := range hiddenByTurn {
		if count == 0 {
			continue
		}
		anchorID := anchorByTurn[turnID]
		if anchorID == "" {
			for i := len(rows) - 1; i >= 0; i-- {
				if rows[i] != nil && rows[i].TurnID == turnID {
					anchorID = rows[i].ID
					delete(res.FoldedRowIDs, anchorID)
					break
				}
			}
		}
		if anchorID == "" {
			continue
		}
		res.AnchorsByRow[anchorID] = TurnFoldInfo{
			TurnID:      turnID,
			AnchorRowID: anchorID,
			HiddenCount: count,
			Summary:     summaryByTurn[turnID],
		}
	}
	return res
}

func turnAnswerRows(rows []*MessageRow) map[int]bool {
	answers := make(map[int]bool)
	latest := make(map[string]int)
	for i, r := range rows {
		if r == nil || r.TurnID == "" {
			continue
		}
		if r.EndsAnswer || r.Role == RoleUser {
			if prev, ok := latest[r.TurnID]; ok {
				answers[prev] = true
				delete(latest, r.TurnID)
			}
		}
		if r.Role == RoleAssistant && !r.OutlivesTurn && !r.ExplainsTurn && strings.TrimSpace(r.Text.Peek()) != "" {
			latest[r.TurnID] = i
		}
		if r.Role == RoleSystem && r.ReportsFailure {
			latest[r.TurnID] = i
		}
	}
	for _, idx := range latest {
		answers[idx] = true
	}
	return answers
}

func keysToSet(keys []string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

func setToMap(set *ui.Set[string]) map[string]bool {
	return keysToSet(set.Keys())
}

func peekSetToMap(set *ui.Set[string]) map[string]bool {
	return keysToSet(set.PeekKeys())
}

// VisibleRowIndex returns the index of messageID inside the folded visible row
// sequence rendered by ui.List, or -1 if absent or folded.
func VisibleRowIndex(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
	messageID string,
) int {
	fold := ComputeTurnFold(rows, settled, expanded)
	vis := 0
	for _, r := range rows {
		if r == nil || fold.FoldedRowIDs[r.ID] {
			continue
		}
		if r.ID == messageID {
			return vis
		}
		vis++
	}
	return -1
}
