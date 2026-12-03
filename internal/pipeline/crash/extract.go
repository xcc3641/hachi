package crash

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/sentryevent"
)

// SessionTag is the Sentry tag hachi_sentry puts the analytics session id in.
const SessionTag = "hachi.session_id"

// CountryTag is the tag the Sentry ingest sets from CF-IPCountry (D33).
const CountryTag = "country"

// VariantTag is the tag the Sentry ingest sets from the DSN key's App
// variant (D34).
const VariantTag = "hachi.variant"

// ExceptionEvent is the analytics event name of a crash (D26).
const ExceptionEvent = "$exception"

// Promoted are the crash_events columns lifted out of the payload.
type Promoted struct {
	Release     string
	Dist        string
	Environment string
	Platform    string // Sentry platform as sent: other, cocoa, java, native, …
	Level       string // default error
	DistinctID  string // user.id
	SessionID   string // tag hachi.session_id
	OS          string // contexts.os.name
	OSVersion   string // contexts.os.version
	DeviceModel string // contexts.device.model
	AppVersion  string // release version, else contexts.app.app_version
	Build       string // release build, else contexts.app.app_build
	SDKName     string
	SDKVersion  string
	Country     string // tag country, set at ingest from CF-IPCountry (D33)
	Variant     string // tag hachi.variant (the DSN key's), else by release bundle (D34)
}

// Promote reads the promoted columns of a (symbolicated) event.
func Promote(ev *sentryevent.Event) Promoted {
	p := Promoted{
		Release:     strings.TrimSpace(ev.Release),
		Dist:        ev.Dist,
		Environment: ev.Environment,
		Platform:    ev.Platform,
		Level:       NormalizeLevel(ev.Level),
	}
	if ev.User != nil {
		p.DistinctID = ev.User.UserID()
	}
	tags := ev.TagMap()
	p.SessionID = tags[SessionTag]
	p.Country = tags[CountryTag]
	p.Variant = tags[VariantTag]
	var app sentryevent.AppContext
	if ev.Contexts != nil {
		os := ev.Contexts.OS()
		p.OS, p.OSVersion = os.Name, os.Version
		p.DeviceModel = ev.Contexts.Device().Model
		app = ev.Contexts.App()
	}
	// D17: the release is what analytics joins on; contexts.app fills gaps.
	_, ver, build, ok := grouping.ParseRelease(p.Release)
	if !ok {
		ver, build = "", ""
	}
	p.AppVersion = firstNonEmpty(ver, app.AppVersion)
	p.Build = firstNonEmpty(build, app.AppBuild)
	if ev.SDK != nil {
		p.SDKName, p.SDKVersion = ev.SDK.Name, ev.SDK.Version
	}
	return p
}

// NormalizePlatform maps an event's contexts.os.name (preferred) and raw
// Sentry platform to a canonical lower-case platform name aligned with
// crashapi.PlatformMatches. Empty inputs return "".
func NormalizePlatform(osName, sentryPlatform string) string {
	if os := normalizePlatformToken(osName); os != "" {
		return os
	}
	return normalizePlatformToken(sentryPlatform)
}

func normalizePlatformToken(raw string) string {
	p := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
	switch p {
	case "":
		return ""
	case "ios", "iphoneos", "iphone os", "ipados", "ipad os":
		return "ios"
	case "android", "android os":
		return "android"
	case "macos", "mac os", "mac os x", "os x", "darwin":
		return "macos"
	case "web", "browser", "javascript":
		return "web"
	case "windows", "win", "win32", "windows nt":
		return "windows"
	case "linux", "gnu/linux":
		return "linux"
	default:
		return p
	}
}

// isFallbackIssuePlatform reports whether an issue's stored platform is empty
// or a non-OS Sentry runtime fallback that should be upgraded once an event
// arrives with a real contexts.os.name.
func isFallbackIssuePlatform(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", "other", "native", "cocoa", "java", "dart":
		return true
	default:
		return false
	}
}

