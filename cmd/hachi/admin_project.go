package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/pkg/api"
)

func init() {
	registerAdmin("project", "create | list | rename projects, set their icons", func(args []string) int {
		return subcommands("project", args, map[string]func([]string) int{
			"create": adminProjectCreate,
			"list":   adminProjectList,
			"icon":   adminProjectIcon,
			"rename": adminProjectRename,
		})
	})
}

func adminProjectCreate(args []string) int {
	fl := flag.NewFlagSet("project create", flag.ContinueOnError)
	slug := fl.String("slug", "", "project slug, e.g. clipapp (required)")
	name := fl.String("name", "", "display name (default: slug)")
	prefix := fl.String("prefix", "", "short ID prefix, e.g. CLIPAPP (required; never reusable)")
	sentry := fl.String("sentry-project", "", "DSN project segment (default: new UUIDv4)")
	host := fl.String("host", os.Getenv("HACHI_PUBLIC_HOST"), "public host for the printed DSN ($HACHI_PUBLIC_HOST)")
	srcs := fl.String("sources", "", "comma-separated sources: app, web (default app; a web site only: web)")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *slug == "" || *prefix == "" {
		fl.Usage()
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		var sources []api.Source
		for _, v := range strings.Split(*srcs, ",") {
			if v = strings.TrimSpace(v); v != "" {
				sources = append(sources, api.Source(v))
			}
		}
		p, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{
			Slug: *slug, Name: *name, ShortPrefix: *prefix, SentryProject: *sentry, Sources: sources})
		if err != nil {
			return err
		}
		p = auth.WithDSN(*host, p)
		keys, err := svc.ListKeys(ctx, strconv.FormatInt(p.ID, 10), auth.KeyAnalytics)
		if err != nil {
			return err
		}
		ingest := ""
		if len(keys) > 0 {
			ingest = keys[0].Key
		}
		if *asJSON {
			return printJSON(struct {
				api.Project
				IngestKey string `json:"ingest_key"`
			}{p, ingest})
		}
		fmt.Printf("project         %s (id %d)\n", p.Slug, p.ID)
		fmt.Printf("short prefix    %s\n", p.ShortPrefix)
		fmt.Printf("sentry project  %s\n", p.SentryProject)
		fmt.Printf("dsn public key  %s\n", p.DSNPublicKey)
		fmt.Printf("dsn             %s\n", orDash(p.DSN))
		fmt.Printf("ingest key      %s\n", ingest)
		return nil
	})
}

func adminProjectList(args []string) int {
	fl := flag.NewFlagSet("project list", flag.ContinueOnError)
	host := fl.String("host", os.Getenv("HACHI_PUBLIC_HOST"), "public host for DSNs ($HACHI_PUBLIC_HOST)")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		ps, err := svc.ListProjects(ctx)
		if err != nil {
			return err
		}
		for i := range ps {
			ps[i] = auth.WithDSN(*host, ps[i])
		}
		if *asJSON {
			return printJSON(api.ProjectListResponse{Projects: ps})
		}
		rows := make([][]string, 0, len(ps))
		for _, p := range ps {
			state := "active"
			if p.Disabled {
				state = "disabled"
			}
			rows = append(rows, []string{strconv.FormatInt(p.ID, 10), p.Slug, p.Name, p.ShortPrefix, p.SentryProject,
				p.DSNPublicKey, state, fmtMs(p.CreatedMs), orDash(p.Icon)})
		}
		table("ID\tSLUG\tNAME\tPREFIX\tSENTRY PROJECT\tDSN KEY\tSTATE\tCREATED\tICON", rows)
		return nil
	})
}
