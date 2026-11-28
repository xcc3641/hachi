package jobs

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

// ManifestName lists every file of the events directory for lake-side checks.
// It does not match the lake's *.parquet glob.
const ManifestName = "_manifest.json"

// Manifest is <dir>/_manifest.json.
type Manifest struct {
	UpdatedMs int64                 `json:"updated_ms"`
	Files     map[string]FileResult `json:"files"` // by file name
}

// ReadManifest reads dir's manifest; a missing file is an empty manifest.
func ReadManifest(dir string) (Manifest, error) {
	m := Manifest{Files: map[string]FileResult{}}
	b, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{Files: map[string]FileResult{}}, nil // rebuilt from this run on
	}
	if m.Files == nil {
		m.Files = map[string]FileResult{}
	}
	return m, nil
}

// updateManifest merges results into dir's manifest and replaces it
// atomically. Entries whose file no longer exists are dropped.
func updateManifest(dir string, results []FileResult, now time.Time) error {
	m, err := ReadManifest(dir)
	if err != nil {
		return err
	}
	for _, r := range results {
		e := r
		e.File = filepath.Base(r.File)
		m.Files[e.File] = e
	}
	for name := range m.Files {
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			delete(m.Files, name)
		}
	}
	m.UpdatedMs = now.UnixMilli()
	_, err = writeAtomic(dir, ManifestName, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(m) // map keys are encoded in sorted order
	})
	return err
}
