-- last_number as is (short IDs have gaps, max(short_number) would be wrong); only moves forward.
INSERT INTO issue_counters (project_id, last_number)
SELECT p.id, c.last_number
FROM legacy_crashlite.issue_counters c
JOIN projects p ON p.sentry_project = c.project_id::text
ON CONFLICT (project_id) DO UPDATE SET last_number = EXCLUDED.last_number
WHERE issue_counters.last_number < EXCLUDED.last_number
