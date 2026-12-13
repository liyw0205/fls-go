CREATE TABLE legacy_run_owners (
    run_id TEXT PRIMARY KEY NOT NULL REFERENCES runs(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL CHECK(length(principal) BETWEEN 1 AND 200),
    source_id TEXT NOT NULL CHECK(length(source_id) BETWEEN 1 AND 200),
    source_manifest_sha256 TEXT NOT NULL CHECK(length(source_manifest_sha256)=64 AND source_manifest_sha256 NOT GLOB '*[^0-9a-f]*')
) STRICT;
CREATE INDEX legacy_run_owners_principal ON legacy_run_owners(principal,run_id);
CREATE TRIGGER legacy_run_owners_valid BEFORE INSERT ON legacy_run_owners BEGIN
    SELECT RAISE(ABORT,'legacy run must be an unoccupied snapshot') WHERE NOT EXISTS (
        SELECT 1 FROM runs WHERE id=NEW.run_id AND slot_released=1 AND log_id IS NULL
        AND stop_requested=0 AND stop_reason='' AND timeout_seconds IS NULL AND delay_seconds IS NULL
        AND retry_interval_seconds IS NULL AND retry_of IS NULL AND retry_run_id IS NULL
        AND scheduled_at IS NULL AND scheduled_virtual_at IS NULL
    ) OR EXISTS (SELECT 1 FROM run_submissions WHERE run_id=NEW.run_id);
END;
CREATE TRIGGER run_submissions_not_legacy BEFORE INSERT ON run_submissions BEGIN
    SELECT RAISE(ABORT,'legacy run has no original submission') WHERE EXISTS (
        SELECT 1 FROM legacy_run_owners WHERE run_id=NEW.run_id
    );
END;
CREATE TRIGGER legacy_run_owners_immutable_update BEFORE UPDATE ON legacy_run_owners BEGIN
    SELECT RAISE(ABORT,'legacy run ownership is immutable');
END;
CREATE TRIGGER legacy_run_owners_immutable_delete BEFORE DELETE ON legacy_run_owners BEGIN
    SELECT RAISE(ABORT,'legacy run ownership is immutable');
END;
CREATE TRIGGER legacy_run_snapshot BEFORE UPDATE OF id,task_name,command,source,status,retry_attempt,max_retries,timeout_seconds,delay_seconds,retry_interval_seconds,retry_of,retry_run_id,scheduled_at,scheduled_virtual_at,start_at,end_at,duration_seconds,return_code,log_id,message,stop_requested,stop_reason,slot_released,created_at ON runs
WHEN EXISTS (SELECT 1 FROM legacy_run_owners WHERE run_id=OLD.id) BEGIN
    SELECT RAISE(ABORT,'legacy run snapshot is immutable');
END;
CREATE TRIGGER legacy_run_task_reference BEFORE UPDATE OF task_id ON runs
WHEN NEW.task_id IS NOT NULL AND NEW.task_id IS NOT OLD.task_id
AND EXISTS (SELECT 1 FROM legacy_run_owners WHERE run_id=OLD.id) BEGIN
    SELECT RAISE(ABORT,'legacy run task cannot be rebound');
END;
