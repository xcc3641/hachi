package api

// --- projects: GET/POST /v1/projects, GET/PATCH /v1/projects/{project} ---

// ProjectSettings are the per-project knobs (architecture §7).
type ProjectSettings struct {
	GeoEnabled         bool     `json:"geo_enabled"`            // store country from CF-IPCountry
	EventRetentionDays int      `json:"event_retention_days"`   // analytics, default 760 (25 months)
	CrashRetentionDays int      `json:"crash_retention_days"`   // crash events, default 90
	ScrubFields        []string `json:"scrub_fields,omitempty"` // extra keys blanked in crash payloads
}

type Project struct {
	ID            int64           `json:"id"`
	Slug          string          `json:"slug"`
	Name          string          `json:"name"`
	ShortPrefix   string          `json:"short_prefix"`   // CLIPAPP
	SentryProject string          `json:"sentry_project"` // DSN path segment (UUID)
	DSNPublicKey  string          `json:"dsn_public_key,omitempty"`
	DSN           string          `json:"dsn,omitempty"` // https://<key>@<host>/<sentry_project>
	Disabled      bool            `json:"disabled,omitempty"`
	CreatedMs     int64           `json:"created_ms"`
	Settings      ProjectSettings `json:"settings"`
	// Sources are where the project's data comes from, in api.Sources
	// order (D33); old servers leave it out, which means the App only.
	Sources []Source `json:"sources,omitempty"`
	// Variants are the App's store listings (D34), from settings.variants;
	// empty for a project with one App.
	Variants []Variant `json:"variants,omitempty"`
	// Icon is the version of the project's icon (a hash of its bytes),
	// empty when it has none. GET /v1/projects/{project}/icon?v=<Icon>
	// serves it; added with the console refresh.
	Icon string `json:"icon,omitempty"`
}

// MaxProjectIconBytes bounds a stored project icon: a 128 px PNG, or an
// SVG as given.
const MaxProjectIconBytes = 64 << 10

type ProjectListResponse struct {
	Projects []Project `json:"projects"`
}

// ProjectCreate is the body of POST /v1/projects. Empty SentryProject makes
// the server generate a UUIDv4; nil Settings takes the defaults.
type ProjectCreate struct {
	Slug          string           `json:"slug"`
	Name          string           `json:"name"`
	ShortPrefix   string           `json:"short_prefix"`
	SentryProject string           `json:"sentry_project,omitempty"`
	Settings      *ProjectSettings `json:"settings,omitempty"`
	Sources       []Source         `json:"sources,omitempty"` // default: the App only (D33)
}

// ProjectPatch is the body of PATCH /v1/projects/{project}. Only non-nil
// fields change. Slug, short prefix and sentry project never change.
type ProjectPatch struct {
	Name               *string   `json:"name,omitempty"`
	Disabled           *bool     `json:"disabled,omitempty"`
	GeoEnabled         *bool     `json:"geo_enabled,omitempty"`
	Sources            *[]Source `json:"sources,omitempty"` // D33
	EventRetentionDays *int      `json:"event_retention_days,omitempty"`
	CrashRetentionDays *int      `json:"crash_retention_days,omitempty"`
	ScrubFields        *[]string `json:"scrub_fields,omitempty"`
}

// --- ingest keys: GET/POST /v1/keys, PATCH /v1/keys/{id} ---

type IngestKey struct {
	ID         int64  `json:"id"`
	Project    string `json:"project"`
	Key        string `json:"key"`               // hk_pub_…; public, shown in full
	Kind       string `json:"kind,omitempty"`    // KeyKind*; added with sources (D33)
	Source     Source `json:"source,omitempty"`  // SourceOfKey(Kind)
	Variant    string `json:"variant,omitempty"` // App variant of what it ingests (D34)
	Name       string `json:"name"`
	Disabled   bool   `json:"disabled,omitempty"`
	CreatedMs  int64  `json:"created_ms"`
	LastUsedMs int64  `json:"last_used_ms,omitempty"`
}

type KeyListRequest struct {
	Project string `json:"project,omitempty"`
	// Kind: empty = analytics keys only (as before D33); "all" = every kind
	// (the DSN key, analytics keys, website ids); or one KeyKind*.
	Kind string `json:"kind,omitempty"`
}

