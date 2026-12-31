package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// StandaloneOptions configures a single-connection local SQLite database owned by store.
type StandaloneOptions struct {
	ReadOnly      bool
	WAL           bool
	BusyTimeoutMS int
	MaxPageCount  int64
}

// StandaloneDB wraps an isolated SQLite database with FS guard, Windows mmap_size=0, and clean close.
type StandaloneDB struct {
	path     string
	readOnly bool
	wal      bool
	db       *sql.DB
	mu       sync.Mutex
	closed   bool
}

// OpenStandaloneDB opens an isolated SQLite file enforcing CheckLocalFS and Windows-safe PRAGMAs.
func OpenStandaloneDB(ctx context.Context, path string, opts StandaloneOptions) (*StandaloneDB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: database path is required", ErrInvalidArgument)
	}
	if err := CheckLocalFS(trimmed); err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("resolve standalone db path: %w", err)
	}
	if !opts.ReadOnly {
		if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
			return nil, fmt.Errorf("create standalone db dir: %w", err)
		}
		if err := CheckLocalFS(filepath.Dir(absPath)); err != nil {
			return nil, err
		}
	}

	busyMs := opts.BusyTimeoutMS
	if busyMs <= 0 {
		busyMs = int(DefaultBusyTimeout / 1_000_000)
	}
	q := url.Values{}
	if opts.ReadOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(ON)")
	}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyMs))
	q.Add("_pragma", "trusted_schema(OFF)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", fmt.Sprintf("mmap_size(%d)", defaultMmapSizeBytes()))

	db, err := sql.Open("sqlite", formatSQLiteFileURI(absPath, q))
	if err != nil {
		return nil, fmt.Errorf("open standalone sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping standalone sqlite: %w", err)
	}
	if !opts.ReadOnly {
		if opts.WAL {
			var mode string
			if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL;").Scan(&mode); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("standalone journal_mode=WAL: %w", err)
			}
			if !strings.EqualFold(mode, "wal") {
				_ = db.Close()
				return nil, fmt.Errorf("standalone journal_mode=%q, want wal", mode)
			}
		}
		if opts.MaxPageCount > 0 {
			if _, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA max_page_count = %d;", opts.MaxPageCount)); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("standalone max_page_count: %w", err)
			}
		}
	}
	return &StandaloneDB{
		path:     absPath,
		readOnly: opts.ReadOnly,
		wal:      opts.WAL,
		db:       db,
	}, nil
}

// Path returns the absolute path of the standalone SQLite file.
func (s *StandaloneDB) Path() string {
	return s.path
}

// ExecContext executes a SQL statement on the standalone database.
func (s *StandaloneDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, query, args...)
}

// QueryContext executes a query returning rows on the standalone database.
func (s *StandaloneDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, query, args...)
}

// QueryRowContext executes a single-row query on the standalone database.
func (s *StandaloneDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, query, args...)
}

// BeginTx starts a transaction on the standalone database.
func (s *StandaloneDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, opts)
}

// Close truncates WAL when writable and closes the underlying SQLite handle cleanly.
func (s *StandaloneDB) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if !s.readOnly && s.wal {
		ctx, cancel := context.WithTimeout(context.Background(), DefaultBusyTimeout)
		var b, l, c int
		_ = s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&b, &l, &c)
		cancel()
	}
	return s.db.Close()
}
