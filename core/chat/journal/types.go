// Package journal implements single-writer SQLite chat persistence, single-tx
// history pagination, delta coalescing, and wire textAppend compression.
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

	DefaultInitialLimit    = 75
	DefaultPageLimit       = 40
	MaxPageLimit           = 500
	DefaultPageBudgetBytes = 1 << 20
)

var (
	ErrNotFound           = errors.New("journal: record not found")
	ErrInvalidArgument    = errors.New("journal: invalid argument")
	ErrReceiptConflict    = errors.New("journal: command receipt fingerprint mismatch")
	ErrTextAppendMismatch = errors.New("journal: text append base mismatch; resync required")
)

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

type Session struct {
	ID                  string     `json:"id"`
	WorkspaceID         string     `json:"workspace_id,omitempty"`
	EnvID               string     `json:"env_id,omitempty"`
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
	PermissionMode      string     `json:"-"`
	Title               string     `json:"title,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	ClosedAt            *time.Time `json:"closed_at,omitempty"`
}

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

type Event struct {
	SessionID   string
	Epoch       string
	Sequence    int64
	ChangesJSON string
	SavedAt     time.Time
}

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

type OutlineCache struct {
	SessionID      string
	Epoch          string
	SourceSequence int64
	SourceRevision int64
	BudgetBytes    int
	OutlineJSON    string
}

type Cursor struct {
	Epoch    string `json:"epoch"`
	Sequence int64  `json:"sequence"`
}

type HistoryPageRequest struct {
	Epoch          string
	BeforeSequence int64
	Limit          int
	BudgetBytes    int
	TailMessages   int
}

type SubagentRosterEntry struct {
	AgentID        string `json:"agent_id"`
	ParentRef      string `json:"parent_ref,omitempty"`
	LatestSequence int64  `json:"latest_sequence"`
	LifecycleState string `json:"lifecycle_state,omitempty"`
}

type OutlineItem struct {
	ItemID    string    `json:"item_id"`
	Sequence  int64     `json:"sequence"`
	Text      string    `json:"text,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

type HistoryPage struct {
	Epoch          string                `json:"epoch"`
	HeadCursor     Cursor                `json:"head_cursor"`
	BeforeSequence int64                 `json:"before_sequence"`
	HasMoreBefore  bool                  `json:"has_more_before"`
	Items          []Item                `json:"items"`
	LatestTurn     *Item                 `json:"latest_turn,omitempty"`
	SubagentRoster []SubagentRosterEntry `json:"subagent_roster,omitempty"`
	Outline        []OutlineItem         `json:"outline,omitempty"`
}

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
	if t, ok := parseFixedTimestampLayout(raw); ok {
		return t
	}
	if t, err := time.Parse(TimestampLayout, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func parseFixedTimestampLayout(s string) (time.Time, bool) {
	if len(s) != len(TimestampLayout) ||
		s[4] != '-' || s[7] != '-' || s[10] != 'T' ||
		s[13] != ':' || s[16] != ':' || s[19] != '.' || s[29] != 'Z' {
		return time.Time{}, false
	}
	year, ok1 := parseDigits(s, 0, 4)
	month, ok2 := parseDigits(s, 5, 2)
	day, ok3 := parseDigits(s, 8, 2)
	hour, ok4 := parseDigits(s, 11, 2)
	minute, ok5 := parseDigits(s, 14, 2)
	sec, ok6 := parseDigits(s, 17, 2)
	nsec, ok7 := parseDigits(s, 20, 9)
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && ok7) ||
		month < 1 || month > 12 || day < 1 || day > 31 ||
		hour > 23 || minute > 59 || sec > 59 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, hour, minute, sec, nsec, time.UTC)
	if t.Month() != time.Month(month) || t.Day() != day {
		return time.Time{}, false
	}
	return t, true
}

func parseDigits(s string, off, n int) (int, bool) {
	v := 0
	for i := 0; i < n; i++ {
		c := s[off+i] - '0'
		if c > 9 {
			return 0, false
		}
		v = v*10 + int(c)
	}
	return v, true
}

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
