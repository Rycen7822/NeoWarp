-- 0007_drop_research_tables.sql
-- Removes deprecated Vibe Research tables (metrics, research_runs, research_specs)
-- and rebuilds artifacts without the foreign key reference to research_runs.

DROP TABLE IF EXISTS metrics;

UPDATE artifacts SET run_id = NULL WHERE run_id IS NOT NULL;
UPDATE research_runs SET conclusion_artifact_id = NULL WHERE conclusion_artifact_id IS NOT NULL;

DROP TABLE IF EXISTS research_runs;
DROP TABLE IF EXISTS research_specs;

CREATE TABLE artifacts_new (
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
    FOREIGN KEY (task_id) REFERENCES tasks (task_id) ON DELETE CASCADE
);

INSERT INTO artifacts_new (
    artifact_id, goal_id, task_id, run_id, kind, rel_path,
    mime_type, size_bytes, sha256, retention_policy, evicted, created_at
)
SELECT
    artifact_id, goal_id, task_id, run_id, kind, rel_path,
    mime_type, size_bytes, sha256, retention_policy, evicted, created_at
FROM artifacts;

DROP TABLE artifacts;
ALTER TABLE artifacts_new RENAME TO artifacts;

CREATE INDEX idx_artifacts_run_kind ON artifacts (run_id, kind);
CREATE INDEX idx_artifacts_task ON artifacts (task_id);
