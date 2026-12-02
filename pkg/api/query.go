package api

import (
	"encoding/json"
	"strconv"
	"strings"
)

// --- pagination ---

// Page limits shared by every list endpoint.
const (
	DefaultLimit = 50
	MaxLimit     = 1000
)

// EncodeCursor builds the keyset cursor "<ms>_<id>" (D7). Clients must treat
// cursors as opaque strings; only the server builds and parses them.
func EncodeCursor(ms int64, id string) string {
	return strconv.FormatInt(ms, 10) + "_" + id
}

// DecodeCursor parses a cursor made by EncodeCursor.
func DecodeCursor(c string) (ms int64, id string, err error) {
	head, tail, ok := strings.Cut(c, "_")
	if !ok {
		return 0, "", Errorf(CodeInvalidRequest, "bad cursor")
	}
	ms, perr := strconv.ParseInt(head, 10, 64)
	if perr != nil {
		return 0, "", Errorf(CodeInvalidRequest, "bad cursor")
	}
	return ms, tail, nil
}

// --- trends: POST /v1/query/trends ---

// Measure is what a trend counts.
type Measure string

const (
	MeasureCount       Measure = "count"        // events
	MeasureUniqueUsers Measure = "unique_users" // distinct people (aliases merged)
	MeasurePerUser     Measure = "per_user"     // count / unique_users
)

// Interval is a time bucket size.
type Interval string

const (
	IntervalHour  Interval = "hour"
	IntervalDay   Interval = "day"
	IntervalWeek  Interval = "week" // weeks start on Monday in tz
	IntervalMonth Interval = "month"
)

// BreakdownNotSet is the breakdown value of rows where the property is absent.
const BreakdownNotSet = "$not_set"

// TrendSeriesSpec is one line of a trend: an event plus optional extra
// conditions ANDed with the filter.
type TrendSeriesSpec struct {
	Event string      `json:"event"`
	Where []Condition `json:"where,omitempty"`
}

type TrendsRequest struct {
	Filter    Filter            `json:"filter"`
	Series    []TrendSeriesSpec `json:"series"` // 1–10
	Measure   Measure           `json:"measure"`
	Interval  Interval          `json:"interval"`
	Breakdown *PropRef          `json:"breakdown,omitempty"`
	Limit     int               `json:"limit,omitempty"` // top N breakdown values, default 10, max 50
}

type TrendSeries struct {
	Event     string    `json:"event"`
	Breakdown string    `json:"breakdown,omitempty"` // value as text; absent without breakdown
	Values    []float64 `json:"values"`              // parallel to TrendsResponse.BucketsMs
	Total     float64   `json:"total"`               // over the whole range (unique_users is not the sum of buckets)
}

type TrendsResponse struct {
	Interval  Interval      `json:"interval"`
	BucketsMs []int64       `json:"buckets_ms"` // start of each bucket, UTC ms, cut in tz
	Series    []TrendSeries `json:"series"`
}

// --- funnel: POST /v1/query/funnel ---

type FunnelStep struct {
	Event string      `json:"event"`
	Where []Condition `json:"where,omitempty"`
}

type FunnelRequest struct {
	Filter    Filter       `json:"filter"`
	Steps     []FunnelStep `json:"steps"`               // 2–10, in order
	WindowMs  int64        `json:"window_ms,omitempty"` // from step 1 to the last step; default 7 days
	Breakdown *PropRef     `json:"breakdown,omitempty"` // taken from the step-1 event
	Limit     int          `json:"limit,omitempty"`     // top N breakdown values, default 10
}

type FunnelStepResult struct {
	Event            string `json:"event"`
	Users            int64  `json:"users"`
	MedianMsFromPrev int64  `json:"median_ms_from_prev,omitempty"` // absent on step 1
}

type FunnelGroup struct {
	Breakdown string             `json:"breakdown,omitempty"`
	Steps     []FunnelStepResult `json:"steps"`
}

type FunnelResponse struct {
	Overall    FunnelGroup   `json:"overall"`
	Breakdowns []FunnelGroup `json:"breakdowns,omitempty"`
}

// --- retention: POST /v1/query/retention ---

type RetentionRequest struct {
	Filter      Filter   `json:"filter"`
	StartEvent  string   `json:"start_event"`
	ReturnEvent string   `json:"return_event,omitempty"` // empty = any event
	Interval    Interval `json:"interval"`               // day | week
	Periods     int      `json:"periods,omitempty"`      // default 7 (day) / 8 (week), max 60
	Breakdown   *PropRef `json:"breakdown,omitempty"`    // optional; currently supports column "platform"
	Limit       int      `json:"limit,omitempty"`        // top N breakdown values, default 10, max 50
}

type RetentionCohort struct {
	StartMs int64 `json:"start_ms"` // cohort bucket start
	Users   int64 `json:"users"`    // did start_event in this bucket
	// Retained[k] = users of the cohort who did return_event in period k
	// after the start bucket; k = 0 is the start bucket itself.
	Retained []int64 `json:"retained"`
}

