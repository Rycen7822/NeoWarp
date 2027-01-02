package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ChatSource identifies where a Path B terminal-backed message originated.
type ChatSource string

const (
	ChatSourceTranscript ChatSource = "transcript"
	ChatSourceHook       ChatSource = "hook"
	ChatSourceScrape     ChatSource = "scrape"
)

type ChatRole string

const (
	ChatRoleUser      ChatRole = "user"
	ChatRoleAssistant ChatRole = "assistant"
	ChatRoleTool      ChatRole = "tool"
	ChatRoleReasoning ChatRole = "reasoning"
	ChatRoleSystem    ChatRole = "system"
)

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

	ErrPiDuplicateBranchID = errors.New("sessions: pi session has duplicate branch identities")
	ErrPiInvalidBranchID   = errors.New("sessions: pi session entry has no valid branch identity")
	ErrPiBranchCycle       = errors.New("sessions: pi session branch contains a cycle")
)

// NormalizeTranscriptAgent maps CLI aliases to their canonical transcript family.
func NormalizeTranscriptAgent(agent string) string {
	norm := strings.ToLower(strings.TrimSpace(agent))
	switch norm {
	case "claude", "openclaude":
		return "claude"
	case "opencode", "opencode2", "zcode":
		return "opencode"
	case "antigravity", "agy", "acp:antigravity":
		return "antigravity"
	case "codex", "copilot", "grok", "omp", "pi":
		return norm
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
	if start := strings.Index(content, antigravityRequestOpen); start >= 0 {
		bodyStart := start + len(antigravityRequestOpen)
		if closer := strings.LastIndex(content, antigravityRequestEnd); closer >= bodyStart {
			content = content[bodyStart:closer]
		}
	}
	trimmed := strings.TrimSpace(content)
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

func DecodeAntigravityLine(line, _ string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	_, msg := DecodeAntigravityRecord(rec)
	return msg
}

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
	meta := transcriptMeta{id: recordID, ts: ts, hasTS: hasTS}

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
		return recordID, meta.textMsg(ChatRoleUser, text)
	}
	if source == "MODEL" && typ == "PLANNER_RESPONSE" {
		return decodeAntigravityPlannerRecord(rec, step, recordID, meta)
	}
	if source == "MODEL" && typ == "GENERIC" {
		return decodeAntigravityGenericRecord(rec, step, recordID, meta)
	}
	return "", nil
}

func decodeAntigravityPlannerRecord(rec map[string]any, step, recordID string, meta transcriptMeta) (string, *ChatMessage) {
	content := asString(rec["content"])
	thinking := strings.TrimSpace(asString(rec["thinking"]))
	rawCalls := asSlice(rec["tool_calls"])

	var blocks []ChatBlock
	if strings.TrimSpace(content) != "" {
		blocks = append(blocks, ChatBlock{Type: ChatBlockText, Text: content})
	}
	if thinking != "" {
		blocks = append(blocks, ChatBlock{Type: ChatBlockText, Text: thinking, Presentation: "thinking"})
	}
	for i, item := range rawCalls {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := trimStr(cm["name"])
		if name == "" {
			continue
		}
		blocks = append(blocks, ChatBlock{
			Type:   ChatBlockToolCall,
			Name:   name,
			Input:  normalizeAntigravityToolArgs(cm["args"]),
			CallID: step + ":" + strconv.Itoa(i),
		})
	}
	if len(blocks) == 0 {
		return "", nil
	}
	role := ChatRoleAssistant
	if len(blocks) == 1 && blocks[0].Presentation == "thinking" {
		role = ChatRoleReasoning
	}
	out := meta.msg(role, blocks...)
	out.Model = trimStr(rec["model"])
	if usage := parseAntigravityUsage(rec); usage != nil {
		out.Usage = usage
	}
	return recordID, out
}

func decodeAntigravityGenericRecord(rec map[string]any, step, recordID string, meta transcriptMeta) (string, *ChatMessage) {
	raw := asString(rec["content"])
	body := stripAntigravityGenericHeader(raw)
	status := strings.ToUpper(trimStr(rec["status"]))
	exitCode, hasExit := parseAntigravityInt(rec["exit_code"])
	isErr := status == "ERROR" || status == "FAILED" || (hasExit && exitCode != 0)
	if strings.TrimSpace(body) == "" && !hasExit && !isErr {
		return "", nil
	}
	blk := ChatBlock{
		Type:    ChatBlockToolResult,
		CallID:  step,
		Output:  body,
		IsError: isErr,
	}
	if status != "" {
		blk.Presentation = strings.ToLower(status)
	}
	return recordID, meta.msg(ChatRoleTool, blk)
}

