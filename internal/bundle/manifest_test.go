package bundle

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestWeekOf(t *testing.T) {
	cases := []struct{ ts, want string }{
		{"2026-11-23T00:00:00+09:00", "2026-11-23"}, // Monday 00:00 JST
		{"2026-11-22T23:59:59+09:00", "2026-11-16"}, // Sunday night JST
		{"2026-11-22T15:00:00Z", "2026-11-23"},      // = Monday 00:00 JST, Sunday in UTC
		{"2026-11-22T14:59:59Z", "2026-11-16"},
		{"2026-11-29T12:00:00+09:00", "2026-11-23"},
		{"2027-01-01T00:00:00+09:00", "2026-12-28"}, // across a year
	}
	for _, c := range cases {
		ts, err := time.Parse(time.RFC3339, c.ts)
		if err != nil {
			t.Fatal(err)
		}
		if got := WeekOf(ts); got != c.want {
			t.Errorf("WeekOf(%s) = %s, want %s", c.ts, got, c.want)
		}
	}
}

func TestFilterCheck(t *testing.T) {
	from, to, err := Filter{From: "2026-08-18", To: "2026-11-26"}.Check()
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 8, 17, 15, 0, 0, 0, time.UTC); !from.Equal(want) {
		t.Errorf("from = %s, want %s", from, want)
	}
	if want := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC); !to.Equal(want) {
		t.Errorf("to = %s, want %s (the day after, exclusive)", to, want)
	}
	if f, tt, err := (Filter{}).Check(); err != nil || !f.IsZero() || !tt.IsZero() {
		t.Errorf("empty filter: %v %v %v", f, tt, err)
	}
	for _, bad := range []Filter{{From: "2026-13-01"}, {To: "yesterday"}, {From: "2026-11-27", To: "2026-11-26"}, {Source: "ios"}} {
		if _, _, err := bad.Check(); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	// One day: from = to is fine.
	if _, _, err := (Filter{From: "2026-11-26", To: "2026-11-26"}).Check(); err != nil {
		t.Error(err)
	}
}

func TestFilterWhere(t *testing.T) {
	where, args, err := Filter{From: "2026-11-01", ImportSource: "mixpanel", Source: api.SourceApp}.where(7)
	if err != nil {
		t.Fatal(err)
	}
	if want := "project_id = ? AND " + tsAtLeast + " AND import_source = ? AND platform != 'web'"; where != want {
		t.Errorf("where = %q, want %q", where, want)
	}
	if len(args) != 3 || args[0] != int64(7) || args[2] != "mixpanel" {
		t.Errorf("args = %v", args)
	}
	where, args, _ = Filter{ImportSource: ImportSourceLive, Source: api.SourceWeb}.where(1)
	if want := "project_id = ? AND import_source = ? AND platform = 'web'"; where != want || args[1] != "" {
		t.Errorf("live: %q %v", where, args)
	}
}

func TestTargetSlug(t *testing.T) {
	m := &Manifest{Project: Project{Slug: "clipapp", ID: 1}}
	cases := []struct {
		spec string
		want Target
		bad  bool
	}{
		{"", Target{Slug: "clipapp"}, false},
		{"clipapp", Target{Slug: "clipapp"}, false},
		{"clipapp:ja", Target{Slug: "clipapp", Variant: "ja", Override: true}, false},
		{":en", Target{Slug: "clipapp", Variant: "en", Override: true}, false},
		{"clipapp:", Target{Slug: "clipapp", Override: true}, false}, // clears the variant
		{"Bad Slug", Target{}, true},
		{"clipapp:JA!", Target{}, true},
	}
	for _, c := range cases {
		got, err := TargetSlug(m, c.spec)
		if (err != nil) != c.bad {
			t.Errorf("%q: err %v", c.spec, err)
			continue
		}
		if !c.bad && got != c.want {
			t.Errorf("%q = %+v, want %+v", c.spec, got, c.want)
		}
	}
}

