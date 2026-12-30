package channels

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

const (
	surfaceSelectCols = `surface_id, channel_id, source_kind, source_id, external_thread_id,
		external_ref_json, title, status, revision, last_hash,
		min_interval_ms, paused, last_pushed_at, last_alert_at, created_at, updated_at`
	chatBindingSelectCols = `channel_id, external_thread_id, chat_session_id, workspace_id,
		sender_id, metadata_json, created_at, updated_at`
)

var (
	ErrNotFound   = errors.New("channels: record not found")
	errStoreDBNil = errors.New("channels: store db is nil")
)

// SurfaceRecord represents a persisted channel_surfaces row.
type SurfaceRecord struct {
	SurfaceID        string
	ChannelID        string
	SourceKind       string
	SourceID         string
	ExternalThreadID string
	ExternalRef      json.RawMessage
	Title            string
	Status           channelv1.SurfaceStatus
	Revision         int64
	LastHash         string
	MinIntervalMs    int
	Paused           bool
	LastPushedAt     time.Time
	LastAlertAt      time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ChatBinding maps a remote channel thread to a local NeoWarp chat session.
type ChatBinding struct {
	ChannelID        string
	ExternalThreadID string
	ChatSessionID    string
	WorkspaceID      string
	SenderID         string
	Metadata         json.RawMessage
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ActiveReplyMeta tracks an in-flight streaming chat reply card for crash recovery.
type ActiveReplyMeta struct {
	ReplyID     string          `json:"reply_id"`
	SessionID   string          `json:"session_id,omitempty"`
	ExternalRef json.RawMessage `json:"external_ref,omitempty"`
	OwnerPID    int             `json:"owner_pid,omitempty"`
	StartedAt   string          `json:"started_at,omitempty"`
}

// ParseActiveReplyMeta extracts active_reply metadata from channel_chat_bindings.metadata_json.
func ParseActiveReplyMeta(raw json.RawMessage) *ActiveReplyMeta {
	if len(raw) == 0 {
		return nil
	}
	var env struct {
		ActiveReply *ActiveReplyMeta `json:"active_reply,omitempty"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.ActiveReply == nil {
		return nil
	}
	env.ActiveReply.ReplyID = strings.TrimSpace(env.ActiveReply.ReplyID)
	env.ActiveReply.SessionID = strings.TrimSpace(env.ActiveReply.SessionID)
	if env.ActiveReply.ReplyID == "" {
		return nil
	}
	return env.ActiveReply
}

// Store persists platform-agnostic channel surfaces, chat bindings, and event dedup records.
type Store struct {
	db     *sql.DB
	now    func() time.Time
	metaMu sync.Mutex
}

// NewStore creates a channel SQLite Store backed by an externally managed *sql.DB.
func NewStore(db *sql.DB) *Store {
	return &Store{
		db:  db,
		now: defaultClock(nil),
	}
}

// UpsertSurface inserts or updates a channel_surfaces record.
func (s *Store) UpsertSurface(ctx context.Context, rec SurfaceRecord) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	if strings.TrimSpace(rec.SurfaceID) == "" || strings.TrimSpace(rec.ChannelID) == "" {
		return errors.New("channels: surface_id and channel_id are required")
	}
	now := s.now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	sourceKind := normalizeSourceKind(rec.SourceKind)
	status := rec.Status
	if !status.Valid() {
		status = channelv1.StatusRunning
	}
	refJSON := normalizeJSONObject(rec.ExternalRef)
	minMs := max(rec.MinIntervalMs, 0)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO channel_surfaces (
			`+surfaceSelectCols+`
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(surface_id) DO UPDATE SET
			channel_id = excluded.channel_id,
			source_kind = excluded.source_kind,
			source_id = excluded.source_id,
			external_thread_id = excluded.external_thread_id,
			external_ref_json = excluded.external_ref_json,
			title = excluded.title,
			status = excluded.status,
			revision = excluded.revision,
			last_hash = excluded.last_hash,
			min_interval_ms = excluded.min_interval_ms,
			paused = excluded.paused,
			last_pushed_at = excluded.last_pushed_at,
			last_alert_at = excluded.last_alert_at,
			updated_at = excluded.updated_at`,
		rec.SurfaceID, strings.ToLower(strings.TrimSpace(rec.ChannelID)), sourceKind, rec.SourceID,
		rec.ExternalThreadID, refJSON, rec.Title, string(status), rec.Revision, rec.LastHash,
		minMs, boolToInt(rec.Paused), formatOptionalTime(rec.LastPushedAt), formatOptionalTime(rec.LastAlertAt),
		formatTime(rec.CreatedAt), formatTime(rec.UpdatedAt),
	)
	return err
}

// GetSurface fetches one channel_surfaces row by surfaceID.
func (s *Store) GetSurface(ctx context.Context, surfaceID string) (SurfaceRecord, error) {
	if s == nil || s.db == nil {
		return SurfaceRecord{}, errStoreDBNil
	}
	row := s.db.QueryRowContext(ctx, "SELECT "+surfaceSelectCols+" FROM channel_surfaces WHERE surface_id = ?", surfaceID)
	rec, err := scanSurfaceRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SurfaceRecord{}, ErrNotFound
	}
	return rec, err
}

// ListSurfaces lists all channel_surfaces rows, optionally filtered by channelID.
func (s *Store) ListSurfaces(ctx context.Context, channelID string) ([]SurfaceRecord, error) {
	if s == nil || s.db == nil {
		return nil, errStoreDBNil
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	query := "SELECT " + surfaceSelectCols + " FROM channel_surfaces"
	var args []any
	if cid != "" {
		query += " WHERE channel_id = ?"
		args = append(args, cid)
	}
	query += " ORDER BY updated_at DESC, surface_id ASC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SurfaceRecord
	for rows.Next() {
		rec, serr := scanSurfaceRow(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// UpdateSurfaceDelivery atomically updates opaque external_ref_json, hash, revision, and status.
func (s *Store) UpdateSurfaceDelivery(
	ctx context.Context,
	surfaceID string,
	ref json.RawMessage,
	title string,
	status channelv1.SurfaceStatus,
	revision int64,
	hash string,
	pushedAt time.Time,
) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	if !status.Valid() {
		status = channelv1.StatusRunning
	}
	now := s.now().UTC()
	if pushedAt.IsZero() {
		pushedAt = now
	}
	return s.execRequireAffected(ctx, `
		UPDATE channel_surfaces
		SET external_ref_json = ?,
		    title = CASE WHEN ? <> '' THEN ? ELSE title END,
		    status = ?,
		    revision = ?,
		    last_hash = ?,
		    last_pushed_at = ?,
		    updated_at = ?
		WHERE surface_id = ?`,
		normalizeJSONObject(ref), title, title, string(status), revision, hash,
		formatTime(pushedAt), formatTime(now), surfaceID,
	)
}

// UpdateSurfacePaused sets the paused flag for a persisted surface.
func (s *Store) UpdateSurfacePaused(ctx context.Context, surfaceID string, paused bool) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	return s.execRequireAffected(ctx, `
		UPDATE channel_surfaces SET paused = ?, updated_at = ? WHERE surface_id = ?`,
		boolToInt(paused), formatTime(s.now().UTC()), surfaceID,
	)
}

// UpdateSurfaceAlertAt records the timestamp of the most recent alert emitted for surfaceID.
func (s *Store) UpdateSurfaceAlertAt(ctx context.Context, surfaceID string, alertAt time.Time) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	now := s.now().UTC()
	if alertAt.IsZero() {
		alertAt = now
	}
	return s.execRequireAffected(ctx, `
		UPDATE channel_surfaces SET last_alert_at = ?, updated_at = ? WHERE surface_id = ?`,
		formatTime(alertAt), formatTime(now), surfaceID,
	)
}

// DeleteSurface deletes a channel_surfaces row by surfaceID.
func (s *Store) DeleteSurface(ctx context.Context, surfaceID string) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM channel_surfaces WHERE surface_id = ?`, surfaceID)
	return err
}

// UpsertChatBinding inserts or updates a channel_chat_bindings mapping.
func (s *Store) UpsertChatBinding(ctx context.Context, b ChatBinding) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	cid := strings.ToLower(strings.TrimSpace(b.ChannelID))
	tid := strings.TrimSpace(b.ExternalThreadID)
	if cid == "" || tid == "" {
		return errors.New("channels: channel_id and external_thread_id are required")
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()

	metaRaw := b.Metadata
	if ParseActiveReplyMeta(metaRaw) == nil {
		if prev, err := s.GetChatBinding(ctx, cid, tid); err == nil {
			if active := ParseActiveReplyMeta(prev.Metadata); active != nil {
				metaRaw = mergeChatBindingMeta(metaRaw, func(m map[string]any) {
					m["active_reply"] = active
				})
			}
		}
	}

	now := s.now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO channel_chat_bindings (
			`+chatBindingSelectCols+`
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, external_thread_id) DO UPDATE SET
			chat_session_id = excluded.chat_session_id,
			workspace_id = excluded.workspace_id,
			sender_id = excluded.sender_id,
			metadata_json = excluded.metadata_json,
			updated_at = excluded.updated_at`,
		cid, tid, b.ChatSessionID, b.WorkspaceID, b.SenderID,
		normalizeJSONObject(metaRaw), formatTime(b.CreatedAt), formatTime(b.UpdatedAt),
	)
	return err
}

