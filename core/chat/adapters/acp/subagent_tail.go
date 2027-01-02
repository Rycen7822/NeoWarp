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
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	acpSubagentPollInterval      = 400 * time.Millisecond
	acpSubagentMaxPollInterval   = 2 * time.Second
	acpSubagentCreateWaitTicks   = 150
	acpSubagentIdleTicks         = 3000
	acpSubagentPostDoneWaitTicks = 75
	acpSubagentMaxLineBytes      = 4 << 20
	acpParentWatcherKey          = "__parent_transcript__"
)

type acpPendingSubagentLaunch struct {
	toolCallID string
	role       string
	prompt     string
}

type acpSubagentMeta struct {
	aliasID string
	name    string
}

type acpChildControl struct {
	wakeCh     chan struct{}
	doneReason string
}

type acpSubagentTailer struct {
	watcher      *adapters.SubagentWatcher
	wslDistro    string
	sessionIDFn  func() string
	emit         func(adapters.SessionEvent)
	pollEvery    time.Duration
	maxPollEvery time.Duration
	parentWakeCh chan struct{}

	mu              sync.Mutex
	parentPathFn    func() string
	parentInitOff   int64
	parentInitDone  bool
	pendingLaunches []acpPendingSubagentLaunch
	trackedAgents   map[string]bool
	completedAgents map[string]string
	agentMeta       map[string]acpSubagentMeta
	childControls   map[string]*acpChildControl
	childOffsets    map[string]int64
	workflows       map[string]*acpWorkflowWatch
	workflowByPath  map[string]string
}

func newACPSubagentTailer(
	wslDistro string,
	sessionIDFn func() string,
	emit func(adapters.SessionEvent),
) *acpSubagentTailer {
	return &acpSubagentTailer{
		watcher:         adapters.NewSubagentWatcher(context.Background()),
		wslDistro:       strings.TrimSpace(wslDistro),
		sessionIDFn:     sessionIDFn,
		emit:            emit,
		parentWakeCh:    make(chan struct{}, 1),
		trackedAgents:   make(map[string]bool),
		completedAgents: make(map[string]string),
		agentMeta:       make(map[string]acpSubagentMeta),
		childControls:   make(map[string]*acpChildControl),
		childOffsets:    make(map[string]int64),
		workflows:       make(map[string]*acpWorkflowWatch),
		workflowByPath:  make(map[string]string),
	}
}

func (t *acpSubagentTailer) pollBounds() (base, maxDelay time.Duration) {
	base = t.pollEvery
	if base <= 0 {
		base = acpSubagentPollInterval
	}
	maxDelay = t.maxPollEvery
	if maxDelay <= 0 {
		if base < acpSubagentPollInterval {
			return base, base
		}
		return base, max(acpSubagentMaxPollInterval, base)
	}
	return base, max(maxDelay, base)
}

func nextACPPollBackoff(cur, base, maxDelay time.Duration) time.Duration {
	if cur <= 0 {
		return base
	}
	return min(cur*2, maxDelay)
}

type acpFileStatCache struct {
	size int64
	mod  time.Time
}

func (c *acpFileStatCache) unchanged(info os.FileInfo, offset int64) bool {
	return c.size == info.Size() && c.mod.Equal(info.ModTime()) && info.Size() == offset
}

func (c *acpFileStatCache) update(info os.FileInfo) {
	c.size = info.Size()
	c.mod = info.ModTime()
}

func runAdaptivePoll(
	ctx context.Context,
	base, maxDelay time.Duration,
	wakeCh <-chan struct{},
	step func(elapsed time.Duration) (keepGoing, progressed bool),
) {
	curDelay := base
	advance := func(elapsed time.Duration) bool {
		keep, prog := step(elapsed)
		if !keep {
			return false
		}
		if prog {
			curDelay = base
		} else {
			curDelay = nextACPPollBackoff(curDelay, base, maxDelay)
		}
		return true
	}
	if !advance(base) {
		return
	}
	timer := time.NewTimer(curDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-wakeCh:
			if keep, _ := step(0); !keep {
				return
			}
			curDelay = base
			timer.Reset(curDelay)
		case <-timer.C:
			if !advance(curDelay) {
				return
			}
			timer.Reset(curDelay)
		}
	}
}