var (
	agyTranscriptKeyAliases = map[string]string{
		"Path":               "file_path",
		"AbsolutePath":       "file_path",
		"TargetFile":         "file_path",
		"Content":            "content",
		"CodeContent":        "content",
		"CommandLine":        "command",
		"Url":                "url",
		"Query":              "query",
		"Pattern":            "pattern",
		"SearchDirectory":    "directory",
		"DirectoryPath":      "directory",
		"StartLine":          "start_line",
		"EndLine":            "end_line",
		"Edits":              "edits",
		"TargetContent":      "old_string",
		"ReplacementContent": "new_string",
		"ReplacementChunks":  "edits",
		"ToolSummary":        "toolSummary",
		"tool_summary":       "toolSummary",
	}
	agyTranscriptEditKeyAliases = map[string]string{
		"Target":             "old_string",
		"Replacement":        "new_string",
		"TargetContent":      "old_string",
		"ReplacementContent": "new_string",
		"StartLine":          "start_line",
		"EndLine":            "end_line",
	}
)

func normalizeAntigravityToolArgs(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	decoded := make(map[string]any, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			var parsed any
			trimmed := strings.TrimSpace(s)
			if len(trimmed) >= 2 && ((trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') ||
				(trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}') ||
				(trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']')) {
				if json.Unmarshal([]byte(trimmed), &parsed) == nil {
					decoded[k] = parsed
					continue
				}
			}
		}
		decoded[k] = v
	}
	_, hasReplacement := decoded["Replacement"]
	out := make(map[string]any, len(decoded))
	for k, v := range decoded {
		next, mapped := agyTranscriptKeyAliases[k]
		if !mapped && hasReplacement {
			next, mapped = agyTranscriptEditKeyAliases[k]
		}
		if mapped {
			if _, exists := decoded[next]; exists || (next == "file_path" && decoded["path"] != nil) {
				mapped = false
			}
		}
		targetKey := k
		if mapped {
			targetKey = next
		}
		if targetKey == "edits" {
			out[targetKey] = normalizeAntigravityEditList(v)
		} else {
			out[targetKey] = v
		}
	}
	return out
}

func normalizeAntigravityEditList(v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, len(list))
	for i, item := range list {
		em, ok := item.(map[string]any)
		if !ok {
			out[i] = item
			continue
		}
		aliased := make(map[string]any, len(em))
		for k, val := range em {
			if next, mapped := agyTranscriptEditKeyAliases[k]; mapped {
				if _, exists := em[next]; !exists {
					aliased[next] = val
					continue
				}
			}
			aliased[k] = val
		}
		out[i] = aliased
	}
	return out
}

func stripAntigravityGenericHeader(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	for _, prefix := range []string{"Created At: ", "Completed At: "} {
		if strings.HasPrefix(s, prefix) {
			if nl := strings.IndexByte(s, '\n'); nl >= 0 {
				s = s[nl+1:]
			}
		}
	}
	return strings.TrimSpace(s)
}

func parseAntigravityUsage(rec map[string]any) *ChatTokenUsage {
	inTok, _ := parseAntigravityInt(rec["input_tokens"])
	cacheRead, _ := parseAntigravityInt(rec["cache_read_tokens"])
	cacheWrite, _ := parseAntigravityInt(rec["cache_write_tokens"])
	outTok, _ := parseAntigravityInt(rec["output_tokens"])
	if inTok <= 0 && cacheRead <= 0 && cacheWrite <= 0 && outTok <= 0 {
		return nil
	}
	return &ChatTokenUsage{
		InputTokens:              int64(inTok),
		CacheCreationInputTokens: int64(cacheWrite),
		CacheReadInputTokens:     int64(cacheRead),
		OutputTokens:             int64(outTok),
	}
}

func parseAntigravityInt(v any) (int, bool) {
	switch tv := v.(type) {
	case float64:
		return int(tv), true
	case int:
		return tv, true
	case int64:
		return int(tv), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(tv))
		return n, err == nil
	default:
		return 0, false
	}
}

// HasAntigravityTruncatedField reports whether rec's truncated_fields list names field.
func HasAntigravityTruncatedField(rec map[string]any, field string) bool {
	if rec == nil || strings.TrimSpace(field) == "" {
		return false
	}
	for _, item := range asSlice(rec["truncated_fields"]) {
		if strings.EqualFold(trimStr(item), field) {
			return true
		}
	}
	return false
}

// AntigravityFullTranscriptPath resolves the sibling untruncated transcript_full.jsonl
// for a compact Antigravity transcript.jsonl (or chunk file), rejecting symlinks.
func AntigravityFullTranscriptPath(transcriptPath string) (string, bool) {
	cleaned := filepath.Clean(strings.TrimSpace(transcriptPath))
	if cleaned == "" {
		return "", false
	}
	dir := filepath.Dir(cleaned)
	base := filepath.Base(cleaned)
	var candidates []string
	if strings.EqualFold(base, antigravityFileShort) {
		candidates = append(candidates, filepath.Join(dir, antigravityFileFull))
	} else if strings.EqualFold(filepath.Base(dir), "transcript") && isJSONLChunkName(base) {
		parent := filepath.Dir(dir)
		candidates = append(candidates,
			filepath.Join(parent, "transcript_full", base),
			filepath.Join(filepath.Dir(parent), antigravityFileFull),
		)
	}
	for _, cand := range candidates {
		info, err := os.Lstat(cand)
		if err == nil && info.Mode().IsRegular() {
			return cand, true
		}
	}
	return "", false
}

