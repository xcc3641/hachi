package web

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
)

func TestSplitQuery(t *testing.T) {
	rest, utm, clicks := SplitQuery("a=1&utm_source=chatgpt.com&UTM_Medium=cpc&b=x%20y&fbclid=IwZX&utm_campaign=%E6%98%A5&gclid=1&gclid=2&&c")
	if rest != "a=1&b=x%20y&c" {
		t.Errorf("rest %q", rest)
	}
	if want := map[string]string{"utm_source": "chatgpt.com", "utm_medium": "cpc", "utm_campaign": "春"}; !reflect.DeepEqual(utm, want) {
		t.Errorf("utm %v", utm)
	}
	if want := []string{"fbclid", "gclid"}; !reflect.DeepEqual(clicks, want) {
		t.Errorf("clicks %v", clicks)
	}
	if r, u, c := SplitQuery(""); r != "" || u != nil || c != nil {
		t.Error("empty")
	}
}

func TestReferrerDomain(t *testing.T) {
	cases := map[[2]string]string{
		{"https://www.google.com/search?q=x", "clipapp.example"}: "google.com",
		{"https://l.threads.com/", "clipapp.example"}:            "l.threads.com",
		{"/", "clipapp.example"}:                                 "",
		{"https://clipapp.example/en", "clipapp.example"}:        "",
		{"https://clipapp.example/en", "clipapp.example"}:        "",
		{"https://clipapp.example:8443/x", "clipapp.example"}:    "",
		{"android-app://com.google.android.gm/", "a.app"}:        "com.google.android.gm",
		{"/blog", ""}: "",
		{"https://news.ycombinator.com/item?id=1", ""}: "news.ycombinator.com",
	}
	for in, want := range cases {
		if got := ReferrerDomain(in[0], in[1]); got != want {
			t.Errorf("ReferrerDomain(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestParsePage(t *testing.T) {
	pg, err := ParsePage(Payload{
		Hostname: "clipapp.example", URL: "https://clipapp.example/en/%E6%96%87%E6%A1%A3?x=1&utm_source=x.com&gclid=abc#install",
		Referrer: "https://www.reddit.com/r/vlog/", Title: strings.Repeat("t", 600),
	})
	if err != nil {
		t.Fatal(err)
	}
	if pg.Path != "/en/文档#install" || pg.Query != "x=1" || pg.Hostname != "clipapp.example" || pg.ReferrerDomain != "reddit.com" ||
		pg.UTM["utm_source"] != "x.com" || !reflect.DeepEqual(pg.ClickIDs, []string{"gclid"}) || len([]rune(pg.Title)) != MaxTitle {
		t.Errorf("%+v", pg)
	}
	// Path-only URL resolves against the hostname; /undefined is no path.
	pg, _ = ParsePage(Payload{Hostname: "a.app", URL: "/undefined"})
	if pg.Path != "" || pg.Hostname != "a.app" {
		t.Errorf("%+v", pg)
	}
	pg, _ = ParsePage(Payload{URL: "https://b.app/x"})
	if pg.Hostname != "b.app" || pg.Path != "/x" {
		t.Errorf("hostname from url: %+v", pg)
	}
	if _, err := ParsePage(Payload{Hostname: "a.app", URL: "http://[::1"}); err == nil {
		t.Error("bad url accepted")
	}
}

func TestEventRecord(t *testing.T) {
	now := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	in := Input{
		ProjectID: 9, Now: now, Visitor: "w_0123", VisitID: "6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4", Country: "JP",
		UA: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1",
		Payload: Payload{
			Website: "b14eb546-5c23-4a7e-85bc-fa7c6e865f57", Hostname: "clipapp.example", Screen: "393x852", Language: "ja-JP",
			Title: "ClipApp", URL: "https://clipapp.example/download?source=hero&utm_medium=social", Referrer: "/",
			Name: "download-redirect", Data: json.RawMessage(`{"plan":"pro","path":"/x","n":12345678901234567890}`), Tag: "b",
		},
	}
	r, err := EventRecord(in)
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != analytics.KindTrack || r.Name != "download-redirect" || r.DistinctID != "w_0123" || r.SessionID != in.VisitID ||
		r.Platform != "web" || r.Env != "production" || r.OS != OSiOS || r.Locale != "ja-JP" || r.Country != "JP" ||
		r.TS != now.UnixMilli() || r.ReceivedAt != r.TS || r.ProjectID != 9 || r.SDK != SDK || len(r.ID) != 36 {
		t.Errorf("record %+v", r)
	}
	got, _ := json.Marshal(r.Props)
	want := `{"browser":"Safari","data_path":"/x","device":"mobile","hostname":"clipapp.example","language":"ja-JP","n":12345678901234567890,"os":"iOS","path":"/download","plan":"pro","query":"source=hero","referrer":"/","referrer_domain":"","screen":"393x852","tag":"b","title":"ClipApp","utm_medium":"social"}`
	if string(got) != want {
		t.Errorf("props\n got %s\nwant %s", got, want)
	}

	// No name → $pageview; long names are cut at 50 runes.
	in.Payload.Name, in.Payload.Data = "", nil
	if r, _ := EventRecord(in); r.Name != EventPageview || r.Props["plan"] != nil {
		t.Errorf("pageview %+v", r)
	}
	in.Payload.Name = strings.Repeat("あ", 60)
	if r, _ := EventRecord(in); len([]rune(r.Name)) != 50 {
		t.Errorf("name %q", r.Name)
	}
	for _, bad := range []string{`[1]`, `"x"`, `{`} {
		in.Payload.Data = json.RawMessage(bad)
		if _, err := EventRecord(in); err == nil {
			t.Errorf("data %s accepted", bad)
		}
	}
}

func TestIdentifyRecords(t *testing.T) {
	in := Input{ProjectID: 9, Now: time.Unix(1_800_000_000, 0), Visitor: "w_aa",
		Payload: Payload{ID: "user-123", Data: json.RawMessage(`{"id":"user-123","plan":"pro"}`)}}
	rs, err := IdentifyRecords(in)
	if err != nil || len(rs) != 2 {
		t.Fatalf("%v %+v", err, rs)
	}
	if rs[0].Kind != analytics.KindIdentify || rs[0].DistinctID != "user-123" || rs[0].AnonID != "w_aa" {
		t.Errorf("identify %+v", rs[0])
	}
	if rs[1].Kind != analytics.KindPeopleSet || rs[1].DistinctID != "user-123" || string(rs[1].Props["plan"]) != `"pro"` || rs[1].Props["id"] != nil {
		t.Errorf("people_set %+v", rs[1])
	}
	in.Payload = Payload{Data: json.RawMessage(`{"plan":"free"}`)}
	rs, _ = IdentifyRecords(in)
	if len(rs) != 1 || rs[0].DistinctID != "w_aa" {
		t.Errorf("data only %+v", rs)
	}
}

func TestVisitorIDAndVisits(t *testing.T) {
	salt := make([]byte, 32)
	a := VisitorID(salt, "site", "a.app", "203.0.113.77", "UA")
	if !strings.HasPrefix(a, "w_") || len(a) != 34 {
		t.Fatalf("%q", a)
	}
	for _, other := range []string{
		VisitorID(salt, "site", "a.app", "203.0.113.78", "UA"),
		VisitorID(salt, "site", "a.app", "203.0.113.77", "UA2"),
		VisitorID(salt, "site2", "a.app", "203.0.113.77", "UA"),
		VisitorID(append([]byte{1}, salt[1:]...), "site", "a.app", "203.0.113.77", "UA"),
	} {
		if other == a {
			t.Error("collision")
		}
	}
	if VisitorID(salt, "site", "a.app", "203.0.113.77", "UA") != a {
		t.Error("not stable")
	}

	v := newVisits(2)
	t0 := time.Unix(1_800_000_000, 0)
	s1 := v.touch("x", t0)
	if v.touch("x", t0.Add(29*time.Minute)) != s1 || v.touch("x", t0.Add(58*time.Minute)) != s1 {
		t.Error("visit split before 30 min of inactivity")
	}
	s2 := v.touch("x", t0.Add(88*time.Minute))
	if s2 == s1 {
		t.Error("visit not renewed after 30 min")
	}
	v.touch("y", t0)
	v.touch("z", t0) // evicts x (least recently seen)
	if v.len() != 2 || v.touch("x", t0.Add(89*time.Minute)) == s2 {
		t.Error("LRU did not evict")
	}
}

func TestSaltsMemory(t *testing.T) {
	now := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	s := NewSalts(nil, nil, func() time.Time { return now })
	if err := s.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := s.Current(now)
	if len(a) != 32 || string(s.Current(now.Add(30*time.Second))) != string(a) {
		t.Fatal("salt changed within the month")
	}
	if b := s.Current(now.Add(2 * time.Minute)); string(b) == string(a) || !s.pending {
		t.Fatal("no new salt for the new month")
	}
}
