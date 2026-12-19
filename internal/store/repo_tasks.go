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

func (s *Store) CreateGoal(ctx context.Context, g domain.Goal) error {
	if err := g.Validate(); err != nil {
		return err
	}
	criteriaJSON, err := marshalJSONSlice(g.AcceptanceCriteria)
	if err != nil {
		return fmt.Errorf("marshal acceptance_criteria: %w", err)
	}
	now := s.now()
	createdAt := formatTimeOrDefault(g.CreatedAt, now)
	updatedAt := formatTimeOrDefault(g.UpdatedAt, now)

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

const selectGoalSQL = `
	SELECT goal_id, workspace_id, title, description, state,
	       acceptance_criteria_json, cost_usd_budget, token_budget,
	       turn_budget, wall_clock_budget_ms, created_at, updated_at
	FROM goals`

// GetGoal reads a goal by goal_id from the read-only pool.
func (s *Store) GetGoal(ctx context.Context, goalID string) (domain.Goal, error) {
	return queryOne(ctx, s, selectGoalSQL+` WHERE goal_id = ?`, scanGoal, goalID)
}

func (s *Store) ListGoals(ctx context.Context, filter GoalFilter) ([]domain.Goal, error) {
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
	query, args := buildFilteredQuery(selectGoalSQL, conds, "created_at ASC, goal_id ASC", filter.Limit, args)
	return queryAll(ctx, s, "list goals", query, scanGoal, args...)
}

func (s *Store) UpdateGoalState(ctx context.Context, goalID string, state domain.GoalState) error {
	if !state.Valid() {
		return fmt.Errorf("%w: invalid goal state %q", ErrInvalidArgument, state)
	}
	return s.execRequireRow(
		ctx, `UPDATE goals SET state = ?, updated_at = ? WHERE goal_id = ?`,
		string(state), formatTime(s.now()), goalID,
	)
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

	createdAt := formatTimeOrDefault(req.CreatedAt, s.now())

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

const selectOperationSQL = `
	SELECT id, operation_id, kind, payload_hash, payload_json, state,
	       external_entity_id, result_json, error_message, created_at, updated_at
	FROM operations`

func (s *Store) GetOperation(ctx context.Context, operationID string) (Operation, error) {
	return queryOne(ctx, s, selectOperationSQL+` WHERE operation_id = ?`, scanOperation, operationID)
}

func (s *Store) UpdateOperationState(
	ctx context.Context,
	operationID string,
	state domain.OperationState,
	externalEntityID, resultJSON, errMsg string,
) error {
	if !state.Valid() {
		return fmt.Errorf("%w: invalid operation state %q", ErrInvalidArgument, state)
	}
	return s.execRequireRow(ctx, `
		UPDATE operations
		SET state = ?, external_entity_id = ?, result_json = ?,
		    error_message = ?, updated_at = ?
		WHERE operation_id = ?`,
		string(state), externalEntityID, resultJSON, errMsg, formatTime(s.now()), operationID,
	)
}

func queryOperationTx(ctx context.Context, tx *sql.Tx, operationID string) (Operation, error) {
	return queryOneTx(ctx, tx, selectOperationSQL+` WHERE operation_id = ?`, scanOperation, operationID)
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
	createdAt := formatTimeOrDefault(t.CreatedAt, now)
	updatedAt := formatTimeOrDefault(t.UpdatedAt, now)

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
	return queryOne(ctx, s, selectTaskSQL+` WHERE task_id = ?`, scanTask, taskID)
}

func (s *Store) ListTasks(ctx context.Context, filter TaskFilter) ([]TaskRecord, error) {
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
	query, args := buildFilteredQuery(selectTaskSQL, conds, "created_at ASC, task_id ASC", filter.Limit, args)
	return queryAll(ctx, s, "list tasks", query, scanTask, args...)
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
		task, scanErr := queryOneTx(ctx, tx, selectTaskSQL+` WHERE task_id = ?`, scanTask, req.TaskID)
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
		if err := requireRowsAffected(
			updRes, fmt.Errorf("%w: task %q could not be claimed", ErrTaskNotClaimable, req.TaskID),
		); err != nil {
			return err
		}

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
		cur, scanErr := queryOneTx(ctx, tx, selectTaskSQL+` WHERE task_id = ?`, scanTask, req.TaskID)
		if scanErr != nil {
			return scanErr
		}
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
		if err := requireRowsAffected(
			res, fmt.Errorf("%w: task_id=%q fence=%d", ErrStaleFence, req.TaskID, req.FenceToken),
		); err != nil {
			return err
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
		cur, scanErr := queryOneTx(ctx, tx, selectTaskSQL+` WHERE task_id = ?`, scanTask, req.TaskID)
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
		if err := requireRowsAffected(
			res, fmt.Errorf("%w: task %q CAS failed", ErrStaleFence, req.TaskID),
		); err != nil {
			return err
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
	rec.OperationID = opID.String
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

const selectTaskAttemptSQL = `
	SELECT attempt_id, task_id, attempt, operation_id, fence_token,
	       runner_job_id, runner_pid, process_start_time, state,
	       exit_code, error_message, started_at, finished_at
	FROM task_attempts`

func (s *Store) GetTaskAttempt(ctx context.Context, attemptID string) (TaskAttempt, error) {
	return queryOne(ctx, s, selectTaskAttemptSQL+` WHERE attempt_id = ?`, scanTaskAttempt, attemptID)
}

// ListTaskAttempts returns all attempts for taskID ordered by attempt number.
func (s *Store) ListTaskAttempts(ctx context.Context, taskID string) ([]TaskAttempt, error) {
	query := selectTaskAttemptSQL + ` WHERE task_id = ? ORDER BY attempt ASC`
	return queryAll(ctx, s, "list task attempts", query, scanTaskAttempt, taskID)
}

func (s *Store) UpdateTaskAttempt(ctx context.Context, a TaskAttempt) error {
	if strings.TrimSpace(a.AttemptID) == "" {
		return fmt.Errorf("%w: attempt_id is required", ErrInvalidArgument)
	}
	return s.execRequireRow(ctx, `
		UPDATE task_attempts
		SET runner_job_id = ?, runner_pid = ?, process_start_time = ?,
		    state = ?, exit_code = ?, error_message = ?, finished_at = ?
		WHERE attempt_id = ?`,
		a.RunnerJobID, a.RunnerPID, a.ProcessStartTime,
		a.State, nullableInt(a.ExitCode), a.ErrorMessage,
		formatTimePtr(a.FinishedAt), a.AttemptID,
	)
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
	a.OperationID = opID.String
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