// ResolveAntigravityFullStep reads the sibling transcript_full.jsonl for transcriptPath
// and returns the untruncated ChatMessage matching stepIndex when present.
func ResolveAntigravityFullStep(transcriptPath, stepIndex string) (*ChatMessage, bool) {
	want := strings.TrimSpace(stepIndex)
	if !isDigitsOnly(want) {
		return nil, false
	}
	fullPath, ok := AntigravityFullTranscriptPath(transcriptPath)
	if !ok {
		return nil, false
	}
	idx, err := loadAntigravityFullStepIndex(fullPath, want)
	if err != nil {
		return nil, false
	}
	msg, found := idx[want]
	return msg, found
}

const maxCachedFullTranscriptFiles = 32

type antigravityFullIndexEntry struct {
	size    int64
	mtime   int64
	offsets map[string]int64
	usedSeq uint64
}

var antigravityFullIndexCache = struct {
	mu      sync.Mutex
	seq     uint64
	entries map[string]*antigravityFullIndexEntry
}{
	entries: make(map[string]*antigravityFullIndexEntry),
}

func getOrBuildAntigravityFullOffsets(fullPath string) (map[string]int64, bool) {
	info, err := os.Lstat(fullPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	sz := info.Size()
	mt := info.ModTime().UTC().UnixNano()

	antigravityFullIndexCache.mu.Lock()
	if ent, ok := antigravityFullIndexCache.entries[fullPath]; ok && ent.size == sz && ent.mtime == mt {
		antigravityFullIndexCache.seq++
		ent.usedSeq = antigravityFullIndexCache.seq
		offsets := ent.offsets
		antigravityFullIndexCache.mu.Unlock()
		return offsets, true
	}
	antigravityFullIndexCache.mu.Unlock()

	offsets, err := indexAntigravityFullStepOffsets(fullPath)
	if err != nil {
		return nil, false
	}

	antigravityFullIndexCache.mu.Lock()
	if len(antigravityFullIndexCache.entries) >= maxCachedFullTranscriptFiles {
		var oldestKey string
		var oldestSeq uint64
		for k, v := range antigravityFullIndexCache.entries {
			if oldestKey == "" || v.usedSeq < oldestSeq {
				oldestKey = k
				oldestSeq = v.usedSeq
			}
		}
		if oldestKey != "" {
			delete(antigravityFullIndexCache.entries, oldestKey)
		}
	}
	antigravityFullIndexCache.seq++
	antigravityFullIndexCache.entries[fullPath] = &antigravityFullIndexEntry{
		size:    sz,
		mtime:   mt,
		offsets: offsets,
		usedSeq: antigravityFullIndexCache.seq,
	}
	antigravityFullIndexCache.mu.Unlock()
	return offsets, true
}

func indexAntigravityFullStepOffsets(fullPath string) (map[string]int64, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	out := make(map[string]int64)
	reader := bufio.NewReaderSize(f, 64<<10)
	var offset int64
	var linePrefix []byte
	for {
		lineStart := offset
		linePrefix = linePrefix[:0]
		for {
			frag, rerr := reader.ReadSlice('\n')
			offset += int64(len(frag))
			if len(linePrefix) < 512 {
				need := min(512-len(linePrefix), len(frag))
				linePrefix = append(linePrefix, frag[:need]...)
			}
			if errors.Is(rerr, bufio.ErrBufferFull) {
				continue
			}
			if len(linePrefix) > 0 {
				if step, ok := extractStepIndexFast(linePrefix); ok {
					out[step] = lineStart
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					return out, nil
				}
				return out, rerr
			}
			break
		}
	}
}

var (
	stepIndexKeyBytes  = []byte(`"step_index"`)
	fullStepReaderPool = sync.Pool{
		New: func() any {
			return bufio.NewReaderSize(nil, 32<<10)
		},
	}
)

// ExtractAntigravityStepIndexInt extracts the integer step_index from a JSONL line without unmarshaling.
func ExtractAntigravityStepIndexInt(raw []byte) (int, bool) {
	head := raw
	if len(head) > 256 {
		head = raw[:256]
	}
	idx := bytes.Index(head, stepIndexKeyBytes)
	if idx < 0 && len(raw) > 256 {
		idx = bytes.Index(raw, stepIndexKeyBytes)
		head = raw
	}
	if idx < 0 {
		return 0, false
	}
	p := head[idx+len(stepIndexKeyBytes):]
	for len(p) > 0 && (p[0] == ' ' || p[0] == '\t' || p[0] == ':') {
		p = p[1:]
	}
	if len(p) == 0 {
		return 0, false
	}
	quoted := p[0] == '"'
	if quoted {
		p = p[1:]
	}
	if len(p) == 0 || p[0] < '0' || p[0] > '9' {
		return 0, false
	}
	n := 0
	i := 0
	for i < len(p) && p[i] >= '0' && p[i] <= '9' {
		n = n*10 + int(p[i]-'0')
		i++
	}
	if quoted && (i >= len(p) || p[i] != '"') {
		return 0, false
	}
	return n, true
}

func extractStepIndexFast(prefix []byte) (string, bool) {
	idx := bytes.Index(prefix, stepIndexKeyBytes)
	if idx < 0 {
		return "", false
	}
	p := prefix[idx+len(stepIndexKeyBytes):]
	for len(p) > 0 && (p[0] == ' ' || p[0] == '\t' || p[0] == ':') {
		p = p[1:]
	}
	if len(p) == 0 {
		return "", false
	}
	if p[0] == '"' {
		p = p[1:]
		end := bytes.IndexByte(p, '"')
		if end <= 0 {
			return "", false
		}
		return string(p[:end]), true
	}
	end := 0
	for end < len(p) && p[end] >= '0' && p[end] <= '9' {
		end++
	}
	if end == 0 {
		return "", false
	}
	return string(p[:end]), true
}

func readAntigravityFullStepFromFile(f *os.File, br *bufio.Reader, offset int64) (*ChatMessage, bool) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, false
	}
	br.Reset(f)
	raw, err := readBoundedDecoderLine(br, MaxTranscriptRecordBytes)
	if len(raw) == 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return nil, false
	}
	rec := parseJSONMap(string(raw))
	if rec == nil {
		return nil, false
	}
	_, msg := DecodeAntigravityRecord(rec)
	return msg, msg != nil
}

