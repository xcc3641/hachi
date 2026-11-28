package crashapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

// --- GET /v1/issues/{ref}/tags (crashlite `issues tags`) ---

func (h *Handler) issueTags(w http.ResponseWriter, r *http.Request) {
	var req api.IssueTagsRequest
	if err := decodeQuery(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	limit, err := TagValueLimit(req.Limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	is, err := h.findIssue(r.Context(), h.o.DB, r.PathValue("ref"), false)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	rows, err := h.o.DB.Query(r.Context(), `SELECT e.payload->'tags', COALESCE(e.release, ''), COALESCE(e.environment, ''),
		COALESCE(e.level, ''), btrim(COALESCE(e.os, '') || ' ' || COALESCE(e.os_version, '')), COALESCE(e.device_model, '')
		FROM crash_events e WHERE e.project_id = $1 AND e.issue_id = $2
		ORDER BY e.ts DESC, e.event_id DESC LIMIT $3`, is.ProjectID, is.ID, api.IssueTagsMaxEvents)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	evs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TagEvent, error) {
		var ev TagEvent
		var raw []byte
		err := row.Scan(&raw, &ev.Release, &ev.Environment, &ev.Level, &ev.OS, &ev.Device)
		ev.Tags = raw
		return ev, err
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, CountTags(evs, limit))
}

// TagValueLimit validates IssueTagsRequest.Limit.
func TagValueLimit(n int) (int, error) {
	switch {
	case n == 0:
		return 10, nil
	case n < 0 || n > 50:
		return 0, api.Errorf(api.CodeInvalidRequest, "limit must be 1..50")
	}
	return n, nil
}

// TagEvent is what CountTags reads of one event: the raw `tags` member and
// the stored columns the derived keys come from.
type TagEvent struct {
	Tags                                    json.RawMessage
	Release, Environment, Level, OS, Device string
}

// CountTags builds the tag distribution. Per event the column keys come
// first and the event's own tags overwrite them, so a key counts once per
// event. Empty values are skipped.
func CountTags(evs []TagEvent, limit int) api.IssueTagsResponse {
	counts := map[string]map[string]int64{}
	totals := map[string]int64{}
	for _, ev := range evs {
		kv := map[string]string{"release": ev.Release, "environment": ev.Environment,
			"level": ev.Level, "os": ev.OS, "device": ev.Device}
		for k, v := range EventTags(ev.Tags) {
			kv[k] = v
		}
		for k, v := range kv {
			if k == "" || v == "" {
				continue
			}
			if counts[k] == nil {
				counts[k] = map[string]int64{}
			}
			counts[k][v]++
			totals[k]++
		}
	}
	out := api.IssueTagsResponse{Events: int64(len(evs)), Tags: []api.IssueTag{}}
	for k, vals := range counts {
		t := api.IssueTag{Key: k, Total: totals[k], Values: make([]api.IssueTagValue, 0, len(vals))}
		for v, n := range vals {
			t.Values = append(t.Values, api.IssueTagValue{Value: v, Count: n})
		}
		sort.Slice(t.Values, func(i, j int) bool {
			a, b := t.Values[i], t.Values[j]
			if a.Count != b.Count {
				return a.Count > b.Count
			}
			return a.Value < b.Value
		})
		if len(t.Values) > limit {
			t.Values = t.Values[:limit]
		}
		out.Tags = append(out.Tags, t)
	}
	sort.Slice(out.Tags, func(i, j int) bool { return out.Tags[i].Key < out.Tags[j].Key })
	return out
}

// EventTags reads Sentry's `tags` member: an object {"k": v} or a list of
// [k, v] pairs. Non-string values keep their JSON text; null is skipped.
func EventTags(raw json.RawMessage) map[string]string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] == 'n' {
		return nil
	}
	out := map[string]string{}
	add := func(k string, v json.RawMessage) {
		v = bytes.TrimSpace(v)
		k = strings.TrimSpace(k)
		if k == "" || len(v) == 0 || string(v) == "null" {
			return
		}
		var s string
		if json.Unmarshal(v, &s) == nil {
			out[k] = strings.TrimSpace(s)
			return
		}
		out[k] = string(v)
	}
	switch raw[0] {
	case '{':
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil {
			for k, v := range m {
				add(k, v)
			}
		}
	case '[':
		var pairs []json.RawMessage
		if json.Unmarshal(raw, &pairs) == nil {
			for _, p := range pairs {
				var kv []json.RawMessage
				var k string
				if json.Unmarshal(p, &kv) == nil && len(kv) == 2 && json.Unmarshal(kv[0], &k) == nil {
					add(k, kv[1])
				}
			}
		}
	}
	return out
}
