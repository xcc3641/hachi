// Ported from crashlite dartsym/cmd/dartsym/main.go @7ce0ebf (author: Hugo). MIT, see LICENSE.

// Command dartsym symbolizes a Flutter obfuscated stack trace.
//
//	dartsym -d app.android-arm64.symbols [-i stack.txt]
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/xcc3641/hachi/third_party/dartsym"
)

func main() {
	debug := flag.String("d", "", "app.<platform>-<arch>.symbols (ELF or Mach-O dSYM)")
	input := flag.String("i", "", "stack trace file (default stdin)")
	stats := flag.Bool("stats", false, "print load time and retained heap to stderr, then exit")
	flag.Parse()
	if *debug == "" {
		flag.Usage()
		os.Exit(2)
	}
	f, err := os.Open(*debug)
	check(err)
	defer f.Close()
	start := time.Now()
	s, err := dartsym.New(f)
	check(err)
	if *stats {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		fmt.Fprintf(os.Stderr, "build_id=%s load+index=%v heap=%.1fMiB\n",
			s.BuildID, time.Since(start).Round(time.Millisecond), float64(m.HeapAlloc)/(1<<20))
		return
	}
	var in io.Reader = os.Stdin
	if *input != "" {
		in, err = os.Open(*input)
		check(err)
	}
	check(s.Translate(in, os.Stdout))
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "dartsym:", err)
		os.Exit(1)
	}
}
