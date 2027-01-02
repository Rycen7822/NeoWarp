package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	acpWorkflowMaxLogBytes     = 2 << 20
	acpWorkflowParentTailBytes = 256 << 10
	acpWorkflowIdleTicks       = 18000
	acpWorkflowWatcherPrefix   = "__workflow__:"
)

var reACPWorkflowAgentLine = regexp.MustCompile(
	`^- \[agent:[^\]]+\]\s+(.+?):\s+` +
		`(running|done|completed|succeeded|finished|error|failed|errored|cancelled|canceled|stopped|killed)` +
		`\s+\(([A-Za-z0-9._-]{8,64})\)(?::\s*.*)?$`,
)

type acpWorkflowAgentEntry struct {
	role    string
	status  string
	agentID string
}

type acpWorkflowWatch struct {
	key        string
	taskID     string
	logPath    string
	checkRoot  string
	wakeCh     chan struct{}
	doneReason string
	agentIDs   map[string]bool
}

type acpParentWorkflowState struct {
	steps   map[int]bool
	pending int
}

func newACPParentWorkflowState() acpParentWorkflowState {
	return acpParentWorkflowState{steps: make(map[int]bool)}
}

func (s *acpParentWorkflowState) recordWorkflowCall(rec map[string]any, toolCallIdx int) {
	if s == nil {
		return
	}
	if stepIdx, ok := acpRecordStepIndex(rec); ok {
		if s.steps == nil {
			s.steps = make(map[int]bool)
		}
		s.steps[stepIdx+1+toolCallIdx] = true
	}
	s.pending++
}

func (s *acpParentWorkflowState) consumeWorkflowStep(rec map[string]any) bool {
	if s == nil {
		return false
	}
	if stepIdx, ok := acpRecordStepIndex(rec); ok && len(s.steps) > 0 {
		if !s.steps[stepIdx] {
			return false
		}
		delete(s.steps, stepIdx)
		if s.pending > 0 {
			s.pending--
		}
		return true
	}
	if s.pending > 0 {
		s.pending--
		return true
	}
	return false
}

func acpRecordStepIndex(rec map[string]any) (int, bool) {
	if rec == nil {
		return 0, false
	}
	if v, ok := rec["step_index"].(float64); ok && v >= 0 {
		return int(v), true
	}
	return 0, false
}

func (t *acpSubagentTailer) observeWorkflowTool(rawOut json.RawMessage) {
	if t == nil || t.emit == nil {
		return
	}
	taskID, rawURI := extractACPWorkflowTaskFromRaw(rawOut)
	if rawURI != "" {
		if logPath, checkRoot := resolveVerifiedACPLogPath(rawURI, t.wslDistro); logPath != "" {
			t.startWorkflowTaskTail(taskID, logPath, checkRoot)
		}
	}
	t.mu.Lock()
	hasParentFn := t.parentPathFn != nil
	t.mu.Unlock()
	if hasParentFn {
		t.ensureParentTail()
		if t.parentWakeCh != nil {
			select {
			case t.parentWakeCh <- struct{}{}:
			default:
			}
		}
	}
}

func extractACPWorkflowTaskFromRaw(raw json.RawMessage) (taskID, logURI string) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", ""
	}
	adapters.WalkJSONMaps(raw, 5, func(m map[string]any) bool {
		if taskID == "" {
			taskID = adapters.FirstStringField(m, "taskId", "task_id")
		}
		if logURI == "" {
			logURI = adapters.FirstStringField(m, "taskLogUri", "task_log_uri", "logUri", "log_uri")
		}
		for _, k := range []string{"text", "output", "content", "result"} {
			if s, ok := m[k].(string); ok && s != "" {
				tid, uri := extractACPWorkflowTaskInfo(s)
				if taskID == "" && tid != "" {
					taskID = tid
				}
				if logURI == "" && uri != "" {
					logURI = uri
				}
			}
		}
		return taskID == "" || logURI == ""
	})
	if logURI == "" {
		var rawStr string
		if json.Unmarshal(raw, &rawStr) == nil && rawStr != "" {
			tid, uri := extractACPWorkflowTaskInfo(rawStr)
			if taskID == "" {
				taskID = tid
			}
			logURI = uri
		}
	}
	return strings.TrimSpace(taskID), strings.TrimSpace(logURI)
}

