-- details keys checked on the real dump: status_changed has from / to / resolved_in_release; created, regressed none.
INSERT INTO issue_history (legacy_id, issue_id, kind, from_status, to_status, release, details, created_at)
SELECT h.id, hi.id, h.event_type,
       CASE WHEN h.event_type = 'regressed' THEN 'resolved' ELSE
           CASE h.details ->> 'from' WHEN 'open' THEN 'unresolved' WHEN 'regressed' THEN 'unresolved' ELSE h.details ->> 'from' END END,
       CASE WHEN h.event_type = 'regressed' THEN 'unresolved' WHEN h.event_type = 'created' THEN 'unresolved' ELSE
           CASE h.details ->> 'to' WHEN 'open' THEN 'unresolved' WHEN 'regressed' THEN 'unresolved' ELSE h.details ->> 'to' END END,
       COALESCE(h.details ->> 'release', h.details ->> 'resolved_in_release'),
       h.details || jsonb_strip_nulls(jsonb_build_object('legacy_actor_id', h.actor_id)),
       h.created_at
FROM legacy_crashlite.issue_history h
JOIN issues hi ON hi.legacy_id = h.issue_id
ON CONFLICT (legacy_id) DO NOTHING
