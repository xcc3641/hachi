package jobs

import (
	"fmt"
	"time"
)

// Schedule says when a job runs. Two kinds are enough: Every (fixed
// interval) and DailyAt (a wall-clock time in a time zone).
type Schedule interface {
	// Next is the first run time strictly after t.
	Next(t time.Time) time.Time
	// Missed reports whether a run is due right now because the last
	// successful run (zero = never) is older than the latest scheduled point.
	// The runner asks this once at startup to catch up on a missed run.
	Missed(lastOK, now time.Time) bool
	String() string
}

// Every runs a job every d, counted from the end of the previous run.
func Every(d time.Duration) Schedule {
	if d <= 0 {
		panic("jobs: Every needs a positive interval")
	}
	return every(d)
}

type every time.Duration

func (e every) Next(t time.Time) time.Time { return t.Add(time.Duration(e)) }

func (e every) Missed(lastOK, now time.Time) bool {
	return lastOK.IsZero() || now.Sub(lastOK) >= time.Duration(e)
}

func (e every) String() string { return "every " + time.Duration(e).String() }

// DailyAt runs a job once per local day at hour:min in loc, e.g.
// DailyAt(0, 20, tokyo). On a day where hour:min does not exist (DST gap) or
// exists twice (DST overlap) it still runs exactly once, at the instant
// time.Date picks for that wall-clock time.
func DailyAt(hour, min int, loc *time.Location) Schedule {
	if hour < 0 || hour > 23 || min < 0 || min > 59 || loc == nil {
		panic(fmt.Sprintf("jobs: DailyAt(%d, %d, %v) out of range", hour, min, loc))
	}
	return daily{hour: hour, min: min, loc: loc}
}

type daily struct {
	hour, min int
	loc       *time.Location
}

// at is the trigger instant of the local calendar day (y, m, d). It is a pure
// function of the day, so a day has exactly one trigger even across DST.
func (s daily) at(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, s.hour, s.min, 0, 0, s.loc)
}

func (s daily) Next(t time.Time) time.Time {
	y, m, d := t.In(s.loc).Date()
	for i := -1; i <= 2; i++ {
		if c := s.at(y, m, d+i); c.After(t) {
			return c
		}
	}
	return s.at(y, m, d+3) // unreachable: one of the next two days triggers after t
}

// Prev is the latest trigger at or before t.
func (s daily) Prev(t time.Time) time.Time {
	y, m, d := t.In(s.loc).Date()
	for i := 1; i >= -2; i-- {
		if c := s.at(y, m, d+i); !c.After(t) {
			return c
		}
	}
	return s.at(y, m, d-3)
}

func (s daily) Missed(lastOK, now time.Time) bool {
	return lastOK.IsZero() || lastOK.Before(s.Prev(now))
}

func (s daily) String() string {
	return fmt.Sprintf("daily %02d:%02d %s", s.hour, s.min, s.loc)
}