func extractACPWorkflowTaskInfo(text string) (taskID, logURI string) {
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	for _, rawLine := range strings.Split(norm, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		low := strings.ToLower(line)
		if taskID == "" {
			if idx := strings.Index(low, "task id:"); idx >= 0 {
				cand := strings.TrimSpace(line[idx+len("task id:"):])
				if fields := strings.Fields(cand); len(fields) > 0 {
					taskID = strings.Trim(fields[0], `"'.,;`)
				}
			}
		}
		if logURI == "" {
			for _, pfx := range []string{"task logs are available at:", "log:"} {
				if idx := strings.Index(low, pfx); idx >= 0 {
					cand := strings.TrimSpace(line[idx+len(pfx):])
					if fields := strings.Fields(cand); len(fields) > 0 {
						tok := strings.Trim(fields[0], `"'<>.,;`)
						if strings.HasPrefix(strings.ToLower(tok), "file://") || filepath.IsAbs(tok) || strings.HasPrefix(tok, "/") {
							logURI = tok
							break
						}
					}
				}
			}
		}
		if taskID != "" && logURI != "" {
			break
		}
	}
	return taskID, logURI
}

func normalizeWorkflowAgentStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running":
		return "running"
	case "done", "completed", "succeeded", "finished":
		return "done"
	case "error", "failed", "errored":
		return "failed"
	case "cancelled", "canceled", "stopped", "killed":
		return "stopped"
	default:
		return ""
	}
}

func parseWorkflowTaskLog(data []byte) (entries []acpWorkflowAgentEntry, hasOutput bool) {
	norm := strings.ReplaceAll(string(data), "\r\n", "\n")
	idxByID := make(map[string]int)
	for _, rawLine := range strings.Split(norm, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "Output:" {
			hasOutput = true
			break
		}
		if !strings.HasPrefix(trimmed, "- [agent:") {
			continue
		}
		m := reACPWorkflowAgentLine.FindStringSubmatch(trimmed)
		if len(m) != 4 {
			continue
		}
		role := strings.TrimSpace(m[1])
		status := normalizeWorkflowAgentStatus(m[2])
		agentID := strings.TrimSpace(m[3])
		if status == "" || !isSafeAgySessionID(agentID) {
			continue
		}
		if role == "" {
			role = agentID
		}
		ent := acpWorkflowAgentEntry{role: role, status: status, agentID: agentID}
		if prevIdx, ok := idxByID[agentID]; ok {
			entries[prevIdx] = ent
		} else {
			idxByID[agentID] = len(entries)
			entries = append(entries, ent)
		}
	}
	return entries, hasOutput
}

func deriveWorkflowChildLogPath(taskLogPath, checkRoot, childID string) (string, string) {
	cid := strings.TrimSpace(childID)
	if !isSafeAgySessionID(cid) || strings.TrimSpace(taskLogPath) == "" {
		return "", ""
	}
	tasksDir := filepath.Dir(filepath.Clean(taskLogPath))
	if !strings.EqualFold(filepath.Base(tasksDir), "tasks") {
		return "", ""
	}
	sysGenDir := filepath.Dir(tasksDir)
	if !strings.EqualFold(filepath.Base(sysGenDir), ".system_generated") {
		return "", ""
	}
	parentSessDir := filepath.Dir(sysGenDir)
	brainRoot := filepath.Dir(parentSessDir)
	if brainRoot == "" || brainRoot == "." || brainRoot == parentSessDir {
		return "", ""
	}
	childLog := filepath.Clean(filepath.Join(brainRoot, cid, ".system_generated", "logs", "transcript.jsonl"))
	if !pathguard.IsStrictlyWithinRoot(brainRoot, childLog) {
		return "", ""
	}
	if checkRoot != "" {
		if !pathguard.IsStrictlyWithinRoot(checkRoot, childLog) {
			return "", ""
		}
		dir := filepath.Dir(childLog)
		for dir != "" && dir != checkRoot && dir != filepath.Dir(dir) {
			if _, serr := os.Lstat(dir); serr == nil {
				if ensureNoSymlinkPath(checkRoot, dir) != nil {
					return "", ""
				}
				break
			}
			dir = filepath.Dir(dir)
		}
	}
	return childLog, checkRoot
}

