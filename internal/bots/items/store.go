// Package items implements NeoWarp's local Bot Work Items store, optimistic
// locking, transactional owed/sent mail outbox, fail-closed Close Guard,
// usage-limit auto-wait, waiting check-backs, side-chat auto-close, and
// local gh-polled PR Watch policy backed by SQLite migration v3.
package items

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	tsFormat = "2006-01-02T15:04:05.000000000Z"

	// MaxTitleLen bounds an item title length.
	MaxTitleLen = 200
	// MaxDescriptionLen bounds an item markdown description length.
	MaxDescriptionLen = 20000
	// MaxDoneMeansLen bounds an item done-means specification length.
	MaxDoneMeansLen = 2000
	// MaxCommentLen bounds an item comment or reason text length.
	MaxCommentLen = 8000
	// MaxWaitNoteLen bounds a single-line waiting note length.
	MaxWaitNoteLen = 200
	// MaxListPageSize caps rows returned by a single List call.
	MaxListPageSize = 100
	// DefaultListPageSize is the default List page size.
	DefaultListPageSize = 50
)

// ItemStatus enumerates canonical SQLite statuses stored in bot_items.
type ItemStatus string

const (
	StatusInProgress ItemStatus = "in-progress"
	StatusNeedsYou   ItemStatus = "needs-you"
	StatusWaiting    ItemStatus = "waiting"
	StatusDone       ItemStatus = "done"
	StatusCanceled   ItemStatus = "canceled"
)

// LinkKind enumerates canonical SQLite link kinds stored in bot_item_links.
type LinkKind string

const (
	LinkKindWorktree LinkKind = "worktree"
	LinkKindPR       LinkKind = "pr"
	LinkKindFile     LinkKind = "file"
	LinkKindURL      LinkKind = "url"
	LinkKindSchedule LinkKind = "schedule"
	LinkKindWorker   LinkKind = "worker"
)

// Urgency enumerates item urgency levels.
type Urgency string

const (
	UrgencyNormal Urgency = "normal"
	UrgencyHigh   Urgency = "high"
	UrgencyUrgent Urgency = "urgent"
)

var (
	// ErrNotFound indicates the requested item does not exist.
	ErrNotFound = errors.New("bots/items: item not found")
	// ErrVersionConflict indicates --expected-version did not match the item's current version.
	ErrVersionConflict = errors.New("bots/items: item version conflict")
	// ErrItemClosed indicates a closed item's fields cannot be modified without reopening.
	ErrItemClosed = errors.New("bots/items: item is closed")
	// ErrCanceledByOwner indicates a bot may not reopen an item canceled by its owner.
	ErrCanceledByOwner = errors.New("bots/items: owner-canceled item cannot be reopened by bot")
	// ErrForbiddenTransition indicates an invalid status transition such as needs-you -> waiting.
	ErrForbiddenTransition = errors.New("bots/items: forbidden status transition")
	// ErrOpenWorkBlocked indicates Close Guard refused closing an item with open work.
	ErrOpenWorkBlocked = errors.New("bots/items: item still has open work")
	// ErrInvalidArgument indicates malformed input or missing required flags.
	ErrInvalidArgument = errors.New("bots/items: invalid argument")

	rePRRef = regexp.MustCompile(`^(?:pr:)?([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)$`)
	rePRURL = regexp.MustCompile(`^https?://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/(\d+)(?:[/?#].*)?$`)
)

// NormalizeStatus canonicalizes item status names including Orca aliases
// ("working"/"planned" -> "in-progress", "needs_you" -> "needs-you").
func NormalizeStatus(raw string) (ItemStatus, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "in-progress", "in_progress", "working", "planned":
		return StatusInProgress, nil
	case "needs-you", "needs_you":
		return StatusNeedsYou, nil
	case "waiting":
		return StatusWaiting, nil
	case "done":
		return StatusDone, nil
	case "canceled", "cancelled":
		return StatusCanceled, nil
	default:
		return "", fmt.Errorf("%w: unsupported status %q", ErrInvalidArgument, raw)
	}
}

// IsOpen reports whether s is a non-terminal item status.
func (s ItemStatus) IsOpen() bool {
	return s == StatusInProgress || s == StatusNeedsYou || s == StatusWaiting
}

// NormalizeLinkKind canonicalizes link kinds including aliases ("dispatch" -> "worker",
// "automation" -> "schedule").
func NormalizeLinkKind(raw string) (LinkKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "worktree":
		return LinkKindWorktree, nil
	case "pr":
		return LinkKindPR, nil
	case "file":
		return LinkKindFile, nil
	case "url":
		return LinkKindURL, nil
	case "schedule", "automation":
		return LinkKindSchedule, nil
	case "worker", "dispatch":
		return LinkKindWorker, nil
	default:
		return "", fmt.Errorf("%w: unsupported link kind %q", ErrInvalidArgument, raw)
	}
}

// ParsePRRef parses "pr:owner/repo#N", "owner/repo#N", or a GitHub PR URL into
// canonical "owner/repo#N", repo slug, and PR number.
func ParsePRRef(raw string) (canonical, repo string, number int, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if m := rePRRef.FindStringSubmatch(trimmed); len(m) == 3 {
		var n int
		if _, err := fmt.Sscanf(m[2], "%d", &n); err == nil && n > 0 {
			return fmt.Sprintf("%s#%d", m[1], n), m[1], n, true
		}
	}
	if m := rePRURL.FindStringSubmatch(trimmed); len(m) == 3 {
		var n int
		if _, err := fmt.Sscanf(m[2], "%d", &n); err == nil && n > 0 {
			return fmt.Sprintf("%s#%d", m[1], n), m[1], n, true
		}
	}
	return "", "", 0, false
}

