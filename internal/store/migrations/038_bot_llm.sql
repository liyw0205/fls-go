CREATE TABLE bot_llm (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    revision INTEGER NOT NULL CHECK (revision > 0),
    base_url TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    api_key_cipher BLOB,
    updated_at TEXT NOT NULL
) STRICT;

INSERT INTO bot_llm (id, revision, base_url, model, updated_at) VALUES (1, 1, '', '', strftime('%Y-%m-%dT%H:%M:%fZ','now'));
