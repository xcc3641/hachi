INSERT INTO releases (project_id, version, date_created, date_released, first_event, last_event)
SELECT p.id, r.version, r.created_at, r.deployed_at,
       (SELECT min(e."timestamp") FROM legacy_crashlite.events e WHERE e.project_id = r.project_id AND e.release = r.version),
       (SELECT max(e."timestamp") FROM legacy_crashlite.events e WHERE e.project_id = r.project_id AND e.release = r.version)
FROM legacy_crashlite.releases r
JOIN projects p ON p.sentry_project = r.project_id::text
ON CONFLICT (project_id, version) DO NOTHING
