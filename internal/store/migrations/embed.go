// Package migrations embeds and transactionally applies the consolidated
// SQLite schema for NeoWarp ADE's automation.db.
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
const LatestVersion = 1

//go:embed schema.sql
var schemaSQL string

// ErrUnknownSchemaVersion is returned when a database user_version exceeds LatestVersion.
var ErrUnknownSchemaVersion = errors.New("migrations: database schema version exceeds supported binary")

// Apply idempotently ensures the consolidated SQLite schema inside an immediate
// transaction and sets PRAGMA user_version = LatestVersion.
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