// AnalyticsPlatform maps an event to the canonical platform used by
// issues.platform and $exception analytics records: normalized
// contexts.os.name, else the normalized Sentry platform.
func (p Promoted) AnalyticsPlatform() string {
	return NormalizePlatform(p.OS, p.Platform)
}

var levelRank = map[string]int{"debug": 1, "info": 2, "warning": 3, "error": 4, "fatal": 5}

// NormalizeLevel returns a Sentry level: lower case, "warn" → warning,
// "critical" → fatal, empty or unknown → error (Sentry's default).
func NormalizeLevel(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	switch l {
	case "warn":
		return "warning"
	case "critical":
		return "fatal"
	}
	if levelRank[l] == 0 {
		return "error"
	}
	return l
}

// MoreSevere returns the more severe of two levels (an issue keeps the worst
// level it has seen).
func MoreSevere(a, b string) string {
	if levelRank[NormalizeLevel(b)] > levelRank[NormalizeLevel(a)] {
		return NormalizeLevel(b)
	}
	return NormalizeLevel(a)
}

// Symbolication states of crash_events.symbolication.
const (
	SymOK      = "ok"
	SymPartial = "partial"
	SymMissing = "missing"
)

// SymbolicationState summarizes the frame states symbolicate left behind:
// every marked frame symbolicated → ok, none → missing, a mix → partial;
// "" when no frame needed symbolication (stored as NULL).
func SymbolicationState(ev *sentryevent.Event) string {
	var ok, missing int
	for _, st := range ev.AllStacktraces() {
		if st == nil {
			continue
		}
		for _, f := range st.Frames {
			switch f.Status() {
			case sentryevent.StatusSymbolicated:
				ok++
			case sentryevent.StatusMissing:
				missing++
			}
		}
	}
	switch {
	case missing == 0 && ok == 0:
		return ""
	case missing == 0:
		return SymOK
	case ok == 0:
		return SymMissing
	default:
		return SymPartial
	}
}

// Readable reports whether an event's frames are as good as they will get
// (all symbolicated, or nothing to symbolicate): its title may name the issue.
func Readable(sym string) bool { return sym == "" || sym == SymOK }

// MaxFuture is how far ahead of its receipt an event's timestamp may be.
const MaxFuture = 24 * time.Hour

// EventTime is the event's crash_events.ts: its own timestamp, or the receive
// time when it has none or the timestamp is outside [received − retention,
// received + MaxFuture] (a wrong device clock; the original stays in the
// payload). Both inputs come from the queue record, so a replay gets the same
// ts. retention <= 0 means no lower bound.
func EventTime(ev *sentryevent.Event, received time.Time, retention time.Duration) (ts time.Time, clamped bool) {
	t, ok := ev.Time()
	if !ok {
		return received.UTC(), false
	}
	if t.After(received.Add(MaxFuture)) || (retention > 0 && t.Before(received.Add(-retention))) {
		return received.UTC(), true
	}
	return t.UTC().Truncate(time.Microsecond), false
}

// TopFrame is the frame closest to the crash in app code: the last in-app
// frame with a function of the last exception (then earlier exceptions, then
// threads), else the last frame with a function. "function (file:line)".
func TopFrame(ev *sentryevent.Event) string {
	var stacks []*sentryevent.Stacktrace
	ex := ev.Exceptions()
	for i := len(ex) - 1; i >= 0; i-- {
		if ex[i] != nil && ex[i].Stacktrace != nil {
			stacks = append(stacks, ex[i].Stacktrace)
		}
	}
	for _, th := range ev.ThreadValues() {
		if th != nil && th.Stacktrace != nil && th.Crashed != nil && *th.Crashed {
			stacks = append(stacks, th.Stacktrace)
		}
	}
	if ev.Stacktrace != nil {
		stacks = append(stacks, ev.Stacktrace)
	}
	pick := func(inApp bool) string {
		for _, st := range stacks {
			for i := len(st.Frames) - 1; i >= 0; i-- {
				f := st.Frames[i]
				if f == nil || f.Function == "" || f.Function == "<redacted>" {
					continue
				}
				if inApp && (f.InApp == nil || !*f.InApp) {
					continue
				}
				return formatFrame(f)
			}
		}
		return ""
	}
	if s := pick(true); s != "" {
		return s
	}
	return pick(false)
}

