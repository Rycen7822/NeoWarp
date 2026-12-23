package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	piSubagentPollInterval = 400 * time.Millisecond
	piSubagentIdleTicks    = 150
	piSubagentMaxLineBytes = 4 << 20
)

type piSubagentTarget struct {
	agentID     string
	sessionFile string
}

type piSubagentTailer struct {
	mu          sync.Mutex
	watched     map[string]context.CancelFunc
	wslDistro   string
	agentDir    string
	sessionIDFn func() string
	emit        func(adapters.SessionEvent)
	parentCtx   context.Context
	pollEvery   time.Duration
}

func newPiSubagentTailer(
	ctx context.Context,
	cfg adapters.SessionConfig,
	sessionIDFn func() string,
	emit func(adapters.SessionEvent),
) *piSubagentTailer {
	if ctx == nil {
		ctx = context.Background()
	}
	agentDir := strings.TrimSpace(cfg.Env["PI_CODING_AGENT_DIR"])
	if agentDir == "" && strings.TrimSpace(cfg.WSLDistro) == "" {
		agentDir = strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
		if agentDir == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				agentDir = filepath.Join(home, ".pi", "agent")
			}
		}
	}
	return &piSubagentTailer{
		watched:     make(map[string]context.CancelFunc),
		wslDistro:   strings.TrimSpace(cfg.WSLDistro),
		agentDir:    agentDir,
		sessionIDFn: sessionIDFn,
		emit:        emit,
		parentCtx:   ctx,
		pollEvery:   piSubagentPollInterval,
	}
}

func (t *piSubagentTailer) stopAll() {
	if t == nil {
		return
	}
	t.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(t.watched))
	for id, fn := range t.watched {
		cancels = append(cancels, fn)
		delete(t.watched, id)
	}
	t.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (t *piSubagentTailer) observeTool(toolName string, rawIn, rawOut json.RawMessage) {
	if t == nil || t.emit == nil {
		return
	}
	low := strings.ToLower(strings.TrimSpace(toolName))
	if !strings.HasPrefix(low, "subagents_") && low != "codemode" && low != "subagent" && low != "agent" {
		return
	}
	var targets []piSubagentTarget
	targets = append(targets, extractPiSubagentTargets(rawOut)...)
	targets = append(targets, extractPiSubagentTargets(rawIn)...)
	for _, target := range targets {
		t.ensureWatching(target)
	}
}

func (t *piSubagentTailer) ensureWatching(target piSubagentTarget) {
	id := strings.TrimSpace(target.agentID)
	if id == "" {
		return
	}
	t.mu.Lock()
	if _, exists := t.watched[id]; exists {
		t.mu.Unlock()
		return
	}
	if t.parentCtx.Err() != nil {
		t.mu.Unlock()
		return
	}
	watchCtx, cancel := context.WithCancel(t.parentCtx)
	t.watched[id] = cancel
	t.mu.Unlock()

	go t.runTail(watchCtx, id, strings.TrimSpace(target.sessionFile))
}

