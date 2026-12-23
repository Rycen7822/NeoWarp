package migrations_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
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

func TestMigrationsApplyIdempotentAllLiveTablesAndForeignKeysClean(t *testing.T) {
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

	var userVer int
	if err := db.QueryRow(`PRAGMA user_version;`).Scan(&userVer); err != nil {
		t.Fatalf("PRAGMA user_version: %v", err)
	}
	if userVer != migrations.LatestVersion {
		t.Fatalf("PRAGMA user_version = %d, want %d", userVer, migrations.LatestVersion)
	}

	expectedTables := []string{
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
		t.Fatalf("table count = %d (%v), want %d", len(got), got, len(expectedTables))
	}
	for _, want := range expectedTables {
		if !got[want] {
			t.Errorf("missing expected table %q", want)
		}
	}

	fkRows, err := db.Query(`PRAGMA foreign_key_check;`)
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatal("expected zero foreign_key_check violations")
	}
}

func TestFoldedColumnsTriggersConstraintsAndConcurrentApply(t *testing.T) {
	db := openTestSQLite(t)
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	const now = "2026-12-21T09:00:00Z"

	if _, err := db.Exec(
		`INSERT INTO chat_sessions (id, workspace_dir, provider_kind, title, created_at, updated_at)
		 VALUES ('s-1', 'D:\dev\NeoWarp', 'codex', 'Test', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert chat_session: %v", err)
	}
	var wsID, envID string
	if err := db.QueryRow(`SELECT workspace_id, env_id FROM chat_sessions WHERE id = 's-1'`).Scan(&wsID, &envID); err != nil {
		t.Fatalf("select folded chat_sessions columns: %v", err)
	}
	if wsID != "" || envID != "local" {
		t.Fatalf("chat_sessions defaults = (%q, %q), want ('', 'local')", wsID, envID)
	}

	if _, err := db.Exec(
		`INSERT INTO chat_items (
			session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
			kind, role, lifecycle_state, payload_json, created_at, updated_at
		) VALUES ('s-1', 'ep-1', 'it-1', 1, 1, 1, 'turn-1', 'message', 'assistant', 'running', '{"text":"hi"}', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert chat_item: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_text_tail (
			session_id, epoch, item_id, seq, delta_text, saved_chars, folded_chars, saved_hash, skeleton, turn_item_id
		) VALUES ('s-1', 'ep-1', 'it-1', 1, ' world', 2, 0, 'h1', 'sk', 'turn-1')`,
	); err != nil {
		t.Fatalf("insert chat_text_tail: %v", err)
	}
	if _, err := db.Exec(
		`UPDATE chat_items SET payload_json = '{"text":"hi world"}' WHERE session_id = 's-1' AND epoch = 'ep-1' AND item_id = 'it-1'`,
	); err != nil {
		t.Fatalf("update payload_json: %v", err)
	}
	var tailCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_text_tail WHERE item_id = 'it-1'`).Scan(&tailCount); err != nil || tailCount != 0 {
		t.Fatalf("expected trigger to clear chat_text_tail, got count=%d err=%v", tailCount, err)
	}

	if _, err := db.Exec(
		`INSERT INTO bots (id, slug, name, agent, folder, created_at, updated_at)
		 VALUES ('bot-1', 'reviewer', 'Reviewer', 'codex', 'reviewer', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	var lookAround, tidyUp, skillLearning int
	if err := db.QueryRow(
		`SELECT look_around_enabled, tidy_up_enabled, skill_learning_enabled FROM bots WHERE id = 'bot-1'`,
	).Scan(&lookAround, &tidyUp, &skillLearning); err != nil || lookAround != 0 || tidyUp != 0 || skillLearning != 0 {
		t.Fatalf("folded bots columns = (%d,%d,%d,%v), want all 0", lookAround, tidyUp, skillLearning, err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_skill_proposals (id, bot_id, skill_name, summary, content_md, status, created_at)
		 VALUES ('sp-1', 'bot-1', 'lint-fix', 'Fix lints', '# Skill', 'pending', ?)`, now,
	); err != nil {
		t.Fatalf("insert bot_skill_proposal: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO bot_skill_proposals (id, bot_id, skill_name, summary, content_md, status, created_at)
		 VALUES ('sp-dup', 'bot-1', 'lint-fix', 'Dup', '# Skill', 'pending', ?)`, now,
	); err == nil {
		t.Fatal("expected unique index violation on duplicate pending skill proposal")
	}

	if _, err := db.Exec(`PRAGMA user_version = 999;`); err != nil {
		t.Fatalf("set future user_version: %v", err)
	}
	if _, err := migrations.Apply(db); !errors.Is(err, migrations.ErrUnknownSchemaVersion) {
		t.Fatalf("Apply on future user_version = %v, want ErrUnknownSchemaVersion", err)
	}

	concPath := filepath.Join(t.TempDir(), "concurrent.db")
	concDB, err := sql.Open("sqlite", concPath)
	if err != nil {
		t.Fatalf("open concurrent sqlite: %v", err)
	}
	defer concDB.Close()
	concDB.SetMaxOpenConns(4)
	if _, err := concDB.Exec(`PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;`); err != nil {
		t.Fatalf("pragmas: %v", err)
	}

	const workers = 4
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, aErr := migrations.Apply(concDB)
			errs <- aErr
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for aErr := range errs {
		if aErr != nil {
			t.Fatalf("concurrent Apply failed: %v", aErr)
		}
	}

	fkRows, err := db.Query(`PRAGMA foreign_key_check;`)
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatal("expected zero foreign_key_check violations after test mutations")
	}
}

func TestMigrationsUpgradeV1BotsTableAddsWorkEnvColumns(t *testing.T) {
	db := openTestSQLite(t)
	if _, err := db.Exec(`
		CREATE TABLE bots (
			id TEXT PRIMARY KEY,
			slug TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL,
			agent TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '',
			effort TEXT NOT NULL DEFAULT '',
			permission_mode TEXT NOT NULL DEFAULT 'ask',
			folder TEXT NOT NULL,
			allow_worker_approvals INTEGER NOT NULL DEFAULT 0,
			cli_home_overrides_json TEXT NOT NULL DEFAULT '{}',
			paused INTEGER NOT NULL DEFAULT 0,
			template_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			look_around_enabled INTEGER NOT NULL DEFAULT 0,
			tidy_up_enabled INTEGER NOT NULL DEFAULT 0,
			skill_learning_enabled INTEGER NOT NULL DEFAULT 0
		);
		INSERT INTO bots (id, slug, name, agent, folder, created_at, updated_at)
		VALUES ('bot-legacy', 'legacy', 'Legacy', 'codex', '/tmp/legacy', '2026-12-20T00:00:00Z', '2026-12-20T00:00:00Z');
		PRAGMA user_version = 1;
	`); err != nil {
		t.Fatalf("seed v1 bots table: %v", err)
	}

	ver, err := migrations.Apply(db)
	if err != nil {
		t.Fatalf("migrations.Apply(v1->v2): %v", err)
	}
	if ver != migrations.LatestVersion {
		t.Fatalf("upgraded version = %d, want %d", ver, migrations.LatestVersion)
	}

	var envID, workingDir, runtimeEnv string
	if err := db.QueryRow(`SELECT env_id, working_dir, runtime_env FROM bots WHERE id = 'bot-legacy'`).
		Scan(&envID, &workingDir, &runtimeEnv); err != nil {
		t.Fatalf("query upgraded bots columns: %v", err)
	}
	if envID != "" || workingDir != "" || runtimeEnv != "" {
		t.Fatalf("expected empty default work env columns, got (%q, %q, %q)", envID, workingDir, runtimeEnv)
	}
}
