package conn

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

func TestNormalizeServer(t *testing.T) {
	ok := map[string]string{
		"https://hachi.example.com":   "https://hachi.example.com",
		" https://hachi.example.com/": "https://hachi.example.com",
		"hachi.example.com":           "https://hachi.example.com",
		"http://127.0.0.1:18100":      "http://127.0.0.1:18100",
		"https://h.example.com:443":   "https://h.example.com",
		"http://h.example.com:80/":    "http://h.example.com",
		"http://[::1]:18140":          "http://[::1]:18140",
	}
	for in, want := range ok {
		got, err := NormalizeServer(in)
		if err != nil || got != want {
			t.Errorf("NormalizeServer(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "   ", "ftp://h.example.com", "https://", "https://u:p@h.example.com",
		"https://h.example.com/v1", "https://h.example.com?x=1", "https://h_x.example.com"} {
		if got, err := NormalizeServer(in); err == nil {
			t.Errorf("NormalizeServer(%q) = %q, want an error", in, got)
		}
	}
}

func TestTokenKey(t *testing.T) {
	if got := TokenKey("http://127.0.0.1:18140"); got != "http://127.0.0.1:18140 设备令牌" {
		t.Error(got)
	}
	if HostOf("http://127.0.0.1:18140") != "127.0.0.1:18140" || !IsLoopback("http://localhost:1") || IsLoopback("https://hachi.example.com") {
		t.Error("HostOf / IsLoopback")
	}
}

func TestNormalizeCode(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"k7qx-4m9p", "K7QX4M9P", true},
		{" K7QX 4M9P\n", "K7QX4M9P", true},
		{"K7QX–4M9P", "K7QX4M9P", true},
		{"K7QX4M9P", "K7QX4M9P", true},
		{"K0QX", "KQX", false}, // 0 is not in the alphabet
		{"ilo1", "", false},
		{"", "", true},
	}
	for _, c := range cases {
		got, ok := NormalizeCode(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("NormalizeCode(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestMessage(t *testing.T) {
	refused := dialRefused(t)
	cases := []struct {
		err  error
		kind Kind
		has  string
	}{
		{nil, KindNone, ""},
		{context.Canceled, KindCanceled, "取消"},
		{&api.Error{Code: api.CodePairCodeInvalid, Status: 401}, KindRequest, "配对码无效"},
		{&api.Error{Code: api.CodeUnauthorized, Status: 401}, KindUnauthorized, "吊销"},
		{&api.Error{Code: api.CodeRateLimited, Status: 429, RetryAfter: 6 * time.Second}, KindRequest, "6 秒后"},
		{&api.Error{Code: api.CodeForbidden, Status: 403}, KindRequest, "没有权限"},
		{&api.Error{Code: api.CodeUnavailable, Status: 503}, KindServer, "数据库"},
		{&api.Error{Code: "brand_new", Status: 418}, KindRequest, "拒绝"},
		{&api.Error{Code: "brand_new", Status: 599}, KindServer, "服务端出错"},
		{&api.Error{Code: api.CodeNotFound, Status: 404, Edge: true}, KindNotHachi, "不是 hachi"},
		{&api.Error{Code: api.CodeUnavailable, Status: 502, Edge: true}, KindServer, "代理"},
		{&api.Error{Code: api.CodeUnauthorized, Status: 401, Edge: true}, KindNotHachi, "不是 hachi"},
		{&api.Error{Code: api.CodeInternal, Status: 501, Edge: true}, KindNotHachi, "HTTP 501"},
		{&api.Error{Code: api.CodeUnavailable, Status: 530, Edge: true}, KindServer, "没在运行"},
		{ErrNotHachi, KindNotHachi, "不是 hachi"},
		{&net.DNSError{Err: "no such host", Name: "nope.invalid", IsNotFound: true}, KindOffline, "找不到服务器 nope.invalid"},
		{refused, KindOffline, "拒绝连接"},
		{context.DeadlineExceeded, KindOffline, "超时"},
		{errors.New("hachi: decode GET /v1/me response: bad"), KindServer, "出错了"},
	}
	for _, c := range cases {
		if k := Classify(c.err); k != c.kind {
			t.Errorf("Classify(%v) = %v, want %v", c.err, k, c.kind)
		}
		if m := Message(c.err); !strings.Contains(m, c.has) {
			t.Errorf("Message(%v) = %q, want it to contain %q", c.err, m, c.has)
		}
	}
}

func TestMessageTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler()) // a certificate nobody trusts
	defer srv.Close()
	_, err := client.New(srv.URL, "", client.Options{}).Me(context.Background())
	if Classify(err) != KindOffline || !strings.Contains(Message(err), "证书") {
		t.Errorf("untrusted cert: %v → %v %q", err, Classify(err), Message(err))
	}
	plain := httptest.NewServer(http.NotFoundHandler()) // https:// to a plain http port
	defer plain.Close()
	_, err = client.New(strings.Replace(plain.URL, "http://", "https://", 1), "", client.Options{}).Me(context.Background())
	if Classify(err) != KindOffline || !strings.Contains(Message(err), "TLS") {
		t.Errorf("https to http: %v → %v %q", err, Classify(err), Message(err))
	}
}

func dialRefused(t *testing.T) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	_, err = client.New("http://"+addr, "", client.Options{}).Me(context.Background())
	if err == nil {
		t.Fatal("dialed a closed port")
	}
	return err
}

