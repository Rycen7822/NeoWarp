// Package journal implements NeoWarp's single-writer SQLite canonical chat
// journal, single-transaction history pagination, streaming delta coalescer,
// and wire textAppend/toolOutputAppend compressor.
package journal

import (
	"errors"
	"time"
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
	ID                  string
	WorkspaceDir        string
	ProviderKind        string
	ProviderSessionID   string
	AdoptedNativeID     string
	AccountHome         string
	RuntimeFence        int64
	ClaimStatus         string
	OwnerPID            int
	OwnerStartedAt      int64
	LeaseExpiresAt      string
	ForkedFromSessionID string
	ForkedThroughItemID string
	ProviderHandoffJSON string
	Title               string
	CreatedAt           time.Time
	UpdatedAt           time.Time
	ClosedAt            *time.Time
}

// State represents a row in chat_state.
type State struct {
	SessionID        string
	Epoch            string
	LastSequence     int64
	RetainedSequence int64
	HighestFence     int64
	ContextBoundary  int64
	QueueRevision    int64
	QueuePauseJSON   string
	ActiveTurnItemID string
	InteractionMode  string
	PermissionMode   string
	ThreadGoalJSON   string
	ContextUsageJSON string
	LastActivityAt   string
}

// Item represents a canonical row in chat_items.
type Item struct {
	SessionID         string
	Epoch             string
	ItemID            string
	Ordinal           int64
	Revision          int64
	Sequence          int64
	TurnItemID        string
	Kind              ItemKind
	Role              string
	ProducerAgentID   string
	ProducerParentRef string
	LifecycleState    string
	PayloadJSON       string
	OutputBlob        []byte
	CreatedAt         time.Time
	UpdatedAt         time.Time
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
