DROP TRIGGER notification_event_immutable;
DROP TRIGGER notification_event_no_delete;

CREATE TABLE notification_events_v24 (
    id TEXT PRIMARY KEY,
    principal TEXT NOT NULL,
    run_id TEXT REFERENCES runs(id) ON DELETE RESTRICT,
    channel_id TEXT NOT NULL,
    snapshot_json TEXT NOT NULL CHECK (json_valid(snapshot_json)),
    payload_cipher BLOB NOT NULL CHECK (length(payload_cipher) BETWEEN 29 AND 65565 AND substr(payload_cipher,1,1) = x'01'),
    job_id TEXT UNIQUE REFERENCES jobs(id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
    created_at TEXT NOT NULL,
    UNIQUE (run_id, channel_id),
    CHECK (run_id IS NOT NULL OR coalesce(json_type(snapshot_json,'$.system_event.event_id'),'') = 'text')
) STRICT;
INSERT INTO notification_events_v24 SELECT * FROM notification_events;
DROP TABLE notification_events;
ALTER TABLE notification_events_v24 RENAME TO notification_events;
CREATE INDEX notification_events_pending ON notification_events(created_at,id) WHERE job_id IS NULL;
CREATE INDEX notification_events_owner ON notification_events(principal,run_id);
CREATE UNIQUE INDEX notification_events_system ON notification_events(principal,json_extract(snapshot_json,'$.system_event.event_id'),channel_id) WHERE run_id IS NULL;

CREATE TRIGGER notification_event_immutable BEFORE UPDATE ON notification_events
WHEN NEW.id IS NOT OLD.id OR NEW.principal IS NOT OLD.principal OR NEW.run_id IS NOT OLD.run_id
    OR NEW.channel_id IS NOT OLD.channel_id OR NEW.snapshot_json IS NOT OLD.snapshot_json
    OR NEW.payload_cipher IS NOT OLD.payload_cipher OR NEW.created_at IS NOT OLD.created_at
    OR OLD.job_id IS NOT NULL OR NEW.job_id IS NULL BEGIN
    SELECT RAISE(ABORT, 'notification event is immutable');
END;
CREATE TRIGGER notification_event_no_delete BEFORE DELETE ON notification_events BEGIN
    SELECT RAISE(ABORT, 'notification event is immutable');
END;

CREATE TABLE auth_login_failures (
    source_hash TEXT PRIMARY KEY CHECK (length(source_hash) = 64),
    failures INTEGER NOT NULL CHECK (failures BETWEEN 1 AND 3),
    lock_until INTEGER NOT NULL CHECK (lock_until >= 0),
    updated_at INTEGER NOT NULL,
    CHECK ((failures = 3) = (lock_until > 0))
) STRICT;
