package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xcc3641/hachi/internal/bundle"
	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi admin export bundle` / `hachi admin import bundle`: one project's
// events (and aliases) as a single compressed file, from one instance to
// another (internal/bundle).

func init() {
	importVerbs["bundle"] = runImportBundle
}

func runExportBundle(args []string) int {
	fl := flag.NewFlagSet("hachi admin export bundle", flag.ContinueOnError)
	project := fl.String("project", "", "project slug (required)")
	out := fl.String("out", "", "bundle file to write (required), e.g. clipapp-mixpanel.hachi.tar")
	from := fl.String("from", "", "first Tokyo day YYYY-MM-DD (default: the first event)")
	to := fl.String("to", "", "last Tokyo day YYYY-MM-DD, inclusive (default: the last event)")
	isrc := fl.String("import-source", "", "only rows with this import_source (mixpanel, umami, …; live = SDK events)")
	source := fl.String("source", "", "only one source: app or web")
	noAliases := fl.Bool("no-aliases", false, "leave the project's aliases out")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *project == "" || *out == "" {
		return fail(usageErr("--project and --out are required"))
	}
	f := bundle.Filter{From: *from, To: *to, ImportSource: *isrc, Source: api.Source(*source)}
	if _, _, err := f.Check(); err != nil {
		return fail(usageErr("%v", err))
	}
	path, err := filepath.Abs(*out)
	if err != nil {
		return fail(err)
	}
	if _, err := os.Stat(path); err == nil {
		return fail(usageErr("%s exists; pick another --out or remove it", path))
	}
	return withImportEnv(false, *asJSON, func(ctx context.Context, e *importEnv) (int, error) {
		rep, err := bundle.Export(ctx, bundle.ExportOptions{CH: e.ch, PG: e.pool, Slug: *project, Filter: f, Out: path,
			Aliases: !*noAliases, Hachi: gitSHA, Log: e.log})
		if err != nil {
			return 1, err
		}
		if *asJSON {
			return 0, printJSON(rep)
		}
		m := rep.Manifest
		fmt.Printf("wrote %s (%s) in %s\n", rep.Path, fmtBytes(rep.Bytes), fmtDur(rep.DurationMs))
		fmt.Printf("project %s (id %d), events %d, aliases %d, %s … %s\n", m.Project.Slug, m.Project.ID,
			m.Events.Rows, m.Aliases.Rows, orDash(m.MinTS), orDash(m.MaxTS))
		fmt.Printf("import_source: %s   source: %s\n", fmtSkips(m.ImportSources), fmtSources(m.Sources))
		var rows [][]string
		for _, w := range m.Weeks {
			rows = append(rows, []string{w.Week, i64(w.Rows)})
		}
		table("WEEK (JST, MON)\tROWS", rows)
		return 0, nil
	})
}

func runImportBundle(args []string) int {
	fl := flag.NewFlagSet("hachi admin import bundle", flag.ContinueOnError)
	file := fl.String("file", "", "bundle file (required)")
	project := fl.String("project", "", "target project slug, default the bundle's; slug:variant puts every row in that App variant (D34), slug: clears it")
	dry := fl.Bool("dry-run", false, "check the file and compare with this instance; write nothing")
	overwrite := fl.Bool("overwrite", false, "also write rows this instance already has (same event_id and day), replacing its copy; default: skip them")
	verify := fl.Bool("verify", false, "write nothing; exit 1 unless every bundle row is here (after an import)")
	batch := fl.Int("batch", bundle.DefaultBatchRows, "rows per ClickHouse insert (≤ 10000)")
	pause := fl.Duration("pause", bundle.DefaultPause, "sleep after each insert (0s = none)")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *file == "" {
		return fail(usageErr("--file is required"))
	}
	if *batch < 1 || *batch > 10000 {
		return fail(usageErr("--batch must be 1–10000"))
	}
	b, err := bundle.Open(*file)
	if err != nil {
		return fail(err)
	}
	target, err := bundle.TargetSlug(&b.Manifest, *project)
	if err != nil {
		return fail(usageErr("%v", err))
	}
	p := *pause
	if p == 0 {
		p = -1
	}
	return withImportEnv(false, *asJSON, func(ctx context.Context, e *importEnv) (int, error) {
		rep, err := bundle.Import(ctx, bundle.ImportOptions{CH: e.ch, PG: e.pool, File: b, Target: target,
			DryRun: *dry || *verify, Overwrite: *overwrite, BatchRows: *batch, Pause: p, Log: e.log})
		if rep != nil {
			if *asJSON {
				if perr := printJSON(rep); perr != nil {
					return 1, perr
				}
			} else {
				printBundleReport(b, rep, *verify)
			}
		}
		if err != nil {
			return 1, err
		}
		if *verify && rep.New != 0 {
			fmt.Fprintf(os.Stderr, "hachi: verify: %d bundle rows are not here\n", rep.New)
			return 1, nil
		}
		if !rep.OK {
			fmt.Fprintln(os.Stderr, "hachi: import: some weeks do not match the bundle (see DIFF)")
			return 1, nil
		}
		return 0, nil
	})
}

func printBundleReport(b *bundle.File, r *bundle.ImportReport, verify bool) {
	m := b.Manifest
	title := "import"
	switch {
	case verify:
		title = "verify (nothing written)"
	case r.DryRun:
		title = "dry run (nothing written)"
	}
	to := fmt.Sprintf("%s (id %d)", r.To.Slug, r.To.ID)
	if r.Variant != nil {
		to += fmt.Sprintf(", variant %q", *r.Variant)
	}
	fmt.Printf("%s: %s (%s, from %s id %d, exported %s) → %s\n", title, r.Path, fmtBytes(b.Size),
		r.From.Slug, r.From.ID, m.CreatedAt, to)
	fmt.Printf("filter: %s\n", fmtFilter(r.Filter))
	fmt.Printf("events %d (new here %d, already here %d), aliases %d", r.Rows, r.New, r.Rows-r.New, m.Aliases.Rows)
	if !r.DryRun {
		fmt.Printf(", inserted %d, skipped %d (already here), took %s", r.Inserted, r.Skipped, fmtDur(r.DurationMs))
	}
	fmt.Println()
	if len(r.Sources) > 0 {
		fmt.Println("sources added to the project:", strings.Join(r.Sources, ", "))
	}
	var rows [][]string
	for _, w := range r.Weeks {
		if r.DryRun {
			rows = append(rows, []string{w.Week, i64(w.Bundle), i64(w.Before), i64(w.Present), i64(w.Bundle - w.Present)})
		} else {
			rows = append(rows, []string{w.Week, i64(w.Bundle), i64(w.Before), i64(w.After), i64(w.Found), diffStr(w.Diff)})
		}
	}
	if r.DryRun {
		table("WEEK (JST, MON)\tBUNDLE\tHERE NOW\tALREADY HERE\tNEW", rows)
	} else {
		table("WEEK (JST, MON)\tBUNDLE\tBEFORE\tAFTER\tFOUND\tDIFF", rows)
	}
}

func fmtFilter(f bundle.Filter) string {
	var parts []string
	if f.From != "" || f.To != "" {
		parts = append(parts, fmt.Sprintf("days %s … %s (JST)", orDash(f.From), orDash(f.To)))
	}
	if f.ImportSource != "" {
		parts = append(parts, "import_source "+f.ImportSource)
	}
	if f.Source != "" {
		parts = append(parts, "source "+string(f.Source))
	}
	if len(parts) == 0 {
		return "all events"
	}
	return strings.Join(parts, ", ")
}

func fmtSources(m map[api.Source]int64) string {
	s := map[string]int64{}
	for k, v := range m {
		s[string(k)] = v
	}
	return fmtSkips(s)
}

func fmtBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
