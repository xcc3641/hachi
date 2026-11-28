package ch_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/store/ch"
)

func ms(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("got %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want %q: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("props:\n got %s\nwant %s", got, want)
	}
}

func readEvents(t *testing.T, conn driver.Conn, final string) []ch.EventRow {
	t.Helper()
	rows, err := conn.Query(context.Background(), `SELECT project_id, toString(event_id), ts, client_ts, received_at, name, distinct_id, session_id,
platform, os, os_version, app_version, build, device_model, locale, environment, country, tz_offset, sdk,
toJSONString(props), import_source FROM events `+final+` ORDER BY ts, event_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []ch.EventRow
	for rows.Next() {
		var r ch.EventRow
		var tz *int16
		if err := rows.Scan(&r.ProjectID, &r.EventID, &r.TS, &r.ClientTS, &r.ReceivedAt, &r.Name, &r.DistinctID, &r.SessionID,
			&r.Platform, &r.OS, &r.OSVersion, &r.AppVersion, &r.Build, &r.DeviceModel, &r.Locale, &r.Environment, &r.Country, &tz, &r.SDK,
			&r.Props, &r.ImportSource); err != nil {
			t.Fatal(err)
		}
		if tz != nil {
			v := int(*tz)
			r.TZOffset = &v
		}
		r.TS, r.ClientTS, r.ReceivedAt = r.TS.UTC(), r.ClientTS.UTC(), r.ReceivedAt.UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInsertEventsRoundTrip(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	base := ms(time.Date(2026, 11, 20, 3, 4, 5, 678_000_000, time.UTC))
	tz := 540
	in := []ch.EventRow{
		{
			ProjectID: 7, EventID: "0f8e1d2c-3b4a-4596-8778-695a4b3c2d1e", TS: base, ClientTS: base.Add(-20 * time.Minute), ReceivedAt: base.Add(2 * time.Second),
			Name: "export_done", DistinctID: "user-1", SessionID: "s-1",
			Platform: "ios", OS: "iOS", OSVersion: "26.1", AppVersion: "1.5.1", Build: "27", DeviceModel: "iPhone17,1",
			Locale: "ja_JP", Environment: "production", Country: "JP", TZOffset: &tz, SDK: "hachi_flutter/0.1.0",
			Props:        `{"plan":"pro","n":3,"f":1.5,"ok":true,"day":"2026-11-27","utm":{"source":"asa"},"tags":["a","b"]}`,
			ImportSource: "",
		},
		{
			// No ctx, no props, history import; ClientTS zero → stored as TS.
			ProjectID: 7, EventID: "1f8e1d2c-3b4a-4596-8778-695a4b3c2d1e", TS: base.Add(time.Hour), ReceivedAt: base.Add(time.Hour),
			Name: "app_open", DistinctID: "user-2", ImportSource: "mixpanel",
		},
	}
	if err := ch.InsertEvents(ctx, conn, in); err != nil {
		t.Fatal(err)
	}
	got := readEvents(t, conn, "")
	if len(got) != 2 {
		t.Fatalf("got %d rows", len(got))
	}
	want := append([]ch.EventRow(nil), in...)
	want[1].ClientTS = want[1].TS
	for i := range want {
		sameJSON(t, got[i].Props, orEmpty(want[i].Props))
		got[i].Props, want[i].Props = "", ""
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("row %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}

	// Strings that look like dates stay strings (insert settings).
	var typ string
	if err := conn.QueryRow(ctx, `SELECT dynamicType(props.day) FROM events WHERE name = 'export_done'`).Scan(&typ); err != nil || typ != "String" {
		t.Errorf("props.day type = %q (%v), want String", typ, err)
	}
}

func orEmpty(p string) string {
	if p == "" {
		return "{}"
	}
	return p
}

func TestInsertEventsOutOfRangeNumber(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	now := ms(time.Now())
	err := ch.InsertEvents(ctx, conn, []ch.EventRow{{
		ProjectID: 1, EventID: "2f8e1d2c-3b4a-4596-8778-695a4b3c2d1e", TS: now, ReceivedAt: now, Name: "x", DistinctID: "d",
		Props: `{"huge":123456789012345678901234,"ok":1}`,
	}})
	if err != nil {
		t.Fatalf("one oversized number must not fail the batch: %v", err)
	}
	var huge string
	if err := conn.QueryRow(ctx, `SELECT props.huge.:String FROM events`).Scan(&huge); err != nil || huge != "123456789012345678901234" {
		t.Fatalf("huge = %q (%v)", huge, err)
	}
}

func TestInsertEventsDedupAndRollups(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	ts := ms(time.Date(2026, 11, 20, 14, 30, 0, 0, time.UTC)) // 23:30 JST
	row := ch.EventRow{ProjectID: 1, EventID: "3f8e1d2c-3b4a-4596-8778-695a4b3c2d1e", TS: ts, ReceivedAt: ts,
		Name: "screen_view", DistinctID: "anon-1", AppVersion: "1.5.1", Build: "27", Environment: "production", Platform: "ios",
		Props: `{"screen":"home","n":1}`}
	second := row
	second.ReceivedAt = ts.Add(time.Minute)
	other := row
	other.EventID, other.DistinctID, other.TS, other.ReceivedAt = "4f8e1d2c-3b4a-4596-8778-695a4b3c2d1e", "user-9", ts.Add(time.Hour), ts.Add(time.Hour)
	for _, batch := range [][]ch.EventRow{{row}, {second, other}} {
		if err := ch.InsertEvents(ctx, conn, batch); err != nil {
			t.Fatal(err)
		}
	}

	var raw, final uint64
	_ = conn.QueryRow(ctx, `SELECT count() FROM events`).Scan(&raw)
	_ = conn.QueryRow(ctx, `SELECT count() FROM events FINAL`).Scan(&final)
	if raw != 3 || final != 2 {
		t.Fatalf("count = %d, FINAL = %d; want 3, 2", raw, final)
	}
	got := readEvents(t, conn, "FINAL")
	if !got[0].ReceivedAt.Equal(second.ReceivedAt) {
		t.Errorf("FINAL kept received_at %v, want the newest %v", got[0].ReceivedAt, second.ReceivedAt)
	}

	// Rollups: re-delivery is counted again in event_names (by design) but
	// not in daily_users.
	var names uint64
	_ = conn.QueryRow(ctx, `SELECT sum(events) FROM event_names WHERE project_id = 1 AND name = 'screen_view'`).Scan(&names)
	if names != 3 {
		t.Errorf("event_names count = %d, want 3", names)
	}
	// 14:30 and 15:30 UTC fall on 11-20 and 11-21 in Tokyo, both on 11-20 in UTC.
	type day struct {
		d time.Time
		n uint64
	}
	for tz, want := range map[string][]uint64{"Asia/Tokyo": {1, 1}, "UTC": {2}} {
		rows, err := conn.Query(ctx, `SELECT toDate(hour, ?) AS d, uniqMerge(users) FROM daily_users WHERE project_id = 1 GROUP BY d ORDER BY d`, tz)
		if err != nil {
			t.Fatal(err)
		}
		var gotN []uint64
		for rows.Next() {
			var d day
			if err := rows.Scan(&d.d, &d.n); err != nil {
				t.Fatal(err)
			}
			gotN = append(gotN, d.n)
		}
		rows.Close()
		if !reflect.DeepEqual(gotN, want) {
			t.Errorf("daily_users in %s = %v, want %v", tz, gotN, want)
		}
	}

	rows, err := conn.Query(ctx, `SELECT key, type FROM property_keys WHERE project_id = 1 AND kind = 'event' AND name = 'screen_view' GROUP BY key, type ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	var keys [][2]string
	for rows.Next() {
		var k, ty string
		_ = rows.Scan(&k, &ty)
		keys = append(keys, [2]string{k, ty})
	}
	rows.Close()
	if want := [][2]string{{"n", "number"}, {"screen", "string"}}; !reflect.DeepEqual(keys, want) {
		t.Errorf("property_keys = %v, want %v", keys, want)
	}

	// Aliases + dictionary: anon-1 is identified as user-9 → one person.
	if err := ch.InsertAliases(ctx, conn, []ch.AliasRow{{ProjectID: 1, AnonID: "anon-1", DistinctID: "user-9", UpdatedAt: ts}}); err != nil {
		t.Fatal(err)
	}
	if err := ch.ReloadAliases(ctx, conn); err != nil {
		t.Fatal(err)
	}
	var people uint64
	if err := conn.QueryRow(ctx, `SELECT uniqExact(`+ch.PersonExpr+`) FROM events`).Scan(&people); err != nil || people != 1 {
		t.Fatalf("people = %d (%v), want 1", people, err)
	}
	if err := conn.QueryRow(ctx, `SELECT uniqExact(`+ch.PersonKeyExpr+`) FROM events`).Scan(&people); err != nil || people != 1 {
		t.Fatalf("people by key = %d (%v), want 1", people, err)
	}
	// A later alias row for the same anon id wins.
	if err := ch.InsertAliases(ctx, conn, []ch.AliasRow{{ProjectID: 1, AnonID: "anon-1", DistinctID: "user-10", UpdatedAt: ts.Add(time.Second)}}); err != nil {
		t.Fatal(err)
	}
	_ = ch.ReloadAliases(ctx, conn)
	var who string
	if err := conn.QueryRow(ctx, `SELECT `+ch.PersonOf("toInt64(1)", "'anon-1'")).Scan(&who); err != nil || who != "user-10" {
		t.Fatalf("anon-1 → %q (%v), want user-10", who, err)
	}
}

func TestInsertProfiles(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	t0 := ms(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	in := []ch.ProfileRow{
		{ProjectID: 1, DistinctID: "u1", Props: `{"plan":"pro","age":30}`, FirstSeen: t0, LastSeen: t0.Add(time.Hour), UpdatedAt: t0},
		{ProjectID: 1, DistinctID: "u2", Props: `{"plan":"free"}`, FirstSeen: t0, LastSeen: t0, UpdatedAt: t0},
	}
	if err := ch.InsertProfiles(ctx, conn, in); err != nil {
		t.Fatal(err)
	}
	// u1 updated, u2 deleted.
	upd := []ch.ProfileRow{
		{ProjectID: 1, DistinctID: "u1", Props: `{"plan":"free","age":31}`, FirstSeen: t0, LastSeen: t0.Add(2 * time.Hour), UpdatedAt: t0.Add(time.Minute)},
		{ProjectID: 1, DistinctID: "u2", Props: `{}`, FirstSeen: t0, LastSeen: t0, IsDeleted: true, UpdatedAt: t0.Add(time.Minute)},
	}
	if err := ch.InsertProfiles(ctx, conn, upd); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `SELECT project_id, distinct_id, toJSONString(props), first_seen, last_seen, is_deleted, updated_at FROM profiles FINAL ORDER BY distinct_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []ch.ProfileRow
	for rows.Next() {
		var r ch.ProfileRow
		var del uint8
		if err := rows.Scan(&r.ProjectID, &r.DistinctID, &r.Props, &r.FirstSeen, &r.LastSeen, &del, &r.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		r.IsDeleted = del == 1
		r.FirstSeen, r.LastSeen, r.UpdatedAt = r.FirstSeen.UTC(), r.LastSeen.UTC(), r.UpdatedAt.UTC()
		got = append(got, r)
	}
	if len(got) != 1 {
		t.Fatalf("FINAL rows = %d, want 1 (deleted profile hidden)", len(got))
	}
	sameJSON(t, got[0].Props, upd[0].Props)
	got[0].Props, upd[0].Props = "", ""
	if !reflect.DeepEqual(got[0], upd[0]) {
		t.Errorf("profile:\n got %+v\nwant %+v", got[0], upd[0])
	}

	var keys uint64
	_ = conn.QueryRow(ctx, `SELECT count() FROM (SELECT key FROM property_keys WHERE kind = 'person' GROUP BY key)`).Scan(&keys)
	if keys != 2 {
		t.Errorf("person property keys = %d, want 2 (plan, age)", keys)
	}
}
