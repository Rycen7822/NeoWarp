package desktop

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
)

type subagentInvocation struct {
	workerID string
	aliasID  string
	name     string
	prompt   string
	summary  string
	status   string
	result   string
}

func isSubagentToolName(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch low {
	case "agent", "task", "subagent", "delegate",
		"invoke_subagent", "collabagenttoolcall",
		"spawn_agent", "spawnagent",
		"subagents_spawn_agent", "subagents_followup_task",
		"subagents_wait_agent", "subagents_send_message",
		"subagents_interrupt_agent":
		return true
	}
	return strings.HasPrefix(low, "subagents_")
}

func extractSubagentInvocation(
	toolName, itemID string,
	inMap, outMap map[string]any,
	output string,
	status chatui.ToolStatus,
) (subagentInvocation, bool) {
	if !isSubagentToolName(toolName) {
		return subagentInvocation{}, false
	}
	workerID := firstSubagentID(outMap, inMap)
	if workerID == "" {
		workerID = strings.TrimSpace(itemID)
	}
	if workerID == "" {
		return subagentInvocation{}, false
	}

	name := ""
	if inMap != nil {
		name = firstJSONString(inMap, "Role", "role", "name", "Name", "description", "Description", "subagent_type", "TypeName", "type_name")
	}
	if name == "" && outMap != nil {
		name = firstJSONString(outMap, "name", "Name", "role", "Role")
	}
	if name == "" {
		name = strings.TrimSpace(toolName)
	}
	prompt := ""
	if inMap != nil {
		prompt = firstJSONString(inMap, "Prompt", "prompt", "task", "Task", "message", "Message", "description", "Description")
	}
	summary := firstLineTruncated(firstNonEmptyString(prompt, name), 96)
	workerStatus := workerStatusFromToolStatus(status, outMap)
	result := strings.TrimSpace(output)
	if result == "" && outMap != nil {
		result = strings.TrimSpace(firstJSONString(outMap, "output", "result", "message", "text"))
	}

	return subagentInvocation{
		workerID: workerID,
		aliasID:  strings.TrimSpace(itemID),
		name:     name,
		prompt:   prompt,
		summary:  summary,
		status:   workerStatus,
		result:   result,
	}, true
}

func firstSubagentID(maps ...map[string]any) string {
	for _, m := range maps {
		if m == nil {
			continue
		}
		if id := firstJSONString(m,
			"agent_id", "agentId", "conversationId", "conversation_id",
			"receiverThreadId", "agentThreadId", "childThreadId", "subagent_id", "subagentId",
		); id != "" {
			return id
		}
		if list, ok := m["receiverThreadIds"].([]any); ok {
			for _, v := range list {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		if states, ok := m["agentsStates"].(map[string]any); ok {
			for k := range states {
				if strings.TrimSpace(k) != "" {
					return strings.TrimSpace(k)
				}
			}
		}
		if content, ok := m["content"]; ok {
			if id := findSubagentIDInAny(content, 0); id != "" {
				return id
			}
		}
		if details, ok := m["details"]; ok {
			if id := findSubagentIDInAny(details, 0); id != "" {
				return id
			}
		}
	}
	return ""
}

func findSubagentIDInAny(v any, depth int) string {
	if depth > 4 || v == nil {
		return ""
	}
	switch tv := v.(type) {
	case string:
		s := strings.TrimSpace(tv)
		if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
			var parsed any
			if json.Unmarshal([]byte(s), &parsed) == nil {
				return findSubagentIDInAny(parsed, depth+1)
			}
		}
	case []any:
		for _, elem := range tv {
			if id := findSubagentIDInAny(elem, depth+1); id != "" {
				return id
			}
		}
	case map[string]any:
		if id := firstJSONString(tv, "agent_id", "agentId", "conversationId", "conversation_id", "receiverThreadId"); id != "" {
			return id
		}
		for _, child := range tv {
			if id := findSubagentIDInAny(child, depth+1); id != "" {
				return id
			}
		}
	}
	return ""
}

func workerStatusFromToolStatus(st chatui.ToolStatus, outMap map[string]any) string {
	if outMap != nil {
		if raw := strings.ToLower(strings.TrimSpace(firstJSONString(outMap, "state", "status"))); raw != "" {
			switch raw {
			case "running", "working", "active", "inprogress", "in_progress", "queued", "started":
				return "running"
			case "failed", "error", "errored":
				return "failed"
			case "interrupted", "stopped", "cancelled", "canceled":
				return "stopped"
			case "completed", "done", "idle", "succeeded":
				return "done"
			}
		}
	}
	switch st {
	case chatui.ToolStatusRunning:
		return "running"
	case chatui.ToolStatusFailed:
		return "failed"
	case chatui.ToolStatusInterrupted:
		return "stopped"
	default:
		return "done"
	}
}

func firstLineTruncated(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexAny(trimmed, "\r\n"); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	runes := []rune(trimmed)
	if maxRunes > 0 && len(runes) > maxRunes {
		return string(runes[:maxRunes-1]) + "…"
	}
	return trimmed
}

func ensureSubagentWorker(
	sess *chatui.SessionState,
	workerID, aliasID, name, parentRef string,
) (int, []chatui.WorkerEntry) {
	workers := slices.Clone(sess.Workers.Peek())
	idx := -1
	for i := range workers {
		if workers[i].ID == workerID || (aliasID != "" && workers[i].ID == aliasID) {
			idx = i
			break
		}
	}
	if idx >= 0 {
		if workerID != "" && workers[idx].ID != workerID {
			workers[idx].ID = workerID
		}
		if name != "" && (workers[idx].Name == "" || workers[idx].Name == workers[idx].ID || strings.EqualFold(workers[idx].Name, "subagent")) {
			workers[idx].Name = name
		}
		if parentRef != "" && workers[idx].ParentID == "" {
			workers[idx].ParentID = parentRef
		}
		if workers[idx].Transcript == nil {
			workers[idx].Transcript = newSubagentTranscriptState(sess, workers[idx].ID, workers[idx].Name)
		}
		return idx, workers
	}
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = workerID
	}
	entry := chatui.WorkerEntry{
		ID:         workerID,
		ParentID:   strings.TrimSpace(parentRef),
		Name:       displayName,
		Kind:       "subagent",
		Status:     "running",
		Transcript: newSubagentTranscriptState(sess, workerID, displayName),
	}
	workers = append(workers, entry)
	return len(workers) - 1, workers
}

