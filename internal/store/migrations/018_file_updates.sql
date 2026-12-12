CREATE TABLE file_updates (
    operation_id TEXT PRIMARY KEY REFERENCES operations(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL CHECK(length(CAST(principal AS BLOB)) BETWEEN 1 AND 200),
    path TEXT NOT NULL UNIQUE CHECK(length(CAST(path AS BLOB)) BETWEEN 1 AND 1000),
    temporary TEXT NOT NULL UNIQUE CHECK(length(temporary)=68),
    expected_version TEXT NOT NULL CHECK(length(expected_version)=64),
    content_sha256 TEXT NOT NULL CHECK(length(content_sha256)=64),
    phase TEXT NOT NULL CHECK(phase IN ('reserved','prepared','terminal')),
    record_json TEXT NOT NULL DEFAULT '' CHECK(length(CAST(record_json AS BLOB))<=8192),
    outcome TEXT NOT NULL DEFAULT '' CHECK(outcome IN ('','applied','not_applied')),
    CHECK((phase='reserved' AND record_json='' AND outcome='') OR
          (phase='prepared' AND record_json<>'' AND outcome='') OR
          (phase='terminal' AND outcome<>''))
) STRICT;