type RetentionGroup struct {
	Breakdown string            `json:"breakdown"`
	Cohorts   []RetentionCohort `json:"cohorts"`
}

type RetentionResponse struct {
	Interval   Interval          `json:"interval"`
	Cohorts    []RetentionCohort `json:"cohorts"`
	Breakdowns []RetentionGroup  `json:"breakdowns,omitempty"`
}

// --- events: POST /v1/query/events ---

type EventsRequest struct {
	Filter     Filter   `json:"filter"`
	Events     []string `json:"events,omitempty"`      // names; empty = all
	DistinctID string   `json:"distinct_id,omitempty"` // one person (aliases merged)
	Cursor     string   `json:"cursor,omitempty"`
	Limit      int      `json:"limit,omitempty"`
}

// Event is one stored analytics event. Newest first in every list.
type Event struct {
	ID           string                     `json:"id"`                  // UUID
	TS           int64                      `json:"ts"`                  // corrected event time, Unix ms
	ClientTS     int64                      `json:"client_ts,omitempty"` // original ts when clock-corrected
	ReceivedAtMs int64                      `json:"received_at_ms"`
	Name         string                     `json:"name"`
	DistinctID   string                     `json:"distinct_id"`
	SessionID    string                     `json:"session_id,omitempty"`
	Platform     string                     `json:"platform,omitempty"`
	OS           string                     `json:"os,omitempty"`
	OSVersion    string                     `json:"os_version,omitempty"`
	AppVersion   string                     `json:"app_version,omitempty"`
	Build        string                     `json:"build,omitempty"`
	DeviceModel  string                     `json:"device_model,omitempty"`
	Locale       string                     `json:"locale,omitempty"`
	TZOffset     *int                       `json:"tz_offset,omitempty"`
	SDK          string                     `json:"sdk,omitempty"`
	Environment  string                     `json:"environment,omitempty"`
	Country      string                     `json:"country,omitempty"`
	Props        map[string]json.RawMessage `json:"props,omitempty"`
}

