package main

import (
	"context"
	"flag"
	"fmt"
	"strconv"

	"github.com/xcc3641/hachi/internal/auth"
)

func init() {
	registerAdmin("key", "create | list | disable | enable ingest keys (hk_pub_ and DSN keys)", func(args []string) int {
		return subcommands("key", args, map[string]func([]string) int{
			"create":  adminKeyCreate,
			"list":    adminKeyList,
			"disable": func(a []string) int { return adminKeySetDisabled(a, true) },
			"enable":  func(a []string) int { return adminKeySetDisabled(a, false) },
			"variant": adminKeyVariant,
		})
	})
}

func adminKeyCreate(args []string) int {
	fl := flag.NewFlagSet("key create", flag.ContinueOnError)
	project := fl.String("project", "", "project slug or id (required)")
	kind := fl.String("kind", auth.KeyAnalytics, "analytics (hk_pub_…) | sentry (DSN public key) | umami (website id)")
	value := fl.String("key", "", "kind umami only: the existing Umami website id (UUID) to register as is")
	name := fl.String("name", "", "label")
	variant := fl.String("variant", "", "App variant of the project this key ingests for (D34), e.g. ja")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *project == "" {
		fl.Usage()
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		k, err := svc.CreateIngestKeyValue(ctx, auth.ServerActor, *project, *kind, *value, *name)
		if err != nil {
			return err
		}
		if *variant != "" {
			if k, err = svc.SetKeyVariant(ctx, auth.ServerActor, k.ID, *variant); err != nil {
				return fmt.Errorf("key %d created, variant not set: %w", k.ID, err)
			}
		}
		if *asJSON {
			return printJSON(k)
		}
		fmt.Printf("key      %s\nid       %d\nproject  %s\nkind     %s\n", k.Key, k.ID, k.Project, k.Kind)
		if k.Variant != "" {
			fmt.Printf("variant  %s\n", k.Variant)
		}
		if k.Kind == auth.KeyUmami {
			fmt.Println("note     web source of the project; script: <script defer src=\"https://<hachi host>/script.js\" data-website-id=\"" + k.Key + "\"></script>")
		}
		return nil
	})
}

func adminKeyList(args []string) int {
	fl := flag.NewFlagSet("key list", flag.ContinueOnError)
	project := fl.String("project", "", "only this project (slug or id)")
	kind := fl.String("kind", "", "only analytics | sentry")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		keys, err := svc.ListKeys(ctx, *project, *kind)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(map[string]any{"keys": keys})
		}
		rows := make([][]string, 0, len(keys))
		for _, k := range keys {
			state := "active"
			if k.Disabled {
				state = "disabled"
			}
			rows = append(rows, []string{strconv.FormatInt(k.ID, 10), k.Project, k.Kind, orDash(k.Variant), k.Key, orDash(k.Name), state,
				fmtMs(k.CreatedMs), fmtMs(k.LastUsedMs)})
		}
		table("ID\tPROJECT\tKIND\tVARIANT\tKEY\tNAME\tSTATE\tCREATED\tLAST USED", rows)
		return nil
	})
}

func adminKeySetDisabled(args []string, disabled bool) int {
	fl := flag.NewFlagSet("key disable|enable", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	pos, ok := parseFlags(fl, args)
	if !ok {
		return 2
	}
	if len(pos) != 1 {
		return fail(usageErr("usage: hachi admin key disable|enable <id> [--json]"))
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil {
		return fail(usageErr("id must be an integer"))
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		k, err := svc.SetKeyDisabled(ctx, auth.ServerActor, id, disabled)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(k)
		}
		fmt.Printf("key %d (%s) disabled=%v\n", k.ID, k.Project, k.Disabled)
		return nil
	})
}

// `hachi admin key variant <id> <variant>`: what the key ingests belongs to
// that App variant of its project (D34); "" (two quotes) clears it.
func adminKeyVariant(args []string) int {
	fl := flag.NewFlagSet("key variant", flag.ContinueOnError)
	pos, ok := parseFlags(fl, args)
	if !ok {
		return 2
	}
	if len(pos) != 2 {
		fmt.Println("usage: hachi admin key variant <id> <variant | \"\">")
		return 2
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil {
		return fail(usageErr("bad key id %q", pos[0]))
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		k, err := svc.SetKeyVariant(ctx, auth.ServerActor, id, pos[1])
		if err != nil {
			return err
		}
		fmt.Printf("key %d (%s %s) variant %s\n", k.ID, k.Project, k.Kind, orDash(k.Variant))
		return nil
	})
}
