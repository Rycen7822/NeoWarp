package migrations_test

import (
	"database/sql"
	"errors"
	"path/filepath"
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

func TestInitialMigrationCreatesExact13CoreTablesAndLedger(t *testing.T) {
	db := openTestSQLite(t)

	ver, err := migrations.Apply(db)
	if err != nil {
		t.Fatalf("migrations.Apply(1st): %v", err)
	}
	if ver != migrations.LatestVersion {
		t.Fatalf("schema version = %d, want %d", ver, migrations.LatestVersion)
	}

	// Re-running Apply is idempotent.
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
		"research_specs",
		"research_runs",
		"metrics",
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

	// 1. operations UNIQUE(operation_id) constraint.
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

	// 2. FK rejection: orphan task for missing goal must fail.
	if _, err := db.Exec(
		`INSERT INTO tasks (task_id, goal_id, kind, state, created_at, updated_at)
		 VALUES ('t-orphan', 'missing-goal', 'code', 'queued', ?, ?)`,
		now, now,
	); err == nil {
		t.Fatal("expected FK failure inserting task for missing goal")
	}

	// 3. Invalid task state rejected by CHECK constraint.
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

	// 4. Valid task + attempt + lease + outbox + events dedup + research chain.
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
	// Second concurrent active lease on same GPU resource_id is rejected by partial unique index.
	if _, err := db.Exec(
		`INSERT INTO leases (lease_id, resource_id, resource_kind, task_id, owner, fence_token, state, acquired_at, deadline_at)
		 VALUES ('l-2', 'GPU-1', 'gpu', 't-1', 'neowarpd', 2, 'active', ?, ?)`,
		now, now,
	); err == nil {
		t.Fatal("expected unique index violation for overlapping active GPU lease")
	}

	// events (source, source_seq, schema_version) deduplication.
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

	// research_specs rejects dirty_patch snapshot_mode.
	if _, err := db.Exec(
		`INSERT INTO research_specs (
			spec_id, goal_id, question_id, question_text, hypothesis_id, hypothesis_statement,
			controlled_variable, falsification_criteria, stop_rule, snapshot_mode, snapshot_ref,
			env_fingerprint_json, created_at
		) VALUES ('sp-bad', 'g-1', 'q1', 'Q?', 'h1', 'H', 'lr', 'acc<0.9', '3 runs', 'dirty_patch', 'diff', '{}', ?)`,
		now,
	); err == nil {
		t.Fatal("expected CHECK constraint rejecting snapshot_mode='dirty_patch'")
	}

	if _, err := db.Exec(
		`INSERT INTO research_specs (
			spec_id, goal_id, question_id, question_text, hypothesis_id, hypothesis_statement,
			controlled_variable, falsification_criteria, stop_rule, snapshot_mode, snapshot_ref,
			env_fingerprint_json, created_at
		) VALUES ('sp-1', 'g-1', 'q1', 'Q?', 'h1', 'H', 'lr', 'acc<0.9', '3 runs', 'exp_ref', 'refs/neowarp/exp/run-1', '{}', ?)`,
		now,
	); err != nil {
		t.Fatalf("insert valid research_spec: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO research_runs (
			run_id, spec_id, task_id, status, snapshot_ref, env_fingerprint_json, started_at
		) VALUES ('run-1', 'sp-1', 't-1', 'succeeded', 'refs/neowarp/exp/run-1', '{}', ?)`,
		now,
	); err != nil {
		t.Fatalf("insert research_run: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO artifacts (
			artifact_id, goal_id, task_id, run_id, kind, rel_path, size_bytes, sha256, created_at
		) VALUES ('art-1', 'g-1', 't-1', 'run-1', 'summary_json', 'runs/run-1/summary.json', 128, 'deadbeef', ?)`,
		now,
	); err != nil {
		t.Fatalf("insert artifact: %v", err)
	}
	// Link conclusion with separate experimental_observation and model_interpretation.
	if _, err := db.Exec(
		`UPDATE research_runs
		 SET conclusion_id = 'conc-1',
		     conclusion_artifact_id = 'art-1',
		     experimental_observation = 'val_loss dropped from 0.45 to 0.38',
		     model_interpretation = 'lower lr reduced late-epoch oscillation'
		 WHERE run_id = 'run-1'`,
	); err != nil {
		t.Fatalf("update research_run conclusion: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO metrics (run_id, artifact_id, name, step, value, is_nan, source, recorded_at)
		 VALUES ('run-1', 'art-1', 'val_loss', 100, 0.38, 0, 'metrics_jsonl', ?)`,
		now,
	); err != nil {
		t.Fatalf("insert metric: %v", err)
	}

	// RESTRICT prevents deleting an artifact still cited by a conclusion or an operation cited by a task.
	if _, err := db.Exec(`DELETE FROM artifacts WHERE artifact_id = 'art-1'`); err == nil {
		t.Fatal("expected FK RESTRICT preventing deletion of conclusion-referenced artifact")
	}
	if _, err := db.Exec(`DELETE FROM operations WHERE operation_id = 'op-1'`); err == nil {
		t.Fatal("expected FK RESTRICT preventing deletion of task-referenced operation")
	}

	// CASCADE: deleting goal removes dependent tasks, leases, events, research_specs, runs, artifacts, metrics.
	if _, err := db.Exec(`DELETE FROM goals WHERE goal_id = 'g-1'`); err != nil {
		t.Fatalf("delete goal cascade: %v", err)
	}
	for _, tbl := range []string{"tasks", "leases", "events", "research_specs", "research_runs", "artifacts", "metrics"} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if count != 0 {
			t.Errorf("expected table %s to be empty after goal cascade delete, got %d rows", tbl, count)
		}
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
