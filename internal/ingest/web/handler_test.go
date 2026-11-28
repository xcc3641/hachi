package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

const (
	siteGeo      = "b14eb546-5c23-4a7e-85bc-fa7c6e865f57"
	siteNoGeo    = "81c22530-f548-4622-92da-a0e63254bcfa"
	siteDisabled = "dddddddd-4f10-499c-8157-40afccab9af7"
	testIP       = "203.0.113.77"
	iPhoneUA     = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"
)

type fakeSites struct{}

func (fakeSites) WebsiteKey(_ context.Context, id string) (auth.ProjectRef, error) {
	switch id {
	case siteGeo:
		return auth.ProjectRef{ID: 7, Slug: "site", Geo: true}, nil
	case siteNoGeo:
		return auth.ProjectRef{ID: 8, Slug: "other"}, nil
	case siteDisabled:
		return auth.ProjectRef{ID: 9}, auth.ErrDisabled
	}
	return auth.ProjectRef{}, auth.ErrInvalidKey
}

type testEnv struct {
	h   *Handler
	mux *http.ServeMux
	sp  *spool.Spool
	dir string
	now time.Time
}

func newEnv(t *testing.T, o Options) *testEnv {
	t.Helper()
	dir := t.TempDir()
	opts := spool.DefaultOptions()
	opts.Consumers = []string{"events"}
	sp, err := spool.Open(filepath.Join(dir, "spool"), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sp.Close() })
	e := &testEnv{sp: sp, dir: dir, now: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)}
	o.Keys, o.Spool = fakeSites{}, sp
	o.Now = func() time.Time { return e.now }
	o.Salts = NewSalts(nil, nil, o.Now)
	o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	e.h = New(o)
	e.mux = http.NewServeMux()
	e.h.Register(e.mux)
	return e
}

func (e *testEnv) post(body, ua, ctype string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", PathSend, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5000"
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	r.Header.Set("Content-Type", ctype)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	return w
}

func (e *testEnv) records(t *testing.T) []analytics.Record {
	t.Helper()
	es, err := e.sp.Consumer("events").Read(context.Background(), 100, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	var out []analytics.Record
	for _, x := range es {
		r, err := analytics.Decode(x.Data)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func body(site, name string) string {
	p := map[string]any{"website": site, "hostname": "clipapp.example", "screen": "393x852", "language": "ja-JP",
		"title": "ClipApp", "url": "https://clipapp.example/?utm_source=x.com", "referrer": "https://www.google.com/"}
	if name != "" {
		p["name"], p["data"] = name, map[string]any{"plan": "pro"}
	}
	b, _ := json.Marshal(map[string]any{"type": "event", "payload": p})
	return string(b)
}

func TestSendEndToEnd(t *testing.T) {
	e := newEnv(t, Options{})
	hdr := map[string]string{"X-Forwarded-For": testIP, "CF-IPCountry": "jp", "Origin": "https://clipapp.example"}

	w := e.post(body(siteGeo, ""), iPhoneUA, "application/json", hdr)
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("pageview: %d %s %v", w.Code, w.Body, w.Header())
	}
	var resp SendResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	// sendBeacon / hachi tracker: text/plain.
	e.now = e.now.Add(time.Minute)
	if w := e.post(body(siteGeo, "signup"), iPhoneUA, "text/plain;charset=UTF-8", hdr); w.Code != 200 {
		t.Fatalf("event: %d %s", w.Code, w.Body)
	}
	// Another address → another visitor; same visitor 31 min later → new visit.
	other := map[string]string{"X-Forwarded-For": "198.51.100.1"}
	e.post(body(siteGeo, ""), iPhoneUA, "application/json", other)
	e.now = e.now.Add(31 * time.Minute)
	e.post(body(siteGeo, ""), iPhoneUA, "application/json", hdr)
	// geo off: no country even with the header.
	e.post(body(siteNoGeo, ""), iPhoneUA, "application/json", hdr)

	rs := e.records(t)
	if len(rs) != 5 {
		t.Fatalf("%d records", len(rs))
	}
	a, b, c, d, f := rs[0], rs[1], rs[2], rs[3], rs[4]
	if a.Name != EventPageview || b.Name != "signup" || a.DistinctID != resp.SessionID || a.SessionID != resp.VisitID {
		t.Errorf("names / ids: %+v %+v", a, b)
	}
	if a.DistinctID != b.DistinctID || a.SessionID != b.SessionID || !strings.HasPrefix(a.DistinctID, "w_") {
		t.Error("same visitor within 30 min should share ids")
	}
	if c.DistinctID == a.DistinctID {
		t.Error("another address gave the same visitor")
	}
	if d.DistinctID != a.DistinctID || d.SessionID == a.SessionID {
		t.Error("visit not renewed after 31 min")
	}
	if a.Country != "JP" || f.Country != "" || f.ProjectID != 8 {
		t.Errorf("country: %q %q", a.Country, f.Country)
	}
	if string(a.Props["referrer_domain"]) != `"google.com"` || string(a.Props["utm_source"]) != `"x.com"` || string(b.Props["plan"]) != `"pro"` {
		t.Errorf("props %v / %v", a.Props, b.Props)
	}
	if e.h.Counted(KindAccepted, "event") != 5 {
		t.Errorf("accepted = %d", e.h.Counted(KindAccepted, "event"))
	}

	// The address is nowhere on disk.
	_ = e.sp.Close()
	filepath.Walk(e.dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			raw, _ := os.ReadFile(p)
			if bytes.Contains(raw, []byte(testIP)) || bytes.Contains(raw, []byte("198.51.100.1")) {
				t.Errorf("client address found in %s", p)
			}
		}
		return nil
	})
}

