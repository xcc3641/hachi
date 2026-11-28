-- open / regressed → unresolved (regressed in substatus); resolve-in-release fields only on resolved rows.
-- $1 = --since scope (NULL = all): issues seen since then, or with an event since then (issueInScope in Go).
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
       (SELECT max(h.created_at) FROM legacy_crashlite.issue_history h
         WHERE h.issue_id = i.id AND h.event_type = 'status_changed' AND h.details ->> 'to' = 'resolved'),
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
WHERE ($1::timestamptz IS NULL OR i.last_seen >= $1
       OR EXISTS (SELECT 1 FROM legacy_crashlite.events e WHERE e.issue_id = i.id AND e."timestamp" >= $1))
ON CONFLICT (legacy_id) DO NOTHING
