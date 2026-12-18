-- NeoWarp migration v5: bot autonomy/upkeep toggles and pending skill proposal dedup.

ALTER TABLE bots ADD COLUMN look_around_enabled INTEGER NOT NULL DEFAULT 0 CHECK (look_around_enabled IN (0, 1));
ALTER TABLE bots ADD COLUMN tidy_up_enabled INTEGER NOT NULL DEFAULT 0 CHECK (tidy_up_enabled IN (0, 1));
ALTER TABLE bots ADD COLUMN skill_learning_enabled INTEGER NOT NULL DEFAULT 0 CHECK (skill_learning_enabled IN (0, 1));

CREATE UNIQUE INDEX IF NOT EXISTS idx_bot_skill_proposals_pending
    ON bot_skill_proposals (bot_id, skill_name)
    WHERE status = 'pending';
