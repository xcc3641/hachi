package query

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"golang.org/x/sync/errgroup"

	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

// Web overview (POST /v1/query/web, M7-2, D29). Only platform =
// web events count: live /api/send events and imported Umami history.
//
// Statements (pure, golden in testdata/web.golden), each over a
// de-duplicated scan ("LIMIT 1 BY event_id": a re-imported day or a
// replayed queue record must not count twice before the merge):
//
//   - summary: per (period, visit) first, then per period; period 1 is the
//     requested range, 0 the range of the same length right before it;
//   - series: pageviews and visitors per bucket in tz (hour / day);
//   - one per ranking. Page-level rankings group events; source rankings
//     (referrer, utm) take the value of the visit's first pageview.
//
// The statements run at most two at a time (the VPS's ClickHouse has
// 800MB, D28).

const (
	webConcurrency = 2
	pageviewName   = "$pageview"
)

type webPlan struct {
	req       api.WebRequest
	projectID int64
	tz        string
	buckets   []int64
	prevFrom  int64
	top       []api.WebTop
}

func planWeb(req api.WebRequest, projectID int64) (*webPlan, *api.Error) {
	if err := checkFilter(req.Filter); err != nil {
		return nil, err
	}
	if req.Interval == "" {
		req.Interval = api.IntervalDay
	}
	if req.Interval != api.IntervalHour && req.Interval != api.IntervalDay {
		return nil, api.Errorf(api.CodeInvalidRequest, "interval must be hour or day")
	}
	tz, loc, err := loadTZ(req.Filter.TZ)
	if err != nil {
		return nil, err
	}
	bs, err := buckets(req.Filter.FromMs, req.Filter.ToMs, req.Interval, loc)
	if err != nil {
		return nil, err
	}
	top := req.Top
	if len(top) == 0 {
		for _, k := range api.WebRankings {
			top = append(top, api.WebTop{Kind: k})
		}
	}
	seen := map[api.WebRanking]bool{}
	for i := range top {
		t := &top[i]
		if !t.Kind.Valid() {
			return nil, api.Errorf(api.CodeInvalidRequest, "unknown ranking %q", t.Kind)
		}
		if seen[t.Kind] {
			return nil, api.Errorf(api.CodeInvalidRequest, "ranking %q twice", t.Kind)
		}
		seen[t.Kind] = true
		if t.Limit == 0 {
			t.Limit = api.WebDefaultLimit
		}
		if t.Limit < 1 || t.Limit > api.WebMaxLimit {
			return nil, api.Errorf(api.CodeInvalidRequest, "limit must be 1–%d", api.WebMaxLimit)
		}
	}
	pl := &webPlan{req: req, projectID: projectID, tz: tz, buckets: bs, top: top,
		prevFrom: req.Filter.FromMs - (req.Filter.ToMs - req.Filter.FromMs)}
	if _, err := pl.summaryStmt(); err != nil { // surface condition errors early
		return nil, err
	}
	return pl, nil
}

// scan is the de-duplicated web events of [from, to) with the filter applied,
// projecting the given extra expressions after the fixed columns.
func (pl *webPlan) scan(b *binder, fromParam string, extra string) (string, *api.Error) {
	parts := []string{
		"project_id = {p:Int64}",
		"ts >= fromUnixTimestamp64Milli({" + fromParam + ":Int64}, 'UTC')",
		"ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')",
		"platform = 'web'",
	}
	if env := pl.req.Filter.Environment; env != "" {
		parts = append(parts, "environment = "+b.str(env))
	}
	w, err := (&compiler{b: b}).all(pl.req.Filter.Conditions())
	if err != nil {
		return "", err
	}
	if w != "" {
		parts = append(parts, w)
	}
	cols := "event_id, ts, name, distinct_id, if(session_id = '', toString(event_id), session_id) AS visit"
	if extra != "" {
		cols += ", " + extra
	}
	return "SELECT " + cols + "\n  FROM events\n  WHERE " + join(parts, "\n    AND ") + "\n  LIMIT 1 BY event_id", nil
}

func (pl *webPlan) bindBase(b *binder) {
	b.named("p", tInt64, i64(pl.projectID))
	b.named("from", tInt64, i64(pl.req.Filter.FromMs))
	b.named("to", tInt64, i64(pl.req.Filter.ToMs))
}

