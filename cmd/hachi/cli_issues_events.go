package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

var eventVerbs = verbs{"show": eventsShow}

var attachmentVerbs = verbs{"get": attachmentsGet}

// eventsShow is `events show <event_id|short ID|id>`: an event id shows that
// event; an issue ref shows the issue's latest event (crashlite's
// `events show <issue>`).
func eventsShow(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi events show", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	frames := fl.String("frames", "in-app", "in-app | all")
	md := fl.Bool("markdown", false, "print Markdown for an issue or a chat (title, environment table, stack, breadcrumbs)")
	pos, ok := parseArgs(e, fl, args)
	if !ok {
		return exitUsage
	}
	mode, okMode := crashfmt.ParseFrameMode(*frames)
	switch {
	case len(pos) != 1:
		return e.fail(cf.json, usagef("usage: hachi events show <event_id|short ID> [--frames in-app|all] [--markdown]"))
	case !okMode:
		return e.fail(cf.json, usagef("--frames must be in-app or all"))
	case *md && cf.json:
		return e.fail(true, usagef("--markdown and --json are exclusive"))
	}
	arg := strings.TrimSpace(pos[0])
	var ref string
	if !isEventID(arg) {
		var err error
		if ref, err = normalizeIssueRef(arg); err != nil {
			return e.fail(cf.json, usagef("%q is not an event id (32 hex) or an issue short ID", arg))
		}
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	id, project := strings.ReplaceAll(strings.ToLower(arg), "-", ""), cf.project
	if ref != "" {
		is, err := c.c.Issue(e.ctx(), ref)
		if err != nil {
			return e.fail(cf.json, err)
		}
		if is.LatestEvent == nil {
			return e.fail(cf.json, api.Errorf(api.CodeNotFound, "issue %s has no stored events", is.ShortID))
		}
		id, project = is.LatestEvent.EventID, is.Project
	}
	ev, err := c.c.CrashEvent(e.ctx(), id, api.CrashEventRequest{Project: project})
	if err != nil {
		return e.fail(cf.json, err)
	}
	switch {
	case cf.json:
		return e.printJSON(ev)
	case *md:
		crashfmt.EventMarkdown(e.stdout, *ev, mode, cliLoc())
	default:
		crashfmt.EventText(e.stdout, *ev, mode, cliLoc())
	}
	return exitOK
}

// attachmentsGet is `attachments get <id> [-o file]`: the bytes go to the
// file (or stdout with -o - / no -o). --json prints what was saved.
func attachmentsGet(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi attachments get", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, false)
	out := fl.String("o", "", "write to this file (- or empty = stdout)")
	pos, ok := parseArgs(e, fl, args)
	if !ok {
		return exitUsage
	}
	if len(pos) != 1 {
		return e.fail(cf.json, usagef("usage: hachi attachments get <id> -o <file>"))
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil || id <= 0 {
		return e.fail(cf.json, usagef("attachment id must be a positive integer"))
	}
	toStdout := *out == "" || *out == "-"
	if toStdout && cf.json {
		return e.fail(true, usagef("--json needs -o <file>"))
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	a, err := c.c.Attachment(e.ctx(), id)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if toStdout {
		_, _ = e.stdout.Write(a.Data)
		return exitOK
	}
	if err := os.WriteFile(*out, a.Data, 0o600); err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		abs, _ := filepath.Abs(*out)
		return e.printJSON(struct {
			ID          int64  `json:"id"`
			Filename    string `json:"filename"`
			ContentType string `json:"content_type"`
			Size        int    `json:"size"`
			SavedTo     string `json:"saved_to"`
		}{id, a.Filename, a.ContentType, len(a.Data), abs})
	}
	fmt.Fprintf(e.stdout, "saved %d bytes (%s) to %s\n", len(a.Data), orDash(a.Filename), *out)
	return exitOK
}
