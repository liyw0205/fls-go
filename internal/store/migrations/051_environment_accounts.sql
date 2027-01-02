-- Slot zero retains the original key-based encryption context and single-value API.
CREATE TABLE environment_accounts (
    id TEXT PRIMARY KEY NOT NULL DEFAULT ('env_' || lower(hex(randomblob(16)))),
    key TEXT NOT NULL CHECK (length(key) > 0 AND substr(key,1,1) GLOB '[A-Za-z_]' AND key NOT GLOB '*[^A-Za-z0-9_]*'),
    value_cipher BLOB NOT NULL CHECK (length(value_cipher) BETWEEN 29 AND 65565 AND substr(value_cipher,1,1) = x'01'),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at TEXT NOT NULL,
    group_id TEXT REFERENCES environment_groups(id) ON DELETE SET NULL,
    slot INTEGER NOT NULL DEFAULT 0 CHECK(slot >= 0),
    position INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1)),
    UNIQUE(key,slot)
) STRICT;
INSERT INTO environment_accounts(id,key,value_cipher,revision,updated_at,group_id)
    SELECT id,key,value_cipher,revision,updated_at,group_id FROM environment;
DROP TABLE environment;
ALTER TABLE environment_accounts RENAME TO environment;
CREATE INDEX environment_group ON environment(group_id);
