package acp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	agyUsagePollInterval = 200 * time.Millisecond
	agyUsageMaxLineBytes = 8 << 20
	agyFullLineMaxBytes  = 4 << 20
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
	Step      agyUsageTotals
	Session   agyUsageTotals
}

type agyTranscriptRecord struct {
	StepIndex        int               `json:"step_index"`
	Type             string            `json:"type"`
	Content          string            `json:"content"`
	Media            []json.RawMessage `json:"media"`
	TruncatedFields  []string          `json:"truncated_fields"`
	InputTokens      int64             `json:"input_tokens"`
	CacheReadTokens  int64             `json:"cache_read_tokens"`
	CacheWriteTokens int64             `json:"cache_write_tokens"`
	OutputTokens     int64             `json:"output_tokens"`
}

type agyTranscriptUsageTracker struct {
	mu                 sync.Mutex
	cfg                adapters.SessionConfig
	sessionID          string
	path               string
	tailer             adapters.JSONLTailer
	seenSteps          map[int]bool
	hasStep0           bool
	step0PromptTokens  int64
	sawFirstPlanner    bool
	instructionsTokens int64
	sessionTotals      agyUsageTotals
	turnTotals         agyUsageTotals
	lastStep           *agyStepUsage
	seedPending        bool
}

func newAgyTranscriptUsageTracker(cfg adapters.SessionConfig, sessionID string) *agyTranscriptUsageTracker {
	return &agyTranscriptUsageTracker{
		cfg:       cfg,
		sessionID: strings.TrimSpace(sessionID),
		tailer:    adapters.JSONLTailer{MaxLineBytes: agyUsageMaxLineBytes},
		seenSteps: make(map[int]bool),
	}
}

func (t *agyTranscriptUsageTracker) seedExisting() int64 {
	if t == nil {
		return 0
	}
	_, instr := t.drain(true)
	t.mu.Lock()
	if t.lastStep != nil || t.instructionsTokens > 0 {
		t.seedPending = true
	}
	t.mu.Unlock()
	return instr
}

