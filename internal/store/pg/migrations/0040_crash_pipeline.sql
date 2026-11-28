-- M3-4 崩溃流水线：流水线自己丢的东西也进 ingest_counters；reprocess 按符号状态扫事件。

-- crash_dropped：流水线丢掉的 item / 记录。reason = attachment_too_large（> 1MiB）、
-- attachment_over_limit（每事件超过上限个数）、attachment_store_failed（写盘失败）、
-- bad_envelope / bad_event（队列里解不开的记录 / 事件）、bad_data（Postgres 拒收的事件）、unknown_project。
ALTER TABLE ingest_counters DROP CONSTRAINT ingest_counters_kind_check;
ALTER TABLE ingest_counters ADD CONSTRAINT ingest_counters_kind_check
    CHECK (kind IN ('sentry_item_dropped', 'rejected', 'sdk_dropped', 'crash_dropped'));
COMMENT ON COLUMN ingest_counters.kind IS 'sentry_item_dropped：reason = item 类型（D2）；rejected：reason = 拒收枚举（D3）；sdk_dropped：reason = sdk_stats.dropped 的键；crash_dropped：reason = 崩溃流水线丢弃原因';

CREATE INDEX crash_events_unsymbolicated ON crash_events (project_id, ts)
    WHERE symbolication IN ('missing', 'partial');
COMMENT ON INDEX crash_events_unsymbolicated IS 'hachi admin reprocess 默认只扫符号没还原完的事件（符号晚到）';
