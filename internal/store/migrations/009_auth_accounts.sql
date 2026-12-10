ALTER TABLE auth_admin ADD COLUMN credentials_version INTEGER NOT NULL DEFAULT 1 CHECK(credentials_version IN (1,2));
ALTER TABLE auth_admin ADD COLUMN username TEXT CHECK(username IS NULL OR (length(username) BETWEEN 3 AND 32 AND username NOT GLOB '*[^a-zA-Z0-9_.-]*'));

CREATE TRIGGER auth_account_insert BEFORE INSERT ON auth_admin
WHEN (NEW.credentials_version = 2 AND NEW.username IS NULL) OR (NEW.credentials_version = 1 AND NEW.username IS NOT NULL)
BEGIN SELECT RAISE(ABORT, 'invalid account credentials'); END;

CREATE TABLE auth_account_migrations (
    singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
    previous_revision INTEGER NOT NULL CHECK(previous_revision > 0),
    completed_at INTEGER NOT NULL CHECK(completed_at > 0)
) STRICT;

CREATE TRIGGER auth_account_update BEFORE UPDATE OF credentials_version,username ON auth_admin
WHEN (NEW.credentials_version = 2 AND NEW.username IS NULL) OR (NEW.credentials_version = 1 AND NEW.username IS NOT NULL)
BEGIN SELECT RAISE(ABORT, 'invalid account credentials'); END;
