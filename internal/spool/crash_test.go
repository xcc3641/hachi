package spool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// 崩溃注入：子进程（本测试二进制 re-exec，跑 TestCrashChild）持续 Append 带序号的记录，
// 每次 Append 成功后把该 goroutine 已确认的最大序号写进 ack 文件；父进程随机时刻 SIGKILL，
// 重新打开后校验。mode=both 时子进程里还有一个消费者边读边 Commit，也一起被杀。

const (
	crashEnv       = "SPOOL_CRASH_CHILD"
	crashSegSize   = 256 << 10
	crashPayloadSz = 120
)

var crashConsumers = []string{"verify", "crashc"}

func crashOpts() Options {
	o := DefaultOptions()
	o.Consumers = crashConsumers
	o.CleanupInterval = 0
	o.SegmentSize = crashSegSize
	o.Sync = SyncPlain
	return o
}

// payload: "g n b0 k i|padding"，n 是该 goroutine 的记录序号，本批第一条是 b0，共 k 条，本条是第 i 条。
func crashPayload(g, n, b0, k, i int) []byte {
	s := fmt.Sprintf("%d %d %d %d %d|", g, n, b0, k, i)
	return append([]byte(s), bytes.Repeat([]byte{'.'}, crashPayloadSz-len(s))...)
}

func parseCrashPayload(b []byte) (g, n, b0, k, i int, err error) {
	j := bytes.IndexByte(b, '|')
	if j < 0 || len(b) != crashPayloadSz {
		return 0, 0, 0, 0, 0, fmt.Errorf("bad payload %q", b)
	}
	_, err = fmt.Sscanf(string(b[:j]), "%d %d %d %d %d", &g, &n, &b0, &k, &i)
	return
}

