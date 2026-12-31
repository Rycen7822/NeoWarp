package store

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Default thresholds for the dedicated WAL checkpoint coordinator.
const (
	DefaultCheckpointNotifyDebounce = 50 * time.Millisecond
	DefaultCheckpointPassiveFrames  = 4000
	DefaultCheckpointPassiveMaxAge  = 30 * time.Second
	DefaultCheckpointTruncateFrames = 16000
	DefaultCheckpointTruncateIdle   = 5 * time.Second
	DefaultCheckpointStarvedAfter   = 10 * time.Second
	TruncateBusyTimeoutMs           = 500
)

type checkpointConfig struct {
	dbPath           string
	busyMs           int
	passiveFrames    int
	passiveMaxAge    time.Duration
	truncateFrames   int
	truncateIdle     time.Duration
	starvedThreshold time.Duration
	readerIdleFor    func() time.Duration
}

type checkpointMetrics struct {
	passive          int64
	truncate         int64
	starved          int64
	lastLogFrames    int64
	lastCheckpointed int64
}

type checkpointCoord struct {
	cfg      checkpointConfig
	db       *sql.DB
	notifyCh chan struct{}
	stopCh   chan struct{}
	doneCh   chan struct{}

	stopOnce sync.Once
	pending  atomic.Bool

	passiveCount     atomic.Int64
	truncateCount    atomic.Int64
	starvedCount     atomic.Int64
	lastLogFrames    atomic.Int64
	lastCheckpointed atomic.Int64
}

func startCheckpointCoord(ctx context.Context, cfg checkpointConfig) (*checkpointCoord, error) {
	cfg.passiveFrames = positiveOr(cfg.passiveFrames, DefaultCheckpointPassiveFrames)
	cfg.passiveMaxAge = positiveOr(cfg.passiveMaxAge, DefaultCheckpointPassiveMaxAge)
	cfg.truncateFrames = positiveOr(cfg.truncateFrames, DefaultCheckpointTruncateFrames)
	cfg.truncateIdle = positiveOr(cfg.truncateIdle, DefaultCheckpointTruncateIdle)
	cfg.starvedThreshold = positiveOr(cfg.starvedThreshold, DefaultCheckpointStarvedAfter)
	cfg.busyMs = positiveOr(cfg.busyMs, busyTimeoutMs(0))

	db, err := openSQLitePool(buildCheckpointURI(cfg.dbPath, cfg.busyMs), 1, 1)
	if err != nil {
		return nil, fmt.Errorf("open checkpoint sqlite: %w", err)
	}

	initRes, err := queryCheckpoint(ctx, db, "NOOP")
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("verify wal_checkpoint(NOOP): %w", err)
	}

	c := &checkpointCoord{
		cfg:      cfg,
		db:       db,
		notifyCh: make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	c.recordFrames(initRes)
	go c.loop()
	return c, nil
}

func (c *checkpointCoord) NotifyWrite() {
	if c.pending.Swap(true) {
		return
	}
	select {
	case c.notifyCh <- struct{}{}:
	default:
	}
}

func (c *checkpointCoord) Stop() error {
	c.stopOnce.Do(func() {
		close(c.stopCh)
		<-c.doneCh
	})
	return c.db.Close()
}

func (c *checkpointCoord) ShrinkMemory(ctx context.Context) error {
	if c == nil || c.db == nil {
		return nil
	}
	_, err := c.db.ExecContext(ctx, "PRAGMA shrink_memory;")
	return err
}

func (c *checkpointCoord) Metrics() checkpointMetrics {
	return checkpointMetrics{
		passive:          c.passiveCount.Load(),
		truncate:         c.truncateCount.Load(),
		starved:          c.starvedCount.Load(),
		lastLogFrames:    c.lastLogFrames.Load(),
		lastCheckpointed: c.lastCheckpointed.Load(),
	}
}

func (c *checkpointCoord) recordFrames(res CheckpointResult) {
	c.lastLogFrames.Store(int64(res.LogFrames))
	c.lastCheckpointed.Store(int64(res.Checkpointed))
}