func readAntigravityFullStepAt(fullPath string, offset int64) (*ChatMessage, bool) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	br := fullStepReaderPool.Get().(*bufio.Reader)
	defer func() {
		br.Reset(nil)
		fullStepReaderPool.Put(br)
	}()
	return readAntigravityFullStepFromFile(f, br, offset)
}

// NewAntigravityStreamDecoderForFile returns a file-backed LineDecoder that reuses
// one open handle and pooled reader for transcript_full.jsonl until closeFn is called.
func NewAntigravityStreamDecoderForFile(transcriptPath string) (LineDecoder, func()) {
	fullPath, hasFull := AntigravityFullTranscriptPath(transcriptPath)
	if !hasFull {
		return DecodeAntigravityLine, func() {}
	}
	var (
		mu      sync.Mutex
		offsets map[string]int64
		loaded  bool
		fullF   *os.File
		fullBR  *bufio.Reader
		closed  bool
	)
	closeFn := func() {
		mu.Lock()
		closed = true
		f := fullF
		fullF = nil
		br := fullBR
		fullBR = nil
		mu.Unlock()
		if br != nil {
			br.Reset(nil)
			fullStepReaderPool.Put(br)
		}
		if f != nil {
			_ = f.Close()
		}
	}
	lookup := func(step string) (*ChatMessage, bool) {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return nil, false
		}
		if !loaded {
			if idx, ok := getOrBuildAntigravityFullOffsets(fullPath); ok {
				offsets = idx
			}
			loaded = true
		}
		off, ok := offsets[step]
		if !ok {
			if idx, ok2 := getOrBuildAntigravityFullOffsets(fullPath); ok2 {
				offsets = idx
				off, ok = offsets[step]
			}
		}
		if !ok {
			return nil, false
		}
		if fullF == nil {
			f, err := os.Open(fullPath)
			if err != nil {
				return nil, false
			}
			fullF = f
		}
		if fullBR == nil {
			fullBR = fullStepReaderPool.Get().(*bufio.Reader)
		}
		return readAntigravityFullStepFromFile(fullF, fullBR, off)
	}
	dec := func(line, _ string) *ChatMessage {
		if strings.Contains(line, `"truncated_fields"`) {
			if step, ok := extractStepIndexFast([]byte(line)); ok {
				if fullMsg, found := lookup(step); found && fullMsg != nil {
					return fullMsg
				}
			}
		}
		rec := parseJSONMap(line)
		if rec == nil {
			return nil
		}
		_, msg := DecodeAntigravityRecord(rec)
		needsFull := HasAntigravityTruncatedField(rec, "content") ||
			HasAntigravityTruncatedField(rec, "tool_calls") ||
			HasAntigravityTruncatedField(rec, "thinking")
		if !needsFull {
			return msg
		}
		if msg == nil && trimStr(rec["type"]) == "SYSTEM_MESSAGE" {
			return nil
		}
		step, ok := parseStepIndex(rec["step_index"])
		if !ok {
			return msg
		}
		if fullMsg, found := lookup(step); found && fullMsg != nil {
			return fullMsg
		}
		return msg
	}
	return dec, closeFn
}

