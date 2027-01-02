-- A database default gives legacy imports and normal writes the same stable identity.
CREATE TABLE environment_next (
    id TEXT PRIMARY KEY NOT NULL DEFAULT ('env_' || lower(hex(randomblob(16)))),
    key TEXT NOT NULL UNIQUE CHECK (length(key) > 0 AND substr(key,1,1) GLOB '[A-Za-z_]' AND key NOT GLOB '*[^A-Za-z0-9_]*'),
    value_cipher BLOB NOT NULL CHECK (length(value_cipher) BETWEEN 29 AND 65565 AND substr(value_cipher,1,1) = x'01'),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at TEXT NOT NULL,
    group_id TEXT REFERENCES environment_groups(id) ON DELETE SET NULL
) STRICT;
INSERT INTO environment_next(key,value_cipher,revision,updated_at,group_id)
    SELECT key,value_cipher,revision,updated_at,group_id FROM environment;
DROP TABLE environment;
ALTER TABLE environment_next RENAME TO environment;
CREATE INDEX environment_group ON environment(group_id);
