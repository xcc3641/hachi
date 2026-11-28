package sentry

import (
	"math"
	"sync"
	"time"
)

// limiter is one token bucket per project (never per client address). A
// request costs one token.
type limiter struct {
	rate  float64 // tokens per second; <= 0 disables limiting
	burst float64

	mu      sync.Mutex
	buckets map[int64]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(rate float64, burst int) *limiter {
	return &limiter{rate: rate, burst: float64(burst), buckets: map[int64]*bucket{}}
}

// allow takes a token. When the bucket is empty it returns false and how
// long until a token is available (at least one second, rounded up).
func (l *limiter) allow(project int64, now time.Time) (bool, time.Duration) {
	if l.rate <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[project]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[project] = b
	}
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = math.Min(l.burst, b.tokens+el*l.rate)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := math.Ceil((1 - b.tokens) / l.rate)
	if wait < 1 {
		wait = 1
	}
	return false, time.Duration(wait) * time.Second
}