func (t *acpSubagentTailer) configureParentTranscript(pathFn func() string) {
	if t == nil || pathFn == nil {
		return
	}
	var scanPath string
	t.mu.Lock()
	t.parentPathFn = pathFn
	if !t.parentInitDone {
		if p := strings.TrimSpace(pathFn()); p != "" {
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
				t.parentInitOff = info.Size()
				t.parentInitDone = true
				scanPath = p
			}
		}
	}
	t.mu.Unlock()
	if scanPath != "" {
		t.resumeActiveWorkflowsFromParentTail(scanPath)
	}
}

func (t *acpSubagentTailer) stopAll() {
	if t != nil {
		t.watcher.StopAll()
	}
}

func (t *acpSubagentTailer) observeTool(toolCallID, toolName string, rawOut json.RawMessage) {
	t.observeToolWithInput(toolCallID, toolName, nil, rawOut)
}

func (t *acpSubagentTailer) observeToolWithInput(toolCallID, toolName string, rawIn, rawOut json.RawMessage) {
	if t == nil || t.emit == nil || strings.TrimSpace(toolCallID) == "" {
		return
	}
	if adapters.IsWorkflowToolName(toolName) {
		t.observeWorkflowTool(rawOut)
		return
	}
	if !adapters.IsSubagentSpawnToolName(toolName) {
		return
	}
	cid := strings.TrimSpace(toolCallID)
	role, prompt := extractACPSubagentLaunchMeta(rawIn)

	logPath, checkRoot := extractACPLogFilePathWithRoot(rawOut, t.wslDistro)
	if logPath != "" {
		agentID := extractACPSubagentID(rawOut)
		if agentID == "" {
			agentID = cid
		}
		if agentID != cid {
			t.emitSubagentRunning(agentID, cid, role)
		}
		t.startChildTail(agentID, logPath, checkRoot)
		return
	}

	t.mu.Lock()
	exists := false
	for _, p := range t.pendingLaunches {
		if p.toolCallID == cid {
			exists = true
			break
		}
	}
	if !exists {
		if len(t.pendingLaunches) >= 64 {
			t.pendingLaunches = append([]acpPendingSubagentLaunch(nil), t.pendingLaunches[1:]...)
		}
		t.pendingLaunches = append(t.pendingLaunches, acpPendingSubagentLaunch{
			toolCallID: cid,
			role:       role,
			prompt:     prompt,
		})
	}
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

func (t *acpSubagentTailer) startChildTail(agentID, logPath, checkRoot string) {
	t.startChildTailWithDone(agentID, logPath, checkRoot, "")
}

func (t *acpSubagentTailer) startChildTailWithDone(agentID, logPath, checkRoot, initialDoneReason string) {
	cleanID := strings.TrimSpace(agentID)
	if cleanID == "" || strings.TrimSpace(logPath) == "" {
		return
	}
	reason := strings.TrimSpace(initialDoneReason)
	t.mu.Lock()
	t.trackedAgents[cleanID] = true
	if t.childControls == nil {
		t.childControls = make(map[string]*acpChildControl)
	}
	if existing := t.childControls[cleanID]; existing != nil {
		if reason != "" && existing.doneReason == "" {
			existing.doneReason = reason
			select {
			case existing.wakeCh <- struct{}{}:
			default:
			}
		}
		t.mu.Unlock()
		return
	}
	ctrl := &acpChildControl{
		wakeCh:     make(chan struct{}, 1),
		doneReason: reason,
	}
	t.childControls[cleanID] = ctrl
	initOff := t.childOffsets[cleanID]
	t.mu.Unlock()

	started := t.watcher.Start(cleanID, func(ctx context.Context) {
		defer t.cleanupChildControl(cleanID, ctrl)
		t.runTail(ctx, cleanID, logPath, checkRoot, initOff, ctrl)
	})
	if !started {
		t.cleanupChildControl(cleanID, ctrl)
		if reason != "" {
			t.emitSubagentCompleted(cleanID, reason)
		}
	}
}

func (t *acpSubagentTailer) cleanupChildControl(agentID string, ctrl *acpChildControl) {
	t.mu.Lock()
	if t.childControls[agentID] == ctrl {
		delete(t.childControls, agentID)
	}
	t.mu.Unlock()
}

func (t *acpSubagentTailer) childExternalDoneReason(ctrl *acpChildControl) string {
	if ctrl == nil {
		return ""
	}
	t.mu.Lock()
	reason := ctrl.doneReason
	t.mu.Unlock()
	return reason
}

func (t *acpSubagentTailer) completeChildAgent(agentID, stopReason string) {
	cleanID := strings.TrimSpace(agentID)
	if t == nil || cleanID == "" {
		return
	}
	reason := strings.TrimSpace(stopReason)
	if reason == "" {
		reason = "done"
	}
	t.mu.Lock()
	ctrl := t.childControls[cleanID]
	if ctrl != nil {
		if ctrl.doneReason == "" {
			ctrl.doneReason = reason
		}
		wakeCh := ctrl.wakeCh
		t.mu.Unlock()
		select {
		case wakeCh <- struct{}{}:
		default:
		}
		return
	}
	t.mu.Unlock()
	t.emitSubagentCompleted(cleanID, reason)
}

func (t *acpSubagentTailer) sessionID() string {
	if t != nil && t.sessionIDFn != nil {
		return t.sessionIDFn()
	}
	return ""
}

func (t *acpSubagentTailer) emitSubagentRunning(agentID, aliasID, name string) {
	cleanID := strings.TrimSpace(agentID)
	if t == nil || t.emit == nil || cleanID == "" {
		return
	}
	cleanAlias := strings.TrimSpace(aliasID)
	cleanName := strings.TrimSpace(name)
	t.mu.Lock()
	delete(t.completedAgents, cleanID)
	t.trackedAgents[cleanID] = true
	if t.agentMeta == nil {
		t.agentMeta = make(map[string]acpSubagentMeta)
	}
	meta := t.agentMeta[cleanID]
	if cleanAlias != "" && cleanAlias != cleanID {
		meta.aliasID = cleanAlias
	}
	if cleanName != "" {
		meta.name = cleanName
	}
	t.agentMeta[cleanID] = meta
	t.mu.Unlock()
	t.emit(adapters.SessionEvent{
		Kind:            adapters.EventTurnStarted,
		SessionID:       t.sessionID(),
		ItemID:          meta.aliasID,
		ProducerAgentID: cleanID,
		Detail:          meta.name,
	})
}

func (t *acpSubagentTailer) emitSubagentCompleted(agentID, stopReason string) {
	cleanID := strings.TrimSpace(agentID)
	if t == nil || t.emit == nil || cleanID == "" {
		return
	}
	reason := strings.TrimSpace(stopReason)
	if reason == "" {
		reason = "done"
	}
	t.mu.Lock()
	if prev, ok := t.completedAgents[cleanID]; ok {
		if prev == reason || prev != "done" || reason == "done" {
			t.mu.Unlock()
			return
		}
	}
	if t.completedAgents == nil {
		t.completedAgents = make(map[string]string)
	}
	t.completedAgents[cleanID] = reason
	meta := t.agentMeta[cleanID]
	t.mu.Unlock()
	t.emit(adapters.SessionEvent{
		Kind:            adapters.EventTurnCompleted,
		SessionID:       t.sessionID(),
		ItemID:          meta.aliasID,
		ProducerAgentID: cleanID,
		Detail:          meta.name,
		StopReason:      reason,
	})
}

func (t *acpSubagentTailer) clearCompleted(agentID string) {
	t.mu.Lock()
	delete(t.completedAgents, strings.TrimSpace(agentID))
	t.mu.Unlock()
}

func (t *acpSubagentTailer) matchPendingLaunch(role, prompt string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pendingLaunches) == 0 {
		return ""
	}
	wantRole := strings.TrimSpace(role)
	wantPrompt := strings.TrimSpace(prompt)
	if len(wantPrompt) > 120 {
		wantPrompt = wantPrompt[:120]
	}
	pick := -1
	for i, p := range t.pendingLaunches {
		if wantRole != "" && strings.EqualFold(p.role, wantRole) {
			if wantPrompt == "" || strings.HasPrefix(p.prompt, wantPrompt) || strings.HasPrefix(wantPrompt, p.prompt) {
				pick = i
				break
			}
			if pick < 0 {
				pick = i
			}
		}
	}
	if pick < 0 && wantPrompt != "" {
		for i, p := range t.pendingLaunches {
			if p.prompt != "" && (strings.HasPrefix(p.prompt, wantPrompt) || strings.HasPrefix(wantPrompt, p.prompt)) {
				pick = i
				break
			}
		}
	}
	if pick < 0 {
		pick = 0
	}
	matched := t.pendingLaunches[pick].toolCallID
	t.pendingLaunches = append(t.pendingLaunches[:pick], t.pendingLaunches[pick+1:]...)
	return matched
}

