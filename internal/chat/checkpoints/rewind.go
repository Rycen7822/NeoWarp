package checkpoints

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

const rewindReceiptMethod = "agentSession.rewind"

// RewindOrchestrator executes the crash-safe 5-stage rewind state machine
// (preflight -> prepared -> provider-succeeded -> live-only file restore -> atomic epoch cut)
// and enforces that deferred crash recovery never touches disk files.
type RewindOrchestrator struct {
	db          *sql.DB
	checkpoints *Service
	nowFn       func() time.Time
	mu          sync.Mutex
	sessMu      sync.Mutex
	sessLocks   map[string]*sync.Mutex
}

// NewRewindOrchestrator creates a RewindOrchestrator over a v2 SQLite DB and checkpoint Service.
func NewRewindOrchestrator(db *sql.DB, svc *Service, nowFn func() time.Time) (*RewindOrchestrator, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: db is required", ErrInvalidArgument)
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &RewindOrchestrator{
		db:          db,
		checkpoints: svc,
		nowFn:       nowFn,
		sessLocks:   make(map[string]*sync.Mutex),
	}, nil
}

func (o *RewindOrchestrator) sessionMutex(sessionID string) *sync.Mutex {
	o.sessMu.Lock()
	defer o.sessMu.Unlock()
	m, ok := o.sessLocks[sessionID]
	if !ok {
		m = &sync.Mutex{}
		o.sessLocks[sessionID] = m
	}
	return m
}

