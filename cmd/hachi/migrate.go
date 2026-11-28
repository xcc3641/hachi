package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/store/pg"
)

func init() {
	register("migrate", "apply Postgres + ClickHouse migrations (--status [--json] to inspect)", runMigrate)
}

// ClickHouse half of `hachi migrate`. nil = not wired yet. M0-5 sets both from
// its own file (cmd/hachi/migrate_ch.go) in init(), e.g.
//
//	func init() { migrateCH = func(ctx context.Context, cfg config.Config) error { … ch.Migrate … } }
//
// statusCH returns a JSON-marshalable value for --json and lines for text output.
var (
	migrateCH func(ctx context.Context, cfg config.Config) error
	statusCH  func(ctx context.Context, cfg config.Config) (v any, lines []string, err error)
)

func runMigrate(args []string) int {
	fl := flag.NewFlagSet("migrate", flag.ContinueOnError)
	showStatus := fl.Bool("status", false, "print applied / pending migrations instead of applying")
	asJSON := fl.Bool("json", false, "with --status: print JSON")
	fl.Usage = func() {
		fmt.Fprintln(fl.Output(), "usage: hachi migrate [--status [--json]]   (HACHI_PG_DSN, HACHI_CH_DSN)")
		fl.PrintDefaults()
	}
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() > 0 || (*asJSON && !*showStatus) {
		fl.Usage()
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := pg.Open(ctx, cfg.PGDSN)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	defer pool.Close()
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = pg.Ping(pctx, pool)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "hachi: postgres unreachable:", err)
		return 1
	}

	if *showStatus {
		return printStatus(ctx, cfg, pool, *asJSON)
	}

	if err := pg.Migrate(ctx, pool); err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	now := time.Now().UTC()
	parts, err := pg.EnsureCrashEventPartitions(ctx, pool, now, now.AddDate(0, 2, 0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	if len(parts) > 0 {
		fmt.Printf("postgres: created partitions %v\n", parts)
	}
	st, err := pg.Status(ctx, pool)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	applied := 0
	for _, s := range st {
		if s.State == pg.StateApplied {
			applied++
		}
	}
	fmt.Printf("postgres: up to date (%d applied)\n", applied)

	if migrateCH == nil {
		fmt.Println("clickhouse: skipped (not wired yet, M0-5)")
		return 0
	}
	if err := migrateCH(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "hachi: clickhouse:", err)
		return 1
	}
	fmt.Println("clickhouse: up to date")
	return 0
}

// printStatus exits 1 when an applied migration was modified (Migrate would
// refuse), else 0. Pending migrations are not an error.
func printStatus(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, asJSON bool) int {
	st, err := pg.Status(ctx, pool)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	code := 0
	for _, s := range st {
		if s.State == pg.StateModified {
			code = 1
		}
	}

	var chV any
	var chLines []string
	if statusCH != nil {
		if chV, chLines, err = statusCH(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "hachi: clickhouse:", err)
			return 1
		}
	}

	if asJSON {
		out := map[string]any{"postgres": st}
		if statusCH != nil {
			out["clickhouse"] = chV
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintln(os.Stderr, "hachi:", err)
			return 1
		}
		return code
	}

	fmt.Println("postgres:")
	for _, s := range st {
		at := ""
		if s.AppliedAt != nil {
			at = s.AppliedAt.Format(time.RFC3339)
		}
		fmt.Printf("  %-36s %-9s %s\n", s.Name, s.State, at)
	}
	if statusCH == nil {
		fmt.Println("clickhouse: not wired yet (M0-5)")
		return code
	}
	fmt.Println("clickhouse:")
	for _, l := range chLines {
		fmt.Println("  " + l)
	}
	return code
}
