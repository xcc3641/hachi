package query

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

// Readiness is the part of *ch.Ready the handlers need.
type Readiness interface{ IsReady() bool }

// Options configure a Handler.
type Options struct {
	CH    driver.Conn
	Ready Readiness     // nil = always ready
	Auth  *auth.Service // tokens and project lookup
	PG    *pgxpool.Pool // audit_log for /v1/query/sql; nil = no audit
	Log   *slog.Logger

	Timeout   time.Duration // per query; default 30 s
	MaxMemory int64         // per query; default 1 GiB
	// Redact lists strings (ClickHouse addresses, password) removed from
	// error messages returned to clients; User is the ClickHouse user, cut
	// from the "user: " prefix of server messages.
	Redact []string
	User   string
	// DisableFastPath forces trends onto the events table (tests).
	DisableFastPath bool
	// Now is the clock (retention's "not yet started" cells, timeline
	// defaults); nil = time.Now.
	Now func() time.Time
}

// FromEnv reads HACHI_QUERY_TIMEOUT (a Go duration, default 30s). Lowering it
// is for demos and tests; production keeps the 30 s of architecture §8.
func (o *Options) FromEnv(lookup func(string) (string, bool)) error {
	if v, ok := lookup("HACHI_QUERY_TIMEOUT"); ok && v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second || d > 10*time.Minute {
			return fmt.Errorf("HACHI_QUERY_TIMEOUT: want a duration between 1s and 10m, got %q", v)
		}
		o.Timeout = d
	}
	return nil
}

// Handler serves the analytics query endpoints.
type Handler struct {
	opt Options
	run *runner
	log *slog.Logger
}

func New(o Options) *Handler {
	if o.Timeout == 0 {
		o.Timeout = DefaultTimeout
	}
	if o.MaxMemory == 0 {
		o.MaxMemory = DefaultMaxMemory
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Handler{
		opt: o,
		run: &runner{conn: o.CH, timeout: o.Timeout, maxMemory: o.MaxMemory, redact: o.Redact, user: o.User},
		log: o.Log,
	}
}

// Register adds the M1-6 routes.
func (h *Handler) Register(mux *http.ServeMux) {
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQueryTrends), h.trends)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQueryEvents), h.events)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodPost, api.PathQuerySQL), h.sql)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodGet, api.PathMetaEventNames), h.eventNames)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodGet, api.PathMetaPropKeys), h.propertyKeys)
	httpd.HandleFunc(mux, h.opt.Auth, httpd.Route(http.MethodGet, api.PathHomeSummary), h.homeSummary)
	h.registerPeople(mux) // M4-1
	h.registerWeb(mux)    // M7-2
}

// project resolves a slug / id, checks the token's scope and readiness.
func (h *Handler) project(ctx context.Context, ref string) (int64, error) {
	if ref == "" {
		return 0, api.Errorf(api.CodeInvalidRequest, "project is required")
	}
	p, err := h.opt.Auth.ResolveProject(ctx, ref)
	if err != nil {
		return 0, err
	}
	if err := httpd.RequireProject(ctx, p.ID); err != nil {
		return 0, err
	}
	return p.ID, h.ready()
}

func (h *Handler) ready() error {
	if h.opt.Ready != nil && !h.opt.Ready.IsReady() {
		return &api.Error{Code: api.CodeUnavailable, Message: "clickhouse is not ready (migrations pending)", Status: api.CodeUnavailable.Status()}
	}
	return nil
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return // client gone
	}
	httpd.WriteAPIError(w, r, err)
}

// wrapAPI makes a nil *api.Error a nil error.
func wrapAPI(e *api.Error) error {
	if e == nil {
		return nil
	}
	return e
}

func (h *Handler) logQuery(ctx context.Context, what string, start time.Time, attrs ...slog.Attr) {
	attrs = append(attrs, slog.String("query", what), slog.Int64("elapsed_ms", time.Since(start).Milliseconds()),
		slog.String("request_id", httpd.RequestID(ctx)))
	h.log.LogAttrs(ctx, slog.LevelInfo, "query", attrs...)
}

// --- trends ---

