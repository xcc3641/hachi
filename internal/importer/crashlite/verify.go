package crashlite

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/grouping"
)

// Check is one per-project count compared between legacy_crashlite and hachi.
type Check struct {
	Project string `json:"project"`
	Item    string `json:"item"`
	Legacy  string `json:"legacy"`
	Hachi   string `json:"hachi"`
	OK      bool   `json:"ok"`
}

// Diff is one row-level difference.
type Diff struct {
	Project string `json:"project"`
	Key     string `json:"key"` // short ID, version, …
	Field   string `json:"field"`
	Legacy  string `json:"legacy"`
	Hachi   string `json:"hachi"`
}

// ReplayMiss is a crashlite event whose hachi fingerprint does not lead back
// to its old issue.
type ReplayMiss struct {
	Project     string `json:"project"`
	EventID     string `json:"event_id"`
	Issue       string `json:"issue"`     // its crashlite issue (short ID)
	MappedTo    string `json:"mapped_to"` // where hachi's lookup lands; "" = nowhere (would be a new issue)
	Fingerprint string `json:"fingerprint"`
	Variant     string `json:"variant"`
	Reason      string `json:"reason"`
}

// Replay is the C4 gate: every crashlite event looked up through hachi's
// issue_fingerprints exactly like the pipeline does (fingerprint → issue),
// without writing anything.
type Replay struct {
	Events  int          `json:"events"`
	Matched int          `json:"matched"`
	Rate    float64      `json:"rate"`
	Misses  []ReplayMiss `json:"misses"`
	// AlgorithmRate is grouping.Evaluate on the same events (fingerprint →
	// majority issue, no registration): the groupeval number.
	AlgorithmRate float64 `json:"algorithm_rate"`
	MergeErrors   int     `json:"merge_errors"`
	Splits        int     `json:"splits"`
}

// VerifyReport is the post-import check.
type VerifyReport struct {
	Checks []Check `json:"checks"`
	Diffs  []Diff  `json:"diffs"`
	Replay Replay  `json:"replay"`
	OK     bool    `json:"ok"` // every check equal, no diff, replay ≥ 99%
}

// Gate is the minimum replay rate (C4).
const Gate = 0.99

