// Package adapters defines the shared contract and version utilities for
// NeoWarp's 4 pure-Go structured CLI chat adapters (Codex, Pi, ACP/agy, Claude).
package adapters

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// PermissionMode defines the 5-level structured chat permission ladder.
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

// ContentPart represents one text or image block sent inside a user prompt.
type ContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Data     string `json:"data,omitempty"`
	FilePath string `json:"file_path,omitempty"`
}

// PromptRequest describes one user message, mid-turn steer, or queued follow-up.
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

// EventKind classifies normalized structured events emitted by a LiveSession.
type EventKind string

const (
	EventTurnStarted   EventKind = "turn_started"
	EventTurnCompleted EventKind = "turn_completed"
	EventTextDelta     EventKind = "text_delta"
	EventThinkingDelta EventKind = "thinking_delta"
	EventToolStart     EventKind = "tool_start"
	EventToolUpdate    EventKind = "tool_update"
	EventToolEnd       EventKind = "tool_end"
	EventUsage         EventKind = "usage"
	EventNotice        EventKind = "notice"
	EventError         EventKind = "error"
	EventSessionLost   EventKind = "session_lost"
)

// TokenUsage carries normalized context window and token usage metrics.
type TokenUsage struct {
	InputTokens      int64 `json:"input_tokens,omitempty"`
	OutputTokens     int64 `json:"output_tokens,omitempty"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
	TotalTokens      int64 `json:"total_tokens,omitempty"`
	ContextWindow    int64 `json:"context_window,omitempty"`
	Stale            bool  `json:"stale,omitempty"`
}

// SessionEvent is one normalized event emitted by an adapter session.
type SessionEvent struct {
	Kind       EventKind       `json:"kind"`
	SessionID  string          `json:"session_id,omitempty"`
	TurnID     string          `json:"turn_id,omitempty"`
	ItemID     string          `json:"item_id,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	Delta      string          `json:"delta,omitempty"`
	RawInput   json.RawMessage `json:"raw_input,omitempty"`
	RawOutput  json.RawMessage `json:"raw_output,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
	StopReason string          `json:"stop_reason,omitempty"`
	Usage      *TokenUsage     `json:"usage,omitempty"`
	Detail     string          `json:"detail,omitempty"`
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

// InboundDecision is NeoWarp's answer to an InboundRequest.
type InboundDecision struct {
	Allow           bool            `json:"allow"`
	AllowForSession bool            `json:"allow_for_session,omitempty"`
	OptionID        string          `json:"option_id,omitempty"`
	Cancel          bool            `json:"cancel,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	UpdatedInput    json.RawMessage `json:"updated_input,omitempty"`
	FormResponse    map[string]any  `json:"form_response,omitempty"`
}

// MCPServerSpec describes one MCP server injected into a CLI session.
type MCPServerSpec struct {
	Name    string            `json:"name"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// SessionConfig configures opening or resuming a structured CLI session.
type SessionConfig struct {
	Command          string
	PrefixArgs       []string
	ExtraArgs        []string
	CLIVersion       string
	CWD              string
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

// LiveSession represents an active structured conversation with one CLI process.
type LiveSession interface {
	SessionID() string
	Send(ctx context.Context, req PromptRequest) error
	Interrupt(ctx context.Context) error
	SetModel(ctx context.Context, model, effort string) error
	SetPermissionMode(ctx context.Context, mode PermissionMode) error
	Close(ctx context.Context) error
}

// Adapter is the common contract implemented by Codex, Pi, ACP, and Claude adapters.
type Adapter interface {
	Descriptor() rpcv1.AgentDescriptor
	Open(ctx context.Context, cfg SessionConfig) (LiveSession, error)
	ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error)
}

// ResolveCommand returns the first non-blank trimmed value from candidates.
func ResolveCommand(candidates ...string) string {
	for _, c := range candidates {
		if trimmed := strings.TrimSpace(c); trimmed != "" {
			return trimmed
		}
	}
	return ""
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