// NewAntigravityLineDecoderForFile returns an Antigravity LineDecoder that resolves
// truncated_fields from sibling transcript_full.jsonl when available, else compact line.
func NewAntigravityLineDecoderForFile(transcriptPath string) LineDecoder {
	fullPath, hasFull := AntigravityFullTranscriptPath(transcriptPath)
	if !hasFull {
		return DecodeAntigravityLine
	}
	var (
		mu      sync.Mutex
		offsets map[string]int64
		loaded  bool
	)
	lookup := func(step string) (*ChatMessage, bool) {
		mu.Lock()
		if !loaded {
			if idx, ok := getOrBuildAntigravityFullOffsets(fullPath); ok {
				offsets = idx
			}
			loaded = true
		}
		off, ok := offsets[step]
		mu.Unlock()
		if !ok {
			if idx, ok2 := getOrBuildAntigravityFullOffsets(fullPath); ok2 {
				mu.Lock()
				offsets = idx
				off, ok = offsets[step]
				mu.Unlock()
			}
		}
		if !ok {
			return nil, false
		}
		return readAntigravityFullStepAt(fullPath, off)
	}
	return func(line, _ string) *ChatMessage {
		if strings.Contains(line, `"truncated_fields"`) {
			if step, ok := extractStepIndexFast([]byte(line)); ok {
				if fullMsg, found := lookup(step); found && fullMsg != nil {
					return fullMsg
				}
			}
		}
		rec := parseJSONMap(line)
		if rec == nil {
			return nil
		}
		_, msg := DecodeAntigravityRecord(rec)
		needsFull := HasAntigravityTruncatedField(rec, "content") ||
			HasAntigravityTruncatedField(rec, "tool_calls") ||
			HasAntigravityTruncatedField(rec, "thinking")
		if !needsFull {
			return msg
		}
		if msg == nil && trimStr(rec["type"]) == "SYSTEM_MESSAGE" {
			return nil
		}
		step, ok := parseStepIndex(rec["step_index"])
		if !ok {
			return msg
		}
		if fullMsg, found := lookup(step); found && fullMsg != nil {
			return fullMsg
		}
		return msg
	}
}

