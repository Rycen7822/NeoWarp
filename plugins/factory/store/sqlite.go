package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/plugins/factory/store/migrations"
)

// Default tuning constants for the three-tier Factory SQLite WAL store.
const (
	DefaultBusyTimeout        = 5 * time.Second
	DefaultReadMaxOpenConns   = 4
	MaxReadMaxOpenConns       = 8
	MinReadMaxOpenConns       = 4
	DefaultReadSlowThreshold  = 250 * time.Millisecond
	DefaultReadMaxDuration    = 5 * time.Second
	DefaultLane1FlushInterval = 150 * time.Millisecond
	DefaultLane1MaxBatch      = 64
	DefaultJournalSizeLimit   = int64(134217728)
	DefaultWriterCacheSizeKiB = -16384
	DefaultReaderCacheSizeKiB = -4096
	DefaultCkptCacheSizeKiB   = -4096
	DefaultPOSIXMmapSizeBytes = int64(268435456)
	DefaultPageSizeBytes      = 4096
)

// Sentinel errors returned by the Factory store package.
var (
	ErrClosed                   = errors.New("store: database is closed")
	ErrNotFound                 = errors.New("store: record not found")
	ErrInvalidArgument          = errors.New("store: invalid argument")
	ErrInsufficientDiskSpace    = errors.New("store: insufficient free disk space")
	ErrSourceChanged            = errors.New("store: source changed during copy")
	ErrUnsupportedSchemaVersion = migrations.ErrUnsupportedSchemaVersion
)

// Lane identifies the write priority lane inside the Single-Writer Actor.
type Lane int

const (
	Lane0 Lane = 0
	Lane1 Lane = 1
)

// WorkSignal is a post-commit notification emitted strictly after COMMIT succeeds.
type WorkSignal struct {
	Topic   string
	Key     string
	Payload any
}

// SignalHandler receives post-commit WorkSignal notifications.
type SignalHandler func(WorkSignal)

// WorkSignalBus delivers in-process post-commit signals without blocking the writer.
type WorkSignalBus struct {
	mu     sync.RWMutex
	nextID uint64
	subs   map[uint64]signalSub
}

type signalSub struct {
	topic string
	fn    SignalHandler
}

// NewWorkSignalBus allocates an empty post-commit signal bus.
func NewWorkSignalBus() *WorkSignalBus {
	return &WorkSignalBus{subs: make(map[uint64]signalSub)}
}

// Subscribe registers fn for topic (or all topics when topic is empty).
func (b *WorkSignalBus) Subscribe(topic string, fn SignalHandler) func() {
	if fn == nil {
		return func() {}
	}
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.subs[id] = signalSub{topic: topic, fn: fn}
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.subs, id)
		b.mu.Unlock()
	}
}

// Publish dispatches sig to all matching subscribers outside any DB transaction.
func (b *WorkSignalBus) Publish(sig WorkSignal) {
	b.mu.RLock()
	matched := make([]SignalHandler, 0, len(b.subs))
	for _, sub := range b.subs {
		if sub.topic == "" || sub.topic == sig.Topic {
			matched = append(matched, sub.fn)
		}
	}
	b.mu.RUnlock()
	for _, fn := range matched {
		fn(sig)
	}
}

