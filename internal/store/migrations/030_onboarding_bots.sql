CREATE TABLE onboarding_state_next (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    notification_state TEXT NOT NULL CHECK (notification_state IN ('pending','skipped','not_required','configured')),
    bots_state TEXT NOT NULL CHECK (bots_state IN ('pending','skipped','not_required','configured')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at TEXT NOT NULL,
    notification_channel_id TEXT,
    notification_channel_revision INTEGER,
    notification_job_id TEXT,
    notification_job_version TEXT,
    bot_kind TEXT,
    bot_revision INTEGER,
    bot_binding_id TEXT,
    bot_test_id TEXT,
    bot_test_version TEXT,
    CHECK (
        (notification_state = 'configured' AND
         notification_channel_id IS NOT NULL AND length(notification_channel_id) BETWEEN 1 AND 200 AND
         notification_channel_revision IS NOT NULL AND notification_channel_revision > 0 AND
         notification_job_id IS NOT NULL AND length(notification_job_id) = 36 AND
         notification_job_version IS NOT NULL AND length(notification_job_version) = 64)
        OR
        (notification_state != 'configured' AND notification_channel_id IS NULL AND
         notification_channel_revision IS NULL AND notification_job_id IS NULL AND notification_job_version IS NULL)
    ),
    CHECK (
        (bots_state = 'configured' AND
         bot_kind IS NOT NULL AND bot_kind IN ('telegram','qq','onebot-v11') AND
         bot_revision IS NOT NULL AND bot_revision > 0 AND
         bot_binding_id IS NOT NULL AND length(bot_binding_id) = 40 AND
         bot_test_id IS NOT NULL AND length(bot_test_id) = 36 AND
         bot_test_version IS NOT NULL AND length(bot_test_version) = 64)
        OR
        (bots_state != 'configured' AND bot_kind IS NULL AND bot_revision IS NULL AND
         bot_binding_id IS NULL AND bot_test_id IS NULL AND bot_test_version IS NULL)
    )
) STRICT;

INSERT INTO onboarding_state_next(singleton,notification_state,bots_state,revision,updated_at,
                                  notification_channel_id,notification_channel_revision,notification_job_id,notification_job_version)
SELECT singleton,notification_state,bots_state,revision,updated_at,
       notification_channel_id,notification_channel_revision,notification_job_id,notification_job_version
FROM onboarding_state;
DROP TABLE onboarding_state;
ALTER TABLE onboarding_state_next RENAME TO onboarding_state;
