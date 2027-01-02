package chat

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/ui"
)

const (
	UserMessageMaxUnfoldedRunes               = 600
	UserMessageMaxUnfoldedLines               = 8
	UserMessageFoldedHeightPX         float32 = 176
	InlineDiffMaxHeightPX             float32 = config.ChatInlineDiffExpandMinPX
	ToolOutputMaxPreviewRunes                 = 4000
	ToolOutputMaxHeightPX             float32 = config.ChatToolOutputExpandMinPX
	WorkRunLiveMaxHeightPX            float32 = config.ChatStepsExpandMinPX
	ReasoningLiveMaxHeightPX          float32 = 148
	ReasoningMaxHeightPX              float32 = config.ChatThinkingExpandMinPX
	DetailsDisclosureMaxHeightPX      float32 = 200
	InlineDiffLargeMaxHeightPX        float32 = config.ChatInlineDiffExpandDefaultPX
	ToolOutputLargeMaxHeightPX        float32 = config.ChatToolOutputExpandDefaultPX
	WorkRunLiveLargeMaxHeightPX       float32 = config.ChatStepsExpandDefaultPX
	ReasoningLiveLargeMaxHeightPX     float32 = 320
	ReasoningLargeMaxHeightPX         float32 = config.ChatThinkingExpandMaxPX
	DetailsDisclosureLargeMaxHeightPX float32 = 640
)

type ExpandHeightLimits struct {
	WorkRunLive       float32
	ToolOutput        float32
	InlineDiff        float32
	ReasoningLive     float32
	Reasoning         float32
	DetailsDisclosure float32
}

func lerpExpandPX(val, minIn, maxIn int, minOut, maxOut float32) float32 {
	if maxIn <= minIn {
		return maxOut
	}
	t := min(max(float32(val-minIn)/float32(maxIn-minIn), 0), 1)
	return float32(math.Round(float64(minOut + t*(maxOut-minOut))))
}

func ExpandHeightLimitsFor(h ExpandHeights) ExpandHeightLimits {
	norm := NormalizeExpandHeights(h)
	lim := ExpandHeightLimits{}
	if px, full := config.ResolveChatExpandHeightPX(string(norm.Steps), config.ChatStepsExpandSpec); !full {
		lim.WorkRunLive = float32(px)
	}
	thinkPX, _ := config.ResolveChatExpandHeightPX(string(norm.Thinking), config.ChatThinkingExpandSpec)
	lim.Reasoning = float32(thinkPX)
	lim.ReasoningLive = lerpExpandPX(
		thinkPX, config.ChatThinkingExpandMinPX, config.ChatThinkingExpandMaxPX,
		ReasoningLiveMaxHeightPX, ReasoningLiveLargeMaxHeightPX,
	)
	if px, full := config.ResolveChatExpandHeightPX(string(norm.ToolOutput), config.ChatToolOutputExpandSpec); !full {
		lim.ToolOutput = float32(px)
		lim.DetailsDisclosure = lerpExpandPX(
			px, config.ChatToolOutputExpandMinPX, config.ChatToolOutputExpandMaxPX,
			DetailsDisclosureMaxHeightPX, DetailsDisclosureLargeMaxHeightPX,
		)
	}
	diffPX, _ := config.ResolveChatExpandHeightPX(string(norm.InlineDiff), config.ChatInlineDiffExpandSpec)
	lim.InlineDiff = float32(diffPX)
	return lim
}

func ShouldFoldUserMessage(text string) bool {
	if utf8.RuneCountInString(text) > UserMessageMaxUnfoldedRunes {
		return true
	}
	return strings.Count(text, "\n")+1 > UserMessageMaxUnfoldedLines
}

type ToolSegment struct {
	RunKey  string
	Summary string
	Grouped bool
	Blocks  []ToolBlock
}

// IsToolBlockFoldable reports whether b may join a Layer 1 ToolRun group.
// Active thinking, questions, subagents, background tasks, viewed images, and receipts never fold.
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

func normalizeToolBaseName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(lower, "run ") {
		lower = strings.TrimSpace(lower[4:])
	}
	return lower
}

func stripToolNamespace(name string) string {
	base := normalizeToolBaseName(name)
	if idx := strings.LastIndex(base, "__"); idx >= 0 && idx+2 < len(base) {
		base = base[idx+2:]
	}
	if idx := strings.LastIndexByte(base, ':'); idx >= 0 && idx+1 < len(base) {
		base = base[idx+1:]
	}
	return strings.TrimSpace(base)
}

func isSwarmStepToolName(name string) bool {
	base := stripToolNamespace(name)
	switch base {
	case "swarm", "swarm_status", "swarm_models", "swarm_wait", "read_board", "post_message":
		return true
	case "swarm_add", "swarm_kill":
		return false
	default:
		return strings.HasPrefix(base, "swarm_")
	}
}

func isWaitToolName(name string) bool {
	switch stripToolNamespace(name) {
	case "swarm_wait", "wait_agent", "wait_subagent", "subagents_wait":
		return true
	default:
		return false
	}
}

