package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

func seedAll24TablesForPGExport(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	now := int64(1_700_000_000_000)

	facID := model.NewUUIDv7()
	projID := model.NewUUIDv7()
	agentID := model.NewUUIDv7()
	defID := model.NewUUIDv7()
	issueID := model.NewUUIDv7()
	bpRunID := model.NewUUIDv7()
	stageRunID := model.NewUUIDv7()
	wakeupID := model.NewUUIDv7()
	sessionID := model.NewUUIDv7()
	polID := model.NewUUIDv7()
	resID := model.NewUUIDv7()
	costID := model.NewUUIDv7()
	apprID := model.NewUUIDv7()
	incID := model.NewUUIDv7()
	wdID := model.NewUUIDv7()
	ckptID := model.NewUUIDv7()
	prID := model.NewUUIDv7()
	scID := model.NewUUIDv7()

	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		stmts := []struct {
			q    string
			args []any
		}{
			{
				`INSERT INTO factories (id, name, issue_prefix, created_at_ms, updated_at_ms) VALUES (?, ?, ?, ?, ?)`,
				[]any{facID, "PG\tEscape\nFactory", "PGE", now, now},
			},
			{
				`INSERT INTO projects (id, factory_id, name, workspace_policy_jsonb, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, jsonb(?), ?, ?)`,
				[]any{projID, facID, "core-repo", `{"branch":"main","path":"C:\\work"}`, now, now},
			},
			{
				`INSERT INTO agents (id, factory_id, name, created_at_ms, updated_at_ms) VALUES (?, ?, ?, ?, ?)`,
				[]any{agentID, facID, "coder-1", now, now},
			},
			{
				`INSERT INTO controller_instances (boot_id, process_space, pid, started_at_ms, renewed_at_ms, lease_expires_at_ms)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				[]any{"boot-pg-1", "local-1", 1234, now, now, now + 90_000},
			},
			{
				`INSERT INTO blueprint_definitions (id, factory_id, name, schema_version, content_sha256, compiled_ir_jsonb, created_at_ms)
				 VALUES (?, ?, ?, '1.0.0', ?, jsonb(?), ?)`,
				[]any{defID, facID, "main-bp", strings.Repeat("a", 64), `{"stages":{"s1":{}}}`, now},
			},
			{
				`INSERT INTO issues (id, factory_id, project_id, identifier, title, title_norm, description, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, 'PGE-1', ?, 'fix quoting', ?, ?, ?)`,
				[]any{issueID, facID, projID, "Fix 'quoting' & tabs", "line1\nline2\\end", now, now},
			},
			{
				`INSERT INTO blueprint_runs (id, factory_id, project_id, issue_id, definition_id, blueprint_name, blueprint_version, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, ?, ?, 'main-bp', '1.0.0', ?, ?)`,
				[]any{bpRunID, facID, projID, issueID, defID, now, now},
			},
			{
				`INSERT INTO stage_runs (id, factory_id, blueprint_run_id, agent_id, issue_id, project_id, status, result_jsonb, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, ?, ?, ?, 'running', jsonb(?), ?, ?)`,
				[]any{stageRunID, facID, bpRunID, agentID, issueID, projID, `{"ok":true,"note":"a\tb"}`, now, now},
			},
			{
				`INSERT INTO agent_wakeup_requests (id, factory_id, agent_id, issue_id, source, run_id, requested_at_ms, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, ?, 'manual', ?, ?, ?, ?)`,
				[]any{wakeupID, facID, agentID, issueID, stageRunID, now, now, now},
			},
			{
				`UPDATE issues SET checkout_run_id = ?, execution_run_id = ? WHERE id = ?`,
				[]any{stageRunID, stageRunID, issueID},
			},
			{
				`UPDATE stage_runs SET wakeup_request_id = ? WHERE id = ?`,
				[]any{wakeupID, stageRunID},
			},
			{
				`INSERT INTO agent_task_sessions (id, factory_id, agent_id, adapter_type, task_key, config_fingerprint, last_run_id, created_at_ms, updated_at_ms)
				 VALUES (?, ?, ?, 'native', 'issue-1', 'fp-1', ?, ?, ?)`,
				[]any{sessionID, facID, agentID, stageRunID, now, now},
			},
			{
				`INSERT INTO budget_policies (id, factory_id, scope_type, scope_id, window_kind, weighted_tokens_limit, turns_limit, created_at_ms, updated_at_ms)
				 VALUES (?, ?, 'factory', ?, 'calendar_month_utc', 50000, 100, ?, ?)`,
				[]any{polID, facID, facID, now, now},
			},
			{
				`INSERT INTO budget_reservations (id, factory_id, run_id, agent_id, project_id, weighted_tokens_held, turns_held, created_at_ms)
				 VALUES (?, ?, ?, ?, ?, 1000, 1, ?)`,
				[]any{resID, facID, stageRunID, agentID, projID, now},
			},
			{
				`INSERT INTO cost_events (
				     id, factory_id, agent_id, project_id, issue_id, stage_run_id, provider, model,
				     cost_status, weighted_tokens, turns_delta, cost_micro_cents, occurred_at_ms, created_at_ms
				 ) VALUES (?, ?, ?, ?, ?, ?, 'anthropic', 'claude', 'exact', 1000, 1, 50000, ?, ?)`,
				[]any{costID, facID, agentID, projID, issueID, stageRunID, now, now},
			},
			{
				`INSERT INTO approvals (
				     id, factory_id, blueprint_run_id, stage_run_id, type, risk_level, status,
				     decision_channel, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, ?, 'blueprint_human_gate', 'L3', 'approved', 'desktop', ?, ?)`,
				[]any{apprID, facID, bpRunID, stageRunID, now, now},
			},
			{
				`INSERT INTO budget_incidents (
				     id, factory_id, policy_id, scope_type, scope_id, metric, window_start_ms, window_end_ms,
				     threshold_type, amount_limit, amount_observed, approval_id, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, 'factory', ?, 'weighted_tokens', ?, ?, 'soft', 50000, 41000, ?, ?, ?)`,
				[]any{incID, facID, polID, facID, now - 1000, now + 1000, apprID, now, now},
			},
			{
				`INSERT INTO budget_resume_claims (run_id, factory_id, incident_id, actor_user_id, created_at_ms)
				 VALUES (?, ?, ?, 'human-ops', ?)`,
				[]any{stageRunID, facID, incID, now},
			},
			{
				`INSERT INTO automatic_run_brakes (factory_id, state, state_changed_at_ms, updated_at_ms)
				 VALUES (?, 'closed', ?, ?)`,
				[]any{facID, now, now},
			},
			{
				`INSERT INTO watchdog_decisions (id, factory_id, run_id, decision, created_at_ms)
				 VALUES (?, ?, ?, 'continue_snooze', ?)`,
				[]any{wdID, facID, stageRunID, now},
			},
			{
				`INSERT INTO activity_log (factory_id, actor_type, actor_id, run_id, action, entity_type, entity_id, details_jsonb, created_at_ms)
				 VALUES (?, 'user', 'human-ops', ?, 'issue.updated', 'issue', ?, jsonb(?), ?)`,
				[]any{facID, stageRunID, issueID, `{"k":"v"}`, now},
			},
			{
				`INSERT INTO stage_checkpoints (id, blueprint_run_id, stage_run_id, outcome, output_jsonb, created_at_ms)
				 VALUES (?, ?, ?, 'succeeded', jsonb(?), ?)`,
				[]any{ckptID, bpRunID, stageRunID, `{"done":true}`, now},
			},
			{
				`INSERT INTO effect_ledger (blueprint_run_id, stage_run_id, attempt_num, effect_kind, result_jsonb, created_at_ms)
				 VALUES (?, ?, 1, 'git_checkpoint', jsonb(?), ?)`,
				[]any{bpRunID, stageRunID, `{"sha":"abc"}`, now},
			},
			{
				`INSERT INTO event_claims (scope, claim_key, claimed_at_ms, expires_at_ms)
				 VALUES ('webhook', 'deliv-1', ?, ?)`,
				[]any{now, now + 60_000},
			},
			{
				`INSERT INTO pr_watches (id, factory_id, blueprint_run_id, repo, pr_number, head_sha, first_seen_at_ms, last_checked_at_ms)
				 VALUES (?, ?, ?, 'acme/core', 42, 'deadbeef', ?, ?)`,
				[]any{prID, facID, bpRunID, now, now},
			},
			{
				`INSERT INTO scorer_evaluations (id, factory_id, blueprint_run_id, stage_run_id, scorer_slug, label_value, score, passed, created_at_ms)
				 VALUES (?, ?, ?, ?, 'quality', 'pass', 0.95, 1, ?)`,
				[]any{scID, facID, bpRunID, stageRunID, now},
			},
		}
		for _, s := range stmts {
			if _, err := tx.ExecContext(wctx, s.q, s.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seedAll24TablesForPGExport: %v", err)
	}
}

func TestExportAll24TablesCopyInsertDeterminismAndCleanup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.OpenOptions{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	seedAll24TablesForPGExport(t, st)

	if len(TopologicalTables()) != 24 {
		t.Fatalf("TopologicalTables len = %d, want 24", len(TopologicalTables()))
	}

	outDir := t.TempDir()
	outSQL1 := filepath.Join(outDir, "export1.sql")
	outSQL2 := filepath.Join(outDir, "export2.sql")
	tmpDir := filepath.Join(outDir, "tmp")

	m1, err := Export(ctx, ExportOptions{
		Store:      st,
		OutputPath: outSQL1,
		Format:     FormatCopy,
		TempDir:    tmpDir,
	})
	if err != nil {
		t.Fatalf("Export 1 (copy): %v", err)
	}
	if m1.TotalTables != 24 || m1.TotalRows != 24 || m1.TargetDialect != "postgresql-17" {
		t.Fatalf("unexpected manifest 1: %+v", m1)
	}
	if m1.DurationMS >= 10_000 {
		t.Fatalf("export exceeded <10s target: %dms", m1.DurationMS)
	}

	m2, err := Export(ctx, ExportOptions{
		Store:      st,
		OutputPath: outSQL2,
		Format:     FormatCopy,
		TempDir:    tmpDir,
	})
	if err != nil {
		t.Fatalf("Export 2 (copy): %v", err)
	}
	if m1.OutputSHA256 != m2.OutputSHA256 {
		t.Fatalf("PG export output must be deterministic: %s != %s", m1.OutputSHA256, m2.OutputSHA256)
	}
	for i := range m1.Tables {
		if m1.Tables[i].RowCount != 1 || m1.Tables[i].SHA256 != m2.Tables[i].SHA256 {
			t.Fatalf("table %s manifest mismatch: %+v vs %+v", m1.Tables[i].Name, m1.Tables[i], m2.Tables[i])
		}
	}

	leftovers, err := os.ReadDir(tmpDir)
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("expected temp snapshot cleaned up on Windows, leftovers=%d err=%v", len(leftovers), err)
	}

	sqlBytes, err := os.ReadFile(outSQL1)
	if err != nil {
		t.Fatalf("read export1.sql: %v", err)
	}
	sqlText := string(sqlBytes)
	for _, want := range []string{
		"SET CONSTRAINTS ALL DEFERRED;",
		"CREATE TABLE IF NOT EXISTS factories",
		"DEFERRABLE INITIALLY DEFERRED",
		`COPY "factories"`,
		`PG\tEscape\nFactory`,
		`{"branch":"main","path":"C:\\\\work"}`,
		`\N`,
		"pg_get_serial_sequence('controller_instances', 'epoch')",
		"pg_get_serial_sequence('activity_log', 'id')",
		"COMMIT;",
	} {
		if !strings.Contains(sqlText, want) {
			t.Fatalf("export1.sql missing expected PG17 fragment %q", want)
		}
	}

	manifestBytes, err := os.ReadFile(outSQL1 + ".manifest.json")
	if err != nil {
		t.Fatalf("read manifest json: %v", err)
	}
	var parsed ExportManifest
	if err := json.Unmarshal(manifestBytes, &parsed); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if parsed.OutputSHA256 != m1.OutputSHA256 || parsed.TotalRows != 24 {
		t.Fatalf("parsed manifest mismatch: %+v", parsed)
	}

	var insBuf bytes.Buffer
	mIns, err := Export(ctx, ExportOptions{
		Store:  st,
		Writer: &insBuf,
		Format: FormatInsert,
	})
	if err != nil {
		t.Fatalf("Export (insert): %v", err)
	}
	if mIns.TotalRows != 24 || !strings.Contains(insBuf.String(), `INSERT INTO "factories"`) ||
		!strings.Contains(insBuf.String(), `'{"branch":"main","path":"C:\\work"}'::jsonb`) ||
		!strings.Contains(insBuf.String(), `'Fix ''quoting'' & tabs'`) {
		t.Fatalf("unexpected INSERT export output")
	}

	dbPath := st.Path()
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	var pathBuf bytes.Buffer
	mPath, err := Export(ctx, ExportOptions{
		SourceDBPath: dbPath,
		Writer:       &pathBuf,
		Format:       FormatCopy,
	})
	if err != nil || mPath.TotalRows != 24 || mPath.OutputSHA256 != m1.OutputSHA256 {
		t.Fatalf("SourceDBPath export mismatch: m=%+v err=%v", mPath, err)
	}
}
