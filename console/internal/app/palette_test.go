package app

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
	"github.com/xcc3641/hachi/pkg/api"
)

func TestParseShortIDQuery(t *testing.T) {
	ok := map[string]string{
		"clipapp-26":   "CLIPAPP-26",
		" DEMO-1 ":     "DEMO-1",
		"crash-demo-7": "CRASH-DEMO-7",
	}
	for in, want := range ok {
		got, matched := ParseShortIDQuery(in)
		if !matched || got != want {
			t.Errorf("ParseShortIDQuery(%q) = %q %v, want %q true", in, got, matched, want)
		}
	}
	for _, bad := range []string{"", "demo", "demo-", "demo-0", "-1", "26", "a b-1"} {
		if got, matched := ParseShortIDQuery(bad); matched {
			t.Errorf("ParseShortIDQuery(%q) = %q true, want false", bad, got)
		}
	}
}

func TestShortcutPages(t *testing.T) {
	ps := ShortcutPages(pages.All, false)
	if len(ps) != 9 {
		t.Fatalf("len = %d, want 9", len(ps))
	}
	if ps[0].ID != "home" || ps[1].ID != "all-issues" || ps[2].ID != "overview" {
		t.Errorf("first 3 shortcut pages = %s, %s, %s", ps[0].ID, ps[1].ID, ps[2].ID)
	}
	for _, p := range ps {
		if p.ID == "settings" || p.ID == "gallery" {
			t.Errorf("unexpected page %q in ⌘1–9", p.ID)
		}
	}
}

func TestBuildPaletteItemsAndCursor(t *testing.T) {
	projs := []api.Project{
		{ID: 1, Slug: "demo", Name: "Demo App", ShortPrefix: "DEMO"},
		{ID: 2, Slug: "clipapp", Name: "Clipapp", ShortPrefix: "CLIPAPP"},
		{ID: 3, Slug: "old-web", Name: "Old Web", Disabled: true},
	}

	// Empty query: lists pages (with shortcuts) and enabled projects (disabled omitted).
	all := BuildPaletteItems("", pages.All, false, "/home", projs, "demo", nil)
	var hasHomeShortcut, hasDemo, hasDisabled bool
	for _, it := range all {
		if it.Kind == PalettePage && it.Path == "/home" && it.Shortcut == "⌘1" {
			hasHomeShortcut = true
		}
		if it.Kind == PaletteProject && it.Project.Slug == "demo" && it.Active {
			hasDemo = true
		}
		if it.Kind == PaletteProject && it.Project.Slug == "old-web" {
			hasDisabled = true
		}
	}
	if !hasHomeShortcut || !hasDemo || hasDisabled {
		t.Fatalf("empty query: home=%v demo=%v disabled=%v", hasHomeShortcut, hasDemo, hasDisabled)
	}

	// Short ID query without server results offers direct jump.
	direct := BuildPaletteItems("clipapp-42", pages.All, false, "/home", projs, "demo", nil)
	if len(direct) == 0 || direct[0].Kind != PaletteIssueDirect || direct[0].ShortID != "CLIPAPP-42" {
		t.Fatalf("direct short ID = %+v", direct)
	}

	// Short ID query when server also returned that issue deduplicates into the rich row.
	issues := []api.Issue{{ID: 9, ShortID: "CLIPAPP-42", Project: "clipapp", Title: "Encoder closed"}}
	rich := BuildPaletteItems("clipapp-42", pages.All, false, "/home", projs, "demo", issues)
	if len(rich) != 1 || rich[0].Kind != PaletteIssue || rich[0].IssuePr != "clipapp" {
		t.Fatalf("rich short ID = %+v", rich)
	}

	// Project filter matches slug / prefix.
	projOnly := BuildPaletteItems("clip", pages.All, false, "/home", projs, "demo", nil)
	if len(projOnly) != 1 || projOnly[0].Kind != PaletteProject || projOnly[0].Project.Slug != "clipapp" {
		t.Fatalf("project filter = %+v", projOnly)
	}

	// Cursor wrap & clamp.
	if MoveCursor(0, -1, 5) != 4 || MoveCursor(4, 1, 5) != 0 || MoveCursor(0, 1, 0) != -1 {
		t.Error("MoveCursor")
	}
	if ClampCursor(9, 3) != 2 || ClampCursor(-2, 3) != 0 || ClampCursor(0, 0) != -1 {
		t.Error("ClampCursor")
	}
}

func TestShortcutsAndPaletteNavigation(t *testing.T) {
	h := newHarness(t, true)
	h.until("online", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
	h.until("projects", func() bool { return len(h.a.cur.projectList()) == 2 })

	// ⌘2 jumps to /all-issues; ⌘3 jumps to /overview.
	h.tt.Key(ui.Cmd, ui.Key2)
	h.until("all-issues", func() bool { return h.a.cur.router.Path() == "/all-issues" })
	h.tt.Key(ui.Cmd, ui.Key3)
	h.until("overview", func() bool { return h.a.cur.router.Path() == "/overview" })

	// ⌘K opens the palette, typing a short ID and pressing Enter navigates to the issue.
	h.tt.Key(ui.Cmd, ui.KeyK)
	h.until("palette open", func() bool { return h.a.palette.open })
	h.a.palette.query = "DEMO-7"
	h.tt.Frame()
	h.a.executePaletteItem(BuildPaletteItems("DEMO-7", h.a.pages, h.a.opts.Dev, h.a.cur.router.Path(), h.a.cur.switchable(), h.a.cur.project, nil)[0])
	h.until("issue DEMO-7", func() bool { return !h.a.palette.open && h.a.cur.router.Path() == "/issues/DEMO-7" })
}
