package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	codexSubagentPollInterval    = 500 * time.Millisecond
	codexSubagentMaxPollInterval = 2 * time.Second
	codexSubagentIdleTicks       = 120
	codexSubagentMaxIdleDuration = 60 * time.Second
)

type codexSubagentPoller struct {
	watcher         *adapters.SubagentWatcher
	session         *Session
	pollInterval    time.Duration
	maxPollInterval time.Duration
}

func newCodexSubagentPoller(sess *Session) *codexSubagentPoller {
	return &codexSubagentPoller{
		watcher: adapters.NewSubagentWatcher(context.Background()),
		session: sess,
	}
}

func (p *codexSubagentPoller) stopAll() {
	if p != nil {
		p.watcher.StopAll()
	}
}

func (p *codexSubagentPoller) observeCollabItem(payload map[string]any) {
	if p == nil || p.session == nil || p.session.peer == nil || p.session.cfg.OnEvent == nil {
		return
	}
	item, ok := payload["item"].(map[string]any)
	if !ok {
		return
	}
	typ, _ := item["type"].(string)
	if typ != "collabAgentToolCall" {
		return
	}
	switch strings.ToLower(strings.TrimSpace(firstCodexString(item, "tool"))) {
	case "closeagent", "close_agent", "interruptagent", "interrupt_agent", "listagents", "list_agents":
		return
	}
	ids := extractCodexReceiverThreadIDs(item)
	for _, childID := range ids {
		p.ensureWatching(childID)
	}
}

func (p *codexSubagentPoller) ensureWatching(childThreadID string) {
	id := strings.TrimSpace(childThreadID)
	p.watcher.Start(id, func(ctx context.Context) {
		p.runPoll(ctx, id)
	})
}

func (p *codexSubagentPoller) runPoll(ctx context.Context, childThreadID string) {
	baseInterval := p.pollInterval
	if baseInterval <= 0 {
		baseInterval = codexSubagentPollInterval
	}
	maxInterval := p.maxPollInterval
	if maxInterval <= 0 {
		maxInterval = codexSubagentMaxPollInterval
	}
	if maxInterval < baseInterval {
		maxInterval = baseInterval
	}
	emittedText := make(map[string]string)
	emittedToolState := make(map[string]string)
	var (
		lastRawResp    json.RawMessage
		lastActiveTurn bool
		doneTurnItems  []int
		idleTicks      int
		idleSince      time.Time
		pollInterval   = baseInterval
	)

	step := func() bool {
		callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		var rawResp json.RawMessage
		err := p.session.peer.Call(callCtx, "thread/read", map[string]any{
			"threadId":     childThreadID,
			"includeTurns": true,
		}, &rawResp)
		cancel()
		if err != nil {
			idleTicks++
			if idleSince.IsZero() {
				idleSince = time.Now()
			}
			if idleTicks >= 3 && pollInterval < maxInterval {
				pollInterval = min(pollInterval*2, maxInterval)
			}
			return idleTicks < 20
		}
		var progressed, activeTurn bool
		if len(lastRawResp) > 0 && bytes.Equal(rawResp, lastRawResp) {
			activeTurn = lastActiveTurn
		} else {
			var resp map[string]any
			if json.Unmarshal(rawResp, &resp) != nil {
				idleTicks++
				return idleTicks < 20
			}
			threadObj, _ := resp["thread"].(map[string]any)
			if threadObj == nil {
				threadObj = resp
			}
			progressed, activeTurn, doneTurnItems = p.applyChildThreadSnapshotState(
				childThreadID, threadObj, emittedText, emittedToolState, doneTurnItems,
			)
			lastRawResp = rawResp
			lastActiveTurn = activeTurn
		}
		if progressed {
			idleTicks = 0
			idleSince = time.Time{}
			pollInterval = baseInterval
		} else {
			idleTicks++
			if idleSince.IsZero() {
				idleSince = time.Now()
			}
			if idleTicks >= 3 && pollInterval < maxInterval {
				pollInterval = min(pollInterval*2, maxInterval)
			}
		}
		if !activeTurn && idleTicks >= 4 {
			return false
		}
		return idleTicks < codexSubagentIdleTicks &&
			(idleSince.IsZero() || time.Since(idleSince) < codexSubagentMaxIdleDuration)
	}

	if !step() {
		return
	}
	timer := time.NewTimer(pollInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if !step() {
				return
			}
			timer.Reset(pollInterval)
		}
	}
}

