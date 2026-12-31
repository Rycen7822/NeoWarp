package migrations

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
)

// LatestVersion is the current PRAGMA user_version for factory control.db.
const LatestVersion = 1

// ErrUnsupportedSchemaVersion indicates the database schema is newer than this binary.
var ErrUnsupportedSchemaVersion = errors.New("migrations: unsupported schema version")

//go:embed schema.sql
var schemaV1 string

var secondaryIndexChecks = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN (
	'idx_blueprint_runs_factory_created',
	'idx_stage_runs_blueprint_ordinal',
	'idx_stage_runs_agent_started',
	'idx_approvals_factory_created',
	'idx_approvals_blueprint_pending',
	'idx_budget_incidents_approval',
	'idx_stage_checkpoints_stage'
)`

var secondaryIndexDDLs = []string{
	`CREATE INDEX IF NOT EXISTS idx_blueprint_runs_factory_created
		ON blueprint_runs(factory_id, created_at_ms DESC, id DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_stage_runs_blueprint_ordinal
		ON stage_runs(blueprint_run_id, ordinal, id)
		WHERE blueprint_run_id IS NOT NULL;`,
	`CREATE INDEX IF NOT EXISTS idx_stage_runs_agent_started
		ON stage_runs(factory_id, agent_id, started_at_ms DESC, id DESC)
		WHERE started_at_ms IS NOT NULL;`,
	`CREATE INDEX IF NOT EXISTS idx_approvals_factory_created
		ON approvals(factory_id, created_at_ms DESC, id DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_approvals_blueprint_pending
		ON approvals(blueprint_run_id)
		WHERE blueprint_run_id IS NOT NULL AND status = 'pending';`,
	`CREATE INDEX IF NOT EXISTS idx_budget_incidents_approval
		ON budget_incidents(approval_id)
		WHERE approval_id IS NOT NULL AND status = 'open';`,
	`CREATE INDEX IF NOT EXISTS idx_stage_checkpoints_stage
		ON stage_checkpoints(blueprint_run_id, stage_run_id, created_at_ms DESC, id DESC);`,
}

// SchemaSQL returns the embedded DDL for schema version 1.
func SchemaSQL() string {
	return schemaV1
}

// Apply idempotently upgrades control.db to LatestVersion using a single IMMEDIATE tx.
func Apply(ctx context.Context, conn *sql.Conn) (int, error) {
	var current int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&current); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	if current > LatestVersion {
		return current, fmt.Errorf("%w: db=%d supported=%d", ErrUnsupportedSchemaVersion, current, LatestVersion)
	}
	if current == LatestVersion {
		if err := ensureSecondaryIndexes(ctx, conn); err != nil {
			return current, err
		}
		return current, nil
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA temp_store = FILE;"); err != nil {
		return 0, fmt.Errorf("set migration temp_store=FILE: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "PRAGMA temp_store = MEMORY;")
	}()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
		return 0, fmt.Errorf("begin migration tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
		}
	}()

	if _, err := conn.ExecContext(ctx, schemaV1); err != nil {
		return 0, fmt.Errorf("apply schema v1: %w", err)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", LatestVersion)); err != nil {
		return 0, fmt.Errorf("set user_version: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
		return 0, fmt.Errorf("commit migration tx: %w", err)
	}
	committed = true

	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check;")
	if err != nil {
		return 0, fmt.Errorf("foreign_key_check: %w", err)
	}
	hasFKViol := rows.Next()
	_ = rows.Close()
	if hasFKViol {
		return 0, errors.New("migrations: foreign_key_check failed after schema apply")
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA optimize;"); err != nil {
		return 0, fmt.Errorf("post-migration optimize: %w", err)
	}
	return LatestVersion, nil
}

func ensureSecondaryIndexes(ctx context.Context, conn *sql.Conn) error {
	var existing int
	if err := conn.QueryRowContext(ctx, secondaryIndexChecks).Scan(&existing); err != nil {
		return fmt.Errorf("check secondary indexes: %w", err)
	}
	if existing >= len(secondaryIndexDDLs) {
		return nil
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
		return fmt.Errorf("begin secondary index tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
		}
	}()
	for _, ddl := range secondaryIndexDDLs {
		if _, err := conn.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("create secondary index: %w", err)
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
		return fmt.Errorf("commit secondary index tx: %w", err)
	}
	committed = true
	_, _ = conn.ExecContext(ctx, "PRAGMA optimize;")
	return nil
}
