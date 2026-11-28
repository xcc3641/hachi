package query

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/pkg/api"
)

// Event stream (POST /v1/query/events): newest first, keyset cursor
// "<ts ms>_<event_id>". The sort key starts with toDate(ts), not ts, so
// "ORDER BY ts DESC LIMIT n" over 30 days reads every ts in the range
// (0.5–2.4 s on 30M rows, ch-loadtest §5). The server scans segments
// backwards from the upper bound instead — 1 day, then 4, 16, 64 … days —
// and stops as soon as the page is full.

const (
	maxEventNames  = 100
	firstSegment   = 24 * time.Hour
	segmentGrowth  = 4
	maxDistinctIDs = 1000 // the person plus merged anonymous ids
)

type eventsPlan struct {
	req       api.EventsRequest
	projectID int64
	limit     int
	// cursor: rows strictly before (curMs, curID) in (ts, event_id) order.
	hasCursor bool
	curMs     int64
	curID     string
	// noInternal: drop internal users (never for one person's stream).
	noInternal bool
}

func planEvents(req api.EventsRequest, projectID int64) (*eventsPlan, *api.Error) {
	if err := checkFilter(req.Filter); err != nil {
		return nil, err
	}
	if _, _, err := loadTZ(req.Filter.TZ); err != nil {
		return nil, err
	}
	if len(req.Events) > maxEventNames {
		return nil, api.Errorf(api.CodeInvalidRequest, "at most %d event names", maxEventNames)
	}
	for _, e := range req.Events {
		if e == "" || len(e) > maxNameLen {
			return nil, api.Errorf(api.CodeInvalidRequest, "bad event name")
		}
	}
	if len(req.DistinctID) > 1024 {
		return nil, api.Errorf(api.CodeInvalidRequest, "distinct_id too long")
	}
	limit := req.Limit
	if limit == 0 {
		limit = api.DefaultLimit
	}
	if limit < 1 || limit > api.MaxLimit {
		return nil, api.Errorf(api.CodeInvalidRequest, "limit must be 1–%d", api.MaxLimit)
	}
	pl := &eventsPlan{req: req, projectID: projectID, limit: limit}
	if req.Cursor != "" {
		ms, id, err := api.DecodeCursor(req.Cursor)
		if err != nil {
			return nil, api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
		u, perr := uuid.Parse(id)
		if perr != nil {
			return nil, api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
		pl.hasCursor, pl.curMs, pl.curID = true, ms, u.String()
	}
	if _, err := pl.pageStmt(req.Filter.FromMs, req.Filter.ToMs, limit, nil); err != nil {
		return nil, err
	}
	return pl, nil
}

// segments returns the [lo, hi) windows to scan, newest first.
func (pl *eventsPlan) segments() [][2]int64 {
	lo, hi := pl.req.Filter.FromMs, pl.req.Filter.ToMs
	if pl.hasCursor && pl.curMs+1 < hi {
		hi = pl.curMs + 1
	}
	var out [][2]int64
	width := int64(firstSegment / time.Millisecond)
	for hi > lo {
		start := max(lo, hi-width)
		out = append(out, [2]int64{start, hi})
		hi = start
		width *= segmentGrowth
	}
	return out
}

// aliasStmt finds the anonymous ids merged into the requested person.
func (pl *eventsPlan) aliasStmt() Stmt {
	b := newBinder()
	b.named("p", tInt64, i64(pl.projectID))
	d := b.str(pl.req.DistinctID)
	return b.stmt("SELECT anon_id FROM aliases WHERE project_id = {p:Int64}\nGROUP BY anon_id\nHAVING argMax(distinct_id, updated_at) = " + d +
		"\nORDER BY anon_id\nLIMIT " + itoa(maxDistinctIDs-1))
}

const eventCols = `toString(event_id), toUnixTimestamp64Milli(ts), toUnixTimestamp64Milli(client_ts), toUnixTimestamp64Milli(received_at),
  name, distinct_id, session_id, platform, os, os_version, app_version, build, device_model, locale, tz_offset, sdk,
  environment, country, toJSONString(props)`

// pageStmt reads up to n events in [lo, hi). ids is the person and their
// anonymous ids (nil = everyone).
func (pl *eventsPlan) pageStmt(lo, hi int64, n int, ids []string) (Stmt, *api.Error) {
	b := newBinder()
	b.named("p", tInt64, i64(pl.projectID))
	b.named("from", tInt64, i64(lo))
	b.named("to", tInt64, i64(hi))
	parts := []string{
		"project_id = {p:Int64}",
		"ts >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')",
		"ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')",
	}
	if len(pl.req.Events) > 0 {
		ph := make([]string, len(pl.req.Events))
		for i, e := range pl.req.Events {
			ph[i] = b.str(e)
		}
		parts = append(parts, "name IN ("+join(ph, ", ")+")")
	}
	if pl.req.DistinctID != "" {
		all := append([]string{pl.req.DistinctID}, ids...)
		ph := make([]string, len(all))
		for i, d := range all {
			ph[i] = b.str(d)
		}
		parts = append(parts, "distinct_id IN ("+join(ph, ", ")+")")
	}
	if env := pl.req.Filter.Environment; env != "" {
		parts = append(parts, "environment = "+b.str(env))
	}
	if pl.noInternal && pl.req.DistinctID == "" {
		parts = append(parts, internalExclusion)
	}
	w, err := (&compiler{b: b}).all(pl.req.Filter.Conditions())
	if err != nil {
		return Stmt{}, err
	}
	if w != "" {
		parts = append(parts, w)
	}
	if pl.hasCursor {
		parts = append(parts, "(ts, event_id) < (fromUnixTimestamp64Milli("+b.named("cms", tInt64, i64(pl.curMs))+", 'UTC'), toUUID("+b.named("cid", tString, pl.curID)+"))")
	}
	// LIMIT 1 BY event_id hides a re-delivered copy not merged yet.
	sql := "SELECT " + eventCols + "\nFROM events\nWHERE " + join(parts, "\n  AND ") +
		"\nORDER BY ts DESC, event_id DESC\nLIMIT 1 BY event_id\nLIMIT " + itoa(n)
	return b.stmt(sql), nil
}

// eventRow is one row of pageStmt.
type eventRow struct {
	ID, Name, DistinctID, SessionID                         string
	TS, ClientTS, ReceivedAt                                int64
	Platform, OS, OSVersion, AppVersion, Build, DeviceModel string
	Locale, SDK, Environment, Country, Props                string
	TZOffset                                                *int16
}

func (r eventRow) api() (api.Event, error) {
	e := api.Event{
		ID: r.ID, TS: r.TS, ReceivedAtMs: r.ReceivedAt, Name: r.Name, DistinctID: r.DistinctID,
		SessionID: r.SessionID, Platform: r.Platform, OS: r.OS, OSVersion: r.OSVersion, AppVersion: r.AppVersion,
		Build: r.Build, DeviceModel: r.DeviceModel, Locale: r.Locale, SDK: r.SDK, Environment: r.Environment,
		Country: r.Country,
	}
	if r.ClientTS != r.TS {
		e.ClientTS = r.ClientTS
	}
	if r.TZOffset != nil {
		v := int(*r.TZOffset)
		e.TZOffset = &v
	}
	if r.Props != "" && r.Props != "{}" {
		if err := json.Unmarshal([]byte(r.Props), &e.Props); err != nil {
			return api.Event{}, err
		}
	}
	return e, nil
}
