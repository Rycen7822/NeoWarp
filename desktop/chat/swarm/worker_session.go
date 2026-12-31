package swarm

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
)

// ToolBlockBuilder converts a paired swarm worker tool step into a main-chat ToolBlock.
type ToolBlockBuilder func(item swarmcore.WorkerStepItem, status chatui.ToolStatus) (chatui.ToolBlock, bool)

type projectedWorkerRow struct {
	id          string
	turnID      string
	role        chatui.Role
	text        string
	tools       []chatui.ToolBlock
	streaming   bool
	createdAt   time.Time
	hasToolResp bool
	callID      string
	rawItem     swarmcore.WorkerStepItem
}

func normalizeWorkerStepOrder(items []swarmcore.WorkerStepItem) []swarmcore.WorkerStepItem {
	if len(items) < 2 {
		return items
	}
	needsReorder := false
	for i := 0; i < len(items); {
		j := i + 1
		for j < len(items) && items[j].StepIndex == items[i].StepIndex {
			j++
		}
		if j-i > 1 {
			seenNonThink := false
			for k := i; k < j; k++ {
				if items[k].Kind == "thinking" {
					if seenNonThink {
						needsReorder = true
						break
					}
				} else {
					seenNonThink = true
				}
			}
			if needsReorder {
				break
			}
		}
		i = j
	}
	if !needsReorder {
		return items
	}
	out := slices.Clone(items)
	for i := 0; i < len(out); {
		j := i + 1
		for j < len(out) && out[j].StepIndex == out[i].StepIndex {
			j++
		}
		if j-i > 1 {
			var think, rest []swarmcore.WorkerStepItem
			for k := i; k < j; k++ {
				if out[k].Kind == "thinking" {
					think = append(think, out[k])
				} else {
					rest = append(rest, out[k])
				}
			}
			if len(think) > 0 && len(rest) > 0 {
				copy(out[i:], think)
				copy(out[i+len(think):], rest)
			}
		}
		i = j
	}
	return out
}

func makeWorkerRowID(workerKey, turnID string, seq int, suffix string) string {
	var b strings.Builder
	b.Grow(len(workerKey) + len(turnID) + len(suffix) + 12)
	b.WriteString("sw:")
	b.WriteString(workerKey)
	b.WriteByte(':')
	b.WriteString(turnID)
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(seq))
	b.WriteByte(':')
	b.WriteString(suffix)
	return b.String()
}

