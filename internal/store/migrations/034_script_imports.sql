CREATE TABLE script_import_items (
    operation_id TEXT NOT NULL REFERENCES operations(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL CHECK(length(CAST(principal AS BLOB)) BETWEEN 1 AND 200),
    item_index INTEGER NOT NULL CHECK(item_index >= 0 AND item_index < 10000),
    path TEXT NOT NULL CHECK(length(CAST(path AS BLOB)) BETWEEN 1 AND 1000),
    source_name TEXT NOT NULL CHECK(length(CAST(source_name AS BLOB)) BETWEEN 1 AND 1000),
    content_sha256 TEXT NOT NULL CHECK(length(content_sha256)=64 AND content_sha256 NOT GLOB '*[^0-9a-f]*'),
    size INTEGER NOT NULL CHECK(size >= 0 AND size <= 268435456),
    mode INTEGER NOT NULL CHECK(mode IN (384,448)),
    phase TEXT NOT NULL CHECK(phase IN ('reserved','staging','prepared','terminal')),
    record_json TEXT NOT NULL DEFAULT '' CHECK(length(CAST(record_json AS BLOB))<=8192),
    outcome TEXT NOT NULL DEFAULT '' CHECK(outcome IN ('','applied','not_applied')),
    code TEXT NOT NULL DEFAULT '' CHECK(length(CAST(code AS BLOB))<=64),
    CHECK((phase IN ('reserved','staging','prepared') AND outcome='') OR
          (phase='terminal' AND outcome<>'')) ,
    PRIMARY KEY(operation_id,item_index),
    UNIQUE(operation_id,path)
) STRICT;
CREATE INDEX script_import_items_paths ON script_import_items(path);
