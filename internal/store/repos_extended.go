package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// ============================================================================
// 8. sessions repository
// ============================================================================

// CreateSession inserts a durable Agent/PTY session record.
func (s *Store) CreateSession(ctx context.Context, sess SessionRecord) error {
	if strings.TrimSpace(sess.SessionID) == "" || strings.TrimSpace(sess.WorkspaceID) == "" ||
		strings.TrimSpace(sess.Provider) == "" || strings.TrimSpace(sess.Cwd) == "" {
		return fmt.Errorf("%w: session_id, workspace_id, provider, cwd are required",
			ErrInvalidArgument)
	}
	if !sess.ProtocolTier.Valid() {
		return fmt.Errorf("%w: invalid protocol_tier %q", ErrInvalidArgument, sess.ProtocolTier)
	}
	state := sess.State
	if state == "" {
		state = SessionActive
	}
	if !state.Valid() {
		return fmt.Errorf("%w: invalid session state %q", ErrInvalidArgument, state)
	}
	hostKind := sess.HostKind
	if hostKind == "" {
		hostKind = "local"
	}
	capsJSON, err := normalizeJSONObject(sess.CapabilitiesJSON)
	if err != nil {
		return err
	}
	now := s.now()
	createdAt := formatTimeOrNow(sess.CreatedAt, func() time.Time { return now })
	updatedAt := formatTimeOrNow(sess.UpdatedAt, func() time.Time { return now })

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO sessions (
				session_id, workspace_id, goal_id, task_id, provider,
				protocol_tier, host_kind, host_id, cwd, provider_session_id,
				transcript_path, resume_command, capabilities_json, state,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sess.SessionID, sess.WorkspaceID, nullableString(sess.GoalID), nullableString(sess.TaskID),
			sess.Provider, string(sess.ProtocolTier), hostKind, sess.HostID, sess.Cwd,
			sess.ProviderSessionID, sess.TranscriptPath, sess.ResumeCommand,
			capsJSON, string(state), createdAt, updatedAt,
		)
		return execErr
	})
}

// GetSession reads a session by session_id.
func (s *Store) GetSession(ctx context.Context, sessionID string) (SessionRecord, error) {
	if err := s.checkOpen(); err != nil {
		return SessionRecord{}, err
	}
	row := s.reader.QueryRowContext(ctx, selectSessionSQL+` WHERE session_id = ?`, sessionID)
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRecord{}, ErrNotFound
	}
	return sess, err
}

