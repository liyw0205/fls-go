CREATE TABLE notification_policy (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0)
) STRICT;
INSERT INTO notification_policy(singleton) VALUES(1);

CREATE TRIGGER notification_defaults_insert AFTER INSERT ON notification_defaults BEGIN
    UPDATE notification_policy SET revision=revision+1 WHERE singleton=1;
END;
CREATE TRIGGER notification_defaults_delete AFTER DELETE ON notification_defaults BEGIN
    UPDATE notification_policy SET revision=revision+1 WHERE singleton=1;
END;
CREATE TRIGGER notification_defaults_update AFTER UPDATE ON notification_defaults WHEN NEW.channel_id != OLD.channel_id BEGIN
    UPDATE notification_policy SET revision=revision+1 WHERE singleton=1;
END;
