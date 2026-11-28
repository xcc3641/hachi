package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/xcc3641/hachi/internal/jobs"
)

// `hachi admin retention run [--dry-run] [--json] [--force]` (M3-9): one
// retention pass in this process. A real pass takes the "retention" job
// lease and records its summary in job_state like the daily job; a dry run
// only reads and prints the plan.
func init() {
	registerAdmin("retention", "run [--dry-run] [--json]: delete expired events, crashes, profiles, exports, attachments, debug files, audit rows", func(args []string) int {
		return subcommands("retention", args, map[string]func([]string) int{"run": adminRetentionRun})
	})
}

func adminRetentionRun(args []string) int {
	fl := flag.NewFlagSet("retention run", flag.ContinueOnError)
	dry := fl.Bool("dry-run", false, "print the plan, delete nothing")
	asJSON := fl.Bool("json", false, "print JSON")
	force := fl.Bool("force", false, "take the lease even if another process holds it")
	noCH := fl.Bool("no-clickhouse", false, "skip the analytics part")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withJobsEnv(*asJSON, func(ctx context.Context, e *jobsEnv) error {
		ec, cerr := jobs.ExportConfigFromEnv(os.LookupEnv, e.cfg.DataDir)
		if cerr != nil {
			return cerr
		}
		o := jobs.RetentionOptions{PG: e.pool, DataDir: e.cfg.DataDir, ExportDirs: []string{ec.EventsDir(), ec.CrashEventsDir()}, Log: e.log}
		if !*noCH {
			conn, _, err := openCH(ctx, e.cfg)
			if err != nil {
				return fmt.Errorf("clickhouse: %w (or pass --no-clickhouse)", err)
			}
			defer conn.Close()
			o.CH = conn
		}
		ret := jobs.NewRetention(o)
		var rep jobs.RetentionReport
		var err error
		if *dry {
			rep, err = ret.Pass(ctx, true)
		} else {
			r := jobs.New(jobs.Options{PG: e.pool, Log: e.log})
			r.Register(jobs.Job{Name: jobs.RetentionJob, Schedule: jobs.Every(24 * time.Hour), Timeout: 30 * time.Minute,
				Run: func(ctx context.Context) error {
					var perr error
					rep, perr = ret.Pass(ctx, false)
					_ = jobs.SetCursor(ctx, rep.Summary())
					return perr
				}})
			err = r.RunNow(ctx, jobs.RetentionJob, *force)
			var held *jobs.HeldError
			if errors.As(err, &held) {
				return fmt.Errorf("%w (use --force to take it)", err)
			}
		}
		if *asJSON {
			if perr := printJSON(rep); perr != nil {
				return perr
			}
		} else {
			printRetentionReport(rep)
		}
		return err
	})
}

func printRetentionReport(rep jobs.RetentionReport) {
	verb := "deleted"
	if rep.DryRun {
		verb = "would delete"
	}
	fmt.Printf("retention %s (now %s)\n", verb, time.UnixMilli(rep.NowMs).UTC().Format(time.RFC3339))
	a := rep.Analytics
	if a.Skipped != "" {
		fmt.Printf("  analytics: skipped (%s)\n", a.Skipped)
	} else {
		fmt.Printf("  analytics: %d partitions before %s (%d rows)\n", len(a.Drop), a.DropBefore.Format(time.DateOnly), a.DroppedRows)
		for _, p := range a.Drop {
			fmt.Printf("    %s %s  %d rows  %d bytes\n", p.Table, p.Partition, p.Rows, p.Bytes)
		}
		for _, d := range a.ProjectDeletes {
			fmt.Printf("    project %s: rows before %s: %d\n", d.Slug, d.Before.Format(time.DateOnly), d.Rows)
		}
	}
	c := rep.Crash
	fmt.Printf("  crash events: %d partitions before %s (%d rows)\n", len(c.Drop), c.DropBefore.Format(time.DateOnly), c.DroppedRows)
	for _, p := range c.Drop {
		fmt.Printf("    %s  %d rows  %d bytes\n", p.Name, p.Rows, p.Bytes)
	}
	for _, d := range c.ProjectDeletes {
		if d.Rows > 0 {
			fmt.Printf("    project %s: rows before %s: %d\n", d.Slug, d.Before.Format(time.RFC3339), d.Rows)
		}
	}
	at := rep.Attachments
	fmt.Printf("  attachments: %d expired (%d B), %d with deleted events, %d orphan rows, %d orphan files (%d B)\n",
		at.Expired, at.ExpiredB, c.AttachmentFiles, at.OrphanRows, len(at.OrphanFiles), at.OrphanB)
	fmt.Printf("  debug files: %d (%d B)", len(rep.DebugFiles.Candidates), rep.DebugFiles.Bytes)
	if !rep.DryRun {
		fmt.Printf(", deleted %d, skipped %d", rep.DebugFiles.Deleted, rep.DebugFiles.Skipped)
	}
	fmt.Println()
	fmt.Printf("  issue_users: %d\n", rep.IssueUsers)
	if rep.Profiles.Skipped != "" {
		fmt.Printf("  profiles: skipped (%s)\n", rep.Profiles.Skipped)
	} else {
		fmt.Printf("  profiles: %d\n", rep.Profiles.Rows)
	}
	fmt.Printf("  export files before %s: %d (%d B)\n", rep.Exports.Before.Format(time.DateOnly), len(rep.Exports.Files), rep.Exports.Bytes)
	fmt.Printf("  audit_log before %s: %d\n", rep.AuditLog.Before.Format(time.DateOnly), rep.AuditLog.Rows)
	fmt.Printf("  alert_firings before %s: %d\n", rep.AlertFirings.Before.Format(time.DateOnly), rep.AlertFirings.Rows)
	for _, e := range rep.Errors {
		fmt.Fprintln(os.Stderr, "  error:", e)
	}
}
