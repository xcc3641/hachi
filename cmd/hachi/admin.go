package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi admin <name> …` runs on the server straight against Postgres
// (HACHI_PG_DSN). Other cards add their own admin subcommands from
// cmd/hachi/admin_<name>.go:
//
//	func init() { registerAdmin("import", "import crashlite data", runAdminImport) }
var adminCommands = map[string]command{}

// registerAdmin adds `hachi admin <name>`. Call it from init().
func registerAdmin(name, summary string, run func(args []string) int) {
	if _, dup := adminCommands[name]; dup {
		panic("hachi: duplicate admin subcommand " + name)
	}
	adminCommands[name] = command{summary: summary, run: run}
}

func init() {
	register("admin", "server-side management against Postgres: projects, keys, tokens, pairing", runAdmin)
}

func runAdmin(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		adminUsage(os.Stdout)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	cmd, ok := adminCommands[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "hachi admin: unknown command %q\n\n", args[0])
		adminUsage(os.Stderr)
		return 2
	}
	return cmd.run(args[1:])
}

func adminUsage(w io.Writer) {
	names := make([]string, 0, len(adminCommands))
	for n := range adminCommands {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "usage: hachi admin <command> [args]   (HACHI_PG_DSN; every command takes --json)")
	fmt.Fprintln(w, "\ncommands:")
	for _, n := range names {
		fmt.Fprintf(w, "  %-10s %s\n", n, adminCommands[n].summary)
	}
}

// subcommands dispatches `hachi admin <group> <verb> …`.
func subcommands(group string, args []string, verbs map[string]func([]string) int) int {
	if len(args) > 0 {
		if run, ok := verbs[args[0]]; ok {
			return run(args[1:])
		}
	}
	names := make([]string, 0, len(verbs))
	for n := range verbs {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintf(os.Stderr, "usage: hachi admin %s <%s> [flags]\n", group, strings.Join(names, "|"))
	return 2
}

// parseFlags parses flags and positionals in any order ("revoke 7 --json").
func parseFlags(fl *flag.FlagSet, args []string) ([]string, bool) {
	fl.SetOutput(os.Stderr)
	var pos []string
	for {
		if err := fl.Parse(args); err != nil {
			return nil, false
		}
		if fl.NArg() == 0 {
			return pos, true
		}
		pos = append(pos, fl.Arg(0))
		args = fl.Args()[1:]
	}
}

// withService opens Postgres, builds an auth.Service and runs fn.
func withService(fn func(ctx context.Context, svc *auth.Service) error) int {
	cfg, err := config.Load()
	if err != nil {
		return fail(err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := pg.Open(ctx, cfg.PGDSN)
	if err != nil {
		return fail(err)
	}
	defer pool.Close()
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = pg.Ping(pctx, pool)
	cancel()
	if err != nil {
		return fail(fmt.Errorf("postgres unreachable: %w", err))
	}
	if err := fn(ctx, auth.New(pool, auth.Options{Log: log})); err != nil {
		return fail(err)
	}
	return 0
}

func fail(err error) int {
	var ae *api.Error
	if errors.As(err, &ae) {
		fmt.Fprintf(os.Stderr, "hachi: %s: %s\n", ae.Code, ae.Message)
		if ae.Code == api.CodeInvalidRequest {
			return 2
		}
		return 1
	}
	fmt.Fprintln(os.Stderr, "hachi:", err)
	return 1
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func table(header string, rows [][]string) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, header)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	_ = tw.Flush()
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fmtMs(ms int64) string {
	if ms == 0 {
		return "-"
	}
	return time.UnixMilli(ms).Local().Format("2006-01-02 15:04")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func usageErr(format string, args ...any) error {
	return api.Errorf(api.CodeInvalidRequest, format, args...)
}
