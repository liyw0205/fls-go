CREATE TABLE settings (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    revision INTEGER NOT NULL CHECK (revision > 0),
    value_json TEXT NOT NULL CHECK (json_valid(value_json) AND json_type(value_json) = 'object')
) STRICT;

INSERT INTO settings (singleton, revision, value_json) VALUES (1, 1, '{}');
