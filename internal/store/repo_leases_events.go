package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

func mapLeaseExecErr(action, leaseID, resourceID string, err error) error {
	if isUniqueConstraintErr(err) {
		return fmt.Errorf("%w: resource %q", ErrLeaseConflict, resourceID)
	}
	return fmt.Errorf("%s lease %q: %w", action, leaseID, err)
}

func upsertClaimLeaseTx(
	ctx context.Context,
	tx *sql.Tx,
	cl LeaseClaim,
	taskID, owner string,
	fenceToken uint64,
	nowStr, deadlineStr string,
	now, deadline time.Time,
) (Lease, error) {
	if strings.TrimSpace(cl.ResourceID) == "" || strings.TrimSpace(cl.ResourceKind) == "" {
		return Lease{}, fmt.Errorf("%w: lease resource_id and resource_kind are required",
			ErrInvalidArgument)
	}
	lease := Lease{
		LeaseID:      cl.LeaseID,
		ResourceID:   cl.ResourceID,
		ResourceKind: cl.ResourceKind,
		TaskID:       taskID,
		Owner:        owner,
		FenceToken:   fenceToken,
		State:        LeaseActive,
		AcquiredAt:   now,
		DeadlineAt:   deadline,
	}

	var existingTaskID string
	var existingLeaseState string
	err := tx.QueryRowContext(
		ctx, `SELECT task_id, state FROM leases WHERE lease_id = ?`, cl.LeaseID,
	).Scan(&existingTaskID, &existingLeaseState)
	if err == nil {
		if existingTaskID != taskID {
			return Lease{}, fmt.Errorf("%w: lease_id %q owned by task %q",
				ErrLeaseConflict, cl.LeaseID, existingTaskID)
		}
		if LeaseState(existingLeaseState) == LeaseFrozen {
			return Lease{}, fmt.Errorf(
				"%w: lease_id %q is frozen pending reconciliation",
				ErrLeaseConflict, cl.LeaseID,
			)
		}
		if _, updErr := tx.ExecContext(ctx, `
			UPDATE leases
			SET resource_id = ?, resource_kind = ?, owner = ?, fence_token = ?,
			    state = 'active', acquired_at = ?, deadline_at = ?, released_at = ''
			WHERE lease_id = ? AND state != 'frozen'`,
			cl.ResourceID, cl.ResourceKind, owner, int64(fenceToken),
			nowStr, deadlineStr, cl.LeaseID,
		); updErr != nil {
			return Lease{}, mapLeaseExecErr("update", cl.LeaseID, cl.ResourceID, updErr)
		}
		return lease, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Lease{}, err
	}

	var existingLeaseID string
	var existingResState string
	err = tx.QueryRowContext(ctx, `
		SELECT lease_id, state FROM leases
		WHERE resource_id = ? AND task_id = ? AND state IN ('active', 'frozen')`,
		cl.ResourceID, taskID,
	).Scan(&existingLeaseID, &existingResState)
	if err == nil {
		if LeaseState(existingResState) == LeaseFrozen {
			return Lease{}, fmt.Errorf(
				"%w: resource %q holds frozen lease %q pending reconciliation",
				ErrLeaseConflict, cl.ResourceID, existingLeaseID,
			)
		}
		if _, updErr := tx.ExecContext(ctx, `
			UPDATE leases
			SET resource_kind = ?, owner = ?, fence_token = ?, state = 'active',
			    acquired_at = ?, deadline_at = ?, released_at = ''
			WHERE lease_id = ? AND state = 'active'`,
			cl.ResourceKind, owner, int64(fenceToken), nowStr, deadlineStr, existingLeaseID,
		); updErr != nil {
			return Lease{}, mapLeaseExecErr("refresh", existingLeaseID, cl.ResourceID, updErr)
		}
		lease.LeaseID = existingLeaseID
		return lease, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Lease{}, err
	}

	if _, insErr := tx.ExecContext(ctx, `
		INSERT INTO leases (
			lease_id, resource_id, resource_kind, task_id, owner,
			fence_token, state, acquired_at, deadline_at, released_at
		) VALUES (?, ?, ?, ?, ?, ?, 'active', ?, ?, '')`,
		cl.LeaseID, cl.ResourceID, cl.ResourceKind, taskID, owner,
		int64(fenceToken), nowStr, deadlineStr,
	); insErr != nil {
		return Lease{}, mapLeaseExecErr("insert", cl.LeaseID, cl.ResourceID, insErr)
	}
	return lease, nil
}

