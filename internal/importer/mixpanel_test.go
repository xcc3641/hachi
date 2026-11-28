package importer

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func sp(s string) *string { return &s }
func ip(n int64) *int64   { return &n }

var testMapper = &Mapper{Targets: map[string]Target{
	"1000001": {ID: 7, Slug: "clipapp"},
	"Ivory":   {ID: 8, Slug: "ivory"},
	"1000002": {ID: 8, Slug: "ivory"},
}}

// cocoRow is a ClipApp-shaped row (after identify: distinct_id = $user_id).
func cocoRow(props string) RawRow {
	return RawRow{Time: ip(1790000000000), ProjectID: ip(1000001), ProjectName: sp("ClipApp"),
		DistinctID: sp("40799f00-0000-4000-8000-000000000001"), EventName: sp("app_open"), Properties: sp(props)}
}

const cocoProps = `{"time": 1790000000, "distinct_id": "40799f00-0000-4000-8000-000000000001",
 "$app_build_number": "7", "$app_release": "7", "$app_version": "1.1.1", "$app_version_string": "1.1.1",
 "$bluetooth_version": "ble", "$brand": "Google", "$carrier": "Demo Mobile", "$device_id": "a5a45f00-0000-4000-8000-000000000002",
 "$had_persisted_distinct_id": false, "$has_nfc": false, "$has_telephone": true, "$insert_id": "29750a1b2c3d4e5f",
 "$lib_version": "3.2.0", "$manufacturer": "Google", "$model": "Pixel 7", "$mp_api_endpoint": "api.mixpanel.com",
 "$mp_api_timestamp_ms": 1790000065477, "$mp_event_size": 1017, "$mp_raw_user_agent": "Dalvik/2.1.0",
 "$os": "Android", "$os_version": "11", "$screen_dpi": 106, "$screen_height": 448, "$screen_width": 288,
 "$user_id": "40799f00-0000-4000-8000-000000000001", "$wifi": false, "$city": "Springfield", "$region": "XX",
 "$radio": "LTE", "$bluetooth_enabled": true, "$mp_actor_type": "none",
 "app_version": "1.1.1", "build_number": "7", "cold_start": true, "locale": "en", "mp_lib": "flutter",
 "mp_processing_time_ms": 1790000065570, "mp_country_code": "US", "platform": "android", "vip_active": false,
 "$ae_session_length": 12.5, "mp_future_key": 1, "$mp_future": 2, "$some_new_key": "x",
 "nested": {"b": 1, "a": [1, "x"]}}`

func TestMapPromotedAndDropped(t *testing.T) {
	m := testMapper.Map(cocoRow(cocoProps))
	if m.Skip != "" {
		t.Fatalf("skip %q", m.Skip)
	}
	r := m.Row
	want := map[string]string{
		"platform": r.Platform, "os": r.OS, "os_version": r.OSVersion, "app_version": r.AppVersion,
		"build": r.Build, "device_model": r.DeviceModel, "sdk": r.SDK, "environment": r.Environment,
		"country": r.Country, "import_source": r.ImportSource, "session_id": r.SessionID, "locale": r.Locale,
	}
	exp := map[string]string{
		"platform": "android", "os": "Android", "os_version": "11", "app_version": "1.1.1", "build": "7",
		"device_model": "Pixel 7", "sdk": "mixpanel_flutter/3.2.0", "environment": "production",
		"country": "", "import_source": "mixpanel", "session_id": "", "locale": "",
	}
	for k, v := range exp {
		if want[k] != v {
			t.Errorf("%s = %q, want %q", k, want[k], v)
		}
	}
	if r.ProjectID != 7 || r.Name != "app_open" || r.DistinctID != "40799f00-0000-4000-8000-000000000001" {
		t.Errorf("row = %+v", r)
	}
	ts := time.UnixMilli(1790000000000).UTC()
	if !r.TS.Equal(ts) || !r.ClientTS.Equal(ts) || !r.ReceivedAt.Equal(ts) {
		t.Errorf("times ts=%v client=%v received=%v", r.TS, r.ClientTS, r.ReceivedAt)
	}
	var props map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.Props), &props); err != nil {
		t.Fatal(err)
	}
	kept := []string{"app_version", "build_number", "cold_start", "locale", "platform", "vip_active",
		"$ae_session_length", "$some_new_key", "nested", "manufacturer"}
	if string(props["manufacturer"]) != `"Google"` {
		t.Errorf("manufacturer = %s, want \"Google\" (from $manufacturer)", props["manufacturer"])
	}
	for _, k := range kept {
		if _, ok := props[k]; !ok {
			t.Errorf("props lost %q", k)
		}
	}
	if len(props) != len(kept) {
		t.Errorf("props has %d keys, want %d: %s", len(props), len(kept), r.Props)
	}
	if string(props["nested"]) != `{"b":1,"a":[1,"x"]}` {
		t.Errorf("nested = %s", props["nested"])
	}
	if m.Identity.Device != "a5a45f00-0000-4000-8000-000000000002" || m.Identity.User != r.DistinctID || m.Identity.AnonDevice != "" {
		t.Errorf("identity = %+v", m.Identity)
	}
}

