CREATE TABLE factories (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    root_dir TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused', 'archived')),
    pause_reason TEXT,
    paused_at_ms INTEGER,
    stop_reason TEXT,
    stopped_at_ms INTEGER,
    control_epoch INTEGER NOT NULL DEFAULT 0 CHECK (control_epoch >= 0),
    safety_preset_override TEXT NOT NULL DEFAULT '' CHECK (
        safety_preset_override IN ('', 'strict', 'balanced', 'permissive')
    ),
    allow_worker_approvals INTEGER NOT NULL DEFAULT 0 CHECK (allow_worker_approvals IN (0, 1)),
    cron_enabled INTEGER NOT NULL DEFAULT 0 CHECK (cron_enabled IN (0, 1)),
    webhook_enabled INTEGER NOT NULL DEFAULT 0 CHECK (webhook_enabled IN (0, 1)),
    issue_prefix TEXT NOT NULL UNIQUE,
    issue_counter INTEGER NOT NULL DEFAULT 0 CHECK (issue_counter >= 0),
    display_usd_budget_micro_cents INTEGER NOT NULL DEFAULT 0 CHECK (display_usd_budget_micro_cents >= 0),
    spend_month_utc TEXT,
    display_spent_monthly_micro_cents INTEGER NOT NULL DEFAULT 0 CHECK (display_spent_monthly_micro_cents >= 0),
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE projects (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    repo_url TEXT,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('backlog', 'active', 'paused', 'archived')),
    pause_reason TEXT,
    paused_at_ms INTEGER,
    workspace_policy_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_projects_factory ON projects(factory_id);

CREATE TABLE agents (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'engineer',
    status TEXT NOT NULL DEFAULT 'idle' CHECK (
        status IN ('idle', 'running', 'paused', 'terminated', 'pending_approval')
    ),
    lifecycle_state TEXT NOT NULL DEFAULT 'ready' CHECK (
        lifecycle_state IN (
            'pending_approval', 'provisioning', 'ready', 'terminating', 'cleaning_up', 'terminated', 'rejected'
        )
    ),
    lifecycle_holds_count INTEGER NOT NULL DEFAULT 0 CHECK (lifecycle_holds_count >= 0),
    adapter_type TEXT NOT NULL DEFAULT 'native_host',
    max_concurrent_runs INTEGER NOT NULL DEFAULT 1 CHECK (max_concurrent_runs BETWEEN 1 AND 50),
    max_daily_runs INTEGER CHECK (max_daily_runs IS NULL OR max_daily_runs >= 0),
    max_daily_cost_micro_cents INTEGER CHECK (max_daily_cost_micro_cents IS NULL OR max_daily_cost_micro_cents >= 0),
    adapter_config_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    runtime_config_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    pause_reason TEXT,
    paused_at_ms INTEGER,
    last_heartbeat_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_agents_factory_status ON agents(factory_id, status);

CREATE TABLE controller_instances (
    epoch INTEGER PRIMARY KEY AUTOINCREMENT,
    boot_id TEXT NOT NULL UNIQUE,
    process_space TEXT NOT NULL,
    pid INTEGER NOT NULL CHECK (pid > 0),
    started_at_ms INTEGER NOT NULL,
    renewed_at_ms INTEGER NOT NULL,
    lease_expires_at_ms INTEGER NOT NULL,
    fenced_at_ms INTEGER,
    fenced_by_epoch INTEGER,
    stopped_at_ms INTEGER,
    draining_at_ms INTEGER,
    dispatching_at_ms INTEGER,
    dispatch_lease_expires_at_ms INTEGER,
    internal_url TEXT,
    process_role TEXT NOT NULL DEFAULT 'all' CHECK (process_role IN ('all', 'web', 'worker'))
) STRICT;
CREATE INDEX idx_controller_instances_live
    ON controller_instances(lease_expires_at_ms)
    WHERE fenced_at_ms IS NULL AND stopped_at_ms IS NULL;

CREATE TABLE issues (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    parent_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    identifier TEXT UNIQUE,
    title TEXT NOT NULL,
    title_norm TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'todo' CHECK (
        status IN ('backlog', 'todo', 'in_progress', 'in_review', 'blocked', 'done', 'cancelled')
    ),
    status_version INTEGER NOT NULL DEFAULT 0 CHECK (status_version >= 0),
    priority_rank INTEGER NOT NULL DEFAULT 2 CHECK (priority_rank BETWEEN 0 AND 4),
    origin_kind TEXT NOT NULL DEFAULT 'manual',
    origin_id TEXT,
    origin_fingerprint TEXT NOT NULL DEFAULT 'default',
    created_by_user_id TEXT,
    created_by_agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    assignee_agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    assignee_user_id TEXT,
    checkout_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    execution_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    execution_locked_at_ms INTEGER,
    claim_epoch INTEGER NOT NULL DEFAULT 0 CHECK (claim_epoch >= 0),
    claim_lease_expires_at_ms INTEGER,
    execution_policy_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    execution_state_jsonb BLOB,
    unblock_descriptor_jsonb BLOB,
    blocked_transition_at_ms INTEGER,
    started_at_ms INTEGER,
    completed_at_ms INTEGER,
    cancelled_at_ms INTEGER,
    hidden_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_issues_factory_status ON issues(factory_id, status, updated_at_ms DESC);
CREATE INDEX idx_issues_assignee_status ON issues(factory_id, assignee_agent_id, status)
    WHERE assignee_agent_id IS NOT NULL;
CREATE INDEX idx_issues_execution_run ON issues(factory_id, execution_run_id)
    WHERE execution_run_id IS NOT NULL;
CREATE INDEX idx_issues_checkout_run ON issues(factory_id, checkout_run_id)
    WHERE checkout_run_id IS NOT NULL;
CREATE INDEX idx_issues_ready_pool ON issues(factory_id, priority_rank, created_at_ms)
    WHERE status = 'todo' AND assignee_agent_id IS NULL AND assignee_user_id IS NULL AND hidden_at_ms IS NULL;
CREATE UNIQUE INDEX uq_issues_active_watchdog ON issues(factory_id, origin_kind, origin_id)
    WHERE origin_kind IN ('task_watchdog', 'stale_active_run_evaluation', 'stranded_issue_recovery')
      AND origin_id IS NOT NULL AND hidden_at_ms IS NULL AND status NOT IN ('done', 'cancelled');

CREATE TABLE blueprint_runs (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    definition_id TEXT,
    blueprint_name TEXT NOT NULL,
    blueprint_version TEXT NOT NULL,
    blueprint_sha256 TEXT NOT NULL DEFAULT '',
    blueprint_snapshot_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    origin_dedup_key TEXT,
    forked_from_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE SET NULL,
    forked_from_checkpoint_id TEXT,
    superseded_by_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE SET NULL,
    control_epoch INTEGER NOT NULL DEFAULT 0 CHECK (control_epoch >= 0),
    total_visits INTEGER NOT NULL DEFAULT 0 CHECK (total_visits >= 0),
    status TEXT NOT NULL DEFAULT 'queued' CHECK (
        status IN (
            'queued', 'running', 'paused', 'waiting_human', 'waiting_gate', 'succeeded', 'failed', 'cancelled'
        )
    ),
    current_stage_key TEXT,
    dag_state_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    finished_at_ms INTEGER
) STRICT;
CREATE INDEX idx_blueprint_runs_active ON blueprint_runs(factory_id, status, updated_at_ms DESC)
    WHERE status IN ('queued', 'running', 'paused', 'waiting_human', 'waiting_gate');
CREATE INDEX idx_blueprint_runs_factory_created ON blueprint_runs(factory_id, created_at_ms DESC, id DESC);
CREATE UNIQUE INDEX uq_blueprint_runs_dedup ON blueprint_runs(factory_id, blueprint_name, origin_dedup_key)
    WHERE origin_dedup_key IS NOT NULL;

CREATE TABLE stage_runs (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_key TEXT NOT NULL DEFAULT 'default',
    ordinal INTEGER NOT NULL DEFAULT 1 CHECK (ordinal >= 1),
    visit_num INTEGER NOT NULL DEFAULT 1 CHECK (visit_num >= 1),
    attempt_num INTEGER NOT NULL DEFAULT 1 CHECK (attempt_num >= 1),
    parent_stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE CASCADE,
    branch_index INTEGER,
    resumed_from_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    control_epoch INTEGER NOT NULL DEFAULT 0 CHECK (control_epoch >= 0),
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    wakeup_request_id TEXT REFERENCES agent_wakeup_requests(id) ON DELETE SET NULL,
    invocation_source TEXT NOT NULL DEFAULT 'on_demand',
    wake_reason TEXT,
    requested_by_user INTEGER NOT NULL DEFAULT 0 CHECK (requested_by_user IN (0, 1)),
    person_task INTEGER NOT NULL DEFAULT 0 CHECK (person_task IN (0, 1)),
    priority_rank INTEGER NOT NULL DEFAULT 2 CHECK (priority_rank BETWEEN 0 AND 4),
    readiness_rank INTEGER NOT NULL DEFAULT 0 CHECK (readiness_rank BETWEEN 0 AND 3),
    status TEXT NOT NULL DEFAULT 'queued' CHECK (
        status IN (
            'queued', 'scheduled_retry', 'running', 'waiting_gate', 'waiting_human',
            'pausing', 'succeeded', 'failed', 'timed_out', 'cancelled', 'interrupted'
        )
    ),
    outcome TEXT CHECK (outcome IS NULL OR outcome IN ('succeeded', 'partial_success', 'failed', 'cancelled')),
    stop_reason TEXT CHECK (
        stop_reason IS NULL OR stop_reason IN (
            'completed', 'token_capped', 'turn_capped', 'loop_capped',
            'budget_capped', 'timeout', 'user_cancelled', 'emergency_stop'
        )
    ),
    execution_stage TEXT,
    retry_of_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    scheduled_retry_at_ms INTEGER,
    scheduled_retry_attempt INTEGER NOT NULL DEFAULT 0 CHECK (scheduled_retry_attempt >= 0),
    scheduled_retry_reason TEXT,
    workspace_isolation TEXT NOT NULL DEFAULT 'worktree' CHECK (
        workspace_isolation IN ('local_repo', 'readonly_shared', 'worktree', 'container', 'cloud', 'microvm')
    ),
    workspace_path TEXT,
    git_base_sha TEXT,
    git_commit_sha TEXT,
    openhands_conversation_id TEXT,
    last_durable_seq INTEGER NOT NULL DEFAULT -1,
    controller_boot_id TEXT,
    controller_lease_expires_at_ms INTEGER,
    process_pid INTEGER,
    process_group_id INTEGER,
    process_started_at_ms INTEGER,
    process_host_hash TEXT,
    sandbox_id TEXT,
    cost_accounting_pending INTEGER NOT NULL DEFAULT 0 CHECK (cost_accounting_pending IN (0, 1)),
    cost_accounted_at_ms INTEGER,
    log_store TEXT NOT NULL DEFAULT 'local_ndjson',
    log_ref TEXT,
    log_bytes INTEGER NOT NULL DEFAULT 0 CHECK (log_bytes >= 0),
    log_sha256 TEXT,
    last_output_at_ms INTEGER,
    last_output_seq INTEGER NOT NULL DEFAULT 0 CHECK (last_output_seq >= 0),
    last_output_stream TEXT CHECK (last_output_stream IS NULL OR last_output_stream IN ('stdout', 'stderr', 'system')),
    last_output_bytes INTEGER NOT NULL DEFAULT 0 CHECK (last_output_bytes >= 0),
    session_id_before TEXT,
    session_id_after TEXT,
    context_snapshot_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    result_jsonb BLOB,
    error_code TEXT,
    error_message TEXT,
    exit_code INTEGER,
    started_at_ms INTEGER,
    finished_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;

CREATE INDEX idx_stage_runs_agent_running ON stage_runs(factory_id, agent_id)
    WHERE status IN ('running', 'pausing');
CREATE INDEX idx_stage_runs_queued_dispatch ON stage_runs(factory_id, agent_id, priority_rank, created_at_ms, id)
    WHERE status = 'queued';
CREATE INDEX idx_stage_runs_retry_due ON stage_runs(scheduled_retry_at_ms, id)
    WHERE status = 'scheduled_retry' AND scheduled_retry_at_ms IS NOT NULL;
CREATE INDEX idx_stage_runs_issue_live ON stage_runs(factory_id, issue_id, status)
    WHERE issue_id IS NOT NULL AND status IN (
        'queued', 'running', 'pausing', 'scheduled_retry', 'waiting_gate', 'waiting_human'
    );
CREATE INDEX idx_stage_runs_issue_history ON stage_runs(factory_id, issue_id, created_at_ms DESC, id DESC)
    WHERE issue_id IS NOT NULL;
CREATE INDEX idx_stage_runs_silence_scan ON stage_runs(factory_id, last_output_at_ms)
    WHERE status = 'running';
CREATE INDEX idx_stage_runs_controller_lease ON stage_runs(controller_boot_id, controller_lease_expires_at_ms)
    WHERE status IN ('running', 'pausing') AND controller_boot_id IS NOT NULL;
CREATE INDEX idx_stage_runs_brake_window ON stage_runs(factory_id, finished_at_ms DESC)
    WHERE finished_at_ms IS NOT NULL;
CREATE INDEX idx_stage_runs_cost_pending ON stage_runs(factory_id, updated_at_ms)
    WHERE cost_accounting_pending = 1;
CREATE INDEX idx_stage_runs_blueprint_ordinal ON stage_runs(blueprint_run_id, ordinal, id)
    WHERE blueprint_run_id IS NOT NULL;
CREATE INDEX idx_stage_runs_agent_started ON stage_runs(factory_id, agent_id, started_at_ms DESC, id DESC)
    WHERE started_at_ms IS NOT NULL;

CREATE TABLE agent_wakeup_requests (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    source TEXT NOT NULL,
    trigger_detail TEXT,
    reason TEXT,
    status TEXT NOT NULL DEFAULT 'queued' CHECK (
        status IN (
            'queued', 'deferred_issue_execution', 'claimed', 'coalesced',
            'completed', 'failed', 'cancelled', 'skipped', 'timed_out'
        )
    ),
    coalesced_count INTEGER NOT NULL DEFAULT 0 CHECK (coalesced_count >= 0),
    coalesced_into_wakeup_id TEXT REFERENCES agent_wakeup_requests(id) ON DELETE SET NULL,
    requested_by_actor_type TEXT CHECK (
        requested_by_actor_type IS NULL OR requested_by_actor_type IN ('user', 'agent', 'system')
    ),
    requested_by_actor_id TEXT,
    idempotency_key TEXT,
    run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    payload_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    error_message TEXT,
    requested_at_ms INTEGER NOT NULL,
    claimed_at_ms INTEGER,
    finished_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_wakeups_active_issue ON agent_wakeup_requests(factory_id, issue_id, status, requested_at_ms)
    WHERE status IN ('queued', 'deferred_issue_execution', 'claimed');
CREATE INDEX idx_wakeups_agent_active ON agent_wakeup_requests(factory_id, agent_id, status, requested_at_ms)
    WHERE status IN ('queued', 'deferred_issue_execution', 'claimed');
CREATE UNIQUE INDEX uq_wakeups_task_retry ON agent_wakeup_requests(factory_id, idempotency_key)
    WHERE idempotency_key LIKE 'task-retry:%';
CREATE UNIQUE INDEX uq_wakeups_interaction_delivery ON agent_wakeup_requests(factory_id, idempotency_key)
    WHERE (idempotency_key LIKE 'question-response:%' OR idempotency_key LIKE 'interaction:%')
      AND status NOT IN ('skipped', 'failed', 'cancelled');
CREATE UNIQUE INDEX uq_wakeups_timer_due ON agent_wakeup_requests(factory_id, idempotency_key)
    WHERE idempotency_key LIKE 'issue-timer:%' AND reason = 'issue_timer_due' AND status <> 'skipped';
CREATE UNIQUE INDEX uq_wakeups_blocker_stalled ON agent_wakeup_requests(factory_id, idempotency_key)
    WHERE idempotency_key LIKE 'issue_blocker_stalled:%'
      AND status IN ('queued', 'deferred_issue_execution', 'claimed', 'coalesced', 'completed');
CREATE UNIQUE INDEX uq_wakeups_tree_hold_resume ON agent_wakeup_requests(factory_id, idempotency_key)
    WHERE idempotency_key LIKE 'tree-hold-resume:%' AND status <> 'skipped';

CREATE TABLE agent_task_sessions (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    adapter_type TEXT NOT NULL,
    task_key TEXT NOT NULL,
    config_fingerprint TEXT NOT NULL,
    credential_identity TEXT,
    session_display_id TEXT,
    session_params_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    last_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    last_error TEXT,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    UNIQUE (factory_id, agent_id, adapter_type, task_key)
) STRICT;

CREATE TABLE budget_policies (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    scope_type TEXT NOT NULL CHECK (scope_type IN ('factory', 'project', 'agent')),
    scope_id TEXT NOT NULL,
    window_kind TEXT NOT NULL CHECK (window_kind IN ('calendar_month_utc', 'rolling_24h', 'lifetime')),
    weighted_tokens_limit INTEGER NOT NULL DEFAULT 0 CHECK (weighted_tokens_limit >= 0),
    turns_limit INTEGER NOT NULL DEFAULT 0 CHECK (turns_limit >= 0),
    default_reserve_weighted_tokens INTEGER NOT NULL DEFAULT 0 CHECK (default_reserve_weighted_tokens >= 0),
    default_reserve_turns INTEGER NOT NULL DEFAULT 1 CHECK (default_reserve_turns >= 0),
    display_usd_budget_micro_cents INTEGER NOT NULL DEFAULT 0 CHECK (display_usd_budget_micro_cents >= 0),
    warn_percent INTEGER NOT NULL DEFAULT 80 CHECK (warn_percent BETWEEN 1 AND 99),
    hard_stop_enabled INTEGER NOT NULL DEFAULT 1 CHECK (hard_stop_enabled IN (0, 1)),
    notify_enabled INTEGER NOT NULL DEFAULT 1 CHECK (notify_enabled IN (0, 1)),
    is_active INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    UNIQUE (factory_id, scope_type, scope_id, window_kind)
) STRICT;
CREATE INDEX idx_budget_policies_active ON budget_policies(factory_id, scope_type, scope_id) WHERE is_active = 1;

CREATE TABLE budget_reservations (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    weighted_tokens_held INTEGER NOT NULL DEFAULT 0 CHECK (weighted_tokens_held >= 0),
    turns_held INTEGER NOT NULL DEFAULT 1 CHECK (turns_held >= 0),
    settled_weighted_tokens INTEGER CHECK (settled_weighted_tokens IS NULL OR settled_weighted_tokens >= 0),
    settled_turns INTEGER CHECK (settled_turns IS NULL OR settled_turns >= 0),
    display_cost_micro_cents INTEGER NOT NULL DEFAULT 0 CHECK (display_cost_micro_cents >= 0),
    state TEXT NOT NULL DEFAULT 'held' CHECK (state IN ('held', 'settled', 'released')),
    provider_started_at_ms INTEGER,
    settled_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    UNIQUE (factory_id, run_id)
) STRICT;
CREATE INDEX idx_budget_reservations_held ON budget_reservations(factory_id, agent_id, project_id)
    WHERE state = 'held';

CREATE TABLE cost_events (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    idempotency_key TEXT,
    provider TEXT NOT NULL,
    model TEXT NOT NULL,
    cost_status TEXT NOT NULL DEFAULT 'unpriced' CHECK (cost_status IN ('exact', 'estimated', 'unpriced')),
    input_tokens INTEGER NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    cached_input_tokens INTEGER NOT NULL DEFAULT 0 CHECK (cached_input_tokens >= 0),
    output_tokens INTEGER NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    weighted_tokens INTEGER NOT NULL DEFAULT 0 CHECK (weighted_tokens >= 0),
    turns_delta INTEGER NOT NULL DEFAULT 0 CHECK (turns_delta >= 0),
    cost_micro_cents INTEGER NOT NULL DEFAULT 0 CHECK (cost_micro_cents >= 0),
    occurred_at_ms INTEGER NOT NULL,
    created_at_ms INTEGER NOT NULL
) STRICT;
CREATE UNIQUE INDEX uq_cost_events_idempotency ON cost_events(factory_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;
CREATE INDEX idx_cost_events_factory_time ON cost_events(factory_id, occurred_at_ms);
CREATE INDEX idx_cost_events_agent_time ON cost_events(factory_id, agent_id, occurred_at_ms)
    WHERE agent_id IS NOT NULL;
CREATE INDEX idx_cost_events_project_time ON cost_events(factory_id, project_id, occurred_at_ms)
    WHERE project_id IS NOT NULL;
CREATE INDEX idx_cost_events_run ON cost_events(factory_id, stage_run_id) WHERE stage_run_id IS NOT NULL;

CREATE TABLE approvals (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE CASCADE,
    gate_name TEXT,
    type TEXT NOT NULL CHECK (
        type IN (
            'budget_override_required', 'blueprint_human_gate',
            'tool_confirmation', 'high_risk_action', 'deploy_gate'
        )
    ),
    risk_level TEXT NOT NULL DEFAULT 'L3' CHECK (risk_level IN ('L1', 'L2', 'L3')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'expired')),
    required_quorum INTEGER NOT NULL DEFAULT 1 CHECK (required_quorum >= 1),
    records_jsonb BLOB NOT NULL DEFAULT (jsonb('[]')),
    default_choice TEXT,
    on_timeout TEXT CHECK (on_timeout IS NULL OR on_timeout IN ('fail', 'default_choice', 'escalate')),
    expires_at_ms INTEGER,
    payload_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    decision_channel TEXT CHECK (decision_channel IS NULL OR decision_channel IN ('desktop', 'feishu', 'bot')),
    decision_note TEXT,
    decided_by_user_id TEXT,
    decided_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    CHECK (risk_level <> 'L3' OR decision_channel IS NULL OR decision_channel <> 'bot')
) STRICT;
CREATE INDEX idx_approvals_pending ON approvals(factory_id, type, created_at_ms) WHERE status = 'pending';
CREATE INDEX idx_approvals_factory_created ON approvals(factory_id, created_at_ms DESC, id DESC);
CREATE INDEX idx_approvals_blueprint_pending ON approvals(blueprint_run_id)
    WHERE blueprint_run_id IS NOT NULL AND status = 'pending';

CREATE TRIGGER trg_approvals_no_bot_l3_insert
BEFORE INSERT ON approvals
WHEN NEW.risk_level = 'L3' AND NEW.decision_channel = 'bot'
BEGIN
    SELECT RAISE(ABORT, 'L3 approvals cannot be decided via bot channel');
END;

CREATE TRIGGER trg_approvals_no_bot_l3_update
BEFORE UPDATE ON approvals
WHEN NEW.risk_level = 'L3' AND NEW.decision_channel = 'bot'
BEGIN
    SELECT RAISE(ABORT, 'L3 approvals cannot be decided via bot channel');
END;

CREATE TABLE budget_incidents (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    policy_id TEXT NOT NULL REFERENCES budget_policies(id) ON DELETE CASCADE,
    scope_type TEXT NOT NULL,
    scope_id TEXT NOT NULL,
    metric TEXT NOT NULL DEFAULT 'weighted_tokens' CHECK (metric IN ('weighted_tokens', 'turns')),
    window_start_ms INTEGER NOT NULL,
    window_end_ms INTEGER NOT NULL,
    threshold_type TEXT NOT NULL CHECK (threshold_type IN ('soft', 'hard')),
    amount_limit INTEGER NOT NULL CHECK (amount_limit >= 0),
    amount_observed INTEGER NOT NULL CHECK (amount_observed >= 0),
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved', 'dismissed')),
    approval_id TEXT REFERENCES approvals(id) ON DELETE SET NULL,
    resolved_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;
CREATE UNIQUE INDEX uq_budget_incidents_open
    ON budget_incidents(policy_id, metric, window_start_ms, threshold_type)
    WHERE status = 'open';
CREATE INDEX idx_budget_incidents_approval ON budget_incidents(approval_id)
    WHERE approval_id IS NOT NULL AND status = 'open';

CREATE TABLE budget_resume_claims (
    run_id TEXT PRIMARY KEY REFERENCES stage_runs(id) ON DELETE CASCADE,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    incident_id TEXT NOT NULL REFERENCES budget_incidents(id) ON DELETE CASCADE,
    actor_user_id TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'claimed', 'settled')),
    claimed_at_ms INTEGER,
    settled_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_budget_resume_claims_pending ON budget_resume_claims(factory_id, run_id)
    WHERE state = 'pending';

CREATE TABLE automatic_run_brakes (
    factory_id TEXT PRIMARY KEY REFERENCES factories(id) ON DELETE CASCADE,
    state TEXT NOT NULL DEFAULT 'closed' CHECK (state IN ('closed', 'open', 'half_open')),
    reason_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    state_changed_at_ms INTEGER NOT NULL,
    opened_at_ms INTEGER,
    next_probe_at_ms INTEGER,
    probe_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    probe_successes INTEGER NOT NULL DEFAULT 0 CHECK (probe_successes >= 0),
    release_window_started_at_ms INTEGER,
    release_window_starts INTEGER NOT NULL DEFAULT 0 CHECK (release_window_starts >= 0),
    next_creation_at_ms INTEGER,
    updated_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE watchdog_decisions (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    decision TEXT NOT NULL CHECK (decision IN ('continue_snooze', 'dismiss_false_positive', 'terminate')),
    snoozed_until_ms INTEGER,
    reason TEXT,
    actor_user_id TEXT,
    created_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_watchdog_decisions_run ON watchdog_decisions(factory_id, run_id, created_at_ms DESC);

CREATE TABLE activity_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    actor_type TEXT NOT NULL CHECK (actor_type IN ('user', 'agent', 'system')),
    actor_id TEXT NOT NULL,
    agent_id TEXT,
    run_id TEXT,
    action TEXT NOT NULL,
    entity_type TEXT NOT NULL,
    entity_id TEXT NOT NULL,
    details_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    created_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_activity_log_entity ON activity_log(factory_id, entity_type, entity_id, created_at_ms DESC);
CREATE INDEX idx_activity_log_run ON activity_log(factory_id, run_id) WHERE run_id IS NOT NULL;

CREATE TABLE blueprint_definitions (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    schema_version TEXT NOT NULL,
    content_sha256 TEXT NOT NULL,
    compiled_ir_jsonb BLOB NOT NULL,
    created_at_ms INTEGER NOT NULL,
    UNIQUE (factory_id, name, content_sha256)
) STRICT;

CREATE TABLE stage_checkpoints (
    id TEXT PRIMARY KEY,
    blueprint_run_id TEXT NOT NULL REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    next_stage_key TEXT,
    outcome TEXT NOT NULL CHECK (outcome IN ('succeeded', 'partial_success', 'failed', 'cancelled')),
    output_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    context_snapshot_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    git_commit_sha TEXT,
    diff_blob_sha256 TEXT,
    failure_signatures_jsonb BLOB NOT NULL DEFAULT (jsonb('[]')),
    cost_micro_cents INTEGER NOT NULL DEFAULT 0 CHECK (cost_micro_cents >= 0),
    created_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_stage_checkpoints_run ON stage_checkpoints(blueprint_run_id, created_at_ms);
CREATE INDEX idx_stage_checkpoints_stage ON stage_checkpoints(blueprint_run_id, stage_run_id, created_at_ms DESC, id DESC);

CREATE TABLE effect_ledger (
    blueprint_run_id TEXT NOT NULL REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    attempt_num INTEGER NOT NULL CHECK (attempt_num >= 1),
    effect_kind TEXT NOT NULL,
    result_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (blueprint_run_id, stage_run_id, attempt_num, effect_kind)
) STRICT, WITHOUT ROWID;

CREATE TABLE event_claims (
    scope TEXT NOT NULL,
    claim_key TEXT NOT NULL,
    claimed_at_ms INTEGER NOT NULL,
    expires_at_ms INTEGER NOT NULL,
    PRIMARY KEY (scope, claim_key)
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_event_claims_expiry ON event_claims(expires_at_ms);

CREATE TABLE pr_watches (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE SET NULL,
    repo TEXT NOT NULL,
    pr_number INTEGER NOT NULL CHECK (pr_number > 0),
    head_sha TEXT NOT NULL,
    attention_key TEXT,
    consecutive_fix_pushes INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_fix_pushes >= 0),
    retries_for_head INTEGER NOT NULL DEFAULT 0 CHECK (retries_for_head >= 0),
    auto_review_spend_micro_cents INTEGER NOT NULL DEFAULT 0 CHECK (auto_review_spend_micro_cents >= 0),
    first_seen_at_ms INTEGER NOT NULL,
    last_checked_at_ms INTEGER NOT NULL,
    state_jsonb BLOB NOT NULL DEFAULT (jsonb('{}')),
    UNIQUE (factory_id, repo, pr_number)
) STRICT;

CREATE TABLE scorer_evaluations (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT NOT NULL REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    scorer_slug TEXT NOT NULL,
    label_value TEXT NOT NULL,
    score REAL NOT NULL CHECK (score >= 0.0 AND score <= 1.0),
    passed INTEGER NOT NULL CHECK (passed IN (0, 1)),
    rationale_blob_sha256 TEXT,
    created_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_scorer_evals_run ON scorer_evaluations(blueprint_run_id, scorer_slug);