func newSubagentTranscriptState(parent *chatui.SessionState, workerID, name string) *chatui.SessionState {
	tr := chatui.NewSessionState(workerID, name)
	if parent != nil {
		if parent.FontScale != nil {
			tr.FontScale.Set(parent.FontScale.Peek())
		}
		if parent.ContentWidth != nil {
			tr.ContentWidth.Set(parent.ContentWidth.Peek())
		}
		if parent.AgentID != nil {
			tr.AgentID.Set(parent.AgentID.Peek())
		}
		if parent.AgentLabel != nil {
			tr.AgentLabel.Set(parent.AgentLabel.Peek())
		}
		if parent.ModelLabel != nil {
			tr.ModelLabel.Set(parent.ModelLabel.Peek())
		}
	}
	return tr
}

func syncSubagentFromInvocation(sess *chatui.SessionState, inv subagentInvocation) {
	if sess == nil || strings.TrimSpace(inv.workerID) == "" {
		return
	}
	idx, workers := ensureSubagentWorker(sess, inv.workerID, inv.aliasID, inv.name, "")
	w := &workers[idx]
	if inv.summary != "" {
		w.Summary = inv.summary
	}
	if inv.status != "" {
		w.Status = inv.status
	}
	tr := w.Transcript
	if tr != nil {
		if inv.prompt != "" {
			promptID := "sub-prompt-" + w.ID
			if tr.Row(promptID) == nil {
				row := chatui.NewMessageRow(promptID, "sub-turn", chatui.RoleUser, inv.prompt, false)
				tr.AppendRow(row)
			}
		}
		if inv.status != "running" && inv.result != "" && !hasNonFallbackAssistantMessage(tr, w.ID) {
			resID := "sub-result-" + w.ID
			row := chatui.NewMessageRow(resID, "sub-turn", chatui.RoleAssistant, inv.result, false)
			tr.AppendRow(row)
		}
		if inv.status != "running" {
			settleChatSessionStreamingRows(tr, inv.status == "stopped")
		}
	}
	sess.Workers.Set(workers)
}

func hasNonFallbackAssistantMessage(tr *chatui.SessionState, workerID string) bool {
	if tr == nil {
		return false
	}
	promptID := "sub-prompt-" + workerID
	resID := "sub-result-" + workerID
	for _, r := range tr.Rows.Peek() {
		if r == nil || r.ID == promptID || r.ID == resID {
			continue
		}
		if r.Role == chatui.RoleAssistant && strings.TrimSpace(r.Text.Peek()) != "" {
			return true
		}
	}
	return false
}

func applySubagentWireItem(sess *chatui.SessionState, it journal.WireItem) {
	if sess == nil {
		return
	}
	prodID := strings.TrimSpace(it.ProducerAgentID)
	if prodID == "" {
		return
	}
	idx, workers := ensureSubagentWorker(sess, prodID, "", "", strings.TrimSpace(it.ProducerParentRef))
	w := &workers[idx]
	tr := w.Transcript

	stripped := it
	stripped.ProducerAgentID = ""
	stripped.ProducerParentRef = ""
	applyWireItemToChatSession(tr, stripped)

	if it.Kind == journal.ItemKindToolCall {
		if blk, ok := buildWireToolBlock(stripped); ok {
			if lbl := firstNonEmptyString(blk.Summary, blk.Path, blk.Command, blk.Name); lbl != "" {
				w.Summary = firstLineTruncated(lbl, 96)
			}
			if blk.Status == chatui.ToolStatusRunning {
				w.Status = "running"
			}
		}
	} else if it.Kind == journal.ItemKindMessage && it.Role == "assistant" {
		if txt := firstLineTruncated(it.Text, 96); txt != "" {
			w.Summary = txt
		}
		if it.LifecycleState == "running" {
			w.Status = "running"
		}
	}
	sess.Workers.Set(workers)
}

func applyHistorySubagentsToSession(sess *chatui.SessionState, batch mappedHistoryBatch) {
	if sess == nil {
		return
	}
	for _, inv := range batch.subagentInvokes {
		syncSubagentFromInvocation(sess, inv)
	}
	for _, it := range batch.subagentItems {
		applySubagentWireItem(sess, it)
	}
}