func formatFrame(f *sentryevent.Frame) string {
	file := firstNonEmpty(f.Filename, f.Module, f.AbsPath)
	if file == "" {
		return f.Function
	}
	if line, ok := f.Line(); ok && line > 0 {
		return fmt.Sprintf("%s (%s:%d)", f.Function, file, line)
	}
	return fmt.Sprintf("%s (%s)", f.Function, file)
}

// primaryException is the exception that names the event (the last one).
func primaryException(ev *sentryevent.Event) *sentryevent.Exception {
	ex := ev.Exceptions()
	for i := len(ex) - 1; i >= 0; i-- {
		if ex[i] != nil {
			return ex[i]
		}
	}
	return nil
}

var exceptionNS = uuid.NewSHA1(uuid.NameSpaceURL, []byte("hachi:$exception"))

// ExceptionID is the analytics record id of a crash event: a UUID derived
// from the Sentry event id, so a replay writes the same id (D26).
func ExceptionID(eventID string) string {
	return uuid.NewSHA1(exceptionNS, []byte(strings.ToLower(eventID))).String()
}

// ExceptionFacts is what the $exception record needs beyond the event.
type ExceptionFacts struct {
	ProjectID  int64
	EventID    string // 32 hex
	TS         time.Time
	ReceivedAt time.Time
	IssueID    int64
	ShortID    string
}

// ExceptionRecord builds the analytics track record of a crash (D26).
func ExceptionRecord(ev *sentryevent.Event, p Promoted, f ExceptionFacts) (analytics.Record, error) {
	props := map[string]any{
		"issue_id": f.IssueID,
		"short_id": f.ShortID,
		"event_id": f.EventID,
		"level":    p.Level,
	}
	if p.Release != "" {
		props["release"] = p.Release
	}
	if ex := primaryException(ev); ex != nil {
		if ex.Type != "" {
			props["type"] = ex.Type
		}
		if ex.Mechanism != nil && ex.Mechanism.Handled != nil {
			props["handled"] = *ex.Mechanism.Handled
		}
	}
	raw := make(map[string]json.RawMessage, len(props))
	for k, v := range props {
		b, err := json.Marshal(v)
		if err != nil {
			return analytics.Record{}, err
		}
		raw[k] = b
	}
	ms := f.TS.UnixMilli()
	id := ExceptionID(f.EventID)
	return analytics.Record{
		V:           analytics.Version,
		Kind:        analytics.KindTrack,
		ProjectID:   f.ProjectID,
		ID:          id,
		TS:          ms,
		ClientTS:    ms,
		ReceivedAt:  f.ReceivedAt.UnixMilli(),
		BatchID:     id,
		Name:        ExceptionEvent,
		DistinctID:  p.DistinctID,
		SessionID:   p.SessionID,
		Country:     p.Country,
		Variant:     p.Variant,
		Props:       raw,
		Platform:    p.AnalyticsPlatform(),
		OS:          p.OS,
		OSVersion:   p.OSVersion,
		AppVersion:  p.AppVersion,
		Build:       p.Build,
		DeviceModel: p.DeviceModel,
		Env:         p.Environment,
	}, nil
}

// issueType is issues.type: error for exceptions, message for messages,
// default otherwise.
func issueType(in grouping.Input) string {
	switch {
	case len(in.Exceptions) > 0:
		return "error"
	case in.Message.Formatted != "" || in.Message.Template != "":
		return "message"
	default:
		return "default"
	}
}

// fingerprintSource is issue_fingerprints.source for a result.
func fingerprintSource(r grouping.Result) string {
	if r.Variant == grouping.VariantCustom {
		return "custom"
	}
	return "computed"
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
