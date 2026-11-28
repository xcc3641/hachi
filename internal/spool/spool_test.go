package spool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

func testOpts(consumers ...string) Options {
	o := DefaultOptions()
	o.Consumers = consumers
	o.CleanupInterval = 0
	o.Sync = SyncPlain
	return o
}

func mustOpen(t *testing.T, dir string, o Options) *Spool {
	t.Helper()
	s, err := Open(dir, o)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func appendOK(t *testing.T, s *Spool, payloads ...[]byte) Pos {
	t.Helper()
	p, err := s.Append(context.Background(), payloads...)
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	return p
}

// readAll 读到 Stats().LastSeq 为止。
func readAll(t *testing.T, c *Consumer) []Entry {
	t.Helper()
	var out []Entry
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		es, err := c.Read(ctx, 1000, 0)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return out
		}
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		out = append(out, es...)
	}
}

func rec(i int) []byte { return []byte(fmt.Sprintf("rec-%06d", i)) }

func TestAppendReadCommitReplay(t *testing.T) {
	dir := t.TempDir()
	o := testOpts("a")
	o.SegmentSize = 1 << 10 // 多段
	s := mustOpen(t, dir, o)
	n := 0
	for b := 0; b < 60; b++ {
		var ps [][]byte
		for k := 0; k <= b%4; k++ {
			ps = append(ps, rec(n))
			n++
		}
		p := appendOK(t, s, ps...)
		if p.Seq != uint64(n) {
			t.Fatalf("Append pos %d, want %d", p.Seq, n)
		}
	}
	c := s.Consumer("a")
	es := readAll(t, c)
	if len(es) != n {
		t.Fatalf("read %d, want %d", len(es), n)
	}
	for i, e := range es {
		if e.Pos.Seq != uint64(i+1) || !bytes.Equal(e.Data, rec(i)) {
			t.Fatalf("entry %d: seq %d data %q", i, e.Pos.Seq, e.Data)
		}
	}
	if err := c.Commit(es[49].Pos); err != nil {
		t.Fatal(err)
	}
	if st := s.Stats(); st.Segments < 3 || st.LastSeq != uint64(n) {
		t.Fatalf("stats %+v", st)
	}
	s.Close()

	s = mustOpen(t, dir, o)
	defer s.Close()
	es = readAll(t, s.Consumer("a"))
	if len(es) != n-50 || es[0].Pos.Seq != 51 || !bytes.Equal(es[0].Data, rec(50)) {
		t.Fatalf("replay: %d entries, first %v", len(es), es[0].Pos)
	}
	p := appendOK(t, s, rec(n))
	if p.Seq != uint64(n+1) {
		t.Fatalf("seq after reopen %d", p.Seq)
	}
}

