CREATE TABLE legacy_log_files (
    log_id TEXT PRIMARY KEY NOT NULL REFERENCES logs(id) ON DELETE RESTRICT,
    migration_id TEXT NOT NULL REFERENCES migration_runs(id) ON DELETE RESTRICT,
    source_path TEXT NOT NULL CHECK(length(source_path) BETWEEN 1 AND 255 AND instr(source_path,'/')=0 AND instr(source_path,'\')=0 AND instr(source_path,':')=0 AND substr(source_path,-4)='.log'),
    content_sha256 TEXT NOT NULL CHECK(length(content_sha256)=64 AND content_sha256 NOT GLOB '*[^0-9a-f]*'),
    size INTEGER NOT NULL CHECK(size BETWEEN 0 AND 536870912)
) STRICT;
CREATE TABLE legacy_run_logs (
    run_id TEXT PRIMARY KEY NOT NULL REFERENCES legacy_run_owners(run_id) ON DELETE RESTRICT,
    log_id TEXT NOT NULL REFERENCES legacy_log_files(log_id) ON DELETE RESTRICT
) STRICT;
CREATE INDEX legacy_run_logs_log ON legacy_run_logs(log_id,run_id);
CREATE TRIGGER legacy_log_files_valid BEFORE INSERT ON legacy_log_files BEGIN
    SELECT RAISE(ABORT,'legacy log requires a pending file import') WHERE NOT EXISTS (
        SELECT 1 FROM logs l JOIN migration_runs m ON m.id=NEW.migration_id
        WHERE l.id=NEW.log_id AND l.source='legacy' AND l.resource_type='legacy_run'
        AND l.resource_id IS NULL AND l.relative_path=l.id||'.log'
        AND l.file_identity_json!='{}' AND m.phase='logs_pending'
    );
END;
CREATE TRIGGER legacy_log_files_immutable_update BEFORE UPDATE ON legacy_log_files BEGIN
    SELECT RAISE(ABORT,'legacy log evidence is immutable');
END;
CREATE TRIGGER legacy_log_files_immutable_delete BEFORE DELETE ON legacy_log_files BEGIN
    SELECT RAISE(ABORT,'legacy log evidence is immutable');
END;
CREATE TRIGGER legacy_run_logs_immutable_update BEFORE UPDATE ON legacy_run_logs BEGIN
    SELECT RAISE(ABORT,'legacy log binding is immutable');
END;
CREATE TRIGGER legacy_run_logs_immutable_delete BEFORE DELETE ON legacy_run_logs BEGIN
    SELECT RAISE(ABORT,'legacy log binding is immutable');
END;
CREATE TRIGGER legacy_logs_immutable_update BEFORE UPDATE ON logs
WHEN EXISTS (SELECT 1 FROM legacy_log_files WHERE log_id=OLD.id) BEGIN
    SELECT RAISE(ABORT,'legacy log identity is immutable');
END;
CREATE TRIGGER legacy_logs_immutable_delete BEFORE DELETE ON logs
WHEN EXISTS (SELECT 1 FROM legacy_log_files WHERE log_id=OLD.id) BEGIN
    SELECT RAISE(ABORT,'legacy log identity is immutable');
END;
