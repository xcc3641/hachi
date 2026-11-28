package query

import (
	"context"
	"sort"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

// Crash-free users by app version (POST /v1/query/crash-free, X2), all in
// ClickHouse: the crash pipeline mirrors every crash as an `$exception`
// analytics event (D26) whose app_version / build come from
// grouping.ParseRelease(release) (D17), so both sides share the columns.
//
//   - users (per app_version, build): distinct people (aliases merged) with
//     any event, $exception included, so crashed ⊆ users. Events without a
//     distinct_id or an app_version are not counted.
//   - crashed_users: those of them with a matching $exception that has a
//     user.id. A release with "+build" matches (version, build); a release
//     without one matches the version, so the person counts as crashed on
//     every build of that version they were active on (D17).
//   - crash_events: $exception events of the row, with or without user.id.
//   - unhandled_only: only crashes with props.handled = false.

const (
	defaultCrashFreeRows = 10
	maxCrashFreeRows     = 1000
)

type crashFreePlan struct {
	req         api.CrashFreeRequest
	projectID   int64
	limit       int
	noInternal  bool
	versionOnly bool // group by app_version only (CrashFreeByRelease)
}

func planCrashFree(req api.CrashFreeRequest, projectID int64) (*crashFreePlan, *api.Error) {
	if err := checkFilter(req.Filter); err != nil {
		return nil, err
	}
	if _, _, err := loadTZ(req.Filter.TZ); err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit == 0 {
		limit = defaultCrashFreeRows
	}
	if limit < 1 || limit > maxCrashFreeRows {
		return nil, api.Errorf(api.CodeInvalidRequest, "limit must be 1–%d", maxCrashFreeRows)
	}
	pl := &crashFreePlan{req: req, projectID: projectID, limit: limit}
	if _, err := pl.stmt(); err != nil {
		return nil, err
	}
	return pl, nil
}

func (pl *crashFreePlan) stmt() (Stmt, *api.Error) {
	b := newBinder()
	f := pl.req.Filter
	base, err := scope(b, pl.projectID, f, f.ToMs, pl.noInternal)
	if err != nil {
		return Stmt{}, err
	}
	isCrash := "name = '" + exceptionName + "'"
	if pl.req.UnhandledOnly {
		isCrash += " AND props.handled.:Bool = false"
	}
	rel := "ifNull(props.release.:String, '')"
	crashes := func(withBuild bool) string {
		cols, has := "app_version", "= 0"
		if withBuild {
			cols, has = "app_version, build", "> 0"
		}
		where := append(append([]string(nil), base...), isCrash, "distinct_id != ''", "position("+rel+", '+') "+has)
		return "SELECT " + ch.PersonKeyExpr + ", " + cols + " FROM events\n    WHERE " + join(where, "\n      AND ")
	}
	inner := "SELECT app_version, build, " + ch.PersonKeyExpr + " AS pk, distinct_id != '' AS has, (" + isCrash + ") AS isx, " + rel + " AS rel,\n" +
		"    (pk, app_version, build) IN (\n    " + crashes(true) + ")\n    OR (pk, app_version) IN (\n    " + crashes(false) + ") AS crashed\n" +
		"  FROM events\n  WHERE " + join(append(append([]string(nil), base...), "app_version != ''"), "\n    AND ")
	group, buildCol := "app_version, build", "build"
	if pl.versionOnly {
		group, buildCol = "app_version", "'' AS build"
	}
	sql := "SELECT app_version, " + buildCol + ", uniqExactIf(pk, has) AS users, uniqExactIf(pk, has AND crashed) AS crashed_users,\n" +
		"  countIf(isx) AS crash_events, anyIf(rel, isx AND rel != '') AS release\nFROM (\n  " + inner + "\n)\nGROUP BY " + group
	return b.stmt(sql), nil
}

type crashFreeRow struct {
	Version, Build, Release    string
	Users, Crashed, CrashCount uint64
}

func (r crashFreeRow) api() api.CrashFreeRow {
	out := api.CrashFreeRow{AppVersion: r.Version, Build: r.Build, Release: r.Release, Users: int64(r.Users),
		CrashedUsers: int64(r.Crashed), CrashEvents: int64(r.CrashCount)}
	if r.Users > 0 {
		v := 1 - float64(r.Crashed)/float64(r.Users)
		out.CrashFreeRate = &v
	}
	return out
}

func (pl *crashFreePlan) run(ctx context.Context, run *runner) ([]crashFreeRow, error) {
	st, aerr := pl.stmt()
	if aerr != nil {
		return nil, aerr
	}
	var rows []crashFreeRow
	err := run.each(ctx, st, nil, func(rs driver.Rows) error {
		var r crashFreeRow
		if err := rs.Scan(&r.Version, &r.Build, &r.Users, &r.Crashed, &r.CrashCount, &r.Release); err != nil {
			return err
		}
		rows = append(rows, r)
		return nil
	})
	return rows, err
}

// assemble keeps the top `limit` versions by users, then orders them newest
// version first (grouping.CompareReleaseVersions; text order when the two do
// not parse).
func (pl *crashFreePlan) assemble(rows []crashFreeRow) *api.CrashFreeResponse {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Users != rows[j].Users {
			return rows[i].Users > rows[j].Users
		}
		return newer(rows[i], rows[j])
	})
	if len(rows) > pl.limit {
		rows = rows[:pl.limit]
	}
	sort.SliceStable(rows, func(i, j int) bool { return newer(rows[i], rows[j]) })
	out := &api.CrashFreeResponse{Rows: make([]api.CrashFreeRow, len(rows))}
	for i, r := range rows {
		out.Rows[i] = r.api()
	}
	return out
}

