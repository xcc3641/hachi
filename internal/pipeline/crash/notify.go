package crash

import (
	"context"
	"log/slog"
	"time"
)

// Notifier is told about new and regressed issues (M3-7 alerts implement
// it). The pipeline calls it after the event's transaction committed, never
// inside it, with a bounded context; an implementation that has real work to
// do (webhooks) should queue it and return. Failures and panics are the
// implementation's business: they never stop the pipeline.
//
// Delivery is at most once: a crash between commit and the call loses the
// notification; a replay of a stored event does not notify again.
type Notifier interface {
	NewIssue(ctx context.Context, e IssueEvent)
	Regression(ctx context.Context, e IssueEvent)
}

// IssueEvent is one notification: the issue after the event was applied and
// a summary of the event that triggered it.
type IssueEvent struct {
	ProjectID   int64
	ProjectSlug string
	Issue       IssueSummary
	Event       EventSummary
	DeepLink    string // hachi://issue/<short id> (api.IssueDeepLink)
}

// IssueSummary is the issue as the notification shows it.
type IssueSummary struct {
	ID           int64
	ShortID      string // CLIPAPP-26
	Title        string
	Culprit      string
	Level        string
	Count        int64 // events
	UserCount    int64
	FirstRelease string
	LastRelease  string
	FirstSeen    time.Time
	LastSeen     time.Time
}

// EventSummary is the triggering event.
type EventSummary struct {
	EventID     string // 32 hex
	TS          time.Time
	Release     string
	Environment string
	Platform    string
	TopFrame    string // first in-app frame, "function (file:line)"
	// LateEvent: the event happened before the issue was resolved (an
	// offline SDK sending late, D21). The alert text says so.
	LateEvent bool
}

// LogNotifier logs every notification (the default until M3-7).
type LogNotifier struct{ Log *slog.Logger }

func (n LogNotifier) NewIssue(_ context.Context, e IssueEvent) { n.log("crash: new issue", e) }

func (n LogNotifier) Regression(_ context.Context, e IssueEvent) { n.log("crash: issue regressed", e) }

func (n LogNotifier) log(msg string, e IssueEvent) {
	l := n.Log
	if l == nil {
		l = slog.Default()
	}
	l.Info(msg,
		"project", e.ProjectSlug, "short_id", e.Issue.ShortID, "title", e.Issue.Title,
		"culprit", e.Issue.Culprit, "level", e.Issue.Level, "count", e.Issue.Count,
		"users", e.Issue.UserCount, "release", e.Event.Release, "top_frame", e.Event.TopFrame,
		"late_event", e.Event.LateEvent, "link", e.DeepLink)
}

const notifyTimeout = 5 * time.Second

type notification struct {
	regression bool
	ev         IssueEvent
}

// notify calls n without letting it hurt the pipeline.
func notify(ctx context.Context, n Notifier, log *slog.Logger, x notification) {
	if n == nil {
		return
	}
	defer func() {
		if v := recover(); v != nil {
			log.Error("crash: notifier panicked", "short_id", x.ev.Issue.ShortID, "panic", v)
		}
	}()
	nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyTimeout)
	defer cancel()
	if x.regression {
		n.Regression(nctx, x.ev)
	} else {
		n.NewIssue(nctx, x.ev)
	}
}
