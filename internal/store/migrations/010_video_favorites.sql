CREATE TABLE video_favorites (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36 AND substr(id,1,4) = 'fav_' AND substr(id,5) NOT GLOB '*[^0-9a-f]*'),
    principal TEXT NOT NULL CHECK (length(principal) BETWEEN 1 AND 200),
    source_id TEXT NOT NULL CHECK (source_id = 'missav'),
    url TEXT NOT NULL CHECK (length(url) BETWEEN 19 AND 600),
    title TEXT NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (principal,source_id,url)
) STRICT;
CREATE INDEX video_favorites_principal_time ON video_favorites(principal,created_at DESC,id DESC);
