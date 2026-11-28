package debugfiles

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
)

// Blobs: content-addressed, zstd-compressed files under
// <dataDir>/debugfiles/blobs/<sha256[:2]>/<sha256>.zst, named by the SHA-256
// of the original content, so one content is stored once however many
// (project, debug_id, kind) rows point at it.
// A blob is a sequence of independent zstd frames of FrameSize raw bytes
// each: any zstd decoder reads it as one stream, and while staging the frame
// index gives random access (ELF / Mach-O parsers need it) without a raw copy.

const (
	// CodecZstd marks a row whose content is a blob.
	CodecZstd = "zstd"
	// FrameSize is the raw bytes per zstd frame.
	FrameSize = 8 << 20
	// BlobGrace: GC leaves unreferenced blobs and temp files younger than this.
	BlobGrace = time.Hour

	blobDir = "blobs"
	tmpDir  = "tmp"
	// blobLockNS is the first key of pg_advisory_xact_lock(int, int) for
	// per-blob locks (the second is taken from the hash).
	blobLockNS = 0x68646266 // "hdbf"
)

// BlobRelPath is a blob's path relative to the data dir.
func BlobRelPath(sha string) string {
	return "debugfiles/" + blobDir + "/" + sha[:2] + "/" + sha + ".zst"
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

func (s *Store) blobPath(sha string) string {
	return filepath.Join(s.dataDir, filepath.FromSlash(BlobRelPath(sha)))
}

func (s *Store) tmpPath() string { return filepath.Join(s.dataDir, "debugfiles", tmpDir) }

func newEncoder() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithEncoderConcurrency(1))
}

func newDecoder(r io.Reader) (*zstd.Decoder, error) {
	return zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
}

type frame struct{ raw, comp int64 } // start offsets

// Digest is what compressing a content yields.
type Digest struct {
	SHA256     string
	SHA1       string // Info.Checksum
	Size       int64  // raw bytes
	StoredSize int64  // compressed bytes
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// compress writes src to dst as FrameSize zstd frames, hashing the raw
// bytes. Memory is the encoder's, whatever the input size.
func compress(dst io.Writer, src io.Reader) (Digest, []frame, error) {
	enc, err := newEncoder()
	if err != nil {
		return Digest{}, nil, err
	}
	h256, h1 := sha256.New(), sha1.New()
	src = io.TeeReader(src, io.MultiWriter(h256, h1))
	cw := &countWriter{w: dst}
	var d Digest
	var frames []frame
	for {
		frames = append(frames, frame{raw: d.Size, comp: cw.n})
		enc.Reset(cw)
		n, err := io.CopyN(enc, src, FrameSize)
		d.Size += n
		if cerr := enc.Close(); cerr != nil && (err == nil || errors.Is(err, io.EOF)) {
			return Digest{}, nil, cerr
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Digest{}, nil, err
		}
	}
	// The last frame may be empty (input was a multiple of FrameSize); keep
	// it in the stream (valid zstd) but not in the index.
	if len(frames) > 1 && frames[len(frames)-1].raw == d.Size {
		frames = frames[:len(frames)-1]
	}
	d.StoredSize = cw.n
	d.SHA256 = hex.EncodeToString(h256.Sum(nil))
	d.SHA1 = hex.EncodeToString(h1.Sum(nil))
	return d, frames, nil
}

// Compress measures what storing r would take (sha256, sha1, raw and
// compressed size) without writing anything: dry runs and plans.
func Compress(r io.Reader) (Digest, error) {
	d, _, err := compress(io.Discard, r)
	return d, err
}

// Staged is content compressed into a temp file under debugfiles/tmp/, not
// yet in the index. ReadAt serves the raw bytes (one frame decoded at a time),
// so a stream (a tar member) can be classified before it is kept. Commit it
// with Store.Commit or drop it with Discard.
type Staged struct {
	Digest
	path   string
	f      *os.File
	frames []frame

	mu    sync.Mutex
	dec   *zstd.Decoder
	cur   int // cached frame, -1 = none
	buf   []byte
	moved bool
}

// Stage compresses r into a temp file.
func (s *Store) Stage(r io.Reader) (*Staged, error) {
	if err := os.MkdirAll(s.tmpPath(), 0o750); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(s.tmpPath(), ".stage-*")
	if err != nil {
		return nil, err
	}
	st := &Staged{path: f.Name(), f: f, cur: -1}
	d, frames, err := compress(f, r)
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		st.Discard()
		return nil, err
	}
	st.Digest, st.frames = d, frames
	return st, nil
}

// ReadAt reads the raw (uncompressed) content.
func (st *Staged) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, os.ErrInvalid
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	total := 0
	for len(p) > 0 {
		if off >= st.Size {
			return total, io.EOF
		}
		i := sort.Search(len(st.frames), func(i int) bool { return st.frames[i].raw > off }) - 1
		if err := st.load(i); err != nil {
			return total, err
		}
		n := copy(p, st.buf[off-st.frames[i].raw:])
		total += n
		p = p[n:]
		off += int64(n)
	}
	return total, nil
}

