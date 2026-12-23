// Package migrations embeds and transactionally applies the automation.db SQLite schema.
package migrations

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"
)

// LatestVersion is the SQLite user_version applied by this binary.
const LatestVersion = 2

//go:embed schema.sql
var schemaSQL string

var ErrUnknownSchemaVersion = errors.New("migrations: database schema version exceeds supported binary")

// Apply idempotently ensures the embedded schema in an IMMEDIATE tx and sets user_version.
func Apply(db *sql.DB) (int, error) {
	if db == nil {
		return 0, errors.New("migrations: nil db")
	}

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("acquire migration conn: %w", err)
	}
	defer conn.Close()

	if err := beginImmediateWithRetry(ctx, conn); err != nil {
		return 0, fmt.Errorf("begin immediate migration tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	var current int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&current); err != nil {
		return 0, fmt.Errorf("query user_version: %w", err)
	}
	if current > LatestVersion {
		return current, fmt.Errorf("%w: db=%d binary=%d",
			ErrUnknownSchemaVersion, current, LatestVersion)
	}

	if _, err := conn.ExecContext(ctx, schemaSQL); err != nil {
		return current, fmt.Errorf("exec schema.sql: %w", err)
	}
	if err := ensureBotWorkEnvColumns(ctx, conn); err != nil {
		return current, err
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", LatestVersion)); err != nil {
		return current, fmt.Errorf("set user_version: %w", err)
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return current, fmt.Errorf("commit migrations: %w", err)
	}
	committed = true
	return LatestVersion, nil
}

func beginImmediateWithRetry(ctx context.Context, conn *sql.Conn) error {
	const maxAttempts = 40
	delay := 5 * time.Millisecond
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		_, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		if err == nil {
			return nil
		}
		lastErr = err
		if !isSQLiteBusyError(err) {
			return err
		}
		time.Sleep(delay)
		if delay < 100*time.Millisecond {
			delay *= 2
		}
	}
	return lastErr
}

func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "sqlite_busy") ||
		strings.Contains(lower, "database is locked") ||
		strings.Contains(lower, "database table is locked")
}

func ensureBotWorkEnvColumns(ctx context.Context, conn *sql.Conn) error {
	cols := map[string]bool{}
	rows, err := conn.QueryContext(ctx, `PRAGMA table_info(bots);`)
	if err != nil {
		return fmt.Errorf("inspect bots columns: %w", err)
	}
	for rows.Next() {
		var cid, notnull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan bots column: %w", err)
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate bots columns: %w", err)
	}
	_ = rows.Close()
	if len(cols) == 0 {
		return nil
	}
	required := []struct {
		name string
		ddl  string
	}{
		{"env_id", `ALTER TABLE bots ADD COLUMN env_id TEXT NOT NULL DEFAULT '';`},
		{"working_dir", `ALTER TABLE bots ADD COLUMN working_dir TEXT NOT NULL DEFAULT '';`},
		{"runtime_env", `ALTER TABLE bots ADD COLUMN runtime_env TEXT NOT NULL DEFAULT '';`},
	}
	for _, col := range required {
		if cols[col.name] {
			continue
		}
		if _, err := conn.ExecContext(ctx, col.ddl); err != nil {
			return fmt.Errorf("add bots.%s: %w", col.name, err)
		}
	}
	return nil
}