const selectLeaseSQL = `
	SELECT lease_id, resource_id, resource_kind, task_id, owner,
	       fence_token, state, acquired_at, deadline_at, released_at
	FROM leases`

func (s *Store) GetLease(ctx context.Context, leaseID string) (Lease, error) {
	return queryOne(ctx, s, selectLeaseSQL+` WHERE lease_id = ?`, scanLease, leaseID)
}

func (s *Store) ListLeases(ctx context.Context, filter LeaseFilter) ([]Lease, error) {
	var conds []string
	var args []any
	if filter.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.ResourceID != "" {
		conds = append(conds, "resource_id = ?")
		args = append(args, filter.ResourceID)
	}
	if filter.State != "" {
		conds = append(conds, "state = ?")
		args = append(args, string(filter.State))
	}
	if filter.ExpiredBefore != nil && !filter.ExpiredBefore.IsZero() {
		conds = append(conds, "deadline_at <= ?")
		args = append(args, formatTime(*filter.ExpiredBefore))
	}
	query, args := buildFilteredQuery(selectLeaseSQL, conds, "acquired_at ASC, lease_id ASC", filter.Limit, args)
	return queryAll(ctx, s, "list leases", query, scanLease, args...)
}

// RenewLease extends an active lease's deadline using strict fence verification.
func (s *Store) RenewLease(
	ctx context.Context, leaseID string, fenceToken uint64, newDeadline time.Time,
) error {
	if fenceToken == 0 {
		return ErrStaleFence
	}
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		var curFence int64
		var curState string
		err := tx.QueryRowContext(
			ctx, `SELECT fence_token, state FROM leases WHERE lease_id = ?`, leaseID,
		).Scan(&curFence, &curState)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if uint64(curFence) != fenceToken {
			return fmt.Errorf("%w: lease %q got %d want %d", ErrStaleFence, leaseID, fenceToken, curFence)
		}
		if LeaseState(curState) != LeaseActive {
			return fmt.Errorf("%w: lease %q is %q", ErrInvalidArgument, leaseID, curState)
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE leases SET deadline_at = ?
			WHERE lease_id = ? AND fence_token = ? AND state = 'active'`,
			formatTime(newDeadline), leaseID, int64(fenceToken),
		)
		if err != nil {
			return err
		}
		return requireRowsAffected(res, ErrStaleFence)
	})
}

// ReleaseLease transitions an active/frozen lease to released using strict fence verification.
func (s *Store) ReleaseLease(
	ctx context.Context, leaseID string, fenceToken uint64, releasedAt time.Time,
) error {
	if fenceToken == 0 {
		return ErrStaleFence
	}
	relStr := formatTimeOrNow(releasedAt, s.now)
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		var curFence int64
		err := tx.QueryRowContext(
			ctx, `SELECT fence_token FROM leases WHERE lease_id = ?`, leaseID,
		).Scan(&curFence)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if uint64(curFence) != fenceToken {
			return fmt.Errorf("%w: lease %q got %d want %d", ErrStaleFence, leaseID, fenceToken, curFence)
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE leases SET state = 'released', released_at = ?
			WHERE lease_id = ? AND fence_token = ?`,
			relStr, leaseID, int64(fenceToken),
		)
		return err
	})
}

// UpdateLeaseState updates a lease's state directly (e.g. freezing or expiring).
func (s *Store) UpdateLeaseState(
	ctx context.Context, leaseID string, state LeaseState, releasedAt *time.Time,
) error {
	if !state.Valid() {
		return fmt.Errorf("%w: invalid lease state %q", ErrInvalidArgument, state)
	}
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE leases SET state = ?, released_at = ? WHERE lease_id = ?`,
			string(state), formatTimePtr(releasedAt), leaseID,
		)
		if isUniqueConstraintErr(err) {
			return fmt.Errorf("%w: lease %q", ErrLeaseConflict, leaseID)
		}
		if err != nil {
			return err
		}
		return requireRowsAffected(res, ErrNotFound)
	})
}

// ExpireStaleLeases marks all active leases whose deadline_at <= now as expired.
func (s *Store) ExpireStaleLeases(ctx context.Context, now time.Time) (int64, error) {
	nowStr := formatTimeOrNow(now, s.now)
	var expired int64
	err := s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			UPDATE leases
			SET state = 'expired', released_at = ?
			WHERE state = 'active' AND deadline_at <= ?`,
			nowStr, nowStr,
		)
		if execErr != nil {
			return execErr
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return raErr
		}
		expired = n
		return nil
	})
	return expired, err
}

