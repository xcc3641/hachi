package query

import (
	"slices"
	"sort"
	"time"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

// Trends (POST /v1/query/trends).
//
// One statement per phase, each a UNION ALL of one SELECT per series:
//
//  1. breakdown only — top N values per series by the ranking metric
//     (count, or people for unique_users / per_user), LIMIT N BY series;
//  2. main — per series, bucket × breakdown label, with GROUPING SETS
//     ((b, bd), (bd)) so the same scan also yields the whole-range total per
//     label (people over the range are not the sum of the buckets). Total
//     rows have b = 0; real buckets start after 2000-01-01.
//
// Values that are not in the top N are relabelled BreakdownOther in SQL, so
// people in "other" are counted once, not summed.

// BreakdownOther labels breakdown values outside the top N.
const BreakdownOther = "$other"

const (
	maxSeries      = 10
	defaultBDLimit = 10
	maxBDLimit     = 50
)

type trendsPlan struct {
	req       api.TrendsRequest
	projectID int64
	tz        string
	loc       *time.Location
	buckets   []int64
	limit     int
	// fast: read daily_users instead of events (see fastEligible).
	fast bool
	// noInternal: drop internal users (filter.include_internal unset and the
	// project has some). Never on the fast path.
	noInternal bool
}

// planTrends validates the request and fills defaults. It does not decide
// the fast path: that needs a database fact (see fastEligible).
func planTrends(req api.TrendsRequest, projectID int64) (*trendsPlan, *api.Error) {
	if err := checkFilter(req.Filter); err != nil {
		return nil, err
	}
	switch req.Measure {
	case api.MeasureCount, api.MeasureUniqueUsers, api.MeasurePerUser:
	default:
		return nil, api.Errorf(api.CodeInvalidRequest, "unknown measure %q", req.Measure)
	}
	switch req.Interval {
	case api.IntervalHour, api.IntervalDay, api.IntervalWeek, api.IntervalMonth:
	default:
		return nil, api.Errorf(api.CodeInvalidRequest, "unknown interval %q", req.Interval)
	}
	if len(req.Series) == 0 || len(req.Series) > maxSeries {
		return nil, api.Errorf(api.CodeInvalidRequest, "series needs 1–%d entries", maxSeries)
	}
	for i, s := range req.Series {
		if len(s.Event) > maxNameLen {
			return nil, api.Errorf(api.CodeInvalidRequest, "series[%d]: event name too long", i)
		}
	}
	limit := req.Limit
	if limit == 0 {
		limit = defaultBDLimit
	}
	if limit < 1 || limit > maxBDLimit {
		return nil, api.Errorf(api.CodeInvalidRequest, "limit must be 1–%d", maxBDLimit)
	}
	tz, loc, err := loadTZ(req.Filter.TZ)
	if err != nil {
		return nil, err
	}
	bs, err := buckets(req.Filter.FromMs, req.Filter.ToMs, req.Interval, loc)
	if err != nil {
		return nil, err
	}
	pl := &trendsPlan{req: req, projectID: projectID, tz: tz, loc: loc, buckets: bs, limit: limit}
	// Compile once to surface condition errors before touching the database.
	if _, err := pl.mainStmt(make([][]string, len(req.Series))); err != nil {
		return nil, err
	}
	return pl, nil
}

// checkFilter is the shared validation of api.Filter.
func checkFilter(f api.Filter) *api.Error {
	if err := f.Validate(); err != nil {
		return err
	}
	if f.FromMs < minFromMs {
		return api.Errorf(api.CodeInvalidRequest, "from_ms before 2000-01-01")
	}
	if time.Duration(f.ToMs-f.FromMs)*time.Millisecond > maxRange {
		return api.Errorf(api.CodeInvalidRequest, "time range over %d days", int(maxRange/(24*time.Hour)))
	}
	if len(f.Where) > maxConditions {
		return api.Errorf(api.CodeInvalidRequest, "at most %d conditions", maxConditions)
	}
	return nil
}

// fastEligible reports whether daily_users can answer the request exactly
// like events would: unique users of "any event" (series without event and
// conditions), filters and breakdown only on the rollup's columns, hour-aligned
// range in a whole-hour tz. The caller must also make sure the project has no
// aliases: daily_users counts distinct_id as sent, events resolve aliases.
func (pl *trendsPlan) fastEligible() bool {
	r := pl.req
	if r.Measure != api.MeasureUniqueUsers {
		return false
	}
	for _, s := range r.Series {
		if s.Event != "" || len(s.Where) > 0 {
			return false
		}
	}
	for _, c := range r.Filter.Conditions() {
		if c.Prop.Kind != api.PropColumn || !rollupColumns[c.Prop.Name] {
			return false
		}
	}
	if b := r.Breakdown; b != nil && (b.Kind != api.PropColumn || !rollupColumns[b.Name]) {
		return false
	}
	const hour = int64(time.Hour / time.Millisecond)
	if r.Filter.FromMs%hour != 0 || r.Filter.ToMs%hour != 0 {
		return false
	}
	return wholeHourTZ(pl.loc, r.Filter.FromMs, r.Filter.ToMs)
}

// rankByUsers: unique_users and per_user rank breakdown values by people.
func (pl *trendsPlan) rankByUsers() bool { return pl.req.Measure != api.MeasureCount }

func (pl *trendsPlan) table() string {
	if pl.fast {
		return "daily_users"
	}
	return "events"
}

func (pl *trendsPlan) timeCol() string {
	if pl.fast {
		return "hour"
	}
	return "ts"
}

func (pl *trendsPlan) usersExpr() string {
	if pl.fast {
		return "uniqMerge(users)"
	}
	return "uniq(" + ch.PersonKeyExpr + ")"
}

func (pl *trendsPlan) bindBase(b *binder) {
	b.named("p", tInt64, i64(pl.projectID))
	b.named("from", tInt64, i64(pl.req.Filter.FromMs))
	b.named("to", tInt64, i64(pl.req.Filter.ToMs))
	b.named("tz", tString, pl.tz)
}

// where is the WHERE clause of series i.
func (pl *trendsPlan) where(b *binder, i int) (string, *api.Error) {
	c := &compiler{b: b, rollup: pl.fast}
	parts := []string{"project_id = {p:Int64}"}
	if pl.fast {
		parts = append(parts,
			"hour >= toDateTime(intDiv({from:Int64}, 1000), 'UTC')",
			"hour < toDateTime(intDiv({to:Int64}, 1000), 'UTC')")
	} else {
		parts = append(parts,
			"ts >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')",
			"ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')")
	}
	s := pl.req.Series[i]
	if s.Event != "" {
		parts = append(parts, "name = "+b.str(s.Event))
	}
	if env := pl.req.Filter.Environment; env != "" {
		parts = append(parts, "environment = "+b.str(env))
	}
	if pl.noInternal && !pl.fast {
		parts = append(parts, internalExclusion)
	}
	for _, conds := range [][]api.Condition{pl.req.Filter.Conditions(), s.Where} {
		w, err := c.all(conds)
		if err != nil {
			return "", err
		}
		if w != "" {
			parts = append(parts, w)
		}
	}
	return join(parts, "\n  AND "), nil
}

func (pl *trendsPlan) breakdownRaw(b *binder) (string, *api.Error) {
	return (&compiler{b: b, rollup: pl.fast}).breakdownExpr(*pl.req.Breakdown)
}

// topStmt is phase 1: the top `limit` breakdown values of every series.
func (pl *trendsPlan) topStmt() (Stmt, *api.Error) {
	b := newBinder()
	pl.bindBase(b)
	metric := "count()"
	if pl.rankByUsers() {
		metric = pl.usersExpr()
	}
	var parts []string
	for i := range pl.req.Series {
		bd, err := pl.breakdownRaw(b)
		if err != nil {
			return Stmt{}, err
		}
		w, err := pl.where(b, i)
		if err != nil {
			return Stmt{}, err
		}
		parts = append(parts, "SELECT "+itoa(i)+" AS s, "+bd+" AS bd, "+metric+" AS m\nFROM "+pl.table()+"\nWHERE "+w+"\nGROUP BY bd")
	}
	sql := "SELECT s, bd, m FROM (\n" + join(parts, "\nUNION ALL\n") + "\n)\nORDER BY s, m DESC, bd\nLIMIT " + itoa(pl.limit) + " BY s"
	return b.stmt(sql), nil
}

// mainStmt is phase 2. tops[i] are series i's top breakdown values from
// phase 1 (ignored without breakdown); a series with a breakdown but no top
// values has no data and is skipped.
func (pl *trendsPlan) mainStmt(tops [][]string) (Stmt, *api.Error) {
	b := newBinder()
	pl.bindBase(b)
	count, users := "toUInt64(0)", "toUInt64(0)"
	if pl.req.Measure != api.MeasureUniqueUsers {
		count = "count()"
	}
	if pl.req.Measure != api.MeasureCount {
		users = pl.usersExpr()
	}
	bucket := bucketSQL(pl.timeCol(), pl.req.Interval)
	var parts []string
	for i := range pl.req.Series {
		bd := "''"
		if pl.req.Breakdown != nil {
			raw, err := pl.breakdownRaw(b)
			if err != nil {
				return Stmt{}, err
			}
			if len(tops[i]) == 0 {
				if _, err := pl.where(newBinder(), i); err != nil { // validate, bind nothing
					return Stmt{}, err
				}
				continue
			}
			ph := make([]string, len(tops[i]))
			for k, v := range tops[i] {
				ph[k] = b.str(v)
			}
			bd = "if(" + raw + " IN (" + join(ph, ", ") + "), " + raw + ", '" + BreakdownOther + "')"
		}
		w, err := pl.where(b, i)
		if err != nil {
			return Stmt{}, err
		}
		parts = append(parts, "SELECT "+itoa(i)+" AS s, "+bucket+" AS b, "+bd+" AS bd, "+count+" AS c, "+users+" AS u\nFROM "+pl.table()+
			"\nWHERE "+w+"\nGROUP BY GROUPING SETS ((b, bd), (bd))")
	}
	if len(parts) == 0 {
		return Stmt{}, nil // nothing to run
	}
	return b.stmt(join(parts, "\nUNION ALL\n")), nil
}

// trendRow is one row of mainStmt; B = 0 is the range total of (S, BD).
type trendRow struct {
	S  uint8
	B  int64
	BD string
	C  uint64
	U  uint64
}

// assemble builds the response: every series × label gets a value per
// bucket, zeros where no row came back.
func (pl *trendsPlan) assemble(tops [][]string, rows []trendRow) (*api.TrendsResponse, *api.Error) {
	idx := make(map[int64]int, len(pl.buckets))
	for i, b := range pl.buckets {
		idx[b] = i
	}
	type acc struct {
		c, u   []uint64
		tc, tu uint64
	}
	type key struct {
		s  int
		bd string
	}
	accs := map[key]*acc{}
	get := func(k key) *acc {
		a := accs[k]
		if a == nil {
			a = &acc{c: make([]uint64, len(pl.buckets)), u: make([]uint64, len(pl.buckets))}
			accs[k] = a
		}
		return a
	}
	for _, r := range rows {
		a := get(key{int(r.S), r.BD})
		if r.B == 0 {
			a.tc, a.tu = r.C, r.U
			continue
		}
		i, ok := idx[r.B]
		if !ok {
			return nil, api.Errorf(api.CodeInternal, "bucket %d not in the generated list (tz %s)", r.B, pl.tz)
		}
		a.c[i], a.u[i] = r.C, r.U
	}
	out := &api.TrendsResponse{Interval: pl.req.Interval, BucketsMs: pl.buckets, Series: []api.TrendSeries{}}
	for i, s := range pl.req.Series {
		labels := []string{""}
		if pl.req.Breakdown != nil {
			labels = append([]string(nil), tops[i]...)
			if _, ok := accs[key{i, BreakdownOther}]; ok {
				labels = append(labels, BreakdownOther)
			}
			// Values that appeared between phase 1 and 2 (new data) are
			// not in tops; list them after, in name order.
			var extra []string
			for k := range accs {
				if k.s == i && k.bd != BreakdownOther && !slices.Contains(tops[i], k.bd) {
					extra = append(extra, k.bd)
				}
			}
			sort.Strings(extra)
			labels = append(labels, extra...)
		}
		for _, l := range labels {
			a := get(key{i, l})
			ts := api.TrendSeries{Event: s.Event, Breakdown: l, Values: make([]float64, len(pl.buckets))}
			for k := range pl.buckets {
				ts.Values[k] = pl.value(a.c[k], a.u[k])
			}
			ts.Total = pl.value(a.tc, a.tu)
			out.Series = append(out.Series, ts)
		}
	}
	return out, nil
}

func (pl *trendsPlan) value(c, u uint64) float64 {
	switch pl.req.Measure {
	case api.MeasureCount:
		return float64(c)
	case api.MeasureUniqueUsers:
		return float64(u)
	}
	if u == 0 {
		return 0
	}
	return float64(c) / float64(u)
}