// summaryStmt: rows (cur, pageviews, events, visitors, visits, bounces,
// total_ms); cur = 1 for the range, 0 for the previous period.
func (pl *webPlan) summaryStmt() (Stmt, *api.Error) {
	b := newBinder()
	pl.bindBase(b)
	b.named("pfrom", tInt64, i64(pl.prevFrom))
	scan, err := pl.scan(b, "pfrom", "")
	if err != nil {
		return Stmt{}, err
	}
	sql := `SELECT cur, sum(pv) AS pageviews, toUInt64(sum(n) - sum(pv)) AS custom, uniq(d) AS visitors, count() AS visits,
  countIf(pv = 1) AS bounces, sum(dur) AS total_ms
FROM (
  SELECT toUInt8(ts >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')) AS cur, visit, any(distinct_id) AS d,
    countIf(name = '` + pageviewName + `') AS pv, count() AS n,
    toInt64(toUnixTimestamp64Milli(max(ts)) - toUnixTimestamp64Milli(min(ts))) AS dur
  FROM (
  ` + scan + `
  )
  GROUP BY cur, visit
)
GROUP BY cur`
	return b.stmt(sql), nil
}

// seriesStmt: rows (b, pageviews, visitors, visits, bounces, total_ms) per
// bucket with data.
func (pl *webPlan) seriesStmt() (Stmt, *api.Error) {
	b := newBinder()
	pl.bindBase(b)
	b.named("tz", tString, pl.tz)
	scan, err := pl.scan(b, "from", "")
	if err != nil {
		return Stmt{}, err
	}
	sql := `SELECT b, sum(pv) AS pageviews, uniq(d) AS visitors, count() AS visits,
  countIf(pv = 1) AS bounces, sum(dur) AS total_ms
FROM (
  SELECT ` + bucketSQL("ts", pl.req.Interval) + ` AS b, visit, any(distinct_id) AS d,
    countIf(name = '` + pageviewName + `') AS pv,
    toInt64(toUnixTimestamp64Milli(max(ts)) - toUnixTimestamp64Milli(min(ts))) AS dur
  FROM (
  ` + scan + `
  )
  GROUP BY b, visit
)
GROUP BY b
ORDER BY b`
	return b.stmt(sql), nil
}

// webDims: the value expression of each ranking (all text; missing = ”).
var webDims = map[api.WebRanking]string{
	api.WebPages:       "ifNull(props.`path`.:String, '')",
	api.WebReferrers:   "ifNull(props.`referrer_domain`.:String, '')",
	api.WebUTMSource:   "ifNull(props.`utm_source`.:String, '')",
	api.WebUTMMedium:   "ifNull(props.`utm_medium`.:String, '')",
	api.WebUTMCampaign: "ifNull(props.`utm_campaign`.:String, '')",
	api.WebCountries:   "toString(country)",
	api.WebBrowsers:    "ifNull(props.`browser`.:String, '')",
	api.WebOS:          "ifNull(props.`os`.:String, '')",
	api.WebDevices:     "ifNull(props.`device`.:String, '')",
	api.WebEvents:      "toString(name)",
}

// visitLevel rankings attribute a visit to the value on its first pageview.
func visitLevel(k api.WebRanking) bool {
	switch k {
	case api.WebReferrers, api.WebUTMSource, api.WebUTMMedium, api.WebUTMCampaign:
		return true
	}
	return false
}

// rankingStmt: rows (v, pageviews, visitors, events), already ordered and
// limited.
func (pl *webPlan) rankingStmt(t api.WebTop) (Stmt, *api.Error) {
	b := newBinder()
	pl.bindBase(b)
	scan, err := pl.scan(b, "from", webDims[t.Kind]+" AS v")
	if err != nil {
		return Stmt{}, err
	}
	limit := "\nLIMIT " + itoa(t.Limit)
	var sql string
	switch {
	case visitLevel(t.Kind):
		having := "HAVING pv > 0"
		outer := ""
		if t.Kind != api.WebReferrers {
			outer = "\nWHERE src != ''" // visits without a campaign are not a row
		}
		sql = `SELECT src AS value, sum(pv) AS pageviews, uniq(d) AS visitors, sum(n) AS events
FROM (
  SELECT visit, any(distinct_id) AS d, countIf(name = '` + pageviewName + `') AS pv, count() AS n,
    argMinIf(v, ts, name = '` + pageviewName + `') AS src
  FROM (
  ` + scan + `
  )
  GROUP BY visit
  ` + having + `
)` + outer + `
GROUP BY src
ORDER BY visitors DESC, pageviews DESC, src` + limit
	case t.Kind == api.WebEvents:
		sql = `SELECT v, toUInt64(0) AS pageviews, uniq(distinct_id) AS visitors, count() AS events
FROM (
  ` + scan + `
)
WHERE name != '` + pageviewName + `'
GROUP BY v
ORDER BY events DESC, visitors DESC, v` + limit
	case t.Kind == api.WebPages:
		sql = `SELECT v, count() AS pageviews, uniq(distinct_id) AS visitors, toUInt64(0) AS events
FROM (
  ` + scan + `
)
WHERE name = '` + pageviewName + `'
GROUP BY v
ORDER BY pageviews DESC, visitors DESC, v` + limit
	default:
		sql = `SELECT v, countIf(name = '` + pageviewName + `') AS pageviews, uniq(distinct_id) AS visitors, toUInt64(0) AS events
FROM (
  ` + scan + `
)
GROUP BY v
ORDER BY visitors DESC, pageviews DESC, v` + limit
	}
	return b.stmt(sql), nil
}