type KeyListResponse struct {
	Keys []IngestKey `json:"keys"`
}

type KeyCreate struct {
	Project string `json:"project"`
	Name    string `json:"name"`
}

type KeyPatch struct {
	Name     *string `json:"name,omitempty"`
	Disabled *bool   `json:"disabled,omitempty"`
}

// --- roles and tokens ---

// TokenKind is the kind of a bearer credential.
type TokenKind string

const (
	TokenUpload TokenKind = "upload" // hk_up_… / tindra_…: /api/0/ only
	TokenCLI    TokenKind = "cli"    // hk_cli_…
	TokenDevice TokenKind = "device" // hk_dev_…: console, issued by pairing
)

// Token is an upload or CLI token. The secret is never returned after
// creation; Prefix helps tell tokens apart.
type Token struct {
	ID         int64     `json:"id"`
	Kind       TokenKind `json:"kind"` // upload | cli
	Name       string    `json:"name"`
	Prefix     string    `json:"prefix"`             // first 12 chars, e.g. hk_cli_3f9a2
	Role       Role      `json:"role,omitempty"`     // cli only; upload tokens have no role
	Projects   []string  `json:"projects,omitempty"` // scope; empty = all projects
	CreatedMs  int64     `json:"created_ms"`
	LastUsedMs int64     `json:"last_used_ms,omitempty"`
	ExpiresMs  int64     `json:"expires_ms,omitempty"`
	RevokedMs  int64     `json:"revoked_ms,omitempty"`
}

type TokenListResponse struct {
	Tokens []Token `json:"tokens"`
}

// TokenCreate is the body of POST /v1/tokens. Upload tokens need exactly
// one project.
type TokenCreate struct {
	Kind      TokenKind `json:"kind"`
	Name      string    `json:"name"`
	Role      Role      `json:"role,omitempty"`
	Projects  []string  `json:"projects,omitempty"`
	ExpiresMs int64     `json:"expires_ms,omitempty"`
}

// TokenCreated is the 201 body of POST /v1/tokens: the only time Secret is
// shown.
type TokenCreated struct {
	Token  Token  `json:"token"`
	Secret string `json:"secret"`
}

// --- devices: GET /v1/devices, PATCH/DELETE /v1/devices/{id} ---

type Device struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Role       Role     `json:"role"`
	Projects   []string `json:"projects,omitempty"`
	CreatedMs  int64    `json:"created_ms"`
	LastUsedMs int64    `json:"last_used_ms,omitempty"`
	RevokedMs  int64    `json:"revoked_ms,omitempty"`
	Current    bool     `json:"current,omitempty"` // the device making this request
}

type DeviceListResponse struct {
	Devices []Device `json:"devices"`
}

type DevicePatch struct {
	Name string `json:"name"`
}

// --- pairing ---

// PairCodeCreate is the body of POST /v1/pair-codes.
type PairCodeCreate struct {
	Role       Role     `json:"role"`
	DeviceName string   `json:"device_name,omitempty"` // suggested name, the console may override
	Projects   []string `json:"projects,omitempty"`
}

// PairCode is the 201 body of POST /v1/pair-codes; Code is shown once.
type PairCode struct {
	Code      string   `json:"code"` // 8 chars, no look-alikes
	Role      Role     `json:"role"`
	Projects  []string `json:"projects,omitempty"`
	ExpiresMs int64    `json:"expires_ms"`
}

// PairRequest is the body of POST /v1/console/pair (no Authorization).
type PairRequest struct {
	Code       string `json:"code"`
	DeviceName string `json:"device_name"`
}

// PairResponse: Token (hk_dev_…) is returned only here.
type PairResponse struct {
	Token  string     `json:"token"`
	Device Device     `json:"device"`
	Server ServerInfo `json:"server"`
}

// --- me and server ---

// Me is the identity behind the request's token.
type Me struct {
	Kind     TokenKind `json:"kind"` // device | cli
	ID       int64     `json:"id"`
	Name     string    `json:"name"`
	Role     Role      `json:"role"`
	Projects []string  `json:"projects,omitempty"` // empty = all
}

type ServerInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	TimeMs  int64  `json:"time_ms"` // server clock, for skew display
	TZ      string `json:"tz"`      // default tz of queries
}

// --- alert rules: GET/POST /v1/alert-rules, PATCH/DELETE /v1/alert-rules/{id} ---

type AlertTrigger string

const (
	TriggerNewIssue       AlertTrigger = "new_issue"
	TriggerRegressed      AlertTrigger = "regressed"
	TriggerNewOrRegressed AlertTrigger = "new_or_regressed"
	TriggerSpike          AlertTrigger = "spike" // ≥ spike_threshold events of one issue within spike_window_ms
)

// WebhookFormat is the payload shape sent to WebhookURL.
type WebhookFormat string

const (
	WebhookJSON    WebhookFormat = "json"    // hachi's generic JSON payload
	WebhookDiscord WebhookFormat = "discord" // Discord webhook embed
)

type AlertRule struct {
	ID             int64         `json:"id"`
	Name           string        `json:"name"`
	Enabled        bool          `json:"enabled"`
	Trigger        AlertTrigger  `json:"trigger"`
	Projects       []string      `json:"projects,omitempty"`     // empty = all projects
	MinLevel       Level         `json:"min_level,omitempty"`    // this level or more severe
	Environments   []string      `json:"environments,omitempty"` // empty = all
	SpikeThreshold int64         `json:"spike_threshold,omitempty"`
	SpikeWindowMs  int64         `json:"spike_window_ms,omitempty"`
	CooldownMs     int64         `json:"cooldown_ms"`
	WebhookURL     string        `json:"webhook_url"`
	Format         WebhookFormat `json:"format"`
	CreatedMs      int64         `json:"created_ms"`
	LastFiredMs    int64         `json:"last_fired_ms,omitempty"`
}

type AlertRuleListResponse struct {
	Rules []AlertRule `json:"rules"`
}

// AlertRuleCreate is the body of POST /v1/alert-rules.
type AlertRuleCreate struct {
	Name           string        `json:"name"`
	Enabled        bool          `json:"enabled"`
	Trigger        AlertTrigger  `json:"trigger"`
	Projects       []string      `json:"projects,omitempty"`
	MinLevel       Level         `json:"min_level,omitempty"`
	Environments   []string      `json:"environments,omitempty"`
	SpikeThreshold int64         `json:"spike_threshold,omitempty"`
	SpikeWindowMs  int64         `json:"spike_window_ms,omitempty"`
	CooldownMs     int64         `json:"cooldown_ms,omitempty"` // default 300 000 (5 min)
	WebhookURL     string        `json:"webhook_url"`
	Format         WebhookFormat `json:"format,omitempty"` // default json
}

// AlertRulePatch is the body of PATCH /v1/alert-rules/{id}; nil = unchanged.
type AlertRulePatch struct {
	Name           *string        `json:"name,omitempty"`
	Enabled        *bool          `json:"enabled,omitempty"`
	Trigger        *AlertTrigger  `json:"trigger,omitempty"`
	Projects       *[]string      `json:"projects,omitempty"`
	MinLevel       *Level         `json:"min_level,omitempty"`
	Environments   *[]string      `json:"environments,omitempty"`
	SpikeThreshold *int64         `json:"spike_threshold,omitempty"`
	SpikeWindowMs  *int64         `json:"spike_window_ms,omitempty"`
	CooldownMs     *int64         `json:"cooldown_ms,omitempty"`
	WebhookURL     *string        `json:"webhook_url,omitempty"`
	Format         *WebhookFormat `json:"format,omitempty"`
}

// --- ingest stats: GET /v1/stats/ingest ---

type IngestStatsRequest struct {
	Project string `json:"project,omitempty"`  // empty = all
	SinceMs int64  `json:"since_ms,omitempty"` // default now − 24 h
}

type SpoolStats struct {
	Topic           string `json:"topic"` // analytics | sentry
	BacklogBytes    int64  `json:"backlog_bytes"`
	Segments        int    `json:"segments"`
	OldestPendingMs int64  `json:"oldest_pending_ms,omitempty"` // receive time of the oldest unconsumed record
	CapacityBytes   int64  `json:"capacity_bytes"`
	// Added in M1-2, optional.
	Full      bool                 `json:"full,omitempty"`      // refusing appends (503 spool_full)
	Consumers []SpoolConsumerStats `json:"consumers,omitempty"` // one per declared consumer
}