func isSwarmStatusBlock(b ToolBlock) bool {
	base := stripToolNamespace(b.Name)
	if base == "swarm_status" {
		return true
	}
	if base == "swarm" {
		sum := strings.ToLower(strings.TrimSpace(b.Summary))
		return sum == "status" || sum == "swarm status"
	}
	return false
}

func isTodoReadToolName(name string) bool {
	switch normalizeToolBaseName(name) {
	case "todoread", "todo_read", "tasklist", "task_list":
		return true
	default:
		return false
	}
}

func isTodoListToolName(name string) bool {
	switch normalizeToolBaseName(name) {
	case "update_steps", "todowrite", "todo_write", "update_plan", "todo_list",
		"todoread", "todo_read", "taskcreate", "task_create",
		"taskupdate", "task_update", "tasklist", "task_list":
		return true
	default:
		return false
	}
}

func isBackgroundTaskManagerToolName(name string) bool {
	switch normalizeToolBaseName(name) {
	case "manage_task", "managetask":
		return true
	default:
		return false
	}
}

func isWorkflowToolName(name string) bool {
	switch stripToolNamespace(name) {
	case "run_workflow", "runworkflow":
		return true
	default:
		return false
	}
}

func IsAskQuestionToolName(name string) bool {
	switch stripToolNamespace(name) {
	case "ask_question", "askuserquestion", "ask_user_question",
		"request_user_input", "requestuserinput",
		"elicitation/create", "elicitation":
		return true
	default:
		return false
	}
}

func toolBlockIcon(b ToolBlock) string {
	if b.Status == ToolStatusFailed {
		return icons.AlertTriangle
	}
	if isSubagentBlock(b) {
		return icons.SubagentSpawn
	}
	if isReasoningBlock(b) {
		return icons.Lightbulb
	}
	if strings.TrimSpace(b.ViewedImage) != "" {
		return icons.Image
	}
	if strings.TrimSpace(b.TodoStepsJSON) != "" || isTodoListToolName(b.Name) {
		return icons.TodoList
	}
	if isBackgroundTaskManagerToolName(b.Name) {
		return icons.Terminal
	}
	if isWorkflowToolName(b.Name) {
		return icons.Agent
	}
	if isSwarmStepToolName(b.Name) {
		return icons.SwarmView
	}
	if isMCPToolBlock(b) {
		return icons.StepMCP
	}
	if IsAskQuestionToolName(b.Name) {
		return icons.ShieldQuestion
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
		return icons.StepEdit
	case strings.Contains(lower, "read") || strings.Contains(lower, "view") ||
		strings.Contains(lower, "cat") || strings.Contains(lower, "open"):
		if _, ok := skillReadInfo(b, ""); ok {
			return icons.Skill
		}
		return icons.StepRead
	case lower == "skill" || strings.Contains(lower, "skill"):
		return icons.Skill
	case strings.Contains(lower, "search") || strings.Contains(lower, "grep") ||
		strings.Contains(lower, "find") || strings.Contains(lower, "glob") ||
		strings.Contains(lower, "list"):
		return icons.Search
	case strings.Contains(lower, "web") || strings.Contains(lower, "fetch") ||
		strings.Contains(lower, "http") || strings.Contains(lower, "url") ||
		strings.Contains(lower, "browse"):
		return icons.Globe
	case strings.Contains(lower, "spawn_subagent") || strings.Contains(lower, "swarm_add"):
		return icons.SubagentSpawn
	case strings.Contains(lower, "kill_subagent") || strings.Contains(lower, "swarm_kill") ||
		strings.Contains(lower, "close_agent") || strings.Contains(lower, "closeagent") ||
		strings.Contains(lower, "kill_agent") || strings.Contains(lower, "interrupt_agent") ||
		strings.Contains(lower, "stop_agent") || strings.Contains(lower, "terminate_agent") ||
		strings.Contains(lower, "shutdown_agent") || strings.Contains(lower, "subagent_kill") ||
		strings.Contains(lower, "task_stop") || strings.Contains(lower, "taskstop") ||
		strings.Contains(lower, "team_delete") || strings.Contains(lower, "teamdelete"):
		return icons.SubagentKill
	case strings.Contains(lower, "swarm"):
		return icons.SwarmView
	case strings.Contains(lower, "subagent") ||
		strings.Contains(lower, "wait_agent") || strings.Contains(lower, "list_agents") ||
		strings.Contains(lower, "send_input"):
		return icons.Agent
	case strings.Contains(lower, "todo") || strings.Contains(lower, "plan"):
		return icons.TodoList
	case strings.Contains(lower, "check"):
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
		ic := toolBlockIcon(ToolBlock{
			Kind:          b.Kind,
			Name:          b.Name,
			Path:          b.Path,
			Summary:       b.Summary,
			Output:        b.Output,
			ViewedImage:   b.ViewedImage,
			TodoStepsJSON: b.TodoStepsJSON,
		})
		counts[ic]++
		if counts[ic] > bestCount {
			bestCount = counts[ic]
			bestIcon = ic
		}
	}
	return failed, interrupted, live, bestIcon
}

