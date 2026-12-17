package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ChatSource identifies where a Path B terminal-backed message originated.
type ChatSource string

const (
	ChatSourceTranscript ChatSource = "transcript"
	ChatSourceHook       ChatSource = "hook"
	ChatSourceScrape     ChatSource = "scrape"
)

// ChatRole classifies the speaker role of a decoded transcript chat message.
type ChatRole string

const (
	ChatRoleUser      ChatRole = "user"
	ChatRoleAssistant ChatRole = "assistant"
	ChatRoleTool      ChatRole = "tool"
	ChatRoleReasoning ChatRole = "reasoning"
	ChatRoleSystem    ChatRole = "system"
)

// ChatBlockKind identifies a structured content block within a ChatMessage.
type ChatBlockKind string

const (
	ChatBlockText       ChatBlockKind = "text"
	ChatBlockToolCall   ChatBlockKind = "tool-call"
	ChatBlockToolResult ChatBlockKind = "tool-result"
	ChatBlockImageRef   ChatBlockKind = "image-ref"
)

// ChatEditHunk holds one resolved diff hunk attached to a tool result.
type ChatEditHunk struct {
	OldStart int      `json:"old_start"`
	OldLines int      `json:"old_lines"`
	NewStart int      `json:"new_start"`
	NewLines int      `json:"new_lines"`
	Lines    []string `json:"lines"`
}

// ChatEditPatch holds file-scoped diff hunks returned by an edit tool.
type ChatEditPatch struct {
	FilePath string         `json:"file_path,omitempty"`
	Hunks    []ChatEditHunk `json:"hunks"`
}

// ChatBlock represents a single text, tool-call, tool-result, or image block.
type ChatBlock struct {
	Type         ChatBlockKind  `json:"type"`
	Text         string         `json:"text,omitempty"`
	Presentation string         `json:"presentation,omitempty"`
	Name         string         `json:"name,omitempty"`
	Input        any            `json:"input,omitempty"`
	CallID       string         `json:"call_id,omitempty"`
	Output       string         `json:"output,omitempty"`
	IsError      bool           `json:"is_error,omitempty"`
	EditPatch    *ChatEditPatch `json:"edit_patch,omitempty"`
	Path         string         `json:"path,omitempty"`
	URL          string         `json:"url,omitempty"`
	Alt          string         `json:"alt,omitempty"`
}

// ChatTokenUsage records optional per-message token accounting from transcripts.
type ChatTokenUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

// ChatMessage is the normalized chat row decoded from a CLI transcript line.
type ChatMessage struct {
	ID              string          `json:"id"`
	ParentID        string          `json:"parent_id,omitempty"`
	TurnID          string          `json:"turn_id,omitempty"`
	Role            ChatRole        `json:"role"`
	Blocks          []ChatBlock     `json:"blocks"`
	TimestampMs     int64           `json:"timestamp_ms,omitempty"`
	HasTimestamp    bool            `json:"has_timestamp,omitempty"`
	Source          ChatSource      `json:"source"`
	Model           string          `json:"model,omitempty"`
	Provider        string          `json:"provider,omitempty"`
	Usage           *ChatTokenUsage `json:"usage,omitempty"`
	TranscriptOrder int64           `json:"transcript_order,omitempty"`
	HasOrder        bool            `json:"has_order,omitempty"`
}

// LineDecoder decodes a single raw JSONL transcript line into a ChatMessage.
type LineDecoder func(line, fallbackID string) *ChatMessage

const (
	interruptedStatusText  = "Interrupted"
	compactionStatusText   = "Conversation compacted"
	maxEditPatchHunks      = 40
	maxEditPatchHunkLines  = 400
	antigravitySystemDir   = ".system_generated"
	antigravityLogsDir     = "logs"
	antigravityChunksDir   = "chunks"
	antigravityFileShort   = "transcript.jsonl"
	antigravityFileFull    = "transcript_full.jsonl"
	antigravityRequestOpen = "<USER_REQUEST>"
	antigravityRequestEnd  = "</USER_REQUEST>"
)

var (
	reOmpTodoReminder = regexp.MustCompile(`^<system-reminder>\nYou stopped with \d+ incomplete todo item\(s\):`)
	reDigitsOnly      = regexp.MustCompile(`^\d+$`)

	// ErrPiDuplicateBranchID indicates a Pi JSONL tree contains duplicate entry IDs.
	ErrPiDuplicateBranchID = errors.New("sessions: pi session has duplicate branch identities")
	// ErrPiInvalidBranchID indicates a Pi v2+ JSONL entry lacks valid id/parentId metadata.
	ErrPiInvalidBranchID = errors.New("sessions: pi session entry has no valid branch identity")
	// ErrPiBranchCycle indicates a cycle in a Pi session's parentId chain.
	ErrPiBranchCycle = errors.New("sessions: pi session branch contains a cycle")
)

// NormalizeTranscriptAgent maps CLI aliases to their canonical transcript family.
func NormalizeTranscriptAgent(agent string) string {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "claude", "openclaude":
		return "claude"
	case "opencode", "opencode2", "zcode":
		return "opencode"
	case "antigravity", "agy", "acp:antigravity":
		return "antigravity"
	case "codex", "copilot", "grok", "omp", "pi":
		return strings.ToLower(strings.TrimSpace(agent))
	default:
		return ""
	}
}

// ChatDecoderForAgent returns the Path B JSONL line decoder for agent, or nil if unsupported.
func ChatDecoderForAgent(agent string) LineDecoder {
	switch NormalizeTranscriptAgent(agent) {
	case "claude":
		return DecodeClaudeLine
	case "codex":
		return DecodeCodexLine
	case "pi":
		return DecodePiLine
	case "antigravity":
		return DecodeAntigravityLine
	case "copilot":
		return DecodeCopilotLine
	case "grok":
		return DecodeGrokLine
	case "omp":
		return DecodeOmpLine
	case "opencode":
		return DecodeOpenCodeLine
	default:
		return nil
	}
}

