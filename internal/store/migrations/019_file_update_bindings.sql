CREATE TABLE file_update_bindings (
    operation_id TEXT PRIMARY KEY REFERENCES operations(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL CHECK(length(CAST(principal AS BLOB)) BETWEEN 1 AND 200),
    idempotency_key TEXT NOT NULL CHECK(length(idempotency_key)=32),
    task_id TEXT NOT NULL CHECK(length(CAST(task_id AS BLOB)) BETWEEN 1 AND 200),
    task_revision INTEGER NOT NULL CHECK(task_revision>0),
    path TEXT NOT NULL CHECK(length(CAST(path AS BLOB)) BETWEEN 1 AND 1000),
    expected_version TEXT NOT NULL CHECK(length(expected_version)=64),
    content_sha256 TEXT NOT NULL CHECK(length(content_sha256)=64),
    UNIQUE(principal,idempotency_key)
) STRICT;

CREATE TRIGGER file_update_binding_immutable BEFORE UPDATE ON file_update_bindings
BEGIN SELECT RAISE(ABORT,'file update binding is immutable'); END;

CREATE TRIGGER file_update_binding_retained BEFORE DELETE ON file_update_bindings
BEGIN SELECT RAISE(ABORT,'file update binding must be retained'); END;