func extractACPSubagentLaunchMeta(rawIn json.RawMessage) (role, prompt string) {
	if len(rawIn) == 0 {
		return "", ""
	}
	var m map[string]any
	if json.Unmarshal(rawIn, &m) != nil || m == nil {
		return "", ""
	}
	role = adapters.FirstStringField(m, "Role", "role", "name", "description", "agent", "subagent_type", "TypeName")
	prompt = adapters.FirstStringField(m, "Prompt", "prompt", "message", "task", "instructions")
	return strings.TrimSpace(role), strings.TrimSpace(prompt)
}

func (t *acpSubagentTailer) ensureParentTail() {
	t.watcher.Start(acpParentWatcherKey, func(ctx context.Context) {
		t.runParentTail(ctx)
	})
}

type acpParentPendingInvoke struct {
	role   string
	prompt string
}

func (t *acpSubagentTailer) runParentTail(ctx context.Context) {
	t.mu.Lock()
	initOff := t.parentInitOff
	pathFn := t.parentPathFn
	t.mu.Unlock()
	if pathFn == nil {
		return
	}

	base, maxDelay := t.pollBounds()
	tailer := adapters.JSONLTailer{Offset: initOff, MaxLineBytes: acpSubagentMaxLineBytes}
	var pendingInvokes []acpParentPendingInvoke
	wfState := newACPParentWorkflowState()
	var resolvedPath string
	stat := acpFileStatCache{size: -1}

	runAdaptivePoll(ctx, base, maxDelay, t.parentWakeCh, func(time.Duration) (bool, bool) {
		if resolvedPath == "" {
			resolvedPath = strings.TrimSpace(pathFn())
			if resolvedPath == "" {
				return true, false
			}
		}
		info, err := os.Stat(resolvedPath)
		if err != nil || stat.unchanged(info, tailer.Offset) {
			return true, false
		}
		progressed, _ := tailer.ReadNewLines(resolvedPath, func(_ int, trimmed []byte) {
			t.parseParentTranscriptLine(trimmed, &pendingInvokes, &wfState)
		})
		stat.update(info)
		return true, progressed
	})
}

