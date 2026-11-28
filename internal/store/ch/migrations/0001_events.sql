-- M0-5: analytics events. One row per event_id after merges.
-- Engine version column received_at: a re-delivered event keeps its newest copy.
-- Retention (25 months) drops whole monthly partitions; no row TTL.
-- Memory (load tests): a merge costs ~30 MiB per input part at
-- 64 JSON subcolumns, so paths beyond 64 go to shared data and a merge takes
-- at most 10 parts.
CREATE TABLE IF NOT EXISTS events
(
    project_id    Int64,
    event_id      UUID,
    ts            DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    client_ts     DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    received_at   DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    name          LowCardinality(String),
    distinct_id   String CODEC(ZSTD(1)),
    -- cityHash64(project_id, distinct_id): person counting without hashing strings; see dict_alias_key.
    distinct_key  UInt64 MATERIALIZED cityHash64(project_id, distinct_id) CODEC(ZSTD(1)),
    session_id    String CODEC(ZSTD(1)),
    platform      LowCardinality(String),
    os            LowCardinality(String),
    os_version    LowCardinality(String),
    app_version   LowCardinality(String),
    build         LowCardinality(String),
    device_model  LowCardinality(String),
    locale        LowCardinality(String),
    environment   LowCardinality(String),
    country       LowCardinality(String),
    tz_offset     Nullable(Int16),
    sdk           LowCardinality(String),
    props         JSON(max_dynamic_paths = 64) CODEC(ZSTD(1)),
    import_source LowCardinality(String),
    INDEX idx_distinct_id distinct_id TYPE bloom_filter(0.01) GRANULARITY 1
)
ENGINE = ReplacingMergeTree(received_at)
PARTITION BY toYYYYMM(ts)
ORDER BY (project_id, toDate(ts), name, event_id)
SETTINGS max_parts_to_merge_at_once = 10
COMMENT 'hachi 分析事件（M0-5）。按 event_id 去重靠后台合并';
