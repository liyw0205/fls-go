ALTER TABLE runs ADD COLUMN timeout_seconds INTEGER CHECK(timeout_seconds BETWEEN 0 AND 9223372036);
ALTER TABLE runs ADD COLUMN stop_reason TEXT NOT NULL DEFAULT '' CHECK(stop_reason IN ('','stop_requested','service_shutdown','task_timeout'));
CREATE TRIGGER submitted_run_timeout_snapshot BEFORE UPDATE OF timeout_seconds ON runs
WHEN EXISTS(SELECT 1 FROM run_submissions WHERE run_id=OLD.id) AND NEW.timeout_seconds IS NOT OLD.timeout_seconds BEGIN
    SELECT RAISE(ABORT,'submitted run timeout snapshots are immutable');
END;
