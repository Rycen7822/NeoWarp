package acp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	maxACPReplayMessages = 2000
	maxACPReplayBytes    = 8 << 20
)

type acpReplayCollector struct {
	messages      []adapters.HistoryReplayMessage
	toolByID      map[string]int
	openKind      string
	openMsgID     string
	totalBytes    int
	seq           int
	disjointInput bool
	lastUsage     *adapters.TokenUsage
}

func newACPReplayCollector(disjointInput bool) *acpReplayCollector {
	return &acpReplayCollector{
		toolByID:      make(map[string]int),
		disjointInput: disjointInput,
	}
}

func (c *acpReplayCollector) observe(u acpUpdatePayload) {
	if c == nil {
		return
	}
	if u.SessionUpdate == "usage_update" {
		if usage := buildUsageFromACP(u, c.disjointInput); usage != nil {
			cp := *usage
			c.lastUsage = &cp
		}
		return
	}
	if c.totalBytes >= maxACPReplayBytes || len(c.messages) >= maxACPReplayMessages {
		return
	}
	parsed := parseACPContent(u.Content)
	switch u.SessionUpdate {
	case "user_message_chunk", "user_message":
		c.appendText("user", "text", strings.TrimSpace(u.MessageID), parsed.joinedText())
	case "agent_thought_chunk":
		c.appendText("reasoning", "thinking", strings.TrimSpace(u.MessageID), parsed.joinedText())
	case "agent_message_chunk":
		c.appendText("assistant", "text", strings.TrimSpace(u.MessageID), parsed.joinedText())
	case "tool_call", "tool_call_update":
		c.observeTool(u, parsed)
	}
}

func (c *acpReplayCollector) appendText(role, blockType, msgID, text string) {
	if text == "" {
		return
	}
	c.totalBytes += len(text)
	if len(c.messages) > 0 && c.openKind == role &&
		(msgID == "" || c.openMsgID == "" || msgID == c.openMsgID) {
		last := &c.messages[len(c.messages)-1]
		if len(last.Blocks) == 1 && last.Blocks[0].Type == blockType {
			last.Blocks[0].Text += text
			if last.ID == "" && msgID != "" {
				last.ID = msgID
			}
			if c.openMsgID == "" && msgID != "" {
				c.openMsgID = msgID
			}
			return
		}
	}
	c.seq++
	id := msgID
	if id == "" {
		id = fmt.Sprintf("replay:%d", c.seq)
	}
	c.messages = append(c.messages, adapters.HistoryReplayMessage{
		ID:   id,
		Role: role,
		Blocks: []adapters.HistoryReplayBlock{{
			Type: blockType,
			Text: text,
		}},
	})
	c.openKind = role
	c.openMsgID = msgID
}

func (c *acpReplayCollector) observeTool(u acpUpdatePayload, parsed acpParsedContent) {
	c.openKind = ""
	c.openMsgID = ""

	callID := strings.TrimSpace(u.ToolCallID)
	idx, exists := -1, false
	if callID != "" {
		idx, exists = c.toolByID[callID]
	}

	rawIn := bytes.Clone(bytes.TrimSpace(u.RawInput))
	if len(rawIn) > 0 && len(u.Locations) > 0 {
		rawIn = enrichInputWithLocation(rawIn, u.Locations)
	} else if len(rawIn) == 0 && len(u.Locations) > 0 {
		rawIn = enrichInputWithLocation(nil, u.Locations)
	}

	var prevName, prevPath string
	if exists {
		prevName = c.messages[idx].Blocks[0].ToolName
		prevPath = c.messages[idx].Blocks[0].FilePath
	}
	toolName := resolveACPToolName(u, prevName)
	filePath := extractToolFilePath(parsed.Diffs, u.Locations, rawIn, prevPath)

	var diffPatch string
	var added, removed int
	if len(parsed.Diffs) > 0 {
		diffPath, patch, add, rem := buildDiffFromACPBlocks(parsed.Diffs)
		if filePath == "" && diffPath != "" {
			filePath = diffPath
		}
		if patch != "" {
			diffPatch, added, removed = patch, add, rem
		}
	}

	outText := parsed.joinedText()
	if outText == "" && len(bytes.TrimSpace(u.RawOutput)) > 0 && !bytes.Equal(bytes.TrimSpace(u.RawOutput), []byte("null")) {
		outText = extractACPReplayRawOutput(u.RawOutput)
	}
	status := strings.ToLower(strings.TrimSpace(u.Status))
	isErr := status == "failed" || status == "error"

	if exists {
		blk := &c.messages[idx].Blocks[0]
		if toolName != "" {
			blk.ToolName = toolName
		}
		if len(rawIn) > 0 {
			blk.RawInput = rawIn
		}
		if filePath != "" {
			blk.FilePath = filePath
		}
		if diffPatch != "" {
			blk.DiffPatch = diffPatch
			blk.Added = added
			blk.Removed = removed
		}
		if outText != "" {
			c.totalBytes += len(outText)
			if blk.Output == "" {
				blk.Output = outText
			} else if !strings.HasPrefix(outText, blk.Output) {
				blk.Output += outText
			} else {
				blk.Output = outText
			}
		}
		if isErr {
			blk.IsError = true
		}
		return
	}

	c.seq++
	id := callID
	if id == "" {
		id = fmt.Sprintf("replay-tool:%d", c.seq)
	}
	c.totalBytes += len(toolName) + len(rawIn) + len(outText) + len(diffPatch)
	blk := adapters.HistoryReplayBlock{
		Type:      "tool_call",
		CallID:    callID,
		ToolName:  toolName,
		RawInput:  rawIn,
		Output:    outText,
		FilePath:  filePath,
		DiffPatch: diffPatch,
		Added:     added,
		Removed:   removed,
		IsError:   isErr,
	}
	if callID != "" {
		c.toolByID[callID] = len(c.messages)
	}
	c.messages = append(c.messages, adapters.HistoryReplayMessage{
		ID:     id,
		Role:   "tool",
		Blocks: []adapters.HistoryReplayBlock{blk},
	})
}

func (c *acpReplayCollector) finish() ([]adapters.HistoryReplayMessage, *adapters.TokenUsage) {
	if c == nil {
		return nil, nil
	}
	var usage *adapters.TokenUsage
	if c.lastUsage != nil {
		cp := *c.lastUsage
		usage = &cp
	}
	if len(c.messages) == 0 {
		return nil, usage
	}
	out := make([]adapters.HistoryReplayMessage, 0, len(c.messages))
	for _, m := range c.messages {
		if len(m.Blocks) == 0 {
			continue
		}
		if (m.Role == "user" || m.Role == "assistant" || m.Role == "reasoning") &&
			strings.TrimSpace(m.Blocks[0].Text) == "" {
			continue
		}
		out = append(out, m)
	}
	return out, usage
}

func extractACPReplayRawOutput(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		for _, k := range []string{"combinedOutput", "output", "text", "content", "stdout"} {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	return string(bytes.TrimSpace(raw))
}
