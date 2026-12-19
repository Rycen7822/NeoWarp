package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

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
	createdAt := formatTimeOrDefault(sess.CreatedAt, now)
	updatedAt := formatTimeOrDefault(sess.UpdatedAt, now)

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

func (s *Store) GetSession(ctx context.Context, sessionID string) (SessionRecord, error) {
	return queryOne(ctx, s, selectSessionSQL+` WHERE session_id = ?`, scanSession, sessionID)
}

func (s *Store) ListSessions(ctx context.Context, filter SessionFilter) ([]SessionRecord, error) {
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
	query, args := buildFilteredQuery(selectSessionSQL, conds, "created_at ASC, session_id ASC", filter.Limit, args)
	return queryAll(ctx, s, "list sessions", query, scanSession, args...)
}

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
	return s.execRequireRow(ctx, `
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
	sess.GoalID = goalID.String
	sess.TaskID = taskID.String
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

func (s *Store) GetApproval(ctx context.Context, approvalID string) (Approval, error) {
	return queryOne(ctx, s, selectApprovalSQL+` WHERE approval_id = ?`, scanApproval, approvalID)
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
	a.OperationID = opID.String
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

func (s *Store) ListArtifacts(ctx context.Context, filter ArtifactFilter) ([]Artifact, error) {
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
	query, args := buildFilteredQuery(selectArtifactSQL, conds, "created_at ASC, artifact_id ASC", filter.Limit, args)
	return queryAll(ctx, s, "list artifacts", query, scanArtifact, args...)
}

// MarkArtifactEvicted marks an artifact record as evicted while keeping its metadata.
func (s *Store) MarkArtifactEvicted(ctx context.Context, artifactID string) error {
	return s.execRequireRow(ctx, `UPDATE artifacts SET evicted = 1 WHERE artifact_id = ?`, artifactID)
}

// DeleteArtifact deletes an artifact row (fails if referenced by research_runs conclusion FK).
func (s *Store) DeleteArtifact(ctx context.Context, artifactID string) error {
	return s.execRequireRow(ctx, `DELETE FROM artifacts WHERE artifact_id = ?`, artifactID)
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
	a.GoalID = goalID.String
	a.TaskID = taskID.String
	a.RunID = runID.String
	a.Evicted = evicted != 0
	if a.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Artifact{}, err
	}
	return a, nil
}
