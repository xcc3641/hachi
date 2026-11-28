package crashlite

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// FileEntry is one file the hachi index points at, relative to the data
// directory (debugfiles/<uuid>/<debug_id>.<kind>, attachments/<uuid>/<id>).
// crashlite's /data has the same layout, so the source path is the same.
type FileEntry struct {
	RelPath string
	Size    int64 // from the index
}

// FileStats is the copy step's outcome.
type FileStats struct {
	Planned     int    `json:"planned"`
	Copied      int    `json:"copied"`
	CopiedBytes int64  `json:"copied_bytes"`
	Skipped     int    `json:"skipped"` // already there with the same size
	Missing     int    `json:"missing"` // not in the source
	Source      string `json:"source"`
	// MissingPaths lists at most 20 missing files.
	MissingPaths []string `json:"missing_paths,omitempty"`
}

func (s *FileStats) missing(rel string) {
	s.Missing++
	if len(s.MissingPaths) < 20 {
		s.MissingPaths = append(s.MissingPaths, rel)
	}
}

func statSize(p string) (int64, bool) {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, false
	}
	return fi.Size(), true
}

// CopyFromDir copies entries from an unpacked crashlite /data directory.
// dryRun only counts.
func CopyFromDir(entries []FileEntry, srcDir, dstDir string, dryRun bool) (FileStats, error) {
	st := FileStats{Planned: len(entries), Source: srcDir}
	for _, e := range entries {
		src := filepath.Join(srcDir, filepath.FromSlash(e.RelPath))
		dst := filepath.Join(dstDir, filepath.FromSlash(e.RelPath))
		ss, sok := statSize(src)
		ds, dok := statSize(dst)
		switch DecideCopy(ss, sok, ds, dok) {
		case ActMissing:
			st.missing(e.RelPath)
		case ActSkip:
			st.Skipped++
		case ActCopy:
			if !dryRun {
				f, err := os.Open(src)
				if err != nil {
					return st, err
				}
				err = writeAtomic(dst, f)
				f.Close()
				if err != nil {
					return st, err
				}
			}
			st.Copied++
			st.CopiedBytes += ss
		}
	}
	return st, nil
}

// CopyFromTar streams the crashlite data backup (crashlite-data-*.tar.gz)
// once and copies the planned members; nothing else is unpacked and nothing
// is held in memory. dryRun reads the archive but writes nothing.
func CopyFromTar(entries []FileEntry, tarPath, dstDir string, dryRun bool) (FileStats, error) {
	return copyFromTar(entries, tarPath, dstDir, dryRun, nil)
}

// tarMember gets the regular members the copy does not want, in the same
// single pass (the symbol import); wants filters them by path.
type tarMember interface {
	wants(rel string) bool
	member(rel string, size int64, r io.Reader) error
}

func copyFromTar(entries []FileEntry, tarPath, dstDir string, dryRun bool, other tarMember) (FileStats, error) {
	st := FileStats{Planned: len(entries), Source: tarPath}
	want := make(map[string]bool, len(entries))
	for _, e := range entries {
		want[e.RelPath] = true
	}
	f, err := os.Open(tarPath)
	if err != nil {
		return st, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return st, fmt.Errorf("%s: %w", tarPath, err)
	}
	tr := tar.NewReader(zr)
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return st, fmt.Errorf("%s: %w", tarPath, err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		rel := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if other != nil && !want[rel] && other.wants(rel) {
			if err := other.member(rel, h.Size, tr); err != nil {
				return st, fmt.Errorf("%s: %w", rel, err)
			}
			continue
		}
		if !want[rel] || seen[rel] {
			continue
		}
		seen[rel] = true
		dst := filepath.Join(dstDir, filepath.FromSlash(rel))
		ds, dok := statSize(dst)
		switch DecideCopy(h.Size, true, ds, dok) {
		case ActSkip:
			st.Skipped++
		case ActCopy:
			if !dryRun {
				if err := writeAtomic(dst, io.LimitReader(tr, h.Size)); err != nil {
					return st, err
				}
			}
			st.Copied++
			st.CopiedBytes += h.Size
		}
	}
	for _, e := range entries {
		if !seen[e.RelPath] {
			st.missing(e.RelPath)
		}
	}
	return st, nil
}

// writeAtomic writes r to dst through a temp file + fsync + rename, so a
// killed copy never leaves a file with the final name (the next run sees it
// missing and copies again).
func writeAtomic(dst string, r io.Reader) (err error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".import-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = io.Copy(tmp, r); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// countOnDisk reports how many entries exist under dir with the indexed size.
func countOnDisk(entries []FileEntry, dir string) (present, wrongSize int) {
	for _, e := range entries {
		s, ok := statSize(filepath.Join(dir, filepath.FromSlash(e.RelPath)))
		switch {
		case !ok:
		case s == e.Size:
			present++
		default:
			wrongSize++
		}
	}
	return present, wrongSize
}
