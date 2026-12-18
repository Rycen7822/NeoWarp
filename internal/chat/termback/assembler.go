package termback

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

// SourcePriority returns the canonical assembly authority rank:
// transcript (3) > hook (2) > scrape (1).
func SourcePriority(src sessions.ChatSource) int {
	switch src {
	case sessions.ChatSourceTranscript:
		return 3
	case sessions.ChatSourceHook:
		return 2
	case sessions.ChatSourceScrape:
		return 1
	default:
		return 0
	}
}

// AssembleSources groups transcript, hook, and scrape messages for one terminal session.
type AssembleSources struct {
	Transcript []sessions.ChatMessage
	Hook       []sessions.ChatMessage
	Scrape     []sessions.ChatMessage
}

// AssembleInput describes inputs to AssembleSession.
type AssembleInput struct {
	Agent     string
	SessionID string
	Sources   AssembleSources
	Status    string
	Error     string
}

// AssembledSession is the merged, deduplicated Path B session timeline.
type AssembledSession struct {
	Agent     string
	SessionID string
	Status    string
	Error     string
	Messages  []sessions.ChatMessage
}

// AssembleSession merges transcript, hook, and scrape messages using ID-first and
// cross-source turn-key deduplication where transcript(3) > hook(2) > scrape(1).
func AssembleSession(input AssembleInput) AssembledSession {
	ordered := make([]sessions.ChatMessage, 0, len(input.Sources.Transcript)+len(input.Sources.Hook)+len(input.Sources.Scrape))
	for _, m := range input.Sources.Transcript {
		if m.Source == "" {
			m.Source = sessions.ChatSourceTranscript
		}
		ordered = append(ordered, m)
	}
	for _, m := range input.Sources.Hook {
		if m.Source == "" {
			m.Source = sessions.ChatSourceHook
		}
		ordered = append(ordered, m)
	}
	for _, m := range input.Sources.Scrape {
		if m.Source == "" {
			m.Source = sessions.ChatSourceScrape
		}
		ordered = append(ordered, m)
	}

	byID := make(map[string]sessions.ChatMessage, len(ordered))
	byTurn := make(map[string]sessions.ChatMessage, len(ordered))
	seqByID := make(map[string]int, len(ordered))
	for i, msg := range ordered {
		mergeMessage(byID, byTurn, seqByID, msg, i)
	}

	type indexedMsg struct {
		msg sessions.ChatMessage
		seq int
	}
	merged := make([]indexedMsg, 0, len(byID))
	for id, m := range byID {
		merged = append(merged, indexedMsg{msg: m, seq: seqByID[id]})
	}
	sort.Slice(merged, func(i, j int) bool {
		a, b := merged[i].msg, merged[j].msg
		if a.HasTimestamp != b.HasTimestamp {
			return a.HasTimestamp
		}
		if a.HasTimestamp && a.TimestampMs != b.TimestampMs {
			return a.TimestampMs < b.TimestampMs
		}
		if a.HasOrder != b.HasOrder {
			return a.HasOrder
		}
		if a.HasOrder && a.TranscriptOrder != b.TranscriptOrder {
			return a.TranscriptOrder < b.TranscriptOrder
		}
		if merged[i].seq != merged[j].seq {
			return merged[i].seq < merged[j].seq
		}
		return a.ID < b.ID
	})

	msgs := make([]sessions.ChatMessage, len(merged))
	for i, item := range merged {
		msgs[i] = item.msg
	}
	status := input.Status
	if status == "" {
		if len(msgs) == 0 {
			status = "empty"
		} else {
			status = "ready"
		}
	}
	return AssembledSession{
		Agent:     input.Agent,
		SessionID: input.SessionID,
		Status:    status,
		Error:     input.Error,
		Messages:  msgs,
	}
}

func mergeMessage(
	byID map[string]sessions.ChatMessage,
	byTurn map[string]sessions.ChatMessage,
	seqByID map[string]int,
	msg sessions.ChatMessage,
	seq int,
) {
	if existing, ok := byID[msg.ID]; ok {
		if SourcePriority(msg.Source) > SourcePriority(existing.Source) {
			replaceMessage(byID, byTurn, seqByID, existing, msg, seq)
		}
		return
	}
	key := messageTurnKey(msg)
	if existing, ok := byTurn[key]; ok && existing.Source != msg.Source {
		if SourcePriority(msg.Source) > SourcePriority(existing.Source) {
			replaceMessage(byID, byTurn, seqByID, existing, msg, seq)
		}
		return
	}
	byID[msg.ID] = msg
	byTurn[key] = msg
	seqByID[msg.ID] = seq
}

func replaceMessage(
	byID map[string]sessions.ChatMessage,
	byTurn map[string]sessions.ChatMessage,
	seqByID map[string]int,
	oldMsg, nextMsg sessions.ChatMessage,
	seq int,
) {
	prevSeq := seqByID[oldMsg.ID]
	delete(byID, oldMsg.ID)
	delete(byTurn, messageTurnKey(oldMsg))
	delete(seqByID, oldMsg.ID)
	byID[nextMsg.ID] = nextMsg
	byTurn[messageTurnKey(nextMsg)] = nextMsg
	if prevSeq < seq {
		seqByID[nextMsg.ID] = prevSeq
	} else {
		seqByID[nextMsg.ID] = seq
	}
}

func messageTurnKey(msg sessions.ChatMessage) string {
	if msg.TurnID != "" {
		return fmt.Sprintf("turn:%s:%s", msg.TurnID, msg.Role)
	}
	var textParts []string
	var nonText []string
	for _, b := range msg.Blocks {
		switch b.Type {
		case sessions.ChatBlockText:
			textParts = append(textParts, b.Text)
		case sessions.ChatBlockToolCall:
			nonText = append(nonText, fmt.Sprintf("call:%s:%s", b.Name, stableJSON(b.Input)))
		case sessions.ChatBlockToolResult:
			nonText = append(nonText, "result:"+b.Output)
		case sessions.ChatBlockImageRef:
			ref := b.Path
			if ref == "" {
				ref = b.URL
			}
			if ref == "" {
				ref = b.Alt
			}
			nonText = append(nonText, "image:"+ref)
		}
	}
	normText := strings.Join(strings.Fields(strings.ToLower(strings.Join(textParts, " "))), " ")
	return fmt.Sprintf("%s:%s:%s", msg.Role, normText, strings.Join(nonText, "|"))
}

func stableJSON(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
