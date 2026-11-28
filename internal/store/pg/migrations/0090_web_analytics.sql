-- M7-1：Umami 兼容采集 POST /api/send（D29 / D30）。

-- 网站 = 项目：Umami 的 website id（UUID 原值，小写）登记成 kind = umami 的 ingest key。
ALTER TABLE ingest_keys DROP CONSTRAINT ingest_keys_kind_check;
ALTER TABLE ingest_keys ADD CONSTRAINT ingest_keys_kind_check CHECK (kind IN ('analytics', 'sentry', 'umami'));
ALTER TABLE ingest_keys DROP CONSTRAINT ingest_keys_key_format;
ALTER TABLE ingest_keys ADD CONSTRAINT ingest_keys_key_format CHECK (
    (kind = 'analytics' AND key ~ '^hk_pub_[0-9a-f]{32}$')
    OR (kind = 'sentry' AND key ~ '^[0-9a-f]{32}$')
    OR (kind = 'umami' AND key ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'));

-- 网页访客哈希的月度盐（D30）：每个 UTC 自然月一把 32 字节随机盐。进程启动时载入当月的，
-- 没有就 INSERT … ON CONFLICT DO NOTHING 后再读；早于上个月的行由服务端删除。
CREATE TABLE web_salts (
    month      DATE        PRIMARY KEY CHECK (extract(day FROM month) = 1),
    salt       BYTEA       NOT NULL CHECK (length(salt) = 32),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE web_salts IS '网页访客 id 的月度盐（D30）；只保留当月和上个月';
COMMENT ON COLUMN web_salts.month IS 'UTC 月份的 1 日';

-- /api/send 的计数：web_accepted（reason = event / identify）、web_bot（reason = bot / no_ua）、
-- web_rejected（reason = bad_request / disabled / rate_limited / too_large）。
ALTER TABLE ingest_counters DROP CONSTRAINT ingest_counters_kind_check;
ALTER TABLE ingest_counters ADD CONSTRAINT ingest_counters_kind_check
    CHECK (kind IN ('sentry_item_dropped', 'rejected', 'sdk_dropped', 'crash_dropped', 'batch_accepted', 'sentry_accepted',
                    'debugfile_ignored', 'web_accepted', 'web_bot', 'web_rejected'));
COMMENT ON COLUMN ingest_counters.kind IS 'sentry_item_dropped：reason = item 类型（D2）；rejected：reason = 拒收枚举（D3）；sdk_dropped：reason = sdk_stats.dropped 的键；crash_dropped：reason = 崩溃流水线丢弃原因；batch_accepted：reason = records；sentry_accepted：reason = event / attachment；debugfile_ignored：reason = 符号文件没存的原因（ignored_name / not_dart_elf / too_large）；web_accepted / web_bot / web_rejected：/api/send';
