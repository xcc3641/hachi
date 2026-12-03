package buildinfo

import (
	"runtime/debug"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestShortCommit(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", ""},
		{"  ", ""},
		{"unknown", ""},
		{"abc1234", "abc1234"},
		{"1e2d3b7f95c98d6b9dcc1f42fe57a4e6f30dbe43", "1e2d3b7"},
		{"1e2d3b7f95c9-dirty", "1e2d3b7-dirty"},
		{"abc1234-dirty", "abc1234-dirty"},
		{"not-a-hex-sha", "not-a-hex-sha"},
	}
	for _, tc := range cases {
		if got := ShortCommit(tc.in); got != tc.want {
			t.Errorf("ShortCommit(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolvePrecedence(t *testing.T) {
	bi := &debug.BuildInfo{
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "1e2d3b7f95c98d6b9dcc1f42fe57a4e6f30dbe43"},
			{Key: "vcs.time", Value: "2026-12-03T00:47:50Z"},
			{Key: "vcs.modified", Value: "true"},
		},
	}
	mod := time.Date(2026, 12, 3, 1, 20, 0, 0, time.UTC)

	// Explicit ldflags override everything.
	got := Resolve("0.2.0", "a1b2c3d4e5f6", "2026-12-03T02:00:00Z", "0.0.1", bi, mod)
	if got.Version != "0.2.0" || got.Commit != "a1b2c3d" || got.FullCommit != "a1b2c3d4e5f6" || got.BuildTime != "2026-12-03T02:00:00Z" {
		t.Fatalf("explicit override: %+v", got)
	}

	// Packaged build without ldflags falls back to pkgVer + VCS + exeModTime.
	got = Resolve("", "", "", "0.0.1", bi, mod)
	if got.Version != "0.0.1" || got.Commit != "1e2d3b7-dirty" || got.BuildTime != "2026-12-03T01:20:00Z" {
		t.Fatalf("packaged fallback: %+v", got)
	}

	// Non-packaged build falls back to vcs.time when exeModTime is zero.
	got = Resolve("", "", "", "", bi, time.Time{})
	if got.Version != "dev" || got.Commit != "1e2d3b7-dirty" || got.BuildTime != "2026-12-03T00:47:50Z" {
		t.Fatalf("vcs fallback: %+v", got)
	}

	// Empty everything falls back cleanly.
	got = Resolve("", "", "", "", nil, time.Time{})
	if got.Version != "dev" || got.Commit != "" || got.BuildTime != "" {
		t.Fatalf("empty fallback: %+v", got)
	}
}

func TestAppAndServerLabels(t *testing.T) {
	if got := (Info{Version: "0.0.1", Commit: "1e2d3b7"}).AppLabel(); got != "0.0.1 · 1e2d3b7" {
		t.Errorf("AppLabel = %q", got)
	}
	if got := (Info{Version: "0.0.1"}).AppLabel(); got != "0.0.1" {
		t.Errorf("AppLabel without commit = %q", got)
	}

	cases := []struct {
		srv  *api.ServerInfo
		want string
	}{
		{nil, "—"},
		{&api.ServerInfo{}, "—"},
		{&api.ServerInfo{Version: "0.1.0", Commit: "d774290"}, "0.1.0 · d774290"},
		{&api.ServerInfo{Version: "0.1.0", Commit: "d774290abc12"}, "0.1.0 · d774290"},
		{&api.ServerInfo{Version: "1e2d3b7f95c9", Commit: "1e2d3b7f95c9"}, "1e2d3b7"},
		{&api.ServerInfo{Version: "1e2d3b7f95c9-dirty", Commit: "1e2d3b7f95c9-dirty"}, "1e2d3b7-dirty"},
		{&api.ServerInfo{Version: "0.1.0", Commit: ""}, "0.1.0"},
		{&api.ServerInfo{Version: "", Commit: "d774290abc12"}, "d774290"},
		{&api.ServerInfo{Version: "unknown", Commit: "unknown"}, "unknown"},
	}
	for _, tc := range cases {
		if got := ServerLabel(tc.srv); got != tc.want {
			t.Errorf("ServerLabel(%+v) = %q, want %q", tc.srv, got, tc.want)
		}
	}
}

func TestTooltipAndCopyText(t *testing.T) {
	tokyo := time.FixedZone("JST", 9*3600)
	info := Info{
		Version:    "0.0.1",
		Commit:     "1e2d3b7",
		FullCommit: "1e2d3b7f95c9",
		BuildTime:  "2026-12-03T01:05:00Z",
	}
	if got := info.HoverTooltip(tokyo); got != "构建时间 2026-12-03 10:05" {
		t.Errorf("HoverTooltip = %q", got)
	}
	if got := (Info{Version: "0.0.1"}).HoverTooltip(tokyo); got != "点击复制版本信息" {
		t.Errorf("HoverTooltip empty = %q", got)
	}

	srv := &api.ServerInfo{Version: "0.1.0", Commit: "d774290"}
	wantCopy := "App 0.0.1 · 1e2d3b7f95c9\n构建时间 2026-12-03 10:05\n服务 0.1.0 · d774290"
	if got := info.CopyText(srv, tokyo); got != wantCopy {
		t.Errorf("CopyText =\n%s\nwant:\n%s", got, wantCopy)
	}

	// Server with identical Version and Commit deduplicates cleanly.
	srvSame := &api.ServerInfo{Version: "d774290abc12", Commit: "d774290abc12"}
	wantSame := "App 0.0.1 · 1e2d3b7f95c9\n构建时间 2026-12-03 10:05\n服务 d774290abc12"
	if got := info.CopyText(srvSame, tokyo); got != wantSame {
		t.Errorf("CopyText same =\n%s\nwant:\n%s", got, wantSame)
	}
}
