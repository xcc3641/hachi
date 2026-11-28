package importer

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Tokyo is the lake's day boundary (its files are Tokyo days); --since counts
// whole Tokyo days too.
func Tokyo() *time.Location { return tokyo }

// ParseSince parses the --since flag shared by every import ("7d"): the
// start (00:00 in loc) of the day N days before now's day in loc, i.e. N
// whole days plus today so far. "0d" is today's midnight.
func ParseSince(s string, now time.Time, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	if !strings.HasSuffix(s, "d") || err != nil || n < 0 || strings.HasPrefix(s, "+") {
		return time.Time{}, fmt.Errorf("--since %q: want <days>d (e.g. 7d)", s)
	}
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day()-n, 0, 0, 0, 0, loc), nil
}

// SinceDay is ParseSince as the first day (YYYY-MM-DD in loc) of a --from
// range: the lake files from that day on.
func SinceDay(s string, now time.Time, loc *time.Location) (string, error) {
	t, err := ParseSince(s, now, loc)
	if err != nil {
		return "", err
	}
	return t.Format(time.DateOnly), nil
}
