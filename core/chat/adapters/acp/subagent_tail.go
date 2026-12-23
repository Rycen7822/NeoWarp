package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	acpSubagentPollInterval = 400 * time.Millisecond
	acpSubagentIdleTicks    = 120
	acpSubagentMaxLineBytes = 4 << 20
)

type acpSubagentTailer struct {
	mu          sync.Mutex
	watched     map[string]context.CancelFunc
	sessionIDFn func() string
	emit        func(adapters.SessionEvent)
	ctx         context.Context
	cancel      context.CancelFunc
}

func newACPSubagentTailer(sessionIDFn func() string, emit func(adapters.SessionEvent)) *acpSubagentTailer {
	ctx, cancel := context.WithCancel(context.Background())
	return &acpSubagentTailer{
		watched:     make(map[string]context.CancelFunc),
		sessionIDFn: sessionIDFn,
		emit:        emit,
		ctx:         ctx,
		cancel:      cancel,
	}
}

func (t *acpSubagentTailer) stopAll() {
	if t == nil {
		return
	}
	t.cancel()
	t.mu.Lock()
	for id, fn := range t.watched {
		fn()
		delete(t.watched, id)
	}
	t.mu.Unlock()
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
	t.mu.Lock()
	if _, exists := t.watched[toolCallID]; exists || t.ctx.Err() != nil {
		t.mu.Unlock()
		return
	}
	watchCtx, cancel := context.WithCancel(t.ctx)
	t.watched[toolCallID] = cancel
	t.mu.Unlock()

	go t.runTail(watchCtx, toolCallID, logPath)
}

func (t *acpSubagentTailer) runTail(ctx context.Context, agentID, logPath string) {
	defer func() {
		t.mu.Lock()
		delete(t.watched, agentID)
		t.mu.Unlock()
	}()
	ticker := time.NewTicker(acpSubagentPollInterval)
	defer ticker.Stop()

	var offset int64
	lineIdx := 0
	idleTicks := 0

	step := func() bool {
		f, err := os.Open(logPath)
		if err != nil {
			idleTicks++
			return idleTicks < 20
		}
		info, statErr := f.Stat()
		if statErr != nil || info.Size() <= offset {
			_ = f.Close()
			idleTicks++
			return idleTicks < acpSubagentIdleTicks
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			_ = f.Close()
			return false
		}
		r := bufio.NewReaderSize(f, 64*1024)
		progressed := false
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 && line[len(line)-1] == '\n' {
				offset += int64(len(line))
				lineIdx++
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 && len(trimmed) <= acpSubagentMaxLineBytes {
					t.parseTranscriptLine(agentID, lineIdx, trimmed)
					progressed = true
				}
			}
			if err != nil {
				break
			}
		}
		_ = f.Close()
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
	typ := strings.ToLower(strings.TrimSpace(firstACPString(rec, "type", "kind", "event")))
	role := strings.ToLower(strings.TrimSpace(firstACPString(rec, "role")))
	text := firstACPString(rec, "text", "content", "delta", "thinking", "thought")
	itemID := firstACPString(rec, "id", "item_id", "tool_call_id", "call_id")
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
		name := firstACPString(rec, "tool_name", "name", "tool")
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
		name := firstACPString(rec, "tool_name", "name", "tool")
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
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var root any
	if json.Unmarshal(trimmed, &root) != nil {
		return ""
	}
	var found string
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if found != "" || depth > 5 || v == nil {
			return
		}
		switch tv := v.(type) {
		case string:
			s := strings.TrimSpace(tv)
			if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
				var nested any
				if json.Unmarshal([]byte(s), &nested) == nil {
					walk(nested, depth+1)
				}
			}
		case []any:
			for _, elem := range tv {
				walk(elem, depth+1)
			}
		case map[string]any:
			if rawURI := firstACPString(tv, "logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path"); rawURI != "" {
				if local := decodeLocalFileURI(rawURI); local != "" {
					if info, err := os.Stat(local); err == nil && !info.IsDir() {
						found = local
						return
					}
				}
			}
			for _, child := range tv {
				walk(child, depth+1)
			}
		}
	}
	walk(root, 0)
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

func firstACPString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
