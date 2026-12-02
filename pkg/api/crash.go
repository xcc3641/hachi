package api

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

// IssueStatus is the lifecycle state of an issue.
type IssueStatus string

const (
	StatusUnresolved IssueStatus = "unresolved"
	StatusResolved   IssueStatus = "resolved"
	StatusIgnored    IssueStatus = "ignored"
	StatusRegressed  IssueStatus = "regressed"
)

// Valid reports whether s is a known status.
func (s IssueStatus) Valid() bool {
	switch s {
	case StatusUnresolved, StatusResolved, StatusIgnored, StatusRegressed:
		return true
	}
	return false
}

// IssueStatusAll is the list filter value meaning "any status".
const IssueStatusAll = "all"

// Level is a Sentry event level.
type Level string

const (
	LevelFatal   Level = "fatal"
	LevelError   Level = "error"
	LevelWarning Level = "warning"
	LevelInfo    Level = "info"
	LevelDebug   Level = "debug"
)

// Issue is a group of crash events with one fingerprint set.
type Issue struct {
	ID                    int64       `json:"id"`
	ShortID               string      `json:"short_id"` // CLIPAPP-26
	Project               string      `json:"project"`  // slug
	Title                 string      `json:"title"`
	Culprit               string      `json:"culprit,omitempty"` // top in-app frame, "module in function"
	Level                 Level       `json:"level"`
	Status                IssueStatus `json:"status"`
	Platform              string      `json:"platform,omitempty"`
	Count                 int64       `json:"count"`      // events
	UserCount             int64       `json:"user_count"` // distinct user.id
	FirstSeenMs           int64       `json:"first_seen_ms"`
	LastSeenMs            int64       `json:"last_seen_ms"`
	FirstRelease          string      `json:"first_release,omitempty"`
	LastRelease           string      `json:"last_release,omitempty"`
	ResolvedInRelease     string      `json:"resolved_in_release,omitempty"`
	ResolvedInNextRelease bool        `json:"resolved_in_next_release,omitempty"` // resolved_in_release then holds the snapshot
	ResolvedAtMs          int64       `json:"resolved_at_ms,omitempty"`
	RegressedAtMs         int64       `json:"regressed_at_ms,omitempty"`
	RegressedRelease      string      `json:"regressed_release,omitempty"`
	IgnoreUntilMs         int64       `json:"ignore_until_ms,omitempty"`
	IgnoreCountLimit      int64       `json:"ignore_count_limit,omitempty"`
	LegacyID              string      `json:"legacy_id,omitempty"` // crashlite UUID, migrated issues only

	// Detail only (GET /v1/issues/{ref}); absent in lists and PATCH responses.
	RegressionCount  int64               `json:"regression_count,omitempty"`
	FingerprintCount int64               `json:"fingerprint_count,omitempty"` // grouping keys registered on the issue
	LatestEvent      *CrashEventSummary  `json:"latest_event,omitempty"`
	History          []IssueHistoryEntry `json:"history,omitempty"` // latest 50, oldest first
}

// IssueHistoryEntry is one issue_history row. Kind: created, status_changed,
// regressed, merged. Statuses use the contract names (a regression's
// to_status is regressed).
type IssueHistoryEntry struct {
	ID         int64                      `json:"id"`
	Kind       string                     `json:"kind"`
	FromStatus IssueStatus                `json:"from_status,omitempty"`
	ToStatus   IssueStatus                `json:"to_status,omitempty"`
	Release    string                     `json:"release,omitempty"`
	Actor      string                     `json:"actor,omitempty"` // "cli:lake"; empty = pipeline / system
	AtMs       int64                      `json:"at_ms"`
	Details    map[string]json.RawMessage `json:"details,omitempty"`
}

// IssueSort orders the issue list.
type IssueSort string

const (
	SortLastSeen  IssueSort = "last_seen" // default
	SortFirstSeen IssueSort = "first_seen"
	SortCount     IssueSort = "count"
	SortUserCount IssueSort = "user_count"
)

