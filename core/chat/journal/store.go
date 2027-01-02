package journal

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var ErrStaleEpoch = errors.New("journal: stale epoch")

// Store provides serialized single-writer SQLite persistence and single-tx
// history pagination over the v2 chat journal schema.
type Store struct {
	writer       *sql.DB
	reader       *sql.DB
	nowFn        func() time.Time
	mu           sync.Mutex
	hookMu       sync.RWMutex
	beforeUpsert func(sessionID string)
}

type StoreOptions struct {
	Writer *sql.DB
	Reader *sql.DB
	Now    func() time.Time
}

func NewStore(opts StoreOptions) (*Store, error) {
	if opts.Writer == nil {
		return nil, fmt.Errorf("%w: writer db is required", ErrInvalidArgument)
	}
	reader := opts.Reader
	if reader == nil {
		reader = opts.Writer
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		writer: opts.Writer,
		reader: reader,
		nowFn:  nowFn,
	}, nil
}

// SetBeforeUpsertHook registers a callback invoked outside Store locks before
// UpsertItem persists a lifecycle or approval item for a session.
func (s *Store) SetBeforeUpsertHook(fn func(sessionID string)) {
	s.hookMu.Lock()
	s.beforeUpsert = fn
	s.hookMu.Unlock()
}

func needsStreamFlushBeforeUpsert(item Item) bool {
	switch item.Kind {
	case ItemKindApproval, ItemKindQuestion, ItemKindTurn, ItemKindStatus:
		return true
	}
	return item.LifecycleState != "" && item.LifecycleState != "running"
}

func (s *Store) withWriteTx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// CreateSession inserts a chat_sessions row and initializes its chat_state row.
func (s *Store) CreateSession(ctx context.Context, sess Session, initialEpoch string) error {
	if strings.TrimSpace(sess.ID) == "" || strings.TrimSpace(sess.WorkspaceDir) == "" ||
		strings.TrimSpace(sess.ProviderKind) == "" {
		return fmt.Errorf("%w: session id, workspace_dir, and provider_kind are required", ErrInvalidArgument)
	}
	now := s.nowFn()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = sess.CreatedAt
	}
	if sess.ClaimStatus == "" {
		sess.ClaimStatus = "idle"
	}
	sess.WorkspaceID = strings.TrimSpace(sess.WorkspaceID)
	sess.EnvID = strings.TrimSpace(sess.EnvID)
	if sess.EnvID == "" {
		sess.EnvID = "local"
	}

	perm := normalizeInitialPermission(sess.ProviderKind, sess.PermissionMode)

	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_sessions (
				id, workspace_id, env_id, workspace_dir, provider_kind, provider_session_id,
				adopted_native_id, account_home, runtime_fence, claim_status, owner_pid,
				owner_started_at, lease_expires_at, forked_from_session_id, forked_through_item_id,
				provider_handoff_json, title, created_at, updated_at, closed_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sess.ID, sess.WorkspaceID, sess.EnvID, sess.WorkspaceDir, sess.ProviderKind,
			sess.ProviderSessionID, sess.AdoptedNativeID, sess.AccountHome, sess.RuntimeFence,
			sess.ClaimStatus, sess.OwnerPID, sess.OwnerStartedAt, sess.LeaseExpiresAt,
			NullableText(sess.ForkedFromSessionID), sess.ForkedThroughItemID,
			sess.ProviderHandoffJSON, sess.Title, FormatTime(sess.CreatedAt), FormatTime(sess.UpdatedAt),
			nullableTime(sess.ClosedAt),
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO chat_state (session_id, epoch, permission_mode, last_activity_at) VALUES (?, ?, ?, ?)`,
			sess.ID, initialEpoch, perm, FormatTime(sess.UpdatedAt),
		)
		return err
	})
}

func normalizeInitialPermission(providerKind, requested string) string {
	if strings.EqualFold(strings.TrimSpace(providerKind), "pi") {
		return "full-access"
	}
	switch strings.TrimSpace(requested) {
	case "ask", "accept-edits", "auto", "full-access", "own":
		return strings.TrimSpace(requested)
	default:
		return "ask"
	}
}

func (s *Store) GetSession(ctx context.Context, sessionID string) (Session, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, workspace_id, env_id, workspace_dir, provider_kind, provider_session_id,
		       adopted_native_id, account_home, runtime_fence, claim_status, owner_pid,
		       owner_started_at, lease_expires_at, forked_from_session_id, forked_through_item_id,
		       provider_handoff_json, title, created_at, updated_at, closed_at
		FROM chat_sessions WHERE id = ?`, sessionID)
	var out Session
	var forkedFrom, closedAt sql.NullString
	var createdRaw, updatedRaw string
	err := row.Scan(
		&out.ID, &out.WorkspaceID, &out.EnvID, &out.WorkspaceDir, &out.ProviderKind,
		&out.ProviderSessionID, &out.AdoptedNativeID, &out.AccountHome, &out.RuntimeFence,
		&out.ClaimStatus, &out.OwnerPID, &out.OwnerStartedAt, &out.LeaseExpiresAt,
		&forkedFrom, &out.ForkedThroughItemID, &out.ProviderHandoffJSON, &out.Title,
		&createdRaw, &updatedRaw, &closedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	out.ForkedFromSessionID = forkedFrom.String
	out.CreatedAt = ParseTime(createdRaw)
	out.UpdatedAt = ParseTime(updatedRaw)
	if closedAt.Valid && closedAt.String != "" {
		t := ParseTime(closedAt.String)
		out.ClosedAt = &t
	}
	return out, nil
}

