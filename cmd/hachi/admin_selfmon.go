package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi admin selfmon send-test` (M6-2) asks a running `hachi serve` to
// panic once on POST /v1/debug/panic (admin token; the route only exists when
// HACHI_ENV != production). The panic goes to HACHI_SELF_PROJECT like a real
// one. It cannot write the queue itself: the serving process holds its lock.

func init() {
	registerAdmin("selfmon", "self-monitoring: send-test (via POST /v1/debug/panic)", func(args []string) int {
		return subcommands("selfmon", args, map[string]func([]string) int{"send-test": runSelfmonSendTest})
	})
}

func runSelfmonSendTest(args []string) int {
	fl := flag.NewFlagSet("hachi admin selfmon send-test", flag.ContinueOnError)
	var f connFlags
	f.register(fl, false)
	if _, ok := parseFlags(fl, args); !ok {
		return 2
	}
	e := osEnv()
	cfg, err := e.loadConfig()
	if err != nil {
		return fail(err)
	}
	base := strings.TrimRight(pick(f.url, e.getenv("HACHI_URL"), cfg.URL), "/")
	tok := pick(f.token, e.getenv("HACHI_TOKEN"), cfg.Token)
	if base == "" || tok == "" {
		return fail(usageErr("need --url / HACHI_URL and an admin --token / HACHI_TOKEN"))
	}
	if err := checkURL(base); err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), f.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+api.PathDebugPanic, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", e.userAgent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusInternalServerError:
		msg := fmt.Sprintf("ok: the server panicked as asked (500 %s) at %s; the event goes to HACHI_SELF_PROJECT",
			strings.TrimSpace(string(body)), time.Now().Format(time.RFC3339))
		if f.json {
			return exitJSON(map[string]any{"ok": true, "status": resp.StatusCode, "request_id": resp.Header.Get("X-Request-Id")})
		}
		fmt.Println(msg)
		return 0
	case http.StatusNotFound:
		return fail(fmt.Errorf("404: %s is not mounted (HACHI_ENV=production?)", api.PathDebugPanic))
	default:
		return fail(fmt.Errorf("unexpected %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
	}
}

func exitJSON(v any) int {
	if err := printJSON(v); err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	return 0
}
