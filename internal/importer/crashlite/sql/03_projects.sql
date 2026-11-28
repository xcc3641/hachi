-- New projects: sentry_project = crashlite project UUID (the DSN segment), id from identity.
INSERT INTO projects (slug, short_prefix, sentry_project, name, settings, created_at)
SELECT lp.slug, lp.issue_prefix, lp.id::text, lp.name,
       jsonb_strip_nulls(jsonb_build_object(
           'scrub_fields',   CASE WHEN cardinality(lp.scrub_fields) > 0 THEN to_jsonb(lp.scrub_fields) END,
           'scrub_patterns', CASE WHEN lp.scrub_patterns <> '[]' THEN lp.scrub_patterns END,
           'icon_url',       lp.icon_url)),
       lp.created_at
FROM legacy_crashlite.projects lp
WHERE NOT EXISTS (SELECT 1 FROM projects q WHERE q.slug = lp.slug)
ON CONFLICT (sentry_project) DO NOTHING
