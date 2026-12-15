CREATE TABLE script_repo_pulls (
    operation_id TEXT PRIMARY KEY REFERENCES operations(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL CHECK(length(CAST(principal AS BLOB)) BETWEEN 1 AND 200),
    path TEXT NOT NULL CHECK(length(CAST(path AS BLOB)) BETWEEN 1 AND 1000),
    source_host TEXT NOT NULL CHECK(length(CAST(source_host AS BLOB)) BETWEEN 1 AND 255),
    source_sha256 TEXT NOT NULL CHECK(length(source_sha256)=64 AND source_sha256 NOT GLOB '*[^0-9a-f]*'),
    ref TEXT NOT NULL DEFAULT '' CHECK(length(CAST(ref AS BLOB))<=255),
    proxy_id TEXT NOT NULL DEFAULT '' CHECK(length(CAST(proxy_id AS BLOB))<=200),
    stage_name TEXT NOT NULL CHECK(length(CAST(stage_name AS BLOB)) BETWEEN 1 AND 200),
    parent_identity TEXT NOT NULL DEFAULT '' CHECK(length(parent_identity)<=128),
    stage_identity TEXT NOT NULL DEFAULT '' CHECK(length(stage_identity)<=128),
    target_identity TEXT NOT NULL DEFAULT '' CHECK(length(target_identity)<=128),
    head TEXT NOT NULL DEFAULT '' CHECK(length(head)<=64),
    phase TEXT NOT NULL CHECK(phase IN ('reserved','cloning','publishing','terminal')),
    outcome TEXT NOT NULL DEFAULT '' CHECK(outcome IN ('','applied','not_applied')),
    code TEXT NOT NULL DEFAULT '' CHECK(length(CAST(code AS BLOB))<=64),
    CHECK((phase='terminal' AND outcome<>'') OR (phase<>'terminal' AND outcome=''))
) STRICT;
CREATE INDEX script_repo_pulls_paths ON script_repo_pulls(path);