func (t *acpSubagentTailer) parseParentTranscriptLine(
	line []byte,
	pendingInvokes *[]acpParentPendingInvoke,
	wfState *acpParentWorkflowState,
) {
	var rec map[string]any
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	typ := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "type", "kind")))
	switch typ {
	case "planner_response":
		tcs, _ := rec["tool_calls"].([]any)
		for tcIdx, rawTC := range tcs {
			tc, _ := rawTC.(map[string]any)
			if tc == nil {
				continue
			}
			name := strings.TrimSpace(adapters.FirstStringField(tc, "name", "tool_name", "tool"))
			if adapters.IsWorkflowToolName(name) {
				if wfState != nil {
					wfState.recordWorkflowCall(rec, tcIdx)
				}
				continue
			}
			if !adapters.IsSubagentSpawnToolName(name) {
				continue
			}
			args := decodeAgyTranscriptArgs(tc["args"])
			role := adapters.FirstStringField(args, "Role", "role", "name", "description", "TypeName")
			prompt := adapters.FirstStringField(args, "Prompt", "prompt", "message", "task")
			*pendingInvokes = append(*pendingInvokes, acpParentPendingInvoke{role: role, prompt: prompt})
		}

	case "generic":
		content := adapters.FirstStringField(rec, "content", "text")
		if content == "" {
			return
		}
		if taskID, rawURI := extractACPWorkflowTaskInfo(content); rawURI != "" {
			if wfState != nil && wfState.consumeWorkflowStep(rec) {
				if logPath, checkRoot := resolveVerifiedACPLogPath(rawURI, t.wslDistro); logPath != "" {
					t.startWorkflowTaskTail(taskID, logPath, checkRoot)
				}
				return
			}
		}
		if !strings.Contains(content, "conversationId") && !strings.Contains(content, "logAbsoluteUri") {
			return
		}
		sub := extractEmbeddedJSONMap(content)
		if sub == nil {
			return
		}
		convID := adapters.FirstStringField(sub, "conversationId", "conversation_id", "agent_id", "agentId")
		rawURI := adapters.FirstStringField(sub, "logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path")
		if convID == "" || rawURI == "" {
			return
		}
		var role, prompt string
		if len(*pendingInvokes) > 0 {
			role = (*pendingInvokes)[0].role
			prompt = (*pendingInvokes)[0].prompt
			*pendingInvokes = (*pendingInvokes)[1:]
		}
		logPath, checkRoot := resolveVerifiedACPLogPath(rawURI, t.wslDistro)
		if logPath == "" {
			return
		}
		aliasID := t.matchPendingLaunch(role, prompt)
		if aliasID != "" || role != "" {
			t.emitSubagentRunning(convID, aliasID, role)
		}
		t.startChildTail(convID, logPath, checkRoot)

	case "system_message":
		content := adapters.FirstStringField(rec, "content", "text")
		if !strings.Contains(content, "sender=") && !strings.Contains(content, "Task id \"") {
			return
		}
		t.mu.Lock()
		agents := make([]string, 0, len(t.trackedAgents))
		for id := range t.trackedAgents {
			agents = append(agents, id)
		}
		t.mu.Unlock()
		stopReason := stopReasonFromSystemMessage(content)
		for _, id := range agents {
			if strings.Contains(content, "sender="+id) {
				t.completeChildAgent(id, stopReason)
			}
		}
		t.finishMatchingWorkflows(content, stopReason)
	}
}

