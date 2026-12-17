package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

// DeathEvidenceKind distinguishes observed process exit from probe-discovered death.
type DeathEvidenceKind string

const (
	DeathExitObserved DeathEvidenceKind = "exit-observed"
	DeathProbeDead    DeathEvidenceKind = "probe-dead"
)

// DeathEvidence proves a previous runtime owner exited for an exact runtime fence.
type DeathEvidence struct {
	Kind              DeathEvidenceKind
	OwnerFence        int64
	HasOwnerFence     bool
	ObservedAt        time.Time
	LastProvenAliveAt time.Time
}

// ReplacedRuntime records that a newer owner fence replaced prior owners up to Fence.
type ReplacedRuntime struct {
	Fence             int64
	LastProvenAliveAt time.Time
}

// TurnVerdict is the crash-recovery lifecycle verdict for an unfinished running turn.
type TurnVerdict struct {
	State       string
	CompletedAt time.Time
}

// TurnVerdictFromEvidence requires matching owner death or replaced-runtime proof
// for "interrupted"; without proof, the turn stays "unverifiable".
func TurnVerdictFromEvidence(
	evidence *DeathEvidence,
	replaced *ReplacedRuntime,
	turnFence int64,
	lastLiveAt time.Time,
) TurnVerdict {
	if evidence != nil {
		if !evidence.HasOwnerFence {
			if evidence.Kind == DeathExitObserved {
				return TurnVerdict{State: "interrupted", CompletedAt: evidence.ObservedAt}
			}
			return TurnVerdict{State: "unverifiable"}
		}
		if evidence.OwnerFence == turnFence {
			if evidence.Kind == DeathExitObserved {
				return TurnVerdict{State: "interrupted", CompletedAt: evidence.ObservedAt}
			}
			bound := evidence.LastProvenAliveAt
			if bound.IsZero() {
				bound = evidence.ObservedAt
			}
			if lastLiveAt.After(bound) {
				bound = lastLiveAt
			}
			if !evidence.ObservedAt.IsZero() && bound.After(evidence.ObservedAt) {
				bound = evidence.ObservedAt
			}
			return TurnVerdict{State: "interrupted", CompletedAt: bound}
		}
	}
	if replaced != nil && turnFence > 0 && turnFence <= replaced.Fence {
		at := lastLiveAt
		if turnFence == replaced.Fence && replaced.LastProvenAliveAt.After(at) {
			at = replaced.LastProvenAliveAt
		}
		return TurnVerdict{State: "interrupted", CompletedAt: at}
	}
	return TurnVerdict{State: "unverifiable"}
}

// RecoveryReport summarizes crash-recovery reconciliation for a session epoch.
type RecoveryReport struct {
	ReturnedQueueIDs     []string
	UnknownSubmissionIDs []string
	InterruptedTurnIDs   []string
	UnverifiableTurnIDs  []string
}

