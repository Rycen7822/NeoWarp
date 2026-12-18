// Package journal implements NeoWarp's single-writer SQLite canonical chat
// journal, single-transaction history pagination, streaming delta coalescer,
// and wire textAppend/toolOutputAppend compressor.
package journal

import (
	"errors"
	"time"
	"unicode/utf8"
)

const (
	// TimestampLayout formats UTC timestamps with fixed-width nanoseconds so
	// SQLite TEXT ordering matches chronological order.
	TimestampLayout = "2006-01-02T15:04:05.000000000Z"

	// DefaultInitialLimit bounds the initial hydration page item count.
	DefaultInitialLimit = 75
	// DefaultPageLimit is the default backward history page item count.
	DefaultPageLimit = 40
	// MaxPageLimit caps any single history page request.
	MaxPageLimit = 200
	// DefaultPageBudgetBytes bounds serialized item bytes per history page.
	DefaultPageBudgetBytes = 1 << 20
)

var (
	// ErrNotFound indicates a missing session, state, item, or cache record.
	ErrNotFound = errors.New("journal: record not found")
	// ErrInvalidArgument indicates a caller violated a required invariant.
	ErrInvalidArgument = errors.New("journal: invalid argument")
	// ErrReceiptConflict indicates an existing command receipt has a different fingerprint.
	ErrReceiptConflict = errors.New("journal: command receipt fingerprint mismatch")
	// ErrTextAppendMismatch indicates a wire textAppend frame cannot attach to the reader's base.
	ErrTextAppendMismatch = errors.New("journal: text append base mismatch; resync required")
)

// ItemKind identifies the canonical type of a chat_items row.
type ItemKind string

const (
	ItemKindMessage  ItemKind = "message"
	ItemKindToolCall ItemKind = "tool-call"
	ItemKindDiff     ItemKind = "diff"
	ItemKindApproval ItemKind = "approval"
	ItemKindQuestion ItemKind = "question"
	ItemKindTurn     ItemKind = "turn"
	ItemKindStatus   ItemKind = "status"
	ItemKindBotCard  ItemKind = "bot-card"
)

