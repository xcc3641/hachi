package crashapi

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestEventTags(t *testing.T) {
	cases := []struct {
		raw  string
		want map[string]string
	}{
		{``, nil},
		{`null`, nil},
		{`{"a":"x","n":3,"b":true,"z":null,"":"k"," pad ":" v "}`, map[string]string{"a": "x", "n": "3", "b": "true", "pad": "v"}},
		{`[["a","x"],["n",3],["bad"],["z",null],[1,"no"]]`, map[string]string{"a": "x", "n": "3"}},
		{`"nope"`, map[string]string{}},
		{`{broken`, map[string]string{}},
	}
	for _, c := range cases {
		if got := EventTags(json.RawMessage(c.raw)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.raw, got, c.want)
		}
	}
}

func TestCountTags(t *testing.T) {
	evs := []TagEvent{
		{Tags: json.RawMessage(`{"writer":"failed","os":"iOS 18.4 (override)"}`), Release: "r2", Level: "error", OS: "iOS 18.4", Device: "iPhone15,2"},
		{Tags: json.RawMessage(`[["writer","failed"]]`), Release: "r2", Environment: "production", Level: "error", OS: "iOS 18.4", Device: "iPhone16,1"},
		{Release: "r1", Level: "warning", OS: "Android 15", Device: "iPhone15,2"},
	}
	got := CountTags(evs, 1)
	want := api.IssueTagsResponse{Events: 3, Tags: []api.IssueTag{
		{Key: "device", Total: 3, Values: []api.IssueTagValue{{Value: "iPhone15,2", Count: 2}}},
		{Key: "environment", Total: 1, Values: []api.IssueTagValue{{Value: "production", Count: 1}}},
		{Key: "level", Total: 3, Values: []api.IssueTagValue{{Value: "error", Count: 2}}},
		// The event's own os tag wins over the column; ties sort by value.
		{Key: "os", Total: 3, Values: []api.IssueTagValue{{Value: "Android 15", Count: 1}}},
		{Key: "release", Total: 3, Values: []api.IssueTagValue{{Value: "r2", Count: 2}}},
		{Key: "writer", Total: 2, Values: []api.IssueTagValue{{Value: "failed", Count: 2}}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if empty := CountTags(nil, 10); empty.Events != 0 || empty.Tags == nil || len(empty.Tags) != 0 {
		t.Errorf("empty: %+v", empty)
	}
}

func TestTagValueLimit(t *testing.T) {
	for in, want := range map[int]int{0: 10, 1: 1, 50: 50} {
		if got, err := TagValueLimit(in); err != nil || got != want {
			t.Errorf("%d: %d %v", in, got, err)
		}
	}
	for _, bad := range []int{-1, 51} {
		if _, err := TagValueLimit(bad); err == nil {
			t.Errorf("%d: no error", bad)
		}
	}
}
