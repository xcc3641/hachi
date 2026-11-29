package kit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Phase is where a Resource stands.
type Phase int

const (
	Idle    Phase = iota // nothing asked yet, or the last ask was canceled
	Loading              // a request is out (the last value, if any, still shows)
	Ready                // the last request succeeded
	Failed               // the last request failed
)

// Resource is one request a page shows, in four states: loading,
// failed, empty and the value. Keep it in the page's state and call Use
// every frame with what the request depends on: it asks again when a
// key changes (project, time range, a filter), when the page shows again,
// on the refresh button and every Poll, canceling the request still out.
//
//	var server = kit.Resource[*api.ServerInfo]{
//		Fetch: func(ctx context.Context, cl *client.Client) (*api.ServerInfo, error) { return cl.Server(ctx) },
//	}
//	server.Use(c, pc)
//	server.View(c, func(s *api.ServerInfo) { ui.Text(c, s.Version) })
type Resource[T any] struct {
	// Fetch makes the request. ctx ends when the page stops showing,
	// a key changes or the session ends.
	Fetch func(ctx context.Context, cl *client.Client) (T, error)
	// Empty, if set, says when a value is the empty state.
	Empty func(T) bool
	// EmptyText is the empty state's sentence; "没有数据" by default.
	EmptyText string
	// Poll, if set, asks again this long after the last answer, while
	// the page shows (the overview's 30 s).
	Poll time.Duration

	phase  Phase
	val    T
	has    bool
	err    error
	key    string
	visit  context.Context
	gen    int
	cancel context.CancelFunc
	at     time.Time // when the last answer came (the view's clock)
	fresh  bool      // an answer came since the last Use: stamp at
}

// Use starts or keeps the request for these keys; call it every frame
// the page builds, before View.
func (r *Resource[T]) Use(c *ui.Context, pc nav.PageContext, keys ...any) *Resource[T] {
	k := fmt.Sprint(keys...) + "|" + strconv.Itoa(pc.RefreshGen())
	now := c.Now()
	if r.fresh {
		r.fresh, r.at = false, now
	}
	visit := pc.Context()
	due := r.Poll > 0 && (r.phase == Ready || r.phase == Failed) && now.Sub(r.at) >= r.Poll
	if r.phase == Idle || k != r.key || visit != r.visit || due {
		r.start(pc, k, visit)
	}
	if r.Poll > 0 && r.phase != Loading {
		c.After(max(r.Poll-now.Sub(r.at), 10*time.Millisecond))
	}
	return r
}

func (r *Resource[T]) start(pc nav.PageContext, key string, visit context.Context) {
	if r.cancel != nil {
		r.cancel()
	}
	r.key, r.visit = key, visit
	r.gen++
	gen := r.gen
	cl := pc.API()
	if cl == nil || r.Fetch == nil {
		r.phase, r.err, r.cancel = Failed, conn.ErrNotConnected, nil
		return
	}
	ctx, cancel := context.WithCancel(visit)
	r.cancel = cancel
	r.phase = Loading
	fetch := r.Fetch
	go func() {
		v, err := fetch(ctx, cl)
		pc.Post(func() {
			if gen != r.gen {
				return // a newer request took over
			}
			cancel()
			r.cancel = nil
			switch {
			case errors.Is(err, context.Canceled):
				r.phase = Idle
			case err != nil:
				r.phase, r.err, r.fresh = Failed, err, true
			default:
				r.phase, r.err, r.val, r.has, r.fresh = Ready, nil, v, true, true
			}
		})
	}()
}

// Reset forgets the value and cancels the request still out, as at a
// new session.
func (r *Resource[T]) Reset() {
	if r.cancel != nil {
		r.cancel()
	}
	var zero T
	r.gen++
	r.phase, r.val, r.has, r.err, r.key, r.visit, r.cancel, r.fresh = Idle, zero, false, nil, "", nil, nil, false
}

// Refresh asks again at the next Use, keeping the value meanwhile.
func (r *Resource[T]) Refresh() { r.phase = Idle }

// Value is the last value that came, and whether one did.
func (r *Resource[T]) Value() (T, bool) { return r.val, r.has }

// Err is the last request's error, nil after a success.
func (r *Resource[T]) Err() error { return r.err }

// Phase is where the request stands.
func (r *Resource[T]) Phase() Phase { return r.phase }

// Loading says whether a request is out.
func (r *Resource[T]) Loading() bool { return r.phase == Loading }

// View builds the four states: a spinner before the first value, the
// error with 重试 when there is no value, the empty state, else fn. A
// failed refresh over a value shows a line above it.
func (r *Resource[T]) View(c *ui.Context, fn func(v T)) {
	switch {
	case !r.has && r.err != nil && r.phase != Loading:
		ErrorState(c.Key("res-err"), r.err, r.Refresh).Transition(style.TransitionReveal())
	case !r.has:
		LoadingState(c.Key("res-loading"), "正在加载…")
	case r.Empty != nil && r.Empty(r.val):
		text := r.EmptyText
		if text == "" {
			text = "没有数据"
		}
		EmptyState(c.Key("res-empty"), text).Transition(style.TransitionReveal())
	default:
		ui.Column(c.Key("res-ready")).Grow(1).Gap(style.S3).Transition(style.TransitionReveal()).Children(func() {
			if r.err != nil && r.phase != Loading {
				ErrorLine(c, r.err, r.Refresh)
			}
			fn(r.val)
		})
	}
}
