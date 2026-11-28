// Package spool 是摄入路径的磁盘队列：追加、组提交、检查点、重放。
// 只依赖标准库。格式、语义和用法
package spool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

var (
	// ErrFull：总大小到了 MaxBytes。上层回 503 + Retry-After。
	ErrFull = errors.New("spool: full")
	// ErrClosed：Spool 已关闭。
	ErrClosed = errors.New("spool: closed")
	// ErrLocked：目录已被另一个进程（或另一个 Spool）打开。
	ErrLocked = errors.New("spool: directory locked by another process")
	// ErrTooLarge：单条 payload 超过 MaxPayload，或一次 Append 超过 MaxBytes。
	ErrTooLarge = errors.New("spool: record too large")
	// ErrEmpty：Append 没传 payload。
	ErrEmpty = errors.New("spool: empty append")
)

// SyncMode 选 fsync 的方式。
type SyncMode int

const (
	// SyncFull：os.File.Sync。macOS 上是 F_FULLFSYNC（真落介质），Linux 上是 fsync(2)。
	SyncFull SyncMode = iota
	// SyncPlain：直接 fsync(2)。Linux 上与 SyncFull 相同；macOS 上只到磁盘缓存，断电可能丢。
	SyncPlain
)

// Options 从 DefaultOptions() 起步再改。
type Options struct {
	// Consumers 是全部消费者名（[a-z0-9_-]，1–64 字符）。清理只看这个集合。
	Consumers []string
	// SegmentSize 是段文件的目标大小。单个 Append 大于它时，独占一段（会超过）。
	SegmentSize int64
	// MaxBytes 是所有段的总大小上限，超了 Append 返回 ErrFull。
	MaxBytes int64
	// Retention：所有消费者都越过的段，最后一次写入后再过这么久才删。0 = 立即删。
	// 空间不够时（Append 将触发 ErrFull）忽略保留期，立即删已被越过的段。
	Retention time.Duration
	// CleanupInterval 是后台清理的周期；0 = 不起后台清理，只靠 Cleanup() 和满时清理。
	CleanupInterval time.Duration
	// Sync 选 fsync 方式，见 SyncMode。
	Sync SyncMode
	// Linger：组提交收到第一个 Append 后额外等多久再凑批。0 = 不等
	// （fsync 进行中到达的 Append 自然合进下一组）。上限 50ms。
	Linger time.Duration
	// MaxGroupBytes：一次组提交最多写多少字节（凑够就不再等 Linger）。
	MaxGroupBytes int64
}

// DefaultOptions 返回生产默认值。
func DefaultOptions() Options {
	return Options{
		SegmentSize:     16 << 20,
		MaxBytes:        2 << 30,
		Retention:       24 * time.Hour,
		CleanupInterval: time.Minute,
		Sync:            SyncFull,
		MaxGroupBytes:   8 << 20,
	}
}

// MaxLinger 是 Linger 的上限。
const MaxLinger = 50 * time.Millisecond

// Pos 是记录在队列里的位置。Seq 全局单调、从 1 开始、连续（坏记录会造成空洞）。
// 其余字段是内部定位信息，Pos 只用于回传给 Commit。
type Pos struct {
	Seq uint64
	seg uint64 // 所在段的起始 seq
	end int64  // 记录结尾在段内的偏移
}

func (p Pos) String() string { return fmt.Sprintf("%d@%d+%d", p.Seq, p.seg, p.end) }

// Entry 是读出来的一条记录。Data 归调用方。
type Entry struct {
	Pos  Pos
	Time time.Time // 追加时刻
	Data []byte
}

type segInfo struct {
	first uint64
	size  int64 // 已落盘（fsync 过）的字节数，含 magic
	mtime time.Time
}

type request struct {
	payloads [][]byte
	size     int64
	pos      Pos
	done     chan result
}

type result struct {
	pos Pos
	err error
}

