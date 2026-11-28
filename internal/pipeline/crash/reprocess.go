package crash

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/sentryevent"
)

// ReprocessOptions selects the events `hachi admin reprocess` runs again.
type ReprocessOptions struct {
	ProjectID int64     // 0 = every project
	IssueID   int64     // 0 = every issue
	Since     time.Time // events with ts >= Since; zero = all
	// All also takes events whose symbolication is ok or not applicable
	// (default: only missing / partial, the ones a late debug file helps).
	All       bool
	DryRun    bool
	BatchSize int // default 200
}

// ReprocessReport says what a pass did (or would do, on a dry run).
type ReprocessReport struct {
	DryRun        bool                  `json:"dry_run"`
	Scanned       int                   `json:"scanned"`
	Changed       int                   `json:"changed"`        // events whose payload, state or fingerprint changed
	Symbolicated  int                   `json:"symbolicated"`   // of those, now fully symbolicated (ok)
	Fingerprints  int                   `json:"fingerprints"`   // new fingerprints added to the event's issue
	Errors        int                   `json:"errors"`         // payloads that no longer parse
	Conflicts     []FingerprintConflict `json:"conflicts"`      // merge candidates, not merged
	Titles        []TitleChange         `json:"titles"`         // issue titles refreshed
	TouchedIssues int                   `json:"touched_issues"` // issues with at least one changed event
}

// FingerprintConflict: an event's new fingerprint already belongs to another
// issue — the two issues are probably the same crash (e.g. one build was
// grouped before its symbols arrived, another after). v1 does not merge;
// the event stays in its issue and keeps its old fingerprint column.
type FingerprintConflict struct {
	ProjectID    int64  `json:"project_id"`
	EventID      string `json:"event_id"`
	IssueID      int64  `json:"issue_id"`
	ShortID      string `json:"short_id"`
	Fingerprint  string `json:"fingerprint"`
	OwnerIssueID int64  `json:"owner_issue_id"`
	OwnerShortID string `json:"owner_short_id"`
}

// TitleChange is one refreshed issue title.
type TitleChange struct {
	IssueID int64  `json:"issue_id"`
	ShortID string `json:"short_id"`
	From    string `json:"from"`
	To      string `json:"to"`
}

// ReprocessDeps is what Reprocess runs against.
type ReprocessDeps struct {
	DB           DB
	Symbolicator Processor
	Log          *slog.Logger
}

type storedEvent struct {
	ProjectID   int64
	EventID     string
	TS          time.Time
	IssueID     *int64
	Fingerprint string
	Sym         string
	Payload     []byte
}

