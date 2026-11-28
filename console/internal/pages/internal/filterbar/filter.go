// Package filterbar is the filter bar the analytics pages share: rows of
// {property, operator, value}, the environment and 包含内部用户, and the
// event picker with suggestions from /v1/meta. The state ↔ api.Filter
// conversion is pure (filter_test.go); the view is in view.go.
package filterbar

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/xcc3641/hachi/pkg/api"
)

// Prefixes of a property's text: person:plan is a profile property,
// event:platform an event property named as a promoted column.
const (
	PersonPrefix = "person:"
	EventPrefix  = "event:"
)

// Ops are the operators in the drop-down's order, with their labels.
var Ops = []api.Op{
	api.OpEq, api.OpNeq, api.OpContains, api.OpIn, api.OpNotIn,
	api.OpGt, api.OpGte, api.OpLt, api.OpLte, api.OpIsSet, api.OpIsNotSet,
}

// OpLabel is an operator in words.
func OpLabel(o api.Op) string {
	switch o {
	case api.OpEq:
		return "等于"
	case api.OpNeq:
		return "不等于"
	case api.OpContains:
		return "包含"
	case api.OpIn:
		return "在…中"
	case api.OpNotIn:
		return "不在…中"
	case api.OpGt:
		return "大于"
	case api.OpGte:
		return "大于等于"
	case api.OpLt:
		return "小于"
	case api.OpLte:
		return "小于等于"
	case api.OpIsSet:
		return "已设置"
	case api.OpIsNotSet:
		return "未设置"
	}
	return string(o)
}

// OpOf is the operator of a label; eq for one it does not know.
func OpOf(label string) api.Op {
	for _, o := range Ops {
		if OpLabel(o) == label {
			return o
		}
	}
	return api.OpEq
}

// ParseProp reads a property as typed: "person:plan", "event:x", a
// promoted column ("platform"), else an event property. Blank is the zero
// PropRef.
func ParseProp(text string) api.PropRef {
	s := strings.TrimSpace(text)
	switch {
	case s == "":
		return api.PropRef{}
	case strings.HasPrefix(s, PersonPrefix):
		return api.PropRef{Kind: api.PropPerson, Name: strings.TrimSpace(s[len(PersonPrefix):])}
	case strings.HasPrefix(s, EventPrefix):
		return api.PropRef{Kind: api.PropEvent, Name: strings.TrimSpace(s[len(EventPrefix):])}
	case slices.Contains(api.Columns, s):
		return api.PropRef{Kind: api.PropColumn, Name: s}
	}
	return api.PropRef{Kind: api.PropEvent, Name: s}
}

// PropText is ParseProp's inverse.
func PropText(p api.PropRef) string {
	switch p.Kind {
	case api.PropPerson:
		return PersonPrefix + p.Name
	case api.PropEvent:
		if slices.Contains(api.Columns, p.Name) {
			return EventPrefix + p.Name
		}
	}
	return p.Name
}

// Row is one condition as the bar holds it: texts, plus the property's
// types seen by /v1/meta/property-keys (nil when unknown), which decide
// how the value is read.
type Row struct {
	Prop  string
	Op    api.Op
	Value string
	Types []api.ValueType
}

// State is the bar.
type State struct {
	Rows            []Row
	Env             string // empty = every environment
	IncludeInternal bool
	// Source is the top bar's source (D33), copied in by the page each
	// frame from PageContext.Source; not edited in the bar.
	Source api.Source
	// Variant is the top bar's App variant (D34), copied in the same way.
	Variant string
}

// Clone copies s, rows and all, for a debounced snapshot.
func (s State) Clone() State {
	s.Rows = slices.Clone(s.Rows)
	for i := range s.Rows {
		s.Rows[i].Types = slices.Clone(s.Rows[i].Types)
	}
	return s
}

// Conditions are the complete rows as conditions: a row without a
// property, or without the value its operator needs, is left out (it is
// still being typed).
func (s State) Conditions() []api.Condition {
	var out []api.Condition
	for _, r := range s.Rows {
		if c, ok := r.Condition(); ok {
			out = append(out, c)
		}
	}
	return out
}

// Condition is the row as a condition, and whether it is complete.
func (r Row) Condition() (api.Condition, bool) {
	p := ParseProp(r.Prop)
	if p.Name == "" {
		return api.Condition{}, false
	}
	op := r.Op
	if op == "" {
		op = api.OpEq
	}
	c := api.Condition{Prop: p, Op: op}
	if !op.NeedsValue() {
		return c, true
	}
	text := strings.TrimSpace(r.Value)
	if text == "" {
		return api.Condition{}, false
	}
	if op == api.OpIn || op == api.OpNotIn {
		var vals []any
		for _, part := range splitList(text) {
			vals = append(vals, ParseValue(part, p.Kind, r.Types))
		}
		if len(vals) == 0 {
			return api.Condition{}, false
		}
		c.Value = api.JSONValue(vals)
		return c, true
	}
	if op == api.OpContains {
		c.Value = api.JSONValue(unquote(text))
		return c, true
	}
	c.Value = api.JSONValue(ParseValue(text, p.Kind, r.Types))
	return c, true
}

