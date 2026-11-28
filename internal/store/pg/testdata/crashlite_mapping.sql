-- crashlite（legacy_crashlite schema）→ hachi 的转换草稿。M0-4 只用它证明「装得下、类型走得通、可重跑」；
-- M5-1 以它为起点写正式转换（补核对、补 issue_users 以外的统计、补日志）。逐列说明
-- 每段都幂等：靠唯一键 ON CONFLICT DO NOTHING / GREATEST。

-- 1. 前缀整表搬（含孤儿 CRASHDEMO），防撞号
INSERT INTO short_prefixes (prefix)
SELECT prefix FROM legacy_crashlite.issue_prefixes
ON CONFLICT DO NOTHING;

-- 2. 项目：UUID → sentry_project 原值；新 BIGINT id 由 identity 发
INSERT INTO projects (slug, short_prefix, sentry_project, name, settings, created_at)
SELECT lp.slug, lp.issue_prefix, lp.id::text, lp.name,
       jsonb_strip_nulls(jsonb_build_object(
           'scrub_fields',   CASE WHEN cardinality(lp.scrub_fields) > 0 THEN to_jsonb(lp.scrub_fields) END,
           'scrub_patterns', CASE WHEN lp.scrub_patterns <> '[]' THEN lp.scrub_patterns END,
           'icon_url',       lp.icon_url)),
       lp.created_at
FROM legacy_crashlite.projects lp
ON CONFLICT (sentry_project) DO NOTHING;

-- 3. DSN public key
INSERT INTO ingest_keys (key, project_id, kind, name, created_at)
SELECT lp.public_key, p.id, 'sentry', 'crashlite DSN', lp.created_at
FROM legacy_crashlite.projects lp
JOIN projects p ON p.sentry_project = lp.id::text
ON CONFLICT (key) DO NOTHING;

-- 4. 上传 token：只搬 crashlite_upload_tokens 里 join 得上的；哈希原样
INSERT INTO tokens (token_hash, kind, role, project_ids, name, expires_at, last_used_at, created_at)
SELECT t.token_hash, 'upload', NULL, ARRAY[p.id], t.name, t.expires_at, t.last_used_at, t.created_at
FROM legacy_crashlite.api_tokens t
JOIN legacy_crashlite.crashlite_upload_tokens u ON u.token_id = t.id
JOIN projects p ON p.sentry_project = t.project_id::text
ON CONFLICT (token_hash) DO NOTHING;

-- 5. 计数器照搬 last_number（有空号）
INSERT INTO issue_counters (project_id, last_number)
SELECT p.id, c.last_number
FROM legacy_crashlite.issue_counters c
JOIN projects p ON p.sentry_project = c.project_id::text
ON CONFLICT (project_id) DO UPDATE SET last_number = GREATEST(issue_counters.last_number, EXCLUDED.last_number);

-- 6. issue：UUID 主键 → BIGINT + legacy_id；open / regressed → unresolved（regressed 进 substatus）
INSERT INTO issues (legacy_id, project_id, short_number, title, level, type, status, substatus,
                    first_seen, last_seen, first_release, last_release, event_count,
                    resolved_at, resolved_in_release, resolved_in_next_release,
                    regressed_at, regressed_release, regression_count,
                    ignore_until, ignore_count_limit, ignore_count, platform, metadata, created_at)
SELECT i.id, p.id, i.short_number, i.title, i.level, i.kind,
       CASE i.status WHEN 'open' THEN 'unresolved' WHEN 'regressed' THEN 'unresolved' ELSE i.status END,
       CASE WHEN i.status = 'regressed' THEN 'regressed' END,
       i.first_seen, i.last_seen, i.first_release,
       (SELECT e.release FROM legacy_crashlite.events e
         WHERE e.issue_id = i.id AND e.release IS NOT NULL ORDER BY e."timestamp" DESC LIMIT 1),
       i.event_count,
       CASE WHEN i.status = 'resolved' THEN
           (SELECT max(h.created_at) FROM legacy_crashlite.issue_history h
             WHERE h.issue_id = i.id AND h.event_type = 'status_changed' AND h.details ->> 'to' = 'resolved') END,
       CASE WHEN i.status = 'resolved' THEN i.resolved_in_release END,
       i.status = 'resolved' AND i.resolved_in_next_release,
       i.regressed_at, i.regressed_release,
       (SELECT count(*) FROM legacy_crashlite.issue_history h WHERE h.issue_id = i.id AND h.event_type = 'regressed'),
       i.ignore_until, NULLIF(i.ignore_count_limit, 0), i.ignore_count,
       (SELECT e.platform FROM legacy_crashlite.events e
         WHERE e.issue_id = i.id ORDER BY e."timestamp" DESC LIMIT 1),
       jsonb_strip_nulls(jsonb_build_object('environment', i.environment)),
       i.created_at
FROM legacy_crashlite.issues i
JOIN projects p ON p.sentry_project = i.project_id::text
ON CONFLICT (legacy_id) DO NOTHING;

-- 7. 指纹：crashlite 的 64 hex 登记成 migrated；hachi 算法的新指纹由 M5-1 回放时追加（D5）
INSERT INTO issue_fingerprints (project_id, fingerprint, issue_id, source)
SELECT hi.project_id, f.fingerprint, hi.id, 'migrated'
FROM legacy_crashlite.issue_fingerprints f
JOIN issues hi ON hi.legacy_id = f.issue_id
ON CONFLICT DO NOTHING;