// Reprocess runs stored events through symbolication and grouping again
// (symbols that arrived late). Per event, when anything changed:
//
//   - the payload, symbolication state and fingerprint column are rewritten;
//   - a new fingerprint is added to the event's own issue (never a new
//     issue); when it already belongs to another issue the event stays where
//     it is, keeps its old fingerprint column and the pair is reported;
//   - afterwards each touched issue's title / culprit / metadata is taken
//     from its newest readable event (all frames symbolicated, or nothing to
//     symbolicate).
//
// Process is idempotent, so running Reprocess twice changes nothing the
// second time.
func Reprocess(ctx context.Context, d ReprocessDeps, opt ReprocessOptions) (ReprocessReport, error) {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if opt.BatchSize <= 0 {
		opt.BatchSize = 200
	}
	rep := ReprocessReport{DryRun: opt.DryRun, Conflicts: []FingerprintConflict{}, Titles: []TitleChange{}}
	projects := map[int64]project{}
	getProject := func(id int64) (project, error) {
		if p, ok := projects[id]; ok {
			return p, nil
		}
		p, err := loadProject(ctx, d.DB, id)
		if err == nil {
			projects[id] = p
		}
		return p, err
	}
	shortIDs := map[int64]string{}
	shortID := func(p project, issueID int64) string {
		if s, ok := shortIDs[issueID]; ok {
			return s
		}
		var n int64
		if err := d.DB.QueryRow(ctx, `SELECT short_number FROM issues WHERE id = $1`, issueID).Scan(&n); err != nil {
			return ""
		}
		shortIDs[issueID] = p.shortID(n)
		return shortIDs[issueID]
	}
	touched := map[int64]int64{} // issue → project
	// Dry run: the newest readable reprocessed event per issue, as a stand-in
	// for reading back what was not written.
	type cand struct {
		ts time.Time
		g  grouping.Result
	}
	dryTitles := map[int64]cand{}
	addedFP := map[string]bool{}

	after := struct {
		ts  time.Time
		pid int64
		eid string
	}{eid: "00000000-0000-0000-0000-000000000000"}
	for {
		rows, err := d.DB.Query(ctx, `
			SELECT project_id, event_id::text, ts, issue_id, COALESCE(fingerprint, ''), COALESCE(symbolication, ''), payload::text
			FROM crash_events
			WHERE ($1::bigint = 0 OR project_id = $1) AND ($2::bigint = 0 OR issue_id = $2) AND ts >= $3
				AND ($4::bool OR symbolication IN ('missing', 'partial'))
				AND (ts, project_id, event_id) > ($5, $6, $7::uuid)
			ORDER BY ts, project_id, event_id LIMIT $8`,
			opt.ProjectID, opt.IssueID, opt.Since, opt.All, after.ts, after.pid, after.eid, opt.BatchSize)
		if err != nil {
			return rep, err
		}
		batch, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (storedEvent, error) {
			var e storedEvent
			var payload string
			err := r.Scan(&e.ProjectID, &e.EventID, &e.TS, &e.IssueID, &e.Fingerprint, &e.Sym, &payload)
			e.Payload = []byte(payload)
			return e, err
		})
		if err != nil {
			return rep, err
		}
		for _, e := range batch {
			rep.Scanned++
			p, err := getProject(e.ProjectID)
			if err != nil {
				return rep, err
			}
			ev, err := sentryevent.Parse(e.Payload)
			if err != nil {
				rep.Errors++
				d.Log.Warn("reprocess: payload does not parse", "event_id", e.EventID, "err", err)
				continue
			}
			res, err := d.Symbolicator.Process(ctx, debugfiles.Project{ID: p.ID, SentryProject: p.SentryProject}, ev)
			if err != nil {
				return rep, err
			}
			payload := e.Payload
			if res.Changed {
				if payload, err = ev.Encode(); err != nil {
					rep.Errors++
					continue
				}
			}
			in, err := grouping.ParseSentryEvent(payload)
			if err != nil {
				rep.Errors++
				continue
			}
			g := grouping.Compute(in)
			sym := SymbolicationState(ev)
			if !res.Changed && sym == e.Sym && g.Fingerprint == e.Fingerprint {
				continue
			}
			rep.Changed++
			if sym == SymOK {
				rep.Symbolicated++
			}
			if e.IssueID != nil {
				touched[*e.IssueID] = p.ID
				if opt.DryRun && Readable(sym) && !e.TS.Before(dryTitles[*e.IssueID].ts) {
					dryTitles[*e.IssueID] = cand{e.TS, g}
				}
			}
			conflict, added, err := applyReprocessed(ctx, d.DB, e, payload, sym, g, opt.DryRun)
			if err != nil {
				return rep, err
			}
			if added && !addedFP[g.Fingerprint] { // a dry run sees the same new one per event
				addedFP[g.Fingerprint] = true
				rep.Fingerprints++
			}
			if conflict != 0 {
				c := FingerprintConflict{
					ProjectID: p.ID, EventID: e.EventID, IssueID: *e.IssueID, ShortID: shortID(p, *e.IssueID),
					Fingerprint: g.Fingerprint, OwnerIssueID: conflict, OwnerShortID: shortID(p, conflict),
				}
				rep.Conflicts = append(rep.Conflicts, c)
				d.Log.Warn("reprocess: fingerprint belongs to another issue, not merging",
					"event_id", c.EventID, "issue", c.ShortID, "owner", c.OwnerShortID, "fingerprint", c.Fingerprint)
			}
		}
		if len(batch) < opt.BatchSize {
			break
		}
		last := batch[len(batch)-1]
		after.ts, after.pid, after.eid = last.TS, last.ProjectID, last.EventID
	}

	rep.TouchedIssues = len(touched)
	for issueID, pid := range touched {
		p := projects[pid]
		var g grouping.Result
		var ok bool
		if opt.DryRun {
			c, has := dryTitles[issueID]
			g, ok = c.g, has
		} else {
			var err error
			if g, ok, err = newestReadable(ctx, d.DB, pid, issueID); err != nil {
				return rep, err
			}
		}
		if !ok {
			continue
		}
		var old string
		if err := d.DB.QueryRow(ctx, `SELECT title FROM issues WHERE id = $1`, issueID).Scan(&old); err != nil {
			return rep, err
		}
		if old == g.Title {
			continue
		}
		if !opt.DryRun {
			md, _ := json.Marshal(g.Metadata)
			if _, err := d.DB.Exec(ctx, `UPDATE issues SET title = $2, culprit = NULLIF($3, ''), metadata = metadata || $4::jsonb WHERE id = $1`,
				issueID, g.Title, g.Culprit, string(md)); err != nil {
				return rep, err
			}
		}
		rep.Titles = append(rep.Titles, TitleChange{IssueID: issueID, ShortID: shortID(p, issueID), From: old, To: g.Title})
	}
	return rep, nil
}