func TestCrashChild(t *testing.T) {
	if os.Getenv(crashEnv) == "" {
		t.Skip("helper process for TestCrashReplay")
	}
	dir := os.Getenv("SPOOL_DIR")
	mode := os.Getenv("SPOOL_MODE")
	var starts []int
	for _, f := range strings.Split(os.Getenv("SPOOL_START"), ",") {
		v, _ := strconv.Atoi(f)
		starts = append(starts, v)
	}
	ack, err := os.OpenFile(os.Getenv("SPOOL_ACK"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, crashOpts())
	if err != nil {
		crashDie(err)
	}
	ctx := context.Background()
	if mode == "both" {
		proc, err := os.OpenFile(os.Getenv("SPOOL_PROC"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			c := s.Consumer("crashc")
			for {
				es, err := c.Read(ctx, 1+rand.IntN(200), time.Duration(rand.IntN(3))*time.Millisecond)
				if err != nil {
					return
				}
				var b []byte
				for _, e := range es {
					b = strconv.AppendUint(b, e.Pos.Seq, 10)
					b = append(b, '\n')
				}
				proc.Write(b) // 「处理」
				if err := c.Commit(es[len(es)-1].Pos); err != nil {
					crashDie(err)
				}
			}
		}()
	}
	var wg sync.WaitGroup
	for g := range starts {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			n := starts[g]
			var a [8]byte
			for {
				k := 1 + rand.IntN(5)
				ps := make([][]byte, k)
				for i := range ps {
					ps[i] = crashPayload(g, n+i, n, k, i)
				}
				if _, err := s.Append(ctx, ps...); err != nil {
					crashDie(err)
				}
				n += k
				binary.LittleEndian.PutUint64(a[:], uint64(n-1)+1) // 存 max+1，0 = 无
				ack.WriteAt(a[:], int64(g*8))
			}
		}(g)
	}
	wg.Wait()
}

// crashDie 让子进程以非 SIGKILL 的方式退出，父进程会当作失败。
func crashDie(err error) {
	fmt.Fprintln(os.Stderr, "crash child:", err)
	os.Exit(3)
}

type crashState struct {
	next      []int  // 每个 goroutine 下一个序号
	committed uint64 // crashc 上一轮结束时的检查点
}

func TestCrashReplay(t *testing.T) {
	// 普通 go test 跑 10 轮；验收长跑用 SPOOL_CRASH_ROUNDS=60。
	rounds := 10
	if v, _ := strconv.Atoi(os.Getenv("SPOOL_CRASH_ROUNDS")); v > 0 {
		rounds = v
	} else if testing.Short() {
		rounds = 5
	}
	for _, mode := range []string{"writer", "both"} {
		t.Run(mode, func(t *testing.T) { runCrash(t, mode, rounds) })
	}
}

func runCrash(t *testing.T, mode string, rounds int) {
	base := t.TempDir()
	dir := filepath.Join(base, "spool")
	ackPath := filepath.Join(base, "ack")
	procPath := filepath.Join(base, "proc")
	const G = 8
	st := crashState{next: make([]int, G)}
	var truncRounds, totalRecs int
	for r := 0; r < rounds; r++ {
		g := 1
		if r%2 == 1 {
			g = G
		}
		os.Remove(ackPath)
		if mode == "both" {
			markRound(t, procPath)
		}
		starts := make([]string, g)
		for i := range starts {
			starts[i] = strconv.Itoa(st.next[i])
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.count=1")
		cmd.Env = append(os.Environ(), crashEnv+"=1", "SPOOL_DIR="+dir, "SPOOL_MODE="+mode,
			"SPOOL_START="+strings.Join(starts, ","), "SPOOL_ACK="+ackPath, "SPOOL_PROC="+procPath)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(30+rand.IntN(270)) * time.Millisecond)
		cmd.Process.Signal(syscall.SIGKILL)
		err := cmd.Wait()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("round %d: child did not die by SIGKILL: %v\n%s", r, err, out.String())
		}
		acked := readAcks(ackPath, g)
		garbage := 0
		if r%4 >= 2 { // 一半轮次：尾部追加随机字节，模拟没写完的组提交
			garbage = 1 + rand.IntN(300)
			appendGarbage(t, dir, garbage)
		}
		trunc, n := verifyCrashRound(t, r, dir, mode, procPath, acked, &st)
		if garbage > 0 && trunc < int64(garbage) {
			t.Fatalf("round %d: %d garbage bytes but only %d truncated", r, garbage, trunc)
		}
		if trunc > 0 {
			truncRounds++
		}
		totalRecs = n
	}
	t.Logf("mode=%s rounds=%d records=%d rounds-with-truncated-tail=%d final-checkpoint=%d",
		mode, rounds, totalRecs, truncRounds, st.committed)
}

func appendGarbage(t *testing.T, dir string, n int) {
	fs, err := listSegments(dir)
	if err != nil || len(fs) == 0 {
		return // 子进程还没来得及建目录
	}
	f, err := os.OpenFile(segPath(dir, fs[len(fs)-1]), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rand.IntN(256))
	}
	f.Write(b)
}

func readAcks(path string, g int) []int {
	b, _ := os.ReadFile(path)
	out := make([]int, g)
	for i := range out {
		out[i] = -1
		if len(b) >= (i+1)*8 {
			out[i] = int(binary.LittleEndian.Uint64(b[i*8:])) - 1
		}
	}
	return out
}

