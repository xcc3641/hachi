package grouping

import (
	"errors"
	"math/rand/v2"
	"testing"
)

const (
	hour    = int64(3600_000)
	nowMs   = int64(1_800_000_000_000)
	tide261 = "com.acme.tide@1.4.1+22"
	tide270 = "com.acme.tide@1.5.0+24"
)

func resolvedIn(rel string) IssueState {
	return IssueState{Status: StatusResolved, ResolvedInRelease: rel, ResolvedAtMs: nowMs - hour}
}

func event(rel string) EventFacts { return EventFacts{Release: rel, TimestampMs: nowMs, NowMs: nowMs} }

// One case per resolve-in-release rule (ids R1…, V1… as in the case names).
func TestResolveInReleaseRules(t *testing.T) {
	cocoReleases := []Release{
		{Version: "com.acme.tide@1.4.0+21", DateReleaseMs: nowMs - 3*hour},
		{Version: tide261, DateReleaseMs: nowMs - 2*hour},
		{Version: "com.example.clipapp@0.9.2+9", DateReleaseMs: nowMs - 1*hour},
	}
	shaReleases := []Release{
		{Version: "sha-old", DateReleaseMs: nowMs - 3*hour},
		{Version: "sha-fix", DateReleaseMs: nowMs - 2*hour},
		{Version: "sha-new", DateReleaseMs: nowMs - 1*hour},
	}
	tests := []struct {
		rule     string
		st       IssueState
		ev       EventFacts
		regress  bool
		releases []Release
	}{
		{"R1 plain resolve: older release regresses", IssueState{Status: StatusResolved}, event(tide261), true, nil},
		{"R1 plain resolve: empty release regresses", IssueState{Status: StatusResolved}, event(""), true, nil},
		{"R2a in release: older minor keeps resolved", resolvedIn(tide270), event(tide261), false, nil},
		{"R2a in release: older build keeps resolved", resolvedIn(tide270), event("com.acme.tide@1.5.0+23"), false, nil},
		{"R2b in release: empty release keeps resolved", resolvedIn(tide270), event(""), false, nil},
		{"R2c in release: same release regresses", resolvedIn(tide270), event(tide270), true, nil},
		{"R2d in release: newer build regresses", resolvedIn("com.acme.tide@1.5.0"), event(tide270), true, nil},
		{"R2d in release: newer minor regresses", resolvedIn(tide270), event("com.acme.tide@1.5.1+25"), true, nil},
		{"R3b next release: same as snapshot keeps resolved", IssueState{Status: StatusResolved, ResolvedInNextRelease: true, ResolvedInRelease: tide261}, event(tide261), false, nil},
		{"R3b next release: older keeps resolved", IssueState{Status: StatusResolved, ResolvedInNextRelease: true, ResolvedInRelease: tide261}, event("com.acme.tide@1.4.0+21"), false, nil},
		{"R3c next release: strictly newer regresses", IssueState{Status: StatusResolved, ResolvedInNextRelease: true, ResolvedInRelease: tide261}, event(tide270), true, nil},
		{"R3d next release without snapshot: any release regresses", IssueState{Status: StatusResolved, ResolvedInNextRelease: true}, event(tide261), true, nil},
		{"R3d next release without snapshot: empty release keeps", IssueState{Status: StatusResolved, ResolvedInNextRelease: true}, event(""), false, nil},
		{"V3 unparseable: older sha by time keeps", resolvedIn("sha-fix"), event("sha-old"), false, shaReleases},
		{"V3 unparseable: newer sha by time regresses", resolvedIn("sha-fix"), event("sha-new"), true, shaReleases},
		{"V3 unparseable: unseen event release is newer", resolvedIn("sha-fix"), event("sha-unseen"), true, shaReleases},
		{"V3 unparseable: unseen target, known event is older", resolvedIn("sha-future"), event("sha-old"), false, shaReleases},
		{"V3 unordered releases keep resolved", resolvedIn("sha-x"), event("sha-y"), false, nil},
		{"V3 other package falls back to time", resolvedIn(tide261), event("com.example.clipapp@0.9.2+9"), true, cocoReleases},
	}
	for _, tc := range tests {
		t.Run(tc.rule, func(t *testing.T) {
			tc.ev.Releases = tc.releases
			d := Decide(tc.st, tc.ev)
			if d.Regressed != tc.regress || d.KeptResolved == tc.regress {
				t.Fatalf("regressed %v kept %v, want regressed %v", d.Regressed, d.KeptResolved, tc.regress)
			}
			if tc.regress {
				n := d.Next
				if n.Status != StatusUnresolved || !n.Regressed || n.ResolvedInRelease != "" || n.ResolvedInNextRelease ||
					n.RegressedAtMs != nowMs || n.RegressedRelease != tc.ev.Release || d.History != HistoryRegressed {
					t.Fatalf("regression state %+v history %q", n, d.History)
				}
			} else if d.Next != tc.st || d.History != HistoryNone {
				t.Fatalf("kept-resolved changed state: %+v history %q", d.Next, d.History)
			}
		})
	}
}

