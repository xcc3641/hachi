// Command chload is the M0-5 ClickHouse load test: it generates realistic
// analytics events, loads them into the dedicated hachi_load database and
// benchmarks the query set.
//
//	chload setup                       create hachi_load: migrations + variant tables
//	chload load  -table T -mode M ...  generate and insert rows
//	chload aliases                     insert the aliases of generated users
//	chload bench -table T -mode M      run the query set, print p50/p95/memory
//	chload drop                        DROP DATABASE hachi_load
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/store/ch"
)

const loadDB = "hachi_load"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: chload setup|load|aliases|bench|drop [flags]")
		os.Exit(2)
	}
	cmd := os.Args[1]
	fl := flag.NewFlagSet(cmd, flag.ExitOnError)
	dsn := fl.String("dsn", "clickhouse://hachi:hachi_dev_pw@127.0.0.1:18202/default", "admin DSN; the database part is ignored")
	table := fl.String("table", "events", "events | events_json | events_map | events_string")
	mode := fl.String("mode", modeJSON, "props storage of -table: json | map | string")
	rows := fl.Int("rows", 3_000_000, "rows to generate")
	batch := fl.Int("batch", 50_000, "rows per INSERT")
	seed := fl.Uint64("seed", 1, "generator seed (same seed = same rows)")
	repeat := fl.Int("repeat", 1, "insert every batch this many times (dedup test)")
	rate := fl.Int("rate", 0, "load: cap at this many rows/s (0 = unthrottled)")
	runs := fl.Int("runs", 10, "bench: runs per query and phase")
	only := fl.String("only", "", "bench: only queries whose name contains this")
	modes := fl.String("variants", "json,map,string", "setup: variant tables to create")
	_ = fl.Parse(os.Args[2:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	opts, err := ch.Options(*dsn)
	must(err)
	cred := ch.Credentials{User: opts.Auth.Username, Password: opts.Auth.Password}
	admin, err := ch.OpenOptions(opts)
	must(err)
	defer admin.Close()

	dbOpts := *opts
	dbOpts.Auth.Database = loadDB
	open := func() driver.Conn {
		c, err := ch.OpenOptions(&dbOpts)
		must(err)
		return c
	}

	switch cmd {
	case "setup":
		must(admin.Exec(ctx, "CREATE DATABASE IF NOT EXISTS "+loadDB))
		conn := open()
		defer conn.Close()
		must(ch.Migrate(ctx, conn, cred))
		for _, m := range splitComma(*modes) {
			must(conn.Exec(ctx, variantDDL(m)))
			fmt.Println("created", variantTable(m))
		}
	case "load":
		conn := open()
		defer conn.Close()
		must(runLoad(ctx, conn, loadOpts{table: *table, mode: *mode, rows: *rows, batch: *batch, seed: *seed, repeat: *repeat, logEach: 20, rate: *rate}))
	case "aliases":
		conn := open()
		defer conn.Close()
		must(runAliases(ctx, conn))
		must(ch.ReloadAliases(ctx, conn))
	case "bench":
		conn := open()
		defer conn.Close()
		must(runBench(ctx, conn, *table, *mode, *runs, *only))
	case "drop":
		must(admin.Exec(ctx, "DROP DATABASE IF EXISTS "+loadDB+" SYNC"))
		fmt.Println("dropped", loadDB)
	default:
		fmt.Fprintln(os.Stderr, "unknown command", cmd)
		os.Exit(2)
	}
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "chload:", err)
		os.Exit(1)
	}
}