// ExecuteRewind runs a live rewind through preflight, durable prepared state, provider
// revert/fork, durable provider-succeeded state, live-only file restore, and atomic epoch cut.
func (o *RewindOrchestrator) ExecuteRewind(
	ctx context.Context,
	req RewindRequest,
	hooks RewindHooks,
) (RewindResult, error) {
	if req.OperationID == "" || req.CallerKey == "" || req.SessionID == "" || req.ItemID == "" {
		return RewindResult{}, ErrInvalidArgument
	}
	sl := o.sessionMutex(req.SessionID)
	sl.Lock()
	defer sl.Unlock()

	reqFP := rewindFingerprint(req.SessionID, req.ExpectedEpoch, req.ItemID, req.RestoreFiles)
	if existing, found, err := o.lookupRewindReceipt(ctx, req.OperationID, req.CallerKey); err != nil {
		return RewindResult{}, err
	} else if found {
		if existing.SessionID != req.SessionID || existing.Method != rewindReceiptMethod || existing.Fingerprint != reqFP {
			return RewindResult{Phase: PhaseRefused, RefusalReason: "receipt-conflict"}, journal.ErrReceiptConflict
		}
		return resultFromExistingReceipt(existing)
	}

	if prev, found, err := o.LatestPendingRewind(ctx, req.SessionID); err != nil {
		return RewindResult{}, err
	} else if found && (prev.Phase == PhasePrepared || prev.Phase == PhaseProviderSucceeded) {
		return RewindResult{Phase: PhaseRefused, RefusalReason: "outcome-unknown"}, ErrOutcomeUnknown
	}

	curEpoch, targetOrdinal, err := o.preflightTarget(ctx, req.SessionID, req.ExpectedEpoch, req.ItemID)
	if err != nil {
		reason := "invalid-target"
		if errors.Is(err, ErrStaleEpoch) {
			reason = "stale-epoch"
		}
		return RewindResult{Phase: PhaseRefused, RefusalReason: reason}, err
	}

	if req.RestoreFiles {
		if o.checkpoints == nil {
			return RewindResult{Phase: PhaseRefused, RefusalReason: "checkpoint-unavailable"}, ErrCheckpointUnavailable
		}
		avail := o.checkpoints.CheckAvailability(ctx, req.SessionID, req.ItemID, req.BusyCheck)
		if !avail.CanRestoreFiles {
			if avail.Reason == "workspace-busy" {
				return RewindResult{Phase: PhaseRefused, RefusalReason: avail.Reason}, ErrWorkspaceBusy
			}
			return RewindResult{Phase: PhaseRefused, RefusalReason: avail.Reason}, ErrCheckpointUnavailable
		}
	}

	rec := RewindRecord{
		OperationID:   req.OperationID,
		CallerKey:     req.CallerKey,
		SessionID:     req.SessionID,
		ItemID:        req.ItemID,
		ExpectedEpoch: curEpoch,
		RestoreFiles:  req.RestoreFiles,
		Phase:         PhasePrepared,
		UpdatedAt:     journal.FormatTime(o.nowFn().UTC()),
	}
	if err := o.saveRewindRecordWithFP(ctx, rec, reqFP); err != nil {
		return RewindResult{}, err
	}

	if hooks.RevertProvider != nil {
		out, err := hooks.RevertProvider(ctx, rec)
		if err != nil {
			return RewindResult{Phase: PhasePrepared, RefusalReason: "outcome-unknown"}, err
		}
		if !out.OK {
			if out.OutcomeUnknown {
				return RewindResult{Phase: PhasePrepared, RefusalReason: "outcome-unknown"}, ErrOutcomeUnknown
			}
			rec.Phase = PhaseRefused
			rec.RefusalReason = out.RefusalReason
			if rec.RefusalReason == "" {
				rec.RefusalReason = "provider-refused"
			}
			rec.UpdatedAt = journal.FormatTime(o.nowFn().UTC())
			_ = o.saveRewindRecordWithFP(ctx, rec, reqFP)
			return RewindResult{Phase: PhaseRefused, RefusalReason: rec.RefusalReason}, nil
		}
	}

	rec.Phase = PhaseProviderSucceeded
	rec.UpdatedAt = journal.FormatTime(o.nowFn().UTC())
	if err := o.saveRewindRecordWithFP(ctx, rec, reqFP); err != nil {
		return RewindResult{}, err
	}

	if req.RestoreFiles && o.checkpoints != nil {
		outcome := o.checkpoints.RestoreForRewind(ctx, req.SessionID, req.ItemID, req.OperationID, req.BusyCheck)
		restored := outcome.OK
		rec.FilesRestored = &restored
		rec.FilesRollbackIncomplete = outcome.RollbackIncomplete
		rec.UpdatedAt = journal.FormatTime(o.nowFn().UTC())
		if err := o.saveRewindRecordWithFP(ctx, rec, reqFP); err != nil {
			return RewindResult{}, err
		}
	}

	return o.commitAtomicEpochCut(ctx, rec, targetOrdinal)
}

