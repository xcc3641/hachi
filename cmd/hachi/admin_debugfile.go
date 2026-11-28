package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/importer"
	"github.com/xcc3641/hachi/internal/importer/crashlite"
	"github.com/xcc3641/hachi/third_party/dartsym"
)

// `hachi admin debugfile put|list|stats|rm`: the server-side bypass of the
// sentry-cli upload API (M3-2) for acceptance runs and operations. It writes
// the same store the upload API does (debugfiles.Store.Put).
func init() {
	registerAdmin("debugfile", "put | list | stats | rm | plan debug files (symbols, obfuscation maps, ProGuard mappings)", func(args []string) int {
		return subcommands("debugfile", args, map[string]func([]string) int{
			"put":   adminDebugfilePut,
			"list":  adminDebugfileList,
			"stats": adminDebugfileStats,
			"rm":    adminDebugfileRm,
			"plan":  adminDebugfilePlan,
		})
	})
}

func adminDebugfilePut(args []string) int {
	fl := flag.NewFlagSet("debugfile put", flag.ContinueOnError)
	slug := fl.String("project", "", "project slug (required)")
	kind := fl.String("kind", "", "dart_elf | dsym | dart_symbol_map | proguard (default: detected from the file)")
	debugID := fl.String("debug-id", "", "debug id (default: read from a dart_elf / dsym file; required otherwise)")
	asJSON := fl.Bool("json", false, "print JSON")
	force := fl.Bool("force", false, "store even a file the upload API would ignore (not a Dart symbol file, DWARF too large)")
	pos, ok := parseFlags(fl, args)
	if !ok {
		return 2
	}
	if *slug == "" || len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hachi admin debugfile put --project <slug> [--kind <kind>] [--debug-id <id>] [--force] <file>")
		return 2
	}
	path := pos[0]
	return withCrashStore(func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error {
		p, err := lookupProjectSlug(ctx, pool, *slug)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		k := debugfiles.Kind(*kind)
		if k == "" {
			head := make([]byte, 4096)
			n, _ := f.ReadAt(head, 0)
			var ok bool
			if k, ok = debugfiles.Detect(head[:n]); !ok {
				return usageErr("%s: cannot tell the kind, pass --kind", path)
			}
		}
		if !k.Valid() {
			return usageErr("--kind %q: want dart_elf, dsym, dart_symbol_map or proguard", *kind)
		}
		if v := debugfiles.Classify(filepath.Base(path), k, f, debugfiles.FilterFromEnv(os.LookupEnv)); !v.Keep && !*force {
			if *asJSON {
				return printJSON(map[string]any{"ignored": true, "reason": v.Reason, "detail": v.Detail(), "soname": v.SONAME, "dwarf_bytes": v.DWARFBytes})
			}
			fmt.Printf("not stored (%s): %s; pass --force to store it anyway\n", v.Reason, v.Detail())
			return nil
		}
		id := *debugID
		if id == "" {
			if k != debugfiles.KindDartELF && k != debugfiles.KindDSYM {
				return usageErr("--debug-id is required for kind %s", k)
			}
			s, err := dartsym.New(f)
			if err != nil {
				return fmt.Errorf("%s: read debug id: %w", path, err)
			}
			if id = s.DebugID(); id == "" {
				return usageErr("%s has no build id, pass --debug-id", path)
			}
		}
		if _, err := f.Seek(0, 0); err != nil {
			return err
		}
		store := debugfiles.New(cfg.DataDir, pool)
		info, err := store.Put(ctx, debugfiles.Project{ID: p.ID, SentryProject: p.SentryProject}, id, k, f, debugfiles.PutOptions{})
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(info)
		}
		fmt.Printf("stored %s %s  %d bytes (%d on disk)  sha1 %s  %s\n", info.Kind, info.DebugID, info.Size, info.StoredSize, info.Checksum, info.RelPath)
		return nil
	})
}

