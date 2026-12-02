package issue

import (
	"encoding/json"
	"fmt"
	"mime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

// The pure parts of the issue page.

// FrameGroup is a run of frames as the stack shows it: one in-app frame,
// or consecutive system frames folded together.
type FrameGroup struct {
	Start, End int // frames[Start:End]
	InApp      bool
}

// Len is the number of frames in the group.
func (g FrameGroup) Len() int { return g.End - g.Start }

// GroupFrames splits frames (crash site first) into groups: each in-app
// frame alone, consecutive system frames merged.
func GroupFrames(frames []api.Frame) []FrameGroup {
	var gs []FrameGroup
	for i := 0; i < len(frames); {
		j := i + 1
		if !frames[i].InApp {
			for j < len(frames) && !frames[j].InApp {
				j++
			}
		}
		gs = append(gs, FrameGroup{Start: i, End: j, InApp: frames[i].InApp})
		i = j
	}
	return gs
}

// FrameMissing says whether a frame is still without symbols.
func FrameMissing(f api.Frame) bool {
	return f.Symbolication == api.SymMissing || f.Symbolication == api.SymFailed
}

// FrameName is the frame's function, else its address.
func FrameName(f api.Frame) string {
	switch {
	case f.Function != "":
		return f.Function
	case f.InstructionAddr != "":
		return f.InstructionAddr
	}
	return "<unknown>"
}

// FrameWhere is file:line:col (or the module / binary) of a frame; a
// frame without symbols and without a file shows its image and address.
func FrameWhere(f api.Frame) string {
	loc := f.Filename
	for _, s := range []string{f.Module, f.AbsPath, f.Package} {
		if loc == "" {
			loc = s
		}
	}
	if loc != "" && f.Lineno > 0 {
		loc += ":" + strconv.Itoa(f.Lineno)
		if f.Colno > 0 {
			loc += ":" + strconv.Itoa(f.Colno)
		}
	}
	if loc == "" && f.InstructionAddr != "" && f.Function != "" {
		loc = f.InstructionAddr
	}
	return loc
}

func joinNonEmpty(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " @ " + b
}

// SystemLibs names the libraries of a run of system frames, as
// "dart:async, flutter".
func SystemLibs(frames []api.Frame) string {
	seen := map[string]bool{}
	var out []string
	for _, f := range frames {
		l := FrameWhere(f)
		l = strings.TrimPrefix(l, "package:")
		if k := strings.IndexAny(l, "/:"); k > 0 {
			l = l[:k]
		}
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
		if len(out) == 4 {
			out = append(out, "…")
			break
		}
	}
	return strings.Join(out, ", ")
}

// Chain is one exception of an event as the stack shows it: its header
// and its frames, crash site first. A message event without exceptions
// is one chain of its message and primary stack.
type Chain struct {
	Header string
	Frames []api.Frame
}

// Chains are the event's exceptions, the one thrown last first, in mode.
func Chains(ev api.CrashEvent, mode crashfmt.FrameMode) []Chain {
	var out []Chain
	for i := len(ev.Exceptions) - 1; i >= 0; i-- {
		e := ev.Exceptions[i]
		h := e.Type
		switch {
		case e.Type != "" && e.Value != "":
			h = e.Type + ": " + e.Value
		case e.Type == "":
			h = e.Value
		}
		out = append(out, Chain{Header: h, Frames: crashfmt.Frames(e.Stacktrace, mode, 0)})
	}
	if len(out) == 0 {
		h := ev.Message
		if h == "" {
			h = ev.Title
		}
		out = append(out, Chain{Header: h, Frames: crashfmt.Frames(crashfmt.PrimaryStack(ev), mode, 0)})
	}
	return out
}

// StackText is the stack as plain text: each exception and its frames,
// as the CLI prints them.
func StackText(ev api.CrashEvent, mode crashfmt.FrameMode) string {
	var b strings.Builder
	for _, ch := range Chains(ev, mode) {
		b.WriteString(ch.Header + "\n")
		for i, f := range ch.Frames {
			mark := " "
			if f.InApp {
				mark = "*"
			}
			fmt.Fprintf(&b, "  #%-2d %s %s\n", i, mark, crashfmt.FrameLine(f))
		}
	}
	return b.String()
}

// MaxInline is the largest attachment shown in the page.
const MaxInline = 256 << 10

// Inline says whether an attachment is shown in the page (text, at most
// MaxInline) rather than saved.
func Inline(a api.AttachmentMeta) bool {
	if a.Size > MaxInline || a.Size < 0 {
		return false
	}
	mt, _, err := mime.ParseMediaType(a.ContentType)
	if err != nil {
		return false
	}
	return strings.HasPrefix(mt, "text/")
}

// TimelineLimit is how many timeline items the page asks for.
const TimelineLimit = 50

// TimelineSpan is how far before the crash the timeline looks.
const TimelineSpan = 7 * 24 * time.Hour

// TimelineWindow is the [from, to) of the user timeline around a crash
// at ts: up to TimelineSpan before it, the crash itself included. The
// items come newest first, so the TimelineLimit the server keeps are the
// ones closest before the crash.
func TimelineWindow(ts int64) (from, to int64) {
	return ts - TimelineSpan.Milliseconds(), ts + 1
}

// IsAnchor says whether a timeline item is the crash the page shows.
func IsAnchor(it api.TimelineItem, eventID string) bool {
	return it.Kind == api.TimelineCrash && it.Crash != nil && strings.EqualFold(it.Crash.EventID, eventID)
}

// DataSummary is a breadcrumb's data as "k=v k=v", sorted, cut to n runes.
func DataSummary(data map[string]json.RawMessage, n int) string {
	if len(data) == 0 {
		return ""
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+scalar(data[k]))
	}
	return crashfmt.Truncate(strings.Join(parts, " "), n)
}

