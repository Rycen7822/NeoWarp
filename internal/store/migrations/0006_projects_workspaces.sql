-- NeoWarp migration v6: runtime environments, projects, host setups, workspaces,
-- and chat_sessions workspace/environment binding.

CREATE TABLE runtime_environments (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('local', 'wsl', 'ssh')),
    label TEXT NOT NULL,
    wsl_distro TEXT NOT NULL DEFAULT '',
    ssh_config_json TEXT NOT NULL DEFAULT '',
    auto_discovered INTEGER NOT NULL DEFAULT 0 CHECK (auto_discovered IN (0, 1)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE projects (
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

CREATE TABLE project_host_setups (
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

CREATE TABLE workspaces (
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

CREATE INDEX idx_workspaces_project_activity
    ON workspaces (project_id, archived_at, last_activity_at DESC);
CREATE INDEX idx_workspaces_env_path
    ON workspaces (env_id, path);

ALTER TABLE chat_sessions ADD COLUMN workspace_id TEXT NOT NULL DEFAULT '';
ALTER TABLE chat_sessions ADD COLUMN env_id TEXT NOT NULL DEFAULT 'local';
CREATE INDEX idx_chat_sessions_workspace_id
    ON chat_sessions (workspace_id, updated_at DESC)
    WHERE workspace_id <> '';