// Spool 是一个主题的磁盘队列。并发安全。
type Spool struct {
	dir  string
	opts Options
	lock *os.File

	reqCh   chan *request
	closing chan struct{}
	wdone   chan struct{}
	bgdone  chan struct{}
	appWG   sync.WaitGroup

	cleanMu sync.Mutex // 串行化清理

	mu         sync.Mutex
	closed     bool
	broken     error // fsync 失败后进入，之后所有 Append 失败
	segs       []segInfo
	bytes      int64 // 已落盘的段字节总数
	reserved   int64 // 已接收、尚未落盘的 Append 字节
	durableSeq uint64
	notify     chan struct{} // durableSeq 前进或关闭时 close 并替换
	appended   uint64        // 本进程累计追加条数
	syncs      uint64        // 本进程组提交 fsync 次数
	full       bool          // 上一次 Append 因满被拒，之后还没成功写入或清理掉段
	truncated  int64         // 打开时截掉的尾巴字节
	corrupt    map[[2]int64]struct{}
	consumers  map[string]*Consumer
	order      []string

	// 写者 goroutine 独占
	wf     *os.File
	wFirst uint64
	wOff   int64
	wNext  uint64
	wbuf   []byte
}

var nameRE = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// Open 打开（或新建）dir 下的队列，并做崩溃恢复：
// 截掉最后一段末尾不完整的批次，载入各消费者的检查点。
func Open(dir string, opts Options) (*Spool, error) {
	d := DefaultOptions()
	if opts.SegmentSize <= 0 {
		opts.SegmentSize = d.SegmentSize
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = d.MaxBytes
	}
	if opts.MaxGroupBytes <= 0 {
		opts.MaxGroupBytes = d.MaxGroupBytes
	}
	if opts.Retention < 0 {
		opts.Retention = 0
	}
	if opts.Linger < 0 {
		opts.Linger = 0
	}
	if opts.Linger > MaxLinger {
		opts.Linger = MaxLinger
	}
	if len(opts.Consumers) == 0 {
		return nil, errors.New("spool: Options.Consumers is empty")
	}
	seen := map[string]bool{}
	for _, n := range opts.Consumers {
		if !nameRE.MatchString(n) {
			return nil, fmt.Errorf("spool: bad consumer name %q", n)
		}
		if seen[n] {
			return nil, fmt.Errorf("spool: duplicate consumer %q", n)
		}
		seen[n] = true
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	lk, err := lockDir(filepath.Join(dir, lockName))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, dir)
	}
	s := &Spool{
		dir:       dir,
		opts:      opts,
		lock:      lk,
		reqCh:     make(chan *request, 1024),
		closing:   make(chan struct{}),
		wdone:     make(chan struct{}),
		bgdone:    make(chan struct{}),
		notify:    make(chan struct{}),
		corrupt:   map[[2]int64]struct{}{},
		consumers: map[string]*Consumer{},
	}
	if err := s.recover(); err != nil {
		lk.Close()
		return nil, err
	}
	for _, n := range opts.Consumers {
		c, err := s.loadConsumer(n)
		if err != nil {
			s.wf.Close()
			lk.Close()
			return nil, err
		}
		s.consumers[n] = c
		s.order = append(s.order, n)
	}
	go s.writer()
	if opts.CleanupInterval > 0 {
		go s.background()
	} else {
		close(s.bgdone)
	}
	return s, nil
}

