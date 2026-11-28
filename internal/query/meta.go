package query

import (
	"sort"

	"github.com/xcc3641/hachi/pkg/api"
)

// Dropdown metadata from the M0-5 rollups (ch-schema §7). Search is a
// case-insensitive substring (wire §5.9), which covers prefix search.

func metaLimit(n int) (int, *api.Error) {
	if n == 0 {
		return api.DefaultLimit, nil
	}
	if n < 1 || n > api.MaxLimit {
		return 0, api.Errorf(api.CodeInvalidRequest, "limit must be 1–%d", api.MaxLimit)
	}
	return n, nil
}

func checkSearch(s string) *api.Error {
	if len(s) > maxNameLen {
		return api.Errorf(api.CodeInvalidRequest, "search too long")
	}
	return nil
}

// eventNamesStmt: names seen in the last 30 UTC days, most frequent first.
func eventNamesStmt(projectID int64, req api.EventNamesRequest) (Stmt, *api.Error) {
	n, err := metaLimit(req.Limit)
	if err != nil {
		return Stmt{}, err
	}
	if err := checkSearch(req.Search); err != nil {
		return Stmt{}, err
	}
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	sql := "SELECT name, sum(events) AS count_30d, toUnixTimestamp64Milli(max(last_seen)) AS last_seen_ms\nFROM event_names\nWHERE project_id = {p:Int64} AND day >= toDate(now(), 'UTC') - 30"
	if req.Search != "" {
		sql += "\n  AND positionCaseInsensitiveUTF8(name, " + b.str(req.Search) + ") > 0"
	}
	sql += "\nGROUP BY name\nORDER BY count_30d DESC, name\nLIMIT " + itoa(n)
	return b.stmt(sql), nil
}

// propertyKeysStmt: keys by kind (event / person / both), optionally only
// those seen on one event, most used first. Types are sorted in Go.
func propertyKeysStmt(projectID int64, req api.PropertyKeysRequest) (Stmt, *api.Error) {
	n, err := metaLimit(req.Limit)
	if err != nil {
		return Stmt{}, err
	}
	if err := checkSearch(req.Search); err != nil {
		return Stmt{}, err
	}
	if len(req.Event) > maxNameLen {
		return Stmt{}, api.Errorf(api.CodeInvalidRequest, "event name too long")
	}
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	parts := []string{"project_id = {p:Int64}"}
	switch req.Kind {
	case "":
	case api.PropEvent, api.PropPerson:
		parts = append(parts, "kind = "+b.str(string(req.Kind)))
	default:
		return Stmt{}, api.Errorf(api.CodeInvalidRequest, "kind must be event or person")
	}
	if req.Event != "" {
		if req.Kind == api.PropPerson {
			return Stmt{}, api.Errorf(api.CodeInvalidRequest, "event applies to kind=event only")
		}
		parts = append(parts, "kind = 'event'", "name = "+b.str(req.Event))
	}
	if req.Search != "" {
		parts = append(parts, "positionCaseInsensitiveUTF8(key, "+b.str(req.Search)+") > 0")
	}
	sql := "SELECT kind, key, groupUniqArray(type) AS types, sum(events) AS n\nFROM property_keys\nWHERE " + join(parts, " AND ") +
		"\nGROUP BY kind, key\nORDER BY n DESC, kind, key\nLIMIT " + itoa(n)
	return b.stmt(sql), nil
}

func sortTypes(ts []string) []api.ValueType {
	sort.Strings(ts)
	out := make([]api.ValueType, len(ts))
	for i, t := range ts {
		out[i] = api.ValueType(t)
	}
	return out
}
