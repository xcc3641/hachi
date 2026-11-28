-- M0-5: projection of the Postgres profiles (the truth lives there).
-- Written whole on every change; is_deleted = 1 rows disappear under FINAL.
CREATE TABLE IF NOT EXISTS profiles
(
    project_id  Int64,
    distinct_id String,
    props       JSON(max_dynamic_paths = 64) CODEC(ZSTD(1)),
    first_seen  DateTime64(3, 'UTC'),
    last_seen   DateTime64(3, 'UTC'),
    is_deleted  UInt8,
    updated_at  DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(updated_at, is_deleted)
ORDER BY (project_id, distinct_id)
COMMENT 'Postgres 画像的投影（M0-5），给 join / 人群过滤用';
