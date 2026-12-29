package desktop

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
)

type subagentInvocation struct {
	workerID    string
	aliasID     string
	name        string
	prompt      string
	summary     string
	status      string
	result      string
	promptEpoch int
}

func normalizeSubagentToolBase(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if idx := strings.LastIndex(s, "__"); idx >= 0 && idx+2 < len(s) {
		s = s[idx+2:]
	}
	for _, sep := range []byte{':', '/', '.'} {
		if idx := strings.LastIndexByte(s, sep); idx >= 0 && idx+1 < len(s) {
			s = s[idx+1:]
		}
	}
	return strings.TrimSpace(s)
}

func isSubagentKillToolName(raw string) bool {
	base := normalizeSubagentToolBase(raw)
	switch base {
	case "kill_subagent", "close_subagent", "stop_subagent", "cancel_subagent",
		"terminate_subagent", "delete_subagent", "remove_subagent", "shutdown_subagent",
		"subagent_kill", "subagent_close", "subagent_stop", "subagent_cancel", "subagent_terminate",
		"kill_agent", "killagent", "close_agent", "closeagent",
		"stop_agent", "stopagent", "cancel_agent", "cancelagent",
		"terminate_agent", "terminateagent", "delete_agent", "deleteagent",
		"remove_agent", "removeagent", "interrupt_agent", "interruptagent",
		"shutdown_agent", "shutdownagent",
		"task_stop", "taskstop", "stop_task", "stoptask", "cancel_task", "kill_task",
		"team_delete", "teamdelete", "swarm_kill":
		return true
	}
	if strings.HasPrefix(base, "subagents_") {
		rest := strings.TrimPrefix(base, "subagents_")
		for _, pfx := range []string{"kill", "close", "stop", "cancel", "terminate", "delete", "remove", "interrupt", "shutdown"} {
			if strings.HasPrefix(rest, pfx) {
				return true
			}
		}
	}
	return false
}

func isSubagentToolName(raw string) bool {
	base := normalizeSubagentToolBase(raw)
	if base == "" || isSubagentKillToolName(base) {
		return false
	}
	switch base {
	case "agent", "task", "subtask", "subagent", "delegate",
		"delegate_task", "delegatetask", "delegate_to_agent",
		"invoke_subagent", "invokesubagent", "run_subagent", "call_subagent",
		"start_subagent", "launch_subagent", "create_subagent", "dispatch_subagent",
		"spawn_subagent", "spawnsubagent", "subagent_resume",
		"collabagenttoolcall",
		"spawn_agent", "spawnagent", "create_agent", "start_agent",
		"launch_agent", "run_agent", "dispatch_agent",
		"resume_agent", "resumeagent":
		return true
	}
	if strings.HasPrefix(base, "subagents_") {
		rest := strings.TrimPrefix(base, "subagents_")
		for _, pfx := range []string{"spawn", "create", "start", "launch", "run", "resume", "delegate", "invoke"} {
			if strings.HasPrefix(rest, pfx) {
				return true
			}
		}
	}
	return false
}

func firstSubagentNameInStates(m map[string]any) string {
	if m == nil {
		return ""
	}
	states, ok := m["agentsStates"].(map[string]any)
	if !ok || len(states) == 0 {
		return ""
	}
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if sm, ok := states[k].(map[string]any); ok {
			if nm := firstJSONString(sm, "nickname", "Nickname", "name", "Name", "role", "Role", "agent_name", "agentName"); nm != "" {
				return nm
			}
		}
	}
	return ""
}

