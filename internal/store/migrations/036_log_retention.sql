CREATE TABLE log_retention (
    principal TEXT PRIMARY KEY NOT NULL CHECK(length(principal) BETWEEN 1 AND 200),
    retention_days INTEGER NOT NULL CHECK(retention_days BETWEEN 0 AND 3650),
    revision INTEGER NOT NULL CHECK(revision > 0),
    updated_at TEXT NOT NULL
) STRICT;
