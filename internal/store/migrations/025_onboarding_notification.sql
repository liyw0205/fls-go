CREATE TABLE onboarding_state_next (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    notification_state TEXT NOT NULL CHECK (notification_state IN ('pending','skipped','not_required','configured')),
    bots_state TEXT NOT NULL CHECK (bots_state IN ('pending','skipped','not_required')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at TEXT NOT NULL,
    notification_channel_id TEXT,
    notification_channel_revision INTEGER,
    notification_job_id TEXT,
    notification_job_version TEXT,
    CHECK (
        (notification_state = 'configured' AND
         notification_channel_id IS NOT NULL AND length(notification_channel_id) BETWEEN 1 AND 200 AND
         notification_channel_revision IS NOT NULL AND notification_channel_revision > 0 AND
         notification_job_id IS NOT NULL AND length(notification_job_id) = 36 AND
         notification_job_version IS NOT NULL AND length(notification_job_version) = 64)
        OR
        (notification_state != 'configured' AND notification_channel_id IS NULL AND
         notification_channel_revision IS NULL AND notification_job_id IS NULL AND notification_job_version IS NULL)
    )
) STRICT;

INSERT INTO onboarding_state_next(singleton,notification_state,bots_state,revision,updated_at)
SELECT singleton,notification_state,bots_state,revision,updated_at FROM onboarding_state;
DROP TABLE onboarding_state;
ALTER TABLE onboarding_state_next RENAME TO onboarding_state;
