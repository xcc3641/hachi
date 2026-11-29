package crashfmt

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestEventMarkdownHasNoLinks(t *testing.T) {
	ts := time.Date(2026, 11, 27, 12, 1, 0, 0, time.UTC).UnixMilli()
	ev := api.CrashEvent{
		EventID:     "fc6d8c0c43fc4630ad850ee518f1b9d0",
		ShortID:     "DEMO-23",
		TS:          ts,
		Level:       api.LevelError,
		Title:       "StateError: encoder already closed",
		Platform:    "other",
		Release:     "com.example.app@1.0.0+1",
		Environment: "production",
		Contexts: map[string]json.RawMessage{
			"os": json.RawMessage(`{"name":"iOS","version":"18.4"}`),
		},
		Exceptions: []api.Exception{{
			Type:  "StateError",
			Value: "encoder already closed",
			Stacktrace: &api.Stacktrace{Frames: []api.Frame{
				{Function: "VideoEncoder.close", Filename: "video_encoder.dart", Lineno: 88, InApp: true},
			}},
		}},
		Breadcrumbs: []api.Breadcrumb{{
			TS:       ts,
			Category: "export",
			Level:    api.LevelWarning,
			Message:  "encoder retry 1/3",
		}},
	}

	var buf bytes.Buffer
	EventMarkdown(&buf, ev, FramesInApp, time.UTC)
	got := buf.String()

	for _, want := range []string{
		"### DEMO-23 · StateError: encoder already closed",
		"| Issue | DEMO-23 |",
		"| Release | com.example.app@1.0.0+1 |",
		"VideoEncoder.close (video_encoder.dart:88)",
		"encoder retry 1/3",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markdown lacks %q:\n%s", want, got)
		}
	}
	for _, forbid := range []string{"| Link |", "hachi://", "http://", "https://"} {
		if strings.Contains(got, forbid) {
			t.Errorf("markdown must not contain %q:\n%s", forbid, got)
		}
	}
}
