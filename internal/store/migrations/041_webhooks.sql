-- Webhook triggers: one opaque bearer token per task, stored only as a SHA-256
-- digest. Rotating replaces the row, so the previous token stops resolving.
-- Deleting the task removes its webhook (foreign_keys is enforced by store.Open).
CREATE TABLE task_webhooks (
    task_id TEXT NOT NULL PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL CHECK (length(token_hash) = 64 AND token_hash NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    last_used_at TEXT,
    trigger_count INTEGER NOT NULL DEFAULT 0 CHECK (trigger_count >= 0)
);
CREATE UNIQUE INDEX task_webhooks_token ON task_webhooks(token_hash);
