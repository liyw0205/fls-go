CREATE TABLE auth_totp (
    admin_id INTEGER PRIMARY KEY REFERENCES auth_admin(singleton) ON DELETE CASCADE,
    secret_cipher BLOB NOT NULL CHECK(length(secret_cipher) BETWEEN 29 AND 65565 AND substr(secret_cipher,1,1) = x'01'),
    last_step INTEGER NOT NULL CHECK(last_step >= 0)
) STRICT;

CREATE TABLE auth_enrollments (
    id_hash BLOB PRIMARY KEY CHECK(length(id_hash) = 32),
    session_hash BLOB NOT NULL UNIQUE REFERENCES auth_sessions(token_hash) ON DELETE CASCADE,
    admin_revision INTEGER NOT NULL CHECK(admin_revision > 0),
    secret_cipher BLOB NOT NULL CHECK(length(secret_cipher) BETWEEN 29 AND 65565 AND substr(secret_cipher,1,1) = x'01'),
    expires_at INTEGER NOT NULL CHECK(expires_at > 0),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts BETWEEN 0 AND 5)
) STRICT;
CREATE INDEX auth_enrollments_expiry ON auth_enrollments(expires_at);

CREATE TABLE auth_challenges (
    id_hash BLOB PRIMARY KEY CHECK(length(id_hash) = 32),
    admin_id INTEGER NOT NULL REFERENCES auth_admin(singleton) ON DELETE CASCADE,
    admin_revision INTEGER NOT NULL CHECK(admin_revision > 0),
    kind TEXT NOT NULL CHECK(kind IN ('cookie','bearer')),
    remember INTEGER NOT NULL CHECK(remember IN (0,1)),
    expires_at INTEGER NOT NULL CHECK(expires_at > 0),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts BETWEEN 0 AND 5)
) STRICT;
CREATE INDEX auth_challenges_expiry ON auth_challenges(expires_at);
