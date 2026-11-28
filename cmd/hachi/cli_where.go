package main

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// The --where mini language and time arguments of the client commands. Pure
// functions; see docs/cli.md for the grammar.
//
//	--where 'app_version >= 1.5.0'        column (api.Columns names)
//	--where 'plan in pro,trial'           event property (any other name)
//	--where 'person:locale = ja'          person property
//	--where 'event:platform = x'          event property that shadows a column
//	--where 'coupon is not set'
//	--where "screen ~ 'edit'"             contains

// parseProp reads "kind:name" or a bare name (column when it is one of
// api.Columns, else an event property).
func parseProp(s string) (api.PropRef, error) {
	s = strings.TrimSpace(s)
	if k, n, ok := strings.Cut(s, ":"); ok {
		switch api.PropKind(k) {
		case api.PropEvent, api.PropPerson, api.PropColumn:
			p := api.PropRef{Kind: api.PropKind(k), Name: n}
			if err := p.Validate(); err != nil {
				return p, usagef("%s", err.Message)
			}
			return p, nil
		}
	}
	if s == "" {
		return api.PropRef{}, usagef("empty property name")
	}
	for _, c := range api.Columns {
		if c == s {
			return api.PropRef{Kind: api.PropColumn, Name: s}, nil
		}
	}
	return api.PropRef{Kind: api.PropEvent, Name: s}, nil
}

var symbolOps = []struct {
	sym string
	op  api.Op
}{
	{"!=", api.OpNeq}, {">=", api.OpGte}, {"<=", api.OpLte}, {"==", api.OpEq},
	{"=", api.OpEq}, {">", api.OpGt}, {"<", api.OpLt}, {"~", api.OpContains},
}

// wordOps, longest first so "is not set" wins over "is set".
var wordOps = []struct {
	word string
	op   api.Op
}{
	{"is not set", api.OpIsNotSet}, {"is_not_set", api.OpIsNotSet}, {"is set", api.OpIsSet}, {"is_set", api.OpIsSet},
	{"not in", api.OpNotIn}, {"not_in", api.OpNotIn}, {"contains", api.OpContains}, {"in", api.OpIn},
	{"neq", api.OpNeq}, {"eq", api.OpEq}, {"gte", api.OpGte}, {"gt", api.OpGt}, {"lte", api.OpLte}, {"lt", api.OpLt},
}

// parseWhere turns "prop op value" into a condition.
func parseWhere(s string) (api.Condition, error) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return r == ' ' || r == '\t' || strings.ContainsRune("=!<>~", r) })
	if i <= 0 {
		return api.Condition{}, usagef("--where %q: want `property operator value`", s)
	}
	prop, err := parseProp(s[:i])
	if err != nil {
		return api.Condition{}, err
	}
	rest := strings.TrimLeft(s[i:], " \t")
	var op api.Op
	for _, so := range symbolOps {
		if strings.HasPrefix(rest, so.sym) {
			op, rest = so.op, rest[len(so.sym):]
			break
		}
	}
	if op == "" {
		low := strings.ToLower(rest)
		for _, wo := range wordOps {
			if strings.HasPrefix(low, wo.word) && (len(rest) == len(wo.word) || strings.ContainsRune(" \t([", rune(rest[len(wo.word)]))) {
				op, rest = wo.op, rest[len(wo.word):]
				break
			}
		}
	}
	if op == "" {
		return api.Condition{}, usagef("--where %q: unknown operator", s)
	}
	rest = strings.TrimSpace(rest)
	c := api.Condition{Prop: prop, Op: op}
	switch op {
	case api.OpIsSet, api.OpIsNotSet:
		if rest != "" {
			return c, usagef("--where %q: %s takes no value", s, op)
		}
		return c, nil
	case api.OpIn, api.OpNotIn:
		items, err := splitValues(rest)
		if err != nil {
			return c, usagef("--where %q: %v", s, err)
		}
		vs := make([]any, len(items))
		for k, it := range items {
			vs[k] = scalarArg(it)
		}
		c.Value = api.JSONValue(vs)
		return c, nil
	}
	if rest == "" {
		return c, usagef("--where %q: missing value (quote an empty string: '')", s)
	}
	c.Value = api.JSONValue(scalarArg(rest))
	return c, nil
}

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// scalarArg types one value: quoted → string, true / false → bool, a JSON
// number → number (kept as written), anything else → string. "1.5.2" is a
// string; quote numbers that must stay text ('149').
func scalarArg(s string) any {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') && s[len(s)-1] == s[0] {
		return unquote(s[1:len(s)-1], s[0])
	}
	switch s {
	case "true":
		return true
	case "false":
		return false
	}
	if jsonNumber.MatchString(s) {
		return json.Number(s)
	}
	return s
}

