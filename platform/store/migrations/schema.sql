-- NeoWarp ADE consolidated SQLite schema (version 1).
-- Idempotent DDL for Chat, Bots, and Projects/Workspaces tables with PRAGMA foreign_keys = ON.

CREATE TABLE IF NOT EXISTS chat_sessions (
    id TEXT PRIMARY KEY,
    workspace_dir TEXT NOT NULL,
    provider_kind TEXT NOT NULL,
    provider_session_id TEXT NOT NULL DEFAULT '',
    adopted_native_id TEXT NOT NULL DEFAULT '',
    account_home TEXT NOT NULL DEFAULT '',
    runtime_fence INTEGER NOT NULL DEFAULT 0 CHECK (runtime_fence >= 0),
    claim_status TEXT NOT NULL DEFAULT 'idle' CHECK (
        claim_status IN ('idle', 'reserved', 'active', 'releasing', 'closed')
    ),
    owner_pid INTEGER NOT NULL DEFAULT 0 CHECK (owner_pid >= 0),
    owner_started_at INTEGER NOT NULL DEFAULT 0 CHECK (owner_started_at >= 0),
    lease_expires_at TEXT NOT NULL DEFAULT '',
    forked_from_session_id TEXT,
    forked_through_item_id TEXT NOT NULL DEFAULT '',
    provider_handoff_json TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    closed_at TEXT,
    workspace_id TEXT NOT NULL DEFAULT '',
    env_id TEXT NOT NULL DEFAULT 'local'
);

