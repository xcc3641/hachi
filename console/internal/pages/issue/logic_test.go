package issue

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

func TestGroupFrames(t *testing.T) {
	app, sys := api.Frame{InApp: true}, api.Frame{}
	for _, c := range []struct {
		frames []api.Frame
		want   []FrameGroup
	}{
		{nil, nil},
		{[]api.Frame{sys}, []FrameGroup{{0, 1, false}}},
		{[]api.Frame{app, app}, []FrameGroup{{0, 1, true}, {1, 2, true}}},
		{[]api.Frame{app, sys, sys, sys, app, sys}, []FrameGroup{{0, 1, true}, {1, 4, false}, {4, 5, true}, {5, 6, false}}},
		{[]api.Frame{sys, sys, app}, []FrameGroup{{0, 2, false}, {2, 3, true}}},
	} {
		if got := GroupFrames(c.frames); !reflect.DeepEqual(got, c.want) {
			t.Errorf("GroupFrames: %v, want %v", got, c.want)
		}
	}
}

func TestFrameText(t *testing.T) {
	f := api.Frame{Function: "PaymentValidator.validateAmount", Filename: "lib/main.dart", Lineno: 11, Colno: 7, InApp: true}
	if FrameName(f) != "PaymentValidator.validateAmount" || FrameWhere(f) != "lib/main.dart:11:7" || FrameMissing(f) {
		t.Errorf("symbolicated: %q %q", FrameName(f), FrameWhere(f))
	}
	m := api.Frame{InstructionAddr: "0x7b60c0c71b", Package: "libapp.so", Symbolication: api.SymMissing}
	if FrameName(m) != "0x7b60c0c71b" || FrameWhere(m) != "libapp.so" || !FrameMissing(m) {
		t.Errorf("missing: %q %q", FrameName(m), FrameWhere(m))
	}
	if !FrameMissing(api.Frame{Symbolication: api.SymFailed}) || FrameName(api.Frame{}) != "<unknown>" {
		t.Error("failed / unknown")
	}
	libs := SystemLibs([]api.Frame{{Filename: "package:flutter/src/a.dart"}, {Filename: "dart:async/zone.dart"}, {Filename: "package:flutter/b.dart"}})
	if libs != "flutter, dart" {
		t.Errorf("SystemLibs = %q", libs)
	}
}

func TestChainsAndStackText(t *testing.T) {
	ev := api.CrashEvent{Exceptions: []api.Exception{
		{Type: "Cause", Value: "inner", Stacktrace: &api.Stacktrace{Frames: []api.Frame{{Function: "a"}}}},
		{Type: "StateError", Value: "Bad state", Stacktrace: &api.Stacktrace{Frames: []api.Frame{
			{Function: "main", Filename: "lib/main.dart", Lineno: 60, InApp: true},
			{Function: "_rootRun", Filename: "dart:async/zone.dart", Lineno: 1},
			{Function: "validate", Filename: "lib/main.dart", Lineno: 11, InApp: true},
		}}},
	}}
	ch := Chains(ev, crashfmt.FramesAll)
	if len(ch) != 2 || ch[0].Header != "StateError: Bad state" || ch[0].Frames[0].Function != "validate" || len(ch[0].Frames) != 3 {
		t.Fatalf("chains: %+v", ch)
	}
	if app := Chains(ev, crashfmt.FramesInApp); len(app[0].Frames) != 2 {
		t.Errorf("in-app: %d frames", len(app[0].Frames))
	}
	txt := StackText(ev, crashfmt.FramesAll)
	for _, want := range []string{"StateError: Bad state\n", "#0  * validate (lib/main.dart:11)", "#1    _rootRun (dart:async/zone.dart:1)", "Cause: inner\n"} {
		if !strings.Contains(txt, want) {
			t.Errorf("StackText lacks %q:\n%s", want, txt)
		}
	}
	msg := Chains(api.CrashEvent{Message: "export_unfinished"}, crashfmt.FramesAll)
	if len(msg) != 1 || msg[0].Header != "export_unfinished" || len(msg[0].Frames) != 0 {
		t.Errorf("message event: %+v", msg)
	}
}

func TestInline(t *testing.T) {
	for _, c := range []struct {
		a    api.AttachmentMeta
		want bool
	}{
		{api.AttachmentMeta{ContentType: "text/plain", Size: 799}, true},
		{api.AttachmentMeta{ContentType: "text/plain; charset=utf-8", Size: MaxInline}, true},
		{api.AttachmentMeta{ContentType: "text/plain", Size: MaxInline + 1}, false},
		{api.AttachmentMeta{ContentType: "application/json", Size: 10}, false},
		{api.AttachmentMeta{ContentType: "application/x-dmp", Size: 10}, false},
		{api.AttachmentMeta{ContentType: "", Size: 10}, false},
	} {
		if got := Inline(c.a); got != c.want {
			t.Errorf("Inline(%q, %d) = %v", c.a.ContentType, c.a.Size, got)
		}
	}
}