func (t *piSubagentTailer) runTail(ctx context.Context, agentID, rawSessionFile string) {
	defer func() {
		t.mu.Lock()
		delete(t.watched, agentID)
		t.mu.Unlock()
	}()
	interval := t.pollEvery
	if interval <= 0 {
		interval = piSubagentPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	state := &piJSONLTailState{
		agentID:   agentID,
		toolNames: make(map[string]string),
	}
	resolvedPath := t.resolveSessionPath(agentID, rawSessionFile)
	idleTicks := 0

	step := func() bool {
		if resolvedPath == "" {
			resolvedPath = t.resolveSessionPath(agentID, rawSessionFile)
		}
		if resolvedPath == "" {
			return false
		}
		progressed := t.readNewLines(resolvedPath, state)
		if progressed {
			idleTicks = 0
		} else {
			idleTicks++
		}
		return idleTicks < piSubagentIdleTicks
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

func (t *piSubagentTailer) resolveSessionPath(agentID, rawFile string) string {
	if rawFile != "" {
		mapped := mapPiPathToLocal(rawFile, t.wslDistro)
		if info, err := os.Stat(mapped); err == nil && !info.IsDir() {
			return mapped
		}
	}
	dir := t.resolveAgentSessionsDir(agentID)
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var names []string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".jsonl") {
			names = append(names, ent.Name())
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return filepath.Join(dir, names[len(names)-1])
}

func (t *piSubagentTailer) resolveAgentSessionsDir(agentID string) string {
	if t.agentDir != "" {
		base := mapPiPathToLocal(t.agentDir, t.wslDistro)
		return filepath.Join(base, "metis", "subagent", "agents", agentID, "sessions")
	}
	if t.wslDistro == "" {
		return ""
	}
	homeRoot := `\\wsl.localhost\` + t.wslDistro + `\home`
	users, err := os.ReadDir(homeRoot)
	if err != nil {
		return ""
	}
	for _, u := range users {
		if !u.IsDir() {
			continue
		}
		cand := filepath.Join(homeRoot, u.Name(), ".pi", "agent", "metis", "subagent", "agents", agentID, "sessions")
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			return cand
		}
	}
	return ""
}

func mapPiPathToLocal(rawPath, wslDistro string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return ""
	}
	if wslDistro != "" && strings.HasPrefix(p, "/") {
		return `\\wsl.localhost\` + wslDistro + filepath.FromSlash(p)
	}
	return p
}

type piJSONLTailState struct {
	agentID   string
	offset    int64
	lineIdx   int
	toolNames map[string]string
}

func (t *piSubagentTailer) readNewLines(path string, st *piJSONLTailState) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Size() <= st.offset {
		return false
	}
	if _, err := f.Seek(st.offset, io.SeekStart); err != nil {
		return false
	}
	r := bufio.NewReaderSize(f, 64*1024)
	progressed := false
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			st.offset += int64(len(line))
			st.lineIdx++
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && len(trimmed) <= piSubagentMaxLineBytes {
				t.parseAndEmitJSONLLine(trimmed, st)
				progressed = true
			}
		}
		if err != nil {
			break
		}
	}
	return progressed
}

func (t *piSubagentTailer) parseAndEmitJSONLLine(line []byte, st *piJSONLTailState) {
	var rec struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Message struct {
			Role       string          `json:"role"`
			ToolCallID string          `json:"toolCallId"`
			ToolName   string          `json:"toolName"`
			IsError    bool            `json:"isError"`
			Content    json.RawMessage `json:"content"`
			Details    json.RawMessage `json:"details"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "message" {
		return
	}
	sessID := ""
	if t.sessionIDFn != nil {
		sessID = t.sessionIDFn()
	}
	role := strings.ToLower(strings.TrimSpace(rec.Message.Role))
	switch role {
	case "assistant":
		var blocks []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			return
		}
		msgID := strings.TrimSpace(rec.ID)
		if msgID == "" {
			msgID = st.agentID + "-m-" + string(rune('a'+(st.lineIdx%26)))
		}
		for idx, blk := range blocks {
			switch blk.Type {
			case "thinking":
				if strings.TrimSpace(blk.Thinking) != "" {
					t.emit(adapters.SessionEvent{
						Kind:            adapters.EventThinkingDelta,
						SessionID:       sessID,
						ItemID:          st.agentID + ":think:" + msgID,
						ProducerAgentID: st.agentID,
						Delta:           blk.Thinking,
					})
				}
			case "toolCall":
				tcID := strings.TrimSpace(blk.ID)
				if tcID == "" {
					tcID = st.agentID + ":tc:" + msgID + ":" + string(rune('0'+(idx%10)))
				}
				st.toolNames[tcID] = blk.Name
				fp, diffPatch, added, removed := extractPiToolInputDiff(blk.Name, blk.Arguments)
				t.emit(adapters.SessionEvent{
					Kind:            adapters.EventToolStart,
					SessionID:       sessID,
					ItemID:          tcID,
					ProducerAgentID: st.agentID,
					ToolName:        blk.Name,
					RawInput:        blk.Arguments,
					FilePath:        fp,
					DiffPatch:       diffPatch,
					Added:           added,
					Removed:         removed,
				})
			case "text":
				if strings.TrimSpace(blk.Text) != "" {
					t.emit(adapters.SessionEvent{
						Kind:            adapters.EventTextDelta,
						SessionID:       sessID,
						ItemID:          st.agentID + ":text:" + msgID,
						ProducerAgentID: st.agentID,
						Delta:           blk.Text,
					})
				}
			}
		}
	case "toolresult":
		tcID := strings.TrimSpace(rec.Message.ToolCallID)
		if tcID == "" {
			return
		}
		toolName := strings.TrimSpace(rec.Message.ToolName)
		if toolName == "" {
			toolName = st.toolNames[tcID]
		}
		resultObj := map[string]any{}
		if len(rec.Message.Content) > 0 {
			var contentVal any
			if json.Unmarshal(rec.Message.Content, &contentVal) == nil {
				resultObj["content"] = contentVal
			}
		}
		if len(rec.Message.Details) > 0 {
			var detVal any
			if json.Unmarshal(rec.Message.Details, &detVal) == nil {
				resultObj["details"] = detVal
			}
		}
		rawOut, _ := json.Marshal(resultObj)
		diffPatch, added, removed := extractPiToolOutputDiff(rawOut)
		t.emit(adapters.SessionEvent{
			Kind:            adapters.EventToolEnd,
			SessionID:       sessID,
			ItemID:          tcID,
			ProducerAgentID: st.agentID,
			ToolName:        toolName,
			RawOutput:       rawOut,
			IsError:         rec.Message.IsError,
			DiffPatch:       diffPatch,
			Added:           added,
			Removed:         removed,
		})
	}
}

func extractPiSubagentTargets(raw json.RawMessage) []piSubagentTarget {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var root any
	if json.Unmarshal(trimmed, &root) != nil {
		return nil
	}
	seen := make(map[string]piSubagentTarget)
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 6 || v == nil {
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
			aid := firstPiStringField(tv, "agent_id", "agentId")
			sfile := firstPiStringField(tv, "session_file", "sessionFile")
			if aid != "" {
				prev := seen[aid]
				if prev.agentID == "" {
					prev.agentID = aid
				}
				if prev.sessionFile == "" && sfile != "" {
					prev.sessionFile = sfile
				}
				seen[aid] = prev
			}
			for _, child := range tv {
				walk(child, depth+1)
			}
		}
	}
	walk(root, 0)
	out := make([]piSubagentTarget, 0, len(seen))
	for _, target := range seen {
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].agentID < out[j].agentID })
	return out
}

func firstPiStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
