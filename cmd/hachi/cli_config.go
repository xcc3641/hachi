package main

// Client side of the CLI, shared by every command that talks to a hachi
// server over HTTP (`hachi query …`, later `hachi issues …`). Server-side
// commands (`hachi admin`, `migrate`, `serve`) do not use any of this.
//
// Settings resolve, highest first: flags (--url, --token, --project) >
// environment (HACHI_URL, HACHI_TOKEN, HACHI_PROJECT) > the config file
// ~/.config/hachi/cli.json (mode 0600) written by `hachi login`.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

func init() {
	register("login", "save --url and --token for client commands (checks them with /v1/me)", func(args []string) int { return cliLogin(osEnv(), args) })
	register("whoami", "show the token and server the client commands use", func(args []string) int { return cliWhoami(osEnv(), args) })
}

// cliEnv is the process environment of a client command; tests replace it.
type cliEnv struct {
	stdout, stderr io.Writer
	stdin          io.Reader
	getenv         func(string) string
	home           string
	now            func() time.Time
	userAgent      string
}

func osEnv() *cliEnv {
	home, _ := os.UserHomeDir()
	return &cliEnv{stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin, getenv: os.Getenv, home: home, now: time.Now,
		userAgent: "hachi-cli/" + gitSHA}
}

// cliConfig is ~/.config/hachi/cli.json.
type cliConfig struct {
	URL     string `json:"url"`
	Token   string `json:"token"`
	Project string `json:"project,omitempty"`
}

func (e *cliEnv) configPath() string {
	return filepath.Join(e.home, ".config", "hachi", "cli.json")
}

func (e *cliEnv) loadConfig() (cliConfig, error) {
	var c cliConfig
	b, err := os.ReadFile(e.configPath())
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", e.configPath(), err)
	}
	return c, nil
}

// saveConfig writes the file 0600 in a 0700 directory, atomically.
func (e *cliEnv) saveConfig(c cliConfig) error {
	p := e.configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// connFlags are the connection flags of every client command.
type connFlags struct {
	url, token, project string
	json                bool
	timeout             time.Duration
}

func (c *connFlags) register(fl *flag.FlagSet, withProject bool) {
	fl.StringVar(&c.url, "url", "", "server URL (else HACHI_URL, else the config file)")
	fl.StringVar(&c.token, "token", "", "CLI or device token (else HACHI_TOKEN, else the config file)")
	if withProject {
		fl.StringVar(&c.project, "project", "", "project slug or id (else HACHI_PROJECT, else the config file)")
	}
	fl.BoolVar(&c.json, "json", false, "print the server's JSON response")
	fl.DurationVar(&c.timeout, "timeout", client.DefaultTimeout, "HTTP timeout")
}

// conn is a resolved connection.
type conn struct {
	url, project string
	c            *client.Client
}

func pick(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// connect resolves url / token / project in priority order.
func (e *cliEnv) connect(f connFlags, needProject bool) (*conn, error) {
	cfg, err := e.loadConfig()
	if err != nil {
		return nil, err
	}
	u := strings.TrimRight(pick(f.url, e.getenv("HACHI_URL"), cfg.URL), "/")
	tok := pick(f.token, e.getenv("HACHI_TOKEN"), cfg.Token)
	proj := pick(f.project, e.getenv("HACHI_PROJECT"), cfg.Project)
	if u == "" {
		return nil, usagef("no server: pass --url, set HACHI_URL or run `hachi login`")
	}
	if err := checkURL(u); err != nil {
		return nil, err
	}
	if tok == "" {
		return nil, api.Errorf(api.CodeUnauthorized, "no token: pass --token, set HACHI_TOKEN or run `hachi login`")
	}
	if needProject && proj == "" {
		return nil, usagef("no project: pass --project, set HACHI_PROJECT or save one with `hachi login --project`")
	}
	return &conn{url: u, project: proj, c: client.New(u, tok, client.Options{Timeout: f.timeout, UserAgent: e.userAgent})}, nil
}

// checkURL refuses to send a token in clear text except to this machine.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return usagef("bad server URL %q", raw)
	}
	if u.Scheme == "http" {
		h := u.Hostname()
		if ip := net.ParseIP(h); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return usagef("refusing to send a token over http to %s; use https", h)
		}
	}
	return nil
}

func (e *cliEnv) ctx() context.Context { return context.Background() }

// --- login / whoami ---

func cliLogin(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi login", flag.ContinueOnError)
	var f connFlags
	f.register(fl, true)
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	if f.url == "" || f.token == "" {
		return e.fail(f.json, usagef("usage: hachi login --url https://hachi.example.com --token hk_cli_… [--project slug]"))
	}
	c, err := e.connect(connFlags{url: f.url, token: f.token, timeout: f.timeout}, false)
	if err != nil {
		return e.fail(f.json, err)
	}
	me, err := c.c.Me(e.ctx())
	if err != nil {
		return e.fail(f.json, err)
	}
	if err := e.saveConfig(cliConfig{URL: c.url, Token: f.token, Project: f.project}); err != nil {
		return e.fail(f.json, err)
	}
	if f.json {
		return e.printJSON(me)
	}
	fmt.Fprintf(e.stdout, "logged in to %s as %s:%s (%s); saved %s\n", c.url, me.Kind, me.Name, me.Role, e.configPath())
	return 0
}

func cliWhoami(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi whoami", flag.ContinueOnError)
	var f connFlags
	f.register(fl, true)
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	c, err := e.connect(f, false)
	if err != nil {
		return e.fail(f.json, err)
	}
	me, err := c.c.Me(e.ctx())
	if err != nil {
		return e.fail(f.json, err)
	}
	if f.json {
		return e.printJSON(me)
	}
	projects := "all"
	if len(me.Projects) > 0 {
		projects = strings.Join(me.Projects, ",")
	}
	e.table([]string{"server", "token", "role", "projects", "default project"},
		[][]string{{c.url, string(me.Kind) + ":" + me.Name, string(me.Role), projects, orDash(c.project)}})
	return 0
}
