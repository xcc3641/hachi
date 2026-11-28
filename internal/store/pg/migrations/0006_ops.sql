-- 告警、审计、后台任务状态、摄入计数。

CREATE TABLE alert_rules (
    id               BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name             TEXT        NOT NULL,
    enabled          BOOLEAN     NOT NULL DEFAULT true,
    trigger          TEXT        NOT NULL CHECK (trigger IN ('new_issue', 'regression', 'spike')),
    params           JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(params) = 'object'),
    channel          TEXT        NOT NULL CHECK (channel IN ('webhook', 'discord')),
    target           TEXT        NOT NULL CHECK (target ~ '^https?://'),
    cooldown_seconds INTEGER     NOT NULL DEFAULT 300 CHECK (cooldown_seconds >= 0),
    project_ids      BIGINT[]    CHECK (project_ids IS NULL OR cardinality(project_ids) > 0),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE alert_rules IS '告警规则；crashlite 的 new_or_regressed 在这里拆成 new_issue + regression 两条';
COMMENT ON COLUMN alert_rules.params IS '触发参数和过滤：spike 用 threshold / window_seconds；通用 min_level、environments';
COMMENT ON COLUMN alert_rules.target IS 'webhook / Discord webhook 地址（含密钥，不进日志）';
COMMENT ON COLUMN alert_rules.project_ids IS 'NULL = 全部项目';

CREATE TABLE alert_firings (
    id          BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    rule_id     BIGINT      NOT NULL REFERENCES alert_rules (id) ON DELETE CASCADE,
    project_id  BIGINT      REFERENCES projects (id) ON DELETE CASCADE,
    issue_id    BIGINT      REFERENCES issues (id) ON DELETE SET NULL,
    fired_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    http_status INTEGER,
    error       TEXT
);
COMMENT ON TABLE alert_firings IS '每次发送一行：冷却判定 + 发送结果排查';
CREATE INDEX alert_firings_rule_fired ON alert_firings (rule_id, fired_at DESC);
COMMENT ON INDEX alert_firings_rule_fired IS '冷却判定：这条规则（某 issue）最近一次发送时间';

CREATE TABLE audit_log (
    id             BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    actor_token_id BIGINT      REFERENCES tokens (id) ON DELETE SET NULL,
    actor          TEXT        NOT NULL,
    action         TEXT        NOT NULL,
    project_id     BIGINT,
    object_type    TEXT,
    object_id      TEXT,
    details        JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object')
);
COMMENT ON TABLE audit_log IS '审计：谁、做了什么、对什么；保留 1 年';
COMMENT ON COLUMN audit_log.actor IS '当时的可读身份快照，如 device:Alice 的 MacBook、cli:report、system';
COMMENT ON COLUMN audit_log.project_id IS '无外键：删了项目审计也要留';
CREATE INDEX audit_log_at ON audit_log (at);
COMMENT ON INDEX audit_log_at IS '控制台按时间倒序翻审计；保留任务删 1 年前的';

CREATE TABLE job_state (
    name         TEXT        PRIMARY KEY,
    cursor       JSONB       NOT NULL DEFAULT '{}',
    last_run_at  TIMESTAMPTZ,
    last_ok_at   TIMESTAMPTZ,
    last_error   TEXT,
    locked_by    TEXT,
    locked_until TIMESTAMPTZ,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE job_state IS '后台任务的游标、上次运行、租约锁（serve 和 hachi admin 互斥）';
COMMENT ON COLUMN job_state.locked_until IS '租约到期时间；抢锁：UPDATE … WHERE locked_until IS NULL OR locked_until < now() OR locked_by = 我';
COMMENT ON INDEX job_state_pkey IS '按任务名读写';

-- /v1/stats/ingest 的数据源。累加：INSERT … ON CONFLICT DO UPDATE SET n = ingest_counters.n + EXCLUDED.n。
CREATE TABLE ingest_counters (
    project_id BIGINT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    day        DATE   NOT NULL,
    kind       TEXT   NOT NULL CHECK (kind IN ('sentry_item_dropped', 'rejected', 'sdk_dropped')),
    reason     TEXT   NOT NULL,
    n          BIGINT NOT NULL CHECK (n >= 0),
    PRIMARY KEY (project_id, day, kind, reason)
);
COMMENT ON TABLE ingest_counters IS '按（项目, UTC 日, 种类, 原因）累计的摄入计数';
COMMENT ON COLUMN ingest_counters.kind IS 'sentry_item_dropped：reason = item 类型（D2）；rejected：reason = 拒收枚举（D3）；sdk_dropped：reason = sdk_stats.dropped 的键';
COMMENT ON INDEX ingest_counters_pkey IS '累加 upsert 的冲突键；/v1/stats/ingest 按项目 + 日期范围读';

COMMENT ON INDEX alert_rules_pkey IS '控制台按 id 改 / 删规则；alert_firings.rule_id 的外键目标';
COMMENT ON INDEX alert_firings_pkey IS '发送记录的身份（只追加，不按它查）';
COMMENT ON INDEX audit_log_pkey IS '审计行的身份；keyset 分页的决胜键';
