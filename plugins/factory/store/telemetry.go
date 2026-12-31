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
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// DefaultTelemetryFlushInterval is the 500ms async micro-batch cadence for telemetry.db.
const DefaultTelemetryFlushInterval = 500 * time.Millisecond

// TelemetryOptions configures the Tier 3 FTS5 trigram telemetry.db store.
type TelemetryOptions struct {
	DataDir       string
	DBPath        string
	FlushInterval time.Duration
	BusyTimeout   time.Duration
}

// IssueSearchDoc represents a single issue document indexed into telemetry.db FTS5.
type IssueSearchDoc struct {
	IssueID     string
	FactoryID   string
	Identifier  string
	Title       string
	Description string
}

// IssueSearchHit represents one search hit returned from telemetry.db FTS5.
type IssueSearchHit struct {
	IssueID    string `json:"issue_id"`
	FactoryID  string `json:"factory_id"`
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
}

type telemetryOp struct {
	factoryID string
	issueID   string
	del       bool
	doc       IssueSearchDoc
}

// TelemetryStore owns the async Tier 3 telemetry.db FTS5 trigram search index.
type TelemetryStore struct {
	path          string
	writer        *sql.DB
	writerConn    *sql.Conn
	reader        *sql.DB
	flushInterval time.Duration

	opCh    chan telemetryOp
	flushCh chan flushReq
	stopCh  chan struct{}
	doneCh  chan struct{}

	gateMu  sync.RWMutex
	closed  bool
	readWG  sync.WaitGroup
	writeWG sync.WaitGroup

	flushes atomic.Int64
	indexed atomic.Int64
}

// OpenTelemetry opens Tier 3 telemetry.db with FTS5 trigram and a 500ms async batcher.
func OpenTelemetry(ctx context.Context, opts TelemetryOptions) (*TelemetryStore, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dbPath := strings.TrimSpace(opts.DBPath)
	if dbPath == "" {
		if strings.TrimSpace(opts.DataDir) == "" {
			return nil, fmt.Errorf("%w: DataDir or DBPath is required", ErrInvalidArgument)
		}
		dbPath = filepath.Join(opts.DataDir, "telemetry.db")
	}
	if err := CheckLocalFS(dbPath); err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve telemetry db path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
		return nil, fmt.Errorf("create telemetry dir: %w", err)
	}

	busyTimeout := opts.BusyTimeout
	if busyTimeout <= 0 {
		busyTimeout = DefaultBusyTimeout
	}
	busyMs := max(int(busyTimeout/time.Millisecond), 1)
	flushEvery := opts.FlushInterval
	if flushEvery <= 0 {
		flushEvery = DefaultTelemetryFlushInterval
	}

	mmapSize := defaultMmapSizeBytes()
	writer, err := sql.Open("sqlite", buildTelemetryURI(absPath, false, busyMs, mmapSize))
	if err != nil {
		return nil, fmt.Errorf("open telemetry writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)

	var writerConn *sql.Conn
	var reader *sql.DB
	opened := false
	defer func() {
		if !opened {
			if reader != nil {
				_ = reader.Close()
			}
			if writerConn != nil {
				_ = writerConn.Close()
			}
			_ = writer.Close()
		}
	}()

	writerConn, err = writer.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire telemetry writer conn: %w", err)
	}
	if err := initTelemetrySchema(ctx, writerConn); err != nil {
		return nil, err
	}

	reader, err = sql.Open("sqlite", buildTelemetryURI(absPath, true, busyMs, mmapSize))
	if err != nil {
		return nil, fmt.Errorf("open telemetry reader: %w", err)
	}
	reader.SetMaxOpenConns(2)
	reader.SetMaxIdleConns(2)
	reader.SetConnMaxLifetime(0)
	if err := reader.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("ping telemetry reader: %w", err)
	}

	ts := &TelemetryStore{
		path:          absPath,
		writer:        writer,
		writerConn:    writerConn,
		reader:        reader,
		flushInterval: flushEvery,
		opCh:          make(chan telemetryOp, 512),
		flushCh:       make(chan flushReq, 16),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
	opened = true
	go ts.runBatcher()
	return ts, nil
}