func adminDebugfileList(args []string) int {
	fl := flag.NewFlagSet("debugfile list", flag.ContinueOnError)
	slug := fl.String("project", "", "project slug (required)")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *slug == "" {
		fl.Usage()
		return 2
	}
	return withCrashStore(func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error {
		p, err := lookupProjectSlug(ctx, pool, *slug)
		if err != nil {
			return err
		}
		infos, err := debugfiles.New(cfg.DataDir, pool).List(ctx, p.ID, debugfiles.ListOptions{})
		if err != nil {
			return err
		}
		if *asJSON {
			if infos == nil {
				infos = []debugfiles.Info{}
			}
			return printJSON(infos)
		}
		rows := make([][]string, 0, len(infos))
		for _, i := range infos {
			used := "-"
			if i.LastUsedAt != nil {
				used = i.LastUsedAt.Local().Format("2006-01-02 15:04")
			}
			rows = append(rows, []string{i.DebugID, string(i.Kind), strconv.FormatInt(i.Size, 10), strconv.FormatInt(i.StoredSize, 10),
				i.CreatedAt.Local().Format(time.DateTime), used})
		}
		table("DEBUG ID\tKIND\tSIZE\tSTORED\tUPLOADED\tLAST USED", rows)
		return nil
	})
}

func adminDebugfileStats(args []string) int {
	fl := flag.NewFlagSet("debugfile stats", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withCrashStore(func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error {
		st, err := debugfiles.New(cfg.DataDir, pool).Stats(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			if st == nil {
				st = []debugfiles.KindStats{}
			}
			return printJSON(st)
		}
		rows := make([][]string, 0, len(st))
		for _, k := range st {
			name := k.Kind
			if name == "" {
				name = "(all)"
			}
			rows = append(rows, []string{name, strconv.FormatInt(k.Rows, 10), strconv.FormatInt(k.Bytes, 10),
				strconv.FormatInt(k.StoredBytes, 10), strconv.FormatInt(k.Blobs, 10), strconv.FormatInt(k.LegacyRows, 10)})
		}
		table("KIND\tROWS\tBYTES\tSTORED\tBLOBS\tLEGACY ROWS", rows)
		return nil
	})
}

func adminDebugfileRm(args []string) int {
	fl := flag.NewFlagSet("debugfile rm", flag.ContinueOnError)
	slug := fl.String("project", "", "project slug (required)")
	kind := fl.String("kind", "", "dart_elf | dsym | dart_symbol_map | proguard (required)")
	debugID := fl.String("debug-id", "", "debug id (required)")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *slug == "" || *kind == "" || *debugID == "" {
		fmt.Fprintln(os.Stderr, "usage: hachi admin debugfile rm --project <slug> --kind <kind> --debug-id <id>")
		return 2
	}
	return withCrashStore(func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error {
		p, err := lookupProjectSlug(ctx, pool, *slug)
		if err != nil {
			return err
		}
		info, err := debugfiles.New(cfg.DataDir, pool).Delete(ctx, p.ID, *debugID, debugfiles.Kind(*kind))
		if err != nil {
			return err
		}
		fmt.Printf("deleted %s %s  %d bytes\n", info.Kind, info.DebugID, info.Size)
		return nil
	})
}

// plan: read-only estimate over a crashlite debugfiles/ directory
// (<project>/<debug_id>.<kind>) of what the store keeps after filtering,
// compression and dedup. Needs no database or config.
func adminDebugfilePlan(args []string) int {
	fl := flag.NewFlagSet("debugfile plan", flag.ContinueOnError)
	dir := fl.String("dir", "", "crashlite debugfiles directory (required)")
	asJSON := fl.Bool("json", false, "print JSON")
	since := fl.String("since", "", "<N>d: plan only the symbol subset an `import crashlite --since <N>d` takes, plus its attachments "+
		"(reads legacy_crashlite through HACHI_PG_DSN)")
	batches := fl.Int("symbol-batches", crashlite.DefaultSymbolBatches, "with --since: upload batches per project kept whole")
	list := fl.String("list", "", "with --since: write the files to pack, relative to the parent of --dir, one per line (tar -T)")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "usage: hachi admin debugfile plan --dir <crashlite debugfiles dir> [--since <N>d [--symbol-batches N] [--list FILE]] [--json]")
		return 2
	}
	if *since != "" {
		return planTransfer(*dir, *since, *batches, *list, *asJSON)
	}
	if *list != "" {
		return fail(usageErr("--list needs --since"))
	}
	start := time.Now()
	p, err := debugfiles.PlanDir(*dir, debugfiles.FilterFromEnv(os.LookupEnv), func(done int, rel string) {
		if done%50 == 0 {
			fmt.Fprintf(os.Stderr, "plan: %d files (%s) %s\n", done, time.Since(start).Round(time.Second), rel)
		}
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "plan:", err)
		return 1
	}
	if *asJSON {
		if printJSON(p) != nil {
			return 1
		}
		return 0
	}
	gb := func(b int64) string { return strconv.FormatFloat(float64(b)/1e9, 'f', 2, 64) }
	rows := make([][]string, 0, len(p.Groups))
	for _, g := range p.Groups {
		rows = append(rows, []string{g.Kind, g.Decision, strconv.Itoa(g.Files), gb(g.Bytes), gb(g.StoredBytes)})
	}
	table("KIND\tDECISION\tFILES\tGB\tSTORED GB", rows)
	ratio := 0.0
	if p.StoredBytes > 0 {
		ratio = float64(p.KeptBytes) / float64(p.StoredBytes)
	}
	fmt.Printf("now: %d files, %s GB\n", p.Files, gb(p.Bytes))
	fmt.Printf("kept: %d unique files, %s GB -> %s GB compressed (%.2fx)\n", p.KeptFiles, gb(p.KeptBytes), gb(p.StoredBytes), ratio)
	fmt.Printf("dedup: %d files, %s GB not stored again\n", p.DuplicateFiles, gb(p.DuplicateBytes))
	fmt.Printf("ignored: %d files, %s GB\n", p.IgnoredFiles, gb(p.IgnoredBytes))
	fmt.Printf("after migration: %s GB (took %s)\n", gb(p.StoredBytes), time.Since(start).Round(time.Second))
	for _, e := range p.Errors {
		fmt.Println("error:", e)
	}
	return 0
}

