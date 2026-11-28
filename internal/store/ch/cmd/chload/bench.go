package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/store/ch"
)

type benchQuery struct {
	name string
	sql  string
}

// pageSettings works around a 26.5.7 bug: ORDER BY ts DESC, event_id DESC
// LIMIT n on events fails with TYPE_MISMATCH in __topKFilter unless the
// top-K dynamic filter is off.
const pageSettings = " SETTINGS use_top_k_dynamic_filtering = 0"

func tsLit(t time.Time) string {
	return fmt.Sprintf("toDateTime64('%s', 3, 'UTC')", t.UTC().Format("2006-01-02 15:04:05.000"))
}

// benchQueries builds the M0-5 query set against table. mode says how props
// are stored; rollups (daily_users, event_names, property_keys) exist only
// next to the migration-managed `events` table.
func benchQueries(table, mode string) []benchQuery {
	from, to := tsLit(rangeStart), tsLit(rangeEnd)
	tz := "'Asia/Tokyo'"
	where := fmt.Sprintf("project_id = 1 AND ts >= %s AND ts < %s", from, to)
	person := ch.PersonExpr
	us := buildUsers()
	typical, heavy := us[2000].distinctID, us[0].distinctID
	deep := tsLit(rangeStart.Add(2 * time.Hour)) // cursor near the start of day 1 of 30
	// The driver cannot decode a raw JSON column (v3 serialization); read it
	// as text, like internal/query will.
	cols := "* EXCEPT props, toJSONString(props) AS props"
	if mode != modeJSON {
		cols = "*"
	}

	q := []benchQuery{
		{"trend_count_all", fmt.Sprintf(`SELECT toDate(ts, %s) AS d, count() FROM %s WHERE %s GROUP BY d ORDER BY d`, tz, table, where)},
		{"trend_count_event", fmt.Sprintf(`SELECT toDate(ts, %s) AS d, count() FROM %s WHERE %s AND name = 'export_done' GROUP BY d ORDER BY d`, tz, table, where)},
		{"trend_uniq_dict", fmt.Sprintf(`SELECT toDate(ts, %s) AS d, uniq(%s) FROM %s WHERE %s GROUP BY d ORDER BY d`, tz, person, table, where)},
		{"trend_uniqexact_dict", fmt.Sprintf(`SELECT toDate(ts, %s) AS d, uniqExact(%s) FROM %s WHERE %s GROUP BY d ORDER BY d`, tz, person, table, where)},
		{"trend_prop_filter", fmt.Sprintf(`SELECT toDate(ts, %s) AS d, count() FROM %s WHERE %s AND name = 'screen_view' AND %s GROUP BY d ORDER BY d`, tz, table, where, propEq(mode, "plan", "pro"))},
		{"trend_breakdown_top10", fmt.Sprintf(`SELECT toDate(ts, %[1]s) AS d, %[4]s AS v, count() FROM %[2]s WHERE %[3]s AND name = 'screen_view' AND v IN (
    SELECT %[4]s AS v FROM %[2]s WHERE %[3]s AND name = 'screen_view' GROUP BY v ORDER BY count() DESC LIMIT 10)
GROUP BY d, v ORDER BY d, v`, tz, table, where, propText(mode, "screen"))},
		{"funnel_3step_7d", fmt.Sprintf(`SELECT level, count() FROM (
    SELECT %s AS person, windowFunnel(604800)(toDateTime(ts), name = 'app_open', name = 'editor_open', name = 'export_done') AS level
    FROM %s WHERE project_id = 1 AND ts >= %s AND ts < %s + INTERVAL 7 DAY AND name IN ('app_open', 'editor_open', 'export_done')
    GROUP BY person)
GROUP BY level ORDER BY level`, person, table, from, to)},
		{"retention_14d", fmt.Sprintf(`SELECT d0, k, uniqExact(person) FROM (
    SELECT s.person, s.d0, dateDiff('day', s.d0, r.d) AS k FROM
        (SELECT %[1]s AS person, min(toDate(ts, %[2]s)) AS d0 FROM %[3]s WHERE %[4]s AND name = 'editor_open' GROUP BY person) AS s
    INNER JOIN
        (SELECT DISTINCT %[1]s AS person, toDate(ts, %[2]s) AS d FROM %[3]s WHERE project_id = 1 AND ts >= %[5]s AND ts < %[6]s + INTERVAL 14 DAY AND name = 'app_open') AS r
    USING person
    WHERE k BETWEEN 0 AND 14)
GROUP BY d0, k ORDER BY d0, k`, person, tz, table, where, from, to)},
		{"events_page_latest", fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY ts DESC, event_id DESC LIMIT 100`+pageSettings, cols, table, where)},
		{"events_page_deep", fmt.Sprintf(`SELECT %s FROM %s WHERE %s AND (ts, event_id) < (%s, toUUID('ffffffff-ffff-ffff-ffff-ffffffffffff')) ORDER BY ts DESC, event_id DESC LIMIT 100`+pageSettings, cols, table, where, deep)},
		{"timeline_typical", fmt.Sprintf(`SELECT %s FROM %s WHERE project_id = 1 AND distinct_id IN ('%s') ORDER BY ts DESC, event_id DESC LIMIT 100`+pageSettings, cols, table, typical)},
		{"timeline_heavy", fmt.Sprintf(`SELECT %s FROM %s WHERE project_id = 1 AND distinct_id IN ('%s') ORDER BY ts DESC, event_id DESC LIMIT 100`+pageSettings, cols, table, heavy)},
	}
	if table == "events" {
		q = append(q,
			benchQuery{"rollup_daily_users", fmt.Sprintf(`SELECT toDate(hour, %s) AS d, uniqMerge(users) FROM daily_users WHERE project_id = 1 AND hour >= %s AND hour < %s GROUP BY d ORDER BY d`, tz, from, to)},
			benchQuery{"meta_event_names", fmt.Sprintf(`SELECT name, sum(events) AS c, max(last_seen) FROM event_names WHERE project_id = 1 AND day >= toDate(%s) GROUP BY name ORDER BY c DESC LIMIT 50`, from)},
			benchQuery{"meta_property_keys", `SELECT key, groupUniqArray(type) FROM property_keys WHERE project_id = 1 GROUP BY key ORDER BY key LIMIT 1000`},
			benchQuery{"meta_property_keys_event", `SELECT key, groupUniqArray(type) FROM property_keys WHERE project_id = 1 AND name = 'screen_view' GROUP BY key ORDER BY key`},
		)
	}
	return q
}

type sample struct {
	query, phase, id string
	wall             time.Duration
}

type logRow struct {
	durMs    uint64
	mem      uint64
	readRows uint64
	readB    uint64
}

func runBench(ctx context.Context, conn driver.Conn, table, mode string, runs int, only string) error {
	qs := benchQueries(table, mode)
	var samples []sample
	for _, q := range qs {
		if only != "" && !strings.Contains(q.name, only) {
			continue
		}
		for _, phase := range []string{"cold", "hot"} {
			settings := clickhouse.Settings{"use_query_cache": 0}
			if phase == "cold" {
				// No page cache (O_DIRECT reads) and no query condition cache:
				// the closest per-query stand-in for a cold server we are
				// allowed (no SYSTEM DROP … CACHE on the shared dev server).
				settings["min_bytes_to_use_direct_io"] = 1
				settings["use_query_condition_cache"] = 0
			}
			n := runs
			if phase == "hot" {
				n++ // first hot run is a warm-up, dropped
			}
			for i := range n {
				id := uuid.NewString()
				qctx := clickhouse.Context(ctx, clickhouse.WithQueryID(id), clickhouse.WithSettings(settings))
				t0 := time.Now()
				rows, err := conn.Query(qctx, q.sql)
				if err != nil {
					return fmt.Errorf("%s: %w", q.name, err)
				}
				for rows.Next() {
				}
				err = rows.Err()
				rows.Close()
				if err != nil {
					return fmt.Errorf("%s: %w", q.name, err)
				}
				if phase == "hot" && i == 0 {
					continue
				}
				samples = append(samples, sample{q.name, phase, id, time.Since(t0)})
			}
		}
		fmt.Fprintf(os.Stderr, "bench %s done\n", q.name)
	}
	if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		return err
	}
	logs := map[string]logRow{}
	rows, err := conn.Query(ctx, `SELECT query_id, query_duration_ms, memory_usage, read_rows, read_bytes FROM system.query_log
WHERE type = 'QueryFinish' AND event_date >= today() - 1 AND query_id IN (?)`, ids(samples))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var r logRow
		if err := rows.Scan(&id, &r.durMs, &r.mem, &r.readRows, &r.readB); err != nil {
			return err
		}
		logs[id] = r
	}
	rows.Close()

	type key struct{ q, p string }
	groups := map[key][]sample{}
	var order []key
	for _, s := range samples {
		k := key{s.query, s.phase}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], s)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "table=%s mode=%s runs=%d\nquery\tphase\tp50_ms\tp95_ms\twall_p95_ms\tmax_mem_MiB\tread_rows\tread_MiB\n", table, mode, runs)
	for _, k := range order {
		var durs, walls []float64
		var mem uint64
		var rr, rb uint64
		for _, s := range groups[k] {
			l := logs[s.id]
			durs = append(durs, float64(l.durMs))
			walls = append(walls, float64(s.wall.Milliseconds()))
			mem = max(mem, l.mem)
			rr, rb = l.readRows, l.readB
		}
		fmt.Fprintf(w, "%s\t%s\t%.0f\t%.0f\t%.0f\t%.1f\t%d\t%.1f\n", k.q, k.p, pct(durs, 50), pct(durs, 95), pct(walls, 95),
			float64(mem)/(1<<20), rr, float64(rb)/(1<<20))
	}
	return w.Flush()
}

func ids(s []sample) []string {
	out := make([]string, len(s))
	for i := range s {
		out[i] = s[i].id
	}
	return out
}

// pct is nearest-rank: with 10 samples p95 is the maximum.
func pct(v []float64, p float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	return s[max(i, 0)]
}