// R3a: the snapshot of "resolve in next release".
func TestLatestRelease(t *testing.T) {
	coco := []Release{
		{Version: "com.acme.tide@1.4.0+21", DateReleaseMs: 1},
		{Version: tide261, DateReleaseMs: 2},
		{Version: "com.example.clipapp@0.9.2+9", DateReleaseMs: 3},
	}
	tests := []struct {
		name, issueRelease string
		releases           []Release
		want               string
	}{
		{"R3a prefers the issue's package over a newer other package", tide261, coco, tide261},
		{"R3a other package line", "com.example.clipapp@0.9.1+7", coco, "com.example.clipapp@0.9.2+9"},
		{"R3a version beats deploy time", "com.acme.tide@1.4.0+21", []Release{{Version: tide270, DateReleaseMs: 1}, {Version: tide261, DateReleaseMs: 9}}, tide270},
		{"R3a issue release newer than every known one", "com.acme.tide@1.6.0+40", coco, "com.acme.tide@1.6.0+40"},
		{"R3a unparseable releases by time", "", []Release{{Version: "sha-a", DateReleaseMs: 1}, {Version: "sha-b", DateReleaseMs: 2}}, "sha-b"},
		{"R3a unknown package: all releases", "", coco, "com.example.clipapp@0.9.2+9"},
		{"R3d no releases: the issue's release", tide261, nil, tide261},
		{"R3d no releases and no issue release", "", nil, ""},
	}
	for _, tc := range tests {
		if got := LatestRelease(tc.issueRelease, tc.releases); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestActionFor(t *testing.T) {
	tests := []struct {
		status  Status
		release string
		next    bool
		want    Action
		err     error
	}{
		{StatusResolved, "", false, ActionResolve, nil},
		{StatusResolved, tide270, false, ActionResolveInRelease, nil},
		{StatusResolved, "", true, ActionResolveInNextRelease, nil},
		{StatusResolved, "1.5.0", true, "", ErrConflictingRelease}, // A1: 400 in crashlite
		{StatusIgnored, "", false, ActionIgnore, nil},
		{StatusUnresolved, "", false, ActionUnresolve, nil},
		{StatusIgnored, tide270, false, "", ErrReleaseNeedsResolve},
		{"regressed", "", false, "", ErrUnknownAction},
	}
	for _, tc := range tests {
		got, err := ActionFor(tc.status, tc.release, tc.next)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("ActionFor(%q, %q, %v) = %q, %v", tc.status, tc.release, tc.next, got, err)
		}
	}
}

func TestApplyResolve(t *testing.T) {
	regressed := IssueState{Status: StatusUnresolved, Regressed: true, RegressedAtMs: 5, RegressedRelease: tide261}
	rels := []Release{{Version: tide261, DateReleaseMs: 1}}

	st, h, err := ApplyResolve(regressed, ResolveRequest{Action: ActionResolveInRelease, Release: " " + tide270 + " ", NowMs: nowMs})
	if err != nil || st.Status != StatusResolved || st.Regressed || st.ResolvedInRelease != tide270 || st.ResolvedInNextRelease || st.ResolvedAtMs != nowMs || st.RegressedRelease != tide261 {
		t.Fatalf("in release: %+v %v", st, err)
	}
	if h != (HistoryEntry{Kind: HistoryStatusChanged, From: StatusUnresolved, To: StatusResolved, ResolvedInRelease: tide270}) {
		t.Fatalf("history %+v", h)
	}
	// Re-resolving a resolved issue in another release (crashlite API test step 2).
	st, h, err = ApplyResolve(st, ResolveRequest{Action: ActionResolveInRelease, Release: "com.acme.tide@1.5.1+25"})
	if err != nil || st.ResolvedInRelease != "com.acme.tide@1.5.1+25" || h.From != StatusResolved || h.To != StatusResolved {
		t.Fatalf("re-resolve: %+v %+v %v", st, h, err)
	}
	st, h, _ = ApplyResolve(st, ResolveRequest{Action: ActionResolveInNextRelease, IssueRelease: tide261, Releases: rels})
	if st.ResolvedInRelease != tide261 || !st.ResolvedInNextRelease || !h.ResolvedInNextRelease || h.ResolvedInRelease != tide261 {
		t.Fatalf("next release: %+v %+v", st, h)
	}
	st, _, _ = ApplyResolve(st, ResolveRequest{Action: ActionResolve})
	if st.ResolvedInRelease != "" || st.ResolvedInNextRelease {
		t.Fatalf("plain resolve kept the release gate: %+v", st)
	}
	st, h, _ = ApplyResolve(st, ResolveRequest{Action: ActionIgnore, IgnoreCountLimit: 3})
	if st.Status != StatusIgnored || st.IgnoreCountLimit != 3 || st.IgnoreCount != 0 || h.To != StatusIgnored {
		t.Fatalf("ignore: %+v", st)
	}
	st, _, _ = ApplyResolve(st, ResolveRequest{Action: ActionUnresolve})
	if st.Status != StatusUnresolved || st.IgnoreCountLimit != 0 {
		t.Fatalf("unresolve: %+v", st)
	}
	for _, bad := range []ResolveRequest{{Action: ActionResolveInRelease}, {Action: "nope"}, {Action: ActionIgnore, IgnoreUntilMs: -1}} {
		if got, _, err := ApplyResolve(regressed, bad); err == nil || got != regressed {
			t.Errorf("%+v: err %v, state %+v", bad, err, got)
		}
	}
}

func TestDecideIgnoredAndUnresolved(t *testing.T) {
	tests := []struct {
		name            string
		st              IssueState
		kept, unignored bool
		wantCount       int64
	}{
		{"ignored forever", IssueState{Status: StatusIgnored}, true, false, 0},
		{"ignored until later", IssueState{Status: StatusIgnored, IgnoreUntilMs: nowMs + 1}, true, false, 0},
		{"ignore time over", IssueState{Status: StatusIgnored, IgnoreUntilMs: nowMs}, false, true, 0},
		{"count below limit", IssueState{Status: StatusIgnored, IgnoreCountLimit: 3, IgnoreCount: 1}, true, false, 2},
		{"count reaches limit", IssueState{Status: StatusIgnored, IgnoreCountLimit: 3, IgnoreCount: 2}, false, true, 0},
	}
	for _, tc := range tests {
		d := Decide(tc.st, event(tide270))
		if d.KeptIgnored != tc.kept || d.Unignored != tc.unignored || d.Regressed || d.Next.IgnoreCount != tc.wantCount {
			t.Errorf("%s: %+v", tc.name, d)
		}
		if tc.unignored && (d.Next.Status != StatusUnresolved || d.History != HistoryStatusChanged || d.Next.IgnoreUntilMs != 0 || d.Next.IgnoreCountLimit != 0) {
			t.Errorf("%s: un-ignore state %+v %q", tc.name, d.Next, d.History)
		}
	}
	for _, st := range []IssueState{{Status: StatusUnresolved}, {Status: StatusUnresolved, Regressed: true}} {
		if d := Decide(st, event(tide270)); d.Regressed || d.History != HistoryNone || d.Next != st {
			t.Errorf("unresolved issue changed: %+v", d)
		}
	}
	late := Decide(IssueState{Status: StatusResolved, ResolvedAtMs: nowMs}, EventFacts{Release: tide270, TimestampMs: nowMs - hour, NowMs: nowMs})
	if !late.LateEvent || !late.Regressed {
		t.Errorf("late event: %+v", late)
	}
}

// crashlite internal/storage/resolve_in_release_test.go, step by step on the
// pure functions (event counts belong to the pipeline).
func TestPorted_ResolveInSpecificRelease_RegressionGating(t *testing.T) {
	st, _, _ := ApplyResolve(IssueState{Status: StatusUnresolved}, ResolveRequest{Action: ActionResolveInRelease, Release: tide270})
	for _, rel := range []string{tide261, "com.acme.tide@1.5.0+23", ""} {
		d := Decide(st, event(rel))
		if d.Regressed || d.Next.Status != StatusResolved || d.Next.ResolvedInRelease != tide270 || d.Next.RegressedAtMs != 0 {
			t.Fatalf("%q regressed: %+v", rel, d)
		}
		st = d.Next
	}
	d := Decide(st, event(tide270))
	if !d.Regressed || d.Next.ResolvedInRelease != "" || d.Next.ResolvedInNextRelease || d.Next.RegressedAtMs == 0 {
		t.Fatalf("same release: %+v", d)
	}
}

func TestPorted_ResolveInSpecificRelease_NewerVersionRegresses(t *testing.T) {
	st, _, _ := ApplyResolve(IssueState{}, ResolveRequest{Action: ActionResolveInRelease, Release: "com.acme.tide@1.5.0"})
	if d := Decide(st, event(tide270)); !d.Regressed {
		t.Fatal("1.5.0+24 is newer than 1.5.0")
	}
}

func TestPorted_ResolveInNextRelease_SnapshotAndRegression(t *testing.T) {
	rels := []Release{
		{Version: "com.acme.tide@1.4.0+21", DateReleaseMs: 1},
		{Version: tide261, DateReleaseMs: 2},
		{Version: "com.example.clipapp@0.9.2+9", DateReleaseMs: 3},
	}
	st, _, _ := ApplyResolve(IssueState{}, ResolveRequest{Action: ActionResolveInNextRelease, IssueRelease: tide261, Releases: rels})
	if !st.ResolvedInNextRelease || st.ResolvedInRelease != tide261 {
		t.Fatalf("snapshot %+v", st)
	}
	for _, rel := range []string{tide261, "com.acme.tide@1.4.0+21"} {
		ev := event(rel)
		ev.Releases = rels
		if d := Decide(st, ev); d.Regressed {
			t.Fatalf("%s regressed", rel)
		}
	}
	d := Decide(st, EventFacts{Release: tide270, NowMs: nowMs, Releases: rels})
	if !d.Regressed || d.Next.ResolvedInRelease != "" || d.Next.ResolvedInNextRelease {
		t.Fatalf("newer: %+v", d)
	}
}

func TestPorted_ResolveInRelease_UnparseableFallbackToReleasesTable(t *testing.T) {
	rels := []Release{{Version: "sha-old", DateReleaseMs: 1}, {Version: "sha-fix", DateReleaseMs: 2}, {Version: "sha-new", DateReleaseMs: 3}}
	st, _, _ := ApplyResolve(IssueState{}, ResolveRequest{Action: ActionResolveInRelease, Release: "sha-fix"})
	if d := Decide(st, EventFacts{Release: "sha-old", Releases: rels}); d.Regressed {
		t.Fatal("older sha regressed")
	}
	if d := Decide(st, EventFacts{Release: "sha-new", Releases: rels}); !d.Regressed {
		t.Fatal("newer sha did not regress")
	}
	// Same deploy time: created time decides.
	tie := []Release{{Version: "sha-a", DateReleaseMs: 1, DateCreatedMs: 1}, {Version: "sha-b", DateReleaseMs: 1, DateCreatedMs: 2}}
	if c, ok := CompareReleases("sha-b", "sha-a", tie); !ok || c != 1 {
		t.Fatalf("created tie-break: %d %v", c, ok)
	}
}

func TestPorted_PlainResolve_UnchangedBehavior(t *testing.T) {
	st, _, _ := ApplyResolve(IssueState{}, ResolveRequest{Action: ActionResolve})
	if d := Decide(st, event(tide261)); !d.Regressed {
		t.Fatal("plain resolve: older release must regress")
	}
}

// crashlite TestBulkResolveInRelease and the API test: bulk is the same
// change applied per issue; next-release snapshots per issue.
func TestPorted_BulkAndAPIResolve(t *testing.T) {
	rels := []Release{{Version: tide261, DateReleaseMs: 1}}
	for _, req := range []ResolveRequest{
		{Action: ActionResolveInRelease, Release: tide270},
		{Action: ActionResolveInRelease, Release: "com.acme.tide@1.6.0+40"},
	} {
		for range 2 {
			st, _, err := ApplyResolve(IssueState{}, req)
			if err != nil || st.ResolvedInRelease != req.Release || st.ResolvedInNextRelease {
				t.Fatalf("%+v: %+v %v", req, st, err)
			}
		}
	}
	for range 2 {
		st, _, _ := ApplyResolve(IssueState{}, ResolveRequest{Action: ActionResolveInNextRelease, IssueRelease: tide261, Releases: rels})
		if !st.ResolvedInNextRelease || st.ResolvedInRelease != tide261 {
			t.Fatalf("bulk next release: %+v", st)
		}
	}
}

// crashlite internal/alerts/resolve_in_release_test.go: the regression alert
// fires exactly when Decide says Regressed.
func TestPorted_RegressedAlert_NotTriggeredByOlderReleaseEvent(t *testing.T) {
	st, _, _ := ApplyResolve(IssueState{}, ResolveRequest{Action: ActionResolveInRelease, Release: tide270})
	alerts := 0
	d := Decide(st, event(tide261))
	if d.Regressed {
		alerts++
	}
	if alerts != 0 || d.Next.Status != StatusResolved {
		t.Fatal("older release must not fire the regression alert")
	}
	d = Decide(d.Next, event(tide270))
	if d.Regressed {
		alerts++
	}
	if alerts != 1 || d.History != HistoryRegressed {
		t.Fatal("same release must fire the regression alert once")
	}
}

func TestDecideNeverPanics(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	rels := []string{"", " ", "x", "1.0", "1.0+", "p@1.2.3+4", "q@1.2.3", "@1", "sha-1", "1.2.3-rc.1", "v2.0", "p@"}
	pick := func() string { return rels[r.IntN(len(rels))] }
	statuses := []Status{"", StatusUnresolved, StatusResolved, StatusIgnored, "weird"}
	for range 20000 {
		st := IssueState{
			Status: statuses[r.IntN(len(statuses))], Regressed: r.IntN(2) == 0,
			ResolvedInRelease: pick(), ResolvedInNextRelease: r.IntN(2) == 0,
			IgnoreUntilMs: r.Int64N(3) - 1, IgnoreCountLimit: r.Int64N(4) - 1, IgnoreCount: r.Int64N(5) - 1,
		}
		var releases []Release
		for range r.IntN(4) {
			releases = append(releases, Release{Version: pick(), DateReleaseMs: r.Int64N(3), DateCreatedMs: r.Int64N(3)})
		}
		d := Decide(st, EventFacts{Release: pick(), TimestampMs: r.Int64N(3), NowMs: r.Int64N(3), Releases: releases})
		if d.Regressed && d.KeptResolved {
			t.Fatalf("contradictory decision %+v", d)
		}
		_ = LatestRelease(pick(), releases)
		_, _, _ = ApplyResolve(st, ResolveRequest{Action: []Action{ActionResolve, ActionResolveInRelease, ActionResolveInNextRelease, ActionIgnore, ActionUnresolve, ""}[r.IntN(6)], Release: pick(), Releases: releases})
	}
}