-- 8. 历史：details 的键名 M5-1 先用 SELECT DISTINCT jsonb_object_keys(details) 核实
INSERT INTO issue_history (legacy_id, issue_id, kind, from_status, to_status, release, details, created_at)
SELECT h.id, hi.id, h.event_type,
       CASE h.details ->> 'from' WHEN 'open' THEN 'unresolved' WHEN 'regressed' THEN 'unresolved' ELSE h.details ->> 'from' END,
       CASE h.details ->> 'to'   WHEN 'open' THEN 'unresolved' WHEN 'regressed' THEN 'unresolved' ELSE h.details ->> 'to' END,
       COALESCE(h.details ->> 'release', h.details ->> 'resolved_in_release'),
       h.details || jsonb_strip_nulls(jsonb_build_object('legacy_actor_id', h.actor_id)),
       h.created_at
FROM legacy_crashlite.issue_history h
JOIN issues hi ON hi.legacy_id = h.issue_id
ON CONFLICT (legacy_id) DO NOTHING;

-- 9. release：deployed_at → date_released；first/last_event 从事件推
INSERT INTO releases (project_id, version, date_created, date_released, first_event, last_event)
SELECT p.id, r.version, r.created_at, r.deployed_at,
       (SELECT min(e."timestamp") FROM legacy_crashlite.events e WHERE e.project_id = r.project_id AND e.release = r.version),
       (SELECT max(e."timestamp") FROM legacy_crashlite.events e WHERE e.project_id = r.project_id AND e.release = r.version)
FROM legacy_crashlite.releases r
JOIN projects p ON p.sentry_project = r.project_id::text
ON CONFLICT (project_id, version) DO NOTHING;

-- 10. 崩溃事件：先建覆盖的分区；event_id 32 hex → UUID；剥 user.ip_address
SELECT hachi_ensure_crash_event_partitions(min("timestamp"), max("timestamp"))
FROM legacy_crashlite.events HAVING count(*) > 0;

INSERT INTO crash_events (project_id, event_id, ts, received_at, issue_id, fingerprint, release, dist, environment,
                          platform, level, distinct_id, session_id, os, os_version, device_model, app_version, build,
                          sdk_name, sdk_version, symbolication, payload)
SELECT p.id, e.event_id::uuid, e."timestamp", e.received_at, hi.id, e.fingerprint, e.release,
       e.payload ->> 'dist', e.environment, e.platform, e.level,
       e.payload -> 'user' ->> 'id',
       COALESCE(
           CASE WHEN jsonb_typeof(e.payload -> 'tags') = 'object' THEN e.payload -> 'tags' ->> 'hachi.session_id' END,
           (SELECT t ->> 1 FROM jsonb_array_elements(
                CASE WHEN jsonb_typeof(e.payload -> 'tags') = 'array' THEN e.payload -> 'tags' ELSE '[]' END) t
             WHERE t ->> 0 = 'hachi.session_id' LIMIT 1)),
       e.payload -> 'contexts' -> 'os' ->> 'name',
       e.payload -> 'contexts' -> 'os' ->> 'version',
       e.payload -> 'contexts' -> 'device' ->> 'model',
       e.payload -> 'contexts' -> 'app' ->> 'app_version',
       e.payload -> 'contexts' -> 'app' ->> 'app_build',
       e.payload -> 'sdk' ->> 'name',
       e.payload -> 'sdk' ->> 'version',
       NULL,
       e.payload #- '{user,ip_address}'
FROM legacy_crashlite.events e
JOIN projects p ON p.sentry_project = e.project_id::text
LEFT JOIN issues hi ON hi.legacy_id = e.issue_id
WHERE e.event_id IS NOT NULL
ON CONFLICT DO NOTHING;

-- 11. 受影响用户（distinct_id = user.id），再回填 user_count
INSERT INTO issue_users (issue_id, distinct_id, first_seen)
SELECT issue_id, distinct_id, min(ts)
FROM crash_events
WHERE issue_id IS NOT NULL AND distinct_id IS NOT NULL
GROUP BY issue_id, distinct_id
ON CONFLICT DO NOTHING;

UPDATE issues i SET user_count = u.n
FROM (SELECT issue_id, count(*) AS n FROM issue_users GROUP BY issue_id) u
WHERE u.issue_id = i.id AND i.user_count <> u.n;

-- 12. 符号文件索引：磁盘布局不变，rel_path 按 crashlite 的规则拼
INSERT INTO debug_files (project_id, debug_id, kind, size, checksum, rel_path, created_at, last_used_at)
SELECT p.id, d.debug_id, d.kind, d.size, d.sha1,
       'debugfiles/' || d.project_id || '/' || d.debug_id || '.' || d.kind,
       d.created_at, d.last_used_at
FROM legacy_crashlite.crashlite_debug_files d
JOIN projects p ON p.sentry_project = d.project_id::text
ON CONFLICT DO NOTHING;

-- 13. 附件索引：文件名是 crashlite 附件 UUID
INSERT INTO attachments (project_id, event_id, filename, content_type, attachment_type, size, rel_path, created_at)
SELECT p.id, a.event_id::uuid, a.filename, a.content_type, COALESCE(NULLIF(a.attachment_type, ''), 'event.attachment'),
       a.size, 'attachments/' || a.project_id || '/' || a.id, a.created_at
FROM legacy_crashlite.crashlite_attachments a
JOIN projects p ON p.sentry_project = a.project_id::text
ON CONFLICT (rel_path) DO NOTHING;
