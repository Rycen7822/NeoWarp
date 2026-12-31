package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// SecretManifestEntry identifies a bound secret by key and version digest without plaintext.
type SecretManifestEntry struct {
	Name          string `json:"name"`
	VersionDigest string `json:"version_digest"`
}

// RuntimeSkillEntry identifies an injected skill by key, runtime name, and content digest.
type RuntimeSkillEntry struct {
	Key            string `json:"key"`
	RuntimeName    string `json:"runtime_name,omitempty"`
	VersionID      string `json:"version_id,omitempty"`
	ScanBundleHash string `json:"scan_bundle_hash,omitempty"`
}

// SessionConfigInput captures all 13 canonical dimensions of a session config_fingerprint.
type SessionConfigInput struct {
	AgentIdentityKeyID        string                `json:"agent_identity_key_id"`
	AdapterType               string                `json:"adapter_type"`
	EffectiveAdapterConfig    map[string]any        `json:"effective_adapter_config"`
	ManagedInstructionsHash   string                `json:"managed_instructions_hash"`
	ManagedAIHome             string                `json:"managed_ai_home"`
	AgentRuntimeConfig        map[string]any        `json:"agent_runtime_config"`
	IssueOverrides            map[string]any        `json:"issue_overrides"`
	WorkspaceConfig           map[string]any        `json:"workspace_config"`
	Environment               map[string]any        `json:"environment"`
	EnvVars                   map[string]any        `json:"env_vars"`
	SecretManifest            []SecretManifestEntry `json:"secret_manifest"`
	RuntimeSkills             []RuntimeSkillEntry   `json:"runtime_skills"`
	LatestAgentConfigRevision string                `json:"latest_agent_config_revision"`
}

// TaskSession represents a persisted agent_task_sessions row with its config_fingerprint.
type TaskSession struct {
	ID                 string
	FactoryID          string
	AgentID            string
	AdapterType        string
	TaskKey            string
	ConfigFingerprint  string
	CredentialIdentity string
	SessionDisplayID   string
	SessionParamsJSON  string
	LastRunID          string
	LastError          string
	CreatedAtMS        int64
	UpdatedAtMS        int64
}

// SessionFreshnessCheck supplies current config and forced-rotation triggers for a run.
type SessionFreshnessCheck struct {
	Config                      SessionConfigInput
	CredentialIdentity          string
	ForceFreshSession           bool
	WorkspaceSelectionChanged   bool
	RefreshToolsRequested       bool
	SupportsToolRefreshOnResume bool
	RunContentDeleted           bool
	SessionContainsUndoneTurn   bool
}

// SessionFreshnessDecision reports whether an existing session may be reused or must rotate.
type SessionFreshnessDecision struct {
	ReuseSession        bool
	Rotate              bool
	StripResumeDelta    bool
	ComputedFingerprint string
	Reasons             []string
}

