package chat

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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
	// ReasoningLiveMaxHeightPX caps auto-expanded streaming reasoning previews.
	ReasoningLiveMaxHeightPX float32 = 148
	// ReasoningMaxHeightPX caps manually-expanded completed reasoning drawers at 320px.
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
	return localizedSummarizeToolRun(kit.Tokens{}, blocks)
}

var toolVerbKeys = map[string]i18n.Key{
	"Reading":   i18n.KeyChatVerbReading,
	"Read":      i18n.KeyChatVerbRead,
	"Editing":   i18n.KeyChatVerbEditing,
	"Edited":    i18n.KeyChatVerbEdited,
	"Searching": i18n.KeyChatVerbSearching,
	"Searched":  i18n.KeyChatVerbSearched,
	"Fetching":  i18n.KeyChatVerbFetching,
	"Fetched":   i18n.KeyChatVerbFetched,
	"Running":   i18n.KeyChatVerbRunning,
	"Ran":       i18n.KeyChatVerbRan,
	"Thinking":  i18n.KeyChatThinking,
	"Thought":   i18n.KeyChatThought,
}

func localizedToolVerb(t kit.Tokens, name string, status ToolStatus) string {
	v := ToolVerb(name, status)
	if key, ok := toolVerbKeys[v]; ok {
		return t.T(key)
	}
	return v
}

func localizedSummarizeToolRun(t kit.Tokens, blocks []ToolBlock) string {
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
		parts = append(parts, t.Plural(thoughts, i18n.KeyChatToolRunThoughtSingular, i18n.KeyChatToolRunThoughts))
	}
	if reads > 0 {
		parts = append(parts, t.Plural(reads, i18n.KeyChatToolRunReadSingular, i18n.KeyChatToolRunReads))
	}
	if searches > 0 {
		parts = append(parts, t.Plural(searches, i18n.KeyChatToolRunSearchSingular, i18n.KeyChatToolRunSearches))
	}
	if fetches > 0 {
		parts = append(parts, t.Plural(fetches, i18n.KeyChatToolRunFetchSingular, i18n.KeyChatToolRunFetches))
	}
	if edits > 0 {
		parts = append(parts, t.Plural(edits, i18n.KeyChatToolRunEditSingular, i18n.KeyChatToolRunEdits))
	}
	if runs > 0 {
		parts = append(parts, t.Plural(runs, i18n.KeyChatToolRunRunSingular, i18n.KeyChatToolRunRuns))
	}
	if other > 0 {
		parts = append(parts, t.Plural(other, i18n.KeyChatToolRunOtherSingular, i18n.KeyChatToolRunOther))
	}
	if len(parts) == 0 {
		return t.Plural(len(blocks), i18n.KeyChatToolRunOtherSingular, i18n.KeyChatToolRunOther)
	}
	prefix := ""
	if live {
		prefix = t.T(i18n.KeyChatToolRunLivePrefix)
	}
	return prefix + strings.Join(parts, " \u00b7 ")
}

func rowTextValue(r *MessageRow, reactive bool) string {
	if r == nil || r.Text == nil {
		return ""
	}
	if reactive {
		return r.Text.Get()
	}
	return r.Text.Peek()
}

func rowToolsValue(r *MessageRow, reactive bool) []ToolBlock {
	if r == nil || r.Tools == nil {
		return nil
	}
	if reactive {
		return r.Tools.Get()
	}
	return r.Tools.Peek()
}

func rowStreamingValue(r *MessageRow, reactive bool) bool {
	if r == nil || r.Streaming == nil {
		return false
	}
	if reactive {
		return r.Streaming.Get()
	}
	return r.Streaming.Peek()
}

func rowOpenUIValue(r *MessageRow, reactive bool) string {
	if r == nil || r.OpenUISource == nil {
		return ""
	}
	if reactive {
		return r.OpenUISource.Get()
	}
	return r.OpenUISource.Peek()
}

func hasVisibleAssistantBody(r *MessageRow, reactive bool) bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(rowTextValue(r, reactive)) != "" {
		return true
	}
	if strings.TrimSpace(rowOpenUIValue(r, reactive)) != "" {
		return true
	}
	if len(r.Attachments) > 0 {
		return true
	}
	return r.DeclarativeHost != nil && r.DeclarativeViewID != ""
}

func isActivityRow(row *MessageRow) bool {
	return isActivityRowReactive(row, false)
}

func isActivityRowReactive(row *MessageRow, reactive bool) bool {
	if row == nil {
		return false
	}
	if row.Role == RoleTool || row.Role == RoleReasoning {
		return true
	}
	return row.Role == RoleAssistant && !hasVisibleAssistantBody(row, reactive) && len(rowToolsValue(row, reactive)) > 0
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
	return computeVisibleRowTopMargin(rows, idx, false)
}

