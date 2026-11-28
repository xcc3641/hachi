-- 崩溃分组和状态（D5）、版本。crashlite → hachi 列映射

CREATE TABLE issues (
    id                       BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    legacy_id                UUID,
    project_id               BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    short_number             BIGINT      NOT NULL CHECK (short_number > 0),
    title                    TEXT        NOT NULL,
    culprit                  TEXT,
    level                    TEXT        NOT NULL DEFAULT 'error',
    type                     TEXT        NOT NULL DEFAULT 'error',
    status                   TEXT        NOT NULL DEFAULT 'unresolved'
                                         CHECK (status IN ('unresolved', 'resolved', 'ignored')),
    substatus                TEXT,
    first_seen               TIMESTAMPTZ NOT NULL,
    last_seen                TIMESTAMPTZ NOT NULL,
    first_release            TEXT,
    last_release             TEXT,
    event_count              BIGINT      NOT NULL DEFAULT 0 CHECK (event_count >= 0),
    user_count               BIGINT      NOT NULL DEFAULT 0 CHECK (user_count >= 0),
    resolved_at              TIMESTAMPTZ,
    resolved_in_release      TEXT,
    resolved_in_next_release BOOLEAN     NOT NULL DEFAULT false,
    resolved_by              BIGINT      REFERENCES tokens (id) ON DELETE SET NULL,
    regressed_at             TIMESTAMPTZ,
    regressed_release        TEXT,
    regression_count         INTEGER     NOT NULL DEFAULT 0 CHECK (regression_count >= 0),
    ignore_until             TIMESTAMPTZ,
    ignore_count_limit       INTEGER     CHECK (ignore_count_limit > 0),
    ignore_count             INTEGER     NOT NULL DEFAULT 0 CHECK (ignore_count >= 0),
    platform                 TEXT,
    metadata                 JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(metadata) = 'object'),
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT issues_legacy_id_key UNIQUE (legacy_id),
    CONSTRAINT issues_project_short_number_key UNIQUE (project_id, short_number),
    -- substatus 只细分 unresolved：regressed = 回归后还没处理（crashlite 的 status='regressed'）。
    CONSTRAINT issues_substatus_check CHECK (substatus IS NULL OR (status = 'unresolved' AND substatus = 'regressed')),
    -- 按版本解决只对 resolved 有意义；「下个版本」是快照，必须 resolved。
    CONSTRAINT issues_resolve_in_release_check CHECK (
        (resolved_in_release IS NULL AND NOT resolved_in_next_release) OR status = 'resolved')
);
COMMENT ON TABLE issues IS '崩溃分组；短 ID = projects.short_prefix || ''-'' || short_number';
COMMENT ON COLUMN issues.legacy_id IS 'crashlite issues.id 原值（迁移用；新 issue 为 NULL）';
COMMENT ON COLUMN issues.type IS 'error / message / default …（crashlite issues.kind）';
COMMENT ON COLUMN issues.substatus IS 'NULL 或 regressed（仅 status = unresolved 时）';
COMMENT ON COLUMN issues.user_count IS '受影响用户数（精确）：issue_users 新插入一行时 +1';
COMMENT ON COLUMN issues.resolved_in_release IS '按版本解决：比它旧的事件不回归；in_next_release 时是解决那刻的最新 release 快照';
COMMENT ON COLUMN issues.resolved_by IS '谁解决的（token）；NULL = 系统 / 迁来的 / 不知道';
COMMENT ON COLUMN issues.metadata IS '异常类型、值、文件、函数等展示用信息；迁来的 crashlite issues.environment 放 metadata.environment';
COMMENT ON INDEX issues_legacy_id_key IS 'M5-1 转换 SQL 按 crashlite UUID 关联 / 幂等重跑；旧 UUID 链接';
COMMENT ON INDEX issues_project_short_number_key IS '短 ID（DEMO-26）→ issue；防重号';
CREATE INDEX issues_project_status_last_seen ON issues (project_id, status, last_seen DESC, id DESC);
COMMENT ON INDEX issues_project_status_last_seen IS '控制台 issue 列表：按状态过滤、按最近出现排序、keyset 分页';
CREATE INDEX issues_project_first_seen ON issues (project_id, first_seen DESC, id DESC);
COMMENT ON INDEX issues_project_first_seen IS '概览「新 issue」：某时间段内首次出现的 issue';

