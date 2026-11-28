-- One hk_pub_ analytics key per imported project that has none yet.
INSERT INTO ingest_keys (key, project_id, kind, name)
SELECT 'hk_pub_' || replace(gen_random_uuid()::text, '-', ''), p.id, 'analytics', p.slug || ' default'
FROM legacy_crashlite.projects lp
JOIN projects p ON p.sentry_project = lp.id::text
WHERE NOT EXISTS (SELECT 1 FROM ingest_keys k WHERE k.project_id = p.id AND k.kind = 'analytics')
