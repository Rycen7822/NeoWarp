package migrations

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
)

// LatestVersion is the current PRAGMA user_version for factory control.db.
const LatestVersion = 1

// ErrUnsupportedSchemaVersion indicates the database schema is newer than this binary.
var ErrUnsupportedSchemaVersion = errors.New("migrations: unsupported schema version")

//go:embed schema.sql
var schemaV1 string

type secondaryIndex struct {
	name string
	ddl  string
}

var secondaryIndexes = []secondaryIndex{
	{
		name: "idx_blueprint_runs_factory_created",
		ddl:  `CREATE INDEX IF NOT EXISTS idx_blueprint_runs_factory_created ON blueprint_runs(factory_id, created_at_ms DESC, id DESC);`,
	},
	{
		name: "idx_stage_runs_blueprint_ordinal",
		ddl: `CREATE INDEX IF NOT EXISTS idx_stage_runs_blueprint_ordinal
			ON stage_runs(blueprint_run_id, ordinal, id) WHERE blueprint_run_id IS NOT NULL;`,
	},
	{
		name: "idx_stage_runs_agent_started",
		ddl: `CREATE INDEX IF NOT EXISTS idx_stage_runs_agent_started
			ON stage_runs(factory_id, agent_id, started_at_ms DESC, id DESC) WHERE started_at_ms IS NOT NULL;`,
	},
	{
		name: "idx_approvals_factory_created",
		ddl:  `CREATE INDEX IF NOT EXISTS idx_approvals_factory_created ON approvals(factory_id, created_at_ms DESC, id DESC);`,
	},
	{
		name: "idx_approvals_blueprint_pending",
		ddl: `CREATE INDEX IF NOT EXISTS idx_approvals_blueprint_pending
			ON approvals(blueprint_run_id) WHERE blueprint_run_id IS NOT NULL AND status = 'pending';`,
	},
	{
		name: "idx_budget_incidents_approval",
		ddl: `CREATE INDEX IF NOT EXISTS idx_budget_incidents_approval
			ON budget_incidents(approval_id) WHERE approval_id IS NOT NULL AND status = 'open';`,
	},
	{
		name: "idx_stage_checkpoints_stage",
		ddl: `CREATE INDEX IF NOT EXISTS idx_stage_checkpoints_stage
			ON stage_checkpoints(blueprint_run_id, stage_run_id, created_at_ms DESC, id DESC);`,
	},
}

var secondaryIndexCheckSQL = func() string {
	names := make([]string, len(secondaryIndexes))
	for i, idx := range secondaryIndexes {
		names[i] = "'" + idx.name + "'"
	}
	return "SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN (" + strings.Join(names, ",") + ")"
}()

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
		if err := ensureFactoryColumns(ctx, conn); err != nil {
			return current, err
		}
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

	if err := runImmediateTx(ctx, conn, "migration", func() error {
		if _, err := conn.ExecContext(ctx, schemaV1); err != nil {
			return fmt.Errorf("apply schema v1: %w", err)
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", LatestVersion)); err != nil {
			return fmt.Errorf("set user_version: %w", err)
		}
		return nil
	}); err != nil {
		return 0, err
	}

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

func ensureFactoryColumns(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, "PRAGMA table_info(factories);")
	if err != nil {
		return fmt.Errorf("inspect factories columns: %w", err)
	}
	hasRootDir := false
	for rows.Next() {
		var (
			cid     int
			name    string
			colType string
			notNull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan factories table_info: %w", err)
		}
		if name == "root_dir" {
			hasRootDir = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if hasRootDir {
		return nil
	}
	return runImmediateTx(ctx, conn, "add factories.root_dir", func() error {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE factories ADD COLUMN root_dir TEXT NOT NULL DEFAULT '';`); err != nil {
			return fmt.Errorf("add factories.root_dir: %w", err)
		}
		return nil
	})
}

func ensureSecondaryIndexes(ctx context.Context, conn *sql.Conn) error {
	var existing int
	if err := conn.QueryRowContext(ctx, secondaryIndexCheckSQL).Scan(&existing); err != nil {
		return fmt.Errorf("check secondary indexes: %w", err)
	}
	if existing >= len(secondaryIndexes) {
		return nil
	}
	if err := runImmediateTx(ctx, conn, "secondary index", func() error {
		for _, idx := range secondaryIndexes {
			if _, err := conn.ExecContext(ctx, idx.ddl); err != nil {
				return fmt.Errorf("create secondary index: %w", err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	_, _ = conn.ExecContext(ctx, "PRAGMA optimize;")
	return nil
}

func runImmediateTx(ctx context.Context, conn *sql.Conn, label string, fn func() error) error {
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
		return fmt.Errorf("begin %s tx: %w", label, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
		}
	}()
	if err := fn(); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
		return fmt.Errorf("commit %s tx: %w", label, err)
	}
	committed = true
	return nil
}