func computeVisibleRowTopMargin(visible []*MessageRow, idx int, reactive bool) float32 {
	if idx <= 0 || idx >= len(visible) {
		return 0
	}
	row := visible[idx]
	prev := visible[idx-1]
	if row == nil {
		return 0
	}
	if row.NoticeKind != "" {
		return 10
	}
	if row.Role == RoleUser || (prev != nil && prev.Role == RoleUser) {
		return 14
	}
	sameTurn := prev != nil && row.TurnID != "" && prev.TurnID == row.TurnID
	if sameTurn && isActivityRowReactive(row, reactive) && isActivityRowReactive(prev, reactive) {
		return 4
	}
	if sameTurn {
		return 6
	}
	return 14
}

// WorkRunGroup aggregates >=2 consecutive foldable reasoning/tool rows in the
// same turn into one compact collapsible Layer 1 work-run summary row.
type WorkRunGroup struct {
	RunKey      string
	TurnID      string
	AnchorRowID string
	Rows        []*MessageRow
	Blocks      []ToolBlock
}

// WorkRunResult maps cross-row Layer 1 work-run anchors and hidden members.
type WorkRunResult struct {
	HiddenRowIDs map[string]bool
	RunsByAnchor map[string]WorkRunGroup
	RunByRowID   map[string]string
}