func TestAfter(t *testing.T) {
	unauth := &api.Error{Code: api.CodeUnauthorized, Status: 401}
	boom := &api.Error{Code: api.CodeInternal, Status: 500}
	refused := &net.OpError{Op: "dial", Err: errors.New("x")}
	cases := []struct {
		s    State
		err  error
		next State
		drop bool
	}{
		{Checking, nil, Online, false},
		{Checking, unauth, Revoked, true},
		{Checking, refused, Offline, false},
		{Checking, boom, Offline, false},
		{Checking, ErrNotHachi, Offline, false},
		{Online, unauth, Revoked, true},
		{Online, refused, Offline, false},
		{Online, boom, Online, false},
		{Online, &api.Error{Code: api.CodeForbidden, Status: 403}, Online, false},
		{Online, context.Canceled, Online, false},
		{Offline, nil, Online, false},
		{Offline, refused, Offline, false},
		{Offline, unauth, Revoked, true},
		{Unpaired, nil, Unpaired, false},
		{Revoked, nil, Revoked, false},
	}
	for _, c := range cases {
		next, drop := After(c.s, c.err)
		if next != c.next || drop != c.drop {
			t.Errorf("After(%v, %v) = %v, %v; want %v, %v", c.s, c.err, next, drop, c.next, c.drop)
		}
	}
}

// memSecrets is a keychain in memory.
type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Get(k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	if !ok {
		return nil, ErrNoSecret
	}
	return []byte(v), nil
}
func (s *memSecrets) Set(k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = string(v)
	return nil
}
func (s *memSecrets) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, k)
	return nil
}

// fakeHachi answers /v1/me, /v1/console/pair and /v1/server as hachi
// does; revoke() makes the token stop working.
type fakeHachi struct {
	mu      sync.Mutex
	token   string
	code    string
	revoked bool
	origin  bool // send X-Hachi: 1
}

