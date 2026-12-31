-- Instance-wide history retention for execution records and background jobs.
-- history_days = 0 keeps the current behaviour of never deleting history; any
-- other value lets the hourly janitor drop terminal run/job evidence older than
-- the cutoff. Unreleased or unknown executions are never candidates, so the
-- last_test style evidence needed to reconcile an unknown result survives.
CREATE TABLE cleanup_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    history_days INTEGER NOT NULL DEFAULT 0 CHECK (history_days BETWEEN 0 AND 3650),
    last_result_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(last_result_json) AND json_type(last_result_json) = 'object'),
    revision INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0),
    updated_at TEXT NOT NULL
) STRICT;
