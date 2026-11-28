-- 项目和鉴权。
-- 身份（D1）：内部 id + slug + short_prefix + sentry_project。key / token 形态见 D8。

-- 被占用过的短 ID 前缀全表，永不删除、永不复用（含没有对应项目的孤儿前缀，如迁来的 CRASHDEMO）。
-- 新建项目先 INSERT 前缀，撞了就说明被用过。
CREATE TABLE short_prefixes (
    prefix     TEXT        PRIMARY KEY CHECK (prefix ~ '^[A-Z][A-Z0-9]{0,31}$'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE short_prefixes IS '被占用过的短 ID 前缀（永不复用，防撞号）；projects.short_prefix 引用它';

CREATE TABLE projects (
    id             BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    slug           TEXT        NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    short_prefix   TEXT        NOT NULL REFERENCES short_prefixes (prefix),
    sentry_project TEXT        NOT NULL DEFAULT gen_random_uuid()::text CHECK (sentry_project <> ''),
    name           TEXT        NOT NULL,
    platform       TEXT,
    settings       JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(settings) = 'object'),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    disabled_at    TIMESTAMPTZ,
    CONSTRAINT projects_slug_key UNIQUE (slug),
    CONSTRAINT projects_short_prefix_key UNIQUE (short_prefix),
    CONSTRAINT projects_sentry_project_key UNIQUE (sentry_project)
);
COMMENT ON TABLE projects IS '项目：唯一的隔离单位（D1）；ClickHouse 的 project_id 就是 projects.id';
COMMENT ON COLUMN projects.sentry_project IS 'DSN 里 / 后面那段；迁来的是 crashlite 项目 UUID 原值，新建默认 UUIDv4';
COMMENT ON COLUMN projects.settings IS '缺省键 = 默认值';
COMMENT ON INDEX projects_slug_key IS '控制台 / sentry-cli 按 slug 找项目';
COMMENT ON INDEX projects_short_prefix_key IS '一个前缀只属于一个项目；按短 ID 找项目';
COMMENT ON INDEX projects_sentry_project_key IS '/api/{project}/envelope/ 按项目段精确匹配';

-- App 里写死的公开 key：analytics = hk_pub_ + 32 hex；sentry = DSN public key（32 hex，沿用 crashlite 原值）。
CREATE TABLE ingest_keys (
    id           BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    key          TEXT        NOT NULL,
    project_id   BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    kind         TEXT        NOT NULL CHECK (kind IN ('analytics', 'sentry')),
    name         TEXT        NOT NULL DEFAULT '',
    disabled_at  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ,
    CONSTRAINT ingest_keys_key_key UNIQUE (key),
    CONSTRAINT ingest_keys_key_format CHECK (
        (kind = 'analytics' AND key ~ '^hk_pub_[0-9a-f]{32}$')
        OR (kind = 'sentry' AND key ~ '^[0-9a-f]{32}$'))
);
COMMENT ON TABLE ingest_keys IS '公开的摄入 key（明文）；一个项目可以有多把，可单独停用';
CREATE INDEX ingest_keys_project ON ingest_keys (project_id);
COMMENT ON INDEX ingest_keys_key_key IS '摄入鉴权：Bearer hk_pub_… / DSN public key → 项目';
COMMENT ON INDEX ingest_keys_project IS '控制台 /v1/keys 列某项目的 key';

-- 服务端只存 SHA-256。kind=device 的行就是「设备」：name 是设备名（可改），revoked_at 吊销，last_used_at 最后使用。
CREATE TABLE tokens (
    id              BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    token_hash      TEXT        NOT NULL CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    kind            TEXT        NOT NULL CHECK (kind IN ('upload', 'cli', 'device')),
    role            TEXT        CHECK (role IN ('admin', 'member', 'viewer')),
    project_ids     BIGINT[]    CHECK (project_ids IS NULL OR cardinality(project_ids) > 0),
    name            TEXT        NOT NULL DEFAULT '',
    prefix_hint     TEXT        CHECK (char_length(prefix_hint) BETWEEN 4 AND 16),
    device_platform TEXT,
    pair_code_id    BIGINT,
    expires_at      TIMESTAMPTZ,
    last_used_at    TIMESTAMPTZ,
    revoked_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT tokens_token_hash_key UNIQUE (token_hash),
    -- upload token 只能访问 /api/0/，没有角色；其余必须有角色。
    CONSTRAINT tokens_role_by_kind CHECK ((kind = 'upload') = (role IS NULL)),
    CONSTRAINT tokens_device_fields CHECK (kind = 'device' OR (device_platform IS NULL AND pair_code_id IS NULL))
);
COMMENT ON TABLE tokens IS '上传 / CLI / 设备 token（只存 SHA-256 hex）；kind=device 的行即 /v1/devices 的设备';
COMMENT ON COLUMN tokens.project_ids IS 'NULL = 全部项目；否则只能访问这些项目（无外键，项目只停用不删）';
COMMENT ON COLUMN tokens.prefix_hint IS '明文开头若干位，仅用于辨认（如 hk_dev_3f2a）';
COMMENT ON COLUMN tokens.expires_at IS 'NULL = 不过期；迁来的上传 token 照搬 crashlite 的 expires_at';
COMMENT ON INDEX tokens_token_hash_key IS '每个请求的鉴权：SHA-256(Bearer) → token';

-- 配对码：8 位、10 分钟、一次性（D8）。兑换：UPDATE … WHERE used_at IS NULL AND expires_at > now() RETURNING。
CREATE TABLE pair_codes (
    id                  BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code_hash           TEXT        NOT NULL CHECK (code_hash ~ '^[0-9a-f]{64}$'),
    role                TEXT        NOT NULL CHECK (role IN ('admin', 'member', 'viewer')),
    project_ids         BIGINT[]    CHECK (project_ids IS NULL OR cardinality(project_ids) > 0),
    device_name         TEXT,
    expires_at          TIMESTAMPTZ NOT NULL,
    used_at             TIMESTAMPTZ,
    created_by_token_id BIGINT      REFERENCES tokens (id) ON DELETE SET NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT pair_codes_code_hash_key UNIQUE (code_hash)
);
COMMENT ON TABLE pair_codes IS '一次性配对码（只存 SHA-256）；兑换成功即发一个 kind=device 的 token';
COMMENT ON COLUMN pair_codes.created_by_token_id IS '在控制台里生成的：生成者的设备 token；NULL = 服务器上 hachi admin pair';
COMMENT ON INDEX pair_codes_code_hash_key IS 'POST /v1/console/pair 按码的哈希兑换';

ALTER TABLE tokens ADD CONSTRAINT tokens_pair_code_id_fkey
    FOREIGN KEY (pair_code_id) REFERENCES pair_codes (id) ON DELETE SET NULL;
COMMENT ON COLUMN tokens.pair_code_id IS '设备 token 由哪个配对码兑换而来';

COMMENT ON INDEX short_prefixes_pkey IS '新建项目时 INSERT 撞了 = 前缀被用过；projects.short_prefix 的外键目标';
COMMENT ON INDEX projects_pkey IS '按内部 id 取项目；各表 project_id 的外键目标';
COMMENT ON INDEX ingest_keys_pkey IS '控制台按 id 改名 / 停用 key';
COMMENT ON INDEX tokens_pkey IS '控制台按 id 改名 / 吊销 token 和设备；actor 外键目标';
COMMENT ON INDEX pair_codes_pkey IS 'tokens.pair_code_id 的外键目标';