func loadAntigravityFullStepIndex(fullPath, targetStep string) (map[string]*ChatMessage, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	out := make(map[string]*ChatMessage)
	reader := bufio.NewReaderSize(f, 64<<10)
	for {
		raw, rerr := readBoundedDecoderLine(reader, MaxTranscriptRecordBytes)
		if len(raw) > 0 {
			rec := parseJSONMap(string(raw))
			if rec != nil {
				if step, ok := parseStepIndex(rec["step_index"]); ok && (targetStep == "" || step == targetStep) {
					if _, msg := DecodeAntigravityRecord(rec); msg != nil {
						out[step] = msg
						if targetStep != "" {
							return out, nil
						}
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return out, rerr
		}
	}
	return out, nil
}

func readBoundedDecoderLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf bytes.Buffer
	oversized := false
	for {
		frag, err := r.ReadSlice('\n')
		if !oversized {
			if buf.Len()+len(frag) > maxBytes {
				buf.Reset()
				oversized = true
			} else {
				buf.Write(frag)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if oversized {
			return nil, err
		}
		return bytes.TrimRight(buf.Bytes(), "\r\n"), err
	}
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
		ts, hasTS := parseTimestampMs(rec["timestamp"])
		meta := transcriptMeta{id: idOrFallback(rec["id"], fallbackID), ts: ts, hasTS: hasTS}
		if typ == "compaction" {
			return meta.compactionMsg(summary)
		}
		return meta.msg(ChatRoleSystem, ChatBlock{Type: ChatBlockText, Text: summary, Presentation: typ})
	}
	if msg := asMap(rec["message"]); msg != nil && asString(msg["role"]) == "system" {
		return nil
	}
	return decodeOmpRecord(rec, fallbackID)
}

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
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	meta := transcriptMeta{id: idOrFallback(rec["id"], fallbackID), ts: ts, hasTS: hasTS}

	if typ == "compaction" {
		return meta.compactionMsg(compactionStatusText)
	}
	if typ == "custom_message" {
		if !isTrue(rec["display"]) {
			return nil
		}
		blocks := ompCustomMessageBlocks(rec)
		if len(blocks) == 0 {
			return nil
		}
		return meta.msg(ChatRoleSystem, blocks...)
	}

	msg := asMap(rec["message"])
	if msg == nil {
		return nil
	}
	role := trimStr(msg["role"])
	if role == "toolResult" {
		return meta.msg(ChatRoleTool, ChatBlock{
			Type:    ChatBlockToolResult,
			Output:  toolResultText(msg["content"]),
			CallID:  trimStr(msg["toolCallId"]),
			IsError: isTrue(msg["isError"]),
		})
	}
	if role == "bashExecution" || role == "pythonExecution" {
		return meta.msg(ChatRoleTool, ompExecutionBlocks(role, msg)...)
	}
	if role == "fileMention" {
		paths := ompFileMentionPaths(msg["files"])
		if len(paths) == 0 {
			return nil
		}
		for i := range paths {
			paths[i] = "@" + paths[i]
		}
		return meta.textMsg(ChatRoleSystem, strings.Join(paths, "\n"))
	}
	if (role == "custom" || role == "hookMessage") && !isTrue(msg["display"]) {
		return nil
	}
	blocks := ompContentBlocks(msg["content"])
	if len(blocks) == 0 {
		if role == "assistant" && asString(msg["stopReason"]) == "aborted" {
			return meta.textMsg(ChatRoleSystem, interruptedStatusText)
		}
		return nil
	}
	if role == "developer" && hasOmpTodoReminder(blocks) {
		return meta.msg(ChatRoleSystem, ChatBlock{Type: ChatBlockText, Text: "", Presentation: "reply-boundary"})
	}
	if role == "assistant" {
		out := meta.msg(ChatRoleAssistant, blocks...)
		out.Model = trimStr(msg["model"])
		out.Provider = trimStr(msg["provider"])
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
	return meta.msg(chatRole, blocks...)
}

func DecodeCodexLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	payload := asMap(rec["payload"])
	if payload == nil {
		meta := transcriptMeta{id: idOrFallback(rec["id"], fallbackID), ts: ts, hasTS: hasTS}
		if asString(rec["type"]) == "message" {
			role := codexRole(asString(rec["role"]))
			if role == "" {
				return nil
			}
			blocks := filterCodexSkillBlocks(role, codexTurnBlocks(rec["content"]))
			if len(blocks) == 0 {
				return nil
			}
			return meta.msg(role, blocks...)
		}
		return codexResponseItem(rec, meta)
	}
	meta := transcriptMeta{id: idOrFallback(payload["id"], fallbackID), ts: ts, hasTS: hasTS}
	switch asString(rec["type"]) {
	case "response_item":
		if asString(payload["type"]) == "image_generation_call" && isNumber(rec["ordinal"]) {
			return nil
		}
		return codexResponseItem(payload, meta)
	case "event_msg":
		return codexEventMessage(payload, meta)
	default:
		return nil
	}
}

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
	meta := transcriptMeta{id: idOrFallback(rec["uuid"], fallbackID), ts: ts, hasTS: hasTS}
	parentID := trimStr(rec["parentUuid"])

	if roleStr == "system" && asString(rec["subtype"]) == "compact_boundary" && !isTrue(rec["isSidechain"]) {
		out := meta.compactionMsg(compactionStatusText)
		out.ParentID = parentID
		return out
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
	meta.id = idOrFallback(firstTrimStr(rec["uuid"], msg["id"]), fallbackID)
	out := meta.msg(claudeResolvedRole(roleStr, blocks, msg["content"]), blocks...)
	out.ParentID = parentID
	out.Model = trimStr(msg["model"])
	if roleStr == "assistant" {
		out.Usage = claudeTokenUsage(msg["usage"])
	}
	return out
}

func claudeTokenUsage(raw any) *ChatTokenUsage {
	m := asMap(raw)
	if m == nil {
		return nil
	}
	inTok := nonNegInt64(m["input_tokens"])
	cacheCreate := nonNegInt64(m["cache_creation_input_tokens"])
	cacheRead := nonNegInt64(m["cache_read_input_tokens"])
	outTok := nonNegInt64(m["output_tokens"])
	if inTok <= 0 && cacheCreate <= 0 && cacheRead <= 0 && outTok <= 0 {
		return nil
	}
	return &ChatTokenUsage{
		InputTokens:              inTok,
		CacheCreationInputTokens: cacheCreate,
		CacheReadInputTokens:     cacheRead,
		OutputTokens:             outTok,
	}
}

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
	meta := transcriptMeta{id: prefixedID(fallbackID, rec["id"]), ts: ts, hasTS: hasTS}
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
		return meta.textMsg(ChatRoleUser, text)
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
			blocks = append(blocks, ChatBlock{
				Type:   ChatBlockToolCall,
				Name:   idOrFallback(req["name"], "tool"),
				Input:  maybeParseJSON(req["arguments"]),
				CallID: trimStr(req["toolCallId"]),
			})
		}
		if len(blocks) == 0 {
			return nil
		}
		out := meta.msg(ChatRoleAssistant, blocks...)
		out.Model = trimStr(data["model"])
		return out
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
		return meta.msg(ChatRoleTool, ChatBlock{
			Type:    ChatBlockToolResult,
			Output:  output,
			CallID:  trimStr(data["toolCallId"]),
			IsError: isErr,
		})
	default:
		return nil
	}
}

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
	meta := transcriptMeta{id: prefixedID(fallbackID, rec["id"]), ts: ts, hasTS: hasTS}
	switch typ {
	case "user", "assistant":
		if typ == "user" && (trimStr(rec["synthetic_reason"]) != "" || isGrokBootstrapContext(body["content"])) {
			return nil
		}
		blocks := contentBlocks(body["content"])
		role := ChatRoleUser
		if typ == "assistant" {
			role = ChatRoleAssistant
			blocks = append(blocks, grokToolCallBlocks(body["tool_calls"])...)
		}
		if len(blocks) == 0 {
			return nil
		}
		return meta.msg(role, blocks...)
	case "reasoning":
		text := trimStr(rec["text"])
		if text == "" {
			text = codexSummaryText(rec["summary"])
		}
		if text == "" {
			text = trimStr(asMap(rec["content"])["text"])
		}
		if text == "" {
			return nil
		}
		return meta.textMsg(ChatRoleReasoning, text)
	case "backend_tool_call", "tool_call":
		name := firstTrimStr(asMap(rec["kind"])["tool_type"], rec["name"], rec["tool"], "tool")
		input := firstNonNil(rec["kind"], rec["arguments"], rec["input"])
		return meta.msg(ChatRoleAssistant, ChatBlock{Type: ChatBlockToolCall, Name: name, Input: input})
	case "tool_result":
		rawOut := firstNonNil(rec["content"], rec["output"], rec["result"])
		return meta.msg(ChatRoleTool, ChatBlock{
			Type:    ChatBlockToolResult,
			Output:  toolResultText(rawOut),
			IsError: isTrue(rec["is_error"]) || isTrue(rec["isError"]),
		})
	default:
		return nil
	}
}