// Actor identifies who performed a work-item mutation.
type Actor struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// AskOption is one selectable quick-reply choice under a Needs-you question.
type AskOption struct {
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

// ParseAskOption splits a "--option 'label | detail'" string into AskOption.
func ParseAskOption(raw string) (AskOption, error) {
	parts := strings.SplitN(raw, "|", 2)
	label := strings.TrimSpace(parts[0])
	if label == "" {
		return AskOption{}, fmt.Errorf("%w: empty ask option label", ErrInvalidArgument)
	}
	detail := ""
	if len(parts) == 2 {
		detail = strings.TrimSpace(parts[1])
	}
	return AskOption{Label: label, Detail: detail}, nil
}

// AskQuestion describes one structured decision question in a Needs-you prompt.
type AskQuestion struct {
	Question    string      `json:"question"`
	Options     []AskOption `json:"options,omitempty"`
	Recommended int         `json:"recommended,omitempty"`
	Multi       bool        `json:"multi,omitempty"`
}

// LinkInput specifies a link to attach to an item.
type LinkInput struct {
	Kind     LinkKind       `json:"kind"`
	Ref      string         `json:"ref"`
	Label    string         `json:"label,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// ItemLink mirrors a bot_item_links row.
type ItemLink struct {
	ItemUID      string         `json:"item_uid"`
	Kind         LinkKind       `json:"kind"`
	Ref          string         `json:"ref"`
	Label        string         `json:"label,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	AddedEventID int64          `json:"added_event_id"`
	CreatedAt    time.Time      `json:"created_at"`
}

// ItemEvent mirrors a bot_item_events row.
type ItemEvent struct {
	ID        int64          `json:"id"`
	ItemUID   string         `json:"item_uid"`
	Kind      string         `json:"kind"`
	Actor     Actor          `json:"actor"`
	Data      map[string]any `json:"data,omitempty"`
	MailState string         `json:"mail_state,omitempty"`
	ActionID  int64          `json:"action_id,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

// Item mirrors a bot_items row.
type Item struct {
	UID             string     `json:"uid"`
	BotID           string     `json:"bot_id"`
	Number          int        `json:"number"`
	Version         int64      `json:"version"`
	Title           string     `json:"title"`
	Description     string     `json:"description,omitempty"`
	DoneMeans       string     `json:"done_means,omitempty"`
	Status          ItemStatus `json:"status"`
	Urgency         Urgency    `json:"urgency"`
	SnoozedUntil    *time.Time `json:"snoozed_until,omitempty"`
	CanceledByOwner bool       `json:"canceled_by_owner"`
	WaitEventID     *int64     `json:"wait_event_id,omitempty"`
	QuestionEventID *int64     `json:"question_event_id,omitempty"`
	LastEventID     int64      `json:"last_event_id"`
	LastActivityAt  time.Time  `json:"last_activity_at"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	ClosedAt        *time.Time `json:"closed_at,omitempty"`
}

// OwedMail represents an undelivered item notification in the transactional outbox.
type OwedMail struct {
	Event   ItemEvent
	ItemUID string
	BotID   string
	Number  int
	Title   string
	Status  ItemStatus
}

// AddRequest creates a new Bot Work Item.
type AddRequest struct {
	BotID       string
	Title       string
	Description string
	DoneMeans   string
	Status      string
	Urgency     Urgency
	Links       []LinkInput
	Actor       Actor
	QueueMail   bool
}

// SetRequest updates fields and/or status on an existing Bot Work Item.
type SetRequest struct {
	ItemUID         string
	ExpectedVersion int64
	Title           *string
	Description     *string
	DoneMeans       *string
	Status          *string
	Urgency         *Urgency
	Comment         string
	Asks            []AskQuestion
	Note            string
	WaitWhy         string
	Reason          string
	Force           bool
	ClearSnooze     bool
	Actor           Actor
	QueueMail       bool
}

// CommentRequest appends a comment event to an item in any status.
type CommentRequest struct {
	ItemUID   string
	Text      string
	Why       string
	Files     []string
	Actor     Actor
	QueueMail bool
}

// ListFilter scopes Store.List queries.
type ListFilter struct {
	BotID         string
	Statuses      []ItemStatus
	IncludeClosed bool
	LinkRef       string
	Limit         int
}

// Store manages Bot Work Items, events, links, Close Guard enforcement, and
// single-flight owed-mail delivery over SQLite.
type Store struct {
	db    *sql.DB
	nowFn func() time.Time
	guard *CloseGuard

	mu         sync.Mutex
	mailMu     sync.Mutex
	draining   bool
	drainAgain bool
}

// NewStore creates a Bot Work Items Store backed by db.
func NewStore(db *sql.DB, nowFn func() time.Time) *Store {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		db:    db,
		nowFn: nowFn,
		guard: NewCloseGuard(db, nil, nowFn),
	}
}

