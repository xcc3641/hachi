package spool

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkAppend：每次 Append 一条约 500 字节的记录，含真实 fsync。
// 报告 rec/s、p50/p99 Append 延迟、平均组大小（records/fsync）。
// batch100 = 一次 Append 100 条（一个 HTTP 批次的形状）。
func BenchmarkAppend(b *testing.B) {
	modes := []struct {
		name string
		m    SyncMode
	}{{"full", SyncFull}, {"plain", SyncPlain}}
	shapes := []struct {
		name       string
		goroutines int
		perAppend  int
	}{{"g1", 1, 1}, {"g64", 64, 1}, {"g1-batch100", 1, 100}}
	for _, m := range modes {
		for _, sh := range shapes {
			b.Run(fmt.Sprintf("sync=%s/%s", m.name, sh.name), func(b *testing.B) {
				benchAppend(b, m.m, sh.goroutines, sh.perAppend)
			})
		}
	}
}

func benchAppend(b *testing.B, mode SyncMode, goroutines, perAppend int) {
	o := DefaultOptions()
	o.Consumers = []string{"a"}
	o.CleanupInterval = 0
	o.Sync = mode
	o.MaxBytes = 64 << 30
	s, err := Open(b.TempDir(), o)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	payload := bytes.Repeat([]byte("x"), 500)
	ps := make([][]byte, perAppend)
	for i := range ps {
		ps[i] = payload
	}
	lat := make([][]time.Duration, goroutines)
	var next atomic.Int64
	var wg sync.WaitGroup
	ctx := context.Background()
	b.SetBytes(int64(500 * perAppend))
	b.ResetTimer()
	start := time.Now()
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for next.Add(1) <= int64(b.N) {
				t0 := time.Now()
				if _, err := s.Append(ctx, ps...); err != nil {
					b.Error(err)
					return
				}
				lat[g] = append(lat[g], time.Since(t0))
			}
		}(g)
	}
	wg.Wait()
	el := time.Since(start)
	b.StopTimer()
	var all []time.Duration
	for _, l := range lat {
		all = append(all, l...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	q := func(p float64) float64 {
		if len(all) == 0 {
			return 0
		}
		return float64(all[int(float64(len(all)-1)*p)].Microseconds())
	}
	st := s.Stats()
	b.ReportMetric(float64(b.N*perAppend)/el.Seconds(), "rec/s")
	b.ReportMetric(q(0.50), "p50-µs")
	b.ReportMetric(q(0.99), "p99-µs")
	if st.Syncs > 0 {
		b.ReportMetric(float64(st.Appended)/float64(st.Syncs), "rec/fsync")
	}
}