func DecodeOpenCodeLine(line, fallbackID string) *ChatMessage {
	rec := parseJSONMap(line)
	if rec == nil {
		return nil
	}
	roleStr := firstTrimStr(rec["role"], asMap(rec["info"])["role"])
	if roleStr != "user" && roleStr != "assistant" && roleStr != "tool" {
		return nil
	}
	ts, hasTS := parseTimestampMs(rec["timestamp"])
	if !hasTS {
		ts, hasTS = parseTimestampMs(rec["created_at"])
	}
	meta := transcriptMeta{id: idOrFallback(rec["id"], fallbackID), ts: ts, hasTS: hasTS}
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
	out := meta.msg(ChatRole(roleStr), blocks...)
	out.Model = trimStr(rec["model"])
	return out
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

func codexResponseItem(payload map[string]any, meta transcriptMeta) *ChatMessage {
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
		return meta.msg(role, blocks...)
	case "reasoning":
		text := trimStr(payload["text"])
		if text == "" {
			text = codexSummaryText(payload["summary"])
		}
		if text == "" {
			return nil
		}
		return meta.textMsg(ChatRoleReasoning, text)
	case "function_call", "local_shell_call", "custom_tool_call":
		name := idOrFallback(payload["name"], "tool")
		input := firstNonNil(payload["arguments"], payload["input"], payload["action"])
		return meta.msg(ChatRoleAssistant, ChatBlock{
			Type: ChatBlockToolCall, Name: name, Input: input, CallID: trimStr(payload["call_id"]),
		})
	case "function_call_output", "custom_tool_call_output":
		outMap := asMap(payload["output"])
		rawOut := payload["output"]
		isErr := false
		if outMap != nil {
			isErr = isFalse(outMap["success"]) || isTrue(outMap["is_error"])
			rawOut = firstNonNil(outMap["content"], outMap["output"], rawOut)
		}
		return meta.msg(ChatRoleTool, ChatBlock{
			Type:    ChatBlockToolResult,
			Output:  toolResultText(rawOut),
			CallID:  trimStr(payload["call_id"]),
			IsError: isErr,
		})
	default:
		return nil
	}
}

