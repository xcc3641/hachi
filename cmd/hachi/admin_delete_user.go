package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/jobs"
	"github.com/xcc3641/hachi/internal/privacy"
	"github.com/xcc3641/hachi/internal/store/pg"
)

// `hachi admin delete-user` (M6-1): delete one person's events, profiles,
// aliases and crashes, straight against Postgres, ClickHouse and the data
// dir. See privacy.IDRule.

func init() {
	registerAdmin("delete-user", "delete one person: --project P --distinct-id ID [--dry-run] [--include-target] [--rewrite-exports]", runDeleteUser)
}

func runDeleteUser(args []string) int {
	fl := flag.NewFlagSet("hachi admin delete-user", flag.ContinueOnError)
	project := fl.String("project", "", "project slug or id")
	id := fl.String("distinct-id", "", "distinct_id to delete")
	dry := fl.Bool("dry-run", false, "only count what would be deleted")
	target := fl.Bool("include-target", false, "if the id is an anonymous id, also delete the person it was identified as")
	rewrite := fl.Bool("rewrite-exports", false, "re-export the Parquet files (Tokyo days, issues snapshot) that held the person")
	timeout := fl.Duration("timeout", 5*time.Minute, "how long to wait for each ClickHouse mutation")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *project == "" || *id == "" {
		fmt.Fprintln(os.Stderr, "usage: hachi admin delete-user --project <slug> --distinct-id <id> [--dry-run] [--include-target] [--rewrite-exports] [--json]")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		return fail(err)
	}
	exp, err := jobs.ExportConfigFromEnv(os.LookupEnv, cfg.DataDir)
	if err != nil {
		return fail(err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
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
	d := privacy.Deps{PG: pool, DataDir: cfg.DataDir, Export: &exp, Log: log}
	if conn, _, err := openCH(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "hachi: clickhouse unreachable, its half will fail:", err)
	} else {
		d.CH = conn
		defer conn.Close()
	}
	rep, runErr := privacy.DeleteUser(ctx, d, *project, *id, privacy.Options{
		DryRun: *dry, IncludeTarget: *target, RewriteExports: *rewrite, Timeout: *timeout})
	if *asJSON {
		if err := printJSON(rep); err != nil {
			return fail(err)
		}
	} else {
		printDeleteReport(rep)
	}
	if runErr != nil {
		return fail(runErr)
	}
	return 0
}

func printDeleteReport(r privacy.Report) {
	verb := "deleted"
	if r.DryRun {
		verb = "would delete"
	}
	fmt.Printf("project %s, ids (%d): %s", r.Project, len(r.IDs), strings.Join(r.IDs, ", "))
	if r.Target != "" {
		fmt.Printf("   (anonymous id of %s; include-target=%v)", r.Target, r.IncludeTarget)
	}
	fmt.Println()
	c, p := r.ClickHouse, r.Postgres
	table("STORE\tTABLE\t"+strings.ToUpper(verb), [][]string{
		{"clickhouse", "events", fmt.Sprintf("%d (Mixpanel imported %d)", c.Events, c.MixpanelEvents)},
		{"clickhouse", "profiles", fmt.Sprint(c.ProfileRows)},
		{"clickhouse", "aliases", fmt.Sprint(c.AliasRows)},
		{"postgres", "profiles", fmt.Sprint(p.Profiles)},
		{"postgres", "aliases", fmt.Sprint(p.Aliases)},
		{"postgres", "crash_events", fmt.Sprint(p.CrashEvents)},
		{"postgres", "issue_users", fmt.Sprintf("%d (user_count fixed on %d issues)", p.IssueUsers, p.Issues)},
		{"disk", "attachments", fmt.Sprintf("%d files, %d bytes", p.Attachments, p.AttachmentBytes)},
	})
	fmt.Printf("export days: events %s, crashes %s\n", orDash(strings.Join(r.EventDays, " ")), orDash(strings.Join(r.CrashDays, " ")))
	for _, f := range r.Rewritten {
		fmt.Println("rewrote", f)
	}
	if !r.DryRun {
		fmt.Printf("audit_log id %d (distinct_id sha256 %s)\n", r.AuditID, r.GivenSHA256)
	}
	fmt.Println("needs manual handling:")
	for _, m := range r.Manual {
		fmt.Println("  -", m)
	}
	for _, e := range r.Errors {
		fmt.Println("error:", e)
	}
}
