package api

// --- sources (D33) ---
//
// A project has one or more sources: where its data comes from. A source is
// not stored on events; it follows from the platform column (web events are
// platform = web, everything else is app) and, for keys, from the key kind
// (umami website ids are web, analytics keys and DSNs are app). Counts of
// people are per source: an App user and a Web visitor are never added up.

// Source names one source of a project.
type Source string

const (
	SourceApp Source = "app" // the App: SDK events, crashes (analytics keys, DSN)
	SourceWeb Source = "web" // the web site: /api/send and the Umami history (website id)
)

// Sources lists every source in display order.
var Sources = []Source{SourceApp, SourceWeb}

// Valid reports whether s is a known source.
func (s Source) Valid() bool { return s == SourceApp || s == SourceWeb }

// SourceOfPlatform is the source of an event with this platform column.
func SourceOfPlatform(platform string) Source {
	if platform == "web" {
		return SourceWeb
	}
	return SourceApp
}

// SourceOfKey is the source of an ingest key kind.
func SourceOfKey(kind string) Source {
	if kind == KeyKindUmami {
		return SourceWeb
	}
	return SourceApp
}

// Ingest key kinds (IngestKey.Kind).
const (
	KeyKindAnalytics = "analytics" // hk_pub_…, POST /v1/batch
	KeyKindSentry    = "sentry"    // DSN public key
	KeyKindUmami     = "umami"     // Umami website id, POST /api/send
)

// ColumnSource is a virtual column usable in filters and breakdowns:
// "app" or "web", derived from platform. Filter.Source is the same thing as
// a condition {column source eq …}.
const ColumnSource = "source"

// --- App variants (D34) ---

// Variant is one store listing of a project's App (NotePad 日文版 / 英文版):
// its events carry the key in the variant column, set from the ingest key
// (or, for crashes on a shared DSN, from the release's bundle id). People of
// different variants of one App are counted together, de-duplicated by
// distinct_id; Filter.Variant keeps one.
type Variant struct {
	Key     string   `json:"key"`               // "ja"; [a-z0-9_-]{1,32}
	Label   string   `json:"label,omitempty"`   // "日文版"
	Bundles []string `json:"bundles,omitempty"` // release bundle ids of its crashes
}

// ColumnVariant is the App variant column, usable in filters and breakdowns.
const ColumnVariant = "variant"

// ValidVariantKey reports whether k is a well-formed variant key.
func ValidVariantKey(k string) bool {
	if len(k) == 0 || len(k) > 32 {
		return false
	}
	for _, c := range k {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
