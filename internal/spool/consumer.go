package spool

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// 检查点文件 <name>.ckpt，32 字节小端：
//
//	[0:4]   magic "HCK1"
//	[4:12]  已提交的最后一条 seq
//	[12:20] 该记录所在段的起始 seq
//	[20:28] 该记录结尾在段内的偏移
//	[28:32] CRC32-C over [0:28]
const (
	ckptMagic = "HCK1"
	ckptSize  = 32
)

const readChunk = 256 << 10

// Consumer 按写入顺序读一个主题。Read 应由一个 goroutine 调用（并发调用会被串行化）；
// Commit 可以在另一个 goroutine 调用。
type Consumer struct {
	s    *Spool
	name string

	rmu    sync.Mutex // 读状态
	rseg   uint64
	roff   int64
	rnext  uint64 // 期望的下一条 seq
	f      *os.File
	fseg   uint64
	buf    []byte
	bufOff int64

	lastRead atomic.Uint64
	skipped  atomic.Uint64

	cmu    sync.Mutex
	commit Pos // 已提交的位置；Seq = 最后一条已处理记录
}

// Name 返回消费者名。
func (c *Consumer) Name() string { return c.name }

func (s *Spool) loadConsumer(name string) (*Consumer, error) {
	c := &Consumer{s: s, name: name}
	oldest := s.segs[0]
	active := s.segs[len(s.segs)-1]
	start := Pos{Seq: oldest.first - 1, seg: oldest.first, end: segHeaderSize}
	b, err := os.ReadFile(ckptPath(s.dir, name))
	switch {
	case errors.Is(err, os.ErrNotExist):
		// 新消费者：从最旧的现存段开始。
	case err != nil:
		return nil, err
	default:
		p, err := parseCkpt(b)
		if err != nil {
			return nil, fmt.Errorf("spool: checkpoint %s: %w", ckptPath(s.dir, name), err)
		}
		limit, _, _, ok := s.segBoundLocked(p.seg)
		switch {
		case p.Seq > s.durableSeq || (ok && p.end > limit):
			// 检查点超过了恢复后的队尾（只可能是断电丢了未真正落盘的数据）：贴到队尾。
			start = Pos{Seq: s.durableSeq, seg: active.first, end: active.size}
		case !ok:
			// 检查点所在段已删（消费者曾被移出集合）：从最旧段开始，跳过的计数。
			if p.Seq+1 < oldest.first {
				c.skipped.Add(oldest.first - 1 - p.Seq)
			}
			if p.Seq >= oldest.first {
				return nil, fmt.Errorf("spool: checkpoint %s points at missing segment %d", name, p.seg)
			}
		default:
			start = p
		}
	}
	c.commit = start
	c.rseg, c.roff, c.rnext = start.seg, start.end, start.Seq+1
	c.lastRead.Store(start.Seq)
	return c, nil
}

func parseCkpt(b []byte) (Pos, error) {
	if len(b) != ckptSize || string(b[:4]) != ckptMagic {
		return Pos{}, errors.New("bad checkpoint format")
	}
	if crc32.Checksum(b[:28], crcTable) != binary.LittleEndian.Uint32(b[28:32]) {
		return Pos{}, errors.New("bad checkpoint crc")
	}
	return Pos{
		Seq: binary.LittleEndian.Uint64(b[4:12]),
		seg: binary.LittleEndian.Uint64(b[12:20]),
		end: int64(binary.LittleEndian.Uint64(b[20:28])),
	}, nil
}

func encodeCkpt(p Pos) []byte {
	b := make([]byte, ckptSize)
	copy(b, ckptMagic)
	binary.LittleEndian.PutUint64(b[4:12], p.Seq)
	binary.LittleEndian.PutUint64(b[12:20], p.seg)
	binary.LittleEndian.PutUint64(b[20:28], uint64(p.end))
	binary.LittleEndian.PutUint32(b[28:32], crc32.Checksum(b[:28], crcTable))
	return b
}

