package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

func iss(id int64, short string, firstMs int64, level api.Level) api.Issue {
	return api.Issue{ID: id, ShortID: short, Project: "clipapp", Title: "Crash " + short, Level: level,
		Status: api.StatusUnresolved, Count: 3, FirstSeenMs: firstMs, LastSeenMs: firstMs, FirstRelease: "com.acme.tide@1.5.0+27"}
}

func reg(i api.Issue, atMs int64) api.Issue {
	i.Status, i.RegressedAtMs, i.RegressedRelease = api.StatusRegressed, atMs, "com.acme.tide@1.5.1+28"
	return i
}

func ids(ns []Notice) []string {
	var out []string
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}

var on = Prefs{Enabled: true}

func TestFirstPollNotifiesNothing(t *testing.T) {
	st, out := Decide(State{}, on, []api.Issue{iss(1, "C-1", 100, "error"), iss(2, "C-2", 200, "error")}, []api.Issue{reg(iss(3, "C-3", 50, "error"), 150)})
	if len(out) != 0 || !st.Init || st.New.Ms != 200 || st.Reg.Ms != 150 {
		t.Fatalf("%+v %v", st, ids(out))
	}
	// An empty first list is a baseline too.
	st, out = Decide(State{}, on, nil, nil)
	if len(out) != 0 || !st.Init {
		t.Fatalf("%+v %v", st, ids(out))
	}
	// Now anything is new.
	_, out = Decide(st, on, []api.Issue{iss(1, "C-1", 100, "error")}, nil)
	if len(out) != 1 {
		t.Fatalf("%v", ids(out))
	}
}

func TestNewIssuesOnceEach(t *testing.T) {
	st, _ := Decide(State{}, on, []api.Issue{iss(1, "C-1", 100, "error")}, nil)
	list := []api.Issue{iss(3, "C-3", 300, "fatal"), iss(2, "C-2", 300, "error"), iss(1, "C-1", 100, "error")}
	st, out := Decide(st, on, list, nil)
	if got := ids(out); len(got) != 2 || got[0] != "hachi://issue/C-3" || got[1] != "hachi://issue/C-2" {
		t.Fatalf("%v", got)
	}
	n := out[0]
	if n.Title != "Crash C-3" || n.Subtitle != "新 issue · clipapp" || n.Body != "C-3 · 3 次 · 1.5.0+27" || n.Group != "clipapp" {
		t.Errorf("%+v", n)
	}
	// The same list again: nothing.
	st, out = Decide(st, on, list, nil)
	if len(out) != 0 {
		t.Fatalf("again: %v", ids(out))
	}
	// A third issue at the same millisecond as the mark still counts.
	_, out = Decide(st, on, append([]api.Issue{iss(4, "C-4", 300, "error")}, list...), nil)
	if got := ids(out); len(got) != 1 || got[0] != "hachi://issue/C-4" {
		t.Fatalf("same ms: %v", got)
	}
}

func TestRegressionNotifiedEachTime(t *testing.T) {
	a := iss(1, "C-1", 100, "error")
	st, _ := Decide(State{}, on, []api.Issue{a}, nil)
	st, out := Decide(st, on, []api.Issue{a}, []api.Issue{reg(a, 500)})
	if len(out) != 1 || out[0].Subtitle != "回归 · clipapp" || out[0].Body != "C-1 · 3 次 · 1.5.1+28" {
		t.Fatalf("%+v", out)
	}
	st, out = Decide(st, on, []api.Issue{a}, []api.Issue{reg(a, 500)})
	if len(out) != 0 {
		t.Fatalf("same regression again: %v", ids(out))
	}
	// Resolved, then regressed again later: notified again.
	_, out = Decide(st, on, []api.Issue{a}, []api.Issue{reg(a, 900)})
	if len(out) != 1 {
		t.Fatalf("second regression: %v", ids(out))
	}
	// A listed issue no longer regressed is not one.
	resolved := reg(a, 1000)
	resolved.Status = api.StatusResolved
	if _, out = Decide(st, on, nil, []api.Issue{resolved}); len(out) != 0 {
		t.Fatalf("resolved: %v", ids(out))
	}
}

func TestNewAndRegressedOnce(t *testing.T) {
	st, _ := Decide(State{}, on, nil, nil)
	b := iss(2, "C-2", 200, "error")
	_, out := Decide(st, on, []api.Issue{b}, []api.Issue{reg(b, 210)})
	if len(out) != 1 || out[0].Subtitle != "回归 · clipapp" {
		t.Fatalf("%+v", out)
	}
}