func TestReadBatching(t *testing.T) {
	s := mustOpen(t, t.TempDir(), testOpts("a"))
	defer s.Close()
	c := s.Consumer("a")
	ctx := context.Background()

	// 没数据：ctx 到期返回 ctx.Err()
	cctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	if _, err := c.Read(cctx, 10, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("empty read err %v", err)
	}
	cancel()

	// 不足 max：等 wait 后返回已有的
	appendOK(t, s, rec(0), rec(1), rec(2))
	t0 := time.Now()
	es, err := c.Read(ctx, 10, 60*time.Millisecond)
	if err != nil || len(es) != 3 {
		t.Fatalf("partial: %d %v", len(es), err)
	}
	if d := time.Since(t0); d < 50*time.Millisecond {
		t.Fatalf("returned after %v, want >= wait", d)
	}

	// 够 max：立即返回
	for i := 0; i < 12; i++ {
		appendOK(t, s, rec(i))
	}
	t0 = time.Now()
	es, err = c.Read(ctx, 10, time.Hour)
	if err != nil || len(es) != 10 || time.Since(t0) > time.Second {
		t.Fatalf("full batch: %d %v %v", len(es), err, time.Since(t0))
	}

	// 阻塞的 Read 被并发 Append 唤醒，攒到 max 返回
	readAll(t, c)
	got := make(chan int)
	go func() {
		es, _ := c.Read(ctx, 5, 5*time.Second)
		got <- len(es)
	}()
	for i := 0; i < 5; i++ {
		time.Sleep(5 * time.Millisecond)
		appendOK(t, s, rec(i))
	}
	select {
	case n := <-got:
		if n != 5 {
			t.Fatalf("woken read got %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked read not woken")
	}
}

func TestGroupCommitConcurrent(t *testing.T) {
	o := testOpts("a")
	o.SegmentSize = 64 << 10
	s := mustOpen(t, t.TempDir(), o)
	defer s.Close()
	const G, B, K = 64, 50, 3
	var wg sync.WaitGroup
	for g := 0; g < G; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for b := 0; b < B; b++ {
				var ps [][]byte
				for k := 0; k < K; k++ {
					ps = append(ps, []byte(fmt.Sprintf("%d/%d/%d", g, b, k)))
				}
				if _, err := s.Append(context.Background(), ps...); err != nil {
					t.Error(err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	es := readAll(t, s.Consumer("a"))
	if len(es) != G*B*K {
		t.Fatalf("read %d want %d", len(es), G*B*K)
	}
	next := make([]int, G)
	for i := 0; i < len(es); i += K {
		var g, b, k int
		for j := 0; j < K; j++ {
			e := es[i+j]
			if e.Pos.Seq != uint64(i+j+1) {
				t.Fatalf("seq gap at %d", i+j)
			}
			fmt.Sscanf(string(e.Data), "%d/%d/%d", &g, &b, &k)
			if k != j || b != next[g] {
				t.Fatalf("batch not contiguous/in order at %d: %s", i+j, e.Data)
			}
		}
		next[g]++
	}
	st := s.Stats()
	t.Logf("appends=%d records=%d fsyncs=%d", G*B, st.Appended, st.Syncs)
	if st.Syncs >= uint64(G*B) {
		t.Fatalf("no group commit: %d fsyncs for %d appends", st.Syncs, G*B)
	}
}

// lastSeg 返回目录里最后一段的路径。
func lastSeg(t *testing.T, dir string) string {
	fs, err := listSegments(dir)
	if err != nil || len(fs) == 0 {
		t.Fatal(err)
	}
	return segPath(dir, fs[len(fs)-1])
}

func TestBatchAtomicTornTail(t *testing.T) {
	pay := func(i int) []byte { return bytes.Repeat([]byte{byte('a' + i)}, 50) }
	recSize := int64(recHeaderSize + 50)
	cases := []struct {
		name string
		cut  int64 // 从 batch B 的开头算，保留多少字节
	}{
		{"mid-header", 10},
		{"mid-payload", recSize + 30},
		{"record-boundary", 2 * recSize}, // B 的前 2 条完整，但没有批次结束标记
		{"one-byte-short", 4*recSize - 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			o := testOpts("a")
			s := mustOpen(t, dir, o)
			a := appendOK(t, s, pay(0), pay(1), pay(2))
			appendOK(t, s, pay(3), pay(4), pay(5), pay(6))
			s.Close()
			if err := os.Truncate(lastSeg(t, dir), a.end+tc.cut); err != nil {
				t.Fatal(err)
			}
			s = mustOpen(t, dir, o)
			defer s.Close()
			st := s.Stats()
			if st.LastSeq != 3 || st.Truncated != tc.cut || st.Corrupt != 0 {
				t.Fatalf("stats after torn tail: %+v", st)
			}
			es := readAll(t, s.Consumer("a"))
			if len(es) != 3 || !bytes.Equal(es[2].Data, pay(2)) {
				t.Fatalf("got %d entries", len(es))
			}
			if p := appendOK(t, s, pay(7)); p.Seq != 4 {
				t.Fatalf("seq after truncate %d", p.Seq)
			}
		})
	}
}

func flipByte(t *testing.T, path string, off int64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := []byte{0}
	f.ReadAt(b, off)
	b[0] ^= 0xff
	if _, err := f.WriteAt(b, off); err != nil {
		t.Fatal(err)
	}
}

func TestCorruptRecordSkipped(t *testing.T) {
	pay := func(i int) []byte { return []byte(fmt.Sprintf("payload-%04d-xxxxxxxxxxxxxxxx", i)) }
	type corruption struct {
		name    string
		seqs    []int // 要破坏的记录（从 1 起）
		field   int64 // 记录内偏移：0 = 长度字段，8 = seq，24+ = payload
		active  bool  // 破坏的是最后一段（打开时会扫描）
		skipped int
	}
	cases := []corruption{
		{"payload-mid-sealed", []int{5}, 30, false, 1},
		{"length-field-sealed", []int{5}, 1, false, 1},
		{"seq-field-sealed", []int{5}, 9, false, 1},
		{"last-record-of-sealed", []int{10}, 30, false, 1}, // resync 找不到 → 下一段
		{"two-regions", []int{3, 7}, 30, false, 2},
		{"active-mid", []int{2}, 30, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			o := testOpts("a", "b")
			o.SegmentSize = segHeaderSize + 10*(recHeaderSize+int64(len(pay(0)))) // 每段 10 条
			s := mustOpen(t, dir, o)
			pos := map[int]Pos{}
			for i := 1; i <= 25; i++ {
				pos[i] = appendOK(t, s, pay(i))
			}
			s.Close()
			base := 0
			if tc.active {
				base = 20
			}
			for _, q := range tc.seqs {
				p := pos[base+q]
				start := p.end - recHeaderSize - int64(len(pay(0)))
				flipByte(t, segPath(dir, p.seg), start+tc.field)
			}
			s = mustOpen(t, dir, o)
			defer s.Close()
			for _, name := range []string{"a", "b"} {
				es := readAll(t, s.Consumer(name))
				if len(es) != 25-tc.skipped {
					t.Fatalf("%s: read %d want %d", name, len(es), 25-tc.skipped)
				}
				bad := map[int]bool{}
				for _, q := range tc.seqs {
					bad[base+q] = true
				}
				for _, e := range es {
					if bad[int(e.Pos.Seq)] || !bytes.Equal(e.Data, pay(int(e.Pos.Seq))) {
						t.Fatalf("%s: bad entry %v %q", name, e.Pos, e.Data)
					}
				}
			}
			st := s.Stats()
			if st.Corrupt != len(tc.seqs) || st.LastSeq != 25 {
				t.Fatalf("stats %+v", st)
			}
			for _, cs := range st.Consumers {
				if cs.Skipped != uint64(tc.skipped) {
					t.Fatalf("%s skipped %d", cs.Name, cs.Skipped)
				}
			}
			if p := appendOK(t, s, pay(26)); p.Seq != 26 {
				t.Fatalf("append after corruption seq %d", p.Seq)
			}
		})
	}
}

func TestFullThenRecover(t *testing.T) {
	dir := t.TempDir()
	o := testOpts("a", "b")
	o.SegmentSize = 4 << 10
	o.MaxBytes = 32 << 10
	o.Retention = time.Hour // 满时忽略保留期
	s := mustOpen(t, dir, o)
	defer s.Close()
	p := bytes.Repeat([]byte("x"), 500)
	n := 0
	var err error
	for ; n < 1000; n++ {
		if _, err = s.Append(context.Background(), p); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrFull) {
		t.Fatalf("want ErrFull after %d appends, got %v", n, err)
	}
	st := s.Stats()
	if !st.Full || st.Bytes > o.MaxBytes {
		t.Fatalf("stats when full: %+v", st)
	}
	t.Logf("full after %d appends, bytes=%d segments=%d", n, st.Bytes, st.Segments)

	// 只有 a 消费完：b 还卡着，仍然满
	a := s.Consumer("a")
	es := readAll(t, a)
	if err := a.Commit(es[len(es)-1].Pos); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(context.Background(), p); !errors.Is(err, ErrFull) {
		t.Fatalf("slow consumer b must keep it full, got %v", err)
	}
	b := s.Consumer("b")
	es = readAll(t, b)
	if err := b.Commit(es[len(es)-1].Pos); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := s.Append(context.Background(), p); err != nil {
			t.Fatalf("append after consume: %v", err)
		}
	}
	if st := s.Stats(); st.Full {
		t.Fatalf("still full: %+v", st)
	}
	// 一次 Append 大过 MaxBytes：ErrTooLarge 而不是 ErrFull
	big := make([][]byte, 100)
	for i := range big {
		big[i] = p
	}
	if _, err := s.Append(context.Background(), big...); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized batch: %v", err)
	}
}

