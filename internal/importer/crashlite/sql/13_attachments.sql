-- crashlite names the file after the attachment UUID: attachments/<project uuid>/<id>.
-- $1 = --since scope (NULL = all): attachments received since then.
INSERT INTO attachments (project_id, event_id, filename, content_type, attachment_type, size, rel_path, created_at)
SELECT p.id, a.event_id::uuid, a.filename, a.content_type, COALESCE(NULLIF(a.attachment_type, ''), 'event.attachment'),
       a.size, 'attachments/' || a.project_id || '/' || a.id, a.created_at
FROM legacy_crashlite.crashlite_attachments a
JOIN projects p ON p.sentry_project = a.project_id::text
WHERE $1::timestamptz IS NULL OR a.created_at >= $1
ON CONFLICT (rel_path) DO NOTHING
