-- DSN public key, original value: shipped apps keep their DSN.
INSERT INTO ingest_keys (key, project_id, kind, name, created_at)
SELECT lp.public_key, p.id, 'sentry', 'crashlite dsn', lp.created_at
FROM legacy_crashlite.projects lp
JOIN projects p ON p.sentry_project = lp.id::text
ON CONFLICT (key) DO NOTHING
