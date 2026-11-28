package main

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/pkg/api"
)

func init() {
	registerAdmin("pair", "make a one-time console pair code (8 chars, 10 min)", adminPair)
	registerAdmin("device", "list | revoke paired consoles", func(args []string) int {
		return subcommands("device", args, map[string]func([]string) int{
			"list":   adminDeviceList,
			"revoke": adminDeviceRevoke,
		})
	})
}

func adminPair(args []string) int {
	fl := flag.NewFlagSet("pair", flag.ContinueOnError)
	role := fl.String("role", "", "admin | member | viewer (required)")
	name := fl.String("name", "", "suggested device name, e.g. \"小明的 MacBook\"")
	projects := fl.String("project", "", "comma-separated project slugs (empty = all projects)")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *role == "" {
		fl.Usage()
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		slugs := splitList(*projects)
		ids, err := svc.ProjectIDs(ctx, slugs)
		if err != nil {
			return err
		}
		code, exp, err := svc.CreatePairCode(ctx, auth.ServerActor, api.Role(*role), ids, *name)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(api.PairCode{Code: code, Role: api.Role(*role), Projects: slugs, ExpiresMs: exp.UnixMilli()})
		}
		fmt.Printf("pair code  %s\n", code)
		fmt.Printf("role       %s\n", *role)
		fmt.Printf("projects   %s\n", orDash(strings.Join(slugs, ",")))
		fmt.Printf("expires    %s (in %s, one use)\n", exp.Local().Format("2006-01-02 15:04:05"), time.Until(exp).Round(time.Second))
		return nil
	})
}

func adminDeviceList(args []string) int {
	fl := flag.NewFlagSet("device list", flag.ContinueOnError)
	all := fl.Bool("all", false, "include revoked devices")
	asJSON := fl.Bool("json", false, "print JSON")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		ds, err := svc.ListDevices(ctx, *all)
		if err != nil {
			return err
		}
		if *asJSON {
			out := api.DeviceListResponse{Devices: make([]api.Device, len(ds))}
			for i, d := range ds {
				out.Devices[i] = d.Device
			}
			return printJSON(out)
		}
		rows := make([][]string, 0, len(ds))
		for _, d := range ds {
			rows = append(rows, []string{strconv.FormatInt(d.ID, 10), d.Name, string(d.Role),
				orDash(strings.Join(d.Projects, ",")), fmtMs(d.CreatedMs), fmtMs(d.LastUsedMs), fmtMs(d.RevokedMs)})
		}
		table("ID\tNAME\tROLE\tPROJECTS\tPAIRED\tLAST USED\tREVOKED", rows)
		return nil
	})
}

func adminDeviceRevoke(args []string) int {
	fl := flag.NewFlagSet("device revoke", flag.ContinueOnError)
	asJSON := fl.Bool("json", false, "print JSON")
	pos, ok := parseFlags(fl, args)
	if !ok {
		return 2
	}
	if len(pos) != 1 {
		return fail(usageErr("usage: hachi admin device revoke <id> [--json]"))
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil {
		return fail(usageErr("id must be an integer"))
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		d, err := svc.RevokeDevice(ctx, auth.ServerActor, id)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(d.Device)
		}
		fmt.Printf("device %d (%s) revoked at %s\n", d.ID, d.Name, fmtMs(d.RevokedMs))
		return nil
	})
}