func extractSubagentTargetLabel(maps ...map[string]any) string {
	for _, m := range maps {
		if m == nil {
			continue
		}
		if nm := firstJSONString(
			m, "name", "Name", "nickname", "Nickname",
			"agent_name", "agentName", "worker_name", "workerName",
			"role", "Role", "recipient", "Recipient", "team_name", "teamName",
		); nm != "" {
			return nm
		}
		if nm := firstSubagentNameInStates(m); nm != "" {
			return nm
		}
		if det, ok := m["details"].(map[string]any); ok {
			if nm := firstJSONString(det, "name", "Name", "nickname", "agent_name", "agentName", "role", "Role"); nm != "" {
				return nm
			}
		}
	}
	for _, m := range maps {
		if m == nil {
			continue
		}
		ids := firstJSONStringSlice(
			m, "ConversationIds", "conversation_ids", "conversationIds",
			"receiverThreadIds", "agent_ids", "agentIds",
		)
		if len(ids) > 0 {
			return strings.Join(ids, ", ")
		}
		if id := firstJSONString(
			m, "agent_id", "agentId", "subagent_id", "subagentId",
			"task_id", "taskId", "shell_id", "shellId",
			"conversationId", "conversation_id",
			"receiverThreadId", "agentThreadId", "childThreadId", "id",
		); id != "" {
			return id
		}
		if states, ok := m["agentsStates"].(map[string]any); ok && len(states) > 0 {
			keys := make([]string, 0, len(states))
			for k := range states {
				if trimmed := strings.TrimSpace(k); trimmed != "" {
					keys = append(keys, trimmed)
				}
			}
			sort.Strings(keys)
			if len(keys) > 0 {
				return strings.Join(keys, ", ")
			}
		}
		if det, ok := m["details"].(map[string]any); ok {
			if id := firstJSONString(det, "agent_id", "agentId", "subagent_id", "subagentId", "task_id", "id"); id != "" {
				return id
			}
		}
	}
	return ""
}

func isShutdownSendMessage(inMap map[string]any) bool {
	if inMap == nil {
		return false
	}
	if strings.EqualFold(firstJSONString(inMap, "type", "Type", "kind", "Kind"), "shutdown_request") {
		return true
	}
	if msgObj, ok := inMap["message"].(map[string]any); ok {
		if strings.EqualFold(firstJSONString(msgObj, "type", "Type"), "shutdown_request") {
			return true
		}
	}
	return false
}

