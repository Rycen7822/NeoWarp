package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// DefaultPruneBatchSize bounds rows deleted per transaction during retention pruning.
const DefaultPruneBatchSize = 500

// CheckpointResult reports the values returned by PRAGMA wal_checkpoint(TRUNCATE).
type CheckpointResult struct {
	Busy         int `json:"busy"`
	LogFrames    int `json:"log_frames"`
	Checkpointed int `json:"checkpointed"`
}

// PruneOptions configures batched retention pruning for events and metrics plus
// incremental space reclamation.
type PruneOptions struct {
	// EventsBefore deletes events with created_at < EventsBefore when non-zero.
	EventsBefore time.Time

	// MetricsBefore deletes metrics with recorded_at < MetricsBefore when non-zero.
	MetricsBefore time.Time

	// BatchSize bounds rows deleted per write transaction (defaults to 500).
	BatchSize int

	// MaxBatches limits total batches per table (0 means prune until caught up).
	MaxBatches int

	// VacuumPages specifies N for PRAGMA incremental_vacuum(N). When > 0 or
	// RunVacuum is true, incremental vacuum runs after pruning.
	VacuumPages int

	// RunVacuum triggers PRAGMA incremental_vacuum even when VacuumPages == 0
	// (reclaiming all available freelist pages).
	RunVacuum bool
}

// PruneResult summarizes batched retention pruning and incremental vacuum work.
type PruneResult struct {
	EventsDeleted  int64 `json:"events_deleted"`
	MetricsDeleted int64 `json:"metrics_deleted"`
	EventBatches   int   `json:"event_batches"`
	MetricBatches  int   `json:"metric_batches"`
	VacuumCalls    int   `json:"vacuum_calls"`
}

func (s *Store) withWriterLocked(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return fn()
}

// CheckpointTruncate executes a controlled PRAGMA wal_checkpoint(TRUNCATE)
// under the single-writer lock.
func (s *Store) CheckpointTruncate(ctx context.Context) (CheckpointResult, error) {
	var res CheckpointResult
	err := s.withWriterLocked(ctx, func() error {
		if err := s.writer.QueryRowContext(
			ctx, "PRAGMA wal_checkpoint(TRUNCATE);",
		).Scan(&res.Busy, &res.LogFrames, &res.Checkpointed); err != nil {
			return fmt.Errorf("wal_checkpoint(TRUNCATE): %w", err)
		}
		return nil
	})
	return res, err
}

// IncrementalVacuum reclaims up to pages freelist pages via
// PRAGMA incremental_vacuum(N) (or all freelist pages when pages <= 0).
func (s *Store) IncrementalVacuum(ctx context.Context, pages int) error {
	return s.withWriterLocked(ctx, func() error {
		stmt := "PRAGMA incremental_vacuum;"
		if pages > 0 {
			stmt = fmt.Sprintf("PRAGMA incremental_vacuum(%d);", pages)
		}
		if _, err := s.writer.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec %q: %w", stmt, err)
		}
		return nil
	})
}

// PruneRetention deletes expired rows from events and metrics in bounded
// per-batch transactions and optionally reclaims freelist pages via
// PRAGMA incremental_vacuum(N).
func (s *Store) PruneRetention(ctx context.Context, opts PruneOptions) (PruneResult, error) {
	if err := ctx.Err(); err != nil {
		return PruneResult{}, err
	}
	if err := s.checkOpen(); err != nil {
		return PruneResult{}, err
	}

	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultPruneBatchSize
	}

	var res PruneResult
	if !opts.EventsBefore.IsZero() {
		deleted, batches, err := s.pruneExpiredRows(ctx, "events", "event_id", "created_at", opts.EventsBefore, batchSize, opts.MaxBatches)
		res.EventsDeleted, res.EventBatches = deleted, batches
		if err != nil {
			return res, fmt.Errorf("prune events: %w", err)
		}
	}

	if !opts.MetricsBefore.IsZero() {
		deleted, batches, err := s.pruneExpiredRows(ctx, "metrics", "metric_id", "recorded_at", opts.MetricsBefore, batchSize, opts.MaxBatches)
		res.MetricsDeleted, res.MetricBatches = deleted, batches
		if err != nil {
			return res, fmt.Errorf("prune metrics: %w", err)
		}
	}

	if opts.RunVacuum || opts.VacuumPages > 0 {
		if err := s.IncrementalVacuum(ctx, opts.VacuumPages); err != nil {
			return res, err
		}
		res.VacuumCalls++
	}
	return res, nil
}

func (s *Store) pruneExpiredRows(
	ctx context.Context,
	table, pkCol, timeCol string,
	before time.Time,
	batchSize, maxBatches int,
) (int64, int, error) {
	deleteSQL := fmt.Sprintf(
		`DELETE FROM %s WHERE %s IN (SELECT %s FROM %s WHERE %s < ? ORDER BY %s ASC LIMIT ?)`,
		table, pkCol, pkCol, table, timeCol, pkCol,
	)
	return s.pruneTableBatched(ctx, deleteSQL, formatTime(before), batchSize, maxBatches)
}

func (s *Store) pruneTableBatched(
	ctx context.Context,
	deleteSQL string,
	cutoff string,
	batchSize int,
	maxBatches int,
) (int64, int, error) {
	var totalDeleted int64
	var batches int

	for {
		if err := ctx.Err(); err != nil {
			return totalDeleted, batches, err
		}
		if maxBatches > 0 && batches >= maxBatches {
			break
		}

		var batchDeleted int64
		err := s.withWriterTx(ctx, func(tx *sql.Tx) error {
			execRes, execErr := tx.ExecContext(ctx, deleteSQL, cutoff, batchSize)
			if execErr != nil {
				return execErr
			}
			n, raErr := execRes.RowsAffected()
			if raErr != nil {
				return raErr
			}
			batchDeleted = n
			return nil
		})
		if err != nil {
			return totalDeleted, batches, err
		}
		if batchDeleted == 0 {
			break
		}
		totalDeleted += batchDeleted
		batches++
		if batchDeleted < int64(batchSize) {
			break
		}
	}
	return totalDeleted, batches, nil
}
