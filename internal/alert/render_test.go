package alert

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/store/pg"
)

// IssueAlert renders a stored issue + its newest event the way a firing
// would (hachi admin alert render, used at the crashlite cutover).
func TestIssueAlertFromStore(t *testing.T) {
	e := setupPG(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := pg.EnsureCrashEventPartitions(ctx, e.pool, now.Add(-time.Hour), now); err != nil {
		t.Fatal(err)
	}
	p := e.proj[0]
	if _, err := e.pool.Exec(ctx, `UPDATE projects SET settings = settings || '{"icon_url":"https://example.com/c.png"}' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	id := insertIssue(t, e.pool, p.ID, 46, "warning")
	ins := func(eventID string, ts time.Time, release, payload string) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `INSERT INTO crash_events (project_id, event_id, ts, issue_id, release, environment, platform, level, os, os_version, sdk_name, payload)
			VALUES ($1, $2::uuid, $3, $4, $5, 'production', 'other', 'warning', 'iOS', '26.1', 'sentry.dart.flutter', $6::jsonb)`,
			p.ID, eventID, ts, id, release, payload); err != nil {
			t.Fatal(err)
		}
	}
	ins("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1", now.Add(-30*time.Minute), "com.acme.tide@1.5.0+26", `{}`)
	ins("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa2", now.Add(-time.Minute), "com.acme.tide@1.5.0+27",
		`{"threads":{"values":[{"crashed":true,"stacktrace":{"frames":[{"function":"main","in_app":false},
		{"function":"CrashReporting.captureExportEvent","filename":"lib/crash_reporting.dart","lineno":114,"in_app":true}]}}]}}`)

	for _, ref := range []string{"CLIPAPP-46", "clipapp-46"} {
		a, err := e.store.IssueAlert(ctx, ref, KindNewIssue, now)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if a.Issue.ID != id || a.Issue.ShortID != "CLIPAPP-46" || a.Issue.Level != "warning" || a.Project.Slug != "clipapp" ||
			a.Project.Name != "Clipapp" || a.Project.IconURL != "https://example.com/c.png" || a.DeepLink != "hachi://issue/CLIPAPP-46" {
			t.Errorf("%s issue/project: %+v", ref, a)
		}
		if a.Event.EventID != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa2" || a.Event.Release != "com.acme.tide@1.5.0+27" || a.Event.OS != "iOS" ||
			a.Event.OSVersion != "26.1" || a.Event.SDKName != "sentry.dart.flutter" ||
			a.Event.TopFrame != "CrashReporting.captureExportEvent (lib/crash_reporting.dart:114)" {
			t.Errorf("%s event: %+v", ref, a.Event)
		}
	}
	a, err := e.store.IssueAlert(ctx, "CLIPAPP-46", KindRegressed, now)
	if err != nil {
		t.Fatal(err)
	}
	body, err := Body(Rule{Format: "discord"}, a)
	if err != nil {
		t.Fatal(err)
	}
	var msg discordMessage
	if err := json.Unmarshal(body, &msg); err != nil || len(msg.Embeds) != 1 {
		t.Fatalf("discord body: %s %v", body, err)
	}
	emb := msg.Embeds[0]
	if emb.Author == nil || emb.Author.Name != "Clipapp · Regression" || emb.Color != discordColorIOS || emb.Footer == nil ||
		emb.Footer.Text != "CLIPAPP-46 · Flutter · hachi" {
		t.Errorf("discord embed: %s", body)
	}
	if byID, err := e.store.IssueAlert(ctx, itoa(id), KindNewIssue, now); err != nil || byID.Issue.ShortID != "CLIPAPP-46" {
		t.Errorf("numeric ref: %+v %v", byID.Issue, err)
	}
	// No stored events: the issue still renders, without event fields.
	bare := insertIssue(t, e.pool, p.ID, 47, "error")
	if a, err := e.store.IssueAlert(ctx, itoa(bare), KindNewIssue, now); err != nil || a.Event.EventID != "" || a.Issue.ShortID != "CLIPAPP-47" {
		t.Errorf("bare issue: %+v %v", a, err)
	}
	for _, bad := range []string{"CLIPAPP-99", "YAK-46", "nope", "CLIPAPP-x", "0"} {
		if _, err := e.store.IssueAlert(ctx, bad, KindNewIssue, now); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", bad, err)
		}
	}
}
