CREATE TABLE auth_admin (
    singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
    credential_hash TEXT NOT NULL CHECK(length(credential_hash) BETWEEN 80 AND 200),
    revision INTEGER NOT NULL CHECK(revision > 0),
    created_at INTEGER NOT NULL CHECK(created_at > 0)
) STRICT;

CREATE TABLE auth_sessions (
    token_hash BLOB PRIMARY KEY CHECK(length(token_hash) = 32),
    admin_id INTEGER NOT NULL REFERENCES auth_admin(singleton) ON DELETE CASCADE,
    admin_revision INTEGER NOT NULL CHECK(admin_revision > 0),
    kind TEXT NOT NULL CHECK(kind IN ('cookie', 'bearer')),
    csrf_token TEXT NOT NULL CHECK(length(csrf_token) = 64 AND csrf_token NOT GLOB '*[^0-9a-f]*'),
    created_at INTEGER NOT NULL CHECK(created_at > 0),
    expires_at INTEGER NOT NULL CHECK(expires_at > created_at)
) STRICT;

CREATE INDEX auth_sessions_expiry ON auth_sessions(expires_at);
CREATE INDEX auth_sessions_created ON auth_sessions(created_at, token_hash);
