package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/pkg/api"
)

func init() {
	registerAdmin("token", "create | list | revoke CLI and upload tokens", func(args []string) int {
		return subcommands("token", args, map[string]func([]string) int{
			"create": adminTokenCreate,
			"list":   adminTokenList,
			"revoke": adminTokenRevoke,
		})
	})
}

func adminTokenCreate(args []string) int {
	fl := flag.NewFlagSet("token create", flag.ContinueOnError)
	kind := fl.String("kind", "", "cli | upload (required)")
	role := fl.String("role", "", "cli only: admin | member | viewer")
	projects := fl.String("project", "", "comma-separated project slugs; upload needs exactly one; empty = all (cli)")
	name := fl.String("name", "", "label (required)")
	days := fl.Int("expires-days", 0, "expire after N days (0 = never)")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *kind == "" || *name == "" {
		fl.Usage()
		return 2
	}
	req := api.TokenCreate{Kind: api.TokenKind(*kind), Name: *name, Role: api.Role(*role), Projects: splitList(*projects)}
	if *days > 0 {
		req.ExpiresMs = time.Now().AddDate(0, 0, *days).UnixMilli()
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		created, err := svc.CreateToken(ctx, auth.ServerActor, req)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(created)
		}
		t := created.Token
		fmt.Printf("id       %d\nkind     %s\nname     %s\nrole     %s\nprojects %s\nexpires  %s\n",
			t.ID, t.Kind, t.Name, orDash(string(t.Role)), orDash(strings.Join(t.Projects, ",")), fmtMs(t.ExpiresMs))
		fmt.Printf("secret   %s\n", created.Secret)
		fmt.Fprintln(os.Stderr, "(the secret is shown only now; hachi keeps only its SHA-256)")
		return nil
	})
}

func adminTokenList(args []string) int {
	fl := flag.NewFlagSet("token list", flag.ContinueOnError)
	all := fl.Bool("all", false, "include revoked tokens")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		ts, err := svc.ListTokens(ctx, *all)
		if err != nil {
			return err
		}
		if *asJSON {
			out := api.TokenListResponse{Tokens: make([]api.Token, len(ts))}
			for i, t := range ts {
				out.Tokens[i] = t.Token
			}
			return printJSON(out)
		}
		rows := make([][]string, 0, len(ts))
		for _, t := range ts {
			rows = append(rows, []string{strconv.FormatInt(t.ID, 10), string(t.Kind), t.Name, orDash(t.Prefix),
				orDash(string(t.Role)), orDash(strings.Join(t.Projects, ",")), fmtMs(t.LastUsedMs), fmtMs(t.ExpiresMs),
				fmtMs(t.RevokedMs)})
		}
		table("ID\tKIND\tNAME\tPREFIX\tROLE\tPROJECTS\tLAST USED\tEXPIRES\tREVOKED", rows)
		return nil
	})
}

func adminTokenRevoke(args []string) int {
	fl := flag.NewFlagSet("token revoke", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	pos, ok := parseFlags(fl, args)
	if !ok {
		return 2
	}
	if len(pos) != 1 {
		return fail(usageErr("usage: hachi admin token revoke <id> [--json]"))
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil {
		return fail(usageErr("id must be an integer"))
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		t, err := svc.RevokeToken(ctx, auth.ServerActor, id)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(t.Token)
		}
		fmt.Printf("token %d (%s) revoked at %s\n", t.ID, t.Name, fmtMs(t.RevokedMs))
		return nil
	})
}
