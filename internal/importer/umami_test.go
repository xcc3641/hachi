package importer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/xcc3641/hachi/internal/ingest/web"
)

func i32(v int32) *int32 { return &v }

func writeAny[T any](t *testing.T, path string, rows []T) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := parquet.NewGenericWriter[T](f)
	if _, err := w.Write(rows); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestUmamiNames(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"chrome", web.OSWindows}: web.BrowserChrome, {"chromium-webview", web.OSAndroid}: web.BrowserChrome,
		{"ios", web.OSiOS}: web.BrowserSafari, {"ios-webview", web.OSiOS}: web.BrowserSafari, {"crios", web.OSiOS}: web.BrowserChrome,
		{"edge-chromium", web.OSWindows}: web.BrowserEdge, {"samsung", web.OSAndroid}: web.BrowserSamsung,
		{"fxios", web.OSiOS}: web.BrowserFirefox, {"instagram", web.OSiOS}: web.BrowserSafari, {"facebook", web.OSAndroid}: web.BrowserChrome,
		{"ie", web.OSWindows}: web.BrowserOther, {"", ""}: "",
	} {
		if got := UmamiBrowser(in[0], in[1]); got != want {
			t.Errorf("browser %v = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"iOS": web.OSiOS, "Android OS": web.OSAndroid, "Mac OS": web.OSmacOS,
		"Windows 10": web.OSWindows, "Windows 7": web.OSWindows, "Linux": web.OSLinux, "Chrome OS": web.OSChromeOS, "BlackBerry OS": web.OSOther} {
		if got := UmamiOS(in); got != want {
			t.Errorf("os %q = %q", in, got)
		}
	}
}

const (
	siteCoco = "b14eb546-5c23-4a7e-85bc-fa7c6e865f57"
	siteKosa = "fae59438-1adb-49b6-89a0-66aea632ffcb"
)

func raw(ts int64, site, name, session string, typ int32, event, path, query, ref string) UmamiRaw {
	return UmamiRaw{Time: &ts, WebsiteID: sp(site), WebsiteName: sp(name), Domain: sp("clipapp.example"), SessionID: sp(session),
		EventType: &typ, EventName: sp(event), URLPath: sp(path), URLQuery: sp(query), ReferrerDomain: sp(ref), ReferrerPath: sp("/"),
		Country: sp("HK"), Device: sp("mobile"), OS: sp("Android OS"), Browser: sp("chromium-webview"), PageTitle: sp("ClipApp")}
}

func TestUmamiEventMatchesLive(t *testing.T) {
	ts := noon("2026-11-26")
	r := raw(ts, siteCoco, "ClipApp", "s1", 2, "google-play-redirect", "/download", "source=sticky_cta&utm_source=threads&fbclid=Iw", "l.threads.com")
	ev := UmamiEvent(r, Target{ID: 3, Slug: "clipapp-web"}, "v-1", map[string]json.RawMessage{"platform": json.RawMessage(`"android"`), "language": json.RawMessage(`"vi"`)})
	if ev.Name != "google-play-redirect" || ev.DistinctID != "u_s1" || ev.SessionID != "v-1" || ev.Platform != "web" || ev.OS != web.OSAndroid ||
		ev.Country != "HK" || ev.ImportSource != SourceUmami || !ev.ReceivedAt.Equal(ev.TS) || ev.Environment != "production" {
		t.Errorf("%+v", ev)
	}
	want := `{"browser":"Chrome","data_language":"vi","device":"mobile","fbclid":true,"hostname":"clipapp.example","os":"Android","path":"/download","platform":"android","query":"source=sticky_cta","referrer":"https://l.threads.com/","referrer_domain":"l.threads.com","title":"ClipApp","utm_source":"threads"}`
	if ev.Props != want {
		t.Errorf("props\n got %s\nwant %s", ev.Props, want)
	}
	// The live mapping of the same visit gives the same keys and spellings.
	live, err := web.EventRecord(web.Input{Now: time.UnixMilli(ts), Visitor: "w_x", VisitID: "v", UA: "Mozilla/5.0 (Linux; Android 14; Pixel 8 Build/AP2A; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/131.0.0.0 Mobile Safari/537.36",
		Payload: web.Payload{Hostname: "clipapp.example", URL: "https://clipapp.example/download?source=sticky_cta&utm_source=threads&fbclid=Iw", Referrer: "https://l.threads.com/",
			Title: "ClipApp", Name: "google-play-redirect", Data: json.RawMessage(`{"platform":"android","language":"vi"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := json.Marshal(live.Props)
	var a, b map[string]any
	_ = json.Unmarshal([]byte(ev.Props), &a)
	_ = json.Unmarshal(lb, &b)
	for k, v := range a {
		if b[k] != v {
			t.Errorf("key %s: imported %v, live %v", k, v, b[k])
		}
	}
	if UmamiEvent(r, Target{ID: 3}, "v-1", nil).EventID != ev.EventID {
		t.Error("event id depends on more than the row")
	}
}

// TestUmamiImport: import → rows and values → re-run unchanged → --force
// adds nothing after FINAL → verify OK → a lost row shows as a diff.
func TestUmamiImport(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	d1, d2 := noon("2026-11-25"), noon("2026-11-26")
	writeAny(t, filepath.Join(e.dir, "umami", "raw", "raw_2026-11-25.parquet"), []UmamiRaw{
		raw(d1, siteCoco, "ClipApp", "s1", 1, "", "/", "utm_source=chatgpt.com", ""),
		raw(d1+10_000, siteCoco, "ClipApp", "s1", 2, "home-scroll-depth", "/", "", ""),
		raw(d1+10_000, siteCoco, "ClipApp", "s1", 2, "home-scroll-depth", "/", "", ""), // duplicate row
		raw(d1+40*60_000, siteCoco, "ClipApp", "s1", 1, "", "/download", "", ""),       // 40 min later: new visit
		raw(d1, siteKosa, "小样卡片", "k1", 1, "", "/", "", ""),                             // unmapped website
		raw(d1, siteCoco, "ClipApp", "s2", 4, "x", "/", "", ""),                        // pixel event
	})
	writeAny(t, filepath.Join(e.dir, "umami", "event_data", "event_data_2026-11-25.parquet"), []UmamiData{
		{Time: ip(d1 + 10_000), WebsiteID: sp(siteCoco), SessionID: sp("s1"), EventID: sp("ev-1"), EventName: sp("home-scroll-depth"), URLPath: sp("/"),
			DataKey: sp("depth"), DataType: i32(2), StringValue: sp("75.0000"), NumberValue: func() *float64 { v := 75.0; return &v }()},
		{Time: ip(d1 + 10_000), WebsiteID: sp(siteCoco), SessionID: sp("s1"), EventID: sp("ev-1"), EventName: sp("home-scroll-depth"), URLPath: sp("/"),
			DataKey: sp("language"), DataType: i32(1), StringValue: sp("en")},
	})
	writeAny(t, filepath.Join(e.dir, "umami", "raw", "raw_2026-11-26.parquet"), []UmamiRaw{
		raw(d2, siteCoco, "ClipApp", "s3", 1, "", "/en", "", "reddit.com"),
	})
	days, err := ListUmamiDays(filepath.Join(e.dir, "umami"), "", "")
	if err != nil || len(days) != 2 || days[0].Data == "" || days[1].Data != "" {
		t.Fatalf("%+v %v", days, err)
	}
	m := &UmamiMapper{Targets: map[string]Target{siteCoco: {ID: e.coco, Slug: "clipapp"}}}
	opt := UmamiOptions{CH: e.conn, PG: e.pool, Mapper: m, Days: days, Pause: -1}
	rep, err := RunUmami(ctx, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Imported != 4 || rep.Skipped[SkipDuplicate] != 1 || rep.Skipped[SkipUnmapped] != 1 || rep.Skipped[SkipOtherType] != 1 ||
		rep.Unmapped["小样卡片 ("+siteKosa+")"] != 1 || rep.Days[0].WithData != 1 {
		t.Fatalf("%+v", rep)
	}

	type row struct {
		Name, Distinct, Session, Country, Props string
	}
	read := func() []row {
		t.Helper()
		rs, err := e.conn.Query(ctx, `SELECT name, distinct_id, session_id, toString(country), toJSONString(props) FROM events FINAL
			WHERE import_source = 'umami' ORDER BY ts, name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var out []row
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.Name, &r.Distinct, &r.Session, &r.Country, &r.Props); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	got := read()
	if len(got) != 4 {
		t.Fatalf("%d rows", len(got))
	}
	pv, ev, later := got[0], got[1], got[2]
	if pv.Name != "$pageview" || pv.Distinct != "u_s1" || pv.Country != "HK" || ev.Name != "home-scroll-depth" {
		t.Errorf("%+v %+v", pv, ev)
	}
	if pv.Session != ev.Session || later.Session == pv.Session || later.Distinct != pv.Distinct {
		t.Errorf("visits: %s %s %s", pv.Session, ev.Session, later.Session)
	}
	var p map[string]any
	_ = json.Unmarshal([]byte(ev.Props), &p)
	if p["depth"] != float64(75) || p["data_language"] != "en" || p["browser"] != "Chrome" || p["referrer_domain"] != "" {
		t.Errorf("event props %s", ev.Props)
	}
	_ = json.Unmarshal([]byte(pv.Props), &p)
	if p["utm_source"] != "chatgpt.com" || p["query"] != nil {
		t.Errorf("pageview props %s", pv.Props)
	}

	// Re-run: both days unchanged. --force: same ids, FINAL count unchanged.
	rep, err = RunUmami(ctx, opt)
	if err != nil || rep.Unchanged != 2 || rep.Imported != 0 {
		t.Fatalf("rerun %+v %v", rep, err)
	}
	opt.Force = true
	if _, err := RunUmami(ctx, opt); err != nil {
		t.Fatal(err)
	}
	if n := len(read()); n != 4 {
		t.Fatalf("after --force: %d rows", n)
	}

	vr, err := VerifyUmami(ctx, UmamiVerifyOptions{CH: e.conn, PG: e.pool, Mapper: m, Days: days})
	if err != nil || !vr.OK || vr.Expected != 4 || vr.InCH != 4 || vr.FileRows != 7 || vr.Skipped != 3 {
		t.Fatalf("verify %+v %v", vr, err)
	}
	vr, _ = VerifyUmami(ctx, UmamiVerifyOptions{CH: e.conn, PG: e.pool, Mapper: m, Days: days, Recount: true})
	if !vr.OK || vr.Days[0].Source != "file" {
		t.Fatalf("recount %+v", vr)
	}
	if err := e.conn.Exec(ctx, `ALTER TABLE events DELETE WHERE import_source = 'umami' AND name = 'home-scroll-depth' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	vr, _ = VerifyUmami(ctx, UmamiVerifyOptions{CH: e.conn, PG: e.pool, Mapper: m, Days: days})
	if vr.OK || vr.Days[0].Diff != -1 || vr.Days[1].Diff != 0 {
		t.Fatalf("verify after a lost row: %+v", vr)
	}
}
