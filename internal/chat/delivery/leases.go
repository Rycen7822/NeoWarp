package delivery

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

// EditLeaseKey identifies a caller's edit session on a queued card.
type EditLeaseKey struct {
	OwnerID   string
	CallerKey string
	EditID    string
}

// AcquireEditLease acquires a 120s edit barrier on a waiting/editing queue card,
// validating cardFingerprint so stale editors cannot lock a mutated card.
func (m *Manager) AcquireEditLease(
	ctx context.Context,
	sessionID, epoch string,
	key EditLeaseKey,
	messageID, cardFingerprint string,
) (time.Time, error) {
	var expiresAt time.Time
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		now := m.nowFn()
		if err := purgeExpiredEditLeasesTx(ctx, tx, sessionID, epoch, now); err != nil {
			return err
		}
		card, err := loadQueueCardTx(ctx, tx, sessionID, epoch, messageID)
		if errors.Is(err, ErrNotFound) || (err == nil && card.State != "waiting" && card.State != "editing") {
			return ErrEditLeaseGone
		}
		if err != nil {
			return err
		}
		if card.Fingerprint() != cardFingerprint {
			return ErrEditLeaseChanged
		}
		expiresAt = now.Add(m.leaseTTL)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_edit_leases (
				session_id, epoch, owner_id, caller_key, edit_id, message_id, card_fingerprint, expires_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_id, epoch, owner_id, caller_key, edit_id) DO UPDATE SET
				message_id = excluded.message_id,
				card_fingerprint = excluded.card_fingerprint,
				expires_at = excluded.expires_at`,
			sessionID, epoch, key.OwnerID, key.CallerKey, key.EditID,
			messageID, cardFingerprint, journal.FormatTime(expiresAt),
		); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_queue_cards SET state = 'editing'
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND state = 'waiting'`,
			sessionID, epoch, messageID,
		)
		return err
	})
	return expiresAt, err
}

// RenewEditLease extends an unexpired edit lease by another TTL window.
func (m *Manager) RenewEditLease(
	ctx context.Context,
	sessionID, epoch string,
	key EditLeaseKey,
	messageID string,
) (time.Time, error) {
	var expiresAt time.Time
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		now := m.nowFn()
		if err := purgeExpiredEditLeasesTx(ctx, tx, sessionID, epoch, now); err != nil {
			return err
		}
		var fp string
		err := tx.QueryRowContext(ctx, `
			SELECT card_fingerprint FROM chat_edit_leases
			WHERE session_id = ? AND epoch = ? AND owner_id = ? AND caller_key = ?
			  AND edit_id = ? AND message_id = ?`,
			sessionID, epoch, key.OwnerID, key.CallerKey, key.EditID, messageID,
		).Scan(&fp)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrEditLeaseExpired
		}
		if err != nil {
			return err
		}
		card, err := loadQueueCardTx(ctx, tx, sessionID, epoch, messageID)
		if err != nil || card.Fingerprint() != fp {
			return ErrEditLeaseExpired
		}
		expiresAt = now.Add(m.leaseTTL)
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_edit_leases SET expires_at = ?
			WHERE session_id = ? AND epoch = ? AND owner_id = ? AND caller_key = ? AND edit_id = ?`,
			journal.FormatTime(expiresAt), sessionID, epoch, key.OwnerID, key.CallerKey, key.EditID,
		)
		return err
	})
	return expiresAt, err
}

// ReleaseEditLease releases a caller's edit lease and restores the card to waiting if unleased.
func (m *Manager) ReleaseEditLease(ctx context.Context, sessionID, epoch string, key EditLeaseKey, messageID string) error {
	return m.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_edit_leases
			WHERE session_id = ? AND epoch = ? AND owner_id = ? AND caller_key = ?
			  AND edit_id = ? AND message_id = ?`,
			sessionID, epoch, key.OwnerID, key.CallerKey, key.EditID, messageID,
		); err != nil {
			return err
		}
		var remaining int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM chat_edit_leases
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND expires_at > ?`,
			sessionID, epoch, messageID, journal.FormatTime(m.nowFn()),
		).Scan(&remaining); err != nil {
			return err
		}
		if remaining == 0 {
			_, err := tx.ExecContext(ctx, `
				UPDATE chat_queue_cards SET state = 'waiting'
				WHERE session_id = ? AND epoch = ? AND message_id = ? AND state = 'editing'`,
				sessionID, epoch, messageID,
			)
			return err
		}
		return nil
	})
}

func purgeExpiredEditLeasesTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string, now time.Time) error {
	ts := journal.FormatTime(now)
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM chat_edit_leases WHERE session_id = ? AND epoch = ? AND expires_at <= ?`,
		sessionID, epoch, ts,
	); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE chat_queue_cards SET state = 'waiting'
		WHERE session_id = ? AND epoch = ? AND state = 'editing'
		  AND NOT EXISTS (
			SELECT 1 FROM chat_edit_leases l
			WHERE l.session_id = chat_queue_cards.session_id
			  AND l.epoch = chat_queue_cards.epoch
			  AND l.message_id = chat_queue_cards.message_id
		  )`, sessionID, epoch)
	return err
}

func hasActiveEditLeaseTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string, now time.Time) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_edit_leases
		WHERE session_id = ? AND epoch = ? AND expires_at > ?`,
		sessionID, epoch, journal.FormatTime(now),
	).Scan(&n)
	return n > 0, err
}
