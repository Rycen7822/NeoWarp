package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

const (
	DefaultBusyTimeout         = 5 * time.Second
	DefaultReadMaxOpenConns    = 2
	DefaultReadMaxIdleConns    = 1
	DefaultReadConnMaxIdleTime = 30 * time.Second
)

type OpenOptions struct {
	Path string

	// BusyTimeout sets PRAGMA busy_timeout (default 5s).
	BusyTimeout time.Duration

	// ReadMaxOpenConns bounds the read-only pool (default 2).
	ReadMaxOpenConns int

	// MaxSupportedSchemaVersion overrides migrations.LatestVersion when > 0.
	MaxSupportedSchemaVersion int
}

type PragmaState struct {
	JournalMode  string
	BusyTimeout  int
	ForeignKeys  int
	Synchronous  int
	AutoVacuum   int
	ReaderROOnly int
}

type CheckpointResult struct {
	Busy         int `json:"busy"`
	LogFrames    int `json:"log_frames"`
	Checkpointed int `json:"checkpointed"`
}

// Store owns the single-writer WAL SQLite pool and read-only query pool for automation.db.
type Store struct {
	path          string
	writer        *sql.DB
	reader        *sql.DB
	schemaVersion int

	writeMu sync.Mutex
	closed  bool
}

// Open initializes single-writer WAL and query-only reader SQLite pools at opts.Path,
// verifying forward-schema compatibility and idempotently applying migrations.
func Open(ctx context.Context, opts OpenOptions) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Path) == "" {
		return nil, fmt.Errorf("%w: database path is required", ErrInvalidArgument)
	}
	absPath, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("resolve db path %q: %w", opts.Path, err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db directory: %w", err)
	}

	busyTimeout := opts.BusyTimeout
	if busyTimeout <= 0 {
		busyTimeout = DefaultBusyTimeout
	}
	busyMs := int(busyTimeout / time.Millisecond)
	if busyMs <= 0 {
		busyMs = 5000
	}

	readConns := opts.ReadMaxOpenConns
	if readConns <= 0 {
		readConns = DefaultReadMaxOpenConns
	}

	supportedVer := opts.MaxSupportedSchemaVersion
	if supportedVer <= 0 {
		supportedVer = migrations.LatestVersion
	}

	writerDSN := buildSQLiteURI(absPath, false, busyMs)
	writer, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		return nil, fmt.Errorf("open writer sqlite: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)

	var reader *sql.DB
	opened := false
	defer func() {
		if !opened {
			if reader != nil {
				_ = reader.Close()
			}
			_ = writer.Close()
		}
	}()

	if err := writer.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("ping writer sqlite: %w", err)
	}
	if _, err := writer.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d;", busyMs)); err != nil {
		return nil, fmt.Errorf("set writer busy_timeout: %w", err)
	}
	if _, err := writer.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		return nil, fmt.Errorf("set writer foreign_keys: %w", err)
	}

	var existingVer int
	if err := writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&existingVer); err != nil {
		return nil, fmt.Errorf("query existing user_version: %w", err)
	}
	if existingVer > supportedVer {
		return nil, fmt.Errorf("%w: db=%d supported=%d",
			ErrUnsupportedSchemaVersion, existingVer, supportedVer)
	}

	var tableCount int
	if err := writer.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`,
	).Scan(&tableCount); err != nil {
		return nil, fmt.Errorf("inspect existing tables: %w", err)
	}
	if tableCount == 0 {
		if _, err := writer.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL;"); err != nil {
			return nil, fmt.Errorf("set auto_vacuum=INCREMENTAL: %w", err)
		}
	}

	var journalMode string
	if err := writer.QueryRowContext(ctx, "PRAGMA journal_mode = WAL;").Scan(&journalMode); err != nil {
		return nil, fmt.Errorf("set journal_mode=WAL: %w", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		return nil, fmt.Errorf("expected journal_mode=wal, got %q", journalMode)
	}
	if _, err := writer.ExecContext(ctx, "PRAGMA synchronous = NORMAL;"); err != nil {
		return nil, fmt.Errorf("set synchronous=NORMAL: %w", err)
	}

	appliedVer, err := migrations.Apply(writer)
	if err != nil {
		return nil, fmt.Errorf("apply migrations: %w", err)
	}
	if appliedVer > supportedVer {
		return nil, fmt.Errorf("%w: db=%d supported=%d",
			ErrUnsupportedSchemaVersion, appliedVer, supportedVer)
	}
	if err := ensurePerfIndexes(ctx, writer); err != nil {
		return nil, fmt.Errorf("ensure perf indexes: %w", err)
	}
	if err := ensureQueryStats(ctx, writer); err != nil {
		return nil, fmt.Errorf("ensure query stats: %w", err)
	}

	readerDSN := buildSQLiteURI(absPath, true, busyMs)
	reader, err = sql.Open("sqlite", readerDSN)
	if err != nil {
		return nil, fmt.Errorf("open reader sqlite: %w", err)
	}
	reader.SetMaxOpenConns(readConns)
	readIdle := DefaultReadMaxIdleConns
	if readConns < readIdle {
		readIdle = readConns
	}
	reader.SetMaxIdleConns(readIdle)
	reader.SetConnMaxIdleTime(DefaultReadConnMaxIdleTime)
	reader.SetConnMaxLifetime(0)

	if err := reader.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("ping reader sqlite: %w", err)
	}
	var queryOnly int
	if err := reader.QueryRowContext(ctx, "PRAGMA query_only;").Scan(&queryOnly); err != nil {
		return nil, fmt.Errorf("verify reader query_only: %w", err)
	}
	if queryOnly != 1 {
		return nil, fmt.Errorf("reader pool query_only = %d, want 1", queryOnly)
	}
	opened = true

	return &Store{
		path:          absPath,
		writer:        writer,
		reader:        reader,
		schemaVersion: appliedVer,
	}, nil
}

// Close idempotently closes the reader and writer SQLite pools.
func (s *Store) Close() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true

	var errs []error
	if s.reader != nil {
		if err := s.reader.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close reader pool: %w", err))
		}
	}
	if s.writer != nil {
		if err := s.writer.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close writer pool: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (s *Store) Path() string {
	return s.path
}

func (s *Store) WriterDB() (*sql.DB, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	return s.writer, nil
}

func (s *Store) ReaderDB() (*sql.DB, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	return s.reader, nil
}

func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	if err := s.checkOpen(); err != nil {
		return 0, err
	}
	var ver int
	if err := s.reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil {
		return 0, fmt.Errorf("query schema version: %w", err)
	}
	return ver, nil
}

func (s *Store) Pragmas(ctx context.Context) (PragmaState, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return PragmaState{}, ErrClosed
	}

	var st PragmaState
	if err := s.writer.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&st.JournalMode); err != nil {
		return st, fmt.Errorf("query journal_mode: %w", err)
	}
	if err := s.writer.QueryRowContext(ctx, "PRAGMA busy_timeout;").Scan(&st.BusyTimeout); err != nil {
		return st, fmt.Errorf("query busy_timeout: %w", err)
	}
	if err := s.writer.QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&st.ForeignKeys); err != nil {
		return st, fmt.Errorf("query foreign_keys: %w", err)
	}
	if err := s.writer.QueryRowContext(ctx, "PRAGMA synchronous;").Scan(&st.Synchronous); err != nil {
		return st, fmt.Errorf("query synchronous: %w", err)
	}
	if err := s.writer.QueryRowContext(ctx, "PRAGMA auto_vacuum;").Scan(&st.AutoVacuum); err != nil {
		return st, fmt.Errorf("query auto_vacuum: %w", err)
	}
	if err := s.reader.QueryRowContext(ctx, "PRAGMA query_only;").Scan(&st.ReaderROOnly); err != nil {
		return st, fmt.Errorf("query reader query_only: %w", err)
	}
	return st, nil
}

// CheckpointPassive runs PRAGMA wal_checkpoint(PASSIVE) under the writer lock without blocking readers.
func (s *Store) CheckpointPassive(ctx context.Context) (CheckpointResult, error) {
	if err := ctx.Err(); err != nil {
		return CheckpointResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return CheckpointResult{}, ErrClosed
	}

	var res CheckpointResult
	if err := s.writer.QueryRowContext(
		ctx, "PRAGMA wal_checkpoint(PASSIVE);",
	).Scan(&res.Busy, &res.LogFrames, &res.Checkpointed); err != nil {
		return res, fmt.Errorf("wal_checkpoint(PASSIVE): %w", err)
	}
	return res, nil
}

// CheckpointTruncate runs PRAGMA wal_checkpoint(TRUNCATE) under the writer lock.
func (s *Store) CheckpointTruncate(ctx context.Context) (CheckpointResult, error) {
	if err := ctx.Err(); err != nil {
		return CheckpointResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return CheckpointResult{}, ErrClosed
	}

	var res CheckpointResult
	if err := s.writer.QueryRowContext(
		ctx, "PRAGMA wal_checkpoint(TRUNCATE);",
	).Scan(&res.Busy, &res.LogFrames, &res.Checkpointed); err != nil {
		return res, fmt.Errorf("wal_checkpoint(TRUNCATE): %w", err)
	}
	return res, nil
}

// ShrinkMemory runs PRAGMA shrink_memory on the writer and reader pools to release idle pages.
func (s *Store) ShrinkMemory(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return ErrClosed
	}

	var errs []error
	if s.writer != nil {
		if _, err := s.writer.ExecContext(ctx, "PRAGMA shrink_memory;"); err != nil {
			errs = append(errs, fmt.Errorf("writer shrink_memory: %w", err))
		}
	}
	if s.reader != nil {
		if _, err := s.reader.ExecContext(ctx, "PRAGMA shrink_memory;"); err != nil {
			errs = append(errs, fmt.Errorf("reader shrink_memory: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Optimize refreshes SQLite query planner statistics via PRAGMA optimize.
func (s *Store) Optimize(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.writer == nil {
		return nil
	}
	_, err := s.writer.ExecContext(ctx, "PRAGMA optimize;")
	return err
}

func ensureQueryStats(ctx context.Context, writer *sql.DB) error {
	var hasStat1 int
	_ = writer.QueryRowContext(
		ctx,
		`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'sqlite_stat1' LIMIT 1`,
	).Scan(&hasStat1)
	if hasStat1 == 0 {
		var hasItems int
		_ = writer.QueryRowContext(ctx, `SELECT 1 FROM chat_items LIMIT 1`).Scan(&hasItems)
		if hasItems == 1 {
			_, err := writer.ExecContext(ctx, "ANALYZE;")
			return err
		}
	}
	_, err := writer.ExecContext(ctx, "PRAGMA optimize;")
	return err
}

func ensurePerfIndexes(ctx context.Context, writer *sql.DB) error {
	stmts := []string{
		`DROP INDEX IF EXISTS idx_chat_items_sequence;`,
		`CREATE INDEX IF NOT EXISTS idx_chat_items_active_lifecycle
			ON chat_items (session_id, epoch)
			WHERE lifecycle_state IN ('running', 'pending');`,
		`CREATE INDEX IF NOT EXISTS idx_chat_items_producer_agent
			ON chat_items (session_id, epoch, producer_agent_id)
			WHERE producer_agent_id IS NOT NULL AND producer_agent_id <> '';`,
		`CREATE INDEX IF NOT EXISTS idx_chat_items_sequence_item
			ON chat_items (session_id, epoch, sequence, ordinal, item_id);`,
		`CREATE INDEX IF NOT EXISTS idx_chat_items_user_outline
			ON chat_items (session_id, epoch, sequence, ordinal, item_id)
			WHERE kind = 'message' AND role = 'user';`,
		`CREATE INDEX IF NOT EXISTS idx_chat_items_turn_latest
			ON chat_items (session_id, epoch, sequence DESC, ordinal DESC, item_id DESC)
			WHERE kind = 'turn';`,
		`CREATE INDEX IF NOT EXISTS idx_chat_sessions_open_updated
			ON chat_sessions (closed_at, updated_at DESC, id);`,
	}
	for _, stmt := range stmts {
		if _, err := writer.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseWriterLock checkpoints/truncates the WAL and closes all pools for clean handoff.
func (s *Store) ReleaseWriterLock() error {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultBusyTimeout)
	defer cancel()

	var errs []error
	if _, err := s.CheckpointTruncate(ctx); err != nil && !errors.Is(err, ErrClosed) {
		errs = append(errs, err)
	}
	if err := s.Close(); err != nil && !errors.Is(err, ErrClosed) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s *Store) checkOpen() error {
	s.writeMu.Lock()
	closed := s.closed
	s.writeMu.Unlock()
	if closed {
		return ErrClosed
	}
	return nil
}

// BuildReadOnlyURI builds a read-only SQLite file URI with query_only and busy/cache pragmas.
func BuildReadOnlyURI(absPath string, busyTimeoutMs, cacheSizeKB int) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	if cacheSizeKB > 0 {
		q.Add("_pragma", fmt.Sprintf("cache_size(-%d)", cacheSizeKB))
	}
	if busyTimeoutMs > 0 {
		q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs))
	}
	q.Add("_pragma", "temp_store(MEMORY)")
	return (&url.URL{Scheme: "file", Path: slashPath, RawQuery: q.Encode()}).String()
}

func buildSQLiteURI(absPath string, readOnly bool, busyTimeoutMs int) string {
	if readOnly {
		return BuildReadOnlyURI(absPath, busyTimeoutMs, 512) + "&_pragma=foreign_keys%28ON%29"
	}
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "cache_size(-1024)")
	if busyTimeoutMs > 0 {
		q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs))
	}
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "temp_store(MEMORY)")
	return (&url.URL{Scheme: "file", Path: slashPath, RawQuery: q.Encode()}).String()
}