func (s *Spool) recover() error {
	firsts, err := listSegments(s.dir)
	if err != nil {
		return err
	}
	if len(firsts) == 0 {
		if err := s.createSegment(1); err != nil {
			return err
		}
		s.segs = []segInfo{{first: 1, size: segHeaderSize, mtime: time.Now()}}
		s.bytes = segHeaderSize
		s.wNext, s.wOff = 1, segHeaderSize
		return nil
	}
	for _, f := range firsts[:len(firsts)-1] {
		fi, err := os.Stat(segPath(s.dir, f))
		if err != nil {
			return err
		}
		s.segs = append(s.segs, segInfo{first: f, size: fi.Size(), mtime: fi.ModTime()})
		s.bytes += fi.Size()
	}
	last := firsts[len(firsts)-1]
	p := segPath(s.dir, last)
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	var keep int64
	var lastSeq uint64
	if int64(len(b)) < segHeaderSize {
		// 新段刚建、magic 没写完就被杀。
		if _, err := f.WriteAt([]byte(segMagic), 0); err != nil {
			f.Close()
			return err
		}
		keep, lastSeq = segHeaderSize, last-1
		s.truncated += int64(len(b))
	} else {
		if string(b[:segHeaderSize]) != segMagic {
			f.Close()
			return fmt.Errorf("spool: %s: bad segment magic", p)
		}
		r := scanSegment(b, last)
		keep, lastSeq = r.keep, r.lastSeq
		for _, off := range r.corrupt {
			s.corrupt[[2]int64{int64(last), off}] = struct{}{}
		}
		s.truncated += int64(len(b)) - keep
	}
	if keep != int64(len(b)) {
		if err := f.Truncate(keep); err != nil {
			f.Close()
			return err
		}
	}
	if err := s.fsync(f); err != nil {
		f.Close()
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	s.segs = append(s.segs, segInfo{first: last, size: keep, mtime: fi.ModTime()})
	s.bytes += keep
	s.wf, s.wFirst, s.wOff, s.wNext = f, last, keep, lastSeq+1
	s.durableSeq = lastSeq
	return nil
}

func (s *Spool) fsync(f *os.File) error {
	if s.opts.Sync == SyncPlain {
		return plainFsync(f)
	}
	return f.Sync()
}

// createSegment 新建段文件并写 magic，作为当前写入段。
func (s *Spool) createSegment(first uint64) error {
	f, err := os.OpenFile(segPath(s.dir, first), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(segMagic), 0); err != nil {
		f.Close()
		return err
	}
	if err := s.fsync(f); err != nil {
		f.Close()
		return err
	}
	if err := syncDir(s.dir); err != nil {
		f.Close()
		return err
	}
	if s.wf != nil {
		s.wf.Close()
	}
	s.wf, s.wFirst, s.wOff = f, first, segHeaderSize
	return nil
}

// Append 把 payloads 作为一个原子批次追加，fsync 成功后返回最后一条的位置
// （第一条是 pos.Seq-len(payloads)+1）。要么全部落盘，要么返回错误且全部不在。
// ctx 只在入队前生效；入队后一定等到落盘结果（最多一次 fsync 的时间）。
func (s *Spool) Append(ctx context.Context, payloads ...[]byte) (Pos, error) {
	if len(payloads) == 0 {
		return Pos{}, ErrEmpty
	}
	var size int64
	for _, p := range payloads {
		if len(p) > MaxPayload {
			return Pos{}, ErrTooLarge
		}
		size += recHeaderSize + int64(len(p))
	}
	if size+segHeaderSize > s.opts.MaxBytes {
		return Pos{}, ErrTooLarge
	}
	if err := ctx.Err(); err != nil {
		return Pos{}, err
	}
	if err := s.reserve(size); err != nil {
		return Pos{}, err
	}
	r := &request{payloads: payloads, size: size, done: make(chan result, 1)}
	select {
	case s.reqCh <- r:
	case <-ctx.Done():
		s.unreserve(size)
		s.appWG.Done()
		return Pos{}, ctx.Err()
	}
	res := <-r.done
	s.appWG.Done()
	return res.pos, res.err
}

func (s *Spool) reserve(size int64) error {
	for attempt := 0; ; attempt++ {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return ErrClosed
		}
		if s.broken != nil {
			err := s.broken
			s.mu.Unlock()
			return err
		}
		// 预留新段的 magic。
		if s.bytes+s.reserved+size+segHeaderSize <= s.opts.MaxBytes {
			s.reserved += size
			s.appWG.Add(1)
			s.mu.Unlock()
			return nil
		}
		if attempt > 0 {
			s.full = true
			s.mu.Unlock()
			return ErrFull
		}
		s.mu.Unlock()
		if _, err := s.cleanup(true); err != nil {
			return err
		}
	}
}

func (s *Spool) unreserve(size int64) {
	s.mu.Lock()
	s.reserved -= size
	s.mu.Unlock()
}

