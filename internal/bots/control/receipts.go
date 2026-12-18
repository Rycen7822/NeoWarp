// Package control implements NeoWarp's Coordinator-Worker orchestration,
// idempotent mutation receipts, FIFO mailbox with wait/keepalive, decision
// gates, opt-in worker approval delegation, and policy-gated NeoWarp UI
// self-control actions backed by SQLite migration v3.
package control

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const tsFormat = "2006-01-02T15:04:05.000000000Z"

// ReceiptState reports the recorded state of a --retry-request receipt.
type ReceiptState string

const (
	ReceiptAbsent    ReceiptState = "absent"
	ReceiptPending   ReceiptState = "pending"
	ReceiptCompleted ReceiptState = "completed"
)

var (
	// ErrReceiptPayloadMismatch indicates a reused --retry-request ID had different method or payload.
	ErrReceiptPayloadMismatch = errors.New("bots/control: retry-request payload mismatch")
	// ErrReceiptInProgress indicates an identical --retry-request is currently executing.
	ErrReceiptInProgress = errors.New("bots/control: retry-request already in progress")
)

// RequestReceiptInfo describes one row inspected via ShowRequest.
type RequestReceiptInfo struct {
	CallerFingerprint string          `json:"caller_fingerprint"`
	RequestID         string          `json:"request_id"`
	Method            string          `json:"method,omitempty"`
	PayloadHash       string          `json:"payload_hash,omitempty"`
	State             ReceiptState    `json:"state"`
	Receipt           json.RawMessage `json:"receipt,omitempty"`
	CreatedAt         time.Time       `json:"created_at,omitempty"`
	UpdatedAt         time.Time       `json:"updated_at,omitempty"`
}

// PayloadDigest hashes an arbitrary JSON-serializable request payload deterministically.
func PayloadDigest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ShowRequest inspects bot_orchestration_receipts for a caller and request ID.
func ShowRequest(ctx context.Context, db *sql.DB, callerFP, requestID string) (RequestReceiptInfo, error) {
	fp := normalizeCallerFP(callerFP)
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return RequestReceiptInfo{CallerFingerprint: fp, State: ReceiptAbsent}, nil
	}
	var info RequestReceiptInfo
	info.CallerFingerprint = fp
	info.RequestID = reqID
	var stateRaw, createdRaw, updatedRaw string
	var receiptRaw sql.NullString
	err := db.QueryRowContext(ctx, `
		SELECT method, payload_hash, state, receipt_json, created_at, updated_at
		FROM bot_orchestration_receipts
		WHERE caller_fingerprint = ? AND request_id = ?`, fp, reqID).Scan(
		&info.Method, &info.PayloadHash, &stateRaw, &receiptRaw, &createdRaw, &updatedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		info.State = ReceiptAbsent
		return info, nil
	}
	if err != nil {
		return RequestReceiptInfo{}, err
	}
	info.State = ReceiptState(stateRaw)
	if receiptRaw.Valid && strings.TrimSpace(receiptRaw.String) != "" {
		info.Receipt = json.RawMessage(receiptRaw.String)
	}
	info.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	info.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	return info, nil
}

// RunIdempotent executes fn at most once for (callerFP, requestID, method, payloadHash),
// replaying the recorded receipt on completed retries and rejecting mismatched payloads.
func RunIdempotent[T any](
	ctx context.Context,
	db *sql.DB,
	nowFn func() time.Time,
	callerFP, requestID, method, payloadHash string,
	fn func() (T, error),
) (T, bool, error) {
	var zero T
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		res, err := fn()
		return res, false, err
	}
	fp := normalizeCallerFP(callerFP)
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	ts := nowFn().UTC().Format(tsFormat)

	acquired := false
	for attempt := 0; attempt < 16; attempt++ {
		res, err := db.ExecContext(ctx, `
			INSERT OR IGNORE INTO bot_orchestration_receipts (
				caller_fingerprint, request_id, method, payload_hash, state, created_at, updated_at
			) VALUES (?, ?, ?, ?, 'pending', ?, ?)`,
			fp, reqID, method, payloadHash, ts, ts,
		)
		if err != nil {
			return zero, false, err
		}
		if inserted, _ := res.RowsAffected(); inserted > 0 {
			acquired = true
			break
		}
		existing, rerr := ShowRequest(ctx, db, fp, reqID)
		if rerr != nil {
			return zero, false, rerr
		}
		if existing.State == ReceiptAbsent {
			continue
		}
		if existing.Method != method || existing.PayloadHash != payloadHash {
			return zero, false, fmt.Errorf(
				"%w: request=%s existing=(%s,%s) want=(%s,%s)",
				ErrReceiptPayloadMismatch, reqID, existing.Method, existing.PayloadHash, method, payloadHash,
			)
		}
		if existing.State == ReceiptCompleted {
			var replayed T
			if uerr := json.Unmarshal(existing.Receipt, &replayed); uerr != nil {
				return zero, false, uerr
			}
			return replayed, true, nil
		}
		return zero, false, fmt.Errorf("%w: request=%s", ErrReceiptInProgress, reqID)
	}
	if !acquired {
		return zero, false, fmt.Errorf("%w: request=%s", ErrReceiptInProgress, reqID)
	}

	out, ferr := fn()
	if ferr != nil {
		_, _ = db.ExecContext(ctx, `
			DELETE FROM bot_orchestration_receipts
			WHERE caller_fingerprint = ? AND request_id = ? AND state = 'pending'`, fp, reqID)
		return zero, false, ferr
	}

	raw, merr := json.Marshal(out)
	if merr != nil {
		return out, false, merr
	}
	doneTS := nowFn().UTC().Format(tsFormat)
	if _, uerr := db.ExecContext(ctx, `
		UPDATE bot_orchestration_receipts
		SET state = 'completed', receipt_json = ?, updated_at = ?
		WHERE caller_fingerprint = ? AND request_id = ?`,
		string(raw), doneTS, fp, reqID,
	); uerr != nil {
		return out, false, uerr
	}
	return out, false, nil
}

func normalizeCallerFP(fp string) string {
	trimmed := strings.TrimSpace(fp)
	if trimmed == "" {
		return "local"
	}
	return trimmed
}
