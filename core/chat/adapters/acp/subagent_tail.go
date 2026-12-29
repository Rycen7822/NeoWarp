package acp

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	acpSubagentPollInterval = 400 * time.Millisecond
	acpSubagentIdleTicks    = 120
	acpSubagentMaxLineBytes = 4 << 20
)

type acpSubagentTailer struct {
	watcher     *adapters.SubagentWatcher
	wslDistro   string
	sessionIDFn func() string
	emit        func(adapters.SessionEvent)
}

func newACPSubagentTailer(
	wslDistro string,
	sessionIDFn func() string,
	emit func(adapters.SessionEvent),
) *acpSubagentTailer {
	return &acpSubagentTailer{
		watcher:     adapters.NewSubagentWatcher(context.Background()),
		wslDistro:   strings.TrimSpace(wslDistro),
		sessionIDFn: sessionIDFn,
		emit:        emit,
	}
}

func (t *acpSubagentTailer) stopAll() {
	if t != nil {
		t.watcher.StopAll()
	}
}

func (t *acpSubagentTailer) observeTool(toolCallID, toolName string, rawOut json.RawMessage) {
	if t == nil || t.emit == nil || strings.TrimSpace(toolCallID) == "" {
		return
	}
	if !adapters.IsSubagentSpawnToolName(toolName) {
		return
	}
	logPath := extractACPLogFilePath(rawOut, t.wslDistro)
	if logPath == "" {
		return
	}
	agentID := extractACPSubagentID(rawOut)
	if agentID == "" {
		agentID = strings.TrimSpace(toolCallID)
	}
	t.watcher.Start(agentID, func(ctx context.Context) {
		t.runTail(ctx, agentID, logPath)
	})
}

func extractACPSubagentID(raw json.RawMessage) string {
	var found string
	adapters.WalkJSONMaps(raw, 5, func(tv map[string]any) bool {
		if id := adapters.FirstStringField(tv, "conversationId", "conversation_id", "agent_id", "agentId", "subagent_id"); id != "" {
			found = id
			return false
		}
		for _, k := range []string{"text", "output", "content", "result"} {
			if s, ok := tv[k].(string); ok {
				if sub := extractEmbeddedJSONMap(s); sub != nil {
					if id := adapters.FirstStringField(sub, "conversationId", "conversation_id", "agent_id", "agentId", "subagent_id"); id != "" {
						found = id
						return false
					}
				}
			}
		}
		return true
	})
	if found == "" {
		var rawStr string
		if json.Unmarshal(raw, &rawStr) == nil {
			if sub := extractEmbeddedJSONMap(rawStr); sub != nil {
				found = adapters.FirstStringField(sub, "conversationId", "conversation_id", "agent_id", "agentId", "subagent_id")
			}
		}
	}
	return found
}

func extractEmbeddedJSONMap(s string) map[string]any {
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start < 0 || end <= start {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(s[start:end+1]), &m) == nil && m != nil {
		return m
	}
	return nil
}

func (t *acpSubagentTailer) runTail(ctx context.Context, agentID, logPath string) {
	ticker := time.NewTicker(acpSubagentPollInterval)
	defer ticker.Stop()

	tailer := adapters.JSONLTailer{MaxLineBytes: acpSubagentMaxLineBytes}
	idleTicks := 0
	var st acpSubagentTailState

	step := func() bool {
		progressed, err := tailer.ReadNewLines(logPath, func(idx int, trimmed []byte) {
			t.parseTranscriptLine(agentID, idx, trimmed, &st)
		})
		if err != nil {
			idleTicks++
			return idleTicks < 20
		}
		if progressed {
			idleTicks = 0
		} else {
			idleTicks++
		}
		return idleTicks < acpSubagentIdleTicks
	}

	step()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !step() {
				return
			}
		}
	}
}

type acpSubagentTailState struct {
	sentToParent bool
	emittedDone  bool
}

