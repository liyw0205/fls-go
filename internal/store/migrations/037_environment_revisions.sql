CREATE TABLE environment_retired_revisions (
    key TEXT PRIMARY KEY NOT NULL,
    revision INTEGER NOT NULL CHECK(revision > 0)
) STRICT;