func (s *Store) GetState(ctx context.Context, sessionID string) (State, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT session_id, epoch, last_sequence, retained_sequence, highest_fence,
		       context_boundary, queue_revision, queue_pause_json, active_turn_item_id,
		       interaction_mode, permission_mode, thread_goal_json, context_usage_json,
		       last_activity_at
		FROM chat_state WHERE session_id = ?`, sessionID)
	var st State
	err := row.Scan(
		&st.SessionID, &st.Epoch, &st.LastSequence, &st.RetainedSequence, &st.HighestFence,
		&st.ContextBoundary, &st.QueueRevision, &st.QueuePauseJSON, &st.ActiveTurnItemID,
		&st.InteractionMode, &st.PermissionMode, &st.ThreadGoalJSON, &st.ContextUsageJSON,
		&st.LastActivityAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return State{}, ErrNotFound
	}
	return st, err
}

func (s *Store) GetSessionAndState(ctx context.Context, sessionID string) (Session, State, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT s.id, s.workspace_id, s.env_id, s.workspace_dir, s.provider_kind, s.provider_session_id,
		       s.adopted_native_id, s.account_home, s.runtime_fence, s.claim_status, s.owner_pid,
		       s.owner_started_at, s.lease_expires_at, s.forked_from_session_id, s.forked_through_item_id,
		       s.provider_handoff_json, s.title, s.created_at, s.updated_at, s.closed_at,
		       st.session_id, st.epoch, st.last_sequence, st.retained_sequence, st.highest_fence,
		       st.context_boundary, st.queue_revision, st.queue_pause_json, st.active_turn_item_id,
		       st.interaction_mode, st.permission_mode, st.thread_goal_json, st.context_usage_json,
		       st.last_activity_at
		FROM chat_sessions s
		JOIN chat_state st ON st.session_id = s.id
		WHERE s.id = ?`, sessionID)
	var out Session
	var st State
	var forkedFrom, closedAt sql.NullString
	var createdRaw, updatedRaw string
	err := row.Scan(
		&out.ID, &out.WorkspaceID, &out.EnvID, &out.WorkspaceDir, &out.ProviderKind,
		&out.ProviderSessionID, &out.AdoptedNativeID, &out.AccountHome, &out.RuntimeFence,
		&out.ClaimStatus, &out.OwnerPID, &out.OwnerStartedAt, &out.LeaseExpiresAt,
		&forkedFrom, &out.ForkedThroughItemID, &out.ProviderHandoffJSON, &out.Title,
		&createdRaw, &updatedRaw, &closedAt,
		&st.SessionID, &st.Epoch, &st.LastSequence, &st.RetainedSequence, &st.HighestFence,
		&st.ContextBoundary, &st.QueueRevision, &st.QueuePauseJSON, &st.ActiveTurnItemID,
		&st.InteractionMode, &st.PermissionMode, &st.ThreadGoalJSON, &st.ContextUsageJSON,
		&st.LastActivityAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, State{}, ErrNotFound
	}
	if err != nil {
		return Session{}, State{}, err
	}
	out.ForkedFromSessionID = forkedFrom.String
	out.CreatedAt = ParseTime(createdRaw)
	out.UpdatedAt = ParseTime(updatedRaw)
	if closedAt.Valid && closedAt.String != "" {
		t := ParseTime(closedAt.String)
		out.ClosedAt = &t
	}
	return out, st, nil
}