func scanLease(sc rowScanner) (Lease, error) {
	var l Lease
	var fence int64
	var state, acqRaw, dlRaw, relRaw string
	err := sc.Scan(
		&l.LeaseID, &l.ResourceID, &l.ResourceKind, &l.TaskID, &l.Owner,
		&fence, &state, &acqRaw, &dlRaw, &relRaw,
	)
	if err != nil {
		return Lease{}, err
	}
	l.FenceToken = uint64(fence)
	l.State = LeaseState(state)
	if l.AcquiredAt, err = parseTime(acqRaw); err != nil {
		return Lease{}, err
	}
	if l.DeadlineAt, err = parseTime(dlRaw); err != nil {
		return Lease{}, err
	}
	if l.ReleasedAt, err = parseTimePtr(relRaw); err != nil {
		return Lease{}, err
	}
	return l, nil
}

const selectOutboxSQL = `
	SELECT outbox_id, task_id, operation_id, fence_token, target, action,
	       payload_json, status, dispatched_at, created_at, updated_at
	FROM outbox`

func (s *Store) GetOutbox(ctx context.Context, outboxID int64) (OutboxEntry, error) {
	return queryOne(ctx, s, selectOutboxSQL+` WHERE outbox_id = ?`, scanOutbox, outboxID)
}

// ListOutbox queries outbox rows ordered by ascending outbox_id.
func (s *Store) ListOutbox(ctx context.Context, filter OutboxFilter) ([]OutboxEntry, error) {
	var conds []string
	var args []any
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.OperationID != "" {
		conds = append(conds, "operation_id = ?")
		args = append(args, filter.OperationID)
	}
	query, args := buildFilteredQuery(selectOutboxSQL, conds, "outbox_id ASC", filter.Limit, args)
	return queryAll(ctx, s, "list outbox", query, scanOutbox, args...)
}

func (s *Store) UpdateOutboxStatus(
	ctx context.Context, outboxID int64, status OutboxStatus, dispatchedAt *time.Time,
) error {
	if !status.Valid() {
		return fmt.Errorf("%w: invalid outbox status %q", ErrInvalidArgument, status)
	}
	dispStr := formatTimePtr(dispatchedAt)
	return s.execRequireRow(ctx, `
		UPDATE outbox
		SET status = ?,
		    dispatched_at = CASE WHEN ? != '' THEN ? ELSE dispatched_at END,
		    updated_at = ?
		WHERE outbox_id = ?`,
		string(status), dispStr, dispStr, formatTime(s.now()), outboxID,
	)
}

func scanOutbox(sc rowScanner) (OutboxEntry, error) {
	var o OutboxEntry
	var taskID sql.NullString
	var fence int64
	var status, dispRaw, createdRaw, updatedRaw string
	err := sc.Scan(
		&o.OutboxID, &taskID, &o.OperationID, &fence, &o.Target, &o.Action,
		&o.PayloadJSON, &status, &dispRaw, &createdRaw, &updatedRaw,
	)
	if err != nil {
		return OutboxEntry{}, err
	}
	o.TaskID = taskID.String
	o.FenceToken = uint64(fence)
	o.Status = OutboxStatus(status)
	if o.DispatchedAt, err = parseTimePtr(dispRaw); err != nil {
		return OutboxEntry{}, err
	}
	if o.CreatedAt, err = parseTime(createdRaw); err != nil {
		return OutboxEntry{}, err
	}
	if o.UpdatedAt, err = parseTime(updatedRaw); err != nil {
		return OutboxEntry{}, err
	}
	return o, nil
}

