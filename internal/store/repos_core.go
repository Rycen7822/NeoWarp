package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

// ============================================================================
// 1. goals repository
// ============================================================================

// CreateGoal inserts a new durable goal into the goals table.
func (s *Store) CreateGoal(ctx context.Context, g domain.Goal) error {
	if err := g.Validate(); err != nil {
		return err
	}
	criteriaJSON, err := marshalJSONSlice(g.AcceptanceCriteria)
	if err != nil {
		return fmt.Errorf("marshal acceptance_criteria: %w", err)
	}
	now := s.now()
	createdAt := formatTimeOrNow(g.CreatedAt, func() time.Time { return now })
	updatedAt := formatTimeOrNow(g.UpdatedAt, func() time.Time { return now })

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO goals (
				goal_id, workspace_id, title, description, state,
				acceptance_criteria_json, cost_usd_budget, token_budget,
				turn_budget, wall_clock_budget_ms, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			g.GoalID, g.WorkspaceID, g.Title, g.Description, string(g.State),
			criteriaJSON, g.Budgets.CostUSDBudget, g.Budgets.TokenBudget,
			g.Budgets.TurnBudget, g.Budgets.WallClockBudgetMs,
			createdAt, updatedAt,
		)
		return execErr
	})
}

// GetGoal reads a goal by goal_id from the read-only pool.
func (s *Store) GetGoal(ctx context.Context, goalID string) (domain.Goal, error) {
	if err := s.checkOpen(); err != nil {
		return domain.Goal{}, err
	}
	row := s.reader.QueryRowContext(ctx, `
		SELECT goal_id, workspace_id, title, description, state,
		       acceptance_criteria_json, cost_usd_budget, token_budget,
		       turn_budget, wall_clock_budget_ms, created_at, updated_at
		FROM goals
		WHERE goal_id = ?`, goalID,
	)
	g, err := scanGoal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Goal{}, ErrNotFound
	}
	return g, err
}

