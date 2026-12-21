package migrations_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

func openTestSQLite(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "automation.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close sqlite: %v", err)
		}
	})
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			t.Fatalf("exec %q: %v", pragma, err)
		}
	}
	return db
}

func TestMigrationsCreateAllCoreAndChatTablesIdempotently(t *testing.T) {
	db := openTestSQLite(t)

	ver, err := migrations.Apply(db)
	if err != nil {
		t.Fatalf("migrations.Apply(1st): %v", err)
	}
	if ver != migrations.LatestVersion {
		t.Fatalf("schema version = %d, want %d", ver, migrations.LatestVersion)
	}

	ver2, err := migrations.Apply(db)
	if err != nil {
		t.Fatalf("migrations.Apply(2nd): %v", err)
	}
	if ver2 != migrations.LatestVersion {
		t.Fatalf("idempotent schema version = %d, want %d", ver2, migrations.LatestVersion)
	}

	expectedTables := []string{
		"schema_migrations",
		"goals",
		"tasks",
		"task_attempts",
		"leases",
		"operations",
		"outbox",
		"events",
		"sessions",
		"approvals",
		"artifacts",
		"chat_sessions",
		"chat_command_receipts",
		"chat_state",
		"chat_items",
		"chat_text_tail",
		"chat_item_aliases",
		"chat_item_tombstones",
		"chat_outline_cache",
		"chat_events",
		"chat_submissions",
		"chat_queue_cards",
		"chat_queue_clear_members",
		"chat_edit_leases",
		"chat_attachment_claims",
		"chat_attachment_sweeps",
		"chat_rewind_checkpoints",
		"chat_model_catalog",
		"bots",
		"bot_sessions",
		"bot_items",
		"bot_item_counters",
		"bot_item_events",
		"bot_item_links",
		"bot_memory_history",
		"bot_skill_proposals",
		"bot_orchestration_runs",
		"bot_orchestration_messages",
		"bot_orchestration_deliveries",
		"bot_orchestration_receipts",
		"bot_worker_dispatches",
		"bot_worker_archives",
		"bot_groups",
		"bot_group_messages",
		"bot_group_operations",
		"bot_group_pending",
		"bot_schedules",
		"bot_pr_watches",
		"bot_audit_events",
		"runtime_environments",
		"projects",
		"project_host_setups",
		"workspaces",
	}

	got := make(map[string]bool)
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		got[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}

	if len(got) != len(expectedTables) {
		t.Fatalf("table count = %d (%v), want %d (%v)", len(got), got, len(expectedTables), expectedTables)
	}
	for _, want := range expectedTables {
		if !got[want] {
			t.Errorf("missing expected table %q", want)
		}
	}
}

