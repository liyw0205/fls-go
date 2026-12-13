CREATE TABLE bots_next (
    kind TEXT PRIMARY KEY CHECK (kind IN ('telegram','qq','onebot-v11')),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0,1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    epoch INTEGER NOT NULL DEFAULT 1 CHECK (epoch > 0),
    config_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(config_json)),
    token_cipher BLOB,
    cursor INTEGER NOT NULL DEFAULT 0 CHECK (cursor >= 0),
    updated_at TEXT NOT NULL
) STRICT;
INSERT INTO bots_next SELECT * FROM bots;
INSERT INTO bots_next(kind,updated_at) VALUES('onebot-v11',strftime('%Y-%m-%dT%H:%M:%fZ','now'));
CREATE TABLE bot_bindings_next (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL REFERENCES bots_next(kind),
    epoch INTEGER NOT NULL CHECK (epoch > 0),
    principal TEXT NOT NULL,
    user_id TEXT NOT NULL,
    chat_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    window_start INTEGER NOT NULL DEFAULT 0,
    window_count INTEGER NOT NULL DEFAULT 0 CHECK (window_count >= 0 AND window_count <= 10),
    UNIQUE(kind,epoch,user_id,chat_id)
) STRICT;
INSERT INTO bot_bindings_next SELECT * FROM bot_bindings;
CREATE TABLE bot_binding_challenges_next (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL REFERENCES bots_next(kind),
    revision INTEGER NOT NULL CHECK (revision > 0),
    epoch INTEGER NOT NULL CHECK (epoch > 0),
    principal TEXT NOT NULL,
    user_id TEXT NOT NULL,
    chat_id TEXT NOT NULL,
    code_hash BLOB NOT NULL CHECK (length(code_hash) = 32),
    expires_at INTEGER NOT NULL
) STRICT;
INSERT INTO bot_binding_challenges_next SELECT * FROM bot_binding_challenges;
CREATE TABLE bot_messages_next (
    kind TEXT NOT NULL REFERENCES bots_next(kind),
    epoch INTEGER NOT NULL CHECK (epoch > 0),
    message_id TEXT NOT NULL,
    PRIMARY KEY(kind,epoch,message_id)
) STRICT;
INSERT INTO bot_messages_next SELECT * FROM bot_messages;
DROP TABLE bot_messages;
DROP TABLE bot_binding_challenges;
DROP TABLE bot_bindings;
DROP TABLE bots;
ALTER TABLE bots_next RENAME TO bots;
ALTER TABLE bot_bindings_next RENAME TO bot_bindings;
ALTER TABLE bot_binding_challenges_next RENAME TO bot_binding_challenges;
ALTER TABLE bot_messages_next RENAME TO bot_messages;
CREATE INDEX bot_binding_challenge_code ON bot_binding_challenges(kind,code_hash);