func (c *checkpointCoord) loop() {
	defer close(c.doneCh)

	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	var retryTimer *time.Timer
	var retryC <-chan time.Time

	lastAttemptLog := 0
	lastCkptAt := time.Now()
	var starvedSince time.Time

	defer func() {
		stopTimer(debounceTimer)
		stopTimer(retryTimer)
	}()

	scheduleRetry := func(wait time.Duration) {
		stopTimer(retryTimer)
		if wait <= 0 {
			retryTimer = nil
			retryC = nil
			return
		}
		retryTimer = time.NewTimer(wait)
		retryC = retryTimer.C
	}

	evaluate := func(forceAge bool) {
		ctx, cancel := context.WithTimeout(context.Background(), DefaultBusyTimeout)
		defer cancel()

		res, err := queryCheckpoint(ctx, c.db, "NOOP")
		if err != nil {
			return
		}
		c.recordFrames(res)

		if res.LogFrames >= 0 && res.LogFrames < lastAttemptLog {
			lastAttemptLog = 0
		}
		uncheckpointed := max(res.LogFrames-res.Checkpointed, 0)
		added := max(res.LogFrames-max(res.Checkpointed, lastAttemptLog), 0)

		readerIdle := time.Duration(0)
		if c.cfg.readerIdleFor != nil {
			readerIdle = c.cfg.readerIdleFor()
		}

		needTruncate := res.LogFrames >= c.cfg.truncateFrames ||
			(res.LogFrames > 0 && readerIdle >= c.cfg.truncateIdle)
		needPassive := !needTruncate && (added >= c.cfg.passiveFrames ||
			(uncheckpointed > 0 && (forceAge || time.Since(lastCkptAt) >= c.cfg.passiveMaxAge)))

		attempted := needTruncate || needPassive
		if needTruncate {
			lastAttemptLog = res.LogFrames
			if next, err := c.runTruncate(ctx); err == nil {
				c.truncateCount.Add(1)
				lastCkptAt = time.Now()
				res = next
			}
		} else if needPassive {
			lastAttemptLog = res.LogFrames
			if next, err := queryCheckpoint(ctx, c.db, "PASSIVE"); err == nil {
				c.passiveCount.Add(1)
				lastCkptAt = time.Now()
				res = next
			}
		}

		if attempted {
			if noop, err := queryCheckpoint(ctx, c.db, "NOOP"); err == nil {
				if res.Busy == 0 {
					res.Busy = noop.Busy
				}
				res.LogFrames = noop.LogFrames
				res.Checkpointed = noop.Checkpointed
			}
			c.recordFrames(res)
			if res.LogFrames >= 0 && res.LogFrames < lastAttemptLog {
				lastAttemptLog = 0
			}
		}

		stillPending := res.LogFrames > res.Checkpointed
		if res.Busy == 1 && (stillPending || res.LogFrames > 0) {
			if starvedSince.IsZero() {
				starvedSince = time.Now()
			} else if time.Since(starvedSince) > c.cfg.starvedThreshold {
				c.starvedCount.Add(1)
				starvedSince = time.Now()
			}
		} else if !stillPending && res.Busy == 0 {
			starvedSince = time.Time{}
		}

		switch {
		case stillPending:
			scheduleRetry(min(c.cfg.passiveMaxAge, c.cfg.truncateIdle))
		case res.LogFrames > 0:
			rem := c.cfg.truncateIdle - readerIdle
			if rem <= 0 {
				rem = c.cfg.truncateIdle
			}
			scheduleRetry(rem)
		default:
			lastAttemptLog = 0
			scheduleRetry(0)
		}
	}

	for {
		select {
		case <-c.stopCh:
			return
		case <-c.notifyCh:
			if debounceTimer == nil {
				debounceTimer = time.NewTimer(DefaultCheckpointNotifyDebounce)
				debounceC = debounceTimer.C
			}
		case <-debounceC:
			debounceTimer = nil
			debounceC = nil
			c.pending.Store(false)
			evaluate(false)
		case <-retryC:
			retryTimer = nil
			retryC = nil
			evaluate(true)
		}
	}
}

func (c *checkpointCoord) runTruncate(ctx context.Context) (CheckpointResult, error) {
	_, _ = c.db.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d;", TruncateBusyTimeoutMs))
	defer func() {
		_, _ = c.db.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout = %d;", c.cfg.busyMs))
	}()
	return queryCheckpoint(ctx, c.db, "TRUNCATE")
}