func TestSwitchAndLevel(t *testing.T) {
	st, _ := Decide(State{}, on, nil, nil)
	list := []api.Issue{iss(1, "C-1", 100, "warning"), iss(2, "C-2", 110, "error"), iss(3, "C-3", 120, ""), iss(4, "C-4", 130, "fatal")}
	// Off: nothing, but the marks move, so turning it on notifies nothing old.
	off, out := Decide(st, Prefs{}, list, nil)
	if len(out) != 0 || off.New.Ms != 130 {
		t.Fatalf("off: %v %+v", ids(out), off)
	}
	if _, out = Decide(off, on, list, nil); len(out) != 0 {
		t.Fatalf("turned on: %v", ids(out))
	}
	// Errors only: the warning is left out.
	_, out = Decide(st, Prefs{Enabled: true, ErrorOnly: true}, list[:3], nil)
	if got := ids(out); len(got) != 2 || got[0] != "hachi://issue/C-3" || got[1] != "hachi://issue/C-2" {
		t.Fatalf("errors only: %v", got)
	}
}

func TestManyBecomeOne(t *testing.T) {
	st, _ := Decide(State{}, on, nil, nil)
	var list []api.Issue
	for i := int64(1); i <= 5; i++ {
		list = append(list, iss(i, "C-"+string(rune('0'+i)), 100*i, "error"))
	}
	_, out := Decide(st, on, list, nil)
	if len(out) != 1 || out[0].ID != "hachi://project/clipapp/issues" || out[0].Title != "5 个新 issue 或回归" || out[0].Body != "C-5、C-4、C-3、…" {
		t.Fatalf("%+v", out)
	}
}

func TestDecideKeepsInput(t *testing.T) {
	st := State{Init: true, New: Mark{Ms: 100, IDs: []int64{1}}}
	keep := append([]int64(nil), st.New.IDs...)
	Decide(st, on, []api.Issue{iss(2, "C-2", 100, "error")}, nil)
	if len(st.New.IDs) != len(keep) {
		t.Errorf("Decide changed its input: %v", st.New.IDs)
	}
}

// fakeIssues is a GET /v1/issues; missing = 404 as before the route exists.
type fakeIssues struct {
	mu        sync.Mutex
	missing   bool
	newest    []api.Issue
	regressed []api.Issue
	asked     []string
}

func (f *fakeIssues) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set(api.HeaderHachi, api.HachiHeaderValue)
	f.asked = append(f.asked, r.URL.RawQuery)
	if f.missing || r.URL.Path != api.PathIssues {
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(api.ErrorResponse{Error: &api.Error{Code: api.CodeNotFound, Message: "no such route"}})
		return
	}
	list := f.newest
	if r.URL.Query().Get("status") == "regressed" {
		list = f.regressed
	}
	json.NewEncoder(w).Encode(api.IssueListResponse{Issues: list})
}

