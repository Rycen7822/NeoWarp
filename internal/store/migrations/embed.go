// Package migrations embeds and transactionally applies numbered SQLite DDL
// migrations for NeoWarp ADE's automation.db (ADE §9.2).
package migrations

import (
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
const LatestVersion = 1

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
// (ADE §9.2). Callers should open db with WAL and PRAGMA foreign_keys = ON.
func Apply(db *sql.DB) (int, error) {
	if db == nil {
		return 0, errors.New("migrations: nil db")
	}
	list, err := All()
	if err != nil {
		return 0, err
	}

	const ensureLedger = `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			checksum TEXT NOT NULL,
			applied_at TEXT NOT NULL
		);`
	if _, err := db.Exec(ensureLedger); err != nil {
		return 0, fmt.Errorf("ensure schema_migrations: %w", err)
	}

	applied, maxApplied, err := loadApplied(db)
	if err != nil {
		return 0, err
	}
	if maxApplied > LatestVersion {
		return maxApplied, fmt.Errorf("%w: db=%d binary=%d",
			ErrUnknownSchemaVersion, maxApplied, LatestVersion)
	}

	current := maxApplied
	for _, m := range list {
		if existingSum, ok := applied[m.Version]; ok {
			if existingSum != m.Checksum {
				return current, fmt.Errorf("%w: version %d (%s)", ErrChecksumMismatch, m.Version, m.Name)
			}
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return current, fmt.Errorf("begin migration %04d: %w", m.Version, err)
		}
		if _, err := tx.Exec(m.SQL); err != nil {
			_ = tx.Rollback()
			return current, fmt.Errorf("exec migration %s: %w", m.Name, err)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.Exec(
			`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
			m.Version, m.Name, m.Checksum, now,
		); err != nil {
			_ = tx.Rollback()
			return current, fmt.Errorf("record migration %s: %w", m.Name, err)
		}
		if err := tx.Commit(); err != nil {
			return current, fmt.Errorf("commit migration %s: %w", m.Name, err)
		}
		current = m.Version
	}
	return current, nil
}

func loadApplied(db *sql.DB) (map[int]string, int, error) {
	rows, err := db.Query(`SELECT version, checksum FROM schema_migrations`)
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
