package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/pkg/api"
)

// adminProjectRename is `hachi admin project rename`: the display name
// only; the slug, short prefix and DSN stay.
func adminProjectRename(args []string) int {
	fl := flag.NewFlagSet("project rename", flag.ContinueOnError)
	project := fl.String("project", "", "project slug (required)")
	name := fl.String("name", "", "new display name (required)")
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	if *project == "" || *name == "" {
		fl.Usage()
		return 2
	}
	return withService(func(ctx context.Context, svc *auth.Service) error {
		p, err := svc.UpdateProject(ctx, auth.ServerActor, *project, api.ProjectPatch{Name: name})
		if err != nil {
			return err
		}
		fmt.Printf("project %s name %s\n", p.Slug, p.Name)
		return nil
	})
}