// Verify compares the imported data with legacy_crashlite and replays every
// legacy event's grouping. Read-only. dataDir is HACHI_DATA_DIR for the
// file checks ("" skips them). since (--since; zero = everything) checks only
// what an import with that Scope brings: issues in scope, events and
// attachments since then; projects, tokens, releases, prefixes and counters
// are always whole.
func Verify(ctx context.Context, pool *pgxpool.Pool, dataDir string, since time.Time) (VerifyReport, error) {
	rep := VerifyReport{Checks: []Check{}, Diffs: []Diff{}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return rep, err
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // read-only
	type proj struct {
		legacy, slug, prefix string
		id                   int64
	}
	rows, err := tx.Query(ctx, `
		SELECT lp.id::text, lp.slug, lp.issue_prefix, COALESCE(p.id, 0), COALESCE(p.slug, ''), COALESCE(p.short_prefix, ''),
		       EXISTS (SELECT 1 FROM ingest_keys k WHERE k.project_id = p.id AND k.kind = 'sentry' AND k.key = lp.public_key)
		FROM legacy_crashlite.projects lp LEFT JOIN projects p ON p.sentry_project = lp.id::text ORDER BY lp.slug`)
	if err != nil {
		return rep, err
	}
	var projects []proj
	for rows.Next() {
		var p proj
		var hSlug, hPrefix string
		var dsn bool
		if err := rows.Scan(&p.legacy, &p.slug, &p.prefix, &p.id, &hSlug, &hPrefix, &dsn); err != nil {
			rows.Close()
			return rep, err
		}
		rep.add(p.slug, "project (sentry_project = uuid)", p.legacy, map[bool]string{true: p.legacy, false: "missing"}[p.id != 0])
		rep.add(p.slug, "slug", p.slug, hSlug)
		rep.add(p.slug, "short_prefix", p.prefix, hPrefix)
		rep.add(p.slug, "dsn public key", "1", b2s(dsn))
		projects = append(projects, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	var prefixes, prefixesIn int64
	if err := tx.QueryRow(ctx, `SELECT count(*), count(s.prefix) FROM legacy_crashlite.issue_prefixes l
		LEFT JOIN short_prefixes s ON s.prefix = l.prefix`).Scan(&prefixes, &prefixesIn); err != nil {
		return rep, err
	}
	rep.add("*", "short_prefixes (incl. orphans)", itoa(prefixes), itoa(prefixesIn))

	inScope := `(:since IS NULL OR hi.legacy_id IN (SELECT i.id FROM legacy_crashlite.issues i WHERE i.project_id = :lp AND ` + issueInScope + `))`
	counts := []struct{ item, legacy, hachi string }{
		{"issues", `SELECT count(*) FROM legacy_crashlite.issues i WHERE i.project_id = :lp AND ` + issueInScope,
			`SELECT count(*) FROM issues hi WHERE hi.project_id = :hp AND hi.legacy_id IS NOT NULL AND ` + inScope},
		{"issue_counters.last_number", `SELECT COALESCE(max(last_number), 0) FROM legacy_crashlite.issue_counters WHERE project_id = :lp`,
			`SELECT COALESCE(max(last_number), 0) FROM issue_counters WHERE project_id = :hp`},
		{"releases", `SELECT count(*) FROM legacy_crashlite.releases WHERE project_id = :lp`,
			`SELECT count(*) FROM releases r WHERE r.project_id = :hp AND r.version IN (SELECT version FROM legacy_crashlite.releases WHERE project_id = :lp)`},
		{"upload tokens (hash + expires_at)", `SELECT count(*) FROM legacy_crashlite.api_tokens t JOIN legacy_crashlite.crashlite_upload_tokens u ON u.token_id = t.id WHERE t.project_id = :lp`,
			`SELECT count(*) FROM legacy_crashlite.api_tokens t JOIN legacy_crashlite.crashlite_upload_tokens u ON u.token_id = t.id
			   JOIN tokens h ON h.token_hash = t.token_hash AND h.kind = 'upload' AND h.expires_at = t.expires_at AND h.project_ids = ARRAY[:hp]
			  WHERE t.project_id = :lp`},
		{"issue_history", `SELECT count(*) FROM legacy_crashlite.issue_history h JOIN legacy_crashlite.issues i ON i.id = h.issue_id WHERE i.project_id = :lp AND ` + issueInScope,
			`SELECT count(*) FROM issue_history h JOIN issues hi ON hi.id = h.issue_id WHERE hi.project_id = :hp AND h.legacy_id IS NOT NULL AND ` + inScope},
		{"crash_events", `SELECT count(*) FROM legacy_crashlite.events WHERE project_id = :lp AND event_id IS NOT NULL AND (:since IS NULL OR "timestamp" >= :since)`,
			`SELECT count(*) FROM crash_events WHERE project_id = :hp AND event_id IN (SELECT event_id::uuid FROM legacy_crashlite.events
			   WHERE project_id = :lp AND event_id IS NOT NULL AND (:since IS NULL OR "timestamp" >= :since))`},
		{"attachments rows", `SELECT count(*) FROM legacy_crashlite.crashlite_attachments WHERE project_id = :lp AND (:since IS NULL OR created_at >= :since)`,
			`SELECT count(*) FROM attachments a WHERE a.project_id = :hp AND a.rel_path LIKE 'attachments/' || :lp::text || '/%' AND (:since IS NULL OR a.created_at >= :since)`},
	}
	sinceLit := "NULL::timestamptz"
	if !since.IsZero() {
		sinceLit = "'" + since.UTC().Format(time.RFC3339Nano) + "'::timestamptz" // formatted here, nothing user-typed
	}
	for _, p := range projects {
		if p.id == 0 {
			continue
		}
		u, err := uuid.Parse(p.legacy) // literals below: a parsed UUID and an int64, nothing user-typed
		if err != nil {
			return rep, err
		}
		bind := strings.NewReplacer(":lp", "'"+u.String()+"'::uuid", ":hp", strconv.FormatInt(p.id, 10)+"::bigint", ":since", sinceLit)
		for _, c := range counts {
			var l, h int64
			if err := tx.QueryRow(ctx, bind.Replace(c.legacy)).Scan(&l); err != nil {
				return rep, fmt.Errorf("%s legacy: %w", c.item, err)
			}
			if err := tx.QueryRow(ctx, bind.Replace(c.hachi)).Scan(&h); err != nil {
				return rep, fmt.Errorf("%s hachi: %w", c.item, err)
			}
			rep.add(p.slug, c.item, itoa(l), itoa(h))
		}
		if !since.IsZero() {
			var out int64
			if err := tx.QueryRow(ctx, bind.Replace(`SELECT count(*) FROM legacy_crashlite.issues i WHERE i.project_id = :lp AND NOT `+issueInScope)).Scan(&out); err != nil {
				return rep, err
			}
			rep.Checks = append(rep.Checks, Check{Project: p.slug, Item: "issues before --since (not imported)", Legacy: itoa(out), Hachi: "-", OK: true})
		}
		if err := verifyIssues(ctx, tx, &rep, p.slug, p.legacy, p.id, sinceLit); err != nil {
			return rep, err
		}
	}
	if dataDir != "" {
		att, err := fileIndex(ctx, tx, since)
		if err != nil {
			return rep, err
		}
		present, wrong := countOnDisk(att, dataDir)
		h := itoa(int64(present))
		if wrong > 0 {
			h += fmt.Sprintf(" (+%d wrong size)", wrong)
		}
		rep.add("*", "attachments on disk", itoa(int64(len(att))), h)
		if err := verifySymbols(ctx, tx, &rep, dataDir); err != nil {
			return rep, err
		}
	}
	if rep.Replay, err = replay(ctx, tx, since); err != nil {
		return rep, err
	}
	rep.OK = len(rep.Diffs) == 0 && rep.Replay.Rate >= Gate
	for _, c := range rep.Checks {
		rep.OK = rep.OK && c.OK
	}
	return rep, nil
}

func (r *VerifyReport) add(project, item, legacy, hachi string) {
	r.Checks = append(r.Checks, Check{Project: project, Item: item, Legacy: legacy, Hachi: hachi, OK: legacy == hachi})
}

// verifyIssues compares every issue field the import carries over, keyed by
// short ID; a short ID on one side only is a diff too.
func verifyIssues(ctx context.Context, tx pgx.Tx, rep *VerifyReport, slug, legacyProject string, projectID int64, sinceLit string) error {
	type row struct{ title, count, status, sub, rir, next string }
	read := func(sql string, args ...any) (map[int64]row, error) {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[int64]row{}
		for rows.Next() {
			var n, cnt int64
			var r row
			var next bool
			if err := rows.Scan(&n, &r.title, &cnt, &r.status, &r.sub, &r.rir, &next); err != nil {
				return nil, err
			}
			r.count, r.next = itoa(cnt), strconv.FormatBool(next)
			out[n] = r
		}
		return out, rows.Err()
	}
	scope := strings.ReplaceAll(issueInScope, ":since", sinceLit)
	legacy, err := read(`SELECT short_number, title, event_count, status, '', COALESCE(resolved_in_release, ''), resolved_in_next_release
		FROM legacy_crashlite.issues i WHERE i.project_id = $1::uuid AND `+scope, legacyProject)
	if err != nil {
		return err
	}
	hachi, err := read(`SELECT short_number, title, event_count, status, COALESCE(substatus, ''), COALESCE(resolved_in_release, ''), resolved_in_next_release
		FROM issues hi WHERE hi.project_id = $1 AND hi.legacy_id IS NOT NULL
		  AND (`+sinceLit+` IS NULL OR hi.legacy_id IN (SELECT i.id FROM legacy_crashlite.issues i WHERE i.project_id = $2::uuid AND `+scope+`))`,
		projectID, legacyProject)
	if err != nil {
		return err
	}
	var prefix string
	if err := tx.QueryRow(ctx, `SELECT short_prefix FROM projects WHERE id = $1`, projectID).Scan(&prefix); err != nil {
		return err
	}
	nums := map[int64]bool{}
	for n := range legacy {
		nums[n] = true
	}
	for n := range hachi {
		nums[n] = true
	}
	keys := make([]int64, 0, len(nums))
	for n := range nums {
		keys = append(keys, n)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, n := range keys {
		id := fmt.Sprintf("%s-%d", prefix, n)
		l, lok := legacy[n]
		h, hok := hachi[n]
		if !lok || !hok {
			rep.Diffs = append(rep.Diffs, Diff{Project: slug, Key: id, Field: "short_id", Legacy: b2s(lok), Hachi: b2s(hok)})
			continue
		}
		status, sub := MapStatus(l.status)
		rir, next := l.rir, l.next
		if status != "resolved" { // the import drops resolve-in-release on non-resolved rows (CHECK)
			rir, next = "", "false"
		}
		for _, f := range []struct{ name, l, h string }{
			{"title", l.title, h.title}, {"event_count", l.count, h.count},
			{"status", status + "/" + sub, h.status + "/" + h.sub},
			{"resolved_in_release", rir, h.rir}, {"resolved_in_next_release", next, h.next},
		} {
			if f.l != f.h {
				rep.Diffs = append(rep.Diffs, Diff{Project: slug, Key: id, Field: f.name, Legacy: f.l, Hachi: f.h})
			}
		}
	}
	return nil
}

func replay(ctx context.Context, tx pgx.Tx, since time.Time) (Replay, error) {
	out := Replay{Misses: []ReplayMiss{}}
	// fingerprint → hachi issue, the pipeline's lookup table.
	type fpKey struct {
		project int64
		fp      string
	}
	owner := map[fpKey]int64{}
	rows, err := tx.Query(ctx, `SELECT project_id, fingerprint, issue_id FROM issue_fingerprints`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var k fpKey
		var id int64
		if err := rows.Scan(&k.project, &k.fp, &id); err != nil {
			rows.Close()
			return out, err
		}
		owner[k] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	projects, err := loadProjects(ctx, tx)
	if err != nil {
		return out, err
	}
	issues, err := loadIssues(ctx, tx)
	if err != nil {
		return out, err
	}
	shortByID := map[int64]string{}
	for _, r := range issues {
		shortByID[r.ID] = r.ShortID
	}
	slugs := map[string]string{}
	srows, err := tx.Query(ctx, `SELECT id::text, slug FROM legacy_crashlite.projects`)
	if err != nil {
		return out, err
	}
	for srows.Next() {
		var id, slug string
		if err := srows.Scan(&id, &slug); err != nil {
			srows.Close()
			return out, err
		}
		slugs[id] = slug
	}
	srows.Close()
	var eval []grouping.EvalEvent
	err = legacyEvents(ctx, tx, since, time.Time{}, func(page []legacyEvent) error {
		for _, e := range page {
			if e.Issue == "" {
				continue
			}
			out.Events++
			ref := issues[e.Issue]
			in, perr := grouping.ParseSentryEvent(e.Payload)
			if perr != nil {
				out.Misses = append(out.Misses, ReplayMiss{Project: slugs[e.Project], EventID: e.EventID, Issue: ref.ShortID,
					Reason: "payload does not parse: " + perr.Error()})
				continue
			}
			g := grouping.Compute(in)
			eval = append(eval, grouping.EvalEvent{ID: e.EventID, Project: e.Project, Issue: e.Issue, Input: in})
			got, ok := owner[fpKey{projects[e.Project], g.Fingerprint}]
			if ok && ref.ID != 0 && got == ref.ID {
				out.Matched++
				continue
			}
			m := ReplayMiss{Project: slugs[e.Project], EventID: e.EventID, Issue: ref.ShortID, Fingerprint: g.Fingerprint, Variant: string(g.Variant)}
			switch {
			case ref.ID == 0:
				m.Reason = "crashlite issue not imported"
			case !ok:
				m.Reason = "fingerprint not registered (events not imported?): would open a new issue"
			default:
				m.MappedTo = shortByID[got]
				m.Reason = "same hachi fingerprint as an event of " + m.MappedTo + " (issue seen first keeps it)"
			}
			out.Misses = append(out.Misses, m)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if out.Events > 0 {
		out.Rate = float64(out.Matched) / float64(out.Events)
	}
	ev := grouping.Evaluate(eval)
	out.AlgorithmRate, out.MergeErrors, out.Splits = ev.Rate, len(ev.MergeErrors), len(ev.Splits)
	return out, nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func b2s(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// verifySymbols: symbols are imported through debugfiles.Put, which drops
// what Classify ignores, so crashlite's rows are not all expected. What must
// hold: every hachi row of a crashlite key has its file (blob) on disk. The
// rows not imported (ignored engine libraries, oversized DWARF, files not in
// the source) are reported, not failed.
func verifySymbols(ctx context.Context, tx pgx.Tx, rep *VerifyReport, dataDir string) error {
	var total int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM legacy_crashlite.crashlite_debug_files`).Scan(&total); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT h.rel_path FROM legacy_crashlite.crashlite_debug_files d
		JOIN projects p ON p.sentry_project = d.project_id::text
		JOIN debug_files h ON h.project_id = p.id AND h.debug_id = d.debug_id AND h.kind = d.kind`)
	if err != nil {
		return err
	}
	rels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	onDisk := 0
	for _, rel := range rels {
		if _, ok := statSize(filepath.Join(dataDir, filepath.FromSlash(rel))); ok {
			onDisk++
		}
	}
	rep.add("*", "debug files imported: file on disk", itoa(int64(len(rels))), itoa(int64(onDisk)))
	rep.Checks = append(rep.Checks, Check{Project: "*", Item: "debug files not imported (ignored / not in source)",
		Legacy: itoa(total), Hachi: itoa(int64(len(rels))) + " imported", OK: true})
	return nil
}