// SaveActiveReply records an in-flight reply card reference in channel_chat_bindings.metadata_json.
func (s *Store) SaveActiveReply(ctx context.Context, channelID, externalThreadID string, active *ActiveReplyMeta) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	tid := strings.TrimSpace(externalThreadID)
	if cid == "" || tid == "" {
		return nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	prev, err := s.GetChatBinding(ctx, cid, tid)
	if errors.Is(err, ErrNotFound) {
		if active == nil {
			return nil
		}
		now := s.now().UTC()
		meta := mergeChatBindingMeta(nil, func(m map[string]any) {
			m["active_reply"] = active
		})
		_, ierr := s.db.ExecContext(ctx, `
			INSERT INTO channel_chat_bindings (
				`+chatBindingSelectCols+`
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			cid, tid, strings.TrimSpace(active.SessionID), "", "",
			normalizeJSONObject(meta), formatTime(now), formatTime(now),
		)
		return ierr
	}
	if err != nil {
		return err
	}
	nextMeta := mergeChatBindingMeta(prev.Metadata, func(m map[string]any) {
		if active == nil {
			delete(m, "active_reply")
			return
		}
		m["active_reply"] = active
	})
	return s.updateChatBindingMetaLocked(ctx, cid, tid, nextMeta)
}

// ClearActiveReplyIfMatch removes active_reply when replyID is empty or matches the stored reply_id.
func (s *Store) ClearActiveReplyIfMatch(ctx context.Context, channelID, externalThreadID, replyID string) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	tid := strings.TrimSpace(externalThreadID)
	if cid == "" || tid == "" {
		return nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	prev, err := s.GetChatBinding(ctx, cid, tid)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	cur := ParseActiveReplyMeta(prev.Metadata)
	if cur == nil {
		return nil
	}
	want := strings.TrimSpace(replyID)
	if want != "" && cur.ReplyID != want {
		return nil
	}
	nextMeta := mergeChatBindingMeta(prev.Metadata, func(m map[string]any) {
		delete(m, "active_reply")
	})
	return s.updateChatBindingMetaLocked(ctx, cid, tid, nextMeta)
}

func (s *Store) updateChatBindingMetaLocked(ctx context.Context, cid, tid string, nextMeta json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE channel_chat_bindings SET metadata_json = ?, updated_at = ?
		WHERE channel_id = ? AND external_thread_id = ?`,
		normalizeJSONObject(nextMeta), formatTime(s.now().UTC()), cid, tid,
	)
	return err
}

// GetChatBinding loads the binding for (channelID, externalThreadID).
func (s *Store) GetChatBinding(ctx context.Context, channelID, externalThreadID string) (ChatBinding, error) {
	if s == nil || s.db == nil {
		return ChatBinding{}, errStoreDBNil
	}
	row := s.db.QueryRowContext(ctx,
		"SELECT "+chatBindingSelectCols+" FROM channel_chat_bindings WHERE channel_id = ? AND external_thread_id = ?",
		strings.ToLower(strings.TrimSpace(channelID)), strings.TrimSpace(externalThreadID),
	)
	b, err := scanChatBindingRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatBinding{}, ErrNotFound
	}
	return b, err
}

