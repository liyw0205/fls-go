CREATE TABLE environment_groups (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) BETWEEN 1 AND 200),
    name TEXT NOT NULL UNIQUE CHECK (length(CAST(name AS BLOB)) BETWEEN 1 AND 200),
    prefix TEXT NOT NULL DEFAULT '' CHECK (length(CAST(prefix AS BLOB)) <= 200),
    remark TEXT NOT NULL DEFAULT '' CHECK (length(CAST(remark AS BLOB)) <= 2000),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
ALTER TABLE environment ADD COLUMN group_id TEXT REFERENCES environment_groups(id) ON DELETE SET NULL;
CREATE INDEX environment_group ON environment(group_id);