// RecordCommandReceipt inserts or returns an idempotent receipt; returns
// ErrReceiptConflict if (operation_id, caller_key) exists with a different method/fingerprint.
func (s *Store) RecordCommandReceipt(ctx context.Context, rec CommandReceipt) (CommandReceipt, bool, error) {
	if rec.OperationID == "" || rec.CallerKey == "" || rec.SessionID == "" ||
		rec.Method == "" || rec.Fingerprint == "" {
		return CommandReceipt{}, false, fmt.Errorf("%w: incomplete command receipt", ErrInvalidArgument)
	}
	if rec.AcceptedAt.IsZero() {
		rec.AcceptedAt = s.nowFn()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return CommandReceipt{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO chat_command_receipts (
			operation_id, caller_key, session_id, method, fingerprint,
			status, result_json, rejection_json, accepted_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.OperationID, rec.CallerKey, rec.SessionID, rec.Method, rec.Fingerprint,
		rec.Status, NullableText(rec.ResultJSON), NullableText(rec.RejectionJSON),
		FormatTime(rec.AcceptedAt),
	)
	if err != nil {
		return CommandReceipt{}, false, err
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		if err := tx.Commit(); err != nil {
			return CommandReceipt{}, false, err
		}
		return rec, true, nil
	}

	existing, err := queryReceipt(ctx, tx, rec.OperationID, rec.CallerKey)
	if err != nil {
		return CommandReceipt{}, false, err
	}
	if existing.SessionID != rec.SessionID || existing.Method != rec.Method ||
		existing.Fingerprint != rec.Fingerprint {
		return existing, false, ErrReceiptConflict
	}
	return existing, false, nil
}

func (s *Store) GetCommandReceipt(ctx context.Context, operationID, callerKey string) (CommandReceipt, error) {
	return queryReceipt(ctx, s.reader, operationID, callerKey)
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func queryReceipt(ctx context.Context, q queryRower, operationID, callerKey string) (CommandReceipt, error) {
	row := q.QueryRowContext(ctx, `
		SELECT operation_id, caller_key, session_id, method, fingerprint,
		       status, result_json, rejection_json, accepted_at
		FROM chat_command_receipts WHERE operation_id = ? AND caller_key = ?`,
		operationID, callerKey,
	)
	var out CommandReceipt
	var resJSON, rejJSON sql.NullString
	var acceptedRaw string
	err := row.Scan(
		&out.OperationID, &out.CallerKey, &out.SessionID, &out.Method, &out.Fingerprint,
		&out.Status, &resJSON, &rejJSON, &acceptedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return CommandReceipt{}, ErrNotFound
	}
	if err != nil {
		return CommandReceipt{}, err
	}
	out.ResultJSON = resJSON.String
	out.RejectionJSON = rejJSON.String
	out.AcceptedAt = ParseTime(acceptedRaw)
	return out, nil
}

// UpsertItem writes or updates a chat_items row and advances chat_state.last_sequence
// atomically within a single write transaction.
func (s *Store) UpsertItem(ctx context.Context, item Item) error {
	if item.SessionID == "" || item.Epoch == "" || item.ItemID == "" || item.PayloadJSON == "" {
		return fmt.Errorf("%w: session_id, epoch, item_id, and payload_json are required", ErrInvalidArgument)
	}
	now := s.nowFn()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = now
	}
	if item.Revision <= 0 {
		item.Revision = 1
	}
	if needsStreamFlushBeforeUpsert(item) {
		s.hookMu.RLock()
		hook := s.beforeUpsert
		s.hookMu.RUnlock()
		if hook != nil {
			hook(item.SessionID)
		}
	}

	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		var curEpoch string
		err := tx.QueryRowContext(ctx, `
			SELECT epoch FROM chat_state WHERE session_id = ?`, item.SessionID,
		).Scan(&curEpoch)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if curEpoch != "" && curEpoch != item.Epoch {
			return ErrStaleEpoch
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_items (
				session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
				kind, role, producer_agent_id, producer_parent_ref, lifecycle_state,
				payload_json, output_blob, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_id, epoch, item_id) DO UPDATE SET
				revision = chat_items.revision + 1,
				turn_item_id = excluded.turn_item_id,
				kind = excluded.kind,
				role = excluded.role,
				producer_agent_id = excluded.producer_agent_id,
				producer_parent_ref = excluded.producer_parent_ref,
				lifecycle_state = excluded.lifecycle_state,
				payload_json = excluded.payload_json,
				output_blob = excluded.output_blob,
				updated_at = excluded.updated_at`,
			item.SessionID, item.Epoch, item.ItemID, item.Ordinal, item.Revision, item.Sequence,
			NullableText(item.TurnItemID), string(item.Kind), item.Role,
			NullableText(item.ProducerAgentID), NullableText(item.ProducerParentRef),
			item.LifecycleState, item.PayloadJSON, item.OutputBlob,
			FormatTime(item.CreatedAt), FormatTime(item.UpdatedAt),
		); err != nil {
			return err
		}
		if item.Kind == ItemKindMessage && item.Role == "user" {
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM chat_outline_cache WHERE session_id = ? AND epoch = ?`,
				item.SessionID, item.Epoch,
			); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_state
			SET epoch = CASE WHEN epoch = '' THEN ? ELSE epoch END,
			    last_sequence = MAX(last_sequence, ?),
			    last_activity_at = ?
			WHERE session_id = ? AND (epoch = '' OR epoch = ?)`,
			item.Epoch, item.Sequence, FormatTime(item.UpdatedAt), item.SessionID, item.Epoch,
		)
		return err
	})
}

// UpsertItems writes a batch of chat_items rows for one session/epoch atomically in a single write tx.
func (s *Store) UpsertItems(ctx context.Context, items []Item) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 {
		return s.UpsertItem(ctx, items[0])
	}
	now := s.nowFn()
	prepared := make([]Item, len(items))
	var flushSessions []string
	flushSeen := make(map[string]struct{})
	for i, item := range items {
		if item.SessionID == "" || item.Epoch == "" || item.ItemID == "" || item.PayloadJSON == "" {
			return fmt.Errorf("%w: session_id, epoch, item_id, and payload_json are required", ErrInvalidArgument)
		}
		if item.CreatedAt.IsZero() {
			item.CreatedAt = now
		}
		if item.UpdatedAt.IsZero() {
			item.UpdatedAt = now
		}
		if item.Revision <= 0 {
			item.Revision = 1
		}
		prepared[i] = item
		if needsStreamFlushBeforeUpsert(item) {
			if _, ok := flushSeen[item.SessionID]; !ok {
				flushSeen[item.SessionID] = struct{}{}
				flushSessions = append(flushSessions, item.SessionID)
			}
		}
	}
	if len(flushSessions) > 0 {
		s.hookMu.RLock()
		hook := s.beforeUpsert
		s.hookMu.RUnlock()
		if hook != nil {
			for _, sid := range flushSessions {
				hook(sid)
			}
		}
	}

	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		checkedEpochs := make(map[string]string, 1)
		type stateUpdate struct {
			epoch             string
			maxSeq            int64
			activity          time.Time
			invalidateOutline bool
		}
		updates := make(map[string]stateUpdate, 1)
		const upsertSQL = `
			INSERT INTO chat_items (
				session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
				kind, role, producer_agent_id, producer_parent_ref, lifecycle_state,
				payload_json, output_blob, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_id, epoch, item_id) DO UPDATE SET
				revision = chat_items.revision + 1,
				turn_item_id = excluded.turn_item_id,
				kind = excluded.kind,
				role = excluded.role,
				producer_agent_id = excluded.producer_agent_id,
				producer_parent_ref = excluded.producer_parent_ref,
				lifecycle_state = excluded.lifecycle_state,
				payload_json = excluded.payload_json,
				output_blob = excluded.output_blob,
				updated_at = excluded.updated_at`
		var upsertStmt *sql.Stmt
		if len(prepared) > 1 {
			var perr error
			upsertStmt, perr = tx.PrepareContext(ctx, upsertSQL)
			if perr != nil {
				return perr
			}
			defer upsertStmt.Close()
		}
		for _, item := range prepared {
			curEpoch, checked := checkedEpochs[item.SessionID]
			if !checked {
				err := tx.QueryRowContext(ctx, `
					SELECT epoch FROM chat_state WHERE session_id = ?`, item.SessionID,
				).Scan(&curEpoch)
				if errors.Is(err, sql.ErrNoRows) {
					return ErrNotFound
				}
				if err != nil {
					return err
				}
				checkedEpochs[item.SessionID] = curEpoch
			}
			if curEpoch != "" && curEpoch != item.Epoch {
				return ErrStaleEpoch
			}
			args := []any{
				item.SessionID, item.Epoch, item.ItemID, item.Ordinal, item.Revision, item.Sequence,
				NullableText(item.TurnItemID), string(item.Kind), item.Role,
				NullableText(item.ProducerAgentID), NullableText(item.ProducerParentRef),
				item.LifecycleState, item.PayloadJSON, item.OutputBlob,
				FormatTime(item.CreatedAt), FormatTime(item.UpdatedAt),
			}
			var err error
			if upsertStmt != nil {
				_, err = upsertStmt.ExecContext(ctx, args...)
			} else {
				_, err = tx.ExecContext(ctx, upsertSQL, args...)
			}
			if err != nil {
				return err
			}
			up := updates[item.SessionID]
			if up.epoch == "" {
				up.epoch = item.Epoch
			}
			if item.Sequence > up.maxSeq {
				up.maxSeq = item.Sequence
			}
			if item.UpdatedAt.After(up.activity) {
				up.activity = item.UpdatedAt
			}
			if item.Kind == ItemKindMessage && item.Role == "user" {
				up.invalidateOutline = true
			}
			updates[item.SessionID] = up
		}
		for sid, up := range updates {
			if up.invalidateOutline {
				if _, err := tx.ExecContext(ctx, `
					DELETE FROM chat_outline_cache WHERE session_id = ? AND epoch = ?`,
					sid, up.epoch,
				); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE chat_state
				SET epoch = CASE WHEN epoch = '' THEN ? ELSE epoch END,
				    last_sequence = MAX(last_sequence, ?),
				    last_activity_at = ?
				WHERE session_id = ? AND (epoch = '' OR epoch = ?)`,
				up.epoch, up.maxSeq, FormatTime(up.activity), sid, up.epoch,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

var outputBlobGzipPool = sync.Pool{
	New: func() any {
		return gzip.NewWriter(io.Discard)
	},
}

// CompressOutputBlob gzip-compresses oversized tool output for compact storage in output_blob.
func CompressOutputBlob(text string) []byte {
	if text == "" {
		return nil
	}
	var buf bytes.Buffer
	gw := outputBlobGzipPool.Get().(*gzip.Writer)
	gw.Reset(&buf)
	_, werr := io.WriteString(gw, text)
	cerr := gw.Close()
	gw.Reset(io.Discard)
	outputBlobGzipPool.Put(gw)
	if werr != nil || cerr != nil {
		return nil
	}
	return buf.Bytes()
}

type pooledGunzip struct {
	br bytes.Reader
	gr *gzip.Reader
}

var outputBlobGunzipPool = sync.Pool{
	New: func() any {
		return &pooledGunzip{}
	},
}

const maxDecompressPreallocHint = 16 << 20

// DecompressOutputBlob transparently gunzips gzip-encoded output_blob payloads, returning raw bytes otherwise.
func DecompressOutputBlob(blob []byte) ([]byte, bool) {
	if len(blob) < 2 || blob[0] != 0x1f || blob[1] != 0x8b {
		return blob, false
	}
	pg := outputBlobGunzipPool.Get().(*pooledGunzip)
	pg.br.Reset(blob)
	var err error
	if pg.gr == nil {
		pg.gr, err = gzip.NewReader(&pg.br)
	} else {
		err = pg.gr.Reset(&pg.br)
	}
	if err != nil {
		pg.br.Reset(nil)
		outputBlobGunzipPool.Put(pg)
		return blob, false
	}
	hint := len(blob) * 3
	if len(blob) >= 18 {
		if isize := int(binary.LittleEndian.Uint32(blob[len(blob)-4:])); isize > hint && isize <= maxDecompressPreallocHint {
			hint = isize
		}
	}
	buf := bytes.NewBuffer(make([]byte, 0, min(max(hint, 512), maxDecompressPreallocHint)))
	_, copyErr := io.Copy(buf, pg.gr)
	closeErr := pg.gr.Close()
	pg.br.Reset(nil)
	outputBlobGunzipPool.Put(pg)
	if copyErr != nil || closeErr != nil {
		return blob, false
	}
	return buf.Bytes(), true
}

// ReadItemOutputBlob reads an item's output_blob and transparently gunzips compressed payloads.
func (s *Store) ReadItemOutputBlob(ctx context.Context, sessionID, epoch, itemID string) ([]byte, error) {
	var raw []byte
	err := s.reader.QueryRowContext(ctx, `
		SELECT output_blob FROM chat_items
		WHERE session_id = ? AND epoch = ? AND item_id = ?`,
		sessionID, epoch, itemID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if decoded, ok := DecompressOutputBlob(raw); ok {
		return decoded, nil
	}
	return raw, nil
}

// DeleteItem removes a chat_items row and records a tombstone for forward catch-up.
func (s *Store) DeleteItem(ctx context.Context, sessionID, epoch, itemID string, revision, sequence int64) error {
	if revision <= 0 {
		revision = 1
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_items WHERE session_id = ? AND epoch = ? AND item_id = ?`,
			sessionID, epoch, itemID,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_outline_cache WHERE session_id = ? AND epoch = ?`,
			sessionID, epoch,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO chat_item_tombstones (session_id, epoch, item_id, revision, sequence)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(session_id, epoch, item_id) DO UPDATE SET
				revision = MAX(revision, excluded.revision),
				sequence = MAX(sequence, excluded.sequence)`,
			sessionID, epoch, itemID, revision, sequence,
		)
		return err
	})
}

func (s *Store) AppendTextTail(ctx context.Context, tail TextTail) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO chat_text_tail (
			session_id, epoch, item_id, seq, delta_text, saved_chars,
			folded_chars, saved_hash, skeleton, turn_item_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, epoch, item_id, seq) DO UPDATE SET
			delta_text = excluded.delta_text,
			saved_chars = excluded.saved_chars,
			folded_chars = excluded.folded_chars,
			saved_hash = excluded.saved_hash,
			skeleton = excluded.skeleton,
			turn_item_id = excluded.turn_item_id`,
		tail.SessionID, tail.Epoch, tail.ItemID, tail.Seq, tail.DeltaText,
		tail.SavedChars, tail.FoldedChars, tail.SavedHash, tail.Skeleton,
		NullableText(tail.TurnItemID),
	)
	return err
}

func (s *Store) ReadTextTail(ctx context.Context, sessionID, epoch, itemID string) ([]TextTail, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT session_id, epoch, item_id, seq, delta_text, saved_chars,
		       folded_chars, saved_hash, skeleton, turn_item_id
		FROM chat_text_tail
		WHERE session_id = ? AND epoch = ? AND item_id = ?
		ORDER BY seq ASC`, sessionID, epoch, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TextTail
	for rows.Next() {
		var t TextTail
		var turnID sql.NullString
		if err := rows.Scan(
			&t.SessionID, &t.Epoch, &t.ItemID, &t.Seq, &t.DeltaText,
			&t.SavedChars, &t.FoldedChars, &t.SavedHash, &t.Skeleton, &turnID,
		); err != nil {
			return nil, err
		}
		t.TurnItemID = turnID.String
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) AppendEvent(ctx context.Context, ev Event) error {
	if ev.SavedAt.IsZero() {
		ev.SavedAt = s.nowFn()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO chat_events (session_id, epoch, sequence, changes_json, saved_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(session_id, epoch, sequence) DO UPDATE SET
			changes_json = excluded.changes_json,
			saved_at = excluded.saved_at`,
		ev.SessionID, ev.Epoch, ev.Sequence, ev.ChangesJSON, FormatTime(ev.SavedAt),
	)
	return err
}

// ReadEventsSince returns forward catch-up events after afterSequence ordered ascending.
func (s *Store) ReadEventsSince(ctx context.Context, sessionID, epoch string, afterSequence int64, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = MaxPageLimit
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT session_id, epoch, sequence, changes_json, saved_at
		FROM chat_events
		WHERE session_id = ? AND epoch = ? AND sequence > ?
		ORDER BY sequence ASC LIMIT ?`, sessionID, epoch, afterSequence, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		var savedRaw string
		if err := rows.Scan(&ev.SessionID, &ev.Epoch, &ev.Sequence, &ev.ChangesJSON, &savedRaw); err != nil {
			return nil, err
		}
		ev.SavedAt = ParseTime(savedRaw)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) WriteOutlineCache(ctx context.Context, cache OutlineCache) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO chat_outline_cache (
			session_id, epoch, source_sequence, source_revision, budget_bytes, outline_json
		) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, epoch) DO UPDATE SET
			source_sequence = excluded.source_sequence,
			source_revision = excluded.source_revision,
			budget_bytes = excluded.budget_bytes,
			outline_json = excluded.outline_json`,
		cache.SessionID, cache.Epoch, cache.SourceSequence,
		cache.SourceRevision, cache.BudgetBytes, cache.OutlineJSON,
	)
	return err
}

func (s *Store) ReadOutlineCache(ctx context.Context, sessionID, epoch string) (OutlineCache, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT session_id, epoch, source_sequence, source_revision, budget_bytes, outline_json
		FROM chat_outline_cache WHERE session_id = ? AND epoch = ?`, sessionID, epoch)
	var out OutlineCache
	err := row.Scan(
		&out.SessionID, &out.Epoch, &out.SourceSequence,
		&out.SourceRevision, &out.BudgetBytes, &out.OutlineJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return OutlineCache{}, ErrNotFound
	}
	return out, err
}

// ReadHistoryPage returns a single-tx snapshot of head cursor, bounded items
// (never splitting sequences or subagent groups), latest turn, and subagent roster.
func (s *Store) ReadHistoryPage(ctx context.Context, sessionID string, req HistoryPageRequest) (HistoryPage, error) {
	if sessionID == "" {
		return HistoryPage{}, fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	limit := req.Limit
	if limit <= 0 {
		if req.BeforeSequence > 0 {
			limit = DefaultPageLimit
		} else {
			limit = DefaultInitialLimit
		}
	}
	if limit > MaxPageLimit {
		limit = MaxPageLimit
	}
	budgetBytes := req.BudgetBytes
	if budgetBytes <= 0 {
		budgetBytes = DefaultPageBudgetBytes
	}

	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HistoryPage{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var stateEpoch string
	var stateLastSeq int64
	err = tx.QueryRowContext(ctx, `
		SELECT epoch, last_sequence FROM chat_state WHERE session_id = ?`, sessionID,
	).Scan(&stateEpoch, &stateLastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return HistoryPage{}, ErrNotFound
	}
	if err != nil {
		return HistoryPage{}, err
	}
	epoch := stateEpoch
	if req.Epoch != "" {
		epoch = req.Epoch
	}

	headSeq := stateLastSeq
	if epoch != stateEpoch {
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(sequence), 0) FROM chat_items
			WHERE session_id = ? AND epoch = ?`, sessionID, epoch,
		).Scan(&headSeq); err != nil {
			return HistoryPage{}, err
		}
	}

	latestTurn, err := queryLatestTurn(ctx, tx, sessionID, epoch)
	if err != nil {
		return HistoryPage{}, err
	}
	roster, firstSeqByGroup, err := querySubagentRoster(ctx, tx, sessionID, epoch, req.BeforeSequence)
	if err != nil {
		return HistoryPage{}, err
	}

	tailMessages := 0
	if req.BeforeSequence <= 0 && req.TailMessages > 0 {
		tailMessages = req.TailMessages
	}
	selected, totalBytes, hasMore, err := queryPaginatedWindow(
		ctx, tx, sessionID, epoch, req.BeforeSequence, limit, budgetBytes, tailMessages,
	)
	if err != nil {
		return HistoryPage{}, err
	}
	if hasMore && len(selected) > 0 && len(firstSeqByGroup) > 0 {
		selected, hasMore, err = expandSubagentGroupsSQL(
			ctx, tx, sessionID, epoch, selected, firstSeqByGroup, totalBytes, budgetBytes,
		)
		if err != nil {
			return HistoryPage{}, err
		}
	}

	var outline []OutlineItem
	var outlineCacheWrite *OutlineCache
	if req.BeforeSequence <= 0 {
		var userCount, maxUserSeq int64
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(MAX(sequence), 0)
			FROM chat_items
			WHERE session_id = ? AND epoch = ?
			  AND kind = ? AND role = 'user'`,
			sessionID, epoch, string(ItemKindMessage),
		).Scan(&userCount, &maxUserSeq); err != nil {
			return HistoryPage{}, err
		}
		if userCount > 0 {
			cached, hit, err := readValidOutlineCacheTx(ctx, tx, sessionID, epoch, maxUserSeq, userCount)
			if err != nil {
				return HistoryPage{}, err
			}
			if hit {
				outline = cached
			} else {
				outline, err = queryUserOutline(ctx, tx, sessionID, epoch)
				if err != nil {
					return HistoryPage{}, err
				}
				if raw, merr := json.Marshal(outline); merr == nil {
					outlineCacheWrite = &OutlineCache{
						SessionID:      sessionID,
						Epoch:          epoch,
						SourceSequence: maxUserSeq,
						SourceRevision: userCount,
						BudgetBytes:    len(raw),
						OutlineJSON:    string(raw),
					}
				}
			}
		}
	}

	var beforeSeq int64
	if len(selected) > 0 {
		beforeSeq = selected[0].Sequence
	}

	_ = tx.Rollback()
	if outlineCacheWrite != nil {
		_ = s.WriteOutlineCache(ctx, *outlineCacheWrite)
	}

	return HistoryPage{
		Epoch:          epoch,
		HeadCursor:     Cursor{Epoch: epoch, Sequence: headSeq},
		BeforeSequence: beforeSeq,
		HasMoreBefore:  hasMore,
		Items:          selected,
		LatestTurn:     latestTurn,
		SubagentRoster: roster,
		Outline:        outline,
	}, nil
}

const chatItemSelectCols = `
		SELECT session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
		       kind, role, producer_agent_id, producer_parent_ref, lifecycle_state,
		       payload_json, NULL, created_at, updated_at
		FROM chat_items`

type chatItemScanner struct {
	it         Item
	turnID     sql.NullString
	agentID    sql.NullString
	parentRef  sql.NullString
	kindRaw    string
	createdRaw string
	updatedRaw string
	dests      [16]any
}

func newChatItemScanner() *chatItemScanner {
	sc := &chatItemScanner{}
	sc.dests = [16]any{
		&sc.it.SessionID, &sc.it.Epoch, &sc.it.ItemID, &sc.it.Ordinal, &sc.it.Revision, &sc.it.Sequence,
		&sc.turnID, &sc.kindRaw, &sc.it.Role, &sc.agentID, &sc.parentRef, &sc.it.LifecycleState,
		&sc.it.PayloadJSON, &sc.it.OutputBlob, &sc.createdRaw, &sc.updatedRaw,
	}
	return sc
}

func (sc *chatItemScanner) scan(src interface{ Scan(...any) error }) (Item, error) {
	sc.turnID = sql.NullString{}
	sc.agentID = sql.NullString{}
	sc.parentRef = sql.NullString{}
	sc.it.OutputBlob = nil
	if err := src.Scan(sc.dests[:]...); err != nil {
		return Item{}, err
	}
	out := sc.it
	out.TurnItemID = sc.turnID.String
	out.Kind = ItemKind(sc.kindRaw)
	out.ProducerAgentID = sc.agentID.String
	out.ProducerParentRef = sc.parentRef.String
	out.CreatedAt = ParseTime(sc.createdRaw)
	out.UpdatedAt = ParseTime(sc.updatedRaw)
	return out, nil
}

func scanChatItem(sc interface{ Scan(...any) error }) (Item, error) {
	return newChatItemScanner().scan(sc)
}

func readValidOutlineCacheTx(
	ctx context.Context, tx *sql.Tx, sessionID, epoch string, wantSeq, wantCount int64,
) ([]OutlineItem, bool, error) {
	var srcSeq, srcRev int64
	var raw string
	err := tx.QueryRowContext(ctx, `
		SELECT source_sequence, source_revision, outline_json
		FROM chat_outline_cache
		WHERE session_id = ? AND epoch = ?`,
		sessionID, epoch,
	).Scan(&srcSeq, &srcRev, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if srcSeq != wantSeq || srcRev != wantCount {
		return nil, false, nil
	}
	var out []OutlineItem
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, false, nil
	}
	return out, true, nil
}

func queryLatestTurn(ctx context.Context, tx *sql.Tx, sessionID, epoch string) (*Item, error) {
	row := tx.QueryRowContext(ctx, chatItemSelectCols+`
		WHERE session_id = ? AND epoch = ? AND kind = ?
		ORDER BY sequence DESC, ordinal DESC, item_id DESC
		LIMIT 1`, sessionID, epoch, string(ItemKindTurn))
	it, err := scanChatItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

const maxOutlinePreviewRunes = 240

func queryUserOutline(ctx context.Context, tx *sql.Tx, sessionID, epoch string) ([]OutlineItem, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT item_id, sequence, payload_json, created_at
		FROM chat_items
		WHERE session_id = ? AND epoch = ?
		  AND kind = ? AND role = 'user'
		  AND (producer_agent_id IS NULL OR producer_agent_id = '')
		ORDER BY sequence ASC, ordinal ASC, item_id ASC`,
		sessionID, epoch, string(ItemKindMessage))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []OutlineItem
	for rows.Next() {
		var (
			itemID, payloadJSON, createdRaw string
			seq                             int64
		)
		if err := rows.Scan(&itemID, &seq, &payloadJSON, &createdRaw); err != nil {
			return nil, err
		}
		out = append(out, OutlineItem{
			ItemID:    itemID,
			Sequence:  seq,
			Text:      extractOutlinePreview(payloadJSON),
			CreatedAt: ParseTime(createdRaw),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func extractOutlinePreview(payloadJSON string) string {
	var p struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
		return ""
	}
	txt := strings.TrimSpace(p.Text)
	if txt == "" || utf8.RuneCountInString(txt) <= maxOutlinePreviewRunes {
		return txt
	}
	count := 0
	for i := range txt {
		if count == maxOutlinePreviewRunes {
			return strings.TrimSpace(txt[:i])
		}
		count++
	}
	return txt
}

func querySubagentRoster(
	ctx context.Context, tx *sql.Tx, sessionID, epoch string, beforeSeq int64,
) ([]SubagentRosterEntry, map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT producer_agent_id, COALESCE(producer_parent_ref, ''), sequence, ordinal, item_id, lifecycle_state
		FROM chat_items
		WHERE session_id = ? AND epoch = ?
		  AND producer_agent_id IS NOT NULL AND producer_agent_id <> ''
		UNION ALL
		SELECT '', producer_parent_ref, sequence, ordinal, item_id, lifecycle_state
		FROM chat_items
		WHERE session_id = ? AND epoch = ?
		  AND producer_parent_ref IS NOT NULL AND producer_parent_ref <> ''
		  AND (producer_agent_id IS NULL OR producer_agent_id = '')`,
		sessionID, epoch, sessionID, epoch)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	type rosterRow struct {
		agentID   string
		parentRef string
		seq       int64
		ordinal   int64
		itemID    string
		state     string
	}
	var raw []rosterRow
	for rows.Next() {
		var r rosterRow
		if err := rows.Scan(&r.agentID, &r.parentRef, &r.seq, &r.ordinal, &r.itemID, &r.state); err != nil {
			return nil, nil, err
		}
		raw = append(raw, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(raw) == 0 {
		return []SubagentRosterEntry{}, nil, nil
	}
	slices.SortFunc(raw, func(a, b rosterRow) int {
		if a.seq != b.seq {
			if a.seq < b.seq {
				return -1
			}
			return 1
		}
		if a.ordinal != b.ordinal {
			if a.ordinal < b.ordinal {
				return -1
			}
			return 1
		}
		return strings.Compare(a.itemID, b.itemID)
	})

	rosterMap := make(map[string]SubagentRosterEntry, 8)
	var rosterOrder []string
	firstSeqByGroup := make(map[string]int64, 8)
	for _, r := range raw {
		if r.agentID != "" {
			if _, seen := rosterMap[r.agentID]; !seen {
				rosterOrder = append(rosterOrder, r.agentID)
			}
			rosterMap[r.agentID] = SubagentRosterEntry{
				AgentID:        r.agentID,
				ParentRef:      r.parentRef,
				LatestSequence: r.seq,
				LifecycleState: r.state,
			}
		}
		if beforeSeq <= 0 || r.seq < beforeSeq {
			key := r.parentRef
			if key == "" {
				key = r.agentID
			}
			if key != "" {
				if _, exists := firstSeqByGroup[key]; !exists {
					firstSeqByGroup[key] = r.seq
				}
			}
		}
	}
	roster := make([]SubagentRosterEntry, 0, len(rosterOrder))
	for _, id := range rosterOrder {
		roster = append(roster, rosterMap[id])
	}
	return roster, firstSeqByGroup, nil
}

func queryPaginatedWindow(
	ctx context.Context,
	tx *sql.Tx,
	sessionID, epoch string,
	beforeSeq int64,
	limit, budgetBytes, tailMessages int,
) ([]Item, int, bool, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if beforeSeq > 0 {
		rows, err = tx.QueryContext(ctx, chatItemSelectCols+`
			WHERE session_id = ? AND epoch = ? AND sequence < ?
			ORDER BY sequence DESC, ordinal DESC, item_id DESC`, sessionID, epoch, beforeSeq)
	} else {
		rows, err = tx.QueryContext(ctx, chatItemSelectCols+`
			WHERE session_id = ? AND epoch = ?
			ORDER BY sequence DESC, ordinal DESC, item_id DESC`, sessionID, epoch)
	}
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()

	keptRev := make([]Item, 0, min(limit, 64))
	var curGroup []Item
	var curSeq int64
	hasCur := false
	keptGroups := 0
	keptMessages := 0
	totalBytes := 0
	hasMore := false

	commitGroup := func() bool {
		if !hasCur || len(curGroup) == 0 {
			return true
		}
		if tailMessages > 0 && keptMessages >= tailMessages {
			hasMore = true
			return false
		}
		gb := groupBytes(curGroup)
		if keptGroups > 0 && (len(keptRev)+len(curGroup) > limit || totalBytes+gb > budgetBytes) {
			hasMore = true
			return false
		}
		keptRev = append(keptRev, curGroup...)
		keptGroups++
		totalBytes += gb
		for _, item := range curGroup {
			if item.Kind == ItemKindMessage &&
				(item.Role == "user" || item.Role == "assistant") &&
				item.ProducerAgentID == "" {
				keptMessages++
			}
		}
		curGroup = curGroup[:0]
		hasCur = false
		return true
	}

	scanner := newChatItemScanner()
	for rows.Next() {
		it, err := scanner.scan(rows)
		if err != nil {
			return nil, 0, false, err
		}
		if hasCur && it.Sequence != curSeq {
			if !commitGroup() {
				break
			}
		}
		if !hasCur {
			curSeq = it.Sequence
			hasCur = true
		}
		curGroup = append(curGroup, it)
	}
	if !hasMore {
		if err := rows.Err(); err != nil {
			return nil, 0, false, err
		}
		commitGroup()
	}

	slices.Reverse(keptRev)
	return keptRev, totalBytes, hasMore, nil
}

func expandSubagentGroupsSQL(
	ctx context.Context,
	tx *sql.Tx,
	sessionID, epoch string,
	selected []Item,
	firstSeqByGroup map[string]int64,
	currentBytes, budgetBytes int,
) ([]Item, bool, error) {
	targetSeq := selected[0].Sequence
	checkedKeys := make(map[string]struct{}, 4)
	pendingKeys := make([]string, 0, 4)

	collectKeys := func(items []Item) {
		for _, it := range items {
			if k := subagentGroupKey(it); k != "" {
				if _, seen := checkedKeys[k]; !seen {
					checkedKeys[k] = struct{}{}
					pendingKeys = append(pendingKeys, k)
				}
			}
		}
	}
	collectKeys(selected)
	if len(pendingKeys) == 0 {
		return selected, true, nil
	}

	var extraItems []Item
	extraBytes := 0
	for len(pendingKeys) > 0 {
		keys := pendingKeys
		pendingKeys = nil
		earliest := targetSeq
		for _, k := range keys {
			if firstSeq, ok := firstSeqByGroup[k]; ok && firstSeq < earliest {
				earliest = firstSeq
			}
		}
		if earliest >= targetSeq {
			break
		}
		chunk, err := querySequenceRange(ctx, tx, sessionID, epoch, earliest, targetSeq)
		if err != nil {
			return nil, false, err
		}
		extraBytes += groupBytes(chunk)
		if currentBytes+extraBytes > budgetBytes {
			return selected, true, nil
		}
		extraItems = append(chunk, extraItems...)
		targetSeq = earliest
		collectKeys(chunk)
	}

	if len(extraItems) == 0 {
		return selected, true, nil
	}
	merged := make([]Item, 0, len(extraItems)+len(selected))
	merged = append(merged, extraItems...)
	merged = append(merged, selected...)

	var hasEarlier int
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM chat_items WHERE session_id = ? AND epoch = ? AND sequence < ?
		)`, sessionID, epoch, merged[0].Sequence,
	).Scan(&hasEarlier); err != nil {
		return nil, false, err
	}
	return merged, hasEarlier != 0, nil
}

func querySequenceRange(
	ctx context.Context, tx *sql.Tx, sessionID, epoch string, fromSeq, beforeSeq int64,
) ([]Item, error) {
	rows, err := tx.QueryContext(ctx, chatItemSelectCols+`
		WHERE session_id = ? AND epoch = ? AND sequence >= ? AND sequence < ?
		ORDER BY sequence ASC, ordinal ASC, item_id ASC`, sessionID, epoch, fromSeq, beforeSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	scanner := newChatItemScanner()
	for rows.Next() {
		it, err := scanner.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func subagentGroupKey(it Item) string {
	if it.ProducerParentRef != "" {
		return it.ProducerParentRef
	}
	return it.ProducerAgentID
}

func groupBytes(items []Item) int {
	total := 0
	for _, it := range items {
		total += len(it.ItemID) + len(it.PayloadJSON) + len(it.OutputBlob) + 64
	}
	return total
}

func nullableTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return FormatTime(*t)
}
