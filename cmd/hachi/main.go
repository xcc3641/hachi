// Command hachi is the server and CLI in one binary. Each subcommand lives in
// its own file and registers itself in init(); this file only dispatches.
package main

import (
	"fmt"
	"io"
	"os"
	"sort"
)

type command struct {
	summary string
	run     func(args []string) int // returns the process exit code
}

var commands = map[string]command{}

// register adds a subcommand. Call it from init() in cmd/hachi/<name>.go.
func register(name, summary string, run func(args []string) int) {
	if _, dup := commands[name]; dup {
		panic("hachi: duplicate subcommand " + name)
	}
	commands[name] = command{summary: summary, run: run}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage(os.Stdout)
		if len(args) == 0 {
			os.Exit(2)
		}
		return
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "hachi: unknown command %q\n\n", args[0])
		usage(os.Stderr)
		os.Exit(2)
	}
	os.Exit(cmd.run(args[1:]))
}

func usage(w io.Writer) {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "usage: hachi <command> [args]")
	fmt.Fprintln(w, "\ncommands:")
	for _, n := range names {
		fmt.Fprintf(w, "  %-10s %s\n", n, commands[n].summary)
	}
}
