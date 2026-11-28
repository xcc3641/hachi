// Ported from crashlite internal/debugfiles/retention.go @7ce0ebf (author: Hugo).

package debugfiles

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Policy decides which debug files retention deletes. A file is deleted only
// when BOTH hold:
//
//   - it was uploaded more than UnusedDays ago and was not used for
//     symbolication within UnusedDays, and
//   - it is not part of one of its project's KeepLatest most recent upload
//     batches.
//
// An upload batch is what one release uploads: every file of a project whose
// upload time is within BatchGap of the previous one. Protecting whole
// batches keeps a release's symbols together (one iOS build alone uploads
// about 60 dSYMs, each with its own debug id), so an old version that has not
// crashed for months can still be symbolicated as long as it is one of the
// latest KeepLatest releases.
type Policy struct {
	UnusedDays int           // 0 disables retention
	KeepLatest int           // upload batches (≈ releases) kept whole per project
	BatchGap   time.Duration // uploads closer than this are one batch; 0 = DefaultBatchGap
}

// DefaultBatchGap groups the iOS and Android uploads of one release day, and
// repeated builds of the same afternoon, into one batch.
const DefaultBatchGap = 6 * time.Hour

// DefaultPolicy: 90 days unused, keep each project's 10 newest upload batches
// whole. Files never used age from their
// upload.
var DefaultPolicy = Policy{UnusedDays: 90, KeepLatest: 10}

// Environment variables overriding DefaultPolicy for every project without
// its own retention_debug_* setting.
const (
	EnvUnusedDays = "HACHI_DEBUGFILES_UNUSED_DAYS"
	EnvKeepLatest = "HACHI_DEBUGFILES_KEEP_LATEST" // upload batches
)

// PolicyFromEnv is DefaultPolicy with the environment's overrides
// (non-negative integers; anything else is ignored).
func PolicyFromEnv(getenv func(string) string) Policy {
	p := DefaultPolicy
	for _, v := range []struct {
		key string
		dst *int
	}{{EnvUnusedDays, &p.UnusedDays}, {EnvKeepLatest, &p.KeepLatest}} {
		if n, err := strconv.Atoi(strings.TrimSpace(getenv(v.key))); err == nil && n >= 0 {
			*v.dst = n
		}
	}
	return p
}

func (p Policy) cutoff(now time.Time) time.Time { return now.AddDate(0, 0, -p.UnusedDays) }

func (p Policy) batchGap() time.Duration {
	if p.BatchGap > 0 {
		return p.BatchGap
	}
	return DefaultBatchGap
}

// ProtectedSince returns, per project, the start of its KeepLatest-th newest
// upload batch: every file uploaded at or after that time belongs to a
// protected batch. A project with at most KeepLatest batches maps to the zero
// time (everything protected); with KeepLatest == 0 no project is in the map.
func ProtectedSince(files []Info, p Policy) map[int64]time.Time {
	out := map[int64]time.Time{}
	if p.KeepLatest <= 0 {
		return out
	}
	uploads := map[int64][]time.Time{}
	for _, f := range files {
		uploads[f.ProjectID] = append(uploads[f.ProjectID], f.CreatedAt)
	}
	gap := p.batchGap()
	for project, ts := range uploads {
		sort.Slice(ts, func(i, j int) bool { return ts[i].After(ts[j]) }) // newest first
		batches, start := 1, ts[0]
		whole := true
		for i := 1; i < len(ts); i++ {
			if ts[i-1].Sub(ts[i]) > gap { // ts[i] opens an older batch
				if batches == p.KeepLatest {
					whole = false
					break
				}
				batches++
			}
			start = ts[i]
		}
		if whole {
			start = time.Time{}
		}
		out[project] = start
	}
	return out
}

// Expired returns the files p deletes at now, in input order. It is pure:
// the retention job (M3-9) and dry runs share it with Purge.
func Expired(files []Info, p Policy, now time.Time) []Info {
	if p.UnusedDays <= 0 {
		return nil
	}
	cutoff := p.cutoff(now)
	protected := ProtectedSince(files, p)

	var out []Info
	for _, f := range files {
		if !f.CreatedAt.Before(cutoff) {
			continue
		}
		if f.LastUsedAt != nil && !f.LastUsedAt.Before(cutoff) {
			continue
		}
		if since, ok := protected[f.ProjectID]; ok && !f.CreatedAt.Before(since) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// PurgeReport reports one retention pass.
type PurgeReport struct {
	DryRun     bool
	Candidates []Info // what Expired selected
	Files      int    // deleted (0 on a dry run)
	Bytes      int64
	Skipped    int // re-uploaded or used while the pass ran
}

// Purge deletes what Expired selects. With dryRun it only reports. Each row
// is deleted re-checked against the cutoff, so a re-upload or a use racing
// the purge keeps its row; its blob goes when no other row references it.
func (s *Store) Purge(ctx context.Context, p Policy, dryRun bool) (PurgeReport, error) {
	rep := PurgeReport{DryRun: dryRun}
	if s.db == nil {
		return rep, errNoDB
	}
	if p.UnusedDays <= 0 {
		return rep, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+infoCols+` FROM debug_files`)
	if err != nil {
		return rep, err
	}
	all, err := collect(rows)
	if err != nil {
		return rep, err
	}
	now := s.now()
	rep.Candidates = Expired(all, p, now)
	if dryRun {
		return rep, nil
	}
	cutoff := p.cutoff(now)
	for _, v := range rep.Candidates {
		info, err := s.deleteRow(ctx, v.ProjectID, v.DebugID, v.Kind, cutoff)
		if errors.Is(err, ErrNotFound) {
			rep.Skipped++ // re-uploaded or used during this pass
			continue
		}
		if err != nil {
			return rep, err
		}
		rep.Files++
		rep.Bytes += info.Size
	}
	return rep, nil
}

// PruneStaleFiles removes regular files under dir (recursively) not modified
// within maxAge. The upload API (M3-2) stages sentry-cli chunks there; without
// this the last upload's chunks would stay forever.
func PruneStaleFiles(dir string, maxAge time.Duration) (files int, bytes int64, err error) {
	cutoff := time.Now().Add(-maxAge)
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			return nil
		}
		if err := os.Remove(path); err == nil {
			files++
			bytes += info.Size()
		}
		return nil
	})
	return files, bytes, err
}