func TestTimelineWindow(t *testing.T) {
	ts := time.Date(2026, 11, 27, 23, 12, 0, 0, time.UTC).UnixMilli()
	from, to := TimelineWindow(ts)
	if to != ts+1 || from != ts-7*24*3600*1000 {
		t.Errorf("window [%d, %d) around %d", from, to, ts)
	}
	crash := api.TimelineItem{Kind: api.TimelineCrash, Crash: &api.TimelineCrashRef{EventID: "ABCDEF"}}
	if !IsAnchor(crash, "abcdef") || IsAnchor(crash, "other") || IsAnchor(api.TimelineItem{Kind: api.TimelineEvent}, "abcdef") {
		t.Error("IsAnchor")
	}
}

func TestDataAndContexts(t *testing.T) {
	data := map[string]json.RawMessage{"state": json.RawMessage(`"resumed"`), "count": json.RawMessage(`3`), "a": json.RawMessage(`{"x":1}`)}
	if got := DataSummary(data, 100); got != `a={"x":1} count=3 state=resumed` {
		t.Errorf("DataSummary = %q", got)
	}
	if got := DataSummary(data, 8); got != "a={\"x\":…" {
		t.Errorf("cut: %q", got)
	}
	rows := ContextRows(json.RawMessage(`{"type":"device","model":"Pixel 8 Pro","memory":{"free":12},"simulator":false}`))
	want := [][2]string{{"memory.free", "12"}, {"model", "Pixel 8 Pro"}, {"simulator", "false"}}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("ContextRows = %v", rows)
	}
	order := ContextOrder(map[string]json.RawMessage{"runtime": nil, "os": nil, "device": nil, "culture": nil})
	if !reflect.DeepEqual(order, []string{"device", "os", "culture", "runtime"}) {
		t.Errorf("ContextOrder = %v", order)
	}
	ev := api.CrashEvent{Contexts: map[string]json.RawMessage{"device": json.RawMessage(`{"model":"Pixel 8 Pro"}`), "os": json.RawMessage(`{"name":"Android","version":"17"}`)}}
	if got := Device(ev); got != "Pixel 8 Pro · Android 17" {
		t.Errorf("Device = %q", got)
	}
}

func TestHistory(t *testing.T) {
	if got := HistoryLabel(api.IssueHistoryEntry{Kind: "status_changed", FromStatus: api.StatusUnresolved, ToStatus: api.StatusResolved}); got != "状态 未解决 → 已解决" {
		t.Errorf("label %q", got)
	}
	if HistoryLabel(api.IssueHistoryEntry{Kind: "regressed"}) != "回归" || Actor("") != "系统" || Actor("cli:lake") != "cli:lake" {
		t.Error("regressed / actor")
	}
	evs := []api.CrashEventSummary{{EventID: "a"}, {EventID: "b"}}
	if EventIndex(evs, "B") != 1 || EventIndex(evs, "c") != -1 {
		t.Error("EventIndex")
	}
}

func TestExtractSnapshotAndReprocess(t *testing.T) {
	unhandled := false
	ev := api.CrashEvent{
		Release:     "com.example.app@2.7.2+42",
		Environment: "production",
		Tags:        map[string]string{"country": "JP", "device.model": "iPhone 16 Pro"},
		Contexts: map[string]json.RawMessage{
			"device": json.RawMessage(`{"name":"iPhone 16 Pro","model":"iPhone17,1"}`),
			"os":     json.RawMessage(`{"name":"iOS","version":"18.2"}`),
		},
		Exceptions: []api.Exception{{Mechanism: &api.Mechanism{Handled: &unhandled}}},
		Breadcrumbs: []api.Breadcrumb{
			{Message: "step 1"},
			{Message: "step 2"},
			{Message: "step 3"},
			{Message: "step 4"},
		},
	}
	snap := ExtractSnapshot(ev)
	if snap.Device != "iPhone 16 Pro" || snap.OS != "iOS 18.2" || snap.Release != "2.7.2+42" || snap.Country != "JP" {
		t.Errorf("snapshot fields = %+v", snap)
	}
	if snap.Handled == nil || *snap.Handled {
		t.Errorf("expected unhandled=false, got %v", snap.Handled)
	}
	if len(snap.RecentCrumbs) != 3 || snap.RecentCrumbs[0].Message != "step 2" || snap.RecentCrumbs[2].Message != "step 4" {
		t.Errorf("recent crumbs = %+v", snap.RecentCrumbs)
	}
	if got := ReprocessCommand("clipapp"); got != "hachi admin reprocess --project clipapp" {
		t.Errorf("ReprocessCommand = %q", got)
	}
}