func summaryOf(pv, custom, visitors, visits, bounces uint64, totalMs int64) api.WebSummary {
	s := api.WebSummary{Pageviews: int64(pv), Events: int64(custom), Visitors: int64(visitors),
		Visits: int64(visits), Bounces: int64(bounces)}
	if visits > 0 {
		s.BounceRate = float64(bounces) / float64(visits)
		s.AvgVisitMs = totalMs / int64(visits)
	}
	return s
}

// Web runs the overview for a resolved project.
func (h *Handler) Web(ctx context.Context, projectID int64, req api.WebRequest) (*api.WebResponse, error) {
	pl, aerr := planWeb(req, projectID)
	if aerr != nil {
		return nil, aerr
	}
	n := len(pl.buckets)
	out := &api.WebResponse{Interval: pl.req.Interval, BucketsMs: pl.buckets, PreviousFromMs: pl.prevFrom,
		Pageviews: make([]int64, n), Visitors: make([]int64, n),
		Visits: make([]int64, n), BounceRate: make([]float64, n), AvgVisitMs: make([]int64, n),
		Rankings: make([]api.WebRankingResult, len(pl.top))}
	idx := make(map[int64]int, len(pl.buckets))
	for i, b := range pl.buckets {
		idx[b] = i
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(webConcurrency)
	g.Go(func() error {
		st, aerr := pl.summaryStmt()
		if aerr != nil {
			return aerr
		}
		return h.run.each(gctx, st, nil, func(rows driver.Rows) error {
			var cur uint8
			var pv, custom, visitors, visits, bounces uint64
			var total int64
			if err := rows.Scan(&cur, &pv, &custom, &visitors, &visits, &bounces, &total); err != nil {
				return err
			}
			s := summaryOf(pv, custom, visitors, visits, bounces, total)
			if cur == 1 {
				out.Summary = s
			} else {
				out.Previous = s
			}
			return nil
		})
	})
	g.Go(func() error {
		st, aerr := pl.seriesStmt()
		if aerr != nil {
			return aerr
		}
		return h.run.each(gctx, st, nil, func(rows driver.Rows) error {
			var b int64
			var pv, u, visits, bounces uint64
			var totalMs int64
			if err := rows.Scan(&b, &pv, &u, &visits, &bounces, &totalMs); err != nil {
				return err
			}
			i, ok := idx[b]
			if !ok {
				return api.Errorf(api.CodeInternal, "bucket %d not in the generated list (tz %s)", b, pl.tz)
			}
			out.Pageviews[i], out.Visitors[i], out.Visits[i] = int64(pv), int64(u), int64(visits)
			if visits > 0 {
				out.BounceRate[i] = float64(bounces) / float64(visits)
				out.AvgVisitMs[i] = totalMs / int64(visits)
			}
			return nil
		})
	})
	for i, t := range pl.top {
		g.Go(func() error {
			st, aerr := pl.rankingStmt(t)
			if aerr != nil {
				return aerr
			}
			res := api.WebRankingResult{Kind: t.Kind, Rows: []api.WebRow{}}
			err := h.run.each(gctx, st, nil, func(rows driver.Rows) error {
				var r api.WebRow
				var pv, u, n uint64
				if err := rows.Scan(&r.Value, &pv, &u, &n); err != nil {
					return err
				}
				r.Pageviews, r.Visitors = int64(pv), int64(u)
				if t.Kind == api.WebEvents {
					r.Events = int64(n)
				}
				res.Rows = append(res.Rows, r)
				return nil
			})
			out.Rankings[i] = res
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

func (h *Handler) registerWeb(mux *http.ServeMux) {
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQueryWeb), h.web)
}

func (h *Handler) web(w http.ResponseWriter, r *http.Request) {
	var req api.WebRequest
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	pid, err := h.project(r.Context(), req.Filter.Project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	start := time.Now()
	resp, err := h.Web(r.Context(), pid, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logQuery(r.Context(), "web", start, slog.Int64("project_id", pid), slog.Int("rankings", len(resp.Rankings)))
	httpd.WriteJSON(w, http.StatusOK, resp)
}
