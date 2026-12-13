CREATE TABLE bots (
    kind TEXT PRIMARY KEY CHECK (kind = 'telegram'),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0,1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    epoch INTEGER NOT NULL DEFAULT 1 CHECK (epoch > 0),
    config_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(config_json)),
    token_cipher BLOB,
    cursor INTEGER NOT NULL DEFAULT 0 CHECK (cursor >= 0),
    updated_at TEXT NOT NULL
) STRICT;
INSERT INTO bots(kind,updated_at) VALUES('telegram',strftime('%Y-%m-%dT%H:%M:%fZ','now'));

CREATE TABLE bot_bindings (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL REFERENCES bots(kind),
    epoch INTEGER NOT NULL CHECK (epoch > 0),
    principal TEXT NOT NULL,
    user_id TEXT NOT NULL,
    chat_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    window_start INTEGER NOT NULL DEFAULT 0,
    window_count INTEGER NOT NULL DEFAULT 0 CHECK (window_count >= 0 AND window_count <= 10),
    UNIQUE(kind,epoch,user_id,chat_id)
) STRICT;
CREATE TABLE bot_binding_challenges (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL REFERENCES bots(kind),
    revision INTEGER NOT NULL CHECK (revision > 0),
    epoch INTEGER NOT NULL CHECK (epoch > 0),
    principal TEXT NOT NULL,
    user_id TEXT NOT NULL,
    chat_id TEXT NOT NULL,
    code_hash BLOB NOT NULL CHECK (length(code_hash) = 32),
    expires_at INTEGER NOT NULL
) STRICT;
CREATE INDEX bot_binding_challenge_code ON bot_binding_challenges(kind,code_hash);