func validManifest() Manifest {
	sum := strings.Repeat("a", 64)
	return Manifest{Format: Format, Version: Version, Project: Project{Slug: "clipapp", ID: 1},
		Events:  Entry{Name: EventsName, Rows: 5, Bytes: 10, SHA256: sum},
		Aliases: Entry{Name: AliasesName, SHA256: sum},
		Weeks:   []WeekCount{{"2026-11-16", 2}, {"2026-11-23", 3}}}
}

func TestManifestValidate(t *testing.T) {
	m := validManifest()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Manifest){
		"format":       func(m *Manifest) { m.Format = "tar" },
		"newer":        func(m *Manifest) { m.Version = Version + 1 },
		"slug":         func(m *Manifest) { m.Project.Slug = "" },
		"entry name":   func(m *Manifest) { m.Events.Name = "x" },
		"checksum":     func(m *Manifest) { m.Aliases.SHA256 = "abc" },
		"not monday":   func(m *Manifest) { m.Weeks[0].Week = "2026-11-17" },
		"order":        func(m *Manifest) { m.Weeks[0], m.Weeks[1] = m.Weeks[1], m.Weeks[0] },
		"weeks ≠ rows": func(m *Manifest) { m.Events.Rows = 6 },
		"filter":       func(m *Manifest) { m.Filter.From = "nope" },
	}
	for name, mod := range bad {
		m := validManifest()
		m.Weeks = append([]WeekCount(nil), m.Weeks...)
		mod(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCompareWeeks(t *testing.T) {
	bundle := []WeekCount{{"2026-11-09", 10}, {"2026-11-16", 5}}
	before := weekTally{"2026-11-16": 2, "2026-11-23": 7} // the target already had other rows
	present := weekTally{"2026-11-16": 2}
	rows, ok := compareWeeks(bundle, before, present, nil, nil, true)
	if !ok || len(rows) != 3 {
		t.Fatalf("dry: ok %v rows %+v", ok, rows)
	}
	if rows[0].Diff != -10 || rows[1].Diff != -3 || rows[2].Bundle != 0 {
		t.Errorf("dry rows %+v", rows)
	}
	after := weekTally{"2026-11-09": 10, "2026-11-16": 5, "2026-11-23": 7}
	found := weekTally{"2026-11-09": 10, "2026-11-16": 5}
	rows, ok = compareWeeks(bundle, before, present, after, found, false)
	if !ok {
		t.Errorf("import: not ok %+v", rows)
	}
	found["2026-11-16"] = 4
	if rows, ok = compareWeeks(bundle, before, present, after, found, false); ok || rows[1].Diff != -1 {
		t.Errorf("missing row not reported: %+v", rows)
	}
}

// writeTestBundle writes a bundle of lines without a database.
func writeTestBundle(t *testing.T, path string, lines []EventLine, als []AliasLine) Manifest {
	t.Helper()
	dir := filepath.Dir(path)
	ev, err := newEntryWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ev.discard()
	al, err := newEntryWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer al.discard()
	weeks := weekTally{}
	for i := range lines {
		if err := ev.write(&lines[i]); err != nil {
			t.Fatal(err)
		}
		weeks[WeekOf(time.UnixMilli(lines[i].TS))]++
	}
	for i := range als {
		if err := al.write(&als[i]); err != nil {
			t.Fatal(err)
		}
	}
	m := Manifest{Format: Format, Version: Version, Project: Project{Slug: "clipapp", ID: 1}}
	if m.Events, err = ev.finish(EventsName); err != nil {
		t.Fatal(err)
	}
	if m.Aliases, err = al.finish(AliasesName); err != nil {
		t.Fatal(err)
	}
	m.Weeks = weeks.list()
	if err := writeTar(path, &m, ev, al); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "b.hachi.tar")
	tz := 540
	ts := time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC).UnixMilli()
	lines := []EventLine{
		{EventID: "0193a1b2-0000-7000-8000-000000000001", TS: ts, ClientTS: ts, ReceivedAt: ts + 5, Name: "app_open",
			DistinctID: "u1", Platform: "ios", TZOffset: &tz, Props: json.RawMessage(`{"n":1,"s":"x"}`), ImportSource: "mixpanel"},
		{EventID: "0193a1b2-0000-7000-8000-000000000002", TS: ts + 7*24*3600*1000, Name: "pageview", DistinctID: "v1", Platform: "web"},
	}
	als := []AliasLine{{AnonID: "a1", DistinctID: "u1", TS: 1, RecordID: "0193a1b2-0000-7000-8000-0000000000aa"}}
	m := writeTestBundle(t, path, lines, als)

	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if b.Manifest.Events != m.Events || len(b.Manifest.Weeks) != 2 {
		t.Fatalf("manifest %+v", b.Manifest)
	}
	var got []EventLine
	if err := b.ReadEvents(func(l *EventLine) error { got = append(got, *l); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].EventID != lines[0].EventID || *got[0].TZOffset != 540 || string(got[0].Props) != `{"n":1,"s":"x"}` ||
		got[1].TZOffset != nil || got[1].Platform != "web" {
		t.Errorf("events %+v", got)
	}
	r := got[0].Row(42)
	if r.ProjectID != 42 || !r.TS.Equal(time.UnixMilli(ts)) || r.ReceivedAt.UnixMilli() != ts+5 || r.ImportSource != "mixpanel" {
		t.Errorf("row %+v", r)
	}
	var ga []AliasLine
	if err := b.ReadAliases(func(a *AliasLine) error { ga = append(ga, *a); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(ga) != 1 || ga[0] != als[0] {
		t.Errorf("aliases %+v", ga)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600 (a bundle holds user ids)", fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".bundle*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

// rewrite copies a bundle, letting mod change the manifest or an entry.
func rewrite(t *testing.T, src, dst string, mod func(name string, b []byte) []byte) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	tr, tw := tar.NewReader(in), tar.NewWriter(out)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		b = mod(h.Name, b)
		h.Size = int64(len(b))
		_ = tw.WriteHeader(h)
		_, _ = tw.Write(b)
	}
	_ = tw.Close()
	_ = out.Close()
}

func TestFileDamage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "b.hachi.tar")
	ts := time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC).UnixMilli()
	var lines []EventLine
	for i := 0; i < 50; i++ {
		lines = append(lines, EventLine{EventID: fmt.Sprintf("0193a1b2-0000-7000-8000-%012x", i),
			TS: ts + int64(i), Name: "e", DistinctID: "u"})
	}
	writeTestBundle(t, path, lines, nil)
	count := func(p string) error {
		b, err := Open(p)
		if err != nil {
			return err
		}
		return b.ReadEvents(func(*EventLine) error { return nil })
	}
	if err := count(path); err != nil {
		t.Fatal(err)
	}

	flipped := filepath.Join(dir, "flipped.tar")
	rewrite(t, path, flipped, func(name string, b []byte) []byte {
		if name == EventsName {
			b[len(b)/2] ^= 0x40
		}
		return b
	})
	if err := count(flipped); err == nil {
		t.Error("a flipped byte in the events was not noticed")
	}

	lying := filepath.Join(dir, "lying.tar")
	rewrite(t, path, lying, func(name string, b []byte) []byte {
		if name != ManifestName {
			return b
		}
		var m Manifest
		_ = json.Unmarshal(b, &m)
		m.Events.Rows++
		m.Weeks[0].Rows++
		nb, _ := json.Marshal(m)
		return nb
	})
	if err := count(lying); err == nil || !strings.Contains(err.Error(), "rows") {
		t.Errorf("a manifest claiming one row more: %v", err)
	}

	newer := filepath.Join(dir, "newer.tar")
	rewrite(t, path, newer, func(name string, b []byte) []byte {
		if name == ManifestName {
			return []byte(strings.Replace(string(b), `"version": 1`, `"version": 2`, 1))
		}
		return b
	})
	if _, err := Open(newer); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Errorf("newer format: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "junk"), []byte("not a tar"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(dir, "junk")); err == nil {
		t.Error("junk opened")
	}
}
