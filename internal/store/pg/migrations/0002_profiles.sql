-- 画像真相和身份合并。合并算法乱序重放结果相同（internal/pipeline/people）。
-- 匿名用户不建 profile 行；ClickHouse 的 profiles 是这张表的投影。

CREATE TABLE profiles (
    project_id  BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    distinct_id TEXT        NOT NULL CHECK (distinct_id <> ''),
    props       JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(props) = 'object'),
    props_ts    JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(props_ts) = 'object'),
    first_seen  TIMESTAMPTZ NOT NULL,
    last_seen   TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at  TIMESTAMPTZ,
    PRIMARY KEY (project_id, distinct_id)
);
COMMENT ON TABLE profiles IS '画像真相：每个属性的生效值 + 每个属性的写入时间戳（单写者 people 消费者）';
COMMENT ON COLUMN profiles.props IS '生效的属性值；被 unset 的键不在这里，只在 props_ts 里留墓碑';
COMMENT ON COLUMN profiles.props_ts IS '键 → {"t": 毫秒, "i": 记录 id, "k": "set"|"once"|"unset"}';
COMMENT ON COLUMN profiles.first_seen IS '应用到这一行的画像操作里最小的 ts（LEAST，乱序无关）';
COMMENT ON COLUMN profiles.last_seen IS '应用到这一行的画像操作里最大的 ts（GREATEST，乱序无关）';
COMMENT ON COLUMN profiles.deleted_at IS '按用户删除的时刻；ts 不晚于它的画像操作一律丢弃';
COMMENT ON INDEX profiles_pkey IS 'people 消费者按 (项目, distinct_id) 读后改写；控制台查单人';

-- identify：匿名 id → 真 id，单跳。同一个匿名 id 被 identify 到不同的人时，ts 最小的那次赢（乱序无关）。
CREATE TABLE aliases (
    project_id  BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    anon_id     TEXT        NOT NULL CHECK (anon_id <> ''),
    distinct_id TEXT        NOT NULL CHECK (distinct_id <> ''),
    ts          TIMESTAMPTZ NOT NULL,
    record_id   UUID        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, anon_id),
    CHECK (anon_id <> distinct_id)
);
COMMENT ON TABLE aliases IS 'identify 写的单跳别名；ClickHouse 字典 dict_alias 的来源';
COMMENT ON COLUMN aliases.ts IS 'identify 记录的 ts；冲突时 (ts, record_id) 小的赢';
COMMENT ON COLUMN aliases.record_id IS 'identify 记录的 id，ts 相同时的决胜键';
CREATE INDEX aliases_person ON aliases (project_id, distinct_id);
COMMENT ON INDEX aliases_pkey IS 'identify 落库去重；查询时把匿名 id 解析成真人';
COMMENT ON INDEX aliases_person IS '按用户删除 / 用户时间线：找某人名下所有匿名 id';