func TestSendRejects(t *testing.T) {
	e := newEnv(t, Options{RatePerSec: 1, Burst: 2})
	check := func(what string, w *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if w.Code != status {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
			return
		}
		if code != "" {
			var b errBody
			if json.Unmarshal(w.Body.Bytes(), &b) != nil || b.Error.Code != code || b.Error.Status != status {
				t.Errorf("%s: body %s", what, w.Body)
			}
		}
		if w.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s: no CORS header", what)
		}
	}
	check("unknown website", e.post(body("11111111-4f10-499c-8157-40afccab9af7", ""), iPhoneUA, "application/json", nil), 400, "bad-request")
	check("disabled", e.post(body(siteDisabled, ""), iPhoneUA, "application/json", nil), 400, "bad-request")
	check("not a uuid", e.post(body("nope", ""), iPhoneUA, "application/json", nil), 400, "bad-request")
	check("bad json", e.post("{", iPhoneUA, "application/json", nil), 400, "bad-request")
	check("bad type", e.post(`{"type":"x","payload":{"website":"`+siteGeo+`"}}`, iPhoneUA, "text/plain", nil), 400, "bad-request")
	check("too large", e.post(`{"type":"event","payload":{"website":"`+siteGeo+`","title":"`+strings.Repeat("x", MaxBody)+`"}}`, iPhoneUA, "text/plain", nil), 413, "payload-too-large")

	bot := e.post(body(siteGeo, ""), "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", "application/json", nil)
	check("bot", bot, 200, "")
	check("no ua", e.post(body(siteGeo, ""), "", "application/json", nil), 200, "")
	if !strings.Contains(bot.Body.String(), "boop") || e.h.Counted(KindBot, "bot") != 1 || e.h.Counted(KindBot, "no_ua") != 1 {
		t.Errorf("bot counters: %d %d", e.h.Counted(KindBot, "bot"), e.h.Counted(KindBot, "no_ua"))
	}
	check("bad data", e.post(`{"type":"event","payload":{"website":"`+siteGeo+`","url":"/","name":"x","data":[1]}}`, iPhoneUA, "text/plain", nil), 400, "bad-request")
	check("ok", e.post(body(siteGeo, ""), iPhoneUA, "application/json", nil), 200, "")
	check("rate limited", e.post(body(siteGeo, ""), iPhoneUA, "application/json", nil), 429, "too-many-requests")
	if n := len(e.records(t)); n != 1 {
		t.Errorf("%d records queued, want 1", n)
	}
}

func TestPreflightAndScript(t *testing.T) {
	e := newEnv(t, Options{})
	r := httptest.NewRequest("OPTIONS", PathSend, nil)
	r.Header.Set("Origin", "https://clipapp.example")
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", "content-type,x-umami-cache")
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Access-Control-Allow-Headers") != "content-type,x-umami-cache" ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Methods"), "POST") || w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("preflight %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest("GET", PathScript, nil))
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/javascript") ||
		w.Header().Get("Cache-Control") != "public, max-age=3600" || !strings.Contains(w.Body.String(), "/api/send") || w.Body.Len() > 8<<10 {
		t.Errorf("script %d %v %d bytes", w.Code, w.Header(), w.Body.Len())
	}
}

