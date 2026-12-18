package groups

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	tsFormat          = "2006-01-02T15:04:05.000000000Z"
	opPrefixGroup     = "__rt:opgrp:"
	opPrefixHandedOff = "__rt:handedoff:"
	opPrefixMailed    = "__rt:mailed:"
	opPrefixMeta      = "__rt:meta:"

	groupSelectPrefix = `
		SELECT id, name, member_bot_ids_json, topic, created_at, updated_at
		FROM bot_groups`
	groupMsgSelectPrefix = `
		SELECT sequence, id, group_id, thread_id, sender_kind, sender_id,
		       body, mentions_json, payload_json, created_at
		FROM bot_group_messages`
)

var (
	// ErrGroupNotFound indicates the requested local bot group does not exist.
	ErrGroupNotFound = errors.New("bots/groups: group not found")
	// ErrGroupExists indicates the hidden group-<slug> folder is already reserved.
	ErrGroupExists = errors.New("bots/groups: group folder already exists")
	// ErrInvalidGroup indicates missing required fields or an invalid slug.
	ErrInvalidGroup = errors.New("bots/groups: invalid group configuration")
	// ErrOperationConflict indicates an operation_id was reused for a different message payload.
	ErrOperationConflict = errors.New("bots/groups: operation_id reused with conflicting payload")
	// ErrRevisionConflict indicates an optimistic revision mismatch on send or update.
	ErrRevisionConflict = errors.New("bots/groups: group revision changed")
	// ErrSpeakerNotActiveMember indicates a bot reply speaker is not an active member of the group.
	ErrSpeakerNotActiveMember = errors.New("bots/groups: speaker is not an active member of this group")
)

// Group represents a purely local multi-bot chat room (zero remote hosts).
type Group struct {
	ID             string           `json:"id"`
	Slug           string           `json:"slug"`
	Name           string           `json:"name"`
	Folder         string           `json:"folder"`
	MemberBotIDs   []string         `json:"member_bot_ids"`
	Topic          string           `json:"topic,omitempty"`
	ReplyMode      ReplyMode        `json:"reply_mode"`
	Revision       int64            `json:"revision"`
	StoppedThrough map[string]int64 `json:"stopped_through,omitempty"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
}

// CreateGroupRequest specifies fields for creating a new local bot group.
type CreateGroupRequest struct {
	Slug         string
	Name         string
	MemberBotIDs []string
	Topic        string
	ReplyMode    ReplyMode
}

// UpdateGroupRequest specifies mutable fields for an existing local bot group.
type UpdateGroupRequest struct {
	Name             *string
	MemberBotIDs     []string
	ReplaceBots      bool
	Topic            *string
	ReplyMode        *ReplyMode
	ExpectedRevision int64
}

// Message mirrors one ordered row in bot_group_messages.
type Message struct {
	Sequence   int64          `json:"sequence"`
	ID         string         `json:"id"`
	GroupID    string         `json:"group_id"`
	ThreadID   string         `json:"thread_id,omitempty"`
	SenderKind string         `json:"sender_kind"`
	SenderID   string         `json:"sender_id"`
	Body       string         `json:"body"`
	Mentions   []string       `json:"mentions,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
}

// AppendMessageRequest supplies inputs for idempotent message insertion.
type AppendMessageRequest struct {
	OperationID string
	MessageID   string
	GroupID     string
	ThreadID    string
	SenderKind  string
	SenderID    string
	Body        string
	Mentions    []string
	Payload     map[string]any
}

// PendingContext carries the bounded room context stored in bot_group_pending.
type PendingContext struct {
	ThreadID          string   `json:"thread_id,omitempty"`
	RootMessageID     string   `json:"root_message_id"`
	RootSequence      int64    `json:"root_sequence"`
	SourceMessageID   string   `json:"source_message_id"`
	SourceOperationID string   `json:"source_operation_id,omitempty"`
	RequesterBotID    string   `json:"requester_bot_id,omitempty"`
	Excerpt           string   `json:"excerpt,omitempty"`
	Hop               int      `json:"hop,omitempty"`
	ChainBotIDs       []string `json:"chain_bot_ids,omitempty"`
}

// MentionChainState summarizes persisted ancestor chain and speaker history for a RootSequence.
type MentionChainState struct {
	HasParent     bool
	ParentHop     int
	ChainBotIDs   []string
	PriorSpeakers []string
	WokenBotIDs   []string
	PriorCount    int
}

