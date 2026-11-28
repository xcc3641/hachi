package main

import (
	"flag"
	"fmt"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

var releaseVerbs = verbs{"list": releasesList}

var debugFileVerbs = verbs{"list": debugFilesList}

func releasesList(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi releases list", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var req api.ReleaseListRequest
	fl.StringVar(&req.Sort, "sort", api.ReleaseSortVersion, "version (newest version first) | created")
	fl.IntVar(&req.Limit, "limit", 0, "releases per page (default 50, max 1000)")
	fl.StringVar(&req.Cursor, "cursor", "", "next_cursor of the previous page")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	if req.Sort != api.ReleaseSortVersion && req.Sort != api.ReleaseSortCreated {
		return e.fail(cf.json, usagef("--sort must be version or created"))
	}
	if req.Limit < 0 || req.Limit > 1000 {
		return e.fail(cf.json, usagef("--limit must be 1..1000"))
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	req.Project = c.project
	resp, err := c.c.Releases(e.ctx(), req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	crashfmt.Releases(e.stdout, resp.Releases, cliLoc())
	if resp.NextCursor != "" {
		fmt.Fprintf(e.stdout, "\nmore: --cursor %s\n", resp.NextCursor)
	}
	return exitOK
}

func debugFilesList(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi debug-files list", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var req api.DebugFileListRequest
	fl.StringVar(&req.DebugID, "debug-id", "", "only this debug id")
	kind := fl.String("kind", "", "dart_elf | dsym | dart_symbol_map | proguard")
	fl.IntVar(&req.Limit, "limit", 0, "files per page (default 50, max 1000)")
	fl.StringVar(&req.Cursor, "cursor", "", "next_cursor of the previous page")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	switch k := api.DebugFileKind(*kind); k {
	case "", api.KindDartELF, api.KindDSYM, api.KindDartSymbolMap, api.KindProguard:
		req.Kind = k
	default:
		return e.fail(cf.json, usagef("--kind must be dart_elf, dsym, dart_symbol_map or proguard"))
	}
	if req.Limit < 0 || req.Limit > 1000 {
		return e.fail(cf.json, usagef("--limit must be 1..1000"))
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	req.Project = c.project
	resp, err := c.c.DebugFiles(e.ctx(), req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	crashfmt.DebugFiles(e.stdout, resp.DebugFiles, cliLoc())
	if resp.NextCursor != "" {
		fmt.Fprintf(e.stdout, "\nmore: --cursor %s\n", resp.NextCursor)
	}
	return exitOK
}
