CREATE TABLE encryption_metadata (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    key_digest BLOB NOT NULL CHECK (length(key_digest) = 32)
) STRICT;

CREATE TABLE collections (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    remark TEXT NOT NULL DEFAULT '' CHECK (length(remark) <= 2000),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

CREATE TABLE proxies (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    type TEXT NOT NULL CHECK (type IN ('http','https','socks4','socks5','socks5h','github')),
    host TEXT NOT NULL DEFAULT '',
    port INTEGER CHECK (port BETWEEN 1 AND 65535),
    username TEXT NOT NULL DEFAULT '',
    password_cipher BLOB CHECK (length(password_cipher) BETWEEN 29 AND 65565 AND substr(password_cipher,1,1) = x'01'),
    url TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK ((type = 'github' AND length(url) > 0) OR (type != 'github' AND length(host) > 0 AND port IS NOT NULL))
) STRICT;

CREATE TABLE notification_channels (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    channel TEXT NOT NULL CHECK (channel IN ('bark','serverj','pushplus','telegram','qywxbot','dingding','feishu','smtp','ntfy','wxpusher','gotify','pushdeer','webhook')),
    fields_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(fields_json) AND json_type(fields_json) = 'object'),
    secrets_cipher BLOB CHECK (length(secrets_cipher) BETWEEN 29 AND 65565 AND substr(secrets_cipher,1,1) = x'01'),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    log_mode TEXT NOT NULL DEFAULT 'full' CHECK (log_mode IN ('trimmed','full')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

CREATE TABLE notification_defaults (
    channel_id TEXT PRIMARY KEY NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE
) STRICT;

CREATE TABLE online_sources (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    url TEXT NOT NULL CHECK (length(url) > 0),
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    cache_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(cache_json) AND json_type(cache_json) = 'object'),
    sync_result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(sync_result_json) AND json_type(sync_result_json) = 'object'),
    last_synced_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

CREATE TABLE online_scripts (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    source_id TEXT NOT NULL REFERENCES online_sources(id) ON DELETE RESTRICT,
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    cache_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(cache_json) AND json_type(cache_json) = 'object'),
    tasks_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(tasks_json) AND json_type(tasks_json) = 'array'),
    sync_result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(sync_result_json) AND json_type(sync_result_json) = 'object'),
    last_synced_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX online_scripts_source ON online_scripts(source_id,id);