func TestCleanupRetentionAndSlowestConsumer(t *testing.T) {
	dir := t.TempDir()
	o := testOpts("a", "b")
	o.SegmentSize = 1 << 10
	o.Retention = time.Hour
	s := mustOpen(t, dir, o)
	for i := 0; i < 100; i++ {
		appendOK(t, s, bytes.Repeat([]byte("y"), 100))
	}
	segs0 := s.Stats().Segments
	a, b := s.Consumer("a"), s.Consumer("b")
	ea, eb := readAll(t, a), readAll(t, b)
	a.Commit(ea[len(ea)-1].Pos)
	b.Commit(eb[49].Pos)
	if n, _ := s.Cleanup(); n != 0 {
		t.Fatalf("retention 1h: removed %d", n)
	}
	s.Close()

	o.Retention = 0
	s = mustOpen(t, dir, o)
	defer s.Close()
	n, err := s.Cleanup()
	if err != nil {
		t.Fatal(err)
	}
	st := s.Stats()
	if n == 0 || st.Segments != segs0-n {
		t.Fatalf("removed %d, segments %d -> %d", n, segs0, st.Segments)
	}
	// 还在的最旧段一定包含 b 的下一条
	fs, _ := listSegments(dir)
	if fs[0] > 51 {
		t.Fatalf("deleted a segment b still needs: oldest first=%d", fs[0])
	}
	eb = readAll(t, s.Consumer("b"))
	if len(eb) != 50 || eb[0].Pos.Seq != 51 {
		t.Fatalf("b replay %d from %v", len(eb), eb[0].Pos)
	}
	s.Consumer("b").Commit(eb[len(eb)-1].Pos)
	n, _ = s.Cleanup()
	if st := s.Stats(); st.Segments != 1 {
		t.Fatalf("after all consumed: removed %d, segments %d", n, st.Segments)
	}
	if p := appendOK(t, s, []byte("z")); p.Seq != 101 {
		t.Fatalf("seq %d", p.Seq)
	}
}

