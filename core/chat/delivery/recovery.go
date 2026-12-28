package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
)

type DeathEvidenceKind string

const (
	DeathExitObserved DeathEvidenceKind = "exit-observed"
	DeathProbeDead    DeathEvidenceKind = "probe-dead"
)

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

type RecoveryReport struct {
	ReturnedQueueIDs     []string
	UnknownSubmissionIDs []string
	InterruptedTurnIDs   []string
	UnverifiableTurnIDs  []string
}

// RecoverOnRestart restores unhanded queued submissions to paused cards, marks
// dispatched pending ones "unknown", and sets running turns interrupted/unverifiable by proof.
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

	var report RecoveryReport
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		nowRaw := journal.FormatTime(m.nowFn())

		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_edit_leases WHERE session_id = ? AND epoch = ?`,
			sessionID, epoch,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_queue_cards SET state = 'waiting'
			WHERE session_id = ? AND epoch = ? AND state = 'editing'`,
			sessionID, epoch,
		); err != nil {
			return err
		}

		pendings, err := loadPendingSubmissionsTx(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}

		for _, p := range pendings {
			if p.queuedMessageID != "" {
				if _, err := tx.ExecContext(ctx, `
					UPDATE chat_submissions SET current = 0, updated_at = ?
					WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
					nowRaw, sessionID, epoch, p.messageID,
				); err != nil {
					return err
				}
				restoreIDs, payloads := extractMergedQueueCards(p.queuedMessageID, p.payloadJSON)
				for i, cardID := range restoreIDs {
					res, err := tx.ExecContext(ctx, `
						UPDATE chat_queue_cards SET state = 'waiting'
						WHERE session_id = ? AND epoch = ? AND message_id = ?`,
						sessionID, epoch, cardID,
					)
					if err != nil {
						return err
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
							return err
						}
					}
					report.ReturnedQueueIDs = append(report.ReturnedQueueIDs, cardID)
				}
				splitRestored, err := rollbackSplitCardsTx(ctx, tx, sessionID, epoch, p.messageID)
				if err != nil {
					return err
				}
				report.ReturnedQueueIDs = append(report.ReturnedQueueIDs, splitRestored...)
				continue
			}

			if _, err := tx.ExecContext(ctx, `
				UPDATE chat_submissions SET dispatch_state = 'unknown', updated_at = ?
				WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
				nowRaw, sessionID, epoch, p.messageID,
			); err != nil {
				return err
			}
			report.UnknownSubmissionIDs = append(report.UnknownSubmissionIDs, p.messageID)
		}

		if len(report.ReturnedQueueIDs) > 0 || len(report.UnknownSubmissionIDs) > 0 {
			var lastSeq int64
			var pauseRaw string
			if err := tx.QueryRowContext(ctx, `
				SELECT last_sequence, queue_pause_json FROM chat_state WHERE session_id = ?`, sessionID,
			).Scan(&lastSeq, &pauseRaw); err != nil {
				return err
			}
			ps := parsePauseState(pauseRaw)
			ps.Pauses = upsertPause(ps.Pauses, PauseEntry{
				Reason:   PauseRestarted,
				Sequence: lastSeq,
			})
			if err := savePauseStateTx(ctx, tx, sessionID, ps); err != nil {
				return err
			}
		}

		turns, err := loadRunningTurnsTx(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}

		for _, t := range turns {
			verdict := TurnVerdictFromEvidence(evidence, replaced, turnFence, t.updatedAt)
			if _, err := tx.ExecContext(ctx, `
				UPDATE chat_items SET lifecycle_state = ?, updated_at = ?
				WHERE session_id = ? AND epoch = ? AND item_id = ?`,
				verdict.State, nowRaw, sessionID, epoch, t.itemID,
			); err != nil {
				return err
			}
			if verdict.State == "interrupted" {
				report.InterruptedTurnIDs = append(report.InterruptedTurnIDs, t.itemID)
			} else {
				report.UnverifiableTurnIDs = append(report.UnverifiableTurnIDs, t.itemID)
			}
		}
		itemVerdict := TurnVerdictFromEvidence(evidence, replaced, turnFence, m.nowFn())
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_items SET lifecycle_state = ?, updated_at = ?
			WHERE session_id = ? AND epoch = ? AND kind != 'turn'
			  AND lifecycle_state IN ('running', 'pending') AND lifecycle_state = 'running'`,
			itemVerdict.State, nowRaw, sessionID, epoch,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_items SET lifecycle_state = 'cancelled', updated_at = ?
			WHERE session_id = ? AND epoch = ? AND kind IN ('approval', 'question') AND lifecycle_state = 'pending'`,
			nowRaw, sessionID, epoch,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_state SET active_turn_item_id = ''
			WHERE session_id = ? AND epoch = ?`, sessionID, epoch,
		); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return RecoveryReport{}, err
	}
	return report, nil
}

type pendingSubmissionRow struct {
	messageID       string
	queuedMessageID string
	payloadJSON     string
}

func loadPendingSubmissionsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string) ([]pendingSubmissionRow, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT message_id, COALESCE(queued_message_id, ''), payload_json
		FROM chat_submissions
		WHERE session_id = ? AND epoch = ? AND current = 1 AND dispatch_state = 'pending'`,
		sessionID, epoch,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pendings []pendingSubmissionRow
	for rows.Next() {
		var r pendingSubmissionRow
		if err := rows.Scan(&r.messageID, &r.queuedMessageID, &r.payloadJSON); err != nil {
			return nil, err
		}
		pendings = append(pendings, r)
	}
	return pendings, rows.Err()
}