// IssueListRequest: query of GET /v1/issues.
type IssueListRequest struct {
	Project     string    `json:"project,omitempty"` // empty = every project the token can see
	Status      string    `json:"status,omitempty"`  // an IssueStatus or "all"; default unresolved (includes regressed)
	Sort        IssueSort `json:"sort,omitempty"`
	Query       string    `json:"query,omitempty"` // substring of title / culprit, or an exact short ID
	Environment string    `json:"environment,omitempty"`
	Release       string    `json:"release,omitempty"`        // issues with events in this release
	Variant       string    `json:"variant,omitempty"`        // issues with events of this App variant (D34)
	Platform      string    `json:"platform,omitempty"`       // issues on this platform / OS (e.g. ios, android, macos, flutter)
	UnhandledOnly bool      `json:"unhandled_only,omitempty"` // only issues with at least one unhandled exception event
	Level         Level     `json:"level,omitempty"`          // this level or more severe
	FromMs      int64     `json:"from_ms,omitempty"` // last_seen >= from_ms
	ToMs        int64     `json:"to_ms,omitempty"`   // last_seen < to_ms
	Cursor      string    `json:"cursor,omitempty"`
	Limit       int       `json:"limit,omitempty"`
}

type IssueListResponse struct {
	Issues     []Issue `json:"issues"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

// StatusDetails is Sentry's PATCH sub-object, kept camelCase for
// compatibility with sentry-cli habits and crashlite.
type StatusDetails struct {
	InRelease     string `json:"inRelease,omitempty"`
	InNextRelease bool   `json:"inNextRelease,omitempty"`
}

// IssuePatch is the body of PATCH /v1/issues/{ref}. hachi's own fields are
// snake_case; the camelCase ones are accepted aliases (Sentry / crashlite):
//
//	{"status":"resolved","resolved_in_release":"com.acme.tide@1.5.0+24"}
//	{"status":"resolved","statusDetails":{"inRelease":"com.acme.tide@1.5.0+24"}}
//	{"status":"resolved","resolvedInRelease":"com.acme.tide@1.5.0+24"}
//	{"inNextRelease":true}
//
// Call Normalize to resolve the aliases.
type IssuePatch struct {
	Status            IssueStatus `json:"status,omitempty"`
	ResolvedInRelease string      `json:"resolved_in_release,omitempty"`
	InNextRelease     bool        `json:"in_next_release,omitempty"`
	IgnoreUntilMs     int64       `json:"ignore_until_ms,omitempty"` // with status ignored
	IgnoreCount       int64       `json:"ignore_count,omitempty"`    // with status ignored: un-ignore after N more events

	// Aliases.
	StatusDetails          *StatusDetails `json:"statusDetails,omitempty"`
	ResolvedInReleaseCamel string         `json:"resolvedInRelease,omitempty"`
	InNextReleaseCamel     bool           `json:"inNextRelease,omitempty"`
}

// IssueChange is a normalized IssuePatch.
type IssueChange struct {
	Status            IssueStatus
	ResolvedInRelease string // set: resolve in this release
	InNextRelease     bool   // resolve in the next release (server snapshots the latest known one)
	IgnoreUntilMs     int64
	IgnoreCount       int64
}

// Normalize folds the aliases into one change and checks it:
//   - "open" is accepted as unresolved (crashlite);
//   - a release or in-next-release without status implies resolved;
//   - a release together with in-next-release is invalid;
//   - release fields need status resolved, ignore fields need status ignored.
func (p IssuePatch) Normalize() (IssueChange, *Error) {
	c := IssueChange{Status: p.Status, IgnoreUntilMs: p.IgnoreUntilMs, IgnoreCount: p.IgnoreCount}
	if c.Status == "open" {
		c.Status = StatusUnresolved
	}
	c.ResolvedInRelease = firstNonEmpty(p.ResolvedInRelease, p.ResolvedInReleaseCamel)
	c.InNextRelease = p.InNextRelease || p.InNextReleaseCamel
	if d := p.StatusDetails; d != nil {
		c.ResolvedInRelease = firstNonEmpty(c.ResolvedInRelease, d.InRelease)
		c.InNextRelease = c.InNextRelease || d.InNextRelease
	}
	if c.ResolvedInRelease != "" && c.InNextRelease {
		return c, Errorf(CodeInvalidRequest, "resolved_in_release and in_next_release are exclusive")
	}
	releaseSet := c.ResolvedInRelease != "" || c.InNextRelease
	if c.Status == "" && releaseSet {
		c.Status = StatusResolved
	}
	switch {
	case c.Status == "":
		return c, Errorf(CodeInvalidRequest, "status is required")
	case !c.Status.Valid() || c.Status == StatusRegressed:
		return c, Errorf(CodeInvalidRequest, "status must be unresolved, resolved or ignored")
	case releaseSet && c.Status != StatusResolved:
		return c, Errorf(CodeInvalidRequest, "a release needs status resolved")
	case (c.IgnoreUntilMs != 0 || c.IgnoreCount != 0) && c.Status != StatusIgnored:
		return c, Errorf(CodeInvalidRequest, "ignore_until_ms / ignore_count need status ignored")
	case c.IgnoreUntilMs < 0 || c.IgnoreCount < 0:
		return c, Errorf(CodeInvalidRequest, "ignore limits must be positive")
	}
	return c, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ParseIssueRef splits the {ref} of /v1/issues/{ref}: all digits is an id,
// anything else is a short ID (upper-cased, so clipapp-26 works).
func ParseIssueRef(ref string) (id int64, shortID string) {
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil && n > 0 {
		return n, ""
	}
	return 0, strings.ToUpper(ref)
}

// IssueDeepLink is the console deep link of an issue: hachi://issue/<short ID>.
func IssueDeepLink(shortID string) string {
	return "hachi://issue/" + url.PathEscape(shortID)
}

// --- crash events ---

// SymbolicationStatus is per frame and per event.
type SymbolicationStatus string

const (
	SymOK      SymbolicationStatus = "symbolicated" // rewritten from debug files
	SymMissing SymbolicationStatus = "missing"      // debug file not uploaded (yet)
	SymFailed  SymbolicationStatus = "failed"       // debug file present, lookup failed
	SymSkipped SymbolicationStatus = "skipped"      // nothing to do (already symbolic)
	SymPartial SymbolicationStatus = "partial"      // event level only: some frames missing / failed
)

// Frame is one stack frame after symbolication. Raw* hold the values the
// SDK sent when symbolication changed them.
type Frame struct {
	Function        string              `json:"function,omitempty"`
	Module          string              `json:"module,omitempty"`
	Package         string              `json:"package,omitempty"` // binary / package path
	Filename        string              `json:"filename,omitempty"`
	AbsPath         string              `json:"abs_path,omitempty"`
	Lineno          int                 `json:"lineno,omitempty"`
	Colno           int                 `json:"colno,omitempty"`
	InApp           bool                `json:"in_app,omitempty"`
	Platform        string              `json:"platform,omitempty"`
	InstructionAddr string              `json:"instruction_addr,omitempty"` // "0x…" as sent
	SymbolAddr      string              `json:"symbol_addr,omitempty"`
	ImageAddr       string              `json:"image_addr,omitempty"`
	RawFunction     string              `json:"raw_function,omitempty"`
	Symbolication   SymbolicationStatus `json:"symbolication,omitempty"`
}

// Stacktrace frames are in Sentry order: oldest call first, crash site last.
type Stacktrace struct {
	Frames []Frame `json:"frames"`
}

type Mechanism struct {
	Type    string `json:"type,omitempty"`
	Handled *bool  `json:"handled,omitempty"`
}

// Exception is one entry of the exception chain, in Sentry order (the last
// one is the exception that was thrown last).
type Exception struct {
	Type       string      `json:"type,omitempty"`
	Value      string      `json:"value,omitempty"`
	Module     string      `json:"module,omitempty"`
	ThreadID   string      `json:"thread_id,omitempty"`
	Mechanism  *Mechanism  `json:"mechanism,omitempty"`
	Stacktrace *Stacktrace `json:"stacktrace,omitempty"`
}

type Thread struct {
	ID         string      `json:"id"`
	Name       string      `json:"name,omitempty"`
	Crashed    bool        `json:"crashed,omitempty"`
	Current    bool        `json:"current,omitempty"`
	Stacktrace *Stacktrace `json:"stacktrace,omitempty"`
}

type Breadcrumb struct {
	TS       int64                      `json:"ts"`
	Type     string                     `json:"type,omitempty"`
	Category string                     `json:"category,omitempty"`
	Level    Level                      `json:"level,omitempty"`
	Message  string                     `json:"message,omitempty"`
	Data     map[string]json.RawMessage `json:"data,omitempty"`
}

// CrashUser is Sentry's user with ip_address always stripped. ID is the
// analytics distinct_id.
type CrashUser struct {
	ID       string                     `json:"id,omitempty"`
	Username string                     `json:"username,omitempty"`
	Email    string                     `json:"email,omitempty"`
	Data     map[string]json.RawMessage `json:"data,omitempty"`
}

type SDKPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type SDKInfo struct {
	Name     string       `json:"name"`
	Version  string       `json:"version"`
	Packages []SDKPackage `json:"packages,omitempty"`
}

// AttachmentMeta describes one stored attachment; bytes come from
// GET /v1/attachments/{id}.
type AttachmentMeta struct {
	ID             int64  `json:"id"`
	Filename       string `json:"filename"`
	ContentType    string `json:"content_type,omitempty"`
	AttachmentType string `json:"attachment_type,omitempty"` // event.attachment, event.minidump, …
	Size           int64  `json:"size"`
}

// MaxAttachmentBytes is the largest attachment kept (architecture §9).
const MaxAttachmentBytes = 1 << 20

// CrashEvent is one stored, symbolicated Sentry event.
type CrashEvent struct {
	EventID         string                     `json:"event_id"` // 32 lowercase hex
	IssueID         int64                      `json:"issue_id"`
	ShortID         string                     `json:"short_id"`
	Project         string                     `json:"project"`
	TS              int64                      `json:"ts"` // event timestamp, Unix ms
	ReceivedAtMs    int64                      `json:"received_at_ms"`
	Level           Level                      `json:"level"`
	Platform        string                     `json:"platform,omitempty"`
	Title           string                     `json:"title"`
	Culprit         string                     `json:"culprit,omitempty"`
	Message         string                     `json:"message,omitempty"`
	Release         string                     `json:"release,omitempty"`
	Dist            string                     `json:"dist,omitempty"`
	Environment     string                     `json:"environment,omitempty"`
	Exceptions      []Exception                `json:"exceptions,omitempty"`
	Threads         []Thread                   `json:"threads,omitempty"`
	Breadcrumbs     []Breadcrumb               `json:"breadcrumbs,omitempty"`
	Tags            map[string]string          `json:"tags,omitempty"`
	Contexts        map[string]json.RawMessage `json:"contexts,omitempty"`
	Extra           map[string]json.RawMessage `json:"extra,omitempty"`
	User            *CrashUser                 `json:"user,omitempty"`
	SDK             *SDKInfo                   `json:"sdk,omitempty"`
	Fingerprint     []string                   `json:"fingerprint,omitempty"` // as sent by the SDK
	Attachments     []AttachmentMeta           `json:"attachments,omitempty"`
	Symbolication   SymbolicationStatus        `json:"symbolication,omitempty"`
	MissingDebugIDs []string                   `json:"missing_debug_ids,omitempty"` // debug files that would complete symbolication
	DistinctID      string                     `json:"distinct_id,omitempty"`       // user.id = analytics distinct_id (timeline join)
	SessionID       string                     `json:"session_id,omitempty"`        // tag hachi.session_id
}

// CrashEventSummary is a row of GET /v1/issues/{ref}/events.
type CrashEventSummary struct {
	EventID     string `json:"event_id"`
	TS          int64  `json:"ts"`
	Level       Level  `json:"level"`
	Title       string `json:"title"`
	Release     string `json:"release,omitempty"`
	Environment string `json:"environment,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	Platform    string `json:"platform,omitempty"`
}