func versionText(r crashFreeRow) string {
	if r.Build == "" {
		return r.Version
	}
	return r.Version + "+" + r.Build
}

func newer(a, b crashFreeRow) bool {
	x, y := versionText(a), versionText(b)
	if c, ok := grouping.CompareReleaseVersions(x, y); ok && c != 0 {
		return c > 0
	}
	return x > y
}

// Rate is the crash-free figure of one release (CrashFreeByRelease).
type Rate struct {
	Users        int64
	CrashedUsers int64
	CrashEvents  int64
	// CrashFreeRate is 1 − CrashedUsers / Users; nil when Users = 0.
	CrashFreeRate *float64
}

// ReleaseKey is the key of a Sentry release in CrashFreeByRelease's map:
// "<version>+<build>", or "<version>" when the release has no build (D17).
// "" when the release does not parse.
func ReleaseKey(release string) string {
	_, v, b, ok := grouping.ParseRelease(release)
	if !ok {
		return ""
	}
	if b == "" {
		return v
	}
	return v + "+" + b
}

// CrashFreeByRelease is the crash-free rate of every app version active in
// [fromMs, toMs), for GET /v1/releases (M3-5): look a release up with
// ReleaseKey(release). Keys "<version>+<build>" are the (version, build)
// rows of POST /v1/query/crash-free; keys "<version>" aggregate all builds
// of the version (people counted once), for releases without "+build".
// Internal users are excluded as in the query API's default; conn is the
// server's ClickHouse connection; the usual 30 s / 1 GiB limits apply.
func CrashFreeByRelease(ctx context.Context, conn driver.Conn, projectID, fromMs, toMs int64) (map[string]Rate, error) {
	run := &runner{conn: conn, timeout: DefaultTimeout, maxMemory: DefaultMaxMemory}
	f := api.Filter{Project: "-", FromMs: fromMs, ToMs: toMs}
	pl, aerr := planCrashFree(api.CrashFreeRequest{Filter: f}, projectID)
	if aerr != nil {
		return nil, aerr
	}
	var n uint64
	if err := run.each(ctx, hasInternalStmt(projectID), nil, func(rows driver.Rows) error { return rows.Scan(&n) }); err != nil {
		return nil, err
	}
	pl.noInternal = n > 0
	out := map[string]Rate{}
	for _, vo := range []bool{false, true} {
		pl.versionOnly = vo
		rows, err := pl.run(ctx, run)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			a := r.api()
			key := versionText(r)
			if vo {
				key = r.Version
			}
			out[key] = Rate{Users: a.Users, CrashedUsers: a.CrashedUsers, CrashEvents: a.CrashEvents, CrashFreeRate: a.CrashFreeRate}
		}
	}
	return out, nil
}