CREATE TABLE logs (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    relative_path TEXT NOT NULL CHECK (length(relative_path) > 0 AND substr(relative_path,1,1) != '/' AND instr(relative_path,':') = 0 AND instr(relative_path,'\') = 0 AND instr(relative_path,char(0)) = 0 AND instr('/'||relative_path||'/','/../') = 0 AND instr('/'||relative_path||'/','/./') = 0 AND instr(relative_path,'//') = 0),
    source TEXT NOT NULL CHECK (length(source) > 0),
    resource_type TEXT NOT NULL,
    resource_id TEXT,
    file_identity_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(file_identity_json) AND json_type(file_identity_json) = 'object'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX logs_resource ON logs(resource_type,resource_id,created_at DESC,id DESC);

CREATE TABLE tasks (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    remark TEXT NOT NULL DEFAULT '' CHECK (length(remark) <= 2000),
    command TEXT NOT NULL CHECK (length(CAST(command AS BLOB)) BETWEEN 1 AND 65536 AND instr(command,char(0)) = 0),
    cron TEXT NOT NULL DEFAULT '',
    config_path TEXT,
    collection_id TEXT REFERENCES collections(id) ON DELETE SET NULL,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    proxy_id TEXT REFERENCES proxies(id) ON DELETE RESTRICT,
    notify_json TEXT NOT NULL DEFAULT '{"mode":"none","ids":[]}' CHECK (json_valid(notify_json) AND json_type(notify_json) = 'object' AND coalesce(json_extract(notify_json,'$.mode') IN ('none','default','custom'),0) AND json_type(notify_json,'$.ids') IS 'array' AND ((json_extract(notify_json,'$.mode') = 'custom' AND json_array_length(notify_json,'$.ids') > 0) OR (json_extract(notify_json,'$.mode') != 'custom' AND json_array_length(notify_json,'$.ids') = 0))),
    delay_json TEXT NOT NULL DEFAULT '{"mode":"none","seconds":0}' CHECK (json_valid(delay_json) AND json_type(delay_json) = 'object' AND coalesce(json_extract(delay_json,'$.mode') IN ('none','default','custom'),0) AND typeof(json_extract(delay_json,'$.seconds')) = 'integer' AND json_extract(delay_json,'$.seconds') BETWEEN 0 AND 120),
    retry_json TEXT NOT NULL DEFAULT '{"attempts":0,"interval_seconds":60}' CHECK (json_valid(retry_json) AND json_type(retry_json) = 'object' AND typeof(json_extract(retry_json,'$.attempts')) = 'integer' AND json_extract(retry_json,'$.attempts') BETWEEN 0 AND 5 AND typeof(json_extract(retry_json,'$.interval_seconds')) = 'integer' AND json_extract(retry_json,'$.interval_seconds') BETWEEN 5 AND 3600),
    pinned INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0,1)),
    run_count INTEGER NOT NULL DEFAULT 0 CHECK (run_count >= 0),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    online_script_id TEXT REFERENCES online_scripts(id) ON DELETE RESTRICT,
    online_task_key TEXT CHECK (length(online_task_key) > 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_run_at TEXT,
    CHECK ((online_script_id IS NULL) = (online_task_key IS NULL)),
    UNIQUE (online_script_id,online_task_key)
) STRICT;
CREATE INDEX tasks_collection ON tasks(collection_id,id);
CREATE INDEX tasks_proxy ON tasks(proxy_id,id);
CREATE INDEX tasks_list ON tasks(pinned DESC,created_at DESC,id DESC);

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
CREATE TRIGGER tasks_collection_revision AFTER UPDATE OF collection_id ON tasks WHEN OLD.collection_id IS NOT NEW.collection_id AND OLD.revision = NEW.revision BEGIN
    UPDATE tasks SET revision = revision + 1 WHERE id = NEW.id;
END;

CREATE TABLE task_env (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    key TEXT NOT NULL CHECK (length(key) > 0 AND substr(key,1,1) GLOB '[A-Za-z_]' AND key NOT GLOB '*[^A-Za-z0-9_]*'),
    value_cipher BLOB NOT NULL CHECK (length(value_cipher) BETWEEN 29 AND 65565 AND substr(value_cipher,1,1) = x'01'),
    PRIMARY KEY (task_id,key)
) STRICT;

CREATE TABLE environment (
    key TEXT PRIMARY KEY NOT NULL CHECK (length(key) > 0 AND substr(key,1,1) GLOB '[A-Za-z_]' AND key NOT GLOB '*[^A-Za-z0-9_]*'),
    value_cipher BLOB NOT NULL CHECK (length(value_cipher) BETWEEN 29 AND 65565 AND substr(value_cipher,1,1) = x'01'),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at TEXT NOT NULL
) STRICT;

CREATE TABLE runs (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    task_id TEXT REFERENCES tasks(id) ON DELETE SET NULL,
    task_name TEXT NOT NULL,
    command TEXT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('manual','cron','retry','debug')),
    status TEXT NOT NULL CHECK (status IN ('starting','delaying','queued','running','retry_wait','stopping','success','failed','timeout','stopped','start_failed','unknown')),
    retry_attempt INTEGER NOT NULL DEFAULT 0 CHECK (retry_attempt BETWEEN 0 AND 5),
    max_retries INTEGER NOT NULL DEFAULT 0 CHECK (max_retries BETWEEN 0 AND 5 AND retry_attempt <= max_retries),
    start_at TEXT,
    end_at TEXT,
    duration_seconds REAL CHECK (duration_seconds >= 0),
    return_code INTEGER,
    log_id TEXT REFERENCES logs(id) ON DELETE SET NULL,
    message TEXT NOT NULL DEFAULT '' CHECK (length(message) <= 12000),
    stop_requested INTEGER NOT NULL DEFAULT 0 CHECK (stop_requested IN (0,1)),
    slot_released INTEGER NOT NULL DEFAULT 0 CHECK (slot_released IN (0,1)),
    process_identity_json TEXT CHECK (json_valid(process_identity_json) AND json_type(process_identity_json) = 'object'),
    created_at TEXT NOT NULL,
    CHECK (slot_released = 0 OR status IN ('success','failed','timeout','stopped','start_failed','unknown'))
) STRICT;
CREATE UNIQUE INDEX runs_occupied_task ON runs(task_id) WHERE task_id IS NOT NULL AND slot_released = 0;
CREATE INDEX runs_time ON runs(created_at DESC,id DESC);
CREATE INDEX runs_task_time ON runs(task_id,created_at DESC,id DESC);
CREATE INDEX runs_status_time ON runs(status,created_at DESC,id DESC);
CREATE INDEX runs_log ON runs(log_id);
CREATE TRIGGER tasks_occupied BEFORE DELETE ON tasks BEGIN
    SELECT RAISE(ABORT,'task execution is not released') WHERE EXISTS (SELECT 1 FROM runs WHERE task_id = OLD.id AND slot_released = 0);
END;

CREATE TABLE operations (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    principal TEXT NOT NULL CHECK (length(principal) > 0),
    idempotency_key TEXT NOT NULL CHECK (length(idempotency_key) = 32 AND idempotency_key NOT GLOB '*[^0-9a-f]*'),
    kind TEXT NOT NULL CHECK (length(kind) > 0),
    resource_type TEXT NOT NULL,
    resource_id TEXT,
    intent_hash TEXT NOT NULL CHECK (length(intent_hash) = 64 AND intent_hash NOT GLOB '*[^0-9a-f]*'),
    state TEXT NOT NULL CHECK (state IN ('prepared','accepted','running','succeeded','failed','cancelled','partial','unknown','rejected')),
    result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(result_json) AND json_type(result_json) = 'object'),
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (principal,idempotency_key)
) STRICT;
CREATE INDEX operations_principal_time ON operations(principal,created_at DESC,id DESC);
CREATE INDEX operations_state_time ON operations(state,created_at DESC,id DESC);

