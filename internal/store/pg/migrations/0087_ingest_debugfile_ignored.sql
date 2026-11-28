-- 符号瘦身：sentry-cli 上传 / 导入时「收下不存」的符号文件也计数。
-- debugfile_ignored：reason = ignored_name / not_dart_elf / too_large（debugfiles.Classify）。
ALTER TABLE ingest_counters DROP CONSTRAINT ingest_counters_kind_check;
ALTER TABLE ingest_counters ADD CONSTRAINT ingest_counters_kind_check
    CHECK (kind IN ('sentry_item_dropped', 'rejected', 'sdk_dropped', 'crash_dropped', 'batch_accepted', 'sentry_accepted', 'debugfile_ignored'));
COMMENT ON COLUMN ingest_counters.kind IS 'sentry_item_dropped：reason = item 类型（D2）；rejected：reason = 拒收枚举（D3）；sdk_dropped：reason = sdk_stats.dropped 的键；crash_dropped：reason = 崩溃流水线丢弃原因；batch_accepted：reason = records；sentry_accepted：reason = event / attachment；debugfile_ignored：reason = 符号文件没存的原因（ignored_name / not_dart_elf / too_large）';
