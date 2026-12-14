CREATE TABLE script_creates (
    operation_id TEXT PRIMARY KEY REFERENCES operations(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL CHECK(length(CAST(principal AS BLOB)) BETWEEN 1 AND 200),
    path TEXT NOT NULL UNIQUE CHECK(length(CAST(path AS BLOB)) BETWEEN 1 AND 1000),
    content_sha256 TEXT NOT NULL CHECK(length(content_sha256)=64),
    size INTEGER NOT NULL CHECK(size BETWEEN 0 AND 2097152),
    phase TEXT NOT NULL CHECK(phase IN ('reserved','staging','prepared','terminal')),
    record_json TEXT NOT NULL DEFAULT '' CHECK(length(CAST(record_json AS BLOB))<=8192),
    outcome TEXT NOT NULL DEFAULT '' CHECK(outcome IN ('','applied','not_applied')),
    CHECK((phase IN ('reserved','staging','prepared') AND outcome='') OR
          (phase='terminal' AND outcome<>''))
) STRICT;
