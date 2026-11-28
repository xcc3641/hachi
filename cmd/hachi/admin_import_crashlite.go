package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/importer"
	"github.com/xcc3641/hachi/internal/importer/crashlite"
	"github.com/xcc3641/hachi/internal/store/pg"
)

// `hachi admin import crashlite` (M5-1) and `crashlite-verify` (M3-8). The
// dump is restored into the legacy_crashlite schema first by
// scripts/import-crashlite.sh (needs pg_restore, which lives in the Postgres
// container).
func init() {
	importVerbs["crashlite"] = runImportCrashlite
	importVerbs["crashlite-verify"] = runImportCrashliteVerify
}

func withPG(fn func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error) int {
	cfg, err := config.Load()
	if err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := pg.Open(ctx, cfg.PGDSN)
	if err != nil {
		return fail(err)
	}
	defer pool.Close()
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = pg.Ping(pctx, pool)
	cancel()
	if err != nil {
		return fail(fmt.Errorf("postgres unreachable: %w", err))
	}
	if err := fn(ctx, cfg, pool); err != nil {
		return fail(err)
	}
	return 0
}

func runImportCrashlite(args []string) int {
	fl := flag.NewFlagSet("hachi admin import crashlite", flag.ContinueOnError)
	tarPath := fl.String("data-tar", "", "crashlite-data-*.tar.gz to copy symbol files and attachments from (streamed)")
	dir := fl.String("data-dir", "", "unpacked crashlite /data directory to copy from (instead of --data-tar)")
	events := fl.String("events", "all", "crash events to import: all | none | <days>d")
	sinceFlag := fl.String("since", "", "<N>d: only issues seen, events and attachments since the Tokyo midnight N days ago (7d = 7 whole days + today); "+
		"projects, keys, tokens, releases and counters stay whole")
	symbols := fl.String("symbols", "", "all | subset (default: subset with --since, else all): subset = referenced by in-scope events + each project's --symbol-batches newest upload batches")
	batches := fl.Int("symbol-batches", crashlite.DefaultSymbolBatches, "upload batches per project the symbol subset keeps whole")
	dry := fl.Bool("dry-run", false, "run the conversion in a transaction and roll it back; copy nothing")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *tarPath != "" && *dir != "" {
		return fail(usageErr("--data-tar and --data-dir are exclusive"))
	}
	opt, err := crashliteScope(fl, *sinceFlag, *events, *symbols, *batches, time.Now())
	if err != nil {
		return fail(err)
	}
	return withPG(func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error {
		opt.DryRun, opt.DataDir, opt.SourceTar, opt.SourceDir = *dry, cfg.DataDir, *tarPath, *dir
		rep, err := crashlite.Import(ctx, pool, opt)
		if *asJSON {
			if perr := printJSON(rep); perr != nil {
				return perr
			}
			return err
		}
		printCrashliteImport(rep)
		return err
	})
}

// crashliteScope turns --since / --events / --symbols into import options.
// --since sets the scope and the event window; with it --events may only be
// none (issues and symbols without events).
func crashliteScope(fl *flag.FlagSet, since, events, symbols string, batches int, now time.Time) (crashlite.Options, error) {
	var opt crashlite.Options
	eventsSet := false
	fl.Visit(func(f *flag.Flag) { eventsSet = eventsSet || f.Name == "events" })
	if since == "" {
		s, include, err := crashlite.EventsWindow(events, now)
		if err != nil {
			return opt, usageErr("%v", err)
		}
		opt.Events, opt.Since = include, s
	} else {
		t, err := importer.ParseSince(since, now, importer.Tokyo())
		if err != nil {
			return opt, usageErr("%v", err)
		}
		if eventsSet && events != "none" {
			return opt, usageErr("--since sets the event window; drop --events (only --events none goes with it)")
		}
		opt.Scope, opt.Since, opt.Events = t, t, !eventsSet
	}
	switch symbols {
	case "":
		opt.SymbolSubset = since != ""
	case "all":
	case "subset":
		if since == "" {
			return opt, usageErr("--symbols subset needs --since")
		}
		opt.SymbolSubset = true
	default:
		return opt, usageErr("--symbols %q: want all or subset", symbols)
	}
	if batches < 0 {
		return opt, usageErr("--symbol-batches must be ≥ 0")
	}
	opt.SymbolBatches = batches
	return opt, nil
}