// GroupToolBlocks collapses adjacent runs of >=2 foldable blocks into ToolRun segments in order.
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
			RunKey:  rowID + ":blk:" + b.ID,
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

func ToolVerb(name string, status ToolStatus) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	base := stripToolNamespace(name)
	live := status == ToolStatusRunning
	switch {
	case isTodoReadToolName(name):
		return pickVerb(live, "Reading tasks", "Read tasks")
	case isTodoListToolName(name):
		return pickVerb(live, "Updating tasks", "Updated tasks")
	case isBackgroundTaskManagerToolName(name):
		return pickVerb(live, "Checking task", "Task")
	case isWorkflowToolName(name):
		return pickVerb(live, "Running workflow", "Ran workflow")
	case IsMCPToolName(name):
		return pickVerb(live, "Running MCP", "Ran MCP")
	case IsAskQuestionToolName(name):
		return pickVerb(live, "Asking", "Asked")
	case base == "swarm_status":
		return pickVerb(live, "Getting swarm status", "Got swarm status")
	case base == "read_board":
		return pickVerb(live, "Reading board", "Read board")
	case base == "post_message":
		return pickVerb(live, "Posting to board", "Posted to board")
	case base == "swarm_wait":
		return pickVerb(live, "Waiting on swarm", "Waited on swarm")
	case base == "skill":
		return pickVerb(live, "Reading SKILL", "Read SKILL")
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
	case lower == "spawn_subagent" || lower == "swarm_add":
		return pickVerb(live, "Spawning subagent", "Spawned subagent")
	case lower == "kill_subagent" || lower == "swarm_kill" || lower == "kill_agent" ||
		lower == "close_agent" || lower == "closeagent" || lower == "interrupt_agent" ||
		lower == "interruptagent" || lower == "stop_agent" || lower == "terminate_agent" ||
		lower == "shutdown_agent" || lower == "subagent_kill" ||
		lower == "task_stop" || lower == "taskstop" || lower == "team_delete" || lower == "teamdelete":
		return pickVerb(live, "Killing subagent", "Killed subagent")
	case lower == "thinking" || lower == "reasoning":
		return pickVerb(live, "Thinking", "Thought")
	default:
		return pickVerb(live, "Running", "Ran")
	}
}

func SummarizeToolRun(blocks []ToolBlock) string {
	return localizedSummarizeToolRun(kit.Tokens{}, blocks)
}

var toolVerbKeys = map[string]i18n.Key{
	"Reading":              i18n.KeyChatVerbReading,
	"Read":                 i18n.KeyChatVerbRead,
	"Reading SKILL":        i18n.KeyChatVerbReadingSkill,
	"Read SKILL":           i18n.KeyChatVerbReadSkill,
	"Getting swarm status": i18n.KeyChatVerbGettingSwarmStatus,
	"Got swarm status":     i18n.KeyChatVerbGotSwarmStatus,
	"Reading board":        i18n.KeyChatVerbReadingBoard,
	"Read board":           i18n.KeyChatVerbReadBoard,
	"Posting to board":     i18n.KeyChatVerbPostingBoard,
	"Posted to board":      i18n.KeyChatVerbPostedBoard,
	"Waiting on swarm":     i18n.KeyChatVerbWaitingSwarm,
	"Waited on swarm":      i18n.KeyChatVerbWaitedSwarm,
	"Asking":               i18n.KeyChatVerbAsking,
	"Asked":                i18n.KeyChatVerbAsked,
	"Editing":              i18n.KeyChatVerbEditing,
	"Edited":               i18n.KeyChatVerbEdited,
	"Searching":            i18n.KeyChatVerbSearching,
	"Searched":             i18n.KeyChatVerbSearched,
	"Fetching":             i18n.KeyChatVerbFetching,
	"Fetched":              i18n.KeyChatVerbFetched,
	"Running":              i18n.KeyChatVerbRunning,
	"Ran":                  i18n.KeyChatVerbRan,
	"Running MCP":          i18n.KeyChatVerbRunningMCP,
	"Ran MCP":              i18n.KeyChatVerbRanMCP,
	"Running workflow":     i18n.KeyChatVerbRunningWorkflow,
	"Ran workflow":         i18n.KeyChatVerbRanWorkflow,
	"Spawning subagent":    i18n.KeyChatVerbSpawningSubagent,
	"Spawned subagent":     i18n.KeyChatVerbSpawnedSubagent,
	"Killing subagent":     i18n.KeyChatVerbKillingSubagent,
	"Killed subagent":      i18n.KeyChatVerbKilledSubagent,
	"Updating tasks":       i18n.KeyChatVerbUpdatingTasks,
	"Updated tasks":        i18n.KeyChatVerbUpdatedTasks,
	"Reading tasks":        i18n.KeyChatVerbReadingTasks,
	"Read tasks":           i18n.KeyChatVerbReadTasks,
	"Checking task":        i18n.KeyChatVerbCheckingTask,
	"Task":                 i18n.KeyChatVerbTask,
	"Thinking":             i18n.KeyChatThinking,
	"Thought":              i18n.KeyChatThought,
}

func localizedVerbString(t kit.Tokens, verb string) string {
	if key, ok := toolVerbKeys[verb]; ok {
		return t.T(key)
	}
	return verb
}

