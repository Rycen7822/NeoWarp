package codex

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	codexSubagentPollInterval = 500 * time.Millisecond
	codexSubagentIdleTicks    = 120
)

type codexSubagentPoller struct {
	watcher *adapters.SubagentWatcher
	session *Session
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
	ticker := time.NewTicker(codexSubagentPollInterval)
	defer ticker.Stop()

	emittedText := make(map[string]string)
	emittedToolState := make(map[string]string)
	idleTicks := 0

	step := func() bool {
		callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		var resp map[string]any
		err := p.session.peer.Call(callCtx, "thread/read", map[string]any{
			"threadId":     childThreadID,
			"includeTurns": true,
		}, &resp)
		cancel()
		if err != nil {
			idleTicks++
			return idleTicks < 20
		}
		threadObj, _ := resp["thread"].(map[string]any)
		if threadObj == nil {
			threadObj = resp
		}
		progressed, activeTurn := p.applyChildThreadSnapshot(childThreadID, threadObj, emittedText, emittedToolState)
		if progressed {
			idleTicks = 0
		} else {
			idleTicks++
		}
		if !activeTurn && idleTicks >= 4 {
			return false
		}
		return idleTicks < codexSubagentIdleTicks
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

func (p *codexSubagentPoller) applyChildThreadSnapshot(
	childThreadID string,
	threadObj map[string]any,
	emittedText map[string]string,
	emittedToolState map[string]string,
) (progressed bool, activeTurn bool) {
	turns, _ := threadObj["turns"].([]any)
	emit := p.session.cfg.OnEvent
	if emit == nil {
		return false, false
	}
	sessID := p.session.SessionID()
	for _, rawTurn := range turns {
		turn, ok := rawTurn.(map[string]any)
		if !ok {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(firstCodexString(turn, "status")))
		if status == "" || status == "inprogress" || status == "running" {
			activeTurn = true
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
				payload := map[string]any{"item": item}
				id, toolName, isTool := parseCodexToolItem(payload)
				if !isTool || id == "" {
					continue
				}
				st := strings.ToLower(strings.TrimSpace(firstCodexString(item, "status")))
				terminal := st == "completed" || st == "failed" || st == "declined" || st == "interrupted"
				stateKey := "running"
				if terminal {
					stateKey = "done:" + st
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
	}
	return progressed, activeTurn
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