// AntigravityConversationIDFromPath extracts the conversation ID from an agy transcript path.
func AntigravityConversationIDFromPath(filePath string) string {
	segs := splitPathSegments(filePath)
	last := len(segs) - 1
	if last >= 3 &&
		(segs[last] == antigravityFileShort || segs[last] == antigravityFileFull) &&
		segs[last-1] == antigravityLogsDir &&
		segs[last-2] == antigravitySystemDir {
		return segs[last-3]
	}
	if last >= 5 &&
		isJSONLChunkName(segs[last]) &&
		(segs[last-1] == "transcript" || segs[last-1] == "transcript_full") &&
		segs[last-2] == antigravityChunksDir &&
		segs[last-3] == antigravityLogsDir &&
		segs[last-4] == antigravitySystemDir {
		return segs[last-5]
	}
	return ""
}

// ExtractAntigravityUserRequest extracts user text inside <USER_REQUEST>...</USER_REQUEST>.
func ExtractAntigravityUserRequest(content string) (string, bool) {
	start := strings.Index(content, antigravityRequestOpen)
	if start == -1 {
		trimmed := strings.TrimSpace(content)
		return trimmed, trimmed != ""
	}
	bodyStart := start + len(antigravityRequestOpen)
	closer := strings.LastIndex(content, antigravityRequestEnd)
	if closer < bodyStart {
		trimmed := strings.TrimSpace(content)
		return trimmed, trimmed != ""
	}
	trimmed := strings.TrimSpace(content[bodyStart:closer])
	return trimmed, trimmed != ""
}

// ExtractFirstCloserAntigravityUserRequest handles metadata containing a literal </USER_REQUEST>.
func ExtractFirstCloserAntigravityUserRequest(content string) (string, bool) {
	start := strings.Index(content, antigravityRequestOpen)
	if start == -1 {
		return "", false
	}
	bodyStart := start + len(antigravityRequestOpen)
	firstEnd := strings.Index(content[bodyStart:], antigravityRequestEnd)
	if firstEnd == -1 {
		return "", false
	}
	firstAbs := bodyStart + firstEnd
	lastAbs := strings.LastIndex(content, antigravityRequestEnd)
	if firstAbs == lastAbs {
		return "", false
	}
	body := strings.ReplaceAll(strings.ReplaceAll(content[bodyStart:firstAbs], "\r\n", "\n"), "\r", "\n")
	trimmed := strings.TrimSpace(body)
	return trimmed, trimmed != ""
}

// DecodeAntigravityLine decodes one Antigravity (agy) transcript JSONL step.
func DecodeAntigravityLine(line, _ string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	_, msg := DecodeAntigravityRecord(rec)
	return msg
}

