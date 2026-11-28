// Package alert sends crash alerts to webhooks (M3-7, requirements C9):
// rules (CRUD under /v1/alert-rules), matching, an in-memory queue with
// retries, cooldown recorded in alert_firings, spike scanning, and the two
// payload formats (hachi JSON and a Discord embed).
package alert

import (
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// Kind is what happened: one alert_firings.kind.
type Kind string

const (
	KindNewIssue  Kind = "new_issue"
	KindRegressed Kind = "regressed"
	KindSpike     Kind = "spike"
	KindTest      Kind = "test" // hachi admin alert test
)

// DefaultCooldown is cooldown_ms' default (wire.md §8.7).
const DefaultCooldown = 5 * time.Minute

// Rule is one alert_rules row.
type Rule struct {
	ID             int64
	Name           string
	Enabled        bool
	Trigger        api.AlertTrigger
	ProjectIDs     []int64 // nil = all projects
	MinLevel       api.Level
	Environments   []string // nil = all
	SpikeThreshold int64
	SpikeWindow    time.Duration
	Cooldown       time.Duration
	WebhookURL     string
	Format         api.WebhookFormat
	CreatedAt      time.Time
	LastFiredAt    time.Time // last sent firing; zero = never
}

// Handles reports whether the rule's trigger covers kind.
func (r Rule) Handles(k Kind) bool {
	switch r.Trigger {
	case api.TriggerNewIssue:
		return k == KindNewIssue
	case api.TriggerRegressed:
		return k == KindRegressed
	case api.TriggerNewOrRegressed:
		return k == KindNewIssue || k == KindRegressed
	case api.TriggerSpike:
		return k == KindSpike
	}
	return false
}

// Matches reports whether an alert of kind for (project, issue level, event
// environment) goes to this rule: enabled, trigger, project scope, level
// floor and environment list. Test alerts bypass everything but the rule.
func (r Rule) Matches(k Kind, projectID int64, level, env string) bool {
	if k == KindTest {
		return true
	}
	if !r.Enabled || !r.Handles(k) {
		return false
	}
	if r.ProjectIDs != nil && !slices.Contains(r.ProjectIDs, projectID) {
		return false
	}
	if r.MinLevel != "" && LevelRank(level) < LevelRank(string(r.MinLevel)) {
		return false
	}
	if r.Environments != nil && !slices.Contains(r.Environments, env) {
		return false
	}
	return true
}

// Match returns the rules an alert goes to, in rule order.
func Match(rules []Rule, k Kind, projectID int64, level, env string) []Rule {
	var out []Rule
	for _, r := range rules {
		if k != KindTest && r.Matches(k, projectID, level, env) {
			out = append(out, r)
		}
	}
	return out
}

// LevelRank orders levels: fatal 5 > error 4 > warning 3 > info 2 > debug 1.
// Unknown and empty levels count as error, as the pipeline stores them.
func LevelRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "fatal", "critical":
		return 5
	case "warning", "warn":
		return 3
	case "info":
		return 2
	case "debug":
		return 1
	default:
		return 4
	}
}

// ValidLevel reports whether l is one of the contract's levels.
func ValidLevel(l api.Level) bool {
	switch l {
	case api.LevelFatal, api.LevelError, api.LevelWarning, api.LevelInfo, api.LevelDebug:
		return true
	}
	return false
}

// CheckWebhookURL accepts https:// URLs with a host, and plain http:// only
// to loopback (127.0.0.1, ::1, localhost: tests and a receiver on the same
// host) or to a host in allowHTTP (HACHI_ALERT_ALLOW_HTTP_HOSTS, e.g.
// host.docker.internal for a hook on the Docker host).
func CheckWebhookURL(raw string, allowHTTP []string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("webhook_url must be an absolute https:// URL")
	}
	if u.User != nil {
		return fmt.Errorf("webhook_url must not carry user:password")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := strings.ToLower(u.Hostname())
		if h == "localhost" || slices.Contains(allowHTTP, h) {
			return nil
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return nil
		}
		return fmt.Errorf("webhook_url: plain http is only allowed to localhost / 127.0.0.1")
	}
	return fmt.Errorf("webhook_url must be an absolute https:// URL")
}

// MaskURL keeps scheme and host only: "https://discord.com/…". The path of a
// webhook URL is its secret.
func MaskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "…"
	}
	return u.Scheme + "://" + u.Host + "/…"
}

// URLHost is the host of a webhook URL for logs and audit details.
func URLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}
