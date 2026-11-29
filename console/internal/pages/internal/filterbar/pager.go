package filterbar

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// PageFetch asks for the page after cursor ("" = the first): its items
// and the cursor of the next page ("" = the end).
type PageFetch[T any] func(ctx context.Context, cl *client.Client, cursor string) ([]T, string, error)

// Pager is a list loaded page by page with a cursor, as kit.Resource is
// one request: a new key starts it again (canceling what is out), More
// loads the next page, Poll asks the first page again and merges it in
// (newer rows on top), and a new visit of the page does too.
type Pager[T any] struct {
	// Merge puts a page into the items; nil appends.
	Merge func(have, page []T) []T
	// Poll, if set, asks the first page again this long after it came.
	Poll time.Duration

	Items []T
	Next  string        // cursor of the next page; "" at the end
	Took  time.Duration // of the last page

	fetch   PageFetch[T]
	key     string
	visit   context.Context
	gen     int
	cancel  context.CancelFunc
	loading bool
	more    bool // the request out is More's
	started bool
	err     error
	at      time.Time // when the first page last came (the view's clock)
	fresh   bool
}

// Use keeps the list for key, asking with fetch; call it every frame.
func (p *Pager[T]) Use(c *ui.Context, pc nav.PageContext, key string, fetch PageFetch[T]) {
	now := c.Now()
	if p.fresh {
		p.fresh, p.at = false, now
	}
	visit := pc.Context()
	switch {
	case key != p.key || !p.started:
		p.stop()
		p.Items, p.Next, p.err, p.key, p.started = nil, "", nil, key, true
		p.visit = visit
		p.start(pc, fetch, "", false)
	case visit != p.visit:
		p.visit = visit
		if p.loading && p.more {
			p.stop()
		}
		if !p.loading {
			p.start(pc, fetch, "", false)
		}
	case p.Poll > 0 && !p.loading && now.Sub(p.at) >= p.Poll:
		p.start(pc, fetch, "", false)
	}
	if p.Poll > 0 && !p.loading {
		c.After(max(p.Poll-now.Sub(p.at), 10*time.Millisecond))
	}
	p.fetch = fetch
}

// More loads the next page, unless one is out or there is none.
func (p *Pager[T]) More(pc nav.PageContext) {
	if p.loading || p.Next == "" || p.fetch == nil {
		return
	}
	p.start(pc, p.fetch, p.Next, true)
}

// Refresh asks the first page again, keeping the rows.
func (p *Pager[T]) Refresh(pc nav.PageContext) {
	if p.fetch == nil {
		return
	}
	p.stop()
	p.start(pc, p.fetch, "", false)
}

func (p *Pager[T]) stop() {
	if p.cancel != nil {
		p.cancel()
	}
	p.cancel, p.loading = nil, false
	p.gen++
}

func (p *Pager[T]) start(pc nav.PageContext, fetch PageFetch[T], cursor string, more bool) {
	p.gen++
	gen := p.gen
	cl := pc.API()
	if cl == nil {
		p.err = errors.New("没有连接")
		return
	}
	ctx, cancel := context.WithCancel(pc.Context())
	p.cancel, p.loading, p.more = cancel, true, more
	go func() {
		start := time.Now()
		items, next, err := fetch(ctx, cl, cursor)
		took := time.Since(start)
		pc.Post(func() {
			if gen != p.gen {
				return
			}
			cancel()
			p.cancel, p.loading = nil, false
			switch {
			case errors.Is(err, context.Canceled):
			case err != nil:
				p.err = err
				if !more {
					p.fresh = true
				}
			default:
				p.err, p.Took = nil, took
				merge := p.Merge
				if merge == nil {
					merge = func(have, page []T) []T { return append(have, page...) }
				}
				first := len(p.Items) == 0
				if more {
					p.Items = merge(p.Items, items)
					p.Next = next
				} else {
					p.Items = merge(items, p.Items)
					p.fresh = true
					if first {
						p.Next = next
					}
				}
			}
		})
	}()
}

// Loading reports whether a page is out; LoadingMore whether it is More's.
func (p *Pager[T]) Loading() bool     { return p.loading }
func (p *Pager[T]) LoadingMore() bool { return p.loading && p.more }

// Err is the last page's error.
func (p *Pager[T]) Err() error { return p.err }

// View draws the four states, as kit.Resource.View: fn with the items.
func (p *Pager[T]) View(c *ui.Context, pc nav.PageContext, empty string, fn func(items []T)) {
	switch {
	case len(p.Items) == 0 && p.err != nil && !p.loading:
		kit.ErrorState(c.Key("pager-err"), p.err, func() { p.Refresh(pc) }).Transition(style.TransitionReveal())
	case len(p.Items) == 0 && p.loading:
		kit.LoadingState(c.Key("pager-loading"), "正在加载…")
	case len(p.Items) == 0:
		kit.EmptyState(c.Key("pager-empty"), empty).Transition(style.TransitionReveal())
	default:
		ui.Column(c.Key("pager-ready")).Grow(1).Gap(style.S2).Transition(style.TransitionReveal()).Children(func() {
			if p.err != nil && !p.loading {
				kit.ErrorLine(c, p.err, func() { p.Refresh(pc) })
			}
			fn(p.Items)
		})
	}
}
