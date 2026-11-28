package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/pkg/api"
)

func init() {
	registerAdmin("reprocess", "symbolicate and group stored crash events again (symbols that arrived late)", adminReprocess)
}

// withCrashStore opens Postgres for the crash admin commands (they need the
// data dir too, so they do not go through withService).
func withCrashStore(fn func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error) int {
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

type adminProjectRow struct {
	ID            int64
	SentryProject string
}

func lookupProjectSlug(ctx context.Context, pool *pgxpool.Pool, slug string) (adminProjectRow, error) {
	var p adminProjectRow
	err := pool.QueryRow(ctx, `SELECT id, sentry_project FROM projects WHERE slug = $1`, slug).Scan(&p.ID, &p.SentryProject)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, api.Errorf(api.CodeNotFound, "no project %q", slug)
	}
	return p, err
}

// parseSince accepts a Go duration back from now ("72h") or a date / RFC 3339 time.
func parseSince(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		return time.Now().Add(-d), nil
	}
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, usageErr("--since %q: want a duration (72h) or a date (2026-11-01)", s)
}

func adminReprocess(args []string) int {
	fl := flag.NewFlagSet("reprocess", flag.ContinueOnError)
	slug := fl.String("project", "", "only this project (slug)")
	issue := fl.String("issue", "", "only this issue (short ID, e.g. CLIPAPP-26)")
	since := fl.String("since", "", "only events since: duration back from now (72h) or date (2026-11-01)")
	all := fl.Bool("all", false, "every event, not only those with missing / partial symbols")
	dry := fl.Bool("dry-run", false, "report what would change, write nothing")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withCrashStore(func(ctx context.Context, cfg config.Config, pool *pgxpool.Pool) error {
		var opt crash.ReprocessOptions
		var err error
		if opt.Since, err = parseSince(*since); err != nil {
			return err
		}
		opt.All, opt.DryRun = *all, *dry
		if *slug != "" {
			p, err := lookupProjectSlug(ctx, pool, *slug)
			if err != nil {
				return err
			}
			opt.ProjectID = p.ID
		}
		if *issue != "" {
			_, short := api.ParseIssueRef(*issue)
			i := strings.LastIndexByte(short, '-')
			n, nerr := strconv.ParseInt(short[i+1:], 10, 64)
			if i <= 0 || nerr != nil {
				return usageErr("--issue %q: want a short ID like CLIPAPP-26", *issue)
			}
			var pid int64
			err := pool.QueryRow(ctx, `SELECT i.id, i.project_id FROM issues i JOIN projects p ON p.id = i.project_id
				WHERE p.short_prefix = $1 AND i.short_number = $2`, short[:i], n).Scan(&opt.IssueID, &pid)
			if errors.Is(err, pgx.ErrNoRows) {
				return api.Errorf(api.CodeNotFound, "no issue %s", short)
			}
			if err != nil {
				return err
			}
			if opt.ProjectID != 0 && opt.ProjectID != pid {
				return usageErr("issue %s is not in project %s", short, *slug)
			}
			opt.ProjectID = pid
		}
		log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
		sym := symbolicate.New(debugfiles.New(cfg.DataDir, pool), symbolicate.Options{Logger: log})
		defer sym.Close()
		rep, err := crash.Reprocess(ctx, crash.ReprocessDeps{DB: pool, Symbolicator: sym, Log: log}, opt)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(rep)
		}
		mode := ""
		if rep.DryRun {
			mode = " (dry run, nothing written)"
		}
		fmt.Printf("scanned %d  changed %d  symbolicated %d  fingerprints added %d  issues %d  errors %d%s\n",
			rep.Scanned, rep.Changed, rep.Symbolicated, rep.Fingerprints, rep.TouchedIssues, rep.Errors, mode)
		for _, t := range rep.Titles {
			fmt.Printf("title  %s: %q → %q\n", t.ShortID, t.From, t.To)
		}
		for _, c := range rep.Conflicts {
			fmt.Printf("merge? event %s of %s now groups with %s (fingerprint %s…); not merged\n",
				c.EventID, c.ShortID, c.OwnerShortID, c.Fingerprint[:12])
		}
		return nil
	})
}
