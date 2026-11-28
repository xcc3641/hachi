package spool

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// 文件格式（小端）：
//
//	段文件 <first-seq 20 位十进制>.seg
//	  [0:8]   magic "HSPOOL01"
//	  [8:]    记录 × N
//
//	记录
//	  [0:4]   uint32  bit31 = 批次结束标记，低 31 位 = payload 长度
//	  [4:8]   uint32  CRC32-C，覆盖 [0:4] ++ [8:24] ++ payload
//	  [8:16]  uint64  seq（全局单调，从 1 开始）
//	  [16:24] int64   追加时刻，Unix 纳秒
//	  [24:]   payload
const (
	segMagic      = "HSPOOL01"
	segHeaderSize = int64(len(segMagic))
	recHeaderSize = 24
	segExt        = ".seg"
	ckptExt       = ".ckpt"
	lockName      = "LOCK"

	endOfBatch = uint32(1) << 31
	lenMask    = endOfBatch - 1

	// MaxPayload 是单条记录 payload 的上限。
	MaxPayload = 64 << 20
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

type recHeader struct {
	length int64
	end    bool
	crc    uint32
	seq    uint64
	ts     int64
}

func parseHeader(b []byte) recHeader {
	lf := binary.LittleEndian.Uint32(b[0:4])
	return recHeader{
		length: int64(lf & lenMask),
		end:    lf&endOfBatch != 0,
		crc:    binary.LittleEndian.Uint32(b[4:8]),
		seq:    binary.LittleEndian.Uint64(b[8:16]),
		ts:     int64(binary.LittleEndian.Uint64(b[16:24])),
	}
}

func recordCRC(hdr, payload []byte) uint32 {
	c := crc32.Update(0, crcTable, hdr[0:4])
	c = crc32.Update(c, crcTable, hdr[8:24])
	return crc32.Update(c, crcTable, payload)
}

// appendRecord 把一条记录编码追加到 buf。
func appendRecord(buf []byte, seq uint64, ts int64, end bool, payload []byte) []byte {
	var h [recHeaderSize]byte
	lf := uint32(len(payload))
	if end {
		lf |= endOfBatch
	}
	binary.LittleEndian.PutUint32(h[0:4], lf)
	binary.LittleEndian.PutUint64(h[8:16], seq)
	binary.LittleEndian.PutUint64(h[16:24], uint64(ts))
	binary.LittleEndian.PutUint32(h[4:8], recordCRC(h[:], payload))
	buf = append(buf, h[:]...)
	return append(buf, payload...)
}

// validAt 判断 b[off:] 开头是不是一条完整、CRC 正确、seq 落在 (minSeq, maxSeq] 的记录。
func validAt(b []byte, off int64, minSeq, maxSeq uint64) (recHeader, bool) {
	if int64(len(b))-off < recHeaderSize {
		return recHeader{}, false
	}
	h := parseHeader(b[off:])
	if h.seq <= minSeq || h.seq > maxSeq {
		return h, false
	}
	if h.length > MaxPayload || off+recHeaderSize+h.length > int64(len(b)) {
		return h, false
	}
	p := b[off+recHeaderSize : off+recHeaderSize+h.length]
	return h, recordCRC(b[off:off+recHeaderSize], p) == h.crc
}

// resync 从 b[from:] 往后逐字节找下一条合法记录，找不到返回 -1。
func resync(b []byte, from int64, minSeq, maxSeq uint64) int64 {
	for i := from; int64(len(b))-i >= recHeaderSize; i++ {
		seq := binary.LittleEndian.Uint64(b[i+8 : i+16])
		if seq <= minSeq || seq > maxSeq {
			continue
		}
		if _, ok := validAt(b, i, minSeq, maxSeq); ok {
			return i
		}
	}
	return -1
}

func segName(first uint64) string { return fmt.Sprintf("%020d%s", first, segExt) }

func segPath(dir string, first uint64) string { return filepath.Join(dir, segName(first)) }

func ckptPath(dir, name string) string { return filepath.Join(dir, name+ckptExt) }

// listSegments 返回目录里所有段的起始 seq，升序。
func listSegments(dir string) ([]uint64, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []uint64
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, segExt) || len(n) != 20+len(segExt) {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimSuffix(n, segExt), 10, 64)
		if err != nil || v == 0 {
			continue
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// scanResult 是扫描整段的结果（打开时用于最后一段）。
type scanResult struct {
	keep     int64  // 截断点：最后一个完整批次的结尾
	lastSeq  uint64 // 截断点之前最后一条记录的 seq；没有记录时 = first-1
	corrupt  []int64
	recCount int
}

// scanSegment 扫描内存里的一整段（含 magic）。坏区域先尝试 resync，
// resync 不到就当作写一半的尾巴。只在批次结束标记处更新截断点，
// 所以半个批次会被整体截掉。
func scanSegment(b []byte, first uint64) scanResult {
	r := scanResult{keep: segHeaderSize, lastSeq: first - 1}
	off := segHeaderSize
	expect := first - 1 // 上一条的 seq
	const maxSeq = ^uint64(0)
	n := 0
	for off < int64(len(b)) {
		h, ok := validAt(b, off, expect, maxSeq)
		if !ok {
			next := resync(b, off+1, expect, maxSeq)
			if next < 0 {
				break // 写一半的尾巴
			}
			r.corrupt = append(r.corrupt, off)
			off = next
			continue
		}
		expect = h.seq
		off += recHeaderSize + h.length
		n++
		if h.end {
			r.keep, r.lastSeq, r.recCount = off, h.seq, n
		}
	}
	return r
}
