package acp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	agyUsagePollInterval       = 200 * time.Millisecond
	agyUsageMaxPollInterval    = 2 * time.Second
	agyLookupMinBackoff        = 400 * time.Millisecond
	agyLookupMaxBackoff        = 5 * time.Second
	agyCompactFlushWait        = 400 * time.Millisecond
	agyCompactFlushPoll        = 25 * time.Millisecond
	agyAutoCompactStepOverhead = 256
	agyUsageMaxLineBytes       = 8 << 20
	agyFullLineMaxBytes        = 8 << 20
	agyFullMaxScanBytes        = 32 << 20
	agyFullTailScanBytes       = 4 << 20
	agyImageTokenEst           = 258
	agyFallbackInstructionsMax = 16000
)

type agyUsageTotals struct {
	Input      int64
	CacheRead  int64
	CacheWrite int64
	Output     int64
}

func (a *agyUsageTotals) add(b agyUsageTotals) {
	a.Input += max(b.Input, 0)
	a.CacheRead += max(b.CacheRead, 0)
	a.CacheWrite += max(b.CacheWrite, 0)
	a.Output += max(b.Output, 0)
}

type agyStepUsage struct {
	StepIndex int
	Status    string
	Step      agyUsageTotals
	Session   agyUsageTotals
}

type agyTranscriptEvent struct {
	agyStepUsage
	IsCheckpoint     bool
	PreCompactTokens int64
	PostCompactConv  int64
}

type agyStepKey struct {
	stepIndex int
	recType   string
	status    string
}

type agyTranscriptRecord struct {
	StepIndex        int               `json:"step_index"`
	Type             string            `json:"type"`
	Status           string            `json:"status"`
	Content          string            `json:"content"`
	Media            []json.RawMessage `json:"media"`
	TruncatedFields  []string          `json:"truncated_fields"`
	InputTokens      int64             `json:"input_tokens"`
	CacheReadTokens  int64             `json:"cache_read_tokens"`
	CacheWriteTokens int64             `json:"cache_write_tokens"`
	OutputTokens     int64             `json:"output_tokens"`
}

func (r agyTranscriptRecord) usageTotals() agyUsageTotals {
	return agyUsageTotals{
		Input:      max(r.InputTokens, 0),
		CacheRead:  max(r.CacheReadTokens, 0),
		CacheWrite: max(r.CacheWriteTokens, 0),
		Output:     max(r.OutputTokens, 0),
	}
}

