CREATE TABLE run_notification_policies (
    run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE RESTRICT,
    principal TEXT NOT NULL,
    policy_json TEXT NOT NULL CHECK (json_valid(policy_json)),
    created_at TEXT NOT NULL
) STRICT;

CREATE TABLE notification_events (
    id TEXT PRIMARY KEY,
    principal TEXT NOT NULL,
    run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE RESTRICT,
    channel_id TEXT NOT NULL,
    snapshot_json TEXT NOT NULL CHECK (json_valid(snapshot_json)),
    payload_cipher BLOB NOT NULL CHECK (length(payload_cipher) BETWEEN 29 AND 65565 AND substr(payload_cipher,1,1) = x'01'),
    job_id TEXT UNIQUE REFERENCES jobs(id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
    created_at TEXT NOT NULL,
    UNIQUE (run_id, channel_id)
) STRICT;
CREATE INDEX notification_events_pending ON notification_events(created_at,id) WHERE job_id IS NULL;
CREATE INDEX notification_events_owner ON notification_events(principal,run_id);

CREATE TRIGGER run_notification_policy_immutable BEFORE UPDATE ON run_notification_policies BEGIN
    SELECT RAISE(ABORT, 'run notification policy is immutable');
END;
CREATE TRIGGER run_notification_policy_no_delete BEFORE DELETE ON run_notification_policies BEGIN
    SELECT RAISE(ABORT, 'run notification policy is immutable');
END;
CREATE TRIGGER notification_event_immutable BEFORE UPDATE ON notification_events
WHEN NEW.id != OLD.id OR NEW.principal != OLD.principal OR NEW.run_id != OLD.run_id
    OR NEW.channel_id != OLD.channel_id OR NEW.snapshot_json != OLD.snapshot_json
    OR NEW.payload_cipher != OLD.payload_cipher OR NEW.created_at != OLD.created_at
    OR OLD.job_id IS NOT NULL OR NEW.job_id IS NULL BEGIN
    SELECT RAISE(ABORT, 'notification event is immutable');
END;
CREATE TRIGGER notification_event_no_delete BEFORE DELETE ON notification_events BEGIN
    SELECT RAISE(ABORT, 'notification event is immutable');
END;
