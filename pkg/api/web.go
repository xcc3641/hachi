package api

// --- web overview: POST /v1/query/web (added in M7, D29) ---
//
// Counts only events with platform = web: live /api/send events and the
// imported Umami history (import_source = umami). Definitions (docs/wire.md
// §12.3): a visit is a session_id; a bounce is a visit with exactly one
// $pageview; a visit's duration is its last event time minus its first.

// WebRanking names one ranking of the overview.
type WebRanking string

const (
	WebPages       WebRanking = "pages"        // props.path of $pageview events
	WebReferrers   WebRanking = "referrers"    // referrer_domain of the visit's first pageview; "" = direct
	WebUTMSource   WebRanking = "utm_source"   // of the visit's first pageview; visits without one are left out
	WebUTMMedium   WebRanking = "utm_medium"   // likewise
	WebUTMCampaign WebRanking = "utm_campaign" // likewise
	WebCountries   WebRanking = "countries"    // country column; "" = unknown
	WebBrowsers    WebRanking = "browsers"     // props.browser
	WebOS          WebRanking = "os"           // props.os
	WebDevices     WebRanking = "devices"      // props.device: desktop / laptop / tablet / mobile
	WebEvents      WebRanking = "events"       // custom event names (everything but $pageview)
)

// WebRankings lists every ranking in display order (the default of
// WebRequest.Top).
var WebRankings = []WebRanking{WebPages, WebReferrers, WebUTMSource, WebUTMMedium, WebUTMCampaign,
	WebCountries, WebBrowsers, WebOS, WebDevices, WebEvents}

// Valid reports whether r is a known ranking.
func (r WebRanking) Valid() bool {
	for _, x := range WebRankings {
		if x == r {
			return true
		}
	}
	return false
}

// Ranking limits.
const (
	WebDefaultLimit = 10
	WebMaxLimit     = 100
)

// WebTop asks for one ranking.
type WebTop struct {
	Kind  WebRanking `json:"kind"`
	Limit int        `json:"limit,omitempty"` // default 10, max 100
}

// WebRequest: filter (project, [from_ms, to_ms), tz, environment, where on
// the common filter model: event properties such as path / referrer_domain /
// device, columns such as country), the series interval (hour | day,
// default day) and the rankings wanted (empty = all, limit 10 each).
type WebRequest struct {
	Filter   Filter   `json:"filter"`
	Interval Interval `json:"interval,omitempty"`
	Top      []WebTop `json:"top,omitempty"`
}

// WebSummary is one period's headline numbers.
type WebSummary struct {
	Pageviews  int64   `json:"pageviews"`    // $pageview events
	Events     int64   `json:"events"`       // custom events (not $pageview)
	Visitors   int64   `json:"visitors"`     // distinct distinct_id
	Visits     int64   `json:"visits"`       // distinct session_id
	Bounces    int64   `json:"bounces"`      // visits with exactly one $pageview
	BounceRate float64 `json:"bounce_rate"`  // bounces / visits; 0 without visits
	AvgVisitMs int64   `json:"avg_visit_ms"` // mean of (last − first event time) per visit
}

// WebRow is one ranking entry. Events is set for the events ranking (and is
// what it is ordered by); the others order by visitors (pages: pageviews).
type WebRow struct {
	Value     string `json:"value"`
	Pageviews int64  `json:"pageviews"`
	Visitors  int64  `json:"visitors"`
	Events    int64  `json:"events,omitempty"`
}

// WebRankingResult is one ranking, in the order of WebRequest.Top.
type WebRankingResult struct {
	Kind WebRanking `json:"kind"`
	Rows []WebRow   `json:"rows"`
}

// WebResponse: the summary for the range and for the period of the same
// length right before it (previous_from_ms … from_ms), the pageview /
// visitor series and the rankings.
type WebResponse struct {
	Summary        WebSummary         `json:"summary"`
	Previous       WebSummary         `json:"previous"`
	PreviousFromMs int64              `json:"previous_from_ms"`
	Interval       Interval           `json:"interval"`
	BucketsMs      []int64            `json:"buckets_ms"`             // bucket starts, UTC ms, cut in tz
	Pageviews      []int64            `json:"pageviews"`              // parallel to buckets_ms
	Visitors       []int64            `json:"visitors"`               // parallel to buckets_ms; distinct within the bucket
	Visits         []int64            `json:"visits,omitempty"`       // parallel to buckets_ms; distinct visits in the bucket
	BounceRate     []float64          `json:"bounce_rate,omitempty"`  // parallel to buckets_ms; bounces / visits (0 when visits = 0)
	AvgVisitMs     []int64            `json:"avg_visit_ms,omitempty"` // parallel to buckets_ms; mean visit duration ms (0 when visits = 0)
	Rankings       []WebRankingResult `json:"rankings"`
}
