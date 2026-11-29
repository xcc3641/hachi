package alert

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var update = flag.Bool("update", false, "rewrite testdata/*.golden")

var fired = time.Date(2026, 11, 27, 8, 15, 0, 0, time.UTC)

func sampleAlert() Alert {
	return Alert{
		Kind: KindNewIssue, RuleID: 1, Rule: "Discord: new or regressed issues", FiredAt: fired,
		Project: Project{ID: 1, Slug: "clipapp", Name: "ClipApp", IconURL: "https://example.com/clipapp.png"},
		Issue: Issue{ID: 26, ShortID: "CLIPAPP-26", Title: "StateError: Bad state: payment amount", Culprit: "main.dart in PaymentValidator.validateAmount",
			Level: "error", Count: 12, UserCount: 4, FirstRelease: "com.example.clipapp@0.9.1+8", LastRelease: "com.example.clipapp@0.9.2+9",
			FirstSeen: fired.Add(-time.Hour), LastSeen: fired},
		Event: Event{EventID: "0123456789abcdef0123456789abcdef", TS: fired, Release: "com.example.clipapp@0.9.2+9",
			Environment: "production", Platform: "other", OS: "iOS", OSVersion: "18.4", SDKName: "sentry.dart.flutter",
			TopFrame: "PaymentValidator.validateAmount (lib/main.dart:11)"},
	}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from golden:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func prettyJSON(t *testing.T, a Alert) []byte {
	t.Helper()
	b, err := json.MarshalIndent(BuildJSON(a), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func prettyDiscord(t *testing.T, a Alert) []byte {
	t.Helper()
	b, err := DiscordJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func variants() map[string]Alert {
	late := sampleAlert()
	late.Kind = KindRegressed
	late.Event.LateEvent = true
	late.Event.OS, late.Event.OSVersion = "Android", "15"
	late.Issue.Level = "fatal"

	norel := sampleAlert()
	norel.Event.Release, norel.Issue.FirstRelease, norel.Issue.LastRelease = "", "", ""
	norel.Event.OS, norel.Event.OSVersion, norel.Event.SDKName, norel.Event.Environment = "", "", "", ""
	norel.Event.TopFrame = ""
	norel.Issue.Level = "warning"
	norel.Issue.UserCount = 0
	norel.Project.IconURL = ""

	long := sampleAlert()
	long.Issue.Title = strings.Repeat("*Exception_", 40) + "\nsecond line"

	spike := sampleAlert()
	spike.Kind = KindSpike
	spike.Spike = &Spike{Count: 57, Threshold: 50, Window: 10 * time.Minute}

	return map[string]Alert{"new_issue": sampleAlert(), "late_regression": late, "no_release": norel, "long_title": long, "spike": spike}
}

func TestGoldenJSON(t *testing.T) {
	for name, a := range variants() {
		golden(t, "json_"+name, prettyJSON(t, a))
	}
}

func TestGoldenDiscord(t *testing.T) {
	for name, a := range variants() {
		golden(t, "discord_"+name, prettyDiscord(t, a))
	}
}

// The phone-only requirement (C9): title, count, version and top frame are all
// in the body of both formats, without any link.
func TestBodiesCarryEssentials(t *testing.T) {
	a := sampleAlert()
	for name, body := range map[string][]byte{"json": prettyJSON(t, a), "discord": prettyDiscord(t, a)} {
		s := string(body)
		for _, want := range []string{"StateError: Bad state: payment amount", "12", "0.9.2+9", "PaymentValidator.validateAmount (lib/main.dart:11)"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s body lacks %q", name, want)
			}
		}
	}
	text := Text(a)
	want := "[ClipApp] New issue CLIPAPP-26: StateError: Bad state: payment amount\n" +
		"12 events · 4 users · error · 0.9.2+9 · production · iOS 18.4\n" +
		"at PaymentValidator.validateAmount (lib/main.dart:11)"
	if text != want {
		t.Errorf("text:\n%s\nwant:\n%s", text, want)
	}
}

func TestNoLinksInRenderedMessages(t *testing.T) {
	cases := variants()
	cases["test_alert"] = TestAlert(fired)
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			txt := Text(a)
			if strings.HasPrefix(txt, "\n") || strings.HasSuffix(txt, "\n") || strings.Contains(txt, "\n\n") {
				t.Errorf("text has stray blank line or trailing newline:\n%q", txt)
			}
			for _, forbid := range []string{"hachi://", "http://", "https://"} {
				if strings.Contains(txt, forbid) {
					t.Errorf("text contains %q:\n%s", forbid, txt)
				}
			}

			jb, err := EncodeJSON(a)
			if err != nil {
				t.Fatal(err)
			}
			js := string(jb)
			for _, forbid := range []string{"hachi://", "http://", "https://", `"deep_link"`, `"url"`} {
				if strings.Contains(js, forbid) {
					t.Errorf("json payload contains %q:\n%s", forbid, js)
				}
			}

			db, err := EncodeDiscord(a)
			if err != nil {
				t.Fatal(err)
			}
			var raw struct {
				Embeds []map[string]any `json:"embeds"`
			}
			if err := json.Unmarshal(db, &raw); err != nil || len(raw.Embeds) != 1 {
				t.Fatalf("discord decode: %s (%v)", db, err)
			}
			if _, ok := raw.Embeds[0]["url"]; ok {
				t.Errorf("discord embed must not contain url field: %s", db)
			}
			if author, ok := raw.Embeds[0]["author"].(map[string]any); ok {
				if _, ok := author["url"]; ok {
					t.Errorf("discord author must not contain url field: %s", db)
				}
			}
			emb := buildDiscordMessage(a).Embeds[0]
			if strings.HasPrefix(emb.Description, "\n") || strings.HasSuffix(emb.Description, "\n") || strings.Contains(emb.Description, "\n\n") {
				t.Errorf("discord description has stray blank line or trailing newline:\n%q", emb.Description)
			}
			for _, field := range []string{emb.Title, emb.Description, emb.Footer.Text} {
				for _, forbid := range []string{"hachi://", "http://", "https://"} {
					if strings.Contains(field, forbid) {
						t.Errorf("discord text contains %q: %q", forbid, field)
					}
				}
			}
			for _, f := range emb.Fields {
				for _, forbid := range []string{"hachi://", "http://", "https://"} {
					if strings.Contains(f.Value, forbid) {
						t.Errorf("discord field %s contains %q: %q", f.Name, forbid, f.Value)
					}
				}
			}
			// Without project icon image, the entire Discord payload has no http/https or hachi:// links.
			noIcon := a
			noIcon.Project.IconURL = ""
			dbNoIcon, err := EncodeDiscord(noIcon)
			if err != nil {
				t.Fatal(err)
			}
			for _, forbid := range []string{"hachi://", "http://", "https://"} {
				if strings.Contains(string(dbNoIcon), forbid) {
					t.Errorf("discord payload without icon contains %q:\n%s", forbid, dbNoIcon)
				}
			}
		})
	}
}

