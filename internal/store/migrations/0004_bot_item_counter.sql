-- NeoWarp Go Native Bots monotonic work item counter (migration v4).
-- Preserves non-reused bot_items.number values even after bots/items are deleted.

CREATE TABLE bot_item_counters (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    last_number INTEGER NOT NULL DEFAULT 0 CHECK (last_number >= 0)
);

INSERT INTO bot_item_counters (id, last_number)
VALUES (1, COALESCE((SELECT MAX(number) FROM bot_items), 0));
