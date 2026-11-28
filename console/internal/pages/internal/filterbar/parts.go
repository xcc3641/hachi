package filterbar

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/pages/internal/anakit"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Timed is a query's answer with how long it took, and the key it was
// asked for.
type Timed[T any] struct {
	V    T
	Took time.Duration
	Key  string
}

// Timing wraps a Resource's Fetch to keep its time.
func Timing[T any](fetch func(ctx context.Context, cl *client.Client) (T, error)) func(ctx context.Context, cl *client.Client) (Timed[T], error) {
	return func(ctx context.Context, cl *client.Client) (Timed[T], error) {
		start := time.Now()
		v, err := fetch(ctx, cl)
		return Timed[T]{V: v, Took: time.Since(start)}, err
	}
}

// Keyed is Timing that also stamps the answer with key.
func Keyed[T any](key string, fetch func(ctx context.Context, cl *client.Client) (T, error)) func(ctx context.Context, cl *client.Client) (Timed[T], error) {
	timed := Timing(fetch)
	return func(ctx context.Context, cl *client.Client) (Timed[T], error) {
		v, err := timed(ctx, cl)
		v.Key = key
		return v, err
	}
}

// View is r.View, except that when the request for key failed and the
// value shown is another key's, it shows the error in its place: the
// old chart under new conditions would read as their answer.
func View[T any](c *ui.Context, r *kit.Resource[Timed[T]], key string, fn func(v Timed[T])) {
	if v, ok := r.Value(); ok && v.Key != key && r.Err() != nil && !r.Loading() {
		kit.ErrorState(c, r.Err(), r.Refresh)
		return
	}
	r.View(c, fn)
}

// Use is Set at the frame's time, asking for the frame where the value
// waiting lands.
func (d *Debounced[T]) Use(c *ui.Context, key string, v T) T {
	val, wait := d.Set(c.Now(), key, v)
	if wait > 0 {
		c.After(wait)
	}
	return val
}

// Took is a query's time in small muted type: 查询 85 ms.
func Took(c *ui.Context, d time.Duration, loading bool) ui.Element {
	text := "查询 " + anakit.Took(d)
	if loading {
		text = "查询中…"
	}
	return ui.Text(c, text).FontSize(11).TextColor(c.Theme().TextMuted).NoWrap()
}

// Title is a card's title.
func Title(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontWeight(600).FontSize(13)
}