func resolveSubagentActionDisplay(
	toolName string,
	inMap, outMap map[string]any,
) (resolvedName, resolvedSummary string, suppressCard, matched bool) {
	base := normalizeSubagentToolBase(toolName)
	switch base {
	case "swarm":
		if inMap == nil {
			return "", "", false, false
		}
		act := strings.ToLower(firstJSONString(inMap, "action", "Action"))
		workerName := firstJSONString(inMap, "name", "Name")
		switch act {
		case "add":
			count := firstJSONInt(inMap, "n", "N")
			if tasks, ok := inMap["tasks"].([]any); ok && len(tasks) > count {
				count = len(tasks)
			}
			target := workerName
			if target != "" && count > 1 {
				target = fmt.Sprintf("%s \u00d7%d", target, count)
			} else if target == "" && count > 1 {
				target = fmt.Sprintf("\u00d7%d", count)
			}
			return "spawn_subagent", target, true, true
		case "kill":
			return "kill_subagent", workerName, true, true
		case "title":
			if title := firstJSONString(inMap, "title", "Title"); title != "" {
				return "swarm", title, true, true
			}
		case "model":
			model := firstJSONString(inMap, "model", "Model")
			switch {
			case workerName != "" && model != "":
				return "swarm", workerName + " \u2192 " + model, true, true
			case model != "":
				return "swarm", model, true, true
			case workerName != "":
				return "swarm", workerName, true, true
			}
		case "status":
			return "swarm", "swarm status", true, true
		case "models":
			return "swarm", "swarm models", true, true
		}
		return "", "", false, false
	case "manage_subagents":
		if inMap == nil {
			return "", "", false, false
		}
		act := strings.ToLower(firstJSONString(inMap, "Action", "action"))
		switch act {
		case "kill":
			return "kill_subagent", extractSubagentTargetLabel(inMap, outMap), true, true
		case "kill_all":
			return "kill_subagent", "all", true, true
		case "list":
			return "manage_subagents", "list subagents", true, true
		}
		return "", "", false, false
	case "sendmessage", "send_message":
		if isShutdownSendMessage(inMap) {
			return "kill_subagent", extractSubagentTargetLabel(inMap, outMap), true, true
		}
		return "", "", false, false
	case "subagent", "collabagenttoolcall":
		collabTool := strings.ToLower(firstNonEmptyString(
			firstJSONString(inMap, "tool"),
			firstJSONString(outMap, "tool"),
		))
		switch collabTool {
		case "closeagent", "close_agent", "interruptagent", "interrupt_agent", "killagent", "kill_agent":
			return "kill_subagent", extractSubagentTargetLabel(inMap, outMap), true, true
		case "listagents", "list_agents":
			return "manage_subagents", "list subagents", true, true
		case "wait", "waitagent", "wait_agent":
			return "wait_agent", firstNonEmptyString(extractSubagentTargetLabel(inMap, outMap), "subagent"), true, true
		case "sendinput", "send_input", "sendmessage", "send_message", "followuptask", "followup_task":
			return "send_input", firstNonEmptyString(extractSubagentTargetLabel(inMap, outMap), "subagent"), true, true
		}
		return "", "", false, false
	}

	if isSubagentKillToolName(base) {
		return "kill_subagent", extractSubagentTargetLabel(inMap, outMap), true, true
	}

	switch base {
	case "list_agents", "list_subagents", "subagents_list":
		return "manage_subagents", "list subagents", true, true
	case "wait_agent", "wait_subagent", "subagents_wait", "subagents_status":
		return "wait_agent", firstNonEmptyString(extractSubagentTargetLabel(inMap, outMap), "subagent"), true, true
	case "send_input", "send_agent_message", "send_subagent_message", "subagents_send", "subagents_send_input", "subagents_send_message":
		return "send_input", firstNonEmptyString(extractSubagentTargetLabel(inMap, outMap), "subagent"), true, true
	}
	if strings.HasPrefix(base, "subagents_") && !isSubagentToolName(base) {
		target := extractSubagentTargetLabel(inMap, outMap)
		if target != "" {
			return base, target, true, true
		}
	}
	return "", "", false, false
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
		workerID = firstSubagentIDFromOutput(output)
	}
	if workerID == "" {
		workerID = strings.TrimSpace(itemID)
	}
	if workerID == "" {
		return subagentInvocation{}, false
	}

	name := ""
	for _, m := range []map[string]any{inMap, outMap} {
		if m == nil {
			continue
		}
		name = firstJSONString(
			m, "Role", "role", "name", "Name", "nickname", "Nickname",
			"agent_name", "agentName", "worker_name", "workerName",
			"description", "Description", "title", "Title",
			"subagent_type", "subagentType", "agent_type", "agentType",
			"TypeName", "type_name", "agent", "Agent",
		)
		if name == "" {
			name = firstSubagentNameInStates(m)
		}
		if name == "" {
			if det, ok := m["details"].(map[string]any); ok {
				name = firstJSONString(det, "name", "Name", "nickname", "agent_name", "agentName", "role", "Role")
			}
		}
		if name != "" {
			break
		}
	}
	if name == "" && workerID != "" && workerID != strings.TrimSpace(itemID) {
		name = workerID
	}
	if name == "" {
		name = firstNonEmptyString(
			firstJSONString(inMap, "model", "Model"),
			firstJSONString(outMap, "model", "Model"),
			"subagent",
		)
	}
	prompt := ""
	for _, m := range []map[string]any{inMap, outMap} {
		if m == nil {
			continue
		}
		prompt = firstJSONString(
			m, "Prompt", "prompt", "task", "Task", "brief", "Brief",
			"instructions", "Instructions", "message", "Message",
			"query", "Query", "description", "Description",
		)
		if prompt != "" {
			break
		}
	}
	summary := firstLineTruncated(firstNonEmptyString(prompt, name), 96)
	asyncSpawn := isAsyncSubagentSpawnTool(toolName, inMap, outMap, output)
	workerStatus := workerStatusFromToolStatus(toolName, status, inMap, outMap, output)
	result := ""
	if !asyncSpawn || workerStatus != "running" {
		result = strings.TrimSpace(output)
		if result == "" && outMap != nil {
			result = strings.TrimSpace(firstJSONString(outMap, "output", "result", "message", "text"))
		}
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

func firstSubagentIDFromOutput(output string) string {
	s := strings.TrimSpace(output)
	if s == "" {
		return ""
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		var parsed any
		if json.Unmarshal([]byte(s[start:end+1]), &parsed) == nil {
			if id := findSubagentIDInAny(parsed, 0); id != "" {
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

func isAsyncSubagentSpawnTool(toolName string, inMap, outMap map[string]any, output string) bool {
	if inMap != nil {
		for _, k := range []string{"run_in_background", "runInBackground", "background", "async"} {
			if b, ok := inMap[k].(bool); ok && b {
				return true
			}
		}
	}
	lowOut := strings.ToLower(strings.TrimSpace(output))
	if strings.Contains(lowOut, "created the following subagent") ||
		strings.Contains(lowOut, "will send you a message when it has completed") ||
		strings.Contains(lowOut, "launch a subagent in the background") ||
		strings.Contains(lowOut, "running in the background") {
		return true
	}
	hasAsyncHandle := false
	if outMap != nil {
		if firstJSONString(outMap,
			"conversationId", "conversation_id",
			"agent_id", "agentId",
			"logAbsoluteUri", "log_absolute_uri",
			"receiverThreadId", "childThreadId",
		) != "" {
			hasAsyncHandle = true
		}
	}
	if !hasAsyncHandle && strings.Contains(lowOut, `"conversationid"`) {
		hasAsyncHandle = true
	}
	base := normalizeSubagentToolBase(toolName)
	switch base {
	case "invoke_subagent", "invokesubagent",
		"spawn_subagent", "spawnsubagent",
		"spawn_agent", "spawnagent",
		"create_subagent", "start_subagent", "launch_subagent", "dispatch_subagent",
		"create_agent", "start_agent", "launch_agent", "dispatch_agent":
		return hasAsyncHandle || lowOut == ""
	}
	return hasAsyncHandle
}

func normalizeWorkerStatusToken(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running", "working", "active", "inprogress", "in_progress", "queued", "started", "created", "launched", "spawned", "thinking":
		return "running"
	case "failed", "error", "errored":
		return "failed"
	case "interrupted", "stopped", "cancelled", "canceled", "killed":
		return "stopped"
	case "completed", "done", "idle", "succeeded", "finished":
		return "done"
	default:
		return ""
	}
}

func workerStatusFromToolStatus(
	toolName string,
	st chatui.ToolStatus,
	inMap, outMap map[string]any,
	output string,
) string {
	if outMap != nil {
		if mapped := normalizeWorkerStatusToken(firstJSONString(outMap, "state", "status")); mapped != "" {
			return mapped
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
		if isAsyncSubagentSpawnTool(toolName, inMap, outMap, output) {
			return "running"
		}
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
	syncSubagentFromInvocationWithDock(sess, inv, false, false)
}

func syncSubagentFromInvocationWithDock(
	sess *chatui.SessionState,
	inv subagentInvocation,
	fromHistory bool,
	dockDismissed bool,
) {
	if sess == nil || strings.TrimSpace(inv.workerID) == "" {
		return
	}
	prevCount := len(sess.Workers.Peek())
	idx, workers := ensureSubagentWorker(sess, inv.workerID, inv.aliasID, inv.name, "")
	isNew := len(workers) > prevCount
	w := &workers[idx]
	if inv.summary != "" {
		w.Summary = inv.summary
	}
	if inv.status != "" {
		prevTerminal := w.Status == "done" || w.Status == "stopped" || w.Status == "failed"
		if isNew || !prevTerminal || inv.status != "running" {
			w.Status = inv.status
		}
	}
	if fromHistory && dockDismissed && w.Status == "running" {
		w.Status = "done"
	}
	if fromHistory {
		if dockDismissed {
			w.DockDismissed = true
		} else if isNew {
			w.DockDismissed = false
		}
	} else if isNew || w.Status == "running" || w.NeedsAttention {
		w.DockDismissed = false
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
	applySubagentWireItemWithDock(sess, it, false, false)
}

func applySubagentWireItemWithDock(
	sess *chatui.SessionState,
	it journal.WireItem,
	fromHistory bool,
	dockDismissed bool,
) {
	if sess == nil {
		return
	}
	prodID := strings.TrimSpace(it.ProducerAgentID)
	if prodID == "" {
		return
	}
	prevCount := len(sess.Workers.Peek())
	idx, workers := ensureSubagentWorker(sess, prodID, "", "", strings.TrimSpace(it.ProducerParentRef))
	isNew := len(workers) > prevCount
	w := &workers[idx]
	tr := w.Transcript

	if it.Kind == journal.ItemKindStatus {
		if subStatus := parseSubagentStatusPayload(it.PayloadJSON, it.LifecycleState); subStatus != "" {
			w.Status = subStatus
			if subStatus != "running" {
				settleChatSessionStreamingRows(tr, subStatus == "stopped")
			}
			sess.Workers.Set(workers)
			return
		}
	}

	stripped := it
	stripped.ProducerAgentID = ""
	stripped.ProducerParentRef = ""
	applyWireItemToChatSession(tr, stripped)

	if it.Kind == journal.ItemKindToolCall {
		if row := tr.Row(stripped.ItemID); row != nil {
			if tools := row.Tools.Peek(); len(tools) > 0 {
				blk := tools[0]
				if lbl := firstNonEmptyString(blk.Summary, blk.Path, blk.Command, blk.Name); lbl != "" {
					w.Summary = firstLineTruncated(lbl, 96)
				}
				if blk.Status == chatui.ToolStatusRunning {
					w.Status = "running"
				}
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
	if fromHistory {
		if dockDismissed {
			w.DockDismissed = true
		} else if isNew {
			w.DockDismissed = false
		}
	} else if isNew || w.Status == "running" || w.NeedsAttention {
		w.DockDismissed = false
	}
	sess.Workers.Set(workers)
}

func reconcileSubagentKillRow(sess *chatui.SessionState, row *chatui.MessageRow) {
	if sess == nil || row == nil {
		return
	}
	tools := row.Tools.Peek()
	if len(tools) == 0 {
		return
	}
	workers := sess.Workers.Peek()
	if len(workers) == 0 {
		return
	}
	var updatedWorkers []chatui.WorkerEntry
	toolsChanged := false
	nextTools := slices.Clone(tools)

	for i := range nextTools {
		blk := &nextTools[i]
		if blk.Name != "kill_subagent" {
			continue
		}
		summary := strings.TrimSpace(blk.Summary)
		if summary == "" {
			continue
		}
		if strings.EqualFold(summary, "all") {
			if blk.Status == chatui.ToolStatusDone {
				for wi := range workers {
					if workers[wi].Status == "running" {
						if updatedWorkers == nil {
							updatedWorkers = slices.Clone(workers)
						}
						updatedWorkers[wi].Status = "stopped"
					}
				}
			}
			continue
		}
		parts := strings.Split(summary, ",")
		partChanged := false
		for pi, rawPart := range parts {
			tok := strings.TrimSpace(rawPart)
			if tok == "" {
				continue
			}
			for wi := range workers {
				w := workers[wi]
				if strings.EqualFold(tok, w.ID) || (w.Name != "" && strings.EqualFold(tok, w.Name)) {
					if blk.Status == chatui.ToolStatusDone && w.Status == "running" {
						if updatedWorkers == nil {
							updatedWorkers = slices.Clone(workers)
						}
						updatedWorkers[wi].Status = "stopped"
					}
					if strings.EqualFold(tok, w.ID) && w.Name != "" && !strings.EqualFold(w.Name, w.ID) &&
						!strings.EqualFold(w.Name, "subagent") {
						parts[pi] = w.Name
						partChanged = true
					}
					break
				}
			}
		}
		if partChanged {
			for pi := range parts {
				parts[pi] = strings.TrimSpace(parts[pi])
			}
			blk.Summary = strings.Join(parts, ", ")
			toolsChanged = true
		}
	}
	if updatedWorkers != nil {
		sess.Workers.Set(updatedWorkers)
	}
	if toolsChanged {
		row.SetTools(nextTools)
	}
}

func applyHistorySubagentsToSession(sess *chatui.SessionState, batch mappedHistoryBatch, olderHistory bool) {
	if sess == nil {
		return
	}
	maxEpochByID := make(map[string]int, len(batch.subagentInvokes)+len(batch.subagentItems))
	recordEpoch := func(id string, ep int) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if prev, ok := maxEpochByID[id]; !ok || ep > prev {
			maxEpochByID[id] = ep
		}
	}
	for _, inv := range batch.subagentInvokes {
		recordEpoch(inv.workerID, inv.promptEpoch)
		recordEpoch(inv.aliasID, inv.promptEpoch)
	}
	for _, item := range batch.subagentItems {
		recordEpoch(item.wire.ProducerAgentID, item.promptEpoch)
	}
	isDismissed := func(id, alias string) bool {
		if olderHistory {
			return true
		}
		ep := maxEpochByID[strings.TrimSpace(id)]
		if a := strings.TrimSpace(alias); a != "" {
			if ae := maxEpochByID[a]; ae > ep {
				ep = ae
			}
		}
		return ep < batch.latestPromptEpoch
	}
	for _, inv := range batch.subagentInvokes {
		syncSubagentFromInvocationWithDock(sess, inv, true, isDismissed(inv.workerID, inv.aliasID))
	}
	for _, item := range batch.subagentItems {
		applySubagentWireItemWithDock(sess, item.wire, true, isDismissed(item.wire.ProducerAgentID, ""))
	}
	for _, row := range batch.rows {
		reconcileSubagentKillRow(sess, row)
		reconcileSubagentLifecycleRow(sess, row)
	}
}

func parseSubagentStatusPayload(payloadJSON, lifecycle string) string {
	if raw := strings.TrimSpace(payloadJSON); raw != "" {
		var p struct {
			SubagentStatus string `json:"subagent_status"`
			Status         string `json:"status"`
		}
		if json.Unmarshal([]byte(raw), &p) == nil {
			if st := normalizeWorkerStatusToken(firstNonEmptyString(p.SubagentStatus, p.Status)); st != "" {
				return st
			}
		}
	}
	return normalizeWorkerStatusToken(lifecycle)
}

func reconcileSubagentLifecycleRow(sess *chatui.SessionState, row *chatui.MessageRow) {
	if sess == nil || row == nil {
		return
	}
	workers := sess.Workers.Peek()
	if len(workers) == 0 {
		return
	}
	var updated []chatui.WorkerEntry
	setStatus := func(wi int, status string) {
		if status == "" || workers[wi].Status == status {
			return
		}
		if updated == nil {
			updated = slices.Clone(workers)
		}
		updated[wi].Status = status
		if status != "running" && updated[wi].Transcript != nil {
			settleChatSessionStreamingRows(updated[wi].Transcript, status == "stopped")
		}
	}

	if txt := strings.TrimSpace(row.Text.Peek()); txt != "" && strings.Contains(txt, "sender=") {
		for wi, w := range workers {
			if w.ID == "" || !strings.Contains(txt, "sender="+w.ID) {
				continue
			}
			low := strings.ToLower(txt)
			nextStatus := "done"
			if strings.Contains(low, "was canceled") || strings.Contains(low, "was cancelled") || strings.Contains(low, "killed") {
				nextStatus = "stopped"
			} else if strings.Contains(low, "failed with error") || strings.Contains(low, "errored") {
				nextStatus = "failed"
			}
			setStatus(wi, nextStatus)
		}
	}

	for _, blk := range row.Tools.Peek() {
		if blk.Status != chatui.ToolStatusDone {
			continue
		}
		out := strings.TrimSpace(blk.Output)
		if out == "" {
			continue
		}
		switch blk.Name {
		case "manage_subagents":
			reconcileManageSubagentsList(workers, out, setStatus)
		case "wait_agent":
			reconcileWaitAgentOutput(workers, out, setStatus)
		}
	}

	if updated != nil {
		sess.Workers.Set(updated)
	}
}

func reconcileManageSubagentsList(workers []chatui.WorkerEntry, out string, setStatus func(int, string)) {
	start := strings.IndexByte(out, '[')
	end := strings.LastIndexByte(out, ']')
	if start < 0 || end <= start {
		return
	}
	var entries []struct {
		ConversationID string `json:"conversationId"`
		AgentID        string `json:"agent_id"`
		Role           string `json:"role"`
		State          string `json:"state"`
		Status         string `json:"status"`
	}
	if json.Unmarshal([]byte(out[start:end+1]), &entries) != nil {
		return
	}
	for _, ent := range entries {
		id := firstNonEmptyString(ent.ConversationID, ent.AgentID)
		st := normalizeWorkerStatusToken(firstNonEmptyString(ent.State, ent.Status))
		if id == "" || st == "" {
			continue
		}
		for wi, w := range workers {
			if strings.EqualFold(w.ID, id) {
				setStatus(wi, st)
				break
			}
		}
	}
}

func reconcileWaitAgentOutput(workers []chatui.WorkerEntry, out string, setStatus func(int, string)) {
	start := strings.IndexByte(out, '{')
	end := strings.LastIndexByte(out, '}')
	if start < 0 || end <= start {
		return
	}
	var payload map[string]any
	if json.Unmarshal([]byte(out[start:end+1]), &payload) != nil {
		return
	}
	states, ok := payload["agentsStates"].(map[string]any)
	if !ok {
		return
	}
	for rawID, rawState := range states {
		st := ""
		switch tv := rawState.(type) {
		case string:
			st = normalizeWorkerStatusToken(tv)
		case map[string]any:
			st = normalizeWorkerStatusToken(firstJSONString(tv, "state", "status"))
		}
		if st == "" {
			continue
		}
		for wi, w := range workers {
			if strings.EqualFold(w.ID, rawID) {
				setStatus(wi, st)
				break
			}
		}
	}
}
