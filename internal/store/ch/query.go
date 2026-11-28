package ch

// Read-side building blocks for internal/query: property-filter fragments
// and time-zone rules.

// PersonKeyExpr is an `events` row's person as a UInt64: the anonymous id is
// mapped through dict_alias_key (single hop), anything else is already a
// person. Use it for counting and grouping people — uniq / uniqExact,
// windowFunnel, retention joins — it is 2–3× faster than PersonExpr on 30M
// rows (load tests):
//
//	SELECT uniq(` + PersonKeyExpr + `) FROM events WHERE …
//
// Two people collide only on a 64-bit cityHash collision.
const PersonKeyExpr = "dictGetOrDefault('dict_alias_key', 'person_key', distinct_key, distinct_key)"

// PersonExpr is the person's distinct_id as text: the same resolution as
// PersonKeyExpr through dict_alias. Use it where the id is shown (persons
// list, timeline), not for counting.
//
// Both dictionaries reload every 30–60 s, so an identify shows up in queries
// within a minute.
const PersonExpr = "dictGetOrDefault('dict_alias', 'distinct_id', (project_id, distinct_id), distinct_id)"

// PersonOf is PersonExpr for other column names (a joined or aliased table):
// PersonOf("e.project_id", "e.distinct_id").
func PersonOf(projectCol, distinctCol string) string {
	return "dictGetOrDefault('dict_alias', 'distinct_id', (" + projectCol + ", " + distinctCol + "), " + distinctCol + ")"
}

// PersonKeyOf is PersonKeyExpr for another distinct_key column: PersonKeyOf("e.distinct_key").
func PersonKeyOf(keyCol string) string {
	return "dictGetOrDefault('dict_alias_key', 'person_key', " + keyCol + ", " + keyCol + ")"
}
