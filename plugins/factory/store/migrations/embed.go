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