// AppendEvent inserts an event deduplicated idempotently by
// (source, source_seq, schema_version). Returns (event, true, nil) when newly
// inserted and (existing, false, nil) on duplicate. Foreign key violations
// still fail rather than being silently ignored.
func (s *Store) AppendEvent(ctx context.Context, ev Event) (Event, bool, error) {
	if strings.TrimSpace(ev.Source) == "" || strings.TrimSpace(ev.EventType) == "" {
		return Event{}, false, fmt.Errorf("%w: event source and event_type are required",
			ErrInvalidArgument)
	}
	if ev.SourceSeq < 0 {
		return Event{}, false, fmt.Errorf("%w: source_seq must be >= 0", ErrInvalidArgument)
	}
	schemaVer := ev.SchemaVersion
	if schemaVer == 0 {
		schemaVer = 1
	}
	if schemaVer < 1 {
		return Event{}, false, fmt.Errorf("%w: schema_version must be >= 1", ErrInvalidArgument)
	}
	payloadJSON, err := normalizeJSONObject(ev.PayloadJSON)
	if err != nil {
		return Event{}, false, err
	}
	createdAt := formatTimeOrNow(ev.CreatedAt, s.now)

	var out Event
	var inserted bool
	err = s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			INSERT INTO events (
				source, source_seq, schema_version, event_type,
				goal_id, task_id, payload_json, redacted, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(source, source_seq, schema_version) DO NOTHING`,
			ev.Source, ev.SourceSeq, schemaVer, ev.EventType,
			nullableString(ev.GoalID), nullableString(ev.TaskID),
			payloadJSON, boolToInt(ev.Redacted), createdAt,
		)
		if execErr != nil {
			return fmt.Errorf("append event: %w", execErr)
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return raErr
		}
		if n == 1 {
			id, idErr := res.LastInsertId()
			if idErr != nil {
				return idErr
			}
			ts, parseErr := parseTime(createdAt)
			if parseErr != nil {
				return parseErr
			}
			out = ev
			out.EventID = id
			out.SchemaVersion = schemaVer
			out.PayloadJSON = payloadJSON
			out.CreatedAt = ts
			inserted = true
			return nil
		}

		existing, scanErr := scanEvent(tx.QueryRowContext(
			ctx, selectEventSQL+` WHERE source = ? AND source_seq = ? AND schema_version = ?`,
			ev.Source, ev.SourceSeq, schemaVer,
		))
		if scanErr != nil {
			return scanErr
		}
		out = existing
		inserted = false
		return nil
	})
	return out, inserted, err
}

const selectEventSQL = `
	SELECT event_id, source, source_seq, schema_version, event_type,
	       goal_id, task_id, payload_json, redacted, created_at
	FROM events`

// ReadEventsSince returns events with event_id > afterEventID ordered ascending.
func (s *Store) ReadEventsSince(
	ctx context.Context, afterEventID int64, filter EventFilter,
) ([]Event, error) {
	conds := []string{"event_id > ?"}
	args := []any{afterEventID}
	if filter.GoalID != "" {
		conds = append(conds, "goal_id = ?")
		args = append(args, filter.GoalID)
	}
	if filter.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.Source != "" {
		conds = append(conds, "source = ?")
		args = append(args, filter.Source)
	}
	if filter.EventType != "" {
		conds = append(conds, "event_type = ?")
		args = append(args, filter.EventType)
	}
	query, args := buildFilteredQuery(selectEventSQL, conds, "event_id ASC", filter.Limit, args)
	return queryAll(ctx, s, fmt.Sprintf("read events since %d", afterEventID), query, scanEvent, args...)
}

func scanEvent(sc rowScanner) (Event, error) {
	var ev Event
	var goalID, taskID sql.NullString
	var redacted int
	var createdRaw string
	err := sc.Scan(
		&ev.EventID, &ev.Source, &ev.SourceSeq, &ev.SchemaVersion, &ev.EventType,
		&goalID, &taskID, &ev.PayloadJSON, &redacted, &createdRaw,
	)
	if err != nil {
		return Event{}, err
	}
	ev.GoalID = goalID.String
	ev.TaskID = taskID.String
	ev.Redacted = redacted != 0
	if ev.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Event{}, err
	}
	return ev, nil
}
