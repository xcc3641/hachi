package crashapi

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/pkg/api"
)

const tsMs = "floor(extract(epoch FROM e.ts) * 1000)::bigint"

// --- GET /v1/issues/{ref}/events ---

func (h *Handler) issueEvents(w http.ResponseWriter, r *http.Request) {
	var req api.IssueEventsRequest
	if err := decodeQuery(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	limit, err := Limit(req.Limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	row, err := h.findIssue(r.Context(), h.o.DB, r.PathValue("ref"), false)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	evs, next, err := h.eventSummaries(r.Context(), row, req, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, api.IssueEventsResponse{Events: evs, NextCursor: next})
}

// eventSummaries pages an issue's events, newest first. The title comes
// from the exception / message members only (not the whole payload).
func (h *Handler) eventSummaries(ctx context.Context, is issueRow, req api.IssueEventsRequest, limit int) ([]api.CrashEventSummary, string, error) {
	cur, err := ParseCursor(req.Cursor)
	if err != nil {
		return nil, "", err
	}
	args := []any{is.ProjectID, is.ID}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	where := []string{"e.project_id = $1", "e.issue_id = $2"}
	if req.Environment != "" {
		where = append(where, "e.environment = "+arg(req.Environment))
	}
	if req.Release != "" {
		where = append(where, "e.release = "+arg(req.Release))
	}
	if cur.Set {
		id, err := uuid.Parse(cur.ID)
		if err != nil {
			return nil, "", api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
		where = append(where, fmt.Sprintf("(%s, e.event_id) < (%s, %s::uuid)", tsMs, arg(cur.Key), arg(id.String())))
	}
	rows, err := h.o.DB.Query(ctx, fmt.Sprintf(`SELECT e.event_id::text, e.ts, COALESCE(e.level, ''), COALESCE(e.release, ''),
		COALESCE(e.environment, ''), COALESCE(e.distinct_id, ''), COALESCE(e.platform, ''),
		jsonb_strip_nulls(jsonb_build_object('exception', e.payload->'exception', 'logentry', e.payload->'logentry',
			'message', e.payload->'message', 'transaction', e.payload->'transaction'))
		FROM crash_events e WHERE %s ORDER BY %s DESC, e.event_id DESC LIMIT %d`,
		strings.Join(where, " AND "), tsMs, limit+1), args...)
	if err != nil {
		return nil, "", err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (api.CrashEventSummary, error) {
		var s api.CrashEventSummary
		var ts time.Time
		var level string
		var head []byte
		if err := r.Scan(&s.EventID, &ts, &level, &s.Release, &s.Environment, &s.UserID, &s.Platform, &head); err != nil {
			return s, err
		}
		s.EventID = strings.ReplaceAll(s.EventID, "-", "")
		s.TS, s.Level = ts.UnixMilli(), api.Level(crash.NormalizeLevel(level))
		if in, err := grouping.ParseSentryEvent(head); err == nil {
			s.Title = grouping.Compute(in).Title
		}
		return s, nil
	})
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = Cursor{Key: last.TS, ID: last.EventID}.String()
	}
	if out == nil {
		out = []api.CrashEventSummary{}
	}
	return out, next, nil
}

// --- GET /v1/events/{event_id} ---

// eventID normalizes 32 hex or a dashed UUID to the dashed form.
func eventID(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) == 32 {
		if _, err := hex.DecodeString(s); err != nil {
			return "", false
		}
	}
	u, err := uuid.Parse(s)
	if err != nil {
		return "", false
	}
	return u.String(), true
}

func (h *Handler) crashEvent(w http.ResponseWriter, r *http.Request) {
	var req api.CrashEventRequest
	if err := decodeQuery(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	ev, err := h.event(r.Context(), r.PathValue("event_id"), req.Project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, ev)
}

type storedEvent struct {
	ProjectID          int64
	EventID            string
	Slug, SentryProj   string
	Prefix             string
	IssueID, Number    *int64
	TS, Received       time.Time
	Level, Platform    string
	DistinctID, Sess   string
	Sym                string
	Payload            []byte
	Release, Dist, Env string
}

func (h *Handler) event(ctx context.Context, rawID, project string) (api.CrashEvent, error) {
	id, ok := eventID(rawID)
	if !ok {
		return api.CrashEvent{}, notFound("event " + rawID)
	}
	ids, err := h.scope(ctx, project)
	if err != nil {
		return api.CrashEvent{}, err
	}
	rows, err := h.o.DB.Query(ctx, `SELECT e.project_id, e.event_id::text, p.slug, p.sentry_project, p.short_prefix, e.issue_id, i.short_number,
		e.ts, e.received_at, COALESCE(e.level, ''), COALESCE(e.platform, ''), COALESCE(e.distinct_id, ''),
		COALESCE(e.session_id, ''), COALESCE(e.symbolication, ''), e.payload,
		COALESCE(e.release, ''), COALESCE(e.dist, ''), COALESCE(e.environment, '')
		FROM crash_events e JOIN projects p ON p.id = e.project_id LEFT JOIN issues i ON i.id = e.issue_id
		WHERE e.event_id = $1::uuid AND ($2::bigint[] IS NULL OR e.project_id = ANY($2)) LIMIT 2`, id, ids)
	if err != nil {
		return api.CrashEvent{}, err
	}
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (storedEvent, error) {
		var s storedEvent
		err := r.Scan(&s.ProjectID, &s.EventID, &s.Slug, &s.SentryProj, &s.Prefix, &s.IssueID, &s.Number, &s.TS, &s.Received,
			&s.Level, &s.Platform, &s.DistinctID, &s.Sess, &s.Sym, &s.Payload, &s.Release, &s.Dist, &s.Env)
		return s, err
	})
	if err != nil {
		return api.CrashEvent{}, err
	}
	switch {
	case len(found) == 0:
		return api.CrashEvent{}, notFound("event " + rawID)
	case len(found) > 1 && found[0].ProjectID != found[1].ProjectID:
		return api.CrashEvent{}, api.Errorf(api.CodeConflict, "event %s exists in several projects; pass project", rawID)
	}
	return h.render(ctx, found[0])
}

// render maps a stored event, symbolicating it again when its frames were
// not all symbolicated at ingest (symbols that arrived later). The result
// is not written back (hachi admin reprocess does that).
func (h *Handler) render(ctx context.Context, s storedEvent) (api.CrashEvent, error) {
	ev, err := sentryevent.Parse(s.Payload)
	if err != nil {
		return api.CrashEvent{}, err
	}
	var res *symbolicate.Result
	if h.o.Symbolicator != nil && (s.Sym == crash.SymMissing || s.Sym == crash.SymPartial) {
		sctx, cancel := context.WithTimeout(ctx, h.o.SymbolicateTimeout)
		r, err := h.o.Symbolicator.Process(sctx, debugfiles.Project{ID: s.ProjectID, SentryProject: s.SentryProj}, ev)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return api.CrashEvent{}, ctx.Err()
			}
			h.o.Log.Warn("crashapi: read-time symbolication failed", "event_id", ev.EventID, "err", err)
			if ev, err = sentryevent.Parse(s.Payload); err != nil { // serve as stored
				return api.CrashEvent{}, err
			}
		} else {
			res = &r
		}
	}
	out := MapEvent(ev, res)
	out.EventID = strings.ReplaceAll(s.EventID, "-", "")
	out.Project = s.Slug
	out.TS, out.ReceivedAtMs = s.TS.UnixMilli(), s.Received.UnixMilli()
	if s.Level != "" {
		out.Level = api.Level(crash.NormalizeLevel(s.Level))
	}
	if out.Platform == "" {
		out.Platform = s.Platform
	}
	out.Release, out.Dist, out.Environment = firstOf(out.Release, s.Release), firstOf(out.Dist, s.Dist), firstOf(out.Environment, s.Env)
	out.DistinctID, out.SessionID = s.DistinctID, s.Sess
	if s.IssueID != nil {
		out.IssueID = *s.IssueID
		if s.Number != nil {
			out.ShortID = s.Prefix + "-" + strconv.FormatInt(*s.Number, 10)
		}
	}
	if h.o.Attachments != nil {
		atts, err := h.o.Attachments.ListForEvent(ctx, s.ProjectID, out.EventID)
		if err != nil {
			return out, err
		}
		for _, a := range atts {
			out.Attachments = append(out.Attachments, api.AttachmentMeta{ID: a.ID, Filename: a.Filename,
				ContentType: a.ContentType, AttachmentType: a.AttachmentType, Size: a.Size})
		}
	}
	return out, nil
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
