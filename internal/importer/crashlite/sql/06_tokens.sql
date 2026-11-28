-- Upload tokens only (D15): hash and expires_at as they are, so CI keeps its token.
INSERT INTO tokens (token_hash, kind, role, project_ids, name, expires_at, last_used_at, created_at)
SELECT t.token_hash, 'upload', NULL, ARRAY[p.id], t.name, t.expires_at, t.last_used_at, t.created_at
FROM legacy_crashlite.api_tokens t
JOIN legacy_crashlite.crashlite_upload_tokens u ON u.token_id = t.id
JOIN projects p ON p.sentry_project = t.project_id::text
ON CONFLICT (token_hash) DO NOTHING
