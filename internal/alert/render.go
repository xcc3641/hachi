package alert

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/pkg/api"
)

// IssueAlert builds, from a stored issue and its newest event, the Alert a
// firing of kind would carry now. `hachi admin alert render` prints its body
// without sending, so a rule's format can be checked on real data (the
// crashlite cutover) without posting to a channel. ref is a short ID
// (CLIPAPP-46, any case) or a numeric issue id.
func (s *Store) IssueAlert(ctx context.Context, ref string, kind Kind, now time.Time) (Alert, error) {
	var id, number int64
	var prefix string
	ref = strings.TrimSpace(ref)
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil && n > 0 {
		id = n
	} else if i := strings.LastIndexByte(ref, '-'); i > 0 {
		n, err := strconv.ParseInt(ref[i+1:], 10, 64)
		if err != nil || n <= 0 {
			return Alert{}, ErrNotFound
		}
		prefix, number = strings.ToUpper(ref[:i]), n
	} else {
		return Alert{}, ErrNotFound
	}
	a := Alert{Kind: kind, FiredAt: now}
	var shortPrefix string
	err := s.db.QueryRow(ctx, `SELECT i.id, i.project_id, p.slug, p.short_prefix, i.short_number, i.title,
		coalesce(i.culprit, ''), i.level, i.event_count, i.user_count, coalesce(i.first_release, ''),
		coalesce(i.last_release, ''), i.first_seen, i.last_seen
		FROM issues i JOIN projects p ON p.id = i.project_id
		WHERE ($1 > 0 AND i.id = $1) OR ($1 = 0 AND p.short_prefix = $2 AND i.short_number = $3)`, id, prefix, number).
		Scan(&a.Issue.ID, &a.Project.ID, &a.Project.Slug, &shortPrefix, &number, &a.Issue.Title, &a.Issue.Culprit,
			&a.Issue.Level, &a.Issue.Count, &a.Issue.UserCount, &a.Issue.FirstRelease, &a.Issue.LastRelease,
			&a.Issue.FirstSeen, &a.Issue.LastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return Alert{}, ErrNotFound
	}
	if err != nil {
		return Alert{}, err
	}
	a.Issue.ShortID = shortPrefix + "-" + strconv.FormatInt(number, 10)
	a.DeepLink = api.IssueDeepLink(a.Issue.ShortID)

	var payload []byte
	err = s.db.QueryRow(ctx, `SELECT replace(event_id::text, '-', ''), ts, coalesce(release, ''), coalesce(environment, ''),
		coalesce(platform, ''), coalesce(os, ''), coalesce(os_version, ''), coalesce(sdk_name, ''), payload
		FROM crash_events WHERE project_id = $1 AND issue_id = $2 ORDER BY ts DESC, event_id DESC LIMIT 1`,
		a.Project.ID, a.Issue.ID).
		Scan(&a.Event.EventID, &a.Event.TS, &a.Event.Release, &a.Event.Environment, &a.Event.Platform,
			&a.Event.OS, &a.Event.OSVersion, &a.Event.SDKName, &payload)
	switch {
	case errors.Is(err, pgx.ErrNoRows): // an issue without stored events still renders
	case err != nil:
		return Alert{}, err
	default:
		if ev, perr := sentryevent.Parse(payload); perr == nil {
			a.Event.TopFrame = crash.TopFrame(ev)
		}
	}
	s.Enrich(ctx, &a)
	return a, nil
}
