-- App 变体（D34）：一个项目里同一 App 的几个商店上架（如日文版 / 英文版）。
-- key 带上它，摄入的事件和崩溃跟着带；空 = 不分变体。
ALTER TABLE ingest_keys ADD COLUMN variant TEXT NOT NULL DEFAULT '' CHECK (variant ~ '^[a-z0-9_-]{0,32}$');
COMMENT ON COLUMN ingest_keys.variant IS 'App 变体（D34）：用这把 key 写进来的事件 / 崩溃归这个变体；空 = 不分';

ALTER TABLE crash_events ADD COLUMN variant TEXT NOT NULL DEFAULT '';
COMMENT ON COLUMN crash_events.variant IS 'App 变体（D34）：DSN key 的变体，否则按 release 的 bundle id 对项目的 variants；空 = 不知道';