func stopReasonFromSystemMessage(content string) string {
	low := strings.ToLower(content)
	if strings.Contains(low, "was canceled") || strings.Contains(low, "was cancelled") || strings.Contains(low, "killed") {
		return "stopped"
	}
	if strings.Contains(low, "failed with error") || strings.Contains(low, "errored") {
		return "failed"
	}
	return "done"
}

func findInACPJSON(raw json.RawMessage, keys []string, resolve func(string) string) string {
	matchMap := func(m map[string]any) string {
		v := adapters.FirstStringField(m, keys...)
		if v == "" {
			return ""
		}
		if resolve != nil {
			return resolve(v)
		}
		return v
	}
	var found string
	adapters.WalkJSONMaps(raw, 5, func(tv map[string]any) bool {
		if v := matchMap(tv); v != "" {
			found = v
			return false
		}
		for _, k := range []string{"text", "output", "content", "result"} {
			if s, ok := tv[k].(string); ok {
				if sub := extractEmbeddedJSONMap(s); sub != nil {
					if v := matchMap(sub); v != "" {
						found = v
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
				found = matchMap(sub)
			}
		}
	}
	return found
}

func extractACPSubagentID(raw json.RawMessage) string {
	return findInACPJSON(raw, []string{"conversationId", "conversation_id", "agent_id", "agentId", "subagent_id"}, nil)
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

func (t *acpSubagentTailer) runTail(
	ctx context.Context,
	agentID, logPath, checkRoot string,
	initOff int64,
	ctrl *acpChildControl,
) {
	base, maxDelay := t.pollBounds()
	createWaitLimit := time.Duration(acpSubagentCreateWaitTicks) * base
	idleLimit := time.Duration(acpSubagentIdleTicks) * base
	postDoneLimit := time.Duration(acpSubagentPostDoneWaitTicks) * base

	tailer := adapters.JSONLTailer{Offset: initOff, MaxLineBytes: acpSubagentMaxLineBytes}
	defer func() {
		t.mu.Lock()
		if t.childOffsets == nil {
			t.childOffsets = make(map[string]int64)
		}
		t.childOffsets[agentID] = tailer.Offset
		t.mu.Unlock()
	}()
	var missingElapsed, idleElapsed, doneElapsed time.Duration
	var errCount, extMisses int
	stat := acpFileStatCache{size: -1}
	var st acpSubagentTailState
	var wakeCh <-chan struct{}
	if ctrl != nil {
		wakeCh = ctrl.wakeCh
	}

	runAdaptivePoll(ctx, base, maxDelay, wakeCh, func(elapsed time.Duration) (bool, bool) {
		extReason := t.childExternalDoneReason(ctrl)
		info, lerr := os.Lstat(logPath)
		if lerr != nil {
			if extReason != "" {
				if os.IsNotExist(lerr) && tailer.Offset == 0 && extMisses == 0 {
					extMisses++
					return true, false
				}
				t.emitSubagentCompleted(agentID, extReason)
				return false, false
			}
			if os.IsNotExist(lerr) {
				missingElapsed += elapsed
				return missingElapsed < createWaitLimit, false
			}
			errCount++
			return errCount < 20, false
		}
		if !isSafeRegularLogFile(info, checkRoot, logPath) {
			if extReason != "" {
				t.emitSubagentCompleted(agentID, extReason)
			}
			return false, false
		}
		errCount = 0
		var progressed bool
		if !stat.unchanged(info, tailer.Offset) {
			var err error
			progressed, err = tailer.ReadNewLines(logPath, func(idx int, trimmed []byte) {
				t.parseTranscriptLine(agentID, idx, trimmed, &st)
			})
			if err != nil {
				if extReason != "" {
					t.emitSubagentCompleted(agentID, extReason)
					return false, false
				}
				errCount++
				return errCount < 20, false
			}
			stat.update(info)
		}
		if extReason != "" {
			if progressed {
				extMisses = 0
				return true, true
			}
			t.emitSubagentCompleted(agentID, extReason)
			return false, false
		}
		if progressed {
			idleElapsed = 0
			doneElapsed = 0
		} else {
			idleElapsed += elapsed
			if st.emittedDone {
				doneElapsed += elapsed
				if doneElapsed >= postDoneLimit {
					return false, false
				}
			}
		}
		return idleElapsed < idleLimit, progressed
	})
}

type acpPendingSubTool struct {
	callID   string
	toolName string
	filePath string
}

type acpSubagentTailState struct {
	emittedDone  bool
	sentToParent bool
	pendingCalls []acpPendingSubTool
}

func decodeAgyTranscriptArgs(raw any) map[string]any {
	src, _ := raw.(map[string]any)
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		if sv, ok := v.(string); ok {
			trimmed := strings.TrimSpace(sv)
			if len(trimmed) >= 2 && (trimmed[0] == '"' || trimmed[0] == '{' || trimmed[0] == '[') {
				var parsed any
				if json.Unmarshal([]byte(trimmed), &parsed) == nil {
					out[k] = parsed
					continue
				}
			}
		}
		out[k] = v
	}
	if aliased, changed := aliasAntigravityInputMap(out); changed {
		return aliased
	}
	return out
}

func stripAgyGenericTimestampHeader(s string) string {
	rest := strings.ReplaceAll(s, "\r\n", "\n")
	for _, prefix := range []string{"Created At:", "Completed At:"} {
		if strings.HasPrefix(rest, prefix) {
			if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
				rest = rest[nl+1:]
			} else {
				rest = ""
			}
		}
	}
	return strings.TrimSpace(rest)
}

func (t *acpSubagentTailer) parseTranscriptLine(agentID string, idx int, line []byte, st *acpSubagentTailState) {
	var rec map[string]any
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	sessID := t.sessionID()
	typ := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "type", "kind", "event")))
	role := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "role")))
	status := strings.ToLower(strings.TrimSpace(adapters.FirstStringField(rec, "status")))
	itemID := adapters.FirstStringField(rec, "id", "item_id", "tool_call_id", "call_id")
	if itemID == "" {
		if stepIdx, ok := rec["step_index"].(float64); ok && stepIdx >= 0 {
			itemID = agentID + ":s:" + strconv.Itoa(int(stepIdx))
		} else {
			itemID = agentID + ":l:" + strconv.Itoa(idx)
		}
	}
	switch typ {
	case "planner_response":
		t.parsePlannerResponseLine(agentID, sessID, itemID, status, rec, st)
		return
	case "generic":
		t.parseGenericTranscriptLine(agentID, sessID, status, rec, st)
		return
	}
	text := adapters.FirstStringField(rec, "text", "content", "delta", "thinking", "thought")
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