func printCrashliteImport(rep crashlite.Report) {
	var rows [][]string
	for _, t := range rep.Tables {
		rows = append(rows, []string{t.Step, strconv.FormatInt(t.Rows, 10)})
	}
	e := rep.Events
	rows = append(rows,
		[]string{"crash_events", fmt.Sprintf("%d (scanned %d, existing %d, bad %d, no issue %d)", e.Inserted, e.Scanned, e.Existing, e.Bad, e.NoIssue)},
		[]string{"hachi fingerprints", fmt.Sprintf("%d (distinct %d, existing %d, conflicts %d)",
			rep.Fingerprints.Registered, rep.Fingerprints.Distinct, rep.Fingerprints.Existing, len(rep.Fingerprints.Conflicts))},
		[]string{"issue culprits", strconv.Itoa(rep.Culprits)})
	if rep.IssuesOutOfScope > 0 {
		rows = append(rows, []string{"issues before --since (not imported)", strconv.FormatInt(rep.IssuesOutOfScope, 10)})
	}
	table("STEP\tROWS", rows)
	for _, c := range rep.Fingerprints.Conflicts {
		fmt.Printf("conflict: %s kept by %s, %d event(s) of %s also produce it: %s\n", c.Fingerprint[:12], c.Kept, c.Events, c.Lost, c.Reason)
	}
	if f := rep.Files; f != nil {
		fmt.Printf("attachments (index %d) from %s: copy %d (%d bytes), skip %d, missing %d\n",
			rep.FileIndex, f.Source, f.Copied, f.CopiedBytes, f.Skipped, f.Missing)
	} else {
		fmt.Printf("attachments: index %d, nothing copied (no --data-tar / --data-dir)\n", rep.FileIndex)
	}
	if s := rep.Symbols; s != nil && s.Subset != nil {
		u := s.Subset
		fmt.Printf("symbol subset since %s: %d of %d crashlite rows (%d bytes; %d referenced by %d events, %d distinct refs; latest %d upload batches per project)\n",
			u.Since.Format(time.RFC3339), u.Selected, u.Index, u.SelectedBytes, u.ByReference, u.Events, u.Referenced, u.Batches)
	}
	if s := rep.Symbols; s != nil && s.NotImported {
		fmt.Printf("symbols: not imported (index %d; no --data-tar / --data-dir)\n", s.Index)
	} else if s != nil {
		p := s.Plan
		fmt.Printf("symbols (index %d) from %s: stored %d, existing %d, ignored %d (%d bytes), missing %d, sha1 mismatch %d\n",
			s.Index, s.Source, s.Stored, s.Existing, s.Ignored, p.IgnoredBytes, s.Missing, s.ChecksumMismatch)
		fmt.Printf("symbols on disk: %d bytes for %d unique files (%d bytes before compression; dedup saved %d bytes)\n",
			p.StoredBytes, p.KeptFiles, p.KeptBytes, p.DuplicateBytes)
		for _, f := range p.Ignored {
			fmt.Printf("ignored: %s %s %d bytes %s %s\n", f.Kind, f.DebugID, f.Bytes, f.Reason, f.SONAME)
		}
	}
	mode := "written"
	if rep.DryRun {
		mode = "would write (dry run, rolled back)"
	}
	fmt.Printf("total rows %s: %d\n", mode, rep.Written())
}

func runImportCrashliteVerify(args []string) int {
	fl := flag.NewFlagSet("hachi admin import crashlite-verify", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	noFiles := fl.Bool("no-files", false, "skip the disk checks under HACHI_DATA_DIR")
	sinceFlag := fl.String("since", "", "<N>d: check only what `import crashlite --since <N>d` brings (same day count)")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	var since time.Time
	if *sinceFlag != "" {
		t, err := importer.ParseSince(*sinceFlag, time.Now(), importer.Tokyo())
		if err != nil {
			return fail(usageErr("%v", err))
		}
		since = t
	}
	code := 0
	rc := withPG(func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error {
		dataDir := cfg.DataDir
		if *noFiles {
			dataDir = ""
		}
		rep, err := crashlite.Verify(ctx, pool, dataDir, since)
		if err != nil {
			return err
		}
		if !rep.OK {
			code = 1
		}
		if *asJSON {
			return printJSON(rep)
		}
		var rows [][]string
		for _, c := range rep.Checks {
			mark := "ok"
			if !c.OK {
				mark = "DIFF"
			}
			rows = append(rows, []string{c.Project, c.Item, c.Legacy, c.Hachi, mark})
		}
		table("PROJECT\tITEM\tCRASHLITE\tHACHI\t", rows)
		for _, d := range rep.Diffs {
			fmt.Printf("diff %s %s %s: crashlite %q hachi %q\n", d.Project, d.Key, d.Field, d.Legacy, d.Hachi)
		}
		r := rep.Replay
		fmt.Printf("replay: %d/%d events back to their issue = %.2f%% (gate %.0f%%); grouping alone %.2f%%, merge errors %d, splits %d\n",
			r.Matched, r.Events, 100*r.Rate, 100*crashlite.Gate, 100*r.AlgorithmRate, r.MergeErrors, r.Splits)
		for _, m := range r.Misses {
			fmt.Printf("  miss %s event %s in %s → %s: %s\n", m.Project, m.EventID, m.Issue, orDash(m.MappedTo), m.Reason)
		}
		fmt.Printf("verify: %s\n", map[bool]string{true: "OK", false: "DIFFERENCES"}[rep.OK])
		return nil
	})
	if rc != 0 {
		return rc
	}
	return code
}
