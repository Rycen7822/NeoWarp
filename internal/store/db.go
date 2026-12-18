package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

// Default connection pool and timeout settings.
const (
	DefaultBusyTimeout      = 5 * time.Second
	DefaultReadMaxOpenConns = 4

	// timestampLayout uses fixed-width UTC nanoseconds so SQLite TEXT
	// comparisons (<, >, ORDER BY) match chronological ordering exactly
	// while remaining valid RFC3339Nano.
	timestampLayout = "2006-01-02T15:04:05.000000000Z"
)

// OpenOptions configures how Store opens and manages automation.db.
type OpenOptions struct {
	// Path is the filesystem path to the SQLite database file (required).
	Path string

	// BusyTimeout sets PRAGMA busy_timeout (defaults to 5s).
	BusyTimeout time.Duration

	// ReadMaxOpenConns bounds the read-only connection pool (defaults to 4).
	ReadMaxOpenConns int

	// MinFreeDiskBytes sets the low-disk-space threshold for ClaimTaskTx.
	// When zero and DisableDiskGuard is false, DefaultMinFreeDiskBytes is used.
	MinFreeDiskBytes uint64

	// DisableDiskGuard disables low-disk-space rejection when true.
	DisableDiskGuard bool

	// DiskSpaceChecker overrides the OS free-disk-space probe (injectable for tests).
	DiskSpaceChecker DiskSpaceChecker

	// OnWarning receives structured operational warnings such as low disk space.
	OnWarning func(Warning)

	// MaxSupportedSchemaVersion overrides migrations.LatestVersion when > 0.
	MaxSupportedSchemaVersion int

	// Now overrides the wall clock for deterministic timestamps in tests.
	Now func() time.Time
}

// PragmaState reports the active SQLite engine settings on writer and reader pools.
type PragmaState struct {
	JournalMode  string
	BusyTimeout  int
	ForeignKeys  int
	Synchronous  int
	AutoVacuum   int
	ReaderROOnly int
}

// Store owns the single-writer WAL SQLite pool, read-only query pool,
// transactional migrations, backup/maintenance controls, and 13-table repositories.
type Store struct {
	path             string
	writer           *sql.DB
	reader           *sql.DB
	schemaVersion    int
	supportedVersion int
	nowFn            func() time.Time

	writeMu sync.Mutex
	closed  bool

	warnMu           sync.Mutex
	diskChecker      DiskSpaceChecker
	minFreeDiskBytes uint64
	onWarning        func(Warning)
	warnings         []Warning
}

