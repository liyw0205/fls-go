PRAGMA defer_foreign_keys = ON;

CREATE TABLE notification_channels_next (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    channel TEXT NOT NULL CHECK (channel IN ('bark','serverj','pushplus','telegram','qywxbot','dingding','feishu','smtp','ntfy','wxpusher','gotify','pushdeer','webhook','bot')),
    fields_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(fields_json) AND json_type(fields_json) = 'object'),
    secrets_cipher BLOB CHECK (length(secrets_cipher) BETWEEN 29 AND 65565 AND substr(secrets_cipher,1,1) = x'01'),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    log_mode TEXT NOT NULL DEFAULT 'full' CHECK (log_mode IN ('trimmed','full')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
INSERT INTO notification_channels_next SELECT * FROM notification_channels;

CREATE TABLE notification_defaults_next (
    channel_id TEXT PRIMARY KEY NOT NULL REFERENCES notification_channels_next(id) ON DELETE CASCADE
) STRICT;
INSERT INTO notification_defaults_next SELECT * FROM notification_defaults;

CREATE TABLE auth_notification_next (
    admin_id INTEGER PRIMARY KEY REFERENCES auth_admin(singleton) ON DELETE CASCADE,
    channel_id TEXT NOT NULL UNIQUE REFERENCES notification_channels_next(id) ON DELETE RESTRICT,
    enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0,1)),
    next_send_at INTEGER NOT NULL DEFAULT 0 CHECK(next_send_at >= 0)
) STRICT;
INSERT INTO auth_notification_next SELECT * FROM auth_notification;

CREATE TABLE deliveries_next (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    channel_id TEXT REFERENCES notification_channels_next(id) ON DELETE SET NULL,
    channel_snapshot_json TEXT NOT NULL CHECK (json_valid(channel_snapshot_json) AND json_type(channel_snapshot_json) = 'object'),
    job_id TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
    attempt INTEGER NOT NULL DEFAULT 1 CHECK (attempt > 0),
    status TEXT NOT NULL CHECK (length(status) > 0),
    result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(result_json) AND json_type(result_json) = 'object'),
    diagnostic TEXT NOT NULL DEFAULT '' CHECK (length(diagnostic) <= 12000),
    retry_of TEXT REFERENCES deliveries_next(id) ON DELETE RESTRICT,
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
INSERT INTO deliveries_next SELECT * FROM deliveries;

DROP TRIGGER tasks_notify_insert;
DROP TRIGGER tasks_notify_update;
DROP TRIGGER notification_defaults_insert;
DROP TRIGGER notification_defaults_delete;
DROP TRIGGER notification_defaults_update;
DROP TRIGGER notification_channels_referenced;
DROP TRIGGER notification_channels_id_referenced;
DROP TABLE deliveries;
DROP TABLE auth_notification;
DROP TABLE notification_defaults;
DROP TABLE notification_channels;
ALTER TABLE notification_channels_next RENAME TO notification_channels;
ALTER TABLE notification_defaults_next RENAME TO notification_defaults;
ALTER TABLE auth_notification_next RENAME TO auth_notification;
ALTER TABLE deliveries_next RENAME TO deliveries;

CREATE INDEX deliveries_time ON deliveries(created_at DESC,id DESC);
CREATE INDEX deliveries_channel ON deliveries(channel_id,created_at DESC,id DESC);
CREATE INDEX deliveries_job ON deliveries(job_id);
CREATE INDEX deliveries_retry ON deliveries(retry_of);

CREATE TRIGGER tasks_notify_insert BEFORE INSERT ON tasks BEGIN
    SELECT RAISE(ABORT,'invalid notification reference') WHERE EXISTS (SELECT 1 FROM json_each(NEW.notify_json,'$.ids') AS item LEFT JOIN notification_channels AS channel ON channel.id = item.value WHERE item.type != 'text' OR channel.id IS NULL);
    SELECT RAISE(ABORT,'duplicate notification reference') WHERE (SELECT count(*) FROM json_each(NEW.notify_json,'$.ids')) != (SELECT count(DISTINCT value) FROM json_each(NEW.notify_json,'$.ids'));
END;
CREATE TRIGGER tasks_notify_update BEFORE UPDATE OF notify_json ON tasks BEGIN
    SELECT RAISE(ABORT,'invalid notification reference') WHERE EXISTS (SELECT 1 FROM json_each(NEW.notify_json,'$.ids') AS item LEFT JOIN notification_channels AS channel ON channel.id = item.value WHERE item.type != 'text' OR channel.id IS NULL);
    SELECT RAISE(ABORT,'duplicate notification reference') WHERE (SELECT count(*) FROM json_each(NEW.notify_json,'$.ids')) != (SELECT count(DISTINCT value) FROM json_each(NEW.notify_json,'$.ids'));
END;
CREATE TRIGGER notification_channels_referenced BEFORE DELETE ON notification_channels BEGIN
    SELECT RAISE(ABORT,'notification channel is referenced') WHERE EXISTS (SELECT 1 FROM tasks,json_each(tasks.notify_json,'$.ids') WHERE json_each.value = OLD.id);
END;
CREATE TRIGGER notification_channels_id_referenced BEFORE UPDATE OF id ON notification_channels WHEN NEW.id != OLD.id BEGIN
    SELECT RAISE(ABORT,'notification channel is referenced') WHERE EXISTS (SELECT 1 FROM tasks,json_each(tasks.notify_json,'$.ids') WHERE json_each.value = OLD.id);
END;
CREATE TRIGGER notification_defaults_insert AFTER INSERT ON notification_defaults BEGIN
    UPDATE notification_policy SET revision=revision+1 WHERE singleton=1;
END;
CREATE TRIGGER notification_defaults_delete AFTER DELETE ON notification_defaults BEGIN
    UPDATE notification_policy SET revision=revision+1 WHERE singleton=1;
END;
CREATE TRIGGER notification_defaults_update AFTER UPDATE ON notification_defaults WHEN NEW.channel_id != OLD.channel_id BEGIN
    UPDATE notification_policy SET revision=revision+1 WHERE singleton=1;
END;