// ComputeConfigFingerprint computes a deterministic 13-dimension canonical SHA-256 hex digest.
func ComputeConfigFingerprint(input SessionConfigInput) (string, error) {
	secrets := slices.Clone(input.SecretManifest)
	slices.SortFunc(secrets, func(a, b SecretManifestEntry) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.VersionDigest, b.VersionDigest)
	})
	skills := slices.Clone(input.RuntimeSkills)
	slices.SortFunc(skills, func(a, b RuntimeSkillEntry) int {
		if c := strings.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		if c := strings.Compare(a.VersionID, b.VersionID); c != 0 {
			return c
		}
		return strings.Compare(a.ScanBundleHash, b.ScanBundleHash)
	})

	secretItems := make([]any, len(secrets))
	for i, s := range secrets {
		secretItems[i] = map[string]any{"name": s.Name, "version_digest": s.VersionDigest}
	}
	skillItems := make([]any, len(skills))
	for i, sk := range skills {
		skillItems[i] = map[string]any{
			"key":              sk.Key,
			"runtime_name":     sk.RuntimeName,
			"scan_bundle_hash": sk.ScanBundleHash,
			"version_id":       sk.VersionID,
		}
	}

	canonical := map[string]any{
		"adapter_type":                 input.AdapterType,
		"agent_identity_key_id":        input.AgentIdentityKeyID,
		"agent_runtime_config":         normalizeMap(input.AgentRuntimeConfig),
		"effective_adapter_config":     normalizeMap(input.EffectiveAdapterConfig),
		"env_vars":                     normalizeMap(input.EnvVars),
		"environment":                  normalizeMap(input.Environment),
		"issue_overrides":              normalizeMap(input.IssueOverrides),
		"latest_agent_config_revision": input.LatestAgentConfigRevision,
		"managed_ai_home":              input.ManagedAIHome,
		"managed_instructions_hash":    input.ManagedInstructionsHash,
		"runtime_skills":               skillItems,
		"secret_manifest":              secretItems,
		"workspace_config":             normalizeMap(input.WorkspaceConfig),
	}

	encoded, err := encodeCanonicalJSON(canonical)
	if err != nil {
		return "", fmt.Errorf("encode canonical session config: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// EvaluateSessionFreshness checks config_fingerprint, credential identity, and forced rotation rules.
func EvaluateSessionFreshness(existing *TaskSession, check SessionFreshnessCheck) (SessionFreshnessDecision, error) {
	fp, err := ComputeConfigFingerprint(check.Config)
	if err != nil {
		return SessionFreshnessDecision{}, err
	}
	if existing == nil {
		return SessionFreshnessDecision{
			StripResumeDelta:    true,
			ComputedFingerprint: fp,
			Reasons:             []string{"no_existing_session"},
		}, nil
	}

	var reasons []string
	if check.ForceFreshSession {
		reasons = append(reasons, "force_fresh_session")
	}
	if check.WorkspaceSelectionChanged {
		reasons = append(reasons, "workspace_selection_changed")
	}
	if check.RefreshToolsRequested && !check.SupportsToolRefreshOnResume {
		reasons = append(reasons, "tool_refresh_requires_fresh_session")
	}
	if check.RunContentDeleted {
		reasons = append(reasons, "run_content_deleted")
	}
	if check.SessionContainsUndoneTurn {
		reasons = append(reasons, "session_contains_undone_turn")
	}
	if existing.ConfigFingerprint != fp {
		reasons = append(reasons, "config_fingerprint_changed")
	}
	if check.CredentialIdentity != "" && existing.CredentialIdentity != check.CredentialIdentity {
		reasons = append(reasons, "credential_identity_changed")
	}

	rotate := len(reasons) > 0
	return SessionFreshnessDecision{
		ReuseSession:        !rotate,
		Rotate:              rotate,
		StripResumeDelta:    rotate,
		ComputedFingerprint: fp,
		Reasons:             reasons,
	}, nil
}

// LookupTaskSession reads an existing task session from the read-only pool without taking a write lock.
func LookupTaskSession(
	ctx context.Context,
	st *store.Store,
	factoryID, agentID, adapterType, taskKey string,
) (*TaskSession, error) {
	if err := requireStore(st); err != nil {
		return nil, err
	}
	factoryID = strings.TrimSpace(factoryID)
	agentID = strings.TrimSpace(agentID)
	adapterType = strings.TrimSpace(adapterType)
	taskKey = strings.TrimSpace(taskKey)
	if factoryID == "" || agentID == "" || adapterType == "" || taskKey == "" {
		return nil, fmt.Errorf(
			"%w: factory_id, agent_id, adapter_type, and task_key are required", store.ErrInvalidArgument,
		)
	}

	var session *TaskSession
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		row := tx.QueryRowContext(
			rctx,
			`SELECT id, config_fingerprint, credential_identity, session_display_id,
			        json(session_params_jsonb), last_run_id, last_error, created_at_ms, updated_at_ms
			 FROM agent_task_sessions
			 WHERE factory_id = ? AND agent_id = ? AND adapter_type = ? AND task_key = ?`,
			factoryID, agentID, adapterType, taskKey,
		)
		s, qErr := scanTaskSessionRow(row, factoryID, agentID, adapterType, taskKey)
		if errors.Is(qErr, sql.ErrNoRows) {
			return nil
		}
		if qErr != nil {
			return fmt.Errorf("lookup agent_task_sessions: %w", qErr)
		}
		session = &s
		return nil
	})
	return session, err
}