// Read 阻塞到至少有一条新记录（或 ctx 取消、Spool 关闭），然后继续攒：
// 凑够 max 条、或从拿到第一条起过了 wait，就返回。wait<=0 = 有多少拿多少立即返回。
// 只返回已 fsync 的记录。没有记录时 ctx 取消返回 ctx.Err()，关闭返回 ErrClosed；
// 已攒到记录时这两种情况都先把记录返回（err=nil）。
// 每次 Read 从上一次 Read 的结尾继续，与是否 Commit 无关；重启后才从检查点重放。
func (c *Consumer) Read(ctx context.Context, max int, wait time.Duration) ([]Entry, error) {
	if max <= 0 {
		max = 1
	}
	c.rmu.Lock()
	defer c.rmu.Unlock()
	var out []Entry
	var deadline <-chan time.Time
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		c.s.mu.Lock()
		ch, closed := c.s.notify, c.s.closed
		c.s.mu.Unlock()
		if closed {
			if len(out) > 0 {
				return out, nil
			}
			return nil, ErrClosed
		}
		var err error
		out, err = c.fill(out, max)
		if err != nil {
			return out, err
		}
		if len(out) >= max {
			return out, nil
		}
		if len(out) > 0 {
			if wait <= 0 {
				return out, nil
			}
			if timer == nil {
				timer = time.NewTimer(wait)
				deadline = timer.C
			}
		}
		select {
		case <-ch:
		case <-deadline:
			return out, nil
		case <-ctx.Done():
			if len(out) > 0 {
				return out, nil
			}
			return nil, ctx.Err()
		}
	}
}

// fill 读出当前已落盘的记录，直到 max 条或读到队尾。
func (c *Consumer) fill(out []Entry, max int) ([]Entry, error) {
	s := c.s
	for len(out) < max {
		s.mu.Lock()
		limit, sealed, nextFirst, ok := s.segBoundLocked(c.rseg)
		var after uint64
		var hasAfter bool
		if !ok {
			after, hasAfter = s.segAfterLocked(c.rseg)
		}
		s.mu.Unlock()
		if !ok {
			if !hasAfter {
				return out, nil
			}
			c.switchTo(after)
			continue
		}
		if c.roff >= limit {
			if !sealed {
				return out, nil
			}
			c.switchTo(nextFirst)
			continue
		}
		maxSeq := nextFirst - 1
		var h recHeader
		good := limit-c.roff >= recHeaderSize
		if good {
			hdr, err := c.get(c.roff, recHeaderSize, limit)
			if err != nil {
				return out, err
			}
			h = parseHeader(hdr)
			good = h.seq >= c.rnext && h.seq <= maxSeq &&
				h.length <= MaxPayload && c.roff+recHeaderSize+h.length <= limit
		}
		var rec []byte
		var err error
		if good {
			rec, err = c.get(c.roff, recHeaderSize+h.length, limit)
			if err != nil {
				return out, err
			}
			good = recordCRC(rec[:recHeaderSize], rec[recHeaderSize:]) == h.crc
		}
		if !good {
			s.noteCorrupt(c.rseg, c.roff)
			next, err := c.resyncFrom(limit, maxSeq)
			if err != nil {
				return out, err
			}
			c.roff = next
			continue
		}
		if h.seq > c.rnext {
			c.skipped.Add(h.seq - c.rnext)
		}
		data := make([]byte, h.length)
		copy(data, rec[recHeaderSize:])
		c.roff += recHeaderSize + h.length
		c.rnext = h.seq + 1
		out = append(out, Entry{
			Pos:  Pos{Seq: h.seq, seg: c.rseg, end: c.roff},
			Time: time.Unix(0, h.ts),
			Data: data,
		})
		c.lastRead.Store(h.seq)
	}
	return out, nil
}

func (c *Consumer) switchTo(first uint64) {
	if first > c.rnext {
		c.skipped.Add(first - c.rnext)
		c.rnext = first
	}
	c.rseg, c.roff = first, segHeaderSize
}

