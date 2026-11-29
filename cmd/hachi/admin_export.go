package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/jobs"
	"github.com/xcc3641/hachi/internal/store/pg"
)

// `hachi admin jobs …` and `hachi admin export …` (M1-7) run in this
// process straight against Postgres / ClickHouse, under the same job_state
// lease as `hachi serve`.

func init() {
	registerAdmin("jobs", "background jobs: list, run <name>", func(args []string) int {
		return subcommands("jobs", args, map[string]func([]string) int{"list": runJobsList, "run": runJobsRun})
	})
	registerAdmin("export", "Parquet export backfill: events --day D [--days N] | bundle --project slug --out F", func(args []string) int {
		return subcommands("export", args, map[string]func([]string) int{"events": runExportEvents, "bundle": runExportBundle})
	})
}

// jobsEnv is the CLI's view of the stores and the export configuration.
type jobsEnv struct {
	cfg  config.Config
	exp  jobs.ExportConfig
	pool *pgxpool.Pool
	log  *slog.Logger
}

func withJobsEnv(quiet bool, fn func(ctx context.Context, e *jobsEnv) error) int {
	cfg, err := config.Load()
	if err != nil {
		return fail(err)
	}
	exp, err := jobs.ExportConfigFromEnv(os.LookupEnv, cfg.DataDir)
	if err != nil {
		return fail(err)
	}
	level := slog.LevelInfo
	if quiet {
		level = slog.LevelWarn
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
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
	if err := fn(ctx, &jobsEnv{cfg: cfg, exp: exp, pool: pool, log: log}); err != nil {
		return fail(err)
	}
	return 0
}

// deps opens ClickHouse when the job needs it.
func (e *jobsEnv) deps(ctx context.Context, needCH bool) (jobs.Deps, func(), error) {
	d := jobs.Deps{PG: e.pool, Log: e.log}
	if !needCH {
		return d, func() {}, nil
	}
	conn, _, err := openCH(ctx, e.cfg)
	if err != nil {
		return d, nil, fmt.Errorf("clickhouse: %w", err)
	}
	d.CH = conn
	return d, func() { conn.Close() }, nil
}

func runJobsList(args []string) int {
	fl := flag.NewFlagSet("hachi admin jobs list", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withJobsEnv(true, func(ctx context.Context, e *jobsEnv) error {
		states, err := jobs.LoadStates(ctx, e.pool)
		if err != nil {
			return err
		}
		var out []jobs.JobStatus
		for _, j := range jobs.Builtin(jobs.Deps{}, e.exp) {
			st, ok := states[j.Name]
			if !ok {
				st = jobs.JobStatus{Name: j.Name}
			}
			st.Schedule = j.Schedule.String()
			out = append(out, st)
			delete(states, j.Name)
		}
		for _, st := range states { // rows of jobs this binary does not know
			out = append(out, st)
		}
		if *asJSON {
			return printJSON(map[string]any{"jobs": out})
		}
		var rows [][]string
		for _, s := range out {
			state := "-"
			switch {
			case s.Running:
				state = "running (" + s.LockedBy + ")"
			case s.LastFinishedMs != 0 && s.LastOK:
				state = "ok"
			case s.LastFinishedMs != 0:
				state = "failed"
			}
			rows = append(rows, []string{s.Name, orDash(s.Schedule), state, fmtMs(s.LastStartedMs),
				fmtDur(s.LastDurationMs), fmtMs(s.LastOKMs), orDash(oneLine(s.LastError))})
		}
		table("NAME\tSCHEDULE\tSTATE\tLAST START\tTOOK\tLAST OK\tERROR", rows)
		return nil
	})
}

func runJobsRun(args []string) int {
	fl := flag.NewFlagSet("hachi admin jobs run", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	force := fl.Bool("force", false, "take the lease even if another process holds it")
	pos, ok := parseFlags(fl, args)
	if !ok {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hachi admin jobs run <name> [--force] [--json]")
		return 2
	}
	name := pos[0]
	return withJobsEnv(*asJSON, func(ctx context.Context, e *jobsEnv) error {
		d, closeCH, err := e.deps(ctx, name == jobs.EventsExportJob)
		if err != nil {
			return err
		}
		defer closeCH()
		r := jobs.New(jobs.Options{PG: e.pool, Log: e.log})
		for _, j := range jobs.Builtin(d, e.exp) {
			r.Register(j)
		}
		runErr := r.RunNow(ctx, name, *force)
		if errors.Is(runErr, jobs.ErrUnknownJob) {
			return usageErr("unknown job %q", name)
		}
		var held *jobs.HeldError
		if errors.As(runErr, &held) {
			return fmt.Errorf("%w (use --force to take it)", runErr)
		}
		var st jobs.JobStatus
		for _, s := range r.Status() {
			if s.Name == name {
				st = s
			}
		}
		if *asJSON {
			if err := printJSON(st); err != nil {
				return err
			}
		} else {
			printCursorFiles(st)
		}
		return runErr
	})
}

func runExportEvents(args []string) int {
	fl := flag.NewFlagSet("hachi admin export events", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	dayFlag := fl.String("day", "", "last Tokyo day to export, YYYY-MM-DD (default: yesterday)")
	days := fl.Int("days", 1, "number of days ending at --day")
	out := fl.String("out", "", "output directory (default: <export dir>/events)")
	force := fl.Bool("force", false, "take the events-export lease even if another process holds it")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *days < 1 || *days > 3660 {
		fmt.Fprintln(os.Stderr, "hachi: --days must be 1–3660")
		return 2
	}
	last := jobs.DayOf(time.Now()).Add(-1)
	if *dayFlag != "" {
		d, err := jobs.ParseDay(*dayFlag)
		if err != nil {
			return fail(usageErr("%v", err))
		}
		last = d
	}
	return withJobsEnv(*asJSON, func(ctx context.Context, e *jobsEnv) error {
		d, closeCH, err := e.deps(ctx, true)
		if err != nil {
			return err
		}
		defer closeCH()
		dir := e.exp.EventsDir()
		if *out != "" {
			dir = *out
		}
		x := jobs.NewEventsExporter(jobs.EventsOptions{CH: d.CH, PG: d.PG, Log: d.Log, Dir: dir,
			RowGroupRows: e.exp.RowGroupRows, ShardRows: e.exp.ShardRows})
		// Writing the job's own directory: hold its lease so the scheduled
		// run and this backfill never interleave files or the manifest.
		if same, _ := sameDir(dir, e.exp.EventsDir()); same {
			lease, err := jobs.AcquireLease(ctx, e.pool, jobs.EventsExportJob, jobs.DefaultOwner(), jobs.DefaultLeaseTTL, *force)
			if err != nil {
				return fmt.Errorf("%w (use --force to take it)", err)
			}
			stop := lease.Keep(func() {})
			defer func() {
				stop()
				_ = lease.Release(context.WithoutCancel(ctx))
			}()
		}
		res, err := x.Export(ctx, jobs.DaysEnding(last, *days))
		if *asJSON {
			if perr := printJSON(map[string]any{"files": res}); perr != nil {
				return perr
			}
		} else {
			printFiles(res)
		}
		return err
	})
}

func printCursorFiles(st jobs.JobStatus) {
	state := "ok"
	if !st.LastOK {
		state = "failed: " + st.LastError
	}
	fmt.Printf("%s: %s in %s\n", st.Name, state, fmtDur(st.LastDurationMs))
	if len(st.Cursor) > 0 {
		fmt.Println(string(st.Cursor))
	}
}

func printFiles(res []jobs.FileResult) {
	var rows [][]string
	for _, r := range res {
		rows = append(rows, []string{orDash(r.Day), r.File, strconv.FormatInt(r.Rows, 10),
			strconv.FormatInt(r.Bytes, 10), fmtDur(r.DurationMs)})
	}
	table("DAY\tFILE\tROWS\tBYTES\tTOOK", rows)
}

func sameDir(a, b string) (bool, error) {
	aa, err := filepath.Abs(a)
	if err != nil {
		return false, err
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		return false, err
	}
	return filepath.Clean(aa) == filepath.Clean(bb), nil
}

func fmtDur(ms int64) string {
	if ms == 0 {
		return "-"
	}
	return (time.Duration(ms) * time.Millisecond).String()
}

func oneLine(s string) string {
	for i, c := range s {
		if c == '\n' {
			return s[:i] + "…"
		}
	}
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}