func (f *fakeHachi) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.origin {
		w.Header().Set(api.HeaderHachi, api.HachiHeaderValue)
	}
	fail := func(code api.ErrorCode) {
		w.WriteHeader(code.Status())
		json.NewEncoder(w).Encode(api.ErrorResponse{Error: &api.Error{Code: code, Message: string(code)}})
	}
	switch r.URL.Path {
	case api.PathPair:
		var req api.PairRequest
		json.NewDecoder(r.Body).Decode(&req)
		if req.Code != f.code || f.code == "" {
			fail(api.CodePairCodeInvalid)
			return
		}
		f.code = ""
		json.NewEncoder(w).Encode(api.PairResponse{Token: f.token, Device: api.Device{ID: 7, Name: req.DeviceName, Role: api.RoleAdmin}})
	case api.PathMe:
		if r.Header.Get("Authorization") != "Bearer "+f.token || f.revoked {
			fail(api.CodeUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(api.Me{Kind: api.TokenDevice, ID: 7, Name: "m42", Role: api.RoleAdmin})
	default:
		fail(api.CodeNotFound)
	}
}

const tok = "hk_dev_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestConnFlow(t *testing.T) {
	f := &fakeHachi{token: tok, code: "K7QX4M9P", origin: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	sec := &memSecrets{m: map[string]string{}}
	changes := 0
	c := New(Options{Secrets: sec, OnChange: func() { changes++ }})
	ctx := context.Background()

	// No token: unpaired.
	if s := c.Restore(srv.URL); s != Unpaired || c.API() != nil {
		t.Fatalf("restore without token: %v", s)
	}
	// A wrong code, then the right one, typed loosely.
	if _, err := c.Pair(ctx, srv.URL, "WRONG234", "m42"); Classify(err) != KindRequest || !strings.Contains(Message(err), "配对码无效") {
		t.Fatalf("wrong code: %v", err)
	}
	if _, err := c.Pair(ctx, srv.URL+"/", "k7qx-4m9p", "m42"); err != nil {
		t.Fatal(err)
	}
	st := c.Status()
	if st.State != Online || st.Me == nil || st.Me.Role != api.RoleAdmin || st.Server != srv.URL {
		t.Fatalf("after pair: %+v", st)
	}
	if v, _ := sec.Get(TokenKey(srv.URL)); string(v) != tok {
		t.Fatalf("keychain has %q", v)
	}
	// The same code a second time.
	if _, err := c.Pair(ctx, srv.URL, "K7QX4M9P", "m42"); !client.IsCode(err, api.CodePairCodeInvalid) {
		t.Fatalf("reused code: %v", err)
	}

	// A restart: the token is read back and /v1/me says yes.
	c2 := New(Options{Secrets: sec})
	if s := c2.Restore(srv.URL); s != Checking {
		t.Fatalf("restore: %v", s)
	}
	if err := c2.Probe(ctx); err != nil || c2.Status().State != Online {
		t.Fatalf("probe: %v %v", err, c2.Status().State)
	}

	// Revoked on the server: any request's 401 drops the token.
	f.mu.Lock()
	f.revoked = true
	f.mu.Unlock()
	session := c2.Session()
	if _, err := c2.API().Me(ctx); !client.IsCode(err, api.CodeUnauthorized) {
		t.Fatalf("revoked me: %v", err)
	}
	if st := c2.Status(); st.State != Revoked || st.Err == nil {
		t.Fatalf("after 401: %+v", st)
	}
	if session.Err() == nil {
		t.Error("the session was not canceled")
	}
	if _, err := sec.Get(TokenKey(srv.URL)); !errors.Is(err, ErrNoSecret) {
		t.Errorf("token still in the keychain: %v", err)
	}
	if changes == 0 {
		t.Error("OnChange never ran")
	}
}

func TestConnOffline(t *testing.T) {
	f := &fakeHachi{token: tok, origin: true}
	srv := httptest.NewServer(f)
	sec := &memSecrets{m: map[string]string{TokenKey(srv.URL): tok}}
	c := New(Options{Secrets: sec})
	c.Restore(srv.URL)
	url := srv.URL
	srv.Close() // the server goes away
	if err := c.Probe(context.Background()); Classify(err) != KindOffline {
		t.Fatalf("probe of a closed server: %v", err)
	}
	if st := c.Status(); st.State != Offline || st.Err == nil {
		t.Fatalf("state %+v", st)
	}
	if _, err := sec.Get(TokenKey(url)); err != nil {
		t.Error("offline dropped the token")
	}
}

func TestPairNotHachi(t *testing.T) {
	// 200 without X-Hachi, as a catch-all web server.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer ok.Close()
	// 404 without X-Hachi.
	nf := httptest.NewServer(http.NotFoundHandler())
	defer nf.Close()
	c := New(Options{Secrets: &memSecrets{m: map[string]string{}}})
	for _, u := range []string{ok.URL, nf.URL} {
		_, err := c.Pair(context.Background(), u, "K7QX4M9P", "m42")
		if Classify(err) != KindNotHachi || !strings.Contains(Message(err), "不是 hachi") {
			t.Errorf("%s: %v → %v %q", u, err, Classify(err), Message(err))
		}
	}
	if c.Status().State != Unpaired {
		t.Error("a failed pair changed the state")
	}
}

// Two servers, one keychain: a 401 on one revokes it alone; the other's
// token, session and state stay.
func TestConnsIndependent(t *testing.T) {
	fa, fb := &fakeHachi{token: tok, origin: true}, &fakeHachi{token: tok, origin: true}
	sa, sb := httptest.NewServer(fa), httptest.NewServer(fb)
	defer sa.Close()
	defer sb.Close()
	sec := &memSecrets{m: map[string]string{TokenKey(sa.URL): tok, TokenKey(sb.URL): tok}}
	ca, cb := New(Options{Secrets: sec}), New(Options{Secrets: sec})
	ctx := context.Background()
	for _, c := range []struct {
		c   *Conn
		srv string
	}{{ca, sa.URL}, {cb, sb.URL}} {
		if c.c.Restore(c.srv) != Checking || c.c.Probe(ctx) != nil || c.c.Status().State != Online {
			t.Fatalf("%s not online: %+v", c.srv, c.c.Status())
		}
	}
	fb.mu.Lock()
	fb.revoked = true
	fb.mu.Unlock()
	sessionA := ca.Session()
	if err := cb.Probe(ctx); !client.IsCode(err, api.CodeUnauthorized) || cb.Status().State != Revoked {
		t.Fatalf("b: %v %+v", err, cb.Status())
	}
	if _, err := sec.Get(TokenKey(sb.URL)); !errors.Is(err, ErrNoSecret) {
		t.Error("b's token stayed")
	}
	if v, _ := sec.Get(TokenKey(sa.URL)); string(v) != tok || ca.Status().State != Online || sessionA.Err() != nil {
		t.Fatalf("a was touched: %+v", ca.Status())
	}
	if err := ca.Probe(ctx); err != nil || ca.Status().State != Online {
		t.Fatalf("a after b's revoke: %v", err)
	}
	// Pairing b again counts as a pairing (the shell resets its pages).
	fb.mu.Lock()
	fb.revoked, fb.code = false, "K7QX4M9P"
	fb.mu.Unlock()
	if _, err := cb.Pair(ctx, sb.URL, "K7QX4M9P", "m42"); err != nil || cb.Status().Pairs != 1 || ca.Status().Pairs != 0 {
		t.Fatalf("re-pair: %v %+v", err, cb.Status())
	}
}
