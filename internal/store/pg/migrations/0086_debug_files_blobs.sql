-- 符号瘦身：落盘按原始内容 SHA-256 寻址、zstd 压缩，同内容只存一份。
-- 旧行（codec = ''）照旧按 rel_path 读未压缩文件；新行 rel_path = debugfiles/blobs/<前2位>/<sha256>.zst。
ALTER TABLE debug_files
    ADD COLUMN blob_sha256 TEXT CHECK (blob_sha256 ~ '^[0-9a-f]{64}$'),
    ADD COLUMN stored_size BIGINT CHECK (stored_size >= 0),
    ADD COLUMN codec TEXT NOT NULL DEFAULT '' CHECK (codec IN ('', 'zstd'));
ALTER TABLE debug_files ADD CONSTRAINT debug_files_blob_codec
    CHECK ((codec = '') = (blob_sha256 IS NULL));
COMMENT ON COLUMN debug_files.blob_sha256 IS '原始内容的 SHA-256 hex = blob 文件名；空 = 旧布局（未压缩，rel_path 指向 debugfiles/<sentry_project>/<debug_id>.<kind>）';
COMMENT ON COLUMN debug_files.stored_size IS 'blob 落盘（压缩后）字节数；同 blob 的行相同。size 仍是原始字节数';
COMMENT ON COLUMN debug_files.codec IS 'zstd（多帧，每帧 8MiB 原始数据）；空 = 旧布局未压缩';
CREATE INDEX debug_files_blob ON debug_files (blob_sha256) WHERE blob_sha256 IS NOT NULL;
COMMENT ON INDEX debug_files_blob IS '删行时判断 blob 还有没有别的行引用；GC 扫孤儿 blob';