func (t *acpSubagentTailer) parseTranscriptLine(agentID string, idx int, line []byte, st *acpSubagentTailState) {
	var rec map[string]any
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	sessID := ""
	if t.sessionIDFn != nil {
		sessID = t.sessionIDFn()
	}
	typ := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "type", "kind", "event")))
	role := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "role")))
	text := adapters.FirstStringField(rec, "text", "content", "delta", "thinking", "thought")
	itemID := adapters.FirstStringField(rec, "id", "item_id", "tool_call_id", "call_id")
	if itemID == "" {
		if stepIdx, ok := rec["step_index"].(float64); ok && stepIdx >= 0 {
			itemID = agentID + ":s:" + strconv.Itoa(int(stepIdx))
		} else {
			itemID = agentID + ":l:" + strconv.Itoa(idx)
		}
	}
	if typ == "planner_response" {
		if thinking := adapters.FirstStringField(rec, "thinking", "thought"); thinking != "" {
			t.emit(adapters.SessionEvent{
				Kind:            adapters.EventThinkingDelta,
				SessionID:       sessID,
				ItemID:          agentID + ":think:" + itemID,
				ProducerAgentID: agentID,
				Delta:           thinking,
			})
		}
		if content := adapters.FirstStringField(rec, "content", "text"); content != "" {
			t.emit(adapters.SessionEvent{
				Kind:            adapters.EventTextDelta,
				SessionID:       sessID,
				ItemID:          agentID + ":text:" + itemID,
				ProducerAgentID: agentID,
				Delta:           content,
			})
		}
		status := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "status")))
		hasToolCalls := hasNonEmptySlice(rec["tool_calls"])
		if status == "done" && !hasToolCalls && st != nil && st.sentToParent && !st.emittedDone {
			st.emittedDone = true
			t.emit(adapters.SessionEvent{
				Kind:            adapters.EventTurnCompleted,
				SessionID:       sessID,
				ProducerAgentID: agentID,
				StopReason:      "done",
			})
		}
		return
	}
	if typ == "generic" {
		content := adapters.FirstStringField(rec, "content", "text")
		if strings.Contains(content, "Message sent to \"") {
			if st != nil {
				st.sentToParent = true
				if !st.emittedDone {
					st.emittedDone = true
					t.emit(adapters.SessionEvent{
						Kind:            adapters.EventTurnCompleted,
						SessionID:       sessID,
						ProducerAgentID: agentID,
						StopReason:      "done",
					})
				}
			}
		}
		return
	}
	switch {
	case strings.Contains(typ, "think") || strings.Contains(typ, "reason") || role == "reasoning":
		if text != "" {
			t.emit(adapters.SessionEvent{
				Kind:            adapters.EventThinkingDelta,
				SessionID:       sessID,
				ItemID:          agentID + ":think:" + itemID,
				ProducerAgentID: agentID,
				Delta:           text,
			})
		}
	case strings.Contains(typ, "tool_call") || strings.Contains(typ, "tool_use"):
		name := adapters.FirstStringField(rec, "tool_name", "name", "tool")
		rawIn, _ := json.Marshal(rec["input"])
		t.emit(adapters.SessionEvent{
			Kind:            adapters.EventToolStart,
			SessionID:       sessID,
			ItemID:          agentID + ":" + itemID,
			ProducerAgentID: agentID,
			ToolName:        name,
			RawInput:        rawIn,
		})
	case strings.Contains(typ, "tool_result"):
		name := adapters.FirstStringField(rec, "tool_name", "name", "tool")
		rawOut, _ := json.Marshal(rec["output"])
		isErr, _ := rec["is_error"].(bool)
		t.emit(adapters.SessionEvent{
			Kind:            adapters.EventToolEnd,
			SessionID:       sessID,
			ItemID:          agentID + ":" + itemID,
			ProducerAgentID: agentID,
			ToolName:        name,
			RawOutput:       rawOut,
			IsError:         isErr,
		})
	case role == "assistant" || strings.Contains(typ, "assistant") || strings.Contains(typ, "message"):
		if text != "" {
			t.emit(adapters.SessionEvent{
				Kind:            adapters.EventTextDelta,
				SessionID:       sessID,
				ItemID:          agentID + ":text:" + itemID,
				ProducerAgentID: agentID,
				Delta:           text,
			})
		}
	}
}

func hasNonEmptySlice(v any) bool {
	if s, ok := v.([]any); ok {
		return len(s) > 0
	}
	return false
}