// DecodeAntigravityRecord decodes an already-parsed Antigravity transcript step map.
func DecodeAntigravityRecord(rec map[string]any) (string, *ChatMessage) {
	if rec == nil || trimStr(rec["type"]) == "SYSTEM_MESSAGE" {
		return "", nil
	}
	step, ok := parseStepIndex(rec["step_index"])
	if !ok {
		return "", nil
	}
	source := trimStr(rec["source"])
	typ := trimStr(rec["type"])
	content := asString(rec["content"])
	ts, hasTS := parseTimestampMs(rec["created_at"])
	recordID := "step:" + step

	if (source == "USER_EXPLICIT" || source == "USER") && (typ == "USER_INPUT" || typ == "REQUEST") {
		raw, hasRaw := ExtractAntigravityUserRequest(content)
		if !hasRaw {
			return "", nil
		}
		if first, hasFirst := ExtractFirstCloserAntigravityUserRequest(content); hasFirst &&
			strings.Contains(content, "<ADDITIONAL_METADATA>") {
			raw = first
		}
		text := stripAntigravityContextPrefix(raw)
		if text == "" {
			text = raw
		}
		return recordID, &ChatMessage{
			ID:           recordID,
			Role:         ChatRoleUser,
			Blocks:       []ChatBlock{{Type: ChatBlockText, Text: text}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if source == "MODEL" && typ == "PLANNER_RESPONSE" && strings.TrimSpace(content) != "" {
		return recordID, &ChatMessage{
			ID:           recordID,
			Role:         ChatRoleAssistant,
			Blocks:       []ChatBlock{{Type: ChatBlockText, Text: content}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
			Model:        trimStr(rec["model"]),
		}
	}
	return "", nil
}

// PiActiveBranchCollector resolves a Pi JSONL tree (v1 or v2+) down to its active branch,
// discarding abandoned branches and applying the latest compaction's firstKeptEntryId cut.
type PiActiveBranchCollector struct {
	version       int
	fileIndex     int
	leafID        string
	entriesByID   map[string]*piBranchEntry
	idByFileIndex map[int]string
}

type piBranchEntry struct {
	id          string
	fileIndex   int
	parentID    string
	entryType   string
	firstKeptID string
	rawLine     string
	fallbackID  string
	lineOffset  int64
}

// NewPiActiveBranchCollector creates a Pi active-branch tree collector.
func NewPiActiveBranchCollector() *PiActiveBranchCollector {
	return &PiActiveBranchCollector{
		version:       1,
		entriesByID:   make(map[string]*piBranchEntry),
		idByFileIndex: make(map[int]string),
	}
}

// Reset clears all collected Pi session entries for a full file reload.
func (c *PiActiveBranchCollector) Reset() {
	c.version = 1
	c.fileIndex = 0
	c.leafID = ""
	clear(c.entriesByID)
	clear(c.idByFileIndex)
}

// Record ingests one JSONL line into the Pi session tree, returning an error on invalid or duplicate IDs.
func (c *PiActiveBranchCollector) Record(line, fallbackID string, lineOffset int64) error {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	if asString(rec["type"]) == "session" {
		if v, ok := asInt(rec["version"]); ok && v > 0 {
			c.version = v
		} else {
			c.version = 1
		}
		c.fileIndex++
		return nil
	}

	var id, parentID, firstKeptID string
	if c.version < 2 {
		id = fmt.Sprintf("#%d", c.fileIndex)
		parentID = c.leafID
		if idx, ok := asInt(rec["firstKeptEntryIndex"]); ok {
			firstKeptID = c.idByFileIndex[idx]
		}
	} else {
		rawID, okID := rec["id"].(string)
		if !okID || rawID == "" {
			return ErrPiInvalidBranchID
		}
		if rawParent, exists := rec["parentId"]; exists && rawParent != nil {
			pStr, okParent := rawParent.(string)
			if !okParent {
				return ErrPiInvalidBranchID
			}
			parentID = pStr
		}
		id = rawID
		firstKeptID = asString(rec["firstKeptEntryId"])
	}

	if _, dup := c.entriesByID[id]; dup {
		return fmt.Errorf("%w: %s", ErrPiDuplicateBranchID, id)
	}
	entry := &piBranchEntry{
		id:          id,
		fileIndex:   c.fileIndex,
		parentID:    parentID,
		entryType:   asString(rec["type"]),
		firstKeptID: firstKeptID,
		rawLine:     line,
		fallbackID:  fallbackID,
		lineOffset:  lineOffset,
	}
	c.entriesByID[id] = entry
	c.idByFileIndex[c.fileIndex] = id
	c.leafID = id
	c.fileIndex++
	return nil
}

// ActiveMessages projects the active branch from root (or latest compaction cut) to current leaf.
func (c *PiActiveBranchCollector) ActiveMessages() ([]ChatMessage, error) {
	if c.leafID == "" {
		return nil, nil
	}
	chain := make([]*piBranchEntry, 0, len(c.entriesByID))
	depthByID := make(map[string]int, len(c.entriesByID))
	compactionDepth := -1
	firstKeptID := ""

	cur := c.leafID
	for cur != "" {
		entry, ok := c.entriesByID[cur]
		if !ok {
			break
		}
		if _, visited := depthByID[cur]; visited {
			return nil, fmt.Errorf("%w: %s", ErrPiBranchCycle, cur)
		}
		depth := len(chain)
		depthByID[cur] = depth
		chain = append(chain, entry)
		if compactionDepth == -1 && entry.entryType == "compaction" {
			compactionDepth = depth
			firstKeptID = entry.firstKeptID
		}
		cur = entry.parentID
	}

	var ordered []*piBranchEntry
	appendRange := func(fromDepth, throughDepth int) {
		for d := throughDepth; d >= fromDepth; d-- {
			ordered = append(ordered, chain[d])
		}
	}
	if compactionDepth == -1 {
		appendRange(0, len(chain)-1)
	} else {
		appendRange(compactionDepth, compactionDepth)
		if firstKeptID != "" {
			if keptDepth, ok := depthByID[firstKeptID]; ok && keptDepth > compactionDepth {
				appendRange(compactionDepth+1, keptDepth)
			}
		}
		if compactionDepth > 0 {
			appendRange(0, compactionDepth-1)
		}
	}

	out := make([]ChatMessage, 0, len(ordered))
	for _, entry := range ordered {
		msg := DecodePiLine(entry.rawLine, entry.fallbackID)
		if msg == nil {
			continue
		}
		msg.TranscriptOrder = entry.lineOffset
		msg.HasOrder = true
		out = append(out, *msg)
	}
	return out, nil
}

// DecodePiLine decodes a single Pi session JSONL line, preserving compaction and branch summaries
// while omitting hidden system prompts.
func DecodePiLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	typ := asString(rec["type"])
	if typ == "compaction" || typ == "branch_summary" {
		summary := asString(rec["summary"])
		if typ == "branch_summary" && summary == "" {
			return nil
		}
		if typ == "compaction" && summary == "" {
			summary = compactionStatusText
		}
		ts, hasTS := parseTimestampMs(rec["timestamp"])
		id := trimStr(rec["id"])
		if id == "" {
			id = fallbackID
		}
		return &ChatMessage{
			ID:           id,
			Role:         ChatRoleSystem,
			Blocks:       []ChatBlock{{Type: ChatBlockText, Text: summary, Presentation: typ}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if msg := asMap(rec["message"]); msg != nil && asString(msg["role"]) == "system" {
		return nil
	}
	return decodeOmpRecord(rec, fallbackID)
}

// DecodeOmpLine decodes one OMP/Pi-compatible JSONL transcript record.
func DecodeOmpLine(line, fallbackID string) *ChatMessage {
	return decodeOmpRecord(parseJSONMap(line), fallbackID)
}

func decodeOmpRecord(rec map[string]any, fallbackID string) *ChatMessage {
	if rec == nil {
		return nil
	}
	typ := asString(rec["type"])
	if typ != "message" && typ != "custom_message" && typ != "compaction" {
		return nil
	}
	id := trimStr(rec["id"])
	if id == "" {
		id = fallbackID
	}
	ts, hasTS := parseTimestampMs(rec["timestamp"])

	if typ == "compaction" {
		return &ChatMessage{
			ID:           id,
			Role:         ChatRoleSystem,
			Blocks:       []ChatBlock{{Type: ChatBlockText, Text: compactionStatusText, Presentation: "compaction"}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if typ == "custom_message" {
		if !isTrue(rec["display"]) {
			return nil
		}
		blocks := ompCustomMessageBlocks(rec)
		if len(blocks) == 0 {
			return nil
		}
		return &ChatMessage{
			ID:           id,
			Role:         ChatRoleSystem,
			Blocks:       blocks,
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}

	msg := asMap(rec["message"])
	if msg == nil {
		return nil
	}
	role := trimStr(msg["role"])
	if role == "toolResult" {
		callID := trimStr(msg["toolCallId"])
		return &ChatMessage{
			ID:   id,
			Role: ChatRoleTool,
			Blocks: []ChatBlock{{
				Type:    ChatBlockToolResult,
				Output:  toolResultText(msg["content"]),
				CallID:  callID,
				IsError: isTrue(msg["isError"]),
			}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if role == "bashExecution" || role == "pythonExecution" {
		return &ChatMessage{
			ID:           id,
			Role:         ChatRoleTool,
			Blocks:       ompExecutionBlocks(role, msg),
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if role == "fileMention" {
		paths := ompFileMentionPaths(msg["files"])
		if len(paths) == 0 {
			return nil
		}
		for i := range paths {
			paths[i] = "@" + paths[i]
		}
		return &ChatMessage{
			ID:           id,
			Role:         ChatRoleSystem,
			Blocks:       []ChatBlock{{Type: ChatBlockText, Text: strings.Join(paths, "\n")}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if (role == "custom" || role == "hookMessage") && !isTrue(msg["display"]) {
		return nil
	}
	blocks := ompContentBlocks(msg["content"])
	if len(blocks) == 0 {
		if role == "assistant" && asString(msg["stopReason"]) == "aborted" {
			return &ChatMessage{
				ID:           id,
				Role:         ChatRoleSystem,
				Blocks:       []ChatBlock{{Type: ChatBlockText, Text: interruptedStatusText}},
				TimestampMs:  ts,
				HasTimestamp: hasTS,
				Source:       ChatSourceTranscript,
			}
		}
		return nil
	}
	if role == "developer" && hasOmpTodoReminder(blocks) {
		return &ChatMessage{
			ID:           id,
			Role:         ChatRoleSystem,
			Blocks:       []ChatBlock{{Type: ChatBlockText, Text: "", Presentation: "reply-boundary"}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if role == "assistant" {
		out := &ChatMessage{
			ID:           id,
			Role:         ChatRoleAssistant,
			Blocks:       blocks,
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
			Model:        trimStr(msg["model"]),
			Provider:     trimStr(msg["provider"]),
		}
		stopReason := asString(msg["stopReason"])
		if stopReason != "aborted" && stopReason != "error" {
			out.Usage = ompTokenUsage(msg["usage"])
		}
		return out
	}
	chatRole := ChatRoleSystem
	if role == "user" {
		chatRole = ChatRoleUser
	}
	return &ChatMessage{
		ID:           id,
		Role:         chatRole,
		Blocks:       blocks,
		TimestampMs:  ts,
		HasTimestamp: hasTS,
		Source:       ChatSourceTranscript,
	}
}

// DecodeCodexLine decodes one Codex rollout JSONL line into a ChatMessage.
func DecodeCodexLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	payload := asMap(rec["payload"])
	if payload == nil {
		id := trimStr(rec["id"])
		if id == "" {
			id = fallbackID
		}
		if asString(rec["type"]) == "message" {
			role := codexRole(asString(rec["role"]))
			if role == "" {
				return nil
			}
			blocks := filterCodexSkillBlocks(role, codexTurnBlocks(rec["content"]))
			if len(blocks) == 0 {
				return nil
			}
			return &ChatMessage{
				ID: id, Role: role, Blocks: blocks,
				TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
			}
		}
		return codexResponseItem(rec, id, ts, hasTS)
	}
	baseID := trimStr(payload["id"])
	if baseID == "" {
		baseID = fallbackID
	}
	switch asString(rec["type"]) {
	case "response_item":
		if asString(payload["type"]) == "image_generation_call" && isNumber(rec["ordinal"]) {
			return nil
		}
		return codexResponseItem(payload, baseID, ts, hasTS)
	case "event_msg":
		return codexEventMessage(payload, baseID, ts, hasTS)
	default:
		return nil
	}
}

// DecodeClaudeLine decodes one Claude Code JSONL transcript line into a ChatMessage.
func DecodeClaudeLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	if queued := claudeQueuedPromptAsUser(rec); queued != nil {
		rec = queued
	}
	roleStr := asString(rec["type"])
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	recID := trimStr(rec["uuid"])
	if recID == "" {
		recID = fallbackID
	}
	parentID := trimStr(rec["parentUuid"])

	if roleStr == "system" && asString(rec["subtype"]) == "compact_boundary" && !isTrue(rec["isSidechain"]) {
		return &ChatMessage{
			ID:           recID,
			ParentID:     parentID,
			Role:         ChatRoleSystem,
			Blocks:       []ChatBlock{{Type: ChatBlockText, Text: compactionStatusText, Presentation: "compaction"}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	}
	if roleStr != "user" && roleStr != "assistant" {
		return nil
	}
	msg := asMap(rec["message"])
	if msg == nil {
		return nil
	}
	blocks := contentBlocks(msg["content"])
	if patch := claudeEditPatch(rec); patch != nil {
		for i := range blocks {
			if blocks[i].Type == ChatBlockToolResult {
				blocks[i].EditPatch = patch
				break
			}
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	if roleStr == "user" && (isTrue(rec["isMeta"]) || isTrue(rec["isSidechain"]) || isTrue(rec["isCompactSummary"])) {
		filtered := make([]ChatBlock, 0, len(blocks))
		for _, b := range blocks {
			if b.Type == ChatBlockToolResult {
				filtered = append(filtered, b)
			}
		}
		blocks = filtered
		if len(blocks) == 0 {
			return nil
		}
	}
	id := trimStr(rec["uuid"])
	if id == "" {
		id = trimStr(msg["id"])
	}
	if id == "" {
		id = fallbackID
	}
	return &ChatMessage{
		ID:           id,
		ParentID:     parentID,
		Role:         claudeResolvedRole(roleStr, blocks, msg["content"]),
		Blocks:       blocks,
		TimestampMs:  ts,
		HasTimestamp: hasTS,
		Source:       ChatSourceTranscript,
		Model:        trimStr(msg["model"]),
	}
}

// DecodeCopilotLine decodes one GitHub Copilot CLI events.jsonl line.
func DecodeCopilotLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	typ := trimStr(rec["type"])
	data := asMap(rec["data"])
	if typ == "" || data == nil {
		return nil
	}
	if trimStr(rec["parentToolCallId"]) != "" || trimStr(data["parentToolCallId"]) != "" || isTrue(data["isSubagent"]) {
		return nil
	}
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	id := fallbackID
	if rid := trimStr(rec["id"]); rid != "" {
		id = fallbackID + ":" + rid
	}
	switch typ {
	case "user.message":
		src := strings.ToLower(trimStr(data["source"]))
		if src == "memory" || src == "autopilot" || src == "agent" {
			return nil
		}
		text := asString(data["content"])
		if strings.TrimSpace(text) == "" {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleUser, Blocks: []ChatBlock{{Type: ChatBlockText, Text: text}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "assistant.message":
		var blocks []ChatBlock
		if text := asString(data["content"]); strings.TrimSpace(text) != "" {
			blocks = append(blocks, ChatBlock{Type: ChatBlockText, Text: text})
		}
		for _, rawReq := range asSlice(data["toolRequests"]) {
			req := asMap(rawReq)
			if req == nil {
				continue
			}
			name := trimStr(req["name"])
			if name == "" {
				name = "tool"
			}
			blocks = append(blocks, ChatBlock{
				Type:   ChatBlockToolCall,
				Name:   name,
				Input:  maybeParseJSON(req["arguments"]),
				CallID: trimStr(req["toolCallId"]),
			})
		}
		if len(blocks) == 0 {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleAssistant, Blocks: blocks,
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
			Model: trimStr(data["model"]),
		}
	case "tool.execution_complete":
		resMap := asMap(data["result"])
		errMap := asMap(data["error"])
		rawOut := data["result"]
		if resMap != nil && resMap["content"] != nil {
			rawOut = resMap["content"]
		} else if rawOut == nil && errMap != nil {
			rawOut = errMap["message"]
		} else if rawOut == nil {
			rawOut = data["error"]
		}
		output := toolResultText(rawOut)
		isErr := isFalse(data["success"])
		if output == "" && !isErr {
			return nil
		}
		return &ChatMessage{
			ID:   id,
			Role: ChatRoleTool,
			Blocks: []ChatBlock{{
				Type:    ChatBlockToolResult,
				Output:  output,
				CallID:  trimStr(data["toolCallId"]),
				IsError: isErr,
			}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	default:
		return nil
	}
}

// DecodeGrokLine decodes one Grok CLI JSONL transcript line.
func DecodeGrokLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	var msg map[string]any
	if _, hasType := rec["type"]; !hasType {
		msg = asMap(rec["message"])
	}
	typ := trimStr(rec["type"])
	if typ == "" && msg != nil {
		if r := trimStr(rec["role"]); r == "user" || r == "assistant" {
			typ = r
		}
	}
	if typ == "" {
		return nil
	}
	body := rec
	if msg != nil {
		body = msg
	}
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	id := fallbackID
	if rid := trimStr(rec["id"]); rid != "" {
		id = fallbackID + ":" + rid
	}
	switch typ {
	case "user", "assistant":
		if typ == "user" && (trimStr(rec["synthetic_reason"]) != "" || isGrokBootstrapContext(body["content"])) {
			return nil
		}
		blocks := contentBlocks(body["content"])
		if typ == "assistant" {
			blocks = append(blocks, grokToolCallBlocks(body["tool_calls"])...)
			if len(blocks) == 0 {
				return nil
			}
			return &ChatMessage{
				ID: id, Role: ChatRoleAssistant, Blocks: blocks,
				TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
			}
		}
		if len(blocks) == 0 {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleUser, Blocks: blocks,
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "reasoning":
		text := trimStr(rec["text"])
		if text == "" {
			text = codexSummaryText(rec["summary"])
		}
		if text == "" {
			if cm := asMap(rec["content"]); cm != nil {
				text = trimStr(cm["text"])
			}
		}
		if text == "" {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleReasoning, Blocks: []ChatBlock{{Type: ChatBlockText, Text: text}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "backend_tool_call", "tool_call":
		name := trimStr(asMap(rec["kind"])["tool_type"])
		if name == "" {
			name = trimStr(rec["name"])
		}
		if name == "" {
			name = trimStr(rec["tool"])
		}
		if name == "" {
			name = "tool"
		}
		input := rec["kind"]
		if input == nil {
			input = rec["arguments"]
		}
		if input == nil {
			input = rec["input"]
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleAssistant,
			Blocks:      []ChatBlock{{Type: ChatBlockToolCall, Name: name, Input: input}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "tool_result":
		rawOut := rec["content"]
		if rawOut == nil {
			rawOut = rec["output"]
		}
		if rawOut == nil {
			rawOut = rec["result"]
		}
		return &ChatMessage{
			ID:   id,
			Role: ChatRoleTool,
			Blocks: []ChatBlock{{
				Type:    ChatBlockToolResult,
				Output:  toolResultText(rawOut),
				IsError: isTrue(rec["is_error"]) || isTrue(rec["isError"]),
			}},
			TimestampMs:  ts,
			HasTimestamp: hasTS,
			Source:       ChatSourceTranscript,
		}
	default:
		return nil
	}
}

// DecodeOpenCodeLine decodes one OpenCode JSONL message line.
func DecodeOpenCodeLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	roleStr := trimStr(rec["role"])
	if roleStr == "" {
		if info := asMap(rec["info"]); info != nil {
			roleStr = trimStr(info["role"])
		}
	}
	if roleStr != "user" && roleStr != "assistant" && roleStr != "tool" {
		return nil
	}
	id := trimStr(rec["id"])
	if id == "" {
		id = fallbackID
	}
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	if !hasTS {
		ts, hasTS = parseTimestampMs(rec["created_at"])
	}
	blocks := contentBlocks(rec["parts"])
	if len(blocks) == 0 {
		blocks = contentBlocks(rec["content"])
	}
	if len(blocks) == 0 {
		if text := trimStr(rec["text"]); text != "" {
			blocks = []ChatBlock{{Type: ChatBlockText, Text: text}}
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	return &ChatMessage{
		ID: id, Role: ChatRole(roleStr), Blocks: blocks,
		TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		Model: trimStr(rec["model"]),
	}
}

func codexRole(role string) ChatRole {
	switch role {
	case "user":
		return ChatRoleUser
	case "assistant":
		return ChatRoleAssistant
	default:
		return ""
	}
}

func codexResponseItem(payload map[string]any, id string, ts int64, hasTS bool) *ChatMessage {
	switch asString(payload["type"]) {
	case "message":
		role := codexRole(asString(payload["role"]))
		if role == "" {
			return nil
		}
		blocks := filterCodexSkillBlocks(role, contentBlocks(payload["content"]))
		if len(blocks) == 0 {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: role, Blocks: blocks,
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "reasoning":
		text := trimStr(payload["text"])
		if text == "" {
			text = codexSummaryText(payload["summary"])
		}
		if text == "" {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleReasoning, Blocks: []ChatBlock{{Type: ChatBlockText, Text: text}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "function_call", "local_shell_call", "custom_tool_call":
		name := trimStr(payload["name"])
		if name == "" {
			name = "tool"
		}
		input := payload["arguments"]
		if input == nil {
			input = payload["input"]
		}
		if input == nil {
			input = payload["action"]
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleAssistant,
			Blocks: []ChatBlock{{
				Type: ChatBlockToolCall, Name: name, Input: input, CallID: trimStr(payload["call_id"]),
			}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "function_call_output", "custom_tool_call_output":
		outMap := asMap(payload["output"])
		rawOut := payload["output"]
		isErr := false
		if outMap != nil {
			isErr = isFalse(outMap["success"]) || isTrue(outMap["is_error"])
			if outMap["content"] != nil {
				rawOut = outMap["content"]
			} else if outMap["output"] != nil {
				rawOut = outMap["output"]
			}
		}
		return &ChatMessage{
			ID:   id,
			Role: ChatRoleTool,
			Blocks: []ChatBlock{{
				Type:    ChatBlockToolResult,
				Output:  toolResultText(rawOut),
				CallID:  trimStr(payload["call_id"]),
				IsError: isErr,
			}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	default:
		return nil
	}
}

func codexEventMessage(payload map[string]any, id string, ts int64, hasTS bool) *ChatMessage {
	switch asString(payload["type"]) {
	case "turn_aborted":
		return &ChatMessage{
			ID: id, Role: ChatRoleSystem,
			Blocks:      []ChatBlock{{Type: ChatBlockText, Text: interruptedStatusText}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "context_compacted":
		return &ChatMessage{
			ID: id, Role: ChatRoleSystem,
			Blocks:      []ChatBlock{{Type: ChatBlockText, Text: compactionStatusText, Presentation: "compaction"}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "user_message":
		text := trimStr(payload["message"])
		if text == "" {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleUser, Blocks: []ChatBlock{{Type: ChatBlockText, Text: text}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "agent_message":
		text := trimStr(payload["message"])
		if text == "" {
			return nil
		}
		return &ChatMessage{
			ID: id, Role: ChatRoleAssistant, Blocks: []ChatBlock{{Type: ChatBlockText, Text: text}},
			TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
		}
	case "item_completed":
		item := asMap(payload["item"])
		if item == nil {
			return nil
		}
		itemID := trimStr(item["id"])
		if itemID == "" {
			itemID = id
		}
		switch asString(item["type"]) {
		case "ContextCompaction":
			return &ChatMessage{
				ID: itemID, Role: ChatRoleSystem,
				Blocks:      []ChatBlock{{Type: ChatBlockText, Text: compactionStatusText, Presentation: "compaction"}},
				TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
			}
		case "UserMessage", "user_message":
			blocks := codexTurnBlocks(item["content"])
			if len(blocks) == 0 {
				return nil
			}
			return &ChatMessage{
				ID: itemID, Role: ChatRoleUser, Blocks: blocks,
				TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
			}
		case "AgentMessage", "agent_message":
			blocks := codexTurnBlocks(item["content"])
			if len(blocks) == 0 {
				return nil
			}
			return &ChatMessage{
				ID: itemID, Role: ChatRoleAssistant, Blocks: blocks,
				TimestampMs: ts, HasTimestamp: hasTS, Source: ChatSourceTranscript,
			}
		}
	}
	return nil
}

func codexTurnBlocks(content any) []ChatBlock {
	var blocks []ChatBlock
	for _, raw := range asSlice(content) {
		item := asMap(raw)
		if item == nil {
			continue
		}
		switch asString(item["type"]) {
		case "text", "Text", "input_text", "output_text":
			if text := trimStr(item["text"]); text != "" {
				blocks = append(blocks, ChatBlock{Type: ChatBlockText, Text: text})
			}
		case "image", "Image", "input_image":
			url := trimStr(item["image_url"])
			if url == "" {
				url = trimStr(item["url"])
			}
			if url != "" {
				blocks = append(blocks, ChatBlock{Type: ChatBlockImageRef, URL: url})
			}
		case "local_image", "LocalImage":
			if p := trimStr(item["path"]); p != "" {
				blocks = append(blocks, ChatBlock{Type: ChatBlockImageRef, Path: p})
			}
		}
	}
	return blocks
}

func filterCodexSkillBlocks(role ChatRole, blocks []ChatBlock) []ChatBlock {
	if role != ChatRoleUser {
		return blocks
	}
	out := make([]ChatBlock, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == ChatBlockText && strings.HasPrefix(strings.ToLower(strings.TrimLeft(b.Text, " \t\r\n")), "<skill>") {
			continue
		}
		out = append(out, b)
	}
	return out
}

func codexSummaryText(raw any) string {
	if s := trimStr(raw); s != "" {
		return s
	}
	var parts []string
	for _, entry := range asSlice(raw) {
		if m := asMap(entry); m != nil {
			if t := trimStr(m["text"]); t != "" {
				parts = append(parts, t)
			} else if t := trimStr(m["summary_text"]); t != "" {
				parts = append(parts, t)
			}
		} else if t := trimStr(entry); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

func claudeQueuedPromptAsUser(rec map[string]any) map[string]any {
	if asString(rec["type"]) != "attachment" {
		return nil
	}
	att := asMap(rec["attachment"])
	if att == nil || asString(att["type"]) != "queued_command" || asString(att["commandMode"]) != "prompt" {
		return nil
	}
	if origin := asMap(att["origin"]); origin != nil {
		if k := trimStr(origin["kind"]); k != "" && k != "human" {
			return nil
		}
	}
	prompt := att["prompt"]
	if !isString(prompt) && asSlice(prompt) == nil {
		return nil
	}
	cp := make(map[string]any, len(rec)+2)
	for k, v := range rec {
		cp[k] = v
	}
	cp["type"] = "user"
	cp["message"] = map[string]any{"role": "user", "content": prompt}
	return cp
}

func claudeEditPatch(rec map[string]any) *ChatEditPatch {
	res := asMap(rec["toolUseResult"])
	if res == nil {
		return nil
	}
	rawHunks := asSlice(res["structuredPatch"])
	if len(rawHunks) == 0 {
		return nil
	}
	if len(rawHunks) > maxEditPatchHunks {
		rawHunks = rawHunks[:maxEditPatchHunks]
	}
	hunks := make([]ChatEditHunk, 0, len(rawHunks))
	for _, rawHunk := range rawHunks {
		hm := asMap(rawHunk)
		if hm == nil {
			continue
		}
		oldStart, okOld := asInt(hm["oldStart"])
		newStart, okNew := asInt(hm["newStart"])
		rawLines := asSlice(hm["lines"])
		if !okOld || !okNew || rawLines == nil {
			continue
		}
		oldLines, _ := asInt(hm["oldLines"])
		newLines, _ := asInt(hm["newLines"])
		if len(rawLines) > maxEditPatchHunkLines {
			rawLines = rawLines[:maxEditPatchHunkLines]
		}
		lines := make([]string, 0, len(rawLines))
		for _, rl := range rawLines {
			if s, ok := rl.(string); ok {
				lines = append(lines, s)
			}
		}
		hunks = append(hunks, ChatEditHunk{
			OldStart: oldStart, OldLines: oldLines,
			NewStart: newStart, NewLines: newLines,
			Lines: lines,
		})
	}
	if len(hunks) == 0 {
		return nil
	}
	return &ChatEditPatch{FilePath: trimStr(res["filePath"]), Hunks: hunks}
}

func claudeResolvedRole(role string, blocks []ChatBlock, content any) ChatRole {
	if role == "user" {
		allTools := len(blocks) > 0
		for _, b := range blocks {
			if b.Type != ChatBlockToolResult {
				allTools = false
				break
			}
		}
		if allTools {
			return ChatRoleTool
		}
		return ChatRoleUser
	}
	parts := asSlice(content)
	if len(parts) > 0 {
		allThinking := true
		for _, p := range parts {
			pt := asString(asMap(p)["type"])
			if pt != "thinking" && pt != "redacted_thinking" {
				allThinking = false
				break
			}
		}
		if allThinking {
			return ChatRoleReasoning
		}
	}
	return ChatRoleAssistant
}

func contentBlocks(content any) []ChatBlock {
	if s, ok := content.(string); ok {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return []ChatBlock{{Type: ChatBlockText, Text: s}}
	}
	parts := asSlice(content)
	if len(parts) == 0 {
		return nil
	}
	out := make([]ChatBlock, 0, len(parts))
	for _, raw := range parts {
		m := asMap(raw)
		if m == nil {
			continue
		}
		switch asString(m["type"]) {
		case "text", "input_text", "output_text":
			if t := trimStr(m["text"]); t != "" {
				out = append(out, ChatBlock{Type: ChatBlockText, Text: t})
			}
		case "thinking":
			t := trimStr(m["thinking"])
			if t == "" {
				t = trimStr(m["text"])
			}
			if t != "" {
				out = append(out, ChatBlock{Type: ChatBlockText, Text: t})
			}
		case "tool_use", "toolCall":
			name := trimStr(m["name"])
			if name == "" {
				name = "tool"
			}
			input := m["input"]
			if input == nil {
				input = m["arguments"]
			}
			out = append(out, ChatBlock{
				Type: ChatBlockToolCall, Name: name, Input: input, CallID: trimStr(m["id"]),
			})
		case "tool_result":
			out = append(out, ChatBlock{
				Type:    ChatBlockToolResult,
				Output:  toolResultText(m["content"]),
				CallID:  trimStr(m["tool_use_id"]),
				IsError: isTrue(m["is_error"]),
			})
		case "image", "input_image":
			url := trimStr(m["url"])
			if url == "" {
				url = trimStr(m["image_url"])
			}
			if url == "" {
				if src := asMap(m["source"]); src != nil {
					url = trimStr(src["url"])
					if url == "" && asString(src["type"]) == "base64" {
						if data := trimStr(src["data"]); data != "" {
							media := trimStr(src["media_type"])
							if media == "" {
								media = "image/png"
							}
							url = "data:" + media + ";base64," + data
						}
					}
				}
			}
			if url != "" {
				out = append(out, ChatBlock{Type: ChatBlockImageRef, URL: url})
			} else if p := trimStr(m["path"]); p != "" {
				out = append(out, ChatBlock{Type: ChatBlockImageRef, Path: p})
			}
		}
	}
	return out
}

func ompContentBlocks(content any) []ChatBlock {
	if s, ok := content.(string); ok {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return []ChatBlock{{Type: ChatBlockText, Text: s}}
	}
	parts := asSlice(content)
	if len(parts) == 0 {
		return nil
	}
	out := make([]ChatBlock, 0, len(parts))
	for _, raw := range parts {
		m := asMap(raw)
		if m == nil {
			continue
		}
		switch asString(m["type"]) {
		case "text":
			if t := trimStr(m["text"]); t != "" {
				out = append(out, ChatBlock{Type: ChatBlockText, Text: t})
			}
		case "thinking":
			t := trimStr(m["thinking"])
			if t == "" {
				t = trimStr(m["text"])
			}
			if t != "" {
				out = append(out, ChatBlock{Type: ChatBlockText, Text: t})
			}
		case "toolCall":
			name := trimStr(m["name"])
			if name == "" {
				name = "tool"
			}
			out = append(out, ChatBlock{
				Type: ChatBlockToolCall, Name: name, Input: m["arguments"], CallID: trimStr(m["id"]),
			})
		case "image":
			if data := trimStr(m["data"]); data != "" && !strings.HasPrefix(data, "blob:") {
				mime := trimStr(m["mimeType"])
				if mime == "" {
					mime = "image/png"
				}
				out = append(out, ChatBlock{Type: ChatBlockImageRef, URL: "data:" + mime + ";base64," + data})
			}
		}
	}
	return out
}

func ompCustomMessageBlocks(rec map[string]any) []ChatBlock {
	if asString(rec["customType"]) != "advisor" {
		return ompContentBlocks(rec["content"])
	}
	details := asMap(rec["details"])
	var lines []string
	for _, rawNote := range asSlice(details["notes"]) {
		entry := asMap(rawNote)
		note := trimStr(entry["note"])
		if note == "" {
			continue
		}
		src := trimStr(entry["advisor"])
		if src == "" {
			src = "Advisor"
		}
		sev := trimStr(entry["severity"])
		if sev != "" {
			lines = append(lines, fmt.Sprintf("%s (%s): %s", src, sev, note))
		} else {
			lines = append(lines, fmt.Sprintf("%s: %s", src, note))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return []ChatBlock{{Type: ChatBlockText, Text: strings.Join(lines, "\n"), Presentation: "advisor"}}
}

func ompExecutionBlocks(role string, msg map[string]any) []ChatBlock {
	isBash := role == "bashExecution"
	name := "python"
	src := asString(msg["code"])
	if isBash {
		name = "bash"
		src = asString(msg["command"])
	}
	exitCode, hasExit := asInt(msg["exitCode"])
	failed := isTrue(msg["cancelled"]) || (hasExit && exitCode != 0)
	return []ChatBlock{
		{Type: ChatBlockToolCall, Name: name, Input: src},
		{Type: ChatBlockToolResult, Output: asString(msg["output"]), IsError: failed},
	}
}

func ompFileMentionPaths(raw any) []string {
	var paths []string
	for _, item := range asSlice(raw) {
		if p := trimStr(asMap(item)["path"]); p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

func ompTokenUsage(raw any) *ChatTokenUsage {
	m := asMap(raw)
	if m == nil {
		return nil
	}
	return &ChatTokenUsage{
		InputTokens:              nonNegInt64(m["input"]),
		CacheCreationInputTokens: nonNegInt64(m["cacheWrite"]),
		CacheReadInputTokens:     nonNegInt64(m["cacheRead"]),
		OutputTokens:             nonNegInt64(m["output"]),
	}
}

func hasOmpTodoReminder(blocks []ChatBlock) bool {
	for _, b := range blocks {
		if b.Type == ChatBlockText && reOmpTodoReminder.MatchString(b.Text) {
			return true
		}
	}
	return false
}

func grokToolCallBlocks(raw any) []ChatBlock {
	var out []ChatBlock
	for _, item := range asSlice(raw) {
		m := asMap(item)
		if m == nil {
			continue
		}
		name := trimStr(m["name"])
		if name == "" {
			name = trimStr(m["tool"])
		}
		if name == "" {
			name = "tool"
		}
		input := m["arguments"]
		if input == nil {
			input = m["input"]
		}
		if input == nil {
			input = m["args"]
		}
		out = append(out, ChatBlock{Type: ChatBlockToolCall, Name: name, Input: maybeParseJSON(input)})
	}
	return out
}

func isGrokBootstrapContext(content any) bool {
	text, ok := content.(string)
	if !ok {
		parts := asSlice(content)
		if len(parts) != 1 {
			return false
		}
		m := asMap(parts[0])
		if m == nil || asString(m["type"]) != "text" {
			return false
		}
		text = asString(m["text"])
	}
	norm := strings.ToLower(strings.TrimSpace(text))
	if !strings.HasPrefix(norm, "<user_info>") {
		return false
	}
	idx := strings.Index(norm, "</user_info>")
	if idx == -1 {
		return false
	}
	rem := strings.TrimSpace(norm[idx+len("</user_info>"):])
	for rem != "" {
		matched := false
		for _, sec := range []string{"git_status", "rules"} {
			openTag := "<" + sec + ">"
			closeTag := "</" + sec + ">"
			if strings.HasPrefix(rem, openTag) {
				end := strings.Index(rem, closeTag)
				if end == -1 {
					return false
				}
				rem = strings.TrimSpace(rem[end+len(closeTag):])
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func stripAntigravityContextPrefix(text string) string {
	pos := 0
	for pos < len(text) {
		rest := text[pos:]
		switch {
		case strings.HasPrefix(rest, "<orca_context>"):
			end := strings.Index(rest, "</orca_context>")
			if end < 0 {
				return strings.TrimSpace(text[pos:])
			}
			pos += end + len("</orca_context>")
		case strings.HasPrefix(rest, "<neowarp_context>"):
			end := strings.Index(rest, "</neowarp_context>")
			if end < 0 {
				return strings.TrimSpace(text[pos:])
			}
			pos += end + len("</neowarp_context>")
		case strings.HasPrefix(rest, "[Orca: ") || strings.HasPrefix(rest, "[NeoWarp: "):
			nl := strings.IndexAny(rest, "\r\n")
			closeIdx := strings.IndexByte(rest, ']')
			if closeIdx <= 0 || (nl >= 0 && nl < closeIdx) {
				return strings.TrimSpace(text[pos:])
			}
			pos += closeIdx + 1
		default:
			if pos == 0 {
				return text
			}
			return strings.TrimSpace(text[pos:])
		}
		for pos < len(text) && (text[pos] == '\r' || text[pos] == '\n') {
			pos++
		}
	}
	return ""
}

func parseStepIndex(v any) (string, bool) {
	switch x := v.(type) {
	case float64:
		if float64(int64(x)) == x && x >= 0 {
			return strconv.FormatInt(int64(x), 10), true
		}
	case int:
		if x >= 0 {
			return strconv.Itoa(x), true
		}
	case int64:
		if x >= 0 {
			return strconv.FormatInt(x, 10), true
		}
	case string:
		if reDigitsOnly.MatchString(x) {
			return x, true
		}
	}
	return "", false
}

func parseJSONMap(line string) map[string]any {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || trimmed[0] != '{' {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil
	}
	return out
}

func parseTimestampMs(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		if x > 0 {
			if x < 1e12 {
				return int64(x * 1000), true
			}
			return int64(x), true
		}
	case int64:
		if x > 0 {
			if x < 1e12 {
				return x * 1000, true
			}
			return x, true
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC().UnixMilli(), true
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC().UnixMilli(), true
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			if n < 1e12 {
				return n * 1000, true
			}
			return n, true
		}
	}
	return 0, false
}

func toolResultText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		var parts []string
		for _, item := range x {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			} else if m := asMap(item); m != nil {
				if t := asString(m["text"]); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func maybeParseJSON(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	var parsed any
	if err := json.Unmarshal([]byte(s), &parsed); err == nil {
		return parsed
	}
	return s
}

func nonNegInt64(v any) int64 {
	if f, ok := v.(float64); ok && f > 0 {
		return int64(f)
	}
	if n, ok := v.(int64); ok && n > 0 {
		return n
	}
	return 0
}

func trimStr(v any) string {
	return strings.TrimSpace(asString(v))
}

func splitPathSegments(p string) []string {
	norm := strings.ReplaceAll(p, `\`, "/")
	raw := strings.Split(norm, "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func isJSONLChunkName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".jsonl") && len(lower) > len(".jsonl")
}
