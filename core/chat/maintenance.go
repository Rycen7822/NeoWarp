package chat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
)

const dbMaintenanceKeyV1 = "db_cleanup_v1"

// DBMaintenanceReport summarizes the one-time idempotent SQLite cleanup pass.
type DBMaintenanceReport struct {
	Skipped           bool  `json:"skipped"`
	PrunerDeleted     int64 `json:"pruner_deleted"`
	StaleEpochDeleted int64 `json:"stale_epoch_deleted"`
	ToolsCompacted    int64 `json:"tools_compacted"`
	BytesSaved        int64 `json:"bytes_saved"`
}

// RunIdleDBMaintenance executes a one-time idempotent cleanup pass on automation.db
// without bumping schema user_version.
func RunIdleDBMaintenance(ctx context.Context, db *sql.DB) (DBMaintenanceReport, error) {
	if db == nil {
		return DBMaintenanceReport{Skipped: true}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return DBMaintenanceReport{}, err
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS daemon_maintenance_meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		) WITHOUT ROWID;`); err != nil {
		return DBMaintenanceReport{}, fmt.Errorf("chat maintenance: ensure meta table: %w", err)
	}
	var existing string
	err := db.QueryRowContext(
		ctx, `SELECT value FROM daemon_maintenance_meta WHERE key = ?`, dbMaintenanceKeyV1,
	).Scan(&existing)
	if err == nil && existing != "" {
		return DBMaintenanceReport{Skipped: true}, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DBMaintenanceReport{}, fmt.Errorf("chat maintenance: read meta: %w", err)
	}

	var report DBMaintenanceReport
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DBMaintenanceReport{}, fmt.Errorf("chat maintenance: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := tx.QueryRowContext(
		ctx, `SELECT value FROM daemon_maintenance_meta WHERE key = ?`, dbMaintenanceKeyV1,
	).Scan(&existing); err == nil && existing != "" {
		return DBMaintenanceReport{Skipped: true}, nil
	}

	prunerDel, err := deleteLegacyPrunerRowsTx(ctx, tx)
	if err != nil {
		return DBMaintenanceReport{}, err
	}
	report.PrunerDeleted = prunerDel

	staleDel, err := deleteStaleEpochRowsTx(ctx, tx)
	if err != nil {
		return DBMaintenanceReport{}, err
	}
	report.StaleEpochDeleted = staleDel

	toolsCompacted, bytesSaved, err := compactLegacyToolPayloadsTx(ctx, tx)
	if err != nil {
		return DBMaintenanceReport{}, err
	}
	report.ToolsCompacted = toolsCompacted
	report.BytesSaved = bytesSaved

	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_chat_items_sequence;`); err != nil {
		return DBMaintenanceReport{}, fmt.Errorf("chat maintenance: drop redundant index: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO daemon_maintenance_meta (key, value, updated_at)
		VALUES (?, 'done', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		dbMaintenanceKeyV1, chatjournal.FormatTime(time.Now().UTC()),
	); err != nil {
		return DBMaintenanceReport{}, fmt.Errorf("chat maintenance: mark done: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return DBMaintenanceReport{}, fmt.Errorf("chat maintenance: commit: %w", err)
	}

	_, _ = db.ExecContext(ctx, "PRAGMA incremental_vacuum;")
	_, _ = db.ExecContext(ctx, "PRAGMA optimize;")
	return report, nil
}

func (s *Service) RunIdleDBMaintenance(ctx context.Context) (DBMaintenanceReport, error) {
	if s == nil || s.db == nil {
		return DBMaintenanceReport{Skipped: true}, nil
	}
	return RunIdleDBMaintenance(ctx, s.db)
}

func deleteLegacyPrunerRowsTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	type itemKey struct {
		sessionID string
		epoch     string
		itemID    string
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT session_id, epoch, item_id, payload_json
		FROM chat_items
		WHERE kind = 'status' AND payload_json LIKE '%pruner:%'`)
	if err != nil {
		return 0, fmt.Errorf("chat maintenance: query pruner rows: %w", err)
	}
	var targets []itemKey
	for rows.Next() {
		var k itemKey
		var payload string
		if err := rows.Scan(&k.sessionID, &k.epoch, &k.itemID, &payload); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("chat maintenance: scan pruner row: %w", err)
		}
		var p struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(payload), &p) == nil && isTransientDiagnosticNotice(strings.TrimSpace(p.Text)) {
			targets = append(targets, k)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("chat maintenance: iterate pruner rows: %w", err)
	}
	_ = rows.Close()
	if len(targets) == 0 {
		return 0, nil
	}

	stmt, err := tx.PrepareContext(ctx, `
		DELETE FROM chat_items WHERE session_id = ? AND epoch = ? AND item_id = ?`)
	if err != nil {
		return 0, fmt.Errorf("chat maintenance: prepare pruner delete: %w", err)
	}
	defer stmt.Close()

	var deleted int64
	for _, k := range targets {
		res, err := stmt.ExecContext(ctx, k.sessionID, k.epoch, k.itemID)
		if err != nil {
			return deleted, fmt.Errorf("chat maintenance: delete pruner row: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	return deleted, nil
}

func deleteStaleEpochRowsTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	tables := []string{
		"chat_items",
		"chat_events",
		"chat_item_tombstones",
		"chat_item_aliases",
		"chat_outline_cache",
		"chat_text_tail",
	}
	var total int64
	for _, tbl := range tables {
		res, err := tx.ExecContext(ctx, fmt.Sprintf(`
			DELETE FROM %s
			WHERE EXISTS (
				SELECT 1 FROM chat_state st
				WHERE st.session_id = %s.session_id
				  AND st.epoch <> ''
				  AND %s.epoch <> st.epoch
			)`, tbl, tbl, tbl))
		if err != nil {
			return total, fmt.Errorf("chat maintenance: delete stale epoch in %s: %w", tbl, err)
		}
		if n, _ := res.RowsAffected(); n > 0 && tbl == "chat_items" {
			total += n
		}
	}
	return total, nil
}

func compactLegacyToolPayloadsTx(ctx context.Context, tx *sql.Tx) (int64, int64, error) {
	type updateRow struct {
		sessionID string
		epoch     string
		itemID    string
		payload   string
		blob      []byte
		saved     int64
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT session_id, epoch, item_id, payload_json, output_blob
		FROM chat_items
		WHERE kind = 'tool-call' AND LENGTH(payload_json) > 1024`)
	if err != nil {
		return 0, 0, fmt.Errorf("chat maintenance: query tool payloads: %w", err)
	}
	var updates []updateRow
	for rows.Next() {
		var sid, ep, id, payload string
		var blob []byte
		if err := rows.Scan(&sid, &ep, &id, &payload, &blob); err != nil {
			_ = rows.Close()
			return 0, 0, fmt.Errorf("chat maintenance: scan tool payload: %w", err)
		}
		newPayload, newBlob, changed := compactStoredToolPayload(payload, blob)
		if !changed {
			continue
		}
		saved := int64(len(payload)+len(blob)) - int64(len(newPayload)+len(newBlob))
		if saved < 0 {
			saved = 0
		}
		updates = append(updates, updateRow{
			sessionID: sid,
			epoch:     ep,
			itemID:    id,
			payload:   newPayload,
			blob:      newBlob,
			saved:     saved,
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, fmt.Errorf("chat maintenance: iterate tool payloads: %w", err)
	}
	_ = rows.Close()
	if len(updates) == 0 {
		return 0, 0, nil
	}

	stmt, err := tx.PrepareContext(ctx, `
		UPDATE chat_items
		SET payload_json = ?, output_blob = ?
		WHERE session_id = ? AND epoch = ? AND item_id = ?`)
	if err != nil {
		return 0, 0, fmt.Errorf("chat maintenance: prepare tool compact: %w", err)
	}
	defer stmt.Close()

	var count, totalSaved int64
	for _, u := range updates {
		if _, err := stmt.ExecContext(ctx, u.payload, u.blob, u.sessionID, u.epoch, u.itemID); err != nil {
			return count, totalSaved, fmt.Errorf("chat maintenance: update tool payload: %w", err)
		}
		count++
		totalSaved += u.saved
	}
	return count, totalSaved, nil
}

func compactStoredToolPayload(oldPayload string, existingBlob []byte) (string, []byte, bool) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(oldPayload), &rawMap); err != nil || len(rawMap) == 0 {
		return oldPayload, existingBlob, false
	}

	readStr := func(keys ...string) string {
		for _, k := range keys {
			if raw, ok := rawMap[k]; ok {
				var s string
				if json.Unmarshal(raw, &s) == nil && s != "" {
					return s
				}
			}
		}
		return ""
	}
	readRaw := func(keys ...string) json.RawMessage {
		for _, k := range keys {
			if raw, ok := rawMap[k]; ok && len(bytes.TrimSpace(raw)) > 0 {
				return raw
			}
		}
		return nil
	}

	toolName := strings.TrimSpace(readStr("tool_name", "toolName"))
	output := readStr("output")
	textField := readStr("text")
	diffPatch := readStr("diff_patch", "diffPatch")
	rawOutput := readRaw("raw_output", "rawOutput")
	rawInput := readRaw("raw_input", "rawInput")

	effectiveOutput := output
	if strings.TrimSpace(effectiveOutput) == "" {
		effectiveOutput = extractRawOutputText(rawOutput)
	}
	if strings.TrimSpace(effectiveOutput) == "" && len(textField) > maxToolTextDuplicateBytes {
		cand := textField
		if toolName != "" && strings.HasPrefix(cand, toolName+"\n") {
			cand = cand[len(toolName)+1:]
		}
		if cand != toolName {
			effectiveOutput = cand
		}
	}

	outBlob := existingBlob
	previewOutput := effectiveOutput
	outputTruncated := false
	if len(outBlob) == 0 && len(effectiveOutput) > maxInlineToolOutputBytes {
		if compressed := chatjournal.CompressOutputBlob(effectiveOutput); len(compressed) > 0 {
			outBlob = compressed
		}
		previewOutput = truncateToolOutputHeadTail(effectiveOutput, toolPreviewHeadBytes, toolPreviewTailBytes)
		outputTruncated = true
	} else if len(outBlob) > 0 {
		if len(previewOutput) > toolPreviewHeadBytes+toolPreviewTailBytes+128 {
			previewOutput = truncateToolOutputHeadTail(previewOutput, toolPreviewHeadBytes, toolPreviewTailBytes)
		}
		outputTruncated = true
	}

	if previewOutput != "" {
		if b, err := json.Marshal(previewOutput); err == nil {
			rawMap["output"] = b
		}
	}
	if outputTruncated {
		rawMap["output_truncated"] = json.RawMessage("true")
	}
	if len(previewOutput) > maxToolTextDuplicateBytes {
		delete(rawMap, "text")
	}
	if len(rawOutput) > 0 {
		compactedOut := compactRawToolOutput(rawOutput, effectiveOutput, diffPatch)
		delete(rawMap, "rawOutput")
		if len(compactedOut) == 0 {
			delete(rawMap, "raw_output")
		} else {
			rawMap["raw_output"] = compactedOut
		}
	}
	if len(rawInput) > maxInlineToolInputBytes {
		compactedIn := compactRawToolInput(rawInput)
		delete(rawMap, "rawInput")
		if len(compactedIn) == 0 {
			delete(rawMap, "raw_input")
		} else {
			rawMap["raw_input"] = compactedIn
		}
	}
	if len(diffPatch) > maxInlineToolDiffBytes {
		if b, err := json.Marshal(compactToolDiffPatch(diffPatch)); err == nil {
			delete(rawMap, "diffPatch")
			rawMap["diff_patch"] = b
		}
	}

	encoded, err := json.Marshal(rawMap)
	if err != nil {
		return oldPayload, existingBlob, false
	}
	newPayload := string(encoded)
	if len(newPayload) >= len(oldPayload) && !(len(outBlob) > 0 && len(existingBlob) == 0) {
		return oldPayload, existingBlob, false
	}
	return newPayload, outBlob, true
}