func gbs(b int64) string { return strconv.FormatFloat(float64(b)/1e9, 'f', 3, 64) }

// planTransfer: `plan --since`, the Mac side of the deployment runbook stage 6.
func planTransfer(dir, sinceFlag string, batches int, list string, asJSON bool) int {
	since, err := importer.ParseSince(sinceFlag, time.Now(), importer.Tokyo())
	if err != nil {
		return fail(usageErr("%v", err))
	}
	if batches < 0 {
		return fail(usageErr("--symbol-batches must be ≥ 0"))
	}
	root := filepath.Dir(filepath.Clean(dir))
	return withPG(func(ctx context.Context, _ config.Config, pool *pgxpool.Pool) error {
		start := time.Now()
		tp, err := crashlite.PlanTransfer(ctx, pool, root, since, batches, debugfiles.FilterFromEnv(os.LookupEnv), func(done int, rel string) {
			if done%50 == 0 {
				fmt.Fprintf(os.Stderr, "plan: %d files (%s) %s\n", done, time.Since(start).Round(time.Second), rel)
			}
		})
		if err != nil {
			return err
		}
		if list != "" {
			body := strings.Join(tp.Files, "\n")
			if body != "" {
				body += "\n"
			}
			if err := os.WriteFile(list, []byte(body), 0o644); err != nil {
				return err
			}
		}
		if asJSON {
			return printJSON(tp)
		}
		u, p := tp.Subset, tp.Symbols
		fmt.Printf("since %s: %d events reference %d (project, debug id); latest %d upload batches per project\n",
			u.Since.Format(time.RFC3339), u.Events, u.Referenced, u.Batches)
		fmt.Printf("subset: %d of %d crashlite rows, %s GB (%d referenced)\n", u.Selected, u.Index, gbs(u.SelectedBytes), u.ByReference)
		rows := make([][]string, 0, len(p.Groups))
		for _, g := range p.Groups {
			rows = append(rows, []string{g.Kind, g.Decision, strconv.Itoa(g.Files), gbs(g.Bytes), gbs(g.StoredBytes)})
		}
		table("KIND\tDECISION\tFILES\tGB\tSTORED GB", rows)
		fmt.Printf("symbols to pack: %d files, %s GB raw, %s GB gzip (one by one), %s GB stored in hachi (zstd, dedup); ignored %d (%s GB)\n",
			tp.SymbolFiles, gbs(p.KeptBytes+p.DuplicateBytes), gbs(tp.SymbolGzipBytes), gbs(p.StoredBytes), p.IgnoredFiles, gbs(p.IgnoredBytes))
		fmt.Printf("attachments to pack: %d files, %s GB (missing %d)\n", tp.Attachments, gbs(tp.AttachmentBytes), len(tp.MissingAttachments))
		fmt.Printf("list: %d files%s (took %s)\n", len(tp.Files), map[bool]string{true: " -> " + list, false: ""}[list != ""], time.Since(start).Round(time.Second))
		for _, e := range p.Errors {
			fmt.Println("error:", e)
		}
		return nil
	})
}
