package adapters

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var ErrTransportClosed = errors.New("adapters: transport closed")

// MapTransportErr wraps jsonlrpc.ErrPeerClosed with ErrTransportClosed for uniform disconnect detection.
func MapTransportErr(err error) error {
	if errors.Is(err, jsonlrpc.ErrPeerClosed) {
		return fmt.Errorf("%w: %w", ErrTransportClosed, err)
	}
	return err
}

// ErrTitleSyncUnsupported indicates the live adapter/provider does not support remote title updates.
var ErrTitleSyncUnsupported = errors.New("adapters: session title sync unsupported")

// ErrSessionRestoreFailed indicates the provider rejected resuming a saved ID;
// callers may recover by opening a fresh native session with carried-over context.
var ErrSessionRestoreFailed = errors.New("adapters: saved provider session could not be restored")

type PermissionMode string

const (
	PermissionAsk         PermissionMode = "ask"
	PermissionAcceptEdits PermissionMode = "accept-edits"
	PermissionAuto        PermissionMode = "auto"
	PermissionFullAccess  PermissionMode = "full-access"
	PermissionOwn         PermissionMode = "own"
)

// ReadOnlyMode restricts bot background runs to read-only or strictly tool-free execution.
type ReadOnlyMode string

const (
	ReadOnlyNone       ReadOnlyMode = ""
	ReadOnlyLookAround ReadOnlyMode = "look-around"
	ReadOnlyToolFree   ReadOnlyMode = "tool-free"
)

type ContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Data     string `json:"data,omitempty"`
	FilePath string `json:"file_path,omitempty"`
}

type PromptRequest struct {
	Text     string        `json:"text,omitempty"`
	Parts    []ContentPart `json:"parts,omitempty"`
	Model    string        `json:"model,omitempty"`
	Effort   string        `json:"effort,omitempty"`
	Fast     *bool         `json:"fast,omitempty"`
	PlanMode *bool         `json:"plan_mode,omitempty"`
	Steer    bool          `json:"steer,omitempty"`
	FollowUp bool          `json:"follow_up,omitempty"`
}

type EventKind string

const (
	EventTurnStarted     EventKind = "turn_started"
	EventTurnCompleted   EventKind = "turn_completed"
	EventTextDelta       EventKind = "text_delta"
	EventThinkingDelta   EventKind = "thinking_delta"
	EventToolStart       EventKind = "tool_start"
	EventToolUpdate      EventKind = "tool_update"
	EventToolEnd         EventKind = "tool_end"
	EventUsage           EventKind = "usage"
	EventPlan            EventKind = "plan"
	EventCompactionStart EventKind = "compaction_start"
	EventCompaction      EventKind = "compaction"
	EventNotice          EventKind = "notice"
	EventCommands        EventKind = "commands"
	EventTitle           EventKind = "title"
	EventHistoryReplay   EventKind = "history_replay"
	EventError           EventKind = "error"
	EventSessionLost     EventKind = "session_lost"
)

type HistoryReplayBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	RawInput  json.RawMessage `json:"raw_input,omitempty"`
	Output    string          `json:"output,omitempty"`
	FilePath  string          `json:"file_path,omitempty"`
	DiffPatch string          `json:"diff_patch,omitempty"`
	Added     int             `json:"added,omitempty"`
	Removed   int             `json:"removed,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type HistoryReplayMessage struct {
	ID          string               `json:"id,omitempty"`
	Role        string               `json:"role"`
	Blocks      []HistoryReplayBlock `json:"blocks,omitempty"`
	TimestampMs int64                `json:"timestamp_ms,omitempty"`
}

type SlashCommand struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Source       string `json:"source,omitempty"`
	ArgumentHint string `json:"argument_hint,omitempty"`
}

type CommandScope struct {
	CWD        string `json:"cwd,omitempty"`
	WSLDistro  string `json:"wsl_distro,omitempty"`
	AccountKey string `json:"account_key,omitempty"`
}

type PlanStep struct {
	Content  string `json:"content"`
	Status   string `json:"status,omitempty"`
	Priority string `json:"priority,omitempty"`
}

type TokenUsage struct {
	InputTokens             int64   `json:"input_tokens,omitempty"`
	OutputTokens            int64   `json:"output_tokens,omitempty"`
	CacheReadTokens         int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens        int64   `json:"cache_write_tokens,omitempty"`
	TotalTokens             int64   `json:"total_tokens,omitempty"`
	ContextWindow           int64   `json:"context_window,omitempty"`
	InstructionsTokens      int64   `json:"instructions_tokens,omitempty"`
	ConversationTokens      int64   `json:"conversation_tokens,omitempty"`
	SessionInputTokens      int64   `json:"session_input_tokens,omitempty"`
	SessionCacheReadTokens  int64   `json:"session_cache_read_tokens,omitempty"`
	SessionCacheWriteTokens int64   `json:"session_cache_write_tokens,omitempty"`
	SessionOutputTokens     int64   `json:"session_output_tokens,omitempty"`
	CacheHitPct             float64 `json:"cache_hit_pct,omitempty"`
	HasCacheHitPct          bool    `json:"has_cache_hit_pct,omitempty"`
	OutputTokensPerSec      float64 `json:"output_tokens_per_sec,omitempty"`
	OutputSpeedKind         string  `json:"output_speed_kind,omitempty"`
	UsageKey                string  `json:"usage_key,omitempty"`
	ResetContext            bool    `json:"reset_context,omitempty"`
	ContextReset            bool    `json:"context_reset,omitempty"`
	Stale                   bool    `json:"stale,omitempty"`
	PreserveContext         bool    `json:"-"`
	AuthoritativeContext    bool    `json:"-"`
	TurnCumulative          bool    `json:"-"`
}

type SessionEvent struct {
	Kind              EventKind              `json:"kind"`
	SessionID         string                 `json:"session_id,omitempty"`
	TurnID            string                 `json:"turn_id,omitempty"`
	ItemID            string                 `json:"item_id,omitempty"`
	ProducerAgentID   string                 `json:"producer_agent_id,omitempty"`
	ProducerParentRef string                 `json:"producer_parent_ref,omitempty"`
	ToolName          string                 `json:"tool_name,omitempty"`
	Delta             string                 `json:"delta,omitempty"`
	ReplaceOutput     bool                   `json:"replace_output,omitempty"`
	RawInput          json.RawMessage        `json:"raw_input,omitempty"`
	RawOutput         json.RawMessage        `json:"raw_output,omitempty"`
	IsError           bool                   `json:"is_error,omitempty"`
	StopReason        string                 `json:"stop_reason,omitempty"`
	Usage             *TokenUsage            `json:"usage,omitempty"`
	Plan              []PlanStep             `json:"plan,omitempty"`
	Commands          []SlashCommand         `json:"commands,omitempty"`
	FilePath          string                 `json:"file_path,omitempty"`
	DiffPatch         string                 `json:"diff_patch,omitempty"`
	Added             int                    `json:"added,omitempty"`
	Removed           int                    `json:"removed,omitempty"`
	ExitCode          *int                   `json:"exit_code,omitempty"`
	Detail            string                 `json:"detail,omitempty"`
	NoticeLevel       string                 `json:"notice_level,omitempty"`
	Transient         bool                   `json:"transient,omitempty"`
	ReplayMessages    []HistoryReplayMessage `json:"replay_messages,omitempty"`
}

// InboundRequest represents an interactive approval, question, or elicitation
// sent from the CLI back to NeoWarp.
type InboundRequest struct {
	RequestID               string          `json:"request_id"`
	Kind                    string          `json:"kind"`
	Method                  string          `json:"method,omitempty"`
	ToolName                string          `json:"tool_name,omitempty"`
	ToolUseID               string          `json:"tool_use_id,omitempty"`
	RequiresUserInteraction bool            `json:"requires_user_interaction,omitempty"`
	SecurityWarning         string          `json:"security_warning,omitempty"`
	Payload                 json.RawMessage `json:"payload,omitempty"`
}

type InboundDecision struct {
	Allow           bool            `json:"allow"`
	AllowForSession bool            `json:"allow_for_session,omitempty"`
	OptionID        string          `json:"option_id,omitempty"`
	Cancel          bool            `json:"cancel,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	UpdatedInput    json.RawMessage `json:"updated_input,omitempty"`
	FormResponse    map[string]any  `json:"form_response,omitempty"`
}

