package checkpoint

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Standard side-effect kinds recorded in the control.db effect_ledger table.
const (
	EffectGitCheckpoint = "git_checkpoint"
	EffectSafeOutputPR  = "safe_output_pr"
	EffectWebhookReply  = "webhook_reply"
	EffectClientTool    = "client_tool"
)

// EffectStatus tracks the lifecycle of one idempotent operation in effect_ledger.
type EffectStatus string

const (
	EffectPending   EffectStatus = "pending"
	EffectCommitted EffectStatus = "committed"
	EffectFailed    EffectStatus = "failed"
)

// OperationKey uniquely identifies an idempotent side effect for a stage attempt.
type OperationKey struct {
	BlueprintRunID string
	StageRunID     string
	AttemptNum     int
	EffectKind     string
}

// EffectRecord represents a persisted effect_ledger row and its decoded status envelope.
type EffectRecord struct {
	Key         OperationKey
	Status      EffectStatus
	Result      json.RawMessage
	Error       string
	CreatedAtMS int64
	UpdatedAtMS int64
}

type effectEnvelope struct {
	Status      EffectStatus    `json:"status"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       string          `json:"error,omitempty"`
	UpdatedAtMS int64           `json:"updated_at_ms,omitempty"`
}

// Validate checks that all composite primary-key fields of OperationKey are populated.
func (k OperationKey) Validate() error {
	if strings.TrimSpace(k.BlueprintRunID) == "" || strings.TrimSpace(k.StageRunID) == "" {
		return fmt.Errorf("%w: blueprint_run_id and stage_run_id are required", store.ErrInvalidArgument)
	}
	if k.AttemptNum < 1 {
		return fmt.Errorf("%w: attempt_num must be >= 1", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(k.EffectKind) == "" {
		return fmt.Errorf("%w: effect_kind is required", store.ErrInvalidArgument)
	}
	return nil
}

// Lookup reads an existing effect_ledger entry from the read-only pool.
func Lookup(ctx context.Context, st *store.Store, key OperationKey) (EffectRecord, bool, error) {
	if st == nil {
		return EffectRecord{}, false, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if err := key.Validate(); err != nil {
		return EffectRecord{}, false, err
	}
	var (
		rec   EffectRecord
		found bool
	)
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var raw string
		var createdMS int64
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT json(result_jsonb), created_at_ms
			 FROM effect_ledger
			 WHERE blueprint_run_id = ? AND stage_run_id = ? AND attempt_num = ? AND effect_kind = ?`,
			key.BlueprintRunID, key.StageRunID, key.AttemptNum, key.EffectKind,
		).Scan(&raw, &createdMS)
		if errors.Is(qErr, sql.ErrNoRows) {
			return nil
		}
		if qErr != nil {
			return fmt.Errorf("lookup effect_ledger: %w", qErr)
		}
		rec = decodeEffectRecord(key, raw, createdMS)
		found = true
		return nil
	})
	return rec, found, err
}