// UpsertTaskSession atomically inserts or rotates an agent_task_sessions row in one BEGIN IMMEDIATE tx.
func UpsertTaskSession(ctx context.Context, st *store.Store, sess TaskSession) (TaskSession, error) {
	if err := requireStore(st); err != nil {
		return TaskSession{}, err
	}
	sess.FactoryID = strings.TrimSpace(sess.FactoryID)
	sess.AgentID = strings.TrimSpace(sess.AgentID)
	sess.AdapterType = strings.TrimSpace(sess.AdapterType)
	sess.TaskKey = strings.TrimSpace(sess.TaskKey)
	sess.ConfigFingerprint = strings.TrimSpace(sess.ConfigFingerprint)
	if sess.FactoryID == "" || sess.AgentID == "" || sess.AdapterType == "" ||
		sess.TaskKey == "" || sess.ConfigFingerprint == "" {
		return TaskSession{}, fmt.Errorf(
			"%w: factory_id, agent_id, adapter_type, task_key, and config_fingerprint are required",
			store.ErrInvalidArgument,
		)
	}
	paramsJSON, err := normalizeJSONObject(sess.SessionParamsJSON)
	if err != nil {
		return TaskSession{}, fmt.Errorf("%w: invalid session_params_json: %v", store.ErrInvalidArgument, err)
	}
	nowMS := defaultNowMS(sess.UpdatedAtMS)
	rowID := strings.TrimSpace(sess.ID)
	if rowID == "" {
		rowID = model.NewUUIDv7()
	}

	var out TaskSession
	err = st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		row := tx.QueryRowContext(
			wctx,
			`INSERT INTO agent_task_sessions (
			     id, factory_id, agent_id, adapter_type, task_key,
			     config_fingerprint, credential_identity, session_display_id,
			     session_params_jsonb, last_run_id, last_error, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, jsonb(?), ?, ?, ?, ?)
			 ON CONFLICT(factory_id, agent_id, adapter_type, task_key) DO UPDATE SET
			     config_fingerprint = excluded.config_fingerprint,
			     credential_identity = excluded.credential_identity,
			     session_display_id = excluded.session_display_id,
			     session_params_jsonb = excluded.session_params_jsonb,
			     last_run_id = excluded.last_run_id,
			     last_error = excluded.last_error,
			     updated_at_ms = excluded.updated_at_ms
			 RETURNING id, config_fingerprint, credential_identity, session_display_id,
			           json(session_params_jsonb), last_run_id, last_error, created_at_ms, updated_at_ms`,
			rowID, sess.FactoryID, sess.AgentID, sess.AdapterType, sess.TaskKey,
			sess.ConfigFingerprint, nullStr(sess.CredentialIdentity), nullStr(sess.SessionDisplayID),
			paramsJSON, nullStr(sess.LastRunID), nullStr(sess.LastError), nowMS, nowMS,
		)
		s, qErr := scanTaskSessionRow(row, sess.FactoryID, sess.AgentID, sess.AdapterType, sess.TaskKey)
		if qErr != nil {
			return fmt.Errorf("upsert agent_task_sessions: %w", qErr)
		}
		out = s
		return nil
	})
	return out, err
}

func scanTaskSessionRow(row *sql.Row, factoryID, agentID, adapterType, taskKey string) (TaskSession, error) {
	var (
		s         TaskSession
		cred      sql.NullString
		displayID sql.NullString
		lastRunID sql.NullString
		lastErr   sql.NullString
	)
	if err := row.Scan(
		&s.ID, &s.ConfigFingerprint, &cred, &displayID, &s.SessionParamsJSON,
		&lastRunID, &lastErr, &s.CreatedAtMS, &s.UpdatedAtMS,
	); err != nil {
		return TaskSession{}, err
	}
	s.FactoryID = factoryID
	s.AgentID = agentID
	s.AdapterType = adapterType
	s.TaskKey = taskKey
	s.CredentialIdentity = cred.String
	s.SessionDisplayID = displayID.String
	s.LastRunID = lastRunID.String
	s.LastError = lastErr.String
	return s, nil
}

func normalizeMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{}
	}
	return m
}

func encodeCanonicalJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var normalized any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&normalized); err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}
