package bundle

import (
	"archive/tar"
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/xcc3641/hachi/internal/store/ch"
)

// EventLine is one events row in events.jsonl.zst. Times are Unix ms (the
// column precision); Props is the JSON object as stored.
type EventLine struct {
	EventID      string          `json:"id"`
	TS           int64           `json:"ts"`
	ClientTS     int64           `json:"cts"`
	ReceivedAt   int64           `json:"rts"`
	Name         string          `json:"n"`
	DistinctID   string          `json:"d"`
	SessionID    string          `json:"s,omitempty"`
	Platform     string          `json:"pf,omitempty"`
	OS           string          `json:"os,omitempty"`
	OSVersion    string          `json:"osv,omitempty"`
	AppVersion   string          `json:"av,omitempty"`
	Build        string          `json:"b,omitempty"`
	DeviceModel  string          `json:"dm,omitempty"`
	Locale       string          `json:"l,omitempty"`
	Environment  string          `json:"e,omitempty"`
	Country      string          `json:"c,omitempty"`
	TZOffset     *int            `json:"tz,omitempty"`
	SDK          string          `json:"sdk,omitempty"`
	Props        json.RawMessage `json:"p,omitempty"`
	ImportSource string          `json:"is,omitempty"`
	Variant      string          `json:"v,omitempty"`
}

// Row turns a line into an events row of project.
func (l *EventLine) Row(project int64) ch.EventRow {
	return ch.EventRow{ProjectID: project, EventID: l.EventID,
		TS: time.UnixMilli(l.TS).UTC(), ClientTS: time.UnixMilli(l.ClientTS).UTC(), ReceivedAt: time.UnixMilli(l.ReceivedAt).UTC(),
		Name: l.Name, DistinctID: l.DistinctID, SessionID: l.SessionID,
		Platform: l.Platform, OS: l.OS, OSVersion: l.OSVersion, AppVersion: l.AppVersion, Build: l.Build,
		DeviceModel: l.DeviceModel, Locale: l.Locale, Environment: l.Environment, Country: l.Country,
		TZOffset: l.TZOffset, SDK: l.SDK, Props: string(l.Props), ImportSource: l.ImportSource, Variant: l.Variant}
}

// AliasLine is one Postgres alias in aliases.jsonl.zst.
type AliasLine struct {
	AnonID     string `json:"a"`
	DistinctID string `json:"d"`
	TS         int64  `json:"ts"` // Unix µs (timestamptz precision)
	RecordID   string `json:"r"`
}

// entryWriter writes one zstd JSON-lines entry to a temporary file and
// tracks its size, checksum and rows.
type entryWriter struct {
	f    *os.File
	sum  hash.Hash
	n    countWriter
	buf  *bufio.Writer
	zw   *zstd.Encoder
	enc  *json.Encoder
	rows int64
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

func newEntryWriter(dir string) (*entryWriter, error) {
	f, err := os.CreateTemp(dir, ".bundle-entry-*")
	if err != nil {
		return nil, err
	}
	w := &entryWriter{f: f, sum: sha256.New()}
	w.buf = bufio.NewWriterSize(io.MultiWriter(f, w.sum, &w.n), 1<<20)
	// Two threads: an export runs next to a live instance.
	w.zw, err = zstd.NewWriter(w.buf, zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithEncoderConcurrency(2))
	if err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	w.enc = json.NewEncoder(w.zw)
	w.enc.SetEscapeHTML(false)
	return w, nil
}

func (w *entryWriter) write(v any) error {
	w.rows++
	return w.enc.Encode(v)
}

// finish closes the stream and returns its entry; the temp file stays for
// the tar.
func (w *entryWriter) finish(name string) (Entry, error) {
	if err := w.zw.Close(); err != nil {
		return Entry{}, err
	}
	if err := w.buf.Flush(); err != nil {
		return Entry{}, err
	}
	return Entry{Name: name, Rows: w.rows, Bytes: w.n.n, SHA256: hex.EncodeToString(w.sum.Sum(nil))}, nil
}

func (w *entryWriter) discard() {
	_ = w.f.Close()
	_ = os.Remove(w.f.Name())
}

// writeTar writes the manifest and the two entries to path atomically
// (temp file + rename).
func writeTar(path string, m *Manifest, events, aliases *entryWriter) error {
	dir := filepath.Dir(path)
	out, err := os.CreateTemp(dir, ".bundle-*")
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = out.Close()
			_ = os.Remove(out.Name())
		}
	}()
	tw := tar.NewWriter(out)
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	mb = append(mb, '\n')
	mod := time.Now().UTC()
	if err := tw.WriteHeader(&tar.Header{Name: ManifestName, Mode: 0o644, Size: int64(len(mb)), ModTime: mod, Format: tar.FormatPAX}); err != nil {
		return err
	}
	if _, err := tw.Write(mb); err != nil {
		return err
	}
	for _, e := range []struct {
		w     *entryWriter
		entry Entry
	}{{events, m.Events}, {aliases, m.Aliases}} {
		if _, err := e.w.f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: e.entry.Name, Mode: 0o644, Size: e.entry.Bytes, ModTime: mod, Format: tar.FormatPAX}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, e.w.f); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(out.Name(), 0o600); err != nil {
		return err
	}
	if err := os.Rename(out.Name(), path); err != nil {
		return err
	}
	ok = true
	return nil
}