func resolveToolStepVerbAndTarget(t kit.Tokens, b ToolBlock, status ToolStatus) (verb, dispVerb, target string, useFileLink bool) {
	if isSwarmStatusBlock(b) {
		verb = pickVerb(status == ToolStatusRunning, "Getting swarm status", "Got swarm status")
		return verb, localizedVerbString(t, verb), "", false
	}
	if isMCPToolBlock(b) {
		verb = pickVerb(status == ToolStatusRunning, "Running MCP", "Ran MCP")
		dispVerb = localizedVerbString(t, verb)
		mcpName := mcpBlockDisplayName(b)
		argSum := mcpBlockArgSummary(b, mcpName)
		target = strings.TrimSpace(mcpName + " " + argSum)
		return verb, dispVerb, target, false
	}
	if IsAskQuestionToolName(b.Name) {
		verb = pickVerb(status == ToolStatusRunning, "Asking", "Asked")
		dispVerb = localizedVerbString(t, verb)
		qTarget, qDetail := askQuestionStepTargetParts(t, b, verb, dispVerb)
		target = strings.TrimSpace(qTarget + " " + qDetail)
		return verb, dispVerb, target, false
	}
	verb = ToolVerb(b.Name, status)
	dispVerb = localizedVerbString(t, verb)
	target, useFileLink = formatToolTarget(verb, dispVerb, b)
	if _, ok := skillReadInfo(b, target); ok {
		verb = pickVerb(status == ToolStatusRunning, "Reading SKILL", "Read SKILL")
		dispVerb = localizedVerbString(t, verb)
	}
	return verb, dispVerb, target, useFileLink
}