-- 一个 issue 可以有多个指纹（D5：迁来的老指纹 + hachi 算法算出的新指纹）。
CREATE TABLE issue_fingerprints (
    project_id  BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    fingerprint TEXT        NOT NULL CHECK (fingerprint <> ''),
    issue_id    BIGINT      NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    source      TEXT        NOT NULL CHECK (source IN ('computed', 'migrated', 'custom')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, fingerprint)
);
COMMENT ON TABLE issue_fingerprints IS '指纹 → issue；同项目内一个指纹只属于一个 issue';
COMMENT ON COLUMN issue_fingerprints.source IS 'computed = hachi 算法；migrated = crashlite 的 64 hex；custom = 事件自带 fingerprint 数组';
COMMENT ON INDEX issue_fingerprints_pkey IS '分组：事件指纹 → issue（崩溃流水线每个事件一次）';
CREATE INDEX issue_fingerprints_issue ON issue_fingerprints (issue_id);
COMMENT ON INDEX issue_fingerprints_issue IS 'issue 详情 / 合并：列某 issue 的全部指纹';

-- 每项目一行。取号：INSERT … ON CONFLICT DO UPDATE SET last_number = last_number + 1 RETURNING，
-- 和插 issue 在同一个事务里（回滚不留空号）。迁移照搬 last_number（有空号，不能用 max 推）。
CREATE TABLE issue_counters (
    project_id  BIGINT NOT NULL PRIMARY KEY REFERENCES projects (id) ON DELETE CASCADE,
    last_number BIGINT NOT NULL DEFAULT 0 CHECK (last_number >= 0)
);
COMMENT ON TABLE issue_counters IS '短 ID 计数器：每项目最后发出的号';
COMMENT ON INDEX issue_counters_pkey IS '取号时锁这一行';

CREATE TABLE issue_history (
    id             BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    legacy_id      UUID,
    issue_id       BIGINT      NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    kind           TEXT        NOT NULL CHECK (kind IN ('created', 'status_changed', 'regressed', 'merged')),
    from_status    TEXT,
    to_status      TEXT,
    release        TEXT,
    actor_token_id BIGINT      REFERENCES tokens (id) ON DELETE SET NULL,
    details        JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object'),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT issue_history_legacy_id_key UNIQUE (legacy_id)
);
COMMENT ON TABLE issue_history IS 'issue 状态变化流水：谁、何时、从什么到什么、关联 release';
COMMENT ON COLUMN issue_history.from_status IS '状态写法同 issues.status；regressed 记成 to_status = unresolved + kind = regressed';
COMMENT ON COLUMN issue_history.actor_token_id IS 'NULL = 系统（回归判定、迁移）';
COMMENT ON INDEX issue_history_legacy_id_key IS 'M5-1 幂等重跑（crashlite issue_history.id）';
CREATE INDEX issue_history_issue ON issue_history (issue_id, created_at);
COMMENT ON INDEX issue_history_issue IS 'issue 详情页的历史时间线';

-- 受影响用户去重：首次插入成功（ON CONFLICT DO NOTHING 返回 1 行）时 issues.user_count + 1。
CREATE TABLE issue_users (
    issue_id    BIGINT      NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    distinct_id TEXT        NOT NULL CHECK (distinct_id <> ''),
    first_seen  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (issue_id, distinct_id)
);
COMMENT ON TABLE issue_users IS '(issue, 用户) 首见时间；支撑 issues.user_count 的去重';
COMMENT ON INDEX issue_users_pkey IS '崩溃流水线判断这个用户是不是第一次碰到这个 issue';

-- 版本比较规则（semver + build，解析不了再按时间）在 Go 里（M3-3），不存排序键：
-- 规则不是全序（包名不同不可比），每项目 release 只有几十个，整表读进内存比较。
CREATE TABLE releases (
    id            BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id    BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    version       TEXT        NOT NULL CHECK (version <> ''),
    date_created  TIMESTAMPTZ NOT NULL DEFAULT now(),
    date_released TIMESTAMPTZ,
    first_event   TIMESTAMPTZ,
    last_event    TIMESTAMPTZ,
    CONSTRAINT releases_project_version_key UNIQUE (project_id, version)
);
COMMENT ON TABLE releases IS 'release 原文（如 com.example.app@1.2.0+12）；sentry-cli releases new / 首个事件时建';
COMMENT ON COLUMN releases.date_released IS 'sentry-cli releases finalize 的时间；迁来的是 crashlite deployed_at。版本解析不了时按 (date_released, date_created) 比较';
COMMENT ON INDEX releases_project_version_key IS 'release 去重 upsert；版本比较时按项目整表读';

COMMENT ON INDEX issues_pkey IS '按 id 取 issue（API / 告警）；各表 issue_id 的外键目标';
COMMENT ON INDEX issue_history_pkey IS '流水行的身份（只追加，不按它查）';
COMMENT ON INDEX releases_pkey IS '按 id 取 release（控制台详情）';