func projectWorkerTranscriptRows(
	workerKey string,
	items []swarmcore.WorkerStepItem,
	isActive bool,
	builder ToolBlockBuilder,
) ([]projectedWorkerRow, []string) {
	if len(items) == 0 {
		return nil, nil
	}
	if builder == nil {
		builder = defaultSwarmToolBlock
	}
	ordered := normalizeWorkerStepOrder(items)

	turnNum := 1
	seqInTurn := 0
	turnHadAssistant := false
	rows := make([]projectedWorkerRow, 0, len(ordered))
	var pendingTools []int
	pendingByCallID := make(map[string]int, 8)
	var turnOrder []string
	curTurnID := ""

	currentTurnID := func() string {
		if curTurnID == "" {
			curTurnID = "swarm-turn-" + strconv.Itoa(turnNum)
			turnOrder = append(turnOrder, curTurnID)
		}
		return curTurnID
	}
	advanceTurn := func() {
		turnNum++
		curTurnID = ""
		seqInTurn = 0
		turnHadAssistant = false
		pendingTools = pendingTools[:0]
		clear(pendingByCallID)
	}

	popPending := func(callID string) int {
		if id := strings.TrimSpace(callID); id != "" {
			if idx, ok := pendingByCallID[id]; ok {
				delete(pendingByCallID, id)
				for pi, v := range pendingTools {
					if v == idx {
						pendingTools = append(pendingTools[:pi], pendingTools[pi+1:]...)
						break
					}
				}
				return idx
			}
		}
		if len(pendingTools) == 0 {
			return -1
		}
		idx := pendingTools[0]
		pendingTools = pendingTools[1:]
		if cid := rows[idx].callID; cid != "" {
			delete(pendingByCallID, cid)
		}
		return idx
	}

	for _, it := range ordered {
		var ts time.Time
		if it.TimestampMs > 0 {
			ts = time.UnixMilli(it.TimestampMs)
		}
		switch it.Kind {
		case "assignment":
			txt := strings.TrimSpace(it.Text)
			if txt == "" {
				continue
			}
			if len(rows) > 0 {
				advanceTurn()
			}
			tid := currentTurnID()
			seqInTurn++
			rows = append(rows, projectedWorkerRow{
				id:        makeWorkerRowID(workerKey, tid, seqInTurn, "user"),
				turnID:    tid,
				role:      chatui.RoleUser,
				text:      txt,
				createdAt: ts,
			})
		case "thinking":
			txt := strings.TrimSpace(it.Thinking)
			if txt == "" {
				continue
			}
			if turnHadAssistant {
				advanceTurn()
			}
			tid := currentTurnID()
			seqInTurn++
			rows = append(rows, projectedWorkerRow{
				id:        makeWorkerRowID(workerKey, tid, seqInTurn, "reasoning"),
				turnID:    tid,
				role:      chatui.RoleReasoning,
				text:      txt,
				createdAt: ts,
			})
		case "tool_call":
			if turnHadAssistant {
				advanceTurn()
			}
			tid := currentTurnID()
			seqInTurn++
			hasResp := it.ToolOutput != "" || it.ExitCode != nil || it.IsError
			idx := len(rows)
			cid := strings.TrimSpace(it.CallID)
			rows = append(rows, projectedWorkerRow{
				id:          makeWorkerRowID(workerKey, tid, seqInTurn, "tool"),
				turnID:      tid,
				role:        chatui.RoleTool,
				createdAt:   ts,
				hasToolResp: hasResp,
				callID:      cid,
				rawItem:     it,
			})
			if !hasResp {
				pendingTools = append(pendingTools, idx)
				if cid != "" {
					pendingByCallID[cid] = idx
				}
			}
		case "tool_result":
			if idx := popPending(it.CallID); idx >= 0 {
				dst := &rows[idx].rawItem
				if it.ToolOutput != "" {
					dst.ToolOutput = it.ToolOutput
				}
				if it.ExitCode != nil {
					ec := *it.ExitCode
					dst.ExitCode = &ec
				}
				if it.IsError {
					dst.IsError = true
				}
				if it.Status != "" {
					dst.Status = it.Status
				}
				rows[idx].hasToolResp = true
				continue
			}
			tid := currentTurnID()
			seqInTurn++
			synth := it
			if strings.TrimSpace(synth.ToolName) == "" {
				if synth.ExitCode != nil {
					synth.ToolName = "run_command"
				} else {
					synth.ToolName = "tool"
				}
			}
			rows = append(rows, projectedWorkerRow{
				id:          makeWorkerRowID(workerKey, tid, seqInTurn, "tool"),
				turnID:      tid,
				role:        chatui.RoleTool,
				createdAt:   ts,
				hasToolResp: true,
				rawItem:     synth,
			})
		default:
			txt := strings.TrimSpace(it.Text)
			if txt == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(it.Role), "user") {
				if len(rows) > 0 {
					turnNum++
					curTurnID = ""
					seqInTurn = 0
					pendingTools = pendingTools[:0]
					clear(pendingByCallID)
				}
				tid := currentTurnID()
				seqInTurn++
				rows = append(rows, projectedWorkerRow{
					id:        makeWorkerRowID(workerKey, tid, seqInTurn, "user"),
					turnID:    tid,
					role:      chatui.RoleUser,
					text:      txt,
					createdAt: ts,
				})
				continue
			}
			tid := currentTurnID()
			seqInTurn++
			turnHadAssistant = true
			rows = append(rows, projectedWorkerRow{
				id:        makeWorkerRowID(workerKey, tid, seqInTurn, "assistant"),
				turnID:    tid,
				role:      chatui.RoleAssistant,
				text:      it.Text,
				createdAt: ts,
			})
		}
	}

	if len(rows) == 0 {
		return nil, nil
	}

	lastTurnID := turnOrder[len(turnOrder)-1]
	lastAssistantIdx := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].turnID == lastTurnID && rows[i].role == chatui.RoleAssistant {
			lastAssistantIdx = i
			break
		}
	}

	for i := range rows {
		r := &rows[i]
		if r.role == chatui.RoleTool {
			st := chatui.ToolStatusDone
			if r.rawItem.IsError || (r.rawItem.ExitCode != nil && *r.rawItem.ExitCode != 0) {
				st = chatui.ToolStatusFailed
			} else if !r.hasToolResp && isActive && r.turnID == lastTurnID && i > lastAssistantIdx {
				st = chatui.ToolStatusRunning
			}
			blk, ok := builder(r.rawItem, st)
			if !ok {
				blk, _ = defaultSwarmToolBlock(r.rawItem, st)
			}
			if blk.ID == "" {
				blk.ID = r.id
			}
			r.tools = []chatui.ToolBlock{blk}
			r.streaming = st == chatui.ToolStatusRunning
		}
	}

	var settled []string
	for ti, tid := range turnOrder {
		if ti < len(turnOrder)-1 || !isActive {
			settled = append(settled, tid)
		}
	}
	return rows, settled
}

