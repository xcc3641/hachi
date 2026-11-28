package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/xcc3641/hachi/pkg/api"
)

// The Umami collection payload (POST /api/send, type "event" / "identify")
// and its mapping to properties. Everything here is pure; the history
// import uses the same helpers so live and imported rows read alike.

// Event names and property keys (D29).
const (
	EventPageview = "$pageview"

	PropPath           = "path"
	PropQuery          = "query"
	PropHostname       = "hostname"
	PropTitle          = "title"
	PropReferrer       = "referrer"
	PropReferrerDomain = "referrer_domain"
	PropScreen         = "screen"
	PropBrowser        = "browser"
	PropOS             = "os"
	PropDevice         = "device"
	PropLanguage       = "language"
	PropTag            = "tag"

	// DataPrefix is put in front of a custom data key that collides with a
	// reserved key ("path" → "data_path").
	DataPrefix = "data_"
)

// UTMKeys are the campaign parameters lifted out of the query string into
// their own properties.
var UTMKeys = []string{"utm_source", "utm_medium", "utm_campaign", "utm_term", "utm_content"}

// ClickIDKeys are ad click ids. Only their presence is kept (property = true);
// the values are removed from the stored query.
var ClickIDKeys = []string{"gclid", "fbclid", "msclkid", "ttclid", "li_fat_id", "twclid", "wbraid", "gbraid", "dclid", "yclid"}

// Field limits (runes). Longer values are cut, not rejected (Umami's
// FIELD_LENGTH: url / title 500, event name 50).
const (
	MaxEventName = 50
	MaxPath      = 500
	MaxQuery     = 500
	MaxReferrer  = 500
	MaxTitle     = 500
	MaxHostname  = 100
	MaxScreen    = 11
	MaxLanguage  = 35
	MaxTag       = 50
	MaxDistinct  = 50
)

// Request is the body of POST /api/send.
type Request struct {
	Type    string  `json:"type"` // event | identify (| performance, accepted and dropped)
	Payload Payload `json:"payload"`
}

