package query

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"golang.org/x/sync/errgroup"

	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

const (
	homeDays            = 15 // 14 days before today + today
	maxHomeProjects     = 50
	homeConcurrency     = 4
	homePlatformLimit   = 12
)

func (h *Handler) homeSummary(w http.ResponseWriter, r *http.Request) {
	var req api.HomeSummaryRequest
	if err := api.DecodeQuery(r.URL.Query(), &req); err != nil {
		h.fail(w, r, err)
		return
	}
	projects, err := h.resolveHomeProjects(r.Context(), req.Projects)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	start := time.Now()
	resp, err := h.HomeSummary(r.Context(), projects, req.TZ)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logQuery(r.Context(), "home-summary", start, slog.Int("projects", len(resp.Projects)))
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func parseHomeProjectSlugs(raw string) ([]string, *api.Error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimSpace(part)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) > maxHomeProjects {
			return nil, api.Errorf(api.CodeInvalidRequest, "at most %d projects per home summary request", maxHomeProjects)
		}
	}
	return out, nil
}

func (h *Handler) resolveHomeProjects(ctx context.Context, raw string) ([]api.Project, error) {
	slugs, aerr := parseHomeProjectSlugs(raw)
	if aerr != nil {
		return nil, aerr
	}
	if len(slugs) == 0 {
		all, err := h.opt.Auth.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		pr, _ := httpd.PrincipalFrom(ctx)
		var out []api.Project
		for _, p := range all {
			if p.Disabled {
				continue
			}
			if !pr.CanProject(p.ID) {
				continue
			}
			out = append(out, p)
			if len(out) >= maxHomeProjects {
				break
			}
		}
		return out, nil
	}
	out := make([]api.Project, 0, len(slugs))
	for _, slug := range slugs {
		p, err := h.opt.Auth.GetProject(ctx, slug)
		if err != nil {
			return nil, err
		}
		if err := httpd.RequireProject(ctx, p.ID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func homeDayStarts(now time.Time, loc *time.Location) []int64 {
	y, m, d := now.In(loc).Date()
	out := make([]int64, homeDays)
	for i := range homeDays {
		out[i] = time.Date(y, m, d-(homeDays-1-i), 0, 0, 0, 0, loc).UnixMilli()
	}
	return out
}

func projectSources(p api.Project) []api.Source {
	if len(p.Sources) == 0 {
		return []api.Source{api.SourceApp}
	}
	return p.Sources
}

func hasAppSource(p api.Project) bool {
	return slices.Contains(projectSources(p), api.SourceApp)
}

// HomeSummary computes the aggregated overview metrics (DAU/WAU/MAU, 15-day
// daily trend, App platform DAU/WAU/MAU breakdown, 7d/24h issue counts and
// latest version crash-free rate) for every project in projects.
func (h *Handler) HomeSummary(ctx context.Context, projects []api.Project, tzReq string) (*api.HomeSummaryResponse, error) {
	tz, loc, aerr := loadTZ(tzReq)
	if aerr != nil {
		return nil, aerr
	}
	now := h.now()
	nowMs := now.UnixMilli()
	daysMs := homeDayStarts(now, loc)
	resp := &api.HomeSummaryResponse{
		TZ:       tz,
		NowMs:    nowMs,
		DaysMs:   daysMs,
		Projects: make([]api.HomeProjectSummary, 0, len(projects)),
	}
	if len(projects) == 0 {
		return resp, nil
	}
	if err := h.ready(); err != nil {
		return nil, err
	}

	pids := make([]int64, len(projects))
	var appProjects []api.Project
	var appIDs []int64
	for i, p := range projects {
		pids[i] = p.ID
		if hasAppSource(p) {
			appProjects = append(appProjects, p)
			appIDs = append(appIDs, p.ID)
		}
	}

	dayStartMs := daysMs[homeDays-1]
	weekFromMs := now.Add(-7 * 24 * time.Hour).UnixMilli()
	monthFromMs := now.Add(-30 * 24 * time.Hour).UnixMilli()
	scanDailyFromMs := daysMs[0]

	internalSet, err := h.internalProjects(ctx, pids)
	if err != nil {
		return nil, err
	}
	hasAnyInternal := len(internalSet) > 0

	type srcKey struct {
		pid int64
		src api.Source
	}
	type activeTriple struct{ dau, wau, mau int64 }

	dayIdx := make(map[int64]int, len(daysMs))
	for i, ms := range daysMs {
		dayIdx[ms] = i
	}

	var (
		mu        sync.Mutex
		dailyMap  = map[srcKey][]int64{}
		activeMap = map[srcKey]activeTriple{}
		platMap   = map[int64][]api.HomePlatformActive{}
		issueMap  = map[int64]api.HomeCrashSummary{}
		cfMap     = map[int64]struct {
			ver  string
			rate *float64
		}{}
	)

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(homeConcurrency)

	// 1. ClickHouse 15-day daily active users by (project, source).
	g.Go(func() error {
		st := homeDailyStmt(pids, scanDailyFromMs, nowMs, tz, hasAnyInternal)
		return h.run.each(gctx, st, nil, func(rs driver.Rows) error {
			var pid int64
			var src string
			var b int64
			var u uint64
			if err := rs.Scan(&pid, &src, &b, &u); err != nil {
				return err
			}
			di, ok := dayIdx[b]
			if !ok {
				return nil
			}
			k := srcKey{pid: pid, src: api.Source(src)}
			mu.Lock()
			arr := dailyMap[k]
			if arr == nil {
				arr = make([]int64, homeDays)
				dailyMap[k] = arr
			}
			arr[di] = int64(u)
			mu.Unlock()
			return nil
		})
	})

	// 2. ClickHouse exact DAU / WAU / MAU by (project, source).
	g.Go(func() error {
		st := homeActiveStmt(pids, monthFromMs, weekFromMs, dayStartMs, nowMs, hasAnyInternal)
		return h.run.each(gctx, st, nil, func(rs driver.Rows) error {
			var pid int64
			var src string
			var dau, wau, mau uint64
			if err := rs.Scan(&pid, &src, &dau, &wau, &mau); err != nil {
				return err
			}
			k := srcKey{pid: pid, src: api.Source(src)}
			mu.Lock()
			activeMap[k] = activeTriple{dau: int64(dau), wau: int64(wau), mau: int64(mau)}
			mu.Unlock()
			return nil
		})
	})

	// 3. ClickHouse App per-platform DAU / WAU / MAU (excludes web).
	if len(appIDs) > 0 {
		g.Go(func() error {
			st := homePlatformStmt(appIDs, monthFromMs, weekFromMs, dayStartMs, nowMs, hasAnyInternal)
			return h.run.each(gctx, st, nil, func(rs driver.Rows) error {
				var pid int64
				var plat string
				var dau, wau, mau uint64
				if err := rs.Scan(&pid, &plat, &dau, &wau, &mau); err != nil {
					return err
				}
				if dau == 0 && wau == 0 && mau == 0 {
					return nil
				}
				mu.Lock()
				platMap[pid] = append(platMap[pid], api.HomePlatformActive{
					Platform: plat,
					DAU:      int64(dau),
					WAU:      int64(wau),
					MAU:      int64(mau),
				})
				mu.Unlock()
				return nil
			})
		})
	}

	// 4. Postgres 7d/24h new & regressed issue counts for all App projects in one query.
	if len(appIDs) > 0 && h.opt.PG != nil {
		g.Go(func() error {
			rows, err := h.opt.PG.Query(gctx, `
				SELECT project_id,
					count(*) FILTER (WHERE first_seen > $2 AND first_seen <= $3) AS new_7d,
					count(*) FILTER (WHERE first_seen > $4 AND first_seen <= $3) AS new_24h,
					count(*) FILTER (WHERE regressed_at > $2 AND regressed_at <= $3) AS reg_7d,
					count(*) FILTER (WHERE regressed_at > $4 AND regressed_at <= $3) AS reg_24h
				FROM issues
				WHERE project_id = ANY($1)
					AND (first_seen > $2 OR regressed_at > $2)
				GROUP BY project_id`,
				appIDs, now.Add(-7*24*time.Hour), now, now.Add(-24*time.Hour))
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var pid int64
				var cs api.HomeCrashSummary
				if err := rows.Scan(&pid, &cs.New7, &cs.New24, &cs.Regressed7, &cs.Regressed24); err != nil {
					return err
				}
				mu.Lock()
				issueMap[pid] = cs
				mu.Unlock()
			}
			return rows.Err()
		})
	}

	// 5. Latest version crash-free rate per App project (version rows only).
	for _, p := range appProjects {
		p := p
		g.Go(func() error {
			pl, aerr := planCrashFree(api.CrashFreeRequest{
				Filter: api.Filter{Project: p.Slug, FromMs: weekFromMs, ToMs: nowMs, TZ: tz},
				Limit:  10,
			}, p.ID)
			if aerr != nil {
				return aerr
			}
			pl.noInternal = internalSet[p.ID]
			rows, err := pl.run(gctx, h.run)
			if err != nil {
				return err
			}
			cf := pl.assemble(rows)
			if len(cf.Rows) > 0 {
				r := cf.Rows[0]
				ver := r.AppVersion
				if r.Build != "" {
					ver += " (" + r.Build + ")"
				}
				mu.Lock()
				cfMap[p.ID] = struct {
					ver  string
					rate *float64
				}{ver: ver, rate: r.CrashFreeRate}
				mu.Unlock()
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	for _, p := range projects {
		ps := api.HomeProjectSummary{Project: p.Slug}
		for _, src := range projectSources(p) {
			k := srcKey{pid: p.ID, src: src}
			daily := dailyMap[k]
			if daily == nil {
				daily = make([]int64, homeDays)
			}
			act := activeMap[k]
			ss := api.HomeSourceSummary{
				Source: src,
				DAU:    act.dau,
				WAU:    act.wau,
				MAU:    act.mau,
				Daily:  daily,
			}
			if src == api.SourceApp {
				plats := sortHomePlatforms(platMap[p.ID])
				if len(plats) > homePlatformLimit {
					plats = plats[:homePlatformLimit]
				}
				ss.Platforms = plats
			}
			ps.Sources = append(ps.Sources, ss)
		}
		if hasAppSource(p) {
			cr := issueMap[p.ID]
			if cfr, ok := cfMap[p.ID]; ok {
				cr.LatestVersion = cfr.ver
				cr.CrashFreeRate = cfr.rate
			}
			ps.Crash = &cr
		}
		resp.Projects = append(resp.Projects, ps)
	}
	return resp, nil
}

func (h *Handler) internalProjects(ctx context.Context, pids []int64) (map[int64]bool, error) {
	b := newBinder()
	inList := bindProjectIDs(b, pids)
	st := b.stmt("SELECT DISTINCT project_id FROM profiles FINAL WHERE project_id IN (" + inList + ") AND props." + quoteIdent(InternalProp) + ".:Bool = true")
	out := map[int64]bool{}
	err := h.run.each(ctx, st, nil, func(rs driver.Rows) error {
		var pid int64
		if err := rs.Scan(&pid); err != nil {
			return err
		}
		out[pid] = true
		return nil
	})
	return out, err
}

func bindProjectIDs(b *binder, pids []int64) string {
	parts := make([]string, len(pids))
	for i, id := range pids {
		parts[i] = b.bind(tInt64, i64(id))
	}
	return join(parts, ", ")
}

func multiInternalExclusion(inList string) string {
	return "(project_id, " + ch.PersonExpr + ") NOT IN (SELECT project_id, " + ch.PersonOf("project_id", "distinct_id") +
		" FROM profiles FINAL WHERE project_id IN (" + inList + ") AND props." + quoteIdent(InternalProp) + ".:Bool = true)"
}

func homeDailyStmt(pids []int64, fromMs, toMs int64, tz string, noInternal bool) Stmt {
	b := newBinder()
	inList := bindProjectIDs(b, pids)
	b.named("from", tInt64, i64(fromMs))
	b.named("to", tInt64, i64(toMs))
	b.named("tz", tString, tz)
	where := []string{
		"project_id IN (" + inList + ")",
		"ts >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')",
		"ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')",
	}
	if noInternal {
		where = append(where, multiInternalExclusion(inList))
	}
	sql := "SELECT project_id, " + sourceSQL + " AS src, " + bucketSQL("ts", api.IntervalDay) + " AS b, uniqExact(" + ch.PersonKeyExpr + ") AS u\n" +
		"FROM events\nWHERE " + join(where, "\n  AND ") + "\nGROUP BY project_id, src, b"
	return b.stmt(sql)
}

func homeActiveStmt(pids []int64, monthFromMs, weekFromMs, dayStartMs, toMs int64, noInternal bool) Stmt {
	b := newBinder()
	inList := bindProjectIDs(b, pids)
	b.named("mfrom", tInt64, i64(monthFromMs))
	b.named("wfrom", tInt64, i64(weekFromMs))
	b.named("dfrom", tInt64, i64(dayStartMs))
	b.named("to", tInt64, i64(toMs))
	where := []string{
		"project_id IN (" + inList + ")",
		"ts >= fromUnixTimestamp64Milli({mfrom:Int64}, 'UTC')",
		"ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')",
	}
	if noInternal {
		where = append(where, multiInternalExclusion(inList))
	}
	sql := "SELECT project_id, " + sourceSQL + " AS src,\n" +
		"  uniqExactIf(" + ch.PersonKeyExpr + ", ts >= fromUnixTimestamp64Milli({dfrom:Int64}, 'UTC')) AS dau,\n" +
		"  uniqExactIf(" + ch.PersonKeyExpr + ", ts >= fromUnixTimestamp64Milli({wfrom:Int64}, 'UTC')) AS wau,\n" +
		"  uniqExact(" + ch.PersonKeyExpr + ") AS mau\n" +
		"FROM events\nWHERE " + join(where, "\n  AND ") + "\nGROUP BY project_id, src"
	return b.stmt(sql)
}

func homePlatformStmt(pids []int64, monthFromMs, weekFromMs, dayStartMs, toMs int64, noInternal bool) Stmt {
	b := newBinder()
	inList := bindProjectIDs(b, pids)
	b.named("mfrom", tInt64, i64(monthFromMs))
	b.named("wfrom", tInt64, i64(weekFromMs))
	b.named("dfrom", tInt64, i64(dayStartMs))
	b.named("to", tInt64, i64(toMs))
	where := []string{
		"project_id IN (" + inList + ")",
		"ts >= fromUnixTimestamp64Milli({mfrom:Int64}, 'UTC')",
		"ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')",
		"platform != 'web'",
	}
	if noInternal {
		where = append(where, multiInternalExclusion(inList))
	}
	platExpr := "if(platform = '', " + b.str(api.BreakdownNotSet) + ", platform)"
	sql := "SELECT project_id, " + platExpr + " AS plat,\n" +
		"  uniqExactIf(" + ch.PersonKeyExpr + ", ts >= fromUnixTimestamp64Milli({dfrom:Int64}, 'UTC')) AS dau,\n" +
		"  uniqExactIf(" + ch.PersonKeyExpr + ", ts >= fromUnixTimestamp64Milli({wfrom:Int64}, 'UTC')) AS wau,\n" +
		"  uniqExact(" + ch.PersonKeyExpr + ") AS mau\n" +
		"FROM events\nWHERE " + join(where, "\n  AND ") + "\nGROUP BY project_id, plat"
	return b.stmt(sql)
}

func sortHomePlatforms(in []api.HomePlatformActive) []api.HomePlatformActive {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	rank := func(p string) int {
		if p == api.BreakdownNotSet || p == "" {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(out, func(a, b api.HomePlatformActive) int {
		if c := cmp.Compare(rank(a.Platform), rank(b.Platform)); c != 0 {
			return c
		}
		if c := cmp.Compare(b.WAU, a.WAU); c != 0 {
			return c
		}
		if c := cmp.Compare(b.MAU, a.MAU); c != 0 {
			return c
		}
		if c := cmp.Compare(b.DAU, a.DAU); c != 0 {
			return c
		}
		return cmp.Compare(a.Platform, b.Platform)
	})
	return out
}