// RecoverOnRestart enforces write-before-dispatch crash invariants:
// unhanded queued submissions return to paused queue cards, dispatched pending
// submissions transition to "unknown" (never auto-resent or marked failed), and
// running turns become "interrupted" or "unverifiable" strictly per proof.
func (m *Manager) RecoverOnRestart(
	ctx context.Context,
	sessionID, epoch string,
	turnFence int64,
	evidence *DeathEvidence,
	replaced *ReplacedRuntime,
) (RecoveryReport, error) {
	if sessionID == "" || epoch == "" {
		return RecoveryReport{}, fmt.Errorf("%w: session_id and epoch required", ErrInvalidArgument)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return RecoveryReport{}, err
	}
	defer func() { _ = tx.Rollback() }()

	now := m.nowFn()
	nowRaw := journal.FormatTime(now)
	var report RecoveryReport

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM chat_edit_leases WHERE session_id = ? AND epoch = ?`,
		sessionID, epoch,
	); err != nil {
		return RecoveryReport{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chat_queue_cards SET state = 'waiting'
		WHERE session_id = ? AND epoch = ? AND state = 'editing'`,
		sessionID, epoch,
	); err != nil {
		return RecoveryReport{}, err
	}

	type pendingRow struct {
		messageID       string
		queuedMessageID string
		payloadJSON     string
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT message_id, COALESCE(queued_message_id, ''), payload_json
		FROM chat_submissions
		WHERE session_id = ? AND epoch = ? AND current = 1 AND dispatch_state = 'pending'`,
		sessionID, epoch,
	)
	if err != nil {
		return RecoveryReport{}, err
	}
	var pendings []pendingRow
	for rows.Next() {
		var r pendingRow
		if err := rows.Scan(&r.messageID, &r.queuedMessageID, &r.payloadJSON); err != nil {
			_ = rows.Close()
			return RecoveryReport{}, err
		}
		pendings = append(pendings, r)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return RecoveryReport{}, err
	}

	for _, p := range pendings {
		if p.queuedMessageID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE chat_submissions SET current = 0, updated_at = ?
				WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
				nowRaw, sessionID, epoch, p.messageID,
			); err != nil {
				return RecoveryReport{}, err
			}
			restoreIDs, payloads := extractMergedQueueCards(p.queuedMessageID, p.payloadJSON)
			for i, cardID := range restoreIDs {
				res, err := tx.ExecContext(ctx, `
					UPDATE chat_queue_cards SET state = 'waiting'
					WHERE session_id = ? AND epoch = ? AND message_id = ?`,
					sessionID, epoch, cardID,
				)
				if err != nil {
					return RecoveryReport{}, err
				}
				if affected, _ := res.RowsAffected(); affected == 0 {
					body := p.payloadJSON
					if i < len(payloads) && len(payloads[i]) > 0 {
						body = string(payloads[i])
					}
					if _, err := insertQueueCardTx(ctx, tx, QueueCard{
						SessionID:    sessionID,
						Epoch:        epoch,
						MessageID:    cardID,
						State:        "waiting",
						DeliveryMode: ModeQueue,
						OptionsJSON:  "{}",
						PayloadJSON:  body,
					}); err != nil {
						return RecoveryReport{}, err
					}
				}
				report.ReturnedQueueIDs = append(report.ReturnedQueueIDs, cardID)
			}
			continue
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_submissions SET dispatch_state = 'unknown', updated_at = ?
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
			nowRaw, sessionID, epoch, p.messageID,
		); err != nil {
			return RecoveryReport{}, err
		}
		report.UnknownSubmissionIDs = append(report.UnknownSubmissionIDs, p.messageID)
	}

	if len(report.ReturnedQueueIDs) > 0 {
		var lastSeq int64
		var pauseRaw string
		if err := tx.QueryRowContext(ctx, `
			SELECT last_sequence, queue_pause_json FROM chat_state WHERE session_id = ?`, sessionID,
		).Scan(&lastSeq, &pauseRaw); err != nil {
			return RecoveryReport{}, err
		}
		ps := parsePauseState(pauseRaw)
		ps.Pauses = upsertPause(ps.Pauses, PauseEntry{
			Reason:   PauseRestarted,
			Sequence: lastSeq,
		})
		if err := savePauseStateTx(ctx, tx, sessionID, ps); err != nil {
			return RecoveryReport{}, err
		}
	}

	turnRows, err := tx.QueryContext(ctx, `
		SELECT item_id, updated_at FROM chat_items
		WHERE session_id = ? AND epoch = ? AND kind = 'turn' AND lifecycle_state = 'running'`,
		sessionID, epoch,
	)
	if err != nil {
		return RecoveryReport{}, err
	}
	type runningTurn struct {
		itemID    string
		updatedAt time.Time
	}
	var turns []runningTurn
	for turnRows.Next() {
		var id, upd string
		if err := turnRows.Scan(&id, &upd); err != nil {
			_ = turnRows.Close()
			return RecoveryReport{}, err
		}
		turns = append(turns, runningTurn{itemID: id, updatedAt: journal.ParseTime(upd)})
	}
	_ = turnRows.Close()
	if err := turnRows.Err(); err != nil {
		return RecoveryReport{}, err
	}

	for _, t := range turns {
		verdict := TurnVerdictFromEvidence(evidence, replaced, turnFence, t.updatedAt)
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_items SET lifecycle_state = ?, updated_at = ?
			WHERE session_id = ? AND epoch = ? AND item_id = ?`,
			verdict.State, nowRaw, sessionID, epoch, t.itemID,
		); err != nil {
			return RecoveryReport{}, err
		}
		if verdict.State == "interrupted" {
			report.InterruptedTurnIDs = append(report.InterruptedTurnIDs, t.itemID)
		} else {
			report.UnverifiableTurnIDs = append(report.UnverifiableTurnIDs, t.itemID)
		}
	}
	if len(turns) > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_state SET active_turn_item_id = '' WHERE session_id = ?`, sessionID,
		); err != nil {
			return RecoveryReport{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return RecoveryReport{}, err
	}
	return report, nil
}

// ThreadGoal represents the structured thread goal persisted in chat_state.thread_goal_json.
type ThreadGoal struct {
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
	SentAs    string `json:"sent_as"`
	Status    string `json:"status"`
}

// SubmitThreadGoal writes a write-ahead sentAs="goal" submission and records
// the pending goal in chat_state.thread_goal_json.
func (m *Manager) SubmitThreadGoal(ctx context.Context, sessionID, epoch, messageID, goalText string) (ThreadGoal, error) {
	if sessionID == "" || epoch == "" || messageID == "" || goalText == "" {
		return ThreadGoal{}, fmt.Errorf("%w: session_id, epoch, message_id, and goalText required", ErrInvalidArgument)
	}
	goal := ThreadGoal{
		MessageID: messageID,
		Text:      goalText,
		SentAs:    "goal",
		Status:    "pending",
	}
	raw, _ := json.Marshal(goal)

	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return ThreadGoal{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := insertPendingSubmissionTx(ctx, tx, sessionID, epoch, messageID, "", "", string(raw), m.nowFn()); err != nil {
		return ThreadGoal{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chat_state SET thread_goal_json = ? WHERE session_id = ?`, string(raw), sessionID,
	); err != nil {
		return ThreadGoal{}, err
	}
	return goal, tx.Commit()
}

