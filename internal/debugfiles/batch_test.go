package debugfiles_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

// A release uploads many debug ids at once; retention keeps or drops them
// together, by upload batch.
func TestExpiredKeepsWholeUploadBatches(t *testing.T) {
	now := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	day := func(d int, h float64) time.Time {
		return now.AddDate(0, 0, -d).Add(time.Duration(h * float64(time.Hour)))
	}
	var files []debugfiles.Info
	add := func(project int64, name string, at time.Time, used *time.Time, n int) {
		for i := 0; i < n; i++ {
			files = append(files, debugfiles.Info{ProjectID: project, DebugID: fmt.Sprintf("%s-%02d", name, i),
				Kind: debugfiles.KindDSYM, CreatedAt: at.Add(time.Duration(i) * time.Second), LastUsedAt: used})
		}
	}
	recent := day(10, 0)
	// Project 1: five releases, each 60 dSYMs; iOS and Android of release r3
	// land four hours apart and are one batch.
	add(1, "r1", day(400, 0), nil, 60)
	add(1, "r2", day(300, 0), nil, 60)
	add(1, "r2used", day(300, 1), &recent, 1) // same batch as r2, used 10 days ago
	add(1, "r3ios", day(200, 0), nil, 60)
	add(1, "r3android", day(200, 4), nil, 3)
	add(1, "r4", day(150, 0), nil, 60)
	add(1, "r5", day(5, 0), nil, 60)
	// Project 2: one very old release, its only batch.
	add(2, "only", day(900, 0), nil, 5)

	deleted := func(p debugfiles.Policy) map[string]int {
		out := map[string]int{}
		for _, f := range debugfiles.Expired(files, p, now) {
			out[fmt.Sprintf("%d/%s", f.ProjectID, f.DebugID[:len(f.DebugID)-3])]++
		}
		return out
	}

	// Keep 3 batches: r5, r4, r3 (both halves) stay whole; r1 and r2 go,
	// except the one file of r2 that was used recently.
	got := deleted(debugfiles.Policy{UnusedDays: 90, KeepLatest: 3})
	want := map[string]int{"1/r1": 60, "1/r2": 60}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("keep 3: deleted %v, want %v", got, want)
	}

	// Keep 10: project 1 has only 5 batches, nothing goes anywhere.
	if got := deleted(debugfiles.Policy{UnusedDays: 90, KeepLatest: 10}); len(got) != 0 {
		t.Errorf("keep 10: deleted %v, want nothing", got)
	}

	// Keep 0: only the 90-day rule protects; project 2's only batch goes too.
	got = deleted(debugfiles.Policy{UnusedDays: 90, KeepLatest: 0})
	want = map[string]int{"1/r1": 60, "1/r2": 60, "1/r3ios": 60, "1/r3android": 3, "1/r4": 60, "2/only": 5}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("keep 0: deleted %v, want %v", got, want)
	}

	// A tighter gap splits r3's two halves into two batches: keeping 3 now
	// protects r5, r4 and the Android half only.
	got = deleted(debugfiles.Policy{UnusedDays: 90, KeepLatest: 3, BatchGap: time.Hour})
	want = map[string]int{"1/r1": 60, "1/r2": 60, "1/r3ios": 60}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("gap 1h: deleted %v, want %v", got, want)
	}

	// UnusedDays 0 disables retention whatever KeepLatest says.
	if got := debugfiles.Expired(files, debugfiles.Policy{UnusedDays: 0, KeepLatest: 0}, now); got != nil {
		t.Errorf("disabled policy deleted %d files", len(got))
	}
}
