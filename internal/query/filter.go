package query

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

// Filter compilation: api.Condition → a SQL boolean expression, one fragment
// per property kind and operator (see the cases below).

const (
	maxConditions = 20   // per filter / per series
	maxInValues   = 1000 // values of one in / not_in
)

// versionColumns compare numerically per dot-separated part for gt / gte /
// lt / lte ("1.12.0" > "1.5.0"); other columns compare as text.
var versionColumns = map[string]bool{
	api.ColumnAppVersion: true,
	api.ColumnOSVersion:  true,
	api.ColumnBuild:      true,
}

// rollupColumns are the dimensions of daily_users; only these may appear in
// a filter or breakdown on the fast path.
var rollupColumns = map[string]bool{
	api.ColumnEnvironment: true,
	api.ColumnPlatform:    true,
	api.ColumnAppVersion:  true,
	api.ColumnBuild:       true,
	api.ColumnSource:      true, // derived from platform
}

// sourceSQL is the virtual source column (D33): web events are platform =
// web, everything else is the App.
const sourceSQL = "if(platform = 'web', 'web', 'app')"

// columnSQL maps api.Columns to their SQL column (identical names but for
// the virtual source; the map is the whitelist).
var columnSQL = func() map[string]string {
	m := map[string]string{}
	for _, c := range api.Columns {
		m[c] = c
	}
	m[api.ColumnSource] = "(" + sourceSQL + ")"
	return m
}()

// scalar is one decoded condition value.
type scalar struct {
	kind byte   // 's' string, 'n' number, 'b' bool
	text string // string content, number text as sent, "true"/"false"
	num  float64
}

func decodeScalar(raw json.RawMessage) (scalar, *api.Error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return scalar{}, api.Errorf(api.CodeInvalidRequest, "bad value: %v", err)
	}
	return toScalar(v)
}

func toScalar(v any) (scalar, *api.Error) {
	switch x := v.(type) {
	case string:
		return scalar{kind: 's', text: x}, nil
	case bool:
		return scalar{kind: 'b', text: strconv.FormatBool(x)}, nil
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil {
			return scalar{}, api.Errorf(api.CodeInvalidRequest, "bad number %s", x)
		}
		return scalar{kind: 'n', text: string(x), num: f}, nil
	}
	return scalar{}, api.Errorf(api.CodeInvalidRequest, "value must be a string, number or bool")
}

func decodeList(raw json.RawMessage) ([]scalar, *api.Error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var vs []any
	if err := dec.Decode(&vs); err != nil {
		return nil, api.Errorf(api.CodeInvalidRequest, "value must be an array: %v", err)
	}
	if len(vs) == 0 || len(vs) > maxInValues {
		return nil, api.Errorf(api.CodeInvalidRequest, "in / not_in needs 1–%d values", maxInValues)
	}
	out := make([]scalar, 0, len(vs))
	for _, v := range vs {
		s, err := toScalar(v)
		if err != nil {
			return nil, err
		}
		if s.kind != out0(out, s.kind) {
			return nil, api.Errorf(api.CodeInvalidRequest, "in / not_in values must all have one type")
		}
		out = append(out, s)
	}
	return out, nil
}

func out0(out []scalar, def byte) byte {
	if len(out) == 0 {
		return def
	}
	return out[0].kind
}

// compiler turns conditions into SQL against one source table.
type compiler struct {
	b *binder
	// rollup: compiling for daily_users (only rollupColumns are allowed).
	rollup bool
}

// all ANDs the compiled conditions; "" when there are none.
func (c *compiler) all(conds []api.Condition) (string, *api.Error) {
	if len(conds) > maxConditions {
		return "", api.Errorf(api.CodeInvalidRequest, "at most %d conditions", maxConditions)
	}
	var parts []string
	for i, cond := range conds {
		s, err := c.cond(cond)
		if err != nil {
			err.Message = "where[" + itoa(i) + "]: " + err.Message
			return "", err
		}
		parts = append(parts, s)
	}
	return join(parts, " AND "), nil
}

func (c *compiler) cond(cond api.Condition) (string, *api.Error) {
	if err := cond.Prop.Validate(); err != nil {
		return "", err
	}
	if !cond.Op.Valid() {
		return "", api.Errorf(api.CodeInvalidRequest, "unknown op %q", cond.Op)
	}
	hasValue := len(cond.Value) > 0 && string(cond.Value) != "null"
	if cond.Op.NeedsValue() != hasValue {
		return "", api.Errorf(api.CodeInvalidRequest, "op %s: value mismatch", cond.Op)
	}
	switch cond.Prop.Kind {
	case api.PropColumn:
		col := columnSQL[cond.Prop.Name]
		if c.rollup && !rollupColumns[cond.Prop.Name] {
			return "", api.Errorf(api.CodeInvalidRequest, "column %s is not in the rollup", col)
		}
		return c.column(col, cond)
	case api.PropEvent:
		if c.rollup {
			return "", api.Errorf(api.CodeInvalidRequest, "event properties are not in the rollup")
		}
		if !validName(cond.Prop.Name) {
			return "", badName(cond.Prop.Name)
		}
		return c.prop("props."+quoteIdent(cond.Prop.Name), cond)
	case api.PropPerson:
		if c.rollup {
			return "", api.Errorf(api.CodeInvalidRequest, "person properties are not in the rollup")
		}
		if !validName(cond.Prop.Name) {
			return "", badName(cond.Prop.Name)
		}
		return c.person(cond)
	}
	return "", api.Errorf(api.CodeInvalidRequest, "unknown prop kind %q", cond.Prop.Kind)
}

