ALTER TABLE subscriptions ADD COLUMN dependence TEXT NOT NULL DEFAULT '' CHECK (length(CAST(dependence AS BLOB)) <= 2000);