// Open initializes the SQLite storage engine at opts.Path with separate
// single-writer and read-only pools, configures PRAGMAs, enforces
// forward-schema compatibility, and applies embedded migrations transactionally.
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

	hasLedger, maxApplied, err := inspectExistingSchemaVersion(ctx, writer)
	if err != nil {
		return nil, err
	}
	if hasLedger && maxApplied > supportedVer {
		return nil, fmt.Errorf("%w: db=%d supported=%d",
			ErrUnsupportedSchemaVersion, maxApplied, supportedVer)
	}

	// On a brand-new database (before tables exist), enable INCREMENTAL auto_vacuum
	// so the setting takes immediate effect without requiring a full VACUUM.
	if !hasLedger {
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
	if _, err := writer.ExecContext(ctx, "PRAGMA synchronous = FULL;"); err != nil {
		return nil, fmt.Errorf("set synchronous=FULL: %w", err)
	}

	appliedVer, err := migrations.Apply(writer)
	if err != nil {
		return nil, fmt.Errorf("apply migrations: %w", err)
	}
	if appliedVer > supportedVer {
		return nil, fmt.Errorf("%w: db=%d supported=%d",
			ErrUnsupportedSchemaVersion, appliedVer, supportedVer)
	}

	readerDSN := buildSQLiteURI(absPath, true, busyMs)
	reader, err = sql.Open("sqlite", readerDSN)
	if err != nil {
		return nil, fmt.Errorf("open reader sqlite: %w", err)
	}
	reader.SetMaxOpenConns(readConns)
	reader.SetMaxIdleConns(readConns)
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

	checker := opts.DiskSpaceChecker
	if checker == nil {
		checker = defaultFreeDiskSpace
	}
	minFree := opts.MinFreeDiskBytes
	if minFree == 0 && !opts.DisableDiskGuard {
		minFree = DefaultMinFreeDiskBytes
	}
	if opts.DisableDiskGuard {
		minFree = 0
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	return &Store{
		path:             absPath,
		writer:           writer,
		reader:           reader,
		schemaVersion:    appliedVer,
		supportedVersion: supportedVer,
		nowFn:            nowFn,
		diskChecker:      checker,
		minFreeDiskBytes: minFree,
		onWarning:        opts.OnWarning,
	}, nil
}

// Close closes both read-only and single-writer pools cleanly.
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

// Path returns the resolved absolute path of the SQLite database file.
func (s *Store) Path() string {
	return s.path
}

// WriterDB returns the underlying single-writer SQLite pool while Store is open.
// Store owns closing the pool; callers must not close it directly.
func (s *Store) WriterDB() (*sql.DB, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	return s.writer, nil
}

// SchemaVersion queries the highest applied migration version from the database.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	if err := s.checkOpen(); err != nil {
		return 0, err
	}
	var ver int
	err := s.reader.QueryRowContext(
		ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`,
	).Scan(&ver)
	if err != nil {
		return 0, fmt.Errorf("query schema version: %w", err)
	}
	return ver, nil
}

// Pragmas returns the active SQLite PRAGMA settings observed on writer and reader pools.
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

func (s *Store) now() time.Time {
	return s.nowFn().UTC()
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

func (s *Store) withWriterTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin write tx: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit write tx: %w", err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func queryOneTx[T any](
	ctx context.Context,
	q queryRower,
	query string,
	scan func(rowScanner) (T, error),
	args ...any,
) (T, error) {
	var zero T
	v, err := scan(q.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrNotFound
	}
	return v, err
}

func queryOne[T any](
	ctx context.Context,
	s *Store,
	query string,
	scan func(rowScanner) (T, error),
	args ...any,
) (T, error) {
	var zero T
	if err := s.checkOpen(); err != nil {
		return zero, err
	}
	return queryOneTx(ctx, s.reader, query, scan, args...)
}

func buildFilteredQuery(
	baseSQL string,
	conds []string,
	orderBy string,
	limit int,
	args []any,
) (string, []any) {
	query := baseSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	if orderBy != "" {
		query += " ORDER BY " + orderBy
	}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	return query, args
}

func queryAll[T any](
	ctx context.Context,
	s *Store,
	opName, query string,
	scan func(rowScanner) (T, error),
	args ...any,
) ([]T, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", opName, err)
	}
	defer rows.Close()

	var out []T
	for rows.Next() {
		item, scanErr := scan(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func requireRowsAffected(res sql.Result, zeroErr error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return zeroErr
	}
	return nil
}

func (s *Store) execRequireRow(ctx context.Context, query string, args ...any) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		return requireRowsAffected(res, ErrNotFound)
	})
}

func buildSQLiteURI(absPath string, readOnly bool, busyTimeoutMs int) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(ON)")
	} else {
		q.Add("_pragma", "synchronous(FULL)")
	}
	if busyTimeoutMs > 0 {
		q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs))
	}
	q.Add("_pragma", "foreign_keys(ON)")
	u := url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func inspectExistingSchemaVersion(ctx context.Context, db *sql.DB) (bool, int, error) {
	var name string
	err := db.QueryRowContext(
		ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`,
	).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("inspect schema_migrations table: %w", err)
	}
	var maxVer int
	if err := db.QueryRowContext(
		ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`,
	).Scan(&maxVer); err != nil {
		return true, 0, fmt.Errorf("query existing schema_migrations version: %w", err)
	}
	return true, maxVer, nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timestampLayout)
}

func formatTimeOrDefault(t, fallback time.Time) string {
	if t.IsZero() {
		return formatTime(fallback)
	}
	return formatTime(t)
}

func formatTimeOrNow(t time.Time, now func() time.Time) string {
	if t.IsZero() {
		return formatTime(now())
	}
	return formatTime(t)
}

func formatTimePtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return formatTime(*t)
}

func parseTime(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse timestamp %q: %w", raw, err)
	}
	return t.UTC(), nil
}

func parseTimePtr(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	t, err := parseTime(raw)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func nullableString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func nullableInt(p *int) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*p), Valid: true}
}

func intPtrFromNull(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func marshalJSONSlice[T any](items []T) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func unmarshalJSONSlice[T any](raw string) ([]T, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil, nil
	}
	var out []T
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizeJSONObject(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", nil
	}
	if !json.Valid([]byte(trimmed)) {
		return "", fmt.Errorf("%w: invalid JSON payload", ErrInvalidArgument)
	}
	return trimmed, nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") ||
		strings.Contains(msg, "constraint_unique")
}