func codexEventMessage(payload map[string]any, meta transcriptMeta) *ChatMessage {
	typ := asString(payload["type"])
	switch typ {
	case "turn_aborted":
		return meta.textMsg(ChatRoleSystem, interruptedStatusText)
	case "context_compacted":
		return meta.compactionMsg(compactionStatusText)
	case "user_message", "agent_message":
		text := trimStr(payload["message"])
		if text == "" {
			return nil
		}
		role := ChatRoleUser
		if typ == "agent_message" {
			role = ChatRoleAssistant
		}
		return meta.textMsg(role, text)
	case "item_completed":
		item := asMap(payload["item"])
		if item == nil {
			return nil
		}
		itemMeta := transcriptMeta{id: idOrFallback(item["id"], meta.id), ts: meta.ts, hasTS: meta.hasTS}
		itemType := asString(item["type"])
		switch itemType {
		case "ContextCompaction":
			return itemMeta.compactionMsg(compactionStatusText)
		case "UserMessage", "user_message", "AgentMessage", "agent_message":
			blocks := codexTurnBlocks(item["content"])
			if len(blocks) == 0 {
				return nil
			}
			role := ChatRoleUser
			if itemType == "AgentMessage" || itemType == "agent_message" {
				role = ChatRoleAssistant
			}
			return itemMeta.msg(role, blocks...)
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
			if url := firstTrimStr(item["image_url"], item["url"]); url != "" {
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
			if t := firstTrimStr(m["text"], m["summary_text"]); t != "" {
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
			if t := firstTrimStr(m["thinking"], m["text"]); t != "" {
				out = append(out, ChatBlock{Type: ChatBlockText, Text: t})
			}
		case "tool_use", "toolCall":
			out = append(out, ChatBlock{
				Type:   ChatBlockToolCall,
				Name:   idOrFallback(m["name"], "tool"),
				Input:  firstNonNil(m["input"], m["arguments"]),
				CallID: trimStr(m["id"]),
			})
		case "tool_result":
			out = append(out, ChatBlock{
				Type:    ChatBlockToolResult,
				Output:  toolResultText(m["content"]),
				CallID:  trimStr(m["tool_use_id"]),
				IsError: isTrue(m["is_error"]),
			})
		case "image", "input_image":
			url := firstTrimStr(m["url"], m["image_url"])
			if url == "" {
				if src := asMap(m["source"]); src != nil {
					url = trimStr(src["url"])
					if url == "" && asString(src["type"]) == "base64" {
						if data := trimStr(src["data"]); data != "" {
							media := idOrFallback(src["media_type"], "image/png")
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
			if t := firstTrimStr(m["thinking"], m["text"]); t != "" {
				out = append(out, ChatBlock{Type: ChatBlockText, Text: t})
			}
		case "toolCall":
			out = append(out, ChatBlock{
				Type: ChatBlockToolCall, Name: idOrFallback(m["name"], "tool"), Input: m["arguments"], CallID: trimStr(m["id"]),
			})
		case "image":
			if data := trimStr(m["data"]); data != "" && !strings.HasPrefix(data, "blob:") {
				mime := idOrFallback(m["mimeType"], "image/png")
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
		src := idOrFallback(entry["advisor"], "Advisor")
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
		name := firstTrimStr(m["name"], m["tool"], "tool")
		input := firstNonNil(m["arguments"], m["input"], m["args"])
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
		if tag := matchContextTag(rest); tag != "" {
			closeTag := "</" + tag[1:]
			end := strings.Index(rest, closeTag)
			if end < 0 {
				return strings.TrimSpace(rest)
			}
			pos += end + len(closeTag)
		} else if strings.HasPrefix(rest, "[Orca: ") || strings.HasPrefix(rest, "[NeoWarp: ") {
			nl := strings.IndexAny(rest, "\r\n")
			closeIdx := strings.IndexByte(rest, ']')
			if closeIdx <= 0 || (nl >= 0 && nl < closeIdx) {
				return strings.TrimSpace(rest)
			}
			pos += closeIdx + 1
		} else {
			if pos == 0 {
				return text
			}
			return strings.TrimSpace(rest)
		}
		for pos < len(text) && (text[pos] == '\r' || text[pos] == '\n') {
			pos++
		}
	}
	return ""
}

func matchContextTag(s string) string {
	for _, tag := range [2]string{"<orca_context>", "<neowarp_context>"} {
		if strings.HasPrefix(s, tag) {
			return tag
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
		if isDigitsOnly(x) {
			return x, true
		}
	}
	return "", false
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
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
		return normalizeUnixMs(x)
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC().UnixMilli(), true
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return normalizeUnixMs(n)
		}
	}
	return 0, false
}

func normalizeUnixMs(n int64) (int64, bool) {
	if n <= 0 {
		return 0, false
	}
	if n < 1e12 {
		return n * 1000, true
	}
	return n, true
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

type transcriptMeta struct {
	id    string
	ts    int64
	hasTS bool
}

func (m transcriptMeta) msg(role ChatRole, blocks ...ChatBlock) *ChatMessage {
	return &ChatMessage{
		ID:           m.id,
		Role:         role,
		Blocks:       blocks,
		TimestampMs:  m.ts,
		HasTimestamp: m.hasTS,
		Source:       ChatSourceTranscript,
	}
}

func (m transcriptMeta) textMsg(role ChatRole, text string) *ChatMessage {
	return m.msg(role, ChatBlock{Type: ChatBlockText, Text: text})
}

func (m transcriptMeta) compactionMsg(summary string) *ChatMessage {
	if summary == "" {
		summary = compactionStatusText
	}
	return m.msg(ChatRoleSystem, ChatBlock{Type: ChatBlockText, Text: summary, Presentation: "compaction"})
}

func idOrFallback(v any, fallback string) string {
	if s := trimStr(v); s != "" {
		return s
	}
	return fallback
}

func prefixedID(fallback string, v any) string {
	if rid := trimStr(v); rid != "" {
		return fallback + ":" + rid
	}
	return fallback
}

func firstTrimStr(vals ...any) string {
	for _, v := range vals {
		if s := trimStr(v); s != "" {
			return s
		}
	}
	return ""
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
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