func (t *acpSubagentTailer) parsePlannerResponseLine(
	agentID, sessID, itemID, status string,
	rec map[string]any,
	st *acpSubagentTailState,
) {
	if st != nil && st.emittedDone {
		st.emittedDone = false
		st.sentToParent = false
		t.clearCompleted(agentID)
	}
	if thinking := adapters.FirstStringField(rec, "thinking", "thought"); thinking != "" {
		t.emit(adapters.SessionEvent{
			Kind:            adapters.EventThinkingDelta,
			SessionID:       sessID,
			ItemID:          agentID + ":think:" + itemID,
			ProducerAgentID: agentID,
			Delta:           thinking,
		})
	}
	rawCalls, _ := rec["tool_calls"].([]any)
	for ci, rawTC := range rawCalls {
		tc, _ := rawTC.(map[string]any)
		if tc == nil {
			continue
		}
		name := strings.TrimSpace(adapters.FirstStringField(tc, "name", "tool_name", "tool"))
		if name == "" {
			continue
		}
		args := decodeAgyTranscriptArgs(tc["args"])
		rawIn, _ := json.Marshal(args)
		fp := adapters.FirstStringField(args, "file_path", "path", "Path", "directory")
		callID := agentID + ":tc:" + itemID + ":" + strconv.Itoa(ci)
		t.emit(adapters.SessionEvent{
			Kind:            adapters.EventToolStart,
			SessionID:       sessID,
			ItemID:          callID,
			ProducerAgentID: agentID,
			ToolName:        name,
			RawInput:        rawIn,
			FilePath:        fp,
		})
		if st != nil {
			st.pendingCalls = append(st.pendingCalls, acpPendingSubTool{
				callID:   callID,
				toolName: name,
				filePath: fp,
			})
		}
	}
	content := adapters.FirstStringField(rec, "content", "text")
	if content != "" {
		t.emit(adapters.SessionEvent{
			Kind:            adapters.EventTextDelta,
			SessionID:       sessID,
			ItemID:          agentID + ":text:" + itemID,
			ProducerAgentID: agentID,
			Delta:           content,
		})
	}
	if status == "done" && len(rawCalls) == 0 && (content != "" || (st != nil && st.sentToParent)) &&
		(st == nil || len(st.pendingCalls) == 0) {
		if st != nil {
			st.emittedDone = true
		}
		t.emitSubagentCompleted(agentID, "done")
	}
}