// applyReprocessed writes one reprocessed event. conflict is the issue that
// already owns the new fingerprint when it is not the event's issue.
func applyReprocessed(ctx context.Context, db DB, e storedEvent, payload []byte, sym string, g grouping.Result, dryRun bool) (conflict int64, added bool, err error) {
	fpCol := g.Fingerprint
	if dryRun {
		if e.IssueID != nil && g.Fingerprint != e.Fingerprint {
			var owner int64
			err := db.QueryRow(ctx, `SELECT issue_id FROM issue_fingerprints WHERE project_id = $1 AND fingerprint = $2`, e.ProjectID, g.Fingerprint).Scan(&owner)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				return 0, true, nil
			case err != nil:
				return 0, false, err
			case owner != *e.IssueID:
				return owner, false, nil
			}
		}
		return 0, false, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if e.IssueID != nil && g.Fingerprint != e.Fingerprint {
		tag, err := tx.Exec(ctx, `INSERT INTO issue_fingerprints (project_id, fingerprint, issue_id, source) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
			e.ProjectID, g.Fingerprint, *e.IssueID, fingerprintSource(g))
		if err != nil {
			return 0, false, err
		}
		added = tag.RowsAffected() == 1
		if !added {
			var owner int64
			if err := tx.QueryRow(ctx, `SELECT issue_id FROM issue_fingerprints WHERE project_id = $1 AND fingerprint = $2`, e.ProjectID, g.Fingerprint).Scan(&owner); err != nil {
				return 0, false, err
			}
			if owner != *e.IssueID {
				conflict, fpCol = owner, e.Fingerprint
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE crash_events SET payload = $4::jsonb, symbolication = NULLIF($5, ''), fingerprint = NULLIF($6, '')
		WHERE project_id = $1 AND event_id = $2::uuid AND ts = $3`,
		e.ProjectID, e.EventID, e.TS, string(payload), sym, fpCol); err != nil {
		return 0, false, err
	}
	return conflict, added, tx.Commit(ctx)
}

// newestReadable groups the issue's newest readable event.
func newestReadable(ctx context.Context, db DB, projectID, issueID int64) (grouping.Result, bool, error) {
	var payload string
	err := db.QueryRow(ctx, `SELECT payload::text FROM crash_events
		WHERE project_id = $1 AND issue_id = $2 AND (symbolication IS NULL OR symbolication = 'ok')
		ORDER BY ts DESC LIMIT 1`, projectID, issueID).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return grouping.Result{}, false, nil
	}
	if err != nil {
		return grouping.Result{}, false, err
	}
	in, err := grouping.ParseSentryEvent([]byte(payload))
	if err != nil {
		return grouping.Result{}, false, nil
	}
	return grouping.Compute(in), true, nil
}
