// Package catalog implements NeoWarp's zero-static-table dynamic CLI model,
// effort, and fast-mode catalog with InputStamp invalidation, yielding
// per-account/global probe admission, 15m volatile clock expiry, and SQLite
// LRU persistence.
package catalog

import (
	"context"
	"errors"
	"time"
)

const (
	// DefaultPersistenceTTL bounds cached SQLite catalog rows (6 hours).
	DefaultPersistenceTTL = 6 * time.Hour
	// MaxPersistedEntries caps SQLite chat_model_catalog rows via LRU eviction.
	MaxPersistedEntries = 256
	// ExpiringListingTTL forces clock re-probing for volatile CLI catalogs (15 minutes).
	ExpiringListingTTL = 15 * time.Minute
	// MinFailureBackoff is the initial exponential backoff after a probe error.
	MinFailureBackoff = 30 * time.Second
	// MaxFailureBackoff caps exponential failure backoff.
	MaxFailureBackoff = 15 * time.Minute
	// AccountAdmissionSlots caps concurrent probes per account key.
	AccountAdmissionSlots = 2
	// GlobalStartupSlots caps concurrent cold CLI launches globally.
	GlobalStartupSlots = 2
	// DefaultStartupYieldAfter releases a stalled probe's global startup slot.
	DefaultStartupYieldAfter = 5 * time.Second
)

var (
	// ErrInvalidArgument indicates missing required catalog parameters.
	ErrInvalidArgument = errors.New("catalog: invalid argument")
	// ErrProbeUnavailable indicates a probe confirmed the CLI/account cannot serve chats.
	ErrProbeUnavailable = errors.New("catalog: agent unavailable")
)

// Status matches the chat_model_catalog.status CHECK constraint.
type Status string

const (
	StatusReady       Status = "ready"
	StatusUnavailable Status = "unavailable"
	StatusError       Status = "error"
)

// ModelInfo describes a dynamically discovered model and its effort/fast options.
type ModelInfo struct {
	ID            string            `json:"id"`
	DisplayName   string            `json:"display_name,omitempty"`
	Family        string            `json:"family,omitempty"`
	Efforts       []string          `json:"efforts,omitempty"`
	DefaultEffort string            `json:"default_effort,omitempty"`
	SupportsFast  bool              `json:"supports_fast,omitempty"`
	DefaultFast   bool              `json:"default_fast,omitempty"`
	ContextWindow int               `json:"context_window,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
}

// Scope identifies a cached catalog key and its invalidation stamp.
type Scope struct {
	ScopeKey   string
	AccountKey string
	AgentKind  string
	InputStamp string
}

// ProbeResult is returned by an adapter Probe implementation.
type ProbeResult struct {
	Models            []ModelInfo
	DefaultModel      string
	OfflineFallback   bool
	UnavailableReason string
}

// Probe discovers live model capabilities for a CLI adapter (implemented by S1.1 adapters).
type Probe interface {
	Probe(ctx context.Context, scope Scope) (ProbeResult, error)
}

// ProbeFunc adapts a plain function to the Probe interface.
type ProbeFunc func(ctx context.Context, scope Scope) (ProbeResult, error)

// Probe invokes f(ctx, scope).
func (f ProbeFunc) Probe(ctx context.Context, scope Scope) (ProbeResult, error) {
	return f(ctx, scope)
}

// Entry represents a cached or persisted chat_model_catalog record.
type Entry struct {
	ScopeKey          string      `json:"scope_key"`
	AgentKind         string      `json:"agent_kind"`
	InputStamp        string      `json:"input_stamp"`
	Models            []ModelInfo `json:"models,omitempty"`
	DefaultModel      string      `json:"default_model,omitempty"`
	Status            Status      `json:"status"`
	OfflineFallback   bool        `json:"offline_fallback,omitempty"`
	UnavailableReason string      `json:"unavailable_reason,omitempty"`
	ErrorDetail       string      `json:"error_detail,omitempty"`
	RetryAfter        time.Time   `json:"retry_after,omitempty"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

// ExpiresOnClock reports whether agentKind's model listing can change remotely
// without modifying local files and therefore requires 15-minute clock expiry.
func ExpiresOnClock(agentKind string) bool {
	switch agentKind {
	case "codex", "pi", "opencode", "opencode2":
		return true
	default:
		return false
	}
}

// KeepsRicherListing reports whether agentKind preserves a richer prior model
// list when a subsequent probe returns a transiently shorter set.
func KeepsRicherListing(agentKind string) bool {
	return agentKind == "antigravity"
}
