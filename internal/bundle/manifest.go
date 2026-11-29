// Package bundle moves one project's analytics history between hachi
// instances as a single compressed file (`hachi admin export bundle` /
// `hachi admin import bundle`).
//
// A bundle is an uncompressed tar of three entries, in this order:
//
//	manifest.json       what is inside: format version, source project,
//	                    filter, row counts per Tokyo week, checksums
//	events.jsonl.zst    one JSON object per events row (EventLine), zstd
//	aliases.jsonl.zst   the project's Postgres aliases (AliasLine), zstd
//
// The rows go through the ClickHouse native protocol on both sides (no HTTP
// port, no server-side file access), so a bundle needs nothing but the hachi
// binary and its usual DSNs. Importing writes events with their original
// event_id and received_at: importing the same bundle twice changes nothing
// after merges (ReplacingMergeTree), and the materialized views fill the
// target's rollups (event_names, property_keys, daily_users) as the rows go
// in. Profiles are not carried: they are rebuilt from live profile updates,
// and a history import (Mixpanel, Umami) writes none.
package bundle

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// Format and Version identify the file; an importer refuses a newer Version.
const (
	Format  = "hachi-bundle"
	Version = 1

	ManifestName = "manifest.json"
	EventsName   = "events.jsonl.zst"
	AliasesName  = "aliases.jsonl.zst"
)

// tokyo is the day / week border of filters and the weekly counts, as in
// the importers and the console.
var tokyo = mustTokyo()

func mustTokyo() *time.Location {
	l, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		return time.FixedZone("JST", 9*3600)
	}
	return l
}

// slugRe is the project slug rule (internal/auth).
var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func validSlug(s string) bool { return slugRe.MatchString(s) }

// TZ is the time zone of Filter days and week borders.
const TZ = "Asia/Tokyo"

// Manifest describes a bundle. It is the first tar entry.
type Manifest struct {
	Format    string  `json:"format"`
	Version   int     `json:"version"`
	CreatedAt string  `json:"created_at"` // RFC 3339 UTC
	Hachi     string  `json:"hachi"`      // git sha of the exporting binary
	Project   Project `json:"project"`
	Filter    Filter  `json:"filter"`
	Events    Entry   `json:"events"`
	Aliases   Entry   `json:"aliases"`
	// MinTS / MaxTS are the first and last event time (RFC 3339, ms); empty
	// for a bundle without events.
	MinTS string `json:"min_ts,omitempty"`
	MaxTS string `json:"max_ts,omitempty"`
	// Weeks are rows per Tokyo week (Monday), ascending.
	Weeks []WeekCount `json:"weeks"`
	// Sources are rows per source (app / web, from platform).
	Sources map[api.Source]int64 `json:"sources"`
	// ImportSources are rows per import_source ("" = live SDK events).
	ImportSources map[string]int64 `json:"import_sources"`
}

// Project is the exporting instance's project.
type Project struct {
	Slug string `json:"slug"`
	ID   int64  `json:"id"`
}

// Filter is what was exported. Empty fields mean "all".
type Filter struct {
	From string `json:"from,omitempty"` // first Tokyo day, YYYY-MM-DD
	To   string `json:"to,omitempty"`   // last Tokyo day, inclusive
	// ImportSource, when set, keeps rows with exactly this import_source
	// ("live" stands for "" = SDK events).
	ImportSource string     `json:"import_source,omitempty"`
	Source       api.Source `json:"source,omitempty"` // app or web
}

// ImportSourceLive is how a filter names import_source = ”.
const ImportSourceLive = "live"

// Entry is one data entry of the tar.
type Entry struct {
	Name   string `json:"name"`
	Rows   int64  `json:"rows"`
	Bytes  int64  `json:"bytes"`  // compressed size
	SHA256 string `json:"sha256"` // of the compressed bytes, hex
}

// WeekCount is rows in one Tokyo week.
type WeekCount struct {
	Week string `json:"week"` // Monday, YYYY-MM-DD
	Rows int64  `json:"rows"`
}

// Check validates a filter and returns its UTC time range: [from, to);
// zero times mean unbounded.
func (f Filter) Check() (from, to time.Time, err error) {
	if f.From != "" {
		d, err := time.ParseInLocation(time.DateOnly, f.From, tokyo)
		if err != nil {
			return from, to, fmt.Errorf("bundle: bad from day %q (want YYYY-MM-DD)", f.From)
		}
		from = d.UTC()
	}
	if f.To != "" {
		d, err := time.ParseInLocation(time.DateOnly, f.To, tokyo)
		if err != nil {
			return from, to, fmt.Errorf("bundle: bad to day %q (want YYYY-MM-DD)", f.To)
		}
		to = d.AddDate(0, 0, 1).UTC()
	}
	if !from.IsZero() && !to.IsZero() && !from.Before(to) {
		return from, to, fmt.Errorf("bundle: from %s is after to %s", f.From, f.To)
	}
	if f.Source != "" && !f.Source.Valid() {
		return from, to, fmt.Errorf("bundle: bad source %q (want app or web)", f.Source)
	}
	return from, to, nil
}

