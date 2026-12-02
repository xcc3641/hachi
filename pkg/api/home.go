package api

// --- home summary: GET /v1/home/summary ---

// HomeSummaryRequest is the query of GET /v1/home/summary.
type HomeSummaryRequest struct {
	Projects string `json:"projects,omitempty"` // comma-separated project slugs; empty = all visible enabled projects
	TZ       string `json:"tz,omitempty"`       // IANA timezone, default Asia/Tokyo
}

// HomePlatformActive is one App platform's distinct active users over
// today (DAU), last 7 days (WAU), and last 30 days (MAU).
type HomePlatformActive struct {
	Platform string `json:"platform"`
	DAU      int64  `json:"dau"`
	WAU      int64  `json:"wau"`
	MAU      int64  `json:"mau"`
}

// HomeSourceSummary is one source's (app | web) active user summary.
// Daily has 15 entries parallel to HomeSummaryResponse.DaysMs (today last).
type HomeSourceSummary struct {
	Source    Source               `json:"source"`
	DAU       int64                `json:"dau"`
	WAU       int64                `json:"wau"`
	MAU       int64                `json:"mau"`
	Daily     []int64              `json:"daily"`
	Platforms []HomePlatformActive `json:"platforms,omitempty"`
}

// HomeCrashSummary is a project's 7-day issue counts and latest version
// crash-free rate.
type HomeCrashSummary struct {
	New7          int64    `json:"new_7d"`
	New24         int64    `json:"new_24h"`
	Regressed7    int64    `json:"regressed_7d"`
	Regressed24   int64    `json:"regressed_24h"`
	LatestVersion string   `json:"latest_version,omitempty"`
	CrashFreeRate *float64 `json:"crash_free_rate,omitempty"`
}

// HomeProjectSummary is one project's aggregated overview card summary.
type HomeProjectSummary struct {
	Project string              `json:"project"`
	Sources []HomeSourceSummary `json:"sources"`
	Crash   *HomeCrashSummary   `json:"crash,omitempty"`
}

// HomeSummaryResponse is returned by GET /v1/home/summary.
type HomeSummaryResponse struct {
	TZ       string               `json:"tz"`
	NowMs    int64                `json:"now_ms"`
	DaysMs   []int64              `json:"days_ms"`
	Projects []HomeProjectSummary `json:"projects"`
}
