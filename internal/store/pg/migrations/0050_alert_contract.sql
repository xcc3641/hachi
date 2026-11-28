-- M3-7（D11）：alert_rules 对齐 pkg/api 的 AlertRule 契约；alert_firings 记触发类型和发送结果。
-- 没有存量数据（hachi 还没上线，crashlite 的规则手工重建），直接 ALTER。

-- 触发：regression → regressed，加 new_or_regressed（一条规则管两种，不再拆两条）。
ALTER TABLE alert_rules DROP CONSTRAINT alert_rules_trigger_check;
UPDATE alert_rules SET trigger = 'regressed' WHERE trigger = 'regression';
ALTER TABLE alert_rules ADD CONSTRAINT alert_rules_trigger_check
    CHECK (trigger IN ('new_issue', 'regressed', 'new_or_regressed', 'spike'));

-- 通道：channel webhook|discord → format json|discord；target → webhook_url。
ALTER TABLE alert_rules DROP CONSTRAINT alert_rules_channel_check;
ALTER TABLE alert_rules RENAME COLUMN channel TO format;
UPDATE alert_rules SET format = 'json' WHERE format = 'webhook';
ALTER TABLE alert_rules ADD CONSTRAINT alert_rules_format_check CHECK (format IN ('json', 'discord'));
ALTER TABLE alert_rules ALTER COLUMN format SET DEFAULT 'json';
ALTER TABLE alert_rules RENAME COLUMN target TO webhook_url;

-- 过滤和突增参数从 params 提成列（params 留着不用，给以后的扩展）。
ALTER TABLE alert_rules
    ADD COLUMN min_level       TEXT     CHECK (min_level IN ('debug', 'info', 'warning', 'error', 'fatal')),
    ADD COLUMN environments    TEXT[]   CHECK (environments IS NULL OR cardinality(environments) > 0),
    ADD COLUMN spike_threshold BIGINT   CHECK (spike_threshold IS NULL OR spike_threshold > 0),
    ADD COLUMN spike_window_ms BIGINT   CHECK (spike_window_ms IS NULL OR spike_window_ms > 0),
    ADD CONSTRAINT alert_rules_spike_params
        CHECK (trigger <> 'spike' OR (spike_threshold IS NOT NULL AND spike_window_ms IS NOT NULL));

COMMENT ON TABLE alert_rules IS '告警规则（pkg/api AlertRule）；new_or_regressed 一条规则管新 issue 和回归';
COMMENT ON COLUMN alert_rules.format IS 'json = hachi 通用 payload；discord = Discord webhook embed';
COMMENT ON COLUMN alert_rules.webhook_url IS 'webhook 地址（含密钥，不进日志、不进审计，接口返回时打码只露主机）';
COMMENT ON COLUMN alert_rules.params IS '保留：0050 之后过滤和突增参数都是独立列';
COMMENT ON COLUMN alert_rules.cooldown_seconds IS '冷却：同一（规则, issue, 触发类型）在这段时间内只发一次；接口里是 cooldown_ms';
COMMENT ON COLUMN alert_rules.min_level IS 'issue 级别下限（含）：fatal > error > warning > info > debug；NULL = 不限';
COMMENT ON COLUMN alert_rules.environments IS '事件环境白名单；NULL = 全部';
COMMENT ON COLUMN alert_rules.spike_threshold IS 'spike：窗口内同一 issue 的事件数 ≥ 这个值才触发';
COMMENT ON COLUMN alert_rules.spike_window_ms IS 'spike：窗口长度（毫秒）';

-- 发送记录：一次触发一行，先插 pending（冷却靠它），发完改 sent / failed。
ALTER TABLE alert_firings
    ADD COLUMN kind        TEXT        NOT NULL DEFAULT 'new_issue' CHECK (kind IN ('new_issue', 'regressed', 'spike', 'test')),
    ADD COLUMN status      TEXT        NOT NULL DEFAULT 'sent' CHECK (status IN ('pending', 'sent', 'failed')),
    ADD COLUMN attempts    INTEGER     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    ADD COLUMN event_id    UUID,
    ADD COLUMN finished_at TIMESTAMPTZ;
ALTER TABLE alert_firings ALTER COLUMN kind DROP DEFAULT;
ALTER TABLE alert_firings ALTER COLUMN status SET DEFAULT 'pending';

COMMENT ON COLUMN alert_firings.kind IS '这次是哪种触发：new_issue / regressed / spike / test（hachi admin alert test）';
COMMENT ON COLUMN alert_firings.status IS 'pending = 已排队（冷却从这一刻算）；sent = 2xx；failed = 重试用完或不可重试';
COMMENT ON COLUMN alert_firings.attempts IS '发了几次（含重试）';
COMMENT ON COLUMN alert_firings.http_status IS '最后一次的 HTTP 状态；连不上为 NULL';
COMMENT ON COLUMN alert_firings.error IS '最后一次失败的原因（不含 webhook 地址）';
COMMENT ON COLUMN alert_firings.event_id IS '触发它的事件（spike 是窗口里最新一条）';

CREATE INDEX alert_firings_cooldown ON alert_firings (rule_id, issue_id, kind, fired_at DESC);
COMMENT ON INDEX alert_firings_cooldown IS '冷却判定：这条规则对这个 issue 的这种触发最近一次是什么时候（重启后照样生效）';
CREATE INDEX alert_firings_fired ON alert_firings (fired_at);
COMMENT ON INDEX alert_firings_fired IS '保留任务删 90 天前的发送记录';