func (t *acpSubagentTailer) parseGenericTranscriptLine(
	agentID, sessID, status string,
	rec map[string]any,
	st *acpSubagentTailState,
) {
	rawContent := adapters.FirstStringField(rec, "content", "text")
	cleanContent := stripAgyGenericTimestampHeader(rawContent)
	var exitCode *int
	isErr := status == "error" || status == "failed"
	if ec, ok := rec["exit_code"].(float64); ok {
		v := int(ec)
		exitCode = &v
		if v != 0 {
			isErr = true
		}
	}
	var popped acpPendingSubTool
	if st != nil && len(st.pendingCalls) > 0 {
		popped = st.pendingCalls[0]
		st.pendingCalls = st.pendingCalls[1:]
		outPayload := map[string]any{"output": cleanContent}
		if exitCode != nil {
			outPayload["exit_code"] = *exitCode
		}
		rawOut, _ := json.Marshal(outPayload)
		t.emit(adapters.SessionEvent{
			Kind:            adapters.EventToolEnd,
			SessionID:       sessID,
			ItemID:          popped.callID,
			ProducerAgentID: agentID,
			ToolName:        popped.toolName,
			RawOutput:       rawOut,
			FilePath:        popped.filePath,
			IsError:         isErr,
			ExitCode:        exitCode,
		})
	}
	if strings.Contains(rawContent, "Message sent to \"") ||
		strings.EqualFold(popped.toolName, "send_message") ||
		(strings.EqualFold(popped.toolName, "finish") && !isErr) {
		if st != nil {
			st.sentToParent = true
			st.emittedDone = true
		}
		t.emitSubagentCompleted(agentID, "done")
	}
}

