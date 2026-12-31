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
	if cfg.passiveFrames <= 0 {
		cfg.passiveFrames = DefaultCheckpointPassiveFrames
	}
	if cfg.passiveMaxAge <= 0 {
		cfg.passiveMaxAge = DefaultCheckpointPassiveMaxAge
	}
	if cfg.truncateFrames <= 0 {
		cfg.truncateFrames = DefaultCheckpointTruncateFrames
	}
	if cfg.truncateIdle <= 0 {
		cfg.truncateIdle = DefaultCheckpointTruncateIdle
	}
	if cfg.starvedThreshold <= 0 {
		cfg.starvedThreshold = DefaultCheckpointStarvedAfter
	}
	if cfg.busyMs <= 0 {
		cfg.busyMs = int(DefaultBusyTimeout / time.Millisecond)
	}

	db, err := sql.Open("sqlite", buildCheckpointURI(cfg.dbPath, cfg.busyMs))
	if err != nil {
		return nil, fmt.Errorf("open checkpoint sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	var busy, logFrames, ckpt int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(NOOP);").Scan(&busy, &logFrames, &ckpt); err != nil {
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
	c.lastLogFrames.Store(int64(logFrames))
	c.lastCheckpointed.Store(int64(ckpt))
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

func (c *checkpointCoord) Metrics() checkpointMetrics {
	return checkpointMetrics{
		passive:          c.passiveCount.Load(),
		truncate:         c.truncateCount.Load(),
		starved:          c.starvedCount.Load(),
		lastLogFrames:    c.lastLogFrames.Load(),
		lastCheckpointed: c.lastCheckpointed.Load(),
	}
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

	stopTimer := func(t *time.Timer) {
		if t != nil {
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
		}
	}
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

		busy, logFrames, ckpt, err := c.runNoop(ctx)
		if err != nil {
			return
		}
		c.lastLogFrames.Store(int64(logFrames))
		c.lastCheckpointed.Store(int64(ckpt))

		if logFrames >= 0 && logFrames < lastAttemptLog {
			lastAttemptLog = 0
		}
		uncheckpointed := 0
		if logFrames > ckpt {
			uncheckpointed = logFrames - ckpt
		}
		base := ckpt
		if lastAttemptLog > base {
			base = lastAttemptLog
		}
		added := 0
		if logFrames > base {
			added = logFrames - base
		}

		readerIdle := time.Duration(0)
		if c.cfg.readerIdleFor != nil {
			readerIdle = c.cfg.readerIdleFor()
		}

		needTruncate := logFrames >= c.cfg.truncateFrames ||
			(logFrames > 0 && readerIdle >= c.cfg.truncateIdle)
		needPassive := !needTruncate && (added >= c.cfg.passiveFrames ||
			(uncheckpointed > 0 && (forceAge || time.Since(lastCkptAt) >= c.cfg.passiveMaxAge)))

		attempted := false
		if needTruncate {
			attempted = true
			lastAttemptLog = logFrames
			tBusy, tLog, tCkpt, tErr := c.runTruncate(ctx)
			if tErr == nil {
				c.truncateCount.Add(1)
				lastCkptAt = time.Now()
				busy, logFrames, ckpt = tBusy, tLog, tCkpt
			}
		} else if needPassive {
			attempted = true
			lastAttemptLog = logFrames
			pBusy, pLog, pCkpt, pErr := c.runPassive(ctx)
			if pErr == nil {
				c.passiveCount.Add(1)
				lastCkptAt = time.Now()
				busy, logFrames, ckpt = pBusy, pLog, pCkpt
			}
		}

		if attempted {
			if nBusy, nLog, nCkpt, nErr := c.runNoop(ctx); nErr == nil {
				if busy == 0 {
					busy = nBusy
				}
				logFrames = nLog
				ckpt = nCkpt
			}
			c.lastLogFrames.Store(int64(logFrames))
			c.lastCheckpointed.Store(int64(ckpt))
			if logFrames >= 0 && logFrames < lastAttemptLog {
				lastAttemptLog = 0
			}
		}

		stillPending := logFrames > ckpt
		if busy == 1 && (stillPending || logFrames > 0) {
			if starvedSince.IsZero() {
				starvedSince = time.Now()
			} else if time.Since(starvedSince) > c.cfg.starvedThreshold {
				c.starvedCount.Add(1)
				starvedSince = time.Now()
			}
		} else if !stillPending && busy == 0 {
			starvedSince = time.Time{}
		}

		switch {
		case stillPending:
			wait := c.cfg.passiveMaxAge
			if c.cfg.truncateIdle < wait {
				wait = c.cfg.truncateIdle
			}
			scheduleRetry(wait)
		case logFrames > 0:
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

func (c *checkpointCoord) runNoop(ctx context.Context) (int, int, int, error) {
	var busy, logFrames, ckpt int
	err := c.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(NOOP);").Scan(&busy, &logFrames, &ckpt)
	return busy, logFrames, ckpt, err
}

func (c *checkpointCoord) runPassive(ctx context.Context) (int, int, int, error) {
	var busy, logFrames, ckpt int
	err := c.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);").Scan(&busy, &logFrames, &ckpt)
	return busy, logFrames, ckpt, err
}

func (c *checkpointCoord) runTruncate(ctx context.Context) (int, int, int, error) {
	_, _ = c.db.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d;", TruncateBusyTimeoutMs))
	defer func() {
		_, _ = c.db.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout = %d;", c.cfg.busyMs))
	}()
	var busy, logFrames, ckpt int
	err := c.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logFrames, &ckpt)
	return busy, logFrames, ckpt, err
}
