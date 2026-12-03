// Package buildinfo holds the console's own version, commit and build time,
// and formats both the App and connected server versions for display, hover
// tooltips and clipboard copy.
package buildinfo

import (
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/xcc3641/hachi/pkg/api"
)

// Build-time overrides injected via -ldflags -X. When unset (for example in a
// packaged build that does not pass MYGO_LDFLAGS), Current falls back to
// mygo.App.Version(), runtime/debug.ReadBuildInfo() VCS metadata, and the
// packaged executable's modification time.
var (
	Version   string
	Commit    string
	BuildTime string
)

// Info is the resolved build identity of this console binary.
type Info struct {
	Version    string // semantic version, e.g. "0.0.1" (fallback "dev")
	Commit     string // short git commit, e.g. "1e2d3b7" or "1e2d3b7-dirty"
	FullCommit string // full commit as injected or recorded in VCS info
	BuildTime  string // RFC3339 build timestamp, or ""
}

var (
	probeOnce  sync.Once
	probedBI   *debug.BuildInfo
	probedMod  time.Time
	probedPkgV string
)

func probeRuntime() {
	probeOnce.Do(func() {
		probedPkgV = mygo.App.Version()
		if bi, ok := debug.ReadBuildInfo(); ok {
			probedBI = bi
		}
		if mygo.App.IsPackaged() {
			if exe, err := os.Executable(); err == nil {
				if fi, err := os.Stat(exe); err == nil {
					probedMod = fi.ModTime().UTC()
				}
			}
		}
	})
}

// Current returns the console's resolved build info.
func Current() Info {
	probeRuntime()
	return Resolve(Version, Commit, BuildTime, probedPkgV, probedBI, probedMod)
}

// Resolve combines explicit ldflags overrides with package version, Go VCS
// build info, and packaged executable mtime. Pure for unit tests.
func Resolve(ver, commit, buildTime, pkgVer string, bi *debug.BuildInfo, exeModTime time.Time) Info {
	v := strings.TrimSpace(ver)
	if v == "" {
		v = strings.TrimSpace(pkgVer)
	}
	if v == "" {
		v = "dev"
	}

	var vcsRev, vcsTime string
	var vcsModified bool
	if bi != nil {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				vcsRev = strings.TrimSpace(s.Value)
			case "vcs.time":
				vcsTime = strings.TrimSpace(s.Value)
			case "vcs.modified":
				vcsModified = s.Value == "true"
			}
		}
	}

	fullCommit := cleanRawCommit(commit)
	if fullCommit == "" && vcsRev != "" {
		fullCommit = vcsRev
		if vcsModified && !strings.HasSuffix(fullCommit, "-dirty") {
			fullCommit += "-dirty"
		}
	}
	short := ShortCommit(fullCommit)

	bt := strings.TrimSpace(buildTime)
	if bt == "" && !exeModTime.IsZero() {
		bt = exeModTime.UTC().Format(time.RFC3339)
	}
	if bt == "" && vcsTime != "" {
		bt = vcsTime
	}

	return Info{
		Version:    v,
		Commit:     short,
		FullCommit: fullCommit,
		BuildTime:  bt,
	}
}

func cleanRawCommit(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "unknown") {
		return ""
	}
	return s
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// ShortCommit normalizes a commit hash to 7 hex characters while preserving an
// optional "-dirty" suffix. Empty or "unknown" returns "".
func ShortCommit(s string) string {
	s = cleanRawCommit(s)
	if s == "" {
		return ""
	}
	base, dirty := strings.CutSuffix(s, "-dirty")
	if len(base) > 7 && isHex(base) {
		base = base[:7]
	}
	if dirty {
		return base + "-dirty"
	}
	return base
}

// AppLabel is the compact app version text (without the "App " prefix),
// e.g. "0.0.1 · 1e2d3b7" or "0.0.1".
func (i Info) AppLabel() string {
	v := strings.TrimSpace(i.Version)
	c := ShortCommit(i.Commit)
	if v == "" {
		v = "dev"
	}
	if c == "" || v == c || ShortCommit(v) == c {
		return v
	}
	return v + " · " + c
}

// ServerLabel is the compact connected-server version text (without the "服务 "
// prefix), e.g. "0.1.0 · d774290". When the server reports the same git SHA in
// both Version and Commit, it is shown once and shortened to 7 characters.
func ServerLabel(srv *api.ServerInfo) string {
	if srv == nil {
		return "—"
	}
	rawVer := strings.TrimSpace(srv.Version)
	rawCommit := strings.TrimSpace(srv.Commit)
	ver := rawVer
	if strings.EqualFold(ver, "unknown") {
		ver = ""
	}
	commit := ShortCommit(rawCommit)
	if ver == "" && commit == "" {
		if rawVer != "" {
			return rawVer
		}
		return "—"
	}
	if ver != "" && commit != "" {
		if ver == rawCommit || ShortCommit(ver) == commit {
			return commit
		}
		return ver + " · " + commit
	}
	if ver != "" {
		base, _ := strings.CutSuffix(ver, "-dirty")
		if len(base) > 7 && isHex(base) {
			return ShortCommit(ver)
		}
		return ver
	}
	return commit
}

func serverFullLabel(srv *api.ServerInfo) string {
	if srv == nil {
		return "—"
	}
	rawVer := strings.TrimSpace(srv.Version)
	rawCommit := cleanRawCommit(srv.Commit)
	ver := rawVer
	if strings.EqualFold(ver, "unknown") {
		ver = ""
	}
	if ver == "" && rawCommit == "" {
		if rawVer != "" {
			return rawVer
		}
		return "—"
	}
	if ver != "" && rawCommit != "" {
		if ver == rawCommit {
			return rawCommit
		}
		return ver + " · " + rawCommit
	}
	if ver != "" {
		return ver
	}
	return rawCommit
}

// BuildTimeDisplay formats BuildTime in loc (default time.Local) as
// "2006-01-02 15:04", or "" when unavailable.
func (i Info) BuildTimeDisplay(loc *time.Location) string {
	raw := strings.TrimSpace(i.BuildTime)
	if raw == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return raw
	}
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("2006-01-02 15:04")
}

// HoverTooltip returns the hover text for the sidebar version block.
func (i Info) HoverTooltip(loc *time.Location) string {
	if bt := i.BuildTimeDisplay(loc); bt != "" {
		return "构建时间 " + bt
	}
	return "点击复制版本信息"
}

// CopyText formats the full App and server version information for the clipboard.
func (i Info) CopyText(srv *api.ServerInfo, loc *time.Location) string {
	appLine := "App " + i.appFullLabel()
	var lines []string
	lines = append(lines, appLine)
	if bt := i.BuildTimeDisplay(loc); bt != "" {
		lines = append(lines, "构建时间 "+bt)
	}
	lines = append(lines, "服务 "+serverFullLabel(srv))
	return strings.Join(lines, "\n")
}

func (i Info) appFullLabel() string {
	v := strings.TrimSpace(i.Version)
	if v == "" {
		v = "dev"
	}
	c := cleanRawCommit(i.FullCommit)
	if c == "" {
		c = ShortCommit(i.Commit)
	}
	if c == "" || v == c {
		return v
	}
	return v + " · " + c
}

// Summary is a single-line build summary for CLI --version and startup selftest.
func (i Info) Summary() string {
	s := i.AppLabel()
	if bt := strings.TrimSpace(i.BuildTime); bt != "" {
		s += " (" + bt + ")"
	}
	return s
}
