-- Affected users rebuilt from the imported events (distinct_id = user.id).
INSERT INTO issue_users (issue_id, distinct_id, first_seen)
SELECT ce.issue_id, ce.distinct_id, min(ce.ts)
FROM crash_events ce
JOIN issues i ON i.id = ce.issue_id AND i.legacy_id IS NOT NULL
WHERE ce.distinct_id IS NOT NULL AND ce.distinct_id <> ''
GROUP BY ce.issue_id, ce.distinct_id
ON CONFLICT DO NOTHING
