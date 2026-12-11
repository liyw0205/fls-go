CREATE TABLE run_submissions (
    principal TEXT NOT NULL CHECK(length(principal) > 0),
    operation_id TEXT NOT NULL,
    run_id TEXT NOT NULL UNIQUE REFERENCES runs(id) ON DELETE RESTRICT,
    PRIMARY KEY(principal,operation_id),
    FOREIGN KEY(principal,operation_id) REFERENCES operations(principal,id) ON DELETE RESTRICT
) STRICT;
CREATE INDEX run_submissions_principal ON run_submissions(principal,run_id);
CREATE TRIGGER run_submissions_immutable BEFORE UPDATE ON run_submissions BEGIN
    SELECT RAISE(ABORT,'run submission identities are immutable');
END;
CREATE TRIGGER run_submissions_no_delete BEFORE DELETE ON run_submissions BEGIN
    SELECT RAISE(ABORT,'run submission identities belong to the original operation');
END;
CREATE TRIGGER submitted_run_snapshot BEFORE UPDATE OF task_name,command,source,retry_attempt,max_retries ON runs
WHEN EXISTS(SELECT 1 FROM run_submissions WHERE run_id=OLD.id) AND
    (NEW.task_name IS NOT OLD.task_name OR NEW.command IS NOT OLD.command OR
     NEW.source IS NOT OLD.source OR NEW.retry_attempt IS NOT OLD.retry_attempt OR NEW.max_retries IS NOT OLD.max_retries) BEGIN
    SELECT RAISE(ABORT,'submitted run snapshots are immutable');
END;
