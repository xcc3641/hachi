package crashlite

import (
	"context"
	"path/filepath"
	"sort"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/store/pg"
)

// Under a --since scope only part of crashlite's symbols move: the ones the
// in-scope events reference, plus each project's latest upload batches whole
// (debugfiles.SelectSubset). Without the batches, the versions in the field
// could not symbolicate their next crashes in hachi.

// DefaultSymbolBatches is how many upload batches per project the subset
// keeps whole.
const DefaultSymbolBatches = 3

// SubsetStats explains a symbol subset.
type SubsetStats struct {
	Since       time.Time `json:"since"`
	Batches     int       `json:"batches"`
	Events      int       `json:"events"`       // in-scope events read
	Referenced  int       `json:"referenced"`   // distinct (project, debug id) they reference
	Index       int       `json:"index"`        // crashlite symbol rows
	Selected    int       `json:"selected"`     // rows in the subset
	ByReference int       `json:"by_reference"` // of which referenced by an event
	// SelectedBytes is crashlite's size of the selected rows (before Classify).
	SelectedBytes int64 `json:"selected_bytes"`
}

// SymbolSubset reads legacy_crashlite and returns the symbol rows to move for
// a scope starting at since: rel path (debugfiles/<project uuid>/<debug
// id>.<kind>, crashlite's /data layout) → kind.
func SymbolSubset(ctx context.Context, q pg.Querier, since time.Time, batches int) (map[string]debugfiles.Kind, SubsetStats, error) {
	st := SubsetStats{Since: since, Batches: batches}
	ids := map[string]int64{} // crashlite project uuid → synthetic id for SelectSubset
	pid := func(uuid string) int64 {
		if id, ok := ids[uuid]; ok {
			return id
		}
		ids[uuid] = int64(len(ids) + 1)
		return ids[uuid]
	}
	rows, err := q.Query(ctx, `SELECT project_id::text, debug_id, kind, size, created_at FROM legacy_crashlite.crashlite_debug_files
		ORDER BY project_id, created_at, debug_id, kind`)
	if err != nil {
		return nil, st, err
	}
	type key struct {
		project int64
		id      string
		kind    debugfiles.Kind
	}
	type meta struct {
		rel  string
		size int64
	}
	var index []debugfiles.Info
	metas := map[key]meta{}
	for rows.Next() {
		var project, kind string
		var r debugfiles.Info
		var size int64
		if err := rows.Scan(&project, &r.DebugID, &kind, &size, &r.CreatedAt); err != nil {
			rows.Close()
			return nil, st, err
		}
		r.ProjectID, r.Kind = pid(project), debugfiles.Kind(kind)
		index = append(index, r)
		metas[key{r.ProjectID, r.DebugID, r.Kind}] = meta{"debugfiles/" + project + "/" + r.DebugID + "." + kind, size}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, st, err
	}
	st.Index = len(index)
	refs := map[debugfiles.SymbolRef]bool{}
	err = legacyEvents(ctx, q, since, time.Time{}, func(page []legacyEvent) error {
		for _, e := range page {
			st.Events++
			ev, err := sentryevent.Parse(e.Payload)
			if err != nil {
				continue
			}
			for _, id := range referencedIDs(ev) {
				refs[debugfiles.SymbolRef{ProjectID: pid(e.Project), DebugID: id}] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, st, err
	}
	st.Referenced = len(refs)
	out := map[string]debugfiles.Kind{}
	for _, r := range debugfiles.SelectSubset(index, refs, batches) {
		m := metas[key{r.ProjectID, r.DebugID, r.Kind}]
		out[m.rel] = r.Kind
		st.Selected++
		st.SelectedBytes += m.size
		if id, err := debugfiles.NormalizeDebugID(r.DebugID); err == nil && refs[debugfiles.SymbolRef{ProjectID: r.ProjectID, DebugID: id}] {
			st.ByReference++
		}
	}
	return out, st, nil
}

// referencedIDs are the debug ids an event's symbolication looks up:
// debug_meta.images[].debug_id and .uuid (ProGuard), normalized the way the
// store keys them.
func referencedIDs(ev *sentryevent.Event) []string {
	var out []string
	for _, img := range ev.Images() {
		if img == nil {
			continue
		}
		for _, raw := range []string{img.DebugID, img.UUID} {
			if id, err := debugfiles.NormalizeDebugID(raw); err == nil {
				out = append(out, id)
			}
		}
	}
	return out
}

// TransferPlan is what to pack on the Mac for a --since import
// (the deployment runbook stage 6): the symbol subset after Classify plus
// the in-scope attachments, as paths relative to crashlite's /data (feed
// Files to `tar -T`).
type TransferPlan struct {
	Subset             SubsetStats      `json:"subset"`
	Symbols            *debugfiles.Plan `json:"symbols"`
	SymbolFiles        int              `json:"symbol_files"`      // kept, duplicates included
	SymbolGzipBytes    int64            `json:"symbol_gzip_bytes"` // kept files gzip'd one by one
	Attachments        int              `json:"attachments"`
	AttachmentBytes    int64            `json:"attachment_bytes"`
	MissingAttachments []string         `json:"missing_attachments,omitempty"`
	Files              []string         `json:"files"`
}

// PlanTransfer plans the transfer for a scope starting at since. root is
// crashlite's /data (with debugfiles/ and attachments/); every file is read
// once, nothing is written.
func PlanTransfer(ctx context.Context, q pg.Querier, root string, since time.Time, batches int, f debugfiles.Filter,
	progress func(done int, rel string)) (TransferPlan, error) {
	var tp TransferPlan
	subset, st, err := SymbolSubset(ctx, q, since, batches)
	tp.Subset = st
	if err != nil {
		return tp, err
	}
	in := make([]debugfiles.PlanInput, 0, len(subset))
	for rel, k := range subset {
		in = append(in, debugfiles.PlanInput{Rel: rel, Kind: k})
	}
	sort.Slice(in, func(i, j int) bool { return in[i].Rel < in[j].Rel })
	plan, kept, gz := debugfiles.PlanFiles(root, in, f, progress)
	tp.Symbols, tp.SymbolFiles, tp.SymbolGzipBytes = plan, len(kept), gz
	tp.Files = append(tp.Files, kept...)
	rows, err := q.Query(ctx, `SELECT 'attachments/' || project_id || '/' || id FROM legacy_crashlite.crashlite_attachments
		WHERE created_at >= $1 ORDER BY 1`, since)
	if err != nil {
		return tp, err
	}
	var att []string
	for rows.Next() {
		var rel string
		if err := rows.Scan(&rel); err != nil {
			rows.Close()
			return tp, err
		}
		att = append(att, rel)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return tp, err
	}
	for _, rel := range att {
		size, ok := statSize(filepath.Join(root, filepath.FromSlash(rel)))
		if !ok {
			tp.MissingAttachments = append(tp.MissingAttachments, rel)
			continue
		}
		tp.Attachments++
		tp.AttachmentBytes += size
		tp.Files = append(tp.Files, rel)
	}
	return tp, nil
}

// subsetIndex keeps the symIndex rows a subset selects.
func subsetIndex(rows map[string]symRow, subset map[string]debugfiles.Kind) map[string]symRow {
	out := make(map[string]symRow, len(subset))
	for rel, r := range rows {
		if _, ok := subset[rel]; ok {
			out[rel] = r
		}
	}
	return out
}
