-- Optional WebDAV destination for business backups. The archive itself stays in
-- the runtime backups directory; this row only stores where copies are pushed
-- and from where they can be pulled back. The account password is sealed with
-- the instance key like every other stored secret and never leaves the API.
CREATE TABLE webdav_backups (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    endpoint TEXT NOT NULL DEFAULT '' CHECK (length(endpoint) <= 2048),
    directory TEXT NOT NULL DEFAULT '' CHECK (length(directory) <= 1024),
    username TEXT NOT NULL DEFAULT '' CHECK (length(username) <= 200),
    password_cipher BLOB CHECK (password_cipher IS NULL OR (length(password_cipher) BETWEEN 29 AND 65565 AND substr(password_cipher, 1, 1) = x'01')),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    last_test_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(last_test_json) AND json_type(last_test_json) = 'object'),
    revision INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0),
    updated_at TEXT NOT NULL
) STRICT;
