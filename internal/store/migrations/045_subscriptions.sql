CREATE TABLE subscriptions (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) BETWEEN 1 AND 200),
    name TEXT NOT NULL CHECK (length(CAST(name AS BLOB)) BETWEEN 1 AND 200),
    repository_url TEXT NOT NULL CHECK (length(CAST(repository_url AS BLOB)) BETWEEN 1 AND 2048),
    ref TEXT NOT NULL DEFAULT '' CHECK (length(CAST(ref AS BLOB)) <= 255),
    target_dir TEXT NOT NULL CHECK (length(CAST(target_dir AS BLOB)) BETWEEN 1 AND 1000),
    cron TEXT NOT NULL DEFAULT '' CHECK (length(CAST(cron AS BLOB)) <= 100),
    whitelist TEXT NOT NULL DEFAULT '' CHECK (length(CAST(whitelist AS BLOB)) <= 2000),
    blacklist TEXT NOT NULL DEFAULT '' CHECK (length(CAST(blacklist AS BLOB)) <= 2000),
    extensions TEXT NOT NULL DEFAULT 'py,sh,js' CHECK (length(CAST(extensions AS BLOB)) <= 500),
    use_task_json INTEGER NOT NULL DEFAULT 1 CHECK (use_task_json IN (0,1)),
    auto_add INTEGER NOT NULL DEFAULT 1 CHECK (auto_add IN (0,1)),
    auto_remove INTEGER NOT NULL DEFAULT 1 CHECK (auto_remove IN (0,1)),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    task_enabled INTEGER NOT NULL DEFAULT 1 CHECK (task_enabled IN (0,1)),
    collection_id TEXT REFERENCES collections(id) ON DELETE SET NULL,
    proxy_id TEXT REFERENCES proxies(id) ON DELETE RESTRICT,
    remark TEXT NOT NULL DEFAULT '' CHECK (length(CAST(remark AS BLOB)) <= 2000),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    last_synced_at TEXT,
    last_status TEXT NOT NULL DEFAULT '' CHECK (length(CAST(last_status AS BLOB)) <= 40),
    last_message TEXT NOT NULL DEFAULT '' CHECK (length(CAST(last_message AS BLOB)) <= 2000),
    next_run_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE UNIQUE INDEX subscriptions_target ON subscriptions(target_dir);
CREATE TABLE subscription_tasks (
    subscription_id TEXT NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    remote_name TEXT NOT NULL CHECK (length(CAST(remote_name AS BLOB)) BETWEEN 1 AND 400),
    source_file TEXT NOT NULL DEFAULT '' CHECK (length(CAST(source_file AS BLOB)) <= 1000),
    last_seen TEXT NOT NULL,
    PRIMARY KEY (subscription_id, task_id),
    UNIQUE (subscription_id, remote_name)
) STRICT;
CREATE INDEX subscription_tasks_task ON subscription_tasks(task_id);
CREATE INDEX subscriptions_due ON subscriptions(enabled, next_run_at);
