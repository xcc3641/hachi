-- M0-5: identify aliases (anon_id → distinct_id, single hop), written by the
-- people consumer, and the dictionary queries use to merge people.
CREATE TABLE IF NOT EXISTS aliases
(
    project_id  Int64,
    anon_id     String,
    distinct_id String,
    updated_at  DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(updated_at)
ORDER BY (project_id, anon_id)
COMMENT 'identify 别名（M0-5）：匿名 id → 真 id，单跳；dict_alias 的来源';

-- Source is this database's aliases table (not Postgres): no cross-database
-- credentials. CLICKHOUSE() logs in as a client, hence {{user}}/{{password}}
-- and the qualified table (rendered by the migrator, see migrate.go).
-- argMax: before a merge an anon_id may have several rows; the newest wins.
CREATE DICTIONARY IF NOT EXISTS dict_alias
(
    project_id  Int64,
    anon_id     String,
    distinct_id String
)
PRIMARY KEY project_id, anon_id
SOURCE(CLICKHOUSE(
    QUERY 'SELECT project_id, anon_id, argMax(distinct_id, updated_at) AS distinct_id FROM `{{db}}`.aliases GROUP BY project_id, anon_id'
    USER '{{user}}' PASSWORD '{{password}}'))
LIFETIME(MIN 30 MAX 60)
LAYOUT(COMPLEX_KEY_HASHED())
COMMENT '匿名 id → 真 id（M0-5），30–60 秒刷新。用法见 ch.PersonExpr';

-- Same aliases keyed by cityHash64(project_id, id): the fast path for counting
-- people (uniq / funnel / retention, ch.PersonKeyExpr against events.distinct_key).
-- dict_alias stays for showing the real distinct_id.
CREATE DICTIONARY IF NOT EXISTS dict_alias_key
(
    key        UInt64,
    person_key UInt64
)
PRIMARY KEY key
SOURCE(CLICKHOUSE(
    QUERY 'SELECT cityHash64(project_id, anon_id) AS key, cityHash64(project_id, argMax(distinct_id, updated_at)) AS person_key FROM `{{db}}`.aliases GROUP BY project_id, anon_id'
    USER '{{user}}' PASSWORD '{{password}}'))
LIFETIME(MIN 30 MAX 60)
LAYOUT(HASHED())
COMMENT '匿名 id 哈希 → 真 id 哈希（M0-5），数人用。用法见 ch.PersonKeyExpr';