func TestNotifierPolls(t *testing.T) {
	f := &fakeIssues{missing: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	cl := client.New(srv.URL, "hk_dev_x", client.Options{})
	rec := &Recorder{}
	store := FileStore{Path: filepath.Join(t.TempDir(), "notify.json")}
	online := true
	sources := func() []Source {
		src := Source{Server: srv.URL, Name: "本地", On: true}
		if online {
			src.Client = cl
		}
		return []Source{src}
	}
	n := New(Options{Store: store, Sender: rec, Sources: sources})
	if n.Prefs() != DefaultPrefs {
		t.Fatalf("prefs %+v", n.Prefs())
	}
	// Before the server has the route: a quiet error, nothing remembered.
	if _, err := n.Poll(t.Context()); err != ErrNoIssueAPI {
		t.Fatalf("404: %v", err)
	}
	if n.State(srv.URL).Init {
		t.Fatal("a 404 took the marks")
	}
	// The route comes: the first poll takes the marks.
	f.mu.Lock()
	f.missing, f.newest = false, []api.Issue{iss(1, "C-1", 100, "error")}
	f.mu.Unlock()
	if out, err := n.Poll(t.Context()); err != nil || len(out) != 0 {
		t.Fatalf("first: %v %v", out, err)
	}
	// A new error and a regression; then a new warning, left out.
	f.mu.Lock()
	f.newest = []api.Issue{iss(5, "C-5", 300, "warning"), iss(2, "C-2", 200, "error"), iss(1, "C-1", 100, "error")}
	f.regressed = []api.Issue{reg(iss(1, "C-1", 100, "error"), 250)}
	f.mu.Unlock()
	if _, err := n.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := ids(rec.Notices())
	link := func(id string) string { return "hachi://issue/" + id + "?server=" + url.QueryEscape(srv.URL) }
	if len(got) != 2 || got[0] != link("C-1") || got[1] != link("C-2") {
		t.Fatalf("sent %v", got)
	}
	for _, q := range f.asked[len(f.asked)-2:] {
		if q != "limit=20&sort=first_seen&status=all" && q != "limit=20&sort=last_seen&status=regressed" {
			t.Errorf("query %q", q)
		}
	}
	// The marks and the switches outlive the app.
	n.SetPrefs(Prefs{Enabled: false})
	n2 := New(Options{Store: store, Sender: rec, Sources: sources})
	if n2.Prefs().Enabled || n2.State(srv.URL).New.Ms != 300 || n2.State(srv.URL).Reg.Ms != 250 {
		t.Fatalf("reloaded %+v %+v", n2.Prefs(), n2.State(srv.URL))
	}
	// Offline: nothing asked.
	online = false
	before := len(f.asked)
	if _, err := n2.Poll(t.Context()); err != nil || len(f.asked) != before {
		t.Fatalf("offline poll asked: %v", err)
	}
	for _, s := range rec.Notices() {
		t.Logf("sent: %s | %s | %s | %s", s.ID, s.Title, s.Subtitle, s.Body)
	}
}

func TestTag(t *testing.T) {
	ns := []Notice{{ID: "hachi://issue/C-1", Subtitle: "新 issue · clipapp"}, {ID: "hachi://project/clipapp/issues"}}
	one := Tag(ns, Source{Server: "https://hachi.example.com", Name: "线上"})
	if one[0].Subtitle != "新 issue · clipapp" || one[0].ID != "hachi://issue/C-1?server=https%3A%2F%2Fhachi.example.com" {
		t.Errorf("one server: %+v", one[0])
	}
	two := Tag(ns, Source{Server: "https://hachi.example.com", Name: "线上", Label: true})
	if two[0].Subtitle != "线上 · 新 issue · clipapp" || two[1].Subtitle != "线上" {
		t.Errorf("two servers: %+v", two)
	}
	if ns[0].Subtitle != "新 issue · clipapp" {
		t.Error("Tag changed its input")
	}
	if got := ServerLink("hachi://x?a=1", "http://127.0.0.1:18142"); got != "hachi://x?a=1&server=http%3A%2F%2F127.0.0.1%3A18142" {
		t.Error(got)
	}
}

// Two servers: each keeps its own marks, the switch of one does not mute
// the other, and a server failing does not stop the other.
func TestNotifierServers(t *testing.T) {
	fa, fb := &fakeIssues{}, &fakeIssues{}
	sa, sb := httptest.NewServer(fa), httptest.NewServer(fb)
	defer sa.Close()
	defer sb.Close()
	ca, cb := client.New(sa.URL, "hk_dev_a", client.Options{}), client.New(sb.URL, "hk_dev_b", client.Options{})
	rec := &Recorder{}
	aOn := false
	n := New(Options{Store: &MemStore{}, Sender: rec, Sources: func() []Source {
		return []Source{
			{Server: sa.URL, Name: "本地", Label: true, Client: ca, On: aOn},
			{Server: sb.URL, Name: "线上", Label: true, Client: cb, On: true},
		}
	}})
	set := func(f *fakeIssues, list ...api.Issue) {
		f.mu.Lock()
		f.newest = list
		f.mu.Unlock()
	}
	set(fa, iss(1, "A-1", 100, "error"))
	set(fb, iss(1, "B-1", 500, "error"))
	if out, err := n.Poll(t.Context()); err != nil || len(out) != 0 {
		t.Fatalf("baseline: %v %v", out, err)
	}
	if n.State(sa.URL).New.Ms != 100 || n.State(sb.URL).New.Ms != 500 {
		t.Fatalf("marks %+v %+v", n.State(sa.URL), n.State(sb.URL))
	}
	// Same issue id, other servers: both new; 本地 is off by its switch.
	set(fa, iss(2, "A-2", 200, "error"), iss(1, "A-1", 100, "error"))
	set(fb, iss(2, "B-2", 600, "error"), iss(1, "B-1", 500, "error"))
	out, err := n.Poll(t.Context())
	if err != nil || len(out) != 1 || out[0].Subtitle != "线上 · 新 issue · clipapp" || out[0].ID != "hachi://issue/B-2?server="+url.QueryEscape(sb.URL) {
		t.Fatalf("second: %+v %v", out, err)
	}
	if n.State(sa.URL).New.Ms != 200 {
		t.Error("a server switched off kept its old mark (would notify history when turned on)")
	}
	// 本地 on; 线上 down: 本地 still notifies.
	aOn = true
	set(fa, iss(3, "A-3", 300, "error"), iss(2, "A-2", 200, "error"))
	sb.Close()
	out, err = n.Poll(t.Context())
	if err == nil || len(out) != 1 || out[0].Subtitle != "本地 · 新 issue · clipapp" {
		t.Fatalf("third: %+v %v", out, err)
	}
}
