-- M0-5: active-user rollup, the denominator of active users and crash-free
-- rate. Despite the name it stores UTC *hour* buckets: queries regroup hours
-- into days of the request tz (toDate(hour, tz)) and uniqMerge, so day borders
-- follow any whole-hour tz. Counts distinct_id as sent (no alias merge). Re-delivered events change nothing (uniq state).
CREATE TABLE IF NOT EXISTS daily_users
(
    project_id  Int64,
    hour        DateTime('UTC'),
    environment LowCardinality(String),
    platform    LowCardinality(String),
    app_version LowCardinality(String),
    build       LowCardinality(String),
    users       AggregateFunction(uniq, String)
)
ENGINE = AggregatingMergeTree
PARTITION BY toYYYYMM(hour)
ORDER BY (project_id, hour, environment, platform, app_version, build)
COMMENT '活跃用户小时桶（M0-5）：查询按请求时区归日再 uniqMerge';

CREATE MATERIALIZED VIEW IF NOT EXISTS daily_users_mv TO daily_users AS
SELECT project_id, toStartOfHour(toDateTime(ts)) AS hour, environment, platform, app_version, build,
       uniqState(distinct_id) AS users
FROM events
GROUP BY project_id, hour, environment, platform, app_version, build;