func (s *Spool) writer() {
	defer close(s.wdone)
	var group []*request
	for {
		group = group[:0]
		select {
		case r := <-s.reqCh:
			group = append(group, r)
		case <-s.closing:
			for {
				select {
				case r := <-s.reqCh:
					group = append(group, r)
					continue
				default:
				}
				break
			}
			if len(group) > 0 {
				s.commitGroup(group)
			}
			return
		}
		bytes := group[0].size
		var linger <-chan time.Time
		var timer *time.Timer
		if s.opts.Linger > 0 {
			timer = time.NewTimer(s.opts.Linger)
			linger = timer.C
		}
	collect:
		for bytes < s.opts.MaxGroupBytes {
			select {
			case r := <-s.reqCh:
				group = append(group, r)
				bytes += r.size
				continue
			default:
			}
			if linger == nil {
				break
			}
			select {
			case r := <-s.reqCh:
				group = append(group, r)
				bytes += r.size
			case <-linger:
				break collect
			case <-s.closing:
				break collect
			}
		}
		if timer != nil {
			timer.Stop()
		}
		s.commitGroup(group)
	}
}

// commitGroup 把一组请求写进当前段（必要时滚段），每段一次 write + 一次 fsync。
func (s *Spool) commitGroup(group []*request) {
	s.mu.Lock()
	broken := s.broken
	s.mu.Unlock()
	if broken != nil {
		s.failRequests(group, broken)
		return
	}
	now := time.Now().UnixNano()
	i := 0
	for i < len(group) {
		// 决定这一块（同一段内的连续请求）
		buf := s.wbuf[:0]
		startOff, startSeq := s.wOff, s.wNext
		seq := s.wNext
		off := s.wOff
		j := i
		for j < len(group) {
			r := group[j]
			if off > segHeaderSize && off+r.size > s.opts.SegmentSize {
				break
			}
			for k, p := range r.payloads {
				seq++
				buf = appendRecord(buf, seq-1, now, k == len(r.payloads)-1, p)
			}
			off += r.size
			r.pos = Pos{Seq: seq - 1, seg: s.wFirst, end: off}
			j++
		}
		s.wbuf = buf
		if j == i {
			// 当前段放不下第一个请求：滚段
			if err := s.rotate(); err != nil {
				s.failRequests(group[i:], err)
				return
			}
			continue
		}
		if _, err := s.wf.WriteAt(buf, startOff); err != nil {
			err = fmt.Errorf("spool: write: %w", err)
			if terr := s.wf.Truncate(startOff); terr != nil {
				s.setBroken(fmt.Errorf("spool: truncate after failed write: %w", terr))
			}
			s.failRequests(group[i:], err)
			return
		}
		if err := s.fsync(s.wf); err != nil {
			err = fmt.Errorf("spool: fsync: %w", err)
			s.wf.Truncate(startOff)
			s.setBroken(err)
			s.failRequests(group[i:], err)
			return
		}
		n := seq - startSeq
		s.wOff, s.wNext = off, seq
		s.mu.Lock()
		last := &s.segs[len(s.segs)-1]
		last.size = off
		last.mtime = time.Now()
		s.bytes += off - startOff
		for _, r := range group[i:j] {
			s.reserved -= r.size
		}
		s.durableSeq = seq - 1
		s.appended += n
		s.syncs++
		s.full = false
		close(s.notify)
		s.notify = make(chan struct{})
		s.mu.Unlock()
		for _, r := range group[i:j] {
			r.done <- result{pos: r.pos}
		}
		i = j
	}
	if cap(s.wbuf) > 2*int(s.opts.MaxGroupBytes) {
		s.wbuf = nil
	}
}

// rotate 封住当前段，新建以 wNext 命名的段。
func (s *Spool) rotate() error {
	if err := s.createSegment(s.wNext); err != nil {
		return fmt.Errorf("spool: rotate: %w", err)
	}
	s.mu.Lock()
	s.segs = append(s.segs, segInfo{first: s.wNext, size: segHeaderSize, mtime: time.Now()})
	s.bytes += segHeaderSize
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
	return nil
}

