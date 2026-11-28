package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/importer"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi admin import …` (M5-2): Mixpanel history from data-lake's raw
// Parquet straight into ClickHouse (no spool).
// Other import sources add a verb from their own file's init():
//
//	func init() { importVerbs["crashlite"] = runImportCrashlite }
var importVerbs = map[string]func([]string) int{
	"parquet": runImportParquet,
	"verify":  runImportVerify,
}

func init() {
	registerAdmin("import", "history import: parquet --source mixpanel --dir D --map MP=slug | verify", func(args []string) int {
		return subcommands("import", args, importVerbs)
	})
}

type mapFlag []string

func (m *mapFlag) String() string     { return strings.Join(*m, ",") }
func (m *mapFlag) Set(v string) error { *m = append(*m, v); return nil }

// importFlags are shared by parquet and verify.
type importFlags struct {
	source, dir, from, to, since string
	maps                         mapFlag
	keepCountry, asJSON          bool
}

func (f *importFlags) register(fl *flag.FlagSet) {
	fl.StringVar(&f.source, "source", "", "history source (only: mixpanel)")
	fl.StringVar(&f.dir, "dir", "", "directory with raw_YYYY-MM-DD.parquet (data-lake data/mixpanel/raw)")
	fl.Var(&f.maps, "map", "Mixpanel project id or project_name = hachi project slug (repeatable)")
	fl.StringVar(&f.from, "from", "", "first file day YYYY-MM-DD (Tokyo day, inclusive)")
	fl.StringVar(&f.to, "to", "", "last file day YYYY-MM-DD (inclusive)")
	fl.StringVar(&f.since, "since", "", "<N>d: from the Tokyo day N days ago (= --from that day; 7d = 7 whole days + today)")
	fl.BoolVar(&f.keepCountry, "keep-country", false, "keep mp_country_code in the country column (default: dropped)")
	fl.BoolVar(&f.asJSON, "json", false, "print JSON")
}

func (f *importFlags) check() error {
	if f.source != importer.SourceMixpanel {
		return usageErr("--source mixpanel is required (the only source)")
	}
	if f.dir == "" {
		return usageErr("--dir is required")
	}
	if len(f.maps) == 0 {
		return usageErr("at least one --map <mixpanel project>=<hachi slug> is required")
	}
	if err := applySince(f.since, &f.from); err != nil {
		return err
	}
	for _, d := range []string{f.from, f.to} {
		if d == "" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, d); err != nil {
			return usageErr("bad day %q (want YYYY-MM-DD)", d)
		}
	}
	return nil
}

// applySince turns --since <N>d into --from (the Tokyo day it starts on);
// giving both is a usage error.
func applySince(since string, from *string) error {
	if since == "" {
		return nil
	}
	if *from != "" {
		return usageErr("--since and --from are exclusive")
	}
	d, err := importer.SinceDay(since, time.Now(), importer.Tokyo())
	if err != nil {
		return usageErr("%v", err)
	}
	*from = d
	return nil
}

// parseMaps splits "1000001=clipapp" pairs: key → slug.
func parseMaps(maps []string) (map[string]string, error) {
	out := map[string]string{}
	for _, m := range maps {
		k, v, ok := strings.Cut(m, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, usageErr("bad --map %q (want <mixpanel project id or name>=<hachi slug>)", m)
		}
		if _, dup := out[k]; dup {
			return nil, usageErr("--map %q given twice", k)
		}
		out[k] = v
	}
	return out, nil
}

