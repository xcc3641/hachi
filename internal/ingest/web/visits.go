package web

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/google/uuid"
)

// VisitorID is the cookieless visitor id of D30:
// "w_" + hex(SHA-256(salt ‖ website ‖ hostname ‖ address ‖ User-Agent))[:32],
// the fields joined with a 0 byte. The address only passes through here.
func VisitorID(salt []byte, website, hostname, addr, ua string) string {
	h := sha256.New()
	h.Write(salt)
	for _, f := range []string{website, hostname, addr, ua} {
		h.Write([]byte{0})
		h.Write([]byte(f))
	}
	return "w_" + hex.EncodeToString(h.Sum(nil))[:32]
}

// VisitTimeout ends a visit after this much inactivity (D29).
const VisitTimeout = 30 * time.Minute

// DefaultMaxVisitors bounds the visit table (LRU). A restart empties it, so
// a visit in progress is split once at a restart.
const DefaultMaxVisitors = 100_000

// visits remembers, per visitor id, the current visit id and the time of
// the visitor's last event. Least recently seen visitors are evicted first.
type visits struct {
	mu  sync.Mutex
	max int
	ll  *list.List
	m   map[string]*list.Element
}

type visit struct {
	visitor string
	id      string
	last    time.Time
}

func newVisits(max int) *visits {
	if max <= 0 {
		max = DefaultMaxVisitors
	}
	return &visits{max: max, ll: list.New(), m: map[string]*list.Element{}}
}

// touch returns the visit id for an event of visitor at now: the current
// one if the last event is less than VisitTimeout ago, else a new UUID.
func (v *visits) touch(visitor string, now time.Time) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if e, ok := v.m[visitor]; ok {
		x := e.Value.(*visit)
		if now.Sub(x.last) >= VisitTimeout {
			x.id = uuid.NewString()
		}
		if now.After(x.last) {
			x.last = now
		}
		v.ll.MoveToFront(e)
		return x.id
	}
	x := &visit{visitor: visitor, id: uuid.NewString(), last: now}
	v.m[visitor] = v.ll.PushFront(x)
	for v.ll.Len() > v.max {
		old := v.ll.Back()
		v.ll.Remove(old)
		delete(v.m, old.Value.(*visit).visitor)
	}
	return x.id
}

func (v *visits) len() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.ll.Len()
}