// Close drains pending FTS5 batches and closes readers before writer (Windows-safe).
func (t *TelemetryStore) Close() error {
	t.gateMu.Lock()
	if t.closed {
		t.gateMu.Unlock()
		return nil
	}
	t.closed = true
	t.gateMu.Unlock()

	var errs []error
	t.readWG.Wait()
	if t.reader != nil {
		if err := t.reader.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close telemetry reader: %w", err))
		}
	}

	t.writeWG.Wait()
	close(t.stopCh)
	<-t.doneCh

	if t.writer != nil {
		if err := t.writer.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close telemetry writer: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Path returns the absolute path to telemetry.db.
func (t *TelemetryStore) Path() string {
	return t.path
}

// FlushCount returns how many async micro-batches have been committed to telemetry.db.
func (t *TelemetryStore) FlushCount() int64 {
	return t.flushes.Load()
}

// IndexIssue queues an issue document for async 500ms FTS5 trigram indexing.
func (t *TelemetryStore) IndexIssue(doc IssueSearchDoc) error {
	if strings.TrimSpace(doc.IssueID) == "" || strings.TrimSpace(doc.FactoryID) == "" {
		return fmt.Errorf("%w: issue_id and factory_id are required", ErrInvalidArgument)
	}
	t.gateMu.RLock()
	if t.closed {
		t.gateMu.RUnlock()
		return ErrClosed
	}
	t.writeWG.Add(1)
	t.gateMu.RUnlock()
	defer t.writeWG.Done()

	t.opCh <- telemetryOp{factoryID: doc.FactoryID, issueID: doc.IssueID, doc: doc}
	return nil
}

// DeleteIssue queues removal of an issue document from the FTS5 index.
func (t *TelemetryStore) DeleteIssue(factoryID, issueID string) error {
	if strings.TrimSpace(issueID) == "" || strings.TrimSpace(factoryID) == "" {
		return fmt.Errorf("%w: issue_id and factory_id are required", ErrInvalidArgument)
	}
	t.gateMu.RLock()
	if t.closed {
		t.gateMu.RUnlock()
		return ErrClosed
	}
	t.writeWG.Add(1)
	t.gateMu.RUnlock()
	defer t.writeWG.Done()

	t.opCh <- telemetryOp{factoryID: factoryID, issueID: issueID, del: true}
	return nil
}

// Flush commits all queued FTS5 updates synchronously.
func (t *TelemetryStore) Flush(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.gateMu.RLock()
	if t.closed {
		t.gateMu.RUnlock()
		return ErrClosed
	}
	t.writeWG.Add(1)
	t.gateMu.RUnlock()
	defer t.writeWG.Done()

	req := flushReq{ctx: ctx, reply: make(chan error, 1)}
	select {
	case t.flushCh <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SearchIssues queries issues_fts by trigram substring match (or LIKE for <3 rune queries).
func (t *TelemetryStore) SearchIssues(ctx context.Context, factoryID, query string, limit int) ([]IssueSearchHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}

	t.gateMu.RLock()
	if t.closed {
		t.gateMu.RUnlock()
		return nil, ErrClosed
	}
	t.readWG.Add(1)
	t.gateMu.RUnlock()
	defer t.readWG.Done()

	var rows *sql.Rows
	var err error
	if utf8.RuneCountInString(q) >= 3 {
		escaped := `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
		rows, err = t.reader.QueryContext(
			ctx,
			`SELECT issue_id, factory_id, identifier, title
			 FROM issues_fts
			 WHERE factory_id = ? AND issues_fts MATCH ?
			 ORDER BY bm25(issues_fts)
			 LIMIT ?`,
			factoryID, escaped, limit,
		)
	} else {
		like := "%" + escapeLike(q) + "%"
		rows, err = t.reader.QueryContext(
			ctx,
			`SELECT issue_id, factory_id, identifier, title
			 FROM issues_fts
			 WHERE factory_id = ?
			   AND (identifier LIKE ? ESCAPE '\' OR title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\')
			 LIMIT ?`,
			factoryID, like, like, like, limit,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("search issues_fts: %w", err)
	}
	defer rows.Close()

	var hits []IssueSearchHit
	for rows.Next() {
		var h IssueSearchHit
		if err := rows.Scan(&h.IssueID, &h.FactoryID, &h.Identifier, &h.Title); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (t *TelemetryStore) runBatcher() {
	defer close(t.doneCh)

	pending := make(map[string]telemetryOp)
	var timer *time.Timer
	var timerC <-chan time.Time

	arm := func() {
		if timer == nil {
			timer = time.NewTimer(t.flushInterval)
			timerC = timer.C
		}
	}
	disarm := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}

	commit := func(ctx context.Context) error {
		disarm()
		if len(pending) == 0 {
			return nil
		}
		batch := pending
		pending = make(map[string]telemetryOp)

		if _, err := t.writerConn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = t.writerConn.ExecContext(context.Background(), "ROLLBACK;")
			}
		}()

		for _, op := range batch {
			if _, err := t.writerConn.ExecContext(
				ctx, `DELETE FROM issues_fts WHERE factory_id = ? AND issue_id = ?`, op.factoryID, op.issueID,
			); err != nil {
				return err
			}
			if op.del {
				continue
			}
			if _, err := t.writerConn.ExecContext(
				ctx,
				`INSERT INTO issues_fts (issue_id, factory_id, identifier, title, description) VALUES (?, ?, ?, ?, ?)`,
				op.doc.IssueID, op.doc.FactoryID, op.doc.Identifier, op.doc.Title, op.doc.Description,
			); err != nil {
				return err
			}
		}

		if _, err := t.writerConn.ExecContext(context.Background(), "COMMIT;"); err != nil {
			return err
		}
		committed = true
		t.flushes.Add(1)
		t.indexed.Add(int64(len(batch)))
		return nil
	}

	drainOps := func() {
		for {
			select {
			case op := <-t.opCh:
				pending[op.factoryID+"\x00"+op.issueID] = op
			default:
				return
			}
		}
	}

	for {
		select {
		case op := <-t.opCh:
			pending[op.factoryID+"\x00"+op.issueID] = op
			arm()
		case req := <-t.flushCh:
			drainOps()
			req.reply <- commit(req.ctx)
		case <-timerC:
			timer = nil
			timerC = nil
			drainOps()
			_ = commit(context.Background())
		case <-t.stopCh:
			drainOps()
			_ = commit(context.Background())
			ctx, cancel := context.WithTimeout(context.Background(), DefaultBusyTimeout)
			var b, l, c int
			_ = t.writerConn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&b, &l, &c)
			cancel()
			_ = t.writerConn.Close()
			t.writerConn = nil
			return
		}
	}
}

func initTelemetrySchema(ctx context.Context, conn *sql.Conn) error {
	var mode string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode = WAL;").Scan(&mode); err != nil {
		return fmt.Errorf("telemetry journal_mode=WAL: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA synchronous = NORMAL;"); err != nil {
		return fmt.Errorf("telemetry synchronous=NORMAL: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema = OFF;"); err != nil {
		return fmt.Errorf("telemetry trusted_schema=OFF: %w", err)
	}
	_, err := conn.ExecContext(ctx, `
		CREATE VIRTUAL TABLE IF NOT EXISTS issues_fts USING fts5(
			issue_id UNINDEXED,
			factory_id UNINDEXED,
			identifier,
			title,
			description,
			tokenize = 'trigram case_sensitive 0'
		);
	`)
	if err != nil {
		return fmt.Errorf("create issues_fts: %w", err)
	}
	return nil
}

func buildTelemetryURI(absPath string, readOnly bool, busyMs int, mmapSize int64) string {
	q := url.Values{}
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(ON)")
		q.Add("_pragma", "cache_size(-8192)")
	} else {
		q.Add("_pragma", "cache_size(-16384)")
		q.Add("_pragma", "synchronous(NORMAL)")
	}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyMs))
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "trusted_schema(OFF)")
	q.Add("_pragma", fmt.Sprintf("mmap_size(%d)", mmapSize))
	return formatSQLiteFileURI(absPath, q)
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	return strings.ReplaceAll(s, `_`, `\_`)
}