func TestBackgroundCleanup(t *testing.T) {
	o := testOpts("a")
	o.SegmentSize = 1 << 10
	o.Retention = 0
	o.CleanupInterval = 10 * time.Millisecond
	s := mustOpen(t, t.TempDir(), o)
	defer s.Close()
	for i := 0; i < 50; i++ {
		appendOK(t, s, bytes.Repeat([]byte("y"), 100))
	}
	c := s.Consumer("a")
	es := readAll(t, c)
	c.Commit(es[len(es)-1].Pos)
	deadline := time.Now().Add(2 * time.Second)
	for s.Stats().Segments > 1 {
		if time.Now().After(deadline) {
			t.Fatalf("background cleanup did not run: %d segments", s.Stats().Segments)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestNewConsumerStartsAtOldestSegment(t *testing.T) {
	dir := t.TempDir()
	o := testOpts("a")
	o.SegmentSize = 1 << 10
	o.Retention = 0
	s := mustOpen(t, dir, o)
	for i := 0; i < 100; i++ {
		appendOK(t, s, rec(i))
	}
	a := s.Consumer("a")
	es := readAll(t, a)
	a.Commit(es[59].Pos)
	s.Cleanup()
	s.Close()
	fs, _ := listSegments(dir)
	oldest := fs[0]
	if oldest == 1 {
		t.Fatal("cleanup removed nothing")
	}

	o.Consumers = []string{"a", "late"}
	s = mustOpen(t, dir, o)
	defer s.Close()
	late := s.Consumer("late")
	if late.Committed().Seq != oldest-1 {
		t.Fatalf("late committed %d, want %d", late.Committed().Seq, oldest-1)
	}
	el := readAll(t, late)
	if len(el) != int(100-oldest+1) || el[0].Pos.Seq != oldest || !bytes.Equal(el[0].Data, rec(int(oldest-1))) {
		t.Fatalf("late read %d from %v", len(el), el[0].Pos)
	}
	ea := readAll(t, s.Consumer("a"))
	if ea[0].Pos.Seq != 61 {
		t.Fatalf("a replay from %v", ea[0].Pos)
	}
	// late 没提交前，它所在的段不许删
	if n, _ := s.Cleanup(); n != 0 {
		t.Fatalf("removed %d segments while late has not committed", n)
	}
}

func TestDirectoryLock(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, testOpts("a"))
	if _, err := Open(dir, testOpts("a")); !errors.Is(err, ErrLocked) {
		t.Fatalf("second open: %v", err)
	}
	s.Close()
	s2 := mustOpen(t, dir, testOpts("a"))
	s2.Close()
}

func TestCommitRules(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, testOpts("a"))
	c := s.Consumer("a")
	p1 := appendOK(t, s, rec(1))
	p2 := appendOK(t, s, rec(2))
	if err := c.Commit(p1); err == nil {
		t.Fatal("commit before read must fail")
	}
	if err := c.Commit(Pos{Seq: 1}); err == nil {
		t.Fatal("commit of a foreign Pos must fail")
	}
	es := readAll(t, c)
	if len(es) != 2 || es[1].Pos != p2 {
		t.Fatalf("read %v want %v", es, p2)
	}
	if err := c.Commit(p2); err != nil {
		t.Fatal(err)
	}
	if err := c.Commit(p1); err != nil || c.Committed() != p2 {
		t.Fatalf("older commit must be a no-op: %v %v", err, c.Committed())
	}
	s.Close()
	s = mustOpen(t, dir, testOpts("a"))
	defer s.Close()
	if s.Consumer("a").Committed() != p2 {
		t.Fatalf("checkpoint not persisted: %v", s.Consumer("a").Committed())
	}
	if es := readAll(t, s.Consumer("a")); len(es) != 0 {
		t.Fatalf("replayed %d after full commit", len(es))
	}
	defer func() {
		if recover() == nil {
			t.Fatal("undeclared consumer must panic")
		}
	}()
	s.Consumer("nope")
}

func TestStatsBacklog(t *testing.T) {
	s := mustOpen(t, t.TempDir(), testOpts("a", "b"))
	defer s.Close()
	for i := 0; i < 10; i++ {
		appendOK(t, s, bytes.Repeat([]byte("q"), 76)) // 每条 100 字节
	}
	time.Sleep(20 * time.Millisecond)
	a := s.Consumer("a")
	es := readAll(t, a)
	a.Commit(es[3].Pos)
	st := s.Stats()
	if st.LastSeq != 10 || st.Appended != 10 || st.Segments != 1 || st.Bytes != segHeaderSize+1000 {
		t.Fatalf("stats %+v", st)
	}
	ca, cb := st.Consumers[0], st.Consumers[1]
	if ca.Name != "a" || ca.Backlog != 6 || ca.BacklogBytes != 600 || ca.Committed != 4 {
		t.Fatalf("a: %+v", ca)
	}
	if cb.Backlog != 10 || cb.BacklogBytes != 1000 || cb.OldestAge < 20*time.Millisecond {
		t.Fatalf("b: %+v", cb)
	}
	a.Commit(es[9].Pos)
	if ca := s.Stats().Consumers[0]; ca.Backlog != 0 || ca.OldestAge != 0 {
		t.Fatalf("a caught up: %+v", ca)
	}
}

func TestCloseWakesReadersAndRejects(t *testing.T) {
	s := mustOpen(t, t.TempDir(), testOpts("a"))
	errc := make(chan error)
	go func() {
		_, err := s.Consumer("a").Read(context.Background(), 10, time.Second)
		errc <- err
	}()
	time.Sleep(20 * time.Millisecond)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Append(context.Background(), rec(i))
		}()
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if err != nil && !errors.Is(err, ErrClosed) {
			t.Fatalf("reader err %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("reader not woken by Close")
	}
	if _, err := s.Append(context.Background(), rec(0)); !errors.Is(err, ErrClosed) {
		t.Fatalf("append after close: %v", err)
	}
}

func TestCheckpointPastTruncatedTail(t *testing.T) {
	// 检查点比恢复后的队尾还新（macOS 普通 fsync + 断电才会出现）：贴到队尾，不报错。
	dir := t.TempDir()
	o := testOpts("a")
	s := mustOpen(t, dir, o)
	c := s.Consumer("a")
	p3 := appendOK(t, s, rec(1), rec(2), rec(3))
	readAll(t, c)
	c.Commit(p3)
	s.Close()
	os.Truncate(lastSeg(t, dir), segHeaderSize)
	s = mustOpen(t, dir, o)
	defer s.Close()
	if got := s.Consumer("a").Committed(); got.Seq != 0 {
		t.Fatalf("committed %v", got)
	}
	appendOK(t, s, rec(9))
	es := readAll(t, s.Consumer("a"))
	if len(es) != 1 || es[0].Pos.Seq != 1 {
		t.Fatalf("read %v", es)
	}
}