CREATE TABLE operation_events (
    operation_id TEXT NOT NULL REFERENCES operations(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL CHECK (seq > 0),
    phase TEXT NOT NULL,
    state TEXT NOT NULL,
    diagnostic_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(diagnostic_json) AND json_type(diagnostic_json) = 'object'),
    created_at TEXT NOT NULL,
    PRIMARY KEY (operation_id,seq)
) STRICT;
CREATE TRIGGER operation_events_sequence BEFORE INSERT ON operation_events BEGIN
    SELECT RAISE(ABORT,'operation event sequence is not append-only') WHERE NEW.seq != coalesce((SELECT max(seq) + 1 FROM operation_events WHERE operation_id = NEW.operation_id),1);
END;
CREATE TRIGGER operation_events_immutable BEFORE UPDATE ON operation_events BEGIN
    SELECT RAISE(ABORT,'operation events are immutable');
END;
CREATE TRIGGER operation_events_no_delete BEFORE DELETE ON operation_events WHEN EXISTS (SELECT 1 FROM operations WHERE id = OLD.operation_id) BEGIN
    SELECT RAISE(ABORT,'operation events belong to the original request');
END;

CREATE TABLE jobs (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    kind TEXT NOT NULL CHECK (length(kind) > 0),
    operation_id TEXT REFERENCES operations(id) ON DELETE RESTRICT,
    resource_type TEXT NOT NULL,
    resource_id TEXT,
    status TEXT NOT NULL CHECK (length(status) > 0),
    log_id TEXT REFERENCES logs(id) ON DELETE SET NULL,
    progress_json TEXT CHECK (json_valid(progress_json) AND json_type(progress_json) = 'object'),
    result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(result_json) AND json_type(result_json) = 'object'),
    cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK (cancel_requested IN (0,1)),
    retry_of TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX jobs_operation ON jobs(operation_id,id);
