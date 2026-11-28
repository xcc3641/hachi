-- M6-1 按用户删除的墓碑：删掉的每个 id（给定 id + 名下匿名 id）一行，只存 SHA-256，不存原值。
-- people 应用器看到 ts <= deleted_at 的画像操作 / identify 一律丢弃（队列里没消费完的旧记录不会把人「复活」）；
-- ts 晚于 deleted_at 的操作照常生效（用户回来了，画像从零开始）。
CREATE TABLE deleted_users (
    project_id BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    id_sha256  TEXT        NOT NULL CHECK (id_sha256 ~ '^[0-9a-f]{64}$'),
    deleted_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (project_id, id_sha256)
);
COMMENT ON TABLE deleted_users IS '按用户删除（hachi admin delete-user）的墓碑；people 应用器据此丢弃删除之前的画像操作';
COMMENT ON COLUMN deleted_users.id_sha256 IS 'lower(hex(sha256(distinct_id 或匿名 id)))；原 id 不落库';
COMMENT ON COLUMN deleted_users.deleted_at IS '最近一次删除的时刻；ts 不晚于它的画像操作 / identify 丢弃';
COMMENT ON INDEX deleted_users_pkey IS 'people 应用器按 (项目, id 哈希) 查墓碑；重复删除 upsert';