// PendingHandoff mirrors one queued turn row in bot_group_pending.
type PendingHandoff struct {
	OperationID string         `json:"operation_id"`
	GroupID     string         `json:"group_id"`
	BotID       string         `json:"bot_id"`
	Context     PendingContext `json:"context"`
	CreatedAt   time.Time      `json:"created_at"`
}

type groupFolderMeta struct {
	ID             string           `json:"id"`
	Slug           string           `json:"slug"`
	ReplyMode      ReplyMode        `json:"reply_mode"`
	Revision       int64            `json:"revision"`
	StoppedThrough map[string]int64 `json:"stopped_through,omitempty"`
}

// Store persists local bot groups, idempotent messages, pending handoffs, and
// hidden group-<slug> folders over SQLite and the local filesystem.
type Store struct {
	db         *sql.DB
	groupsRoot string
	nowFn      func() time.Time

	mu         sync.Mutex
	groupLocks map[string]*sync.Mutex
}

// NewStore constructs a local Bot Group Store backed by db and groupsRoot.
func NewStore(db *sql.DB, groupsRoot string, nowFn func() time.Time) *Store {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		db:         db,
		groupsRoot: groupsRoot,
		nowFn:      nowFn,
		groupLocks: make(map[string]*sync.Mutex),
	}
}

func (s *Store) lockGroup(groupID string) func() {
	s.mu.Lock()
	if s.groupLocks == nil {
		s.groupLocks = make(map[string]*sync.Mutex)
	}
	l := s.groupLocks[groupID]
	if l == nil {
		l = &sync.Mutex{}
		s.groupLocks[groupID] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// ReserveGroupFolder exclusively creates <groupsRoot>/group-<slug> after validating
// slug and strict path confinement under groupsRoot.
func ReserveGroupFolder(groupsRoot, slug string) (string, error) {
	if err := home.ValidateSlug(slug); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidGroup, err)
	}
	if strings.TrimSpace(groupsRoot) == "" {
		return "", fmt.Errorf("%w: groups root is required", ErrInvalidGroup)
	}
	if err := os.MkdirAll(groupsRoot, 0o700); err != nil {
		return "", err
	}
	root, err := pathguard.ResolveRootDir(groupsRoot, "groups root")
	if err != nil {
		return "", err
	}
	folder := filepath.Join(root, "group-"+slug)
	if !pathguard.IsStrictlyWithinRoot(root, folder) {
		return "", fmt.Errorf("%w: %s", pathguard.ErrTraversal, slug)
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%w: %s", ErrGroupExists, folder)
		}
		return "", err
	}
	return folder, nil
}