// ListChatBindings returns all chat bindings, optionally filtered by channelID.
func (s *Store) ListChatBindings(ctx context.Context, channelID string) ([]ChatBinding, error) {
	if s == nil || s.db == nil {
		return nil, errStoreDBNil
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	query := "SELECT " + chatBindingSelectCols + " FROM channel_chat_bindings"
	var args []any
	if cid != "" {
		query += " WHERE channel_id = ?"
		args = append(args, cid)
	}
	query += " ORDER BY updated_at DESC, channel_id ASC, external_thread_id ASC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatBinding
	for rows.Next() {
		b, serr := scanChatBindingRow(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteChatBinding removes one channel_chat_bindings row.
func (s *Store) DeleteChatBinding(ctx context.Context, channelID, externalThreadID string) error {
	if s == nil || s.db == nil {
		return errStoreDBNil
	}
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM channel_chat_bindings WHERE channel_id = ? AND external_thread_id = ?`,
		strings.ToLower(strings.TrimSpace(channelID)), strings.TrimSpace(externalThreadID),
	)
	return err
}

// RecordEventIfNew atomically records (channelID, eventID) and returns true only on first sight.
func (s *Store) RecordEventIfNew(ctx context.Context, channelID, eventID, kind string, ttl time.Duration) (bool, error) {
	if s == nil || s.db == nil {
		return false, errStoreDBNil
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	eid := strings.TrimSpace(eventID)
	if cid == "" || eid == "" {
		return true, nil
	}
	if kind != "action" {
		kind = "message"
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := s.now().UTC()
	exp := now.Add(ttl)
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO channel_event_dedup (channel_id, event_id, kind, received_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`,
		cid, eid, kind, formatTime(now), formatTime(exp),
	)
	if err != nil {
		return false, fmt.Errorf("channels: record dedup event: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// PurgeExpiredEvents deletes expired rows from channel_event_dedup.
func (s *Store) PurgeExpiredEvents(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errStoreDBNil
	}
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM channel_event_dedup WHERE expires_at <= ?`, formatTime(s.now().UTC()),
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Store) execRequireAffected(ctx context.Context, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSurfaceRow(row rowScanner) (SurfaceRecord, error) {
	var (
		rec        SurfaceRecord
		refStr     string
		statusStr  string
		pausedInt  int
		pushedStr  string
		alertStr   string
		createdStr string
		updatedStr string
	)
	err := row.Scan(
		&rec.SurfaceID, &rec.ChannelID, &rec.SourceKind, &rec.SourceID, &rec.ExternalThreadID,
		&refStr, &rec.Title, &statusStr, &rec.Revision, &rec.LastHash,
		&rec.MinIntervalMs, &pausedInt, &pushedStr, &alertStr, &createdStr, &updatedStr,
	)
	if err != nil {
		return SurfaceRecord{}, err
	}
	rec.ExternalRef = json.RawMessage(refStr)
	rec.Status = channelv1.SurfaceStatus(statusStr)
	rec.Paused = pausedInt != 0
	rec.LastPushedAt = parseOptionalTime(pushedStr)
	rec.LastAlertAt = parseOptionalTime(alertStr)
	rec.CreatedAt = parseOptionalTime(createdStr)
	rec.UpdatedAt = parseOptionalTime(updatedStr)
	return rec, nil
}

func scanChatBindingRow(row rowScanner) (ChatBinding, error) {
	var (
		b       ChatBinding
		metaStr string
		cStr    string
		uStr    string
	)
	if err := row.Scan(
		&b.ChannelID, &b.ExternalThreadID, &b.ChatSessionID, &b.WorkspaceID,
		&b.SenderID, &metaStr, &cStr, &uStr,
	); err != nil {
		return ChatBinding{}, err
	}
	b.Metadata = json.RawMessage(metaStr)
	b.CreatedAt = parseOptionalTime(cStr)
	b.UpdatedAt = parseOptionalTime(uStr)
	return b, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func normalizeSourceKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "widget":
		return "widget"
	case "custom", "adhoc":
		return "custom"
	default:
		return "board"
	}
}

func normalizeJSONObject(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "{}"
	}
	return string(trimmed)
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return formatTime(t)
}

func parseOptionalTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}