// SpoolConsumerStats is one consumer's position in a queue (M1-2).
type SpoolConsumerStats struct {
	Name            string `json:"name"`                        // events | people | crash
	Backlog         int64  `json:"backlog"`                     // records not yet committed
	BacklogBytes    int64  `json:"backlog_bytes"`               //
	OldestPendingMs int64  `json:"oldest_pending_ms,omitempty"` // receive time of its oldest uncommitted record
}

// IngestCounter is one ingest_counters row: (project, UTC day, kind, reason).
type IngestCounter struct {
	Project string `json:"project"` // slug
	Day     string `json:"day"`     // YYYY-MM-DD, UTC
	Kind    string `json:"kind"`    // rejected | sdk_dropped | sentry_item_dropped
	Reason  string `json:"reason"`  // open enum per kind
	N       int64  `json:"n"`
}

// EventsConsumerStats is the events consumer since process start (M1-2).
type EventsConsumerStats struct {
	Written         int64 `json:"written"`                     // rows inserted (replays count again)
	Failures        int64 `json:"failures"`                    // failed insert attempts
	Skipped         int64 `json:"skipped"`                     // undecodable queue records
	Dropped         int64 `json:"dropped"`                     // rows ClickHouse rejected alone (poison)
	LastSuccessMs   int64 `json:"last_success_ms,omitempty"`   // last checkpoint advance
	Retrying        bool  `json:"retrying,omitempty"`          // current batch is being retried
	Backlog         int64 `json:"backlog"`                     // = spool analytics consumer events
	OldestPendingMs int64 `json:"oldest_pending_ms,omitempty"` //
}

// IngestStats counts since SinceMs. Map keys are open enums: RejectReason,
// SDK drop reasons, Sentry item types.
type IngestStats struct {
	SinceMs            int64            `json:"since_ms"`
	Spool              []SpoolStats     `json:"spool"`
	BatchAccepted      int64            `json:"batch_accepted"`
	BatchRejected      map[string]int64 `json:"batch_rejected,omitempty"`       // reject reason → records
	BatchRefused       map[string]int64 `json:"batch_refused,omitempty"`        // error code → whole batches (413, 429, 503…)
	SDKDropped         map[string]int64 `json:"sdk_dropped,omitempty"`          // from sdk_stats records
	SentryEvents       int64            `json:"sentry_events"`                  // event items accepted
	SentryAttachments  int64            `json:"sentry_attachments"`             // attachment items accepted
	SentryItemsDropped map[string]int64 `json:"sentry_items_dropped,omitempty"` // item type → count (D2)
	// Added in M1-2, optional.
	Counters       []IngestCounter      `json:"counters,omitempty"`        // the rows the maps above sum up
	EventsConsumer *EventsConsumerStats `json:"events_consumer,omitempty"` // nil when the consumer is not running
	// Added in M6, optional.
	CrashPipeline *CrashPipelineStats `json:"crash_pipeline,omitempty"` // nil when the crash consumer is not running
}

// CrashPipelineStats is the crash consumer since process start (M3-4).
type CrashPipelineStats struct {
	Processed          int64 `json:"processed"`                   // events newly stored
	Duplicates         int64 `json:"duplicates"`                  // events already stored (replays, SDK resends)
	NewIssues          int64 `json:"new_issues"`                  //
	Regressions        int64 `json:"regressions"`                 //
	Poison             int64 `json:"poison"`                      // records / events skipped as undecodable or rejected
	Attachments        int64 `json:"attachments"`                 // attachments stored (a replay stores again)
	AttachmentsDropped int64 `json:"attachments_dropped"`         // over the size / count limit, or failed to store
	Failures           int64 `json:"failures"`                    // transient failures (each retry counts)
	LastSuccessMs      int64 `json:"last_success_ms,omitempty"`   // last checkpoint advance
	Retrying           bool  `json:"retrying,omitempty"`          // current record is being retried
	Backlog            int64 `json:"backlog"`                     // = spool sentry consumer crash
	OldestPendingMs    int64 `json:"oldest_pending_ms,omitempty"` //
}
