package spool

import (
	"encoding/binary"
	"os"
	"time"
)

// Stats 是队列的快照，供 /v1/stats/ingest 和 /readyz 用。
type Stats struct {
	Bytes     int64  // 所有段的字节数（已落盘）
	MaxBytes  int64  // 上限
	Full      bool   // 正在拒收：上一次 Append 返回了 ErrFull，之后既没有成功写入也没清理掉段
	Segments  int    // 段数
	LastSeq   uint64 // 最后一条已落盘记录的 seq（= 队列创建以来累计追加条数，减去坏记录造成的空洞）
	Appended  uint64 // 本进程累计追加条数
	Syncs     uint64 // 本进程组提交的 fsync 次数（Appended/Syncs ≈ 平均组大小）
	Corrupt   int    // 发现的坏记录区域数（打开时扫描 + 读时发现，按位置去重）
	Truncated int64  // 打开时截掉的不完整尾巴字节数
	Consumers []ConsumerStats
}

// ConsumerStats 是一个消费者的积压。
type ConsumerStats struct {
	Name         string
	Committed    uint64        // 已提交的最后一条 seq
	Backlog      uint64        // 未提交条数（LastSeq - Committed）
	BacklogBytes int64         // 未提交字节数
	OldestAge    time.Duration // 最旧未提交记录的年龄；无积压为 0
	Skipped      uint64        // 因坏记录跳过的条数（本进程内）
}

// Stats 返回当前快照。会为每个有积压的消费者读一次 24 字节的记录头。
func (s *Spool) Stats() Stats {
	commits := make([]Pos, len(s.order))
	for i, n := range s.order {
		commits[i] = s.consumers[n].Committed()
	}
	s.mu.Lock()
	st := Stats{
		Bytes:     s.bytes,
		MaxBytes:  s.opts.MaxBytes,
		Full:      s.full,
		Segments:  len(s.segs),
		LastSeq:   s.durableSeq,
		Appended:  s.appended,
		Syncs:     s.syncs,
		Corrupt:   len(s.corrupt),
		Truncated: s.truncated,
	}
	segs := append([]segInfo(nil), s.segs...)
	s.mu.Unlock()

	now := time.Now()
	for i, n := range s.order {
		c := s.consumers[n]
		p := commits[i]
		cs := ConsumerStats{Name: n, Committed: p.Seq, Skipped: c.skipped.Load()}
		if st.LastSeq > p.Seq {
			cs.Backlog = st.LastSeq - p.Seq
			cs.BacklogBytes = backlogBytes(segs, p)
			if ts, ok := s.recordTimeAfter(segs, p); ok {
				cs.OldestAge = max(now.Sub(time.Unix(0, ts)), 0)
			}
		}
		st.Consumers = append(st.Consumers, cs)
	}
	return st
}

func backlogBytes(segs []segInfo, p Pos) int64 {
	var n int64
	for _, sg := range segs {
		switch {
		case sg.first == p.seg:
			n += sg.size - p.end
		case sg.first > p.seg:
			n += sg.size - segHeaderSize
		}
	}
	return n
}

// recordTimeAfter 读 p 之后第一条记录的追加时刻。
func (s *Spool) recordTimeAfter(segs []segInfo, p Pos) (int64, bool) {
	for _, sg := range segs {
		off := segHeaderSize
		switch {
		case sg.first == p.seg:
			off = p.end
		case sg.first < p.seg:
			continue
		}
		if sg.size-off < recHeaderSize {
			continue
		}
		f, err := os.Open(segPath(s.dir, sg.first))
		if err != nil {
			return 0, false
		}
		var b [recHeaderSize]byte
		_, err = f.ReadAt(b[:], off)
		f.Close()
		if err != nil {
			return 0, false
		}
		return int64(binary.LittleEndian.Uint64(b[16:24])), true
	}
	return 0, false
}
