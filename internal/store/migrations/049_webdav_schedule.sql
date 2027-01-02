CREATE TABLE webdav_schedule (
    id INTEGER PRIMARY KEY CHECK (id=1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0,1)),
    daily_at TEXT NOT NULL DEFAULT '03:00',
    keep_count INTEGER NOT NULL DEFAULT 7 CHECK (keep_count>0),
    revision INTEGER NOT NULL DEFAULT 0 CHECK (revision>=0),
    last_day TEXT NOT NULL DEFAULT '',
    last_result TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(last_result))
) STRICT;
INSERT INTO webdav_schedule(id) VALUES(1);

CREATE TABLE webdav_archives (
    id INTEGER PRIMARY KEY,
    destination TEXT NOT NULL,
    name TEXT NOT NULL,
    sha256 TEXT NOT NULL,
    UNIQUE(destination,name)
) STRICT;
