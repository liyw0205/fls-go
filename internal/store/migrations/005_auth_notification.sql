CREATE TABLE auth_notification (
    admin_id INTEGER PRIMARY KEY REFERENCES auth_admin(singleton) ON DELETE CASCADE,
    channel_id TEXT NOT NULL UNIQUE REFERENCES notification_channels(id) ON DELETE RESTRICT,
    enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0,1)),
    next_send_at INTEGER NOT NULL DEFAULT 0 CHECK(next_send_at >= 0)
) STRICT;

ALTER TABLE auth_challenges ADD COLUMN method TEXT NOT NULL DEFAULT 'totp' CHECK(method IN ('totp','notification'));
ALTER TABLE auth_challenges ADD COLUMN purpose TEXT NOT NULL DEFAULT 'login' CHECK(purpose IN ('login','enrollment'));
ALTER TABLE auth_challenges ADD COLUMN session_hash BLOB REFERENCES auth_sessions(token_hash) ON DELETE CASCADE;

CREATE TABLE auth_notification_codes (
    id_hash BLOB PRIMARY KEY REFERENCES auth_challenges(id_hash) ON DELETE CASCADE CHECK(length(id_hash) = 32),
    code_cipher BLOB NOT NULL CHECK(length(code_cipher) = 61 AND substr(code_cipher,1,1) = x'01'),
    history_cipher BLOB NOT NULL CHECK(length(history_cipher) BETWEEN 61 AND 189 AND substr(history_cipher,1,1) = x'01'),
    channel_revision INTEGER NOT NULL CHECK(channel_revision > 0),
    status TEXT NOT NULL CHECK(status IN ('sending','sent','failed','unknown')),
    sends INTEGER NOT NULL CHECK(sends BETWEEN 1 AND 5),
    next_send_at INTEGER NOT NULL CHECK(next_send_at > 0)
) STRICT;
