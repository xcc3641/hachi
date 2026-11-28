// Discord embed layout ported from crashlite internal/alerts/discord.go and
// internal/alerts/style.go @ 7ce0ebf (written by Hugo),
// cut down to the single-issue embed and adapted to hachi's Alert: the deep
// link goes into the body (Discord rejects non-http embed URLs), the top
// frame and the late-event note are new, and the helpers crashlite kept in
// files outside the allowlist (escapeMarkdown, releaseVersion, sdkLabel) are
// rewritten here. Registered in NOTICE.

package alert

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	discordColorRed     = 15548997 // #ED4245 (default / error / fatal)
	discordColorIOS     = 31487    // #007AFF (Apple platforms)
	discordColorAndroid = 4054404  // #3DDC84 (Android)
	discordColorWarning = 15774258 // #F0B232 (warning without mobile OS)
	discordColorInfo    = 5793266  // #5865F2 (info/debug without mobile OS)

	discordMaxAuthorLen = 256
	discordMaxTitleLen  = 256
	discordMaxDescLen   = 4096
	discordMaxFieldVal  = 256 // well under Discord's 1024 limit to keep inline rows tidy
	discordMaxFooterLen = 2048

	brandName = "hachi"
)

type discordAuthor struct {
	Name    string `json:"name"`
	IconURL string `json:"icon_url,omitempty"`
}

type discordThumbnail struct {
	URL string `json:"url"`
}

type discordField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

type discordFooter struct {
	Text string `json:"text"`
}

type discordEmbed struct {
	Author      *discordAuthor    `json:"author,omitempty"`
	Title       string            `json:"title,omitempty"`
	URL         string            `json:"url,omitempty"`
	Description string            `json:"description,omitempty"`
	Color       int               `json:"color"`
	Thumbnail   *discordThumbnail `json:"thumbnail,omitempty"`
	Fields      []discordField    `json:"fields,omitempty"`
	Footer      *discordFooter    `json:"footer,omitempty"`
	Timestamp   string            `json:"timestamp,omitempty"`
}

type discordAllowedMentions struct {
	Parse []string `json:"parse"`
}

type discordMessage struct {
	Embeds          []discordEmbed         `json:"embeds"`
	AllowedMentions discordAllowedMentions `json:"allowed_mentions"`
}

// EncodeDiscord is the request body of the "discord" format.
func EncodeDiscord(a Alert) ([]byte, error) { return json.Marshal(buildDiscordMessage(a)) }

// DiscordJSON is the pretty-printed body, for previews and golden files.
func DiscordJSON(a Alert) ([]byte, error) {
	return json.MarshalIndent(buildDiscordMessage(a), "", "  ")
}

func buildDiscordMessage(a Alert) discordMessage {
	var emb discordEmbed
	author := projectName(a.Project)
	if author != "" {
		author += " · "
	}
	author += kindLabel(a.Kind)
	emb.Author = &discordAuthor{Name: discordTruncatePlain(author, discordMaxAuthorLen), IconURL: a.Project.IconURL}
	if a.Project.IconURL != "" {
		emb.Thumbnail = &discordThumbnail{URL: a.Project.IconURL}
	}
	if !a.FiredAt.IsZero() {
		emb.Timestamp = a.FiredAt.UTC().Format(time.RFC3339)
	}

	title := strings.TrimSpace(a.Issue.Title)
	if title == "" {
		title = "Untitled issue"
	}
	emb.Title = discordTruncateMarkdown(withEmoji(triggerEmoji(a.Kind), escapeMarkdown(oneLine(title))), discordMaxTitleLen)
	emb.Color = discordIssueColor(a)
	emb.Description = discordTruncateMarkdown(discordDescription(a), discordMaxDescLen)
	emb.Fields = discordIssueFields(a)

	var footer []string
	if id := strings.TrimSpace(a.Issue.ShortID); id != "" {
		footer = append(footer, id)
	}
	if sdk := sdkLabel(a.Event.SDKName); sdk != "" {
		footer = append(footer, sdk)
	}
	footer = append(footer, brandName)
	emb.Footer = &discordFooter{Text: discordTruncatePlain(strings.Join(footer, " · "), discordMaxFooterLen)}

	return discordMessage{
		// Never let alert content ping users, roles, @here or @everyone.
		AllowedMentions: discordAllowedMentions{Parse: []string{}},
		Embeds:          []discordEmbed{emb},
	}
}

// discordDescription: spike window, top frame (or culprit), late-event note,
// deep link. Each on its own line.
func discordDescription(a Alert) string {
	var lines []string
	if a.Spike != nil {
		lines = append(lines, "**"+strconv.FormatInt(a.Spike.Count, 10)+" events in "+windowLabel(a.Spike.Window)+"** (threshold "+strconv.FormatInt(a.Spike.Threshold, 10)+")")
	}
	switch {
	case a.Event.TopFrame != "":
		lines = append(lines, "at `"+codeSpan(discordTruncatePlain(oneLine(a.Event.TopFrame), 300))+"`")
	case a.Issue.Culprit != "":
		lines = append(lines, "in `"+codeSpan(discordTruncatePlain(oneLine(a.Issue.Culprit), 300))+"`")
	}
	if a.Event.LateEvent {
		lines = append(lines, "⏳ "+LateEventNote)
	}
	if a.DeepLink != "" {
		lines = append(lines, a.DeepLink)
	}
	return strings.Join(lines, "\n")
}