func TestOperationsUniquenessEventsDedupAndForeignKeys(t *testing.T) {
	db := openTestSQLite(t)
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	now := "2026-12-12T02:00:00Z"

	if _, err := db.Exec(
		`INSERT INTO operations (operation_id, kind, payload_hash, state, created_at, updated_at)
		 VALUES ('op-1', 'runner.exec', 'sha256:aaa', 'pending', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert op-1: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO operations (operation_id, kind, payload_hash, state, created_at, updated_at)
		 VALUES ('op-1', 'runner.exec', 'sha256:bbb', 'pending', ?, ?)`,
		now, now,
	); err == nil {
		t.Fatal("expected UNIQUE(operation_id) violation on duplicate operation_id")
	}

	if _, err := db.Exec(
		`INSERT INTO tasks (task_id, goal_id, kind, state, created_at, updated_at)
		 VALUES ('t-orphan', 'missing-goal', 'code', 'queued', ?, ?)`,
		now, now,
	); err == nil {
		t.Fatal("expected FK failure inserting task for missing goal")
	}

	if _, err := db.Exec(
		`INSERT INTO goals (goal_id, workspace_id, title, state, created_at, updated_at)
		 VALUES ('g-1', 'ws-1', 'Ship P2', 'active', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert goal: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO tasks (task_id, goal_id, kind, state, created_at, updated_at)
		 VALUES ('t-bad-state', 'g-1', 'code', 'bogus_state', ?, ?)`,
		now, now,
	); err == nil {
		t.Fatal("expected CHECK constraint violation on invalid task state")
	}

	if _, err := db.Exec(
		`INSERT INTO tasks (task_id, goal_id, kind, state, fence_token, operation_id, created_at, updated_at)
		 VALUES ('t-1', 'g-1', 'experiment', 'running', 1, 'op-1', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert task t-1: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO leases (lease_id, resource_id, resource_kind, task_id, owner, fence_token, state, acquired_at, deadline_at)
		 VALUES ('l-1', 'GPU-1', 'gpu', 't-1', 'neowarpd', 1, 'active', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert active GPU lease: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO leases (lease_id, resource_id, resource_kind, task_id, owner, fence_token, state, acquired_at, deadline_at)
		 VALUES ('l-2', 'GPU-1', 'gpu', 't-1', 'neowarpd', 2, 'active', ?, ?)`,
		now, now,
	); err == nil {
		t.Fatal("expected unique index violation for overlapping active GPU lease")
	}

	if _, err := db.Exec(
		`INSERT INTO events (source, source_seq, schema_version, event_type, goal_id, task_id, payload_json, created_at)
		 VALUES ('runner-1', 10, 1, 'job.started', 'g-1', 't-1', '{}', ?)`,
		now,
	); err != nil {
		t.Fatalf("insert event: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO events (source, source_seq, schema_version, event_type, goal_id, task_id, payload_json, created_at)
		 VALUES ('runner-1', 10, 1, 'job.started', 'g-1', 't-1', '{}', ?)`,
		now,
	); err == nil {
		t.Fatal("expected UNIQUE(source, source_seq, schema_version) violation on duplicate event")
	}

	if _, err := db.Exec(
		`INSERT INTO artifacts (
			artifact_id, goal_id, task_id, kind, rel_path, size_bytes, sha256, created_at
		) VALUES ('art-1', 'g-1', 't-1', 'summary_json', 'runs/run-1/summary.json', 128, 'deadbeef', ?)`,
		now,
	); err != nil {
		t.Fatalf("insert artifact: %v", err)
	}

	if _, err := db.Exec(`DELETE FROM operations WHERE operation_id = 'op-1'`); err == nil {
		t.Fatal("expected FK RESTRICT preventing deletion of task-referenced operation")
	}

	if _, err := db.Exec(`DELETE FROM goals WHERE goal_id = 'g-1'`); err != nil {
		t.Fatalf("delete goal cascade: %v", err)
	}
	for _, tbl := range []string{"tasks", "leases", "events", "artifacts"} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if count != 0 {
			t.Errorf("expected table %s to be empty after goal cascade delete, got %d rows", tbl, count)
		}
	}
}

func TestMigration0007UpgradeFromV6DropsResearchTablesCleanly(t *testing.T) {
	db := openTestSQLite(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("All(): %v", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			checksum TEXT NOT NULL,
			applied_at TEXT NOT NULL
		);`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	const now = "2026-12-21T08:00:00Z"
	for _, m := range all {
		if m.Version > 6 {
			continue
		}
		if _, err := db.Exec(m.SQL); err != nil {
			t.Fatalf("apply v%d (%s): %v", m.Version, m.Name, err)
		}
		if _, err := db.Exec(
			`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
			m.Version, m.Name, m.Checksum, now,
		); err != nil {
			t.Fatalf("record v%d: %v", m.Version, err)
		}
	}

	if _, err := db.Exec(
		`INSERT INTO goals (goal_id, workspace_id, title, state, created_at, updated_at)
		 VALUES ('g-up', 'ws-1', 'Upgrade goal', 'active', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("seed goal: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO tasks (task_id, goal_id, kind, state, created_at, updated_at)
		 VALUES ('t-up', 'g-up', 'code', 'queued', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO research_specs (
			spec_id, goal_id, question_id, question_text, hypothesis_id, hypothesis_statement,
			controlled_variable, falsification_criteria, stop_rule, snapshot_mode, snapshot_ref,
			env_fingerprint_json, created_at
		) VALUES ('sp-up', 'g-up', 'q1', 'Q?', 'h1', 'H', 'lr', 'acc<0.9', '3 runs', 'exp_ref', 'refs/exp/1', '{}', ?)`,
		now,
	); err != nil {
		t.Fatalf("seed research_spec: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO research_runs (
			run_id, spec_id, task_id, status, snapshot_ref, env_fingerprint_json, started_at
		) VALUES ('run-up', 'sp-up', 't-up', 'succeeded', 'refs/exp/1', '{}', ?)`,
		now,
	); err != nil {
		t.Fatalf("seed research_run: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO artifacts (
			artifact_id, goal_id, task_id, run_id, kind, rel_path, size_bytes, sha256, created_at
		) VALUES ('art-up', 'g-up', 't-up', 'run-up', 'summary_json', 'runs/1/summary.json', 64, 'abc', ?)`,
		now,
	); err != nil {
		t.Fatalf("seed artifact: %v", err)
	}
	if _, err := db.Exec(
		`UPDATE research_runs SET conclusion_id = 'c1', conclusion_artifact_id = 'art-up' WHERE run_id = 'run-up'`,
	); err != nil {
		t.Fatalf("seed conclusion FK: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO metrics (run_id, artifact_id, name, step, value, is_nan, source, recorded_at)
		 VALUES ('run-up', 'art-up', 'loss', 1, 0.5, 0, 'metrics_jsonl', ?)`,
		now,
	); err != nil {
		t.Fatalf("seed metric: %v", err)
	}

	ver, err := migrations.Apply(db)
	if err != nil {
		t.Fatalf("migrations.Apply upgrade v6->v7: %v", err)
	}
	if ver != migrations.LatestVersion {
		t.Fatalf("upgraded version = %d, want %d", ver, migrations.LatestVersion)
	}
	for _, dropped := range []string{"research_specs", "research_runs", "metrics"} {
		var name string
		err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, dropped).Scan(&name)
		if err == nil {
			t.Fatalf("expected table %q dropped after migration 0007", dropped)
		}
	}
	var artCount int
	var runIDNull int
	if err := db.QueryRow(
		`SELECT COUNT(*), SUM(CASE WHEN run_id IS NULL THEN 1 ELSE 0 END) FROM artifacts WHERE artifact_id = 'art-up'`,
	).Scan(&artCount, &runIDNull); err != nil {
		t.Fatalf("query preserved artifact: %v", err)
	}
	if artCount != 1 || runIDNull != 1 {
		t.Fatalf("preserved artifact count=%d runIDNull=%d, want 1/1", artCount, runIDNull)
	}
	fkRows, err := db.Query(`PRAGMA foreign_key_check;`)
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatal("expected zero foreign_key_check violations after v6->v7 upgrade")
	}
	if _, err := db.Exec(`DELETE FROM artifacts WHERE artifact_id = 'art-up'`); err != nil {
		t.Fatalf("delete preserved artifact after migration 0007: %v", err)
	}
}

func TestUnknownFutureSchemaVersionRejected(t *testing.T) {
	db := openTestSQLite(t)
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO schema_migrations (version, name, checksum, applied_at)
		 VALUES (999, '0999_future.sql', 'abc', '2026-12-12T02:00:00Z')`,
	); err != nil {
		t.Fatalf("insert future schema row: %v", err)
	}
	if _, err := migrations.Apply(db); !errors.Is(err, migrations.ErrUnknownSchemaVersion) {
		t.Fatalf("expected ErrUnknownSchemaVersion, got %v", err)
	}
}

func TestChatJournalMigrationTriggersConstraintsAndCascade(t *testing.T) {
	db := openTestSQLite(t)
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	now := "2026-12-18T05:00:00Z"

	if _, err := db.Exec(
		`INSERT INTO chat_sessions (id, workspace_dir, provider_kind, title, created_at, updated_at)
		 VALUES ('s-1', 'D:\dev\NeoWarp', 'codex', 'Test', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert chat_session: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_state (session_id, epoch, last_sequence, permission_mode)
		 VALUES ('s-1', 'ep-1', 1, 'ask')`,
	); err != nil {
		t.Fatalf("insert chat_state: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_items (
			session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
			kind, role, lifecycle_state, payload_json, created_at, updated_at
		) VALUES ('s-1', 'ep-1', 'it-1', 1, 1, 1, 'turn-1', 'message', 'assistant', 'running', '{"text":"hi"}', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert chat_item it-1: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_text_tail (
			session_id, epoch, item_id, seq, delta_text, saved_chars, folded_chars, saved_hash, skeleton, turn_item_id
		) VALUES ('s-1', 'ep-1', 'it-1', 1, ' world', 2, 0, 'h1', 'sk', 'turn-1')`,
	); err != nil {
		t.Fatalf("insert chat_text_tail seq 1: %v", err)
	}

	if _, err := db.Exec(
		`UPDATE chat_items SET updated_at = ? WHERE session_id = 's-1' AND epoch = 'ep-1' AND item_id = 'it-1'`,
		"2026-12-18T05:01:00Z",
	); err != nil {
		t.Fatalf("update non-payload column: %v", err)
	}
	var tailCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_text_tail WHERE item_id = 'it-1'`).Scan(&tailCount); err != nil {
		t.Fatalf("count tail after non-payload update: %v", err)
	}
	if tailCount != 1 {
		t.Fatalf("tail count after non-payload update = %d, want 1", tailCount)
	}

	if _, err := db.Exec(
		`UPDATE chat_items SET payload_json = '{"text":"hi world"}' WHERE session_id = 's-1' AND epoch = 'ep-1' AND item_id = 'it-1'`,
	); err != nil {
		t.Fatalf("update payload_json: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_text_tail WHERE item_id = 'it-1'`).Scan(&tailCount); err != nil {
		t.Fatalf("count tail after payload update: %v", err)
	}
	if tailCount != 0 {
		t.Fatalf("AFTER UPDATE OF payload_json trigger did not clear tail rows: count=%d", tailCount)
	}

	if _, err := db.Exec(
		`INSERT INTO chat_text_tail (
			session_id, epoch, item_id, seq, delta_text, saved_chars, folded_chars, saved_hash, skeleton, turn_item_id
		) VALUES ('s-1', 'ep-1', 'it-1', 2, '!', 8, 0, 'h2', 'sk', 'turn-1')`,
	); err != nil {
		t.Fatalf("re-insert chat_text_tail: %v", err)
	}
	if _, err := db.Exec(
		`DELETE FROM chat_items WHERE session_id = 's-1' AND epoch = 'ep-1' AND item_id = 'it-1'`,
	); err != nil {
		t.Fatalf("delete chat_item: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_text_tail WHERE item_id = 'it-1'`).Scan(&tailCount); err != nil {
		t.Fatalf("count tail after item delete: %v", err)
	}
	if tailCount != 0 {
		t.Fatalf("AFTER DELETE trigger did not clear tail rows: count=%d", tailCount)
	}

	if _, err := db.Exec(
		`INSERT INTO chat_submissions (session_id, epoch, message_id, attempt_seq, current, dispatch_state, payload_json)
		 VALUES ('s-1', 'ep-1', 'm-1', 1, 1, 'pending', '{}')`,
	); err != nil {
		t.Fatalf("insert current submission: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_submissions (session_id, epoch, message_id, attempt_seq, current, dispatch_state, payload_json)
		 VALUES ('s-1', 'ep-1', 'm-1', 2, 1, 'pending', '{}')`,
	); err == nil {
		t.Fatal("expected partial unique index violation for duplicate current=1 submission")
	}
	if _, err := db.Exec(
		`INSERT INTO chat_submissions (session_id, epoch, message_id, attempt_seq, current, dispatch_state, payload_json)
		 VALUES ('s-1', 'ep-1', 'm-1', 0, 0, 'rejected', '{}')`,
	); err != nil {
		t.Fatalf("expected historical current=0 submission to succeed, got %v", err)
	}

	for i, status := range []string{"capturing", "ready", "missing", "error", "stale", "deleting"} {
		if _, err := db.Exec(
			`INSERT INTO chat_rewind_checkpoints (session_id, item_id, checkpoint_ref, cwd, status, captured_at)
			 VALUES ('s-1', ?, 'ref', 'D:\dev\NeoWarp', ?, ?)`,
			"cp-"+status+string(rune('0'+i)), status, now,
		); err != nil {
			t.Fatalf("insert rewind checkpoint status %q: %v", status, err)
		}
	}
	if _, err := db.Exec(
		`INSERT INTO chat_rewind_checkpoints (session_id, item_id, checkpoint_ref, cwd, status, captured_at)
		 VALUES ('s-1', 'cp-bad', 'ref', 'D:\dev\NeoWarp', 'bogus', ?)`,
		now,
	); err == nil {
		t.Fatal("expected CHECK violation on invalid rewind checkpoint status")
	}

	if _, err := db.Exec(
		`INSERT INTO chat_outline_cache (session_id, epoch, source_sequence, source_revision, budget_bytes, outline_json)
		 VALUES ('s-1', 'ep-1', 1, 1, 1024, '[]')`,
	); err != nil {
		t.Fatalf("insert chat_outline_cache: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_edit_leases (session_id, epoch, owner_id, caller_key, edit_id, message_id, card_fingerprint, expires_at)
		 VALUES ('s-1', 'ep-1', 'own-1', 'caller-1', 'ed-1', 'm-1', 'fp-1', ?)`,
		now,
	); err != nil {
		t.Fatalf("insert chat_edit_leases: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM chat_sessions WHERE id = 's-1'`); err != nil {
		t.Fatalf("delete chat_session cascade: %v", err)
	}
	for _, tbl := range []string{
		"chat_state",
		"chat_submissions",
		"chat_rewind_checkpoints",
		"chat_outline_cache",
		"chat_edit_leases",
	} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if count != 0 {
			t.Errorf("expected %s empty after chat_sessions cascade delete, got %d", tbl, count)
		}
	}
}

func TestBotsMigrationConstraintsAndCascade(t *testing.T) {
	db := openTestSQLite(t)
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	now := "2026-12-18T06:30:00Z"

	if _, err := db.Exec(
		`INSERT INTO chat_sessions (id, workspace_dir, provider_kind, created_at, updated_at)
		 VALUES ('cs-bot-1', 'D:\dev\NeoWarp', 'codex', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert chat_session: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bots (id, slug, name, agent, folder, created_at, updated_at)
		 VALUES ('bot-1', 'reviewer', 'Reviewer', 'codex', 'reviewer', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	var allowApprovals, lookAround, tidyUp, skillLearning int
	if err := db.QueryRow(
		`SELECT allow_worker_approvals, look_around_enabled, tidy_up_enabled, skill_learning_enabled FROM bots WHERE id = 'bot-1'`,
	).Scan(&allowApprovals, &lookAround, &tidyUp, &skillLearning); err != nil ||
		allowApprovals != 0 || lookAround != 0 || tidyUp != 0 || skillLearning != 0 {
		t.Fatalf("bot toggle defaults = (%d,%d,%d,%d,%v), want all 0", allowApprovals, lookAround, tidyUp, skillLearning, err)
	}
	if _, err := db.Exec(`UPDATE bots SET look_around_enabled = 2 WHERE id = 'bot-1'`); err == nil {
		t.Fatal("expected CHECK constraint violation on look_around_enabled=2")
	}
	if _, err := db.Exec(
		`INSERT INTO bot_sessions (bot_id, chat_session_id, is_home, kind, created_at)
		 VALUES ('bot-1', 'cs-bot-1', 1, 'home', ?)`, now,
	); err != nil {
		t.Fatalf("insert bot_session: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_items (uid, bot_id, number, title, status, last_activity_at, created_at, updated_at)
		 VALUES ('item-1', 'bot-1', 1, 'Audit PR', 'needs-you', ?, ?, ?)`, now, now, now,
	); err != nil {
		t.Fatalf("insert bot_item: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_items (uid, bot_id, number, title, status, last_activity_at, created_at, updated_at)
		 VALUES ('item-dup', 'bot-1', 1, 'Dup number', 'in-progress', ?, ?, ?)`, now, now, now,
	); err == nil {
		t.Fatal("expected UNIQUE violation reusing bot_items.number")
	}
	if _, err := db.Exec(
		`INSERT INTO bot_item_events (item_uid, kind, actor_json, mail_state, created_at)
		 VALUES ('item-1', 'comment', '{"kind":"owner"}', 'owed', ?)`, now,
	); err != nil {
		t.Fatalf("insert owed bot_item_event: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_item_events (item_uid, kind, actor_json, mail_state, created_at)
		 VALUES ('item-1', 'comment', '{}', 'bogus', ?)`, now,
	); err == nil {
		t.Fatal("expected CHECK violation on invalid mail_state")
	}
	if _, err := db.Exec(
		`INSERT INTO bot_orchestration_runs (id, bot_id, objective, coordinator_session_id, created_at, updated_at)
		 VALUES ('run-1', 'bot-1', 'Fix CI', 'cs-bot-1', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert bot_orchestration_run: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_worker_dispatches (dispatch_id, run_id, bot_id, item_uid, agent, state, auto_release_at, created_at, updated_at)
		 VALUES ('d-1', 'run-1', 'bot-1', 'item-1', 'codex', 'ready', ?, ?, ?)`, now, now, now,
	); err != nil {
		t.Fatalf("insert bot_worker_dispatch: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_worker_archives (dispatch_id, kind, content, created_at)
		 VALUES ('d-1', 'terminal_tail', 'all green', ?)`, now,
	); err != nil {
		t.Fatalf("insert bot_worker_archive: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_memory_history (id, bot_id, version, author_kind, change_json, created_at)
		 VALUES ('mh-1', 'bot-1', 1, 'bot', '{}', ?)`, now,
	); err != nil {
		t.Fatalf("insert bot_memory_history: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_skill_proposals (id, bot_id, skill_name, summary, content_md, status, created_at)
		 VALUES ('sp-1', 'bot-1', 'lint-fix', 'Fix lints', '# Skill', 'pending', ?)`, now,
	); err != nil {
		t.Fatalf("insert bot_skill_proposal: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_skill_proposals (id, bot_id, skill_name, summary, content_md, status, created_at)
		 VALUES ('sp-dup', 'bot-1', 'lint-fix', 'Dup pending', '# Skill', 'pending', ?)`, now,
	); err == nil {
		t.Fatal("expected unique index violation on duplicate pending skill proposal")
	}
	if _, err := db.Exec(
		`INSERT INTO bot_skill_proposals (id, bot_id, skill_name, summary, content_md, status, created_at)
		 VALUES ('sp-rej', 'bot-1', 'lint-fix', 'Rejected history', '# Skill', 'rejected', ?)`, now,
	); err != nil {
		t.Fatalf("non-pending duplicate skill_name must be allowed, got %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_audit_events (bot_id, initiator_kind, action, decision, created_at)
		 VALUES ('bot-1', 'look_around', 'read_repo', 'allow', ?)`, now,
	); err != nil {
		t.Fatalf("insert bot_audit_event: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_pr_watches (
			id, bot_id, repo_slug, pr_number, status, awaiting_push, draft,
			paused_reason, human_at, last_event_at, created_at, updated_at
		) VALUES ('prw-1', 'bot-1', 'org/repo', 12, 'watching', 1, 0, '', ?, ?, ?, ?)`,
		now, now, now, now,
	); err != nil {
		t.Fatalf("insert bot_pr_watch: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_pr_watches (
			id, bot_id, repo_slug, pr_number, status, draft, created_at, updated_at
		) VALUES ('prw-bad', 'bot-1', 'org/repo', 13, 'watching', 2, ?, ?)`,
		now, now,
	); err == nil {
		t.Fatal("expected CHECK constraint violation on invalid bot_pr_watches.draft=2")
	}

	if _, err := db.Exec(`DELETE FROM bots WHERE id = 'bot-1'`); err != nil {
		t.Fatalf("delete bot cascade: %v", err)
	}
	for _, tbl := range []string{
		"bot_sessions",
		"bot_items",
		"bot_item_events",
		"bot_memory_history",
		"bot_skill_proposals",
		"bot_orchestration_runs",
		"bot_worker_dispatches",
		"bot_worker_archives",
		"bot_pr_watches",
		"bot_audit_events",
	} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if count != 0 {
			t.Errorf("expected %s empty after bots cascade delete, got %d", tbl, count)
		}
	}
}

func TestMigrationsPreValidateAllChecksumsAndSerializeConcurrentApply(t *testing.T) {
	t.Run("checksum_mismatch_prevalidated_before_mutating_db", func(t *testing.T) {
		db := openTestSQLite(t)
		all, err := migrations.All()
		if err != nil || len(all) != migrations.LatestVersion {
			t.Fatalf("All() = (%d, %v), want %d", len(all), err, migrations.LatestVersion)
		}
		if _, err := db.Exec(`CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			checksum TEXT NOT NULL,
			applied_at TEXT NOT NULL
		)`); err != nil {
			t.Fatalf("create ledger: %v", err)
		}
		if _, err := db.Exec(all[0].SQL); err != nil {
			t.Fatalf("exec v1: %v", err)
		}
		now := "2026-12-18T10:00:00Z"
		if _, err := db.Exec(
			`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
			all[0].Version, all[0].Name, all[0].Checksum, now,
		); err != nil {
			t.Fatalf("insert v1 ledger: %v", err)
		}
		last := all[len(all)-1]
		if _, err := db.Exec(
			`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
			last.Version, last.Name, "tampered_checksum", now,
		); err != nil {
			t.Fatalf("insert tampered latest ledger: %v", err)
		}

		if _, err := migrations.Apply(db); !errors.Is(err, migrations.ErrChecksumMismatch) {
			t.Fatalf("Apply with tampered later checksum = %v, want ErrChecksumMismatch", err)
		}
		var rows int
		if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&rows); err != nil {
			t.Fatalf("count schema_migrations: %v", err)
		}
		if rows != 2 {
			t.Fatalf("schema_migrations rows mutated before checksum failure: got %d, want 2", rows)
		}
	})

	t.Run("concurrent_apply_on_fresh_db_is_serialized", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "concurrent.db")
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open sqlite: %v", err)
		}
		defer db.Close()
		db.SetMaxOpenConns(4)
		if _, err := db.Exec(`PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;`); err != nil {
			t.Fatalf("pragmas: %v", err)
		}

		const workers = 4
		start := make(chan struct{})
		errs := make(chan error, workers)
		vers := make(chan int, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				v, aErr := migrations.Apply(db)
				vers <- v
				errs <- aErr
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		close(vers)
		for aErr := range errs {
			if aErr != nil {
				t.Fatalf("concurrent Apply failed: %v", aErr)
			}
		}
		for v := range vers {
			if v != migrations.LatestVersion {
				t.Fatalf("concurrent Apply version = %d, want %d", v, migrations.LatestVersion)
			}
		}
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
			t.Fatalf("count schema_migrations: %v", err)
		}
		if count != migrations.LatestVersion {
			t.Fatalf("schema_migrations count = %d, want %d", count, migrations.LatestVersion)
		}
	})
}

func TestProjectsWorkspacesMigrationConstraintsAndCascade(t *testing.T) {
	db := openTestSQLite(t)
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	now := "2026-12-19T07:00:00Z"

	if _, err := db.Exec(
		`INSERT INTO runtime_environments (id, kind, label, created_at, updated_at)
		 VALUES ('local', 'local', 'Local Windows', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert env: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO projects (id, display_name, kind, icon_kind, icon_value, badge_color, created_at, updated_at)
		 VALUES ('p-1', 'NeoWarp', 'git', 'letters', 'NW', '#8b5cf6', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO project_host_setups (id, project_id, env_id, root_path, default_base_ref, created_at, updated_at)
		 VALUES ('hs-1', 'p-1', 'local', 'D:\dev\NeoWarp', 'main', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert host_setup: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO project_host_setups (id, project_id, env_id, root_path, created_at, updated_at)
		 VALUES ('hs-dup', 'p-1', 'local', 'D:\dev\Other', ?, ?)`, now, now,
	); err == nil {
		t.Fatal("expected UNIQUE(project_id, env_id) violation")
	}
	if _, err := db.Exec(
		`INSERT INTO workspaces (id, project_id, host_setup_id, env_id, path, branch, is_main, last_activity_at, created_at)
		 VALUES ('ws-1', 'p-1', 'hs-1', 'local', 'D:\dev\NeoWarp', 'main', 1, ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_sessions (id, workspace_dir, provider_kind, created_at, updated_at)
		 VALUES ('cs-ws-1', 'D:\dev\NeoWarp', 'codex', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("insert chat_session: %v", err)
	}
	var wsID, envID string
	if err := db.QueryRow(`SELECT workspace_id, env_id FROM chat_sessions WHERE id = 'cs-ws-1'`).Scan(&wsID, &envID); err != nil {
		t.Fatalf("select chat_session defaults: %v", err)
	}
	if wsID != "" || envID != "local" {
		t.Fatalf("chat_sessions defaults = (%q, %q), want ('', 'local')", wsID, envID)
	}

	if _, err := db.Exec(`DELETE FROM projects WHERE id = 'p-1'`); err != nil {
		t.Fatalf("delete project cascade: %v", err)
	}
	for _, tbl := range []string{"project_host_setups", "workspaces"} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if count != 0 {
			t.Errorf("expected %s empty after project cascade delete, got %d", tbl, count)
		}
	}
}
