ALTER TABLE notification_channels ADD COLUMN proxy_id TEXT NOT NULL DEFAULT '' CHECK(length(CAST(proxy_id AS BLOB)) <= 200);
