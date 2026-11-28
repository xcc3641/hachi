package query

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

// Funnel (POST /v1/query/funnel); docs/wire.md has the contract.
//
// windowFunnel is not used: in every mode it lets one event satisfy two
// steps (app_open → app_open is "converted" by a single app_open). The steps
// are matched per person with arrayFold instead: every event in
// [from, to + window) that matches some step is collected once
// (groupUniqArray drops re-delivered copies), sorted by (ts, event_id), and
// folded into one chain per level — chain k is the latest-starting
// sequence of k steps found so far whose steps all lie within the window of
// its first step. Each event advances a chain by at most one step (the new
// state is computed from the previous one only). A later start dominates an
// earlier one at the same level, so keeping only the latest start is exact.
// The person's level is the longest chain; its step times give the gaps for
// median_ms_from_prev and its first event gives the breakdown value.

const (
	minFunnelSteps   = 2
	maxFunnelSteps   = 10
	defaultWindow    = 7 * 24 * time.Hour
	maxWindow        = maxRange
	defaultFunnelTop = 10
)

type funnelPlan struct {
	req        api.FunnelRequest
	projectID  int64
	window     int64 // ms
	limit      int
	noInternal bool
}

func planFunnel(req api.FunnelRequest, projectID int64) (*funnelPlan, *api.Error) {
	if err := checkFilter(req.Filter); err != nil {
		return nil, err
	}
	if _, _, err := loadTZ(req.Filter.TZ); err != nil {
		return nil, err
	}
	if n := len(req.Steps); n < minFunnelSteps || n > maxFunnelSteps {
		return nil, api.Errorf(api.CodeInvalidRequest, "steps needs %d–%d entries", minFunnelSteps, maxFunnelSteps)
	}
	for i, s := range req.Steps {
		if s.Event == "" || len(s.Event) > maxNameLen {
			return nil, api.Errorf(api.CodeInvalidRequest, "steps[%d]: event is required (≤ %d bytes)", i, maxNameLen)
		}
	}
	w := req.WindowMs
	switch {
	case w == 0:
		w = defaultWindow.Milliseconds()
	case w < 0 || w > maxWindow.Milliseconds():
		return nil, api.Errorf(api.CodeInvalidRequest, "window_ms must be 1–%d", maxWindow.Milliseconds())
	}
	limit := req.Limit
	if limit == 0 {
		limit = defaultFunnelTop
	}
	if limit < 1 || limit > maxBDLimit {
		return nil, api.Errorf(api.CodeInvalidRequest, "limit must be 1–%d", maxBDLimit)
	}
	pl := &funnelPlan{req: req, projectID: projectID, window: w, limit: limit}
	if _, err := pl.mainStmt(nil); err != nil {
		return nil, err
	}
	return pl, nil
}

// scope is the shared WHERE of the M4-1 queries: project, [from, end),
// environment, filter conditions and the internal-user exclusion. It binds
// p, from and end.
func scope(b *binder, projectID int64, f api.Filter, endMs int64, noInternal bool) ([]string, *api.Error) {
	b.named("p", tInt64, i64(projectID))
	b.named("from", tInt64, i64(f.FromMs))
	b.named("end", tInt64, i64(endMs))
	parts := []string{
		"project_id = {p:Int64}",
		"ts >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')",
		"ts < fromUnixTimestamp64Milli({end:Int64}, 'UTC')",
	}
	if f.Environment != "" {
		parts = append(parts, "environment = "+b.str(f.Environment))
	}
	if noInternal {
		parts = append(parts, internalExclusion)
	}
	w, err := (&compiler{b: b}).all(f.Conditions())
	if err != nil {
		return nil, err
	}
	if w != "" {
		parts = append(parts, w)
	}
	return parts, nil
}

// personsSQL is one row per person who did step 1 in range: lvl (steps
// reached, ≥ 1), t (their step times, ms) and bd (breakdown value of the
// chain's first event; ” without breakdown).
func (pl *funnelPlan) personsSQL(b *binder) (string, *api.Error) {
	f := pl.req.Filter
	parts, err := scope(b, pl.projectID, f, f.ToMs+pl.window, pl.noInternal)
	if err != nil {
		return "", err
	}
	b.named("to", tInt64, i64(f.ToMs))
	c := &compiler{b: b}
	conds := make([]string, len(pl.req.Steps))
	mask := make([]string, len(pl.req.Steps))
	for i, s := range pl.req.Steps {
		cs := []string{"name = " + b.str(s.Event)}
		if i == 0 { // the range applies to step 1
			cs = append(cs, "ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')")
		}
		w, err := c.all(s.Where)
		if err != nil {
			err.Message = "steps[" + itoa(i) + "]." + err.Message
			return "", err
		}
		if w != "" {
			cs = append(cs, w)
		}
		conds[i] = "(" + join(cs, " AND ") + ")"
		mask[i] = "if(" + conds[i] + ", " + itoa(1<<i) + ", 0)"
	}
	parts = append(parts, "("+join(conds, "\n    OR ")+")")
	bd := "''"
	if pl.req.Breakdown != nil {
		if bd, err = c.breakdownExpr(*pl.req.Breakdown); err != nil {
			return "", err
		}
	}
	n := itoa(len(pl.req.Steps))
	w := i64(pl.window)
	inner := "SELECT " + ch.PersonKeyExpr + " AS pk,\n    arraySort(x -> (x.1, x.2), groupUniqArray((toUnixTimestamp64Milli(ts), event_id, toUInt16(" + join(mask, " + ") + "), " + bd + "))) AS ev\n" +
		"  FROM events\n  WHERE " + join(parts, "\n    AND ") + "\n  GROUP BY pk"
	fold := "arrayFold((acc, i) -> arrayMap(k -> if(k = 1,\n" +
		"      if(bitTest(ev[i].3, 0), [i], acc[1]),\n" +
		"      if(bitTest(ev[i].3, k - 1) AND length(acc[k - 1]) > 0 AND ev[i].1 - ev[acc[k - 1][1]].1 <= " + w + "\n" +
		"         AND (length(acc[k]) = 0 OR ev[acc[k - 1][1]].1 > ev[acc[k][1]].1), arrayPushBack(acc[k - 1], i), acc[k])),\n" +
		"    range(1, " + n + " + 1)), range(1, length(ev) + 1), arrayMap(k -> CAST([], 'Array(UInt64)'), range(" + n + ")))"
	return "SELECT lvl, arrayMap(i -> ev[i].1, chains[lvl]) AS t, ev[chains[lvl][1]].4 AS bd\nFROM (\n" +
		" SELECT ev, " + fold + " AS chains,\n  countEqual(arrayMap(x -> length(x) > 0, chains), 1) AS lvl\n FROM (\n  " + inner + "\n )\n)\nWHERE lvl > 0", nil
}