func (s *Spool) setBroken(err error) {
	s.mu.Lock()
	if s.broken == nil {
		s.broken = err
	}
	s.mu.Unlock()
}

func (s *Spool) failRequests(rs []*request, err error) {
	s.mu.Lock()
	for _, r := range rs {
		s.reserved -= r.size
	}
	s.mu.Unlock()
	for _, r := range rs {
		r.done <- result{err: err}
	}
}

func (s *Spool) background() {
	defer close(s.bgdone)
	t := time.NewTicker(s.opts.CleanupInterval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			s.Cleanup()
		case <-s.closing:
			return
		}
	}
}

// Cleanup 删除所有声明的消费者都已提交越过、且过了保留期的段，返回删掉的段数。
// 后台按 CleanupInterval 自动跑；也可手动调。
func (s *Spool) Cleanup() (int, error) { return s.cleanup(false) }

func (s *Spool) cleanup(force bool) (int, error) {
	s.cleanMu.Lock()
	defer s.cleanMu.Unlock()
	s.mu.Lock()
	if s.closed && !force {
		s.mu.Unlock()
		return 0, ErrClosed
	}
	minCommitted := ^uint64(0)
	for _, c := range s.consumers {
		if v := c.committedSeq(); v < minCommitted {
			minCommitted = v
		}
	}
	now := time.Now()
	var victims []uint64
	for i := 0; i+1 < len(s.segs); i++ {
		lastSeq := s.segs[i+1].first - 1
		if lastSeq > minCommitted {
			break
		}
		if !force && now.Sub(s.segs[i].mtime) < s.opts.Retention {
			break
		}
		victims = append(victims, s.segs[i].first)
	}
	s.mu.Unlock()
	removed := 0
	for _, f := range victims {
		if err := os.Remove(segPath(s.dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		s.mu.Lock()
		if len(s.segs) > 1 && s.segs[0].first == f {
			s.bytes -= s.segs[0].size
			s.segs = s.segs[1:]
			s.full = false
		}
		s.mu.Unlock()
		removed++
	}
	if removed > 0 {
		if err := syncDir(s.dir); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// Consumer 返回 Open 时声明的消费者。名字没声明过会 panic（编程错误）。
func (s *Spool) Consumer(name string) *Consumer {
	c, ok := s.consumers[name]
	if !ok {
		panic(fmt.Sprintf("spool: consumer %q not declared in Options.Consumers", name))
	}
	return c
}

// Close 等进行中的 Append 落盘，停后台清理，唤醒阻塞的 Read（返回 ErrClosed），释放目录锁。
func (s *Spool) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	s.closed = true
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
	s.appWG.Wait() // 已入队的 Append 都拿到结果
	close(s.closing)
	<-s.wdone
	<-s.bgdone
	for _, c := range s.consumers {
		c.close()
	}
	var err error
	if s.wf != nil {
		if e := s.wf.Close(); e != nil {
			err = e
		}
	}
	if e := s.lock.Close(); e != nil && err == nil {
		err = e
	}
	return err
}

func (s *Spool) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// segBound 返回段 first 的可读上界和是否已封段（后面还有段），以及下一段的起始 seq。
// ok=false 表示该段已不存在。调用方持有 s.mu。
func (s *Spool) segBoundLocked(first uint64) (limit int64, sealed bool, nextFirst uint64, ok bool) {
	for i, sg := range s.segs {
		if sg.first == first {
			if i+1 < len(s.segs) {
				return sg.size, true, s.segs[i+1].first, true
			}
			return sg.size, false, s.durableSeq + 1, true
		}
		if sg.first > first {
			break
		}
	}
	return 0, false, 0, false
}

// segAfterLocked 返回起始 seq 大于 first 的第一个段。
func (s *Spool) segAfterLocked(first uint64) (uint64, bool) {
	for _, sg := range s.segs {
		if sg.first > first {
			return sg.first, true
		}
	}
	return 0, false
}

func (s *Spool) noteCorrupt(seg uint64, off int64) {
	s.mu.Lock()
	s.corrupt[[2]int64{int64(seg), off}] = struct{}{}
	s.mu.Unlock()
}
