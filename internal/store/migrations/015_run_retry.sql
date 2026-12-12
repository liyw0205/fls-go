ALTER TABLE runs ADD COLUMN retry_interval_seconds INTEGER CHECK(retry_interval_seconds BETWEEN 5 AND 3600);
ALTER TABLE runs ADD COLUMN retry_of TEXT REFERENCES runs(id) ON DELETE RESTRICT;
ALTER TABLE runs ADD COLUMN retry_run_id TEXT REFERENCES runs(id) ON DELETE RESTRICT;
CREATE UNIQUE INDEX runs_retry_parent ON runs(retry_of) WHERE retry_of IS NOT NULL;
CREATE UNIQUE INDEX runs_retry_child ON runs(retry_run_id) WHERE retry_run_id IS NOT NULL;
CREATE TRIGGER submitted_run_retry_snapshot BEFORE UPDATE OF retry_interval_seconds,retry_of ON runs
WHEN EXISTS(SELECT 1 FROM run_submissions WHERE run_id=OLD.id) AND
    (NEW.retry_interval_seconds IS NOT OLD.retry_interval_seconds OR NEW.retry_of IS NOT OLD.retry_of) BEGIN
    SELECT RAISE(ABORT,'submitted run retry snapshots are immutable');
END;
CREATE TRIGGER submitted_run_retry_link BEFORE UPDATE OF retry_run_id ON runs
WHEN NEW.retry_run_id IS NOT OLD.retry_run_id AND
    (OLD.retry_run_id IS NOT NULL OR NOT EXISTS(SELECT 1 FROM runs WHERE id=NEW.retry_run_id AND retry_of=OLD.id)) BEGIN
    SELECT RAISE(ABORT,'run retry links must preserve the original attempt');
END;