func (h *Handler) trends(w http.ResponseWriter, r *http.Request) {
	var req api.TrendsRequest
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	pid, err := h.project(r.Context(), req.Filter.Project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	start := time.Now()
	resp, fast, err := h.Trends(r.Context(), pid, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logQuery(r.Context(), "trends", start, slog.Int64("project_id", pid), slog.Bool("fast", fast),
		slog.Int("series", len(resp.Series)), slog.Int("buckets", len(resp.BucketsMs)))
	httpd.WriteJSON(w, http.StatusOK, resp)
}

// Trends runs a trends request for a resolved project. fast reports whether
// daily_users answered it.
func (h *Handler) Trends(ctx context.Context, projectID int64, req api.TrendsRequest) (_ *api.TrendsResponse, fast bool, _ error) {
	pl, aerr := planTrends(req, projectID)
	if aerr != nil {
		return nil, false, aerr
	}
	noInt, err := h.excludeInternal(ctx, projectID, req.Filter)
	if err != nil {
		return nil, false, err
	}
	pl.noInternal = noInt
	if !h.opt.DisableFastPath && !noInt && pl.fastEligible() {
		has, err := h.hasAliases(ctx, projectID)
		if err != nil {
			return nil, false, err
		}
		pl.fast = !has
	}
	tops := make([][]string, len(req.Series))
	if req.Breakdown != nil {
		st, aerr := pl.topStmt()
		if aerr != nil {
			return nil, false, aerr
		}
		err := h.run.each(ctx, st, nil, func(rows driver.Rows) error {
			var s uint8
			var bd string
			var m uint64
			if err := rows.Scan(&s, &bd, &m); err != nil {
				return err
			}
			if int(s) < len(tops) {
				tops[s] = append(tops[s], bd)
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
	}
	st, aerr := pl.mainStmt(tops)
	if aerr != nil {
		return nil, false, aerr
	}
	var rows []trendRow
	if st.SQL != "" {
		err := h.run.each(ctx, st, nil, func(rs driver.Rows) error {
			var t trendRow
			if err := rs.Scan(&t.S, &t.B, &t.BD, &t.C, &t.U); err != nil {
				return err
			}
			rows = append(rows, t)
			return nil
		})
		if err != nil {
			return nil, false, err
		}
	}
	resp, aerr := pl.assemble(tops, rows)
	return resp, pl.fast, wrapAPI(aerr)
}

func (h *Handler) hasAliases(ctx context.Context, projectID int64) (bool, error) {
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	st := b.stmt("SELECT count() FROM aliases WHERE project_id = {p:Int64}")
	var n uint64
	err := h.run.each(ctx, st, nil, func(rows driver.Rows) error { return rows.Scan(&n) })
	return n > 0, err
}

// excludeInternal reports whether a query must drop internal users: the
// filter does not ask for them and the project has at least one.
func (h *Handler) excludeInternal(ctx context.Context, projectID int64, f api.Filter) (bool, error) {
	if f.IncludeInternal {
		return false, nil
	}
	var n uint64
	err := h.run.each(ctx, hasInternalStmt(projectID), nil, func(rows driver.Rows) error { return rows.Scan(&n) })
	return n > 0, err
}

// --- events ---

// eventSettings: ClickHouse 26.5.7 fails "ORDER BY ts DESC, event_id DESC
// LIMIT n" on events with TYPE_MISMATCH __topKFilter unless this is off
// (ch-loadtest §8).
var eventSettings = clickhouse.Settings{"use_top_k_dynamic_filtering": 0}

func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	var req api.EventsRequest
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	pid, err := h.project(r.Context(), req.Filter.Project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	start := time.Now()
	resp, segs, err := h.Events(r.Context(), pid, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logQuery(r.Context(), "events", start, slog.Int64("project_id", pid), slog.Int("segments", segs), slog.Int("rows", len(resp.Events)))
	httpd.WriteJSON(w, http.StatusOK, resp)
}

// Events reads one page of the event stream; segs is the number of time
// segments scanned.
func (h *Handler) Events(ctx context.Context, projectID int64, req api.EventsRequest) (_ *api.EventsResponse, segs int, _ error) {
	pl, aerr := planEvents(req, projectID)
	if aerr != nil {
		return nil, 0, aerr
	}
	var ids []string
	if req.DistinctID == "" {
		noInt, err := h.excludeInternal(ctx, projectID, req.Filter)
		if err != nil {
			return nil, 0, err
		}
		pl.noInternal = noInt
	} else {
		err := h.run.each(ctx, pl.aliasStmt(), nil, func(rows driver.Rows) error {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
			return nil
		})
		if err != nil {
			return nil, 0, err
		}
	}
	out := &api.EventsResponse{Events: []api.Event{}}
	for _, seg := range pl.segments() {
		segs++
		st, aerr := pl.pageStmt(seg[0], seg[1], pl.limit-len(out.Events), ids)
		if aerr != nil {
			return nil, segs, aerr
		}
		err := h.run.each(ctx, st, eventSettings, func(rows driver.Rows) error {
			var e eventRow
			if err := rows.Scan(&e.ID, &e.TS, &e.ClientTS, &e.ReceivedAt, &e.Name, &e.DistinctID, &e.SessionID,
				&e.Platform, &e.OS, &e.OSVersion, &e.AppVersion, &e.Build, &e.DeviceModel, &e.Locale, &e.TZOffset,
				&e.SDK, &e.Environment, &e.Country, &e.Props); err != nil {
				return err
			}
			ev, err := e.api()
			if err != nil {
				return err
			}
			out.Events = append(out.Events, ev)
			return nil
		})
		if err != nil {
			return nil, segs, err
		}
		if len(out.Events) >= pl.limit {
			last := out.Events[len(out.Events)-1]
			out.NextCursor = api.EncodeCursor(last.TS, last.ID)
			break
		}
	}
	return out, segs, nil
}

// --- sql ---

const maxSQLResultBytes = 32 << 20

func (h *Handler) sql(w http.ResponseWriter, r *http.Request) {
	var req api.SQLRequest
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	p, _ := httpd.PrincipalFrom(r.Context())
	if !p.AllProjects() {
		h.fail(w, r, api.Errorf(api.CodeForbidden, "the SQL endpoint needs a token scoped to all projects"))
		return
	}
	start := time.Now()
	resp, err := h.SQL(r.Context(), req)
	h.audit(r.Context(), p, req.SQL, start, resp, err)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logQuery(r.Context(), "sql", start, slog.Int("rows", len(resp.Rows)), slog.Bool("truncated", resp.Truncated))
	httpd.WriteJSON(w, http.StatusOK, resp)
}

// SQL runs one read-only statement with the escape-hatch limits.
func (h *Handler) SQL(ctx context.Context, req api.SQLRequest) (*api.SQLResponse, error) {
	sql, aerr := checkSQL(req.SQL)
	if aerr != nil {
		return nil, aerr
	}
	maxRows := req.MaxRows
	switch {
	case maxRows < 0:
		return nil, api.Errorf(api.CodeInvalidRequest, "max_rows must be ≥ 0")
	case maxRows == 0:
		maxRows = api.SQLDefaultRows
	case maxRows > api.SQLMaxRows:
		maxRows = api.SQLMaxRows
	}
	if err := h.ready(); err != nil {
		return nil, err
	}
	start := time.Now()
	var pr progress
	// One row past the cap tells "exactly max_rows" from "truncated";
	// break mode returns what it has instead of failing.
	extra := clickhouse.Settings{
		"max_result_rows":      maxRows + 1,
		"max_result_bytes":     4 * maxSQLResultBytes,
		"result_overflow_mode": "break",
	}
	rows, err := h.run.query(ctx, Stmt{SQL: sql}, extra, &pr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	resp := &api.SQLResponse{Columns: []api.SQLColumn{}, Rows: [][]json.RawMessage{}}
	types := rows.ColumnTypes()
	for _, c := range types {
		resp.Columns = append(resp.Columns, api.SQLColumn{Name: c.Name(), Type: c.DatabaseTypeName()})
	}
	size := 0
	for rows.Next() {
		if len(resp.Rows) == maxRows || size > maxSQLResultBytes {
			resp.Truncated = true
			break
		}
		dest := make([]any, len(types))
		for i, c := range types {
			dest[i] = reflect.New(c.ScanType()).Interface()
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, api.Errorf(api.CodeQueryFailed, "cannot read a result column (wrap JSON / Dynamic columns in toJSONString): %v", h.run.clean(err.Error()))
		}
		row := make([]json.RawMessage, len(dest))
		for i, d := range dest {
			v, err := jsonValue(reflect.ValueOf(d))
			if err != nil {
				return nil, err
			}
			row[i] = v
			size += len(v) + 1
		}
		resp.Rows = append(resp.Rows, row)
	}
	if !resp.Truncated {
		if err := rows.Err(); err != nil {
			return nil, rows.err(err)
		}
	}
	resp.ElapsedMs = time.Since(start).Milliseconds()
	resp.RowsRead = pr.rows.Load()
	resp.BytesRead = pr.bytes.Load()
	return resp, nil
}

// audit writes one audit_log row per SQL call: who, a hash of the SQL (not
// the text), elapsed time, rows returned, the error code. Never the result.
// Best effort: a failed write is logged, the response is not held back.
func (h *Handler) audit(ctx context.Context, p auth.Principal, sql string, start time.Time, resp *api.SQLResponse, qerr error) {
	if h.opt.PG == nil {
		return
	}
	sum := sha256.Sum256([]byte(sql))
	hash := hex.EncodeToString(sum[:])
	details := map[string]any{
		"sql_sha256": hash,
		"sql_bytes":  len(sql),
		"elapsed_ms": time.Since(start).Milliseconds(),
	}
	if resp != nil {
		details["rows"] = len(resp.Rows)
		details["truncated"] = resp.Truncated
	}
	var ae *api.Error
	if errors.As(qerr, &ae) {
		details["error"] = string(ae.Code)
	} else if qerr != nil {
		details["error"] = "other"
	}
	d, _ := json.Marshal(details)
	var tokenID *int64
	if p.TokenID != 0 {
		tokenID = &p.TokenID
	}
	actor := p.Actor().Name
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := h.opt.PG.Exec(actx, `INSERT INTO audit_log (actor_token_id, actor, action, project_id, object_type, object_id, details)
		VALUES ($1, $2, 'query.sql', NULL, 'sql', $3, $4)`, tokenID, actor, hash[:16], d)
	if err != nil {
		h.log.LogAttrs(ctx, slog.LevelError, "audit query.sql", slog.String("err", err.Error()))
	}
}

// --- meta ---

func (h *Handler) eventNames(w http.ResponseWriter, r *http.Request) {
	var req api.EventNamesRequest
	if err := api.DecodeQuery(r.URL.Query(), &req); err != nil {
		h.fail(w, r, err)
		return
	}
	pid, err := h.project(r.Context(), req.Project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	resp, err := h.EventNames(r.Context(), pid, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) EventNames(ctx context.Context, projectID int64, req api.EventNamesRequest) (*api.EventNamesResponse, error) {
	st, aerr := eventNamesStmt(projectID, req)
	if aerr != nil {
		return nil, aerr
	}
	out := &api.EventNamesResponse{Names: []api.EventName{}}
	err := h.run.each(ctx, st, nil, func(rows driver.Rows) error {
		var n api.EventName
		var c uint64
		if err := rows.Scan(&n.Name, &c, &n.LastSeenMs); err != nil {
			return err
		}
		n.Count30d = int64(c)
		out.Names = append(out.Names, n)
		return nil
	})
	return out, err
}

func (h *Handler) propertyKeys(w http.ResponseWriter, r *http.Request) {
	var req api.PropertyKeysRequest
	if err := api.DecodeQuery(r.URL.Query(), &req); err != nil {
		h.fail(w, r, err)
		return
	}
	pid, err := h.project(r.Context(), req.Project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	resp, err := h.PropertyKeys(r.Context(), pid, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) PropertyKeys(ctx context.Context, projectID int64, req api.PropertyKeysRequest) (*api.PropertyKeysResponse, error) {
	st, aerr := propertyKeysStmt(projectID, req)
	if aerr != nil {
		return nil, aerr
	}
	out := &api.PropertyKeysResponse{Keys: []api.PropertyKey{}}
	err := h.run.each(ctx, st, nil, func(rows driver.Rows) error {
		var kind, key string
		var types []string
		var n uint64
		if err := rows.Scan(&kind, &key, &types, &n); err != nil {
			return err
		}
		out.Keys = append(out.Keys, api.PropertyKey{Kind: api.PropKind(kind), Name: key, Types: sortTypes(types)})
		return nil
	})
	return out, err
}