CREATE INDEX IF NOT EXISTS idx_chat_sessions_workspace_updated
    ON chat_sessions (workspace_dir, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_chat_sessions_open_updated
    ON chat_sessions (closed_at, updated_at DESC, id);
CREATE INDEX IF NOT EXISTS idx_chat_sessions_workspace_id
    ON chat_sessions (workspace_id, updated_at DESC)
    WHERE workspace_id <> '';
CREATE INDEX IF NOT EXISTS idx_chat_sessions_adopted_native
    ON chat_sessions (adopted_native_id)
    WHERE adopted_native_id <> '';
CREATE INDEX IF NOT EXISTS idx_chat_sessions_provider
    ON chat_sessions (provider_kind, provider_session_id)
    WHERE provider_session_id <> '';

CREATE TABLE IF NOT EXISTS chat_command_receipts (
    operation_id TEXT NOT NULL,
    caller_key TEXT NOT NULL,
    session_id TEXT NOT NULL,
    method TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('accepted', 'rejected')),
    result_json TEXT,
    rejection_json TEXT,
    accepted_at TEXT NOT NULL,
    PRIMARY KEY (operation_id, caller_key),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_chat_command_receipts_session
    ON chat_command_receipts (session_id);
CREATE INDEX IF NOT EXISTS idx_chat_command_receipts_target
    ON chat_command_receipts (session_id, method, fingerprint);

CREATE TABLE IF NOT EXISTS chat_state (
    session_id TEXT PRIMARY KEY,
    epoch TEXT NOT NULL DEFAULT '',
    last_sequence INTEGER NOT NULL DEFAULT 0 CHECK (last_sequence >= 0),
    retained_sequence INTEGER NOT NULL DEFAULT 0 CHECK (retained_sequence >= 0),
    highest_fence INTEGER NOT NULL DEFAULT 0 CHECK (highest_fence >= 0),
    context_boundary INTEGER NOT NULL DEFAULT 0 CHECK (context_boundary >= 0),
    queue_revision INTEGER NOT NULL DEFAULT 0 CHECK (queue_revision >= 0),
    queue_pause_json TEXT NOT NULL DEFAULT '',
    active_turn_item_id TEXT NOT NULL DEFAULT '',
    interaction_mode TEXT NOT NULL DEFAULT 'default' CHECK (
        interaction_mode IN ('default', 'plan')
    ),
    permission_mode TEXT NOT NULL DEFAULT 'ask' CHECK (
        permission_mode IN ('ask', 'accept-edits', 'auto', 'full-access', 'own')
    ),
    thread_goal_json TEXT NOT NULL DEFAULT '',
    context_usage_json TEXT NOT NULL DEFAULT '',
    last_activity_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_chat_state_active_epoch
    ON chat_state (session_id)
    WHERE epoch <> '';

CREATE TABLE IF NOT EXISTS chat_items (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    item_id TEXT NOT NULL,
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    sequence INTEGER NOT NULL CHECK (sequence >= 0),
    turn_item_id TEXT,
    kind TEXT NOT NULL CHECK (
        kind IN (
            'message',
            'tool-call',
            'diff',
            'approval',
            'question',
            'turn',
            'status',
            'bot-card'
        )
    ),
    role TEXT NOT NULL DEFAULT '',
    producer_agent_id TEXT,
    producer_parent_ref TEXT,
    lifecycle_state TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL,
    output_blob BLOB,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch, item_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_chat_items_ordinal
    ON chat_items (session_id, epoch, ordinal);
CREATE INDEX IF NOT EXISTS idx_chat_items_sequence_item
    ON chat_items (session_id, epoch, sequence, ordinal, item_id);
CREATE INDEX IF NOT EXISTS idx_chat_items_user_outline
    ON chat_items (session_id, epoch, sequence, ordinal, item_id)
    WHERE kind = 'message' AND role = 'user';
CREATE INDEX IF NOT EXISTS idx_chat_items_turn_latest
    ON chat_items (session_id, epoch, sequence DESC, ordinal DESC, item_id DESC)
    WHERE kind = 'turn';
CREATE INDEX IF NOT EXISTS idx_chat_items_active_lifecycle
    ON chat_items (session_id, epoch)
    WHERE lifecycle_state IN ('running', 'pending');
CREATE INDEX IF NOT EXISTS idx_chat_items_turn
    ON chat_items (session_id, epoch, turn_item_id, ordinal)
    WHERE turn_item_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_chat_items_pending_prompts
    ON chat_items (session_id, epoch, sequence, ordinal)
    WHERE kind IN ('approval', 'question') AND lifecycle_state = 'pending';
CREATE INDEX IF NOT EXISTS idx_chat_items_producer_agent
    ON chat_items (session_id, epoch, producer_agent_id)
    WHERE producer_agent_id IS NOT NULL AND producer_agent_id <> '';
CREATE INDEX IF NOT EXISTS idx_chat_items_producer_parent
    ON chat_items (session_id, epoch, producer_parent_ref, ordinal)
    WHERE producer_parent_ref IS NOT NULL;

CREATE TABLE IF NOT EXISTS chat_text_tail (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    item_id TEXT NOT NULL,
    seq INTEGER NOT NULL CHECK (seq >= 0),
    delta_text TEXT NOT NULL,
    saved_chars INTEGER NOT NULL DEFAULT 0 CHECK (saved_chars >= 0),
    folded_chars INTEGER NOT NULL DEFAULT 0 CHECK (folded_chars >= 0),
    saved_hash TEXT NOT NULL DEFAULT '',
    skeleton TEXT NOT NULL DEFAULT '',
    turn_item_id TEXT,
    PRIMARY KEY (session_id, epoch, item_id, seq),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_chat_text_tail_turn
    ON chat_text_tail (session_id, epoch, turn_item_id, item_id)
    WHERE turn_item_id IS NOT NULL;

CREATE TRIGGER IF NOT EXISTS trg_chat_text_tail_rewritten
AFTER UPDATE OF payload_json ON chat_items
BEGIN
    DELETE FROM chat_text_tail
    WHERE session_id = OLD.session_id
      AND epoch = OLD.epoch
      AND item_id = OLD.item_id;
END;

CREATE TRIGGER IF NOT EXISTS trg_chat_text_tail_removed
AFTER DELETE ON chat_items
BEGIN
    DELETE FROM chat_text_tail
    WHERE session_id = OLD.session_id
      AND epoch = OLD.epoch
      AND item_id = OLD.item_id;
END;

CREATE TABLE IF NOT EXISTS chat_item_aliases (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    provider_item_id TEXT NOT NULL,
    item_id TEXT NOT NULL,
    echo_declared INTEGER NOT NULL DEFAULT 0 CHECK (echo_declared IN (0, 1)),
    echo_json TEXT,
    PRIMARY KEY (session_id, epoch, provider_item_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_chat_item_aliases_target
    ON chat_item_aliases (session_id, epoch, item_id);

CREATE TABLE IF NOT EXISTS chat_item_tombstones (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    item_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision >= 1),
    sequence INTEGER NOT NULL DEFAULT 0 CHECK (sequence >= 0),
    PRIMARY KEY (session_id, epoch, item_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_chat_item_tombstones_sequence
    ON chat_item_tombstones (session_id, epoch, sequence);

CREATE TABLE IF NOT EXISTS chat_outline_cache (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    source_sequence INTEGER NOT NULL CHECK (source_sequence >= 0),
    source_revision INTEGER NOT NULL CHECK (source_revision >= 0),
    budget_bytes INTEGER NOT NULL CHECK (budget_bytes >= 0),
    outline_json TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS chat_events (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    sequence INTEGER NOT NULL CHECK (sequence >= 0),
    changes_json TEXT NOT NULL,
    saved_at TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch, sequence),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_chat_events_saved_at
    ON chat_events (saved_at, session_id, epoch, sequence);

CREATE TABLE IF NOT EXISTS chat_submissions (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    message_id TEXT NOT NULL,
    attempt_seq INTEGER NOT NULL CHECK (attempt_seq >= 0),
    current INTEGER NOT NULL DEFAULT 1 CHECK (current IN (0, 1)),
    dispatch_state TEXT NOT NULL CHECK (
        dispatch_state IN ('pending', 'accepted', 'rejected', 'unknown')
    ),
    provider_item_id TEXT,
    queued_message_id TEXT,
    steer_turn_item_id TEXT,
    not_answered_reason TEXT,
    rejection_json TEXT,
    payload_json TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (session_id, epoch, message_id, attempt_seq),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_chat_submissions_current
    ON chat_submissions (session_id, epoch, message_id)
    WHERE current = 1;
CREATE INDEX IF NOT EXISTS idx_chat_submissions_unsettled
    ON chat_submissions (session_id, epoch, message_id)
    WHERE current = 1 AND dispatch_state IN ('pending', 'unknown');
CREATE INDEX IF NOT EXISTS idx_chat_submissions_steer
    ON chat_submissions (session_id, epoch, steer_turn_item_id)
    WHERE current = 1 AND steer_turn_item_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_chat_submissions_provider_item
    ON chat_submissions (session_id, epoch, provider_item_id)
    WHERE current = 1 AND provider_item_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS chat_queue_cards (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    message_id TEXT NOT NULL,
    position REAL NOT NULL,
    state TEXT NOT NULL CHECK (
        state IN ('waiting', 'editing', 'dispatched', 'withdrawn')
    ),
    delivery_mode TEXT NOT NULL DEFAULT 'queue' CHECK (
        delivery_mode IN ('queue', 'steer')
    ),
    hold_reason TEXT,
    target_agent TEXT NOT NULL DEFAULT '',
    options_json TEXT NOT NULL DEFAULT '{}',
    payload_json TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch, message_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_chat_queue_cards_order
    ON chat_queue_cards (session_id, epoch, position, message_id)
    WHERE state IN ('waiting', 'editing');
CREATE INDEX IF NOT EXISTS idx_chat_queue_cards_position
    ON chat_queue_cards (session_id, epoch, position);

CREATE TABLE IF NOT EXISTS chat_queue_clear_members (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    message_id TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch, message_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS chat_edit_leases (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    caller_key TEXT NOT NULL,
    edit_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    card_fingerprint TEXT NOT NULL DEFAULT '',
    expires_at TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch, owner_id, caller_key, edit_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_chat_edit_leases_message
    ON chat_edit_leases (session_id, epoch, message_id);
CREATE INDEX IF NOT EXISTS idx_chat_edit_leases_expires
    ON chat_edit_leases (session_id, epoch, expires_at);

CREATE TABLE IF NOT EXISTS chat_attachment_claims (
    upload_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    claimed_at TEXT NOT NULL,
    PRIMARY KEY (upload_id, session_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_chat_attachment_claims_session
    ON chat_attachment_claims (session_id);

CREATE TABLE IF NOT EXISTS chat_attachment_sweeps (
    upload_id TEXT PRIMARY KEY,
    started_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS chat_rewind_checkpoints (
    session_id TEXT NOT NULL,
    item_id TEXT NOT NULL,
    checkpoint_ref TEXT NOT NULL,
    cwd TEXT NOT NULL,
    wsl_distro TEXT,
    git_common_dir TEXT,
    status TEXT NOT NULL CHECK (
        status IN ('capturing', 'ready', 'missing', 'error', 'stale', 'deleting')
    ),
    captured_at TEXT NOT NULL,
    PRIMARY KEY (session_id, item_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_chat_rewind_checkpoints_session_captured
    ON chat_rewind_checkpoints (session_id, captured_at DESC);
CREATE INDEX IF NOT EXISTS idx_chat_rewind_checkpoints_latest_ready
    ON chat_rewind_checkpoints (session_id, cwd, captured_at DESC)
    WHERE status = 'ready';
CREATE INDEX IF NOT EXISTS idx_chat_rewind_checkpoints_deleting
    ON chat_rewind_checkpoints (captured_at ASC)
    WHERE status = 'deleting';

CREATE TABLE IF NOT EXISTS chat_model_catalog (
    scope_key TEXT PRIMARY KEY,
    agent_kind TEXT NOT NULL,
    input_stamp TEXT NOT NULL,
    models_json TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('ready', 'unavailable', 'error')),
    retry_after TEXT,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_chat_model_catalog_agent_updated
    ON chat_model_catalog (agent_kind, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_chat_model_catalog_updated
    ON chat_model_catalog (updated_at ASC);

CREATE TABLE IF NOT EXISTS bots (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    agent TEXT NOT NULL,
    model TEXT NOT NULL DEFAULT '',
    effort TEXT NOT NULL DEFAULT '',
    permission_mode TEXT NOT NULL DEFAULT 'ask' CHECK (
        permission_mode IN ('ask', 'accept-edits', 'auto', 'full-access', 'own')
    ),
    folder TEXT NOT NULL,
    env_id TEXT NOT NULL DEFAULT '',
    working_dir TEXT NOT NULL DEFAULT '',
    runtime_env TEXT NOT NULL DEFAULT '',
    allow_worker_approvals INTEGER NOT NULL DEFAULT 0 CHECK (allow_worker_approvals IN (0, 1)),
    cli_home_overrides_json TEXT NOT NULL DEFAULT '{}',
    paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
    template_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    look_around_enabled INTEGER NOT NULL DEFAULT 0 CHECK (look_around_enabled IN (0, 1)),
    tidy_up_enabled INTEGER NOT NULL DEFAULT 0 CHECK (tidy_up_enabled IN (0, 1)),
    skill_learning_enabled INTEGER NOT NULL DEFAULT 0 CHECK (skill_learning_enabled IN (0, 1))
);

CREATE INDEX IF NOT EXISTS idx_bots_updated_at ON bots (updated_at DESC);

CREATE TABLE IF NOT EXISTS bot_sessions (
    bot_id TEXT NOT NULL,
    chat_session_id TEXT NOT NULL,
    is_home INTEGER NOT NULL DEFAULT 0 CHECK (is_home IN (0, 1)),
    kind TEXT NOT NULL DEFAULT 'chat' CHECK (
        kind IN ('home', 'chat', 'worker', 'automation', 'group')
    ),
    last_activity_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    PRIMARY KEY (bot_id, chat_session_id),
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE,
    FOREIGN KEY (chat_session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_bot_sessions_chat ON bot_sessions (chat_session_id);
CREATE INDEX IF NOT EXISTS idx_bot_sessions_bot_activity ON bot_sessions (bot_id, last_activity_at DESC);

CREATE TABLE IF NOT EXISTS bot_items (
    uid TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    number INTEGER NOT NULL UNIQUE CHECK (number >= 1),
    version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    done_means TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'in-progress' CHECK (
        status IN ('in-progress', 'needs-you', 'waiting', 'done', 'canceled')
    ),
    urgency TEXT NOT NULL DEFAULT 'normal' CHECK (
        urgency IN ('normal', 'high', 'urgent')
    ),
    snoozed_until TEXT,
    canceled_by_owner INTEGER NOT NULL DEFAULT 0 CHECK (canceled_by_owner IN (0, 1)),
    wait_event_id INTEGER,
    question_event_id INTEGER,
    last_event_id INTEGER NOT NULL DEFAULT 0 CHECK (last_event_id >= 0),
    last_activity_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    closed_at TEXT,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_items_bot_status ON bot_items (bot_id, status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_bot_items_snoozed ON bot_items (snoozed_until) WHERE snoozed_until IS NOT NULL;

CREATE TABLE IF NOT EXISTS bot_item_counters (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    last_number INTEGER NOT NULL DEFAULT 0 CHECK (last_number >= 0)
);

INSERT OR IGNORE INTO bot_item_counters (id, last_number)
VALUES (1, COALESCE((SELECT MAX(number) FROM bot_items), 0));

CREATE TABLE IF NOT EXISTS bot_item_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    item_uid TEXT NOT NULL,
    kind TEXT NOT NULL,
    actor_json TEXT NOT NULL,
    data_json TEXT NOT NULL DEFAULT '{}',
    mail_state TEXT CHECK (mail_state IS NULL OR mail_state IN ('owed', 'sent')),
    action_id INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    FOREIGN KEY (item_uid) REFERENCES bot_items (uid) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_item_events_item ON bot_item_events (item_uid, id);
CREATE INDEX IF NOT EXISTS idx_bot_item_events_owed ON bot_item_events (mail_state, id) WHERE mail_state = 'owed';

CREATE TABLE IF NOT EXISTS bot_item_links (
    item_uid TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (
        kind IN ('worktree', 'pr', 'file', 'url', 'schedule', 'worker')
    ),
    ref TEXT NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    added_event_id INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    PRIMARY KEY (item_uid, kind, ref),
    FOREIGN KEY (item_uid) REFERENCES bot_items (uid) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_item_links_ref ON bot_item_links (kind, ref);

CREATE TABLE IF NOT EXISTS bot_memory_history (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    version INTEGER NOT NULL CHECK (version >= 1),
    author_kind TEXT NOT NULL CHECK (
        author_kind IN ('owner', 'bot', 'tidy-up', 'undo', 'forget', 'kept')
    ),
    author_json TEXT NOT NULL DEFAULT '{}',
    change_json TEXT NOT NULL,
    undoable INTEGER NOT NULL DEFAULT 1 CHECK (undoable IN (0, 1)),
    undone_by_id TEXT,
    created_at TEXT NOT NULL,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_memory_history_bot_ver ON bot_memory_history (bot_id, version DESC);

CREATE TABLE IF NOT EXISTS bot_skill_proposals (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    skill_name TEXT NOT NULL,
    summary TEXT NOT NULL,
    content_md TEXT NOT NULL,
    evidence_json TEXT NOT NULL DEFAULT '[]',
    status TEXT NOT NULL DEFAULT 'pending' CHECK (
        status IN ('pending', 'approved', 'rejected', 'applied')
    ),
    item_uid TEXT,
    created_at TEXT NOT NULL,
    decided_at TEXT,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE,
    FOREIGN KEY (item_uid) REFERENCES bot_items (uid) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_bot_skill_proposals_bot_status
    ON bot_skill_proposals (bot_id, status, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_bot_skill_proposals_pending
    ON bot_skill_proposals (bot_id, skill_name)
    WHERE status = 'pending';

CREATE TABLE IF NOT EXISTS bot_orchestration_runs (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    objective TEXT NOT NULL,
    coordinator_session_id TEXT,
    consumer_generation INTEGER NOT NULL DEFAULT 0 CHECK (consumer_generation >= 0),
    status TEXT NOT NULL DEFAULT 'active' CHECK (
        status IN ('active', 'completed', 'canceled', 'failed')
    ),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE,
    FOREIGN KEY (coordinator_session_id) REFERENCES chat_sessions (id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_bot_orch_runs_bot_status ON bot_orchestration_runs (bot_id, status);

CREATE TABLE IF NOT EXISTS bot_orchestration_messages (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    run_id TEXT NOT NULL,
    from_handle TEXT NOT NULL,
    to_handle TEXT NOT NULL,
    subject TEXT NOT NULL,
    body TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL DEFAULT 'status' CHECK (
        type IN (
            'status', 'dispatch', 'worker_done', 'merge_ready',
            'escalation', 'handoff', 'decision_gate', 'question', 'heartbeat'
        )
    ),
    priority TEXT NOT NULL DEFAULT 'normal' CHECK (
        priority IN ('normal', 'high', 'urgent')
    ),
    thread_id TEXT,
    payload_json TEXT NOT NULL DEFAULT '{}',
    read INTEGER NOT NULL DEFAULT 0 CHECK (read IN (0, 1)),
    created_at TEXT NOT NULL,
    delivered_at TEXT,
    FOREIGN KEY (run_id) REFERENCES bot_orchestration_runs (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_orch_messages_inbox
    ON bot_orchestration_messages (to_handle, read, sequence);
CREATE INDEX IF NOT EXISTS idx_bot_orch_messages_run
    ON bot_orchestration_messages (run_id, sequence);

CREATE TABLE IF NOT EXISTS bot_orchestration_deliveries (
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL,
    mailbox_handle TEXT NOT NULL,
    consumer_generation INTEGER NOT NULL CHECK (consumer_generation >= 0),
    message_ids_json TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'outstanding' CHECK (
        status IN ('outstanding', 'acknowledged', 'fenced')
    ),
    created_at TEXT NOT NULL,
    acknowledged_at TEXT,
    FOREIGN KEY (run_id) REFERENCES bot_orchestration_runs (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_orch_deliveries_run ON bot_orchestration_deliveries (run_id, created_at);

CREATE TABLE IF NOT EXISTS bot_orchestration_receipts (
    caller_fingerprint TEXT NOT NULL,
    request_id TEXT NOT NULL,
    method TEXT NOT NULL,
    payload_hash TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'completed')),
    receipt_json TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (caller_fingerprint, request_id)
);

CREATE TABLE IF NOT EXISTS bot_worker_dispatches (
    dispatch_id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL,
    bot_id TEXT NOT NULL,
    item_uid TEXT,
    chat_session_id TEXT,
    worktree_id TEXT NOT NULL DEFAULT '',
    agent TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'starting' CHECK (
        state IN (
            'starting', 'ready', 'start_unknown', 'failed', 'succeeded',
            'stopping', 'stop_unknown', 'stopped', 'abandoned'
        )
    ),
    auto_release_at TEXT,
    keep_open INTEGER NOT NULL DEFAULT 0 CHECK (keep_open IN (0, 1)),
    start_options_json TEXT NOT NULL DEFAULT '{}',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (run_id) REFERENCES bot_orchestration_runs (id) ON DELETE CASCADE,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE,
    FOREIGN KEY (item_uid) REFERENCES bot_items (uid) ON DELETE SET NULL,
    FOREIGN KEY (chat_session_id) REFERENCES chat_sessions (id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_bot_worker_dispatches_bot_state
    ON bot_worker_dispatches (bot_id, state);
CREATE INDEX IF NOT EXISTS idx_bot_worker_dispatches_autorelease
    ON bot_worker_dispatches (auto_release_at)
    WHERE auto_release_at IS NOT NULL AND keep_open = 0;

CREATE TABLE IF NOT EXISTS bot_worker_archives (
    dispatch_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (
        kind IN ('transcript_pin', 'terminal_tail', 'structured_journal')
    ),
    content TEXT NOT NULL,
    created_at TEXT NOT NULL,
    FOREIGN KEY (dispatch_id) REFERENCES bot_worker_dispatches (dispatch_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS bot_groups (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    member_bot_ids_json TEXT NOT NULL DEFAULT '[]',
    topic TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS bot_group_messages (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    group_id TEXT NOT NULL,
    thread_id TEXT NOT NULL DEFAULT '',
    sender_kind TEXT NOT NULL CHECK (sender_kind IN ('owner', 'bot', 'system')),
    sender_id TEXT NOT NULL,
    body TEXT NOT NULL,
    mentions_json TEXT NOT NULL DEFAULT '[]',
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    FOREIGN KEY (group_id) REFERENCES bot_groups (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_group_messages_room ON bot_group_messages (group_id, thread_id, sequence);

CREATE TABLE IF NOT EXISTS bot_group_operations (
    operation_id TEXT PRIMARY KEY,
    group_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    FOREIGN KEY (group_id) REFERENCES bot_groups (id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS bot_group_pending (
    operation_id TEXT PRIMARY KEY,
    group_id TEXT NOT NULL,
    bot_id TEXT NOT NULL,
    context_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    FOREIGN KEY (group_id) REFERENCES bot_groups (id) ON DELETE CASCADE,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_group_pending_group ON bot_group_pending (group_id, created_at);

CREATE TABLE IF NOT EXISTS bot_schedules (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    item_uid TEXT,
    name TEXT NOT NULL,
    schedule_expr TEXT NOT NULL,
    prompt TEXT NOT NULL,
    precheck_cmd TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    paused_reason TEXT NOT NULL DEFAULT '',
    consecutive_failures INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    once_expires_at TEXT,
    next_run_at TEXT,
    last_run_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE,
    FOREIGN KEY (item_uid) REFERENCES bot_items (uid) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_bot_schedules_due ON bot_schedules (enabled, next_run_at) WHERE enabled = 1;

CREATE TABLE IF NOT EXISTS bot_pr_watches (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL,
    item_uid TEXT,
    repo_slug TEXT NOT NULL,
    pr_number INTEGER NOT NULL CHECK (pr_number >= 1),
    dispatch_id TEXT,
    status TEXT NOT NULL DEFAULT 'watching' CHECK (
        status IN ('watching', 'paused', 'completed', 'canceled')
    ),
    ci_rounds INTEGER NOT NULL DEFAULT 0 CHECK (ci_rounds >= 0),
    comment_count INTEGER NOT NULL DEFAULT 0 CHECK (comment_count >= 0),
    human_takeover INTEGER NOT NULL DEFAULT 0 CHECK (human_takeover IN (0, 1)),
    last_head_sha TEXT NOT NULL DEFAULT '',
    awaiting_push INTEGER NOT NULL DEFAULT 0 CHECK (awaiting_push IN (0, 1)),
    draft INTEGER CHECK (draft IS NULL OR draft IN (0, 1)),
    paused_reason TEXT NOT NULL DEFAULT '',
    human_at TEXT NOT NULL DEFAULT '',
    last_event_at TEXT NOT NULL DEFAULT '',
    expires_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE,
    FOREIGN KEY (item_uid) REFERENCES bot_items (uid) ON DELETE SET NULL,
    FOREIGN KEY (dispatch_id) REFERENCES bot_worker_dispatches (dispatch_id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_bot_pr_watches_active ON bot_pr_watches (bot_id, status);

CREATE TABLE IF NOT EXISTS bot_audit_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    bot_id TEXT,
    session_id TEXT NOT NULL DEFAULT '',
    initiator_kind TEXT NOT NULL CHECK (
        initiator_kind IN ('person', 'schedule', 'event', 'handoff', 'look_around', 'memory_tidy')
    ),
    action TEXT NOT NULL,
    risk_level TEXT NOT NULL DEFAULT '',
    decision TEXT NOT NULL,
    detail_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_bot_audit_events_bot_created ON bot_audit_events (bot_id, created_at DESC);

CREATE TABLE IF NOT EXISTS runtime_environments (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('local', 'wsl', 'ssh')),
    label TEXT NOT NULL,
    wsl_distro TEXT NOT NULL DEFAULT '',
    ssh_config_json TEXT NOT NULL DEFAULT '',
    auto_discovered INTEGER NOT NULL DEFAULT 0 CHECK (auto_discovered IN (0, 1)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS projects (
    id TEXT PRIMARY KEY,
    display_name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('git', 'folder')),
    icon_kind TEXT NOT NULL DEFAULT 'letters' CHECK (icon_kind IN ('letters', 'lucide', 'emoji', 'image')),
    icon_value TEXT NOT NULL DEFAULT '',
    badge_color TEXT NOT NULL DEFAULT '',
    manual_order INTEGER NOT NULL DEFAULT 0,
    hidden_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS project_host_setups (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    env_id TEXT NOT NULL,
    root_path TEXT NOT NULL,
    default_base_ref TEXT NOT NULL DEFAULT '',
    worktree_base_path TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (project_id, env_id),
    FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE,
    FOREIGN KEY (env_id) REFERENCES runtime_environments (id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS workspaces (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    host_setup_id TEXT NOT NULL,
    env_id TEXT NOT NULL,
    path TEXT NOT NULL,
    branch TEXT NOT NULL DEFAULT '',
    is_main INTEGER NOT NULL DEFAULT 0 CHECK (is_main IN (0, 1)),
    display_name TEXT NOT NULL DEFAULT '',
    pinned INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0, 1)),
    unread INTEGER NOT NULL DEFAULT 0 CHECK (unread IN (0, 1)),
    note TEXT NOT NULL DEFAULT '',
    last_activity_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    archived_at TEXT,
    FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE,
    FOREIGN KEY (host_setup_id) REFERENCES project_host_setups (id) ON DELETE CASCADE,
    FOREIGN KEY (env_id) REFERENCES runtime_environments (id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_workspaces_project_activity
    ON workspaces (project_id, archived_at, last_activity_at DESC);
CREATE INDEX IF NOT EXISTS idx_workspaces_env_path
    ON workspaces (env_id, path);

CREATE TABLE IF NOT EXISTS channel_surfaces (
    surface_id TEXT PRIMARY KEY,
    channel_id TEXT NOT NULL,
    source_kind TEXT NOT NULL DEFAULT 'board' CHECK (
        source_kind IN ('board', 'widget', 'custom')
    ),
    source_id TEXT NOT NULL,
    external_thread_id TEXT NOT NULL,
    external_ref_json TEXT NOT NULL DEFAULT '{}',
    title TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'running' CHECK (
        status IN ('running', 'ok', 'warn', 'error', 'paused')
    ),
    revision INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0),
    last_hash TEXT NOT NULL DEFAULT '',
    min_interval_ms INTEGER NOT NULL DEFAULT 3000 CHECK (min_interval_ms >= 0),
    paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
    last_pushed_at TEXT NOT NULL DEFAULT '',
    last_alert_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_channel_surfaces_channel
    ON channel_surfaces (channel_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_channel_surfaces_source
    ON channel_surfaces (source_kind, source_id);
CREATE INDEX IF NOT EXISTS idx_channel_surfaces_thread
    ON channel_surfaces (channel_id, external_thread_id);

CREATE TABLE IF NOT EXISTS channel_chat_bindings (
    channel_id TEXT NOT NULL,
    external_thread_id TEXT NOT NULL,
    chat_session_id TEXT NOT NULL DEFAULT '',
    workspace_id TEXT NOT NULL DEFAULT '',
    sender_id TEXT NOT NULL DEFAULT '',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (channel_id, external_thread_id)
);

CREATE INDEX IF NOT EXISTS idx_channel_chat_bindings_session
    ON channel_chat_bindings (chat_session_id)
    WHERE chat_session_id <> '';

CREATE TABLE IF NOT EXISTS channel_event_dedup (
    channel_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    kind TEXT NOT NULL DEFAULT 'message' CHECK (kind IN ('message', 'action')),
    received_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    PRIMARY KEY (channel_id, event_id)
);

CREATE INDEX IF NOT EXISTS idx_channel_event_dedup_expires
    ON channel_event_dedup (expires_at);
