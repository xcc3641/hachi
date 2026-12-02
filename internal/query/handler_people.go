package query

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/pkg/api"
)

// M4-1 handlers: funnel, retention, persons, one person, timeline,
// crash-free. Same shape as handler.go: decode → project → plan → run →
// assemble.

func (h *Handler) registerPeople(mux *http.ServeMux) {
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQueryFunnel), h.funnel)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQueryRetention), h.retention)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQueryPersons), h.persons)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQueryCrashFree), h.crashFree)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodGet, api.PathPerson), h.person)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodGet, api.PathPersonTimeline), h.timeline)
}

// serveJSON is the common POST flow.
func serveJSON[Req any, Resp any](h *Handler, w http.ResponseWriter, r *http.Request, what string, project func(*Req) string,
	run func(context.Context, int64, Req) (*Resp, error)) {
	var req Req
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	pid, err := h.project(r.Context(), project(&req))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	start := time.Now()
	resp, err := run(r.Context(), pid, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logQuery(r.Context(), what, start, slog.Int64("project_id", pid))
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) funnel(w http.ResponseWriter, r *http.Request) {
	serveJSON(h, w, r, "funnel", func(q *api.FunnelRequest) string { return q.Filter.Project }, h.Funnel)
}

func (h *Handler) retention(w http.ResponseWriter, r *http.Request) {
	serveJSON(h, w, r, "retention", func(q *api.RetentionRequest) string { return q.Filter.Project }, h.Retention)
}

func (h *Handler) persons(w http.ResponseWriter, r *http.Request) {
	serveJSON(h, w, r, "persons", func(q *api.PersonsRequest) string { return q.Filter.Project }, h.Persons)
}

func (h *Handler) crashFree(w http.ResponseWriter, r *http.Request) {
	serveJSON(h, w, r, "crash-free", func(q *api.CrashFreeRequest) string { return q.Filter.Project }, h.CrashFree)
}

// --- funnel ---

func (h *Handler) Funnel(ctx context.Context, projectID int64, req api.FunnelRequest) (*api.FunnelResponse, error) {
	pl, aerr := planFunnel(req, projectID)
	if aerr != nil {
		return nil, aerr
	}
	var err error
	if pl.noInternal, err = h.excludeInternal(ctx, projectID, req.Filter); err != nil {
		return nil, err
	}
	var tops []string
	if req.Breakdown != nil {
		st, aerr := pl.topStmt()
		if aerr != nil {
			return nil, aerr
		}
		err := h.run.each(ctx, st, nil, func(rows driver.Rows) error {
			var bd string
			var m uint64
			if err := rows.Scan(&bd, &m); err != nil {
				return err
			}
			tops = append(tops, bd)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	st, aerr := pl.mainStmt(tops)
	if aerr != nil {
		return nil, aerr
	}
	var rows []funnelRow
	err = h.run.each(ctx, st, nil, func(rs driver.Rows) error {
		var fr funnelRow
		if err := rs.Scan(&fr.Label, &fr.G, &fr.Users, &fr.Meds); err != nil {
			return err
		}
		rows = append(rows, fr)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return pl.assemble(tops, rows), nil
}

// --- retention ---

func (h *Handler) Retention(ctx context.Context, projectID int64, req api.RetentionRequest) (*api.RetentionResponse, error) {
	pl, aerr := planRetention(req, projectID, h.now())
	if aerr != nil {
		return nil, aerr
	}
	var err error
	if pl.noInternal, err = h.excludeInternal(ctx, projectID, req.Filter); err != nil {
		return nil, err
	}
	var tops []string
	var rows []retentionRow
	if req.Breakdown != nil {
		st, aerr := pl.topStmt()
		if aerr != nil {
			return nil, aerr
		}
		err = h.run.each(ctx, st, nil, func(rs driver.Rows) error {
			var bd string
			var m uint64
			if err := rs.Scan(&bd, &m); err != nil {
				return err
			}
			tops = append(tops, bd)
			return nil
		})
		if err != nil {
			return nil, err
		}
		st, aerr = pl.breakdownStmt(tops)
		if aerr != nil {
			return nil, aerr
		}
		err = h.run.each(ctx, st, nil, func(rs driver.Rows) error {
			var rr retentionRow
			if err := rs.Scan(&rr.Kind, &rr.BD, &rr.C, &rr.RB, &rr.N); err != nil {
				return err
			}
			rows = append(rows, rr)
			return nil
		})
	} else {
		st, aerr := pl.stmt()
		if aerr != nil {
			return nil, aerr
		}
		err = h.run.each(ctx, st, nil, func(rs driver.Rows) error {
			var rr retentionRow
			if err := rs.Scan(&rr.Kind, &rr.C, &rr.RB, &rr.N); err != nil {
				return err
			}
			rows = append(rows, rr)
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	resp, aerr := pl.assembleWithBreakdowns(tops, rows)
	return resp, wrapAPI(aerr)
}

func (h *Handler) now() time.Time {
	if h.opt.Now != nil {
		return h.opt.Now()
	}
	return time.Now()
}

// --- crash-free ---

func (h *Handler) CrashFree(ctx context.Context, projectID int64, req api.CrashFreeRequest) (*api.CrashFreeResponse, error) {
	pl, aerr := planCrashFree(req, projectID)
	if aerr != nil {
		return nil, aerr
	}
	var err error
	if pl.noInternal, err = h.excludeInternal(ctx, projectID, req.Filter); err != nil {
		return nil, err
	}
	var (
		rows      []crashFreeRow
		cur, prev *api.CrashFreePeriod
		rates     []*float64
	)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(crashFreeConcurrency)
	g.Go(func() error {
		var rerr error
		rows, rerr = pl.run(gctx, h.run)
		return rerr
	})
	g.Go(func() error {
		var perr error
		cur, prev, perr = pl.runPeriods(gctx, h.run)
		return perr
	})
	g.Go(func() error {
		var serr error
		rates, serr = pl.runSeries(gctx, h.run)
		return serr
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := pl.assemble(rows)
	out.Current = cur
	out.Previous = prev
	out.PreviousFromMs = pl.prevFrom
	out.Interval = pl.interval
	out.BucketsMs = pl.buckets
	out.Rates = rates
	return out, nil
}

// --- persons ---

func (h *Handler) Persons(ctx context.Context, projectID int64, req api.PersonsRequest) (*api.PersonsResponse, error) {
	pl, aerr := planPersons(req, projectID)
	if aerr != nil {
		return nil, aerr
	}
	var err error
	if pl.noInternal, err = h.excludeInternal(ctx, projectID, req.Filter); err != nil {
		return nil, err
	}
	st, aerr := pl.listStmt()
	if aerr != nil {
		return nil, aerr
	}
	out := &api.PersonsResponse{Persons: []api.Person{}}
	err = h.run.each(ctx, st, nil, func(rows driver.Rows) error {
		var p api.Person
		var n uint64
		if err := rows.Scan(&p.DistinctID, &p.FirstSeenMs, &p.LastSeenMs, &n); err != nil {
			return err
		}
		p.EventCount = int64(n)
		out.Persons = append(out.Persons, p)
		return nil
	})
	if err != nil || len(out.Persons) == 0 {
		return out, err
	}
	ids := make([]string, len(out.Persons))
	for i, p := range out.Persons {
		ids[i] = p.DistinctID
	}
	props, err := h.profiles(ctx, projectID, ids)
	if err != nil {
		return nil, err
	}
	aliases, err := h.aliasesOf(ctx, projectID, ids)
	if err != nil {
		return nil, err
	}
	for i := range out.Persons {
		p := &out.Persons[i]
		if pr, ok := props[p.DistinctID]; ok {
			p.Identified, p.Props = true, pr
		}
		p.Aliases = aliases[p.DistinctID]
	}
	if len(out.Persons) == pl.limit {
		last := out.Persons[len(out.Persons)-1]
		out.NextCursor = api.EncodeCursor(last.LastSeenMs, last.DistinctID)
	}
	return out, nil
}

// profiles reads profile rows; a present key = the id has a row.
func (h *Handler) profiles(ctx context.Context, projectID int64, ids []string) (map[string]map[string]json.RawMessage, error) {
	out := map[string]map[string]json.RawMessage{}
	err := h.run.each(ctx, profilesStmt(projectID, ids), nil, func(rows driver.Rows) error {
		var id, js string
		if err := rows.Scan(&id, &js); err != nil {
			return err
		}
		m, err := decodeProps(js)
		if err != nil {
			return err
		}
		out[id] = m
		return nil
	})
	return out, err
}

// aliasesOf maps each person to their merged anonymous ids (sorted).
func (h *Handler) aliasesOf(ctx context.Context, projectID int64, ids []string) (map[string][]string, error) {
	out := map[string][]string{}
	err := h.run.each(ctx, aliasesOfStmt(projectID, ids), nil, func(rows driver.Rows) error {
		var anon, d string
		if err := rows.Scan(&anon, &d); err != nil {
			return err
		}
		out[d] = append(out[d], anon)
		return nil
	})
	return out, err
}

// --- one person ---

func (h *Handler) person(w http.ResponseWriter, r *http.Request) {
	var req api.PersonRequest
	if err := api.DecodeQuery(r.URL.Query(), &req); err != nil {
		h.fail(w, r, err)
		return
	}
	pid, err := h.project(r.Context(), req.Project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	p, err := h.Person(r.Context(), pid, r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, p)
}

// Person resolves id (a distinct_id or a merged anonymous id) and returns
// the person: own profile, merged anonymous ids with their own profile
// properties, all-time activity and crash count. 404 when nothing is known.
func (h *Handler) Person(ctx context.Context, projectID int64, id string) (*api.Person, error) {
	if id == "" || len(id) > maxIDLen {
		return nil, api.Errorf(api.CodeInvalidRequest, "bad person id")
	}
	real := id
	err := h.run.each(ctx, resolveStmt(projectID, id), nil, func(rows driver.Rows) error { return rows.Scan(&real) })
	if err != nil {
		return nil, err
	}
	p := &api.Person{DistinctID: real}
	aliases, err := h.aliasesOf(ctx, projectID, []string{real})
	if err != nil {
		return nil, err
	}
	p.Aliases = aliases[real]
	ids := append([]string{real}, p.Aliases...)
	props, err := h.profiles(ctx, projectID, ids)
	if err != nil {
		return nil, err
	}
	if pr, ok := props[real]; ok {
		p.Identified, p.Props = true, pr
	}
	for _, a := range p.Aliases {
		if pr := props[a]; len(pr) > 0 {
			if p.AliasProps == nil {
				p.AliasProps = map[string]map[string]json.RawMessage{}
			}
			p.AliasProps[a] = pr
		}
	}
	var n, events, crashes uint64
	err = h.run.each(ctx, statsStmt(projectID, ids), nil, func(rows driver.Rows) error {
		return rows.Scan(&n, &p.FirstSeenMs, &p.LastSeenMs, &events, &crashes)
	})
	if err != nil {
		return nil, err
	}
	if n == 0 {
		p.FirstSeenMs, p.LastSeenMs = 0, 0
		if len(props) == 0 && len(p.Aliases) == 0 {
			return nil, api.Errorf(api.CodeNotFound, "person %q not found", id)
		}
	}
	p.EventCount, p.CrashCount = int64(events), int64(crashes)
	return p, nil
}

// --- timeline ---

const defaultTimelineRange = 7 * 24 * time.Hour

func (h *Handler) timeline(w http.ResponseWriter, r *http.Request) {
	var req api.TimelineRequest
	if err := api.DecodeQuery(r.URL.Query(), &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if req.Project == "" {
		h.fail(w, r, api.Errorf(api.CodeInvalidRequest, "project is required"))
		return
	}
	p, err := h.opt.Auth.ResolveProject(r.Context(), req.Project)
	if err == nil {
		err = httpd.RequireProject(r.Context(), p.ID)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	start := time.Now()
	resp, err := h.Timeline(r.Context(), p.ID, r.PathValue("id"), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logQuery(r.Context(), "timeline", start, slog.Int64("project_id", p.ID), slog.Int("items", len(resp.Items)), slog.Bool("partial", resp.Partial))
	httpd.WriteJSON(w, http.StatusOK, resp)
}

// timelineRange fills the defaults: to = now + 10 min (devices slightly
// ahead are not clock-corrected), from = to − 7 days. Older pages: pass from_ms.
func timelineRange(req api.TimelineRequest, now time.Time) (from, to int64, _ *api.Error) {
	to = req.ToMs
	if to == 0 {
		to = now.Add(10 * time.Minute).UnixMilli()
	}
	from = req.FromMs
	if from == 0 {
		from = to - defaultTimelineRange.Milliseconds()
	}
	if from >= to {
		return 0, 0, api.Errorf(api.CodeInvalidRequest, "from_ms must be before to_ms")
	}
	return from, to, nil
}

// Timeline: one page of the person's events and crashes, newest first. The
// page comes from ClickHouse (the person's events under every alias; crashes
// are their `$exception` mirrors, same ids, so one keyset cursor covers
// both); the `$exception` rows are then filled with the crash summary from
// Postgres in one query. Without ClickHouse the page is Postgres crashes only
// (Partial).
func (h *Handler) Timeline(ctx context.Context, projectID int64, id string, req api.TimelineRequest) (*api.TimelineResponse, error) {
	if id == "" || len(id) > maxIDLen {
		return nil, api.Errorf(api.CodeInvalidRequest, "bad person id")
	}
	from, to, aerr := timelineRange(req, h.now())
	if aerr != nil {
		return nil, aerr
	}
	limit, aerr := pageLimit(req.Limit)
	if aerr != nil {
		return nil, aerr
	}
	var cms int64
	var cid string
	if req.Cursor != "" {
		var err error
		cms, cid, err = api.DecodeCursor(req.Cursor)
		if _, perr := uuid.Parse(cid); err != nil || perr != nil {
			return nil, api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
	}
	err := h.ready()
	var resp *api.TimelineResponse
	if err == nil {
		resp, err = h.timelineCH(ctx, projectID, id, from, to, req.Cursor, limit)
	}
	if isUnavailable(err) {
		return h.timelinePG(ctx, projectID, id, from, to, cms, cid, req.Cursor != "", limit)
	}
	return resp, err
}

func isUnavailable(err error) bool {
	var ae *api.Error
	return errors.As(err, &ae) && ae.Code == api.CodeUnavailable
}

func (h *Handler) timelineCH(ctx context.Context, projectID int64, id string, from, to int64, cursor string, limit int) (*api.TimelineResponse, error) {
	person, err := h.Person(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	evs, _, err := h.Events(ctx, projectID, api.EventsRequest{
		Filter:     api.Filter{Project: "-", FromMs: from, ToMs: to, IncludeInternal: true},
		DistinctID: person.DistinctID, Cursor: cursor, Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	resp := &api.TimelineResponse{Person: *person, Items: make([]api.TimelineItem, 0, len(evs.Events)), NextCursor: evs.NextCursor}
	var crashIDs []string
	for i := range evs.Events {
		e := &evs.Events[i]
		if e.Name != exceptionName {
			resp.Items = append(resp.Items, api.TimelineItem{Kind: api.TimelineEvent, TS: e.TS, Event: e})
			continue
		}
		c := crashFromProps(e)
		resp.Items = append(resp.Items, api.TimelineItem{Kind: api.TimelineCrash, TS: e.TS, Crash: c})
		if c.EventID != "" {
			crashIDs = append(crashIDs, c.EventID)
		}
	}
	if len(crashIDs) > 0 && h.opt.PG != nil {
		sums, err := h.crashSummaries(ctx, projectID, crashIDs)
		if err != nil {
			// The CH mirror already has issue / short ID / level; only the
			// title is missing. Mark the page so the client can tell.
			h.log.LogAttrs(ctx, slog.LevelWarn, "timeline crash summaries", slog.String("err", err.Error()))
			resp.Partial = true
		}
		for _, it := range resp.Items {
			if it.Crash != nil {
				if s, ok := sums[it.Crash.EventID]; ok {
					*it.Crash = s
				}
			}
		}
	}
	return resp, nil
}

// crashFromProps is the crash summary carried by a `$exception` mirror
// (D26 props); Postgres adds the title.
func crashFromProps(e *api.Event) *api.TimelineCrashRef {
	c := &api.TimelineCrashRef{Environment: e.Environment}
	str := func(k string) string {
		var s string
		_ = json.Unmarshal(e.Props[k], &s)
		return s
	}
	c.EventID = strings.ToLower(strings.ReplaceAll(str("event_id"), "-", ""))
	c.ShortID = str("short_id")
	c.Level = api.Level(str("level"))
	c.Release = str("release")
	if raw := e.Props["issue_id"]; len(raw) > 0 {
		c.IssueID, _ = strconv.ParseInt(string(raw), 10, 64)
	}
	return c
}

const crashSummarySQL = `SELECT replace(ce.event_id::text, '-', ''), floor(extract(epoch FROM ce.ts) * 1000)::bigint, COALESCE(ce.issue_id, 0),
  COALESCE(p.short_prefix || '-' || i.short_number, ''), COALESCE(i.title, ''), COALESCE(ce.level, ''),
  COALESCE(ce.release, ''), COALESCE(ce.environment, '')
FROM crash_events ce
LEFT JOIN issues i ON i.id = ce.issue_id
LEFT JOIN projects p ON p.id = ce.project_id
WHERE ce.project_id = $1`

// crashSummaries reads the crash summaries of the given Sentry event ids
// (32 hex) in one query.
func (h *Handler) crashSummaries(ctx context.Context, projectID int64, ids []string) (map[string]api.TimelineCrashRef, error) {
	rows, err := h.opt.PG.Query(ctx, crashSummarySQL+" AND ce.event_id = ANY($2::uuid[])", projectID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]api.TimelineCrashRef{}
	for rows.Next() {
		c, _, err := scanCrash(rows)
		if err != nil {
			return nil, err
		}
		out[c.EventID] = c
	}
	return out, rows.Err()
}

type pgRow interface{ Scan(...any) error }

func scanCrash(r pgRow) (api.TimelineCrashRef, int64, error) {
	var c api.TimelineCrashRef
	var ms int64
	var level string
	err := r.Scan(&c.EventID, &ms, &c.IssueID, &c.ShortID, &c.Title, &level, &c.Release, &c.Environment)
	c.Level = api.Level(level)
	return c, ms, err
}

// timelinePG is the degraded timeline: crashes stored under exactly this
// distinct_id (aliases live in ClickHouse), keyed by the id of their
// `$exception` mirror so cursors stay valid when ClickHouse comes back.
func (h *Handler) timelinePG(ctx context.Context, projectID int64, id string, from, to, cms int64, cid string, hasCursor bool, limit int) (*api.TimelineResponse, error) {
	if h.opt.PG == nil {
		return nil, &api.Error{Code: api.CodeUnavailable, Message: "clickhouse unavailable", Status: api.CodeUnavailable.Status()}
	}
	hi := to
	if hasCursor && cms+1 < hi {
		hi = cms + 1
	}
	// Fetch a little more than a page: rows sharing the cursor's millisecond
	// are ordered by mirror id in Go.
	rows, err := h.opt.PG.Query(ctx, crashSummarySQL+` AND ce.distinct_id = $2
  AND ce.ts >= to_timestamp($3::float8 / 1000) AND ce.ts < to_timestamp($4::float8 / 1000)
ORDER BY ce.ts DESC LIMIT $5`, projectID, id, from, hi, limit+100)
	if err != nil {
		return nil, &api.Error{Code: api.CodeUnavailable, Message: "clickhouse and postgres unavailable", Status: api.CodeUnavailable.Status()}
	}
	defer rows.Close()
	type item struct {
		ms  int64
		mid string
		c   api.TimelineCrashRef
	}
	var items []item
	for rows.Next() {
		c, ms, err := scanCrash(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item{ms, crash.ExceptionID(c.EventID), c})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ms != items[j].ms {
			return items[i].ms > items[j].ms
		}
		return items[i].mid > items[j].mid
	})
	resp := &api.TimelineResponse{Person: api.Person{DistinctID: id}, Items: []api.TimelineItem{}, Partial: true}
	for _, it := range items {
		if hasCursor && (it.ms > cms || it.ms == cms && it.mid >= cid) {
			continue
		}
		c := it.c
		resp.Items = append(resp.Items, api.TimelineItem{Kind: api.TimelineCrash, TS: it.ms, Crash: &c})
		if len(resp.Items) == limit {
			resp.NextCursor = api.EncodeCursor(it.ms, it.mid)
			break
		}
	}
	return resp, nil
}
