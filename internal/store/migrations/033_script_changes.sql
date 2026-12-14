CREATE TABLE script_changes (
    operation_id TEXT PRIMARY KEY REFERENCES operations(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL CHECK(length(CAST(principal AS BLOB)) BETWEEN 1 AND 200),
    action TEXT NOT NULL CHECK(action IN ('rename','delete')),
    source_path TEXT NOT NULL CHECK(length(CAST(source_path AS BLOB)) BETWEEN 1 AND 1000),
    destination_path TEXT NOT NULL DEFAULT '' CHECK(length(CAST(destination_path AS BLOB))<=1000),
    snapshot_version TEXT NOT NULL CHECK(length(snapshot_version)=64),
    destination_version TEXT NOT NULL DEFAULT '' CHECK(length(destination_version) IN (0,64)),
    references_version TEXT NOT NULL CHECK(length(references_version)=64),
    manual_reviewed INTEGER NOT NULL CHECK(manual_reviewed IN (0,1)),
    phase TEXT NOT NULL CHECK(phase IN ('reserved','staged','published','terminal')),
    record_json TEXT NOT NULL DEFAULT '' CHECK(length(CAST(record_json AS BLOB))<=8192),
    outcome TEXT NOT NULL DEFAULT '' CHECK(outcome IN ('','applied','not_applied')),
    CHECK((action='rename' AND destination_path<>'') OR (action='delete' AND destination_path='')),
    CHECK((phase='terminal' AND outcome<>'') OR (phase<>'terminal' AND outcome=''))
) STRICT;
CREATE INDEX script_changes_paths ON script_changes(source_path,destination_path);
