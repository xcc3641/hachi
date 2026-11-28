package alert

import (
	"context"
	"fmt"
	"time"

	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/pkg/api"
)

// SpikeJob is the job_state name of the spike scan (every minute).
const SpikeJob = "alert-spike"

// SpikeCount is one issue's event count inside a rule's window.
type SpikeCount struct {
	ProjectID int64
	IssueID   int64
	Level     string // the issue's level
	Count     int64
}

// SpikeHits is the pure spike decision: issues whose count in the window
// reaches the rule's threshold and whose level passes its floor. Project and
// environment filters are applied by the query.
func SpikeHits(r Rule, counts []SpikeCount) []SpikeCount {
	if !r.Enabled || r.Trigger != api.TriggerSpike || r.SpikeThreshold <= 0 || r.SpikeWindow <= 0 {
		return nil
	}
	var out []SpikeCount
	for _, c := range counts {
		if c.Count < r.SpikeThreshold {
			continue
		}
		if r.MinLevel != "" && LevelRank(c.Level) < LevelRank(string(r.MinLevel)) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// SpikeCounts counts each issue's events with ts in (now − window, now]
// within the rule's projects and environments; ignored issues are skipped.
func (s *Store) SpikeCounts(ctx context.Context, r Rule, now time.Time) ([]SpikeCount, error) {
	rows, err := s.db.Query(ctx, `
		SELECT e.project_id, e.issue_id, i.level, count(*)
		FROM crash_events e JOIN issues i ON i.id = e.issue_id
		WHERE e.ts > $1 AND e.ts <= $2 AND e.issue_id IS NOT NULL AND i.status <> 'ignored'
		  AND ($3::bigint[] IS NULL OR e.project_id = ANY($3))
		  AND ($4::text[] IS NULL OR e.environment = ANY($4))
		GROUP BY e.project_id, e.issue_id, i.level
		HAVING count(*) >= $5`,
		now.Add(-r.SpikeWindow), now, r.ProjectIDs, r.Environments, r.SpikeThreshold)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SpikeCount
	for rows.Next() {
		var c SpikeCount
		if err := rows.Scan(&c.ProjectID, &c.IssueID, &c.Level, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SpikeAlert builds the alert of a spike: the issue now and its newest event
// in the window (top frame from its payload).
func (s *Store) SpikeAlert(ctx context.Context, r Rule, c SpikeCount, now time.Time) (Alert, error) {
	a := Alert{Kind: KindSpike, FiredAt: now, Spike: &Spike{Count: c.Count, Threshold: r.SpikeThreshold, Window: r.SpikeWindow}}
	var prefix string
	var num int64
	var firstRel, lastRel, culprit *string
	err := s.db.QueryRow(ctx, `SELECT i.id, i.project_id, p.slug, p.name, coalesce(p.settings->>'icon_url', ''), p.short_prefix, i.short_number,
			i.title, i.culprit, i.level, i.event_count, i.user_count, i.first_release, i.last_release, i.first_seen, i.last_seen
		FROM issues i JOIN projects p ON p.id = i.project_id WHERE i.id = $1`, c.IssueID).
		Scan(&a.Issue.ID, &a.Project.ID, &a.Project.Slug, &a.Project.Name, &a.Project.IconURL, &prefix, &num,
			&a.Issue.Title, &culprit, &a.Issue.Level, &a.Issue.Count, &a.Issue.UserCount, &firstRel, &lastRel,
			&a.Issue.FirstSeen, &a.Issue.LastSeen)
	if err != nil {
		return a, fmt.Errorf("spike issue %d: %w", c.IssueID, err)
	}
	a.Issue.ShortID = fmt.Sprintf("%s-%d", prefix, num)
	a.Issue.Culprit, a.Issue.FirstRelease, a.Issue.LastRelease = deref(culprit), deref(firstRel), deref(lastRel)
	a.DeepLink = api.IssueDeepLink(a.Issue.ShortID)
	var rel, env, platform, osName, osVer, sdk *string
	var payload []byte
	err = s.db.QueryRow(ctx, `SELECT replace(event_id::text, '-', ''), ts, release, environment, platform, os, os_version, sdk_name, payload
		FROM crash_events WHERE project_id = $1 AND issue_id = $2 AND ts > $3 AND ts <= $4
		ORDER BY ts DESC LIMIT 1`, c.ProjectID, c.IssueID, now.Add(-r.SpikeWindow), now).
		Scan(&a.Event.EventID, &a.Event.TS, &rel, &env, &platform, &osName, &osVer, &sdk, &payload)
	if err != nil {
		return a, fmt.Errorf("spike event of issue %d: %w", c.IssueID, err)
	}
	a.Event.Release, a.Event.Environment, a.Event.Platform = deref(rel), deref(env), deref(platform)
	a.Event.OS, a.Event.OSVersion, a.Event.SDKName = deref(osName), deref(osVer), deref(sdk)
	if ev, err := sentryevent.Parse(payload); err == nil {
		a.Event.TopFrame = crash.TopFrame(ev)
	}
	return a, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ScanSpikes checks every enabled spike rule once and queues an alert per
// hit on d (cooldown is applied when the worker claims the firing, as for
// every alert). It returns the number of hits queued.
func ScanSpikes(ctx context.Context, s *Store, d *Dispatcher, now time.Time) (int, error) {
	rules, err := s.Rules(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rules {
		if !r.Enabled || r.Trigger != api.TriggerSpike {
			continue
		}
		counts, err := s.SpikeCounts(ctx, r, now)
		if err != nil {
			return n, err
		}
		for _, c := range SpikeHits(r, counts) {
			a, err := s.SpikeAlert(ctx, r, c, now)
			if err != nil {
				return n, err
			}
			d.NotifyRule(r, a)
			n++
		}
	}
	return n, nil
}