func TestKeepProp(t *testing.T) {
	cases := map[string]bool{
		"$os": false, "$os_version": false, "$app_version_string": false, "$app_build_number": false, "$model": false,
		"$insert_id": false, "time": false, "distinct_id": false, "$device_id": false, "$user_id": false,
		"$lib_version": false, "mp_lib": false, "mp_country_code": false, "$city": false, "$region": false,
		"$mp_api_endpoint": false, "$mp_api_timestamp_ms": false, "$mp_event_size": false, "$mp_raw_user_agent": false,
		"$mp_actor_type": false, "mp_processing_time_ms": false, "$had_persisted_distinct_id": false,
		"$app_release": false, "$app_version": false, "$manufacturer": false, "$brand": false, "$carrier": false,
		"$wifi": false, "$radio": false, "$bluetooth_version": false, "$bluetooth_enabled": false,
		"$has_nfc": false, "$has_telephone": false, "$screen_width": false, "$screen_height": false, "$screen_dpi": false,
		"mp_anything": false, "$mp_anything": false,
		"$ae_session_length": true, "$ae_iap_price": true, "$unknown": true, "platform": true, "app_version": true, "x": true,
	}
	for k, want := range cases {
		if got := keepProp(k); got != want {
			t.Errorf("keepProp(%q) = %v, want %v", k, got, want)
		}
	}
}

// TestManufacturer: $manufacturer becomes props.manufacturer unless the app
// already sends its own manufacturer property.
func TestManufacturer(t *testing.T) {
	for _, c := range []struct{ name, props, want string }{
		{"renamed", `{"$manufacturer": "Apple"}`, `"Apple"`},
		{"app value kept", `{"$manufacturer": "Apple", "manufacturer": "own"}`, `"own"`},
		{"absent", `{"$brand": "x"}`, ``},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := testMapper.Map(cocoRow(c.props))
			var props map[string]json.RawMessage
			if err := json.Unmarshal([]byte(m.Row.Props), &props); err != nil {
				t.Fatal(err)
			}
			if string(props["manufacturer"]) != c.want || props["$manufacturer"] != nil {
				t.Errorf("props = %s, want manufacturer %s", m.Row.Props, c.want)
			}
		})
	}
}

func TestKeepCountry(t *testing.T) {
	m := (&Mapper{Targets: testMapper.Targets, KeepCountry: true}).Map(cocoRow(cocoProps))
	if m.Row.Country != "US" || strings.Contains(m.Row.Props, "mp_country_code") {
		t.Errorf("country %q props %s", m.Row.Country, m.Row.Props)
	}
}

