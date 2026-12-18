-- NeoWarp Go Native Bots SQLite schema (migration v3).
-- Lazily opened only when Bots are enabled; all bot tables cascade cleanly from bots(id).

-- 1. bots: registered local bot identities, runtime defaults, and per-bot switches.
CREATE TABLE bots (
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
    allow_worker_approvals INTEGER NOT NULL DEFAULT 0 CHECK (allow_worker_approvals IN (0, 1)),
    cli_home_overrides_json TEXT NOT NULL DEFAULT '{}',
    paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
    template_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_bots_updated_at ON bots (updated_at DESC);

-- 2. bot_sessions: associates bots with chat_sessions (home chat, side chats, workers).
CREATE TABLE bot_sessions (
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

CREATE UNIQUE INDEX idx_bot_sessions_chat ON bot_sessions (chat_session_id);
CREATE INDEX idx_bot_sessions_bot_activity ON bot_sessions (bot_id, last_activity_at DESC);

-- 3. bot_items: monotonic work items with optimistic version locking and Needs-you state.
CREATE TABLE bot_items (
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

CREATE INDEX idx_bot_items_bot_status ON bot_items (bot_id, status, updated_at DESC);
CREATE INDEX idx_bot_items_snoozed ON bot_items (snoozed_until) WHERE snoozed_until IS NOT NULL;

-- 4. bot_item_events: item timeline events with transactional owed/sent mail outbox.
CREATE TABLE bot_item_events (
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

CREATE INDEX idx_bot_item_events_item ON bot_item_events (item_uid, id);
CREATE INDEX idx_bot_item_events_owed ON bot_item_events (mail_state, id) WHERE mail_state = 'owed';

-- 5. bot_item_links: attached worktrees, PRs, files, URLs, schedules, and workers.
CREATE TABLE bot_item_links (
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

CREATE INDEX idx_bot_item_links_ref ON bot_item_links (kind, ref);

-- 6. bot_memory_history: durable MEMORY.md change ledger for conflict-aware undo and readdGuard.
CREATE TABLE bot_memory_history (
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

CREATE INDEX idx_bot_memory_history_bot_ver ON bot_memory_history (bot_id, version DESC);

-- 7. bot_skill_proposals: drafted SKILL.md proposals awaiting human approval (never auto-installed).
CREATE TABLE bot_skill_proposals (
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

CREATE INDEX idx_bot_skill_proposals_bot_status ON bot_skill_proposals (bot_id, status, created_at DESC);

-- 8. bot_orchestration_runs: coordinator-worker orchestration run records.
CREATE TABLE bot_orchestration_runs (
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

CREATE INDEX idx_bot_orch_runs_bot_status ON bot_orchestration_runs (bot_id, status);

-- 9. bot_orchestration_messages: FIFO mailbox messages between coordinators, bots, and workers.
CREATE TABLE bot_orchestration_messages (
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

CREATE INDEX idx_bot_orch_messages_inbox ON bot_orchestration_messages (to_handle, read, sequence);
CREATE INDEX idx_bot_orch_messages_run ON bot_orchestration_messages (run_id, sequence);

-- 10. bot_orchestration_deliveries: fenced delivery batches per mailbox consumer generation.
CREATE TABLE bot_orchestration_deliveries (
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

CREATE INDEX idx_bot_orch_deliveries_run ON bot_orchestration_deliveries (run_id, created_at);

-- 11. bot_orchestration_receipts: idempotent mutation receipts supporting --retry-request.
CREATE TABLE bot_orchestration_receipts (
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

-- 12. bot_worker_dispatches: spawned worktree worker lifecycle with 2m auto-release tracking.
CREATE TABLE bot_worker_dispatches (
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

CREATE INDEX idx_bot_worker_dispatches_bot_state ON bot_worker_dispatches (bot_id, state);
CREATE INDEX idx_bot_worker_dispatches_autorelease
    ON bot_worker_dispatches (auto_release_at)
    WHERE auto_release_at IS NOT NULL AND keep_open = 0;

-- 13. bot_worker_archives: retained terminal/chat tails readable via worker-read after release.
CREATE TABLE bot_worker_archives (
    dispatch_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (
        kind IN ('transcript_pin', 'terminal_tail', 'structured_journal')
    ),
    content TEXT NOT NULL,
    created_at TEXT NOT NULL,
    FOREIGN KEY (dispatch_id) REFERENCES bot_worker_dispatches (dispatch_id) ON DELETE CASCADE
);

-- 14. bot_groups: purely local multi-bot chat rooms (no remote paired hosts).
CREATE TABLE bot_groups (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    member_bot_ids_json TEXT NOT NULL DEFAULT '[]',
    topic TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

-- 15. bot_group_messages: ordered local multi-bot group messages.
CREATE TABLE bot_group_messages (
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

CREATE INDEX idx_bot_group_messages_room ON bot_group_messages (group_id, thread_id, sequence);

-- 16. bot_group_operations: idempotent group post deduplication.
CREATE TABLE bot_group_operations (
    operation_id TEXT PRIMARY KEY,
    group_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    FOREIGN KEY (group_id) REFERENCES bot_groups (id) ON DELETE CASCADE
);

-- 17. bot_group_pending: queued @mention handoffs in local bot groups (cancelable on Stop).
CREATE TABLE bot_group_pending (
    operation_id TEXT PRIMARY KEY,
    group_id TEXT NOT NULL,
    bot_id TEXT NOT NULL,
    context_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    FOREIGN KEY (group_id) REFERENCES bot_groups (id) ON DELETE CASCADE,
    FOREIGN KEY (bot_id) REFERENCES bots (id) ON DELETE CASCADE
);

CREATE INDEX idx_bot_group_pending_group ON bot_group_pending (group_id, created_at);

-- 18. bot_schedules: local cron/--once/--precheck routines with 10-failure auto-pause tracking.
CREATE TABLE bot_schedules (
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

CREATE INDEX idx_bot_schedules_due ON bot_schedules (enabled, next_run_at) WHERE enabled = 1;

-- 19. bot_pr_watches: local gh-polled pull request watches (3 CI rounds / 10 comments / takeover).
CREATE TABLE bot_pr_watches (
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

CREATE INDEX idx_bot_pr_watches_active ON bot_pr_watches (bot_id, status);

-- 20. bot_audit_events: initiator-attributed audit trail for bot actions and policy decisions.
CREATE TABLE bot_audit_events (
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

CREATE INDEX idx_bot_audit_events_bot_created ON bot_audit_events (bot_id, created_at DESC);
