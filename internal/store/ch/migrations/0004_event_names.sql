-- M0-5: event-name dropdown. Per project, UTC day and name: count and last
-- seen. Re-delivered events are counted again (fine for a dropdown).
CREATE TABLE IF NOT EXISTS event_names
(
    project_id Int64,
    name       LowCardinality(String),
    day        Date,
    events     SimpleAggregateFunction(sum, UInt64),
    last_seen  SimpleAggregateFunction(max, DateTime64(3, 'UTC'))
)
ENGINE = AggregatingMergeTree
ORDER BY (project_id, name, day)
COMMENT '事件名下拉（M0-5）：每项目 × 名字 × UTC 日的计数和最后出现时间';

CREATE MATERIALIZED VIEW IF NOT EXISTS event_names_mv TO event_names AS
SELECT project_id, name, toDate(ts) AS day, count() AS events, max(ts) AS last_seen
FROM events
GROUP BY project_id, name, day;