// Session represents a row in chat_sessions.
type Session struct {
	ID                  string     `json:"id"`
	WorkspaceDir        string     `json:"workspace_dir"`
	ProviderKind        string     `json:"provider_kind"`
	ProviderSessionID   string     `json:"provider_session_id,omitempty"`
	AdoptedNativeID     string     `json:"adopted_native_id,omitempty"`
	AccountHome         string     `json:"account_home,omitempty"`
	RuntimeFence        int64      `json:"runtime_fence"`
	ClaimStatus         string     `json:"claim_status"`
	OwnerPID            int        `json:"owner_pid,omitempty"`
	OwnerStartedAt      int64      `json:"owner_started_at,omitempty"`
	LeaseExpiresAt      string     `json:"lease_expires_at,omitempty"`
	ForkedFromSessionID string     `json:"forked_from_session_id,omitempty"`
	ForkedThroughItemID string     `json:"forked_through_item_id,omitempty"`
	ProviderHandoffJSON string     `json:"provider_handoff_json,omitempty"`
	Title               string     `json:"title,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	ClosedAt            *time.Time `json:"closed_at,omitempty"`
}

// State represents a row in chat_state.
type State struct {
	SessionID        string `json:"session_id"`
	Epoch            string `json:"epoch"`
	LastSequence     int64  `json:"last_sequence"`
	RetainedSequence int64  `json:"retained_sequence"`
	HighestFence     int64  `json:"highest_fence"`
	ContextBoundary  int64  `json:"context_boundary"`
	QueueRevision    int64  `json:"queue_revision"`
	QueuePauseJSON   string `json:"queue_pause_json,omitempty"`
	ActiveTurnItemID string `json:"active_turn_item_id,omitempty"`
	InteractionMode  string `json:"interaction_mode,omitempty"`
	PermissionMode   string `json:"permission_mode,omitempty"`
	ThreadGoalJSON   string `json:"thread_goal_json,omitempty"`
	ContextUsageJSON string `json:"context_usage_json,omitempty"`
	LastActivityAt   string `json:"last_activity_at,omitempty"`
}

// Item represents a canonical row in chat_items.
type Item struct {
	SessionID         string    `json:"session_id"`
	Epoch             string    `json:"epoch"`
	ItemID            string    `json:"item_id"`
	Ordinal           int64     `json:"ordinal"`
	Revision          int64     `json:"revision"`
	Sequence          int64     `json:"sequence"`
	TurnItemID        string    `json:"turn_item_id,omitempty"`
	Kind              ItemKind  `json:"kind"`
	Role              string    `json:"role,omitempty"`
	ProducerAgentID   string    `json:"producer_agent_id,omitempty"`
	ProducerParentRef string    `json:"producer_parent_ref,omitempty"`
	LifecycleState    string    `json:"lifecycle_state,omitempty"`
	PayloadJSON       string    `json:"payload_json,omitempty"`
	OutputBlob        []byte    `json:"output_blob,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// TextTail represents a row in chat_text_tail.
type TextTail struct {
	SessionID   string
	Epoch       string
	ItemID      string
	Seq         int64
	DeltaText   string
	SavedChars  int
	FoldedChars int
	SavedHash   string
	Skeleton    string
	TurnItemID  string
}

// Event represents a forward catch-up row in chat_events.
type Event struct {
	SessionID   string
	Epoch       string
	Sequence    int64
	ChangesJSON string
	SavedAt     time.Time
}

// CommandReceipt represents an idempotent IPC command receipt in chat_command_receipts.
type CommandReceipt struct {
	OperationID   string
	CallerKey     string
	SessionID     string
	Method        string
	Fingerprint   string
	Status        string
	ResultJSON    string
	RejectionJSON string
	AcceptedAt    time.Time
}

// OutlineCache represents a cached MessageRail outline in chat_outline_cache.
type OutlineCache struct {
	SessionID      string
	Epoch          string
	SourceSequence int64
	SourceRevision int64
	BudgetBytes    int
	OutlineJSON    string
}

// Cursor identifies a journal position within a session epoch.
type Cursor struct {
	Epoch    string `json:"epoch"`
	Sequence int64  `json:"sequence"`
}

// HistoryPageRequest configures a single-transaction journal history read.
type HistoryPageRequest struct {
	Epoch          string
	BeforeSequence int64
	Limit          int
	BudgetBytes    int
}

// SubagentRosterEntry summarizes a subagent discovered in the session epoch.
type SubagentRosterEntry struct {
	AgentID        string `json:"agent_id"`
	ParentRef      string `json:"parent_ref,omitempty"`
	LatestSequence int64  `json:"latest_sequence"`
	LifecycleState string `json:"lifecycle_state,omitempty"`
}

// HistoryPage is the single-transaction response for initial or upward paging.
type HistoryPage struct {
	Epoch          string                `json:"epoch"`
	HeadCursor     Cursor                `json:"head_cursor"`
	BeforeSequence int64                 `json:"before_sequence"`
	HasMoreBefore  bool                  `json:"has_more_before"`
	Items          []Item                `json:"items"`
	LatestTurn     *Item                 `json:"latest_turn,omitempty"`
	SubagentRoster []SubagentRosterEntry `json:"subagent_roster,omitempty"`
}

// FormatTime renders t in TimestampLayout UTC.
func FormatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(TimestampLayout)
}

// ParseTime parses a UTC TimestampLayout or RFC3339Nano string.
func ParseTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(TimestampLayout, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

// NullableText returns nil when v is empty, or v otherwise, for nullable SQLite TEXT columns.
func NullableText(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// TruncateUTF8 shortens s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