// IssueEventsRequest: query of GET /v1/issues/{ref}/events.
type IssueEventsRequest struct {
	Environment string `json:"environment,omitempty"`
	Release     string `json:"release,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}

type IssueEventsResponse struct {
	Events     []CrashEventSummary `json:"events"` // ts desc
	NextCursor string              `json:"next_cursor,omitempty"`
}

// IssueTagsRequest: query of GET /v1/issues/{ref}/tags (crashlite's
// `issues tags`). Limit = values kept per key (default 10, ≤ 50).
type IssueTagsRequest struct {
	Limit int `json:"limit,omitempty"`
}

// IssueTagsResponse: tag distribution over the issue's newest events
// (≤ IssueTagsMaxEvents). Keys are the event's tags plus release,
// environment, level, os and device from the stored columns; a tag of
// the same name wins over the column.
type IssueTagsResponse struct {
	Events int64      `json:"events"` // events counted
	Tags   []IssueTag `json:"tags"`   // key asc
}

// IssueTagsMaxEvents caps how many of the newest events are counted.
const IssueTagsMaxEvents = 1000

type IssueTag struct {
	Key    string          `json:"key"`
	Total  int64           `json:"total"`  // events with this key
	Values []IssueTagValue `json:"values"` // count desc, then value asc
}

type IssueTagValue struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

// CrashEventRequest: query of GET /v1/events/{event_id}. Project is optional;
// when the id exists in several projects the server answers 409 conflict.
type CrashEventRequest struct {
	Project string `json:"project,omitempty"`
}