// File is an opened bundle.
type File struct {
	Path     string
	Size     int64
	Manifest Manifest
}

// Open reads and validates the manifest. Entries are checked (size,
// checksum, rows) as they are read: ReadEvents / ReadAliases fail before
// returning the last row if anything does not match.
func Open(path string) (*File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(f)
	h, err := tr.Next()
	if err != nil {
		return nil, fmt.Errorf("bundle: %s: not a bundle: %w", path, err)
	}
	if h.Name != ManifestName || h.Size > 1<<20 {
		return nil, fmt.Errorf("bundle: %s: first entry is %q, want %s", path, h.Name, ManifestName)
	}
	b := &File{Path: path, Size: st.Size()}
	dec := json.NewDecoder(tr)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b.Manifest); err != nil {
		return nil, fmt.Errorf("bundle: %s: manifest: %w", path, err)
	}
	if err := b.Manifest.Validate(); err != nil {
		return nil, err
	}
	return b, nil
}

// ErrStop ends a ReadEvents / ReadAliases walk early without an error.
var ErrStop = errors.New("bundle: stop")

// ReadEvents calls fn for every event line in file order. The entry's size,
// checksum and row count are checked at the end: a caller that writes as it
// reads must treat an error as "the file is damaged", see Import's two
// passes.
func (b *File) ReadEvents(fn func(*EventLine) error) error {
	return b.read(b.Manifest.Events, func(dec *json.Decoder) error {
		var l EventLine
		if err := dec.Decode(&l); err != nil {
			return err
		}
		return fn(&l)
	})
}

// ReadAliases calls fn for every alias line.
func (b *File) ReadAliases(fn func(*AliasLine) error) error {
	return b.read(b.Manifest.Aliases, func(dec *json.Decoder) error {
		var l AliasLine
		if err := dec.Decode(&l); err != nil {
			return err
		}
		return fn(&l)
	})
}

func (b *File) read(e Entry, line func(*json.Decoder) error) error {
	f, err := os.Open(b.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("bundle: %s: entry %s missing", b.Path, e.Name)
		}
		if err != nil {
			return fmt.Errorf("bundle: %s: %w", b.Path, err)
		}
		if h.Name != e.Name {
			continue
		}
		if h.Size != e.Bytes {
			return fmt.Errorf("bundle: %s: %s is %d bytes, manifest says %d", b.Path, e.Name, h.Size, e.Bytes)
		}
		sum := sha256.New()
		zr, err := zstd.NewReader(io.TeeReader(tr, sum), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		defer zr.Close()
		dec := json.NewDecoder(bufio.NewReaderSize(zr, 1<<20))
		var rows int64
		for dec.More() {
			if err := line(dec); err != nil {
				if errors.Is(err, ErrStop) {
					return nil
				}
				return fmt.Errorf("bundle: %s: %s row %d: %w", b.Path, e.Name, rows+1, err)
			}
			rows++
		}
		// Drain what the decoder did not need so the checksum covers it all.
		if _, err := io.Copy(io.Discard, zr); err != nil {
			return fmt.Errorf("bundle: %s: %s: %w", b.Path, e.Name, err)
		}
		if _, err := io.Copy(sum, tr); err != nil {
			return err
		}
		if got := hex.EncodeToString(sum.Sum(nil)); got != e.SHA256 {
			return fmt.Errorf("bundle: %s: %s checksum %s, manifest says %s (damaged file?)", b.Path, e.Name, got, e.SHA256)
		}
		if rows != e.Rows {
			return fmt.Errorf("bundle: %s: %s has %d rows, manifest says %d", b.Path, e.Name, rows, e.Rows)
		}
		return nil
	}
}
