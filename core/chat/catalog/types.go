// Package catalog implements NeoWarp's dynamic CLI model/effort/fast-mode catalog
// with InputStamp invalidation, yielding admission, 15m clock expiry, and SQLite LRU.
package catalog

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	DefaultPersistenceTTL = 6 * time.Hour
	MaxPersistedEntries   = 256
	// ExpiringListingTTL forces clock re-probing for volatile CLI catalogs (15 minutes).
	ExpiringListingTTL = 15 * time.Minute
	// AntigravityExpiringListingTTL uses a calmer 1-hour clock refresh for agy models.
	AntigravityExpiringListingTTL = time.Hour
	MinFailureBackoff             = 30 * time.Second
	MaxFailureBackoff             = 15 * time.Minute
	AccountAdmissionSlots         = 2
	GlobalStartupSlots            = 2
	// DefaultStartupYieldAfter releases a stalled probe's global startup slot.
	DefaultStartupYieldAfter = 5 * time.Second
)

var (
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

type ModelInfo struct {
	ID            string            `json:"id"`
	DisplayName   string            `json:"display_name,omitempty"`
	Family        string            `json:"family,omitempty"`
	Efforts       []string          `json:"efforts,omitempty"`
	DefaultEffort string            `json:"default_effort,omitempty"`
	SupportsFast  bool              `json:"supports_fast,omitempty"`
	DefaultFast   bool              `json:"default_fast,omitempty"`
	Preferred     bool              `json:"preferred,omitempty"`
	ContextWindow int               `json:"context_window,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
}

type Scope struct {
	ScopeKey     string
	AccountKey   string
	AgentKind    string
	WSLDistro    string
	InputStamp   string
	ForceRefresh bool
}

// CanonicalScopeKey namespaces scopeKey under wsl:<distro>:: when wslDistro is
// non-empty so Local and per-distro WSL model caches never collide.
func CanonicalScopeKey(scopeKey, wslDistro string) string {
	key := strings.TrimSpace(scopeKey)
	distro := strings.TrimSpace(wslDistro)
	if key == "" || distro == "" {
		return key
	}
	prefix := "wsl:" + distro + "::"
	if strings.HasPrefix(key, prefix) {
		return key
	}
	return prefix + key
}

type ProbeResult struct {
	Models            []ModelInfo
	DefaultModel      string
	OfflineFallback   bool
	UnavailableReason string
}

type Probe interface {
	Probe(ctx context.Context, scope Scope) (ProbeResult, error)
}

type ProbeFunc func(ctx context.Context, scope Scope) (ProbeResult, error)

func (f ProbeFunc) Probe(ctx context.Context, scope Scope) (ProbeResult, error) {
	return f(ctx, scope)
}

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

func canonicalCatalogAgent(agentKind string) string {
	kind := strings.ToLower(strings.TrimSpace(agentKind))
	if kind == "agy" {
		return "antigravity"
	}
	return kind
}

// ExpiringListingTTLFor returns the clock-based refresh TTL for agentKind, or 0
// when the catalog only invalidates on InputStamp / persistence TTL.
func ExpiringListingTTLFor(agentKind string) time.Duration {
	switch canonicalCatalogAgent(agentKind) {
	case "antigravity":
		return AntigravityExpiringListingTTL
	case "codex", "pi", "opencode", "opencode2", "agui":
		return ExpiringListingTTL
	default:
		return 0
	}
}

// ExpiresOnClock reports whether agentKind's model listing can change remotely
// without modifying local files and therefore requires periodic clock expiry.
func ExpiresOnClock(agentKind string) bool {
	return ExpiringListingTTLFor(agentKind) > 0
}

// KeepsRicherListing reports whether agentKind preserves a richer prior model
// list when a subsequent probe returns a transiently shorter set.
func KeepsRicherListing(agentKind string) bool {
	return canonicalCatalogAgent(agentKind) == "antigravity"
}

func SplitEffortSuffix(id string) (family string, sep byte, level string, ok bool) {
	for _, candidateSep := range []byte{':', '-'} {
		idx := strings.LastIndexByte(id, candidateSep)
		if idx <= 0 || idx >= len(id)-1 {
			continue
		}
		lvl := strings.ToLower(id[idx+1:])
		switch lvl {
		case "none", "off", "minimal", "low", "medium", "high", "xhigh", "max":
			return id[:idx], candidateSep, lvl, true
		}
	}
	return "", 0, "", false
}
