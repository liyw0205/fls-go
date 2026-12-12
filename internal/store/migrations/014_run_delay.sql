ALTER TABLE runs ADD COLUMN delay_seconds INTEGER CHECK(delay_seconds BETWEEN 0 AND 120);
CREATE TRIGGER submitted_run_delay_snapshot BEFORE UPDATE OF delay_seconds ON runs
WHEN EXISTS(SELECT 1 FROM run_submissions WHERE run_id=OLD.id) AND NEW.delay_seconds IS NOT OLD.delay_seconds BEGIN
    SELECT RAISE(ABORT,'submitted run delay snapshots are immutable');
END;