// ReconcileThreadGoal settles a submitted Thread Goal: explicit provider rejection
// withdraws the goal, whereas timeout/unknown retains it pending reconciliation.
func (m *Manager) ReconcileThreadGoal(
	ctx context.Context,
	sessionID, epoch, messageID, dispatchState, rejectionJSON string,
) (*ThreadGoal, error) {
	if dispatchState != "accepted" && dispatchState != "rejected" && dispatchState != "unknown" {
		return nil, fmt.Errorf("%w: invalid dispatch state %q", ErrInvalidArgument, dispatchState)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var rej any
	if rejectionJSON != "" {
		rej = rejectionJSON
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chat_submissions
		SET dispatch_state = ?, rejection_json = ?, updated_at = ?
		WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
		dispatchState, rej, journal.FormatTime(m.nowFn()), sessionID, epoch, messageID,
	); err != nil {
		return nil, err
	}

	var curRaw string
	err = tx.QueryRowContext(ctx, `SELECT thread_goal_json FROM chat_state WHERE session_id = ?`, sessionID).Scan(&curRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if curRaw == "" {
		return nil, tx.Commit()
	}
	var goal ThreadGoal
	if err := json.Unmarshal([]byte(curRaw), &goal); err != nil || goal.MessageID != messageID {
		return nil, tx.Commit()
	}

	if dispatchState == "rejected" {
		if _, err := tx.ExecContext(ctx, `UPDATE chat_state SET thread_goal_json = '' WHERE session_id = ?`, sessionID); err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	if dispatchState == "accepted" {
		goal.Status = "active"
	} else {
		goal.Status = "pending_reconcile"
	}
	encoded, _ := json.Marshal(goal)
	if _, err := tx.ExecContext(ctx, `
		UPDATE chat_state SET thread_goal_json = ? WHERE session_id = ?`, string(encoded), sessionID,
	); err != nil {
		return nil, err
	}
	return &goal, tx.Commit()
}

func extractMergedQueueCards(fallbackID, payloadJSON string) ([]string, []json.RawMessage) {
	var doc struct {
		MergedMessageIDs []string          `json:"merged_message_ids"`
		Payloads         []json.RawMessage `json:"payloads"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &doc); err == nil && len(doc.MergedMessageIDs) > 0 {
		return doc.MergedMessageIDs, doc.Payloads
	}
	return []string{fallbackID}, nil
}
