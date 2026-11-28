-- A hachi project made earlier under the same slug (analytics went first) takes over the
-- crashlite identity: DSN project segment and short-ID prefix. Import refuses when it already
-- has hachi-native issues (checked in Go before this runs).
UPDATE projects p
SET sentry_project = lp.id::text,
    short_prefix   = lp.issue_prefix,
    settings       = jsonb_strip_nulls(jsonb_build_object(
                         'scrub_fields',   CASE WHEN cardinality(lp.scrub_fields) > 0 THEN to_jsonb(lp.scrub_fields) END,
                         'scrub_patterns', CASE WHEN lp.scrub_patterns <> '[]' THEN lp.scrub_patterns END,
                         'icon_url',       lp.icon_url)) || p.settings
FROM legacy_crashlite.projects lp
WHERE p.slug = lp.slug
  AND p.sentry_project <> lp.id::text
  AND NOT EXISTS (SELECT 1 FROM projects q WHERE q.sentry_project = lp.id::text)