// discordIssueFields builds inline embed fields ordered with the highest-signal
// mobile triage metadata first: Version, Platform, Level, Events, Users, Environment.
func discordIssueFields(a Alert) []discordField {
	var fields []discordField
	if rel := eventRelease(a); rel != "" {
		fields = append(fields, discordField{Name: "Version", Value: discordTruncateMarkdown(escapeMarkdown(rel), discordMaxFieldVal), Inline: true})
	} else {
		fields = append(fields, discordField{Name: "Version", Value: "none", Inline: true})
	}
	if name := strings.TrimSpace(a.Event.OS); name != "" {
		fields = append(fields, discordField{
			Name:   "Platform",
			Value:  discordTruncateMarkdown(withEmoji(platformEmoji(name), escapeMarkdown(osLabel(a.Event))), discordMaxFieldVal),
			Inline: true,
		})
	}
	if lvl := strings.TrimSpace(a.Issue.Level); lvl != "" {
		fields = append(fields, discordField{Name: "Level", Value: discordTruncateMarkdown(withEmoji(levelEmoji(lvl), escapeMarkdown(lvl)), discordMaxFieldVal), Inline: true})
	}
	fields = append(fields, discordField{Name: "Events", Value: strconv.FormatInt(a.Issue.Count, 10), Inline: true})
	if a.Issue.UserCount > 0 {
		fields = append(fields, discordField{Name: "Users", Value: strconv.FormatInt(a.Issue.UserCount, 10), Inline: true})
	}
	if env := strings.TrimSpace(a.Event.Environment); env != "" {
		fields = append(fields, discordField{Name: "Environment", Value: discordTruncateMarkdown(escapeMarkdown(env), discordMaxFieldVal), Inline: true})
	}
	return fields
}

func discordPlatformColor(osName string) int {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "ios", "ipados", "macos", "mac os x", "watchos", "tvos":
		return discordColorIOS
	case "android":
		return discordColorAndroid
	default:
		return 0
	}
}

func discordIssueColor(a Alert) int {
	if c := discordPlatformColor(a.Event.OS); c != 0 {
		return c
	}
	switch strings.ToLower(strings.TrimSpace(a.Issue.Level)) {
	case "warning":
		return discordColorWarning
	case "info", "debug":
		return discordColorInfo
	default:
		return discordColorRed
	}
}

// triggerEmoji is the leading indicator of the title.
func triggerEmoji(k Kind) string {
	switch k {
	case KindNewIssue:
		return "🆕"
	case KindRegressed:
		return "🔁"
	case KindSpike:
		return "📈"
	case KindTest:
		return "🧪"
	default:
		return ""
	}
}

// levelEmoji maps Sentry severity levels to visual indicators.
func levelEmoji(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "fatal":
		return "💀"
	case "error":
		return "❗"
	case "warning":
		return "⚠️"
	case "info":
		return "ℹ️"
	default:
		return ""
	}
}

// platformEmoji maps mobile OS names to visual indicators.
func platformEmoji(osName string) string {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "ios", "ipados", "macos", "mac os x", "watchos", "tvos":
		return "🍎"
	case "android":
		return "🤖"
	default:
		return ""
	}
}

// withEmoji prepends emoji and a single space when emoji is non-empty.
func withEmoji(emoji, text string) string {
	if emoji == "" {
		return text
	}
	if text == "" {
		return emoji
	}
	return emoji + " " + text
}

// sdkLabel names the SDK family: sentry.dart.flutter → Flutter.
func sdkLabel(sdk string) string {
	s := strings.ToLower(sdk)
	switch {
	case s == "":
		return ""
	case strings.Contains(s, "flutter"):
		return "Flutter"
	case strings.Contains(s, "dart"):
		return "Dart"
	case strings.Contains(s, "cocoa"):
		return "Cocoa"
	case strings.Contains(s, "android"):
		return "Android"
	case strings.Contains(s, "java"):
		return "Java"
	case strings.Contains(s, "native"):
		return "Native"
	default:
		return ""
	}
}

// escapeMarkdown backslash-escapes Discord Markdown so issue text cannot
// format, link or mention.
func escapeMarkdown(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '*', '_', '~', '`', '|', '>', '[', ']', '(', ')', '#', '<', '@':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// codeSpan makes s safe inside single backticks.
func codeSpan(s string) string { return strings.ReplaceAll(s, "`", "'") }

func discordTruncatePlain(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	if max == 1 {
		return "…"
	}
	return string(runes[:max-1]) + "…"
}

// discordTruncateMarkdown caps escaped Markdown at max runes without leaving a
// dangling escape backslash at the cut point.
func discordTruncateMarkdown(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	runes := []rune(s)[:max-1]
	// Drop a trailing odd backslash so the ellipsis isn't escaped.
	bs := 0
	for i := len(runes) - 1; i >= 0 && runes[i] == '\\'; i-- {
		bs++
	}
	if bs%2 == 1 {
		runes = runes[:len(runes)-1]
	}
	return string(runes) + "…"
}