// ListGoals queries goals filtered by workspace and/or state.
func (s *Store) ListGoals(ctx context.Context, filter GoalFilter) ([]domain.Goal, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.WorkspaceID != "" {
		conds = append(conds, "workspace_id = ?")
		args = append(args, filter.WorkspaceID)
	}
	if filter.State != "" {
		conds = append(conds, "state = ?")
		args = append(args, string(filter.State))
	}
	query := `
		SELECT goal_id, workspace_id, title, description, state,
		       acceptance_criteria_json, cost_usd_budget, token_budget,
		       turn_budget, wall_clock_budget_ms, created_at, updated_at
		FROM goals`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at ASC, goal_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}
	defer rows.Close()

	var out []domain.Goal
	for rows.Next() {
		g, scanErr := scanGoal(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// UpdateGoal updates mutable fields of an existing goal.
func (s *Store) UpdateGoal(ctx context.Context, g domain.Goal) error {
	if err := g.Validate(); err != nil {
		return err
	}
	criteriaJSON, err := marshalJSONSlice(g.AcceptanceCriteria)
	if err != nil {
		return fmt.Errorf("marshal acceptance_criteria: %w", err)
	}
	updatedAt := formatTimeOrNow(g.UpdatedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			UPDATE goals
			SET workspace_id = ?, title = ?, description = ?, state = ?,
			    acceptance_criteria_json = ?, cost_usd_budget = ?, token_budget = ?,
			    turn_budget = ?, wall_clock_budget_ms = ?, updated_at = ?
			WHERE goal_id = ?`,
			g.WorkspaceID, g.Title, g.Description, string(g.State),
			criteriaJSON, g.Budgets.CostUSDBudget, g.Budgets.TokenBudget,
			g.Budgets.TurnBudget, g.Budgets.WallClockBudgetMs, updatedAt, g.GoalID,
		)
		if execErr != nil {
			return execErr
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return raErr
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// UpdateGoalState transitions a goal's state.
func (s *Store) UpdateGoalState(ctx context.Context, goalID string, state domain.GoalState) error {
	if !state.Valid() {
		return fmt.Errorf("%w: invalid goal state %q", ErrInvalidArgument, state)
	}
	updatedAt := formatTime(s.now())
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(
			ctx, `UPDATE goals SET state = ?, updated_at = ? WHERE goal_id = ?`,
			string(state), updatedAt, goalID,
		)
		if execErr != nil {
			return execErr
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return raErr
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// DeleteGoal removes a goal (and cascading child rows per schema FKs).
func (s *Store) DeleteGoal(ctx context.Context, goalID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM goals WHERE goal_id = ?`, goalID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanGoal(sc rowScanner) (domain.Goal, error) {
	var g domain.Goal
	var state, criteriaRaw, createdRaw, updatedRaw string
	err := sc.Scan(
		&g.GoalID, &g.WorkspaceID, &g.Title, &g.Description, &state,
		&criteriaRaw, &g.Budgets.CostUSDBudget, &g.Budgets.TokenBudget,
		&g.Budgets.TurnBudget, &g.Budgets.WallClockBudgetMs,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return domain.Goal{}, err
	}
	g.State = domain.GoalState(state)
	g.AcceptanceCriteria, err = unmarshalJSONSlice[string](criteriaRaw)
	if err != nil {
		return domain.Goal{}, fmt.Errorf("unmarshal acceptance_criteria: %w", err)
	}
	if g.CreatedAt, err = parseTime(createdRaw); err != nil {
		return domain.Goal{}, err
	}
	if g.UpdatedAt, err = parseTime(updatedRaw); err != nil {
		return domain.Goal{}, err
	}
	return g, nil
}

// ============================================================================
// 2. operations repository
// ============================================================================

// RecordOperation inserts a unique operation_id bound to its canonical payload
// SHA-256 hash. Re-submitting the identical operation_id with an identical
// canonical payload hash is an idempotent no-op returning (existing, false, nil).
// Reusing the same operation_id with a different payload hash returns
// ErrOperationPayloadMismatch.
func (s *Store) RecordOperation(
	ctx context.Context, req RecordOperationRequest,
) (Operation, bool, error) {
	if strings.TrimSpace(req.OperationID) == "" || strings.TrimSpace(req.Kind) == "" {
		return Operation{}, false, fmt.Errorf("%w: operation_id and kind are required",
			ErrInvalidArgument)
	}
	state := req.State
	if state == "" {
		state = domain.OperationPending
	}
	if !state.Valid() {
		return Operation{}, false, fmt.Errorf("%w: invalid operation state %q",
			ErrInvalidArgument, state)
	}

	payloadJSON, payloadHash, err := resolveCanonicalPayload(
		req.Payload, req.PayloadJSON, req.PayloadHash,
	)
	if err != nil {
		return Operation{}, false, err
	}

	now := s.now()
	createdAt := formatTimeOrNow(req.CreatedAt, func() time.Time { return now })

	var out Operation
	var created bool
	err = s.withWriterTx(ctx, func(tx *sql.Tx) error {
		op, ins, txErr := recordOperationTx(ctx, tx, operationInsertParams{
			operationID:      req.OperationID,
			kind:             req.Kind,
			payloadHash:      payloadHash,
			payloadJSON:      payloadJSON,
			state:            state,
			externalEntityID: req.ExternalEntityID,
			resultJSON:       req.ResultJSON,
			errorMessage:     req.ErrorMessage,
			createdAt:        createdAt,
		})
		if txErr != nil {
			return txErr
		}
		out = op
		created = ins
		return nil
	})
	return out, created, err
}

type operationInsertParams struct {
	operationID      string
	kind             string
	payloadHash      string
	payloadJSON      string
	state            domain.OperationState
	externalEntityID string
	resultJSON       string
	errorMessage     string
	createdAt        string
}

func recordOperationTx(
	ctx context.Context, tx *sql.Tx, p operationInsertParams,
) (Operation, bool, error) {
	existing, err := queryOperationTx(ctx, tx, p.operationID)
	if err == nil {
		if existing.PayloadHash != p.payloadHash {
			return Operation{}, false, fmt.Errorf(
				"%w: operation_id=%q got=%q want=%q",
				ErrOperationPayloadMismatch, p.operationID, p.payloadHash, existing.PayloadHash,
			)
		}
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Operation{}, false, err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO operations (
			operation_id, kind, payload_hash, payload_json, state,
			external_entity_id, result_json, error_message, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.operationID, p.kind, p.payloadHash, p.payloadJSON, string(p.state),
		p.externalEntityID, p.resultJSON, p.errorMessage, p.createdAt, p.createdAt,
	)
	if err != nil {
		return Operation{}, false, fmt.Errorf("insert operation %q: %w", p.operationID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Operation{}, false, err
	}
	ts, err := parseTime(p.createdAt)
	if err != nil {
		return Operation{}, false, err
	}
	return Operation{
		ID:               id,
		OperationID:      p.operationID,
		Kind:             p.kind,
		PayloadHash:      p.payloadHash,
		PayloadJSON:      p.payloadJSON,
		State:            p.state,
		ExternalEntityID: p.externalEntityID,
		ResultJSON:       p.resultJSON,
		ErrorMessage:     p.errorMessage,
		CreatedAt:        ts,
		UpdatedAt:        ts,
	}, true, nil
}

// GetOperation reads an operation record by operation_id.
func (s *Store) GetOperation(ctx context.Context, operationID string) (Operation, error) {
	if err := s.checkOpen(); err != nil {
		return Operation{}, err
	}
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, operation_id, kind, payload_hash, payload_json, state,
		       external_entity_id, result_json, error_message, created_at, updated_at
		FROM operations
		WHERE operation_id = ?`, operationID,
	)
	op, err := scanOperation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	return op, err
}

// ListOperations queries operations filtered by state and/or kind.
func (s *Store) ListOperations(ctx context.Context, filter OperationFilter) ([]Operation, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.State != "" {
		conds = append(conds, "state = ?")
		args = append(args, string(filter.State))
	}
	if filter.Kind != "" {
		conds = append(conds, "kind = ?")
		args = append(args, filter.Kind)
	}
	query := `
		SELECT id, operation_id, kind, payload_hash, payload_json, state,
		       external_entity_id, result_json, error_message, created_at, updated_at
		FROM operations`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list operations: %w", err)
	}
	defer rows.Close()

	var out []Operation
	for rows.Next() {
		op, scanErr := scanOperation(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, op)
	}
	return out, rows.Err()
}

// UpdateOperationState updates an operation's lifecycle state and outcome fields.
func (s *Store) UpdateOperationState(
	ctx context.Context,
	operationID string,
	state domain.OperationState,
	externalEntityID, resultJSON, errMsg string,
) error {
	if !state.Valid() {
		return fmt.Errorf("%w: invalid operation state %q", ErrInvalidArgument, state)
	}
	updatedAt := formatTime(s.now())
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE operations
			SET state = ?, external_entity_id = ?, result_json = ?,
			    error_message = ?, updated_at = ?
			WHERE operation_id = ?`,
			string(state), externalEntityID, resultJSON, errMsg, updatedAt, operationID,
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func queryOperationTx(ctx context.Context, tx *sql.Tx, operationID string) (Operation, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT id, operation_id, kind, payload_hash, payload_json, state,
		       external_entity_id, result_json, error_message, created_at, updated_at
		FROM operations
		WHERE operation_id = ?`, operationID,
	)
	op, err := scanOperation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	return op, err
}

func scanOperation(sc rowScanner) (Operation, error) {
	var op Operation
	var state, createdRaw, updatedRaw string
	err := sc.Scan(
		&op.ID, &op.OperationID, &op.Kind, &op.PayloadHash, &op.PayloadJSON,
		&state, &op.ExternalEntityID, &op.ResultJSON, &op.ErrorMessage,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return Operation{}, err
	}
	op.State = domain.OperationState(state)
	if op.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Operation{}, err
	}
	if op.UpdatedAt, err = parseTime(updatedRaw); err != nil {
		return Operation{}, err
	}
	return op, nil
}

func resolveCanonicalPayload(
	payload any, payloadJSON string, explicitHash string,
) (string, string, error) {
	var raw []byte
	hasPayload := false
	switch {
	case payload != nil:
		b, err := json.Marshal(payload)
		if err != nil {
			return "", "", fmt.Errorf("%w: marshal payload: %v", ErrInvalidArgument, err)
		}
		raw = b
		hasPayload = true
	case strings.TrimSpace(payloadJSON) != "":
		raw = []byte(strings.TrimSpace(payloadJSON))
		hasPayload = true
	default:
		raw = []byte("{}")
	}

	computedHash, err := domain.CanonicalJSONHash(raw)
	if err != nil {
		return "", "", fmt.Errorf("%w: canonical payload hash: %v", ErrInvalidArgument, err)
	}
	if explicitHash != "" {
		if hasPayload && explicitHash != computedHash {
			return "", "", fmt.Errorf("%w: supplied payload_hash does not match payload",
				ErrOperationPayloadMismatch)
		}
		if !hasPayload {
			return "{}", explicitHash, nil
		}
	}
	return string(raw), computedHash, nil
}

// ============================================================================
// 3. tasks repository (incl. ClaimTaskTx & UpdateTaskWithFence)
// ============================================================================

// CreateTask inserts a new durable task record.
func (s *Store) CreateTask(ctx context.Context, t TaskRecord) error {
	if err := t.Task.Validate(); err != nil {
		return err
	}
	claimsJSON, err := marshalJSONSlice(t.ResourceClaims)
	if err != nil {
		return fmt.Errorf("marshal resource_claims: %w", err)
	}
	depsJSON, err := marshalJSONSlice(t.DependsOn)
	if err != nil {
		return fmt.Errorf("marshal depends_on: %w", err)
	}
	specJSON, err := normalizeJSONObject(t.SpecJSON)
	if err != nil {
		return err
	}
	now := s.now()
	createdAt := formatTimeOrNow(t.CreatedAt, func() time.Time { return now })
	updatedAt := formatTimeOrNow(t.UpdatedAt, func() time.Time { return now })

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO tasks (
				task_id, goal_id, kind, spec_version, state, attempt,
				lease_owner, lease_deadline, fence_token, resource_claims_json,
				depends_on_json, spec_json, runner_job_id, result_ref,
				operation_id, plugin_id, plugin_version, next_wakeup_at,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			t.TaskID, t.GoalID, t.Kind, t.SpecVersion, string(t.State), t.Attempt,
			t.LeaseOwner, formatTimePtr(t.LeaseDeadline), int64(t.FenceToken),
			claimsJSON, depsJSON, specJSON, t.RunnerJobID, t.ResultRef,
			nullableString(t.OperationID), t.PluginID, t.PluginVersion,
			formatTimePtr(t.NextWakeupAt), createdAt, updatedAt,
		)
		return execErr
	})
}

// GetTask reads a task record by task_id from the read-only pool.
func (s *Store) GetTask(ctx context.Context, taskID string) (TaskRecord, error) {
	if err := s.checkOpen(); err != nil {
		return TaskRecord{}, err
	}
	row := s.reader.QueryRowContext(ctx, selectTaskSQL+` WHERE task_id = ?`, taskID)
	rec, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskRecord{}, ErrNotFound
	}
	return rec, err
}

// ListTasks queries tasks filtered by goal, state(s), and/or wakeup deadline.
func (s *Store) ListTasks(ctx context.Context, filter TaskFilter) ([]TaskRecord, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.GoalID != "" {
		conds = append(conds, "goal_id = ?")
		args = append(args, filter.GoalID)
	}
	if filter.State != "" {
		conds = append(conds, "state = ?")
		args = append(args, string(filter.State))
	}
	if len(filter.States) > 0 {
		placeholders := make([]string, len(filter.States))
		for i, st := range filter.States {
			placeholders[i] = "?"
			args = append(args, string(st))
		}
		conds = append(conds, "state IN ("+strings.Join(placeholders, ",")+")")
	}
	if filter.WakeupBefore != nil && !filter.WakeupBefore.IsZero() {
		conds = append(conds, "next_wakeup_at != '' AND next_wakeup_at <= ?")
		args = append(args, formatTime(*filter.WakeupBefore))
	}

	query := selectTaskSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at ASC, task_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	var out []TaskRecord
	for rows.Next() {
		rec, scanErr := scanTask(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DeleteTask deletes a task by task_id.
func (s *Store) DeleteTask(ctx context.Context, taskID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE task_id = ?`, taskID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ClaimTaskTx atomically claims a queued task inside a single SQLite write
// transaction: enforces the low-disk-space guard first, verifies state==queued,
// increments fence_token and attempt, records the idempotent operation row,
// updates the task to running, creates/updates lease(s) and task_attempt, and
// inserts the transactional outbox dispatch entry.
func (s *Store) ClaimTaskTx(ctx context.Context, req ClaimTaskRequest) (ClaimTaskResult, error) {
	if strings.TrimSpace(req.TaskID) == "" || strings.TrimSpace(req.LeaseOwner) == "" {
		return ClaimTaskResult{}, fmt.Errorf("%w: task_id and lease_owner are required",
			ErrInvalidArgument)
	}
	if err := s.checkOpen(); err != nil {
		return ClaimTaskResult{}, err
	}

	// Enforce low-disk-space guard BEFORE modifying any database state.
	if _, err := s.CheckDiskSpace(ctx); err != nil {
		return ClaimTaskResult{}, err
	}

	now := req.Now.UTC()
	if now.IsZero() {
		now = s.now()
	}
	deadline := req.LeaseDeadline.UTC()
	if deadline.IsZero() {
		ttl := req.LeaseTTL
		if ttl <= 0 {
			ttl = 60 * time.Second
		}
		deadline = now.Add(ttl)
	}

	payloadJSON, payloadHash, err := resolveCanonicalPayload(req.Payload, req.PayloadJSON, "")
	if err != nil {
		return ClaimTaskResult{}, err
	}

	opKind := req.OperationKind
	if opKind == "" {
		opKind = "task.dispatch"
	}
	outboxTarget := req.OutboxTarget
	if outboxTarget == "" {
		outboxTarget = "runner"
	}
	outboxAction := req.OutboxAction
	if outboxAction == "" {
		outboxAction = "dispatch"
	}

	var result ClaimTaskResult
	err = s.withWriterTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, selectTaskSQL+` WHERE task_id = ?`, req.TaskID)
		task, scanErr := scanTask(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanErr != nil {
			return scanErr
		}
		if task.State != domain.TaskQueued {
			return fmt.Errorf("%w: task %q is %q", ErrTaskNotClaimable, req.TaskID, task.State)
		}

		oldFence := task.FenceToken
		newFence := oldFence + 1
		newAttempt := task.Attempt + 1

		opID := req.OperationID
		if opID == "" {
			opID = fmt.Sprintf("op-claim-%s-%d", req.TaskID, newAttempt)
		}
		attemptID := req.AttemptID
		if attemptID == "" {
			attemptID = fmt.Sprintf("att-%s-%d", req.TaskID, newAttempt)
		}

		nowStr := formatTime(now)
		deadlineStr := formatTime(deadline)

		// 1. Insert or idempotently verify operation record first (satisfies FKs).
		op, _, opErr := recordOperationTx(ctx, tx, operationInsertParams{
			operationID: opID,
			kind:        opKind,
			payloadHash: payloadHash,
			payloadJSON: payloadJSON,
			state:       domain.OperationPending,
			createdAt:   nowStr,
		})
		if opErr != nil {
			return opErr
		}

		// 2. CAS transition task queued -> running with incremented fence_token & attempt,
		// clearing any stale next_wakeup_at schedule.
		updRes, updErr := tx.ExecContext(ctx, `
			UPDATE tasks
			SET state = ?, attempt = ?, lease_owner = ?, lease_deadline = ?,
			    fence_token = ?, runner_job_id = ?, operation_id = ?,
			    next_wakeup_at = '', updated_at = ?
			WHERE task_id = ? AND state = 'queued' AND fence_token = ?`,
			string(domain.TaskRunning), newAttempt, req.LeaseOwner, deadlineStr,
			int64(newFence), req.RunnerJobID, opID, nowStr,
			req.TaskID, int64(oldFence),
		)
		if updErr != nil {
			return fmt.Errorf("update claimed task: %w", updErr)
		}
		affected, raErr := updRes.RowsAffected()
		if raErr != nil {
			return raErr
		}
		if affected != 1 {
			return fmt.Errorf("%w: task %q could not be claimed", ErrTaskNotClaimable, req.TaskID)
		}

		// 3. Create or update primary lease + any extra resource leases.
		primaryResourceID := req.ResourceID
		if primaryResourceID == "" {
			primaryResourceID = "task:" + req.TaskID
		}
		primaryResourceKind := req.ResourceKind
		if primaryResourceKind == "" {
			primaryResourceKind = "task"
		}
		primaryLeaseID := req.LeaseID
		if primaryLeaseID == "" {
			primaryLeaseID = fmt.Sprintf("lease-%s-%d", req.TaskID, newFence)
		}

		claims := make([]LeaseClaim, 0, 1+len(req.ExtraLeases))
		claims = append(claims, LeaseClaim{
			LeaseID:      primaryLeaseID,
			ResourceID:   primaryResourceID,
			ResourceKind: primaryResourceKind,
		})
		for i, extra := range req.ExtraLeases {
			lid := extra.LeaseID
			if lid == "" {
				lid = fmt.Sprintf("lease-%s-%d-r%d", req.TaskID, newFence, i+1)
			}
			claims = append(claims, LeaseClaim{
				LeaseID:      lid,
				ResourceID:   extra.ResourceID,
				ResourceKind: extra.ResourceKind,
			})
		}

		leases := make([]Lease, 0, len(claims))
		for _, cl := range claims {
			l, leaseErr := upsertClaimLeaseTx(
				ctx, tx, cl, req.TaskID, req.LeaseOwner, newFence, nowStr, deadlineStr, now, deadline,
			)
			if leaseErr != nil {
				return leaseErr
			}
			leases = append(leases, l)
		}

		// 4. Create task_attempt row.
		if _, attErr := tx.ExecContext(ctx, `
			INSERT INTO task_attempts (
				attempt_id, task_id, attempt, operation_id, fence_token,
				runner_job_id, runner_pid, process_start_time, state,
				exit_code, error_message, started_at, finished_at
			) VALUES (?, ?, ?, ?, ?, ?, 0, 0, ?, NULL, '', ?, '')`,
			attemptID, req.TaskID, newAttempt, opID, int64(newFence),
			req.RunnerJobID, string(domain.TaskRunning), nowStr,
		); attErr != nil {
			return fmt.Errorf("insert task_attempt: %w", attErr)
		}

		// 5. Insert transactional outbox row.
		obRes, obErr := tx.ExecContext(ctx, `
			INSERT INTO outbox (
				task_id, operation_id, fence_token, target, action,
				payload_json, status, dispatched_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
			req.TaskID, opID, int64(newFence), outboxTarget, outboxAction,
			payloadJSON, string(OutboxPending), nowStr, nowStr,
		)
		if obErr != nil {
			return fmt.Errorf("insert outbox: %w", obErr)
		}
		outboxID, idErr := obRes.LastInsertId()
		if idErr != nil {
			return idErr
		}

		task.State = domain.TaskRunning
		task.Attempt = newAttempt
		task.LeaseOwner = req.LeaseOwner
		dlCopy := deadline
		task.LeaseDeadline = &dlCopy
		task.FenceToken = newFence
		task.RunnerJobID = req.RunnerJobID
		task.OperationID = opID
		task.NextWakeupAt = nil
		task.UpdatedAt = now

		result = ClaimTaskResult{
			Task:   task,
			Lease:  leases[0],
			Leases: leases,
			Attempt: TaskAttempt{
				AttemptID:   attemptID,
				TaskID:      req.TaskID,
				Attempt:     newAttempt,
				OperationID: opID,
				FenceToken:  newFence,
				RunnerJobID: req.RunnerJobID,
				State:       string(domain.TaskRunning),
				StartedAt:   now,
			},
			Operation: op,
			Outbox: OutboxEntry{
				OutboxID:    outboxID,
				TaskID:      req.TaskID,
				OperationID: opID,
				FenceToken:  newFence,
				Target:      outboxTarget,
				Action:      outboxAction,
				PayloadJSON: payloadJSON,
				Status:      OutboxPending,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
		}
		return nil
	})
	return result, err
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

	// If this exact lease_id already exists for this task, refuse to unfreeze
	// frozen leases (ADE §7.1); otherwise update non-frozen lease in place.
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
			if isUniqueConstraintErr(updErr) {
				return Lease{}, fmt.Errorf("%w: resource %q", ErrLeaseConflict, cl.ResourceID)
			}
			return Lease{}, fmt.Errorf("update lease %q: %w", cl.LeaseID, updErr)
		}
		return Lease{
			LeaseID:      cl.LeaseID,
			ResourceID:   cl.ResourceID,
			ResourceKind: cl.ResourceKind,
			TaskID:       taskID,
			Owner:        owner,
			FenceToken:   fenceToken,
			State:        LeaseActive,
			AcquiredAt:   now,
			DeadlineAt:   deadline,
		}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Lease{}, err
	}

	// If this same task already holds an active or frozen lease on resource_id:
	// frozen leases MUST block re-claim until explicitly released; active leases refresh.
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
			if isUniqueConstraintErr(updErr) {
				return Lease{}, fmt.Errorf("%w: resource %q", ErrLeaseConflict, cl.ResourceID)
			}
			return Lease{}, fmt.Errorf("refresh lease %q: %w", existingLeaseID, updErr)
		}
		return Lease{
			LeaseID:      existingLeaseID,
			ResourceID:   cl.ResourceID,
			ResourceKind: cl.ResourceKind,
			TaskID:       taskID,
			Owner:        owner,
			FenceToken:   fenceToken,
			State:        LeaseActive,
			AcquiredAt:   now,
			DeadlineAt:   deadline,
		}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Lease{}, err
	}

	// Otherwise insert a new active lease; partial unique index blocks another task's active lease.
	if _, insErr := tx.ExecContext(ctx, `
		INSERT INTO leases (
			lease_id, resource_id, resource_kind, task_id, owner,
			fence_token, state, acquired_at, deadline_at, released_at
		) VALUES (?, ?, ?, ?, ?, ?, 'active', ?, ?, '')`,
		cl.LeaseID, cl.ResourceID, cl.ResourceKind, taskID, owner,
		int64(fenceToken), nowStr, deadlineStr,
	); insErr != nil {
		if isUniqueConstraintErr(insErr) {
			return Lease{}, fmt.Errorf("%w: resource %q", ErrLeaseConflict, cl.ResourceID)
		}
		return Lease{}, fmt.Errorf("insert lease %q: %w", cl.LeaseID, insErr)
	}
	return Lease{
		LeaseID:      cl.LeaseID,
		ResourceID:   cl.ResourceID,
		ResourceKind: cl.ResourceKind,
		TaskID:       taskID,
		Owner:        owner,
		FenceToken:   fenceToken,
		State:        LeaseActive,
		AcquiredAt:   now,
		DeadlineAt:   deadline,
	}, nil
}

// UpdateTaskWithFence performs a strict fenced compare-and-swap update
// (`WHERE task_id = ? AND fence_token = ?`). Any fence token mismatch returns
// ErrStaleFence; invalid state transitions return domain.ErrInvalidTaskTransition.
func (s *Store) UpdateTaskWithFence(
	ctx context.Context, req TaskFenceUpdate,
) (TaskRecord, error) {
	if strings.TrimSpace(req.TaskID) == "" {
		return TaskRecord{}, fmt.Errorf("%w: task_id is required", ErrInvalidArgument)
	}
	now := req.Now.UTC()
	if now.IsZero() {
		now = s.now()
	}

	var updated TaskRecord
	err := s.withWriterTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, selectTaskSQL+` WHERE task_id = ?`, req.TaskID)
		cur, scanErr := scanTask(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanErr != nil {
			return scanErr
		}
		// Enforce fence check FIRST so stale writers always get ErrStaleFence.
		if err := cur.CheckFence(req.FenceToken); err != nil {
			return err
		}

		nextState := cur.State
		if req.State != nil && *req.State != cur.State {
			if err := cur.TransitionTo(*req.State); err != nil {
				return err
			}
			nextState = cur.State
		}

		nextFence := cur.FenceToken
		if req.IncrementFence {
			nextFence++
		}
		if req.LeaseOwner != nil {
			cur.LeaseOwner = *req.LeaseOwner
		}
		if req.ClearLeaseDeadline {
			cur.LeaseDeadline = nil
		} else if req.LeaseDeadline != nil {
			dl := req.LeaseDeadline.UTC()
			cur.LeaseDeadline = &dl
		}
		if req.RunnerJobID != nil {
			cur.RunnerJobID = *req.RunnerJobID
		}
		if req.ResultRef != nil {
			cur.ResultRef = *req.ResultRef
		}
		if req.OperationID != nil {
			cur.OperationID = *req.OperationID
		}
		if req.ClearNextWakeupAt {
			cur.NextWakeupAt = nil
		} else if req.NextWakeupAt != nil {
			wu := req.NextWakeupAt.UTC()
			cur.NextWakeupAt = &wu
		}

		cur.FenceToken = nextFence
		cur.State = nextState
		cur.UpdatedAt = now

		res, execErr := tx.ExecContext(ctx, `
			UPDATE tasks
			SET state = ?, lease_owner = ?, lease_deadline = ?, fence_token = ?,
			    runner_job_id = ?, result_ref = ?, operation_id = ?,
			    next_wakeup_at = ?, updated_at = ?
			WHERE task_id = ? AND fence_token = ?`,
			string(cur.State), cur.LeaseOwner, formatTimePtr(cur.LeaseDeadline),
			int64(cur.FenceToken), cur.RunnerJobID, cur.ResultRef,
			nullableString(cur.OperationID), formatTimePtr(cur.NextWakeupAt),
			formatTime(cur.UpdatedAt), req.TaskID, int64(req.FenceToken),
		)
		if execErr != nil {
			return fmt.Errorf("fenced update task %q: %w", req.TaskID, execErr)
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return raErr
		}
		if n == 0 {
			return fmt.Errorf("%w: task_id=%q fence=%d", ErrStaleFence, req.TaskID, req.FenceToken)
		}
		updated = cur
		return nil
	})
	return updated, err
}

// TransitionTask performs a daemon-owned, state-machine-validated transition
// with CAS on expected FromState and FenceToken. Unlike UpdateTaskWithFence
// (which rejects fence_token == 0 for worker write-backs), TransitionTask
// permits fence_token == 0 for pre-claim DAG/lifecycle transitions such as
// blocked -> queued, blocked -> skipped, queued -> waiting_resource, and
// queued -> cancelled.
func (s *Store) TransitionTask(
	ctx context.Context, req TaskTransitionRequest,
) (TaskRecord, error) {
	if strings.TrimSpace(req.TaskID) == "" {
		return TaskRecord{}, fmt.Errorf("%w: task_id is required", ErrInvalidArgument)
	}
	if !req.FromState.Valid() || !req.ToState.Valid() {
		return TaskRecord{}, fmt.Errorf("%w: invalid task transition states %q -> %q",
			ErrInvalidArgument, req.FromState, req.ToState)
	}
	now := req.Now.UTC()
	if now.IsZero() {
		now = s.now()
	}

	var updated TaskRecord
	err := s.withWriterTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, selectTaskSQL+` WHERE task_id = ?`, req.TaskID)
		cur, scanErr := scanTask(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanErr != nil {
			return scanErr
		}
		if cur.FenceToken != req.FenceToken {
			return fmt.Errorf("%w: got %d, current %d", ErrStaleFence, req.FenceToken, cur.FenceToken)
		}
		if cur.State != req.FromState {
			return fmt.Errorf("%w: expected state %s, current %s",
				domain.ErrInvalidTaskTransition, req.FromState, cur.State)
		}
		if req.ToState != cur.State {
			if err := cur.TransitionTo(req.ToState); err != nil {
				return err
			}
		}
		if req.ClearNextWakeupAt {
			cur.NextWakeupAt = nil
		} else if req.NextWakeupAt != nil {
			wu := req.NextWakeupAt.UTC()
			cur.NextWakeupAt = &wu
		}
		if req.ResultRef != nil {
			cur.ResultRef = *req.ResultRef
		}
		cur.UpdatedAt = now

		res, execErr := tx.ExecContext(ctx, `
			UPDATE tasks
			SET state = ?, result_ref = ?, next_wakeup_at = ?, updated_at = ?
			WHERE task_id = ? AND state = ? AND fence_token = ?`,
			string(cur.State), cur.ResultRef, formatTimePtr(cur.NextWakeupAt),
			formatTime(cur.UpdatedAt), req.TaskID, string(req.FromState), int64(req.FenceToken),
		)
		if execErr != nil {
			return fmt.Errorf("transition task %q: %w", req.TaskID, execErr)
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return raErr
		}
		if n == 0 {
			return fmt.Errorf("%w: task %q CAS failed", ErrStaleFence, req.TaskID)
		}
		updated = cur
		return nil
	})
	return updated, err
}

const selectTaskSQL = `
	SELECT task_id, goal_id, kind, spec_version, state, attempt,
	       lease_owner, lease_deadline, fence_token, resource_claims_json,
	       depends_on_json, spec_json, runner_job_id, result_ref,
	       operation_id, plugin_id, plugin_version, next_wakeup_at,
	       created_at, updated_at
	FROM tasks`

func scanTask(sc rowScanner) (TaskRecord, error) {
	var rec TaskRecord
	var state, leaseDeadlineRaw, claimsRaw, depsRaw, wakeupRaw, createdRaw, updatedRaw string
	var fence int64
	var opID sql.NullString

	err := sc.Scan(
		&rec.TaskID, &rec.GoalID, &rec.Kind, &rec.SpecVersion, &state, &rec.Attempt,
		&rec.LeaseOwner, &leaseDeadlineRaw, &fence, &claimsRaw,
		&depsRaw, &rec.SpecJSON, &rec.RunnerJobID, &rec.ResultRef,
		&opID, &rec.PluginID, &rec.PluginVersion, &wakeupRaw,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return TaskRecord{}, err
	}
	rec.State = domain.TaskState(state)
	rec.FenceToken = uint64(fence)
	if opID.Valid {
		rec.OperationID = opID.String
	}
	if rec.LeaseDeadline, err = parseTimePtr(leaseDeadlineRaw); err != nil {
		return TaskRecord{}, err
	}
	if rec.NextWakeupAt, err = parseTimePtr(wakeupRaw); err != nil {
		return TaskRecord{}, err
	}
	if rec.ResourceClaims, err = unmarshalJSONSlice[domain.ResourceClaim](claimsRaw); err != nil {
		return TaskRecord{}, fmt.Errorf("unmarshal resource_claims: %w", err)
	}
	if rec.DependsOn, err = unmarshalJSONSlice[string](depsRaw); err != nil {
		return TaskRecord{}, fmt.Errorf("unmarshal depends_on: %w", err)
	}
	if rec.CreatedAt, err = parseTime(createdRaw); err != nil {
		return TaskRecord{}, err
	}
	if rec.UpdatedAt, err = parseTime(updatedRaw); err != nil {
		return TaskRecord{}, err
	}
	return rec, nil
}

// ============================================================================
// 4. task_attempts repository
// ============================================================================

// CreateTaskAttempt inserts a new attempt record for a task.
func (s *Store) CreateTaskAttempt(ctx context.Context, a TaskAttempt) error {
	if strings.TrimSpace(a.AttemptID) == "" || strings.TrimSpace(a.TaskID) == "" || a.Attempt < 1 {
		return fmt.Errorf("%w: attempt_id, task_id, and attempt>=1 are required", ErrInvalidArgument)
	}
	if strings.TrimSpace(a.State) == "" {
		return fmt.Errorf("%w: attempt state is required", ErrInvalidArgument)
	}
	startedAt := formatTimeOrNow(a.StartedAt, s.now)
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO task_attempts (
				attempt_id, task_id, attempt, operation_id, fence_token,
				runner_job_id, runner_pid, process_start_time, state,
				exit_code, error_message, started_at, finished_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.AttemptID, a.TaskID, a.Attempt, nullableString(a.OperationID), int64(a.FenceToken),
			a.RunnerJobID, a.RunnerPID, a.ProcessStartTime, a.State,
			nullableInt(a.ExitCode), a.ErrorMessage, startedAt, formatTimePtr(a.FinishedAt),
		)
		return err
	})
}

// GetTaskAttempt reads a single task attempt by attempt_id.
func (s *Store) GetTaskAttempt(ctx context.Context, attemptID string) (TaskAttempt, error) {
	if err := s.checkOpen(); err != nil {
		return TaskAttempt{}, err
	}
	row := s.reader.QueryRowContext(ctx, `
		SELECT attempt_id, task_id, attempt, operation_id, fence_token,
		       runner_job_id, runner_pid, process_start_time, state,
		       exit_code, error_message, started_at, finished_at
		FROM task_attempts
		WHERE attempt_id = ?`, attemptID,
	)
	att, err := scanTaskAttempt(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskAttempt{}, ErrNotFound
	}
	return att, err
}

// ListTaskAttempts returns all attempts for taskID ordered by attempt number.
func (s *Store) ListTaskAttempts(ctx context.Context, taskID string) ([]TaskAttempt, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT attempt_id, task_id, attempt, operation_id, fence_token,
		       runner_job_id, runner_pid, process_start_time, state,
		       exit_code, error_message, started_at, finished_at
		FROM task_attempts
		WHERE task_id = ?
		ORDER BY attempt ASC`, taskID,
	)
	if err != nil {
		return nil, fmt.Errorf("list task attempts: %w", err)
	}
	defer rows.Close()

	var out []TaskAttempt
	for rows.Next() {
		att, scanErr := scanTaskAttempt(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, att)
	}
	return out, rows.Err()
}

// UpdateTaskAttempt updates provenance and completion fields of a task attempt.
func (s *Store) UpdateTaskAttempt(ctx context.Context, a TaskAttempt) error {
	if strings.TrimSpace(a.AttemptID) == "" {
		return fmt.Errorf("%w: attempt_id is required", ErrInvalidArgument)
	}
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE task_attempts
			SET runner_job_id = ?, runner_pid = ?, process_start_time = ?,
			    state = ?, exit_code = ?, error_message = ?, finished_at = ?
			WHERE attempt_id = ?`,
			a.RunnerJobID, a.RunnerPID, a.ProcessStartTime,
			a.State, nullableInt(a.ExitCode), a.ErrorMessage,
			formatTimePtr(a.FinishedAt), a.AttemptID,
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func scanTaskAttempt(sc rowScanner) (TaskAttempt, error) {
	var a TaskAttempt
	var opID sql.NullString
	var fence int64
	var exitCode sql.NullInt64
	var startedRaw, finishedRaw string
	err := sc.Scan(
		&a.AttemptID, &a.TaskID, &a.Attempt, &opID, &fence,
		&a.RunnerJobID, &a.RunnerPID, &a.ProcessStartTime, &a.State,
		&exitCode, &a.ErrorMessage, &startedRaw, &finishedRaw,
	)
	if err != nil {
		return TaskAttempt{}, err
	}
	if opID.Valid {
		a.OperationID = opID.String
	}
	a.FenceToken = uint64(fence)
	a.ExitCode = intPtrFromNull(exitCode)
	if a.StartedAt, err = parseTime(startedRaw); err != nil {
		return TaskAttempt{}, err
	}
	if a.FinishedAt, err = parseTimePtr(finishedRaw); err != nil {
		return TaskAttempt{}, err
	}
	return a, nil
}

// ============================================================================
// 5. leases repository
// ============================================================================

// CreateLease inserts an exclusive resource/task lease. Overlapping active or
// frozen leases for the same resource_id return ErrLeaseConflict.
func (s *Store) CreateLease(ctx context.Context, l Lease) error {
	if strings.TrimSpace(l.LeaseID) == "" || strings.TrimSpace(l.ResourceID) == "" ||
		strings.TrimSpace(l.ResourceKind) == "" || strings.TrimSpace(l.TaskID) == "" ||
		strings.TrimSpace(l.Owner) == "" {
		return fmt.Errorf("%w: lease_id, resource_id, resource_kind, task_id, owner required",
			ErrInvalidArgument)
	}
	if l.FenceToken < 1 {
		return fmt.Errorf("%w: lease fence_token must be >= 1", ErrInvalidArgument)
	}
	state := l.State
	if state == "" {
		state = LeaseActive
	}
	if !state.Valid() {
		return fmt.Errorf("%w: invalid lease state %q", ErrInvalidArgument, state)
	}
	if l.DeadlineAt.IsZero() {
		return fmt.Errorf("%w: lease deadline_at is required", ErrInvalidArgument)
	}
	acquiredAt := formatTimeOrNow(l.AcquiredAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO leases (
				lease_id, resource_id, resource_kind, task_id, owner,
				fence_token, state, acquired_at, deadline_at, released_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			l.LeaseID, l.ResourceID, l.ResourceKind, l.TaskID, l.Owner,
			int64(l.FenceToken), string(state), acquiredAt,
			formatTime(l.DeadlineAt), formatTimePtr(l.ReleasedAt),
		)
		if isUniqueConstraintErr(err) {
			return fmt.Errorf("%w: resource %q", ErrLeaseConflict, l.ResourceID)
		}
		return err
	})
}

// GetLease reads a lease by lease_id.
func (s *Store) GetLease(ctx context.Context, leaseID string) (Lease, error) {
	if err := s.checkOpen(); err != nil {
		return Lease{}, err
	}
	row := s.reader.QueryRowContext(ctx, `
		SELECT lease_id, resource_id, resource_kind, task_id, owner,
		       fence_token, state, acquired_at, deadline_at, released_at
		FROM leases
		WHERE lease_id = ?`, leaseID,
	)
	l, err := scanLease(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Lease{}, ErrNotFound
	}
	return l, err
}

// ListLeases queries leases filtered by task, resource, state, or expiry.
func (s *Store) ListLeases(ctx context.Context, filter LeaseFilter) ([]Lease, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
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
	query := `
		SELECT lease_id, resource_id, resource_kind, task_id, owner,
		       fence_token, state, acquired_at, deadline_at, released_at
		FROM leases`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY acquired_at ASC, lease_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list leases: %w", err)
	}
	defer rows.Close()

	var out []Lease
	for rows.Next() {
		l, scanErr := scanLease(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, l)
	}
	return out, rows.Err()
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
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrStaleFence
		}
		return nil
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
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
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

// ============================================================================
// 6. outbox repository
// ============================================================================

// InsertOutbox appends a transactional outbox entry.
func (s *Store) InsertOutbox(ctx context.Context, o OutboxEntry) (OutboxEntry, error) {
	if strings.TrimSpace(o.OperationID) == "" || strings.TrimSpace(o.Target) == "" ||
		strings.TrimSpace(o.Action) == "" {
		return OutboxEntry{}, fmt.Errorf("%w: operation_id, target, action are required",
			ErrInvalidArgument)
	}
	status := o.Status
	if status == "" {
		status = OutboxPending
	}
	if !status.Valid() {
		return OutboxEntry{}, fmt.Errorf("%w: invalid outbox status %q", ErrInvalidArgument, status)
	}
	payloadJSON, err := normalizeJSONObject(o.PayloadJSON)
	if err != nil {
		return OutboxEntry{}, err
	}
	now := s.now()
	createdAt := formatTimeOrNow(o.CreatedAt, func() time.Time { return now })
	updatedAt := formatTimeOrNow(o.UpdatedAt, func() time.Time { return now })

	var inserted OutboxEntry
	err = s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			INSERT INTO outbox (
				task_id, operation_id, fence_token, target, action,
				payload_json, status, dispatched_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			nullableString(o.TaskID), o.OperationID, int64(o.FenceToken), o.Target, o.Action,
			payloadJSON, string(status), formatTimePtr(o.DispatchedAt), createdAt, updatedAt,
		)
		if execErr != nil {
			return execErr
		}
		id, idErr := res.LastInsertId()
		if idErr != nil {
			return idErr
		}
		inserted = o
		inserted.OutboxID = id
		inserted.PayloadJSON = payloadJSON
		inserted.Status = status
		if inserted.CreatedAt, err = parseTime(createdAt); err != nil {
			return err
		}
		if inserted.UpdatedAt, err = parseTime(updatedAt); err != nil {
			return err
		}
		return nil
	})
	return inserted, err
}

// GetOutbox reads a single outbox entry by outbox_id.
func (s *Store) GetOutbox(ctx context.Context, outboxID int64) (OutboxEntry, error) {
	if err := s.checkOpen(); err != nil {
		return OutboxEntry{}, err
	}
	row := s.reader.QueryRowContext(ctx, `
		SELECT outbox_id, task_id, operation_id, fence_token, target, action,
		       payload_json, status, dispatched_at, created_at, updated_at
		FROM outbox
		WHERE outbox_id = ?`, outboxID,
	)
	o, err := scanOutbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return OutboxEntry{}, ErrNotFound
	}
	return o, err
}

// ListOutbox queries outbox rows ordered by ascending outbox_id.
func (s *Store) ListOutbox(ctx context.Context, filter OutboxFilter) ([]OutboxEntry, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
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
	query := `
		SELECT outbox_id, task_id, operation_id, fence_token, target, action,
		       payload_json, status, dispatched_at, created_at, updated_at
		FROM outbox`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY outbox_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list outbox: %w", err)
	}
	defer rows.Close()

	var out []OutboxEntry
	for rows.Next() {
		o, scanErr := scanOutbox(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// UpdateOutboxStatus transitions an outbox entry's status.
func (s *Store) UpdateOutboxStatus(
	ctx context.Context, outboxID int64, status OutboxStatus, dispatchedAt *time.Time,
) error {
	if !status.Valid() {
		return fmt.Errorf("%w: invalid outbox status %q", ErrInvalidArgument, status)
	}
	updatedAt := formatTime(s.now())
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE outbox
			SET status = ?,
			    dispatched_at = CASE WHEN ? != '' THEN ? ELSE dispatched_at END,
			    updated_at = ?
			WHERE outbox_id = ?`,
			string(status), formatTimePtr(dispatchedAt), formatTimePtr(dispatchedAt),
			updatedAt, outboxID,
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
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
	if taskID.Valid {
		o.TaskID = taskID.String
	}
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

// ============================================================================
// 7. events repository
// ============================================================================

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

		// Duplicate on (source, source_seq, schema_version): return existing row.
		row := tx.QueryRowContext(ctx, `
			SELECT event_id, source, source_seq, schema_version, event_type,
			       goal_id, task_id, payload_json, redacted, created_at
			FROM events
			WHERE source = ? AND source_seq = ? AND schema_version = ?`,
			ev.Source, ev.SourceSeq, schemaVer,
		)
		existing, scanErr := scanEvent(row)
		if scanErr != nil {
			return scanErr
		}
		out = existing
		inserted = false
		return nil
	})
	return out, inserted, err
}

// ReadEventsSince returns events with event_id > afterEventID ordered ascending.
func (s *Store) ReadEventsSince(
	ctx context.Context, afterEventID int64, filter EventFilter,
) ([]Event, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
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

	query := `
		SELECT event_id, source, source_seq, schema_version, event_type,
		       goal_id, task_id, payload_json, redacted, created_at
		FROM events
		WHERE ` + strings.Join(conds, " AND ") + `
		ORDER BY event_id ASC`
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read events since %d: %w", afterEventID, err)
	}
	defer rows.Close()

	var out []Event
	for rows.Next() {
		ev, scanErr := scanEvent(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, ev)
	}
	return out, rows.Err()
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
	if goalID.Valid {
		ev.GoalID = goalID.String
	}
	if taskID.Valid {
		ev.TaskID = taskID.String
	}
	ev.Redacted = redacted != 0
	if ev.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Event{}, err
	}
	return ev, nil
}