// RecoverRewind settles an interrupted rewind left in phase="prepared" or
// phase="provider-succeeded". CRITICAL INVARIANT: deferred crash recovery NEVER
// touches disk files and explicitly marks FilesRestored=false when RestoreFiles was requested.
func (o *RewindOrchestrator) RecoverRewind(
	ctx context.Context,
	sessionID string,
	hooks RewindHooks,
) (RewindResult, bool, error) {
	if sessionID == "" {
		return RewindResult{}, false, ErrInvalidArgument
	}
	sl := o.sessionMutex(sessionID)
	sl.Lock()
	defer sl.Unlock()

	rec, storedFP, found, err := o.latestPendingRewindWithFP(ctx, sessionID)
	if err != nil || !found {
		return RewindResult{}, false, err
	}
	if rec.Phase != PhasePrepared && rec.Phase != PhaseProviderSucceeded {
		return RewindResult{}, false, nil
	}
	if storedFP == "" {
		storedFP = rewindFingerprint(rec.SessionID, rec.ExpectedEpoch, rec.ItemID, rec.RestoreFiles)
	}

	if rec.Phase == PhasePrepared {
		if hooks.RecoverProvider == nil {
			return RewindResult{Phase: PhasePrepared, RefusalReason: "outcome-unknown"}, true, ErrOutcomeUnknown
		}
		out, err := hooks.RecoverProvider(ctx, rec)
		if err != nil {
			return RewindResult{Phase: PhasePrepared, RefusalReason: "outcome-unknown"}, true, err
		}
		if !out.OK {
			if out.OutcomeUnknown {
				return RewindResult{Phase: PhasePrepared, RefusalReason: "outcome-unknown"}, true, ErrOutcomeUnknown
			}
			rec.Phase = PhaseRefused
			rec.RefusalReason = out.RefusalReason
			if rec.RefusalReason == "" {
				rec.RefusalReason = "provider-refused"
			}
			rec.UpdatedAt = journal.FormatTime(o.nowFn().UTC())
			if err := o.saveRewindRecordWithFP(ctx, rec, storedFP); err != nil {
				return RewindResult{}, true, err
			}
			return RewindResult{Phase: PhaseRefused, RefusalReason: rec.RefusalReason}, true, nil
		}
		rec.Phase = PhaseProviderSucceeded
		rec.UpdatedAt = journal.FormatTime(o.nowFn().UTC())
		if err := o.saveRewindRecordWithFP(ctx, rec, storedFP); err != nil {
			return RewindResult{}, true, err
		}
	}

	if rec.RestoreFiles && rec.FilesRestored == nil {
		notRestored := false
		rec.FilesRestored = &notRestored
		rec.UpdatedAt = journal.FormatTime(o.nowFn().UTC())
		if err := o.saveRewindRecordWithFP(ctx, rec, storedFP); err != nil {
			return RewindResult{}, true, err
		}
	}

	_, targetOrdinal, err := o.preflightTarget(ctx, rec.SessionID, rec.ExpectedEpoch, rec.ItemID)
	if err != nil {
		return RewindResult{}, true, err
	}
	res, err := o.commitAtomicEpochCut(ctx, rec, targetOrdinal)
	return res, true, err
}

// LatestPendingRewind returns the newest persisted rewind record for sessionID if any.
func (o *RewindOrchestrator) LatestPendingRewind(ctx context.Context, sessionID string) (RewindRecord, bool, error) {
	rec, _, found, err := o.latestPendingRewindWithFP(ctx, sessionID)
	return rec, found, err
}

func (o *RewindOrchestrator) latestPendingRewindWithFP(
	ctx context.Context,
	sessionID string,
) (RewindRecord, string, bool, error) {
	row := o.db.QueryRowContext(ctx, `
		SELECT COALESCE(result_json, ''), COALESCE(fingerprint, '')
		FROM chat_command_receipts
		WHERE session_id = ? AND method = ?
		ORDER BY accepted_at DESC, rowid DESC LIMIT 1`,
		sessionID, rewindReceiptMethod,
	)
	var raw, fp string
	err := row.Scan(&raw, &fp)
	if errors.Is(err, sql.ErrNoRows) || raw == "" {
		return RewindRecord{}, "", false, nil
	}
	if err != nil {
		return RewindRecord{}, "", false, err
	}
	var rec RewindRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return RewindRecord{}, "", false, err
	}
	return rec, fp, true, nil
}

func (o *RewindOrchestrator) preflightTarget(
	ctx context.Context,
	sessionID, expectedEpoch, itemID string,
) (string, int64, error) {
	var curEpoch string
	if err := o.db.QueryRowContext(ctx, `
		SELECT epoch FROM chat_state WHERE session_id = ?`, sessionID,
	).Scan(&curEpoch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", 0, ErrInvalidTarget
		}
		return "", 0, err
	}
	if expectedEpoch != "" && curEpoch != expectedEpoch {
		return "", 0, ErrStaleEpoch
	}
	var ordinal int64
	if err := o.db.QueryRowContext(ctx, `
		SELECT ordinal FROM chat_items WHERE session_id = ? AND epoch = ? AND item_id = ?`,
		sessionID, curEpoch, itemID,
	).Scan(&ordinal); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", 0, ErrInvalidTarget
		}
		return "", 0, err
	}
	return curEpoch, ordinal, nil
}

