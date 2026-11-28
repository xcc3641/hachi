package alert

import (
	"context"

	"github.com/xcc3641/hachi/internal/pipeline/crash"
)

// CrashNotifier adapts the dispatcher to crash.Notifier. Both methods only
// match and enqueue; they return immediately.
type CrashNotifier struct{ D *Dispatcher }

var _ crash.Notifier = CrashNotifier{}

func (n CrashNotifier) NewIssue(_ context.Context, e crash.IssueEvent) {
	n.D.Notify(KindNewIssue, FromCrash(e))
}

func (n CrashNotifier) Regression(_ context.Context, e crash.IssueEvent) {
	n.D.Notify(KindRegressed, FromCrash(e))
}

// FromCrash converts a pipeline notification.
func FromCrash(e crash.IssueEvent) Alert {
	return Alert{
		Project: Project{ID: e.ProjectID, Slug: e.ProjectSlug},
		Issue: Issue{
			ID: e.Issue.ID, ShortID: e.Issue.ShortID, Title: e.Issue.Title, Culprit: e.Issue.Culprit,
			Level: e.Issue.Level, Count: e.Issue.Count, UserCount: e.Issue.UserCount,
			FirstRelease: e.Issue.FirstRelease, LastRelease: e.Issue.LastRelease,
			FirstSeen: e.Issue.FirstSeen, LastSeen: e.Issue.LastSeen,
		},
		Event: Event{
			EventID: e.Event.EventID, TS: e.Event.TS, Release: e.Event.Release, Environment: e.Event.Environment,
			Platform: e.Event.Platform, TopFrame: e.Event.TopFrame, LateEvent: e.Event.LateEvent,
		},
		DeepLink: e.DeepLink,
	}
}

// Multi fans a notification out to several notifiers (the log line stays).
type Multi []crash.Notifier

func (m Multi) NewIssue(ctx context.Context, e crash.IssueEvent) {
	for _, n := range m {
		n.NewIssue(ctx, e)
	}
}

func (m Multi) Regression(ctx context.Context, e crash.IssueEvent) {
	for _, n := range m {
		n.Regression(ctx, e)
	}
}
