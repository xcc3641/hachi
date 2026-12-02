package api

import (
	"net/http"
	"net/url"
	"strings"
)

// Role is the permission level of a device or CLI token.
type Role string

const (
	RoleViewer Role = "viewer" // read only
	RoleMember Role = "member" // read + change issue status
	RoleAdmin  Role = "admin"  // everything
)

func (r Role) rank() int {
	switch r {
	case RoleViewer:
		return 1
	case RoleMember:
		return 2
	case RoleAdmin:
		return 3
	}
	return 0
}

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r.rank() > 0 }

// Allows reports whether a holder of r may call an endpoint needing min.
// Unknown roles allow nothing.
func (r Role) Allows(min Role) bool { return r.rank() > 0 && r.rank() >= min.rank() }

// AuthKind is the credential an endpoint takes.
type AuthKind string

const (
	AuthNone      AuthKind = "none"
	AuthIngestKey AuthKind = "ingest_key"   // Authorization: Bearer hk_pub_…
	AuthDSN       AuthKind = "dsn_key"      // X-Sentry-Auth sentry_key=… or ?sentry_key=
	AuthUpload    AuthKind = "upload_token" // Authorization: Bearer hk_up_… / tindra_…
	AuthPairCode  AuthKind = "pair_code"    // code in the body
	AuthToken     AuthKind = "token"        // Authorization: Bearer hk_dev_… / hk_cli_…, checked against MinRole
	// Added in M7: an Umami website id in the body (payload.website).
	AuthWebsiteID AuthKind = "website_id"
)

// Paths, as Go 1.22 ServeMux patterns. The server registers Route.Pattern();
// clients call Expand. "{$}" pins a trailing-slash path to an exact match.
const (
	PathHealthz = "/healthz"
	PathReadyz  = "/readyz"

	PathBatch = "/v1/batch"

	PathQueryTrends    = "/v1/query/trends"
	PathQueryFunnel    = "/v1/query/funnel"
	PathQueryRetention = "/v1/query/retention"
	PathQueryEvents    = "/v1/query/events"
	PathQueryPersons   = "/v1/query/persons"
	PathQuerySQL       = "/v1/query/sql"
	PathQueryCrashFree = "/v1/query/crash-free"
	PathQueryWeb       = "/v1/query/web" // added in M7
	PathHomeSummary    = "/v1/home/summary"
	PathPerson         = "/v1/persons/{id}"
	PathPersonTimeline = "/v1/persons/{id}/timeline"
	PathMetaEventNames = "/v1/meta/event-names"
	PathMetaPropKeys   = "/v1/meta/property-keys"

	PathIssues      = "/v1/issues"
	PathIssue       = "/v1/issues/{ref}" // numeric id or short ID
	PathIssueEvents = "/v1/issues/{ref}/events"
	PathIssueTags   = "/v1/issues/{ref}/tags" // added at the crashlite cutover
	PathCrashEvent  = "/v1/events/{event_id}"
	PathAttachment  = "/v1/attachments/{id}"

	PathReleases   = "/v1/releases"
	PathDebugFiles = "/v1/debug-files"

	PathProjects = "/v1/projects"
	PathProject  = "/v1/projects/{project}" // slug or numeric id
	// Added with the console refresh: the project's icon, raw bytes.
	PathProjectIcon = "/v1/projects/{project}/icon"
	PathKeys        = "/v1/keys"
	PathKey         = "/v1/keys/{id}"
	PathTokens      = "/v1/tokens"
	PathToken       = "/v1/tokens/{id}"
	PathDevices     = "/v1/devices"
	PathDevice      = "/v1/devices/{id}"
	PathPairCodes   = "/v1/pair-codes"
	PathPair        = "/v1/console/pair"
	PathMe          = "/v1/me"
	PathAlertRules  = "/v1/alert-rules"
	PathAlertRule   = "/v1/alert-rules/{id}"
	PathStatsIngest = "/v1/stats/ingest"
	PathServer      = "/v1/server"
	// Added in M6: self-monitoring test route, registered only when
	// HACHI_ENV != production; it always panics (500 internal).
	PathDebugPanic = "/v1/debug/panic"

	// Sentry compatibility (protocol is Sentry's; see docs/wire.md).
	PathSentryEnvelope    = "/api/{project}/envelope/{$}"
	PathSentryStore       = "/api/{project}/store/{$}"
	PathSentryRoot        = "/api/0/{$}"
	PathSentryChunkUpload = "/api/0/organizations/{org}/chunk-upload/{$}"
	PathSentryDifAssemble = "/api/0/projects/{org}/{project}/files/difs/assemble/{$}"
	PathSentryOrgReleases = "/api/0/organizations/{org}/releases/{$}"
	PathSentryReleases    = "/api/0/projects/{org}/{project}/releases/{$}"
	PathSentryRelease     = "/api/0/projects/{org}/{project}/releases/{version}/{$}"

	// Added in M7: Umami compatibility (protocol is Umami's tracker's; see
	// docs/wire.md §12). The tracker script is served at the site root.
	PathWebSend   = "/api/send"
	PathWebScript = "/script.js"
)

// Route is one endpoint: method, path, credential, minimum role. MinRole is
// set only for AuthToken; device and CLI tokens are also limited to their
// project scope.
type Route struct {
	Method  string
	Path    string
	Auth    AuthKind
	MinRole Role
}

// Pattern is the ServeMux pattern "METHOD /path".
func (r Route) Pattern() string { return r.Method + " " + r.Path }

