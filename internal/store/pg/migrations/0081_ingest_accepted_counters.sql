-- M6 小修：/v1/stats/ingest 的 batch_accepted / sentry_events / sentry_attachments 要有数据源。
-- batch_accepted：reason = records（/v1/batch 收下进队列的记录条数）；
-- sentry_accepted：reason = event / attachment（envelope 里收下进队列的 item 个数）。
ALTER TABLE ingest_counters DROP CONSTRAINT ingest_counters_kind_check;
ALTER TABLE ingest_counters ADD CONSTRAINT ingest_counters_kind_check
    CHECK (kind IN ('sentry_item_dropped', 'rejected', 'sdk_dropped', 'crash_dropped', 'batch_accepted', 'sentry_accepted'));
COMMENT ON COLUMN ingest_counters.kind IS 'sentry_item_dropped：reason = item 类型（D2）；rejected：reason = 拒收枚举（D3）；sdk_dropped：reason = sdk_stats.dropped 的键；crash_dropped：reason = 崩溃流水线丢弃原因；batch_accepted：reason = records；sentry_accepted：reason = event / attachment';
