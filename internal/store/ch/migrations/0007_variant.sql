-- App variants (D34): which store listing of the App an event came
-- from (e.g. ja / en); '' = the project has none. Not in daily_users:
-- queries that filter or break down by variant read events (small projects).
ALTER TABLE events ADD COLUMN IF NOT EXISTS variant LowCardinality(String) DEFAULT '' AFTER import_source;
