-- crashlite's own 64-hex fingerprints, for traceability (hachi never computes them).
INSERT INTO issue_fingerprints (project_id, fingerprint, issue_id, source)
SELECT hi.project_id, f.fingerprint, hi.id, 'migrated'
FROM legacy_crashlite.issue_fingerprints f
JOIN issues hi ON hi.legacy_id = f.issue_id
ON CONFLICT DO NOTHING