CREATE INDEX jobs_status_time ON jobs(status,created_at DESC,id DESC);
CREATE INDEX jobs_kind_time ON jobs(kind,created_at DESC,id DESC);
CREATE INDEX jobs_retry ON jobs(retry_of);
CREATE INDEX jobs_log ON jobs(log_id);

CREATE TABLE deliveries (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    channel_id TEXT REFERENCES notification_channels(id) ON DELETE SET NULL,
    channel_snapshot_json TEXT NOT NULL CHECK (json_valid(channel_snapshot_json) AND json_type(channel_snapshot_json) = 'object'),
    job_id TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
    attempt INTEGER NOT NULL DEFAULT 1 CHECK (attempt > 0),
    status TEXT NOT NULL CHECK (length(status) > 0),
    result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(result_json) AND json_type(result_json) = 'object'),
    diagnostic TEXT NOT NULL DEFAULT '' CHECK (length(diagnostic) <= 12000),
    retry_of TEXT REFERENCES deliveries(id) ON DELETE RESTRICT,
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX deliveries_time ON deliveries(created_at DESC,id DESC);
CREATE INDEX deliveries_channel ON deliveries(channel_id,created_at DESC,id DESC);
CREATE INDEX deliveries_job ON deliveries(job_id);
CREATE INDEX deliveries_retry ON deliveries(retry_of);

CREATE TABLE proxy_checks (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    proxy_id TEXT REFERENCES proxies(id) ON DELETE SET NULL,
    proxy_snapshot_json TEXT NOT NULL CHECK (json_valid(proxy_snapshot_json) AND json_type(proxy_snapshot_json) = 'object'),
    job_id TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
    attempt INTEGER NOT NULL DEFAULT 1 CHECK (attempt > 0),
    status TEXT NOT NULL CHECK (length(status) > 0),
    result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(result_json) AND json_type(result_json) = 'object'),
    diagnostic TEXT NOT NULL DEFAULT '' CHECK (length(diagnostic) <= 12000),
    retry_of TEXT REFERENCES proxy_checks(id) ON DELETE RESTRICT,
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX proxy_checks_time ON proxy_checks(created_at DESC,id DESC);
CREATE INDEX proxy_checks_proxy ON proxy_checks(proxy_id,created_at DESC,id DESC);
CREATE INDEX proxy_checks_job ON proxy_checks(job_id);
CREATE INDEX proxy_checks_retry ON proxy_checks(retry_of);