func TestLateEventMarked(t *testing.T) {
	a := variants()["late_regression"]
	if !strings.Contains(Text(a), LateEventNote) {
		t.Error("text lacks the late-event note")
	}
	if !strings.Contains(string(prettyDiscord(t, a)), LateEventNote) {
		t.Error("discord lacks the late-event note")
	}
	if !BuildJSON(a).Event.LateEvent {
		t.Error("json late_event false")
	}
}

func TestDiscordLimits(t *testing.T) {
	a := variants()["long_title"]
	msg := buildDiscordMessage(a)
	emb := msg.Embeds[0]
	if n := utf8.RuneCountInString(emb.Title); n > discordMaxTitleLen {
		t.Errorf("title %d runes", n)
	}
	if strings.Contains(emb.Title, "\n") {
		t.Error("title keeps a newline")
	}
	if strings.HasSuffix(strings.TrimSuffix(emb.Title, "…"), `\`) && !strings.HasSuffix(strings.TrimSuffix(emb.Title, "…"), `\\`) {
		t.Error("title ends in a dangling escape")
	}
	if len(msg.AllowedMentions.Parse) != 0 {
		t.Error("mentions allowed")
	}
	// Markdown in user text is escaped.
	b := sampleAlert()
	b.Issue.Title = "[click](https://evil.example) @everyone"
	if got := buildDiscordMessage(b).Embeds[0].Title; strings.Contains(got, "[click](") || strings.Contains(got, " @everyone") {
		t.Errorf("unescaped title %q", got)
	}
}

func TestReleaseVersion(t *testing.T) {
	for in, want := range map[string]string{
		"com.example.clipapp@0.9.2+9": "0.9.2+9", "1.4.2": "1.4.2", "": "", "pkg@": "pkg@", " a@b ": "b",
	} {
		if got := ReleaseVersion(in); got != want {
			t.Errorf("ReleaseVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
