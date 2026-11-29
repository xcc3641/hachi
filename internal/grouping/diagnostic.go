package grouping

import (
	"regexp"
	"strings"
)

// OS diagnostics reported as messages (MetricKit, captured by the app and
// sent with captureMessage) carry values that change on every occurrence:
// the process id, the scene UUID, CPU and thermal statistics, the hang
// duration. Grouped on the rendered text, every occurrence of the same
// watchdog kill would open an issue of its own. diagnosticMessage reduces
// such a message to what names the problem: the termination domain, the
// error code and the first line of the explanation without process ids and
// numbers. Other messages are left alone (crashlite keeps ids apart, and an
// existing message issue must not split).

var (
	rbsContext = regexp.MustCompile(`<RBSTerminateContext\|([^\n]*)`)
	rbsDomain  = regexp.MustCompile(`\bdomain:(\S+)`)
	rbsCode    = regexp.MustCompile(`\bcode:(\S+)`)
	// The explanation runs to the end of its line, or to the next field
	// when the context is printed on one line.
	rbsExplanation = regexp.MustCompile(`\bexplanation:(.*?)(?:\s+reportType:|\s+maxTerminationResistance:|>?\s*$)`)
	// A process: "app<com.example.app>:33645", "[app<com.example.app(UUID)>:14200]",
	// "application<…>:12", "<com.example.app>:7".
	processToken = regexp.MustCompile(`\[?[A-Za-z]*<[^<>\n]*>:\d+\]?`)
	uuidToken    = regexp.MustCompile(`\b[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\b`)
	numberToken  = regexp.MustCompile(`\d+(?:\.\d+)?`)
	spaces       = regexp.MustCompile(`\s+`)
)

const metricKitHang = "MetricKit hang"

// diagnosticMessage returns the grouping key and the issue title of a
// message that is an OS diagnostic; ok is false for any other message.
func diagnosticMessage(msg string) (key, title string, ok bool) {
	msg = strings.TrimSpace(msg)
	if m := rbsContext.FindStringSubmatchIndex(msg); m != nil {
		return terminateContext(strings.TrimSpace(msg[:m[0]]), msg[m[2]:m[3]])
	}
	// "MetricKit hang 3.52 sec": one issue per hang, not per duration.
	if rest, found := strings.CutPrefix(msg, metricKitHang); found && (rest == "" || rest[0] == ' ') {
		return metricKitHang, metricKitHang, true
	}
	return "", "", false
}

// terminateContext handles the first line of a RunningBoard termination
// reason: "domain:10 code:0x8BADF00D explanation:[app<…>:33645] Failed to
// terminate gracefully after 5.0s"; the lines after it (ProcessState,
// WatchdogCPUStatistics, ThermalInfo, …) differ per occurrence and do not
// count.
func terminateContext(prefix, line string) (key, title string, ok bool) {
	var domain, code, expl string
	if m := rbsDomain.FindStringSubmatch(line); m != nil {
		domain = m[1]
	}
	if m := rbsCode.FindStringSubmatch(line); m != nil {
		code = strings.ToUpper(m[1])
		if rest, hex := strings.CutPrefix(code, "0X"); hex {
			code = "0x" + rest
		}
	}
	if m := rbsExplanation.FindStringSubmatch(line); m != nil {
		expl = uuidToken.ReplaceAllString(m[1], "")
		expl = processToken.ReplaceAllString(expl, "")
		expl = strings.TrimSpace(spaces.ReplaceAllString(expl, " "))
	}
	key = strings.Join([]string{
		"rbs", prefix, "domain:" + domain, "code:" + code,
		"explanation:" + numberToken.ReplaceAllString(expl, "#"),
	}, "|")
	title = strings.Join(nonEmpty(prefix, code, expl), " ")
	if title == prefix { // nothing but the prefix: keep the reason readable
		title = strings.TrimSpace(prefix + " " + strings.TrimSpace(line))
	}
	return key, title, true
}

func nonEmpty(ss ...string) []string {
	out := ss[:0:0]
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
