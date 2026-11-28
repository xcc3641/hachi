-- M0-5: property-key dropdown. kind 'event' rows come from events (name = event
-- name), kind 'person' rows from profiles (name = ''). Nested objects appear as
-- dotted paths (utm.source). type is the api.ValueType word.
CREATE TABLE IF NOT EXISTS property_keys
(
    project_id Int64,
    kind       LowCardinality(String),
    name       LowCardinality(String),
    key        String,
    type       LowCardinality(String),
    events     SimpleAggregateFunction(sum, UInt64),
    last_seen  SimpleAggregateFunction(max, DateTime64(3, 'UTC'))
)
ENGINE = AggregatingMergeTree
ORDER BY (project_id, kind, name, key, type)
COMMENT '属性键下拉（M0-5）：每项目 × 事件名 × 键 × 类型';

CREATE MATERIALIZED VIEW IF NOT EXISTS property_keys_events_mv TO property_keys AS
SELECT project_id, 'event' AS kind, name, kv.1 AS key,
       multiIf(kv.2 = 'Bool', 'bool',
               kv.2 LIKE 'Array%', 'array',
               kv.2 = 'String', 'string',
               kv.2 LIKE '%Int%' OR kv.2 LIKE 'Float%' OR kv.2 LIKE 'Decimal%', 'number',
               'string') AS type,
       count() AS events, max(ts) AS last_seen
FROM events
ARRAY JOIN JSONAllPathsWithTypes(props) AS kv
GROUP BY project_id, name, key, type;

CREATE MATERIALIZED VIEW IF NOT EXISTS property_keys_profiles_mv TO property_keys AS
SELECT project_id, 'person' AS kind, '' AS name, kv.1 AS key,
       multiIf(kv.2 = 'Bool', 'bool',
               kv.2 LIKE 'Array%', 'array',
               kv.2 = 'String', 'string',
               kv.2 LIKE '%Int%' OR kv.2 LIKE 'Float%' OR kv.2 LIKE 'Decimal%', 'number',
               'string') AS type,
       count() AS events, max(updated_at) AS last_seen
FROM profiles
ARRAY JOIN JSONAllPathsWithTypes(props) AS kv
GROUP BY project_id, key, type;