func (st *Staged) load(i int) error {
	if st.cur == i {
		return nil
	}
	end := st.StoredSize
	if i+1 < len(st.frames) {
		end = st.frames[i+1].comp
	}
	sr := io.NewSectionReader(st.f, st.frames[i].comp, end-st.frames[i].comp)
	var err error
	if st.dec == nil {
		st.dec, err = newDecoder(sr)
	} else {
		err = st.dec.Reset(sr)
	}
	if err != nil {
		return err
	}
	st.buf = st.buf[:0]
	b := bytesWriter{&st.buf}
	if _, err := io.Copy(b, st.dec); err != nil {
		st.cur = -1
		return fmt.Errorf("debugfiles: staged frame %d: %w", i, err)
	}
	st.cur = i
	return nil
}

type bytesWriter struct{ b *[]byte }

func (w bytesWriter) Write(p []byte) (int, error) { *w.b = append(*w.b, p...); return len(p), nil }

// Discard removes the temp file. Safe after Commit and more than once.
func (st *Staged) Discard() {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.dec != nil {
		st.dec.Close()
		st.dec = nil
	}
	st.buf = nil
	if st.f != nil {
		st.f.Close()
		st.f = nil
	}
	if !st.moved {
		os.Remove(st.path)
	}
}

// --- locks and reference counting ---

func lockBlob(ctx context.Context, tx pgx.Tx, sha string) error {
	b, _ := hex.DecodeString(sha[:8])
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, int32(blobLockNS), int32(binary.BigEndian.Uint32(b)))
	return err
}

// dropBlobIfUnreferenced removes the blob when no row points at it. It holds
// the blob's lock while it checks and removes, so a Put of the same content
// either committed its row before (blob kept) or finds the file gone and
// writes it again.
func (s *Store) dropBlobIfUnreferenced(ctx context.Context, sha string) (removed bool, size int64, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // no-op after commit
	if err := lockBlob(ctx, tx, sha); err != nil {
		return false, 0, err
	}
	var used bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM debug_files WHERE blob_sha256 = $1)`, sha).Scan(&used); err != nil {
		return false, 0, err
	}
	if used {
		return false, 0, tx.Commit(ctx)
	}
	p := s.blobPath(sha)
	if fi, err := os.Stat(p); err == nil {
		size = fi.Size()
	}
	switch err := os.Remove(p); {
	case err == nil:
		removed = true
	case !errors.Is(err, fs.ErrNotExist):
		return false, 0, err
	}
	os.Remove(filepath.Dir(p)) // only if empty
	return removed, size, tx.Commit(ctx)
}

// GCReport is one GC pass.
type GCReport struct {
	DryRun   bool  `json:"dry_run"`
	Blobs    int   `json:"blobs"`         // blob files seen
	Orphans  int   `json:"orphans"`       // unreferenced and older than BlobGrace
	Bytes    int64 `json:"orphan_bytes"`  // their size
	Removed  int   `json:"removed"`       // 0 on a dry run
	TmpFiles int   `json:"tmp_files"`     // stale temp files (removed unless dry run)
	TmpBytes int64 `json:"tmp_bytes"`     //
	Young    int   `json:"young_orphans"` // unreferenced but within BlobGrace
}

// GC removes blobs no row references that are older than BlobGrace, and
// stale temp files: the backstop for a process that died between writing a
// blob and indexing it, or between deleting the last row and the blob, and
// for rows removed by ON DELETE CASCADE (project deletion). The retention job
// runs it.
func (s *Store) GC(ctx context.Context, dryRun bool) (GCReport, error) {
	rep := GCReport{DryRun: dryRun}
	if s.db == nil {
		return rep, errNoDB
	}
	cutoff := s.now().Add(-BlobGrace)
	// Stale temp files first (a crashed Stage / Open).
	_ = filepath.WalkDir(s.tmpPath(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().Before(cutoff) {
			rep.TmpFiles++
			rep.TmpBytes += fi.Size()
			if !dryRun {
				os.Remove(p)
			}
		}
		return nil
	})
	rows, err := s.db.Query(ctx, `SELECT DISTINCT blob_sha256 FROM debug_files WHERE blob_sha256 IS NOT NULL`)
	if err != nil {
		return rep, err
	}
	used := map[string]bool{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			rows.Close()
			return rep, err
		}
		used[sha] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	type orphan struct {
		sha  string
		size int64
	}
	var orphans []orphan
	root := filepath.Join(s.dataDir, "debugfiles", blobDir)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		sha, ok := strings.CutSuffix(d.Name(), ".zst")
		if !ok || !isSHA256Hex(sha) {
			return nil
		}
		rep.Blobs++
		if used[sha] {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if !fi.ModTime().Before(cutoff) {
			rep.Young++
			return nil
		}
		orphans = append(orphans, orphan{sha, fi.Size()})
		return nil
	})
	if err != nil {
		return rep, err
	}
	for _, o := range orphans {
		rep.Orphans++
		rep.Bytes += o.size
		if dryRun {
			continue
		}
		removed, _, err := s.dropBlobIfUnreferenced(ctx, o.sha)
		if err != nil {
			return rep, err
		}
		if removed {
			rep.Removed++
		}
	}
	return rep, nil
}

// CleanTmp removes temp files older than BlobGrace (leftovers of a crash);
// the server calls it once at start.
func (s *Store) CleanTmp() (int, error) {
	files, _, err := PruneStaleFiles(s.tmpPath(), BlobGrace)
	return files, err
}

// BlobExists reports whether the content with this SHA-256 is on disk.
func (s *Store) BlobExists(sha string) bool {
	if !isSHA256Hex(sha) {
		return false
	}
	fi, err := os.Stat(s.blobPath(sha))
	return err == nil && fi.Mode().IsRegular()
}