func (t *agyTranscriptUsageTracker) takeSeedSnapshot() (*agyStepUsage, int64) {
	if t == nil {
		return nil, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.seedPending {
		return nil, t.instructionsTokens
	}
	t.seedPending = false
	if t.lastStep == nil {
		return nil, t.instructionsTokens
	}
	cp := *t.lastStep
	return &cp, t.instructionsTokens
}

func (t *agyTranscriptUsageTracker) beginTurn() {
	if t == nil {
		return
	}
	_, _ = t.drain(true)
	t.mu.Lock()
	t.turnTotals = agyUsageTotals{}
	t.mu.Unlock()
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

func (t *agyTranscriptUsageTracker) drain(silent bool) ([]agyStepUsage, int64) {
	if t == nil {
		return nil, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessionID == "" {
		return nil, t.instructionsTokens
	}
	if t.path == "" {
		t.path = resolveAntigravityTranscriptPath(t.cfg, t.sessionID)
		if t.path == "" {
			return nil, t.instructionsTokens
		}
	}
	var newSteps []agyStepUsage
	_, err := t.tailer.ReadNewLines(t.path, func(_ int, trimmed []byte) {
		var rec agyTranscriptRecord
		if json.Unmarshal(trimmed, &rec) != nil {
			return
		}
		switch rec.Type {
		case "USER_INPUT":
			if t.hasStep0 || t.sawFirstPlanner {
				return
			}
			content := rec.Content
			if slices.Contains(rec.TruncatedFields, "content") {
				if full, ok := readFirstTranscriptFullContent(t.path); ok {
					content = full
				}
			}
			t.step0PromptTokens = adapters.EstimatePromptTokens(content, len(rec.Media))
			t.hasStep0 = true
		case "PLANNER_RESPONSE":
			stepTot := agyUsageTotals{
				Input:      max(rec.InputTokens, 0),
				CacheRead:  max(rec.CacheReadTokens, 0),
				CacheWrite: max(rec.CacheWriteTokens, 0),
				Output:     max(rec.OutputTokens, 0),
			}
			if (stepTot == agyUsageTotals{}) || t.seenSteps[rec.StepIndex] {
				return
			}
			t.seenSteps[rec.StepIndex] = true
			t.sessionTotals.add(stepTot)
			if !t.sawFirstPlanner {
				t.sawFirstPlanner = true
				firstPrompt := stepTot.Input + stepTot.CacheRead + stepTot.CacheWrite
				if t.hasStep0 && firstPrompt > t.step0PromptTokens {
					t.instructionsTokens = firstPrompt - t.step0PromptTokens
				}
			}
			st := agyStepUsage{
				StepIndex: rec.StepIndex,
				Step:      stepTot,
				Session:   t.sessionTotals,
			}
			cp := st
			t.lastStep = &cp
			if !silent {
				t.turnTotals.add(stepTot)
				newSteps = append(newSteps, st)
			}
		}
	})
	if err != nil {
		return nil, t.instructionsTokens
	}
	return newSteps, t.instructionsTokens
}

func readFirstTranscriptFullContent(transcriptPath string) (string, bool) {
	fullPath := filepath.Join(filepath.Dir(transcriptPath), "transcript_full.jsonl")
	info, err := os.Lstat(fullPath)
	if err != nil || pathguard.IsSymlinkOrReparsePoint(info) || !info.Mode().IsRegular() {
		return "", false
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return "", false
	}
	defer f.Close()
	line, err := bufio.NewReader(io.LimitReader(f, agyFullLineMaxBytes)).ReadBytes('\n')
	if err != nil && err != io.EOF {
		return "", false
	}
	var rec struct {
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "USER_INPUT" || rec.Content == "" {
		return "", false
	}
	return rec.Content, true
}

func isSafeAgySessionID(id string) bool {
	s := strings.TrimSpace(id)
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\:`+"\x00\r\n")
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
		roots = resolveAntigravityLocalAppDataRoots(cfg.AccountHome, cfg.AppDataDir)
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

func resolveAntigravityLocalAppDataRoots(geminiDir, appDataDir string) []string {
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
		if rel != "" {
			add(filepath.Join(base, rel))
		}
		add(filepath.Join(base, "antigravity-cli"))
		add(filepath.Join(base, "antigravity"))
	}
	g := strings.TrimSpace(geminiDir)
	a := strings.TrimSpace(appDataDir)
	if a != "" && filepath.IsAbs(a) {
		add(a)
		return roots
	}
	if g != "" {
		addGemini(g, a)
		return roots
	}
	if envDir := strings.TrimSpace(os.Getenv("GEMINI_DIR")); envDir != "" {
		addGemini(envDir, a)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		addGemini(filepath.Join(home, ".gemini"), a)
	}
	return roots
}

func resolveAntigravityWSLAppDataRoots(cfg adapters.SessionConfig, distro string) []string {
	if runtime.GOOS != "windows" {
		return nil
	}
	if wslRoot := filepath.Clean(acpWSLDistroRootFunc(distro)); wslRoot == "" || wslRoot == "." {
		return nil
	}
	var roots []string
	addPosix := func(p string) {
		if local, checkRoot := mapACPWSLPosixPath(p, distro); local != "" {
			if checkRoot == "" || ensureNoSymlinkPath(checkRoot, local) == nil {
				roots = append(roots, local)
			}
		}
	}
	addGemini := func(base, rel string) {
		base = strings.TrimRight(base, "/")
		if rel != "" && !strings.Contains(rel, "..") {
			addPosix(base + "/" + strings.TrimLeft(rel, "/"))
		}
		addPosix(base + "/antigravity-cli")
		addPosix(base + "/antigravity")
	}
	a := strings.TrimSpace(cfg.AppDataDir)
	g := strings.TrimSpace(cfg.AccountHome)
	switch {
	case strings.HasPrefix(a, "/"):
		addPosix(a)
	case strings.HasPrefix(g, "/"):
		addGemini(g, a)
	default:
		if home := inferWSLHomeFromCWD(cfg.CWD); home != "" {
			addGemini(home+"/.gemini", a)
		}
	}
	return roots
}

func inferWSLHomeFromCWD(cwd string) string {
	clean := strings.TrimSpace(cwd)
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
		UsageKey:                fmt.Sprintf("agy-step:%s:%d", sessID, st.StepIndex),
	}
}