func readSafeWorkflowLogFile(logPath, checkRoot string) ([]byte, os.FileInfo, error) {
	info, err := os.Lstat(logPath)
	if err != nil {
		return nil, nil, err
	}
	if !isSafeRegularLogFile(info, checkRoot, logPath) {
		return nil, info, os.ErrPermission
	}
	f, err := os.Open(logPath)
	if err != nil {
		return nil, info, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, acpWorkflowMaxLogBytes))
	return data, info, err
}

func (t *acpSubagentTailer) startWorkflowTaskTail(taskID, logPath, checkRoot string) {
	cleanPath := filepath.Clean(strings.TrimSpace(logPath))
	if t == nil || t.emit == nil || cleanPath == "" || cleanPath == "." {
		return
	}
	cleanTaskID := strings.TrimSpace(taskID)
	t.mu.Lock()
	if t.workflows == nil {
		t.workflows = make(map[string]*acpWorkflowWatch)
	}
	if t.workflowByPath == nil {
		t.workflowByPath = make(map[string]string)
	}
	if existingKey, ok := t.workflowByPath[cleanPath]; ok {
		if existing := t.workflows[existingKey]; existing != nil {
			if existing.taskID == "" && cleanTaskID != "" {
				existing.taskID = cleanTaskID
			}
			t.mu.Unlock()
			return
		}
	}
	key := cleanTaskID
	if key == "" {
		key = cleanPath
	}
	if existing := t.workflows[key]; existing != nil {
		t.mu.Unlock()
		return
	}
	wf := &acpWorkflowWatch{
		key:       key,
		taskID:    cleanTaskID,
		logPath:   cleanPath,
		checkRoot: checkRoot,
		wakeCh:    make(chan struct{}, 1),
		agentIDs:  make(map[string]bool),
	}
	t.workflows[key] = wf
	t.workflowByPath[cleanPath] = key
	t.mu.Unlock()

	started := t.watcher.Start(acpWorkflowWatcherPrefix+key, func(ctx context.Context) {
		defer t.cleanupWorkflowWatch(wf)
		t.runWorkflowTaskTail(ctx, wf)
	})
	if !started {
		t.cleanupWorkflowWatch(wf)
	}
}

func (t *acpSubagentTailer) cleanupWorkflowWatch(wf *acpWorkflowWatch) {
	if t == nil || wf == nil {
		return
	}
	t.mu.Lock()
	if t.workflows[wf.key] == wf {
		delete(t.workflows, wf.key)
	}
	if t.workflowByPath[wf.logPath] == wf.key {
		delete(t.workflowByPath, wf.logPath)
	}
	t.mu.Unlock()
}

