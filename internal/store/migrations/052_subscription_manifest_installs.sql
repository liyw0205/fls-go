CREATE TABLE subscription_manifest_installs (
    subscription_id TEXT NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    environment TEXT NOT NULL,
    digest TEXT NOT NULL,
    PRIMARY KEY(subscription_id,path,environment)
) STRICT;

-- Advance the installed digest in the same transaction as the final job result.
CREATE TRIGGER subscription_manifest_success AFTER UPDATE OF status ON jobs
WHEN NEW.kind='subscriptions.install' AND NEW.status='succeeded'
    AND EXISTS(SELECT 1 FROM subscriptions WHERE id=NEW.resource_id) BEGIN
    INSERT INTO subscription_manifest_installs(subscription_id,path,environment,digest)
    VALUES(NEW.resource_id,json_extract(NEW.input_json,'$.path'),
           json_extract(NEW.input_json,'$.environment'),json_extract(NEW.input_json,'$.digest'))
    ON CONFLICT(subscription_id,path,environment) DO UPDATE SET digest=excluded.digest;
END;