// SetCloseGuard replaces the CloseGuard used before done/canceled transitions.
func (s *Store) SetCloseGuard(g *CloseGuard) {
	s.mu.Lock()
	s.guard = g
	s.mu.Unlock()
}

// CloseGuard returns the active CloseGuard configured on this Store.
func (s *Store) CloseGuard() *CloseGuard {
	s.mu.Lock()
	g := s.guard
	s.mu.Unlock()
	return g
}

// Add creates a new work item with a monotonic number and initial links/event.
func (s *Store) Add(ctx context.Context, req AddRequest) (Item, error) {
	if strings.TrimSpace(req.BotID) == "" {
		return Item{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || len([]rune(title)) > MaxTitleLen {
		return Item{}, fmt.Errorf("%w: title must be 1..%d characters", ErrInvalidArgument, MaxTitleLen)
	}
	if len([]rune(req.Description)) > MaxDescriptionLen {
		return Item{}, fmt.Errorf("%w: description exceeds %d characters", ErrInvalidArgument, MaxDescriptionLen)
	}
	if len([]rune(req.DoneMeans)) > MaxDoneMeansLen {
		return Item{}, fmt.Errorf("%w: done_means exceeds %d characters", ErrInvalidArgument, MaxDoneMeansLen)
	}
	status, err := NormalizeStatus(req.Status)
	if err != nil {
		return Item{}, err
	}
	if !status.IsOpen() {
		return Item{}, fmt.Errorf("%w: new item must start open", ErrInvalidArgument)
	}
	urgency := req.Urgency
	if urgency == "" {
		urgency = UrgencyNormal
	}
	if !isValidUrgency(urgency) {
		return Item{}, fmt.Errorf("%w: invalid urgency %q", ErrInvalidArgument, urgency)
	}
	normLinks, err := normalizeLinkInputs(req.Links)
	if err != nil {
		return Item{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFn().UTC()
	ts := now.Format(tsFormat)
	uid := newUID("item")

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		nextNum, err := allocateItemNumberTx(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO bot_items (
				uid, bot_id, number, version, title, description, done_means, status,
				urgency, canceled_by_owner, last_event_id, last_activity_at, created_at, updated_at
			) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?)`,
			uid, req.BotID, nextNum, title, req.Description, req.DoneMeans,
			string(status), string(urgency), ts, ts, ts,
		); err != nil {
			return err
		}

		data := map[string]any{"title": title, "status": string(status)}
		if strings.EqualFold(strings.TrimSpace(req.Status), "planned") {
			data["phase"] = "planned"
		}
		evID, err := insertEventTx(ctx, tx, uid, "created", normalizeActor(req.Actor), data, req.QueueMail, ts)
		if err != nil {
			return err
		}
		for _, l := range normLinks {
			if err := upsertLinkTx(ctx, tx, uid, l, evID, ts); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE bot_items SET last_event_id = ? WHERE uid = ?`, evID, uid)
		return err
	}); err != nil {
		return Item{}, err
	}
	return s.Get(ctx, uid)
}

func allocateItemNumberTx(ctx context.Context, tx *sql.Tx) (int, error) {
	var maxExisting int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) FROM bot_items`).Scan(&maxExisting); err != nil {
		return 0, err
	}
	var lastCounter int
	err := tx.QueryRowContext(ctx, `SELECT last_number FROM bot_item_counters WHERE id = 1`).Scan(&lastCounter)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	nextNum := max(maxExisting, lastCounter) + 1
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bot_item_counters (id, last_number) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET last_number = MAX(last_number, excluded.last_number)`,
		nextNum,
	); err != nil {
		return 0, err
	}
	return nextNum, nil
}

// Get loads one item by UID.
func (s *Store) Get(ctx context.Context, uid string) (Item, error) {
	return queryItem(ctx, s.db, "uid = ?", uid)
}

// GetByNumber loads one item by monotonic number.
func (s *Store) GetByNumber(ctx context.Context, number int) (Item, error) {
	return queryItem(ctx, s.db, "number = ?", number)
}