// resyncFrom 在坏记录之后找同一段里的下一条合法记录；找不到就跳到段尾（之后进入下一段）。
func (c *Consumer) resyncFrom(limit int64, maxSeq uint64) (int64, error) {
	if err := c.openSeg(); err != nil {
		return 0, err
	}
	from := c.roff + 1
	b := make([]byte, limit-from)
	if _, err := c.f.ReadAt(b, from); err != nil && !(errors.Is(err, io.EOF) && len(b) == 0) {
		return 0, err
	}
	i := resync(b, 0, c.rnext-1, maxSeq)
	if i < 0 {
		return limit, nil
	}
	return from + i, nil
}

func (c *Consumer) openSeg() error {
	if c.f != nil && c.fseg == c.rseg {
		return nil
	}
	if c.f != nil {
		c.f.Close()
		c.f = nil
	}
	f, err := os.Open(segPath(c.s.dir, c.rseg))
	if err != nil {
		return err
	}
	c.f, c.fseg = f, c.rseg
	c.buf, c.bufOff = c.buf[:0], 0
	return nil
}

// get 返回段内 [off, off+n) 的字节（读不出完整 n 字节时返回能读到的部分）。
// 只读 limit（已落盘边界）以内的字节，所以缓存永远不会过期。
func (c *Consumer) get(off int64, n int64, limit int64) ([]byte, error) {
	if err := c.openSeg(); err != nil {
		return nil, err
	}
	if off+n > limit {
		n = limit - off
	}
	if off >= c.bufOff && off+n <= c.bufOff+int64(len(c.buf)) {
		return c.buf[off-c.bufOff : off-c.bufOff+n], nil
	}
	size := max(n, readChunk)
	if off+size > limit {
		size = limit - off
	}
	if int64(cap(c.buf)) < size {
		c.buf = make([]byte, size)
	}
	c.buf = c.buf[:size]
	m, err := c.f.ReadAt(c.buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if int64(m) < size {
		return nil, fmt.Errorf("spool: segment %d shorter than durable size", c.rseg)
	}
	c.bufOff = off
	return c.buf[:n], nil
}

// Commit 原子推进检查点：Read 返回过的 pos 及之前的记录都算已处理。
// 写临时文件 + fsync + rename + fsync 目录。比已提交的旧或相等时什么也不做。
func (c *Consumer) Commit(p Pos) error {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	if p.Seq <= c.commit.Seq {
		return nil
	}
	if p.seg == 0 || p.end < segHeaderSize {
		return errors.New("spool: Commit with a Pos not returned by Read")
	}
	if p.Seq > c.lastRead.Load() {
		return fmt.Errorf("spool: Commit(%d) beyond last read %d", p.Seq, c.lastRead.Load())
	}
	dst := ckptPath(c.s.dir, c.name)
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(encodeCkpt(p)); err != nil {
		f.Close()
		return err
	}
	if err := c.s.fsync(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	if err := syncDir(c.s.dir); err != nil {
		return err
	}
	c.commit = p
	return nil
}

// Committed 返回已提交的位置（Seq=0 表示从未提交且队列从 1 开始）。
func (c *Consumer) Committed() Pos {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	return c.commit
}

// Rewind 把读游标退回已提交的位置：下一次 Read 会重新返回最后一次 Commit 之后的
// 全部记录。消费者任务在进程内被重启时调用（读了但没提交的那一批要重放，
// 否则后续 Commit 会越过它）。进程启动时调用是空操作。
func (c *Consumer) Rewind() {
	p := c.Committed()
	c.rmu.Lock()
	defer c.rmu.Unlock()
	if c.f != nil {
		c.f.Close()
		c.f = nil
	}
	c.buf, c.bufOff = c.buf[:0], 0
	c.rseg, c.roff, c.rnext = p.seg, p.end, p.Seq+1
	c.lastRead.Store(p.Seq)
}

func (c *Consumer) committedSeq() uint64 {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	return c.commit.Seq
}

func (c *Consumer) close() {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	if c.f != nil {
		c.f.Close()
		c.f = nil
	}
}
