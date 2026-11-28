package query

import (
	"time"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

// Retention (POST /v1/query/retention). A cohort is everyone who did the
// start event in one bucket of [from, to) (cut in the request tz); a person
// is in every cohort whose bucket they did it in (recurring, not first-time).
// retained[k] counts the cohort's people who did the return event (any event
// when empty) in the k-th bucket after the cohort's, k = 0 being the cohort
// bucket itself. Only [from, to) is scanned, so cells past the last bucket of
// the range, or starting after now, do not exist: newer cohorts have shorter
// arrays (wire §5.3) instead of zeros that would read as "nobody came back".

const (
	defaultDayPeriods  = 7
	defaultWeekPeriods = 8
	maxPeriods         = 60
)

type retentionPlan struct {
	req        api.RetentionRequest
	projectID  int64
	tz         string
	buckets    []int64
	periods    int
	nowMs      int64
	noInternal bool
}

func planRetention(req api.RetentionRequest, projectID int64, now time.Time) (*retentionPlan, *api.Error) {
	if err := checkFilter(req.Filter); err != nil {
		return nil, err
	}
	periods := req.Periods
	switch req.Interval {
	case api.IntervalDay:
		if periods == 0 {
			periods = defaultDayPeriods
		}
	case api.IntervalWeek:
		if periods == 0 {
			periods = defaultWeekPeriods
		}
	default:
		return nil, api.Errorf(api.CodeInvalidRequest, "interval must be day or week")
	}
	if periods < 1 || periods > maxPeriods {
		return nil, api.Errorf(api.CodeInvalidRequest, "periods must be 1–%d", maxPeriods)
	}
	if req.StartEvent == "" || len(req.StartEvent) > maxNameLen || len(req.ReturnEvent) > maxNameLen {
		return nil, api.Errorf(api.CodeInvalidRequest, "start_event is required; event names ≤ %d bytes", maxNameLen)
	}
	tz, loc, err := loadTZ(req.Filter.TZ)
	if err != nil {
		return nil, err
	}
	bs, err := buckets(req.Filter.FromMs, req.Filter.ToMs, req.Interval, loc)
	if err != nil {
		return nil, err
	}
	pl := &retentionPlan{req: req, projectID: projectID, tz: tz, buckets: bs, periods: periods, nowMs: now.UnixMilli()}
	if _, err := pl.stmt(); err != nil {
		return nil, err
	}
	return pl, nil
}

// stmt: kind 0 rows are cohort sizes (c, n); kind 1 rows are (cohort bucket,
// return bucket, people). Go turns bucket pairs into period offsets.
func (pl *retentionPlan) stmt() (Stmt, *api.Error) {
	b := newBinder()
	f := pl.req.Filter
	base, err := scope(b, pl.projectID, f, f.ToMs, pl.noInternal)
	if err != nil {
		return Stmt{}, err
	}
	b.named("tz", tString, pl.tz)
	bucket := bucketSQL("ts", pl.req.Interval)
	start := append(append([]string(nil), base...), "name = "+b.str(pl.req.StartEvent))
	ret := base
	if pl.req.ReturnEvent != "" {
		ret = append(append([]string(nil), base...), "name = "+b.str(pl.req.ReturnEvent))
	}
	sel := func(alias string, where []string) string {
		return "SELECT " + ch.PersonKeyExpr + " AS pk, " + bucket + " AS " + alias + "\n  FROM events\n  WHERE " + join(where, "\n    AND ") + "\n  GROUP BY pk, " + alias
	}
	sql := "WITH s AS (\n  " + sel("c", start) + "\n),\nr AS (\n  " + sel("rb", ret) + "\n)\n" +
		"SELECT toUInt8(0) AS kind, c, toInt64(0) AS rb, count() AS n FROM s GROUP BY c\n" +
		"UNION ALL\n" +
		"SELECT toUInt8(1) AS kind, s.c AS c, r.rb AS rb, count() AS n FROM s INNER JOIN r ON s.pk = r.pk WHERE r.rb >= s.c GROUP BY c, rb"
	return b.stmt(sql), nil
}

type retentionRow struct {
	Kind uint8
	C    int64
	RB   int64
	N    uint64
}

func (pl *retentionPlan) assemble(rows []retentionRow) (*api.RetentionResponse, *api.Error) {
	idx := make(map[int64]int, len(pl.buckets))
	for i, b := range pl.buckets {
		idx[b] = i
	}
	// live: buckets that have started (cells after now do not exist yet).
	live := 0
	for _, b := range pl.buckets {
		if b < pl.nowMs {
			live++
		}
	}
	size := make([]int64, len(pl.buckets))
	cells := make([][]int64, len(pl.buckets))
	for i := range cells {
		n := min(pl.periods+1, live-i)
		if n > 0 {
			cells[i] = make([]int64, n)
		}
	}
	for _, r := range rows {
		ci, ok := idx[r.C]
		if !ok {
			return nil, api.Errorf(api.CodeInternal, "bucket %d not in the generated list (tz %s)", r.C, pl.tz)
		}
		if r.Kind == 0 {
			size[ci] = int64(r.N)
			continue
		}
		ri, ok := idx[r.RB]
		if !ok {
			return nil, api.Errorf(api.CodeInternal, "bucket %d not in the generated list (tz %s)", r.RB, pl.tz)
		}
		if k := ri - ci; k >= 0 && k < len(cells[ci]) {
			cells[ci][k] = int64(r.N)
		}
	}
	out := &api.RetentionResponse{Interval: pl.req.Interval, Cohorts: []api.RetentionCohort{}}
	for i, b := range pl.buckets {
		if cells[i] == nil {
			break // this bucket and later ones have not started
		}
		out.Cohorts = append(out.Cohorts, api.RetentionCohort{StartMs: b, Users: size[i], Retained: cells[i]})
	}
	return out, nil
}