// CreateGroup validates inputs, reserves hidden group-<slug>, persists metadata
// and inserts the bot_groups row atomically (cleaning up on DB failure).
func (s *Store) CreateGroup(ctx context.Context, req CreateGroupRequest) (Group, error) {
	slug := strings.TrimSpace(req.Slug)
	if err := home.ValidateSlug(slug); err != nil {
		return Group{}, fmt.Errorf("%w: %v", ErrInvalidGroup, err)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = slug
	}
	members := dedupeStrings(req.MemberBotIDs)
	mode := normalizeReplyMode(req.ReplyMode)
	if mode.Kind == ReplyModeBot && !containsString(members, mode.BotID) {
		return Group{}, ErrReplyBotNotMember
	}

	folder, err := ReserveGroupFolder(s.groupsRoot, slug)
	if err != nil {
		return Group{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(folder)
		}
	}()

	now := s.nowFn().UTC()
	group := Group{
		ID:             newShortGroupID("grp"),
		Slug:           slug,
		Name:           name,
		Folder:         folder,
		MemberBotIDs:   members,
		Topic:          strings.TrimSpace(req.Topic),
		ReplyMode:      mode,
		Revision:       1,
		StoppedThrough: make(map[string]int64),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := writeGroupFolderMeta(folder, group); err != nil {
		return Group{}, err
	}

	membersRaw, _ := json.Marshal(members)
	ts := now.Format(tsFormat)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO bot_groups (id, name, member_bot_ids_json, topic, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		group.ID, group.Name, string(membersRaw), group.Topic, ts, ts,
	)
	if err != nil {
		return Group{}, err
	}
	if err := saveGroupMetaTx(ctx, tx, group, "", false, ts); err != nil {
		return Group{}, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	cleanup = false
	return group, nil
}

// GetGroup loads a local group by ID and hydrates its folder metadata and stop watermarks.
func (s *Store) GetGroup(ctx context.Context, groupID string) (Group, error) {
	row := s.db.QueryRowContext(ctx, groupSelectPrefix+` WHERE id = ?`, groupID)
	g, err := scanGroupRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, ErrGroupNotFound
	}
	if err != nil {
		return Group{}, err
	}
	s.hydrateGroupMeta(ctx, &g)
	return g, nil
}

// ListGroups returns all local groups ordered by updated_at DESC, id ASC.
func (s *Store) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := s.db.QueryContext(ctx, groupSelectPrefix+` ORDER BY updated_at DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	var out []Group
	for rows.Next() {
		g, serr := scanGroupRow(rows)
		if serr != nil {
			_ = rows.Close()
			return nil, serr
		}
		out = append(out, g)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		s.hydrateGroupMeta(ctx, &out[i])
	}
	return out, nil
}

// UpdateGroup mutates name, members, topic, or reply mode, bumping Revision.
func (s *Store) UpdateGroup(ctx context.Context, groupID string, req UpdateGroupRequest) (Group, error) {
	unlock := s.lockGroup(groupID)
	defer unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer func() { _ = tx.Rollback() }()

	g, err := scanGroupRow(tx.QueryRowContext(ctx, groupSelectPrefix+` WHERE id = ?`, groupID))
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, ErrGroupNotFound
	}
	if err != nil {
		return Group{}, err
	}
	prevMeta, hadMeta := s.hydrateGroupMetaFrom(ctx, tx, &g)
	if req.ExpectedRevision > 0 && g.Revision != req.ExpectedRevision {
		return Group{}, ErrRevisionConflict
	}
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			return Group{}, fmt.Errorf("%w: name cannot be empty", ErrInvalidGroup)
		}
		g.Name = trimmed
	}
	if req.ReplaceBots {
		g.MemberBotIDs = dedupeStrings(req.MemberBotIDs)
	}
	if req.Topic != nil {
		g.Topic = strings.TrimSpace(*req.Topic)
	}
	if req.ReplyMode != nil {
		g.ReplyMode = normalizeReplyMode(*req.ReplyMode)
	}
	if g.ReplyMode.Kind == ReplyModeBot && !containsString(g.MemberBotIDs, g.ReplyMode.BotID) {
		return Group{}, ErrReplyBotNotMember
	}
	g.Revision++
	g.UpdatedAt = s.nowFn().UTC()
	ts := g.UpdatedAt.Format(tsFormat)

	if err := saveGroupMetaTx(ctx, tx, g, prevMeta, hadMeta, ts); err != nil {
		return Group{}, err
	}
	membersRaw, _ := json.Marshal(g.MemberBotIDs)
	_, err = tx.ExecContext(ctx, `
		UPDATE bot_groups
		SET name = ?, member_bot_ids_json = ?, topic = ?, updated_at = ?
		WHERE id = ?`,
		g.Name, string(membersRaw), g.Topic, ts, g.ID,
	)
	if err != nil {
		return Group{}, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	if g.Folder != "" {
		if err := writeGroupFolderMeta(g.Folder, g); err != nil {
			return Group{}, err
		}
	}
	return g, nil
}

// DeleteGroup removes a local group from SQLite (cascading messages, operations,
// and pending handoffs) and optionally deletes its reserved group-<slug> folder.
func (s *Store) DeleteGroup(ctx context.Context, groupID string, removeFiles bool) error {
	unlock := s.lockGroup(groupID)
	defer unlock()

	g, err := s.GetGroup(ctx, groupID)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM bot_groups WHERE id = ?`, g.ID)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrGroupNotFound
	}
	if removeFiles && g.Folder != "" {
		if err := os.RemoveAll(g.Folder); err != nil {
			return err
		}
	}
	return nil
}