type agyPlannerRecord struct {
	StepIndex        int    `json:"step_index"`
	Status           string `json:"status"`
	InputTokens      int64  `json:"input_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
}

func (r agyPlannerRecord) usageTotals() agyUsageTotals {
	return agyUsageTotals{
		Input:      max(r.InputTokens, 0),
		CacheRead:  max(r.CacheReadTokens, 0),
		CacheWrite: max(r.CacheWriteTokens, 0),
		Output:     max(r.OutputTokens, 0),
	}
}

type agyTranscriptUsageTracker struct {
	mu                       sync.Mutex
	cfg                      adapters.SessionConfig
	sessionID                string
	path                     string
	nextLookupAt             time.Time
	lookupBackoff            time.Duration
	tailer                   adapters.JSONLTailer
	seenSteps                map[agyStepKey]bool
	seenPromptSteps          map[int]bool
	hasPrePlanner            bool
	prePlannerBytes          int64
	prePlannerMedia          int
	sawFirstPlanner          bool
	instructionsTokens       int64
	lastContextTokens        int64
	turnSawCheckpoint        bool
	turnCheckpointConvTokens int64
	sessionTotals            agyUsageTotals
	turnTotals               agyUsageTotals
}

func newAgyTranscriptUsageTracker(cfg adapters.SessionConfig, sessionID string) *agyTranscriptUsageTracker {
	return &agyTranscriptUsageTracker{
		cfg:             cfg,
		sessionID:       strings.TrimSpace(sessionID),
		tailer:          adapters.JSONLTailer{MaxLineBytes: agyUsageMaxLineBytes},
		seenSteps:       make(map[agyStepKey]bool),
		seenPromptSteps: make(map[int]bool),
	}
}

func (t *agyTranscriptUsageTracker) seedExisting() (int64, int64) {
	if t == nil {
		return 0, 0
	}
	_, instr := t.drain(true)
	t.mu.Lock()
	t.turnSawCheckpoint = false
	t.turnCheckpointConvTokens = 0
	lastCtx := t.lastContextTokens
	t.mu.Unlock()
	return instr, lastCtx
}

func (t *agyTranscriptUsageTracker) beginTurn() {
	if t == nil {
		return
	}
	_, _ = t.drain(true)
	t.mu.Lock()
	t.turnTotals = agyUsageTotals{}
	t.turnSawCheckpoint = false
	t.turnCheckpointConvTokens = 0
	t.mu.Unlock()
}

func (t *agyTranscriptUsageTracker) turnCheckpointUsage() (saw bool, convTok int64, sessTot agyUsageTotals, instr int64) {
	if t == nil {
		return false, 0, agyUsageTotals{}, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.turnSawCheckpoint, t.turnCheckpointConvTokens, t.sessionTotals, t.instructionsTokens
}

func (t *agyTranscriptUsageTracker) resolvePathLocked(force bool) string {
	if t.path != "" || t.sessionID == "" {
		return t.path
	}
	now := time.Now()
	if !force && !t.nextLookupAt.IsZero() && now.Before(t.nextLookupAt) {
		return ""
	}
	t.path = resolveAntigravityTranscriptPath(t.cfg, t.sessionID)
	if t.path != "" {
		t.lookupBackoff = 0
		t.nextLookupAt = time.Time{}
		return t.path
	}
	if t.lookupBackoff <= 0 {
		t.lookupBackoff = agyLookupMinBackoff
	} else if t.lookupBackoff < agyLookupMaxBackoff {
		t.lookupBackoff = min(t.lookupBackoff*2, agyLookupMaxBackoff)
	}
	t.nextLookupAt = now.Add(t.lookupBackoff)
	return ""
}

func (t *agyTranscriptUsageTracker) hasTranscriptFile() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.resolvePathLocked(true) != ""
}

func (t *agyTranscriptUsageTracker) currentTotals() (sess, turn agyUsageTotals, instr int64) {
	if t == nil {
		return agyUsageTotals{}, agyUsageTotals{}, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionTotals, t.turnTotals, t.instructionsTokens
}

func (t *agyTranscriptUsageTracker) addTailDelta(delta agyUsageTotals) agyUsageTotals {
	if t == nil {
		return delta
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sessionTotals.add(delta)
	t.turnTotals.add(delta)
	return t.sessionTotals
}

func isAgyPromptRecordType(typ string) bool {
	return typ == "USER_INPUT" || typ == "SYSTEM_MESSAGE"
}

func estimateAgyInstructionsTokens(firstPrompt, textBytes int64, mediaCount int) int64 {
	if firstPrompt <= 0 {
		return 0
	}
	mediaTok := int64(max(mediaCount, 0)) * agyImageTokenEst
	for _, div := range []int64{4, 6, 8} {
		est := mediaTok
		if textBytes > 0 {
			est += (textBytes + div - 1) / div
		}
		if firstPrompt > est {
			return firstPrompt - est
		}
	}
	return min(firstPrompt/2, agyFallbackInstructionsMax)
}

func (t *agyTranscriptUsageTracker) drain(silent bool) ([]agyStepUsage, int64) {
	evs, instr := t.drainEvents(silent)
	if len(evs) == 0 {
		return nil, instr
	}
	var steps []agyStepUsage
	for _, ev := range evs {
		if !ev.IsCheckpoint {
			steps = append(steps, ev.agyStepUsage)
		}
	}
	return steps, instr
}

func skipJSONWS(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONString(data []byte, start int) (valStart, valEnd, next int, escaped, ok bool) {
	if start >= len(data) || data[start] != '"' {
		return 0, 0, 0, false, false
	}
	for j := start + 1; j < len(data); j++ {
		switch data[j] {
		case '\\':
			escaped = true
			j++
		case '"':
			return start + 1, j, j + 1, escaped, true
		}
	}
	return 0, 0, 0, false, false
}

func skipJSONValue(data []byte, start int) (int, bool) {
	if start >= len(data) {
		return 0, false
	}
	switch data[start] {
	case '"':
		_, _, next, _, ok := scanJSONString(data, start)
		return next, ok
	case '{', '[':
		depth := 0
		for j := start; j < len(data); j++ {
			switch data[j] {
			case '"':
				_, _, next, _, ok := scanJSONString(data, j)
				if !ok {
					return 0, false
				}
				j = next - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return j + 1, true
				}
			}
		}
		return 0, false
	default:
		j := start
		for j < len(data) {
			switch data[j] {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				return j, j > start
			default:
				j++
			}
		}
		return j, j > start
	}
}

func peekTopLevelJSONString(data []byte, wantKey string) (string, bool) {
	i := skipJSONWS(data, 0)
	if i >= len(data) || data[i] != '{' {
		return "", false
	}
	i++
	for i < len(data) {
		i = skipJSONWS(data, i)
		if i >= len(data) || data[i] == '}' {
			return "", false
		}
		if data[i] == ',' {
			i = skipJSONWS(data, i+1)
		}
		if i >= len(data) || data[i] != '"' {
			return "", false
		}
		kStart, kEnd, next, kEsc, ok := scanJSONString(data, i)
		if !ok {
			return "", false
		}
		i = skipJSONWS(data, next)
		if i >= len(data) || data[i] != ':' {
			return "", false
		}
		i = skipJSONWS(data, i+1)
		if i >= len(data) {
			return "", false
		}
		matched := !kEsc && len(wantKey) == kEnd-kStart && string(data[kStart:kEnd]) == wantKey
		if kEsc {
			var decodedKey string
			if json.Unmarshal(data[kStart-1:kEnd+1], &decodedKey) == nil && decodedKey == wantKey {
				matched = true
			}
		}
		if matched {
			if data[i] != '"' {
				return "", false
			}
			vStart, vEnd, _, vEsc, ok := scanJSONString(data, i)
			if !ok {
				return "", false
			}
			if !vEsc {
				return string(data[vStart:vEnd]), true
			}
			var decodedVal string
			if json.Unmarshal(data[vStart-1:vEnd+1], &decodedVal) != nil {
				return "", false
			}
			return decodedVal, true
		}
		next, ok = skipJSONValue(data, i)
		if !ok {
			return "", false
		}
		i = next
	}
	return "", false
}

func (t *agyTranscriptUsageTracker) drainEvents(silent bool) ([]agyTranscriptEvent, int64) {
	return t.drainEventsWithLookup(silent, true)
}

func (t *agyTranscriptUsageTracker) drainEventsWithLookup(silent, forceLookup bool) ([]agyTranscriptEvent, int64) {
	if t == nil {
		return nil, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessionID == "" {
		return nil, t.instructionsTokens
	}
	if t.resolvePathLocked(forceLookup) == "" {
		return nil, t.instructionsTokens
	}
	var newEvents []agyTranscriptEvent
	_, err := t.tailer.ReadNewLines(t.path, func(_ int, trimmed []byte) {
		recType, ok := peekTopLevelJSONString(trimmed, "type")
		if !ok {
			return
		}
		switch recType {
		case "USER_INPUT", "SYSTEM_MESSAGE":
			if t.sawFirstPlanner {
				return
			}
			var rec agyTranscriptRecord
			if json.Unmarshal(trimmed, &rec) != nil || t.seenPromptSteps[rec.StepIndex] {
				return
			}
			t.seenPromptSteps[rec.StepIndex] = true
			content := rec.Content
			if slices.Contains(rec.TruncatedFields, "content") {
				if full, ok := readTranscriptFullContentByStep(t.path, rec.StepIndex, ""); ok {
					content = full
				}
			}
			t.prePlannerBytes += int64(len(content))
			t.prePlannerMedia += len(rec.Media)
			t.hasPrePlanner = true
		case "CHECKPOINT":
			var rec agyTranscriptRecord
			if json.Unmarshal(trimmed, &rec) != nil {
				return
			}
			stepTot := rec.usageTotals()
			status := strings.ToUpper(strings.TrimSpace(rec.Status))
			key := agyStepKey{stepIndex: rec.StepIndex, recType: recType, status: status}
			hasContent := strings.TrimSpace(rec.Content) != ""
			if ((stepTot == agyUsageTotals{}) && (!hasContent || status != "DONE")) || t.seenSteps[key] {
				return
			}
			t.seenSteps[key] = true
			preTok := max(t.lastContextTokens, stepTot.Input+stepTot.CacheRead+stepTot.CacheWrite)
			if stepTot != (agyUsageTotals{}) {
				t.sessionTotals.add(stepTot)
				if !silent {
					t.turnTotals.add(stepTot)
				}
			}
			convTok := estimateAgyCheckpointConvTokens(t.path, rec)
			t.turnSawCheckpoint = true
			t.turnCheckpointConvTokens = convTok
			if convTok > 0 || t.instructionsTokens > 0 {
				t.lastContextTokens = t.instructionsTokens + convTok
			}
			if !silent {
				newEvents = append(newEvents, agyTranscriptEvent{
					agyStepUsage: agyStepUsage{
						StepIndex: rec.StepIndex,
						Status:    status,
						Step:      stepTot,
						Session:   t.sessionTotals,
					},
					IsCheckpoint:     true,
					PreCompactTokens: preTok,
					PostCompactConv:  convTok,
				})
			}
		case "PLANNER_RESPONSE":
			var rec agyPlannerRecord
			if json.Unmarshal(trimmed, &rec) != nil {
				return
			}
			stepTot := rec.usageTotals()
			status := strings.ToUpper(strings.TrimSpace(rec.Status))
			key := agyStepKey{stepIndex: rec.StepIndex, recType: recType, status: status}
			if (stepTot == agyUsageTotals{}) || t.seenSteps[key] {
				return
			}
			t.seenSteps[key] = true
			t.sessionTotals.add(stepTot)
			t.lastContextTokens = stepTot.Input + stepTot.CacheRead + stepTot.CacheWrite + stepTot.Output
			if !t.sawFirstPlanner {
				t.sawFirstPlanner = true
				firstPrompt := stepTot.Input + stepTot.CacheRead + stepTot.CacheWrite
				if t.hasPrePlanner {
					t.instructionsTokens = estimateAgyInstructionsTokens(
						firstPrompt, t.prePlannerBytes, t.prePlannerMedia,
					)
				}
			}
			if !silent {
				t.turnTotals.add(stepTot)
				newEvents = append(newEvents, agyTranscriptEvent{
					agyStepUsage: agyStepUsage{
						StepIndex: rec.StepIndex,
						Status:    status,
						Step:      stepTot,
						Session:   t.sessionTotals,
					},
				})
			}
		}
	})
	if err != nil {
		return nil, t.instructionsTokens
	}
	return newEvents, t.instructionsTokens
}

func estimateAgyCheckpointConvTokens(transcriptPath string, rec agyTranscriptRecord) int64 {
	content := rec.Content
	if slices.Contains(rec.TruncatedFields, "content") {
		if full, ok := readTranscriptFullContentByStep(transcriptPath, rec.StepIndex, "CHECKPOINT"); ok {
			content = full
		}
	}
	totalBytes := int64(len(content)) + parseAgyTailTruncatedBytes(content)
	if totalBytes > 0 {
		return (totalBytes + 3) / 4
	}
	return max(rec.OutputTokens, 0)
}

func parseAgyTailTruncatedBytes(content string) int64 {
	tail := content
	if len(tail) > 512 {
		tail = tail[len(tail)-512:]
	}
	const prefix = "<truncated "
	const suffix = " bytes>"
	idx := strings.LastIndex(tail, prefix)
	if idx < 0 {
		return 0
	}
	rest := tail[idx+len(prefix):]
	end := strings.Index(rest, suffix)
	if end <= 0 {
		return 0
	}
	after := strings.TrimSpace(rest[end+len(suffix):])
	if after != "" && !strings.HasPrefix(after, "NOTE: The output was truncated") {
		return 0
	}
	n, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return min(n, agyFullTailScanBytes)
}

func readTranscriptFullContentByStep(transcriptPath string, stepIndex int, wantType string) (string, bool) {
	fullPath := filepath.Join(filepath.Dir(transcriptPath), "transcript_full.jsonl")
	info, err := os.Lstat(fullPath)
	if err != nil || pathguard.IsSymlinkOrReparsePoint(info) || !info.Mode().IsRegular() {
		return "", false
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	var src io.Reader = io.LimitReader(f, agyFullMaxScanBytes)
	tailScan := wantType == "CHECKPOINT" && info.Size() > agyFullTailScanBytes
	if tailScan {
		if _, serr := f.Seek(info.Size()-agyFullTailScanBytes, io.SeekStart); serr == nil {
			src = io.LimitReader(f, agyFullTailScanBytes)
		} else {
			tailScan = false
		}
	}
	r := bufio.NewReaderSize(src, 64*1024)
	if tailScan {
		if _, rerr := r.ReadBytes('\n'); rerr != nil {
			return "", false
		}
	}
	for {
		line, rerr := r.ReadBytes('\n')
		if len(line) > 0 && len(line) <= agyFullLineMaxBytes {
			typ, ok := peekTopLevelJSONString(line, "type")
			if ok {
				matchType := isAgyPromptRecordType(typ)
				if wantType != "" {
					matchType = typ == wantType
				}
				if matchType {
					var rec struct {
						StepIndex int    `json:"step_index"`
						Content   string `json:"content"`
					}
					if json.Unmarshal(line, &rec) == nil {
						if rec.StepIndex == stepIndex && rec.Content != "" {
							return rec.Content, true
						}
						if !tailScan && rec.StepIndex > stepIndex {
							return "", false
						}
					}
				}
			}
		}
		if rerr != nil {
			return "", false
		}
	}
}

func isSafeAgySessionID(id string) bool {
	s := strings.TrimSpace(id)
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\:`+"\x00\r\n")
}

