// Command groupeval replays crashlite's stored events through hachi's
// grouping and reports how well the partitions agree (M3-3 acceptance; reused
// by M3-8 / M5-1 as the replay comparison).
//
//	groupeval -dsn postgres://postgres:x@127.0.0.1:18213/crashlite
//	groupeval -dsn … -schema legacy_crashlite      # dump restored into hachi
//	groupeval -dsn … -dump-inputs dir/             # one Input JSON per event
//
// It only reads. The database code lives here, never in package grouping.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/grouping"
)

func main() {
	dsn := flag.String("dsn", "", "Postgres DSN of a restored crashlite dump")
	schema := flag.String("schema", "public", "schema holding crashlite's tables")
	since := flag.Duration("since", 0, "only events newer than this (0 = all)")
	dump := flag.String("dump-inputs", "", "write each event's Input + Result as JSON into this directory")
	asJSON := flag.Bool("json", false, "print the report as JSON")
	flag.Parse()
	if *dsn == "" {
		fmt.Fprintln(os.Stderr, "groupeval: -dsn is required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	events, err := load(ctx, *dsn, *schema, *since)
	if err != nil {
		fmt.Fprintln(os.Stderr, "groupeval:", err)
		os.Exit(1)
	}
	rep := grouping.Evaluate(events)
	if *dump != "" {
		if err := dumpInputs(*dump, events); err != nil {
			fmt.Fprintln(os.Stderr, "groupeval:", err)
			os.Exit(1)
		}
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return
	}
	printReport(os.Stdout, rep)
}

func load(ctx context.Context, dsn, schema string, since time.Duration) ([]grouping.EvalEvent, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	s := pgx.Identifier{schema}.Sanitize()
	merged := map[string]bool{}
	rows, err := conn.Query(ctx, `SELECT DISTINCT issue_id::text FROM `+s+`.issue_history WHERE event_type ILIKE 'merge%'`)
	if err != nil {
		return nil, fmt.Errorf("read issue_history: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		merged[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	q := `SELECT coalesce(e.event_id, e.id::text), p.slug, i.id::text, p.slug || '-' || i.short_number, i.title, e.payload::text
		FROM ` + s + `.events e
		JOIN ` + s + `.issues i ON i.id = e.issue_id
		JOIN ` + s + `.projects p ON p.id = e.project_id
		WHERE $1::timestamptz IS NULL OR e."timestamp" >= $1
		ORDER BY e."timestamp", e.id`
	var from *time.Time
	if since > 0 {
		t := time.Now().Add(-since)
		from = &t
	}
	rows, err = conn.Query(ctx, q, from)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	defer rows.Close()
	var out []grouping.EvalEvent
	for rows.Next() {
		var id, slug, issueID, short, title, payload string
		if err := rows.Scan(&id, &slug, &issueID, &short, &title, &payload); err != nil {
			return nil, err
		}
		in, err := grouping.ParseSentryEvent([]byte(payload))
		if err != nil {
			return nil, fmt.Errorf("event %s: %w", id, err)
		}
		out = append(out, grouping.EvalEvent{ID: id, Project: slug, Issue: short, Title: title, Input: in, Merged: merged[issueID]})
	}
	return out, rows.Err()
}

func printReport(w io.Writer, r grouping.EvalReport) {
	fmt.Fprintf(w, "events %d  issues %d  hachi fingerprints %d\n", r.Events, r.Issues, r.Fingerprints)
	fmt.Fprintf(w, "issue attribution %d/%d = %.2f%%\n", r.Correct, r.Events, 100*r.Rate)
	fmt.Fprintf(w, "merge errors %d  splits %d  titles equal %d/%d\n", len(r.MergeErrors), len(r.Splits), r.TitleMatches, r.Events)
	var vs []string
	for v, n := range r.ByVariant {
		vs = append(vs, fmt.Sprintf("%s=%d", v, n))
	}
	slices.Sort(vs)
	fmt.Fprintf(w, "variants %s\n", strings.Join(vs, " "))

	fmt.Fprintln(w, "\n== merge errors (one hachi fingerprint, several crashlite issues)")
	if len(r.MergeErrors) == 0 {
		fmt.Fprintln(w, "none")
	}
	for _, g := range r.MergeErrors {
		fmt.Fprintf(w, "- %s %s\n", g.Project, g.Key[:12])
		for _, is := range sortedKeys(g.Members) {
			fmt.Fprintf(w, "    %s ×%d  %s\n", is, g.Members[is], oneLine(g.Titles[is], 90))
		}
	}
	fmt.Fprintln(w, "\n== splits (one crashlite issue, several hachi fingerprints; harmless for migration)")
	if len(r.Splits) == 0 {
		fmt.Fprintln(w, "none")
	}
	for _, g := range r.Splits {
		note := ""
		if g.Merged {
			note = "  [manually merged in crashlite]"
		}
		fmt.Fprintf(w, "- %s ×%d fingerprints  %s%s\n", g.Key, len(g.Members), oneLine(g.Titles[g.Key], 80), note)
	}
	fmt.Fprintln(w, "\n== misattributed events")
	if len(r.Misses) == 0 {
		fmt.Fprintln(w, "none")
	}
	for _, m := range r.Misses {
		fmt.Fprintf(w, "- event %s  crashlite %s  → hachi maps to %s\n", m.Event.ID, m.Event.Issue, m.MappedIssue)
		fmt.Fprintf(w, "    crashlite title: %s\n", oneLine(m.Event.Title, 100))
		fmt.Fprintf(w, "    hachi title:     %s\n", oneLine(m.Result.Title, 100))
		fmt.Fprintf(w, "    mapped title:    %s\n", oneLine(m.MappedTitle, 100))
		fmt.Fprintf(w, "    variant %s  components:\n", m.Result.Variant)
		for _, c := range m.Result.Components {
			fmt.Fprintf(w, "      %s\n", oneLine(c, 120))
		}
	}
}

func dumpInputs(dir string, events []grouping.EvalEvent) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, ev := range events {
		b, err := json.MarshalIndent(struct {
			Issue  string          `json:"issue"`
			Title  string          `json:"title"`
			Input  grouping.Input  `json:"input"`
			Result grouping.Result `json:"result"`
		}{ev.Issue, ev.Title, ev.Input, grouping.Compute(ev.Input)}, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, ev.Issue+"_"+ev.ID+".json"), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func sortedKeys(m map[string]int) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func oneLine(s string, n int) string {
	return grouping.Truncate(strings.ReplaceAll(s, "\n", "⏎"), n)
}
