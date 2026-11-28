package events

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
)

const sample = `{"v":1,"kind":"track","project_id":7,"id":"0f8fad5b-d9cb-469f-a165-70867728950e","ts":1795748400123,"client_ts":1795747200123,"received_at":1795748400950,"batch_id":"5b1f2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d","name":"export_done","distinct_id":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","session_id":"6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4","props":{"vip_active":true,"order_id":12345678901234567890,"duration_ms":1200, "f":1.50,"html":"<a&b>","nested":{"z":1, "a":[1,"x"]},"nil":null},"platform":"ios","os":"iOS","os_version":"18.1","app_version":"1.5.1","build":"27","device_model":"iPhone16,2","locale":"ja_JP","tz_offset":540,"sdk":"hachi_flutter/0.1.0","env":"production","country":"JP"}`

func TestToRowFields(t *testing.T) {
	rec, err := analytics.Decode([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	r, err := ToRow(rec)
	if err != nil {
		t.Fatal(err)
	}
	str := map[string][2]string{
		"EventID":      {r.EventID, "0f8fad5b-d9cb-469f-a165-70867728950e"},
		"Name":         {r.Name, "export_done"},
		"DistinctID":   {r.DistinctID, "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11"},
		"SessionID":    {r.SessionID, "6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4"},
		"Platform":     {r.Platform, "ios"},
		"OS":           {r.OS, "iOS"},
		"OSVersion":    {r.OSVersion, "18.1"},
		"AppVersion":   {r.AppVersion, "1.5.1"},
		"Build":        {r.Build, "27"},
		"DeviceModel":  {r.DeviceModel, "iPhone16,2"},
		"Locale":       {r.Locale, "ja_JP"},
		"Environment":  {r.Environment, "production"},
		"Country":      {r.Country, "JP"},
		"SDK":          {r.SDK, "hachi_flutter/0.1.0"},
		"ImportSource": {r.ImportSource, ""},
		// Values byte for byte (compacted), keys sorted, HTML not escaped,
		// the big integer keeps every digit, 1.50 is not normalised.
		"Props": {r.Props, `{"duration_ms":1200,"f":1.50,"html":"<a&b>","nested":{"z":1,"a":[1,"x"]},"nil":null,"order_id":12345678901234567890,"vip_active":true}`},
	}
	for f, v := range str {
		if v[0] != v[1] {
			t.Errorf("%s = %q, want %q", f, v[0], v[1])
		}
	}
	if r.ProjectID != 7 {
		t.Errorf("ProjectID = %d", r.ProjectID)
	}
	times := map[string][2]time.Time{
		"TS":         {r.TS, time.UnixMilli(1795748400123).UTC()},
		"ClientTS":   {r.ClientTS, time.UnixMilli(1795747200123).UTC()},
		"ReceivedAt": {r.ReceivedAt, time.UnixMilli(1795748400950).UTC()},
	}
	for f, v := range times {
		if !v[0].Equal(v[1]) || v[0].Location() != time.UTC {
			t.Errorf("%s = %v, want %v UTC", f, v[0], v[1])
		}
	}
	if r.TZOffset == nil || *r.TZOffset != 540 {
		t.Errorf("TZOffset = %v", r.TZOffset)
	}
	if r.TZOffset == rec.TZOffset {
		t.Error("TZOffset aliases the record's pointer")
	}
	if !json.Valid([]byte(r.Props)) {
		t.Error("props not valid JSON")
	}
	// Pure: the same record gives the same row (replays write identical rows).
	r2, _ := ToRow(rec)
	if r2.Props != r.Props || !r2.TS.Equal(r.TS) || !r2.ReceivedAt.Equal(r.ReceivedAt) {
		t.Error("ToRow not deterministic")
	}
}

func TestToRowEdges(t *testing.T) {
	base := func() analytics.Record {
		return analytics.Record{V: 1, Kind: analytics.KindTrack, ProjectID: 1, ID: "0f8fad5b-d9cb-469f-a165-70867728950e", TS: 1, ClientTS: 1, ReceivedAt: 2, Name: "e"}
	}
	r, err := ToRow(base())
	if err != nil {
		t.Fatal(err)
	}
	if r.Props != "" || r.TZOffset != nil || r.Platform != "" {
		t.Errorf("no ctx / props: %+v", r)
	}

	zero := 0
	rec := base()
	rec.TZOffset = &zero
	if r, _ := ToRow(rec); r.TZOffset == nil || *r.TZOffset != 0 {
		t.Errorf("tz 0 must stay 0, got %v", r.TZOffset)
	}
	huge := 40000
	rec.TZOffset = &huge
	if r, _ := ToRow(rec); r.TZOffset != nil {
		t.Errorf("tz %d must become unknown, got %v", huge, *r.TZOffset)
	}

	bad := map[string]func(*analytics.Record){
		"identify":   func(r *analytics.Record) { r.Kind = analytics.KindIdentify },
		"project 0":  func(r *analytics.Record) { r.ProjectID = 0 },
		"bad id":     func(r *analytics.Record) { r.ID = "nope" },
		"no name":    func(r *analytics.Record) { r.Name = "" },
		"bad prop":   func(r *analytics.Record) { r.Props = map[string]json.RawMessage{"k": json.RawMessage(`{"secret":`)} },
		"empty prop": func(r *analytics.Record) { r.Props = map[string]json.RawMessage{"k": nil} },
	}
	for name, mut := range bad {
		rec := base()
		mut(&rec)
		_, err := ToRow(rec)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if name == "identify" && !errors.Is(err, ErrNotTrack) {
			t.Errorf("identify: %v", err)
		}
		if name == "bad prop" && (strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), `"k"`)) {
			t.Errorf("error leaks property content: %v", err)
		}
	}
}
