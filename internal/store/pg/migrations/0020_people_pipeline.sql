-- M1-3 people 消费者：投影游标和 sdk_stats 去重。

-- aliases 的赢家会变（更早的 identify 晚到），投影到 ClickHouse 需要一个「这一行最后改的时刻」。
-- 每次写都取 GREATEST(clock_timestamp(), 旧值 + 1ms)，同一行严格递增（到毫秒），ClickHouse argMax 取到新赢家。
ALTER TABLE aliases ADD COLUMN updated_at TIMESTAMPTZ NOT NULL DEFAULT now();
COMMENT ON COLUMN aliases.updated_at IS '最后一次改这一行的时刻（单行严格递增）；投影到 ClickHouse 的游标和版本';

CREATE INDEX aliases_updated ON aliases (updated_at, project_id, anon_id);
COMMENT ON INDEX aliases_updated IS 'people 投影器按 (updated_at, 主键) keyset 扫变化的别名';

CREATE INDEX profiles_updated ON profiles (updated_at, project_id, distinct_id);
COMMENT ON INDEX profiles_updated IS 'people 投影器按 (updated_at, 主键) keyset 扫变化的画像';

-- sdk_stats 是累加，不是按属性取最大，重放会多算；按记录 id 去重，只留 7 天。
CREATE TABLE sdk_stats_seen (
    record_id  UUID        PRIMARY KEY,
    project_id BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    seen_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE sdk_stats_seen IS '已计入 ingest_counters 的 sdk_stats 记录 id（重放不多算）；people 消费者按 seen_at 删 7 天前的';
COMMENT ON INDEX sdk_stats_seen_pkey IS '插入即去重：ON CONFLICT DO NOTHING RETURNING 返回的才累加';

CREATE INDEX sdk_stats_seen_age ON sdk_stats_seen (seen_at);
COMMENT ON INDEX sdk_stats_seen_age IS '删过期去重记录';
