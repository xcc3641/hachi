package alert

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Alert is everything a message shows. The formatters are pure functions of
// it (golden tests in format_test.go).
type Alert struct {
	Kind    Kind
	RuleID  int64
	Rule    string // rule name
	FiredAt time.Time
	Project Project
	Issue   Issue
	Event   Event
	Spike   *Spike // only for KindSpike
	// DeepLink is hachi://issue/<short id>.
	DeepLink string
}

// Project is the project an alert is about.
type Project struct {
	ID      int64
	Slug    string
	Name    string
	IconURL string // projects.settings.icon_url (Discord author icon)
}

// Issue is the issue after the triggering event was applied.
type Issue struct {
	ID           int64
	ShortID      string
	Title        string
	Culprit      string
	Level        string
	Count        int64
	UserCount    int64
	FirstRelease string
	LastRelease  string
	FirstSeen    time.Time
	LastSeen     time.Time
}

// Event is the triggering event (for a spike: the newest in the window).
type Event struct {
	EventID     string
	TS          time.Time
	Release     string
	Environment string
	Platform    string // Sentry platform (other / cocoa / java / native)
	OS          string // contexts.os.name
	OSVersion   string
	SDKName     string
	TopFrame    string // "function (file:line)"
	LateEvent   bool   // happened before the issue was resolved (D21)
}

// Spike is the window that tripped a spike rule.
type Spike struct {
	Count     int64
	Threshold int64
	Window    time.Duration
}

// JSONPayload is the "json" format's body. Every key is always present so
// a receiver (the T3 webhook router) can parse it with fixed fields; spike
// is null unless type is spike.
type JSONPayload struct {
	Type     Kind        `json:"type"`
	Rule     JSONRule    `json:"rule"`
	FiredMs  int64       `json:"fired_ms"`
	Project  JSONProject `json:"project"`
	Issue    JSONIssue   `json:"issue"`
	Event    JSONEvent   `json:"event"`
	Spike    *JSONSpike  `json:"spike"`
	DeepLink string      `json:"deep_link"`
	Text     string      `json:"text"`
}

type JSONRule struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type JSONProject struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type JSONIssue struct {
	ID           int64  `json:"id"`
	ShortID      string `json:"short_id"`
	Title        string `json:"title"`
	Culprit      string `json:"culprit"`
	Level        string `json:"level"`
	Count        int64  `json:"count"`
	UserCount    int64  `json:"user_count"`
	FirstRelease string `json:"first_release"`
	LastRelease  string `json:"last_release"`
	FirstSeenMs  int64  `json:"first_seen_ms"`
	LastSeenMs   int64  `json:"last_seen_ms"`
}

type JSONEvent struct {
	EventID     string `json:"event_id"`
	TSMs        int64  `json:"ts_ms"`
	Release     string `json:"release"`
	Environment string `json:"environment"`
	Platform    string `json:"platform"`
	OS          string `json:"os"`
	TopFrame    string `json:"top_frame"`
	LateEvent   bool   `json:"late_event"`
}