// resolveTargets looks the slugs up in Postgres; pool nil (dry-run) gives placeholder ids < 0.
func resolveTargets(ctx context.Context, pool *pgxpool.Pool, maps map[string]string) (map[string]importer.Target, error) {
	out := map[string]importer.Target{}
	var slugs []string
	variants := map[string]string{}
	for k, s := range maps {
		// slug:variant puts the rows in one App variant of the project (D34).
		if slug, v, ok := strings.Cut(s, ":"); ok {
			if !api.ValidVariantKey(v) {
				return nil, usageErr("bad variant in --map %s=%s", k, s)
			}
			s, variants[k] = slug, v
			maps[k] = slug
		}
		slugs = append(slugs, s)
	}
	ids := map[string]int64{}
	if pool == nil { // dry-run: distinct placeholder ids keep projects apart in the stats
		sort.Strings(slugs)
		for i, s := range slugs {
			if _, ok := ids[s]; !ok {
				ids[s] = -int64(i + 1)
			}
		}
	} else {
		rows, err := pool.Query(ctx, `SELECT slug, id FROM projects WHERE slug = ANY($1)`, slugs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var s string
			var id int64
			if err := rows.Scan(&s, &id); err != nil {
				rows.Close()
				return nil, err
			}
			ids[s] = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for k, s := range maps {
		id, ok := ids[s]
		if pool != nil && !ok {
			return nil, usageErr("no hachi project with slug %q (hachi admin project create)", s)
		}
		out[k] = importer.Target{ID: id, Slug: s, Variant: variants[k]}
	}
	return out, nil
}

type importEnv struct {
	pool *pgxpool.Pool
	ch   driver.Conn
	log  *slog.Logger
}

// withImportEnv opens Postgres and ClickHouse unless offline (dry-run).
func withImportEnv(offline, quiet bool, fn func(ctx context.Context, e *importEnv) (int, error)) int {
	cfg, err := config.Load()
	if err != nil {
		return fail(err)
	}
	level := slog.LevelInfo
	if quiet {
		level = slog.LevelWarn
	}
	e := &importEnv{log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !offline {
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
		conn, _, err := openCH(ctx, cfg)
		if err != nil {
			return fail(fmt.Errorf("clickhouse: %w", err))
		}
		defer conn.Close()
		e.pool, e.ch = pool, conn
	}
	code, err := fn(ctx, e)
	if err != nil {
		return fail(err)
	}
	return code
}

func runImportParquet(args []string) int {
	fl := flag.NewFlagSet("hachi admin import parquet", flag.ContinueOnError)
	var f importFlags
	f.register(fl)
	dry := fl.Bool("dry-run", false, "read and map only; print stats, write nothing (no database connection)")
	force := fl.Bool("force", false, "re-import files the checkpoint says are done")
	batch := fl.Int("batch", importer.DefaultBatchRows, "rows per ClickHouse insert (≤ 10000)")
	pause := fl.Duration("pause", importer.DefaultPause, "sleep after each insert batch (0s = none)")
	top := fl.Int("top", 30, "property keys to list")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if err := f.check(); err != nil {
		return fail(err)
	}
	if *batch < 1 || *batch > 10000 {
		return fail(usageErr("--batch must be 1–10000"))
	}
	maps, err := parseMaps(f.maps)
	if err != nil {
		return fail(err)
	}
	files, err := importer.ListFiles(f.dir, f.from, f.to)
	if err != nil {
		return fail(err)
	}
	if len(files) == 0 {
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
		rep, err := importer.Run(ctx, importer.Options{CH: e.ch, PG: e.pool,
			Mapper: &importer.Mapper{Targets: targets, KeepCountry: f.keepCountry},
			Files:  files, DryRun: *dry, Force: *force, BatchRows: *batch, Pause: p, TopKeys: *top, Log: e.log})
		if rep != nil {
			if f.asJSON {
				if perr := printJSON(rep); perr != nil {
					return 1, perr
				}
			} else {
				printImportReport(rep)
			}
		}
		if err != nil {
			return 1, err
		}
		return 0, nil
	})
}

func runImportVerify(args []string) int {
	fl := flag.NewFlagSet("hachi admin import verify", flag.ContinueOnError)
	var f importFlags
	f.register(fl)
	recount := fl.Bool("recount", false, "re-read every file instead of using the checkpoint's counts")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if err := f.check(); err != nil {
		return fail(err)
	}
	maps, err := parseMaps(f.maps)
	if err != nil {
		return fail(err)
	}
	files, err := importer.ListFiles(f.dir, f.from, f.to)
	if err != nil {
		return fail(err)
	}
	return withImportEnv(false, true, func(ctx context.Context, e *importEnv) (int, error) {
		targets, err := resolveTargets(ctx, e.pool, maps)
		if err != nil {
			return 1, err
		}
		rep, err := importer.Verify(ctx, importer.VerifyOptions{CH: e.ch, PG: e.pool,
			Mapper: &importer.Mapper{Targets: targets, KeepCountry: f.keepCountry}, Files: files, Recount: *recount})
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

func printImportReport(r *importer.Report) {
	var rows [][]string
	for _, f := range r.Files {
		rows = append(rows, []string{f.File, f.Status, i64(f.Rows), i64(f.Imported), fmtSkips(f.Skipped), fmtDur(f.DurationMs)})
	}
	table("FILE\tSTATUS\tROWS\tIMPORTED\tSKIPPED\tTOOK", rows)
	fmt.Printf("\nrows %d, imported %d, unchanged files %d, skipped %s, aliases %d (anonymous events %d, resolved %d), took %s\n",
		r.Rows, r.Imported, r.Unchanged, fmtSkips(r.Skipped), r.Aliases, r.AnonEvents, r.AnonMerged, fmtDur(r.DurationMs))
	if len(r.Projects) > 0 {
		fmt.Println("projects:", fmtSkips(r.Projects))
	}
	if len(r.Unmapped) > 0 {
		fmt.Println("unmapped Mixpanel projects (skipped):", fmtSkips(r.Unmapped))
	}
	if r.DryRun && len(r.TopKeys) > 0 {
		fmt.Printf("\nproperty keys (%d distinct kept at top level):\n", r.KeptKeys)
		var kr [][]string
		for _, k := range r.TopKeys {
			fate := "props"
			if !k.Kept {
				fate = "column/dropped"
			}
			kr = append(kr, []string{k.Key, i64(k.Rows), fate})
		}
		table("KEY\tROWS\tGOES TO", kr)
	}
}

func fmtSkips(m map[string]int64) string {
	if len(m) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+strconv.FormatInt(m[k], 10))
	}
	return strings.Join(parts, " ")
}

func i64(n int64) string { return strconv.FormatInt(n, 10) }

func diffStr(n int64) string {
	if n > 0 {
		return "+" + i64(n)
	}
	return i64(n)
}
