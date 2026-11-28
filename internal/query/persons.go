package query

import (
	"encoding/json"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

// People: POST /v1/query/persons, GET /v1/persons/{id} and the ClickHouse
// half of GET /v1/persons/{id}/timeline.
//
// A person is PersonExpr of their events: an identified anonymous id folds
// into the id it was identified as (single hop, dict_alias), so it is never
// listed on its own. Anonymous people have no profile row; they exist only
// as events. Profiles stay where the people consumer wrote them (D19): the
// person's own row gives Props, rows of merged anonymous ids are shown apart
// in AliasProps.

const (
	maxIDLen      = 1024
	exceptionName = "$exception"
)

type personsPlan struct {
	req        api.PersonsRequest
	projectID  int64
	limit      int
	hasCursor  bool
	curMs      int64
	curID      string
	noInternal bool
}

func planPersons(req api.PersonsRequest, projectID int64) (*personsPlan, *api.Error) {
	if err := checkFilter(req.Filter); err != nil {
		return nil, err
	}
	if _, _, err := loadTZ(req.Filter.TZ); err != nil {
		return nil, err
	}
	if len(req.Search) > maxIDLen || len(req.Event) > maxNameLen {
		return nil, api.Errorf(api.CodeInvalidRequest, "search or event too long")
	}
	limit, err := pageLimit(req.Limit)
	if err != nil {
		return nil, err
	}
	pl := &personsPlan{req: req, projectID: projectID, limit: limit}
	if req.Cursor != "" {
		ms, id, err := api.DecodeCursor(req.Cursor)
		if err != nil || id == "" {
			return nil, api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
		pl.hasCursor, pl.curMs, pl.curID = true, ms, id
	}
	if _, err := pl.listStmt(); err != nil {
		return nil, err
	}
	return pl, nil
}

func pageLimit(n int) (int, *api.Error) {
	if n == 0 {
		return api.DefaultLimit, nil
	}
	if n < 1 || n > api.MaxLimit {
		return 0, api.Errorf(api.CodeInvalidRequest, "limit must be 1–%d", api.MaxLimit)
	}
	return n, nil
}

// listStmt: people active in the range, last activity first, keyset on
// (last ts, person).
func (pl *personsPlan) listStmt() (Stmt, *api.Error) {
	b := newBinder()
	f := pl.req.Filter
	where, err := scope(b, pl.projectID, f, f.ToMs, pl.noInternal)
	if err != nil {
		return Stmt{}, err
	}
	var having []string
	if pl.req.Event != "" {
		having = append(having, "countIf(name = "+b.str(pl.req.Event)+") > 0")
	}
	if q := pl.req.Search; q != "" {
		ph := b.str(q)
		having = append(having, "(startsWith(person, "+ph+") OR person IN (SELECT argMax(distinct_id, updated_at) FROM aliases WHERE project_id = {p:Int64} AND startsWith(anon_id, "+ph+") GROUP BY anon_id))")
	}
	if pl.hasCursor {
		having = append(having, "(max(ts), person) < (fromUnixTimestamp64Milli("+b.named("cms", tInt64, i64(pl.curMs))+", 'UTC'), "+b.named("cid", tString, pl.curID)+")")
	}
	sql := "SELECT " + ch.PersonExpr + " AS person, toUnixTimestamp64Milli(min(ts)) AS first, toUnixTimestamp64Milli(max(ts)) AS last,\n  countIf(name != '" + exceptionName + "') AS n\n" +
		"FROM events\nWHERE " + join(where, "\n  AND ") + "\nGROUP BY person"
	if len(having) > 0 {
		sql += "\nHAVING " + join(having, "\n  AND ")
	}
	sql += "\nORDER BY max(ts) DESC, person DESC\nLIMIT " + itoa(pl.limit)
	return b.stmt(sql), nil
}

// idList binds a list of distinct ids.
func idList(b *binder, ids []string) string {
	ph := make([]string, len(ids))
	for i, id := range ids {
		ph[i] = b.str(id)
	}
	return "(" + join(ph, ", ") + ")"
}

// profilesStmt reads the profile rows of ids.
func profilesStmt(projectID int64, ids []string) Stmt {
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	return b.stmt("SELECT distinct_id, toJSONString(props) FROM profiles FINAL\nWHERE project_id = {p:Int64} AND distinct_id IN " + idList(b, ids))
}

// aliasesOfStmt lists (anon_id, person) for anonymous ids merged into ids.
func aliasesOfStmt(projectID int64, ids []string) Stmt {
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	return b.stmt("SELECT anon_id, argMax(distinct_id, updated_at) AS d FROM aliases\nWHERE project_id = {p:Int64}\nGROUP BY anon_id\nHAVING d IN " +
		idList(b, ids) + "\nORDER BY anon_id\nLIMIT " + itoa(maxDistinctIDs*len(ids)))
}

// resolveStmt maps an id to the person it was identified as (no row = the
// id is the person).
func resolveStmt(projectID int64, id string) Stmt {
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	return b.stmt("SELECT argMax(distinct_id, updated_at) FROM aliases\nWHERE project_id = {p:Int64} AND anon_id = " + b.str(id) + "\nGROUP BY anon_id")
}

// statsStmt: all-time first / last activity, events and crashes of ids (the
// person and their anonymous ids); distinct_id has a bloom filter index.
func statsStmt(projectID int64, ids []string) Stmt {
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	return b.stmt("SELECT count() AS rows, toUnixTimestamp64Milli(min(ts)), toUnixTimestamp64Milli(max(ts)),\n  countIf(name != '" + exceptionName + "'), countIf(name = '" + exceptionName + "')\n" +
		"FROM events\nWHERE project_id = {p:Int64} AND distinct_id IN " + idList(b, ids))
}

// decodeProps parses toJSONString(props); "{}" is no properties.
func decodeProps(s string) (map[string]json.RawMessage, error) {
	if s == "" || s == "{}" {
		return nil, nil
	}
	var m map[string]json.RawMessage
	return m, json.Unmarshal([]byte(s), &m)
}
