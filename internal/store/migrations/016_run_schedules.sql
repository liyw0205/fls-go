ALTER TABLE runs ADD COLUMN scheduled_at TEXT;
ALTER TABLE runs ADD COLUMN scheduled_virtual_at TEXT;
CREATE TABLE run_schedules (
    task_id TEXT NOT NULL CHECK(length(task_id)>0),
    scheduled_at TEXT NOT NULL CHECK(length(scheduled_at)>0),
    run_id TEXT NOT NULL UNIQUE REFERENCES runs(id) ON DELETE RESTRICT,
    PRIMARY KEY(task_id,scheduled_at)
) STRICT;
CREATE TRIGGER run_schedules_match BEFORE INSERT ON run_schedules
WHEN NOT EXISTS(SELECT 1 FROM runs JOIN run_submissions ON runs.id=run_id WHERE runs.id=NEW.run_id
    AND source='cron' AND task_id=NEW.task_id AND scheduled_at=NEW.scheduled_at) BEGIN
    SELECT RAISE(ABORT,'scheduled identities must match the original run');
END;
CREATE TRIGGER run_schedules_immutable BEFORE UPDATE ON run_schedules BEGIN
    SELECT RAISE(ABORT,'scheduled run identities are immutable');
END;
CREATE TRIGGER run_schedules_no_delete BEFORE DELETE ON run_schedules BEGIN
    SELECT RAISE(ABORT,'scheduled run identities belong to the original firing');
END;
CREATE TRIGGER submitted_run_schedule_snapshot BEFORE UPDATE OF scheduled_at,scheduled_virtual_at ON runs
WHEN EXISTS(SELECT 1 FROM run_submissions WHERE run_id=OLD.id) AND
    (NEW.scheduled_at IS NOT OLD.scheduled_at OR NEW.scheduled_virtual_at IS NOT OLD.scheduled_virtual_at) BEGIN
    SELECT RAISE(ABORT,'submitted run schedule snapshots are immutable');
END;