func isSafeRegularLogFile(info os.FileInfo, checkRoot, filePath string) bool {
	if pathguard.IsSymlinkOrReparsePoint(info) || !info.Mode().IsRegular() {
		return false
	}
	return checkRoot == "" || ensureNoSymlinkPath(checkRoot, filePath) == nil
}

func extractACPLogFilePath(raw json.RawMessage, wslDistro string) string {
	p, _ := extractACPLogFilePathWithRoot(raw, wslDistro)
	return p
}

func extractACPLogFilePathWithRoot(raw json.RawMessage, wslDistro string) (string, string) {
	var root string
	p := findInACPJSON(raw, []string{"logAbsoluteUri", "log_absolute_uri", "transcriptPath", "transcript_path"}, func(rawURI string) string {
		local, checkRoot := resolveVerifiedACPLogPath(rawURI, wslDistro)
		if local == "" {
			return ""
		}
		root = checkRoot
		return local
	})
	return p, root
}

func resolveVerifiedACPLogPath(rawURI, wslDistro string) (string, string) {
	local, checkRoot := resolveACPLogFilePath(rawURI, wslDistro)
	if local == "" {
		return "", ""
	}
	info, err := os.Lstat(local)
	if err == nil {
		if !isSafeRegularLogFile(info, checkRoot, local) {
			return "", ""
		}
		return local, checkRoot
	}
	if !os.IsNotExist(err) {
		return "", ""
	}
	if checkRoot != "" {
		dir := filepath.Dir(local)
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
	return local, checkRoot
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
