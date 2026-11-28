package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/xcc3641/hachi/internal/sources"
)

// `hachi admin migrate-sources [--dry-run] [--map from=to …] [--json]`
// (D33): merge each <app>-web project into <app> as its web source, set every
// project's sources from its data, turn geo on everywhere.
// Safe to run again; prints people per source before and after.
func init() {
	registerAdmin("migrate-sources", "[--dry-run] [--map from=to[:variant] …] [--json]: merge <app>-web projects into <app> as its web source (D33), or App projects into one as variants (D34)", adminMigrateSources)
}

type slugMap map[string]string

func (m slugMap) String() string { return fmt.Sprint(map[string]string(m)) }
func (m slugMap) Set(v string) error {
	from, to, ok := strings.Cut(v, "=")
	if !ok || from == "" || to == "" {
		return fmt.Errorf("want from=to, got %q", v)
	}
	m[from] = to
	return nil
}

func adminMigrateSources(args []string) int {
	fl := flag.NewFlagSet("migrate-sources", flag.ContinueOnError)
	dry := fl.Bool("dry-run", false, "print what would move, change nothing")
	asJSON := fl.Bool("json", false, "print JSON")
	maps := slugMap{}
	fl.Var(maps, "map", "from=to project slugs (repeatable), to:variant to make from an App variant of to (D34); default: every <x>-web whose <x> exists")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withJobsEnv(*asJSON, func(ctx context.Context, e *jobsEnv) error {
		conn, _, err := openCH(ctx, e.cfg)
		if err != nil {
			return fmt.Errorf("clickhouse: %w", err)
		}
		defer conn.Close()
		rep, err := sources.Migrate(ctx, sources.Options{PG: e.pool, CH: conn, Maps: maps, DryRun: *dry})
		if *asJSON {
			if perr := printJSON(rep); perr != nil {
				return perr
			}
		} else {
			printSourcesReport(rep)
		}
		return err
	})
}

func printSourcesReport(rep sources.Report) {
	verb, title := "moved", "migrate-sources"
	if rep.DryRun {
		verb, title = "to move", "migrate-sources (dry run, nothing changed)"
	}
	fmt.Println(title)
	if len(rep.Merges) == 0 {
		fmt.Println("no <app>-web projects to merge")
	}
	for _, m := range rep.Merges {
		to := m.To
		if m.Variant != "" {
			to += " (App variant " + m.Variant + ")"
		}
		m.To = to
		switch {
		case m.Skipped != "":
			fmt.Printf("%s → %s: skipped, %s\n", m.From, m.To, m.Skipped)
			continue
		case m.Done:
			fmt.Printf("%s → %s: already merged\n", m.From, m.To)
		default:
			fmt.Printf("%s → %s: %s keys %d, tokens %d, profiles %d, aliases %d, events %d", m.From, m.To, verb,
				m.Keys, m.Tokens, m.Profiles, m.Aliases, m.Events)
			if m.Left > 0 {
				fmt.Printf(" (%d newer than the cutoff left, run again)", m.Left)
			}
			fmt.Println()
		}
		for i, b := range m.Before {
			fmt.Printf("  active %2dd  before: %s app %d · web %d, %s app %d · web %d", b.Days,
				m.To, b.ToApp, b.ToWeb, m.From, b.FromApp, b.FromWeb)
			if i < len(m.After) {
				a := m.After[i]
				fmt.Printf("   after: %s app %d · web %d, %s %d", m.To, a.ToApp, a.ToWeb, m.From, a.FromApp+a.FromWeb)
			}
			if m.Variant != "" {
				fmt.Printf("   %s now: %d", m.Variant, b.ToVariant)
				if i < len(m.After) {
					fmt.Printf(" → %d", m.After[i].ToVariant)
				}
			}
			fmt.Println()
		}
	}
	for _, r := range rep.Renamed {
		fmt.Printf("rename %s (a site without an App)\n", r)
	}
	for _, c := range rep.Sources {
		fmt.Printf("sources %s: %v → %v\n", c.Project, c.From, c.To)
	}
	if len(rep.GeoOn) > 0 {
		fmt.Printf("geo %s: %s\n", map[bool]string{true: "to turn on", false: "turned on"}[rep.DryRun], strings.Join(rep.GeoOn, ", "))
	}
}