func (t *acpSubagentTailer) finishMatchingWorkflows(content, stopReason string) {
	if t == nil {
		return
	}
	reason := strings.TrimSpace(stopReason)
	if reason == "" {
		reason = "done"
	}
	var wakeList []chan struct{}
	t.mu.Lock()
	for _, wf := range t.workflows {
		if wf == nil || wf.taskID == "" {
			continue
		}
		if strings.Contains(content, "sender="+wf.taskID) || strings.Contains(content, `Task id "`+wf.taskID+`"`) {
			if wf.doneReason == "" {
				wf.doneReason = reason
			}
			wakeList = append(wakeList, wf.wakeCh)
		}
	}
	t.mu.Unlock()
	for _, ch := range wakeList {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (t *acpSubagentTailer) workflowDoneReason(wf *acpWorkflowWatch) string {
	t.mu.Lock()
	reason := wf.doneReason
	t.mu.Unlock()
	return reason
}

func (t *acpSubagentTailer) runWorkflowTaskTail(ctx context.Context, wf *acpWorkflowWatch) {
	base, maxDelay := t.pollBounds()
	createWaitLimit := time.Duration(acpSubagentCreateWaitTicks) * base
	idleLimit := time.Duration(acpWorkflowIdleTicks) * base

	var prevSize int64 = -1
	var prevMod time.Time
	var prevData []byte
	var missingElapsed, idleElapsed time.Duration
	var errCount int
	agentStates := make(map[string]string)

	reconcile := func(data []byte) (hasOutput, hasRunning bool) {
		entries, out := parseWorkflowTaskLog(data)
		for _, ent := range entries {
			prev := agentStates[ent.agentID]
			t.mu.Lock()
			wf.agentIDs[ent.agentID] = true
			t.mu.Unlock()
			childLog, childRoot := deriveWorkflowChildLogPath(wf.logPath, wf.checkRoot, ent.agentID)
			if ent.status == "running" {
				if prev != "running" {
					if prev != "" {
						t.clearCompleted(ent.agentID)
					}
					t.emitSubagentRunning(ent.agentID, "", ent.role)
					if childLog != "" {
						t.startChildTail(ent.agentID, childLog, childRoot)
					}
					agentStates[ent.agentID] = "running"
				}
			} else if prev == "" {
				t.emitSubagentRunning(ent.agentID, "", ent.role)
				if childLog != "" {
					t.startChildTailWithDone(ent.agentID, childLog, childRoot, ent.status)
				} else {
					t.emitSubagentCompleted(ent.agentID, ent.status)
				}
				agentStates[ent.agentID] = ent.status
			} else if prev == "running" {
				t.completeChildAgent(ent.agentID, ent.status)
				agentStates[ent.agentID] = ent.status
			}
		}
		for _, st := range agentStates {
			if st == "running" {
				hasRunning = true
				break
			}
		}
		return out, hasRunning
	}

	completeRemaining := func(reason string) {
		for id, st := range agentStates {
			if st == "running" {
				t.completeChildAgent(id, reason)
				agentStates[id] = reason
			}
		}
	}

	runAdaptivePoll(ctx, base, maxDelay, wf.wakeCh, func(elapsed time.Duration) (bool, bool) {
		extDone := t.workflowDoneReason(wf)
		info, lerr := os.Lstat(wf.logPath)
		if lerr != nil {
			if extDone != "" {
				completeRemaining(extDone)
				return false, false
			}
			if os.IsNotExist(lerr) {
				missingElapsed += elapsed
				return missingElapsed < createWaitLimit, false
			}
			errCount++
			return errCount < 20, false
		}
		if !isSafeRegularLogFile(info, wf.checkRoot, wf.logPath) {
			if extDone != "" {
				completeRemaining(extDone)
			}
			return false, false
		}
		errCount = 0

		var progressed, hasOutput, hasRunning bool
		needRead := prevSize != info.Size() || !prevMod.Equal(info.ModTime()) || extDone != ""
		if needRead {
			data, finfo, rerr := readSafeWorkflowLogFile(wf.logPath, wf.checkRoot)
			if rerr != nil {
				if extDone != "" {
					completeRemaining(extDone)
					return false, false
				}
				errCount++
				return errCount < 20, false
			}
			if finfo != nil {
				prevSize = finfo.Size()
				prevMod = finfo.ModTime()
			}
			if !bytes.Equal(data, prevData) {
				prevData = data
				progressed = true
				hasOutput, hasRunning = reconcile(data)
			} else {
				for _, st := range agentStates {
					if st == "running" {
						hasRunning = true
						break
					}
				}
			}
		} else {
			for _, st := range agentStates {
				if st == "running" {
					hasRunning = true
					break
				}
			}
		}

		if extDone != "" {
			completeRemaining(extDone)
			return false, false
		}
		if hasOutput && !hasRunning {
			return false, false
		}
		if progressed || hasRunning {
			idleElapsed = 0
		} else {
			idleElapsed += elapsed
		}
		return idleElapsed < idleLimit, progressed
	})
}

func (t *acpSubagentTailer) resumeActiveWorkflowsFromParentTail(parentPath string) {
	if t == nil || t.emit == nil || strings.TrimSpace(parentPath) == "" {
		return
	}
	f, err := os.Open(parentPath)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return
	}
	start := max(info.Size()-acpWorkflowParentTailBytes, int64(0))
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, acpWorkflowParentTailBytes))
	if err != nil || len(raw) == 0 {
		return
	}
	if start > 0 {
		if nl := bytes.IndexByte(raw, '\n'); nl >= 0 {
			raw = raw[nl+1:]
		} else {
			return
		}
	}

	wfState := newACPParentWorkflowState()
	type activeWF struct {
		taskID   string
		rawURI   string
		fromStep bool
	}
	active := make(map[string]activeWF)
	var order []string
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var rec map[string]any
		if json.Unmarshal(trimmed, &rec) != nil {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "type", "kind")))
		switch typ {
		case "planner_response":
			tcs, _ := rec["tool_calls"].([]any)
			for idx, rawTC := range tcs {
				tc, _ := rawTC.(map[string]any)
				if tc == nil {
					continue
				}
				name := strings.TrimSpace(adapters.FirstStringField(tc, "name", "tool_name", "tool"))
				if adapters.IsWorkflowToolName(name) {
					wfState.recordWorkflowCall(rec, idx)
				}
			}
		case "generic":
			content := adapters.FirstStringField(rec, "content", "text")
			taskID, rawURI := extractACPWorkflowTaskInfo(content)
			if rawURI == "" {
				continue
			}
			matchedStep := wfState.consumeWorkflowStep(rec)
			status := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "status")))
			if !matchedStep && status != "running" {
				continue
			}
			key := taskID
			if key == "" {
				key = rawURI
			}
			if _, exists := active[key]; !exists {
				order = append(order, key)
			}
			active[key] = activeWF{taskID: taskID, rawURI: rawURI, fromStep: matchedStep}
		case "system_message":
			content := adapters.FirstStringField(rec, "content", "text")
			for key, wf := range active {
				if wf.taskID != "" &&
					(strings.Contains(content, "sender="+wf.taskID) || strings.Contains(content, `Task id "`+wf.taskID+`"`)) {
					delete(active, key)
				}
			}
		}
	}

	startedAny := false
	for _, key := range order {
		wf, ok := active[key]
		if !ok {
			continue
		}
		logPath, checkRoot := resolveVerifiedACPLogPath(wf.rawURI, t.wslDistro)
		if logPath == "" {
			continue
		}
		data, _, rerr := readSafeWorkflowLogFile(logPath, checkRoot)
		if rerr != nil {
			continue
		}
		entries, hasOutput := parseWorkflowTaskLog(data)
		if hasOutput || len(entries) == 0 {
			continue
		}
		hasRunning := false
		for _, ent := range entries {
			if ent.status == "running" {
				hasRunning = true
				break
			}
		}
		if !hasRunning {
			continue
		}
		t.startWorkflowTaskTail(wf.taskID, logPath, checkRoot)
		startedAny = true
	}
	if startedAny {
		t.ensureParentTail()
	}
}