// Payload is Umami's tracker payload. Fields hachi does not use (salt,
// timestamp, performance metrics, ip / userAgent overrides) are ignored.
type Payload struct {
	Website  string          `json:"website"`
	Hostname string          `json:"hostname,omitempty"`
	Screen   string          `json:"screen,omitempty"`
	Language string          `json:"language,omitempty"`
	Title    string          `json:"title,omitempty"`
	URL      string          `json:"url,omitempty"`
	Referrer string          `json:"referrer,omitempty"`
	Name     string          `json:"name,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
	Tag      string          `json:"tag,omitempty"`
	ID       string          `json:"id,omitempty"`
}

// errBadPayload marks a payload the handler answers with 400.
var errBadPayload = errors.New("bad payload")

func badf(msg string) error { return errors.Join(errBadPayload, errors.New(msg)) }

// Page is the page part of an event: parsed URL, referrer, campaign.
type Page struct {
	Path           string
	Query          string // the query string without utm_* and click ids, as sent otherwise
	Hostname       string
	Title          string
	Referrer       string
	ReferrerDomain string // "" for direct visits and same-site referrers
	UTM            map[string]string
	ClickIDs       []string // click id keys present in the URL
}

// ParsePage parses the tracker's url / referrer like Umami's /api/send:
// the URL is resolved against https://<hostname>, path = pathname + hash
// (decoded), "www." is ignored when comparing the referrer's domain with
// the page's, and a same-site referrer has no domain.
func ParsePage(p Payload) (Page, error) {
	host := strings.ToLower(strings.TrimSpace(p.Hostname))
	base := "https://localhost"
	if host != "" {
		base = "https://" + host
	}
	b, err := url.Parse(base)
	if err != nil {
		return Page{}, badf("bad hostname")
	}
	u, err := b.Parse(strings.TrimSpace(p.URL))
	if err != nil {
		return Page{}, badf("bad url")
	}
	pg := Page{Hostname: host, Title: truncRunes(p.Title, MaxTitle)}
	if pg.Hostname == "" {
		pg.Hostname = strings.ToLower(u.Hostname())
	}
	pg.Hostname = truncRunes(pg.Hostname, MaxHostname)
	path := u.Path
	if path == "/undefined" {
		path = ""
	}
	if u.Fragment != "" {
		path += "#" + u.Fragment
	}
	pg.Path = truncRunes(path, MaxPath)
	q, utm, clicks := SplitQuery(u.RawQuery)
	pg.Query, pg.UTM, pg.ClickIDs = truncRunes(q, MaxQuery), utm, clicks

	if ref := strings.TrimSpace(p.Referrer); ref != "" {
		pg.Referrer = truncRunes(ref, MaxReferrer)
		pg.ReferrerDomain = ReferrerDomain(ref, pg.Hostname)
	}
	return pg, nil
}

// ReferrerDomain is the referrer's host without "www.", or "" when it is
// the page's own site (path-only referrers, which the tracker sends for
// same-origin navigation, resolve to the page's host) or unparsable.
func ReferrerDomain(ref, pageHost string) string {
	site := stripWWW(strings.ToLower(hostOnly(pageHost)))
	base, err := url.Parse("https://" + site)
	if err != nil || site == "" {
		base, _ = url.Parse("https://localhost")
	}
	u, err := base.Parse(ref)
	if err != nil {
		return ""
	}
	d := stripWWW(strings.ToLower(u.Hostname()))
	if d == site || d == "localhost" && site == "" {
		return ""
	}
	return truncRunes(d, MaxHostname)
}

func hostOnly(h string) string {
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i:], "]") {
		return h[:i]
	}
	return h
}

func stripWWW(h string) string { return strings.TrimPrefix(h, "www.") }

// SplitQuery removes utm_* and click id parameters from a raw query string.
// The other pairs are kept byte for byte, in order. utm values are decoded;
// click ids only say which keys were present (first occurrence wins, each
// key once).
func SplitQuery(raw string) (rest string, utm map[string]string, clicks []string) {
	if raw == "" {
		return "", nil, nil
	}
	var kept []string
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(k)
		if err != nil {
			key = k
		}
		key = strings.ToLower(key)
		switch {
		case contains(UTMKeys, key):
			if utm == nil {
				utm = map[string]string{}
			}
			if _, seen := utm[key]; !seen {
				val, err := url.QueryUnescape(v)
				if err != nil {
					val = v
				}
				if val = truncRunes(val, MaxQuery); val != "" {
					utm[key] = val
				}
			}
		case contains(ClickIDKeys, key):
			if !contains(clicks, key) {
				clicks = append(clicks, key)
			}
		default:
			kept = append(kept, pair)
		}
	}
	return strings.Join(kept, "&"), utm, clicks
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// truncRunes cuts s to at most n runes (invalid UTF-8 is replaced first so
// the JSON stays valid).
func truncRunes(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

// EventName is Umami's event name: "" (a page view) → $pageview, else the
// name cut to 50 runes.
func EventName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return EventPageview
	}
	return truncRunes(name, MaxEventName)
}

// Props builds an event's properties: page, client and custom data. Empty
// strings are left out except referrer_domain, which is always present ("" =
// direct) so the referrer ranking groups direct visits without a special
// case. Data keys that collide with a reserved key get DataPrefix.
func Props(pg Page, c Client, screen, language, tag string, data map[string]json.RawMessage) map[string]json.RawMessage {
	p := map[string]json.RawMessage{}
	set := func(k, v string) {
		if v != "" {
			p[k] = jsonString(v)
		}
	}
	set(PropPath, pg.Path)
	set(PropQuery, pg.Query)
	set(PropHostname, pg.Hostname)
	set(PropTitle, pg.Title)
	set(PropReferrer, pg.Referrer)
	p[PropReferrerDomain] = jsonString(pg.ReferrerDomain)
	for k, v := range pg.UTM {
		set(k, v)
	}
	for _, k := range pg.ClickIDs {
		p[k] = json.RawMessage("true")
	}
	set(PropScreen, truncRunes(screen, MaxScreen))
	set(PropBrowser, c.Browser)
	set(PropOS, c.OS)
	set(PropDevice, c.Device)
	set(PropLanguage, truncRunes(language, MaxLanguage))
	set(PropTag, truncRunes(tag, MaxTag))
	MergeData(p, data)
	return p
}

// MergeData adds custom event data to p; a key already in p (a reserved
// key) is stored as DataPrefix + key.
func MergeData(p, data map[string]json.RawMessage) {
	for k, v := range data {
		if _, taken := p[k]; taken || isReserved(k) {
			k = DataPrefix + k
		}
		p[k] = v
	}
}

var reserved = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range []string{PropPath, PropQuery, PropHostname, PropTitle, PropReferrer, PropReferrerDomain,
		PropScreen, PropBrowser, PropOS, PropDevice, PropLanguage, PropTag} {
		m[k] = true
	}
	for _, k := range UTMKeys {
		m[k] = true
	}
	for _, k := range ClickIDKeys {
		m[k] = true
	}
	return m
}()

func isReserved(k string) bool { return reserved[k] }

// DecodeData parses the payload's data: absent / null → nil, an object →
// its keys with raw values, anything else → bad payload. Limits are
// pkg/api's event property limits.
func DecodeData(raw json.RawMessage) (map[string]json.RawMessage, error) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil, nil
	}
	if t[0] != '{' {
		return nil, badf("data must be an object")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(t, &m); err != nil {
		return nil, badf("data is not valid JSON")
	}
	if len(m) > api.MaxProps {
		return nil, badf("data has too many keys")
	}
	if api.PropsSize(m) > api.MaxPropsBytes {
		return nil, badf("data is too large")
	}
	for k := range m {
		if k == "" || !utf8.ValidString(k) || len(k) > 200 {
			return nil, badf("bad data key")
		}
	}
	return m, nil
}

func jsonString(s string) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}