// List returns matching items ordered by updated_at DESC, number DESC.
func (s *Store) List(ctx context.Context, f ListFilter) ([]Item, error) {
	var where []string
	var args []any
	if f.BotID != "" {
		where = append(where, "bot_id = ?")
		args = append(args, f.BotID)
	}
	if len(f.Statuses) > 0 {
		placeholders := make([]string, len(f.Statuses))
		for idx, st := range f.Statuses {
			placeholders[idx] = "?"
			args = append(args, string(st))
		}
		where = append(where, fmt.Sprintf("status IN (%s)", strings.Join(placeholders, ",")))
	} else if !f.IncludeClosed {
		where = append(where, "status IN ('in-progress', 'needs-you', 'waiting')")
	}
	if ref := strings.TrimSpace(f.LinkRef); ref != "" {
		if canonical, _, _, ok := ParsePRRef(ref); ok {
			ref = canonical
		}
		where = append(where, "EXISTS (SELECT 1 FROM bot_item_links l WHERE l.item_uid = bot_items.uid AND LOWER(l.ref) = LOWER(?))")
		args = append(args, ref)
	}

	limit := f.Limit
	if limit <= 0 {
		limit = DefaultListPageSize
	}
	if limit > MaxListPageSize {
		limit = MaxListPageSize
	}
	query := itemSelectPrefix
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY updated_at DESC, number DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListEvents returns timeline events for itemUID strictly after afterEventID.
func (s *Store) ListEvents(ctx context.Context, itemUID string, afterEventID int64, limit int) ([]ItemEvent, error) {
	if limit <= 0 {
		limit = DefaultListPageSize
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, item_uid, kind, actor_json, data_json, COALESCE(mail_state, ''), action_id, created_at
		FROM bot_item_events
		WHERE item_uid = ? AND id > ?
		ORDER BY id ASC
		LIMIT ?`, itemUID, afterEventID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ItemEvent
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ListLinks returns all attached links for itemUID ordered by created_at ASC.
func (s *Store) ListLinks(ctx context.Context, itemUID string) ([]ItemLink, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT item_uid, kind, ref, label, metadata_json, added_event_id, created_at
		FROM bot_item_links
		WHERE item_uid = ?
		ORDER BY created_at ASC, kind ASC, ref ASC`, itemUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ItemLink
	for rows.Next() {
		var l ItemLink
		var kindRaw, metaRaw, createdRaw string
		if err := rows.Scan(&l.ItemUID, &kindRaw, &l.Ref, &l.Label, &metaRaw, &l.AddedEventID, &createdRaw); err != nil {
			return nil, err
		}
		l.Kind = LinkKind(kindRaw)
		if strings.TrimSpace(metaRaw) != "" && metaRaw != "{}" {
			_ = json.Unmarshal([]byte(metaRaw), &l.Metadata)
		}
		l.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
		out = append(out, l)
	}
	return out, rows.Err()
}

// Set atomically updates fields and/or status with optimistic locking,
// transition invariants, structured Needs-you asks, and Close Guard enforcement.
func (s *Store) Set(ctx context.Context, req SetRequest) (Item, error) {
	if err := validateAsks(req.Asks); err != nil {
		return Item{}, err
	}
	if len([]rune(req.Comment)) > MaxCommentLen || len([]rune(req.Reason)) > MaxCommentLen {
		return Item{}, fmt.Errorf("%w: comment or reason exceeds %d characters", ErrInvalidArgument, MaxCommentLen)
	}

	cur, err := s.Get(ctx, req.ItemUID)
	if err != nil {
		return Item{}, err
	}
	if req.ExpectedVersion > 0 && cur.Version != req.ExpectedVersion {
		return Item{}, fmt.Errorf("%w: have=%d want=%d", ErrVersionConflict, cur.Version, req.ExpectedVersion)
	}
	preGuardVersion := cur.Version
	ranGuard := false
	targetStatus := cur.Status
	if req.Status != nil {
		parsed, perr := NormalizeStatus(*req.Status)
		if perr != nil {
			return Item{}, perr
		}
		targetStatus = parsed
	}
	if targetStatus == StatusDone || targetStatus == StatusCanceled {
		if req.Force && strings.TrimSpace(req.Reason) == "" {
			return Item{}, fmt.Errorf("%w: --force requires --reason", ErrInvalidArgument)
		}
		if !req.Force {
			if g := s.CloseGuard(); g != nil {
				ranGuard = true
				if err := g.AssertCloseAllowed(ctx, cur, targetStatus); err != nil {
					return Item{}, err
				}
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		cur, err = queryItem(ctx, tx, "uid = ?", req.ItemUID)
		if err != nil {
			return err
		}
		if (req.ExpectedVersion > 0 && cur.Version != req.ExpectedVersion) || (ranGuard && cur.Version != preGuardVersion) {
			return fmt.Errorf("%w: have=%d want=%d", ErrVersionConflict, cur.Version, preGuardVersion)
		}

		actor := normalizeActor(req.Actor)
		reopening := !cur.Status.IsOpen() && targetStatus.IsOpen()
		if !cur.Status.IsOpen() && !reopening {
			return ErrItemClosed
		}
		if cur.Status == StatusCanceled && cur.CanceledByOwner && reopening && actor.Kind != "owner" {
			return ErrCanceledByOwner
		}
		if cur.Status == StatusNeedsYou && targetStatus == StatusWaiting {
			return fmt.Errorf("%w: needs-you cannot move directly to waiting", ErrForbiddenTransition)
		}
		isWaitingTransition := targetStatus == StatusWaiting &&
			(cur.Status != StatusWaiting || req.Status != nil || strings.TrimSpace(req.Note) != "")
		isNeedsYouTransition := targetStatus == StatusNeedsYou &&
			(cur.Status != StatusNeedsYou || req.Status != nil || len(req.Asks) > 0)
		if isWaitingTransition {
			note := strings.TrimSpace(req.Note)
			if note == "" || len([]rune(note)) > MaxWaitNoteLen {
				return fmt.Errorf("%w: waiting requires --note (1..%d chars)", ErrInvalidArgument, MaxWaitNoteLen)
			}
		}
		if targetStatus == StatusCanceled && strings.TrimSpace(req.Reason) == "" {
			return fmt.Errorf("%w: cancel requires --reason", ErrInvalidArgument)
		}

		nextTitle := cur.Title
		if req.Title != nil {
			trimmed := strings.TrimSpace(*req.Title)
			if trimmed == "" || len([]rune(trimmed)) > MaxTitleLen {
				return fmt.Errorf("%w: title must be 1..%d characters", ErrInvalidArgument, MaxTitleLen)
			}
			nextTitle = trimmed
		}
		nextDesc := cur.Description
		if req.Description != nil {
			if len([]rune(*req.Description)) > MaxDescriptionLen {
				return fmt.Errorf("%w: description exceeds %d characters", ErrInvalidArgument, MaxDescriptionLen)
			}
			nextDesc = *req.Description
		}
		nextDoneMeans := cur.DoneMeans
		if req.DoneMeans != nil {
			if len([]rune(*req.DoneMeans)) > MaxDoneMeansLen {
				return fmt.Errorf("%w: done_means exceeds %d characters", ErrInvalidArgument, MaxDoneMeansLen)
			}
			nextDoneMeans = *req.DoneMeans
		}
		nextUrgency := cur.Urgency
		if req.Urgency != nil {
			if !isValidUrgency(*req.Urgency) {
				return fmt.Errorf("%w: invalid urgency %q", ErrInvalidArgument, *req.Urgency)
			}
			nextUrgency = *req.Urgency
		}

		now := s.nowFn().UTC()
		ts := now.Format(tsFormat)
		evKind := "updated"
		data := map[string]any{
			"from_status": string(cur.Status),
			"to_status":   string(targetStatus),
		}
		if req.Comment != "" {
			data["comment"] = req.Comment
		}
		if req.Note != "" {
			data["note"] = strings.TrimSpace(req.Note)
		}
		if req.WaitWhy != "" {
			data["why"] = req.WaitWhy
		}
		if req.Reason != "" {
			data["reason"] = strings.TrimSpace(req.Reason)
		}
		if req.Force {
			data["forced"] = true
		}
		if len(req.Asks) > 0 {
			data["asks"] = req.Asks
		}
		switch targetStatus {
		case StatusWaiting:
			if isWaitingTransition {
				evKind = "waiting"
			}
		case StatusNeedsYou:
			if isNeedsYouTransition {
				evKind = "needs_you"
			}
		case StatusDone:
			evKind = "done"
		case StatusCanceled:
			evKind = "canceled"
		default:
			if reopening {
				evKind = "reopened"
			}
		}

		evID, err := insertEventTx(ctx, tx, cur.UID, evKind, actor, data, req.QueueMail, ts)
		if err != nil {
			return err
		}

		waitEventID := nullableInt64Arg(cur.WaitEventID)
		if isWaitingTransition {
			waitEventID = evID
		} else if targetStatus != cur.Status {
			waitEventID = nil
		}

		questionEventID := nullableInt64Arg(cur.QuestionEventID)
		if isNeedsYouTransition {
			questionEventID = evID
		} else if targetStatus != cur.Status {
			questionEventID = nil
		}

		snoozedUntil := nullableTimeArg(cur.SnoozedUntil)
		if req.ClearSnooze || isNeedsYouTransition || targetStatus == StatusDone || targetStatus == StatusCanceled {
			snoozedUntil = nil
		}

		closedAt := nullableTimeArg(cur.ClosedAt)
		canceledByOwner := boolToInt(cur.CanceledByOwner)
		if targetStatus == StatusDone || targetStatus == StatusCanceled {
			closedAt = ts
			if targetStatus == StatusCanceled && actor.Kind == "owner" {
				canceledByOwner = 1
			}
		} else if reopening {
			closedAt = nil
			canceledByOwner = 0
		}

		res, err := tx.ExecContext(ctx, `
			UPDATE bot_items
			SET version = version + 1,
			    title = ?,
			    description = ?,
			    done_means = ?,
			    status = ?,
			    urgency = ?,
			    snoozed_until = ?,
			    canceled_by_owner = ?,
			    wait_event_id = ?,
			    question_event_id = ?,
			    last_event_id = ?,
			    last_activity_at = ?,
			    updated_at = ?,
			    closed_at = ?
			WHERE uid = ? AND version = ?`,
			nextTitle, nextDesc, nextDoneMeans, string(targetStatus), string(nextUrgency),
			snoozedUntil, canceledByOwner, waitEventID, questionEventID,
			evID, ts, ts, closedAt, cur.UID, cur.Version,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrVersionConflict
		}
		return nil
	}); err != nil {
		return Item{}, err
	}
	return s.Get(ctx, cur.UID)
}

// Done closes an item as done after Close Guard passes (or with Force + Reason).
func (s *Store) Done(ctx context.Context, itemUID string, expectedVersion int64, note, reason string, force bool, actor Actor) (Item, error) {
	st := string(StatusDone)
	return s.Set(ctx, SetRequest{
		ItemUID:         itemUID,
		ExpectedVersion: expectedVersion,
		Status:          &st,
		Note:            note,
		Reason:          reason,
		Force:           force,
		Actor:           actor,
		QueueMail:       true,
	})
}

// Cancel closes an item as canceled with a required reason and Close Guard check.
func (s *Store) Cancel(ctx context.Context, itemUID string, expectedVersion int64, reason string, force bool, actor Actor) (Item, error) {
	st := string(StatusCanceled)
	return s.Set(ctx, SetRequest{
		ItemUID:         itemUID,
		ExpectedVersion: expectedVersion,
		Status:          &st,
		Reason:          reason,
		Force:           force,
		Actor:           actor,
		QueueMail:       true,
	})
}

// Snooze sets snoozed_until with optimistic version checking.
func (s *Store) Snooze(ctx context.Context, itemUID string, until time.Time, expectedVersion int64, actor Actor) (Item, error) {
	if until.IsZero() {
		return Item{}, fmt.Errorf("%w: snoozed_until must be non-zero", ErrInvalidArgument)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var curUID string
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		cur, err := queryItem(ctx, tx, "uid = ?", itemUID)
		if err != nil {
			return err
		}
		if !cur.Status.IsOpen() {
			return ErrItemClosed
		}
		if expectedVersion > 0 && cur.Version != expectedVersion {
			return fmt.Errorf("%w: have=%d want=%d", ErrVersionConflict, cur.Version, expectedVersion)
		}

		now := s.nowFn().UTC()
		ts := now.Format(tsFormat)
		untilStr := until.UTC().Format(tsFormat)
		evID, err := insertEventTx(ctx, tx, cur.UID, "snoozed", normalizeActor(actor), map[string]any{"until": untilStr}, false, ts)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE bot_items
			SET version = version + 1, snoozed_until = ?, last_event_id = ?, updated_at = ?
			WHERE uid = ? AND version = ?`,
			untilStr, evID, ts, cur.UID, cur.Version,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrVersionConflict
		}
		curUID = cur.UID
		return nil
	}); err != nil {
		return Item{}, err
	}
	return s.Get(ctx, curUID)
}

// Comment records a timeline comment on an item in any status. An owner reply
// on a needs-you item transitions it back to in-progress and queues owed mail.
func (s *Store) Comment(ctx context.Context, req CommentRequest) (ItemEvent, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" || len([]rune(text)) > MaxCommentLen {
		return ItemEvent{}, fmt.Errorf("%w: comment text must be 1..%d chars", ErrInvalidArgument, MaxCommentLen)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var curUID string
	var evID int64
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		cur, err := queryItem(ctx, tx, "uid = ?", req.ItemUID)
		if err != nil {
			return err
		}

		now := s.nowFn().UTC()
		ts := now.Format(tsFormat)
		actor := normalizeActor(req.Actor)
		data := map[string]any{"text": text}
		if req.Why != "" {
			data["why"] = req.Why
		}
		if len(req.Files) > 0 {
			data["files"] = req.Files
		}
		queueMail := req.QueueMail || (actor.Kind == "owner" && cur.Status == StatusNeedsYou)
		evID, err = insertEventTx(ctx, tx, cur.UID, "comment", actor, data, queueMail, ts)
		if err != nil {
			return err
		}

		nextStatus := cur.Status
		qEvID := nullableInt64Arg(cur.QuestionEventID)
		if actor.Kind == "owner" && cur.Status == StatusNeedsYou {
			nextStatus = StatusInProgress
			qEvID = nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE bot_items
			SET version = version + 1,
			    status = ?,
			    question_event_id = ?,
			    last_event_id = ?,
			    last_activity_at = ?,
			    updated_at = ?
			WHERE uid = ?`,
			string(nextStatus), qEvID, evID, ts, ts, cur.UID,
		); err != nil {
			return err
		}
		curUID = cur.UID
		return nil
	}); err != nil {
		return ItemEvent{}, err
	}
	events, err := s.ListEvents(ctx, curUID, evID-1, 1)
	if err != nil || len(events) == 0 {
		return ItemEvent{}, err
	}
	return events[0], nil
}

// Link attaches links to itemUID, refusing raw terminal/session handles and
// moving a waiting item back to in-progress when a worker is linked.
func (s *Store) Link(ctx context.Context, itemUID string, links []LinkInput, actor Actor) ([]ItemLink, error) {
	normLinks, err := normalizeLinkInputs(links)
	if err != nil {
		return nil, err
	}
	if len(normLinks) == 0 {
		return s.ListLinks(ctx, itemUID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var curUID string
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		cur, err := queryItem(ctx, tx, "uid = ?", itemUID)
		if err != nil {
			return err
		}

		now := s.nowFn().UTC()
		ts := now.Format(tsFormat)
		hasWorker := false
		refs := make([]string, 0, len(normLinks))
		for _, l := range normLinks {
			if l.Kind == LinkKindWorker {
				hasWorker = true
			}
			refs = append(refs, fmt.Sprintf("%s:%s", l.Kind, l.Ref))
		}
		evID, err := insertEventTx(ctx, tx, cur.UID, "linked", normalizeActor(actor), map[string]any{"links": refs}, false, ts)
		if err != nil {
			return err
		}
		for _, l := range normLinks {
			if err := upsertLinkTx(ctx, tx, cur.UID, l, evID, ts); err != nil {
				return err
			}
		}

		nextStatus := cur.Status
		waitEvID := nullableInt64Arg(cur.WaitEventID)
		if hasWorker && cur.Status == StatusWaiting {
			nextStatus = StatusInProgress
			waitEvID = nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE bot_items
			SET version = version + 1, status = ?, wait_event_id = ?, last_event_id = ?, updated_at = ?
			WHERE uid = ?`,
			string(nextStatus), waitEvID, evID, ts, cur.UID,
		); err != nil {
			return err
		}
		curUID = cur.UID
		return nil
	}); err != nil {
		return nil, err
	}
	return s.ListLinks(ctx, curUID)
}

// OwedMail returns a bounded page of undelivered item mail events strictly after afterEventID.
func (s *Store) OwedMail(ctx context.Context, afterEventID int64, limit int) ([]OwedMail, int64, error) {
	if limit <= 0 {
		limit = DefaultListPageSize
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.id, e.item_uid, e.kind, e.actor_json, e.data_json, COALESCE(e.mail_state, ''),
		       e.action_id, e.created_at, i.bot_id, i.number, i.title, i.status
		FROM bot_item_events e
		JOIN bot_items i ON i.uid = e.item_uid
		WHERE e.mail_state = 'owed' AND e.id > ?
		ORDER BY e.id ASC
		LIMIT ?`, afterEventID, limit)
	if err != nil {
		return nil, afterEventID, err
	}
	defer rows.Close()
	var out []OwedMail
	through := afterEventID
	for rows.Next() {
		var m OwedMail
		var actorRaw, dataRaw, createdRaw, statusRaw string
		if err := rows.Scan(
			&m.Event.ID, &m.Event.ItemUID, &m.Event.Kind, &actorRaw, &dataRaw,
			&m.Event.MailState, &m.Event.ActionID, &createdRaw,
			&m.BotID, &m.Number, &m.Title, &statusRaw,
		); err != nil {
			return nil, afterEventID, err
		}
		_ = json.Unmarshal([]byte(actorRaw), &m.Event.Actor)
		_ = json.Unmarshal([]byte(dataRaw), &m.Event.Data)
		m.Event.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
		m.ItemUID = m.Event.ItemUID
		m.Status = ItemStatus(statusRaw)
		out = append(out, m)
		through = m.Event.ID
	}
	return out, through, rows.Err()
}

// MarkMailSent marks the specified bot_item_events IDs as sent.
func (s *Store) MarkMailSent(ctx context.Context, eventIDs []int64) error {
	if len(eventIDs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	placeholders := make([]string, len(eventIDs))
	args := make([]any, len(eventIDs))
	for i, id := range eventIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	_, err := s.db.ExecContext(ctx, fmt.Sprintf(
		`UPDATE bot_item_events SET mail_state = 'sent' WHERE id IN (%s)`,
		strings.Join(placeholders, ","),
	), args...)
	return err
}

// DrainOwedMail runs a single-flight outbox drain loop sending every owed mail
// page in order. A delivery error skips only that event (leaving it owed) so
// later events still deliver; concurrent triggers coalesce into one follow-up pass.
func (s *Store) DrainOwedMail(
	ctx context.Context,
	deliver func(context.Context, OwedMail) (bool, error),
) error {
	if deliver == nil {
		return nil
	}
	s.mailMu.Lock()
	if s.draining {
		s.drainAgain = true
		s.mailMu.Unlock()
		return nil
	}
	s.draining = true
	s.mailMu.Unlock()

	defer func() {
		s.mailMu.Lock()
		s.draining = false
		s.drainAgain = false
		s.mailMu.Unlock()
	}()

	var firstErr error
	for {
		after := int64(0)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			batch, through, err := s.OwedMail(ctx, after, DefaultListPageSize)
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			var sentIDs []int64
			for _, m := range batch {
				ok, derr := deliver(ctx, m)
				if derr != nil {
					if firstErr == nil {
						firstErr = derr
					}
					continue
				}
				if ok {
					sentIDs = append(sentIDs, m.Event.ID)
				}
			}
			if len(sentIDs) > 0 {
				if err := s.MarkMailSent(ctx, sentIDs); err != nil {
					return err
				}
			}
			after = through
		}

		s.mailMu.Lock()
		again := s.drainAgain
		s.drainAgain = false
		s.mailMu.Unlock()
		if !again {
			return firstErr
		}
	}
}

const itemSelectPrefix = `
	SELECT uid, bot_id, number, version, title, description, done_means, status,
	       urgency, snoozed_until, canceled_by_owner, wait_event_id, question_event_id,
	       last_event_id, last_activity_at, created_at, updated_at, closed_at
	FROM bot_items`

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) withTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func queryItem(ctx context.Context, q rowQuerier, where string, arg any) (Item, error) {
	item, err := scanItem(q.QueryRowContext(ctx, itemSelectPrefix+" WHERE "+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	return item, err
}

func nullableStringArg(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func nullableInt64Arg(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableTimeArg(p *time.Time) any {
	if p == nil {
		return nil
	}
	return p.UTC().Format(tsFormat)
}

func parseOptionalTimePtr(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, ns.String)
	if err != nil {
		return nil
	}
	return &t
}

func parseOptionalInt64Ptr(ni sql.NullInt64) *int64 {
	if !ni.Valid {
		return nil
	}
	v := ni.Int64
	return &v
}

type scanner interface {
	Scan(dest ...any) error
}

func scanItem(sc scanner) (Item, error) {
	var it Item
	var statusRaw, urgencyRaw, lastActRaw, createdRaw, updatedRaw string
	var snoozedRaw, closedRaw sql.NullString
	var waitEv, qEv sql.NullInt64
	var canceledInt int
	err := sc.Scan(
		&it.UID, &it.BotID, &it.Number, &it.Version, &it.Title, &it.Description,
		&it.DoneMeans, &statusRaw, &urgencyRaw, &snoozedRaw, &canceledInt,
		&waitEv, &qEv, &it.LastEventID, &lastActRaw, &createdRaw, &updatedRaw, &closedRaw,
	)
	if err != nil {
		return Item{}, err
	}
	it.Status = ItemStatus(statusRaw)
	it.Urgency = Urgency(urgencyRaw)
	it.CanceledByOwner = canceledInt == 1
	it.SnoozedUntil = parseOptionalTimePtr(snoozedRaw)
	it.WaitEventID = parseOptionalInt64Ptr(waitEv)
	it.QuestionEventID = parseOptionalInt64Ptr(qEv)
	it.LastActivityAt, _ = time.Parse(time.RFC3339Nano, lastActRaw)
	it.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	it.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	it.ClosedAt = parseOptionalTimePtr(closedRaw)
	return it, nil
}

func scanEvent(sc scanner) (ItemEvent, error) {
	var ev ItemEvent
	var actorRaw, dataRaw, createdRaw string
	err := sc.Scan(
		&ev.ID, &ev.ItemUID, &ev.Kind, &actorRaw, &dataRaw,
		&ev.MailState, &ev.ActionID, &createdRaw,
	)
	if err != nil {
		return ItemEvent{}, err
	}
	_ = json.Unmarshal([]byte(actorRaw), &ev.Actor)
	_ = json.Unmarshal([]byte(dataRaw), &ev.Data)
	ev.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	return ev, nil
}

func insertEventTx(
	ctx context.Context,
	tx *sql.Tx,
	itemUID, kind string,
	actor Actor,
	data map[string]any,
	queueMail bool,
	ts string,
) (int64, error) {
	actorRaw, _ := json.Marshal(actor)
	if data == nil {
		data = map[string]any{}
	}
	dataRaw, _ := json.Marshal(data)
	var mailState any
	if queueMail {
		mailState = "owed"
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO bot_item_events (item_uid, kind, actor_json, data_json, mail_state, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		itemUID, kind, string(actorRaw), string(dataRaw), mailState, ts,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func upsertLinkTx(ctx context.Context, tx *sql.Tx, itemUID string, l LinkInput, eventID int64, ts string) error {
	meta := "{}"
	if len(l.Metadata) > 0 {
		raw, err := json.Marshal(l.Metadata)
		if err != nil {
			return err
		}
		meta = string(raw)
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO bot_item_links (item_uid, kind, ref, label, metadata_json, added_event_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (item_uid, kind, ref) DO UPDATE SET
			label = CASE WHEN excluded.label != '' THEN excluded.label ELSE bot_item_links.label END,
			metadata_json = CASE WHEN excluded.metadata_json != '{}' THEN excluded.metadata_json ELSE bot_item_links.metadata_json END`,
		itemUID, string(l.Kind), l.Ref, l.Label, meta, eventID, ts,
	)
	return err
}

func normalizeLinkInputs(links []LinkInput) ([]LinkInput, error) {
	out := make([]LinkInput, 0, len(links))
	for _, l := range links {
		ref := strings.TrimSpace(l.Ref)
		if ref == "" {
			return nil, fmt.Errorf("%w: empty link ref", ErrInvalidArgument)
		}
		lowerRef := strings.ToLower(ref)
		if strings.HasPrefix(lowerRef, "term_") ||
			strings.HasPrefix(lowerRef, "terminal:") ||
			strings.HasPrefix(lowerRef, "orca_session_id:") ||
			strings.HasPrefix(lowerRef, "chat_session:") {
			return nil, fmt.Errorf("%w: raw terminal or session handles cannot be linked directly: %s", ErrInvalidArgument, ref)
		}
		kind, err := NormalizeLinkKind(string(l.Kind))
		if err != nil {
			return nil, err
		}
		if kind == LinkKindPR {
			canonical, _, _, ok := ParsePRRef(ref)
			if !ok {
				return nil, fmt.Errorf("%w: invalid PR ref %q", ErrInvalidArgument, ref)
			}
			ref = canonical
		} else if kind == LinkKindWorker {
			ref = strings.TrimPrefix(ref, "dispatch:")
		} else if kind == LinkKindSchedule {
			ref = strings.TrimPrefix(ref, "automation:")
			ref = strings.TrimPrefix(ref, "schedule:")
		}
		out = append(out, LinkInput{
			Kind:     kind,
			Ref:      ref,
			Label:    strings.TrimSpace(l.Label),
			Metadata: l.Metadata,
		})
	}
	return out, nil
}

func validateAsks(asks []AskQuestion) error {
	for i, q := range asks {
		if strings.TrimSpace(q.Question) == "" {
			return fmt.Errorf("%w: ask[%d] question is empty", ErrInvalidArgument, i)
		}
		for j, opt := range q.Options {
			if strings.TrimSpace(opt.Label) == "" {
				return fmt.Errorf("%w: ask[%d].options[%d] label is empty", ErrInvalidArgument, i, j)
			}
		}
		if q.Recommended != 0 && (q.Recommended < 1 || q.Recommended > len(q.Options)) {
			return fmt.Errorf("%w: ask[%d] recommended=%d out of range 1..%d", ErrInvalidArgument, i, q.Recommended, len(q.Options))
		}
	}
	return nil
}

func isValidUrgency(u Urgency) bool {
	return u == UrgencyNormal || u == UrgencyHigh || u == UrgencyUrgent
}

func normalizeActor(a Actor) Actor {
	if strings.TrimSpace(a.Kind) == "" {
		a.Kind = "bot"
	}
	return a
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func newUID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}