type EventsResponse struct {
	Events     []Event `json:"events"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

// --- persons ---

// Person is a profile. Anonymous people have no profile row; the server
// derives them from events (Props empty, Identified false).
type Person struct {
	DistinctID  string                     `json:"distinct_id"`
	Aliases     []string                   `json:"aliases,omitempty"` // anonymous ids merged into this person
	Identified  bool                       `json:"identified,omitempty"`
	Props       map[string]json.RawMessage `json:"props,omitempty"`
	FirstSeenMs int64                      `json:"first_seen_ms,omitempty"`
	LastSeenMs  int64                      `json:"last_seen_ms,omitempty"`
	// M4-1 (optional). EventCount: analytics events without $exception (in
	// the request range for the persons list, all time for one person).
	// CrashCount: $exception events, one person only. AliasProps: profile
	// properties written on merged anonymous ids, by anonymous id (D19 keeps
	// them on their own rows); one person only.
	EventCount int64                                 `json:"event_count,omitempty"`
	CrashCount int64                                 `json:"crash_count,omitempty"`
	AliasProps map[string]map[string]json.RawMessage `json:"alias_props,omitempty"`
}

// PersonsRequest: POST /v1/query/persons. Filter's time range selects people
// active in it; person conditions go in filter.where with kind "person".
type PersonsRequest struct {
	Filter Filter `json:"filter"`
	Search string `json:"search,omitempty"` // distinct_id prefix or alias
	Event  string `json:"event,omitempty"`  // M4-1: only people who did this event in the range
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type PersonsResponse struct {
	Persons    []Person `json:"persons"` // last_seen_ms desc
	NextCursor string   `json:"next_cursor,omitempty"`
}

// PersonRequest: query of GET /v1/persons/{id}. {id} is a distinct_id or
// an alias of one.
type PersonRequest struct {
	Project string `json:"project"`
}

// TimelineRequest: query of GET /v1/persons/{id}/timeline.
type TimelineRequest struct {
	Project string `json:"project"`
	FromMs  int64  `json:"from_ms,omitempty"`
	ToMs    int64  `json:"to_ms,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// TimelineKind is the kind of a timeline item.
type TimelineKind string

const (
	TimelineEvent TimelineKind = "event"
	TimelineCrash TimelineKind = "crash"
)

// TimelineCrashRef is the crash side of a timeline item.
type TimelineCrashRef struct {
	EventID     string `json:"event_id"` // 32 hex
	IssueID     int64  `json:"issue_id"`
	ShortID     string `json:"short_id"`
	Title       string `json:"title"`
	Level       Level  `json:"level,omitempty"`
	Release     string `json:"release,omitempty"`
	Environment string `json:"environment,omitempty"`
}

// TimelineItem: exactly one of Event / Crash is set, matching Kind. The
// $exception analytics events that mirror crashes are not listed separately.
type TimelineItem struct {
	Kind  TimelineKind      `json:"kind"`
	TS    int64             `json:"ts"`
	Event *Event            `json:"event,omitempty"`
	Crash *TimelineCrashRef `json:"crash,omitempty"`
}

type TimelineResponse struct {
	Person     Person         `json:"person"`
	Items      []TimelineItem `json:"items"` // ts desc
	NextCursor string         `json:"next_cursor,omitempty"`
	// Partial (M4-1): ClickHouse was unavailable; Items are only the crashes
	// from Postgres under this exact distinct_id (no aliases, no events).
	Partial bool `json:"partial,omitempty"`
}

// --- sql: POST /v1/query/sql ---

// SQL limits (architecture §6).
const (
	SQLTimeoutMs      = 30_000
	SQLMaxMemoryBytes = 1 << 30
	SQLMaxRows        = 100_000
	SQLDefaultRows    = 10_000
)

type SQLRequest struct {
	SQL     string `json:"sql"`                // one read-only ClickHouse statement
	MaxRows int    `json:"max_rows,omitempty"` // default 10 000, capped at 100 000
}

type SQLColumn struct {
	Name string `json:"name"`
	Type string `json:"type"` // ClickHouse type name
}

type SQLResponse struct {
	Columns []SQLColumn `json:"columns"`
	// Rows are raw JSON values in column order. 64-bit integers come as
	// JSON strings (ClickHouse quoting), so no precision is lost.
	Rows      [][]json.RawMessage `json:"rows"`
	Truncated bool                `json:"truncated,omitempty"` // more rows than max_rows
	ElapsedMs int64               `json:"elapsed_ms"`
	RowsRead  int64               `json:"rows_read"`
	BytesRead int64               `json:"bytes_read"`
}

// --- meta: GET /v1/meta/event-names, GET /v1/meta/property-keys ---

type EventNamesRequest struct {
	Project string `json:"project"`
	Search  string `json:"search,omitempty"` // substring, case-insensitive
	Limit   int    `json:"limit,omitempty"`  // default 50, max 1000
}

type EventName struct {
	Name       string `json:"name"`
	Count30d   int64  `json:"count_30d"`
	LastSeenMs int64  `json:"last_seen_ms"`
}

type EventNamesResponse struct {
	Names []EventName `json:"names"` // count_30d desc
}

type PropertyKeysRequest struct {
	Project string   `json:"project"`
	Kind    PropKind `json:"kind,omitempty"`  // event | person; empty = both. Columns are fixed: api.Columns
	Event   string   `json:"event,omitempty"` // only keys seen on this event
	Search  string   `json:"search,omitempty"`
	Limit   int      `json:"limit,omitempty"`
}

// ValueType is an observed JSON type of a property.
type ValueType string

const (
	ValueString ValueType = "string"
	ValueNumber ValueType = "number"
	ValueBool   ValueType = "bool"
	ValueArray  ValueType = "array"
	ValueObject ValueType = "object"
)

type PropertyKey struct {
	Kind  PropKind    `json:"kind"`
	Name  string      `json:"name"`
	Types []ValueType `json:"types,omitempty"`
}

type PropertyKeysResponse struct {
	Keys []PropertyKey `json:"keys"`
}

// --- crash-free: POST /v1/query/crash-free ---

type CrashFreeRequest struct {
	Filter Filter `json:"filter"`
	Limit  int    `json:"limit,omitempty"` // top N versions by users, default 10
	// UnhandledOnly (M4-1): count only crashes with mechanism.handled = false.
	UnhandledOnly bool `json:"unhandled_only,omitempty"`
	// Interval optionally selects the bucket size for Rates: day | week.
	// Empty defaults to day up to 60 days, else week.
	Interval Interval `json:"interval,omitempty"`
}

// CrashFreeRow is one app version. Users come from analytics events; crashed
// users are distinct crash-event user.id values in the same range.
type CrashFreeRow struct {
	AppVersion    string   `json:"app_version"`
	Build         string   `json:"build,omitempty"`
	Release       string   `json:"release,omitempty"` // matching Sentry release, when known
	Users         int64    `json:"users"`
	CrashedUsers  int64    `json:"crashed_users"`
	CrashFreeRate *float64 `json:"crash_free_rate"`        // 1 − crashed/users; null when users = 0
	CrashEvents   int64    `json:"crash_events,omitempty"` // M4-1: $exception events of this version, with or without user.id
}

// CrashFreePeriod is an aggregate crash-free summary across all active app
// versions in one period (current or previous).
type CrashFreePeriod struct {
	Users         int64    `json:"users"`
	CrashedUsers  int64    `json:"crashed_users"`
	CrashEvents   int64    `json:"crash_events,omitempty"`
	CrashFreeRate *float64 `json:"crash_free_rate"` // 1 − crashed/users; null when users = 0
}

type CrashFreeResponse struct {
	Rows           []CrashFreeRow   `json:"rows"`
	Current        *CrashFreePeriod `json:"current,omitempty"`
	Previous       *CrashFreePeriod `json:"previous,omitempty"`
	PreviousFromMs int64            `json:"previous_from_ms,omitempty"`
	Interval       Interval         `json:"interval,omitempty"`
	BucketsMs      []int64          `json:"buckets_ms,omitempty"`
	Rates          []*float64       `json:"rates,omitempty"` // parallel to buckets_ms; null when users = 0
}