type MCPServerSpec struct {
	Name    string            `json:"name"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

type SessionConfig struct {
	Command          string
	PrefixArgs       []string
	ExtraArgs        []string
	CLIVersion       string
	CWD              string
	EnsureCWD        bool
	WSLDistro        string
	AdditionalDirs   []string
	Env              map[string]string
	EnvToDelete      []string
	PermissionMode   PermissionMode
	ReadOnlyMode     ReadOnlyMode
	Model            string
	Effort           string
	Fast             bool
	PlanMode         bool
	Instructions     string
	SkillDirs        []string
	SessionID        string
	ForkFromID       string
	ResumeAtID       string
	AccountHome      string
	AppDataDir       string
	MCPServers       []MCPServerSpec
	OnEvent          func(SessionEvent)
	OnInboundRequest func(context.Context, InboundRequest) (InboundDecision, error)
}

// MCPServersFingerprint computes a deterministic digest of servers' names, endpoints/commands,
// args, env, and non-Authorization headers so idle sessions detect MCP config changes.
func MCPServersFingerprint(servers []MCPServerSpec) string {
	if len(servers) == 0 {
		return ""
	}
	type normSpec struct {
		Name    string      `json:"name"`
		URL     string      `json:"url,omitempty"`
		Command string      `json:"command,omitempty"`
		Args    []string    `json:"args,omitempty"`
		Headers [][2]string `json:"headers,omitempty"`
		Env     [][2]string `json:"env,omitempty"`
	}
	items := make([]normSpec, 0, len(servers))
	for _, srv := range servers {
		name := strings.TrimSpace(srv.Name)
		if name == "" {
			continue
		}
		ns := normSpec{
			Name:    name,
			URL:     strings.TrimSpace(srv.URL),
			Command: strings.TrimSpace(srv.Command),
			Args:    append([]string(nil), srv.Args...),
		}
		for k, v := range srv.Headers {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "" || lk == "authorization" {
				continue
			}
			ns.Headers = append(ns.Headers, [2]string{lk, v})
		}
		sortStringPairs(ns.Headers)
		for k, v := range srv.Env {
			ns.Env = append(ns.Env, [2]string{k, v})
		}
		sortStringPairs(ns.Env)
		items = append(items, ns)
	}
	if len(items) == 0 {
		return ""
	}
	slices.SortFunc(items, func(a, b normSpec) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.URL, b.URL), cmp.Compare(a.Command, b.Command))
	})
	raw, _ := json.Marshal(items)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func sortStringPairs(pairs [][2]string) {
	slices.SortFunc(pairs, func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
}

type LiveSession interface {
	SessionID() string
	Send(ctx context.Context, req PromptRequest) error
	Interrupt(ctx context.Context) error
	SetModel(ctx context.Context, model, effort string) error
	SetPermissionMode(ctx context.Context, mode PermissionMode) error
	Close(ctx context.Context) error
}

const (
	AntigravityAutoCompactContextWindow int64 = 512_000
)

func EffectiveProviderContextWindow(providerKind string, rawWindow int64) int64 {
	if rawWindow <= 0 {
		return 0
	}
	switch strings.ToLower(strings.TrimSpace(providerKind)) {
	case "antigravity", "agy":
		if rawWindow > AntigravityAutoCompactContextWindow {
			return AntigravityAutoCompactContextWindow
		}
	}
	return rawWindow
}

type CommandLister interface {
	ListCommands(ctx context.Context) ([]SlashCommand, error)
}

type ModelLister interface {
	ListModels(ctx context.Context) ([]catalog.ModelInfo, error)
}

type CommandProber interface {
	ProbeCommands(ctx context.Context, scope CommandScope) ([]SlashCommand, error)
}

type Compactor interface {
	Compact(ctx context.Context, instructions string) error
}

type TitleSetter interface {
	SetTitle(ctx context.Context, title string) error
}

type Adapter interface {
	Descriptor() rpcv1.AgentDescriptor
	Open(ctx context.Context, cfg SessionConfig) (LiveSession, error)
	ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error)
}

func ResolveCommand(candidates ...string) string {
	for _, c := range candidates {
		if trimmed := strings.TrimSpace(c); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func IsCompactCommand(text string) bool {
	clean := strings.ToLower(strings.TrimSpace(text))
	if clean == "/compact" {
		return true
	}
	return strings.HasPrefix(clean, "/compact ") ||
		strings.HasPrefix(clean, "/compact\t") ||
		strings.HasPrefix(clean, "/compact\n")
}

func IsSlashCommand(text string) bool {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return false
	}
	tok := fields[0]
	return len(tok) > 1 && tok[0] == '/' && !strings.ContainsRune(tok[1:], '/')
}

func FormatCompactTokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func FormatCompactionDetail(before, after int64) string {
	if before > 0 && after > 0 {
		return fmt.Sprintf("Context compacted (%s → %s tokens)",
			FormatCompactTokenCount(before), FormatCompactTokenCount(after))
	}
	if before > 0 {
		return fmt.Sprintf("Context compacted (%s tokens)", FormatCompactTokenCount(before))
	}
	return "Context compacted"
}

func NormalizeUsageCounts(
	in, out, cacheRead, cacheWrite, thought, total int64,
	disjointDefault bool,
) (normIn, normOut, normTotal int64) {
	in = max(in, 0)
	out = max(out, 0)
	cacheRead = max(cacheRead, 0)
	cacheWrite = max(cacheWrite, 0)
	thought = max(thought, 0)
	total = max(total, 0)

	normOut = out
	if thought > 0 {
		if total > 0 {
			if in+out+thought == total || in+cacheRead+cacheWrite+out+thought == total {
				normOut = out + thought
			}
		} else {
			normOut = out + thought
		}
	}

	normIn = in
	cacheSum := cacheRead + cacheWrite
	if cacheSum > 0 && in >= cacheSum {
		if total > 0 {
			inclDiff := absInt64((in + normOut) - total)
			disjDiff := absInt64((in + cacheSum + normOut) - total)
			if inclDiff < disjDiff {
				normIn = in - cacheSum
			}
		} else if !disjointDefault {
			normIn = in - cacheSum
		}
	}

	normTotal = total
	if normTotal == 0 {
		normTotal = normIn + cacheRead + cacheWrite + normOut
	}
	return normIn, normOut, normTotal
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

const imageTokenEstimate = 1000

func EstimatePromptTokens(text string, mediaCount int) int64 {
	var total int64
	if n := len(text); n > 0 {
		total += int64((n + 3) / 4)
	}
	if mediaCount > 0 {
		total += int64(mediaCount) * imageTokenEstimate
	}
	return total
}

// LossGuard coordinates intentional session shutdown against one-shot
// EventSessionLost emission on unexpected stream closure.
type LossGuard struct {
	closing  atomic.Bool
	lostOnce sync.Once
}

// MarkClosing suppresses EventSessionLost emission for subsequent peer closes.
func (g *LossGuard) MarkClosing() {
	g.closing.Store(true)
}

// EmitLost emits EventSessionLost at most once when onEvent is non-nil.
func (g *LossGuard) EmitLost(onEvent func(SessionEvent), sessionID, detail string) {
	if onEvent == nil {
		return
	}
	g.lostOnce.Do(func() {
		onEvent(SessionEvent{
			Kind:      EventSessionLost,
			SessionID: sessionID,
			Detail:    detail,
		})
	})
}

// OnPeerClose emits EventSessionLost once unless MarkClosing was called first.
func (g *LossGuard) OnPeerClose(onEvent func(SessionEvent), sessionID, fallbackDetail string, err error) {
	if g.closing.Load() || onEvent == nil {
		return
	}
	detail := fallbackDetail
	if err != nil {
		detail = err.Error()
	}
	g.EmitLost(onEvent, sessionID, detail)
}

// TitleTracker deduplicates session title updates and emits EventTitle on change.
type TitleTracker struct {
	mu   sync.Mutex
	last string
}

// HasTitle reports whether a non-empty title has already been recorded.
func (t *TitleTracker) HasTitle() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last != ""
}

// Set records the latest known session title without emitting an event.
func (t *TitleTracker) Set(raw string) {
	title := strings.TrimSpace(raw)
	t.mu.Lock()
	t.last = title
	t.mu.Unlock()
}

// EmitIfChanged records raw and invokes onEvent with EventTitle when the trimmed title changed.
func (t *TitleTracker) EmitIfChanged(onEvent func(SessionEvent), sessionID, raw string) bool {
	title := strings.TrimSpace(raw)
	if title == "" {
		return false
	}
	t.mu.Lock()
	if t.last == title {
		t.mu.Unlock()
		return false
	}
	t.last = title
	t.mu.Unlock()
	if onEvent != nil {
		onEvent(SessionEvent{
			Kind:      EventTitle,
			SessionID: sessionID,
			Detail:    title,
		})
	}
	return true
}

// AppendJSONLLine marshals record as compact JSON and appends a newline-terminated line to path.
func AppendJSONLLine(path string, record any) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	needsNewline := false
	if f, rerr := os.Open(path); rerr == nil {
		if st, serr := f.Stat(); serr == nil && st.Size() > 0 {
			var tail [1]byte
			if _, perr := f.ReadAt(tail[:], st.Size()-1); perr == nil && tail[0] != '\n' {
				needsNewline = true
			}
		}
		_ = f.Close()
	}
	payload := make([]byte, 0, len(raw)+2)
	if needsNewline {
		payload = append(payload, '\n')
	}
	payload = append(payload, raw...)
	payload = append(payload, '\n')

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(payload)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// CompareVersions compares dot-separated semver strings (ignoring leading "v"
// and pre-release/build suffixes), returning -1, 0, or 1.
func CompareVersions(a, b string) int {
	pa := parseSemverParts(a)
	pb := parseSemverParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

// ExtractVersion extracts the first X.Y.Z semver substring from version output.
func ExtractVersion(output string) string {
	for _, tok := range strings.Fields(output) {
		clean := strings.TrimPrefix(strings.TrimSpace(tok), "v")
		clean = strings.TrimRight(clean, ",;)")
		if i := strings.IndexAny(clean, "-+"); i >= 0 {
			clean = clean[:i]
		}
		parts := strings.Split(clean, ".")
		if len(parts) < 3 {
			continue
		}
		ok := true
		for j := 0; j < 3; j++ {
			if _, err := strconv.Atoi(parts[j]); err != nil {
				ok = false
				break
			}
		}
		if ok {
			return strings.Join(parts[:3], ".")
		}
	}
	return ""
}

func parseSemverParts(raw string) [3]int {
	v := ExtractVersion(raw)
	if v == "" {
		return [3]int{}
	}
	parts := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		out[i], _ = strconv.Atoi(parts[i])
	}
	return out
}

const (
	cliVersionCacheMaxEntries = 64
	cliWSLVersionCacheTTL     = 2 * time.Minute
)

type cliVersionKey struct {
	resolvedPath string
	mtimeNano    int64
	size         int64
}

type cliWSLVersionEntry struct {
	version   string
	expiresAt time.Time
}

var (
	cliVersionMu     sync.RWMutex
	cliVersionCache  = make(map[cliVersionKey]string)
	cliWSLVersionMap = make(map[string]cliWSLVersionEntry)
)

func resolveCLIVersionKey(cmdName string) (cliVersionKey, bool) {
	trimmed := strings.TrimSpace(cmdName)
	if trimmed == "" {
		return cliVersionKey{}, false
	}
	resolved, err := exec.LookPath(trimmed)
	if err != nil {
		resolved = trimmed
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		resolved = abs
	}
	if realPath, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = realPath
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return cliVersionKey{}, false
	}
	return cliVersionKey{
		resolvedPath: filepath.Clean(resolved),
		mtimeNano:    info.ModTime().UnixNano(),
		size:         info.Size(),
	}, true
}

// CachedCLIVersion caches CLI --version probes by resolved binary path, mtime, and size.
func CachedCLIVersion(cmdName, wslDistro string, probeFn func() string) string {
	if probeFn == nil {
		return ""
	}
	distro := strings.TrimSpace(wslDistro)
	if distro != "" {
		wslKey := distro + "\x00" + strings.TrimSpace(cmdName)
		now := time.Now()
		cliVersionMu.RLock()
		ent, ok := cliWSLVersionMap[wslKey]
		cliVersionMu.RUnlock()
		if ok && now.Before(ent.expiresAt) {
			return ent.version
		}
		ver := strings.TrimSpace(probeFn())
		if ver != "" {
			cliVersionMu.Lock()
			if len(cliWSLVersionMap) >= cliVersionCacheMaxEntries {
				clear(cliWSLVersionMap)
			}
			cliWSLVersionMap[wslKey] = cliWSLVersionEntry{
				version:   ver,
				expiresAt: time.Now().Add(cliWSLVersionCacheTTL),
			}
			cliVersionMu.Unlock()
		}
		return ver
	}
	key, ok := resolveCLIVersionKey(cmdName)
	if !ok {
		return strings.TrimSpace(probeFn())
	}
	cliVersionMu.RLock()
	cached, hit := cliVersionCache[key]
	cliVersionMu.RUnlock()
	if hit {
		return cached
	}
	ver := strings.TrimSpace(probeFn())
	if ver != "" {
		cliVersionMu.Lock()
		if len(cliVersionCache) >= cliVersionCacheMaxEntries {
			clear(cliVersionCache)
		}
		cliVersionCache[key] = ver
		cliVersionMu.Unlock()
	}
	return ver
}

// ProbeCLIVersion runs `<cmdName> --version` with a 5s timeout and caches the parsed version.
func ProbeCLIVersion(ctx context.Context, cmdName, wslDistro string) string {
	return CachedCLIVersion(cmdName, wslDistro, func() string {
		vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out bytes.Buffer
		jp, err := procspawn.Start(vCtx, procspawn.LaunchSpec{
			Program:   cmdName,
			Args:      []string{"--version"},
			WSLDistro: wslDistro,
			Stdout:    &out,
		})
		if err != nil {
			return ""
		}
		_ = jp.Wait()
		_ = jp.Close()
		return ExtractVersion(out.String())
	})
}
