package debugfiles

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Plan sums what storing a set of debug files would take after filtering,
// compression and dedup: `hachi admin debugfile plan` over a crashlite
// debugfiles/ directory and the crashlite import's dry run.

// Plan decisions besides the Classify reasons.
const (
	PlanKeep      = "keep"
	PlanDuplicate = "duplicate" // kept, but the same content is already stored
)

// PlanGroup is one (kind, decision) cell.
type PlanGroup struct {
	Kind        string `json:"kind"`
	Decision    string `json:"decision"` // PlanKeep, PlanDuplicate, IgnoredName, NotDartELF, TooLarge
	Files       int    `json:"files"`
	Bytes       int64  `json:"bytes"`        // original
	StoredBytes int64  `json:"stored_bytes"` // what lands on disk (0 unless keep)
}

// PlanFile names an ignored file.
type PlanFile struct {
	Path       string `json:"path,omitempty"` // relative, when known
	DebugID    string `json:"debug_id,omitempty"`
	Kind       string `json:"kind"`
	Bytes      int64  `json:"bytes"`
	Reason     string `json:"reason"`
	SONAME     string `json:"soname,omitempty"`
	DWARFBytes int64  `json:"dwarf_bytes,omitempty"`
}

// Plan is the summary. Add files with AddKept / AddIgnored, then Finish.
type Plan struct {
	Files          int         `json:"files"`
	Bytes          int64       `json:"bytes"` // everything, as it is now
	Groups         []PlanGroup `json:"groups"`
	KeptFiles      int         `json:"kept_files"` // unique contents stored
	KeptBytes      int64       `json:"kept_bytes"`
	StoredBytes    int64       `json:"stored_bytes"` // = predicted total on disk
	DuplicateFiles int         `json:"duplicate_files"`
	DuplicateBytes int64       `json:"duplicate_bytes"` // original bytes dedup saves
	IgnoredFiles   int         `json:"ignored_files"`
	IgnoredBytes   int64       `json:"ignored_bytes"`
	Ignored        []PlanFile  `json:"ignored"`
	Errors         []string    `json:"errors,omitempty"`

	groups map[[2]string]*PlanGroup
	seen   map[string]bool
}

func (p *Plan) group(kind Kind, decision string) *PlanGroup {
	if p.groups == nil {
		p.groups = map[[2]string]*PlanGroup{}
	}
	k := [2]string{string(kind), decision}
	g := p.groups[k]
	if g == nil {
		g = &PlanGroup{Kind: string(kind), Decision: decision}
		p.groups[k] = g
	}
	return g
}

// Seen reports whether a content (SHA-256) was already added as kept.
func (p *Plan) Seen(sha string) bool { return p.seen[sha] }

// AddKept adds a file that is kept; dup = its content is stored already
// (earlier in this plan, or an existing blob).
func (p *Plan) AddKept(kind Kind, d Digest, dup bool) {
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	dup = dup || p.seen[d.SHA256]
	p.seen[d.SHA256] = true
	p.Files++
	p.Bytes += d.Size
	if dup {
		g := p.group(kind, PlanDuplicate)
		g.Files++
		g.Bytes += d.Size
		p.DuplicateFiles++
		p.DuplicateBytes += d.Size
		return
	}
	g := p.group(kind, PlanKeep)
	g.Files++
	g.Bytes += d.Size
	g.StoredBytes += d.StoredSize
	p.KeptFiles++
	p.KeptBytes += d.Size
	p.StoredBytes += d.StoredSize
}

// AddIgnored adds a file Classify drops.
func (p *Plan) AddIgnored(f PlanFile) {
	g := p.group(Kind(f.Kind), f.Reason)
	g.Files++
	g.Bytes += f.Bytes
	p.Files++
	p.Bytes += f.Bytes
	p.IgnoredFiles++
	p.IgnoredBytes += f.Bytes
	p.Ignored = append(p.Ignored, f)
}

// Finish sorts the groups and the ignored list (largest first).
func (p *Plan) Finish() *Plan {
	p.Groups = p.Groups[:0]
	for _, g := range p.groups {
		p.Groups = append(p.Groups, *g)
	}
	order := map[string]int{PlanKeep: 0, PlanDuplicate: 1, IgnoredName: 2, NotDartELF: 3, TooLarge: 4}
	sort.Slice(p.Groups, func(i, j int) bool {
		a, b := p.Groups[i], p.Groups[j]
		if a.Decision != b.Decision {
			return order[a.Decision] < order[b.Decision]
		}
		return a.Kind < b.Kind
	})
	sort.SliceStable(p.Ignored, func(i, j int) bool { return p.Ignored[i].Bytes > p.Ignored[j].Bytes })
	if p.Ignored == nil {
		p.Ignored = []PlanFile{}
	}
	return p
}

// PlanDir plans a crashlite-layout directory (<project>/<debug_id>.<kind>),
// read-only: each file is classified, kept ones are compressed to nowhere to
// measure them. progress (may be nil) is called after each file.
func PlanDir(dir string, f Filter, progress func(done int, path string)) (*Plan, error) {
	p := &Plan{}
	done := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		ext := strings.TrimPrefix(filepath.Ext(path), ".")
		kind := Kind(ext)
		if !kind.Valid() {
			p.Errors = append(p.Errors, "skipped (unknown kind): "+rel)
			return nil
		}
		if err := planFile(p, path, filepath.ToSlash(rel), kind, f); err != nil {
			p.Errors = append(p.Errors, fmt.Sprintf("%s: %v", rel, err))
		}
		done++
		if progress != nil {
			progress(done, rel)
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return p.Finish(), err
	}
	return p.Finish(), err
}

func planFile(p *Plan, path, rel string, kind Kind, f Filter) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return err
	}
	if v := Classify("", kind, fh, f); !v.Keep {
		id := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
		p.AddIgnored(PlanFile{Path: rel, DebugID: id, Kind: string(kind), Bytes: fi.Size(), Reason: v.Reason, SONAME: v.SONAME, DWARFBytes: v.DWARFBytes})
		return nil
	}
	if _, err := fh.Seek(0, 0); err != nil {
		return err
	}
	d, err := Compress(fh)
	if err != nil {
		return err
	}
	p.AddKept(kind, d, false)
	return nil
}
