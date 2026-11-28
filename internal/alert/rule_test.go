package alert

import (
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestMatchMatrix(t *testing.T) {
	base := Rule{ID: 1, Enabled: true}
	type c struct {
		name    string
		rule    func(Rule) Rule
		kind    Kind
		project int64
		level   string
		env     string
		want    bool
	}
	trig := func(tr api.AlertTrigger) func(Rule) Rule {
		return func(r Rule) Rule { r.Trigger = tr; return r }
	}
	cases := []c{
		{"new_issue ← new", trig(api.TriggerNewIssue), KindNewIssue, 1, "error", "", true},
		{"new_issue ← regressed", trig(api.TriggerNewIssue), KindRegressed, 1, "error", "", false},
		{"regressed ← regressed", trig(api.TriggerRegressed), KindRegressed, 1, "error", "", true},
		{"regressed ← new", trig(api.TriggerRegressed), KindNewIssue, 1, "error", "", false},
		{"new_or_regressed ← new", trig(api.TriggerNewOrRegressed), KindNewIssue, 1, "error", "", true},
		{"new_or_regressed ← regressed", trig(api.TriggerNewOrRegressed), KindRegressed, 1, "error", "", true},
		{"new_or_regressed ← spike", trig(api.TriggerNewOrRegressed), KindSpike, 1, "error", "", false},
		{"spike ← spike", trig(api.TriggerSpike), KindSpike, 1, "error", "", true},
		{"spike ← new", trig(api.TriggerSpike), KindNewIssue, 1, "error", "", false},
		{"disabled", func(r Rule) Rule { r.Trigger, r.Enabled = api.TriggerNewOrRegressed, false; return r }, KindNewIssue, 1, "error", "", false},
		{"project in scope", func(r Rule) Rule { r.Trigger, r.ProjectIDs = api.TriggerNewIssue, []int64{1, 2}; return r }, KindNewIssue, 2, "error", "", true},
		{"project out of scope", func(r Rule) Rule { r.Trigger, r.ProjectIDs = api.TriggerNewIssue, []int64{1, 2}; return r }, KindNewIssue, 3, "error", "", false},
		{"min error ← fatal", func(r Rule) Rule { r.Trigger, r.MinLevel = api.TriggerNewIssue, api.LevelError; return r }, KindNewIssue, 1, "fatal", "", true},
		{"min error ← error", func(r Rule) Rule { r.Trigger, r.MinLevel = api.TriggerNewIssue, api.LevelError; return r }, KindNewIssue, 1, "error", "", true},
		{"min error ← warning", func(r Rule) Rule { r.Trigger, r.MinLevel = api.TriggerNewIssue, api.LevelError; return r }, KindNewIssue, 1, "warning", "", false},
		{"min error ← empty level (= error)", func(r Rule) Rule { r.Trigger, r.MinLevel = api.TriggerNewIssue, api.LevelError; return r }, KindNewIssue, 1, "", "", true},
		{"min fatal ← error", func(r Rule) Rule { r.Trigger, r.MinLevel = api.TriggerNewIssue, api.LevelFatal; return r }, KindNewIssue, 1, "error", "", false},
		{"env listed", func(r Rule) Rule { r.Trigger, r.Environments = api.TriggerNewIssue, []string{"production"}; return r }, KindNewIssue, 1, "error", "production", true},
		{"env not listed", func(r Rule) Rule { r.Trigger, r.Environments = api.TriggerNewIssue, []string{"production"}; return r }, KindNewIssue, 1, "error", "debug", false},
		{"env empty event", func(r Rule) Rule { r.Trigger, r.Environments = api.TriggerNewIssue, []string{"production"}; return r }, KindNewIssue, 1, "error", "", false},
	}
	for _, tc := range cases {
		r := tc.rule(base)
		if got := r.Matches(tc.kind, tc.project, tc.level, tc.env); got != tc.want {
			t.Errorf("%s: Matches = %v, want %v", tc.name, got, tc.want)
		}
		if got := len(Match([]Rule{r}, tc.kind, tc.project, tc.level, tc.env)) == 1; got != tc.want {
			t.Errorf("%s: Match = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCheckWebhookURL(t *testing.T) {
	ok := []string{
		"https://discord.com/api/webhooks/1/x", "http://127.0.0.1:8080/hook", "http://localhost/hook",
		"http://[::1]:9/x", "http://host.docker.internal:8080/hooks/x",
	}
	bad := []string{
		"", "discord.com/api", "ftp://x/y", "http://example.com/hook", "http://10.0.0.1/hook",
		"https://user:pw@example.com/", "https:///nohost", "javascript:alert(1)",
	}
	allow := []string{"host.docker.internal"}
	for _, u := range ok {
		if err := CheckWebhookURL(u, allow); err != nil {
			t.Errorf("%q rejected: %v", u, err)
		}
	}
	for _, u := range bad {
		if err := CheckWebhookURL(u, allow); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
	if err := CheckWebhookURL("http://host.docker.internal/x", nil); err == nil {
		t.Error("host.docker.internal accepted without the allow list")
	}
}

func TestMaskURL(t *testing.T) {
	if got := MaskURL("https://discord.com/api/webhooks/123/secret"); got != "https://discord.com/…" {
		t.Errorf("got %q", got)
	}
	if got := MaskURL("http://127.0.0.1:9000/x"); got != "http://127.0.0.1:9000/…" {
		t.Errorf("got %q", got)
	}
}

func TestValidate(t *testing.T) {
	good := func() Rule {
		return Rule{Name: " r ", Trigger: api.TriggerNewIssue, WebhookURL: "https://x.example/h", Cooldown: DefaultCooldown,
			SpikeThreshold: 9, SpikeWindow: time.Minute, Environments: []string{}}
	}
	r := good()
	if err := Validate(&r, nil); err != nil {
		t.Fatal(err)
	}
	if r.Name != "r" || r.Format != api.WebhookJSON || r.Environments != nil || r.SpikeThreshold != 0 || r.SpikeWindow != 0 {
		t.Errorf("not normalised: %+v", r)
	}
	bad := map[string]func(*Rule){
		"name":           func(r *Rule) { r.Name = "" },
		"trigger":        func(r *Rule) { r.Trigger = "regression" },
		"format":         func(r *Rule) { r.Format = "webhook" },
		"url":            func(r *Rule) { r.WebhookURL = "http://example.com" },
		"level":          func(r *Rule) { r.MinLevel = "critical" },
		"env":            func(r *Rule) { r.Environments = []string{" "} },
		"cooldown":       func(r *Rule) { r.Cooldown = -time.Second },
		"spike no thr":   func(r *Rule) { r.Trigger, r.SpikeThreshold = api.TriggerSpike, 0 },
		"spike window":   func(r *Rule) { r.Trigger, r.SpikeWindow = api.TriggerSpike, time.Second },
		"cooldown > 7 d": func(r *Rule) { r.Cooldown = 8 * 24 * time.Hour },
	}
	for name, f := range bad {
		r := good()
		f(&r)
		if err := Validate(&r, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := good()
	s.Trigger = api.TriggerSpike
	if err := Validate(&s, nil); err != nil || s.SpikeThreshold != 9 || s.SpikeWindow != time.Minute {
		t.Errorf("spike: %v %+v", err, s)
	}
}

func TestSpikeHits(t *testing.T) {
	r := Rule{Enabled: true, Trigger: api.TriggerSpike, SpikeThreshold: 5, SpikeWindow: 10 * time.Minute}
	counts := []SpikeCount{
		{IssueID: 1, Level: "error", Count: 4},
		{IssueID: 2, Level: "error", Count: 5},
		{IssueID: 3, Level: "warning", Count: 50},
		{IssueID: 4, Level: "fatal", Count: 6},
	}
	ids := func(hs []SpikeCount) []int64 {
		var out []int64
		for _, h := range hs {
			out = append(out, h.IssueID)
		}
		return out
	}
	if got := ids(SpikeHits(r, counts)); len(got) != 3 || got[0] != 2 || got[1] != 3 || got[2] != 4 {
		t.Errorf("hits %v", got)
	}
	r.MinLevel = api.LevelError
	if got := ids(SpikeHits(r, counts)); len(got) != 2 || got[0] != 2 || got[1] != 4 {
		t.Errorf("hits with min_level %v", got)
	}
	r.Enabled = false
	if len(SpikeHits(r, counts)) != 0 {
		t.Error("disabled rule hit")
	}
	r.Enabled, r.Trigger = true, api.TriggerNewIssue
	if len(SpikeHits(r, counts)) != 0 {
		t.Error("non-spike rule hit")
	}
}

func TestLevelRank(t *testing.T) {
	order := []string{"debug", "info", "warning", "error", "fatal"}
	for i := 1; i < len(order); i++ {
		if LevelRank(order[i]) <= LevelRank(order[i-1]) {
			t.Errorf("%s not above %s", order[i], order[i-1])
		}
	}
}