func lookupAgyEnv(env map[string]string, keys ...string) string {
	for _, key := range keys {
		if v, ok := env[key]; ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		for k, v := range env {
			if strings.EqualFold(k, key) && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func resolveAntigravityTranscriptPath(cfg adapters.SessionConfig, sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if !isSafeAgySessionID(sid) {
		return ""
	}
	var roots []string
	if distro := strings.TrimSpace(cfg.WSLDistro); distro != "" {
		roots = resolveAntigravityWSLAppDataRoots(cfg, distro)
	} else {
		roots = resolveAntigravityLocalAppDataRoots(cfg.AccountHome, cfg.AppDataDir, cfg.Env)
	}
	for _, root := range roots {
		brainRoot := filepath.Clean(filepath.Join(root, "brain"))
		cand := filepath.Clean(filepath.Join(brainRoot, sid, ".system_generated", "logs", "transcript.jsonl"))
		if !pathguard.IsStrictlyWithinRoot(brainRoot, cand) || ensureNoSymlinkPath(brainRoot, cand) != nil {
			continue
		}
		info, err := os.Lstat(cand)
		if err == nil && !pathguard.IsSymlinkOrReparsePoint(info) && info.Mode().IsRegular() {
			return cand
		}
	}
	return ""
}

func resolveAntigravityLocalAppDataRoots(geminiDir, appDataDir string, env map[string]string) []string {
	var roots []string
	add := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." {
			return
		}
		for _, prev := range roots {
			if strings.EqualFold(prev, clean) {
				return
			}
		}
		roots = append(roots, clean)
	}
	addGemini := func(base, rel string) {
		if isSafeAgyRelativePath(rel) {
			add(filepath.Join(base, filepath.FromSlash(rel)))
		}
		add(filepath.Join(base, "antigravity-cli"))
		add(filepath.Join(base, "antigravity"))
	}
	g := strings.TrimSpace(geminiDir)
	a := strings.TrimSpace(appDataDir)
	relA := ""
	if a != "" && filepath.IsAbs(a) {
		add(a)
	} else {
		relA = a
	}
	if g != "" {
		addGemini(g, relA)
		return roots
	}
	if envDir := lookupAgyEnv(env, "GEMINI_DIR"); envDir != "" {
		addGemini(envDir, relA)
	}
	if envDir := strings.TrimSpace(os.Getenv("GEMINI_DIR")); envDir != "" {
		addGemini(envDir, relA)
	}
	if envHome := lookupAgyEnv(env, "USERPROFILE", "HOME"); envHome != "" {
		addGemini(filepath.Join(envHome, ".gemini"), relA)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		addGemini(filepath.Join(home, ".gemini"), relA)
	}
	return roots
}

func isSafeAgyRelativePath(rel string) bool {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || filepath.IsAbs(trimmed) ||
		wspath.IsWSLUNC(trimmed) || strings.ContainsAny(trimmed, "\x00\r\n") {
		return false
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, `\`, "/"), "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

func resolveAntigravityWSLAppDataRoots(cfg adapters.SessionConfig, distro string) []string {
	wslRoot := filepath.Clean(acpWSLDistroRootFunc(distro))
	if wslRoot == "" || wslRoot == "." {
		return nil
	}
	if runtime.GOOS != "windows" && wspath.IsWSLUNC(wslRoot) {
		return nil
	}
	var roots []string
	addLocal := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." {
			return
		}
		for _, prev := range roots {
			if strings.EqualFold(prev, clean) {
				return
			}
		}
		roots = append(roots, clean)
	}
	addWSLPath := func(p string) {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			return
		}
		var local, checkRoot string
		switch {
		case wspath.IsWSLUNC(trimmed):
			local, checkRoot = resolveACPWSLUNCPath(trimmed, distro)
		case strings.HasPrefix(trimmed, "/"):
			local, checkRoot = mapACPWSLPosixPath(trimmed, distro)
		default:
			return
		}
		if local == "" {
			return
		}
		if checkRoot != "" && ensureNoSymlinkPath(checkRoot, local) != nil {
			return
		}
		addLocal(local)
	}
	toWSLPosix := func(raw string) (string, bool) {
		trimmed := strings.TrimSpace(raw)
		if wspath.IsWSLUNC(trimmed) {
			u, ok := wspath.ParseWSLUNC(trimmed)
			if !ok || !strings.EqualFold(u.Distro, distro) {
				return "", false
			}
			return u.LinuxPath, true
		}
		if strings.HasPrefix(trimmed, "/") {
			return path.Clean(trimmed), true
		}
		return "", false
	}
	addGemini := func(base, rel string) {
		posixBase, ok := toWSLPosix(base)
		if !ok || posixBase == "" || posixBase == "/" {
			return
		}
		posixBase = strings.TrimRight(posixBase, "/")
		if isSafeAgyRelativePath(rel) {
			addWSLPath(posixBase + "/" + strings.TrimLeft(filepath.ToSlash(rel), "/"))
		}
		addWSLPath(posixBase + "/antigravity-cli")
		addWSLPath(posixBase + "/antigravity")
	}

	a := strings.TrimSpace(cfg.AppDataDir)
	g := strings.TrimSpace(cfg.AccountHome)
	relA := ""
	if a != "" {
		if strings.HasPrefix(a, "/") || wspath.IsWSLUNC(a) {
			addWSLPath(a)
		} else if isSafeAgyRelativePath(a) {
			relA = a
		}
	}
	if g != "" {
		addGemini(g, relA)
		return roots
	}
	if envDir := lookupAgyEnv(cfg.Env, "GEMINI_DIR"); envDir != "" {
		addGemini(envDir, relA)
	}
	if envHome := lookupAgyEnv(cfg.Env, "HOME"); envHome != "" {
		if posixHome, ok := toWSLPosix(envHome); ok && posixHome != "" && posixHome != "/" {
			addGemini(strings.TrimRight(posixHome, "/")+"/.gemini", relA)
		}
	}
	if home := inferWSLHomeFromCWD(cfg.CWD, distro); home != "" {
		addGemini(home+"/.gemini", relA)
	}
	addHostHome := func(homeHostDir string) {
		info, err := os.Lstat(homeHostDir)
		if err != nil || !info.IsDir() || pathguard.IsSymlinkOrReparsePoint(info) {
			return
		}
		gemDir := filepath.Clean(filepath.Join(homeHostDir, ".gemini"))
		if !pathguard.IsStrictlyWithinRoot(homeHostDir, gemDir) {
			return
		}
		if isSafeAgyRelativePath(relA) {
			cand := filepath.Clean(filepath.Join(gemDir, filepath.FromSlash(relA)))
			if pathguard.IsStrictlyWithinRoot(gemDir, cand) && ensureNoSymlinkPath(wslRoot, cand) == nil {
				addLocal(cand)
			}
		}
		for _, sub := range []string{"antigravity-cli", "antigravity"} {
			cand := filepath.Clean(filepath.Join(gemDir, sub))
			if pathguard.IsStrictlyWithinRoot(gemDir, cand) && ensureNoSymlinkPath(wslRoot, cand) == nil {
				addLocal(cand)
			}
		}
	}
	homeBase := filepath.Clean(filepath.Join(wslRoot, "home"))
	if pathguard.IsStrictlyWithinRoot(wslRoot, homeBase) {
		if info, err := os.Lstat(homeBase); err == nil && info.IsDir() && !pathguard.IsSymlinkOrReparsePoint(info) {
			if entries, rerr := os.ReadDir(homeBase); rerr == nil {
				for _, ent := range entries {
					if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !isSafeAgySessionID(ent.Name()) {
						continue
					}
					userHome := filepath.Clean(filepath.Join(homeBase, ent.Name()))
					if pathguard.IsStrictlyWithinRoot(homeBase, userHome) {
						addHostHome(userHome)
					}
				}
			}
		}
	}
	rootHome := filepath.Clean(filepath.Join(wslRoot, "root"))
	if pathguard.IsStrictlyWithinRoot(wslRoot, rootHome) {
		addHostHome(rootHome)
	}
	return roots
}

func inferWSLHomeFromCWD(cwd, distro string) string {
	clean := strings.TrimSpace(cwd)
	if wspath.IsWSLUNC(clean) {
		u, ok := wspath.ParseWSLUNC(clean)
		if !ok || (distro != "" && !strings.EqualFold(u.Distro, distro)) {
			return ""
		}
		clean = u.LinuxPath
	}
	if strings.HasPrefix(clean, "/home/") {
		rest := strings.TrimPrefix(clean, "/home/")
		if idx := strings.IndexByte(rest, '/'); idx > 0 {
			return "/home/" + rest[:idx]
		}
		if rest != "" {
			return "/home/" + rest
		}
	}
	if clean == "/root" || strings.HasPrefix(clean, "/root/") {
		return "/root"
	}
	return ""
}

func buildAgyStepTokenUsage(
	sessID string,
	st agyStepUsage,
	instrTok, ctxWin int64,
	usedOverride *int64,
) *adapters.TokenUsage {
	totalTok := st.Step.Input + st.Step.CacheRead + st.Step.CacheWrite + st.Step.Output
	if usedOverride != nil && *usedOverride > 0 {
		totalTok = *usedOverride
	}
	usageKey := fmt.Sprintf("agy-step:%s:%d", sessID, st.StepIndex)
	if st.Status != "" && !strings.EqualFold(st.Status, "DONE") {
		usageKey = fmt.Sprintf("agy-step:%s:%d:%s", sessID, st.StepIndex, strings.ToLower(st.Status))
	}
	return &adapters.TokenUsage{
		InputTokens:             st.Step.Input,
		OutputTokens:            st.Step.Output,
		CacheReadTokens:         st.Step.CacheRead,
		CacheWriteTokens:        st.Step.CacheWrite,
		TotalTokens:             totalTok,
		ContextWindow:           ctxWin,
		InstructionsTokens:      instrTok,
		SessionInputTokens:      st.Session.Input,
		SessionCacheReadTokens:  st.Session.CacheRead,
		SessionCacheWriteTokens: st.Session.CacheWrite,
		SessionOutputTokens:     st.Session.Output,
		UsageKey:                usageKey,
	}
}