// Querier exposes read-only SQL query methods shared by ReadTx and WriteTx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Executor exposes read/write SQL methods inside a BEGIN IMMEDIATE WriteTx.
type Executor interface {
	Querier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// WriteTx wraps the exclusive writer connection inside an active BEGIN IMMEDIATE tx.
type WriteTx struct {
	conn    *sql.Conn
	signals []WorkSignal
}

// ExecContext executes a write statement inside the active BEGIN IMMEDIATE transaction.
func (w *WriteTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return w.conn.ExecContext(ctx, query, args...)
}

// QueryContext executes a query inside the active BEGIN IMMEDIATE transaction.
func (w *WriteTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return w.conn.QueryContext(ctx, query, args...)
}

// QueryRowContext executes a single-row query inside the active BEGIN IMMEDIATE transaction.
func (w *WriteTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return w.conn.QueryRowContext(ctx, query, args...)
}

// SignalOnCommit stages a signal that fires strictly after COMMIT returns nil.
func (w *WriteTx) SignalOnCommit(topic, key string, payload any) {
	w.signals = append(w.signals, WorkSignal{Topic: topic, Key: key, Payload: payload})
}

// ReadTx wraps a query_only read transaction from the reader pool.
type ReadTx struct {
	tx *sql.Tx
}

// QueryContext executes a read-only query inside the active read transaction.
func (r *ReadTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return r.tx.QueryContext(ctx, query, args...)
}

// QueryRowContext executes a single-row read-only query inside the active read transaction.
func (r *ReadTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return r.tx.QueryRowContext(ctx, query, args...)
}

// HeartbeatUpdate carries throttled stage output progress for Lane1 batching.
type HeartbeatUpdate struct {
	FactoryID        string
	RunID            string
	LastOutputAtMS   int64
	LastOutputSeq    int64
	LastOutputStream string
	LastOutputBytes  int64
	LastDurableSeq   int64
}

// OpenOptions configures the Factory SQLite WAL control store.
type OpenOptions struct {
	DataDir                  string
	DBPath                   string
	StrictDurability         bool
	LitestreamMode           bool
	ReadMaxOpenConns         int
	BusyTimeout              time.Duration
	ReadSlowThreshold        time.Duration
	ReadMaxDuration          time.Duration
	Lane1FlushInterval       time.Duration
	Lane1MaxBatch            int
	CheckpointPassiveFrames  int
	CheckpointPassiveMaxAge  time.Duration
	CheckpointTruncateFrames int
	CheckpointTruncateIdle   time.Duration
	CheckpointStarvedAfter   time.Duration
	OnSlowRead               func(d time.Duration, stack []byte)
}

// PragmaState reports active SQLite PRAGMA settings across writer and reader pools.
type PragmaState struct {
	JournalMode         string
	Synchronous         int
	CheckpointFullFsync int
	BusyTimeout         int
	WALAutocheckpoint   int
	JournalSizeLimit    int64
	ForeignKeys         int
	WriterCacheSize     int
	ReaderCacheSize     int
	TempStore           int
	TrustedSchema       int
	AutoVacuum          int
	WriterMmapSize      int64
	ReaderMmapSize      int64
	ReaderQueryOnly     int
}

// CheckpointResult reports the three-column output of PRAGMA wal_checkpoint.
type CheckpointResult struct {
	Busy         int `json:"busy"`
	LogFrames    int `json:"log_frames"`
	Checkpointed int `json:"checkpointed"`
}

// Metrics captures lock-free runtime counters for the Factory SQLite store.
type Metrics struct {
	Lane0Writes            int64 `json:"lane0_writes"`
	Lane1Flushes           int64 `json:"lane1_flushes"`
	Lane1Items             int64 `json:"lane1_items"`
	ReadCalls              int64 `json:"read_calls"`
	SlowReads              int64 `json:"slow_reads"`
	BusyErrors             int64 `json:"busy_errors"`
	BusySnapshotErrors     int64 `json:"busy_snapshot_errors"`
	CheckpointsPassive     int64 `json:"checkpoints_passive"`
	CheckpointsTruncate    int64 `json:"checkpoints_truncate"`
	WALCheckpointStarved   int64 `json:"wal_checkpoint_starved"`
	LastWALFrames          int64 `json:"last_wal_frames"`
	LastCheckpointedFrames int64 `json:"last_checkpointed_frames"`
	ActiveReaders          int64 `json:"active_readers"`
}

type writeJob struct {
	ctx   context.Context
	noTx  bool
	fn    func(ctx context.Context, tx *WriteTx) error
	reply chan writeResult
}

type writeResult struct {
	err      error
	signals  []WorkSignal
	panicVal any
}

type lane1CustomItem struct {
	key string
	fn  func(ctx context.Context, tx *WriteTx) error
}

type flushReq struct {
	ctx   context.Context
	reply chan error
}

type rwGate struct {
	mu      sync.RWMutex
	closed  bool
	readWG  sync.WaitGroup
	writeWG sync.WaitGroup
}

func (g *rwGate) beginClose() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.closed = true
	return true
}

func (g *rwGate) enterRead() error  { return g.enter(&g.readWG) }
func (g *rwGate) leaveRead()        { g.readWG.Done() }
func (g *rwGate) waitReaders()      { g.readWG.Wait() }
func (g *rwGate) enterWrite() error { return g.enter(&g.writeWG) }
func (g *rwGate) leaveWrite()       { g.writeWG.Done() }
func (g *rwGate) waitWriters()      { g.writeWG.Wait() }

func (g *rwGate) enter(wg *sync.WaitGroup) error {
	g.mu.RLock()
	if g.closed {
		g.mu.RUnlock()
		return ErrClosed
	}
	wg.Add(1)
	g.mu.RUnlock()
	return nil
}

// Store owns the Single-Writer Actor, 4-8 Reader pool, Checkpoint coordinator, and signal bus.
type Store struct {
	dataDir           string
	path              string
	strictDurability  bool
	litestreamMode    bool
	readSlowThreshold time.Duration
	readMaxDuration   time.Duration
	lane1FlushEvery   time.Duration
	lane1MaxBatch     int
	onSlowRead        func(d time.Duration, stack []byte)

	writer     *sql.DB
	writerConn *sql.Conn
	reader     *sql.DB
	ckpt       *checkpointCoord
	signals    *WorkSignalBus
	replyPool  sync.Pool

	lane0Ch     chan writeJob
	lane1HBCh   chan HeartbeatUpdate
	lane1FnCh   chan lane1CustomItem
	lane1Flush  chan flushReq
	actorStopCh chan struct{}
	actorDoneCh chan struct{}

	gate rwGate

	bootTime       time.Time
	activeReaders  atomic.Int64
	lastReadIdleNS atomic.Int64

	lane0Writes        atomic.Int64
	lane1Flushes       atomic.Int64
	lane1Items         atomic.Int64
	readCalls          atomic.Int64
	slowReads          atomic.Int64
	busyErrors         atomic.Int64
	busySnapshotErrors atomic.Int64
}

