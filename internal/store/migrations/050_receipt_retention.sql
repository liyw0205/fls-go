ALTER TABLE cleanup_settings ADD COLUMN receipt_days INTEGER NOT NULL DEFAULT 0 CHECK(receipt_days BETWEEN 0 AND 3650);
ALTER TABLE operations ADD COLUMN archived_at TEXT;
CREATE INDEX operations_active_receipts ON operations(state,updated_at,id) WHERE archived_at IS NULL;
CREATE INDEX operation_confirmations_operation ON operation_confirmations(operation_id);
CREATE INDEX run_submissions_operation ON run_submissions(operation_id);
CREATE INDEX job_submissions_operation ON job_submissions(operation_id);

-- Archive only completed successes. Retain all request identities and evidence for replay.
CREATE TRIGGER operation_archive_once BEFORE UPDATE OF archived_at ON operations
WHEN OLD.archived_at IS NOT NULL OR OLD.state!='succeeded' OR NEW.state!='succeeded' OR NEW.archived_at IS NULL BEGIN
    SELECT RAISE(ABORT,'only successful operations can be archived once');
END;
