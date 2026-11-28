-- 符号文件索引和附件索引。文件本体在磁盘 $HACHI_DATA_DIR 下，表里存相对路径。
-- 磁盘布局同 crashlite：debugfiles/<sentry_project>/<debug_id>.<kind>、attachments/<sentry_project>/<文件名>。

-- 契约同 crashlite docs/contract.md：key = (项目, debug_id, kind)；重复上传同一个 key 原子替换（upsert）。
CREATE TABLE debug_files (
    project_id   BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    debug_id     TEXT        NOT NULL CHECK (debug_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    kind         TEXT        NOT NULL CHECK (kind IN ('dart_elf', 'dsym', 'dart_symbol_map', 'proguard')),
    size         BIGINT      NOT NULL CHECK (size >= 0),
    checksum     TEXT        NOT NULL CHECK (checksum ~ '^[0-9a-f]{40}$'),
    object_name  TEXT,
    arch         TEXT,
    rel_path     TEXT        NOT NULL CHECK (rel_path <> '' AND left(rel_path, 1) <> '/'),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ,
    PRIMARY KEY (project_id, debug_id, kind)
);
COMMENT ON TABLE debug_files IS '符号文件索引（Dart ELF、dSYM、混淆 map、ProGuard mapping）';
COMMENT ON COLUMN debug_files.debug_id IS '规范化后的小写带横线 UUID（去掉 Breakpad age）；ProGuard 是 mapping UUID';
COMMENT ON COLUMN debug_files.checksum IS '整个文件的 SHA-1 hex（同 crashlite sha1，sentry-cli assemble 的校验和）';
COMMENT ON COLUMN debug_files.object_name IS 'assemble 请求里的 name，如 app.android-arm64.symbols；迁来的为 NULL';
COMMENT ON COLUMN debug_files.rel_path IS '相对 $HACHI_DATA_DIR，如 debugfiles/<sentry_project>/<debug_id>.<kind>';
COMMENT ON COLUMN debug_files.last_used_at IS '还原时加载过（最多每天更新一次）；保留任务据此判断 180 天没用过';
COMMENT ON INDEX debug_files_pkey IS '还原时按 (项目, debug_id, kind) 找文件；上传 upsert';
CREATE INDEX debug_files_project_created ON debug_files (project_id, created_at DESC);
COMMENT ON INDEX debug_files_project_created IS '保留任务「每项目至少留最新 30 个」；控制台 /v1/debug-files 列表';

CREATE TABLE attachments (
    id              BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id      BIGINT      NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    event_id        UUID        NOT NULL,
    filename        TEXT        NOT NULL,
    content_type    TEXT        NOT NULL DEFAULT '',
    attachment_type TEXT        NOT NULL DEFAULT 'event.attachment',
    size            BIGINT      NOT NULL CHECK (size >= 0),
    rel_path        TEXT        NOT NULL CHECK (rel_path <> '' AND left(rel_path, 1) <> '/'),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT attachments_rel_path_key UNIQUE (rel_path)
);
COMMENT ON TABLE attachments IS 'envelope 里的 attachment item 索引；和事件按 (project_id, event_id) 关联，无外键';
COMMENT ON COLUMN attachments.attachment_type IS 'Sentry attachment_type：event.attachment / event.minidump / event.view_hierarchy …';
COMMENT ON COLUMN attachments.rel_path IS '相对 $HACHI_DATA_DIR，如 attachments/<sentry_project>/<文件名>；迁来的沿用 crashlite 的 <uuid>';
COMMENT ON INDEX attachments_rel_path_key IS '一个文件一行；M5-1 幂等重跑的冲突键';
CREATE INDEX attachments_event ON attachments (project_id, event_id);
COMMENT ON INDEX attachments_event IS '事件详情列附件；随事件删';
COMMENT ON INDEX attachments_pkey IS '按 id 下载附件（GET /v1/events/{id} 里的附件链接）';