func (o *RewindOrchestrator) lookupRewindReceipt(
	ctx context.Context,
	operationID, callerKey string,
) (journal.CommandReceipt, bool, error) {
	row := o.db.QueryRowContext(ctx, `
		SELECT operation_id, caller_key, session_id, method, fingerprint,
		       status, COALESCE(result_json, ''), COALESCE(rejection_json, ''), accepted_at
		FROM chat_command_receipts
		WHERE operation_id = ? AND caller_key = ?`,
		operationID, callerKey,
	)
	var out journal.CommandReceipt
	var acceptedRaw string
	err := row.Scan(
		&out.OperationID, &out.CallerKey, &out.SessionID, &out.Method, &out.Fingerprint,
		&out.Status, &out.ResultJSON, &out.RejectionJSON, &acceptedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return journal.CommandReceipt{}, false, nil
	}
	if err != nil {
		return journal.CommandReceipt{}, false, err
	}
	out.AcceptedAt = journal.ParseTime(acceptedRaw)
	return out, true, nil
}

func resultFromExistingReceipt(existing journal.CommandReceipt) (RewindResult, error) {
	raw := existing.ResultJSON
	if raw == "" {
		raw = existing.RejectionJSON
	}
	var rec RewindRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return RewindResult{}, err
	}
	switch rec.Phase {
	case PhaseCompleted:
		restored := rec.FilesRestored != nil && *rec.FilesRestored
		return RewindResult{
			Phase:                   PhaseCompleted,
			ItemID:                  rec.ItemID,
			Epoch:                   rec.NewEpoch,
			FilesRestored:           restored,
			FilesRollbackIncomplete: rec.FilesRollbackIncomplete,
		}, nil
	case PhaseRefused:
		return RewindResult{Phase: PhaseRefused, RefusalReason: rec.RefusalReason}, nil
	default:
		return RewindResult{Phase: rec.Phase, RefusalReason: "outcome-unknown"}, ErrOutcomeUnknown
	}
}

func (o *RewindOrchestrator) saveRewindRecord(ctx context.Context, rec RewindRecord) error {
	fp := rewindFingerprint(rec.SessionID, rec.ExpectedEpoch, rec.ItemID, rec.RestoreFiles)
	return o.saveRewindRecordWithFP(ctx, rec, fp)
}

