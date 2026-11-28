package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/xcc3641/hachi/internal/auth"
)

// adminProjectIcon is `hachi admin project icon set | clear`.
func adminProjectIcon(args []string) int {
	return subcommands("project icon", args, map[string]func([]string) int{
		"set":   adminProjectIconSet,
		"clear": adminProjectIconClear,
	})
}

func adminProjectIconSet(args []string) int {
	fl := flag.NewFlagSet("project icon set", flag.ContinueOnError)
	project := fl.String("project", "", "project slug (required)")
	file := fl.String("file", "", "PNG, JPEG, GIF or SVG file; - reads stdin (required). Bitmaps are fitted into 128 px")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *project == "" || *file == "" {
		fl.Usage()
		return 2
	}
	var (
		data []byte
		err  error
	)
	if *file == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, 32<<20))
	} else {
		data, err = os.ReadFile(*file)
	}
	if err != nil {
		return fail(err)
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		p, err := svc.SetProjectIcon(ctx, auth.ServerActor, *project, data)
		if err != nil {
			return err
		}
		fmt.Printf("project %s icon %s\n", p.Slug, p.Icon)
		return nil
	})
}

func adminProjectIconClear(args []string) int {
	fl := flag.NewFlagSet("project icon clear", flag.ContinueOnError)
	project := fl.String("project", "", "project slug (required)")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *project == "" {
		fl.Usage()
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		p, err := svc.SetProjectIcon(ctx, auth.ServerActor, *project, nil)
		if err != nil {
			return err
		}
		fmt.Printf("project %s icon cleared\n", p.Slug)
		return nil
	})
}
