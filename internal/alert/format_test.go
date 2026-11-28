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
		DeepLink: "hachi://issue/CLIPAPP-26",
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

	server := sampleAlert()
	server.DeepLink = ServerDeepLink(server.DeepLink, "hachi.example.com")

	return map[string]Alert{"new_issue": sampleAlert(), "late_regression": late, "no_release": norel, "long_title": long, "spike": spike, "server_link": server}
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

// The phone-only requirement (C9): title, count, version, top frame and the
// deep link are all in the body of both formats.
func TestBodiesCarryEssentials(t *testing.T) {
	a := sampleAlert()
	for name, body := range map[string][]byte{"json": prettyJSON(t, a), "discord": prettyDiscord(t, a)} {
		s := string(body)
		for _, want := range []string{"StateError: Bad state: payment amount", "12", "0.9.2+9", "PaymentValidator.validateAmount (lib/main.dart:11)", "hachi://issue/CLIPAPP-26"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s body lacks %q", name, want)
			}
		}
	}
	text := Text(a)
	want := "[ClipApp] New issue CLIPAPP-26: StateError: Bad state: payment amount\n" +
		"12 events · 4 users · error · 0.9.2+9 · production · iOS 18.4\n" +
		"at PaymentValidator.validateAmount (lib/main.dart:11)\n" +
		"hachi://issue/CLIPAPP-26"
	if text != want {
		t.Errorf("text:\n%s\nwant:\n%s", text, want)
	}
}

func TestServerDeepLink(t *testing.T) {
	for _, c := range []struct{ link, host, want string }{
		{"hachi://issue/C-1", "hachi.example.com", "hachi://issue/C-1?server=https://hachi.example.com"},
		{"hachi://issue/C-1", " hachi.example.com/ ", "hachi://issue/C-1?server=https://hachi.example.com"},
		{"hachi://issue/C-1", "http://127.0.0.1:18100", "hachi://issue/C-1?server=http://127.0.0.1:18100"},
		{"hachi://issue/C-1", "", "hachi://issue/C-1"},
		{"hachi://issue/C-1?server=x", "h.example.com", "hachi://issue/C-1?server=x"},
		{"", "h.example.com", ""},
	} {
		if got := ServerDeepLink(c.link, c.host); got != c.want {
			t.Errorf("ServerDeepLink(%q, %q) = %q, want %q", c.link, c.host, got, c.want)
		}
	}
	if !strings.HasSuffix(Text(variants()["server_link"]), "\nhachi://issue/CLIPAPP-26?server=https://hachi.example.com") {
		t.Error("text lacks the server link")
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
	if emb.URL != "" {
		t.Error("embed url must stay empty: Discord rejects hachi:// URLs")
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