// CheckOrRecord atomically checks for an existing committed/pending effect or reserves a pending row.
func CheckOrRecord(
	ctx context.Context,
	st *store.Store,
	key OperationKey,
	nowMS int64,
) (EffectRecord, bool, error) {
	if st == nil {
		return EffectRecord{}, false, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if err := key.Validate(); err != nil {
		return EffectRecord{}, false, err
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var (
		rec      EffectRecord
		existing bool
	)
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var raw string
		var createdMS int64
		qErr := tx.QueryRowContext(
			wctx,
			`SELECT json(result_jsonb), created_at_ms
			 FROM effect_ledger
			 WHERE blueprint_run_id = ? AND stage_run_id = ? AND attempt_num = ? AND effect_kind = ?`,
			key.BlueprintRunID, key.StageRunID, key.AttemptNum, key.EffectKind,
		).Scan(&raw, &createdMS)
		if qErr == nil {
			cur := decodeEffectRecord(key, raw, createdMS)
			if cur.Status == EffectCommitted || cur.Status == EffectPending {
				rec = cur
				existing = true
				return nil
			}
			envJSON, err := encodeEffectEnvelope(effectEnvelope{
				Status:      EffectPending,
				UpdatedAtMS: nowMS,
			})
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE effect_ledger
				 SET result_jsonb = jsonb(?)
				 WHERE blueprint_run_id = ? AND stage_run_id = ? AND attempt_num = ? AND effect_kind = ?`,
				envJSON, key.BlueprintRunID, key.StageRunID, key.AttemptNum, key.EffectKind,
			); err != nil {
				return fmt.Errorf("re-arm failed effect_ledger row: %w", err)
			}
			rec = EffectRecord{
				Key:         key,
				Status:      EffectPending,
				CreatedAtMS: createdMS,
				UpdatedAtMS: nowMS,
			}
			return nil
		}
		if !errors.Is(qErr, sql.ErrNoRows) {
			return fmt.Errorf("query effect_ledger: %w", qErr)
		}

		envJSON, err := encodeEffectEnvelope(effectEnvelope{
			Status:      EffectPending,
			UpdatedAtMS: nowMS,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO effect_ledger (
			     blueprint_run_id, stage_run_id, attempt_num, effect_kind, result_jsonb, created_at_ms
			 ) VALUES (?, ?, ?, ?, jsonb(?), ?)`,
			key.BlueprintRunID, key.StageRunID, key.AttemptNum, key.EffectKind, envJSON, nowMS,
		); err != nil {
			return fmt.Errorf("insert pending effect_ledger row: %w", err)
		}
		rec = EffectRecord{
			Key:         key,
			Status:      EffectPending,
			CreatedAtMS: nowMS,
			UpdatedAtMS: nowMS,
		}
		return nil
	})
	return rec, existing, err
}

// MarkCommitted records the final committed outcome for an OperationKey in effect_ledger.
func MarkCommitted(
	ctx context.Context,
	st *store.Store,
	key OperationKey,
	result json.RawMessage,
	nowMS int64,
) error {
	return upsertEffectOutcome(ctx, st, key, EffectCommitted, result, "", nowMS)
}

// MarkFailed records a failed outcome for an OperationKey so a subsequent attempt may retry it.
func MarkFailed(
	ctx context.Context,
	st *store.Store,
	key OperationKey,
	errMsg string,
	nowMS int64,
) error {
	return upsertEffectOutcome(ctx, st, key, EffectFailed, nil, strings.TrimSpace(errMsg), nowMS)
}

func upsertEffectOutcome(
	ctx context.Context,
	st *store.Store,
	key OperationKey,
	status EffectStatus,
	result json.RawMessage,
	errMsg string,
	nowMS int64,
) error {
	if st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if err := key.Validate(); err != nil {
		return err
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	envJSON, err := encodeEffectEnvelope(effectEnvelope{
		Status:      status,
		Result:      normalizeRawJSON(result),
		Error:       errMsg,
		UpdatedAtMS: nowMS,
	})
	if err != nil {
		return err
	}
	return st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO effect_ledger (
			     blueprint_run_id, stage_run_id, attempt_num, effect_kind, result_jsonb, created_at_ms
			 ) VALUES (?, ?, ?, ?, jsonb(?), ?)
			 ON CONFLICT(blueprint_run_id, stage_run_id, attempt_num, effect_kind) DO UPDATE SET
			     result_jsonb = excluded.result_jsonb`,
			key.BlueprintRunID, key.StageRunID, key.AttemptNum, key.EffectKind, envJSON, nowMS,
		)
		if err != nil {
			return fmt.Errorf("upsert effect_ledger (%s): %w", status, err)
		}
		return nil
	})
}

func encodeEffectEnvelope(env effectEnvelope) (string, error) {
	b, err := json.Marshal(env)
	if err != nil {
		return "", fmt.Errorf("encode effect envelope: %w", err)
	}
	return string(b), nil
}

func decodeEffectRecord(key OperationKey, raw string, createdMS int64) EffectRecord {
	var env effectEnvelope
	_ = json.Unmarshal([]byte(raw), &env)
	if env.Status == "" {
		env.Status = EffectCommitted
	}
	return EffectRecord{
		Key:         key,
		Status:      env.Status,
		Result:      env.Result,
		Error:       env.Error,
		CreatedAtMS: createdMS,
		UpdatedAtMS: env.UpdatedAtMS,
	}
}

func normalizeRawJSON(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return nil
	}
	return json.RawMessage(trimmed)
}
