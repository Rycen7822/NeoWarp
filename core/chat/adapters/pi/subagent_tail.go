package pi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	piSubagentPollInterval    = 400 * time.Millisecond
	piSubagentMaxPollInterval = 2 * time.Second
	piSubagentIdleTicks       = 150
	piSubagentMissingTicks    = 20
	piSubagentMaxLineBytes    = 4 << 20
)

type piSubagentTarget struct {
	agentID     string
	sessionFile string
}

type piSubagentTailer struct {
	watcher      *adapters.SubagentWatcher
	wslDistro    string
	agentDir     string
	sessionIDFn  func() string
	emit         func(adapters.SessionEvent)
	pollEvery    time.Duration
	maxPollEvery time.Duration
	missingTicks int
}

func newPiSubagentTailer(
	ctx context.Context,
	cfg adapters.SessionConfig,
	sessionIDFn func() string,
	emit func(adapters.SessionEvent),
) *piSubagentTailer {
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
		watcher:     adapters.NewSubagentWatcher(ctx),
		wslDistro:   strings.TrimSpace(cfg.WSLDistro),
		agentDir:    agentDir,
		sessionIDFn: sessionIDFn,
		emit:        emit,
		pollEvery:   piSubagentPollInterval,
	}
}

func (t *piSubagentTailer) stopAll() {
	if t != nil {
		t.watcher.StopAll()
	}
}

func (t *piSubagentTailer) observeTool(toolName string, rawIn, rawOut json.RawMessage) {
	if t == nil || t.emit == nil {
		return
	}
	base := adapters.NormalizeToolBaseName(toolName)
	if adapters.IsSubagentKillToolName(base) || base == "subagents_list" || base == "list_agents" || base == "list_subagents" {
		return
	}
	if !adapters.IsSubagentSpawnToolName(base) && !strings.HasPrefix(base, "subagents_") && base != "codemode" {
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
	rawFile := strings.TrimSpace(target.sessionFile)
	t.watcher.Start(id, func(ctx context.Context) {
		t.runTail(ctx, id, rawFile)
	})
}

func (t *piSubagentTailer) pollBounds() (base, maxDelay time.Duration) {
	base = t.pollEvery
	if base <= 0 {
		base = piSubagentPollInterval
	}
	maxDelay = t.maxPollEvery
	if maxDelay <= 0 {
		if base < piSubagentPollInterval {
			maxDelay = base
		} else {
			maxDelay = max(piSubagentMaxPollInterval, base)
		}
	} else if maxDelay < base {
		maxDelay = base
	}
	return base, maxDelay
}

func nextPiPollBackoff(cur, base, maxDelay time.Duration) time.Duration {
	if cur <= 0 {
		return base
	}
	next := cur * 2
	if next > maxDelay {
		return maxDelay
	}
	return next
}

func (t *piSubagentTailer) runTail(ctx context.Context, agentID, rawSessionFile string) {
	base, maxDelay := t.pollBounds()
	missingLimit := t.missingTicks
	if missingLimit <= 0 {
		missingLimit = piSubagentMissingTicks
	}
	missingDuration := time.Duration(missingLimit) * base
	idleDuration := time.Duration(piSubagentIdleTicks) * base

	state := &piJSONLTailState{
		agentID:   agentID,
		toolNames: make(map[string]string),
	}
	resolvedPath := t.resolveSessionPath(agentID, rawSessionFile)
	var idleElapsed time.Duration
	var lastSize int64 = -1
	var lastMod time.Time

	step := func(elapsed time.Duration) (keepGoing bool, progressed bool) {
		if resolvedPath == "" {
			resolvedPath = t.resolveSessionPath(agentID, rawSessionFile)
		}
		if resolvedPath == "" {
			idleElapsed += elapsed
			return idleElapsed < missingDuration, false
		}
		info, err := os.Stat(resolvedPath)
		if err == nil && info.Size() == lastSize && info.ModTime().Equal(lastMod) && info.Size() == state.tailer.Offset {
			progressed = false
		} else {
			progressed = t.readNewLines(resolvedPath, state)
			if err == nil {
				lastSize = info.Size()
				lastMod = info.ModTime()
			}
		}
		if progressed {
			idleElapsed = 0
		} else {
			idleElapsed += elapsed
		}
		return idleElapsed < idleDuration, progressed
	}

	curDelay := base
	keep, prog := step(base)
	if !keep {
		return
	}
	if prog {
		curDelay = base
	} else {
		curDelay = nextPiPollBackoff(curDelay, base, maxDelay)
	}
	timer := time.NewTimer(curDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			keep, prog = step(curDelay)
			if !keep {
				return
			}
			if prog {
				curDelay = base
			} else {
				curDelay = nextPiPollBackoff(curDelay, base, maxDelay)
			}
			timer.Reset(curDelay)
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
	tailer    adapters.JSONLTailer
	toolNames map[string]string
}

func (t *piSubagentTailer) readNewLines(path string, st *piJSONLTailState) bool {
	if st.tailer.MaxLineBytes == 0 {
		st.tailer.MaxLineBytes = piSubagentMaxLineBytes
	}
	progressed, _ := st.tailer.ReadNewLines(path, func(_ int, trimmed []byte) {
		t.parseAndEmitJSONLLine(trimmed, st)
	})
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
			msgID = st.agentID + "-m-" + string(rune('a'+(st.tailer.LineIdx%26)))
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
	seen := make(map[string]piSubagentTarget)
	adapters.WalkJSONMaps(raw, 6, func(tv map[string]any) bool {
		aid := adapters.FirstStringField(tv, "agent_id", "agentId")
		sfile := adapters.FirstStringField(tv, "session_file", "sessionFile")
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
		return true
	})
	out := make([]piSubagentTarget, 0, len(seen))
	for _, target := range seen {
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].agentID < out[j].agentID })
	return out
}
