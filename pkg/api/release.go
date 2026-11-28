package api

// DebugFileKind is the kind of an uploaded debug file (same set as crashlite).
type DebugFileKind string

const (
	KindDartELF       DebugFileKind = "dart_elf"
	KindDSYM          DebugFileKind = "dsym"
	KindDartSymbolMap DebugFileKind = "dart_symbol_map"
	KindProguard      DebugFileKind = "proguard"
)

// SymbolsStatus says whether a release has the debug files its crashes need.
type SymbolsStatus string

const (
	SymbolsComplete SymbolsStatus = "complete" // every debug id seen in its events has a file
	SymbolsPartial  SymbolsStatus = "partial"
	SymbolsMissing  SymbolsStatus = "missing"
	SymbolsUnknown  SymbolsStatus = "unknown" // no events yet, nothing to check against
)

// Release is one Sentry release ("<package>@<version>+<build>").
type Release struct {
	ID              int64         `json:"id"`
	Project         string        `json:"project"`
	Version         string        `json:"version"` // full release string as sent
	Package         string        `json:"package,omitempty"`
	VersionName     string        `json:"version_name,omitempty"` // 1.5.0
	Build           string        `json:"build,omitempty"`        // 349
	CreatedMs       int64         `json:"created_ms"`
	ReleasedMs      int64         `json:"released_ms,omitempty"` // sentry-cli releases finalize
	FirstEventMs    int64         `json:"first_event_ms,omitempty"`
	LastEventMs     int64         `json:"last_event_ms,omitempty"`
	EventCount      int64         `json:"event_count"`
	NewIssues       int64         `json:"new_issues"`
	IssueCount      int64         `json:"issue_count,omitempty"` // issues with events in this release
	Symbols         SymbolsStatus `json:"symbols"`
	MissingDebugIDs []string      `json:"missing_debug_ids,omitempty"`
	CrashFreeRate   *float64      `json:"crash_free_rate"` // placeholder until crash-free is computed; null = unknown
}

// ReleaseListRequest: query of GET /v1/releases.
type ReleaseListRequest struct {
	Project string `json:"project"`
	Sort    string `json:"sort,omitempty"` // ReleaseSortCreated (default) or ReleaseSortVersion
	Cursor  string `json:"cursor,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// Release list orders.
const (
	ReleaseSortCreated = "created" // created_ms desc
	ReleaseSortVersion = "version" // newest version first (semver + build; time when versions do not compare)
)

type ReleaseListResponse struct {
	Releases   []Release `json:"releases"` // created_ms desc
	NextCursor string    `json:"next_cursor,omitempty"`
}

// DebugFile is one stored debug file, keyed by (project, debug_id, kind).
type DebugFile struct {
	Project    string        `json:"project"`
	DebugID    string        `json:"debug_id"` // UUID
	Kind       DebugFileKind `json:"kind"`
	Name       string        `json:"name,omitempty"` // file name from assemble
	Size       int64         `json:"size"`
	SHA1       string        `json:"sha1"`
	CreatedMs  int64         `json:"created_ms"`
	LastUsedMs int64         `json:"last_used_ms,omitempty"`
}

// DebugFileListRequest: query of GET /v1/debug-files.
type DebugFileListRequest struct {
	Project string        `json:"project"`
	DebugID string        `json:"debug_id,omitempty"`
	Kind    DebugFileKind `json:"kind,omitempty"`
	Cursor  string        `json:"cursor,omitempty"`
	Limit   int           `json:"limit,omitempty"`
}

type DebugFileListResponse struct {
	DebugFiles []DebugFile `json:"debug_files"` // created_ms desc
	NextCursor string      `json:"next_cursor,omitempty"`
}
