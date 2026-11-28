package auth

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestPairLimitIsGlobal(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	s := New(nil, Options{PairPerMinute: 10, Now: c.now})
	for i := 0; i < 10; i++ {
		if _, ok := s.AllowPair(); !ok {
			t.Fatalf("call %d refused", i+1)
		}
	}
	retry, ok := s.AllowPair()
	if ok || retry <= 0 || retry > 6*time.Second {
		t.Fatalf("11th: ok=%v retry=%v", ok, retry)
	}
	c.t = c.t.Add(6 * time.Second)
	if _, ok := s.AllowPair(); !ok {
		t.Fatal("not refilled after 6 s")
	}
}

func TestFailLimitPerSourceKeepsOnlyHashes(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	s := New(nil, Options{FailBurst: 3, FailPerMinute: 60, Now: c.now})
	const ip = "203.0.113.77"
	viaCF := httptest.NewRequest("GET", "/v1/me", nil)
	viaCF.Header.Set("CF-Connecting-IP", ip)
	direct := httptest.NewRequest("GET", "/v1/me", nil)
	direct.RemoteAddr = ip + ":5555"
	other := httptest.NewRequest("GET", "/v1/me", nil)
	other.RemoteAddr = "198.51.100.1:1"

	for i := 0; i < 3; i++ {
		if _, blocked := s.AuthBlocked(viaCF); blocked {
			t.Fatalf("blocked after %d failures", i)
		}
		s.AuthFailed(viaCF)
	}
	// Same address through RemoteAddr is the same source.
	if retry, blocked := s.AuthBlocked(direct); !blocked || retry <= 0 {
		t.Fatalf("direct: blocked=%v retry=%v", blocked, retry)
	}
	if _, blocked := s.AuthBlocked(other); blocked {
		t.Fatal("another source is blocked")
	}
	c.t = c.t.Add(time.Second)
	if _, blocked := s.AuthBlocked(viaCF); blocked {
		t.Fatal("still blocked after refill")
	}

	// Only salted hashes are held: the raw address appears nowhere in the
	// limiter, in any common encoding.
	dump := fmt.Sprintf("%#v %+v", s.fail, s.fail.m)
	for _, needle := range []string{ip, "203.0.113"} {
		if strings.Contains(dump, needle) {
			t.Fatalf("limiter state contains %q", needle)
		}
	}
	a, b := New(nil, Options{}), New(nil, Options{})
	if a.fail.clientSource(viaCF) == b.fail.clientSource(viaCF) {
		t.Fatal("two processes produced the same source hash: salt is not random")
	}
}

func TestClientAddrOrder(t *testing.T) {
	r := httptest.NewRequest("GET", "/api/send", nil)
	r.RemoteAddr = "127.0.0.1:4000"
	if got := ClientAddr(r); got != "127.0.0.1" {
		t.Fatalf("RemoteAddr: %q", got)
	}
	r.Header.Set("X-Forwarded-For", " 203.0.113.77 , 10.0.0.1")
	if got := ClientAddr(r); got != "203.0.113.77" {
		t.Fatalf("X-Forwarded-For: %q", got)
	}
	r.Header.Set("CF-Connecting-IP", "198.51.100.9")
	if got := ClientAddr(r); got != "198.51.100.9" {
		t.Fatalf("CF-Connecting-IP: %q", got)
	}
}