func localizedToolRunStatsSummary(t kit.Tokens, blocks []ToolBlock) string {
	if len(blocks) == 0 {
		return ""
	}
	var reads, edits, searches, runs, asks, thoughts, fetches, other int
	for _, b := range blocks {
		if isReasoningBlock(b) {
			thoughts++
			continue
		}
		if isMCPToolBlock(b) {
			other++
			continue
		}
		switch ToolVerb(b.Name, ToolStatusDone) {
		case "Read":
			reads++
		case "Edited":
			edits++
			if tr := parseThenRunBlock(b); tr.active && tr.status != "" && tr.status != "skipped" {
				runs++
			}
		case "Searched":
			searches++
		case "Fetched":
			fetches++
		case "Asked":
			asks++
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
	if asks > 0 {
		parts = append(parts, t.Plural(asks, i18n.KeyChatToolRunAskSingular, i18n.KeyChatToolRunAsks))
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
	return strings.Join(parts, " \u00b7 ")
}

func localizedSummarizeToolRun(t kit.Tokens, blocks []ToolBlock) string {
	stats := localizedToolRunStatsSummary(t, blocks)
	if stats == "" {
		return ""
	}
	for _, b := range blocks {
		if b.Status == ToolStatusRunning {
			return t.T(i18n.KeyChatToolRunLivePrefix) + stats
		}
	}
	return stats
}

type stepGroupHeaderSpec struct {
	failed      int
	interrupted int
	live        bool
	primaryIcon string
	liveLabel   string
	stats       string
}

func formatLiveStepStatus(t kit.Tokens, b ToolBlock) (label, icon string) {
	if isReasoningBlock(b) {
		return t.T(i18n.KeyChatThinking), icons.Lightbulb
	}
	if tr := parseThenRunBlock(b); tr.active && tr.status == "running" && tr.command != "" {
		return strings.TrimSpace(t.T(i18n.KeyChatVerbRunning) + " " + tr.command), icons.Terminal
	}
	_, dispVerb, target, useFileLink := resolveToolStepVerbAndTarget(t, b, ToolStatusRunning)
	target = displayToolStepTarget(b, target, useFileLink)
	ic := toolBlockIcon(b)
	if target != "" {
		return strings.TrimSpace(dispVerb + " " + target), ic
	}
	return dispVerb, ic
}

func resolveStepGroupHeader(t kit.Tokens, blocks []ToolBlock, groupLive bool) stepGroupHeaderSpec {
	failed, interrupted, anyRunning, primaryIcon := toolRunStats(blocks)
	live := groupLive || anyRunning
	stats := localizedToolRunStatsSummary(t, blocks)
	liveLabel := ""
	if live {
		for i := len(blocks) - 1; i >= 0; i-- {
			b := blocks[i]
			if b.Status == ToolStatusRunning || b.ActiveThinking {
				liveLabel, primaryIcon = formatLiveStepStatus(t, b)
				break
			}
		}
		if liveLabel == "" {
			liveLabel = t.T(i18n.KeyChatWorkingShort)
		}
	}
	return stepGroupHeaderSpec{
		failed:      failed,
		interrupted: interrupted,
		live:        live,
		primaryIcon: primaryIcon,
		liveLabel:   liveLabel,
		stats:       stats,
	}
}

func workRunStartTime(rows []*MessageRow, fallback time.Time) time.Time {
	var earliest time.Time
	for _, r := range rows {
		if r == nil || r.CreatedAt.IsZero() {
			continue
		}
		if earliest.IsZero() || r.CreatedAt.Before(earliest) {
			earliest = r.CreatedAt
		}
	}
	if !earliest.IsZero() {
		return earliest
	}
	return fallback
}

func workRunHistoricalDurationMs(rows []*MessageRow, blocks []ToolBlock) int64 {
	var earliest, latest time.Time
	var rowSumMs int64
	for _, r := range rows {
		if r == nil {
			continue
		}
		if !r.CreatedAt.IsZero() && (earliest.IsZero() || r.CreatedAt.Before(earliest)) {
			earliest = r.CreatedAt
		}
		end := r.CompletedAt
		if end.IsZero() && !r.CreatedAt.IsZero() && r.DurationMs > 0 {
			end = r.CreatedAt.Add(time.Duration(r.DurationMs) * time.Millisecond)
		}
		if !end.IsZero() && (latest.IsZero() || end.After(latest)) {
			latest = end
		}
		if r.DurationMs > 0 {
			rowSumMs += r.DurationMs
		}
	}
	if !earliest.IsZero() && !latest.IsZero() && latest.After(earliest) {
		if wallMs := latest.Sub(earliest).Milliseconds(); wallMs > 0 {
			return wallMs
		}
	}
	var blkSumMs int64
	for _, b := range blocks {
		if b.DurationMs > 0 {
			blkSumMs += b.DurationMs
		}
	}
	if blkSumMs > rowSumMs {
		return blkSumMs
	}
	return rowSumMs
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

func hasNonWhitespace(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf {
			return strings.TrimSpace(s[i:]) != ""
		}
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' && b != '\v' && b != '\f' {
			return true
		}
	}
	return false
}

type rowToolPresence uint8

const (
	rowToolsNone rowToolPresence = iota
	rowToolsAllFoldable
	rowToolsHasUnfoldable
)

func classifyRowToolPresence(tools []ToolBlock) rowToolPresence {
	if len(tools) == 0 {
		return rowToolsNone
	}
	for _, blk := range tools {
		if !IsToolBlockFoldable(blk) {
			return rowToolsHasUnfoldable
		}
	}
	return rowToolsAllFoldable
}

func rowHasTextReactive(r *MessageRow, reactive bool) bool {
	if r == nil || r.Text == nil {
		return false
	}
	if !reactive {
		return hasNonWhitespace(r.Text.Peek())
	}
	return ui.NewMemo(func() bool {
		return hasNonWhitespace(r.Text.Get())
	}).Get()
}

func rowHasOpenUIReactive(r *MessageRow, reactive bool) bool {
	if r == nil || r.OpenUISource == nil {
		return false
	}
	if !reactive {
		return hasNonWhitespace(r.OpenUISource.Peek())
	}
	return ui.NewMemo(func() bool {
		return hasNonWhitespace(r.OpenUISource.Get())
	}).Get()
}

func rowToolPresenceReactive(r *MessageRow, reactive bool) rowToolPresence {
	if r == nil || r.Tools == nil {
		return rowToolsNone
	}
	if !reactive {
		return classifyRowToolPresence(r.Tools.Peek())
	}
	return ui.NewMemo(func() rowToolPresence {
		return classifyRowToolPresence(r.Tools.Get())
	}).Get()
}

type rowFoldSnap struct {
	hasTextDone   bool
	hasText       bool
	hasOpenUIDone bool
	hasOpenUI     bool
	toolPresDone  bool
	toolPres      rowToolPresence
	streamingDone bool
	streaming     bool
}

type rowFoldCache struct {
	reactive bool
	snaps    []rowFoldSnap
}

func newRowFoldCache(reactive bool, n int) *rowFoldCache {
	return &rowFoldCache{
		reactive: reactive,
		snaps:    make([]rowFoldSnap, n),
	}
}

func (c *rowFoldCache) entryAt(idx int) *rowFoldSnap {
	if c == nil || idx < 0 || idx >= len(c.snaps) {
		return nil
	}
	return &c.snaps[idx]
}

func (c *rowFoldCache) hasText(idx int, r *MessageRow) bool {
	if r == nil {
		return false
	}
	s := c.entryAt(idx)
	if s == nil {
		return rowHasTextReactive(r, false)
	}
	if !s.hasTextDone {
		s.hasText = rowHasTextReactive(r, c.reactive)
		s.hasTextDone = true
	}
	return s.hasText
}

func (c *rowFoldCache) hasOpenUI(idx int, r *MessageRow) bool {
	if r == nil {
		return false
	}
	s := c.entryAt(idx)
	if s == nil {
		return rowHasOpenUIReactive(r, false)
	}
	if !s.hasOpenUIDone {
		s.hasOpenUI = rowHasOpenUIReactive(r, c.reactive)
		s.hasOpenUIDone = true
	}
	return s.hasOpenUI
}

func (c *rowFoldCache) toolPresence(idx int, r *MessageRow) rowToolPresence {
	if r == nil {
		return rowToolsNone
	}
	s := c.entryAt(idx)
	if s == nil {
		return rowToolPresenceReactive(r, false)
	}
	if !s.toolPresDone {
		s.toolPres = rowToolPresenceReactive(r, c.reactive)
		s.toolPresDone = true
	}
	return s.toolPres
}

func (c *rowFoldCache) streaming(idx int, r *MessageRow) bool {
	if r == nil {
		return false
	}
	s := c.entryAt(idx)
	if s == nil {
		return rowStreamingValue(r, false)
	}
	if !s.streamingDone {
		s.streaming = rowStreamingValue(r, c.reactive)
		s.streamingDone = true
	}
	return s.streaming
}

func (c *rowFoldCache) hasVisibleBody(idx int, r *MessageRow) bool {
	if r == nil {
		return false
	}
	if c.hasText(idx, r) || c.hasOpenUI(idx, r) || len(r.Attachments) > 0 {
		return true
	}
	return r.DeclarativeHost != nil && r.DeclarativeViewID != ""
}

func hasVisibleAssistantBody(r *MessageRow, reactive bool) bool {
	if r == nil {
		return false
	}
	if rowHasTextReactive(r, reactive) {
		return true
	}
	if rowHasOpenUIReactive(r, reactive) {
		return true
	}
	if len(r.Attachments) > 0 {
		return true
	}
	return r.DeclarativeHost != nil && r.DeclarativeViewID != ""
}

func isActivityRowReactive(row *MessageRow, reactive bool) bool {
	if row == nil {
		return false
	}
	if row.Role == RoleTool || row.Role == RoleReasoning {
		return true
	}
	return row.Role == RoleAssistant && !hasVisibleAssistantBody(row, reactive) && rowToolPresenceReactive(row, reactive) != rowToolsNone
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

type WorkRunGroup struct {
	RunKey            string
	TurnID            string
	AnchorRowID       string
	Rows              []*MessageRow
	Blocks            []ToolBlock
	HasFollowingReply bool
	IsLatestTurn      bool
}

type WorkRunResult struct {
	HiddenRowIDs map[string]bool
	RunsByAnchor map[string]WorkRunGroup
	RunByRowID   map[string]string
}

func isFoldableCrossRowWorkCached(idx int, r *MessageRow, cache *rowFoldCache) bool {
	if r == nil || r.NoticeKind != "" || r.OutlivesTurn || r.ExplainsTurn ||
		r.ReportsFailure || r.HasReceipt || r.Receipt != nil || r.TurnSummary != nil {
		return false
	}
	switch r.Role {
	case RoleReasoning:
		return cache.streaming(idx, r) || cache.hasText(idx, r)
	case RoleTool:
		switch cache.toolPresence(idx, r) {
		case rowToolsNone:
			return cache.hasText(idx, r)
		case rowToolsAllFoldable:
			return true
		default:
			return false
		}
	case RoleAssistant:
		if cache.hasVisibleBody(idx, r) {
			return false
		}
		return cache.toolPresence(idx, r) == rowToolsAllFoldable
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

func collectWorkRunSummaryBlocks(rows []*MessageRow, reactive bool) []ToolBlock {
	if len(rows) == 0 {
		return nil
	}
	blocks := make([]ToolBlock, 0, len(rows))
	for _, r := range rows {
		if r == nil {
			continue
		}
		if r.Role == RoleReasoning {
			st := ToolStatusDone
			if rowStreamingValue(r, reactive) {
				st = ToolStatusRunning
			}
			blocks = append(blocks, ToolBlock{
				ID:         r.ID + "-reasoning",
				Kind:       "thinking",
				Name:       "thinking",
				Status:     st,
				DurationMs: r.DurationMs,
			})
			continue
		}
		tools := rowToolsValue(r, reactive)
		if len(tools) > 0 {
			blocks = append(blocks, tools...)
			continue
		}
		if rowHasTextReactive(r, reactive) {
			blocks = append(blocks, ToolBlock{
				ID:     r.ID + "-tool",
				Kind:   "tool",
				Name:   "tool",
				Status: ToolStatusDone,
			})
		}
	}
	return blocks
}

func isWorkRunClosingNotice(kind string) bool {
	k := strings.TrimSpace(kind)
	return strings.EqualFold(k, "compaction") || strings.EqualFold(k, "cleared") || strings.EqualFold(k, "forked")
}

func isWorkRunClosingRow(r *MessageRow, reactive bool) bool {
	return r != nil && ((r.Role == RoleAssistant && hasVisibleAssistantBody(r, reactive)) || isWorkRunClosingNotice(r.NoticeKind))
}

func isWorkRunClosingRowCached(idx int, r *MessageRow, cache *rowFoldCache) bool {
	return r != nil && ((r.Role == RoleAssistant && cache.hasVisibleBody(idx, r)) || isWorkRunClosingNotice(r.NoticeKind))
}

// ComputeCrossRowWorkRuns collapses consecutive foldable reasoning/tool rows in a turn.
func ComputeCrossRowWorkRuns(
	rows []*MessageRow,
	foldedByTurn map[string]bool,
	reactive bool,
) WorkRunResult {
	return computeCrossRowWorkRunsCached(rows, foldedByTurn, newRowFoldCache(reactive, len(rows)))
}

func computeCrossRowWorkRunsCached(
	rows []*MessageRow,
	foldedByTurn map[string]bool,
	cache *rowFoldCache,
) WorkRunResult {
	var out WorkRunResult
	if len(rows) < 2 {
		return out
	}

	var runRows []*MessageRow
	runTurnID := ""
	runEndIdx := -1
	flush := func() {
		if len(runRows) >= 2 {
			if out.HiddenRowIDs == nil {
				out.HiddenRowIDs = make(map[string]bool)
				out.RunsByAnchor = make(map[string]WorkRunGroup)
				out.RunByRowID = make(map[string]string)
			}
			anchor := runRows[0]
			runKey := "workrun:" + anchor.ID
			var blocks []ToolBlock
			if !cache.reactive {
				blocks = make([]ToolBlock, 0, len(runRows))
			}
			for i, rr := range runRows {
				out.RunByRowID[rr.ID] = runKey
				if i > 0 {
					out.HiddenRowIDs[rr.ID] = true
				}
				if !cache.reactive {
					blocks = append(blocks, collectWorkRowBlocks(rr, false)...)
				}
			}
			hasReply := false
			isLatestTurn := true
			for j := runEndIdx + 1; j < len(rows); j++ {
				nxt := rows[j]
				if nxt == nil {
					continue
				}
				if nxt.Role == RoleUser {
					isLatestTurn = false
					break
				}
				if runTurnID != "" && nxt.TurnID != "" && nxt.TurnID != runTurnID {
					isLatestTurn = false
					break
				}
				if isWorkRunClosingRowCached(j, nxt, cache) {
					hasReply = true
				}
			}
			out.RunsByAnchor[anchor.ID] = WorkRunGroup{
				RunKey:            runKey,
				TurnID:            runTurnID,
				AnchorRowID:       anchor.ID,
				Rows:              append([]*MessageRow(nil), runRows...),
				Blocks:            blocks,
				HasFollowingReply: hasReply,
				IsLatestTurn:      isLatestTurn,
			}
		}
		runRows = runRows[:0]
		runTurnID = ""
		runEndIdx = -1
	}

	for i, r := range rows {
		if r == nil || foldedByTurn[r.ID] {
			continue
		}
		if !isFoldableCrossRowWorkCached(i, r, cache) {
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
		runEndIdx = i
	}
	flush()
	return out
}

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

// ComputeTurnFold folds intermediate settled-turn work behind a turn disclosure while keeping
// user messages, final answers, durable subagent/task rows, explanations, receipts, and failures visible.
func ComputeTurnFold(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
) TurnFoldResult {
	return computeTurnFoldReactive(rows, settled, expanded, false)
}

type turnFoldAccum struct {
	turnID       string
	hidden       int
	summary      *TurnSummary
	firstVisible string
	lastNonUser  string
}

func computeTurnFoldReactive(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
	reactive bool,
) TurnFoldResult {
	cache := newRowFoldCache(reactive, len(rows))
	res := TurnFoldResult{
		ActionHolderIDs: computeTurnActionHoldersCached(rows, cache),
	}
	if len(rows) == 0 {
		return res
	}

	if len(settled) > 0 {
		answers := turnAnswerRowsCached(rows, cache)
		turnIdx := make(map[string]int, len(settled))
		accums := make([]turnFoldAccum, 0, len(settled))
		getAccum := func(turnID string) *turnFoldAccum {
			if idx, ok := turnIdx[turnID]; ok {
				return &accums[idx]
			}
			idx := len(accums)
			turnIdx[turnID] = idx
			accums = append(accums, turnFoldAccum{turnID: turnID})
			return &accums[idx]
		}

		for i, r := range rows {
			if r == nil || r.TurnID == "" || !settled[r.TurnID] {
				continue
			}
			if reactive && r.turnSummaryRev != nil {
				_ = r.turnSummaryRev.Get()
			}
			acc := getAccum(r.TurnID)
			if r.TurnSummary != nil {
				acc.summary = r.TurnSummary
			}
			if r.Role != RoleUser {
				acc.lastNonUser = r.ID
			}
			isKept := r.Role == RoleUser || r.NoticeKind != "" || r.OutlivesTurn ||
				r.ExplainsTurn || r.HasReceipt || r.ReportsFailure || answers[i]
			if isKept {
				if r.Role != RoleUser && acc.firstVisible == "" {
					acc.firstVisible = r.ID
				}
				continue
			}
			acc.hidden++
			if !expanded[r.TurnID] {
				if res.FoldedRowIDs == nil {
					res.FoldedRowIDs = make(map[string]bool, len(settled))
				}
				res.FoldedRowIDs[r.ID] = true
			} else if acc.firstVisible == "" {
				acc.firstVisible = r.ID
			}
		}

		for i := range accums {
			acc := &accums[i]
			if acc.hidden == 0 {
				continue
			}
			anchorID := acc.firstVisible
			if anchorID == "" {
				anchorID = acc.lastNonUser
				if anchorID != "" {
					delete(res.FoldedRowIDs, anchorID)
				}
			}
			if anchorID == "" {
				continue
			}
			var summaryCopy *TurnSummary
			if acc.summary != nil {
				cp := *acc.summary
				summaryCopy = &cp
			}
			if res.AnchorsByRow == nil {
				res.AnchorsByRow = make(map[string]TurnFoldInfo, len(accums))
			}
			res.AnchorsByRow[anchorID] = TurnFoldInfo{
				TurnID:      acc.turnID,
				AnchorRowID: anchorID,
				HiddenCount: acc.hidden,
				Summary:     summaryCopy,
			}
		}
	}

	res.WorkRuns = computeCrossRowWorkRunsCached(rows, res.FoldedRowIDs, cache)
	return res
}

func computeTurnActionHoldersCached(rows []*MessageRow, cache *rowFoldCache) map[string]bool {
	if len(rows) == 0 {
		return nil
	}
	est := len(rows)/2 + 1
	holders := make(map[string]bool, est)
	latestByTurn := make(map[string]string, est)
	for i, r := range rows {
		if r == nil || r.Role != RoleAssistant || r.ReportsFailure || r.NoticeKind != "" {
			continue
		}
		if !cache.hasVisibleBody(i, r) {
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

func turnAnswerRowsCached(rows []*MessageRow, cache *rowFoldCache) []bool {
	answers := make([]bool, len(rows))
	latest := make(map[string]int, len(rows)/2+1)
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
		if r.Role == RoleAssistant && !r.OutlivesTurn && !r.ExplainsTurn && cache.hasVisibleBody(i, r) {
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

// VisibleRowIndex returns messageID's index in the Layer-2 folded sequence, or -1 if absent/folded.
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

func isTranscriptRowHidden(row *MessageRow, fold TurnFoldResult, reactive bool) bool {
	if row == nil || fold.FoldedRowIDs[row.ID] || fold.WorkRuns.HiddenRowIDs[row.ID] {
		return true
	}
	if row.Role == RoleReasoning && rowStreamingValue(row, reactive) &&
		!rowHasTextReactive(row, reactive) && rowToolPresenceReactive(row, reactive) == rowToolsNone {
		return true
	}
	return false
}

func visibleRowIndexWithRuns(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
	messageID string,
) int {
	idx, _ := visibleRowIndexAndCountWithRuns(rows, settled, expanded, messageID)
	return idx
}

func visibleRowIndexAndCountWithRuns(
	rows []*MessageRow,
	settled map[string]bool,
	expanded map[string]bool,
	messageID string,
) (int, int) {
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
	foundIdx := -1
	vis := 0
	for _, r := range rows {
		if isTranscriptRowHidden(r, fold, false) {
			continue
		}
		if r.ID == targetID && foundIdx < 0 {
			foundIdx = vis
		}
		vis++
	}
	return foundIdx, vis
}

func turnFoldInfoEqual(a, b *TurnFoldInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.TurnID != b.TurnID || a.AnchorRowID != b.AnchorRowID || a.HiddenCount != b.HiddenCount {
		return false
	}
	if a.Summary == nil || b.Summary == nil {
		return a.Summary == b.Summary
	}
	return a.Summary.Duration == b.Summary.Duration
}

func workRunGroupEqual(a, b *WorkRunGroup) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.RunKey == b.RunKey &&
		a.TurnID == b.TurnID &&
		a.AnchorRowID == b.AnchorRowID &&
		a.HasFollowingReply == b.HasFollowingReply &&
		a.IsLatestTurn == b.IsLatestTurn &&
		slices.Equal(a.Rows, b.Rows) &&
		slices.Equal(a.Blocks, b.Blocks)
}

func workRunResultEqual(a, b WorkRunResult) bool {
	if !maps.Equal(a.HiddenRowIDs, b.HiddenRowIDs) || !maps.Equal(a.RunByRowID, b.RunByRowID) {
		return false
	}
	return maps.EqualFunc(a.RunsByAnchor, b.RunsByAnchor, func(x, y WorkRunGroup) bool {
		return workRunGroupEqual(&x, &y)
	})
}

func turnFoldResultEqual(a, b TurnFoldResult) bool {
	if !maps.Equal(a.FoldedRowIDs, b.FoldedRowIDs) || !maps.Equal(a.ActionHolderIDs, b.ActionHolderIDs) {
		return false
	}
	if !maps.EqualFunc(a.AnchorsByRow, b.AnchorsByRow, func(x, y TurnFoldInfo) bool {
		return turnFoldInfoEqual(&x, &y)
	}) {
		return false
	}
	return workRunResultEqual(a.WorkRuns, b.WorkRuns)
}

func toolSegmentEqual(a, b *ToolSegment) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.RunKey == b.RunKey &&
		a.Summary == b.Summary &&
		a.Grouped == b.Grouped &&
		slices.Equal(a.Blocks, b.Blocks)
}

func toolSegmentsEqual(a, b []ToolSegment) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !toolSegmentEqual(&a[i], &b[i]) {
			return false
		}
	}
	return true
}

func toolBlockPtrEqual(a, b *ToolBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func diffFileSummaryPtrEqual(a, b *DiffFileSummary) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
