package crashlite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

// Symbols are not copied as files any more: every crashlite symbol file goes
// through debugfiles.Store.Put like an upload (Classify drops the engine
// libraries and oversized DWARF; the rest is compressed and deduplicated),
// so the index rows are the store's own and never point at a missing file.
// crashlite's created_at / last_used_at come along (retention reads them).

// symRow is one crashlite debug_files row mapped to its hachi project.
type symRow struct {
	project  debugfiles.Project
	debugID  string
	kind     debugfiles.Kind
	size     int64
	sha1     string
	created  time.Time
	lastUsed *time.Time
}

// SymbolReport is the symbol step.
type SymbolReport struct {
	// NotImported: no --data-tar / --data-dir, so no symbol was imported
	// (and no index row written).
	NotImported bool   `json:"not_imported"`
	Source      string `json:"source,omitempty"`
	Index       int    `json:"index"`    // crashlite rows with a hachi project
	Stored      int    `json:"stored"`   // Put (or would be, dry run)
	Existing    int    `json:"existing"` // already stored with the same SHA-1 (re-run)
	Ignored     int    `json:"ignored"`  // Classify dropped it
	Missing     int    `json:"missing"`  // in the index, not in the source
	// ChecksumMismatch: the source file's SHA-1 differs from crashlite's index.
	ChecksumMismatch int              `json:"checksum_mismatch"`
	MissingPaths     []string         `json:"missing_paths,omitempty"` // at most 20
	Plan             *debugfiles.Plan `json:"plan,omitempty"`
	// Subset: only these rows were looked for (--since); Index counts them.
	Subset *SubsetStats `json:"subset,omitempty"`
}

func symIndex(ctx context.Context, tx pgx.Tx) (map[string]symRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT 'debugfiles/' || d.project_id || '/' || d.debug_id || '.' || d.kind,
		       p.id, p.sentry_project, d.debug_id, d.kind, d.size, d.sha1, d.created_at, d.last_used_at
		FROM legacy_crashlite.crashlite_debug_files d
		JOIN projects p ON p.sentry_project = d.project_id::text`)
	if err != nil {
		return nil, err
	}
	out := map[string]symRow{}
	for rows.Next() {
		var rel, kind string
		var r symRow
		if err := rows.Scan(&rel, &r.project.ID, &r.project.SentryProject, &r.debugID, &kind, &r.size, &r.sha1, &r.created, &r.lastUsed); err != nil {
			rows.Close()
			return nil, err
		}
		r.kind = debugfiles.Kind(kind)
		out[rel] = r
	}
	rows.Close()
	return out, rows.Err()
}

type symImporter struct {
	ctx    context.Context
	store  *debugfiles.Store
	filter debugfiles.Filter
	dryRun bool
	rows   map[string]symRow
	seen   map[string]bool
	rep    *SymbolReport
}

func newSymImporter(ctx context.Context, dataDir string, db debugfiles.DB, f debugfiles.Filter, dryRun bool, rows map[string]symRow, source string) *symImporter {
	return &symImporter{
		ctx: ctx, store: debugfiles.New(dataDir, db), filter: f, dryRun: dryRun, rows: rows, seen: map[string]bool{},
		rep: &SymbolReport{Source: source, Index: len(rows), Plan: &debugfiles.Plan{}},
	}
}

// wants reports whether rel is an indexed symbol file not handled yet.
func (si *symImporter) wants(rel string) bool {
	_, ok := si.rows[rel]
	return ok && !si.seen[rel]
}

// existing: the same content is already stored for the key (re-run).
func (si *symImporter) existing(ctx context.Context, r symRow) bool {
	info, err := si.store.Get(ctx, r.project.ID, r.debugID, r.kind)
	return err == nil && info.Codec == debugfiles.CodecZstd && info.Checksum == r.sha1
}

func (si *symImporter) ignore(r symRow, rel string, size int64, v debugfiles.Verdict) {
	si.rep.Ignored++
	si.rep.Plan.AddIgnored(debugfiles.PlanFile{Path: rel, DebugID: r.debugID, Kind: string(r.kind), Bytes: size,
		Reason: v.Reason, SONAME: v.SONAME, DWARFBytes: v.DWARFBytes})
}

func (si *symImporter) opts(r symRow) debugfiles.PutOptions {
	return debugfiles.PutOptions{CreatedAt: r.created, LastUsedAt: r.lastUsed}
}

func (si *symImporter) kept(r symRow, d debugfiles.Digest) {
	if d.SHA1 != r.sha1 {
		si.rep.ChecksumMismatch++
	}
	si.rep.Plan.AddKept(r.kind, d, si.store.BlobExists(d.SHA256))
	si.rep.Stored++
}

// fromFile imports an unpacked file (random access: classified before it is
// read through).
func (si *symImporter) fromFile(ctx context.Context, rel, path string) error {
	r := si.rows[rel]
	si.seen[rel] = true
	if si.existing(ctx, r) {
		si.rep.Existing++
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if v := debugfiles.Classify("", r.kind, f, si.filter); !v.Keep {
		si.ignore(r, rel, fi.Size(), v)
		return nil
	}
	if si.dryRun {
		d, err := debugfiles.Compress(f)
		if err != nil {
			return err
		}
		si.kept(r, d)
		return nil
	}
	st, err := si.store.Stage(f)
	if err != nil {
		return err
	}
	si.kept(r, st.Digest)
	_, err = si.store.Commit(ctx, st, r.project, r.debugID, r.kind, si.opts(r))
	return err
}

func (si *symImporter) member(rel string, size int64, r io.Reader) error {
	return si.fromStream(si.ctx, rel, size, r)
}

// fromStream imports a tar member: it is compressed into a staged temp file
// once, classified through the staged copy's random access, then committed
// or dropped. Memory stays at one zstd frame.
func (si *symImporter) fromStream(ctx context.Context, rel string, size int64, src io.Reader) error {
	r := si.rows[rel]
	si.seen[rel] = true
	if si.existing(ctx, r) {
		si.rep.Existing++
		return nil
	}
	st, err := si.store.Stage(io.LimitReader(src, size))
	if err != nil {
		return err
	}
	defer st.Discard()
	if v := debugfiles.Classify("", r.kind, st, si.filter); !v.Keep {
		si.ignore(r, rel, st.Size, v)
		return nil
	}
	si.kept(r, st.Digest)
	if si.dryRun {
		return nil
	}
	_, err = si.store.Commit(ctx, st, r.project, r.debugID, r.kind, si.opts(r))
	return err
}

// finish counts what the source did not have.
func (si *symImporter) finish() *SymbolReport {
	for rel := range si.rows {
		if !si.seen[rel] {
			si.rep.Missing++
			if len(si.rep.MissingPaths) < 20 {
				si.rep.MissingPaths = append(si.rep.MissingPaths, rel)
			}
		}
	}
	si.rep.Plan.Finish()
	return si.rep
}

// importSymbolsFromDir walks <srcDir>/debugfiles/ for the indexed files.
func (si *symImporter) importSymbolsFromDir(ctx context.Context, srcDir string) error {
	rels := make([]string, 0, len(si.rows))
	for rel := range si.rows {
		rels = append(rels, rel)
	}
	sort.Strings(rels) // deterministic: the first of equal contents is the one stored
	for _, rel := range rels {
		path := filepath.Join(srcDir, filepath.FromSlash(rel))
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := si.fromFile(ctx, rel, path); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
	}
	return nil
}
