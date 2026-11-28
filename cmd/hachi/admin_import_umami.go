package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/importer"
	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi admin import parquet|verify --source umami …` (M7-3): Umami history
// from data-lake's data/umami (raw/ + event_data/). The Mixpanel verbs
// stay as they are; this file routes --source umami to its own runners.
//

func init() {
	for verb, umami := range map[string]func([]string) int{"parquet": runImportUmami, "verify": runVerifyUmami} {
		next := importVerbs[verb]
		importVerbs[verb] = func(args []string) int {
			if sourceArg(args) == importer.SourceUmami {
				return umami(args)
			}
			return next(args)
		}
	}
}

// sourceArg finds --source / -source in args (both "x" and "=x" forms).
func sourceArg(args []string) string {
	for i, a := range args {
		k, v, eq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || k != "source" {
			continue
		}
		if eq {
			return v
		}
		if i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

type umamiFlags struct {
	source, dir, from, to, since string
	maps                         mapFlag
	asJSON                       bool
}

func (f *umamiFlags) register(fl *flag.FlagSet) {
	fl.StringVar(&f.source, "source", "", "umami")
	fl.StringVar(&f.dir, "dir", "", "data-lake data/umami (with raw/ and event_data/) or its raw/ directory")
	fl.Var(&f.maps, "map", "Umami website id or website name = hachi project slug (repeatable)")
	fl.StringVar(&f.from, "from", "", "first day YYYY-MM-DD (Tokyo, inclusive)")
	fl.StringVar(&f.to, "to", "", "last day YYYY-MM-DD (inclusive)")
	fl.StringVar(&f.since, "since", "", "<N>d: from the Tokyo day N days ago (= --from that day; 7d = 7 whole days + today)")
	fl.BoolVar(&f.asJSON, "json", false, "print JSON")
}

func (f *umamiFlags) days() ([]importer.UmamiDay, map[string]string, error) {
	if f.dir == "" {
		return nil, nil, usageErr("--dir is required")
	}
	if len(f.maps) == 0 {
		return nil, nil, usageErr("at least one --map <website id or name>=<hachi slug> is required")
	}
	if err := applySince(f.since, &f.from); err != nil {
		return nil, nil, err
	}
	for _, d := range []string{f.from, f.to} {
		if d == "" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, d); err != nil {
			return nil, nil, usageErr("bad day %q (want YYYY-MM-DD)", d)
		}
	}
	maps, err := parseMaps(f.maps)
	if err != nil {
		return nil, nil, err
	}
	lower := map[string]string{}
	for k, v := range maps {
		if isUUIDish(k) {
			k = strings.ToLower(k)
		}
		lower[k] = v
	}
	days, err := importer.ListUmamiDays(f.dir, f.from, f.to)
	if err != nil {
		return nil, nil, err
	}
	return days, lower, nil
}

func isUUIDish(s string) bool { return len(s) == 36 && strings.Count(s, "-") == 4 }

func runImportUmami(args []string) int {
	fl := flag.NewFlagSet("hachi admin import parquet --source umami", flag.ContinueOnError)
	var f umamiFlags
	f.register(fl)
	dry := fl.Bool("dry-run", false, "read and map only; print stats, write nothing (no database connection)")
	force := fl.Bool("force", false, "re-import days the checkpoint says are done")
	batch := fl.Int("batch", importer.DefaultBatchRows, "rows per ClickHouse insert (≤ 10000)")
	pause := fl.Duration("pause", importer.DefaultPause, "sleep after each insert batch (0s = none)")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *batch < 1 || *batch > 10000 {
		return fail(usageErr("--batch must be 1–10000"))
	}
	days, maps, err := f.days()
	if err != nil {
		return fail(err)
	}
	if len(days) == 0 {
		return fail(usageErr("no raw_YYYY-MM-DD.parquet in %s for the given range", f.dir))
	}
	return withImportEnv(*dry, f.asJSON, func(ctx context.Context, e *importEnv) (int, error) {
		targets, err := resolveTargets(ctx, e.pool, maps)
		if err != nil {
			return 1, err
		}
		p := *pause
		if p == 0 {
			p = -1
		}
		rep, err := importer.RunUmami(ctx, importer.UmamiOptions{CH: e.ch, PG: e.pool, Mapper: &importer.UmamiMapper{Targets: targets},
			Days: days, DryRun: *dry, Force: *force, BatchRows: *batch, Pause: p, Log: e.log})
		if rep != nil {
			if f.asJSON {
				if perr := printJSON(rep); perr != nil {
					return 1, perr
				}
			} else {
				var rows [][]string
				for _, d := range rep.Days {
					rows = append(rows, []string{d.Day, d.Status, i64(d.Rows), i64(d.Imported), fmtSkips(d.Skipped), i64(d.WithData), fmtDur(d.DurationMs)})
				}
				table("DAY (JST)\tSTATUS\tROWS\tIMPORTED\tSKIPPED\tWITH DATA\tTOOK", rows)
				fmt.Printf("\nrows %d, imported %d, unchanged days %d, skipped %s, took %s\n",
					rep.Rows, rep.Imported, rep.Unchanged, fmtSkips(rep.Skipped), fmtDur(rep.DurationMs))
				if len(rep.Projects) > 0 {
					fmt.Println("projects:", fmtSkips(rep.Projects))
				}
				if len(rep.Unmapped) > 0 {
					fmt.Println("unmapped websites (skipped):", fmtSkips(rep.Unmapped))
				}
			}
		}
		if err != nil {
			return 1, err
		}
		if !*dry {
			// The site's history makes it the project's web source (D33).
			for _, t := range targets {
				if _, err := e.pool.Exec(ctx, auth.AddSourceSQL, t.ID, string(api.SourceWeb)); err != nil {
					return 1, err
				}
			}
		}
		return 0, nil
	})
}

func runVerifyUmami(args []string) int {
	fl := flag.NewFlagSet("hachi admin import verify --source umami", flag.ContinueOnError)
	var f umamiFlags
	f.register(fl)
	recount := fl.Bool("recount", false, "re-read every day instead of using the checkpoint's counts")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	days, maps, err := f.days()
	if err != nil {
		return fail(err)
	}
	return withImportEnv(false, true, func(ctx context.Context, e *importEnv) (int, error) {
		targets, err := resolveTargets(ctx, e.pool, maps)
		if err != nil {
			return 1, err
		}
		rep, err := importer.VerifyUmami(ctx, importer.UmamiVerifyOptions{CH: e.ch, PG: e.pool,
			Mapper: &importer.UmamiMapper{Targets: targets}, Days: days, Recount: *recount})
		if err != nil {
			return 1, err
		}
		if f.asJSON {
			if err := printJSON(rep); err != nil {
				return 1, err
			}
		} else {
			var rows [][]string
			for _, d := range rep.Days {
				rows = append(rows, []string{d.Day, i64(d.FileRows), i64(d.Skipped), i64(d.Expected), i64(d.InCH), diffStr(d.Diff), orDash(d.Source)})
			}
			rows = append(rows, []string{"TOTAL", i64(rep.FileRows), i64(rep.Skipped), i64(rep.Expected), i64(rep.InCH), diffStr(rep.InCH - rep.Expected), ""})
			table("DAY (JST)\tFILE ROWS\tSKIPPED\tEXPECTED\tCLICKHOUSE\tDIFF\tFROM", rows)
		}
		if !rep.OK {
			fmt.Fprintln(os.Stderr, "hachi: verify: ClickHouse differs from the files")
			return 1, nil
		}
		return 0, nil
	})
}