// ListSessions queries sessions filtered by workspace, goal, task, provider, or state.
func (s *Store) ListSessions(ctx context.Context, filter SessionFilter) ([]SessionRecord, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.WorkspaceID != "" {
		conds = append(conds, "workspace_id = ?")
		args = append(args, filter.WorkspaceID)
	}
	if filter.GoalID != "" {
		conds = append(conds, "goal_id = ?")
		args = append(args, filter.GoalID)
	}
	if filter.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.Provider != "" {
		conds = append(conds, "provider = ?")
		args = append(args, filter.Provider)
	}
	if filter.State != "" {
		conds = append(conds, "state = ?")
		args = append(args, string(filter.State))
	}

	query := selectSessionSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at ASC, session_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	var out []SessionRecord
	for rows.Next() {
		sess, scanErr := scanSession(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// UpdateSession updates mutable metadata and state of an existing session.
func (s *Store) UpdateSession(ctx context.Context, sess SessionRecord) error {
	if strings.TrimSpace(sess.SessionID) == "" {
		return fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	if !sess.ProtocolTier.Valid() {
		return fmt.Errorf("%w: invalid protocol_tier %q", ErrInvalidArgument, sess.ProtocolTier)
	}
	if !sess.State.Valid() {
		return fmt.Errorf("%w: invalid session state %q", ErrInvalidArgument, sess.State)
	}
	capsJSON, err := normalizeJSONObject(sess.CapabilitiesJSON)
	if err != nil {
		return err
	}
	hostKind := sess.HostKind
	if hostKind == "" {
		hostKind = "local"
	}
	updatedAt := formatTimeOrNow(sess.UpdatedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			UPDATE sessions
			SET workspace_id = ?, goal_id = ?, task_id = ?, provider = ?,
			    protocol_tier = ?, host_kind = ?, host_id = ?, cwd = ?,
			    provider_session_id = ?, transcript_path = ?, resume_command = ?,
			    capabilities_json = ?, state = ?, updated_at = ?
			WHERE session_id = ?`,
			sess.WorkspaceID, nullableString(sess.GoalID), nullableString(sess.TaskID),
			sess.Provider, string(sess.ProtocolTier), hostKind, sess.HostID, sess.Cwd,
			sess.ProviderSessionID, sess.TranscriptPath, sess.ResumeCommand,
			capsJSON, string(sess.State), updatedAt, sess.SessionID,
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

// DeleteSession deletes a session by session_id.
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE session_id = ?`, sessionID)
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

const selectSessionSQL = `
	SELECT session_id, workspace_id, goal_id, task_id, provider,
	       protocol_tier, host_kind, host_id, cwd, provider_session_id,
	       transcript_path, resume_command, capabilities_json, state,
	       created_at, updated_at
	FROM sessions`

func scanSession(sc rowScanner) (SessionRecord, error) {
	var sess SessionRecord
	var goalID, taskID sql.NullString
	var tier, state, createdRaw, updatedRaw string
	err := sc.Scan(
		&sess.SessionID, &sess.WorkspaceID, &goalID, &taskID, &sess.Provider,
		&tier, &sess.HostKind, &sess.HostID, &sess.Cwd, &sess.ProviderSessionID,
		&sess.TranscriptPath, &sess.ResumeCommand, &sess.CapabilitiesJSON,
		&state, &createdRaw, &updatedRaw,
	)
	if err != nil {
		return SessionRecord{}, err
	}
	if goalID.Valid {
		sess.GoalID = goalID.String
	}
	if taskID.Valid {
		sess.TaskID = taskID.String
	}
	sess.ProtocolTier = rpcv1.AgentProtocolTier(tier)
	sess.State = SessionState(state)
	if sess.CreatedAt, err = parseTime(createdRaw); err != nil {
		return SessionRecord{}, err
	}
	if sess.UpdatedAt, err = parseTime(updatedRaw); err != nil {
		return SessionRecord{}, err
	}
	return sess, nil
}

// ============================================================================
// 9. approvals repository
// ============================================================================

// CreateApproval inserts a new L0-L3 risk governance approval record.
func (s *Store) CreateApproval(ctx context.Context, a Approval) error {
	if strings.TrimSpace(a.ApprovalID) == "" || strings.TrimSpace(a.GoalID) == "" ||
		strings.TrimSpace(a.TaskID) == "" || strings.TrimSpace(a.ActionSummary) == "" ||
		strings.TrimSpace(a.ScopeHash) == "" {
		return fmt.Errorf(
			"%w: approval_id, goal_id, task_id, action_summary, scope_hash are required",
			ErrInvalidArgument,
		)
	}
	if !a.RiskLevel.Valid() {
		return fmt.Errorf("%w: invalid risk_level %q", ErrInvalidArgument, a.RiskLevel)
	}
	status := a.Status
	if status == "" {
		status = ApprovalPending
	}
	if !status.Valid() {
		return fmt.Errorf("%w: invalid approval status %q", ErrInvalidArgument, status)
	}
	createdAt := formatTimeOrNow(a.CreatedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO approvals (
				approval_id, goal_id, task_id, operation_id, risk_level,
				action_summary, scope_hash, status, decision_by,
				decision_reason, expires_at, created_at, decided_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ApprovalID, a.GoalID, a.TaskID, nullableString(a.OperationID),
			string(a.RiskLevel), a.ActionSummary, a.ScopeHash, string(status),
			a.DecisionBy, a.DecisionReason, formatTimePtr(a.ExpiresAt),
			createdAt, formatTimePtr(a.DecidedAt),
		)
		return err
	})
}

// GetApproval reads an approval by approval_id.
func (s *Store) GetApproval(ctx context.Context, approvalID string) (Approval, error) {
	if err := s.checkOpen(); err != nil {
		return Approval{}, err
	}
	row := s.reader.QueryRowContext(ctx, selectApprovalSQL+` WHERE approval_id = ?`, approvalID)
	a, err := scanApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrNotFound
	}
	return a, err
}

// ListApprovals queries approvals filtered by goal, task, status, or risk level.
func (s *Store) ListApprovals(ctx context.Context, filter ApprovalFilter) ([]Approval, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.GoalID != "" {
		conds = append(conds, "goal_id = ?")
		args = append(args, filter.GoalID)
	}
	if filter.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.RiskLevel != "" {
		conds = append(conds, "risk_level = ?")
		args = append(args, string(filter.RiskLevel))
	}
	query := selectApprovalSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at ASC, approval_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	defer rows.Close()

	var out []Approval
	for rows.Next() {
		a, scanErr := scanApproval(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ResolveApproval transitions a pending approval to a final decision status.
func (s *Store) ResolveApproval(
	ctx context.Context,
	approvalID string,
	status ApprovalStatus,
	decisionBy, reason string,
	decidedAt time.Time,
) error {
	if !status.Valid() || status == ApprovalPending {
		return fmt.Errorf("%w: resolution status must be non-pending, got %q",
			ErrInvalidArgument, status)
	}
	decidedStr := formatTimeOrNow(decidedAt, s.now)
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		var curStatus string
		err := tx.QueryRowContext(
			ctx, `SELECT status FROM approvals WHERE approval_id = ?`, approvalID,
		).Scan(&curStatus)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if ApprovalStatus(curStatus) != ApprovalPending {
			return fmt.Errorf("%w: approval %q is %q", ErrApprovalNotPending, approvalID, curStatus)
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE approvals
			SET status = ?, decision_by = ?, decision_reason = ?, decided_at = ?
			WHERE approval_id = ? AND status = 'pending'`,
			string(status), decisionBy, reason, decidedStr, approvalID,
		)
		return err
	})
}

// DeleteApproval deletes an approval by approval_id.
func (s *Store) DeleteApproval(ctx context.Context, approvalID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM approvals WHERE approval_id = ?`, approvalID)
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

const selectApprovalSQL = `
	SELECT approval_id, goal_id, task_id, operation_id, risk_level,
	       action_summary, scope_hash, status, decision_by,
	       decision_reason, expires_at, created_at, decided_at
	FROM approvals`

func scanApproval(sc rowScanner) (Approval, error) {
	var a Approval
	var opID sql.NullString
	var risk, status, expRaw, createdRaw, decRaw string
	err := sc.Scan(
		&a.ApprovalID, &a.GoalID, &a.TaskID, &opID, &risk,
		&a.ActionSummary, &a.ScopeHash, &status, &a.DecisionBy,
		&a.DecisionReason, &expRaw, &createdRaw, &decRaw,
	)
	if err != nil {
		return Approval{}, err
	}
	if opID.Valid {
		a.OperationID = opID.String
	}
	a.RiskLevel = RiskLevel(risk)
	a.Status = ApprovalStatus(status)
	if a.ExpiresAt, err = parseTimePtr(expRaw); err != nil {
		return Approval{}, err
	}
	if a.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Approval{}, err
	}
	if a.DecidedAt, err = parseTimePtr(decRaw); err != nil {
		return Approval{}, err
	}
	return a, nil
}

// ============================================================================
// 10. artifacts repository
// ============================================================================

// CreateArtifact inserts an artifact metadata record.
func (s *Store) CreateArtifact(ctx context.Context, a Artifact) error {
	if strings.TrimSpace(a.ArtifactID) == "" || strings.TrimSpace(a.Kind) == "" ||
		strings.TrimSpace(a.RelPath) == "" || strings.TrimSpace(a.SHA256) == "" {
		return fmt.Errorf("%w: artifact_id, kind, rel_path, sha256 are required",
			ErrInvalidArgument)
	}
	if a.SizeBytes < 0 {
		return fmt.Errorf("%w: size_bytes must be >= 0", ErrInvalidArgument)
	}
	mimeType := a.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	retention := a.RetentionPolicy
	if retention == "" {
		retention = "keep"
	}
	createdAt := formatTimeOrNow(a.CreatedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO artifacts (
				artifact_id, goal_id, task_id, run_id, kind, rel_path,
				mime_type, size_bytes, sha256, retention_policy, evicted, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ArtifactID, nullableString(a.GoalID), nullableString(a.TaskID),
			nullableString(a.RunID), a.Kind, a.RelPath, mimeType, a.SizeBytes,
			a.SHA256, retention, boolToInt(a.Evicted), createdAt,
		)
		return err
	})
}

// GetArtifact reads an artifact record by artifact_id.
func (s *Store) GetArtifact(ctx context.Context, artifactID string) (Artifact, error) {
	if err := s.checkOpen(); err != nil {
		return Artifact{}, err
	}
	row := s.reader.QueryRowContext(ctx, selectArtifactSQL+` WHERE artifact_id = ?`, artifactID)
	a, err := scanArtifact(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, ErrNotFound
	}
	return a, err
}

// ListArtifacts queries artifacts filtered by goal, task, run, kind, and eviction state.
func (s *Store) ListArtifacts(ctx context.Context, filter ArtifactFilter) ([]Artifact, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.GoalID != "" {
		conds = append(conds, "goal_id = ?")
		args = append(args, filter.GoalID)
	}
	if filter.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.RunID != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, filter.RunID)
	}
	if filter.Kind != "" {
		conds = append(conds, "kind = ?")
		args = append(args, filter.Kind)
	}
	if !filter.IncludeEvicted {
		conds = append(conds, "evicted = 0")
	}

	query := selectArtifactSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at ASC, artifact_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer rows.Close()

	var out []Artifact
	for rows.Next() {
		a, scanErr := scanArtifact(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MarkArtifactEvicted marks an artifact record as evicted while keeping its metadata.
func (s *Store) MarkArtifactEvicted(ctx context.Context, artifactID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(
			ctx, `UPDATE artifacts SET evicted = 1 WHERE artifact_id = ?`, artifactID,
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

// DeleteArtifact deletes an artifact row (fails if referenced by research_runs conclusion FK).
func (s *Store) DeleteArtifact(ctx context.Context, artifactID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM artifacts WHERE artifact_id = ?`, artifactID)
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

const selectArtifactSQL = `
	SELECT artifact_id, goal_id, task_id, run_id, kind, rel_path,
	       mime_type, size_bytes, sha256, retention_policy, evicted, created_at
	FROM artifacts`

func scanArtifact(sc rowScanner) (Artifact, error) {
	var a Artifact
	var goalID, taskID, runID sql.NullString
	var evicted int
	var createdRaw string
	err := sc.Scan(
		&a.ArtifactID, &goalID, &taskID, &runID, &a.Kind, &a.RelPath,
		&a.MimeType, &a.SizeBytes, &a.SHA256, &a.RetentionPolicy, &evicted, &createdRaw,
	)
	if err != nil {
		return Artifact{}, err
	}
	if goalID.Valid {
		a.GoalID = goalID.String
	}
	if taskID.Valid {
		a.TaskID = taskID.String
	}
	if runID.Valid {
		a.RunID = runID.String
	}
	a.Evicted = evicted != 0
	if a.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Artifact{}, err
	}
	return a, nil
}

// ============================================================================
// 11. research_specs repository
// ============================================================================

// CreateResearchSpec inserts a reproducible Vibe Research ExperimentSpec.
// Bare dirty_patch snapshots are explicitly rejected per ADE §8.1.
func (s *Store) CreateResearchSpec(ctx context.Context, sp ResearchSpecRecord) error {
	if strings.TrimSpace(sp.SpecID) == "" || strings.TrimSpace(sp.GoalID) == "" ||
		strings.TrimSpace(sp.QuestionID) == "" || strings.TrimSpace(sp.QuestionText) == "" ||
		strings.TrimSpace(sp.HypothesisID) == "" || strings.TrimSpace(sp.HypothesisStatement) == "" ||
		strings.TrimSpace(sp.ControlledVariable) == "" ||
		strings.TrimSpace(sp.FalsificationCriteria) == "" ||
		strings.TrimSpace(sp.StopRule) == "" {
		return fmt.Errorf("%w: required research_spec fields missing", ErrInvalidArgument)
	}
	if sp.SnapshotMode == domain.SnapshotDirtyPatch {
		return domain.ErrDirtyPatchRejected
	}
	if sp.SnapshotMode != domain.SnapshotCleanWorktree && sp.SnapshotMode != domain.SnapshotExpRef {
		return fmt.Errorf("%w: invalid snapshot_mode %q", domain.ErrInvalidSnapshotRef, sp.SnapshotMode)
	}
	if strings.TrimSpace(sp.SnapshotRef) == "" {
		return fmt.Errorf("%w: snapshot_ref is required", domain.ErrInvalidSnapshotRef)
	}
	if err := sp.Env.Validate(); err != nil {
		return err
	}
	for _, ds := range sp.Datasets {
		if err := ds.Validate(); err != nil {
			return err
		}
	}

	envBytes, err := json.Marshal(sp.Env)
	if err != nil {
		return fmt.Errorf("marshal env_fingerprint: %w", err)
	}
	dsJSON, err := marshalJSONSlice(sp.Datasets)
	if err != nil {
		return fmt.Errorf("marshal dataset_refs: %w", err)
	}
	policy := sp.CheckpointPolicy
	if policy == "" {
		policy = domain.CheckpointBestAndLast
	}
	specVer := sp.SpecVersion
	if specVer == 0 {
		specVer = 1
	}
	if specVer < 1 {
		return fmt.Errorf("%w: spec_version must be >= 1", ErrInvalidArgument)
	}
	createdAt := formatTimeOrNow(sp.CreatedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO research_specs (
				spec_id, goal_id, question_id, question_text, hypothesis_id,
				hypothesis_statement, baseline_ref, controlled_variable,
				falsification_criteria, stop_rule, snapshot_mode, snapshot_ref,
				env_fingerprint_json, dataset_refs_json, checkpoint_policy,
				spec_version, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sp.SpecID, sp.GoalID, sp.QuestionID, sp.QuestionText, sp.HypothesisID,
			sp.HypothesisStatement, sp.BaselineRef, sp.ControlledVariable,
			sp.FalsificationCriteria, sp.StopRule, string(sp.SnapshotMode), sp.SnapshotRef,
			string(envBytes), dsJSON, policy, specVer, createdAt,
		)
		return execErr
	})
}

// GetResearchSpec reads a research spec by spec_id.
func (s *Store) GetResearchSpec(ctx context.Context, specID string) (ResearchSpecRecord, error) {
	if err := s.checkOpen(); err != nil {
		return ResearchSpecRecord{}, err
	}
	row := s.reader.QueryRowContext(ctx, selectResearchSpecSQL+` WHERE spec_id = ?`, specID)
	sp, err := scanResearchSpec(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ResearchSpecRecord{}, ErrNotFound
	}
	return sp, err
}

// ListResearchSpecs queries research specs filtered by goal, question, or hypothesis.
func (s *Store) ListResearchSpecs(
	ctx context.Context, filter ResearchSpecFilter,
) ([]ResearchSpecRecord, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.GoalID != "" {
		conds = append(conds, "goal_id = ?")
		args = append(args, filter.GoalID)
	}
	if filter.QuestionID != "" {
		conds = append(conds, "question_id = ?")
		args = append(args, filter.QuestionID)
	}
	if filter.HypothesisID != "" {
		conds = append(conds, "hypothesis_id = ?")
		args = append(args, filter.HypothesisID)
	}
	query := selectResearchSpecSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at ASC, spec_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list research specs: %w", err)
	}
	defer rows.Close()

	var out []ResearchSpecRecord
	for rows.Next() {
		sp, scanErr := scanResearchSpec(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// DeleteResearchSpec deletes a research spec by spec_id.
func (s *Store) DeleteResearchSpec(ctx context.Context, specID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM research_specs WHERE spec_id = ?`, specID)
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

const selectResearchSpecSQL = `
	SELECT spec_id, goal_id, question_id, question_text, hypothesis_id,
	       hypothesis_statement, baseline_ref, controlled_variable,
	       falsification_criteria, stop_rule, snapshot_mode, snapshot_ref,
	       env_fingerprint_json, dataset_refs_json, checkpoint_policy,
	       spec_version, created_at
	FROM research_specs`

func scanResearchSpec(sc rowScanner) (ResearchSpecRecord, error) {
	var sp ResearchSpecRecord
	var mode, envRaw, dsRaw, createdRaw string
	err := sc.Scan(
		&sp.SpecID, &sp.GoalID, &sp.QuestionID, &sp.QuestionText, &sp.HypothesisID,
		&sp.HypothesisStatement, &sp.BaselineRef, &sp.ControlledVariable,
		&sp.FalsificationCriteria, &sp.StopRule, &mode, &sp.SnapshotRef,
		&envRaw, &dsRaw, &sp.CheckpointPolicy, &sp.SpecVersion, &createdRaw,
	)
	if err != nil {
		return ResearchSpecRecord{}, err
	}
	sp.SnapshotMode = domain.SnapshotMode(mode)
	if strings.TrimSpace(envRaw) != "" && strings.TrimSpace(envRaw) != "{}" {
		if err := json.Unmarshal([]byte(envRaw), &sp.Env); err != nil {
			return ResearchSpecRecord{}, fmt.Errorf("unmarshal env_fingerprint: %w", err)
		}
	}
	if sp.Datasets, err = unmarshalJSONSlice[domain.DatasetRef](dsRaw); err != nil {
		return ResearchSpecRecord{}, fmt.Errorf("unmarshal dataset_refs: %w", err)
	}
	if sp.CreatedAt, err = parseTime(createdRaw); err != nil {
		return ResearchSpecRecord{}, err
	}
	return sp, nil
}

// ============================================================================
// 12. research_runs repository
// ============================================================================

// CreateResearchRun inserts a permanent research run provenance record.
func (s *Store) CreateResearchRun(ctx context.Context, r ResearchRunRecord) error {
	if strings.TrimSpace(r.RunID) == "" || strings.TrimSpace(r.SpecID) == "" ||
		strings.TrimSpace(r.SnapshotRef) == "" {
		return fmt.Errorf("%w: run_id, spec_id, snapshot_ref are required", ErrInvalidArgument)
	}
	if !r.Status.Valid() {
		return fmt.Errorf("%w: invalid research run status %q", ErrInvalidArgument, r.Status)
	}
	if err := r.Env.Validate(); err != nil {
		return err
	}
	for _, f := range r.AnomalyFlags {
		if !f.Valid() {
			return fmt.Errorf("%w: invalid anomaly flag %q", ErrInvalidArgument, f)
		}
	}
	envBytes, err := json.Marshal(r.Env)
	if err != nil {
		return fmt.Errorf("marshal env_fingerprint: %w", err)
	}
	flagsJSON, err := marshalJSONSlice(r.AnomalyFlags)
	if err != nil {
		return fmt.Errorf("marshal anomaly_flags: %w", err)
	}
	startedAt := formatTimeOrNow(r.StartedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO research_runs (
				run_id, spec_id, task_id, status, is_baseline, snapshot_ref,
				env_fingerprint_json, exit_code, anomaly_flags_json,
				conclusion_id, conclusion_artifact_id, experimental_observation,
				model_interpretation, reproduce_command, started_at, finished_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.RunID, r.SpecID, nullableString(r.TaskID), string(r.Status),
			boolToInt(r.IsBaseline), r.SnapshotRef, string(envBytes),
			nullableInt(r.ExitCode), flagsJSON, r.ConclusionID,
			nullableString(r.ConclusionArtifactID), r.ExperimentalObservation,
			r.ModelInterpretation, r.ReproduceCommand, startedAt,
			formatTimePtr(r.FinishedAt),
		)
		return execErr
	})
}

// GetResearchRun reads a research run by run_id.
func (s *Store) GetResearchRun(ctx context.Context, runID string) (ResearchRunRecord, error) {
	if err := s.checkOpen(); err != nil {
		return ResearchRunRecord{}, err
	}
	row := s.reader.QueryRowContext(ctx, selectResearchRunSQL+` WHERE run_id = ?`, runID)
	r, err := scanResearchRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ResearchRunRecord{}, ErrNotFound
	}
	return r, err
}

// ListResearchRuns queries research runs filtered by spec, task, status, or baseline flag.
func (s *Store) ListResearchRuns(
	ctx context.Context, filter ResearchRunFilter,
) ([]ResearchRunRecord, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.SpecID != "" {
		conds = append(conds, "spec_id = ?")
		args = append(args, filter.SpecID)
	}
	if filter.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.BaselineOnly {
		conds = append(conds, "is_baseline = 1")
	}

	query := selectResearchRunSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY started_at ASC, run_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list research runs: %w", err)
	}
	defer rows.Close()

	var out []ResearchRunRecord
	for rows.Next() {
		r, scanErr := scanResearchRun(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateResearchRun updates status, exit code, anomaly flags, conclusion, and finish time.
func (s *Store) UpdateResearchRun(ctx context.Context, r ResearchRunRecord) error {
	if strings.TrimSpace(r.RunID) == "" {
		return fmt.Errorf("%w: run_id is required", ErrInvalidArgument)
	}
	if !r.Status.Valid() {
		return fmt.Errorf("%w: invalid research run status %q", ErrInvalidArgument, r.Status)
	}
	for _, f := range r.AnomalyFlags {
		if !f.Valid() {
			return fmt.Errorf("%w: invalid anomaly flag %q", ErrInvalidArgument, f)
		}
	}
	flagsJSON, err := marshalJSONSlice(r.AnomalyFlags)
	if err != nil {
		return fmt.Errorf("marshal anomaly_flags: %w", err)
	}

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			UPDATE research_runs
			SET status = ?, is_baseline = ?, exit_code = ?, anomaly_flags_json = ?,
			    conclusion_id = ?, conclusion_artifact_id = ?,
			    experimental_observation = ?, model_interpretation = ?,
			    reproduce_command = ?, finished_at = ?
			WHERE run_id = ?`,
			string(r.Status), boolToInt(r.IsBaseline), nullableInt(r.ExitCode), flagsJSON,
			r.ConclusionID, nullableString(r.ConclusionArtifactID),
			r.ExperimentalObservation, r.ModelInterpretation,
			r.ReproduceCommand, formatTimePtr(r.FinishedAt), r.RunID,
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

// RecordResearchConclusion binds a conclusion, referenced artifact, and
// strictly separate experimental_observation and model_interpretation onto a run.
func (s *Store) RecordResearchConclusion(
	ctx context.Context,
	runID, conclusionID, artifactID, observation, interpretation string,
) error {
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(conclusionID) == "" ||
		strings.TrimSpace(artifactID) == "" {
		return fmt.Errorf("%w: run_id, conclusion_id, and artifact_id are required",
			ErrInvalidArgument)
	}
	if strings.TrimSpace(observation) == "" || strings.TrimSpace(interpretation) == "" {
		return fmt.Errorf("%w: experimental_observation and model_interpretation are required",
			domain.ErrInvalidConclusion)
	}
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE research_runs
			SET conclusion_id = ?, conclusion_artifact_id = ?,
			    experimental_observation = ?, model_interpretation = ?
			WHERE run_id = ?`,
			conclusionID, artifactID, observation, interpretation, runID,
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

// DeleteResearchRun deletes a research run by run_id.
func (s *Store) DeleteResearchRun(ctx context.Context, runID string) error {
	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM research_runs WHERE run_id = ?`, runID)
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

const selectResearchRunSQL = `
	SELECT run_id, spec_id, task_id, status, is_baseline, snapshot_ref,
	       env_fingerprint_json, exit_code, anomaly_flags_json,
	       conclusion_id, conclusion_artifact_id, experimental_observation,
	       model_interpretation, reproduce_command, started_at, finished_at
	FROM research_runs`

func scanResearchRun(sc rowScanner) (ResearchRunRecord, error) {
	var r ResearchRunRecord
	var taskID, concArtifactID sql.NullString
	var exitCode sql.NullInt64
	var status, envRaw, flagsRaw, startedRaw, finishedRaw string
	var isBaseline int
	err := sc.Scan(
		&r.RunID, &r.SpecID, &taskID, &status, &isBaseline, &r.SnapshotRef,
		&envRaw, &exitCode, &flagsRaw, &r.ConclusionID, &concArtifactID,
		&r.ExperimentalObservation, &r.ModelInterpretation, &r.ReproduceCommand,
		&startedRaw, &finishedRaw,
	)
	if err != nil {
		return ResearchRunRecord{}, err
	}
	if taskID.Valid {
		r.TaskID = taskID.String
	}
	if concArtifactID.Valid {
		r.ConclusionArtifactID = concArtifactID.String
	}
	r.Status = domain.ResearchRunStatus(status)
	r.IsBaseline = isBaseline != 0
	r.ExitCode = intPtrFromNull(exitCode)
	if strings.TrimSpace(envRaw) != "" && strings.TrimSpace(envRaw) != "{}" {
		if err := json.Unmarshal([]byte(envRaw), &r.Env); err != nil {
			return ResearchRunRecord{}, fmt.Errorf("unmarshal run env_fingerprint: %w", err)
		}
	}
	if r.AnomalyFlags, err = unmarshalJSONSlice[domain.AnomalyFlag](flagsRaw); err != nil {
		return ResearchRunRecord{}, fmt.Errorf("unmarshal anomaly_flags: %w", err)
	}
	if r.StartedAt, err = parseTime(startedRaw); err != nil {
		return ResearchRunRecord{}, err
	}
	if r.FinishedAt, err = parseTimePtr(finishedRaw); err != nil {
		return ResearchRunRecord{}, err
	}
	return r, nil
}

// ============================================================================
// 13. metrics repository
// ============================================================================

// RecordMetric inserts one structured experiment metric observation, explicitly
// preserving NaN/Inf values via is_nan=1 and SQL NULL value.
func (s *Store) RecordMetric(ctx context.Context, m MetricRecord) (MetricRecord, error) {
	items, err := s.RecordMetricsBatch(ctx, []MetricRecord{m})
	if err != nil {
		return MetricRecord{}, err
	}
	return items[0], nil
}

// RecordMetricsBatch inserts a batch of structured metrics inside a single write tx.
func (s *Store) RecordMetricsBatch(ctx context.Context, items []MetricRecord) ([]MetricRecord, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]MetricRecord, len(items))
	now := s.now()

	err := s.withWriterTx(ctx, func(tx *sql.Tx) error {
		stmt, prepErr := tx.PrepareContext(ctx, `
			INSERT INTO metrics (
				run_id, artifact_id, name, step, value, is_nan, unit, source, recorded_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if prepErr != nil {
			return prepErr
		}
		defer stmt.Close()

		for i, item := range items {
			nonFinite := item.IsNaN || math.IsNaN(item.Value) || math.IsInf(item.Value, 0)
			if nonFinite {
				item.IsNaN = true
				item.Value = 0
			}
			if err := item.MetricSample.Validate(); err != nil {
				return err
			}
			var val sql.NullFloat64
			if !item.IsNaN {
				val = sql.NullFloat64{Float64: item.Value, Valid: true}
			}
			recStr := formatTimeOrNow(item.RecordedAt, func() time.Time { return now })
			res, execErr := stmt.ExecContext(ctx,
				item.RunID, nullableString(item.ArtifactID), item.Name, item.Step,
				val, boolToInt(item.IsNaN), item.Unit, string(item.Source), recStr,
			)
			if execErr != nil {
				return fmt.Errorf("insert metric[%d]: %w", i, execErr)
			}
			id, idErr := res.LastInsertId()
			if idErr != nil {
				return idErr
			}
			ts, parseErr := parseTime(recStr)
			if parseErr != nil {
				return parseErr
			}
			item.MetricID = id
			item.RecordedAt = ts
			out[i] = item
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListMetrics queries structured metrics filtered by run, name, source, and step range.
func (s *Store) ListMetrics(ctx context.Context, filter MetricFilter) ([]MetricRecord, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if filter.RunID != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, filter.RunID)
	}
	if filter.Name != "" {
		conds = append(conds, "name = ?")
		args = append(args, filter.Name)
	}
	if filter.Source != "" {
		conds = append(conds, "source = ?")
		args = append(args, string(filter.Source))
	}
	if filter.MinStep != nil {
		conds = append(conds, "step >= ?")
		args = append(args, *filter.MinStep)
	}
	if filter.MaxStep != nil {
		conds = append(conds, "step <= ?")
		args = append(args, *filter.MaxStep)
	}

	query := `
		SELECT metric_id, run_id, artifact_id, name, step, value, is_nan, unit, source, recorded_at
		FROM metrics`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY step ASC, metric_id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list metrics: %w", err)
	}
	defer rows.Close()

	var out []MetricRecord
	for rows.Next() {
		m, scanErr := scanMetric(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanMetric(sc rowScanner) (MetricRecord, error) {
	var m MetricRecord
	var artID sql.NullString
	var val sql.NullFloat64
	var isNaN int
	var source, recRaw string
	err := sc.Scan(
		&m.MetricID, &m.RunID, &artID, &m.Name, &m.Step,
		&val, &isNaN, &m.Unit, &source, &recRaw,
	)
	if err != nil {
		return MetricRecord{}, err
	}
	if artID.Valid {
		m.ArtifactID = artID.String
	}
	m.IsNaN = isNaN != 0
	if val.Valid && !m.IsNaN {
		m.Value = val.Float64
	}
	m.Source = domain.MetricSource(source)
	if m.RecordedAt, err = parseTime(recRaw); err != nil {
		return MetricRecord{}, err
	}
	return m, nil
}