func unquote(s string, q byte) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == q || s[i+1] == '\\') {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// splitValues splits "a, 'b,c', 3" or "[a,b]" / "(a,b)" on top-level commas.
func splitValues(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '[' && s[len(s)-1] == ']' || s[0] == '(' && s[len(s)-1] == ')') {
		s = s[1 : len(s)-1]
	}
	var out []string
	var cur strings.Builder
	var q byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == '\\' && i+1 < len(s) {
				cur.WriteByte(c)
				i++
				c = s[i]
			} else if c == q {
				q = 0
			}
		case c == '\'' || c == '"':
			q = c
		case c == ',':
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if q != 0 {
		return nil, errorString("unterminated quote")
	}
	out = append(out, strings.TrimSpace(cur.String()))
	for _, it := range out {
		if it == "" {
			return nil, errorString("empty list item")
		}
	}
	return out, nil
}

type errorString string

func (e errorString) Error() string { return string(e) }

// --- time arguments ---

var relTime = regexp.MustCompile(`^([1-9][0-9]{0,4})([hdw])$`)

// parseTime resolves a --from / --to value in loc:
//
//	Nh, Nd, Nw   start of the hour / day N−1 hours / days ago (Nw = 7N days),
//	             so "30d" is the last 30 local days including today
//	today        start of today; as --to: start of tomorrow
//	YYYY-MM-DD   start of that day; as --to the whole day is included
//	YYYY-MM-DDTHH:MM[:SS] (local) or RFC 3339, or Unix ms
//	now
func parseTime(s string, loc *time.Location, now time.Time, isTo bool) (int64, error) {
	now = now.In(loc)
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, loc)
	switch s {
	case "now":
		return now.UnixMilli(), nil
	case "today":
		if isTo {
			return today.AddDate(0, 0, 1).UnixMilli(), nil
		}
		return today.UnixMilli(), nil
	}
	if mm := relTime.FindStringSubmatch(s); mm != nil {
		n, _ := strconv.Atoi(mm[1])
		switch mm[2] {
		case "h":
			_, off := now.Zone()
			h := now.Add(-time.Duration((now.Unix()+int64(off))%3600) * time.Second).Truncate(time.Second)
			return h.Add(-time.Duration(n-1) * time.Hour).UnixMilli(), nil
		case "d":
			return today.AddDate(0, 0, -(n - 1)).UnixMilli(), nil
		default:
			return today.AddDate(0, 0, -(7*n - 1)).UnixMilli(), nil
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		if isTo {
			t = t.AddDate(0, 0, 1)
		}
		return t.UnixMilli(), nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.UnixMilli(), nil
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli(), nil
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms > 1e11 {
		return ms, nil
	}
	return 0, usagef("bad time %q: want 30d, 12h, 4w, today, now, 2026-11-01, 2026-11-01T10:00, RFC 3339 or Unix ms", s)
}

// nextBoundary is the default --to of trends: the end of the bucket of the
// given interval that contains now, so the last bucket is complete and the
// range does not move within that bucket.
func nextBoundary(now time.Time, iv api.Interval, loc *time.Location) int64 {
	now = now.In(loc)
	y, m, d := now.Date()
	switch iv {
	case api.IntervalHour:
		_, off := now.Zone()
		h := now.Add(-time.Duration((now.Unix()+int64(off))%3600) * time.Second).Truncate(time.Second)
		return h.Add(time.Hour).UnixMilli()
	case api.IntervalWeek:
		back := (int(now.Weekday()) + 6) % 7
		return time.Date(y, m, d-back+7, 0, 0, 0, 0, loc).UnixMilli()
	case api.IntervalMonth:
		return time.Date(y, m+1, 1, 0, 0, 0, 0, loc).UnixMilli()
	}
	return time.Date(y, m, d+1, 0, 0, 0, 0, loc).UnixMilli()
}