func badName(n string) *api.Error {
	return api.Errorf(api.CodeInvalidRequest, "property name %q has characters outside the allowed set", n)
}

// --- promoted columns (LowCardinality(String)) ---

func (c *compiler) column(col string, cond api.Condition) (string, *api.Error) {
	switch cond.Op {
	case api.OpIsSet:
		return col + " != ''", nil
	case api.OpIsNotSet:
		return col + " = ''", nil
	case api.OpIn, api.OpNotIn:
		vs, err := decodeList(cond.Value)
		if err != nil {
			return "", err
		}
		ph := make([]string, len(vs))
		for i, v := range vs {
			ph[i] = c.b.str(v.text)
		}
		kw := " IN ("
		if cond.Op == api.OpNotIn {
			kw = " NOT IN ("
		}
		return col + kw + join(ph, ", ") + ")", nil
	}
	v, err := decodeScalar(cond.Value)
	if err != nil {
		return "", err
	}
	switch cond.Op {
	case api.OpEq:
		return col + " = " + c.b.str(v.text), nil
	case api.OpNeq:
		return col + " != " + c.b.str(v.text), nil
	case api.OpContains:
		if v.text == "" {
			return "", api.Errorf(api.CodeInvalidRequest, "contains needs a non-empty value")
		}
		return "positionCaseInsensitiveUTF8(" + col + ", " + c.b.str(v.text) + ") > 0", nil
	}
	// Rows without the column ("" = no ctx) are neither bigger nor smaller.
	op := cmpOp(cond.Op)
	if versionColumns[col] {
		return "(" + col + " != '' AND " + versionKey(col) + " " + op + " " + versionKey(c.b.str(v.text)) + ")", nil
	}
	return "(" + col + " != '' AND " + col + " " + op + " " + c.b.str(v.text) + ")", nil
}

// versionKey splits a dotted version into numbers for ordering.
func versionKey(expr string) string {
	return "arrayMap(x -> toUInt64OrZero(x), splitByChar('.', " + expr + "))"
}

func cmpOp(op api.Op) string {
	switch op {
	case api.OpGt:
		return ">"
	case api.OpGte:
		return ">="
	case api.OpLt:
		return "<"
	}
	return "<=" // api.OpLte; the only op left after the callers' switches
}

// --- JSON properties (props.`k` is Dynamic) ---

// prop compiles a condition on a JSON path expression p (props.`k`). Shared
// by event and person properties (profiles.props has the same type).
func (c *compiler) prop(p string, cond api.Condition) (string, *api.Error) {
	num := "accurateCastOrNull(" + p + ", 'Float64')"
	switch cond.Op {
	case api.OpIsSet:
		return "NOT isNull(" + p + ")", nil
	case api.OpIsNotSet:
		return "isNull(" + p + ")", nil
	case api.OpIn, api.OpNotIn:
		vs, err := decodeList(cond.Value)
		if err != nil {
			return "", err
		}
		var lhs, typ string
		switch vs[0].kind {
		case 's':
			lhs, typ = p+".:String", tString
		case 'n':
			lhs, typ = num, tFloat64
		default:
			return "", api.Errorf(api.CodeInvalidRequest, "in / not_in takes strings or numbers")
		}
		ph := make([]string, len(vs))
		for i, v := range vs {
			ph[i] = c.b.bind(typ, scalarParam(v))
		}
		if cond.Op == api.OpIn {
			return lhs + " IN (" + join(ph, ", ") + ")", nil
		}
		return "ifNull(" + lhs + " NOT IN (" + join(ph, ", ") + "), 1)", nil
	}
	v, err := decodeScalar(cond.Value)
	if err != nil {
		return "", err
	}
	if cond.Op == api.OpContains {
		if v.text == "" {
			return "", api.Errorf(api.CodeInvalidRequest, "contains needs a non-empty value")
		}
		if v.kind == 'b' {
			return "", api.Errorf(api.CodeInvalidRequest, "contains takes a string")
		}
		return "positionCaseInsensitiveUTF8(toString(" + p + "), " + c.b.str(v.text) + ") > 0", nil
	}
	var lhs, rhs string
	switch v.kind {
	case 's':
		lhs, rhs = p+".:String", c.b.str(v.text)
	case 'n':
		lhs, rhs = num, c.b.bind(tFloat64, scalarParam(v))
	case 'b':
		if cond.Op != api.OpEq && cond.Op != api.OpNeq {
			return "", api.Errorf(api.CodeInvalidRequest, "op %s does not take a bool", cond.Op)
		}
		lhs, rhs = p+".:Bool", c.b.bind(tBool, v.text)
	}
	switch cond.Op {
	case api.OpEq:
		return lhs + " = " + rhs, nil
	case api.OpNeq:
		// A missing key (or another type) counts as "not equal".
		return "ifNull(" + lhs + " != " + rhs + ", 1)", nil
	}
	return lhs + " " + cmpOp(cond.Op) + " " + rhs, nil
}