// importSourceValue is the import_source column value the filter keeps, and
// whether it filters at all.
func (f Filter) importSourceValue() (string, bool) {
	switch f.ImportSource {
	case "":
		return "", false
	case ImportSourceLive:
		return "", true
	}
	return f.ImportSource, true
}

// Validate checks a manifest read from a file before anything is imported.
func (m *Manifest) Validate() error {
	if m.Format != Format {
		return fmt.Errorf("bundle: not a hachi bundle (format %q)", m.Format)
	}
	if m.Version < 1 || m.Version > Version {
		return fmt.Errorf("bundle: format version %d, this hachi reads up to %d (upgrade hachi)", m.Version, Version)
	}
	if !validSlug(m.Project.Slug) {
		return fmt.Errorf("bundle: bad project slug %q", m.Project.Slug)
	}
	if _, _, err := m.Filter.Check(); err != nil {
		return err
	}
	for _, e := range []struct {
		e    Entry
		name string
	}{{m.Events, EventsName}, {m.Aliases, AliasesName}} {
		if e.e.Name != e.name {
			return fmt.Errorf("bundle: entry %q, want %q", e.e.Name, e.name)
		}
		if e.e.Rows < 0 || e.e.Bytes < 0 || len(e.e.SHA256) != 64 {
			return fmt.Errorf("bundle: bad entry %s", e.name)
		}
	}
	var sum int64
	for i, w := range m.Weeks {
		d, err := time.Parse(time.DateOnly, w.Week)
		if err != nil || d.Weekday() != time.Monday {
			return fmt.Errorf("bundle: bad week %q", w.Week)
		}
		if i > 0 && w.Week <= m.Weeks[i-1].Week {
			return errors.New("bundle: weeks not ascending")
		}
		sum += w.Rows
	}
	if sum != m.Events.Rows {
		return fmt.Errorf("bundle: weeks add up to %d rows, events has %d", sum, m.Events.Rows)
	}
	return nil
}

// WeekOf is the Monday (Tokyo) of t's week, YYYY-MM-DD; the same as
// ClickHouse's toMonday(ts, 'Asia/Tokyo').
func WeekOf(t time.Time) string {
	d := t.In(tokyo)
	off := (int(d.Weekday()) + 6) % 7 // days since Monday
	return time.Date(d.Year(), d.Month(), d.Day()-off, 0, 0, 0, 0, tokyo).Format(time.DateOnly)
}

// weekTally counts rows per week.
type weekTally map[string]int64

func (w weekTally) list() []WeekCount {
	keys := make([]string, 0, len(w))
	for k := range w {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]WeekCount, 0, len(keys))
	for _, k := range keys {
		out = append(out, WeekCount{Week: k, Rows: w[k]})
	}
	return out
}

// Target is where an import goes on this instance.
type Target struct {
	Slug string
	ID   int64
	// Variant, when Override, replaces every row's variant ("" clears it).
	Variant  string
	Override bool
}

// TargetSlug picks the target project: the --project flag, else the
// bundle's own slug. spec may carry ":variant" (D34) to put every row in
// that App variant; "slug:" clears the variant.
func TargetSlug(m *Manifest, spec string) (Target, error) {
	if spec == "" {
		return Target{Slug: m.Project.Slug}, nil
	}
	slug, variant, hasVariant := cutVariant(spec)
	if slug == "" {
		slug = m.Project.Slug
	}
	if !validSlug(slug) {
		return Target{}, fmt.Errorf("bundle: bad project slug %q", slug)
	}
	if hasVariant && variant != "" && !api.ValidVariantKey(variant) {
		return Target{}, fmt.Errorf("bundle: bad variant %q", variant)
	}
	return Target{Slug: slug, Variant: variant, Override: hasVariant}, nil
}

func cutVariant(s string) (slug, variant string, ok bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

// sourcesOf lists the sources a manifest's rows belong to, in display order.
func sourcesOf(m *Manifest) []api.Source {
	var out []api.Source
	for _, s := range api.Sources {
		if m.Sources[s] > 0 {
			out = append(out, s)
		}
	}
	return slices.Clip(out)
}