// AppendMessageIdempotent inserts a group message transactionally guarded by
// bot_group_operations. Replaying the same operation_id with matching group/body
// returns the original message with deduped=true; mismatched payloads fail closed.
func (s *Store) AppendMessageIdempotent(ctx context.Context, req AppendMessageRequest) (Message, bool, error) {
	if strings.TrimSpace(req.GroupID) == "" || strings.TrimSpace(req.SenderKind) == "" {
		return Message{}, false, fmt.Errorf("%w: group_id and sender_kind are required", ErrInvalidGroup)
	}
	opID := strings.TrimSpace(req.OperationID)
	if opID == "" {
		opID = newShortGroupID("gop")
	}
	msgID := strings.TrimSpace(req.MessageID)
	if msgID == "" {
		msgID = newShortGroupID("gm")
	}
	mentions := dedupeStrings(req.Mentions)
	mentionsRaw, _ := json.Marshal(mentions)
	payload := req.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		return Message{}, false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var existingGroupID, existingMsgID string
	err = tx.QueryRowContext(ctx, `
		SELECT group_id, message_id FROM bot_group_operations WHERE operation_id = ?`, opID,
	).Scan(&existingGroupID, &existingMsgID)
	if err == nil {
		existing, gerr := getMessageTx(ctx, tx, existingMsgID)
		if gerr != nil {
			return Message{}, false, gerr
		}
		if existingGroupID != req.GroupID || existing.ThreadID != req.ThreadID || existing.Body != req.Body {
			return Message{}, false, ErrOperationConflict
		}
		return existing, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Message{}, false, err
	}

	now := s.nowFn().UTC()
	ts := now.Format(tsFormat)
	res, err := tx.ExecContext(ctx, `
		INSERT INTO bot_group_messages (
			id, group_id, thread_id, sender_kind, sender_id, body, mentions_json, payload_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msgID, req.GroupID, req.ThreadID, req.SenderKind, req.SenderID,
		req.Body, string(mentionsRaw), string(payloadRaw), ts,
	)
	if err != nil {
		return Message{}, false, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return Message{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bot_group_operations (operation_id, group_id, message_id, created_at)
		VALUES (?, ?, ?, ?)`,
		opID, req.GroupID, msgID, ts,
	); err != nil {
		return Message{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, false, err
	}
	return Message{
		Sequence:   seq,
		ID:         msgID,
		GroupID:    req.GroupID,
		ThreadID:   req.ThreadID,
		SenderKind: req.SenderKind,
		SenderID:   req.SenderID,
		Body:       req.Body,
		Mentions:   mentions,
		Payload:    payload,
		CreatedAt:  now,
	}, false, nil
}

// ListMessages returns ordered timeline messages for groupID/threadID with sequence > afterSeq.
func (s *Store) ListMessages(ctx context.Context, groupID, threadID string, afterSeq int64, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, groupMsgSelectPrefix+`
		WHERE group_id = ? AND thread_id = ? AND sequence > ?
		ORDER BY sequence ASC
		LIMIT ?`, groupID, threadID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, serr := scanMessageRow(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LatestSequence returns the highest message sequence in groupID (optionally filtered by threadID).
func (s *Store) LatestSequence(ctx context.Context, groupID, threadID string) (int64, error) {
	query := `SELECT COALESCE(MAX(sequence), 0) FROM bot_group_messages WHERE group_id = ?`
	args := []any{groupID}
	if threadID != "" {
		query += ` AND thread_id = ?`
		args = append(args, threadID)
	}
	var seq int64
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&seq)
	return seq, err
}

// EnqueuePending persists a queued @mention handoff into bot_group_pending.
func (s *Store) EnqueuePending(ctx context.Context, handoff PendingHandoff) error {
	if handoff.OperationID == "" || handoff.GroupID == "" || handoff.BotID == "" {
		return fmt.Errorf("%w: pending handoff requires operation_id, group_id, and bot_id", ErrInvalidGroup)
	}
	ctxRaw, err := json.Marshal(handoff.Context)
	if err != nil {
		return err
	}
	ts := handoff.CreatedAt
	if ts.IsZero() {
		ts = s.nowFn().UTC()
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO bot_group_pending (operation_id, group_id, bot_id, context_json, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		handoff.OperationID, handoff.GroupID, handoff.BotID, string(ctxRaw), ts.UTC().Format(tsFormat),
	)
	return err
}

// ListPending returns queued pending handoffs for groupID (or all groups when groupID is empty).
func (s *Store) ListPending(ctx context.Context, groupID string) ([]PendingHandoff, error) {
	query := `
		SELECT operation_id, group_id, bot_id, context_json, created_at
		FROM bot_group_pending`
	var args []any
	if groupID != "" {
		query += ` WHERE group_id = ?`
		args = append(args, groupID)
	}
	query += ` ORDER BY created_at ASC, rowid ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingHandoff
	for rows.Next() {
		var h PendingHandoff
		var ctxRaw, createdRaw string
		if err := rows.Scan(&h.OperationID, &h.GroupID, &h.BotID, &ctxRaw, &createdRaw); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(ctxRaw), &h.Context)
		h.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
		out = append(out, h)
	}
	return out, rows.Err()
}

// DeletePending removes one delivered or canceled pending handoff row.
func (s *Store) DeletePending(ctx context.Context, operationID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM bot_group_pending WHERE operation_id = ?`, operationID)
	return err
}

func (s *Store) insertOpMarker(ctx context.Context, opID, groupID, messageID string) (sql.Result, error) {
	return s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO bot_group_operations (operation_id, group_id, message_id, created_at)
		VALUES (?, ?, ?, ?)`,
		opID, groupID, messageID, s.nowFn().UTC().Format(tsFormat),
	)
}

// RegisterPendingOpGroup persists the group ownership of a pending handoff operation_id
// so mailed deduplication can resolve group_id even after DeletePending removes the queue row.
func (s *Store) RegisterPendingOpGroup(ctx context.Context, operationID, groupID, messageID string) error {
	if s.db == nil || operationID == "" || groupID == "" {
		return nil
	}
	if messageID == "" {
		messageID = operationID
	}
	_, err := s.insertOpMarker(ctx, opPrefixGroup+operationID, groupID, messageID)
	return err
}

// RecordMailed persists a direct-mail deduplication marker for (sourceOperationID, targetBotID).
func (s *Store) RecordMailed(ctx context.Context, groupID, sourceOperationID, targetBotID string) error {
	if s.db == nil || sourceOperationID == "" || targetBotID == "" {
		return nil
	}
	if groupID == "" {
		groupID = s.resolveOpGroup(ctx, sourceOperationID)
	}
	if groupID == "" {
		return nil
	}
	_, err := s.insertOpMarker(ctx, opPrefixMailed+sourceOperationID+"\x1f"+targetBotID, groupID, targetBotID)
	return err
}

// ListMailed returns bot IDs durably recorded as already mailed for sourceOperationID.
func (s *Store) ListMailed(ctx context.Context, sourceOperationID string) ([]string, error) {
	if s.db == nil || sourceOperationID == "" {
		return nil, nil
	}
	prefix := opPrefixMailed + sourceOperationID + "\x1f"
	upper := opPrefixMailed + sourceOperationID + "\x20"
	rows, err := s.db.QueryContext(ctx, `
		SELECT operation_id, message_id
		FROM bot_group_operations
		WHERE operation_id >= ? AND operation_id < ?`,
		prefix, upper,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var opID, botID string
		if serr := rows.Scan(&opID, &botID); serr != nil {
			return nil, serr
		}
		if strings.HasPrefix(opID, prefix) && botID != "" {
			out = append(out, botID)
		}
	}
	return out, rows.Err()
}

// MarkHandedOff atomically records dedupeKey as handed off in SQLite, returning
// true if it had already been recorded prior to this call.
func (s *Store) MarkHandedOff(ctx context.Context, groupID, dedupeKey, messageID string) (bool, error) {
	if s.db == nil || groupID == "" || dedupeKey == "" {
		return false, nil
	}
	if messageID == "" {
		messageID = dedupeKey
	}
	res, err := s.insertOpMarker(ctx, opPrefixHandedOff+dedupeKey, groupID, messageID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 0, nil
}

// LoadMentionChainState inspects persisted pending contexts and bot replies under
// (groupID, rootSeq) to determine the current hop count and visited speaker chain.
func (s *Store) LoadMentionChainState(
	ctx context.Context,
	groupID string,
	rootSeq int64,
	sourceOperationID string,
) (MentionChainState, error) {
	var st MentionChainState
	if s.db == nil {
		return st, nil
	}
	if sourceOperationID != "" {
		var ctxRaw string
		err := s.db.QueryRowContext(ctx, `
			SELECT context_json FROM bot_group_pending
			WHERE operation_id = ? AND group_id = ?`,
			sourceOperationID, groupID,
		).Scan(&ctxRaw)
		if err == nil {
			var pctx PendingContext
			if json.Unmarshal([]byte(ctxRaw), &pctx) == nil {
				st.HasParent = true
				st.ParentHop = pctx.Hop
				st.ChainBotIDs = append([]string(nil), pctx.ChainBotIDs...)
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return st, err
		}
	}
	if rootSeq <= 0 {
		return st, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT sender_id, payload_json
		FROM bot_group_messages
		WHERE group_id = ? AND sender_kind = 'bot' AND sequence >= ?
		ORDER BY sequence ASC`,
		groupID, rootSeq,
	)
	if err != nil {
		return st, err
	}
	wokenSeen := make(map[string]bool)
	addWoken := func(id string) {
		if id != "" && !wokenSeen[id] {
			wokenSeen[id] = true
			st.WokenBotIDs = append(st.WokenBotIDs, id)
		}
	}
	for rows.Next() {
		var senderID, payloadRaw string
		if serr := rows.Scan(&senderID, &payloadRaw); serr != nil {
			_ = rows.Close()
			return st, serr
		}
		var doc struct {
			RootSequence int64    `json:"root_sequence"`
			Hop          int      `json:"hop"`
			ChainBotIDs  []string `json:"chain_bot_ids"`
			WokenOps     []string `json:"woken_ops"`
			WokenBotIDs  []string `json:"woken_bot_ids"`
		}
		if json.Unmarshal([]byte(payloadRaw), &doc) != nil {
			continue
		}
		if doc.RootSequence != rootSeq &&
			!(doc.RootSequence == 0 && sourceOperationID != "" && containsString(doc.WokenOps, sourceOperationID)) {
			continue
		}
		st.PriorCount++
		if senderID != "" {
			st.PriorSpeakers = append(st.PriorSpeakers, senderID)
		}
		for _, id := range doc.WokenBotIDs {
			addWoken(id)
		}
		for _, op := range doc.WokenOps {
			if idx := strings.LastIndexByte(op, ':'); idx >= 0 && idx+1 < len(op) {
				addWoken(op[idx+1:])
			}
		}
		if !st.HasParent && sourceOperationID != "" && containsString(doc.WokenOps, sourceOperationID) {
			st.HasParent = true
			st.ParentHop = doc.Hop + 1
			st.ChainBotIDs = append([]string(nil), doc.ChainBotIDs...)
		}
	}
	if err := rows.Close(); err != nil {
		return st, err
	}
	if err := rows.Err(); err != nil {
		return st, err
	}

	pRows, err := s.db.QueryContext(ctx, `
		SELECT bot_id, context_json
		FROM bot_group_pending
		WHERE group_id = ?`, groupID)
	if err != nil {
		return st, err
	}
	defer pRows.Close()
	for pRows.Next() {
		var botID, ctxRaw string
		if serr := pRows.Scan(&botID, &ctxRaw); serr != nil {
			return st, serr
		}
		var pctx PendingContext
		if json.Unmarshal([]byte(ctxRaw), &pctx) == nil && pctx.RootSequence == rootSeq {
			addWoken(botID)
		}
	}
	return st, pRows.Err()
}

func (s *Store) resolveOpGroup(ctx context.Context, operationID string) string {
	var groupID string
	if err := s.db.QueryRowContext(ctx, `
		SELECT group_id FROM bot_group_pending WHERE operation_id = ?`, operationID,
	).Scan(&groupID); err == nil && groupID != "" {
		return groupID
	}
	if err := s.db.QueryRowContext(ctx, `
		SELECT group_id FROM bot_group_operations WHERE operation_id = ?`, opPrefixGroup+operationID,
	).Scan(&groupID); err == nil && groupID != "" {
		return groupID
	}
	return ""
}

// CancelPendingForGroup deletes all queued pending handoffs for groupID (or only
// botID when non-empty) and returns the canceled handoff records.
func (s *Store) CancelPendingForGroup(ctx context.Context, groupID, botID string) ([]PendingHandoff, error) {
	all, err := s.ListPending(ctx, groupID)
	if err != nil {
		return nil, err
	}
	var canceled []PendingHandoff
	for _, h := range all {
		if botID == "" || h.BotID == botID {
			canceled = append(canceled, h)
		}
	}
	query := `DELETE FROM bot_group_pending WHERE group_id = ?`
	args := []any{groupID}
	if botID != "" {
		query += ` AND bot_id = ?`
		args = append(args, botID)
	}
	_, err = s.db.ExecContext(ctx, query, args...)
	return canceled, err
}

// AdvanceStopWatermark updates stopped-through sequence watermark(s) for groupID,
// bumps Revision, persists folder metadata, and records a durable system stop row.
func (s *Store) AdvanceStopWatermark(ctx context.Context, groupID, botID string, throughSeq int64) (Group, error) {
	unlock := s.lockGroup(groupID)
	defer unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer func() { _ = tx.Rollback() }()

	g, err := scanGroupRow(tx.QueryRowContext(ctx, groupSelectPrefix+` WHERE id = ?`, groupID))
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, ErrGroupNotFound
	}
	if err != nil {
		return Group{}, err
	}
	prevMeta, hadMeta := s.hydrateGroupMetaFrom(ctx, tx, &g)
	applyStopWatermark(&g, botID, throughSeq)
	g.Revision++
	g.UpdatedAt = s.nowFn().UTC()
	ts := g.UpdatedAt.Format(tsFormat)

	if err := saveGroupMetaTx(ctx, tx, g, prevMeta, hadMeta, ts); err != nil {
		return Group{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bot_groups SET updated_at = ? WHERE id = ?`, ts, g.ID); err != nil {
		return Group{}, err
	}
	payloadRaw, err := json.Marshal(map[string]any{
		"kind":             "stop",
		"through_sequence": throughSeq,
		"bot_id":           botID,
		"revision":         g.Revision,
	})
	if err != nil {
		return Group{}, err
	}
	msgID := newShortGroupID("gm")
	opID := newShortGroupID("gstop")
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bot_group_messages (
			id, group_id, thread_id, sender_kind, sender_id, body, mentions_json, payload_json, created_at
		) VALUES (?, ?, '', 'system', 'owner', ?, '[]', ?, ?)`,
		msgID, g.ID, fmt.Sprintf("Stopped group through sequence %d", throughSeq), string(payloadRaw), ts,
	); err != nil {
		return Group{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bot_group_operations (operation_id, group_id, message_id, created_at)
		VALUES (?, ?, ?, ?)`,
		opID, g.ID, msgID, ts,
	); err != nil {
		return Group{}, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	if g.Folder != "" {
		if err := writeGroupFolderMeta(g.Folder, g); err != nil {
			return Group{}, err
		}
	}
	return g, nil
}

type groupQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) hydrateGroupMeta(ctx context.Context, g *Group) {
	s.hydrateGroupMetaFrom(ctx, s.db, g)
}

func (s *Store) hydrateGroupMetaFrom(ctx context.Context, q groupQuerier, g *Group) (string, bool) {
	if g.StoppedThrough == nil {
		g.StoppedThrough = make(map[string]int64)
	}
	g.ReplyMode = normalizeReplyMode(g.ReplyMode)
	if g.Revision < 1 {
		g.Revision = 1
	}

	var prevMetaRaw string
	var hadMeta bool
	var dbMeta groupFolderMeta
	var rawMeta string
	if err := q.QueryRowContext(ctx, `
		SELECT message_id FROM bot_group_operations WHERE operation_id = ?`, opPrefixMeta+g.ID,
	).Scan(&rawMeta); err == nil {
		prevMetaRaw = rawMeta
		hadMeta = true
		if json.Unmarshal([]byte(rawMeta), &dbMeta) == nil && dbMeta.ID == g.ID {
			g.Slug = dbMeta.Slug
			g.ReplyMode = normalizeReplyMode(dbMeta.ReplyMode)
			if dbMeta.Revision > g.Revision {
				g.Revision = dbMeta.Revision
			}
			for k, v := range dbMeta.StoppedThrough {
				if v > g.StoppedThrough[k] {
					g.StoppedThrough[k] = v
				}
			}
		}
	}

	if s.groupsRoot != "" {
		if g.Slug != "" {
			candidate := filepath.Join(s.groupsRoot, "group-"+g.Slug)
			if st, serr := os.Stat(candidate); serr == nil && st.IsDir() {
				g.Folder = candidate
			}
		}
		if g.Folder == "" || !hadMeta {
			if entries, err := os.ReadDir(s.groupsRoot); err == nil {
				for _, e := range entries {
					if !e.IsDir() || !strings.HasPrefix(e.Name(), "group-") {
						continue
					}
					folder := filepath.Join(s.groupsRoot, e.Name())
					raw, rerr := os.ReadFile(filepath.Join(folder, "group.json"))
					if rerr != nil {
						continue
					}
					var meta groupFolderMeta
					if json.Unmarshal(raw, &meta) == nil && meta.ID == g.ID {
						g.Folder = folder
						if g.Slug == "" {
							g.Slug = meta.Slug
						}
						if !hadMeta || meta.Revision > g.Revision {
							g.ReplyMode = normalizeReplyMode(meta.ReplyMode)
							if meta.Revision > g.Revision {
								g.Revision = meta.Revision
							}
						}
						for k, v := range meta.StoppedThrough {
							if v > g.StoppedThrough[k] {
								g.StoppedThrough[k] = v
							}
						}
						break
					}
				}
			}
		}
	}

	rows, err := q.QueryContext(ctx, `
		SELECT payload_json FROM bot_group_messages
		WHERE group_id = ? AND sender_kind = 'system'
		ORDER BY sequence ASC`, g.ID)
	if err != nil {
		return prevMetaRaw, hadMeta
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			continue
		}
		var doc struct {
			Kind            string `json:"kind"`
			ThroughSequence int64  `json:"through_sequence"`
			BotID           string `json:"bot_id"`
			Revision        int64  `json:"revision"`
		}
		if json.Unmarshal([]byte(raw), &doc) != nil || doc.Kind != "stop" {
			continue
		}
		if doc.Revision > g.Revision {
			g.Revision = doc.Revision
		}
		applyStopWatermark(g, doc.BotID, doc.ThroughSequence)
	}
	return prevMetaRaw, hadMeta
}

func saveGroupMetaTx(ctx context.Context, tx *sql.Tx, g Group, prevMetaRaw string, hadMeta bool, ts string) error {
	meta := groupFolderMeta{
		ID:             g.ID,
		Slug:           g.Slug,
		ReplyMode:      normalizeReplyMode(g.ReplyMode),
		Revision:       g.Revision,
		StoppedThrough: g.StoppedThrough,
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	opID := opPrefixMeta + g.ID
	if hadMeta {
		res, uerr := tx.ExecContext(ctx, `
			UPDATE bot_group_operations
			SET message_id = ?, created_at = ?
			WHERE operation_id = ? AND message_id = ?`,
			string(raw), ts, opID, prevMetaRaw,
		)
		if uerr != nil {
			return uerr
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrRevisionConflict
		}
		return nil
	}
	res, ierr := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO bot_group_operations (operation_id, group_id, message_id, created_at)
		VALUES (?, ?, ?, ?)`,
		opID, g.ID, string(raw), ts,
	)
	if ierr != nil {
		return ierr
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrRevisionConflict
	}
	return nil
}

func applyStopWatermark(g *Group, botID string, throughSeq int64) {
	if g.StoppedThrough == nil {
		g.StoppedThrough = make(map[string]int64)
	}
	targets := g.MemberBotIDs
	if botID != "" {
		targets = []string{botID}
	}
	for _, id := range targets {
		if throughSeq > g.StoppedThrough[id] {
			g.StoppedThrough[id] = throughSeq
		}
	}
}

func writeGroupFolderMeta(folder string, g Group) error {
	meta := groupFolderMeta{
		ID:             g.ID,
		Slug:           g.Slug,
		ReplyMode:      normalizeReplyMode(g.ReplyMode),
		Revision:       g.Revision,
		StoppedThrough: g.StoppedThrough,
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return pathguard.WriteFileAtomic(filepath.Join(folder, "group.json"), raw, 0o600)
}

func normalizeReplyMode(mode ReplyMode) ReplyMode {
	switch mode.Kind {
	case ReplyModeBot:
		return ReplyMode{Kind: ReplyModeBot, BotID: strings.TrimSpace(mode.BotID)}
	case ReplyModeAll:
		return ReplyMode{Kind: ReplyModeAll}
	default:
		return ReplyMode{Kind: ReplyModeMention}
	}
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

type groupRowScanner interface {
	Scan(dest ...any) error
}

func scanGroupRow(s groupRowScanner) (Group, error) {
	var g Group
	var membersRaw, createdRaw, updatedRaw string
	if err := s.Scan(&g.ID, &g.Name, &membersRaw, &g.Topic, &createdRaw, &updatedRaw); err != nil {
		return Group{}, err
	}
	_ = json.Unmarshal([]byte(membersRaw), &g.MemberBotIDs)
	if g.MemberBotIDs == nil {
		g.MemberBotIDs = []string{}
	}
	g.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	g.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	return g, nil
}

func scanMessageRow(s groupRowScanner) (Message, error) {
	var m Message
	var mentionsRaw, payloadRaw, createdRaw string
	if err := s.Scan(
		&m.Sequence, &m.ID, &m.GroupID, &m.ThreadID, &m.SenderKind, &m.SenderID,
		&m.Body, &mentionsRaw, &payloadRaw, &createdRaw,
	); err != nil {
		return Message{}, err
	}
	_ = json.Unmarshal([]byte(mentionsRaw), &m.Mentions)
	_ = json.Unmarshal([]byte(payloadRaw), &m.Payload)
	m.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	return m, nil
}

func getMessageTx(ctx context.Context, tx *sql.Tx, msgID string) (Message, error) {
	row := tx.QueryRowContext(ctx, groupMsgSelectPrefix+` WHERE id = ?`, msgID)
	return scanMessageRow(row)
}

func newShortGroupID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

func sortedBotIDs(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