func syncWorkerSessionFromPage(
	sess *chatui.SessionState,
	workerKey string,
	page swarmcore.WorkerTranscriptPage,
	isActive bool,
	currentAction string,
	builder ToolBlockBuilder,
) {
	if sess == nil {
		return
	}
	projected, settled := projectWorkerTranscriptRows(workerKey, page.Items, isActive, builder)
	existingRows := sess.Rows.Peek()

	needsReset := len(projected) < len(existingRows)
	if !needsReset {
		for i := range existingRows {
			if existingRows[i] == nil || existingRows[i].ID != projected[i].id || existingRows[i].Role != projected[i].role {
				needsReset = true
				break
			}
		}
	}

	if needsReset {
		sess.Clear()
		sess.SettledTurns.Clear()
	}

	for _, pr := range projected {
		if existing := sess.Row(pr.id); existing != nil {
			if pr.role == chatui.RoleTool {
				if !slices.Equal(existing.Tools.Peek(), pr.tools) {
					existing.SetTools(pr.tools)
				}
			} else if existing.Text.Peek() != pr.text {
				existing.SetText(pr.text)
			}
			if pr.streaming {
				existing.Done.Set(false)
				existing.Streaming.Set(true)
			} else if existing.Streaming.Peek() || !existing.Done.Peek() {
				existing.MarkDone()
			}
			continue
		}
		row := chatui.NewMessageRow(pr.id, pr.turnID, pr.role, pr.text, pr.streaming)
		row.CreatedAt = pr.createdAt
		if len(pr.tools) > 0 {
			row.SetTools(pr.tools)
		}
		if !pr.streaming {
			row.Done.Set(true)
		}
		sess.AppendRow(row)
	}

	for _, tid := range settled {
		sess.SettledTurns.Add(tid)
	}
	if sess.Busy != nil && sess.Busy.Peek() != isActive {
		sess.Busy.Set(isActive)
	}
	act := ""
	if isActive {
		act = strings.TrimSpace(currentAction)
	}
	if sess.ActivityLine != nil && sess.ActivityLine.Peek() != act {
		sess.ActivityLine.Set(act)
	}
}

func defaultSwarmToolBlock(item swarmcore.WorkerStepItem, status chatui.ToolStatus) (chatui.ToolBlock, bool) {
	name := strings.TrimSpace(item.ToolName)
	if name == "" {
		name = "tool"
	}
	blk := chatui.ToolBlock{
		ID:     strings.TrimSpace(item.CallID),
		Name:   name,
		Kind:   inferSwarmToolKind(name),
		Status: status,
		Output: item.ToolOutput,
	}
	if raw := strings.TrimSpace(item.ToolInput); raw != "" {
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) == nil {
			if mcpName, mcpSum, mcpArgsJSON, isMCP := chatui.ParseMCPToolCall(name, m); isMCP {
				blk.Kind = "mcp"
				if mcpName != "" {
					blk.Name = mcpName
				}
				blk.Summary = mcpSum
				blk.ArgsJSON = mcpArgsJSON
				if blk.Output != "" && !strings.Contains(blk.Output, "\n") {
					if pretty := chatui.FormatPrettyJSONString(blk.Output); pretty != "" {
						blk.Output = pretty
					}
				}
				return blk, true
			}
			blk.Path = firstMapString(m, "Path", "path", "file_path", "filepath", "TargetFile", "AbsolutePath")
			blk.Command = firstMapString(m, "CommandLine", "command", "cmd")
			blk.Summary = firstMapString(m, "toolSummary", "tool_summary", "description", "query", "Query", "pattern", "Pattern", "action", "Action")
			if blk.Kind == "read" && blk.Path != "" {
				start, hasStart := firstMapInt(m, "StartLine", "start_line")
				end, hasEnd := firstMapInt(m, "EndLine", "end_line")
				if hasStart && start > 0 {
					blk.Line = start
					if hasEnd && end >= start {
						blk.EndLine = end
					}
				}
			}
			if blk.Summary == "" && blk.Path != "" {
				blk.Summary = filepath.Base(blk.Path)
			}
		}
	} else if mcpName, _, _, isMCP := chatui.ParseMCPToolCall(name, nil); isMCP {
		blk.Kind = "mcp"
		if mcpName != "" {
			blk.Name = mcpName
		}
	}
	if blk.Kind == "command" && item.ExitCode != nil && *item.ExitCode != 0 && blk.Summary == "" {
		blk.Summary = "exit " + strconv.Itoa(*item.ExitCode)
	}
	return blk, true
}

func inferSwarmToolKind(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(lower, "read") && !strings.Contains(lower, "board"):
		return "read"
	case strings.Contains(lower, "edit") || strings.Contains(lower, "write"):
		return "edit"
	case strings.Contains(lower, "command") || strings.Contains(lower, "bash") || strings.Contains(lower, "shell"):
		return "command"
	case strings.Contains(lower, "search") || strings.Contains(lower, "grep") || strings.Contains(lower, "find"):
		return "search"
	default:
		return "tool"
	}
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func firstMapInt(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			continue
		}
		switch tv := v.(type) {
		case float64:
			return int(tv), true
		case int:
			return tv, true
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(tv)); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}