func (p *codexSubagentPoller) applyChildThreadSnapshot(
	childThreadID string,
	threadObj map[string]any,
	emittedText map[string]string,
	emittedToolState map[string]string,
) (progressed bool, activeTurn bool) {
	progressed, activeTurn, _ = p.applyChildThreadSnapshotState(
		childThreadID, threadObj, emittedText, emittedToolState, nil,
	)
	return progressed, activeTurn
}

func (p *codexSubagentPoller) applyChildThreadSnapshotState(
	childThreadID string,
	threadObj map[string]any,
	emittedText map[string]string,
	emittedToolState map[string]string,
	doneTurnItems []int,
) (progressed bool, activeTurn bool, nextDone []int) {
	turns, _ := threadObj["turns"].([]any)
	emit := p.session.cfg.OnEvent
	if emit == nil {
		return false, false, doneTurnItems
	}
	sessID := p.session.SessionID()
	prefixDone := 0
	for prefixDone < len(doneTurnItems) && prefixDone < len(turns) {
		turn, ok := turns[prefixDone].(map[string]any)
		if !ok {
			break
		}
		status := strings.ToLower(strings.TrimSpace(firstCodexString(turn, "status")))
		if status == "" || status == "inprogress" || status == "running" {
			break
		}
		items, _ := turn["items"].([]any)
		if len(items) != doneTurnItems[prefixDone] {
			break
		}
		prefixDone++
	}
	nextDone = doneTurnItems[:prefixDone]
	stillContiguousDone := true
	for turnIdx := prefixDone; turnIdx < len(turns); turnIdx++ {
		turn, ok := turns[turnIdx].(map[string]any)
		if !ok {
			stillContiguousDone = false
			continue
		}
		status := strings.ToLower(strings.TrimSpace(firstCodexString(turn, "status")))
		isActive := status == "" || status == "inprogress" || status == "running"
		if isActive {
			activeTurn = true
			stillContiguousDone = false
		}
		items, _ := turn["items"].([]any)
		for _, rawItem := range items {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			typ := strings.TrimSpace(firstCodexString(item, "type"))
			itemID := strings.TrimSpace(firstCodexString(item, "id"))
			if itemID == "" {
				continue
			}
			switch typ {
			case "agentMessage", "reasoning":
				kind := adapters.EventTextDelta
				text := extractCodexItemText(item)
				if typ == "reasoning" {
					kind = adapters.EventThinkingDelta
					text = extractCodexReasoningText(item)
				}
				if prev := emittedText[itemID]; text != "" && len(text) > len(prev) {
					delta := text
					if strings.HasPrefix(text, prev) {
						delta = text[len(prev):]
					}
					emittedText[itemID] = text
					emit(adapters.SessionEvent{
						Kind:            kind,
						SessionID:       sessID,
						ItemID:          childThreadID + ":" + itemID,
						ProducerAgentID: childThreadID,
						Delta:           delta,
					})
					progressed = true
				}
			case "userMessage", "plan", "enteredReviewMode", "exitedReviewMode", "contextCompaction":
				continue
			default:
				st := strings.ToLower(strings.TrimSpace(firstCodexString(item, "status")))
				terminal := st == "completed" || st == "failed" || st == "declined" || st == "interrupted"
				stateKey := "running"
				if terminal {
					stateKey = "done:" + st
				}
				if emittedToolState[itemID] == stateKey {
					continue
				}
				payload := map[string]any{"item": item}
				id, toolName, isTool := parseCodexToolItem(payload)
				if !isTool || id == "" {
					continue
				}
				if emittedToolState[id] == stateKey {
					continue
				}
				kind := adapters.EventToolStart
				if terminal {
					kind = adapters.EventToolEnd
				} else if emittedToolState[id] != "" {
					kind = adapters.EventToolUpdate
				}
				emittedToolState[id] = stateKey
				rawBytes, _ := json.Marshal(payload)
				ev := buildCodexToolEvent(kind, sessID, childThreadID+":"+id, toolName, payload, rawBytes, false)
				ev.ProducerAgentID = childThreadID
				emit(ev)
				progressed = true
			}
		}
		if stillContiguousDone && !isActive {
			nextDone = append(nextDone, len(items))
		}
	}
	return progressed, activeTurn, nextDone
}

func extractCodexReceiverThreadIDs(item map[string]any) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if list, ok := item["receiverThreadIds"].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				add(s)
			}
		}
	}
	if states, ok := item["agentsStates"].(map[string]any); ok {
		for k := range states {
			add(k)
		}
	}
	if id := firstCodexString(item, "receiverThreadId", "agentThreadId", "childThreadId"); id != "" {
		add(id)
	}
	return out
}