func isFoldableCrossRowWork(r *MessageRow, reactive bool) bool {
	if r == nil || r.NoticeKind != "" || r.OutlivesTurn || r.ExplainsTurn ||
		r.ReportsFailure || r.HasReceipt || r.Receipt != nil || r.TurnSummary != nil {
		return false
	}
	switch r.Role {
	case RoleReasoning:
		return !rowStreamingValue(r, reactive) && strings.TrimSpace(rowTextValue(r, reactive)) != ""
	case RoleTool:
		tools := rowToolsValue(r, reactive)
		if len(tools) == 0 {
			return strings.TrimSpace(rowTextValue(r, reactive)) != ""
		}
		for _, blk := range tools {
			if !IsToolBlockFoldable(blk) {
				return false
			}
		}
		return true
	case RoleAssistant:
		if hasVisibleAssistantBody(r, reactive) {
			return false
		}
		tools := rowToolsValue(r, reactive)
		if len(tools) == 0 {
			return false
		}
		for _, blk := range tools {
			if !IsToolBlockFoldable(blk) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func collectWorkRowBlocks(r *MessageRow, reactive bool) []ToolBlock {
	if r == nil {
		return nil
	}
	if r.Role == RoleReasoning {
		st := ToolStatusDone
		if rowStreamingValue(r, reactive) {
			st = ToolStatusRunning
		}
		return []ToolBlock{{
			ID:         r.ID + "-reasoning",
			Kind:       "thinking",
			Name:       "thinking",
			Output:     strings.TrimSpace(rowTextValue(r, reactive)),
			Status:     st,
			DurationMs: r.DurationMs,
		}}
	}
	tools := rowToolsValue(r, reactive)
	if len(tools) > 0 {
		return tools
	}
	if txt := strings.TrimSpace(rowTextValue(r, reactive)); txt != "" {
		return []ToolBlock{{
			ID:      r.ID + "-tool",
			Kind:    "tool",
			Name:    "tool",
			Summary: txt,
			Status:  ToolStatusDone,
		}}
	}
	return nil
}

// ComputeCrossRowWorkRuns collapses consecutive foldable RoleReasoning/RoleTool
// rows sharing a turn into one compact work-run summary row.
func ComputeCrossRowWorkRuns(
	rows []*MessageRow,
	foldedByTurn map[string]bool,
	reactive bool,
) WorkRunResult {
	out := WorkRunResult{
		HiddenRowIDs: make(map[string]bool),
		RunsByAnchor: make(map[string]WorkRunGroup),
		RunByRowID:   make(map[string]string),
	}
	if len(rows) < 2 {
		return out
	}

	var runRows []*MessageRow
	runTurnID := ""
	flush := func() {
		if len(runRows) >= 2 {
			anchor := runRows[0]
			runKey := "workrun:" + anchor.ID
			blocks := make([]ToolBlock, 0, len(runRows))
			for i, rr := range runRows {
				out.RunByRowID[rr.ID] = runKey
				if i > 0 {
					out.HiddenRowIDs[rr.ID] = true
				}
				blocks = append(blocks, collectWorkRowBlocks(rr, reactive)...)
			}
			out.RunsByAnchor[anchor.ID] = WorkRunGroup{
				RunKey:      runKey,
				TurnID:      runTurnID,
				AnchorRowID: anchor.ID,
				Rows:        append([]*MessageRow(nil), runRows...),
				Blocks:      blocks,
			}
		}
		runRows = runRows[:0]
		runTurnID = ""
	}

	for _, r := range rows {
		if r == nil || foldedByTurn[r.ID] {
			continue
		}
		if !isFoldableCrossRowWork(r, reactive) {
			flush()
			continue
		}
		if len(runRows) > 0 && r.TurnID != runTurnID {
			flush()
		}
		if len(runRows) == 0 {
			runTurnID = r.TurnID
		}
		runRows = append(runRows, r)
	}
	flush()
	return out
}

// TurnFoldInfo describes the Layer 2 disclosure anchor for a settled turn.
type TurnFoldInfo struct {
	TurnID      string
	AnchorRowID string
	HiddenCount int
	Summary     *TurnSummary
}

type TurnFoldResult struct {
	FoldedRowIDs    map[string]bool
	AnchorsByRow    map[string]TurnFoldInfo
	WorkRuns        WorkRunResult
	ActionHolderIDs map[string]bool
}

// ComputeTurnFold applies Layer 2 settled-turn folding and Layer 1 cross-row
// work-run folding: in settled turns, intermediate work rows fold behind a
// "Worked for X" disclosure anchored at the start of the turn's visible work,
// while user messages, final answers, durable subagent/task rows, turn
// explanations, receipts, and failures remain visible.
func ComputeTurnFold(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
) TurnFoldResult {
	return computeTurnFoldReactive(rows, settled, expanded, false)
}

func computeTurnFoldReactive(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
	reactive bool,
) TurnFoldResult {
	res := TurnFoldResult{
		FoldedRowIDs:    make(map[string]bool),
		AnchorsByRow:    make(map[string]TurnFoldInfo),
		ActionHolderIDs: computeTurnActionHolders(rows, reactive),
	}
	if len(rows) == 0 {
		res.WorkRuns = ComputeCrossRowWorkRuns(nil, nil, reactive)
		return res
	}

	if len(settled) > 0 {
		answers := turnAnswerRows(rows, reactive)
		hiddenByTurn := make(map[string]int)
		summaryByTurn := make(map[string]*TurnSummary)

		for i, r := range rows {
			if r == nil || r.TurnID == "" || !settled[r.TurnID] {
				continue
			}
			if r.TurnSummary != nil {
				summaryByTurn[r.TurnID] = r.TurnSummary
			}
			if r.Role == RoleUser || r.OutlivesTurn || r.ExplainsTurn || r.HasReceipt || r.ReportsFailure {
				continue
			}
			if answers[i] {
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
			anchorID := ""
			for _, r := range rows {
				if r == nil || r.TurnID != turnID || r.Role == RoleUser || res.FoldedRowIDs[r.ID] {
					continue
				}
				anchorID = r.ID
				break
			}
			if anchorID == "" {
				for i := len(rows) - 1; i >= 0; i-- {
					if rows[i] != nil && rows[i].TurnID == turnID && rows[i].Role != RoleUser {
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
	}

	res.WorkRuns = ComputeCrossRowWorkRuns(rows, res.FoldedRowIDs, reactive)
	return res
}

func computeTurnActionHolders(rows []*MessageRow, reactive bool) map[string]bool {
	holders := make(map[string]bool)
	latestByTurn := make(map[string]string)
	for _, r := range rows {
		if r == nil || r.Role != RoleAssistant || r.ReportsFailure || r.NoticeKind != "" {
			continue
		}
		if !hasVisibleAssistantBody(r, reactive) {
			continue
		}
		if r.TurnID == "" {
			holders[r.ID] = true
			continue
		}
		latestByTurn[r.TurnID] = r.ID
	}
	for _, id := range latestByTurn {
		holders[id] = true
	}
	return holders
}

func turnAnswerRows(rows []*MessageRow, reactive bool) map[int]bool {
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
		if r.Role == RoleAssistant && !r.OutlivesTurn && !r.ExplainsTurn && hasVisibleAssistantBody(r, reactive) {
			latest[r.TurnID] = i
		}
		if r.ReportsFailure {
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

// VisibleRowIndex returns the index of messageID inside the Layer-2 folded
// visible row sequence, or -1 if absent or folded.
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

func visibleRowIndexWithRuns(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
	messageID string,
) int {
	fold := ComputeTurnFold(rows, settled, expanded)
	targetID := messageID
	if fold.WorkRuns.HiddenRowIDs[messageID] {
		if runKey, ok := fold.WorkRuns.RunByRowID[messageID]; ok {
			for anchorID, grp := range fold.WorkRuns.RunsByAnchor {
				if grp.RunKey == runKey {
					targetID = anchorID
					break
				}
			}
		}
	}
	vis := 0
	for _, r := range rows {
		if r == nil || fold.FoldedRowIDs[r.ID] || fold.WorkRuns.HiddenRowIDs[r.ID] {
			continue
		}
		if r.ID == targetID {
			return vis
		}
		vis++
	}
	return -1
}
