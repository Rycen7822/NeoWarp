// Package migrations embeds and transactionally applies numbered SQLite DDL
// migrations for NeoWarp ADE's automation.db.
package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"
)

// LatestVersion is the highest migration version understood by this binary.
const LatestVersion = 5

// Files holds all embedded numbered SQL migration scripts.
//
//go:embed *.sql
var Files embed.FS

// Sentinel errors for migration lifecycle and compatibility checks.
var (
	ErrUnknownSchemaVersion = errors.New("migrations: database schema version exceeds supported binary")
	ErrChecksumMismatch     = errors.New("migrations: applied migration checksum mismatch")
)

// Migration describes a single embedded SQL migration file.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

// All returns all embedded SQL migrations sorted by ascending Version.
func All() ([]Migration, error) {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var out []Migration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version, err := parseMigrationVersion(entry.Name())
		if err != nil {
			return nil, err
		}
		raw, err := fs.ReadFile(Files, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", entry.Name(), err)
		}
		sum := sha256.Sum256(raw)
		out = append(out, Migration{
			Version:  version,
			Name:     entry.Name(),
			SQL:      string(raw),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Version < out[j].Version
	})
	return out, nil
}

// Apply runs all unapplied migrations transactionally against db, verifies
// already-applied checksums, and rejects databases migrated by a newer binary
// . Callers should open db with WAL and PRAGMA foreign_keys = ON.
func Apply(db *sql.DB) (int, error) {
	if db == nil {
		return 0, errors.New("migrations: nil db")
	}
	list, err := All()
	if err != nil {
		return 0, err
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

	const ensureLedger = `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			checksum TEXT NOT NULL,
			applied_at TEXT NOT NULL
		);`
	if _, err := conn.ExecContext(ctx, ensureLedger); err != nil {
		return 0, fmt.Errorf("ensure schema_migrations: %w", err)
	}

	applied, maxApplied, err := loadAppliedConn(ctx, conn)
	if err != nil {
		return 0, err
	}
	if maxApplied > LatestVersion {
		return maxApplied, fmt.Errorf("%w: db=%d binary=%d",
			ErrUnknownSchemaVersion, maxApplied, LatestVersion)
	}
	for _, m := range list {
		if existingSum, ok := applied[m.Version]; ok && existingSum != m.Checksum {
			return maxApplied, fmt.Errorf("%w: version %d (%s)", ErrChecksumMismatch, m.Version, m.Name)
		}
	}

	current := maxApplied
	for _, m := range list {
		if _, ok := applied[m.Version]; ok {
			continue
		}
		if _, err := conn.ExecContext(ctx, m.SQL); err != nil {
			return current, fmt.Errorf("exec migration %s: %w", m.Name, err)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := conn.ExecContext(
			ctx,
			`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
			m.Version, m.Name, m.Checksum, now,
		); err != nil {
			return current, fmt.Errorf("record migration %s: %w", m.Name, err)
		}
		if m.Version > current {
			current = m.Version
		}
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return current, fmt.Errorf("commit migrations: %w", err)
	}
	committed = true
	return current, nil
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

func loadAppliedConn(ctx context.Context, conn *sql.Conn) (map[int]string, int, error) {
	rows, err := conn.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, 0, fmt.Errorf("query schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[int]string)
	maxVersion := 0
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, 0, fmt.Errorf("scan schema_migrations: %w", err)
		}
		applied[version] = checksum
		if version > maxVersion {
			maxVersion = version
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate schema_migrations: %w", err)
	}
	return applied, maxVersion, nil
}

func parseMigrationVersion(filename string) (int, error) {
	prefix, _, ok := strings.Cut(filename, "_")
	if !ok || prefix == "" {
		return 0, fmt.Errorf("migrations: invalid filename %q (expected NNNN_name.sql)", filename)
	}
	v, err := strconv.Atoi(prefix)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("migrations: invalid version prefix in %q", filename)
	}
	return v, nil
}
