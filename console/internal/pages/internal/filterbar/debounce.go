package filterbar

import "time"

// Debounced holds what a page queries with while the user types: a new
// value lands once it has stood still for Delay; the first one lands at
// once.
type Debounced[T any] struct {
	Delay time.Duration

	val     T
	key     string
	has     bool
	pend    T
	pendKey string
	at      time.Time
}

// Set offers v, known by key, at now. It returns the value to query
// with, and how long until the one waiting lands (0 when none waits), for
// c.After.
func (d *Debounced[T]) Set(now time.Time, key string, v T) (T, time.Duration) {
	switch {
	case !d.has:
		d.val, d.key, d.has, d.pendKey = v, key, true, key
		return d.val, 0
	case key == d.key:
		d.pendKey = key
		return d.val, 0
	case key != d.pendKey:
		d.pend, d.pendKey, d.at = v, key, now
	}
	if wait := d.Delay - now.Sub(d.at); wait > 0 {
		return d.val, wait
	}
	d.val, d.key = d.pend, d.pendKey
	return d.val, 0
}

// Snap commits v immediately without waiting for Delay (used for programmatic
// defaults and one-click presets rather than free-text typing).
func (d *Debounced[T]) Snap(key string, v T) {
	d.val, d.key, d.has, d.pendKey = v, key, true, key
}

// Key is the key of the value landed.
func (d *Debounced[T]) Key() string { return d.key }

// Pending reports whether a value waits.
func (d *Debounced[T]) Pending() bool { return d.has && d.pendKey != d.key }
