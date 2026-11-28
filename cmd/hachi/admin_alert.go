package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/alert"
	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi admin alert test --rule <id>`: send a message about a fake issue to
// one rule's webhook now (no cooldown), recorded as a test firing (M3-7).
func init() {
	registerAdmin("alert", "test --rule <id>: send a test alert | render --issue <ref>: print a real issue's body, send nothing", func(args []string) int {
		return subcommands("alert", args, map[string]func([]string) int{"test": adminAlertTest, "render": adminAlertRender})
	})
}

func adminAlertTest(args []string) int {
	fl := flag.NewFlagSet("alert test", flag.ContinueOnError)
	id := fl.Int64("rule", 0, "alert rule id (required)")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *id <= 0 {
		fmt.Fprintln(os.Stderr, "usage: hachi admin alert test --rule <id> [--json]")
		return 2
	}
	return withCrashStore(func(ctx context.Context, _ config.Config, pool *pgxpool.Pool) error {
		store := alert.NewStore(pool)
		r, err := store.Rule(ctx, *id)
		if errors.Is(err, alert.ErrNotFound) {
			return api.Errorf(api.CodeNotFound, "no alert rule %d", *id)
		}
		if err != nil {
			return err
		}
		res, err := alert.New(alert.Options{Backend: store}).SendTest(ctx, r)
		if err != nil {
			return err
		}
		out := map[string]any{"rule": r.ID, "webhook": alert.MaskURL(r.WebhookURL), "format": r.Format,
			"status": res.Status, "attempts": res.Attempts, "http_status": res.HTTPStatus, "error": res.Err}
		if *asJSON {
			if err := printJSON(out); err != nil {
				return err
			}
		} else {
			fmt.Printf("rule %d → %s (%s): %s after %d attempt(s), HTTP %d %s\n",
				r.ID, alert.MaskURL(r.WebhookURL), r.Format, res.Status, res.Attempts, res.HTTPStatus, res.Err)
		}
		if res.Status != "sent" {
			return fmt.Errorf("test alert failed: %s", res.Err)
		}
		return nil
	})
}

// `hachi admin alert render --issue <ref> [--rule <id> | --format json|discord]
// [--kind new_issue|regressed]`: build the message a firing about a stored
// issue (its newest event) would send now and print the body. Nothing is
// sent and nothing is written, so it is safe on the production database (the
// crashlite cutover checks the Discord / T3 bodies with it). With --rule the
// rule's format is used and stderr says whether the rule would match.
func adminAlertRender(args []string) int {
	fl := flag.NewFlagSet("alert render", flag.ContinueOnError)
	ref := fl.String("issue", "", "short ID (CLIPAPP-46) or issue id (required)")
	id := fl.Int64("rule", 0, "alert rule id: use its format and name, report whether it matches")
	format := fl.String("format", "", "json | discord (without --rule; default json)")
	kind := fl.String("kind", string(alert.KindNewIssue), "new_issue | regressed")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	k := alert.Kind(*kind)
	switch {
	case *ref == "":
		fmt.Fprintln(os.Stderr, "usage: hachi admin alert render --issue <short ID|id> [--rule <id> | --format json|discord] [--kind new_issue|regressed]")
		return 2
	case k != alert.KindNewIssue && k != alert.KindRegressed:
		fmt.Fprintln(os.Stderr, "--kind must be new_issue or regressed")
		return 2
	case *id > 0 && *format != "":
		fmt.Fprintln(os.Stderr, "--rule and --format are exclusive")
		return 2
	case *format != "" && *format != string(api.WebhookJSON) && *format != string(api.WebhookDiscord):
		fmt.Fprintln(os.Stderr, "--format must be json or discord")
		return 2
	}
	return withCrashStore(func(ctx context.Context, _ config.Config, pool *pgxpool.Pool) error {
		store := alert.NewStore(pool)
		r := alert.Rule{Format: api.WebhookFormat(*format)}
		if *id > 0 {
			var err error
			if r, err = store.Rule(ctx, *id); errors.Is(err, alert.ErrNotFound) {
				return api.Errorf(api.CodeNotFound, "no alert rule %d", *id)
			} else if err != nil {
				return err
			}
		}
		a, err := store.IssueAlert(ctx, *ref, k, time.Now())
		if errors.Is(err, alert.ErrNotFound) {
			return api.Errorf(api.CodeNotFound, "no issue %s", *ref)
		}
		if err != nil {
			return err
		}
		a.RuleID, a.Rule = r.ID, r.Name
		a.DeepLink = alert.ServerDeepLink(a.DeepLink, os.Getenv("HACHI_PUBLIC_HOST"))
		body, err := alert.Body(r, a)
		if err != nil {
			return err
		}
		if *id > 0 {
			fmt.Fprintf(os.Stderr, "rule %d (%s, %s → %s): matches %s %s = %v\n", r.ID, r.Name, r.Format,
				alert.MaskURL(r.WebhookURL), k, a.Issue.ShortID, r.Matches(k, a.Project.ID, a.Issue.Level, a.Event.Environment))
		}
		var out bytes.Buffer
		if err := json.Indent(&out, body, "", "  "); err != nil {
			return err
		}
		out.WriteByte('\n')
		_, err = os.Stdout.Write(out.Bytes())
		return err
	})
}
