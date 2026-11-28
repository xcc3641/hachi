-- 崩溃事件：按事件 ts 按月范围分区（UTC 月），大表不加外键。
-- 没有 DEFAULT 分区：落到没建分区的月份会报 23514（no partition of relation … found for row），
-- 由写入方先调 hachi_ensure_crash_event_partitions 再重试。分区管理

CREATE TABLE crash_events (
    project_id    BIGINT      NOT NULL,
    event_id      UUID        NOT NULL,
    ts            TIMESTAMPTZ NOT NULL,
    received_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    issue_id      BIGINT,
    fingerprint   TEXT,
    release       TEXT,
    dist          TEXT,
    environment   TEXT,
    platform      TEXT,
    level         TEXT,
    distinct_id   TEXT,
    session_id    TEXT,
    os            TEXT,
    os_version    TEXT,
    device_model  TEXT,
    app_version   TEXT,
    build         TEXT,
    sdk_name      TEXT,
    sdk_version   TEXT,
    symbolication TEXT        CHECK (symbolication IN ('ok', 'partial', 'missing')),
    payload       JSONB       NOT NULL,
    PRIMARY KEY (project_id, event_id, ts)
) PARTITION BY RANGE (ts);
COMMENT ON TABLE crash_events IS '崩溃事件：提升列 + 剥过 IP 的事件原文；按 ts 的 UTC 月分区，保留期到了整月删';
COMMENT ON COLUMN crash_events.event_id IS 'Sentry event_id（32 hex）存成 UUID（D5）';
COMMENT ON COLUMN crash_events.ts IS '事件自己的 timestamp（重放不变，所以主键能去重）';
COMMENT ON COLUMN crash_events.issue_id IS 'NULL = 还没分组';
COMMENT ON COLUMN crash_events.distinct_id IS 'Sentry user.id';
COMMENT ON COLUMN crash_events.session_id IS 'tag hachi.session_id';
COMMENT ON COLUMN crash_events.symbolication IS 'ok / partial / missing；NULL = 不适用或未判定（迁来的）';
COMMENT ON INDEX crash_events_pkey IS '幂等：同一 envelope 重放两次只插一行；按 (项目, event_id) 查单个事件';
CREATE INDEX crash_events_issue_ts ON crash_events (project_id, issue_id, ts DESC);
COMMENT ON INDEX crash_events_issue_ts IS 'issue 详情的事件列表、最新事件、spike 告警窗口计数';
CREATE INDEX crash_events_person_ts ON crash_events (project_id, distinct_id, ts DESC) WHERE distinct_id IS NOT NULL;
COMMENT ON INDEX crash_events_person_ts IS '用户时间线里的崩溃；按用户删除';
CREATE INDEX crash_events_project_ts ON crash_events (project_id, ts DESC);
COMMENT ON INDEX crash_events_project_ts IS '项目崩溃事件流、按时间范围统计、导出 export/crash_events';

-- 建 [p_from 所在月, p_to 所在月] 的每个月分区（UTC），已存在的跳过。返回这次新建的分区名。
-- 事务级 advisory lock 让并发调用串行，幂等。
CREATE FUNCTION hachi_ensure_crash_event_partitions(p_from TIMESTAMPTZ, p_to TIMESTAMPTZ)
RETURNS SETOF TEXT
LANGUAGE plpgsql AS $$
DECLARE
    m     TIMESTAMP := date_trunc('month', p_from AT TIME ZONE 'UTC');
    last  TIMESTAMP := date_trunc('month', p_to AT TIME ZONE 'UTC');
    part  TEXT;
BEGIN
    IF p_from IS NULL OR p_to IS NULL OR p_from > p_to THEN
        RAISE EXCEPTION 'hachi_ensure_crash_event_partitions: bad range [%, %]', p_from, p_to;
    END IF;
    PERFORM pg_advisory_xact_lock(7526411283028488192); -- 'hachi crash_events partitions'
    WHILE m <= last LOOP
        part := 'crash_events_p' || to_char(m, 'YYYYMM');
        IF to_regclass(quote_ident(part)) IS NULL THEN
            EXECUTE format('CREATE TABLE %I PARTITION OF crash_events FOR VALUES FROM (%L) TO (%L)',
                part,
                to_char(m, 'YYYY-MM-DD') || ' 00:00:00+00',
                to_char(m + INTERVAL '1 month', 'YYYY-MM-DD') || ' 00:00:00+00');
            EXECUTE format('COMMENT ON TABLE %I IS %L', part, 'crash_events 的 UTC ' || to_char(m, 'YYYY-MM') || ' 分区');
            RETURN NEXT part;
        END IF;
        m := m + INTERVAL '1 month';
    END LOOP;
END
$$;
COMMENT ON FUNCTION hachi_ensure_crash_event_partitions(TIMESTAMPTZ, TIMESTAMPTZ) IS
    '建 crash_events 的月分区（含两端所在月，UTC），幂等；返回新建的分区名';

-- 删整个范围都早于 p_cutoff 的月分区（上界 <= p_cutoff）。返回删掉的分区名。保留任务（M3-9）调用。
CREATE FUNCTION hachi_drop_crash_event_partitions_before(p_cutoff TIMESTAMPTZ)
RETURNS SETOF TEXT
LANGUAGE plpgsql AS $$
DECLARE
    part  TEXT;
    upper TIMESTAMPTZ;
BEGIN
    IF p_cutoff IS NULL THEN
        RAISE EXCEPTION 'hachi_drop_crash_event_partitions_before: cutoff is NULL';
    END IF;
    PERFORM pg_advisory_xact_lock(7526411283028488192);
    FOR part IN
        SELECT c.relname
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        WHERE i.inhparent = 'crash_events'::regclass
          AND c.relname ~ '^crash_events_p[0-9]{6}$'
        ORDER BY c.relname
    LOOP
        upper := (to_date(substr(part, 15, 6), 'YYYYMM') + INTERVAL '1 month')::TIMESTAMP AT TIME ZONE 'UTC';
        IF upper <= p_cutoff THEN
            EXECUTE format('DROP TABLE %I', part);
            RETURN NEXT part;
        END IF;
    END LOOP;
END
$$;
COMMENT ON FUNCTION hachi_drop_crash_event_partitions_before(TIMESTAMPTZ) IS
    '删上界 <= cutoff 的 crash_events 月分区（整月都过了保留期才删）；返回删掉的分区名';