// scalar is a JSON value as text: strings unquoted, the rest as sent.
func scalar(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// ContextRows are the fields of one context (os, device, app …) as
// sorted key / value rows; nested objects are flattened as a.b.
func ContextRows(raw json.RawMessage) [][2]string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	var rows [][2]string
	var walk func(prefix string, m map[string]json.RawMessage)
	walk = func(prefix string, m map[string]json.RawMessage) {
		for k, v := range m {
			if k == "type" {
				continue
			}
			var sub map[string]json.RawMessage
			if json.Unmarshal(v, &sub) == nil {
				walk(prefix+k+".", sub)
				continue
			}
			rows = append(rows, [2]string{prefix + k, scalar(v)})
		}
	}
	walk("", m)
	sort.Slice(rows, func(i, j int) bool { return rows[i][0] < rows[j][0] })
	return rows
}

// ContextOrder lists an event's contexts: device, os, app first, then the
// others by name.
func ContextOrder(ctx map[string]json.RawMessage) []string {
	first := []string{"device", "os", "app"}
	var out []string
	for _, k := range first {
		if _, ok := ctx[k]; ok {
			out = append(out, k)
		}
	}
	var rest []string
	for k := range ctx {
		if k != "device" && k != "os" && k != "app" {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// ContextTitle names a context group.
func ContextTitle(k string) string {
	switch k {
	case "device":
		return "设备"
	case "os":
		return "系统"
	case "app":
		return "App"
	}
	return k
}

// HistoryLabel says what one history entry did.
func HistoryLabel(h api.IssueHistoryEntry) string {
	switch h.Kind {
	case "created":
		return "创建"
	case "regressed":
		return "回归"
	case "merged":
		return "合并"
	case "status_changed":
		return "状态 " + statusName(h.FromStatus) + " → " + statusName(h.ToStatus)
	}
	return h.Kind
}

func statusName(s api.IssueStatus) string {
	switch s {
	case api.StatusUnresolved:
		return "未解决"
	case api.StatusResolved:
		return "已解决"
	case api.StatusIgnored:
		return "已忽略"
	case api.StatusRegressed:
		return "回归"
	case "":
		return "—"
	}
	return string(s)
}

// Actor is who made a history entry; the pipeline when empty.
func Actor(a string) string {
	if a == "" {
		return "系统"
	}
	return a
}

// EventIndex is the place of eventID among evs, -1 when absent.
func EventIndex(evs []api.CrashEventSummary, eventID string) int {
	for i, e := range evs {
		if strings.EqualFold(e.EventID, eventID) {
			return i
		}
	}
	return -1
}

// Device is the device and OS of an event, as "Pixel 8 Pro · Android 17".
func Device(ev api.CrashEvent) string {
	var d struct{ Model, Family, Name string }
	var o struct{ Name, Version string }
	if raw, ok := ev.Contexts["device"]; ok {
		_ = json.Unmarshal(raw, &d)
	}
	if raw, ok := ev.Contexts["os"]; ok {
		_ = json.Unmarshal(raw, &o)
	}
	dev := d.Model
	if dev == "" {
		dev = d.Family
	}
	if dev == "" {
		dev = d.Name
	}
	os := strings.TrimSpace(o.Name + " " + o.Version)
	switch {
	case dev != "" && os != "":
		return dev + " · " + os
	case dev != "":
		return dev
	}
	return os
}

// EventSnapshot holds the high-signal crash-scene facts surfaced directly in
// the right-hand snapshot rail beside the stacktrace so the developer never
// has to flip tabs just to see the device, OS, country, handled state, or
// last few breadcrumbs before the crash.
type EventSnapshot struct {
	Device       string
	OS           string
	Release      string
	Environment  string
	Country      string
	Handled      *bool
	RecentCrumbs []api.Breadcrumb
}

// ExtractSnapshot pulls the highest-signal crash context from ev.
func ExtractSnapshot(ev api.CrashEvent) EventSnapshot {
	var snap EventSnapshot
	snap.Environment = ev.Environment
	if ev.Release != "" {
		if i := strings.LastIndexByte(ev.Release, '@'); i >= 0 {
			snap.Release = ev.Release[i+1:]
		} else {
			snap.Release = ev.Release
		}
	}
	var d struct{ Name, Model, Family string }
	if raw, ok := ev.Contexts["device"]; ok {
		_ = json.Unmarshal(raw, &d)
	}
	snap.Device = firstNonEmpty(d.Name, ev.Tags["device.model"], d.Model, d.Family)

	var o struct{ Name, Version string }
	if raw, ok := ev.Contexts["os"]; ok {
		_ = json.Unmarshal(raw, &o)
	}
	osName := firstNonEmpty(o.Name, ev.Tags["os.name"])
	osVer := firstNonEmpty(o.Version, ev.Tags["os.version"])
	snap.OS = strings.TrimSpace(osName + " " + osVer)

	snap.Country = firstNonEmpty(ev.Tags["country"], ev.Tags["geo.country_code"])

	for i := len(ev.Exceptions) - 1; i >= 0; i-- {
		if m := ev.Exceptions[i].Mechanism; m != nil && m.Handled != nil {
			v := *m.Handled
			snap.Handled = &v
			break
		}
	}
	if snap.Handled == nil {
		switch strings.ToLower(ev.Tags["handled"]) {
		case "no", "false":
			v := false
			snap.Handled = &v
		case "yes", "true":
			v := true
			snap.Handled = &v
		}
	}

	if n := len(ev.Breadcrumbs); n > 0 {
		start := max(0, n-3)
		snap.RecentCrumbs = append([]api.Breadcrumb(nil), ev.Breadcrumbs[start:]...)
	}
	return snap
}

func firstNonEmpty(vs ...string) string {
	for _, s := range vs {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

// ReprocessCommand builds the exact hachi CLI command to re-symbolicate events
// after uploading missing debug files.
func ReprocessCommand(project string) string {
	if project == "" {
		return "hachi admin reprocess"
	}
	return "hachi admin reprocess --project " + project
}