func scalarParam(v scalar) string {
	if v.kind == 'n' {
		return strconv.FormatFloat(v.num, 'g', -1, 64)
	}
	return v.text
}

// --- person properties: a semi-join on profiles ---

// person matches events whose (alias-resolved) person has a profile matching
// the condition. Negative ops are NOT IN the positive set, so people without a
// profile row (anonymous) satisfy neq / not_in / is_not_set.
func (c *compiler) person(cond api.Condition) (string, *api.Error) {
	pos, neg := cond, false
	switch cond.Op {
	case api.OpNeq:
		pos.Op, neg = api.OpEq, true
	case api.OpNotIn:
		pos.Op, neg = api.OpIn, true
	case api.OpIsNotSet:
		pos.Op, neg = api.OpIsSet, true
	}
	frag, err := c.prop("props."+quoteIdent(cond.Prop.Name), pos)
	if err != nil {
		return "", err
	}
	kw := " IN "
	if neg {
		kw = " NOT IN "
	}
	return ch.PersonExpr + kw + "(SELECT distinct_id FROM profiles FINAL WHERE project_id = {p:Int64} AND " + frag + ")", nil
}

// --- breakdown ---

// breakdownExpr is the text value of the breakdown property for one row;
// rows without it get api.BreakdownNotSet.
func (c *compiler) breakdownExpr(ref api.PropRef) (string, *api.Error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	switch ref.Kind {
	case api.PropColumn:
		col := columnSQL[ref.Name]
		if c.rollup && !rollupColumns[ref.Name] {
			return "", api.Errorf(api.CodeInvalidRequest, "column %s is not in the rollup", col)
		}
		return "if(" + col + " = '', '" + api.BreakdownNotSet + "', toString(" + col + "))", nil
	case api.PropEvent:
		if c.rollup {
			return "", api.Errorf(api.CodeInvalidRequest, "event properties are not in the rollup")
		}
		if !validName(ref.Name) {
			return "", badName(ref.Name)
		}
		p := "props." + quoteIdent(ref.Name)
		return "if(isNull(" + p + "), '" + api.BreakdownNotSet + "', toString(" + p + "))", nil
	case api.PropPerson:
		if c.rollup {
			return "", api.Errorf(api.CodeInvalidRequest, "person properties are not in the rollup")
		}
		if !validName(ref.Name) {
			return "", badName(ref.Name)
		}
		return personBreakdown(ref.Name), nil
	}
	return "", api.Errorf(api.CodeInvalidRequest, "unknown prop kind %q", ref.Kind)
}

// personBreakdown is the current profile value of the row's (alias-resolved)
// person: one scalar subquery builds a distinct_id → value map from profiles
// (ClickHouse computes identical scalar subqueries once per query). People
// without a profile row or without the key are BreakdownNotSet. Like the
// person filter, values on an anonymous id's own profile row are not credited
// to the person it was merged into (D19).
func personBreakdown(name string) string {
	p := "props." + quoteIdent(name)
	m := "(SELECT mapFromArrays(groupArray(distinct_id), groupArray(toString(" + p + "))) FROM profiles FINAL WHERE project_id = {p:Int64} AND NOT isNull(" + p + "))"
	return "if(mapContains(" + m + ", " + ch.PersonExpr + "), arrayElement(" + m + ", " + ch.PersonExpr + "), '" + api.BreakdownNotSet + "')"
}

// --- internal (test) users ---

// InternalProp is the person property that marks an internal test user:
// profiles with props.$internal = true (a JSON bool) are left out of every
// aggregate query unless filter.include_internal is set. A flag on an
// anonymous id's own profile row also excludes the person it was merged into.
const InternalProp = "$internal"

var internalSet = "SELECT " + ch.PersonOf("project_id", "distinct_id") + " FROM profiles FINAL WHERE project_id = {p:Int64} AND props." + quoteIdent(InternalProp) + ".:Bool = true"

// internalExclusion is the WHERE fragment that drops internal users' events.
var internalExclusion = ch.PersonExpr + " NOT IN (" + internalSet + ")"

// hasInternalStmt counts a project's internal users; queries add the
// exclusion only when there are any, so projects without them keep the
// daily_users fast path and the M1-6 statements.
func hasInternalStmt(projectID int64) Stmt {
	b := newBinder()
	b.named("p", tInt64, i64(projectID))
	return b.stmt("SELECT count() FROM profiles FINAL WHERE project_id = {p:Int64} AND props." + quoteIdent(InternalProp) + ".:Bool = true")
}
