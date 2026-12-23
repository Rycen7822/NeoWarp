package acp

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	acpSubagentPollInterval = 400 * time.Millisecond
	acpSubagentIdleTicks    = 120
	acpSubagentMaxLineBytes = 4 << 20
)

type acpSubagentTailer struct {
	watcher     *adapters.SubagentWatcher
	sessionIDFn func() string
	emit        func(adapters.SessionEvent)
}

func newACPSubagentTailer(sessionIDFn func() string, emit func(adapters.SessionEvent)) *acpSubagentTailer {
	return &acpSubagentTailer{
		watcher:     adapters.NewSubagentWatcher(context.Background()),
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
	low := strings.ToLower(strings.TrimSpace(toolName))
	if !strings.Contains(low, "subagent") && low != "delegate" && low != "agent" {
		return
	}
	logPath := extractACPLogFilePath(rawOut)
	if logPath == "" {
		return
	}
	t.watcher.Start(toolCallID, func(ctx context.Context) {
		t.runTail(ctx, toolCallID, logPath)
	})
}

func (t *acpSubagentTailer) runTail(ctx context.Context, agentID, logPath string) {
	ticker := time.NewTicker(acpSubagentPollInterval)
	defer ticker.Stop()

	tailer := adapters.JSONLTailer{MaxLineBytes: acpSubagentMaxLineBytes}
	idleTicks := 0

	step := func() bool {
		progressed, err := tailer.ReadNewLines(logPath, func(idx int, trimmed []byte) {
			t.parseTranscriptLine(agentID, idx, trimmed)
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

func (t *acpSubagentTailer) parseTranscriptLine(agentID string, idx int, line []byte) {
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
		itemID = agentID + ":l:" + string(rune('a'+(idx%26)))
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

func extractACPLogFilePath(raw json.RawMessage) string {
	var found string
	adapters.WalkJSONMaps(raw, 5, func(tv map[string]any) bool {
		if rawURI := adapters.FirstStringField(tv, "logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path"); rawURI != "" {
			if local := decodeLocalFileURI(rawURI); local != "" {
				if info, err := os.Stat(local); err == nil && !info.IsDir() {
					found = local
					return false
				}
			}
		}
		return true
	})
	return found
}

func decodeLocalFileURI(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		p, err := url.PathUnescape(u.Path)
		if err != nil {
			p = u.Path
		}
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		return filepath.FromSlash(p)
	}
	if filepath.IsAbs(s) {
		return s
	}
	return ""
}
