-- Every prefix crashlite ever handed out, orphans (CRASHDEMO) included: a used prefix is never reused.
INSERT INTO short_prefixes (prefix)
SELECT prefix FROM legacy_crashlite.issue_prefixes
ON CONFLICT DO NOTHING
