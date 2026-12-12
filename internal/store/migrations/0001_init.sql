-- NeoWarp ADE initial SQLite schema (ADE §7.1, §8.1, §9.2).
-- Single-writer WAL database owned by neowarpd with PRAGMA foreign_keys = ON.
-- Core tables (13): goals, tasks, task_attempts, leases, operations, outbox,
-- events, sessions, approvals, artifacts, research_specs, research_runs,
-- metrics; plus schema_migrations version ledger.

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    checksum TEXT NOT NULL,
    applied_at TEXT NOT NULL
);

-- 1. goals: durable top-level objectives and four-level cost budgets (§7.2).
CREATE TABLE goals (
    goal_id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL CHECK (
        state IN ('active', 'paused', 'completed', 'failed', 'cancelled')
    ),
    acceptance_criteria_json TEXT NOT NULL DEFAULT '[]',
    cost_usd_budget REAL NOT NULL DEFAULT 0 CHECK (cost_usd_budget >= 0),
    token_budget INTEGER NOT NULL DEFAULT 0 CHECK (token_budget >= 0),
    turn_budget INTEGER NOT NULL DEFAULT 0 CHECK (turn_budget >= 0),
    wall_clock_budget_ms INTEGER NOT NULL DEFAULT 0 CHECK (wall_clock_budget_ms >= 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_goals_workspace_state ON goals (workspace_id, state);

-- 2. operations: idempotent side-effect ledger with UNIQUE(operation_id)
-- and canonical payload_hash verification (§7.1, §9.2).
CREATE TABLE operations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    operation_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    payload_hash TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL CHECK (
        state IN ('pending', 'dispatched', 'succeeded', 'failed', 'cancelled', 'unknown')
    ),
    external_entity_id TEXT NOT NULL DEFAULT '',
    result_json TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (operation_id)
);

CREATE INDEX idx_operations_state ON operations (state);

-- 3. tasks: 13-state durable task state machine with fencing token (§7.1).
CREATE TABLE tasks (
    task_id TEXT PRIMARY KEY,
    goal_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    spec_version INTEGER NOT NULL DEFAULT 1 CHECK (spec_version >= 1),
    state TEXT NOT NULL CHECK (
        state IN (
            'queued',
            'blocked',
            'skipped',
            'running',
            'waiting_resource',
            'waiting_input',
            'verifying',
            'retry_wait',
            'outcome_unknown',
            'failed',
            'cancelling',
            'cancelled',
            'succeeded'
        )
    ),
    attempt INTEGER NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    lease_owner TEXT NOT NULL DEFAULT '',
    lease_deadline TEXT NOT NULL DEFAULT '',
    fence_token INTEGER NOT NULL DEFAULT 0 CHECK (fence_token >= 0),
    resource_claims_json TEXT NOT NULL DEFAULT '[]',
    depends_on_json TEXT NOT NULL DEFAULT '[]',
    spec_json TEXT NOT NULL DEFAULT '{}',
    runner_job_id TEXT NOT NULL DEFAULT '',
    result_ref TEXT NOT NULL DEFAULT '',
    operation_id TEXT,
    plugin_id TEXT NOT NULL DEFAULT '',
    plugin_version TEXT NOT NULL DEFAULT '',
    next_wakeup_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (goal_id) REFERENCES goals (goal_id) ON DELETE CASCADE,
    FOREIGN KEY (operation_id) REFERENCES operations (operation_id) ON DELETE RESTRICT
);

CREATE INDEX idx_tasks_goal_state ON tasks (goal_id, state);
CREATE INDEX idx_tasks_state_wakeup ON tasks (state, next_wakeup_at);
CREATE INDEX idx_tasks_operation_id ON tasks (operation_id);

-- 4. task_attempts: per-attempt execution provenance and PID/start_time identity.
CREATE TABLE task_attempts (
    attempt_id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL,
    attempt INTEGER NOT NULL CHECK (attempt >= 1),
    operation_id TEXT,
    fence_token INTEGER NOT NULL CHECK (fence_token >= 0),
    runner_job_id TEXT NOT NULL DEFAULT '',
    runner_pid INTEGER NOT NULL DEFAULT 0,
    process_start_time INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    exit_code INTEGER,
    error_message TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT '',
    UNIQUE (task_id, attempt),
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE CASCADE,
    FOREIGN KEY (operation_id) REFERENCES operations (operation_id) ON DELETE RESTRICT
);

CREATE INDEX idx_task_attempts_task ON task_attempts (task_id, attempt);

-- 5. leases: exclusive resource/task leases with monotonic fence_token (§7.1, §7.2).
CREATE TABLE leases (
    lease_id TEXT PRIMARY KEY,
    resource_id TEXT NOT NULL,
    resource_kind TEXT NOT NULL,
    task_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    fence_token INTEGER NOT NULL CHECK (fence_token >= 1),
    state TEXT NOT NULL CHECK (
        state IN ('active', 'released', 'expired', 'frozen')
    ),
    acquired_at TEXT NOT NULL,
    deadline_at TEXT NOT NULL,
    released_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX idx_leases_active_resource
    ON leases (resource_id)
    WHERE state IN ('active', 'frozen');
CREATE INDEX idx_leases_task_state ON leases (task_id, state);
CREATE INDEX idx_leases_deadline ON leases (state, deadline_at);

-- 6. outbox: transactional dispatch queue reconciled on neowarpd restart (§7.1).
CREATE TABLE outbox (
    outbox_id INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id TEXT,
    operation_id TEXT NOT NULL,
    fence_token INTEGER NOT NULL CHECK (fence_token >= 0),
    target TEXT NOT NULL,
    action TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    status TEXT NOT NULL CHECK (
        status IN ('pending', 'dispatched', 'reconciled', 'failed', 'cancelled')
    ),
    dispatched_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE CASCADE,
    FOREIGN KEY (operation_id) REFERENCES operations (operation_id) ON DELETE RESTRICT
);

CREATE INDEX idx_outbox_status ON outbox (status, outbox_id);
CREATE INDEX idx_outbox_operation_id ON outbox (operation_id);

-- 7. events: idempotent event log deduplicated by (source, source_seq, schema_version).
CREATE TABLE events (
    event_id INTEGER PRIMARY KEY AUTOINCREMENT,
    source TEXT NOT NULL,
    source_seq INTEGER NOT NULL CHECK (source_seq >= 0),
    schema_version INTEGER NOT NULL CHECK (schema_version >= 1),
    event_type TEXT NOT NULL,
    goal_id TEXT,
    task_id TEXT,
    payload_json TEXT NOT NULL,
    redacted INTEGER NOT NULL DEFAULT 1 CHECK (redacted IN (0, 1)),
    created_at TEXT NOT NULL,
    UNIQUE (source, source_seq, schema_version),
    FOREIGN KEY (goal_id) REFERENCES goals (goal_id) ON DELETE CASCADE,
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE CASCADE
);

CREATE INDEX idx_events_created_at ON events (created_at);
CREATE INDEX idx_events_goal_task ON events (goal_id, task_id);

-- 8. sessions: durable Agent/PTY session metadata and exact provider identity (§9.1).
CREATE TABLE sessions (
    session_id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL,
    goal_id TEXT,
    task_id TEXT,
    provider TEXT NOT NULL,
    protocol_tier TEXT NOT NULL CHECK (
        protocol_tier IN ('official_rpc', 'acp_v1', 'acp_preview', 'pty')
    ),
    host_kind TEXT NOT NULL DEFAULT 'local',
    host_id TEXT NOT NULL DEFAULT '',
    cwd TEXT NOT NULL,
    provider_session_id TEXT NOT NULL DEFAULT '',
    transcript_path TEXT NOT NULL DEFAULT '',
    resume_command TEXT NOT NULL DEFAULT '',
    capabilities_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL CHECK (
        state IN ('active', 'suspended', 'closed', 'failed')
    ),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (goal_id) REFERENCES goals (goal_id) ON DELETE SET NULL,
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE SET NULL
);

CREATE INDEX idx_sessions_workspace_state ON sessions (workspace_id, state);

-- 9. approvals: L0-L3 risk governance decisions and scope hashes (§7.3).
CREATE TABLE approvals (
    approval_id TEXT PRIMARY KEY,
    goal_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    operation_id TEXT,
    risk_level TEXT NOT NULL CHECK (risk_level IN ('L0', 'L1', 'L2', 'L3')),
    action_summary TEXT NOT NULL,
    scope_hash TEXT NOT NULL,
    status TEXT NOT NULL CHECK (
        status IN ('pending', 'approved', 'rejected', 'expired', 'invalidated')
    ),
    decision_by TEXT NOT NULL DEFAULT '',
    decision_reason TEXT NOT NULL DEFAULT '',
    expires_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    decided_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (goal_id) REFERENCES goals (goal_id) ON DELETE CASCADE,
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE CASCADE,
    FOREIGN KEY (operation_id) REFERENCES operations (operation_id) ON DELETE RESTRICT
);

CREATE INDEX idx_approvals_task_status ON approvals (task_id, status);

-- 10. research_specs: ResearchQuestion -> Hypothesis -> ExperimentSpec (§8.1).
CREATE TABLE research_specs (
    spec_id TEXT PRIMARY KEY,
    goal_id TEXT NOT NULL,
    question_id TEXT NOT NULL,
    question_text TEXT NOT NULL,
    hypothesis_id TEXT NOT NULL,
    hypothesis_statement TEXT NOT NULL,
    baseline_ref TEXT NOT NULL DEFAULT '',
    controlled_variable TEXT NOT NULL,
    falsification_criteria TEXT NOT NULL,
    stop_rule TEXT NOT NULL,
    snapshot_mode TEXT NOT NULL CHECK (
        snapshot_mode IN ('clean_worktree', 'exp_ref')
    ),
    snapshot_ref TEXT NOT NULL,
    env_fingerprint_json TEXT NOT NULL,
    dataset_refs_json TEXT NOT NULL DEFAULT '[]',
    checkpoint_policy TEXT NOT NULL DEFAULT 'best+last',
    spec_version INTEGER NOT NULL DEFAULT 1 CHECK (spec_version >= 1),
    created_at TEXT NOT NULL,
    FOREIGN KEY (goal_id) REFERENCES goals (goal_id) ON DELETE CASCADE
);

CREATE INDEX idx_research_specs_goal ON research_specs (goal_id, question_id);

-- 11. research_runs: permanent run provenance with separate observation and
-- model interpretation fields for conclusions (§8.1).
CREATE TABLE research_runs (
    run_id TEXT PRIMARY KEY,
    spec_id TEXT NOT NULL,
    task_id TEXT,
    status TEXT NOT NULL CHECK (
        status IN ('queued', 'running', 'succeeded', 'failed', 'aborted', 'negative')
    ),
    is_baseline INTEGER NOT NULL DEFAULT 0 CHECK (is_baseline IN (0, 1)),
    snapshot_ref TEXT NOT NULL,
    env_fingerprint_json TEXT NOT NULL,
    exit_code INTEGER,
    anomaly_flags_json TEXT NOT NULL DEFAULT '[]',
    conclusion_id TEXT NOT NULL DEFAULT '',
    conclusion_artifact_id TEXT,
    experimental_observation TEXT NOT NULL DEFAULT '',
    model_interpretation TEXT NOT NULL DEFAULT '',
    reproduce_command TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (spec_id) REFERENCES research_specs (spec_id) ON DELETE CASCADE,
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE SET NULL,
    FOREIGN KEY (conclusion_artifact_id) REFERENCES artifacts (artifact_id) ON DELETE RESTRICT
);

CREATE INDEX idx_research_runs_spec_status ON research_runs (spec_id, status);

-- 12. artifacts: reference metadata, SHA-256, size, and retention policy (§9.2).
CREATE TABLE artifacts (
    artifact_id TEXT PRIMARY KEY,
    goal_id TEXT,
    task_id TEXT,
    run_id TEXT,
    kind TEXT NOT NULL,
    rel_path TEXT NOT NULL,
    mime_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    size_bytes INTEGER NOT NULL CHECK (size_bytes >= 0),
    sha256 TEXT NOT NULL,
    retention_policy TEXT NOT NULL DEFAULT 'keep',
    evicted INTEGER NOT NULL DEFAULT 0 CHECK (evicted IN (0, 1)),
    created_at TEXT NOT NULL,
    FOREIGN KEY (goal_id) REFERENCES goals (goal_id) ON DELETE SET NULL,
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE CASCADE,
    FOREIGN KEY (run_id) REFERENCES research_runs (run_id) ON DELETE CASCADE
);

CREATE INDEX idx_artifacts_run_kind ON artifacts (run_id, kind);
CREATE INDEX idx_artifacts_task ON artifacts (task_id);

-- 13. metrics: structured experiment metrics with explicit NaN marking (§8.1).
CREATE TABLE metrics (
    metric_id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id TEXT NOT NULL,
    artifact_id TEXT,
    name TEXT NOT NULL,
    step INTEGER NOT NULL DEFAULT 0 CHECK (step >= 0),
    value REAL,
    is_nan INTEGER NOT NULL DEFAULT 0 CHECK (is_nan IN (0, 1)),
    unit TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL CHECK (
        source IN ('metrics_jsonl', 'summary_json', 'stdout_regex')
    ),
    recorded_at TEXT NOT NULL,
    FOREIGN KEY (run_id) REFERENCES research_runs (run_id) ON DELETE CASCADE,
    FOREIGN KEY (artifact_id) REFERENCES artifacts (artifact_id) ON DELETE SET NULL
);

CREATE INDEX idx_metrics_run_name_step ON metrics (run_id, name, step);
CREATE INDEX idx_metrics_recorded_at ON metrics (recorded_at);