func extractACPLogFilePath(raw json.RawMessage, wslDistro string) string {
	tryURI := func(rawURI string) string {
		if rawURI == "" {
			return ""
		}
		local, checkRoot := resolveACPLogFilePath(rawURI, wslDistro)
		if local == "" {
			return ""
		}
		if checkRoot != "" && ensureNoSymlinkPath(checkRoot, local) != nil {
			return ""
		}
		info, err := os.Lstat(local)
		if err == nil && !pathguard.IsSymlinkOrReparsePoint(info) && info.Mode().IsRegular() {
			return local
		}
		return ""
	}
	var found string
	adapters.WalkJSONMaps(raw, 5, func(tv map[string]any) bool {
		if p := tryURI(adapters.FirstStringField(tv, "logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path")); p != "" {
			found = p
			return false
		}
		for _, k := range []string{"text", "output", "content", "result"} {
			if s, ok := tv[k].(string); ok {
				if sub := extractEmbeddedJSONMap(s); sub != nil {
					if p := tryURI(adapters.FirstStringField(sub, "logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path")); p != "" {
						found = p
						return false
					}
				}
			}
		}
		return true
	})
	if found == "" {
		var rawStr string
		if json.Unmarshal(raw, &rawStr) == nil {
			if sub := extractEmbeddedJSONMap(rawStr); sub != nil {
				found = tryURI(adapters.FirstStringField(sub, "logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path"))
			}
		}
	}
	return found
}

func decodeLocalFileURI(raw, wslDistro string) string {
	local, _ := resolveACPLogFilePath(raw, wslDistro)
	return local
}

func resolveACPLogFilePath(raw, wslDistro string) (string, string) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\x00\r\n") {
		return "", ""
	}
	distro := strings.TrimSpace(wslDistro)
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", ""
		}
		p := u.Path
		if strings.ContainsAny(p, "\x00\r\n") {
			return "", ""
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			if strings.EqualFold(u.Host, "wsl.localhost") || strings.EqualFold(u.Host, "wsl$") {
				unc := `\\` + u.Host + filepath.FromSlash(p)
				return resolveACPWSLUNCPath(unc, distro)
			}
			return "", ""
		}
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			return filepath.Clean(filepath.FromSlash(p[1:])), ""
		}
		if distro != "" && strings.HasPrefix(p, "/") {
			return mapACPWSLPosixPath(p, distro)
		}
		local := filepath.FromSlash(p)
		if !filepath.IsAbs(local) {
			return "", ""
		}
		return filepath.Clean(local), ""
	}
	if distro != "" {
		if wspath.IsWSLUNC(s) {
			return resolveACPWSLUNCPath(s, distro)
		}
		if strings.HasPrefix(s, "/") {
			return mapACPWSLPosixPath(s, distro)
		}
	}
	if filepath.IsAbs(s) {
		return filepath.Clean(s), ""
	}
	return "", ""
}

func resolveACPWSLUNCPath(raw, distro string) (string, string) {
	if distro == "" {
		return "", ""
	}
	u, ok := wspath.ParseWSLUNC(raw)
	if !ok || !strings.EqualFold(u.Distro, distro) {
		return "", ""
	}
	return mapACPWSLPosixPath(u.LinuxPath, distro)
}

func mapACPWSLPosixPath(posixPath, wslDistro string) (string, string) {
	distro := strings.TrimSpace(wslDistro)
	if distro == "" || strings.ContainsAny(distro, `/\:`+"\x00\r\n") || distro == "." || distro == ".." {
		return "", ""
	}
	trimmed := strings.TrimSpace(posixPath)
	if !strings.HasPrefix(trimmed, "/") || strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", ""
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, `\`, "/"), "/") {
		if seg == ".." {
			return "", ""
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "" || cleaned == "/" {
		return "", ""
	}
	if runtime.GOOS == "windows" {
		if hostMount, ok := wslMountPathToWindows(cleaned); ok {
			return filepath.Clean(hostMount), ""
		}
	}
	wslRoot := filepath.Clean(acpWSLDistroRootFunc(distro))
	rel := strings.TrimPrefix(cleaned, "/")
	target := filepath.Clean(filepath.Join(wslRoot, filepath.FromSlash(rel)))
	if !pathguard.IsStrictlyWithinRoot(wslRoot, target) {
		return "", ""
	}
	return target, wslRoot
}