func verifyCrashRound(t *testing.T, r int, dir, mode, procPath string, acked []int, st *crashState) (int64, int) {
	t.Helper()
	s, err := Open(dir, crashOpts())
	if err != nil {
		t.Fatalf("round %d: reopen: %v", r, err)
	}
	defer s.Close()
	stats := s.Stats()
	if stats.Corrupt != 0 {
		t.Fatalf("round %d: corrupt records after kill: %+v", r, stats)
	}
	es := readAll(t, s.Consumer("verify"))
	if uint64(len(es)) != stats.LastSeq {
		t.Fatalf("round %d: read %d records, LastSeq %d", r, len(es), stats.LastSeq)
	}
	next := make([]int, len(st.next))
	open := -1 // 正在进行中的批次的 goroutine；批次必须在日志里连续且完整
	var openB0, openK, openI int
	for idx, e := range es {
		if e.Pos.Seq != uint64(idx+1) {
			t.Fatalf("round %d: seq %d at index %d", r, e.Pos.Seq, idx)
		}
		g, n, b0, k, i, err := parseCrashPayload(e.Data)
		if err != nil {
			t.Fatalf("round %d seq %d: %v", r, e.Pos.Seq, err)
		}
		if n != next[g] {
			t.Fatalf("round %d seq %d: g%d n=%d want %d (dup/gap/reorder)", r, e.Pos.Seq, g, n, next[g])
		}
		next[g] = n + 1
		if open >= 0 {
			if g != open || b0 != openB0 || k != openK || i != openI+1 {
				t.Fatalf("round %d seq %d: batch interleaved/partial", r, e.Pos.Seq)
			}
		} else if i != 0 || b0 != n {
			t.Fatalf("round %d seq %d: batch starts mid-way", r, e.Pos.Seq)
		}
		open, openB0, openK, openI = g, b0, k, i
		if i == k-1 {
			open = -1
		}
	}
	if open >= 0 {
		t.Fatalf("round %d: log ends with a partial batch", r)
	}
	for g, a := range acked {
		if a >= next[g] {
			t.Fatalf("round %d: g%d acked %d but only %d present (lost acknowledged record)", r, g, a, next[g]-1)
		}
		if a >= 0 && a < st.next[g] {
			t.Fatalf("round %d: g%d ack regressed", r, g)
		}
	}
	copy(st.next, next)

	if mode == "both" {
		c := s.Consumer("crashc")
		cp := c.Committed().Seq
		if cp < st.committed || cp > stats.LastSeq {
			t.Fatalf("round %d: checkpoint %d (prev %d, last %d)", r, cp, st.committed, stats.LastSeq)
		}
		lastRound := procLastRound(t, procPath)
		if len(lastRound) > 0 {
			if lastRound[0] != st.committed+1 {
				t.Fatalf("round %d: consumer replay began at %d, want checkpoint+1=%d", r, lastRound[0], st.committed+1)
			}
			for i := 1; i < len(lastRound); i++ {
				if lastRound[i] != lastRound[i-1]+1 {
					t.Fatalf("round %d: consumer out of order %d after %d", r, lastRound[i], lastRound[i-1])
				}
			}
			if cp > lastRound[len(lastRound)-1] {
				t.Fatalf("round %d: committed %d beyond processed %d", r, cp, lastRound[len(lastRound)-1])
			}
		} else if cp != st.committed {
			t.Fatalf("round %d: checkpoint moved without processing", r)
		}
		// 父进程重放：从检查点之后、按顺序
		rs := readAll(t, c)
		if uint64(len(rs)) != stats.LastSeq-cp || (len(rs) > 0 && rs[0].Pos.Seq != cp+1) {
			t.Fatalf("round %d: replay after checkpoint %d returned %d entries", r, cp, len(rs))
		}
		st.committed = cp
	}
	return stats.Truncated, len(es)
}

// markRound 在处理日志里写一轮的分隔行 R（先补齐被杀时写了一半的行）。
func markRound(t *testing.T, path string) {
	b, _ := os.ReadFile(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if len(b) > 0 && b[len(b)-1] != '\n' {
		f.Write([]byte("\n"))
	}
	f.Write([]byte("R\n"))
}

// procLastRound 返回处理日志里最后一轮（最后一个 R 之后）的完整行。
func procLastRound(t *testing.T, path string) []uint64 {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		b = b[:i+1] // 丢掉被杀时写了一半的行
	} else {
		b = nil
	}
	var out []uint64
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		l := sc.Text()
		if l == "R" {
			out = out[:0]
			continue
		}
		v, err := strconv.ParseUint(l, 10, 64)
		if err != nil {
			t.Fatalf("proc log line %q", l)
		}
		out = append(out, v)
	}
	return out
}