// topStmt: the top `limit` breakdown values by step-1 people.
func (pl *funnelPlan) topStmt() (Stmt, *api.Error) {
	b := newBinder()
	sub, err := pl.personsSQL(b)
	if err != nil {
		return Stmt{}, err
	}
	return b.stmt("SELECT bd, count() AS m FROM (\n" + sub + "\n)\nGROUP BY bd\nORDER BY m DESC, bd\nLIMIT " + itoa(pl.limit)), nil
}

// mainStmt: per label (and the total, g = 1) the people at each step and the
// median gap to the previous step. tops relabels values outside the top N as
// BreakdownOther (nil = no breakdown).
func (pl *funnelPlan) mainStmt(tops []string) (Stmt, *api.Error) {
	b := newBinder()
	sub, err := pl.personsSQL(b)
	if err != nil {
		return Stmt{}, err
	}
	n := len(pl.req.Steps)
	users := make([]string, n)
	meds := make([]string, n-1)
	for k := 1; k <= n; k++ {
		users[k-1] = "countIf(lvl >= " + itoa(k) + ")"
		if k > 1 {
			meds[k-2] = "ifNotFinite(quantileExactInclusiveIf(0.5)(t[" + itoa(k) + "] - t[" + itoa(k-1) + "], lvl >= " + itoa(k) + "), 0)"
		}
	}
	cols := "[" + join(users, ", ") + "] AS us, [" + join(meds, ", ") + "] AS ms"
	if pl.req.Breakdown == nil {
		return b.stmt("SELECT '' AS label, toUInt8(1) AS g, " + cols + "\nFROM (\n" + sub + "\n)"), nil
	}
	label := "bd"
	if len(tops) > 0 {
		ph := make([]string, len(tops))
		for i, v := range tops {
			ph[i] = b.str(v)
		}
		label = "if(bd IN (" + join(ph, ", ") + "), bd, '" + BreakdownOther + "')"
	}
	return b.stmt("SELECT " + label + " AS label, toUInt8(grouping(label)) AS g, " + cols + "\nFROM (\n" + sub + "\n)\nGROUP BY GROUPING SETS ((label), ())"), nil
}

type funnelRow struct {
	Label string
	G     uint8
	Users []uint64
	Meds  []float64
}

func (pl *funnelPlan) group(label string, r *funnelRow) api.FunnelGroup {
	g := api.FunnelGroup{Breakdown: label, Steps: make([]api.FunnelStepResult, len(pl.req.Steps))}
	for k, s := range pl.req.Steps {
		st := api.FunnelStepResult{Event: s.Event}
		if r != nil && k < len(r.Users) {
			st.Users = int64(r.Users[k])
			if k > 0 && st.Users > 0 && k-1 < len(r.Meds) {
				st.MedianMsFromPrev = int64(math.Round(r.Meds[k-1]))
			}
		}
		g.Steps[k] = st
	}
	return g
}

// assemble: overall from the total row; breakdown groups in phase-1 order,
// then $other, then values that appeared between the phases (by name).
func (pl *funnelPlan) assemble(tops []string, rows []funnelRow) *api.FunnelResponse {
	var total *funnelRow
	by := map[string]*funnelRow{}
	for i := range rows {
		r := &rows[i]
		if r.G == 1 {
			total = r
		} else {
			by[r.Label] = r
		}
	}
	out := &api.FunnelResponse{Overall: pl.group("", total)}
	if pl.req.Breakdown == nil {
		return out
	}
	labels := append([]string(nil), tops...)
	if _, ok := by[BreakdownOther]; ok {
		labels = append(labels, BreakdownOther)
	}
	var extra []string
	for l := range by {
		if l != BreakdownOther && !slices.Contains(tops, l) {
			extra = append(extra, l)
		}
	}
	sort.Strings(extra)
	for _, l := range append(labels, extra...) {
		if r, ok := by[l]; ok {
			out.Breakdowns = append(out.Breakdowns, pl.group(l, r))
		}
	}
	return out
}