CREATE TABLE backups (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    job_id TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
    relative_path TEXT CHECK (length(relative_path) > 0 AND substr(relative_path,1,1) != '/' AND instr(relative_path,':') = 0 AND instr(relative_path,'\') = 0 AND instr(relative_path,char(0)) = 0 AND instr('/'||relative_path||'/','/../') = 0 AND instr('/'||relative_path||'/','/./') = 0),
    sha256 TEXT CHECK (length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*'),
    size INTEGER CHECK (size >= 0),
    items_json TEXT NOT NULL CHECK (json_valid(items_json) AND json_type(items_json) = 'array' AND json_array_length(items_json) BETWEEN 1 AND 4),
    include_secrets INTEGER NOT NULL DEFAULT 0 CHECK (include_secrets IN (0,1)),
    software_version TEXT NOT NULL,
    schema_version INTEGER NOT NULL CHECK (schema_version >= 0),
    status TEXT NOT NULL CHECK (length(status) > 0),
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX backups_time ON backups(created_at DESC,id DESC);
CREATE INDEX backups_job ON backups(job_id);

CREATE TABLE preflights (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    job_id TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
    archive_sha256 TEXT NOT NULL CHECK (length(archive_sha256) = 64 AND archive_sha256 NOT GLOB '*[^0-9a-f]*'),
    target_identity TEXT NOT NULL,
    target_schema INTEGER NOT NULL CHECK (target_schema >= 0),
    items_json TEXT NOT NULL CHECK (json_valid(items_json) AND json_type(items_json) = 'array' AND json_array_length(items_json) BETWEEN 1 AND 4),
    size INTEGER NOT NULL CHECK (size >= 0 AND size <= 536870912),
    expanded_bytes INTEGER NOT NULL DEFAULT 0 CHECK (expanded_bytes BETWEEN 0 AND 2147483648),
    entries INTEGER NOT NULL DEFAULT 0 CHECK (entries BETWEEN 0 AND 10000),
    status TEXT NOT NULL CHECK (length(status) > 0),
    warnings_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(warnings_json) AND json_type(warnings_json) = 'array'),
    errors_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(errors_json) AND json_type(errors_json) = 'array'),
    expires_at TEXT NOT NULL,
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX preflights_expiry ON preflights(expires_at,id);
CREATE INDEX preflights_job ON preflights(job_id);

CREATE TABLE restores (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    preflight_id TEXT NOT NULL UNIQUE REFERENCES preflights(id) ON DELETE RESTRICT,
    job_id TEXT REFERENCES jobs(id) ON DELETE RESTRICT,
    items_json TEXT NOT NULL CHECK (json_valid(items_json) AND json_type(items_json) = 'array' AND json_array_length(items_json) BETWEEN 1 AND 4),
    status TEXT NOT NULL CHECK (length(status) > 0),
    data_committed INTEGER NOT NULL DEFAULT 0 CHECK (data_committed IN (0,1)),
    scripts_committed INTEGER NOT NULL DEFAULT 0 CHECK (scripts_committed IN (0,1)),
    scheduler_apply_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(scheduler_apply_json) AND json_type(scheduler_apply_json) = 'object'),
    dependency_apply_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(dependency_apply_json) AND json_type(dependency_apply_json) = 'object'),
    directory_recovery_required INTEGER NOT NULL DEFAULT 0 CHECK (directory_recovery_required IN (0,1)),
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX restores_status_time ON restores(status,created_at DESC,id DESC);
CREATE INDEX restores_job ON restores(job_id);

CREATE TABLE maintenance_records (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    resource_type TEXT NOT NULL,
    resource_id TEXT,
    phase TEXT NOT NULL,
    journal_path TEXT CHECK (length(journal_path) > 0 AND substr(journal_path,1,1) != '/' AND instr(journal_path,':') = 0 AND instr(journal_path,'\') = 0 AND instr(journal_path,char(0)) = 0 AND instr('/'||journal_path||'/','/../') = 0 AND instr('/'||journal_path||'/','/./') = 0),
    journal_sha256 TEXT CHECK (length(journal_sha256) = 64 AND journal_sha256 NOT GLOB '*[^0-9a-f]*'),
    manual_checks_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(manual_checks_json) AND json_type(manual_checks_json) = 'array'),
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX maintenance_resource ON maintenance_records(resource_type,resource_id,id);

CREATE TABLE migration_runs (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    source_manifest_sha256 TEXT NOT NULL CHECK (length(source_manifest_sha256) = 64 AND source_manifest_sha256 NOT GLOB '*[^0-9a-f]*'),
    target_schema INTEGER NOT NULL CHECK (target_schema >= 0),
    statistics_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(statistics_json) AND json_type(statistics_json) = 'object'),
    warnings_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(warnings_json) AND json_type(warnings_json) = 'array'),
    errors_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(errors_json) AND json_type(errors_json) = 'array'),
    phase TEXT NOT NULL,
    version TEXT NOT NULL CHECK (length(version) = 64 AND version NOT GLOB '*[^0-9a-f]*'),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (source_manifest_sha256,target_schema)
) STRICT;

CREATE TABLE legacy_records (
    migration_id TEXT NOT NULL REFERENCES migration_runs(id) ON DELETE RESTRICT,
    source_type TEXT NOT NULL CHECK (length(source_type) > 0),
    source_id TEXT NOT NULL CHECK (length(source_id) > 0),
    source_json TEXT NOT NULL CHECK (json_valid(source_json)),
    diagnostic_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(diagnostic_json) AND json_type(diagnostic_json) = 'object'),
    PRIMARY KEY (migration_id,source_type,source_id)
) STRICT;