func (o *RewindOrchestrator) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (o *RewindOrchestrator) saveRewindRecordWithFP(ctx context.Context, rec RewindRecord, fp string) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	status := "accepted"
	var rejJSON any
	if rec.Phase == PhaseRefused {
		status = "rejected"
		rejJSON = string(raw)
	}
	return o.withTx(ctx, func(tx *sql.Tx) error {
		var curSessionID, curMethod, curFP string
		err := tx.QueryRowContext(ctx, `
			SELECT session_id, method, fingerprint
			FROM chat_command_receipts
			WHERE operation_id = ? AND caller_key = ?`,
			rec.OperationID, rec.CallerKey,
		).Scan(&curSessionID, &curMethod, &curFP)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO chat_command_receipts (
					operation_id, caller_key, session_id, method, fingerprint,
					status, result_json, rejection_json, accepted_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				rec.OperationID, rec.CallerKey, rec.SessionID, rewindReceiptMethod, fp,
				status, string(raw), rejJSON, rec.UpdatedAt,
			)
			return err
		}
		if err != nil {
			return err
		}
		if curSessionID != rec.SessionID || curMethod != rewindReceiptMethod || curFP != fp {
			return journal.ErrReceiptConflict
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_command_receipts
			SET status = ?, result_json = ?, rejection_json = ?, accepted_at = ?
			WHERE operation_id = ? AND caller_key = ? AND session_id = ? AND method = ?`,
			status, string(raw), rejJSON, rec.UpdatedAt, rec.OperationID, rec.CallerKey, rec.SessionID, rewindReceiptMethod,
		)
		return err
	})
}

func loadRemovedItemIDsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string, targetOrdinal int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT item_id FROM chat_items
		WHERE session_id = ? AND epoch = ? AND ordinal >= ?`,
		sessionID, epoch, targetOrdinal,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (o *RewindOrchestrator) commitAtomicEpochCut(
	ctx context.Context,
	rec RewindRecord,
	targetOrdinal int64,
) (RewindResult, error) {
	now := o.nowFn().UTC()
	nowRaw := journal.FormatTime(now)
	newEpoch := nextRewindEpoch(rec.ExpectedEpoch, rec.OperationID)
	rec.NewEpoch = newEpoch
	rec.Phase = PhaseCompleted
	rec.UpdatedAt = nowRaw
	encodedRec, err := json.Marshal(rec)
	if err != nil {
		return RewindResult{}, err
	}

	var removedItemIDs []string
	if err := o.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		removedItemIDs, err = loadRemovedItemIDsTx(ctx, tx, rec.SessionID, rec.ExpectedEpoch, targetOrdinal)
		if err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_items (
				session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
				kind, role, producer_agent_id, producer_parent_ref, lifecycle_state,
				payload_json, output_blob, created_at, updated_at
			)
			SELECT session_id, ?, item_id, ordinal, revision, sequence, turn_item_id,
			       kind, role, producer_agent_id, producer_parent_ref, lifecycle_state,
			       payload_json, output_blob, created_at, updated_at
			FROM chat_items
			WHERE session_id = ? AND epoch = ? AND ordinal < ?`,
			newEpoch, rec.SessionID, rec.ExpectedEpoch, targetOrdinal,
		); err != nil {
			return err
		}

		var maxSeq int64
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(sequence), 0) FROM chat_items WHERE session_id = ? AND epoch = ?`,
			rec.SessionID, newEpoch,
		).Scan(&maxSeq); err != nil {
			return err
		}

		res, err := tx.ExecContext(ctx, `
			UPDATE chat_state
			SET epoch = ?, last_sequence = ?, context_boundary = MIN(context_boundary, ?),
			    queue_pause_json = '', queue_revision = queue_revision + 1,
			    active_turn_item_id = '', last_activity_at = ?
			WHERE session_id = ? AND epoch = ?`,
			newEpoch, maxSeq, maxSeq, nowRaw, rec.SessionID, rec.ExpectedEpoch,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrStaleEpoch
		}

		_, err = tx.ExecContext(ctx, `
			UPDATE chat_command_receipts
			SET status = 'accepted', result_json = ?, accepted_at = ?
			WHERE operation_id = ? AND caller_key = ? AND session_id = ? AND method = ?`,
			string(encodedRec), nowRaw, rec.OperationID, rec.CallerKey, rec.SessionID, rewindReceiptMethod,
		)
		return err
	}); err != nil {
		return RewindResult{}, err
	}

	if o.checkpoints != nil && len(removedItemIDs) > 0 {
		_ = o.checkpoints.PruneAfterRewind(ctx, rec.SessionID, removedItemIDs)
	}
	restored := rec.FilesRestored != nil && *rec.FilesRestored
	return RewindResult{
		Phase:                   PhaseCompleted,
		ItemID:                  rec.ItemID,
		Epoch:                   newEpoch,
		FilesRestored:           restored,
		FilesRollbackIncomplete: rec.FilesRollbackIncomplete,
	}, nil
}

func rewindFingerprint(sessionID, expectedEpoch, itemID string, restoreFiles bool) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%v", sessionID, expectedEpoch, itemID, restoreFiles)))
	return hex.EncodeToString(sum[:])
}

func nextRewindEpoch(prevEpoch, opID string) string {
	sum := sha256.Sum256([]byte(prevEpoch + "\x00" + opID))
	return "ep-" + hex.EncodeToString(sum[:])[:16]
}
