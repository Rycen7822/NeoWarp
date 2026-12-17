-- NeoWarp Native Chat canonical journal, queue, attachment, checkpoint, and
-- dynamic model catalog SQLite schema (migration v2).
-- Appended to automation.db with PRAGMA foreign_keys = ON.

-- 1. chat_sessions: durable chat session records, ownership leases, and fork lineage.
CREATE TABLE chat_sessions (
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
    closed_at TEXT
);

CREATE INDEX idx_chat_sessions_workspace_updated
    ON chat_sessions (workspace_dir, updated_at DESC);
CREATE INDEX idx_chat_sessions_adopted_native
    ON chat_sessions (adopted_native_id)
    WHERE adopted_native_id <> '';
CREATE INDEX idx_chat_sessions_provider
    ON chat_sessions (provider_kind, provider_session_id)
    WHERE provider_session_id <> '';

-- 2. chat_command_receipts: idempotent IPC command receipts by (operation_id, caller_key).
CREATE TABLE chat_command_receipts (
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

CREATE INDEX idx_chat_command_receipts_session
    ON chat_command_receipts (session_id);
CREATE INDEX idx_chat_command_receipts_target
    ON chat_command_receipts (session_id, method, fingerprint);

-- 3. chat_state: per-session monotonic epoch, cursor, queue pause, and mode state.
CREATE TABLE chat_state (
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

CREATE INDEX idx_chat_state_active_epoch
    ON chat_state (session_id)
    WHERE epoch <> '';

-- 4. chat_items: canonical journal items with optional binary output_blob.
CREATE TABLE chat_items (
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

CREATE INDEX idx_chat_items_ordinal
    ON chat_items (session_id, epoch, ordinal);
CREATE INDEX idx_chat_items_sequence
    ON chat_items (session_id, epoch, sequence, ordinal);
CREATE INDEX idx_chat_items_turn
    ON chat_items (session_id, epoch, turn_item_id, ordinal)
    WHERE turn_item_id IS NOT NULL;
CREATE INDEX idx_chat_items_pending_prompts
    ON chat_items (session_id, epoch, sequence, ordinal)
    WHERE kind IN ('approval', 'question') AND lifecycle_state = 'pending';
CREATE INDEX idx_chat_items_producer_parent
    ON chat_items (session_id, epoch, producer_parent_ref, ordinal)
    WHERE producer_parent_ref IS NOT NULL;

-- 5. chat_text_tail: streaming delta tail rows auto-dropped when item payload changes or deletes.
CREATE TABLE chat_text_tail (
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

CREATE INDEX idx_chat_text_tail_turn
    ON chat_text_tail (session_id, epoch, turn_item_id, item_id)
    WHERE turn_item_id IS NOT NULL;

CREATE TRIGGER trg_chat_text_tail_rewritten
AFTER UPDATE OF payload_json ON chat_items
BEGIN
    DELETE FROM chat_text_tail
    WHERE session_id = OLD.session_id
      AND epoch = OLD.epoch
      AND item_id = OLD.item_id;
END;

CREATE TRIGGER trg_chat_text_tail_removed
AFTER DELETE ON chat_items
BEGIN
    DELETE FROM chat_text_tail
    WHERE session_id = OLD.session_id
      AND epoch = OLD.epoch
      AND item_id = OLD.item_id;
END;

-- 6. chat_item_aliases: provider item ID to journal item ID mapping.
CREATE TABLE chat_item_aliases (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    provider_item_id TEXT NOT NULL,
    item_id TEXT NOT NULL,
    echo_declared INTEGER NOT NULL DEFAULT 0 CHECK (echo_declared IN (0, 1)),
    echo_json TEXT,
    PRIMARY KEY (session_id, epoch, provider_item_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE INDEX idx_chat_item_aliases_target
    ON chat_item_aliases (session_id, epoch, item_id);

-- 7. chat_item_tombstones: forward catch-up deletion markers.
CREATE TABLE chat_item_tombstones (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    item_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision >= 1),
    sequence INTEGER NOT NULL DEFAULT 0 CHECK (sequence >= 0),
    PRIMARY KEY (session_id, epoch, item_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE INDEX idx_chat_item_tombstones_sequence
    ON chat_item_tombstones (session_id, epoch, sequence);

-- 8. chat_outline_cache: compact MessageRail outline cache avoiding full item scans.
CREATE TABLE chat_outline_cache (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    source_sequence INTEGER NOT NULL CHECK (source_sequence >= 0),
    source_revision INTEGER NOT NULL CHECK (source_revision >= 0),
    budget_bytes INTEGER NOT NULL CHECK (budget_bytes >= 0),
    outline_json TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

-- 9. chat_events: forward catch-up journal change log.
CREATE TABLE chat_events (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    sequence INTEGER NOT NULL CHECK (sequence >= 0),
    changes_json TEXT NOT NULL,
    saved_at TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch, sequence),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX idx_chat_events_saved_at
    ON chat_events (saved_at, session_id, epoch, sequence);

-- 10. chat_submissions: write-ahead message dispatch ledger with single-current invariant.
CREATE TABLE chat_submissions (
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

CREATE UNIQUE INDEX idx_chat_submissions_current
    ON chat_submissions (session_id, epoch, message_id)
    WHERE current = 1;
CREATE INDEX idx_chat_submissions_unsettled
    ON chat_submissions (session_id, epoch, message_id)
    WHERE current = 1 AND dispatch_state IN ('pending', 'unknown');
CREATE INDEX idx_chat_submissions_steer
    ON chat_submissions (session_id, epoch, steer_turn_item_id)
    WHERE current = 1 AND steer_turn_item_id IS NOT NULL;
CREATE INDEX idx_chat_submissions_provider_item
    ON chat_submissions (session_id, epoch, provider_item_id)
    WHERE current = 1 AND provider_item_id IS NOT NULL;

-- 11. chat_queue_cards: ordered follow-up / steer queue cards.
CREATE TABLE chat_queue_cards (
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

CREATE INDEX idx_chat_queue_cards_order
    ON chat_queue_cards (session_id, epoch, position, message_id)
    WHERE state IN ('waiting', 'editing');
CREATE INDEX idx_chat_queue_cards_position
    ON chat_queue_cards (session_id, epoch, position);

-- 12. chat_queue_clear_members: exact message IDs held by a /clear pause boundary.
CREATE TABLE chat_queue_clear_members (
    session_id TEXT NOT NULL,
    epoch TEXT NOT NULL,
    message_id TEXT NOT NULL,
    PRIMARY KEY (session_id, epoch, message_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
) WITHOUT ROWID;

-- 13. chat_edit_leases: 120s TTL edit barrier locks on queued cards.
CREATE TABLE chat_edit_leases (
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

CREATE INDEX idx_chat_edit_leases_message
    ON chat_edit_leases (session_id, epoch, message_id);
CREATE INDEX idx_chat_edit_leases_expires
    ON chat_edit_leases (session_id, epoch, expires_at);

-- 14. chat_attachment_claims: attachment upload references held by chat sessions.
CREATE TABLE chat_attachment_claims (
    upload_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    claimed_at TEXT NOT NULL,
    PRIMARY KEY (upload_id, session_id),
    FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
);

CREATE INDEX idx_chat_attachment_claims_session
    ON chat_attachment_claims (session_id);

-- 15. chat_attachment_sweeps: crash-safe sweep markers preventing racing claims.
CREATE TABLE chat_attachment_sweeps (
    upload_id TEXT PRIMARY KEY,
    started_at TEXT NOT NULL
);

-- 16. chat_rewind_checkpoints: private-index Git snapshot metadata for crash-safe rewind.
CREATE TABLE chat_rewind_checkpoints (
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

CREATE INDEX idx_chat_rewind_checkpoints_session_captured
    ON chat_rewind_checkpoints (session_id, captured_at DESC);
CREATE INDEX idx_chat_rewind_checkpoints_latest_ready
    ON chat_rewind_checkpoints (session_id, cwd, captured_at DESC)
    WHERE status = 'ready';
CREATE INDEX idx_chat_rewind_checkpoints_deleting
    ON chat_rewind_checkpoints (captured_at ASC)
    WHERE status = 'deleting';

-- 17. chat_model_catalog: dynamic CLI model/effort/fast probe cache (6h TTL, 256 LRU).
CREATE TABLE chat_model_catalog (
    scope_key TEXT PRIMARY KEY,
    agent_kind TEXT NOT NULL,
    input_stamp TEXT NOT NULL,
    models_json TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('ready', 'unavailable', 'error')),
    retry_after TEXT,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_chat_model_catalog_agent_updated
    ON chat_model_catalog (agent_kind, updated_at DESC);
CREATE INDEX idx_chat_model_catalog_updated
    ON chat_model_catalog (updated_at ASC);