type runningTurnRow struct {
	itemID    string
	updatedAt time.Time
}

func loadRunningTurnsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string) ([]runningTurnRow, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT item_id, updated_at FROM chat_items
		WHERE session_id = ? AND epoch = ? AND kind = 'turn'
		  AND lifecycle_state IN ('running', 'pending') AND lifecycle_state = 'running'`,
		sessionID, epoch,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []runningTurnRow
	for rows.Next() {
		var id, upd string
		if err := rows.Scan(&id, &upd); err != nil {
			return nil, err
		}
		turns = append(turns, runningTurnRow{itemID: id, updatedAt: journal.ParseTime(upd)})
	}
	return turns, rows.Err()
}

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

	if err := m.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := insertPendingSubmissionTx(ctx, tx, sessionID, epoch, messageID, "", "", string(raw), m.nowFn()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE chat_state SET thread_goal_json = ? WHERE session_id = ?`, string(raw), sessionID,
		)
		return err
	}); err != nil {
		return ThreadGoal{}, err
	}
	return goal, nil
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
	var out *ThreadGoal
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_submissions
			SET dispatch_state = ?, rejection_json = ?, updated_at = ?
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
			dispatchState, journal.NullableText(rejectionJSON), journal.FormatTime(m.nowFn()), sessionID, epoch, messageID,
		); err != nil {
			return err
		}

		var curRaw string
		err := tx.QueryRowContext(ctx, `SELECT thread_goal_json FROM chat_state WHERE session_id = ?`, sessionID).Scan(&curRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if curRaw == "" {
			return nil
		}
		var goal ThreadGoal
		if err := json.Unmarshal([]byte(curRaw), &goal); err != nil || goal.MessageID != messageID {
			return nil
		}

		if dispatchState == "rejected" {
			_, err := tx.ExecContext(ctx, `UPDATE chat_state SET thread_goal_json = '' WHERE session_id = ?`, sessionID)
			return err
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
			return err
		}
		out = &goal
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func extractMergedQueueCards(fallbackID, payloadJSON string) ([]string, []json.RawMessage) {
	var doc mergedQueuePayload
	if err := json.Unmarshal([]byte(payloadJSON), &doc); err == nil && len(doc.MergedMessageIDs) > 0 {
		return doc.MergedMessageIDs, doc.Payloads
	}
	return []string{fallbackID}, nil
}

func rollbackSplitCardsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch, clientOpID string) ([]string, error) {
	prefix := escapeLikePattern(clientOpID) + `:split:%`
	rows, err := tx.QueryContext(ctx, `
		SELECT message_id, payload_json
		FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND message_id LIKE ? ESCAPE '\'
		ORDER BY position ASC, message_id ASC`,
		sessionID, epoch, prefix,
	)
	if err != nil {
		return nil, err
	}
	type splitCard struct {
		messageID   string
		payloadJSON string
	}
	var splits []splitCard
	for rows.Next() {
		var sc splitCard
		if err := rows.Scan(&sc.messageID, &sc.payloadJSON); err != nil {
			_ = rows.Close()
			return nil, err
		}
		splits = append(splits, sc)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var restored []string
	for _, sc := range splits {
		origIDs, _ := extractMergedQueueCards("", sc.payloadJSON)
		for _, origID := range origIDs {
			if origID == "" {
				continue
			}
			res, err := tx.ExecContext(ctx, `
				UPDATE chat_queue_cards SET state = 'waiting'
				WHERE session_id = ? AND epoch = ? AND message_id = ? AND state = 'withdrawn'`,
				sessionID, epoch, origID,
			)
			if err != nil {
				return nil, err
			}
			if affected, _ := res.RowsAffected(); affected > 0 {
				restored = append(restored, origID)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_queue_cards
			WHERE session_id = ? AND epoch = ? AND message_id = ?`,
			sessionID, epoch, sc.messageID,
		); err != nil {
			return nil, err
		}
	}
	return restored, nil
}

func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
