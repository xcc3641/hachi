package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Rate limits (architecture §6 "防护"):
//
//   - POST /v1/console/pair: one global token bucket (PairPerMinute).
//   - auth failures: one bucket per request source (FailBurst, refilled at
//     FailPerMinute). A source with an empty bucket gets 429 on every
//     authenticated route until it refills.
//
// Privacy (architecture §11): the source is kept only as an HMAC-SHA256 under
// a salt drawn at process start. The salt never leaves memory, the raw value
// is hashed the moment it is read and never stored, logged or written to
// disk. A restart forgets everything.

type bucket struct {
	tokens float64
	last   time.Time
}

type rate struct {
	burst  float64
	perSec float64
}

func (r rate) refill(b *bucket, now time.Time) {
	if !b.last.IsZero() {
		b.tokens = math.Min(r.burst, b.tokens+now.Sub(b.last).Seconds()*r.perSec)
	}
	b.last = now
}

// take consumes one token; on refusal it says how long until one is back.
func (r rate) take(b *bucket, now time.Time) (time.Duration, bool) {
	r.refill(b, now)
	if b.tokens >= 1 {
		b.tokens--
		return 0, true
	}
	return r.wait(b), false
}

func (r rate) wait(b *bucket) time.Duration {
	return time.Duration((1 - b.tokens) / r.perSec * float64(time.Second))
}

type globalLimiter struct {
	mu sync.Mutex
	r  rate
	b  bucket
}

func newGlobalLimiter(burst, perMinute int) *globalLimiter {
	return &globalLimiter{
		r: rate{burst: float64(burst), perSec: float64(perMinute) / 60},
		b: bucket{tokens: float64(burst)},
	}
}

func (l *globalLimiter) take(now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.r.take(&l.b, now)
}

// sourceID is HMAC-SHA256(salt, client address). Only this ever sits in
// memory; see clientSource.
type sourceID [sha256.Size]byte

type sourceLimiter struct {
	mu        sync.Mutex
	r         rate
	salt      [32]byte
	m         map[sourceID]*bucket
	lastSweep time.Time
}

func newSourceLimiter(burst, perMinute int) *sourceLimiter {
	l := &sourceLimiter{
		r: rate{burst: float64(burst), perSec: float64(perMinute) / 60},
		m: map[sourceID]*bucket{},
	}
	_, _ = rand.Read(l.salt[:])
	return l
}

// ClientAddr is the ONLY function in hachi that reads a client address
// (D30): CF-Connecting-IP (set by Cloudflare), else the first
// X-Forwarded-For entry (the Caddy in front of the loopback-bound origin
// replaces what untrusted clients send), else the host part of RemoteAddr.
//
// Exactly two callers may use it, and both only feed the value into a hash
// in memory: the auth-failure limiter (clientSource) and the web visitor id
// (internal/ingest/web). The value must never be stored, queued, logged or
// returned (architecture §11, P1). Everything else stays address-blind.
func ClientAddr(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); v != "" {
		return v
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if v := strings.TrimSpace(first); v != "" {
			return v
		}
	}
	v := r.RemoteAddr
	if host, _, err := net.SplitHostPort(v); err == nil {
		v = host
	}
	return v
}

// clientSource hashes ClientAddr at once under the process salt; the raw
// address is not kept, logged or returned.
func (l *sourceLimiter) clientSource(r *http.Request) sourceID {
	v := ClientAddr(r)
	mac := hmac.New(sha256.New, l.salt[:])
	mac.Write([]byte(v))
	var id sourceID
	copy(id[:], mac.Sum(nil))
	return id
}

// blocked reports whether the source used up its failure budget.
func (l *sourceLimiter) blocked(id sourceID, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.m[id]
	if !ok {
		return 0, false
	}
	l.r.refill(b, now)
	if b.tokens >= 1 {
		return 0, false
	}
	return l.r.wait(b), true
}

func (l *sourceLimiter) failed(id sourceID, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.m[id]
	if !ok {
		b = &bucket{tokens: l.r.burst, last: now}
		l.m[id] = b
	}
	l.r.take(b, now)
	if now.Sub(l.lastSweep) >= sweepEvery {
		l.lastSweep = now
		for k, v := range l.m {
			l.r.refill(v, now)
			if v.tokens >= l.r.burst {
				delete(l.m, k)
			}
		}
	}
}

// AllowPair takes one slot of the global pairing budget.
func (s *Service) AllowPair() (retryAfter time.Duration, ok bool) {
	return s.pair.take(s.now())
}

// AuthBlocked reports whether the request's source has failed too often.
func (s *Service) AuthBlocked(r *http.Request) (retryAfter time.Duration, blocked bool) {
	return s.fail.blocked(s.fail.clientSource(r), s.now())
}

// AuthFailed records a failed authentication from the request's source.
func (s *Service) AuthFailed(r *http.Request) {
	s.fail.failed(s.fail.clientSource(r), s.now())
}

// Country is the request's CF-IPCountry for projects with geo on (on by
// default, D33), else "". Cloudflare's XX (unknown), T1 (Tor) and anything
// but two letters become "". Only the country code is kept; the address it
// came from is never read here.
func Country(ref ProjectRef, r *http.Request) string {
	if !ref.Geo {
		return ""
	}
	c := strings.ToUpper(strings.TrimSpace(r.Header.Get("CF-IPCountry")))
	if len(c) != 2 || c == "XX" || c == "T1" {
		return ""
	}
	for i := 0; i < 2; i++ {
		if c[i] < 'A' || c[i] > 'Z' {
			return ""
		}
	}
	return c
}
