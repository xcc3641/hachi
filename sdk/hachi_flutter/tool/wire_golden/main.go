//go:build ignore

// Command wire_golden validates every line of the Dart-encoded fixture with
// the server's own rules (api.ValidateLine, api.PropsSize) and writes the
// verdicts the Dart tests compare against. Run from the repository root:
//
//	go run ./sdk/hachi_flutter/tool/wire_golden/main.go
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"log"
	"os"

	"github.com/xcc3641/hachi/pkg/api"
)

type result struct {
	Line      int    `json:"line"`
	LineBytes int    `json:"line_bytes"`
	PropsSize int    `json:"props_size"`
	Accepted  bool   `json:"accepted"`
	Reason    string `json:"reason,omitempty"`
}

func main() {
	in := flag.String("in", "sdk/hachi_flutter/test/fixtures/wire_cases.ndjson", "Dart-encoded NDJSON")
	out := flag.String("out", "sdk/hachi_flutter/test/fixtures/wire_golden.json", "golden output")
	now := flag.Int64("now", 1795748400000, "validation time, Unix ms (wireNowMs)")
	flag.Parse()

	data, err := os.ReadFile(*in)
	if err != nil {
		log.Fatal(err)
	}
	var results []result
	for i, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		r, reason, ok := api.ValidateLine(line, *now)
		results = append(results, result{
			Line:      i + 1,
			LineBytes: len(line),
			PropsSize: api.PropsSize(r.P),
			Accepted:  ok,
			Reason:    string(reason),
		})
	}
	b, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("wrote %d results to %s", len(results), *out)
}
