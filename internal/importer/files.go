package importer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/parquet-go/parquet-go"
)

// File is one lake day file.
type File struct {
	Path string
	Name string // raw_YYYY-MM-DD.parquet
	Day  string // YYYY-MM-DD (Tokyo day, the lake's partition key)
}

var fileRE = regexp.MustCompile(`^raw_(\d{4}-\d{2}-\d{2})\.parquet$`)

// ListFiles returns dir's raw_YYYY-MM-DD.parquet files with from <= day <= to
// ("" = unbounded), oldest first. Other files (temporaries, manifests) are ignored.
func ListFiles(dir, from, to string) ([]File, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("importer: %w", err)
	}
	var out []File
	for _, e := range ents {
		m := fileRE.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() {
			continue
		}
		day := m[1]
		if (from != "" && day < from) || (to != "" && day > to) {
			continue
		}
		out = append(out, File{Path: filepath.Join(dir, e.Name()), Name: e.Name(), Day: day})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}

// fileSum is the checksum and size that decide whether a file changed.
func fileSum(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// readChunk is how many rows are decoded at a time; memory per file stays
// at one chunk plus the current insert batch.
const readChunk = 1024

// scanFile streams every row of a lake file through fn. It returns the
// file's row count from the Parquet footer and the rows actually read.
func scanFile(path string, fn func(RawRow) error) (footer, read int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	pf, err := parquet.OpenFile(f, st.Size())
	if err != nil {
		return 0, 0, fmt.Errorf("importer: %s: %w", filepath.Base(path), err)
	}
	r := parquet.NewGenericReader[RawRow](pf)
	defer r.Close()
	footer = pf.NumRows()
	buf := make([]RawRow, readChunk)
	for {
		n, rerr := r.Read(buf)
		for i := 0; i < n; i++ {
			if err := fn(buf[i]); err != nil {
				return footer, read, err
			}
			read++
			buf[i] = RawRow{}
		}
		if errors.Is(rerr, io.EOF) {
			return footer, read, nil
		}
		if rerr != nil {
			return footer, read, fmt.Errorf("importer: %s: %w", filepath.Base(path), rerr)
		}
	}
}

// footerRows reads only the Parquet footer's row count.
func footerRows(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	pf, err := parquet.OpenFile(f, st.Size(), parquet.SkipPageIndex(true), parquet.SkipBloomFilters(true))
	if err != nil {
		return 0, err
	}
	return pf.NumRows(), nil
}
