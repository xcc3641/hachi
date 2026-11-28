package debugfiles

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// A subset of a symbol store, for moving only part of it (the crashlite
// import's 7-day scope, the deployment runbook stage 6): what recent events
// reference, plus each project's latest upload batches whole, so the versions
// in the field keep symbolicating their next crashes.

// SymbolRef is one (project, debug id) an event references.
type SymbolRef struct {
	ProjectID int64
	DebugID   string
}

// normID compares debug ids the way the store keys them (NormalizeDebugID);
// an id that does not normalize is compared lower-cased.
func normID(id string) string {
	if n, err := NormalizeDebugID(id); err == nil {
		return n
	}
	return strings.ToLower(strings.TrimSpace(id))
}

// SelectSubset returns, in input order, the rows whose (project, debug id)
// is referenced (every kind of that id: a Dart ELF and its obfuscation map go
// together) plus every row of each project's `batches` newest upload batches
// (ProtectedSince, the retention job's batching). Only ProjectID, DebugID,
// Kind and CreatedAt are read. batches 0 = referenced rows only.
func SelectSubset(rows []Info, referenced map[SymbolRef]bool, batches int) []Info {
	refs := make(map[SymbolRef]bool, len(referenced))
	for r, ok := range referenced {
		if ok {
			refs[SymbolRef{r.ProjectID, normID(r.DebugID)}] = true
		}
	}
	protected := ProtectedSince(rows, Policy{KeepLatest: batches})
	var out []Info
	for _, r := range rows {
		since, inBatch := protected[r.ProjectID]
		if refs[SymbolRef{r.ProjectID, normID(r.DebugID)}] || (inBatch && !r.CreatedAt.Before(since)) {
			out = append(out, r)
		}
	}
	return out
}

// PlanFile input for PlanFiles: a file under root and its kind.
type PlanInput struct {
	Rel  string // slash-separated, relative to root
	Kind Kind
}

// PlanFiles plans the given files under root like PlanDir (Classify, then
// compress to nowhere) and also measures them gzip'd (what a tar.gz of the
// kept files roughly weighs). kept are the inputs Classify keeps, in input
// order, duplicates included (each key needs its own file). A missing or
// unreadable file goes to Plan.Errors.
func PlanFiles(root string, in []PlanInput, f Filter, progress func(done int, rel string)) (p *Plan, kept []string, gzipBytes int64) {
	p = &Plan{}
	for i, e := range in {
		ok, gz, err := planOne(p, filepath.Join(root, filepath.FromSlash(e.Rel)), e.Rel, e.Kind, f)
		switch {
		case err != nil:
			p.Errors = append(p.Errors, fmt.Sprintf("%s: %v", e.Rel, err))
		case ok:
			kept = append(kept, e.Rel)
			gzipBytes += gz
		}
		if progress != nil {
			progress(i+1, e.Rel)
		}
	}
	return p.Finish(), kept, gzipBytes
}

func planOne(p *Plan, path, rel string, kind Kind, f Filter) (keep bool, gz int64, err error) {
	fh, err := os.Open(path)
	if err != nil {
		return false, 0, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return false, 0, err
	}
	if v := Classify("", kind, fh, f); !v.Keep {
		id := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
		p.AddIgnored(PlanFile{Path: rel, DebugID: id, Kind: string(kind), Bytes: fi.Size(), Reason: v.Reason, SONAME: v.SONAME, DWARFBytes: v.DWARFBytes})
		return false, 0, nil
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return false, 0, err
	}
	cw := &countWriter{w: io.Discard}
	zw := gzip.NewWriter(cw)
	d, err := Compress(io.TeeReader(fh, zw))
	if err != nil {
		return false, 0, err
	}
	if err := zw.Close(); err != nil {
		return false, 0, err
	}
	p.AddKept(kind, d, false)
	return true, cw.n, nil
}