// Open initializes control.db with fail-closed filesystem checks, WAL PRAGMAs, and actors.
func Open(ctx context.Context, opts OpenOptions) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dbPath, dataDir, err := resolveStorePaths(opts)
	if err != nil {
		return nil, err
	}
	if err := CheckLocalFS(dbPath); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create factory store dir: %w", err)
	}
	if err := CheckLocalFS(filepath.Dir(dbPath)); err != nil {
		return nil, err
	}

	busyMs := busyTimeoutMs(opts.BusyTimeout)
	readConns := min(max(positiveOr(opts.ReadMaxOpenConns, DefaultReadMaxOpenConns), MinReadMaxOpenConns), MaxReadMaxOpenConns)
	slowThreshold := positiveOr(opts.ReadSlowThreshold, DefaultReadSlowThreshold)
	readMaxDur := positiveOr(opts.ReadMaxDuration, DefaultReadMaxDuration)
	lane1Every := positiveOr(opts.Lane1FlushInterval, DefaultLane1FlushInterval)
	lane1Max := positiveOr(opts.Lane1MaxBatch, DefaultLane1MaxBatch)

	mmapSize := defaultMmapSizeBytes()
	syncMode := "NORMAL"
	if opts.StrictDurability {
		syncMode = "FULL"
	}

	writer, err := openSQLitePool(buildWriterURI(dbPath, busyMs, syncMode, mmapSize), 1, 1)
	if err != nil {
		return nil, fmt.Errorf("open writer sqlite: %w", err)
	}

	var writerConn *sql.Conn
	var reader *sql.DB
	var ckpt *checkpointCoord
	opened := false
	defer func() {
		if !opened {
			if reader != nil {
				_ = reader.Close()
			}
			if ckpt != nil {
				_ = ckpt.Stop()
			}
			if writerConn != nil {
				_ = writerConn.Close()
			}
			_ = writer.Close()
		}
	}()

	writerConn, err = writer.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire writer conn: %w", err)
	}
	if err := configureWriterConn(ctx, writerConn); err != nil {
		return nil, err
	}
	if _, err := migrations.Apply(ctx, writerConn); err != nil {
		return nil, fmt.Errorf("apply control.db migrations: %w", err)
	}

	reader, err = openSQLitePool(buildReaderURI(dbPath, busyMs, mmapSize), readConns, 1)
	if err != nil {
		return nil, fmt.Errorf("open reader sqlite: %w", err)
	}
	if err := verifyReaderPool(ctx, reader); err != nil {
		return nil, err
	}

	now := time.Now()
	s := &Store{
		dataDir:           dataDir,
		path:              dbPath,
		strictDurability:  opts.StrictDurability,
		litestreamMode:    opts.LitestreamMode,
		readSlowThreshold: slowThreshold,
		readMaxDuration:   readMaxDur,
		lane1FlushEvery:   lane1Every,
		lane1MaxBatch:     lane1Max,
		onSlowRead:        opts.OnSlowRead,
		writer:            writer,
		writerConn:        writerConn,
		reader:            reader,
		signals:           NewWorkSignalBus(),
		replyPool: sync.Pool{
			New: func() any { return make(chan writeResult, 1) },
		},
		lane0Ch:     make(chan writeJob, 128),
		lane1HBCh:   make(chan HeartbeatUpdate, 256),
		lane1FnCh:   make(chan lane1CustomItem, 256),
		lane1Flush:  make(chan flushReq, 16),
		actorStopCh: make(chan struct{}),
		actorDoneCh: make(chan struct{}),
		bootTime:    now,
	}
	s.lastReadIdleNS.Store(0)

	if !opts.LitestreamMode {
		ckptCfg := checkpointConfig{
			dbPath:           dbPath,
			busyMs:           busyMs,
			passiveFrames:    opts.CheckpointPassiveFrames,
			passiveMaxAge:    opts.CheckpointPassiveMaxAge,
			truncateFrames:   opts.CheckpointTruncateFrames,
			truncateIdle:     opts.CheckpointTruncateIdle,
			starvedThreshold: opts.CheckpointStarvedAfter,
			readerIdleFor:    s.readerIdleDuration,
		}
		ckpt, err = startCheckpointCoord(ctx, ckptCfg)
		if err != nil {
			return nil, fmt.Errorf("start checkpoint coordinator: %w", err)
		}
		s.ckpt = ckpt
	}

	opened = true
	go s.runWriterActor()
	return s, nil
}