type JSONSpike struct {
	Count     int64 `json:"count"`
	Threshold int64 `json:"threshold"`
	WindowMs  int64 `json:"window_ms"`
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// BuildJSON is the "json" format.
func BuildJSON(a Alert) JSONPayload {
	p := JSONPayload{
		Type:    a.Kind,
		Rule:    JSONRule{ID: a.RuleID, Name: a.Rule},
		FiredMs: ms(a.FiredAt),
		Project: JSONProject{ID: a.Project.ID, Slug: a.Project.Slug, Name: projectName(a.Project)},
		Issue: JSONIssue{
			ID: a.Issue.ID, ShortID: a.Issue.ShortID, Title: a.Issue.Title, Culprit: a.Issue.Culprit,
			Level: a.Issue.Level, Count: a.Issue.Count, UserCount: a.Issue.UserCount,
			FirstRelease: a.Issue.FirstRelease, LastRelease: a.Issue.LastRelease,
			FirstSeenMs: ms(a.Issue.FirstSeen), LastSeenMs: ms(a.Issue.LastSeen),
		},
		Event: JSONEvent{
			EventID: a.Event.EventID, TSMs: ms(a.Event.TS), Release: a.Event.Release,
			Environment: a.Event.Environment, Platform: a.Event.Platform, OS: osLabel(a.Event),
			TopFrame: a.Event.TopFrame, LateEvent: a.Event.LateEvent,
		},
		DeepLink: a.DeepLink,
		Text:     Text(a),
	}
	if a.Spike != nil {
		p.Spike = &JSONSpike{Count: a.Spike.Count, Threshold: a.Spike.Threshold, WindowMs: a.Spike.Window.Milliseconds()}
	}
	return p
}

// EncodeJSON is the request body of the "json" format.
func EncodeJSON(a Alert) ([]byte, error) { return json.Marshal(BuildJSON(a)) }

// kindLabel is the human name of a kind.
func kindLabel(k Kind) string {
	switch k {
	case KindNewIssue:
		return "New issue"
	case KindRegressed:
		return "Regression"
	case KindSpike:
		return "Spike"
	case KindTest:
		return "Test alert"
	}
	return string(k)
}

func projectName(p Project) string {
	if s := strings.TrimSpace(p.Name); s != "" {
		return s
	}
	return p.Slug
}

func osLabel(e Event) string {
	name := strings.TrimSpace(e.OS)
	if name == "" {
		return ""
	}
	if v := strings.TrimSpace(e.OSVersion); v != "" {
		return name + " " + v
	}
	return name
}

// ReleaseVersion drops the package prefix: "com.x.app@0.9.2+9" → "0.9.2+9".
func ReleaseVersion(release string) string {
	release = strings.TrimSpace(release)
	if i := strings.LastIndexByte(release, '@'); i >= 0 && i < len(release)-1 {
		return release[i+1:]
	}
	return release
}

// eventRelease is the version a message shows: the event's, else the
// issue's last.
func eventRelease(a Alert) string {
	if r := ReleaseVersion(a.Event.Release); r != "" {
		return r
	}
	return ReleaseVersion(a.Issue.LastRelease)
}

// ServerDeepLink names the server in a deep link: hachi://issue/X becomes
// hachi://issue/X?server=https://<publicHost>. Without a host, or for a
// link that has a query already, it is unchanged.
func ServerDeepLink(link, publicHost string) string {
	h := strings.TrimSuffix(strings.TrimSpace(publicHost), "/")
	if link == "" || h == "" || strings.Contains(link, "?") {
		return link
	}
	if !strings.Contains(h, "://") {
		h = "https://" + h
	}
	return link + "?server=" + h
}

// LateEventNote is the line that marks a regression by a late event (D21).
const LateEventNote = "Late event: it happened before the issue was resolved (offline SDK sending late)"

// maxTextTitle caps the title inside text; the whole issue title is in issue.title.
const maxTextTitle = 200

// Text is the plain-text summary: enough on a phone lock screen without
// opening anything — title, counts, version, top frame, link.
//
//	[ClipApp] New issue CLIPAPP-26: StateError: Bad state
//	12 events · 4 users · error · 0.9.2+9 · production · iOS 18.4
//	at PaymentValidator.validateAmount (lib/main.dart:11)
//	hachi://issue/CLIPAPP-26
func Text(a Alert) string {
	var b strings.Builder
	title := strings.TrimSpace(a.Issue.Title)
	if title == "" {
		title = "Untitled issue"
	}
	head := kindLabel(a.Kind)
	if a.Issue.ShortID != "" {
		head += " " + a.Issue.ShortID
	}
	fmt.Fprintf(&b, "[%s] %s: %s\n", projectName(a.Project), head, truncateRunes(oneLine(title), maxTextTitle))
	if a.Spike != nil {
		fmt.Fprintf(&b, "%d events in %s (threshold %d)\n", a.Spike.Count, windowLabel(a.Spike.Window), a.Spike.Threshold)
	}
	parts := []string{plural(a.Issue.Count, "event"), plural(a.Issue.UserCount, "user")}
	if a.Issue.Level != "" {
		parts = append(parts, a.Issue.Level)
	}
	if r := eventRelease(a); r != "" {
		parts = append(parts, r)
	} else {
		parts = append(parts, "no release")
	}
	if a.Event.Environment != "" {
		parts = append(parts, a.Event.Environment)
	}
	if o := osLabel(a.Event); o != "" {
		parts = append(parts, o)
	}
	b.WriteString(strings.Join(parts, " · ") + "\n")
	switch {
	case a.Event.TopFrame != "":
		b.WriteString("at " + oneLine(a.Event.TopFrame) + "\n")
	case a.Issue.Culprit != "":
		b.WriteString("in " + oneLine(a.Issue.Culprit) + "\n")
	}
	if a.Event.LateEvent {
		b.WriteString(LateEventNote + "\n")
	}
	b.WriteString(a.DeepLink)
	return b.String()
}

func plural(n int64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func windowLabel(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%dmin", d/time.Minute)
	default:
		return fmt.Sprintf("%ds", int64(d/time.Second))
	}
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string([]rune(s)[:max-1]) + "…"
}