func TestIdentifyQueued(t *testing.T) {
	e := newEnv(t, Options{})
	b := `{"type":"identify","payload":{"website":"` + siteGeo + `","hostname":"clipapp.example","id":"user-1","data":{"plan":"pro"}}}`
	if w := e.post(b, iPhoneUA, "application/json", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rs := e.records(t)
	if len(rs) != 2 || rs[0].Kind != analytics.KindIdentify || rs[1].Kind != analytics.KindPeopleSet {
		t.Fatalf("%+v", rs)
	}
}

func TestEventKeepsNameDropsEmail(t *testing.T) {
	e := newEnv(t, Options{})
	b := `{"type":"event","payload":{"website":"` + siteGeo + `","hostname":"clipapp.example","url":"/","name":"signup","data":{"name":"pricing","$email":"a@example.com","plan":"pro"}}}`
	if w := e.post(b, iPhoneUA, "text/plain", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rs := e.records(t)
	if len(rs) != 1 || rs[0].Props["name"] == nil || rs[0].Props["plan"] == nil || rs[0].Props["$email"] != nil {
		t.Fatalf("%+v", rs)
	}
}

func TestIdentifyPersonalStripped(t *testing.T) {
	e := newEnv(t, Options{})
	b := `{"type":"identify","payload":{"website":"` + siteGeo + `","hostname":"clipapp.example","id":"user-1","data":{"email":"a@example.com","$Name":"N","plan":"pro"}}}`
	if w := e.post(b, iPhoneUA, "application/json", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rs := e.records(t)
	if len(rs) != 2 || len(rs[1].Props) != 1 || rs[1].Props["plan"] == nil {
		t.Fatalf("%+v", rs)
	}
	// Only personal data: the identify stays, the empty people_set goes.
	b = `{"type":"identify","payload":{"website":"` + siteGeo + `","hostname":"clipapp.example","id":"user-2","data":{"email":"a@example.com"}}}`
	if w := e.post(b, iPhoneUA, "application/json", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if n := e.sp.Stats().LastSeq; n != 3 {
		t.Fatalf("queued %d records, want 3 (no empty people_set)", n)
	}
}

// TestWebsiteKeysAndSalts runs against Postgres: a website id registered
// with its original value resolves from the cache and turns geo on; salts
// survive a restart and old months are deleted.
func TestWebsiteKeysAndSalts(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	if _, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "site-demo", ShortPrefix: "SITEDEMO"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateIngestKeyValue(ctx, auth.ServerActor, "site-demo", auth.KeyUmami, "not-a-uuid", ""); err == nil {
		t.Error("bad website id accepted")
	}
	if _, err := svc.CreateIngestKeyValue(ctx, auth.ServerActor, "site-demo", auth.KeyAnalytics, siteGeo, ""); err == nil {
		t.Error("--key accepted for kind analytics")
	}
	k, err := svc.CreateIngestKeyValue(ctx, auth.ServerActor, "site-demo", auth.KeyUmami, strings.ToUpper(siteGeo), "clipapp.example")
	if err != nil || k.Key != siteGeo || k.Kind != auth.KeyUmami {
		t.Fatalf("%+v %v", k, err)
	}
	ref, err := svc.WebsiteKey(ctx, strings.ToUpper(siteGeo))
	if err != nil || ref.Slug != "site-demo" || !ref.Geo {
		t.Fatalf("resolve: %+v %v", ref, err)
	}
	if _, err := svc.WebsiteKey(ctx, siteNoGeo); err != auth.ErrInvalidKey {
		t.Errorf("unknown: %v", err)
	}
	if _, err := svc.IngestKey(ctx, siteGeo); err != auth.ErrInvalidKey {
		t.Errorf("website id works as an ingest key: %v", err)
	}

	now := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `INSERT INTO web_salts (month, salt) VALUES ('2026-09-01', $1), ('2026-10-01', $1)`, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	a := NewSalts(pool, nil, func() time.Time { return now })
	if err := a.Load(ctx); err != nil {
		t.Fatal(err)
	}
	b := NewSalts(pool, nil, func() time.Time { return now })
	if err := b.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Current(now), b.Current(now)) {
		t.Error("a restart got another salt for the same month")
	}
	var months []string
	rows, _ := pool.Query(ctx, `SELECT to_char(month, 'YYYY-MM') FROM web_salts ORDER BY month`)
	for rows.Next() {
		var m string
		_ = rows.Scan(&m)
		months = append(months, m)
	}
	if strings.Join(months, ",") != "2026-10,2026-11" {
		t.Errorf("months kept: %v", months)
	}
}