func TestPlatformOf(t *testing.T) {
	for in, want := range map[string]string{"iOS": "ios", "iPadOS": "ios", "Android": "android", "macOS": "macos",
		"Mac OS X": "macos", "": "", "Windows": "windows"} {
		if got := platformOf(in); got != want {
			t.Errorf("platformOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPlatformPrefersAppProperty: the app's own platform super property
// wins over $os (an iPad app on a Mac sends $os = macOS, platform = ios).
func TestPlatformPrefersAppProperty(t *testing.T) {
	for _, c := range []struct{ name, props, want string }{
		{"ipad app on mac", `{"$os": "macOS", "platform": "ios"}`, "ios"},
		{"app value normalized", `{"$os": "Mac OS X", "platform": "iOS"}`, "ios"},
		{"android", `{"$os": "Android", "platform": "android"}`, "android"},
		{"no app value", `{"$os": "iPadOS"}`, "ios"},
		{"empty app value", `{"$os": "Android", "platform": ""}`, "android"},
		{"non-string app value", `{"$os": "macOS", "platform": 3}`, "macos"},
		{"neither", `{}`, ""},
		{"property is a share target", `{"$os": "iOS", "platform": "zhihu"}`, "ios"},
		{"share target, no os", `{"platform": "xiaohongshu"}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := testMapper.Map(cocoRow(c.props))
			if m.Skip != "" {
				t.Fatalf("skip %q", m.Skip)
			}
			if m.Row.Platform != c.want {
				t.Errorf("platform = %q, want %q", m.Row.Platform, c.want)
			}
		})
	}
}

func TestEventIDStable(t *testing.T) {
	a := testMapper.Map(cocoRow(cocoProps)).Row.EventID
	if b := testMapper.Map(cocoRow(cocoProps)).Row.EventID; a != b {
		t.Fatalf("same row, ids %s / %s", a, b)
	}
	if !strings.HasPrefix(a[14:], "5") {
		t.Errorf("not a UUIDv5: %s", a)
	}
	// Same $insert_id, other name or time → other id; other props → same id.
	other := cocoRow(cocoProps)
	other.EventName = sp("studio_open")
	if testMapper.Map(other).Row.EventID == a {
		t.Error("other event name, same id")
	}
	other = cocoRow(cocoProps)
	other.Time = ip(1790000001000)
	if testMapper.Map(other).Row.EventID == a {
		t.Error("other time, same id")
	}
	other = cocoRow(strings.Replace(cocoProps, `"cold_start": true`, `"cold_start": false`, 1))
	if testMapper.Map(other).Row.EventID != a {
		t.Error("$insert_id rows: props must not change the id")
	}
	// The hachi project the row maps to does not change the id.
	if (&Mapper{Targets: map[string]Target{"1000001": {ID: 99}}}).Map(cocoRow(cocoProps)).Row.EventID != a {
		t.Error("id depends on the hachi project")
	}
}

func TestEventIDWithoutInsertID(t *testing.T) {
	p1 := `{"b": {"y": 1, "x": 2}, "a": 1}`
	p2 := `{"a": 1, "b": {"x": 2, "y": 1}}`
	row := func(p string) RawRow {
		r := cocoRow(p)
		r.DistinctID = sp("u1")
		return r
	}
	id1 := testMapper.Map(row(p1)).Row.EventID
	if id2 := testMapper.Map(row(p2)).Row.EventID; id1 != id2 {
		t.Errorf("key order changed the id: %s / %s", id1, id2)
	}
	if testMapper.Map(row(`{"a": 2, "b": {"x": 2, "y": 1}}`)).Row.EventID == id1 {
		t.Error("different props, same id")
	}
	other := row(p1)
	other.DistinctID = sp("u2")
	if testMapper.Map(other).Row.EventID == id1 {
		t.Error("different distinct_id, same id")
	}
	withIns := row(`{"a": 1, "$insert_id": "abc"}`)
	if testMapper.Map(withIns).Row.EventID == id1 {
		t.Error("insert_id path collides with hash path")
	}
}

func TestProjectMapping(t *testing.T) {
	cases := []struct {
		name   string
		id     *int64
		pname  *string
		wantID int64
		skip   string
	}{
		{"by id", ip(1000001), sp("Renamed"), 7, ""},
		{"by name", ip(1), sp("Ivory"), 8, ""},
		{"name only", nil, sp("Ivory"), 8, ""},
		{"unmapped", ip(1000003), sp("Yak Demo"), 0, SkipUnmapped},
		{"nothing", nil, nil, 0, SkipUnmapped},
	}
	for _, c := range cases {
		r := cocoRow(`{"$insert_id":"x"}`)
		r.ProjectID, r.ProjectName = c.id, c.pname
		m := testMapper.Map(r)
		if m.Skip != c.skip || (c.skip == "" && m.Row.ProjectID != c.wantID) {
			t.Errorf("%s: skip %q id %d", c.name, m.Skip, m.Row.ProjectID)
		}
	}
}

func TestBadRows(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*RawRow)
		skip  string
		props string
	}{
		{"invalid json", func(r *RawRow) { r.Properties = sp(`{"a":`) }, SkipBadJSON, ""},
		{"array", func(r *RawRow) { r.Properties = sp(`[1,2]`) }, SkipBadJSON, ""},
		{"string", func(r *RawRow) { r.Properties = sp(`"x"`) }, SkipBadJSON, ""},
		{"empty", func(r *RawRow) { r.Properties = sp("") }, "", "{}"},
		{"null column", func(r *RawRow) { r.Properties = nil }, "", "{}"},
		{"json null", func(r *RawRow) { r.Properties = sp("null") }, "", "{}"},
		{"too large", func(r *RawRow) { r.Properties = sp(`{"a":"` + strings.Repeat("x", MaxPropsBytes) + `"}`) }, SkipTooLarge, ""},
		{"no time", func(r *RawRow) { r.Time = nil; r.Properties = sp(`{}`) }, SkipNoTime, ""},
		{"time from props", func(r *RawRow) { r.Time = nil; r.Properties = sp(`{"time": 1790000000}`) }, "", "{}"},
		{"no name", func(r *RawRow) { r.EventName = sp("") }, SkipNoName, ""},
		{"empty distinct", func(r *RawRow) { r.DistinctID = nil; r.Properties = sp(`{"k":1}`) }, "", `{"k":1}`},
	}
	for _, c := range cases {
		r := cocoRow(`{"$insert_id":"x"}`)
		c.edit(&r)
		m := testMapper.Map(r)
		if m.Skip != c.skip {
			t.Errorf("%s: skip %q, want %q", c.name, m.Skip, c.skip)
			continue
		}
		if c.skip == "" && m.Row.Props != c.props {
			t.Errorf("%s: props %s, want %s", c.name, m.Row.Props, c.props)
		}
	}
	r := cocoRow(`{}`)
	r.Time = nil
	r.Properties = sp(`{"time": 1790000000}`)
	if got := testMapper.Map(r).Row.TS; !got.Equal(time.Unix(1790000000, 0)) {
		t.Errorf("ts from properties.time = %v", got)
	}
}

func TestBigNumbersKeepDigits(t *testing.T) {
	m := testMapper.Map(cocoRow(`{"big": 123456789012345678901234, "id": 18446744073709551615, "f": 1.0, "neg": -9223372036854775808, "s": "<b>&"}`))
	want := `{"big":123456789012345678901234,"f":1.0,"id":18446744073709551615,"neg":-9223372036854775808,"s":"<b>&"}`
	if m.Row.Props != want {
		t.Errorf("props\n got %s\nwant %s", m.Row.Props, want)
	}
}

func TestIdentity(t *testing.T) {
	anon := RawRow{Time: ip(1000), ProjectID: ip(1000002), ProjectName: sp("Ivory"),
		DistinctID: sp("$device:dev-1"), EventName: sp("app_open"), Properties: sp(`{"$device_id":"dev-1","$insert_id":"a"}`)}
	m := testMapper.Map(anon)
	if m.Skip != "" || m.Identity.AnonDevice != "dev-1" || m.Identity.Device != "" {
		t.Errorf("anon: %+v", m)
	}
	ident := RawRow{Time: ip(2000), ProjectID: ip(1000002), DistinctID: sp("$identify-target"), EventName: sp("$identify"),
		Properties: sp(`{"$anon_distinct_id":"$device:dev-9","$identified_id":"user-9","$insert_id":"b"}`)}
	m = testMapper.Map(ident)
	if m.Skip != SkipIdentity || m.Identity.AliasAnon != "$device:dev-9" || m.Identity.AliasTo != "user-9" {
		t.Errorf("$identify: %+v", m)
	}
	ca := RawRow{Time: ip(2000), ProjectID: ip(1000002), DistinctID: sp("user-3"), EventName: sp("$create_alias"),
		Properties: sp(`{"alias":"old-3"}`)}
	m = testMapper.Map(ca)
	if m.Skip != SkipIdentity || m.Identity.AliasAnon != "old-3" || m.Identity.AliasTo != "user-3" {
		t.Errorf("$create_alias: %+v", m)
	}
}

func TestIdentityResolve(t *testing.T) {
	s := newIdentity()
	mk := func(distinct, props string, ts int64, name string) Mapped {
		return testMapper.Map(RawRow{Time: ip(ts), ProjectID: ip(1000002), DistinctID: sp(distinct),
			EventName: sp(name), Properties: sp(props)})
	}
	// dev-1: 2 anonymous events, then identified as u1 (twice; the earlier claim wins), and a later claim by u2.
	for _, m := range []Mapped{
		mk("$device:dev-1", `{"$device_id":"dev-1","$insert_id":"1"}`, 100, "e"),
		mk("$device:dev-1", `{"$device_id":"dev-1","$insert_id":"2"}`, 110, "e"),
		mk("u2", `{"$device_id":"dev-1","$user_id":"u2","$insert_id":"5"}`, 300, "e"),
		mk("u1", `{"$device_id":"dev-1","$user_id":"u1","$insert_id":"3"}`, 200, "e"),
		mk("u1", `{"$device_id":"dev-1","$user_id":"u1","$insert_id":"4"}`, 210, "e"),
		// dev-2 identified but never anonymous: no alias.
		mk("u3", `{"$device_id":"dev-2","$user_id":"u3","$insert_id":"6"}`, 200, "e"),
		// dev-3 anonymous, never identified: no alias.
		mk("$device:dev-3", `{"$device_id":"dev-3","$insert_id":"7"}`, 200, "e"),
	} {
		s.add(m.Row.ProjectID, m)
	}
	als, covered := s.aliases()
	if len(als) != 1 || als[0].AnonID != "$device:dev-1" || als[0].DistinctID != "u1" || als[0].ProjectID != 8 ||
		!als[0].TS.Equal(time.UnixMilli(200)) || covered != 2 {
		t.Fatalf("aliases %+v covered %d", als, covered)
	}
}

func TestFingerprint(t *testing.T) {
	a := &Mapper{Targets: map[string]Target{"1": {ID: 1}, "2": {ID: 2}}}
	b := &Mapper{Targets: map[string]Target{"2": {ID: 2}, "1": {ID: 1}}}
	if a.Fingerprint() != b.Fingerprint() {
		t.Error("map order changed the fingerprint")
	}
	c := &Mapper{Targets: map[string]Target{"1": {ID: 1}, "2": {ID: 3}}}
	d := &Mapper{Targets: a.Targets, KeepCountry: true}
	if a.Fingerprint() == c.Fingerprint() || a.Fingerprint() == d.Fingerprint() {
		t.Error("fingerprint ignores the mapping")
	}
}

func TestListFiles(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"raw_2026-11-25.parquet", "raw_2026-11-24.parquet", "raw_2026-11-26.parquet",
		".raw_2026-11-26.parquet.tmp.1", "notes.txt"} {
		if err := writeFile(dir+"/"+n, nil); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := ListFiles(dir, "2026-11-25", "")
	if err != nil || len(fs) != 2 || fs[0].Day != "2026-11-25" || fs[1].Day != "2026-11-26" {
		t.Fatalf("%v %+v", err, fs)
	}
}
