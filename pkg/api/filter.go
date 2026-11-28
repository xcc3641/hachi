package api

import (
	"encoding/json"
	"strconv"
	"strings"
)

// DefaultTZ is the tz used when a request leaves it empty (D7).
const DefaultTZ = "Asia/Tokyo"

// PropKind says where a property lives.
type PropKind string

const (
	PropEvent  PropKind = "event"  // a key of the event's p
	PropColumn PropKind = "column" // a promoted column, Name is one of the Column* constants
	PropPerson PropKind = "person" // a key of the person's profile properties
)

// Promoted columns of the events table, usable as PropRef{Kind: PropColumn}.
const (
	ColumnName        = "name" // event name
	ColumnDistinctID  = "distinct_id"
	ColumnSessionID   = "session_id"
	ColumnPlatform    = "platform"
	ColumnOS          = "os"
	ColumnOSVersion   = "os_version"
	ColumnAppVersion  = "app_version"
	ColumnBuild       = "build"
	ColumnDeviceModel = "device_model"
	ColumnLocale      = "locale"
	ColumnEnvironment = "environment"
	ColumnCountry     = "country"
	ColumnSDK         = "sdk"
)

// Columns lists every promoted column, in display order.
var Columns = []string{
	ColumnName, ColumnDistinctID, ColumnSessionID, ColumnPlatform, ColumnOS, ColumnOSVersion,
	ColumnAppVersion, ColumnBuild, ColumnDeviceModel, ColumnLocale, ColumnEnvironment, ColumnCountry, ColumnSDK,
	ColumnSource, ColumnVariant,
}

// PropRef names one property: {"kind":"event","name":"vip_active"}.
type PropRef struct {
	Kind PropKind `json:"kind"`
	Name string   `json:"name"`
}

// Op is a condition operator.
type Op string

const (
	OpEq       Op = "eq"
	OpNeq      Op = "neq"
	OpIn       Op = "in"     // value is a JSON array
	OpNotIn    Op = "not_in" // value is a JSON array
	OpContains Op = "contains"
	OpGt       Op = "gt"
	OpGte      Op = "gte"
	OpLt       Op = "lt"
	OpLte      Op = "lte"
	OpIsSet    Op = "is_set"     // no value
	OpIsNotSet Op = "is_not_set" // no value
)

// Valid reports whether o is a known operator.
func (o Op) Valid() bool {
	switch o {
	case OpEq, OpNeq, OpIn, OpNotIn, OpContains, OpGt, OpGte, OpLt, OpLte, OpIsSet, OpIsNotSet:
		return true
	}
	return false
}

// NeedsValue reports whether o takes a value.
func (o Op) NeedsValue() bool { return o != OpIsSet && o != OpIsNotSet }

// Condition is one {prop, op, value}. Value is raw JSON (string, number,
// bool, or array for in / not_in) so large integers survive; build it with
// JSONValue.
type Condition struct {
	Prop  PropRef         `json:"prop"`
	Op    Op              `json:"op"`
	Value json.RawMessage `json:"value,omitempty"`
}

// JSONValue marshals v for Condition.Value. It panics on values that cannot
// be marshalled (channels, funcs), which is a programming error.
func JSONValue(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic("api.JSONValue: " + err.Error())
	}
	return b
}

// Filter is the common filter of trends, funnel, retention, events, persons
// and crash-free. Time range is [from_ms, to_ms), UTC Unix ms; tz only
// decides where day / week / month buckets are cut.
type Filter struct {
	Project     string `json:"project"` // slug
	FromMs      int64  `json:"from_ms"`
	ToMs        int64  `json:"to_ms"`
	TZ          string `json:"tz,omitempty"`          // IANA name, default Asia/Tokyo
	Environment string `json:"environment,omitempty"` // empty = all
	// Source keeps one source's events (D33): app = platform ≠ web, web =
	// platform = web; empty = every source (people are then counted once per
	// source only when the query breaks down by ColumnSource).
	Source          Source      `json:"source,omitempty"`
	Variant         string      `json:"variant,omitempty"` // one App variant's events (D34); empty = all
	Where           []Condition `json:"where,omitempty"`   // AND of all conditions
	IncludeInternal bool        `json:"include_internal,omitempty"`
}

// Conditions is Where plus the conditions Source and Variant stand for.
func (f Filter) Conditions() []Condition {
	if f.Source == "" && f.Variant == "" {
		return f.Where
	}
	out := make([]Condition, 0, len(f.Where)+2)
	out = append(out, f.Where...)
	if f.Source != "" {
		out = append(out, Condition{Prop: PropRef{Kind: PropColumn, Name: ColumnSource}, Op: OpEq, Value: JSONValue(string(f.Source))})
	}
	if f.Variant != "" {
		out = append(out, Condition{Prop: PropRef{Kind: PropColumn, Name: ColumnVariant}, Op: OpEq, Value: JSONValue(f.Variant)})
	}
	return out
}

// Validate checks the parts of a filter the server can check without a
// database. It returns an *Error with CodeInvalidRequest.
func (f Filter) Validate() *Error {
	if f.Project == "" {
		return Errorf(CodeInvalidRequest, "filter.project is required")
	}
	if f.FromMs <= 0 || f.ToMs <= f.FromMs {
		return Errorf(CodeInvalidRequest, "filter needs 0 < from_ms < to_ms")
	}
	if f.Source != "" && !f.Source.Valid() {
		return Errorf(CodeInvalidRequest, "filter.source must be app or web")
	}
	if f.Variant != "" && !ValidVariantKey(f.Variant) {
		return Errorf(CodeInvalidRequest, "bad filter.variant")
	}
	for i, c := range f.Where {
		if err := c.validate(); err != nil {
			err.Message = "filter.where[" + strconv.Itoa(i) + "]: " + err.Message
			return err
		}
	}
	return nil
}

func (c Condition) validate() *Error {
	if err := c.Prop.Validate(); err != nil {
		return err
	}
	if !c.Op.Valid() {
		return Errorf(CodeInvalidRequest, "unknown op %q", c.Op)
	}
	hasValue := len(c.Value) > 0 && string(c.Value) != "null"
	if c.Op.NeedsValue() != hasValue {
		if hasValue {
			return Errorf(CodeInvalidRequest, "op %s takes no value", c.Op)
		}
		return Errorf(CodeInvalidRequest, "op %s needs a value", c.Op)
	}
	if (c.Op == OpIn || c.Op == OpNotIn) && !strings.HasPrefix(strings.TrimSpace(string(c.Value)), "[") {
		return Errorf(CodeInvalidRequest, "op %s needs an array value", c.Op)
	}
	return nil
}

// Validate checks kind and name.
func (p PropRef) Validate() *Error {
	switch p.Kind {
	case PropEvent, PropPerson:
	case PropColumn:
		for _, c := range Columns {
			if c == p.Name {
				return nil
			}
		}
		return Errorf(CodeInvalidRequest, "unknown column %q", p.Name)
	default:
		return Errorf(CodeInvalidRequest, "unknown prop kind %q", p.Kind)
	}
	if p.Name == "" {
		return Errorf(CodeInvalidRequest, "prop name is required")
	}
	return nil
}
