CREATE TABLE onboarding_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    notification_state TEXT NOT NULL CHECK (notification_state IN ('pending','skipped','not_required')),
    bots_state TEXT NOT NULL CHECK (bots_state IN ('pending','skipped','not_required')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at TEXT NOT NULL
) STRICT;

INSERT INTO onboarding_state(singleton,notification_state,bots_state,revision,updated_at)
SELECT 1,
       CASE WHEN EXISTS (SELECT 1 FROM auth_admin) THEN 'not_required' ELSE 'pending' END,
       CASE WHEN EXISTS (SELECT 1 FROM auth_admin) THEN 'not_required' ELSE 'pending' END,
       1,
       strftime('%Y-%m-%dT%H:%M:%fZ','now');
