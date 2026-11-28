package main

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/store/ch"
)

type loadOpts struct {
	table   string // events_json | events_map | events_string | events (migration-managed)
	mode    string
	rows    int
	batch   int
	seed    uint64
	repeat  int // insert each generated batch this many times (dedup test), received_at shifted
	logEach int // print progress every N batches
	rate    int // rows per second cap (0 = as fast as possible), to mimic live ingest
}

// sdkName is constant for generated rows.
const sdkName = "hachi_flutter/0.1.0"

func runLoad(ctx context.Context, conn driver.Conn, o loadOpts) error {
	g := newGenerator(o.seed)
	wantMap := o.table != "events" && o.mode == modeMap
	wantJSON := !wantMap
	rows := make([]Row, o.batch)
	start := time.Now()
	var genDur, insDur time.Duration
	done := 0
	for b := 0; done < o.rows; b++ {
		n := min(o.batch, o.rows-done)
		if o.rate > 0 {
			if ahead := time.Duration(float64(done)/float64(o.rate)*float64(time.Second)) - time.Since(start); ahead > 0 {
				time.Sleep(ahead)
			}
		}
		t0 := time.Now()
		for i := range n {
			g.next(&rows[i], wantJSON, wantMap)
		}
		genDur += time.Since(t0)
		for rep := range max(o.repeat, 1) {
			if rep > 0 {
				for i := range n {
					rows[i].ReceivedAt = rows[i].ReceivedAt.Add(time.Minute)
				}
			}
			t1 := time.Now()
			var err error
			if o.table == "events" {
				err = insertEvents(ctx, conn, rows[:n])
			} else {
				err = insertVariant(ctx, conn, o.table, o.mode, rows[:n])
			}
			if err != nil {
				return fmt.Errorf("batch %d: %w", b, err)
			}
			insDur += time.Since(t1)
		}
		done += n
		if o.logEach > 0 && (b+1)%o.logEach == 0 {
			el := time.Since(start).Seconds()
			fmt.Printf("%s rows=%d elapsed=%.1fs rate=%.0f rows/s (insert-only %.0f rows/s)\n",
				time.Now().Format("15:04:05"), done, el, float64(done)/el, float64(done*max(o.repeat, 1))/insDur.Seconds())
		}
	}
	el := time.Since(start).Seconds()
	fmt.Printf("DONE table=%s rows=%d batch=%d repeat=%d elapsed=%.1fs overall=%.0f rows/s insert-only=%.0f rows/s gen=%.1fs\n",
		o.table, done, o.batch, o.repeat, el, float64(done*max(o.repeat, 1))/el, float64(done*max(o.repeat, 1))/insDur.Seconds(), genDur.Seconds())
	return nil
}

// syncInsert turns off server-side async inserts (on by default in this
// server profile) so each batch is one part, like the events consumer.
func syncInsert(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"async_insert": 0}))
}

func insertVariant(ctx context.Context, conn driver.Conn, table, mode string, rows []Row) error {
	b, err := conn.PrepareBatch(syncInsert(ctx), "INSERT INTO "+table+" ("+insertColumns()+")")
	if err != nil {
		return err
	}
	defer func() { _ = b.Abort() }()
	for i := range rows {
		r := &rows[i]
		u := r.U
		var props any
		if mode == modeMap {
			props = r.PropsMap
		} else {
			props = string(r.PropsJSON)
		}
		tz := u.tz
		if err := b.Append(r.ProjectID, r.EventID, r.TS, r.ClientTS, r.ReceivedAt, r.Name, r.DistinctID, r.SessionID,
			u.platform, u.os, u.osVersion, u.appVersion, u.build, u.device, u.locale, u.env, u.country, &tz, sdkName,
			props, r.Import); err != nil {
			return err
		}
	}
	return b.Send()
}

func insertEvents(ctx context.Context, conn driver.Conn, rows []Row) error {
	out := make([]ch.EventRow, len(rows))
	for i := range rows {
		r := &rows[i]
		u := r.U
		tz := int(u.tz)
		out[i] = ch.EventRow{
			ProjectID: r.ProjectID, EventID: r.EventID, TS: r.TS, ClientTS: r.ClientTS, ReceivedAt: r.ReceivedAt,
			Name: r.Name, DistinctID: r.DistinctID, SessionID: r.SessionID,
			Platform: u.platform, OS: u.os, OSVersion: u.osVersion, AppVersion: u.appVersion, Build: u.build,
			DeviceModel: u.device, Locale: u.locale, Environment: u.env, Country: u.country, TZOffset: &tz,
			SDK: sdkName, Props: string(r.PropsJSON), ImportSource: r.Import,
		}
	}
	return ch.InsertEvents(ctx, conn, out)
}

// runAliases writes one alias per user that has anonymous events.
func runAliases(ctx context.Context, conn driver.Conn) error {
	us := buildUsers()
	var out []ch.AliasRow
	now := time.Now().UTC()
	for i := range us {
		if us[i].anonID != "" {
			out = append(out, ch.AliasRow{ProjectID: us[i].project, AnonID: us[i].anonID, DistinctID: us[i].distinctID, UpdatedAt: now})
		}
	}
	if err := ch.InsertAliases(ctx, conn, out); err != nil {
		return err
	}
	fmt.Printf("aliases: %d rows\n", len(out))
	return nil
}