// Close shuts down in Windows-safe order: readers, checkpoint coordinator, truncate, writer.
func (s *Store) Close() error {
	if !s.gate.beginClose() {
		return nil
	}

	var errs []error

	s.gate.waitReaders()
	if s.reader != nil {
		if err := s.reader.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close reader pool: %w", err))
		}
	}

	if s.ckpt != nil {
		if err := s.ckpt.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("stop checkpoint coordinator: %w", err))
		}
	}

	s.gate.waitWriters()
	close(s.actorStopCh)
	<-s.actorDoneCh

	if s.writer != nil {
		if err := s.writer.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close writer pool: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Path returns the absolute path to control.db.
func (s *Store) Path() string {
	return s.path
}

// DataDir returns the factory storage root directory.
func (s *Store) DataDir() string {
	return s.dataDir
}

// LitestreamMode reports whether external Litestream WAL ownership is active.
func (s *Store) LitestreamMode() bool {
	return s.litestreamMode
}

// CheckpointCoordinatorEnabled reports whether the built-in checkpoint coordinator is active.
func (s *Store) CheckpointCoordinatorEnabled() bool {
	return s.ckpt != nil
}

// Signals returns the post-commit in-process WorkSignalBus.
func (s *Store) Signals() *WorkSignalBus {
	return s.signals
}

// Metrics returns a point-in-time snapshot of store counters and WAL status.
func (s *Store) Metrics() Metrics {
	m := Metrics{
		Lane0Writes:        s.lane0Writes.Load(),
		Lane1Flushes:       s.lane1Flushes.Load(),
		Lane1Items:         s.lane1Items.Load(),
		ReadCalls:          s.readCalls.Load(),
		SlowReads:          s.slowReads.Load(),
		BusyErrors:         s.busyErrors.Load(),
		BusySnapshotErrors: s.busySnapshotErrors.Load(),
		ActiveReaders:      s.activeReaders.Load(),
	}
	if s.ckpt != nil {
		cm := s.ckpt.Metrics()
		m.CheckpointsPassive = cm.passive
		m.CheckpointsTruncate = cm.truncate
		m.WALCheckpointStarved = cm.starved
		m.LastWALFrames = cm.lastLogFrames
		m.LastCheckpointedFrames = cm.lastCheckpointed
	}
	return m
}

// InWriteTx executes fn inside a Lane0 BEGIN IMMEDIATE transaction on the Single-Writer Actor.
func (s *Store) InWriteTx(ctx context.Context, fn func(ctx context.Context, tx *WriteTx) error) error {
	if fn == nil {
		return fmt.Errorf("%w: nil write transaction callback", ErrInvalidArgument)
	}
	return s.submitLane0(ctx, false, fn)
}

func (s *Store) submitLane0(ctx context.Context, noTx bool, fn func(ctx context.Context, tx *WriteTx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.gate.enterWrite(); err != nil {
		return err
	}
	defer s.gate.leaveWrite()

	replyCh := s.replyPool.Get().(chan writeResult)
	job := writeJob{
		ctx:   ctx,
		noTx:  noTx,
		fn:    fn,
		reply: replyCh,
	}
	select {
	case s.lane0Ch <- job:
	case <-ctx.Done():
		s.replyPool.Put(replyCh)
		return ctx.Err()
	}

	res := <-job.reply
	s.replyPool.Put(replyCh)
	if res.panicVal != nil {
		panic(res.panicVal)
	}
	if res.err != nil {
		s.classifyBusyError(res.err)
		return res.err
	}
	for _, sig := range res.signals {
		s.signals.Publish(sig)
	}
	return nil
}

// EnqueueHeartbeat submits a deduplicated stage heartbeat to Lane1 (150ms / 64-item batch).
func (s *Store) EnqueueHeartbeat(upd HeartbeatUpdate) error {
	if strings.TrimSpace(upd.RunID) == "" || strings.TrimSpace(upd.FactoryID) == "" {
		return fmt.Errorf("%w: factory_id and run_id are required", ErrInvalidArgument)
	}
	if err := s.gate.enterWrite(); err != nil {
		return err
	}
	defer s.gate.leaveWrite()

	s.lane1HBCh <- upd
	return nil
}

// EnqueueLane1 submits a key-deduplicated low-priority write callback to Lane1.
func (s *Store) EnqueueLane1(key string, fn func(ctx context.Context, tx *WriteTx) error) error {
	if strings.TrimSpace(key) == "" || fn == nil {
		return fmt.Errorf("%w: key and callback are required", ErrInvalidArgument)
	}
	if err := s.gate.enterWrite(); err != nil {
		return err
	}
	defer s.gate.leaveWrite()

	s.lane1FnCh <- lane1CustomItem{key: key, fn: fn}
	return nil
}

// FlushLane1 forces an immediate BEGIN IMMEDIATE flush of all queued Lane1 writes.
func (s *Store) FlushLane1(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.gate.enterWrite(); err != nil {
		return err
	}
	defer s.gate.leaveWrite()

	req := flushReq{ctx: ctx, reply: make(chan error, 1)}
	select {
	case s.lane1Flush <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.reply:
		if err != nil {
			s.classifyBusyError(err)
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// InReadTx executes fn on the 4-8 query_only reader pool with 250ms/5000ms borrow monitoring.
func (s *Store) InReadTx(ctx context.Context, fn func(ctx context.Context, tx *ReadTx) error) error {
	if fn == nil {
		return fmt.Errorf("%w: nil read transaction callback", ErrInvalidArgument)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.gate.enterRead(); err != nil {
		return err
	}
	defer s.gate.leaveRead()

	s.readCalls.Add(1)
	s.activeReaders.Add(1)
	start := time.Now()
	defer func() {
		if s.activeReaders.Add(-1) == 0 {
			s.lastReadIdleNS.Store(int64(time.Since(s.bootTime)))
		}
	}()

	rctx, cancel := context.WithTimeout(ctx, s.readMaxDuration)
	defer cancel()

	var slowDone atomic.Bool
	timer := time.AfterFunc(s.readSlowThreshold, func() {
		if slowDone.Load() {
			return
		}
		s.slowReads.Add(1)
		elapsed := time.Since(start)
		buf := make([]byte, 64*1024)
		stack := buf[:runtime.Stack(buf, true)]
		if s.onSlowRead != nil {
			s.onSlowRead(elapsed, stack)
			return
		}
		fmt.Fprintf(os.Stderr, "factory/store: slow read (%s)\n%s\n", elapsed, string(stack))
	})
	defer func() {
		slowDone.Store(true)
		timer.Stop()
	}()

	tx, err := s.reader.BeginTx(rctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.classifyBusyError(err)
		return fmt.Errorf("begin read tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	err = fn(rctx, &ReadTx{tx: tx})
	if err != nil {
		s.classifyBusyError(err)
	}
	return err
}

// SchemaVersion queries PRAGMA user_version via the read-only pool.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var ver int
	err := s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		return tx.QueryRowContext(rctx, "PRAGMA user_version;").Scan(&ver)
	})
	return ver, err
}

type pragmaScan struct {
	sql string
	dst any
}

func scanPragmas(ctx context.Context, q Querier, scans ...pragmaScan) error {
	for _, sc := range scans {
		if err := q.QueryRowContext(ctx, sc.sql).Scan(sc.dst); err != nil {
			return fmt.Errorf("%s: %w", sc.sql, err)
		}
	}
	return nil
}

// Pragmas inspects active PRAGMA settings across the writer and reader pools.
func (s *Store) Pragmas(ctx context.Context) (PragmaState, error) {
	var st PragmaState
	err := s.InWriteTx(ctx, func(wctx context.Context, tx *WriteTx) error {
		return scanPragmas(wctx, tx,
			pragmaScan{"PRAGMA journal_mode;", &st.JournalMode},
			pragmaScan{"PRAGMA synchronous;", &st.Synchronous},
			pragmaScan{"PRAGMA checkpoint_fullfsync;", &st.CheckpointFullFsync},
			pragmaScan{"PRAGMA busy_timeout;", &st.BusyTimeout},
			pragmaScan{"PRAGMA wal_autocheckpoint;", &st.WALAutocheckpoint},
			pragmaScan{"PRAGMA journal_size_limit;", &st.JournalSizeLimit},
			pragmaScan{"PRAGMA foreign_keys;", &st.ForeignKeys},
			pragmaScan{"PRAGMA cache_size;", &st.WriterCacheSize},
			pragmaScan{"PRAGMA temp_store;", &st.TempStore},
			pragmaScan{"PRAGMA trusted_schema;", &st.TrustedSchema},
			pragmaScan{"PRAGMA auto_vacuum;", &st.AutoVacuum},
			pragmaScan{"PRAGMA mmap_size;", &st.WriterMmapSize},
		)
	})
	if err != nil {
		return st, err
	}
	err = s.InReadTx(ctx, func(rctx context.Context, tx *ReadTx) error {
		return scanPragmas(rctx, tx,
			pragmaScan{"PRAGMA query_only;", &st.ReaderQueryOnly},
			pragmaScan{"PRAGMA cache_size;", &st.ReaderCacheSize},
			pragmaScan{"PRAGMA mmap_size;", &st.ReaderMmapSize},
		)
	})
	return st, err
}

// CheckpointPassive runs PRAGMA wal_checkpoint(PASSIVE) directly on the writer connection.
func (s *Store) CheckpointPassive(ctx context.Context) (CheckpointResult, error) {
	return s.execWriterCheckpoint(ctx, "PASSIVE")
}

// CheckpointTruncate runs PRAGMA wal_checkpoint(TRUNCATE) directly on the writer connection.
func (s *Store) CheckpointTruncate(ctx context.Context) (CheckpointResult, error) {
	return s.execWriterCheckpoint(ctx, "TRUNCATE")
}

// ShrinkMemory runs PRAGMA shrink_memory across SQLite pools and releases unused Go memory to the OS.
func (s *Store) ShrinkMemory(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var errs []error
	if err := s.gate.enterRead(); err != nil {
		return err
	}
	if s.reader != nil && s.reader.Stats().OpenConnections > 0 {
		if _, err := s.reader.ExecContext(ctx, "PRAGMA shrink_memory;"); err != nil {
			errs = append(errs, fmt.Errorf("shrink reader memory: %w", err))
		}
	}
	if s.ckpt != nil {
		if err := s.ckpt.ShrinkMemory(ctx); err != nil {
			errs = append(errs, fmt.Errorf("shrink checkpoint memory: %w", err))
		}
	}
	s.gate.leaveRead()

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.submitLane0(ctx, true, func(jctx context.Context, tx *WriteTx) error {
		_, err := tx.ExecContext(jctx, "PRAGMA shrink_memory;")
		return err
	}); err != nil {
		if errors.Is(err, ErrClosed) {
			return ErrClosed
		}
		errs = append(errs, fmt.Errorf("shrink writer memory: %w", err))
	}

	debug.FreeOSMemory()
	return errors.Join(errs...)
}

func (s *Store) execWriterCheckpoint(ctx context.Context, mode string) (CheckpointResult, error) {
	var res CheckpointResult
	err := s.submitLane0(ctx, true, func(jctx context.Context, tx *WriteTx) error {
		var qErr error
		res, qErr = queryCheckpoint(jctx, tx, mode)
		return qErr
	})
	if err != nil {
		return CheckpointResult{}, err
	}
	return res, nil
}

func (s *Store) readerIdleDuration() time.Duration {
	if s.activeReaders.Load() > 0 {
		return 0
	}
	nowNS := int64(time.Since(s.bootTime))
	idleNS := nowNS - s.lastReadIdleNS.Load()
	if idleNS < 0 {
		return 0
	}
	return time.Duration(idleNS)
}

func (s *Store) runWriterActor() {
	defer close(s.actorDoneCh)

	pendingHB := make(map[string]HeartbeatUpdate)
	pendingFn := make(map[string]func(ctx context.Context, tx *WriteTx) error)

	var flushTimer *time.Timer
	var flushC <-chan time.Time
	armFlush := func() {
		if flushTimer == nil {
			flushTimer = time.NewTimer(s.lane1FlushEvery)
			flushC = flushTimer.C
		}
	}
	disarmFlush := func() {
		stopTimer(flushTimer)
		flushTimer = nil
		flushC = nil
	}

	flushPending := func(ctx context.Context) error {
		disarmFlush()
		if len(pendingHB) == 0 && len(pendingFn) == 0 {
			return nil
		}

		count := int64(len(pendingHB) + len(pendingFn))
		res := s.executeTx(ctx, func(tctx context.Context, tx *WriteTx) error {
			for _, hb := range pendingHB {
				if err := applyHeartbeatSQL(tctx, tx, hb); err != nil {
					return err
				}
			}
			for _, fn := range pendingFn {
				if err := fn(tctx, tx); err != nil {
					return err
				}
			}
			return nil
		})
		clear(pendingHB)
		clear(pendingFn)
		if res.err == nil && res.panicVal == nil {
			s.lane1Flushes.Add(1)
			s.lane1Items.Add(count)
			if s.ckpt != nil {
				s.ckpt.NotifyWrite()
			}
			for _, sig := range res.signals {
				s.signals.Publish(sig)
			}
		}
		return res.err
	}

	runLane0 := func(job writeJob) {
		res := s.executeJob(job)
		if !job.noTx && res.err == nil && res.panicVal == nil {
			s.lane0Writes.Add(1)
			if s.ckpt != nil {
				s.ckpt.NotifyWrite()
			}
		}
		job.reply <- res
	}

	drainLane0 := func() {
		for {
			select {
			case job := <-s.lane0Ch:
				runLane0(job)
			default:
				return
			}
		}
	}

	drainLane1Inputs := func() {
		for {
			select {
			case hb := <-s.lane1HBCh:
				mergeHeartbeat(pendingHB, hb)
			case item := <-s.lane1FnCh:
				pendingFn[item.key] = item.fn
			default:
				return
			}
		}
	}

	onLane1Item := func() {
		if len(pendingHB)+len(pendingFn) >= s.lane1MaxBatch {
			drainLane0()
			_ = flushPending(context.Background())
		} else {
			armFlush()
		}
	}

	for {
		drainLane0()
		select {
		case job := <-s.lane0Ch:
			runLane0(job)
		case hb := <-s.lane1HBCh:
			mergeHeartbeat(pendingHB, hb)
			onLane1Item()
		case item := <-s.lane1FnCh:
			pendingFn[item.key] = item.fn
			onLane1Item()
		case req := <-s.lane1Flush:
			drainLane0()
			drainLane1Inputs()
			req.reply <- flushPending(req.ctx)
		case <-flushC:
			flushTimer = nil
			flushC = nil
			drainLane0()
			drainLane1Inputs()
			_ = flushPending(context.Background())
		case <-s.actorStopCh:
			drainLane0()
			drainLane1Inputs()
			_ = flushPending(context.Background())
			s.finalizeWriterConn()
			return
		}
	}
}

func (s *Store) finalizeWriterConn() {
	if s.writerConn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), DefaultBusyTimeout)
	defer cancel()

	_, _ = s.writerConn.ExecContext(ctx, "PRAGMA optimize(0x10002);")
	if !s.litestreamMode {
		_, _ = queryCheckpoint(ctx, s.writerConn, "TRUNCATE")
	}
	_ = s.writerConn.Close()
	s.writerConn = nil
}

func (s *Store) executeJob(job writeJob) (out writeResult) {
	if !job.noTx {
		return s.executeTx(job.ctx, job.fn)
	}
	if err := job.ctx.Err(); err != nil {
		return writeResult{err: err}
	}
	defer func() {
		if r := recover(); r != nil {
			out = writeResult{panicVal: r}
		}
	}()
	wtx := &WriteTx{conn: s.writerConn}
	return writeResult{err: job.fn(job.ctx, wtx)}
}

func (s *Store) executeTx(ctx context.Context, fn func(ctx context.Context, tx *WriteTx) error) (out writeResult) {
	if err := ctx.Err(); err != nil {
		return writeResult{err: err}
	}
	if _, err := s.writerConn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
		return writeResult{err: fmt.Errorf("begin immediate: %w", err)}
	}
	committed := false
	defer func() {
		if r := recover(); r != nil {
			_, _ = s.writerConn.ExecContext(context.Background(), "ROLLBACK;")
			out = writeResult{panicVal: r}
			return
		}
		if !committed {
			_, _ = s.writerConn.ExecContext(context.Background(), "ROLLBACK;")
		}
	}()

	wtx := &WriteTx{conn: s.writerConn}
	if err := fn(ctx, wtx); err != nil {
		return writeResult{err: err}
	}
	if err := ctx.Err(); err != nil {
		return writeResult{err: err}
	}
	if _, err := s.writerConn.ExecContext(context.Background(), "COMMIT;"); err != nil {
		return writeResult{err: fmt.Errorf("commit immediate tx: %w", err)}
	}
	committed = true
	return writeResult{signals: wtx.signals}
}

func mergeHeartbeat(dst map[string]HeartbeatUpdate, upd HeartbeatUpdate) {
	cur, ok := dst[upd.RunID]
	if !ok {
		dst[upd.RunID] = upd
		return
	}
	cur.LastOutputAtMS = max(cur.LastOutputAtMS, upd.LastOutputAtMS)
	cur.LastOutputSeq = max(cur.LastOutputSeq, upd.LastOutputSeq)
	cur.LastOutputBytes = max(cur.LastOutputBytes, upd.LastOutputBytes)
	cur.LastDurableSeq = max(cur.LastDurableSeq, upd.LastDurableSeq)
	if upd.LastOutputStream != "" {
		cur.LastOutputStream = upd.LastOutputStream
	}
	dst[upd.RunID] = cur
}

func applyHeartbeatSQL(ctx context.Context, tx *WriteTx, hb HeartbeatUpdate) error {
	var stream any
	if hb.LastOutputStream != "" {
		stream = hb.LastOutputStream
	}
	_, err := tx.ExecContext(
		ctx,
		`UPDATE stage_runs
		 SET last_output_at_ms = MAX(COALESCE(last_output_at_ms, 0), ?),
		     last_output_seq = MAX(last_output_seq, ?),
		     last_output_bytes = MAX(last_output_bytes, ?),
		     last_durable_seq = MAX(last_durable_seq, ?),
		     last_output_stream = COALESCE(?, last_output_stream),
		     updated_at_ms = MAX(updated_at_ms, ?)
		 WHERE factory_id = ? AND id = ?`,
		hb.LastOutputAtMS,
		hb.LastOutputSeq,
		hb.LastOutputBytes,
		hb.LastDurableSeq,
		stream,
		hb.LastOutputAtMS,
		hb.FactoryID,
		hb.RunID,
	)
	return err
}

func (s *Store) classifyBusyError(err error) {
	if err == nil {
		return
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		if c := coded.Code(); (c & 0xFF) == 5 {
			if c == 517 {
				s.busySnapshotErrors.Add(1)
			}
			s.busyErrors.Add(1)
			return
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "SQLITE_BUSY_SNAPSHOT") {
		s.busySnapshotErrors.Add(1)
		s.busyErrors.Add(1)
	} else if strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked") {
		s.busyErrors.Add(1)
	}
}

func resolveStorePaths(opts OpenOptions) (dbPath string, dataDir string, err error) {
	rawDB := strings.TrimSpace(opts.DBPath)
	rawDir := strings.TrimSpace(opts.DataDir)
	if rawDB == "" && rawDir == "" {
		return "", "", fmt.Errorf("%w: DataDir or DBPath is required", ErrInvalidArgument)
	}
	if rawDB == "" {
		rawDB = filepath.Join(rawDir, "control.db")
	}
	if IsNetworkPathSyntax(rawDB) || IsNetworkPathSyntax(rawDir) {
		return "", "", fmt.Errorf("%w: remote path rejected", ErrNetworkFilesystem)
	}
	absDB, err := filepath.Abs(rawDB)
	if err != nil {
		return "", "", fmt.Errorf("resolve db path: %w", err)
	}
	if rawDir == "" {
		dataDir = filepath.Dir(absDB)
	} else {
		dataDir, err = filepath.Abs(rawDir)
		if err != nil {
			return "", "", fmt.Errorf("resolve data dir: %w", err)
		}
	}
	return absDB, dataDir, nil
}

func defaultMmapSizeBytes() int64 {
	if runtime.GOOS == "windows" {
		return 0
	}
	return DefaultPOSIXMmapSizeBytes
}

func configureWriterConn(ctx context.Context, conn *sql.Conn) error {
	var tableCount int
	if err := conn.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`,
	).Scan(&tableCount); err != nil {
		return fmt.Errorf("inspect tables: %w", err)
	}
	if tableCount == 0 {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA page_size = %d;", DefaultPageSizeBytes)); err != nil {
			return fmt.Errorf("set page_size: %w", err)
		}
		if _, err := conn.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL;"); err != nil {
			return fmt.Errorf("set auto_vacuum=INCREMENTAL: %w", err)
		}
	}

	var mode string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode = WAL;").Scan(&mode); err != nil {
		return fmt.Errorf("set journal_mode=WAL: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("expected journal_mode=wal, got %q", mode)
	}
	return nil
}

func verifyReaderPool(ctx context.Context, reader *sql.DB) error {
	var queryOnly int
	if err := reader.QueryRowContext(ctx, "PRAGMA query_only;").Scan(&queryOnly); err != nil {
		return fmt.Errorf("verify reader query_only: %w", err)
	}
	if queryOnly != 1 {
		return fmt.Errorf("reader query_only=%d, want 1", queryOnly)
	}
	var mode string
	if err := reader.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&mode); err != nil {
		return fmt.Errorf("verify reader journal_mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("reader journal_mode=%q, want wal", mode)
	}
	return nil
}

func positiveOr[T ~int | ~int64](v, fallback T) T {
	if v <= 0 {
		return fallback
	}
	return v
}

func busyTimeoutMs(d time.Duration) int {
	return max(int(positiveOr(d, DefaultBusyTimeout)/time.Millisecond), 1)
}

func stopTimer(t *time.Timer) {
	if t != nil && !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

func openSQLitePool(dsn string, maxOpen, maxIdle int) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(0)
	return db, nil
}

func queryCheckpoint(ctx context.Context, q Querier, mode string) (CheckpointResult, error) {
	var res CheckpointResult
	err := q.QueryRowContext(
		ctx, fmt.Sprintf("PRAGMA wal_checkpoint(%s);", mode),
	).Scan(&res.Busy, &res.LogFrames, &res.Checkpointed)
	return res, err
}

func buildSQLiteURI(absPath string, readOnly bool, pragmas ...string) string {
	q := url.Values{}
	if readOnly {
		q.Set("mode", "ro")
	}
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	return formatSQLiteFileURI(absPath, q)
}

func buildWriterURI(absPath string, busyMs int, syncMode string, mmapSize int64) string {
	return buildSQLiteURI(absPath, false,
		fmt.Sprintf("busy_timeout(%d)", busyMs),
		"foreign_keys(ON)",
		"trusted_schema(OFF)",
		"checkpoint_fullfsync(ON)",
		"wal_autocheckpoint(0)",
		fmt.Sprintf("journal_size_limit(%d)", DefaultJournalSizeLimit),
		fmt.Sprintf("cache_size(%d)", DefaultWriterCacheSizeKiB),
		"temp_store(MEMORY)",
		fmt.Sprintf("mmap_size(%d)", mmapSize),
		fmt.Sprintf("synchronous(%s)", syncMode),
	)
}

func buildReaderURI(absPath string, busyMs int, mmapSize int64) string {
	return buildSQLiteURI(absPath, true,
		"query_only(ON)",
		fmt.Sprintf("busy_timeout(%d)", busyMs),
		"foreign_keys(ON)",
		"trusted_schema(OFF)",
		fmt.Sprintf("cache_size(%d)", DefaultReaderCacheSizeKiB),
		"temp_store(MEMORY)",
		fmt.Sprintf("mmap_size(%d)", mmapSize),
		"synchronous(NORMAL)",
	)
}

func buildCheckpointURI(absPath string, busyMs int) string {
	return buildSQLiteURI(absPath, false,
		fmt.Sprintf("busy_timeout(%d)", busyMs),
		"checkpoint_fullfsync(ON)",
		"wal_autocheckpoint(0)",
		fmt.Sprintf("journal_size_limit(%d)", DefaultJournalSizeLimit),
		fmt.Sprintf("cache_size(%d)", DefaultCkptCacheSizeKiB),
		"temp_store(MEMORY)",
		"trusted_schema(OFF)",
		"mmap_size(0)",
		"synchronous(NORMAL)",
	)
}

func formatSQLiteFileURI(absPath string, q url.Values) string {
	slash := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Scheme: "file", Path: slash, RawQuery: q.Encode()}
	return u.String()
}