const (
	mGet    = http.MethodGet
	mPost   = http.MethodPost
	mPut    = http.MethodPut
	mPatch  = http.MethodPatch
	mDelete = http.MethodDelete
	mOpts   = http.MethodOptions
)

// Routes is the full endpoint table. It is the single source for the auth
// middleware (M1-5), route registration and the role table in docs/wire.md.
var Routes = []Route{
	{mGet, PathHealthz, AuthNone, ""},
	{mGet, PathReadyz, AuthNone, ""},

	{mPost, PathBatch, AuthIngestKey, ""},

	{mPost, PathQueryTrends, AuthToken, RoleViewer},
	{mPost, PathQueryFunnel, AuthToken, RoleViewer},
	{mPost, PathQueryRetention, AuthToken, RoleViewer},
	{mPost, PathQueryEvents, AuthToken, RoleViewer},
	{mPost, PathQueryPersons, AuthToken, RoleViewer},
	{mPost, PathQuerySQL, AuthToken, RoleAdmin},
	{mPost, PathQueryCrashFree, AuthToken, RoleViewer},
	{mPost, PathQueryWeb, AuthToken, RoleViewer},
	{mGet, PathHomeSummary, AuthToken, RoleViewer},
	{mGet, PathPerson, AuthToken, RoleViewer},
	{mGet, PathPersonTimeline, AuthToken, RoleViewer},
	{mGet, PathMetaEventNames, AuthToken, RoleViewer},
	{mGet, PathMetaPropKeys, AuthToken, RoleViewer},

	{mGet, PathIssues, AuthToken, RoleViewer},
	{mGet, PathIssue, AuthToken, RoleViewer},
	{mPatch, PathIssue, AuthToken, RoleMember},
	{mGet, PathIssueEvents, AuthToken, RoleViewer},
	{mGet, PathIssueTags, AuthToken, RoleViewer},
	{mGet, PathCrashEvent, AuthToken, RoleViewer},
	{mGet, PathAttachment, AuthToken, RoleViewer},

	{mGet, PathReleases, AuthToken, RoleViewer},
	{mGet, PathDebugFiles, AuthToken, RoleViewer},

	{mGet, PathProjects, AuthToken, RoleViewer},
	{mPost, PathProjects, AuthToken, RoleAdmin},
	{mGet, PathProject, AuthToken, RoleViewer},
	{mPatch, PathProject, AuthToken, RoleAdmin},
	{mGet, PathProjectIcon, AuthToken, RoleViewer},
	{mGet, PathKeys, AuthToken, RoleAdmin},
	{mPost, PathKeys, AuthToken, RoleAdmin},
	{mPatch, PathKey, AuthToken, RoleAdmin},
	{mGet, PathTokens, AuthToken, RoleAdmin},
	{mPost, PathTokens, AuthToken, RoleAdmin},
	{mDelete, PathToken, AuthToken, RoleAdmin},
	{mGet, PathDevices, AuthToken, RoleAdmin},
	{mPatch, PathDevice, AuthToken, RoleAdmin},
	{mDelete, PathDevice, AuthToken, RoleAdmin},
	{mPost, PathPairCodes, AuthToken, RoleAdmin},
	{mPost, PathPair, AuthPairCode, ""},
	{mGet, PathMe, AuthToken, RoleViewer},
	{mGet, PathAlertRules, AuthToken, RoleAdmin},
	{mPost, PathAlertRules, AuthToken, RoleAdmin},
	{mPatch, PathAlertRule, AuthToken, RoleAdmin},
	{mDelete, PathAlertRule, AuthToken, RoleAdmin},
	{mGet, PathStatsIngest, AuthToken, RoleViewer},
	{mGet, PathServer, AuthToken, RoleViewer},
	{mPost, PathDebugPanic, AuthToken, RoleAdmin},

	{mPost, PathSentryEnvelope, AuthDSN, ""},
	{mPost, PathSentryStore, AuthDSN, ""},
	{mGet, PathSentryRoot, AuthUpload, ""},
	{mGet, PathSentryChunkUpload, AuthUpload, ""},
	{mPost, PathSentryChunkUpload, AuthUpload, ""},
	{mPost, PathSentryDifAssemble, AuthUpload, ""},
	{mPost, PathSentryOrgReleases, AuthUpload, ""},
	{mPost, PathSentryReleases, AuthUpload, ""},
	{mPut, PathSentryRelease, AuthUpload, ""},

	{mPost, PathWebSend, AuthWebsiteID, ""},
	{mOpts, PathWebSend, AuthNone, ""}, // CORS preflight
	{mGet, PathWebScript, AuthNone, ""},
}

// LookupRoute finds the route with this exact method and path pattern.
func LookupRoute(method, path string) (Route, bool) {
	for _, r := range Routes {
		if r.Method == method && r.Path == path {
			return r, true
		}
	}
	return Route{}, false
}

// Expand fills the {name} wildcards of a path pattern in order with
// path-escaped args and drops "{$}". Missing args leave the wildcard as is,
// which the server answers with 404.
func Expand(pattern string, args ...string) string {
	pattern = strings.TrimSuffix(pattern, "{$}")
	var b strings.Builder
	for {
		i := strings.IndexByte(pattern, '{')
		if i < 0 {
			b.WriteString(pattern)
			return b.String()
		}
		j := strings.IndexByte(pattern[i:], '}')
		if j < 0 || len(args) == 0 {
			b.WriteString(pattern)
			return b.String()
		}
		b.WriteString(pattern[:i])
		b.WriteString(url.PathEscape(args[0]))
		args = args[1:]
		pattern = pattern[i+j+1:]
	}
}