// splitList cuts "a, b, \"c, d\"" at the commas outside quotes.
func splitList(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	flush := func() {
		if v := strings.TrimSpace(cur.String()); v != "" {
			out = append(out, v)
		}
		cur.Reset()
	}
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ',' && !quoted:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func isQuoted(s string) bool { return len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' }

// ParseValue reads a typed value. A quoted value is always a string, as
// is any value of a promoted column (the server compares those as text).
// Otherwise the property's types decide: only numbers → a number when it
// parses, only bools → true / false; unknown types → a number or a bool
// when it reads as one; everything else a string.
func ParseValue(text string, kind api.PropKind, types []api.ValueType) any {
	s := strings.TrimSpace(text)
	if isQuoted(s) {
		return s[1 : len(s)-1]
	}
	if kind == api.PropColumn {
		return s
	}
	num, numErr := strconv.ParseFloat(s, 64)
	isNum := numErr == nil && !math.IsInf(num, 0) && !math.IsNaN(num)
	isBool := s == "true" || s == "false"
	only := func(t api.ValueType) bool {
		return len(types) > 0 && !slices.ContainsFunc(types, func(x api.ValueType) bool { return x != t })
	}
	switch {
	case len(types) == 0 && isNum, only(api.ValueNumber) && isNum:
		return json.Number(s)
	case len(types) == 0 && isBool, only(api.ValueBool) && isBool:
		return s == "true"
	}
	return s
}

// Filter is the bar's api.Filter for a project, a range and a tz.
func (s State) Filter(project string, fromMs, toMs int64, tz string) api.Filter {
	return api.Filter{
		Project: project, FromMs: fromMs, ToMs: toMs, TZ: tz,
		Environment:     strings.TrimSpace(s.Env),
		Source:          s.Source,
		Variant:         s.Variant,
		Where:           s.Conditions(),
		IncludeInternal: s.IncludeInternal,
	}
}

// FromFilter is the bar showing f's environment, conditions and
// include_internal; each row's Types is its value's JSON type, so the
// rows give back the same conditions.
func FromFilter(f api.Filter) State {
	s := State{Env: f.Environment, IncludeInternal: f.IncludeInternal, Source: f.Source, Variant: f.Variant}
	for _, c := range f.Where {
		r := Row{Prop: PropText(c.Prop), Op: c.Op}
		if c.Op.NeedsValue() {
			r.Value, r.Types = valueText(c.Value, c.Prop.Kind, c.Op)
		}
		s.Rows = append(s.Rows, r)
	}
	return s
}

// valueText writes a condition's value as the bar shows it.
func valueText(raw json.RawMessage, kind api.PropKind, op api.Op) (string, []api.ValueType) {
	var v any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return string(raw), nil
	}
	if arr, ok := v.([]any); ok {
		parts := make([]string, len(arr))
		var types []api.ValueType
		for i, x := range arr {
			t, ty := scalarText(x, kind, op)
			parts[i] = t
			if ty != "" && !slices.Contains(types, ty) {
				types = append(types, ty)
			}
		}
		if len(types) > 1 {
			types = nil // mixed: the quotes alone tell strings apart
		}
		return strings.Join(parts, ", "), types
	}
	t, ty := scalarText(v, kind, op)
	if ty == "" {
		return t, nil
	}
	return t, []api.ValueType{ty}
}

func scalarText(v any, kind api.PropKind, op api.Op) (string, api.ValueType) {
	switch x := v.(type) {
	case json.Number:
		return x.String(), api.ValueNumber
	case bool:
		return strconv.FormatBool(x), api.ValueBool
	case string:
		// Quote what would read back as something else, or would be
		// cut as a list.
		if op == api.OpContains {
			return x, api.ValueString
		}
		_, plain := ParseValue(x, kind, nil).(string)
		list := op == api.OpIn || op == api.OpNotIn
		if !plain || isQuoted(x) || (list && strings.Contains(x, ",")) {
			return `"` + x + `"`, api.ValueString
		}
		return x, api.ValueString
	}
	b, _ := json.Marshal(v)
	return string(b), ""
}

// Key is a string that changes with what the bar would query.
func (s State) Key() string {
	b, _ := json.Marshal(struct {
		W []api.Condition
		E string
		I bool
		S api.Source `json:",omitempty"`
		V string     `json:",omitempty"`
	}{s.Conditions(), strings.TrimSpace(s.Env), s.IncludeInternal, s.Source, s.Variant})
	return string(b)
}
